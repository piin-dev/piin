package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/piin-mcp/piin/internal/piin"
)

func TestSetupLocalDefaultInitializesAndStarts(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	var out bytes.Buffer
	var gotAddr, gotData string

	// Accept all defaults: mode 1 (local), default data dir, default port 8765, start now = Y
	input := "\n\n\n\n"
	err := runSetupWithIO([]string{"--data", dir}, strings.NewReader(input), &out, func(addr, dataDir string) error {
		gotAddr = addr
		gotData = dataDir
		return nil
	})
	if err != nil {
		t.Fatalf("runSetupWithIO local default failed: %v\noutput:\n%s", err, out.String())
	}
	if gotAddr != "127.0.0.1:8765" {
		t.Fatalf("expected loopback 127.0.0.1:8765, got %q", gotAddr)
	}
	if gotData != dir {
		t.Fatalf("expected data dir %q, got %q", dir, gotData)
	}
	if _, err := os.Stat(filepath.Join(dir, "tokens.json")); err != nil {
		t.Fatalf("expected tokens.json to be created: %v", err)
	}

	// Re-running setup on existing dir must keep existing tokens and not error.
	var out2 bytes.Buffer
	err = runSetupWithIO([]string{"--data", dir}, strings.NewReader("1\n\n\nn\n"), &out2, func(addr, dataDir string) error {
		t.Fatalf("should not start server when user answered n")
		return nil
	})
	if err != nil {
		t.Fatalf("re-run setup failed: %v", err)
	}
	if !strings.Contains(out2.String(), "keeping current tokens") {
		t.Fatalf("expected existing tokens message, got:\n%s", out2.String())
	}
}

func TestSetupOptionalRemoteModes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "lan-data")
	var out bytes.Buffer
	var gotAddr string

	// Mode 2 (optional remote), default data, port 9090, method 3 (LAN :9090), start = Y
	input := "2\n\n9090\n3\ny\n"
	err := runSetupWithIO([]string{"--data", dir}, strings.NewReader(input), &out, func(addr, dataDir string) error {
		gotAddr = addr
		return nil
	})
	if err != nil {
		t.Fatalf("runSetupWithIO LAN mode failed: %v", err)
	}
	if gotAddr != ":9090" {
		t.Fatalf("expected :9090, got %q", gotAddr)
	}
}

func TestSetupServerDeployBundles(t *testing.T) {
	dockerOut := filepath.Join(t.TempDir(), "docker-bundle")
	var out1 bytes.Buffer
	// Mode 3 (server), bundle 1 (docker compose), outDir, default port
	if err := runSetupWithIO(nil, strings.NewReader("3\n1\n"+dockerOut+"\n\n"), &out1, nil); err != nil {
		t.Fatalf("docker bundle failed: %v", err)
	}
	composeBytes, err := os.ReadFile(filepath.Join(dockerOut, "docker-compose.yml"))
	if err != nil {
		t.Fatalf("read docker-compose.yml: %v", err)
	}
	if !strings.Contains(string(composeBytes), "piin-data:/data") {
		t.Fatalf("unexpected docker-compose.yml:\n%s", string(composeBytes))
	}

	vpsOut := filepath.Join(t.TempDir(), "vps-bundle")
	var out2 bytes.Buffer
	// Mode 3 (server), bundle 2 (systemd+caddy), outDir, port 8765, domain piin.example.org
	if err := runSetupWithIO(nil, strings.NewReader("3\n2\n"+vpsOut+"\n8765\npiin.example.org\n"), &out2, nil); err != nil {
		t.Fatalf("vps bundle failed: %v", err)
	}
	caddyBytes, err := os.ReadFile(filepath.Join(vpsOut, "Caddyfile"))
	if err != nil {
		t.Fatalf("read Caddyfile: %v", err)
	}
	if !strings.Contains(string(caddyBytes), "piin.example.org") || !strings.Contains(string(caddyBytes), "flush_interval -1") {
		t.Fatalf("unexpected Caddyfile:\n%s", string(caddyBytes))
	}
	if _, err := os.Stat(filepath.Join(vpsOut, "piin.service")); err != nil {
		t.Fatalf("expected piin.service: %v", err)
	}
}

func TestDefaultServeAddrPrecedence(t *testing.T) {
	t.Setenv("PIIN_ADDR", "")
	t.Setenv("PORT", "")
	if got := defaultServeAddr(); got != "127.0.0.1:8765" {
		t.Fatalf("expected default loopback, got %q", got)
	}

	t.Setenv("PORT", "10000")
	if got := defaultServeAddr(); got != ":10000" {
		t.Fatalf("expected :10000 from PORT, got %q", got)
	}

	t.Setenv("PIIN_ADDR", "127.0.0.1:9999")
	if got := defaultServeAddr(); got != "127.0.0.1:9999" {
		t.Fatalf("expected PIIN_ADDR to override PORT, got %q", got)
	}

	t.Setenv("PIIN_ADDR", "")
	t.Setenv("PORT", "not-a-port")
	if got := defaultServeAddr(); got != "127.0.0.1:8765" {
		t.Fatalf("expected invalid PORT to fall back safely, got %q", got)
	}
}

func TestEnsureServeInitializedAutoInitAndFailClosed(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fresh")
	tokPath := filepath.Join(dir, "tokens.json")
	var buf bytes.Buffer

	// 1. Without --auto-init, missing tokens.json must fail closed.
	if err := ensureServeInitialized(dir, tokPath, false, "", &buf); err == nil {
		t.Fatal("expected error when tokens.json is missing and autoInit=false")
	}

	// 2. Weak bootstrap owner token must be rejected before creating files.
	if err := ensureServeInitialized(dir, tokPath, true, "too-short", &buf); err == nil {
		t.Fatal("expected error for short PIIN_BOOTSTRAP_OWNER_TOKEN")
	}

	// 3. Brand-new empty dir with autoInit=true + valid bootstrap token initializes once and hides owner secret from logs.
	const ownerSecret = "piin-bootstrap-owner-secret-1234567890"
	buf.Reset()
	if err := ensureServeInitialized(dir, tokPath, true, ownerSecret, &buf); err != nil {
		t.Fatalf("auto-init on empty dir failed: %v", err)
	}
	if strings.Contains(buf.String(), ownerSecret) {
		t.Fatalf("bootstrap owner secret must never be echoed to logs:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "PIIN_BOOTSTRAP_OWNER_TOKEN") {
		t.Fatalf("expected masked owner hint in logs:\n%s", buf.String())
	}

	auth, err := piin.NewFileAuthenticator(tokPath)
	if err != nil {
		t.Fatalf("load generated tokens: %v", err)
	}
	p, ok := auth.Authenticate(ownerSecret)
	if !ok || p.Name != "owner" || !p.HasPerm(piin.PermAdmin) {
		t.Fatalf("expected bootstrap owner token to authenticate as admin owner, got ok=%v p=%+v", ok, p)
	}

	// 4. Subsequent boot ignores a different PIIN_BOOTSTRAP_OWNER_TOKEN and keeps existing tokens.json.
	buf.Reset()
	if err := ensureServeInitialized(dir, tokPath, true, "different-secret-that-must-be-ignored-999999", &buf); err != nil {
		t.Fatalf("re-boot on initialized dir failed: %v", err)
	}
	if _, ok := auth.Authenticate(ownerSecret); !ok {
		t.Fatal("expected original owner token to stay valid on subsequent boot")
	}

	// 5. FAIL-CLOSED: if tokens.json is removed while piin.db already exists, --auto-init MUST refuse.
	if err := os.Remove(tokPath); err != nil {
		t.Fatalf("remove tokens.json: %v", err)
	}
	err = ensureServeInitialized(dir, tokPath, true, ownerSecret, &buf)
	if err == nil || !strings.Contains(err.Error(), "refusing --auto-init") {
		t.Fatalf("expected fail-closed refusal when piin.db exists without tokens.json, got: %v", err)
	}
}
