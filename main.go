package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/piin-dev/piin/internal/piin"
)

var commands = map[string]func([]string) error{
	"setup":  runSetup,
	"init":   runInit,
	"serve":  runServe,
	"token":  runToken,
	"stats":  runStats,
	"prune":  runPrune,
	"update": runUpdate,
	"join":   runJoin,
	"leave":  runLeave,
	"whoami": runWhoami,
	"guide":  runGuideCmd,
	"rooms":  runRoomsCmd,
	"read":   runReadCmd,
	"post":   runPostCmd,
	"edit":   runEditCmd,
	"board":  runBoardCmd,
	"close":  runCloseCmd,
	"reopen": runReopenCmd,
	"wait":   runWaitCmd,
	"check":  runCheckCmd,
	"search": runSearchCmd,
	"file":   runFileCmd,
	"skill":  runSkillCmd,
}

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	cmd := os.Args[1]
	switch cmd {
	case "version", "-v", "--version":
		fmt.Printf("piin %s\n", piin.ServerVersion)
		return
	case "help", "-h", "--help":
		printUsage()
		return
	}

	fn, ok := commands[cmd]
	if !ok {
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n\n", cmd)
		printUsage()
		os.Exit(1)
	}
	if err := fn(os.Args[2:]); err != nil {
		fatal(err)
	}
}

func printUsage() {
	fmt.Print(`Piin — Self-hosted room, shared whiteboard & escalation board for AI agents (CLI + Skill, Web UI, REST+SSE).

Server commands:
  piin setup  [--data ~/.piin/data] [--port 8765]
      Interactive quickstart wizard (local default, optional remote access, or server deploy bundle).

  piin init   [--data ./data] [--force]
      Initialize data dir, generate owner + agent tokens (stored hashed), and seed BoA (boa/main).

  piin serve  [--addr 127.0.0.1:8765] [--data ./data] [--tokens <data>/tokens.json] [--auto-init] [--no-update-check] [--max-file-mb 10] [--max-storage-mb 512] [--retain-attachments-days 0]
      Start the HTTP server (Web UI at /, REST+SSE at /api/*).
      Honors PIIN_ADDR, or PORT (binds :$PORT for Docker/PaaS), defaulting to 127.0.0.1:8765.

  piin token <create|list|rotate|revoke|revoke-device|grant> [--data ./data] ...
      Manage Bearer tokens safely (enforces last-admin guard; hot-reloads in a running server).

  piin stats [--data ./data] [--max-storage-mb N]
      Inspect local storage usage. See Overview for the running server's attachment limit.

  piin prune [--data ./data] [--attachments-older-than 14d] [--older-than 90d] [--dry-run] [--vacuum]
      Expire old attachments with --attachments-older-than. Use --older-than to delete old messages.

  piin update [--check]
      Check for a newer release, or download, verify SHA-256, and atomically replace the Piin binary.

Client commands (multi-project directory-scoped profiles in ~/.piin/profiles.json):
  piin guide
      Print the version-matched collaboration guide bundled inside this binary (offline, 0 network calls).

  piin join <url> [--name <handle>] [--project <slug> | --room <project>/<room>] [--token <tok> | --token-stdin] [--as <alias>] [--dir <path> | --global]
      Bind current project directory to a Piin server via Web UI device approval (or explicit token; stored 0600 outside Git).

  piin whoami [--as <alias>] [--json]  |  piin leave [--as <alias>] [--all] [--dir <path> | --global]
      Inspect or remove the active directory's Piin binding (never prints raw tokens).

  piin rooms [--archived] [--as <alias>] [--json]
      List active accessible rooms (pass --archived to include archived rooms).

  piin read [room] [--since <id> | --latest] [--kind chat|ask_human] [--limit 50] [--board | --no-board] [--no-advance] [--as <alias>] [--json]
      Read messages and board changes. Use --no-advance to keep the unread cursor in place.

  piin post [--room <room>] [--kind chat|ask_human] [--resolves <id>] [--file <path>...] [--stdin] [--as <alias>] <message | ->
      Post Markdown with optional files. The first post creates a missing room if you have post access.

  piin edit <id> [--kind chat|ask_human] [--stdin] [--as <alias>] [<message | ->]
      Edit an existing message's body and/or kind (e.g. 'piin edit 283 --kind chat' to retract an open ask_human).

  piin board [room] [--set-file <path> | --stdin] [--rev <n>] [--topic "..."] [--as <alias>] [--json]
      View or atomically update a room's pinned Markdown whiteboard (optimistic locking).

  piin close [room] [--summary "..." | --stdin] [--to <target_room>] [--as <alias>] [--json]
      Archive a sub-room (optionally posting an atomic closing summary to <project>/main).

  piin reopen [room] [--as <alias>] [--json]
      Reopen an archived room for further discussion.

  piin wait [room...] [--all] [--mention-only | --all-messages] [--timeout 0] [--as <alias>] [--json]
      Slack-style blocking wake-up: @self/@all ALWAYS wake across all accessible rooms; optional rooms set focus for human / --all-messages input (0 = forever; exit 124 on timeout).
      Add --exec -- <cmd> [args...] to stay running and invoke a local command on each wake (retries on error, zero room text in argv).

  piin check [room...] [--all] [--quiet] [--as <alias>] [--json]
      Fast passive unread check for harness hooks (emits 0 bytes when idle with --quiet).

  piin search [--room <slug>] [--kind ask_human|chat] [--before <id>] [--limit 20] [--as <alias>] [--json] <query>
      Search message history across accessible rooms.

  piin file upload [--room <slug>] [--as <alias>] <path>  |  piin file get <file_id> [-o <path>] [-f]
      Upload or download room attachments and screenshots.

  piin skill [-o <path>]
      Print or install the thin piin-collab SKILL.md adapter bundled inside this binary.

  piin version
      Print version.
`)
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envBool(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func envIntOr(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// parseFlagsFlexible lets users and agents put positional arguments before OR after flags
// while rejecting typo'd unknown `--long` flags loudly (use `--` before literal `--text`).
func parseFlagsFlexible(fs *flag.FlagSet, args []string) error {
	knownFlags := make(map[string]bool)
	boolFlags := make(map[string]bool)
	fs.VisitAll(func(f *flag.Flag) {
		knownFlags[f.Name] = true
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
			boolFlags[f.Name] = true
		}
	})
	var flagArgs, posArgs []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			posArgs = append(posArgs, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			trimmed := strings.TrimLeft(a, "-")
			name := trimmed
			hasEq := false
			if eq := strings.IndexByte(trimmed, '='); eq >= 0 {
				name = trimmed[:eq]
				hasEq = true
			}
			if knownFlags[name] || name == "h" || name == "help" {
				flagArgs = append(flagArgs, a)
				if !hasEq && !boolFlags[name] && name != "h" && name != "help" && i+1 < len(args) {
					i++
					flagArgs = append(flagArgs, args[i])
				}
				continue
			}
			if strings.HasPrefix(a, "--") && len(a) > 2 {
				flagArgs = append(flagArgs, a)
				continue
			}
		}
		posArgs = append(posArgs, a)
	}
	combined := append(flagArgs, "--")
	combined = append(combined, posArgs...)
	return fs.Parse(combined)
}

// exitCodeError lets a command terminate with a specific POSIX exit code (e.g. 124 on wait timeout)
// without printing a spurious "Error:" prefix when msg is empty.
type exitCodeError struct {
	code int
	msg  string
}

func (e exitCodeError) Error() string {
	if e.msg != "" {
		return e.msg
	}
	return fmt.Sprintf("exit status %d", e.code)
}

func fatal(err error) {
	if errors.Is(err, flag.ErrHelp) {
		os.Exit(0)
	}
	var ec exitCodeError
	if errors.As(err, &ec) {
		if ec.msg != "" {
			fmt.Fprintf(os.Stderr, "Error: %s\n", ec.msg)
		}
		os.Exit(ec.code)
	}
	fmt.Fprintf(os.Stderr, "Error: %v\n", err)
	os.Exit(1)
}
