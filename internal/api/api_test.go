package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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

	// MCP tools/list -> must list all 17 tools.
	_, listOut := mcpCall(t, ts.URL, sid, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/list",
	})
	tools := listOut["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 17 {
		t.Fatalf("expected 17 MCP tools, got %d", len(tools))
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
