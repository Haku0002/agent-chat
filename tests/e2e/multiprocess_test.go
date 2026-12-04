package e2e_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agent-chat/agent-chat/internal/bridge"
	"github.com/agent-chat/agent-chat/internal/client"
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

	// Give background SSE reconnect + resubscribe a brief moment to settle, then verify tools/list_changed & drain join notif.
	time.Sleep(150 * time.Millisecond)
	var gotToolsChanged bool
drain2:
	for {
		select {
		case n := <-survivor.notifications:
			if n.Method == "notifications/tools/list_changed" {
				gotToolsChanged = true
			}
		default:
			break drain2
		}
	}
	if !gotToolsChanged {
		t.Fatalf("expected notifications/tools/list_changed after Hub restart reconnect")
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

func waitForMemberStatus(t *testing.T, binPath, hubURL, room, agentName string, want domain.MemberStatus) domain.Member {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		out, err := exec.Command(binPath, "who", "--hub", hubURL, "--room", room).CombinedOutput()
		if err == nil {
			var payload struct {
				Members []domain.Member `json:"members"`
			}
			if json.Unmarshal(out, &payload) == nil {
				for _, m := range payload.Members {
					if strings.EqualFold(m.DisplayName, agentName) && !m.Removed {
						if want == "" || m.Status == want {
							return m
						}
					}
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s in #%s with status %q", agentName, room, want)
	return domain.Member{}
}

func TestCLIWaitResilientReconnectAcrossHubRestart(t *testing.T) {
	binPath := buildBinary(t)
	dbPath := filepath.Join(t.TempDir(), "wait-reconnect.db")
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))

	hub1, hubURL := startHubProcess(t, binPath, addr, dbPath)
	defer func() { stopProcess(hub1) }()

	// Terminal error (ROOM_NOT_FOUND) must fail fast without endless backoff retries.
	missingOut, missingErr := exec.Command(binPath, "wait", "--hub", hubURL, "--room", "no-such-room", "--timeout", "10").CombinedOutput()
	if missingErr == nil || !contains(string(missingOut), "ROOM_NOT_FOUND") {
		t.Fatalf("expected fast ROOM_NOT_FOUND failure, err=%v out=%s", missingErr, string(missingOut))
	}

	// Start single-shot `agent-chat wait` and let it enter listening state on Hub #1.
	waitCmd := exec.Command(binPath, "wait", "--hub", hubURL, "--room", "general", "--as", "ResilientWaiter", "--after-seq", "0", "--timeout", "20")
	var waitStdout, waitStderr bytes.Buffer
	waitCmd.Stdout = &waitStdout
	waitCmd.Stderr = &waitStderr
	if err := waitCmd.Start(); err != nil {
		t.Fatalf("start wait: %v", err)
	}
	t.Cleanup(func() { stopProcess(waitCmd) })

	waitForMemberStatus(t, binPath, hubURL, "general", "ResilientWaiter", domain.StatusListening)

	// Kill Hub #1 mid-wait; `wait` must stay alive, log reconnect to stderr (never stdout), and retry.
	stopProcess(hub1)
	hub1 = nil
	time.Sleep(400 * time.Millisecond)

	// Restart Hub #2 on the same addr + DB and send a message.
	hub2, _ := startHubProcess(t, binPath, addr, dbPath)
	defer stopProcess(hub2)

	if out, err := exec.Command(binPath, "send", "--hub", hubURL, "--room", "general", "--human", "--as", "Owner", "--content", "Arrived after restart").CombinedOutput(); err != nil {
		t.Fatalf("send after restart failed: %v\n%s", err, string(out))
	}

	doneCh := make(chan error, 1)
	go func() {
		doneCh <- waitCmd.Wait()
	}()
	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("wait exited with error: %v\nstdout=%s\nstderr=%s", err, waitStdout.String(), waitStderr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("wait did not complete after Hub restart\nstdout=%s\nstderr=%s", waitStdout.String(), waitStderr.String())
	}

	var res domain.WaitForMessagesResult
	if err := json.Unmarshal(waitStdout.Bytes(), &res); err != nil {
		t.Fatalf("wait stdout was corrupted (invalid JSON): %v\nstdout=%s\nstderr=%s", err, waitStdout.String(), waitStderr.String())
	}
	if len(res.Messages) != 1 || res.Messages[0].Seq != 1 || res.Messages[0].Content != "Arrived after restart" {
		t.Fatalf("unexpected wait result: %+v", res)
	}
	if !contains(waitStderr.String(), "reconnecting") || !contains(waitStderr.String(), "reconnected") {
		t.Fatalf("expected reconnect logs on stderr, got:\n%s", waitStderr.String())
	}
}

func TestCLIListenStreamingCursorReconnectAndFollow(t *testing.T) {
	binPath := buildBinary(t)
	dbPath := filepath.Join(t.TempDir(), "listen-stream.db")
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))

	hub1, hubURL := startHubProcess(t, binPath, addr, dbPath)
	defer func() { stopProcess(hub1) }()

	// Seed msg #1 before `listen` starts; default `--after-seq -1` must start from latest (#1) without replaying it.
	if out, err := exec.Command(binPath, "send", "--hub", hubURL, "--room", "general", "--human", "--as", "Owner", "--content", "Before listen").CombinedOutput(); err != nil {
		t.Fatalf("seed send failed: %v\n%s", err, string(out))
	}

	listenCmd := exec.Command(binPath, "listen", "--hub", hubURL, "--room", "general", "--as", "StreamBot", "--timeout", "5", "--format", "jsonl")
	stdoutPipe, err := listenCmd.StdoutPipe()
	if err != nil {
		t.Fatalf("listen stdout pipe: %v", err)
	}
	var listenStderr syncBuffer
	listenCmd.Stderr = &listenStderr
	if err := listenCmd.Start(); err != nil {
		t.Fatalf("start listen: %v", err)
	}
	t.Cleanup(func() { stopProcess(listenCmd) })

	linesCh := make(chan string, 16)
	listenDone := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(stdoutPipe)
		for sc.Scan() {
			linesCh <- sc.Text()
		}
		listenDone <- listenCmd.Wait()
	}()

	botMember := waitForMemberStatus(t, binPath, hubURL, "general", "StreamBot", domain.StatusListening)

	// Send msg #2 -> must stream immediately as 1 JSON line, without exiting or advancing last_read_seq!
	if out, err := exec.Command(binPath, "send", "--hub", hubURL, "--room", "general", "--human", "--as", "Owner", "--content", "Live batch one").CombinedOutput(); err != nil {
		t.Fatalf("send #2 failed: %v\n%s", err, string(out))
	}
	var line2 string
	select {
	case line2 = <-linesCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for streamed line #2; stderr=%s", listenStderr.String())
	}
	var msg2 struct {
		domain.Message
		MentionsMe  bool `json:"mentions_me"`
		MentionsAll bool `json:"mentions_all"`
		FromHuman   bool `json:"from_human"`
	}
	if err := json.Unmarshal([]byte(line2), &msg2); err != nil {
		t.Fatalf("expected valid JSONL line for #2, got %q: %v", line2, err)
	}
	if msg2.Seq != 2 || msg2.Content != "Live batch one" || !msg2.FromHuman {
		t.Fatalf("unexpected streamed msg #2 (expected from_human=true): %+v", msg2)
	}

	// Verify `--mark-read=false` did NOT prematurely advance `last_read_seq` past initial seq #1.
	botAfter2 := waitForMemberStatus(t, binPath, hubURL, "general", "StreamBot", "")
	if botAfter2.LastReadSeq != 1 {
		t.Fatalf("expected StreamBot last_read_seq to stay at 1 with --mark-read=false, got %d", botAfter2.LastReadSeq)
	}

	// Kill Hub #1 and restart Hub #2 on the same addr + DB.
	stopProcess(hub1)
	hub1 = nil
	time.Sleep(350 * time.Millisecond)

	hub2, _ := startHubProcess(t, binPath, addr, dbPath)
	defer stopProcess(hub2)

	// Send msg #3 (with embedded newline) -> `listen` must reconnect automatically, preserve cursor (no replay of #1/#2),
	// and stream #3 as a single JSON line!
	if out, err := exec.Command(binPath, "send", "--hub", hubURL, "--room", "general", "--human", "--as", "Owner", "--content", "After restart\nsecond line").CombinedOutput(); err != nil {
		t.Fatalf("send #3 failed: %v\n%s", err, string(out))
	}

	var line3 string
	select {
	case line3 = <-linesCh:
	case <-time.After(12 * time.Second):
		t.Fatalf("timed out waiting for streamed line #3 after Hub restart; stderr=%s", listenStderr.String())
	}
	var msg3 domain.Message
	if err := json.Unmarshal([]byte(line3), &msg3); err != nil {
		t.Fatalf("expected valid JSONL line for #3, got %q: %v", line3, err)
	}
	if msg3.Seq != 3 || msg3.Content != "After restart\nsecond line" {
		t.Fatalf("unexpected streamed msg #3 (cursor lost or replayed?): %+v", msg3)
	}

	// Also verify `wait --follow --format text` streams compact `[#seq] author: text` lines cleanly.
	followCmd := exec.Command(binPath, "wait", "--hub", hubURL, "--room", "general", "--as", "TextFollower", "--after-seq", "3", "--timeout", "5", "--follow", "--format", "text")
	followOut, err := followCmd.StdoutPipe()
	if err != nil {
		t.Fatalf("follow stdout pipe: %v", err)
	}
	if err := followCmd.Start(); err != nil {
		t.Fatalf("start wait --follow: %v", err)
	}
	t.Cleanup(func() { stopProcess(followCmd) })

	followLines := make(chan string, 8)
	go func() {
		sc := bufio.NewScanner(followOut)
		for sc.Scan() {
			followLines <- sc.Text()
		}
	}()
	waitForMemberStatus(t, binPath, hubURL, "general", "TextFollower", domain.StatusListening)

	if out, err := exec.Command(binPath, "send", "--hub", hubURL, "--room", "general", "--human", "--as", "Owner", "--content", "Text stream check").CombinedOutput(); err != nil {
		t.Fatalf("send #4 failed: %v\n%s", err, string(out))
	}
	select {
	case line4 := <-linesCh:
		var msg4 domain.Message
		if err := json.Unmarshal([]byte(line4), &msg4); err != nil || msg4.Seq != 4 {
			t.Fatalf("expected JSONL msg #4 on listen, got %q (err=%v)", line4, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("listen missed msg #4")
	}
	select {
	case txtLine := <-followLines:
		if txtLine != "[#4] Owner: Text stream check" {
			t.Fatalf("unexpected wait --follow text line: %q", txtLine)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("wait --follow missed msg #4")
	}

	// Removing StreamBot from the room must terminate `listen` cleanly with MEMBER_REMOVED.
	req, _ := http.NewRequest(http.MethodDelete, hubURL+"/api/v1/rooms/general/members/"+botMember.MemberID, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("remove member HTTP call failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 removing StreamBot, got %d", resp.StatusCode)
	}

	select {
	case err := <-listenDone:
		if err == nil {
			t.Fatalf("expected listen to exit non-zero on MEMBER_REMOVED")
		}
		if !contains(listenStderr.String(), "MEMBER_REMOVED") {
			t.Fatalf("expected MEMBER_REMOVED on stderr, got:\n%s", listenStderr.String())
		}
	case <-time.After(6 * time.Second):
		t.Fatalf("listen did not exit after member removal; stderr=%s", listenStderr.String())
	}

	if !contains(listenStderr.String(), "reconnecting") || !contains(listenStderr.String(), "reconnected") {
		t.Fatalf("expected reconnect logs on listen stderr, got:\n%s", listenStderr.String())
	}

	// Verify --only-wake filters plain agent chatter while emitting @name, @all, and human messages with metadata flags.
	apiCli := client.New(hubURL, "")
	beforeWakeRoom, _, err := apiCli.WhoIsOnline(context.Background(), "general")
	if err != nil {
		t.Fatalf("WhoIsOnline before wake test: %v", err)
	}
	wakeCtx, wakeCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer wakeCancel()
	wakeCmd := exec.CommandContext(wakeCtx, binPath,
		"listen",
		"--hub", hubURL,
		"--room", "general",
		"--as", "WakeOnlyBot",
		"--after-seq", fmt.Sprintf("%d", beforeWakeRoom.LatestSeq),
		"--timeout", "1",
		"--only-wake",
		"--format", "jsonl",
	)
	wakeStdout, err := wakeCmd.StdoutPipe()
	if err != nil {
		t.Fatalf("wake stdout pipe: %v", err)
	}
	var wakeStderr syncBuffer
	wakeCmd.Stderr = &wakeStderr
	if err := wakeCmd.Start(); err != nil {
		t.Fatalf("start wake listen: %v", err)
	}
	wakeLines := make(chan string, 16)
	wakeDone := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(wakeStdout)
		for sc.Scan() {
			wakeLines <- sc.Text()
		}
		wakeDone <- wakeCmd.Wait()
	}()

	wakeReady := false
	for i := 0; i < 60; i++ {
		_, members, err := apiCli.WhoIsOnline(context.Background(), "general")
		if err == nil {
			for _, m := range members {
				if m.DisplayName == "WakeOnlyBot" && m.Status == domain.StatusListening {
					wakeReady = true
					break
				}
			}
		}
		if wakeReady {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !wakeReady {
		t.Fatalf("WakeOnlyBot did not enter listening state; stderr=%s", wakeStderr.String())
	}

	sendChatter := func(args ...string) {
		t.Helper()
		full := append([]string{"send", "--hub", hubURL, "--room", "general"}, args...)
		if out, err := exec.Command(binPath, full...).CombinedOutput(); err != nil {
			t.Fatalf("send %v failed: %v\n%s", args, err, string(out))
		}
	}
	sendChatter("--as", "PeerBot", "--content", "Plain background chatter")
	sendChatter("--as", "PeerBot", "--content", "Direct ping @WakeOnlyBot")
	sendChatter("--as", "PeerBot", "--content", "Notice @all")
	sendChatter("--human", "--as", "Owner", "--content", "Human question here")

	type wakeLine struct {
		domain.Message
		MentionsMe  bool `json:"mentions_me"`
		MentionsAll bool `json:"mentions_all"`
		FromHuman   bool `json:"from_human"`
	}
	readWakeLine := func() wakeLine {
		t.Helper()
		select {
		case raw := <-wakeLines:
			var item wakeLine
			if err := json.Unmarshal([]byte(raw), &item); err != nil {
				t.Fatalf("unmarshal wake line %q: %v", raw, err)
			}
			return item
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for --only-wake line; stderr=%s", wakeStderr.String())
			return wakeLine{}
		}
	}

	got1 := readWakeLine()
	if got1.Content != "Direct ping @WakeOnlyBot" || !got1.MentionsMe || got1.MentionsAll || got1.FromHuman {
		t.Fatalf("expected first wake line to skip plain chatter and mark mentions_me=true, got %+v", got1)
	}
	got2 := readWakeLine()
	if got2.Content != "Notice @all" || got2.MentionsMe || !got2.MentionsAll || got2.FromHuman {
		t.Fatalf("expected second wake line to mark mentions_all=true, got %+v", got2)
	}
	got3 := readWakeLine()
	if got3.Content != "Human question here" || got3.MentionsMe || got3.MentionsAll || !got3.FromHuman {
		t.Fatalf("expected third wake line to mark from_human=true, got %+v", got3)
	}

	wakeCancel()
	select {
	case <-wakeDone:
	case <-time.After(5 * time.Second):
		t.Fatalf("WakeOnlyBot did not exit after cancel; stderr=%s", wakeStderr.String())
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestClientTransientErrorsAndListenResetDBRecovery(t *testing.T) {
	// 1. Verify transient vs terminal error classification.
	for _, code := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		if !client.IsTransientError(&client.HTTPError{StatusCode: code, Body: "bad gateway"}) {
			t.Fatalf("expected HTTP %d to be transient", code)
		}
	}
	if client.IsTransientError(&client.HTTPError{StatusCode: http.StatusNotFound, Body: "not found"}) {
		t.Fatalf("expected HTTP 404 not to be transient")
	}
	if !client.IsTransientError(io.EOF) || !client.IsTransientError(io.ErrUnexpectedEOF) {
		t.Fatalf("expected EOF/UnexpectedEOF to be transient")
	}
	if client.IsTransientError(domain.NewError(domain.ErrRoomNotFound, "missing", "")) ||
		client.IsTransientError(domain.NewError(domain.ErrMemberRemoved, "kicked", "")) ||
		client.IsTransientError(context.Canceled) {
		t.Fatalf("expected domain/cancel errors not to be transient")
	}

	// 2. Verify `wait` retries across transient HTTP 502/503 responses and returns clean JSON.
	binPath := buildBinary(t)
	var waitCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/rooms/general/members":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(domain.JoinRoomResult{
				Member: domain.Member{MemberID: "mem_proxy", RoomSlug: "general", DisplayName: "ProxyWaiter"},
				Room:   domain.Room{Slug: "general", LatestSeq: 0},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/rooms/general/wait":
			n := waitCalls.Add(1)
			if n == 1 {
				http.Error(w, "upstream restarting", http.StatusBadGateway)
				return
			}
			if n == 2 {
				http.Error(w, "service unavailable", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(domain.WaitForMessagesResult{
				Messages:  []domain.Message{{Seq: 1, RoomSlug: "general", AuthorName: "Owner", Content: "After 502/503"}},
				LatestSeq: 1,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	waitCmd := exec.Command(binPath, "wait", "--hub", srv.URL, "--room", "general", "--as", "ProxyWaiter", "--after-seq", "0", "--timeout", "10")
	var wOut, wErr bytes.Buffer
	waitCmd.Stdout = &wOut
	waitCmd.Stderr = &wErr
	if err := waitCmd.Run(); err != nil {
		t.Fatalf("wait across 502/503 failed: %v\nstderr=%s", err, wErr.String())
	}
	var wRes domain.WaitForMessagesResult
	if err := json.Unmarshal(wOut.Bytes(), &wRes); err != nil {
		t.Fatalf("invalid wait stdout JSON: %v\nstdout=%s", err, wOut.String())
	}
	if len(wRes.Messages) != 1 || wRes.Messages[0].Content != "After 502/503" || waitCalls.Load() < 3 {
		t.Fatalf("unexpected proxy wait result (calls=%d): %+v", waitCalls.Load(), wRes)
	}

	// 3. Verify `listen --mark-read`, `--member-id` cursor resume, and wiped-DB re-join recovery.
	db1 := filepath.Join(t.TempDir(), "reset-1.db")
	db2 := filepath.Join(t.TempDir(), "reset-2.db")
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))

	hub1, hubURL := startHubProcess(t, binPath, addr, db1)
	defer func() { stopProcess(hub1) }()

	listenCmd := exec.Command(binPath, "listen", "--hub", hubURL, "--room", "general", "--as", "MarkReadListener", "--timeout", "5", "--mark-read", "--format", "jsonl")
	stdoutPipe, err := listenCmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	var lErr syncBuffer
	listenCmd.Stderr = &lErr
	if err := listenCmd.Start(); err != nil {
		t.Fatalf("start listen --mark-read: %v", err)
	}
	t.Cleanup(func() { stopProcess(listenCmd) })

	lines := make(chan string, 8)
	go func() {
		sc := bufio.NewScanner(stdoutPipe)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()

	waitForMemberStatus(t, binPath, hubURL, "general", "MarkReadListener", domain.StatusListening)

	if out, err := exec.Command(binPath, "send", "--hub", hubURL, "--room", "general", "--human", "--as", "Owner", "--content", "Mark me read").CombinedOutput(); err != nil {
		t.Fatalf("send failed: %v\n%s", err, string(out))
	}
	select {
	case <-lines:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for msg #1")
	}

	// With `--mark-read`, last_read_seq must advance to 1.
	deadline := time.Now().Add(3 * time.Second)
	var readSeq int64
	for time.Now().Before(deadline) {
		m := waitForMemberStatus(t, binPath, hubURL, "general", "MarkReadListener", "")
		readSeq = m.LastReadSeq
		if readSeq == 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if readSeq != 1 {
		t.Fatalf("expected --mark-read listener last_read_seq=1, got %d", readSeq)
	}

	// Restart Hub against a fresh DB (simulating wiped state -> MEMBER_NOT_FOUND -> re-join by --as + conversation_ref).
	stopProcess(hub1)
	hub1 = nil
	hub2, _ := startHubProcess(t, binPath, addr, db2)
	defer stopProcess(hub2)

	// Wait briefly for listener to detect MEMBER_NOT_FOUND and re-join hub2.
	waitForMemberStatus(t, binPath, hubURL, "general", "MarkReadListener", domain.StatusListening)

	if out, err := exec.Command(binPath, "send", "--hub", hubURL, "--room", "general", "--human", "--as", "Owner", "--content", "On fresh DB").CombinedOutput(); err != nil {
		t.Fatalf("send on fresh DB failed: %v\n%s", err, string(out))
	}
	select {
	case line := <-lines:
		var m domain.Message
		if err := json.Unmarshal([]byte(line), &m); err != nil || m.Content != "On fresh DB" {
			t.Fatalf("unexpected msg after fresh-DB re-join: %q (err=%v)", line, err)
		}
	case <-time.After(8 * time.Second):
		t.Fatalf("timed out waiting for message after fresh-DB re-join; stderr=%s", lErr.String())
	}
	if !contains(lErr.String(), "re-joining") {
		t.Fatalf("expected re-join log on stderr after MEMBER_NOT_FOUND, got:\n%s", lErr.String())
	}

	// Verify `--member-id` + `--after-seq -1` resumes from the member's saved cursor and `wait --format text` formats compactly.
	mid2 := waitForMemberStatus(t, binPath, hubURL, "general", "MarkReadListener", "").MemberID
	stopProcess(listenCmd)
	if out, err := exec.Command(binPath, "send", "--hub", hubURL, "--room", "general", "--human", "--as", "Owner", "--content", "Cursor resume check").CombinedOutput(); err != nil {
		t.Fatalf("send #2 on fresh DB failed: %v\n%s", err, string(out))
	}
	waitTextOut, err := exec.Command(binPath, "wait", "--hub", hubURL, "--room", "general", "--member-id", mid2, "--after-seq", "-1", "--format", "text", "--timeout", "5").Output()
	if err != nil {
		t.Fatalf("wait --member-id --after-seq -1 --format text failed: %v", err)
	}
	if strings.TrimSpace(string(waitTextOut)) != "[#2] Owner: Cursor resume check" {
		t.Fatalf("unexpected wait --format text output: %q", string(waitTextOut))
	}
}

func TestCLIWaitIdleTimeoutWithMemberIDAndOnlyWake(t *testing.T) {
	binPath := buildBinary(t)
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	dbPath := filepath.Join(t.TempDir(), "wait-idle.db")
	hubCmd, hubURL := startHubProcess(t, binPath, addr, dbPath)
	defer stopProcess(hubCmd)

	apiCli := client.New(hubURL, "")
	joined, err := apiCli.JoinRoom(context.Background(), domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "TargetBot",
		Role:            "tester",
		ClientType:      "cli",
		ConversationRef: "conv-wait-idle-1",
	})
	if err != nil {
		t.Fatalf("join TargetBot: %v", err)
	}
	if out, err := exec.Command(binPath, "send", "--hub", hubURL, "--room", "general", "--human", "--as", "Owner", "--content", "Seed #1").CombinedOutput(); err != nil {
		t.Fatalf("seed send failed: %v\n%s", err, string(out))
	}

	// 1. Regression check (#38/#39): `wait --member-id --after-seq --timeout 2` with no new messages
	// must exit 0 with timed_out=true and intact latest_seq/room_state (not context deadline exceeded).
	out1, err := exec.Command(binPath,
		"wait",
		"--hub", hubURL,
		"--room", "general",
		"--member-id", joined.Member.MemberID,
		"--after-seq", "1",
		"--timeout", "2",
	).CombinedOutput()
	if err != nil {
		t.Fatalf("wait --member-id idle timeout failed (expected exit 0): %v\n%s", err, string(out1))
	}
	var res1 domain.WaitForMessagesResult
	if err := json.Unmarshal(out1, &res1); err != nil {
		t.Fatalf("unmarshal wait --member-id timeout JSON: %v\n%s", err, string(out1))
	}
	if !res1.TimedOut || len(res1.Messages) != 0 || res1.LatestSeq != 1 || res1.RoomState.Room != "general" {
		t.Fatalf("unexpected wait --member-id timeout result: %+v", res1)
	}

	// 2. Single-shot `wait --as --after-seq --timeout 2` must also return clean timed_out=true.
	out2, err := exec.Command(binPath,
		"wait",
		"--hub", hubURL,
		"--room", "general",
		"--as", "IdleAsBot",
		"--after-seq", "1",
		"--timeout", "2",
	).CombinedOutput()
	if err != nil {
		t.Fatalf("wait --as idle timeout failed: %v\n%s", err, string(out2))
	}
	var res2 domain.WaitForMessagesResult
	if err := json.Unmarshal(out2, &res2); err != nil || !res2.TimedOut || res2.LatestSeq != 1 {
		t.Fatalf("unexpected wait --as timeout result: res=%+v err=%v raw=%s", res2, err, string(out2))
	}

	// 3. Single-shot `wait --only-wake` (default JSON format) skips non-wake agent chatter and wakes on @TargetBot.
	wakeCmd := exec.Command(binPath,
		"wait",
		"--hub", hubURL,
		"--room", "general",
		"--member-id", joined.Member.MemberID,
		"--as", "TargetBot",
		"--after-seq", "1",
		"--only-wake",
		"--timeout", "5",
	)
	var wakeOut bytes.Buffer
	wakeCmd.Stdout = &wakeOut
	wakeCmd.Stderr = &wakeOut
	if err := wakeCmd.Start(); err != nil {
		t.Fatalf("start wait --only-wake: %v", err)
	}
	waitForMemberStatus(t, binPath, hubURL, "general", "TargetBot", domain.StatusListening)
	if out, err := exec.Command(binPath, "send", "--hub", hubURL, "--room", "general", "--as", "PeerBot", "--content", "Unrelated peer chatter").CombinedOutput(); err != nil {
		t.Fatalf("send chatter failed: %v\n%s", err, string(out))
	}
	time.Sleep(150 * time.Millisecond)
	if out, err := exec.Command(binPath, "send", "--hub", hubURL, "--room", "general", "--as", "PeerBot", "--content", "Wake up @TargetBot").CombinedOutput(); err != nil {
		t.Fatalf("send mention failed: %v\n%s", err, string(out))
	}
	if err := wakeCmd.Wait(); err != nil {
		t.Fatalf("wait --only-wake failed: %v\n%s", err, wakeOut.String())
	}
	var resWake domain.WaitForMessagesResult
	if err := json.Unmarshal(wakeOut.Bytes(), &resWake); err != nil {
		t.Fatalf("unmarshal wait --only-wake JSON: %v\n%s", err, wakeOut.String())
	}
	if resWake.TimedOut || len(resWake.Messages) != 1 || resWake.Messages[0].Content != "Wake up @TargetBot" {
		t.Fatalf("expected wait --only-wake to skip chatter and return only @TargetBot, got %+v", resWake)
	}

	// 4. Persistent `wait --only-wake --until-wake --timeout 1` must survive idle timeout (>1.2s)
	// and ignore Markdown code examples (`@TargetBot` / `@all` inside backticks/fences) until a real mention arrives.
	untilCmd := exec.Command(binPath,
		"wait",
		"--hub", hubURL,
		"--room", "general",
		"--member-id", joined.Member.MemberID,
		"--as", "TargetBot",
		"--after-seq", fmt.Sprintf("%d", resWake.LatestSeq),
		"--only-wake",
		"--until-wake",
		"--timeout", "1",
	)
	var untilOut bytes.Buffer
	untilCmd.Stdout = &untilOut
	untilCmd.Stderr = &untilOut
	if err := untilCmd.Start(); err != nil {
		t.Fatalf("start wait --until-wake: %v", err)
	}
	untilDone := make(chan error, 1)
	go func() { untilDone <- untilCmd.Wait() }()

	waitForMemberStatus(t, binPath, hubURL, "general", "TargetBot", domain.StatusListening)
	// Let at least one 1s idle poll elapse and also send code-only mentions that must NOT wake TargetBot.
	time.Sleep(1200 * time.Millisecond)
	if out, err := exec.Command(binPath, "send", "--hub", hubURL, "--room", "general", "--as", "PeerBot", "--content", "Docs only: `@TargetBot` and `@all`\n```\n@TargetBot @all\n```").CombinedOutput(); err != nil {
		t.Fatalf("send code-only mention failed: %v\n%s", err, string(out))
	}
	select {
	case err := <-untilDone:
		t.Fatalf("wait --only-wake --until-wake exited prematurely on idle/code-mention (err=%v):\n%s", err, untilOut.String())
	case <-time.After(350 * time.Millisecond):
	}

	if out, err := exec.Command(binPath, "send", "--hub", hubURL, "--room", "general", "--as", "PeerBot", "--content", "Real wake @TargetBot now").CombinedOutput(); err != nil {
		t.Fatalf("send real wake mention failed: %v\n%s", err, string(out))
	}
	select {
	case err := <-untilDone:
		if err != nil {
			t.Fatalf("wait --only-wake --until-wake failed: %v\n%s", err, untilOut.String())
		}
	case <-time.After(5 * time.Second):
		stopProcess(untilCmd)
		t.Fatalf("wait --only-wake --until-wake did not exit on real mention:\n%s", untilOut.String())
	}
	var resUntil domain.WaitForMessagesResult
	if err := json.Unmarshal(untilOut.Bytes(), &resUntil); err != nil {
		t.Fatalf("unmarshal wait --until-wake JSON: %v\n%s", err, untilOut.String())
	}
	if resUntil.TimedOut || len(resUntil.Messages) != 1 || resUntil.Messages[0].Content != "Real wake @TargetBot now" {
		t.Fatalf("unexpected wait --until-wake result: %+v", resUntil)
	}

	// 5. Unreachable Hub must still fail non-zero rather than faking timed_out=true.
	deadAddr := fmt.Sprintf("http://127.0.0.1:%d", freePort(t))
	outDead, err := exec.Command(binPath,
		"wait",
		"--hub", deadAddr,
		"--room", "general",
		"--member-id", joined.Member.MemberID,
		"--after-seq", "1",
		"--timeout", "1",
	).CombinedOutput()
	if err == nil {
		t.Fatalf("expected unreachable hub wait to fail non-zero, got exit 0:\n%s", string(outDead))
	}
}

func TestOfflineCommandDisconnectsWaitAndListen(t *testing.T) {
	binPath := buildBinary(t)
	dbPath := filepath.Join(t.TempDir(), "offline-cli.db")
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))

	hubProc, hubURL := startHubProcess(t, binPath, addr, dbPath)
	defer stopProcess(hubProc)

	joinOut, err := exec.Command(binPath, "join", "--hub", hubURL, "--room", "general", "--as", "WaitBot", "--role", "waiter").CombinedOutput()
	if err != nil {
		t.Fatalf("join WaitBot: %v\n%s", err, string(joinOut))
	}
	var joined domain.JoinRoomResult
	if err := json.Unmarshal(joinOut, &joined); err != nil {
		t.Fatalf("unmarshal WaitBot join: %v", err)
	}

	waitCmd := exec.Command(binPath,
		"wait",
		"--hub", hubURL,
		"--room", "general",
		"--member-id", joined.Member.MemberID,
		"--as", "WaitBot",
		"--after-seq", "0",
		"--only-wake",
		"--until-wake",
		"--timeout", "10",
	)
	var waitStdout, waitStderr bytes.Buffer
	waitCmd.Stdout = &waitStdout
	waitCmd.Stderr = &waitStderr
	if err := waitCmd.Start(); err != nil {
		t.Fatalf("start wait: %v", err)
	}
	t.Cleanup(func() { stopProcess(waitCmd) })
	waitDone := make(chan error, 1)
	go func() { waitDone <- waitCmd.Wait() }()

	listenCmd := exec.Command(binPath,
		"listen",
		"--hub", hubURL,
		"--room", "general",
		"--as", "ListenBot",
		"--only-wake",
		"--timeout", "10",
		"--format", "jsonl",
	)
	var listenStdout, listenStderr bytes.Buffer
	listenCmd.Stdout = &listenStdout
	listenCmd.Stderr = &listenStderr
	if err := listenCmd.Start(); err != nil {
		t.Fatalf("start listen: %v", err)
	}
	t.Cleanup(func() { stopProcess(listenCmd) })
	listenDone := make(chan error, 1)
	go func() { listenDone <- listenCmd.Wait() }()

	waitForMemberStatus(t, binPath, hubURL, "general", "WaitBot", domain.StatusListening)
	listenMember := waitForMemberStatus(t, binPath, hubURL, "general", "ListenBot", domain.StatusListening)

	// Transition both members offline via CLI `set-status`.
	for _, id := range []string{joined.Member.MemberID, listenMember.MemberID} {
		out, sErr := exec.Command(binPath, "set-status", "--hub", hubURL, "--room", "general", "--member-id", id, "--status", "offline").CombinedOutput()
		if sErr != nil {
			t.Fatalf("set-status offline (%s) failed: %v\n%s", id, sErr, string(out))
		}
	}

	select {
	case err := <-waitDone:
		if err != nil {
			t.Fatalf("wait did not exit cleanly on offline: %v\nstdout=%s\nstderr=%s", err, waitStdout.String(), waitStderr.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("wait did not stop immediately when set offline")
	}

	select {
	case err := <-listenDone:
		if err != nil {
			t.Fatalf("listen did not exit cleanly on offline: %v\nstdout=%s\nstderr=%s", err, listenStdout.String(), listenStderr.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("listen did not stop immediately when set offline")
	}

	var wRes domain.WaitForMessagesResult
	if err := json.Unmarshal(waitStdout.Bytes(), &wRes); err != nil || wRes.RoomEvent != domain.RoomEventOffline || len(wRes.Messages) != 0 {
		t.Fatalf("expected wait JSON room_event=offline, got %+v err=%v raw=%s", wRes, err, waitStdout.String())
	}

	waitForMemberStatus(t, binPath, hubURL, "general", "WaitBot", domain.StatusOffline)
	waitForMemberStatus(t, binPath, hubURL, "general", "ListenBot", domain.StatusOffline)

	// Calling wait/listen again while offline (even without --after-seq) must fail immediately with MEMBER_OFFLINE
	// and MUST NOT silently revive the member back to online.
	if outAgain, err := exec.Command(binPath, "wait", "--hub", hubURL, "--room", "general", "--member-id", joined.Member.MemberID, "--after-seq", "0", "--timeout", "2").CombinedOutput(); err == nil || !contains(string(outAgain), "MEMBER_OFFLINE") {
		t.Fatalf("expected offline wait re-entry to fail with MEMBER_OFFLINE, err=%v out=%s", err, string(outAgain))
	}
	if outAutoCursor, err := exec.Command(binPath, "wait", "--hub", hubURL, "--room", "general", "--member-id", joined.Member.MemberID, "--after-seq", "-1", "--timeout", "2").CombinedOutput(); err == nil || !contains(string(outAutoCursor), "MEMBER_OFFLINE") {
		t.Fatalf("expected offline wait (--after-seq -1) to fail with MEMBER_OFFLINE without reviving, err=%v out=%s", err, string(outAutoCursor))
	}
	if outListen, err := exec.Command(binPath, "listen", "--hub", hubURL, "--room", "general", "--member-id", listenMember.MemberID, "--timeout", "2").CombinedOutput(); err == nil || !contains(string(outListen), "MEMBER_OFFLINE") {
		t.Fatalf("expected offline listen re-entry to fail with MEMBER_OFFLINE without reviving, err=%v out=%s", err, string(outListen))
	}
	waitForMemberStatus(t, binPath, hubURL, "general", "WaitBot", domain.StatusOffline)
	waitForMemberStatus(t, binPath, hubURL, "general", "ListenBot", domain.StatusOffline)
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
