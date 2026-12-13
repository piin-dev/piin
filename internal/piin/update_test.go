package piin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsNewerVersion(t *testing.T) {
	cases := []struct {
		latest, current string
		want            bool
	}{
		{"0.2.2", "0.2.1", true},
		{"v0.3.0", "0.2.1", true},
		{"1.0.0", "0.9.9", true},
		{"0.2.1", "0.2.1-rc.1", true},
		{"0.2.1", "0.2.1", false},
		{"0.2.0", "0.2.1", false},
		{"0.2.1-rc.1", "0.2.1", false},
		{"not-semver", "0.2.1", false},
	}
	for _, tc := range cases {
		if got := IsNewerVersion(tc.latest, tc.current); got != tc.want {
			t.Errorf("IsNewerVersion(%q, %q) = %v, want %v", tc.latest, tc.current, got, tc.want)
		}
	}
}

func TestSelfUpdateVerifiesChecksumAndReplacesBinary(t *testing.T) {
	newPayload := []byte("fake-piin-binary-v0.9.0")
	sum := sha256.Sum256(newPayload)
	goodHex := hex.EncodeToString(sum[:])

	tampered := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			http.Redirect(w, r, "/releases/tag/v0.9.0", http.StatusFound)
		case "/releases/download/v0.9.0/checksums.txt":
			_, _ = w.Write([]byte(goodHex + "  piin_linux_amd64\n"))
		case "/releases/download/v0.9.0/piin_linux_amd64":
			if tampered {
				_, _ = w.Write([]byte("CORRUPTED"))
				return
			}
			_, _ = w.Write(newPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	exe := filepath.Join(t.TempDir(), "piin")
	if err := os.WriteFile(exe, []byte("old-binary-v0.2.1"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Check-only mode detects update without touching executable.
	var out bytes.Buffer
	info, avail, err := SelfUpdate(context.Background(), SelfUpdateOptions{
		CurrentVersion: "0.2.1",
		ReleasesBase:   srv.URL + "/releases",
		ExecutablePath: exe,
		GOOS:           "linux",
		GOARCH:         "amd64",
		Client:         srv.Client(),
		CheckOnly:      true,
		Out:            &out,
	})
	if err != nil || !avail || info.Latest != "0.9.0" {
		t.Fatalf("check-only failed: info=%+v avail=%v err=%v", info, avail, err)
	}

	// 2. Tampered download MUST fail SHA-256 verification and leave original binary untouched.
	tampered = true
	_, _, err = SelfUpdate(context.Background(), SelfUpdateOptions{
		CurrentVersion: "0.2.1",
		ReleasesBase:   srv.URL + "/releases",
		ExecutablePath: exe,
		GOOS:           "linux",
		GOARCH:         "amd64",
		Client:         srv.Client(),
		Out:            &out,
	})
	if err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("expected SHA-256 mismatch error, got: %v", err)
	}
	gotOld, _ := os.ReadFile(exe)
	if string(gotOld) != "old-binary-v0.2.1" {
		t.Fatalf("original binary was modified after checksum failure: %q", string(gotOld))
	}

	// 3. Valid download verifies SHA-256 and atomically replaces executable.
	tampered = false
	out.Reset()
	_, updated, err := SelfUpdate(context.Background(), SelfUpdateOptions{
		CurrentVersion: "0.2.1",
		ReleasesBase:   srv.URL + "/releases",
		ExecutablePath: exe,
		GOOS:           "linux",
		GOARCH:         "amd64",
		Client:         srv.Client(),
		Out:            &out,
	})
	if err != nil || !updated {
		t.Fatalf("valid self-update failed: updated=%v err=%v", updated, err)
	}
	gotNew, _ := os.ReadFile(exe)
	if string(gotNew) != string(newPayload) {
		t.Fatalf("expected updated binary %q, got %q", string(newPayload), string(gotNew))
	}
}

func TestUpdateInfoExposedOnlyToAdminsInAPIMe(t *testing.T) {
	relSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/releases/tag/v0.9.0", http.StatusFound)
	}))
	defer relSrv.Close()

	checker := NewUpdateChecker("0.2.1")
	checker.releasesBase = relSrv.URL + "/releases"
	checker.client = relSrv.Client()
	if info := checker.CheckOnce(context.Background()); info == nil || info.Latest != "0.9.0" {
		t.Fatalf("expected update info 0.9.0, got %+v", info)
	}

	dir := t.TempDir()
	store, err := OpenStore(StoreOptions{DBPath: filepath.Join(dir, "piin.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	auth, err := NewStaticAuthenticator([]TokenRecord{
		{Name: "owner", Role: RoleHuman, TokenSHA256: HashToken("owner-tok"), Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}},
		{Name: "claude", Role: RoleAgent, TokenSHA256: HashToken("agent-tok"), Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard}},
	})
	if err != nil {
		t.Fatal(err)
	}

	h := NewHTTPHandlerWithOptions(store, auth, HTTPHandlerOptions{UpdateChecker: checker})
	ts := httptest.NewServer(h)
	defer ts.Close()

	getMe := func(tok string) map[string]any {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/me", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var body map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return body
	}

	ownerBody := getMe("owner-tok")
	upd, ok := ownerBody["update"].(map[string]any)
	if !ok || upd["latest"] != "0.9.0" {
		t.Fatalf("expected admin /api/me to include update=0.9.0, got: %#v", ownerBody)
	}

	agentBody := getMe("agent-tok")
	if _, exists := agentBody["update"]; exists {
		t.Fatalf("non-admin /api/me must NOT expose update notice, got: %#v", agentBody)
	}
}
