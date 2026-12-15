package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWakeWindowsCommandShim(t *testing.T) {
	path := filepath.Join(t.TempDir(), "queue tool.cmd")
	if err := os.WriteFile(path, []byte("@echo off\r\necho ARG1=%1 ARG2=%2\r\nexit /b 0\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := runCodex(context.Background(), path, "queue", "--help")
	if err != nil || !strings.Contains(out, "ARG1=queue ARG2=--help") {
		t.Fatalf("Windows argument relay: %v, %q", err, out)
	}
}
