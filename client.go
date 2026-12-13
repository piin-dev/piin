package main

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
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

//go:embed skills/piin-collab/SKILL.md
var bundledSkillMD string

// ClientProfile binds a local project directory (or "*" for global fallback) and optional agent alias
// to a Piin server, project-scoped Bearer token, and optional default room.
// Stored outside Git repos in ~/.piin/profiles.json (mode 0600).
type ClientProfile struct {
	Dir   string   `json:"dir"`
	Agent string   `json:"agent,omitempty"` // optional local alias (e.g. claude, codex, antigravity) for multi-agent shared repos
	URL   string   `json:"url"`
	Token string   `json:"token"`
	Room  string   `json:"room,omitempty"`
	Name  string   `json:"name,omitempty"`
	Rooms []string `json:"rooms,omitempty"`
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
	Rooms       []string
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

func profileMatchesAlias(pr *ClientProfile, alias string) bool {
	if alias == "" {
		return false
	}
	a := strings.ToLower(strings.TrimSpace(alias))
	if strings.EqualFold(pr.Agent, a) || strings.EqualFold(pr.Name, a) {
		return true
	}
	return strings.HasSuffix(strings.ToLower(pr.Name), "-"+a)
}

func pickProfileFromBucket(bucket []*ClientProfile, explicitAs string) (*ClientProfile, error) {
	if len(bucket) == 0 {
		return nil, nil
	}
	if explicitAs != "" {
		for _, pr := range bucket {
			if profileMatchesAlias(pr, explicitAs) {
				return pr, nil
			}
		}
		return nil, fmt.Errorf("no Piin profile matching --as %q in %s (bind it with `piin join <url> --token <tok> --as %s`)", explicitAs, bucket[0].Dir, explicitAs)
	}
	if len(bucket) == 1 {
		return bucket[0], nil
	}
	if detected := detectHarnessAlias(); detected != "" {
		for _, pr := range bucket {
			if profileMatchesAlias(pr, detected) {
				return pr, nil
			}
		}
	}
	for _, pr := range bucket {
		if pr.Agent == "" {
			return pr, nil
		}
	}
	return bucket[0], nil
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
	if wantAs == "" {
		wantAs = strings.ToLower(strings.TrimSpace(os.Getenv("PIIN_AS")))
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
			picked, pickErr := pickProfileFromBucket(bucket, wantAs)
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
				res.Rooms = picked.Rooms
			}
		}
	}

	if v := strings.TrimSpace(os.Getenv("PIIN_URL")); v != "" {
		res.URL = v
	}
	if v := strings.TrimSpace(os.Getenv("PIIN_TOKEN")); v != "" {
		res.Token = v
	}
	if v := strings.TrimSpace(os.Getenv("PIIN_ROOM")); v != "" {
		res.Room = v
	}
	if strings.TrimSpace(flagURL) != "" {
		res.URL = strings.TrimSpace(flagURL)
	}
	if strings.TrimSpace(flagToken) != "" {
		res.Token = strings.TrimSpace(flagToken)
	}
	if strings.TrimSpace(flagRoom) != "" {
		res.Room = strings.TrimSpace(flagRoom)
	}

	if res.URL == "" || res.Token == "" {
		return res, errors.New("no Piin profile bound to this directory — run `piin join <url> --token <token> [--room <slug>]` first")
	}
	norm, err := normalizeServerURL(res.URL)
	if err != nil {
		return res, err
	}
	res.URL = norm
	res.Room = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(res.Room, "#")))
	return res, nil
}

func (c resolvedClient) doJSON(method, apiPath string, body any, timeout time.Duration) (int, []byte, error) {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.URL+apiPath, reader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("User-Agent", "piin-cli/"+piin.ServerVersion)
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	cli := &http.Client{Timeout: timeout}
	resp, err := cli.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	if !c.SilentHints {
		if srvVer := strings.TrimSpace(resp.Header.Get("X-Piin-Version")); srvVer != "" && piin.IsNewerVersion(srvVer, piin.ServerVersion) {
			maybeHintServerVersion(c.URL, srvVer)
		}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, data, nil
}

// maybeHintServerVersion notifies the user/agent ONCE per (serverURL, serverVersion) on stderr
// when the server is running a newer Piin release than the local CLI binary.
func maybeHintServerVersion(serverURL, serverVer string) {
	pPath, err := defaultProfilesPath()
	if err != nil {
		return
	}
	seenPath := filepath.Join(filepath.Dir(pPath), "seen_versions.json")
	seen := make(map[string]string)
	if raw, err := os.ReadFile(seenPath); err == nil {
		_ = json.Unmarshal(raw, &seen)
	}
	if seen[serverURL] == serverVer {
		return
	}
	seen[serverURL] = serverVer
	if raw, err := json.MarshalIndent(seen, "", "  "); err == nil {
		_ = os.MkdirAll(filepath.Dir(seenPath), 0o700)
		_ = os.WriteFile(seenPath, append(raw, '\n'), 0o600)
	}
	fmt.Fprintf(os.Stderr, "[Piin] Server %s is running v%s (your CLI is v%s).\n       Upgrade CLI:   piin update\n       Refresh skill: piin skill (or https://piin.dev/llms.txt)\n", serverURL, serverVer, piin.ServerVersion)
}

func parseAPIError(status int, data []byte) error {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(data, &e) == nil && e.Error != "" {
		return fmt.Errorf("HTTP %d: %s", status, e.Error)
	}
	return fmt.Errorf("HTTP %d: %s", status, strings.TrimSpace(string(data)))
}

func (c resolvedClient) uploadFile(room, localPath string) (piin.AttachmentMeta, error) {
	f, err := os.Open(localPath)
	if err != nil {
		return piin.AttachmentMeta{}, err
	}
	defer f.Close()

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("file", filepath.Base(localPath))
	if err != nil {
		return piin.AttachmentMeta{}, err
	}
	if _, err := io.Copy(part, f); err != nil {
		return piin.AttachmentMeta{}, err
	}
	if err := mw.Close(); err != nil {
		return piin.AttachmentMeta{}, err
	}

	req, err := http.NewRequest(http.MethodPost, c.URL+"/api/rooms/"+url.PathEscape(room)+"/files", &buf)
	if err != nil {
		return piin.AttachmentMeta{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("User-Agent", "piin-cli/"+piin.ServerVersion)

	cli := &http.Client{Timeout: 60 * time.Second}
	resp, err := cli.Do(req)
	if err != nil {
		return piin.AttachmentMeta{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return piin.AttachmentMeta{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return piin.AttachmentMeta{}, parseAPIError(resp.StatusCode, raw)
	}
	var meta piin.AttachmentMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return piin.AttachmentMeta{}, err
	}
	return meta, nil
}

type multiStringFlag []string

func (m *multiStringFlag) String() string { return strings.Join(*m, ",") }
func (m *multiStringFlag) Set(v string) error {
	if s := strings.TrimSpace(v); s != "" {
		*m = append(*m, s)
	}
	return nil
}

// parseFlagsFlexible lets users and agents put positional arguments before OR after flags
// (e.g. `piin join https://... --token ...` or `piin post "- item 1" --room piik`),
// while rejecting typo'd unknown `--long` flags loudly (use `--` before literal `--text`).
func parseFlagsFlexible(fs *flag.FlagSet, args []string) error {
	knownFlags := make(map[string]bool)
	boolFlags := make(map[string]bool)
	fs.VisitAll(func(f *flag.Flag) {
		knownFlags[f.Name] = true
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
			boolFlags[f.Name] = true
		}
	})
	var flagArgs, posArgs []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			posArgs = append(posArgs, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			trimmed := strings.TrimLeft(a, "-")
			name := trimmed
			hasEq := false
			if eq := strings.IndexByte(trimmed, '='); eq >= 0 {
				name = trimmed[:eq]
				hasEq = true
			}
			if knownFlags[name] || name == "h" || name == "help" {
				flagArgs = append(flagArgs, a)
				if !hasEq && !boolFlags[name] && name != "h" && name != "help" && i+1 < len(args) {
					i++
					flagArgs = append(flagArgs, args[i])
				}
				continue
			}
			// Reject typo'd long flags like `--rooom` instead of silently turning them into message text.
			if strings.HasPrefix(a, "--") && len(a) > 2 {
				flagArgs = append(flagArgs, a)
				continue
			}
		}
		posArgs = append(posArgs, a)
	}
	combined := append(flagArgs, "--")
	combined = append(combined, posArgs...)
	return fs.Parse(combined)
}

// --- Client Subcommands ---

func runJoin(args []string) error {
	fs := flag.NewFlagSet("join", flag.ContinueOnError)
	token := fs.String("token", "", "Bearer token (never saved in Git repos; stored 0600 in ~/.piin/profiles.json)")
	tokenStdin := fs.Bool("token-stdin", false, "read Bearer token from stdin (avoids shell history)")
	room := fs.String("room", "", "default room slug for this directory (e.g. piik)")
	asAlias := fs.String("as", "", "optional agent alias (e.g. claude, codex, antigravity) when multiple agents share one directory")
	dir := fs.String("dir", "", "project directory to bind (defaults to current working directory)")
	global := fs.Bool("global", false, "save as global fallback profile (*) instead of directory-scoped")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	if fs.NArg() < 1 {
		return errors.New("usage: piin join <server-url> --token <token> [--room <slug>] [--dir <path> | --global]")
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
	}
	if tok == "" {
		tok = strings.TrimSpace(os.Getenv("PIIN_TOKEN"))
	}
	if tok == "" {
		return errors.New("--token (or --token-stdin / PIIN_TOKEN) is required")
	}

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
	}
	if err := json.Unmarshal(raw, &me); err != nil {
		return fmt.Errorf("decode /api/me: %w", err)
	}

	defRoom := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(*room, "#")))
	if defRoom == "" && len(me.Rooms) > 0 && me.Rooms[0] != "*" && !strings.Contains(me.Rooms[0], "*") {
		defRoom = me.Rooms[0]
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
	pf, err := loadProfiles(pPath)
	if err != nil {
		return err
	}

	agentAlias := strings.ToLower(strings.TrimSpace(*asAlias))
	entry := ClientProfile{
		Dir:   bindDir,
		Agent: agentAlias,
		URL:   normURL,
		Token: tok,
		Room:  defRoom,
		Name:  me.Name,
		Rooms: me.Rooms,
	}
	replaced := false
	for i := range pf.Profiles {
		sameDir := pf.Profiles[i].Dir == bindDir || (runtime.GOOS == "windows" && strings.EqualFold(pf.Profiles[i].Dir, bindDir))
		sameAgent := strings.EqualFold(pf.Profiles[i].Agent, agentAlias)
		if sameDir && sameAgent {
			pf.Profiles[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		pf.Profiles = append(pf.Profiles, entry)
	}
	if err := saveProfilesAtomic(pPath, pf); err != nil {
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
			// Without --as or --all, remove ONLY the unnamed default profile (never wipe sibling --as aliases).
			shouldRemove = pr.Agent == ""
		}
		if shouldRemove {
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
	serverURL := fs.String("url", "", "override Piin server URL")
	token := fs.String("token", "", "override Bearer token")
	asAlias := fs.String("as", "", "select bound agent alias for shared project directories")
	asJSON := fs.Bool("json", false, "output raw JSON")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	cli, err := resolveClient(*serverURL, *token, "", *asAlias)
	if err != nil {
		return err
	}
	cli.SilentHints = *asJSON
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
	if cli.Agent != "" {
		me["alias"] = cli.Agent
	}
	if cli.Room != "" {
		me["default_room"] = cli.Room
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(me)
	}
	fmt.Printf("Identity:     %v (%v)\n", me["name"], me["role"])
	fmt.Printf("Server:       %s (v%v)\n", cli.URL, me["server_version"])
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

func runRoomsCmd(args []string) error {
	fs := flag.NewFlagSet("rooms", flag.ContinueOnError)
	serverURL := fs.String("url", "", "override Piin server URL")
	token := fs.String("token", "", "override Bearer token")
	asAlias := fs.String("as", "", "select bound agent alias for shared project directories")
	asJSON := fs.Bool("json", false, "output raw JSON")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	cli, err := resolveClient(*serverURL, *token, "", *asAlias)
	if err != nil {
		return err
	}
	cli.SilentHints = *asJSON
	status, raw, err := cli.doJSON(http.MethodGet, "/api/rooms", nil, 15*time.Second)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return parseAPIError(status, raw)
	}
	if *asJSON {
		os.Stdout.Write(raw)
		if len(raw) == 0 || raw[len(raw)-1] != '\n' {
			fmt.Println()
		}
		return nil
	}
	var resp struct {
		Rooms    []piin.RoomSummary   `json:"rooms"`
		Presence []piin.PresenceEntry `json:"presence"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return err
	}
	fmt.Printf("Rooms (%d) on %s:\n", len(resp.Rooms), cli.URL)
	for _, r := range resp.Rooms {
		proj := ""
		if r.Project != "" {
			proj = "[" + r.Project + "] "
		}
		mode := r.Autonomy
		if r.Autonomy == piin.AutonomyViaLead && r.LeadAgent != "" {
			mode = "via-lead:@" + r.LeadAgent
		}
		ro := ""
		if r.ReadOnly {
			ro = ", read-only"
		}
		fmt.Printf("  %-20s %s(%s%s, unread=%d, asks=%d, rev=%d)", "#"+r.Name, proj, mode, ro, r.UnreadCount, r.OpenQuestions, r.BoardRev)
		if r.Topic != "" {
			fmt.Printf(" — %s", r.Topic)
		}
		fmt.Println()
	}
	if len(resp.Presence) > 0 {
		names := make([]string, 0, len(resp.Presence))
		for _, p := range resp.Presence {
			if p.Status == "listening" {
				names = append(names, p.Name+"(listening)")
			} else {
				names = append(names, p.Name)
			}
		}
		fmt.Printf("Online: %s\n", strings.Join(names, ", "))
	}
	return nil
}

func runReadCmd(args []string) error {
	fs := flag.NewFlagSet("read", flag.ContinueOnError)
	serverURL := fs.String("url", "", "override Piin server URL")
	token := fs.String("token", "", "override Bearer token")
	asAlias := fs.String("as", "", "select bound agent alias for shared project directories")
	roomFlag := fs.String("room", "", "room slug (defaults to bound project room)")
	sinceID := fs.Int64("since", -1, "read messages strictly after ID (0 = from beginning)")
	latest := fs.Bool("latest", false, "read latest N messages instead of unread cursor")
	limit := fs.Int("limit", 50, "max messages (1-200)")
	noBoard := fs.Bool("no-board", false, "omit pinned whiteboard from text output")
	noAdvance := fs.Bool("no-advance", false, "do not advance unread cursor")
	asJSON := fs.Bool("json", false, "output raw JSON")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	targetRoom := *roomFlag
	if targetRoom == "" && fs.NArg() > 0 {
		targetRoom = fs.Arg(0)
	}
	cli, err := resolveClient(*serverURL, *token, targetRoom, *asAlias)
	if err != nil {
		return err
	}
	cli.SilentHints = *asJSON
	if cli.Room == "" {
		return errors.New("room required: pass `piin read <room>` or set default room with `piin join ... --room <slug>`")
	}

	q := url.Values{}
	q.Set("limit", strconv.Itoa(*limit))
	if *noAdvance {
		q.Set("advance", "false")
	} else {
		q.Set("advance", "true")
	}
	if *latest {
		q.Set("latest", "1")
	} else if *sinceID >= 0 {
		q.Set("since_id", strconv.FormatInt(*sinceID, 10))
	}

	status, raw, err := cli.doJSON(http.MethodGet, "/api/rooms/"+url.PathEscape(cli.Room)+"/messages?"+q.Encode(), nil, 20*time.Second)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return parseAPIError(status, raw)
	}
	if *asJSON {
		os.Stdout.Write(raw)
		if len(raw) == 0 || raw[len(raw)-1] != '\n' {
			fmt.Println()
		}
		return nil
	}
	var res piin.ReadResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return err
	}
	printReadResult(res, !*noBoard)
	return nil
}

func printReadResult(res piin.ReadResult, showBoard bool) {
	mode := res.Room.Autonomy
	if res.Room.Autonomy == piin.AutonomyViaLead && res.Room.LeadAgent != "" {
		mode = "via-lead (@" + res.Room.LeadAgent + ")"
	}
	proj := ""
	if res.Room.Project != "" {
		proj = " [" + res.Room.Project + "]"
	}
	fmt.Printf("=== #%s%s | %s | board rev %d ===\n", res.Room.Name, proj, mode, res.Room.BoardRev)
	if res.Room.Topic != "" {
		fmt.Printf("Topic: %s\n", res.Room.Topic)
	}
	if showBoard && strings.TrimSpace(res.Room.Board) != "" {
		fmt.Println("\n--- Board ---")
		fmt.Println(res.Room.Board)
	}
	fmt.Printf("\n--- Messages (%d, cursor=%d) ---\n", len(res.Messages), res.Cursor)
	for _, m := range res.Messages {
		printMessageLine(m)
	}
}

func printMessageLine(m piin.Message) {
	tag := ""
	if m.Kind != piin.KindChat {
		tag = " [" + m.Kind + "]"
	}
	if m.ResolvedAt != "" {
		tag += " [resolved by " + m.ResolvedBy + "]"
	}
	if m.EditedAt != "" {
		tag += " (edited)"
	}
	fmt.Printf("#%d %s%s (%s):\n%s\n", m.ID, m.Author, tag, m.CreatedAt, m.Body)
	for _, a := range m.Attachments {
		fmt.Printf("  [file %s: %s (%d B, %s)]\n", a.ID, a.Filename, a.SizeBytes, a.MIMEType)
	}
	fmt.Println()
}

func runPostCmd(args []string) error {
	fs := flag.NewFlagSet("post", flag.ContinueOnError)
	serverURL := fs.String("url", "", "override Piin server URL")
	token := fs.String("token", "", "override Bearer token")
	asAlias := fs.String("as", "", "select bound agent alias for shared project directories")
	roomFlag := fs.String("room", "", "target room slug (defaults to bound project room)")
	kind := fs.String("kind", piin.KindChat, "message kind: chat | decision | ask_human")
	resolvesID := fs.Int64("resolves", 0, "optional ask_human message ID resolved by this message")
	useStdin := fs.Bool("stdin", false, "read message body from stdin")
	asJSON := fs.Bool("json", false, "output raw JSON")
	var files multiStringFlag
	fs.Var(&files, "file", "local file path to upload and attach (repeatable)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	cli, err := resolveClient(*serverURL, *token, *roomFlag, *asAlias)
	if err != nil {
		return err
	}
	cli.SilentHints = *asJSON
	if cli.Room == "" {
		return errors.New("room required: pass `--room <slug>` or set default room with `piin join ... --room <slug>`")
	}

	body := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if *useStdin || (body == "" && !isTerminal(os.Stdin)) {
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, piin.MaxMessageBytes+1))
		if err != nil {
			return err
		}
		body = strings.TrimSpace(string(raw))
	}
	if body == "" && len(files) == 0 {
		return errors.New("message body (argument or stdin) or --file is required")
	}

	fileIDs := make([]string, 0, len(files))
	for _, fpath := range files {
		meta, err := cli.uploadFile(cli.Room, fpath)
		if err != nil {
			return fmt.Errorf("upload %s: %w", fpath, err)
		}
		fileIDs = append(fileIDs, meta.ID)
	}

	payload := map[string]any{
		"body": body,
		"kind": strings.TrimSpace(*kind),
	}
	if len(fileIDs) > 0 {
		payload["file_ids"] = fileIDs
	}
	if *resolvesID > 0 {
		payload["resolves_id"] = *resolvesID
	}
	status, raw, err := cli.doJSON(http.MethodPost, "/api/rooms/"+url.PathEscape(cli.Room)+"/messages", payload, 20*time.Second)
	if err != nil {
		return err
	}
	if status != http.StatusCreated && status != http.StatusOK {
		return parseAPIError(status, raw)
	}
	if *asJSON {
		os.Stdout.Write(raw)
		if len(raw) == 0 || raw[len(raw)-1] != '\n' {
			fmt.Println()
		}
		return nil
	}
	var msg piin.Message
	_ = json.Unmarshal(raw, &msg)
	fmt.Printf("Posted #%d to #%s (%s)\n", msg.ID, msg.Room, msg.Kind)
	return nil
}

func runBoardCmd(args []string) error {
	fs := flag.NewFlagSet("board", flag.ContinueOnError)
	serverURL := fs.String("url", "", "override Piin server URL")
	token := fs.String("token", "", "override Bearer token")
	asAlias := fs.String("as", "", "select bound agent alias for shared project directories")
	roomFlag := fs.String("room", "", "target room slug (defaults to bound project room)")
	setFile := fs.String("set-file", "", "Markdown file to write to the room whiteboard")
	useStdin := fs.Bool("stdin", false, "read new whiteboard Markdown from stdin")
	expectedRev := fs.Int64("rev", -1, "expected board_rev for optimistic concurrency (required when updating)")
	topic := fs.String("topic", "", "optional 1-line room topic update")
	project := fs.String("project", "", "optional project tag update")
	asJSON := fs.Bool("json", false, "output raw JSON")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	targetRoom := *roomFlag
	if targetRoom == "" && fs.NArg() > 0 {
		targetRoom = fs.Arg(0)
	}
	cli, err := resolveClient(*serverURL, *token, targetRoom, *asAlias)
	if err != nil {
		return err
	}
	cli.SilentHints = *asJSON
	if cli.Room == "" {
		return errors.New("room required: pass `piin board <room>` or set default room")
	}

	if *setFile == "" && !*useStdin {
		status, raw, err := cli.doJSON(http.MethodGet, "/api/rooms/"+url.PathEscape(cli.Room)+"/messages?latest=1&limit=1&advance=false", nil, 15*time.Second)
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return parseAPIError(status, raw)
		}
		var res piin.ReadResult
		if err := json.Unmarshal(raw, &res); err != nil {
			return err
		}
		if *asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(res.Room)
		}
		fmt.Printf("#%s board (rev %d, updated by %s)\n", res.Room.Name, res.Room.BoardRev, res.Room.BoardUpdatedBy)
		if res.Room.Project != "" {
			fmt.Printf("Project: %s\n", res.Room.Project)
		}
		if res.Room.Topic != "" {
			fmt.Printf("Topic:   %s\n", res.Room.Topic)
		}
		fmt.Println("---")
		fmt.Println(res.Room.Board)
		return nil
	}

	if *expectedRev < 0 {
		return errors.New("--rev <expected_rev> is required when updating the board (pass --rev 0 for a brand-new board)")
	}
	var contentBytes []byte
	if *setFile != "" {
		contentBytes, err = os.ReadFile(*setFile)
	} else {
		contentBytes, err = io.ReadAll(io.LimitReader(os.Stdin, piin.MaxBoardBytes+1))
	}
	if err != nil {
		return err
	}
	payload := map[string]any{
		"content":      string(contentBytes),
		"expected_rev": *expectedRev,
	}
	if *topic != "" {
		payload["topic"] = *topic
	}
	if *project != "" {
		payload["project"] = *project
	}
	status, raw, err := cli.doJSON(http.MethodPut, "/api/rooms/"+url.PathEscape(cli.Room)+"/board", payload, 20*time.Second)
	if err != nil {
		return err
	}
	if *asJSON {
		os.Stdout.Write(raw)
		if len(raw) == 0 || raw[len(raw)-1] != '\n' {
			fmt.Println()
		}
		if status == http.StatusConflict {
			return errors.New("board revision conflict")
		}
		if status < 200 || status >= 300 {
			return parseAPIError(status, raw)
		}
		return nil
	}
	if status == http.StatusConflict {
		var res piin.BoardUpdateResult
		_ = json.Unmarshal(raw, &res)
		return fmt.Errorf("board conflict: latest rev is %d (updated by %s) — run `piin board %s` and merge before retrying", res.Room.BoardRev, res.Room.BoardUpdatedBy, cli.Room)
	}
	if status < 200 || status >= 300 {
		return parseAPIError(status, raw)
	}
	var res piin.BoardUpdateResult
	_ = json.Unmarshal(raw, &res)
	fmt.Printf("Updated #%s board -> rev %d\n", res.Room.Name, res.Room.BoardRev)
	return nil
}

func cliRoomMatchesPatterns(patterns []string, room string) bool {
	for _, entry := range patterns {
		pat, _, ok := piin.ParseRoomGrant(entry)
		if !ok {
			pat = entry
		}
		if pat == "*" || pat == room {
			return true
		}
		if strings.HasSuffix(pat, "*") {
			if strings.HasPrefix(room, strings.TrimSuffix(pat, "*")) {
				return true
			}
		}
	}
	return false
}

func cliTokenPermitsSubroomPattern(acl []string, pat string) bool {
	if !strings.HasSuffix(pat, "-*") {
		return false
	}
	sample := strings.TrimSuffix(pat, "*") + "x"
	return cliRoomMatchesPatterns(acl, sample)
}

// resolveScopeRooms expands a profile's default room (e.g. "piin-bod" or "demo") to include
// all sibling sub-rooms sharing the same project or prefix, dynamic "<root>-*" prefix patterns
// when permitted by the caller's ACL, AND any concrete read-only rooms (e.g. "notices:read")
// granted on the token so owner @all broadcasts wake watching project agents automatically.
func resolveScopeRooms(cli resolvedClient, explicit []string, watchAll bool, aclRooms []string) ([]string, []piin.RoomSummary, error) {
	status, raw, err := cli.doJSON(http.MethodGet, "/api/rooms", nil, 8*time.Second)
	if err != nil {
		return explicit, nil, err
	}
	if status != http.StatusOK {
		return explicit, nil, parseAPIError(status, raw)
	}
	var resp struct {
		MyRooms []string           `json:"my_rooms"`
		Rooms   []piin.RoomSummary `json:"rooms"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return explicit, nil, err
	}
	if watchAll {
		return nil, resp.Rooms, nil
	}
	if len(explicit) > 0 {
		return explicit, resp.Rooms, nil
	}
	if cli.Room == "" {
		return nil, resp.Rooms, nil
	}

	var defaultProj string
	for _, r := range resp.Rooms {
		if r.Name == cli.Room {
			defaultProj = strings.TrimSpace(r.Project)
			break
		}
	}
	prefix := cli.Room + "-"
	matched := make([]string, 0, 4)
	for _, r := range resp.Rooms {
		if r.Name == cli.Room || strings.HasPrefix(r.Name, prefix) || (defaultProj != "" && strings.EqualFold(strings.TrimSpace(r.Project), defaultProj)) {
			matched = append(matched, r.Name)
		}
	}
	if len(matched) == 0 {
		matched = []string{cli.Room}
	}

	// Add dynamic "<root>-*" prefix pattern(s) so sub-rooms created while watching (e.g. demo-bod)
	// wake immediately without falsely matching unrelated projects.
	// Prefer live server-reported ACL rooms so hot-reloaded grants (e.g. notices:read) take effect without re-joining.
	if len(resp.MyRooms) > 0 {
		aclRooms = resp.MyRooms
	} else if len(aclRooms) == 0 {
		aclRooms = cli.Rooms
	}
	rootSlug := cli.Room
	for _, r := range matched {
		if len(r) < len(rootSlug) && strings.HasPrefix(cli.Room, r+"-") {
			rootSlug = r
		}
	}
	for _, candidate := range []string{rootSlug + "-*", cli.Room + "-*"} {
		if !slices.Contains(matched, candidate) && cliTokenPermitsSubroomPattern(aclRooms, candidate) {
			matched = append(matched, candidate)
		}
	}
	// Automatically include explicitly granted read-only broadcast rooms (e.g. "notices:read")
	// so @all broadcasts from the owner wake project-scoped agents without widening write access.
	for _, entry := range aclRooms {
		pat, readOnly, ok := piin.ParseRoomGrant(entry)
		if !ok || !readOnly || pat == "*" || strings.Contains(pat, "*") {
			continue
		}
		if !slices.Contains(matched, pat) {
			matched = append(matched, pat)
		}
	}
	return matched, resp.Rooms, nil
}

func messageMatchesWatch(m piin.Message, meName, meRole string, mentionOnly bool) bool {
	if m.Author == meName {
		return false
	}
	if !mentionOnly {
		return true
	}
	if meRole == piin.RoleHuman && m.Kind == piin.KindAskHuman {
		return true
	}
	for _, h := range m.Mentions {
		if strings.EqualFold(h, meName) || strings.EqualFold(h, "all") {
			return true
		}
	}
	return false
}

// runWatchCmd connects via persistent SSE (/api/events?listen=1) with zero 55s timeout loops
// and exits 0 as soon as a matching new message arrives — ideal for background shell wake-ups.
func runWatchCmd(args []string) error {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	serverURL := fs.String("url", "", "override Piin server URL")
	token := fs.String("token", "", "override Bearer token")
	asAlias := fs.String("as", "", "select bound agent alias for shared project directories")
	roomsCSV := fs.String("rooms", "", "comma-separated rooms to watch (defaults to bound project's rooms)")
	watchAll := fs.Bool("all", false, "watch all accessible rooms")
	mentionOnly := fs.Bool("mention-only", false, "wake only when @mentioned or @all")
	timeoutSec := fs.Int("timeout", 0, "optional max seconds to watch (0 = wait indefinitely until a message arrives)")
	asJSON := fs.Bool("json", false, "output raw JSON")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	cli, err := resolveClient(*serverURL, *token, "", *asAlias)
	if err != nil {
		return err
	}
	cli.SilentHints = *asJSON

	// Identify caller so we never self-wake and can match @mentions.
	stMe, rawMe, err := cli.doJSON(http.MethodGet, "/api/me", nil, 10*time.Second)
	if err != nil {
		return err
	}
	if stMe != http.StatusOK {
		return parseAPIError(stMe, rawMe)
	}
	var me struct {
		Name  string   `json:"name"`
		Role  string   `json:"role"`
		Rooms []string `json:"rooms"`
	}
	_ = json.Unmarshal(rawMe, &me)

	explicit := splitCSV(*roomsCSV)
	for _, a := range fs.Args() {
		if a = strings.TrimSpace(strings.TrimPrefix(a, "#")); a != "" {
			explicit = append(explicit, a)
		}
	}
	watchRooms, _, err := resolveScopeRooms(cli, explicit, *watchAll, me.Rooms)
	if err != nil {
		return err
	}

	ctx, stopSig := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSig()
	if *timeoutSec > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(*timeoutSec)*time.Second)
		defer cancel()
	}

	emitMessages := func(msgs []piin.Message) error {
		if *asJSON {
			enc := json.NewEncoder(os.Stdout)
			return enc.Encode(map[string]any{"timed_out": false, "messages": msgs})
		}
		for _, m := range msgs {
			fmt.Printf("[#%s] ", m.Room)
			printMessageLine(m)
		}
		return nil
	}

	checkAlreadyUnread := func() ([]piin.Message, error) {
		_, allRooms, err := resolveScopeRooms(cli, watchRooms, *watchAll, me.Rooms)
		if err != nil {
			return nil, err
		}
		var out []piin.Message
		for _, r := range allRooms {
			if r.UnreadCount <= 0 {
				continue
			}
			if len(watchRooms) > 0 && !cliRoomMatchesPatterns(watchRooms, r.Name) {
				continue
			}
			adv := "true"
			if *mentionOnly {
				adv = "false"
			}
			// Page through all unread messages via HasMore + since_id so --mention-only never
			// misses a mention beyond the first 50 unread messages.
			var pageSince int64 = -1
			for page := 0; page < 40; page++ {
				apiPath := "/api/rooms/" + url.PathEscape(r.Name) + "/messages?limit=50&advance=" + adv
				if pageSince >= 0 {
					apiPath += "&since_id=" + strconv.FormatInt(pageSince, 10)
				}
				st, raw, rErr := cli.doJSON(http.MethodGet, apiPath, nil, 15*time.Second)
				if rErr != nil {
					return nil, rErr
				}
				if st == http.StatusNotFound {
					break
				}
				if st != http.StatusOK {
					return nil, parseAPIError(st, raw)
				}
				var rr piin.ReadResult
				if err := json.Unmarshal(raw, &rr); err != nil {
					return nil, err
				}
				var maxMatched int64
				var roomMatches []piin.Message
				for _, m := range rr.Messages {
					if messageMatchesWatch(m, me.Name, me.Role, *mentionOnly) {
						roomMatches = append(roomMatches, m)
						if m.ID > maxMatched {
							maxMatched = m.ID
						}
					}
				}
				if len(roomMatches) > 0 {
					if *mentionOnly && maxMatched > 0 {
						since := maxMatched - 1
						if since < 0 {
							since = 0
						}
						_, _, _ = cli.doJSON(http.MethodGet, fmt.Sprintf("/api/rooms/%s/messages?since_id=%d&limit=1&advance=true", url.PathEscape(r.Name), since), nil, 8*time.Second)
					}
					out = append(out, roomMatches...)
					break
				}
				if !rr.HasMore || len(rr.Messages) == 0 {
					break
				}
				nextSince := rr.Messages[len(rr.Messages)-1].ID
				if nextSince <= pageSince {
					break
				}
				pageSince = nextSince
			}
		}
		return out, nil
	}

	backoff := time.Second
	for {
		if ctx.Err() != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				if *asJSON {
					fmt.Println(`{"timed_out":true,"messages":[]}`)
				} else {
					fmt.Println("No new messages (timed out).")
				}
				return nil
			}
			return nil
		}

		q := url.Values{}
		q.Set("listen", "1")
		if len(watchRooms) > 0 {
			q.Set("rooms", strings.Join(watchRooms, ","))
		}
		attemptCtx, cancelAttempt := context.WithCancel(ctx)
		req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, cli.URL+"/api/events?"+q.Encode(), nil)
		if err != nil {
			cancelAttempt()
			return err
		}
		req.Header.Set("Authorization", "Bearer "+cli.Token)
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("User-Agent", "piin-cli/"+piin.ServerVersion)

		sseCli := &http.Client{}
		resp, err := sseCli.Do(req)
		if err != nil {
			cancelAttempt()
			if ctx.Err() != nil {
				continue
			}
			select {
			case <-ctx.Done():
				continue
			case <-time.After(backoff):
				backoff = min(backoff*2, 10*time.Second)
				continue
			}
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			cancelAttempt()
			return parseAPIError(resp.StatusCode, raw)
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			cancelAttempt()
			select {
			case <-ctx.Done():
				continue
			case <-time.After(backoff):
				backoff = min(backoff*2, 10*time.Second)
				continue
			}
		}

		backoff = time.Second
		// Check unread AFTER SSE is connected so no concurrent message slips through the gap.
		unread, uErr := checkAlreadyUnread()
		if uErr != nil {
			_ = resp.Body.Close()
			cancelAttempt()
			if strings.Contains(uErr.Error(), "HTTP 401:") || strings.Contains(uErr.Error(), "HTTP 403:") {
				return uErr
			}
			if ctx.Err() == nil {
				select {
				case <-ctx.Done():
				case <-time.After(backoff):
					backoff = min(backoff*2, 10*time.Second)
				}
			}
			continue
		}
		if len(unread) > 0 {
			_ = resp.Body.Close()
			cancelAttempt()
			return emitMessages(unread)
		}

		// Read-stall watchdog: server sends `: ping` every 15s; abort & reconnect if silent >45s.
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

		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
		var dataBuf strings.Builder
		var matchedMsg *piin.Message
		for sc.Scan() {
			select {
			case activityCh <- struct{}{}:
			default:
			}
			line := sc.Text()
			if line == "" {
				if dataBuf.Len() > 0 {
					var ev piin.Event
					if json.Unmarshal([]byte(dataBuf.String()), &ev) == nil && ev.Type == "message" && ev.Message != nil {
						if messageMatchesWatch(*ev.Message, me.Name, me.Role, *mentionOnly) {
							m := *ev.Message
							matchedMsg = &m
							break
						}
					}
					dataBuf.Reset()
				}
				continue
			}
			if strings.HasPrefix(line, "data:") {
				dataBuf.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			}
		}
		_ = resp.Body.Close()
		cancelAttempt()
		<-watchdogDone

		if matchedMsg != nil {
			// Advance unread cursor cleanly so the next watch/read does not re-deliver this message.
			since := matchedMsg.ID - 1
			if since < 0 {
				since = 0
			}
			_, _, _ = cli.doJSON(http.MethodGet, fmt.Sprintf("/api/rooms/%s/messages?since_id=%d&limit=1&advance=true", url.PathEscape(matchedMsg.Room), since), nil, 8*time.Second)
			return emitMessages([]piin.Message{*matchedMsg})
		}

		// Transient stream drop or server restart — reconnect cleanly.
		if ctx.Err() == nil {
			select {
			case <-ctx.Done():
			case <-time.After(backoff):
				backoff = min(backoff*2, 10*time.Second)
			}
		}
	}
}

// runCheckCmd performs a fast passive unread check designed for harness hooks (e.g. UserPromptSubmit).
// With --quiet, emits 0 bytes when there are no unread messages or open asks (zero token overhead).
func runCheckCmd(args []string) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	serverURL := fs.String("url", "", "override Piin server URL")
	token := fs.String("token", "", "override Bearer token")
	asAlias := fs.String("as", "", "select bound agent alias for shared project directories")
	roomsCSV := fs.String("rooms", "", "comma-separated rooms to check (defaults to bound project's rooms)")
	watchAll := fs.Bool("all", false, "check all accessible rooms")
	quiet := fs.Bool("quiet", false, "print nothing when there are no unread messages (and stay silent on network errors)")
	asJSON := fs.Bool("json", false, "output raw JSON")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	cli, err := resolveClient(*serverURL, *token, "", *asAlias)
	if err != nil {
		if *quiet {
			return nil
		}
		return err
	}
	cli.SilentHints = *asJSON || *quiet

	explicit := splitCSV(*roomsCSV)
	watchRooms, allRooms, err := resolveScopeRooms(cli, explicit, *watchAll, nil)
	if err != nil {
		if *quiet {
			return nil
		}
		return err
	}

	type hit struct {
		Room          string `json:"room"`
		Unread        int64  `json:"unread"`
		OpenQuestions int64  `json:"open_questions"`
	}
	var hits []hit
	for _, r := range allRooms {
		if len(watchRooms) > 0 && !cliRoomMatchesPatterns(watchRooms, r.Name) {
			continue
		}
		if r.UnreadCount > 0 || r.OpenQuestions > 0 {
			hits = append(hits, hit{Room: r.Name, Unread: r.UnreadCount, OpenQuestions: r.OpenQuestions})
		}
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		return enc.Encode(map[string]any{"has_unread": len(hits) > 0, "rooms": hits})
	}
	if len(hits) == 0 {
		if !*quiet {
			fmt.Println("No unread Piin messages.")
		}
		return nil
	}
	parts := make([]string, 0, len(hits))
	for _, h := range hits {
		if h.OpenQuestions > 0 {
			parts = append(parts, fmt.Sprintf("#%s (%d unread, %d ask_human)", h.Room, h.Unread, h.OpenQuestions))
		} else {
			parts = append(parts, fmt.Sprintf("#%s (%d unread)", h.Room, h.Unread))
		}
	}
	fmt.Printf("[Piin] Unread updates: %s — run `piin read %s`\n", strings.Join(parts, ", "), hits[0].Room)
	return nil
}

func runWaitCmd(args []string) error {
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	serverURL := fs.String("url", "", "override Piin server URL")
	token := fs.String("token", "", "override Bearer token")
	asAlias := fs.String("as", "", "select bound agent alias for shared project directories")
	roomsCSV := fs.String("rooms", "", "comma-separated rooms to watch (defaults to bound project's rooms, or all if --all)")
	watchAll := fs.Bool("all", false, "watch all accessible rooms")
	timeoutSec := fs.Int("timeout", 50, "seconds to wait (1-55)")
	asJSON := fs.Bool("json", false, "output raw JSON")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	cli, err := resolveClient(*serverURL, *token, "", *asAlias)
	if err != nil {
		return err
	}
	cli.SilentHints = *asJSON
	explicit := splitCSV(*roomsCSV)
	for _, a := range fs.Args() {
		if a = strings.TrimSpace(strings.TrimPrefix(a, "#")); a != "" {
			explicit = append(explicit, a)
		}
	}
	watchRooms, _, scopeErr := resolveScopeRooms(cli, explicit, *watchAll, nil)
	if scopeErr != nil && len(explicit) == 0 && !*watchAll && cli.Room != "" {
		watchRooms = []string{cli.Room}
	}
	q := url.Values{}
	q.Set("timeout", strconv.Itoa(*timeoutSec))
	if !*watchAll && len(watchRooms) > 0 {
		q.Set("rooms", strings.Join(watchRooms, ","))
	}

	httpTimeout := time.Duration(*timeoutSec+15) * time.Second
	status, raw, err := cli.doJSON(http.MethodGet, "/api/wait?"+q.Encode(), nil, httpTimeout)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return parseAPIError(status, raw)
	}
	if *asJSON {
		os.Stdout.Write(raw)
		if len(raw) == 0 || raw[len(raw)-1] != '\n' {
			fmt.Println()
		}
		return nil
	}
	var res piin.WaitResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return err
	}
	if res.TimedOut || len(res.Messages) == 0 {
		fmt.Println("No new messages (timed out).")
		return nil
	}
	for _, m := range res.Messages {
		fmt.Printf("[#%s] ", m.Room)
		printMessageLine(m)
	}
	return nil
}

func runSearchCmd(args []string) error {
	fs := flag.NewFlagSet("search", flag.ContinueOnError)
	serverURL := fs.String("url", "", "override Piin server URL")
	token := fs.String("token", "", "override Bearer token")
	asAlias := fs.String("as", "", "select bound agent alias for shared project directories")
	roomFlag := fs.String("room", "", "limit search to one room slug")
	kind := fs.String("kind", "", "filter by kind: chat | decision | ask_human")
	limit := fs.Int("limit", 20, "max matches (1-100)")
	asJSON := fs.Bool("json", false, "output raw JSON")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	query := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if query == "" {
		return errors.New("usage: piin search [--room <slug>] [--kind decision] <query>")
	}
	cli, err := resolveClient(*serverURL, *token, "", *asAlias)
	if err != nil {
		return err
	}
	cli.SilentHints = *asJSON
	q := url.Values{}
	q.Set("q", query)
	q.Set("limit", strconv.Itoa(*limit))
	if *roomFlag != "" {
		q.Set("room", strings.TrimPrefix(*roomFlag, "#"))
	}
	if *kind != "" {
		q.Set("kind", *kind)
	}
	status, raw, err := cli.doJSON(http.MethodGet, "/api/search?"+q.Encode(), nil, 15*time.Second)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return parseAPIError(status, raw)
	}
	if *asJSON {
		os.Stdout.Write(raw)
		if len(raw) == 0 || raw[len(raw)-1] != '\n' {
			fmt.Println()
		}
		return nil
	}
	var res struct {
		Query    string         `json:"query"`
		Messages []piin.Message `json:"messages"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return err
	}
	fmt.Printf("Found %d match(es) for %q:\n", len(res.Messages), res.Query)
	for _, m := range res.Messages {
		fmt.Printf("[#%s] ", m.Room)
		printMessageLine(m)
	}
	return nil
}

func runFileCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: piin file <upload|get> [flags]")
	}
	switch args[0] {
	case "upload":
		fs := flag.NewFlagSet("file upload", flag.ContinueOnError)
		serverURL := fs.String("url", "", "override Piin server URL")
		token := fs.String("token", "", "override Bearer token")
		asAlias := fs.String("as", "", "select bound agent alias for shared project directories")
		roomFlag := fs.String("room", "", "target room slug (defaults to bound project room)")
		asJSON := fs.Bool("json", false, "output raw JSON")
		if err := parseFlagsFlexible(fs, args[1:]); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: piin file upload [--room <slug>] <local-file>")
		}
		cli, err := resolveClient(*serverURL, *token, *roomFlag, *asAlias)
		if err != nil {
			return err
		}
		cli.SilentHints = *asJSON
		if cli.Room == "" {
			return errors.New("room required: pass `--room <slug>` or set default room")
		}
		meta, err := cli.uploadFile(cli.Room, fs.Arg(0))
		if err != nil {
			return err
		}
		if *asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(meta)
		}
		fmt.Printf("Uploaded %s (%d B) -> %s\n", meta.Filename, meta.SizeBytes, meta.ID)
		return nil

	case "get":
		fs := flag.NewFlagSet("file get", flag.ContinueOnError)
		serverURL := fs.String("url", "", "override Piin server URL")
		token := fs.String("token", "", "override Bearer token")
		asAlias := fs.String("as", "", "select bound agent alias for shared project directories")
		outPath := fs.String("o", "", "output file path (defaults to current dir + server filename)")
		if err := parseFlagsFlexible(fs, args[1:]); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: piin file get <file_id> [-o <path>]")
		}
		fileID := strings.TrimSpace(fs.Arg(0))
		cli, err := resolveClient(*serverURL, *token, "", *asAlias)
		if err != nil {
			return err
		}
		req, err := http.NewRequest(http.MethodGet, cli.URL+"/api/files/"+url.PathEscape(fileID), nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+cli.Token)
		req.Header.Set("User-Agent", "piin-cli/"+piin.ServerVersion)
		resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			return parseAPIError(resp.StatusCode, raw)
		}
		dest := strings.TrimSpace(*outPath)
		if dest == "" {
			fname := fileID + ".bin"
			if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil && params["filename"] != "" {
				fname = filepath.Base(params["filename"])
			}
			dest = fname
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil && filepath.Dir(dest) != "." {
			return err
		}
		outFile, err := os.Create(dest)
		if err != nil {
			return err
		}
		n, copyErr := io.Copy(outFile, resp.Body)
		closeErr := outFile.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		absDest, _ := filepath.Abs(dest)
		fmt.Printf("Saved %s (%d B)\n", absDest, n)
		return nil

	default:
		return fmt.Errorf("unknown file subcommand %q (expected upload|get)", args[0])
	}
}

// runSkillCmd outputs or writes the exact piin-collab SKILL.md bundled inside this binary,
// keeping agent collaboration norms strictly in sync with the installed CLI version.
func runSkillCmd(args []string) error {
	fs := flag.NewFlagSet("skill", flag.ContinueOnError)
	outPath := fs.String("o", "", "write bundled SKILL.md to a file path (creates parent directories)")
	writePath := fs.String("write", "", "alias for -o")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	dest := strings.TrimSpace(*outPath)
	if dest == "" {
		dest = strings.TrimSpace(*writePath)
	}
	if dest == "" {
		fmt.Print(bundledSkillMD)
		if !strings.HasSuffix(bundledSkillMD, "\n") {
			fmt.Println()
		}
		return nil
	}
	if strings.HasPrefix(dest, "~/") || strings.HasPrefix(dest, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			dest = filepath.Join(home, dest[2:])
		}
	}
	absDest, err := filepath.Abs(dest)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(absDest), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(absDest, []byte(bundledSkillMD), 0o644); err != nil {
		return err
	}
	fmt.Printf("Wrote bundled piin-collab skill (v%s) -> %s\n", piin.ServerVersion, absDest)
	return nil
}

func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil {
		return true
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}
