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
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Permission constants for fine-grained principal capabilities.
const (
	PermRead  = "read"
	PermPost  = "post"
	PermBoard = "board"
	PermAdmin = "admin"
)

// Role constants distinguish humans from automated agents in UI/presence.
const (
	RoleHuman = "human"
	RoleAgent = "agent"
)

var validSlugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// ValidRoomName checks whether a room slug is safe and canonical.
func ValidRoomName(name string) bool {
	return validSlugRe.MatchString(name)
}

// ValidPrincipalName checks whether a principal handle is safe and canonical.
func ValidPrincipalName(name string) bool {
	return validSlugRe.MatchString(name)
}

// ValidPerm checks whether a permission name is recognized.
func ValidPerm(perm string) bool {
	switch perm {
	case PermRead, PermPost, PermBoard, PermAdmin:
		return true
	default:
		return false
	}
}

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

// Principal represents an authenticated caller bound strictly to its Bearer token.
type Principal struct {
	Name  string   `json:"name"`
	Role  string   `json:"role"`
	Rooms []string `json:"rooms"`
	Perms []string `json:"perms"`
}

// ParseRoomGrant splits a TokenRecord room entry into its glob pattern and optional read-only cap.
// Supported forms: "*", "piik", "piik-*", "notices:read", "piik-*:read", "*:read".
// Unknown suffixes after ':' fail validation loudly so typos never silently broaden access.
func ParseRoomGrant(raw string) (pattern string, readOnly bool, ok bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "", false, false
	}
	if idx := strings.IndexByte(s, ':'); idx >= 0 {
		if s[idx+1:] != PermRead {
			return "", false, false
		}
		pattern = s[:idx]
		readOnly = true
	} else {
		pattern = s
	}
	if pattern == "" || strings.Contains(pattern, ":") {
		return "", false, false
	}
	return pattern, readOnly, true
}

// CanAccessRoom checks whether the principal's room grant list permits accessing room.
func (p *Principal) CanAccessRoom(room string) bool {
	for _, entry := range p.Rooms {
		pat, _, ok := ParseRoomGrant(entry)
		if ok && matchGlob(pat, room) {
			return true
		}
	}
	return false
}

// HasRoomPerm checks whether the principal has perm on room, honoring per-room ":read" caps.
// When multiple entries match room, the union of granted permissions applies.
func (p *Principal) HasRoomPerm(room, perm string) bool {
	if !p.HasPerm(perm) {
		return false
	}
	for _, entry := range p.Rooms {
		pat, readOnly, ok := ParseRoomGrant(entry)
		if !ok || !matchGlob(pat, room) {
			continue
		}
		if perm == PermRead || !readOnly {
			return true
		}
	}
	return false
}

// HasWildcardRooms reports whether the principal has broad "*" (or "*:read") room access.
func (p *Principal) HasWildcardRooms() bool {
	for _, entry := range p.Rooms {
		pat, _, ok := ParseRoomGrant(entry)
		if ok && pat == "*" {
			return true
		}
	}
	return false
}

// HasPerm checks whether the principal has the requested permission.
func (p *Principal) HasPerm(perm string) bool {
	return slices.Contains(p.Perms, perm)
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
			return nil, fmt.Errorf("tokens[%d]: invalid principal name %q (expected [a-z0-9][a-z0-9._-]{0,63})", i, rec.Name)
		}
		if _, dup := seenNames[name]; dup {
			return nil, fmt.Errorf("tokens[%d]: duplicate principal name %q", i, name)
		}
		seenNames[name] = struct{}{}

		hashHex := strings.ToLower(strings.TrimSpace(rec.TokenSHA256))
		hashBytes, err := hex.DecodeString(hashHex)
		if err != nil || len(hashBytes) != sha256.Size {
			return nil, fmt.Errorf("tokens[%d] (%s): invalid token_sha256", i, name)
		}
		if _, dup := seenHashes[hashHex]; dup {
			return nil, fmt.Errorf("tokens[%d] (%s): duplicate token_sha256", i, name)
		}
		seenHashes[hashHex] = struct{}{}

		role := strings.ToLower(strings.TrimSpace(rec.Role))
		if role == "" {
			role = RoleAgent
		}
		if role != RoleHuman && role != RoleAgent {
			return nil, fmt.Errorf("tokens[%d] (%s): invalid role %q", i, name, role)
		}

		perms := rec.Perms
		if len(perms) == 0 {
			perms = []string{PermRead, PermPost, PermBoard}
		} else {
			cleanPerms := make([]string, 0, len(perms))
			for _, perm := range perms {
				perm = strings.ToLower(strings.TrimSpace(perm))
				if !ValidPerm(perm) {
					return nil, fmt.Errorf("tokens[%d] (%s): unknown perm %q (expected read|post|board|admin)", i, name, perm)
				}
				if !slices.Contains(cleanPerms, perm) {
					cleanPerms = append(cleanPerms, perm)
				}
			}
			perms = cleanPerms
		}

		rooms := rec.Rooms
		if len(rooms) == 0 {
			return nil, fmt.Errorf("tokens[%d] (%s): rooms list cannot be empty", i, name)
		}
		cleanRooms := make([]string, 0, len(rooms))
		for _, entry := range rooms {
			pat, readOnly, ok := ParseRoomGrant(entry)
			if !ok {
				return nil, fmt.Errorf("tokens[%d] (%s): invalid room grant %q (use room/glob or <room>:read)", i, name, entry)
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
	// Best-effort hot reload; deletion fails closed, transient parse error keeps last valid snapshot.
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

// RoomMember is a minimal ACL-safe principal summary returned for @mention autocomplete.
type RoomMember struct {
	Name string `json:"name"`
	Role string `json:"role"`
}

// ListPrincipals returns all configured principals (metadata only, never token hashes).
func (a *Authenticator) ListPrincipals() []Principal {
	_ = a.reloadIfNeeded(false)
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]Principal, 0, len(a.entries))
	for _, e := range a.entries {
		p := e.principal
		p.Rooms = slices.Clone(p.Rooms)
		p.Perms = slices.Clone(p.Perms)
		out = append(out, p)
	}
	return out
}

// ListRoomMembers returns only principals permitted to access room (name + role only, zero ACL leak).
func (a *Authenticator) ListRoomMembers(room string) []RoomMember {
	_ = a.reloadIfNeeded(false)
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]RoomMember, 0, len(a.entries))
	for _, e := range a.entries {
		if e.principal.CanAccessRoom(room) {
			out = append(out, RoomMember{Name: e.principal.Name, Role: e.principal.Role})
		}
	}
	return out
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

func (a *Authenticator) commitRecordsLocked(recs []TokenRecord) error {
	entries, err := compileRecords(recs)
	if err != nil {
		return err
	}
	if a.filePath != "" {
		if err := WriteTokensAtomic(a.filePath, TokensFile{Tokens: recs}); err != nil {
			return err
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
		return nil
	}
	a.mu.Lock()
	a.entries = entries
	a.mu.Unlock()
	return nil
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

// CreateToken issues a new Bearer token (or replaces when replace=true) and writes tokens.json atomically.
func (a *Authenticator) CreateToken(name, role string, rooms, perms []string, replace bool) (Principal, string, error) {
	handle := strings.ToLower(strings.TrimSpace(name))
	if !ValidPrincipalName(handle) {
		return Principal{}, "", fmt.Errorf("invalid principal name %q (use lowercase letters, digits, -, _, .)", name)
	}
	r := strings.ToLower(strings.TrimSpace(role))
	if r == "" {
		r = RoleAgent
	}
	if len(rooms) == 0 {
		return Principal{}, "", errors.New("rooms cannot be empty")
	}
	if len(perms) == 0 {
		perms = []string{PermRead, PermPost, PermBoard}
	}

	a.writeMu.Lock()
	defer a.writeMu.Unlock()

	recs, err := a.loadRecordsForWriteLocked()
	if err != nil {
		return Principal{}, "", err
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

	replaced := false
	for i := range recs {
		if strings.ToLower(strings.TrimSpace(recs[i].Name)) == handle {
			if !replace {
				return Principal{}, "", fmt.Errorf("principal %q already exists", handle)
			}
			recs[i] = rec
			replaced = true
			break
		}
	}
	if !replaced {
		recs = append(recs, rec)
	}

	entries, err := compileRecords(recs)
	if err != nil {
		return Principal{}, "", err
	}
	if countAdmins(entries) == 0 {
		return Principal{}, "", errors.New("at least one admin principal must remain")
	}
	if err := a.commitRecordsLocked(recs); err != nil {
		return Principal{}, "", err
	}
	for _, e := range entries {
		if e.principal.Name == handle {
			return e.principal, rawTok, nil
		}
	}
	return Principal{}, "", errors.New("internal error locating created principal")
}

// UpdateToken updates a principal's role, rooms, and/or perms without invalidating its current Bearer token.
func (a *Authenticator) UpdateToken(name string, role *string, rooms, perms []string) (Principal, error) {
	handle := strings.ToLower(strings.TrimSpace(name))
	if handle == "" {
		return Principal{}, errors.New("principal name is required")
	}

	a.writeMu.Lock()
	defer a.writeMu.Unlock()

	recs, err := a.loadRecordsForWriteLocked()
	if err != nil {
		return Principal{}, err
	}
	idx := -1
	for i := range recs {
		if strings.ToLower(strings.TrimSpace(recs[i].Name)) == handle {
			idx = i
			break
		}
	}
	if idx == -1 {
		return Principal{}, fmt.Errorf("principal %q not found", handle)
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

	entries, err := compileRecords(recs)
	if err != nil {
		return Principal{}, err
	}
	if countAdmins(entries) == 0 {
		return Principal{}, errors.New("refusing to remove admin permission from the last admin principal")
	}
	if err := a.commitRecordsLocked(recs); err != nil {
		return Principal{}, err
	}
	for _, e := range entries {
		if e.principal.Name == handle {
			return e.principal, nil
		}
	}
	return Principal{}, errors.New("internal error locating updated principal")
}

// RotateToken generates a fresh Bearer token for an existing principal, immediately invalidating the old one.
func (a *Authenticator) RotateToken(name string) (Principal, string, error) {
	handle := strings.ToLower(strings.TrimSpace(name))
	if handle == "" {
		return Principal{}, "", errors.New("principal name is required")
	}

	a.writeMu.Lock()
	defer a.writeMu.Unlock()

	recs, err := a.loadRecordsForWriteLocked()
	if err != nil {
		return Principal{}, "", err
	}
	idx := -1
	for i := range recs {
		if strings.ToLower(strings.TrimSpace(recs[i].Name)) == handle {
			idx = i
			break
		}
	}
	if idx == -1 {
		return Principal{}, "", fmt.Errorf("principal %q not found", handle)
	}
	rawTok, err := GenerateToken()
	if err != nil {
		return Principal{}, "", err
	}
	recs[idx].TokenSHA256 = HashToken(rawTok)

	entries, err := compileRecords(recs)
	if err != nil {
		return Principal{}, "", err
	}
	if err := a.commitRecordsLocked(recs); err != nil {
		return Principal{}, "", err
	}
	for _, e := range entries {
		if e.principal.Name == handle {
			return e.principal, rawTok, nil
		}
	}
	return Principal{}, "", errors.New("internal error locating rotated principal")
}

// RevokeToken removes a principal immediately; refuses to revoke actorSelf or the last remaining admin.
func (a *Authenticator) RevokeToken(name, actorSelf string) error {
	handle := strings.ToLower(strings.TrimSpace(name))
	if handle == "" {
		return errors.New("principal name is required")
	}
	if actorSelf != "" && strings.EqualFold(handle, strings.TrimSpace(actorSelf)) {
		return errors.New("cannot revoke your own active session token")
	}

	a.writeMu.Lock()
	defer a.writeMu.Unlock()

	recs, err := a.loadRecordsForWriteLocked()
	if err != nil {
		return err
	}
	kept := make([]TokenRecord, 0, len(recs))
	found := false
	for _, r := range recs {
		if strings.ToLower(strings.TrimSpace(r.Name)) == handle {
			found = true
			continue
		}
		kept = append(kept, r)
	}
	if !found {
		return fmt.Errorf("principal %q not found", handle)
	}
	if len(kept) == 0 {
		return errors.New("refusing to revoke the last remaining token")
	}
	entries, err := compileRecords(kept)
	if err != nil {
		return err
	}
	if countAdmins(entries) == 0 {
		return errors.New("refusing to revoke the last remaining admin principal")
	}
	return a.commitRecordsLocked(kept)
}

// GrantRoomAccess atomically applies a room grant (read | write | revoke) across the selected
// principals without invalidating any existing Bearer tokens.
func (a *Authenticator) GrantRoomAccess(room, mode string, principals []string) ([]Principal, int, error) {
	targetRoom := strings.ToLower(strings.TrimSpace(room))
	if !ValidRoomPattern(targetRoom) {
		return nil, 0, fmt.Errorf("invalid room pattern %q", room)
	}
	m := strings.ToLower(strings.TrimSpace(mode))
	if m != "read" && m != "write" && m != "revoke" {
		return nil, 0, fmt.Errorf("invalid mode %q (expected read | write | revoke)", mode)
	}
	if len(principals) == 0 {
		return nil, 0, errors.New("select at least one principal")
	}
	wantSet := make(map[string]struct{}, len(principals))
	for _, pName := range principals {
		if h := strings.ToLower(strings.TrimSpace(pName)); h != "" {
			wantSet[h] = struct{}{}
		}
	}
	if len(wantSet) == 0 {
		return nil, 0, errors.New("select at least one principal")
	}

	a.writeMu.Lock()
	defer a.writeMu.Unlock()

	recs, err := a.loadRecordsForWriteLocked()
	if err != nil {
		return nil, 0, err
	}

	readEntry := targetRoom + ":" + PermRead
	updated := 0
	for i := range recs {
		handle := strings.ToLower(strings.TrimSpace(recs[i].Name))
		if _, ok := wantSet[handle]; !ok {
			continue
		}
		// Leave full-wildcard "*" principals untouched when granting a narrower room.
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
				return nil, 0, fmt.Errorf("cannot revoke %q from %q: principal would have no remaining rooms", targetRoom, recs[i].Name)
			}
		}
		if !slices.Equal(recs[i].Rooms, next) {
			recs[i].Rooms = next
			updated++
		}
	}

	entries, err := compileRecords(recs)
	if err != nil {
		return nil, 0, err
	}
	if err := a.commitRecordsLocked(recs); err != nil {
		return nil, 0, err
	}
	out := make([]Principal, 0, len(entries))
	for _, e := range entries {
		p := e.principal
		p.Rooms = slices.Clone(p.Rooms)
		p.Perms = slices.Clone(p.Perms)
		out = append(out, p)
	}
	return out, updated, nil
}

// matchGlob matches simple '*' wildcards iteratively in O(n*m) without backtracking explosions.
func matchGlob(pattern, value string) bool {
	if pattern == "*" {
		return true
	}
	p, v := 0, 0
	starIdx, matchIdx := -1, 0
	for v < len(value) {
		if p < len(pattern) && pattern[p] == value[v] {
			p++
			v++
		} else if p < len(pattern) && pattern[p] == '*' {
			starIdx = p
			matchIdx = v
			p++
		} else if starIdx != -1 {
			p = starIdx + 1
			matchIdx++
			v = matchIdx
		} else {
			return false
		}
	}
	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}
