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
	rooms        []string // empty = all allowed rooms; supports exact names or "<project>/*" / "<slug>-*" prefix globs
	wantPresence bool
	ch           chan Event
	done         chan struct{}
	doneOnce     sync.Once
	reset        chan struct{}
	resetOnce    sync.Once
}

func (sub *subscriber) signalOverflow() {
	sub.doneOnce.Do(func() { close(sub.done) })
}

func (sub *subscriber) signalReset() {
	sub.resetOnce.Do(func() { close(sub.reset) })
}

// InvalidateSubscribers forces active wait/SSE subscribers to terminate and reconnect/re-authenticate.
// When principals is empty, all subscribers are invalidated (e.g., after online namespace migration);
// otherwise only subscribers matching the named principal(s) are invalidated (e.g., token revoke/update/grant).
func (s *Store) InvalidateSubscribers(principals ...string) {
	s.hubMu.Lock()
	var targets []*subscriber
	if len(principals) == 0 {
		targets = make([]*subscriber, 0, len(s.subscribers))
		for _, sub := range s.subscribers {
			targets = append(targets, sub)
		}
	} else {
		for _, sub := range s.subscribers {
			if sub.principal == nil {
				continue
			}
			for _, name := range principals {
				if strings.EqualFold(sub.principal.Name, strings.TrimSpace(name)) {
					targets = append(targets, sub)
					break
				}
			}
		}
	}
	s.hubMu.Unlock()
	for _, sub := range targets {
		sub.signalReset()
	}
}

// InvalidateCredential resets only active subscribers authenticated with a specific credential of principalName:
// credentialID == "" targets only the primary manual token; non-empty targets only that single approved device.
func (s *Store) InvalidateCredential(principalName, credentialID string) {
	wantName := strings.TrimSpace(principalName)
	wantCred := strings.TrimSpace(credentialID)
	s.hubMu.Lock()
	var targets []*subscriber
	for _, sub := range s.subscribers {
		if sub.principal == nil {
			continue
		}
		if strings.EqualFold(sub.principal.Name, wantName) && sub.principal.CredentialID == wantCred {
			targets = append(targets, sub)
		}
	}
	s.hubMu.Unlock()
	for _, sub := range targets {
		sub.signalReset()
	}
}

// Touch marks a principal as recently active in the in-memory presence map,
// broadcasting presence immediately when a principal newly appears or returns from idle,
// and throttling persistent last_seen writes to SQLite (at most once per minute per principal).
func (s *Store) Touch(p *Principal) {
	if p == nil {
		return
	}
	now := time.Now().UTC()
	changed := false
	shouldPersist := false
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
	if prev, ok := s.lastSeenPersisted[p.Name]; !ok || now.Sub(prev) >= time.Minute {
		s.lastSeenPersisted[p.Name] = now
		shouldPersist = true
	}
	s.hubMu.Unlock()
	if shouldPersist {
		s.persistLastSeen(p.Name, now)
	}
	if changed {
		s.broadcastPresence()
	}
}

func (s *Store) persistLastSeen(principal string, ts time.Time) {
	if s.db == nil || principal == "" {
		return
	}
	_, _ = s.db.Exec(
		`INSERT OR REPLACE INTO principal_seen (principal, last_seen_at) VALUES (?, ?)`,
		principal, ts.UTC().Format(time.RFC3339),
	)
}

// EnrichMembers fills live status ("listening" | "active" | "offline") and persisted last_seen
// for each RoomMember, sorting listening -> active -> offline (most recently seen first).
func (s *Store) EnrichMembers(room string, base []RoomMember) []RoomMember {
	cutoff := time.Now().UTC().Add(-PresenceTTL)
	out := make([]RoomMember, len(base))
	s.hubMu.Lock()
	for i, m := range base {
		var lastSeen time.Time
		if persisted, ok := s.lastSeenPersisted[m.Name]; ok {
			lastSeen = persisted
		}
		status := "offline"
		if st, ok := s.presence[m.Name]; ok {
			if st.lastSeen.After(lastSeen) {
				lastSeen = st.lastSeen
			}
			listening := len(st.listeners) > 0 && (room == "" || listenerMatchesRoom(st, room))
			if listening {
				status = "listening"
			} else if !lastSeen.IsZero() && !lastSeen.Before(cutoff) {
				status = "active"
			}
		} else if !lastSeen.IsZero() && !lastSeen.Before(cutoff) {
			status = "active"
		}
		m.Status = status
		if !lastSeen.IsZero() {
			m.LastSeen = lastSeen.Format(time.RFC3339)
		}
		out[i] = m
	}
	s.hubMu.Unlock()

	rank := func(status string) int {
		switch status {
		case "listening":
			return 0
		case "active":
			return 1
		default:
			return 2
		}
	}
	slices.SortFunc(out, func(a, b RoomMember) int {
		ra, rb := rank(a.Status), rank(b.Status)
		if ra != rb {
			return ra - rb
		}
		if a.Status == "offline" && a.LastSeen != b.LastSeen {
			if a.LastSeen == "" {
				return 1
			}
			if b.LastSeen == "" {
				return -1
			}
			return strings.Compare(b.LastSeen, a.LastSeen) // most recently seen first
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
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
				if strings.HasSuffix(r, "/*") {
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
	reset := make(chan struct{})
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
		reset:        reset,
	}
	s.subscribers[id] = sub
	shouldPersistOnSub := false
	subNow := time.Now().UTC()
	if trackListening {
		st, ok := s.presence[p.Name]
		if !ok {
			st = &presenceState{name: p.Name, role: p.Role, principal: p, listeners: make(map[int64][]string)}
			s.presence[p.Name] = st
		}
		st.role = p.Role
		st.principal = p
		st.lastSeen = subNow
		st.listeners[id] = cleanRooms
		if prev, ok := s.lastSeenPersisted[p.Name]; !ok || subNow.Sub(prev) >= time.Minute {
			s.lastSeenPersisted[p.Name] = subNow
			shouldPersistOnSub = true
		}
	}
	s.hubMu.Unlock()

	if shouldPersistOnSub {
		s.persistLastSeen(p.Name, subNow)
	}
	if trackListening {
		s.broadcastPresence()
	}

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			discNow := time.Now().UTC()
			shouldPersist := false
			s.hubMu.Lock()
			delete(s.subscribers, id)
			if trackListening {
				if st, ok := s.presence[p.Name]; ok {
					delete(st.listeners, id)
					st.lastSeen = discNow
				}
				if prev, ok := s.lastSeenPersisted[p.Name]; !ok || discNow.Sub(prev) >= 10*time.Second {
					s.lastSeenPersisted[p.Name] = discNow
					shouldPersist = true
				}
			}
			s.hubMu.Unlock()
			if shouldPersist {
				s.persistLastSeen(p.Name, discNow)
			}
			if trackListening {
				s.broadcastPresence()
			}
		})
	}
	return Subscription{Events: ch, Done: done, Reset: reset, Cancel: cancel}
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

// PublishAdmin delivers an event exclusively to admin SSE subscribers (never to non-admins or `piin wait`).
func (s *Store) PublishAdmin(ev Event) {
	s.hubMu.Lock()
	subs := make([]*subscriber, 0, len(s.subscribers))
	for _, sub := range s.subscribers {
		if sub.wantPresence && sub.principal != nil && sub.principal.HasPerm(PermAdmin) {
			subs = append(subs, sub)
		}
	}
	s.hubMu.Unlock()

	for _, sub := range subs {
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

// messageMatchesWait implements the Slack-for-Agents wake-up model:
//   - Direct mentions (@<self> / @all) and (for humans) ask_human ALWAYS wake across all watched rooms.
//   - WaitModeMention wakes strictly on those direct triggers.
//   - Outside focus rooms (inFocus=false), unmentioned messages stay silent so focusing a project/room
//     never loses cross-room @mentions while avoiding cross-project noise.
//   - Inside focus rooms (inFocus=true):
//   - WaitModeAll wakes on every peer message.
//   - WaitModeSmart (default) wakes on unmentioned human messages ONLY when a writable lead_agent is configured
//     (true Slack behavior: when lead_agent is unset, unmentioned messages stay calmly as unread context instead
//     of stampeding every listener).
func messageMatchesWait(m Message, roomLead string, isReadOnly, inFocus bool, p *Principal, mode string) bool {
	if m.Author == p.Name {
		return false
	}
	if p.Role == RoleHuman && m.Kind == KindAskHuman {
		return true
	}
	for _, h := range m.Mentions {
		if strings.EqualFold(h, p.Name) || strings.EqualFold(h, "all") {
			return true
		}
	}
	if mode == WaitModeMention || !inFocus {
		return false
	}
	if mode == WaitModeAll {
		return true
	}
	// Smart mode inside focus: unmentioned human messages wake ONLY the room's configured fallback lead_agent.
	if m.AuthorRole == RoleHuman && len(m.Mentions) == 0 && !isReadOnly && roomLead != "" {
		return strings.EqualFold(p.Name, roomLead)
	}
	return false
}

// ResolveWaitPatterns validates explicit room filters or expands a canonical project scope room
// ("<project>/<room>") to its project wildcard ("<project>/*") and existing sibling rooms.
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
	proj, _, ok := SplitRoom(scope)
	if !ok {
		return nil, fmt.Errorf("%w: invalid scope room %q", ErrInvalidInput, scope)
	}
	if !p.CanAccessRoom(scope) {
		return nil, ErrForbidden
	}

	matched := []string{scope}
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
	return matched, nil
}

// WaitForMessages blocks until at least one new unread message arrives in rooms, or until timeout.
func (s *Store) WaitForMessages(ctx context.Context, p *Principal, rooms []string, timeout time.Duration) (WaitResult, error) {
	if timeout < time.Second {
		timeout = time.Second
	}
	return s.WaitForMessagesWithOptions(ctx, p, WaitOptions{Rooms: rooms, Mode: WaitModeAll, Timeout: timeout})
}

// WaitForMessagesWithOptions is the single server-owned blocking wait primitive (Slack model):
//   - Subscribes across ALL rooms p can access so @<self>, @all, and (for humans) ask_human NEVER drop.
//   - focusRooms scopes unmentioned human messages (smart) or all messages (all).
//   - Uncapped timeouts (Timeout == 0 waits indefinitely until a matching message or ctx cancellation).
func (s *Store) WaitForMessagesWithOptions(ctx context.Context, p *Principal, opts WaitOptions) (WaitResult, error) {
	s.Touch(p)
	mode := NormalizeWaitMode(opts.Mode)
	if mode == "" {
		return WaitResult{}, fmt.Errorf("%w: invalid wait mode %q (expected smart|mention|all)", ErrInvalidInput, opts.Mode)
	}
	focusRooms, err := s.ResolveWaitPatterns(p, opts.Rooms, opts.Scope)
	if err != nil {
		return WaitResult{}, err
	}
	inFocus := func(room string) bool {
		return len(focusRooms) == 0 || RoomMatchesPatterns(focusRooms, room)
	}

	// Subscribe BEFORE checking DB so no concurrent post slips between check and wait.
	sub := s.Subscribe(p, nil, true, false)
	defer sub.Cancel()

	// Single-responsibility wait cursor invariant (all modes: smart | mention | all):
	// `wait` scans forward from MAX(last_read_id, last_notified_id) and advances ONLY `last_notified_id`.
	// `last_read_id` is owned exclusively by explicit `read` / `mark-read` so dropped wait stdout never hides unread history.
	checkUnread := func() (WaitResult, bool, error) {
		msgs, scannedMax, err := s.fetchUnreadForWait(ctx, p, focusRooms, mode)
		if err != nil {
			return WaitResult{}, false, err
		}
		res := WaitResult{Messages: msgs}
		if scannedMax == nil {
			scannedMax = make(map[string]int64)
		}
		for _, m := range msgs {
			scannedMax[m.Room] = max(scannedMax[m.Room], m.ID)
		}
		// A lost HTTP response or an interrupted callback must leave the wake
		// available on reconnect. Only silent rooms can advance immediately.
		if opts.ManualAck {
			for _, m := range msgs {
				if id, ok := scannedMax[m.Room]; ok {
					res.AckIDs = append(res.AckIDs, id)
					delete(scannedMax, m.Room)
				}
			}
		}
		if err := s.advanceNotifiedByRoom(p.Name, scannedMax); err != nil {
			return WaitResult{}, false, err
		}
		return res, len(msgs) > 0, nil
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
		case <-sub.Reset:
			// ACL or namespace configuration changed: NEVER query DB with stale principal/watchRooms.
			// Signal client to reconnect and re-authenticate immediately.
			return WaitResult{Reset: true, TimedOut: false, Messages: []Message{}}, nil
		case <-sub.Done:
			// Slow consumer overflow: catch up from DB under current subscription.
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
				if messageMatchesWait(*ev.Message, ev.RoomLead, isReadOnly, inFocus(ev.Message.Room), p, mode) {
					// Commit order is authoritative even when concurrent publishers
					// signal in a different order. Use the same path as reconnects.
					if res, ok, err := checkUnread(); err != nil || ok {
						return res, err
					}
				}
			}
		}
	}
}

// ackWait resolves IDs against the caller's current access. Missing, deleted or
// inaccessible IDs cannot move a cursor. Repeating a confirmation is safe.
func (s *Store) ackWait(p *Principal, ids []int64) error {
	if !p.HasPerm(PermRead) {
		return ErrForbidden
	}
	if len(ids) == 0 || len(ids) > maxWaitMessages {
		return fmt.Errorf("%w: expected 1 to %d notification IDs", ErrInvalidInput, maxWaitMessages)
	}
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			return fmt.Errorf("%w: invalid notification ID", ErrInvalidInput)
		}
		args = append(args, id)
	}
	allowed, err := s.allowedActiveRooms(p, nil)
	if err != nil || len(allowed) == 0 {
		return err
	}
	for _, room := range allowed {
		args = append(args, room)
	}
	query := fmt.Sprintf(`SELECT room, MAX(id) FROM messages WHERE id IN (%s) AND room IN (%s) GROUP BY room`,
		sqlInPlaceholders(len(ids)), sqlInPlaceholders(len(allowed)))
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	maxByRoom := make(map[string]int64)
	for rows.Next() {
		var room string
		var id int64
		if err := rows.Scan(&room, &id); err != nil {
			return err
		}
		maxByRoom[room] = id
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return s.advanceNotifiedByRoom(p.Name, maxByRoom)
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

// fetchUnreadForWait queries unnotified messages strictly filtered by ACL in SQL.
// All modes (smart | mention | all) share the same notification frontier MAX(last_read_id, last_notified_id):
// switching from smart to all continues forward from the current notification frontier without replaying
// already-evaluated messages; reading unread history always uses ReadRoom (strictly from last_read_id).
func (s *Store) fetchUnreadForWait(ctx context.Context, p *Principal, focusRooms []string, mode string) ([]Message, map[string]int64, error) {
	allowed, err := s.allowedActiveRooms(p, nil)
	if err != nil {
		return nil, nil, err
	}
	if len(allowed) == 0 {
		return nil, nil, nil
	}

	ph := sqlInPlaceholders(len(allowed))
	args := make([]any, 1, len(allowed)+3)
	args[0] = p.Name
	for _, room := range allowed {
		args = append(args, room)
	}
	base := fmt.Sprintf(selectMessages+`
LEFT JOIN cursors c ON c.room = m.room AND c.principal = ?
WHERE m.room IN (%s) AND m.id > MAX(COALESCE(c.last_read_id, 0), COALESCE(c.last_notified_id, 0))`, ph)
	if mode == WaitModeAll && len(focusRooms) == 0 {
		rows, err := s.db.QueryContext(ctx, base+" AND m.author != ? ORDER BY m.id LIMIT ?", append(args, p.Name, maxWaitMessages)...)
		if err != nil {
			return nil, nil, err
		}
		defer rows.Close()
		msgs, err := s.scanMessages(rows, p)
		return msgs, nil, err
	}

	var roomLeads map[string]string
	if mode == WaitModeSmart {
		// A failed lead lookup must not turn a pending wake into silent history.
		lRows, err := s.db.QueryContext(ctx, "SELECT name, lead_agent FROM rooms WHERE name IN ("+ph+")", args[1:]...)
		if err != nil {
			return nil, nil, err
		}
		defer lRows.Close()
		roomLeads = make(map[string]string, len(allowed))
		for lRows.Next() {
			var rn, rl string
			if err := lRows.Scan(&rn, &rl); err != nil {
				return nil, nil, err
			}
			roomLeads[rn] = rl
		}
		if err := lRows.Err(); err != nil {
			return nil, nil, err
		}
	}

	inFocus := func(room string) bool {
		return len(focusRooms) == 0 || RoomMatchesPatterns(focusRooms, room)
	}

	const scanBatchSize = 500
	scannedMax := make(map[string]int64)
	var matched []Message
	var afterID int64
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		rows, err := s.db.QueryContext(ctx, base+" AND m.id > ? ORDER BY m.id LIMIT ?", append(args, afterID, scanBatchSize)...)
		if err != nil {
			return nil, nil, err
		}
		batch, err := s.scanMessages(rows, p)
		_ = rows.Close()
		if err != nil {
			return nil, nil, err
		}
		for _, m := range batch {
			afterID = m.ID
			if m.ID > scannedMax[m.Room] {
				scannedMax[m.Room] = m.ID
			}
			isReadOnly := !p.HasRoomPerm(m.Room, PermPost)
			if messageMatchesWait(m, roomLeads[m.Room], isReadOnly, inFocus(m.Room), p, mode) {
				matched = append(matched, m)
				if len(matched) >= maxWaitMessages {
					return matched, scannedMax, nil
				}
			}
		}
		if len(batch) < scanBatchSize {
			return matched, scannedMax, nil
		}
	}
}
