package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/piin-dev/piin/internal/piin"
)

// waitExecRunner invokes the callback command for `piin wait --exec -- <cmd> [args...]`.
// Swappable in unit tests without spawning real external processes.
var (
	waitExecRunner    = runWaitExecCommand
	waitExecRetryBase = time.Second
)

// runWaitExecCommand runs bin with literal argv (no shell interpolation, zero untrusted message text).
// On Windows, .cmd/.bat shims (e.g. npm-installed CLIs) are invoked via PowerShell JSON splatting so
// Unicode arguments and spaces survive intact without cmd.exe quoting corruption.
func runWaitExecCommand(ctx context.Context, bin string, args []string, extraEnv []string) error {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		if ext := strings.ToLower(filepath.Ext(bin)); ext == ".cmd" || ext == ".bat" {
			data, err := json.Marshal(args)
			if err != nil {
				return err
			}
			cmd = exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
				`$a = @(ConvertFrom-Json -InputObject $env:PIIN_EXEC_ARGS); & $env:PIIN_EXEC_BIN @a; exit $LASTEXITCODE`)
			cmd.Env = append(append(os.Environ(), "PIIN_EXEC_BIN="+bin, "PIIN_EXEC_ARGS="+string(data)), extraEnv...)
		}
	}
	if cmd == nil {
		cmd = exec.CommandContext(ctx, bin, args...)
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.WaitDelay = time.Second
	return cmd.Run()
}

// waitEventEnv exposes only validated room slugs and count (never untrusted message bodies or authors).
func waitEventEnv(msgs []piin.Message) []string {
	rooms := make([]string, 0, len(msgs))
	for _, m := range msgs {
		if piin.ValidRoomName(m.Room) && !slices.Contains(rooms, m.Room) {
			rooms = append(rooms, m.Room)
		}
	}
	slices.Sort(rooms)
	return []string{
		"PIIN_EVENT_ROOMS=" + strings.Join(rooms, ","),
		"PIIN_EVENT_COUNT=" + strconv.Itoa(len(msgs)),
	}
}

// runCheckCmd performs a fast passive unread check designed for harness hooks (e.g. UserPromptSubmit).
// With --quiet, emits 0 bytes when idle. Agents ignore open ask_human counts (only humans triage asks).
func runCheckCmd(args []string) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	var cf clientFlags
	cf.bind(fs)
	watchAll := fs.Bool("all", false, "check all accessible rooms")
	quiet := fs.Bool("quiet", false, "print nothing when there are no unread messages (and stay silent on network errors)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	cli, err := cf.resolve("")
	if err != nil {
		if *quiet {
			return nil
		}
		return err
	}
	if *quiet {
		cli.SilentHints = true
	}

	var explicit []string
	for _, a := range fs.Args() {
		if norm := expandLocalRoomArg(cli.Room, a); norm != "" {
			explicit = append(explicit, norm)
		}
	}

	apiPath := "/api/rooms"
	if !*watchAll && len(explicit) == 0 && cli.Room != "" {
		apiPath += "?scope=" + url.QueryEscape(cli.Room)
	}
	status, raw, err := cli.doJSON(http.MethodGet, apiPath, nil, 8*time.Second)
	if err != nil {
		if *quiet {
			return nil
		}
		return err
	}
	if status != http.StatusOK {
		if *quiet {
			return nil
		}
		return parseAPIError(status, raw)
	}
	var resp struct {
		MeRole string             `json:"me_role"`
		Rooms  []piin.RoomSummary `json:"rooms"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		if *quiet {
			return nil
		}
		return err
	}

	isHuman := resp.MeRole == piin.RoleHuman

	type hit struct {
		Room          string `json:"room"`
		Unread        int64  `json:"unread"`
		OpenQuestions int64  `json:"open_questions"`
	}
	var hits []hit
	for _, r := range resp.Rooms {
		if len(explicit) > 0 && !piin.RoomMatchesPatterns(explicit, r.Name) {
			continue
		}
		if r.UnreadCount > 0 || (isHuman && r.OpenQuestions > 0) {
			hits = append(hits, hit{Room: r.Name, Unread: r.UnreadCount, OpenQuestions: r.OpenQuestions})
		}
	}
	if cf.asJSON {
		return printJSONValue(map[string]any{"has_unread": len(hits) > 0, "rooms": hits})
	}
	if len(hits) == 0 {
		if !*quiet {
			fmt.Println("No unread Piin messages.")
		}
		return nil
	}
	parts := make([]string, 0, len(hits))
	for _, h := range hits {
		if isHuman && h.OpenQuestions > 0 {
			parts = append(parts, fmt.Sprintf("#%s (%d unread, %d ask_human)", h.Room, h.Unread, h.OpenQuestions))
		} else {
			parts = append(parts, fmt.Sprintf("#%s (%d unread)", h.Room, h.Unread))
		}
	}
	fmt.Printf("[Piin] Unread updates: %s — run `piin read %s`\n", strings.Join(parts, ", "), hits[0].Room)
	return nil
}

// runWaitCmd blocks on the server-owned /api/wait endpoint until a matching new message arrives.
// With --exec -- <cmd> [args...], stays running and invokes the command reliably on each wake.
func runWaitCmd(args []string) error {
	ctx, stopSig := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSig()
	return runWaitWithContext(ctx, args)
}

func runWaitWithContext(parentCtx context.Context, args []string) error {
	before, after := args, []string(nil)
	hasSep := false
	if idx := slices.Index(args, "--"); idx >= 0 {
		before = args[:idx]
		after = args[idx+1:]
		hasSep = true
	}

	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	var cf clientFlags
	cf.bind(fs)
	watchAll := fs.Bool("all", false, "focus all accessible rooms (instead of only the bound project)")
	mentionOnly := fs.Bool("mention-only", false, "wake strictly on @self, @all, or (for humans) ask_human across all accessible rooms")
	allMessages := fs.Bool("all-messages", false, "wake on every peer message in focused room(s) (plus global @self/@all)")
	timeoutSec := fs.Int("timeout", 0, "max seconds to wait (0 = wait indefinitely; exits 124 on timeout)")
	execMode := fs.Bool("exec", false, "stay running and invoke the command after -- on every wake")
	if err := parseFlagsFlexible(fs, before); err != nil {
		return err
	}
	if *mentionOnly && *allMessages {
		return errors.New("cannot combine --mention-only and --all-messages")
	}

	var execBin string
	var execArgs []string
	var posRooms []string
	posRooms = append(posRooms, fs.Args()...)
	if *execMode {
		if *timeoutSec > 0 {
			return errors.New("cannot combine --exec with --timeout")
		}
		if len(after) == 0 {
			return errors.New("--exec requires a command after -- (example: piin wait --exec -- <cmd> [args...])")
		}
		var err error
		execBin, err = exec.LookPath(after[0])
		if err != nil {
			return fmt.Errorf("exec command %q not found: %w", after[0], err)
		}
		execArgs = after[1:]
	} else if hasSep {
		posRooms = append(posRooms, after...)
	}

	cli, err := cf.resolve("")
	if err != nil {
		return err
	}

	var explicit []string
	for _, a := range posRooms {
		if norm := expandLocalRoomArg(cli.Room, a); norm != "" {
			explicit = append(explicit, norm)
		}
	}

	ctx := parentCtx
	var deadline time.Time
	if *timeoutSec > 0 {
		deadline = time.Now().Add(time.Duration(*timeoutSec) * time.Second)
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}

	backoff := time.Second
	sleepBackoff := func() {
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
			backoff = min(backoff*2, 10*time.Second)
		}
	}

	for {
		if ctx.Err() != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				if cf.asJSON {
					fmt.Println(`{"timed_out":true,"messages":[]}`)
				} else {
					fmt.Println("No new messages (timed out).")
				}
				return exitCodeError{code: 124}
			}
			return nil
		}

		// In --exec daemon mode, refresh local profile on each wait so credential rotation needs no restart.
		if *execMode {
			if refreshed, rErr := cf.resolve(""); rErr == nil {
				cli = refreshed
			}
			cli.SilentHints = true
		}

		q := url.Values{}
		q.Set("ack", "manual")
		if *timeoutSec > 0 {
			rem := int(time.Until(deadline).Seconds())
			if rem < 1 {
				rem = 1
			}
			q.Set("timeout", strconv.Itoa(rem))
		} else {
			q.Set("timeout", "0")
		}
		if *mentionOnly {
			q.Set("mode", piin.WaitModeMention)
		} else if *allMessages {
			q.Set("mode", piin.WaitModeAll)
		} else {
			q.Set("mode", piin.WaitModeSmart)
		}
		if !*watchAll {
			if len(explicit) > 0 {
				q.Set("rooms", strings.Join(explicit, ","))
			} else if cli.Room != "" {
				q.Set("scope", cli.Room)
			}
		}

		status, raw, upgradedVer, err := readWaitWithWatchdog(ctx, cli, "/api/wait?"+q.Encode())
		if upgradedVer != "" {
			if *execMode {
				fmt.Fprintf(os.Stderr, "[Piin] Server upgraded to v%s (local CLI is v%s); continuing to listen.\n", upgradedVer, piin.ServerVersion)
				continue
			}
			if cf.asJSON {
				return printJSONValue(map[string]any{
					"server_upgraded": true,
					"from":            piin.ServerVersion,
					"to":              upgradedVer,
					"messages":        []piin.Message{},
				})
			}
			fmt.Printf("[Piin] Server upgraded to v%s (local CLI is v%s). After an authorized `piin update`, run `piin guide`. Resume `piin wait`.\n", upgradedVer, piin.ServerVersion)
			return nil
		}
		if err != nil {
			if ctx.Err() != nil {
				continue
			}
			sleepBackoff()
			continue
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusBadRequest {
			return parseAPIError(status, raw)
		}
		if status != http.StatusOK {
			sleepBackoff()
			continue
		}

		// Empty / whitespace-only body means server closed cleanly on restart/shutdown — reconnect!
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			sleepBackoff()
			continue
		}
		var errProbe struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(trimmed, &errProbe) == nil && errProbe.Error != "" {
			sleepBackoff()
			continue
		}

		var res piin.WaitResult
		if err := json.Unmarshal(trimmed, &res); err != nil {
			sleepBackoff()
			continue
		}
		backoff = time.Second

		// Server signaled ACL/token/namespace reset: reconnect immediately to re-authenticate and re-resolve rooms.
		if res.Reset {
			select {
			case <-ctx.Done():
			case <-time.After(200 * time.Millisecond):
			}
			continue
		}

		// Guard against premature server/proxy timeouts when waiting indefinitely or before deadline.
		if (res.TimedOut || len(res.Messages) == 0) && (*timeoutSec == 0 || time.Now().Add(500*time.Millisecond).Before(deadline)) {
			sleepBackoff()
			continue
		}
		timedOut := res.TimedOut || len(res.Messages) == 0
		if timedOut {
			if cf.asJSON {
				if err := printRawJSON(trimmed); err != nil {
					return err
				}
			} else {
				fmt.Println("No new messages (timed out).")
			}
			return exitCodeError{code: 124}
		}
		if *execMode {
			extraEnv := waitEventEnv(res.Messages)
			retryDelay := waitExecRetryBase
			for ctx.Err() == nil {
				if err := waitExecRunner(ctx, execBin, execArgs, extraEnv); err == nil {
					break
				} else if ctx.Err() != nil {
					return nil
				} else {
					fmt.Fprintf(os.Stderr, "[Piin] --exec failed (%v); retrying in %s\n", err, retryDelay)
					select {
					case <-ctx.Done():
						return nil
					case <-time.After(retryDelay):
						retryDelay = min(retryDelay*2, 30*time.Second)
					}
				}
			}
		} else if cf.asJSON {
			// The receipt is internal to the CLI. Preserve the public wait output.
			out := res
			out.AckIDs = nil
			if err := printJSONValue(out); err != nil {
				return err
			}
		} else {
			for _, m := range res.Messages {
				if _, err := fmt.Printf("[#%s] ", m.Room); err != nil {
					return err
				}
				if err := printMessageLine(m); err != nil {
					return err
				}
			}
		}

		// An older server already advanced its cursor and sends no receipt.
		// After a successful callback, retry only the acknowledgement.
		for len(res.AckIDs) > 0 && ctx.Err() == nil {
			ackCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			status, raw, err := cli.doJSONWithContext(ackCtx, http.MethodPost, "/api/wait/ack", map[string][]int64{"ack_ids": res.AckIDs})
			cancel()
			if err == nil && status == http.StatusNoContent {
				break
			}
			if err == nil {
				err = parseAPIError(status, raw)
			}
			if !*execMode || (status >= 400 && status < 500 && status != http.StatusTooManyRequests) {
				return fmt.Errorf("confirm wait delivery: %w", err)
			}
			fmt.Fprintf(os.Stderr, "[Piin] Could not confirm wait delivery (%v); retrying acknowledgement\n", err)
			sleepBackoff()
		}
		if !*execMode {
			return nil
		}
	}
}

// readWaitWithWatchdog reads /api/wait while enforcing ResponseHeaderTimeout (30s),
// waking immediately once when X-Piin-Version jumps to a newer server release, and
// resetting a 45s read-stall watchdog on every server heartbeat space (" ").
func readWaitWithWatchdog(ctx context.Context, cli resolvedClient, apiPath string) (int, []byte, string, error) {
	attemptCtx, cancelAttempt := context.WithCancel(ctx)
	defer cancelAttempt()

	req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, cli.URL+apiPath, nil)
	if err != nil {
		return 0, nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+cli.Token)
	req.Header.Set("User-Agent", "piin-cli/"+piin.ServerVersion)

	httpCli := &http.Client{
		Transport: &http.Transport{
			ResponseHeaderTimeout: 30 * time.Second,
		},
	}
	resp, err := httpCli.Do(req)
	if err != nil {
		return 0, nil, "", err
	}
	defer resp.Body.Close()

	if srvVer := strings.TrimSpace(resp.Header.Get("X-Piin-Version")); srvVer != "" && claimServerVersionHint(cli.URL, srvVer) {
		cancelAttempt()
		return resp.StatusCode, nil, srvVer, nil
	}

	activityCh := make(chan struct{}, 1)
	watchdogDone := make(chan struct{})
	go func() {
		defer close(watchdogDone)
		t := time.NewTimer(45 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-attemptCtx.Done():
				return
			case <-activityCh:
				if !t.Stop() {
					select {
					case <-t.C:
					default:
					}
				}
				t.Reset(45 * time.Second)
			case <-t.C:
				cancelAttempt()
				return
			}
		}
	}()

	var buf bytes.Buffer
	chunk := make([]byte, 4096)
	const maxBody = 16 * 1024 * 1024
	for {
		n, rErr := resp.Body.Read(chunk)
		if n > 0 {
			select {
			case activityCh <- struct{}{}:
			default:
			}
			if buf.Len()+n > maxBody {
				cancelAttempt()
				<-watchdogDone
				return resp.StatusCode, nil, "", errors.New("wait response exceeded size limit")
			}
			buf.Write(chunk[:n])
		}
		if rErr == io.EOF {
			cancelAttempt()
			<-watchdogDone
			return resp.StatusCode, buf.Bytes(), "", nil
		}
		if rErr != nil {
			cancelAttempt()
			<-watchdogDone
			return resp.StatusCode, nil, "", rErr
		}
	}
}
