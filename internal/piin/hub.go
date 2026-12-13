package piin

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

type presenceState struct {
	name      string
	role      string
	principal *Principal
	lastSeen  time.Time
	listeners map[int64][]string // subID -> watched rooms/patterns (empty = all allowed)
}

type subscriber struct {
	id           int64
	principal    *Principal
	rooms        []string // empty = all allowed rooms; supports exact names or "<slug>-*" prefix globs
	wantPresence bool
	ch           chan Event
	done         chan struct{}
	doneOnce     sync.Once
}

func (sub *subscriber) signalOverflow() {
	sub.doneOnce.Do(func() { close(sub.done) })
}

// Touch marks a principal as recently active in the in-memory presence map,
// broadcasting presence immediately when a principal newly appears or returns from idle.
func (s *Store) Touch(p *Principal) {
	if p == nil {
		return
	}
	now := time.Now().UTC()
	changed := false
	s.hubMu.Lock()
	st, ok := s.presence[p.Name]
	if !ok {
		st = &presenceState{
			name:      p.Name,
			role:      p.Role,
			principal: p,
			listeners: make(map[int64][]string),
		}
		s.presence[p.Name] = st
		changed = true
	} else if st.role != p.Role || (len(st.listeners) == 0 && st.lastSeen.Before(now.Add(-PresenceTTL))) {
		changed = true
	}
	st.role = p.Role
	st.principal = p
	st.lastSeen = now
	s.hubMu.Unlock()
	if changed {
		s.broadcastPresence()
	}
}

// Presence returns active/listening principals visible to caller p.
func (s *Store) Presence(p *Principal) []PresenceEntry {
	existing, _ := s.allRoomNames()
	s.hubMu.Lock()
	defer s.hubMu.Unlock()
	return s.presenceLocked(p, "", existing)
}

func listenerMatchesRoom(st *presenceState, room string) bool {
	for _, rooms := range st.listeners {
		if len(rooms) == 0 {
			if st.principal == nil || st.principal.CanAccessRoom(room) {
				return true
			}
			continue
		}
		if RoomMatchesPatterns(rooms, room) {
			return true
		}
	}
	return false
}

// presenceLocked applies one consistent visibility rule without synthetic room probes:
//   - If filterRoom != "": returns listening principals whose subscription covers filterRoom.
//   - Otherwise: broad ("*") viewers see all active/listening principals; scoped viewers see
//     themselves plus any listening principal that explicitly watches a room the viewer can access
//     or (for non-wildcard peers) shares at least one existing room with the viewer.
func (s *Store) presenceLocked(viewer *Principal, filterRoom string, existingRooms []string) []PresenceEntry {
	cutoff := time.Now().UTC().Add(-PresenceTTL)
	viewerBroad := viewer == nil || viewer.HasWildcardRooms()
	out := make([]PresenceEntry, 0, len(s.presence))

	for _, st := range s.presence {
		listening := len(st.listeners) > 0
		if !listening && st.lastSeen.Before(cutoff) {
			continue
		}

		if filterRoom != "" {
			if !listening || !listenerMatchesRoom(st, filterRoom) {
				continue
			}
		}

		roomSet := make(map[string]struct{})
		for _, rooms := range st.listeners {
			for _, r := range rooms {
				if strings.HasSuffix(r, "-*") {
					continue
				}
				if viewer == nil || viewer.CanAccessRoom(r) {
					roomSet[r] = struct{}{}
				}
			}
		}

		if filterRoom == "" && !viewerBroad && viewer.Name != st.name {
			if !listening {
				continue
			}
			visible := len(roomSet) > 0
			if !visible && (st.principal == nil || !st.principal.HasWildcardRooms()) {
				for _, r := range existingRooms {
					if viewer.CanAccessRoom(r) && listenerMatchesRoom(st, r) {
						visible = true
						break
					}
				}
			}
			if !visible {
				continue
			}
		}

		rooms := make([]string, 0, len(roomSet))
		for r := range roomSet {
			rooms = append(rooms, r)
		}
		slices.Sort(rooms)
		status := "active"
		if listening {
			status = "listening"
		}
		out = append(out, PresenceEntry{
			Name:     st.name,
			Role:     st.role,
			Status:   status,
			Rooms:    rooms,
			LastSeen: st.lastSeen.Format(time.RFC3339),
		})
	}
	slices.SortFunc(out, func(a, b PresenceEntry) int {
		if a.Status != b.Status {
			if a.Status == "listening" {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

// Subscribe listens for live events permitted for principal p.
// trackListening=true marks the principal as "listening" (wait/SSE); wantPresence=true delivers presence updates (SSE).
func (s *Store) Subscribe(p *Principal, rooms []string, trackListening, wantPresence bool) Subscription {
	ch := make(chan Event, 64)
	done := make(chan struct{})
	seenRooms := make(map[string]struct{}, len(rooms))
	cleanRooms := make([]string, 0, len(rooms))
	for _, r := range rooms {
		if p.CanSubscribeRoomPattern(r) {
			if _, ok := seenRooms[r]; !ok {
				seenRooms[r] = struct{}{}
				cleanRooms = append(cleanRooms, r)
			}
		}
	}

	s.hubMu.Lock()
	s.nextSubID++
	id := s.nextSubID
	sub := &subscriber{
		id:           id,
		principal:    p,
		rooms:        cleanRooms,
		wantPresence: wantPresence,
		ch:           ch,
		done:         done,
	}
	s.subscribers[id] = sub
	if trackListening {
		st, ok := s.presence[p.Name]
		if !ok {
			st = &presenceState{name: p.Name, role: p.Role, principal: p, listeners: make(map[int64][]string)}
			s.presence[p.Name] = st
		}
		st.role = p.Role
		st.principal = p
		st.lastSeen = time.Now().UTC()
		st.listeners[id] = cleanRooms
	}
	s.hubMu.Unlock()

	if trackListening {
		s.broadcastPresence()
	}

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			s.hubMu.Lock()
			delete(s.subscribers, id)
			if trackListening {
				if st, ok := s.presence[p.Name]; ok {
					delete(st.listeners, id)
					st.lastSeen = time.Now().UTC()
				}
			}
			s.hubMu.Unlock()
			if trackListening {
				s.broadcastPresence()
			}
		})
	}
	return Subscription{Events: ch, Done: done, Cancel: cancel}
}

func (s *Store) publish(ev Event) {
	s.hubMu.Lock()
	subs := make([]*subscriber, 0, len(s.subscribers))
	for _, sub := range s.subscribers {
		subs = append(subs, sub)
	}
	s.hubMu.Unlock()

	for _, sub := range subs {
		if ev.Room != "" {
			if !sub.principal.CanAccessRoom(ev.Room) {
				continue
			}
			if len(sub.rooms) > 0 && !RoomMatchesPatterns(sub.rooms, ev.Room) {
				continue
			}
		}
		select {
		case sub.ch <- ev:
		default:
			sub.signalOverflow()
		}
	}
}

func (s *Store) broadcastPresence() {
	existing, _ := s.allRoomNames()
	s.hubMu.Lock()
	type delivery struct {
		sub *subscriber
		ev  Event
	}
	deliveries := make([]delivery, 0, len(s.subscribers))
	for _, sub := range s.subscribers {
		if !sub.wantPresence {
			continue
		}
		ev := Event{
			Type:     "presence",
			Presence: s.presenceLocked(sub.principal, "", existing),
		}
		deliveries = append(deliveries, delivery{sub: sub, ev: ev})
	}
	s.hubMu.Unlock()

	for _, d := range deliveries {
		select {
		case d.sub.ch <- d.ev:
		default:
			d.sub.signalOverflow()
		}
	}
}

func messageMatchesWait(m Message, p *Principal, mentionOnly bool) bool {
	if m.Author == p.Name {
		return false
	}
	if !mentionOnly {
		return true
	}
	if p.Role == RoleHuman && m.Kind == KindAskHuman {
		return true
	}
	for _, h := range m.Mentions {
		if strings.EqualFold(h, p.Name) || strings.EqualFold(h, "all") {
			return true
		}
	}
	return false
}

// ResolveWaitPatterns validates explicit room filters or expands a project scope room
// to its root/sibling rooms, permitted "<root>-*" dynamic sub-rooms, and explicitly granted ":read" broadcast rooms.
func (s *Store) ResolveWaitPatterns(p *Principal, explicit []string, scope string) ([]string, error) {
	if !p.HasPerm(PermRead) {
		return nil, ErrForbidden
	}
	if len(explicit) > 0 {
		out := make([]string, 0, len(explicit))
		for _, r := range explicit {
			r = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(r, "#")))
			if r == "" {
				continue
			}
			if !ValidRoomPattern(r) {
				return nil, fmt.Errorf("%w: invalid room name %q", ErrInvalidInput, r)
			}
			if !p.CanSubscribeRoomPattern(r) {
				return nil, ErrForbidden
			}
			if !slices.Contains(out, r) {
				out = append(out, r)
			}
		}
		return out, nil
	}

	scope = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(scope, "#")))
	if scope == "" {
		return nil, nil // all accessible rooms
	}
	if !ValidRoomName(scope) {
		return nil, fmt.Errorf("%w: invalid scope room %q", ErrInvalidInput, scope)
	}
	if !p.CanAccessRoom(scope) {
		return nil, ErrForbidden
	}

	// Collect active (non-archived) accessible rooms and their project tags so scope expands cleanly on the server.
	rows, err := s.db.Query(`SELECT name, project FROM rooms WHERE archived_at = ''`)
	if err != nil {
		return nil, err
	}
	type roomTag struct {
		name    string
		project string
	}
	var accessible []roomTag
	var scopeProject string
	for rows.Next() {
		var rt roomTag
		if err := rows.Scan(&rt.name, &rt.project); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if !p.CanAccessRoom(rt.name) {
			continue
		}
		if rt.name == scope {
			scopeProject = strings.TrimSpace(rt.project)
		}
		accessible = append(accessible, rt)
	}
	_ = rows.Close()

	prefix := scope + "-"
	matched := []string{scope}
	rootSlug := scope
	for _, rt := range accessible {
		if len(rt.name) < len(rootSlug) && strings.HasPrefix(scope, rt.name+"-") {
			rootSlug = rt.name
		}
	}
	rootPrefix := rootSlug + "-"
	for _, rt := range accessible {
		same := rt.name == scope || rt.name == rootSlug ||
			strings.HasPrefix(rt.name, prefix) ||
			strings.HasPrefix(rt.name, rootPrefix) ||
			(scopeProject != "" && strings.EqualFold(strings.TrimSpace(rt.project), scopeProject))
		if same && !slices.Contains(matched, rt.name) {
			matched = append(matched, rt.name)
		}
	}
	for _, cand := range []string{rootSlug + "-*", scope + "-*"} {
		if !slices.Contains(matched, cand) && p.CanSubscribeRoomPattern(cand) {
			matched = append(matched, cand)
		}
	}
	// Automatically include explicitly granted concrete read-only rooms (e.g. "notices:read")
	// so owner @all broadcasts wake project-scoped agents without widening write access.
	for _, entry := range p.Rooms {
		pat, readOnly, ok := ParseRoomGrant(entry)
		if !ok || !readOnly || pat == "*" || strings.Contains(pat, "*") {
			continue
		}
		if !slices.Contains(matched, pat) {
			matched = append(matched, pat)
		}
	}
	return matched, nil
}

// WaitForMessages blocks until at least one new unread message arrives in rooms, or until timeout.
func (s *Store) WaitForMessages(ctx context.Context, p *Principal, rooms []string, timeout time.Duration) (WaitResult, error) {
	if timeout < time.Second {
		timeout = time.Second
	}
	return s.WaitForMessagesWithOptions(ctx, p, WaitOptions{Rooms: rooms, Timeout: timeout})
}

// WaitForMessagesWithOptions is the single server-owned blocking wait primitive.
// Supports project scope expansion, @mention/@all filtering without skipping unmentioned cursors,
// and uncapped timeouts (Timeout == 0 waits indefinitely until a matching message or ctx cancellation).
func (s *Store) WaitForMessagesWithOptions(ctx context.Context, p *Principal, opts WaitOptions) (WaitResult, error) {
	s.Touch(p)
	watchRooms, err := s.ResolveWaitPatterns(p, opts.Rooms, opts.Scope)
	if err != nil {
		return WaitResult{}, err
	}

	// Subscribe BEFORE checking DB so no concurrent post slips between check and wait.
	sub := s.Subscribe(p, watchRooms, true, false)
	defer sub.Cancel()

	checkUnread := func() (WaitResult, bool) {
		msgs, skippedByRoom, err := s.fetchUnreadForWait(p, watchRooms, opts.MentionOnly)
		if err != nil || len(msgs) == 0 {
			return WaitResult{}, false
		}
		s.advanceWaitCursors(p.Name, msgs, opts.MentionOnly, skippedByRoom)
		return WaitResult{TimedOut: false, Messages: msgs}, true
	}

	if res, ok := checkUnread(); ok {
		return res, nil
	}

	var timerC <-chan time.Time
	if opts.Timeout > 0 {
		timer := time.NewTimer(opts.Timeout)
		defer timer.Stop()
		timerC = timer.C
	}

	for {
		select {
		case <-ctx.Done():
			return WaitResult{TimedOut: false, Messages: []Message{}}, ctx.Err()
		case <-sub.Done:
			if res, ok := checkUnread(); ok {
				return res, nil
			}
			return WaitResult{TimedOut: true, Messages: []Message{}}, nil
		case <-timerC:
			return WaitResult{TimedOut: true, Messages: []Message{}}, nil
		case ev := <-sub.Events:
			if ev.Type == "message" && ev.Message != nil && messageMatchesWait(*ev.Message, p, opts.MentionOnly) {
				delivered := []Message{*ev.Message}
				if !opts.MentionOnly {
					_ = s.advanceCursorsForMessages(p.Name, delivered)
				} else {
					_ = s.advanceNotifiedForMessages(p.Name, delivered)
					if !s.hasUnreadBefore(p.Name, ev.Message.Room, ev.Message.ID) {
						_ = s.advanceCursorsForMessages(p.Name, delivered)
					}
				}
				return WaitResult{TimedOut: false, Messages: delivered}, nil
			}
		}
	}
}

func (s *Store) hasUnreadBefore(principal, room string, msgID int64) bool {
	var cnt int64
	_ = s.db.QueryRow(`
SELECT COUNT(1)
FROM messages m
LEFT JOIN cursors c ON c.room = m.room AND c.principal = ?
WHERE m.room = ? AND m.id > COALESCE(c.last_read_id, 0) AND m.id < ? AND m.author != ?
`, principal, room, msgID, principal).Scan(&cnt)
	return cnt > 0
}

func (s *Store) advanceWaitCursors(principal string, msgs []Message, mentionOnly bool, skippedByRoom map[string]bool) {
	if !mentionOnly {
		_ = s.advanceCursorsForMessages(principal, msgs)
		return
	}
	_ = s.advanceNotifiedForMessages(principal, msgs)
	eligible := make([]Message, 0, len(msgs))
	for _, m := range msgs {
		if !skippedByRoom[m.Room] {
			eligible = append(eligible, m)
		}
	}
	if len(eligible) > 0 {
		_ = s.advanceCursorsForMessages(principal, eligible)
	}
}

func (s *Store) advanceNotifiedForMessages(principal string, msgs []Message) error {
	if len(msgs) == 0 {
		return nil
	}
	maxByRoom := make(map[string]int64)
	for _, m := range msgs {
		if m.ID > maxByRoom[m.Room] {
			maxByRoom[m.Room] = m.ID
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := nowUTC()
	for room, maxID := range maxByRoom {
		if err := advanceNotifiedTx(tx, principal, room, maxID, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) advanceCursorsForMessages(principal string, msgs []Message) error {
	if len(msgs) == 0 {
		return nil
	}
	maxByRoom := make(map[string]int64)
	for _, m := range msgs {
		if m.ID > maxByRoom[m.Room] {
			maxByRoom[m.Room] = m.ID
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := nowUTC()
	for room, maxID := range maxByRoom {
		if err := advanceCursorTx(tx, principal, room, maxID, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// fetchUnreadForWait queries unread messages strictly filtered by ACL in SQL.
// In mentionOnly mode, scans across unread pages without capping at 50 so mentions buried behind noise are found,
// and records which rooms had skipped unmentioned messages so cursors are never advanced past them.
func (s *Store) fetchUnreadForWait(p *Principal, filterRooms []string, mentionOnly bool) ([]Message, map[string]bool, error) {
	allowed, err := s.allowedActiveRooms(p, filterRooms)
	if err != nil {
		return nil, nil, err
	}
	if len(allowed) == 0 {
		return nil, nil, nil
	}

	ph := sqlInPlaceholders(len(allowed))
	if !mentionOnly {
		args := make([]any, 0, len(allowed)+1)
		args = append(args, p.Name)
		for _, r := range allowed {
			args = append(args, r)
		}
		query := fmt.Sprintf(`
SELECT m.id, m.room, m.author, m.kind, m.body, m.mentions_json, m.file_ids_json, m.resolved_by, m.resolved_at, m.edited_at, m.created_at
FROM messages m
LEFT JOIN cursors c ON c.room = m.room AND c.principal = ?
WHERE m.room IN (%s) AND m.id > COALESCE(c.last_read_id, 0)
ORDER BY m.id ASC
LIMIT 50
`, ph)
		rows, err := s.db.Query(query, args...)
		if err != nil {
			return nil, nil, err
		}
		defer rows.Close()
		msgs, err := s.scanMessages(rows, p)
		return msgs, nil, err
	}

	skipped := make(map[string]bool)
	var matched []Message
	var afterID int64
	for page := 0; page < 50; page++ {
		args := make([]any, 0, len(allowed)+2)
		args = append(args, p.Name)
		for _, r := range allowed {
			args = append(args, r)
		}
		args = append(args, afterID)
		query := fmt.Sprintf(`
SELECT m.id, m.room, m.author, m.kind, m.body, m.mentions_json, m.file_ids_json, m.resolved_by, m.resolved_at, m.edited_at, m.created_at
FROM messages m
LEFT JOIN cursors c ON c.room = m.room AND c.principal = ?
WHERE m.room IN (%s) AND m.id > MAX(COALESCE(c.last_read_id, 0), COALESCE(c.last_notified_id, 0)) AND m.id > ?
ORDER BY m.id ASC
LIMIT 200
`, ph)
		rows, err := s.db.Query(query, args...)
		if err != nil {
			return nil, nil, err
		}
		batch, err := s.scanMessages(rows, p)
		_ = rows.Close()
		if err != nil {
			return nil, nil, err
		}
		if len(batch) == 0 {
			break
		}
		for _, m := range batch {
			afterID = m.ID
			if messageMatchesWait(m, p, true) {
				matched = append(matched, m)
				if len(matched) >= 50 {
					return matched, skipped, nil
				}
			} else if m.Author != p.Name {
				skipped[m.Room] = true
			}
		}
		if len(batch) < 200 {
			break
		}
	}
	return matched, skipped, nil
}
