package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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

func TestReadBoardVersionAndVisibility(t *testing.T) {
	const timestamp = "2026-01-02T03:04:05Z"
	r := piin.ReadResult{Room: piin.RoomDetail{Name: "demo/main", Board: "Shared note", BoardRev: 2, BoardUpdatedAt: timestamp}}
	for _, tc := range []struct {
		changed, force, hide, body bool
	}{
		{false, false, false, false},
		{false, true, false, true},
		{true, false, false, true},
		{true, false, true, false},
	} {
		r.BoardChanged = tc.changed
		out, err := captureStdout(t, func() error {
			printReadResult(r, tc.force, tc.hide)
			return nil
		})
		if err != nil || strings.Contains(out, timestamp) == tc.hide || strings.Contains(out, r.Room.Board) != tc.body ||
			strings.Contains(out, "unchanged") != (!tc.body && !tc.hide) {
			t.Fatalf("unexpected read output for %+v: %s (%v)", tc, out, err)
		}
	}
	r.Room.Board = " \n"
	out, err := captureStdout(t, func() error { printReadResult(r, false, false); return nil })
	if err != nil || strings.Contains(out, "board") {
		t.Fatalf("empty board leaked into the summary: %s (%v)", out, err)
	}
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
			{Name: "piik-agent", Role: piin.RoleAgent, TokenSHA256: piin.HashToken(piikTok), Rooms: []string{"piik/*"}, Perms: []string{piin.PermRead, piin.PermPost, piin.PermBoard}},
			{Name: "uav-agent", Role: piin.RoleAgent, TokenSHA256: piin.HashToken(uavTok), Rooms: []string{"uav/*"}, Perms: []string{piin.PermRead, piin.PermPost, piin.PermBoard}},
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
		return runJoin([]string{ts.URL + "/mcp", "--token", piikTok, "--project", "piik", "--dir", piikDir})
	}); err != nil {
		t.Fatalf("join piik: %v", err)
	}
	if _, err := captureStdout(t, func() error {
		return runJoin([]string{ts.URL, "--token", uavTok, "--project", "uav", "--dir", uavDir})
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
		return runPostCmd([]string{"--file", attFile, "Adopted directory-scoped CLI profiles"})
	}); err != nil {
		t.Fatalf("post with file: %v", err)
	}

	searchOut, err := captureStdout(t, func() error {
		return runSearchCmd([]string{"directory-scoped"})
	})
	if err != nil || !strings.Contains(searchOut, "Adopted directory-scoped CLI profiles") {
		t.Fatalf("search failed: err=%v out=%s", err, searchOut)
	}
	if _, err := captureStdout(t, func() error {
		return runPostCmd([]string{"Second directory-scoped result"})
	}); err != nil {
		t.Fatal(err)
	}
	recent, err := captureStdout(t, func() error {
		return runSearchCmd([]string{"--limit", "1", "--json", "directory-scoped"})
	})
	var page struct {
		Messages []piin.Message `json:"messages"`
		HasMore  bool           `json:"has_more"`
	}
	if err != nil || json.Unmarshal([]byte(recent), &page) != nil || len(page.Messages) != 1 || !page.HasMore {
		t.Fatalf("first page: err=%v result=%s", err, recent)
	}
	older, err := captureStdout(t, func() error {
		return runSearchCmd([]string{"--before", strconv.FormatInt(page.Messages[0].ID, 10), "directory-scoped"})
	})
	if err != nil || strings.Contains(older, "Second") || !strings.Contains(older, "Adopted directory-scoped") {
		t.Fatalf("earlier matches: err=%v result=%s", err, older)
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
			{Name: "piik-claude", Role: piin.RoleAgent, TokenSHA256: piin.HashToken(claudeTok), Rooms: []string{"piik/*"}, Perms: []string{piin.PermRead, piin.PermPost, piin.PermBoard}},
			{Name: "piik-codex", Role: piin.RoleAgent, TokenSHA256: piin.HashToken(codexTok), Rooms: []string{"piik/*"}, Perms: []string{piin.PermRead, piin.PermPost, piin.PermBoard}},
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
		return runJoin([]string{ts.URL, "--token", claudeTok, "--project", "piik", "--as", "claude"})
	}); err != nil {
		t.Fatalf("join claude: %v", err)
	}
	if _, err := captureStdout(t, func() error {
		return runJoin([]string{ts.URL, "--token", codexTok, "--project", "piik", "--as", "codex"})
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
	if err != nil || !strings.Contains(checkUnread, "[Piin] Unread updates: #piik/main (1 unread)") {
		t.Fatalf("expected unread check notice for codex, got err=%v out=%q", err, checkUnread)
	}
	// Advance codex cursor via read; check --quiet must emit 0 bytes.
	if _, err := captureStdout(t, func() error {
		return runReadCmd([]string{"--as", "codex", "piik/main", "--no-board"})
	}); err != nil {
		t.Fatalf("read piik/main: %v", err)
	}
	checkIdle, err := captureStdout(t, func() error {
		return runCheckCmd([]string{"--as", "codex", "--quiet"})
	})
	if err != nil || checkIdle != "" {
		t.Fatalf("expected 0 bytes from check --quiet when idle, got err=%v out=%q", err, checkIdle)
	}

	// 4. `piin wait` connects via /api/wait, reports live listening presence, and wakes immediately on a sibling sub-room message!
	watchDone := make(chan struct {
		out string
		err error
	}, 1)
	go func() {
		out, wErr := captureStdout(t, func() error {
			return runWaitCmd([]string{"--as", "codex", "--timeout", "5"})
		})
		watchDone <- struct {
			out string
			err error
		}{out: out, err: wErr}
	}()

	// Poll /api/rooms until piik-codex shows up as `listening` in #piik/main's active_agents (and ?include=presence).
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
		t.Fatalf("expected piin wait to register live listening presence via /api/wait")
	}

	// Claude posts into a brand-new sibling sub-room `piik/bod` — Codex's project-scoped wait MUST wake immediately!
	postReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/rooms/piik/bod/messages", strings.NewReader(`{"body":"@piik-codex review subroom"}`))
	postReq.Header.Set("Authorization", "Bearer "+claudeTok)
	postReq.Header.Set("Content-Type", "application/json")
	postResp, err := ts.Client().Do(postReq)
	if err != nil || postResp.StatusCode != http.StatusCreated {
		t.Fatalf("claude post to piik/bod failed: err=%v resp=%v", err, postResp)
	}
	_ = postResp.Body.Close()

	select {
	case res := <-watchDone:
		if res.err != nil || !strings.Contains(res.out, "[#piik/bod]") || !strings.Contains(res.out, "review subroom") {
			t.Fatalf("expected piin wait to wake with piik/bod message, got err=%v out=%q", res.err, res.out)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for piin wait to wake on piik/bod message")
	}

	// wait advances ONLY last_notified_id (never last_read_id), so check --quiet
	// still reports unread until explicit `piin read` consumes the room.
	checkBeforeRead, err := captureStdout(t, func() error {
		return runCheckCmd([]string{"--as", "codex", "--quiet"})
	})
	if err != nil || !strings.Contains(checkBeforeRead, "#piik/bod (1 unread)") {
		t.Fatalf("expected check --quiet to keep #piik/bod unread after wait until explicit read, got err=%v out=%q", err, checkBeforeRead)
	}
	if _, err := captureStdout(t, func() error {
		return runReadCmd([]string{"--as", "codex", "bod"})
	}); err != nil {
		t.Fatalf("explicit read piik/bod: %v", err)
	}
	checkAfter, err := captureStdout(t, func() error {
		return runCheckCmd([]string{"--as", "codex", "--quiet"})
	})
	if err != nil || checkAfter != "" {
		t.Fatalf("expected 0 bytes from check --quiet after explicit read, got err=%v out=%q", err, checkAfter)
	}

	// 5. `--mention-only` ignores unmentioned messages and preserves unread state for later `piin read`.
	postReq2, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/rooms/piik/main/messages", strings.NewReader(`{"body":"casual note without mention"}`))
	postReq2.Header.Set("Authorization", "Bearer "+claudeTok)
	postReq2.Header.Set("Content-Type", "application/json")
	postResp2, _ := ts.Client().Do(postReq2)
	if postResp2 != nil {
		_ = postResp2.Body.Close()
	}
	watchSkip, err := captureStdout(t, func() error {
		return runWaitCmd([]string{"--as", "codex", "--mention-only", "--timeout", "1"})
	})
	var ec exitCodeError
	if !errors.As(err, &ec) || ec.code != 124 || !strings.Contains(watchSkip, "timed out") {
		t.Fatalf("expected --mention-only timeout to exit 124, got err=%v out=%q", err, watchSkip)
	}
	checkStillUnread, err := captureStdout(t, func() error {
		return runCheckCmd([]string{"--as", "codex", "--quiet"})
	})
	if err != nil || !strings.Contains(checkStillUnread, "#piik/main (1 unread)") {
		t.Fatalf("expected --mention-only NOT to swallow unread cursor, got err=%v out=%q", err, checkStillUnread)
	}

	// 6. Codex repro #35.1: wait --mention-only must page past >50 unread messages to find mention #51+.
	for i := 0; i < 55; i++ {
		reqN, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/rooms/piik/main/messages", strings.NewReader(`{"body":"noise message"}`))
		reqN.Header.Set("Authorization", "Bearer "+claudeTok)
		reqN.Header.Set("Content-Type", "application/json")
		respN, _ := ts.Client().Do(reqN)
		if respN != nil {
			_ = respN.Body.Close()
		}
	}
	reqPing, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/rooms/piik/main/messages", strings.NewReader(`{"body":"@piik-codex buried on page two"}`))
	reqPing.Header.Set("Authorization", "Bearer "+claudeTok)
	reqPing.Header.Set("Content-Type", "application/json")
	respPing, _ := ts.Client().Do(reqPing)
	if respPing != nil {
		_ = respPing.Body.Close()
	}
	watchPage2, err := captureStdout(t, func() error {
		return runWaitCmd([]string{"--as", "codex", "--mention-only", "--timeout", "2"})
	})
	if err != nil || !strings.Contains(watchPage2, "buried on page two") {
		t.Fatalf("expected wait --mention-only to find #57 mention, got err=%v out=%q", err, watchPage2)
	}

	// 7. Codex repro #35.2: unknown --longflag fails loudly; literal `-- --foo` succeeds; leave without --as only removes default.
	if _, err := captureStdout(t, func() error {
		return runPostCmd([]string{"--as", "claude", "--rooom", "piik/main", "typo flag"})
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
		return runJoin([]string{ts.URL, "--token", claudeTok, "--project", "piik"})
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

	// Seed two visible projects: #demo/main and #other/main.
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
	post("demo/main", "initial demo msg")
	post("other/main", "initial other msg")

	if _, err := captureStdout(t, func() error {
		return runJoin([]string{ts.URL, "--token", multiTok, "--project", "demo"})
	}); err != nil {
		t.Fatalf("join demo: %v", err)
	}
	// Mark existing #demo/main read so wait starts clean.
	if _, err := captureStdout(t, func() error { return runReadCmd([]string{"demo/main", "--no-board"}) }); err != nil {
		t.Fatalf("read demo/main: %v", err)
	}

	// Codex repro #39: wait defaults to demo (with unrelated #other/main also visible).
	watchDone := make(chan struct {
		out string
		err error
	}, 1)
	go func() {
		out, wErr := captureStdout(t, func() error {
			return runWaitCmd([]string{"--timeout", "5"})
		})
		watchDone <- struct {
			out string
			err error
		}{out: out, err: wErr}
	}()

	// Wait until watcher shows listening presence in #demo/main's active_agents.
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

	// Post unmentioned chatter to unrelated #other/main first — must NOT wake the #demo watcher.
	post("other/main", "unrelated project noise")
	time.Sleep(120 * time.Millisecond)

	// Now dynamically create #demo/bod AFTER wait started — MUST wake immediately!
	post("demo/bod", "@watcher dynamic subroom created mid-watch")

	select {
	case res := <-watchDone:
		if res.err != nil {
			t.Fatalf("wait error: %v", res.err)
		}
		if strings.Contains(res.out, "unrelated project noise") {
			t.Fatalf("wait leaked unrelated #other/main message: %q", res.out)
		}
		if !strings.Contains(res.out, "[#demo/bod]") || !strings.Contains(res.out, "dynamic subroom created mid-watch") {
			t.Fatalf("expected wait to wake on dynamically created #demo/bod, got: %q", res.out)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for wait to wake on dynamically created #demo/bod")
	}

	// Fresh batches exercise the binding and --all without timing a silent
	// wait. Each contains a direct mention, so every case must return.
	owner := &piin.Principal{Name: "owner", Role: piin.RoleHuman, Rooms: []string{"*"}, Perms: []string{piin.PermAdmin, piin.PermPost}}
	lead := "watcher"
	if _, err := store.CreateOrUpdateRoom(owner, piin.RoomUpsertInput{Name: "other/main", LeadAgent: &lead}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		flags []string
		want  []string
	}{
		{nil, []string{"@watcher direct", "@all broadcast"}},
		{[]string{"--all"}, []string{"fallback", "@watcher direct", "@all broadcast"}},
		{[]string{"--all", "--mention-only"}, []string{"@watcher direct", "@all broadcast"}},
		{[]string{"--all", "--all-messages"}, []string{"fallback", "peer", "@watcher direct", "@all broadcast"}},
	} {
		if _, err := store.PostMessage(owner, piin.PostInput{Room: "other/main", Body: "fallback"}); err != nil {
			t.Fatal(err)
		}
		post("other/main", "peer")
		post("other/main", "@watcher direct")
		post("other/main", "@all broadcast")

		out, err := captureStdout(t, func() error {
			return runWaitCmd(append([]string{"--json", "--timeout", "2"}, tc.flags...))
		})
		if err != nil {
			t.Fatalf("wait %v: %v", tc.flags, err)
		}
		var result piin.WaitResult
		if err := json.Unmarshal([]byte(out), &result); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, m := range result.Messages {
			if m.Room != "other/main" {
				t.Fatalf("unexpected wake room %q", m.Room)
			}
			got = append(got, m.Body)
		}
		if !slices.Equal(got, tc.want) {
			t.Fatalf("wait %v got %q, want %q", tc.flags, got, tc.want)
		}
	}
}

func mustJSONString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestClientWaitGlobalReadOnlyBroadcastAndThinSkillGuide(t *testing.T) {
	// 1. `piin skill` prints and writes the 10-line thin adapter pointing to `piin guide`,
	//    and `piin guide` prints the offline version-matched collaboration guide cleanly.
	skillOut, err := captureStdout(t, func() error { return runSkillCmd(nil) })
	if err != nil || !strings.Contains(skillOut, "name: piin-collab") || !strings.Contains(skillOut, "piin guide") {
		t.Fatalf("piin skill output unexpected: err=%v out=%q", err, skillOut)
	}
	skillFile := filepath.Join(t.TempDir(), "nested", "SKILL.md")
	if _, err := captureStdout(t, func() error { return runSkillCmd([]string{"-o", skillFile}) }); err != nil {
		t.Fatalf("piin skill -o failed: %v", err)
	}
	written, err := os.ReadFile(skillFile)
	if err != nil || string(written) != bundledSkillMD {
		t.Fatalf("written skill file invalid: err=%v", err)
	}
	guideOut, err := captureStdout(t, func() error { return runGuideCmd(nil) })
	if err != nil || !strings.Contains(guideOut, "Piin Guide (cli v"+piin.ServerVersion+")") || !strings.Contains(guideOut, "piin wait") {
		t.Fatalf("piin guide output unexpected: err=%v out=%q", err, guideOut)
	}

	// 2. A project-scoped agent granted `boa/main:read` automatically wakes on @all in #boa/main while focusing its project!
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
			{Name: "piik-agent", Role: piin.RoleAgent, TokenSHA256: piin.HashToken(piikTok), Rooms: []string{"piik/*", "boa/main:read"}, Perms: []string{piin.PermRead, piin.PermPost, piin.PermBoard}},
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
		return runJoin([]string{ts.URL, "--token", piikTok, "--project", "piik"})
	}); err != nil {
		t.Fatalf("join piik: %v", err)
	}

	watchDone := make(chan struct {
		out string
		err error
	}, 1)
	go func() {
		out, wErr := captureStdout(t, func() error {
			return runWaitCmd([]string{"--mention-only", "--timeout", "5"})
		})
		watchDone <- struct {
			out string
			err error
		}{out: out, err: wErr}
	}()

	time.Sleep(150 * time.Millisecond)

	// Owner broadcasts @all in #boa/main — piik-agent focusing #piik MUST wake immediately!
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/rooms/boa/main/messages", strings.NewReader(`{"body":"@all Upgrade CLI via piin update"}`))
	req.Header.Set("Authorization", "Bearer "+ownerTok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := ts.Client().Do(req)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("owner broadcast failed: err=%v resp=%v", err, resp)
	}
	_ = resp.Body.Close()

	select {
	case res := <-watchDone:
		if res.err != nil || !strings.Contains(res.out, "[#boa/main]") || !strings.Contains(res.out, "@all Upgrade CLI") {
			t.Fatalf("expected wait --mention-only to wake on @all in boa/main:read, got err=%v out=%q", res.err, res.out)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for wait to wake on @all in boa/main:read")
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
			{Name: "alpha", Role: piin.RoleAgent, TokenSHA256: piin.HashToken(agentTok), Rooms: []string{"proj/*"}, Perms: []string{piin.PermRead, piin.PermPost, piin.PermBoard}},
			{Name: "beta", Role: piin.RoleAgent, TokenSHA256: piin.HashToken(peerTok), Rooms: []string{"proj/*"}, Perms: []string{piin.PermRead, piin.PermPost, piin.PermBoard}},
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
		return runJoin([]string{ts.URL, "--token", agentTok, "--project", "proj", "--as", "alpha"})
	}); err != nil {
		t.Fatalf("join alpha: %v", err)
	}
	if _, err := captureStdout(t, func() error {
		return runJoin([]string{ts.URL, "--token", peerTok, "--project", "proj", "--as", "beta"})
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
		return runReadCmd([]string{"--as", "beta", "proj/main"})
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
		return runReadCmd([]string{"--url", ts.URL, "--token", ownerTok, "proj/main"})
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
	r1, err := captureStdout(t, func() error { return runReadCmd([]string{"--as", "beta", "proj/main"}) })
	if err != nil || !strings.Contains(r1, "Unique Board Marker XYZ") {
		t.Fatalf("expected first read after board change to print board, got err=%v out=%q", err, r1)
	}
	r2, err := captureStdout(t, func() error { return runReadCmd([]string{"--as", "beta", "proj/main"}) })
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
	if err != nil || !strings.Contains(checkAfterMention, "#proj/main (2 unread)") {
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
		return runWaitCmd([]string{"--url", fakeSrv.URL, "--token", peerTok, "proj/main", "--timeout", "2"})
	})
	if err != nil || !strings.Contains(srvUpOut, "Server upgraded to v9.9.9") ||
		!strings.Contains(srvUpOut, "piin update") || !strings.Contains(srvUpOut, "piin guide") || strings.Contains(srvUpOut, "&&") {
		t.Fatalf("expected piin wait to auto-wake on newer X-Piin-Version, got err=%v out=%q", err, srvUpOut)
	}
	srvUpOut2, err := captureStdout(t, func() error {
		return runWaitCmd([]string{"--url", fakeSrv.URL, "--token", peerTok, "proj/main", "--timeout", "1"})
	})
	var ecUp exitCodeError
	if !errors.As(err, &ecUp) || ecUp.code != 124 || strings.Contains(srvUpOut2, "Server upgraded") {
		t.Fatalf("expected second wait on same server version not to spin-loop (exit 124), got err=%v out=%q", err, srvUpOut2)
	}

	// 9. CLI `piin close` atomically summarizes sub-room into parent and archives it; `piin rooms --archived` & `piin reopen` work cleanly.
	if _, err := captureStdout(t, func() error {
		return runPostCmd([]string{"--as", "alpha", "--room", "task1", "Investigated root cause of memory spike"})
	}); err != nil {
		t.Fatalf("post sub-room: %v", err)
	}
	closeOut, err := captureStdout(t, func() error {
		return runCloseCmd([]string{"--as", "alpha", "task1", "--summary", "Memory spike fixed via bounded buffer."})
	})
	if err != nil || !strings.Contains(closeOut, "Closed & archived #proj/task1") || !strings.Contains(closeOut, "#proj/main") {
		t.Fatalf("unexpected close output: err=%v out=%q", err, closeOut)
	}
	activeRoomsOut, err := captureStdout(t, func() error {
		return runRoomsCmd([]string{"--as", "alpha"})
	})
	if err != nil || strings.Contains(activeRoomsOut, "#proj/task1") {
		t.Fatalf("expected archived #proj/task1 hidden from default `piin rooms`, got err=%v out=%q", err, activeRoomsOut)
	}
	archRoomsOut, err := captureStdout(t, func() error {
		return runRoomsCmd([]string{"--as", "alpha", "--archived"})
	})
	if err != nil || !strings.Contains(archRoomsOut, "#proj/task1") || !strings.Contains(archRoomsOut, "archived") {
		t.Fatalf("expected #proj/task1 in `piin rooms --archived`, got err=%v out=%q", err, archRoomsOut)
	}
	if _, err := captureStdout(t, func() error {
		return runReopenCmd([]string{"--as", "alpha", "task1"})
	}); err != nil {
		t.Fatalf("reopen via CLI: %v", err)
	}
	reopenedOut, err := captureStdout(t, func() error {
		return runRoomsCmd([]string{"--as", "alpha"})
	})
	if err != nil || !strings.Contains(reopenedOut, "#proj/task1") {
		t.Fatalf("expected reopened #proj/task1 back in active rooms, got err=%v out=%q", err, reopenedOut)
	}

	// 10. CLI `piin edit` edits own message body and/or kind (including retracting ask_human to chat without repeating body).
	askOut, err := captureStdout(t, func() error {
		return runPostCmd([]string{"--as", "alpha", "--kind", "ask_human", "Accidental ask question"})
	})
	if err != nil {
		t.Fatalf("post ask_human: %v", err)
	}
	// Output starts with "Posted #N to ..."
	hashIdx := strings.Index(askOut, "#")
	if hashIdx < 0 {
		t.Fatalf("expected message ID in post output, got %q", askOut)
	}
	idToken := strings.Fields(askOut[hashIdx+1:])[0]
	retractOut, err := captureStdout(t, func() error {
		return runEditCmd([]string{"--as", "alpha", "#" + idToken, "--kind", "chat"})
	})
	if err != nil || !strings.Contains(retractOut, "Updated #"+idToken) || !strings.Contains(retractOut, "(chat)") {
		t.Fatalf("piin edit retract failed: err=%v out=%q", err, retractOut)
	}
	// Verify original text was preserved and can also be edited together with kind=ask_human.
	editBodyOut, err := captureStdout(t, func() error {
		return runEditCmd([]string{"--as", "alpha", idToken, "--kind", "ask_human", "Updated question for owner"})
	})
	if err != nil || !strings.Contains(editBodyOut, "(ask_human)") {
		t.Fatalf("piin edit body+kind failed: err=%v out=%q", err, editBodyOut)
	}
	readAfterEdit, err := captureStdout(t, func() error {
		return runReadCmd([]string{"--as", "alpha", "--latest", "--limit", "5"})
	})
	if err != nil || !strings.Contains(readAfterEdit, "Updated question for owner") {
		t.Fatalf("expected updated text in read output, got err=%v out=%q", err, readAfterEdit)
	}
	// Non-author beta cannot edit alpha's message.
	if _, err := captureStdout(t, func() error {
		return runEditCmd([]string{"--as", "beta", idToken, "--kind", "chat"})
	}); err == nil {
		t.Fatalf("expected beta editing alpha's message to fail")
	}
}

func TestClientCLIDeviceApprovalJoinReadWriteReadOnlyCancelAndDeny(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "server-data")
	store, err := piin.OpenStore(piin.StoreOptions{DBPath: filepath.Join(dataDir, "piin.db")})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	ownerTok := "piin_owner_cli_device_join_0001"
	tokensPath := filepath.Join(dataDir, "tokens.json")
	if err := piin.WriteTokensAtomic(tokensPath, piin.TokensFile{
		Tokens: []piin.TokenRecord{
			{Name: "owner", Role: piin.RoleHuman, TokenSHA256: piin.HashToken(ownerTok), Rooms: []string{"*"}, Perms: []string{piin.PermRead, piin.PermPost, piin.PermBoard, piin.PermAdmin}},
		},
	}); err != nil {
		t.Fatalf("WriteTokensAtomic: %v", err)
	}
	auth, err := piin.NewFileAuthenticator(tokensPath)
	if err != nil {
		t.Fatalf("NewFileAuthenticator: %v", err)
	}
	ownerP := &piin.Principal{Name: "owner", Role: piin.RoleHuman, Rooms: []string{"*"}, Perms: []string{piin.PermRead, piin.PermPost, piin.PermBoard, piin.PermAdmin}}
	if _, _, err := store.CreateRoom(ownerP, piin.RoomUpsertInput{Name: "piik/main"}); err != nil {
		t.Fatalf("CreateRoom piik/main: %v", err)
	}

	ts := httptest.NewServer(piin.NewHTTPHandler(store, auth))
	defer ts.Close()

	profilesPath := filepath.Join(root, "profiles.json")
	t.Setenv("PIIN_PROFILES_PATH", profilesPath)
	t.Setenv("PIIN_TOKEN", "")

	adminDo := func(method, path string, body any) (int, []byte) {
		t.Helper()
		var r io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, ts.URL+path, r)
		req.Header.Set("Authorization", "Bearer "+ownerTok)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("admin %s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, raw
	}

	waitForPending := func(wantName string) piin.AdminJoinRequest {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			st, raw := adminDo(http.MethodGet, "/api/admin/join-requests", nil)
			if st == http.StatusOK {
				var payload piin.JoinRequestsPayload
				if json.Unmarshal(raw, &payload) == nil {
					for _, jr := range payload.Requests {
						if jr.Status == piin.JoinStatusPending && jr.RequestedName == wantName {
							return jr
						}
					}
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for pending join request %q", wantName)
		return piin.AdminJoinRequest{}
	}

	// 1. Read/Write device-approval join: saves 0600 profile, verifies non-destructively (0 messages posted), never prints token.
	rwDir := filepath.Join(root, "repo-rw")
	_ = os.MkdirAll(rwDir, 0o755)
	joinDone := make(chan struct {
		out string
		err error
	}, 1)
	go func() {
		out, err := captureStdout(t, func() error {
			return runJoinWithContext(context.Background(), []string{ts.URL, "--name", "laptop-codex", "--project", "piik", "--dir", rwDir})
		})
		joinDone <- struct {
			out string
			err error
		}{out, err}
	}()

	pendingRW := waitForPending("laptop-codex")
	st, raw := adminDo(http.MethodPost, "/api/admin/join-requests/"+pendingRW.ID+"/approve", map[string]any{
		"mode":         "new",
		"name":         "laptop-codex",
		"role":         piin.RoleAgent,
		"rooms":        []string{"piik/*"},
		"perms":        []string{piin.PermRead, piin.PermPost, piin.PermBoard},
		"default_room": "piik/main",
	})
	if st != http.StatusOK {
		t.Fatalf("approve rw failed: %d %s", st, raw)
	}
	resRW := <-joinDone
	if resRW.err != nil {
		t.Fatalf("device-approval join rw failed: %v\nout:\n%s", resRW.err, resRW.out)
	}
	if !strings.Contains(resRW.out, "Joined Piin") || !strings.Contains(resRW.out, "Verified: #piik/main (read/write)") {
		t.Fatalf("unexpected rw join output:\n%s", resRW.out)
	}
	if strings.Contains(resRW.out, "piin_") {
		t.Fatalf("device-approval join stdout must NEVER print raw bearer token:\n%s", resRW.out)
	}

	// Verify 0 junk messages were posted into piik/main during verification.
	readRes, err := store.ReadRoom(ownerP, "piik/main", piin.ReadOptions{Latest: true, Limit: 10})
	if err != nil || len(readRes.Messages) != 0 {
		t.Fatalf("expected 0 messages in piik/main after non-destructive verify, got %d (err=%v)", len(readRes.Messages), err)
	}

	// Admin now sees status="verified", can_post=true.
	_, listRaw := adminDo(http.MethodGet, "/api/admin/join-requests", nil)
	var listPayload piin.JoinRequestsPayload
	_ = json.Unmarshal(listRaw, &listPayload)
	if len(listPayload.Requests) == 0 || listPayload.Requests[0].Status != piin.JoinStatusVerified || listPayload.Requests[0].CanPost == nil || !*listPayload.Requests[0].CanPost {
		t.Fatalf("expected verified can_post=true in admin list, got %+v", listPayload.Requests)
	}

	// Saved profile immediately works with `piin whoami`.
	origWD, _ := os.Getwd()
	defer func() { _ = os.Chdir(origWD) }()
	_ = os.Chdir(rwDir)
	whoOut, err := captureStdout(t, func() error { return runWhoami(nil) })
	if err != nil || !strings.Contains(whoOut, "laptop-codex") || strings.Contains(whoOut, "piin_") {
		t.Fatalf("whoami after device join failed: err=%v out=%s", err, whoOut)
	}

	// 2. Read-only device-approval join reports [read-only] and can_post=false.
	roDir := filepath.Join(root, "repo-ro")
	_ = os.MkdirAll(roDir, 0o755)
	joinRODone := make(chan struct {
		out string
		err error
	}, 1)
	go func() {
		out, err := captureStdout(t, func() error {
			return runJoinWithContext(context.Background(), []string{ts.URL, "--name", "observer-bot", "--project", "piik", "--dir", roDir})
		})
		joinRODone <- struct {
			out string
			err error
		}{out, err}
	}()
	pendingRO := waitForPending("observer-bot")
	st, raw = adminDo(http.MethodPost, "/api/admin/join-requests/"+pendingRO.ID+"/approve", map[string]any{
		"mode":         "new",
		"name":         "observer-bot",
		"role":         piin.RoleAgent,
		"rooms":        []string{"piik/main:read"},
		"perms":        []string{piin.PermRead},
		"default_room": "piik/main",
	})
	if st != http.StatusOK {
		t.Fatalf("approve ro failed: %d %s", st, raw)
	}
	resRO := <-joinRODone
	if resRO.err != nil || !strings.Contains(resRO.out, "[read-only]") || !strings.Contains(resRO.out, "Verified: #piik/main (read-only)") {
		t.Fatalf("unexpected ro join result: err=%v out=%s", resRO.err, resRO.out)
	}

	// 2b. Second device joining an EXISTING member (mode="existing") keeps first device working too!
	rwDir2 := filepath.Join(root, "repo-rw-2")
	_ = os.MkdirAll(rwDir2, 0o755)
	joinExistDone := make(chan struct {
		out string
		err error
	}, 1)
	go func() {
		out, err := captureStdout(t, func() error {
			return runJoinWithContext(context.Background(), []string{ts.URL, "--name", "laptop-codex", "--project", "piik", "--dir", rwDir2})
		})
		joinExistDone <- struct {
			out string
			err error
		}{out, err}
	}()
	pendingExist := waitForPending("laptop-codex")
	st, raw = adminDo(http.MethodPost, "/api/admin/join-requests/"+pendingExist.ID+"/approve", map[string]any{
		"mode":         "existing",
		"name":         "laptop-codex",
		"default_room": "piik/main",
	})
	if st != http.StatusOK {
		t.Fatalf("approve existing failed: %d %s", st, raw)
	}
	resExist := <-joinExistDone
	if resExist.err != nil || !strings.Contains(resExist.out, "Verified: #piik/main (read/write)") || strings.Contains(resExist.out, "piin_") {
		t.Fatalf("unexpected existing-member join result: err=%v out=%s", resExist.err, resExist.out)
	}
	// Both the original rwDir device and the new rwDir2 device authenticate cleanly!
	_ = os.Chdir(rwDir)
	if out1, err := captureStdout(t, func() error { return runWhoami(nil) }); err != nil || !strings.Contains(out1, "laptop-codex") {
		t.Fatalf("original device stopped working after second device joined: err=%v out=%s", err, out1)
	}
	_ = os.Chdir(rwDir2)
	if out2, err := captureStdout(t, func() error { return runWhoami(nil) }); err != nil || !strings.Contains(out2, "laptop-codex") {
		t.Fatalf("second device failed whoami: err=%v out=%s", err, out2)
	}

	// 3. Ctrl+C (context cancel) sends DELETE and transitions server record to cancelled.
	cancelDir := filepath.Join(root, "repo-cancel")
	_ = os.MkdirAll(cancelDir, 0o755)
	joinCtx, cancelJoin := context.WithCancel(context.Background())
	cancelDone := make(chan error, 1)
	go func() {
		_, err := captureStdout(t, func() error {
			return runJoinWithContext(joinCtx, []string{ts.URL, "--name", "cancel-bot", "--project", "piik", "--dir", cancelDir})
		})
		cancelDone <- err
	}()
	pendingCancel := waitForPending("cancel-bot")
	cancelJoin()
	if err := <-cancelDone; err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("expected cancelled error, got %v", err)
	}
	_, listRaw = adminDo(http.MethodGet, "/api/admin/join-requests", nil)
	_ = json.Unmarshal(listRaw, &listPayload)
	foundCancelled := false
	for _, jr := range listPayload.Requests {
		if jr.ID == pendingCancel.ID && jr.Status == piin.JoinStatusCancelled {
			foundCancelled = true
		}
	}
	if !foundCancelled {
		t.Fatalf("expected server record %s to be cancelled, got %+v", pendingCancel.ID, listPayload.Requests)
	}

	// 4. Admin deny terminates CLI with reason.
	denyDir := filepath.Join(root, "repo-deny")
	_ = os.MkdirAll(denyDir, 0o755)
	denyDone := make(chan error, 1)
	go func() {
		_, err := captureStdout(t, func() error {
			return runJoinWithContext(context.Background(), []string{ts.URL, "--name", "deny-bot", "--project", "piik", "--dir", denyDir})
		})
		denyDone <- err
	}()
	pendingDeny := waitForPending("deny-bot")
	st, raw = adminDo(http.MethodPost, "/api/admin/join-requests/"+pendingDeny.ID+"/deny", map[string]any{"reason": "wrong room"})
	if st != http.StatusOK {
		t.Fatalf("deny failed: %d %s", st, raw)
	}
	if err := <-denyDone; err == nil || !strings.Contains(err.Error(), "wrong room") {
		t.Fatalf("expected denial error with reason 'wrong room', got %v", err)
	}
}
