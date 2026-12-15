package main

import (
	"encoding/json"
	"github.com/piin-dev/piin/internal/piin"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestDirectJoinDeviceReuseAndLeave(t *testing.T) {
	dir := t.TempDir()
	for _, k := range []string{"PIIN_TOKEN", "PIIN_ROOM", "PIIN_URL", "PIIN_AS"} {
		t.Setenv(k, "")
	}
	profile := filepath.Join(dir, "client.json")
	t.Setenv("PIIN_PROFILES_PATH", profile)
	store, err := piin.OpenStore(piin.StoreOptions{DBPath: filepath.Join(dir, "db.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const primary = "example-client-for-test"
	auth, err := piin.NewStaticAuthenticator([]piin.TokenRecord{{Name: "tester", TokenSHA256: piin.HashToken(primary), Rooms: []string{"demo/*"}}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(piin.NewHTTPHandler(store, auth))
	defer srv.Close()
	var firstID string
	for i := 0; i < 2; i++ {
		if err := runJoin([]string{srv.URL, "--token", primary, "--as", "test", "--dir", dir}); err != nil {
			t.Fatal(err)
		}
		devices := auth.ListAdminTokens(nil)[0].Devices
		if len(devices) != 1 || devices[0].Method != "token_cli" || i > 0 && firstID != devices[0].ID {
			t.Fatal("repeated sign-in created extra device")
		}
		firstID = devices[0].ID
	}
	if err := runLeave([]string{"--dir", dir, "--as", "test"}); err != nil {
		t.Fatal(err)
	}
	if len(auth.ListAdminTokens(nil)[0].Devices) != 0 {
		t.Fatal("stale CLI sign-in after leave")
	}
	if _, ok := auth.Authenticate(primary); !ok {
		t.Fatal("manual credential changed")
	}
	legacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/me" || r.Method != "GET" {
			t.Error("legacy server received a device request")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"name": "tester", "rooms": []string{"demo/*"}})
	}))
	defer legacy.Close()
	if err := runJoin([]string{legacy.URL, "--token", primary, "--as", "test", "--dir", dir}); err != nil {
		t.Fatal(err)
	}
	if err := runLeave([]string{"--dir", dir, "--as", "test"}); err != nil {
		t.Fatal(err)
	}
}
