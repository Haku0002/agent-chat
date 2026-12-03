package domain

import (
	"crypto/rand"
	"strings"
	"unicode"
)

// Unambiguous uppercase alphabet (excludes 0/O and 1/I/L) for short room join codes.
const joinCodeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

const JoinCodeLength = 6

// NewJoinCode generates a short, human-readable 6-character room join code (e.g. "K7M2P9").
func NewJoinCode() string {
	var raw [JoinCodeLength]byte
	if _, err := rand.Read(raw[:]); err != nil {
		// Fallback to NewID entropy if crypto/rand ever errors.
		fallback := strings.ToUpper(NewID(""))
		out := make([]byte, JoinCodeLength)
		for i := 0; i < JoinCodeLength; i++ {
			idx := int(fallback[i%len(fallback)]) % len(joinCodeAlphabet)
			out[i] = joinCodeAlphabet[idx]
		}
		return string(out)
	}
	out := make([]byte, JoinCodeLength)
	for i, b := range raw {
		out[i] = joinCodeAlphabet[int(b)%len(joinCodeAlphabet)]
	}
	return string(out)
}

// NormalizeJoinCode canonicalizes a caller-supplied join code (trim whitespace/punctuation, uppercase).
func NormalizeJoinCode(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "#")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '-' || r == '_' || unicode.IsSpace(r) {
			continue
		}
		b.WriteRune(unicode.ToUpper(r))
	}
	return b.String()
}

// ValidateJoinCode validates a non-empty join code (returns "" if empty).
func ValidateJoinCode(raw string) (string, error) {
	norm := NormalizeJoinCode(raw)
	if norm == "" {
		return "", nil
	}
	if len(norm) < 4 || len(norm) > 16 {
		return "", NewError(ErrInvalidArgument, "join_code must be 4-16 alphanumeric characters", "Copy the room's join code from the AgentChat Web UI header or list_rooms.")
	}
	for _, r := range norm {
		if !((r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
			return "", NewError(ErrInvalidArgument, "join_code must contain only letters and digits", "")
		}
	}
	return norm, nil
}

// NormalizeWorkspacePath normalizes Windows/POSIX filesystem paths for reliable comparison.
func NormalizeWorkspacePath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\\", "/")
	for strings.Contains(s, "//") && !strings.HasPrefix(s, "//") {
		s = strings.ReplaceAll(s, "//", "/")
	}
	// Preserve drive root like "e:/" or POSIX root "/".
	if len(s) > 1 {
		if !(len(s) == 3 && s[1] == ':' && s[2] == '/') {
			s = strings.TrimRight(s, "/")
		}
	}
	// Lowercase Windows drive paths and case-insensitive paths consistently.
	if len(s) >= 2 && s[1] == ':' && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) {
		return strings.ToLower(s)
	}
	return strings.ToLower(s)
}

// WorkspaceMatches reports whether two workspace paths refer to the same directory
// or a clean parent/child directory boundary (e.g. repo root and subdirectory).
func WorkspaceMatches(a, b string) bool {
	na := NormalizeWorkspacePath(a)
	nb := NormalizeWorkspacePath(b)
	if na == "" || nb == "" {
		return false
	}
	if na == nb {
		return true
	}
	if strings.HasPrefix(na, nb+"/") || (strings.HasSuffix(nb, "/") && strings.HasPrefix(na, nb)) {
		return true
	}
	if strings.HasPrefix(nb, na+"/") || (strings.HasSuffix(na, "/") && strings.HasPrefix(nb, na)) {
		return true
	}
	return false
}

// WorkspaceBasename extracts the normalized slug-like final folder name of a path
// (e.g. "D:\\repos\\billing" -> "billing", "C:\\work\\My_App" -> "my-app").
func WorkspaceBasename(raw string) string {
	norm := NormalizeWorkspacePath(raw)
	if norm == "" {
		return ""
	}
	trimmed := strings.TrimRight(norm, "/")
	if trimmed == "" || (len(trimmed) == 2 && trimmed[1] == ':') {
		return ""
	}
	if idx := strings.LastIndexByte(trimmed, '/'); idx >= 0 {
		trimmed = trimmed[idx+1:]
	}
	return NormalizeAgentID(trimmed)
}

func tokenizeWords(s string) []string {
	low := strings.ToLower(s)
	return strings.FieldsFunc(low, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// ScoreRoomForWorkspace scores how strongly a room corresponds to callerWorkspace.
// Scores:
//   100: explicit room.Workspace exact path match
//    90: explicit room.Workspace parent/child match
//    80: active member workspace exact path match
//    70: active member workspace parent/child match
//    50: workspace folder basename matches non-default room slug
//    40: workspace folder basename (>=3 chars) matches a whole token in room title
func ScoreRoomForWorkspace(room Room, callerWorkspace string) (int, string) {
	cw := NormalizeWorkspacePath(callerWorkspace)
	if cw == "" {
		return 0, ""
	}

	if rw := NormalizeWorkspacePath(room.Workspace); rw != "" {
		if rw == cw {
			return 100, "explicit_workspace_exact"
		}
		if WorkspaceMatches(rw, cw) {
			return 90, "explicit_workspace_nested"
		}
	}

	bestMemberScore := 0
	bestMemberReason := ""
	for _, w := range room.Workspaces {
		nw := NormalizeWorkspacePath(w)
		if nw == "" {
			continue
		}
		if nw == cw {
			return 80, "member_workspace_exact"
		}
		if WorkspaceMatches(nw, cw) && bestMemberScore < 70 {
			bestMemberScore = 70
			bestMemberReason = "member_workspace_nested"
		}
	}
	if bestMemberScore > 0 {
		return bestMemberScore, bestMemberReason
	}

	base := WorkspaceBasename(callerWorkspace)
	if base != "" && base != "agent" {
		if room.Slug != DefaultRoomSlug && room.Slug == base {
			return 50, "slug_matches_folder"
		}
		if len(base) >= 3 {
			// Compare against tokenized room title words as well as slugified title.
			for _, tok := range tokenizeWords(room.Title) {
				if tok == base {
					return 40, "title_matches_folder"
				}
			}
			// Also match multi-word folder names like "agent-chat" against "AgentChat".
			compactBase := strings.ReplaceAll(base, "-", "")
			compactTitle := strings.Join(tokenizeWords(room.Title), "")
			if len(compactBase) >= 4 && strings.Contains(compactTitle, compactBase) {
				return 40, "title_matches_folder"
			}
		}
	}

	return 0, ""
}

// MatchRoomsForWorkspace ranks active (non-archived) rooms against callerWorkspace and
// identifies an unambiguous recommended room when possible.
func MatchRoomsForWorkspace(rooms []Room, callerWorkspace string) ListRoomsResult {
	res := ListRoomsResult{
		Rooms: rooms,
	}

	active := make([]Room, 0, len(rooms))
	for _, r := range rooms {
		if !r.Archived {
			active = append(active, r)
		}
	}

	if len(active) == 0 {
		return res
	}
	if len(active) == 1 && strings.TrimSpace(callerWorkspace) == "" {
		res.RecommendedRoom = active[0].Slug
		res.MatchReason = "only_active_room"
		return res
	}

	cw := strings.TrimSpace(callerWorkspace)
	if cw == "" {
		if len(active) > 1 {
			res.Ambiguous = true
		}
		return res
	}

	var (
		bestScore   int
		secondScore int
		bestMatch   RoomMatch
		matches     []RoomMatch
	)
	for _, r := range active {
		score, reason := ScoreRoomForWorkspace(r, cw)
		if score <= 0 {
			continue
		}
		m := RoomMatch{
			Slug:      r.Slug,
			Title:     r.Title,
			Workspace: r.Workspace,
			JoinCode:  r.JoinCode,
			Score:     score,
			Reason:    reason,
		}
		matches = append(matches, m)
		if score > bestScore {
			secondScore = bestScore
			bestScore = score
			bestMatch = m
		} else if score > secondScore {
			secondScore = score
		}
	}

	res.Matches = matches
	if bestScore > 0 && bestScore > secondScore {
		res.RecommendedRoom = bestMatch.Slug
		res.MatchReason = bestMatch.Reason
		res.Ambiguous = false
		return res
	}
	if len(active) == 1 {
		res.RecommendedRoom = active[0].Slug
		res.MatchReason = "only_active_room"
		res.Ambiguous = false
		return res
	}
	res.Ambiguous = true
	return res
}
