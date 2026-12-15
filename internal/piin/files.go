package piin

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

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

// detectAttachmentType handles multipart clients that send every file as binary.
// A filename or client label alone cannot make a file an inline image.
func detectAttachmentType(name, declared string, data []byte) string {
	kind, _, err := mime.ParseMediaType(declared)
	if err != nil || kind == "application/octet-stream" {
		kind, _, _ = mime.ParseMediaType(mime.TypeByExtension(filepath.Ext(name)))
	}
	if kind == "" || kind == "application/octet-stream" || IsSafeInlineImage(kind) {
		sniffed := http.DetectContentType(data)
		if IsSafeInlineImage(sniffed) || kind == "" {
			return sniffed
		}
		if IsSafeInlineImage(kind) {
			return "application/octet-stream"
		}
	}
	return kind
}

// Older CLI uploads stored a generic content type. Read a small prefix only for
// likely image files. Do not rewrite existing data during reads.
func (s *Store) classifyAttachment(a *AttachmentMeta) {
	if a.Expired {
		return
	}
	if a.MIMEType == "application/octet-stream" && filepath.Base(a.ID) == a.ID {
		switch strings.ToLower(filepath.Ext(a.Filename)) {
		case ".jpg", ".jpeg", ".png", ".gif", ".webp":
			if f, err := os.Open(filepath.Join(s.filesDir, a.ID)); err == nil {
				var prefix [512]byte
				n, _ := f.Read(prefix[:])
				_ = f.Close()
				if kind := http.DetectContentType(prefix[:n]); IsSafeInlineImage(kind) {
					a.MIMEType = kind
				}
			}
		}
	}
	a.IsImage = IsSafeInlineImage(a.MIMEType)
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

	var totalBytes int64
	if err := s.db.QueryRow(`SELECT COALESCE(SUM(size_bytes), 0) FROM attachments WHERE expired_at = ''`).Scan(&totalBytes); err != nil {
		return AttachmentMeta{}, err
	}
	if totalBytes+int64(len(data)) > s.maxStorageBytes {
		return AttachmentMeta{}, fmt.Errorf("%w: quota %d MiB reached", ErrStorageFull, s.maxStorageBytes/(1024*1024))
	}

	cleanName := sanitizeFilename(filename)
	mimeType = detectAttachmentType(cleanName, mimeType, data)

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
	var archivedAt string
	if err := tx.QueryRow(`SELECT archived_at FROM rooms WHERE name = ?`, room).Scan(&archivedAt); err != nil {
		_ = os.Remove(diskPath)
		return AttachmentMeta{}, err
	}
	if archivedAt != "" {
		_ = os.Remove(diskPath)
		return AttachmentMeta{}, fmt.Errorf("%w: room #%s is archived; reopen before uploading files", ErrConflict, room)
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
	meta, err := s.getAttachmentTx(s.db, fileID)
	if err != nil {
		return AttachmentMeta{}, nil, err
	}
	if !p.CanAccessRoom(meta.Room) {
		return AttachmentMeta{}, nil, ErrForbidden
	}
	if meta.Expired {
		return AttachmentMeta{}, nil, fmt.Errorf("%w: attachment %q expired by retention policy", ErrGone, meta.Filename)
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
