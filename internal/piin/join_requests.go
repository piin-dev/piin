package piin

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	defaultJoinPendingTTL    = 5 * time.Minute
	defaultJoinClaimGraceTTL = 2 * time.Minute
	defaultJoinRetainTTL     = 15 * time.Minute
	defaultJoinMaxActive     = 32
	defaultJoinMaxTerminal   = 64
	defaultJoinRateWindow    = time.Minute
	defaultJoinRateMaxPerIP  = 10
	defaultJoinMaxTrackedIPs = 1024
	joinPollSecretHeader     = "X-Piin-Poll-Secret"
	joinCodeAlphabet         = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"
)

var (
	errJoinRateLimited   = errors.New("too many join requests from this address; try again in a minute")
	errJoinCapacityFull  = errors.New("too many active join requests; wait for existing requests to finish or expire")
	errJoinUnauthorized  = errors.New("invalid or missing X-Piin-Poll-Secret")
)

type joinRecord struct {
	id               string
	code             string
	pollSecret       string
	status           string
	approving        bool
	requestedName    string
	requestedProject string
	requestedRoom    string
	deviceName       string
	createdAt        time.Time
	expiresAt        time.Time
	approvedMode     string
	approvedBy       string
	approvedAt       time.Time
	deviceID         string
	claimExpiresAt   time.Time
	claimedAt        time.Time
	verifiedAt       time.Time
	deniedBy         string
	deniedAt         time.Time
	denyReason       string
	terminalAt       time.Time
	principal        *Principal
	rawToken         string // RAM-only during JoinStatusApproved; wiped on /ack or claim-grace expiry
	defaultRoom      string
	verifiedRoom     string
	canPost          *bool
	verifyError      string
	notify           chan struct{}
	timer            *time.Timer
}

type joinRecordSnapshot struct {
	id               string
	code             string
	status           string
	requestedName    string
	requestedProject string
	requestedRoom    string
	deviceName       string
	createdAt        time.Time
	expiresAt        time.Time
	approvedMode     string
	approvedBy       string
	approvedAt       time.Time
	deviceID         string
	claimExpiresAt   time.Time
	claimedAt        time.Time
	verifiedAt       time.Time
	deniedBy         string
	deniedAt         time.Time
	denyReason       string
	principal        *Principal
	rawToken         string
	defaultRoom      string
	verifiedRoom     string
	canPost          *bool
	verifyError      string
}

func (r *joinRecord) snapshot() joinRecordSnapshot {
	snap := joinRecordSnapshot{
		id:               r.id,
		code:             r.code,
		status:           r.status,
		requestedName:    r.requestedName,
		requestedProject: r.requestedProject,
		requestedRoom:    r.requestedRoom,
		deviceName:       r.deviceName,
		createdAt:        r.createdAt,
		expiresAt:        r.expiresAt,
		approvedMode:     r.approvedMode,
		approvedBy:       r.approvedBy,
		approvedAt:       r.approvedAt,
		deviceID:         r.deviceID,
		claimExpiresAt:   r.claimExpiresAt,
		claimedAt:        r.claimedAt,
		verifiedAt:       r.verifiedAt,
		deniedBy:         r.deniedBy,
		deniedAt:         r.deniedAt,
		denyReason:       r.denyReason,
		rawToken:         r.rawToken,
		defaultRoom:      r.defaultRoom,
		verifiedRoom:     r.verifiedRoom,
		verifyError:      r.verifyError,
	}
	if r.principal != nil {
		p := *r.principal
		p.Rooms = slices.Clone(r.principal.Rooms)
		p.Perms = slices.Clone(r.principal.Perms)
		snap.principal = &p
	}
	if r.canPost != nil {
		v := *r.canPost
		snap.canPost = &v
	}
	return snap
}

func (r *joinRecord) signalLocked() {
	if r.notify != nil {
		close(r.notify)
	}
	r.notify = make(chan struct{})
}

func (r *joinRecord) stopTimerLocked() {
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
}

func isActiveJoinStatus(status string) bool {
	return status == JoinStatusPending || status == JoinStatusApproved
}

// joinBroker holds ephemeral, in-memory device-approval requests.
// Nothing here is persisted to SQLite or tokens.json; raw tokens live in RAM only
// between approval and /ack (or 2-minute claim grace expiry).
type joinBroker struct {
	mu            sync.Mutex
	records       map[string]*joinRecord
	ipHits        map[string][]time.Time
	now           func() time.Time
	pendingTTL    time.Duration
	claimGraceTTL time.Duration
	retainTTL     time.Duration
	maxActive     int
	maxTerminal   int
	rateWindow    time.Duration
	rateMaxPerIP  int
	onChange      func()
}

func newJoinBroker(onChange func()) *joinBroker {
	return &joinBroker{
		records:       make(map[string]*joinRecord),
		ipHits:        make(map[string][]time.Time),
		now:           func() time.Time { return time.Now().UTC() },
		pendingTTL:    defaultJoinPendingTTL,
		claimGraceTTL: defaultJoinClaimGraceTTL,
		retainTTL:     defaultJoinRetainTTL,
		maxActive:     defaultJoinMaxActive,
		maxTerminal:   defaultJoinMaxTerminal,
		rateWindow:    defaultJoinRateWindow,
		rateMaxPerIP:  defaultJoinRateMaxPerIP,
		onChange:      onChange,
	}
}

func (b *joinBroker) triggerOnChange() {
	if b.onChange != nil {
		b.onChange()
	}
}

func (b *joinBroker) scheduleTimerLocked(id string, d time.Duration) {
	rec, ok := b.records[id]
	if !ok {
		return
	}
	rec.stopTimerLocked()
	if d <= 0 {
		d = time.Millisecond
	}
	rec.timer = time.AfterFunc(d, func() {
		b.mu.Lock()
		changed := b.sweepLocked(b.now())
		b.mu.Unlock()
		if changed {
			b.triggerOnChange()
		}
	})
}

// sweepLocked applies TTL transitions, wipes expired claim-grace tokens from RAM,
// and bounds terminal history. Returns true if any record changed state.
func (b *joinBroker) sweepLocked(now time.Time) bool {
	changed := false
	for id, rec := range b.records {
		switch rec.status {
		case JoinStatusPending:
			if !rec.approving && !now.Before(rec.expiresAt) {
				rec.status = JoinStatusExpired
				rec.terminalAt = now
				rec.rawToken = ""
				rec.stopTimerLocked()
				rec.signalLocked()
				changed = true
			}
		case JoinStatusApproved:
			if !now.Before(rec.claimExpiresAt) {
				// Claim grace elapsed without receiving /ack: scrub raw token from RAM immediately.
				// Do NOT claim the device failed to save or that the issued token was revoked.
				rec.rawToken = ""
				rec.status = JoinStatusUnconfirmed
				rec.terminalAt = now
				rec.stopTimerLocked()
				rec.signalLocked()
				changed = true
			}
		default:
			if !rec.terminalAt.IsZero() && now.Sub(rec.terminalAt) >= b.retainTTL {
				rec.stopTimerLocked()
				delete(b.records, id)
				changed = true
			}
		}
	}

	// Enforce bounded terminal retention (evict oldest terminal entries first).
	var terminals []*joinRecord
	for _, rec := range b.records {
		if !isActiveJoinStatus(rec.status) {
			terminals = append(terminals, rec)
		}
	}
	if len(terminals) > b.maxTerminal {
		slices.SortFunc(terminals, func(a, c *joinRecord) int {
			if a.terminalAt.Equal(c.terminalAt) {
				return strings.Compare(a.id, c.id)
			}
			if a.terminalAt.Before(c.terminalAt) {
				return -1
			}
			return 1
		})
		for _, rec := range terminals[:len(terminals)-b.maxTerminal] {
			rec.stopTimerLocked()
			delete(b.records, rec.id)
			changed = true
		}
	}
	return changed
}

func (b *joinBroker) checkRateLimitLocked(ip string, now time.Time) bool {
	if b.rateMaxPerIP <= 0 {
		return true
	}
	cutoff := now.Add(-b.rateWindow)
	if len(b.ipHits) >= defaultJoinMaxTrackedIPs {
		for k, hits := range b.ipHits {
			kept := hits[:0]
			for _, ts := range hits {
				if ts.After(cutoff) {
					kept = append(kept, ts)
				}
			}
			if len(kept) == 0 {
				delete(b.ipHits, k)
			} else {
				b.ipHits[k] = kept
			}
		}
	}
	hits := b.ipHits[ip]
	kept := hits[:0]
	for _, ts := range hits {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= b.rateMaxPerIP {
		b.ipHits[ip] = kept
		return false
	}
	b.ipHits[ip] = append(kept, now)
	return true
}

func (b *joinBroker) generateUniqueCodeLocked() (string, error) {
	inUse := make(map[string]struct{}, len(b.records))
	for _, rec := range b.records {
		inUse[rec.code] = struct{}{}
	}
	var buf [6]byte
	for range 32 {
		if _, err := rand.Read(buf[:]); err != nil {
			return "", err
		}
		var sb strings.Builder
		sb.Grow(7)
		for i := range 6 {
			if i == 3 {
				sb.WriteByte('-')
			}
			sb.WriteByte(joinCodeAlphabet[int(buf[i])%len(joinCodeAlphabet)])
		}
		code := sb.String()
		if _, dup := inUse[code]; !dup {
			return code, nil
		}
	}
	return "", errors.New("failed to allocate unique join code")
}

func randomHex(nBytes int) (string, error) {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func (b *joinBroker) create(ip, reqName, reqProject, reqRoom, deviceName string) (joinRecordSnapshot, string, error) {
	b.mu.Lock()
	now := b.now()
	b.sweepLocked(now)

	if !b.checkRateLimitLocked(ip, now) {
		b.mu.Unlock()
		return joinRecordSnapshot{}, "", errJoinRateLimited
	}

	activeCount := 0
	for _, rec := range b.records {
		if isActiveJoinStatus(rec.status) {
			activeCount++
		}
	}
	if activeCount >= b.maxActive {
		b.mu.Unlock()
		return joinRecordSnapshot{}, "", errJoinCapacityFull
	}

	idHex, err := randomHex(16)
	if err != nil {
		b.mu.Unlock()
		return joinRecordSnapshot{}, "", err
	}
	secret, err := randomHex(32)
	if err != nil {
		b.mu.Unlock()
		return joinRecordSnapshot{}, "", err
	}
	code, err := b.generateUniqueCodeLocked()
	if err != nil {
		b.mu.Unlock()
		return joinRecordSnapshot{}, "", err
	}

	rec := &joinRecord{
		id:               "jr_" + idHex,
		code:             code,
		pollSecret:       secret,
		status:           JoinStatusPending,
		requestedName:    reqName,
		requestedProject: reqProject,
		requestedRoom:    reqRoom,
		deviceName:       deviceName,
		createdAt:        now,
		expiresAt:        now.Add(b.pendingTTL),
		notify:           make(chan struct{}),
	}
	b.records[rec.id] = rec
	b.scheduleTimerLocked(rec.id, b.pendingTTL)
	snap := rec.snapshot()
	b.mu.Unlock()

	b.triggerOnChange()
	return snap, secret, nil
}

func secretMatches(expected, provided string) bool {
	if expected == "" || provided == "" || len(expected) != len(provided) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(provided)) == 1
}

// getForDevice verifies poll_secret and returns the current snapshot plus a notify channel if still pending.
func (b *joinBroker) getForDevice(id, secret string) (joinRecordSnapshot, <-chan struct{}, error) {
	b.mu.Lock()
	now := b.now()
	changed := b.sweepLocked(now)
	rec, ok := b.records[id]
	if !ok {
		b.mu.Unlock()
		if changed {
			b.triggerOnChange()
		}
		return joinRecordSnapshot{}, nil, ErrNotFound
	}
	if !secretMatches(rec.pollSecret, secret) {
		b.mu.Unlock()
		if changed {
			b.triggerOnChange()
		}
		return joinRecordSnapshot{}, nil, errJoinUnauthorized
	}
	snap := rec.snapshot()
	var notify <-chan struct{}
	if rec.status == JoinStatusPending {
		notify = rec.notify
	}
	b.mu.Unlock()
	if changed {
		b.triggerOnChange()
	}
	return snap, notify, nil
}

// ack records device receipt (wiping raw_token from RAM immediately) and optional target-room verification.
// Retrying /ack on an already claimed or verified request is idempotent and returns the consistent state.
func (b *joinBroker) ack(id, secret, verifiedRoom string, canPost *bool, verifyError string) (joinRecordSnapshot, error) {
	b.mu.Lock()
	now := b.now()
	changed := b.sweepLocked(now)
	rec, ok := b.records[id]
	if !ok {
		b.mu.Unlock()
		if changed {
			b.triggerOnChange()
		}
		return joinRecordSnapshot{}, ErrNotFound
	}
	if !secretMatches(rec.pollSecret, secret) {
		b.mu.Unlock()
		if changed {
			b.triggerOnChange()
		}
		return joinRecordSnapshot{}, errJoinUnauthorized
	}

	switch rec.status {
	case JoinStatusApproved, JoinStatusUnconfirmed:
		rec.rawToken = ""
		rec.stopTimerLocked()
		if rec.claimedAt.IsZero() {
			rec.claimedAt = now
		}
		if verifiedRoom != "" {
			rec.status = JoinStatusVerified
			rec.verifiedRoom = verifiedRoom
			if canPost != nil {
				v := *canPost
				rec.canPost = &v
			}
			rec.verifiedAt = now
			rec.verifyError = ""
		} else {
			rec.status = JoinStatusClaimed
			if verifyError != "" {
				rec.verifyError = verifyError
			}
		}
		rec.terminalAt = now
		rec.signalLocked()
		changed = true

	case JoinStatusClaimed:
		if verifiedRoom != "" {
			rec.status = JoinStatusVerified
			rec.verifiedRoom = verifiedRoom
			if canPost != nil {
				v := *canPost
				rec.canPost = &v
			}
			rec.verifiedAt = now
			rec.verifyError = ""
			rec.terminalAt = now
			rec.signalLocked()
			changed = true
		} else if verifyError != "" && rec.verifyError != verifyError {
			rec.verifyError = verifyError
			rec.signalLocked()
			changed = true
		}

	case JoinStatusVerified:
		// Idempotent: never downgrade verified back to claimed.

	default:
		st := rec.status
		b.mu.Unlock()
		if changed {
			b.triggerOnChange()
		}
		return joinRecordSnapshot{}, fmt.Errorf("%w: cannot acknowledge join request in status %q", ErrConflict, st)
	}

	snap := rec.snapshot()
	b.mu.Unlock()
	if changed {
		b.triggerOnChange()
	}
	return snap, nil
}

// cancel allows a waiting device (Ctrl+C) to cancel its pending request without ever overwriting an approved one.
func (b *joinBroker) cancel(id, secret string) (joinRecordSnapshot, error) {
	b.mu.Lock()
	now := b.now()
	changed := b.sweepLocked(now)
	rec, ok := b.records[id]
	if !ok {
		b.mu.Unlock()
		if changed {
			b.triggerOnChange()
		}
		return joinRecordSnapshot{}, ErrNotFound
	}
	if !secretMatches(rec.pollSecret, secret) {
		b.mu.Unlock()
		if changed {
			b.triggerOnChange()
		}
		return joinRecordSnapshot{}, errJoinUnauthorized
	}

	switch rec.status {
	case JoinStatusPending:
		if rec.approving {
			b.mu.Unlock()
			if changed {
				b.triggerOnChange()
			}
			return joinRecordSnapshot{}, fmt.Errorf("%w: join request approval is already in progress", ErrConflict)
		}
		rec.status = JoinStatusCancelled
		rec.terminalAt = now
		rec.stopTimerLocked()
		rec.signalLocked()
		changed = true
	case JoinStatusCancelled:
		// Idempotent cancel.
	case JoinStatusExpired:
		b.mu.Unlock()
		if changed {
			b.triggerOnChange()
		}
		return joinRecordSnapshot{}, fmt.Errorf("%w: join request already expired", ErrGone)
	default:
		st := rec.status
		b.mu.Unlock()
		if changed {
			b.triggerOnChange()
		}
		return joinRecordSnapshot{}, fmt.Errorf("%w: cannot cancel join request in status %q", ErrConflict, st)
	}

	snap := rec.snapshot()
	b.mu.Unlock()
	if changed {
		b.triggerOnChange()
	}
	return snap, nil
}

// beginApprove reserves a pending request so concurrent admin approvals cannot double-issue tokens.
func (b *joinBroker) beginApprove(id string) (joinRecordSnapshot, error) {
	b.mu.Lock()
	now := b.now()
	changed := b.sweepLocked(now)
	rec, ok := b.records[id]
	if !ok {
		b.mu.Unlock()
		if changed {
			b.triggerOnChange()
		}
		return joinRecordSnapshot{}, ErrNotFound
	}
	if rec.status == JoinStatusExpired {
		b.mu.Unlock()
		if changed {
			b.triggerOnChange()
		}
		return joinRecordSnapshot{}, fmt.Errorf("%w: join request expired", ErrGone)
	}
	if rec.status != JoinStatusPending || rec.approving {
		st := rec.status
		b.mu.Unlock()
		if changed {
			b.triggerOnChange()
		}
		return joinRecordSnapshot{}, fmt.Errorf("%w: join request is already %s", ErrConflict, st)
	}
	rec.approving = true
	snap := rec.snapshot()
	b.mu.Unlock()
	if changed {
		b.triggerOnChange()
	}
	return snap, nil
}

func (b *joinBroker) abortApprove(id string) {
	b.mu.Lock()
	if rec, ok := b.records[id]; ok && rec.approving {
		rec.approving = false
	}
	b.mu.Unlock()
}

func (b *joinBroker) completeApprove(id, approvedMode, approvedBy string, principal Principal, deviceID, rawToken, defaultRoom string) (joinRecordSnapshot, error) {
	b.mu.Lock()
	now := b.now()
	rec, ok := b.records[id]
	if !ok {
		b.mu.Unlock()
		return joinRecordSnapshot{}, ErrNotFound
	}
	p := principal
	p.Rooms = slices.Clone(principal.Rooms)
	p.Perms = slices.Clone(principal.Perms)

	rec.approving = false
	rec.status = JoinStatusApproved
	rec.approvedMode = approvedMode
	rec.approvedBy = approvedBy
	rec.approvedAt = now
	rec.deviceID = deviceID
	rec.claimExpiresAt = now.Add(b.claimGraceTTL)
	rec.principal = &p
	rec.rawToken = rawToken
	rec.defaultRoom = defaultRoom
	b.scheduleTimerLocked(rec.id, b.claimGraceTTL)
	rec.signalLocked()
	snap := rec.snapshot()
	b.mu.Unlock()

	b.triggerOnChange()
	return snap, nil
}

func (b *joinBroker) deny(id, deniedBy, reason string) (joinRecordSnapshot, error) {
	b.mu.Lock()
	now := b.now()
	changed := b.sweepLocked(now)
	rec, ok := b.records[id]
	if !ok {
		b.mu.Unlock()
		if changed {
			b.triggerOnChange()
		}
		return joinRecordSnapshot{}, ErrNotFound
	}
	if rec.status == JoinStatusExpired {
		b.mu.Unlock()
		if changed {
			b.triggerOnChange()
		}
		return joinRecordSnapshot{}, fmt.Errorf("%w: join request expired", ErrGone)
	}
	if rec.status != JoinStatusPending || rec.approving {
		st := rec.status
		b.mu.Unlock()
		if changed {
			b.triggerOnChange()
		}
		return joinRecordSnapshot{}, fmt.Errorf("%w: join request is already %s", ErrConflict, st)
	}

	rec.status = JoinStatusDenied
	rec.deniedBy = deniedBy
	rec.deniedAt = now
	rec.denyReason = reason
	rec.terminalAt = now
	rec.stopTimerLocked()
	rec.signalLocked()
	snap := rec.snapshot()
	b.mu.Unlock()

	b.triggerOnChange()
	return snap, nil
}

func (b *joinBroker) listSnapshots() []joinRecordSnapshot {
	b.mu.Lock()
	now := b.now()
	changed := b.sweepLocked(now)
	out := make([]joinRecordSnapshot, 0, len(b.records))
	for _, rec := range b.records {
		out = append(out, rec.snapshot())
	}
	b.mu.Unlock()
	if changed {
		b.triggerOnChange()
	}

	rank := func(st string) int {
		switch st {
		case JoinStatusPending:
			return 0
		case JoinStatusApproved:
			return 1
		default:
			return 2
		}
	}
	slices.SortFunc(out, func(a, c joinRecordSnapshot) int {
		ra, rc := rank(a.status), rank(c.status)
		if ra != rc {
			return ra - rc
		}
		if !a.createdAt.Equal(c.createdAt) {
			if a.createdAt.After(c.createdAt) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.id, c.id)
	})
	return out
}

func sanitizeDeviceName(raw string) string {
	s := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(raw))
	runes := []rune(s)
	if len(runes) > 64 {
		s = strings.TrimSpace(string(runes[:64]))
	}
	return s
}

func defaultRequestedName(deviceName string) string {
	if s := SlugifyProject(deviceName); s != "" && ValidPrincipalName(s) {
		return s
	}
	return "agent"
}

func suggestAvailablePrincipalName(base string, existing map[string]AdminTokenView) string {
	clean := strings.ToLower(strings.TrimSpace(base))
	if !ValidPrincipalName(clean) {
		clean = "agent"
	}
	if _, taken := existing[clean]; !taken {
		return clean
	}
	for n := 2; n < 1000; n++ {
		suffix := "-" + strconv.Itoa(n)
		prefix := clean
		if len(prefix)+len(suffix) > 64 {
			prefix = strings.TrimRight(prefix[:64-len(suffix)], "-._")
			if prefix == "" {
				prefix = "agent"
			}
		}
		cand := prefix + suffix
		if ValidPrincipalName(cand) {
			if _, taken := existing[cand]; !taken {
				return cand
			}
		}
	}
	return ""
}

func clientIPFromRequest(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if realIP := strings.TrimSpace(r.Header.Get("X-Real-IP")); realIP != "" {
			if parsed := net.ParseIP(realIP); parsed != nil {
				return parsed.String()
			}
		}
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			first := strings.TrimSpace(strings.Split(xff, ",")[0])
			if parsed := net.ParseIP(first); parsed != nil {
				return parsed.String()
			}
		}
	}
	if host == "" {
		return "unknown"
	}
	return host
}

func buildApproveURL(r *http.Request, code string) string {
	host := strings.TrimSpace(r.Host)
	if host == "" {
		return "/#join/" + code
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		scheme = "https"
	}
	return scheme + "://" + host + "/#join/" + code
}

func (a *api) buildAdminJoinView(snap joinRecordSnapshot, existing map[string]AdminTokenView, enriched map[string]RoomMember) AdminJoinRequest {
	view := AdminJoinRequest{
		ID:               snap.id,
		Code:             snap.code,
		Status:           snap.status,
		RequestedName:    snap.requestedName,
		RequestedProject: snap.requestedProject,
		RequestedRoom:    snap.requestedRoom,
		DeviceName:       snap.deviceName,
		CreatedAt:        snap.createdAt.UTC().Format(time.RFC3339),
		ExpiresAt:        snap.expiresAt.UTC().Format(time.RFC3339),
		ApprovedMode:     snap.approvedMode,
		ApprovedBy:       snap.approvedBy,
		DeviceID:         snap.deviceID,
		DeniedBy:         snap.deniedBy,
		DenyReason:       snap.denyReason,
		Principal:        snap.principal,
		DefaultRoom:      snap.defaultRoom,
		VerifiedRoom:     snap.verifiedRoom,
		CanPost:          snap.canPost,
		VerifyError:      snap.verifyError,
	}
	if !snap.approvedAt.IsZero() {
		view.ApprovedAt = snap.approvedAt.UTC().Format(time.RFC3339)
	}
	if !snap.claimExpiresAt.IsZero() {
		view.ClaimExpiresAt = snap.claimExpiresAt.UTC().Format(time.RFC3339)
	}
	if !snap.claimedAt.IsZero() {
		view.ClaimedAt = snap.claimedAt.UTC().Format(time.RFC3339)
	}
	if !snap.verifiedAt.IsZero() {
		view.VerifiedAt = snap.verifiedAt.UTC().Format(time.RFC3339)
	}
	if !snap.deniedAt.IsZero() {
		view.DeniedAt = snap.deniedAt.UTC().Format(time.RFC3339)
	}

	if snap.status == JoinStatusPending {
		if snap.requestedRoom != "" {
			exists := a.store.RoomExists(snap.requestedRoom)
			view.RequestedRoomExists = &exists
		}
		if tv, conflict := existing[snap.requestedName]; conflict {
			view.NameConflict = true
			info := ExistingMemberInfo{
				Name:            tv.Name,
				Role:            tv.Role,
				Rooms:           slices.Clone(tv.Rooms),
				Perms:           slices.Clone(tv.Perms),
				Status:          "offline",
				HasPrimaryToken: tv.HasPrimaryToken,
				DeviceCount:     len(tv.Devices),
			}
			if m, ok := enriched[tv.Name]; ok {
				if m.Status != "" {
					info.Status = m.Status
				}
				info.LastSeen = m.LastSeen
			}
			view.ExistingMember = &info
			view.SuggestedName = suggestAvailablePrincipalName(snap.requestedName, existing)
		}
	}
	return view
}

func (a *api) adminJoinRequestsSnapshot() JoinRequestsPayload {
	snaps := a.joinBroker.listSnapshots()
	tokenViews := a.auth.ListAdminTokens(nil)
	existing := make(map[string]AdminTokenView, len(tokenViews))
	baseMembers := make([]RoomMember, 0, len(tokenViews))
	for _, tv := range tokenViews {
		existing[tv.Name] = tv
		baseMembers = append(baseMembers, RoomMember{Name: tv.Name, Role: tv.Role})
	}
	enrichedSlice := a.store.EnrichMembers("", baseMembers)
	enriched := make(map[string]RoomMember, len(enrichedSlice))
	for _, m := range enrichedSlice {
		enriched[m.Name] = m
	}

	reqs := make([]AdminJoinRequest, 0, len(snaps))
	pendingCount := 0
	for _, s := range snaps {
		if s.status == JoinStatusPending {
			pendingCount++
		}
		reqs = append(reqs, a.buildAdminJoinView(s, existing, enriched))
	}
	return JoinRequestsPayload{
		Requests:     reqs,
		PendingCount: pendingCount,
	}
}

func (a *api) broadcastJoinRequests() {
	if a.joinBroker == nil || a.store == nil {
		return
	}
	payload := a.adminJoinRequestsSnapshot()
	a.store.PublishAdmin(Event{
		Type:         "join_requests",
		JoinRequests: &payload,
	})
}

func deviceJoinResponse(snap joinRecordSnapshot) map[string]any {
	out := map[string]any{
		"id":         snap.id,
		"code":       snap.code,
		"status":     snap.status,
		"expires_at": snap.expiresAt.UTC().Format(time.RFC3339),
	}
	switch snap.status {
	case JoinStatusApproved:
		out["token"] = snap.rawToken
		out["principal"] = snap.principal
		if snap.defaultRoom != "" {
			out["default_room"] = snap.defaultRoom
		}
		if !snap.claimExpiresAt.IsZero() {
			out["claim_expires_at"] = snap.claimExpiresAt.UTC().Format(time.RFC3339)
		}
	case JoinStatusClaimed, JoinStatusVerified:
		if snap.principal != nil {
			out["principal"] = snap.principal
		}
		if snap.defaultRoom != "" {
			out["default_room"] = snap.defaultRoom
		}
		if snap.verifiedRoom != "" {
			out["verified_room"] = snap.verifiedRoom
		}
		if snap.canPost != nil {
			out["can_post"] = *snap.canPost
		}
		if !snap.claimedAt.IsZero() {
			out["claimed_at"] = snap.claimedAt.UTC().Format(time.RFC3339)
		}
		if !snap.verifiedAt.IsZero() {
			out["verified_at"] = snap.verifiedAt.UTC().Format(time.RFC3339)
		}
		if snap.verifyError != "" {
			out["verify_error"] = snap.verifyError
		}
	case JoinStatusUnconfirmed:
		if snap.principal != nil {
			out["principal"] = snap.principal
		}
		if snap.defaultRoom != "" {
			out["default_room"] = snap.defaultRoom
		}
		if !snap.claimExpiresAt.IsZero() {
			out["claim_expires_at"] = snap.claimExpiresAt.UTC().Format(time.RFC3339)
		}
	case JoinStatusDenied:
		if snap.denyReason != "" {
			out["reason"] = snap.denyReason
		}
	}
	return out
}

// POST /api/join-requests (public, rate-limited per IP, never enumerates existing principals or rooms)
func (a *api) handleCreateJoinRequest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Piin-Version", ServerVersion)

	var req struct {
		RequestedName string `json:"requested_name"`
		Project       string `json:"project"`
		Room          string `json:"room"`
		DeviceName    string `json:"device_name"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSONBody(r, &req, 4096); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	deviceName := sanitizeDeviceName(req.DeviceName)
	reqName := strings.ToLower(strings.TrimSpace(req.RequestedName))
	if reqName == "" {
		reqName = defaultRequestedName(deviceName)
	} else if !ValidPrincipalName(reqName) {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid requested_name %q (use lowercase letters, digits, -, _, .)", req.RequestedName))
		return
	}

	reqProject := ""
	if rawProj := strings.TrimSpace(req.Project); rawProj != "" {
		reqProject = SlugifyProject(rawProj)
		if reqProject == "" {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid project %q", req.Project))
			return
		}
	}

	reqRoom := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(req.Room, "#")))
	if reqRoom != "" {
		if !strings.Contains(reqRoom, "/") && reqProject != "" {
			reqRoom = reqProject + "/" + reqRoom
		}
		if !ValidRoomName(reqRoom) {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid room %q (expected <project>/<room>)", req.Room))
			return
		}
		if proj, _, ok := SplitRoom(reqRoom); ok && reqProject == "" {
			reqProject = proj
		}
	} else if reqProject != "" {
		reqRoom = reqProject + "/" + MainRoomSlug
	}

	snap, secret, err := a.joinBroker.create(clientIPFromRequest(r), reqName, reqProject, reqRoom, deviceName)
	if err != nil {
		if errors.Is(err, errJoinRateLimited) || errors.Is(err, errJoinCapacityFull) {
			writeJSONError(w, http.StatusTooManyRequests, err.Error())
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to create join request")
		return
	}

	resp := map[string]any{
		"id":             snap.id,
		"code":           snap.code,
		"poll_secret":    secret,
		"status":         snap.status,
		"requested_name": snap.requestedName,
		"created_at":     snap.createdAt.UTC().Format(time.RFC3339),
		"expires_at":     snap.expiresAt.UTC().Format(time.RFC3339),
		"approve_url":    buildApproveURL(r, snap.code),
	}
	if snap.requestedProject != "" {
		resp["requested_project"] = snap.requestedProject
	}
	if snap.requestedRoom != "" {
		resp["requested_room"] = snap.requestedRoom
	}
	if snap.deviceName != "" {
		resp["device_name"] = snap.deviceName
	}
	writeJSON(w, http.StatusCreated, resp)
}

// GET /api/join-requests/{id}?wait=25 (device long-poll authenticated via X-Piin-Poll-Secret header)
func (a *api) handlePollJoinRequest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Piin-Version", ServerVersion)

	id := strings.TrimSpace(r.PathValue("id"))
	secret := strings.TrimSpace(r.Header.Get(joinPollSecretHeader))
	if secret == "" {
		writeJSONError(w, http.StatusUnauthorized, errJoinUnauthorized.Error())
		return
	}

	waitSec := 0
	if rawWait := strings.TrimSpace(r.URL.Query().Get("wait")); rawWait != "" {
		v, err := strconv.Atoi(rawWait)
		if err != nil || v < 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid wait seconds")
			return
		}
		if v > 30 {
			v = 30
		}
		waitSec = v
	}

	snap, notify, err := a.joinBroker.getForDevice(id, secret)
	if err != nil {
		if errors.Is(err, errJoinUnauthorized) {
			writeJSONError(w, http.StatusUnauthorized, err.Error())
			return
		}
		handleStoreError(w, err)
		return
	}

	if snap.status == JoinStatusPending && waitSec > 0 && notify != nil {
		waitDur := time.Duration(waitSec) * time.Second
		if rem := time.Until(snap.expiresAt); rem > 0 && rem < waitDur {
			waitDur = rem + 10*time.Millisecond
		}
		timer := time.NewTimer(waitDur)
		defer timer.Stop()
		select {
		case <-r.Context().Done():
			return
		case <-notify:
		case <-timer.C:
		}
		snap, _, err = a.joinBroker.getForDevice(id, secret)
		if err != nil {
			if errors.Is(err, errJoinUnauthorized) {
				writeJSONError(w, http.StatusUnauthorized, err.Error())
				return
			}
			handleStoreError(w, err)
			return
		}
	}

	writeJSON(w, http.StatusOK, deviceJoinResponse(snap))
}

// POST /api/join-requests/{id}/ack (device confirms profile saved and/or room verified; wipes raw token from RAM)
func (a *api) handleAckJoinRequest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Piin-Version", ServerVersion)

	id := strings.TrimSpace(r.PathValue("id"))
	secret := strings.TrimSpace(r.Header.Get(joinPollSecretHeader))
	if secret == "" {
		writeJSONError(w, http.StatusUnauthorized, errJoinUnauthorized.Error())
		return
	}

	var req struct {
		Saved        *bool  `json:"saved"`
		VerifiedRoom string `json:"verified_room"`
		CanPost      *bool  `json:"can_post"`
		VerifyError  string `json:"verify_error"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSONBody(r, &req, 4096); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	if req.Saved != nil && !*req.Saved {
		writeJSONError(w, http.StatusBadRequest, "saved must be true")
		return
	}

	verifiedRoom := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(req.VerifiedRoom, "#")))
	if verifiedRoom != "" && !ValidRoomName(verifiedRoom) {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid verified_room %q", req.VerifiedRoom))
		return
	}
	verifyErr := strings.TrimSpace(req.VerifyError)
	if len(verifyErr) > 256 {
		verifyErr = verifyErr[:256]
	}

	snap, err := a.joinBroker.ack(id, secret, verifiedRoom, req.CanPost, verifyErr)
	if err != nil {
		if errors.Is(err, errJoinUnauthorized) {
			writeJSONError(w, http.StatusUnauthorized, err.Error())
			return
		}
		handleStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, deviceJoinResponse(snap))
}

// DELETE /api/join-requests/{id} (device cancels pending request on Ctrl+C)
func (a *api) handleCancelJoinRequest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Piin-Version", ServerVersion)

	id := strings.TrimSpace(r.PathValue("id"))
	secret := strings.TrimSpace(r.Header.Get(joinPollSecretHeader))
	if secret == "" {
		writeJSONError(w, http.StatusUnauthorized, errJoinUnauthorized.Error())
		return
	}

	snap, err := a.joinBroker.cancel(id, secret)
	if err != nil {
		if errors.Is(err, errJoinUnauthorized) {
			writeJSONError(w, http.StatusUnauthorized, err.Error())
			return
		}
		handleStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, deviceJoinResponse(snap))
}

// GET /api/admin/join-requests (admin-only list enriched with duplicate-handle and room-existence hints)
func (a *api) handleAdminListJoinRequests(w http.ResponseWriter, _ *http.Request, _ *Principal) {
	writeJSON(w, http.StatusOK, a.adminJoinRequestsSnapshot())
}

type adminApproveJoinReq struct {
	Mode            string   `json:"mode"`
	Name            string   `json:"name"`
	Role            string   `json:"role"`
	Rooms           []string `json:"rooms"`
	Perms           []string `json:"perms"`
	DefaultRoom     string   `json:"default_room"`
	CreateRoom      bool     `json:"create_room"`
	ConfirmAdmin    bool     `json:"confirm_admin"`
	ReplaceExisting bool     `json:"replace_existing"`
}

// POST /api/admin/join-requests/{id}/approve (admin-only; explicit mode "existing" | "new", never replaces old devices)
func (a *api) handleAdminApproveJoinRequest(w http.ResponseWriter, r *http.Request, admin *Principal) {
	id := strings.TrimSpace(r.PathValue("id"))
	var req adminApproveJoinReq
	if err := decodeJSONBody(r, &req, 16*1024); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.ReplaceExisting {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": `replace_existing is removed; approve with mode "existing" to authorize another device, or manage devices/tokens in Members`,
			"code":  "disallowed_field",
		})
		return
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "existing" && mode != "new" {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": `mode must be "existing" or "new"`,
			"code":  "invalid_mode",
		})
		return
	}

	recSnap, err := a.joinBroker.beginApprove(id)
	if err != nil {
		handleStoreError(w, err)
		return
	}
	approved := false
	defer func() {
		if !approved {
			a.joinBroker.abortApprove(id)
		}
	}()

	tokenViews := a.auth.ListAdminTokens(nil)
	existing := make(map[string]AdminTokenView, len(tokenViews))
	for _, tv := range tokenViews {
		existing[tv.Name] = tv
	}

	defaultRoom := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(req.DefaultRoom, "#")))
	if defaultRoom != "" && !ValidRoomName(defaultRoom) {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": fmt.Sprintf("invalid default_room %q (expected <project>/<room>)", req.DefaultRoom),
			"code":  "invalid_input",
		})
		return
	}

	if mode == "existing" {
		approved = a.approveJoinExisting(w, id, recSnap, admin, req, existing, defaultRoom)
		return
	}
	approved = a.approveJoinNew(w, id, recSnap, admin, req, existing, defaultRoom)
}

func (a *api) approveJoinExisting(
	w http.ResponseWriter,
	id string,
	recSnap joinRecordSnapshot,
	admin *Principal,
	req adminApproveJoinReq,
	existing map[string]AdminTokenView,
	defaultRoom string,
) bool {
	if strings.TrimSpace(req.Role) != "" || len(req.Rooms) > 0 || len(req.Perms) > 0 || req.CreateRoom {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": `mode "existing" inherits the selected member's role and access; do not pass role, rooms, perms, or create_room`,
			"code":  "disallowed_field",
		})
		return false
	}
	name := strings.ToLower(strings.TrimSpace(req.Name))
	if name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": `name is required for mode "existing"`,
			"code":  "invalid_input",
		})
		return false
	}
	member, ok := existing[name]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{
			"error": fmt.Sprintf("member %q not found", name),
			"code":  "member_not_found",
		})
		return false
	}
	if member.HasPerm(PermAdmin) && !req.ConfirmAdmin {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": fmt.Sprintf("approving a device for admin member %q requires confirm_admin: true", name),
			"code":  "admin_confirmation_required",
		})
		return false
	}

	// Use the exact same active, non-archived, read-permitted room set as GET /api/admin/tokens.
	activeRooms, err := a.store.ActiveRoomNames()
	if err != nil {
		handleStoreError(w, err)
		return false
	}
	accessible := AccessibleActiveRooms(member.Principal, activeRooms)
	if defaultRoom != "" {
		if !a.store.RoomExists(defaultRoom) {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": fmt.Sprintf("room %q does not exist", defaultRoom),
				"code":  "room_not_found",
				"room":  defaultRoom,
			})
			return false
		}
		if !slices.Contains(accessible, defaultRoom) {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": fmt.Sprintf("member %q cannot access active room %q (missing read permission or room is archived)", name, defaultRoom),
				"code":  "room_not_accessible",
				"room":  defaultRoom,
			})
			return false
		}
	} else {
		if len(accessible) == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": fmt.Sprintf("member %q has no readable active rooms; grant an active room before approving a device", name),
				"code":  "room_not_accessible",
			})
			return false
		}
		if recSnap.requestedRoom != "" && slices.Contains(accessible, recSnap.requestedRoom) {
			defaultRoom = recSnap.requestedRoom
		} else {
			for _, rn := range accessible {
				if IsMainRoom(rn) {
					defaultRoom = rn
					break
				}
			}
			if defaultRoom == "" {
				defaultRoom = accessible[0]
			}
		}
	}

	// Re-verify member's permissions and read access to chosenRoom atomically inside the
	// single-writer tokens.json transaction to eliminate TOCTOU races during approval.
	chosenRoom := defaultRoom
	expectedRole := member.Role
	expectedRooms := slices.Clone(member.Rooms)
	expectedPerms := slices.Clone(member.Perms)
	principal, devSummary, rawTok, err := a.auth.AddDeviceToken(name, recSnap.deviceName, func(current Principal) error {
		if current.HasPerm(PermAdmin) && !req.ConfirmAdmin {
			return fmt.Errorf("%w: approving a device for admin member %q requires confirm_admin: true", ErrAdminConfirmRequired, name)
		}
		if current.Role != expectedRole || !slices.Equal(current.Rooms, expectedRooms) || !slices.Equal(current.Perms, expectedPerms) {
			return fmt.Errorf("%w: member %q permissions changed during approval; review and retry", ErrMemberChanged, name)
		}
		if !current.HasRoomPerm(chosenRoom, PermRead) {
			return fmt.Errorf("%w: member %q no longer has read access to %q", ErrRoomNotAccessible, name, chosenRoom)
		}
		return nil
	})
	if err != nil {
		switch {
		case errors.Is(err, ErrAdminConfirmRequired):
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error(), "code": "admin_confirmation_required"})
		case errors.Is(err, ErrMemberChanged):
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error(), "code": "member_changed"})
		case errors.Is(err, ErrRoomNotAccessible):
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "room_not_accessible", "room": chosenRoom})
		case errors.Is(err, ErrDeviceLimit):
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error(), "code": "device_limit_reached"})
		case errors.Is(err, ErrNotFound):
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error(), "code": "member_not_found"})
		default:
			handleStoreError(w, err)
		}
		return false
	}

	snap, err := a.joinBroker.completeApprove(id, "existing", admin.Name, principal, devSummary.ID, rawTok, defaultRoom)
	if err != nil {
		handleStoreError(w, err)
		return false
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"request": a.buildAdminJoinView(snap, nil, nil),
	})
	return true
}

func normalizeNewJoinGrants(rooms, perms []string) ([]string, []string, string) {
	if len(rooms) == 0 {
		return nil, nil, "rooms cannot be empty"
	}
	cleanRooms := make([]string, 0, len(rooms))
	for _, entry := range rooms {
		pat, readOnly, ok := ParseRoomGrant(entry)
		if !ok {
			return nil, nil, fmt.Sprintf("invalid room grant %q", entry)
		}
		norm := pat
		if readOnly {
			norm = pat + ":" + PermRead
		}
		if !slices.Contains(cleanRooms, norm) {
			cleanRooms = append(cleanRooms, norm)
		}
	}

	if len(perms) == 0 {
		return cleanRooms, []string{PermRead, PermPost, PermBoard}, ""
	}
	cleanPerms := make([]string, 0, len(perms))
	for _, perm := range perms {
		perm = strings.ToLower(strings.TrimSpace(perm))
		if !ValidPerm(perm) {
			return nil, nil, fmt.Sprintf("unknown perm %q (expected read|post|board|admin)", perm)
		}
		if !slices.Contains(cleanPerms, perm) {
			cleanPerms = append(cleanPerms, perm)
		}
	}
	return cleanRooms, cleanPerms, ""
}

// approveJoinNew creates a brand-new member whose first credential is this approved device (no manual primary token).
func (a *api) approveJoinNew(
	w http.ResponseWriter,
	id string,
	recSnap joinRecordSnapshot,
	admin *Principal,
	req adminApproveJoinReq,
	existing map[string]AdminTokenView,
	defaultRoom string,
) bool {
	name := strings.ToLower(strings.TrimSpace(req.Name))
	if name == "" {
		name = recSnap.requestedName
	}
	if !ValidPrincipalName(name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": fmt.Sprintf("invalid principal name %q (use lowercase letters, digits, -, _, .)", name),
			"code":  "invalid_input",
		})
		return false
	}

	role := strings.ToLower(strings.TrimSpace(req.Role))
	if role == "" {
		role = RoleAgent
	}
	if role != RoleAgent && role != RoleHuman {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": fmt.Sprintf("invalid role %q (expected agent | human)", role),
			"code":  "invalid_input",
		})
		return false
	}

	cleanRooms, cleanPerms, grantErr := normalizeNewJoinGrants(req.Rooms, req.Perms)
	if grantErr != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": grantErr,
			"code":  "invalid_input",
		})
		return false
	}

	if slices.Contains(cleanPerms, PermAdmin) && !req.ConfirmAdmin {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": fmt.Sprintf("creating admin member %q via device approval requires confirm_admin: true", name),
			"code":  "admin_confirmation_required",
		})
		return false
	}

	if _, conflict := existing[name]; conflict {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":          fmt.Sprintf("principal %q already exists; approve with mode \"existing\" or choose another name", name),
			"code":           "name_conflict",
			"suggested_name": suggestAvailablePrincipalName(name, existing),
		})
		return false
	}

	if defaultRoom != "" && !RoomMatchesPatterns(cleanRooms, defaultRoom) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": fmt.Sprintf("default_room %q is not covered by granted rooms", defaultRoom),
			"code":  "room_not_accessible",
			"room":  defaultRoom,
		})
		return false
	}

	var roomsToCreate []string
	addCreate := func(roomName string) {
		if !slices.Contains(roomsToCreate, roomName) {
			roomsToCreate = append(roomsToCreate, roomName)
		}
	}

	if defaultRoom != "" && !a.store.RoomExists(defaultRoom) {
		if !req.CreateRoom {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": fmt.Sprintf("room %q does not exist; choose an existing room or pass create_room: true", defaultRoom),
				"code":  "room_not_found",
				"room":  defaultRoom,
			})
			return false
		}
		addCreate(defaultRoom)
	}

	hasWildcardAll := false
	firstProjectWildcard := ""
	firstConcreteRoom := ""
	for _, entry := range cleanRooms {
		pat, _, ok := ParseRoomGrant(entry)
		if !ok {
			continue
		}
		if pat == "*" {
			hasWildcardAll = true
			continue
		}
		if strings.HasSuffix(pat, "/*") && firstProjectWildcard == "" {
			firstProjectWildcard = strings.TrimSuffix(pat, "/*")
			continue
		}
		if ValidRoomName(pat) {
			if firstConcreteRoom == "" {
				firstConcreteRoom = pat
			}
			if !a.store.RoomExists(pat) {
				if !req.CreateRoom {
					writeJSON(w, http.StatusBadRequest, map[string]any{
						"error": fmt.Sprintf("room %q does not exist; choose an existing room or pass create_room: true", pat),
						"code":  "room_not_found",
						"room":  pat,
					})
					return false
				}
				addCreate(pat)
			}
		}
	}

	if defaultRoom == "" {
		switch {
		case recSnap.requestedRoom != "" && RoomMatchesPatterns(cleanRooms, recSnap.requestedRoom) && a.store.RoomExists(recSnap.requestedRoom):
			defaultRoom = recSnap.requestedRoom
		case firstConcreteRoom != "":
			defaultRoom = firstConcreteRoom
		default:
			if matched, ok := a.store.FirstMatchingRoom(cleanRooms); ok {
				defaultRoom = matched
			} else if !hasWildcardAll {
				if !req.CreateRoom {
					writeJSON(w, http.StatusBadRequest, map[string]any{
						"error": "no existing room matches the granted rooms; choose an existing room or pass default_room with create_room: true",
						"code":  "room_not_found",
					})
					return false
				}
				if firstProjectWildcard != "" {
					cand := firstProjectWildcard + "/" + MainRoomSlug
					if ValidRoomName(cand) {
						defaultRoom = cand
						addCreate(cand)
					}
				}
			}
		}
	}

	for _, roomName := range roomsToCreate {
		if !admin.HasRoomPerm(roomName, PermAdmin) && !admin.HasRoomPerm(roomName, PermBoard) && !admin.HasRoomPerm(roomName, PermPost) {
			writeJSONError(w, http.StatusForbidden, fmt.Sprintf("admin cannot create room %q", roomName))
			return false
		}
	}

	principal, devSummary, rawTok, err := a.auth.CreateDeviceOnlyMember(name, role, cleanRooms, cleanPerms, recSnap.deviceName)
	if err != nil {
		handleStoreError(w, err)
		return false
	}

	for _, roomName := range roomsToCreate {
		if _, _, err := a.store.CreateRoom(admin, RoomUpsertInput{Name: roomName}); err != nil {
			handleStoreError(w, err)
			return false
		}
	}

	snap, err := a.joinBroker.completeApprove(id, "new", admin.Name, principal, devSummary.ID, rawTok, defaultRoom)
	if err != nil {
		handleStoreError(w, err)
		return false
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"request": a.buildAdminJoinView(snap, nil, nil),
	})
	return true
}

// POST /api/admin/join-requests/{id}/deny (admin-only; wakes waiting device immediately)
func (a *api) handleAdminDenyJoinRequest(w http.ResponseWriter, r *http.Request, admin *Principal) {
	id := strings.TrimSpace(r.PathValue("id"))
	var req struct {
		Reason string `json:"reason"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSONBody(r, &req, 4096); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	reason := strings.TrimSpace(req.Reason)
	if len(reason) > 256 {
		reason = reason[:256]
	}

	snap, err := a.joinBroker.deny(id, admin.Name, reason)
	if err != nil {
		handleStoreError(w, err)
		return
	}
	view := a.buildAdminJoinView(snap, nil, nil)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"request": view,
	})
}
