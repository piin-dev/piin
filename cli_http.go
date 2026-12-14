package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/piin-dev/piin/internal/piin"
)

type clientFlags struct {
	serverURL string
	token     string
	asAlias   string
	asJSON    bool
}

func (cf *clientFlags) bind(fs *flag.FlagSet) {
	fs.StringVar(&cf.serverURL, "url", "", "override Piin server URL")
	fs.StringVar(&cf.token, "token", "", "override Bearer token")
	fs.StringVar(&cf.asAlias, "as", "", "select bound agent alias for shared project directories")
	fs.BoolVar(&cf.asJSON, "json", false, "output compact JSON")
}

func (cf *clientFlags) resolve(room string) (resolvedClient, error) {
	cli, err := resolveClient(cf.serverURL, cf.token, room, cf.asAlias)
	if err != nil {
		return cli, err
	}
	cli.SilentHints = cf.asJSON
	return cli, nil
}

func (c resolvedClient) doJSON(method, apiPath string, body any, timeout time.Duration) (int, []byte, error) {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return c.doJSONWithContext(ctx, method, apiPath, body)
}

func (c resolvedClient) doJSONWithContext(ctx context.Context, method, apiPath string, body any) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.URL+apiPath, reader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("User-Agent", "piin-cli/"+piin.ServerVersion)
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	resp, err := (&http.Client{}).Do(req)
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

// claimServerVersionHint checks whether serverVer is strictly newer than the local CLI and has not
// yet been reported for serverURL. It persists the seen version atomically so callers (stderr hints
// and `piin wait` auto-wake) notify ONCE per new server release and never spin-loop.
func claimServerVersionHint(serverURL, serverVer string) bool {
	serverVer = strings.TrimSpace(serverVer)
	if serverVer == "" || !piin.IsNewerVersion(serverVer, piin.ServerVersion) {
		return false
	}
	pPath, err := defaultProfilesPath()
	if err != nil {
		return false
	}
	seenPath := filepath.Join(filepath.Dir(pPath), "seen_versions.json")
	seen := make(map[string]string)
	if raw, err := os.ReadFile(seenPath); err == nil {
		_ = json.Unmarshal(raw, &seen)
	}
	if seen[serverURL] == serverVer {
		return false
	}
	seen[serverURL] = serverVer
	if raw, err := json.MarshalIndent(seen, "", "  "); err == nil {
		_ = os.MkdirAll(filepath.Dir(seenPath), 0o700)
		_ = os.WriteFile(seenPath, append(raw, '\n'), 0o600)
	}
	return true
}

// maybeHintServerVersion notifies the user/agent ONCE per (serverURL, serverVersion) on stderr
// when the server is running a newer Piin release than the local CLI binary.
func maybeHintServerVersion(serverURL, serverVer string) {
	if !claimServerVersionHint(serverURL, serverVer) {
		return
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

// printRawJSON emits compact single-line JSON (jq-friendly) across all CLI commands.
func printRawJSON(raw []byte) error {
	var buf bytes.Buffer
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && json.Compact(&buf, trimmed) == nil {
		buf.WriteByte('\n')
		_, err := os.Stdout.Write(buf.Bytes())
		return err
	}
	_, err := os.Stdout.Write(trimmed)
	if err == nil {
		_, err = os.Stdout.Write([]byte{'\n'})
	}
	return err
}

func printJSONValue(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return printRawJSON(raw)
}

// roomAPIPath builds the canonical two-segment REST path for "<project>/<room>" rooms
// (avoiding reverse-proxy %2F rejection) and falls back to single-segment paths for legacy slugs.
func roomAPIPath(room, suffix string) string {
	if proj, slug, ok := piin.SplitRoom(room); ok {
		return "/api/rooms/" + url.PathEscape(proj) + "/" + url.PathEscape(slug) + suffix
	}
	return "/api/rooms/" + url.PathEscape(room) + suffix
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

	req, err := http.NewRequest(http.MethodPost, c.URL+roomAPIPath(room, "/files"), &buf)
	if err != nil {
		return piin.AttachmentMeta{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("User-Agent", "piin-cli/"+piin.ServerVersion)

	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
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
