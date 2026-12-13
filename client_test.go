package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/piin-dev/piin/internal/piin"
)

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	var buf bytes.Buffer
	copyDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(&buf, r)
		close(copyDone)
	}()
	os.Stdout = w
	runErr := fn()
	_ = w.Close()
	os.Stdout = orig
	<-copyDone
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

func TestClientMultiAgentSharedDirFlagQuotingWatchAndCheck(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "server-data")
	store, err := piin.OpenStore(piin.StoreOptions{DBPath: filepath.Join(dataDir, "piin.db")})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	claudeTok := "piin_shared_claude_tok_123456"
	codexTok := "piin_shared_codex_tok_123456"
	tokensPath := filepath.Join(dataDir, "tokens.json")
	if err := piin.WriteTokensAtomic(tokensPath, piin.TokensFile{
		Tokens: []piin.TokenRecord{
			{Name: "piik-claude", Role: piin.RoleAgent, TokenSHA256: piin.HashToken(claudeTok), Rooms: []string{"piik", "piik-*"}, Perms: []string{piin.PermRead, piin.PermPost, piin.PermBoard}},
			{Name: "piik-codex", Role: piin.RoleAgent, TokenSHA256: piin.HashToken(codexTok), Rooms: []string{"piik", "piik-*"}, Perms: []string{piin.PermRead, piin.PermPost, piin.PermBoard}},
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

	sharedDir := filepath.Join(root, "repos", "Piik")
	if err := os.MkdirAll(sharedDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	origWD, _ := os.Getwd()
	defer func() { _ = os.Chdir(origWD) }()
	if err := os.Chdir(sharedDir); err != nil {
		t.Fatalf("chdir: %v", err)
	}

	// 1. Bind TWO distinct agent identities to the EXACT SAME directory using --as.
	if _, err := captureStdout(t, func() error {
		return runJoin([]string{ts.URL, "--token", claudeTok, "--room", "piik", "--as", "claude"})
	}); err != nil {
		t.Fatalf("join claude: %v", err)
	}
	if _, err := captureStdout(t, func() error {
		return runJoin([]string{ts.URL, "--token", codexTok, "--room", "piik", "--as", "codex"})
	}); err != nil {
		t.Fatalf("join codex: %v", err)
	}

	// Verify explicit --as and automatic harness env detection select the right identity.
	t.Setenv("CLAUDECODE", "1")
	t.Setenv("CODEX_CI", "")
	whoAuto, err := captureStdout(t, func() error { return runWhoami(nil) })
	if err != nil || !strings.Contains(whoAuto, "piik-claude") {
		t.Fatalf("expected CLAUDECODE=1 auto-detect piik-claude, got err=%v out=%s", err, whoAuto)
	}
	whoExplicit, err := captureStdout(t, func() error { return runWhoami([]string{"--as", "codex"}) })
	if err != nil || !strings.Contains(whoExplicit, "piik-codex") {
		t.Fatalf("expected --as codex to select piik-codex, got err=%v out=%s", err, whoExplicit)
	}

	// 2. Leading-dash Markdown text and `-race` search terms must NOT break parseFlagsFlexible.
	if _, err := captureStdout(t, func() error {
		return runPostCmd([]string{"--as", "claude", "- bullet item about -race flag"})
	}); err != nil {
		t.Fatalf("post leading-dash bullet failed: %v", err)
	}
	searchDash, err := captureStdout(t, func() error {
		return runSearchCmd([]string{"--as", "claude", "-race"})
	})
	if err != nil || !strings.Contains(searchDash, "- bullet item about -race flag") {
		t.Fatalf("search -race failed: err=%v out=%s", err, searchDash)
	}

	// 3. `piin check --quiet` emits 0 bytes when caught up, and concise line when unread exists.
	// Codex has 1 unread from Claude above.
	checkUnread, err := captureStdout(t, func() error {
		return runCheckCmd([]string{"--as", "codex", "--quiet"})
	})
	if err != nil || !strings.Contains(checkUnread, "[Piin] Unread updates: #piik (1 unread)") {
		t.Fatalf("expected unread check notice for codex, got err=%v out=%q", err, checkUnread)
	}
	// Advance codex cursor via read; check --quiet must emit 0 bytes.
	if _, err := captureStdout(t, func() error {
		return runReadCmd([]string{"--as", "codex", "piik", "--no-board"})
	}); err != nil {
		t.Fatalf("read piik: %v", err)
	}
	checkIdle, err := captureStdout(t, func() error {
		return runCheckCmd([]string{"--as", "codex", "--quiet"})
	})
	if err != nil || checkIdle != "" {
		t.Fatalf("expected 0 bytes from check --quiet when idle, got err=%v out=%q", err, checkIdle)
	}

	// 4. `piin watch` connects over SSE (?listen=1), reports live listening presence, and wakes immediately on a sibling sub-room message!
	watchDone := make(chan struct {
		out string
		err error
	}, 1)
	go func() {
		out, wErr := captureStdout(t, func() error {
			return runWatchCmd([]string{"--as", "codex", "--timeout", "5"})
		})
		watchDone <- struct {
			out string
			err error
		}{out: out, err: wErr}
	}()

	// Poll /api/rooms until piik-codex shows up as `listening` via /api/events?listen=1.
	sawListening := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/rooms", nil)
		req.Header.Set("Authorization", "Bearer "+claudeTok)
		resp, rErr := ts.Client().Do(req)
		if rErr == nil {
			var payload struct {
				Presence []piin.PresenceEntry `json:"presence"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&payload)
			_ = resp.Body.Close()
			for _, pr := range payload.Presence {
				if pr.Name == "piik-codex" && pr.Status == "listening" {
					sawListening = true
					break
				}
			}
			if sawListening {
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !sawListening {
		t.Fatalf("expected piin watch to register live listening presence via /api/events?listen=1")
	}

	// Claude posts into a brand-new sibling sub-room `piik-bod` — Codex's project-scoped watch MUST wake immediately!
	postReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/rooms/piik-bod/messages", strings.NewReader(`{"body":"@piik-codex review subroom"}`))
	postReq.Header.Set("Authorization", "Bearer "+claudeTok)
	postReq.Header.Set("Content-Type", "application/json")
	postResp, err := ts.Client().Do(postReq)
	if err != nil || postResp.StatusCode != http.StatusCreated {
		t.Fatalf("claude post to piik-bod failed: err=%v resp=%v", err, postResp)
	}
	_ = postResp.Body.Close()

	select {
	case res := <-watchDone:
		if res.err != nil || !strings.Contains(res.out, "[#piik-bod]") || !strings.Contains(res.out, "review subroom") {
			t.Fatalf("expected piin watch to wake with piik-bod message, got err=%v out=%q", res.err, res.out)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for piin watch to wake on piik-bod message")
	}

	// After watch wakes & advances cursor, check --quiet must be clean again.
	checkAfter, err := captureStdout(t, func() error {
		return runCheckCmd([]string{"--as", "codex", "--quiet"})
	})
	if err != nil || checkAfter != "" {
		t.Fatalf("expected 0 bytes from check --quiet after watch cursor advance, got err=%v out=%q", err, checkAfter)
	}

	// 5. `--mention-only` ignores unmentioned messages and preserves unread state for later `piin read`.
	postReq2, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/rooms/piik/messages", strings.NewReader(`{"body":"casual note without mention"}`))
	postReq2.Header.Set("Authorization", "Bearer "+claudeTok)
	postReq2.Header.Set("Content-Type", "application/json")
	postResp2, _ := ts.Client().Do(postReq2)
	if postResp2 != nil {
		_ = postResp2.Body.Close()
	}
	watchSkip, err := captureStdout(t, func() error {
		return runWatchCmd([]string{"--as", "codex", "--mention-only", "--timeout", "1"})
	})
	if err != nil || !strings.Contains(watchSkip, "timed out") {
		t.Fatalf("expected --mention-only to ignore unmentioned message, got err=%v out=%q", err, watchSkip)
	}
	checkStillUnread, err := captureStdout(t, func() error {
		return runCheckCmd([]string{"--as", "codex", "--quiet"})
	})
	if err != nil || !strings.Contains(checkStillUnread, "#piik (1 unread)") {
		t.Fatalf("expected --mention-only NOT to swallow unread cursor, got err=%v out=%q", err, checkStillUnread)
	}

	// 6. Codex repro #35.1: watch --mention-only must page past >50 unread messages via HasMore to find mention #51+.
	for i := 0; i < 55; i++ {
		reqN, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/rooms/piik/messages", strings.NewReader(`{"body":"noise message"}`))
		reqN.Header.Set("Authorization", "Bearer "+claudeTok)
		reqN.Header.Set("Content-Type", "application/json")
		respN, _ := ts.Client().Do(reqN)
		if respN != nil {
			_ = respN.Body.Close()
		}
	}
	reqPing, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/rooms/piik/messages", strings.NewReader(`{"body":"@piik-codex buried on page two"}`))
	reqPing.Header.Set("Authorization", "Bearer "+claudeTok)
	reqPing.Header.Set("Content-Type", "application/json")
	respPing, _ := ts.Client().Do(reqPing)
	if respPing != nil {
		_ = respPing.Body.Close()
	}
	watchPage2, err := captureStdout(t, func() error {
		return runWatchCmd([]string{"--as", "codex", "--mention-only", "--timeout", "2"})
	})
	if err != nil || !strings.Contains(watchPage2, "buried on page two") {
		t.Fatalf("expected watch --mention-only to page across HasMore and find #57 mention, got err=%v out=%q", err, watchPage2)
	}

	// 7. Codex repro #35.2: unknown --longflag fails loudly; literal `-- --foo` succeeds; leave without --as only removes default.
	if _, err := captureStdout(t, func() error {
		return runPostCmd([]string{"--as", "claude", "--rooom", "piik", "typo flag"})
	}); err == nil {
		t.Fatalf("expected unknown --rooom flag to fail loudly")
	}
	if _, err := captureStdout(t, func() error {
		return runPostCmd([]string{"--as", "claude", "--", "--literal-prefix-body"})
	}); err != nil {
		t.Fatalf("expected `-- --literal-prefix-body` to post cleanly, got %v", err)
	}

	// Add a default (unnamed) binding alongside --as claude and --as codex.
	if _, err := captureStdout(t, func() error {
		return runJoin([]string{ts.URL, "--token", claudeTok, "--room", "piik"})
	}); err != nil {
		t.Fatalf("join default: %v", err)
	}
	// `piin leave` without --as must remove ONLY the unnamed default binding and preserve claude & codex.
	if _, err := captureStdout(t, func() error { return runLeave(nil) }); err != nil {
		t.Fatalf("leave default: %v", err)
	}
	if _, err := captureStdout(t, func() error { return runWhoami([]string{"--as", "codex"}) }); err != nil {
		t.Fatalf("expected --as codex to survive `piin leave`, got %v", err)
	}
	// Calling `piin leave` again with only aliases left must refuse and list aliases.
	if _, err := captureStdout(t, func() error { return runLeave(nil) }); err == nil || !strings.Contains(err.Error(), "--as") {
		t.Fatalf("expected leave with only aliases remaining to require --as or --all, got %v", err)
	}
	if _, err := captureStdout(t, func() error { return runLeave([]string{"--as", "claude"}) }); err != nil {
		t.Fatalf("leave --as claude: %v", err)
	}
	if _, err := captureStdout(t, func() error { return runWhoami([]string{"--as", "codex"}) }); err != nil {
		t.Fatalf("expected --as codex to survive `piin leave --as claude`, got %v", err)
	}
	if _, err := captureStdout(t, func() error { return runLeave([]string{"--all"}) }); err != nil {
		t.Fatalf("leave --all: %v", err)
	}
}

func TestClientWatchDynamicSubroomWithMultipleProjects(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "server-data")
	store, err := piin.OpenStore(piin.StoreOptions{DBPath: filepath.Join(dataDir, "piin.db")})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	multiTok := "piin_multi_proj_watcher_123456"
	peerTok := "piin_multi_proj_peer_123456"
	tokensPath := filepath.Join(dataDir, "tokens.json")
	if err := piin.WriteTokensAtomic(tokensPath, piin.TokensFile{
		Tokens: []piin.TokenRecord{
			{Name: "watcher", Role: piin.RoleAgent, TokenSHA256: piin.HashToken(multiTok), Rooms: []string{"*"}, Perms: []string{piin.PermRead, piin.PermPost, piin.PermBoard}},
			{Name: "peer", Role: piin.RoleAgent, TokenSHA256: piin.HashToken(peerTok), Rooms: []string{"*"}, Perms: []string{piin.PermRead, piin.PermPost, piin.PermBoard}},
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

	demoDir := filepath.Join(root, "repos", "demo")
	if err := os.MkdirAll(demoDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	origWD, _ := os.Getwd()
	defer func() { _ = os.Chdir(origWD) }()
	if err := os.Chdir(demoDir); err != nil {
		t.Fatalf("chdir: %v", err)
	}

	// Seed two visible projects: #demo and #other.
	post := func(room, body string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/rooms/"+room+"/messages", strings.NewReader(`{"body":`+mustJSONString(body)+`}`))
		req.Header.Set("Authorization", "Bearer "+peerTok)
		req.Header.Set("Content-Type", "application/json")
		resp, err := ts.Client().Do(req)
		if err != nil || resp.StatusCode != http.StatusCreated {
			t.Fatalf("post %s failed: err=%v resp=%v", room, err, resp)
		}
		_ = resp.Body.Close()
	}
	post("demo", "initial demo msg")
	post("other", "initial other msg")

	if _, err := captureStdout(t, func() error {
		return runJoin([]string{ts.URL, "--token", multiTok, "--room", "demo"})
	}); err != nil {
		t.Fatalf("join demo: %v", err)
	}
	// Mark existing #demo read so watch starts clean.
	if _, err := captureStdout(t, func() error { return runReadCmd([]string{"demo", "--no-board"}) }); err != nil {
		t.Fatalf("read demo: %v", err)
	}

	// Codex repro #39: watch defaults to demo (with unrelated #other also visible).
	watchDone := make(chan struct {
		out string
		err error
	}, 1)
	go func() {
		out, wErr := captureStdout(t, func() error {
			return runWatchCmd([]string{"--timeout", "5"})
		})
		watchDone <- struct {
			out string
			err error
		}{out: out, err: wErr}
	}()

	// Wait until watcher shows listening presence.
	sawListening := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/rooms", nil)
		req.Header.Set("Authorization", "Bearer "+peerTok)
		resp, rErr := ts.Client().Do(req)
		if rErr == nil {
			var payload struct {
				Presence []piin.PresenceEntry `json:"presence"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&payload)
			_ = resp.Body.Close()
			for _, pr := range payload.Presence {
				if pr.Name == "watcher" && pr.Status == "listening" {
					sawListening = true
					break
				}
			}
			if sawListening {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !sawListening {
		t.Fatal("watcher never entered listening state")
	}

	// Post to unrelated #other first — must NOT wake the #demo watcher.
	post("other", "@watcher unrelated project noise")
	time.Sleep(120 * time.Millisecond)

	// Now dynamically create #demo-bod AFTER watch started — MUST wake immediately!
	post("demo-bod", "@watcher dynamic subroom created mid-watch")

	select {
	case res := <-watchDone:
		if res.err != nil {
			t.Fatalf("watch error: %v", res.err)
		}
		if strings.Contains(res.out, "unrelated project noise") {
			t.Fatalf("watch leaked unrelated #other message: %q", res.out)
		}
		if !strings.Contains(res.out, "[#demo-bod]") || !strings.Contains(res.out, "dynamic subroom created mid-watch") {
			t.Fatalf("expected watch to wake on dynamically created #demo-bod, got: %q", res.out)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for watch to wake on dynamically created #demo-bod")
	}
}

func mustJSONString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestClientWatchAutoIncludesReadOnlyBroadcastRoomAndBundledSkill(t *testing.T) {
	// 1. `piin skill` prints and writes the bundled SKILL.md cleanly.
	skillOut, err := captureStdout(t, func() error { return runSkillCmd(nil) })
	if err != nil || !strings.Contains(skillOut, "name: piin-collab") || !strings.Contains(skillOut, "piin watch") {
		t.Fatalf("piin skill output unexpected: err=%v len=%d", err, len(skillOut))
	}
	skillFile := filepath.Join(t.TempDir(), "nested", "SKILL.md")
	if _, err := captureStdout(t, func() error { return runSkillCmd([]string{"-o", skillFile}) }); err != nil {
		t.Fatalf("piin skill -o failed: %v", err)
	}
	written, err := os.ReadFile(skillFile)
	if err != nil || !strings.Contains(string(written), "name: piin-collab") {
		t.Fatalf("written skill file invalid: err=%v", err)
	}

	// 2. A project-scoped agent granted `notices:read` automatically wakes on @all in #notices while watching its project!
	root := t.TempDir()
	dataDir := filepath.Join(root, "server-data")
	store, err := piin.OpenStore(piin.StoreOptions{DBPath: filepath.Join(dataDir, "piin.db")})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	ownerTok := "piin_owner_notice_watch_123456"
	piikTok := "piin_piik_notice_watch_123456"
	tokensPath := filepath.Join(dataDir, "tokens.json")
	if err := piin.WriteTokensAtomic(tokensPath, piin.TokensFile{
		Tokens: []piin.TokenRecord{
			{Name: "owner", Role: piin.RoleHuman, TokenSHA256: piin.HashToken(ownerTok), Rooms: []string{"*"}, Perms: []string{piin.PermRead, piin.PermPost, piin.PermBoard, piin.PermAdmin}},
			{Name: "piik-agent", Role: piin.RoleAgent, TokenSHA256: piin.HashToken(piikTok), Rooms: []string{"piik", "piik-*", "notices:read"}, Perms: []string{piin.PermRead, piin.PermPost, piin.PermBoard}},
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

	t.Setenv("PIIN_PROFILES_PATH", filepath.Join(root, "profiles.json"))
	piikDir := filepath.Join(root, "repos", "Piik")
	_ = os.MkdirAll(piikDir, 0o755)
	origWD, _ := os.Getwd()
	defer func() { _ = os.Chdir(origWD) }()
	_ = os.Chdir(piikDir)

	if _, err := captureStdout(t, func() error {
		return runJoin([]string{ts.URL, "--token", piikTok, "--room", "piik"})
	}); err != nil {
		t.Fatalf("join piik: %v", err)
	}

	watchDone := make(chan struct {
		out string
		err error
	}, 1)
	go func() {
		out, wErr := captureStdout(t, func() error {
			return runWatchCmd([]string{"--mention-only", "--timeout", "5"})
		})
		watchDone <- struct {
			out string
			err error
		}{out: out, err: wErr}
	}()

	time.Sleep(150 * time.Millisecond)

	// Owner broadcasts @all in #notices — piik-agent watching default #piik project MUST wake immediately!
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/rooms/notices/messages", strings.NewReader(`{"body":"@all Upgrade CLI via piin update"}`))
	req.Header.Set("Authorization", "Bearer "+ownerTok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := ts.Client().Do(req)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("owner broadcast failed: err=%v resp=%v", err, resp)
	}
	_ = resp.Body.Close()

	select {
	case res := <-watchDone:
		if res.err != nil || !strings.Contains(res.out, "[#notices]") || !strings.Contains(res.out, "@all Upgrade CLI") {
			t.Fatalf("expected watch --mention-only to wake on @all in notices:read, got err=%v out=%q", res.err, res.out)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for watch to wake on @all in notices:read")
	}
}
