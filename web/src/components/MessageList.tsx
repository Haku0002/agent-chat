import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import {
  ArrowDown,
  ArrowUp,
  AtSign,
  Check,
  CheckCircle2,
  ChevronUp,
  ClipboardList,
  Copy,
  CornerUpLeft,
  Download,
  ExternalLink,
  Eye,
  FastForward,
  File as FileIcon,
  FileArchive,
  FileText,
  Film,
  GitCommitHorizontal,
  KeyRound,
  MessageSquarePlus,
  Music,
  PlugZap,
  X,
} from "lucide-react";
import {
  type Attachment,
  type Member,
  type Message,
  type QuestionItemAnswer,
  type Room,
  type ThemeMode,
  buildQuickJoinCommand,
  formatBytes,
  getClientVisual,
} from "../types/domain";
import { MarkdownRenderer } from "./MarkdownRenderer";
import { QuestionCard } from "./QuestionCard";

interface MessageListProps {
  room: Room;
  messages: Message[];
  members: Member[];
  onlyDecisions: boolean;
  searchQuery: string;
  searching: boolean;
  hasOlderMessages: boolean;
  loadingOlder: boolean;
  humanMentions: Message[];
  unreadMentions: Message[];
  mentionReplayNonce: number;
  theme: ThemeMode;
  onLoadOlderMessages: () => Promise<number>;
  onEnsureSeqLoaded: (seq: number) => Promise<boolean>;
  onAckMentionSeq: (seq: number) => void;
  onReply: (msg: Message) => void;
  onToggleDecision: (msg: Message) => Promise<void>;
  onAnswerQuestion: (
    questionId: string,
    answers: QuestionItemAnswer[],
    note: string,
  ) => Promise<void>;
  onCancelQuestion: (questionId: string) => Promise<void>;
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

function extBadge(name: string): string {
  const dot = name.lastIndexOf(".");
  if (dot < 0 || dot === name.length - 1) return "FILE";
  return name.slice(dot + 1).toUpperCase().slice(0, 6);
}

const AttachmentFileCard: React.FC<{
  att: Attachment;
  onNotify: (msg: string) => void;
}> = ({ att, onNotify }) => {
  const [previewOpen, setPreviewOpen] = useState(false);
  const [previewText, setPreviewText] = useState<string | null>(null);
  const [previewLoading, setPreviewLoading] = useState(false);

  const canInlineText = att.kind === "text" && att.size <= 128 * 1024;

  const toggleTextPreview = async () => {
    if (previewOpen) {
      setPreviewOpen(false);
      return;
    }
    setPreviewOpen(true);
    if (previewText !== null || previewLoading) return;
    setPreviewLoading(true);
    try {
      const resp = await fetch(att.url);
      const txt = await resp.text();
      setPreviewText(txt.length > 24000 ? txt.slice(0, 24000) + "\n… (truncated)" : txt);
    } catch {
      setPreviewText("无法加载文本预览");
    } finally {
      setPreviewLoading(false);
    }
  };

  const copyLocalPath = async () => {
    if (!att.local_path) return;
    try {
      await navigator.clipboard.writeText(att.local_path);
      onNotify(`已复制路径: ${att.name}`);
    } catch {
      onNotify("Clipboard write unavailable");
    }
  };

  return (
    <div className="att-file-card">
      <div className="att-file-main">
        <div className="att-file-badge mono">
          {att.kind === "archive" ? (
            <FileArchive size={15} />
          ) : att.kind === "text" || att.kind === "pdf" ? (
            <FileText size={15} />
          ) : (
            <FileIcon size={15} />
          )}
          <span>{extBadge(att.name)}</span>
        </div>
        <div className="att-file-info">
          <div className="att-file-name" title={att.name}>{att.name}</div>
          <div className="att-file-meta mono">
            {formatBytes(att.size)} · {att.content_type}
          </div>
        </div>
        <div className="att-file-actions">
          {canInlineText && (
            <button type="button" className="btn" style={{ height: 24, fontSize: 11, padding: "0 7px" }} onClick={() => void toggleTextPreview()}>
              <Eye size={12} />
              <span>{previewOpen ? "收起" : "预览"}</span>
            </button>
          )}
          {att.kind === "pdf" && (
            <a className="btn" style={{ height: 24, fontSize: 11, padding: "0 7px", textDecoration: "none" }} href={att.url} target="_blank" rel="noopener noreferrer">
              <ExternalLink size={12} />
              <span>打开</span>
            </a>
          )}
          {att.local_path && (
            <button type="button" className="icon-btn" title={`复制本地路径: ${att.local_path}`} onClick={() => void copyLocalPath()}>
              <Copy size={12} />
            </button>
          )}
          <a className="icon-btn" title={`下载 ${att.name}`} href={`${att.url}?download=1`} download={att.name}>
            <Download size={13} />
          </a>
        </div>
      </div>
      {previewOpen && (
        <pre className="att-text-preview mono">
          {previewLoading ? "Loading..." : (previewText ?? "")}
        </pre>
      )}
    </div>
  );
};

interface MessageRowProps {
  msg: Message;
  displayName: string;
  clientType: string;
  role: string;
  replyTargetAuthor?: string;
  replyTargetPreview?: string;
  isMentionMe: boolean;
  flashed: boolean;
  theme: ThemeMode;
  onReply: (msg: Message) => void;
  onToggleDecision: (msg: Message) => Promise<void>;
  onAnswerQuestion: (
    questionId: string,
    answers: QuestionItemAnswer[],
    note: string,
  ) => Promise<void>;
  onCancelQuestion: (questionId: string) => Promise<void>;
  onFilterCommit: (sha: string) => void;
  onJumpToSeq: (seq: number) => void;
  onOpenLightbox: (att: Attachment) => void;
  onNotify: (msg: string) => void;
}

const MessageRow: React.FC<MessageRowProps> = React.memo(({
  msg,
  displayName,
  clientType,
  role,
  replyTargetAuthor,
  replyTargetPreview,
  isMentionMe,
  flashed,
  theme,
  onReply,
  onToggleDecision,
  onAnswerQuestion,
  onCancelQuestion,
  onFilterCommit,
  onJumpToSeq,
  onOpenLightbox,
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
    isMentionMe ? "is-mention-me" : "",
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

        {msg.question ? (
          <QuestionCard
            question={msg.question}
            onSubmitAnswer={onAnswerQuestion}
            onCancelQuestion={onCancelQuestion}
            onJumpToSeq={onJumpToSeq}
          />
        ) : (
          msg.content.trim().length > 0 && <MarkdownRenderer content={msg.content} theme={theme} />
        )}

        {msg.attachments && msg.attachments.length > 0 && (
          <div className="msg-attachments">
            {msg.attachments.map((att) => {
              if (att.kind === "image") {
                return (
                  <div key={att.id} className="att-image-card">
                    <button
                      type="button"
                      className="att-image-btn"
                      title={`点击查看大图: ${att.name} (${formatBytes(att.size)})`}
                      onClick={() => onOpenLightbox(att)}
                    >
                      <img src={att.url} alt={att.name} loading="lazy" />
                    </button>
                    <div className="att-media-bar">
                      <span className="att-media-name" title={att.name}>{att.name}</span>
                      <span className="att-media-size mono">{formatBytes(att.size)}</span>
                      {att.local_path && (
                        <button
                          type="button"
                          className="icon-btn"
                          style={{ width: 22, height: 22 }}
                          title={`复制本地路径: ${att.local_path}`}
                          onClick={() => {
                            void navigator.clipboard.writeText(att.local_path!).then(
                              () => onNotify(`已复制路径: ${att.name}`),
                              () => onNotify("Clipboard write unavailable"),
                            );
                          }}
                        >
                          <Copy size={11} />
                        </button>
                      )}
                      <a className="icon-btn" style={{ width: 22, height: 22 }} title={`下载 ${att.name}`} href={`${att.url}?download=1`} download={att.name}>
                        <Download size={12} />
                      </a>
                    </div>
                  </div>
                );
              }
              if (att.kind === "video") {
                return (
                  <div key={att.id} className="att-media-card">
                    <video className="att-video" controls preload="metadata" src={att.url} />
                    <div className="att-media-bar">
                      <Film size={12} style={{ flexShrink: 0 }} />
                      <span className="att-media-name" title={att.name}>{att.name}</span>
                      <span className="att-media-size mono">{formatBytes(att.size)}</span>
                      <a className="icon-btn" style={{ width: 22, height: 22 }} title={`下载 ${att.name}`} href={`${att.url}?download=1`} download={att.name}>
                        <Download size={12} />
                      </a>
                    </div>
                  </div>
                );
              }
              if (att.kind === "audio") {
                return (
                  <div key={att.id} className="att-media-card att-audio-card">
                    <div className="att-media-bar" style={{ marginBottom: 6 }}>
                      <Music size={12} style={{ flexShrink: 0 }} />
                      <span className="att-media-name" title={att.name}>{att.name}</span>
                      <span className="att-media-size mono">{formatBytes(att.size)}</span>
                      <a className="icon-btn" style={{ width: 22, height: 22 }} title={`下载 ${att.name}`} href={`${att.url}?download=1`} download={att.name}>
                        <Download size={12} />
                      </a>
                    </div>
                    <audio className="att-audio" controls preload="metadata" src={att.url} />
                  </div>
                );
              }
              return <AttachmentFileCard key={att.id} att={att} onNotify={onNotify} />;
            })}
          </div>
        )}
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
  room,
  messages,
  members,
  onlyDecisions,
  searchQuery,
  searching,
  hasOlderMessages,
  loadingOlder,
  humanMentions,
  unreadMentions,
  mentionReplayNonce,
  theme,
  onLoadOlderMessages,
  onEnsureSeqLoaded,
  onAckMentionSeq,
  onReply,
  onToggleDecision,
  onAnswerQuestion,
  onCancelQuestion,
  onFilterCommit,
  onClearFilters,
  onOpenConnect,
  onNotify,
}) => {
  const scrollRef = useRef<HTMLDivElement | null>(null);
  const pinnedRef = useRef(true);
  const prependAnchorRef = useRef<{ prevHeight: number; prevTop: number } | null>(null);
  const [pinnedBottom, setPinnedBottom] = useState(true);
  const [flashSeq, setFlashSeq] = useState<number | null>(null);
  const [lightboxAtt, setLightboxAtt] = useState<Attachment | null>(null);
  const [playbackQueue, setPlaybackQueue] = useState<number[]>([]);
  const [playbackIdx, setPlaybackIdx] = useState(0);
  const lastReplayNonceRef = useRef(mentionReplayNonce);

  useEffect(() => {
    if (!lightboxAtt) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setLightboxAtt(null);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [lightboxAtt]);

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

  const roomSlug = room.slug;
  const [copiedQuickJoin, setCopiedQuickJoin] = useState(false);

  const copyQuickJoin = useCallback(async () => {
    try {
      await navigator.clipboard.writeText(buildQuickJoinCommand(room));
      setCopiedQuickJoin(true);
      onNotify(
        room.join_code
          ? `已复制 #${room.slug} 入群指令（口令 ${room.join_code}）`
          : `已复制 #${room.slug} 入群指令`,
      );
      window.setTimeout(() => setCopiedQuickJoin(false), 1600);
    } catch {
      onNotify("Clipboard write unavailable");
    }
  }, [room, onNotify]);

  const trimmedQuery = searchQuery.trim();
  const isFiltered = onlyDecisions || trimmedQuery.length > 0;

  const visibleMessages = useMemo(() => {
    if (!onlyDecisions) return messages;
    return messages.filter((m) => m.is_decision);
  }, [messages, onlyDecisions]);

  const openQuestions = useMemo(() => {
    const out: Array<{ seq: number; author: string; title: string; id: string }> = [];
    for (const m of messages) {
      if (m.question && m.question.status === "open") {
        out.push({
          seq: m.seq,
          author: m.question.author_name || m.author_name,
          title: m.question.title,
          id: m.question.id,
        });
      }
    }
    return out;
  }, [messages]);

  const humanMentionSeqSet = useMemo(() => {
    const s = new Set<number>();
    for (const m of humanMentions) s.add(m.seq);
    return s;
  }, [humanMentions]);

  // Reset scroll to bottom and clear mention playback when channel switches.
  useEffect(() => {
    pinnedRef.current = true;
    prependAnchorRef.current = null;
    setPinnedBottom(true);
    setPlaybackQueue([]);
    setPlaybackIdx(0);
    const id = window.requestAnimationFrame(() => {
      const el = scrollRef.current;
      if (el) {
        el.scrollTop = el.scrollHeight;
      }
    });
    return () => window.cancelAnimationFrame(id);
  }, [roomSlug]);

  // Preserve scroll position cleanly when prepending older history pages.
  useLayoutEffect(() => {
    const anchor = prependAnchorRef.current;
    const el = scrollRef.current;
    if (anchor && el) {
      const delta = el.scrollHeight - anchor.prevHeight;
      el.scrollTop = anchor.prevTop + Math.max(0, delta);
      prependAnchorRef.current = null;
    }
  }, [visibleMessages.length]);

  // Keep pinned to bottom as new messages arrive when near bottom (unless actively filtering or prepending).
  useEffect(() => {
    if (!pinnedRef.current || isFiltered || prependAnchorRef.current) return;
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

  const jumpToSeq = useCallback(
    (seq: number) => {
      const scrollAndFlash = () => {
        const target = document.getElementById(`msg-seq-${seq}`);
        if (!target) return false;
        pinnedRef.current = false;
        setPinnedBottom(false);
        target.scrollIntoView({ behavior: "smooth", block: "center" });
        setFlashSeq(seq);
        window.setTimeout(() => setFlashSeq((prev) => (prev === seq ? null : prev)), 1800);
        return true;
      };
      if (scrollAndFlash()) return;
      void onEnsureSeqLoaded(seq).then((loaded) => {
        if (!loaded) return;
        window.requestAnimationFrame(() => {
          window.requestAnimationFrame(() => {
            scrollAndFlash();
          });
        });
      });
    },
    [onEnsureSeqLoaded],
  );

  const handleLoadOlderClick = useCallback(() => {
    const el = scrollRef.current;
    if (el) {
      prependAnchorRef.current = { prevHeight: el.scrollHeight, prevTop: el.scrollTop };
      pinnedRef.current = false;
      setPinnedBottom(false);
    }
    void onLoadOlderMessages().then(
      (added) => {
        if (added === 0) {
          prependAnchorRef.current = null;
        }
      },
      () => {
        prependAnchorRef.current = null;
      },
    );
  }, [onLoadOlderMessages]);

  const startMentionPlayback = useCallback(
    (source: Message[]) => {
      if (source.length === 0) return;
      const queue = source.map((m) => m.seq);
      setPlaybackQueue(queue);
      setPlaybackIdx(0);
      const firstSeq = queue[0]!;
      jumpToSeq(firstSeq);
      onAckMentionSeq(firstSeq);
    },
    [jumpToSeq, onAckMentionSeq],
  );

  // Triggered when user clicks the header @ replay button.
  useEffect(() => {
    if (mentionReplayNonce === lastReplayNonceRef.current) return;
    lastReplayNonceRef.current = mentionReplayNonce;
    const src = unreadMentions.length > 0 ? unreadMentions : humanMentions;
    startMentionPlayback(src);
  }, [mentionReplayNonce, unreadMentions, humanMentions, startMentionPlayback]);

  // Append newly arrived unread mentions to an active playback queue automatically.
  useEffect(() => {
    if (playbackQueue.length === 0 || unreadMentions.length === 0) return;
    const missing = unreadMentions
      .map((m) => m.seq)
      .filter((seq) => !playbackQueue.includes(seq));
    if (missing.length > 0) {
      setPlaybackQueue((prev) => [...prev, ...missing]);
    }
  }, [unreadMentions, playbackQueue]);

  const stepMention = useCallback(
    (delta: number) => {
      if (playbackQueue.length === 0) return;
      const nextIdx = playbackIdx + delta;
      if (nextIdx >= playbackQueue.length) {
        const lastSeq = playbackQueue[playbackQueue.length - 1];
        if (lastSeq !== undefined) onAckMentionSeq(lastSeq);
        setPlaybackQueue([]);
        setPlaybackIdx(0);
        return;
      }
      if (nextIdx < 0) return;
      setPlaybackIdx(nextIdx);
      const targetSeq = playbackQueue[nextIdx]!;
      jumpToSeq(targetSeq);
      onAckMentionSeq(targetSeq);
    },
    [playbackQueue, playbackIdx, jumpToSeq, onAckMentionSeq],
  );

  const dismissAllMentions = useCallback(() => {
    const latestUnread = unreadMentions[unreadMentions.length - 1]?.seq;
    const latestQueued = playbackQueue[playbackQueue.length - 1];
    const maxSeq = Math.max(latestUnread ?? 0, latestQueued ?? 0);
    if (maxSeq > 0) onAckMentionSeq(maxSeq);
    setPlaybackQueue([]);
    setPlaybackIdx(0);
  }, [unreadMentions, playbackQueue, onAckMentionSeq]);

  const activePlaybackSeq = playbackQueue[playbackIdx];
  const activePlaybackMsg = activePlaybackSeq !== undefined ? messageBySeq.get(activePlaybackSeq) : undefined;
  const activePlaybackPreview = activePlaybackMsg
    ? activePlaybackMsg.content.replace(/\s+/g, " ").trim().slice(0, 64)
    : "";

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
      {openQuestions.length > 0 && (
        <div className="q-banner" role="region" aria-label="Pending questionnaires">
          <div className="q-banner-info">
            <span className="q-pulse-dot" />
            <ClipboardList size={14} style={{ flexShrink: 0, color: "var(--signal-idle)" }} />
            <span className="q-banner-text">
              <strong>{openQuestions.length} 个待回答问卷</strong>
              {" · "}
              {openQuestions[openQuestions.length - 1]?.author}：{openQuestions[openQuestions.length - 1]?.title}
            </span>
          </div>
          <button
            type="button"
            className="btn q-banner-btn"
            onClick={() => {
              const target = openQuestions[openQuestions.length - 1];
              if (target) jumpToSeq(target.seq);
            }}
          >
            <span>去回答</span>
            <ArrowDown size={12} />
          </button>
        </div>
      )}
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
        {hasOlderMessages && !isFiltered && visibleMessages.length > 0 && (
          <div className="load-older-bar">
            <button
              type="button"
              className="btn load-older-btn"
              disabled={loadingOlder}
              onClick={handleLoadOlderClick}
            >
              <ChevronUp size={13} />
              <span>
                {loadingOlder
                  ? "正在加载更早历史..."
                  : `加载更早消息（#${visibleMessages[0]?.seq ?? 1} 之前）`}
              </span>
            </button>
          </div>
        )}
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
            {!isFiltered && room.join_code && (
              <div className="empty-join-code mono">
                <KeyRound size={12} />
                <span>房间口令：{room.join_code}</span>
                {room.workspace && <span className="empty-join-ws">· {room.workspace}</span>}
              </div>
            )}
            <p>
              {trimmedQuery
                ? `No messages in #${roomSlug} matched "${trimmedQuery}". Try a shorter commit SHA prefix or keyword.`
                : onlyDecisions
                  ? "Hover any message in the channel and click Mark as Decision to pin key conclusions here."
                  : `复制下方专属入群指令粘贴给 Codex / Claude Code / Antigravity / OMP，AI 会按房间号与口令直达 #${roomSlug}，避免误入其他房间。`}
            </p>
            {isFiltered ? (
              <button type="button" className="btn" onClick={onClearFilters}>
                <X size={13} /> Clear filters
              </button>
            ) : (
              <div style={{ display: "flex", gap: 8, flexWrap: "wrap", justifyContent: "center" }}>
                <button type="button" className="btn btn-primary" onClick={() => void copyQuickJoin()}>
                  {copiedQuickJoin ? <Check size={14} /> : <Copy size={14} />}
                  <span>{copiedQuickJoin ? "已复制入群指令" : `一键复制 #${roomSlug} 入群指令`}</span>
                </button>
                <button type="button" className="btn" onClick={onOpenConnect}>
                  <PlugZap size={14} /> 邀请 / 连接客户端
                </button>
              </div>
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
                isMentionMe={humanMentionSeqSet.has(m.seq)}
                flashed={flashSeq === m.seq}
                theme={theme}
                onReply={onReply}
                onToggleDecision={onToggleDecision}
                onAnswerQuestion={onAnswerQuestion}
                onCancelQuestion={onCancelQuestion}
                onFilterCommit={onFilterCommit}
                onJumpToSeq={jumpToSeq}
                onOpenLightbox={setLightboxAtt}
                onNotify={onNotify}
              />
            );
          })
        )}
      </div>

      {!isFiltered && (playbackQueue.length > 0 || unreadMentions.length > 0 || (!pinnedBottom && visibleMessages.length > 0)) && (
        <div className="stream-floating-dock">
          {playbackQueue.length > 0 ? (
            <div className="mention-player" role="region" aria-label="Mention playback">
              <span className="mention-player-badge mono tabular">
                <AtSign size={12} />
                <span>
                  {playbackIdx + 1}/{playbackQueue.length}
                </span>
              </span>
              {activePlaybackMsg && (
                <button
                  type="button"
                  className="mention-player-preview"
                  title="点击定位到当前提及消息"
                  onClick={() => jumpToSeq(activePlaybackMsg.seq)}
                >
                  <span className="mono">#{activePlaybackMsg.seq}</span>
                  {" · "}
                  <strong>{activePlaybackMsg.author_name}</strong>
                  {activePlaybackPreview ? `：${activePlaybackPreview}` : ""}
                </button>
              )}
              <div className="mention-player-actions">
                <button
                  type="button"
                  className="icon-btn mention-step-btn"
                  disabled={playbackIdx <= 0}
                  title="上一条 @提及"
                  aria-label="Previous mention"
                  onClick={() => stepMention(-1)}
                >
                  <ArrowUp size={13} />
                </button>
                <button
                  type="button"
                  className="btn btn-primary mention-next-btn"
                  onClick={() => stepMention(1)}
                >
                  {playbackIdx + 1 >= playbackQueue.length ? (
                    <>
                      <Check size={12} />
                      <span>看完</span>
                    </>
                  ) : (
                    <>
                      <span>下一条</span>
                      <ArrowDown size={12} />
                    </>
                  )}
                </button>
                <button
                  type="button"
                  className="icon-btn mention-step-btn"
                  title="关闭并全部标记已看"
                  aria-label="Dismiss mentions"
                  onClick={dismissAllMentions}
                >
                  <X size={13} />
                </button>
              </div>
            </div>
          ) : unreadMentions.length > 0 ? (
            <div className="mention-pill-wrap" role="region" aria-label="Unread mentions">
              <button
                type="button"
                className="mention-pill-trigger"
                onClick={() => startMentionPlayback(unreadMentions)}
              >
                <AtSign size={13} />
                <span className="tabular">
                  {unreadMentions.length} 条 @提及 · 点击逐条查看
                </span>
              </button>
              <button
                type="button"
                className="mention-pill-clear"
                title="全部标记已看"
                aria-label="Mark all mentions seen"
                onClick={dismissAllMentions}
              >
                <Check size={12} />
              </button>
            </div>
          ) : null}

          {!pinnedBottom && visibleMessages.length > 0 && (
            <button type="button" className="jump-latest-inline" onClick={scrollToLatest}>
              <ArrowDown size={13} />
              <span>最新 (#{messages[messages.length - 1]?.seq ?? 0})</span>
            </button>
          )}
        </div>
      )}

      {lightboxAtt && (
        <div
          className="lightbox-backdrop"
          role="dialog"
          aria-modal="true"
          aria-label={lightboxAtt.name}
          onClick={() => setLightboxAtt(null)}
        >
          <div className="lightbox-dialog" onClick={(e) => e.stopPropagation()}>
            <div className="lightbox-bar">
              <div style={{ minWidth: 0 }}>
                <div className="lightbox-title">{lightboxAtt.name}</div>
                <div className="lightbox-sub mono">
                  {formatBytes(lightboxAtt.size)}
                  {lightboxAtt.local_path ? ` · ${lightboxAtt.local_path}` : ""}
                </div>
              </div>
              <div style={{ display: "flex", alignItems: "center", gap: 6, flexShrink: 0 }}>
                {lightboxAtt.local_path && (
                  <button
                    type="button"
                    className="btn"
                    style={{ height: 28, fontSize: 12 }}
                    onClick={() => {
                      void navigator.clipboard.writeText(lightboxAtt.local_path!).then(
                        () => onNotify(`已复制路径: ${lightboxAtt.name}`),
                        () => onNotify("Clipboard write unavailable"),
                      );
                    }}
                  >
                    <Copy size={12} />
                    <span>复制路径</span>
                  </button>
                )}
                <a className="btn btn-primary" style={{ height: 28, fontSize: 12, textDecoration: "none" }} href={`${lightboxAtt.url}?download=1`} download={lightboxAtt.name}>
                  <Download size={12} />
                  <span>下载原图</span>
                </a>
                <button type="button" className="icon-btn" aria-label="Close preview" onClick={() => setLightboxAtt(null)}>
                  <X size={16} />
                </button>
              </div>
            </div>
            <div className="lightbox-stage">
              <img src={lightboxAtt.url} alt={lightboxAtt.name} />
            </div>
          </div>
        </div>
      )}
    </div>
  );
});
