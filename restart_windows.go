//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// reexecSelf launches the newly installed binary with the same arguments and exits cleanly
// so the port and SQLite lock are already released for the replacement process.
func reexecSelf() error {
	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate executable for restart: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}
	cmd := exec.Command(exePath, os.Args[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start updated binary: %w", err)
	}
	return nil
}
