package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
