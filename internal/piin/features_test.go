package piin

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLegacyDBMigration(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "piin.db")

	// Simulate an existing v0.2.1 SQLite DB without rooms.project, rooms.lead_agent, or messages.edited_at.
	rawDB, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath))
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	_, err = rawDB.Exec(`
CREATE TABLE rooms (
	name TEXT PRIMARY KEY,
	topic TEXT NOT NULL DEFAULT '',
	autonomy TEXT NOT NULL DEFAULT 'ask-on-major',
	board TEXT NOT NULL DEFAULT '',
	board_rev INTEGER NOT NULL DEFAULT 0,
	board_updated_by TEXT NOT NULL DEFAULT '',
	board_updated_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);
CREATE TABLE messages (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	room TEXT NOT NULL REFERENCES rooms(name) ON DELETE CASCADE,
	author TEXT NOT NULL,
	kind TEXT NOT NULL DEFAULT 'chat',
	body TEXT NOT NULL,
	mentions_json TEXT NOT NULL DEFAULT '[]',
	file_ids_json TEXT NOT NULL DEFAULT '[]',
	resolved_by TEXT NOT NULL DEFAULT '',
	resolved_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);
INSERT INTO rooms (name, topic, autonomy, board, board_rev, created_at) VALUES ('boa/main', 'old topic', 'ask-on-major', '# old', 1, '2026-01-01T00:00:00Z');
INSERT INTO messages (room, author, kind, body, created_at) VALUES ('boa/main', 'owner', 'chat', 'legacy message', '2026-01-01T00:00:01Z');
`)
	_ = rawDB.Close()
	if err != nil {
		t.Fatalf("seed legacy db: %v", err)
	}

	store, err := OpenStore(StoreOptions{DBPath: dbPath})
	if err != nil {
		t.Fatalf("OpenStore on legacy db failed: %v", err)
	}
	defer store.Close()

	owner := &Principal{Name: "owner", Role: RoleHuman, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}}
	res, err := store.ReadRoom(owner, "boa/main", ReadOptions{Latest: true, Limit: 20})
	if err != nil {
		t.Fatalf("ReadRoom after migration: %v", err)
	}
	if len(res.Messages) != 1 || res.Messages[0].Body != "legacy message" || res.Room.Board != "# old" {
		t.Fatalf("unexpected migrated data: %+v", res)
	}

	// Updating new columns on migrated rows must work cleanly (legacy "via-lead" normalizes to "ask-on-major" + orthogonal lead_agent).
	proj := "Piin"
	mode := "via-lead"
	lead := "antigravity"
	updated, err := store.UpdateRoomSettings(owner, "boa/main", nil, &mode, &lead, &proj)
	if err != nil {
		t.Fatalf("UpdateRoomSettings after migration: %v", err)
	}
	if updated.Project != "Piin" || updated.Autonomy != AutonomyAskOnMajor || updated.LeadAgent != "antigravity" {
		t.Fatalf("unexpected updated room: %+v", updated)
	}

	editedBody := "migrated & edited"
	edited, err := store.EditMessage(owner, res.Messages[0].ID, &editedBody, nil)
	if err != nil {
		t.Fatalf("EditMessage after migration: %v", err)
	}
	if edited.Body != "migrated & edited" || edited.EditedAt == "" {
		t.Fatalf("unexpected edited message: %+v", edited)
	}
}

func TestViaLeadMultiProjectAndMessageModerationAPI(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(StoreOptions{DBPath: filepath.Join(dir, "piin.db")})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	ownerTok := "piin_owner_feat_test_token_123456"
	codexTok := "piin_codex_feat_test_token_123456"
	claudeTok := "piin_claude_feat_test_token_123456"
	tokensPath := filepath.Join(dir, "tokens.json")
	if err := WriteTokensAtomic(tokensPath, TokensFile{
		Tokens: []TokenRecord{
			{Name: "owner", Role: RoleHuman, TokenSHA256: HashToken(ownerTok), Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}},
			{Name: "codex", Role: RoleAgent, TokenSHA256: HashToken(codexTok), Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard}},
			{Name: "claude", Role: RoleAgent, TokenSHA256: HashToken(claudeTok), Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard}},
		},
	}); err != nil {
		t.Fatalf("WriteTokensAtomic: %v", err)
	}
	auth, err := NewFileAuthenticator(tokensPath)
	if err != nil {
		t.Fatalf("NewFileAuthenticator: %v", err)
	}

	var restarted atomic.Bool
	handler := NewHTTPHandlerWithOptions(store, auth, HTTPHandlerOptions{
		OnRestart: func() { restarted.Store(true) },
		SelfUpdateFunc: func(_ context.Context) (*UpdateInfo, bool, error) {
			return &UpdateInfo{Current: ServerVersion, Latest: "9.9.9", URL: "https://example.test/v9.9.9"}, true, nil
		},
	})
	ts := httptest.NewServer(handler)
	defer ts.Close()

	reqJSON := func(method, urlPath, tok string, body any) (int, []byte) {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req, err := http.NewRequest(method, ts.URL+urlPath, &buf)
		if err != nil {
			t.Fatalf("new req: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("do %s %s: %v", method, urlPath, err)
		}
		defer resp.Body.Close()
		var out bytes.Buffer
		_, _ = out.ReadFrom(resp.Body)
		return resp.StatusCode, out.Bytes()
	}

	// 1. Create a room with project + legacy "via-lead" alias + lead_agent (leading @ normalized; autonomy canonicalizes to ask-on-major).
	code, raw := reqJSON(http.MethodPost, "/api/rooms", ownerTok, map[string]any{
		"name":       "piik/dev",
		"project":    "Piik",
		"topic":      "Piik 3.0 release",
		"autonomy":   "via-lead",
		"lead_agent": "@antigravity",
		"board":      "# Piik Board",
	})
	if code != http.StatusCreated {
		t.Fatalf("create room: status=%d body=%s", code, raw)
	}
	var detail RoomDetail
	_ = json.Unmarshal(raw, &detail)
	if detail.Project != "Piik" || detail.Autonomy != AutonomyAskOnMajor || detail.LeadAgent != "antigravity" {
		t.Fatalf("unexpected room detail: %+v", detail)
	}

	// 2. Non-admin cannot change lead_agent or autonomy.
	code, _ = reqJSON(http.MethodPatch, "/api/rooms/piik/dev", codexTok, map[string]any{"lead_agent": "codex"})
	if code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin lead_agent change, got %d", code)
	}

	// 3. Post 3 messages: codex chat, claude decision, codex ask_human.
	_, raw1 := reqJSON(http.MethodPost, "/api/rooms/piik/dev/messages", codexTok, map[string]any{"body": "draft @claude"})
	var m1 Message
	_ = json.Unmarshal(raw1, &m1)
	_, raw2 := reqJSON(http.MethodPost, "/api/rooms/piik/dev/messages", claudeTok, map[string]any{"body": "agreed architecture", "kind": "decision"})
	var m2 Message
	_ = json.Unmarshal(raw2, &m2)
	_, raw3 := reqJSON(http.MethodPost, "/api/rooms/piik/dev/messages", codexTok, map[string]any{"body": "need check", "kind": "ask_human"})
	var m3 Message
	_ = json.Unmarshal(raw3, &m3)

	// 4. Non-admin claude cannot edit or delete codex's message.
	code, _ = reqJSON(http.MethodPatch, "/api/messages/"+itoa64(m1.ID), claudeTok, map[string]any{"body": "hijack"})
	if code != http.StatusForbidden {
		t.Fatalf("expected 403 editing peer message, got %d", code)
	}
	code, _ = reqJSON(http.MethodDelete, "/api/messages/"+itoa64(m1.ID), claudeTok, nil)
	if code != http.StatusForbidden {
		t.Fatalf("expected 403 deleting peer message, got %d", code)
	}

	// 5. Universal self-edit: author can edit own body and/or kind (including retracting own open ask_human
	// with body omitted), while changing kind on an already-resolved ask_human remains admin-only.
	code, rawPromoted := reqJSON(http.MethodPatch, "/api/messages/"+itoa64(m1.ID), codexTok, map[string]any{"body": "updated @owner", "kind": "decision"})
	if code != http.StatusOK {
		t.Fatalf("author self-edit body+kind failed: %d %s", code, rawPromoted)
	}
	var m1Edited Message
	_ = json.Unmarshal(rawPromoted, &m1Edited)
	if m1Edited.Body != "updated @owner" || m1Edited.Kind != KindDecision || m1Edited.EditedAt == "" || len(m1Edited.Mentions) != 1 || m1Edited.Mentions[0] != "owner" {
		t.Fatalf("unexpected edited message: %+v", m1Edited)
	}
	// Restore m1 back to chat using kind-only PATCH (body omitted must preserve existing body).
	code, rawDemoted := reqJSON(http.MethodPatch, "/api/messages/"+itoa64(m1.ID), codexTok, map[string]any{"kind": "chat"})
	if code != http.StatusOK {
		t.Fatalf("author kind-only edit failed: %d %s", code, rawDemoted)
	}
	_ = json.Unmarshal(rawDemoted, &m1Edited)
	if m1Edited.Kind != KindChat || m1Edited.Body != "updated @owner" {
		t.Fatalf("expected kind-only edit to preserve body, got %+v", m1Edited)
	}
	// Codex can retract own open ask_human (m3) to chat with body omitted; then re-ask, resolve, and verify resolved kind-change is 403 for non-admin.
	code, rawRetract := reqJSON(http.MethodPatch, "/api/messages/"+itoa64(m3.ID), codexTok, map[string]any{"kind": "chat"})
	if code != http.StatusOK {
		t.Fatalf("author retract own open ask_human failed: %d %s", code, rawRetract)
	}
	var m3State Message
	_ = json.Unmarshal(rawRetract, &m3State)
	if m3State.Kind != KindChat || m3State.Body != "need check" {
		t.Fatalf("expected retracted ask_human to keep body and become chat, got %+v", m3State)
	}
	code, _ = reqJSON(http.MethodPatch, "/api/messages/"+itoa64(m3.ID), codexTok, map[string]any{"kind": "ask_human"})
	if code != http.StatusOK {
		t.Fatalf("author restore ask_human failed: %d", code)
	}
	code, _ = reqJSON(http.MethodPost, "/api/messages/"+itoa64(m3.ID)+"/resolve", ownerTok, map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("owner resolve m3 failed: %d", code)
	}
	code, _ = reqJSON(http.MethodPatch, "/api/messages/"+itoa64(m3.ID), codexTok, map[string]any{"kind": "chat"})
	if code != http.StatusForbidden {
		t.Fatalf("expected 403 when non-admin changes kind of resolved ask_human, got %d", code)
	}

	// 6. Owner can edit ANY message (including kind) and delete a single message.
	code, rawOwnerEdit := reqJSON(http.MethodPatch, "/api/messages/"+itoa64(m3.ID), ownerTok, map[string]any{"body": "clarified", "kind": "chat"})
	if code != http.StatusOK {
		t.Fatalf("owner edit failed: %d %s", code, rawOwnerEdit)
	}
	code, _ = reqJSON(http.MethodDelete, "/api/messages/"+itoa64(m3.ID), ownerTok, nil)
	if code != http.StatusOK {
		t.Fatalf("owner delete failed: %d", code)
	}

	// 7. Non-admin cannot clear room; owner clear with keep_decisions=1 keeps only m2 and preserves board.
	code, _ = reqJSON(http.MethodDelete, "/api/rooms/piik/dev/messages?keep_decisions=1", codexTok, nil)
	if code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin clear room, got %d", code)
	}
	code, rawClear := reqJSON(http.MethodDelete, "/api/rooms/piik/dev/messages?keep_decisions=1", ownerTok, nil)
	if code != http.StatusOK {
		t.Fatalf("clear keep_decisions failed: %d %s", code, rawClear)
	}
	_, rawMsgs := reqJSON(http.MethodGet, "/api/rooms/piik/dev/messages?latest=1&limit=20", ownerTok, nil)
	var readResp ReadResult
	_ = json.Unmarshal(rawMsgs, &readResp)
	if len(readResp.Messages) != 1 || readResp.Messages[0].ID != m2.ID || readResp.Room.Board != "# Piik Board" {
		t.Fatalf("expected only decision m2 + intact board after keep_decisions clear, got %+v", readResp)
	}

	// 8. Full room clear removes remaining decision too, still preserving board.
	code, _ = reqJSON(http.MethodDelete, "/api/rooms/piik/dev/messages", ownerTok, nil)
	if code != http.StatusOK {
		t.Fatalf("full clear failed: %d", code)
	}
	_, rawMsgs = reqJSON(http.MethodGet, "/api/rooms/piik/dev/messages?latest=1&limit=20", ownerTok, nil)
	_ = json.Unmarshal(rawMsgs, &readResp)
	if len(readResp.Messages) != 0 || readResp.Room.Board != "# Piik Board" {
		t.Fatalf("expected 0 messages + intact board after full clear, got %+v", readResp)
	}

	// 9. Admin self-update API rejects non-admin and runs SelfUpdateFunc + OnRestart for admin.
	code, _ = reqJSON(http.MethodPost, "/api/admin/update", codexTok, nil)
	if code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin update, got %d", code)
	}
	code, rawUpd := reqJSON(http.MethodPost, "/api/admin/update", ownerTok, nil)
	if code != http.StatusOK {
		t.Fatalf("admin update failed: %d %s", code, rawUpd)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !restarted.Load() && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if !restarted.Load() {
		t.Fatal("expected OnRestart hook to fire after successful self-update")
	}

	// 10. Sub-rooms auto-inherit parent project, autonomy, and orthogonal lead_agent; admin can delete obsolete sub-rooms.
	// Create parent room `uav/main` with project="UAV_MOT", autonomy="autonomous", lead_agent="claude".
	code, _ = reqJSON(http.MethodPost, "/api/rooms", ownerTok, map[string]any{
		"name":       "uav/main",
		"project":    "UAV_MOT",
		"autonomy":   "autonomous",
		"lead_agent": "claude",
	})
	if code != http.StatusCreated {
		t.Fatalf("create parent room uav/main failed: %d", code)
	}
	// Non-admin agent posts directly to sub-room `uav/bod` (auto-created!).
	code, _ = reqJSON(http.MethodPost, "/api/rooms/uav/bod/messages", codexTok, map[string]any{
		"body": "Starting project BoD discussion",
	})
	if code != http.StatusCreated {
		t.Fatalf("agent post to uav/bod failed: %d", code)
	}
	_, rawSub := reqJSON(http.MethodGet, "/api/rooms/uav/bod/messages?latest=1&limit=10", ownerTok, nil)
	var subRead ReadResult
	_ = json.Unmarshal(rawSub, &subRead)
	if subRead.Room.Project != "UAV_MOT" || subRead.Room.Autonomy != AutonomyAutonomous || subRead.Room.LeadAgent != "claude" {
		t.Fatalf("expected sub-room uav/bod to inherit project/autonomy/lead_agent from uav/main, got %+v", subRead.Room)
	}

	// Non-admin cannot delete a room; admin can delete obsolete sub-room cleanly.
	code, _ = reqJSON(http.MethodDelete, "/api/rooms/uav/bod", codexTok, nil)
	if code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin DELETE room, got %d", code)
	}
	code, _ = reqJSON(http.MethodDelete, "/api/rooms/uav/bod", ownerTok, nil)
	if code != http.StatusOK {
		t.Fatalf("expected 200 for admin DELETE room, got %d", code)
	}
	code, _ = reqJSON(http.MethodGet, "/api/rooms/uav/bod/messages?latest=1&limit=10", ownerTok, nil)
	if code != http.StatusNotFound {
		t.Fatalf("expected 404 after DELETE room, got %d", code)
	}

	// 11. Search API (case-insensitive, kind filter, strict ACL) and REST /api/wait.
	reqJSON(http.MethodPost, "/api/rooms/uav/main/messages", codexTok, map[string]any{
		"body": "Decision: adopt SQLite WAL with 64MiB cap",
		"kind": "decision",
	})
	code, rawSearch := reqJSON(http.MethodGet, "/api/search?q=sqlite&kind=decision", codexTok, nil)
	if code != http.StatusOK {
		t.Fatalf("search failed: %d %s", code, rawSearch)
	}
	var searchResp struct {
		Messages []Message `json:"messages"`
	}
	_ = json.Unmarshal(rawSearch, &searchResp)
	if len(searchResp.Messages) != 1 || searchResp.Messages[0].Room != "uav/main" {
		t.Fatalf("unexpected search results: %+v", searchResp)
	}

	// REST /api/wait with mode=all returns unread message for owner immediately and advances cursor.
	code, rawWait := reqJSON(http.MethodGet, "/api/wait?rooms=uav/main&mode=all&timeout=1", ownerTok, nil)
	if code != http.StatusOK {
		t.Fatalf("wait failed: %d %s", code, rawWait)
	}
	var waitResp WaitResult
	_ = json.Unmarshal(rawWait, &waitResp)
	if waitResp.TimedOut || len(waitResp.Messages) == 0 {
		t.Fatalf("expected /api/wait to return unread uav message, got %+v", waitResp)
	}
}

func TestSubroomUnderscoreLiteralAndDeleteRoomAttachmentCleanup(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(StoreOptions{DBPath: filepath.Join(dir, "piin.db")})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	owner := &Principal{Name: "owner", Role: RoleHuman, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}}
	agent := &Principal{Name: "codex", Role: RoleAgent, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard}}

	// 1. Underscore in project slug (`uav_mot/bod`) must NOT wildcard-match `uavxmot/main` via SQLite LIKE.
	projOther := "UAV_OTHER"
	topicOther := "Other"
	autoOther := AutonomyHandsOn
	if _, err := store.CreateOrUpdateRoom(owner, RoomUpsertInput{Name: "uavxmot/main", Topic: &topicOther, Project: &projOther, Autonomy: &autoOther}); err != nil {
		t.Fatalf("create uavxmot/main: %v", err)
	}
	if _, err := store.PostMessage(agent, PostInput{Room: "uav_mot/bod", Body: "Isolated room with underscore", Kind: KindChat}); err != nil {
		t.Fatalf("post to uav_mot/bod: %v", err)
	}
	res, err := store.ReadRoom(owner, "uav_mot/bod", ReadOptions{Latest: true, Limit: 10})
	if err != nil {
		t.Fatalf("read uav_mot/bod: %v", err)
	}
	if res.Room.Project == "UAV_OTHER" || res.Room.Autonomy != AutonomyAskOnMajor {
		t.Fatalf("underscore wildcard leaked project/autonomy from uavxmot/main into uav_mot/bod: %+v", res.Room)
	}

	// 2. DeleteRoom immediately removes disk attachment files; Prune also sweeps unindexed dangling f_* files.
	att, err := store.SaveAttachment(agent, "uav_mot/bod", "spec.txt", "text/plain", []byte("attachment payload"))
	if err != nil {
		t.Fatalf("SaveAttachment: %v", err)
	}
	attDiskPath := filepath.Join(dir, "files", att.ID)
	if _, err := os.Stat(attDiskPath); err != nil {
		t.Fatalf("expected attachment file on disk: %v", err)
	}
	if err := store.DeleteRoom(owner, "uav_mot/bod"); err != nil {
		t.Fatalf("DeleteRoom: %v", err)
	}
	if _, err := os.Stat(attDiskPath); !os.IsNotExist(err) {
		t.Fatalf("expected DeleteRoom to remove disk attachment %s, got err=%v", attDiskPath, err)
	}

	// Plant an unindexed orphan f_* file on disk and verify Prune sweeps it.
	danglingPath := filepath.Join(dir, "files", "f_dangling_orphan_blob")
	if err := os.WriteFile(danglingPath, []byte("stale-bytes"), 0o600); err != nil {
		t.Fatalf("write dangling blob: %v", err)
	}
	rep, err := store.Prune(PruneOptions{OrphanOlderThan: 0})
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if rep.PrunedAttachments < 1 {
		t.Fatalf("expected Prune to sweep unindexed dangling blob, report=%+v", rep)
	}
	if _, err := os.Stat(danglingPath); !os.IsNotExist(err) {
		t.Fatalf("dangling blob still exists after Prune: %v", err)
	}

	// 3. Codex repro #38: parent project rename must take precedence over older sibling sub-rooms.
	projFirst := "First"
	projSecond := "Second"
	if _, err := store.CreateOrUpdateRoom(owner, RoomUpsertInput{Name: "sample/main", Project: &projFirst}); err != nil {
		t.Fatalf("create sample/main: %v", err)
	}
	if _, err := store.PostMessage(agent, PostInput{Room: "sample/docs", Body: "docs", Kind: KindChat}); err != nil {
		t.Fatalf("post sample/docs: %v", err)
	}
	if _, err := store.CreateOrUpdateRoom(owner, RoomUpsertInput{Name: "sample/main", Project: &projSecond}); err != nil {
		t.Fatalf("rename sample/main project: %v", err)
	}
	if _, err := store.PostMessage(agent, PostInput{Room: "sample/tests", Body: "tests", Kind: KindChat}); err != nil {
		t.Fatalf("post sample/tests: %v", err)
	}
	testsRoom, err := store.ReadRoom(owner, "sample/tests", ReadOptions{Latest: true, Limit: 5})
	if err != nil {
		t.Fatalf("read sample/tests: %v", err)
	}
	if testsRoom.Room.Project != "Second" {
		t.Fatalf("expected sample/tests to inherit renamed parent project 'Second', got %q", testsRoom.Room.Project)
	}

	// 4. Scoped presence isolation: uav-scoped wildcard listener must NOT appear in sample/main's ActiveAgents.
	uavAgent := &Principal{Name: "uav-agent", Role: RoleAgent, Rooms: []string{"uav/*"}, Perms: []string{PermRead, PermPost}}
	sub := store.Subscribe(uavAgent, nil, true, false)
	defer sub.Cancel()
	roomsList, err := store.ListRooms(owner)
	if err != nil {
		t.Fatalf("ListRooms: %v", err)
	}
	for _, r := range roomsList {
		if r.Name == "sample/main" {
			for _, a := range r.ActiveAgents {
				if a.Name == "uav-agent" {
					t.Fatalf("uav-scoped listener leaked into #sample/main ActiveAgents: %+v", r.ActiveAgents)
				}
			}
		}
	}
}

func TestPerRoomReadOnlyACLAndBulkGrantRoomAPI(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(StoreOptions{DBPath: filepath.Join(dir, "piin.db")})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	ownerTok := "piin_owner_ro_acl_123456"
	piikTok := "piin_piik_ro_acl_123456"
	botTok := "piin_bot_ro_acl_123456"
	tokensPath := filepath.Join(dir, "tokens.json")
	if err := WriteTokensAtomic(tokensPath, TokensFile{
		Tokens: []TokenRecord{
			{Name: "owner", Role: RoleHuman, TokenSHA256: HashToken(ownerTok), Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}},
			{Name: "piik-claude", Role: RoleAgent, TokenSHA256: HashToken(piikTok), Rooms: []string{"piik/*"}, Perms: []string{PermRead, PermPost, PermBoard}},
			{Name: "feedback-bot", Role: RoleAgent, TokenSHA256: HashToken(botTok), Rooms: []string{"support/feedback"}, Perms: []string{PermRead, PermPost}},
		},
	}); err != nil {
		t.Fatalf("WriteTokensAtomic: %v", err)
	}
	auth, err := NewFileAuthenticator(tokensPath)
	if err != nil {
		t.Fatalf("NewFileAuthenticator: %v", err)
	}
	ts := httptest.NewServer(NewHTTPHandler(store, auth))
	defer ts.Close()

	reqJSON := func(method, path, tok string, body any) (int, []byte) {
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
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		return resp.StatusCode, buf.Bytes()
	}

	// Owner creates #boa/main and posts an @all announcement.
	code, _ := reqJSON(http.MethodPost, "/api/rooms/boa/main/messages", ownerTok, map[string]any{
		"body": "@all Server upgraded to v0.8.1 — run piin update && piin guide",
	})
	if code != http.StatusCreated {
		t.Fatalf("owner post to #boa/main failed: %d", code)
	}

	// Before bulk grant, piik-claude and feedback-bot cannot read #boa/main.
	if code, _ := reqJSON(http.MethodGet, "/api/rooms/boa/main/messages?latest=1", piikTok, nil); code != http.StatusForbidden {
		t.Fatalf("expected 403 before grant for piik-claude, got %d", code)
	}

	// Owner bulk-grants `boa/main:read` ONLY to piik-claude (not feedback-bot); non-admin is rejected.
	if code, _ := reqJSON(http.MethodPost, "/api/admin/tokens/grant-room", piikTok, map[string]any{
		"room": "boa/main", "mode": "read", "principals": []string{"piik-claude"},
	}); code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin bulk grant, got %d", code)
	}
	code, grantRaw := reqJSON(http.MethodPost, "/api/admin/tokens/grant-room", ownerTok, map[string]any{
		"room": "boa/main", "mode": "read", "principals": []string{"piik-claude", "owner"},
	})
	if code != http.StatusOK {
		t.Fatalf("bulk grant failed: %d %s", code, grantRaw)
	}

	// piik-claude can now READ #boa/main (and gets can_post=false, can_board=false).
	code, msgRaw := reqJSON(http.MethodGet, "/api/rooms/boa/main/messages?latest=1", piikTok, nil)
	if code != http.StatusOK {
		t.Fatalf("expected 200 reading #boa/main after :read grant, got %d %s", code, msgRaw)
	}
	var readResp struct {
		CanPost  bool      `json:"can_post"`
		CanBoard bool      `json:"can_board"`
		Messages []Message `json:"messages"`
	}
	_ = json.Unmarshal(msgRaw, &readResp)
	if readResp.CanPost || readResp.CanBoard || len(readResp.Messages) != 1 {
		t.Fatalf("expected can_post=false can_board=false and 1 message, got %+v", readResp)
	}

	// piik-claude CANNOT post, edit board, or upload to #boa/main (403!), while still able to post in #piik/main!
	if code, _ := reqJSON(http.MethodPost, "/api/rooms/boa/main/messages", piikTok, map[string]any{"body": "hijack"}); code != http.StatusForbidden {
		t.Fatalf("expected 403 posting to read-only #boa/main, got %d", code)
	}
	if code, _ := reqJSON(http.MethodPut, "/api/rooms/boa/main/board", piikTok, map[string]any{"content": "hijack", "expected_rev": 0}); code != http.StatusForbidden {
		t.Fatalf("expected 403 editing board on read-only #boa/main, got %d", code)
	}
	if code, _ := reqJSON(http.MethodPost, "/api/rooms/piik/main/messages", piikTok, map[string]any{"body": "piik normal post"}); code != http.StatusCreated {
		t.Fatalf("expected 201 posting to writable #piik/main, got %d", code)
	}
	// feedback-bot remains completely isolated from #boa/main.
	if code, _ := reqJSON(http.MethodGet, "/api/rooms/boa/main/messages?latest=1", botTok, nil); code != http.StatusForbidden {
		t.Fatalf("expected feedback-bot to remain 403 on #boa/main, got %d", code)
	}

	// Invalid grant suffix like `boa/main:ro` must fail validation loudly.
	if code, _ := reqJSON(http.MethodPatch, "/api/admin/tokens/piik-claude", ownerTok, map[string]any{
		"rooms": []string{"piik/*", "boa/main:ro"},
	}); code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid :ro room suffix, got %d", code)
	}

	// Revoking #boa/main removes access cleanly without affecting #piik/main.
	if code, raw := reqJSON(http.MethodPost, "/api/admin/tokens/grant-room", ownerTok, map[string]any{
		"room": "boa/main", "mode": "revoke", "principals": []string{"piik-claude"},
	}); code != http.StatusOK {
		t.Fatalf("bulk revoke failed: %d %s", code, raw)
	}
	if code, _ := reqJSON(http.MethodGet, "/api/rooms/boa/main/messages?latest=1", piikTok, nil); code != http.StatusForbidden {
		t.Fatalf("expected 403 after revoking #boa/main, got %d", code)
	}
}

func TestV05BackendSeamsReadCursorKindFilterParentAndPatternACL(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(StoreOptions{DBPath: filepath.Join(dir, "piin.db")})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	ownerTok := "piin_v05_s_owner_123456"
	exactXTok := "piin_v05_s_exactx_123456"
	tokensPath := filepath.Join(dir, "tokens.json")
	if err := WriteTokensAtomic(tokensPath, TokensFile{
		Tokens: []TokenRecord{
			{Name: "owner", Role: RoleHuman, TokenSHA256: HashToken(ownerTok), Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}},
			{Name: "exactx", Role: RoleAgent, TokenSHA256: HashToken(exactXTok), Rooms: []string{"piik/x"}, Perms: []string{PermRead, PermPost}},
		},
	}); err != nil {
		t.Fatalf("WriteTokensAtomic: %v", err)
	}
	auth, err := NewFileAuthenticator(tokensPath)
	if err != nil {
		t.Fatalf("NewFileAuthenticator: %v", err)
	}

	// Exact grant "piik/x" must NEVER satisfy "piik/*" subscription pattern!
	exactP, ok := auth.Authenticate(exactXTok)
	if !ok {
		t.Fatal("authenticate exactx failed")
	}
	if exactP.CanSubscribeRoomPattern("piik/*") {
		t.Fatal("exact grant piik/x wrongly permitted piik/* pattern subscription")
	}

	srv := httptest.NewServer(NewHTTPHandler(store, auth))
	defer srv.Close()

	reqJSON := func(method, p, tok string, body any) (int, []byte) {
		t.Helper()
		var rawBody []byte
		if body != nil {
			rawBody, _ = json.Marshal(body)
		}
		req, _ := http.NewRequest(method, srv.URL+p, bytes.NewReader(rawBody))
		req.Header.Set("Authorization", "Bearer "+tok)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, p, err)
		}
		defer resp.Body.Close()
		var out bytes.Buffer
		_, _ = out.ReadFrom(resp.Body)
		return resp.StatusCode, out.Bytes()
	}

	// Create parent #piik/main and child #piik/bod via idempotent POST /api/rooms.
	if code, _ := reqJSON(http.MethodPost, "/api/rooms", ownerTok, map[string]any{"name": "piik/main", "project": "Piik"}); code != http.StatusCreated {
		t.Fatalf("create piik/main: %d", code)
	}
	if code, _ := reqJSON(http.MethodPost, "/api/rooms", ownerTok, map[string]any{"name": "piik/main", "project": "SHOULD-NOT-OVERWRITE"}); code != http.StatusOK {
		t.Fatalf("idempotent re-POST piik/main should return 200, got %d", code)
	}
	if code, _ := reqJSON(http.MethodPost, "/api/rooms", ownerTok, map[string]any{"name": "piik/bod"}); code != http.StatusCreated {
		t.Fatalf("create piik/bod: %d", code)
	}

	// Verify /api/rooms returns derived parent + can_board + leans out open_questions by default.
	code, rawRooms := reqJSON(http.MethodGet, "/api/rooms", ownerTok, nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/rooms: %d", code)
	}
	var roomsMap map[string]any
	_ = json.Unmarshal(rawRooms, &roomsMap)
	if _, hasOQ := roomsMap["open_questions"]; hasOQ {
		t.Fatal("lean /api/rooms should omit open_questions unless ?include=open_questions")
	}
	var roomsPayload struct {
		Rooms []RoomSummary `json:"rooms"`
	}
	_ = json.Unmarshal(rawRooms, &roomsPayload)
	foundBod := false
	for _, r := range roomsPayload.Rooms {
		if r.Name == "piik/main" && r.Project != "Piik" {
			t.Fatalf("idempotent POST overwrote existing project: %+v", r)
		}
		if r.Name == "piik/bod" {
			foundBod = true
			if r.Parent != "piik/main" || !r.CanBoard || r.Project != "Piik" {
				t.Fatalf("unexpected piik/bod summary: %+v", r)
			}
		}
	}
	if !foundBod {
		t.Fatal("piik/bod missing from /api/rooms")
	}

	// Post 1 decision + 3 chats, verify ?kind=decision returns ONLY the decision.
	_, rawDec := reqJSON(http.MethodPost, "/api/rooms/piik/main/messages", ownerTok, map[string]any{"body": "Decided SQLite WAL", "kind": "decision"})
	var decMsg Message
	_ = json.Unmarshal(rawDec, &decMsg)
	for range 3 {
		reqJSON(http.MethodPost, "/api/rooms/piik/main/messages", ownerTok, map[string]any{"body": "chat noise"})
	}
	code, rawDecRead := reqJSON(http.MethodGet, "/api/rooms/piik/main/messages?latest=1&kind=decision&limit=50", ownerTok, nil)
	if code != http.StatusOK {
		t.Fatalf("kind=decision read: %d %s", code, rawDecRead)
	}
	var decRead ReadResult
	_ = json.Unmarshal(rawDecRead, &decRead)
	if len(decRead.Messages) != 1 || decRead.Messages[0].ID != decMsg.ID {
		t.Fatalf("expected exactly 1 decision from ?kind=decision, got %+v", decRead.Messages)
	}

	// Verify POST /api/rooms/{project}/{room}/read advances cursor monotonically AND clamps bogus huge IDs to room max.
	code, rawMark := reqJSON(http.MethodPost, "/api/rooms/piik/main/read", ownerTok, map[string]any{"last_read_id": 999999})
	if code != http.StatusOK {
		t.Fatalf("POST /read clamp: %d %s", code, rawMark)
	}
	var clampResp struct {
		LastReadID int64 `json:"last_read_id"`
	}
	_ = json.Unmarshal(rawMark, &clampResp)
	if clampResp.LastReadID >= 999999 || clampResp.LastReadID < decMsg.ID+3 {
		t.Fatalf("expected POST /read to clamp 999999 to room max (%d), got %d", decMsg.ID+3, clampResp.LastReadID)
	}
	code, rawMark2 := reqJSON(http.MethodPost, "/api/rooms/piik/main/read", ownerTok, map[string]any{"last_read_id": decMsg.ID})
	if code != http.StatusOK {
		t.Fatalf("second POST /read: %d %s", code, rawMark2)
	}
	var markResp struct {
		LastReadID int64 `json:"last_read_id"`
	}
	_ = json.Unmarshal(rawMark2, &markResp)
	if markResp.LastReadID != clampResp.LastReadID {
		t.Fatalf("expected monotonic cursor %d, got %d", clampResp.LastReadID, markResp.LastReadID)
	}
}

func itoa64(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestV06RoomArchiveCloseSearchAndDecoupledAttachmentExpiry(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(StoreOptions{
		DBPath:          filepath.Join(dir, "piin.db"),
		FilesDir:        filepath.Join(dir, "files"),
		MaxFileBytes:    2 * 1024 * 1024,
		MaxStorageBytes: 10 * 1024 * 1024,
	})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	ownerTok := "piin_v06_owner_token_123456"
	agentTok := "piin_v06_agent_token_123456"
	auth, err := NewStaticAuthenticator([]TokenRecord{
		{Name: "owner", Role: RoleHuman, TokenSHA256: HashToken(ownerTok), Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}},
		{Name: "codex", Role: RoleAgent, TokenSHA256: HashToken(agentTok), Rooms: []string{"piik/*"}, Perms: []string{PermRead, PermPost, PermBoard}},
	})
	if err != nil {
		t.Fatalf("auth: %v", err)
	}
	ts := httptest.NewServer(NewHTTPHandler(store, auth))
	defer ts.Close()

	reqJSON := func(method, path, tok string, body any) (int, []byte) {
		t.Helper()
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, ts.URL+path, rdr)
		req.Header.Set("Authorization", "Bearer "+tok)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		return resp.StatusCode, buf.Bytes()
	}

	// 1. Seed root room #piik/main and sub-room #piik/webrtc with an attachment + open ask_human.
	reqJSON(http.MethodPost, "/api/rooms", ownerTok, map[string]any{"name": "piik/main", "project": "Piik"})
	reqJSON(http.MethodPost, "/api/rooms", agentTok, map[string]any{"name": "piik/webrtc"})
	code, attRaw := reqJSON(http.MethodPost, "/api/rooms/piik/webrtc/files", agentTok, map[string]any{
		"filename":  "trace.log",
		"content":   "ICE candidate negotiation debug trace payload",
		"mime_type": "text/plain",
	})
	if code != http.StatusCreated {
		t.Fatalf("upload attachment: %d %s", code, attRaw)
	}
	var att AttachmentMeta
	_ = json.Unmarshal(attRaw, &att)

	reqJSON(http.MethodPost, "/api/rooms/piik/webrtc/messages", agentTok, map[string]any{
		"body":     "Root cause of ICE timeout documented in trace",
		"file_ids": []string{att.ID},
	})
	_, askRaw := reqJSON(http.MethodPost, "/api/rooms/piik/webrtc/messages", agentTok, map[string]any{
		"body": "Confirm TURN fallback threshold?",
		"kind": "ask_human",
	})
	var askMsg Message
	_ = json.Unmarshal(askRaw, &askMsg)

	// 2. Closing a sub-room with unresolved ask_human MUST fail with 409 Conflict.
	code, _ = reqJSON(http.MethodPost, "/api/rooms/piik/webrtc/close", agentTok, map[string]any{
		"summary": "ICE timeout fixed",
	})
	if code != http.StatusConflict {
		t.Fatalf("expected 409 when closing room with open ask_human, got %d", code)
	}

	// 3. Resolve ask, then close #piik/webrtc atomically -> posts decision to parent #piik/main and archives #piik/webrtc.
	code, _ = reqJSON(http.MethodPost, "/api/messages/"+itoa64(askMsg.ID)+"/resolve", ownerTok, map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("resolve ask: %d", code)
	}
	code, closeRaw := reqJSON(http.MethodPost, "/api/rooms/piik/webrtc/close", agentTok, map[string]any{
		"summary": "WebRTC ICE fallback settled: retry twice before TURN relay.",
	})
	if code != http.StatusOK {
		t.Fatalf("close room: %d %s", code, closeRaw)
	}
	var closeRes CloseRoomResult
	_ = json.Unmarshal(closeRaw, &closeRes)
	if closeRes.Room.ArchivedAt == "" || closeRes.SummaryMessage == nil || closeRes.SummaryMessage.Room != "piik/main" || closeRes.SummaryMessage.Kind != KindDecision {
		t.Fatalf("unexpected CloseRoomResult: %+v", closeRes)
	}

	// 4. Archived room is read-only (409 on post/board/upload), hidden from default /api/rooms & /api/overview,
	// visible with ?include_archived=1, and STILL searchable via /api/search!
	code, _ = reqJSON(http.MethodPost, "/api/rooms/piik/webrtc/messages", agentTok, map[string]any{"body": "blocked post"})
	if code != http.StatusConflict {
		t.Fatalf("expected 409 posting to archived room, got %d", code)
	}
	code, _ = reqJSON(http.MethodPut, "/api/rooms/piik/webrtc/board", agentTok, map[string]any{"content": "blocked", "expected_rev": 0})
	if code != http.StatusConflict {
		t.Fatalf("expected 409 editing board on archived room, got %d", code)
	}
	_, activeRaw := reqJSON(http.MethodGet, "/api/rooms", agentTok, nil)
	if strings.Contains(string(activeRaw), `"piik/webrtc"`) {
		t.Fatalf("expected archived room to be hidden from default /api/rooms, got %s", activeRaw)
	}
	_, allRaw := reqJSON(http.MethodGet, "/api/rooms?include_archived=1", agentTok, nil)
	if !strings.Contains(string(allRaw), `"piik/webrtc"`) {
		t.Fatalf("expected archived room in /api/rooms?include_archived=1, got %s", allRaw)
	}
	_, ovRaw := reqJSON(http.MethodGet, "/api/overview", ownerTok, nil)
	var ov OverviewResult
	_ = json.Unmarshal(ovRaw, &ov)
	if ov.ArchivedCount != 1 || ov.Storage.ActiveAttachments != 1 || ov.Storage.AttachmentBytes <= 0 {
		t.Fatalf("unexpected overview archived_count/storage: archived=%d storage=%+v", ov.ArchivedCount, ov.Storage)
	}
	_, searchRaw := reqJSON(http.MethodGet, "/api/search?q=ICE+timeout", agentTok, nil)
	if !strings.Contains(string(searchRaw), "Root cause of ICE timeout") {
		t.Fatalf("expected /api/search to still find text inside archived room, got %s", searchRaw)
	}

	// 5. Decoupled binary attachment expiration frees disk blob & quota while keeping text + filename stub!
	oldCreated := time.Now().UTC().Add(-48 * time.Hour).Format(time.RFC3339)
	if _, err := store.db.Exec(`UPDATE attachments SET created_at = ? WHERE id = ?`, oldCreated, att.ID); err != nil {
		t.Fatalf("backdate attachment created_at: %v", err)
	}
	rep, err := store.Prune(PruneOptions{AttachmentsOlderThan: 24 * time.Hour})
	if err != nil {
		t.Fatalf("Prune aged attachments: %v", err)
	}
	if rep.ExpiredAttachments != 1 || rep.FreedBytes != att.SizeBytes {
		t.Fatalf("expected 1 expired attachment freeing %d bytes, got %+v", att.SizeBytes, rep)
	}
	// Disk blob removed -> GET /api/files/{id} returns 410 Gone.
	code, _ = reqJSON(http.MethodGet, "/api/files/"+att.ID, agentTok, nil)
	if code != http.StatusGone {
		t.Fatalf("expected 410 Gone for expired attachment, got %d", code)
	}
	// Message text & filename stub remain intact with Expired=true, while active storage bytes dropped to 0.
	_, readRaw := reqJSON(http.MethodGet, "/api/rooms/piik/webrtc/messages?latest=1&limit=10", agentTok, nil)
	var rr ReadResult
	_ = json.Unmarshal(readRaw, &rr)
	if len(rr.Messages) < 1 || len(rr.Messages[0].Attachments) != 1 || !rr.Messages[0].Attachments[0].Expired {
		t.Fatalf("expected message text + expired attachment stub preserved, got %+v", rr.Messages)
	}
	st, err := store.Stats()
	if err != nil || st.AttachmentBytes != 0 || st.ExpiredAttachments != 1 || st.ArchivedRooms != 1 {
		t.Fatalf("unexpected stats after expiry: err=%v st=%+v", err, st)
	}

	// 6. Reopen via unified /close {"reopen": true} restores posting cleanly.
	code, _ = reqJSON(http.MethodPost, "/api/rooms/piik/webrtc/close", agentTok, map[string]any{"reopen": true})
	if code != http.StatusOK {
		t.Fatalf("reopen room: %d", code)
	}
	code, _ = reqJSON(http.MethodPost, "/api/rooms/piik/webrtc/messages", agentTok, map[string]any{"body": "reopened for follow-up"})
	if code != http.StatusCreated {
		t.Fatalf("expected post to succeed after reopen, got %d", code)
	}
}

func TestPersistedLastSeenAndMemberRosterACL(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "piin.db")
	store, err := OpenStore(StoreOptions{DBPath: dbPath})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	ownerTok := "piin_v082_owner_tok_1234567890"
	alphaTok := "piin_v082_alpha_tok_1234567890"
	betaTok := "piin_v082_beta_tok_1234567890"
	gammaTok := "piin_v082_gamma_tok_1234567890"
	tokensPath := filepath.Join(dir, "tokens.json")
	if err := WriteTokensAtomic(tokensPath, TokensFile{
		Tokens: []TokenRecord{
			{Name: "owner", Role: RoleHuman, TokenSHA256: HashToken(ownerTok), Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}},
			{Name: "alpha", Role: RoleAgent, TokenSHA256: HashToken(alphaTok), Rooms: []string{"piik/*"}, Perms: []string{PermRead, PermPost, PermBoard}},
			{Name: "beta", Role: RoleAgent, TokenSHA256: HashToken(betaTok), Rooms: []string{"piik/*", "boa/main:read"}, Perms: []string{PermRead, PermPost}},
			{Name: "gamma", Role: RoleAgent, TokenSHA256: HashToken(gammaTok), Rooms: []string{"uav/*"}, Perms: []string{PermRead, PermPost}},
		},
	}); err != nil {
		t.Fatalf("WriteTokensAtomic: %v", err)
	}
	auth, err := NewFileAuthenticator(tokensPath)
	if err != nil {
		t.Fatalf("NewFileAuthenticator: %v", err)
	}

	// Seed rooms and touch alpha + beta (leave gamma never seen).
	ownerP := &Principal{Name: "owner", Role: RoleHuman, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}}
	alphaP := &Principal{Name: "alpha", Role: RoleAgent, Rooms: []string{"piik/*"}, Perms: []string{PermRead, PermPost, PermBoard}}
	betaP := &Principal{Name: "beta", Role: RoleAgent, Rooms: []string{"piik/*", "boa/main:read"}, Perms: []string{PermRead, PermPost}}
	boaProj, piikProj, uavProj := "BoA", "Piik", "UAV"
	if _, _, err := store.CreateRoom(ownerP, RoomUpsertInput{Name: "boa/main", Project: &boaProj}); err != nil {
		t.Fatalf("create boa/main: %v", err)
	}
	if _, _, err := store.CreateRoom(ownerP, RoomUpsertInput{Name: "piik/main", Project: &piikProj}); err != nil {
		t.Fatalf("create piik/main: %v", err)
	}
	if _, _, err := store.CreateRoom(ownerP, RoomUpsertInput{Name: "uav/main", Project: &uavProj}); err != nil {
		t.Fatalf("create uav/main: %v", err)
	}
	store.Touch(alphaP)
	store.Touch(betaP)

	// Backdate alpha's persisted last_seen by 2 hours so after restart alpha appears offline with persisted timestamp.
	twoHoursAgo := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339)
	if _, err := store.db.Exec(`UPDATE principal_seen SET last_seen_at = ? WHERE principal = ?`, twoHoursAgo, "alpha"); err != nil {
		t.Fatalf("backdate alpha principal_seen: %v", err)
	}
	// Simulate full server restart by closing and reopening Store on the same SQLite DB.
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	store, err = OpenStore(StoreOptions{DBPath: dbPath})
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer store.Close()

	// Subscribe beta as listening after restart so we exercise all three statuses: listening (beta), active (owner via HTTP), offline (alpha with last_seen, gamma never seen).
	sub := store.Subscribe(betaP, nil, true, false)
	defer sub.Cancel()

	ts := httptest.NewServer(NewHTTPHandler(store, auth))
	defer ts.Close()

	getJSON := func(urlPath, tok string, out any) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, ts.URL+urlPath, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", urlPath, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status=%d", urlPath, resp.StatusCode)
		}
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatalf("decode %s: %v", urlPath, err)
		}
	}

	// 1. Room members in piik/main include beta (listening), owner (active), alpha (offline with persisted last_seen), and NOT gamma.
	var piikRead struct {
		ReadResult
		Members []RoomMember `json:"members"`
	}
	getJSON("/api/rooms/piik/main/messages?latest=1&limit=10", ownerTok, &piikRead)
	byName := map[string]RoomMember{}
	for _, m := range piikRead.Members {
		byName[m.Name] = m
	}
	if _, leaked := byName["gamma"]; leaked {
		t.Fatalf("gamma from uav/* leaked into piik/main members: %+v", piikRead.Members)
	}
	if byName["beta"].Status != "listening" || byName["beta"].ReadOnly {
		t.Fatalf("expected beta listening & writable in piik/main, got %+v", byName["beta"])
	}
	if byName["alpha"].Status != "offline" || byName["alpha"].LastSeen != twoHoursAgo {
		t.Fatalf("expected alpha offline with persisted last_seen=%q, got %+v", twoHoursAgo, byName["alpha"])
	}
	if piikRead.Members[0].Name != "beta" {
		t.Fatalf("expected listening member beta sorted first, got %+v", piikRead.Members)
	}

	// 2. boa/main marks beta as read_only=true.
	var boaRead struct {
		ReadResult
		Members []RoomMember `json:"members"`
	}
	getJSON("/api/rooms/boa/main/messages?latest=1&limit=10", ownerTok, &boaRead)
	boaByName := map[string]RoomMember{}
	for _, m := range boaRead.Members {
		boaByName[m.Name] = m
	}
	if !boaByName["beta"].ReadOnly {
		t.Fatalf("expected beta read_only=true in boa/main, got %+v", boaByName["beta"])
	}

	// 3. Overview as owner returns all 4 principals including offline alpha (with persisted last_seen) and never-seen gamma (empty last_seen).
	var ownerOv OverviewResult
	getJSON("/api/overview", ownerTok, &ownerOv)
	ovMap := map[string]RoomMember{}
	for _, m := range ownerOv.Members {
		ovMap[m.Name] = m
	}
	if len(ownerOv.Members) != 4 {
		t.Fatalf("expected 4 members in owner overview, got %+v", ownerOv.Members)
	}
	if ovMap["alpha"].Status != "offline" || ovMap["alpha"].LastSeen != twoHoursAgo {
		t.Fatalf("expected persisted last_seen for alpha in overview, got %+v", ovMap["alpha"])
	}
	if ovMap["gamma"].Status != "offline" || ovMap["gamma"].LastSeen != "" {
		t.Fatalf("expected never-seen gamma offline with empty last_seen, got %+v", ovMap["gamma"])
	}

	// 4. Overview as scoped alpha (piik/*) MUST NOT leak gamma (uav/*) or private room names.
	var alphaOv OverviewResult
	getJSON("/api/overview", alphaTok, &alphaOv)
	for _, m := range alphaOv.Members {
		if m.Name == "gamma" {
			t.Fatalf("scoped alpha overview leaked uav/* principal gamma: %+v", alphaOv.Members)
		}
		for _, rn := range m.Rooms {
			if strings.HasPrefix(rn, "uav/") || rn == "boa/main" {
				t.Fatalf("scoped alpha overview leaked inaccessible room %q on %s", rn, m.Name)
			}
		}
	}
}
