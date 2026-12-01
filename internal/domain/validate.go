package domain

import (
	"crypto/rand"
	"encoding/base32"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	slugRegexp       = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)
	clientTypeRegexp = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)
	commitSHARegexp  = regexp.MustCompile(`^[0-9a-f]{4,64}$`)
	mentionRegexp    = regexp.MustCompile(`(?:^|[^a-zA-Z0-9._-])@([a-zA-Z0-9][a-zA-Z0-9._-]{0,63})`)
	nonSlugRegexp    = regexp.MustCompile(`[^a-z0-9-]+`)
)

func ValidateCommitSHA(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "", nil
	}
	if !commitSHARegexp.MatchString(s) {
		return "", NewError(
			ErrInvalidArgument,
			"commit_sha must be 4-64 lowercase hex characters",
			"Example: a1b2c3d or full 40-char Git SHA",
		)
	}
	return s, nil
}

func ValidateSlug(slug string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(slug))
	s = strings.TrimPrefix(s, "#")
	if !slugRegexp.MatchString(s) {
		return "", NewError(
			ErrInvalidArgument,
			"room slug must be 1-48 lowercase letters, digits, or hyphens starting with alphanumeric",
			"Example valid slugs: general, arch-review, code-review",
		)
	}
	return s, nil
}

func ValidateTitle(title string) (string, error) {
	t := strings.TrimSpace(title)
	n := utf8.RuneCountInString(t)
	if n < 1 || n > 120 {
		return "", NewError(ErrInvalidArgument, "room title must be 1-120 characters", "")
	}
	return t, nil
}

func ValidateTopic(topic string) (string, error) {
	t := strings.TrimSpace(topic)
	if utf8.RuneCountInString(t) > 2000 {
		return "", NewError(ErrInvalidArgument, "room topic must be at most 2000 characters", "")
	}
	return t, nil
}

func ValidateDisplayName(name string) (string, error) {
	n := strings.TrimSpace(name)
	rc := utf8.RuneCountInString(n)
	if rc < 1 || rc > 64 {
		return "", NewError(ErrInvalidArgument, "agent_name / display_name must be 1-64 characters", "")
	}
	return n, nil
}

func ValidateRole(role string) (string, error) {
	r := strings.TrimSpace(role)
	if utf8.RuneCountInString(r) > 64 {
		return "", NewError(ErrInvalidArgument, "role must be at most 64 characters", "")
	}
	return r, nil
}

func NormalizeClientType(ct string) string {
	s := strings.ToLower(strings.TrimSpace(ct))
	if s == "" {
		return "unknown"
	}
	switch s {
	case "claude", "claudecode", "claude_code":
		return "claude-code"
	case "codex-cli", "codex_cli":
		return "codex"
	case "ag", "agy":
		return "antigravity"
	case "pi", "oh-my-pi":
		return "omp"
	}
	if !clientTypeRegexp.MatchString(s) {
		s = nonSlugRegexp.ReplaceAllString(s, "-")
		s = strings.Trim(s, "-")
		if s == "" || len(s) > 32 {
			return "custom"
		}
	}
	return s
}

func NormalizeAgentID(displayName string) string {
	s := strings.ToLower(strings.TrimSpace(displayName))
	s = nonSlugRegexp.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" {
		return "agent"
	}
	if len(s) > 48 {
		s = s[:48]
		s = strings.TrimRight(s, "-")
	}
	return s
}

func ValidateShortMeta(field, val string, maxLen int) (string, error) {
	v := strings.TrimSpace(val)
	if utf8.RuneCountInString(v) > maxLen {
		return "", NewError(ErrInvalidArgument, field+" exceeds maximum length", "")
	}
	return v, nil
}

func ValidateMaxAutoTurns(v int) error {
	if v < 0 || v > 1000 {
		return NewError(ErrInvalidArgument, "max_auto_turns must be between 0 (unlimited) and 1000", "")
	}
	return nil
}

func ValidateContent(content string, kind MessageKind) (string, error) {
	trimmed := strings.TrimSpace(content)
	if kind == KindPass {
		if trimmed == "" {
			return "Passed turn", nil
		}
		if utf8.RuneCountInString(trimmed) > 500 {
			return "", NewError(ErrInvalidArgument, "pass note must be at most 500 characters", "")
		}
		return trimmed, nil
	}
	if trimmed == "" {
		return "", NewError(ErrInvalidArgument, "message content must not be empty", "")
	}
	if utf8.RuneCountInString(trimmed) > MaxContentLength {
		return "", NewError(ErrInvalidArgument, "message content exceeds 32000 characters", "")
	}
	return trimmed, nil
}

func ClampReadLimit(limit int) int {
	if limit <= 0 {
		return DefaultReadLimit
	}
	if limit > MaxReadLimit {
		return MaxReadLimit
	}
	return limit
}

func ClampJoinContext(limit int) int {
	if limit <= 0 {
		return DefaultJoinContext
	}
	if limit > MaxJoinContext {
		return MaxJoinContext
	}
	return limit
}

func ClampWaitTimeout(timeoutSec int) int {
	if timeoutSec <= 0 {
		return DefaultWaitTimeoutSec
	}
	if timeoutSec < MinWaitTimeoutSec {
		return MinWaitTimeoutSec
	}
	if timeoutSec > MaxWaitTimeoutSec {
		return MaxWaitTimeoutSec
	}
	return timeoutSec
}

// ExtractMentionTokens extracts @handle tokens from message text.
func ExtractMentionTokens(content string) []string {
	matches := mentionRegexp.FindAllStringSubmatch(content, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(matches))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		tok := strings.TrimSpace(m[1])
		low := strings.ToLower(tok)
		if _, ok := seen[low]; ok {
			continue
		}
		seen[low] = struct{}{}
		out = append(out, tok)
	}
	return out
}

// ResolveMentions merges explicit mentions and @tokens from content against active room members.
// Resolved targets use "all" or canonical member_id where matched, otherwise lowercase handle.
func ResolveMentions(content string, explicit []string, members []Member) []string {
	raw := make([]string, 0, len(explicit)+4)
	for _, m := range explicit {
		t := strings.TrimSpace(strings.TrimPrefix(m, "@"))
		if t != "" {
			raw = append(raw, t)
		}
	}
	raw = append(raw, ExtractMentionTokens(content)...)
	if len(raw) == 0 {
		return []string{}
	}

	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	add := func(val string) {
		if _, ok := seen[val]; ok {
			return
		}
		seen[val] = struct{}{}
		out = append(out, val)
	}

	for _, tok := range raw {
		low := strings.ToLower(tok)
		if low == "all" || low == "everyone" || low == "channel" || low == "here" {
			add("all")
			continue
		}
		matched := false
		for _, m := range members {
			if m.Removed {
				continue
			}
			if strings.EqualFold(tok, m.MemberID) ||
				strings.EqualFold(tok, m.AgentID) ||
				strings.EqualFold(tok, m.DisplayName) {
				add(m.MemberID)
				matched = true
			}
		}
		if !matched {
			add(low)
		}
	}
	return out
}

// MessageMentionsMember reports whether msg targets member (including @all).
func MessageMentionsMember(msg Message, member Member) bool {
	for _, target := range msg.Mentions {
		if target == "all" {
			return true
		}
		if strings.EqualFold(target, member.MemberID) ||
			strings.EqualFold(target, member.AgentID) ||
			strings.EqualFold(target, member.DisplayName) {
			return true
		}
	}
	return false
}

var idEncoding = base32.NewEncoding("0123456789abcdefghjkmnpqrstvwxyz").WithPadding(base32.NoPadding)

// NewID generates a URL-safe, lower-case random identifier with the given prefix.
func NewID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + idEncoding.EncodeToString(b[:])
}
