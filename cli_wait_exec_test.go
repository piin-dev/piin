package main

import (
	"context"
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
)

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

	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/wait" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if r.URL.Query().Get("mode") != "smart" || r.URL.Query().Get("timeout") != "0" {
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
			fmt.Fprint(w, `{"messages":[{"id":11,"room":"atlas/main","body":"untrusted $(rm -rf /) text"},{"id":12,"room":"boa/main","body":"announcement"}]}`)
		case 4:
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
