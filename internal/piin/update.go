package piin

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultReleasesBase = "https://github.com/piin-dev/piin/releases"
	maxBinaryDownload   = 64 * 1024 * 1024
)

// UpdateInfo describes an available newer release and whether in-place Web UI self-update is supported.
type UpdateInfo struct {
	Current       string `json:"current"`
	Latest        string `json:"latest"`
	URL           string `json:"url"`
	CanSelfUpdate bool   `json:"can_self_update"`
	Mode          string `json:"mode,omitempty"` // "binary" | "docker" | "readonly"
	CommandHint   string `json:"command_hint,omitempty"`
}

// SelfUpdateCapability reports whether the running process can download, verify, and replace
// its own executable in-place, along with the deployment mode and manual upgrade command hint.
func SelfUpdateCapability() (canSelfUpdate bool, mode string, commandHint string) {
	if RunningInContainer() {
		return false, "docker", "docker compose pull && docker compose up -d"
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("PIIN_NO_SELF_UPDATE")), "1") ||
		strings.EqualFold(strings.TrimSpace(os.Getenv("PIIN_NO_SELF_UPDATE")), "true") {
		return false, "readonly", "piin update"
	}
	if _, err := ReleaseAssetName(runtime.GOOS, runtime.GOARCH); err != nil {
		return false, "readonly", "CGO_ENABLED=0 go install github.com/piin-dev/piin@latest"
	}
	exePath, err := os.Executable()
	if err != nil {
		return false, "readonly", "piin update"
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}
	f, err := os.CreateTemp(filepath.Dir(exePath), ".piin-write-probe-*")
	if err != nil {
		if runtime.GOOS == "linux" {
			return false, "readonly", "sudo piin update && sudo systemctl restart piin"
		}
		return false, "readonly", "piin update"
	}
	probePath := f.Name()
	_ = f.Close()
	_ = os.Remove(probePath)
	return true, "binary", "piin update"
}

func decorateUpdateInfo(info *UpdateInfo) *UpdateInfo {
	if info == nil {
		return nil
	}
	can, mode, hint := SelfUpdateCapability()
	cp := *info
	cp.CanSelfUpdate = can
	cp.Mode = mode
	cp.CommandHint = hint
	return &cp
}

// IsNewerVersion reports whether latest is strictly newer than current using MAJOR.MINOR.PATCH semver.
// Pre-release suffixes (e.g. -rc.1) sort before the corresponding final release.
func IsNewerVersion(latest, current string) bool {
	lMaj, lMin, lPat, lPre, okL := parseSemver(latest)
	cMaj, cMin, cPat, cPre, okC := parseSemver(current)
	if !okL || !okC {
		return false
	}
	if lMaj != cMaj {
		return lMaj > cMaj
	}
	if lMin != cMin {
		return lMin > cMin
	}
	if lPat != cPat {
		return lPat > cPat
	}
	// Final release > pre-release for the same numeric tuple.
	if cPre != "" && lPre == "" {
		return true
	}
	return false
}

func parseSemver(raw string) (maj, min, pat int, pre string, ok bool) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexByte(s, '-'); i >= 0 {
		pre = s[i+1:]
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return 0, 0, 0, "", false
	}
	var err error
	if maj, err = strconv.Atoi(parts[0]); err != nil || maj < 0 {
		return 0, 0, 0, "", false
	}
	if min, err = strconv.Atoi(parts[1]); err != nil || min < 0 {
		return 0, 0, 0, "", false
	}
	if pat, err = strconv.Atoi(parts[2]); err != nil || pat < 0 {
		return 0, 0, 0, "", false
	}
	return maj, min, pat, pre, true
}

// CheckLatestRelease discovers the latest GitHub release tag via the /releases/latest
// HTTP redirect Location header — zero GitHub API rate-limit consumption and tiny payload.
// Follows up to 4 same-host redirects so org/repo renames (e.g. piin-mcp -> piin-dev) stay seamless.
func CheckLatestRelease(ctx context.Context, client *http.Client, releasesBase string) (tag string, releaseURL string, err error) {
	if releasesBase == "" {
		releasesBase = defaultReleasesBase
	}
	releasesBase = strings.TrimRight(releasesBase, "/")
	baseParsed, err := url.Parse(releasesBase)
	if err != nil || baseParsed.Host == "" {
		return "", "", fmt.Errorf("invalid releases base %q", releasesBase)
	}
	if client == nil {
		client = &http.Client{Timeout: 4 * time.Second}
	}
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	curURL := releasesBase + "/latest"
	for hop := 0; hop < 4; hop++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, curURL, nil)
		if err != nil {
			return "", "", err
		}
		req.Header.Set("User-Agent", "piin/"+ServerVersion)
		resp, err := noRedirect.Do(req)
		if err != nil {
			return "", "", err
		}
		_ = resp.Body.Close()

		if resp.StatusCode < 300 || resp.StatusCode >= 400 {
			return "", "", fmt.Errorf("unexpected status %d checking latest release", resp.StatusCode)
		}
		loc := strings.TrimSpace(resp.Header.Get("Location"))
		if loc == "" {
			return "", "", errors.New("missing redirect Location header")
		}
		curParsed, _ := url.Parse(curURL)
		locParsed, err := url.Parse(loc)
		if err != nil {
			return "", "", fmt.Errorf("invalid redirect location %q", loc)
		}
		resolved := curParsed.ResolveReference(locParsed)
		if !strings.EqualFold(resolved.Host, baseParsed.Host) {
			return "", "", fmt.Errorf("refusing cross-host release redirect to %q", resolved.Host)
		}
		resolvedStr := resolved.String()
		if idx := strings.LastIndex(resolvedStr, "/tag/"); idx >= 0 {
			tag = strings.TrimSpace(resolvedStr[idx+len("/tag/"):])
			if cut := strings.IndexAny(tag, "?#/"); cut >= 0 {
				tag = tag[:cut]
			}
			if _, _, _, _, ok := parseSemver(tag); !ok {
				return "", "", fmt.Errorf("invalid release tag %q", tag)
			}
			return tag, resolvedStr, nil
		}
		curURL = resolvedStr
	}
	return "", "", errors.New("too many redirects checking latest release")
}

// UpdateChecker runs quiet, periodic background release checks without ever blocking server requests.
type UpdateChecker struct {
	current      string
	releasesBase string
	client       *http.Client

	mu        sync.RWMutex
	available *UpdateInfo
	notified  string
}

func NewUpdateChecker(current string) *UpdateChecker {
	if current == "" {
		current = ServerVersion
	}
	return &UpdateChecker{
		current:      current,
		releasesBase: defaultReleasesBase,
		client:       &http.Client{Timeout: 4 * time.Second},
	}
}

// Available returns the latest UpdateInfo if a newer version has been detected, or nil.
func (u *UpdateChecker) Available() *UpdateInfo {
	if u == nil {
		return nil
	}
	u.mu.RLock()
	defer u.mu.RUnlock()
	if u.available == nil {
		return nil
	}
	return decorateUpdateInfo(u.available)
}

// CheckNow performs an on-demand check and returns any error encountered.
func (u *UpdateChecker) CheckNow(ctx context.Context) (*UpdateInfo, error) {
	if u == nil {
		return nil, errors.New("update checker disabled")
	}
	tag, url, err := CheckLatestRelease(ctx, u.client, u.releasesBase)
	if err != nil {
		return nil, err
	}
	latest := strings.TrimPrefix(strings.TrimPrefix(tag, "v"), "V")
	u.mu.Lock()
	defer u.mu.Unlock()
	if IsNewerVersion(latest, u.current) {
		u.available = &UpdateInfo{
			Current: strings.TrimPrefix(strings.TrimPrefix(u.current, "v"), "V"),
			Latest:  latest,
			URL:     url,
		}
		return decorateUpdateInfo(u.available), nil
	}
	u.available = nil
	return nil, nil
}

// ClearAvailable resets cached update state (e.g. immediately after applying an update).
func (u *UpdateChecker) ClearAvailable() {
	if u == nil {
		return
	}
	u.mu.Lock()
	u.available = nil
	u.mu.Unlock()
}

// CheckOnce performs a single quiet check and updates cached state.
func (u *UpdateChecker) CheckOnce(ctx context.Context) *UpdateInfo {
	info, err := u.CheckNow(ctx)
	if err != nil {
		return nil
	}
	return info
}

// Start runs one async check immediately and then repeats at interval (default 24h) until ctx is cancelled.
func (u *UpdateChecker) Start(ctx context.Context, interval time.Duration, onFound func(UpdateInfo)) {
	if u == nil {
		return
	}
	if interval <= 0 {
		interval = 24 * time.Hour
	}
	run := func() {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		info := u.CheckOnce(cctx)
		if info == nil || onFound == nil {
			return
		}
		u.mu.Lock()
		already := u.notified == info.Latest
		if !already {
			u.notified = info.Latest
		}
		u.mu.Unlock()
		if !already {
			onFound(*info)
		}
	}
	go func() {
		run()
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				run()
			}
		}
	}()
}

// RunningInContainer reports whether Piin appears to be executing inside Docker / OCI container.
func RunningInContainer() bool {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	if strings.TrimSpace(os.Getenv("container")) != "" {
		return true
	}
	return false
}

// ReleaseAssetName returns the GitHub Release filename for a given GOOS/GOARCH pair.
func ReleaseAssetName(goos, goarch string) (string, error) {
	switch goos {
	case "linux":
		if goarch == "amd64" || goarch == "arm64" {
			return fmt.Sprintf("piin_linux_%s", goarch), nil
		}
	case "darwin":
		if goarch == "amd64" || goarch == "arm64" {
			return fmt.Sprintf("piin_darwin_%s", goarch), nil
		}
	case "windows":
		if goarch == "amd64" {
			return "piin_windows_amd64.exe", nil
		}
	}
	return "", fmt.Errorf("no prebuilt binary for %s/%s (build from source with: CGO_ENABLED=0 go install github.com/piin-dev/piin@latest)", goos, goarch)
}

// ParseChecksums parses a sha256sum file into filename -> lowercase hex digest.
func ParseChecksums(r io.Reader) map[string]string {
	out := make(map[string]string)
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		sum := strings.ToLower(strings.TrimSpace(fields[0]))
		name := strings.TrimPrefix(strings.TrimSpace(fields[1]), "*")
		if len(sum) == 64 && name != "" {
			out[filepath.Base(name)] = sum
		}
	}
	return out
}

// SelfUpdateOptions configures SelfUpdate (defaults to GitHub releases and current executable).
type SelfUpdateOptions struct {
	CurrentVersion string
	ReleasesBase   string
	ExecutablePath string
	GOOS           string
	GOARCH         string
	Client         *http.Client
	CheckOnly      bool
	Out            io.Writer
}

// SelfUpdate checks for a newer release and, unless CheckOnly is true, downloads the matching
// binary, verifies its SHA-256 digest against checksums.txt, and installs it in place.
func SelfUpdate(ctx context.Context, opts SelfUpdateOptions) (*UpdateInfo, bool, error) {
	if opts.CurrentVersion == "" {
		opts.CurrentVersion = ServerVersion
	}
	if opts.ReleasesBase == "" {
		opts.ReleasesBase = defaultReleasesBase
	}
	opts.ReleasesBase = strings.TrimRight(opts.ReleasesBase, "/")
	if opts.GOOS == "" {
		opts.GOOS = runtime.GOOS
	}
	if opts.GOARCH == "" {
		opts.GOARCH = runtime.GOARCH
	}
	if opts.Client == nil {
		opts.Client = &http.Client{Timeout: 60 * time.Second}
	}
	if opts.Out == nil {
		opts.Out = io.Discard
	}

	tag, relURL, err := CheckLatestRelease(ctx, opts.Client, opts.ReleasesBase)
	if err != nil {
		return nil, false, fmt.Errorf("check latest release: %w", err)
	}
	latest := strings.TrimPrefix(strings.TrimPrefix(tag, "v"), "V")
	current := strings.TrimPrefix(strings.TrimPrefix(opts.CurrentVersion, "v"), "V")
	info := &UpdateInfo{Current: current, Latest: latest, URL: relURL}

	if !IsNewerVersion(latest, current) {
		fmt.Fprintf(opts.Out, "Piin v%s is already up to date.\n", current)
		return info, false, nil
	}
	if opts.CheckOnly {
		fmt.Fprintf(opts.Out, "Update available: v%s -> v%s\n  Release: %s\n  Upgrade: piin update\n", current, latest, relURL)
		return info, true, nil
	}

	assetName, err := ReleaseAssetName(opts.GOOS, opts.GOARCH)
	if err != nil {
		return info, true, err
	}
	exePath := opts.ExecutablePath
	if exePath == "" {
		exePath, err = os.Executable()
		if err != nil {
			return info, true, fmt.Errorf("locate executable: %w", err)
		}
		if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
			exePath = resolved
		}
	}

	dlReleasesBase := opts.ReleasesBase
	if idx := strings.LastIndex(relURL, "/tag/"); idx > 0 {
		dlReleasesBase = relURL[:idx]
	}
	dlBase := fmt.Sprintf("%s/download/%s", dlReleasesBase, tag)

	// 1. Download and parse checksums.txt first.
	fmt.Fprintf(opts.Out, "Downloading checksums for %s...\n", tag)
	sumReq, err := http.NewRequestWithContext(ctx, http.MethodGet, dlBase+"/checksums.txt", nil)
	if err != nil {
		return info, true, err
	}
	sumReq.Header.Set("User-Agent", "piin/"+ServerVersion)
	sumResp, err := opts.Client.Do(sumReq)
	if err != nil {
		return info, true, fmt.Errorf("download checksums.txt: %w", err)
	}
	defer sumResp.Body.Close()
	if sumResp.StatusCode != http.StatusOK {
		return info, true, fmt.Errorf("download checksums.txt: HTTP %d", sumResp.StatusCode)
	}
	checksums := ParseChecksums(io.LimitReader(sumResp.Body, 256*1024))
	expectedSum, ok := checksums[assetName]
	if !ok {
		return info, true, fmt.Errorf("checksum for %s not found in checksums.txt", assetName)
	}

	// 2. Download binary into temp file alongside the live executable, hashing as we write.
	fmt.Fprintf(opts.Out, "Downloading %s...\n", assetName)
	binReq, err := http.NewRequestWithContext(ctx, http.MethodGet, dlBase+"/"+assetName, nil)
	if err != nil {
		return info, true, err
	}
	binReq.Header.Set("User-Agent", "piin/"+ServerVersion)
	binResp, err := opts.Client.Do(binReq)
	if err != nil {
		return info, true, fmt.Errorf("download %s: %w", assetName, err)
	}
	defer binResp.Body.Close()
	if binResp.StatusCode != http.StatusOK {
		return info, true, fmt.Errorf("download %s: HTTP %d", assetName, binResp.StatusCode)
	}

	dir := filepath.Dir(exePath)
	tmpFile, err := os.CreateTemp(dir, ".piin-update-*")
	if err != nil {
		return info, true, fmt.Errorf("create temp file in %s (try running with write permissions): %w", dir, err)
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmpFile, h), io.LimitReader(binResp.Body, maxBinaryDownload)); err != nil {
		_ = tmpFile.Close()
		return info, true, fmt.Errorf("write binary: %w", err)
	}
	if err := tmpFile.Chmod(0o755); err != nil && opts.GOOS != "windows" {
		_ = tmpFile.Close()
		return info, true, err
	}
	if err := tmpFile.Close(); err != nil {
		return info, true, err
	}

	actualSum := hex.EncodeToString(h.Sum(nil))
	if actualSum != expectedSum {
		return info, true, fmt.Errorf("SHA-256 mismatch for %s (expected %s, got %s) — aborted", assetName, expectedSum, actualSum)
	}

	// 3. Replace executable safely (Windows requires renaming the running .exe aside first).
	if opts.GOOS == "windows" {
		if err := installWindowsBinary(exePath, tmpPath, opts.Out); err != nil {
			return info, true, err
		}
	} else if err := os.Rename(tmpPath, exePath); err != nil {
		return info, true, fmt.Errorf("replace %s: %w", exePath, err)
	}
	cleanup = false

	fmt.Fprintf(opts.Out, "Updated Piin v%s -> v%s (%s)\n", current, latest, exePath)
	fmt.Fprintf(opts.Out, "SHA-256 verified (%s). Restart running `piin serve` and `piin wait --exec` processes to apply.\n", actualSum[:12])
	return info, true, nil
}

func installWindowsBinary(exePath, tmpPath string, out io.Writer) error {
	oldPath := exePath + ".old"
	if err := os.Rename(exePath, oldPath); err != nil {
		// A listener from a previous update may still be running from .old.
		// Reserve a sibling for this update without touching the busy backup.
		if _, statErr := os.Lstat(oldPath); statErr != nil {
			return fmt.Errorf("move current binary aside: %w", err)
		}
		backup, err := os.CreateTemp(filepath.Dir(exePath), filepath.Base(exePath)+".old.*")
		if err != nil {
			return fmt.Errorf("reserve backup for %s: %w", exePath, err)
		}
		oldPath = backup.Name()
		if err = backup.Close(); err == nil {
			err = os.Rename(exePath, oldPath)
		}
		if err != nil {
			_ = os.Remove(oldPath) // Only the empty reservation.
			return fmt.Errorf("move current binary aside: %w", err)
		}
	}
	if err := os.Rename(tmpPath, exePath); err != nil {
		if restoreErr := os.Rename(oldPath, exePath); restoreErr != nil {
			return fmt.Errorf("install new binary: %w (restore from %s failed: %w)", err, oldPath, restoreErr)
		}
		return fmt.Errorf("install new binary: %w", err)
	}
	if err := os.Remove(oldPath); err != nil && !os.IsNotExist(err) {
		fmt.Fprintf(out, "Previous binary remains at %s. Remove it after older processes exit.\n", oldPath)
	}
	return nil
}
