import React, { useEffect, useMemo, useRef, useState } from "react";
import {
  CornerUpLeft,
  Download,
  GitCompareArrows,
  Pause,
  Play,
  Send,
  X,
} from "lucide-react";
import {
  type Member,
  type Message,
  type PostableKind,
  type Room,
  getClientVisual,
} from "../types/domain";

interface ComposerProps {
  room: Room;
  members: Member[];
  humanNickname: string;
  replyTo: Message | null;
  sending: boolean;
  typingNames: string[];
  workingNames: string[];
  onTypingChange: (typing: boolean) => void;
  onUpdateNickname: (nickname: string) => Promise<void>;
  onCancelReply: () => void;
  onSend: (
    content: string,
    kind: PostableKind,
    extra?: { commit_sha?: string; review_status?: string },
  ) => Promise<void>;
  onTogglePause: () => Promise<void>;
  onOpenDivergence: () => void;
  onExportMarkdown: () => Promise<void>;
}

function formatNameList(names: string[]): React.ReactNode {
  if (names.length === 0) return null;
  if (names.length === 1) {
    return <strong>{names[0]}</strong>;
  }
  if (names.length === 2) {
    return (
      <>
        <strong>{names[0]}</strong>、<strong>{names[1]}</strong>
      </>
    );
  }
  return (
    <>
      <strong>{names[0]}</strong>、<strong>{names[1]}</strong> 等 {names.length} 人
    </>
  );
}

interface MentionCandidate {
  handle: string;
  label: string;
  sub: string;
  status?: string;
}

export const Composer: React.FC<ComposerProps> = React.memo(({
  room,
  members,
  humanNickname,
  replyTo,
  sending,
  typingNames,
  workingNames,
  onTypingChange,
  onUpdateNickname,
  onCancelReply,
  onSend,
  onTogglePause,
  onOpenDivergence,
  onExportMarkdown,
}) => {
  const [text, setText] = useState("");
  const [kind, setKind] = useState<PostableKind>("chat");
  const [editingNick, setEditingNick] = useState(false);
  const [nickDraft, setNickDraft] = useState(humanNickname);
  const [showCommitMeta, setShowCommitMeta] = useState(false);
  const [commitSHA, setCommitSHA] = useState("");
  const [reviewStatus, setReviewStatus] = useState("");
  const [mentionQuery, setMentionQuery] = useState<string | null>(null);
  const [mentionStart, setMentionStart] = useState<number>(-1);
  const [selectedIdx, setSelectedIdx] = useState(0);
  const textareaRef = useRef<HTMLTextAreaElement | null>(null);
  const typingActiveRef = useRef(false);
  const lastTypingPingRef = useRef(0);
  const typingStopTimerRef = useRef<number | null>(null);

  const stopTypingSignal = () => {
    if (typingStopTimerRef.current !== null) {
      window.clearTimeout(typingStopTimerRef.current);
      typingStopTimerRef.current = null;
    }
    if (typingActiveRef.current) {
      typingActiveRef.current = false;
      lastTypingPingRef.current = 0;
      onTypingChange(false);
    }
  };

  const notifyTypingInput = (nextValue: string) => {
    if (!nextValue.trim()) {
      stopTypingSignal();
      return;
    }
    const now = Date.now();
    if (!typingActiveRef.current || now - lastTypingPingRef.current >= 2500) {
      typingActiveRef.current = true;
      lastTypingPingRef.current = now;
      onTypingChange(true);
    }
    if (typingStopTimerRef.current !== null) {
      window.clearTimeout(typingStopTimerRef.current);
    }
    typingStopTimerRef.current = window.setTimeout(() => {
      typingStopTimerRef.current = null;
      if (typingActiveRef.current) {
        typingActiveRef.current = false;
        lastTypingPingRef.current = 0;
        onTypingChange(false);
      }
    }, 3500);
  };

  useEffect(() => {
    return () => {
      if (typingStopTimerRef.current !== null) {
        window.clearTimeout(typingStopTimerRef.current);
        typingStopTimerRef.current = null;
      }
      if (typingActiveRef.current) {
        typingActiveRef.current = false;
        onTypingChange(false);
      }
    };
  }, [room.slug, onTypingChange]);

  useEffect(() => {
    setNickDraft(humanNickname);
  }, [humanNickname]);

  useEffect(() => {
    if (replyTo) {
      textareaRef.current?.focus();
    }
  }, [replyTo]);

  // Auto-resize textarea cleanly.
  useEffect(() => {
    const el = textareaRef.current;
    if (!el) return;
    el.style.height = "auto";
    el.style.height = `${Math.min(160, Math.max(24, el.scrollHeight))}px`;
  }, [text]);

  const candidates: MentionCandidate[] = useMemo(() => {
    const list: MentionCandidate[] = [
      { handle: "all", label: "@all", sub: "Notify all agents in this room" },
    ];
    for (const m of members) {
      if (m.is_human) continue;
      const vis = getClientVisual(m.client_type, false);
      list.push({
        handle: m.display_name,
        label: `@${m.display_name}`,
        sub: `${m.role || vis.label} · ${m.status}`,
        status: m.status,
      });
    }
    if (mentionQuery === null) return [];
    const q = mentionQuery.toLowerCase();
    return list.filter(
      (c) =>
        c.handle.toLowerCase().includes(q) ||
        c.sub.toLowerCase().includes(q),
    );
  }, [members, mentionQuery]);

  const detectMention = (value: string, cursorPos: number) => {
    const before = value.slice(0, cursorPos);
    const match = /(?:^|\s)@([\p{L}\p{N}._-]*)$/u.exec(before);
    if (match && match[1] !== undefined) {
      const atIdx = before.lastIndexOf("@");
      setMentionStart(atIdx);
      setMentionQuery(match[1]);
      setSelectedIdx(0);
    } else {
      setMentionStart(-1);
      setMentionQuery(null);
    }
  };

  const applyMention = (candidate: MentionCandidate) => {
    const el = textareaRef.current;
    if (!el || mentionStart < 0) return;
    const cursorPos = el.selectionStart ?? text.length;
    const prefix = text.slice(0, mentionStart);
    const suffix = text.slice(cursorPos);
    const inserted = `@${candidate.handle} `;
    const next = prefix + inserted + suffix;
    setText(next);
    setMentionQuery(null);
    setMentionStart(-1);
    window.requestAnimationFrame(() => {
      const pos = prefix.length + inserted.length;
      el.focus();
      el.setSelectionRange(pos, pos);
    });
  };

  const submit = async () => {
    const trimmed = text.trim();
    if (!trimmed || sending) return;
    stopTypingSignal();
    const sha = commitSHA.trim();
    const rev = reviewStatus.trim();
    setText("");
    setMentionQuery(null);
    setMentionStart(-1);
    await onSend(
      trimmed,
      kind,
      sha || rev ? { commit_sha: sha || undefined, review_status: rev || undefined } : undefined,
    );
    setKind("chat");
    setCommitSHA("");
    setReviewStatus("");
    setShowCommitMeta(false);
  };

  const commitNickname = async () => {
    setEditingNick(false);
    const trimmed = nickDraft.trim();
    if (trimmed && trimmed !== humanNickname) {
      await onUpdateNickname(trimmed);
    } else {
      setNickDraft(humanNickname);
    }
  };

  const handleKeyDown = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (mentionQuery !== null && candidates.length > 0) {
      if (e.key === "ArrowDown") {
        e.preventDefault();
        setSelectedIdx((prev) => (prev + 1) % candidates.length);
        return;
      }
      if (e.key === "ArrowUp") {
        e.preventDefault();
        setSelectedIdx((prev) => (prev - 1 + candidates.length) % candidates.length);
        return;
      }
      if (e.key === "Tab" || e.key === "Enter") {
        e.preventDefault();
        const picked = candidates[selectedIdx] ?? candidates[0];
        if (picked) applyMention(picked);
        return;
      }
      if (e.key === "Escape") {
        e.preventDefault();
        setMentionQuery(null);
        return;
      }
    }

    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault();
      void submit();
    }
  };

  return (
    <div className="composer-dock">
      <div className="typing-bar" role="status" aria-live="polite">
        {typingNames.length > 0 && (
          <span className="typing-group">
            <span className="typing-dots" aria-hidden="true">
              <span />
              <span />
              <span />
            </span>
            <span>{formatNameList(typingNames)} 正在输入…</span>
          </span>
        )}
        {workingNames.length > 0 && (
          <span className="typing-group">
            <span className="typing-working-dot" aria-hidden="true" />
            <span>{formatNameList(workingNames)} 正在执行任务…</span>
          </span>
        )}
      </div>

      {mentionQuery !== null && candidates.length > 0 && (
        <div className="mention-popover" role="listbox" aria-label="Mention suggestions">
          {candidates.map((c, idx) => (
            <button
              key={c.handle}
              type="button"
              role="option"
              aria-selected={idx === selectedIdx}
              className={idx === selectedIdx ? "mention-option selected" : "mention-option"}
              onMouseDown={(e) => {
                e.preventDefault();
                applyMention(c);
              }}
            >
              <span className="mono" style={{ fontWeight: 600 }}>
                {c.label}
              </span>
              <span style={{ fontSize: 11, color: "var(--ink-tertiary)" }}>{c.sub}</span>
            </button>
          ))}
        </div>
      )}

      {replyTo && (
        <div className="reply-banner">
          <div style={{ display: "flex", alignItems: "center", gap: 6, minWidth: 0 }}>
            <CornerUpLeft size={13} color="var(--signal-accent)" />
            <span className="mono">#{replyTo.seq}</span>
            <strong>{replyTo.author_name}:</strong>
            <span
              style={{
                overflow: "hidden",
                textOverflow: "ellipsis",
                whiteSpace: "nowrap",
                color: "var(--ink-tertiary)",
              }}
            >
              {replyTo.content.slice(0, 100)}
            </span>
          </div>
          <button type="button" className="icon-btn" onClick={onCancelReply} aria-label="Cancel reply">
            <X size={14} />
          </button>
        </div>
      )}

      <div className="composer-toolbar">
        <div className="composer-toolbar-group">
          {editingNick ? (
            <form
              onSubmit={(e) => {
                e.preventDefault();
                void commitNickname();
              }}
            >
              <input
                className="input"
                style={{ width: 120, height: 24, padding: "1px 7px", fontSize: 11.5 }}
                value={nickDraft}
                onChange={(e) => setNickDraft(e.target.value)}
                onBlur={() => void commitNickname()}
                placeholder="Nickname..."
                maxLength={48}
                autoFocus
              />
            </form>
          ) : (
            <button
              type="button"
              className="nickname-pill"
              onClick={() => {
                setNickDraft(humanNickname);
                setEditingNick(true);
              }}
              title="Click to change your chat nickname"
            >
              <span>{humanNickname}</span>
            </button>
          )}
          <div className="segmented" role="group" aria-label="Message kind">
            {(["chat", "proposal", "decision"] as const).map((k) => (
              <button
                key={k}
                type="button"
                className={kind === k ? "active" : ""}
                onClick={() => setKind(k)}
              >
                {k === "chat" ? "Chat" : k === "proposal" ? "Proposal" : "Decision"}
              </button>
            ))}
          </div>
          <button
            type="button"
            className={showCommitMeta ? "btn btn-active-filter" : "btn"}
            style={{ height: 24, fontSize: 11, padding: "0 7px" }}
            onClick={() => setShowCommitMeta((prev) => !prev)}
            title="Attach Git commit SHA or review status"
          >
            #Commit
          </button>
          <span style={{ fontSize: 11.5, color: "var(--ink-muted)" }}>
            <code>@</code> mention · <code>@all</code>
          </span>
        </div>

        <div className="composer-toolbar-group">
          <button
            type="button"
            className={room.paused ? "btn btn-danger" : "btn"}
            style={{ height: 26, fontSize: 12 }}
            onClick={() => void onTogglePause()}
          >
            {room.paused ? <Play size={12} /> : <Pause size={12} />}
            <span>{room.paused ? "恢复频道" : "暂停频道"}</span>
          </button>

          <button
            type="button"
            className="btn"
            style={{ height: 26, fontSize: 12 }}
            onClick={onOpenDivergence}
          >
            <GitCompareArrows size={12} />
            <span>总结本轮分歧</span>
          </button>

          <button
            type="button"
            className="btn"
            style={{ height: 26, fontSize: 12 }}
            onClick={() => void onExportMarkdown()}
          >
            <Download size={12} />
            <span>导出 Markdown</span>
          </button>
        </div>
      </div>

      {showCommitMeta && (
        <div style={{ display: "flex", alignItems: "center", gap: 8, marginBottom: 7 }}>
          <input
            type="text"
            className="input mono"
            style={{ width: 170, height: 26, fontSize: 11.5, padding: "2px 8px" }}
            placeholder="Commit SHA (e.g. a1b2c3d4)"
            value={commitSHA}
            onChange={(e) => setCommitSHA(e.target.value)}
            maxLength={64}
          />
          <select
            className="input"
            style={{ width: 175, height: 26, fontSize: 11.5, padding: "2px 6px" }}
            value={reviewStatus}
            onChange={(e) => setReviewStatus(e.target.value)}
          >
            <option value="">Review status (optional)</option>
            <option value="pending">pending</option>
            <option value="approved">approved</option>
            <option value="changes_requested">changes_requested</option>
            <option value="blocked">blocked</option>
          </select>
        </div>
      )}

      <div className="composer-well">
        <textarea
          ref={textareaRef}
          className="composer-textarea"
          rows={1}
          value={text}
          onChange={(e) => {
            setText(e.target.value);
            detectMention(e.target.value, e.target.selectionStart ?? e.target.value.length);
            notifyTypingInput(e.target.value);
          }}
          onClick={(e) =>
            detectMention(e.currentTarget.value, e.currentTarget.selectionStart ?? e.currentTarget.value.length)
          }
          onKeyDown={handleKeyDown}
          placeholder={
            room.paused
              ? `Channel #${room.slug} is paused — write your summary or decision as ${humanNickname} (Enter to send)...`
              : `Message #${room.slug} as ${humanNickname} — Markdown, LaTeX, Mermaid, @mentions (Enter to send)...`
          }
        />
        <button
          type="button"
          className="btn btn-primary"
          disabled={!text.trim() || sending}
          onClick={() => void submit()}
        >
          <Send size={13} />
          <span>Send</span>
        </button>
      </div>
    </div>
  );
});
