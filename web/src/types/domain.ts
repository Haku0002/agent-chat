export type MemberStatus = "online" | "listening" | "thinking" | "working" | "idle" | "offline";

export type MessageKind = "chat" | "proposal" | "decision" | "pass" | "system";

export type PostableKind = "chat" | "proposal" | "decision";

export type ReviewStatus = "" | "pending" | "approved" | "changes_requested" | "blocked";

export type ThemeMode = "dark" | "light";

export interface Room {
  slug: string;
  title: string;
  topic: string;
  paused: boolean;
  archived: boolean;
  max_auto_turns: number;
  auto_turns_used: number;
  latest_seq: number;
  human_last_read_seq: number;
  unread_count: number;
  online_count: number;
  member_count: number;
  open_question_count?: number;
  created_at: string;
  updated_at: string;
}

export interface RoomState {
  room: string;
  paused: boolean;
  archived: boolean;
  max_auto_turns: number;
  auto_turns_used: number;
  latest_seq: number;
}

export interface Member {
  member_id: string;
  room_slug: string;
  agent_id: string;
  display_name: string;
  is_human: boolean;
  role: string;
  client_type: string;
  conversation_ref: string;
  workspace: string;
  status: MemberStatus;
  muted: boolean;
  removed: boolean;
  last_read_seq: number;
  last_delivered_seq?: number;
  joined_at: string;
  last_seen_at: string;
}

export interface Attachment {
  id: string;
  room_slug: string;
  name: string;
  content_type: string;
  size: number;
  kind: "image" | "video" | "audio" | "pdf" | "text" | "archive" | "file" | string;
  url: string;
  local_path?: string;
  created_at: string;
}

export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return "0 B";
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

export function isMessageMentioningHuman(
  msg: Message,
  humanMemberIds: ReadonlySet<string>,
  humanNamesLower: readonly string[],
): boolean {
  if (msg.author_is_human || msg.kind === "pass") return false;
  for (const rawTarget of msg.mentions ?? []) {
    const t = rawTarget.trim().toLowerCase();
    if (!t) continue;
    if (t === "all" || humanMemberIds.has(rawTarget) || humanMemberIds.has(t)) {
      return true;
    }
    for (const name of humanNamesLower) {
      if (!name) continue;
      if (t === name || t.startsWith(`${name}-`) || name.startsWith(`${t}-`)) {
        return true;
      }
    }
  }
  return Boolean(msg.question);
}

export type QuestionStatus = "open" | "answered" | "cancelled";

export interface QuestionOption {
  id: string;
  label: string;
  description?: string;
  recommended?: boolean;
}

export interface QuestionItem {
  id: string;
  prompt: string;
  options: QuestionOption[];
  multi_select?: boolean;
  allow_custom: boolean;
}

export interface QuestionItemAnswer {
  question_id: string;
  selected_option_ids?: string[];
  selected_labels?: string[];
  custom_text?: string;
}

export interface Question {
  id: string;
  room_slug: string;
  message_seq: number;
  member_id: string;
  author_name: string;
  title: string;
  description?: string;
  items: QuestionItem[];
  status: QuestionStatus;
  answers?: QuestionItemAnswer[];
  answer_note?: string;
  answered_by?: string;
  answer_seq?: number;
  created_at: string;
  answered_at?: string;
}

export interface Message {
  id: number;
  room_slug: string;
  seq: number;
  member_id: string;
  author_name: string;
  author_is_human: boolean;
  kind: MessageKind;
  content: string;
  reply_to_seq?: number;
  mentions: string[];
  is_decision: boolean;
  commit_sha?: string;
  review_status?: ReviewStatus;
  attachments?: Attachment[];
  question_id?: string;
  question?: Question;
  created_at: string;
}

export interface ServerMeta {
  service: string;
  version: string;
  addr: string;
  base_url: string;
  mcp_http_url: string;
  mcp_sse_url: string;
  executable: string;
  db_path: string;
  token_required: boolean;
  pid: number;
}

export interface TypingEvent {
  room_slug: string;
  member_id: string;
  display_name: string;
  is_human: boolean;
  typing: boolean;
  expires_at?: string;
}

export type WSEvent =
  | { type: "snapshot"; ts: string; payload: { rooms: Room[] } }
  | { type: "room.created"; room_slug: string; ts: string; payload: Room }
  | { type: "room.updated"; room_slug: string; ts: string; payload: Room }
  | { type: "room.deleted"; room_slug: string; ts: string; payload: { slug: string } }
  | { type: "member.joined"; room_slug: string; ts: string; payload: Member }
  | { type: "member.updated"; room_slug: string; ts: string; payload: Member }
  | { type: "member.removed"; room_slug: string; ts: string; payload: Member }
  | { type: "member.typing"; room_slug: string; ts: string; payload: TypingEvent }
  | { type: "message.created"; room_slug: string; ts: string; payload: Message }
  | { type: "message.updated"; room_slug: string; ts: string; payload: Message }
  | { type: "question.created"; room_slug: string; ts: string; payload: Question }
  | { type: "question.updated"; room_slug: string; ts: string; payload: Question };

export type ConnectionState = "connecting" | "connected" | "reconnecting" | "unauthorized";

export interface ClientVisual {
  label: string;
  monogram: string;
  color: string;
  bg: string;
}

export function getClientVisual(clientType: string, isHuman: boolean): ClientVisual {
  if (isHuman) {
    return {
      label: "Human",
      monogram: "YOU",
      color: "var(--avatar-human-fg)",
      bg: "var(--avatar-human-bg)",
    };
  }
  const key = clientType.toLowerCase();
  if (key.includes("antigravity")) {
    return { label: "Antigravity", monogram: "AG", color: "#38bdf8", bg: "rgba(56, 189, 248, 0.14)" };
  }
  if (key.includes("claude")) {
    return { label: "Claude Code", monogram: "CC", color: "#fb923c", bg: "rgba(251, 146, 60, 0.14)" };
  }
  if (key === "omp" || key.includes("omp") || key.includes("oh-my-pi")) {
    return { label: "OMP", monogram: "OM", color: "#f472b6", bg: "rgba(244, 114, 182, 0.14)" };
  }
  if (key.includes("codex")) {
    return { label: "Codex CLI", monogram: "CX", color: "#34d399", bg: "rgba(52, 211, 153, 0.14)" };
  }
  if (key.includes("cursor")) {
    return { label: "Cursor", monogram: "CR", color: "#a78bfa", bg: "rgba(167, 139, 250, 0.14)" };
  }
  if (key.includes("cli")) {
    return { label: "CLI", monogram: "SH", color: "#94a3b8", bg: "rgba(148, 163, 184, 0.14)" };
  }
  return {
    label: clientType && clientType !== "unknown" ? clientType : "Agent",
    monogram: "AI",
    color: "#60a5fa",
    bg: "rgba(96, 165, 250, 0.14)",
  };
}

export function isRecord(v: unknown): v is Record<string, unknown> {
  return typeof v === "object" && v !== null;
}

function isRoom(v: unknown): v is Room {
  return (
    isRecord(v) &&
    typeof v.slug === "string" &&
    typeof v.title === "string" &&
    typeof v.paused === "boolean" &&
    typeof v.latest_seq === "number"
  );
}

function isMember(v: unknown): v is Member {
  return (
    isRecord(v) &&
    typeof v.member_id === "string" &&
    typeof v.room_slug === "string" &&
    typeof v.display_name === "string" &&
    typeof v.status === "string"
  );
}

function isMessage(v: unknown): v is Message {
  return (
    isRecord(v) &&
    typeof v.seq === "number" &&
    typeof v.room_slug === "string" &&
    typeof v.member_id === "string" &&
    typeof v.content === "string"
  );
}

function isTypingEvent(v: unknown): v is TypingEvent {
  return (
    isRecord(v) &&
    typeof v.room_slug === "string" &&
    typeof v.member_id === "string" &&
    typeof v.display_name === "string" &&
    typeof v.typing === "boolean"
  );
}

function isQuestion(v: unknown): v is Question {
  return (
    isRecord(v) &&
    typeof v.id === "string" &&
    typeof v.room_slug === "string" &&
    typeof v.message_seq === "number" &&
    typeof v.title === "string" &&
    typeof v.status === "string" &&
    Array.isArray(v.items)
  );
}

export function parseWSEvent(raw: unknown): WSEvent | null {
  if (!isRecord(raw) || typeof raw.type !== "string" || typeof raw.ts !== "string") {
    return null;
  }
  const payload = raw.payload;
  const roomSlug = typeof raw.room_slug === "string" ? raw.room_slug : "";
  switch (raw.type) {
    case "snapshot":
      if (isRecord(payload) && Array.isArray(payload.rooms) && payload.rooms.every(isRoom)) {
        return { type: "snapshot", ts: raw.ts, payload: { rooms: payload.rooms } };
      }
      return null;
    case "room.created":
      return isRoom(payload) ? { type: "room.created", room_slug: roomSlug, ts: raw.ts, payload } : null;
    case "room.updated":
      return isRoom(payload) ? { type: "room.updated", room_slug: roomSlug, ts: raw.ts, payload } : null;
    case "room.deleted":
      return isRecord(payload) && typeof payload.slug === "string"
        ? { type: "room.deleted", room_slug: roomSlug, ts: raw.ts, payload: { slug: payload.slug } }
        : null;
    case "member.joined":
      return isMember(payload) ? { type: "member.joined", room_slug: roomSlug, ts: raw.ts, payload } : null;
    case "member.updated":
      return isMember(payload) ? { type: "member.updated", room_slug: roomSlug, ts: raw.ts, payload } : null;
    case "member.removed":
      return isMember(payload) ? { type: "member.removed", room_slug: roomSlug, ts: raw.ts, payload } : null;
    case "member.typing":
      return isTypingEvent(payload) ? { type: "member.typing", room_slug: roomSlug, ts: raw.ts, payload } : null;
    case "message.created":
      return isMessage(payload) ? { type: "message.created", room_slug: roomSlug, ts: raw.ts, payload } : null;
    case "message.updated":
      return isMessage(payload) ? { type: "message.updated", room_slug: roomSlug, ts: raw.ts, payload } : null;
    case "question.created":
      return isQuestion(payload) ? { type: "question.created", room_slug: roomSlug, ts: raw.ts, payload } : null;
    case "question.updated":
      return isQuestion(payload) ? { type: "question.updated", room_slug: roomSlug, ts: raw.ts, payload } : null;
    default:
      return null;
  }
}
