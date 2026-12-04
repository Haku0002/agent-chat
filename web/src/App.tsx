import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  APIError,
  RoomSocket,
  api,
  getStoredNickname,
  setStoredNickname,
  setStoredToken,
} from "./api/client";
import {
  type Attachment,
  type ConnectionState,
  type Member,
  type Message,
  type PostableKind,
  type QuestionItemAnswer,
  type Room,
  type ServerMeta,
  type ThemeMode,
  type TypingEvent,
  type WSEvent,
  isMessageMentioningHuman,
} from "./types/domain";
import { Sidebar } from "./components/Sidebar";
import { MembersPanel } from "./components/MembersPanel";
import { RoomHeader } from "./components/RoomHeader";
import { MessageList } from "./components/MessageList";
import { Composer } from "./components/Composer";
import { ConnectModal } from "./components/ConnectModal";
import { CreateRoomModal } from "./components/CreateRoomModal";
import { DivergenceModal } from "./components/DivergenceModal";
import { TokenGateModal } from "./components/TokenGateModal";

function upsertRoom(rooms: Room[], updated: Room): Room[] {
  const idx = rooms.findIndex((r) => r.slug === updated.slug);
  const next = idx >= 0 ? rooms.map((r, i) => (i === idx ? updated : r)) : [updated, ...rooms];
  return [...next].sort(
    (a, b) =>
      Number(a.archived) - Number(b.archived) ||
      b.updated_at.localeCompare(a.updated_at) ||
      a.slug.localeCompare(b.slug),
  );
}

const STATUS_ORDER: Record<string, number> = {
  listening: 0,
  working: 1,
  thinking: 2,
  online: 3,
  idle: 4,
  offline: 5,
};

function upsertMember(members: Member[], updated: Member): Member[] {
  const idx = members.findIndex((m) => m.member_id === updated.member_id);
  if (idx >= 0) {
    const existing = members[idx]!;
    if (
      existing.display_name === updated.display_name &&
      existing.role === updated.role &&
      existing.status === updated.status &&
      existing.muted === updated.muted &&
      existing.conversation_ref === updated.conversation_ref &&
      existing.workspace === updated.workspace &&
      existing.last_read_seq === updated.last_read_seq
    ) {
      return members;
    }
  }
  const next = idx >= 0 ? members.map((m, i) => (i === idx ? updated : m)) : [...members, updated];
  return [...next].sort((a, b) => {
    if (a.is_human !== b.is_human) return a.is_human ? -1 : 1;
    const sa = STATUS_ORDER[a.status] ?? 5;
    const sb = STATUS_ORDER[b.status] ?? 5;
    if (sa !== sb) return sa - sb;
    return a.joined_at.localeCompare(b.joined_at);
  });
}

function upsertMessage(messages: Message[], updated: Message): Message[] {
  const idx = messages.findIndex((m) => m.seq === updated.seq);
  if (idx >= 0) {
    return messages.map((m, i) => (i === idx ? updated : m));
  }
  const next = [...messages, updated];
  next.sort((a, b) => a.seq - b.seq);
  return next;
}

function mergeMessages(existing: Message[], incoming: Message[]): Message[] {
  if (existing.length === 0) return incoming;
  if (incoming.length === 0) return existing;
  const bySeq = new Map<number, Message>();
  for (const m of existing) bySeq.set(m.seq, m);
  for (const m of incoming) bySeq.set(m.seq, m);
  return Array.from(bySeq.values()).sort((a, b) => a.seq - b.seq);
}

function readAckMentionSeq(slug: string): number | null {
  try {
    const raw = window.localStorage.getItem(`agentchat_ack_mention_seq_${slug}`);
    if (raw === null) return null;
    const n = Number.parseInt(raw, 10);
    return Number.isFinite(n) && n >= 0 ? n : null;
  } catch {
    return null;
  }
}

function writeAckMentionSeq(slug: string, seq: number): void {
  try {
    window.localStorage.setItem(`agentchat_ack_mention_seq_${slug}`, String(Math.max(0, seq)));
  } catch {
    // Ignore storage quota errors.
  }
}

export const App: React.FC = () => {
  const [theme, setTheme] = useState<ThemeMode>(() => {
    try {
      return window.localStorage.getItem("agentroom_theme") === "light" ? "light" : "dark";
    } catch {
      return "dark";
    }
  });
  const [humanNickname, setHumanNickname] = useState<string>(() => getStoredNickname());
  const [rooms, setRooms] = useState<Room[]>([]);
  const [activeSlug, setActiveSlug] = useState<string>("general");
  const [members, setMembers] = useState<Member[]>([]);
  const [messages, setMessages] = useState<Message[]>([]);
  const [hasOlderMessages, setHasOlderMessages] = useState(false);
  const [loadingOlder, setLoadingOlder] = useState(false);
  const [ackMentionSeq, setAckMentionSeq] = useState<number>(0);
  const [mentionReplayNonce, setMentionReplayNonce] = useState<number>(0);
  const [typingMap, setTypingMap] = useState<Record<string, TypingEvent>>({});
  const [typingTick, setTypingTick] = useState<number>(() => Date.now());
  const [meta, setMeta] = useState<ServerMeta | null>(null);
  const [connectionState, setConnectionState] = useState<ConnectionState>("connecting");
  const [needsToken, setNeedsToken] = useState(false);

  const [onlyDecisions, setOnlyDecisions] = useState(false);
  const [searchQuery, setSearchQuery] = useState("");
  const [searchResults, setSearchResults] = useState<Message[] | null>(null);
  const [searching, setSearching] = useState(false);
  const [replyTo, setReplyTo] = useState<Message | null>(null);
  const [sending, setSending] = useState(false);
  const [pendingAttachments, setPendingAttachments] = useState<Attachment[]>([]);
  const [uploadingFiles, setUploadingFiles] = useState(false);
  const [dragActive, setDragActive] = useState(false);
  const dragDepthRef = useRef(0);

  const [showConnect, setShowConnect] = useState(false);
  const [showCreateRoom, setShowCreateRoom] = useState(false);
  const [showDivergence, setShowDivergence] = useState(false);
  const [mobileMembersOpen, setMobileMembersOpen] = useState(false);
  const [toast, setToast] = useState<string | null>(null);

  const activeSlugRef = useRef(activeSlug);
  activeSlugRef.current = activeSlug;
  const messagesRef = useRef(messages);
  messagesRef.current = messages;
  const hasOlderRef = useRef(hasOlderMessages);
  hasOlderRef.current = hasOlderMessages;
  const humanNicknameRef = useRef(humanNickname);
  humanNicknameRef.current = humanNickname;
  const socketRef = useRef<RoomSocket | null>(null);
  const toastTimerRef = useRef<number | null>(null);
  const markReadTimerRef = useRef<number | null>(null);
  const pendingReadRef = useRef<{ slug: string; seq: number }>({ slug: "", seq: 0 });
  const lastSyncedReadRef = useRef<Record<string, number>>({});

  const notify = useCallback((msg: string, durationMs = 2400) => {
    setToast(msg);
    if (toastTimerRef.current !== null) {
      window.clearTimeout(toastTimerRef.current);
    }
    toastTimerRef.current = window.setTimeout(() => setToast(null), durationMs);
  }, []);

  useEffect(() => {
    document.documentElement.setAttribute("data-theme", theme);
    try {
      window.localStorage.setItem("agentroom_theme", theme);
    } catch {
      // Ignore storage error.
    }
  }, [theme]);

  // Debounced cursor update so message bursts don't storm SQLite writes or WebSocket events.
  const scheduleMarkHumanRead = useCallback((slug: string, seq: number) => {
    if (seq <= 0) return;
    if ((lastSyncedReadRef.current[slug] ?? 0) >= seq) return;
    pendingReadRef.current = { slug, seq };
    if (markReadTimerRef.current !== null) {
      window.clearTimeout(markReadTimerRef.current);
    }
    markReadTimerRef.current = window.setTimeout(() => {
      markReadTimerRef.current = null;
      const target = pendingReadRef.current;
      if (!target.slug || target.seq <= 0) return;
      if ((lastSyncedReadRef.current[target.slug] ?? 0) >= target.seq) return;
      lastSyncedReadRef.current[target.slug] = target.seq;
      void api.updateRoom(target.slug, { human_last_read_seq: target.seq }).catch(() => {
        // Non-critical cursor update.
      });
    }, 350);
  }, []);

  const loadRoomData = useCallback(
    async (slug: string) => {
      try {
        const [{ room, members: roomMembers, typing: activeTyping }, msgRes] = await Promise.all([
          api.listMembers(slug),
          api.readMessages(slug, { tail: true, limit: 200, includePasses: true }),
        ]);
        if (activeSlugRef.current !== slug) return;
        setRooms((prev) => upsertRoom(prev, room));
        setMembers(roomMembers);
        const alreadyInRoom = messagesRef.current.length > 0 && messagesRef.current[0]?.room_slug === slug;
        const prevLastSeq = alreadyInRoom ? (messagesRef.current[messagesRef.current.length - 1]?.seq ?? 0) : 0;
        const incomingFirstSeq = msgRes.messages[0]?.seq ?? 0;
        const contiguous = alreadyInRoom && (incomingFirstSeq === 0 || incomingFirstSeq <= prevLastSeq + 1);
        if (contiguous) {
          const merged = mergeMessages(messagesRef.current, msgRes.messages);
          setMessages(merged);
          setHasOlderMessages(msgRes.has_more && (merged[0]?.seq ?? 1) > 1);
        } else {
          setMessages(msgRes.messages);
          setHasOlderMessages(msgRes.has_more);
        }

        const storedAck = readAckMentionSeq(slug);
        if (storedAck !== null) {
          setAckMentionSeq(storedAck);
        } else {
          let lastHumanSeq = 0;
          for (const m of msgRes.messages) {
            if (m.author_is_human && m.seq > lastHumanSeq) {
              lastHumanSeq = m.seq;
            }
          }
          setAckMentionSeq(lastHumanSeq);
          writeAckMentionSeq(slug, lastHumanSeq);
        }

        const nextTyping: Record<string, TypingEvent> = {};
        for (const t of activeTyping ?? []) {
          if (t.typing && t.member_id) {
            nextTyping[t.member_id] = t;
          }
        }
        setTypingMap(nextTyping);
        // Treat backend human member's display_name as the authoritative nickname across tabs.
        const humanMember = roomMembers.find((m) => m.is_human);
        if (humanMember && humanMember.display_name && humanMember.display_name !== "Human") {
          setHumanNickname((cur) => {
            if (cur !== humanMember.display_name) {
              setStoredNickname(humanMember.display_name);
              return humanMember.display_name;
            }
            return cur;
          });
        }
        if (room.latest_seq > room.human_last_read_seq) {
          scheduleMarkHumanRead(slug, room.latest_seq);
        }
      } catch (err: unknown) {
        if (err instanceof APIError && err.status === 401) {
          setNeedsToken(true);
          setConnectionState("unauthorized");
        }
      }
    },
    [scheduleMarkHumanRead],
  );

  const handleLoadOlderMessages = useCallback(async (): Promise<number> => {
    const slug = activeSlugRef.current;
    const cur = messagesRef.current;
    const oldestSeq = cur[0]?.seq ?? 0;
    if (!slug || oldestSeq <= 1 || !hasOlderRef.current || loadingOlder) return 0;
    setLoadingOlder(true);
    try {
      const older = await api.readMessages(slug, {
        beforeSeq: oldestSeq,
        limit: 200,
        includePasses: true,
      });
      if (activeSlugRef.current !== slug) return 0;
      setMessages((prev) => mergeMessages(prev, older.messages));
      setHasOlderMessages(older.has_more);
      return older.messages.length;
    } catch (err: unknown) {
      notify(err instanceof Error ? err.message : "加载更早消息失败");
      return 0;
    } finally {
      setLoadingOlder(false);
    }
  }, [loadingOlder, notify]);

  const handleEnsureSeqLoaded = useCallback(async (targetSeq: number): Promise<boolean> => {
    const slug = activeSlugRef.current;
    if (!slug || targetSeq <= 0) return false;
    let cur = messagesRef.current;
    if (cur.some((m) => m.seq === targetSeq)) return true;
    let oldestSeq = cur[0]?.seq ?? 0;
    let canLoad = hasOlderRef.current;
    let pages = 0;
    while (canLoad && oldestSeq > targetSeq && pages < 10) {
      pages += 1;
      const older = await api.readMessages(slug, {
        beforeSeq: oldestSeq,
        limit: 200,
        includePasses: true,
      });
      if (activeSlugRef.current !== slug) return false;
      cur = mergeMessages(cur, older.messages);
      messagesRef.current = cur;
      setMessages(cur);
      canLoad = older.has_more;
      hasOlderRef.current = canLoad;
      setHasOlderMessages(canLoad);
      if (older.messages.length === 0) break;
      oldestSeq = cur[0]?.seq ?? 0;
      if (cur.some((m) => m.seq === targetSeq)) return true;
    }
    return cur.some((m) => m.seq === targetSeq);
  }, []);

  const bootstrap = useCallback(async () => {
    try {
      const [serverMeta, roomList] = await Promise.all([api.getMeta(), api.listRooms(true)]);
      setMeta(serverMeta);
      setRooms(roomList);
      setNeedsToken(false);

      const currentExists = roomList.some((r) => r.slug === activeSlugRef.current);
      const targetSlug = currentExists
        ? activeSlugRef.current
        : (roomList[0]?.slug ?? "general");
      setActiveSlug(targetSlug);
      activeSlugRef.current = targetSlug;
      await loadRoomData(targetSlug);
    } catch (err: unknown) {
      if (err instanceof APIError && err.status === 401) {
        setNeedsToken(true);
        setConnectionState("unauthorized");
      }
    }
  }, [loadRoomData]);

  // Initial load + WebSocket subscription.
  useEffect(() => {
    void bootstrap();

    const handleEvent = (ev: WSEvent) => {
      switch (ev.type) {
        case "snapshot":
          setRooms(ev.payload.rooms);
          if (activeSlugRef.current) {
            void loadRoomData(activeSlugRef.current);
          }
          break;
        case "room.created":
        case "room.updated":
          setRooms((prev) => upsertRoom(prev, ev.payload));
          break;
        case "room.deleted":
          setRooms((prev) => prev.filter((r) => r.slug !== ev.payload.slug));
          if (activeSlugRef.current === ev.payload.slug) {
            setActiveSlug("general");
          }
          break;
        case "member.joined":
        case "member.updated":
          if (ev.room_slug === activeSlugRef.current) {
            setMembers((prev) => upsertMember(prev, ev.payload));
            if (ev.payload.status === "offline") {
              setTypingMap((prev) => {
                if (!prev[ev.payload.member_id]) return prev;
                const next = { ...prev };
                delete next[ev.payload.member_id];
                return next;
              });
            }
            if (ev.payload.is_human && ev.payload.display_name && ev.payload.display_name !== "Human") {
              setHumanNickname((cur) => {
                if (cur !== ev.payload.display_name) {
                  setStoredNickname(ev.payload.display_name);
                  return ev.payload.display_name;
                }
                return cur;
              });
            }
          }
          break;
        case "member.removed":
          if (ev.room_slug === activeSlugRef.current) {
            setMembers((prev) => prev.filter((m) => m.member_id !== ev.payload.member_id));
            setTypingMap((prev) => {
              if (!prev[ev.payload.member_id]) return prev;
              const next = { ...prev };
              delete next[ev.payload.member_id];
              return next;
            });
          }
          break;
        case "member.typing":
          if (ev.room_slug === activeSlugRef.current) {
            const te = ev.payload;
            setTypingMap((prev) => {
              if (te.typing) {
                return { ...prev, [te.member_id]: te };
              }
              if (!prev[te.member_id]) return prev;
              const next = { ...prev };
              delete next[te.member_id];
              return next;
            });
            if (te.typing) {
              setTypingTick(Date.now());
            }
          }
          break;
        case "member.wake_failed":
          notify(`唤醒 ${ev.payload.display_name} 失败（#${ev.room_slug}）：${ev.payload.error}`, 7000);
          break;
        case "message.created":
          if (ev.room_slug === activeSlugRef.current) {
            setMessages((prev) => upsertMessage(prev, ev.payload));
            setTypingMap((prev) => {
              if (!prev[ev.payload.member_id]) return prev;
              const next = { ...prev };
              delete next[ev.payload.member_id];
              return next;
            });
            scheduleMarkHumanRead(ev.room_slug, ev.payload.seq);
          }
          break;
        case "message.updated":
          if (ev.room_slug === activeSlugRef.current) {
            setMessages((prev) => upsertMessage(prev, ev.payload));
          }
          break;
        case "question.created":
          if (ev.room_slug === activeSlugRef.current) {
            setMessages((prev) =>
              prev.map((m) =>
                m.seq === ev.payload.message_seq ? { ...m, question: ev.payload, question_id: ev.payload.id } : m,
              ),
            );
          }
          notify(`新问卷（#${ev.room_slug}）· ${ev.payload.author_name}：${ev.payload.title}`);
          break;
        case "question.updated":
          if (ev.room_slug === activeSlugRef.current) {
            setMessages((prev) =>
              prev.map((m) =>
                m.seq === ev.payload.message_seq || m.question_id === ev.payload.id
                  ? { ...m, question: ev.payload, question_id: ev.payload.id }
                  : m,
              ),
            );
          }
          break;
      }
    };

    const socket = new RoomSocket({
      onEvent: handleEvent,
      onStateChange: (state) => {
        setConnectionState((prev) => (prev === "unauthorized" ? prev : state));
      },
    });
    socketRef.current = socket;
    socket.connect();

    return () => {
      socket.close();
      socketRef.current = null;
      if (markReadTimerRef.current !== null) {
        window.clearTimeout(markReadTimerRef.current);
      }
    };
  }, [bootstrap, loadRoomData, notify, scheduleMarkHumanRead]);

  useEffect(() => {
    setTypingMap({});
    setPendingAttachments([]);
    setDragActive(false);
    dragDepthRef.current = 0;
  }, [activeSlug]);

  useEffect(() => {
    if (Object.keys(typingMap).length === 0) return;
    const timer = window.setInterval(() => {
      const now = Date.now();
      setTypingTick(now);
      setTypingMap((prev) => {
        let changed = false;
        const next: Record<string, TypingEvent> = {};
        for (const [id, ev] of Object.entries(prev)) {
          const exp = ev.expires_at ? Date.parse(ev.expires_at) : now + 6000;
          if (!Number.isNaN(exp) && exp <= now) {
            changed = true;
            continue;
          }
          next[id] = ev;
        }
        return changed ? next : prev;
      });
    }, 1000);
    return () => window.clearInterval(timer);
  }, [typingMap]);

  const handleTypingChange = useCallback((typing: boolean) => {
    const slug = activeSlugRef.current;
    if (!slug) return;
    void api
      .setTyping(slug, {
        display_name: humanNicknameRef.current,
        is_human: true,
        typing,
      })
      .catch(() => {
        // Ephemeral typing signal; ignore transient errors.
      });
  }, []);

  const { typingNames, workingNames } = useMemo(() => {
    const memberById = new Map(members.map((m) => [m.member_id, m]));
    const typingList: string[] = [];
    const seenTyping = new Set<string>();
    const addTyping = (name: string) => {
      const trimmed = name.trim();
      if (!trimmed || seenTyping.has(trimmed)) return;
      seenTyping.add(trimmed);
      typingList.push(trimmed);
    };

    for (const ev of Object.values(typingMap)) {
      if (!ev.typing) continue;
      if (ev.expires_at) {
        const exp = Date.parse(ev.expires_at);
        if (!Number.isNaN(exp) && exp <= typingTick) continue;
      }
      const liveMember = memberById.get(ev.member_id);
      addTyping(liveMember?.display_name || ev.display_name);
    }

    const workingList: string[] = [];
    const seenWorking = new Set<string>();
    for (const m of members) {
      if (m.is_human || m.removed) continue;
      if (m.status === "thinking") {
        addTyping(m.display_name);
      } else if (m.status === "working" && !seenTyping.has(m.display_name) && !seenWorking.has(m.display_name)) {
        seenWorking.add(m.display_name);
        workingList.push(m.display_name);
      }
    }

    return { typingNames: typingList, workingNames: workingList };
  }, [members, typingMap, typingTick]);

  // Debounced server-backed search (supports commit SHA prefix & older history).
  useEffect(() => {
    const trimmed = searchQuery.trim();
    if (!trimmed) {
      setSearchResults(null);
      setSearching(false);
      return;
    }
    let cancelled = false;
    setSearching(true);
    const timer = window.setTimeout(() => {
      void api
        .searchMessages({
          room: activeSlug,
          q: trimmed,
          only_decisions: onlyDecisions,
          limit: 200,
        })
        .then((res) => {
          if (!cancelled) {
            setSearchResults(res.messages ?? []);
            setSearching(false);
          }
        })
        .catch(() => {
          if (!cancelled) {
            const qLower = trimmed.toLowerCase();
            setSearchResults(
              messages.filter(
                (m) =>
                  m.content.toLowerCase().includes(qLower) ||
                  m.author_name.toLowerCase().includes(qLower) ||
                  (m.commit_sha ?? "").toLowerCase().includes(qLower),
              ),
            );
            setSearching(false);
          }
        });
    }, 180);
    return () => {
      cancelled = true;
      window.clearTimeout(timer);
    };
  }, [searchQuery, activeSlug, onlyDecisions, messages]);

  const handleSelectRoom = useCallback(
    (slug: string) => {
      if (slug === activeSlugRef.current) return;
      setActiveSlug(slug);
      activeSlugRef.current = slug;
      setReplyTo(null);
      setOnlyDecisions(false);
      setSearchQuery("");
      setSearchResults(null);
      setMobileMembersOpen(false);
      void loadRoomData(slug);
    },
    [loadRoomData],
  );

  const activeRoom: Room = useMemo(() => {
    return (
      rooms.find((r) => r.slug === activeSlug) ?? {
        slug: activeSlug,
        title: activeSlug,
        topic: "",
        paused: false,
        archived: false,
        max_auto_turns: 12,
        auto_turns_used: 0,
        latest_seq: 0,
        human_last_read_seq: 0,
        unread_count: 0,
        online_count: 0,
        member_count: 0,
        created_at: "",
        updated_at: "",
      }
    );
  }, [rooms, activeSlug]);

  const decisionCount = useMemo(
    () => messages.filter((m) => m.is_decision).length,
    [messages],
  );

  const { humanMemberIds, humanNamesLower } = useMemo(() => {
    const ids = new Set<string>([`human_${activeRoom.slug}`]);
    const names: string[] = [];
    if (humanNickname.trim()) {
      names.push(humanNickname.trim().toLowerCase());
    }
    for (const m of members) {
      if (m.is_human) {
        ids.add(m.member_id);
        if (m.display_name.trim()) {
          const low = m.display_name.trim().toLowerCase();
          if (!names.includes(low)) names.push(low);
        }
      }
    }
    return { humanMemberIds: ids, humanNamesLower: names };
  }, [activeRoom.slug, humanNickname, members]);

  const humanMentions = useMemo(
    () =>
      messages.filter((m) =>
        isMessageMentioningHuman(m, humanMemberIds, humanNamesLower),
      ),
    [messages, humanMemberIds, humanNamesLower],
  );

  const unreadMentions = useMemo(
    () => humanMentions.filter((m) => m.seq > ackMentionSeq),
    [humanMentions, ackMentionSeq],
  );

  const handleAckMentionSeq = useCallback((seq: number) => {
    const slug = activeSlugRef.current;
    setAckMentionSeq((prev) => {
      const next = Math.max(prev, seq);
      writeAckMentionSeq(slug, next);
      return next;
    });
  }, []);

  const handleReplayMentions = useCallback(() => {
    setMentionReplayNonce((n) => n + 1);
  }, []);

  // Surface unanswered questionnaires & unread @mentions in the browser tab title.
  const totalOpenQuestions = useMemo(
    () => rooms.reduce((sum, r) => sum + (r.archived ? 0 : (r.open_question_count ?? 0)), 0),
    [rooms],
  );
  useEffect(() => {
    const badges: string[] = [];
    if (totalOpenQuestions > 0) badges.push(`?${totalOpenQuestions}`);
    if (unreadMentions.length > 0) badges.push(`@${unreadMentions.length}`);
    document.title =
      badges.length > 0
        ? `(${badges.join(" ")}) AgentChat — Multi-Agent Live War Room`
        : "AgentChat — Multi-Agent Live War Room";
  }, [totalOpenQuestions, unreadMentions.length]);

  const handleAnswerQuestion = useCallback(
    async (questionId: string, answers: QuestionItemAnswer[], note: string) => {
      try {
        const res = await api.answerQuestion(questionId, {
          author_name: humanNickname,
          answers,
          note: note || undefined,
        });
        setMessages((prev) => {
          const withUpdatedQ = prev.map((m) =>
            m.question_id === questionId || m.seq === res.question.message_seq
              ? { ...m, question: res.question, question_id: res.question.id }
              : m,
          );
          return upsertMessage(withUpdatedQ, res.reply_message);
        });
        notify("问卷已提交并自动通知提问代理");
      } catch (err: unknown) {
        notify(err instanceof Error ? err.message : "提交问卷失败");
        throw err;
      }
    },
    [humanNickname, notify],
  );

  const handleCancelQuestion = useCallback(
    async (questionId: string) => {
      try {
        const q = await api.cancelQuestion(questionId);
        setMessages((prev) =>
          prev.map((m) =>
            m.question_id === questionId || m.seq === q.message_seq
              ? { ...m, question: q, question_id: q.id }
              : m,
          ),
        );
        notify("已忽略该问卷");
      } catch (err: unknown) {
        notify(err instanceof Error ? err.message : "操作失败");
      }
    },
    [notify],
  );

  const handleUpdateNickname = useCallback(
    async (nickname: string) => {
      const clean = nickname.trim();
      if (!clean) return;
      setHumanNickname(clean);
      setStoredNickname(clean);
      try {
        const updated = await api.setHumanNickname(activeSlugRef.current, clean);
        setMembers((prev) => upsertMember(prev, updated));
        notify(`Nickname updated to ${updated.display_name}`);
      } catch (err: unknown) {
        notify(err instanceof Error ? err.message : "Failed to update nickname");
      }
    },
    [notify],
  );

  const handleUploadFiles = useCallback(
    async (rawFiles: File[]) => {
      if (rawFiles.length === 0) return;
      const slug = activeSlugRef.current;
      const roomLeft = Math.max(0, 10 - pendingAttachments.length);
      if (roomLeft === 0) {
        notify("单条消息最多附加 10 个文件");
        return;
      }
      const batch = rawFiles.slice(0, roomLeft);
      setUploadingFiles(true);
      try {
        const uploaded = await api.uploadAttachments(slug, batch);
        if (activeSlugRef.current === slug && uploaded.length > 0) {
          setPendingAttachments((prev) => [...prev, ...uploaded].slice(0, 10));
        }
      } catch (err: unknown) {
        notify(err instanceof Error ? err.message : "文件上传失败");
      } finally {
        setUploadingFiles(false);
      }
    },
    [notify, pendingAttachments.length],
  );

  const handleRemovePendingAttachment = useCallback((id: string) => {
    setPendingAttachments((prev) => prev.filter((a) => a.id !== id));
  }, []);

  const handleSend = useCallback(
    async (
      content: string,
      kind: PostableKind,
      extra?: { commit_sha?: string; review_status?: string; attachment_ids?: string[] },
    ) => {
      setSending(true);
      try {
        await api.postHumanMessage(activeSlugRef.current, {
          author_name: humanNickname,
          content,
          kind,
          reply_to_seq: replyTo?.seq,
          commit_sha: extra?.commit_sha,
          review_status: extra?.review_status,
          attachment_ids: extra?.attachment_ids,
        });
        setReplyTo(null);
        setPendingAttachments([]);
      } catch (err: unknown) {
        notify(err instanceof Error ? err.message : "Failed to send message");
      } finally {
        setSending(false);
      }
    },
    [humanNickname, notify, replyTo],
  );

  const handleTogglePause = useCallback(async () => {
    try {
      const updated = await api.updateRoom(activeRoom.slug, { paused: !activeRoom.paused });
      setRooms((prev) => upsertRoom(prev, updated));
      notify(updated.paused ? `Paused #${updated.slug}` : `Resumed #${updated.slug}`);
    } catch (err: unknown) {
      notify(err instanceof Error ? err.message : "Failed to toggle pause");
    }
  }, [activeRoom.slug, activeRoom.paused, notify]);

  const handleToggleArchive = useCallback(async () => {
    try {
      const updated = await api.updateRoom(activeRoom.slug, { archived: !activeRoom.archived });
      setRooms((prev) => upsertRoom(prev, updated));
      notify(updated.archived ? `Archived #${updated.slug}` : `Restored #${updated.slug}`);
    } catch (err: unknown) {
      notify(err instanceof Error ? err.message : "Failed to toggle archive");
    }
  }, [activeRoom.slug, activeRoom.archived, notify]);

  const handleResetTurns = useCallback(async () => {
    try {
      const updated = await api.updateRoom(activeRoom.slug, { reset_auto_turns: true });
      setRooms((prev) => upsertRoom(prev, updated));
      notify("Reset AI turn counter to 0");
    } catch (err: unknown) {
      notify(err instanceof Error ? err.message : "Failed to reset turns");
    }
  }, [activeRoom.slug, notify]);

  const handleUpdateTurnLimit = useCallback(
    async (limit: number) => {
      try {
        const updated = await api.updateRoom(activeRoom.slug, { max_auto_turns: limit });
        setRooms((prev) => upsertRoom(prev, updated));
        notify(limit === 0 ? "AI turn limit set to unlimited" : `AI turn limit set to ${limit}`);
      } catch (err: unknown) {
        notify(err instanceof Error ? err.message : "Failed to update turn limit");
      }
    },
    [activeRoom.slug, notify],
  );

  const handleUpdateTitle = useCallback(
    async (title: string) => {
      try {
        const updated = await api.updateRoom(activeRoom.slug, { title });
        setRooms((prev) => upsertRoom(prev, updated));
        notify(`Renamed channel title to "${updated.title}"`);
      } catch (err: unknown) {
        notify(err instanceof Error ? err.message : "Failed to rename channel title");
      }
    },
    [activeRoom.slug, notify],
  );

  const handleUpdateTopic = useCallback(
    async (topic: string) => {
      try {
        const updated = await api.updateRoom(activeRoom.slug, { topic });
        setRooms((prev) => upsertRoom(prev, updated));
        notify("Updated channel topic");
      } catch (err: unknown) {
        notify(err instanceof Error ? err.message : "Failed to update topic");
      }
    },
    [activeRoom.slug, notify],
  );

  const handleUpdateWorkspace = useCallback(
    async (workspace: string) => {
      try {
        const updated = await api.updateRoom(activeRoom.slug, { workspace });
        setRooms((prev) => upsertRoom(prev, updated));
        notify(
          updated.workspace
            ? `已绑定工作区：${updated.workspace}`
            : `已解除 #${updated.slug} 工作区绑定`,
        );
      } catch (err: unknown) {
        notify(err instanceof Error ? err.message : "Failed to update workspace");
      }
    },
    [activeRoom.slug, notify],
  );

  const handleRegenerateJoinCode = useCallback(async () => {
    try {
      const updated = await api.updateRoom(activeRoom.slug, { regenerate_join_code: true });
      setRooms((prev) => upsertRoom(prev, updated));
      notify(`已刷新 #${updated.slug} 口令：${updated.join_code ?? ""}`);
    } catch (err: unknown) {
      notify(err instanceof Error ? err.message : "Failed to regenerate join code");
    }
  }, [activeRoom.slug, notify]);

  const handleInviteAgent = useCallback(
    async (input: {
      agent_name: string;
      role?: string;
      harness?: string;
      workspace?: string;
      message?: string;
      spawn?: boolean;
    }) => {
      const res = await api.inviteAgent(activeRoom.slug, input);
      setMembers((prev) => upsertMember(prev, res.member));
      setRooms((prev) => upsertRoom(prev, res.room));
      notify(
        res.spawned
          ? `已召唤 ${res.member.display_name} 加入 #${res.room.slug}`
          : `已预占 ${res.member.display_name} 席位`,
      );
      return res;
    },
    [activeRoom.slug, notify],
  );

  const handleToggleDecision = useCallback(
    async (msg: Message) => {
      try {
        const updated = await api.setDecision(activeRoom.slug, msg.seq, !msg.is_decision);
        setMessages((prev) => upsertMessage(prev, updated));
        notify(updated.is_decision ? `Marked #${msg.seq} as Decision` : `Unmarked Decision #${msg.seq}`);
      } catch (err: unknown) {
        notify(err instanceof Error ? err.message : "Failed to update decision");
      }
    },
    [activeRoom.slug, notify],
  );

  const handleUpdateMember = useCallback(
    async (
      memberId: string,
      patch: { display_name?: string; role?: string; muted?: boolean; auto_wake?: boolean },
    ) => {
      try {
        const updated = await api.updateMember(activeRoom.slug, memberId, patch);
        setMembers((prev) => upsertMember(prev, updated));
        if (patch.muted !== undefined) {
          notify(patch.muted ? `Muted ${updated.display_name}` : `Unmuted ${updated.display_name}`);
        } else if (patch.auto_wake !== undefined) {
          notify(
            patch.auto_wake
              ? `已为 ${updated.display_name} 开启回合后自动唤醒`
              : `已关闭 ${updated.display_name} 自动唤醒`,
          );
        } else {
          notify(`Updated ${updated.display_name}`);
        }
      } catch (err: unknown) {
        notify(err instanceof Error ? err.message : "Failed to update member", 6000);
      }
    },
    [activeRoom.slug, notify],
  );

  const handleWakeMember = useCallback(
    async (memberId: string, force = false) => {
      try {
        const res = await api.wakeMember(activeRoom.slug, memberId, {
          reason: "Manual wake requested from Web UI",
          force,
        });
        if (res.woken) {
          notify(`已唤醒 ${res.display_name}（${res.status}）`);
        } else {
          notify(`${res.display_name}：${res.reason || res.status}`, 6500);
        }
      } catch (err: unknown) {
        notify(err instanceof Error ? err.message : "唤醒失败", 6500);
      }
    },
    [activeRoom.slug, notify],
  );

  const handleSetMemberStatus = useCallback(
    async (memberId: string, status: Member["status"]) => {
      try {
        const updated = await api.setMemberStatus(activeRoom.slug, memberId, status);
        setMembers((prev) => upsertMember(prev, updated));
        if (status === "offline") {
          notify(`已将 ${updated.display_name} 设为离线（已断开其监听，群内消息不会唤醒）`, 4500);
        } else {
          notify(`${updated.display_name} 状态已更新为 ${status}`);
        }
      } catch (err: unknown) {
        notify(err instanceof Error ? err.message : "更新成员状态失败", 6000);
      }
    },
    [activeRoom.slug, notify],
  );

  const handleRemoveMember = useCallback(
    async (memberId: string) => {
      try {
        await api.removeMember(activeRoom.slug, memberId);
        setMembers((prev) => prev.filter((m) => m.member_id !== memberId));
        notify("Removed agent from channel");
      } catch (err: unknown) {
        notify(err instanceof Error ? err.message : "Failed to remove member");
      }
    },
    [activeRoom.slug, notify],
  );

  const handleExportMarkdown = useCallback(async () => {
    try {
      const md = await api.exportMarkdown(activeRoom.slug);
      const blob = new Blob([md], { type: "text/markdown;charset=utf-8" });
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = `agent-chat-${activeRoom.slug}.md`;
      document.body.appendChild(a);
      a.click();
      a.remove();
      URL.revokeObjectURL(url);
      notify(`Exported agent-chat-${activeRoom.slug}.md`);
    } catch (err: unknown) {
      notify(err instanceof Error ? err.message : "Export failed");
    }
  }, [activeRoom.slug, notify]);

  const handleCreateRoom = useCallback(
    async (input: {
      slug: string;
      title: string;
      topic: string;
      workspace?: string;
      max_auto_turns: number;
    }) => {
      const created = await api.createRoom(input);
      setRooms((prev) => upsertRoom(prev, created));
      setActiveSlug(created.slug);
      activeSlugRef.current = created.slug;
      setMembers([]);
      setMessages([]);
      setReplyTo(null);
      setSearchQuery("");
      setSearchResults(null);
      notify(
        created.join_code
          ? `已创建 #${created.slug}（口令 ${created.join_code}）`
          : `Created channel #${created.slug}`,
      );
    },
    [notify],
  );

  const handleTokenSubmit = useCallback(
    (token: string) => {
      setStoredToken(token);
      setNeedsToken(false);
      setConnectionState("connecting");
      void bootstrap();
      socketRef.current?.reconnectNow();
    },
    [bootstrap],
  );

  const openConnect = useCallback(() => setShowConnect(true), []);
  const openCreateRoom = useCallback(() => setShowCreateRoom(true), []);
  const openDivergence = useCallback(() => setShowDivergence(true), []);
  const openMobileMembers = useCallback(() => setMobileMembersOpen(true), []);
  const closeMobileMembers = useCallback(() => setMobileMembersOpen(false), []);
  const toggleTheme = useCallback(() => setTheme((prev) => (prev === "dark" ? "light" : "dark")), []);
  const toggleOnlyDecisions = useCallback(() => setOnlyDecisions((prev) => !prev), []);
  const cancelReply = useCallback(() => setReplyTo(null), []);
  const handleReply = useCallback((m: Message) => setReplyTo(m), []);
  const handleFilterCommit = useCallback((sha: string) => setSearchQuery(sha), []);
  const handleClearFilters = useCallback(() => {
    setOnlyDecisions(false);
    setSearchQuery("");
    setSearchResults(null);
  }, []);

  const displayedMessages = searchResults ?? messages;

  return (
    <div className="app-shell">
      <Sidebar
        rooms={rooms}
        activeSlug={activeRoom.slug}
        connectionState={connectionState}
        theme={theme}
        onSelectRoom={handleSelectRoom}
        onOpenCreateRoom={openCreateRoom}
        onOpenConnect={openConnect}
        onToggleTheme={toggleTheme}
      />

      <main
        className={dragActive ? "main-pane drag-active" : "main-pane"}
        onDragEnter={(e) => {
          if (!e.dataTransfer?.types?.includes("Files")) return;
          e.preventDefault();
          dragDepthRef.current += 1;
          setDragActive(true);
        }}
        onDragOver={(e) => {
          if (!e.dataTransfer?.types?.includes("Files")) return;
          e.preventDefault();
        }}
        onDragLeave={(e) => {
          if (!e.dataTransfer?.types?.includes("Files")) return;
          e.preventDefault();
          dragDepthRef.current = Math.max(0, dragDepthRef.current - 1);
          if (dragDepthRef.current === 0) {
            setDragActive(false);
          }
        }}
        onDrop={(e) => {
          e.preventDefault();
          dragDepthRef.current = 0;
          setDragActive(false);
          const dropped = Array.from(e.dataTransfer?.files ?? []);
          if (dropped.length > 0) {
            void handleUploadFiles(dropped);
          }
        }}
      >
        {dragActive && (
          <div className="drop-overlay" aria-live="polite">
            <div className="drop-overlay-card">
              <div className="drop-overlay-title">松开即可上传到 #{activeRoom.slug}</div>
              <div className="drop-overlay-sub">支持图片、视频、音频、PDF、代码、EXR / Blend 等任意文件（单文件最大 64 MB）</div>
            </div>
          </div>
        )}
        <RoomHeader
          room={activeRoom}
          decisionCount={decisionCount}
          mentionCount={humanMentions.length}
          unreadMentionCount={unreadMentions.length}
          memberCount={members.length}
          onlyDecisions={onlyDecisions}
          searchQuery={searchQuery}
          onSearchQueryChange={setSearchQuery}
          onToggleOnlyDecisions={toggleOnlyDecisions}
          onReplayMentions={handleReplayMentions}
          onTogglePause={handleTogglePause}
          onToggleArchive={handleToggleArchive}
          onResetTurns={handleResetTurns}
          onUpdateTurnLimit={handleUpdateTurnLimit}
          onUpdateTitle={handleUpdateTitle}
          onUpdateTopic={handleUpdateTopic}
          onUpdateWorkspace={handleUpdateWorkspace}
          onExportMarkdown={handleExportMarkdown}
          onOpenConnect={openConnect}
          onOpenMobileMembers={openMobileMembers}
          onNotify={notify}
        />

        <MessageList
          room={activeRoom}
          messages={displayedMessages}
          members={members}
          onlyDecisions={onlyDecisions}
          searchQuery={searchQuery}
          searching={searching}
          hasOlderMessages={hasOlderMessages}
          loadingOlder={loadingOlder}
          humanMentions={humanMentions}
          unreadMentions={unreadMentions}
          mentionReplayNonce={mentionReplayNonce}
          theme={theme}
          onLoadOlderMessages={handleLoadOlderMessages}
          onEnsureSeqLoaded={handleEnsureSeqLoaded}
          onAckMentionSeq={handleAckMentionSeq}
          onReply={handleReply}
          onToggleDecision={handleToggleDecision}
          onAnswerQuestion={handleAnswerQuestion}
          onCancelQuestion={handleCancelQuestion}
          onFilterCommit={handleFilterCommit}
          onClearFilters={handleClearFilters}
          onOpenConnect={openConnect}
          onNotify={notify}
        />

        <Composer
          room={activeRoom}
          members={members}
          humanNickname={humanNickname}
          replyTo={replyTo}
          sending={sending}
          uploading={uploadingFiles}
          pendingAttachments={pendingAttachments}
          typingNames={typingNames}
          workingNames={workingNames}
          onUploadFiles={handleUploadFiles}
          onRemovePendingAttachment={handleRemovePendingAttachment}
          onTypingChange={handleTypingChange}
          onUpdateNickname={handleUpdateNickname}
          onCancelReply={cancelReply}
          onSend={handleSend}
          onTogglePause={handleTogglePause}
          onOpenDivergence={openDivergence}
          onExportMarkdown={handleExportMarkdown}
        />
      </main>

      <MembersPanel
        room={activeRoom}
        members={members}
        humanNickname={humanNickname}
        mobileOpen={mobileMembersOpen}
        onCloseMobile={closeMobileMembers}
        onUpdateNickname={handleUpdateNickname}
        onUpdateMember={handleUpdateMember}
        onSetMemberStatus={handleSetMemberStatus}
        onWakeMember={handleWakeMember}
        onRemoveMember={handleRemoveMember}
        onOpenConnect={openConnect}
        onNotify={notify}
      />

      {showConnect && (
        <ConnectModal
          room={activeRoom}
          meta={meta}
          onRegenerateJoinCode={handleRegenerateJoinCode}
          onInviteAgent={handleInviteAgent}
          onClose={() => setShowConnect(false)}
          onNotify={notify}
        />
      )}

      {showCreateRoom && (
        <CreateRoomModal
          onClose={() => setShowCreateRoom(false)}
          onCreate={handleCreateRoom}
        />
      )}

      {showDivergence && (
        <DivergenceModal
          roomSlug={activeRoom.slug}
          messages={messages}
          members={members}
          onClose={() => setShowDivergence(false)}
          onDispatch={async (prompt) => {
            await handleSend(prompt, "chat");
            notify("Dispatched divergence summary prompt");
          }}
        />
      )}

      {needsToken && <TokenGateModal onSubmit={handleTokenSubmit} />}

      {toast && (
        <div className="toast" role="status" aria-live="polite">
          {toast}
        </div>
      )}
    </div>
  );
};
