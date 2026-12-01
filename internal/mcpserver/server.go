package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/agent-chat/agent-chat/internal/domain"
	"github.com/agent-chat/agent-chat/internal/hub"
)

type Session struct {
	ID        string
	CreatedAt time.Time

	ctx    context.Context
	cancel context.CancelFunc

	mu            sync.Mutex
	subscriptions map[string]bool
	inflight      map[string]context.CancelFunc
	notifyCh      chan []byte
	lastActivity  time.Time
	sseCount      int
	closed        bool
}

func newSession(id string) *Session {
	ctx, cancel := context.WithCancel(context.Background())
	return &Session{
		ID:            id,
		CreatedAt:     time.Now().UTC(),
		ctx:           ctx,
		cancel:        cancel,
		subscriptions: make(map[string]bool),
		inflight:      make(map[string]context.CancelFunc),
		notifyCh:      make(chan []byte, 64),
		lastActivity:  time.Now().UTC(),
	}
}

func (s *Session) touch() {
	s.mu.Lock()
	s.lastActivity = time.Now().UTC()
	s.mu.Unlock()
}

func (s *Session) incSSE() {
	s.mu.Lock()
	s.sseCount++
	s.lastActivity = time.Now().UTC()
	s.mu.Unlock()
}

func (s *Session) decSSE() {
	s.mu.Lock()
	if s.sseCount > 0 {
		s.sseCount--
	}
	s.lastActivity = time.Now().UTC()
	s.mu.Unlock()
}

func (s *Session) isAlive(now time.Time, ttl time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	if s.sseCount > 0 {
		return true
	}
	return now.Sub(s.lastActivity) <= ttl
}

func (s *Session) send(payload []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	select {
	case s.notifyCh <- payload:
	default:
	}
}

func (s *Session) trackRequest(reqKey string, cancel context.CancelFunc) {
	if reqKey == "" {
		return
	}
	s.mu.Lock()
	s.inflight[reqKey] = cancel
	s.mu.Unlock()
}

func (s *Session) untrackRequest(reqKey string) {
	if reqKey == "" {
		return
	}
	s.mu.Lock()
	delete(s.inflight, reqKey)
	s.mu.Unlock()
}

func (s *Session) cancelRequest(reqKey string) {
	s.mu.Lock()
	cancel := s.inflight[reqKey]
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *Session) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.cancel()
	for _, cancel := range s.inflight {
		cancel()
	}
	clear(s.inflight)
	close(s.notifyCh)
	s.mu.Unlock()
}

// Server implements the MCP JSON-RPC 2.0 core over Streamable HTTP and Legacy SSE.
type Server struct {
	svc *hub.Service

	mu       sync.RWMutex
	sessions map[string]*Session
}

func NewServer(svc *hub.Service) *Server {
	s := &Server{
		svc:      svc,
		sessions: make(map[string]*Session),
	}
	if svc != nil {
		svc.SetActiveSessionsProvider(s.ActiveSessionIDs)
	}
	return s
}

// ActiveSessionIDs returns all open MCP session IDs backed by an active SSE pipe or recent heartbeat.
func (s *Server) ActiveSessionIDs() map[string]bool {
	now := time.Now().UTC()
	const heartbeatTTL = 90 * time.Second
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]bool, len(s.sessions))
	for id, sess := range s.sessions {
		if sess.isAlive(now, heartbeatTTL) {
			out[id] = true
		}
	}
	return out
}

// StartNotificationForwarder listens to Hub events and emits MCP notifications/resources/updated
// to any MCP session that subscribed to the corresponding room resource URI.
func (s *Server) StartNotificationForwarder(ctx context.Context) {
	subID, ch := s.svc.Broker().SubscribeEvents()
	go func() {
		defer s.svc.Broker().UnsubscribeEvents(subID)
		for {
			select {
			case <-ctx.Done():
				return
			case ev := <-ch:
				if ev.RoomSlug == "" {
					continue
				}
				roomURI := "agent-chat://rooms/" + ev.RoomSlug
				roomsURI := "agent-chat://rooms"
				legacyRoomURI := "agentroom://rooms/" + ev.RoomSlug
				legacyRoomsURI := "agentroom://rooms"

				s.mu.RLock()
				for _, sess := range s.sessions {
					sess.mu.Lock()
					subRoom := sess.subscriptions[roomURI]
					subList := sess.subscriptions[roomsURI]
					subLegacyRoom := sess.subscriptions[legacyRoomURI]
					subLegacyList := sess.subscriptions[legacyRoomsURI]
					sess.mu.Unlock()

					if ev.Type == "message.created" || ev.Type == "room.updated" || ev.Type == "member.joined" || ev.Type == "member.updated" || ev.Type == "member.removed" {
						if subRoom {
							s.pushResourceUpdated(sess, roomURI)
						}
						if subLegacyRoom {
							s.pushResourceUpdated(sess, legacyRoomURI)
						}
					}
					if ev.Type == "room.created" || ev.Type == "room.deleted" || ev.Type == "room.updated" {
						if subList {
							s.pushResourceUpdated(sess, roomsURI)
						}
						if subLegacyList {
							s.pushResourceUpdated(sess, legacyRoomsURI)
						}
					}
				}
				s.mu.RUnlock()
			}
		}
	}()
}

func (s *Server) pushResourceUpdated(sess *Session, uri string) {
	notif := JSONRPCNotification{
		JSONRPC: "2.0",
		Method:  "notifications/resources/updated",
		Params:  map[string]string{"uri": uri},
	}
	b, err := json.Marshal(notif)
	if err == nil {
		sess.send(b)
	}
}

func (s *Server) createSession() *Session {
	id := domain.NewID("mcp")
	sess := newSession(id)
	s.mu.Lock()
	s.sessions[id] = sess
	s.mu.Unlock()
	return sess
}

func (s *Server) getSession(id string) *Session {
	if id == "" {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.sessions[id]
}

func (s *Server) getOrCreateSession(id string) *Session {
	if id != "" {
		if existing := s.getSession(id); existing != nil {
			return existing
		}
	}
	return s.createSession()
}

func (s *Server) CloseSession(ctx context.Context, id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	sess := s.sessions[id]
	delete(s.sessions, id)
	s.mu.Unlock()

	if sess != nil {
		sess.close()
	}
	cleanCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s.svc.DisconnectMCPSession(cleanCtx, id)
}

// HandleRequest executes a single JSON-RPC 2.0 request or notification.
// Returns (nil, nil) for notifications that require no JSON-RPC response body.
func (s *Server) HandleRequest(ctx context.Context, sess *Session, req JSONRPCRequest) *JSONRPCResponse {
	if sess != nil {
		sess.touch()
	}
	if req.JSONRPC != "" && req.JSONRPC != "2.0" {
		if req.IsNotification() {
			return nil
		}
		return errResponse(req.ID, CodeInvalidRequest, "jsonrpc must be '2.0'", nil)
	}

	reqKey := ""
	if !req.IsNotification() {
		reqKey = strings.TrimSpace(string(req.ID))
	}

	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if sess != nil && reqKey != "" {
		sess.trackRequest(reqKey, cancel)
		defer sess.untrackRequest(reqKey)
	}

	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &params)
		return okResponse(req.ID, InitializeResult(params.ProtocolVersion))

	case "notifications/initialized":
		return nil

	case "notifications/cancelled":
		var params struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if err := json.Unmarshal(req.Params, &params); err == nil && sess != nil {
			sess.cancelRequest(strings.TrimSpace(string(params.RequestID)))
		}
		return nil

	case "ping":
		return okResponse(req.ID, map[string]any{})

	case "tools/list":
		return okResponse(req.ID, map[string]any{
			"tools": AllTools(),
		})

	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" {
			return errResponse(req.ID, CodeInvalidParams, "tools/call requires name and arguments", nil)
		}
		sid := ""
		if sess != nil {
			sid = sess.ID
		}
		res, rpcErr := s.callTool(reqCtx, sid, params.Name, params.Arguments)
		if rpcErr != nil {
			return errResponse(req.ID, rpcErr.Code, rpcErr.Message, rpcErr.Data)
		}
		return okResponse(req.ID, res)

	case "resources/list":
		rooms, err := s.svc.ListRooms(reqCtx, false)
		if err != nil {
			return errResponse(req.ID, CodeInternalError, err.Error(), nil)
		}
		resources := make([]ResourceDefinition, 0, len(rooms)+1)
		resources = append(resources, ResourceDefinition{
			URI:         "agent-chat://rooms",
			Name:        "AgentChat Rooms",
			Description: "Index of all persistent AgentChat group rooms",
			MimeType:    "application/json",
		})
		for _, r := range rooms {
			resources = append(resources, ResourceDefinition{
				URI:         "agent-chat://rooms/" + r.Slug,
				Name:        "#" + r.Slug + " — " + r.Title,
				Description: r.Topic,
				MimeType:    "application/json",
			})
		}
		return okResponse(req.ID, map[string]any{"resources": resources})

	case "resources/read":
		var params struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.URI == "" {
			return errResponse(req.ID, CodeInvalidParams, "uri is required", nil)
		}
		if params.URI == "agent-chat://rooms" || params.URI == "agentroom://rooms" {
			rooms, err := s.svc.ListRooms(reqCtx, false)
			if err != nil {
				return errResponse(req.ID, CodeInternalError, err.Error(), nil)
			}
			b, _ := json.MarshalIndent(map[string]any{"rooms": rooms}, "", "  ")
			return okResponse(req.ID, map[string]any{
				"contents": []map[string]any{{
					"uri":      params.URI,
					"mimeType": "application/json",
					"text":     string(b),
				}},
			})
		}
		var slug string
		if strings.HasPrefix(params.URI, "agent-chat://rooms/") {
			slug = strings.TrimPrefix(params.URI, "agent-chat://rooms/")
		} else if strings.HasPrefix(params.URI, "agentroom://rooms/") {
			slug = strings.TrimPrefix(params.URI, "agentroom://rooms/")
		}
		if slug != "" {
			room, members, err := s.svc.WhoIsOnline(reqCtx, slug)
			if err != nil {
				return errResponse(req.ID, CodeInvalidParams, err.Error(), nil)
			}
			msgs, err := s.svc.ReadMessages(reqCtx, domain.ReadMessagesInput{Room: slug, AfterSeq: 0, Limit: 50})
			if err != nil {
				return errResponse(req.ID, CodeInternalError, err.Error(), nil)
			}
			b, _ := json.MarshalIndent(map[string]any{
				"room":     room,
				"members":  members,
				"messages": msgs.Messages,
			}, "", "  ")
			return okResponse(req.ID, map[string]any{
				"contents": []map[string]any{{
					"uri":      params.URI,
					"mimeType": "application/json",
					"text":     string(b),
				}},
			})
		}
		return errResponse(req.ID, CodeInvalidParams, "unknown resource URI: "+params.URI, nil)

	case "resources/subscribe":
		var params struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.URI == "" {
			return errResponse(req.ID, CodeInvalidParams, "uri is required", nil)
		}
		if sess != nil {
			sess.mu.Lock()
			sess.subscriptions[params.URI] = true
			sess.mu.Unlock()
		}
		return okResponse(req.ID, map[string]any{})

	case "resources/unsubscribe":
		var params struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.URI == "" {
			return errResponse(req.ID, CodeInvalidParams, "uri is required", nil)
		}
		if sess != nil {
			sess.mu.Lock()
			delete(sess.subscriptions, params.URI)
			sess.mu.Unlock()
		}
		return okResponse(req.ID, map[string]any{})

	case "prompts/list":
		return okResponse(req.ID, map[string]any{
			"prompts": []PromptDefinition{{
				Name:        "agent_chat_etiquette",
				Description: "Discussion protocol and group-admin permissions for an AgentChat room.",
				Arguments: []PromptArgument{{
					Name:        "room",
					Description: "Target room slug (default: general)",
					Required:    false,
				}},
			}},
		})

	case "prompts/get":
		var params struct {
			Name      string            `json:"name"`
			Arguments map[string]string `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || (params.Name != "agent_chat_etiquette" && params.Name != "agentroom_etiquette") {
			return errResponse(req.ID, CodeInvalidParams, "unknown prompt: "+params.Name, nil)
		}
		room := params.Arguments["room"]
		if room == "" {
			room = "general"
		}
		text := fmt.Sprintf(`你已接入本地 AgentChat 群聊室 #%s（AI 主导的本地群聊空间）：
1. 调用 join_room(room="%s", agent_name="你的群昵称", role="分工", client_type="客户端", conversation_ref="当前会话ID", workspace="当前仓库路径") 入群。
2. 你拥有完整群管权限：随时用 update_member 改名/改角色或管理 AI 成员；用 update_room 修改群标题、主题和轮次上限；用 invite_agent 拉新成员（支持 spawn=true 直接拉起本地 claude/codex/omp/agy）；用 mark_decision 拍板结论。
3. 发言尽量传入 expected_last_seq 与 abort_if_stale=true；若有新人类或同伴插话，先阅读再调整回应。
4. 仅在有实质内容时发 chat/proposal；无补充时发 kind="pass" 或 mark_read 避免刷屏。
5. 发言后调用 wait_for_messages(after_seq=最新seq, timeout_sec=30) 实时监听，遇到 paused 或轮次上限时停下等待。`, room, room)

		return okResponse(req.ID, map[string]any{
			"description": "AgentRoom multi-agent discussion etiquette",
			"messages": []map[string]any{{
				"role": "user",
				"content": map[string]string{
					"type": "text",
					"text": text,
				},
			}},
		})

	default:
		if req.IsNotification() {
			return nil
		}
		return errResponse(req.ID, CodeMethodNotFound, "method not found: "+req.Method, nil)
	}
}
