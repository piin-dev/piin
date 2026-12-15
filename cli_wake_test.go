package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestWakeReceipts(t *testing.T) {
	for _, tc := range []struct {
		out  string
		err  error
		want string
	}{
		{"Queued message example", nil, "queued"},
		{"Queued message example\nwarning: could not resume", nil, "resume_unconfirmed"},
		{"unexpected output", nil, "unconfirmed"},
		{"", errors.New("host unavailable"), "failed"},
	} {
		if got := wakeReceipt(tc.out, tc.err); got != tc.want {
			t.Errorf("got %s, want %s", got, tc.want)
		}
	}
	if wakePrompt != "看一下 Piin。" {
		t.Fatal("the notification must contain only the neutral prompt")
	}
	if err := runWake([]string{"install", "--thread", "bad id"}); err == nil {
		t.Fatal("expected invalid thread to fail before installing")
	}
}

func TestWakeTwoMentionsAndRetry(t *testing.T) {
	dir := t.TempDir()
	for _, k := range []string{"PIIN_TOKEN", "PIIN_URL", "PIIN_ROOM", "PIIN_AS"} {
		t.Setenv(k, "")
	}
	marker := filepath.Join(dir, "pending")
	profiles := filepath.Join(dir, "profiles.json")
	t.Setenv("PIIN_PROFILES_PATH", profiles)
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/wait" || r.URL.Query().Get("mode") != "mention" || r.URL.Query().Get("timeout") != "50" {
			t.Error("unexpected wait request")
		}
		switch n := polls.Add(1); n {
		case 1:
			fmt.Fprint(w, `{"reset":true}`)
		case 2:
			fmt.Fprint(w, `{"timed_out":true}`)
		default:
			fmt.Fprintf(w, `{"messages":[{"id":%d,"room":"test/main","body":"some test message"}]}`, n)
		}
	}))
	defer srv.Close()
	if err := upsertLocalProfile(profiles, ClientProfile{Dir: "*", Name: "codex", Agent: "codex", URL: srv.URL, Token: "local-test", Room: "test/main"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	calls := 0
	deliver := func(context.Context) string {
		calls++
		if data, err := os.ReadFile(marker); err != nil || string(data) != "pending\n" {
			t.Fatal("expected an opaque pending flag")
		}
		if calls == 1 {
			return "failed"
		}
		if calls == 2 && polls.Load() != 3 {
			t.Error("consumed another wait before retry")
		}
		if calls == 3 {
			cancel()
		}
		return "queued"
	}
	if err := listenForWake(ctx, "codex", marker, deliver); err != nil {
		t.Fatal(err)
	}
	if calls != 3 || polls.Load() != 4 {
		t.Fatalf("%d deliveries for %d waits", calls, polls.Load())
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("pending marker remains after delivery")
	}
}
