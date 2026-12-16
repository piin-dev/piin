package piin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestV07SmartWaitDualWatermarkAndNoSkippedContext verifies the exact Slack-for-Agents
// wake-up & dual-watermark invariant:
//   - Agent A posts normal chat #1 (no @mention) -> silent for Agent C, does NOT advance last_read_id.
//   - Agent B posts #2 mentioning @C -> C wakes on #2!
//   - C reconnects to /api/wait BEFORE calling ReadRoom -> does NOT re-wake on #2!
//   - Agent B posts #3 mentioning @C BEFORE C calls ReadRoom -> C wakes on #3, and last_read_id STILL stays before #1!
//   - C runs ReadRoom -> receives #1, #2, and #3 in exact ascending order!
func TestV07SmartWaitDualWatermarkAndNoSkippedContext(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(StoreOptions{DBPath: filepath.Join(dir, "piin.db")})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	tokA := "piin_v07_agent_a_secret_123456"
	tokB := "piin_v07_agent_b_secret_123456"
	tokC := "piin_v07_agent_c_secret_123456"
	auth, err := NewStaticAuthenticator([]TokenRecord{
		{Name: "agent-a", Role: RoleAgent, TokenSHA256: HashToken(tokA), Rooms: []string{"piik/*"}, Perms: []string{PermRead, PermPost, PermBoard}},
		{Name: "agent-b", Role: RoleAgent, TokenSHA256: HashToken(tokB), Rooms: []string{"piik/*"}, Perms: []string{PermRead, PermPost, PermBoard}},
		{Name: "agent-c", Role: RoleAgent, TokenSHA256: HashToken(tokC), Rooms: []string{"piik/*"}, Perms: []string{PermRead, PermPost, PermBoard}},
	})
	if err != nil {
		t.Fatalf("NewStaticAuthenticator: %v", err)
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
		var out bytes.Buffer
		_, _ = out.ReadFrom(resp.Body)
		return resp.StatusCode, out.Bytes()
	}

	// 1. Agent A posts normal unmentioned chat to piik/main -> Agent C's default smart wait must stay silent!
	code, raw1 := reqJSON(http.MethodPost, "/api/rooms/piik/main/messages", tokA, map[string]any{"body": "Background note from A without mention"})
	if code != http.StatusCreated {
		t.Fatalf("post A: %d %s", code, raw1)
	}
	var m1 Message
	_ = json.Unmarshal(raw1, &m1)

	code, rawWaitSilent := reqJSON(http.MethodGet, "/api/wait?scope=piik/main&timeout=1", tokC, nil)
	if code != http.StatusOK {
		t.Fatalf("wait silent: %d %s", code, rawWaitSilent)
	}
	var wSilent WaitResult
	_ = json.Unmarshal(rawWaitSilent, &wSilent)
	if !wSilent.TimedOut || len(wSilent.Messages) != 0 {
		t.Fatalf("expected agent-c smart wait to ignore unmentioned peer chat, got %+v", wSilent)
	}

	// 2. Agent B posts @agent-c -> C wakes immediately on m2!
	code, raw2 := reqJSON(http.MethodPost, "/api/rooms/piik/main/messages", tokB, map[string]any{"body": "@agent-c please review A's note"})
	if code != http.StatusCreated {
		t.Fatalf("post B: %d %s", code, raw2)
	}
	var m2 Message
	_ = json.Unmarshal(raw2, &m2)

	code, rawWake := reqJSON(http.MethodGet, "/api/wait?scope=piik/main&timeout=2", tokC, nil)
	if code != http.StatusOK {
		t.Fatalf("wait wake: %d %s", code, rawWake)
	}
	var wWake WaitResult
	_ = json.Unmarshal(rawWake, &wWake)
	if wWake.TimedOut || len(wWake.Messages) != 1 || wWake.Messages[0].ID != m2.ID {
		t.Fatalf("expected agent-c to wake on m2 (%d), got %+v", m2.ID, wWake)
	}

	// 3. Reconnecting /api/wait BEFORE calling ReadRoom must NOT re-wake on m2!
	code, rawReconn := reqJSON(http.MethodGet, "/api/wait?scope=piik/main&timeout=1", tokC, nil)
	var wReconn WaitResult
	_ = json.Unmarshal(rawReconn, &wReconn)
	if !wReconn.TimedOut || len(wReconn.Messages) != 0 {
		t.Fatalf("expected reconnect before read NOT to re-wake on m2, got %+v", wReconn)
	}

	// 4. Even if Agent B posts a SECOND mention m3 before C reads, C wakes on m3 WITHOUT skipping m1!
	code, raw3 := reqJSON(http.MethodPost, "/api/rooms/piik/main/messages", tokB, map[string]any{"body": "@agent-c second ping"})
	if code != http.StatusCreated {
		t.Fatalf("post B2: %d %s", code, raw3)
	}
	var m3 Message
	_ = json.Unmarshal(raw3, &m3)

	code, rawWake3 := reqJSON(http.MethodGet, "/api/wait?scope=piik/main&timeout=2", tokC, nil)
	var wWake3 WaitResult
	_ = json.Unmarshal(rawWake3, &wWake3)
	if wWake3.TimedOut || len(wWake3.Messages) != 1 || wWake3.Messages[0].ID != m3.ID {
		t.Fatalf("expected agent-c to wake on m3 (%d), got %+v", m3.ID, wWake3)
	}

	// 5. Now Agent C runs ReadRoom -> MUST receive m1, m2, AND m3 in exact ascending order!
	code, rawRead := reqJSON(http.MethodGet, "/api/rooms/piik/main/messages", tokC, nil)
	if code != http.StatusOK {
		t.Fatalf("read C: %d %s", code, rawRead)
	}
	var rr ReadResult
	_ = json.Unmarshal(rawRead, &rr)
	if len(rr.Messages) != 3 || rr.Messages[0].ID != m1.ID || rr.Messages[1].ID != m2.ID || rr.Messages[2].ID != m3.ID {
		t.Fatalf("expected ReadRoom to preserve all 3 unread messages [%d, %d, %d], got %+v", m1.ID, m2.ID, m3.ID, rr.Messages)
	}
}

// TestV07HumanSmartWaitLeadAgentReadOnlyAndMisspelledMention verifies:
//   - Human unmentioned chat wakes writable listeners, NOT :read observers.
//   - :read observers STILL wake on explicit @all.
//   - Misspelled @mention wakes NO agent and returns delivery_hint.
//   - Offline lead_agent returns delivery_hint; online lead_agent wakes exclusively on unmentioned human chat.
func TestV07HumanSmartWaitLeadAgentReadOnlyAndMisspelledMention(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(StoreOptions{DBPath: filepath.Join(dir, "piin.db")})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	ownerTok := "piin_v07_owner_secret_123456"
	claudeTok := "piin_v07_claude_secret_123456"
	codexTok := "piin_v07_codex_secret_123456"
	obsTok := "piin_v07_observer_secret_123456"
	auth, err := NewStaticAuthenticator([]TokenRecord{
		{Name: "owner", Role: RoleHuman, TokenSHA256: HashToken(ownerTok), Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}},
		{Name: "claude", Role: RoleAgent, TokenSHA256: HashToken(claudeTok), Rooms: []string{"boa/*"}, Perms: []string{PermRead, PermPost, PermBoard}},
		{Name: "codex", Role: RoleAgent, TokenSHA256: HashToken(codexTok), Rooms: []string{"boa/*"}, Perms: []string{PermRead, PermPost, PermBoard}},
		{Name: "observer", Role: RoleAgent, TokenSHA256: HashToken(obsTok), Rooms: []string{"boa/main:read"}, Perms: []string{PermRead, PermPost}},
	})
	if err != nil {
		t.Fatalf("NewStaticAuthenticator: %v", err)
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
		var out bytes.Buffer
		_, _ = out.ReadFrom(resp.Body)
		return resp.StatusCode, out.Bytes()
	}

	// 1. Human posts unmentioned message to boa/main (no lead_agent) -> ZERO agents wake (true Slack behavior;
	//    prevents multi-agent stampede) AND server returns a helpful delivery_hint!
	code, rawMsg := reqJSON(http.MethodPost, "/api/rooms/boa/main/messages", ownerTok, map[string]any{"body": "Anyone around to check CI?"})
	if code != http.StatusCreated {
		t.Fatalf("human post: %d %s", code, rawMsg)
	}
	var m Message
	_ = json.Unmarshal(rawMsg, &m)
	if m.AuthorRole != RoleHuman || !strings.Contains(m.DeliveryHint, "lead_agent") {
		t.Fatalf("expected delivery_hint for unmentioned human msg with no lead_agent, got %+v", m)
	}

	_, rawCodex := reqJSON(http.MethodGet, "/api/wait?rooms=boa/main&timeout=1", codexTok, nil)
	var wCodex WaitResult
	_ = json.Unmarshal(rawCodex, &wCodex)
	if !wCodex.TimedOut || len(wCodex.Messages) != 0 {
		t.Fatalf("expected codex NOT to wake on unmentioned human chat when lead_agent is unset, got %+v", wCodex)
	}
	_, rawObs := reqJSON(http.MethodGet, "/api/wait?rooms=boa/main&timeout=1", obsTok, nil)
	var wObs WaitResult
	_ = json.Unmarshal(rawObs, &wObs)
	if !wObs.TimedOut || len(wObs.Messages) != 0 {
		t.Fatalf("expected :read observer NOT to wake on unmentioned human chat, got %+v", wObs)
	}

	// 2. Human posts misspelled @codexx -> ZERO agents wake AND server returns delivery_hint!
	code, rawTypo := reqJSON(http.MethodPost, "/api/rooms/boa/main/messages", ownerTok, map[string]any{"body": "@codexx please check logs"})
	if code != http.StatusCreated {
		t.Fatalf("typo post: %d %s", code, rawTypo)
	}
	var mTypo Message
	_ = json.Unmarshal(rawTypo, &mTypo)
	if !strings.Contains(mTypo.DeliveryHint, "@codexx") {
		t.Fatalf("expected delivery_hint warning for misspelled @codexx, got %q", mTypo.DeliveryHint)
	}
	_, rawCodex2 := reqJSON(http.MethodGet, "/api/wait?rooms=boa/main&timeout=1", codexTok, nil)
	var wCodex2 WaitResult
	_ = json.Unmarshal(rawCodex2, &wCodex2)
	if !wCodex2.TimedOut || len(wCodex2.Messages) != 0 {
		t.Fatalf("misspelled @mention must NEVER silently broadcast to codex, got %+v", wCodex2)
	}

	// 3. Human posts @all -> :read observer DOES wake!
	reqJSON(http.MethodPost, "/api/rooms/boa/main/messages", ownerTok, map[string]any{"body": "@all upgrading Piin to v0.7 tonight"})
	_, rawObsAll := reqJSON(http.MethodGet, "/api/wait?rooms=boa/main&timeout=1", obsTok, nil)
	var wObsAll WaitResult
	_ = json.Unmarshal(rawObsAll, &wObsAll)
	if wObsAll.TimedOut || len(wObsAll.Messages) != 1 {
		t.Fatalf("expected :read observer to wake on @all, got %+v", wObsAll)
	}

	// 4. Configure lead_agent=claude -> when claude is NOT listening, human gets delivery_hint!
	code, rawPatch := reqJSON(http.MethodPatch, "/api/rooms/boa/main", ownerTok, map[string]any{"lead_agent": "claude"})
	if code != http.StatusOK {
		t.Fatalf("patch lead_agent: %d %s", code, rawPatch)
	}
	// Advance codex & claude cursors first.
	reqJSON(http.MethodGet, "/api/rooms/boa/main/messages", codexTok, nil)
	reqJSON(http.MethodGet, "/api/rooms/boa/main/messages", claudeTok, nil)

	code, rawOff := reqJSON(http.MethodPost, "/api/rooms/boa/main/messages", ownerTok, map[string]any{"body": "Summarize today's progress"})
	if code != http.StatusCreated {
		t.Fatalf("offline lead post: %d %s", code, rawOff)
	}
	var mOff Message
	_ = json.Unmarshal(rawOff, &mOff)
	if !strings.Contains(mOff.DeliveryHint, "@claude") || !strings.Contains(mOff.DeliveryHint, "not currently listening") {
		t.Fatalf("expected offline lead_agent delivery_hint, got %q", mOff.DeliveryHint)
	}
	// Codex must stay quiet because lead_agent is claude!
	_, rawCodexQuiet := reqJSON(http.MethodGet, "/api/wait?rooms=boa/main&timeout=1", codexTok, nil)
	var wCodexQuiet WaitResult
	_ = json.Unmarshal(rawCodexQuiet, &wCodexQuiet)
	if !wCodexQuiet.TimedOut {
		t.Fatalf("expected non-lead codex to stay quiet on unmentioned human chat when lead=claude, got %+v", wCodexQuiet)
	}
	// Claude wakes!
	_, rawClaudeWake := reqJSON(http.MethodGet, "/api/wait?rooms=boa/main&timeout=1", claudeTok, nil)
	var wClaudeWake WaitResult
	_ = json.Unmarshal(rawClaudeWake, &wClaudeWake)
	if wClaudeWake.TimedOut || len(wClaudeWake.Messages) != 1 {
		t.Fatalf("expected lead_agent claude to wake on unmentioned human chat, got %+v", wClaudeWake)
	}
}

// TestV07CanonicalNamespaceCloseIdempotentMainGuardAndPrune covers:
//   - Two-segment routes (/api/rooms/{project}/{room}/...) + sub-room inheritance from <project>/main.
//   - Forbidding close/archive on <project>/main.
//   - Idempotent retry of close (already_archived: true, zero duplicate summary).
//   - Unified /close {"reopen": true}.
//   - Prune preserving open ask_human while pruning old chat, plus startup migration of legacy kind='decision' rows to 'chat'.
func TestV07CanonicalNamespaceCloseIdempotentMainGuardAndPrune(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(StoreOptions{DBPath: filepath.Join(dir, "piin.db")})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	ownerTok := "piin_v07_owner_ns_123456"
	agentTok := "piin_v07_agent_ns_123456"
	auth, _ := NewStaticAuthenticator([]TokenRecord{
		{Name: "owner", Role: RoleHuman, TokenSHA256: HashToken(ownerTok), Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}},
		{Name: "codex", Role: RoleAgent, TokenSHA256: HashToken(agentTok), Rooms: []string{"piik/*", "boa/main:read"}, Perms: []string{PermRead, PermPost, PermBoard}},
	})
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
		var out bytes.Buffer
		_, _ = out.ReadFrom(resp.Body)
		return resp.StatusCode, out.Bytes()
	}

	// 1. Create piik/main with hands-on + lead_agent=codex; create piik/ui and verify inheritance.
	code, _ := reqJSON(http.MethodPost, "/api/rooms", ownerTok, map[string]any{
		"name": "piik/main", "project": "Piik", "autonomy": AutonomyHandsOn, "lead_agent": "codex",
	})
	if code != http.StatusCreated {
		t.Fatalf("create piik/main: %d", code)
	}
	code, rawSub := reqJSON(http.MethodPost, "/api/rooms", agentTok, map[string]any{"name": "piik/ui", "topic": "Fluid layout"})
	if code != http.StatusCreated {
		t.Fatalf("create piik/ui: %d %s", code, rawSub)
	}
	var sub RoomDetail
	_ = json.Unmarshal(rawSub, &sub)
	if sub.Project != "Piik" || sub.Autonomy != AutonomyHandsOn || sub.LeadAgent != "codex" {
		t.Fatalf("expected piik/ui to inherit from piik/main, got %+v", sub)
	}

	// 2. Closing piik/main MUST be rejected with 400!
	code, _ = reqJSON(http.MethodPost, "/api/rooms/piik/main/close", ownerTok, map[string]any{})
	if code != http.StatusBadRequest {
		t.Fatalf("expected 400 closing piik/main, got %d", code)
	}

	// 3. Close piik/ui with summary -> atomically posts closing summary (chat) to piik/main + archives piik/ui.
	code, rawClose1 := reqJSON(http.MethodPost, "/api/rooms/piik/ui/close", agentTok, map[string]any{"summary": "Shipped fluid 3-pane layout"})
	if code != http.StatusOK {
		t.Fatalf("close piik/ui: %d %s", code, rawClose1)
	}
	var c1 CloseRoomResult
	_ = json.Unmarshal(rawClose1, &c1)
	if c1.AlreadyArchived || c1.SummaryMessage == nil || c1.SummaryMessage.Room != "piik/main" || c1.SummaryMessage.Kind != KindChat {
		t.Fatalf("unexpected close #1 result: %+v", c1)
	}

	// 4. Retrying close on already-archived piik/ui is IDEMPOTENT (already_archived=true, NO duplicate summary!).
	code, rawClose2 := reqJSON(http.MethodPost, "/api/rooms/piik/ui/close", agentTok, map[string]any{"summary": "Shipped fluid 3-pane layout"})
	if code != http.StatusOK {
		t.Fatalf("close retry: %d %s", code, rawClose2)
	}
	var c2 CloseRoomResult
	_ = json.Unmarshal(rawClose2, &c2)
	if !c2.AlreadyArchived || c2.SummaryMessage != nil {
		t.Fatalf("expected idempotent retry with already_archived=true and nil summary_message, got %+v", c2)
	}
	_, rawMainMsgs := reqJSON(http.MethodGet, "/api/rooms/piik/main/messages?latest=1&limit=20", ownerTok, nil)
	var mainRR ReadResult
	_ = json.Unmarshal(rawMainMsgs, &mainRR)
	if len(mainRR.Messages) != 1 {
		t.Fatalf("expected exactly 1 closing summary in piik/main after idempotent retry, got %d", len(mainRR.Messages))
	}

	// 5. Reopen via unified POST /api/rooms/piik/ui/close {"reopen": true}.
	code, rawReopen := reqJSON(http.MethodPost, "/api/rooms/piik/ui/close", agentTok, map[string]any{"reopen": true})
	if code != http.StatusOK {
		t.Fatalf("reopen via /close: %d %s", code, rawReopen)
	}
	var ro CloseRoomResult
	_ = json.Unmarshal(rawReopen, &ro)
	if ro.Room.ArchivedAt != "" {
		t.Fatalf("expected piik/ui to be reopened, got %+v", ro.Room)
	}

	// 6. Prune preserves open ask_human while pruning old chat messages.
	reqJSON(http.MethodPost, "/api/rooms/piik/main/messages", agentTok, map[string]any{"body": "old chatter", "kind": KindChat})
	reqJSON(http.MethodPost, "/api/rooms/piik/main/messages", agentTok, map[string]any{"body": "open question", "kind": KindAskHuman})
	oldTS := time.Now().UTC().Add(-72 * time.Hour).Format(time.RFC3339)
	if _, err := store.db.Exec(`UPDATE messages SET created_at = ?`, oldTS); err != nil {
		t.Fatalf("backdate messages: %v", err)
	}
	rep, err := store.Prune(PruneOptions{MessagesOlderThan: 24 * time.Hour})
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if rep.PrunedMessages != 2 {
		t.Fatalf("expected 2 old chat messages pruned (keeping open ask_human), got %+v", rep)
	}

	// 7. Startup schema migration seamlessly normalizes legacy kind='decision' rows to 'chat' with zero data loss.
	if _, err := store.db.Exec(
		`INSERT INTO messages (room, author, author_role, kind, body, created_at) VALUES ('piik/main', 'owner', 'human', 'decision', 'legacy decision text', ?)`,
		time.Now().UTC().Format(time.RFC3339),
	); err != nil {
		t.Fatalf("seed legacy decision row: %v", err)
	}
	dbPath := store.dbPath
	if err := store.Close(); err != nil {
		t.Fatalf("close before migration check: %v", err)
	}
	migrated, err := OpenStore(StoreOptions{DBPath: dbPath})
	if err != nil {
		t.Fatalf("reopen for migration check: %v", err)
	}
	defer migrated.Close()
	ownerP := &Principal{Name: "owner", Role: RoleHuman, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}}
	afterMig, err := migrated.ReadRoom(ownerP, "piik/main", ReadOptions{Latest: true, Limit: 20})
	if err != nil {
		t.Fatalf("read after migration: %v", err)
	}
	foundLegacy := false
	for _, m := range afterMig.Messages {
		if m.Body == "legacy decision text" {
			foundLegacy = true
			if m.Kind != KindChat {
				t.Fatalf("expected legacy decision row migrated to chat, got %+v", m)
			}
		}
	}
	if !foundLegacy {
		t.Fatalf("expected legacy decision text preserved after migration, got %+v", afterMig.Messages)
	}
}

func TestV07WaitLargeBacklogBeyond10000(t *testing.T) {
	store, err := OpenStore(StoreOptions{DBPath: filepath.Join(t.TempDir(), "piin.db")})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()
	owner := &Principal{Name: "owner", Role: RoleHuman, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}}
	alice := &Principal{Name: "alice", Role: RoleAgent, Rooms: []string{"piik/*"}, Perms: []string{PermRead, PermPost, PermBoard}}
	bob := &Principal{Name: "bob", Role: RoleAgent, Rooms: []string{"piik/*"}, Perms: []string{PermRead, PermPost, PermBoard}}
	carol := &Principal{Name: "carol", Role: RoleAgent, Rooms: []string{"piik/*"}, Perms: []string{PermRead, PermPost, PermBoard}}

	if _, err := store.CreateOrUpdateRoom(owner, RoomUpsertInput{Name: "piik/main"}); err != nil {
		t.Fatalf("create piik/main: %v", err)
	}

	// Bulk-insert 9,999 unmentioned agent messages, #10000 mentioning @alice, and #10001 mentioning @bob.
	now := nowUTC()
	tx, err := store.db.Begin()
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	stmt, err := tx.Prepare(`INSERT INTO messages (room, author, author_role, kind, body, mentions_json, file_ids_json, created_at) VALUES (?, ?, ?, ?, ?, ?, '[]', ?)`)
	if err != nil {
		t.Fatalf("prepare insert: %v", err)
	}
	for i := 1; i <= 9999; i++ {
		if _, err := stmt.Exec("piik/main", "claude", RoleAgent, KindChat, "backlog chatter", "[]", now); err != nil {
			t.Fatalf("insert backlog row %d: %v", i, err)
		}
	}
	resAlice, err := stmt.Exec("piik/main", "claude", RoleAgent, KindChat, "ping @alice at 10000", `["alice"]`, now)
	if err != nil {
		t.Fatalf("insert row 10000: %v", err)
	}
	id10000, _ := resAlice.LastInsertId()
	resBob, err := stmt.Exec("piik/main", "claude", RoleAgent, KindChat, "ping @bob at 10001", `["bob"]`, now)
	if err != nil {
		t.Fatalf("insert row 10001: %v", err)
	}
	id10001, _ := resBob.LastInsertId()
	_ = stmt.Close()
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit bulk backlog: %v", err)
	}

	// 1. Alice (mention at row 10000) receives #10000 on first wait without advancing last_read_id.
	wAlice, err := store.WaitForMessagesWithOptions(context.Background(), alice, WaitOptions{
		Rooms:   []string{"piik/main"},
		Mode:    WaitModeSmart,
		Timeout: 2 * time.Second,
	})
	if err != nil || wAlice.TimedOut || len(wAlice.Messages) != 1 || wAlice.Messages[0].ID != id10000 {
		t.Fatalf("alice expected msg %d on first wait, got err=%v res=%+v", id10000, err, wAlice)
	}

	// 2. Bob (mention at row 10001, beyond legacy 50*200 cap) MUST ALSO receive #10001 on first wait!
	wBob, err := store.WaitForMessagesWithOptions(context.Background(), bob, WaitOptions{
		Rooms:   []string{"piik/main"},
		Mode:    WaitModeSmart,
		Timeout: 2 * time.Second,
	})
	if err != nil || wBob.TimedOut || len(wBob.Messages) != 1 || wBob.Messages[0].ID != id10001 {
		t.Fatalf("bob expected msg %d beyond 10000 backlog on first wait, got err=%v res=%+v", id10001, err, wBob)
	}
	var bobRead, bobNotified int64
	if err := store.db.QueryRow(`SELECT last_read_id, last_notified_id FROM cursors WHERE room='piik/main' AND principal='bob'`).Scan(&bobRead, &bobNotified); err != nil {
		t.Fatalf("query bob cursor: %v", err)
	}
	if bobRead != 0 || bobNotified != id10001 {
		t.Fatalf("bob cursor expected (last_read_id=0, last_notified_id=%d), got (%d, %d)", id10001, bobRead, bobNotified)
	}

	// 3. Carol (no mention across all 10001 rows) times out cleanly AND advances last_notified_id to 10001
	// while keeping last_read_id=0 so future waits never rescan the 10001 skipped rows.
	wCarol, err := store.WaitForMessagesWithOptions(context.Background(), carol, WaitOptions{
		Rooms:   []string{"piik/main"},
		Mode:    WaitModeSmart,
		Timeout: 120 * time.Millisecond,
	})
	if err != nil || !wCarol.TimedOut || len(wCarol.Messages) != 0 {
		t.Fatalf("carol expected timeout with 0 matches, got err=%v res=%+v", err, wCarol)
	}
	var carolRead, carolNotified int64
	if err := store.db.QueryRow(`SELECT last_read_id, last_notified_id FROM cursors WHERE room='piik/main' AND principal='carol'`).Scan(&carolRead, &carolNotified); err != nil {
		t.Fatalf("query carol cursor: %v", err)
	}
	if carolRead != 0 || carolNotified != id10001 {
		t.Fatalf("carol cursor expected (last_read_id=0, last_notified_id=%d), got (%d, %d)", id10001, carolRead, carolNotified)
	}
}

func TestV072RevokedTokenSubscriberResetNoLeak(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "piin.db")
	tokensPath := filepath.Join(dir, "tokens.json")

	store, err := OpenStore(StoreOptions{DBPath: dbPath})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	ownerP := &Principal{Name: "owner", Role: RoleHuman, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}}
	if _, err := store.CreateOrUpdateRoom(ownerP, RoomUpsertInput{Name: "piik/main"}); err != nil {
		t.Fatalf("create piik/main: %v", err)
	}

	ownerTok := "piin_v072_rev_owner_123456"
	agentTok := "piin_v072_rev_agent_123456"
	if err := WriteTokensAtomic(tokensPath, TokensFile{Tokens: []TokenRecord{
		{Name: "owner", Role: RoleHuman, TokenSHA256: HashToken(ownerTok), Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}},
		{Name: "temp-agent", Role: RoleAgent, TokenSHA256: HashToken(agentTok), Rooms: []string{"piik/*"}, Perms: []string{PermRead, PermPost}},
	}}); err != nil {
		t.Fatalf("WriteTokensAtomic: %v", err)
	}
	auth, err := NewFileAuthenticator(tokensPath)
	if err != nil {
		t.Fatalf("NewFileAuthenticator: %v", err)
	}
	ts := httptest.NewServer(NewHTTPHandler(store, auth))
	defer ts.Close()

	waitDone := make(chan WaitResult, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/wait?scope=piik/main&timeout=10", nil)
		req.Header.Set("Authorization", "Bearer "+agentTok)
		resp, err := ts.Client().Do(req)
		if err != nil {
			waitDone <- WaitResult{}
			return
		}
		defer resp.Body.Close()
		var res WaitResult
		_ = json.NewDecoder(resp.Body).Decode(&res)
		waitDone <- res
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !store.IsListeningInRoom("temp-agent", "piik/main") {
		time.Sleep(15 * time.Millisecond)
	}
	if !store.IsListeningInRoom("temp-agent", "piik/main") {
		t.Fatal("expected temp-agent listening before revoke")
	}

	// Revoke token -> open wait MUST reset immediately with 0 messages (never leak via checkUnread).
	revReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/admin/tokens/temp-agent", nil)
	revReq.Header.Set("Authorization", "Bearer "+ownerTok)
	revResp, err := ts.Client().Do(revReq)
	if err != nil || revResp.StatusCode != http.StatusOK {
		t.Fatalf("revoke temp-agent failed: err=%v resp=%v", err, revResp)
	}
	_ = revResp.Body.Close()

	select {
	case res := <-waitDone:
		if !res.Reset || len(res.Messages) != 0 {
			t.Fatalf("revoked subscriber must return Reset=true with 0 messages, got %+v", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("revoked subscriber did not terminate")
	}

	// Reconnecting immediately gets 401 Unauthorized.
	reReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/wait?scope=piik/main&timeout=1", nil)
	reReq.Header.Set("Authorization", "Bearer "+agentTok)
	reResp, err := ts.Client().Do(reReq)
	if err != nil {
		t.Fatalf("reconnect after revoke: %v", err)
	}
	_ = reResp.Body.Close()
	if reResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 after token revoke, got %d", reResp.StatusCode)
	}
}

func TestV072WaitNeverAdvancesLastReadIDAndSmartToAll(t *testing.T) {
	store, err := OpenStore(StoreOptions{DBPath: filepath.Join(t.TempDir(), "piin.db")})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	owner := &Principal{Name: "owner", Role: RoleHuman, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}}
	claude := &Principal{Name: "claude", Role: RoleAgent, Rooms: []string{"piik/*"}, Perms: []string{PermRead, PermPost, PermBoard}}
	codex := &Principal{Name: "codex", Role: RoleAgent, Rooms: []string{"piik/*"}, Perms: []string{PermRead, PermPost, PermBoard}}
	if _, err := store.CreateOrUpdateRoom(owner, RoomUpsertInput{Name: "piik/main"}); err != nil {
		t.Fatalf("create piik/main: %v", err)
	}

	// 1. Clean room with NO prior backlog: direct @codex mention arrives.
	m1, err := store.PostMessage(claude, PostInput{Room: "piik/main", Body: "@codex direct ping with zero backlog"})
	if err != nil {
		t.Fatalf("post m1: %v", err)
	}

	// 2. Smart wait returns m1 and advances ONLY last_notified_id — last_read_id MUST remain 0!
	w1, err := store.WaitForMessagesWithOptions(context.Background(), codex, WaitOptions{
		Rooms:   []string{"piik/main"},
		Mode:    WaitModeSmart,
		Timeout: time.Second,
	})
	if err != nil || w1.TimedOut || len(w1.Messages) != 1 || w1.Messages[0].ID != m1.ID {
		t.Fatalf("expected m1 on first wait, got err=%v res=%+v", err, w1)
	}
	var lastRead, lastNotified int64
	_ = store.db.QueryRow(`SELECT last_read_id, last_notified_id FROM cursors WHERE room='piik/main' AND principal='codex'`).Scan(&lastRead, &lastNotified)
	if lastRead != 0 || lastNotified != m1.ID {
		t.Fatalf("wait must never advance last_read_id even with zero backlog; got read=%d notified=%d", lastRead, lastNotified)
	}

	// 3. Re-calling wait (smart or all) MUST NOT replay m1, while explicit ReadRoom returns m1 and advances last_read_id!
	w1Again, err := store.WaitForMessagesWithOptions(context.Background(), codex, WaitOptions{
		Rooms:   []string{"piik/main"},
		Mode:    WaitModeAll,
		Timeout: 100 * time.Millisecond,
	})
	if err != nil || !w1Again.TimedOut || len(w1Again.Messages) != 0 {
		t.Fatalf("mode=all must not replay already-notified m1, got err=%v res=%+v", err, w1Again)
	}
	rr1, err := store.ReadRoom(codex, "piik/main", ReadOptions{Limit: 50, AdvanceCursor: true})
	if err != nil || len(rr1.Messages) != 1 || rr1.Messages[0].ID != m1.ID || rr1.Cursor != m1.ID {
		t.Fatalf("ReadRoom must return m1 and advance last_read_id to %d, got err=%v rr=%+v", m1.ID, err, rr1)
	}

	// 4. Unmentioned chatter m2 skipped by smart wait (advances last_notified_id=m2, keeps last_read_id=m1).
	// Switching smart -> all continues forward from notification frontier (no replay of m2), wakes on m3,
	// while explicit ReadRoom recovers both m2 and m3!
	m2, _ := store.PostMessage(claude, PostInput{Room: "piik/main", Body: "unmentioned note"})
	wSkip, _ := store.WaitForMessagesWithOptions(context.Background(), codex, WaitOptions{
		Rooms:   []string{"piik/main"},
		Mode:    WaitModeSmart,
		Timeout: 100 * time.Millisecond,
	})
	if !wSkip.TimedOut {
		t.Fatalf("expected smart wait to skip m2, got %+v", wSkip)
	}
	m3, _ := store.PostMessage(claude, PostInput{Room: "piik/main", Body: "follow-up chatter"})
	wAll, err := store.WaitForMessagesWithOptions(context.Background(), codex, WaitOptions{
		Rooms:   []string{"piik/main"},
		Mode:    WaitModeAll,
		Timeout: time.Second,
	})
	if err != nil || wAll.TimedOut || len(wAll.Messages) != 1 || wAll.Messages[0].ID != m3.ID {
		t.Fatalf("expected mode=all after smart to deliver only m3 (%d), got err=%v res=%+v", m3.ID, err, wAll)
	}
	rr2, err := store.ReadRoom(codex, "piik/main", ReadOptions{Limit: 50, AdvanceCursor: true})
	if err != nil || len(rr2.Messages) != 2 || rr2.Messages[0].ID != m2.ID || rr2.Messages[1].ID != m3.ID {
		t.Fatalf("ReadRoom must recover both unread m2 and m3, got err=%v msgs=%+v", err, rr2.Messages)
	}
}

func TestV072PostAndCloseNeverSkipConcurrentUnread(t *testing.T) {
	store, err := OpenStore(StoreOptions{DBPath: filepath.Join(t.TempDir(), "piin.db")})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	owner := &Principal{Name: "owner", Role: RoleHuman, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}}
	claude := &Principal{Name: "claude", Role: RoleAgent, Rooms: []string{"piik/*"}, Perms: []string{PermRead, PermPost, PermBoard}}
	codex := &Principal{Name: "codex", Role: RoleAgent, Rooms: []string{"piik/*"}, Perms: []string{PermRead, PermPost, PermBoard}}
	if _, err := store.CreateOrUpdateRoom(owner, RoomUpsertInput{Name: "piik/main"}); err != nil {
		t.Fatalf("create piik/main: %v", err)
	}
	if _, err := store.CreateOrUpdateRoom(owner, RoomUpsertInput{Name: "piik/sub"}); err != nil {
		t.Fatalf("create piik/sub: %v", err)
	}

	// Case 1: Codex reads #1, Claude posts #2 concurrently, Codex replies #3 without reading #2.
	// PostMessage MUST NOT jump Codex's last_read_id to 3, and unread_count excludes Codex's own #3 (unread=1).
	m1, err := store.PostMessage(claude, PostInput{Room: "piik/main", Body: "msg 1"})
	if err != nil {
		t.Fatalf("post m1: %v", err)
	}
	rr0, err := store.ReadRoom(codex, "piik/main", ReadOptions{Limit: 50, AdvanceCursor: true})
	if err != nil || rr0.Cursor != m1.ID {
		t.Fatalf("read m1: err=%v rr=%+v", err, rr0)
	}
	m2, err := store.PostMessage(claude, PostInput{Room: "piik/main", Body: "concurrent peer msg 2"})
	if err != nil {
		t.Fatalf("post m2: %v", err)
	}
	m3, err := store.PostMessage(codex, PostInput{Room: "piik/main", Body: "codex reply 3"})
	if err != nil {
		t.Fatalf("post m3: %v", err)
	}

	// Verify own post does not count as unread AND #2 is still counted (unread=1) and returned by ReadRoom.
	roomsList, err := store.ListRooms(codex)
	if err != nil {
		t.Fatalf("ListRooms: %v", err)
	}
	var mainUnread int64 = -1
	for _, r := range roomsList {
		if r.Name == "piik/main" {
			mainUnread = r.UnreadCount
		}
	}
	if mainUnread != 1 {
		t.Fatalf("expected piik/main unread_count=1 (m2 only, excluding own m3), got %d", mainUnread)
	}
	rr1, err := store.ReadRoom(codex, "piik/main", ReadOptions{Limit: 50, AdvanceCursor: true})
	if err != nil || len(rr1.Messages) != 2 || rr1.Messages[0].ID != m2.ID || rr1.Messages[1].ID != m3.ID {
		t.Fatalf("PostMessage must not skip concurrent m2; expected [m2, m3], got err=%v msgs=%+v", err, rr1.Messages)
	}

	// Posting when caught up must keep unread_count=0 (never self-unread).
	if _, err := store.PostMessage(codex, PostInput{Room: "piik/main", Body: "codex solo note"}); err != nil {
		t.Fatalf("post solo note: %v", err)
	}
	roomsAfterSolo, _ := store.ListRooms(codex)
	for _, r := range roomsAfterSolo {
		if r.Name == "piik/main" && r.UnreadCount != 0 {
			t.Fatalf("own post must not create self-unread badge, got unread=%d", r.UnreadCount)
		}
	}

	// Case 2: Claude posts #5 in piik/main while Codex works in piik/sub and runs CloseRoom with summary (#6 -> piik/main).
	// CloseRoom MUST NOT jump Codex's last_read_id on piik/main past #5!
	m5, err := store.PostMessage(claude, PostInput{Room: "piik/main", Body: "concurrent main msg 5"})
	if err != nil {
		t.Fatalf("post m5: %v", err)
	}
	if _, err := store.PostMessage(codex, PostInput{Room: "piik/sub", Body: "subroom work"}); err != nil {
		t.Fatalf("post sub: %v", err)
	}
	closeRes, err := store.CloseRoom(codex, "piik/sub", "subroom closed cleanly", "")
	if err != nil || closeRes.SummaryMessage == nil {
		t.Fatalf("CloseRoom: err=%v res=%+v", err, closeRes)
	}
	roomsAfterClose, _ := store.ListRooms(codex)
	mainUnread = -1
	for _, r := range roomsAfterClose {
		if r.Name == "piik/main" {
			mainUnread = r.UnreadCount
		}
	}
	if mainUnread != 1 {
		t.Fatalf("expected piik/main unread_count=1 after CloseRoom (m5 only, excluding own summary), got %d", mainUnread)
	}
	rr2, err := store.ReadRoom(codex, "piik/main", ReadOptions{Limit: 50, AdvanceCursor: true})
	if err != nil {
		t.Fatalf("ReadRoom after CloseRoom: %v", err)
	}
	foundM5 := false
	for _, m := range rr2.Messages {
		if m.ID == m5.ID {
			foundM5 = true
		}
	}
	if !foundM5 {
		t.Fatalf("CloseRoom skipped concurrent unread m5 (%d) in piik/main; got msgs=%+v", m5.ID, rr2.Messages)
	}
}

func TestMentionUsesWholeMemberName(t *testing.T) {
	short := strings.Repeat("a", 32)
	long := short + strings.Repeat("b", 32)
	for _, name := range []string{short, short + "x", long} {
		got := extractMentions("@" + name + " #42 hello @" + name)
		if !slices.Equal(got, []string{name}) {
			t.Errorf("handle length %d: got %v", len(name), got)
		}
	}
	if got := extractMentions("@" + long + "x @next"); !slices.Equal(got, []string{"next"}) {
		t.Errorf("invalid handle notified a prefix: %v", got)
	}
}

func TestMentionBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want []string
	}{
		{"Chinese and case", "请@Sam处理，＠IVY.Dev看一下。@sam", []string{"sam", "ivy.dev"}},
		{"final periods", "Thanks @ivy.dev. @SAM... (@all-)", []string{"ivy.dev", "sam", "all-"}},
		{"separators", "@sam/@ivy.dev；#42@alice @bob@carol", []string{"sam", "ivy.dev", "alice", "bob", "carol"}},
		{"full width", "＠Sam＃42，＃8＠ivy.dev。", []string{"sam", "ivy.dev"}},
		{"broadcast", "@ALL @all ＠All", []string{"all"}},
		{"email", "a@sam.test a+b@ivy.dev sam＠example.net", nil},
		{"non-message paths", "/people/@sam npm install @org/pkg", nil},
		{"escape parity", "\\@sam \\＠all \\\\@ivy.dev", []string{"ivy.dev"}},
		{"bare URL", "地址：https://example.org/@all?p=@sam#42，问@ivy.dev", []string{"ivy.dev"}},
		{"link destination", "[Read](https://example.org/f(x)/@all?p=@sam) @ivy.dev", []string{"ivy.dev"}},
		{"link label", "[@sam](https://example.org/@all)", []string{"sam"}},
		{"Chinese link", "[说明](https://example.org/中文?rev=@all)@sam", []string{"sam"}},
		{"adjacent link", "[Read](https://example.org/a(b))@sam", []string{"sam"}},
		{"leading dots", "...@sam", []string{"sam"}},
		{"inline example", "`＠Sam` `` `@all` `` **@ivy.dev**", []string{"ivy.dev"}},
		{"quoted fence", "> ~~~\n> ＠Sam @ALL\n@ivy.dev", []string{"ivy.dev"}},
		{"maximum", "@" + strings.Repeat("A", 64) + ".", []string{strings.Repeat("a", 64)}},
		{"no partial names", "@" + strings.Repeat("a", 64) + "- @sam", []string{"sam"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := extractMentions(tc.body); !slices.Equal(got, tc.want) {
				t.Errorf("mentions = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMentionsPreferNamesInTheTargetRoom(t *testing.T) {
	calls := 0
	roster := func(room string) []RoomMember {
		calls++
		if room != "atlas/main" {
			t.Fatalf("unexpected roster lookup for %q", room)
		}
		return []RoomMember{{Name: "sam"}, {Name: "sam."}, {Name: "all."}}
	}
	got := extractRoomMentions("Thanks @Sam. @all... @pat. @sam", "atlas/main", roster)
	if !slices.Equal(got, []string{"sam.", "all.", "pat", "sam"}) || calls != 1 {
		t.Fatalf("mentions=%v lookups=%d", got, calls)
	}
	if got := extractRoomMentions("＠SAM, @ivy.dev", "atlas/review", roster); !slices.Equal(got, []string{"sam", "ivy.dev"}) {
		t.Fatalf("unambiguous mentions: %v", got)
	}
}

func TestCodeMentionsMatchMarkdown(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want []string
	}{
		{"nested backticks", "example `` `@all` `` then @alex", []string{"alex"}},
		{"same line triple", "```@all``` @alex", []string{"alex"}},
		{"different lengths", "`` @all ``` @bob `` @alex", []string{"alex"}},
		{"unpaired opener", "text `` @alex `@all` and @bob", []string{"alex", "bob"}},
		{"separate lines", "` @alex\n@bob `", []string{"alex", "bob"}},
		{"tilde fence", "~~~go\r\n@all\r\n~~~~ \r\n@alex", []string{"alex"}},
		{"short closer", "  ````c++ \n```\n@all\n  ```` \n@alex", []string{"alex"}},
		{"wrong closer", "~~~\n```\n@all\n~~~\n@alex", []string{"alex"}},
		{"unclosed", "@alex\n```\n@all\nanother @bob", []string{"alex"}},
		{"quoted fence", "> ~~~\n> @all\n> ~~~\n> @alex", []string{"alex"}},
		{"quote ends", "> > ```\n> > @all\n> @alex\n@bob", []string{"alex", "bob"}},
		{"quoted closer in code", "```\n> ```\n@all\n```\n@alex", []string{"alex"}},
		{"real broadcast", "`` @alex `` @all @all", []string{"all"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := extractMentions(tc.body); !slices.Equal(got, tc.want) {
				t.Fatalf("got mentions %q, want %q", got, tc.want)
			}
		})
	}
}

func TestV08SlackWaitGlobalMentionFocusAndCodeSafeMentions(t *testing.T) {
	store, err := OpenStore(StoreOptions{DBPath: filepath.Join(t.TempDir(), "piin.db")})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	owner := &Principal{Name: "owner", Role: RoleHuman, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}}
	antigravity := &Principal{Name: "antigravity", Role: RoleAgent, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard}}
	astrbot := &Principal{Name: "piik-astrbot", Role: RoleAgent, Rooms: []string{"piik/feedback"}, Perms: []string{PermRead, PermPost}}
	claude := &Principal{Name: "claude", Role: RoleAgent, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard}}

	for _, r := range []string{"piin/main", "piik/feedback", DefaultLobbyRoom} {
		if _, err := store.CreateOrUpdateRoom(owner, RoomUpsertInput{Name: r}); err != nil {
			t.Fatalf("create %s: %v", r, err)
		}
	}

	// 1. Code-safe extractMentions: @handles inside inline backticks or fenced code blocks must NOT trigger mentions!
	codeMsg, err := store.PostMessage(claude, PostInput{
		Room: "piin/main",
		Body: "Quote `@antigravity` in inline code and:\n```json\n{\"body\": \"@antigravity @all\"}\n```\nOnly @owner is really mentioned.",
	})
	if err != nil {
		t.Fatalf("post codeMsg: %v", err)
	}
	if !slices.Equal(codeMsg.Mentions, []string{"owner"}) {
		t.Fatalf("expected only [owner] outside code blocks, got %+v", codeMsg.Mentions)
	}

	editedBody := "Example `` `@antigravity` ``\n~~~\n@all\n~~~\nOnly @owner is really mentioned."
	edited, err := store.EditMessage(claude, codeMsg.ID, &editedBody, nil)
	if err != nil || !slices.Equal(edited.Mentions, []string{"owner"}) {
		t.Fatalf("edited code mentions: got %q, err %v", edited.Mentions, err)
	}

	// 2. Global agent focusing `piin/main` (Scope="piin/main", Strict=false) MUST stay quiet on unmentioned human chat in `piik/feedback`,
	//    AND MUST wake immediately on `@antigravity` in `piik/feedback`!
	if _, err := store.PostMessage(owner, PostInput{Room: "piik/feedback", Body: "casual owner note outside focus"}); err != nil {
		t.Fatalf("post owner feedback: %v", err)
	}
	wQuiet, err := store.WaitForMessagesWithOptions(context.Background(), antigravity, WaitOptions{
		Scope:   "piin/main",
		Mode:    WaitModeSmart,
		Timeout: 100 * time.Millisecond,
	})
	if err != nil || !wQuiet.TimedOut || len(wQuiet.Messages) != 0 {
		t.Fatalf("unmentioned human outside focus should stay silent, got err=%v res=%+v", err, wQuiet)
	}

	fbPing, err := store.PostMessage(astrbot, PostInput{Room: "piik/feedback", Body: "@antigravity please check notification rules"})
	if err != nil {
		t.Fatalf("post astrbot ping: %v", err)
	}
	wGlobal, err := store.WaitForMessagesWithOptions(context.Background(), antigravity, WaitOptions{
		Scope:   "piin/main",
		Mode:    WaitModeSmart,
		Timeout: time.Second,
	})
	if err != nil || wGlobal.TimedOut || len(wGlobal.Messages) != 1 || wGlobal.Messages[0].ID != fbPing.ID {
		t.Fatalf("expected global @mention in piik/feedback to wake wait focused on piin/main, got err=%v res=%+v", err, wGlobal)
	}

	// 3. Focus firehose (Rooms=["piin/main"], Mode=all, Strict=false):
	//    unmentioned agent chatter in piik/feedback stays silent, unmentioned chatter in piin/main wakes,
	//    AND @antigravity in boa/main still wakes!
	if _, err := store.PostMessage(astrbot, PostInput{Room: "piik/feedback", Body: "routine digest without mention"}); err != nil {
		t.Fatalf("post digest: %v", err)
	}
	wFocusQuiet, _ := store.WaitForMessagesWithOptions(context.Background(), antigravity, WaitOptions{
		Rooms:   []string{"piin/main"},
		Mode:    WaitModeAll,
		Timeout: 100 * time.Millisecond,
	})
	if !wFocusQuiet.TimedOut {
		t.Fatalf("unmentioned msg outside focus room must stay silent even in mode=all, got %+v", wFocusQuiet)
	}
	focusMsg, _ := store.PostMessage(claude, PostInput{Room: "piin/main", Body: "unmentioned chat inside focus"})
	wFocusHit, err := store.WaitForMessagesWithOptions(context.Background(), antigravity, WaitOptions{
		Rooms:   []string{"piin/main"},
		Mode:    WaitModeAll,
		Timeout: time.Second,
	})
	if err != nil || wFocusHit.TimedOut || len(wFocusHit.Messages) != 1 || wFocusHit.Messages[0].ID != focusMsg.ID {
		t.Fatalf("expected focus room chat to wake mode=all, got err=%v res=%+v", err, wFocusHit)
	}
}

func TestUnreadMentionsSplit(t *testing.T) {
	store, err := OpenStore(StoreOptions{DBPath: filepath.Join(t.TempDir(), "piin.db")})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	owner := &Principal{Name: "owner", Role: RoleHuman, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}, Rooms: []string{"*"}}
	codex := &Principal{Name: "codex", Role: RoleAgent, Perms: []string{PermRead, PermPost, PermBoard}, Rooms: []string{"*"}}
	al := &Principal{Name: "al", Role: RoleAgent, Perms: []string{PermRead, PermPost}, Rooms: []string{"*"}}
	alex := &Principal{Name: "alex", Role: RoleAgent, Perms: []string{PermRead, PermPost}, Rooms: []string{"*"}}
	if _, err := store.CreateOrUpdateRoom(owner, RoomUpsertInput{Name: "atlas/main"}); err != nil {
		t.Fatalf("CreateOrUpdateRoom main: %v", err)
	}
	if _, err := store.CreateOrUpdateRoom(owner, RoomUpsertInput{Name: "atlas/sub"}); err != nil {
		t.Fatalf("CreateOrUpdateRoom sub: %v", err)
	}

	roomCounts := func(p *Principal, room string) (unread, mentions int64) {
		t.Helper()
		list, err := store.ListRoomsWithOptions(p, true)
		if err != nil {
			t.Fatalf("ListRooms(%s): %v", p.Name, err)
		}
		for _, r := range list {
			if r.Name == room {
				return r.UnreadCount, r.UnreadMentions
			}
		}
		t.Fatalf("room %s not found for %s", room, p.Name)
		return 0, 0
	}

	// 1. Agent-to-agent chatter + code-quoted `@owner` must NOT increment owner's unread_mentions.
	if _, err := store.PostMessage(codex, PostInput{Room: "atlas/main", Body: "Internal sync with @alex and quiet `@owner` example."}); err != nil {
		t.Fatalf("post chatter: %v", err)
	}
	if u, m := roomCounts(owner, "atlas/main"); u != 1 || m != 0 {
		t.Fatalf("owner after agent chatter: got unread=%d mentions=%d, want 1/0", u, m)
	}
	// Prefix trap: @alex must NOT match handle "al".
	if u, m := roomCounts(al, "atlas/main"); u != 1 || m != 0 {
		t.Fatalf("al after @alex: got unread=%d mentions=%d, want 1/0", u, m)
	}
	if u, m := roomCounts(alex, "atlas/main"); u != 1 || m != 1 {
		t.Fatalf("alex after @alex: got unread=%d mentions=%d, want 1/1", u, m)
	}

	// 2. Direct mixed-case @Owner mention + @all broadcast both increment owner's unread_mentions.
	mDirect, err := store.PostMessage(codex, PostInput{Room: "atlas/main", Body: "Please review @Owner when ready."})
	if err != nil {
		t.Fatalf("post direct mention: %v", err)
	}
	mAll, err := store.PostMessage(alex, PostInput{Room: "atlas/main", Body: "@all release checklist posted."})
	if err != nil {
		t.Fatalf("post @all: %v", err)
	}
	if u, m := roomCounts(owner, "atlas/main"); u != 3 || m != 2 {
		t.Fatalf("owner after direct+@all: got unread=%d mentions=%d, want 3/2", u, m)
	}
	// Author of @all must NOT count own @all as unread mention.
	if u, m := roomCounts(alex, "atlas/main"); u != 2 || m != 1 {
		t.Fatalf("alex after own @all: got unread=%d mentions=%d, want 2/1", u, m)
	}
	// Overview must carry the exact same unread_mentions.
	ov, err := store.GetOverview(owner)
	if err != nil {
		t.Fatalf("GetOverview: %v", err)
	}
	foundOv := false
	for _, r := range ov.Rooms {
		if r.Name == "atlas/main" {
			foundOv = true
			if r.UnreadCount != 3 || r.UnreadMentions != 2 {
				t.Fatalf("overview atlas/main: got unread=%d mentions=%d, want 3/2", r.UnreadCount, r.UnreadMentions)
			}
		}
	}
	if !foundOv {
		t.Fatal("atlas/main missing from overview")
	}

	// 3. Editing an unread message to remove @Owner decreases unread_mentions immediately.
	noMention := "Updated note without ping."
	if _, err := store.EditMessage(codex, mDirect.ID, &noMention, nil); err != nil {
		t.Fatalf("EditMessage: %v", err)
	}
	if u, m := roomCounts(owner, "atlas/main"); u != 3 || m != 1 {
		t.Fatalf("owner after edit removing mention: got unread=%d mentions=%d, want 3/1", u, m)
	}

	// 4. MarkRead clears both unread_count and unread_mentions.
	if _, err := store.MarkRead(owner, "atlas/main", mAll.ID); err != nil {
		t.Fatalf("MarkRead: %v", err)
	}
	if u, m := roomCounts(owner, "atlas/main"); u != 0 || m != 0 {
		t.Fatalf("owner after MarkRead: got unread=%d mentions=%d, want 0/0", u, m)
	}

	// 5. Archiving a room zeroes both unread_count and unread_mentions.
	if _, err := store.PostMessage(codex, PostInput{Room: "atlas/sub", Body: "@owner check subroom"}); err != nil {
		t.Fatalf("post sub: %v", err)
	}
	if u, m := roomCounts(owner, "atlas/sub"); u != 1 || m != 1 {
		t.Fatalf("owner before archive: got unread=%d mentions=%d, want 1/1", u, m)
	}
	if _, err := store.CloseRoom(codex, "atlas/sub", "", ""); err != nil {
		t.Fatalf("CloseRoom: %v", err)
	}
	if u, m := roomCounts(owner, "atlas/sub"); u != 0 || m != 0 {
		t.Fatalf("owner after archive: got unread=%d mentions=%d, want 0/0", u, m)
	}
}
