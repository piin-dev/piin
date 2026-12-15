package piin

import (
	"regexp"
	"slices"
	"strings"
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

const (
	DefaultProjectSlug = "boa"
	DefaultProjectName = "BoA"
	MainRoomSlug       = "main"
	DefaultLobbyRoom   = "boa/main"
)

var (
	validProjectRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)
	validSlugRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	slugCleanRe    = regexp.MustCompile(`[^a-z0-9._-]+`)
)

// SlugifyProject derives a canonical lowercase project slug from a display name.
func SlugifyProject(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = slugCleanRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-._")
	if len(s) > 32 {
		s = strings.TrimRight(s[:32], "-._")
	}
	return s
}

// SplitRoom parses a canonical "<project>/<room>" address into its two validated segments.
func SplitRoom(name string) (project, slug string, ok bool) {
	i := strings.IndexByte(name, '/')
	if i <= 0 || i >= len(name)-1 || strings.IndexByte(name[i+1:], '/') >= 0 {
		return "", "", false
	}
	project, slug = name[:i], name[i+1:]
	if !validProjectRe.MatchString(project) || !validSlugRe.MatchString(slug) {
		return "", "", false
	}
	return project, slug, true
}

// IsCanonicalRoomName reports whether name is a two-segment "<project>/<room>" address.
func IsCanonicalRoomName(name string) bool {
	_, _, ok := SplitRoom(name)
	return ok
}

// IsMainRoom reports whether name is a project's default "<project>/main" room.
func IsMainRoom(name string) bool {
	_, slug, ok := SplitRoom(name)
	return ok && slug == MainRoomSlug
}

// RoomParent returns "<project>/main" for a non-main canonical room, or "" for main / legacy flat names.
func RoomParent(name string) string {
	proj, slug, ok := SplitRoom(name)
	if !ok || slug == MainRoomSlug {
		return ""
	}
	return proj + "/" + MainRoomSlug
}

// ValidRoomName checks whether name is a canonical "<project>/<room>" address.
func ValidRoomName(name string) bool {
	return IsCanonicalRoomName(name)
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

// ValidRoomPattern checks whether pat is a canonical room address ("<project>/<room>")
// or project wildcard ("<project>/*").
func ValidRoomPattern(pat string) bool {
	if strings.HasSuffix(pat, "/*") {
		return validProjectRe.MatchString(strings.TrimSuffix(pat, "/*"))
	}
	return IsCanonicalRoomName(pat)
}

// Principal represents an authenticated caller bound strictly to its Bearer token.
type Principal struct {
	Name         string   `json:"name"`
	Role         string   `json:"role"`
	Rooms        []string `json:"rooms"`
	Perms        []string `json:"perms"`
	CredentialID string   `json:"-"` // "" for primary manual token; "dev_..." for an approved device
}

// RoomMember is an ACL-safe principal summary returned for room member rosters, Overview, and @mention autocomplete.
type RoomMember struct {
	Name     string   `json:"name"`
	Role     string   `json:"role"`
	Status   string   `json:"status,omitempty"`    // "listening" | "active" | "offline"
	LastSeen string   `json:"last_seen,omitempty"` // RFC3339 timestamp, empty if never seen
	ReadOnly bool     `json:"read_only,omitempty"` // true when access on the room is capped to :read
	Rooms    []string `json:"rooms,omitempty"`     // ACL-filtered room patterns/names visible to caller (Overview)
}

// ParseRoomGrant splits a TokenRecord room entry into its glob pattern and optional read-only cap.
// Supported forms: "*", "piik/*", "piik/main", "boa/main:read", "boa/*:read", "*:read",
// plus legacy "piik", "piik-*", "notices:read".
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

// MatchRoom matches a room address against a single glob pattern (e.g. "*", "piik/*", "piik/ui", or "boa/main:read").
// Single owner of room glob matching shared across server ACL, pub/sub, and CLI.
func MatchRoom(pattern, room string) bool {
	if pat, _, ok := ParseRoomGrant(pattern); ok {
		pattern = pat
	}
	return matchGlob(pattern, room)
}

// RoomMatchesPatterns reports whether room matches at least one pattern in patterns.
func RoomMatchesPatterns(patterns []string, room string) bool {
	for _, pat := range patterns {
		if MatchRoom(pat, room) {
			return true
		}
	}
	return false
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

// CanSubscribeRoomPattern reports whether p is permitted to subscribe to a canonical room
// or "<project>/*" pattern using structural subsumption.
func (p *Principal) CanSubscribeRoomPattern(pat string) bool {
	if !ValidRoomPattern(pat) {
		return false
	}
	if !strings.HasSuffix(pat, "/*") {
		return p.CanAccessRoom(pat)
	}
	prefix := strings.TrimSuffix(pat, "*") // e.g. "piik/"
	for _, entry := range p.Rooms {
		grantPat, _, ok := ParseRoomGrant(entry)
		if !ok {
			continue
		}
		if grantPat == "*" {
			return true
		}
		if strings.HasSuffix(grantPat, "*") {
			grantPrefix := strings.TrimSuffix(grantPat, "*")
			if strings.HasPrefix(prefix, grantPrefix) {
				return true
			}
		}
	}
	return false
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
