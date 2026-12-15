package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/piin-dev/piin/internal/piin"
)

const wakePrompt = "看一下 Piin。"
const wakeUsage = "usage: piin wake run|install|status|remove [--as codex] [--thread <session UUID>]"

var wakeThreadID = regexp.MustCompile(`(?i)^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$`)

func runWake(args []string) error {
	if len(args) < 1 {
		return errors.New(wakeUsage)
	}
	action := args[0]
	fs := flag.NewFlagSet("wake", flag.ContinueOnError)
	alias := fs.String("as", "codex", "bound Piin profile alias")
	thread := fs.String("thread", os.Getenv("CODEX_THREAD_ID"), "existing Codex session UUID (default CODEX_THREAD_ID)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 || !piin.ValidPrincipalName(*alias) {
		return errors.New(wakeUsage)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	profiles, err := defaultProfilesPath()
	if err != nil {
		return err
	}
	profiles, err = filepath.Abs(profiles)
	if err != nil {
		return err
	}
	key := cwd + "\x00" + profiles + "\x00" + *alias
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	sum := sha256.Sum256([]byte(key))
	id := fmt.Sprintf("%x", sum[:8])
	switch action {
	case "remove", "status":
		return manageWakeTask(action, id, cwd, profiles, *alias, "")
	case "run", "install":
	default:
		return errors.New(wakeUsage)
	}
	if !wakeThreadID.MatchString(*thread) {
		return errors.New("run inside the target Codex session or supply --thread with its UUID")
	}
	if os.Getenv("PIIN_TOKEN") != "" || os.Getenv("PIIN_URL") != "" {
		return errors.New("wake uses a saved binding. Unset PIIN_TOKEN and PIIN_URL first")
	}
	if _, err = resolveClient("", "", "", *alias); err != nil {
		return err
	}
	bin, err := exec.LookPath("codex")
	if err != nil {
		return fmt.Errorf("Codex CLI is required for wake: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// Stopping a login task can terminate its PowerShell host alone. Tie
	// this worker to that exact process so no orphan keeps consuming waits.
	if parent := os.Getenv("PIIN_WAKE_PARENT"); action == "run" && runtime.GOOS == "windows" && parent != "" {
		pid, err := strconv.Atoi(parent)
		if err != nil || pid <= 0 || pid != os.Getppid() {
			return errors.New("wake task host exited")
		}
		host, err := os.FindProcess(pid)
		if err != nil {
			return fmt.Errorf("open wake task host: %w", err)
		}
		go func() { _, _ = host.Wait(); stop() }()
	}
	help, err := runCodex(ctx, bin, "queue", "--help")
	if err != nil {
		return fmt.Errorf("checking codex queue support: %w", err)
	}
	if !strings.Contains(help, "--resume") || !strings.Contains(help, "--thread") {
		return errors.New("this Codex CLI needs queue --thread and --resume support")
	}
	if action == "install" {
		return manageWakeTask(action, id, cwd, profiles, *alias, *thread)
	}
	if _, err = runCodex(ctx, bin, "app-server", "daemon", "start"); err != nil {
		return fmt.Errorf("could not start the local Codex daemon: %w", err)
	}
	deliver := func(ctx context.Context) string {
		output, err := runCodex(ctx, bin, "queue", "--thread", *thread, "--resume", "--message", wakePrompt)
		return wakeReceipt(output, err)
	}
	return listenForWake(ctx, *alias, profiles+".wake-"+id+".pending", deliver)
}

func runCodex(parent context.Context, path string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	// Windows npm installs a command shim. Keep values out of the script
	// and pass Unicode arguments as separate strings.
	if runtime.GOOS == "windows" && strings.EqualFold(filepath.Ext(path), ".cmd") {
		data, _ := json.Marshal(args)
		cmd = exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
			`$a = ConvertFrom-Json -InputObject $env:PIIN_WAKE_ARGS; & $env:PIIN_WAKE_BIN @a; exit $LASTEXITCODE`)
		cmd.Env = append(os.Environ(), "PIIN_WAKE_BIN="+path, "PIIN_WAKE_ARGS="+string(data))
	}
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// A queue receipt does not guarantee that the target resumed. Never
// submit it a second time just because the resume step warned.
func wakeReceipt(output string, err error) string {
	lower := strings.ToLower(output)
	if strings.Contains(lower, "queued message ") {
		if err != nil || (strings.Contains(lower, "resume") && (strings.Contains(lower, "warn") || strings.Contains(lower, "fail"))) {
			return "resume_unconfirmed"
		}
		return "queued"
	}
	if err != nil {
		return "failed"
	}
	return "unconfirmed"
}

func wakePause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// Only a delivery flag is persisted. Room text and IDs never reach the host.
// A failed queue attempt must be retried before consuming another notification.
func listenForWake(ctx context.Context, alias, marker string, deliver func(context.Context) string) error {
	_, err := os.Stat(marker)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	pending := err == nil
	backoff := time.Second
	retry := func() { wakePause(ctx, backoff); backoff = min(30*time.Second, backoff*2) }
	for ctx.Err() == nil {
		if pending {
			receipt := deliver(ctx)
			fmt.Fprintln(os.Stderr, "Piin wake:", receipt)
			if receipt == "failed" {
				retry()
				continue
			}
			if err := os.Remove(marker); err != nil && !os.IsNotExist(err) {
				return err
			}
			pending = false
			backoff = time.Second
		}
		cli, err := resolveClient("", "", "", alias)
		if err != nil {
			return err
		}
		cli.SilentHints = true
		started := time.Now()
		status, raw, newVersion, err := readWaitWithWatchdog(ctx, cli, "/api/wait?mode=mention&timeout=50&wake=codex")
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			retry()
			continue
		}
		if newVersion != "" {
			fmt.Fprintln(os.Stderr, "Piin server updated. Reconnecting.")
			continue
		}
		if status >= 400 && status < 500 && status != http.StatusTooManyRequests {
			return parseAPIError(status, raw)
		}
		var result piin.WaitResult
		if status != 200 || json.Unmarshal(raw, &result) != nil {
			retry()
			continue
		}
		if result.Reset {
			wakePause(ctx, 200*time.Millisecond)
			continue
		}
		if result.TimedOut {
			if time.Since(started) < 49*time.Second {
				retry()
			} else {
				backoff = time.Second
			}
			continue
		}
		if result.WakeTest != "" {
			receipt := deliver(ctx)
			if receipt != "unconfirmed" {
				ack, cancel := context.WithTimeout(ctx, 2*time.Second)
				code, _, err := cli.doJSONWithContext(ack, http.MethodPost, "/api/wake-test/ack", map[string]string{"id": result.WakeTest, "status": receipt})
				cancel()
				if err != nil || code != http.StatusNoContent {
					fmt.Fprintln(os.Stderr, "Piin wake test receipt not confirmed")
				}
			}
			continue
		}
		if len(result.Messages) == 0 {
			retry()
			continue
		}
		backoff = time.Second
		pending = true
		if err := os.WriteFile(marker, []byte("pending\n"), 0600); err != nil {
			fmt.Fprintln(os.Stderr, "Piin wake cannot persist retry flag. Retrying in memory.")
		}
	}
	return nil
}
