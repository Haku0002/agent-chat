package bridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/agent-chat/agent-chat/internal/mcpserver"
)

type StdioConfig struct {
	HubURL    string
	Token     string
	AutoStart bool
	DBPath    string
	Stdin     io.Reader
	Stdout    io.Writer
	Stderr    io.Writer
}

// RunStdioBridge runs a stateless MCP stdio <-> Hub Streamable HTTP bridge.
// It never writes diagnostic output to Stdout, supports concurrent in-flight tool calls
// (such as wait_for_messages alongside notifications/cancelled), forwards SSE notifications,
// responds to initialize/tools/list in < 5ms even during cold auto-start,
// and cleanly terminates the remote MCP session on EOF/shutdown.
func RunStdioBridge(ctx context.Context, cfg StdioConfig) error {
	hubURL := strings.TrimRight(cfg.HubURL, "/")
	if hubURL == "" {
		hubURL = DefaultHubURL
	}

	bridgeCtx, cancelBridge := context.WithCancel(ctx)
	defer cancelBridge()

	// Kick off Hub auto-start asynchronously if Hub isn't already alive so
	// initial MCP handshake (initialize + tools/list) never hits tight client
	// startup timeouts such as omp's 250ms window.
	var (
		bootMu   sync.Mutex
		bootDone chan struct{}
		bootErr  error
	)
	if cfg.AutoStart {
		probeCtx, probeCancel := context.WithTimeout(bridgeCtx, 80*time.Millisecond)
		alive := CheckHealth(probeCtx, hubURL)
		probeCancel()
		if !alive {
			bootDone = make(chan struct{})
			go func() {
				defer close(bootDone)
				err := EnsureHubRunning(bridgeCtx, AutoStartConfig{
					HubURL: hubURL,
					Token:  cfg.Token,
					DBPath: cfg.DBPath,
				})
				bootMu.Lock()
				bootErr = err
				bootMu.Unlock()
			}()
		}
	}

	waitForBoot := func(reqCtx context.Context) error {
		if bootDone == nil {
			return nil
		}
		select {
		case <-bootDone:
			bootMu.Lock()
			err := bootErr
			bootMu.Unlock()
			return err
		case <-reqCtx.Done():
			return reqCtx.Err()
		}
	}

	isBootPending := func() bool {
		if bootDone == nil {
			return false
		}
		select {
		case <-bootDone:
			return false
		default:
			return true
		}
	}

	httpClient := &http.Client{
		// No global timeout because wait_for_messages can legitimately block up to 120s.
		Transport: &http.Transport{
			MaxIdleConns:        16,
			MaxIdleConnsPerHost: 16,
			IdleConnTimeout:     90 * time.Second,
		},
	}

	var (
		writeMu     sync.Mutex
		sessMu      sync.RWMutex
		sessionID   string
		initPayload []byte
		sseCancel   context.CancelFunc

		subMu          sync.Mutex
		subscribedURIs = make(map[string]bool)
		boundMembers   = make(map[string][2]string) // memberID -> [room, memberID]

		reinitMu sync.Mutex

		inflightMu sync.Mutex
		inflight   = make(map[string]context.CancelFunc)
		wg         sync.WaitGroup
	)

	getSessionID := func() string {
		sessMu.RLock()
		defer sessMu.RUnlock()
		return sessionID
	}

	writeLine := func(b []byte) error {
		trimmed := bytes.TrimSpace(b)
		if len(trimmed) == 0 {
			return nil
		}
		// Compact single-line JSON for strict newline-delimited MCP stdio framing.
		var compacted bytes.Buffer
		if err := json.Compact(&compacted, trimmed); err == nil {
			trimmed = compacted.Bytes()
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		if _, err := cfg.Stdout.Write(append(trimmed, '\n')); err != nil {
			return err
		}
		return nil
	}

	var reinitializeSession func(reqCtx context.Context, staleSID string)

	startSSE := func(sid string) {
		sessMu.Lock()
		if sseCancel != nil {
			sseCancel()
		}
		sseCtx, cancel := context.WithCancel(bridgeCtx)
		sseCancel = cancel
		sessMu.Unlock()

		wg.Add(1)
		go func() {
			defer wg.Done()
			req, err := http.NewRequestWithContext(sseCtx, http.MethodGet, hubURL+"/mcp", nil)
			if err != nil {
				return
			}
			req.Header.Set("Accept", "text/event-stream")
			req.Header.Set(mcpserver.SessionHeader, sid)
			if cfg.Token != "" {
				req.Header.Set("Authorization", "Bearer "+cfg.Token)
			}
			resp, err := httpClient.Do(req)
			if err == nil {
				if resp.StatusCode == http.StatusOK {
					reader := bufio.NewReader(resp.Body)
					for {
						line, rErr := reader.ReadString('\n')
						if rErr != nil {
							break
						}
						line = strings.TrimRight(line, "\r\n")
						if strings.HasPrefix(line, "data:") {
							data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
							if data != "" {
								_ = writeLine([]byte(data))
							}
						}
					}
				}
				_ = resp.Body.Close()
			}

			// If the Hub restarted and dropped our SSE stream unexpectedly while this bridge is
			// still alive and bound to sid, reconnect promptly so clients receive
			// notifications/tools/list_changed and member heartbeats rebind within ~1s.
			if sseCtx.Err() != nil || bridgeCtx.Err() != nil || getSessionID() != sid {
				return
			}
			backoff := 400 * time.Millisecond
			for attempt := 0; attempt < 6; attempt++ {
				timer := time.NewTimer(backoff)
				select {
				case <-sseCtx.Done():
					timer.Stop()
					return
				case <-bridgeCtx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
				if getSessionID() != sid {
					return
				}
				rCtx, rCancel := context.WithTimeout(bridgeCtx, 4*time.Second)
				if cfg.AutoStart {
					_ = EnsureHubRunning(rCtx, AutoStartConfig{
						HubURL: hubURL,
						Token:  cfg.Token,
						DBPath: cfg.DBPath,
					})
				}
				if reinitializeSession != nil {
					reinitializeSession(rCtx, sid)
				}
				rCancel()
				if getSessionID() != sid {
					return
				}
				backoff *= 2
				if backoff > 3*time.Second {
					backoff = 3 * time.Second
				}
			}
		}()
	}

	resubscribeAll := func(sid string) {
		subMu.Lock()
		uris := make([]string, 0, len(subscribedURIs))
		for uri := range subscribedURIs {
			uris = append(uris, uri)
		}
		subMu.Unlock()
		if len(uris) == 0 {
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, uri := range uris {
				if bridgeCtx.Err() != nil {
					return
				}
				payload, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      "resub-" + uri,
					"method":  "resources/subscribe",
					"params":  map[string]string{"uri": uri},
				})
				subCtx, subCancel := context.WithTimeout(bridgeCtx, 3*time.Second)
				req, err := http.NewRequestWithContext(subCtx, http.MethodPost, hubURL+"/mcp", bytes.NewReader(payload))
				if err == nil {
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set(mcpserver.SessionHeader, sid)
					if cfg.Token != "" {
						req.Header.Set("Authorization", "Bearer "+cfg.Token)
					}
					if resp, err := httpClient.Do(req); err == nil {
						_, _ = io.Copy(io.Discard, resp.Body)
						_ = resp.Body.Close()
					}
				}
				subCancel()
			}
		}()
	}

	rebindAllMembers := func(sid string) {
		subMu.Lock()
		pairs := make([][2]string, 0, len(boundMembers))
		for _, pair := range boundMembers {
			pairs = append(pairs, pair)
		}
		subMu.Unlock()
		if len(pairs) == 0 || sid == "" {
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, pair := range pairs {
				if bridgeCtx.Err() != nil {
					return
				}
				hbCtx, hbCancel := context.WithTimeout(bridgeCtx, 3*time.Second)
				endpoint := fmt.Sprintf("%s/api/v1/rooms/%s/members/%s/heartbeat", hubURL, pair[0], pair[1])
				req, err := http.NewRequestWithContext(hbCtx, http.MethodPost, endpoint, bytes.NewReader([]byte(`{}`)))
				if err == nil {
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set(mcpserver.SessionHeader, sid)
					if cfg.Token != "" {
						req.Header.Set("Authorization", "Bearer "+cfg.Token)
					}
					if resp, err := httpClient.Do(req); err == nil {
						_, _ = io.Copy(io.Discard, resp.Body)
						_ = resp.Body.Close()
					}
				}
				hbCancel()
			}
		}()
	}

	adoptSession := func(newSID string, replaySubs bool) {
		if newSID == "" {
			return
		}
		sessMu.Lock()
		prevSID := sessionID
		hasInit := len(initPayload) > 0
		changed := prevSID != newSID
		sessionID = newSID
		sessMu.Unlock()
		if changed {
			startSSE(newSID)
			if replaySubs {
				resubscribeAll(newSID)
				rebindAllMembers(newSID)
			}
			if prevSID != "" && hasInit {
				// Notify connected MCP clients to refresh tool schemas after a Hub restart.
				if notif, err := json.Marshal(mcpserver.JSONRPCNotification{
					JSONRPC: "2.0",
					Method:  "notifications/tools/list_changed",
				}); err == nil {
					_ = writeLine(notif)
				}
			}
		}
	}

	reinitializeSession = func(reqCtx context.Context, staleSID string) {
		reinitMu.Lock()
		defer reinitMu.Unlock()

		// Another concurrent retry may have already rotated the session.
		sessMu.RLock()
		curSID := sessionID
		savedInit := append([]byte(nil), initPayload...)
		sessMu.RUnlock()
		if curSID != "" && curSID != staleSID {
			return
		}
		if len(savedInit) == 0 {
			savedInit = []byte(`{"jsonrpc":"2.0","id":"reinit","method":"initialize","params":{"protocolVersion":"2025-03-26"}}`)
		}

		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, hubURL+"/mcp", bytes.NewReader(savedInit))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if cfg.Token != "" {
			req.Header.Set("Authorization", "Bearer "+cfg.Token)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()

		if newSID := resp.Header.Get(mcpserver.SessionHeader); newSID != "" {
			adoptSession(newSID, true)
		}
	}

	// Keep the MCP session heartbeat alive while the stdio pipe remains open so agents
	// editing code or running long test suites are never misclassified as offline.
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		hbBody := []byte(`{"jsonrpc":"2.0","id":"__agentchat_hb","method":"ping"}`)
		for {
			select {
			case <-bridgeCtx.Done():
				return
			case <-ticker.C:
				sid := getSessionID()
				if sid == "" {
					continue
				}
				hbCtx, hbCancel := context.WithTimeout(bridgeCtx, 3*time.Second)
				req, err := http.NewRequestWithContext(hbCtx, http.MethodPost, hubURL+"/mcp", bytes.NewReader(hbBody))
				if err == nil {
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set("Accept", "application/json")
					req.Header.Set(mcpserver.SessionHeader, sid)
					if cfg.Token != "" {
						req.Header.Set("Authorization", "Bearer "+cfg.Token)
					}
					resp, err := httpClient.Do(req)
					if err == nil {
						newSID := resp.Header.Get(mcpserver.SessionHeader)
						_, _ = io.Copy(io.Discard, resp.Body)
						_ = resp.Body.Close()
						if newSID != "" {
							adoptSession(newSID, true)
						}
					} else if cfg.AutoStart && bridgeCtx.Err() == nil {
						if ensureErr := EnsureHubRunning(hbCtx, AutoStartConfig{
							HubURL: hubURL,
							Token:  cfg.Token,
							DBPath: cfg.DBPath,
						}); ensureErr == nil {
							reinitializeSession(hbCtx, sid)
						}
					}
				}
				hbCancel()
			}
		}
	}()

	forwardRequest := func(reqCtx context.Context, rawLine []byte, isInit bool) {
		var rpcReq mcpserver.JSONRPCRequest
		if err := json.Unmarshal(rawLine, &rpcReq); err != nil {
			errResp := mcpserver.JSONRPCResponse{
				JSONRPC: "2.0",
				Error: &mcpserver.JSONRPCError{
					Code:    mcpserver.CodeParseError,
					Message: "invalid JSON-RPC line: " + err.Error(),
				},
			}
			b, _ := json.Marshal(errResp)
			_ = writeLine(b)
			return
		}

		if isInit {
			sessMu.Lock()
			initPayload = append([]byte(nil), rawLine...)
			sessMu.Unlock()

			// If Hub cold-start is still underway, answer initialize immediately so
			// tight-timeout clients (e.g. 250ms) never time out during daemon spawn.
			if isBootPending() {
				var params struct {
					ProtocolVersion string `json:"protocolVersion"`
				}
				_ = json.Unmarshal(rpcReq.Params, &params)
				resp := mcpserver.JSONRPCResponse{
					JSONRPC: "2.0",
					ID:      rpcReq.ID,
					Result:  mcpserver.InitializeResult(params.ProtocolVersion),
				}
				b, _ := json.Marshal(resp)
				_ = writeLine(b)
				return
			}
		}

		// tools/list is static and can also answer instantaneously during cold boot.
		if rpcReq.Method == "tools/list" && isBootPending() {
			resp := mcpserver.JSONRPCResponse{
				JSONRPC: "2.0",
				ID:      rpcReq.ID,
				Result:  map[string]any{"tools": mcpserver.AllTools()},
			}
			b, _ := json.Marshal(resp)
			_ = writeLine(b)
			return
		}

		// For all Hub-dependent calls (tools/call, resources/*, prompts/*), ensure the
		// Hub finished booting and we obtained a real Mcp-Session-Id first.
		if !isInit && rpcReq.Method != "notifications/initialized" && rpcReq.Method != "notifications/cancelled" {
			if err := waitForBoot(reqCtx); err != nil {
				if !rpcReq.IsNotification() && !errors.Is(err, context.Canceled) {
					errResp := mcpserver.JSONRPCResponse{
						JSONRPC: "2.0",
						ID:      rpcReq.ID,
						Error: &mcpserver.JSONRPCError{
							Code:    mcpserver.CodeInternalError,
							Message: fmt.Sprintf("failed to start AgentChat Hub at %s: %v", hubURL, err),
						},
					}
					b, _ := json.Marshal(errResp)
					_ = writeLine(b)
				}
				return
			}
			if getSessionID() == "" {
				reinitializeSession(reqCtx, "")
			}
		}

		// Track bound (room, member_id) pairs so Hub restarts automatically rebind mcp_session_id.
		if rpcReq.Method == "tools/call" {
			var tc struct {
				Name      string `json:"name"`
				Arguments struct {
					Room     string `json:"room"`
					MemberID string `json:"member_id"`
				} `json:"arguments"`
			}
			if err := json.Unmarshal(rpcReq.Params, &tc); err == nil && tc.Arguments.Room != "" && tc.Arguments.MemberID != "" {
				subMu.Lock()
				if tc.Name == "leave_room" {
					delete(boundMembers, tc.Arguments.MemberID)
				} else {
					boundMembers[tc.Arguments.MemberID] = [2]string{tc.Arguments.Room, tc.Arguments.MemberID}
				}
				subMu.Unlock()
			}
		}

		// Track resource subscriptions so they survive Hub restarts.
		if rpcReq.Method == "resources/subscribe" || rpcReq.Method == "resources/unsubscribe" {
			var params struct {
				URI string `json:"uri"`
			}
			if err := json.Unmarshal(rpcReq.Params, &params); err == nil && params.URI != "" {
				subMu.Lock()
				if rpcReq.Method == "resources/subscribe" {
					subscribedURIs[params.URI] = true
				} else {
					delete(subscribedURIs, params.URI)
				}
				subMu.Unlock()
			}
		}

		// Handle local cancellation immediately before forwarding.
		if rpcReq.Method == "notifications/cancelled" {
			var params struct {
				RequestID json.RawMessage `json:"requestId"`
			}
			if err := json.Unmarshal(rpcReq.Params, &params); err == nil {
				key := strings.TrimSpace(string(params.RequestID))
				inflightMu.Lock()
				if cancel := inflight[key]; cancel != nil {
					cancel()
				}
				inflightMu.Unlock()
			}
		}

		doPost := func() (*http.Response, string, error) {
			sid := getSessionID()
			httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, hubURL+"/mcp", bytes.NewReader(rawLine))
			if err != nil {
				return nil, sid, err
			}
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq.Header.Set("Accept", "application/json, text/event-stream")
			if sid != "" && !isInit {
				httpReq.Header.Set(mcpserver.SessionHeader, sid)
			}
			if cfg.Token != "" {
				httpReq.Header.Set("Authorization", "Bearer "+cfg.Token)
			}
			resp, err := httpClient.Do(httpReq)
			return resp, sid, err
		}

		resp, usedSID, err := doPost()
		if err != nil && cfg.AutoStart && reqCtx.Err() == nil {
			// Attempt transparent auto-start recovery if Hub restarted or wasn't up yet.
			if ensureErr := EnsureHubRunning(reqCtx, AutoStartConfig{
				HubURL: hubURL,
				Token:  cfg.Token,
				DBPath: cfg.DBPath,
			}); ensureErr == nil {
				if !isInit {
					reinitializeSession(reqCtx, usedSID)
				}
				resp, _, err = doPost()
			}
		}
		if err != nil {
			if rpcReq.IsNotification() || errors.Is(err, context.Canceled) {
				return
			}
			errResp := mcpserver.JSONRPCResponse{
				JSONRPC: "2.0",
				ID:      rpcReq.ID,
				Error: &mcpserver.JSONRPCError{
					Code:    mcpserver.CodeInternalError,
					Message: fmt.Sprintf("failed to reach AgentChat Hub at %s: %v", hubURL, err),
				},
			}
			b, _ := json.Marshal(errResp)
			_ = writeLine(b)
			return
		}
		defer resp.Body.Close()

		if newSID := resp.Header.Get(mcpserver.SessionHeader); newSID != "" {
			adoptSession(newSID, !isInit)
		}

		body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		if err != nil {
			return
		}
		if resp.StatusCode == http.StatusAccepted || len(bytes.TrimSpace(body)) == 0 {
			return
		}
		if resp.StatusCode >= 400 && !json.Valid(body) {
			if rpcReq.IsNotification() {
				return
			}
			errResp := mcpserver.JSONRPCResponse{
				JSONRPC: "2.0",
				ID:      rpcReq.ID,
				Error: &mcpserver.JSONRPCError{
					Code:    mcpserver.CodeInternalError,
					Message: fmt.Sprintf("Hub HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body))),
				},
			}
			b, _ := json.Marshal(errResp)
			_ = writeLine(b)
			return
		}
		if rpcReq.Method == "tools/call" {
			var respWrap struct {
				Result struct {
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
					IsError bool `json:"isError"`
				} `json:"result"`
			}
			if err := json.Unmarshal(body, &respWrap); err == nil && !respWrap.Result.IsError && len(respWrap.Result.Content) > 0 {
				var joined struct {
					Member struct {
						MemberID string `json:"member_id"`
						RoomSlug string `json:"room_slug"`
					} `json:"member"`
				}
				if err := json.Unmarshal([]byte(respWrap.Result.Content[0].Text), &joined); err == nil &&
					joined.Member.MemberID != "" && joined.Member.RoomSlug != "" {
					subMu.Lock()
					boundMembers[joined.Member.MemberID] = [2]string{joined.Member.RoomSlug, joined.Member.MemberID}
					subMu.Unlock()
				}
			}
		}
		_ = writeLine(body)
	}

	defer func() {
		cancelBridge()
		wg.Wait()
		if sid := getSessionID(); sid != "" {
			delCtx, delCancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
			defer delCancel()
			req, err := http.NewRequestWithContext(delCtx, http.MethodDelete, hubURL+"/mcp", nil)
			if err == nil {
				req.Header.Set(mcpserver.SessionHeader, sid)
				if cfg.Token != "" {
					req.Header.Set("Authorization", "Bearer "+cfg.Token)
				}
				if resp, err := httpClient.Do(req); err == nil {
					_ = resp.Body.Close()
				}
			}
		}
	}()

	reader := bufio.NewReaderSize(cfg.Stdin, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			trimmed := append([]byte(nil), bytes.TrimSpace(line)...)
			var peek struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			_ = json.Unmarshal(trimmed, &peek)

			if peek.Method == "initialize" {
				// Run initialize synchronously so Mcp-Session-Id is ready for subsequent requests.
				forwardRequest(bridgeCtx, trimmed, true)
			} else {
				reqCtx, reqCancel := context.WithCancel(bridgeCtx)
				reqKey := strings.TrimSpace(string(peek.ID))
				if reqKey != "" && reqKey != "null" {
					inflightMu.Lock()
					inflight[reqKey] = reqCancel
					inflightMu.Unlock()
				}
				wg.Add(1)
				go func(data []byte, key string, rCtx context.Context, rCancel context.CancelFunc) {
					defer wg.Done()
					defer rCancel()
					if key != "" && key != "null" {
						defer func() {
							inflightMu.Lock()
							delete(inflight, key)
							inflightMu.Unlock()
						}()
					}
					forwardRequest(rCtx, data, false)
				}(trimmed, reqKey, reqCtx, reqCancel)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			if bridgeCtx.Err() != nil {
				return nil
			}
			return err
		}
	}
}
