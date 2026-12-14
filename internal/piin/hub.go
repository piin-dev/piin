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

// IsListeningInRoom reports whether principalName currently has an active wait/SSE listener covering room.
func (s *Store) IsListeningInRoom(principalName, room string) bool {
	s.hubMu.Lock()
	defer s.hubMu.Unlock()
	st, ok := s.presence[principalName]
	if !ok || len(st.listeners) == 0 {
		return false
	}
	return listenerMatchesRoom(st, room)
}

// RoomLeadAgent returns the configured lead_agent for room, or "" if unset/missing.
func (s *Store) RoomLeadAgent(room string) string {
	var lead string
	_ = s.db.QueryRow(`SELECT lead_agent FROM rooms WHERE name = ?`, room).Scan(&lead)
	return strings.TrimSpace(lead)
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
				if strings.HasSuffix(r, "/*") || strings.HasSuffix(r, "-*") {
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

// messageMatchesWait implements Slack-for-Agents wake-up rules:
//   - WaitModeAll: wakes on every message from another principal.
//   - WaitModeMention: wakes strictly on @<self>, @all, or (for humans) ask_human.
//   - WaitModeSmart (default):
//     * Explicit @<self> or @all always wakes (including :read broadcast rooms like boa/main:read).
//     * Human ask_human always wakes humans.
//     * Human message with NO @mentions wakes the room's lead_agent (if set) or all writable listeners
//       in that room — never disturbing :read observers and never silently broadcasting a misspelled @mention.
//     * Agent-to-agent messages without @mention stay silent (preventing echo storms) while preserving last_read_id.
func messageMatchesWait(m Message, roomLead string, isReadOnly bool, p *Principal, mode string) bool {
	if m.Author == p.Name {
		return false
	}
	if mode == WaitModeAll {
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
	if mode == WaitModeMention {
		return false
	}
	// Smart mode: human speaking naturally without @mentions wakes lead_agent (or writable room listeners).
	if m.AuthorRole == RoleHuman && len(m.Mentions) == 0 && !isReadOnly {
		if roomLead != "" {
			return strings.EqualFold(p.Name, roomLead)
		}
		return true
	}
	return false
}

// ResolveWaitPatterns validates explicit room filters or expands a project scope room
// to its project wildcard ("<project>/*" or legacy "<root>-*"), sibling rooms, and granted ":read" rooms.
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
			if !strings.HasSuffix(r, "/*") && !strings.HasSuffix(r, "-*") {
				r = s.ResolveRoomAlias(r)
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

	scope = s.ResolveRoomAlias(scope)
	if scope == "" {
		return nil, nil // all accessible rooms
	}
	if !ValidRoomName(scope) {
		return nil, fmt.Errorf("%w: invalid scope room %q", ErrInvalidInput, scope)
	}
	if !p.CanAccessRoom(scope) {
		return nil, ErrForbidden
	}

	matched := []string{scope}
	if proj, _, ok := SplitRoom(scope); ok {
		projGlob := proj + "/*"
		if p.CanSubscribeRoomPattern(projGlob) {
			matched = append(matched, projGlob)
		}
		rows, err := s.db.Query(`SELECT name FROM rooms WHERE archived_at = '' AND name LIKE ?`, proj+"/%")
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var rn string
			if rows.Scan(&rn) == nil && p.CanAccessRoom(rn) && !slices.Contains(matched, rn) {
				matched = append(matched, rn)
			}
		}
		_ = rows.Close()
	} else {
		// Legacy flat-slug expansion for pre-v0.7 data directories.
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
	}

	// Automatically include explicitly granted concrete read-only rooms (e.g. "boa/main:read")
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
	return s.WaitForMessagesWithOptions(ctx, p, WaitOptions{Rooms: rooms, Mode: WaitModeAll, Timeout: timeout})
}

// WaitForMessagesWithOptions is the single server-owned blocking wait primitive.
// Supports project scope expansion, smart @-first wake-up (default) without skipping unmentioned cursors,
// and uncapped timeouts (Timeout == 0 waits indefinitely until a matching message or ctx cancellation).
func (s *Store) WaitForMessagesWithOptions(ctx context.Context, p *Principal, opts WaitOptions) (WaitResult, error) {
	s.Touch(p)
	mode := NormalizeWaitMode(opts.Mode, opts.MentionOnly)
	if mode == "" {
		return WaitResult{}, fmt.Errorf("%w: invalid wait mode %q (expected smart|mention|all)", ErrInvalidInput, opts.Mode)
	}
	watchRooms, err := s.ResolveWaitPatterns(p, opts.Rooms, opts.Scope)
	if err != nil {
		return WaitResult{}, err
	}

	// Subscribe BEFORE checking DB so no concurrent post slips between check and wait.
	sub := s.Subscribe(p, watchRooms, true, false)
	defer sub.Cancel()

	selective := mode != WaitModeAll
	checkUnread := func() (WaitResult, bool, error) {
		msgs, skippedByRoom, scannedMax, completedScan, err := s.fetchUnreadForWait(ctx, p, watchRooms, mode)
		if err != nil {
			return WaitResult{}, false, err
		}
		if len(msgs) == 0 {
			if selective && completedScan && len(scannedMax) > 0 {
				_ = s.advanceNotifiedByRoom(p.Name, scannedMax)
			}
			return WaitResult{}, false, nil
		}
		s.advanceWaitCursors(p.Name, msgs, selective, skippedByRoom, scannedMax)
		return WaitResult{TimedOut: false, Messages: msgs}, true, nil
	}

	if res, ok, err := checkUnread(); err != nil {
		return WaitResult{TimedOut: false, Messages: []Message{}}, err
	} else if ok {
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
			if res, ok, err := checkUnread(); err != nil {
				return WaitResult{TimedOut: false, Messages: []Message{}}, err
			} else if ok {
				return res, nil
			}
			return WaitResult{TimedOut: true, Messages: []Message{}}, nil
		case <-timerC:
			return WaitResult{TimedOut: true, Messages: []Message{}}, nil
		case ev := <-sub.Events:
			if ev.Type == "message" && ev.Message != nil {
				isReadOnly := !p.HasRoomPerm(ev.Message.Room, PermPost)
				if messageMatchesWait(*ev.Message, ev.RoomLead, isReadOnly, p, mode) {
					delivered := []Message{*ev.Message}
					if !selective {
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

func (s *Store) advanceWaitCursors(principal string, msgs []Message, selective bool, skippedByRoom map[string]bool, scannedMax map[string]int64) {
	if !selective {
		_ = s.advanceCursorsForMessages(principal, msgs)
		return
	}
	notified := make(map[string]int64, len(scannedMax)+len(msgs))
	for room, id := range scannedMax {
		if id > notified[room] {
			notified[room] = id
		}
	}
	for _, m := range msgs {
		if m.ID > notified[m.Room] {
			notified[m.Room] = m.ID
		}
	}
	_ = s.advanceNotifiedByRoom(principal, notified)
	minByRoom := make(map[string]int64)
	for _, m := range msgs {
		if cur, ok := minByRoom[m.Room]; !ok || m.ID < cur {
			minByRoom[m.Room] = m.ID
		}
	}
	eligible := make([]Message, 0, len(msgs))
	for _, m := range msgs {
		if !skippedByRoom[m.Room] && !s.hasUnreadBefore(principal, m.Room, minByRoom[m.Room]) {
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
	return s.advanceNotifiedByRoom(principal, maxByRoom)
}

func (s *Store) advanceNotifiedByRoom(principal string, maxByRoom map[string]int64) error {
	if len(maxByRoom) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := nowUTC()
	for room, maxID := range maxByRoom {
		if maxID <= 0 {
			continue
		}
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
// In selective modes (smart / mention), scans forward across all unread pages using
// MAX(last_read_id, last_notified_id) until matches are found or the room tips are reached,
// recording both skipped rooms (so last_read_id never jumps past unread unmentioned context)
// and per-room max scanned IDs (so future selective waits never rescan old skipped backlogs).
func (s *Store) fetchUnreadForWait(ctx context.Context, p *Principal, filterRooms []string, mode string) ([]Message, map[string]bool, map[string]int64, bool, error) {
	allowed, err := s.allowedActiveRooms(p, filterRooms)
	if err != nil {
		return nil, nil, nil, false, err
	}
	if len(allowed) == 0 {
		return nil, nil, nil, true, nil
	}

	ph := sqlInPlaceholders(len(allowed))
	if mode == WaitModeAll {
		args := make([]any, 0, len(allowed)+2)
		args = append(args, p.Name)
		for _, r := range allowed {
			args = append(args, r)
		}
		args = append(args, p.Name)
		query := fmt.Sprintf(`
SELECT m.id, m.room, m.author, m.author_role, m.kind, m.body, m.mentions_json, m.file_ids_json, m.resolved_by, m.resolved_at, m.edited_at, m.created_at
FROM messages m
LEFT JOIN cursors c ON c.room = m.room AND c.principal = ?
WHERE m.room IN (%s) AND m.id > COALESCE(c.last_read_id, 0) AND m.author != ?
ORDER BY m.id ASC
LIMIT 50
`, ph)
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, nil, nil, false, err
		}
		defer rows.Close()
		msgs, err := s.scanMessages(rows, p)
		return msgs, nil, nil, len(msgs) < 50, err
	}

	roomLeads := make(map[string]string, len(allowed))
	if lRows, err := s.db.QueryContext(ctx, `SELECT name, lead_agent FROM rooms WHERE archived_at = ''`); err == nil {
		for lRows.Next() {
			var rn, rl string
			if lRows.Scan(&rn, &rl) == nil {
				roomLeads[rn] = rl
			}
		}
		_ = lRows.Close()
	}

	const scanBatchSize = 500
	skipped := make(map[string]bool)
	scannedMax := make(map[string]int64)
	var matched []Message
	var afterID int64
	completedScan := false
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, false, err
		}
		args := make([]any, 0, len(allowed)+2)
		args = append(args, p.Name)
		for _, r := range allowed {
			args = append(args, r)
		}
		args = append(args, afterID)
		query := fmt.Sprintf(`
SELECT m.id, m.room, m.author, m.author_role, m.kind, m.body, m.mentions_json, m.file_ids_json, m.resolved_by, m.resolved_at, m.edited_at, m.created_at
FROM messages m
LEFT JOIN cursors c ON c.room = m.room AND c.principal = ?
WHERE m.room IN (%s) AND m.id > MAX(COALESCE(c.last_read_id, 0), COALESCE(c.last_notified_id, 0)) AND m.id > ?
ORDER BY m.id ASC
LIMIT %d
`, ph, scanBatchSize)
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, nil, nil, false, err
		}
		batch, err := s.scanMessages(rows, p)
		_ = rows.Close()
		if err != nil {
			return nil, nil, nil, false, err
		}
		if len(batch) == 0 {
			completedScan = true
			break
		}
		for _, m := range batch {
			afterID = m.ID
			if m.ID > scannedMax[m.Room] {
				scannedMax[m.Room] = m.ID
			}
			isReadOnly := !p.HasRoomPerm(m.Room, PermPost)
			if messageMatchesWait(m, roomLeads[m.Room], isReadOnly, p, mode) {
				matched = append(matched, m)
				if len(matched) >= 50 {
					return matched, skipped, scannedMax, false, nil
				}
			} else if m.Author != p.Name {
				skipped[m.Room] = true
			}
		}
		if len(batch) < scanBatchSize {
			completedScan = true
			break
		}
	}
	return matched, skipped, scannedMax, completedScan, nil
}
