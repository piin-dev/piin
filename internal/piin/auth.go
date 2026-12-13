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

// CanAccessRoom checks whether the principal's room glob list permits the room.
func (p *Principal) CanAccessRoom(room string) bool {
	for _, pat := range p.Rooms {
		if matchGlob(pat, room) {
			return true
		}
	}
	return false
}

// HasWildcardRooms reports whether the principal has broad "*" room access.
func (p *Principal) HasWildcardRooms() bool {
	return slices.Contains(p.Rooms, "*")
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
	filePath string
	lastInfo os.FileInfo
	modTime  time.Time
	fileSize int64
	entries  []compiledEntry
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
		for _, pat := range rooms {
			pat = strings.TrimSpace(pat)
			if pat == "" {
				return nil, fmt.Errorf("tokens[%d] (%s): empty room pattern", i, name)
			}
			cleanRooms = append(cleanRooms, pat)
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
