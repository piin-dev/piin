package piin

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// inferSubroomDefaultsTx inherits project, autonomy, and lead_agent at creation time from the
// longest existing exact ancestor room (e.g. "piik-bod" or "piik-ui-docs" inherits from "piik-ui"
// or "piik"). Inheriting autonomy & lead_agent ensures sub-rooms cannot weaken the project boundary.
func inferSubroomDefaultsTx(tx *sql.Tx, name string) (project, autonomy, leadAgent string) {
	autonomy = AutonomyAskOnMajor
	for idx := strings.LastIndexByte(name, '-'); idx > 0; idx = strings.LastIndexByte(name[:idx], '-') {
		prefix := name[:idx]
		var p, a, l string
		if err := tx.QueryRow(`SELECT project, autonomy, lead_agent FROM rooms WHERE name = ?`, prefix).Scan(&p, &a, &l); err == nil {
			a = NormalizeAutonomy(a)
			if !ValidAutonomy(a) {
				a = AutonomyAskOnMajor
			}
			return p, a, l
		}
	}
	return "", autonomy, ""
}

// findRoomParent returns the longest existing '-' ancestor slug of name, or "" if none exists.
func findRoomParent(name string, existing map[string]struct{}) string {
	for idx := strings.LastIndexByte(name, '-'); idx > 0; idx = strings.LastIndexByte(name[:idx], '-') {
		prefix := name[:idx]
		if _, ok := existing[prefix]; ok {
			return prefix
		}
	}
	return ""
}

func (s *Store) ensureRoomTx(tx *sql.Tx, name string) error {
	var exists int
	if err := tx.QueryRow(`SELECT COUNT(1) FROM rooms WHERE name = ?`, name).Scan(&exists); err != nil {
		return err
	}
	if exists > 0 {
		return nil
	}
	project, autonomy, leadAgent := inferSubroomDefaultsTx(tx, name)
	_, err := tx.Exec(
		`INSERT OR IGNORE INTO rooms (name, project, topic, autonomy, lead_agent, board, board_rev, created_at) VALUES (?, ?, '', ?, ?, '', 0, ?)`,
		name, project, autonomy, leadAgent, nowUTC(),
	)
	return err
}

func (s *Store) allRoomNames() ([]string, error) {
	rows, err := s.db.Query(`SELECT name FROM rooms`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// allowedRooms returns existing room names accessible by p (optionally intersected with filterRooms).
func (s *Store) allowedRooms(p *Principal, filterRooms []string) ([]string, error) {
	all, err := s.allRoomNames()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(all))
	for _, name := range all {
		if !p.CanAccessRoom(name) {
			continue
		}
		if len(filterRooms) > 0 && !RoomMatchesPatterns(filterRooms, name) {
			continue
		}
		out = append(out, name)
	}
	return out, nil
}

// CreateRoom creates a room idempotently (returns created=false and the existing detail unchanged if it already exists).
// Use UpdateRoomSettings (PATCH /api/rooms/{room}) to modify metadata on an existing room.
func (s *Store) CreateRoom(p *Principal, in RoomUpsertInput) (RoomDetail, bool, error) {
	s.Touch(p)
	name := strings.ToLower(strings.TrimSpace(in.Name))
	if !ValidRoomName(name) {
		return RoomDetail{}, false, fmt.Errorf("%w: invalid room name %q", ErrInvalidInput, in.Name)
	}
	if !p.HasRoomPerm(name, PermAdmin) && !p.HasRoomPerm(name, PermBoard) && !p.HasRoomPerm(name, PermPost) {
		return RoomDetail{}, false, ErrForbidden
	}
	var parsedAutonomy string
	if in.Autonomy != nil && strings.TrimSpace(*in.Autonomy) != "" {
		if !ValidAutonomy(*in.Autonomy) {
			return RoomDetail{}, false, fmt.Errorf("%w: invalid autonomy %q", ErrInvalidInput, *in.Autonomy)
		}
		parsedAutonomy = NormalizeAutonomy(*in.Autonomy)
	}
	var parsedLead *string
	if in.LeadAgent != nil {
		norm, err := normalizeLeadAgent(*in.LeadAgent)
		if err != nil {
			return RoomDetail{}, false, err
		}
		parsedLead = &norm
	}
	if in.Board != nil && len(*in.Board) > MaxBoardBytes {
		return RoomDetail{}, false, fmt.Errorf("%w: board exceeds %d bytes", ErrInvalidInput, MaxBoardBytes)
	}

	tx, err := s.db.Begin()
	if err != nil {
		return RoomDetail{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

	if existing, err := getRoomDetailTx(tx, name); err == nil {
		return existing, false, nil
	} else if err != ErrNotFound {
		return RoomDetail{}, false, err
	}

	defProject, defAutonomy, defLead := inferSubroomDefaultsTx(tx, name)
	initialBoard := ""
	if in.Board != nil && *in.Board != "" {
		if !p.HasRoomPerm(name, PermBoard) && !p.HasRoomPerm(name, PermAdmin) {
			return RoomDetail{}, false, fmt.Errorf("%w: board permission required to set initial board", ErrForbidden)
		}
		initialBoard = *in.Board
	}
	autonomy := defAutonomy
	if parsedAutonomy != "" && parsedAutonomy != defAutonomy {
		if !p.HasRoomPerm(name, PermAdmin) {
			return RoomDetail{}, false, fmt.Errorf("%w: admin permission required to set autonomy", ErrForbidden)
		}
		autonomy = parsedAutonomy
	}
	leadAgent := defLead
	if parsedLead != nil && *parsedLead != defLead {
		if !p.HasRoomPerm(name, PermAdmin) {
			return RoomDetail{}, false, fmt.Errorf("%w: admin permission required to set lead_agent", ErrForbidden)
		}
		leadAgent = *parsedLead
	}
	project := defProject
	if in.Project != nil {
		project = normalizeProjectName(*in.Project)
	}
	topic := ""
	if in.Topic != nil {
		topic = truncateUTF8(strings.TrimSpace(*in.Topic), 200)
	}
	now := nowUTC()
	rev := int64(0)
	updatedBy, updatedAt := "", ""
	if initialBoard != "" {
		rev = 1
		updatedBy = p.Name
		updatedAt = now
	}
	_, err = tx.Exec(
		`INSERT INTO rooms (name, project, topic, autonomy, lead_agent, board, board_rev, board_updated_by, board_updated_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		name, project, topic, autonomy, leadAgent, initialBoard, rev, updatedBy, updatedAt, now,
	)
	if err != nil {
		return RoomDetail{}, false, err
	}
	detail, err := getRoomDetailTx(tx, name)
	if err != nil {
		return RoomDetail{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return RoomDetail{}, false, err
	}
	s.publish(Event{Type: "room", Room: name, RoomInfo: &detail})
	return detail, true, nil
}

// CreateOrUpdateRoom creates a room or updates an existing room's metadata via UpdateRoomSettings.
func (s *Store) CreateOrUpdateRoom(p *Principal, in RoomUpsertInput) (RoomDetail, error) {
	detail, created, err := s.CreateRoom(p, in)
	if err != nil || created {
		return detail, err
	}
	if in.Topic == nil && in.Autonomy == nil && in.LeadAgent == nil && in.Project == nil {
		return detail, nil
	}
	return s.UpdateRoomSettings(p, detail.Name, in.Topic, in.Autonomy, in.LeadAgent, in.Project)
}

// UpdateRoomSettings is the single writer for project, topic, autonomy, and lead_agent on an existing room.
func (s *Store) UpdateRoomSettings(p *Principal, name string, topic *string, autonomy *string, leadAgent *string, project *string) (RoomDetail, error) {
	s.Touch(p)
	name = strings.ToLower(strings.TrimSpace(name))
	if !ValidRoomName(name) {
		return RoomDetail{}, fmt.Errorf("%w: invalid room name", ErrInvalidInput)
	}
	if !p.CanAccessRoom(name) {
		return RoomDetail{}, ErrForbidden
	}
	var parsedAutonomy string
	if autonomy != nil && strings.TrimSpace(*autonomy) != "" {
		if !ValidAutonomy(*autonomy) {
			return RoomDetail{}, fmt.Errorf("%w: invalid autonomy %q", ErrInvalidInput, *autonomy)
		}
		if !p.HasRoomPerm(name, PermAdmin) {
			return RoomDetail{}, fmt.Errorf("%w: admin permission required to change autonomy", ErrForbidden)
		}
		parsedAutonomy = NormalizeAutonomy(*autonomy)
	}
	var parsedLead *string
	if leadAgent != nil {
		norm, err := normalizeLeadAgent(*leadAgent)
		if err != nil {
			return RoomDetail{}, err
		}
		if !p.HasRoomPerm(name, PermAdmin) {
			return RoomDetail{}, fmt.Errorf("%w: admin permission required to change lead_agent", ErrForbidden)
		}
		parsedLead = &norm
	}
	if (topic != nil || project != nil) && !p.HasRoomPerm(name, PermBoard) && !p.HasRoomPerm(name, PermAdmin) {
		return RoomDetail{}, ErrForbidden
	}

	tx, err := s.db.Begin()
	if err != nil {
		return RoomDetail{}, err
	}
	defer func() { _ = tx.Rollback() }()

	detail, err := getRoomDetailTx(tx, name)
	if err != nil {
		return RoomDetail{}, err
	}
	newProject := detail.Project
	if project != nil {
		newProject = normalizeProjectName(*project)
	}
	newTopic := detail.Topic
	if topic != nil {
		newTopic = truncateUTF8(strings.TrimSpace(*topic), 200)
	}
	newAutonomy := detail.Autonomy
	if parsedAutonomy != "" {
		newAutonomy = parsedAutonomy
	}
	newLead := detail.LeadAgent
	if parsedLead != nil {
		newLead = *parsedLead
	}
	if _, err := tx.Exec(`UPDATE rooms SET project = ?, topic = ?, autonomy = ?, lead_agent = ? WHERE name = ?`, newProject, newTopic, newAutonomy, newLead, name); err != nil {
		return RoomDetail{}, err
	}
	detail.Project = newProject
	detail.Topic = newTopic
	detail.Autonomy = newAutonomy
	detail.LeadAgent = newLead
	if err := tx.Commit(); err != nil {
		return RoomDetail{}, err
	}
	s.publish(Event{Type: "room", Room: name, RoomInfo: &detail})
	return detail, nil
}

// ListRooms lists all rooms visible to p with derived parent, permissions, unread counts, open asks, and active agents.
func (s *Store) ListRooms(p *Principal) ([]RoomSummary, error) {
	s.Touch(p)
	if !p.HasPerm(PermRead) {
		return nil, ErrForbidden
	}

	allowed, err := s.allowedRooms(p, nil)
	if err != nil {
		return nil, err
	}
	if len(allowed) == 0 {
		return []RoomSummary{}, nil
	}

	allowedSet := make(map[string]struct{}, len(allowed))
	args := make([]any, 0, len(allowed)+1)
	args = append(args, p.Name)
	for _, r := range allowed {
		allowedSet[r] = struct{}{}
		args = append(args, r)
	}

	query := fmt.Sprintf(`
SELECT
	r.name,
	r.project,
	r.topic,
	r.autonomy,
	r.lead_agent,
	r.board_rev,
	r.board_updated_by,
	r.board_updated_at,
	COALESCE((SELECT MAX(m.id) FROM messages m WHERE m.room = r.name), 0) AS last_msg_id,
	COALESCE((SELECT m.created_at FROM messages m WHERE m.room = r.name ORDER BY m.id DESC LIMIT 1), '') AS last_msg_at,
	COALESCE((SELECT COUNT(1) FROM messages m WHERE m.room = r.name AND m.id > COALESCE(c.last_read_id, 0)), 0) AS unread_cnt,
	COALESCE((SELECT COUNT(1) FROM messages m WHERE m.room = r.name AND m.kind = 'ask_human' AND m.resolved_at = ''), 0) AS open_q
FROM rooms r
LEFT JOIN cursors c ON c.room = r.name AND c.principal = ?
WHERE r.name IN (%s)
ORDER BY last_msg_id DESC, r.name ASC
`, sqlInPlaceholders(len(allowed)))

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	out := make([]RoomSummary, 0, len(allowed))
	for rows.Next() {
		var r RoomSummary
		if err := rows.Scan(
			&r.Name, &r.Project, &r.Topic, &r.Autonomy, &r.LeadAgent, &r.BoardRev, &r.BoardUpdatedBy, &r.BoardUpdatedAt,
			&r.LastMessageID, &r.LastMessageAt, &r.UnreadCount, &r.OpenQuestions,
		); err != nil {
			_ = rows.Close()
			return nil, err
		}
		r.Parent = findRoomParent(r.Name, allowedSet)
		r.CanBoard = p.HasRoomPerm(r.Name, PermBoard)
		r.ReadOnly = !p.HasRoomPerm(r.Name, PermPost) && !r.CanBoard
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	// Lock hubMu briefly AFTER DB iteration completes.
	s.hubMu.Lock()
	for i := range out {
		out[i].ActiveAgents = s.presenceLocked(p, out[i].Name, allowed)
	}
	s.hubMu.Unlock()
	return out, nil
}

// GetOverview returns a single-shot, ACL-scoped cross-room dashboard payload with truncated board previews.
func (s *Store) GetOverview(p *Principal) (OverviewResult, error) {
	summaries, err := s.ListRooms(p)
	if err != nil {
		return OverviewResult{}, err
	}
	openQuestions, err := s.ListOpenQuestions(p)
	if err != nil {
		return OverviewResult{}, err
	}
	res := OverviewResult{
		Rooms:           make([]OverviewRoom, 0, len(summaries)),
		Presence:        s.Presence(p),
		OpenQuestions:   openQuestions,
		RecentDecisions: []Message{},
		RecentMedia:     []AttachmentMeta{},
	}
	if len(summaries) == 0 {
		return res, nil
	}

	args := make([]any, len(summaries))
	for i, r := range summaries {
		args[i] = r.Name
	}
	ph := sqlInPlaceholders(len(summaries))

	boards := make(map[string]string, len(summaries))
	bRows, err := s.db.Query(fmt.Sprintf(`SELECT name, board FROM rooms WHERE name IN (%s)`, ph), args...)
	if err != nil {
		return OverviewResult{}, err
	}
	for bRows.Next() {
		var name, board string
		if err := bRows.Scan(&name, &board); err != nil {
			_ = bRows.Close()
			return OverviewResult{}, err
		}
		boards[name] = truncateUTF8(board, OverviewBoardMax)
	}
	if err := bRows.Err(); err != nil {
		_ = bRows.Close()
		return OverviewResult{}, err
	}
	_ = bRows.Close()

	for _, r := range summaries {
		res.Rooms = append(res.Rooms, OverviewRoom{
			RoomSummary: r,
			Board:       boards[r.Name],
		})
	}

	dRows, err := s.db.Query(fmt.Sprintf(`
SELECT id, room, author, kind, body, mentions_json, file_ids_json, resolved_by, resolved_at, edited_at, created_at
FROM messages
WHERE room IN (%s) AND kind = 'decision'
ORDER BY id DESC
LIMIT 8
`, ph), args...)
	if err != nil {
		return OverviewResult{}, err
	}
	decisions, err := s.scanMessages(dRows, p)
	_ = dRows.Close()
	if err != nil {
		return OverviewResult{}, err
	}
	if decisions != nil {
		res.RecentDecisions = decisions
	}

	aRows, err := s.db.Query(fmt.Sprintf(`
SELECT id, room, uploader, filename, mime_type, size_bytes, sha256, created_at
FROM attachments
WHERE room IN (%s)
ORDER BY created_at DESC
LIMIT 24
`, ph), args...)
	if err != nil {
		return OverviewResult{}, err
	}
	for aRows.Next() {
		var a AttachmentMeta
		if err := aRows.Scan(&a.ID, &a.Room, &a.Uploader, &a.Filename, &a.MIMEType, &a.SizeBytes, &a.SHA256, &a.CreatedAt); err != nil {
			_ = aRows.Close()
			return OverviewResult{}, err
		}
		a.IsImage = IsSafeInlineImage(a.MIMEType)
		if a.IsImage {
			res.RecentMedia = append(res.RecentMedia, a)
			if len(res.RecentMedia) >= 9 {
				break
			}
		}
	}
	if err := aRows.Err(); err != nil {
		_ = aRows.Close()
		return OverviewResult{}, err
	}
	_ = aRows.Close()

	return res, nil
}

// ClearRoomMessages removes messages from a room (admin-only), preserving the room and its pinned whiteboard.
func (s *Store) ClearRoomMessages(p *Principal, room string, keepDecisions bool) (int64, error) {
	s.Touch(p)
	if !ValidRoomName(room) {
		return 0, fmt.Errorf("%w: invalid room name %q", ErrInvalidInput, room)
	}
	if !p.HasRoomPerm(room, PermAdmin) {
		return 0, ErrForbidden
	}

	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := getRoomDetailTx(tx, room); err != nil {
		return 0, err
	}

	var res sql.Result
	if keepDecisions {
		res, err = tx.Exec(`DELETE FROM messages WHERE room = ? AND kind != 'decision'`, room)
	} else {
		res, err = tx.Exec(`DELETE FROM messages WHERE room = ?`, room)
	}
	if err != nil {
		return 0, err
	}
	deleted, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	s.publish(Event{Type: "room_cleared", Room: room})
	return deleted, nil
}

// DeleteRoom permanently deletes a room, its messages/cursors/attachment metadata, and disk files (admin-only).
func (s *Store) DeleteRoom(p *Principal, room string) error {
	s.Touch(p)
	if !ValidRoomName(room) {
		return fmt.Errorf("%w: invalid room name %q", ErrInvalidInput, room)
	}
	if !p.HasRoomPerm(room, PermAdmin) {
		return ErrForbidden
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := getRoomDetailTx(tx, room); err != nil {
		return err
	}
	var fileIDs []string
	if aRows, qErr := tx.Query(`SELECT id FROM attachments WHERE room = ?`, room); qErr == nil {
		for aRows.Next() {
			var id string
			if aRows.Scan(&id) == nil && id != "" {
				fileIDs = append(fileIDs, id)
			}
		}
		_ = aRows.Close()
	}
	if _, err := tx.Exec(`DELETE FROM rooms WHERE name = ?`, room); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, id := range fileIDs {
		_ = os.Remove(filepath.Join(s.filesDir, id))
	}
	s.publish(Event{Type: "room_deleted", Room: room})
	return nil
}
