package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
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
	case "join":
		err = runJoin(args)
	case "wake":
		err = runWake(args)
	case "set-status":
		err = runSetStatus(args)
	case "invite":
		err = runInvite(args)
	case "send":
		err = runSend(args)
	case "ask":
		err = runAsk(args)
	case "wait":
		err = runWait(args)
	case "listen":
		err = runListen(args)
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
  agent-chat join       [--room <slug>] [--join-code <code>] --as <name> [--role <role>] [--workspace <dir>] [--auto-wake] [--force]
  agent-chat wake       --room <slug> --member-id <id> [--reason <text>] [--force]
  agent-chat set-status --room <slug> --member-id <id> --status online|listening|thinking|working|idle|offline
  agent-chat invite     --room <slug> --agent <name> [--harness claude-code|codex|omp|antigravity] [--spawn]
  agent-chat send       --room <slug> --as <name> [--content <text>] [--attach <path> ...] [flags]
  agent-chat ask        --room <slug> --as <name> --question <text> --option <label[::desc]> ... [--wait] [--timeout 60] | --list
  agent-chat wait       --room <slug> --as <name> --after-seq <n> [--timeout 30] [--only-mentions] [--only-wake] [--until-wake] [--follow] [--format json|jsonl|text]
  agent-chat listen     [--room general] [--as CLI-Listener] [--role listener] [--after-seq -1] [--timeout 30] [--only-mentions] [--only-wake] [--format jsonl|text] [--mark-read]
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
	workspace := fs.String("workspace", "", "Bound project workspace path (for create/update) or caller workspace to match (for list)")
	clearWorkspace := fs.Bool("clear-workspace", false, "Clear bound workspace path (for update)")
	regenJoinCode := fs.Bool("regenerate-join-code", false, "Regenerate short room join_code (for update)")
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
		res, err := c.ListRoomsWithMatch(ctx, *includeArchived, *workspace)
		if err != nil {
			return err
		}
		if *jsonOut {
			return printJSON(res)
		}
		for _, r := range res.Rooms {
			state := "active"
			if r.Archived {
				state = "ARCHIVED"
			} else if r.Paused {
				state = "PAUSED"
			}
			mark := " "
			if res.RecommendedRoom != "" && res.RecommendedRoom == r.Slug {
				mark = "*"
			}
			wsInfo := ""
			if r.Workspace != "" {
				wsInfo = "  ws=" + r.Workspace
			} else if len(r.Workspaces) > 0 {
				wsInfo = "  ws=" + strings.Join(r.Workspaces, ",")
			}
			fmt.Printf("%s #%-18s  %-22s  code=%-6s  seq=%-4d  online=%d/%d  [%s]%s\n",
				mark, r.Slug, r.Title, r.JoinCode, r.LatestSeq, r.OnlineCount, r.MemberCount, state, wsInfo)
		}
		if res.RecommendedRoom != "" {
			fmt.Printf("\nRecommended for workspace: #%s (%s)\n", res.RecommendedRoom, res.MatchReason)
		} else if res.Ambiguous && strings.TrimSpace(*workspace) != "" {
			fmt.Printf("\nAmbiguous: no single room matched %q; specify --room or --join-code explicitly.\n", *workspace)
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
			Workspace:    *workspace,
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
		if *clearWorkspace {
			empty := ""
			in.Workspace = &empty
		} else if *workspace != "" {
			in.Workspace = workspace
		}
		if *regenJoinCode {
			in.RegenerateJoinCode = true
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

func runJoin(args []string) error {
	fs := flag.NewFlagSet("join", flag.ContinueOnError)
	hubURL := fs.String("hub", envOr([]string{"AGENTCHAT_HUB", "AGENTROOM_HUB"}, bridge.DefaultHubURL), "Hub base URL")
	token := fs.String("token", envOr([]string{"AGENTCHAT_TOKEN", "AGENTROOM_TOKEN"}, ""), "Bearer token")
	room := fs.String("room", "", "Target room slug (optional when --join-code is provided)")
	joinCode := fs.String("join-code", "", "Short room join code (e.g. K7M2P9)")
	codeAlias := fs.String("code", "", "Alias for --join-code")
	asName := fs.String("as", "", "Agent display name")
	role := fs.String("role", "", "Optional role label")
	clientType := fs.String("client-type", "cli", "Client platform")
	convRef := fs.String("conversation-ref", "", "Optional conversation ID / session tag")
	memberID := fs.String("member-id", "", "Optional existing or pre-invited member_id")
	workspace := fs.String("workspace", "", "Workspace directory (defaults to current working directory)")
	autoWake := fs.Bool("auto-wake", false, "Enable Hub post-turn session auto-resume (codex/claude-code/antigravity with real --conversation-ref)")
	force := fs.Bool("force", false, "Bypass workspace mismatch guard")
	contextLimit := fs.Int("context-limit", 20, "Recent messages to return (1-100)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*asName) == "" {
		return errors.New("--as is required")
	}
	code := strings.TrimSpace(*joinCode)
	if code == "" {
		code = strings.TrimSpace(*codeAlias)
	}
	if strings.TrimSpace(*room) == "" && code == "" {
		return errors.New("--room or --join-code is required")
	}
	ws := strings.TrimSpace(*workspace)
	if ws == "" {
		ws, _ = os.Getwd()
	}
	ref := strings.TrimSpace(*convRef)
	if ref == "" {
		ref = "cli:" + domain.NormalizeAgentID(*asName)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c := client.New(*hubURL, *token)
	res, err := c.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            strings.TrimSpace(*room),
		JoinCode:        code,
		Force:           *force,
		AgentName:       *asName,
		Role:            *role,
		ClientType:      *clientType,
		ConversationRef: ref,
		Workspace:       ws,
		MemberID:        *memberID,
		AutoWake:        *autoWake,
		ContextLimit:    *contextLimit,
	})
	if err != nil {
		return err
	}
	return printJSON(res)
}

func runWake(args []string) error {
	fs := flag.NewFlagSet("wake", flag.ContinueOnError)
	hubURL := fs.String("hub", envOr([]string{"AGENTCHAT_HUB", "AGENTROOM_HUB"}, bridge.DefaultHubURL), "Hub base URL")
	token := fs.String("token", envOr([]string{"AGENTCHAT_TOKEN", "AGENTROOM_TOKEN"}, ""), "Bearer token")
	room := fs.String("room", "", "Room slug")
	memberID := fs.String("member-id", "", "Target AI member_id")
	reason := fs.String("reason", "", "Optional wake reason included in the resume prompt")
	force := fs.Bool("force", false, "Bypass cooldown/active-status check")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*room) == "" || strings.TrimSpace(*memberID) == "" {
		return errors.New("--room and --member-id are required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c := client.New(*hubURL, *token)
	res, err := c.WakeMember(ctx, domain.WakeMemberInput{
		Room:     strings.TrimSpace(*room),
		MemberID: strings.TrimSpace(*memberID),
		Reason:   strings.TrimSpace(*reason),
		Force:    *force,
	})
	if err != nil {
		return err
	}
	return printJSON(res)
}

func runSetStatus(args []string) error {
	fs := flag.NewFlagSet("set-status", flag.ContinueOnError)
	hubURL := fs.String("hub", envOr([]string{"AGENTCHAT_HUB", "AGENTROOM_HUB"}, bridge.DefaultHubURL), "Hub base URL")
	token := fs.String("token", envOr([]string{"AGENTCHAT_TOKEN", "AGENTROOM_TOKEN"}, ""), "Bearer token")
	room := fs.String("room", domain.DefaultRoomSlug, "Room slug")
	memberID := fs.String("member-id", "", "Target AI member_id")
	status := fs.String("status", "", "Status: online|listening|thinking|working|idle|offline")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*memberID) == "" || strings.TrimSpace(*status) == "" {
		return errors.New("--member-id and --status are required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c := client.New(*hubURL, *token)
	m, err := c.SetStatus(ctx, strings.TrimSpace(*room), strings.TrimSpace(*memberID), domain.MemberStatus(strings.TrimSpace(strings.ToLower(*status))))
	if err != nil {
		return err
	}
	return printJSON(map[string]any{"member": m})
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

type multiStringFlag []string

func (m *multiStringFlag) String() string { return strings.Join(*m, ",") }
func (m *multiStringFlag) Set(val string) error {
	if v := strings.TrimSpace(val); v != "" {
		*m = append(*m, v)
	}
	return nil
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
	var attachPaths multiStringFlag
	fs.Var(&attachPaths, "attach", "Local file path to upload and attach (repeatable)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	c := client.New(*hubURL, *token)

	var attachmentIDs []string
	for _, fp := range attachPaths {
		att, err := c.UploadAttachment(ctx, *room, fp)
		if err != nil {
			return err
		}
		attachmentIDs = append(attachmentIDs, att.ID)
	}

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
		CommitSHA:     *commitSHA,
		ReviewStatus:  domain.ReviewStatus(*reviewStatus),
		AttachmentIDs: attachmentIDs,
		AbortIfStale:  *abortIfStale,
		AbortIfHuman:  *abortIfHuman,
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

func runAsk(args []string) error {
	fs := flag.NewFlagSet("ask", flag.ContinueOnError)
	hubURL := fs.String("hub", envOr([]string{"AGENTCHAT_HUB", "AGENTROOM_HUB"}, bridge.DefaultHubURL), "Hub base URL")
	token := fs.String("token", envOr([]string{"AGENTCHAT_TOKEN", "AGENTROOM_TOKEN"}, ""), "Bearer token")
	room := fs.String("room", domain.DefaultRoomSlug, "Room slug")
	asName := fs.String("as", "CLI-Agent", "Display name")
	memberID := fs.String("member-id", "", "Existing member_id (optional)")
	title := fs.String("title", "", "Questionnaire headline (defaults to first question prompt)")
	description := fs.String("description", "", "Optional context shown above questions")
	questionPrompt := fs.String("question", "", "Single question prompt (for quick CLI usage)")
	var rawOptions multiStringFlag
	fs.Var(&rawOptions, "option", "Selectable option as 'Label' or 'Label::Description' (repeatable)")
	multi := fs.Bool("multi", false, "Allow selecting multiple options")
	noCustom := fs.Bool("no-custom", false, "Disable the custom free-text 'Other' box")
	spec := fs.String("spec", "", "Multi-question JSON spec (inline JSON or @path/to/file.json)")
	wait := fs.Bool("wait", false, "Wait up to --timeout seconds for the human to submit an answer")
	timeoutSec := fs.Int("timeout", domain.DefaultAskTimeoutSec, "Wait timeout in seconds when --wait is set (5..300)")
	listOnly := fs.Bool("list", false, "List questionnaires in the room instead of creating one")
	statusFilter := fs.String("status", "open", "Status filter for --list: open|answered|cancelled|all")
	if err := fs.Parse(args); err != nil {
		return err
	}

	c := client.New(*hubURL, *token)
	if *listOnly {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		items, err := c.ListQuestions(ctx, *room, *statusFilter, 50)
		if err != nil {
			return err
		}
		return printJSON(map[string]any{"questions": items})
	}

	var in domain.AskUserInput
	if strings.TrimSpace(*spec) != "" {
		raw := strings.TrimSpace(*spec)
		if strings.HasPrefix(raw, "@") {
			b, err := os.ReadFile(strings.TrimPrefix(raw, "@"))
			if err != nil {
				return fmt.Errorf("read --spec file: %w", err)
			}
			raw = string(b)
		}
		if err := json.Unmarshal([]byte(raw), &in); err != nil {
			return fmt.Errorf("parse --spec JSON: %w", err)
		}
	}
	if strings.TrimSpace(*questionPrompt) != "" {
		opts := make([]domain.QuestionOption, 0, len(rawOptions))
		for _, entry := range rawOptions {
			label, desc, _ := strings.Cut(entry, "::")
			opts = append(opts, domain.QuestionOption{
				Label:       strings.TrimSpace(label),
				Description: strings.TrimSpace(desc),
			})
		}
		allowCustom := !*noCustom
		in.Questions = append(in.Questions, domain.QuestionItemInput{
			Prompt:      strings.TrimSpace(*questionPrompt),
			Options:     opts,
			MultiSelect: *multi,
			AllowCustom: &allowCustom,
		})
	}
	if len(in.Questions) == 0 {
		return fmt.Errorf("provide --question (with --option) or --spec JSON")
	}
	if strings.TrimSpace(*title) != "" {
		in.Title = strings.TrimSpace(*title)
	}
	if strings.TrimSpace(*description) != "" {
		in.Description = strings.TrimSpace(*description)
	}
	in.Room = *room
	in.Wait = *wait
	in.TimeoutSec = *timeoutSec

	reqTimeout := 20 * time.Second
	if in.Wait {
		reqTimeout = time.Duration(domain.ClampAskTimeout(in.TimeoutSec)+15) * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), reqTimeout)
	defer cancel()

	mid := strings.TrimSpace(*memberID)
	if mid == "" {
		cwd, _ := os.Getwd()
		joined, err := c.JoinRoom(ctx, domain.JoinRoomInput{
			Room:            *room,
			AgentName:       *asName,
			Role:            "cli",
			ClientType:      "cli",
			ConversationRef: "cli:" + domain.NormalizeAgentID(*asName),
			Workspace:       cwd,
		})
		if err != nil {
			return err
		}
		mid = joined.Member.MemberID
	}
	in.MemberID = mid

	res, err := c.AskUser(ctx, *room, in)
	if err != nil {
		return err
	}
	return printJSON(res)
}

type streamOptions struct {
	HubURL       string
	Token        string
	Room         string
	AsName       string
	Role         string
	MemberID     string
	AfterSeq     int64
	TimeoutSec   int
	OnlyMentions bool
	OnlyWake     bool
	UntilWake    bool
	Follow       bool
	Format       string
	MarkRead     bool
	Stdout       io.Writer
	Stderr       io.Writer
}

func addStreamFlags(fs *flag.FlagSet, opts *streamOptions, defaultAs, defaultRole string, defaultAfterSeq int64, defaultFormat string) {
	fs.StringVar(&opts.HubURL, "hub", envOr([]string{"AGENTCHAT_HUB", "AGENTROOM_HUB"}, bridge.DefaultHubURL), "Hub base URL")
	fs.StringVar(&opts.Token, "token", envOr([]string{"AGENTCHAT_TOKEN", "AGENTROOM_TOKEN"}, ""), "Bearer token")
	fs.StringVar(&opts.Room, "room", domain.DefaultRoomSlug, "Room slug")
	fs.StringVar(&opts.AsName, "as", defaultAs, "Display name")
	fs.StringVar(&opts.Role, "role", defaultRole, "Role label when auto-joining")
	fs.StringVar(&opts.MemberID, "member-id", "", "Existing member_id (optional)")
	fs.Int64Var(&opts.AfterSeq, "after-seq", defaultAfterSeq, "Wait for messages with seq > after-seq (-1 uses current latest/cursor)")
	fs.IntVar(&opts.TimeoutSec, "timeout", domain.DefaultWaitTimeoutSec, "Per-poll timeout in seconds (1..120)")
	fs.BoolVar(&opts.OnlyMentions, "only-mentions", false, "Only wake on mentions or @all")
	fs.BoolVar(&opts.OnlyWake, "only-wake", false, "Only output messages with mentions_me, mentions_all, or from_human")
	fs.StringVar(&opts.Format, "format", defaultFormat, "Output format")
}

func runWait(args []string) error {
	var opts streamOptions
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	addStreamFlags(fs, &opts, "CLI-Agent", "cli", 0, "")
	fs.BoolVar(&opts.Follow, "follow", false, "Keep streaming messages continuously across polls and Hub restarts")
	fs.BoolVar(&opts.UntilWake, "until-wake", false, "Keep waiting across idle polls and Hub restarts until a matching message or room event arrives, then exit 0")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if opts.Format == "" {
		if opts.Follow {
			opts.Format = "jsonl"
		} else {
			opts.Format = "json"
		}
	}
	switch opts.Format {
	case "json", "jsonl", "text":
	default:
		return fmt.Errorf("invalid --format %q (expected json, jsonl, or text)", opts.Format)
	}
	if opts.Follow && opts.Format == "json" {
		opts.Format = "jsonl"
	}
	opts.Stdout = os.Stdout
	opts.Stderr = os.Stderr

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runWaitStream(ctx, opts)
}

func runListen(args []string) error {
	var opts streamOptions
	opts.Follow = true
	fs := flag.NewFlagSet("listen", flag.ContinueOnError)
	addStreamFlags(fs, &opts, "CLI-Listener", "listener", -1, "jsonl")
	fs.BoolVar(&opts.MarkRead, "mark-read", false, "Advance member last_read_seq as messages arrive")
	if err := fs.Parse(args); err != nil {
		return err
	}
	switch opts.Format {
	case "jsonl", "text":
	default:
		return fmt.Errorf("invalid --format %q (expected jsonl or text)", opts.Format)
	}
	opts.Stdout = os.Stdout
	opts.Stderr = os.Stderr

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runWaitStream(ctx, opts)
}

var textLineReplacer = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ")

type streamLine struct {
	domain.Message
	MentionsMe  bool `json:"mentions_me"`
	MentionsAll bool `json:"mentions_all"`
	FromHuman   bool `json:"from_human"`
}

func classifyStreamMessage(msg domain.Message, memberID, asName string) streamLine {
	var mentionsMe, mentionsAll bool
	normAs := domain.NormalizeAgentID(asName)
	for _, target := range msg.Mentions {
		if target == "all" {
			mentionsAll = true
		}
		if memberID != "" && target == memberID {
			mentionsMe = true
		} else if asName != "" && strings.EqualFold(target, asName) {
			mentionsMe = true
		} else if normAs != "" && strings.EqualFold(target, normAs) {
			mentionsMe = true
		}
	}
	if !mentionsMe && asName != "" {
		for _, tok := range domain.ExtractMentionTokens(msg.Content) {
			if strings.EqualFold(tok, asName) || (normAs != "" && strings.EqualFold(tok, normAs)) {
				mentionsMe = true
				break
			}
		}
	}
	return streamLine{
		Message:     msg,
		MentionsMe:  mentionsMe,
		MentionsAll: mentionsAll,
		FromHuman:   msg.AuthorIsHuman,
	}
}

func isWakeLine(item streamLine) bool {
	return item.MentionsMe || item.MentionsAll || item.FromHuman
}

func writeStreamMessages(bw *bufio.Writer, format string, msgs []domain.Message, memberID, asName string, onlyWake bool) error {
	for _, msg := range msgs {
		item := classifyStreamMessage(msg, memberID, asName)
		if onlyWake && !isWakeLine(item) {
			continue
		}
		switch format {
		case "jsonl":
			b, err := json.Marshal(item)
			if err != nil {
				return err
			}
			if _, err := bw.Write(b); err != nil {
				return err
			}
			if err := bw.WriteByte('\n'); err != nil {
				return err
			}
		case "text":
			cleanText := textLineReplacer.Replace(strings.TrimSpace(msg.Content))
			if _, err := fmt.Fprintf(bw, "[#%d] %s: %s\n", msg.Seq, msg.AuthorName, cleanText); err != nil {
				return err
			}
		}
		if err := bw.Flush(); err != nil {
			return err
		}
	}
	return nil
}

func writeWaitResult(w io.Writer, bw *bufio.Writer, format string, res domain.WaitForMessagesResult, memberID, asName string, onlyWake bool) error {
	if format == "json" {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	return writeStreamMessages(bw, format, res.Messages, memberID, asName, onlyWake)
}

func sleepWaitBackoff(ctx context.Context, backoff *time.Duration) bool {
	const maxBackoff = 5 * time.Second
	timer := time.NewTimer(*backoff)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
	}
	*backoff *= 2
	if *backoff > maxBackoff {
		*backoff = maxBackoff
	}
	return true
}

func runWaitStream(ctx context.Context, opts streamOptions) error {
	timeoutSec := domain.ClampWaitTimeout(opts.TimeoutSec)
	noDeadline := opts.Follow || opts.UntilWake
	reconnectCtx := ctx
	var cancelReconnect context.CancelFunc
	var deadline time.Time
	if !noDeadline {
		deadline = time.Now().Add(time.Duration(timeoutSec) * time.Second)
		reconnectCtx, cancelReconnect = context.WithDeadline(ctx, deadline)
		defer cancelReconnect()
	}

	c := client.New(opts.HubURL, opts.Token)
	bw := bufio.NewWriter(opts.Stdout)
	cwd, _ := os.Getwd()

	autoJoined := strings.TrimSpace(opts.MemberID) == ""
	memberID := strings.TrimSpace(opts.MemberID)
	afterSeq := opts.AfterSeq
	cursorResolved := afterSeq >= 0

	backoff := 500 * time.Millisecond
	disconnected := false
	hasPolled := false
	var lastTransientErr error

	exitOfflineDisconnect := func(res domain.WaitForMessagesResult) error {
		if !opts.Follow && len(res.Messages) == 0 && opts.Format == "json" {
			return writeWaitResult(opts.Stdout, bw, opts.Format, res, memberID, opts.AsName, opts.OnlyWake)
		}
		fmt.Fprintf(opts.Stderr, "[agent-chat] member set offline; monitor disconnected.\n")
		return nil
	}

	cleanExit := func() error {
		if noDeadline && autoJoined && memberID != "" && !disconnected {
			leaveCtx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
			_, _ = c.LeaveRoom(leaveCtx, opts.Room, memberID)
			cancel()
		}
		if ctx.Err() != nil {
			if noDeadline {
				return nil
			}
			return ctx.Err()
		}
		return nil
	}

	handleError := func(err error, reqTimedOut bool) (retry bool, retErr error) {
		if ctx.Err() != nil {
			return false, cleanExit()
		}
		if !noDeadline && reconnectCtx.Err() != nil {
			if disconnected && lastTransientErr != nil {
				return false, fmt.Errorf("wait deadline exceeded while reconnecting: %w", lastTransientErr)
			}
			return false, err
		}

		if de, ok := domain.AsError(err); ok {
			if de.Code == domain.ErrMemberNotFound && autoJoined {
				fmt.Fprintf(opts.Stderr, "[agent-chat] member binding lost; re-joining #%s as %s...\n", opts.Room, opts.AsName)
				memberID = ""
				return true, nil
			}
			return false, err
		}

		transient := client.IsTransientError(err) || (reqTimedOut && (noDeadline || reconnectCtx.Err() == nil))
		if !transient {
			return false, err
		}

		c.CloseIdleConnections()
		lastTransientErr = err
		disconnected = true
		fmt.Fprintf(opts.Stderr, "[agent-chat] connection lost (%v); reconnecting in %s...\n", err, backoff)
		if !sleepWaitBackoff(reconnectCtx, &backoff) {
			if ctx.Err() != nil {
				return false, cleanExit()
			}
			return false, fmt.Errorf("wait deadline exceeded while reconnecting: %w", lastTransientErr)
		}
		return true, nil
	}

	markConnected := func() {
		if disconnected {
			fmt.Fprintf(opts.Stderr, "[agent-chat] reconnected to %s (after_seq=%d)\n", opts.HubURL, afterSeq)
			disconnected = false
		}
		lastTransientErr = nil
		backoff = 500 * time.Millisecond
	}

	for {
		if ctx.Err() != nil {
			return cleanExit()
		}
		if !noDeadline && reconnectCtx.Err() != nil {
			if disconnected && lastTransientErr != nil {
				return fmt.Errorf("wait deadline exceeded while reconnecting: %w", lastTransientErr)
			}
			return writeWaitResult(opts.Stdout, bw, opts.Format, domain.WaitForMessagesResult{
				TimedOut: true,
				Messages: []domain.Message{},
			}, memberID, opts.AsName, opts.OnlyWake)
		}

		if memberID == "" {
			reqCtx, reqCancel := context.WithTimeout(reconnectCtx, 10*time.Second)
			joined, err := c.JoinRoom(reqCtx, domain.JoinRoomInput{
				Room:            opts.Room,
				AgentName:       opts.AsName,
				Role:            opts.Role,
				ClientType:      "cli",
				ConversationRef: "cli:" + domain.NormalizeAgentID(opts.AsName),
				Workspace:       cwd,
			})
			reqTimedOut := errors.Is(reqCtx.Err(), context.DeadlineExceeded)
			reqCancel()
			if err != nil {
				retry, retErr := handleError(err, reqTimedOut)
				if !retry {
					return retErr
				}
				continue
			}
			memberID = joined.Member.MemberID
			if !cursorResolved {
				afterSeq = joined.Room.LatestSeq
				cursorResolved = true
			} else if joined.Room.LatestSeq < afterSeq {
				// If the Hub restarted against a reset DB, reset cursor so new messages aren't skipped.
				afterSeq = 0
			}
			markConnected()
		} else if !cursorResolved {
			reqCtx, reqCancel := context.WithTimeout(reconnectCtx, 10*time.Second)
			_, members, err := c.WhoIsOnline(reqCtx, opts.Room)
			reqTimedOut := errors.Is(reqCtx.Err(), context.DeadlineExceeded)
			reqCancel()
			if err != nil {
				retry, retErr := handleError(err, reqTimedOut)
				if !retry {
					return retErr
				}
				continue
			}
			var found *domain.Member
			for i := range members {
				if members[i].MemberID == memberID {
					found = &members[i]
					break
				}
			}
			if found == nil {
				notFoundErr := domain.NewError(domain.ErrMemberNotFound, "member not found in room", "Call join_room first to obtain a valid member_id.")
				retry, retErr := handleError(notFoundErr, false)
				if !retry {
					return retErr
				}
				continue
			}
			if found.Removed {
				return domain.NewError(domain.ErrMemberRemoved, "you have been removed from this room", "")
			}
			if found.Status == domain.StatusOffline {
				return domain.NewError(
					domain.ErrMemberOffline,
					"member is offline and monitoring is disconnected",
					"Call join_room, read_messages(member_id=...), or set_status(status='online') to come back online before waiting.",
				)
			}
			afterSeq = found.LastReadSeq
			cursorResolved = true
			markConnected()
		}

		pollTimeout := timeoutSec
		if !noDeadline {
			rem := time.Until(deadline)
			if rem <= 0 {
				if disconnected && lastTransientErr != nil {
					return fmt.Errorf("wait deadline exceeded while reconnecting: %w", lastTransientErr)
				}
				return writeWaitResult(opts.Stdout, bw, opts.Format, domain.WaitForMessagesResult{
					TimedOut: true,
					Messages: []domain.Message{},
				}, memberID, opts.AsName, opts.OnlyWake)
			}
			remSec := int((rem + time.Second - 1) / time.Second)
			if remSec < 1 {
				remSec = 1
			}
			if remSec < pollTimeout {
				pollTimeout = remSec
			}
		}

		// Give the HTTP long-poll request headroom beyond the server-side pollTimeout so a
		// normal idle timeout returns 200 OK {"timed_out": true} instead of racing a client deadline.
		reqCtx, reqCancel := context.WithTimeout(ctx, time.Duration(pollTimeout+10)*time.Second)
		res, err := c.WaitForMessages(reqCtx, opts.Room, memberID, afterSeq, pollTimeout, opts.OnlyMentions)
		reqTimedOut := errors.Is(reqCtx.Err(), context.DeadlineExceeded)
		reqCancel()
		if err != nil {
			if hasPolled {
				if de, ok := domain.AsError(err); ok && de.Code == domain.ErrMemberOffline {
					return exitOfflineDisconnect(domain.WaitForMessagesResult{
						RoomEvent: domain.RoomEventOffline,
						Messages:  []domain.Message{},
					})
				}
			}
			retry, retErr := handleError(err, reqTimedOut)
			if !retry {
				return retErr
			}
			continue
		}

		hasPolled = true
		markConnected()

		if res.RoomEvent != "" && (opts.Follow || opts.Format != "json") {
			fmt.Fprintf(opts.Stderr, "[agent-chat] room event: %s\n", res.RoomEvent)
		}

		rawCount := len(res.Messages)
		if rawCount > 0 {
			maxSeq := afterSeq
			for _, m := range res.Messages {
				if m.Seq > maxSeq {
					maxSeq = m.Seq
				}
			}
			afterSeq = maxSeq

			if opts.OnlyWake {
				filtered := make([]domain.Message, 0, len(res.Messages))
				for _, m := range res.Messages {
					if isWakeLine(classifyStreamMessage(m, memberID, opts.AsName)) {
						filtered = append(filtered, m)
					}
				}
				res.Messages = filtered
			}

			if len(res.Messages) > 0 {
				if err := writeWaitResult(opts.Stdout, bw, opts.Format, res, memberID, opts.AsName, opts.OnlyWake); err != nil {
					return err
				}
				if opts.MarkRead && memberID != "" && maxSeq > 0 {
					mrCtx, mrCancel := context.WithTimeout(ctx, 10*time.Second)
					_, mrErr := c.MarkRead(mrCtx, opts.Room, memberID, maxSeq)
					mrTimedOut := errors.Is(mrCtx.Err(), context.DeadlineExceeded)
					mrCancel()
					if mrErr != nil {
						retry, retErr := handleError(mrErr, mrTimedOut)
						if !retry {
							return retErr
						}
						continue
					}
				}
			}
		} else if res.LatestSeq > afterSeq {
			afterSeq = res.LatestSeq
		}

		if res.RoomEvent == domain.RoomEventKicked {
			return domain.NewError(domain.ErrMemberRemoved, "you have been removed from this room", "")
		}
		if res.RoomEvent == domain.RoomEventOffline {
			return exitOfflineDisconnect(res)
		}

		if !opts.Follow {
			if len(res.Messages) > 0 || res.RoomEvent != "" {
				if len(res.Messages) == 0 && opts.Format == "json" {
					return writeWaitResult(opts.Stdout, bw, opts.Format, res, memberID, opts.AsName, opts.OnlyWake)
				}
				return nil
			}
			if !opts.UntilWake && res.TimedOut && time.Until(deadline) < time.Second {
				return writeWaitResult(opts.Stdout, bw, opts.Format, res, memberID, opts.AsName, opts.OnlyWake)
			}
		}
	}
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
