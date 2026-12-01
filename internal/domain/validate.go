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
	mentionRegexp    = regexp.MustCompile(`(?:^|[^a-zA-Z0-9._-])@([\p{L}\p{N}][\p{L}\p{N}._-]{0,63})`)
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

// stripMarkdownCode removes Markdown fenced code blocks (``` or ~~~) and inline backtick code spans
// so documentation examples like `@all` or `@mention` inside code do not trigger real mentions.
func stripMarkdownCode(content string) string {
	if !strings.ContainsAny(content, "`~") {
		return content
	}

	// Pass 1: blank out fenced code block lines while preserving line structure.
	lines := strings.Split(content, "\n")
	var withoutFences strings.Builder
	withoutFences.Grow(len(content))
	var fenceChar byte
	var fenceLen int
	for idx, rawLine := range lines {
		line := strings.TrimSuffix(rawLine, "\r")
		leadSpaces := 0
		for leadSpaces < len(line) && leadSpaces < 4 && line[leadSpaces] == ' ' {
			leadSpaces++
		}
		if fenceLen == 0 {
			if leadSpaces <= 3 && leadSpaces < len(line) && (line[leadSpaces] == '`' || line[leadSpaces] == '~') {
				ch := line[leadSpaces]
				run := 0
				for leadSpaces+run < len(line) && line[leadSpaces+run] == ch {
					run++
				}
				rest := line[leadSpaces+run:]
				if run >= 3 && (ch == '~' || !strings.ContainsRune(rest, '`')) {
					fenceChar = ch
					fenceLen = run
					if idx > 0 {
						withoutFences.WriteByte('\n')
					}
					continue
				}
			}
			if idx > 0 {
				withoutFences.WriteByte('\n')
			}
			withoutFences.WriteString(line)
		} else {
			if leadSpaces <= 3 && leadSpaces < len(line) && line[leadSpaces] == fenceChar {
				run := 0
				for leadSpaces+run < len(line) && line[leadSpaces+run] == fenceChar {
					run++
				}
				if run >= fenceLen && strings.Trim(line[leadSpaces+run:], " \t") == "" {
					fenceChar = 0
					fenceLen = 0
				}
			}
			if idx > 0 {
				withoutFences.WriteByte('\n')
			}
		}
	}

	// Pass 2: replace matched CommonMark inline backtick code spans with a single space.
	src := withoutFences.String()
	if !strings.ContainsRune(src, '`') {
		return src
	}
	var out strings.Builder
	out.Grow(len(src))
	for i := 0; i < len(src); {
		if src[i] != '`' {
			out.WriteByte(src[i])
			i++
			continue
		}
		runEnd := i
		for runEnd < len(src) && src[runEnd] == '`' {
			runEnd++
		}
		n := runEnd - i

		// Find next exact run of n backticks.
		closeStart := -1
		for j := runEnd; j < len(src); {
			if src[j] != '`' {
				j++
				continue
			}
			k := j
			for k < len(src) && src[k] == '`' {
				k++
			}
			if k-j == n {
				closeStart = k
				break
			}
			j = k
		}
		if closeStart >= 0 {
			out.WriteByte(' ')
			i = closeStart
		} else {
			out.WriteString(src[i:runEnd])
			i = runEnd
		}
	}
	return out.String()
}

func isASCIIIdentRune(r rune) bool {
	return (r >= 'a' && r <= 'z') ||
		(r >= 'A' && r <= 'Z') ||
		(r >= '0' && r <= '9') ||
		r == '_' || r == '-' || r == '.'
}

func hasNonASCIIBoundaryPrefix(tok, candidate string) bool {
	candRunes := []rune(strings.ToLower(candidate))
	tokRunes := []rune(strings.ToLower(tok))
	if len(candRunes) == 0 || len(tokRunes) <= len(candRunes) {
		return false
	}
	for i, r := range candRunes {
		if tokRunes[i] != r {
			return false
		}
	}
	return !isASCIIIdentRune(tokRunes[len(candRunes)])
}

func isAllMentionKeyword(low string) bool {
	return low == "all" || low == "everyone" || low == "channel" || low == "here"
}

// ExtractMentionTokens extracts @handle tokens from message text outside Markdown code spans/blocks.
func ExtractMentionTokens(content string) []string {
	cleaned := stripMarkdownCode(content)
	matches := mentionRegexp.FindAllStringSubmatch(cleaned, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(matches))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		tok := strings.TrimRight(strings.TrimSpace(m[1]), ".")
		if tok == "" {
			continue
		}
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
		if isAllMentionKeyword(low) {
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
		if matched {
			continue
		}

		// Handle CJK/Unicode text directly glued after @all or a member handle (e.g. "@Codex-Reviewer的反馈").
		if hasNonASCIIBoundaryPrefix(tok, "all") ||
			hasNonASCIIBoundaryPrefix(tok, "everyone") ||
			hasNonASCIIBoundaryPrefix(tok, "channel") ||
			hasNonASCIIBoundaryPrefix(tok, "here") {
			add("all")
			continue
		}

		bestLen := 0
		var bestIDs []string
		for _, m := range members {
			if m.Removed {
				continue
			}
			for _, cand := range []string{m.DisplayName, m.AgentID} {
				if cand == "" || !hasNonASCIIBoundaryPrefix(tok, cand) {
					continue
				}
				cLen := utf8.RuneCountInString(cand)
				if cLen > bestLen {
					bestLen = cLen
					bestIDs = []string{m.MemberID}
				} else if cLen == bestLen {
					bestIDs = append(bestIDs, m.MemberID)
				}
			}
		}
		if len(bestIDs) > 0 {
			for _, id := range bestIDs {
				add(id)
			}
			continue
		}

		add(low)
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
