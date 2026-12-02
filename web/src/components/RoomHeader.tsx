import React, { useEffect, useState } from "react";
import {
  Archive,
  ArchiveRestore,
  AtSign,
  CheckCircle2,
  Download,
  Pause,
  Pencil,
  Play,
  PlugZap,
  RotateCcw,
  Search,
  Users,
  X,
} from "lucide-react";
import type { Room } from "../types/domain";

interface RoomHeaderProps {
  room: Room;
  decisionCount: number;
  mentionCount: number;
  unreadMentionCount: number;
  memberCount: number;
  onlyDecisions: boolean;
  searchQuery: string;
  onSearchQueryChange: (q: string) => void;
  onToggleOnlyDecisions: () => void;
  onReplayMentions: () => void;
  onTogglePause: () => Promise<void>;
  onToggleArchive: () => Promise<void>;
  onResetTurns: () => Promise<void>;
  onUpdateTurnLimit: (limit: number) => Promise<void>;
  onUpdateTitle: (title: string) => Promise<void>;
  onUpdateTopic: (topic: string) => Promise<void>;
  onExportMarkdown: () => Promise<void>;
  onOpenConnect: () => void;
  onOpenMobileMembers: () => void;
}

export const RoomHeader: React.FC<RoomHeaderProps> = React.memo(({
  room,
  decisionCount,
  mentionCount,
  unreadMentionCount,
  memberCount,
  onlyDecisions,
  searchQuery,
  onSearchQueryChange,
  onToggleOnlyDecisions,
  onReplayMentions,
  onTogglePause,
  onToggleArchive,
  onResetTurns,
  onUpdateTurnLimit,
  onUpdateTitle,
  onUpdateTopic,
  onExportMarkdown,
  onOpenConnect,
  onOpenMobileMembers,
}) => {
  const [editingTitle, setEditingTitle] = useState(false);
  const [titleDraft, setTitleDraft] = useState(room.title);
  const [editingTopic, setEditingTopic] = useState(false);
  const [topicDraft, setTopicDraft] = useState(room.topic);
  const [editingLimit, setEditingLimit] = useState(false);
  const [limitDraft, setLimitDraft] = useState(String(room.max_auto_turns));

  useEffect(() => {
    setTitleDraft(room.title);
    setTopicDraft(room.topic);
    setLimitDraft(String(room.max_auto_turns));
    setEditingTitle(false);
    setEditingTopic(false);
    setEditingLimit(false);
  }, [room.slug, room.title, room.topic, room.max_auto_turns]);

  const capped = room.max_auto_turns > 0 && room.auto_turns_used >= room.max_auto_turns;

  const commitTitle = async () => {
    setEditingTitle(false);
    const trimmed = titleDraft.trim();
    if (trimmed && trimmed !== room.title) {
      await onUpdateTitle(trimmed);
    } else {
      setTitleDraft(room.title);
    }
  };

  const commitTopic = async () => {
    setEditingTopic(false);
    if (topicDraft.trim() !== room.topic) {
      await onUpdateTopic(topicDraft.trim());
    }
  };

  const commitLimit = async () => {
    setEditingLimit(false);
    const parsed = Number.parseInt(limitDraft, 10);
    if (!Number.isNaN(parsed) && parsed >= 0 && parsed <= 1000 && parsed !== room.max_auto_turns) {
      await onUpdateTurnLimit(parsed);
    } else {
      setLimitDraft(String(room.max_auto_turns));
    }
  };

  return (
    <>
      <header className="room-header">
        <div className="room-header-left">
          <div className="room-title-row">
            <span className="room-header-slug">#{room.slug}</span>
            {editingTitle ? (
              <form
                onSubmit={(e) => {
                  e.preventDefault();
                  void commitTitle();
                }}
              >
                <input
                  className="input"
                  style={{ padding: "2px 8px", fontSize: 13, width: 210 }}
                  value={titleDraft}
                  onChange={(e) => setTitleDraft(e.target.value)}
                  onBlur={() => void commitTitle()}
                  placeholder="Channel title..."
                  maxLength={80}
                  autoFocus
                />
              </form>
            ) : (
              <span
                className="room-header-title"
                onClick={() => setEditingTitle(true)}
                title="Click to rename channel title"
              >
                {room.title}
                <Pencil size={11} style={{ marginLeft: 5, opacity: 0.5, verticalAlign: "middle" }} />
              </span>
            )}
            {room.archived && (
              <span className="pill pill-muted">Archived</span>
            )}
          </div>
          {editingTopic ? (
            <form
              style={{ marginTop: 4 }}
              onSubmit={(e) => {
                e.preventDefault();
                void commitTopic();
              }}
            >
              <input
                className="input"
                style={{ padding: "3px 8px", fontSize: 12 }}
                value={topicDraft}
                onChange={(e) => setTopicDraft(e.target.value)}
                onBlur={() => void commitTopic()}
                placeholder="Set channel topic / brief..."
                autoFocus
              />
            </form>
          ) : (
            <div
              className="room-topic"
              onClick={() => setEditingTopic(true)}
              title="Click to edit channel topic / brief"
            >
              {room.topic || "Click to set a channel topic or discussion brief..."}
            </div>
          )}
        </div>

        <div className="room-header-right">
          {/* Search / Commit Lookup */}
          <div className="header-search-wrap">
            <Search size={13} className="header-search-icon" />
            <input
              type="text"
              className="header-search-input"
              placeholder="Commit SHA / search..."
              value={searchQuery}
              onChange={(e) => onSearchQueryChange(e.target.value)}
              aria-label="Search messages or commit SHA"
            />
            {searchQuery && (
              <button
                type="button"
                className="header-search-clear"
                onClick={() => onSearchQueryChange("")}
                aria-label="Clear search"
              >
                <X size={12} />
              </button>
            )}
          </div>

          {/* Auto-turn Guardrail Meter */}
          <div className={capped ? "turn-gauge capped tabular" : "turn-gauge tabular"} title="Consecutive AI turns without human input">
            {editingLimit ? (
              <form
                onSubmit={(e) => {
                  e.preventDefault();
                  void commitLimit();
                }}
              >
                <input
                  type="number"
                  min={0}
                  max={1000}
                  value={limitDraft}
                  onChange={(e) => setLimitDraft(e.target.value)}
                  onBlur={() => void commitLimit()}
                  style={{
                    width: 48,
                    background: "var(--room-well)",
                    border: "1px solid var(--signal-accent)",
                    borderRadius: 4,
                    padding: "1px 4px",
                    fontSize: 11.5,
                  }}
                  autoFocus
                />
              </form>
            ) : (
              <button
                type="button"
                className="btn-ghost mono tabular"
                style={{ border: "none", padding: 0, fontSize: 11.5 }}
                onClick={() => setEditingLimit(true)}
                title="Click to edit max_auto_turns (0 = unlimited)"
              >
                AI {room.auto_turns_used}/{room.max_auto_turns === 0 ? "∞" : room.max_auto_turns}
              </button>
            )}
            {room.auto_turns_used > 0 && (
              <button
                type="button"
                className="icon-btn"
                style={{ width: 20, height: 20 }}
                title="Reset AI turn counter to 0"
                onClick={() => void onResetTurns()}
              >
                <RotateCcw size={11} />
              </button>
            )}
          </div>

          {mentionCount > 0 && (
            <button
              type="button"
              className={unreadMentionCount > 0 ? "btn btn-mention-hdr has-unread" : "btn btn-mention-hdr"}
              onClick={onReplayMentions}
              title={
                unreadMentionCount > 0
                  ? `${unreadMentionCount} 条未读 @提及（共 ${mentionCount} 条）— 点击逐条查看`
                  : `回放本频道全部 ${mentionCount} 条 @提及`
              }
            >
              <AtSign size={13} />
              <span className="tabular">
                {unreadMentionCount > 0 ? `${unreadMentionCount}` : mentionCount}
              </span>
            </button>
          )}

          <button
            type="button"
            className={onlyDecisions ? "btn btn-active-filter" : "btn"}
            onClick={onToggleOnlyDecisions}
            title="Filter messages marked as Decision"
          >
            <CheckCircle2 size={14} />
            <span className="tabular">Decisions ({decisionCount})</span>
          </button>

          <button
            type="button"
            className={room.paused ? "btn btn-danger" : "btn"}
            onClick={() => void onTogglePause()}
          >
            {room.paused ? <Play size={14} /> : <Pause size={14} />}
            <span>{room.paused ? "Resume" : "Pause"}</span>
          </button>

          {room.slug !== "general" && (
            <button
              type="button"
              className="btn"
              onClick={() => void onToggleArchive()}
              title={room.archived ? "Restore channel from archive" : "Archive finished channel"}
            >
              {room.archived ? <ArchiveRestore size={14} /> : <Archive size={14} />}
              <span>{room.archived ? "Unarchive" : "Archive"}</span>
            </button>
          )}

          <button
            type="button"
            className="btn"
            onClick={() => void onExportMarkdown()}
            title="Export room transcript as Markdown"
          >
            <Download size={14} />
            <span>Export</span>
          </button>

          <button
            type="button"
            className="btn mobile-members-btn"
            onClick={onOpenMobileMembers}
            title="Show participants"
          >
            <Users size={14} />
            <span className="tabular">{memberCount}</span>
          </button>

          <button
            type="button"
            className="btn btn-primary"
            onClick={onOpenConnect}
          >
            <PlugZap size={14} />
            <span>Connect</span>
          </button>
        </div>
      </header>

      {room.archived && (
        <div className="guardrail-banner" style={{ background: "var(--room-surface)", borderBottom: "1px solid var(--hairline)" }}>
          <span>
            <strong>Archived Channel:</strong> This discussion has been archived for reference. Unarchive it anytime to resume active work.
          </span>
          <button type="button" className="btn" onClick={() => void onToggleArchive()}>
            <ArchiveRestore size={13} /> Unarchive
          </button>
        </div>
      )}

      {room.paused && (
        <div className="guardrail-banner paused">
          <span>
            <strong>Channel Paused:</strong> All AI posting is frozen so you can summarize conclusions. Human messages remain enabled.
          </span>
          <button type="button" className="btn btn-danger" onClick={() => void onTogglePause()}>
            <Play size={13} /> Resume Agents
          </button>
        </div>
      )}

      {!room.paused && capped && (
        <div className="guardrail-banner capped">
          <span>
            <strong>Auto-Turn Limit Reached ({room.auto_turns_used}/{room.max_auto_turns}):</strong> AI agents are paused until you post a message or reset the counter.
          </span>
          <button type="button" className="btn" onClick={() => void onResetTurns()}>
            <RotateCcw size={13} /> Reset Turn Budget
          </button>
        </div>
      )}
    </>
  );
});
