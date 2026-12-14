package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/piin-dev/piin/internal/piin"
)

func resolveTokensPath(dataDir, tokensPath string) string {
	if strings.TrimSpace(tokensPath) != "" {
		return tokensPath
	}
	return filepath.Join(dataDir, "tokens.json")
}

// runToken delegates all token mutations to piin.Authenticator so CLI and REST share one writer
// and enforce the exact same validation + last-admin invariant.
func runToken(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: piin token <create|list|rotate|revoke|grant> [flags]")
	}
	switch args[0] {
	case "create":
		fs := flag.NewFlagSet("token create", flag.ContinueOnError)
		name := fs.String("name", "", "principal handle (e.g. astrbot, claude-laptop)")
		role := fs.String("role", piin.RoleAgent, "role: agent or human")
		rooms := fs.String("rooms", "*", "comma-separated room ACLs (e.g. piik/*,boa/main:read)")
		perms := fs.String("perms", "read,post,board", "comma-separated perms (read,post,board,admin)")
		dataDir := fs.String("data", envOr("PIIN_DATA", "./data"), "data directory")
		tokensPath := fs.String("tokens", envOr("PIIN_TOKENS", ""), "path to tokens.json")
		replace := fs.Bool("replace", false, "replace existing token with the same name")
		if err := parseFlagsFlexible(fs, args[1:]); err != nil {
			return err
		}

		tPath := resolveTokensPath(*dataDir, *tokensPath)
		roomList := splitCSV(*rooms)
		permList := splitCSV(*perms)
		if _, err := os.Stat(tPath); errors.Is(err, os.ErrNotExist) {
			// Bootstrapping a brand-new tokens.json via CLI still requires valid record + admin if sole token.
			rawTok, err := piin.GenerateToken()
			if err != nil {
				return err
			}
			rec := piin.TokenRecord{
				Name:        strings.ToLower(strings.TrimSpace(*name)),
				Role:        strings.ToLower(strings.TrimSpace(*role)),
				TokenSHA256: piin.HashToken(rawTok),
				Rooms:       roomList,
				Perms:       permList,
			}
			if _, err := piin.NewStaticAuthenticator([]piin.TokenRecord{rec}); err != nil {
				return err
			}
			if err := piin.WriteTokensAtomic(tPath, piin.TokensFile{Tokens: []piin.TokenRecord{rec}}); err != nil {
				return err
			}
			fmt.Printf("Issued token for %s (role=%s, rooms=%v, perms=%v)\n", rec.Name, rec.Role, rec.Rooms, rec.Perms)
			fmt.Printf("Bearer Token (shown ONCE): %s\n", rawTok)
			fmt.Println("Running piin servers hot-reload tokens.json automatically.")
			return nil
		}

		auth, err := piin.NewFileAuthenticator(tPath)
		if err != nil {
			return err
		}
		p, rawTok, err := auth.CreateToken(*name, *role, roomList, permList, *replace)
		if err != nil {
			return err
		}
		fmt.Printf("Issued token for %s (role=%s, rooms=%v, perms=%v)\n", p.Name, p.Role, p.Rooms, p.Perms)
		fmt.Printf("Bearer Token (shown ONCE): %s\n", rawTok)
		fmt.Println("Running piin servers hot-reload tokens.json automatically.")
		return nil

	case "list":
		fs := flag.NewFlagSet("token list", flag.ContinueOnError)
		dataDir := fs.String("data", envOr("PIIN_DATA", "./data"), "data directory")
		tokensPath := fs.String("tokens", envOr("PIIN_TOKENS", ""), "path to tokens.json")
		if err := parseFlagsFlexible(fs, args[1:]); err != nil {
			return err
		}
		auth, err := piin.NewFileAuthenticator(resolveTokensPath(*dataDir, *tokensPath))
		if err != nil {
			return err
		}
		fmt.Printf("%-16s %-8s %-24s %s\n", "NAME", "ROLE", "ROOMS", "PERMS")
		for _, p := range auth.ListPrincipals() {
			fmt.Printf("%-16s %-8s %-24s %s\n", p.Name, p.Role, strings.Join(p.Rooms, ","), strings.Join(p.Perms, ","))
		}
		return nil

	case "rotate":
		fs := flag.NewFlagSet("token rotate", flag.ContinueOnError)
		name := fs.String("name", "", "principal handle to rotate")
		dataDir := fs.String("data", envOr("PIIN_DATA", "./data"), "data directory")
		tokensPath := fs.String("tokens", envOr("PIIN_TOKENS", ""), "path to tokens.json")
		if err := parseFlagsFlexible(fs, args[1:]); err != nil {
			return err
		}
		target := strings.TrimSpace(*name)
		if target == "" && fs.NArg() > 0 {
			target = fs.Arg(0)
		}
		auth, err := piin.NewFileAuthenticator(resolveTokensPath(*dataDir, *tokensPath))
		if err != nil {
			return err
		}
		p, rawTok, err := auth.RotateToken(target)
		if err != nil {
			return err
		}
		fmt.Printf("Rotated token for %s (previous token invalidated immediately)\n", p.Name)
		fmt.Printf("Bearer Token (shown ONCE): %s\n", rawTok)
		return nil

	case "revoke":
		fs := flag.NewFlagSet("token revoke", flag.ContinueOnError)
		name := fs.String("name", "", "principal handle to revoke")
		dataDir := fs.String("data", envOr("PIIN_DATA", "./data"), "data directory")
		tokensPath := fs.String("tokens", envOr("PIIN_TOKENS", ""), "path to tokens.json")
		if err := parseFlagsFlexible(fs, args[1:]); err != nil {
			return err
		}
		target := strings.TrimSpace(*name)
		if target == "" && fs.NArg() > 0 {
			target = fs.Arg(0)
		}
		auth, err := piin.NewFileAuthenticator(resolveTokensPath(*dataDir, *tokensPath))
		if err != nil {
			return err
		}
		if err := auth.RevokeToken(target, ""); err != nil {
			return err
		}
		fmt.Printf("Revoked token for %s. Running piin servers will reject it immediately.\n", strings.ToLower(target))
		return nil

	case "grant":
		fs := flag.NewFlagSet("token grant", flag.ContinueOnError)
		room := fs.String("room", "", "room or project glob pattern (e.g. piik/*, boa/main) to grant or revoke")
		mode := fs.String("mode", "read", "grant mode: read | write | revoke")
		principals := fs.String("principals", "", "comma-separated principal handles")
		dataDir := fs.String("data", envOr("PIIN_DATA", "./data"), "data directory")
		tokensPath := fs.String("tokens", envOr("PIIN_TOKENS", ""), "path to tokens.json")
		if err := parseFlagsFlexible(fs, args[1:]); err != nil {
			return err
		}
		auth, err := piin.NewFileAuthenticator(resolveTokensPath(*dataDir, *tokensPath))
		if err != nil {
			return err
		}
		_, updated, err := auth.GrantRoomAccess(*room, *mode, splitCSV(*principals))
		if err != nil {
			return err
		}
		fmt.Printf("Updated %d principal(s) for room %q (mode=%s). Running servers hot-reload automatically.\n", updated, *room, *mode)
		return nil

	default:
		return fmt.Errorf("unknown token subcommand %q (expected create, list, rotate, revoke, or grant)", args[0])
	}
}

func runStats(args []string) error {
	fs := flag.NewFlagSet("stats", flag.ContinueOnError)
	dataDir := fs.String("data", envOr("PIIN_DATA", "./data"), "data directory")
	maxStorageMB := fs.Int("max-storage-mb", envIntOr("PIIN_MAX_STORAGE_MB", 512), "storage quota reference in MiB")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	store, err := piin.OpenStore(piin.StoreOptions{
		DBPath:          filepath.Join(*dataDir, "piin.db"),
		FilesDir:        filepath.Join(*dataDir, "files"),
		MaxStorageBytes: int64(*maxStorageMB) * 1024 * 1024,
	})
	if err != nil {
		return err
	}
	defer store.Close()

	st, err := store.Stats()
	if err != nil {
		return err
	}
	fmt.Printf("Piin storage stats (%s):\n", *dataDir)
	fmt.Printf("  Rooms:        %d active (%d archived)\n", st.Rooms, st.ArchivedRooms)
	fmt.Printf("  Messages:     %d (%d open ask_human)\n", st.Messages, st.OpenQuestions)
	fmt.Printf("  Attachments:  %d active, %d expired (%.2f MiB / %.0f MiB quota)\n", st.Attachments, st.ExpiredAttachments, float64(st.AttachmentBytes)/(1024*1024), float64(st.MaxStorageBytes)/(1024*1024))
	fmt.Printf("  SQLite DB:    %.2f MiB (WAL: %.2f MiB)\n", float64(st.DBBytes)/(1024*1024), float64(st.WALBytes)/(1024*1024))
	return nil
}

func runPrune(args []string) error {
	fs := flag.NewFlagSet("prune", flag.ContinueOnError)
	dataDir := fs.String("data", envOr("PIIN_DATA", "./data"), "data directory")
	olderThan := fs.String("older-than", "", "optional age threshold for pruning old messages (e.g. 30d, 720h); preserves open ask_human")
	keepDecisions := fs.Bool("keep-decisions", false, "preserve decision messages when pruning with --older-than")
	attOlderThan := fs.String("attachments-older-than", "", "expire binary attachments on disk older than this while keeping message text & decisions searchable (e.g. 14d)")
	orphanAge := fs.String("orphan-age", "24h", "minimum age of unreferenced orphan attachments to remove (0 = all unreferenced)")
	dryRun := fs.Bool("dry-run", false, "report what would be pruned without deleting")
	vacuum := fs.Bool("vacuum", false, "run WAL checkpoint + VACUUM after pruning to shrink piin.db on disk")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	var msgDur, attDur, orphDur time.Duration
	var err error
	if strings.TrimSpace(*olderThan) != "" {
		msgDur, err = parseHumanDuration(*olderThan)
		if err != nil {
			return fmt.Errorf("invalid --older-than %q: %w", *olderThan, err)
		}
	}
	if strings.TrimSpace(*attOlderThan) != "" {
		attDur, err = parseHumanDuration(*attOlderThan)
		if err != nil {
			return fmt.Errorf("invalid --attachments-older-than %q: %w", *attOlderThan, err)
		}
	}
	if strings.TrimSpace(*orphanAge) != "" && strings.TrimSpace(*orphanAge) != "0" {
		orphDur, err = parseHumanDuration(*orphanAge)
		if err != nil {
			return fmt.Errorf("invalid --orphan-age %q: %w", *orphanAge, err)
		}
	}

	store, err := piin.OpenStore(piin.StoreOptions{
		DBPath:   filepath.Join(*dataDir, "piin.db"),
		FilesDir: filepath.Join(*dataDir, "files"),
	})
	if err != nil {
		return err
	}
	defer store.Close()

	rep, err := store.Prune(piin.PruneOptions{
		OrphanOlderThan:      orphDur,
		MessagesOlderThan:    msgDur,
		KeepDecisions:        *keepDecisions,
		AttachmentsOlderThan: attDur,
		DryRun:               *dryRun,
		Vacuum:               *vacuum,
	})
	if err != nil {
		return err
	}
	prefix := "Pruned"
	if *dryRun {
		prefix = "Would prune"
	}
	fmt.Printf("%s %d messages, %d orphan attachments, and expired %d aged attachments (%.2f MiB reclaimed).\n",
		prefix, rep.PrunedMessages, rep.PrunedAttachments, rep.ExpiredAttachments, float64(rep.FreedBytes)/(1024*1024))
	return nil
}

func runMigrateV07(args []string) error {
	fs := flag.NewFlagSet("migrate-v07", flag.ContinueOnError)
	dataDir := fs.String("data", envOr("PIIN_DATA", "./data"), "data directory containing piin.db and tokens.json")
	tokensPath := fs.String("tokens", envOr("PIIN_TOKENS", ""), "path to tokens.json (defaults to <data>/tokens.json)")
	dryRun := fs.Bool("dry-run", false, "preview v0.7 migration plan without modifying piin.db or tokens.json")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	dbPath := filepath.Join(*dataDir, "piin.db")
	tPath := resolveTokensPath(*dataDir, *tokensPath)

	rep, err := piin.PlanAndApplyV07Migration(dbPath, tPath, *dryRun)
	if err != nil {
		if len(rep.Conflicts) > 0 {
			fmt.Fprintln(os.Stderr, "Migration conflicts detected:")
			for _, c := range rep.Conflicts {
				fmt.Fprintf(os.Stderr, "  - %s\n", c)
			}
		}
		return err
	}
	if rep.AlreadyV07 && !rep.SeededLobby && len(rep.Tokens) == 0 {
		fmt.Printf("Data directory %s is already using canonical v0.7 <project>/<room> namespaces.\n", *dataDir)
		return nil
	}
	header := "Applied v0.7 migration"
	if rep.DryRun {
		header = "v0.7 migration plan (DRY RUN — no files modified)"
	}
	fmt.Printf("%s (%s):\n", header, *dataDir)
	if !rep.DryRun {
		if rep.DBBackup != "" {
			fmt.Printf("  DB backup:     %s\n", rep.DBBackup)
		}
		if rep.TokensBackup != "" {
			fmt.Printf("  Tokens backup: %s\n", rep.TokensBackup)
		}
	}
	fmt.Printf("  Rooms (%d):\n", len(rep.Rooms))
	for _, m := range rep.Rooms {
		note := ""
		if m.WillArchive {
			note = " [archive separately]"
		}
		if m.OldName == m.NewName {
			fmt.Printf("    %s (unchanged, project=%s)%s\n", m.OldName, m.NewProject, note)
		} else {
			fmt.Printf("    %s -> %s (project=%s, alias preserved)%s\n", m.OldName, m.NewName, m.NewProject, note)
		}
	}
	if rep.SeededLobby {
		fmt.Printf("  Seeded default lobby: %s (%s)\n", piin.DefaultLobbyRoom, piin.DefaultProjectName)
	}
	fmt.Printf("  Token ACL updates (%d):\n", len(rep.Tokens))
	for _, tc := range rep.Tokens {
		fmt.Printf("    %-14s [%s] -> [%s]\n", tc.Name, strings.Join(tc.OldRooms, ", "), strings.Join(tc.NewRooms, ", "))
	}
	if rep.OldAttachments14d > 0 {
		fmt.Printf("\n  Notice: %d existing binary attachment(s) (%.2f MiB) are older than %d days.\n",
			rep.OldAttachments14d, float64(rep.OldAttachBytes14d)/(1024*1024), piin.DefaultRetainAttachDays)
		fmt.Println("          They remain untouched until you opt in with `--retain-attachments-days 14` or `piin prune --attachments-older-than 14d`.")
	}
	if rep.DryRun {
		fmt.Println("\nRun without --dry-run (with piin serve stopped) to apply with automatic backups.")
	} else {
		fmt.Println("\nMigration complete. Start `piin serve` to serve canonical <project>/<room> namespaces.")
	}
	return nil
}

func runUpdate(args []string) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	checkOnly := fs.Bool("check", false, "check whether a newer version is available without replacing the binary")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	inContainer := piin.RunningInContainer()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	info, avail, err := piin.SelfUpdate(ctx, piin.SelfUpdateOptions{
		CurrentVersion: piin.ServerVersion,
		CheckOnly:      *checkOnly || inContainer,
		Out:            os.Stdout,
	})
	if err != nil {
		return err
	}
	if inContainer && avail && !*checkOnly {
		fmt.Printf("Running inside a container — update the image instead:\n  docker compose pull && docker compose up -d\n  Release notes: %s\n", info.URL)
	} else if !inContainer && !*checkOnly {
		if avail {
			// Invoke the newly replaced binary so its fresh embedded SKILL.md is synced everywhere.
			if exe, err := os.Executable(); err == nil && exe != "" {
				cmd := exec.Command(exe, "skill", "--sync")
				cmd.Stdout = os.Stdout
				cmd.Stderr = os.Stderr
				if sErr := cmd.Run(); sErr != nil {
					fmt.Fprintf(os.Stderr, "Note: automatic skill sync failed (%v); run `piin skill --sync` manually.\n", sErr)
				}
			}
		} else {
			if synced, sErr := syncInstalledSkills(true); sErr == nil {
				for _, p := range synced {
					fmt.Printf("Synced bundled piin-collab skill (v%s) -> %s\n", piin.ServerVersion, p)
				}
			}
		}
	}
	return nil
}

func parseHumanDuration(raw string) (time.Duration, error) {
	s := strings.TrimSpace(strings.ToLower(raw))
	if strings.HasSuffix(s, "d") {
		days, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
		if err != nil || days < 0 {
			return 0, errors.New("expected non-negative integer days like 30d")
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	return time.ParseDuration(s)
}
