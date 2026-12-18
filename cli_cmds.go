package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/piin-dev/piin/internal/piin"
)

//go:embed skills/piin-collab/SKILL.md
var bundledSkillMD string

//go:embed skills/piin-collab/HANDBOOK.md
var bundledHandbookMD string

type multiStringFlag []string

func (m *multiStringFlag) String() string { return strings.Join(*m, ",") }
func (m *multiStringFlag) Set(v string) error {
	if s := strings.TrimSpace(v); s != "" {
		*m = append(*m, s)
	}
	return nil
}

// runGuideCmd prints the offline, version-matched collaboration guide bundled inside this binary.
func runGuideCmd(args []string) error {
	fs := flag.NewFlagSet("guide", flag.ContinueOnError)
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	fmt.Printf("# Piin Guide (cli v%s)\n\n%s\n", piin.ServerVersion, strings.TrimSpace(bundledHandbookMD))
	return nil
}

func runRoomsCmd(args []string) error {
	fs := flag.NewFlagSet("rooms", flag.ContinueOnError)
	var cf clientFlags
	cf.bind(fs)
	includeArchived := fs.Bool("archived", false, "include archived rooms in the listing")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	cli, err := cf.resolve("")
	if err != nil {
		return err
	}
	apiPath := "/api/rooms"
	if *includeArchived {
		apiPath += "?include_archived=1"
	}
	status, raw, err := cli.doJSON(http.MethodGet, apiPath, nil, 15*time.Second)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return parseAPIError(status, raw)
	}
	if cf.asJSON {
		return printRawJSON(raw)
	}
	var resp struct {
		Rooms []piin.RoomSummary `json:"rooms"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return err
	}
	fmt.Printf("Rooms (%d) on %s:\n", len(resp.Rooms), cli.URL)
	onlineSet := make(map[string]struct{})
	for _, r := range resp.Rooms {
		proj := ""
		if r.Project != "" {
			proj = "[" + r.Project + "] "
		}
		mode := r.Autonomy
		if r.LeadAgent != "" {
			mode += " (lead @" + r.LeadAgent + ")"
		}
		ro := ""
		if r.ArchivedAt != "" {
			ro = ", archived"
		} else if r.ReadOnly {
			ro = ", read-only"
		}
		fmt.Printf("  %-20s %s(%s%s, unread=%d, asks=%d, rev=%d)", "#"+r.Name, proj, mode, ro, r.UnreadCount, r.OpenQuestions, r.BoardRev)
		if r.Topic != "" {
			fmt.Printf(" — %s", r.Topic)
		}
		fmt.Println()
		for _, ag := range r.ActiveAgents {
			label := ag.Name
			if ag.Status == "listening" {
				label += "(listening)"
			}
			onlineSet[label] = struct{}{}
		}
	}
	if len(onlineSet) > 0 {
		names := make([]string, 0, len(onlineSet))
		for n := range onlineSet {
			names = append(names, n)
		}
		slices.Sort(names)
		fmt.Printf("Online: %s\n", strings.Join(names, ", "))
	}
	return nil
}

func runReadCmd(args []string) error {
	fs := flag.NewFlagSet("read", flag.ContinueOnError)
	var cf clientFlags
	cf.bind(fs)
	roomFlag := fs.String("room", "", "room slug (defaults to bound project room)")
	sinceID := fs.Int64("since", -1, "read messages strictly after ID (0 = from beginning)")
	latest := fs.Bool("latest", false, "read latest N messages instead of unread cursor")
	kind := fs.String("kind", "", "optional filter: chat | ask_human")
	limit := fs.Int("limit", 50, "max messages (1-200)")
	forceBoard := fs.Bool("board", false, "always print full pinned whiteboard even if unchanged")
	noBoard := fs.Bool("no-board", false, "omit pinned whiteboard from text output")
	noAdvance := fs.Bool("no-advance", false, "do not advance unread cursor")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	targetRoom := *roomFlag
	if targetRoom == "" && fs.NArg() > 0 {
		targetRoom = fs.Arg(0)
	}
	cli, err := cf.resolve(targetRoom)
	if err != nil {
		return err
	}
	if cli.Room == "" {
		return errors.New("room required: pass `piin read <room>` or set default room with `piin join ... --room <slug>`")
	}

	q := url.Values{}
	q.Set("limit", strconv.Itoa(*limit))
	if *noAdvance {
		q.Set("advance", "false")
	} else {
		q.Set("advance", "true")
	}
	if *latest {
		q.Set("latest", "1")
	} else if *sinceID >= 0 {
		q.Set("since_id", strconv.FormatInt(*sinceID, 10))
	}
	if k := strings.TrimSpace(*kind); k != "" {
		q.Set("kind", k)
	}

	status, raw, err := cli.doJSON(http.MethodGet, roomAPIPath(cli.Room, "/messages")+"?"+q.Encode(), nil, 20*time.Second)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return parseAPIError(status, raw)
	}
	if cf.asJSON {
		return printRawJSON(raw)
	}
	var res piin.ReadResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return err
	}
	printReadResult(res, *forceBoard, *noBoard)
	return nil
}

func boardVersion(room piin.RoomDetail) string {
	label := fmt.Sprintf("rev %d", room.BoardRev)
	if room.BoardUpdatedAt != "" {
		label += " · updated " + room.BoardUpdatedAt
	}
	return label
}

func printReadResult(res piin.ReadResult, forceBoard, noBoard bool) {
	mode := res.Room.Autonomy
	if res.Room.LeadAgent != "" {
		mode += " (lead @" + res.Room.LeadAgent + ")"
	}
	proj := ""
	if res.Room.Project != "" {
		proj = " [" + res.Room.Project + "]"
	}
	showBoard := !noBoard && strings.TrimSpace(res.Room.Board) != ""
	board := ""
	if showBoard {
		board = " | board " + boardVersion(res.Room)
		if !forceBoard && !res.BoardChanged {
			board += " (unchanged)"
		}
	}
	fmt.Printf("=== #%s%s | %s%s ===\n", res.Room.Name, proj, mode, board)
	if res.Room.Topic != "" {
		fmt.Printf("Topic: %s\n", res.Room.Topic)
	}
	if showBoard && (forceBoard || res.BoardChanged) {
		fmt.Println("\n--- Board ---")
		fmt.Println(res.Room.Board)
	}
	fmt.Printf("\n--- Messages (%d, cursor=%d) ---\n", len(res.Messages), res.Cursor)
	for _, m := range res.Messages {
		printMessageLine(m)
	}
}

func printMessageLine(m piin.Message) error {
	tag := ""
	if m.Kind != piin.KindChat {
		tag = " [" + m.Kind + "]"
	}
	if m.ResolvedAt != "" {
		tag += " [resolved by " + m.ResolvedBy + "]"
	}
	if m.EditedAt != "" {
		tag += " (edited)"
	}
	if _, err := fmt.Printf("#%d %s%s (%s):\n%s\n", m.ID, m.Author, tag, m.CreatedAt, m.Body); err != nil {
		return err
	}
	for _, a := range m.Attachments {
		if _, err := fmt.Printf("  [file %s: %s (%d B, %s)]\n", a.ID, a.Filename, a.SizeBytes, a.MIMEType); err != nil {
			return err
		}
	}
	_, err := fmt.Println()
	return err
}

func runPostCmd(args []string) error {
	fs := flag.NewFlagSet("post", flag.ContinueOnError)
	var cf clientFlags
	cf.bind(fs)
	roomFlag := fs.String("room", "", "target project/room (defaults to bound room). The first post creates a missing room if you have post access")
	kind := fs.String("kind", piin.KindChat, "message kind: chat | ask_human")
	resolvesID := fs.Int64("resolves", 0, "optional ask_human message ID resolved by this message")
	useStdin := fs.Bool("stdin", false, "read message body from stdin")
	var files multiStringFlag
	fs.Var(&files, "file", "local file path to upload and attach (repeatable)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	cli, err := cf.resolve(*roomFlag)
	if err != nil {
		return err
	}
	if cli.Room == "" {
		return errors.New("room required: pass `--room <slug>` or set default room with `piin join ... --room <slug>`")
	}

	body := strings.TrimSpace(strings.Join(fs.Args(), " "))
	readStdin := *useStdin || (fs.NArg() == 1 && fs.Arg(0) == "-")
	if readStdin {
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, piin.MaxMessageBytes+1))
		if err != nil {
			return err
		}
		body = strings.TrimSpace(string(raw))
	}
	if body == "" && len(files) == 0 {
		return errors.New("message body (argument, `-`, or --stdin) or --file is required")
	}

	fileIDs := make([]string, 0, len(files))
	for _, fpath := range files {
		meta, err := cli.uploadFile(cli.Room, fpath)
		if err != nil {
			return fmt.Errorf("upload %s: %w", fpath, err)
		}
		fileIDs = append(fileIDs, meta.ID)
	}

	payload := map[string]any{
		"body": body,
		"kind": strings.TrimSpace(*kind),
	}
	if len(fileIDs) > 0 {
		payload["file_ids"] = fileIDs
	}
	if *resolvesID > 0 {
		payload["resolves_id"] = *resolvesID
	}
	status, raw, err := cli.doJSON(http.MethodPost, roomAPIPath(cli.Room, "/messages"), payload, 20*time.Second)
	if err != nil {
		return err
	}
	if status != http.StatusCreated && status != http.StatusOK {
		return parseAPIError(status, raw)
	}
	if cf.asJSON {
		return printRawJSON(raw)
	}
	var msg piin.Message
	_ = json.Unmarshal(raw, &msg)
	fmt.Printf("Posted #%d to #%s (%s)\n", msg.ID, msg.Room, msg.Kind)
	if msg.DeliveryHint != "" {
		fmt.Printf("Note: %s\n", msg.DeliveryHint)
	}
	return nil
}

// runEditCmd edits an existing message's body and/or kind (e.g. `piin edit 283 --kind chat` to retract a mistaken ask_human).
func runEditCmd(args []string) error {
	fs := flag.NewFlagSet("edit", flag.ContinueOnError)
	var cf clientFlags
	cf.bind(fs)
	kind := fs.String("kind", "", "optional new message kind: chat | ask_human")
	useStdin := fs.Bool("stdin", false, "read updated message body from stdin")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: piin edit <message_id> [--kind chat|ask_human] [--stdin | <text>]")
	}
	idStr := strings.TrimPrefix(strings.TrimSpace(fs.Arg(0)), "#")
	msgID, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || msgID <= 0 {
		return fmt.Errorf("invalid message ID %q", fs.Arg(0))
	}

	cli, err := cf.resolve("")
	if err != nil {
		return err
	}

	payload := make(map[string]any)
	restArgs := fs.Args()[1:]
	readStdin := *useStdin || (len(restArgs) == 1 && restArgs[0] == "-")
	if readStdin {
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, piin.MaxMessageBytes+1))
		if err != nil {
			return err
		}
		payload["body"] = strings.TrimSpace(string(raw))
	} else if len(restArgs) > 0 {
		payload["body"] = strings.TrimSpace(strings.Join(restArgs, " "))
	}
	if k := strings.TrimSpace(*kind); k != "" {
		payload["kind"] = k
	}
	if len(payload) == 0 {
		return errors.New("updated body (argument, `-`, or --stdin) or --kind is required")
	}

	status, raw, err := cli.doJSON(http.MethodPatch, fmt.Sprintf("/api/messages/%d", msgID), payload, 20*time.Second)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return parseAPIError(status, raw)
	}
	if cf.asJSON {
		return printRawJSON(raw)
	}
	var msg piin.Message
	_ = json.Unmarshal(raw, &msg)
	fmt.Printf("Updated #%d in #%s (%s)\n", msg.ID, msg.Room, msg.Kind)
	return nil
}

func runBoardCmd(args []string) error {
	fs := flag.NewFlagSet("board", flag.ContinueOnError)
	var cf clientFlags
	cf.bind(fs)
	roomFlag := fs.String("room", "", "target room slug (defaults to bound project room)")
	setFile := fs.String("set-file", "", "Markdown file to write to the room whiteboard")
	useStdin := fs.Bool("stdin", false, "read new whiteboard Markdown from stdin")
	expectedRev := fs.Int64("rev", -1, "expected board_rev for optimistic concurrency (required when updating)")
	topic := fs.String("topic", "", "optional 1-line room topic update (via PATCH)")
	project := fs.String("project", "", "optional project tag update (via PATCH)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	targetRoom := *roomFlag
	if targetRoom == "" && fs.NArg() > 0 {
		targetRoom = fs.Arg(0)
	}
	cli, err := cf.resolve(targetRoom)
	if err != nil {
		return err
	}
	if cli.Room == "" {
		return errors.New("room required: pass `piin board <room>` or set default room")
	}

	patchMeta := func() error {
		if *topic == "" && *project == "" {
			return nil
		}
		meta := map[string]any{}
		if *topic != "" {
			meta["topic"] = *topic
		}
		if *project != "" {
			meta["project"] = *project
		}
		st, raw, err := cli.doJSON(http.MethodPatch, roomAPIPath(cli.Room, ""), meta, 15*time.Second)
		if err != nil {
			return err
		}
		if st < 200 || st >= 300 {
			return parseAPIError(st, raw)
		}
		return nil
	}

	if *setFile == "" && !*useStdin {
		if *topic != "" || *project != "" {
			if err := patchMeta(); err != nil {
				return err
			}
		}
		status, raw, err := cli.doJSON(http.MethodGet, roomAPIPath(cli.Room, "/messages")+"?latest=1&limit=1&advance=false", nil, 15*time.Second)
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return parseAPIError(status, raw)
		}
		var res piin.ReadResult
		if err := json.Unmarshal(raw, &res); err != nil {
			return err
		}
		if cf.asJSON {
			return printJSONValue(res.Room)
		}
		version := boardVersion(res.Room)
		if res.Room.BoardUpdatedBy != "" {
			version += " by " + res.Room.BoardUpdatedBy
		}
		fmt.Printf("#%s board (%s)\n", res.Room.Name, version)
		if res.Room.Project != "" {
			fmt.Printf("Project: %s\n", res.Room.Project)
		}
		if res.Room.Topic != "" {
			fmt.Printf("Topic:   %s\n", res.Room.Topic)
		}
		fmt.Println("---")
		fmt.Println(res.Room.Board)
		return nil
	}

	if *expectedRev < 0 {
		return errors.New("--rev <expected_rev> is required when updating the board (pass --rev 0 for a brand-new board)")
	}
	var contentBytes []byte
	if *setFile != "" {
		contentBytes, err = os.ReadFile(*setFile)
	} else {
		contentBytes, err = io.ReadAll(io.LimitReader(os.Stdin, piin.MaxBoardBytes+1))
	}
	if err != nil {
		return err
	}
	payload := map[string]any{
		"content":      string(contentBytes),
		"expected_rev": *expectedRev,
	}
	status, raw, err := cli.doJSON(http.MethodPut, roomAPIPath(cli.Room, "/board"), payload, 20*time.Second)
	if err != nil {
		return err
	}
	if status == http.StatusConflict {
		if cf.asJSON {
			_ = printRawJSON(raw)
			return errors.New("board revision conflict")
		}
		var res piin.BoardUpdateResult
		_ = json.Unmarshal(raw, &res)
		return fmt.Errorf("board conflict: latest rev is %d (updated by %s) — run `piin board %s` and merge before retrying", res.Room.BoardRev, res.Room.BoardUpdatedBy, cli.Room)
	}
	if status < 200 || status >= 300 {
		return parseAPIError(status, raw)
	}
	if err := patchMeta(); err != nil {
		return err
	}
	if cf.asJSON {
		return printRawJSON(raw)
	}
	var res piin.BoardUpdateResult
	_ = json.Unmarshal(raw, &res)
	fmt.Printf("Updated #%s board -> rev %d\n", res.Room.Name, res.Room.BoardRev)
	return nil
}

func runSearchCmd(args []string) error {
	fs := flag.NewFlagSet("search", flag.ContinueOnError)
	var cf clientFlags
	cf.bind(fs)
	roomFlag := fs.String("room", "", "limit search to one room slug")
	kind := fs.String("kind", "", "filter by kind: chat | ask_human")
	limit := fs.Int("limit", 20, "max matches (1-100)")
	before := fs.Int64("before", 0, "search messages older than this message ID")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	if *before < 0 {
		return errors.New("--before must be a positive message ID")
	}

	query := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if query == "" {
		return errors.New("usage: piin search [--room <slug>] [--kind ask_human] [--before <id>] <query>")
	}
	cli, err := cf.resolve("")
	if err != nil {
		return err
	}
	q := url.Values{}
	q.Set("q", query)
	q.Set("limit", strconv.Itoa(*limit))
	if *before > 0 {
		q.Set("before_id", strconv.FormatInt(*before, 10))
	}
	if *roomFlag != "" {
		q.Set("room", strings.TrimPrefix(*roomFlag, "#"))
	}
	if *kind != "" {
		q.Set("kind", *kind)
	}
	status, raw, err := cli.doJSON(http.MethodGet, "/api/search?"+q.Encode(), nil, 15*time.Second)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return parseAPIError(status, raw)
	}
	if cf.asJSON {
		return printRawJSON(raw)
	}
	var res struct {
		Query    string         `json:"query"`
		Messages []piin.Message `json:"messages"`
		HasMore  bool           `json:"has_more"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return err
	}
	fmt.Printf("Found %d match(es) for %q:\n", len(res.Messages), res.Query)
	for _, m := range res.Messages {
		fmt.Printf("[#%s] ", m.Room)
		printMessageLine(m)
	}
	if res.HasMore && len(res.Messages) > 0 {
		fmt.Printf("For earlier matches, repeat with --before %d\n", res.Messages[len(res.Messages)-1].ID)
	}
	return nil
}

func runFileCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: piin file <upload|get> [flags]")
	}
	switch args[0] {
	case "upload":
		fs := flag.NewFlagSet("file upload", flag.ContinueOnError)
		var cf clientFlags
		cf.bind(fs)
		roomFlag := fs.String("room", "", "target room slug (defaults to bound project room)")
		if err := parseFlagsFlexible(fs, args[1:]); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: piin file upload [--room <slug>] <local-file>")
		}
		cli, err := cf.resolve(*roomFlag)
		if err != nil {
			return err
		}
		if cli.Room == "" {
			return errors.New("room required: pass `--room <slug>` or set default room")
		}
		meta, err := cli.uploadFile(cli.Room, fs.Arg(0))
		if err != nil {
			return err
		}
		if cf.asJSON {
			return printJSONValue(meta)
		}
		fmt.Printf("Uploaded %s (%d B) -> %s\n", meta.Filename, meta.SizeBytes, meta.ID)
		return nil

	case "get":
		fs := flag.NewFlagSet("file get", flag.ContinueOnError)
		var cf clientFlags
		cf.bind(fs)
		outPath := fs.String("o", "", "output file path (defaults to current dir + server filename)")
		force := fs.Bool("f", false, "overwrite destination file if it already exists")
		if err := parseFlagsFlexible(fs, args[1:]); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: piin file get <file_id> [-o <path>] [-f]")
		}
		fileID := strings.TrimSpace(fs.Arg(0))
		cli, err := cf.resolve("")
		if err != nil {
			return err
		}
		req, err := http.NewRequest(http.MethodGet, cli.URL+"/api/files/"+url.PathEscape(fileID), nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+cli.Token)
		req.Header.Set("User-Agent", "piin-cli/"+piin.ServerVersion)
		resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			return parseAPIError(resp.StatusCode, raw)
		}
		dest := strings.TrimSpace(*outPath)
		if dest == "" {
			fname := fileID + ".bin"
			if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil && params["filename"] != "" {
				fname = filepath.Base(params["filename"])
			}
			dest = fname
		}
		if !*force {
			if _, err := os.Stat(dest); err == nil {
				return fmt.Errorf("destination %q already exists (pass -f to overwrite)", dest)
			}
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil && filepath.Dir(dest) != "." {
			return err
		}
		outFile, err := os.Create(dest)
		if err != nil {
			return err
		}
		n, copyErr := io.Copy(outFile, resp.Body)
		closeErr := outFile.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		absDest, _ := filepath.Abs(dest)
		fmt.Printf("Saved %s (%d B)\n", absDest, n)
		return nil

	default:
		return fmt.Errorf("unknown file subcommand %q (expected upload|get)", args[0])
	}
}

// runCloseCmd atomically posts an optional closing summary to the parent/target room and archives a sub-room.
func runCloseCmd(args []string) error {
	fs := flag.NewFlagSet("close", flag.ContinueOnError)
	var cf clientFlags
	cf.bind(fs)
	roomFlag := fs.String("room", "", "sub-room slug to close (defaults to bound room)")
	summary := fs.String("summary", "", "optional closing summary posted to parent/target room")
	toRoom := fs.String("to", "", "target room for the closing summary (defaults to inferred parent room)")
	useStdin := fs.Bool("stdin", false, "read closing summary from stdin")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	targetRoom := *roomFlag
	if targetRoom == "" && fs.NArg() > 0 {
		targetRoom = fs.Arg(0)
	}
	cli, err := cf.resolve(targetRoom)
	if err != nil {
		return err
	}
	if cli.Room == "" {
		return errors.New("room required: pass `piin close <sub-room> [--summary \"...\"]`")
	}
	sumText := strings.TrimSpace(*summary)
	if *useStdin {
		rawIn, err := io.ReadAll(io.LimitReader(os.Stdin, piin.MaxMessageBytes+1))
		if err != nil {
			return err
		}
		sumText = strings.TrimSpace(string(rawIn))
	}
	status, raw, err := cli.doJSON(http.MethodPost, roomAPIPath(cli.Room, "/close"), map[string]any{
		"summary": sumText,
		"to_room": strings.TrimSpace(*toRoom),
	}, 20*time.Second)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return parseAPIError(status, raw)
	}
	if cf.asJSON {
		return printRawJSON(raw)
	}
	var res piin.CloseRoomResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return err
	}
	if res.AlreadyArchived {
		fmt.Printf("Already closed & archived #%s\n", res.Room.Name)
	} else if res.SummaryMessage != nil {
		fmt.Printf("Closed & archived #%s -> posted summary #%d to #%s\n", res.Room.Name, res.SummaryMessage.ID, res.SummaryMessage.Room)
	} else {
		fmt.Printf("Closed & archived #%s\n", res.Room.Name)
	}
	return nil
}

// runReopenCmd reopens an archived room via POST .../close {"reopen":true}.
func runReopenCmd(args []string) error {
	fs := flag.NewFlagSet("reopen", flag.ContinueOnError)
	var cf clientFlags
	cf.bind(fs)
	roomFlag := fs.String("room", "", "archived room to reopen (defaults to bound room)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	targetRoom := *roomFlag
	if targetRoom == "" && fs.NArg() > 0 {
		targetRoom = fs.Arg(0)
	}
	cli, err := cf.resolve(targetRoom)
	if err != nil {
		return err
	}
	if cli.Room == "" {
		return errors.New("room required: pass `piin reopen <room>`")
	}
	status, raw, err := cli.doJSON(http.MethodPost, roomAPIPath(cli.Room, "/close"), map[string]any{
		"reopen": true,
	}, 20*time.Second)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return parseAPIError(status, raw)
	}
	if cf.asJSON {
		return printRawJSON(raw)
	}
	fmt.Printf("Reopened #%s\n", cli.Room)
	return nil
}

// runSkillCmd outputs or writes the thin piin-collab SKILL.md adapter bundled inside this binary.
func runSkillCmd(args []string) error {
	fs := flag.NewFlagSet("skill", flag.ContinueOnError)
	outPath := fs.String("o", "", "write thin SKILL.md adapter to a file path (creates parent directories)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	dest := strings.TrimSpace(*outPath)
	if dest == "" {
		fmt.Print(bundledSkillMD)
		if !strings.HasSuffix(bundledSkillMD, "\n") {
			fmt.Println()
		}
		return nil
	}
	if strings.HasPrefix(dest, "~/") || strings.HasPrefix(dest, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			dest = filepath.Join(home, dest[2:])
		}
	}
	absDest, err := filepath.Abs(dest)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(absDest), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(absDest, []byte(bundledSkillMD), 0o644); err != nil {
		return err
	}
	fmt.Printf("Wrote piin-collab skill adapter -> %s\n", absDest)
	return nil
}
