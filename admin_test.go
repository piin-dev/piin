package main

import (
	"strings"
	"testing"
)

func TestStatsLocalQuotaReference(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name, env, flag, want string
	}{
		{"unset", "", "", ""},
		{"invalid environment", "unknown", "", ""},
		{"environment", "4096", "", "4096 MiB"},
		{"explicit default", "", "512", "512 MiB"},
		{"flag overrides environment", "4096", "2048", "2048 MiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PIIN_MAX_STORAGE_MB", tc.env)
			args := []string{"--data", dir}
			if tc.flag != "" {
				args = append(args, "--max-storage-mb", tc.flag)
			}
			out, err := captureStdout(t, func() error { return runStats(args) })
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, "0 active, 0 expired (0.00 MiB)") {
				t.Fatalf("expected measured attachment usage, got %s", out)
			}
			_, tail, found := strings.Cut(out, "Local quota reference: ")
			value, _, _ := strings.Cut(tail, "\n")
			if found != (tc.want != "") || value != tc.want {
				t.Fatalf("expected quota reference %q, got %s", tc.want, out)
			}
		})
	}
}
