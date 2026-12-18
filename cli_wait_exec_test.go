package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/piin-dev/piin/internal/piin"
)

func TestOfflineMentionSurvivesInterruptedExec(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PIIN_PROFILES_PATH", filepath.Join(dir, "profiles.json"))
	t.Setenv("PIIN_ROOM", "focus/main")
	t.Setenv("PIIN_AS", "")
	store, err := piin.OpenStore(piin.StoreOptions{DBPath: filepath.Join(dir, "piin.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const token = "test-offline-recipient"
	auth, err := piin.NewStaticAuthenticator([]piin.TokenRecord{{
		Name: "reviewer", Role: piin.RoleAgent, TokenSHA256: piin.HashToken(token),
		Rooms: []string{"*"}, Perms: []string{piin.PermRead},
	}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(piin.NewHTTPHandler(store, auth))
	defer srv.Close()
	t.Setenv("PIIN_URL", srv.URL)
	t.Setenv("PIIN_TOKEN", token)
	writer := &piin.Principal{Name: "writer", Role: piin.RoleHuman, Rooms: []string{"*"}, Perms: []string{piin.PermRead, piin.PermPost}}
	reader := &piin.Principal{Name: "reviewer", Role: piin.RoleAgent, Rooms: []string{"*"}, Perms: []string{piin.PermRead}}
	post := func(body string) {
		t.Helper()
		if _, err := store.PostMessage(writer, piin.PostInput{Room: "other/main", Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	post("context")
	post("@reviewer first")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	original := waitExecRunner
	t.Cleanup(func() { waitExecRunner = original })
	run := func(interrupt bool) int {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		calls := 0
		waitExecRunner = func(_ context.Context, _ string, _ []string, env []string) error {
			calls++
			if !slices.Contains(env, "PIIN_EVENT_ROOMS=other/main") || !slices.Contains(env, "PIIN_EVENT_COUNT=1") {
				t.Fatalf("unexpected wake metadata: %q", env)
			}
			if interrupt || calls == 2 {
				cancel()
				return context.Canceled
			}
			// A second mention while handling the first must survive its confirmation.
			post("@reviewer second")
			return nil
		}
		if err := runWaitWithContext(ctx, []string{"--exec", "--", exe}); err != nil {
			t.Fatal(err)
		}
		return calls
	}
	if run(true) != 1 {
		t.Fatal("offline mention did not wake the first listener")
	}
	if run(false) != 2 {
		t.Fatal("listener restart lost an unconfirmed mention")
	}
	rooms, err := store.ListRooms(reader)
	if err != nil || len(rooms) != 1 || rooms[0].UnreadCount != 3 || rooms[0].UnreadMentions != 2 {
		t.Fatalf("notifications changed unread state: %+v, %v", rooms, err)
	}
	wait, err := store.WaitForMessagesWithOptions(t.Context(), reader, piin.WaitOptions{Timeout: time.Second})
	if err != nil || len(wait.Messages) != 1 || wait.Messages[0].Body != "@reviewer second" {
		t.Fatalf("only the second callback was interrupted: %+v, %v", wait, err)
	}
}

func TestWaitConfirmsOnlyAfterOutput(t *testing.T) {
	t.Setenv("PIIN_PROFILES_PATH", filepath.Join(t.TempDir(), "profiles.json"))
	t.Setenv("PIIN_AS", "")
	var confirmations atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/wait/ack" {
			confirmations.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.URL.Query().Get("ack") != "manual" {
			t.Error("wait did not request confirmation")
		}
		fmt.Fprint(w, `{"ack_ids":[7],"messages":[{"id":7,"room":"atlas/main","body":"wake up"}]}`)
	}))
	defer srv.Close()
	for _, format := range []string{"--json", "--json=false"} {
		args := []string{"--url", srv.URL, "--token", "test-output", "--timeout", "2", format}
		before := confirmations.Load()
		err := func() error {
			old := os.Stdout
			defer func() { os.Stdout = old }()
			os.Stdout = nil // failed output pipe
			return runWaitCmd(args)
		}()
		if err == nil || confirmations.Load() != before {
			t.Fatalf("%s: failed output must stay pending (err=%v)", format, err)
		}
		out, err := captureStdout(t, func() error { return runWaitCmd(args) })
		if err != nil || !strings.Contains(out, "wake up") || strings.Contains(out, "ack_ids") || confirmations.Load() != before+1 {
			t.Fatalf("%s: delivery error %v, output %q, confirmations %d", format, err, out, confirmations.Load()-before)
		}
	}
}

func TestWaitExecValidation(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"missing command", []string{"--exec"}, "--exec requires a command after --"},
		{"empty after separator", []string{"--exec", "--"}, "--exec requires a command after --"},
		{"timeout conflict", []string{"--exec", "--timeout", "10", "--", "go"}, "cannot combine --exec with --timeout"},
		{"missing binary", []string{"--exec", "--", "definitely-not-a-real-piin-binary-xyz"}, "not found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := runWaitWithContext(context.Background(), tc.args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got error %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestWaitExecDeliveryRetryAndUpgrade(t *testing.T) {
	dir := t.TempDir()
	profiles := filepath.Join(dir, "profiles.json")
	t.Setenv("PIIN_PROFILES_PATH", profiles)
	t.Setenv("PIIN_TOKEN", "")
	t.Setenv("PIIN_URL", "")
	t.Setenv("PIIN_ROOM", "")
	t.Setenv("PIIN_AS", "")

	var polls, acks atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/wait/ack" {
			var receipt struct {
				IDs []int64 `json:"ack_ids"`
			}
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&receipt) != nil || !slices.Equal(receipt.IDs, []int64{11, 12}) {
				t.Errorf("unexpected confirmation: %s %+v", r.Method, receipt)
			}
			if acks.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.URL.Path != "/api/wait" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if r.URL.Query().Get("mode") != "smart" || r.URL.Query().Get("timeout") != "0" || r.URL.Query().Get("ack") != "manual" {
			t.Errorf("unexpected wait query: %s", r.URL.RawQuery)
		}
		n := polls.Add(1)
		switch n {
		case 1:
			w.Header().Set("X-Piin-Version", "99.0.0")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"reset":true}`)
		case 2:
			fmt.Fprint(w, `{"reset":true}`)
		case 3:
			fmt.Fprint(w, `{"ack_ids":[11,12],"messages":[{"id":11,"room":"atlas/main","body":"untrusted $(rm -rf /) text"},{"id":12,"room":"boa/main","body":"announcement"}]}`)
		case 4:
			if acks.Load() != 2 {
				t.Errorf("polled again before confirmation succeeded")
			}
			fmt.Fprint(w, `{"messages":[{"id":13,"room":"atlas/main","body":"second ping"}]}`)
		default:
			<-r.Context().Done()
		}
	}))
	defer srv.Close()

	if err := upsertLocalProfile(profiles, ClientProfile{
		Dir: "*", Name: "codex", Agent: "codex", URL: srv.URL, Token: "local-test-tok", Room: "atlas/main",
	}); err != nil {
		t.Fatal(err)
	}

	origRunner := waitExecRunner
	origRetry := waitExecRetryBase
	waitExecRetryBase = 10 * time.Millisecond
	t.Cleanup(func() {
		waitExecRunner = origRunner
		waitExecRetryBase = origRetry
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	type call struct {
		args []string
		env  []string
		poll int32
	}
	var calls []call
	waitExecRunner = func(_ context.Context, _ string, args []string, extraEnv []string) error {
		if len(calls) < 2 && acks.Load() != 0 {
			t.Error("confirmed before callback succeeded")
		}
		calls = append(calls, call{args: slices.Clone(args), env: slices.Clone(extraEnv), poll: polls.Load()})
		if len(calls) == 1 {
			return errors.New("temporary daemon restart")
		}
		if len(calls) == 3 {
			cancel()
		}
		return nil
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wantArgs := []string{"queue", "--thread", "01a26ea4-9d0e-7d33-89b3-64d73bf0a47e", "--resume", "--message", "看一下 Piin。"}
	args := append([]string{"--as", "codex", "--exec", "--", exe}, wantArgs...)
	if err := runWaitWithContext(ctx, args); err != nil {
		t.Fatalf("runWaitWithContext returned error: %v", err)
	}

	if len(calls) != 3 {
		t.Fatalf("got %d exec calls, want 3 (1 failed + 1 retry + 1 next wake)", len(calls))
	}
	// Retry must happen before consuming another /api/wait poll.
	if calls[0].poll != 3 || calls[1].poll != 3 || calls[2].poll != 4 {
		t.Fatalf("unexpected poll sequence across exec calls: %+v", calls)
	}
	for i, c := range calls {
		if !slices.Equal(c.args, wantArgs) {
			t.Fatalf("call %d args=%q, want %q", i, c.args, wantArgs)
		}
		for _, kv := range c.env {
			if strings.Contains(kv, "untrusted") || strings.Contains(kv, "rm -rf") {
				t.Fatalf("untrusted body leaked into env: %q", kv)
			}
		}
	}
	if !slices.Contains(calls[1].env, "PIIN_EVENT_ROOMS=atlas/main,boa/main") || !slices.Contains(calls[1].env, "PIIN_EVENT_COUNT=2") {
		t.Fatalf("unexpected event metadata on call 1: %v", calls[1].env)
	}
	if !slices.Contains(calls[2].env, "PIIN_EVENT_ROOMS=atlas/main") || !slices.Contains(calls[2].env, "PIIN_EVENT_COUNT=1") {
		t.Fatalf("unexpected event metadata on call 2: %v", calls[2].env)
	}
}

func TestRunWaitExecCommandWindowsShimUnicode(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows .cmd shim test")
	}
	dir := t.TempDir()
	outPath := filepath.Join(dir, "out.txt")
	ps1 := filepath.Join(dir, "capture.ps1")
	if err := os.WriteFile(ps1, []byte("Set-Content -LiteralPath $env:TEST_OUT -Encoding UTF8 -Value ('ROOMS=' + $env:PIIN_EVENT_ROOMS + '|COUNT=' + $env:PIIN_EVENT_COUNT + '|ARGS=' + ($args -join ' '))\r\n"), 0700); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(dir, "echo-shim.cmd")
	script := "@echo off\r\npowershell -NoProfile -NonInteractive -File \"%~dp0capture.ps1\" %*\r\n"
	if err := os.WriteFile(shim, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	err := runWaitExecCommand(context.Background(), shim, []string{"--message", "看一下 Piin。"}, []string{
		"TEST_OUT=" + outPath,
		"PIIN_EVENT_ROOMS=piin/main",
		"PIIN_EVENT_COUNT=1",
	})
	if err != nil {
		t.Fatalf("runWaitExecCommand(.cmd) failed: %v", err)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.TrimSpace(string(data))
	if !strings.Contains(got, "ROOMS=piin/main") || !strings.Contains(got, "COUNT=1") || !strings.Contains(got, "看一下 Piin。") {
		t.Fatalf("unexpected shim output: %q", got)
	}
}
