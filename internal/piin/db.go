package piin

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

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
	archived_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS messages (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	room TEXT NOT NULL REFERENCES rooms(name) ON DELETE CASCADE,
	author TEXT NOT NULL,
	author_role TEXT NOT NULL DEFAULT '',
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

CREATE TABLE IF NOT EXISTS room_aliases (
	old_name TEXT PRIMARY KEY,
	new_name TEXT NOT NULL REFERENCES rooms(name) ON DELETE CASCADE,
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS attachments (
	id TEXT PRIMARY KEY,
	room TEXT NOT NULL REFERENCES rooms(name) ON DELETE CASCADE,
	uploader TEXT NOT NULL,
	filename TEXT NOT NULL,
	mime_type TEXT NOT NULL,
	size_bytes INTEGER NOT NULL,
	sha256 TEXT NOT NULL,
	expired_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_attachments_room ON attachments(room, created_at);

CREATE TABLE IF NOT EXISTS cursors (
	principal TEXT NOT NULL,
	room TEXT NOT NULL REFERENCES rooms(name) ON DELETE CASCADE,
	last_read_id INTEGER NOT NULL DEFAULT 0,
	last_notified_id INTEGER NOT NULL DEFAULT 0,
	last_board_rev INTEGER NOT NULL DEFAULT 0,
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
	if err := ensureColumn(db, "cursors", "last_board_rev", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := ensureColumn(db, "cursors", "last_notified_id", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := ensureColumn(db, "rooms", "archived_at", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := ensureColumn(db, "attachments", "expired_at", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := ensureColumn(db, "messages", "author_role", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	// Migrate legacy 4th autonomy mode "via-lead" to orthogonal lead_agent on "ask-on-major".
	if _, err := db.Exec(`UPDATE rooms SET autonomy = 'ask-on-major' WHERE autonomy = 'via-lead'`); err != nil {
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

type queryRower interface {
	QueryRow(query string, args ...any) *sql.Row
}

func sqlInPlaceholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}

// ResolveRoomAlias resolves an explicit persisted legacy single-segment alias (e.g. "piik" -> "piik/main")
// without ever guessing by hyphen splitting. Canonical "<project>/<room>" addresses return unchanged.
func (s *Store) ResolveRoomAlias(raw string) string {
	clean := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(raw, "#")))
	if clean == "" || IsCanonicalRoomName(clean) {
		return clean
	}
	var mapped string
	if err := s.db.QueryRow(`SELECT new_name FROM room_aliases WHERE old_name = ?`, clean).Scan(&mapped); err == nil && mapped != "" {
		return mapped
	}
	return clean
}

// ListRoomAliases returns all persisted legacy-to-canonical room aliases.
func (s *Store) ListRoomAliases() map[string]string {
	out := make(map[string]string)
	rows, err := s.db.Query(`SELECT old_name, new_name FROM room_aliases`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var oldName, newName string
		if rows.Scan(&oldName, &newName) == nil && oldName != "" && newName != "" {
			out[oldName] = newName
		}
	}
	return out
}

func getRoomDetailTx(q queryRower, name string) (RoomDetail, error) {
	var d RoomDetail
	err := q.QueryRow(
		`SELECT name, project, topic, autonomy, lead_agent, board, board_rev, board_updated_by, board_updated_at, archived_at, created_at FROM rooms WHERE name = ?`,
		name,
	).Scan(&d.Name, &d.Project, &d.Topic, &d.Autonomy, &d.LeadAgent, &d.Board, &d.BoardRev, &d.BoardUpdatedBy, &d.BoardUpdatedAt, &d.ArchivedAt, &d.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return RoomDetail{}, ErrNotFound
	}
	return d, err
}

func getAttachmentTx(q queryRower, id string) (AttachmentMeta, error) {
	var a AttachmentMeta
	var expiredAt string
	err := q.QueryRow(
		`SELECT id, room, uploader, filename, mime_type, size_bytes, sha256, expired_at, created_at FROM attachments WHERE id = ?`,
		id,
	).Scan(&a.ID, &a.Room, &a.Uploader, &a.Filename, &a.MIMEType, &a.SizeBytes, &a.SHA256, &expiredAt, &a.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return AttachmentMeta{}, ErrNotFound
	}
	if err != nil {
		return AttachmentMeta{}, err
	}
	a.Expired = expiredAt != ""
	a.IsImage = !a.Expired && IsSafeInlineImage(a.MIMEType)
	return a, nil
}

func getMessageByIDTx(q queryRower, id int64) (Message, error) {
	var m Message
	var mentionsRaw, fileIDsRaw string
	err := q.QueryRow(`
SELECT id, room, author, author_role, kind, body, mentions_json, file_ids_json, resolved_by, resolved_at, edited_at, created_at
FROM messages WHERE id = ?
`, id).Scan(&m.ID, &m.Room, &m.Author, &m.AuthorRole, &m.Kind, &m.Body, &mentionsRaw, &fileIDsRaw, &m.ResolvedBy, &m.ResolvedAt, &m.EditedAt, &m.CreatedAt)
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
			&m.ID, &m.Room, &m.Author, &m.AuthorRole, &m.Kind, &m.Body,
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
