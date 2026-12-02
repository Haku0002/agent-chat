package domain

import (
	"crypto/rand"
	"encoding/base32"
	"fmt"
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
	return ValidateContentWithAttachments(content, kind, false)
}

func ValidateContentWithAttachments(content string, kind MessageKind, hasAttachments bool) (string, error) {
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
	if trimmed == "" && !hasAttachments {
		return "", NewError(ErrInvalidArgument, "message content must not be empty", "")
	}
	if utf8.RuneCountInString(trimmed) > MaxContentLength {
		return "", NewError(ErrInvalidArgument, "message content exceeds 32000 characters", "")
	}
	return trimmed, nil
}

var unsafeFilenameRegexp = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]+`)

// SanitizeAttachmentName returns a safe single-segment display/storage filename.
func SanitizeAttachmentName(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.LastIndexAny(s, `/\`); idx >= 0 {
		s = s[idx+1:]
	}
	s = unsafeFilenameRegexp.ReplaceAllString(s, "_")
	s = strings.Trim(s, " .")
	if s == "" || s == "." || s == ".." {
		return "attachment"
	}
	runes := []rune(s)
	if len(runes) > 120 {
		s = string(runes[:120])
	}
	return s
}

// ClassifyAttachment determines the display category, normalized MIME type, and whether
// the browser may render the asset inline safely (active HTML/SVG/JS formats are forced download).
func ClassifyAttachment(filename, rawMIME string) (kind string, contentType string, inlineSafe bool) {
	ext := ""
	if dot := strings.LastIndex(filename, "."); dot >= 0 && dot < len(filename)-1 {
		ext = strings.ToLower(filename[dot:])
	}
	ct := strings.ToLower(strings.TrimSpace(rawMIME))
	if semi := strings.IndexByte(ct, ';'); semi >= 0 {
		ct = strings.TrimSpace(ct[:semi])
	}

	// Active web formats must never execute inline on the Hub origin.
	switch ext {
	case ".html", ".htm", ".xhtml", ".svg", ".svgz", ".js", ".mjs", ".cjs":
		if ct == "" {
			ct = "application/octet-stream"
		}
		return "text", ct, false
	}
	if ct == "text/html" || ct == "application/xhtml+xml" || ct == "image/svg+xml" || ct == "application/javascript" || ct == "text/javascript" {
		return "text", ct, false
	}

	extMIME := map[string]string{
		".png":   "image/png",
		".jpg":   "image/jpeg",
		".jpeg":  "image/jpeg",
		".webp":  "image/webp",
		".gif":   "image/gif",
		".bmp":   "image/bmp",
		".avif":  "image/avif",
		".ico":   "image/x-icon",
		".mp4":   "video/mp4",
		".webm":  "video/webm",
		".mov":   "video/quicktime",
		".mkv":   "video/x-matroska",
		".ogv":   "video/ogg",
		".mp3":   "audio/mpeg",
		".wav":   "audio/wav",
		".ogg":   "audio/ogg",
		".flac":  "audio/flac",
		".m4a":   "audio/mp4",
		".aac":   "audio/aac",
		".opus":  "audio/opus",
		".pdf":   "application/pdf",
		".txt":   "text/plain; charset=utf-8",
		".md":    "text/markdown; charset=utf-8",
		".log":   "text/plain; charset=utf-8",
		".json":  "application/json; charset=utf-8",
		".yaml":  "text/yaml; charset=utf-8",
		".yml":   "text/yaml; charset=utf-8",
		".toml":  "text/plain; charset=utf-8",
		".csv":   "text/csv; charset=utf-8",
		".tsv":   "text/tab-separated-values; charset=utf-8",
		".diff":  "text/plain; charset=utf-8",
		".patch": "text/plain; charset=utf-8",
		".py":    "text/plain; charset=utf-8",
		".go":    "text/plain; charset=utf-8",
		".ts":    "text/plain; charset=utf-8",
		".tsx":   "text/plain; charset=utf-8",
		".cc":    "text/plain; charset=utf-8",
		".cpp":   "text/plain; charset=utf-8",
		".c":     "text/plain; charset=utf-8",
		".h":     "text/plain; charset=utf-8",
		".hpp":   "text/plain; charset=utf-8",
		".rs":    "text/plain; charset=utf-8",
		".ps1":   "text/plain; charset=utf-8",
		".sh":    "text/plain; charset=utf-8",
		".sql":   "text/plain; charset=utf-8",
		".ini":   "text/plain; charset=utf-8",
		".cfg":   "text/plain; charset=utf-8",
		".xml":   "text/plain; charset=utf-8",
		".zip":   "application/zip",
		".tar":   "application/x-tar",
		".gz":    "application/gzip",
		".tgz":   "application/gzip",
		".7z":    "application/x-7z-compressed",
		".rar":   "application/vnd.rar",
		".xz":    "application/x-xz",
		".exr":   "image/x-exr",
		".hdr":   "image/vnd.radiance",
		".blend": "application/x-blender",
	}

	if mapped, ok := extMIME[ext]; ok {
		ct = mapped
	} else if ct == "" {
		ct = "application/octet-stream"
	}

	switch ext {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp", ".avif", ".ico":
		return "image", ct, true
	case ".mp4", ".webm", ".mov", ".mkv", ".ogv":
		return "video", ct, true
	case ".mp3", ".wav", ".ogg", ".flac", ".m4a", ".aac", ".opus":
		return "audio", ct, true
	case ".pdf":
		return "pdf", ct, true
	case ".zip", ".tar", ".gz", ".tgz", ".7z", ".rar", ".xz":
		return "archive", ct, false
	case ".txt", ".md", ".log", ".json", ".yaml", ".yml", ".toml", ".csv", ".tsv", ".diff", ".patch",
		".py", ".go", ".ts", ".tsx", ".cc", ".cpp", ".c", ".h", ".hpp", ".rs", ".ps1", ".sh", ".sql", ".ini", ".cfg", ".xml":
		return "text", ct, true
	}

	switch {
	case strings.HasPrefix(ct, "image/") && ct != "image/x-exr" && ct != "image/vnd.radiance":
		return "image", ct, true
	case strings.HasPrefix(ct, "video/"):
		return "video", ct, true
	case strings.HasPrefix(ct, "audio/"):
		return "audio", ct, true
	case ct == "application/pdf":
		return "pdf", ct, true
	case strings.HasPrefix(ct, "text/") || ct == "application/json":
		return "text", "text/plain; charset=utf-8", true
	default:
		return "file", ct, false
	}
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

func ClampAskTimeout(sec int) int {
	if sec <= 0 {
		return DefaultAskTimeoutSec
	}
	if sec < MinAskTimeoutSec {
		return MinAskTimeoutSec
	}
	if sec > MaxAskTimeoutSec {
		return MaxAskTimeoutSec
	}
	return sec
}

func stripRecommendedPrefix(label string) (string, bool) {
	trimmed := strings.TrimSpace(label)
	low := strings.ToLower(trimmed)
	for _, prefix := range []string{"(recommended)", "[recommended]", "(推荐)", "（推荐）", "[推荐]"} {
		if strings.HasPrefix(low, prefix) {
			rest := strings.TrimSpace(trimmed[len(prefix):])
			if rest != "" {
				return rest, true
			}
		}
	}
	return trimmed, false
}

// ValidateQuestionSpec validates and normalizes an interactive questionnaire payload.
func ValidateQuestionSpec(title, description string, rawItems []QuestionItemInput) (string, string, []QuestionItem, error) {
	t := strings.TrimSpace(title)
	desc := strings.TrimSpace(description)
	if utf8.RuneCountInString(desc) > 2000 {
		return "", "", nil, NewError(ErrInvalidArgument, "question description too long", "Keep description under 2000 characters.")
	}
	if len(rawItems) == 0 {
		return "", "", nil, NewError(ErrInvalidArgument, "questions must contain at least 1 item", "Provide 1..8 question items with options.")
	}
	if len(rawItems) > MaxQuestionsPerCard {
		return "", "", nil, NewError(ErrInvalidArgument, fmt.Sprintf("too many questions (max %d per card)", MaxQuestionsPerCard), "")
	}

	items := make([]QuestionItem, 0, len(rawItems))
	seenQIDs := make(map[string]struct{}, len(rawItems))
	for i, raw := range rawItems {
		prompt := strings.TrimSpace(raw.Prompt)
		if prompt == "" {
			return "", "", nil, NewError(ErrInvalidArgument, fmt.Sprintf("question #%d prompt cannot be empty", i+1), "")
		}
		if utf8.RuneCountInString(prompt) > 500 {
			return "", "", nil, NewError(ErrInvalidArgument, fmt.Sprintf("question #%d prompt too long (max 500 chars)", i+1), "")
		}

		qid := strings.TrimSpace(raw.ID)
		if qid == "" {
			qid = fmt.Sprintf("q%d", i+1)
		}
		if _, dup := seenQIDs[qid]; dup {
			qid = fmt.Sprintf("q%d", i+1)
		}
		seenQIDs[qid] = struct{}{}

		allowCustom := true
		if raw.AllowCustom != nil {
			allowCustom = *raw.AllowCustom
		}

		if len(raw.Options) == 0 && !allowCustom {
			return "", "", nil, NewError(ErrInvalidArgument, fmt.Sprintf("question #%d must have options or allow_custom=true", i+1), "")
		}
		if len(raw.Options) > MaxOptionsPerQuestion {
			return "", "", nil, NewError(ErrInvalidArgument, fmt.Sprintf("question #%d has too many options (max %d)", i+1, MaxOptionsPerQuestion), "")
		}

		opts := make([]QuestionOption, 0, len(raw.Options))
		seenOptIDs := make(map[string]struct{}, len(raw.Options))
		for j, opt := range raw.Options {
			cleanLabel, inferredRec := stripRecommendedPrefix(opt.Label)
			if cleanLabel == "" {
				return "", "", nil, NewError(ErrInvalidArgument, fmt.Sprintf("question #%d option #%d label cannot be empty", i+1, j+1), "")
			}
			if utf8.RuneCountInString(cleanLabel) > 200 {
				return "", "", nil, NewError(ErrInvalidArgument, fmt.Sprintf("question #%d option #%d label too long (max 200 chars)", i+1, j+1), "")
			}
			optDesc := strings.TrimSpace(opt.Description)
			if utf8.RuneCountInString(optDesc) > 400 {
				return "", "", nil, NewError(ErrInvalidArgument, fmt.Sprintf("question #%d option #%d description too long (max 400 chars)", i+1, j+1), "")
			}
			oid := strings.TrimSpace(opt.ID)
			if oid == "" {
				oid = fmt.Sprintf("opt_%d", j+1)
			}
			if _, dup := seenOptIDs[oid]; dup {
				oid = fmt.Sprintf("opt_%d", j+1)
			}
			seenOptIDs[oid] = struct{}{}
			opts = append(opts, QuestionOption{
				ID:          oid,
				Label:       cleanLabel,
				Description: optDesc,
				Recommended: opt.Recommended || inferredRec,
			})
		}

		items = append(items, QuestionItem{
			ID:          qid,
			Prompt:      prompt,
			Options:     opts,
			MultiSelect: raw.MultiSelect,
			AllowCustom: allowCustom,
		})
	}

	if t == "" {
		t = items[0].Prompt
	}
	if utf8.RuneCountInString(t) > 160 {
		runes := []rune(t)
		t = string(runes[:160])
	}
	return t, desc, items, nil
}

// ValidateQuestionAnswers checks and normalizes answers submitted against a Question's items.
func ValidateQuestionAnswers(items []QuestionItem, rawAnswers []QuestionItemAnswer, rawNote string) ([]QuestionItemAnswer, string, error) {
	note := strings.TrimSpace(rawNote)
	if utf8.RuneCountInString(note) > 2000 {
		return nil, "", NewError(ErrInvalidArgument, "answer note too long (max 2000 chars)", "")
	}
	byQID := make(map[string]QuestionItemAnswer, len(rawAnswers))
	for _, a := range rawAnswers {
		qid := strings.TrimSpace(a.QuestionID)
		if qid != "" {
			byQID[qid] = a
		}
	}

	out := make([]QuestionItemAnswer, 0, len(items))
	for _, item := range items {
		submitted := byQID[item.ID]
		optByID := make(map[string]QuestionOption, len(item.Options))
		for _, opt := range item.Options {
			optByID[opt.ID] = opt
		}

		seenSel := make(map[string]struct{}, len(submitted.SelectedOptionIDs))
		selIDs := make([]string, 0, len(submitted.SelectedOptionIDs))
		selLabels := make([]string, 0, len(submitted.SelectedOptionIDs))
		for _, id := range submitted.SelectedOptionIDs {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			opt, ok := optByID[id]
			if !ok {
				return nil, "", NewError(ErrInvalidArgument, fmt.Sprintf("unknown option_id %q for question %q", id, item.ID), "")
			}
			if _, dup := seenSel[id]; dup {
				continue
			}
			seenSel[id] = struct{}{}
			selIDs = append(selIDs, id)
			selLabels = append(selLabels, opt.Label)
		}
		if !item.MultiSelect && len(selIDs) > 1 {
			return nil, "", NewError(ErrInvalidArgument, fmt.Sprintf("question %q only allows a single option", item.ID), "")
		}

		customText := strings.TrimSpace(submitted.CustomText)
		if customText != "" && !item.AllowCustom {
			return nil, "", NewError(ErrInvalidArgument, fmt.Sprintf("question %q does not allow custom free-text answers", item.ID), "")
		}
		if utf8.RuneCountInString(customText) > 2000 {
			return nil, "", NewError(ErrInvalidArgument, fmt.Sprintf("custom answer for question %q too long (max 2000 chars)", item.ID), "")
		}
		if len(selIDs) == 0 && customText == "" {
			return nil, "", NewError(ErrInvalidArgument, fmt.Sprintf("please answer question: %s", item.Prompt), "")
		}

		out = append(out, QuestionItemAnswer{
			QuestionID:        item.ID,
			SelectedOptionIDs: selIDs,
			SelectedLabels:    selLabels,
			CustomText:        customText,
		})
	}
	return out, note, nil
}

// FormatQuestionMarkdown produces a clean plain-Markdown representation of a questionnaire
// so CLI readers, Markdown exports, and agents without card UI still see the full prompt.
func FormatQuestionMarkdown(humanMention, title, description string, items []QuestionItem) string {
	var b strings.Builder
	if strings.TrimSpace(humanMention) != "" {
		b.WriteString("@")
		b.WriteString(strings.TrimSpace(humanMention))
		b.WriteString(" ")
	}
	b.WriteString("**[问卷] ")
	b.WriteString(title)
	b.WriteString("**")
	if description != "" {
		b.WriteString("\n")
		b.WriteString(description)
	}
	for i, item := range items {
		b.WriteString(fmt.Sprintf("\n\n%d. %s", i+1, item.Prompt))
		if item.MultiSelect {
			b.WriteString(" *(多选)*")
		}
		for _, opt := range item.Options {
			b.WriteString("\n   - ")
			b.WriteString(opt.Label)
			if opt.Recommended {
				b.WriteString(" *(推荐)*")
			}
			if opt.Description != "" {
				b.WriteString(" — ")
				b.WriteString(opt.Description)
			}
		}
	}
	return b.String()
}

// FormatQuestionAnswerMarkdown produces a crisp summary reply posted back to the channel
// when the human submits their questionnaire response.
func FormatQuestionAnswerMarkdown(askerName, title string, items []QuestionItem, answers []QuestionItemAnswer, note string) string {
	byQID := make(map[string]QuestionItemAnswer, len(answers))
	for _, a := range answers {
		byQID[a.QuestionID] = a
	}
	var b strings.Builder
	if strings.TrimSpace(askerName) != "" {
		b.WriteString("@")
		b.WriteString(strings.TrimSpace(askerName))
		b.WriteString(" ")
	}
	b.WriteString("**[问卷回复] ")
	b.WriteString(title)
	b.WriteString("**")
	for i, item := range items {
		ans := byQID[item.ID]
		parts := make([]string, 0, len(ans.SelectedLabels)+1)
		for _, lbl := range ans.SelectedLabels {
			parts = append(parts, "**"+lbl+"**")
		}
		if ans.CustomText != "" {
			parts = append(parts, "自定义："+ans.CustomText)
		}
		b.WriteString(fmt.Sprintf("\n%d. %s -> %s", i+1, item.Prompt, strings.Join(parts, "；")))
	}
	if note != "" {
		b.WriteString("\n\n补充说明：")
		b.WriteString(note)
	}
	return b.String()
}
