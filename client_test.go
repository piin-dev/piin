package main

import (
	"bytes"
	"encoding/json"
	"errors"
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

	// Poll /api/rooms until piik-codex shows up as `listening` in #piik's active_agents (and ?include=presence).
	sawListening := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/rooms?include=presence", nil)
		req.Header.Set("Authorization", "Bearer "+claudeTok)
		resp, rErr := ts.Client().Do(req)
		if rErr == nil {
			var payload struct {
				Rooms    []piin.RoomSummary   `json:"rooms"`
				Presence []piin.PresenceEntry `json:"presence"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&payload)
			_ = resp.Body.Close()
			for _, rm := range payload.Rooms {
				for _, ag := range rm.ActiveAgents {
					if ag.Name == "piik-codex" && ag.Status == "listening" {
						sawListening = true
						break
					}
				}
			}
			if sawListening {
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !sawListening {
		t.Fatalf("expected piin watch to register live listening presence via /api/wait")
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

	// v0.7.2: watch/wait advances ONLY last_notified_id (never last_read_id), so check --quiet
	// still reports unread until explicit `piin read` consumes the room.
	checkBeforeRead, err := captureStdout(t, func() error {
		return runCheckCmd([]string{"--as", "codex", "--quiet"})
	})
	if err != nil || !strings.Contains(checkBeforeRead, "#piik-bod (1 unread)") {
		t.Fatalf("expected check --quiet to keep #piik-bod unread after watch until explicit read, got err=%v out=%q", err, checkBeforeRead)
	}
	if _, err := captureStdout(t, func() error {
		return runReadCmd([]string{"--as", "codex", "piik-bod"})
	}); err != nil {
		t.Fatalf("explicit read piik-bod: %v", err)
	}
	checkAfter, err := captureStdout(t, func() error {
		return runCheckCmd([]string{"--as", "codex", "--quiet"})
	})
	if err != nil || checkAfter != "" {
		t.Fatalf("expected 0 bytes from check --quiet after explicit read, got err=%v out=%q", err, checkAfter)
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
	var ec exitCodeError
	if !errors.As(err, &ec) || ec.code != 124 || !strings.Contains(watchSkip, "timed out") {
		t.Fatalf("expected --mention-only timeout to exit 124, got err=%v out=%q", err, watchSkip)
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

	// Wait until watcher shows listening presence in #demo's active_agents.
	sawListening := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/rooms", nil)
		req.Header.Set("Authorization", "Bearer "+peerTok)
		resp, rErr := ts.Client().Do(req)
		if rErr == nil {
			var payload struct {
				Rooms []piin.RoomSummary `json:"rooms"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&payload)
			_ = resp.Body.Close()
			for _, rm := range payload.Rooms {
				for _, ag := range rm.ActiveAgents {
					if ag.Name == "watcher" && ag.Status == "listening" {
						sawListening = true
						break
					}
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

	// Post unmentioned chatter to unrelated #other first — must NOT wake the #demo watcher.
	// (Explicit @watcher in an accessible room wakes globally in v0.8 Slack model unless --strict is passed.)
	post("other", "unrelated project noise")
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
	if err != nil || !strings.Contains(skillOut, "name: piin-collab") || !strings.Contains(skillOut, "piin wait") {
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

func TestV05FixesCheckQuietAmbiguousProfileTokenGuardReadBoardAndFileOverwrite(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "server-data")
	store, err := piin.OpenStore(piin.StoreOptions{DBPath: filepath.Join(dataDir, "piin.db")})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	ownerTok := "piin_v05_owner_token_123456"
	agentTok := "piin_v05_agent_token_123456"
	peerTok := "piin_v05_peer_token_123456"
	tokensPath := filepath.Join(dataDir, "tokens.json")
	if err := piin.WriteTokensAtomic(tokensPath, piin.TokensFile{
		Tokens: []piin.TokenRecord{
			{Name: "owner", Role: piin.RoleHuman, TokenSHA256: piin.HashToken(ownerTok), Rooms: []string{"*"}, Perms: []string{piin.PermRead, piin.PermPost, piin.PermBoard, piin.PermAdmin}},
			{Name: "alpha", Role: piin.RoleAgent, TokenSHA256: piin.HashToken(agentTok), Rooms: []string{"proj", "proj-*"}, Perms: []string{piin.PermRead, piin.PermPost, piin.PermBoard}},
			{Name: "beta", Role: piin.RoleAgent, TokenSHA256: piin.HashToken(peerTok), Rooms: []string{"proj", "proj-*"}, Perms: []string{piin.PermRead, piin.PermPost, piin.PermBoard}},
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

	// B3: CLI `piin token revoke --name owner` must refuse to revoke the last admin.
	if _, err := captureStdout(t, func() error {
		return runToken([]string{"revoke", "--name", "owner", "--tokens", tokensPath})
	}); err == nil {
		t.Fatal("expected CLI token revoke of last admin to fail")
	}

	profilesPath := filepath.Join(root, "profiles.json")
	t.Setenv("PIIN_PROFILES_PATH", profilesPath)
	t.Setenv("CLAUDECODE", "")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "")
	t.Setenv("CODEX_CI", "")
	t.Setenv("CODEX_SANDBOX", "")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("ANTIGRAVITY_AGENT", "")
	t.Setenv("GEMINI_CLI", "")
	t.Setenv("PIIN_AS", "")

	projDir := filepath.Join(root, "repos", "proj")
	_ = os.MkdirAll(projDir, 0o755)
	origWD, _ := os.Getwd()
	defer func() { _ = os.Chdir(origWD) }()
	_ = os.Chdir(projDir)

	// Bind two aliased profiles to the same directory.
	if _, err := captureStdout(t, func() error {
		return runJoin([]string{ts.URL, "--token", agentTok, "--room", "proj", "--as", "alpha"})
	}); err != nil {
		t.Fatalf("join alpha: %v", err)
	}
	if _, err := captureStdout(t, func() error {
		return runJoin([]string{ts.URL, "--token", peerTok, "--room", "proj", "--as", "beta"})
	}); err != nil {
		t.Fatalf("join beta: %v", err)
	}

	// B4: Ambiguous directory without --as or harness env must error loudly listing aliases.
	if _, err := captureStdout(t, func() error { return runWhoami(nil) }); err == nil || !strings.Contains(err.Error(), "alpha") || !strings.Contains(err.Error(), "beta") {
		t.Fatalf("expected ambiguous profile error listing alpha & beta, got %v", err)
	}

	// B1: Agent posts ask_human; after beta reads it, beta's `check --quiet` MUST emit 0 bytes (open ask is for human).
	if _, err := captureStdout(t, func() error {
		return runPostCmd([]string{"--as", "alpha", "--kind", "ask-human", "Need owner decision"})
	}); err != nil {
		t.Fatalf("post ask-human: %v", err)
	}
	if _, err := captureStdout(t, func() error {
		return runReadCmd([]string{"--as", "beta", "proj"})
	}); err != nil {
		t.Fatalf("beta read: %v", err)
	}
	agentCheck, err := captureStdout(t, func() error {
		return runCheckCmd([]string{"--as", "beta", "--quiet"})
	})
	if err != nil || agentCheck != "" {
		t.Fatalf("expected 0 bytes from agent check --quiet while ask_human is open, got err=%v out=%q", err, agentCheck)
	}
	// Human owner with 0 unread DOES still see the open ask_human in `check --quiet`.
	if _, err := captureStdout(t, func() error {
		return runReadCmd([]string{"--url", ts.URL, "--token", ownerTok, "proj"})
	}); err != nil {
		t.Fatalf("owner read: %v", err)
	}
	ownerCheck, err := captureStdout(t, func() error {
		return runCheckCmd([]string{"--url", ts.URL, "--token", ownerTok, "--all", "--quiet"})
	})
	if err != nil || !strings.Contains(ownerCheck, "1 ask_human") {
		t.Fatalf("expected human check --quiet to report open ask_human, got err=%v out=%q", err, ownerCheck)
	}

	// B2: `post --resolves 9999` fails loudly and does not insert a message.
	if _, err := captureStdout(t, func() error {
		return runPostCmd([]string{"--as", "beta", "--resolves", "9999", "bogus resolve"})
	}); err == nil {
		t.Fatal("expected post --resolves 9999 to fail")
	}

	// DX-1: `piin read` prints board once after update, then skips unchanged board on second read.
	bFile := filepath.Join(root, "b.md")
	_ = os.WriteFile(bFile, []byte("# Unique Board Marker XYZ"), 0o600)
	if _, err := captureStdout(t, func() error {
		return runBoardCmd([]string{"--as", "alpha", "--set-file", bFile, "--rev", "0"})
	}); err != nil {
		t.Fatalf("board set: %v", err)
	}
	r1, err := captureStdout(t, func() error { return runReadCmd([]string{"--as", "beta", "proj"}) })
	if err != nil || !strings.Contains(r1, "Unique Board Marker XYZ") {
		t.Fatalf("expected first read after board change to print board, got err=%v out=%q", err, r1)
	}
	r2, err := captureStdout(t, func() error { return runReadCmd([]string{"--as", "beta", "proj"}) })
	if err != nil || strings.Contains(r2, "Unique Board Marker XYZ") || !strings.Contains(r2, "unchanged") {
		t.Fatalf("expected second read with unchanged board to omit full board, got err=%v out=%q", err, r2)
	}

	// DX-9: `piin file get` refuses silent overwrite unless -f is passed.
	srcFile := filepath.Join(root, "sample.txt")
	_ = os.WriteFile(srcFile, []byte("file-contents-123"), 0o600)
	upOut, err := captureStdout(t, func() error {
		return runFileCmd([]string{"upload", "--as", "alpha", "--json", srcFile})
	})
	if err != nil {
		t.Fatalf("file upload: %v", err)
	}
	var att piin.AttachmentMeta
	if err := json.Unmarshal([]byte(upOut), &att); err != nil || att.ID == "" {
		t.Fatalf("parse uploaded meta: err=%v out=%q", err, upOut)
	}
	destFile := filepath.Join(root, "existing.txt")
	_ = os.WriteFile(destFile, []byte("do-not-clobber"), 0o600)
	if _, err := captureStdout(t, func() error {
		return runFileCmd([]string{"get", "--as", "alpha", att.ID, "-o", destFile})
	}); err == nil {
		t.Fatal("expected file get without -f to refuse overwriting existing file")
	}
	if _, err := captureStdout(t, func() error {
		return runFileCmd([]string{"get", "--as", "alpha", att.ID, "-o", destFile, "-f"})
	}); err != nil {
		t.Fatalf("expected file get -f to overwrite cleanly, got %v", err)
	}

	// Mention-only no-skip cursor check: unmentioned noise before a mention MUST NOT be marked read!
	if _, err := captureStdout(t, func() error {
		return runPostCmd([]string{"--as", "alpha", "noise before mention"})
	}); err != nil {
		t.Fatalf("post noise: %v", err)
	}
	if _, err := captureStdout(t, func() error {
		return runPostCmd([]string{"--as", "alpha", "@beta please inspect"})
	}); err != nil {
		t.Fatalf("post mention: %v", err)
	}
	wOut, err := captureStdout(t, func() error {
		return runWaitCmd([]string{"--as", "beta", "--mention-only", "--timeout", "2"})
	})
	if err != nil || !strings.Contains(wOut, "please inspect") {
		t.Fatalf("expected wait --mention-only to return mention, got err=%v out=%q", err, wOut)
	}
	// Calling wait --mention-only a SECOND time must NOT spin/re-deliver the same mention (last_notified_id watermark),
	// while check --quiet MUST still see all 2 unread messages (noise + mention)!
	wOut2, err := captureStdout(t, func() error {
		return runWaitCmd([]string{"--as", "beta", "--mention-only", "--timeout", "1"})
	})
	var ec2 exitCodeError
	if !errors.As(err, &ec2) || ec2.code != 124 || !strings.Contains(wOut2, "timed out") {
		t.Fatalf("expected second wait --mention-only to exit 124 (not re-deliver already-notified mention), got err=%v out=%q", err, wOut2)
	}
	checkAfterMention, err := captureStdout(t, func() error {
		return runCheckCmd([]string{"--as", "beta", "--quiet"})
	})
	if err != nil || !strings.Contains(checkAfterMention, "#proj (2 unread)") {
		t.Fatalf("expected mention-only NOT to advance cursor past unmentioned noise, got err=%v out=%q", err, checkAfterMention)
	}

	// 8. `piin wait` wakes up immediately ONCE when server responds with a newer X-Piin-Version,
	// and does NOT spin-loop on subsequent `piin wait` calls for the same server version.
	fakeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Piin-Version", "9.9.9")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"timed_out":true,"messages":[]}`))
	}))
	defer fakeSrv.Close()

	srvUpOut, err := captureStdout(t, func() error {
		return runWaitCmd([]string{"--url", fakeSrv.URL, "--token", peerTok, "--rooms", "proj", "--timeout", "2"})
	})
	if err != nil || !strings.Contains(srvUpOut, "Server upgraded to v9.9.9") || !strings.Contains(srvUpOut, "piin update") {
		t.Fatalf("expected piin wait to auto-wake on newer X-Piin-Version, got err=%v out=%q", err, srvUpOut)
	}
	srvUpOut2, err := captureStdout(t, func() error {
		return runWaitCmd([]string{"--url", fakeSrv.URL, "--token", peerTok, "--rooms", "proj", "--timeout", "1"})
	})
	var ecUp exitCodeError
	if !errors.As(err, &ecUp) || ecUp.code != 124 || strings.Contains(srvUpOut2, "Server upgraded") {
		t.Fatalf("expected second wait on same server version not to spin-loop (exit 124), got err=%v out=%q", err, srvUpOut2)
	}

	// 9. CLI `piin close` atomically summarizes sub-room into parent and archives it; `piin rooms --archived` & `piin archive --reopen` work cleanly.
	if _, err := captureStdout(t, func() error {
		return runPostCmd([]string{"--as", "alpha", "--room", "proj-task1", "Investigated root cause of memory spike"})
	}); err != nil {
		t.Fatalf("post sub-room: %v", err)
	}
	closeOut, err := captureStdout(t, func() error {
		return runCloseCmd([]string{"--as", "alpha", "proj-task1", "--summary", "Memory spike fixed via bounded buffer."})
	})
	if err != nil || !strings.Contains(closeOut, "Closed & archived #proj-task1") || !strings.Contains(closeOut, "#proj") {
		t.Fatalf("unexpected close output: err=%v out=%q", err, closeOut)
	}
	activeRoomsOut, err := captureStdout(t, func() error {
		return runRoomsCmd([]string{"--as", "alpha"})
	})
	if err != nil || strings.Contains(activeRoomsOut, "#proj-task1") {
		t.Fatalf("expected archived #proj-task1 hidden from default `piin rooms`, got err=%v out=%q", err, activeRoomsOut)
	}
	archRoomsOut, err := captureStdout(t, func() error {
		return runRoomsCmd([]string{"--as", "alpha", "--archived"})
	})
	if err != nil || !strings.Contains(archRoomsOut, "#proj-task1") || !strings.Contains(archRoomsOut, "archived") {
		t.Fatalf("expected #proj-task1 in `piin rooms --archived`, got err=%v out=%q", err, archRoomsOut)
	}
	if _, err := captureStdout(t, func() error {
		return runArchiveCmd([]string{"--as", "alpha", "proj-task1", "--reopen"})
	}); err != nil {
		t.Fatalf("reopen via CLI: %v", err)
	}
	reopenedOut, err := captureStdout(t, func() error {
		return runRoomsCmd([]string{"--as", "alpha"})
	})
	if err != nil || !strings.Contains(reopenedOut, "#proj-task1") {
		t.Fatalf("expected reopened #proj-task1 back in active rooms, got err=%v out=%q", err, reopenedOut)
	}
}

func TestV08SkillPathRegistrationAndAutoSync(t *testing.T) {
	tmp := t.TempDir()
	profPath := filepath.Join(tmp, "profiles.json")
	t.Setenv("PIIN_PROFILES_PATH", profPath)

	customSkill := filepath.Join(tmp, "custom-harness", "skills", "piin-collab", "SKILL.md")
	out1, err := captureStdout(t, func() error {
		return runSkillCmd([]string{"-o", customSkill})
	})
	if err != nil || !strings.Contains(out1, customSkill) {
		t.Fatalf("piin skill -o failed: err=%v out=%q", err, out1)
	}

	// Verify path was recorded in profiles.json.
	pf, err := loadProfiles(profPath)
	if err != nil || len(pf.SkillPaths) != 1 || !sameFilePath(pf.SkillPaths[0], customSkill) {
		t.Fatalf("expected custom skill path recorded in profiles.json, got err=%v paths=%+v", err, pf.SkillPaths)
	}

	// Stale skill file on disk is automatically refreshed by `piin skill --sync` (and `piin update`).
	if err := os.WriteFile(customSkill, []byte("stale v0.6 skill"), 0o644); err != nil {
		t.Fatalf("write stale skill: %v", err)
	}
	syncOut, err := captureStdout(t, func() error {
		return runSkillCmd([]string{"--sync"})
	})
	if err != nil || !strings.Contains(syncOut, "Synced bundled piin-collab skill") {
		t.Fatalf("piin skill --sync failed: err=%v out=%q", err, syncOut)
	}
	got, err := os.ReadFile(customSkill)
	if err != nil || string(got) != bundledSkillMD {
		t.Fatalf("expected custom skill refreshed to bundledSkillMD, got err=%v len=%d", err, len(got))
	}
}
