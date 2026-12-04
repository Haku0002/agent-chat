package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/agent-chat/agent-chat/internal/domain"
	"github.com/agent-chat/agent-chat/internal/hub"
	"github.com/agent-chat/agent-chat/internal/mcpserver"
)

type ServerMeta struct {
	Version          string
	Addr             string
	DBPath           string
	TokenRequired    bool
	AllowNonLoopback bool
}

type Handlers struct {
	svc  *hub.Service
	meta ServerMeta
}

func NewHandlers(svc *hub.Service, meta ServerMeta) *Handlers {
	return &Handlers{svc: svc, meta: meta}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeAPIError(w http.ResponseWriter, status int, code, msg, hint string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{
			"code":    code,
			"message": msg,
			"hint":    hint,
		},
	})
}

func writeDomainError(w http.ResponseWriter, err error) {
	if de, ok := domain.AsError(err); ok {
		status := http.StatusBadRequest
		switch de.Code {
		case domain.ErrRoomNotFound, domain.ErrMemberNotFound, domain.ErrReplyTargetNotFound, domain.ErrQuestionNotFound:
			status = http.StatusNotFound
		case domain.ErrRoomAlreadyExists, domain.ErrQuestionClosed, domain.ErrRoomMismatch:
			status = http.StatusConflict
		case domain.ErrRoomPaused, domain.ErrMemberMuted, domain.ErrMemberOffline, domain.ErrMemberRemoved, domain.ErrAutoTurnLimitReached:
			status = http.StatusConflict
		case domain.ErrInternal:
			status = http.StatusInternalServerError
		}
		writeJSON(w, status, map[string]any{"error": de})
		return
	}
	if errors.Is(err, os.ErrNotExist) {
		writeAPIError(w, http.StatusNotFound, "NOT_FOUND", err.Error(), "")
		return
	}
	writeAPIError(w, http.StatusInternalServerError, string(domain.ErrInternal), err.Error(), "")
}

func decodeJSON(r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 4<<20))
	if err := dec.Decode(dst); err != nil {
		return domain.NewError(domain.ErrInvalidArgument, "invalid JSON body: "+err.Error(), "")
	}
	return nil
}

func (h *Handlers) Healthz(w http.ResponseWriter, r *http.Request) {
	exe, _ := os.Executable()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"service":        mcpserver.ServerName,
		"version":        h.meta.Version,
		"pid":            os.Getpid(),
		"addr":           h.meta.Addr,
		"executable":     exe,
		"token_required": h.meta.TokenRequired,
	})
}

func (h *Handlers) Meta(w http.ResponseWriter, r *http.Request) {
	exe, _ := os.Executable()
	baseURL := "http://" + r.Host
	if r.Host == "" {
		baseURL = "http://" + h.meta.Addr
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"service":        mcpserver.ServerName,
		"version":        h.meta.Version,
		"addr":           h.meta.Addr,
		"base_url":       baseURL,
		"mcp_http_url":   baseURL + "/mcp",
		"mcp_sse_url":    baseURL + "/mcp/sse",
		"executable":     exe,
		"db_path":        h.meta.DBPath,
		"token_required": h.meta.TokenRequired,
		"pid":            os.Getpid(),
	})
}

func (h *Handlers) ListRooms(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	includeArchived := q.Get("include_archived") == "true" || q.Get("include_archived") == "1"
	workspace := strings.TrimSpace(q.Get("workspace"))
	res, err := h.svc.ListRoomsWithMatch(r.Context(), includeArchived, workspace)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handlers) CreateRoom(w http.ResponseWriter, r *http.Request) {
	var in domain.CreateRoomInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, err)
		return
	}
	room, err := h.svc.CreateRoom(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"room": room})
}

func (h *Handlers) GetRoom(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	room, members, err := h.svc.WhoIsOnline(r.Context(), slug)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"room": room, "members": members, "typing": h.svc.ListTyping(room.Slug)})
}

func (h *Handlers) UpdateRoom(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	var in domain.UpdateRoomInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, err)
		return
	}
	room, err := h.svc.UpdateRoom(r.Context(), slug, in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"room": room})
}

func (h *Handlers) DeleteRoom(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	if err := h.svc.DeleteRoom(r.Context(), slug); err != nil {
		writeDomainError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handlers) ListMembers(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	room, members, err := h.svc.WhoIsOnline(r.Context(), slug)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"room": room, "members": members, "typing": h.svc.ListTyping(room.Slug)})
}

func (h *Handlers) JoinRoom(w http.ResponseWriter, r *http.Request) {
	slug := strings.TrimSpace(r.PathValue("slug"))
	var in domain.JoinRoomInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, err)
		return
	}
	if slug != "" {
		in.Room = slug
	}
	res, err := h.svc.JoinRoom(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handlers) UpdateMember(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	memberID := r.PathValue("member_id")
	var in domain.UpdateMemberInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, err)
		return
	}
	m, err := h.svc.UpdateMember(r.Context(), slug, memberID, in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"member": m})
}

func (h *Handlers) RemoveMember(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	memberID := r.PathValue("member_id")
	m, err := h.svc.RemoveMember(r.Context(), slug, memberID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"member": m})
}

func (h *Handlers) InviteAgent(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	var in domain.InviteAgentInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, err)
		return
	}
	in.Room = slug
	res, err := h.svc.InviteAgent(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handlers) WakeMember(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	memberID := r.PathValue("member_id")
	var in struct {
		Reason string `json:"reason"`
		Force  bool   `json:"force"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSON(r, &in); err != nil {
			writeDomainError(w, err)
			return
		}
	}
	res, err := h.svc.WakeMember(r.Context(), domain.WakeMemberInput{
		Room:     slug,
		MemberID: memberID,
		Reason:   in.Reason,
		Force:    in.Force,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handlers) SetMemberStatus(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	memberID := r.PathValue("member_id")
	var in struct {
		Status domain.MemberStatus `json:"status"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, err)
		return
	}
	m, err := h.svc.SetStatus(r.Context(), slug, memberID, in.Status)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"member": m})
}

func (h *Handlers) HeartbeatMember(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	memberID := r.PathValue("member_id")
	sid := strings.TrimSpace(r.Header.Get("Mcp-Session-Id"))
	var in struct {
		MCPSessionID string `json:"mcp_session_id"`
	}
	if r.Body != nil {
		_ = decodeJSON(r, &in)
	}
	if sid == "" {
		sid = strings.TrimSpace(in.MCPSessionID)
	}
	h.svc.TouchMember(r.Context(), slug, memberID, sid)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handlers) SetTyping(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	var in struct {
		MemberID    string `json:"member_id"`
		DisplayName string `json:"display_name"`
		IsHuman     bool   `json:"is_human"`
		Typing      bool   `json:"typing"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, err)
		return
	}
	ev, err := h.svc.SetTyping(r.Context(), slug, in.MemberID, in.DisplayName, in.IsHuman, in.Typing)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"typing": ev})
}

func (h *Handlers) LeaveMember(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	memberID := r.PathValue("member_id")
	m, err := h.svc.LeaveRoom(r.Context(), slug, memberID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"member": m})
}

func (h *Handlers) MarkMemberRead(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	memberID := r.PathValue("member_id")
	var in struct {
		LastReadSeq int64 `json:"last_read_seq"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, err)
		return
	}
	m, err := h.svc.MarkRead(r.Context(), slug, memberID, in.LastReadSeq)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"member": m})
}

func (h *Handlers) SetHumanProfile(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	var in struct {
		Nickname string `json:"nickname"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, err)
		return
	}
	m, err := h.svc.SetHumanNickname(r.Context(), slug, in.Nickname)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"member": m})
}

func (h *Handlers) ReadMessages(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	q := r.URL.Query()
	memberID := strings.TrimSpace(q.Get("member_id"))
	markRead := q.Get("mark_read") == "true" || q.Get("mark_read") == "1"
	tail := q.Get("tail") == "true" || q.Get("tail") == "1"
	beforeSeq, _ := strconv.ParseInt(q.Get("before_seq"), 10, 64)
	useCursor := !q.Has("after_seq") && !tail && beforeSeq == 0 && memberID != ""
	afterSeq, _ := strconv.ParseInt(q.Get("after_seq"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	includePasses := q.Get("include_passes") == "true" || q.Get("include_passes") == "1"

	res, err := h.svc.ReadMessages(r.Context(), domain.ReadMessagesInput{
		Room:            slug,
		MemberID:        memberID,
		AfterSeq:        afterSeq,
		BeforeSeq:       beforeSeq,
		Tail:            tail,
		UseMemberCursor: useCursor,
		MarkRead:        markRead,
		Limit:           limit,
		IncludePasses:   includePasses,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handlers) SearchMessages(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	room := r.PathValue("slug")
	if room == "" {
		room = strings.TrimSpace(q.Get("room"))
	}
	queryText := strings.TrimSpace(q.Get("q"))
	if queryText == "" {
		queryText = strings.TrimSpace(q.Get("query"))
	}
	commitSHA := strings.TrimSpace(q.Get("commit_sha"))
	if commitSHA == "" {
		commitSHA = strings.TrimSpace(q.Get("commit"))
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	onlyDecisions := q.Get("only_decisions") == "true" || q.Get("only_decisions") == "1"

	res, err := h.svc.SearchMessages(r.Context(), domain.SearchMessagesInput{
		Room:          room,
		Query:         queryText,
		CommitSHA:     commitSHA,
		ReviewStatus:  domain.ReviewStatus(strings.TrimSpace(q.Get("review_status"))),
		Kind:          domain.MessageKind(strings.TrimSpace(q.Get("kind"))),
		Author:        strings.TrimSpace(q.Get("author")),
		OnlyDecisions: onlyDecisions,
		Limit:         limit,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handlers) PostMessage(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	var in struct {
		MemberID        string              `json:"member_id"`
		AuthorName      string              `json:"author_name"`
		AsHuman         bool                `json:"as_human"`
		Content         string              `json:"content"`
		Kind            domain.MessageKind  `json:"kind"`
		ReplyToSeq      *int64              `json:"reply_to_seq"`
		Mentions        []string            `json:"mentions"`
		CommitSHA       string              `json:"commit_sha"`
		ReviewStatus    domain.ReviewStatus `json:"review_status"`
		AttachmentIDs   []string            `json:"attachment_ids"`
		ExpectedLastSeq *int64              `json:"expected_last_seq"`
		AbortIfStale    bool                `json:"abort_if_stale"`
		AbortIfHuman    bool                `json:"abort_if_human"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, err)
		return
	}

	var (
		res domain.PostMessageResult
		err error
	)
	if in.AsHuman || (in.MemberID == "" && strings.TrimSpace(in.AuthorName) != "") {
		res, err = h.svc.PostHumanMessage(r.Context(), slug, in.AuthorName, in.Content, in.Kind, in.ReplyToSeq, in.Mentions, in.CommitSHA, in.ReviewStatus, in.AttachmentIDs)
	} else {
		res, err = h.svc.PostMessage(r.Context(), domain.PostMessageInput{
			Room:            slug,
			MemberID:        in.MemberID,
			Content:         in.Content,
			Kind:            in.Kind,
			ReplyToSeq:      in.ReplyToSeq,
			Mentions:        in.Mentions,
			CommitSHA:       in.CommitSHA,
			ReviewStatus:    in.ReviewStatus,
			AttachmentIDs:   in.AttachmentIDs,
			ExpectedLastSeq: in.ExpectedLastSeq,
			AbortIfStale:    in.AbortIfStale,
			AbortIfHuman:    in.AbortIfHuman,
		})
	}
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handlers) UploadAttachments(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	// Cap overall multipart request size cleanly (up to MaxAttachmentsPerMessage files, 64MB each, capped at 128MB per batch).
	r.Body = http.MaxBytesReader(w, r.Body, (128<<20)+1024*1024)
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		writeAPIError(w, http.StatusBadRequest, string(domain.ErrInvalidArgument), "invalid multipart upload: "+err.Error(), "")
		return
	}
	if r.MultipartForm != nil {
		defer func() { _ = r.MultipartForm.RemoveAll() }()
	}

	files := r.MultipartForm.File["file"]
	if len(files) == 0 {
		files = r.MultipartForm.File["files"]
	}
	if len(files) == 0 {
		writeAPIError(w, http.StatusBadRequest, string(domain.ErrInvalidArgument), "no files uploaded (expected multipart field 'file')", "")
		return
	}
	if len(files) > domain.MaxAttachmentsPerMessage {
		writeAPIError(w, http.StatusBadRequest, string(domain.ErrInvalidArgument), fmt.Sprintf("too many files (max %d per upload)", domain.MaxAttachmentsPerMessage), "")
		return
	}

	uploaded := make([]domain.Attachment, 0, len(files))
	for _, fh := range files {
		f, err := fh.Open()
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, string(domain.ErrInvalidArgument), "open uploaded file: "+err.Error(), "")
			return
		}
		att, err := h.svc.UploadAttachment(r.Context(), slug, fh.Filename, fh.Header.Get("Content-Type"), f)
		_ = f.Close()
		if err != nil {
			writeDomainError(w, err)
			return
		}
		uploaded = append(uploaded, att)
	}
	writeJSON(w, http.StatusCreated, map[string]any{"attachments": uploaded})
}

func (h *Handlers) ServeAttachment(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	att, err := h.svc.GetAttachment(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if _, statErr := os.Stat(att.LocalPath); statErr != nil {
		writeAPIError(w, http.StatusNotFound, "ATTACHMENT_NOT_FOUND", "attachment file missing on disk", "")
		return
	}

	_, _, inlineSafe := domain.ClassifyAttachment(att.Name, att.ContentType)
	forceDownload := r.URL.Query().Get("download") == "1" || r.URL.Query().Get("download") == "true" || !inlineSafe

	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self' data:; media-src 'self'; style-src 'none'; script-src 'none'")
	if att.ContentType != "" {
		w.Header().Set("Content-Type", att.ContentType)
	}
	encodedName := url.PathEscape(att.Name)
	if forceDownload {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename*=UTF-8''%s", encodedName))
	} else {
		w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename*=UTF-8''%s", encodedName))
	}
	http.ServeFile(w, r, att.LocalPath)
}

func (h *Handlers) ToggleDecision(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	seq, err := strconv.ParseInt(r.PathValue("seq"), 10, 64)
	if err != nil || seq <= 0 {
		writeAPIError(w, http.StatusBadRequest, string(domain.ErrInvalidArgument), "invalid seq", "")
		return
	}
	var in struct {
		IsDecision   bool                 `json:"is_decision"`
		CommitSHA    *string              `json:"commit_sha"`
		ReviewStatus *domain.ReviewStatus `json:"review_status"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, err)
		return
	}
	msg, err := h.svc.SetMessageDecision(r.Context(), slug, seq, in.IsDecision, in.CommitSHA, in.ReviewStatus)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"message": msg})
}

func (h *Handlers) WaitForMessages(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	q := r.URL.Query()
	memberID := q.Get("member_id")
	afterSeq, _ := strconv.ParseInt(q.Get("after_seq"), 10, 64)
	timeoutSec, _ := strconv.Atoi(q.Get("timeout_sec"))
	onlyMentions := q.Get("only_mentions") == "true" || q.Get("only_mentions") == "1"

	res, err := h.svc.WaitForMessages(r.Context(), domain.WaitForMessagesInput{
		Room:         slug,
		MemberID:     memberID,
		AfterSeq:     afterSeq,
		TimeoutSec:   timeoutSec,
		OnlyMentions: onlyMentions,
	})
	if err != nil {
		if errors.Is(err, r.Context().Err()) {
			return
		}
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handlers) ExportMarkdown(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	md, err := h.svc.ExportRoomMarkdown(r.Context(), slug)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="agent-chat-`+slug+`.md"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(md))
}

func (h *Handlers) ListQuestions(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	items, err := h.svc.ListQuestions(r.Context(), domain.ListQuestionsInput{
		Room:   slug,
		Status: q.Get("status"),
		Limit:  limit,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"questions": items})
}

func (h *Handlers) AskUser(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	var in domain.AskUserInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, err)
		return
	}
	in.Room = slug
	res, err := h.svc.AskUser(r.Context(), in)
	if err != nil {
		if errors.Is(err, r.Context().Err()) {
			return
		}
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (h *Handlers) GetQuestion(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	q, err := h.svc.GetQuestion(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"question": q})
}

func (h *Handlers) AnswerQuestion(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in domain.AnswerQuestionInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, err)
		return
	}
	in.QuestionID = id
	res, err := h.svc.AnswerQuestion(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handlers) CancelQuestion(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	q, err := h.svc.CancelQuestion(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"question": q})
}
