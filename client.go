package main

import (
	"bytes"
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
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/piin-dev/piin/internal/piin"
)

// ClientProfile binds a local project directory (or "*" for global fallback) to a Piin server,
// project-scoped Bearer token, and optional default room. Stored outside Git repos in ~/.piin/profiles.json.
type ClientProfile struct {
	Dir   string   `json:"dir"`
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
	URL        string
	Token      string
	Room       string
	MatchedDir string
	Name       string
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
	return filepath.Clean(abs), nil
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

func resolveClient(flagURL, flagToken, flagRoom string) (resolvedClient, error) {
	var res resolvedClient

	if pPath, err := defaultProfilesPath(); err == nil {
		if pf, err := loadProfiles(pPath); err == nil {
			cwd, _ := os.Getwd()
			if cwd != "" {
				cwd, _ = filepath.Abs(cwd)
			}
			var best *ClientProfile
			var fallback *ClientProfile
			for i := range pf.Profiles {
				pr := &pf.Profiles[i]
				if pr.Dir == "*" {
					fallback = pr
					continue
				}
				if cwd != "" && dirMatches(cwd, pr.Dir) {
					if best == nil || len(pr.Dir) > len(best.Dir) {
						best = pr
					}
				}
			}
			picked := best
			if picked == nil {
				picked = fallback
			}
			if picked != nil {
				res.URL = picked.URL
				res.Token = picked.Token
				res.Room = picked.Room
				res.MatchedDir = picked.Dir
				res.Name = picked.Name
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
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, data, nil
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
// (e.g. `piin join https://... --token ...` or `piin read piik --latest`), stopping at `--`.
func parseFlagsFlexible(fs *flag.FlagSet, args []string) error {
	boolFlags := make(map[string]bool)
	fs.VisitAll(func(f *flag.Flag) {
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
			boolFlags[f.Name] = true
		}
	})
	var flagArgs, posArgs []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			posArgs = append(posArgs, args[i:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flagArgs = append(flagArgs, a)
			name := strings.TrimLeft(a, "-")
			if !strings.Contains(name, "=") && !boolFlags[name] && i+1 < len(args) {
				i++
				flagArgs = append(flagArgs, args[i])
			}
			continue
		}
		posArgs = append(posArgs, a)
	}
	return fs.Parse(append(flagArgs, posArgs...))
}

// --- Client Subcommands ---

func runJoin(args []string) error {
	fs := flag.NewFlagSet("join", flag.ExitOnError)
	token := fs.String("token", "", "Bearer token (never saved in Git repos; stored 0600 in ~/.piin/profiles.json)")
	tokenStdin := fs.Bool("token-stdin", false, "read Bearer token from stdin (avoids shell history)")
	room := fs.String("room", "", "default room slug for this directory (e.g. piik)")
	dir := fs.String("dir", "", "project directory to bind (defaults to current working directory)")
	global := fs.Bool("global", false, "save as global fallback profile (*) instead of directory-scoped")
	_ = parseFlagsFlexible(fs, args)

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

	entry := ClientProfile{
		Dir:   bindDir,
		URL:   normURL,
		Token: tok,
		Room:  defRoom,
		Name:  me.Name,
		Rooms: me.Rooms,
	}
	replaced := false
	for i := range pf.Profiles {
		same := pf.Profiles[i].Dir == bindDir
		if !same && runtime.GOOS == "windows" {
			same = strings.EqualFold(pf.Profiles[i].Dir, bindDir)
		}
		if same {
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
	fmt.Printf("  Scope:    %s\n", scopeLabel)
	fmt.Printf("  ACL:      rooms=[%s] perms=[%s]\n", strings.Join(me.Rooms, ", "), strings.Join(me.Perms, ", "))
	if defRoom != "" {
		fmt.Printf("  Default:  #%s\n", defRoom)
	}
	fmt.Printf("  Saved:    %s (0600, outside Git repo)\n", pPath)
	return nil
}

func runLeave(args []string) error {
	fs := flag.NewFlagSet("leave", flag.ExitOnError)
	dir := fs.String("dir", "", "project directory binding to remove (defaults to current working directory)")
	global := fs.Bool("global", false, "remove global default (*) binding")
	_ = parseFlagsFlexible(fs, args)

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
	kept := make([]ClientProfile, 0, len(pf.Profiles))
	removed := false
	for _, pr := range pf.Profiles {
		same := pr.Dir == bindDir || (runtime.GOOS == "windows" && strings.EqualFold(pr.Dir, bindDir))
		if same {
			removed = true
			continue
		}
		kept = append(kept, pr)
	}
	if !removed {
		return fmt.Errorf("no Piin profile found for %s", bindDir)
	}
	pf.Profiles = kept
	if err := saveProfilesAtomic(pPath, pf); err != nil {
		return err
	}
	fmt.Printf("Removed Piin binding for %s\n", bindDir)
	return nil
}

func runWhoami(args []string) error {
	fs := flag.NewFlagSet("whoami", flag.ExitOnError)
	serverURL := fs.String("url", "", "override Piin server URL")
	token := fs.String("token", "", "override Bearer token")
	asJSON := fs.Bool("json", false, "output raw JSON")
	_ = parseFlagsFlexible(fs, args)

	cli, err := resolveClient(*serverURL, *token, "")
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
	if cli.Room != "" {
		fmt.Printf("Default room: #%s\n", cli.Room)
	}
	fmt.Printf("ACL rooms:    %v\n", me["rooms"])
	fmt.Printf("Perms:        %v\n", me["perms"])
	return nil
}

func runRoomsCmd(args []string) error {
	fs := flag.NewFlagSet("rooms", flag.ExitOnError)
	serverURL := fs.String("url", "", "override Piin server URL")
	token := fs.String("token", "", "override Bearer token")
	asJSON := fs.Bool("json", false, "output raw JSON")
	_ = parseFlagsFlexible(fs, args)

	cli, err := resolveClient(*serverURL, *token, "")
	if err != nil {
		return err
	}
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
		fmt.Printf("  %-20s %s(%s, unread=%d, asks=%d, rev=%d)", "#"+r.Name, proj, mode, r.UnreadCount, r.OpenQuestions, r.BoardRev)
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
	fs := flag.NewFlagSet("read", flag.ExitOnError)
	serverURL := fs.String("url", "", "override Piin server URL")
	token := fs.String("token", "", "override Bearer token")
	roomFlag := fs.String("room", "", "room slug (defaults to bound project room)")
	sinceID := fs.Int64("since", -1, "read messages strictly after ID (0 = from beginning)")
	latest := fs.Bool("latest", false, "read latest N messages instead of unread cursor")
	limit := fs.Int("limit", 50, "max messages (1-200)")
	noBoard := fs.Bool("no-board", false, "omit pinned whiteboard from text output")
	noAdvance := fs.Bool("no-advance", false, "do not advance unread cursor")
	asJSON := fs.Bool("json", false, "output raw JSON")
	_ = parseFlagsFlexible(fs, args)

	targetRoom := *roomFlag
	if targetRoom == "" && fs.NArg() > 0 {
		targetRoom = fs.Arg(0)
	}
	cli, err := resolveClient(*serverURL, *token, targetRoom)
	if err != nil {
		return err
	}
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
	fs := flag.NewFlagSet("post", flag.ExitOnError)
	serverURL := fs.String("url", "", "override Piin server URL")
	token := fs.String("token", "", "override Bearer token")
	roomFlag := fs.String("room", "", "target room slug (defaults to bound project room)")
	kind := fs.String("kind", piin.KindChat, "message kind: chat | decision | ask_human")
	resolvesID := fs.Int64("resolves", 0, "optional ask_human message ID resolved by this message")
	useStdin := fs.Bool("stdin", false, "read message body from stdin")
	asJSON := fs.Bool("json", false, "output raw JSON")
	var files multiStringFlag
	fs.Var(&files, "file", "local file path to upload and attach (repeatable)")
	_ = parseFlagsFlexible(fs, args)

	cli, err := resolveClient(*serverURL, *token, *roomFlag)
	if err != nil {
		return err
	}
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
	fs := flag.NewFlagSet("board", flag.ExitOnError)
	serverURL := fs.String("url", "", "override Piin server URL")
	token := fs.String("token", "", "override Bearer token")
	roomFlag := fs.String("room", "", "target room slug (defaults to bound project room)")
	setFile := fs.String("set-file", "", "Markdown file to write to the room whiteboard")
	useStdin := fs.Bool("stdin", false, "read new whiteboard Markdown from stdin")
	expectedRev := fs.Int64("rev", -1, "expected board_rev for optimistic concurrency (required when updating)")
	topic := fs.String("topic", "", "optional 1-line room topic update")
	project := fs.String("project", "", "optional project tag update")
	asJSON := fs.Bool("json", false, "output raw JSON")
	_ = parseFlagsFlexible(fs, args)

	targetRoom := *roomFlag
	if targetRoom == "" && fs.NArg() > 0 {
		targetRoom = fs.Arg(0)
	}
	cli, err := resolveClient(*serverURL, *token, targetRoom)
	if err != nil {
		return err
	}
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

func runWaitCmd(args []string) error {
	fs := flag.NewFlagSet("wait", flag.ExitOnError)
	serverURL := fs.String("url", "", "override Piin server URL")
	token := fs.String("token", "", "override Bearer token")
	roomsCSV := fs.String("rooms", "", "comma-separated rooms to watch (defaults to bound room, or all if --all)")
	watchAll := fs.Bool("all", false, "watch all accessible rooms")
	timeoutSec := fs.Int("timeout", 50, "seconds to wait (1-55)")
	asJSON := fs.Bool("json", false, "output raw JSON")
	_ = parseFlagsFlexible(fs, args)

	cli, err := resolveClient(*serverURL, *token, "")
	if err != nil {
		return err
	}
	q := url.Values{}
	q.Set("timeout", strconv.Itoa(*timeoutSec))
	if !*watchAll {
		list := splitCSV(*roomsCSV)
		for _, a := range fs.Args() {
			if a = strings.TrimSpace(strings.TrimPrefix(a, "#")); a != "" {
				list = append(list, a)
			}
		}
		if len(list) == 0 && cli.Room != "" {
			list = []string{cli.Room}
		}
		if len(list) > 0 {
			q.Set("rooms", strings.Join(list, ","))
		}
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
	fs := flag.NewFlagSet("search", flag.ExitOnError)
	serverURL := fs.String("url", "", "override Piin server URL")
	token := fs.String("token", "", "override Bearer token")
	roomFlag := fs.String("room", "", "limit search to one room slug")
	kind := fs.String("kind", "", "filter by kind: chat | decision | ask_human")
	limit := fs.Int("limit", 20, "max matches (1-100)")
	asJSON := fs.Bool("json", false, "output raw JSON")
	_ = parseFlagsFlexible(fs, args)

	query := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if query == "" {
		return errors.New("usage: piin search [--room <slug>] [--kind decision] <query>")
	}
	cli, err := resolveClient(*serverURL, *token, "")
	if err != nil {
		return err
	}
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
		fs := flag.NewFlagSet("file upload", flag.ExitOnError)
		serverURL := fs.String("url", "", "override Piin server URL")
		token := fs.String("token", "", "override Bearer token")
		roomFlag := fs.String("room", "", "target room slug (defaults to bound project room)")
		asJSON := fs.Bool("json", false, "output raw JSON")
		_ = parseFlagsFlexible(fs, args[1:])
		if fs.NArg() < 1 {
			return errors.New("usage: piin file upload [--room <slug>] <local-file>")
		}
		cli, err := resolveClient(*serverURL, *token, *roomFlag)
		if err != nil {
			return err
		}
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
		fs := flag.NewFlagSet("file get", flag.ExitOnError)
		serverURL := fs.String("url", "", "override Piin server URL")
		token := fs.String("token", "", "override Bearer token")
		outPath := fs.String("o", "", "output file path (defaults to current dir + server filename)")
		_ = parseFlagsFlexible(fs, args[1:])
		if fs.NArg() < 1 {
			return errors.New("usage: piin file get <file_id> [-o <path>]")
		}
		fileID := strings.TrimSpace(fs.Arg(0))
		cli, err := resolveClient(*serverURL, *token, "")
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

func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil {
		return true
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}
