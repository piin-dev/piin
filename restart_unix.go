//go:build !windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// reexecSelf replaces the running process in-place with the newly installed binary,
// preserving PID, environment, and flags (compatible with systemd, launchd, and foreground runs).
func reexecSelf() error {
	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate executable for restart: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}
	return syscall.Exec(exePath, os.Args, os.Environ())
}
