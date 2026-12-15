package piin

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestTokenDeviceLoginLifecycle(t *testing.T) {
	env := setupJoinTestEnv(t)
	type loginResult struct {
		Device DeviceSummary `json:"device"`
		Token  string        `json:"token"`
	}
	login := func(primary, client string) loginResult {
		t.Helper()
		status, header, data := env.doJSON("POST", "/api/me/device", primary, "", map[string]string{"client": client, "label": "test"})
		var out loginResult
		if status != 201 || header.Get("Cache-Control") != "no-store" || json.Unmarshal(data, &out) != nil || out.Token == "" || out.Token == primary || out.Device.ID == "" || out.Device.Method != "token_"+client {
			t.Fatalf("unexpected device response %d", status)
		}
		return out
	}
	statusFor := func(tok string) int {
		st, _, _ := env.doJSON("GET", "/api/me", tok, "", nil)
		return st
	}
	first := login(env.codexTok, "web")
	second := login(env.codexTok, "web")
	terminal := login(env.codexTok, "cli")
	if first.Device.ID == second.Device.ID {
		t.Fatal("same label did not produce distinct sign-ins")
	}
	_, codeDev, codeToken, err := env.auth.AddDeviceToken("codex", "workstation", nil)
	if err != nil || codeDev.Method != loginCode {
		t.Fatal("code approval failed")
	}
	for i := 0; i < 3; i++ {
		if statusFor(env.codexTok) != 200 || statusFor(terminal.Token) != 200 {
			t.Fatal("device or API access missing")
		}
	}
	_, _, raw := env.doJSON("GET", "/api/me", first.Token, "", nil)
	var me struct {
		DeviceID    string `json:"device_id"`
		LoginMethod string `json:"login_method"`
	}
	if json.Unmarshal(raw, &me) != nil || me.DeviceID != first.Device.ID || me.LoginMethod != loginWeb {
		t.Fatal("wrong current device")
	}
	_, _, data := env.doJSON("GET", "/api/admin/tokens", env.ownerTok, "", nil)
	var body struct {
		Members []AdminTokenView `json:"tokens"`
	}
	if json.Unmarshal(data, &body) != nil || strings.Contains(string(data), "token_sha256") || strings.Contains(string(data), first.Token) {
		t.Fatal("invalid admin metadata")
	}
	view, ok := func() (AdminTokenView, bool) {
		for _, p := range body.Members {
			if p.Name == "codex" {
				return p, true
			}
		}
		return AdminTokenView{}, false
	}()
	if !ok || len(view.Devices) != 4 {
		t.Fatal("normal requests should not add devices")
	}
	for _, tok := range []string{first.Token, terminal.Token, codeToken} {
		if st, _, _ := env.doJSON("POST", "/api/me/device", tok, "", map[string]string{"client": "cli"}); st != 403 {
			t.Fatal("device should not enroll other devices")
		}
	}
	if st, _, _ := env.doJSON(http.MethodDelete, "/api/admin/tokens/codex/devices/"+first.Device.ID, env.ownerTok, "", nil); st != 200 {
		t.Fatal("remove failed")
	}
	if statusFor(first.Token) != 401 || statusFor(second.Token) != 200 || statusFor(terminal.Token) != 200 || statusFor(env.codexTok) != 200 {
		t.Fatal("individual device removal affected other credentials")
	}
	if st, _, _ := env.doJSON("DELETE", "/api/me/device", terminal.Token, "", nil); st != 204 || statusFor(terminal.Token) != 401 {
		t.Fatal("CLI logout failed")
	}
	if st, _, _ := env.doJSON("DELETE", "/api/me/device", codeToken, "", nil); st != 403 {
		t.Fatal("code approval removed via sign-out")
	}
	if st, _, _ := env.doJSON("POST", "/api/admin/tokens/codex/rotate", env.ownerTok, "", nil); st != 200 {
		t.Fatal("rotate failed")
	}
	if statusFor(env.codexTok) != 401 || statusFor(second.Token) != 401 || statusFor(codeToken) != 200 {
		t.Fatal("token rotation lifecycle failed")
	}
	if _, _, _, err := env.auth.issueDevice("codex", "old", loginWeb, HashToken(env.codexTok), nil); !errors.Is(err, ErrMemberChanged) {
		t.Fatal("stale sign-in escaped rotation")
	}
	self := login(env.ownerTok, "web")
	other := login(env.ownerTok, "web")
	if st, _, _ := env.doJSON("POST", "/api/admin/tokens/owner/rotate", self.Token, "", nil); st != 200 {
		t.Fatal("self rotation failed")
	}
	if statusFor(self.Token) != 200 || statusFor(other.Token) != 401 || statusFor(env.ownerTok) != 401 {
		t.Fatal("self rotation did not retain exactly the initiating browser")
	}
	restarted, err := NewFileAuthenticator(env.tokensPath)
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := restarted.Authenticate(self.Token); !ok || p.CredentialMethod != loginWeb {
		t.Fatal("method lost on restart")
	}
	if _, ok := restarted.Authenticate(other.Token); ok {
		t.Fatal("signed-out device survived restart")
	}
}
