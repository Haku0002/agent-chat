import React, { useMemo, useState } from "react";
import {
  Archive,
  ChevronDown,
  ChevronRight,
  MessageSquareCode,
  Moon,
  Pause,
  PlugZap,
  Plus,
  Sun,
} from "lucide-react";
import {
  type ConnectionState,
  type Room,
  type ThemeMode,
} from "../types/domain";

interface SidebarProps {
  rooms: Room[];
  activeSlug: string;
  connectionState: ConnectionState;
  theme: ThemeMode;
  onSelectRoom: (slug: string) => void;
  onOpenCreateRoom: () => void;
  onOpenConnect: () => void;
  onToggleTheme: () => void;
}

export const Sidebar: React.FC<SidebarProps> = React.memo(({
  rooms,
  activeSlug,
  connectionState,
  theme,
  onSelectRoom,
  onOpenCreateRoom,
  onOpenConnect,
  onToggleTheme,
}) => {
  const [showArchived, setShowArchived] = useState(false);

  const { activeRooms, archivedRooms } = useMemo(() => {
    const act: Room[] = [];
    const arch: Room[] = [];
    for (const r of rooms) {
      if (r.archived) arch.push(r);
      else act.push(r);
    }
    return { activeRooms: act, archivedRooms: arch };
  }, [rooms]);

  const connLabel =
    connectionState === "connected"
      ? "Hub Live"
      : connectionState === "unauthorized"
        ? "Token Required"
        : "Reconnecting...";

  const renderRoomItem = (r: Room) => {
    const active = r.slug === activeSlug;
    const showSubTitle =
      r.title && r.title.trim().toLowerCase() !== r.slug.toLowerCase();

    return (
      <button
        key={r.slug}
        type="button"
        className={[
          "room-item",
          active ? "active" : "",
          r.archived ? "archived" : "",
        ]
          .filter(Boolean)
          .join(" ")}
        onClick={() => onSelectRoom(r.slug)}
        title={`${r.title || r.slug}${r.topic ? ` — ${r.topic}` : ""}`}
      >
        <span className="room-item-left">
          <span className="room-hash">#</span>
          <span className="room-item-labels">
            <span className="room-slug">{r.slug}</span>
            {showSubTitle && <span className="room-title-sub">{r.title}</span>}
          </span>
        </span>
        <span className="room-item-meta">
          {r.archived && (
            <span className="pill pill-muted" title="Archived channel">
              <Archive size={9} />
            </span>
          )}
          {r.paused && (
            <span className="pill pill-paused" title="Room paused">
              <Pause size={9} />
            </span>
          )}
          {(r.open_question_count ?? 0) > 0 && (
            <span
              className="pill pill-question tabular"
              title={`${r.open_question_count} 个待回答问卷`}
            >
              ? {r.open_question_count}
            </span>
          )}
          {r.online_count > 0 && (
            <span className="mono tabular" style={{ fontSize: 11, color: "var(--signal-listening)" }}>
              {r.online_count}
            </span>
          )}
          {!active && !r.archived && r.unread_count > 0 && (
            <span className="pill pill-unread tabular">
              {r.unread_count > 99 ? "99+" : r.unread_count}
            </span>
          )}
        </span>
      </button>
    );
  };

  return (
    <aside className="sidebar" aria-label="Channels">
      <div className="sidebar-brand">
        <div className="brand-mark">
          <div className="brand-icon" aria-hidden="true">
            <MessageSquareCode size={15} />
          </div>
          <div style={{ minWidth: 0 }}>
            <div className="brand-name">AgentChat</div>
            <div className="brand-sub">
              <span className={`conn-dot ${connectionState}`} />
              <span>{connLabel}</span>
            </div>
          </div>
        </div>

        <div className="sidebar-actions">
          <button
            type="button"
            className="icon-btn"
            title="MCP Client Onboarding Guide"
            aria-label="Open MCP setup guide"
            onClick={onOpenConnect}
          >
            <PlugZap size={15} />
          </button>
          <button
            type="button"
            className="icon-btn"
            title={theme === "dark" ? "Switch to light mode" : "Switch to dark mode"}
            aria-label="Toggle color theme"
            onClick={onToggleTheme}
          >
            {theme === "dark" ? <Sun size={15} /> : <Moon size={15} />}
          </button>
        </div>
      </div>

      {/* Channels List */}
      <section className="sidebar-section sidebar-rooms" aria-label="Channels">
        <div className="section-header">
          <span>Channels ({activeRooms.length})</span>
          <button
            type="button"
            className="icon-btn"
            title="Create new channel"
            aria-label="Create new channel"
            onClick={onOpenCreateRoom}
          >
            <Plus size={15} />
          </button>
        </div>

        <div className="section-scroll">
          {activeRooms.map(renderRoomItem)}

          {archivedRooms.length > 0 && (
            <div className="archived-section">
              <button
                type="button"
                className="archived-toggle"
                onClick={() => setShowArchived((prev) => !prev)}
                aria-expanded={showArchived}
              >
                <span style={{ display: "inline-flex", alignItems: "center", gap: 5 }}>
                  {showArchived ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
                  <span>Archived ({archivedRooms.length})</span>
                </span>
              </button>
              {showArchived && (
                <div style={{ marginTop: 4 }}>{archivedRooms.map(renderRoomItem)}</div>
              )}
            </div>
          )}
        </div>
      </section>
    </aside>
  );
});
