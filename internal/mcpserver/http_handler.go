package mcpserver

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

const SessionHeader = "Mcp-Session-Id"

// ServeStreamableHTTP implements MCP Streamable HTTP transport (POST, GET SSE, DELETE) on /mcp.
func (s *Server) ServeStreamableHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		s.handleStreamablePost(w, r)
	case http.MethodGet:
		s.handleStreamableSSE(w, r)
	case http.MethodDelete:
		sid := r.Header.Get(SessionHeader)
		if sid != "" {
			s.CloseSession(r.Context(), sid)
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleStreamablePost(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errResponse(nil, CodeParseError, "failed to read request body", nil))
		return
	}

	var req JSONRPCRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, errResponse(nil, CodeParseError, "invalid JSON-RPC payload: "+err.Error(), nil))
		return
	}

	sid := r.Header.Get(SessionHeader)
	var sess *Session
	if req.Method == "initialize" || sid != "" {
		// Reuses the active session when known, or mints a fresh server-generated
		// session ID if the Hub restarted and lost previous in-memory state.
		sess = s.getOrCreateSession(sid)
		w.Header().Set(SessionHeader, sess.ID)
	}

	resp := s.HandleRequest(r.Context(), sess, req)
	if resp == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleStreamableSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	sid := r.Header.Get(SessionHeader)
	if sid == "" {
		sid = r.URL.Query().Get("sessionId")
	}
	sess := s.getOrCreateSession(sid)
	sess.incSSE()
	defer sess.decSSE()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set(SessionHeader, sess.ID)
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			sess.touch()
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		case payload, open := <-sess.notifyCh:
			if !open {
				return
			}
			_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", payload)
			flusher.Flush()
		}
	}
}

// ServeLegacySSE implements 2024-11-05 HTTP+SSE MCP compatibility on /mcp/sse.
func (s *Server) ServeLegacySSE(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	sess := s.createSession()
	sess.incSSE()
	defer func() {
		sess.decSSE()
		s.CloseSession(r.Context(), sess.ID)
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	_, _ = fmt.Fprintf(w, "event: endpoint\ndata: /mcp/messages?sessionId=%s\n\n", sess.ID)
	flusher.Flush()

	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			sess.touch()
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		case payload, open := <-sess.notifyCh:
			if !open {
				return
			}
			_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", payload)
			flusher.Flush()
		}
	}
}

// ServeLegacyMessages handles POST /mcp/messages?sessionId=<id> for legacy SSE clients.
func (s *Server) ServeLegacyMessages(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	sid := r.URL.Query().Get("sessionId")
	sess := s.getSession(sid)
	if sess == nil {
		http.Error(w, "invalid or expired sessionId", http.StatusNotFound)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		http.Error(w, "failed to read body", http.StatusBadRequest)
		return
	}
	var req JSONRPCRequest
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "invalid JSON-RPC", http.StatusBadRequest)
		return
	}

	go func() {
		resp := s.HandleRequest(sess.ctx, sess, req)
		if resp != nil {
			if b, err := json.Marshal(resp); err == nil {
				sess.send(b)
			}
		}
	}()
	w.WriteHeader(http.StatusAccepted)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
