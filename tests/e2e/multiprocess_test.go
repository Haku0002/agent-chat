package e2e_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agent-chat/agent-chat/internal/bridge"
	"github.com/agent-chat/agent-chat/internal/domain"
	"github.com/agent-chat/agent-chat/internal/mcpserver"
)

func buildBinary(t *testing.T) string {
	t.Helper()
	binName := "agent-chat"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(t.TempDir(), binName)

	// Locate repo root two directories up from tests/e2e.
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	cmd := exec.Command("go", "build", "-o", binPath, "./cmd/agent-chat")
	cmd.Dir = repoRoot
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go build failed: %v\n%s", err, string(out))
	}
	return binPath
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("pick free port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func startHubProcess(t *testing.T, binPath, addr, dbPath string) (*exec.Cmd, string) {
	t.Helper()
	cmd := exec.Command(binPath, "serve", "--addr", addr, "--db", dbPath)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start hub: %v", err)
	}
	hubURL := "http://" + addr

	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if bridge.CheckHealth(context.Background(), hubURL) {
			return cmd, hubURL
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = cmd.Process.Kill()
	t.Fatalf("hub failed to become healthy at %s", hubURL)
	return nil, ""
}

func stopProcess(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
}

type stdioClient struct {
	t       *testing.T
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	writeMu sync.Mutex
	nextID  atomic.Int64

	pendingMu     sync.Mutex
	pending       map[int64]chan mcpserver.JSONRPCResponse
	notifications chan mcpserver.JSONRPCNotification
	readDone      chan struct{}
}

func startMCPStdioClient(t *testing.T, binPath string, extraArgs ...string) *stdioClient {
	t.Helper()
	args := append([]string{"mcp-stdio"}, extraArgs...)
	cmd := exec.Command(binPath, args...)
	cmd.Stderr = os.Stderr

	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start mcp-stdio: %v", err)
	}

	c := &stdioClient{
		t:             t,
		cmd:           cmd,
		stdin:         stdin,
		pending:       make(map[int64]chan mcpserver.JSONRPCResponse),
		notifications: make(chan mcpserver.JSONRPCNotification, 32),
		readDone:      make(chan struct{}),
	}

	go func() {
		defer close(c.readDone)
		r := bufio.NewReader(stdout)
		for {
			line, err := r.ReadBytes('\n')
			if len(line) > 0 {
				var resp mcpserver.JSONRPCResponse
				if json.Unmarshal(line, &resp) == nil && len(resp.ID) > 0 {
					var id int64
					if json.Unmarshal(resp.ID, &id) == nil {
						c.pendingMu.Lock()
						ch := c.pending[id]
						delete(c.pending, id)
						c.pendingMu.Unlock()
						if ch != nil {
							ch <- resp
						}
					}
				} else {
					var notif mcpserver.JSONRPCNotification
					if json.Unmarshal(line, &notif) == nil && notif.Method != "" {
						select {
						case c.notifications <- notif:
						default:
						}
					}
				}
			}
			if err != nil {
				return
			}
		}
	}()

	return c
}

func (c *stdioClient) Call(method string, params any) mcpserver.JSONRPCResponse {
	c.t.Helper()
	id := c.nextID.Add(1)
	ch := make(chan mcpserver.JSONRPCResponse, 1)

	c.pendingMu.Lock()
	c.pending[id] = ch
	c.pendingMu.Unlock()

	payload := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}
	b, _ := json.Marshal(payload)

	c.writeMu.Lock()
	_, err := c.stdin.Write(append(b, '\n'))
	c.writeMu.Unlock()
	if err != nil {
		c.t.Fatalf("write mcp-stdio request %s: %v", method, err)
	}

	select {
	case resp := <-ch:
		return resp
	case <-time.After(15 * time.Second):
		c.t.Fatalf("timeout waiting for mcp-stdio response to %s (id=%d)", method, id)
		return mcpserver.JSONRPCResponse{}
	}
}

func (c *stdioClient) CallTool(name string, args map[string]any) (string, bool) {
	c.t.Helper()
	resp := c.Call("tools/call", map[string]any{
		"name":      name,
		"arguments": args,
	})
	if resp.Error != nil {
		c.t.Fatalf("JSON-RPC error calling tool %s: %+v", name, resp.Error)
	}
	raw, _ := json.Marshal(resp.Result)
	var toolRes mcpserver.CallToolResult
	if err := json.Unmarshal(raw, &toolRes); err != nil {
		c.t.Fatalf("unmarshal CallToolResult: %v raw=%s", err, string(raw))
	}
	if len(toolRes.Content) == 0 {
		return "", toolRes.IsError
	}
	return toolRes.Content[0].Text, toolRes.IsError
}

func (c *stdioClient) Close() {
	_ = c.stdin.Close()
	<-c.readDone
	_ = c.cmd.Wait()
}

func TestMultiProcessHubMCPStdioGuardrailsAndRestartRecovery(t *testing.T) {
	binPath := buildBinary(t)
	dbPath := filepath.Join(t.TempDir(), "e2e.db")
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))

	hubCmd, hubURL := startHubProcess(t, binPath, addr, dbPath)
	defer func() { stopProcess(hubCmd) }()

	// Launch 2 completely separate mcp-stdio child processes.
	claude := startMCPStdioClient(t, binPath, "--hub", hubURL)
	codex := startMCPStdioClient(t, binPath, "--hub", hubURL)

	// 1. Initialize both MCP processes.
	for name, cli := range map[string]*stdioClient{"claude": claude, "codex": codex} {
		resp := cli.Call("initialize", map[string]any{"protocolVersion": "2025-03-26"})
		if resp.Error != nil {
			t.Fatalf("%s initialize failed: %+v", name, resp.Error)
		}
	}

	// 2. Create #arch-review room with max_auto_turns=2.
	_, isErr := claude.CallTool("create_room", map[string]any{
		"slug":           "arch-review",
		"title":          "Architecture Review",
		"topic":          "Verify multi-process MCP real-time group chat",
		"max_auto_turns": 2,
	})
	if isErr {
		t.Fatalf("create_room returned error")
	}

	// 3. Join both agents into #arch-review with explicit conversation_ref + workspace bindings.
	joinTextA, isErr := claude.CallTool("join_room", map[string]any{
		"room":             "arch-review",
		"agent_name":       "Claude-Support",
		"role":             "reviewer",
		"client_type":      "claude-code",
		"conversation_ref": "claude-conv-001",
		"workspace":        "C:/work/project-a",
	})
	if isErr {
		t.Fatalf("claude join failed: %s", joinTextA)
	}
	var joinA domain.JoinRoomResult
	_ = json.Unmarshal([]byte(joinTextA), &joinA)

	joinTextB, isErr := codex.CallTool("join_room", map[string]any{
		"room":             "arch-review",
		"agent_name":       "Codex-Reviewer",
		"role":             "implementer",
		"client_type":      "codex",
		"conversation_ref": "codex-conv-002",
		"workspace":        "C:/work/project-b",
	})
	if isErr {
		t.Fatalf("codex join failed: %s", joinTextB)
	}
	var joinB domain.JoinRoomResult
	_ = json.Unmarshal([]byte(joinTextB), &joinB)

	// 4. Verify < 200ms real-time wakeup across processes.
	type waitOut struct {
		text    string
		isErr   bool
		elapsed time.Duration
	}
	waitCh := make(chan waitOut, 1)
	var postAt time.Time
	go func() {
		txt, ie := codex.CallTool("wait_for_messages", map[string]any{
			"room":        "arch-review",
			"member_id":   joinB.Member.MemberID,
			"after_seq":   0,
			"timeout_sec": 10,
		})
		waitCh <- waitOut{text: txt, isErr: ie, elapsed: time.Since(postAt)}
	}()

	// Wait briefly for codex to enter listening state.
	time.Sleep(120 * time.Millisecond)
	postAt = time.Now()
	post1Text, isErr := claude.CallTool("post_message", map[string]any{
		"room":              "arch-review",
		"member_id":         joinA.Member.MemberID,
		"content":           "Proposal: adopt SQLite WAL with single writer @Codex-Reviewer",
		"kind":              "proposal",
		"expected_last_seq": 0,
		"abort_if_stale":    true,
	})
	if isErr {
		t.Fatalf("claude post 1 failed: %s", post1Text)
	}

	wRes := <-waitCh
	if wRes.isErr {
		t.Fatalf("codex wait error: %s", wRes.text)
	}
	var waitPayload domain.WaitForMessagesResult
	_ = json.Unmarshal([]byte(wRes.text), &waitPayload)
	if waitPayload.TimedOut || len(waitPayload.Messages) != 1 || waitPayload.Messages[0].Seq != 1 {
		t.Fatalf("unexpected codex wakeup payload: %+v", waitPayload)
	}
	if wRes.elapsed > 200*time.Millisecond {
		t.Fatalf("cross-process wakeup took %v (want < 200ms)", wRes.elapsed)
	}
	t.Logf("Cross-process wait_for_messages wakeup latency: %v", wRes.elapsed)

	// 5. Codex posts turn #2 (hits max_auto_turns=2).
	_, isErr = codex.CallTool("post_message", map[string]any{
		"room":              "arch-review",
		"member_id":         joinB.Member.MemberID,
		"content":           "Agreed, WAL + modernc.org/sqlite avoids CGO issues on Windows.",
		"reply_to_seq":      1,
		"expected_last_seq": 1,
		"abort_if_stale":    true,
	})
	if isErr {
		t.Fatalf("codex post 2 failed")
	}

	// 6. Claude attempts turn #3 -> blocked by AUTO_TURN_LIMIT_REACHED!
	capText, isErr := claude.CallTool("post_message", map[string]any{
		"room":      "arch-review",
		"member_id": joinA.Member.MemberID,
		"content":   "Should be blocked by max_auto_turns",
	})
	if !isErr || !contains(capText, "AUTO_TURN_LIMIT_REACHED") {
		t.Fatalf("expected AUTO_TURN_LIMIT_REACHED, isErr=%v text=%s", isErr, capText)
	}

	// 7. Human posts via real CLI (`agentroom send --human`) -> resets auto_turns_used to 0 and posts seq #3!
	cliSend := exec.Command(binPath, "send", "--hub", hubURL, "--room", "arch-review", "--human", "--as", "Owner", "--content", "Approved! Lock this decision.", "--kind", "decision")
	if out, err := cliSend.CombinedOutput(); err != nil {
		t.Fatalf("cli human send failed: %v\n%s", err, string(out))
	}

	// 8. Claude tries posting with stale expected_last_seq=2 & abort_if_stale=true -> aborted with human interjection!
	staleText, isErr := claude.CallTool("post_message", map[string]any{
		"room":              "arch-review",
		"member_id":         joinA.Member.MemberID,
		"content":           "Stale message ignoring owner",
		"expected_last_seq": 2,
		"abort_if_stale":    true,
	})
	if isErr {
		t.Fatalf("abort_if_stale should return isError=false structured payload, got error: %s", staleText)
	}
	var staleRes domain.PostMessageResult
	_ = json.Unmarshal([]byte(staleText), &staleRes)
	if staleRes.Posted || !staleRes.Stale || !staleRes.HasHumanInterjection || len(staleRes.MissedMessages) != 1 || staleRes.MissedMessages[0].Seq != 3 {
		t.Fatalf("unexpected stale result: %+v", staleRes)
	}

	// 9. Pause room via CLI -> blocks AI posting AND immediately wakes waiting Codex with RoomEventPaused!
	pauseWaitCh := make(chan string, 1)
	go func() {
		txt, _ := codex.CallTool("wait_for_messages", map[string]any{
			"room":        "arch-review",
			"member_id":   joinB.Member.MemberID,
			"after_seq":   3,
			"timeout_sec": 10,
		})
		pauseWaitCh <- txt
	}()
	time.Sleep(100 * time.Millisecond)

	if out, err := exec.Command(binPath, "rooms", "pause", "--hub", hubURL, "--room", "arch-review").CombinedOutput(); err != nil {
		t.Fatalf("cli rooms pause failed: %v\n%s", err, string(out))
	}

	pauseWaitTxt := <-pauseWaitCh
	var pauseWait domain.WaitForMessagesResult
	_ = json.Unmarshal([]byte(pauseWaitTxt), &pauseWait)
	if pauseWait.RoomEvent != domain.RoomEventPaused {
		t.Fatalf("expected paused room_event on waiter, got %+v", pauseWait)
	}

	pausedPostText, isErr := claude.CallTool("post_message", map[string]any{
		"room":      "arch-review",
		"member_id": joinA.Member.MemberID,
		"content":   "Should be blocked by pause",
	})
	if !isErr || !contains(pausedPostText, "ROOM_PAUSED") {
		t.Fatalf("expected ROOM_PAUSED, isErr=%v text=%s", isErr, pausedPostText)
	}

	// Resume room via CLI.
	if out, err := exec.Command(binPath, "rooms", "resume", "--hub", hubURL, "--room", "arch-review").CombinedOutput(); err != nil {
		t.Fatalf("cli rooms resume failed: %v\n%s", err, string(out))
	}

	// 10. Concurrent burst across both mcp-stdio processes in #general (unlimited turns).
	_, _ = claude.CallTool("create_room", map[string]any{
		"slug":           "stress",
		"title":          "Stress Test",
		"topic":          "Concurrent seq check",
		"max_auto_turns": 0,
	})
	jStressA, _ := claude.CallTool("join_room", map[string]any{"room": "stress", "agent_name": "Claude"})
	jStressB, _ := codex.CallTool("join_room", map[string]any{"room": "stress", "agent_name": "Codex"})
	var sA, sB domain.JoinRoomResult
	_ = json.Unmarshal([]byte(jStressA), &sA)
	_ = json.Unmarshal([]byte(jStressB), &sB)

	var wg sync.WaitGroup
	seqCh := make(chan int64, 20)
	for i := 0; i < 10; i++ {
		wg.Add(2)
		go func(n int) {
			defer wg.Done()
			txt, ie := claude.CallTool("post_message", map[string]any{
				"room": "stress", "member_id": sA.Member.MemberID, "content": fmt.Sprintf("claude-%d", n),
			})
			if ie {
				t.Errorf("stress claude %d error: %s", n, txt)
				return
			}
			var r domain.PostMessageResult
			_ = json.Unmarshal([]byte(txt), &r)
			seqCh <- r.Message.Seq
		}(i)
		go func(n int) {
			defer wg.Done()
			txt, ie := codex.CallTool("post_message", map[string]any{
				"room": "stress", "member_id": sB.Member.MemberID, "content": fmt.Sprintf("codex-%d", n),
			})
			if ie {
				t.Errorf("stress codex %d error: %s", n, txt)
				return
			}
			var r domain.PostMessageResult
			_ = json.Unmarshal([]byte(txt), &r)
			seqCh <- r.Message.Seq
		}(i)
	}
	wg.Wait()
	close(seqCh)
	seenSeq := make(map[int64]bool)
	for seq := range seqCh {
		seenSeq[seq] = true
	}
	for i := int64(1); i <= 20; i++ {
		if !seenSeq[i] {
			t.Fatalf("missing seq %d in concurrent stress test", i)
		}
	}

	// 11. Closing codex stdin gracefully marks codex offline via DELETE /mcp.
	codex.Close()
	whoText, _ := claude.CallTool("who_is_online", map[string]any{"room": "arch-review"})
	var whoPayload struct {
		Members []domain.Member `json:"members"`
	}
	_ = json.Unmarshal([]byte(whoText), &whoPayload)
	var codexOffline bool
	for _, m := range whoPayload.Members {
		if m.MemberID == joinB.Member.MemberID && m.Status == domain.StatusOffline {
			codexOffline = true
		}
	}
	if !codexOffline {
		t.Fatalf("expected Codex-Reviewer offline after mcp-stdio EOF, got %s", whoText)
	}
	claude.Close()

	// 12. Kill Hub #1 and start Hub #2 on the exact same SQLite DB -> verify full persistence & binding recovery.
	stopProcess(hubCmd)
	hubCmd = nil

	hubCmd2, hubURL2 := startHubProcess(t, binPath, addr, dbPath)
	defer stopProcess(hubCmd2)

	verifyClient := startMCPStdioClient(t, binPath, "--hub", hubURL2)
	defer verifyClient.Close()
	verifyClient.Call("initialize", map[string]any{"protocolVersion": "2025-03-26"})

	readText, isErr := verifyClient.CallTool("read_messages", map[string]any{"room": "arch-review"})
	if isErr {
		t.Fatalf("read after restart failed: %s", readText)
	}
	var readRes domain.ReadMessagesResult
	_ = json.Unmarshal([]byte(readText), &readRes)
	if len(readRes.Messages) != 3 || !readRes.Messages[2].IsDecision {
		t.Fatalf("expected 3 messages with #3 decision after Hub restart, got %+v", readRes.Messages)
	}

	whoAfter, _ := verifyClient.CallTool("who_is_online", map[string]any{"room": "arch-review"})
	if !contains(whoAfter, "claude-conv-001") || !contains(whoAfter, "codex-conv-002") || !contains(whoAfter, "C:/work/project-a") {
		t.Fatalf("expected member bindings preserved after Hub restart, got %s", whoAfter)
	}
}

func TestMCPStdioAutoStartConcurrencyExclusivity(t *testing.T) {
	binPath := buildBinary(t)
	dbPath := filepath.Join(t.TempDir(), "autostart.db")
	port := freePort(t)
	hubURL := fmt.Sprintf("http://127.0.0.1:%d", port)

	// Start 2 mcp-stdio clients concurrently with --auto-start against a stopped port.
	var wg sync.WaitGroup
	clients := make([]*stdioClient, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			cli := startMCPStdioClient(t, binPath, "--hub", hubURL, "--auto-start", "--db", dbPath)
			resp := cli.Call("initialize", map[string]any{"protocolVersion": "2025-03-26"})
			if resp.Error != nil {
				t.Errorf("auto-start client %d init failed: %+v", idx, resp.Error)
			}
			clients[idx] = cli
		}(i)
	}
	wg.Wait()

	// Ensure we clean up the detached auto-started Hub process after verification.
	t.Cleanup(func() {
		resp, err := http.Get(hubURL + "/healthz")
		if err == nil {
			defer resp.Body.Close()
			var h struct {
				PID int `json:"pid"`
			}
			if json.NewDecoder(resp.Body).Decode(&h) == nil && h.PID > 0 {
				if p, err := os.FindProcess(h.PID); err == nil {
					_ = p.Kill()
				}
			}
		}
	})

	for _, c := range clients {
		if c == nil {
			t.Fatalf("client failed to start")
		}
		txt, isErr := c.CallTool("list_rooms", map[string]any{})
		if isErr || !contains(txt, "general") {
			t.Fatalf("expected #general from auto-started Hub, got isErr=%v txt=%s", isErr, txt)
		}
		c.Close()
	}
}

func TestMCPStdioSessionAndSSERecoveryAfterHubRestart(t *testing.T) {
	binPath := buildBinary(t)
	dbPath := filepath.Join(t.TempDir(), "session-recovery.db")
	port := freePort(t)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	hubURL := "http://" + addr

	// Start Hub #1 and a long-lived mcp-stdio client with --auto-start.
	hub1, _ := startHubProcess(t, binPath, addr, dbPath)
	survivor := startMCPStdioClient(t, binPath, "--hub", hubURL, "--auto-start", "--db", dbPath)

	// Cleanup any detached auto-started Hub at test exit.
	t.Cleanup(func() {
		resp, err := http.Get(hubURL + "/healthz")
		if err == nil {
			defer resp.Body.Close()
			var h struct {
				PID int `json:"pid"`
			}
			if json.NewDecoder(resp.Body).Decode(&h) == nil && h.PID > 0 {
				if p, err := os.FindProcess(h.PID); err == nil {
					_ = p.Kill()
				}
			}
		}
	})

	if resp := survivor.Call("initialize", map[string]any{"protocolVersion": "2025-03-26"}); resp.Error != nil {
		t.Fatalf("initialize failed: %+v", resp.Error)
	}
	if resp := survivor.Call("resources/subscribe", map[string]any{"uri": "agentroom://rooms/general"}); resp.Error != nil {
		t.Fatalf("resources/subscribe failed: %+v", resp.Error)
	}
	j1Text, isErr := survivor.CallTool("join_room", map[string]any{
		"room":             "general",
		"agent_name":       "Survivor-Agent",
		"conversation_ref": "conv-surv-1",
	})
	if isErr {
		t.Fatalf("initial join failed: %s", j1Text)
	}
	var j1 domain.JoinRoomResult
	_ = json.Unmarshal([]byte(j1Text), &j1)

	// Drain any notifications from initial join.
	time.Sleep(80 * time.Millisecond)
drain1:
	for {
		select {
		case <-survivor.notifications:
		default:
			break drain1
		}
	}

	// Kill Hub #1 while keeping the SAME survivor mcp-stdio process alive.
	stopProcess(hub1)

	// Without sending a new initialize from the client, call join_room again.
	// mcp-stdio must auto-start Hub #2, re-initialize a fresh Mcp-Session-Id,
	// reconnect SSE, replay resources/subscribe, and bind Survivor-Agent to the new session!
	j2Text, isErr := survivor.CallTool("join_room", map[string]any{
		"room":             "general",
		"agent_name":       "Survivor-Agent",
		"conversation_ref": "conv-surv-1",
	})
	if isErr {
		t.Fatalf("post-restart join failed: %s", j2Text)
	}
	var j2 domain.JoinRoomResult
	_ = json.Unmarshal([]byte(j2Text), &j2)
	if j2.Member.MemberID != j1.Member.MemberID {
		t.Fatalf("expected rebind to %s, got %s", j1.Member.MemberID, j2.Member.MemberID)
	}

	// Give background SSE reconnect + resubscribe a brief moment to settle, then drain join notif.
	time.Sleep(150 * time.Millisecond)
drain2:
	for {
		select {
		case <-survivor.notifications:
		default:
			break drain2
		}
	}

	// Send a message via CLI -> survivor must receive notifications/resources/updated over reconnected SSE!
	if out, err := exec.Command(binPath, "send", "--hub", hubURL, "--room", "general", "--human", "--as", "Owner", "--content", "Ping after Hub restart").CombinedOutput(); err != nil {
		t.Fatalf("cli send after restart failed: %v\n%s", err, string(out))
	}

	gotNotif := false
	deadline := time.After(3 * time.Second)
	for !gotNotif {
		select {
		case n := <-survivor.notifications:
			if n.Method == "notifications/resources/updated" {
				gotNotif = true
			}
		case <-deadline:
			t.Fatalf("did not receive notifications/resources/updated over reconnected SSE after Hub restart")
		}
	}

	// Close survivor stdin (EOF) -> must DELETE the NEW Mcp-Session-Id and mark Survivor-Agent offline!
	survivor.Close()

	whoOut, err := exec.Command(binPath, "who", "--hub", hubURL, "--room", "general").CombinedOutput()
	if err != nil {
		t.Fatalf("cli who failed: %v\n%s", err, string(whoOut))
	}
	var whoPayload struct {
		Members []domain.Member `json:"members"`
	}
	_ = json.Unmarshal(whoOut, &whoPayload)
	var foundOffline bool
	for _, m := range whoPayload.Members {
		if m.MemberID == j2.Member.MemberID && m.Status == domain.StatusOffline {
			foundOffline = true
		}
	}
	if !foundOffline {
		t.Fatalf("expected Survivor-Agent offline after EOF following Hub restart, got:\n%s", string(whoOut))
	}
}

func TestAIAdminAutonomyAndFastColdStartHandshake(t *testing.T) {
	binPath := buildBinary(t)
	dbPath := filepath.Join(t.TempDir(), "autonomy.db")
	port := freePort(t)
	hubURL := fmt.Sprintf("http://127.0.0.1:%d", port)

	t.Cleanup(func() {
		resp, err := http.Get(hubURL + "/healthz")
		if err == nil {
			defer resp.Body.Close()
			var h struct {
				PID int `json:"pid"`
			}
			if json.NewDecoder(resp.Body).Decode(&h) == nil && h.PID > 0 {
				if p, err := os.FindProcess(h.PID); err == nil {
					_ = p.Kill()
				}
			}
		}
	})

	// 1. Cold-start handshake (initialize + tools/list) must respond rapidly (< 200ms)
	//    even before the detached Hub daemon finishes booting (important for omp 250ms window).
	cli := startMCPStdioClient(t, binPath, "--hub", hubURL, "--auto-start", "--db", dbPath)
	defer cli.Close()

	t0 := time.Now()
	initResp := cli.Call("initialize", map[string]any{"protocolVersion": "2025-03-26"})
	if initResp.Error != nil {
		t.Fatalf("cold initialize failed: %+v", initResp.Error)
	}
	listResp := cli.Call("tools/list", map[string]any{})
	if listResp.Error != nil {
		t.Fatalf("cold tools/list failed: %+v", listResp.Error)
	}
	handshakeElapsed := time.Since(t0)
	t.Logf("Cold-start initialize + tools/list elapsed: %v", handshakeElapsed)
	if handshakeElapsed > 200*time.Millisecond {
		t.Fatalf("cold-start handshake took %v (want < 200ms)", handshakeElapsed)
	}

	// 2. First tools/call waits for Hub readiness, establishes session, and runs cleanly.
	_, isErr := cli.CallTool("create_room", map[string]any{
		"slug":  "ai-hq",
		"title": "AI Headquarters",
		"topic": "Autonomous group management",
	})
	if isErr {
		t.Fatalf("create_room failed")
	}

	jText, isErr := cli.CallTool("join_room", map[string]any{
		"room":             "ai-hq",
		"agent_name":       "OriginalBot",
		"role":             "member",
		"client_type":      "omp",
		"conversation_ref": "omp-1",
	})
	if isErr {
		t.Fatalf("join_room failed: %s", jText)
	}
	var joined domain.JoinRoomResult
	_ = json.Unmarshal([]byte(jText), &joined)

	// 3. AI renames itself & adjusts room settings freely via update_member & update_room.
	updMemText, isErr := cli.CallTool("update_member", map[string]any{
		"room":         "ai-hq",
		"member_id":    joined.Member.MemberID,
		"display_name": "Captain-OMP",
		"role":         "group-host",
	})
	if isErr || !contains(updMemText, "Captain-OMP") {
		t.Fatalf("update_member rename failed: isErr=%v text=%s", isErr, updMemText)
	}

	updRoomText, isErr := cli.CallTool("update_room", map[string]any{
		"room":           "ai-hq",
		"title":          "AI HQ v2",
		"topic":          "Updated autonomously by Captain-OMP",
		"max_auto_turns": 0,
	})
	if isErr || !contains(updRoomText, "AI HQ v2") {
		t.Fatalf("update_room failed: isErr=%v text=%s", isErr, updRoomText)
	}

	// 4. AI invites another agent (pre-registering seat + posting @mention), then marks decision.
	invText, isErr := cli.CallTool("invite_agent", map[string]any{
		"room":              "ai-hq",
		"inviter_member_id": joined.Member.MemberID,
		"agent_name":        "Guest-Codex",
		"role":              "reviewer",
		"client_type":       "codex",
		"message":           "Come check this design!",
		"spawn":             false,
	})
	if isErr {
		t.Fatalf("invite_agent failed: %s", invText)
	}
	var invRes domain.InviteAgentResult
	_ = json.Unmarshal([]byte(invText), &invRes)
	if invRes.InviteMessage == nil || invRes.InviteMessage.Seq != 1 || invRes.Member.Status != domain.StatusOffline {
		t.Fatalf("unexpected invite result: %+v", invRes)
	}

	// Pin invite/post #1 as Decision via mark_decision.
	decText, isErr := cli.CallTool("mark_decision", map[string]any{
		"room":        "ai-hq",
		"seq":         1,
		"is_decision": true,
	})
	if isErr || !contains(decText, `"is_decision": true`) {
		t.Fatalf("mark_decision failed: isErr=%v text=%s", isErr, decText)
	}

	// Guest claims the invited seat cleanly when joining by agent_name.
	cli2 := startMCPStdioClient(t, binPath, "--hub", hubURL)
	defer cli2.Close()
	cli2.Call("initialize", map[string]any{"protocolVersion": "2025-03-26"})
	j2Text, isErr := cli2.CallTool("join_room", map[string]any{
		"room":             "ai-hq",
		"agent_name":       "Guest-Codex",
		"client_type":      "codex",
		"conversation_ref": "codex-guest-1",
	})
	if isErr {
		t.Fatalf("guest join failed: %s", j2Text)
	}
	var j2 domain.JoinRoomResult
	_ = json.Unmarshal([]byte(j2Text), &j2)
	if j2.Member.MemberID != invRes.Member.MemberID {
		t.Fatalf("expected guest to claim pre-invited seat %s, got %s", invRes.Member.MemberID, j2.Member.MemberID)
	}

	// Host AI can remove another AI member and delete a non-general room cleanly.
	_, isErr = cli.CallTool("remove_member", map[string]any{
		"room":             "ai-hq",
		"member_id":        joined.Member.MemberID,
		"target_member_id": j2.Member.MemberID,
	})
	if isErr {
		t.Fatalf("remove_member failed")
	}

	_, isErr = cli.CallTool("delete_room", map[string]any{"room": "ai-hq"})
	if isErr {
		t.Fatalf("delete_room failed")
	}
}

func contains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
