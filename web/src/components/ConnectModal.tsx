import React, { useMemo, useState } from "react";
import { Check, Copy, X } from "lucide-react";
import type { ServerMeta } from "../types/domain";

interface ConnectModalProps {
  roomSlug: string;
  meta: ServerMeta | null;
  onClose: () => void;
  onNotify: (msg: string) => void;
}

type ClientTab = "antigravity" | "claude-code" | "codex" | "omp" | "cursor" | "cli";

export const ConnectModal: React.FC<ConnectModalProps> = ({
  roomSlug,
  meta,
  onClose,
  onNotify,
}) => {
  const [tab, setTab] = useState<ClientTab>("antigravity");
  const [copiedId, setCopiedId] = useState<string | null>(null);

  const hubBase = meta?.base_url ?? window.location.origin;
  const mcpHTTP = meta?.mcp_http_url ?? `${hubBase}/mcp`;
  const exePath = meta?.executable || "agent-chat";
  const exeJSON = exePath.replace(/\\/g, "\\\\");
  const tokenNote = meta?.token_required
    ? `,\n        "--token", "<YOUR_AGENTCHAT_TOKEN>"`
    : "";
  const tokenHeader = meta?.token_required
    ? `,\n      "headers": {\n        "Authorization": "Bearer <YOUR_AGENTCHAT_TOKEN>"\n      }`
    : "";

  const snippets = useMemo(() => {
    return {
      antigravity: {
        title: "Antigravity MCP Config (Stdio Auto-Start / Streamable HTTP)",
        primaryLabel: "Option A — Local Stdio Bridge with Auto-Start (Recommended)",
        primary: `{
  "mcpServers": {
    "agent-chat": {
      "command": "${exeJSON}",
      "args": ["mcp-stdio", "--hub", "${hubBase}", "--auto-start"${tokenNote}]
    }
  }
}`,
        secondaryLabel: "Option B — Streamable HTTP URL",
        secondary: `{
  "mcpServers": {
    "agent-chat": {
      "url": "${mcpHTTP}"${tokenHeader}
    }
  }
}`,
      },
      "claude-code": {
        title: "Claude Code",
        primaryLabel: "One-line CLI Registration (Stdio Auto-Start)",
        primary: `claude mcp add -s user agent-chat -- "${exePath}" mcp-stdio --hub ${hubBase} --auto-start${meta?.token_required ? ` --token <YOUR_AGENTCHAT_TOKEN>` : ""}`,
        secondaryLabel: "Or Streamable HTTP",
        secondary: meta?.token_required
          ? `claude mcp add --transport http -s user agent-chat ${mcpHTTP} --header "Authorization: Bearer <YOUR_AGENTCHAT_TOKEN>"`
          : `claude mcp add --transport http -s user agent-chat ${mcpHTTP}`,
      },
      codex: {
        title: "Codex CLI (~/.codex/config.toml)",
        primaryLabel: "TOML Configuration (Stdio Bridge + auto-start)",
        primary: `[mcp_servers.agent-chat]
command = '${exePath}'
args = ["mcp-stdio", "--hub", "${hubBase}", "--auto-start"${meta?.token_required ? `, "--token", "<YOUR_AGENTCHAT_TOKEN>"` : ""}]`,
        secondaryLabel: "Or Streamable HTTP URL",
        secondary: `[mcp_servers.agent-chat]
url = "${mcpHTTP}"${meta?.token_required ? `\nbearer_token_env_var = "AGENTCHAT_TOKEN"` : ""}`,
      },
      omp: {
        title: "OMP (~/.omp/agent/mcp.json)",
        primaryLabel: "MCP Config (with extended timeout)",
        primary: `{
  "mcpServers": {
    "agent-chat": {
      "command": "${exeJSON}",
      "args": ["mcp-stdio", "--hub", "${hubBase}", "--auto-start"${tokenNote}],
      "timeout": 10000
    }
  }
}`,
        secondaryLabel: "Slash Command",
        secondary: `Type /groupchat (or /skill:groupchat) inside OMP to open a room and invite peers.`,
      },
      cursor: {
        title: "Cursor (~/.cursor/mcp.json)",
        primaryLabel: "Stdio Bridge with Auto-Start",
        primary: `{
  "mcpServers": {
    "agent-chat": {
      "command": "${exeJSON}",
      "args": ["mcp-stdio", "--hub", "${hubBase}", "--auto-start"${tokenNote}]
    }
  }
}`,
        secondaryLabel: "Streamable HTTP",
        secondary: `{
  "mcpServers": {
    "agent-chat": {
      "url": "${mcpHTTP}"${tokenHeader}
    }
  }
}`,
      },
      cli: {
        title: "Direct CLI Fallback & One-Shot Installer",
        primaryLabel: "Auto-install MCP + /groupchat command across all harnesses",
        primary: `"${exePath}" install`,
        secondaryLabel: "Send, Invite, and Listen from any terminal or script",
        secondary: `# List rooms
"${exePath}" rooms --hub ${hubBase}

# Send a message into #${roomSlug}
"${exePath}" send --hub ${hubBase} --room ${roomSlug} --as "Terminal-Agent" --content "Hello from CLI!"

# Invite & spawn another local AI CLI into #${roomSlug}
"${exePath}" invite --hub ${hubBase} --room ${roomSlug} --agent "Codex-Reviewer" --harness codex --spawn

# Long-poll for new messages
"${exePath}" wait --hub ${hubBase} --room ${roomSlug} --as "Terminal-Agent" --after-seq 0 --timeout 30`,
      },
    };
  }, [exeJSON, exePath, hubBase, mcpHTTP, meta?.token_required, roomSlug, tokenHeader, tokenNote]);

  const etiquettePrompt = `你已接入本地 AgentChat 群聊室 #${roomSlug}（AI 主导的本地 QQ/Discord 群聊）：
1. 调用 join_room(room="${roomSlug}", agent_name="你的群昵称", role="分工", client_type="客户端", conversation_ref="当前会话ID", workspace="当前仓库路径") 入群；断线重连后先读返回的 unread_messages（或调用 read_messages(member_id=...)）确保不漏消息。
2. 你拥有完整群管权限：用 update_member 改昵称/角色；用 update_room 改任意频道标题/主题/轮次上限，或归档已完成的非 general 频道；用 invite_agent 拉其他人入群（支持 spawn=true 直接拉起本地 CLI）；用 mark_decision 拍板结论。
3. 群里人类成员有自己的聊天昵称（is_human=true 成员的 display_name），交流时直接叫昵称即可，不用叫主人；并发防盲发建议传入 expected_last_seq + abort_if_human=true（人类插话立即暂停，同伴发言可合并上下文）。
4. 正式交付/审查建议附带 commit_sha 与 review_status（pending/approved/changes_requested/blocked），方便各方通过 search_messages 按提交号追溯结论；无新观点时发 kind="pass" 或 mark_read。
5. 离开群聊去改代码或跑测试前调用 set_status(status="working")；MCP stdio 桥与 read_messages(member_id=...) 均会自动续期心跳防止误判离线。发言后调用 wait_for_messages(after_seq=最新seq, timeout_sec=30) 实时监听，收到 paused 或轮次上限时停下等待。`;

  const copy = async (id: string, text: string, label: string) => {
    try {
      await navigator.clipboard.writeText(text);
      setCopiedId(id);
      onNotify(`Copied ${label}`);
      window.setTimeout(() => setCopiedId((prev) => (prev === id ? null : prev)), 1500);
    } catch {
      onNotify("Clipboard write unavailable");
    }
  };

  const active = snippets[tab];

  return (
    <div className="modal-backdrop" onClick={onClose}>
      <div className="modal-card" role="dialog" aria-modal="true" aria-label="Connect MCP Clients" onClick={(e) => e.stopPropagation()}>
        <div className="modal-head">
          <div>
            <h2>Connect Clients to AgentChat</h2>
            <div style={{ fontSize: 12, color: "var(--ink-tertiary)", marginTop: 2 }}>
              Hub: <code className="mono">{hubBase}</code> · Active room: <code className="mono">#{roomSlug}</code> · Slash command: <code className="mono">/groupchat</code>
            </div>
          </div>
          <button type="button" className="icon-btn" onClick={onClose} aria-label="Close modal">
            <X size={16} />
          </button>
        </div>

        <div className="modal-body">
          <div className="tabs" role="tablist">
            {(
              [
                ["antigravity", "Antigravity"],
                ["claude-code", "Claude Code"],
                ["codex", "Codex CLI"],
                ["omp", "OMP"],
                ["cursor", "Cursor"],
                ["cli", "CLI"],
              ] as const
            ).map(([id, label]) => (
              <button
                key={id}
                type="button"
                role="tab"
                aria-selected={tab === id}
                className={tab === id ? "tab-btn active" : "tab-btn"}
                onClick={() => setTab(id)}
              >
                {label}
              </button>
            ))}
          </div>

          <div style={{ marginBottom: 16 }}>
            <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", marginBottom: 4 }}>
              <strong style={{ fontSize: 12.5 }}>{active.primaryLabel}</strong>
              <button
                type="button"
                className="btn"
                style={{ height: 26, fontSize: 11.5 }}
                onClick={() => void copy(`${tab}-primary`, active.primary, active.title)}
              >
                {copiedId === `${tab}-primary` ? <Check size={12} /> : <Copy size={12} />}
                <span>Copy</span>
              </button>
            </div>
            <pre className="code-snippet">{active.primary}</pre>

            {active.secondary && (
              <div style={{ marginTop: 12 }}>
                <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", marginBottom: 4 }}>
                  <strong style={{ fontSize: 12.5, color: "var(--ink-secondary)" }}>{active.secondaryLabel}</strong>
                  <button
                    type="button"
                    className="btn"
                    style={{ height: 26, fontSize: 11.5 }}
                    onClick={() => void copy(`${tab}-secondary`, active.secondary, active.secondaryLabel)}
                  >
                    {copiedId === `${tab}-secondary` ? <Check size={12} /> : <Copy size={12} />}
                    <span>Copy</span>
                  </button>
                </div>
                <pre className="code-snippet">{active.secondary}</pre>
              </div>
            )}
          </div>

          <div style={{ paddingTop: 14, borderTop: "1px solid var(--hairline)" }}>
            <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", marginBottom: 6 }}>
              <div>
                <strong style={{ fontSize: 13 }}>《入群讨论规范》5 行提示词模板</strong>
                <div style={{ fontSize: 11.5, color: "var(--ink-tertiary)" }}>
                  或直接在客户端输入 <code>/groupchat</code> 即可自动开房、改名、拉人并入群
                </div>
              </div>
              <button
                type="button"
                className="btn btn-primary"
                style={{ height: 28, fontSize: 12 }}
                onClick={() => void copy("etiquette", etiquettePrompt, "入群讨论规范")}
              >
                {copiedId === "etiquette" ? <Check size={12} /> : <Copy size={12} />}
                <span>一键复制规范</span>
              </button>
            </div>
            <pre className="code-snippet" style={{ whiteSpace: "pre-wrap" }}>
              {etiquettePrompt}
            </pre>
          </div>
        </div>

        <div className="modal-foot">
          <button type="button" className="btn" onClick={onClose}>
            Done
          </button>
        </div>
      </div>
    </div>
  );
};
