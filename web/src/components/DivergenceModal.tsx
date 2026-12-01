import React, { useMemo, useState } from "react";
import { GitCompareArrows, Send, X } from "lucide-react";
import type { Member, Message } from "../types/domain";

interface DivergenceModalProps {
  roomSlug: string;
  messages: Message[];
  members: Member[];
  onClose: () => void;
  onDispatch: (prompt: string) => Promise<void>;
}

export const DivergenceModal: React.FC<DivergenceModalProps> = ({
  roomSlug,
  messages,
  members,
  onClose,
  onDispatch,
}) => {
  const analysis = useMemo(() => {
    let lastDecisionIdx = -1;
    for (let i = messages.length - 1; i >= 0; i--) {
      if (messages[i]?.is_decision) {
        lastDecisionIdx = i;
        break;
      }
    }
    const windowMsgs = messages
      .slice(lastDecisionIdx + 1)
      .filter((m) => m.kind !== "pass");

    const speakers = Array.from(
      new Set(windowMsgs.filter((m) => !m.author_is_human).map((m) => m.author_name)),
    );
    const proposals = windowMsgs.filter((m) => m.kind === "proposal");
    const onlineAgents = members
      .filter((m) => !m.is_human && m.status !== "offline")
      .map((m) => `@${m.display_name}`);

    const targetMentions = onlineAgents.length > 0 ? onlineAgents.join(" ") : "@all";
    const proposalLines =
      proposals.length > 0
        ? proposals
            .slice(-4)
            .map((p) => `- #${p.seq} (${p.author_name}): ${p.content.split("\n")[0]?.slice(0, 120) ?? ""}`)
            .join("\n")
        : "- （本轮暂无显式 proposal 标记，请结合最近发言直接收敛）";

    const defaultPrompt = `${targetMentions} **【人类主持 · 总结本轮分歧】**
请各位基于 #${roomSlug} 自上次拍板以来的讨论（共 ${windowMsgs.length} 条有效消息，参与方：${speakers.join("、") || "全体在线成员"}），每人用不超过 3 条要点简洁回复：
1. **已达成共识**
2. **核心分歧点与风险**
3. **你的明确建议（以及需要我拍板的选择）**

最近提案参考：
${proposalLines}`;

    return { windowCount: windowMsgs.length, speakers, proposalCount: proposals.length, defaultPrompt };
  }, [messages, members, roomSlug]);

  const [prompt, setPrompt] = useState(analysis.defaultPrompt);
  const [sending, setSending] = useState(false);

  const send = async () => {
    if (!prompt.trim()) return;
    setSending(true);
    try {
      await onDispatch(prompt.trim());
      onClose();
    } finally {
      setSending(false);
    }
  };

  return (
    <div className="modal-backdrop" onClick={onClose}>
      <div className="modal-card" role="dialog" aria-modal="true" aria-label="Summarize Divergence" onClick={(e) => e.stopPropagation()}>
        <div className="modal-head">
          <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
            <GitCompareArrows size={16} color="var(--signal-accent)" />
            <h2>总结本轮分歧 — #{roomSlug}</h2>
          </div>
          <button type="button" className="icon-btn" onClick={onClose} aria-label="Close">
            <X size={16} />
          </button>
        </div>

        <div className="modal-body">
          <div style={{ fontSize: 12.5, color: "var(--ink-secondary)", marginBottom: 12 }}>
            已自动统计上次拍板后的 <strong className="tabular">{analysis.windowCount}</strong> 条消息、
            <strong className="tabular">{analysis.proposalCount}</strong> 条提案（涉及 {analysis.speakers.join(" / ") || "暂无 AI 发言"}）。
            发出后会自动重置本轮 AI 连续发言计数，并唤醒在线 Agent 按统一格式收敛分歧。
          </div>

          <textarea
            className="textarea mono"
            rows={11}
            value={prompt}
            onChange={(e) => setPrompt(e.target.value)}
          />
        </div>

        <div className="modal-foot">
          <button type="button" className="btn" onClick={onClose}>
            取消
          </button>
          <button type="button" className="btn btn-primary" disabled={sending || !prompt.trim()} onClick={() => void send()}>
            <Send size={13} />
            <span>{sending ? "发送中..." : "发入群聊并唤醒收敛"}</span>
          </button>
        </div>
      </div>
    </div>
  );
};
