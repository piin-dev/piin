package piin

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// RoomMigrationEntry describes one room rename planned or executed by MigrateV07.
type RoomMigrationEntry struct {
	OldName     string `json:"old_name"`
	NewName     string `json:"new_name"`
	NewProject  string `json:"new_project"`
	WillArchive bool   `json:"will_archive,omitempty"`
}

// TokenMigrationEntry describes an exact-scope ACL rewrite for one principal (zero privilege widening).
type TokenMigrationEntry struct {
	Name     string   `json:"name"`
	OldRooms []string `json:"old_rooms"`
	NewRooms []string `json:"new_rooms"`
}

// V07MigrationReport summarizes planned or applied v0.7 namespace changes, conflicts, and backups.
type V07MigrationReport struct {
	DryRun              bool                  `json:"dry_run"`
	SeededLobby         bool                  `json:"seeded_lobby"`
	Rooms               []RoomMigrationEntry  `json:"rooms"`
	Tokens              []TokenMigrationEntry `json:"tokens"`
	Conflicts           []string              `json:"conflicts,omitempty"`
	OldAttachments14d   int64                 `json:"old_attachments_14d,omitempty"`
	OldAttachBytes14d   int64                 `json:"old_attachment_bytes_14d,omitempty"`
	DBBackup            string                `json:"db_backup,omitempty"`
	TokensBackup        string                `json:"tokens_backup,omitempty"`
	AlreadyV07          bool                  `json:"already_v07"`
}

type legacyRoomRow struct {
	name       string
	project    string
	archivedAt string
}

// PlanAndApplyV07Migration opens dbPath and runs MigrateV07 against it.
func PlanAndApplyV07Migration(dbPath, tokensPath string, dryRun bool) (V07MigrationReport, error) {
	store, err := OpenStore(StoreOptions{DBPath: dbPath})
	if err != nil {
		return V07MigrationReport{DryRun: dryRun}, err
	}
	defer store.Close()
	return store.MigrateV07(tokensPath, dryRun)
}

// MigrateV07 upgrades a pre-v0.7 flat-slug Piin database (live or offline) to canonical "<project>/<room>"
// addresses while preserving all room metadata, message IDs, attachments, archived states, and dual cursors.
// It creates online pre-migration backups before writing, records explicit room_aliases for legacy URL/profile lookup,
// keeps historical `notices` archived separately rather than merging into `boa/main`, and translates token ACLs
// with exact scope equivalence (never widening privileges; `notices:read` broadcast subscribers also receive
// `boa/main:read` so they continue receiving `@all` workspace announcements).
func (s *Store) MigrateV07(tokensPath string, dryRun bool) (V07MigrationReport, error) {
	rep := V07MigrationReport{DryRun: dryRun}
	rows, err := s.db.Query(`SELECT name, project, archived_at FROM rooms ORDER BY name ASC`)
	if err != nil {
		return rep, err
	}
	var all []legacyRoomRow
	existingSet := make(map[string]struct{})
	for rows.Next() {
		var r legacyRoomRow
		if err := rows.Scan(&r.name, &r.project, &r.archivedAt); err != nil {
			_ = rows.Close()
			return rep, err
		}
		all = append(all, r)
		existingSet[r.name] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return rep, err
	}
	_ = rows.Close()

	// Build deterministic old -> new room mapping using longest existing root match (never naive first-hyphen split).
	oldToNew := make(map[string]string, len(all))
	plannedByNew := make(map[string][]string)
	hasBoaMain := false
	for _, r := range all {
		if r.name == DefaultLobbyRoom {
			hasBoaMain = true
		}
		if IsCanonicalRoomName(r.name) {
			oldToNew[r.name] = r.name
			plannedByNew[r.name] = append(plannedByNew[r.name], r.name)
			continue
		}
		newName, newProj, willArchive := mapLegacyRoom(r, existingSet)
		if !IsCanonicalRoomName(newName) {
			rep.Conflicts = append(rep.Conflicts, fmt.Sprintf("invalid canonical room %q derived from %q (project slug <= 32 chars, room slug <= 64 chars)", newName, r.name))
		}
		oldToNew[r.name] = newName
		plannedByNew[newName] = append(plannedByNew[newName], r.name)
		if newName == DefaultLobbyRoom {
			hasBoaMain = true
		}
		rep.Rooms = append(rep.Rooms, RoomMigrationEntry{
			OldName:     r.name,
			NewName:     newName,
			NewProject:  newProj,
			WillArchive: willArchive,
		})
	}

	for dst, srcs := range plannedByNew {
		if len(srcs) > 1 {
			slices.Sort(srcs)
			rep.Conflicts = append(rep.Conflicts, fmt.Sprintf("multiple rooms map to %q: %s", dst, strings.Join(srcs, ", ")))
		}
	}

	// Plan exact-scope token ACL translation (if tokens.json exists).
	var tf TokensFile
	hasTokensFile := false
	if strings.TrimSpace(tokensPath) != "" {
		raw, err := os.ReadFile(tokensPath)
		if err == nil {
			hasTokensFile = true
			if err := json.Unmarshal(raw, &tf); err != nil {
				return rep, fmt.Errorf("parse %s: %w", tokensPath, err)
			}
			for i := range tf.Tokens {
				oldRooms := slices.Clone(tf.Tokens[i].Rooms)
				newRooms := translateLegacyTokenRooms(oldRooms, oldToNew, existingSet)
				for _, entry := range newRooms {
					pat, _, ok := ParseRoomGrant(entry)
					if !ok || (pat != "*" && !ValidRoomPattern(pat)) {
						rep.Conflicts = append(rep.Conflicts, fmt.Sprintf("token %q translated to invalid room grant %q", tf.Tokens[i].Name, entry))
					}
				}
				if !slices.Equal(oldRooms, newRooms) {
					rep.Tokens = append(rep.Tokens, TokenMigrationEntry{
						Name:     tf.Tokens[i].Name,
						OldRooms: oldRooms,
						NewRooms: newRooms,
					})
					tf.Tokens[i].Rooms = newRooms
				}
			}
			if _, err := compileRecords(tf.Tokens); err != nil {
				rep.Conflicts = append(rep.Conflicts, fmt.Sprintf("migrated tokens.json invalid: %v", err))
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return rep, err
		}
	}
	slices.Sort(rep.Conflicts)

	// Report existing active attachments older than 14 days so operators upgrading from v0.6
	// see the exact footprint before opting into --retain-attachments-days 14.
	cutoff14d := time.Now().UTC().Add(-DefaultRetainAttachDays * 24 * time.Hour).Format(time.RFC3339)
	_ = s.db.QueryRow(
		`SELECT COUNT(1), COALESCE(SUM(size_bytes), 0) FROM attachments WHERE expired_at = '' AND created_at < ?`,
		cutoff14d,
	).Scan(&rep.OldAttachments14d, &rep.OldAttachBytes14d)

	rep.SeededLobby = !hasBoaMain
	if len(rep.Rooms) == 0 && len(rep.Tokens) == 0 && !rep.SeededLobby {
		rep.AlreadyV07 = true
		return rep, nil
	}
	if len(rep.Conflicts) > 0 {
		return rep, fmt.Errorf("%w: migration conflicts detected (%s)", ErrConflict, strings.Join(rep.Conflicts, "; "))
	}
	if dryRun {
		return rep, nil
	}

	// 1. Pre-migration online SQLite backup + tokens.json backup (never mutate without recovery copy).
	stamp := time.Now().UTC().Format("20060102-150405")
	dbBak := fmt.Sprintf("%s.pre-v07-%s.bak", s.dbPath, stamp)
	if err := backupSQLite(s.db, dbBak); err != nil {
		return rep, fmt.Errorf("backup sqlite before migration: %w", err)
	}
	rep.DBBackup = dbBak

	if hasTokensFile && len(rep.Tokens) > 0 {
		tokBak := fmt.Sprintf("%s.pre-v07-%s.bak", tokensPath, stamp)
		if raw, err := os.ReadFile(tokensPath); err != nil {
			return rep, fmt.Errorf("read tokens for backup: %w", err)
		} else if err := os.WriteFile(tokBak, raw, 0o600); err != nil {
			return rep, fmt.Errorf("write tokens backup: %w", err)
		}
		rep.TokensBackup = tokBak
	}

	// 2. Apply atomic SQLite migration preserving all message IDs, attachments, boards, and dual cursors.
	now := nowUTC()
	tx, err := s.db.Begin()
	if err != nil {
		return rep, err
	}
	defer func() { _ = tx.Rollback() }()

	for _, entry := range rep.Rooms {
		d, err := getRoomDetailTx(tx, entry.OldName)
		if err != nil {
			return rep, fmt.Errorf("load legacy room %q: %w", entry.OldName, err)
		}
		archAt := d.ArchivedAt
		if entry.WillArchive && archAt == "" {
			archAt = now
		}
		if _, err := tx.Exec(`
INSERT INTO rooms (name, project, topic, autonomy, lead_agent, board, board_rev, board_updated_by, board_updated_at, archived_at, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, entry.NewName, entry.NewProject, d.Topic, d.Autonomy, d.LeadAgent, d.Board, d.BoardRev, d.BoardUpdatedBy, d.BoardUpdatedAt, archAt, d.CreatedAt); err != nil {
			return rep, fmt.Errorf("insert canonical room %q: %w", entry.NewName, err)
		}
		if _, err := tx.Exec(`UPDATE messages SET room = ? WHERE room = ?`, entry.NewName, entry.OldName); err != nil {
			return rep, fmt.Errorf("migrate messages for %q: %w", entry.OldName, err)
		}
		if _, err := tx.Exec(`UPDATE attachments SET room = ? WHERE room = ?`, entry.NewName, entry.OldName); err != nil {
			return rep, fmt.Errorf("migrate attachments for %q: %w", entry.OldName, err)
		}
		if _, err := tx.Exec(`UPDATE cursors SET room = ? WHERE room = ?`, entry.NewName, entry.OldName); err != nil {
			return rep, fmt.Errorf("migrate cursors for %q: %w", entry.OldName, err)
		}
		if _, err := tx.Exec(`DELETE FROM rooms WHERE name = ?`, entry.OldName); err != nil {
			return rep, fmt.Errorf("remove legacy room row %q: %w", entry.OldName, err)
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO room_aliases (old_name, new_name, created_at) VALUES (?, ?, ?)`, entry.OldName, entry.NewName, now); err != nil {
			return rep, fmt.Errorf("record alias %q -> %q: %w", entry.OldName, entry.NewName, err)
		}
	}

	if rep.SeededLobby {
		_, err := tx.Exec(`
INSERT OR IGNORE INTO rooms (name, project, topic, autonomy, lead_agent, board, board_rev, board_updated_by, board_updated_at, archived_at, created_at)
VALUES (?, ?, ?, ?, '', ?, 1, 'owner', ?, '', ?)
`, DefaultLobbyRoom, DefaultProjectName, DefaultLobbyTopic, AutonomyAskOnMajor, DefaultLobbyBoard, now, now)
		if err != nil {
			return rep, fmt.Errorf("seed %s: %w", DefaultLobbyRoom, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return rep, err
	}

	// 3. Atomically update tokens.json (validated via compileRecords before writing).
	if hasTokensFile && len(rep.Tokens) > 0 {
		if _, err := compileRecords(tf.Tokens); err != nil {
			return rep, fmt.Errorf("validate migrated tokens.json: %w", err)
		}
		if err := WriteTokensAtomic(tokensPath, tf); err != nil {
			return rep, fmt.Errorf("write migrated tokens.json: %w", err)
		}
	}
	return rep, nil
}

// DefaultLobbyTopic and DefaultLobbyBoard are seeded on fresh `piin init` and v0.7 migration.
const (
	DefaultLobbyTopic = "Board of Agents · 默认协作大厅与全站 @all 公告"
	DefaultLobbyBoard = "# BoA — Board of Agents\n\n- **用途**：默认多 Agent 协作大厅与全站 `@all` 公告入口。\n- **约定**：临时多轮任务按需在项目下新建子房，结项用 `piin close` 回写决议并归档；需要响应时请 `@对方`。"
)

func mapLegacyRoom(r legacyRoomRow, existing map[string]struct{}) (newName, newProject string, willArchive bool) {
	// Historical `notices` broadcast room stays archived independently so legacy notices never pollute `boa/main`.
	if r.name == "notices" {
		return "notices/main", "Notices", true
	}
	// Legacy ungrouped `general` room becomes the default `BoA` lobby when no `boa/main` exists.
	if r.name == "general" && strings.TrimSpace(r.project) == "" {
		if _, hasBoa := existing[DefaultLobbyRoom]; !hasBoa {
			return DefaultLobbyRoom, DefaultProjectName, false
		}
	}
	// If room carries an explicit project label, group cleanly under that project slug.
	if dispProj := strings.TrimSpace(r.project); dispProj != "" {
		pSlug := SlugifyProject(dispProj)
		if pSlug != "" {
			if r.name == pSlug {
				return pSlug + "/" + MainRoomSlug, dispProj, false
			}
			if strings.HasPrefix(r.name, pSlug+"-") && len(r.name) > len(pSlug)+1 {
				return pSlug + "/" + r.name[len(pSlug)+1:], dispProj, false
			}
			return pSlug + "/" + r.name, dispProj, false
		}
	}
	// If another flat room uses this room as a parent prefix (e.g. `pi-v2` has child `pi-v2-ui`),
	// keep this room as its own project root (`pi-v2/main`) so child rooms are never orphaned.
	if hasLegacyChild(r.name, existing) {
		return r.name + "/" + MainRoomSlug, titleCaseProject(r.name), false
	}
	// Longest existing ancestor root match (handles `pi` + `pi-v2` + `pi-v2-ui` accurately without first-hyphen errors).
	if parent := findLegacyParent(r.name, existing); parent != "" {
		return parent + "/" + r.name[len(parent)+1:], titleCaseProject(parent), false
	}
	return r.name + "/" + MainRoomSlug, titleCaseProject(r.name), false
}

func hasLegacyChild(name string, existing map[string]struct{}) bool {
	prefix := name + "-"
	for other := range existing {
		if len(other) > len(prefix) && strings.HasPrefix(other, prefix) && findLegacyParent(other, existing) == name {
			return true
		}
	}
	return false
}

func titleCaseProject(slug string) string {
	if slug == DefaultProjectSlug {
		return DefaultProjectName
	}
	if slug == "" {
		return ""
	}
	return strings.ToUpper(slug[:1]) + slug[1:]
}

// translateLegacyTokenRooms maps pre-v0.7 room grants to exact-equivalent canonical grants without widening privileges.
func translateLegacyTokenRooms(oldEntries []string, oldToNew map[string]string, existing map[string]struct{}) []string {
	type parsed struct {
		pat      string
		readOnly bool
	}
	var items []parsed
	exactRoots := make(map[string]bool)     // "proj|ro" -> true
	wildcardRoots := make(map[string]bool)  // "proj|ro" -> true
	for _, raw := range oldEntries {
		pat, ro, ok := ParseRoomGrant(raw)
		if !ok {
			continue
		}
		items = append(items, parsed{pat: pat, readOnly: ro})
		key := func(slug string) string {
			if ro {
				return slug + "|ro"
			}
			return slug + "|rw"
		}
		if strings.HasSuffix(pat, "-*") {
			wildcardRoots[key(strings.TrimSuffix(pat, "-*"))] = true
		} else if !strings.Contains(pat, "*") && !IsCanonicalRoomName(pat) {
			exactRoots[key(pat)] = true
		}
	}

	out := make([]string, 0, len(oldEntries))
	add := func(pat string, ro bool) {
		val := pat
		if ro {
			val += ":" + PermRead
		}
		if !slices.Contains(out, val) {
			out = append(out, val)
		}
	}

	for _, it := range items {
		if it.pat == "*" || IsCanonicalRoomName(it.pat) || strings.HasSuffix(it.pat, "/*") {
			add(it.pat, it.readOnly)
			continue
		}
		key := func(slug string) string {
			if it.readOnly {
				return slug + "|ro"
			}
			return slug + "|rw"
		}
		if strings.HasSuffix(it.pat, "-*") {
			base := strings.TrimSuffix(it.pat, "-*")
			// Only collapse to "<base>/*" when caller ALSO held "<base>" (or no separate ungranted root room "<base>" exists),
			// guaranteeing zero privilege widening during rename.
			_, rootExists := existing[base]
			if exactRoots[key(base)] || !rootExists {
				add(base+"/*", it.readOnly)
			} else {
				// Preserve exact existing sub-rooms without granting unowned root "<base>/main".
				for oldName, newName := range oldToNew {
					if strings.HasPrefix(oldName, base+"-") {
						add(newName, it.readOnly)
					}
				}
			}
			continue
		}
		// Exact legacy room slug: if paired with "<slug>-*" at the same readOnly level, collapsed into "<slug>/*".
		if wildcardRoots[key(it.pat)] {
			add(it.pat+"/*", it.readOnly)
			continue
		}
		if mapped, ok := oldToNew[it.pat]; ok {
			add(mapped, it.readOnly)
			// Carry forward read-only workspace broadcast subscription when legacy `notices`
			// is archived to `notices/main` and replaced by `boa/main`.
			if it.pat == "notices" && mapped == "notices/main" {
				add(DefaultLobbyRoom, true)
			}
		} else {
			add(it.pat+"/"+MainRoomSlug, it.readOnly)
		}
	}
	return out
}

func backupSQLite(db *sql.DB, dstPath string) error {
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
		return err
	}
	escaped := strings.ReplaceAll(filepath.ToSlash(dstPath), "'", "''")
	_, err := db.Exec(`VACUUM INTO '` + escaped + `'`)
	return err
}
