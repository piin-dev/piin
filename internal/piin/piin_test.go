package piin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
		{Name: "bot", Role: RoleAgent, TokenSHA256: HashToken(tokens["bot"]), Rooms: []string{"support/feedback", "support/*"}, Perms: []string{PermRead, PermPost}},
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
		{Name: "bot", Role: RoleAgent, TokenSHA256: HashToken(tok1), Rooms: []string{"support/feedback", "support/*"}},
	})
	auth, err := NewFileAuthenticator(path)
	if err != nil {
		t.Fatalf("NewFileAuthenticator: %v", err)
	}
	p, ok := auth.Authenticate(tok1)
	if !ok || p.Name != "bot" {
		t.Fatalf("expected bot auth, got %+v ok=%v", p, ok)
	}
	if !p.CanAccessRoom("support/feedback") || !p.CanAccessRoom("support/qq") || p.CanAccessRoom("boa/main") {
		t.Fatalf("unexpected glob ACL behavior for %+v", p.Rooms)
	}

	// Replace with same-size token file (revoking tok1 -> tok2): os.SameFile detects new file identity!
	writeAtomic([]TokenRecord{
		{Name: "bot", Role: RoleAgent, TokenSHA256: HashToken(tok2), Rooms: []string{"support/feedback"}},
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

func TestSearchOlderMatchesWithinAccess(t *testing.T) {
	store, _, tokens, srv := setupTestEnv(t)
	author := &Principal{Name: "claude", Role: RoleAgent, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost}}
	post := func(room, kind string) int64 {
		t.Helper()
		msg, err := store.PostMessage(author, PostInput{Room: room, Body: "Review 搜索", Kind: kind})
		if err != nil {
			t.Fatal(err)
		}
		return msg.ID
	}
	const room = "support/feedback"
	first := post(room, KindAskHuman)
	post(room, KindChat)
	last := post(room, KindAskHuman)
	post("boa/main", KindAskHuman)
	client := &http.Client{Transport: &bearerTransport{token: tokens["bot"]}}
	search := func(filter string, status int) ([]Message, bool) {
		t.Helper()
		resp, err := client.Get(srv.URL + "/api/search?q=review&limit=1&kind=ask_human" + filter)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != status {
			t.Fatalf("filter %s returned %d, want %d", filter, resp.StatusCode, status)
		}
		var page struct {
			Messages []Message `json:"messages"`
			HasMore  bool      `json:"has_more"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
			t.Fatal(err)
		}
		return page.Messages, page.HasMore
	}
	page, more := search("", http.StatusOK)
	if len(page) != 1 || page[0].ID != last || !more {
		t.Fatalf("first page = %v, more = %t", page, more)
	}
	post(room, KindAskHuman)
	page, more = search(fmt.Sprintf("&room=%s&before_id=%d", room, last), http.StatusOK)
	if len(page) != 1 || page[0].ID != first || more {
		t.Fatalf("second page = %v, more = %t", page, more)
	}
	search("&room=boa/main", http.StatusForbidden)
	for _, bad := range []string{"0", "-1", "invalid"} {
		search("&before_id="+bad, http.StatusBadRequest)
	}
}

func TestReadAcknowledgesOnlyDisplayedRevisionAndMessages(t *testing.T) {
	store, _, tokens, srv := setupTestEnv(t)
	writer := &Principal{Name: "owner", Role: RoleHuman, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard}}
	reader := &Principal{Name: "codex", Role: RoleAgent, Rooms: []string{"*"}, Perms: []string{PermRead}}
	const room = "atlas/main"
	board := "first"
	if _, err := store.CreateOrUpdateRoom(writer, RoomUpsertInput{Name: room, Board: &board}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateBoard(writer, room, "new revision", 1); err != nil {
		t.Fatal(err)
	}
	msg, err := store.PostMessage(writer, PostInput{Room: room, Body: "arrived after the empty room loaded"})
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &bearerTransport{token: tokens["codex"]}}
	resp, err := client.Post(srv.URL+"/api/rooms/"+room+"/read", "application/json",
		strings.NewReader(`{"last_read_id":0,"board_rev":1}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	got, err := store.ReadRoom(reader, room, ReadOptions{})
	if resp.StatusCode != http.StatusOK || err != nil || !got.BoardChanged || got.Cursor != 0 || len(got.Messages) != 1 || got.Messages[0].ID != msg.ID {
		t.Fatalf("newer content must remain unread: status=%d result=%+v err=%v", resp.StatusCode, got, err)
	}
	if cursor, err := store.MarkRead(reader, room, 0); err != nil || cursor != msg.ID {
		t.Fatalf("legacy mark through latest: %d, %v", cursor, err)
	}
}

func TestUnreadMentionTargetOutsidePage(t *testing.T) {
	store, auth, tokens, srv := setupTestEnv(t)
	reader, _ := auth.Authenticate(tokens["owner"])
	peer, _ := auth.Authenticate(tokens["codex"])
	const room = "team/review"
	post := func(who *Principal, room, body string) int64 {
		t.Helper()
		m, err := store.PostMessage(who, PostInput{Room: room, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		return m.ID
	}
	post(peer, "team/main", "@owner wrong room")
	post(reader, room, "@owner @all own post")
	post(peer, room, "`@owner` and `@all` are examples")
	first := post(peer, room, "@OwNeR please review")
	second := post(peer, room, "@all and @owner")
	last := post(peer, room, "tail")
	read := func(as string, include bool, status int) ReadResult {
		t.Helper()
		url := srv.URL + "/api/rooms/" + room + "/messages?latest=1&limit=1&advance=false"
		if include {
			url += "&include=first_unread_mention"
		}
		client := &http.Client{Transport: &bearerTransport{token: tokens[as]}}
		resp, err := client.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != status {
			t.Fatalf("read as %s: got %d, want %d", as, resp.StatusCode, status)
		}
		var data ReadResult
		if status == 200 {
			if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
				t.Fatal(err)
			}
		}
		return data
	}
	read("bot", true, http.StatusForbidden)
	if got := read("owner", false, 200); got.FirstUnreadMentionID != 0 {
		t.Fatalf("unexpected opt-in data: %+v", got)
	}
	if got := read("owner", true, 200); got.FirstUnreadMentionID != first || got.Cursor != 0 ||
		len(got.Messages) != 1 || got.Messages[0].ID != last || !got.HasMore {
		t.Fatalf("tail and first mention should be independent: %+v", got)
	}
	if _, err := store.MarkRead(reader, room, first); err != nil {
		t.Fatal(err)
	}
	if got := read("owner", true, 200); got.FirstUnreadMentionID != second || got.Cursor != first {
		t.Fatalf("second mention missing: %+v", got)
	}
	if _, err := store.DeleteMessage(peer, second); err != nil {
		t.Fatal(err)
	}
	if got := read("owner", true, 200); got.FirstUnreadMentionID != 0 || got.Cursor != first {
		t.Fatalf("deleted mention retained or cursor advanced: %+v", got)
	}
}

func TestPaginationScopedWaitAndPermissions(t *testing.T) {
	store, _, tokens, srv := setupTestEnvWithStorage(t, 1024, 1500)
	owner := &Principal{Name: "owner", Role: RoleHuman, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}}
	claude := &Principal{Name: "claude", Role: RoleAgent, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard}}
	bot := &Principal{Name: "bot", Role: RoleAgent, Rooms: []string{"support/feedback", "support/*"}, Perms: []string{PermRead, PermPost}}

	// P0-1: Seed 65 messages in #boa/main, verify latest=1 returns newest 20 (46..65), before_id=46 returns 26..45, cursor=65.
	for i := 1; i <= 65; i++ {
		if _, err := store.PostMessage(claude, PostInput{Room: "boa/main", Body: fmt.Sprintf("msg-%d", i)}); err != nil {
			t.Fatalf("seed msg %d: %v", i, err)
		}
	}
	// P0-2: Seed 2 messages in #support/feedback (ids 66, 67) AFTER 65 #boa/main messages.
	for i := 1; i <= 2; i++ {
		if _, err := store.PostMessage(claude, PostInput{Room: "support/feedback", Body: fmt.Sprintf("fb-%d", i), Kind: KindAskHuman}); err != nil {
			t.Fatalf("seed feedback %d: %v", i, err)
		}
	}

	// Verify tail pagination via REST (?latest=1&limit=20 then ?before_id=...).
	ownerClient := &http.Client{Transport: &bearerTransport{token: tokens["owner"]}}
	resp, err := ownerClient.Get(srv.URL + "/api/rooms/boa/main/messages?latest=1&limit=20&advance=true")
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

	olderURL := fmt.Sprintf("%s/api/rooms/boa/main/messages?before_id=%d&limit=20&advance=false", srv.URL, latestRes.Messages[0].ID)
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

	// P0-2 & P1-3: Scoped bot calling wait immediately gets its 2 feedback messages (not starved by 65 #boa/main msgs),
	// AND cursor advances so a second wait times out cleanly instead of spinning!
	ctx := context.Background()
	w1, err := store.WaitForMessages(ctx, bot, nil, time.Second)
	if err != nil || w1.TimedOut || len(w1.Messages) != 2 || w1.Messages[0].Room != "support/feedback" {
		t.Fatalf("expected bot wait to return 2 feedback msgs, got err=%v res=%+v", err, w1)
	}
	w2, err := store.WaitForMessages(ctx, bot, nil, time.Second)
	if err != nil || !w2.TimedOut || len(w2.Messages) != 0 {
		t.Fatalf("expected second wait to block/timeout after cursor advance, got err=%v res=%+v", err, w2)
	}

	// P1-1: Non-admin cannot change autonomy; post-only bot cannot set board on room create.
	autoMode := AutonomyAutonomous
	if _, err := store.UpdateRoomSettings(claude, "boa/main", nil, &autoMode, nil, nil); err == nil {
		t.Fatal("expected non-admin agent claude to be forbidden from changing autonomy")
	}
	boardText := "injected board"
	if _, err := store.CreateOrUpdateRoom(bot, RoomUpsertInput{Name: "support/t1", Board: &boardText}); err == nil {
		t.Fatal("expected post-only bot to be forbidden from setting board on create")
	}
	// Owner sets topic & autonomy, then partial update with nil topic must NOT wipe topic.
	topic := "重要开发讨论"
	if _, err := store.CreateOrUpdateRoom(owner, RoomUpsertInput{Name: "boa/main", Topic: &topic, Autonomy: &autoMode}); err != nil {
		t.Fatalf("owner room update: %v", err)
	}
	d2, err := store.CreateOrUpdateRoom(owner, RoomUpsertInput{Name: "boa/main"})
	if err != nil || d2.Topic != topic || d2.Autonomy != AutonomyAutonomous {
		t.Fatalf("partial room upsert wiped fields: %+v", d2)
	}

	// P1-5: Total attachment storage quota (1500 bytes max): first 900B succeeds, second 900B fails with ErrStorageFull.
	if _, err := store.SaveAttachment(bot, "support/feedback", "a.txt", "text/plain", bytes.Repeat([]byte("a"), 900)); err != nil {
		t.Fatalf("first upload failed: %v", err)
	}
	if _, err := store.SaveAttachment(bot, "support/feedback", "b.txt", "text/plain", bytes.Repeat([]byte("b"), 900)); err == nil {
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
	uiEntries, err := fs.ReadDir(embeddedUIFS, "ui")
	if err != nil {
		t.Fatalf("read embedded ui dir: %v", err)
	}
	checkedAssets := 0
	for _, entry := range uiEntries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name == "index.html" {
			aResp, err := http.Get(srv.URL + "/assets/index.html")
			if err != nil || aResp.StatusCode != http.StatusNotFound {
				t.Fatalf("expected 404 for /assets/index.html, got err=%v resp=%v", err, aResp)
			}
			_ = aResp.Body.Close()
			continue
		}
		var wantCT string
		switch filepath.Ext(name) {
		case ".css":
			wantCT = "text/css"
		case ".js":
			wantCT = "text/javascript"
		default:
			continue
		}
		aResp, err := http.Get(srv.URL + "/assets/" + name)
		if err != nil || aResp.StatusCode != http.StatusOK ||
			!strings.Contains(aResp.Header.Get("Content-Type"), wantCT) ||
			aResp.Header.Get("Cache-Control") != "no-cache" {
			t.Fatalf("asset /assets/%s failed: err=%v status=%v ct=%q cc=%q", name, err, aResp.StatusCode, aResp.Header.Get("Content-Type"), aResp.Header.Get("Cache-Control"))
		}
		_ = aResp.Body.Close()
		checkedAssets++
	}
	if checkedAssets < 18 {
		t.Fatalf("expected at least 18 embedded JS/CSS assets, checked %d", checkedAssets)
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

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/rooms/boa/main/files", &buf)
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
	postReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/rooms/boa/main/messages", strings.NewReader(`{"body":"hello-sse","kind":"chat"}`))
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

	// 5. GET /api/overview returns boards, members, safe raster media only (never SVG), and respects ACL.
	ovResp, err := ownerClient.Get(srv.URL + "/api/overview")
	if err != nil || ovResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/overview failed: %v %v", err, ovResp)
	}
	var ov OverviewResult
	if err := json.NewDecoder(ovResp.Body).Decode(&ov); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	_ = ovResp.Body.Close()
	if len(ov.Rooms) < 1 || len(ov.Members) < 1 {
		t.Fatalf("expected rooms and members in overview, got %+v", ov)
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
	attached, err := store.SaveAttachment(owner, "boa/main", "keep.png", "image/png", []byte("pngdata-keep"))
	if err != nil {
		t.Fatalf("SaveAttachment attached: %v", err)
	}
	orphan, err := store.SaveAttachment(owner, "boa/main", "orphan.png", "image/png", []byte("pngdata-orphan-bytes"))
	if err != nil {
		t.Fatalf("SaveAttachment orphan: %v", err)
	}
	if _, err := store.PostMessage(owner, PostInput{Room: "boa/main", Body: "keeping file", Kind: KindChat, FileIDs: []string{attached.ID}}); err != nil {
		t.Fatalf("PostMessage chat: %v", err)
	}
	if _, err := store.PostMessage(owner, PostInput{Room: "boa/main", Body: "still waiting on owner", Kind: KindAskHuman}); err != nil {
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
