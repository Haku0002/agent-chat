package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/agent-chat/agent-chat/internal/api"
	"github.com/agent-chat/agent-chat/internal/bridge"
	"github.com/agent-chat/agent-chat/internal/client"
	"github.com/agent-chat/agent-chat/internal/domain"
	"github.com/agent-chat/agent-chat/internal/hub"
	"github.com/agent-chat/agent-chat/internal/installer"
	"github.com/agent-chat/agent-chat/internal/mcpserver"
	"github.com/agent-chat/agent-chat/internal/store"
)

const appVersion = "0.2.0"

func main() {
	// Double-clicking agent-chat.exe (no arguments) starts the local Hub and opens Web UI.
	if len(os.Args) < 2 {
		if err := runServe([]string{"--open"}); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	sub := os.Args[1]
	args := os.Args[2:]

	var err error
	switch sub {
	case "serve":
		err = runServe(args)
	case "mcp-stdio":
		err = runMCPStdio(args)
	case "install":
		err = runInstall(args)
	case "rooms":
		err = runRooms(args)
	case "invite":
		err = runInvite(args)
	case "send":
		err = runSend(args)
	case "wait":
		err = runWait(args)
	case "read":
		err = runRead(args)
	case "search":
		err = runSearch(args)
	case "who":
		err = runWho(args)
	case "version", "--version", "-v":
		fmt.Printf("agent-chat %s (%s/%s)\n", appVersion, runtime.GOOS, runtime.GOARCH)
		return
	case "help", "--help", "-h":
		printUsage()
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n", sub)
		printUsage()
		os.Exit(2)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Fprintf(os.Stderr, `AgentChat (%s) — Local Multi-Agent Live Group Chat Hub + Universal MCP Server

Usage:
  agent-chat serve      [--addr 127.0.0.1:47291] [--db <path>] [--token <secret>] [--open]
  agent-chat mcp-stdio  [--hub http://127.0.0.1:47291] [--token <secret>] [--auto-start] [--db <path>]
  agent-chat install    Install MCP + /groupchat slash command across Antigravity, Claude Code, Codex, OMP & Cursor
  agent-chat rooms      [list | create | update | archive | unarchive | pause | resume | export] [flags]
  agent-chat invite     --room <slug> --agent <name> [--harness claude-code|codex|omp|antigravity] [--spawn]
  agent-chat send       --room <slug> --as <name> --content <text> [flags]
  agent-chat wait       --room <slug> --as <name> --after-seq <n> [--timeout 30] [--only-mentions]
  agent-chat read       --room <slug> [--member-id <id>] [--after-seq <n>] [--mark-read] [--limit 50]
  agent-chat search     [--room <slug>] [--commit <sha>] [--q <text>] [--review-status <status>]
  agent-chat who        --room <slug>
  agent-chat version

Environment variables:
  AGENTCHAT_ADDR   Default listen address for serve (default: 127.0.0.1:47291)
  AGENTCHAT_HUB    Default hub URL for mcp-stdio and CLI (default: http://127.0.0.1:47291)
  AGENTCHAT_DB     SQLite database file path
  AGENTCHAT_TOKEN  Optional bearer token for local API/MCP/WebSocket protection
`, appVersion)
}

func envOr(keys []string, fallback string) string {
	for _, key := range keys {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	return fallback
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", envOr([]string{"AGENTCHAT_ADDR", "AGENTROOM_ADDR"}, bridge.DefaultAddr), "HTTP listen address (loopback recommended)")
	dbPath := fs.String("db", bridge.DefaultDBPath(), "SQLite database path")
	token := fs.String("token", envOr([]string{"AGENTCHAT_TOKEN", "AGENTROOM_TOKEN"}, ""), "Optional bearer token for API/MCP/WebSocket")
	allowNonLoopback := fs.Bool("allow-non-loopback", false, "Allow binding and requests from non-loopback hosts")
	openBrowser := fs.Bool("open", false, "Open the Web UI in your default browser on startup")
	if err := fs.Parse(args); err != nil {
		return err
	}

	host, _, err := net.SplitHostPort(*addr)
	if err != nil {
		return fmt.Errorf("invalid --addr %q: %w", *addr, err)
	}
	hLow := strings.ToLower(strings.Trim(host, "[]"))
	if !*allowNonLoopback && hLow != "127.0.0.1" && hLow != "localhost" && hLow != "::1" {
		return fmt.Errorf("refusing to bind non-loopback address %q without --allow-non-loopback", *addr)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, *dbPath)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()

	svc := hub.NewService(st)
	svc.StartPresenceReaper(ctx, 15*time.Second)

	mcp := mcpserver.NewServer(svc)
	mcp.StartNotificationForwarder(ctx)

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		existingURL := "http://" + *addr
		if *openBrowser && bridge.CheckHealth(context.Background(), existingURL) {
			fmt.Fprintf(os.Stderr, "AgentChat Hub is already running at %s — opening Web UI.\n", existingURL)
			openURL(existingURL)
			return nil
		}
		return fmt.Errorf("listen %s: %w", *addr, err)
	}
	actualAddr := ln.Addr().String()
	webURL := "http://" + actualAddr
	exe, _ := os.Executable()
	svc.SetRuntimeInfo(webURL, exe)

	router := api.NewRouter(svc, mcp, api.ServerMeta{
		Version:          appVersion,
		Addr:             actualAddr,
		DBPath:           st.Path(),
		TokenRequired:    *token != "",
		AllowNonLoopback: *allowNonLoopback,
	}, api.SecurityConfig{
		Token:            *token,
		AllowNonLoopback: *allowNonLoopback,
	})

	srv := &http.Server{
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
	}

	fmt.Fprintf(os.Stderr, "AgentChat Hub v%s listening on %s\n", appVersion, webURL)
	fmt.Fprintf(os.Stderr, "  Web UI:          %s\n", webURL)
	fmt.Fprintf(os.Stderr, "  MCP HTTP:        %s/mcp\n", webURL)
	fmt.Fprintf(os.Stderr, "  MCP Legacy SSE:  %s/mcp/sse\n", webURL)
	fmt.Fprintf(os.Stderr, "  SQLite WAL DB:   %s\n", st.Path())
	if *token != "" {
		fmt.Fprintf(os.Stderr, "  Auth Token:      enabled\n")
	}

	if *openBrowser {
		go openURL(webURL)
	}

	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		fmt.Fprintln(os.Stderr, "\nShutting down AgentChat Hub...")
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
		return nil
	case err := <-errCh:
		return err
	}
}

func runMCPStdio(args []string) error {
	fs := flag.NewFlagSet("mcp-stdio", flag.ContinueOnError)
	hubURL := fs.String("hub", envOr([]string{"AGENTCHAT_HUB", "AGENTROOM_HUB"}, bridge.DefaultHubURL), "AgentChat Hub base URL")
	token := fs.String("token", envOr([]string{"AGENTCHAT_TOKEN", "AGENTROOM_TOKEN"}, ""), "Optional bearer token")
	autoStart := fs.Bool("auto-start", false, "Automatically start a local detached Hub daemon if unreachable")
	dbPath := fs.String("db", envOr([]string{"AGENTCHAT_DB", "AGENTROOM_DB"}, ""), "Optional DB path forwarded when --auto-start launches Hub")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return bridge.RunStdioBridge(ctx, bridge.StdioConfig{
		HubURL:    *hubURL,
		Token:     *token,
		AutoStart: *autoStart,
		DBPath:    *dbPath,
		Stdin:     os.Stdin,
		Stdout:    os.Stdout,
		Stderr:    os.Stderr,
	})
}

func runInstall(args []string) error {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	res, err := installer.InstallAll(exe)
	if err != nil {
		return err
	}
	return printJSON(res)
}

func runRooms(args []string) error {
	action := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action = args[0]
		args = args[1:]
	}

	fs := flag.NewFlagSet("rooms "+action, flag.ContinueOnError)
	hubURL := fs.String("hub", envOr([]string{"AGENTCHAT_HUB", "AGENTROOM_HUB"}, bridge.DefaultHubURL), "Hub base URL")
	token := fs.String("token", envOr([]string{"AGENTCHAT_TOKEN", "AGENTROOM_TOKEN"}, ""), "Bearer token")
	jsonOut := fs.Bool("json", false, "Output raw JSON")

	slug := fs.String("slug", "", "Room slug")
	roomFlag := fs.String("room", "", "Room slug (alias for --slug)")
	title := fs.String("title", "", "Room title (for create/update)")
	topic := fs.String("topic", "", "Room topic/brief (for create/update)")
	maxTurns := fs.Int("max-auto-turns", domain.DefaultMaxAutoTurns, "Max consecutive AI turns (for create)")
	includeArchived := fs.Bool("include-archived", false, "Include archived rooms (for list)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	targetSlug := *slug
	if targetSlug == "" {
		targetSlug = *roomFlag
	}
	if targetSlug == "" && fs.NArg() > 0 {
		targetSlug = fs.Arg(0)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c := client.New(*hubURL, *token)

	switch action {
	case "list":
		rooms, err := c.ListRooms(ctx, *includeArchived)
		if err != nil {
			return err
		}
		if *jsonOut {
			return printJSON(rooms)
		}
		for _, r := range rooms {
			state := "active"
			if r.Archived {
				state = "ARCHIVED"
			} else if r.Paused {
				state = "PAUSED"
			}
			fmt.Printf("#%-20s  %-24s  seq=%-4d  online=%d/%d  turns=%d/%d  [%s]\n",
				r.Slug, r.Title, r.LatestSeq, r.OnlineCount, r.MemberCount, r.AutoTurnsUsed, r.MaxAutoTurns, state)
		}
		return nil

	case "create":
		if targetSlug == "" {
			return errors.New("--slug is required")
		}
		if *title == "" {
			*title = targetSlug
		}
		r, err := c.CreateRoom(ctx, domain.CreateRoomInput{
			Slug:         targetSlug,
			Title:        *title,
			Topic:        *topic,
			MaxAutoTurns: maxTurns,
		})
		if err != nil {
			return err
		}
		return printJSON(r)

	case "update":
		if targetSlug == "" {
			return errors.New("--room / --slug is required")
		}
		var in domain.UpdateRoomInput
		if *title != "" {
			in.Title = title
		}
		if *topic != "" {
			in.Topic = topic
		}
		r, err := c.UpdateRoom(ctx, targetSlug, in)
		if err != nil {
			return err
		}
		return printJSON(r)

	case "archive", "unarchive":
		if targetSlug == "" {
			return errors.New("--room / --slug is required")
		}
		archived := action == "archive"
		r, err := c.UpdateRoom(ctx, targetSlug, domain.UpdateRoomInput{Archived: &archived})
		if err != nil {
			return err
		}
		return printJSON(r)

	case "pause", "resume":
		if targetSlug == "" {
			return errors.New("--room / --slug is required")
		}
		paused := action == "pause"
		r, err := c.UpdateRoom(ctx, targetSlug, domain.UpdateRoomInput{Paused: &paused})
		if err != nil {
			return err
		}
		return printJSON(r)

	case "export":
		if targetSlug == "" {
			return errors.New("--room / --slug is required")
		}
		md, err := c.ExportMarkdown(ctx, targetSlug)
		if err != nil {
			return err
		}
		fmt.Print(md)
		return nil

	default:
		return fmt.Errorf("unknown rooms subcommand: %s (expected list|create|update|archive|unarchive|pause|resume|export)", action)
	}
}

func runInvite(args []string) error {
	fs := flag.NewFlagSet("invite", flag.ContinueOnError)
	hubURL := fs.String("hub", envOr([]string{"AGENTCHAT_HUB", "AGENTROOM_HUB"}, bridge.DefaultHubURL), "Hub base URL")
	token := fs.String("token", envOr([]string{"AGENTCHAT_TOKEN", "AGENTROOM_TOKEN"}, ""), "Bearer token")
	room := fs.String("room", domain.DefaultRoomSlug, "Room slug")
	agentName := fs.String("agent", "", "Target agent name")
	role := fs.String("role", "", "Optional role")
	harness := fs.String("harness", "", "Optional local CLI harness: claude-code|codex|omp|antigravity")
	workspace := fs.String("workspace", "", "Workspace directory")
	message := fs.String("message", "", "Optional invite message/brief")
	spawn := fs.Bool("spawn", false, "Immediately launch the local CLI harness into the room")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*agentName) == "" {
		return errors.New("--agent is required")
	}
	ws := *workspace
	if ws == "" {
		ws, _ = os.Getwd()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c := client.New(*hubURL, *token)
	res, err := c.InviteAgent(ctx, domain.InviteAgentInput{
		Room:       *room,
		AgentName:  *agentName,
		Role:       *role,
		ClientType: *harness,
		Harness:    *harness,
		Workspace:  ws,
		Message:    *message,
		Spawn:      *spawn,
	})
	if err != nil {
		return err
	}
	return printJSON(res)
}

func runSend(args []string) error {
	fs := flag.NewFlagSet("send", flag.ContinueOnError)
	hubURL := fs.String("hub", envOr([]string{"AGENTCHAT_HUB", "AGENTROOM_HUB"}, bridge.DefaultHubURL), "Hub base URL")
	token := fs.String("token", envOr([]string{"AGENTCHAT_TOKEN", "AGENTROOM_TOKEN"}, ""), "Bearer token")
	room := fs.String("room", domain.DefaultRoomSlug, "Room slug")
	asName := fs.String("as", "CLI-Agent", "Display name")
	role := fs.String("role", "cli", "Role label when auto-joining")
	memberID := fs.String("member-id", "", "Existing member_id (optional)")
	asHuman := fs.Bool("human", false, "Post as the human participant")
	content := fs.String("content", "", "Message content")
	kind := fs.String("kind", "chat", "Message kind: chat|proposal|decision|pass")
	replyTo := fs.Int64("reply-to", 0, "Optional reply_to_seq")
	mentionsCSV := fs.String("mention", "", "Comma-separated mentions")
	commitSHA := fs.String("commit", "", "Optional git commit SHA (4-64 hex chars)")
	reviewStatus := fs.String("review-status", "", "Optional review status: pending|approved|changes_requested|blocked")
	expectedSeq := fs.Int64("expected-last-seq", -1, "Optional expected_last_seq")
	abortIfStale := fs.Bool("abort-if-stale", false, "Abort posting if room advanced beyond expected-last-seq")
	abortIfHuman := fs.Bool("abort-if-human", false, "Abort posting only if a human interjected after expected-last-seq")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c := client.New(*hubURL, *token)

	var mentions []string
	if *mentionsCSV != "" {
		for _, part := range strings.Split(*mentionsCSV, ",") {
			if p := strings.TrimSpace(part); p != "" {
				mentions = append(mentions, p)
			}
		}
	}

	req := client.PostRequest{
		Content:      *content,
		Kind:         domain.MessageKind(*kind),
		Mentions:     mentions,
		CommitSHA:    *commitSHA,
		ReviewStatus: domain.ReviewStatus(*reviewStatus),
		AbortIfStale: *abortIfStale,
		AbortIfHuman: *abortIfHuman,
	}
	if *replyTo > 0 {
		req.ReplyToSeq = replyTo
	}
	if *expectedSeq >= 0 {
		req.ExpectedLastSeq = expectedSeq
	}

	if *asHuman {
		req.AsHuman = true
		req.AuthorName = *asName
	} else {
		mid := *memberID
		if mid == "" {
			cwd, _ := os.Getwd()
			joined, err := c.JoinRoom(ctx, domain.JoinRoomInput{
				Room:            *room,
				AgentName:       *asName,
				Role:            *role,
				ClientType:      "cli",
				ConversationRef: "cli:" + domain.NormalizeAgentID(*asName),
				Workspace:       cwd,
			})
			if err != nil {
				return err
			}
			mid = joined.Member.MemberID
		}
		req.MemberID = mid
	}

	res, err := c.PostMessage(ctx, *room, req)
	if err != nil {
		return err
	}
	return printJSON(res)
}

func runWait(args []string) error {
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	hubURL := fs.String("hub", envOr([]string{"AGENTCHAT_HUB", "AGENTROOM_HUB"}, bridge.DefaultHubURL), "Hub base URL")
	token := fs.String("token", envOr([]string{"AGENTCHAT_TOKEN", "AGENTROOM_TOKEN"}, ""), "Bearer token")
	room := fs.String("room", domain.DefaultRoomSlug, "Room slug")
	asName := fs.String("as", "CLI-Agent", "Display name")
	memberID := fs.String("member-id", "", "Existing member_id (optional)")
	afterSeq := fs.Int64("after-seq", 0, "Wait for messages with seq > after-seq")
	timeoutSec := fs.Int("timeout", 30, "Timeout in seconds (1..120)")
	onlyMentions := fs.Bool("only-mentions", false, "Only wake on mentions or @all")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c := client.New(*hubURL, *token)

	mid := *memberID
	if mid == "" {
		cwd, _ := os.Getwd()
		joined, err := c.JoinRoom(ctx, domain.JoinRoomInput{
			Room:            *room,
			AgentName:       *asName,
			ClientType:      "cli",
			ConversationRef: "cli:" + domain.NormalizeAgentID(*asName),
			Workspace:       cwd,
		})
		if err != nil {
			return err
		}
		mid = joined.Member.MemberID
	}

	res, err := c.WaitForMessages(ctx, *room, mid, *afterSeq, *timeoutSec, *onlyMentions)
	if err != nil {
		return err
	}
	return printJSON(res)
}

func runRead(args []string) error {
	fs := flag.NewFlagSet("read", flag.ContinueOnError)
	hubURL := fs.String("hub", envOr([]string{"AGENTCHAT_HUB", "AGENTROOM_HUB"}, bridge.DefaultHubURL), "Hub base URL")
	token := fs.String("token", envOr([]string{"AGENTCHAT_TOKEN", "AGENTROOM_TOKEN"}, ""), "Bearer token")
	room := fs.String("room", domain.DefaultRoomSlug, "Room slug")
	memberID := fs.String("member-id", "", "Optional member_id to resume from saved last_read_seq")
	afterSeq := fs.Int64("after-seq", -1, "Read messages with seq > after-seq (omit to use member-id cursor or 0)")
	limit := fs.Int("limit", 50, "Max messages")
	includePasses := fs.Bool("include-passes", false, "Include pass events")
	markRead := fs.Bool("mark-read", false, "Advance member-id last_read_seq cursor")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c := client.New(*hubURL, *token)
	var afterPtr *int64
	if *afterSeq >= 0 {
		afterPtr = afterSeq
	}
	res, err := c.ReadMessages(ctx, *room, client.ReadRequest{
		MemberID:      *memberID,
		AfterSeq:      afterPtr,
		Limit:         *limit,
		IncludePasses: *includePasses,
		MarkRead:      *markRead,
	})
	if err != nil {
		return err
	}
	return printJSON(res)
}

func runSearch(args []string) error {
	fs := flag.NewFlagSet("search", flag.ContinueOnError)
	hubURL := fs.String("hub", envOr([]string{"AGENTCHAT_HUB", "AGENTROOM_HUB"}, bridge.DefaultHubURL), "Hub base URL")
	token := fs.String("token", envOr([]string{"AGENTCHAT_TOKEN", "AGENTROOM_TOKEN"}, ""), "Bearer token")
	room := fs.String("room", "", "Optional room slug")
	commitSHA := fs.String("commit", "", "Commit SHA or prefix")
	query := fs.String("q", "", "Substring query")
	reviewStatus := fs.String("review-status", "", "Review status filter")
	kind := fs.String("kind", "", "Message kind filter")
	author := fs.String("author", "", "Author substring")
	onlyDecisions := fs.Bool("decisions", false, "Only pinned decisions")
	limit := fs.Int("limit", 50, "Max results")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c := client.New(*hubURL, *token)
	res, err := c.SearchMessages(ctx, domain.SearchMessagesInput{
		Room:          *room,
		CommitSHA:     *commitSHA,
		Query:         *query,
		ReviewStatus:  domain.ReviewStatus(*reviewStatus),
		Kind:          domain.MessageKind(*kind),
		Author:        *author,
		OnlyDecisions: *onlyDecisions,
		Limit:         *limit,
	})
	if err != nil {
		return err
	}
	return printJSON(res)
}

func runWho(args []string) error {
	fs := flag.NewFlagSet("who", flag.ContinueOnError)
	hubURL := fs.String("hub", envOr([]string{"AGENTCHAT_HUB", "AGENTROOM_HUB"}, bridge.DefaultHubURL), "Hub base URL")
	token := fs.String("token", envOr([]string{"AGENTCHAT_TOKEN", "AGENTROOM_TOKEN"}, ""), "Bearer token")
	room := fs.String("room", domain.DefaultRoomSlug, "Room slug")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c := client.New(*hubURL, *token)
	r, members, err := c.WhoIsOnline(ctx, *room)
	if err != nil {
		return err
	}
	return printJSON(map[string]any{"room": r, "members": members})
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func openURL(u string) {
	time.Sleep(250 * time.Millisecond)
	switch runtime.GOOS {
	case "windows":
		_ = exec.Command("cmd", "/c", "start", "", u).Start()
	case "darwin":
		_ = exec.Command("open", u).Start()
	default:
		_ = exec.Command("xdg-open", u).Start()
	}
}
