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

const (
	loginManual = "manual"
	loginCode   = "device_code"
	loginWeb    = "token_web"
	loginCLI    = "token_cli"
)

func tokenLogin(method string) bool { return method == loginWeb || method == loginCLI }

// MaxDevicesPerPrincipal bounds all device credentials for a member.
const MaxDevicesPerPrincipal = 16

var (
	ErrDeviceLimit               = errors.New("device limit reached")
	ErrDeviceNotFound            = errors.New("device not found")
	ErrLastCredential            = errors.New("cannot remove the last remaining credential")
	ErrCannotRevokeCurrentDevice = errors.New("cannot revoke the device used by your current session")
	ErrAdminConfirmRequired      = errors.New("admin confirmation required")
	ErrRoomNotAccessible         = errors.New("room not accessible by member")
	ErrMemberChanged             = errors.New("member permissions changed during approval")
)

// DeviceCredential is a single device-approved credential belonging to a principal.
// Only its SHA-256 digest is stored on disk in tokens.json.
type DeviceCredential struct {
	Method      string `json:"method,omitempty"`
	ID          string `json:"id"`
	Label       string `json:"label,omitempty"`
	TokenSHA256 string `json:"token_sha256"`
	CreatedAt   string `json:"created_at,omitempty"`
}

// DeviceSummary is the admin-safe metadata view of a DeviceCredential (never exposes hashes).
type DeviceSummary struct {
	Method    string `json:"method"`
	ID        string `json:"id"`
	Label     string `json:"label,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
}

// AdminTokenView enriches Principal with admin-only credential metadata and active room reachability.
type AdminTokenView struct {
	Principal
	HasPrimaryToken bool            `json:"has_primary_token"`
	Devices         []DeviceSummary `json:"devices"`
	AccessibleRooms []string        `json:"accessible_rooms"`
}

// TokenRecord is the on-disk JSON schema for a single principal in tokens.json.
// Only sha256 hashes of bearer tokens are stored on disk.
// A principal may hold a manual primary token (TokenSHA256), one or more device credentials (Devices), or both.
type TokenRecord struct {
	Name        string             `json:"name"`
	Role        string             `json:"role,omitempty"`
	TokenSHA256 string             `json:"token_sha256,omitempty"`
	Devices     []DeviceCredential `json:"devices,omitempty"`
	Rooms       []string           `json:"rooms"`
	Perms       []string           `json:"perms,omitempty"`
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

func generateDeviceID() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "dev_" + hex.EncodeToString(buf), nil
}

// HashToken returns the lowercase SHA-256 hex digest of a raw bearer token.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

type compiledDevice struct {
	summary   DeviceSummary
	hashBytes []byte
}

type compiledPrincipal struct {
	principal   Principal
	primaryHash []byte // nil when device-only (has_primary_token == false)
	devices     []compiledDevice
}

type compiledCred struct {
	principal Principal
	hashBytes []byte
	deviceID  string
	method    string
}

type compiledState struct {
	principals []compiledPrincipal
	creds      []compiledCred
}

// Authenticator authenticates Bearer tokens against either a hot-reloaded
// tokens.json file or an in-memory slice (for tests).
type Authenticator struct {
	mu         sync.RWMutex
	writeMu    sync.Mutex
	filePath   string
	lastInfo   os.FileInfo
	modTime    time.Time
	fileSize   int64
	principals []compiledPrincipal
	creds      []compiledCred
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
	st, err := compileRecords(records)
	if err != nil {
		return nil, err
	}
	return &Authenticator{
		principals: st.principals,
		creds:      st.creds,
	}, nil
}

func compileRecords(records []TokenRecord) (compiledState, error) {
	principals := make([]compiledPrincipal, 0, len(records))
	creds := make([]compiledCred, 0, len(records))
	seenNames := make(map[string]struct{}, len(records))
	seenHashes := make(map[string]struct{}, len(records))

	for i, rec := range records {
		name := strings.TrimSpace(rec.Name)
		if !ValidPrincipalName(name) {
			return compiledState{}, fmt.Errorf("%w: tokens[%d]: invalid principal name %q (expected [a-z0-9][a-z0-9._-]{0,63})", ErrInvalidInput, i, rec.Name)
		}
		if _, dup := seenNames[name]; dup {
			return compiledState{}, fmt.Errorf("%w: tokens[%d]: duplicate principal name %q", ErrConflict, i, name)
		}
		seenNames[name] = struct{}{}

		role := strings.ToLower(strings.TrimSpace(rec.Role))
		if role == "" {
			role = RoleAgent
		}
		if role != RoleHuman && role != RoleAgent {
			return compiledState{}, fmt.Errorf("%w: tokens[%d] (%s): invalid role %q", ErrInvalidInput, i, name, role)
		}

		perms := rec.Perms
		if len(perms) == 0 {
			perms = []string{PermRead, PermPost, PermBoard}
		} else {
			cleanPerms := make([]string, 0, len(perms))
			for _, perm := range perms {
				perm = strings.ToLower(strings.TrimSpace(perm))
				if !ValidPerm(perm) {
					return compiledState{}, fmt.Errorf("%w: tokens[%d] (%s): unknown perm %q (expected read|post|board|admin)", ErrInvalidInput, i, name, perm)
				}
				if !slices.Contains(cleanPerms, perm) {
					cleanPerms = append(cleanPerms, perm)
				}
			}
			perms = cleanPerms
		}

		rooms := rec.Rooms
		if len(rooms) == 0 {
			return compiledState{}, fmt.Errorf("%w: tokens[%d] (%s): rooms list cannot be empty", ErrInvalidInput, i, name)
		}
		cleanRooms := make([]string, 0, len(rooms))
		for _, entry := range rooms {
			pat, readOnly, ok := ParseRoomGrant(entry)
			if !ok {
				return compiledState{}, fmt.Errorf("%w: tokens[%d] (%s): invalid room grant %q (use room/glob or <room>:read)", ErrInvalidInput, i, name, entry)
			}
			norm := pat
			if readOnly {
				norm = pat + ":" + PermRead
			}
			if !slices.Contains(cleanRooms, norm) {
				cleanRooms = append(cleanRooms, norm)
			}
		}

		p := Principal{
			Name:  name,
			Role:  role,
			Rooms: cleanRooms,
			Perms: slices.Clone(perms),
		}

		var primaryHash []byte
		primaryHex := strings.ToLower(strings.TrimSpace(rec.TokenSHA256))
		if primaryHex != "" {
			hashBytes, err := hex.DecodeString(primaryHex)
			if err != nil || len(hashBytes) != sha256.Size {
				return compiledState{}, fmt.Errorf("%w: tokens[%d] (%s): invalid token_sha256", ErrInvalidInput, i, name)
			}
			if _, dup := seenHashes[primaryHex]; dup {
				return compiledState{}, fmt.Errorf("%w: tokens[%d] (%s): duplicate token_sha256", ErrConflict, i, name)
			}
			seenHashes[primaryHex] = struct{}{}
			primaryHash = hashBytes
			creds = append(creds, compiledCred{
				principal: p,
				hashBytes: hashBytes,
				method:    loginManual,
			})
		}

		var devices []compiledDevice
		if len(rec.Devices) > 0 {
			devices = make([]compiledDevice, 0, len(rec.Devices))
			seenDevIDs := make(map[string]struct{}, len(rec.Devices))
			for j, dev := range rec.Devices {
				devID := strings.TrimSpace(dev.ID)
				if devID == "" {
					return compiledState{}, fmt.Errorf("%w: tokens[%d] (%s): devices[%d] missing id", ErrInvalidInput, i, name, j)
				}
				if _, dup := seenDevIDs[devID]; dup {
					return compiledState{}, fmt.Errorf("%w: tokens[%d] (%s): duplicate device id %q", ErrConflict, i, name, devID)
				}
				seenDevIDs[devID] = struct{}{}

				devHex := strings.ToLower(strings.TrimSpace(dev.TokenSHA256))
				devHash, err := hex.DecodeString(devHex)
				if err != nil || len(devHash) != sha256.Size {
					return compiledState{}, fmt.Errorf("%w: tokens[%d] (%s): devices[%d] (%s) invalid token_sha256", ErrInvalidInput, i, name, j, devID)
				}
				if _, dup := seenHashes[devHex]; dup {
					return compiledState{}, fmt.Errorf("%w: tokens[%d] (%s): duplicate device token_sha256", ErrConflict, i, name)
				}
				seenHashes[devHex] = struct{}{}

				method := dev.Method
				if method == "" {
					method = loginCode
				}
				if method != loginCode && (!tokenLogin(method) || len(primaryHash) == 0) {
					return compiledState{}, fmt.Errorf("%w: invalid login method on device %q", ErrInvalidInput, devID)
				}
				devices = append(devices, compiledDevice{
					summary: DeviceSummary{
						Method:    method,
						ID:        devID,
						Label:     sanitizeDeviceName(dev.Label),
						CreatedAt: strings.TrimSpace(dev.CreatedAt),
					},
					hashBytes: devHash,
				})
				creds = append(creds, compiledCred{
					principal: p,
					hashBytes: devHash,
					deviceID:  devID,
					method:    method,
				})
			}
		}

		if len(primaryHash) == 0 && len(devices) == 0 {
			return compiledState{}, fmt.Errorf("%w: tokens[%d] (%s): must have a primary token or at least one device credential", ErrInvalidInput, i, name)
		}

		principals = append(principals, compiledPrincipal{
			principal:   p,
			primaryHash: primaryHash,
			devices:     devices,
		})
	}
	return compiledState{principals: principals, creds: creds}, nil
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
			a.principals = nil
			a.creds = nil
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
	st, err := compileRecords(tf.Tokens)
	if err != nil {
		return fmt.Errorf("validate %s: %w", a.filePath, err)
	}

	a.mu.Lock()
	a.principals = st.principals
	a.creds = st.creds
	a.lastInfo = info
	a.modTime = info.ModTime()
	a.fileSize = info.Size()
	a.mu.Unlock()
	return nil
}

// Authenticate validates a raw bearer token in constant time over all primary and device credentials.
func (a *Authenticator) Authenticate(rawToken string) (*Principal, bool) {
	if rawToken == "" {
		return nil, false
	}
	_ = a.reloadIfNeeded(false)

	digest := sha256.Sum256([]byte(rawToken))

	a.mu.RLock()
	defer a.mu.RUnlock()

	var matched *Principal
	for i := range a.creds {
		if subtle.ConstantTimeCompare(digest[:], a.creds[i].hashBytes) == 1 {
			p := a.creds[i].principal
			p.Rooms = slices.Clone(p.Rooms)
			p.Perms = slices.Clone(p.Perms)
			p.CredentialID = a.creds[i].deviceID
			p.CredentialMethod = a.creds[i].method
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
	return clonePrincipals(a.principals)
}

// ListAdminTokens returns admin-safe token views (including has_primary_token and devices metadata)
// enriched with sorted active room names reachable by each principal.
func (a *Authenticator) ListAdminTokens(activeRooms []string) []AdminTokenView {
	_ = a.reloadIfNeeded(false)
	a.mu.RLock()
	defer a.mu.RUnlock()
	return buildAdminTokenViews(a.principals, activeRooms)
}

// ListRoomMembers returns only principals permitted to access room (zero ACL leak across projects).
func (a *Authenticator) ListRoomMembers(room string) []RoomMember {
	_ = a.reloadIfNeeded(false)
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]RoomMember, 0, len(a.principals))
	for _, e := range a.principals {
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
	out := make([]RoomMember, 0, len(a.principals))
	for _, e := range a.principals {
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
	for _, e := range a.principals {
		if strings.EqualFold(e.principal.Name, name) {
			return e.principal.HasRoomPerm(room, perm)
		}
	}
	return false
}

func clonePrincipals(entries []compiledPrincipal) []Principal {
	out := make([]Principal, 0, len(entries))
	for _, e := range entries {
		p := e.principal
		p.Rooms = slices.Clone(p.Rooms)
		p.Perms = slices.Clone(p.Perms)
		out = append(out, p)
	}
	return out
}

// AccessibleActiveRooms returns sorted active (non-archived) rooms that p can actually read.
// Single source of truth shared by GET /api/admin/tokens and mode="existing" device approval.
func AccessibleActiveRooms(p Principal, activeRooms []string) []string {
	out := make([]string, 0)
	for _, rn := range activeRooms {
		if p.HasRoomPerm(rn, PermRead) {
			out = append(out, rn)
		}
	}
	return out
}

func buildAdminTokenView(e compiledPrincipal, activeRooms []string) AdminTokenView {
	p := e.principal
	p.Rooms = slices.Clone(p.Rooms)
	p.Perms = slices.Clone(p.Perms)
	devs := make([]DeviceSummary, 0, len(e.devices))
	for _, d := range e.devices {
		devs = append(devs, d.summary)
	}
	return AdminTokenView{
		Principal:       p,
		HasPrimaryToken: len(e.primaryHash) > 0,
		Devices:         devs,
		AccessibleRooms: AccessibleActiveRooms(p, activeRooms),
	}
}

func buildAdminTokenViews(entries []compiledPrincipal, activeRooms []string) []AdminTokenView {
	out := make([]AdminTokenView, 0, len(entries))
	for _, e := range entries {
		out = append(out, buildAdminTokenView(e, activeRooms))
	}
	return out
}

func findCompiledPrincipal(entries []compiledPrincipal, handle string) (Principal, error) {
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

func findCompiledAdminView(entries []compiledPrincipal, handle string, activeRooms []string) (AdminTokenView, error) {
	for _, e := range entries {
		if e.principal.Name == handle {
			return buildAdminTokenView(e, activeRooms), nil
		}
	}
	return AdminTokenView{}, fmt.Errorf("internal error locating principal %q", handle)
}

func findRecordIndex(recs []TokenRecord, handle string) int {
	for i := range recs {
		if strings.ToLower(strings.TrimSpace(recs[i].Name)) == handle {
			return i
		}
	}
	return -1
}

// countAdmins counts distinct admin principals (never double-counting multi-device credentials).
func countAdmins(entries []compiledPrincipal) int {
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
	recs := make([]TokenRecord, 0, len(a.principals))
	for _, e := range a.principals {
		var primaryHex string
		if len(e.primaryHash) > 0 {
			primaryHex = hex.EncodeToString(e.primaryHash)
		}
		var devs []DeviceCredential
		if len(e.devices) > 0 {
			devs = make([]DeviceCredential, 0, len(e.devices))
			for _, d := range e.devices {
				devs = append(devs, DeviceCredential{
					ID:          d.summary.ID,
					Method:      d.summary.Method,
					Label:       d.summary.Label,
					TokenSHA256: hex.EncodeToString(d.hashBytes),
					CreatedAt:   d.summary.CreatedAt,
				})
			}
		}
		recs = append(recs, TokenRecord{
			Name:        e.principal.Name,
			Role:        e.principal.Role,
			TokenSHA256: primaryHex,
			Devices:     devs,
			Rooms:       slices.Clone(e.principal.Rooms),
			Perms:       slices.Clone(e.principal.Perms),
		})
	}
	return recs, nil
}

// mutate is the single writer for tokens.json: locks writeMu, loads records, applies fn,
// validates schema + last-admin invariant, writes atomically, and updates memory.
func (a *Authenticator) mutate(requireAdmin bool, fn func([]TokenRecord) ([]TokenRecord, error)) (compiledState, error) {
	a.writeMu.Lock()
	defer a.writeMu.Unlock()

	recs, err := a.loadRecordsForWriteLocked()
	if err != nil {
		return compiledState{}, err
	}
	beforeState, _ := compileRecords(recs)
	hadAdmin := countAdmins(beforeState.principals) > 0
	next, err := fn(recs)
	if err != nil {
		return compiledState{}, err
	}
	if len(next) == 0 {
		return compiledState{}, fmt.Errorf("%w: refusing to leave zero tokens", ErrInvalidInput)
	}
	st, err := compileRecords(next)
	if err != nil {
		return compiledState{}, err
	}
	if requireAdmin && hadAdmin && countAdmins(st.principals) == 0 {
		return compiledState{}, fmt.Errorf("%w: at least one admin principal must remain", ErrInvalidInput)
	}
	if a.filePath != "" {
		if err := WriteTokensAtomic(a.filePath, TokensFile{Tokens: next}); err != nil {
			return compiledState{}, err
		}
		info, _ := os.Stat(a.filePath)
		a.mu.Lock()
		a.principals = st.principals
		a.creds = st.creds
		if info != nil {
			a.lastInfo = info
			a.modTime = info.ModTime()
			a.fileSize = info.Size()
		}
		a.mu.Unlock()
		return st, nil
	}
	a.mu.Lock()
	a.principals = st.principals
	a.creds = st.creds
	a.mu.Unlock()
	return st, nil
}

// CreateToken issues a new manual primary Bearer token (or replaces when replace=true) and writes tokens.json atomically.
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

	st, err := a.mutate(true, func(recs []TokenRecord) ([]TokenRecord, error) {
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
	p, err := findCompiledPrincipal(st.principals, handle)
	return p, rawTok, err
}

// CreateDeviceOnlyMember creates a new principal whose first credential is a registered device (no manual primary token).
func (a *Authenticator) CreateDeviceOnlyMember(name, role string, rooms, perms []string, deviceLabel string) (Principal, DeviceSummary, string, error) {
	handle := strings.ToLower(strings.TrimSpace(name))
	if !ValidPrincipalName(handle) {
		return Principal{}, DeviceSummary{}, "", fmt.Errorf("%w: invalid principal name %q (use lowercase letters, digits, -, _, .)", ErrInvalidInput, name)
	}
	r := strings.ToLower(strings.TrimSpace(role))
	if r == "" {
		r = RoleAgent
	}
	if len(rooms) == 0 {
		return Principal{}, DeviceSummary{}, "", fmt.Errorf("%w: rooms cannot be empty", ErrInvalidInput)
	}
	if len(perms) == 0 {
		perms = []string{PermRead, PermPost, PermBoard}
	}
	rawTok, err := GenerateToken()
	if err != nil {
		return Principal{}, DeviceSummary{}, "", err
	}
	devID, err := generateDeviceID()
	if err != nil {
		return Principal{}, DeviceSummary{}, "", err
	}
	dev := DeviceCredential{
		ID:          devID,
		Label:       sanitizeDeviceName(deviceLabel),
		TokenSHA256: HashToken(rawTok),
		CreatedAt:   nowUTC(),
	}
	rec := TokenRecord{
		Name:    handle,
		Role:    r,
		Devices: []DeviceCredential{dev},
		Rooms:   slices.Clone(rooms),
		Perms:   slices.Clone(perms),
	}

	st, err := a.mutate(true, func(recs []TokenRecord) ([]TokenRecord, error) {
		if idx := findRecordIndex(recs, handle); idx >= 0 {
			return nil, fmt.Errorf("%w: principal %q already exists", ErrConflict, handle)
		}
		return append(recs, rec), nil
	})
	if err != nil {
		return Principal{}, DeviceSummary{}, "", err
	}
	p, err := findCompiledPrincipal(st.principals, handle)
	return p, DeviceSummary{ID: dev.ID, Label: dev.Label, CreatedAt: dev.CreatedAt, Method: loginCode}, rawTok, err
}

// AddDeviceToken appends a fresh device-approved credential to an existing principal without modifying its
// primary manual token, existing devices, role, rooms, or permissions.
// If verify is non-nil, it is re-evaluated atomically inside the single-writer transaction against the
// freshly loaded principal so concurrent ACL/admin changes cannot bypass approval guards (TOCTOU-safe).
func (a *Authenticator) AddDeviceToken(name, deviceLabel string, verify func(Principal) error) (Principal, DeviceSummary, string, error) {
	return a.issueDevice(name, deviceLabel, loginCode, "", verify)
}

func (a *Authenticator) issueDevice(name, deviceLabel, method, expectedPrimary string, verify func(Principal) error) (Principal, DeviceSummary, string, error) {
	handle := strings.ToLower(strings.TrimSpace(name))
	if handle == "" {
		return Principal{}, DeviceSummary{}, "", fmt.Errorf("%w: principal name is required", ErrInvalidInput)
	}
	rawTok, err := GenerateToken()
	if err != nil {
		return Principal{}, DeviceSummary{}, "", err
	}
	devID, err := generateDeviceID()
	if err != nil {
		return Principal{}, DeviceSummary{}, "", err
	}
	dev := DeviceCredential{
		ID:          devID,
		Label:       sanitizeDeviceName(deviceLabel),
		TokenSHA256: HashToken(rawTok),
		CreatedAt:   nowUTC(),
	}

	st, err := a.mutate(false, func(recs []TokenRecord) ([]TokenRecord, error) {
		idx := findRecordIndex(recs, handle)
		if idx == -1 {
			return nil, fmt.Errorf("%w: principal %q not found", ErrNotFound, handle)
		}
		dev.Method = method
		// Serialize the primary-token check with rotation and device creation.
		if tokenLogin(method) {
			stored := strings.ToLower(strings.TrimSpace(recs[idx].TokenSHA256))
			if stored == "" || subtle.ConstantTimeCompare([]byte(stored), []byte(expectedPrimary)) != 1 {
				return nil, ErrMemberChanged
			}
		}
		if verify != nil {
			singleState, cErr := compileRecords([]TokenRecord{recs[idx]})
			if cErr != nil {
				return nil, cErr
			}
			if err := verify(singleState.principals[0].principal); err != nil {
				return nil, err
			}
		}
		if len(recs[idx].Devices) >= MaxDevicesPerPrincipal {
			return nil, fmt.Errorf("%w: principal %q already has the maximum of %d devices", ErrDeviceLimit, handle, MaxDevicesPerPrincipal)
		}
		for {
			dup := false
			for _, existingDev := range recs[idx].Devices {
				if existingDev.ID == dev.ID {
					dup = true
					break
				}
			}
			if !dup {
				break
			}
			nextID, idErr := generateDeviceID()
			if idErr != nil {
				return nil, idErr
			}
			dev.ID = nextID
		}
		recs[idx].Devices = append(recs[idx].Devices, dev)
		return recs, nil
	})
	if err != nil {
		return Principal{}, DeviceSummary{}, "", err
	}
	p, err := findCompiledPrincipal(st.principals, handle)
	return p, DeviceSummary{ID: dev.ID, Label: dev.Label, CreatedAt: dev.CreatedAt, Method: method}, rawTok, err
}

// RevokeDeviceToken removes a single approved device credential from an existing principal.
// Refuses to remove the caller's active device or the member's last remaining credential (when no manual token exists).
func (a *Authenticator) RevokeDeviceToken(name, deviceID, actorName, actorCredentialID string, activeRooms []string) (AdminTokenView, error) {
	handle := strings.ToLower(strings.TrimSpace(name))
	devID := strings.TrimSpace(deviceID)
	if handle == "" || devID == "" {
		return AdminTokenView{}, fmt.Errorf("%w: principal name and device id are required", ErrInvalidInput)
	}
	if actorName != "" && actorCredentialID != "" && strings.EqualFold(handle, strings.TrimSpace(actorName)) && actorCredentialID == devID {
		return AdminTokenView{}, ErrCannotRevokeCurrentDevice
	}

	st, err := a.mutate(false, func(recs []TokenRecord) ([]TokenRecord, error) {
		idx := findRecordIndex(recs, handle)
		if idx == -1 {
			return nil, fmt.Errorf("%w: principal %q not found", ErrNotFound, handle)
		}
		devIdx := -1
		for j := range recs[idx].Devices {
			if recs[idx].Devices[j].ID == devID {
				devIdx = j
				break
			}
		}
		if devIdx == -1 {
			return nil, fmt.Errorf("%w: device %q not found on %q", ErrDeviceNotFound, devID, handle)
		}
		if strings.TrimSpace(recs[idx].TokenSHA256) == "" && len(recs[idx].Devices) <= 1 {
			return nil, fmt.Errorf("%w for %q: generate a manual token first or revoke the member", ErrLastCredential, handle)
		}
		nextDevs := append(recs[idx].Devices[:devIdx], recs[idx].Devices[devIdx+1:]...)
		if len(nextDevs) == 0 {
			nextDevs = nil
		}
		recs[idx].Devices = nextDevs
		return recs, nil
	})
	if err != nil {
		return AdminTokenView{}, err
	}
	return findCompiledAdminView(st.principals, handle, activeRooms)
}

// UpdateToken updates a principal's role, rooms, and/or perms without invalidating its primary or device tokens.
func (a *Authenticator) UpdateToken(name string, role *string, rooms, perms []string) (Principal, error) {
	handle := strings.ToLower(strings.TrimSpace(name))
	if handle == "" {
		return Principal{}, fmt.Errorf("%w: principal name is required", ErrInvalidInput)
	}
	st, err := a.mutate(true, func(recs []TokenRecord) ([]TokenRecord, error) {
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
	return findCompiledPrincipal(st.principals, handle)
}

// RotateToken generates or rotates a principal's primary manual Bearer token (shown once),
// immediately invalidating any previous primary manual token while preserving all approved devices.
func (a *Authenticator) RotateToken(name string) (Principal, string, error) {
	p, raw, _, err := a.rotateToken(name, "")
	return p, raw, err
}

// Keep only the initiating web session and independently approved devices.
func (a *Authenticator) rotateToken(name, keepID string) (Principal, string, []string, error) {
	handle := strings.ToLower(strings.TrimSpace(name))
	if handle == "" {
		return Principal{}, "", nil, fmt.Errorf("%w: principal name is required", ErrInvalidInput)
	}
	raw, err := GenerateToken()
	if err != nil {
		return Principal{}, "", nil, err
	}
	var revoked []string
	st, err := a.mutate(false, func(recs []TokenRecord) ([]TokenRecord, error) {
		idx := findRecordIndex(recs, handle)
		if idx < 0 {
			return nil, fmt.Errorf("%w: principal %q not found", ErrNotFound, handle)
		}
		recs[idx].TokenSHA256 = HashToken(raw)
		recs[idx].Devices = slices.DeleteFunc(recs[idx].Devices, func(d DeviceCredential) bool {
			if !tokenLogin(d.Method) || (d.Method == loginWeb && d.ID == keepID) {
				return false
			}
			revoked = append(revoked, d.ID)
			return true
		})
		return recs, nil
	})
	if err != nil {
		return Principal{}, "", nil, err
	}
	p, err := findCompiledPrincipal(st.principals, handle)
	return p, raw, revoked, err
}

// RevokeToken removes a principal and ALL of its credentials (primary manual token + all approved devices);
// refuses to revoke actorSelf or the last remaining admin.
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
// principals without invalidating any existing primary or device tokens.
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
	st, err := a.mutate(true, func(recs []TokenRecord) ([]TokenRecord, error) {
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
	return clonePrincipals(st.principals), updated, nil
}
