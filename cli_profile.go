package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/piin-dev/piin/internal/piin"
)

// ClientProfile binds a local project directory (or "*" for global fallback) and optional agent alias
// to a Piin server, project-scoped Bearer token, and optional default room.
// Stored outside Git repos in ~/.piin/profiles.json (mode 0600).
type ClientProfile struct {
	Dir   string   `json:"dir"`
	Agent string   `json:"agent,omitempty"`
	URL   string   `json:"url"`
	Token string   `json:"token"`
	Room  string   `json:"room,omitempty"`
	Name  string   `json:"name,omitempty"`
	Rooms []string `json:"rooms,omitempty"` // legacy field kept readable; live my_rooms comes from /api/rooms
}

type clientProfilesFile struct {
	Profiles   []ClientProfile `json:"profiles"`
	SkillPaths []string        `json:"skill_paths,omitempty"`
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

func sameFilePath(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func registerSkillPath(absPath string) {
	profPath, err := defaultProfilesPath()
	if err != nil {
		return
	}
	pf, err := loadProfiles(profPath)
	if err != nil {
		return
	}
	clean := filepath.Clean(absPath)
	for _, existing := range pf.SkillPaths {
		if sameFilePath(existing, clean) {
			return
		}
	}
	pf.SkillPaths = append(pf.SkillPaths, clean)
	_ = saveProfilesAtomic(profPath, pf)
}

func standardHarnessSkillPaths() []string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	rel := [][]string{
		{".claude", "skills", "piin-collab", "SKILL.md"},
		{".codex", "skills", "piin-collab", "SKILL.md"},
		{".gemini", "config", "skills", "piin-collab", "SKILL.md"},
		{".cursor", "skills", "piin-collab", "SKILL.md"},
		{".agents", "skills", "piin-collab", "SKILL.md"},
		{".config", "opencode", "skills", "piin-collab", "SKILL.md"},
	}
	out := make([]string, 0, len(rel))
	for _, parts := range rel {
		p := filepath.Join(append([]string{home}, parts...)...)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			out = append(out, p)
		}
	}
	return out
}

func discoverInstalledSkillPaths() []string {
	var out []string
	add := func(p string) {
		clean := filepath.Clean(strings.TrimSpace(p))
		if clean == "" {
			return
		}
		for _, cur := range out {
			if sameFilePath(cur, clean) {
				return
			}
		}
		out = append(out, clean)
	}
	if profPath, err := defaultProfilesPath(); err == nil {
		if pf, err := loadProfiles(profPath); err == nil {
			for _, p := range pf.SkillPaths {
				if st, err := os.Stat(p); err == nil && !st.IsDir() {
					add(p)
				}
			}
		}
	}
	for _, p := range standardHarnessSkillPaths() {
		add(p)
	}
	return out
}

func syncInstalledSkills(onlyIfChanged bool) ([]string, error) {
	paths := discoverInstalledSkillPaths()
	want := []byte(bundledSkillMD)
	var updated []string
	for _, p := range paths {
		if onlyIfChanged {
			if cur, err := os.ReadFile(p); err == nil && string(cur) == bundledSkillMD {
				continue
			}
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return updated, fmt.Errorf("sync skill %s: %w", p, err)
		}
		if err := os.WriteFile(p, want, 0o644); err != nil {
			return updated, fmt.Errorf("sync skill %s: %w", p, err)
		}
		updated = append(updated, p)
	}
	return updated, nil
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
	if strings.TrimSpace(flagRoom) != "" {
		res.Room = expandLocalRoomArg(boundRoom, flagRoom)
	} else {
		res.Room = boundRoom
	}

	if res.URL == "" || res.Token == "" {
		return res, errors.New("no Piin profile bound to this directory — run `piin join <url> --token <token> [--project <slug>]` first")
	}
	norm, err := normalizeServerURL(res.URL)
	if err != nil {
		return res, err
	}
	res.URL = norm
	return res, nil
}

// expandLocalRoomArg resolves a short local room slug (e.g. "ui") against a canonical bound room
// (e.g. "piik/main" -> "piik/ui") while preserving explicit "<project>/<room>", globs, and legacy aliases.
func expandLocalRoomArg(boundRoom, raw string) string {
	r := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(raw, "#")))
	if r == "" || strings.Contains(r, "/") || strings.Contains(r, "*") {
		return r
	}
	if boundProj, _, ok := piin.SplitRoom(boundRoom); ok {
		if r == boundProj {
			return boundProj + "/" + piin.MainRoomSlug
		}
		if !strings.HasPrefix(r, boundProj+"-") {
			return boundProj + "/" + r
		}
	}
	return r
}

func runJoin(args []string) error {
	fs := flag.NewFlagSet("join", flag.ContinueOnError)
	token := fs.String("token", "", "Bearer token (never saved in Git repos; stored 0600 in ~/.piin/profiles.json)")
	tokenStdin := fs.Bool("token-stdin", false, "read Bearer token from stdin (avoids shell history)")
	project := fs.String("project", "", "default project slug for this directory (shorthand for --room <project>/main)")
	room := fs.String("room", "", "default room for this directory (e.g. piik/main)")
	asAlias := fs.String("as", "", "optional agent alias (e.g. claude, codex, antigravity) when multiple agents share one directory")
	dir := fs.String("dir", "", "project directory to bind (defaults to current working directory)")
	global := fs.Bool("global", false, "save as global fallback profile (*) instead of directory-scoped")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	if fs.NArg() < 1 {
		return errors.New("usage: piin join <server-url> --token <token> [--project <slug> | --room <project>/<room>] [--dir <path> | --global]")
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
	if defRoom == "" && strings.TrimSpace(*project) != "" {
		if slug := piin.SlugifyProject(*project); slug != "" {
			defRoom = slug + "/" + piin.MainRoomSlug
		}
	}
	if defRoom == "" && len(me.Rooms) > 0 {
		for _, entry := range me.Rooms {
			pat, readOnly, ok := piin.ParseRoomGrant(entry)
			if !ok || readOnly || pat == "*" {
				continue
			}
			if strings.HasSuffix(pat, "/*") {
				defRoom = strings.TrimSuffix(pat, "/*") + "/" + piin.MainRoomSlug
				break
			}
			if !strings.Contains(pat, "*") {
				defRoom = pat
				break
			}
		}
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
