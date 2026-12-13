package piin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// 1x1 transparent PNG bytes.
var tinyPNG, _ = base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=")

type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (b *bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "Bearer "+b.token)
	base := b.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

func setupTestEnv(t *testing.T) (*Store, *Authenticator, map[string]string, *httptest.Server) {
	t.Helper()
	return setupTestEnvWithStorage(t, 2*1024*1024, 16*1024*1024)
}

func setupTestEnvWithStorage(t *testing.T, maxFile, maxStorage int64) (*Store, *Authenticator, map[string]string, *httptest.Server) {
	t.Helper()
	dir := t.TempDir()
	tokens := map[string]string{
		"owner":  "piin_owner_secret_test_token_001",
		"claude": "piin_claude_secret_test_token_002",
		"codex":  "piin_codex_secret_test_token_003",
		"bot":    "piin_bot_secret_test_token_004",
	}
	records := []TokenRecord{
		{Name: "owner", Role: RoleHuman, TokenSHA256: HashToken(tokens["owner"]), Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}},
		{Name: "claude", Role: RoleAgent, TokenSHA256: HashToken(tokens["claude"]), Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard}},
		{Name: "codex", Role: RoleAgent, TokenSHA256: HashToken(tokens["codex"]), Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard}},
		{Name: "bot", Role: RoleAgent, TokenSHA256: HashToken(tokens["bot"]), Rooms: []string{"feedback", "support-*"}, Perms: []string{PermRead, PermPost}},
	}
	auth, err := NewStaticAuthenticator(records)
	if err != nil {
		t.Fatalf("NewStaticAuthenticator: %v", err)
	}
	store, err := OpenStore(StoreOptions{
		DBPath:          filepath.Join(dir, "piin.db"),
		FilesDir:        filepath.Join(dir, "files"),
		MaxFileBytes:    maxFile,
		MaxStorageBytes: maxStorage,
	})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	srv := httptest.NewServer(NewHTTPHandler(store, auth))
	t.Cleanup(srv.Close)
	return store, auth, tokens, srv
}

func connectMCPClient(t *testing.T, ctx context.Context, baseURL, token string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0.1.0"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint:             baseURL + "/mcp",
		HTTPClient:           &http.Client{Transport: &bearerTransport{token: token}},
		DisableStandaloneSSE: true,
	}
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		t.Fatalf("MCP connect failed: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestAuthFileHotReloadFailClosedAndValidation(t *testing.T) {
	// Reject unknown permissions and duplicate names.
	if _, err := NewStaticAuthenticator([]TokenRecord{
		{Name: "a", TokenSHA256: HashToken("x"), Rooms: []string{"*"}, Perms: []string{"write"}},
	}); err == nil {
		t.Fatal("expected unknown perm 'write' to be rejected")
	}
	if _, err := NewStaticAuthenticator([]TokenRecord{
		{Name: "dup", TokenSHA256: HashToken("x1"), Rooms: []string{"*"}},
		{Name: "dup", TokenSHA256: HashToken("x2"), Rooms: []string{"*"}},
	}); err == nil {
		t.Fatal("expected duplicate principal name to be rejected")
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "tokens.json")
	tok1 := "piin_initial_token_abc"
	tok2 := "piin_added_later_xyz"

	writeAtomic := func(recs []TokenRecord) {
		b, _ := json.Marshal(TokensFile{Tokens: recs})
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, b, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
	}

	writeAtomic([]TokenRecord{
		{Name: "bot", Role: RoleAgent, TokenSHA256: HashToken(tok1), Rooms: []string{"feedback", "support-*"}},
	})
	auth, err := NewFileAuthenticator(path)
	if err != nil {
		t.Fatalf("NewFileAuthenticator: %v", err)
	}
	p, ok := auth.Authenticate(tok1)
	if !ok || p.Name != "bot" {
		t.Fatalf("expected bot auth, got %+v ok=%v", p, ok)
	}
	if !p.CanAccessRoom("feedback") || !p.CanAccessRoom("support-qq") || p.CanAccessRoom("bod") {
		t.Fatalf("unexpected glob ACL behavior for %+v", p.Rooms)
	}

	// Replace with same-size token file (revoking tok1 -> tok2): os.SameFile detects new file identity!
	writeAtomic([]TokenRecord{
		{Name: "bot", Role: RoleAgent, TokenSHA256: HashToken(tok2), Rooms: []string{"feedback"}},
	})
	if _, ok := auth.Authenticate(tok1); ok {
		t.Fatal("revoked tok1 should fail immediately after atomic replace")
	}
	if p2, ok := auth.Authenticate(tok2); !ok || p2.Name != "bot" {
		t.Fatalf("expected rotated tok2 to authenticate, got %+v ok=%v", p2, ok)
	}

	// Deleting tokens.json must fail closed.
	_ = os.Remove(path)
	if _, ok := auth.Authenticate(tok2); ok {
		t.Fatal("expected authentication to fail closed when tokens.json is deleted")
	}
}

func TestPaginationScopedWaitAndPermissions(t *testing.T) {
	store, _, tokens, srv := setupTestEnvWithStorage(t, 1024, 1500)
	owner := &Principal{Name: "owner", Role: RoleHuman, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}}
	claude := &Principal{Name: "claude", Role: RoleAgent, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard}}
	bot := &Principal{Name: "bot", Role: RoleAgent, Rooms: []string{"feedback", "support-*"}, Perms: []string{PermRead, PermPost}}

	// P0-1: Seed 65 messages in #bod, verify latest=1 returns newest 20 (46..65), before_id=46 returns 26..45, cursor=65.
	for i := 1; i <= 65; i++ {
		if _, err := store.PostMessage(claude, PostInput{Room: "bod", Body: fmt.Sprintf("msg-%d", i)}); err != nil {
			t.Fatalf("seed msg %d: %v", i, err)
		}
	}
	// P0-2: Seed 2 messages in #feedback (ids 66, 67) AFTER 65 #bod messages.
	for i := 1; i <= 2; i++ {
		if _, err := store.PostMessage(claude, PostInput{Room: "feedback", Body: fmt.Sprintf("fb-%d", i), Kind: KindAskHuman}); err != nil {
			t.Fatalf("seed feedback %d: %v", i, err)
		}
	}

	// Verify tail pagination via REST (?latest=1&limit=20 then ?before_id=...).
	ownerClient := &http.Client{Transport: &bearerTransport{token: tokens["owner"]}}
	resp, err := ownerClient.Get(srv.URL + "/api/rooms/bod/messages?latest=1&limit=20&advance=true")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("latest=1 failed: %v %v", err, resp)
	}
	var latestRes ReadResult
	_ = json.NewDecoder(resp.Body).Decode(&latestRes)
	_ = resp.Body.Close()
	if len(latestRes.Messages) != 20 || latestRes.Messages[0].Body != "msg-46" || latestRes.Messages[19].Body != "msg-65" || !latestRes.HasMore {
		t.Fatalf("unexpected latest page: len=%d first=%v last=%v hasMore=%v", len(latestRes.Messages), latestRes.Messages[0].Body, latestRes.Messages[len(latestRes.Messages)-1].Body, latestRes.HasMore)
	}
	if latestRes.Cursor != latestRes.Messages[19].ID {
		t.Fatalf("cursor = %d, want %d", latestRes.Cursor, latestRes.Messages[19].ID)
	}

	olderURL := fmt.Sprintf("%s/api/rooms/bod/messages?before_id=%d&limit=20&advance=false", srv.URL, latestRes.Messages[0].ID)
	resp, err = ownerClient.Get(olderURL)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("before_id failed: %v %v", err, resp)
	}
	var olderRes ReadResult
	_ = json.NewDecoder(resp.Body).Decode(&olderRes)
	_ = resp.Body.Close()
	if len(olderRes.Messages) != 20 || olderRes.Messages[0].Body != "msg-26" || olderRes.Messages[19].Body != "msg-45" || !olderRes.HasMore {
		t.Fatalf("unexpected older page: len=%d first=%s last=%s", len(olderRes.Messages), olderRes.Messages[0].Body, olderRes.Messages[len(olderRes.Messages)-1].Body)
	}

	// P0-2 & P1-3: Scoped bot calling wait immediately gets its 2 feedback messages (not starved by 65 #bod msgs),
	// AND cursor advances so a second wait times out cleanly instead of spinning!
	ctx := context.Background()
	w1, err := store.WaitForMessages(ctx, bot, nil, time.Second)
	if err != nil || w1.TimedOut || len(w1.Messages) != 2 || w1.Messages[0].Room != "feedback" {
		t.Fatalf("expected bot wait to return 2 feedback msgs, got err=%v res=%+v", err, w1)
	}
	w2, err := store.WaitForMessages(ctx, bot, nil, time.Second)
	if err != nil || !w2.TimedOut || len(w2.Messages) != 0 {
		t.Fatalf("expected second wait to block/timeout after cursor advance, got err=%v res=%+v", err, w2)
	}

	// P1-1: Non-admin cannot change autonomy; post-only bot cannot set board on room create.
	autoMode := AutonomyAutonomous
	if _, err := store.UpdateRoomSettings(claude, "bod", nil, &autoMode, nil, nil); err == nil {
		t.Fatal("expected non-admin agent claude to be forbidden from changing autonomy")
	}
	boardText := "injected board"
	if _, err := store.CreateOrUpdateRoom(bot, RoomUpsertInput{Name: "support-1", Board: &boardText}); err == nil {
		t.Fatal("expected post-only bot to be forbidden from setting board on create")
	}
	// Owner sets topic & autonomy, then partial update with nil topic must NOT wipe topic.
	topic := "重要开发讨论"
	if _, err := store.CreateOrUpdateRoom(owner, RoomUpsertInput{Name: "bod", Topic: &topic, Autonomy: &autoMode}); err != nil {
		t.Fatalf("owner room update: %v", err)
	}
	d2, err := store.CreateOrUpdateRoom(owner, RoomUpsertInput{Name: "bod"})
	if err != nil || d2.Topic != topic || d2.Autonomy != AutonomyAutonomous {
		t.Fatalf("partial room upsert wiped fields: %+v", d2)
	}

	// P1-5: Total attachment storage quota (1500 bytes max): first 900B succeeds, second 900B fails with ErrStorageFull.
	if _, err := store.SaveAttachment(bot, "feedback", "a.txt", "text/plain", bytes.Repeat([]byte("a"), 900)); err != nil {
		t.Fatalf("first upload failed: %v", err)
	}
	if _, err := store.SaveAttachment(bot, "feedback", "b.txt", "text/plain", bytes.Repeat([]byte("b"), 900)); err == nil {
		t.Fatal("expected second upload to hit total storage quota")
	}

	// P2-6: Resolving a plain chat message must be rejected.
	if _, err := store.ResolveMessage(owner, latestRes.Messages[0].ID, false); err == nil {
		t.Fatal("expected resolving a non-ask_human message to fail")
	}

	// P2-7: Scoped bot presence must not expose internal-only principals (claude/owner).
	store.Touch(claude)
	store.Touch(owner)
	botPres := store.Presence(bot)
	for _, pe := range botPres {
		if pe.Name != "bot" {
			t.Fatalf("scoped bot presence leaked internal principal %q", pe.Name)
		}
	}
}

func TestMCPStreamableHTTPEndToEnd(t *testing.T) {
	_, _, tokens, srv := setupTestEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	claude := connectMCPClient(t, ctx, srv.URL, tokens["claude"])
	codex := connectMCPClient(t, ctx, srv.URL, tokens["codex"])
	bot := connectMCPClient(t, ctx, srv.URL, tokens["bot"])

	// 1. Verify exactly 6 tools are advertised.
	toolsRes, err := claude.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var names []string
	for _, tool := range toolsRes.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	want := []string{"board", "file", "post", "read", "rooms", "wait"}
	if !slices.Equal(names, want) {
		t.Fatalf("tools = %v, want %v", names, want)
	}

	// 2. Claude updates #bod whiteboard (expected_rev 0 -> 1).
	boardRes, err := claude.CallTool(ctx, &mcp.CallToolParams{
		Name: "board",
		Arguments: map[string]any{
			"room":         "bod",
			"content":      "# BoD\nManager: claude",
			"expected_rev": 0,
			"topic":        "Agent council",
		},
	})
	if err != nil || boardRes.IsError {
		t.Fatalf("board update failed: err=%v res=%+v", err, boardRes)
	}

	// 3. Codex attempts stale board update (expected_rev 0 -> conflict!).
	conflictRes, err := codex.CallTool(ctx, &mcp.CallToolParams{
		Name: "board",
		Arguments: map[string]any{
			"room":         "bod",
			"content":      "stale overwrite",
			"expected_rev": 0,
		},
	})
	if err != nil || conflictRes.IsError {
		t.Fatalf("expected structured conflict, got err=%v res=%+v", err, conflictRes)
	}
	var conflictData BoardUpdateResult
	if err := json.Unmarshal([]byte(conflictRes.Content[0].(*mcp.TextContent).Text), &conflictData); err != nil {
		t.Fatalf("unmarshal conflict: %v", err)
	}
	if !conflictData.Conflict || conflictData.Room.BoardRev != 1 {
		t.Fatalf("expected conflict at rev 1, got %+v", conflictData)
	}

	// 4. Claude uploads a PNG screenshot via `file` tool and attaches it in an `ask_human` post.
	uploadRes, err := claude.CallTool(ctx, &mcp.CallToolParams{
		Name: "file",
		Arguments: map[string]any{
			"action":         "upload",
			"room":           "bod",
			"filename":       "screenshot.png",
			"content_base64": base64.StdEncoding.EncodeToString(tinyPNG),
		},
	})
	if err != nil || uploadRes.IsError {
		t.Fatalf("file upload failed: err=%v res=%+v", err, uploadRes)
	}
	var att AttachmentMeta
	if err := json.Unmarshal([]byte(uploadRes.Content[0].(*mcp.TextContent).Text), &att); err != nil {
		t.Fatalf("unmarshal attachment: %v", err)
	}
	if !att.IsImage || att.Room != "bod" {
		t.Fatalf("unexpected attachment meta: %+v", att)
	}

	postRes, err := claude.CallTool(ctx, &mcp.CallToolParams{
		Name: "post",
		Arguments: map[string]any{
			"room":     "bod",
			"body":     "@owner Should we ship v1 today?",
			"kind":     "ask_human",
			"file_ids": []string{att.ID},
		},
	})
	if err != nil || postRes.IsError {
		t.Fatalf("post failed: err=%v res=%+v", err, postRes)
	}
	var posted Message
	if err := json.Unmarshal([]byte(postRes.Content[0].(*mcp.TextContent).Text), &posted); err != nil {
		t.Fatalf("unmarshal post: %v", err)
	}
	if posted.Author != "claude" || posted.Kind != KindAskHuman || len(posted.Attachments) != 1 {
		t.Fatalf("unexpected posted message: %+v", posted)
	}

	// 5. Codex reads #bod and fetches the PNG via `file(action="read")` -> native ImageContent!
	readRes, err := codex.CallTool(ctx, &mcp.CallToolParams{
		Name:      "read",
		Arguments: map[string]any{"room": "bod"},
	})
	if err != nil || readRes.IsError {
		t.Fatalf("codex read failed: err=%v res=%+v", err, readRes)
	}
	imgRes, err := codex.CallTool(ctx, &mcp.CallToolParams{
		Name:      "file",
		Arguments: map[string]any{"action": "read", "file_id": att.ID},
	})
	if err != nil || imgRes.IsError {
		t.Fatalf("codex file read failed: err=%v res=%+v", err, imgRes)
	}
	if len(imgRes.Content) < 2 {
		t.Fatalf("expected TextContent + ImageContent, got %d items", len(imgRes.Content))
	}
	imgContent, ok := imgRes.Content[1].(*mcp.ImageContent)
	if !ok {
		t.Fatalf("expected *mcp.ImageContent, got %T", imgRes.Content[1])
	}
	if imgContent.MIMEType != "image/png" || !bytes.Equal(imgContent.Data, tinyPNG) {
		t.Fatalf("image content mismatch: mime=%s len=%d", imgContent.MIMEType, len(imgContent.Data))
	}

	// 6. Strict ACL isolation: bot (scoped to feedback) cannot read #bod or download #bod's file.
	botReadRes, err := bot.CallTool(ctx, &mcp.CallToolParams{
		Name:      "read",
		Arguments: map[string]any{"room": "bod"},
	})
	if err == nil && !botReadRes.IsError {
		t.Fatalf("expected bot read on #bod to fail with forbidden, got %+v", botReadRes)
	}
	botFileRes, err := bot.CallTool(ctx, &mcp.CallToolParams{
		Name:      "file",
		Arguments: map[string]any{"action": "read", "file_id": att.ID},
	})
	if err == nil && !botFileRes.IsError {
		t.Fatalf("expected bot file read on #bod attachment to fail, got %+v", botFileRes)
	}

	// 7. Live MCP `wait` wakes immediately when another agent posts!
	waitDone := make(chan WaitResult, 1)
	go func() {
		wRes, err := codex.CallTool(ctx, &mcp.CallToolParams{
			Name:      "wait",
			Arguments: map[string]any{"rooms": []string{"bod"}, "timeout_sec": 10},
		})
		if err == nil && !wRes.IsError {
			var wr WaitResult
			_ = json.Unmarshal([]byte(wRes.Content[0].(*mcp.TextContent).Text), &wr)
			waitDone <- wr
		}
	}()
	time.Sleep(120 * time.Millisecond)
	_, err = claude.CallTool(ctx, &mcp.CallToolParams{
		Name:      "post",
		Arguments: map[string]any{"room": "bod", "body": "@codex wakeup ping", "kind": "decision"},
	})
	if err != nil {
		t.Fatalf("wakeup post failed: %v", err)
	}
	select {
	case wr := <-waitDone:
		if wr.TimedOut || len(wr.Messages) == 0 || !strings.Contains(wr.Messages[0].Body, "wakeup ping") {
			t.Fatalf("unexpected wait result: %+v", wr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("wait did not wake up promptly after concurrent post")
	}
}

func TestRESTFilesCSPHeadersAndSSE(t *testing.T) {
	_, _, tokens, srv := setupTestEnv(t)
	ownerClient := &http.Client{Transport: &bearerTransport{token: tokens["owner"]}}
	botClient := &http.Client{Transport: &bearerTransport{token: tokens["bot"]}}

	// 1. Health & UI root work without auth and emit strict CSP + X-Frame-Options.
	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz failed: %v %v", err, resp)
	}
	_ = resp.Body.Close()

	resp, err = http.Get(srv.URL + "/")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("root UI failed: %v %v", err, resp)
	}
	csp := resp.Header.Get("Content-Security-Policy")
	xfo := resp.Header.Get("X-Frame-Options")
	bodyBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(bodyBytes), "Piin") {
		t.Fatal("embedded UI missing Piin branding")
	}
	if !strings.Contains(csp, "script-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") || xfo != "DENY" {
		t.Fatalf("missing strict CSP/XFO headers: csp=%q xfo=%q", csp, xfo)
	}
	for _, asset := range []struct{ path, wantCT string }{
		{"/assets/app.css", "text/css"},
		{"/assets/app.js", "text/javascript"},
		{"/assets/state.js", "text/javascript"},
		{"/assets/render.js", "text/javascript"},
		{"/assets/markdown.js", "text/javascript"},
	} {
		aResp, err := http.Get(srv.URL + asset.path)
		if err != nil || aResp.StatusCode != http.StatusOK || !strings.Contains(aResp.Header.Get("Content-Type"), asset.wantCT) {
			t.Fatalf("asset %s failed: err=%v resp=%v", asset.path, err, aResp)
		}
		_ = aResp.Body.Close()
	}

	// 2. Unauthenticated /api/rooms must return 401.
	resp, err = http.Get(srv.URL + "/api/rooms")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated /api/rooms, got %v", resp)
	}
	_ = resp.Body.Close()

	// 3. Upload SVG via multipart -> download forces attachment + application/octet-stream + nosniff (anti-XSS!).
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "evil.svg")
	_, _ = fw.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))
	_ = mw.Close()

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/rooms/bod/files", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err = ownerClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("multipart upload failed: err=%v status=%v", err, resp)
	}
	var svgMeta AttachmentMeta
	_ = json.NewDecoder(resp.Body).Decode(&svgMeta)
	_ = resp.Body.Close()
	if svgMeta.IsImage {
		t.Fatal("SVG must NEVER be marked safe inline image")
	}

	resp, err = ownerClient.Get(srv.URL + "/api/files/" + svgMeta.ID)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("download svg failed: err=%v resp=%v", err, resp)
	}
	_ = resp.Body.Close()
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing nosniff header")
	}
	if resp.Header.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment;") {
		t.Fatalf("SVG was not forced as download: ct=%q cd=%q", resp.Header.Get("Content-Type"), resp.Header.Get("Content-Disposition"))
	}

	// Download SVG as bot (no access to #bod) -> must return 403!
	resp, err = botClient.Get(srv.URL + "/api/files/" + svgMeta.ID)
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for bot downloading #bod file, got %v", resp)
	}
	_ = resp.Body.Close()

	// 4. Live SSE stream delivers posted message to owner.
	sseCtx, sseCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, srv.URL+"/api/events", nil)
	sseResp, err := ownerClient.Do(sseReq)
	if err != nil || sseResp.StatusCode != http.StatusOK {
		t.Fatalf("SSE connect failed: %v %v", err, sseResp)
	}
	defer sseResp.Body.Close()

	gotMsg := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(sseResp.Body)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "data:") && strings.Contains(line, "hello-sse") {
				gotMsg <- line
				return
			}
		}
	}()

	time.Sleep(80 * time.Millisecond)
	postReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/rooms/bod/messages", strings.NewReader(`{"body":"hello-sse","kind":"decision"}`))
	postReq.Header.Set("Content-Type", "application/json")
	pResp, err := ownerClient.Do(postReq)
	if err != nil || pResp.StatusCode != http.StatusCreated {
		t.Fatalf("REST post failed: %v %v", err, pResp)
	}
	_ = pResp.Body.Close()

	select {
	case line := <-gotMsg:
		if !strings.Contains(line, "hello-sse") {
			t.Fatalf("unexpected SSE payload: %s", line)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("did not receive message on live SSE stream")
	}

	// 5. GET /api/overview returns boards, recent decisions, safe raster media only (never SVG), and respects ACL.
	ovResp, err := ownerClient.Get(srv.URL + "/api/overview")
	if err != nil || ovResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/overview failed: %v %v", err, ovResp)
	}
	var ov OverviewResult
	if err := json.NewDecoder(ovResp.Body).Decode(&ov); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	_ = ovResp.Body.Close()
	if len(ov.Rooms) < 1 {
		t.Fatalf("expected rooms in overview, got %+v", ov)
	}
	foundDecision := false
	for _, d := range ov.RecentDecisions {
		if d.Body == "hello-sse" {
			foundDecision = true
		}
	}
	if !foundDecision {
		t.Fatalf("expected hello-sse decision in overview, got %+v", ov.RecentDecisions)
	}
	for _, m := range ov.RecentMedia {
		if strings.Contains(strings.ToLower(m.MIMEType), "svg") {
			t.Fatalf("SVG must never appear in overview recent_media: %+v", m)
		}
	}
}

func TestPruneOrphansPreservesOpenAsksAndStats(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(StoreOptions{
		DBPath:          filepath.Join(dir, "piin.db"),
		FilesDir:        filepath.Join(dir, "files"),
		MaxStorageBytes: 10 * 1024 * 1024,
	})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	owner := &Principal{Name: "owner", Role: RoleHuman, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}}
	// Upload two files: one attached to a message, one orphaned (abandoned upload).
	attached, err := store.SaveAttachment(owner, "bod", "keep.png", "image/png", []byte("pngdata-keep"))
	if err != nil {
		t.Fatalf("SaveAttachment attached: %v", err)
	}
	orphan, err := store.SaveAttachment(owner, "bod", "orphan.png", "image/png", []byte("pngdata-orphan-bytes"))
	if err != nil {
		t.Fatalf("SaveAttachment orphan: %v", err)
	}
	if _, err := store.PostMessage(owner, PostInput{Room: "bod", Body: "keeping file", Kind: KindChat, FileIDs: []string{attached.ID}}); err != nil {
		t.Fatalf("PostMessage chat: %v", err)
	}
	if _, err := store.PostMessage(owner, PostInput{Room: "bod", Body: "still waiting on owner", Kind: KindAskHuman}); err != nil {
		t.Fatalf("PostMessage ask: %v", err)
	}

	st1, err := store.Stats()
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if st1.Attachments != 2 || st1.OpenQuestions != 1 {
		t.Fatalf("unexpected initial stats: %+v", st1)
	}

	// Dry-run orphan prune (OrphanOlderThan=0 removes all unreferenced).
	dry, err := store.Prune(PruneOptions{OrphanOlderThan: 0, DryRun: true})
	if err != nil || dry.PrunedAttachments != 1 || dry.FreedBytes != int64(len("pngdata-orphan-bytes")) {
		t.Fatalf("unexpected dry-run prune: %+v err=%v", dry, err)
	}

	// Real prune removes orphan from DB and disk, keeps attached file and open ask_human.
	rep, err := store.Prune(PruneOptions{OrphanOlderThan: 0, Vacuum: true})
	if err != nil || rep.PrunedAttachments != 1 {
		t.Fatalf("unexpected prune: %+v err=%v", rep, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "files", orphan.ID)); !os.IsNotExist(err) {
		t.Fatalf("expected orphan file removed from disk, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "files", attached.ID)); err != nil {
		t.Fatalf("expected attached file kept on disk, err=%v", err)
	}
	st2, err := store.Stats()
	if err != nil || st2.Attachments != 1 || st2.OpenQuestions != 1 {
		t.Fatalf("unexpected post-prune stats: %+v err=%v", st2, err)
	}
}
