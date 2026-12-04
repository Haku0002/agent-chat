import {
  type Attachment,
  type ConnectionState,
  type InviteAgentResult,
  type Member,
  type Message,
  type PostableKind,
  type Question,
  type QuestionItemAnswer,
  type Room,
  type ServerMeta,
  type WSEvent,
  type WakeMemberResult,
  isRecord,
  parseWSEvent,
} from "../types/domain";

export class APIError extends Error {
  readonly status: number;
  readonly code: string;
  readonly hint: string;

  constructor(status: number, code: string, message: string, hint = "") {
    super(message);
    this.status = status;
    this.code = code;
    this.hint = hint;
  }
}

const TOKEN_STORAGE_KEY = "agent_chat_token";
const NICKNAME_STORAGE_KEY = "agent_chat_nickname";

export function getStoredToken(): string {
  try {
    return window.localStorage.getItem(TOKEN_STORAGE_KEY) ?? "";
  } catch {
    return "";
  }
}

export function setStoredToken(token: string): void {
  try {
    if (token) {
      window.localStorage.setItem(TOKEN_STORAGE_KEY, token);
    } else {
      window.localStorage.removeItem(TOKEN_STORAGE_KEY);
    }
  } catch {
    // Ignore storage errors in restricted environments.
  }
}

export function getStoredNickname(): string {
  try {
    const val = window.localStorage.getItem(NICKNAME_STORAGE_KEY)?.trim() ?? "";
    return val || "Human";
  } catch {
    return "Human";
  }
}

export function setStoredNickname(name: string): void {
  try {
    const clean = name.trim();
    if (clean) {
      window.localStorage.setItem(NICKNAME_STORAGE_KEY, clean);
    } else {
      window.localStorage.removeItem(NICKNAME_STORAGE_KEY);
    }
  } catch {
    // Ignore storage errors.
  }
}

async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  const token = getStoredToken();
  const headers = new Headers(init.headers);
  if (init.body && !headers.has("Content-Type")) {
    headers.set("Content-Type", "application/json");
  }
  if (token) {
    headers.set("Authorization", `Bearer ${token}`);
  }

  const resp = await fetch(path, { ...init, headers });
  if (resp.status === 204) {
    return undefined as T;
  }

  const text = await resp.text();
  let parsed: unknown = null;
  if (text.trim().length > 0) {
    try {
      parsed = JSON.parse(text);
    } catch {
      parsed = null;
    }
  }

  if (!resp.ok) {
    if (isRecord(parsed) && isRecord(parsed.error)) {
      const errObj = parsed.error;
      throw new APIError(
        resp.status,
        typeof errObj.code === "string" ? errObj.code : "HTTP_ERROR",
        typeof errObj.message === "string" ? errObj.message : resp.statusText,
        typeof errObj.hint === "string" ? errObj.hint : "",
      );
    }
    throw new APIError(resp.status, "HTTP_ERROR", text.trim() || resp.statusText);
  }

  return parsed as T;
}

export const api = {
  async checkHealth(): Promise<{ status: string; version: string; token_required: boolean }> {
    return request("/healthz");
  },

  async getMeta(): Promise<ServerMeta> {
    return request("/api/v1/meta");
  },

  async listRooms(includeArchived = true): Promise<Room[]> {
    const q = includeArchived ? "?include_archived=true" : "";
    const res = await request<{ rooms: Room[] }>(`/api/v1/rooms${q}`);
    return res.rooms ?? [];
  },

  async createRoom(input: {
    slug: string;
    title: string;
    topic: string;
    workspace?: string;
    max_auto_turns: number;
  }): Promise<Room> {
    const res = await request<{ room: Room }>("/api/v1/rooms", {
      method: "POST",
      body: JSON.stringify(input),
    });
    return res.room;
  },

  async updateRoom(
    slug: string,
    patch: {
      title?: string;
      topic?: string;
      workspace?: string;
      regenerate_join_code?: boolean;
      paused?: boolean;
      archived?: boolean;
      max_auto_turns?: number;
      reset_auto_turns?: boolean;
      human_last_read_seq?: number;
    },
  ): Promise<Room> {
    const res = await request<{ room: Room }>(`/api/v1/rooms/${encodeURIComponent(slug)}`, {
      method: "PATCH",
      body: JSON.stringify(patch),
    });
    return res.room;
  },

  async inviteAgent(
    slug: string,
    input: {
      agent_name: string;
      role?: string;
      harness?: string;
      workspace?: string;
      message?: string;
      spawn?: boolean;
    },
  ): Promise<InviteAgentResult> {
    return request<InviteAgentResult>(`/api/v1/rooms/${encodeURIComponent(slug)}/invite`, {
      method: "POST",
      body: JSON.stringify(input),
    });
  },

  async setHumanNickname(slug: string, nickname: string): Promise<Member> {
    const res = await request<{ member: Member }>(
      `/api/v1/rooms/${encodeURIComponent(slug)}/human`,
      {
        method: "POST",
        body: JSON.stringify({ nickname }),
      },
    );
    return res.member;
  },

  async deleteRoom(slug: string): Promise<void> {
    await request<void>(`/api/v1/rooms/${encodeURIComponent(slug)}`, { method: "DELETE" });
  },

  async listMembers(slug: string): Promise<{ room: Room; members: Member[]; typing?: import("../types/domain").TypingEvent[] }> {
    return request(`/api/v1/rooms/${encodeURIComponent(slug)}/members`);
  },

  async setTyping(
    slug: string,
    input: { member_id?: string; display_name?: string; is_human?: boolean; typing: boolean },
  ): Promise<void> {
    await request(`/api/v1/rooms/${encodeURIComponent(slug)}/typing`, {
      method: "POST",
      body: JSON.stringify(input),
    });
  },

  async updateMember(
    slug: string,
    memberId: string,
    patch: { display_name?: string; role?: string; muted?: boolean; auto_wake?: boolean },
  ): Promise<Member> {
    const res = await request<{ member: Member }>(
      `/api/v1/rooms/${encodeURIComponent(slug)}/members/${encodeURIComponent(memberId)}`,
      {
        method: "PATCH",
        body: JSON.stringify(patch),
      },
    );
    return res.member;
  },

  async wakeMember(
    slug: string,
    memberId: string,
    opts?: { reason?: string; force?: boolean },
  ): Promise<WakeMemberResult> {
    return request<WakeMemberResult>(
      `/api/v1/rooms/${encodeURIComponent(slug)}/members/${encodeURIComponent(memberId)}/wake`,
      {
        method: "POST",
        body: JSON.stringify(opts ?? {}),
      },
    );
  },

  async setMemberStatus(
    slug: string,
    memberId: string,
    status: Member["status"],
  ): Promise<Member> {
    const res = await request<{ member: Member }>(
      `/api/v1/rooms/${encodeURIComponent(slug)}/members/${encodeURIComponent(memberId)}/status`,
      {
        method: "POST",
        body: JSON.stringify({ status }),
      },
    );
    return res.member;
  },

  async removeMember(slug: string, memberId: string): Promise<void> {
    await request(
      `/api/v1/rooms/${encodeURIComponent(slug)}/members/${encodeURIComponent(memberId)}`,
      { method: "DELETE" },
    );
  },

  async readMessages(
    slug: string,
    opts?: {
      afterSeq?: number;
      beforeSeq?: number;
      tail?: boolean;
      limit?: number;
      includePasses?: boolean;
    },
  ): Promise<{ messages: Message[]; latest_seq: number; has_more: boolean }> {
    const q = new URLSearchParams({
      limit: String(opts?.limit ?? 200),
      include_passes: (opts?.includePasses ?? true) ? "true" : "false",
    });
    if (opts?.beforeSeq && opts.beforeSeq > 0) {
      q.set("before_seq", String(opts.beforeSeq));
    } else if (opts?.tail) {
      q.set("tail", "true");
    } else {
      q.set("after_seq", String(opts?.afterSeq ?? 0));
    }
    return request(`/api/v1/rooms/${encodeURIComponent(slug)}/messages?${q.toString()}`);
  },

  async searchMessages(params: {
    room?: string;
    q?: string;
    commit_sha?: string;
    review_status?: string;
    only_decisions?: boolean;
    limit?: number;
  }): Promise<{ messages: Message[]; has_more: boolean }> {
    const q = new URLSearchParams();
    if (params.q) q.set("q", params.q);
    if (params.commit_sha) q.set("commit_sha", params.commit_sha);
    if (params.review_status) q.set("review_status", params.review_status);
    if (params.only_decisions) q.set("only_decisions", "true");
    if (params.limit) q.set("limit", String(params.limit));
    const base = params.room
      ? `/api/v1/rooms/${encodeURIComponent(params.room)}/search`
      : "/api/v1/messages/search";
    const qs = q.toString();
    return request(qs ? `${base}?${qs}` : base);
  },

  async uploadAttachments(slug: string, files: File[]): Promise<Attachment[]> {
    const form = new FormData();
    for (const f of files) {
      form.append("file", f, f.name);
    }
    const token = getStoredToken();
    const headers = new Headers();
    if (token) {
      headers.set("Authorization", `Bearer ${token}`);
    }
    const resp = await fetch(`/api/v1/rooms/${encodeURIComponent(slug)}/attachments`, {
      method: "POST",
      headers,
      body: form,
    });
    const text = await resp.text();
    let parsed: unknown = null;
    if (text.trim().length > 0) {
      try {
        parsed = JSON.parse(text);
      } catch {
        parsed = null;
      }
    }
    if (!resp.ok) {
      if (isRecord(parsed) && isRecord(parsed.error)) {
        const errObj = parsed.error;
        throw new APIError(
          resp.status,
          typeof errObj.code === "string" ? errObj.code : "UPLOAD_FAILED",
          typeof errObj.message === "string" ? errObj.message : resp.statusText,
          typeof errObj.hint === "string" ? errObj.hint : "",
        );
      }
      throw new APIError(resp.status, "UPLOAD_FAILED", text.trim() || resp.statusText);
    }
    const data = parsed as { attachments?: Attachment[] } | null;
    return data?.attachments ?? [];
  },

  async postHumanMessage(
    slug: string,
    input: {
      author_name: string;
      content: string;
      kind: PostableKind;
      reply_to_seq?: number;
      commit_sha?: string;
      review_status?: string;
      attachment_ids?: string[];
    },
  ): Promise<{ posted: boolean; message?: Message }> {
    return request(`/api/v1/rooms/${encodeURIComponent(slug)}/messages`, {
      method: "POST",
      body: JSON.stringify({
        as_human: true,
        ...input,
      }),
    });
  },

  async setDecision(
    slug: string,
    seq: number,
    isDecision: boolean,
    extra?: { commit_sha?: string; review_status?: string },
  ): Promise<Message> {
    const res = await request<{ message: Message }>(
      `/api/v1/rooms/${encodeURIComponent(slug)}/messages/${seq}/decision`,
      {
        method: "POST",
        body: JSON.stringify({ is_decision: isDecision, ...extra }),
      },
    );
    return res.message;
  },

  async listQuestions(slug: string, status = "open"): Promise<Question[]> {
    const q = new URLSearchParams({ status });
    const res = await request<{ questions: Question[] }>(
      `/api/v1/rooms/${encodeURIComponent(slug)}/questions?${q.toString()}`,
    );
    return res.questions;
  },

  async answerQuestion(
    questionId: string,
    input: {
      author_name?: string;
      answers: QuestionItemAnswer[];
      note?: string;
    },
  ): Promise<{ question: Question; reply_message: Message }> {
    return request(`/api/v1/questions/${encodeURIComponent(questionId)}/answer`, {
      method: "POST",
      body: JSON.stringify(input),
    });
  },

  async cancelQuestion(questionId: string): Promise<Question> {
    const res = await request<{ question: Question }>(
      `/api/v1/questions/${encodeURIComponent(questionId)}/cancel`,
      { method: "POST" },
    );
    return res.question;
  },

  async exportMarkdown(slug: string): Promise<string> {
    const token = getStoredToken();
    const headers = new Headers();
    if (token) {
      headers.set("Authorization", `Bearer ${token}`);
    }
    const resp = await fetch(`/api/v1/rooms/${encodeURIComponent(slug)}/export.md`, { headers });
    if (!resp.ok) {
      throw new APIError(resp.status, "EXPORT_FAILED", resp.statusText);
    }
    return resp.text();
  },
};

export interface RoomSocketOptions {
  onEvent: (event: WSEvent) => void;
  onStateChange: (state: ConnectionState) => void;
}

export class RoomSocket {
  private ws: WebSocket | null = null;
  private closed = false;
  private reconnectAttempt = 0;
  private timer: number | null = null;
  private readonly opts: RoomSocketOptions;

  constructor(opts: RoomSocketOptions) {
    this.opts = opts;
  }

  connect(): void {
    this.closed = false;
    this.open();
  }

  reconnectNow(): void {
    if (this.timer !== null) {
      window.clearTimeout(this.timer);
      this.timer = null;
    }
    if (this.ws) {
      this.ws.close();
      this.ws = null;
    }
    this.reconnectAttempt = 0;
    if (!this.closed) {
      this.open();
    }
  }

  close(): void {
    this.closed = true;
    if (this.timer !== null) {
      window.clearTimeout(this.timer);
      this.timer = null;
    }
    if (this.ws) {
      this.ws.close();
      this.ws = null;
    }
  }

  private open(): void {
    this.opts.onStateChange(this.reconnectAttempt === 0 ? "connecting" : "reconnecting");
    const proto = window.location.protocol === "https:" ? "wss:" : "ws:";
    const token = getStoredToken();
    const qs = token ? `?token=${encodeURIComponent(token)}` : "";
    const url = `${proto}//${window.location.host}/ws${qs}`;

    const socket = new WebSocket(url);
    this.ws = socket;

    socket.onopen = () => {
      this.reconnectAttempt = 0;
      this.opts.onStateChange("connected");
    };

    socket.onmessage = (ev) => {
      if (typeof ev.data !== "string") return;
      try {
        const raw: unknown = JSON.parse(ev.data);
        const parsed = parseWSEvent(raw);
        if (parsed) {
          this.opts.onEvent(parsed);
        }
      } catch {
        // Ignore malformed frame.
      }
    };

    socket.onclose = () => {
      if (this.ws === socket) {
        this.ws = null;
      }
      if (this.closed) return;
      this.opts.onStateChange("reconnecting");
      const delay = Math.min(8000, 400 * Math.pow(1.6, this.reconnectAttempt));
      this.reconnectAttempt += 1;
      this.timer = window.setTimeout(() => {
        this.timer = null;
        if (!this.closed) {
          this.open();
        }
      }, delay);
    };

    socket.onerror = () => {
      socket.close();
    };
  }
}
