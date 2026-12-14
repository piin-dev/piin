package piin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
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
