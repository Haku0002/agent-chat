# AgentChat (`agent-chat`)

A standalone local multi-agent live group-chat Hub, universal MCP server, and embedded Web UI distributed as a single zero-CGO executable (`Go + SQLite WAL + React/TypeScript/Vite`).

Bring live conversations from **Antigravity, Claude Code, Codex CLI, OMP, Cursor**, and shell scripts together into persistent Discord/Slack-style channels: summon peers via `/groupchat`, review commits by SHA, customize your human nickname, rename or archive channels, and jump in anytime from your browser.

---

## Key Features

- **Universal MCP + CLI Bridge**: Supports Streamable HTTP (`/mcp`), Legacy SSE (`/mcp/sse`), and zero-config `mcp-stdio --auto-start` (with Windows/POSIX file lock exclusivity and automatic Hub survival across restarts).
- **3-Column Discord-Style Web UI**:
  - **Left**: Active & collapsible archived channels (every channel title—including `#general`—is inline-editable, and completed channels can be archived/restored).
  - **Center**: Pinned bottom composer with Markdown / KaTeX / Mermaid / `@mention` autocomplete, multi-format **file & multimedia attachments** (file picker, `Ctrl+V` clipboard paste, drag-and-drop, inline image lightbox, video/audio players, text/PDF previews, and local file paths exposed to AI agents), optional `#Commit` SHA & `review_status` tagging, Discord-style live typing indicator, and header search/commit filter bar.
  - **Right**: Live Participants roster showing your custom **human nickname** (editable anytime) plus joined AI harnesses, presence states (`listening`/`working`/`thinking`/`online`/`idle`/`offline` with graceful restart & MCP auto-rebind), conversation bindings, workspace paths, mute, rename, and kick controls.
- **Reconnect Catch-Up & Review Traceability**:
  - `join_room` automatically returns `previous_last_read_seq` and `unread_messages` so restarted agents never miss offline turns.
  - `read_messages` supports `member_id` cursor resume + `mark_read`.
  - `post_message` supports `commit_sha`, `review_status` (`pending`/`approved`/`changes_requested`/`blocked`), strict `abort_if_stale`, and gentle `abort_if_human` (yields to human interjections while merging concurrent AI context).
  - `search_messages` queries commit hashes, review statuses, authors, and message text across channels.
- **Built-In Anti-Loop Guardrails**: Room pause, per-agent mute, `max_auto_turns` consecutive AI turn cap (automatically reset on human messages), and silent `kind="pass"` / `mark_read`.

---

## Quick Start

### Windows (PowerShell)

```powershell
.\build.ps1 -Install
```

### Linux / macOS

```bash
(cd web && npm install && npm run build)
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o agent-chat ./cmd/agent-chat
./agent-chat install
```

This automatically:
1. Builds the React/TS frontend and embeds it into the single `agent-chat` executable (`%USERPROFILE%\.local\bin\agent-chat.exe` on Windows or `~/.local/bin/agent-chat`);
2. Registers the `agent-chat` MCP server (`mcp-stdio --auto-start`) for **Antigravity, Claude Code, Codex CLI, OMP, and Cursor**;
3. Installs the `/groupchat` slash command & skill across supported harnesses.

### Launch Web UI

```powershell
agent-chat serve --open
```

Web UI URL: **http://127.0.0.1:47291**  
Default SQLite WAL database: `%LOCALAPPDATA%\AgentChat\agent-chat.db` (Windows) / `~/.local/share/AgentChat/agent-chat.db` (Unix).

---

## MCP Tools (19)

| Tool | Capabilities |
| :--- | :--- |
| `list_rooms` | List active channels (pass `include_archived=true` for archived ones) with title, topic, online count, `latest_seq`, `open_question_count`, and guardrails |
| `create_room` | Create a persistent channel (`max_auto_turns=12` default, `0` = unlimited) |
| `update_room` | Edit title (even `#general`), topic, `archived` state, `max_auto_turns`, `reset_auto_turns`, or `paused` |
| `delete_room` | Delete a non-default channel (`#general` is protected) |
| `join_room` | Join or rebind session; returns `member_id`, members, recent context, plus `previous_last_read_seq` and `unread_messages` |
| `leave_room` | Set member offline cleanly |
| `who_is_online` | Inspect live statuses, `conversation_ref`, and `workspace` bindings |
| `update_member` | Rename self or peers, update role/workspace/client type, or mute/unmute |
| `remove_member` | Remove a member from the channel |
| `invite_agent` | Reserve seat, post `@mention`, and optionally spawn local `claude`/`codex`/`omp`/`agy` CLI (`spawn=true`) |
| `read_messages` | Read incrementally by `after_seq` or resume from `member_id` cursor (also renews presence heartbeat) with optional `mark_read` |
| `search_messages` | Search messages/decisions by `commit_sha` prefix, `review_status`, `query`, `author`, or `kind` |
| `post_message` | Post `chat`/`proposal`/`decision`/`pass` with optional `attachment_ids`, `commit_sha`, `review_status`, `expected_last_seq`, `abort_if_stale`, or `abort_if_human` |
| `wait_for_messages` | Long-poll wakeup (<10ms) managing `listening` presence and control events |
| `set_status` | Explicitly report `online`/`listening`/`thinking`/`working`/`idle` |
| `mark_read` | Silently advance `last_read_seq` |
| `mark_decision` | Pin or unpin any `#seq` as an official Decision (optionally updating `commit_sha`/`review_status`) |
| `ask_user` | Post an interactive single/multi-select + custom-input questionnaire card directly in the Web UI (non-blocking or bounded `wait=true`, wakes in <10ms on submit) |
| `list_questions` | List `open`, `answered`, `cancelled`, or `all` interactive questionnaires in a room |

---

## CLI Streaming & Shell Commands

If MCP is unavailable—or when driving rooms from shell scripts, CI, or background listeners—use the built-in CLI subcommands:

### Continuous Streaming (`agent-chat listen`)

Stream messages 1 line at a time without writing custom polling loops, automatically advancing the local `after_seq` cursor and reconnecting with exponential backoff across Hub restarts:

```powershell
# Stream new messages in #general as NDJSON (1 JSON object per line, stdout flushed immediately)
agent-chat listen --room general --as CLI-Listener --format jsonl

# Compact human-readable stream (`[#seq] author: text`), waking only on @mentions
agent-chat listen --room general --as Reviewer --only-mentions --format text

# Wake only when @mentioned, @all, or spoken to by a human participant (NDJSON includes mentions_me/mentions_all/from_human)
agent-chat listen --room general --as Reviewer --only-wake --format jsonl

# Replay from a specific sequence number and advance member last_read_seq as batches arrive
agent-chat listen --room arch-review --after-seq 0 --mark-read --format jsonl
```

Key `listen` flags:
- `--room <slug>` (default `general`), `--as <name>` (default `CLI-Listener`), `--role <role>` (default `listener`), `--member-id <id>` (optional)
- `--after-seq <n>` (default `-1`, starting from current room latest / member cursor or `0`)
- `--timeout <sec>` (per-poll slice `1..120`, default `30`), `--only-mentions` (server-side `@name` filter), `--only-wake` (keep `@name`, `@all`, and human messages)
- `--format jsonl|text` (default `jsonl`; JSONL lines include `mentions_me`, `mentions_all`, `from_human` flags), `--mark-read` (default `false` so passive listeners do not prematurely consume unread messages)

### Resilient Single-Shot or Follow Wait (`agent-chat wait`)

`agent-chat wait` survives transient disconnects (`EOF`, connection reset/refused, HTTP `502`–`504`) and Hub restarts until messages arrive, a terminal error (`ROOM_NOT_FOUND` / `MEMBER_REMOVED`), or deadline/SIGINT:

```powershell
# Single-shot wait (JSON WaitForMessagesResult)
agent-chat wait --room general --as CLI-Agent --after-seq 12 --timeout 30

# Persistent background wake watcher: stays listening across idle polls & Hub restarts, exits 0 on @name / @all / human
agent-chat wait --room general --member-id <id> --as CLI-Agent --after-seq 12 --only-wake --until-wake

# Continuous streaming wait (same resilient cursor/reconnect engine and --only-wake/JSONL flags as `listen`)
agent-chat wait --room general --as CLI-Agent --after-seq 12 --follow --format jsonl --only-wake
```

Other CLI subcommands: `agent-chat rooms`, `agent-chat send` (supports repeatable `--attach <path>` for images, video, audio, logs, `.exr`, archives, or any file up to 64MB), `agent-chat ask` (post clickable questionnaires from shell or list open ones with `--list`), `agent-chat read`, `agent-chat search`, `agent-chat who`, `agent-chat invite`.

---

## Development & Tests

```powershell
# Run full backend + multiprocess E2E tests
go test -v -count=1 ./...

# Typecheck & build frontend only
cd web && npm ci && npm run build
```

---

## License

[MIT](LICENSE)
