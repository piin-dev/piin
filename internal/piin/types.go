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

// Message kinds keep the timeline scannable without inventing heavy workflow states.
const (
	KindChat     = "chat"
	KindDecision = "decision"
	KindAskHuman = "ask_human"
)

const (
	ServerVersion           = "0.8.0"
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
	WaitModeSmart   = "smart"   // default: agent->agent requires @mention/@all; human without @ wakes lead_agent or writable room listeners
	WaitModeMention = "mention" // strict: wake only on @self, @all, or (for humans) ask_human
	WaitModeAll     = "all"     // firehose: wake on every message in watched rooms
)

var mentionRe = regexp.MustCompile(`(?:^|[^a-zA-Z0-9._-])@([a-z0-9][a-z0-9._-]{0,31})`)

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

// OverviewResult aggregates cross-room workflows, presence, open questions, decisions, visual artifacts, and storage usage.
type OverviewResult struct {
	Rooms           []OverviewRoom   `json:"rooms"`
	ArchivedCount   int              `json:"archived_count,omitempty"`
	Presence        []PresenceEntry  `json:"presence"`
	OpenQuestions   []Message        `json:"open_questions"`
	RecentDecisions []Message        `json:"recent_decisions"`
	RecentMedia     []AttachmentMeta `json:"recent_media"`
	Storage         StorageUsage     `json:"storage"`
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

// CloseRoomResult reports the archived (or reopened) room and optional decision summary posted to its parent/target room.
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
	Type      string          `json:"type"` // "message" | "message_updated" | "message_deleted" | "room_cleared" | "room_deleted" | "board" | "room" | "resolved" | "presence"
	Room      string          `json:"room,omitempty"`
	RoomLead  string          `json:"-"`
	Message   *Message        `json:"message,omitempty"`
	MessageID int64           `json:"message_id,omitempty"`
	RoomInfo  *RoomDetail     `json:"room_info,omitempty"`
	Presence  []PresenceEntry `json:"presence,omitempty"`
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
//   - By default (Strict=false), @<self>, @all, and (for humans) ask_human ALWAYS wake across all
//     accessible rooms, while Rooms/Scope sets the focus room(s) for unmentioned human / mode=all messages.
//   - Set Strict=true to restrict even @mentions strictly to Rooms/Scope.
type WaitOptions struct {
	Rooms       []string      // optional focus room addresses or "<project>/*" patterns
	Scope       string        // optional default focus room to expand to project siblings (<project>/*)
	Strict      bool          // when true, restrict even @mentions strictly to focus Rooms/Scope
	Mode        string        // WaitModeSmart (default) | WaitModeMention | WaitModeAll
	MentionOnly bool          // legacy alias for Mode = WaitModeMention
	Timeout     time.Duration // 0 = wait indefinitely until match or ctx cancellation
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

// NormalizeKind canonicalizes message kinds (accepting "ask-human" as an alias for "ask_human").
func NormalizeKind(raw string) string {
	k := strings.ToLower(strings.TrimSpace(raw))
	if k == "ask-human" {
		return KindAskHuman
	}
	return k
}

// ValidKind checks whether a message kind string is accepted.
func ValidKind(v string) bool {
	return v == KindChat || v == KindDecision || v == KindAskHuman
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
func NormalizeWaitMode(raw string, mentionOnly bool) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case WaitModeAll:
		return WaitModeAll
	case WaitModeMention, "mention-only":
		return WaitModeMention
	case WaitModeSmart:
		return WaitModeSmart
	case "":
		if mentionOnly {
			return WaitModeMention
		}
		return WaitModeSmart
	default:
		return ""
	}
}

func normalizeProjectName(raw string) string {
	return truncateUTF8(strings.TrimSpace(raw), 48)
}

var (
	fencedCodeRe = regexp.MustCompile("(?s)```.*?```")
	inlineCodeRe = regexp.MustCompile("`[^`\\n]+`")
)

func stripCodeForMentions(body string) string {
	s := fencedCodeRe.ReplaceAllString(body, " ")
	s = inlineCodeRe.ReplaceAllString(s, " ")
	return s
}

func extractMentions(body string) []string {
	matches := mentionRe.FindAllStringSubmatch(stripCodeForMentions(body), -1)
	seen := make(map[string]struct{}, len(matches))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		h := strings.ToLower(m[1])
		if _, ok := seen[h]; !ok {
			seen[h] = struct{}{}
			out = append(out, h)
		}
	}
	return out
}
