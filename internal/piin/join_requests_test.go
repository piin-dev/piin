package piin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type joinTestEnv struct {
	t          *testing.T
	store      *Store
	auth       *Authenticator
	api        *api
	srv        *httptest.Server
	tokensPath string
	ownerTok   string
	codexTok   string
	peerTok    string
}

func setupJoinTestEnv(t *testing.T) *joinTestEnv {
	t.Helper()
	dir := t.TempDir()
	store, err := OpenStore(StoreOptions{DBPath: filepath.Join(dir, "piin.db")})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ownerTok := "piin_owner_join_test_0001"
	codexTok := "piin_codex_join_test_0002"
	peerTok := "piin_peer_join_test_0003"
	tokensPath := filepath.Join(dir, "tokens.json")
	if err := WriteTokensAtomic(tokensPath, TokensFile{
		Tokens: []TokenRecord{
			{Name: "owner", Role: RoleHuman, TokenSHA256: HashToken(ownerTok), Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}},
			{Name: "codex", Role: RoleAgent, TokenSHA256: HashToken(codexTok), Rooms: []string{"piik/*"}, Perms: []string{PermRead, PermPost, PermBoard}},
			{Name: "peer", Role: RoleAgent, TokenSHA256: HashToken(peerTok), Rooms: []string{"piik/*"}, Perms: []string{PermRead, PermPost}},
		},
	}); err != nil {
		t.Fatalf("WriteTokensAtomic: %v", err)
	}
	auth, err := NewFileAuthenticator(tokensPath)
	if err != nil {
		t.Fatalf("NewFileAuthenticator: %v", err)
	}

	ownerP := &Principal{Name: "owner", Role: RoleHuman, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}}
	if _, _, err := store.CreateRoom(ownerP, RoomUpsertInput{Name: "piik/main"}); err != nil {
		t.Fatalf("CreateRoom piik/main: %v", err)
	}

	a, handler := newAPIHandler(store, auth, HTTPHandlerOptions{})
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	return &joinTestEnv{
		t:          t,
		store:      store,
		auth:       auth,
		api:        a,
		srv:        srv,
		tokensPath: tokensPath,
		ownerTok:   ownerTok,
		codexTok:   codexTok,
		peerTok:    peerTok,
	}
}

func (e *joinTestEnv) doJSON(method, path, bearer, pollSecret string, body any) (int, http.Header, []byte) {
	e.t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			e.t.Fatalf("marshal: %v", err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, e.srv.URL+path, r)
	if err != nil {
		e.t.Fatalf("NewRequest: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if pollSecret != "" {
		req.Header.Set(joinPollSecretHeader, pollSecret)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("HTTP %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, raw
}

func (e *joinTestEnv) createRequest(body map[string]any) (id, code, secret string) {
	e.t.Helper()
	st, _, raw := e.doJSON(http.MethodPost, "/api/join-requests", "", "", body)
	if st != http.StatusCreated {
		e.t.Fatalf("create join request failed: %d %s", st, raw)
	}
	var out struct {
		ID         string `json:"id"`
		Code       string `json:"code"`
		PollSecret string `json:"poll_secret"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		e.t.Fatalf("decode create: %v", err)
	}
	return out.ID, out.Code, out.PollSecret
}

func TestJoinRequestNewMemberDeviceOnlyLifecycleAndVerification(t *testing.T) {
	env := setupJoinTestEnv(t)

	// 1. Public creation returns 201, Cache-Control: no-store, unambiguous XXX-XXX code, and no enumeration.
	status, hdr, raw := env.doJSON(http.MethodPost, "/api/join-requests", "", "", map[string]any{
		"requested_name": "laptop-agent",
		"project":        "piik",
		"device_name":    "MacBook-Pro",
	})
	if status != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", status, raw)
	}
	if hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", hdr.Get("Cache-Control"))
	}
	var created struct {
		ID            string `json:"id"`
		Code          string `json:"code"`
		PollSecret    string `json:"poll_secret"`
		Status        string `json:"status"`
		RequestedRoom string `json:"requested_room"`
		ApproveURL    string `json:"approve_url"`
	}
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	if !strings.HasPrefix(created.ID, "jr_") || len(created.Code) != 7 || created.Code[3] != '-' || len(created.PollSecret) != 64 {
		t.Fatalf("unexpected created payload: %+v", created)
	}
	if created.Status != JoinStatusPending || created.RequestedRoom != "piik/main" || !strings.HasSuffix(created.ApproveURL, "/#join/"+created.Code) {
		t.Fatalf("unexpected created metadata: %+v", created)
	}

	// Missing or wrong poll secret must be rejected with 401.
	if st, _, _ := env.doJSON(http.MethodGet, "/api/join-requests/"+created.ID, "", "", nil); st != http.StatusUnauthorized {
		t.Fatalf("expected 401 without secret, got %d", st)
	}
	if st, _, _ := env.doJSON(http.MethodGet, "/api/join-requests/"+created.ID, "", "wrong-secret", nil); st != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong secret, got %d", st)
	}
	// Non-admin cannot view admin join requests.
	if st, _, _ := env.doJSON(http.MethodGet, "/api/admin/join-requests", env.peerTok, "", nil); st != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin list, got %d", st)
	}

	// Reject missing/invalid mode or deprecated replace_existing cleanly with stable error codes.
	if st, _, b := env.doJSON(http.MethodPost, "/api/admin/join-requests/"+created.ID+"/approve", env.ownerTok, "", map[string]any{
		"name": "laptop-agent", "rooms": []string{"piik/*"},
	}); st != http.StatusBadRequest || !strings.Contains(string(b), `"code":"invalid_mode"`) {
		t.Fatalf("expected 400 invalid_mode, got %d %s", st, b)
	}
	if st, _, b := env.doJSON(http.MethodPost, "/api/admin/join-requests/"+created.ID+"/approve", env.ownerTok, "", map[string]any{
		"mode": "new", "name": "laptop-agent", "rooms": []string{"piik/*"}, "replace_existing": true,
	}); st != http.StatusBadRequest || !strings.Contains(string(b), `"code":"disallowed_field"`) {
		t.Fatalf("expected 400 disallowed_field for replace_existing, got %d %s", st, b)
	}

	// 2. Start blocking long-poll (?wait=5) and approve as mode="new"; poller wakes immediately.
	type pollOut struct {
		status int
		hdr    http.Header
		raw    []byte
	}
	pollCh := make(chan pollOut, 1)
	go func() {
		st, h, b := env.doJSON(http.MethodGet, "/api/join-requests/"+created.ID+"?wait=5", "", created.PollSecret, nil)
		pollCh <- pollOut{status: st, hdr: h, raw: b}
	}()
	time.Sleep(40 * time.Millisecond)

	status, _, approveRaw := env.doJSON(http.MethodPost, "/api/admin/join-requests/"+created.ID+"/approve", env.ownerTok, "", map[string]any{
		"mode":         "new",
		"name":         "laptop-agent",
		"role":         RoleAgent,
		"rooms":        []string{"piik/*"},
		"perms":        []string{PermRead, PermPost, PermBoard},
		"default_room": "piik/main",
	})
	if status != http.StatusOK {
		t.Fatalf("approve failed: %d %s", status, approveRaw)
	}
	if strings.Contains(string(approveRaw), "piin_") || strings.Contains(string(approveRaw), created.PollSecret) {
		t.Fatalf("admin approve response must never expose raw token or poll_secret: %s", approveRaw)
	}
	if !strings.Contains(string(approveRaw), `"approved_mode":"new"`) || !strings.Contains(string(approveRaw), `"device_id":"dev_`) {
		t.Fatalf("expected approved_mode=new and device_id in approve response: %s", approveRaw)
	}

	var firstPoll pollOut
	select {
	case firstPoll = <-pollCh:
	case <-time.After(2 * time.Second):
		t.Fatal("long-poll did not wake up after admin approval")
	}
	if firstPoll.status != http.StatusOK || firstPoll.hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected poll result: %d cc=%q body=%s", firstPoll.status, firstPoll.hdr.Get("Cache-Control"), firstPoll.raw)
	}
	var pollData struct {
		Status         string     `json:"status"`
		Token          string     `json:"token"`
		Principal      *Principal `json:"principal"`
		DefaultRoom    string     `json:"default_room"`
		ClaimExpiresAt string     `json:"claim_expires_at"`
	}
	_ = json.Unmarshal(firstPoll.raw, &pollData)
	if pollData.Status != JoinStatusApproved || !strings.HasPrefix(pollData.Token, "piin_") || pollData.Principal == nil || pollData.Principal.Name != "laptop-agent" || pollData.DefaultRoom != "piik/main" || pollData.ClaimExpiresAt == "" {
		t.Fatalf("unexpected approved poll payload: %+v", pollData)
	}

	// Verify new member is device-only (has_primary_token=false, 1 device registered, no plaintext token on disk).
	_, _, tokListRaw := env.doJSON(http.MethodGet, "/api/admin/tokens", env.ownerTok, "", nil)
	var tokList struct {
		Tokens []AdminTokenView `json:"tokens"`
	}
	_ = json.Unmarshal(tokListRaw, &tokList)
	var laptopView *AdminTokenView
	for i := range tokList.Tokens {
		if tokList.Tokens[i].Name == "laptop-agent" {
			laptopView = &tokList.Tokens[i]
		}
	}
	if laptopView == nil || laptopView.HasPrimaryToken || len(laptopView.Devices) != 1 || laptopView.Devices[0].Label != "MacBook-Pro" {
		t.Fatalf("expected device-only new member with 1 device, got %+v", laptopView)
	}
	if !slices.Equal(laptopView.AccessibleRooms, []string{"piik/main"}) {
		t.Fatalf("expected accessible_rooms=[piik/main], got %v", laptopView.AccessibleRooms)
	}
	diskTokens, err := os.ReadFile(env.tokensPath)
	if err != nil {
		t.Fatalf("read tokens.json: %v", err)
	}
	if strings.Contains(string(diskTokens), pollData.Token) || !strings.Contains(string(diskTokens), HashToken(pollData.Token)) {
		t.Fatalf("tokens.json must store only SHA-256 hash, never raw token")
	}

	// 3. Post-approval disconnect retry within 2m grace returns the SAME token idempotently.
	stRetry, _, retryRaw := env.doJSON(http.MethodGet, "/api/join-requests/"+created.ID, "", created.PollSecret, nil)
	if stRetry != http.StatusOK || !strings.Contains(string(retryRaw), pollData.Token) {
		t.Fatalf("expected idempotent token retrieval before /ack, got %d %s", stRetry, retryRaw)
	}

	// 4. Stage 1 /ack (saved only): transitions to "claimed" and wipes rawToken from RAM immediately.
	stAck1, _, ack1Raw := env.doJSON(http.MethodPost, "/api/join-requests/"+created.ID+"/ack", "", created.PollSecret, map[string]any{"saved": true})
	if stAck1 != http.StatusOK || strings.Contains(string(ack1Raw), pollData.Token) || !strings.Contains(string(ack1Raw), `"status":"claimed"`) {
		t.Fatalf("ack1 failed: %d %s", stAck1, ack1Raw)
	}
	env.api.joinBroker.mu.Lock()
	ramToken := env.api.joinBroker.records[created.ID].rawToken
	env.api.joinBroker.mu.Unlock()
	if ramToken != "" {
		t.Fatalf("expected rawToken scrubbed from RAM on /ack")
	}

	// 5. Device verifies access non-destructively (advance=false), sends Stage 2 /ack -> verified, retry stays verified.
	stMsg, _, msgRaw := env.doJSON(http.MethodGet, "/api/rooms/piik/main/messages?latest=1&limit=1&advance=false", pollData.Token, "", nil)
	if stMsg != http.StatusOK || !strings.Contains(string(msgRaw), `"can_post":true`) {
		t.Fatalf("expected new device token to read piik/main with can_post=true, got %d %s", stMsg, msgRaw)
	}
	stAck2, _, ack2Raw := env.doJSON(http.MethodPost, "/api/join-requests/"+created.ID+"/ack", "", created.PollSecret, map[string]any{
		"saved": true, "verified_room": "piik/main", "can_post": true,
	})
	if stAck2 != http.StatusOK || !strings.Contains(string(ack2Raw), `"status":"verified"`) {
		t.Fatalf("ack2 failed: %d %s", stAck2, ack2Raw)
	}
	stAck3, _, ack3Raw := env.doJSON(http.MethodPost, "/api/join-requests/"+created.ID+"/ack", "", created.PollSecret, map[string]any{"saved": true})
	if stAck3 != http.StatusOK || !strings.Contains(string(ack3Raw), `"status":"verified"`) {
		t.Fatalf("idempotent /ack retry altered verified state: %d %s", stAck3, ack3Raw)
	}
}

func TestJoinRequestExistingMemberMultiDeviceGuardsAndAdminConfirm(t *testing.T) {
	env := setupJoinTestEnv(t)

	// Add an archived room under piik/* AND a room outside codex's ACL (other/main) AND a post-only member without PermRead.
	ownerP := &Principal{Name: "owner", Role: RoleHuman, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}}
	if _, _, err := env.store.CreateRoom(ownerP, RoomUpsertInput{Name: "other/main"}); err != nil {
		t.Fatalf("CreateRoom other/main: %v", err)
	}
	if _, _, err := env.store.CreateRoom(ownerP, RoomUpsertInput{Name: "piik/archived"}); err != nil {
		t.Fatalf("CreateRoom piik/archived: %v", err)
	}
	if _, err := env.store.CloseRoom(ownerP, "piik/archived", "", ""); err != nil {
		t.Fatalf("CloseRoom piik/archived: %v", err)
	}
	if _, _, err := env.auth.CreateToken("write-only", RoleAgent, []string{"piik/*"}, []string{PermPost}, false); err != nil {
		t.Fatalf("CreateToken write-only: %v", err)
	}
	if _, _, err := env.auth.CreateToken("ghost-scope", RoleAgent, []string{"emptyproj/*"}, []string{PermRead, PermPost}, false); err != nil {
		t.Fatalf("CreateToken ghost-scope: %v", err)
	}

	// Subscribe codex's primary token to prove existing primary stays online with zero Reset!
	codexP, ok := env.auth.Authenticate(env.codexTok)
	if !ok {
		t.Fatal("authenticate codex primary failed")
	}
	primarySub := env.store.Subscribe(codexP, []string{"piik/*"}, true, false)
	defer primarySub.Cancel()

	// Create two requests from the same device label ("MacBook-Pro") to verify duplicate device labels work cleanly.
	id1, _, sec1 := env.createRequest(map[string]any{"requested_name": "codex", "project": "piik", "device_name": "MacBook-Pro"})

	// Guard checks on mode="existing":
	// 1) Must explicitly specify name (never silently default to requested_name).
	if st, _, b := env.doJSON(http.MethodPost, "/api/admin/join-requests/"+id1+"/approve", env.ownerTok, "", map[string]any{
		"mode": "existing",
	}); st != http.StatusBadRequest || !strings.Contains(string(b), `"code":"invalid_input"`) {
		t.Fatalf("expected 400 when mode=existing omits name, got %d %s", st, b)
	}
	// 2) Forbids role, rooms, perms, or create_room.
	for _, bad := range []map[string]any{
		{"mode": "existing", "name": "codex", "role": "agent"},
		{"mode": "existing", "name": "codex", "rooms": []string{"piik/*"}},
		{"mode": "existing", "name": "codex", "perms": []string{"read"}},
		{"mode": "existing", "name": "codex", "create_room": true},
	} {
		if st, _, b := env.doJSON(http.MethodPost, "/api/admin/join-requests/"+id1+"/approve", env.ownerTok, "", bad); st != http.StatusBadRequest || !strings.Contains(string(b), `"code":"disallowed_field"`) {
			t.Fatalf("expected 400 disallowed_field for %v, got %d %s", bad, st, b)
		}
	}
	// 3) Unknown member returns 404 member_not_found.
	if st, _, b := env.doJSON(http.MethodPost, "/api/admin/join-requests/"+id1+"/approve", env.ownerTok, "", map[string]any{
		"mode": "existing", "name": "nobody",
	}); st != http.StatusNotFound || !strings.Contains(string(b), `"code":"member_not_found"`) {
		t.Fatalf("expected 404 member_not_found, got %d %s", st, b)
	}
	// 4) Nonexistent default_room returns 400 room_not_found.
	if st, _, b := env.doJSON(http.MethodPost, "/api/admin/join-requests/"+id1+"/approve", env.ownerTok, "", map[string]any{
		"mode": "existing", "name": "codex", "default_room": "piik/nope",
	}); st != http.StatusBadRequest || !strings.Contains(string(b), `"code":"room_not_found"`) {
		t.Fatalf("expected 400 room_not_found, got %d %s", st, b)
	}
	// 5) Existing room outside member ACL OR archived room returns 400 room_not_accessible.
	if st, _, b := env.doJSON(http.MethodPost, "/api/admin/join-requests/"+id1+"/approve", env.ownerTok, "", map[string]any{
		"mode": "existing", "name": "codex", "default_room": "other/main",
	}); st != http.StatusBadRequest || !strings.Contains(string(b), `"code":"room_not_accessible"`) {
		t.Fatalf("expected 400 room_not_accessible for other/main, got %d %s", st, b)
	}
	if st, _, b := env.doJSON(http.MethodPost, "/api/admin/join-requests/"+id1+"/approve", env.ownerTok, "", map[string]any{
		"mode": "existing", "name": "codex", "default_room": "piik/archived",
	}); st != http.StatusBadRequest || !strings.Contains(string(b), `"code":"room_not_accessible"`) {
		t.Fatalf("expected 400 room_not_accessible for archived room, got %d %s", st, b)
	}
	// 5b) Members with zero readable active rooms (missing PermRead OR no active rooms in scope) must NOT be issued devices!
	for _, mName := range []string{"write-only", "ghost-scope"} {
		if st, _, b := env.doJSON(http.MethodPost, "/api/admin/join-requests/"+id1+"/approve", env.ownerTok, "", map[string]any{
			"mode": "existing", "name": mName,
		}); st != http.StatusBadRequest || !strings.Contains(string(b), `"code":"room_not_accessible"`) {
			t.Fatalf("expected 400 room_not_accessible for %s with no readable active rooms, got %d %s", mName, st, b)
		}
	}
	// Verify GET /api/admin/tokens reports empty accessible_rooms for write-only (PermRead required, matching approve).
	_, _, checkTokRaw := env.doJSON(http.MethodGet, "/api/admin/tokens", env.ownerTok, "", nil)
	var checkToks struct{ Tokens []AdminTokenView `json:"tokens"` }
	_ = json.Unmarshal(checkTokRaw, &checkToks)
	for _, tv := range checkToks.Tokens {
		if tv.Name == "write-only" && (len(tv.AccessibleRooms) != 0 || len(tv.Devices) != 0) {
			t.Fatalf("write-only must have empty accessible_rooms and 0 devices issued, got %+v", tv)
		}
		if tv.Name == "ghost-scope" && (len(tv.AccessibleRooms) != 0 || len(tv.Devices) != 0) {
			t.Fatalf("ghost-scope must have empty accessible_rooms and 0 devices issued, got %+v", tv)
		}
	}
	// 5c) Atomic TOCTOU verify callback inside AddDeviceToken rejects concurrent member permission changes cleanly.
	if _, _, _, err := env.auth.AddDeviceToken("codex", "Race-Box", func(current Principal) error {
		return ErrMemberChanged
	}); err != ErrMemberChanged {
		t.Fatalf("expected AddDeviceToken verify callback to abort write on member change, got %v", err)
	}
	// 6) mode="new" with existing handle returns 409 name_conflict + suggested_name="codex-2".
	if st, _, b := env.doJSON(http.MethodPost, "/api/admin/join-requests/"+id1+"/approve", env.ownerTok, "", map[string]any{
		"mode": "new", "name": "codex", "rooms": []string{"piik/*"}, "default_room": "piik/main",
	}); st != http.StatusConflict || !strings.Contains(string(b), `"code":"name_conflict"`) || !strings.Contains(string(b), `"codex-2"`) {
		t.Fatalf("expected 409 name_conflict, got %d %s", st, b)
	}

	// Approve Device 1 for existing member codex.
	st, _, app1Raw := env.doJSON(http.MethodPost, "/api/admin/join-requests/"+id1+"/approve", env.ownerTok, "", map[string]any{
		"mode": "existing", "name": "codex", "default_room": "piik/main",
	})
	if st != http.StatusOK || !strings.Contains(string(app1Raw), `"approved_mode":"existing"`) {
		t.Fatalf("approve existing codex dev1 failed: %d %s", st, app1Raw)
	}
	_, _, poll1Raw := env.doJSON(http.MethodGet, "/api/join-requests/"+id1, "", sec1, nil)
	var poll1 struct{ Token string `json:"token"` }
	_ = json.Unmarshal(poll1Raw, &poll1)
	if !strings.HasPrefix(poll1.Token, "piin_") || poll1.Token == env.codexTok {
		t.Fatalf("expected fresh device token distinct from primary: %s", poll1Raw)
	}
	// Primary subscriber MUST NOT be reset and primary token MUST still authenticate!
	select {
	case <-primarySub.Reset:
		t.Fatal("existing primary subscriber must stay online when adding a new device")
	case <-time.After(50 * time.Millisecond):
	}
	if stMe, _, _ := env.doJSON(http.MethodGet, "/api/me", env.codexTok, "", nil); stMe != http.StatusOK {
		t.Fatalf("codex primary token broke after adding device: %d", stMe)
	}
	if stMe, _, _ := env.doJSON(http.MethodGet, "/api/me", poll1.Token, "", nil); stMe != http.StatusOK {
		t.Fatalf("codex device 1 token failed auth: %d", stMe)
	}

	// Duplicate device label on same member ("MacBook-Pro" again) creates a distinct second device ID & token.
	id2, _, sec2 := env.createRequest(map[string]any{"requested_name": "codex", "project": "piik", "device_name": "MacBook-Pro"})
	st, _, _ = env.doJSON(http.MethodPost, "/api/admin/join-requests/"+id2+"/approve", env.ownerTok, "", map[string]any{
		"mode": "existing", "name": "codex", "default_room": "piik/main",
	})
	if st != http.StatusOK {
		t.Fatalf("approve duplicate device label failed: %d", st)
	}
	_, _, poll2Raw := env.doJSON(http.MethodGet, "/api/join-requests/"+id2, "", sec2, nil)
	var poll2 struct{ Token string `json:"token"` }
	_ = json.Unmarshal(poll2Raw, &poll2)
	if poll2.Token == "" || poll2.Token == poll1.Token {
		t.Fatalf("expected distinct token for second device")
	}

	// Admin member approval requires confirm_admin: true!
	idAdmin, _, secAdmin := env.createRequest(map[string]any{"requested_name": "owner", "device_name": "Admin-Laptop"})
	if st, _, b := env.doJSON(http.MethodPost, "/api/admin/join-requests/"+idAdmin+"/approve", env.ownerTok, "", map[string]any{
		"mode": "existing", "name": "owner",
	}); st != http.StatusConflict || !strings.Contains(string(b), `"code":"admin_confirmation_required"`) {
		t.Fatalf("expected 409 admin_confirmation_required without confirm_admin, got %d %s", st, b)
	}
	st, _, appAdminRaw := env.doJSON(http.MethodPost, "/api/admin/join-requests/"+idAdmin+"/approve", env.ownerTok, "", map[string]any{
		"mode": "existing", "name": "owner", "confirm_admin": true,
	})
	if st != http.StatusOK {
		t.Fatalf("expected confirm_admin=true approve to succeed, got %d %s", st, appAdminRaw)
	}
	var appAdmin struct {
		Request AdminJoinRequest `json:"request"`
	}
	_ = json.Unmarshal(appAdminRaw, &appAdmin)
	_, _, pollAdminRaw := env.doJSON(http.MethodGet, "/api/join-requests/"+idAdmin, "", secAdmin, nil)
	var pollAdmin struct{ Token string `json:"token"` }
	_ = json.Unmarshal(pollAdminRaw, &pollAdmin)

	// New admin device cannot revoke itself via DELETE /devices/{own_device_id}.
	if st, _, b := env.doJSON(http.MethodDelete, "/api/admin/tokens/owner/devices/"+appAdmin.Request.DeviceID, pollAdmin.Token, "", nil); st != http.StatusBadRequest || !strings.Contains(string(b), `"code":"cannot_revoke_current_device"`) {
		t.Fatalf("expected 400 cannot_revoke_current_device, got %d %s", st, b)
	}
	// Primary owner CAN revoke that device, and primary owner stays unaffected.
	if st, _, b := env.doJSON(http.MethodDelete, "/api/admin/tokens/owner/devices/"+appAdmin.Request.DeviceID, env.ownerTok, "", nil); st != http.StatusOK {
		t.Fatalf("expected primary owner to revoke admin device, got %d %s", st, b)
	}
	if st, _, _ := env.doJSON(http.MethodGet, "/api/me", pollAdmin.Token, "", nil); st != http.StatusUnauthorized {
		t.Fatalf("revoked admin device token must return 401, got %d", st)
	}
	if st, _, _ := env.doJSON(http.MethodGet, "/api/me", env.ownerTok, "", nil); st != http.StatusOK {
		t.Fatalf("primary owner token must remain valid, got %d", st)
	}

	// Enforce MaxDevicesPerPrincipal = 16 cleanly.
	env.api.joinBroker.mu.Lock()
	env.api.joinBroker.rateMaxPerIP = 100
	env.api.joinBroker.maxActive = 100
	env.api.joinBroker.mu.Unlock()
	for i := 0; i < MaxDevicesPerPrincipal-2; i++ {
		reqID, _, _ := env.createRequest(map[string]any{"requested_name": "codex", "device_name": "Extra-Dev"})
		st, _, b := env.doJSON(http.MethodPost, "/api/admin/join-requests/"+reqID+"/approve", env.ownerTok, "", map[string]any{
			"mode": "existing", "name": "codex",
		})
		if st != http.StatusOK {
			t.Fatalf("device %d approve failed: %d %s", i+3, st, b)
		}
	}
	reqOver, _, _ := env.createRequest(map[string]any{"requested_name": "codex", "device_name": "Dev-17"})
	if st, _, b := env.doJSON(http.MethodPost, "/api/admin/join-requests/"+reqOver+"/approve", env.ownerTok, "", map[string]any{
		"mode": "existing", "name": "codex",
	}); st != http.StatusConflict || !strings.Contains(string(b), `"code":"device_limit_reached"`) {
		t.Fatalf("expected 409 device_limit_reached on 17th device, got %d %s", st, b)
	}
}

func TestJoinRequestNoSilentRoomCreationOnTypos(t *testing.T) {
	env := setupJoinTestEnv(t)

	reqID, _, _ := env.createRequest(map[string]any{"requested_name": "typo-bot", "room": "typoproj/main"})

	// Admin list reports requested_room_exists=false.
	_, _, listRaw := env.doJSON(http.MethodGet, "/api/admin/join-requests", env.ownerTok, "", nil)
	var listRes JoinRequestsPayload
	_ = json.Unmarshal(listRaw, &listRes)
	if len(listRes.Requests) != 1 || listRes.Requests[0].RequestedRoomExists == nil || *listRes.Requests[0].RequestedRoomExists {
		t.Fatalf("expected requested_room_exists=false, got %+v", listRes.Requests)
	}

	// Approve mode="new" without create_room=true must fail with 400 room_not_found and NOT create room or member.
	st, _, errRaw := env.doJSON(http.MethodPost, "/api/admin/join-requests/"+reqID+"/approve", env.ownerTok, "", map[string]any{
		"mode":         "new",
		"name":         "typo-bot",
		"rooms":        []string{"typoproj/*"},
		"default_room": "typoproj/main",
	})
	if st != http.StatusBadRequest || !strings.Contains(string(errRaw), `"code":"room_not_found"`) {
		t.Fatalf("expected 400 room_not_found, got %d %s", st, errRaw)
	}
	if env.store.RoomExists("typoproj/main") {
		t.Fatalf("typoproj/main must NOT be silently created")
	}

	// Default room outside granted rooms must be rejected with room_not_accessible.
	st, _, errRaw = env.doJSON(http.MethodPost, "/api/admin/join-requests/"+reqID+"/approve", env.ownerTok, "", map[string]any{
		"mode":         "new",
		"name":         "typo-bot",
		"rooms":        []string{"piik/*"},
		"default_room": "boa/main",
	})
	if st != http.StatusBadRequest || !strings.Contains(string(errRaw), `"code":"room_not_accessible"`) {
		t.Fatalf("expected 400 room_not_accessible, got %d %s", st, errRaw)
	}

	// Explicit create_room=true creates typoproj/main and succeeds.
	st, _, okRaw := env.doJSON(http.MethodPost, "/api/admin/join-requests/"+reqID+"/approve", env.ownerTok, "", map[string]any{
		"mode":         "new",
		"name":         "typo-bot",
		"rooms":        []string{"typoproj/*"},
		"default_room": "typoproj/main",
		"create_room":  true,
	})
	if st != http.StatusOK {
		t.Fatalf("expected explicit create_room=true approve to succeed, got %d %s", st, okRaw)
	}
	if !env.store.RoomExists("typoproj/main") {
		t.Fatalf("expected typoproj/main to exist after explicit create_room=true")
	}
}

func TestJoinRequestDenyCancelExpiryAndClaimGraceHonesty(t *testing.T) {
	env := setupJoinTestEnv(t)

	// 1. Admin deny wakes long-poll immediately.
	jr1ID, _, jr1Sec := env.createRequest(map[string]any{"requested_name": "deny-me"})
	denyCh := make(chan []byte, 1)
	go func() {
		_, _, b := env.doJSON(http.MethodGet, "/api/join-requests/"+jr1ID+"?wait=5", "", jr1Sec, nil)
		denyCh <- b
	}()
	time.Sleep(30 * time.Millisecond)

	st, _, _ := env.doJSON(http.MethodPost, "/api/admin/join-requests/"+jr1ID+"/deny", env.ownerTok, "", map[string]any{"reason": "not recognized"})
	if st != http.StatusOK {
		t.Fatalf("deny failed: %d", st)
	}
	select {
	case b := <-denyCh:
		if !strings.Contains(string(b), `"status":"denied"`) || !strings.Contains(string(b), "not recognized") {
			t.Fatalf("unexpected deny poll payload: %s", b)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("poll did not wake on deny")
	}
	if st2, _, _ := env.doJSON(http.MethodPost, "/api/admin/join-requests/"+jr1ID+"/approve", env.ownerTok, "", map[string]any{
		"mode": "new", "name": "deny-me", "rooms": []string{"piik/*"}, "default_room": "piik/main",
	}); st2 != http.StatusConflict {
		t.Fatalf("expected 409 approving denied request, got %d", st2)
	}

	// 2. Device DELETE cancels pending request.
	jr2ID, _, jr2Sec := env.createRequest(map[string]any{"requested_name": "cancel-me"})
	if stDel, _, delRaw := env.doJSON(http.MethodDelete, "/api/join-requests/"+jr2ID, "", jr2Sec, nil); stDel != http.StatusOK || !strings.Contains(string(delRaw), `"status":"cancelled"`) {
		t.Fatalf("cancel failed: %d %s", stDel, delRaw)
	}

	// 3. Pending TTL expiry -> expired, approve returns 410 Gone.
	env.api.joinBroker.mu.Lock()
	env.api.joinBroker.pendingTTL = 80 * time.Millisecond
	env.api.joinBroker.claimGraceTTL = 80 * time.Millisecond
	env.api.joinBroker.mu.Unlock()

	jr3ID, _, jr3Sec := env.createRequest(map[string]any{"requested_name": "expire-me"})
	stExp, _, expRaw := env.doJSON(http.MethodGet, "/api/join-requests/"+jr3ID+"?wait=2", "", jr3Sec, nil)
	if stExp != http.StatusOK || !strings.Contains(string(expRaw), `"status":"expired"`) {
		t.Fatalf("expected expired status on TTL elapse, got %d %s", stExp, expRaw)
	}
	if stApp, _, _ := env.doJSON(http.MethodPost, "/api/admin/join-requests/"+jr3ID+"/approve", env.ownerTok, "", map[string]any{
		"mode": "new", "name": "expire-me", "rooms": []string{"piik/*"}, "default_room": "piik/main",
	}); stApp != http.StatusGone {
		t.Fatalf("expected 410 Gone approving expired request, got %d", stApp)
	}

	// 4. Claim-grace expiry honesty: wipes rawToken from RAM, sets status="unconfirmed" (NOT revoked!),
	// issued token remains valid, and a late /ack cleanly upgrades unconfirmed -> verified.
	env.api.joinBroker.mu.Lock()
	env.api.joinBroker.pendingTTL = 5 * time.Second
	env.api.joinBroker.claimGraceTTL = 80 * time.Millisecond
	env.api.joinBroker.mu.Unlock()

	jr4ID, _, jr4Sec := env.createRequest(map[string]any{"requested_name": "grace-agent"})
	if stApp, _, appRaw := env.doJSON(http.MethodPost, "/api/admin/join-requests/"+jr4ID+"/approve", env.ownerTok, "", map[string]any{
		"mode": "new", "name": "grace-agent", "rooms": []string{"piik/*"}, "default_room": "piik/main",
	}); stApp != http.StatusOK {
		t.Fatalf("approve grace-agent failed: %d %s", stApp, appRaw)
	}
	if stDelApp, _, _ := env.doJSON(http.MethodDelete, "/api/join-requests/"+jr4ID, "", jr4Sec, nil); stDelApp != http.StatusConflict {
		t.Fatalf("expected 409 cancelling approved request, got %d", stDelApp)
	}
	_, _, gotRaw := env.doJSON(http.MethodGet, "/api/join-requests/"+jr4ID, "", jr4Sec, nil)
	var gotTok struct{ Token string `json:"token"` }
	_ = json.Unmarshal(gotRaw, &gotTok)
	if !strings.HasPrefix(gotTok.Token, "piin_") {
		t.Fatalf("expected raw token before grace expiry, got %s", gotRaw)
	}

	time.Sleep(150 * time.Millisecond)

	stUnconf, _, unconfRaw := env.doJSON(http.MethodGet, "/api/join-requests/"+jr4ID, "", jr4Sec, nil)
	if stUnconf != http.StatusOK || !strings.Contains(string(unconfRaw), `"status":"unconfirmed"`) || strings.Contains(string(unconfRaw), gotTok.Token) {
		t.Fatalf("expected honest unconfirmed status without raw token, got %d %s", stUnconf, unconfRaw)
	}
	if stMe, _, _ := env.doJSON(http.MethodGet, "/api/me", gotTok.Token, "", nil); stMe != http.StatusOK {
		t.Fatalf("issued token must remain valid after claim-grace timeout, got %d", stMe)
	}
	canPostFalse := false
	stLate, _, lateRaw := env.doJSON(http.MethodPost, "/api/join-requests/"+jr4ID+"/ack", "", jr4Sec, map[string]any{
		"saved": true, "verified_room": "piik/main", "can_post": canPostFalse,
	})
	if stLate != http.StatusOK || !strings.Contains(string(lateRaw), `"status":"verified"`) || !strings.Contains(string(lateRaw), `"can_post":false`) {
		t.Fatalf("expected late /ack to heal unconfirmed -> verified, got %d %s", stLate, lateRaw)
	}
}

func TestJoinRequestAdminOnlySSEAndRateLimits(t *testing.T) {
	env := setupJoinTestEnv(t)

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	openSSE := func(tok string) *http.Response {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, env.srv.URL+"/api/events", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("open SSE failed: %v %v", err, resp)
		}
		return resp
	}

	adminResp := openSSE(env.ownerTok)
	defer adminResp.Body.Close()
	peerResp := openSSE(env.peerTok)
	defer peerResp.Body.Close()

	adminJoinCh := make(chan string, 4)
	peerJoinCh := make(chan string, 4)

	scanEvents := func(r io.Reader, out chan<- string) {
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "data:") && strings.Contains(line, `"type":"join_requests"`) {
				out <- line
			}
		}
	}
	go scanEvents(adminResp.Body, adminJoinCh)
	go scanEvents(peerResp.Body, peerJoinCh)

	select {
	case initLine := <-adminJoinCh:
		if !strings.Contains(initLine, `"pending_count":0`) {
			t.Fatalf("unexpected initial admin SSE join_requests: %s", initLine)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("admin SSE did not receive initial join_requests snapshot")
	}

	_, _, secret := env.createRequest(map[string]any{"requested_name": "sse-bot"})

	select {
	case evLine := <-adminJoinCh:
		if !strings.Contains(evLine, `"pending_count":1`) || !strings.Contains(evLine, "sse-bot") || strings.Contains(evLine, secret) {
			t.Fatalf("unexpected admin SSE event (or secret leaked): %s", evLine)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("admin SSE did not receive live join_requests event")
	}

	select {
	case leaked := <-peerJoinCh:
		t.Fatalf("non-admin SSE must NEVER receive join_requests events, got: %s", leaked)
	case <-time.After(150 * time.Millisecond):
	}

	env.api.joinBroker.mu.Lock()
	env.api.joinBroker.rateMaxPerIP = 2
	env.api.joinBroker.ipHits = make(map[string][]time.Time)
	env.api.joinBroker.mu.Unlock()

	if st, _, _ := env.doJSON(http.MethodPost, "/api/join-requests", "", "", map[string]any{"requested_name": "rl-1"}); st != http.StatusCreated {
		t.Fatalf("rl-1 expected 201, got %d", st)
	}
	if st, _, _ := env.doJSON(http.MethodPost, "/api/join-requests", "", "", map[string]any{"requested_name": "rl-2"}); st != http.StatusCreated {
		t.Fatalf("rl-2 expected 201, got %d", st)
	}
	if st, _, _ := env.doJSON(http.MethodPost, "/api/join-requests", "", "", map[string]any{"requested_name": "rl-3"}); st != http.StatusTooManyRequests {
		t.Fatalf("rl-3 expected 429 rate limit, got %d", st)
	}

	env.api.joinBroker.mu.Lock()
	env.api.joinBroker.rateMaxPerIP = 100
	env.api.joinBroker.maxActive = 3
	env.api.joinBroker.mu.Unlock()
	if st, _, _ := env.doJSON(http.MethodPost, "/api/join-requests", "", "", map[string]any{"requested_name": "cap-4"}); st != http.StatusTooManyRequests {
		t.Fatalf("cap-4 expected 429 active capacity full, got %d", st)
	}
}
