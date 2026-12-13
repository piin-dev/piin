package piin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

// Room autonomy modes express how much agents should digest internally vs escalate to the human.
const (
	AutonomyAutonomous = "autonomous"
	AutonomyViaLead    = "via-lead"
	AutonomyAskOnMajor = "ask-on-major"
	AutonomyHandsOn    = "hands-on"
)

// Message kinds keep the timeline scannable without inventing heavy workflow states.
const (
	KindChat     = "chat"
	KindDecision = "decision"
	KindAskHuman = "ask_human"
)

const (
	MaxMessageBytes   = 32 * 1024
	MaxBoardBytes     = 64 * 1024
	DefaultMaxFile    = 10 * 1024 * 1024  // 10 MiB per file
	DefaultMaxStorage = 512 * 1024 * 1024 // 512 MiB total attachments quota
	MaxReadLimit      = 200
	DefaultReadLim    = 50
	PresenceTTL       = 10 * time.Minute
)

var mentionRe = regexp.MustCompile(`(?:^|[^a-zA-Z0-9._-])@([a-z0-9][a-z0-9._-]{0,31})`)

var (
	ErrForbidden     = errors.New("forbidden")
	ErrNotFound      = errors.New("not found")
	ErrInvalidInput  = errors.New("invalid input")
	ErrFileTooLarge  = errors.New("file too large")
	ErrStorageFull   = errors.New("attachment storage quota exceeded")
	ErrBoardConflict = errors.New("board revision conflict")
)

// RoomSummary is returned by ListRooms.
type RoomSummary struct {
	Name           string          `json:"name"`
	Project        string          `json:"project,omitempty"`
	Topic          string          `json:"topic"`
	Autonomy       string          `json:"autonomy"`
	LeadAgent      string          `json:"lead_agent,omitempty"`
	BoardRev       int64           `json:"board_rev"`
	BoardUpdatedBy string          `json:"board_updated_by,omitempty"`
	BoardUpdatedAt string          `json:"board_updated_at,omitempty"`
	LastMessageID  int64           `json:"last_message_id"`
	LastMessageAt  string          `json:"last_message_at,omitempty"`
	UnreadCount    int64           `json:"unread_count"`
	OpenQuestions  int64           `json:"open_questions"`
	ReadOnly       bool            `json:"read_only,omitempty"`
	ActiveAgents   []PresenceEntry `json:"active_agents,omitempty"`
}

// OverviewRoom extends RoomSummary with the room's pinned Markdown whiteboard for dashboard cards.
type OverviewRoom struct {
	RoomSummary
	Board string `json:"board"`
}

// OverviewResult aggregates cross-room workflows, presence, open questions, decisions, and visual artifacts.
type OverviewResult struct {
	Rooms           []OverviewRoom   `json:"rooms"`
	Presence        []PresenceEntry  `json:"presence"`
	OpenQuestions   []Message        `json:"open_questions"`
	RecentDecisions []Message        `json:"recent_decisions"`
	RecentMedia     []AttachmentMeta `json:"recent_media"`
}

// RoomDetail holds full room metadata including the pinned Markdown board.
type RoomDetail struct {
	Name           string `json:"name"`
	Project        string `json:"project,omitempty"`
	Topic          string `json:"topic"`
	Autonomy       string `json:"autonomy"`
	LeadAgent      string `json:"lead_agent,omitempty"`
	Board          string `json:"board"`
	BoardRev       int64  `json:"board_rev"`
	BoardUpdatedBy string `json:"board_updated_by,omitempty"`
	BoardUpdatedAt string `json:"board_updated_at,omitempty"`
	CreatedAt      string `json:"created_at"`
}

// AttachmentMeta describes an uploaded file attached to a room/message.
type AttachmentMeta struct {
	ID        string `json:"id"`
	Room      string `json:"room"`
	Uploader  string `json:"uploader"`
	Filename  string `json:"filename"`
	MIMEType  string `json:"mime_type"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
	CreatedAt string `json:"created_at"`
	IsImage   bool   `json:"is_image"`
}

// Message is a single append-only entry in a room timeline.
type Message struct {
	ID          int64            `json:"id"`
	Room        string           `json:"room"`
	Author      string           `json:"author"`
	Kind        string           `json:"kind"`
	Body        string           `json:"body"`
	Mentions    []string         `json:"mentions,omitempty"`
	Attachments []AttachmentMeta `json:"attachments,omitempty"`
	ResolvedBy  string           `json:"resolved_by,omitempty"`
	ResolvedAt  string           `json:"resolved_at,omitempty"`
	EditedAt    string           `json:"edited_at,omitempty"`
	CreatedAt   string           `json:"created_at"`
}

// ReadResult is returned by ReadRoom.
type ReadResult struct {
	Room     RoomDetail `json:"room"`
	Messages []Message  `json:"messages"`
	Cursor   int64      `json:"cursor"`
	HasMore  bool       `json:"has_more"`
	OpenAsks int64      `json:"open_questions"`
}

// ReadOptions selects incremental forward read (SinceID/cursor) or newest-first tail paging (Latest/BeforeID).
type ReadOptions struct {
	SinceID       *int64
	BeforeID      *int64
	Latest        bool
	Limit         int
	AdvanceCursor bool
}

// BoardUpdateResult reports either a committed board update or an optimistic concurrency conflict.
type BoardUpdateResult struct {
	OK       bool       `json:"ok"`
	Conflict bool       `json:"conflict,omitempty"`
	Room     RoomDetail `json:"room"`
}

// PresenceEntry captures live or recent activity of a principal.
type PresenceEntry struct {
	Name     string   `json:"name"`
	Role     string   `json:"role"`
	Status   string   `json:"status"` // "listening" | "active"
	Rooms    []string `json:"rooms,omitempty"`
	LastSeen string   `json:"last_seen"`
}

// Event is pushed over live SSE streams and wakes up MCP wait calls.
type Event struct {
	Type      string          `json:"type"` // "message" | "message_updated" | "message_deleted" | "room_cleared" | "room_deleted" | "board" | "room" | "resolved" | "presence"
	Room      string          `json:"room,omitempty"`
	Message   *Message        `json:"message,omitempty"`
	MessageID int64           `json:"message_id,omitempty"`
	RoomInfo  *RoomDetail     `json:"room_info,omitempty"`
	Presence  []PresenceEntry `json:"presence,omitempty"`
}

// Subscription represents a live stream subscription whose Done channel closes if the client falls behind.
type Subscription struct {
	Events <-chan Event
	Done   <-chan struct{}
	Cancel func()
}

type presenceState struct {
	name      string
	role      string
	principal *Principal
	lastSeen  time.Time
	listeners map[int64][]string // subID -> watched rooms (empty = all allowed)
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

// ValidRoomPattern checks whether pat is a valid room slug or "<slug>-*" sub-room prefix pattern.
func ValidRoomPattern(pat string) bool {
	if strings.HasSuffix(pat, "-*") {
		return ValidRoomName(strings.TrimSuffix(pat, "-*"))
	}
	return ValidRoomName(pat)
}

// CanSubscribeRoomPattern reports whether p is permitted to subscribe to an exact room or "<slug>-*" pattern.
func (p *Principal) CanSubscribeRoomPattern(pat string) bool {
	if !ValidRoomPattern(pat) {
		return false
	}
	if strings.HasSuffix(pat, "-*") {
		prefix := strings.TrimSuffix(pat, "*")
		return p.CanAccessRoom(prefix + "x")
	}
	return p.CanAccessRoom(pat)
}

func roomMatchesPatterns(patterns []string, room string) bool {
	for _, pat := range patterns {
		if matchGlob(pat, room) {
			return true
		}
	}
	return false
}

func (sub *subscriber) signalOverflow() {
	sub.doneOnce.Do(func() { close(sub.done) })
}

// Store owns persistent SQLite state, disk attachments, and the in-memory live hub.
type Store struct {
	db              *sql.DB
	dbPath          string
	filesDir        string
	maxFileBytes    int64
	maxStorageBytes int64

	hubMu       sync.Mutex
	nextSubID   int64
	subscribers map[int64]*subscriber
	presence    map[string]*presenceState
}

// StoreOptions configures Store initialization.
type StoreOptions struct {
	DBPath          string
	FilesDir        string
	MaxFileBytes    int64
	MaxStorageBytes int64
}

// OpenStore opens (and migrates) the SQLite database and attachment directory.
func OpenStore(opts StoreOptions) (*Store, error) {
	if opts.DBPath == "" {
		return nil, fmt.Errorf("%w: db path required", ErrInvalidInput)
	}
	if opts.FilesDir == "" {
		opts.FilesDir = filepath.Join(filepath.Dir(opts.DBPath), "files")
	}
	if opts.MaxFileBytes <= 0 {
		opts.MaxFileBytes = DefaultMaxFile
	}
	if opts.MaxStorageBytes <= 0 {
		opts.MaxStorageBytes = DefaultMaxStorage
	}
	if err := os.MkdirAll(filepath.Dir(opts.DBPath), 0o700); err != nil {
		return nil, fmt.Errorf("create db dir: %w", err)
	}
	if err := os.MkdirAll(opts.FilesDir, 0o700); err != nil {
		return nil, fmt.Errorf("create files dir: %w", err)
	}

	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_pragma=journal_size_limit(67108864)", filepath.ToSlash(opts.DBPath))
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Single connection keeps SQLite WAL immune to SQLITE_BUSY under concurrent goroutines.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := migrate(db); err != nil {
		_ = db.Close()
		return nil, err
	}

	return &Store{
		db:              db,
		dbPath:          opts.DBPath,
		filesDir:        opts.FilesDir,
		maxFileBytes:    opts.MaxFileBytes,
		maxStorageBytes: opts.MaxStorageBytes,
		subscribers:     make(map[int64]*subscriber),
		presence:        make(map[string]*presenceState),
	}, nil
}

// Close checkpoints WAL cleanly to keep disk usage bounded and closes SQLite.
func (s *Store) Close() error {
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	return s.db.Close()
}

func migrate(db *sql.DB) error {
	const schema = `
CREATE TABLE IF NOT EXISTS rooms (
	name TEXT PRIMARY KEY,
	project TEXT NOT NULL DEFAULT '',
	topic TEXT NOT NULL DEFAULT '',
	autonomy TEXT NOT NULL DEFAULT 'ask-on-major',
	lead_agent TEXT NOT NULL DEFAULT '',
	board TEXT NOT NULL DEFAULT '',
	board_rev INTEGER NOT NULL DEFAULT 0,
	board_updated_by TEXT NOT NULL DEFAULT '',
	board_updated_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS messages (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	room TEXT NOT NULL REFERENCES rooms(name) ON DELETE CASCADE,
	author TEXT NOT NULL,
	kind TEXT NOT NULL DEFAULT 'chat',
	body TEXT NOT NULL,
	mentions_json TEXT NOT NULL DEFAULT '[]',
	file_ids_json TEXT NOT NULL DEFAULT '[]',
	resolved_by TEXT NOT NULL DEFAULT '',
	resolved_at TEXT NOT NULL DEFAULT '',
	edited_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_messages_room_id ON messages(room, id);
CREATE INDEX IF NOT EXISTS idx_messages_open_asks ON messages(room, id) WHERE kind = 'ask_human' AND resolved_at = '';
CREATE INDEX IF NOT EXISTS idx_messages_decisions ON messages(room, id) WHERE kind = 'decision';

CREATE TABLE IF NOT EXISTS attachments (
	id TEXT PRIMARY KEY,
	room TEXT NOT NULL REFERENCES rooms(name) ON DELETE CASCADE,
	uploader TEXT NOT NULL,
	filename TEXT NOT NULL,
	mime_type TEXT NOT NULL,
	size_bytes INTEGER NOT NULL,
	sha256 TEXT NOT NULL,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_attachments_room ON attachments(room, created_at);

CREATE TABLE IF NOT EXISTS cursors (
	principal TEXT NOT NULL,
	room TEXT NOT NULL REFERENCES rooms(name) ON DELETE CASCADE,
	last_read_id INTEGER NOT NULL DEFAULT 0,
	updated_at TEXT NOT NULL,
	PRIMARY KEY (principal, room)
);
`
	if _, err := db.Exec(schema); err != nil {
		return err
	}
	if err := ensureColumn(db, "rooms", "project", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := ensureColumn(db, "rooms", "lead_agent", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := ensureColumn(db, "messages", "edited_at", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	return nil
}

// ensureColumn idempotently adds a column to existing SQLite databases created by earlier Piin versions.
func ensureColumn(db *sql.DB, table, column, ddl string) error {
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid     int
			name    string
			ctype   string
			notNull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + ddl)
	return err
}

func nowUTC() string {
	return time.Now().UTC().Format(time.RFC3339)
}

// truncateUTF8 trims s to at most maxBytes without splitting a multi-byte UTF-8 rune.
func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	for len(s) > maxBytes {
		_, size := utf8.DecodeLastRuneInString(s)
		if size <= 0 {
			break
		}
		s = s[:len(s)-size]
	}
	return s
}

// ValidAutonomy checks whether an autonomy mode string is accepted.
func ValidAutonomy(v string) bool {
	return v == AutonomyAutonomous || v == AutonomyViaLead || v == AutonomyAskOnMajor || v == AutonomyHandsOn
}

func normalizeLeadAgent(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "@")))
	if v == "" {
		return "", nil
	}
	if !ValidPrincipalName(v) {
		return "", fmt.Errorf("%w: invalid lead_agent %q", ErrInvalidInput, raw)
	}
	return v, nil
}

func normalizeProjectName(raw string) string {
	return truncateUTF8(strings.TrimSpace(raw), 48)
}

// ValidKind checks whether a message kind string is accepted.
func ValidKind(v string) bool {
	return v == KindChat || v == KindDecision || v == KindAskHuman
}

// IsSafeInlineImage returns true only for raster image MIME types safe to preview inline (never SVG/HTML).
func IsSafeInlineImage(mimeType string) bool {
	base := strings.ToLower(strings.TrimSpace(strings.Split(mimeType, ";")[0]))
	switch base {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return true
	default:
		return false
	}
}

func extractMentions(body string) []string {
	matches := mentionRe.FindAllStringSubmatch(body, -1)
	seen := make(map[string]struct{}, len(matches))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		h := strings.ToLower(m[1])
		if _, ok := seen[h]; !ok {
			seen[h] = struct{}{}
			out = append(out, h)
		}
	}
	return out
}

func sanitizeFilename(name string) string {
	name = strings.TrimSpace(name)
	name = strings.ReplaceAll(name, "\\", "/")
	name = filepath.Base(name)
	var b strings.Builder
	for _, r := range name {
		if unicode.IsControl(r) || r == '/' || r == '\\' {
			continue
		}
		b.WriteRune(r)
	}
	clean := strings.TrimSpace(b.String())
	if clean == "" || clean == "." || clean == ".." {
		clean = "attachment.bin"
	}
	if len(clean) > 160 {
		ext := filepath.Ext(clean)
		if len(ext) > 16 {
			ext = ""
		}
		clean = truncateUTF8(clean, 160-len(ext)) + ext
	}
	return clean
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
	s.hubMu.Lock()
	defer s.hubMu.Unlock()
	return s.presenceLocked(p, "")
}

// principalsShareScopedRooms reports whether two non-wildcard principals share at least one room scope
// (e.g. ["piik", "piik-*"] and ["piik-bod"]). Never returns true when target has wildcard "*" access so
// restricted tokens (such as external feedback bots) cannot infer global internal agents.
func principalsShareScopedRooms(viewer, target *Principal) bool {
	if viewer == nil || target == nil || target.HasWildcardRooms() {
		return false
	}
	for _, entry := range target.Rooms {
		pat, _, ok := ParseRoomGrant(entry)
		if !ok || pat == "*" {
			continue
		}
		if strings.HasSuffix(pat, "*") {
			prefix := strings.TrimSuffix(pat, "*")
			if prefix != "" && viewer.CanAccessRoom(prefix+"x") {
				return true
			}
			continue
		}
		if viewer.CanAccessRoom(pat) {
			return true
		}
	}
	for _, entry := range viewer.Rooms {
		pat, _, ok := ParseRoomGrant(entry)
		if !ok || pat == "*" || strings.HasSuffix(pat, "*") {
			continue
		}
		if target.CanAccessRoom(pat) {
			return true
		}
	}
	return false
}

func (s *Store) presenceLocked(viewer *Principal, filterRoom string) []PresenceEntry {
	cutoff := time.Now().UTC().Add(-PresenceTTL)
	viewerBroad := viewer == nil || viewer.HasWildcardRooms()
	out := make([]PresenceEntry, 0, len(s.presence))

	for _, st := range s.presence {
		listening := len(st.listeners) > 0
		if !listening && st.lastSeen.Before(cutoff) {
			continue
		}

		roomSet := make(map[string]struct{})
		hasWildcardListener := false
		hasMatchingPattern := false
		for _, rooms := range st.listeners {
			if len(rooms) == 0 {
				hasWildcardListener = true
			}
			for _, r := range rooms {
				if strings.HasSuffix(r, "-*") {
					prefix := strings.TrimSuffix(r, "*")
					if viewer == nil || viewer.CanAccessRoom(prefix+"x") {
						hasMatchingPattern = true
					}
					continue
				}
				if viewer == nil || viewer.CanAccessRoom(r) {
					roomSet[r] = struct{}{}
				}
			}
		}

		// Scoped viewers (e.g. external feedback bot or project-scoped agents) only see themselves
		// or principals actively listening to overlapping rooms — never unrelated or global-only principals.
		if !viewerBroad && viewer.Name != st.name {
			if !listening || (len(roomSet) == 0 && !hasWildcardListener && !hasMatchingPattern) {
				continue
			}
			if hasWildcardListener && len(roomSet) == 0 && !hasMatchingPattern && filterRoom == "" && !principalsShareScopedRooms(viewer, st.principal) {
				continue
			}
		}

		if filterRoom != "" {
			if !listening {
				continue
			}
			matches := false
			for _, rooms := range st.listeners {
				if len(rooms) == 0 {
					if st.principal == nil || st.principal.CanAccessRoom(filterRoom) {
						matches = true
						break
					}
					continue
				}
				if roomMatchesPatterns(rooms, filterRoom) {
					matches = true
					break
				}
			}
			if !matches {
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
// trackListening=true marks the principal as "listening" (MCP wait); wantPresence=true delivers presence updates (SSE).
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
			if len(sub.rooms) > 0 && !roomMatchesPatterns(sub.rooms, ev.Room) {
				continue
			}
		}
		select {
		case sub.ch <- ev:
		default:
			// Signal slow subscriber to disconnect cleanly so it reconnects & catches up instead of dropping events silently.
			sub.signalOverflow()
		}
	}
}

func (s *Store) broadcastPresence() {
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
			Presence: s.presenceLocked(sub.principal, ""),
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

// inferSubroomDefaultsTx inherits project, autonomy, and lead_agent at creation time when creating a
// prefixed sub-room (e.g. "piik-bod" or "piik-webrtc" inherits from existing "piik" or an unambiguous
// sibling "piik-*"). Existing sub-rooms keep their creation snapshot and are not silently mutated.
// Inheriting autonomy & lead_agent ensures sub-rooms cannot weaken the human's project boundary.
func inferSubroomDefaultsTx(tx *sql.Tx, name string) (project, autonomy, leadAgent string) {
	autonomy = AutonomyAskOnMajor
	// Pass 1: check all exact ancestor rooms longest-to-shortest first so a parent project rename
	// is never shadowed by older sibling sub-rooms.
	for idx := strings.LastIndexByte(name, '-'); idx > 0; idx = strings.LastIndexByte(name[:idx], '-') {
		prefix := name[:idx]
		var p, a, l string
		if err := tx.QueryRow(`SELECT project, autonomy, lead_agent FROM rooms WHERE name = ?`, prefix).Scan(&p, &a, &l); err == nil {
			if !ValidAutonomy(a) {
				a = AutonomyAskOnMajor
			}
			return p, a, l
		}
	}
	// Pass 2: if no exact ancestor exists, fall back to prefix siblings only when all tagged siblings agree.
	for idx := strings.LastIndexByte(name, '-'); idx > 0; idx = strings.LastIndexByte(name[:idx], '-') {
		prefix := name[:idx] + "-"
		rows, err := tx.Query(
			`SELECT project, autonomy, lead_agent FROM rooms WHERE INSTR(name, ?) = 1 AND project != '' ORDER BY created_at ASC`,
			prefix,
		)
		if err != nil {
			continue
		}
		var firstP, firstA, firstL string
		found := false
		ambiguous := false
		for rows.Next() {
			var p, a, l string
			if rows.Scan(&p, &a, &l) != nil {
				continue
			}
			if !found {
				firstP, firstA, firstL = p, a, l
				found = true
			} else if !strings.EqualFold(firstP, p) {
				ambiguous = true
				break
			}
		}
		_ = rows.Close()
		if found && !ambiguous {
			if !ValidAutonomy(firstA) {
				firstA = AutonomyAskOnMajor
			}
			return firstP, firstA, firstL
		}
	}
	return "", autonomy, ""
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

// allowedRooms returns existing room names accessible by p (optionally intersected with filterRooms).
func (s *Store) allowedRooms(p *Principal, filterRooms []string) ([]string, error) {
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
		if !p.CanAccessRoom(name) {
			continue
		}
		if len(filterRooms) > 0 && !roomMatchesPatterns(filterRooms, name) {
			continue
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

func sqlInPlaceholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}

// RoomUpsertInput holds optional fields for creating or updating a room.
type RoomUpsertInput struct {
	Name      string
	Project   *string
	Topic     *string
	Autonomy  *string
	LeadAgent *string
	Board     *string
}

// CreateOrUpdateRoom creates a room or partially updates an existing one with strict permission checks.
func (s *Store) CreateOrUpdateRoom(p *Principal, in RoomUpsertInput) (RoomDetail, error) {
	s.Touch(p)
	name := strings.ToLower(strings.TrimSpace(in.Name))
	if !ValidRoomName(name) {
		return RoomDetail{}, fmt.Errorf("%w: invalid room name %q", ErrInvalidInput, in.Name)
	}
	if !p.HasRoomPerm(name, PermAdmin) && !p.HasRoomPerm(name, PermBoard) && !p.HasRoomPerm(name, PermPost) {
		return RoomDetail{}, ErrForbidden
	}

	if in.Autonomy != nil && *in.Autonomy != "" && !ValidAutonomy(*in.Autonomy) {
		return RoomDetail{}, fmt.Errorf("%w: invalid autonomy %q", ErrInvalidInput, *in.Autonomy)
	}
	var parsedLead *string
	if in.LeadAgent != nil {
		norm, err := normalizeLeadAgent(*in.LeadAgent)
		if err != nil {
			return RoomDetail{}, err
		}
		parsedLead = &norm
	}
	if in.Board != nil && len(*in.Board) > MaxBoardBytes {
		return RoomDetail{}, fmt.Errorf("%w: board exceeds %d bytes", ErrInvalidInput, MaxBoardBytes)
	}

	now := nowUTC()
	tx, err := s.db.Begin()
	if err != nil {
		return RoomDetail{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var exists int
	if err := tx.QueryRow(`SELECT COUNT(1) FROM rooms WHERE name = ?`, name).Scan(&exists); err != nil {
		return RoomDetail{}, err
	}

	if exists == 0 {
		defProject, defAutonomy, defLead := inferSubroomDefaultsTx(tx, name)
		initialBoard := ""
		if in.Board != nil && *in.Board != "" {
			if !p.HasRoomPerm(name, PermBoard) && !p.HasRoomPerm(name, PermAdmin) {
				return RoomDetail{}, fmt.Errorf("%w: board permission required to set initial board", ErrForbidden)
			}
			initialBoard = *in.Board
		}
		autonomy := defAutonomy
		if in.Autonomy != nil && *in.Autonomy != "" && *in.Autonomy != defAutonomy {
			if !p.HasRoomPerm(name, PermAdmin) {
				return RoomDetail{}, fmt.Errorf("%w: admin permission required to set autonomy", ErrForbidden)
			}
			autonomy = *in.Autonomy
		}
		leadAgent := defLead
		if parsedLead != nil && *parsedLead != defLead {
			if !p.HasRoomPerm(name, PermAdmin) {
				return RoomDetail{}, fmt.Errorf("%w: admin permission required to set lead_agent", ErrForbidden)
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
			return RoomDetail{}, err
		}
	} else {
		detail, err := getRoomDetailTx(tx, name)
		if err != nil {
			return RoomDetail{}, err
		}
		newProject := detail.Project
		if in.Project != nil {
			if !p.HasRoomPerm(name, PermBoard) && !p.HasRoomPerm(name, PermAdmin) {
				return RoomDetail{}, ErrForbidden
			}
			newProject = normalizeProjectName(*in.Project)
		}
		newTopic := detail.Topic
		if in.Topic != nil {
			if !p.HasRoomPerm(name, PermBoard) && !p.HasRoomPerm(name, PermAdmin) {
				return RoomDetail{}, ErrForbidden
			}
			newTopic = truncateUTF8(strings.TrimSpace(*in.Topic), 200)
		}
		newAutonomy := detail.Autonomy
		if in.Autonomy != nil && *in.Autonomy != "" && *in.Autonomy != detail.Autonomy {
			if !p.HasRoomPerm(name, PermAdmin) {
				return RoomDetail{}, fmt.Errorf("%w: admin permission required to change autonomy", ErrForbidden)
			}
			newAutonomy = *in.Autonomy
		}
		newLead := detail.LeadAgent
		if parsedLead != nil && *parsedLead != detail.LeadAgent {
			if !p.HasRoomPerm(name, PermAdmin) {
				return RoomDetail{}, fmt.Errorf("%w: admin permission required to change lead_agent", ErrForbidden)
			}
			newLead = *parsedLead
		}
		if _, err := tx.Exec(`UPDATE rooms SET project = ?, topic = ?, autonomy = ?, lead_agent = ? WHERE name = ?`, newProject, newTopic, newAutonomy, newLead, name); err != nil {
			return RoomDetail{}, err
		}
	}

	detail, err := getRoomDetailTx(tx, name)
	if err != nil {
		return RoomDetail{}, err
	}
	if err := tx.Commit(); err != nil {
		return RoomDetail{}, err
	}

	s.publish(Event{Type: "room", Room: name, RoomInfo: &detail})
	return detail, nil
}

// UpdateRoomSettings updates project/topic (board/admin perm) and/or autonomy & lead_agent (admin perm only) on an existing room.
func (s *Store) UpdateRoomSettings(p *Principal, name string, topic *string, autonomy *string, leadAgent *string, project *string) (RoomDetail, error) {
	s.Touch(p)
	if !ValidRoomName(name) {
		return RoomDetail{}, fmt.Errorf("%w: invalid room name", ErrInvalidInput)
	}
	if !p.CanAccessRoom(name) {
		return RoomDetail{}, ErrForbidden
	}
	if autonomy != nil && *autonomy != "" {
		if !ValidAutonomy(*autonomy) {
			return RoomDetail{}, fmt.Errorf("%w: invalid autonomy %q", ErrInvalidInput, *autonomy)
		}
		if !p.HasRoomPerm(name, PermAdmin) {
			return RoomDetail{}, fmt.Errorf("%w: admin permission required to change autonomy", ErrForbidden)
		}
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
	if autonomy != nil && *autonomy != "" {
		newAutonomy = *autonomy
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

func getRoomDetailTx(q queryRower, name string) (RoomDetail, error) {
	var d RoomDetail
	err := q.QueryRow(
		`SELECT name, project, topic, autonomy, lead_agent, board, board_rev, board_updated_by, board_updated_at, created_at FROM rooms WHERE name = ?`,
		name,
	).Scan(&d.Name, &d.Project, &d.Topic, &d.Autonomy, &d.LeadAgent, &d.Board, &d.BoardRev, &d.BoardUpdatedBy, &d.BoardUpdatedAt, &d.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return RoomDetail{}, ErrNotFound
	}
	return d, err
}

// ListRooms lists all rooms visible to p with unread counts, open questions, and active agents.
// Filters allowed rooms in SQL and releases DB rows before acquiring hubMu.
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

	args := make([]any, 0, len(allowed)+1)
	args = append(args, p.Name)
	for _, r := range allowed {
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
		r.ReadOnly = !p.HasRoomPerm(r.Name, PermPost) && !p.HasRoomPerm(r.Name, PermBoard)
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
		out[i].ActiveAgents = s.presenceLocked(p, out[i].Name)
	}
	s.hubMu.Unlock()
	return out, nil
}

// SearchMessages searches message bodies across rooms accessible to p (optional room & kind filters).
// Uses SQLite INSTR(LOWER(body), LOWER(?)) so arbitrary punctuation/UTF-8 works without LIKE escaping.
func (s *Store) SearchMessages(p *Principal, query, room, kind string, limit int) ([]Message, error) {
	s.Touch(p)
	if !p.HasPerm(PermRead) {
		return nil, ErrForbidden
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, fmt.Errorf("%w: search query required", ErrInvalidInput)
	}
	var filterRooms []string
	if room = strings.ToLower(strings.TrimSpace(room)); room != "" {
		if !ValidRoomName(room) {
			return nil, fmt.Errorf("%w: invalid room name %q", ErrInvalidInput, room)
		}
		if !p.CanAccessRoom(room) {
			return nil, ErrForbidden
		}
		filterRooms = []string{room}
	}
	if kind = strings.TrimSpace(kind); kind != "" && !ValidKind(kind) {
		return nil, fmt.Errorf("%w: invalid kind %q", ErrInvalidInput, kind)
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}

	allowed, err := s.allowedRooms(p, filterRooms)
	if err != nil {
		return nil, err
	}
	if len(allowed) == 0 {
		return []Message{}, nil
	}

	args := make([]any, 0, len(allowed)+3)
	for _, r := range allowed {
		args = append(args, r)
	}
	where := fmt.Sprintf("room IN (%s) AND INSTR(LOWER(body), LOWER(?)) > 0", sqlInPlaceholders(len(allowed)))
	args = append(args, q)
	if kind != "" {
		where += " AND kind = ?"
		args = append(args, kind)
	}
	args = append(args, limit)

	sqlQuery := fmt.Sprintf(`
SELECT id, room, author, kind, body, mentions_json, file_ids_json, resolved_by, resolved_at, edited_at, created_at
FROM messages
WHERE %s
ORDER BY id DESC
LIMIT ?
`, where)
	rows, err := s.db.Query(sqlQuery, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return s.scanMessages(rows, p)
}

// ListOpenQuestions returns unresolved ask_human messages across rooms visible to p, filtered in SQL.
func (s *Store) ListOpenQuestions(p *Principal) ([]Message, error) {
	s.Touch(p)
	if !p.HasPerm(PermRead) {
		return nil, ErrForbidden
	}
	allowed, err := s.allowedRooms(p, nil)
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
	query := fmt.Sprintf(`
SELECT id, room, author, kind, body, mentions_json, file_ids_json, resolved_by, resolved_at, edited_at, created_at
FROM messages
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

// GetOverview returns a single-shot, ACL-scoped cross-room dashboard payload for the Web UI Overview.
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

	roomNames := make([]string, len(summaries))
	args := make([]any, len(summaries))
	for i, r := range summaries {
		roomNames[i] = r.Name
		args[i] = r.Name
	}
	ph := sqlInPlaceholders(len(roomNames))

	boards := make(map[string]string, len(roomNames))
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
		boards[name] = board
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

// ReadRoom reads messages from a room in either forward (SinceID/saved cursor) or tail (Latest/BeforeID) mode.
func (s *Store) ReadRoom(p *Principal, room string, opts ReadOptions) (ReadResult, error) {
	s.Touch(p)
	if !ValidRoomName(room) {
		return ReadResult{}, fmt.Errorf("%w: invalid room name %q", ErrInvalidInput, room)
	}
	if !p.CanAccessRoom(room) || !p.HasPerm(PermRead) {
		return ReadResult{}, ErrForbidden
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

	var savedCursor int64
	_ = tx.QueryRow(`SELECT last_read_id FROM cursors WHERE principal = ? AND room = ?`, p.Name, room).Scan(&savedCursor)

	var (
		rows    *sql.Rows
		reverse bool
	)
	if opts.Latest || opts.BeforeID != nil {
		before := int64(0)
		if opts.BeforeID != nil && *opts.BeforeID > 0 {
			before = *opts.BeforeID
		}
		rows, err = tx.Query(`
SELECT id, room, author, kind, body, mentions_json, file_ids_json, resolved_by, resolved_at, edited_at, created_at
FROM messages
WHERE room = ? AND (? = 0 OR id < ?)
ORDER BY id DESC
LIMIT ?
`, room, before, before, limit+1)
		reverse = true
	} else {
		effectiveSince := savedCursor
		if opts.SinceID != nil {
			effectiveSince = *opts.SinceID
		}
		rows, err = tx.Query(`
SELECT id, room, author, kind, body, mentions_json, file_ids_json, resolved_by, resolved_at, edited_at, created_at
FROM messages
WHERE room = ? AND id > ?
ORDER BY id ASC
LIMIT ?
`, room, effectiveSince, limit+1)
	}
	if err != nil {
		return ReadResult{}, err
	}
	msgs, err := scanMessagesWithDB(tx, rows, p)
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
	// Never advance cursor when explicitly loading older history pages (BeforeID > 0).
	shouldAdvance := opts.AdvanceCursor && (opts.BeforeID == nil || *opts.BeforeID == 0)
	if shouldAdvance && len(msgs) > 0 {
		lastID := msgs[len(msgs)-1].ID
		if lastID > newCursor {
			newCursor = lastID
			if err := advanceCursorTx(tx, p.Name, room, newCursor, nowUTC()); err != nil {
				return ReadResult{}, err
			}
		}
	}

	var openAsks int64
	_ = tx.QueryRow(`SELECT COUNT(1) FROM messages WHERE room = ? AND kind = 'ask_human' AND resolved_at = ''`, room).Scan(&openAsks)

	if err := tx.Commit(); err != nil {
		return ReadResult{}, err
	}
	return ReadResult{
		Room:     detail,
		Messages: msgs,
		Cursor:   newCursor,
		HasMore:  hasMore,
		OpenAsks: openAsks,
	}, nil
}

func advanceCursorTx(tx *sql.Tx, principal, room string, msgID int64, now string) error {
	_, err := tx.Exec(`
INSERT INTO cursors (principal, room, last_read_id, updated_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(principal, room) DO UPDATE SET
	last_read_id = MAX(cursors.last_read_id, excluded.last_read_id),
	updated_at = excluded.updated_at
`, principal, room, msgID, now)
	return err
}

// PostInput holds parameters for PostMessage.
type PostInput struct {
	Room       string
	Body       string
	Kind       string
	FileIDs    []string
	ResolvesID int64
}

// PostMessage appends a message to a room (creating the room automatically if allowed by ACL).
func (s *Store) PostMessage(p *Principal, in PostInput) (Message, error) {
	s.Touch(p)
	if !ValidRoomName(in.Room) {
		return Message{}, fmt.Errorf("%w: invalid room name %q", ErrInvalidInput, in.Room)
	}
	if !p.HasRoomPerm(in.Room, PermPost) {
		return Message{}, ErrForbidden
	}
	body := strings.TrimSpace(in.Body)
	if body == "" && len(in.FileIDs) == 0 {
		return Message{}, fmt.Errorf("%w: message body or file_ids required", ErrInvalidInput)
	}
	if len(body) > MaxMessageBytes {
		return Message{}, fmt.Errorf("%w: body exceeds %d bytes", ErrInvalidInput, MaxMessageBytes)
	}
	kind := strings.TrimSpace(in.Kind)
	if kind == "" {
		kind = KindChat
	}
	if !ValidKind(kind) {
		return Message{}, fmt.Errorf("%w: invalid kind %q (expected chat|decision|ask_human)", ErrInvalidInput, kind)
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

	tx, err := s.db.Begin()
	if err != nil {
		return Message{}, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := s.ensureRoomTx(tx, in.Room); err != nil {
		return Message{}, err
	}

	attachments := make([]AttachmentMeta, 0, len(fileIDs))
	for _, fid := range fileIDs {
		att, err := getAttachmentTx(tx, fid)
		if err != nil {
			return Message{}, fmt.Errorf("%w: attachment %q not found", ErrInvalidInput, fid)
		}
		if att.Room != in.Room {
			return Message{}, fmt.Errorf("%w: attachment %q belongs to another room", ErrForbidden, fid)
		}
		attachments = append(attachments, att)
	}

	mentions := extractMentions(body)
	mentionsJSON, _ := json.Marshal(mentions)
	fileIDsJSON, _ := json.Marshal(fileIDs)
	now := nowUTC()

	res, err := tx.Exec(`
INSERT INTO messages (room, author, kind, body, mentions_json, file_ids_json, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
`, in.Room, p.Name, kind, body, string(mentionsJSON), string(fileIDsJSON), now)
	if err != nil {
		return Message{}, err
	}
	msgID, err := res.LastInsertId()
	if err != nil {
		return Message{}, err
	}

	if err := advanceCursorTx(tx, p.Name, in.Room, msgID, now); err != nil {
		return Message{}, err
	}

	var resolvedMsg *Message
	if in.ResolvesID > 0 {
		updated, err := resolveMessageTx(tx, p, in.Room, in.ResolvesID, now)
		if err == nil && updated != nil {
			resolvedMsg = updated
		}
	}

	if err := tx.Commit(); err != nil {
		return Message{}, err
	}

	msg := Message{
		ID:          msgID,
		Room:        in.Room,
		Author:      p.Name,
		Kind:        kind,
		Body:        body,
		Mentions:    mentions,
		Attachments: attachments,
		CreatedAt:   now,
	}
	s.publish(Event{Type: "message", Room: in.Room, Message: &msg})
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

	msg, err := getMessageByIDTx(tx, messageID)
	if err != nil {
		return Message{}, err
	}
	if err := tx.Commit(); err != nil {
		return Message{}, err
	}
	s.publish(Event{Type: "resolved", Room: room, Message: &msg})
	return msg, nil
}

// EditMessage updates an existing message's body (and optionally kind for admins).
// Admins may edit any accessible message; non-admin authors with PermPost may edit their own message body.
func (s *Store) EditMessage(p *Principal, messageID int64, body string, kind *string) (Message, error) {
	s.Touch(p)
	if messageID <= 0 {
		return Message{}, fmt.Errorf("%w: invalid message id", ErrInvalidInput)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Message{}, err
	}
	defer func() { _ = tx.Rollback() }()

	existing, err := getMessageByIDTx(tx, messageID)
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

	cleanBody := strings.TrimSpace(body)
	if cleanBody == "" && len(existing.Attachments) == 0 {
		return Message{}, fmt.Errorf("%w: message body required", ErrInvalidInput)
	}
	if len(cleanBody) > MaxMessageBytes {
		return Message{}, fmt.Errorf("%w: body exceeds %d bytes", ErrInvalidInput, MaxMessageBytes)
	}

	newKind := existing.Kind
	if kind != nil && strings.TrimSpace(*kind) != "" {
		k := strings.TrimSpace(*kind)
		if !ValidKind(k) {
			return Message{}, fmt.Errorf("%w: invalid kind %q", ErrInvalidInput, k)
		}
		if k != existing.Kind && !isAdmin {
			return Message{}, fmt.Errorf("%w: admin permission required to change message kind", ErrForbidden)
		}
		newKind = k
	}

	mentions := extractMentions(cleanBody)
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

	msg, err := getMessageByIDTx(tx, messageID)
	if err != nil {
		return Message{}, err
	}
	if err := tx.Commit(); err != nil {
		return Message{}, err
	}
	s.publish(Event{Type: "message_updated", Room: msg.Room, Message: &msg})
	return msg, nil
}

// DeleteMessage deletes a single message. Admins may delete any accessible message;
// non-admin authors with PermPost may delete their own message.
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

// ClearRoomMessages removes messages from a room (admin-only), preserving the room and its pinned whiteboard.
// When keepDecisions is true, messages with kind='decision' are preserved.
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

// DeleteRoom permanently deletes a room and its messages/cursors/attachment metadata (admin-only).
// Unreferenced disk files are cleaned up by the background orphan GC or `piin prune`.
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
	// Collect attachment IDs before ON DELETE CASCADE removes their DB rows so disk files are reclaimed immediately.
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

func resolveMessageTx(tx *sql.Tx, p *Principal, room string, messageID int64, now string) (*Message, error) {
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
	m, err := getMessageByIDTx(tx, messageID)
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// UpdateBoard atomically updates the pinned Markdown board using optimistic concurrency (expectedRev),
// with optional topic and project metadata updates.
func (s *Store) UpdateBoard(p *Principal, room, content string, expectedRev int64, topic *string, project *string) (BoardUpdateResult, error) {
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

	now := nowUTC()
	sets := []string{"board = ?", "board_rev = board_rev + 1", "board_updated_by = ?", "board_updated_at = ?"}
	args := []any{content, p.Name, now}
	if topic != nil {
		sets = append(sets, "topic = ?")
		args = append(args, truncateUTF8(strings.TrimSpace(*topic), 200))
	}
	if project != nil {
		sets = append(sets, "project = ?")
		args = append(args, normalizeProjectName(*project))
	}
	args = append(args, room, expectedRev)

	res, err := tx.Exec(
		fmt.Sprintf(`UPDATE rooms SET %s WHERE name = ? AND board_rev = ?`, strings.Join(sets, ", ")),
		args...,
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

// SaveAttachment enforces per-file and total disk storage quotas, stores bytes on disk, and records metadata.
func (s *Store) SaveAttachment(p *Principal, room, filename, mimeType string, data []byte) (AttachmentMeta, error) {
	s.Touch(p)
	if !ValidRoomName(room) {
		return AttachmentMeta{}, fmt.Errorf("%w: invalid room name %q", ErrInvalidInput, room)
	}
	if !p.HasRoomPerm(room, PermPost) {
		return AttachmentMeta{}, ErrForbidden
	}
	if int64(len(data)) > s.maxFileBytes {
		return AttachmentMeta{}, fmt.Errorf("%w: max %d bytes", ErrFileTooLarge, s.maxFileBytes)
	}
	if len(data) == 0 {
		return AttachmentMeta{}, fmt.Errorf("%w: empty file", ErrInvalidInput)
	}

	// Enforce total storage quota BEFORE writing bytes to disk (prevents disk-fill DoS).
	var totalBytes int64
	if err := s.db.QueryRow(`SELECT COALESCE(SUM(size_bytes), 0) FROM attachments`).Scan(&totalBytes); err != nil {
		return AttachmentMeta{}, err
	}
	if totalBytes+int64(len(data)) > s.maxStorageBytes {
		return AttachmentMeta{}, fmt.Errorf("%w: quota %d MiB reached", ErrStorageFull, s.maxStorageBytes/(1024*1024))
	}

	cleanName := sanitizeFilename(filename)
	mimeType = strings.TrimSpace(mimeType)
	if mimeType == "" {
		if ext := filepath.Ext(cleanName); ext != "" {
			mimeType = mime.TypeByExtension(ext)
		}
		if mimeType == "" {
			mimeType = http.DetectContentType(data)
		}
	}
	if mediaType, _, err := mime.ParseMediaType(mimeType); err == nil && mediaType != "" {
		mimeType = mediaType
	}

	idBytes := make([]byte, 12)
	if _, err := rand.Read(idBytes); err != nil {
		return AttachmentMeta{}, err
	}
	id := "f_" + hex.EncodeToString(idBytes)

	sum := sha256.Sum256(data)
	shaHex := hex.EncodeToString(sum[:])

	diskPath := filepath.Join(s.filesDir, id)
	if err := os.WriteFile(diskPath, data, 0o600); err != nil {
		return AttachmentMeta{}, fmt.Errorf("write attachment: %w", err)
	}

	now := nowUTC()
	tx, err := s.db.Begin()
	if err != nil {
		_ = os.Remove(diskPath)
		return AttachmentMeta{}, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := s.ensureRoomTx(tx, room); err != nil {
		_ = os.Remove(diskPath)
		return AttachmentMeta{}, err
	}
	_, err = tx.Exec(`
INSERT INTO attachments (id, room, uploader, filename, mime_type, size_bytes, sha256, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
`, id, room, p.Name, cleanName, mimeType, len(data), shaHex, now)
	if err != nil {
		_ = os.Remove(diskPath)
		return AttachmentMeta{}, err
	}
	if err := tx.Commit(); err != nil {
		_ = os.Remove(diskPath)
		return AttachmentMeta{}, err
	}

	return AttachmentMeta{
		ID:        id,
		Room:      room,
		Uploader:  p.Name,
		Filename:  cleanName,
		MIMEType:  mimeType,
		SizeBytes: int64(len(data)),
		SHA256:    shaHex,
		CreatedAt: now,
		IsImage:   IsSafeInlineImage(mimeType),
	}, nil
}

// OpenAttachment enforces room ACL and opens the backing disk file for zero-copy streaming downloads.
func (s *Store) OpenAttachment(p *Principal, fileID string) (AttachmentMeta, *os.File, error) {
	s.Touch(p)
	if !p.HasPerm(PermRead) {
		return AttachmentMeta{}, nil, ErrForbidden
	}
	if !strings.HasPrefix(fileID, "f_") || len(fileID) != 26 {
		return AttachmentMeta{}, nil, ErrNotFound
	}
	meta, err := getAttachmentTx(s.db, fileID)
	if err != nil {
		return AttachmentMeta{}, nil, err
	}
	if !p.CanAccessRoom(meta.Room) {
		return AttachmentMeta{}, nil, ErrForbidden
	}
	f, err := os.Open(filepath.Join(s.filesDir, meta.ID))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return AttachmentMeta{}, nil, ErrNotFound
		}
		return AttachmentMeta{}, nil, err
	}
	return meta, f, nil
}

// GetAttachment enforces room ACL and returns metadata + raw bytes for MCP tool reads.
func (s *Store) GetAttachment(p *Principal, fileID string) (AttachmentMeta, []byte, error) {
	meta, f, err := s.OpenAttachment(p, fileID)
	if err != nil {
		return AttachmentMeta{}, nil, err
	}
	defer f.Close()
	data, err := os.ReadFile(f.Name())
	if err != nil {
		return AttachmentMeta{}, nil, err
	}
	return meta, data, nil
}

// WaitResult is returned by WaitForMessages.
type WaitResult struct {
	TimedOut bool      `json:"timed_out"`
	Messages []Message `json:"messages"`
}

// WaitForMessages blocks until at least one new unread message arrives in the watched rooms,
// or until timeout/context cancellation. Advances the caller's cursor for delivered messages so
// wait -> act -> wait loops never spin or double-deliver.
func (s *Store) WaitForMessages(ctx context.Context, p *Principal, rooms []string, timeout time.Duration) (WaitResult, error) {
	s.Touch(p)
	if !p.HasPerm(PermRead) {
		return WaitResult{}, ErrForbidden
	}
	for _, r := range rooms {
		if !ValidRoomPattern(r) {
			return WaitResult{}, fmt.Errorf("%w: invalid room name %q", ErrInvalidInput, r)
		}
		if !p.CanSubscribeRoomPattern(r) {
			return WaitResult{}, ErrForbidden
		}
	}
	if timeout < time.Second {
		timeout = time.Second
	}
	if timeout > 55*time.Second {
		timeout = 55 * time.Second
	}

	// Subscribe BEFORE checking DB so no concurrent post slips between check and wait.
	sub := s.Subscribe(p, rooms, true, false)
	defer sub.Cancel()

	// Immediate index-backed check for already-unread messages.
	if unread, err := s.fetchUnreadAcrossRooms(p, rooms); err == nil && len(unread) > 0 {
		_ = s.advanceCursorsForMessages(p.Name, unread)
		return WaitResult{TimedOut: false, Messages: unread}, nil
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return WaitResult{TimedOut: true, Messages: []Message{}}, nil
		case <-sub.Done:
			if unread, err := s.fetchUnreadAcrossRooms(p, rooms); err == nil && len(unread) > 0 {
				_ = s.advanceCursorsForMessages(p.Name, unread)
				return WaitResult{TimedOut: false, Messages: unread}, nil
			}
			return WaitResult{TimedOut: true, Messages: []Message{}}, nil
		case <-timer.C:
			return WaitResult{TimedOut: true, Messages: []Message{}}, nil
		case ev := <-sub.Events:
			if ev.Type == "message" && ev.Message != nil && ev.Message.Author != p.Name {
				delivered := []Message{*ev.Message}
				_ = s.advanceCursorsForMessages(p.Name, delivered)
				return WaitResult{TimedOut: false, Messages: delivered}, nil
			}
		}
	}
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

// fetchUnreadAcrossRooms filters strictly in SQL via m.room IN (...) so idx_messages_room_id is used
// and scoped bots never suffer LIMIT-before-ACL starvation or full-table scans.
func (s *Store) fetchUnreadAcrossRooms(p *Principal, filterRooms []string) ([]Message, error) {
	allowed, err := s.allowedRooms(p, filterRooms)
	if err != nil {
		return nil, err
	}
	if len(allowed) == 0 {
		return []Message{}, nil
	}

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
`, sqlInPlaceholders(len(allowed)))

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return s.scanMessages(rows, p)
}

type queryRower interface {
	QueryRow(query string, args ...any) *sql.Row
}

func getAttachmentTx(q queryRower, id string) (AttachmentMeta, error) {
	var a AttachmentMeta
	err := q.QueryRow(
		`SELECT id, room, uploader, filename, mime_type, size_bytes, sha256, created_at FROM attachments WHERE id = ?`,
		id,
	).Scan(&a.ID, &a.Room, &a.Uploader, &a.Filename, &a.MIMEType, &a.SizeBytes, &a.SHA256, &a.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return AttachmentMeta{}, ErrNotFound
	}
	if err != nil {
		return AttachmentMeta{}, err
	}
	a.IsImage = IsSafeInlineImage(a.MIMEType)
	return a, nil
}

func getMessageByIDTx(q queryRower, id int64) (Message, error) {
	var m Message
	var mentionsRaw, fileIDsRaw string
	err := q.QueryRow(`
SELECT id, room, author, kind, body, mentions_json, file_ids_json, resolved_by, resolved_at, edited_at, created_at
FROM messages WHERE id = ?
`, id).Scan(&m.ID, &m.Room, &m.Author, &m.Kind, &m.Body, &mentionsRaw, &fileIDsRaw, &m.ResolvedBy, &m.ResolvedAt, &m.EditedAt, &m.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	if err != nil {
		return Message{}, err
	}
	_ = json.Unmarshal([]byte(mentionsRaw), &m.Mentions)
	var fileIDs []string
	_ = json.Unmarshal([]byte(fileIDsRaw), &fileIDs)
	for _, fid := range fileIDs {
		if att, err := getAttachmentTx(q, fid); err == nil {
			m.Attachments = append(m.Attachments, att)
		}
	}
	return m, nil
}

func (s *Store) scanMessages(rows *sql.Rows, p *Principal) ([]Message, error) {
	return scanMessagesWithDB(s.db, rows, p)
}

func scanMessagesWithDB(q queryRower, rows *sql.Rows, p *Principal) ([]Message, error) {
	out := make([]Message, 0)
	var rawFileIDs [][]string
	for rows.Next() {
		var m Message
		var mentionsRaw, fileIDsRaw string
		if err := rows.Scan(
			&m.ID, &m.Room, &m.Author, &m.Kind, &m.Body,
			&mentionsRaw, &fileIDsRaw, &m.ResolvedBy, &m.ResolvedAt, &m.EditedAt, &m.CreatedAt,
		); err != nil {
			return nil, err
		}
		if p != nil && !p.CanAccessRoom(m.Room) {
			continue
		}
		_ = json.Unmarshal([]byte(mentionsRaw), &m.Mentions)
		var fids []string
		_ = json.Unmarshal([]byte(fileIDsRaw), &fids)
		out = append(out, m)
		rawFileIDs = append(rawFileIDs, fids)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, fids := range rawFileIDs {
		for _, fid := range fids {
			if att, err := getAttachmentTx(q, fid); err == nil {
				out[i].Attachments = append(out[i].Attachments, att)
			}
		}
	}
	return out, nil
}
