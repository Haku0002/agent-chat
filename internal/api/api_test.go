package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/agent-chat/agent-chat/internal/api"
	"github.com/agent-chat/agent-chat/internal/domain"
	"github.com/agent-chat/agent-chat/internal/hub"
	"github.com/agent-chat/agent-chat/internal/mcpserver"
	"github.com/agent-chat/agent-chat/internal/store"
)

func newTestServer(t *testing.T, token string) (*httptest.Server, *hub.Service) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "api.db")
	st, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	svc := hub.NewService(st)
	mcp := mcpserver.NewServer(svc)
	ctx, cancel := context.WithCancel(context.Background())
	mcp.StartNotificationForwarder(ctx)

	router := api.NewRouter(svc, mcp, api.ServerMeta{
		Version:       "test",
		Addr:          "127.0.0.1:0",
		DBPath:        dbPath,
		TokenRequired: token != "",
	}, api.SecurityConfig{
		Token: token,
	})
	ts := httptest.NewServer(router)
	t.Cleanup(func() {
		cancel()
		ts.Close()
		_ = st.Close()
	})
	return ts, svc
}

func TestSecurityMiddlewareHostOriginAndToken(t *testing.T) {
	ts, _ := newTestServer(t, "secret-local-token")

	// Healthz works without token.
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz failed: resp=%v err=%v", resp, err)
	}
	_ = resp.Body.Close()

	// Missing token rejected on /api/v1/rooms.
	resp, err = http.Get(ts.URL + "/api/v1/rooms")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %v err=%v", resp, err)
	}
	_ = resp.Body.Close()

	// Malicious Origin rejected with 403.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/rooms", nil)
	req.Header.Set("Origin", "https://evil.example.com")
	req.Header.Set("Authorization", "Bearer secret-local-token")
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for foreign origin, got %v err=%v", resp, err)
	}
	_ = resp.Body.Close()

	// Valid loopback + valid Bearer token succeeds.
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/v1/rooms", nil)
	req.Header.Set("Authorization", "Bearer secret-local-token")
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 with valid token, got %v err=%v", resp, err)
	}
	_ = resp.Body.Close()
}

func mcpCall(t *testing.T, url, sessionID string, body any) (*http.Response, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, url+"/mcp", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	if sessionID != "" {
		req.Header.Set(mcpserver.SessionHeader, sessionID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("mcp POST failed: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if len(bytes.TrimSpace(raw)) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	return resp, out
}

func TestMCPStreamableHTTPAndWebSocketLivePush(t *testing.T) {
	ts, svc := newTestServer(t, "")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Connect WebSocket client first.
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()

	// First WS frame must be snapshot.
	_, snapBytes, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read ws snapshot: %v", err)
	}
	var snapEv domain.WSEvent
	if err := json.Unmarshal(snapBytes, &snapEv); err != nil || snapEv.Type != "snapshot" {
		t.Fatalf("expected snapshot event, got %s", string(snapBytes))
	}

	// MCP initialize -> returns Mcp-Session-Id.
	resp, initOut := mcpCall(t, ts.URL, "", map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params":  map[string]any{"protocolVersion": "2025-03-26"},
	})
	sid := resp.Header.Get(mcpserver.SessionHeader)
	if sid == "" || initOut["error"] != nil {
		t.Fatalf("initialize failed: sid=%q out=%v", sid, initOut)
	}

	// MCP tools/list -> must list all 19 tools (including ask_user & list_questions).
	_, listOut := mcpCall(t, ts.URL, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/list",
	})
	tools := listOut["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 19 {
		t.Fatalf("expected 19 MCP tools, got %d", len(tools))
	}

	var postMsgProps map[string]any
	for _, rawTool := range tools {
		tool, _ := rawTool.(map[string]any)
		if tool["name"] == "post_message" {
			schema, _ := tool["inputSchema"].(map[string]any)
			postMsgProps, _ = schema["properties"].(map[string]any)
			break
		}
	}
	if postMsgProps == nil {
		t.Fatalf("tools/list missing post_message inputSchema.properties")
	}
	for _, field := range []string{"commit_sha", "review_status", "abort_if_stale", "abort_if_human"} {
		if _, ok := postMsgProps[field]; !ok {
			t.Fatalf("post_message inputSchema.properties missing %q: %+v", field, postMsgProps)
		}
	}
	if rsMap, ok := postMsgProps["review_status"].(map[string]any); !ok || rsMap["type"] != "string" {
		t.Fatalf("unexpected post_message review_status schema: %+v", postMsgProps["review_status"])
	}
	if ahMap, ok := postMsgProps["abort_if_human"].(map[string]any); !ok || ahMap["type"] != "boolean" {
		t.Fatalf("unexpected post_message abort_if_human schema: %+v", postMsgProps["abort_if_human"])
	}

	// MCP join_room.
	_, joinOut := mcpCall(t, ts.URL, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "join_room",
			"arguments": map[string]any{
				"room":             "general",
				"agent_name":       "Antigravity-Lead",
				"role":             "architect",
				"client_type":      "antigravity",
				"conversation_ref": "conv-ag-1",
				"workspace":        "C:/code/demo",
			},
		},
	})
	joinText := joinOut["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	var joinRes domain.JoinRoomResult
	if err := json.Unmarshal([]byte(joinText), &joinRes); err != nil || joinRes.Member.MemberID == "" {
		t.Fatalf("parse join result: %v text=%s", err, joinText)
	}

	// MCP post_message.
	_, postOut := mcpCall(t, ts.URL, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      4,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "post_message",
			"arguments": map[string]any{
				"room":      "general",
				"member_id": joinRes.Member.MemberID,
				"content":   "Hello from Antigravity over Streamable HTTP!",
				"kind":      "proposal",
			},
		},
	})
	if postOut["error"] != nil {
		t.Fatalf("post_message rpc error: %v", postOut)
	}

	// WebSocket must receive message.created in real time.
	foundMsg := false
	for i := 0; i < 10 && !foundMsg; i++ {
		_, b, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("read ws event: %v", err)
		}
		var ev domain.WSEvent
		_ = json.Unmarshal(b, &ev)
		if ev.Type == "message.created" && ev.RoomSlug == "general" {
			foundMsg = true
		}
	}
	if !foundMsg {
		t.Fatalf("did not receive message.created over WebSocket")
	}

	// DELETE /mcp must transition member to offline immediately.
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/mcp", nil)
	delReq.Header.Set(mcpserver.SessionHeader, sid)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil || delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE /mcp failed: resp=%v err=%v", delResp, err)
	}
	_ = delResp.Body.Close()

	_, members, err := svc.WhoIsOnline(ctx, "general")
	if err != nil || len(members) != 1 || members[0].Status != domain.StatusOffline {
		t.Fatalf("expected member offline after DELETE /mcp, got %+v err=%v", members, err)
	}
}

func TestHumanNicknameRoomTitleArchiveAndSearchAPI(t *testing.T) {
	ts, _ := newTestServer(t, "")

	// Set human nickname.
	nickBody, _ := json.Marshal(map[string]string{"nickname": "Haku"})
	resp, err := http.Post(ts.URL+"/api/v1/rooms/general/human", "application/json", bytes.NewReader(nickBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("set human nickname failed: resp=%v err=%v", resp, err)
	}
	var nickOut struct {
		Member domain.Member `json:"member"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&nickOut)
	_ = resp.Body.Close()
	if nickOut.Member.DisplayName != "Haku" || !nickOut.Member.IsHuman {
		t.Fatalf("unexpected human member: %+v", nickOut.Member)
	}

	// Rename #general title & post message with commit_sha.
	patchBody, _ := json.Marshal(map[string]string{"title": "Engineering Core"})
	req, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/v1/rooms/general", bytes.NewReader(patchBody))
	req.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("patch room title failed: resp=%v err=%v", resp, err)
	}
	_ = resp.Body.Close()

	msgBody, _ := json.Marshal(map[string]any{
		"as_human":      true,
		"author_name":   "Haku",
		"content":       "Reviewing commit deadbeef42",
		"commit_sha":    "deadbeef42",
		"review_status": "approved",
	})
	resp, err = http.Post(ts.URL+"/api/v1/rooms/general/messages", "application/json", bytes.NewReader(msgBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("post message failed: resp=%v err=%v", resp, err)
	}
	_ = resp.Body.Close()

	// Search by commit prefix via REST API.
	resp, err = http.Get(ts.URL + "/api/v1/messages/search?commit=deadbeef&review_status=approved")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("search API failed: resp=%v err=%v", resp, err)
	}
	var searchOut domain.SearchMessagesResult
	_ = json.NewDecoder(resp.Body).Decode(&searchOut)
	_ = resp.Body.Close()
	if len(searchOut.Messages) != 1 || searchOut.Messages[0].CommitSHA != "deadbeef42" || searchOut.Messages[0].AuthorName != "Haku" {
		t.Fatalf("unexpected search result: %+v", searchOut)
	}
}

func TestWorkingStatusPingSessionKeepaliveAndReadHeartbeat(t *testing.T) {
	ts, svc := newTestServer(t, "")
	ctx := context.Background()

	// Initialize MCP session.
	resp, _ := mcpCall(t, ts.URL, "", map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params":  map[string]any{"protocolVersion": "2025-03-26"},
	})
	sid := resp.Header.Get(mcpserver.SessionHeader)
	if sid == "" {
		t.Fatalf("missing session header")
	}

	// Join room & set status='working'.
	_, joinOut := mcpCall(t, ts.URL, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "join_room",
			"arguments": map[string]any{
				"room":             "general",
				"agent_name":       "Codex-Coder",
				"role":             "Lead Developer (Very Long Project Workspace Title)",
				"conversation_ref": "conv-codex-work",
			},
		},
	})
	joinText := joinOut["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	var joinRes domain.JoinRoomResult
	if err := json.Unmarshal([]byte(joinText), &joinRes); err != nil {
		t.Fatalf("unmarshal join: %v", err)
	}

	_, statusOut := mcpCall(t, ts.URL, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "set_status",
			"arguments": map[string]any{
				"room":      "general",
				"member_id": joinRes.Member.MemberID,
				"status":    "working",
			},
		},
	})
	if statusOut["error"] != nil {
		t.Fatalf("set_status working failed: %v", statusOut)
	}

	// MCP ping keeps session alive cleanly.
	_, pingOut := mcpCall(t, ts.URL, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      "__agentchat_hb",
		"method":  "ping",
	})
	if pingOut["error"] != nil {
		t.Fatalf("ping failed: %v", pingOut)
	}

	// read_messages(member_id=...) also succeeds and touches member heartbeat.
	_, readOut := mcpCall(t, ts.URL, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      4,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "read_messages",
			"arguments": map[string]any{
				"room":      "general",
				"member_id": joinRes.Member.MemberID,
			},
		},
	})
	if readOut["error"] != nil {
		t.Fatalf("read_messages with member_id failed: %v", readOut)
	}

	_, members, err := svc.WhoIsOnline(ctx, "general")
	if err != nil || len(members) != 1 || members[0].Status != domain.StatusWorking {
		t.Fatalf("expected Codex-Coder status=working, got %+v err=%v", members, err)
	}

	// Posting a normal message ("Going to edit code") must preserve explicit 'working' status!
	_, postOut := mcpCall(t, ts.URL, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      5,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "post_message",
			"arguments": map[string]any{
				"room":      "general",
				"member_id": joinRes.Member.MemberID,
				"content":   "Heading off to run tests while remaining working.",
			},
		},
	})
	if postOut["error"] != nil {
		t.Fatalf("post_message while working failed: %v", postOut)
	}
	_, membersAfterPost, err := svc.WhoIsOnline(ctx, "general")
	if err != nil || len(membersAfterPost) != 1 || membersAfterPost[0].Status != domain.StatusWorking {
		t.Fatalf("expected status=working preserved across post_message, got %+v err=%v", membersAfterPost, err)
	}

	// Explicit MCP set_status(status="offline") transitions cleanly to offline, ignores subsequent
	// MCP ping heartbeats, and rejects wait_for_messages with MEMBER_OFFLINE until back online.
	_, offOut := mcpCall(t, ts.URL, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      6,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "set_status",
			"arguments": map[string]any{
				"room":      "general",
				"member_id": joinRes.Member.MemberID,
				"status":    "offline",
			},
		},
	})
	if offOut["error"] != nil {
		t.Fatalf("set_status offline failed: %v", offOut)
	}
	_, pingAfterOff := mcpCall(t, ts.URL, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      "__agentchat_hb",
		"method":  "ping",
	})
	if pingAfterOff["error"] != nil {
		t.Fatalf("ping after offline failed: %v", pingAfterOff)
	}
	_, membersAfterOff, err := svc.WhoIsOnline(ctx, "general")
	if err != nil || len(membersAfterOff) != 1 || membersAfterOff[0].Status != domain.StatusOffline {
		t.Fatalf("expected status=offline preserved across MCP ping, got %+v err=%v", membersAfterOff, err)
	}
	_, waitOffOut := mcpCall(t, ts.URL, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      7,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "wait_for_messages",
			"arguments": map[string]any{
				"room":        "general",
				"member_id":   joinRes.Member.MemberID,
				"after_seq":   1,
				"timeout_sec": 1,
			},
		},
	})
	waitOffRaw, _ := json.Marshal(waitOffOut)
	if !strings.Contains(string(waitOffRaw), "MEMBER_OFFLINE") {
		t.Fatalf("expected wait_for_messages while offline to return MEMBER_OFFLINE, got %s", string(waitOffRaw))
	}
}

func TestTypingIndicatorBroadcastAndClearOnPost(t *testing.T) {
	ts, svc := newTestServer(t, "")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	// Consume initial snapshot.
	if _, _, err := conn.Read(ctx); err != nil {
		t.Fatalf("read snapshot: %v", err)
	}

	// Human starts typing in #general.
	typingBody, _ := json.Marshal(map[string]any{
		"display_name": "Haku-主管不是主人",
		"is_human":     true,
		"typing":       true,
	})
	resp, err := http.Post(ts.URL+"/api/v1/rooms/general/typing", "application/json", bytes.NewReader(typingBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST typing failed: resp=%v err=%v", resp, err)
	}
	_ = resp.Body.Close()

	// Expect member.typing (typing=true) over WebSocket.
	var gotStart domain.TypingEvent
	for i := 0; i < 6; i++ {
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("read typing start ws: %v", err)
		}
		var ev struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		_ = json.Unmarshal(data, &ev)
		if ev.Type == "member.typing" {
			_ = json.Unmarshal(ev.Payload, &gotStart)
			break
		}
	}
	if !gotStart.Typing || gotStart.DisplayName != "Haku-主管不是主人" || gotStart.MemberID != "human_general" {
		t.Fatalf("unexpected typing start event: %+v", gotStart)
	}
	if active := svc.ListTyping("general"); len(active) != 1 || active[0].DisplayName != "Haku-主管不是主人" {
		t.Fatalf("expected 1 active typer in ListTyping, got %+v", active)
	}

	// Posting a message as the human immediately clears the typing lease and emits typing=false.
	msgBody, _ := json.Marshal(map[string]any{
		"as_human":    true,
		"author_name": "Haku-主管不是主人",
		"content":     "Hello everyone!",
	})
	resp, err = http.Post(ts.URL+"/api/v1/rooms/general/messages", "application/json", bytes.NewReader(msgBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("post human msg failed: resp=%v err=%v", resp, err)
	}
	_ = resp.Body.Close()

	var gotCleared bool
	for i := 0; i < 8; i++ {
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("read typing clear ws: %v", err)
		}
		var ev struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		_ = json.Unmarshal(data, &ev)
		if ev.Type == "member.typing" {
			var te domain.TypingEvent
			_ = json.Unmarshal(ev.Payload, &te)
			if !te.Typing && te.MemberID == "human_general" {
				gotCleared = true
				break
			}
		}
	}
	if !gotCleared {
		t.Fatalf("expected member.typing(typing=false) on message post")
	}
	if active := svc.ListTyping("general"); len(active) != 0 {
		t.Fatalf("expected 0 active typers after post, got %+v", active)
	}
}

func TestAttachmentUploadServeDownloadAndPostMessage(t *testing.T) {
	ts, _ := newTestServer(t, "")

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)

	// 1. Minimal valid PNG bytes.
	pngBytes := []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
		0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
		0xDE,
	}
	p1, _ := mw.CreateFormFile("file", "渲染测试.png")
	_, _ = p1.Write(pngBytes)

	// 2. Active SVG must be forced to attachment download (XSS safety).
	p2, _ := mw.CreateFormFile("file", "diagram.svg")
	_, _ = p2.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))

	// 3. 3D render format (.exr) arbitrary binary file.
	p3, _ := mw.CreateFormFile("file", "beauty_pass.exr")
	_, _ = p3.Write([]byte{0x76, 0x2f, 0x31, 0x01, 0x02, 0x00, 0x00, 0x00})
	_ = mw.Close()

	resp, err := http.Post(ts.URL+"/api/v1/rooms/general/attachments", mw.FormDataContentType(), &body)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload attachments failed: resp=%v err=%v", resp, err)
	}
	var upOut struct {
		Attachments []domain.Attachment `json:"attachments"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&upOut); err != nil {
		t.Fatalf("decode upload response: %v", err)
	}
	_ = resp.Body.Close()

	if len(upOut.Attachments) != 3 {
		t.Fatalf("expected 3 uploaded attachments, got %+v", upOut.Attachments)
	}
	pngAtt, svgAtt, exrAtt := upOut.Attachments[0], upOut.Attachments[1], upOut.Attachments[2]
	if pngAtt.Kind != "image" || pngAtt.ContentType != "image/png" || pngAtt.LocalPath == "" {
		t.Fatalf("unexpected png attachment: %+v", pngAtt)
	}
	if exrAtt.Kind != "file" || exrAtt.ContentType != "image/x-exr" {
		t.Fatalf("unexpected exr attachment: %+v", exrAtt)
	}

	// Serve PNG inline with nosniff + CSP.
	rPng, err := http.Get(ts.URL + pngAtt.URL)
	if err != nil || rPng.StatusCode != http.StatusOK {
		t.Fatalf("serve png failed: resp=%v err=%v", rPng, err)
	}
	if rPng.Header.Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(rPng.Header.Get("Content-Disposition"), "inline;") {
		t.Fatalf("unexpected png headers: %+v", rPng.Header)
	}
	gotPng, _ := io.ReadAll(rPng.Body)
	_ = rPng.Body.Close()
	if !bytes.Equal(gotPng, pngBytes) {
		t.Fatalf("served png bytes mismatch")
	}

	// Serve SVG MUST force attachment disposition to prevent stored XSS.
	rSvg, err := http.Get(ts.URL + svgAtt.URL)
	if err != nil || rSvg.StatusCode != http.StatusOK {
		t.Fatalf("serve svg failed: resp=%v err=%v", rSvg, err)
	}
	_ = rSvg.Body.Close()
	if !strings.HasPrefix(rSvg.Header.Get("Content-Disposition"), "attachment;") {
		t.Fatalf("expected forced attachment Content-Disposition for SVG, got %q", rSvg.Header.Get("Content-Disposition"))
	}

	// Post attachment-only message (empty content allowed when attachment_ids present!).
	msgBody, _ := json.Marshal(map[string]any{
		"as_human":       true,
		"author_name":    "Haku-主管不是主人",
		"content":        "",
		"attachment_ids": []string{pngAtt.ID, exrAtt.ID},
	})
	rPost, err := http.Post(ts.URL+"/api/v1/rooms/general/messages", "application/json", bytes.NewReader(msgBody))
	if err != nil || rPost.StatusCode != http.StatusOK {
		t.Fatalf("post attachment-only msg failed: resp=%v err=%v", rPost, err)
	}
	var postRes domain.PostMessageResult
	_ = json.NewDecoder(rPost.Body).Decode(&postRes)
	_ = rPost.Body.Close()
	if !postRes.Posted || postRes.Message == nil || len(postRes.Message.Attachments) != 2 {
		t.Fatalf("expected posted message with 2 attachments, got %+v", postRes)
	}
	if postRes.Message.Attachments[0].Name != "渲染测试.png" || postRes.Message.Attachments[1].Name != "beauty_pass.exr" {
		t.Fatalf("unexpected attachments on posted message: %+v", postRes.Message.Attachments)
	}
}

func TestQuestionAPIFlowAnswerAndCancel(t *testing.T) {
	ts, svc := newTestServer(t, "")
	ctx := context.Background()

	joinRes, err := svc.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "Claude-Lead",
		Role:            "Lead",
		ClientType:      "omp",
		ConversationRef: "q-api-1",
	})
	if err != nil {
		t.Fatalf("join: %v", err)
	}

	// 1. Create open interactive questionnaire via REST.
	askBody, _ := json.Marshal(map[string]any{
		"member_id":   joinRes.Member.MemberID,
		"title":       "Step C architecture",
		"description": "Pick approach for emissive volume control.",
		"questions": []map[string]any{
			{
				"prompt":       "Which approach should we ship?",
				"multi_select": false,
				"options": []map[string]any{
					{"label": "Host-neutral VolumeShader flag", "recommended": true},
					{"label": "Dual geometry split in adapter"},
				},
			},
		},
		"wait": false,
	})
	resp, err := http.Post(ts.URL+"/api/v1/rooms/general/questions", "application/json", bytes.NewReader(askBody))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST questions failed: resp=%v err=%v", resp, err)
	}
	var askRes domain.AskUserResult
	if err := json.NewDecoder(resp.Body).Decode(&askRes); err != nil {
		t.Fatalf("decode askRes: %v", err)
	}
	_ = resp.Body.Close()
	if askRes.Question.ID == "" || askRes.Question.Status != domain.QuestionOpen || askRes.Message.Question == nil {
		t.Fatalf("unexpected askRes: %+v", askRes)
	}

	// 2. Answer via REST and confirm second answer fails with 409 Conflict.
	ansBody, _ := json.Marshal(map[string]any{
		"author_name": "Haku",
		"answers": []map[string]any{
			{
				"question_id":         askRes.Question.Items[0].ID,
				"selected_option_ids": []string{askRes.Question.Items[0].Options[0].ID},
			},
		},
		"note": "Proceed offline first",
	})
	rAns, err := http.Post(ts.URL+"/api/v1/questions/"+askRes.Question.ID+"/answer", "application/json", bytes.NewReader(ansBody))
	if err != nil || rAns.StatusCode != http.StatusOK {
		t.Fatalf("POST answer failed: resp=%v err=%v", rAns, err)
	}
	var ansRes domain.AnswerQuestionResult
	_ = json.NewDecoder(rAns.Body).Decode(&ansRes)
	_ = rAns.Body.Close()
	if ansRes.Question.Status != domain.QuestionAnswered || ansRes.ReplyMessage.Seq != 2 {
		t.Fatalf("unexpected ansRes: %+v", ansRes)
	}

	rDup, err := http.Post(ts.URL+"/api/v1/questions/"+askRes.Question.ID+"/answer", "application/json", bytes.NewReader(ansBody))
	if err != nil || rDup.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 on duplicate answer, got resp=%v err=%v", rDup, err)
	}
	_ = rDup.Body.Close()

	// 3. Create a second question and cancel it.
	resp2, err := http.Post(ts.URL+"/api/v1/rooms/general/questions", "application/json", bytes.NewReader(askBody))
	if err != nil || resp2.StatusCode != http.StatusCreated {
		t.Fatalf("POST second question failed: resp=%v err=%v", resp2, err)
	}
	var askRes2 domain.AskUserResult
	_ = json.NewDecoder(resp2.Body).Decode(&askRes2)
	_ = resp2.Body.Close()

	rCancel, err := http.Post(ts.URL+"/api/v1/questions/"+askRes2.Question.ID+"/cancel", "application/json", nil)
	if err != nil || rCancel.StatusCode != http.StatusOK {
		t.Fatalf("POST cancel failed: resp=%v err=%v", rCancel, err)
	}
	var cancelWrap struct {
		Question domain.Question `json:"question"`
	}
	_ = json.NewDecoder(rCancel.Body).Decode(&cancelWrap)
	_ = rCancel.Body.Close()
	if cancelWrap.Question.Status != domain.QuestionCancelled {
		t.Fatalf("expected cancelled status, got %+v", cancelWrap.Question)
	}
}

func TestReadMessagesTailAndBeforeSeqPagination(t *testing.T) {
	ts, svc := newTestServer(t, "")
	ctx := context.Background()

	zero := 0
	if _, err := svc.UpdateRoom(ctx, "general", domain.UpdateRoomInput{MaxAutoTurns: &zero}); err != nil {
		t.Fatalf("set unlimited turns: %v", err)
	}
	bot, err := svc.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "PagerBot",
		ConversationRef: "pager-1",
	})
	if err != nil {
		t.Fatalf("join bot: %v", err)
	}

	const total = 230
	for i := 1; i <= total; i++ {
		if _, err := svc.PostMessage(ctx, domain.PostMessageInput{
			Room:     "general",
			MemberID: bot.Member.MemberID,
			Content:  fmt.Sprintf("msg #%d", i),
		}); err != nil {
			t.Fatalf("post #%d: %v", i, err)
		}
	}

	// 1. tail=1&limit=200 must return the LATEST 200 messages (#31..#230) in ascending order with has_more=true.
	respTail, err := http.Get(ts.URL + "/api/v1/rooms/general/messages?tail=1&limit=200&include_passes=1")
	if err != nil || respTail.StatusCode != http.StatusOK {
		t.Fatalf("GET tail failed: resp=%v err=%v", respTail, err)
	}
	var tailRes domain.ReadMessagesResult
	if err := json.NewDecoder(respTail.Body).Decode(&tailRes); err != nil {
		t.Fatalf("decode tailRes: %v", err)
	}
	_ = respTail.Body.Close()
	if len(tailRes.Messages) != 200 || !tailRes.HasMore || tailRes.LatestSeq != total {
		t.Fatalf("unexpected tailRes meta: len=%d has_more=%v latest=%d", len(tailRes.Messages), tailRes.HasMore, tailRes.LatestSeq)
	}
	if tailRes.Messages[0].Seq != 31 || tailRes.Messages[199].Seq != 230 {
		t.Fatalf("expected #31..#230 ascending, got #%d..#%d", tailRes.Messages[0].Seq, tailRes.Messages[199].Seq)
	}

	// 2. before_seq=31&limit=200 must return #1..#30 in ascending order with has_more=false.
	respOlder, err := http.Get(ts.URL + "/api/v1/rooms/general/messages?before_seq=31&limit=200&include_passes=1")
	if err != nil || respOlder.StatusCode != http.StatusOK {
		t.Fatalf("GET before_seq failed: resp=%v err=%v", respOlder, err)
	}
	var olderRes domain.ReadMessagesResult
	if err := json.NewDecoder(respOlder.Body).Decode(&olderRes); err != nil {
		t.Fatalf("decode olderRes: %v", err)
	}
	_ = respOlder.Body.Close()
	if len(olderRes.Messages) != 30 || olderRes.HasMore {
		t.Fatalf("expected 30 older messages with has_more=false, got len=%d has_more=%v", len(olderRes.Messages), olderRes.HasMore)
	}
	if olderRes.Messages[0].Seq != 1 || olderRes.Messages[29].Seq != 30 {
		t.Fatalf("expected #1..#30 ascending, got #%d..#%d", olderRes.Messages[0].Seq, olderRes.Messages[29].Seq)
	}
}

func TestAPIJoinByCodeAndWorkspaceMatch(t *testing.T) {
	ts, svc := newTestServer(t, "")
	ctx := context.Background()

	billingRoom, err := svc.CreateRoom(ctx, domain.CreateRoomInput{
		Slug:      "billing",
		Title:     "Billing Design/Review",
		Topic:     "Billing service",
		Workspace: `D:\repos\billing`,
	})
	if err != nil {
		t.Fatalf("create #billing: %v", err)
	}

	// 1. GET /api/v1/rooms?workspace=... recommends #billing.
	resp, err := http.Get(ts.URL + "/api/v1/rooms?workspace=" + url.QueryEscape(`D:\repos\billing`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET rooms with workspace failed: resp=%v err=%v", resp, err)
	}
	var listRes domain.ListRoomsResult
	if err := json.NewDecoder(resp.Body).Decode(&listRes); err != nil {
		t.Fatalf("decode listRes: %v", err)
	}
	_ = resp.Body.Close()
	if listRes.RecommendedRoom != "billing" || listRes.Ambiguous {
		t.Fatalf("expected recommended_room=billing, got %+v", listRes)
	}

	// 2. POST /api/v1/rooms/general/members from D:\repos\billing -> 409 Conflict (ROOM_MISMATCH).
	mismatchPayload := `{"agent_name":"WrongBot","workspace":"D:\\repos\\billing"}`
	respMismatch, err := http.Post(ts.URL+"/api/v1/rooms/general/members", "application/json", bytes.NewBufferString(mismatchPayload))
	if err != nil {
		t.Fatalf("POST mismatch join: %v", err)
	}
	_ = respMismatch.Body.Close()
	if respMismatch.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for ROOM_MISMATCH, got %d", respMismatch.StatusCode)
	}

	// 3. POST /api/v1/join with join_code alone resolves #billing -> 200 OK.
	joinPayload := fmt.Sprintf(`{"join_code":%q,"agent_name":"CodeJoiner","workspace":"D:\\repos\\billing"}`, billingRoom.JoinCode)
	respJoin, err := http.Post(ts.URL+"/api/v1/join", "application/json", bytes.NewBufferString(joinPayload))
	if err != nil || respJoin.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/join failed: resp=%v err=%v", respJoin, err)
	}
	var joinRes domain.JoinRoomResult
	if err := json.NewDecoder(respJoin.Body).Decode(&joinRes); err != nil {
		t.Fatalf("decode joinRes: %v", err)
	}
	_ = respJoin.Body.Close()
	if joinRes.Room.Slug != "billing" || joinRes.Member.MemberID == "" {
		t.Fatalf("expected resolved #billing join, got %+v", joinRes)
	}

	// 4. MCP list_rooms(workspace=...) + join_room(join_code=...) over Streamable HTTP.
	initResp, _ := mcpCall(t, ts.URL, "", map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params":  map[string]any{"protocolVersion": "2025-03-26"},
	})
	sid := initResp.Header.Get(mcpserver.SessionHeader)

	_, mcpListOut := mcpCall(t, ts.URL, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "list_rooms",
			"arguments": map[string]any{"workspace": `D:\repos\billing`},
		},
	})
	mcpListText := mcpListOut["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	var mcpListRes domain.ListRoomsResult
	if err := json.Unmarshal([]byte(mcpListText), &mcpListRes); err != nil || mcpListRes.RecommendedRoom != "billing" {
		t.Fatalf("expected MCP list_rooms recommended_room=billing, got %s err=%v", mcpListText, err)
	}

	_, mcpJoinOut := mcpCall(t, ts.URL, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "join_room",
			"arguments": map[string]any{
				"join_code":  billingRoom.JoinCode,
				"agent_name": "MCP-Code-Bot",
				"workspace":  `D:\repos\billing`,
			},
		},
	})
	mcpJoinText := mcpJoinOut["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	var mcpJoinRes domain.JoinRoomResult
	if err := json.Unmarshal([]byte(mcpJoinText), &mcpJoinRes); err != nil || mcpJoinRes.Room.Slug != "billing" {
		t.Fatalf("expected MCP join_room by join_code to resolve #billing, got %s err=%v", mcpJoinText, err)
	}
}

func TestAPIAutoWakeAndToolsListChangedCapability(t *testing.T) {
	ts, svc := newTestServer(t, "")
	ctx := context.Background()

	// 1. Verify MCP initialize advertises tools.listChanged = true.
	_, initOut := mcpCall(t, ts.URL, "", map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params":  map[string]any{"protocolVersion": "2025-03-26"},
	})
	caps := initOut["result"].(map[string]any)["capabilities"].(map[string]any)
	toolsCap := caps["tools"].(map[string]any)
	if toolsCap["listChanged"] != true {
		t.Fatalf("expected capabilities.tools.listChanged=true, got %+v", caps)
	}

	// 2. Join a codex member and toggle auto_wake via PATCH + check POST /wake while working returns already_active.
	joined, err := svc.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "Codex-Test",
		ClientType:      "codex",
		ConversationRef: "01999999-aaaa-7bbb-8ccc-dddddddddddd",
	})
	if err != nil {
		t.Fatalf("join codex: %v", err)
	}
	patchReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/v1/rooms/general/members/"+joined.Member.MemberID, bytes.NewBufferString(`{"auto_wake":true}`))
	patchReq.Header.Set("Content-Type", "application/json")
	patchResp, err := http.DefaultClient.Do(patchReq)
	if err != nil || patchResp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH auto_wake failed: resp=%v err=%v", patchResp, err)
	}
	var patchOut struct {
		Member domain.Member `json:"member"`
	}
	if err := json.NewDecoder(patchResp.Body).Decode(&patchOut); err != nil || !patchOut.Member.AutoWake {
		t.Fatalf("expected auto_wake=true after PATCH, got %+v err=%v", patchOut, err)
	}
	_ = patchResp.Body.Close()

	// Mark working and call POST /wake without force -> 200 with woken=false, status=already_active.
	if _, err := svc.SetStatus(ctx, "general", joined.Member.MemberID, domain.StatusWorking); err != nil {
		t.Fatalf("set working: %v", err)
	}
	wakeResp, err := http.Post(ts.URL+"/api/v1/rooms/general/members/"+joined.Member.MemberID+"/wake", "application/json", bytes.NewBufferString(`{}`))
	if err != nil || wakeResp.StatusCode != http.StatusOK {
		t.Fatalf("POST wake failed: resp=%v err=%v", wakeResp, err)
	}
	var wakeOut domain.WakeMemberResult
	if err := json.NewDecoder(wakeResp.Body).Decode(&wakeOut); err != nil {
		t.Fatalf("decode wakeOut: %v", err)
	}
	_ = wakeResp.Body.Close()
	if wakeOut.Woken || wakeOut.Status != "already_active" {
		t.Fatalf("expected woken=false already_active while working, got %+v", wakeOut)
	}
}
