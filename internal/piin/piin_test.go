package piin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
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
		DBPath:       filepath.Join(dir, "piin.db"),
		FilesDir:     filepath.Join(dir, "files"),
		MaxFileBytes: 2 * 1024 * 1024,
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

func TestAuthFileHotReloadAndGlobACL(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tokens.json")
	tok1 := "piin_initial_token_abc"
	tok2 := "piin_added_later_xyz"

	write := func(recs []TokenRecord) {
		b, _ := json.Marshal(TokensFile{Tokens: recs})
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		// Bump mtime distinctly for Windows filesystem timestamp granularity.
		future := time.Now().Add(2 * time.Second)
		_ = os.Chtimes(path, future, future)
	}

	write([]TokenRecord{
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
	if _, ok := auth.Authenticate(tok2); ok {
		t.Fatal("tok2 should not authenticate before hot reload")
	}

	// Add tok2 to file and verify immediate hot reload.
	write([]TokenRecord{
		{Name: "bot", Role: RoleAgent, TokenSHA256: HashToken(tok1), Rooms: []string{"feedback"}},
		{Name: "claude", Role: RoleAgent, TokenSHA256: HashToken(tok2), Rooms: []string{"*"}},
	})
	p2, ok := auth.Authenticate(tok2)
	if !ok || p2.Name != "claude" {
		t.Fatalf("expected hot-reloaded claude, got %+v ok=%v", p2, ok)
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

func TestRESTFilesXSSHeadersAndSSE(t *testing.T) {
	_, _, tokens, srv := setupTestEnv(t)
	ownerClient := &http.Client{Transport: &bearerTransport{token: tokens["owner"]}}
	botClient := &http.Client{Transport: &bearerTransport{token: tokens["bot"]}}

	// 1. Health & UI root work without auth.
	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz failed: %v %v", err, resp)
	}
	_ = resp.Body.Close()

	resp, err = http.Get(srv.URL + "/")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("root UI failed: %v %v", err, resp)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(bodyBytes), "Piin") {
		t.Fatal("embedded UI missing Piin branding")
	}

	// 2. Unauthenticated /api/rooms must return 401.
	resp, err = http.Get(srv.URL + "/api/rooms")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated /api/rooms, got %v", resp)
	}
	_ = resp.Body.Close()

	// 3. Upload SVG via multipart -> download must force attachment + application/octet-stream + nosniff (anti-XSS!).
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

	// Download SVG as owner -> verify safe anti-XSS headers.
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
}
