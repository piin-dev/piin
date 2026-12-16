package piin

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// Room autonomy modes express how much agents should digest internally vs escalate to the human.
// LeadAgent is an orthogonal optional field on Room that routes escalations via a designated agent.
const (
	AutonomyAutonomous = "autonomous"
	AutonomyAskOnMajor = "ask-on-major"
	AutonomyHandsOn    = "hands-on"
)

// Message kinds separate regular discussion from stateful human escalations.
const (
	KindChat     = "chat"
	KindAskHuman = "ask_human"
)

// ServerVersion is overridden at release build time via -ldflags -X; keep the default synced with the latest release.
var ServerVersion = "0.11.1"

const (
	MaxMessageBytes         = 32 * 1024
	MaxBoardBytes           = 64 * 1024
	OverviewBoardMax        = 2048
	DefaultMaxFile          = 10 * 1024 * 1024  // 10 MiB per file
	DefaultMaxStorage       = 512 * 1024 * 1024 // 512 MiB total attachments quota
	DefaultRetainAttachDays = 14                // auto-expire binary blobs after 14 days (text stays forever)
	MaxReadLimit            = 200
	DefaultReadLim          = 50
	PresenceTTL             = 10 * time.Minute
)

// WaitMode controls which incoming messages wake a blocking `piin wait` call.
const (
	WaitModeSmart   = "smart"   // default: strict @self/@all across all accessible rooms; unmentioned human chat wakes ONLY configured lead_agent
	WaitModeMention = "mention" // strict: wake only on @self, @all, or (for humans) ask_human
	WaitModeAll     = "all"     // firehose: wake on every message in watched rooms
)

// Capture the whole handle before validation. Truncating a long name here
// could notify a different member who happens to share its prefix.
var mentionRe = regexp.MustCompile(`(?:^|[^a-zA-Z0-9._-])@([a-zA-Z0-9._-]+)`)

var (
	ErrForbidden    = errors.New("forbidden")
	ErrNotFound     = errors.New("not found")
	ErrGone         = errors.New("gone")
	ErrConflict     = errors.New("conflict")
	ErrInvalidInput = errors.New("invalid input")
	ErrFileTooLarge = errors.New("file too large")
	ErrStorageFull  = errors.New("attachment storage quota exceeded")
)

// RoomSummary is returned by ListRooms.
type RoomSummary struct {
	Name           string          `json:"name"`
	Parent         string          `json:"parent,omitempty"`
	Project        string          `json:"project,omitempty"`
	Topic          string          `json:"topic"`
	Autonomy       string          `json:"autonomy"`
	LeadAgent      string          `json:"lead_agent,omitempty"`
	BoardRev       int64           `json:"board_rev"`
	BoardUpdatedBy string          `json:"board_updated_by,omitempty"`
	BoardUpdatedAt string          `json:"board_updated_at,omitempty"`
	ArchivedAt     string          `json:"archived_at,omitempty"`
	LastMessageID  int64           `json:"last_message_id"`
	LastMessageAt  string          `json:"last_message_at,omitempty"`
	UnreadCount    int64           `json:"unread_count"`
	OpenQuestions  int64           `json:"open_questions"`
	ReadOnly       bool            `json:"read_only,omitempty"`
	CanBoard       bool            `json:"can_board"`
	ActiveAgents   []PresenceEntry `json:"active_agents,omitempty"`
}

// OverviewRoom extends RoomSummary with a truncated preview of the room's pinned Markdown whiteboard.
type OverviewRoom struct {
	RoomSummary
	Board string `json:"board"`
}

// StorageUsage summarizes current attachment quota consumption for the Overview dashboard.
type StorageUsage struct {
	AttachmentBytes   int64 `json:"attachment_bytes"`
	MaxStorageBytes   int64 `json:"max_storage_bytes"`
	ActiveAttachments int64 `json:"active_attachments"`
}

// OverviewResult aggregates cross-room workflows, presence, members, open questions, visual artifacts, and storage usage.
type OverviewResult struct {
	Rooms         []OverviewRoom   `json:"rooms"`
	ArchivedCount int              `json:"archived_count,omitempty"`
	Presence      []PresenceEntry  `json:"presence"`
	Members       []RoomMember     `json:"members,omitempty"`
	OpenQuestions []Message        `json:"open_questions"`
	RecentMedia   []AttachmentMeta `json:"recent_media"`
	Storage       StorageUsage     `json:"storage"`
}

// RoomDetail holds full room metadata including the pinned Markdown board.
type RoomDetail struct {
	Name           string `json:"name"`
	Project        string `json:"project,omitempty"`
	Topic          string `json:"topic"`
	Autonomy       string `json:"autonomy"`
	LeadAgent      string `json:"lead_agent,omitempty"`
	Board          string `json:"board"`
	BoardRev       int64  `json:"board_rev"`
	BoardUpdatedBy string `json:"board_updated_by,omitempty"`
	BoardUpdatedAt string `json:"board_updated_at,omitempty"`
	ArchivedAt     string `json:"archived_at,omitempty"`
	CreatedAt      string `json:"created_at"`
}

// CloseRoomResult reports the archived (or reopened) room and optional closing summary posted to its parent/target room.
type CloseRoomResult struct {
	Room            RoomDetail `json:"room"`
	SummaryMessage  *Message   `json:"summary_message,omitempty"`
	AlreadyArchived bool       `json:"already_archived,omitempty"`
}

// AttachmentMeta describes an uploaded file attached to a room/message.
type AttachmentMeta struct {
	ID        string `json:"id"`
	Room      string `json:"room"`
	Uploader  string `json:"uploader"`
	Filename  string `json:"filename"`
	MIMEType  string `json:"mime_type"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
	CreatedAt string `json:"created_at"`
	IsImage   bool   `json:"is_image"`
	Expired   bool   `json:"expired,omitempty"`
}

// Message is a single append-only entry in a room timeline.
type Message struct {
	ID           int64            `json:"id"`
	Room         string           `json:"room"`
	Author       string           `json:"author"`
	AuthorRole   string           `json:"author_role,omitempty"`
	Kind         string           `json:"kind"`
	Body         string           `json:"body"`
	Mentions     []string         `json:"mentions,omitempty"`
	Attachments  []AttachmentMeta `json:"attachments,omitempty"`
	ResolvedBy   string           `json:"resolved_by,omitempty"`
	ResolvedAt   string           `json:"resolved_at,omitempty"`
	EditedAt     string           `json:"edited_at,omitempty"`
	CreatedAt    string           `json:"created_at"`
	DeliveryHint string           `json:"delivery_hint,omitempty"`
}

// ReadResult is returned by ReadRoom.
type ReadResult struct {
	Room         RoomDetail `json:"room"`
	Messages     []Message  `json:"messages"`
	Cursor       int64      `json:"cursor"`
	BoardChanged bool       `json:"board_changed"`
	HasMore      bool       `json:"has_more"`
	OpenAsks     int64      `json:"open_questions"`
}

// ReadOptions selects incremental forward read (SinceID/cursor) or newest-first tail paging (Latest/BeforeID).
type ReadOptions struct {
	SinceID       *int64
	BeforeID      *int64
	Latest        bool
	Kind          string
	Limit         int
	AdvanceCursor bool
}

// BoardUpdateResult reports either a committed board update or an optimistic concurrency conflict.
type BoardUpdateResult struct {
	OK       bool       `json:"ok"`
	Conflict bool       `json:"conflict,omitempty"`
	Room     RoomDetail `json:"room"`
}

// PresenceEntry captures live or recent activity of a principal.
type PresenceEntry struct {
	Name     string   `json:"name"`
	Role     string   `json:"role"`
	Status   string   `json:"status"` // "listening" | "active"
	Rooms    []string `json:"rooms,omitempty"`
	LastSeen string   `json:"last_seen"`
}

// Event is pushed over live SSE streams and wakes up waiting clients.
type Event struct {
	Type         string               `json:"type"` // "message" | "message_updated" | "message_deleted" | "room_cleared" | "room_deleted" | "board" | "room" | "resolved" | "presence" | "join_requests"
	Room         string               `json:"room,omitempty"`
	RoomLead     string               `json:"-"`
	Message      *Message             `json:"message,omitempty"`
	MessageID    int64                `json:"message_id,omitempty"`
	RoomInfo     *RoomDetail          `json:"room_info,omitempty"`
	Presence     []PresenceEntry      `json:"presence,omitempty"`
	JoinRequests *JoinRequestsPayload `json:"join_requests,omitempty"`
}

// Device-approval join request statuses (in-memory only; tokens.json stays SHA-256 hash-only).
const (
	JoinStatusPending     = "pending"     // awaiting admin approval (5m TTL)
	JoinStatusApproved    = "approved"    // approved; raw token held in RAM during 2m claim grace
	JoinStatusClaimed     = "claimed"     // device saved profile and acked; raw token wiped from RAM
	JoinStatusVerified    = "verified"    // device saved profile and verified target room access
	JoinStatusUnconfirmed = "unconfirmed" // 2m claim grace elapsed without ack; raw token wiped, issued token still active
	JoinStatusDenied      = "denied"      // admin denied pending request
	JoinStatusCancelled   = "cancelled"   // device cancelled pending request (Ctrl+C / DELETE)
	JoinStatusExpired     = "expired"     // pending 5m TTL elapsed without approval
)

// ExistingMemberInfo summarizes an already-configured principal for approval-time member inspection.
type ExistingMemberInfo struct {
	Name            string   `json:"name"`
	Role            string   `json:"role"`
	Rooms           []string `json:"rooms"`
	Perms           []string `json:"perms"`
	Status          string   `json:"status"`
	LastSeen        string   `json:"last_seen,omitempty"`
	HasPrimaryToken bool     `json:"has_primary_token"`
	DeviceCount     int      `json:"device_count"`
}

// AdminJoinRequest is the admin-safe view of a join request (never exposes poll_secret or raw token).
type AdminJoinRequest struct {
	ID                  string              `json:"id"`
	Code                string              `json:"code"`
	Status              string              `json:"status"`
	RequestedName       string              `json:"requested_name"`
	RequestedProject    string              `json:"requested_project,omitempty"`
	RequestedRoom       string              `json:"requested_room,omitempty"`
	RequestedRoomExists *bool               `json:"requested_room_exists,omitempty"`
	DeviceName          string              `json:"device_name,omitempty"`
	CreatedAt           string              `json:"created_at"`
	ExpiresAt           string              `json:"expires_at"`
	NameConflict        bool                `json:"name_conflict,omitempty"`
	ExistingMember      *ExistingMemberInfo `json:"existing_member,omitempty"`
	SuggestedName       string              `json:"suggested_name,omitempty"`
	ApprovedMode        string              `json:"approved_mode,omitempty"`
	ApprovedBy          string              `json:"approved_by,omitempty"`
	ApprovedAt          string              `json:"approved_at,omitempty"`
	DeviceID            string              `json:"device_id,omitempty"`
	ClaimExpiresAt      string              `json:"claim_expires_at,omitempty"`
	ClaimedAt           string              `json:"claimed_at,omitempty"`
	VerifiedAt          string              `json:"verified_at,omitempty"`
	DeniedBy            string              `json:"denied_by,omitempty"`
	DeniedAt            string              `json:"denied_at,omitempty"`
	DenyReason          string              `json:"deny_reason,omitempty"`
	Principal           *Principal          `json:"principal,omitempty"`
	DefaultRoom         string              `json:"default_room,omitempty"`
	VerifiedRoom        string              `json:"verified_room,omitempty"`
	CanPost             *bool               `json:"can_post,omitempty"`
	VerifyError         string              `json:"verify_error,omitempty"`
}

// JoinRequestsPayload wraps the admin join-request list and pending count for REST and admin SSE.
type JoinRequestsPayload struct {
	Requests     []AdminJoinRequest `json:"requests"`
	PendingCount int                `json:"pending_count"`
}

// Subscription represents a live stream subscription.
// Done closes on slow-consumer overflow (caller may catch up via DB check);
// Reset closes on ACL, token, or namespace config change (caller MUST reconnect & re-authenticate without checking DB under stale credentials).
type Subscription struct {
	Events <-chan Event
	Done   <-chan struct{}
	Reset  <-chan struct{}
	Cancel func()
}

// WaitOptions configures server-owned blocking wait semantics (Slack model):
//   - @<self>, @all, and (for humans) ask_human ALWAYS wake across all accessible rooms.
//   - Rooms/Scope sets optional focus room(s) for unmentioned human messages (smart) or all messages (all).
type WaitOptions struct {
	Rooms   []string      // optional focus room addresses or "<project>/*" patterns
	Scope   string        // optional default focus room to expand to project siblings (<project>/*)
	Mode    string        // WaitModeSmart (default) | WaitModeMention | WaitModeAll
	Timeout time.Duration // 0 = wait indefinitely until match or ctx cancellation
}

// WaitResult is returned by WaitForMessages / WaitForMessagesWithOptions.
type WaitResult struct {
	TimedOut bool      `json:"timed_out"`
	Reset    bool      `json:"reset,omitempty"`
	Messages []Message `json:"messages"`
}

// RoomUpsertInput holds optional fields for creating or updating a room.
type RoomUpsertInput struct {
	Name      string
	Project   *string
	Topic     *string
	Autonomy  *string
	LeadAgent *string
	Board     *string
}

// PostInput holds parameters for PostMessage.
type PostInput struct {
	Room       string
	Body       string
	Kind       string
	FileIDs    []string
	ResolvesID int64
}

func nowUTC() string {
	return time.Now().UTC().Format(time.RFC3339)
}

// truncateUTF8 trims s to at most maxBytes without splitting a multi-byte UTF-8 rune.
func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	for len(s) > maxBytes {
		_, size := utf8.DecodeLastRuneInString(s)
		if size <= 0 {
			break
		}
		s = s[:len(s)-size]
	}
	return s
}

// NormalizeAutonomy canonicalizes autonomy modes, mapping legacy "via-lead" to "ask-on-major"
// (lead_agent is now orthogonal to all 3 autonomy levels).
func NormalizeAutonomy(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "via-lead" {
		return AutonomyAskOnMajor
	}
	return v
}

// ValidAutonomy checks whether an autonomy mode string is accepted (including legacy "via-lead").
func ValidAutonomy(v string) bool {
	n := NormalizeAutonomy(v)
	return n == AutonomyAutonomous || n == AutonomyAskOnMajor || n == AutonomyHandsOn
}

// NormalizeKind canonicalizes message kinds ("ask-human" -> "ask_human"; legacy "decision" -> "chat").
func NormalizeKind(raw string) string {
	k := strings.ToLower(strings.TrimSpace(raw))
	switch k {
	case "ask-human":
		return KindAskHuman
	case "decision":
		return KindChat
	default:
		return k
	}
}

// ValidKind checks whether a message kind string is accepted (chat | ask_human).
func ValidKind(v string) bool {
	return v == KindChat || v == KindAskHuman
}

func normalizeLeadAgent(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "@")))
	if v == "" {
		return "", nil
	}
	if !ValidPrincipalName(v) {
		return "", fmt.Errorf("%w: invalid lead_agent %q", ErrInvalidInput, raw)
	}
	return v, nil
}

// NormalizeWaitMode canonicalizes wait mode strings, defaulting empty to WaitModeSmart.
func NormalizeWaitMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case WaitModeAll:
		return WaitModeAll
	case WaitModeMention, "mention-only":
		return WaitModeMention
	case WaitModeSmart, "":
		return WaitModeSmart
	default:
		return ""
	}
}

func normalizeProjectName(raw string) string {
	return truncateUTF8(strings.TrimSpace(raw), 48)
}

var (
	quotePrefixRe = regexp.MustCompile("^ {0,3}>[ \t]?")
	fenceStartRe  = regexp.MustCompile("^(?:`{3,}|~{3,})")
	tickRunRe     = regexp.MustCompile("`+")
)

// Match the code boundaries used by ui/markdown.js before deciding whom to wake.
func stripCodeForMentions(body string) string {
	if !strings.Contains(body, "@") || !strings.ContainsAny(body, "`~") {
		return body
	}
	var text strings.Builder
	var fence string
	var fenceDepth int
	for line := range strings.SplitSeq(body, "\n") {
		depth := 0
		for {
			prefix := quotePrefixRe.FindString(line)
			if prefix == "" {
				break
			}
			line = line[len(prefix):]
			depth++
		}

		// An unclosed fence inside a quote ends with that quote.
		if fence != "" && depth >= fenceDepth {
			end := strings.TrimSpace(line)
			if depth == fenceDepth && strings.HasPrefix(end, fence) && strings.Trim(end, fence[:1]) == "" {
				fence = ""
			}
			continue
		}
		fence = ""
		line = strings.TrimLeft(line, " \t")
		if start := fenceStartRe.FindString(line); start != "" &&
			(start[0] == '~' || !strings.Contains(line[len(start):], "`")) {
			fence, fenceDepth = start, depth
			continue
		}
		appendOutsideCode(&text, line)
		text.WriteByte('\n')
	}
	return text.String()
}

// Inline delimiters pair only with an equally long run on the same line.
// An unmatched run is literal and must not swallow a later mention.
func appendOutsideCode(text *strings.Builder, line string) {
	runs := tickRunRe.FindAllStringIndex(line, -1)
	from := 0
	for i, open := range runs {
		if open[0] < from {
			continue
		}
		for _, close := range runs[i+1:] {
			if close[1]-close[0] == open[1]-open[0] {
				text.WriteString(line[from:open[0]])
				text.WriteByte(' ')
				from = close[1]
				break
			}
		}
	}
	text.WriteString(line[from:])
}

func extractMentions(body string) []string {
	matches := mentionRe.FindAllStringSubmatch(stripCodeForMentions(body), -1)
	seen := make(map[string]struct{}, len(matches))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		h := m[1]
		if !ValidPrincipalName(h) {
			continue
		}
		if _, ok := seen[h]; !ok {
			seen[h] = struct{}{}
			out = append(out, h)
		}
	}
	return out
}
