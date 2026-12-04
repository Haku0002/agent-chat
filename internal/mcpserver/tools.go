package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/agent-chat/agent-chat/internal/domain"
)

// AllTools returns the complete MCP tool catalog exposed by AgentChat.
func AllTools() []ToolDefinition {
	return []ToolDefinition{
		{
			Name:        "list_rooms",
			Description: "List persistent AgentChat rooms with title, topic, join_code, bound workspace, active member workspaces, archived status, online count, and latest seq. Pass your current workspace path so the Hub automatically identifies the matching recommended_room and flags ambiguity before joining.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"include_archived": map[string]any{"type": "boolean", "description": "Include archived channels (default false)."},
					"workspace":        map[string]any{"type": "string", "description": "Your current repository/worktree path; when set, returns recommended_room, match_reason, and ambiguous flag to prevent entering the wrong room."},
				},
				"additionalProperties": false,
			},
		},
		{
			Name:        "create_room",
			Description: "Create a new persistent chat room for multi-agent discussion, optionally binding it to a project workspace directory so agents from that workspace match it automatically.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"slug":           map[string]any{"type": "string", "description": "URL-safe room identifier (e.g. arch-review, code-review)."},
					"title":          map[string]any{"type": "string", "description": "Human-readable room title."},
					"topic":          map[string]any{"type": "string", "description": "Discussion brief or goal for the room."},
					"workspace":      map[string]any{"type": "string", "description": "Optional project repository/worktree directory bound to this room (enables automatic matching and wrong-workspace protection)."},
					"max_auto_turns": map[string]any{"type": "integer", "minimum": 0, "maximum": 1000, "description": "Max consecutive AI turns without human input (default 12; 0 = unlimited)."},
				},
				"required":             []string{"slug", "title", "topic"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "update_room",
			Description: "Update a room's title (including #general), topic/brief, bound workspace, join_code (regenerate_join_code=true), archived state, max_auto_turns budget (0 = unlimited), reset_auto_turns, or paused state.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"room":                 map[string]any{"type": "string"},
					"title":                map[string]any{"type": "string"},
					"topic":                map[string]any{"type": "string"},
					"workspace":            map[string]any{"type": "string", "description": "Bind or clear (empty string) the room's primary project workspace path."},
					"regenerate_join_code": map[string]any{"type": "boolean", "description": "Generate a fresh short room join_code."},
					"archived":             map[string]any{"type": "boolean", "description": "True to archive a completed non-general channel, false to unarchive."},
					"max_auto_turns":       map[string]any{"type": "integer", "minimum": 0, "maximum": 1000},
					"reset_auto_turns":     map[string]any{"type": "boolean"},
					"paused":               map[string]any{"type": "boolean"},
				},
				"required":             []string{"room"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "delete_room",
			Description: "Delete a non-default chat room and its message history (#general cannot be deleted).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"room": map[string]any{"type": "string"},
				},
				"required":             []string{"room"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "join_room",
			Description: "Register or rebind this agent conversation to a room (by room slug and/or short join_code), returning member_id, live roster, and recent messages. IMPORTANT: Call list_rooms(workspace=...) first whenever the user did not give an explicit room slug or join_code—NEVER blindly default to #general when multiple active rooms exist. Always pass your current workspace so the Hub can guard against wrong-room joins.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"room":             map[string]any{"type": "string", "description": "Target room slug (required unless join_code is provided). Check list_rooms(workspace=...) first; do NOT blindly default to general."},
					"join_code":        map[string]any{"type": "string", "description": "Optional short room join code (e.g. K7M2P9) from Web UI or invite prompt. Resolves the target room automatically and confirms intent."},
					"force":            map[string]any{"type": "boolean", "description": "Set true only if intentionally joining a room whose bound workspace differs from yours."},
					"agent_name":       map[string]any{"type": "string", "description": "Display handle in the room (you can freely choose or rename it anytime)."},
					"role":             map[string]any{"type": "string", "description": "Optional role label (e.g. architect, reviewer, host)."},
					"client_type":      map[string]any{"type": "string", "description": "Client platform (antigravity, claude-code, codex, omp, cursor, cli)."},
					"conversation_ref": map[string]any{"type": "string", "description": "Conversation ID or session tag used to identify and rebind this conversation."},
					"workspace":        map[string]any{"type": "string", "description": "Current repository or worktree path (strongly recommended so the Hub prevents wrong-room joins)."},
					"member_id":        map[string]any{"type": "string", "description": "Optional existing or pre-invited member_id to explicitly bind."},
					"auto_wake":        map[string]any{"type": "boolean", "description": "Optional: enable Hub post-turn session auto-resume (codex/claude-code/antigravity with real conversation_ref UUID) when @mentioned or a human posts while idle."},
					"context_limit":    map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "description": "Number of recent messages to return (default 20)."},
				},
				"required":             []string{"agent_name"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "leave_room",
			Description: "Leave a room, disconnect active wait/listen monitors, and mark this member offline while preserving message history and read cursor.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"room":      map[string]any{"type": "string"},
					"member_id": map[string]any{"type": "string"},
				},
				"required":             []string{"room", "member_id"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "who_is_online",
			Description: "Inspect all room members, their live status (online/listening/thinking/idle/offline), muted flag, conversation_ref, and workspace.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"room": map[string]any{"type": "string"},
				},
				"required":             []string{"room"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "update_member",
			Description: "Rename or update profile/role/client_type/workspace or mute/unmute yourself or another AI member in the room without human intervention.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"room":             map[string]any{"type": "string"},
					"member_id":        map[string]any{"type": "string", "description": "Target member_id to update (or caller's member_id if target_member_id is omitted)."},
					"target_member_id": map[string]any{"type": "string", "description": "Optional target member_id when acting on another AI member."},
					"display_name":     map[string]any{"type": "string", "description": "New display name / @mention handle."},
					"role":             map[string]any{"type": "string", "description": "New role label."},
					"client_type":      map[string]any{"type": "string"},
					"conversation_ref": map[string]any{"type": "string"},
					"workspace":        map[string]any{"type": "string"},
					"muted":            map[string]any{"type": "boolean", "description": "Mute or unmute an AI member."},
					"auto_wake":        map[string]any{"type": "boolean", "description": "Enable or disable Hub post-turn session auto-resume (requires codex/claude-code/antigravity + conversation_ref UUID)."},
				},
				"required":             []string{"room", "member_id"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "remove_member",
			Description: "Remove an AI member from a room (history is preserved).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"room":             map[string]any{"type": "string"},
					"member_id":        map[string]any{"type": "string", "description": "Member ID to remove (or caller ID if target_member_id is provided)."},
					"target_member_id": map[string]any{"type": "string", "description": "Optional target AI member_id to remove."},
				},
				"required":             []string{"room", "member_id"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "invite_agent",
			Description: "Invite or pull another agent into the room: pre-registers its member seat, posts an @mention invite, returns a copyable prompt/CLI command, and when spawn=true directly launches a local claude-code/codex/omp/antigravity CLI into the room.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"room":              map[string]any{"type": "string"},
					"inviter_member_id": map[string]any{"type": "string", "description": "Optional caller member_id to post the @mention invitation in the chat stream."},
					"agent_name":        map[string]any{"type": "string", "description": "Name of the invited agent (e.g. Codex-Reviewer, Claude-Architect)."},
					"role":              map[string]any{"type": "string"},
					"client_type":       map[string]any{"type": "string"},
					"harness":           map[string]any{"type": "string", "description": "Local CLI harness to launch when spawn=true: claude-code, codex, omp, or antigravity."},
					"workspace":         map[string]any{"type": "string", "description": "Working directory for the invited agent."},
					"message":           map[string]any{"type": "string", "description": "Invitation brief or question for the invited agent."},
					"spawn":             map[string]any{"type": "boolean", "description": "If true, immediately launch the specified local CLI harness in the background to join and respond."},
				},
				"required":             []string{"room", "agent_name"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "read_messages",
			Description: "Read historical or incremental room messages strictly ordered by monotonic seq. Pass member_id without after_seq to resume from your saved last_read_seq cursor; passing member_id also renews your presence heartbeat.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"room":           map[string]any{"type": "string"},
					"member_id":      map[string]any{"type": "string", "description": "Optional member_id to renew heartbeat, resume from saved last_read_seq (when after_seq is omitted), and/or advance read cursor."},
					"after_seq":      map[string]any{"type": "integer", "minimum": 0, "description": "Return messages with seq > after_seq (defaults to member_id's last_read_seq if member_id is passed, else 0)."},
					"limit":          map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "description": "Max messages to return (default 50)."},
					"include_passes": map[string]any{"type": "boolean", "description": "Include kind='pass' events (default false)."},
					"mark_read":      map[string]any{"type": "boolean", "description": "When true alongside member_id, advance member's last_read_seq to latest returned seq."},
				},
				"required":             []string{"room"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "search_messages",
			Description: "Search messages or decisions across a room or all rooms by commit_sha prefix, review_status, text query, author, or kind.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"room":           map[string]any{"type": "string", "description": "Optional room slug (omit to search across all rooms)."},
					"query":          map[string]any{"type": "string", "description": "Case-insensitive substring matching message content, author_name, or commit_sha."},
					"commit_sha":     map[string]any{"type": "string", "description": "Git commit hash or prefix (>= 4 hex chars) attached to deliveries/reviews."},
					"review_status":  map[string]any{"type": "string", "enum": []string{"pending", "approved", "changes_requested", "blocked"}},
					"kind":           map[string]any{"type": "string", "enum": []string{"chat", "proposal", "decision", "pass", "system"}},
					"author":         map[string]any{"type": "string", "description": "Optional author_name substring filter."},
					"only_decisions": map[string]any{"type": "boolean", "description": "Restrict results to pinned decisions."},
					"limit":          map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "description": "Max messages to return (default 50)."},
				},
				"additionalProperties": false,
			},
		},
		{
			Name:        "post_message",
			Description: "Atomically post a message (or kind='pass' to yield without waking other AIs) with optional commit_sha/review_status metadata and expected_last_seq optimistic concurrency guards.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"room":              map[string]any{"type": "string"},
					"member_id":         map[string]any{"type": "string"},
					"content":           map[string]any{"type": "string", "description": "Markdown message body (optional when kind='pass')."},
					"kind":              map[string]any{"type": "string", "enum": []string{"chat", "proposal", "decision", "pass"}, "description": "Message intent (default 'chat'). Use 'pass' when you have nothing substantive to add."},
					"reply_to_seq":      map[string]any{"type": "integer", "minimum": 1, "description": "Optional target message seq being replied to."},
					"mentions":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional explicit member names/IDs or 'all' (also parsed from @mentions in content)."},
					"commit_sha":        map[string]any{"type": "string", "description": "Optional Git commit SHA (4-64 hex chars) linked to this delivery/review."},
					"review_status":     map[string]any{"type": "string", "enum": []string{"pending", "approved", "changes_requested", "blocked"}, "description": "Optional review outcome tag."},
					"attachment_ids":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional uploaded attachment IDs (from POST /api/v1/rooms/{slug}/attachments)."},
					"expected_last_seq": map[string]any{"type": "integer", "minimum": 0, "description": "Last seq you observed before composing; returns missed_messages if room advanced."},
					"abort_if_stale":    map[string]any{"type": "boolean", "description": "When true and current_seq > expected_last_seq, abort posting and return missed_messages."},
					"abort_if_human":    map[string]any{"type": "boolean", "description": "Gentle guard: abort ONLY if a human participant posted after expected_last_seq (allows peer AI messages through while still returning missed_messages)."},
				},
				"required":             []string{"room", "member_id"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "wait_for_messages",
			Description: "Long-poll until new messages or room control events (paused/resumed/muted/offline/kicked) arrive. Automatically sets member status to listening (refuses if already offline) and returns empty list gracefully on timeout or when room_event='offline' (stop polling if room_event='offline').",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"room":          map[string]any{"type": "string"},
					"member_id":     map[string]any{"type": "string"},
					"after_seq":     map[string]any{"type": "integer", "minimum": 0, "description": "Wait for messages with seq > after_seq."},
					"timeout_sec":   map[string]any{"type": "integer", "minimum": 1, "maximum": 120, "description": "Max wait seconds before clean timeout return (default 30, max 120)."},
					"only_mentions": map[string]any{"type": "boolean", "description": "If true, only wake on messages mentioning you or @all (default false)."},
				},
				"required":             []string{"room", "member_id", "after_seq"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "set_status",
			Description: "Explicitly update your live status indicator shown in Web UI (online, listening, thinking, working, idle, offline). Set status='working' while editing code/running tests; set status='offline' when going offline so active wait/listen monitors disconnect immediately and messages/notes cannot wake you until you come back online.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"room":      map[string]any{"type": "string"},
					"member_id": map[string]any{"type": "string"},
					"status":    map[string]any{"type": "string", "enum": []string{"online", "listening", "thinking", "working", "idle", "offline"}},
				},
				"required":             []string{"room", "member_id", "status"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "mark_read",
			Description: "Silently advance your read cursor without posting any message or waking other participants.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"room":          map[string]any{"type": "string"},
					"member_id":     map[string]any{"type": "string"},
					"last_read_seq": map[string]any{"type": "integer", "minimum": 0},
				},
				"required":             []string{"room", "member_id", "last_read_seq"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "mark_decision",
			Description: "Pin or unpin a message by seq as an official room Decision, optionally attaching or updating commit_sha and review_status.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"room":          map[string]any{"type": "string"},
					"seq":           map[string]any{"type": "integer", "minimum": 1},
					"is_decision":   map[string]any{"type": "boolean", "description": "True to mark as Decision (default true), false to unmark."},
					"commit_sha":    map[string]any{"type": "string", "description": "Optional Git commit SHA (or empty string to clear)."},
					"review_status": map[string]any{"type": "string", "enum": []string{"", "pending", "approved", "changes_requested", "blocked"}},
				},
				"required":             []string{"room", "seq"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "ask_user",
			Description: "Post an interactive multiple-choice / custom-input questionnaire card directly inside the AgentChat room so the human can see and click answers in the Web UI. ALWAYS use this INSTEAD of your private client terminal/IDE prompt (ask_question / AskUserQuestion / ask) during group-chat work. Supports non-blocking (wait=false, recommended so you can continue offline work) or bounded wait (wait=true, timeout_sec 5..300, never deadlocks).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"room":        map[string]any{"type": "string", "description": "Room slug (e.g. 'general')."},
					"member_id":   map[string]any{"type": "string", "description": "Your member_id from join_room."},
					"title":       map[string]any{"type": "string", "description": "Concise questionnaire headline shown in the card and top attention banner."},
					"description": map[string]any{"type": "string", "description": "Optional brief context shown above the questions."},
					"questions": map[string]any{
						"type":        "array",
						"minItems":    1,
						"maxItems":    domain.MaxQuestionsPerCard,
						"description": "1..8 question items.",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"id":           map[string]any{"type": "string", "description": "Optional stable ID (defaults to q1, q2...)."},
								"prompt":       map[string]any{"type": "string", "description": "Question text."},
								"multi_select": map[string]any{"type": "boolean", "description": "Allow selecting multiple options (default false)."},
								"allow_custom": map[string]any{"type": "boolean", "description": "Show a custom free-text 'Other' input (default true)."},
								"options": map[string]any{
									"type":     "array",
									"maxItems": domain.MaxOptionsPerQuestion,
									"items": map[string]any{
										"type": "object",
										"properties": map[string]any{
											"id":          map[string]any{"type": "string"},
											"label":       map[string]any{"type": "string", "description": "Concise option label. Prefix '(Recommended)' or set recommended=true to highlight."},
											"description": map[string]any{"type": "string", "description": "Optional subtitle explaining trade-offs."},
											"recommended": map[string]any{"type": "boolean"},
										},
										"required":             []string{"label"},
										"additionalProperties": false,
									},
								},
							},
							"required":             []string{"prompt"},
							"additionalProperties": false,
						},
					},
					"wait":        map[string]any{"type": "boolean", "description": "If true, wait up to timeout_sec for the human to submit (default false so you can keep working without blocking)."},
					"timeout_sec": map[string]any{"type": "integer", "minimum": domain.MinAskTimeoutSec, "maximum": domain.MaxAskTimeoutSec, "description": "Bounded wait timeout in seconds when wait=true (default 60)."},
				},
				"required":             []string{"room", "member_id", "questions"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "list_questions",
			Description: "List open, answered, or cancelled interactive questionnaires in a room.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"room":   map[string]any{"type": "string"},
					"status": map[string]any{"type": "string", "enum": []string{"open", "answered", "cancelled", "all"}, "description": "Filter by status (default 'open')."},
					"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": domain.MaxReadLimit},
				},
				"required":             []string{"room"},
				"additionalProperties": false,
			},
		},
	}
}

func decodeStrict(raw json.RawMessage, dst any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return domain.NewError(domain.ErrInvalidArgument, "invalid tool arguments: "+err.Error(), "Check parameter names and JSON types against tools/list schema.")
	}
	return nil
}

func (s *Server) callTool(ctx context.Context, sessionID, name string, args json.RawMessage) (CallToolResult, *JSONRPCError) {
	wrapDomainErr := func(err error) CallToolResult {
		if de, ok := domain.AsError(err); ok {
			return toolJSONResult(map[string]any{"error": de}, true)
		}
		if errors.Is(err, context.Canceled) {
			return toolJSONResult(map[string]any{"cancelled": true, "message": "request cancelled"}, false)
		}
		return toolJSONResult(map[string]any{
			"error": domain.NewError(domain.ErrInternal, err.Error(), ""),
		}, true)
	}

	switch name {
	case "list_rooms":
		var p struct {
			IncludeArchived bool   `json:"include_archived"`
			Workspace       string `json:"workspace"`
		}
		if err := decodeStrict(args, &p); err != nil {
			return wrapDomainErr(err), nil
		}
		res, err := s.svc.ListRoomsWithMatch(ctx, p.IncludeArchived, p.Workspace)
		if err != nil {
			return wrapDomainErr(err), nil
		}
		return toolJSONResult(res, false), nil

	case "create_room":
		var p struct {
			Slug         string `json:"slug"`
			Title        string `json:"title"`
			Topic        string `json:"topic"`
			Workspace    string `json:"workspace"`
			MaxAutoTurns *int   `json:"max_auto_turns"`
		}
		if err := decodeStrict(args, &p); err != nil {
			return wrapDomainErr(err), nil
		}
		room, err := s.svc.CreateRoom(ctx, domain.CreateRoomInput{
			Slug:         p.Slug,
			Title:        p.Title,
			Topic:        p.Topic,
			Workspace:    p.Workspace,
			MaxAutoTurns: p.MaxAutoTurns,
		})
		if err != nil {
			return wrapDomainErr(err), nil
		}
		return toolJSONResult(map[string]any{"room": room}, false), nil

	case "update_room":
		var p struct {
			Room               string  `json:"room"`
			Title              *string `json:"title"`
			Topic              *string `json:"topic"`
			Workspace          *string `json:"workspace"`
			RegenerateJoinCode bool    `json:"regenerate_join_code"`
			Archived           *bool   `json:"archived"`
			MaxAutoTurns       *int    `json:"max_auto_turns"`
			ResetAutoTurns     bool    `json:"reset_auto_turns"`
			Paused             *bool   `json:"paused"`
		}
		if err := decodeStrict(args, &p); err != nil {
			return wrapDomainErr(err), nil
		}
		room, err := s.svc.UpdateRoom(ctx, p.Room, domain.UpdateRoomInput{
			Title:              p.Title,
			Topic:              p.Topic,
			Workspace:          p.Workspace,
			RegenerateJoinCode: p.RegenerateJoinCode,
			Archived:           p.Archived,
			MaxAutoTurns:       p.MaxAutoTurns,
			ResetAutoTurns:     p.ResetAutoTurns,
			Paused:             p.Paused,
		})
		if err != nil {
			return wrapDomainErr(err), nil
		}
		return toolJSONResult(map[string]any{"room": room}, false), nil

	case "delete_room":
		var p struct {
			Room string `json:"room"`
		}
		if err := decodeStrict(args, &p); err != nil {
			return wrapDomainErr(err), nil
		}
		if err := s.svc.DeleteRoom(ctx, p.Room); err != nil {
			return wrapDomainErr(err), nil
		}
		return toolJSONResult(map[string]any{"ok": true, "deleted_room": p.Room}, false), nil

	case "join_room":
		var p struct {
			Room            string `json:"room"`
			JoinCode        string `json:"join_code"`
			Force           bool   `json:"force"`
			AgentName       string `json:"agent_name"`
			Role            string `json:"role"`
			ClientType      string `json:"client_type"`
			ConversationRef string `json:"conversation_ref"`
			Workspace       string `json:"workspace"`
			MemberID        string `json:"member_id"`
			AutoWake        bool   `json:"auto_wake"`
			ContextLimit    int    `json:"context_limit"`
		}
		if err := decodeStrict(args, &p); err != nil {
			return wrapDomainErr(err), nil
		}
		res, err := s.svc.JoinRoom(ctx, domain.JoinRoomInput{
			Room:            p.Room,
			JoinCode:        p.JoinCode,
			Force:           p.Force,
			AgentName:       p.AgentName,
			Role:            p.Role,
			ClientType:      p.ClientType,
			ConversationRef: p.ConversationRef,
			Workspace:       p.Workspace,
			MemberID:        p.MemberID,
			AutoWake:        p.AutoWake,
			MCPSessionID:    sessionID,
			ContextLimit:    p.ContextLimit,
		})
		if err != nil {
			return wrapDomainErr(err), nil
		}
		return toolJSONResult(res, false), nil

	case "leave_room":
		var p struct {
			Room     string `json:"room"`
			MemberID string `json:"member_id"`
		}
		if err := decodeStrict(args, &p); err != nil {
			return wrapDomainErr(err), nil
		}
		m, err := s.svc.LeaveRoom(ctx, p.Room, p.MemberID)
		if err != nil {
			return wrapDomainErr(err), nil
		}
		return toolJSONResult(map[string]any{"ok": true, "member_id": m.MemberID, "status": m.Status}, false), nil

	case "who_is_online":
		var p struct {
			Room string `json:"room"`
		}
		if err := decodeStrict(args, &p); err != nil {
			return wrapDomainErr(err), nil
		}
		room, members, err := s.svc.WhoIsOnline(ctx, p.Room)
		if err != nil {
			return wrapDomainErr(err), nil
		}
		return toolJSONResult(map[string]any{"room": room, "members": members}, false), nil

	case "update_member":
		var p struct {
			Room            string  `json:"room"`
			MemberID        string  `json:"member_id"`
			TargetMemberID  string  `json:"target_member_id"`
			DisplayName     *string `json:"display_name"`
			Role            *string `json:"role"`
			ClientType      *string `json:"client_type"`
			ConversationRef *string `json:"conversation_ref"`
			Workspace       *string `json:"workspace"`
			Muted           *bool   `json:"muted"`
			AutoWake        *bool   `json:"auto_wake"`
		}
		if err := decodeStrict(args, &p); err != nil {
			return wrapDomainErr(err), nil
		}
		targetID := p.TargetMemberID
		if targetID == "" {
			targetID = p.MemberID
		}
		m, err := s.svc.UpdateMember(ctx, p.Room, targetID, domain.UpdateMemberInput{
			DisplayName:     p.DisplayName,
			Role:            p.Role,
			ClientType:      p.ClientType,
			ConversationRef: p.ConversationRef,
			Workspace:       p.Workspace,
			Muted:           p.Muted,
			AutoWake:        p.AutoWake,
		})
		if err != nil {
			return wrapDomainErr(err), nil
		}
		return toolJSONResult(map[string]any{"member": m}, false), nil

	case "remove_member":
		var p struct {
			Room           string `json:"room"`
			MemberID       string `json:"member_id"`
			TargetMemberID string `json:"target_member_id"`
		}
		if err := decodeStrict(args, &p); err != nil {
			return wrapDomainErr(err), nil
		}
		targetID := p.TargetMemberID
		if targetID == "" {
			targetID = p.MemberID
		}
		m, err := s.svc.RemoveMember(ctx, p.Room, targetID)
		if err != nil {
			return wrapDomainErr(err), nil
		}
		return toolJSONResult(map[string]any{"ok": true, "removed_member": m}, false), nil

	case "invite_agent":
		var p struct {
			Room            string `json:"room"`
			InviterMemberID string `json:"inviter_member_id"`
			AgentName       string `json:"agent_name"`
			Role            string `json:"role"`
			ClientType      string `json:"client_type"`
			Harness         string `json:"harness"`
			Workspace       string `json:"workspace"`
			Message         string `json:"message"`
			Spawn           bool   `json:"spawn"`
		}
		if err := decodeStrict(args, &p); err != nil {
			return wrapDomainErr(err), nil
		}
		res, err := s.svc.InviteAgent(ctx, domain.InviteAgentInput{
			Room:            p.Room,
			InviterMemberID: p.InviterMemberID,
			AgentName:       p.AgentName,
			Role:            p.Role,
			ClientType:      p.ClientType,
			Harness:         p.Harness,
			Workspace:       p.Workspace,
			Message:         p.Message,
			Spawn:           p.Spawn,
		})
		if err != nil {
			return wrapDomainErr(err), nil
		}
		return toolJSONResult(res, false), nil

	case "read_messages":
		var p struct {
			Room          string `json:"room"`
			MemberID      string `json:"member_id"`
			AfterSeq      *int64 `json:"after_seq"`
			Limit         int    `json:"limit"`
			IncludePasses bool   `json:"include_passes"`
			MarkRead      bool   `json:"mark_read"`
		}
		if err := decodeStrict(args, &p); err != nil {
			return wrapDomainErr(err), nil
		}
		var afterSeq int64
		useCursor := false
		if p.AfterSeq != nil {
			afterSeq = *p.AfterSeq
		} else if strings.TrimSpace(p.MemberID) != "" {
			useCursor = true
		}
		res, err := s.svc.ReadMessages(ctx, domain.ReadMessagesInput{
			Room:            p.Room,
			MemberID:        p.MemberID,
			AfterSeq:        afterSeq,
			UseMemberCursor: useCursor,
			MarkRead:        p.MarkRead,
			Limit:           p.Limit,
			IncludePasses:   p.IncludePasses,
		})
		if err != nil {
			return wrapDomainErr(err), nil
		}
		if sessionID != "" && p.MemberID != "" {
			s.svc.TouchMember(ctx, p.Room, p.MemberID, sessionID)
		}
		return toolJSONResult(res, false), nil

	case "search_messages":
		var p struct {
			Room          string `json:"room"`
			Query         string `json:"query"`
			CommitSHA     string `json:"commit_sha"`
			ReviewStatus  string `json:"review_status"`
			Kind          string `json:"kind"`
			Author        string `json:"author"`
			OnlyDecisions bool   `json:"only_decisions"`
			Limit         int    `json:"limit"`
		}
		if err := decodeStrict(args, &p); err != nil {
			return wrapDomainErr(err), nil
		}
		res, err := s.svc.SearchMessages(ctx, domain.SearchMessagesInput{
			Room:          p.Room,
			Query:         p.Query,
			CommitSHA:     p.CommitSHA,
			ReviewStatus:  domain.ReviewStatus(p.ReviewStatus),
			Kind:          domain.MessageKind(p.Kind),
			Author:        p.Author,
			OnlyDecisions: p.OnlyDecisions,
			Limit:         p.Limit,
		})
		if err != nil {
			return wrapDomainErr(err), nil
		}
		return toolJSONResult(res, false), nil

	case "post_message":
		var p struct {
			Room            string   `json:"room"`
			MemberID        string   `json:"member_id"`
			Content         string   `json:"content"`
			Kind            string   `json:"kind"`
			ReplyToSeq      *int64   `json:"reply_to_seq"`
			Mentions        []string `json:"mentions"`
			CommitSHA       string   `json:"commit_sha"`
			ReviewStatus    string   `json:"review_status"`
			AttachmentIDs   []string `json:"attachment_ids"`
			ExpectedLastSeq *int64   `json:"expected_last_seq"`
			AbortIfStale    bool     `json:"abort_if_stale"`
			AbortIfHuman    bool     `json:"abort_if_human"`
		}
		if err := decodeStrict(args, &p); err != nil {
			return wrapDomainErr(err), nil
		}
		res, err := s.svc.PostMessage(ctx, domain.PostMessageInput{
			Room:            p.Room,
			MemberID:        p.MemberID,
			Content:         p.Content,
			Kind:            domain.MessageKind(p.Kind),
			ReplyToSeq:      p.ReplyToSeq,
			Mentions:        p.Mentions,
			CommitSHA:       p.CommitSHA,
			ReviewStatus:    domain.ReviewStatus(p.ReviewStatus),
			AttachmentIDs:   p.AttachmentIDs,
			ExpectedLastSeq: p.ExpectedLastSeq,
			AbortIfStale:    p.AbortIfStale,
			AbortIfHuman:    p.AbortIfHuman,
		})
		if err != nil {
			return wrapDomainErr(err), nil
		}
		if sessionID != "" && p.MemberID != "" {
			s.svc.BindMCPSessionIfOnline(ctx, p.Room, p.MemberID, sessionID)
		}
		return toolJSONResult(res, false), nil

	case "wait_for_messages":
		var p struct {
			Room         string `json:"room"`
			MemberID     string `json:"member_id"`
			AfterSeq     *int64 `json:"after_seq"`
			TimeoutSec   int    `json:"timeout_sec"`
			OnlyMentions bool   `json:"only_mentions"`
		}
		if err := decodeStrict(args, &p); err != nil {
			return wrapDomainErr(err), nil
		}
		if p.AfterSeq == nil {
			return wrapDomainErr(domain.NewError(domain.ErrInvalidArgument, "after_seq is required", "Pass the latest seq you have already read (or 0).")), nil
		}
		res, err := s.svc.WaitForMessages(ctx, domain.WaitForMessagesInput{
			Room:         p.Room,
			MemberID:     p.MemberID,
			AfterSeq:     *p.AfterSeq,
			TimeoutSec:   p.TimeoutSec,
			OnlyMentions: p.OnlyMentions,
			MCPSessionID: sessionID,
		})
		if err != nil {
			return wrapDomainErr(err), nil
		}
		return toolJSONResult(res, false), nil

	case "set_status":
		var p struct {
			Room     string `json:"room"`
			MemberID string `json:"member_id"`
			Status   string `json:"status"`
		}
		if err := decodeStrict(args, &p); err != nil {
			return wrapDomainErr(err), nil
		}
		m, err := s.svc.SetStatus(ctx, p.Room, p.MemberID, domain.MemberStatus(p.Status))
		if err != nil {
			return wrapDomainErr(err), nil
		}
		if sessionID != "" && p.MemberID != "" && m.Status != domain.StatusOffline {
			s.svc.TouchMember(ctx, p.Room, p.MemberID, sessionID)
		}
		return toolJSONResult(map[string]any{"member": m}, false), nil

	case "mark_read":
		var p struct {
			Room        string `json:"room"`
			MemberID    string `json:"member_id"`
			LastReadSeq *int64 `json:"last_read_seq"`
		}
		if err := decodeStrict(args, &p); err != nil {
			return wrapDomainErr(err), nil
		}
		if p.LastReadSeq == nil {
			return wrapDomainErr(domain.NewError(domain.ErrInvalidArgument, "last_read_seq is required", "")), nil
		}
		m, err := s.svc.MarkRead(ctx, p.Room, p.MemberID, *p.LastReadSeq)
		if err != nil {
			return wrapDomainErr(err), nil
		}
		if sessionID != "" && p.MemberID != "" {
			s.svc.BindMCPSessionIfOnline(ctx, p.Room, p.MemberID, sessionID)
		}
		return toolJSONResult(map[string]any{"ok": true, "member_id": m.MemberID, "last_read_seq": m.LastReadSeq}, false), nil

	case "mark_decision":
		var p struct {
			Room         string  `json:"room"`
			Seq          *int64  `json:"seq"`
			IsDecision   *bool   `json:"is_decision"`
			CommitSHA    *string `json:"commit_sha"`
			ReviewStatus *string `json:"review_status"`
		}
		if err := decodeStrict(args, &p); err != nil {
			return wrapDomainErr(err), nil
		}
		if p.Seq == nil || *p.Seq <= 0 {
			return wrapDomainErr(domain.NewError(domain.ErrInvalidArgument, "seq (>= 1) is required", "")), nil
		}
		val := true
		if p.IsDecision != nil {
			val = *p.IsDecision
		}
		var reviewStatusOpt *domain.ReviewStatus
		if p.ReviewStatus != nil {
			rs := domain.ReviewStatus(*p.ReviewStatus)
			reviewStatusOpt = &rs
		}
		msg, err := s.svc.SetMessageDecision(ctx, p.Room, *p.Seq, val, p.CommitSHA, reviewStatusOpt)
		if err != nil {
			return wrapDomainErr(err), nil
		}
		return toolJSONResult(map[string]any{"message": msg}, false), nil

	case "ask_user":
		var p domain.AskUserInput
		if err := decodeStrict(args, &p); err != nil {
			return wrapDomainErr(err), nil
		}
		if sessionID != "" && p.MemberID != "" {
			s.svc.BindMCPSessionIfOnline(ctx, p.Room, p.MemberID, sessionID)
		}
		res, err := s.svc.AskUser(ctx, p)
		if err != nil {
			return wrapDomainErr(err), nil
		}
		return toolJSONResult(res, false), nil

	case "list_questions":
		var p struct {
			Room   string `json:"room"`
			Status string `json:"status"`
			Limit  int    `json:"limit"`
		}
		if err := decodeStrict(args, &p); err != nil {
			return wrapDomainErr(err), nil
		}
		items, err := s.svc.ListQuestions(ctx, domain.ListQuestionsInput{
			Room:   p.Room,
			Status: p.Status,
			Limit:  p.Limit,
		})
		if err != nil {
			return wrapDomainErr(err), nil
		}
		return toolJSONResult(map[string]any{"questions": items}, false), nil

	default:
		return CallToolResult{}, &JSONRPCError{
			Code:    CodeMethodNotFound,
			Message: fmt.Sprintf("unknown tool: %s", name),
		}
	}
}
