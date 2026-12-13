package main

import (
	"bytes"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/piin-dev/piin/internal/piin"
)

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stdout = w
	runErr := fn()
	_ = w.Close()
	os.Stdout = orig
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()
	return buf.String(), runErr
}

func TestClientCLIDirectoryScopedProfilesAndEndToEndFlow(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "server-data")
	store, err := piin.OpenStore(piin.StoreOptions{DBPath: filepath.Join(dataDir, "piin.db")})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	piikTok := "piin_piik_cli_token_secret_123456"
	uavTok := "piin_uav_cli_token_secret_123456"
	tokensPath := filepath.Join(dataDir, "tokens.json")
	if err := piin.WriteTokensAtomic(tokensPath, piin.TokensFile{
		Tokens: []piin.TokenRecord{
			{Name: "piik-agent", Role: piin.RoleAgent, TokenSHA256: piin.HashToken(piikTok), Rooms: []string{"piik", "piik-*"}, Perms: []string{piin.PermRead, piin.PermPost, piin.PermBoard}},
			{Name: "uav-agent", Role: piin.RoleAgent, TokenSHA256: piin.HashToken(uavTok), Rooms: []string{"uav", "uav-*"}, Perms: []string{piin.PermRead, piin.PermPost, piin.PermBoard}},
		},
	}); err != nil {
		t.Fatalf("WriteTokensAtomic: %v", err)
	}
	auth, err := piin.NewFileAuthenticator(tokensPath)
	if err != nil {
		t.Fatalf("NewFileAuthenticator: %v", err)
	}

	ts := httptest.NewServer(piin.NewHTTPHandler(store, auth))
	defer ts.Close()

	profilesPath := filepath.Join(root, "profiles.json")
	t.Setenv("PIIN_PROFILES_PATH", profilesPath)

	// Create two distinct project directories (with a nested subdir under Piik).
	piikDir := filepath.Join(root, "repos", "Piik")
	piikSub := filepath.Join(piikDir, "apps", "web")
	uavDir := filepath.Join(root, "repos", "UAV")
	for _, d := range []string{piikSub, uavDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	// Bind each project directory with its own scoped token (verifying URL-before-flags order AND /mcp stripping!).
	if _, err := captureStdout(t, func() error {
		return runJoin([]string{ts.URL + "/mcp", "--token", piikTok, "--room", "piik", "--dir", piikDir})
	}); err != nil {
		t.Fatalf("join piik: %v", err)
	}
	if _, err := captureStdout(t, func() error {
		return runJoin([]string{ts.URL, "--token", uavTok, "--room", "uav", "--dir", uavDir})
	}); err != nil {
		t.Fatalf("join uav: %v", err)
	}

	origWD, _ := os.Getwd()
	defer func() { _ = os.Chdir(origWD) }()

	// Inside Piik/apps/web, CLI automatically resolves piik-agent without flags or env vars, and never prints raw token.
	if err := os.Chdir(piikSub); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	whoOut, err := captureStdout(t, func() error { return runWhoami(nil) })
	if err != nil {
		t.Fatalf("whoami in piikSub: %v", err)
	}
	if !strings.Contains(whoOut, "piik-agent") || strings.Contains(whoOut, piikTok) {
		t.Fatalf("unexpected whoami output (must contain identity, never raw token): %s", whoOut)
	}

	// Update whiteboard + post message with file attachment + search + read.
	boardFile := filepath.Join(root, "board.md")
	_ = os.WriteFile(boardFile, []byte("# Piik Board\n- [x] CLI profile isolation"), 0o600)
	if _, err := captureStdout(t, func() error {
		return runBoardCmd([]string{"--set-file", boardFile, "--rev", "0", "--project", "Piik", "--topic", "Piik main"})
	}); err != nil {
		t.Fatalf("board update: %v", err)
	}

	attFile := filepath.Join(root, "note.txt")
	_ = os.WriteFile(attFile, []byte("hello attachment"), 0o600)
	if _, err := captureStdout(t, func() error {
		return runPostCmd([]string{"--kind", "decision", "--file", attFile, "Adopted directory-scoped CLI profiles"})
	}); err != nil {
		t.Fatalf("post with file: %v", err)
	}

	searchOut, err := captureStdout(t, func() error {
		return runSearchCmd([]string{"--kind", "decision", "directory-scoped"})
	})
	if err != nil || !strings.Contains(searchOut, "Adopted directory-scoped CLI profiles") {
		t.Fatalf("search failed: err=%v out=%s", err, searchOut)
	}

	// Switching cwd to UAV automatically switches identity to uav-agent and enforces strict isolation!
	if err := os.Chdir(uavDir); err != nil {
		t.Fatalf("chdir uav: %v", err)
	}
	uavWho, err := captureStdout(t, func() error { return runWhoami(nil) })
	if err != nil || !strings.Contains(uavWho, "uav-agent") {
		t.Fatalf("expected uav-agent in uavDir, got err=%v out=%s", err, uavWho)
	}
	// UAV agent searching for Piik's decision must return 0 matches!
	uavSearch, err := captureStdout(t, func() error {
		return runSearchCmd([]string{"directory-scoped"})
	})
	if err != nil || !strings.Contains(uavSearch, "Found 0 match") {
		t.Fatalf("expected strict ACL isolation for uav-agent search, got err=%v out=%s", err, uavSearch)
	}

	// Leave removes binding cleanly.
	if _, err := captureStdout(t, func() error { return runLeave(nil) }); err != nil {
		t.Fatalf("leave uavDir: %v", err)
	}
}
