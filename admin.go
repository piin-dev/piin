package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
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
		return errors.New("usage: piin token <create|list|rotate|revoke|revoke-device|grant> [flags]")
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
		fmt.Printf("%-16s %-8s %-24s %-20s %s\n", "NAME", "ROLE", "ROOMS", "PERMS", "CREDENTIALS")
		for _, v := range auth.ListAdminTokens(nil) {
			creds := ""
			switch {
			case v.HasPrimaryToken && len(v.Devices) > 0:
				creds = fmt.Sprintf("manual + %d device(s)", len(v.Devices))
			case v.HasPrimaryToken:
				creds = "manual"
			default:
				creds = fmt.Sprintf("%d device(s)", len(v.Devices))
			}
			fmt.Printf("%-16s %-8s %-24s %-20s %s\n", v.Name, v.Role, strings.Join(v.Rooms, ","), strings.Join(v.Perms, ","), creds)
			for _, d := range v.Devices {
				label := d.Label
				if label == "" {
					label = "unnamed"
				}
				fmt.Printf("  └─ device %s  (%s, %s, %s)\n", d.ID, label, d.Method, d.CreatedAt)
			}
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
		fmt.Printf("Rotated manual token for %s (previous token and token sign-ins invalidated, code-approved devices kept online)\n", p.Name)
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
		fmt.Printf("Revoked %s (manual token and all approved devices invalidated immediately).\n", strings.ToLower(target))
		return nil

	case "revoke-device":
		fs := flag.NewFlagSet("token revoke-device", flag.ContinueOnError)
		name := fs.String("name", "", "principal handle")
		deviceID := fs.String("device", "", "device id (e.g. dev_...)")
		dataDir := fs.String("data", envOr("PIIN_DATA", "./data"), "data directory")
		tokensPath := fs.String("tokens", envOr("PIIN_TOKENS", ""), "path to tokens.json")
		if err := parseFlagsFlexible(fs, args[1:]); err != nil {
			return err
		}
		auth, err := piin.NewFileAuthenticator(resolveTokensPath(*dataDir, *tokensPath))
		if err != nil {
			return err
		}
		if _, err := auth.RevokeDeviceToken(*name, *deviceID, "", "", nil); err != nil {
			return err
		}
		fmt.Printf("Revoked device %s from %s. Running piin servers will reject it immediately.\n", strings.TrimSpace(*deviceID), strings.ToLower(strings.TrimSpace(*name)))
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
		return fmt.Errorf("unknown token subcommand %q (expected create, list, rotate, revoke, revoke-device, or grant)", args[0])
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
	attOlderThan := fs.String("attachments-older-than", "", "expire binary attachments on disk older than this while keeping message text searchable (e.g. 14d)")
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
