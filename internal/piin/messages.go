package piin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// The jump target and the room badge must agree, including for a message
// mentioning both the reader and everyone. Parameters are the reader's name twice.
const mentionsReaderSQL = `m.author != ? AND m.mentions_json != '[]' AND EXISTS (
	SELECT 1 FROM json_each(m.mentions_json) je WHERE LOWER(je.value) IN (LOWER(?), 'all')
)`

// ReadRoom reads messages from a room in either forward (SinceID/saved cursor) or tail (Latest/BeforeID) mode,
// optionally filtered by Kind (chat|ask_human).
func (s *Store) ReadRoom(p *Principal, room string, opts ReadOptions) (ReadResult, error) {
	s.Touch(p)
	if !ValidRoomName(room) {
		return ReadResult{}, fmt.Errorf("%w: invalid room name %q", ErrInvalidInput, room)
	}
	if !p.CanAccessRoom(room) || !p.HasPerm(PermRead) {
		return ReadResult{}, ErrForbidden
	}
	kind := NormalizeKind(opts.Kind)
	if kind != "" && !ValidKind(kind) {
		return ReadResult{}, fmt.Errorf("%w: invalid kind %q (expected chat|ask_human)", ErrInvalidInput, opts.Kind)
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = DefaultReadLim
	}
	if limit > MaxReadLimit {
		limit = MaxReadLimit
	}

	tx, err := s.db.Begin()
	if err != nil {
		return ReadResult{}, err
	}
	defer func() { _ = tx.Rollback() }()

	detail, err := getRoomDetailTx(tx, room)
	if err != nil {
		return ReadResult{}, err
	}

	var (
		savedCursor   int64
		savedBoardRev int64
	)
	err = tx.QueryRow(`SELECT last_read_id, last_board_rev FROM cursors WHERE principal = ? AND room = ?`, p.Name, room).Scan(&savedCursor, &savedBoardRev)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ReadResult{}, err
	}

	// Keep the ID boundary explicit so SQLite can seek into (room, id) even
	// when the requested page is far from the tail.
	query := selectMessages + ` WHERE room = ?`
	args := []any{room}
	if kind != "" {
		query += " AND kind = ?"
		args = append(args, kind)
	}
	reverse := opts.Latest || opts.BeforeID != nil
	if reverse {
		if opts.BeforeID != nil && *opts.BeforeID > 0 {
			query += " AND id < ?"
			args = append(args, *opts.BeforeID)
		}
		query += " ORDER BY id DESC"
	} else {
		since := savedCursor
		if opts.SinceID != nil {
			since = *opts.SinceID
		}
		query += " AND id > ? ORDER BY id ASC"
		args = append(args, since)
	}
	rows, err := tx.Query(query+" LIMIT ?", append(args, limit+1)...)
	if err != nil {
		return ReadResult{}, err
	}
	msgs, err := s.scanMessagesWithDB(tx, rows, p)
	_ = rows.Close()
	if err != nil {
		return ReadResult{}, err
	}

	hasMore := false
	if len(msgs) > limit {
		hasMore = true
		msgs = msgs[:limit]
	}
	if reverse {
		slices.Reverse(msgs)
	}

	newCursor := savedCursor
	boardChanged := detail.BoardRev > savedBoardRev || (detail.BoardRev == 0 && strings.TrimSpace(detail.Board) != "")
	// Never advance cursor on filtered views or when paging older history (BeforeID > 0).
	shouldAdvance := opts.AdvanceCursor && kind == "" && (opts.BeforeID == nil || *opts.BeforeID == 0)
	if shouldAdvance {
		if len(msgs) > 0 && msgs[len(msgs)-1].ID > newCursor {
			newCursor = msgs[len(msgs)-1].ID
		}
		if newCursor > savedCursor || detail.BoardRev > savedBoardRev {
			if err := advanceCursorWithBoardTx(tx, p.Name, room, newCursor, detail.BoardRev, nowUTC()); err != nil {
				return ReadResult{}, err
			}
		}
	}

	// A tail page can omit the first unread mention. Resolve it in this same
	// snapshot without fetching or acknowledging the intervening messages.
	var firstMention int64
	if opts.IncludeFirstUnreadMention && detail.ArchivedAt == "" {
		err = tx.QueryRow(`SELECT COALESCE(MIN(m.id), 0) FROM messages m
WHERE m.room = ? AND m.id > ? AND `+mentionsReaderSQL, room, newCursor, p.Name, p.Name).Scan(&firstMention)
		if err != nil {
			return ReadResult{}, err
		}
	}
	var openAsks int64
	_ = tx.QueryRow(`SELECT COUNT(1) FROM messages WHERE room = ? AND kind = 'ask_human' AND resolved_at = ''`, room).Scan(&openAsks)

	if err := tx.Commit(); err != nil {
		return ReadResult{}, err
	}
	return ReadResult{
		Room:                 detail,
		Messages:             msgs,
		Cursor:               newCursor,
		BoardChanged:         boardChanged,
		HasMore:              hasMore,
		OpenAsks:             openAsks,
		FirstUnreadMentionID: firstMention,
	}, nil
}

// MarkRead monotonically advances principal p's read cursor for room to lastReadID (or the room's latest ID when <= 0).
func (s *Store) MarkRead(p *Principal, room string, lastReadID int64) (int64, error) {
	return s.markRead(p, room, lastReadID, 0)
}

// An explicit board revision can be acknowledged without consuming a message
// that arrived after an empty room was rendered.
func (s *Store) markRead(p *Principal, room string, lastReadID, boardRev int64) (int64, error) {
	s.Touch(p)
	if !ValidRoomName(room) {
		return 0, fmt.Errorf("%w: invalid room name %q", ErrInvalidInput, room)
	}
	if !p.CanAccessRoom(room) || !p.HasPerm(PermRead) {
		return 0, ErrForbidden
	}

	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	detail, err := getRoomDetailTx(tx, room)
	if err != nil {
		return 0, err
	}
	var maxRoomID int64
	if err := tx.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM messages WHERE room = ?`, room).Scan(&maxRoomID); err != nil {
		return 0, err
	}
	target := lastReadID
	if (target <= 0 && boardRev <= 0) || target > maxRoomID {
		target = maxRoomID
	}
	if err := advanceCursorWithBoardTx(tx, p.Name, room, max(0, target), min(max(0, boardRev), detail.BoardRev), nowUTC()); err != nil {
		return 0, err
	}
	var current int64
	if err := tx.QueryRow(`SELECT last_read_id FROM cursors WHERE principal = ? AND room = ?`, p.Name, room).Scan(&current); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return current, nil
}

func advanceCursorWithBoardTx(tx *sql.Tx, principal, room string, msgID, boardRev int64, now string) error {
	_, err := tx.Exec(`
INSERT INTO cursors (principal, room, last_read_id, last_notified_id, last_board_rev, updated_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(principal, room) DO UPDATE SET
	last_read_id = MAX(cursors.last_read_id, excluded.last_read_id),
	last_notified_id = MAX(cursors.last_notified_id, excluded.last_read_id),
	last_board_rev = MAX(cursors.last_board_rev, excluded.last_board_rev),
	updated_at = excluded.updated_at
`, principal, room, msgID, msgID, boardRev, now)
	return err
}

func advanceNotifiedTx(tx *sql.Tx, principal, room string, msgID int64, now string) error {
	_, err := tx.Exec(`
INSERT INTO cursors (principal, room, last_read_id, last_notified_id, last_board_rev, updated_at)
VALUES (?, ?, 0, ?, 0, ?)
ON CONFLICT(principal, room) DO UPDATE SET
	last_notified_id = MAX(cursors.last_notified_id, excluded.last_notified_id),
	updated_at = excluded.updated_at
`, principal, room, msgID, now)
	return err
}

var clientMsgIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// Compare the original request even after its message is edited or its question closed.
func (s *Store) replayPost(tx *sql.Tx, p *Principal, room, key string, digest []byte) (Message, error) {
	var id int64
	var original []byte
	err := tx.QueryRow(`SELECT id, post_digest FROM messages
WHERE room = ? AND author = ? AND client_msg_id = ? AND client_msg_id != ''`, room, p.Name, key).Scan(&id, &original)
	if err != nil {
		return Message{}, err
	}
	if !bytes.Equal(original, digest) {
		return Message{}, fmt.Errorf("%w: client_msg_id already used for a different post", ErrConflict)
	}
	// A post-only credential can confirm its own write, but must not read
	// later edits or attachment metadata through a replay.
	if !p.HasRoomPerm(room, PermRead) {
		return Message{ID: id, Room: room, Author: p.Name, ClientMsgID: key}, nil
	}
	return s.getMessageByIDTx(tx, id)
}

// PostMessage appends a message to a room (creating the room automatically if allowed by ACL).
// When ResolvesID > 0, validates that the target is an open ask_human in the same room BEFORE inserting.
func (s *Store) PostMessage(p *Principal, in PostInput) (Message, error) {
	return s.postMessage(p, in, nil)
}

func (s *Store) postMessage(p *Principal, in PostInput, roster roomRoster) (Message, error) {
	s.Touch(p)
	if !ValidRoomName(in.Room) {
		return Message{}, fmt.Errorf("%w: invalid room name %q", ErrInvalidInput, in.Room)
	}
	if !p.HasRoomPerm(in.Room, PermPost) {
		return Message{}, ErrForbidden
	}
	body := strings.TrimSpace(in.Body)
	if len(body) > MaxMessageBytes {
		return Message{}, fmt.Errorf("%w: body exceeds %d bytes", ErrInvalidInput, MaxMessageBytes)
	}
	kind := NormalizeKind(in.Kind)
	if kind == "" {
		kind = KindChat
	}
	if !ValidKind(kind) {
		return Message{}, fmt.Errorf("%w: invalid kind %q (expected chat|ask_human)", ErrInvalidInput, in.Kind)
	}

	fileIDs := make([]string, 0, len(in.FileIDs))
	seenFiles := make(map[string]struct{}, len(in.FileIDs))
	for _, fid := range in.FileIDs {
		fid = strings.TrimSpace(fid)
		if fid == "" {
			continue
		}
		if _, ok := seenFiles[fid]; !ok {
			seenFiles[fid] = struct{}{}
			fileIDs = append(fileIDs, fid)
		}
	}
	if body == "" && len(fileIDs) == 0 {
		return Message{}, fmt.Errorf("%w: message body or file_ids required", ErrInvalidInput)
	}

	tx, err := s.db.Begin()
	if err != nil {
		return Message{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var digest []byte
	if in.ClientMsgID != "" {
		if !clientMsgIDPattern.MatchString(in.ClientMsgID) {
			return Message{}, fmt.Errorf("%w: invalid client_msg_id", ErrInvalidInput)
		}
		payload, _ := json.Marshal([]any{body, kind, fileIDs, in.ResolvesID})
		sum := sha256.Sum256(payload)
		digest = sum[:]
		if msg, err := s.replayPost(tx, p, in.Room, in.ClientMsgID, digest); !errors.Is(err, sql.ErrNoRows) {
			return msg, err
		}
	}

	if in.ResolvesID > 0 {
		var targetRoom, targetKind, resolvedAt string
		err := tx.QueryRow(`SELECT room, kind, resolved_at FROM messages WHERE id = ?`, in.ResolvesID).Scan(&targetRoom, &targetKind, &resolvedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return Message{}, fmt.Errorf("%w: resolves_id #%d not found", ErrNotFound, in.ResolvesID)
		}
		if err != nil {
			return Message{}, err
		}
		if targetRoom != in.Room {
			return Message{}, fmt.Errorf("%w: resolves_id #%d belongs to room #%s, not #%s", ErrInvalidInput, in.ResolvesID, targetRoom, in.Room)
		}
		if targetKind != KindAskHuman {
			return Message{}, fmt.Errorf("%w: resolves_id #%d is not an ask_human message", ErrInvalidInput, in.ResolvesID)
		}
		if resolvedAt != "" {
			return Message{}, fmt.Errorf("%w: resolves_id #%d is already resolved", ErrInvalidInput, in.ResolvesID)
		}
	}

	if err := s.ensureRoomTx(tx, in.Room); err != nil {
		return Message{}, err
	}
	var (
		archivedAt string
		roomLead   string
	)
	if err := tx.QueryRow(`SELECT archived_at, lead_agent FROM rooms WHERE name = ?`, in.Room).Scan(&archivedAt, &roomLead); err != nil {
		return Message{}, err
	}
	if archivedAt != "" {
		return Message{}, fmt.Errorf("%w: room #%s is archived; reopen before posting", ErrConflict, in.Room)
	}

	attachments := make([]AttachmentMeta, 0, len(fileIDs))
	for _, fid := range fileIDs {
		att, err := s.getAttachmentTx(tx, fid)
		if err != nil {
			return Message{}, fmt.Errorf("%w: attachment %q not found", ErrInvalidInput, fid)
		}
		if att.Room != in.Room {
			return Message{}, fmt.Errorf("%w: attachment %q belongs to another room", ErrForbidden, fid)
		}
		attachments = append(attachments, att)
	}

	mentions := extractRoomMentions(body, in.Room, roster)
	mentionsJSON, _ := json.Marshal(mentions)
	fileIDsJSON, _ := json.Marshal(fileIDs)
	now := nowUTC()

	res, err := tx.Exec(`
INSERT INTO messages (room, author, author_role, kind, body, mentions_json, file_ids_json, created_at, client_msg_id, post_digest)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, in.Room, p.Name, p.Role, kind, body, string(mentionsJSON), string(fileIDsJSON), now, in.ClientMsgID, digest)
	if err != nil {
		return Message{}, err
	}
	msgID, err := res.LastInsertId()
	if err != nil {
		return Message{}, err
	}

	var resolvedMsg *Message
	if in.ResolvesID > 0 {
		updated, err := s.resolveMessageTx(tx, p, in.Room, in.ResolvesID, now)
		if err != nil {
			return Message{}, err
		}
		resolvedMsg = updated
	}

	if err := tx.Commit(); err != nil {
		return Message{}, err
	}

	msg := Message{
		ID:          msgID,
		ClientMsgID: in.ClientMsgID,
		Room:        in.Room,
		Author:      p.Name,
		AuthorRole:  p.Role,
		Kind:        kind,
		Body:        body,
		Mentions:    mentions,
		Attachments: attachments,
		CreatedAt:   now,
	}
	s.publish(Event{Type: "message", Room: in.Room, RoomLead: roomLead, Message: &msg})
	if resolvedMsg != nil {
		s.publish(Event{Type: "resolved", Room: in.Room, Message: resolvedMsg})
	}
	return msg, nil
}

// ResolveMessage marks an ask_human message resolved (or re-opens if reopen=true).
func (s *Store) ResolveMessage(p *Principal, messageID int64, reopen bool) (Message, error) {
	s.Touch(p)
	if messageID <= 0 {
		return Message{}, fmt.Errorf("%w: invalid message id", ErrInvalidInput)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Message{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var room, kind string
	err = tx.QueryRow(`SELECT room, kind FROM messages WHERE id = ?`, messageID).Scan(&room, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	if err != nil {
		return Message{}, err
	}
	if !p.HasRoomPerm(room, PermPost) && !p.HasRoomPerm(room, PermAdmin) {
		return Message{}, ErrForbidden
	}
	if kind != KindAskHuman {
		return Message{}, fmt.Errorf("%w: only ask_human messages can be resolved", ErrInvalidInput)
	}

	if reopen {
		_, err = tx.Exec(`UPDATE messages SET resolved_by = '', resolved_at = '' WHERE id = ? AND kind = 'ask_human'`, messageID)
	} else {
		_, err = tx.Exec(`UPDATE messages SET resolved_by = ?, resolved_at = ? WHERE id = ? AND kind = 'ask_human'`, p.Name, nowUTC(), messageID)
	}
	if err != nil {
		return Message{}, err
	}

	msg, err := s.getMessageByIDTx(tx, messageID)
	if err != nil {
		return Message{}, err
	}
	if err := tx.Commit(); err != nil {
		return Message{}, err
	}
	s.publish(Event{Type: "resolved", Room: room, Message: &msg})
	return msg, nil
}

// EditMessage updates an existing message's body and/or kind.
// Authors with post permission may edit their own message's body or kind (chat | ask_human),
// except changing the kind of an already-resolved ask_human (which requires admin permission to preserve audit history).
// Admins may edit any accessible message's body and kind. Passing body == nil preserves the existing body.
func (s *Store) EditMessage(p *Principal, messageID int64, body *string, kind *string) (Message, error) {
	return s.editMessage(p, messageID, body, kind, nil)
}

func (s *Store) editMessage(p *Principal, messageID int64, body *string, kind *string, roster roomRoster) (Message, error) {
	s.Touch(p)
	if messageID <= 0 {
		return Message{}, fmt.Errorf("%w: invalid message id", ErrInvalidInput)
	}
	hasBody := body != nil
	hasKind := kind != nil && strings.TrimSpace(*kind) != ""
	if !hasBody && !hasKind {
		return Message{}, fmt.Errorf("%w: body or kind required", ErrInvalidInput)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Message{}, err
	}
	defer func() { _ = tx.Rollback() }()

	existing, err := s.getMessageByIDTx(tx, messageID)
	if err != nil {
		return Message{}, err
	}
	if !p.CanAccessRoom(existing.Room) {
		return Message{}, ErrForbidden
	}
	isAdmin := p.HasRoomPerm(existing.Room, PermAdmin)
	if !isAdmin && (existing.Author != p.Name || !p.HasRoomPerm(existing.Room, PermPost)) {
		return Message{}, ErrForbidden
	}

	cleanBody := existing.Body
	if hasBody {
		cleanBody = strings.TrimSpace(*body)
		if cleanBody == "" && len(existing.Attachments) == 0 {
			return Message{}, fmt.Errorf("%w: message body required", ErrInvalidInput)
		}
		if len(cleanBody) > MaxMessageBytes {
			return Message{}, fmt.Errorf("%w: body exceeds %d bytes", ErrInvalidInput, MaxMessageBytes)
		}
	}

	newKind := existing.Kind
	if hasKind {
		k := NormalizeKind(*kind)
		if !ValidKind(k) {
			return Message{}, fmt.Errorf("%w: invalid kind %q", ErrInvalidInput, *kind)
		}
		if k != existing.Kind && !isAdmin && existing.Kind == KindAskHuman && existing.ResolvedAt != "" {
			return Message{}, fmt.Errorf("%w: admin permission required to change kind of a resolved ask_human", ErrForbidden)
		}
		newKind = k
	}

	mentions := extractRoomMentions(cleanBody, existing.Room, roster)
	mentionsJSON, _ := json.Marshal(mentions)
	now := nowUTC()

	if existing.Kind == KindAskHuman && newKind != KindAskHuman {
		_, err = tx.Exec(
			`UPDATE messages SET body = ?, kind = ?, mentions_json = ?, resolved_by = '', resolved_at = '', edited_at = ? WHERE id = ?`,
			cleanBody, newKind, string(mentionsJSON), now, messageID,
		)
	} else {
		_, err = tx.Exec(
			`UPDATE messages SET body = ?, kind = ?, mentions_json = ?, edited_at = ? WHERE id = ?`,
			cleanBody, newKind, string(mentionsJSON), now, messageID,
		)
	}
	if err != nil {
		return Message{}, err
	}

	msg, err := s.getMessageByIDTx(tx, messageID)
	if err != nil {
		return Message{}, err
	}
	if err := tx.Commit(); err != nil {
		return Message{}, err
	}
	s.publish(Event{Type: "message_updated", Room: msg.Room, Message: &msg})
	return msg, nil
}

// DeleteMessage deletes a single message (admins: any accessible message; authors: own message).
func (s *Store) DeleteMessage(p *Principal, messageID int64) (string, error) {
	s.Touch(p)
	if messageID <= 0 {
		return "", fmt.Errorf("%w: invalid message id", ErrInvalidInput)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()

	var room, author string
	err = tx.QueryRow(`SELECT room, author FROM messages WHERE id = ?`, messageID).Scan(&room, &author)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if !p.CanAccessRoom(room) {
		return "", ErrForbidden
	}
	if !p.HasRoomPerm(room, PermAdmin) && (author != p.Name || !p.HasRoomPerm(room, PermPost)) {
		return "", ErrForbidden
	}

	if _, err := tx.Exec(`DELETE FROM messages WHERE id = ?`, messageID); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	s.publish(Event{Type: "message_deleted", Room: room, MessageID: messageID})
	return room, nil
}

const maxSearchLimit = 100

// SearchMessages searches message bodies across rooms accessible to p (optional room & kind filters).
func (s *Store) SearchMessages(p *Principal, query, room, kind string, limit int) ([]Message, error) {
	if limit <= 0 {
		limit = 20
	}
	return s.searchMessages(context.Background(), p, query, room, kind, min(limit, maxSearchLimit), 0)
}

func (s *Store) searchMessages(ctx context.Context, p *Principal, query, room, kind string, limit int, beforeID int64) ([]Message, error) {
	s.Touch(p)
	if !p.HasPerm(PermRead) {
		return nil, ErrForbidden
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, fmt.Errorf("%w: search query required", ErrInvalidInput)
	}
	if kind = NormalizeKind(kind); kind != "" && !ValidKind(kind) {
		return nil, fmt.Errorf("%w: invalid kind %q", ErrInvalidInput, kind)
	}
	var allowed []string
	if room = strings.ToLower(strings.TrimSpace(room)); room != "" {
		if !ValidRoomName(room) {
			return nil, fmt.Errorf("%w: invalid room name %q", ErrInvalidInput, room)
		}
		if !p.CanAccessRoom(room) {
			return nil, ErrForbidden
		}
		allowed = []string{room}
	} else {
		var err error
		allowed, err = s.allowedRooms(p, nil)
		if err != nil {
			return nil, err
		}
	}
	if len(allowed) == 0 {
		return []Message{}, nil
	}

	args := make([]any, 0, len(allowed)+4)
	for _, r := range allowed {
		args = append(args, r)
	}
	where := fmt.Sprintf("room IN (%s)", sqlInPlaceholders(len(allowed)))
	if beforeID > 0 {
		where += " AND id < ?"
		args = append(args, beforeID)
	}
	if kind != "" {
		where += " AND kind = ?"
		args = append(args, kind)
	}
	where += " AND INSTR(LOWER(body), LOWER(?)) > 0"
	args = append(args, q, limit)

	sqlQuery := fmt.Sprintf(selectMessages+`
WHERE %s
ORDER BY id DESC
LIMIT ?
`, where)
	rows, err := s.db.QueryContext(ctx, sqlQuery, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return s.scanMessages(rows, p)
}

// ListOpenQuestions returns unresolved ask_human messages across active (non-archived) rooms visible to p, filtered in SQL.
func (s *Store) ListOpenQuestions(p *Principal) ([]Message, error) {
	s.Touch(p)
	if !p.HasPerm(PermRead) {
		return nil, ErrForbidden
	}
	allowed, err := s.allowedActiveRooms(p, nil)
	if err != nil {
		return nil, err
	}
	if len(allowed) == 0 {
		return []Message{}, nil
	}

	args := make([]any, 0, len(allowed))
	for _, r := range allowed {
		args = append(args, r)
	}
	query := fmt.Sprintf(selectMessages+`
WHERE room IN (%s) AND kind = 'ask_human' AND resolved_at = ''
ORDER BY id DESC
LIMIT 100
`, sqlInPlaceholders(len(allowed)))

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return s.scanMessages(rows, p)
}

func (s *Store) resolveMessageTx(tx *sql.Tx, p *Principal, room string, messageID int64, now string) (*Message, error) {
	res, err := tx.Exec(
		`UPDATE messages SET resolved_by = ?, resolved_at = ? WHERE id = ? AND room = ? AND kind = 'ask_human' AND resolved_at = ''`,
		p.Name, now, messageID, room,
	)
	if err != nil {
		return nil, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return nil, nil
	}
	m, err := s.getMessageByIDTx(tx, messageID)
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// UpdateBoard atomically updates the pinned Markdown board using optimistic concurrency (expectedRev).
// Room metadata (topic, project, autonomy, lead_agent) is updated exclusively via UpdateRoomSettings.
func (s *Store) UpdateBoard(p *Principal, room, content string, expectedRev int64) (BoardUpdateResult, error) {
	s.Touch(p)
	if !ValidRoomName(room) {
		return BoardUpdateResult{}, fmt.Errorf("%w: invalid room name %q", ErrInvalidInput, room)
	}
	if !p.HasRoomPerm(room, PermBoard) {
		return BoardUpdateResult{}, ErrForbidden
	}
	if len(content) > MaxBoardBytes {
		return BoardUpdateResult{}, fmt.Errorf("%w: board exceeds %d bytes", ErrInvalidInput, MaxBoardBytes)
	}

	tx, err := s.db.Begin()
	if err != nil {
		return BoardUpdateResult{}, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := s.ensureRoomTx(tx, room); err != nil {
		return BoardUpdateResult{}, err
	}
	var archivedAt string
	if err := tx.QueryRow(`SELECT archived_at FROM rooms WHERE name = ?`, room).Scan(&archivedAt); err != nil {
		return BoardUpdateResult{}, err
	}
	if archivedAt != "" {
		return BoardUpdateResult{}, fmt.Errorf("%w: room #%s is archived; reopen before editing board", ErrConflict, room)
	}

	now := nowUTC()
	res, err := tx.Exec(
		`UPDATE rooms SET board = ?, board_rev = board_rev + 1, board_updated_by = ?, board_updated_at = ? WHERE name = ? AND board_rev = ?`,
		content, p.Name, now, room, expectedRev,
	)
	if err != nil {
		return BoardUpdateResult{}, err
	}

	affected, _ := res.RowsAffected()
	detail, err := getRoomDetailTx(tx, room)
	if err != nil {
		return BoardUpdateResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return BoardUpdateResult{}, err
	}

	if affected == 0 {
		return BoardUpdateResult{OK: false, Conflict: true, Room: detail}, nil
	}

	s.publish(Event{Type: "board", Room: room, RoomInfo: &detail})
	return BoardUpdateResult{OK: true, Room: detail}, nil
}
