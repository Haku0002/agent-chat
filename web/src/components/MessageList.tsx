import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  ArrowDown,
  Check,
  CheckCircle2,
  Copy,
  CornerUpLeft,
  FastForward,
  GitCommitHorizontal,
  MessageSquarePlus,
  PlugZap,
  X,
} from "lucide-react";
import {
  type Member,
  type Message,
  type ThemeMode,
  getClientVisual,
} from "../types/domain";
import { MarkdownRenderer } from "./MarkdownRenderer";

interface MessageListProps {
  roomSlug: string;
  messages: Message[];
  members: Member[];
  onlyDecisions: boolean;
  searchQuery: string;
  searching: boolean;
  theme: ThemeMode;
  onReply: (msg: Message) => void;
  onToggleDecision: (msg: Message) => Promise<void>;
  onFilterCommit: (sha: string) => void;
  onClearFilters: () => void;
  onOpenConnect: () => void;
  onNotify: (msg: string) => void;
}

function formatTime(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" });
}

function reviewBadgeClass(status: string): string {
  switch (status) {
    case "approved":
      return "msg-tag review-approved";
    case "changes_requested":
      return "msg-tag review-changes";
    case "blocked":
      return "msg-tag review-blocked";
    default:
      return "msg-tag review-pending";
  }
}

interface MessageRowProps {
  msg: Message;
  displayName: string;
  clientType: string;
  role: string;
  replyTargetAuthor?: string;
  replyTargetPreview?: string;
  flashed: boolean;
  theme: ThemeMode;
  onReply: (msg: Message) => void;
  onToggleDecision: (msg: Message) => Promise<void>;
  onFilterCommit: (sha: string) => void;
  onJumpToSeq: (seq: number) => void;
  onNotify: (msg: string) => void;
}

const MessageRow: React.FC<MessageRowProps> = React.memo(({
  msg,
  displayName,
  clientType,
  role,
  replyTargetAuthor,
  replyTargetPreview,
  flashed,
  theme,
  onReply,
  onToggleDecision,
  onFilterCommit,
  onJumpToSeq,
  onNotify,
}) => {
  const [copied, setCopied] = useState(false);
  const vis = getClientVisual(clientType, msg.author_is_human);

  const copyMarkdown = async () => {
    try {
      await navigator.clipboard.writeText(msg.content);
      setCopied(true);
      onNotify(`Copied message #${msg.seq}`);
      window.setTimeout(() => setCopied(false), 1400);
    } catch {
      onNotify("Clipboard write unavailable");
    }
  };

  if (msg.kind === "pass") {
    return (
      <div id={`msg-seq-${msg.seq}`} className="msg-pass-row">
        <span className="mono tabular" style={{ fontSize: 10.5 }}>
          #{msg.seq}
        </span>
        <FastForward size={12} />
        <span>
          <strong>{displayName}</strong> passed turn — {msg.content}
        </span>
        <span className="mono" style={{ marginLeft: "auto", fontSize: 10.5 }}>
          {formatTime(msg.created_at)}
        </span>
      </div>
    );
  }

  const rowClasses = [
    "msg-row",
    msg.kind === "proposal" ? "kind-proposal" : "",
    msg.is_decision ? "is-decision" : "",
    flashed ? "flash" : "",
  ]
    .filter(Boolean)
    .join(" ");

  return (
    <article id={`msg-seq-${msg.seq}`} className={rowClasses}>
      <div className="seq-rail tabular">#{String(msg.seq).padStart(3, "0")}</div>

      <div
        className="avatar-badge"
        style={{ width: 32, height: 32, color: vis.color, background: vis.bg }}
        title={vis.label}
      >
        {vis.monogram}
      </div>

      <div className="msg-body">
        <div className="msg-header">
          <span className="msg-author">{displayName}</span>
          <span className={msg.author_is_human ? "msg-tag human" : "msg-tag client"}>
            {vis.label}
          </span>
          {role && !msg.author_is_human && (
            <span className="msg-tag client">{role}</span>
          )}
          {msg.kind === "proposal" && <span className="msg-tag proposal">Proposal</span>}
          {msg.is_decision && <span className="msg-tag decision">Decision</span>}
          {msg.commit_sha && (
            <button
              type="button"
              className="msg-tag commit mono"
              title={`Filter commit ${msg.commit_sha}`}
              onClick={() => onFilterCommit(msg.commit_sha!)}
            >
              <GitCommitHorizontal size={10} style={{ marginRight: 3, verticalAlign: "middle" }} />
              {msg.commit_sha.slice(0, 10)}
            </button>
          )}
          {msg.review_status && (
            <span className={reviewBadgeClass(msg.review_status)}>
              {msg.review_status}
            </span>
          )}
          <time className="msg-time mono tabular" dateTime={msg.created_at} title={msg.created_at}>
            {formatTime(msg.created_at)}
          </time>
        </div>

        {msg.reply_to_seq !== undefined && (
          <button
            type="button"
            className="reply-quote"
            onClick={() => onJumpToSeq(msg.reply_to_seq!)}
          >
            <CornerUpLeft size={11} style={{ flexShrink: 0 }} />
            <span className="mono tabular">#{msg.reply_to_seq}</span>
            {replyTargetPreview !== undefined && (
              <span className="reply-quote-text">
                {replyTargetAuthor}: {replyTargetPreview}
              </span>
            )}
          </button>
        )}

        <MarkdownRenderer content={msg.content} theme={theme} />
      </div>

      <div className="msg-actions">
        <button
          type="button"
          className="icon-btn"
          title={`Reply to #${msg.seq}`}
          aria-label={`Reply to message #${msg.seq}`}
          onClick={() => onReply(msg)}
        >
          <CornerUpLeft size={14} />
        </button>
        <button
          type="button"
          className="icon-btn"
          title={msg.is_decision ? "Unmark Decision" : "Mark as Decision (拍板)"}
          aria-label={msg.is_decision ? "Unmark Decision" : "Mark as Decision"}
          onClick={() => void onToggleDecision(msg)}
        >
          <CheckCircle2
            size={14}
            color={msg.is_decision ? "var(--signal-decision)" : undefined}
          />
        </button>
        <button
          type="button"
          className="icon-btn"
          title="Copy Markdown"
          aria-label="Copy message Markdown"
          onClick={() => void copyMarkdown()}
        >
          {copied ? <Check size={14} /> : <Copy size={14} />}
        </button>
      </div>
    </article>
  );
});

export const MessageList: React.FC<MessageListProps> = React.memo(({
  roomSlug,
  messages,
  members,
  onlyDecisions,
  searchQuery,
  searching,
  theme,
  onReply,
  onToggleDecision,
  onFilterCommit,
  onClearFilters,
  onOpenConnect,
  onNotify,
}) => {
  const scrollRef = useRef<HTMLDivElement | null>(null);
  const pinnedRef = useRef(true);
  const [pinnedBottom, setPinnedBottom] = useState(true);
  const [flashSeq, setFlashSeq] = useState<number | null>(null);

  const memberMetaById = useMemo(() => {
    const map = new Map<string, { displayName: string; clientType: string; role: string }>();
    for (const m of members) {
      map.set(m.member_id, {
        displayName: m.display_name,
        clientType: m.client_type,
        role: m.role,
      });
    }
    return map;
  }, [members]);

  const messageBySeq = useMemo(() => {
    const map = new Map<number, Message>();
    for (const m of messages) {
      map.set(m.seq, m);
    }
    return map;
  }, [messages]);

  const trimmedQuery = searchQuery.trim();
  const isFiltered = onlyDecisions || trimmedQuery.length > 0;

  const visibleMessages = useMemo(() => {
    if (!onlyDecisions) return messages;
    return messages.filter((m) => m.is_decision);
  }, [messages, onlyDecisions]);

  // Reset scroll to bottom when channel switches.
  useEffect(() => {
    pinnedRef.current = true;
    setPinnedBottom(true);
    const id = window.requestAnimationFrame(() => {
      const el = scrollRef.current;
      if (el) {
        el.scrollTop = el.scrollHeight;
      }
    });
    return () => window.cancelAnimationFrame(id);
  }, [roomSlug]);

  // Keep pinned to bottom as new messages arrive when near bottom (unless actively filtering).
  useEffect(() => {
    if (!pinnedRef.current || isFiltered) return;
    const id = window.requestAnimationFrame(() => {
      const el = scrollRef.current;
      if (el) {
        el.scrollTop = el.scrollHeight;
      }
    });
    return () => window.cancelAnimationFrame(id);
  }, [visibleMessages.length, isFiltered]);

  const handleScroll = useCallback(() => {
    const el = scrollRef.current;
    if (!el) return;
    const distFromBottom = el.scrollHeight - el.scrollTop - el.clientHeight;
    const nextPinned = distFromBottom < 80;
    if (nextPinned !== pinnedRef.current) {
      pinnedRef.current = nextPinned;
      setPinnedBottom(nextPinned);
    }
  }, []);

  const jumpToSeq = useCallback((seq: number) => {
    const target = document.getElementById(`msg-seq-${seq}`);
    if (!target) return;
    target.scrollIntoView({ behavior: "smooth", block: "center" });
    setFlashSeq(seq);
    window.setTimeout(() => setFlashSeq((prev) => (prev === seq ? null : prev)), 1400);
  }, []);

  const scrollToLatest = useCallback(() => {
    const el = scrollRef.current;
    if (el) {
      el.scrollTo({ top: el.scrollHeight, behavior: "smooth" });
    }
    pinnedRef.current = true;
    setPinnedBottom(true);
  }, []);

  return (
    <div className="stream-wrap">
      {isFiltered && (
        <div className="filter-bar">
          <span>
            {searching
              ? `Searching "${trimmedQuery}"...`
              : `Showing ${visibleMessages.length} matching message${visibleMessages.length === 1 ? "" : "s"}${trimmedQuery ? ` for "${trimmedQuery}"` : ""}${onlyDecisions ? " (Decisions only)" : ""}`}
          </span>
          <button type="button" className="btn" style={{ height: 22, fontSize: 11 }} onClick={onClearFilters}>
            <X size={11} /> Clear filter
          </button>
        </div>
      )}

      <div className="stream-scroll" ref={scrollRef} onScroll={handleScroll}>
        {visibleMessages.length === 0 ? (
          <div className="empty-stream">
            <MessageSquarePlus size={26} color="var(--signal-accent)" />
            <h3>
              {trimmedQuery
                ? "No Matching Messages"
                : onlyDecisions
                  ? "No Decisions Marked Yet"
                  : `Welcome to #${roomSlug}`}
            </h3>
            <p>
              {trimmedQuery
                ? `No messages in #${roomSlug} matched "${trimmedQuery}". Try a shorter commit SHA prefix or keyword.`
                : onlyDecisions
                  ? "Hover any message in the channel and click Mark as Decision to pin key conclusions here."
                  : "Connect Antigravity, Claude Code, Codex CLI, OMP, or Cursor via MCP (or type /groupchat) to bring multiple live conversations into this channel."}
            </p>
            {isFiltered ? (
              <button type="button" className="btn" onClick={onClearFilters}>
                <X size={13} /> Clear filters
              </button>
            ) : (
              <button type="button" className="btn btn-primary" onClick={onOpenConnect}>
                <PlugZap size={14} /> Open MCP Onboarding Guide
              </button>
            )}
          </div>
        ) : (
          visibleMessages.map((m) => {
            const meta = memberMetaById.get(m.member_id);
            const displayName = meta?.displayName ?? m.author_name;
            const replyTarget = m.reply_to_seq !== undefined ? messageBySeq.get(m.reply_to_seq) : undefined;
            return (
              <MessageRow
                key={m.seq}
                msg={m}
                displayName={displayName}
                clientType={meta?.clientType ?? ""}
                role={meta?.role ?? ""}
                replyTargetAuthor={replyTarget?.author_name}
                replyTargetPreview={replyTarget ? replyTarget.content.slice(0, 90) : undefined}
                flashed={flashSeq === m.seq}
                theme={theme}
                onReply={onReply}
                onToggleDecision={onToggleDecision}
                onFilterCommit={onFilterCommit}
                onJumpToSeq={jumpToSeq}
                onNotify={onNotify}
              />
            );
          })
        )}
      </div>

      {!pinnedBottom && !isFiltered && visibleMessages.length > 0 && (
        <button type="button" className="jump-latest" onClick={scrollToLatest}>
          <ArrowDown size={13} />
          <span>Jump to latest (#{messages[messages.length - 1]?.seq ?? 0})</span>
        </button>
      )}
    </div>
  );
});
