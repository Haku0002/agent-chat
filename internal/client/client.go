package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/agent-chat/agent-chat/internal/domain"
)

// HTTPError represents a non-JSON HTTP error response returned by the Hub or a proxy.
type HTTPError struct {
	StatusCode int
	Body       string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Body)
}

// IsTransientError reports whether err is a transient network/transport failure or
// retryable gateway HTTP status (502/503/504/429) rather than a terminal API/context error.
func IsTransientError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if _, ok := domain.AsError(err); ok {
		return false
	}
	var httpErr *HTTPError
	if errors.As(err, &httpErr) {
		switch httpErr.StatusCode {
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, http.StatusTooManyRequests:
			return true
		default:
			return false
		}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ETIMEDOUT) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	low := strings.ToLower(err.Error())
	for _, needle := range []string{
		"connection reset",
		"connection refused",
		"connection aborted",
		"forcibly closed",
		"broken pipe",
		"unexpected eof",
		"server closed idle connection",
		"wsarecv",
		"wsasend",
		"connectex",
	} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

func New(baseURL, token string) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   token,
		http:    &http.Client{},
	}
}

// CloseIdleConnections drops pooled keep-alive sockets after a transient disconnect.
func (c *Client) CloseIdleConnections() {
	if c.http != nil {
		c.http.CloseIdleConnections()
	}
}

func (c *Client) doJSON(ctx context.Context, method, path string, body any, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, r)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var apiErr struct {
			Error *domain.Error `json:"error"`
		}
		if json.Unmarshal(raw, &apiErr) == nil && apiErr.Error != nil && apiErr.Error.Code != "" {
			return apiErr.Error
		}
		return &HTTPError{StatusCode: resp.StatusCode, Body: strings.TrimSpace(string(raw))}
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (c *Client) ListRooms(ctx context.Context, includeArchived bool) ([]domain.Room, error) {
	res, err := c.ListRoomsWithMatch(ctx, includeArchived, "")
	if err != nil {
		return nil, err
	}
	return res.Rooms, nil
}

func (c *Client) ListRoomsWithMatch(ctx context.Context, includeArchived bool, workspace string) (domain.ListRoomsResult, error) {
	var res domain.ListRoomsResult
	q := url.Values{}
	if includeArchived {
		q.Set("include_archived", "true")
	}
	if strings.TrimSpace(workspace) != "" {
		q.Set("workspace", strings.TrimSpace(workspace))
	}
	path := "/api/v1/rooms"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &res); err != nil {
		return domain.ListRoomsResult{}, err
	}
	return res, nil
}

func (c *Client) CreateRoom(ctx context.Context, in domain.CreateRoomInput) (domain.Room, error) {
	var res struct {
		Room domain.Room `json:"room"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/rooms", in, &res); err != nil {
		return domain.Room{}, err
	}
	return res.Room, nil
}

func (c *Client) UpdateRoom(ctx context.Context, slug string, in domain.UpdateRoomInput) (domain.Room, error) {
	var res struct {
		Room domain.Room `json:"room"`
	}
	if err := c.doJSON(ctx, http.MethodPatch, "/api/v1/rooms/"+url.PathEscape(slug), in, &res); err != nil {
		return domain.Room{}, err
	}
	return res.Room, nil
}

func (c *Client) JoinRoom(ctx context.Context, in domain.JoinRoomInput) (domain.JoinRoomResult, error) {
	var res domain.JoinRoomResult
	path := "/api/v1/join"
	if strings.TrimSpace(in.Room) != "" {
		path = "/api/v1/rooms/" + url.PathEscape(in.Room) + "/members"
	}
	if err := c.doJSON(ctx, http.MethodPost, path, in, &res); err != nil {
		return domain.JoinRoomResult{}, err
	}
	return res, nil
}

func (c *Client) WhoIsOnline(ctx context.Context, slug string) (domain.Room, []domain.Member, error) {
	var res struct {
		Room    domain.Room     `json:"room"`
		Members []domain.Member `json:"members"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/rooms/"+url.PathEscape(slug)+"/members", nil, &res); err != nil {
		return domain.Room{}, nil, err
	}
	return res.Room, res.Members, nil
}

func (c *Client) WakeMember(ctx context.Context, in domain.WakeMemberInput) (domain.WakeMemberResult, error) {
	var res domain.WakeMemberResult
	path := fmt.Sprintf("/api/v1/rooms/%s/members/%s/wake", url.PathEscape(in.Room), url.PathEscape(in.MemberID))
	body := map[string]any{
		"reason": in.Reason,
		"force":  in.Force,
	}
	if err := c.doJSON(ctx, http.MethodPost, path, body, &res); err != nil {
		return domain.WakeMemberResult{}, err
	}
	return res, nil
}

func (c *Client) SetStatus(ctx context.Context, slug, memberID string, status domain.MemberStatus) (domain.Member, error) {
	var res struct {
		Member domain.Member `json:"member"`
	}
	path := fmt.Sprintf("/api/v1/rooms/%s/members/%s/status", url.PathEscape(slug), url.PathEscape(memberID))
	body := map[string]any{"status": status}
	if err := c.doJSON(ctx, http.MethodPost, path, body, &res); err != nil {
		return domain.Member{}, err
	}
	return res.Member, nil
}

type ReadRequest struct {
	MemberID      string
	AfterSeq      *int64
	Limit         int
	IncludePasses bool
	MarkRead      bool
}

func (c *Client) ReadMessages(ctx context.Context, slug string, req ReadRequest) (domain.ReadMessagesResult, error) {
	q := url.Values{}
	if req.MemberID != "" {
		q.Set("member_id", req.MemberID)
	}
	if req.AfterSeq != nil {
		q.Set("after_seq", strconv.FormatInt(*req.AfterSeq, 10))
	}
	if req.Limit > 0 {
		q.Set("limit", strconv.Itoa(req.Limit))
	}
	if req.IncludePasses {
		q.Set("include_passes", "true")
	}
	if req.MarkRead {
		q.Set("mark_read", "true")
	}
	path := "/api/v1/rooms/" + url.PathEscape(slug) + "/messages"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var res domain.ReadMessagesResult
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &res); err != nil {
		return domain.ReadMessagesResult{}, err
	}
	return res, nil
}

func (c *Client) SearchMessages(ctx context.Context, in domain.SearchMessagesInput) (domain.SearchMessagesResult, error) {
	q := url.Values{}
	if in.Query != "" {
		q.Set("q", in.Query)
	}
	if in.CommitSHA != "" {
		q.Set("commit_sha", in.CommitSHA)
	}
	if in.ReviewStatus != "" {
		q.Set("review_status", string(in.ReviewStatus))
	}
	if in.Kind != "" {
		q.Set("kind", string(in.Kind))
	}
	if in.Author != "" {
		q.Set("author", in.Author)
	}
	if in.OnlyDecisions {
		q.Set("only_decisions", "true")
	}
	if in.Limit > 0 {
		q.Set("limit", strconv.Itoa(in.Limit))
	}
	path := "/api/v1/messages/search"
	if in.Room != "" {
		path = "/api/v1/rooms/" + url.PathEscape(in.Room) + "/search"
	}
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var res domain.SearchMessagesResult
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &res); err != nil {
		return domain.SearchMessagesResult{}, err
	}
	return res, nil
}

type PostRequest struct {
	MemberID        string              `json:"member_id,omitempty"`
	AuthorName      string              `json:"author_name,omitempty"`
	AsHuman         bool                `json:"as_human,omitempty"`
	Content         string              `json:"content"`
	Kind            domain.MessageKind  `json:"kind,omitempty"`
	ReplyToSeq      *int64              `json:"reply_to_seq,omitempty"`
	Mentions        []string            `json:"mentions,omitempty"`
	CommitSHA       string              `json:"commit_sha,omitempty"`
	ReviewStatus    domain.ReviewStatus `json:"review_status,omitempty"`
	AttachmentIDs   []string            `json:"attachment_ids,omitempty"`
	ExpectedLastSeq *int64              `json:"expected_last_seq,omitempty"`
	AbortIfStale    bool                `json:"abort_if_stale,omitempty"`
	AbortIfHuman    bool                `json:"abort_if_human,omitempty"`
}

func (c *Client) UploadAttachment(ctx context.Context, slug, filePath string) (domain.Attachment, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return domain.Attachment{}, fmt.Errorf("open attachment %s: %w", filePath, err)
	}
	defer f.Close()

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", filepath.Base(filePath))
	if err != nil {
		return domain.Attachment{}, err
	}
	if _, err := io.Copy(part, f); err != nil {
		return domain.Attachment{}, err
	}
	if err := mw.Close(); err != nil {
		return domain.Attachment{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/v1/rooms/"+url.PathEscape(slug)+"/attachments", &body)
	if err != nil {
		return domain.Attachment{}, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return domain.Attachment{}, err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return domain.Attachment{}, err
	}
	if resp.StatusCode >= 400 {
		var errWrap struct {
			Error *domain.Error `json:"error"`
		}
		if json.Unmarshal(respBytes, &errWrap) == nil && errWrap.Error != nil && errWrap.Error.Code != "" {
			return domain.Attachment{}, errWrap.Error
		}
		return domain.Attachment{}, &HTTPError{StatusCode: resp.StatusCode, Body: strings.TrimSpace(string(respBytes))}
	}
	var out struct {
		Attachments []domain.Attachment `json:"attachments"`
	}
	if err := json.Unmarshal(respBytes, &out); err != nil {
		return domain.Attachment{}, fmt.Errorf("decode upload response: %w", err)
	}
	if len(out.Attachments) == 0 {
		return domain.Attachment{}, fmt.Errorf("upload returned empty attachment list")
	}
	return out.Attachments[0], nil
}

func (c *Client) PostMessage(ctx context.Context, slug string, req PostRequest) (domain.PostMessageResult, error) {
	var res domain.PostMessageResult
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/rooms/"+url.PathEscape(slug)+"/messages", req, &res); err != nil {
		return domain.PostMessageResult{}, err
	}
	return res, nil
}

func (c *Client) WaitForMessages(ctx context.Context, slug, memberID string, afterSeq int64, timeoutSec int, onlyMentions bool) (domain.WaitForMessagesResult, error) {
	q := url.Values{}
	q.Set("member_id", memberID)
	q.Set("after_seq", strconv.FormatInt(afterSeq, 10))
	if timeoutSec > 0 {
		q.Set("timeout_sec", strconv.Itoa(timeoutSec))
	}
	if onlyMentions {
		q.Set("only_mentions", "true")
	}
	path := "/api/v1/rooms/" + url.PathEscape(slug) + "/wait?" + q.Encode()
	var res domain.WaitForMessagesResult
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &res); err != nil {
		return domain.WaitForMessagesResult{}, err
	}
	return res, nil
}

func (c *Client) MarkRead(ctx context.Context, slug, memberID string, lastReadSeq int64) (domain.Member, error) {
	var res struct {
		Member domain.Member `json:"member"`
	}
	path := "/api/v1/rooms/" + url.PathEscape(slug) + "/members/" + url.PathEscape(memberID) + "/read"
	if err := c.doJSON(ctx, http.MethodPost, path, map[string]int64{"last_read_seq": lastReadSeq}, &res); err != nil {
		return domain.Member{}, err
	}
	return res.Member, nil
}

func (c *Client) LeaveRoom(ctx context.Context, slug, memberID string) (domain.Member, error) {
	var res struct {
		Member domain.Member `json:"member"`
	}
	path := "/api/v1/rooms/" + url.PathEscape(slug) + "/members/" + url.PathEscape(memberID) + "/leave"
	if err := c.doJSON(ctx, http.MethodPost, path, nil, &res); err != nil {
		return domain.Member{}, err
	}
	return res.Member, nil
}

func (c *Client) InviteAgent(ctx context.Context, in domain.InviteAgentInput) (domain.InviteAgentResult, error) {
	var res domain.InviteAgentResult
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/rooms/"+url.PathEscape(in.Room)+"/invite", in, &res); err != nil {
		return domain.InviteAgentResult{}, err
	}
	return res, nil
}

func (c *Client) AskUser(ctx context.Context, slug string, in domain.AskUserInput) (domain.AskUserResult, error) {
	var res domain.AskUserResult
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/rooms/"+url.PathEscape(slug)+"/questions", in, &res); err != nil {
		return domain.AskUserResult{}, err
	}
	return res, nil
}

func (c *Client) ListQuestions(ctx context.Context, slug, status string, limit int) ([]domain.Question, error) {
	q := url.Values{}
	if status != "" {
		q.Set("status", status)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := "/api/v1/rooms/" + url.PathEscape(slug) + "/questions"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var res struct {
		Questions []domain.Question `json:"questions"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &res); err != nil {
		return nil, err
	}
	return res.Questions, nil
}

func (c *Client) ExportMarkdown(ctx context.Context, slug string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v1/rooms/"+url.PathEscape(slug)+"/export.md", nil)
	if err != nil {
		return "", err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 400 {
		return "", &HTTPError{StatusCode: resp.StatusCode, Body: strings.TrimSpace(string(b))}
	}
	return string(b), nil
}
