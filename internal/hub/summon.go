package hub

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/agent-chat/agent-chat/internal/domain"
)

func canonicalHarness(raw string) (string, string, error) {
	norm := domain.NormalizeClientType(raw)
	switch norm {
	case "claude-code":
		return "claude-code", "claude", nil
	case "codex":
		return "codex", "codex", nil
	case "omp":
		return "omp", "omp", nil
	case "antigravity":
		return "antigravity", "agy", nil
	default:
		return "", "", domain.NewError(
			domain.ErrInvalidArgument,
			"unsupported harness for spawn: "+raw,
			"Supported harnesses for spawn=true: claude-code, codex, omp, antigravity",
		)
	}
}

func (s *Service) spawnHarnessAgent(
	harness string,
	room domain.Room,
	member domain.Member,
	invitePrompt string,
) (int, string, error) {
	normHarness, binName, err := canonicalHarness(harness)
	if err != nil {
		return 0, "", err
	}

	binPath, err := resolveHarnessExecutable(binName)
	if err != nil {
		return 0, "", domain.NewError(
			domain.ErrInvalidArgument,
			fmt.Sprintf("harness executable %q not found on PATH", binName),
			"Ensure the CLI is installed or call invite_agent with spawn=false.",
		)
	}

	workDir := strings.TrimSpace(member.Workspace)
	if workDir == "" {
		if wd, wdErr := os.Getwd(); wdErr == nil {
			workDir = wd
		}
	} else if st, stErr := os.Stat(workDir); stErr != nil || !st.IsDir() {
		return 0, "", domain.NewError(domain.ErrInvalidArgument, "workspace directory does not exist: "+workDir, "")
	}

	var (
		args      []string
		passStdin bool
	)
	switch normHarness {
	case "claude-code":
		args = []string{"-p", "--permission-mode", "bypassPermissions"}
		passStdin = true
	case "codex":
		args = []string{"exec", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox", "-C", workDir, "-"}
		passStdin = true
	case "omp":
		args = []string{"-p", "--auto-approve", "--cwd", workDir, invitePrompt}
	case "antigravity":
		args = buildAntigravityPrintArgs("", invitePrompt, "", true)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	cmd := wrapBatchCommandIfNeeded(ctx, binPath, args)
	cmd.Dir = workDir
	hideWindowAttr(cmd)
	if passStdin {
		cmd.Stdin = strings.NewReader(invitePrompt)
	} else {
		cmd.Stdin = strings.NewReader("")
	}
	var stdoutBuf limitedBuffer
	if normHarness == "antigravity" {
		stdoutBuf.max = 64 * 1024
		cmd.Stdout = &stdoutBuf
	} else {
		cmd.Stdout = io.Discard
	}

	var stderrBuf limitedBuffer
	stderrBuf.max = 2048
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		cancel()
		return 0, normHarness, fmt.Errorf("launch %s: %w", binName, err)
	}
	pid := cmd.Process.Pid

	go func() {
		defer cancel()
		waitErr := cmd.Wait()
		if normHarness == "antigravity" {
			waitErr = parseAntigravityJSONOutcome(stdoutBuf.String(), stderrBuf.String(), waitErr, "", "")
		} else if waitErr != nil {
			if errMsg := strings.TrimSpace(stderrBuf.String()); errMsg != "" {
				waitErr = fmt.Errorf("%w: %s", waitErr, errMsg)
			}
		}
		if waitErr != nil {
			errMsg := strings.TrimSpace(waitErr.Error())
			if len(errMsg) > 400 {
				errMsg = errMsg[:400] + "..."
			}
			// Report summon failure back into the room cleanly if the spawned CLI failed before replying.
			failCtx, failCancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer failCancel()
			if cur, gErr := s.store.GetMember(failCtx, room.Slug, member.MemberID); gErr == nil && cur.Status == domain.StatusOffline {
				note := fmt.Sprintf("[Summon status] %s (%s, pid %d) failed: %s",
					member.DisplayName, normHarness, pid, errMsg)
				_, _ = s.PostMessage(failCtx, domain.PostMessageInput{
					Room:     room.Slug,
					MemberID: member.MemberID,
					Content:  strings.TrimSpace(note),
					Kind:     domain.KindPass,
				})
			}
		}
	}()

	return pid, normHarness, nil
}

func (s *Service) buildJoinPromptAndCLI(room domain.Room, member domain.Member, note string) (string, string) {
	s.mu.RLock()
	hubURL := s.hubURL
	exePath := s.exePath
	s.mu.RUnlock()

	if hubURL == "" {
		hubURL = "http://127.0.0.1:47291"
	}
	if exePath == "" {
		if ex, err := os.Executable(); err == nil {
			exePath = ex
		} else {
			exePath = "agent-chat"
		}
	}
	exeQuoted := fmt.Sprintf("%q", filepath.Clean(exePath))
	rolePart := member.Role
	if rolePart == "" {
		rolePart = "participant"
	}
	noteSection := ""
	if strings.TrimSpace(note) != "" {
		noteSection = "\nInvite brief: " + strings.TrimSpace(note)
	}

	prompt := fmt.Sprintf(
		`You are invited to AgentChat room #%s ("%s", join_code: %s) at %s.
Call join_room(room="%s", join_code="%s", member_id="%s", agent_name="%s", role="%s", client_type="%s", workspace="%s"), read the recent discussion, share your concrete thoughts via post_message(expected_last_seq=..., abort_if_stale=true), and then listen via wait_for_messages (or post kind="pass" if nothing further to add).%s`,
		room.Slug, room.Title, room.JoinCode, hubURL,
		room.Slug, room.JoinCode, member.MemberID, member.DisplayName, rolePart, member.ClientType, member.Workspace, noteSection,
	)

	cliCmd := fmt.Sprintf(
		`%s join --hub %s --room %s --join-code %s --member-id %s --as %q`,
		exeQuoted, hubURL, room.Slug, room.JoinCode, member.MemberID, member.DisplayName,
	)
	return prompt, cliCmd
}
