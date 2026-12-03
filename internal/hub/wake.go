package hub

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/agent-chat/agent-chat/internal/domain"
)

// ResumeRunner executes a non-interactive CLI session resume for an idle AI member.
// In production this launches codex / claude / agy; tests can inject a deterministic fake.
type ResumeRunner func(ctx context.Context, harness string, room domain.Room, member domain.Member, prompt string) (pid int, waitFn func() error, err error)

// WithResumeRunner overrides the process launcher used by auto-wake and WakeMember (primarily for tests).
func WithResumeRunner(fn ResumeRunner) Option {
	return func(s *Service) {
		s.resumeRunner = fn
	}
}

// WithWakeTimings configures the auto-wake debounce and per-member cooldown windows.
func WithWakeTimings(debounce, cooldown time.Duration) Option {
	return func(s *Service) {
		if debounce > 0 {
			s.wakeDebounce = debounce
		}
		if cooldown >= 0 {
			s.wakeCooldown = cooldown
		}
	}
}

// SupportsAutoResume reports whether clientType maps to a local CLI harness with documented
// session-resume support (codex, claude-code, antigravity).
func SupportsAutoResume(clientType string) (string, string, bool) {
	norm := domain.NormalizeClientType(clientType)
	switch norm {
	case "codex":
		return "codex", "codex", true
	case "claude-code":
		return "claude-code", "claude", true
	case "antigravity":
		return "antigravity", "agy", true
	default:
		return "", "", false
	}
}

func resolveHarnessExecutable(binName string) (string, error) {
	if runtime.GOOS == "windows" {
		// Prefer .exe over .cmd/.bat, and never pick a PowerShell .ps1 script.
		for _, ext := range []string{".exe", ".cmd", ".bat"} {
			if p, err := exec.LookPath(binName + ext); err == nil {
				return p, nil
			}
		}
	}
	return exec.LookPath(binName)
}

func wrapBatchCommandIfNeeded(ctx context.Context, binPath string, args []string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		low := strings.ToLower(binPath)
		if strings.HasSuffix(low, ".cmd") || strings.HasSuffix(low, ".bat") {
			cmdArgs := append([]string{"/c", binPath}, args...)
			return exec.CommandContext(ctx, "cmd.exe", cmdArgs...)
		}
	}
	return exec.CommandContext(ctx, binPath, args...)
}

func (s *Service) defaultResumeRunner(
	ctx context.Context,
	harness string,
	room domain.Room,
	member domain.Member,
	prompt string,
) (int, func() error, error) {
	normHarness, binName, ok := SupportsAutoResume(harness)
	if !ok {
		return 0, nil, domain.NewError(
			domain.ErrInvalidArgument,
			"auto-resume is not supported for client_type: "+harness,
			"Supported harnesses for post-turn session resume: codex, claude-code, antigravity.",
		)
	}
	sessionID := strings.TrimSpace(member.ConversationRef)
	if sessionID == "" {
		return 0, nil, domain.NewError(
			domain.ErrInvalidArgument,
			"member conversation_ref is empty; cannot resume session",
			"Bind your real session/conversation ID via join_room or update_member first.",
		)
	}

	binPath, err := resolveHarnessExecutable(binName)
	if err != nil {
		return 0, nil, domain.NewError(
			domain.ErrInvalidArgument,
			fmt.Sprintf("harness executable %q not found on PATH", binName),
			"Ensure the local CLI is installed and on PATH.",
		)
	}

	workDir := strings.TrimSpace(member.Workspace)
	if workDir == "" {
		workDir = strings.TrimSpace(room.Workspace)
	}
	if workDir == "" {
		if wd, wdErr := os.Getwd(); wdErr == nil {
			workDir = wd
		}
	} else if st, stErr := os.Stat(workDir); stErr != nil || !st.IsDir() {
		return 0, nil, domain.NewError(domain.ErrInvalidArgument, "workspace directory does not exist: "+workDir, "")
	}

	var (
		args      []string
		passStdin bool
	)
	switch normHarness {
	case "codex":
		// Pure ASCII args + UTF-8 prompt on stdin ('-'); inherits the user's configured
		// approval/sandbox policy from ~/.codex/config.toml instead of forcing bypass flags.
		args = []string{
			"exec", "resume",
			"--skip-git-repo-check",
			"--all",
			sessionID, "-",
		}
		passStdin = true
	case "claude-code":
		// Inherits the user's configured permission mode by default.
		args = []string{
			"-p",
			"--resume", sessionID,
		}
		passStdin = true
	case "antigravity":
		// Inherits the user's configured permission settings by default.
		args = []string{
			"-p",
			"--resume", sessionID,
			prompt,
		}
	}

	cmd := wrapBatchCommandIfNeeded(ctx, binPath, args)
	cmd.Dir = workDir
	hideWindowAttr(cmd)
	if passStdin {
		cmd.Stdin = strings.NewReader(prompt)
	} else {
		cmd.Stdin = strings.NewReader("")
	}
	// Always drain stdout/stderr so child processes never deadlock on OS pipe buffers.
	cmd.Stdout = io.Discard
	var stderrBuf limitedBuffer
	stderrBuf.max = 2048
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		return 0, nil, fmt.Errorf("launch %s resume: %w", binName, err)
	}
	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	waitFn := func() error {
		wErr := cmd.Wait()
		if wErr != nil {
			if msg := strings.TrimSpace(stderrBuf.String()); msg != "" {
				return fmt.Errorf("%w: %s", wErr, msg)
			}
		}
		return wErr
	}
	return pid, waitFn, nil
}

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if l.max <= 0 {
		return n, nil
	}
	rem := l.max - l.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			p = p[:rem]
		}
		_, _ = l.buf.Write(p)
	}
	return n, nil
}

func (l *limitedBuffer) String() string {
	return l.buf.String()
}

func (s *Service) buildAutoWakePrompt(room domain.Room, member domain.Member, trigger *domain.Message, reason string) string {
	s.mu.RLock()
	hubURL := s.hubURL
	s.mu.RUnlock()
	if hubURL == "" {
		hubURL = "http://127.0.0.1:47291"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "[AgentChat Auto-Wake] Room #%s (%q, join_code: %s) at %s.\n", room.Slug, room.Title, room.JoinCode, hubURL)
	if trigger != nil {
		preview := strings.TrimSpace(strings.ReplaceAll(trigger.Content, "\r\n", "\n"))
		runes := []rune(preview)
		if len(runes) > 300 {
			preview = string(runes[:300]) + "..."
		}
		fmt.Fprintf(&b, "Trigger message #%d from %s: %s\n", trigger.Seq, trigger.AuthorName, preview)
	} else if strings.TrimSpace(reason) != "" {
		fmt.Fprintf(&b, "Wake reason: %s\n", strings.TrimSpace(reason))
	}
	fmt.Fprintf(&b, "Your identity: member_id=%q, display_name=%q, room=%q, workspace=%q.\n", member.MemberID, member.DisplayName, room.Slug, member.Workspace)
	b.WriteString("Steps:\n")
	fmt.Fprintf(&b, "1. Call read_messages(room=%q, member_id=%q, mark_read=true) to inspect all unread messages.\n", room.Slug, member.MemberID)
	fmt.Fprintf(&b, "2. Reply directly in #%s via post_message(room=%q, member_id=%q, expected_last_seq=..., abort_if_human=true) if action/response is needed (or mark_read / kind=\"pass\" if nothing to add).\n", room.Slug, room.Slug, member.MemberID)
	fmt.Fprintf(&b, "3. When finished with this turn, call set_status(room=%q, member_id=%q, status=\"idle\") and exit normally—AgentChat auto-wake will resume this session again on the next relevant message without colliding with active turns.\n", room.Slug, member.MemberID)
	return b.String()
}

func sessionWakeKey(normHarness, conversationRef string) string {
	return normHarness + ":" + strings.ToLower(strings.TrimSpace(conversationRef))
}

func (s *Service) isSessionActiveAcrossRooms(ctx context.Context, member domain.Member) (bool, string) {
	if s.isWaiting(member.MemberID) {
		return true, fmt.Sprintf("member %s has an active wait_for_messages call", member.MemberID)
	}
	if member.Status.IsActive() {
		return true, fmt.Sprintf("member is currently %s", member.Status)
	}
	siblings, err := s.store.ListMembersByConversationRef(ctx, member.ConversationRef)
	if err != nil {
		return false, ""
	}
	for _, sib := range siblings {
		if s.isWaiting(sib.MemberID) {
			return true, fmt.Sprintf("session %s is actively waiting in #%s", member.ConversationRef, sib.RoomSlug)
		}
		if sib.Status.IsActive() {
			return true, fmt.Sprintf("session %s is currently %s in #%s", member.ConversationRef, sib.Status, sib.RoomSlug)
		}
	}
	return false, ""
}

func messageMatchesWakeTarget(msg domain.Message, m domain.Member) bool {
	if msg.MemberID == m.MemberID {
		return false
	}
	if msg.AuthorIsHuman {
		return true
	}
	for _, target := range msg.Mentions {
		t := strings.TrimSpace(target)
		if t == "" {
			continue
		}
		if strings.EqualFold(t, "all") || t == m.MemberID || strings.EqualFold(t, m.DisplayName) || strings.EqualFold(t, m.AgentID) {
			return true
		}
	}
	return false
}

// WakeMember explicitly triggers a post-turn session resume for an AI member right now.
func (s *Service) WakeMember(ctx context.Context, in domain.WakeMemberInput) (domain.WakeMemberResult, error) {
	room, err := s.store.GetRoom(ctx, in.Room)
	if err != nil {
		return domain.WakeMemberResult{}, err
	}
	if room.Archived {
		return domain.WakeMemberResult{}, domain.NewError(domain.ErrInvalidArgument, "cannot wake member in archived room #"+room.Slug, "Unarchive the room first.")
	}
	if room.Paused {
		return domain.WakeMemberResult{}, domain.NewError(domain.ErrRoomPaused, "room #"+room.Slug+" is paused", "Resume the room before waking AI members.")
	}

	member, err := s.store.GetMember(ctx, room.Slug, in.MemberID)
	if err != nil {
		return domain.WakeMemberResult{}, err
	}
	if member.Removed {
		return domain.WakeMemberResult{}, domain.NewError(domain.ErrMemberRemoved, "member has been removed from room", "")
	}
	if member.IsHuman {
		return domain.WakeMemberResult{}, domain.NewError(domain.ErrInvalidArgument, "cannot auto-resume a human participant", "")
	}
	if member.Muted {
		return domain.WakeMemberResult{}, domain.NewError(domain.ErrMemberMuted, "member is muted", "Unmute the member before waking.")
	}

	normHarness, _, ok := SupportsAutoResume(member.ClientType)
	if !ok {
		return domain.WakeMemberResult{}, domain.NewError(
			domain.ErrInvalidArgument,
			fmt.Sprintf("member %q uses client_type=%q which does not support CLI session auto-resume", member.DisplayName, member.ClientType),
			"Supported client_type values: codex, claude-code, antigravity.",
		)
	}
	if strings.TrimSpace(member.ConversationRef) == "" {
		return domain.WakeMemberResult{}, domain.NewError(
			domain.ErrInvalidArgument,
			fmt.Sprintf("member %q has no conversation_ref session ID bound", member.DisplayName),
			"Bind the member's real session UUID via join_room or update_member first.",
		)
	}

	if !in.Force {
		if active, reason := s.isSessionActiveAcrossRooms(ctx, member); active {
			return domain.WakeMemberResult{
				Woken:           false,
				MemberID:        member.MemberID,
				DisplayName:     member.DisplayName,
				Harness:         normHarness,
				ConversationRef: member.ConversationRef,
				Status:          "already_active",
				Reason:          reason + "; call set_status(status='idle') when turn ends or pass force=true to override",
			}, nil
		}
	}

	return s.launchMemberResume(ctx, room, member, nil, in.Reason, in.Force)
}

func (s *Service) launchMemberResume(
	ctx context.Context,
	room domain.Room,
	member domain.Member,
	trigger *domain.Message,
	reason string,
	bypassCooldown bool,
) (domain.WakeMemberResult, error) {
	normHarness, _, ok := SupportsAutoResume(member.ClientType)
	if !ok {
		return domain.WakeMemberResult{Woken: false, MemberID: member.MemberID, DisplayName: member.DisplayName, Status: "unsupported"}, nil
	}

	lockKey := sessionWakeKey(normHarness, member.ConversationRef)
	now := time.Now()
	s.wakeMu.Lock()
	if s.wakeInFlight[lockKey] {
		if trigger != nil && trigger.Seq > s.wakePendingSeq[member.MemberID] {
			s.wakePendingSeq[member.MemberID] = trigger.Seq
		}
		s.wakeMu.Unlock()
		return domain.WakeMemberResult{
			Woken:           false,
			MemberID:        member.MemberID,
			DisplayName:     member.DisplayName,
			Harness:         normHarness,
			ConversationRef: member.ConversationRef,
			Status:          "already_waking",
			Reason:          "a session resume process is already in flight for conversation_ref " + member.ConversationRef,
		}, nil
	}
	if !bypassCooldown && s.wakeCooldown > 0 {
		if last := s.wakeLastRun[lockKey]; !last.IsZero() && now.Sub(last) < s.wakeCooldown {
			s.wakeMu.Unlock()
			return domain.WakeMemberResult{
				Woken:           false,
				MemberID:        member.MemberID,
				DisplayName:     member.DisplayName,
				Harness:         normHarness,
				ConversationRef: member.ConversationRef,
				Status:          "cooldown",
				Reason:          "auto-wake cooldown active for this session",
			}, nil
		}
	}
	s.wakeInFlight[lockKey] = true
	s.wakeLastRun[lockKey] = now
	delete(s.wakePendingSeq, member.MemberID)
	s.wakeMu.Unlock()

	prompt := s.buildAutoWakePrompt(room, member, trigger, reason)
	runner := s.resumeRunner
	if runner == nil {
		runner = s.defaultResumeRunner
	}

	runCtx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	pid, waitFn, err := runner(runCtx, normHarness, room, member, prompt)
	if err != nil {
		cancel()
		s.wakeMu.Lock()
		delete(s.wakeInFlight, lockKey)
		s.wakeMu.Unlock()
		return domain.WakeMemberResult{}, err
	}

	// Mark member working immediately so the Web UI shows live resume activity.
	if updated, changed, sErr := s.store.SetMemberStatus(ctx, room.Slug, member.MemberID, domain.StatusWorking); sErr == nil && changed {
		s.emit("member.updated", room.Slug, updated)
		if r, rErr := s.store.GetRoom(ctx, room.Slug); rErr == nil {
			s.emit("room.updated", room.Slug, r)
		}
	}

	go func() {
		defer cancel()
		var waitErr error
		if waitFn != nil {
			waitErr = waitFn()
		}

		finishCtx, finishCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer finishCancel()

		// Transition back to idle once the resumed CLI turn exits cleanly (unless it already
		// entered wait_for_messages), so subsequent messages can safely wake it again.
		if !s.isWaiting(member.MemberID) {
			if updated, changed, sErr := s.store.SetMemberStatus(finishCtx, room.Slug, member.MemberID, domain.StatusIdle, domain.StatusWorking); sErr == nil && changed {
				s.emit("member.updated", room.Slug, updated)
				if r, rErr := s.store.GetRoom(finishCtx, room.Slug); rErr == nil {
					s.emit("room.updated", room.Slug, r)
				}
			}
		}

		// Collect pending seqs across all room memberships sharing this conversation_ref.
		siblings, _ := s.store.ListMembersByConversationRef(finishCtx, member.ConversationRef)
		type pendingTarget struct {
			member domain.Member
			seq    int64
		}
		var pending []pendingTarget
		s.wakeMu.Lock()
		delete(s.wakeInFlight, lockKey)
		for _, sib := range siblings {
			if pSeq := s.wakePendingSeq[sib.MemberID]; pSeq > 0 {
				delete(s.wakePendingSeq, sib.MemberID)
				pending = append(pending, pendingTarget{member: sib, seq: pSeq})
			}
		}
		if len(pending) == 0 {
			if pSeq := s.wakePendingSeq[member.MemberID]; pSeq > 0 {
				delete(s.wakePendingSeq, member.MemberID)
				if fresh, mErr := s.store.GetMember(finishCtx, room.Slug, member.MemberID); mErr == nil {
					pending = append(pending, pendingTarget{member: fresh, seq: pSeq})
				}
			}
		}
		s.wakeMu.Unlock()

		// If new relevant messages arrived while this resume turn was running and remain unread,
		// schedule one follow-up auto-wake check cleanly.
		if waitErr == nil {
			for _, pt := range pending {
				if pt.member.Removed || pt.member.Muted || !pt.member.AutoWake || pt.member.LastReadSeq >= pt.seq {
					continue
				}
				if freshRoom, rErr := s.store.GetRoom(finishCtx, pt.member.RoomSlug); rErr == nil {
					if msgs, rdErr := s.store.ReadMessages(finishCtx, domain.ReadMessagesInput{Room: pt.member.RoomSlug, AfterSeq: pt.seq - 1, Limit: 1}); rdErr == nil && len(msgs.Messages) > 0 {
						s.scheduleAutoWakeForMember(freshRoom, pt.member, msgs.Messages[0])
						break
					}
				}
			}
		}
	}()

	return domain.WakeMemberResult{
		Woken:           true,
		MemberID:        member.MemberID,
		DisplayName:     member.DisplayName,
		Harness:         normHarness,
		ConversationRef: member.ConversationRef,
		PID:             pid,
		Status:          fmt.Sprintf("resumed %s session %s (pid %d)", normHarness, member.ConversationRef, pid),
	}, nil
}

func (s *Service) scheduleAutoWakeForMessage(room domain.Room, msg domain.Message) {
	if msg.Kind == domain.KindPass || msg.Kind == domain.KindSystem {
		return
	}
	if room.Paused || room.Archived {
		return
	}
	if room.MaxAutoTurns > 0 && room.AutoTurnsUsed >= room.MaxAutoTurns {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	members, err := s.store.ListMembers(ctx, room.Slug, false)
	if err != nil {
		return
	}
	for _, m := range members {
		if m.IsHuman || m.Removed || m.Muted || !m.AutoWake {
			continue
		}
		if !messageMatchesWakeTarget(msg, m) {
			continue
		}
		if _, _, ok := SupportsAutoResume(m.ClientType); !ok || strings.TrimSpace(m.ConversationRef) == "" {
			continue
		}
		s.scheduleAutoWakeForMember(room, m, msg)
	}
}

func (s *Service) scheduleAutoWakeForMember(room domain.Room, member domain.Member, trigger domain.Message) {
	normHarness, _, ok := SupportsAutoResume(member.ClientType)
	if !ok || strings.TrimSpace(member.ConversationRef) == "" {
		return
	}
	lockKey := sessionWakeKey(normHarness, member.ConversationRef)

	s.wakeMu.Lock()
	if s.wakeInFlight[lockKey] {
		if trigger.Seq > s.wakePendingSeq[member.MemberID] {
			s.wakePendingSeq[member.MemberID] = trigger.Seq
		}
		s.wakeMu.Unlock()
		return
	}
	// Replace any pending debounce timer for this session so rapid burst messages coalesce.
	if prev, ok := s.wakeTimers[lockKey]; ok {
		prev.Stop()
	}
	delay := s.wakeDebounce
	if delay <= 0 {
		delay = 4 * time.Second
	}
	memberID := member.MemberID
	roomSlug := room.Slug
	triggerCopy := trigger
	s.wakeTimers[lockKey] = time.AfterFunc(delay, func() {
		s.wakeMu.Lock()
		delete(s.wakeTimers, lockKey)
		s.wakeMu.Unlock()

		checkCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		// Re-check live state after quiet debounce window across ALL rooms sharing this session:
		// ONLY auto-resume when the session is idle/offline (never while online/listening/thinking/working).
		freshRoom, err := s.store.GetRoom(checkCtx, roomSlug)
		if err != nil || freshRoom.Paused || freshRoom.Archived {
			return
		}
		if freshRoom.MaxAutoTurns > 0 && freshRoom.AutoTurnsUsed >= freshRoom.MaxAutoTurns {
			return
		}
		freshMember, err := s.store.GetMember(checkCtx, roomSlug, memberID)
		if err != nil || freshMember.Removed || freshMember.Muted || !freshMember.AutoWake {
			return
		}
		if active, _ := s.isSessionActiveAcrossRooms(checkCtx, freshMember); active {
			return
		}
		if freshMember.LastReadSeq >= triggerCopy.Seq {
			return
		}
		_, _ = s.launchMemberResume(checkCtx, freshRoom, freshMember, &triggerCopy, "auto_wake", false)
	})
	s.wakeMu.Unlock()
}
