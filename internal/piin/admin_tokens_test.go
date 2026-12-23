package piin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAdminTokensAPIAndRoomMembersACL(t *testing.T) {
	dir := t.TempDir()
	tokPath := filepath.Join(dir, "tokens.json")
	ownerTok := "piin_owner_secret_0123456789abcdef"
	botTok := "piin_bot_secret_0123456789abcdef"

	if err := WriteTokensAtomic(tokPath, TokensFile{Tokens: []TokenRecord{
		{Name: "owner", Role: RoleHuman, TokenSHA256: HashToken(ownerTok), Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}},
		{Name: "bot", Role: RoleAgent, TokenSHA256: HashToken(botTok), Rooms: []string{"support/feedback"}, Perms: []string{PermRead, PermPost}},
	}}); err != nil {
		t.Fatal(err)
	}

	auth, err := NewFileAuthenticator(tokPath)
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(StoreOptions{DBPath: filepath.Join(dir, "piin.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	owner := &Principal{Name: "owner", Role: RoleHuman, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}}
	_, _ = store.CreateOrUpdateRoom(owner, RoomUpsertInput{Name: "boa/main"})
	_, _ = store.CreateOrUpdateRoom(owner, RoomUpsertInput{Name: "support/feedback"})

	ts := httptest.NewServer(NewHTTPHandler(store, auth))
	defer ts.Close()

	doReq := func(method, path, tok string, body any) (*http.Response, map[string]any) {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, _ := http.NewRequest(method, ts.URL+path, rdr)
		req.Header.Set("Authorization", "Bearer "+tok)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp, out
	}

	// 1. Non-admin gets 403 on /api/admin/tokens.
	if resp, _ := doReq(http.MethodGet, "/api/admin/tokens", botTok, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin, got %d", resp.StatusCode)
	}

	// 2. Admin creates a scoped colleague token.
	resp, created := doReq(http.MethodPost, "/api/admin/tokens", ownerTok, map[string]any{
		"name":  "alice",
		"role":  "agent",
		"rooms": []string{"coop/*"},
		"perms": []string{"read", "post", "board"},
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create token status=%d body=%v", resp.StatusCode, created)
	}
	aliceTok, _ := created["token"].(string)
	if aliceTok == "" {
		t.Fatalf("expected plaintext token on create, got %v", created)
	}
	if resp, _ := doReq(http.MethodGet, "/api/me", aliceTok, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("expected newly created alice token to authenticate, got %d", resp.StatusCode)
	}

	// 3. Room members ACL isolation: #support/feedback must NOT expose alice (coop/*), only owner + bot.
	resp, fb := doReq(http.MethodGet, "/api/rooms/support/feedback/messages?latest=1", botTok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("read #support/feedback failed: %d", resp.StatusCode)
	}
	members, _ := fb["members"].([]any)
	if len(members) != 2 {
		t.Fatalf("expected 2 members in #support/feedback (owner, bot), got %v", members)
	}

	// 4. Edit alice's ACL without invalidating aliceTok.
	resp, updated := doReq(http.MethodPatch, "/api/admin/tokens/alice", ownerTok, map[string]any{
		"rooms": []string{"coop/*", "boa/main"},
		"perms": []string{"read", "post"},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch token status=%d body=%v", resp.StatusCode, updated)
	}
	if resp, _ := doReq(http.MethodGet, "/api/rooms/boa/main/messages?latest=1", aliceTok, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("expected alice to access #boa/main after ACL update without re-issuing token, got %d", resp.StatusCode)
	}
	resp, current := doReq(http.MethodGet, "/api/rooms", aliceTok, nil)
	perms, _ := current["my_perms"].([]any)
	if resp.StatusCode != http.StatusOK || !slices.Equal(perms, []any{"read", "post"}) {
		t.Fatalf("room refresh should return Alice's updated permissions, got %v", perms)
	}

	// 5. Lockout guard: cannot remove admin from the last admin (owner) or revoke self.
	if resp, _ := doReq(http.MethodPatch, "/api/admin/tokens/owner", ownerTok, map[string]any{"perms": []string{"read", "post"}}); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 removing last admin perm, got %d", resp.StatusCode)
	}
	if resp, _ := doReq(http.MethodDelete, "/api/admin/tokens/owner", ownerTok, nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 revoking self, got %d", resp.StatusCode)
	}

	// 6. Rotate alice's token: old aliceTok immediately fails, new token immediately works.
	resp, rotated := doReq(http.MethodPost, "/api/admin/tokens/alice/rotate", ownerTok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("rotate status=%d body=%v", resp.StatusCode, rotated)
	}
	aliceTok2, _ := rotated["token"].(string)
	if aliceTok2 == "" || aliceTok2 == aliceTok {
		t.Fatalf("expected fresh rotated token, got %q", aliceTok2)
	}
	if resp, _ := doReq(http.MethodGet, "/api/me", aliceTok, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected old token to fail immediately after rotate, got %d", resp.StatusCode)
	}
	if resp, _ := doReq(http.MethodGet, "/api/me", aliceTok2, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("expected rotated token to authenticate, got %d", resp.StatusCode)
	}

	// 7. Revoke alice: rotated token immediately fails.
	if resp, _ := doReq(http.MethodDelete, "/api/admin/tokens/alice", ownerTok, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("revoke alice failed: %d", resp.StatusCode)
	}
	if resp, _ := doReq(http.MethodGet, "/api/me", aliceTok2, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected revoked token to fail immediately, got %d", resp.StatusCode)
	}
}

func TestMultiDeviceCredentialsRotateIndependenceRevokeAndLegacyRoundTrip(t *testing.T) {
	dir := t.TempDir()
	tokPath := filepath.Join(dir, "tokens.json")
	ownerTok := "piin_owner_multi_dev_0001"
	codexPrimary := "piin_codex_multi_dev_0002"

	// Start with a strictly legacy tokens.json (no "devices" key anywhere).
	if err := WriteTokensAtomic(tokPath, TokensFile{Tokens: []TokenRecord{
		{Name: "owner", Role: RoleHuman, TokenSHA256: HashToken(ownerTok), Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}},
		{Name: "codex", Role: RoleAgent, TokenSHA256: HashToken(codexPrimary), Rooms: []string{"alpha/*"}, Perms: []string{PermRead, PermPost, PermBoard}},
	}}); err != nil {
		t.Fatal(err)
	}

	auth, err := NewFileAuthenticator(tokPath)
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(StoreOptions{DBPath: filepath.Join(dir, "piin.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	ownerP := &Principal{Name: "owner", Role: RoleHuman, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}}
	_, _ = store.CreateOrUpdateRoom(ownerP, RoomUpsertInput{Name: "alpha/main"})
	_, _ = store.CreateOrUpdateRoom(ownerP, RoomUpsertInput{Name: "alpha/old"})
	_, _ = store.CloseRoom(ownerP, "alpha/old", "", "")
	_, _ = store.CreateOrUpdateRoom(ownerP, RoomUpsertInput{Name: "beta/main"})

	ts := httptest.NewServer(NewHTTPHandler(store, auth))
	defer ts.Close()

	doReq := func(method, path, tok string, body any) (int, http.Header, []byte) {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, _ := http.NewRequest(method, ts.URL+path, rdr)
		req.Header.Set("Authorization", "Bearer "+tok)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		return resp.StatusCode, resp.Header, buf.Bytes()
	}

	// 1. Legacy round-trip: updating room grants on legacy records does NOT inject empty "devices" into tokens.json,
	//    and GET /api/admin/tokens + grant-room immediately return accurate active accessible_rooms.
	st, listHdr, listRaw := doReq(http.MethodGet, "/api/admin/tokens", ownerTok, nil)
	if st != http.StatusOK || listHdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("list tokens failed: %d cc=%q %s", st, listHdr.Get("Cache-Control"), listRaw)
	}
	var listRes struct {
		Tokens []AdminTokenView `json:"tokens"`
	}
	_ = json.Unmarshal(listRaw, &listRes)
	findView := func(views []AdminTokenView, name string) *AdminTokenView {
		for i := range views {
			if views[i].Name == name {
				return &views[i]
			}
		}
		return nil
	}
	codexV := findView(listRes.Tokens, "codex")
	if codexV == nil || !codexV.HasPrimaryToken || len(codexV.Devices) != 0 || !slices.Equal(codexV.AccessibleRooms, []string{"alpha/main"}) {
		t.Fatalf("unexpected initial codex admin view (archived alpha/old must be excluded): %+v", codexV)
	}

	// Grant beta/main:read and confirm grant-room response updates accessible_rooms immediately.
	st, _, grantRaw := doReq(http.MethodPost, "/api/admin/tokens/grant-room", ownerTok, map[string]any{
		"room": "beta/main", "mode": "read", "principals": []string{"codex"},
	})
	if st != http.StatusOK {
		t.Fatalf("grant-room failed: %d %s", st, grantRaw)
	}
	var grantRes struct {
		Tokens []AdminTokenView `json:"tokens"`
	}
	_ = json.Unmarshal(grantRaw, &grantRes)
	if cv := findView(grantRes.Tokens, "codex"); cv == nil || !slices.Equal(cv.AccessibleRooms, []string{"alpha/main", "beta/main"}) {
		t.Fatalf("expected updated accessible_rooms=[alpha/main beta/main], got %+v", cv)
	}
	rawDisk, _ := os.ReadFile(tokPath)
	if strings.Contains(string(rawDisk), `"devices"`) {
		t.Fatalf("legacy tokens without devices must stay clean on disk: %s", rawDisk)
	}

	// 2. Add two devices to codex and test independent manual rotation (rotate drops primary ONLY; devices stay online!).
	_, dev1, dev1Tok, err := auth.AddDeviceToken("codex", "Laptop-A", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, dev2, dev2Tok, err := auth.AddDeviceToken("codex", "Laptop-A", nil) // intentional duplicate label
	if err != nil {
		t.Fatal(err)
	}
	if dev1.ID == dev2.ID {
		t.Fatalf("duplicate device labels must receive distinct IDs")
	}

	pPrimary, _ := auth.Authenticate(codexPrimary)
	pDev1, _ := auth.Authenticate(dev1Tok)
	pDev2, _ := auth.Authenticate(dev2Tok)
	subPrimary := store.Subscribe(pPrimary, []string{"alpha/*"}, true, false)
	defer subPrimary.Cancel()
	subDev1 := store.Subscribe(pDev1, []string{"alpha/*"}, true, false)
	defer subDev1.Cancel()
	subDev2 := store.Subscribe(pDev2, []string{"alpha/*"}, true, false)
	defer subDev2.Cancel()

	// Rotate manual primary token: response must carry Cache-Control: no-store, old primary fails + primary subscriber resets; dev1 and dev2 stay 200 and connected!
	st, rotHdr, rotRaw := doReq(http.MethodPost, "/api/admin/tokens/codex/rotate", ownerTok, nil)
	if st != http.StatusOK || rotHdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("rotate failed or missing no-store: %d cc=%q %s", st, rotHdr.Get("Cache-Control"), rotRaw)
	}
	var rotRes struct {
		Token     string         `json:"token"`
		Principal AdminTokenView `json:"principal"`
	}
	_ = json.Unmarshal(rotRaw, &rotRes)
	if len(rotRes.Principal.Devices) != 2 || !rotRes.Principal.HasPrimaryToken {
		t.Fatalf("rotate must preserve both devices: %+v", rotRes.Principal)
	}
	select {
	case <-subPrimary.Reset:
	case <-time.After(time.Second):
		t.Fatal("primary subscriber should reset on manual rotate")
	}
	select {
	case <-subDev1.Reset:
		t.Fatal("device 1 subscriber must NOT reset on manual rotate")
	case <-subDev2.Reset:
		t.Fatal("device 2 subscriber must NOT reset on manual rotate")
	case <-time.After(60 * time.Millisecond):
	}
	if st, _, _ := doReq(http.MethodGet, "/api/me", codexPrimary, nil); st != http.StatusUnauthorized {
		t.Fatalf("old primary must return 401, got %d", st)
	}
	if st, _, _ := doReq(http.MethodGet, "/api/me", rotRes.Token, nil); st != http.StatusOK {
		t.Fatalf("new primary must return 200, got %d", st)
	}
	if st, _, _ := doReq(http.MethodGet, "/api/me", dev1Tok, nil); st != http.StatusOK {
		t.Fatalf("dev1 must remain valid after primary rotate, got %d", st)
	}
	if st, _, _ := doReq(http.MethodGet, "/api/me", dev2Tok, nil); st != http.StatusOK {
		t.Fatalf("dev2 must remain valid after primary rotate, got %d", st)
	}

	// 3. Single-device revoke drops ONLY dev1; dev2 and new primary stay unaffected!
	st, _, delDevRaw := doReq(http.MethodDelete, "/api/admin/tokens/codex/devices/"+dev1.ID, ownerTok, nil)
	if st != http.StatusOK {
		t.Fatalf("revoke dev1 failed: %d %s", st, delDevRaw)
	}
	select {
	case <-subDev1.Reset:
	case <-time.After(time.Second):
		t.Fatal("dev1 subscriber should reset when dev1 is revoked")
	}
	select {
	case <-subDev2.Reset:
		t.Fatal("dev2 subscriber must NOT reset when dev1 is revoked")
	case <-time.After(60 * time.Millisecond):
	}
	if st, _, _ := doReq(http.MethodGet, "/api/me", dev1Tok, nil); st != http.StatusUnauthorized {
		t.Fatalf("revoked dev1 must return 401, got %d", st)
	}
	if st, _, _ := doReq(http.MethodGet, "/api/me", dev2Tok, nil); st != http.StatusOK {
		t.Fatalf("dev2 must remain valid after dev1 revoke, got %d", st)
	}
	// Revoking unknown device returns 404 device_not_found.
	if st, _, b := doReq(http.MethodDelete, "/api/admin/tokens/codex/devices/dev_missing", ownerTok, nil); st != http.StatusNotFound || !strings.Contains(string(b), `"code":"device_not_found"`) {
		t.Fatalf("expected 404 device_not_found, got %d %s", st, b)
	}

	// 4. Device-only member: last_credential guard + downgrade recovery path (generate manual token -> revoke device -> legacy file!).
	_, soloDev, soloTok, err := auth.CreateDeviceOnlyMember("solo", RoleAgent, []string{"alpha/*"}, []string{PermRead, PermPost}, "Solo-Box")
	if err != nil {
		t.Fatal(err)
	}
	if st, _, b := doReq(http.MethodDelete, "/api/admin/tokens/solo/devices/"+soloDev.ID, ownerTok, nil); st != http.StatusConflict || !strings.Contains(string(b), `"code":"last_credential"`) {
		t.Fatalf("expected 409 last_credential removing sole device without primary token, got %d %s", st, b)
	}
	// Generate manual token via rotate (solo device stays valid!), then revoke solo device cleanly -> legacy compatible!
	st, soloRotHdr, soloRotRaw := doReq(http.MethodPost, "/api/admin/tokens/solo/rotate", ownerTok, nil)
	if st != http.StatusOK || soloRotHdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("solo rotate failed or missing no-store: %d cc=%q %s", st, soloRotHdr.Get("Cache-Control"), soloRotRaw)
	}
	var soloRot struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(soloRotRaw, &soloRot)
	if st, _, _ := doReq(http.MethodGet, "/api/me", soloTok, nil); st != http.StatusOK {
		t.Fatalf("solo device must remain valid after generating manual token, got %d", st)
	}
	if st, _, b := doReq(http.MethodDelete, "/api/admin/tokens/solo/devices/"+soloDev.ID, ownerTok, nil); st != http.StatusOK {
		t.Fatalf("expected solo device revoke to succeed once manual token exists, got %d %s", st, b)
	}
	if st, _, _ := doReq(http.MethodGet, "/api/me", soloTok, nil); st != http.StatusUnauthorized {
		t.Fatalf("revoked solo device must fail 401, got %d", st)
	}
	if st, _, _ := doReq(http.MethodGet, "/api/me", soloRot.Token, nil); st != http.StatusOK {
		t.Fatalf("generated solo manual token must work, got %d", st)
	}

	// 5. Whole-member revoke removes BOTH primary token and all remaining devices.
	if st, _, b := doReq(http.MethodDelete, "/api/admin/tokens/codex", ownerTok, nil); st != http.StatusOK {
		t.Fatalf("whole-member revoke codex failed: %d %s", st, b)
	}
	if st, _, _ := doReq(http.MethodGet, "/api/me", rotRes.Token, nil); st != http.StatusUnauthorized {
		t.Fatalf("codex primary must fail 401 after whole-member revoke, got %d", st)
	}
	if st, _, _ := doReq(http.MethodGet, "/api/me", dev2Tok, nil); st != http.StatusUnauthorized {
		t.Fatalf("codex dev2 must fail 401 after whole-member revoke, got %d", st)
	}
	// Verify tokens.json now has zero "devices" entries left (clean legacy downgrade state!).
	rawAfter, _ := os.ReadFile(tokPath)
	if strings.Contains(string(rawAfter), `"devices"`) {
		t.Fatalf("expected clean legacy-compatible tokens.json after revoking all devices: %s", rawAfter)
	}
}
