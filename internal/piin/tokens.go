package piin

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// TokenRecord is the on-disk JSON schema for a single token in tokens.json.
// Only sha256 hashes of bearer tokens are stored on disk.
type TokenRecord struct {
	Name        string   `json:"name"`
	Role        string   `json:"role,omitempty"`
	TokenSHA256 string   `json:"token_sha256"`
	Rooms       []string `json:"rooms"`
	Perms       []string `json:"perms,omitempty"`
}

// TokensFile is the JSON structure of tokens.json.
type TokensFile struct {
	Tokens []TokenRecord `json:"tokens"`
}

// GenerateToken returns a cryptographically random bearer token with a readable prefix.
func GenerateToken() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "piin_" + hex.EncodeToString(buf), nil
}

// HashToken returns the lowercase SHA-256 hex digest of a raw bearer token.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

type compiledEntry struct {
	principal Principal
	hashBytes []byte
}

// Authenticator authenticates Bearer tokens against either a hot-reloaded
// tokens.json file or an in-memory slice (for tests).
type Authenticator struct {
	mu       sync.RWMutex
	writeMu  sync.Mutex
	filePath string
	lastInfo os.FileInfo
	modTime  time.Time
	fileSize int64
	entries  []compiledEntry
}

// WriteTokensAtomic writes tokens.json via a unique temp file with 0600 mode, fsyncs,
// and retries rename briefly to tolerate transient Windows file-sharing locks.
func WriteTokensAtomic(path string, tf TokensFile) error {
	b, err := json.MarshalIndent(tf, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "tokens-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	_ = f.Chmod(0o600)
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}

	var lastErr error
	for range 6 {
		if err := os.Rename(tmpPath, path); err == nil {
			cleanup = false
			return nil
		} else {
			lastErr = err
			time.Sleep(50 * time.Millisecond)
		}
	}
	return lastErr
}

// NewFileAuthenticator loads tokens from path and hot-reloads on identity/mtime/size changes.
func NewFileAuthenticator(path string) (*Authenticator, error) {
	a := &Authenticator{filePath: path}
	if err := a.reloadIfNeeded(true); err != nil {
		return nil, err
	}
	return a, nil
}

// NewStaticAuthenticator builds an in-memory authenticator from token records.
func NewStaticAuthenticator(records []TokenRecord) (*Authenticator, error) {
	entries, err := compileRecords(records)
	if err != nil {
		return nil, err
	}
	return &Authenticator{entries: entries}, nil
}

func compileRecords(records []TokenRecord) ([]compiledEntry, error) {
	out := make([]compiledEntry, 0, len(records))
	seenNames := make(map[string]struct{}, len(records))
	seenHashes := make(map[string]struct{}, len(records))

	for i, rec := range records {
		name := strings.TrimSpace(rec.Name)
		if !ValidPrincipalName(name) {
			return nil, fmt.Errorf("%w: tokens[%d]: invalid principal name %q (expected [a-z0-9][a-z0-9._-]{0,63})", ErrInvalidInput, i, rec.Name)
		}
		if _, dup := seenNames[name]; dup {
			return nil, fmt.Errorf("%w: tokens[%d]: duplicate principal name %q", ErrConflict, i, name)
		}
		seenNames[name] = struct{}{}

		hashHex := strings.ToLower(strings.TrimSpace(rec.TokenSHA256))
		hashBytes, err := hex.DecodeString(hashHex)
		if err != nil || len(hashBytes) != sha256.Size {
			return nil, fmt.Errorf("%w: tokens[%d] (%s): invalid token_sha256", ErrInvalidInput, i, name)
		}
		if _, dup := seenHashes[hashHex]; dup {
			return nil, fmt.Errorf("%w: tokens[%d] (%s): duplicate token_sha256", ErrConflict, i, name)
		}
		seenHashes[hashHex] = struct{}{}

		role := strings.ToLower(strings.TrimSpace(rec.Role))
		if role == "" {
			role = RoleAgent
		}
		if role != RoleHuman && role != RoleAgent {
			return nil, fmt.Errorf("%w: tokens[%d] (%s): invalid role %q", ErrInvalidInput, i, name, role)
		}

		perms := rec.Perms
		if len(perms) == 0 {
			perms = []string{PermRead, PermPost, PermBoard}
		} else {
			cleanPerms := make([]string, 0, len(perms))
			for _, perm := range perms {
				perm = strings.ToLower(strings.TrimSpace(perm))
				if !ValidPerm(perm) {
					return nil, fmt.Errorf("%w: tokens[%d] (%s): unknown perm %q (expected read|post|board|admin)", ErrInvalidInput, i, name, perm)
				}
				if !slices.Contains(cleanPerms, perm) {
					cleanPerms = append(cleanPerms, perm)
				}
			}
			perms = cleanPerms
		}

		rooms := rec.Rooms
		if len(rooms) == 0 {
			return nil, fmt.Errorf("%w: tokens[%d] (%s): rooms list cannot be empty", ErrInvalidInput, i, name)
		}
		cleanRooms := make([]string, 0, len(rooms))
		for _, entry := range rooms {
			pat, readOnly, ok := ParseRoomGrant(entry)
			if !ok {
				return nil, fmt.Errorf("%w: tokens[%d] (%s): invalid room grant %q (use room/glob or <room>:read)", ErrInvalidInput, i, name, entry)
			}
			norm := pat
			if readOnly {
				norm = pat + ":" + PermRead
			}
			if !slices.Contains(cleanRooms, norm) {
				cleanRooms = append(cleanRooms, norm)
			}
		}

		out = append(out, compiledEntry{
			principal: Principal{
				Name:  name,
				Role:  role,
				Rooms: cleanRooms,
				Perms: slices.Clone(perms),
			},
			hashBytes: hashBytes,
		})
	}
	return out, nil
}

func (a *Authenticator) reloadIfNeeded(force bool) error {
	if a.filePath == "" {
		return nil
	}
	info, err := os.Stat(a.filePath)
	if err != nil {
		// Fail closed when tokens.json has been deleted so revoked tokens never survive forever.
		if errors.Is(err, os.ErrNotExist) {
			a.mu.Lock()
			a.entries = nil
			a.lastInfo = nil
			a.mu.Unlock()
		}
		return err
	}

	a.mu.RLock()
	unchanged := !force &&
		a.lastInfo != nil &&
		os.SameFile(a.lastInfo, info) &&
		info.ModTime().Equal(a.modTime) &&
		info.Size() == a.fileSize
	a.mu.RUnlock()
	if unchanged {
		return nil
	}

	raw, err := os.ReadFile(a.filePath)
	if err != nil {
		return err
	}
	var tf TokensFile
	if err := json.Unmarshal(raw, &tf); err != nil {
		return fmt.Errorf("parse %s: %w", a.filePath, err)
	}
	entries, err := compileRecords(tf.Tokens)
	if err != nil {
		return fmt.Errorf("validate %s: %w", a.filePath, err)
	}

	a.mu.Lock()
	a.entries = entries
	a.lastInfo = info
	a.modTime = info.ModTime()
	a.fileSize = info.Size()
	a.mu.Unlock()
	return nil
}

// Authenticate validates a raw bearer token in constant time over all entries.
func (a *Authenticator) Authenticate(rawToken string) (*Principal, bool) {
	if rawToken == "" {
		return nil, false
	}
	_ = a.reloadIfNeeded(false)

	digest := sha256.Sum256([]byte(rawToken))

	a.mu.RLock()
	defer a.mu.RUnlock()

	var matched *Principal
	for i := range a.entries {
		if subtle.ConstantTimeCompare(digest[:], a.entries[i].hashBytes) == 1 {
			p := a.entries[i].principal
			matched = &p
		}
	}
	if matched == nil {
		return nil, false
	}
	return matched, true
}

// AuthenticateRequest extracts the Bearer token from the Authorization header.
func (a *Authenticator) AuthenticateRequest(r *http.Request) (*Principal, error) {
	header := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(header) <= len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return nil, errors.New("missing Bearer token")
	}
	token := strings.TrimSpace(header[len(prefix):])
	p, ok := a.Authenticate(token)
	if !ok {
		return nil, errors.New("invalid token")
	}
	return p, nil
}

// ListPrincipals returns all configured principals (metadata only, never token hashes).
func (a *Authenticator) ListPrincipals() []Principal {
	_ = a.reloadIfNeeded(false)
	a.mu.RLock()
	defer a.mu.RUnlock()
	return clonePrincipals(a.entries)
}

// ListRoomMembers returns only principals permitted to access room (zero ACL leak across projects).
func (a *Authenticator) ListRoomMembers(room string) []RoomMember {
	_ = a.reloadIfNeeded(false)
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]RoomMember, 0, len(a.entries))
	for _, e := range a.entries {
		if e.principal.CanAccessRoom(room) {
			out = append(out, RoomMember{
				Name:     e.principal.Name,
				Role:     e.principal.Role,
				ReadOnly: !e.principal.HasRoomPerm(room, PermPost),
			})
		}
	}
	return out
}

// ListVisiblePrincipals returns principals visible to viewer across Overview without leaking private rooms:
//   - Broad ("*") viewers see all configured principals with their room patterns (for project filtering).
//   - Scoped viewers see themselves plus peers sharing at least one accessible room in visibleRooms.
func (a *Authenticator) ListVisiblePrincipals(viewer *Principal, visibleRooms []string) []RoomMember {
	_ = a.reloadIfNeeded(false)
	a.mu.RLock()
	defer a.mu.RUnlock()
	viewerBroad := viewer == nil || viewer.HasWildcardRooms()
	out := make([]RoomMember, 0, len(a.entries))
	for _, e := range a.entries {
		ep := e.principal
		if viewerBroad {
			out = append(out, RoomMember{
				Name:  ep.Name,
				Role:  ep.Role,
				Rooms: slices.Clone(ep.Rooms),
			})
			continue
		}
		var shared []string
		for _, rn := range visibleRooms {
			if ep.CanAccessRoom(rn) {
				shared = append(shared, rn)
			}
		}
		if len(shared) == 0 && (viewer == nil || !strings.EqualFold(ep.Name, viewer.Name)) {
			continue
		}
		out = append(out, RoomMember{
			Name:  ep.Name,
			Role:  ep.Role,
			Rooms: shared,
		})
	}
	return out
}

// PrincipalHasRoomPerm reports whether the named principal currently holds perm on room.
func (a *Authenticator) PrincipalHasRoomPerm(name, room, perm string) bool {
	_ = a.reloadIfNeeded(false)
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, e := range a.entries {
		if strings.EqualFold(e.principal.Name, name) {
			return e.principal.HasRoomPerm(room, perm)
		}
	}
	return false
}

func clonePrincipals(entries []compiledEntry) []Principal {
	out := make([]Principal, 0, len(entries))
	for _, e := range entries {
		p := e.principal
		p.Rooms = slices.Clone(p.Rooms)
		p.Perms = slices.Clone(p.Perms)
		out = append(out, p)
	}
	return out
}

func findCompiledPrincipal(entries []compiledEntry, handle string) (Principal, error) {
	for _, e := range entries {
		if e.principal.Name == handle {
			p := e.principal
			p.Rooms = slices.Clone(p.Rooms)
			p.Perms = slices.Clone(p.Perms)
			return p, nil
		}
	}
	return Principal{}, fmt.Errorf("internal error locating principal %q", handle)
}

func findRecordIndex(recs []TokenRecord, handle string) int {
	for i := range recs {
		if strings.ToLower(strings.TrimSpace(recs[i].Name)) == handle {
			return i
		}
	}
	return -1
}

func countAdmins(entries []compiledEntry) int {
	n := 0
	for _, e := range entries {
		if !e.principal.HasPerm(PermAdmin) {
			continue
		}
		for _, r := range e.principal.Rooms {
			if _, ro, ok := ParseRoomGrant(r); ok && !ro {
				n++
				break
			}
		}
	}
	return n
}

func (a *Authenticator) loadRecordsForWriteLocked() ([]TokenRecord, error) {
	if a.filePath != "" {
		raw, err := os.ReadFile(a.filePath)
		if err != nil {
			return nil, err
		}
		var tf TokensFile
		if err := json.Unmarshal(raw, &tf); err != nil {
			return nil, fmt.Errorf("parse %s: %w", a.filePath, err)
		}
		return tf.Tokens, nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	recs := make([]TokenRecord, 0, len(a.entries))
	for _, e := range a.entries {
		recs = append(recs, TokenRecord{
			Name:        e.principal.Name,
			Role:        e.principal.Role,
			TokenSHA256: hex.EncodeToString(e.hashBytes),
			Rooms:       slices.Clone(e.principal.Rooms),
			Perms:       slices.Clone(e.principal.Perms),
		})
	}
	return recs, nil
}

// mutate is the single writer for tokens.json: locks writeMu, loads records, applies fn,
// validates schema + last-admin invariant, writes atomically, and updates memory.
func (a *Authenticator) mutate(requireAdmin bool, fn func([]TokenRecord) ([]TokenRecord, error)) ([]compiledEntry, error) {
	a.writeMu.Lock()
	defer a.writeMu.Unlock()

	recs, err := a.loadRecordsForWriteLocked()
	if err != nil {
		return nil, err
	}
	beforeEntries, _ := compileRecords(recs)
	hadAdmin := countAdmins(beforeEntries) > 0
	next, err := fn(recs)
	if err != nil {
		return nil, err
	}
	if len(next) == 0 {
		return nil, fmt.Errorf("%w: refusing to leave zero tokens", ErrInvalidInput)
	}
	entries, err := compileRecords(next)
	if err != nil {
		return nil, err
	}
	if requireAdmin && hadAdmin && countAdmins(entries) == 0 {
		return nil, fmt.Errorf("%w: at least one admin principal must remain", ErrInvalidInput)
	}
	if a.filePath != "" {
		if err := WriteTokensAtomic(a.filePath, TokensFile{Tokens: next}); err != nil {
			return nil, err
		}
		info, _ := os.Stat(a.filePath)
		a.mu.Lock()
		a.entries = entries
		if info != nil {
			a.lastInfo = info
			a.modTime = info.ModTime()
			a.fileSize = info.Size()
		}
		a.mu.Unlock()
		return entries, nil
	}
	a.mu.Lock()
	a.entries = entries
	a.mu.Unlock()
	return entries, nil
}

// CreateToken issues a new Bearer token (or replaces when replace=true) and writes tokens.json atomically.
func (a *Authenticator) CreateToken(name, role string, rooms, perms []string, replace bool) (Principal, string, error) {
	handle := strings.ToLower(strings.TrimSpace(name))
	if !ValidPrincipalName(handle) {
		return Principal{}, "", fmt.Errorf("%w: invalid principal name %q (use lowercase letters, digits, -, _, .)", ErrInvalidInput, name)
	}
	r := strings.ToLower(strings.TrimSpace(role))
	if r == "" {
		r = RoleAgent
	}
	if len(rooms) == 0 {
		return Principal{}, "", fmt.Errorf("%w: rooms cannot be empty", ErrInvalidInput)
	}
	if len(perms) == 0 {
		perms = []string{PermRead, PermPost, PermBoard}
	}
	rawTok, err := GenerateToken()
	if err != nil {
		return Principal{}, "", err
	}
	rec := TokenRecord{
		Name:        handle,
		Role:        r,
		TokenSHA256: HashToken(rawTok),
		Rooms:       slices.Clone(rooms),
		Perms:       slices.Clone(perms),
	}

	entries, err := a.mutate(true, func(recs []TokenRecord) ([]TokenRecord, error) {
		if idx := findRecordIndex(recs, handle); idx >= 0 {
			if !replace {
				return nil, fmt.Errorf("%w: principal %q already exists", ErrConflict, handle)
			}
			recs[idx] = rec
			return recs, nil
		}
		return append(recs, rec), nil
	})
	if err != nil {
		return Principal{}, "", err
	}
	p, err := findCompiledPrincipal(entries, handle)
	return p, rawTok, err
}

// UpdateToken updates a principal's role, rooms, and/or perms without invalidating its current Bearer token.
func (a *Authenticator) UpdateToken(name string, role *string, rooms, perms []string) (Principal, error) {
	handle := strings.ToLower(strings.TrimSpace(name))
	if handle == "" {
		return Principal{}, fmt.Errorf("%w: principal name is required", ErrInvalidInput)
	}
	entries, err := a.mutate(true, func(recs []TokenRecord) ([]TokenRecord, error) {
		idx := findRecordIndex(recs, handle)
		if idx == -1 {
			return nil, fmt.Errorf("%w: principal %q not found", ErrNotFound, handle)
		}
		if role != nil {
			recs[idx].Role = strings.ToLower(strings.TrimSpace(*role))
		}
		if rooms != nil {
			recs[idx].Rooms = slices.Clone(rooms)
		}
		if perms != nil {
			recs[idx].Perms = slices.Clone(perms)
		}
		return recs, nil
	})
	if err != nil {
		return Principal{}, err
	}
	return findCompiledPrincipal(entries, handle)
}

// RotateToken generates a fresh Bearer token for an existing principal, immediately invalidating the old one.
func (a *Authenticator) RotateToken(name string) (Principal, string, error) {
	handle := strings.ToLower(strings.TrimSpace(name))
	if handle == "" {
		return Principal{}, "", fmt.Errorf("%w: principal name is required", ErrInvalidInput)
	}
	rawTok, err := GenerateToken()
	if err != nil {
		return Principal{}, "", err
	}
	entries, err := a.mutate(false, func(recs []TokenRecord) ([]TokenRecord, error) {
		idx := findRecordIndex(recs, handle)
		if idx == -1 {
			return nil, fmt.Errorf("%w: principal %q not found", ErrNotFound, handle)
		}
		recs[idx].TokenSHA256 = HashToken(rawTok)
		return recs, nil
	})
	if err != nil {
		return Principal{}, "", err
	}
	p, err := findCompiledPrincipal(entries, handle)
	return p, rawTok, err
}

// RevokeToken removes a principal immediately; refuses to revoke actorSelf or the last remaining admin.
func (a *Authenticator) RevokeToken(name, actorSelf string) error {
	handle := strings.ToLower(strings.TrimSpace(name))
	if handle == "" {
		return fmt.Errorf("%w: principal name is required", ErrInvalidInput)
	}
	if actorSelf != "" && strings.EqualFold(handle, strings.TrimSpace(actorSelf)) {
		return fmt.Errorf("%w: cannot revoke your own active session token", ErrInvalidInput)
	}
	_, err := a.mutate(true, func(recs []TokenRecord) ([]TokenRecord, error) {
		idx := findRecordIndex(recs, handle)
		if idx == -1 {
			return nil, fmt.Errorf("%w: principal %q not found", ErrNotFound, handle)
		}
		return append(recs[:idx], recs[idx+1:]...), nil
	})
	return err
}

// GrantRoomAccess atomically applies a room grant (read | write | revoke) across the selected
// principals without invalidating any existing Bearer tokens.
func (a *Authenticator) GrantRoomAccess(room, mode string, principals []string) ([]Principal, int, error) {
	targetRoom := strings.ToLower(strings.TrimSpace(room))
	if !ValidRoomPattern(targetRoom) {
		return nil, 0, fmt.Errorf("%w: invalid room pattern %q", ErrInvalidInput, room)
	}
	m := strings.ToLower(strings.TrimSpace(mode))
	if m != "read" && m != "write" && m != "revoke" {
		return nil, 0, fmt.Errorf("%w: invalid mode %q (expected read | write | revoke)", ErrInvalidInput, mode)
	}
	wantSet := make(map[string]struct{}, len(principals))
	for _, pName := range principals {
		if h := strings.ToLower(strings.TrimSpace(pName)); h != "" {
			wantSet[h] = struct{}{}
		}
	}
	if len(wantSet) == 0 {
		return nil, 0, fmt.Errorf("%w: select at least one principal", ErrInvalidInput)
	}

	readEntry := targetRoom + ":" + PermRead
	updated := 0
	entries, err := a.mutate(true, func(recs []TokenRecord) ([]TokenRecord, error) {
		for i := range recs {
			handle := strings.ToLower(strings.TrimSpace(recs[i].Name))
			if _, ok := wantSet[handle]; !ok {
				continue
			}
			hasFullWildcard := false
			for _, r := range recs[i].Rooms {
				if pat, ro, ok := ParseRoomGrant(r); ok && pat == "*" && !ro {
					hasFullWildcard = true
					break
				}
			}
			if hasFullWildcard && (m == "read" || m == "write") {
				continue
			}

			next := make([]string, 0, len(recs[i].Rooms)+1)
			for _, r := range recs[i].Rooms {
				pat, _, ok := ParseRoomGrant(r)
				if ok && pat == targetRoom {
					continue
				}
				next = append(next, r)
			}
			switch m {
			case "read":
				next = append(next, readEntry)
			case "write":
				next = append(next, targetRoom)
			case "revoke":
				if len(next) == 0 {
					return nil, fmt.Errorf("%w: cannot revoke %q from %q: principal would have no remaining rooms", ErrInvalidInput, targetRoom, recs[i].Name)
				}
			}
			if !slices.Equal(recs[i].Rooms, next) {
				recs[i].Rooms = next
				updated++
			}
		}
		return recs, nil
	})
	if err != nil {
		return nil, 0, err
	}
	return clonePrincipals(entries), updated, nil
}
