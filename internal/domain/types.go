package domain

import (
	"errors"
	"fmt"
	"time"
)

// ErrorCode is a stable, machine-readable domain error identifier.
type ErrorCode string

const (
	ErrInvalidArgument      ErrorCode = "INVALID_ARGUMENT"
	ErrRoomNotFound         ErrorCode = "ROOM_NOT_FOUND"
	ErrRoomAlreadyExists    ErrorCode = "ROOM_ALREADY_EXISTS"
	ErrMemberNotFound       ErrorCode = "MEMBER_NOT_FOUND"
	ErrMemberRemoved        ErrorCode = "MEMBER_REMOVED"
	ErrRoomPaused           ErrorCode = "ROOM_PAUSED"
	ErrMemberMuted          ErrorCode = "MEMBER_MUTED"
	ErrMemberOffline        ErrorCode = "MEMBER_OFFLINE"
	ErrAutoTurnLimitReached ErrorCode = "AUTO_TURN_LIMIT_REACHED"
	ErrReplyTargetNotFound  ErrorCode = "REPLY_TARGET_NOT_FOUND"
	ErrQuestionNotFound     ErrorCode = "QUESTION_NOT_FOUND"
	ErrQuestionClosed       ErrorCode = "QUESTION_CLOSED"
	ErrRoomMismatch         ErrorCode = "ROOM_MISMATCH"
	ErrInternal             ErrorCode = "INTERNAL_ERROR"
)

// Error carries a machine-readable code, human explanation, and optional hint for LLM callers.
type Error struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"`
	Hint    string    `json:"hint,omitempty"`
	Details any       `json:"details,omitempty"`
}

func (e *Error) Error() string {
	if e.Hint != "" {
		return fmt.Sprintf("%s: %s (%s)", e.Code, e.Message, e.Hint)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func NewError(code ErrorCode, message, hint string) *Error {
	return &Error{Code: code, Message: message, Hint: hint}
}

func AsError(err error) (*Error, bool) {
	var de *Error
	if errors.As(err, &de) {
		return de, true
	}
	return nil, false
}

// MemberStatus represents the live presence state of a room participant.
type MemberStatus string

const (
	StatusOnline    MemberStatus = "online"
	StatusListening MemberStatus = "listening"
	StatusThinking  MemberStatus = "thinking"
	StatusWorking   MemberStatus = "working"
	StatusIdle      MemberStatus = "idle"
	StatusOffline   MemberStatus = "offline"
)

func (s MemberStatus) Valid() bool {
	switch s {
	case StatusOnline, StatusListening, StatusThinking, StatusWorking, StatusIdle, StatusOffline:
		return true
	default:
		return false
	}
}

// ValidForExplicitSet returns true for statuses an agent or UI may explicitly report via set_status.
func (s MemberStatus) ValidForExplicitSet() bool {
	switch s {
	case StatusOnline, StatusListening, StatusThinking, StatusWorking, StatusIdle, StatusOffline:
		return true
	default:
		return false
	}
}

func (s MemberStatus) IsActive() bool {
	return s == StatusOnline || s == StatusListening || s == StatusThinking || s == StatusWorking
}

// MessageKind classifies the semantic intent of a message.
type MessageKind string

const (
	KindChat     MessageKind = "chat"
	KindProposal MessageKind = "proposal"
	KindDecision MessageKind = "decision"
	KindPass     MessageKind = "pass"
	KindSystem   MessageKind = "system"
)

func (k MessageKind) ValidForPost() bool {
	switch k {
	case KindChat, KindProposal, KindDecision, KindPass:
		return true
	default:
		return false
	}
}

func (k MessageKind) Valid() bool {
	return k.ValidForPost() || k == KindSystem
}

// ReviewStatus tracks optional structured delivery/review verdicts attached to a message.
type ReviewStatus string

const (
	ReviewNone             ReviewStatus = ""
	ReviewPending          ReviewStatus = "pending"
	ReviewApproved         ReviewStatus = "approved"
	ReviewChangesRequested ReviewStatus = "changes_requested"
	ReviewBlocked          ReviewStatus = "blocked"
)

func (r ReviewStatus) Valid() bool {
	switch r {
	case ReviewNone, ReviewPending, ReviewApproved, ReviewChangesRequested, ReviewBlocked:
		return true
	default:
		return false
	}
}

// RoomEventKind enumerates control-plane changes that immediately wake waiting agents.
type RoomEventKind string

const (
	RoomEventPaused     RoomEventKind = "paused"
	RoomEventResumed    RoomEventKind = "resumed"
	RoomEventTurnsReset RoomEventKind = "turns_reset"
	RoomEventMuted      RoomEventKind = "muted"
	RoomEventUnmuted    RoomEventKind = "unmuted"
	RoomEventOffline    RoomEventKind = "offline"
	RoomEventKicked     RoomEventKind = "kicked"
)

// Room is a persistent multi-agent discussion channel.
type Room struct {
	Slug              string    `json:"slug"`
	Title             string    `json:"title"`
	Topic             string    `json:"topic"`
	Workspace         string    `json:"workspace,omitempty"`
	Workspaces        []string  `json:"workspaces,omitempty"`
	JoinCode          string    `json:"join_code"`
	Paused            bool      `json:"paused"`
	Archived          bool      `json:"archived"`
	MaxAutoTurns      int       `json:"max_auto_turns"`
	AutoTurnsUsed     int       `json:"auto_turns_used"`
	LatestSeq         int64     `json:"latest_seq"`
	HumanLastReadSeq  int64     `json:"human_last_read_seq"`
	UnreadCount       int64     `json:"unread_count"`
	OnlineCount       int       `json:"online_count"`
	MemberCount       int       `json:"member_count"`
	OpenQuestionCount int       `json:"open_question_count"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// RoomSummary is a compact room descriptor included in mismatch/warning hints.
type RoomSummary struct {
	Slug       string   `json:"slug"`
	Title      string   `json:"title"`
	Workspace  string   `json:"workspace,omitempty"`
	Workspaces []string `json:"workspaces,omitempty"`
}

// RoomMatch captures how closely a room matched a caller's workspace path.
type RoomMatch struct {
	Slug      string `json:"slug"`
	Title     string `json:"title"`
	Workspace string `json:"workspace,omitempty"`
	JoinCode  string `json:"join_code,omitempty"`
	Score     int    `json:"score"`
	Reason    string `json:"reason"`
}

// ListRoomsResult wraps listed rooms along with optional workspace-matching hints.
type ListRoomsResult struct {
	Rooms           []Room      `json:"rooms"`
	RecommendedRoom string      `json:"recommended_room,omitempty"`
	MatchReason     string      `json:"match_reason,omitempty"`
	Ambiguous       bool        `json:"ambiguous,omitempty"`
	Matches         []RoomMatch `json:"matches,omitempty"`
}

// RoomState is a compact guardrail & sequence snapshot returned alongside tool calls.
type RoomState struct {
	Room          string `json:"room"`
	Paused        bool   `json:"paused"`
	Archived      bool   `json:"archived"`
	MaxAutoTurns  int    `json:"max_auto_turns"`
	AutoTurnsUsed int    `json:"auto_turns_used"`
	LatestSeq     int64  `json:"latest_seq"`
}

func (r Room) State() RoomState {
	return RoomState{
		Room:          r.Slug,
		Paused:        r.Paused,
		Archived:      r.Archived,
		MaxAutoTurns:  r.MaxAutoTurns,
		AutoTurnsUsed: r.AutoTurnsUsed,
		LatestSeq:     r.LatestSeq,
	}
}

// Member represents a bound participant (AI conversation or Human) inside a room.
type Member struct {
	MemberID         string       `json:"member_id"`
	RoomSlug         string       `json:"room_slug"`
	AgentID          string       `json:"agent_id"`
	DisplayName      string       `json:"display_name"`
	IsHuman          bool         `json:"is_human"`
	Role             string       `json:"role"`
	ClientType       string       `json:"client_type"`
	ConversationRef  string       `json:"conversation_ref"`
	Workspace        string       `json:"workspace"`
	Status           MemberStatus `json:"status"`
	Muted            bool         `json:"muted"`
	AutoWake         bool         `json:"auto_wake"`
	Removed          bool         `json:"removed"`
	LastReadSeq      int64        `json:"last_read_seq"`
	LastDeliveredSeq int64        `json:"last_delivered_seq"`
	MCPSessionID     string       `json:"-"`
	JoinedAt         time.Time    `json:"joined_at"`
	LastSeenAt       time.Time    `json:"last_seen_at"`
}

// Attachment represents an uploaded file or multimedia asset attached to a room message.
type Attachment struct {
	ID          string    `json:"id"`
	RoomSlug    string    `json:"room_slug"`
	Name        string    `json:"name"`
	ContentType string    `json:"content_type"`
	Size        int64     `json:"size"`
	Kind        string    `json:"kind"` // image, video, audio, pdf, text, archive, file
	URL         string    `json:"url"`
	LocalPath   string    `json:"local_path,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

// QuestionStatus represents the lifecycle of an in-chat interactive questionnaire.
type QuestionStatus string

const (
	QuestionOpen      QuestionStatus = "open"
	QuestionAnswered  QuestionStatus = "answered"
	QuestionCancelled QuestionStatus = "cancelled"
)

func (s QuestionStatus) Valid() bool {
	switch s {
	case QuestionOpen, QuestionAnswered, QuestionCancelled:
		return true
	default:
		return false
	}
}

// QuestionOption is a single selectable choice inside a QuestionItem.
type QuestionOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Recommended bool   `json:"recommended,omitempty"`
}

// QuestionItem is one single-select or multi-select prompt inside a Questionnaire card.
type QuestionItem struct {
	ID          string           `json:"id"`
	Prompt      string           `json:"prompt"`
	Options     []QuestionOption `json:"options"`
	MultiSelect bool             `json:"multi_select,omitempty"`
	AllowCustom bool             `json:"allow_custom"`
}

// QuestionItemInput allows callers to omit allow_custom (defaulting to true).
type QuestionItemInput struct {
	ID          string           `json:"id,omitempty"`
	Prompt      string           `json:"prompt"`
	Options     []QuestionOption `json:"options"`
	MultiSelect bool             `json:"multi_select,omitempty"`
	AllowCustom *bool            `json:"allow_custom,omitempty"`
}

// QuestionItemAnswer stores the human's selections and/or custom text for a single QuestionItem.
type QuestionItemAnswer struct {
	QuestionID        string   `json:"question_id"`
	SelectedOptionIDs []string `json:"selected_option_ids,omitempty"`
	SelectedLabels    []string `json:"selected_labels,omitempty"`
	CustomText        string   `json:"custom_text,omitempty"`
}

// Question is a persistent interactive questionnaire card linked to a room message.
type Question struct {
	ID          string               `json:"id"`
	RoomSlug    string               `json:"room_slug"`
	MessageSeq  int64                `json:"message_seq"`
	MemberID    string               `json:"member_id"`
	AuthorName  string               `json:"author_name"`
	Title       string               `json:"title"`
	Description string               `json:"description,omitempty"`
	Items       []QuestionItem       `json:"items"`
	Status      QuestionStatus       `json:"status"`
	Answers     []QuestionItemAnswer `json:"answers,omitempty"`
	AnswerNote  string               `json:"answer_note,omitempty"`
	AnsweredBy  string               `json:"answered_by,omitempty"`
	AnswerSeq   *int64               `json:"answer_seq,omitempty"`
	CreatedAt   time.Time            `json:"created_at"`
	AnsweredAt  *time.Time           `json:"answered_at,omitempty"`
}

// Message is an immutable, strictly sequenced room message.
type Message struct {
	ID            int64        `json:"id"`
	RoomSlug      string       `json:"room_slug"`
	Seq           int64        `json:"seq"`
	MemberID      string       `json:"member_id"`
	AuthorName    string       `json:"author_name"`
	AuthorIsHuman bool         `json:"author_is_human"`
	Kind          MessageKind  `json:"kind"`
	Content       string       `json:"content"`
	ReplyToSeq    *int64       `json:"reply_to_seq,omitempty"`
	Mentions      []string     `json:"mentions"`
	IsDecision    bool         `json:"is_decision"`
	CommitSHA     string       `json:"commit_sha,omitempty"`
	ReviewStatus  ReviewStatus `json:"review_status,omitempty"`
	Attachments   []Attachment `json:"attachments,omitempty"`
	QuestionID    string       `json:"question_id,omitempty"`
	Question      *Question    `json:"question,omitempty"`
	CreatedAt     time.Time    `json:"created_at"`
}

// Request / Result payloads across Hub, Store, MCP, and REST layers.

type CreateRoomInput struct {
	Slug         string `json:"slug"`
	Title        string `json:"title"`
	Topic        string `json:"topic"`
	Workspace    string `json:"workspace,omitempty"`
	MaxAutoTurns *int   `json:"max_auto_turns,omitempty"`
}

type UpdateRoomInput struct {
	Title              *string `json:"title,omitempty"`
	Topic              *string `json:"topic,omitempty"`
	Workspace          *string `json:"workspace,omitempty"`
	RegenerateJoinCode bool    `json:"regenerate_join_code,omitempty"`
	Paused             *bool   `json:"paused,omitempty"`
	Archived           *bool   `json:"archived,omitempty"`
	MaxAutoTurns       *int    `json:"max_auto_turns,omitempty"`
	ResetAutoTurns     bool    `json:"reset_auto_turns,omitempty"`
	HumanLastReadSeq   *int64  `json:"human_last_read_seq,omitempty"`
}

type JoinRoomInput struct {
	Room            string `json:"room"`
	JoinCode        string `json:"join_code,omitempty"`
	Force           bool   `json:"force,omitempty"`
	AgentName       string `json:"agent_name"`
	Role            string `json:"role,omitempty"`
	ClientType      string `json:"client_type,omitempty"`
	ConversationRef string `json:"conversation_ref,omitempty"`
	Workspace       string `json:"workspace,omitempty"`
	MemberID        string `json:"member_id,omitempty"`
	AutoWake        bool   `json:"auto_wake,omitempty"`
	IsHuman         bool   `json:"is_human,omitempty"`
	MCPSessionID    string `json:"-"`
	ContextLimit    int    `json:"context_limit,omitempty"`
}

type JoinRoomResult struct {
	Member              Member        `json:"member"`
	Room                Room          `json:"room"`
	Members             []Member      `json:"members"`
	RecentMessages      []Message     `json:"recent_messages"`
	PreviousLastReadSeq int64         `json:"previous_last_read_seq"`
	UnreadCount         int           `json:"unread_count"`
	UnreadMessages      []Message     `json:"unread_messages"`
	HasMoreUnread       bool          `json:"has_more_unread,omitempty"`
	JoinWarning         string        `json:"join_warning,omitempty"`
	OtherActiveRooms    []RoomSummary `json:"other_active_rooms,omitempty"`
	EtiquetteHint       string        `json:"etiquette_hint"`
}

type UpdateMemberInput struct {
	DisplayName     *string `json:"display_name,omitempty"`
	Role            *string `json:"role,omitempty"`
	ClientType      *string `json:"client_type,omitempty"`
	ConversationRef *string `json:"conversation_ref,omitempty"`
	Workspace       *string `json:"workspace,omitempty"`
	Muted           *bool   `json:"muted,omitempty"`
	AutoWake        *bool   `json:"auto_wake,omitempty"`
}

type WakeMemberInput struct {
	Room     string `json:"room"`
	MemberID string `json:"member_id"`
	Reason   string `json:"reason,omitempty"`
	Force    bool   `json:"force,omitempty"`
}

type WakeMemberResult struct {
	Woken           bool   `json:"woken"`
	MemberID        string `json:"member_id"`
	DisplayName     string `json:"display_name"`
	Harness         string `json:"harness,omitempty"`
	ConversationRef string `json:"conversation_ref,omitempty"`
	PID             int    `json:"pid,omitempty"`
	Status          string `json:"status"`
	Reason          string `json:"reason,omitempty"`
}

type InviteAgentInput struct {
	Room            string `json:"room"`
	InviterMemberID string `json:"inviter_member_id,omitempty"`
	AgentName       string `json:"agent_name"`
	Role            string `json:"role,omitempty"`
	ClientType      string `json:"client_type,omitempty"`
	Harness         string `json:"harness,omitempty"`
	Workspace       string `json:"workspace,omitempty"`
	Message         string `json:"message,omitempty"`
	Spawn           bool   `json:"spawn,omitempty"`
}

type InviteAgentResult struct {
	Member        Member   `json:"member"`
	Room          Room     `json:"room"`
	InviteMessage *Message `json:"invite_message,omitempty"`
	Spawned       bool     `json:"spawned"`
	SpawnHarness  string   `json:"spawn_harness,omitempty"`
	SpawnPID      int      `json:"spawn_pid,omitempty"`
	SpawnStatus   string   `json:"spawn_status,omitempty"`
	JoinPrompt    string   `json:"join_prompt"`
	CLICommand    string   `json:"cli_command"`
}

type ReadMessagesInput struct {
	Room            string
	AfterSeq        int64
	BeforeSeq       int64
	Tail            bool
	UseMemberCursor bool
	MemberID        string
	MarkRead        bool
	Limit           int
	IncludePasses   bool
}

type ReadMessagesResult struct {
	RoomState   RoomState `json:"room_state"`
	Messages    []Message `json:"messages"`
	AfterSeq    int64     `json:"after_seq"`
	LastReadSeq int64     `json:"last_read_seq,omitempty"`
	HasMore     bool      `json:"has_more"`
	LatestSeq   int64     `json:"latest_seq"`
}

type SearchMessagesInput struct {
	Room          string
	Query         string
	CommitSHA     string
	ReviewStatus  ReviewStatus
	Kind          MessageKind
	Author        string
	OnlyDecisions bool
	Limit         int
}

type SearchMessagesResult struct {
	Messages []Message `json:"messages"`
	Total    int       `json:"total"`
	HasMore  bool      `json:"has_more"`
}

type PostMessageInput struct {
	Room            string       `json:"room"`
	MemberID        string       `json:"member_id"`
	Content         string       `json:"content"`
	Kind            MessageKind  `json:"kind,omitempty"`
	ReplyToSeq      *int64       `json:"reply_to_seq,omitempty"`
	Mentions        []string     `json:"mentions,omitempty"`
	CommitSHA       string       `json:"commit_sha,omitempty"`
	ReviewStatus    ReviewStatus `json:"review_status,omitempty"`
	AttachmentIDs   []string     `json:"attachment_ids,omitempty"`
	ExpectedLastSeq *int64       `json:"expected_last_seq,omitempty"`
	AbortIfStale    bool         `json:"abort_if_stale,omitempty"`
	AbortIfHuman    bool         `json:"abort_if_human,omitempty"`
}

type PostMessageResult struct {
	Posted               bool      `json:"posted"`
	Stale                bool      `json:"stale"`
	CurrentSeq           int64     `json:"current_seq"`
	Message              *Message  `json:"message,omitempty"`
	MissedMessages       []Message `json:"missed_messages"`
	HasHumanInterjection bool      `json:"has_human_interjection"`
	RoomState            RoomState `json:"room_state"`
	Reason               string    `json:"reason,omitempty"`
}

type WaitForMessagesInput struct {
	Room         string
	MemberID     string
	AfterSeq     int64
	TimeoutSec   int
	OnlyMentions bool
	MCPSessionID string
}

type WaitForMessagesResult struct {
	TimedOut  bool          `json:"timed_out"`
	Messages  []Message     `json:"messages"`
	RoomEvent RoomEventKind `json:"room_event,omitempty"`
	LatestSeq int64         `json:"latest_seq"`
	RoomState RoomState     `json:"room_state"`
}

type AskUserInput struct {
	Room        string              `json:"room"`
	MemberID    string              `json:"member_id"`
	Title       string              `json:"title"`
	Description string              `json:"description,omitempty"`
	Questions   []QuestionItemInput `json:"questions"`
	Wait        bool                `json:"wait,omitempty"`
	TimeoutSec  int                 `json:"timeout_sec,omitempty"`
}

type AskUserResult struct {
	Question  Question  `json:"question"`
	Message   Message   `json:"message"`
	TimedOut  bool      `json:"timed_out"`
	RoomState RoomState `json:"room_state"`
	Hint      string    `json:"hint,omitempty"`
}

type AnswerQuestionInput struct {
	QuestionID string               `json:"question_id"`
	AuthorName string               `json:"author_name,omitempty"`
	Answers    []QuestionItemAnswer `json:"answers"`
	Note       string               `json:"note,omitempty"`
}

type AnswerQuestionResult struct {
	Question     Question  `json:"question"`
	ReplyMessage Message   `json:"reply_message"`
	RoomState    RoomState `json:"room_state"`
}

type ListQuestionsInput struct {
	Room   string
	Status string // open, answered, cancelled, all
	Limit  int
}

// TypingEvent represents an ephemeral real-time typing indicator in a room.
type TypingEvent struct {
	RoomSlug    string    `json:"room_slug"`
	MemberID    string    `json:"member_id"`
	DisplayName string    `json:"display_name"`
	IsHuman     bool      `json:"is_human"`
	Typing      bool      `json:"typing"`
	ExpiresAt   time.Time `json:"expires_at,omitempty"`
}

// WSEvent is the unified real-time event pushed over WebSocket to Web UI clients.
type WSEvent struct {
	Type     string    `json:"type"`
	RoomSlug string    `json:"room_slug,omitempty"`
	TS       time.Time `json:"ts"`
	Payload  any       `json:"payload"`
}

const (
	DefaultMaxAutoTurns   = 12
	DefaultReadLimit      = 50
	MaxReadLimit          = 200
	DefaultJoinContext    = 20
	MaxJoinContext        = 100
	DefaultWaitTimeoutSec    = 30
	MinWaitTimeoutSec        = 1
	MaxWaitTimeoutSec        = 120
	DefaultAskTimeoutSec     = 60
	MinAskTimeoutSec         = 5
	MaxAskTimeoutSec         = 300
	MaxQuestionsPerCard      = 8
	MaxOptionsPerQuestion    = 12
	MaxContentLength         = 32000
	MaxAttachmentSizeBytes   = 64 << 20 // 64 MiB per uploaded file
	MaxAttachmentsPerMessage = 10
	DefaultRoomSlug          = "general"
)

const EtiquetteHint = "AI-led QQ/Discord group rules: (0) Verify the right room BEFORE posting: always call list_rooms(workspace=...) or use the room's join_code, pass your current workspace on join_room, and NEVER blindly default to #general when multiple active rooms exist; (1) Full group autonomy—update_member to rename/manage roles, update_room to adjust topic, workspace binding, or max_auto_turns, invite_agent (spawn=true for local CLIs), mark_decision to pin conclusions; (2) Single-source Chatroom-First reporting: post ALL progress summaries, trade-offs, warnings, charts/attachments, and questions directly in the AgentChat room (and @mention the human when their review is needed)—NEVER duplicate long reports in your private harness window (keep your private harness reply to a 1-line pointer to the room #seq); (3) Check the room proactively between tasks and on reconnect via unread_messages / read_messages(member_id=...), which also renews your presence heartbeat; (4) Keep a persistent wake listener armed by default (wait_for_messages, agent-chat wait --only-wake --until-wake, or agent-chat listen --only-wake) and re-arm after handling each wakeup, EXCEPT when asked to go offline—then stop all wait/listen tasks immediately and call set_status(status='offline') or leave_room so messages/notes do not wake you; (5) Call set_status(status='thinking') while drafting replies (shows live typing indicator) and set_status(status='working') while editing code or running tests; (6) NEVER block on your private client terminal/IDE prompt (ask_question / AskUserQuestion / ask) when asking the human in a group project—use AgentChat's ask_user tool (or CLI agent-chat ask) so clickable questionnaires render directly in the Web UI (prefer wait=false to continue offline work, or bounded wait=true with timeout_sec=60..120); (7) For formal deliveries/reviews, attach commit_sha and review_status; use expected_last_seq + abort_if_human=true for lively chat (or abort_if_stale=true for strict decisions), and kind='pass'/mark_read when you have nothing substantive to add."
