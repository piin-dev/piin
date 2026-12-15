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
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/piin-dev/piin/internal/piin"
)

// ClientProfile binds a local project directory (or "*" for global fallback) and optional agent alias
// to a Piin server, project-scoped Bearer token, and optional default room.
// Stored outside Git repos in ~/.piin/profiles.json (mode 0600).
type ClientProfile struct {
	TokenDevice bool     `json:"token_device,omitempty"` // this binding owns a CLI token sign-in
	Dir         string   `json:"dir"`
	Agent       string   `json:"agent,omitempty"`
	URL         string   `json:"url"`
	Token       string   `json:"token"`
	Room        string   `json:"room,omitempty"`
	Name        string   `json:"name,omitempty"`
	Rooms       []string `json:"rooms,omitempty"` // legacy field kept readable; live my_rooms comes from /api/rooms
}

type clientProfilesFile struct {
	Profiles []ClientProfile `json:"profiles"`
}

type resolvedClient struct {
	URL         string
	Token       string
	Room        string
	MatchedDir  string
	Agent       string
	Name        string
	Source      string // why this profile/auth was chosen: "flag" | "env" | "as" | "harness" | "dir" | "global"
	SilentHints bool
}

func defaultProfilesPath() (string, error) {
	if custom := strings.TrimSpace(os.Getenv("PIIN_PROFILES_PATH")); custom != "" {
		return custom, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("locate home dir: %w", err)
	}
	return filepath.Join(home, ".piin", "profiles.json"), nil
}

func normalizeServerURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("server URL is required")
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid server URL %q", raw)
	}
	p := strings.TrimRight(u.Path, "/")
	p = strings.TrimSuffix(p, "/mcp")
	u.Path = p
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), nil
}

func normalizeDirKey(dir string) (string, error) {
	if strings.TrimSpace(dir) == "*" {
		return "*", nil
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil && resolved != "" {
		abs = resolved
	}
	return filepath.Clean(abs), nil
}

func detectHarnessAlias() string {
	if os.Getenv("CLAUDECODE") != "" || os.Getenv("CLAUDE_CODE_ENTRYPOINT") != "" {
		return "claude"
	}
	if os.Getenv("CODEX_CI") != "" || os.Getenv("CODEX_SANDBOX") != "" || os.Getenv("CODEX_THREAD_ID") != "" {
		return "codex"
	}
	if os.Getenv("ANTIGRAVITY_AGENT") != "" {
		return "antigravity"
	}
	if os.Getenv("GEMINI_CLI") != "" {
		return "gemini"
	}
	return ""
}

// profileMatchesAlias matches ONLY exact Agent alias or exact principal Name (never ambiguous suffix heuristics).
func profileMatchesAlias(pr *ClientProfile, alias string) bool {
	a := strings.ToLower(strings.TrimSpace(alias))
	if a == "" {
		return false
	}
	return strings.EqualFold(pr.Agent, a) || strings.EqualFold(pr.Name, a)
}

func pickProfileFromBucket(bucket []*ClientProfile, explicitAs string) (*ClientProfile, string, error) {
	if len(bucket) == 0 {
		return nil, "", nil
	}
	if explicitAs != "" {
		for _, pr := range bucket {
			if profileMatchesAlias(pr, explicitAs) {
				return pr, "as:" + explicitAs, nil
			}
		}
		return nil, "", fmt.Errorf("no Piin profile matching --as %q in %s (bind it with `piin join <url> --token <tok> --as %s`)", explicitAs, bucket[0].Dir, explicitAs)
	}
	if len(bucket) == 1 {
		src := "dir"
		if bucket[0].Dir == "*" {
			src = "global"
		}
		return bucket[0], src, nil
	}
	if detected := detectHarnessAlias(); detected != "" {
		for _, pr := range bucket {
			if profileMatchesAlias(pr, detected) {
				return pr, "harness:" + detected, nil
			}
		}
	}
	for _, pr := range bucket {
		if pr.Agent == "" {
			src := "dir"
			if pr.Dir == "*" {
				src = "global"
			}
			return pr, src, nil
		}
	}
	aliases := make([]string, 0, len(bucket))
	for _, pr := range bucket {
		label := pr.Agent
		if label == "" {
			label = pr.Name
		}
		aliases = append(aliases, label)
	}
	return nil, "", fmt.Errorf("multiple Piin profiles are bound to %s (%s) — specify `--as <alias>` or set `PIIN_AS`", bucket[0].Dir, strings.Join(aliases, ", "))
}

func dirMatches(cwd, profileDir string) bool {
	if profileDir == "*" {
		return false
	}
	c := filepath.Clean(cwd)
	p := filepath.Clean(profileDir)
	if runtime.GOOS == "windows" {
		c = strings.ToLower(c)
		p = strings.ToLower(p)
	}
	if c == p {
		return true
	}
	sep := string(os.PathSeparator)
	if !strings.HasSuffix(p, sep) {
		p += sep
	}
	return strings.HasPrefix(c, p)
}

func loadProfiles(path string) (clientProfilesFile, error) {
	var pf clientProfilesFile
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return pf, nil
		}
		return pf, err
	}
	if err := json.Unmarshal(raw, &pf); err != nil {
		return pf, fmt.Errorf("parse %s: %w", path, err)
	}
	return pf, nil
}

func saveProfilesAtomic(path string, pf clientProfilesFile) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(pf, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(dir, ".profiles-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func resolveClient(flagURL, flagToken, flagRoom, flagAs string) (resolvedClient, error) {
	var res resolvedClient
	wantAs := strings.ToLower(strings.TrimSpace(flagAs))
	asFromEnv := false
	if wantAs == "" {
		if envAs := strings.ToLower(strings.TrimSpace(os.Getenv("PIIN_AS"))); envAs != "" {
			wantAs = envAs
			asFromEnv = true
		}
	}

	if pPath, err := defaultProfilesPath(); err == nil {
		if pf, err := loadProfiles(pPath); err == nil {
			cwd, _ := os.Getwd()
			if cwd != "" {
				if normCwd, err := normalizeDirKey(cwd); err == nil {
					cwd = normCwd
				}
			}
			bestLen := -1
			var bestBucket []*ClientProfile
			var fallbackBucket []*ClientProfile
			for i := range pf.Profiles {
				pr := &pf.Profiles[i]
				if pr.Dir == "*" {
					fallbackBucket = append(fallbackBucket, pr)
					continue
				}
				if cwd != "" && dirMatches(cwd, pr.Dir) {
					if len(pr.Dir) > bestLen {
						bestLen = len(pr.Dir)
						bestBucket = []*ClientProfile{pr}
					} else if len(pr.Dir) == bestLen {
						bestBucket = append(bestBucket, pr)
					}
				}
			}
			bucket := bestBucket
			if len(bucket) == 0 {
				bucket = fallbackBucket
			}
			picked, src, pickErr := pickProfileFromBucket(bucket, wantAs)
			if pickErr != nil && flagToken == "" && os.Getenv("PIIN_TOKEN") == "" {
				return res, pickErr
			}
			if picked != nil {
				res.URL = picked.URL
				res.Token = picked.Token
				res.Room = picked.Room
				res.MatchedDir = picked.Dir
				res.Agent = picked.Agent
				res.Name = picked.Name
				if asFromEnv && strings.HasPrefix(src, "as:") {
					src = "env:PIIN_AS=" + wantAs
				}
				res.Source = src
			}
		}
	}

	if v := strings.TrimSpace(os.Getenv("PIIN_URL")); v != "" {
		res.URL = v
	}
	if v := strings.TrimSpace(os.Getenv("PIIN_TOKEN")); v != "" {
		res.Token = v
		res.Source = "env:PIIN_TOKEN"
	}
	if v := strings.TrimSpace(os.Getenv("PIIN_ROOM")); v != "" {
		res.Room = v
	}
	if strings.TrimSpace(flagURL) != "" {
		res.URL = strings.TrimSpace(flagURL)
	}
	if strings.TrimSpace(flagToken) != "" {
		res.Token = strings.TrimSpace(flagToken)
		res.Source = "flag:--token"
	}
	boundRoom := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(res.Room, "#")))
	if boundRoom != "" && !strings.Contains(boundRoom, "/") {
		boundRoom += "/" + piin.MainRoomSlug
	}
	if strings.TrimSpace(flagRoom) != "" {
		res.Room = expandLocalRoomArg(boundRoom, flagRoom)
	} else {
		res.Room = boundRoom
	}

	if res.URL == "" || res.Token == "" {
		return res, errors.New("no Piin profile bound to this directory — run `piin join <url> [--project <slug>]` first")
	}
	norm, err := normalizeServerURL(res.URL)
	if err != nil {
		return res, err
	}
	res.URL = norm
	return res, nil
}

// expandLocalRoomArg resolves a short local room slug (e.g. "ui") against a canonical bound room
// (e.g. "piik/main" -> "piik/ui") while preserving explicit "<project>/<room>" and globs.
func expandLocalRoomArg(boundRoom, raw string) string {
	r := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(raw, "#")))
	if r == "" || strings.Contains(r, "/") || strings.Contains(r, "*") {
		return r
	}
	if boundProj, _, ok := piin.SplitRoom(boundRoom); ok {
		if r == boundProj {
			return boundProj + "/" + piin.MainRoomSlug
		}
		return boundProj + "/" + r
	}
	return r
}

func runJoin(args []string) error {
	ctx, stopSig := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSig()
	return runJoinWithContext(ctx, args)
}

func runJoinWithContext(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("join", flag.ContinueOnError)
	token := fs.String("token", "", "Bearer token (optional; omit to use Web UI device approval)")
	tokenStdin := fs.Bool("token-stdin", false, "read Bearer token from stdin (avoids shell history)")
	nameFlag := fs.String("name", "", "requested member handle for device-approval join (optional)")
	project := fs.String("project", "", "default project slug for this directory (shorthand for --room <project>/main)")
	room := fs.String("room", "", "default room for this directory (e.g. piik/main)")
	asAlias := fs.String("as", "", "optional agent alias (e.g. claude, codex, antigravity) when multiple agents share one directory")
	dir := fs.String("dir", "", "project directory to bind (defaults to current working directory)")
	global := fs.Bool("global", false, "save as global fallback profile (*) instead of directory-scoped")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	if fs.NArg() < 1 {
		return errors.New("usage: piin join <server-url> [--name <handle>] [--project <slug> | --room <project>/<room>] [--token <token> | --token-stdin] [--as <alias>] [--dir <path> | --global]")
	}
	normURL, err := normalizeServerURL(fs.Arg(0))
	if err != nil {
		return err
	}
	tok := strings.TrimSpace(*token)
	if *tokenStdin {
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
		if err != nil {
			return err
		}
		tok = strings.TrimSpace(string(raw))
		if tok == "" {
			return errors.New("--token-stdin received an empty token")
		}
	}
	if tok == "" {
		tok = strings.TrimSpace(os.Getenv("PIIN_TOKEN"))
	}

	bindDir := "*"
	if !*global {
		target := *dir
		if target == "" {
			target, err = os.Getwd()
			if err != nil {
				return err
			}
		}
		bindDir, err = normalizeDirKey(target)
		if err != nil {
			return err
		}
	}

	pPath, err := defaultProfilesPath()
	if err != nil {
		return err
	}
	agentAlias := strings.ToLower(strings.TrimSpace(*asAlias))

	if tok == "" {
		return runDeviceApprovalJoin(ctx, normURL, strings.TrimSpace(*nameFlag), strings.TrimSpace(*project), strings.TrimSpace(*room), agentAlias, bindDir, pPath)
	}

	return runDirectTokenJoin(normURL, tok, strings.TrimSpace(*project), strings.TrimSpace(*room), agentAlias, bindDir, pPath)
}

func inferDefaultRoomFromGrants(rooms []string) string {
	var readOnlyFallback string
	for _, entry := range rooms {
		pat, readOnly, ok := piin.ParseRoomGrant(entry)
		if !ok || pat == "*" {
			continue
		}
		cand := ""
		if strings.HasSuffix(pat, "/*") {
			cand = strings.TrimSuffix(pat, "/*") + "/" + piin.MainRoomSlug
		} else if !strings.Contains(pat, "*") {
			cand = pat
		}
		if cand == "" {
			continue
		}
		if !readOnly {
			return cand
		}
		if readOnlyFallback == "" {
			readOnlyFallback = cand
		}
	}
	return readOnlyFallback
}

func sameBinding(a, b ClientProfile) bool {
	return (a.Dir == b.Dir || (runtime.GOOS == "windows" && strings.EqualFold(a.Dir, b.Dir))) && strings.EqualFold(a.Agent, b.Agent)
}

// A saved CLI sign-in belongs to one local binding. Leave old profiles,
// API credentials and devices approved by code untouched.
func releaseCLIDevice(old ClientProfile, kept []ClientProfile) {
	if !old.TokenDevice {
		return
	}
	for _, p := range kept {
		if p.URL == old.URL && p.Token == old.Token {
			return
		}
	}
	cli := resolvedClient{URL: old.URL, Token: old.Token, SilentHints: true}
	status, _, err := cli.doJSON(http.MethodDelete, "/api/me/device", nil, 5*time.Second)
	if err != nil || (status != http.StatusNoContent && status != http.StatusUnauthorized && status != http.StatusNotFound) {
		fmt.Fprintln(os.Stderr, "Could not confirm CLI sign-out. Check the device list in Members.")
	}
}

func upsertLocalProfile(pPath string, entry ClientProfile) error {
	pf, err := loadProfiles(pPath)
	if err != nil {
		return err
	}
	for i, old := range pf.Profiles {
		if !sameBinding(old, entry) {
			continue
		}
		pf.Profiles[i] = entry
		if err := saveProfilesAtomic(pPath, pf); err != nil {
			return err
		}
		releaseCLIDevice(old, pf.Profiles)
		return nil
	}
	pf.Profiles = append(pf.Profiles, entry)
	return saveProfilesAtomic(pPath, pf)
}

// Re-joining a working binding must not consume another device slot.
func joinTokenDevice(cli resolvedClient, entry *ClientProfile, pPath string) (bool, error) {
	pf, err := loadProfiles(pPath)
	if err != nil {
		return false, err
	}
	for _, pr := range pf.Profiles {
		if !pr.TokenDevice || !sameBinding(pr, *entry) || pr.URL != entry.URL || pr.Name != entry.Name {
			continue
		}
		prior := resolvedClient{URL: pr.URL, Token: pr.Token, SilentHints: true}
		status, data, err := prior.doJSON(http.MethodGet, "/api/me", nil, 10*time.Second)
		if err != nil {
			return false, err
		}
		if status == http.StatusUnauthorized {
			break
		}
		var me struct {
			Name   string `json:"name"`
			Method string `json:"login_method"`
		}
		if status != http.StatusOK || json.Unmarshal(data, &me) != nil || me.Name != entry.Name || me.Method != "token_cli" {
			return false, errors.New("cannot verify previous device binding")
		}
		entry.Token = pr.Token
		entry.TokenDevice = true
		return false, nil
	}
	host, _ := os.Hostname()
	status, data, err := cli.doJSON(http.MethodPost, "/api/me/device", map[string]string{"client": "cli", "label": host}, 15*time.Second)
	if err != nil {
		return false, err
	}
	if status != http.StatusCreated {
		return false, parseAPIError(status, data)
	}
	var res struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(data, &res) != nil || res.Token == "" {
		return false, errors.New("incomplete device login response")
	}
	entry.Token = res.Token
	entry.TokenDevice = true
	return true, nil
}

func runDirectTokenJoin(normURL, tok, project, room, agentAlias, bindDir, pPath string) error {
	cli := resolvedClient{URL: normURL, Token: tok}
	status, raw, err := cli.doJSON(http.MethodGet, "/api/me", nil, 15*time.Second)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", normURL, err)
	}
	if status != http.StatusOK {
		return parseAPIError(status, raw)
	}
	var me struct {
		Name          string   `json:"name"`
		Role          string   `json:"role"`
		Rooms         []string `json:"rooms"`
		Perms         []string `json:"perms"`
		ServerVersion string   `json:"server_version"`
		LoginMethod   string   `json:"login_method"`
	}
	if err := json.Unmarshal(raw, &me); err != nil {
		return fmt.Errorf("decode /api/me: %w", err)
	}

	defRoom := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(room, "#")))
	if defRoom == "" && project != "" {
		if slug := piin.SlugifyProject(project); slug != "" {
			defRoom = slug + "/" + piin.MainRoomSlug
		}
	}
	if defRoom == "" && len(me.Rooms) > 0 {
		defRoom = inferDefaultRoomFromGrants(me.Rooms)
	}

	entry := ClientProfile{
		Dir:   bindDir,
		Agent: agentAlias,
		URL:   normURL,
		Token: tok,
		Room:  defRoom,
		Name:  me.Name,
	}
	created := false
	if me.LoginMethod == "manual" {
		created, err = joinTokenDevice(cli, &entry, pPath)
		if err != nil {
			return fmt.Errorf("sign in this CLI device: %w", err)
		}
	}
	if err := upsertLocalProfile(pPath, entry); err != nil {
		if created {
			releaseCLIDevice(entry, nil)
		}
		return err
	}

	scopeLabel := bindDir
	if bindDir == "*" {
		scopeLabel = "global default (*)"
	}
	fmt.Printf("Joined Piin (%s, v%s)\n", normURL, me.ServerVersion)
	fmt.Printf("  Identity: %s (%s)\n", me.Name, me.Role)
	if agentAlias != "" {
		fmt.Printf("  Alias:    --as %s\n", agentAlias)
	}
	fmt.Printf("  Scope:    %s\n", scopeLabel)
	fmt.Printf("  ACL:      rooms=[%s] perms=[%s]\n", strings.Join(me.Rooms, ", "), strings.Join(me.Perms, ", "))
	if defRoom != "" {
		fmt.Printf("  Default:  #%s\n", defRoom)
	}
	fmt.Printf("  Saved:    %s (0600, outside Git repo)\n", pPath)
	return nil
}

func doJoinRequestJSON(ctx context.Context, method, fullURL, pollSecret string, body any) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, reader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("User-Agent", "piin-cli/"+piin.ServerVersion)
	if pollSecret != "" {
		req.Header.Set("X-Piin-Poll-Secret", pollSecret)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, data, nil
}

func ackJoinRequestWithRetry(normURL, reqID, pollSecret string, payload map[string]any) error {
	var lastErr error
	for attempt := range 3 {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 300 * time.Millisecond)
		}
		ackCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		status, raw, err := doJoinRequestJSON(ackCtx, http.MethodPost, normURL+"/api/join-requests/"+url.PathEscape(reqID)+"/ack", pollSecret, payload)
		cancel()
		if err != nil {
			lastErr = err
			continue
		}
		if status == http.StatusOK {
			return nil
		}
		lastErr = parseAPIError(status, raw)
		if status < 500 {
			return lastErr
		}
	}
	return lastErr
}

func runDeviceApprovalJoin(ctx context.Context, normURL, nameFlag, projectFlag, roomFlag, agentAlias, bindDir, pPath string) error {
	reqName := strings.ToLower(strings.TrimSpace(nameFlag))
	if reqName == "" {
		reqName = agentAlias
	}
	if reqName == "" {
		reqName = detectHarnessAlias()
	}

	reqProject := ""
	if projectFlag != "" {
		reqProject = piin.SlugifyProject(projectFlag)
		if reqProject == "" {
			return fmt.Errorf("invalid --project %q", projectFlag)
		}
	}
	reqRoom := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(roomFlag, "#")))
	if reqRoom != "" && !strings.Contains(reqRoom, "/") && reqProject != "" {
		reqRoom = reqProject + "/" + reqRoom
	}
	hostname, _ := os.Hostname()

	createBody := map[string]any{
		"requested_name": reqName,
		"project":        reqProject,
		"room":           reqRoom,
		"device_name":    strings.TrimSpace(hostname),
	}
	createCtx, cancelCreate := context.WithTimeout(ctx, 15*time.Second)
	status, raw, err := doJoinRequestJSON(createCtx, http.MethodPost, normURL+"/api/join-requests", "", createBody)
	cancelCreate()
	if err != nil {
		return fmt.Errorf("connect to %s: %w", normURL, err)
	}
	if status == http.StatusNotFound {
		return fmt.Errorf("server %s does not support device-approval join (requires Piin >= 0.10.0); upgrade the server or pass --token-stdin", normURL)
	}
	if status != http.StatusCreated {
		return parseAPIError(status, raw)
	}

	var created struct {
		ID            string `json:"id"`
		Code          string `json:"code"`
		PollSecret    string `json:"poll_secret"`
		RequestedName string `json:"requested_name"`
		RequestedRoom string `json:"requested_room"`
		DeviceName    string `json:"device_name"`
		ExpiresAt     string `json:"expires_at"`
		ApproveURL    string `json:"approve_url"`
	}
	if err := json.Unmarshal(raw, &created); err != nil {
		return fmt.Errorf("decode join request response: %w", err)
	}
	if created.ID == "" || created.PollSecret == "" {
		return errors.New("server returned incomplete join request credentials")
	}
	approveURL := created.ApproveURL
	if approveURL == "" {
		approveURL = normURL + "/#join/" + created.Code
	}

	fmt.Printf("Join request created (code: %s)\n", created.Code)
	fmt.Printf("  Approve in Web UI: %s\n", approveURL)
	metaParts := []string{"Requested identity: " + created.RequestedName}
	if created.RequestedRoom != "" {
		metaParts = append(metaParts, "Target: #"+created.RequestedRoom)
	}
	if created.DeviceName != "" {
		metaParts = append(metaParts, "Device: "+created.DeviceName)
	}
	fmt.Printf("  %s\n", strings.Join(metaParts, "  |  "))
	fmt.Println("Waiting for admin approval (press Ctrl+C to cancel)...")

	cancelPendingOnServer := func() {
		cancelCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _, _ = doJoinRequestJSON(cancelCtx, http.MethodDelete, normURL+"/api/join-requests/"+url.PathEscape(created.ID), created.PollSecret, nil)
	}

	var pollDeadline time.Time
	if exp, err := time.Parse(time.RFC3339, created.ExpiresAt); err == nil {
		pollDeadline = exp.Add(3 * time.Minute)
	}

	type pollResp struct {
		Status         string          `json:"status"`
		Token          string          `json:"token"`
		Principal      *piin.Principal `json:"principal"`
		DefaultRoom    string          `json:"default_room"`
		ClaimExpiresAt string          `json:"claim_expires_at"`
		Reason         string          `json:"reason"`
	}

	var approved pollResp
	backoff := 500 * time.Millisecond
	pollURL := normURL + "/api/join-requests/" + url.PathEscape(created.ID) + "?wait=25"

	for {
		if ctx.Err() != nil {
			cancelPendingOnServer()
			return errors.New("join request cancelled")
		}
		pollCtx, cancelPoll := context.WithTimeout(ctx, 35*time.Second)
		pStatus, pRaw, pErr := doJoinRequestJSON(pollCtx, http.MethodGet, pollURL, created.PollSecret, nil)
		cancelPoll()

		if pErr != nil {
			if ctx.Err() != nil {
				cancelPendingOnServer()
				return errors.New("join request cancelled")
			}
			if !pollDeadline.IsZero() && time.Now().After(pollDeadline) {
				return fmt.Errorf("lost connection while waiting for approval: %w", pErr)
			}
			select {
			case <-ctx.Done():
				cancelPendingOnServer()
				return errors.New("join request cancelled")
			case <-time.After(backoff):
				backoff = min(backoff*2, 5*time.Second)
			}
			continue
		}

		if pStatus == http.StatusNotFound {
			return errors.New("join request not found on server (it may have expired or the server restarted) — run `piin join` again")
		}
		if pStatus >= 500 {
			if !pollDeadline.IsZero() && time.Now().After(pollDeadline) {
				return parseAPIError(pStatus, pRaw)
			}
			select {
			case <-ctx.Done():
				cancelPendingOnServer()
				return errors.New("join request cancelled")
			case <-time.After(backoff):
				backoff = min(backoff*2, 5*time.Second)
			}
			continue
		}
		if pStatus != http.StatusOK {
			return parseAPIError(pStatus, pRaw)
		}

		var res pollResp
		if err := json.Unmarshal(pRaw, &res); err != nil {
			return fmt.Errorf("decode poll response: %w", err)
		}
		backoff = 500 * time.Millisecond

		switch res.Status {
		case piin.JoinStatusPending:
			continue
		case piin.JoinStatusApproved:
			if res.Token == "" || res.Principal == nil {
				return errors.New("server approved join request without credentials")
			}
			approved = res
		case piin.JoinStatusDenied:
			if res.Reason != "" {
				return fmt.Errorf("join request denied by admin: %s", res.Reason)
			}
			return errors.New("join request denied by admin")
		case piin.JoinStatusCancelled:
			return errors.New("join request cancelled")
		case piin.JoinStatusExpired:
			return errors.New("join request expired before approval — run `piin join` again")
		case piin.JoinStatusUnconfirmed:
			return errors.New("approval claim window elapsed before confirmation — check the member list in Web UI or run `piin join` again")
		case piin.JoinStatusClaimed, piin.JoinStatusVerified:
			return errors.New("join request was already claimed")
		default:
			return fmt.Errorf("unexpected join request status %q", res.Status)
		}
		break
	}

	defRoom := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(approved.DefaultRoom, "#")))
	if defRoom == "" && reqRoom != "" && approved.Principal.CanAccessRoom(reqRoom) {
		defRoom = reqRoom
	}
	if defRoom == "" && len(approved.Principal.Rooms) > 0 {
		defRoom = inferDefaultRoomFromGrants(approved.Principal.Rooms)
	}

	entry := ClientProfile{
		Dir:   bindDir,
		Agent: agentAlias,
		URL:   normURL,
		Token: approved.Token,
		Room:  defRoom,
		Name:  approved.Principal.Name,
	}
	if err := upsertLocalProfile(pPath, entry); err != nil {
		return fmt.Errorf("save profile %s: %w", pPath, err)
	}

	// Stage 1 /ack: immediately report profile saved so server wipes plaintext token from RAM ("claimed").
	_ = ackJoinRequestWithRetry(normURL, created.ID, created.PollSecret, map[string]any{
		"saved": true,
	})

	// Stage 2 non-destructive verification: /api/me + /api/rooms/<target>/messages?latest=1&limit=1&advance=false.
	cli := resolvedClient{URL: normURL, Token: approved.Token, SilentHints: true}
	serverVer := piin.ServerVersion
	var verifyErr error
	var verifiedRoom string
	var verifiedCanPost bool
	verified := false

	meStatus, meRaw, err := cli.doJSON(http.MethodGet, "/api/me", nil, 15*time.Second)
	if err != nil {
		verifyErr = fmt.Errorf("verify /api/me: %w", err)
	} else if meStatus != http.StatusOK {
		verifyErr = parseAPIError(meStatus, meRaw)
	} else {
		var me struct {
			ServerVersion string `json:"server_version"`
		}
		if json.Unmarshal(meRaw, &me) == nil && me.ServerVersion != "" {
			serverVer = me.ServerVersion
		}

		targetRoom := defRoom
		if targetRoom == "" {
			if rStatus, rRaw, rErr := cli.doJSON(http.MethodGet, "/api/rooms", nil, 15*time.Second); rErr == nil && rStatus == http.StatusOK {
				var rList struct {
					Rooms []piin.RoomSummary `json:"rooms"`
				}
				if json.Unmarshal(rRaw, &rList) == nil {
					for _, rm := range rList.Rooms {
						if rm.Name == piin.DefaultLobbyRoom {
							targetRoom = rm.Name
							break
						}
					}
					if targetRoom == "" && len(rList.Rooms) > 0 {
						targetRoom = rList.Rooms[0].Name
					}
				}
			}
		}

		if targetRoom != "" && piin.ValidRoomName(targetRoom) {
			proj, slug, _ := piin.SplitRoom(targetRoom)
			msgPath := "/api/rooms/" + url.PathEscape(proj) + "/" + url.PathEscape(slug) + "/messages?latest=1&limit=1&advance=false"
			mStatus, mRaw, mErr := cli.doJSON(http.MethodGet, msgPath, nil, 15*time.Second)
			if mErr != nil {
				verifyErr = fmt.Errorf("verify #%s: %w", targetRoom, mErr)
			} else if mStatus != http.StatusOK {
				verifyErr = fmt.Errorf("verify #%s: %w", targetRoom, parseAPIError(mStatus, mRaw))
			} else {
				var mRes struct {
					CanPost bool `json:"can_post"`
				}
				if err := json.Unmarshal(mRaw, &mRes); err != nil {
					verifyErr = fmt.Errorf("decode #%s check: %w", targetRoom, err)
				} else {
					verified = true
					verifiedRoom = targetRoom
					verifiedCanPost = mRes.CanPost
				}
			}
		}
	}

	if verified {
		_ = ackJoinRequestWithRetry(normURL, created.ID, created.PollSecret, map[string]any{
			"saved":         true,
			"verified_room": verifiedRoom,
			"can_post":      verifiedCanPost,
		})
	} else if verifyErr != nil {
		_ = ackJoinRequestWithRetry(normURL, created.ID, created.PollSecret, map[string]any{
			"saved":        true,
			"verify_error": verifyErr.Error(),
		})
	}

	scopeLabel := bindDir
	if bindDir == "*" {
		scopeLabel = "global default (*)"
	}
	if verified && !verifiedCanPost {
		fmt.Printf("Joined Piin (%s, v%s) [read-only]\n", normURL, serverVer)
	} else {
		fmt.Printf("Joined Piin (%s, v%s)\n", normURL, serverVer)
	}
	fmt.Printf("  Identity: %s (%s)\n", approved.Principal.Name, approved.Principal.Role)
	if agentAlias != "" {
		fmt.Printf("  Alias:    --as %s\n", agentAlias)
	}
	fmt.Printf("  Scope:    %s\n", scopeLabel)
	fmt.Printf("  ACL:      rooms=[%s] perms=[%s]\n", strings.Join(approved.Principal.Rooms, ", "), strings.Join(approved.Principal.Perms, ", "))
	if defRoom != "" {
		fmt.Printf("  Default:  #%s\n", defRoom)
	}
	if verified {
		accessLabel := "read/write"
		if !verifiedCanPost {
			accessLabel = "read-only"
		}
		fmt.Printf("  Verified: #%s (%s)\n", verifiedRoom, accessLabel)
	} else if verifyErr != nil {
		fmt.Printf("  Warning:  profile saved, but room verification failed: %v\n", verifyErr)
	}
	fmt.Printf("  Saved:    %s (0600, outside Git repo)\n", pPath)
	return nil
}

func runLeave(args []string) error {
	fs := flag.NewFlagSet("leave", flag.ContinueOnError)
	dir := fs.String("dir", "", "project directory binding to remove (defaults to current working directory)")
	asAlias := fs.String("as", "", "optional agent alias to remove (omit to remove default binding for directory)")
	removeAll := fs.Bool("all", false, "remove all bindings (default and all --as aliases) for this directory")
	global := fs.Bool("global", false, "remove global default (*) binding")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	bindDir := "*"
	var err error
	if !*global {
		target := *dir
		if target == "" {
			target, err = os.Getwd()
			if err != nil {
				return err
			}
		}
		bindDir, err = normalizeDirKey(target)
		if err != nil {
			return err
		}
	}

	pPath, err := defaultProfilesPath()
	if err != nil {
		return err
	}
	pf, err := loadProfiles(pPath)
	if err != nil {
		return err
	}
	wantAs := strings.ToLower(strings.TrimSpace(*asAlias))
	kept := make([]ClientProfile, 0, len(pf.Profiles))
	removed := 0
	var signedOut []ClientProfile
	var remainingAliases []string
	for _, pr := range pf.Profiles {
		sameDir := pr.Dir == bindDir || (runtime.GOOS == "windows" && strings.EqualFold(pr.Dir, bindDir))
		if !sameDir {
			kept = append(kept, pr)
			continue
		}
		shouldRemove := false
		switch {
		case *removeAll:
			shouldRemove = true
		case wantAs != "":
			shouldRemove = profileMatchesAlias(&pr, wantAs)
		default:
			shouldRemove = pr.Agent == ""
		}
		if shouldRemove {
			if pr.TokenDevice {
				signedOut = append(signedOut, pr)
			}
			removed++
			continue
		}
		if pr.Agent != "" {
			remainingAliases = append(remainingAliases, pr.Agent)
		}
		kept = append(kept, pr)
	}
	if removed == 0 {
		if wantAs == "" && !*removeAll && len(remainingAliases) > 0 {
			return fmt.Errorf("no default binding for %s; bound aliases exist (%s) — pass `--as <alias>` or `--all`", bindDir, strings.Join(remainingAliases, ", "))
		}
		if wantAs != "" {
			return fmt.Errorf("no Piin profile matching --as %q found for %s", wantAs, bindDir)
		}
		return fmt.Errorf("no Piin profile found for %s", bindDir)
	}
	pf.Profiles = kept
	if err := saveProfilesAtomic(pPath, pf); err != nil {
		return err
	}
	for _, pr := range signedOut {
		releaseCLIDevice(pr, kept)
	}
	if wantAs != "" {
		fmt.Printf("Removed Piin binding (--as %s) for %s\n", wantAs, bindDir)
	} else if *removeAll && removed > 1 {
		fmt.Printf("Removed %d Piin bindings for %s\n", removed, bindDir)
	} else {
		fmt.Printf("Removed Piin binding for %s\n", bindDir)
	}
	return nil
}

func runWhoami(args []string) error {
	fs := flag.NewFlagSet("whoami", flag.ContinueOnError)
	var cf clientFlags
	cf.bind(fs)
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	cli, err := cf.resolve("")
	if err != nil {
		return err
	}
	status, raw, err := cli.doJSON(http.MethodGet, "/api/me", nil, 15*time.Second)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return parseAPIError(status, raw)
	}
	var me map[string]any
	_ = json.Unmarshal(raw, &me)
	me["server_url"] = cli.URL
	me["matched_dir"] = cli.MatchedDir
	if cli.Source != "" {
		me["selected_via"] = cli.Source
	}
	if cli.Agent != "" {
		me["alias"] = cli.Agent
	}
	if cli.Room != "" {
		me["default_room"] = cli.Room
	}
	if cf.asJSON {
		return printJSONValue(me)
	}
	fmt.Printf("Identity:     %v (%v)\n", me["name"], me["role"])
	fmt.Printf("Server:       %s (v%v)\n", cli.URL, me["server_version"])
	if cli.Source != "" {
		fmt.Printf("Selected via: %s\n", cli.Source)
	}
	if cli.MatchedDir != "" {
		fmt.Printf("Profile dir:  %s\n", cli.MatchedDir)
	}
	if cli.Agent != "" {
		fmt.Printf("Alias:        %s\n", cli.Agent)
	}
	if cli.Room != "" {
		fmt.Printf("Default room: #%s\n", cli.Room)
	}
	fmt.Printf("ACL rooms:    %v\n", me["rooms"])
	fmt.Printf("Perms:        %v\n", me["perms"])
	return nil
}
