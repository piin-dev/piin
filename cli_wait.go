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
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/piin-dev/piin/internal/piin"
)

// runCheckCmd performs a fast passive unread check designed for harness hooks (e.g. UserPromptSubmit).
// With --quiet, emits 0 bytes when idle. Agents ignore open ask_human counts (only humans triage asks).
func runCheckCmd(args []string) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	var cf clientFlags
	cf.bind(fs)
	roomsCSV := fs.String("rooms", "", "comma-separated rooms to check (defaults to bound project's rooms)")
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

	explicit := splitCSV(*roomsCSV)
	for _, a := range fs.Args() {
		if a = strings.TrimSpace(strings.TrimPrefix(a, "#")); a != "" {
			explicit = append(explicit, a)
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

// runWatchCmd is a backwards-compatible alias for `piin wait` defaulting to --timeout 0 (wait indefinitely).
func runWatchCmd(args []string) error {
	return runBlockingWait("watch", 0, args)
}

// runWaitCmd blocks on the server-owned /api/wait endpoint until a matching new message arrives.
func runWaitCmd(args []string) error {
	return runBlockingWait("wait", 0, args)
}

func runBlockingWait(cmdName string, defaultTimeout int, args []string) error {
	fs := flag.NewFlagSet(cmdName, flag.ContinueOnError)
	var cf clientFlags
	cf.bind(fs)
	roomsCSV := fs.String("rooms", "", "focus specific room(s) while still waking on @self/@all across all accessible rooms")
	watchAll := fs.Bool("all", false, "focus all accessible rooms (instead of only the bound project)")
	strictRooms := fs.Bool("strict", false, "strictly restrict even @mentions to the focused room(s)")
	mentionOnly := fs.Bool("mention-only", false, "wake strictly on @self, @all, or (for humans) ask_human across all accessible rooms")
	allMessages := fs.Bool("all-messages", false, "wake on every peer message in focused room(s) (plus global @self/@all)")
	timeoutSec := fs.Int("timeout", defaultTimeout, "max seconds to wait (0 = wait indefinitely; exits 124 on timeout)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	if *mentionOnly && *allMessages {
		return errors.New("cannot combine --mention-only and --all-messages")
	}

	cli, err := cf.resolve("")
	if err != nil {
		return err
	}

	var explicit []string
	for _, r := range splitCSV(*roomsCSV) {
		if norm := expandLocalRoomArg(cli.Room, r); norm != "" {
			explicit = append(explicit, norm)
		}
	}
	for _, a := range fs.Args() {
		if norm := expandLocalRoomArg(cli.Room, a); norm != "" {
			explicit = append(explicit, norm)
		}
	}

	ctx, stopSig := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSig()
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

		q := url.Values{}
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
			q.Set("mention", "1")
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
		if *strictRooms {
			q.Set("strict", "1")
		}

		status, raw, upgradedVer, err := readWaitWithWatchdog(ctx, cli, "/api/wait?"+q.Encode())
		if upgradedVer != "" {
			if cf.asJSON {
				return printJSONValue(map[string]any{
					"server_upgraded": true,
					"from":            piin.ServerVersion,
					"to":              upgradedVer,
					"messages":        []piin.Message{},
				})
			}
			fmt.Printf("[Piin] Server upgraded to v%s (local CLI is v%s) — run `piin update` (auto-refreshes local skill), then re-arm `piin wait`.\n", upgradedVer, piin.ServerVersion)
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
		if cf.asJSON {
			if err := printRawJSON(trimmed); err != nil {
				return err
			}
			if timedOut {
				return exitCodeError{code: 124}
			}
			return nil
		}
		if timedOut {
			fmt.Println("No new messages (timed out).")
			return exitCodeError{code: 124}
		}
		for _, m := range res.Messages {
			fmt.Printf("[#%s] ", m.Room)
			printMessageLine(m)
		}
		return nil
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

