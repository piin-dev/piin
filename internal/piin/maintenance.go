package piin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// StorageStats reports current database, WAL, room, and attachment disk usage.
type StorageStats struct {
	Rooms              int64 `json:"rooms"`
	ArchivedRooms      int64 `json:"archived_rooms"`
	Messages           int64 `json:"messages"`
	OpenQuestions      int64 `json:"open_questions"`
	Attachments        int64 `json:"attachments"`
	ExpiredAttachments int64 `json:"expired_attachments"`
	AttachmentBytes    int64 `json:"attachment_bytes"`
	MaxStorageBytes    int64 `json:"max_storage_bytes"`
	DBBytes            int64 `json:"db_bytes"`
	WALBytes           int64 `json:"wal_bytes"`
}

// PruneOptions configures orphan attachment GC, decoupled binary attachment expiration,
// and optional old-message pruning.
type PruneOptions struct {
	OrphanOlderThan              time.Duration
	MessagesOlderThan            time.Duration
	AttachmentsOlderThan         time.Duration // expire binary blobs on disk older than this while preserving text/decisions/metadata stubs
	ArchivedAttachmentsOlderThan time.Duration // expire binary blobs in archived rooms older than this after archived_at
	DryRun                       bool
	Vacuum                       bool
}

// PruneReport summarizes items deleted or expired (or eligible under DryRun) and bytes reclaimed.
type PruneReport struct {
	PrunedMessages     int64 `json:"pruned_messages"`
	PrunedAttachments  int64 `json:"pruned_attachments"`
	ExpiredAttachments int64 `json:"expired_attachments"`
	FreedBytes         int64 `json:"freed_bytes"`
}

// Stats returns current row counts and disk usage for DB, WAL, and attachments.
func (s *Store) Stats() (StorageStats, error) {
	st := StorageStats{MaxStorageBytes: s.maxStorageBytes}
	if err := s.db.QueryRow(`SELECT COUNT(1) FROM rooms WHERE archived_at = ''`).Scan(&st.Rooms); err != nil {
		return st, err
	}
	if err := s.db.QueryRow(`SELECT COUNT(1) FROM rooms WHERE archived_at != ''`).Scan(&st.ArchivedRooms); err != nil {
		return st, err
	}
	if err := s.db.QueryRow(`SELECT COUNT(1) FROM messages`).Scan(&st.Messages); err != nil {
		return st, err
	}
	if err := s.db.QueryRow(`SELECT COUNT(1) FROM messages WHERE kind = 'ask_human' AND resolved_at = ''`).Scan(&st.OpenQuestions); err != nil {
		return st, err
	}
	if err := s.db.QueryRow(`SELECT COUNT(1), COALESCE(SUM(size_bytes), 0) FROM attachments WHERE expired_at = ''`).Scan(&st.Attachments, &st.AttachmentBytes); err != nil {
		return st, err
	}
	if err := s.db.QueryRow(`SELECT COUNT(1) FROM attachments WHERE expired_at != ''`).Scan(&st.ExpiredAttachments); err != nil {
		return st, err
	}
	if fi, err := os.Stat(s.dbPath); err == nil {
		st.DBBytes = fi.Size()
	}
	if fi, err := os.Stat(s.dbPath + "-wal"); err == nil {
		st.WALBytes = fi.Size()
	}
	return st, nil
}

// Prune reclaims unreferenced orphan attachments, optionally expires old binary attachments on disk
// while keeping lightweight message text and filename stubs searchable, and optionally prunes old messages
// while always preserving unresolved ask_human questions.
func (s *Store) Prune(opts PruneOptions) (PruneReport, error) {
	var rep PruneReport
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339)

	if opts.MessagesOlderThan > 0 {
		msgCutoff := now.Add(-opts.MessagesOlderThan).Format(time.RFC3339)
		if opts.DryRun {
			if err := s.db.QueryRow(
				`SELECT COUNT(1) FROM messages WHERE created_at < ? AND NOT (kind = 'ask_human' AND resolved_at = '')`,
				msgCutoff,
			).Scan(&rep.PrunedMessages); err != nil {
				return rep, err
			}
		} else {
			res, err := s.db.Exec(
				`DELETE FROM messages WHERE created_at < ? AND NOT (kind = 'ask_human' AND resolved_at = '')`,
				msgCutoff,
			)
			if err != nil {
				return rep, err
			}
			rep.PrunedMessages, _ = res.RowsAffected()
		}
	}

	// Collect all attachment IDs still referenced by remaining messages, plus IDs pinned to open ask_human cards.
	referenced := make(map[string]struct{})
	openAskFiles := make(map[string]struct{})
	refQuery := `SELECT file_ids_json, kind, resolved_at FROM messages WHERE file_ids_json != '[]'`
	var refArgs []any
	if opts.DryRun && opts.MessagesOlderThan > 0 {
		msgCutoff := now.Add(-opts.MessagesOlderThan).Format(time.RFC3339)
		refQuery = `SELECT file_ids_json, kind, resolved_at FROM messages WHERE file_ids_json != '[]' AND (created_at >= ? OR (kind = 'ask_human' AND resolved_at = ''))`
		refArgs = append(refArgs, msgCutoff)
	}
	rows, err := s.db.Query(refQuery, refArgs...)
	if err != nil {
		return rep, err
	}
	for rows.Next() {
		var raw, kind, resolvedAt string
		if err := rows.Scan(&raw, &kind, &resolvedAt); err != nil {
			_ = rows.Close()
			return rep, err
		}
		var ids []string
		if json.Unmarshal([]byte(raw), &ids) == nil {
			isOpenAsk := kind == KindAskHuman && resolvedAt == ""
			for _, id := range ids {
				referenced[id] = struct{}{}
				if isOpenAsk {
					openAskFiles[id] = struct{}{}
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return rep, err
	}
	_ = rows.Close()

	// Decoupled binary attachment expiration: frees disk blobs for aged or archived-room files
	// while keeping the SQLite message text, decisions, boards, and filename stub searchable.
	if opts.AttachmentsOlderThan > 0 || opts.ArchivedAttachmentsOlderThan > 0 {
		attCutoff := ""
		if opts.AttachmentsOlderThan > 0 {
			attCutoff = now.Add(-opts.AttachmentsOlderThan).Format(time.RFC3339)
		}
		archCutoff := ""
		if opts.ArchivedAttachmentsOlderThan > 0 {
			archCutoff = now.Add(-opts.ArchivedAttachmentsOlderThan).Format(time.RFC3339)
		}
		type expRow struct {
			id         string
			sizeBytes  int64
			createdAt  string
			archivedAt string
		}
		eRows, err := s.db.Query(`
SELECT a.id, a.size_bytes, a.created_at, COALESCE(r.archived_at, '')
FROM attachments a
LEFT JOIN rooms r ON r.name = a.room
WHERE a.expired_at = ''
`)
		if err != nil {
			return rep, err
		}
		var toExpire []expRow
		for eRows.Next() {
			var e expRow
			if err := eRows.Scan(&e.id, &e.sizeBytes, &e.createdAt, &e.archivedAt); err != nil {
				_ = eRows.Close()
				return rep, err
			}
			if _, ok := openAskFiles[e.id]; ok {
				continue
			}
			if _, ok := referenced[e.id]; !ok {
				continue // unreferenced orphans are hard-deleted below
			}
			aged := attCutoff != "" && e.createdAt < attCutoff
			archivedAged := archCutoff != "" && e.archivedAt != "" && e.archivedAt < archCutoff
			if aged || archivedAged {
				toExpire = append(toExpire, e)
			}
		}
		if err := eRows.Err(); err != nil {
			_ = eRows.Close()
			return rep, err
		}
		_ = eRows.Close()

		for _, e := range toExpire {
			rep.ExpiredAttachments++
			rep.FreedBytes += e.sizeBytes
			if opts.DryRun {
				continue
			}
			if _, err := s.db.Exec(`UPDATE attachments SET expired_at = ?, size_bytes = 0 WHERE id = ?`, nowStr, e.id); err != nil {
				return rep, err
			}
			_ = os.Remove(filepath.Join(s.filesDir, e.id))
		}
	}

	// Find unreferenced attachments older than OrphanOlderThan (or zero duration = all unreferenced).
	orphanCutoff := ""
	if opts.OrphanOlderThan > 0 {
		orphanCutoff = now.Add(-opts.OrphanOlderThan).Format(time.RFC3339)
	}

	type attRow struct {
		id        string
		sizeBytes int64
		createdAt string
		expiredAt string
	}
	aRows, err := s.db.Query(`SELECT id, size_bytes, created_at, expired_at FROM attachments`)
	if err != nil {
		return rep, err
	}
	knownIDs := make(map[string]struct{})
	var toDelete []attRow
	for aRows.Next() {
		var a attRow
		if err := aRows.Scan(&a.id, &a.sizeBytes, &a.createdAt, &a.expiredAt); err != nil {
			_ = aRows.Close()
			return rep, err
		}
		knownIDs[a.id] = struct{}{}
		if _, ok := referenced[a.id]; ok {
			continue
		}
		if orphanCutoff != "" && a.createdAt >= orphanCutoff {
			continue
		}
		toDelete = append(toDelete, a)
	}
	if err := aRows.Err(); err != nil {
		_ = aRows.Close()
		return rep, err
	}
	_ = aRows.Close()

	for _, a := range toDelete {
		rep.PrunedAttachments++
		rep.FreedBytes += a.sizeBytes
		if opts.DryRun {
			continue
		}
		if _, err := s.db.Exec(`DELETE FROM attachments WHERE id = ?`, a.id); err != nil {
			return rep, err
		}
		_ = os.Remove(filepath.Join(s.filesDir, a.id))
	}

	// Also sweep unindexed dangling f_* blobs on disk (e.g. left by interrupted writes or legacy room deletes).
	if entries, err := os.ReadDir(s.filesDir); err == nil {
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasPrefix(ent.Name(), "f_") {
				continue
			}
			if _, ok := knownIDs[ent.Name()]; ok {
				continue
			}
			info, err := ent.Info()
			if err != nil {
				continue
			}
			if opts.OrphanOlderThan > 0 && now.Sub(info.ModTime().UTC()) < opts.OrphanOlderThan {
				continue
			}
			rep.PrunedAttachments++
			rep.FreedBytes += info.Size()
			if !opts.DryRun {
				_ = os.Remove(filepath.Join(s.filesDir, ent.Name()))
			}
		}
	}

	if opts.Vacuum && !opts.DryRun {
		_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
		if _, err := s.db.Exec(`VACUUM`); err != nil {
			return rep, err
		}
	}
	return rep, nil
}

// StartOrphanGC periodically removes abandoned unreferenced attachments older than orphanAge
// so cancelled composer uploads never leak storage quota indefinitely.
func (s *Store) StartOrphanGC(ctx context.Context, interval, orphanAge time.Duration) {
	s.StartMaintenance(ctx, interval, PruneOptions{OrphanOlderThan: orphanAge})
}

// StartMaintenance runs periodic orphan GC plus optional decoupled attachment retention.
func (s *Store) StartMaintenance(ctx context.Context, interval time.Duration, opts PruneOptions) {
	if interval <= 0 {
		interval = 6 * time.Hour
	}
	if opts.OrphanOlderThan <= 0 {
		opts.OrphanOlderThan = 24 * time.Hour
	}
	go func() {
		_, _ = s.Prune(opts)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _ = s.Prune(opts)
			}
		}
	}()
}
