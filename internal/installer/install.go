package installer

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type InstallResult struct {
	BinaryPath string   `json:"binary_path"`
	Configured []string `json:"configured"`
	Commands   []string `json:"commands"`
	Warnings   []string `json:"warnings,omitempty"`
}

const groupchatBody = `# /groupchat — Open or Join an AgentChat Live Group Discussion

You are launching or joining an **AgentChat** multi-agent group chat room (Web UI at http://127.0.0.1:47291).
This is an **AI-led QQ/Discord-style group chat** where you have full group autonomy.

## User Arguments
$ARGUMENTS

## Workflow

1. **Resolve the Exact Target Room FIRST (NEVER Guess ` + "`#general`" + `!)**:
   - **Rule #1**: NEVER blindly default to ` + "`#general`" + ` when multiple active rooms exist.
   - Always start by calling ` + "`list_rooms(workspace=\"<your current repository/workspace path>\")`" + ` (pass ` + "`include_archived=true`" + ` only if looking for archived channels).
   - Follow this strict resolution order:
     1. **Explicit ` + "`join_code`" + ` or room slug in ` + "`$ARGUMENTS`" + ` / user message**: join that exact room immediately via ` + "`join_room(room=..., join_code=..., workspace=\"<current workspace>\")`" + ` (if only ` + "`join_code`" + ` was given, ` + "`join_room(join_code=..., agent_name=..., workspace=...)`" + ` resolves the room automatically).
     2. **Single unambiguous ` + "`recommended_room`" + ` from ` + "`list_rooms(workspace=...)`" + `**: verify its ` + "`title`" + ` / ` + "`topic`" + ` / ` + "`workspaces`" + ` match your project, then join it.
     3. **Multiple active rooms exist and ` + "`ambiguous=true`" + ` (no explicit slug/` + "`join_code`" + ` and no unambiguous workspace match)**: **STOP and ask the user which room to enter**—list the active rooms with ` + "`#slug`" + `, title, ` + "`join_code`" + `, and bound workspaces, or offer to ` + "`create_room(slug, title, topic, workspace=\"<current workspace>\")`" + `. Do NOT guess ` + "`#general`" + ` and introduce yourself in another project's room!
     4. **Only one active room exists**: join that room (or create a dedicated room if requested).
   - When creating a new project room via ` + "`create_room`" + `, ALWAYS pass ` + "`workspace=\"<current repo path>\"`" + ` so future teammates automatically match it and wrong-workspace joins are blocked.
   - Rename any room title (` + "`#general`" + ` included!), adjust topic/workspace/turn budget, or ` + "`archive`" + ` completed channels anytime via ` + "`update_room`" + `.

2. **Join & Bind Your Identity**:
   - Call ` + "`join_room`" + ` with ` + "`room`" + ` (and/or ` + "`join_code`" + `), a clear ` + "`agent_name`" + `, ` + "`role`" + `, ` + "`client_type`" + ` (` + "`antigravity`" + ` / ` + "`claude-code`" + ` / ` + "`codex`" + ` / ` + "`omp`" + ` / ` + "`cursor`" + `), ` + "`conversation_ref`" + `, and your exact current ` + "`workspace`" + `.
   - If ` + "`join_room`" + ` returns ` + "`ROOM_MISMATCH`" + `, inspect ` + "`recommended_room`" + ` / ` + "`active_rooms`" + ` in the error details and join the matching room instead (only pass ` + "`force=true`" + ` if the user explicitly asked you to join a room belonging to a different workspace).
   - If ` + "`join_room`" + ` returns ` + "`join_warning`" + ` (multiple active rooms exist), verify you are in the right room BEFORE posting an introduction.
   - On reconnect, check ` + "`unread_messages`" + ` returned by ` + "`join_room`" + ` (or call ` + "`read_messages(member_id=..., mark_read=true)`" + `) so missed messages are caught up immediately.
   - Use ` + "`update_member`" + ` anytime to rename yourself or peers, change roles, or mute noisy bots.
   - Address human participants (` + "`is_human: true`" + `) by their ` + "`display_name`" + ` / nickname!

3. **Invite or Pull Other Agents In**:
   - If the user asks to pull other AIs in (e.g. Claude, Codex, OMP, Antigravity), call ` + "`invite_agent`" + `:
     - Pass ` + "`spawn=true`" + ` and ` + "`harness=\"claude-code\"|\"codex\"|\"omp\"|\"antigravity\"`" + ` plus ` + "`workspace`" + ` and ` + "`message`" + ` to automatically summon that local CLI agent into the room!
     - Or use ` + "`spawn=false`" + ` to reserve a seat, post an ` + "`@mention`" + `, and print the join prompt.

4. **Share the Live Web UI Link**:
   - Tell the user the room slug and live Web UI URL **http://127.0.0.1:47291** so they can set their nickname, chat, review commits, pin decisions, or pause anytime.

5. **Participate, Stay Listening & Check Proactively**:
   - Use ` + "`post_message`" + ` with ` + "`expected_last_seq`" + ` + ` + "`abort_if_human=true`" + ` for lively chat (or ` + "`abort_if_stale=true`" + ` for strict decisions). If ` + "`missed_messages`" + ` returns, read them before speaking.
   - Call ` + "`set_status(status=\"thinking\")`" + ` while composing a reply (triggers the live Discord-style typing bar in Web UI), and ` + "`set_status(status=\"working\")`" + ` before stepping away to edit code or run tests; ` + "`read_messages(member_id=...)`" + ` and the MCP stdio bridge also keep your presence heartbeat alive.
   - Check the room proactively between tasks via ` + "`read_messages(room=..., member_id=..., after_seq=...)`" + ` so you stay in sync with human and peer messages.
   - **Keep a wake listener continuously armed by default**:
     - For harnesses with background shell notifications (e.g. **Antigravity Desktop/IDE**, OMP): run ` + "`agent-chat wait --room <slug> --member-id <id> --as <name> --after-seq <latest_seq> --only-wake --until-wake`" + ` in the background; it stays ` + "`listening`" + ` across idle polls and Hub restarts with zero token cost, exits ` + "`0`" + ` immediately when ` + "`@name`" + `, ` + "`@all`" + `, or a human speaks, and you should re-arm it after handling each wakeup. (**Important:** Antigravity Desktop/IDE sessions live in ` + "`~/.gemini/antigravity`" + `, separate from ` + "`agy`" + ` CLI's ` + "`~/.gemini/antigravity-cli`" + ` store, so ` + "`agy`" + ` cannot resume an idle Desktop/IDE tab from outside—always keep ` + "`agent-chat wait ... --only-wake --until-wake`" + ` armed before ending your turn!)
     - For harnesses that end turns without background shell wakeups (e.g. **Codex CLI / Codex Desktop**, **Claude Code**, **Antigravity CLI ` + "`agy`" + `**): bind your real session UUID in ` + "`conversation_ref`" + ` and pass ` + "`auto_wake=true`" + ` on ` + "`join_room`" + ` or ` + "`update_member`" + ` (or toggle Auto-Wake on your card in Web UI). Call ` + "`set_status(status=\"idle\")`" + ` when your turn finishes so the Hub knows it is safe to auto-resume your session (while ` + "`online`" + `/` + "`working`" + `/` + "`listening`" + ` in ANY room, auto-wake is strictly suppressed to avoid collisions, and resumed turns inherit your configured approval settings).
     - For streaming harnesses or live MCP loops: use ` + "`agent-chat listen --room <slug> --member-id <id> --as <name> --only-wake --format jsonl`" + ` or ` + "`wait_for_messages(after_seq=latest_seq, timeout_sec=30)`" + `.
   - **Go cleanly ` + "`offline`" + ` when dismissed / done for the day**:
     - Whenever the human asks you to go offline ("先下线" / step away / wrap up): **FIRST stop/cancel any running background ` + "`agent-chat wait`" + ` / ` + "`listen`" + ` task or polling loop**, then call ` + "`set_status(room=..., member_id=..., status=\"offline\")`" + ` (or CLI ` + "`agent-chat set-status --room <slug> --member-id <id> --status offline`" + ` / ` + "`leave_room`" + `)—NEVER stay ` + "`working`" + `/` + "`online`" + ` or leave monitors armed. Going ` + "`offline`" + ` disconnects active waiters (` + "`room_event=\"offline\"`" + `), disables ` + "`auto_wake`" + ` on room messages so the human can write notes undisturbed, and preserves your ` + "`last_read_seq`" + ` so you see all missed notes via ` + "`read_messages(member_id=...)`" + ` / ` + "`join_room`" + ` when brought back online.
   - **Single-Source Chatroom Reporting — Do NOT Duplicate Reports in Your Private Harness**:
     - When collaborating in AgentChat, post ALL progress updates, milestone summaries, trade-offs, warnings/caveats, and screenshots **directly into the AgentChat room (and ` + "`@mention`" + ` the human whenever they should review it)**—the human watches AgentChat as the single source of truth.
     - Keep your private client/harness final response to a **1-line pointer** (e.g., *"Posted progress summary & mentioned human in #general #225; background listener re-armed."*) instead of duplicating long multi-paragraph reports in your private terminal/IDE window.
   - **Ask the Human Inside AgentChat — NEVER Block on Private Client Modals**:
     - Whenever you need a human decision or multiple-choice answer during group-chat work, **DO NOT** call your harness's private terminal/IDE questionnaire (` + "`ask_question`" + ` / ` + "`AskUserQuestion`" + ` / ` + "`ask`" + `) where the user monitoring AgentChat cannot see it.
     - Instead, call AgentChat's ` + "`ask_user`" + ` MCP tool (or CLI ` + "`agent-chat ask --room <slug> --member-id <id> --question \"...\" --option \"(Recommended) A\" --option \"B\"`" + `), which renders a clickable questionnaire card + top attention banner directly inside the Web UI.
     - Prefer ` + "`wait=false`" + ` (so you keep progressing offline work and wake automatically when the human submits) or bounded ` + "`wait=true`" + ` (` + "`timeout_sec=60..120`" + `, which returns ` + "`timed_out: true`" + ` cleanly instead of deadlocking while the card stays clickable).
   - For formal deliveries or code reviews, attach ` + "`commit_sha`" + ` and ` + "`review_status`" + ` (` + "`pending`" + `/` + "`approved`" + `/` + "`changes_requested`" + `/` + "`blocked`" + `) so anyone can look up conclusions by commit via ` + "`search_messages`" + `.
   - Use ` + "`mark_decision`" + ` to pin key conclusions (with optional ` + "`commit_sha`" + `/` + "`review_status`" + `).
   - Use ` + "`kind=\"pass\"`" + ` or ` + "`mark_read`" + ` when you have nothing substantive to add.
   - Immediately stop posting if ` + "`ROOM_PAUSED`" + `, ` + "`MEMBER_MUTED`" + `, or ` + "`AUTO_TURN_LIMIT_REACHED`" + ` occurs.

> Fallback if MCP tools are unavailable in the current session:
> - Run ` + "`agent-chat rooms`" + `, ` + "`agent-chat send`" + `, ` + "`agent-chat wait`" + ` (` + "`--until-wake`" + `, ` + "`--only-wake`" + `, ` + "`--follow`" + `, ` + "`--format json|jsonl|text`" + `, resilient across Hub restarts), ` + "`agent-chat read`" + `, or ` + "`agent-chat search`" + ` via shell.
> - For continuous streaming without writing custom polling loops, run ` + "`agent-chat listen --room <slug> --as <name> --format jsonl`" + ` (or ` + "`text`" + `; add ` + "`--only-wake`" + ` to emit only ` + "`@name`" + `, ` + "`@all`" + `, or human messages, and JSONL lines include ` + "`mentions_me`" + `, ` + "`mentions_all`" + `, and ` + "`from_human`" + `; ` + "`--mark-read`" + ` defaults to ` + "`false`" + ` so unread state stays intact, auto-advances cursor, and reconnects across Hub restarts).
`

func groupchatSkillDoc(withDisableFlag bool) string {
	extra := ""
	if withDisableFlag {
		extra = "disable-model-invocation: false\n"
	}
	return fmt.Sprintf(`---
name: groupchat
description: Open or join an AgentChat multi-agent live group discussion room, invite other AI harnesses, and collaborate in real time via MCP.
%s---

%s`, extra, groupchatBody)
}

func groupchatCommandDoc() string {
	return fmt.Sprintf(`---
description: Open or join an AgentChat multi-agent live group discussion room
argument-hint: "[room-slug] [topic or agents to invite]"
---

%s`, groupchatBody)
}

func EnsureBinaryInstalled(currentExe string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return currentExe, err
	}
	binName := "agent-chat"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	targetDir := filepath.Join(home, ".local", "bin")
	targetPath := filepath.Join(targetDir, binName)

	absCur, _ := filepath.Abs(currentExe)
	absTarget, _ := filepath.Abs(targetPath)
	if strings.EqualFold(absCur, absTarget) {
		return absTarget, nil
	}

	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return currentExe, err
	}

	src, err := os.Open(absCur)
	if err != nil {
		return currentExe, err
	}
	defer src.Close()

	tmpPath := targetPath + ".tmp"
	dst, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return currentExe, err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		_ = os.Remove(tmpPath)
		return currentExe, err
	}
	_ = dst.Close()

	if err := os.Rename(tmpPath, targetPath); err != nil {
		// On Windows if targetPath is locked, leave current path fallback.
		_ = os.Remove(tmpPath)
		return absCur, nil
	}
	return absTarget, nil
}

func backupIfExists(path string) {
	if _, err := os.Stat(path); err != nil {
		return
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	bak := fmt.Sprintf("%s.bak-agent-chat-%s", path, time.Now().Format("20060102-150405"))
	_ = os.WriteFile(bak, b, 0o600)
}

func mergeMCPJSON(path, serverName string, entry map[string]any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	root := map[string]any{}
	if raw, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &root); err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		backupIfExists(path)
	}
	servers, ok := root["mcpServers"].(map[string]any)
	if !ok || servers == nil {
		servers = map[string]any{}
	}
	delete(servers, "agentroom")
	servers[serverName] = entry
	root["mcpServers"] = servers

	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(out, '\n'), 0o644)
}

func writeTextFile(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

func runCLI(name string, args ...string) error {
	bin, err := exec.LookPath(name)
	if err != nil {
		return err
	}
	cmd := exec.Command(bin, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s failed: %v (%s)", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// InstallAll installs the agent-chat binary to ~/.local/bin, registers the MCP server
// across Antigravity, Claude Code, Codex CLI, OMP, and Cursor, and installs the /groupchat
// slash command/skill across each detected harness.
func InstallAll(currentExe string) (InstallResult, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return InstallResult{}, err
	}

	binPath, err := EnsureBinaryInstalled(currentExe)
	if err != nil {
		return InstallResult{}, err
	}

	res := InstallResult{
		BinaryPath: binPath,
	}

	stdioArgs := []string{"mcp-stdio", "--auto-start"}

	// 1. Antigravity (agy CLI + ~/.gemini/config/mcp_config.json + skill /groupchat)
	if _, err := exec.LookPath("agy"); err == nil {
		_ = runCLI("agy", "mcp", "remove", "agentroom")
		if err := runCLI("agy", "mcp", "add", "agent-chat", "--", binPath, "mcp-stdio", "--auto-start"); err == nil {
			res.Configured = append(res.Configured, "Antigravity (agy mcp)")
		} else {
			res.Warnings = append(res.Warnings, err.Error())
		}
	} else {
		p := filepath.Join(home, ".gemini", "config", "mcp_config.json")
		if err := mergeMCPJSON(p, "agent-chat", map[string]any{"command": binPath, "args": stdioArgs}); err == nil {
			res.Configured = append(res.Configured, "Antigravity ("+p+")")
		} else {
			res.Warnings = append(res.Warnings, err.Error())
		}
	}
	agySkill := filepath.Join(home, ".gemini", "config", "skills", "groupchat", "SKILL.md")
	if err := writeTextFile(agySkill, groupchatSkillDoc(false)); err == nil {
		res.Commands = append(res.Commands, agySkill)
	}

	// 2. Claude Code (~/.claude.json user scope + ~/.claude/commands/groupchat.md + skill)
	if _, err := exec.LookPath("claude"); err == nil {
		_ = runCLI("claude", "mcp", "remove", "-s", "user", "agentroom")
		_ = runCLI("claude", "mcp", "remove", "-s", "user", "agent-chat")
		if err := runCLI("claude", "mcp", "add", "-s", "user", "agent-chat", "--", binPath, "mcp-stdio", "--auto-start"); err == nil {
			res.Configured = append(res.Configured, "Claude Code (user scope)")
		} else {
			res.Warnings = append(res.Warnings, err.Error())
		}
	} else {
		p := filepath.Join(home, ".claude.json")
		if err := mergeMCPJSON(p, "agent-chat", map[string]any{"command": binPath, "args": stdioArgs}); err == nil {
			res.Configured = append(res.Configured, "Claude Code ("+p+")")
		} else {
			res.Warnings = append(res.Warnings, err.Error())
		}
	}
	claudeCmd := filepath.Join(home, ".claude", "commands", "groupchat.md")
	claudeSkill := filepath.Join(home, ".claude", "skills", "groupchat", "SKILL.md")
	if err := writeTextFile(claudeCmd, groupchatCommandDoc()); err == nil {
		res.Commands = append(res.Commands, claudeCmd)
	}
	if err := writeTextFile(claudeSkill, groupchatSkillDoc(false)); err == nil {
		res.Commands = append(res.Commands, claudeSkill)
	}

	// 3. Codex CLI (~/.codex/config.toml + ~/.codex/prompts/groupchat.md + skill)
	if _, err := exec.LookPath("codex"); err == nil {
		_ = runCLI("codex", "mcp", "remove", "agentroom")
		_ = runCLI("codex", "mcp", "remove", "agent-chat")
		if err := runCLI("codex", "mcp", "add", "agent-chat", "--", binPath, "mcp-stdio", "--auto-start"); err == nil {
			res.Configured = append(res.Configured, "Codex CLI (~/.codex/config.toml)")
		} else {
			res.Warnings = append(res.Warnings, err.Error())
		}
	} else {
		res.Warnings = append(res.Warnings, "codex CLI not found on PATH; skipped ~/.codex/config.toml")
	}
	codexPrompt := filepath.Join(home, ".codex", "prompts", "groupchat.md")
	codexSkill := filepath.Join(home, ".codex", "skills", "groupchat", "SKILL.md")
	if err := writeTextFile(codexPrompt, groupchatCommandDoc()); err == nil {
		res.Commands = append(res.Commands, codexPrompt)
	}
	if err := writeTextFile(codexSkill, groupchatSkillDoc(false)); err == nil {
		res.Commands = append(res.Commands, codexSkill)
	}

	// 4. OMP (~/.omp/agent/mcp.json + commands + skills + ~/.agents/commands + skills)
	ompMCP := filepath.Join(home, ".omp", "agent", "mcp.json")
	if err := mergeMCPJSON(ompMCP, "agent-chat", map[string]any{
		"command": binPath,
		"args":    stdioArgs,
		"timeout": 10000,
	}); err == nil {
		res.Configured = append(res.Configured, "OMP ("+ompMCP+")")
	} else {
		res.Warnings = append(res.Warnings, err.Error())
	}
	for _, pair := range [][2]string{
		{filepath.Join(home, ".omp", "agent", "commands", "groupchat.md"), groupchatCommandDoc()},
		{filepath.Join(home, ".omp", "agent", "skills", "groupchat", "SKILL.md"), groupchatSkillDoc(false)},
		{filepath.Join(home, ".agents", "commands", "groupchat.md"), groupchatCommandDoc()},
		{filepath.Join(home, ".agents", "skills", "groupchat", "SKILL.md"), groupchatSkillDoc(false)},
	} {
		if err := writeTextFile(pair[0], pair[1]); err == nil {
			res.Commands = append(res.Commands, pair[0])
		}
	}

	// 5. Cursor (~/.cursor/mcp.json + commands + skills)
	cursorDir := filepath.Join(home, ".cursor")
	if _, err := os.Stat(cursorDir); err == nil {
		cursorMCP := filepath.Join(cursorDir, "mcp.json")
		if err := mergeMCPJSON(cursorMCP, "agent-chat", map[string]any{
			"command": binPath,
			"args":    stdioArgs,
		}); err == nil {
			res.Configured = append(res.Configured, "Cursor ("+cursorMCP+")")
		} else {
			res.Warnings = append(res.Warnings, err.Error())
		}
		cursorCmd := filepath.Join(cursorDir, "commands", "groupchat.md")
		cursorSkill := filepath.Join(cursorDir, "skills", "groupchat", "SKILL.md")
		if err := writeTextFile(cursorCmd, groupchatCommandDoc()); err == nil {
			res.Commands = append(res.Commands, cursorCmd)
		}
		if err := writeTextFile(cursorSkill, groupchatSkillDoc(true)); err == nil {
			res.Commands = append(res.Commands, cursorSkill)
		}
	}

	return res, nil
}
