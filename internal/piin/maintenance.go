package piin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// StorageStats reports current database, WAL, and attachment disk usage.
type StorageStats struct {
	Rooms           int64 `json:"rooms"`
	Messages        int64 `json:"messages"`
	OpenQuestions   int64 `json:"open_questions"`
	Attachments     int64 `json:"attachments"`
	AttachmentBytes int64 `json:"attachment_bytes"`
	MaxStorageBytes int64 `json:"max_storage_bytes"`
	DBBytes         int64 `json:"db_bytes"`
	WALBytes        int64 `json:"wal_bytes"`
}

// PruneOptions configures orphan attachment GC and optional old-message pruning.
type PruneOptions struct {
	OrphanOlderThan   time.Duration
	MessagesOlderThan time.Duration
	DryRun            bool
	Vacuum            bool
}

// PruneReport summarizes items deleted (or eligible under DryRun) and bytes reclaimed.
type PruneReport struct {
	PrunedMessages    int64 `json:"pruned_messages"`
	PrunedAttachments int64 `json:"pruned_attachments"`
	FreedBytes        int64 `json:"freed_bytes"`
}

// Stats returns current row counts and disk usage for DB, WAL, and attachments.
func (s *Store) Stats() (StorageStats, error) {
	st := StorageStats{MaxStorageBytes: s.maxStorageBytes}
	if err := s.db.QueryRow(`SELECT COUNT(1) FROM rooms`).Scan(&st.Rooms); err != nil {
		return st, err
	}
	if err := s.db.QueryRow(`SELECT COUNT(1) FROM messages`).Scan(&st.Messages); err != nil {
		return st, err
	}
	if err := s.db.QueryRow(`SELECT COUNT(1) FROM messages WHERE kind = 'ask_human' AND resolved_at = ''`).Scan(&st.OpenQuestions); err != nil {
		return st, err
	}
	if err := s.db.QueryRow(`SELECT COUNT(1), COALESCE(SUM(size_bytes), 0) FROM attachments`).Scan(&st.Attachments, &st.AttachmentBytes); err != nil {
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

// Prune reclaims unreferenced orphan attachments and optionally prunes old messages
// while always preserving unresolved ask_human questions.
func (s *Store) Prune(opts PruneOptions) (PruneReport, error) {
	var rep PruneReport
	now := time.Now().UTC()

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

	// Collect all attachment IDs still referenced by remaining (or surviving under DryRun) messages.
	referenced := make(map[string]struct{})
	refQuery := `SELECT file_ids_json FROM messages WHERE file_ids_json != '[]'`
	var refArgs []any
	if opts.DryRun && opts.MessagesOlderThan > 0 {
		msgCutoff := now.Add(-opts.MessagesOlderThan).Format(time.RFC3339)
		refQuery = `SELECT file_ids_json FROM messages WHERE file_ids_json != '[]' AND (created_at >= ? OR (kind = 'ask_human' AND resolved_at = ''))`
		refArgs = append(refArgs, msgCutoff)
	}
	rows, err := s.db.Query(refQuery, refArgs...)
	if err != nil {
		return rep, err
	}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			_ = rows.Close()
			return rep, err
		}
		var ids []string
		if json.Unmarshal([]byte(raw), &ids) == nil {
			for _, id := range ids {
				referenced[id] = struct{}{}
			}
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return rep, err
	}
	_ = rows.Close()

	// Find unreferenced attachments older than OrphanOlderThan (or zero duration = all unreferenced).
	orphanCutoff := ""
	if opts.OrphanOlderThan > 0 {
		orphanCutoff = now.Add(-opts.OrphanOlderThan).Format(time.RFC3339)
	}

	type attRow struct {
		id        string
		sizeBytes int64
		createdAt string
	}
	aRows, err := s.db.Query(`SELECT id, size_bytes, created_at FROM attachments`)
	if err != nil {
		return rep, err
	}
	knownIDs := make(map[string]struct{})
	var toDelete []attRow
	for aRows.Next() {
		var a attRow
		if err := aRows.Scan(&a.id, &a.sizeBytes, &a.createdAt); err != nil {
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
	if interval <= 0 {
		interval = 6 * time.Hour
	}
	if orphanAge <= 0 {
		orphanAge = 24 * time.Hour
	}
	go func() {
		_, _ = s.Prune(PruneOptions{OrphanOlderThan: orphanAge})
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _ = s.Prune(PruneOptions{OrphanOlderThan: orphanAge})
			}
		}
	}()
}
