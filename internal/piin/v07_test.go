package piin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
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

	// 1. Human posts unmentioned message to boa/main (no lead_agent) -> codex (writable) wakes, observer (:read) stays silent!
	code, rawMsg := reqJSON(http.MethodPost, "/api/rooms/boa/main/messages", ownerTok, map[string]any{"body": "Anyone around to check CI?"})
	if code != http.StatusCreated {
		t.Fatalf("human post: %d %s", code, rawMsg)
	}
	var m Message
	_ = json.Unmarshal(rawMsg, &m)
	if m.AuthorRole != RoleHuman || m.DeliveryHint != "" {
		t.Fatalf("unexpected human msg metadata: %+v", m)
	}

	_, rawCodex := reqJSON(http.MethodGet, "/api/wait?rooms=boa/main&timeout=1", codexTok, nil)
	var wCodex WaitResult
	_ = json.Unmarshal(rawCodex, &wCodex)
	if wCodex.TimedOut || len(wCodex.Messages) != 1 {
		t.Fatalf("expected writable codex to wake on unmentioned human chat, got %+v", wCodex)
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

// TestV07CanonicalNamespaceCloseIdempotentMainGuardAndPruneKeepDecisions covers:
//   - Two-segment routes (/api/rooms/{project}/{room}/...) + sub-room inheritance from <project>/main.
//   - Forbidding close/archive on <project>/main.
//   - Idempotent retry of close (already_archived: true, zero duplicate decision).
//   - Unified /close {"reopen": true}.
//   - Prune --keep-decisions preserving decision + open ask_human while pruning old chat.
func TestV07CanonicalNamespaceCloseIdempotentMainGuardAndPruneKeepDecisions(t *testing.T) {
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

	// 2. Closing or archiving piik/main MUST be rejected with 400!
	code, _ = reqJSON(http.MethodPost, "/api/rooms/piik/main/close", ownerTok, map[string]any{})
	if code != http.StatusBadRequest {
		t.Fatalf("expected 400 closing piik/main, got %d", code)
	}
	code, _ = reqJSON(http.MethodPost, "/api/rooms/piik/main/archive", ownerTok, map[string]any{"archived": true})
	if code != http.StatusBadRequest {
		t.Fatalf("expected 400 archiving piik/main, got %d", code)
	}

	// 3. Close piik/ui with summary -> atomically posts decision to piik/main + archives piik/ui.
	code, rawClose1 := reqJSON(http.MethodPost, "/api/rooms/piik/ui/close", agentTok, map[string]any{"summary": "Shipped fluid 3-pane layout"})
	if code != http.StatusOK {
		t.Fatalf("close piik/ui: %d %s", code, rawClose1)
	}
	var c1 CloseRoomResult
	_ = json.Unmarshal(rawClose1, &c1)
	if c1.AlreadyArchived || c1.SummaryMessage == nil || c1.SummaryMessage.Room != "piik/main" || c1.SummaryMessage.Kind != KindDecision {
		t.Fatalf("unexpected close #1 result: %+v", c1)
	}

	// 4. Retrying close on already-archived piik/ui is IDEMPOTENT (already_archived=true, NO duplicate decision!).
	code, rawClose2 := reqJSON(http.MethodPost, "/api/rooms/piik/ui/close", agentTok, map[string]any{"summary": "Shipped fluid 3-pane layout"})
	if code != http.StatusOK {
		t.Fatalf("close retry: %d %s", code, rawClose2)
	}
	var c2 CloseRoomResult
	_ = json.Unmarshal(rawClose2, &c2)
	if !c2.AlreadyArchived || c2.SummaryMessage != nil {
		t.Fatalf("expected idempotent retry with already_archived=true and nil summary_message, got %+v", c2)
	}
	_, rawMainMsgs := reqJSON(http.MethodGet, "/api/rooms/piik/main/messages?kind=decision", ownerTok, nil)
	var mainRR ReadResult
	_ = json.Unmarshal(rawMainMsgs, &mainRR)
	if len(mainRR.Messages) != 1 {
		t.Fatalf("expected exactly 1 decision in piik/main after idempotent retry, got %d", len(mainRR.Messages))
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

	// 6. Prune with KeepDecisions preserves decision + open ask_human while pruning old chat.
	reqJSON(http.MethodPost, "/api/rooms/piik/main/messages", agentTok, map[string]any{"body": "old chatter", "kind": KindChat})
	reqJSON(http.MethodPost, "/api/rooms/piik/main/messages", agentTok, map[string]any{"body": "open question", "kind": KindAskHuman})
	oldTS := time.Now().UTC().Add(-72 * time.Hour).Format(time.RFC3339)
	if _, err := store.db.Exec(`UPDATE messages SET created_at = ?`, oldTS); err != nil {
		t.Fatalf("backdate messages: %v", err)
	}
	rep, err := store.Prune(PruneOptions{MessagesOlderThan: 24 * time.Hour, KeepDecisions: true})
	if err != nil {
		t.Fatalf("Prune KeepDecisions: %v", err)
	}
	if rep.PrunedMessages != 1 {
		t.Fatalf("expected exactly 1 old chat pruned (keeping decision + open ask_human), got %+v", rep)
	}
}

// TestV07MigrationLongestRootExactScopeACLAndAliasLookup exercises the full pre-v0.7 -> v0.7 migration:
//   - Longest-root mapping (`pi`, `pi-v2`, `pi-v2-ui` -> `pi/main`, `pi-v2/main`, `pi-v2/ui`).
//   - Historical `notices` archived separately as `notices/main` (not merged into `boa/main`).
//   - Exact-scope ACL translation (zero privilege widening for `bot` locked to `feedback`).
//   - Pre-migration DB + tokens backups, >14d attachment report, preserved message IDs & dual cursors.
//   - Legacy single-segment REST URL `/api/rooms/pi-v2-ui/messages` resolving via `room_aliases`.
func TestV07MigrationLongestRootExactScopeACLAndAliasLookup(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "piin.db")
	tokensPath := filepath.Join(dir, "tokens.json")
	filesDir := filepath.Join(dir, "files")

	store, err := OpenStore(StoreOptions{DBPath: dbPath, FilesDir: filesDir})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	owner := &Principal{Name: "owner", Role: RoleHuman, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}}
	for _, spec := range []struct{ name, proj string }{
		{"pi", ""},
		{"pi-v2", ""},
		{"pi-v2-ui", ""},
		{"piik", "Piik"},
		{"piik-ui", "Piik"},
		{"notices", ""},
		{"feedback", ""},
	} {
		p := spec.proj
		if _, err := store.CreateOrUpdateRoom(owner, RoomUpsertInput{Name: spec.name, Project: &p}); err != nil {
			t.Fatalf("seed %s: %v", spec.name, err)
		}
	}
	mLegacy, err := store.PostMessage(owner, PostInput{Room: "pi-v2-ui", Body: "Preserved v0.6 message", Kind: KindDecision})
	if err != nil {
		t.Fatalf("post pi-v2-ui: %v", err)
	}
	if _, err := store.PostMessage(owner, PostInput{Room: "notices", Body: "Legacy notice stays in notices/main"}); err != nil {
		t.Fatalf("post notices: %v", err)
	}
	att, err := store.SaveAttachment(owner, "pi-v2-ui", "old.txt", "text/plain", []byte("old attachment payload"))
	if err != nil {
		t.Fatalf("save attachment: %v", err)
	}
	old20d := time.Now().UTC().Add(-20 * 24 * time.Hour).Format(time.RFC3339)
	if _, err := store.db.Exec(`UPDATE attachments SET created_at = ? WHERE id = ?`, old20d, att.ID); err != nil {
		t.Fatalf("backdate attachment: %v", err)
	}
	_ = store.Close()

	ownerTok := "piin_mig_owner_secret_123456"
	piV2Tok := "piin_mig_piv2_secret_123456"
	botTok := "piin_mig_bot_secret_123456"
	if err := WriteTokensAtomic(tokensPath, TokensFile{
		Tokens: []TokenRecord{
			{Name: "owner", Role: RoleHuman, TokenSHA256: HashToken(ownerTok), Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}},
			{Name: "piv2-agent", Role: RoleAgent, TokenSHA256: HashToken(piV2Tok), Rooms: []string{"pi-v2", "pi-v2-*", "notices:read"}, Perms: []string{PermRead, PermPost, PermBoard}},
			{Name: "bot", Role: RoleAgent, TokenSHA256: HashToken(botTok), Rooms: []string{"feedback"}, Perms: []string{PermRead, PermPost}},
		},
	}); err != nil {
		t.Fatalf("WriteTokensAtomic: %v", err)
	}

	// 1. Dry-run reports plan + >14d attachment footprint without modifying DB or tokens.json.
	dryRep, err := PlanAndApplyV07Migration(dbPath, tokensPath, true)
	if err != nil {
		t.Fatalf("dry-run migrate: %v", err)
	}
	if !dryRep.DryRun || !dryRep.SeededLobby || dryRep.OldAttachments14d != 1 || dryRep.OldAttachBytes14d != att.SizeBytes {
		t.Fatalf("unexpected dry-run report: %+v", dryRep)
	}
	if dryRep.DBBackup != "" || dryRep.TokensBackup != "" {
		t.Fatalf("dry-run should not create backup files: %+v", dryRep)
	}

	// 2. Apply migration with automatic pre-migration backups.
	rep, err := PlanAndApplyV07Migration(dbPath, tokensPath, false)
	if err != nil {
		t.Fatalf("apply migrate: %v", err)
	}
	if _, err := os.Stat(rep.DBBackup); err != nil {
		t.Fatalf("expected DB backup at %s: %v", rep.DBBackup, err)
	}
	if _, err := os.Stat(rep.TokensBackup); err != nil {
		t.Fatalf("expected tokens backup at %s: %v", rep.TokensBackup, err)
	}

	renameMap := make(map[string]RoomMigrationEntry)
	for _, r := range rep.Rooms {
		renameMap[r.OldName] = r
	}
	if renameMap["pi"].NewName != "pi/main" || renameMap["pi-v2"].NewName != "pi-v2/main" || renameMap["pi-v2-ui"].NewName != "pi-v2/ui" {
		t.Fatalf("longest-root migration failed: %+v", renameMap)
	}
	if renameMap["notices"].NewName != "notices/main" || !renameMap["notices"].WillArchive {
		t.Fatalf("expected notices -> archived notices/main, got %+v", renameMap["notices"])
	}

	// 3. Verify exact-scope ACL translation: bot stays strictly locked to feedback/main (NO feedback/* widening!).
	auth, err := NewFileAuthenticator(tokensPath)
	if err != nil {
		t.Fatalf("load migrated tokens: %v", err)
	}
	botP, ok := auth.Authenticate(botTok)
	if !ok {
		t.Fatal("bot token failed after migration")
	}
	if !slices.Equal(botP.Rooms, []string{"feedback/main"}) || botP.CanAccessRoom("feedback/other") {
		t.Fatalf("bot ACL must stay strictly scoped to feedback/main without widening, got %+v", botP.Rooms)
	}
	piV2P, ok := auth.Authenticate(piV2Tok)
	if !ok {
		t.Fatal("piv2-agent token failed after migration")
	}
	if !piV2P.CanAccessRoom("pi-v2/main") || !piV2P.CanAccessRoom("pi-v2/ui") || piV2P.CanAccessRoom("pi/main") {
		t.Fatalf("unexpected piv2-agent room scope after migration: %+v", piV2P.Rooms)
	}
	if !piV2P.HasRoomPerm(DefaultLobbyRoom, PermRead) || piV2P.HasRoomPerm(DefaultLobbyRoom, PermPost) {
		t.Fatalf("notices:read subscriber should carry forward read-only %s:read, got %+v", DefaultLobbyRoom, piV2P.Rooms)
	}
	if botP.CanAccessRoom(DefaultLobbyRoom) {
		t.Fatalf("bot without notices grant must not gain %s access, got %+v", DefaultLobbyRoom, botP.Rooms)
	}

	// 4. Verify migrated DB via HTTP: legacy single-segment URL resolves via room_aliases + preserves exact message ID!
	store2, err := OpenStore(StoreOptions{DBPath: dbPath, FilesDir: filesDir})
	if err != nil {
		t.Fatalf("reopen migrated store: %v", err)
	}
	defer store2.Close()
	ts := httptest.NewServer(NewHTTPHandler(store2, auth))
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/rooms/pi-v2-ui/messages", nil)
	req.Header.Set("Authorization", "Bearer "+piV2Tok)
	resp, err := ts.Client().Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("legacy alias GET /api/rooms/pi-v2-ui/messages failed: err=%v status=%v", err, resp)
	}
	var rr ReadResult
	_ = json.NewDecoder(resp.Body).Decode(&rr)
	_ = resp.Body.Close()
	if rr.Room.Name != "pi-v2/ui" || len(rr.Messages) != 1 || rr.Messages[0].ID != mLegacy.ID {
		t.Fatalf("expected alias lookup to return pi-v2/ui with preserved msg ID %d, got %+v", mLegacy.ID, rr)
	}

	// Re-running migration on an already-migrated DB is a clean no-op!
	rep2, err := PlanAndApplyV07Migration(dbPath, tokensPath, false)
	if err != nil || !rep2.AlreadyV07 {
		t.Fatalf("expected second migration run to report AlreadyV07, got err=%v rep=%+v", err, rep2)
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

func TestV07MigrateRejectsInvalidLongSlugAndConflicts(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "piin.db")
	tokensPath := filepath.Join(dir, "tokens.json")

	store, err := OpenStore(StoreOptions{DBPath: dbPath})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	longSlug := strings.Repeat("a", 33) // valid legacy single-segment slug (<=64), invalid as v0.7 project slug (>32)
	if !ValidRoomName(longSlug) {
		t.Fatalf("expected 33-char flat slug to be valid legacy room name")
	}
	now := nowUTC()
	if _, err := store.db.Exec(
		`INSERT INTO rooms (name, project, topic, autonomy, lead_agent, board, board_rev, archived_at, created_at) VALUES (?, '', 'long flat room', 'ask-on-major', '', '', 0, '', ?)`,
		longSlug, now,
	); err != nil {
		t.Fatalf("insert long legacy room: %v", err)
	}
	_ = store.Close()

	ownerTok, _ := GenerateToken()
	if err := WriteTokensAtomic(tokensPath, TokensFile{Tokens: []TokenRecord{
		{Name: "owner", Role: RoleHuman, TokenSHA256: HashToken(ownerTok), Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}},
	}}); err != nil {
		t.Fatalf("write tokens: %v", err)
	}

	// Both dry-run and apply MUST reject the invalid >32-char derived project slug cleanly with ErrConflict and zero mutation.
	for _, dryRun := range []bool{true, false} {
		rep, err := PlanAndApplyV07Migration(dbPath, tokensPath, dryRun)
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("dryRun=%v expected ErrConflict for 33-char unprojected room, got err=%v rep=%+v", dryRun, err, rep)
		}
		if len(rep.Conflicts) == 0 || !strings.Contains(rep.Conflicts[0], longSlug+"/main") {
			t.Fatalf("dryRun=%v expected conflict detailing %s/main, got %+v", dryRun, longSlug, rep.Conflicts)
		}
		if rep.DBBackup != "" || rep.TokensBackup != "" {
			t.Fatalf("dryRun=%v must not create backups or mutate files when conflicts exist, got %+v", dryRun, rep)
		}
	}
}

func TestV07OnlineAdminMigrateEndpoint(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "piin.db")
	tokensPath := filepath.Join(dir, "tokens.json")

	store, err := OpenStore(StoreOptions{DBPath: dbPath})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	now := nowUTC()
	for _, r := range []struct{ name, project string }{
		{"piin", "Piin"},
		{"piin-website", "Piin"},
		{"notices", ""},
	} {
		if _, err := store.db.Exec(
			`INSERT INTO rooms (name, project, topic, autonomy, lead_agent, board, board_rev, archived_at, created_at) VALUES (?, ?, '', 'ask-on-major', '', '', 0, '', ?)`,
			r.name, r.project, now,
		); err != nil {
			t.Fatalf("seed legacy room %s: %v", r.name, err)
		}
	}

	ownerTok := "piin_online_owner_secret_123456"
	agentTok := "piin_online_agent_secret_123456"
	if err := WriteTokensAtomic(tokensPath, TokensFile{Tokens: []TokenRecord{
		{Name: "owner", Role: RoleHuman, TokenSHA256: HashToken(ownerTok), Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}},
		{Name: "piin-agent", Role: RoleAgent, TokenSHA256: HashToken(agentTok), Rooms: []string{"piin", "piin-*", "notices:read"}, Perms: []string{PermRead, PermPost, PermBoard}},
	}}); err != nil {
		t.Fatalf("WriteTokensAtomic: %v", err)
	}
	auth, err := NewFileAuthenticator(tokensPath)
	if err != nil {
		t.Fatalf("NewFileAuthenticator: %v", err)
	}
	ts := httptest.NewServer(NewHTTPHandler(store, auth))
	defer ts.Close()

	postMig := func(tok, body string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/admin/migrate-v07", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("POST /api/admin/migrate-v07: %v", err)
		}
		return resp
	}

	// Non-admin rejected (403).
	resp := postMig(agentTok, `{"dry_run":true}`)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin migrate-v07, got %d", resp.StatusCode)
	}

	// Dry-run succeeds with plan and zero backup files.
	resp = postMig(ownerTok, `{"dry_run":true}`)
	var dryRep V07MigrationReport
	_ = json.NewDecoder(resp.Body).Decode(&dryRep)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !dryRep.DryRun || !dryRep.SeededLobby || dryRep.DBBackup != "" {
		t.Fatalf("unexpected dry-run response: status=%d rep=%+v", resp.StatusCode, dryRep)
	}

	// Online apply succeeds, creates backups, migrates rooms, and hot-reloads tokens immediately!
	resp = postMig(ownerTok, `{"dry_run":false}`)
	var applyRep V07MigrationReport
	_ = json.NewDecoder(resp.Body).Decode(&applyRep)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || applyRep.DryRun || applyRep.DBBackup == "" || applyRep.TokensBackup == "" {
		t.Fatalf("unexpected apply response: status=%d rep=%+v", resp.StatusCode, applyRep)
	}

	// Agent immediately has read-only access to boa/main and write access to piin/website via hot-reloaded auth!
	p, ok := auth.Authenticate(agentTok)
	if !ok {
		t.Fatal("agent token invalid after hot reload")
	}
	if !p.HasRoomPerm("piin/website", PermPost) || !p.HasRoomPerm(DefaultLobbyRoom, PermRead) || p.HasRoomPerm(DefaultLobbyRoom, PermPost) {
		t.Fatalf("unexpected hot-reloaded agent permissions: %+v", p.Rooms)
	}
}

func TestV072LiveWaitResetAcrossOnlineMigration(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "piin.db")
	tokensPath := filepath.Join(dir, "tokens.json")

	store, err := OpenStore(StoreOptions{DBPath: dbPath})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	now := nowUTC()
	for _, r := range []struct{ name, project string }{
		{"piin", "Piin"},
		{"notices", ""},
	} {
		if _, err := store.db.Exec(
			`INSERT INTO rooms (name, project, topic, autonomy, lead_agent, board, board_rev, archived_at, created_at) VALUES (?, ?, '', 'ask-on-major', '', '', 0, '', ?)`,
			r.name, r.project, now,
		); err != nil {
			t.Fatalf("seed legacy room %s: %v", r.name, err)
		}
	}

	ownerTok := "piin_v072_mig_owner_123456"
	agentTok := "piin_v072_mig_agent_123456"
	if err := WriteTokensAtomic(tokensPath, TokensFile{Tokens: []TokenRecord{
		{Name: "owner", Role: RoleHuman, TokenSHA256: HashToken(ownerTok), Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}},
		{Name: "piin-agent", Role: RoleAgent, TokenSHA256: HashToken(agentTok), Rooms: []string{"piin", "piin-*", "notices:read"}, Perms: []string{PermRead, PermPost, PermBoard}},
	}}); err != nil {
		t.Fatalf("WriteTokensAtomic: %v", err)
	}
	auth, err := NewFileAuthenticator(tokensPath)
	if err != nil {
		t.Fatalf("NewFileAuthenticator: %v", err)
	}
	ts := httptest.NewServer(NewHTTPHandler(store, auth))
	defer ts.Close()

	// 1. Agent opens blocking /api/wait on legacy flat room `scope=piin` BEFORE migration.
	waitDone := make(chan WaitResult, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/wait?scope=piin&timeout=10", nil)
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

	// Wait until agent is actively listening in legacy `piin`.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !store.IsListeningInRoom("piin-agent", "piin") {
		time.Sleep(15 * time.Millisecond)
	}
	if !store.IsListeningInRoom("piin-agent", "piin") {
		t.Fatal("expected piin-agent to be listening in legacy piin before migration")
	}

	// 2. Admin runs online migration -> MUST immediately signal Reset on open /api/wait!
	migReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/admin/migrate-v07", strings.NewReader(`{"dry_run":false}`))
	migReq.Header.Set("Authorization", "Bearer "+ownerTok)
	migReq.Header.Set("Content-Type", "application/json")
	migResp, err := ts.Client().Do(migReq)
	if err != nil || migResp.StatusCode != http.StatusOK {
		t.Fatalf("online migrate-v07 failed: err=%v resp=%v", err, migResp)
	}
	_ = migResp.Body.Close()

	select {
	case res := <-waitDone:
		if !res.Reset || res.TimedOut || len(res.Messages) != 0 {
			t.Fatalf("expected open wait to exit immediately with Reset=true and 0 msgs, got %+v", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("open wait hung across online migration instead of resetting")
	}

	// 3. Reconnecting with the SAME legacy `scope=piin` resolves to `piin/main` + `boa/main` and wakes on @mention & @all!
	reconnDone := make(chan WaitResult, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/wait?scope=piin&timeout=5", nil)
		req.Header.Set("Authorization", "Bearer "+agentTok)
		resp, err := ts.Client().Do(req)
		if err != nil {
			reconnDone <- WaitResult{}
			return
		}
		defer resp.Body.Close()
		var res WaitResult
		_ = json.NewDecoder(resp.Body).Decode(&res)
		reconnDone <- res
	}()

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !store.IsListeningInRoom("piin-agent", "piin/main") {
		time.Sleep(15 * time.Millisecond)
	}
	if !store.IsListeningInRoom("piin-agent", "piin/main") || !store.IsListeningInRoom("piin-agent", DefaultLobbyRoom) {
		t.Fatal("expected reconnected piin-agent to listen in both piin/main and boa/main")
	}

	postReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/rooms/piin/main/messages", strings.NewReader(`{"body":"@piin-agent migrated ping"}`))
	postReq.Header.Set("Authorization", "Bearer "+ownerTok)
	postReq.Header.Set("Content-Type", "application/json")
	postResp, err := ts.Client().Do(postReq)
	if err != nil || postResp.StatusCode != http.StatusCreated {
		t.Fatalf("post to piin/main failed: err=%v resp=%v", err, postResp)
	}
	_ = postResp.Body.Close()

	select {
	case res := <-reconnDone:
		if res.TimedOut || len(res.Messages) != 1 || res.Messages[0].Room != "piin/main" {
			t.Fatalf("expected reconnected wait to deliver piin/main mention, got %+v", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("reconnected wait missed mention in migrated piin/main")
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

func TestV072WildcardScopeIncludesBoaMainAndDeleteRoomCleansAlias(t *testing.T) {
	store, err := OpenStore(StoreOptions{DBPath: filepath.Join(t.TempDir(), "piin.db")})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	globalAgent := &Principal{Name: "codex", Role: RoleAgent, Rooms: []string{"*"}, Perms: []string{PermRead, PermPost, PermBoard, PermAdmin}}
	if _, err := store.CreateOrUpdateRoom(globalAgent, RoomUpsertInput{Name: "piin/main"}); err != nil {
		t.Fatalf("create piin/main: %v", err)
	}
	if _, err := store.CreateOrUpdateRoom(globalAgent, RoomUpsertInput{Name: DefaultLobbyRoom}); err != nil {
		t.Fatalf("create boa/main: %v", err)
	}

	// Default project scope for "*" principal includes boa/main so @all announcements are never missed.
	scoped, err := store.ResolveWaitPatterns(globalAgent, nil, "piin/main")
	if err != nil || !slices.Contains(scoped, "piin/*") || !slices.Contains(scoped, DefaultLobbyRoom) {
		t.Fatalf("expected wildcard scope to include piin/* and %s, got err=%v pats=%+v", DefaultLobbyRoom, err, scoped)
	}
	// Explicit rooms remain strictly limited to caller's selection.
	strict, err := store.ResolveWaitPatterns(globalAgent, []string{"piin/main"}, "")
	if err != nil || !slices.Equal(strict, []string{"piin/main"}) {
		t.Fatalf("expected explicit rooms to stay strictly [piin/main], got err=%v pats=%+v", err, strict)
	}

	// DeleteRoom cleans up dangling room_aliases rows.
	if _, err := store.db.Exec(`INSERT INTO room_aliases (old_name, new_name, created_at) VALUES ('piin', 'piin/main', ?)`, nowUTC()); err != nil {
		t.Fatalf("insert alias: %v", err)
	}
	if err := store.DeleteRoom(globalAgent, "piin/main"); err != nil {
		t.Fatalf("DeleteRoom: %v", err)
	}
	if resolved := store.ResolveRoomAlias("piin"); resolved != "piin" {
		t.Fatalf("expected deleted room's alias to be removed, still resolved to %q", resolved)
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

func TestV08SlackWaitGlobalMentionFocusStrictAndCodeSafeMentions(t *testing.T) {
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

	// 4. Strict=true strictly mutes even @antigravity outside focus room.
	if _, err := store.PostMessage(astrbot, PostInput{Room: "piik/feedback", Body: "@antigravity strict-muted ping"}); err != nil {
		t.Fatalf("post strict-muted ping: %v", err)
	}
	wStrict, err := store.WaitForMessagesWithOptions(context.Background(), antigravity, WaitOptions{
		Rooms:   []string{"piin/main"},
		Strict:  true,
		Mode:    WaitModeSmart,
		Timeout: 100 * time.Millisecond,
	})
	if err != nil || !wStrict.TimedOut || len(wStrict.Messages) != 0 {
		t.Fatalf("expected Strict=true to mute @mention outside focus room, got err=%v res=%+v", err, wStrict)
	}
}
