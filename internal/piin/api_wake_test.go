package piin

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestWakeTestDeviceReceipt(t *testing.T) {
	env := setupJoinTestEnv(t)
	_, device, token, err := env.auth.AddDeviceToken("codex", "test laptop", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _, other, err := env.auth.AddDeviceToken("codex", "test desktop", nil)
	if err != nil {
		t.Fatal(err)
	}
	key := wakeDevice{"codex", device.ID}
	endpoint := "/api/admin/tokens/codex/devices/" + device.ID + "/wake-test"
	check := func(identity string) (int, string) {
		st, _, data := env.doJSON("POST", endpoint, identity, "", nil)
		var res struct {
			Status string `json:"status"`
		}
		_ = json.Unmarshal(data, &res)
		return st, res.Status
	}
	if st, _ := check(env.peerTok); st != 403 {
		t.Fatalf("peer could request test %d", st)
	}
	if st, res := check(env.ownerTok); st != 200 || res != "offline" {
		t.Fatalf("offline %d %s", st, res)
	}
	for _, status := range []string{"queued", "failed", "resume_unconfirmed"} {
		wait := make(chan WaitResult, 1)
		go func() {
			_, _, data := env.doJSON("GET", "/api/wait?mode=mention&timeout=3&wake=codex", token, "", nil)
			var res WaitResult
			_ = json.Unmarshal(data, &res)
			wait <- res
		}()
		deadline := time.Now().Add(2 * time.Second)
		for {
			if _, ready := env.api.wakeTests.listeners.Load(key); ready {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("no active listener")
			}
			time.Sleep(time.Millisecond)
		}
		done := make(chan string, 1)
		go func() { _, s := check(env.ownerTok); done <- s }()
		res := <-wait
		if res.WakeTest == "" || len(res.Messages) != 0 || res.TimedOut {
			t.Fatalf("unexpected wake result %#v", res)
		}
		ack := func(who, id string) int {
			code, _, _ := env.doJSON(http.MethodPost, "/api/wake-test/ack", who, "", map[string]string{"id": id, "status": status})
			return code
		}
		if ack(other, res.WakeTest) != 404 || ack(token, "stale") != 404 {
			t.Fatal("receipt should be device and request specific")
		}
		if ack(token, res.WakeTest) != 204 {
			t.Fatal("device receipt failed")
		}
		if got := <-done; got != status {
			t.Fatalf("got %s want %s", got, status)
		}
		if ack(token, res.WakeTest) != 404 {
			t.Fatal("late receipt was accepted")
		}
	}
	if _, ok := env.api.wakeTests.checks.Load(key); ok {
		t.Fatal("test left in memory")
	}
	if _, ok := env.api.wakeTests.listeners.Load(key); ok {
		t.Fatal("idle listener left behind")
	}
}
