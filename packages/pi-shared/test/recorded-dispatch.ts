const REPLIES = /^\/api\/v2\/(?:messages|comments)\/[^/]+\/(?:direct-)?replies$/;

type LostTake = "KEY_COMMITTED" | "KEY_REUSED";

export interface FlatAttempt {
  readonly attempt: number;
  readonly session_id: string | null;
  readonly comment_id?: string;
  readonly target?: string;
}

export function asCommentItem<
  Post extends { readonly id: string; readonly deliveries: readonly FlatAttempt[] },
>(post: Post) {
  const targets = new Set(post.deliveries.map(({ target }) => target));
  return {
    ...post,
    state: "open",
    mentions: [],
    deliveries: [...targets].map((target) => ({
      id: `${post.id}:${target}`,
      target,
      attempts: post.deliveries
        .filter((sent) => sent.target === target)
        .map(({ comment_id: _, target: __, session_id: agent, ...attempt }) => ({
          ...attempt,
          agent,
        })),
    })),
  };
}

interface StoredAttempt {
  readonly resource: "message" | "comment";
  readonly id: string;
  readonly attempt: number;
  readonly body: string;
  readonly mode: string;
  readonly target: string;
  acceptKey: string | null | undefined;
  lostTake: LostTake | undefined;
  state: "sent" | "failed";
  error: string | null;
  replied: boolean;
  withdrawn: boolean;
}

interface Reply extends Record<string, unknown> {
  readonly attempt?: number;
  readonly error?: string;
}

export class RecordedDispatch {
  readonly replies: { readonly path: string; readonly body: Reply }[] = [];
  readonly accepts: string[] = [];
  readonly takeKeys: (string | null)[] = [];
  readonly reads: string[] = [];
  silent = false;
  refusesReads: { readonly status: 401 | 403 | 404; readonly code: string } | undefined;
  refusesReplies: { readonly status: 403 | 503; readonly code: string } | undefined;
  keepsRefusals = false;
  refusesTakes: { readonly status: 401 | 422 | 503; readonly code: string } | undefined;
  readonly refusedReplies: { readonly code: string; readonly body: Reply }[] = [];
  readsWaitFor: Promise<void> | undefined;
  repliesWaitFor: Promise<void> | undefined;
  oncePerMessage: boolean;
  refusesWithdrawn: boolean;
  givesCommentItems = false;
  readonly #attempts: Map<string, StoredAttempt>;
  readonly #replyKeys: Set<string>;
  readonly #refusedKeys = new Map<string, NonNullable<RecordedDispatch["refusesReplies"]>>();

  constructor(earlier?: RecordedDispatch) {
    this.oncePerMessage = earlier?.oncePerMessage ?? false;
    this.refusesWithdrawn = earlier?.refusesWithdrawn ?? false;
    this.#replyKeys = new Set(earlier === undefined ? [] : earlier.#replyKeys);
    this.#attempts = new Map(
      [...(earlier === undefined ? [] : earlier.#attempts)].map(([key, attempt]) => [
        key,
        { ...attempt },
      ])
    );
  }

  stores(raw: string): StoredAttempt | undefined {
    const { payload } = JSON.parse(raw) as { readonly payload?: string };
    if (payload === undefined) return undefined;
    const { event, delivery } = JSON.parse(payload) as {
      readonly event: {
        readonly payload: { readonly id: string; readonly body: string; readonly target: string };
      };
      readonly delivery?: {
        readonly attempt: number;
        readonly mode: string;
        readonly comment_id?: string;
        readonly target?: string;
      };
    };
    if (delivery === undefined) return undefined;
    const { id, body } = event.payload;
    const { attempt, mode } = delivery;
    const key = `${id}#${attempt}`;
    const kept = this.#attempts.get(key);
    const stored: StoredAttempt = {
      acceptKey: undefined,
      lostTake: undefined,
      state: "sent",
      error: null,
      replied: false,
      withdrawn: false,
      ...kept,
      resource: delivery.comment_id === undefined ? "message" : "comment",
      id,
      attempt,
      body,
      mode,
      target: delivery.target ?? event.payload.target,
    };
    this.#attempts.set(key, stored);
    return stored;
  }

  storesAccepted(raw: string): void {
    const stored = this.stores(raw);
    if (stored !== undefined) stored.acceptKey = "an earlier process";
  }

  storesFailed(raw: string, error: string): void {
    const stored = this.stores(raw);
    if (stored !== undefined) Object.assign(stored, { state: "failed", error });
  }

  losesTakes(code: LostTake): void {
    for (const attempt of this.#attempts.values()) {
      if (attempt.acceptKey !== undefined) attempt.lostTake = code;
    }
  }

  takesStop(withdrawn: readonly string[]): void {
    for (const id of withdrawn) {
      const latest = this.#of(id).at(-1);
      if (latest !== undefined) latest.withdrawn = true;
    }
  }

  #of(id: string): StoredAttempt[] {
    return [...this.#attempts.values()]
      .filter((attempt) => attempt.id === id)
      .sort((left, right) => left.attempt - right.attempt);
  }

  #refusal(stored: StoredAttempt, key: string | null): string | undefined {
    const sent = this.oncePerMessage ? this.#of(stored.id) : [stored];
    const taken = sent.find(({ acceptKey }) => acceptKey !== undefined);
    if (taken !== undefined) {
      if (taken !== stored) return "ACCEPT_ALREADY_ACCEPTED";
      if (taken.acceptKey === key) return taken.lostTake;
      return stored.resource === "message" ? undefined : "ACCEPT_ALREADY_ACCEPTED";
    }
    if (sent.at(-1) !== stored) return "ACCEPT_SUPERSEDED";
    if (stored.state === "failed") return "ACCEPT_FAILED";
    return stored.withdrawn && (this.refusesWithdrawn || stored.resource === "comment")
      ? "ACCEPT_WITHDRAWN"
      : undefined;
  }

  #accept(
    id: string,
    attempt: number,
    key: string | null,
    headers: Record<string, string>
  ): Response {
    this.accepts.push(`${id}#${attempt}`);
    this.takeKeys.push(key);
    if (this.refusesTakes !== undefined) {
      const { status, code } = this.refusesTakes;
      return Response.json({ code, error: "the take is refused" }, { status, headers });
    }
    const stored = this.#attempts.get(`${id}#${attempt}`);
    if (stored === undefined) {
      return Response.json({ code: "NOT_FOUND", error: "no attempt" }, { status: 404, headers });
    }
    const code = this.#refusal(stored, key);
    if (code !== undefined) {
      const status = code === "KEY_REUSED" ? 422 : 409;
      return Response.json({ code, error: "not accepted" }, { status, headers });
    }
    const isRepeat = stored.acceptKey !== undefined && stored.acceptKey !== key;
    if (!isRepeat) stored.acceptKey = key;
    return Response.json(
      { ...this.#row(stored), body: stored.body, ...(isRepeat && { already_accepted: true }) },
      { headers }
    );
  }

  #row(stored: StoredAttempt) {
    const at = new Date().toISOString();
    const accepted = stored.acceptKey !== undefined;
    return {
      accepted_as: accepted ? "user_turn" : null,
      accepted_at: accepted ? at : null,
      attempt: stored.attempt,
      created_at: at,
      delivery: stored.mode,
      duplicate: false,
      envelope_id: null,
      error: stored.error,
      ...(stored.resource === "comment"
        ? { comment_id: stored.id, target: stored.target }
        : { message_id: stored.id }),
      reply_id: stored.replied ? "66666666-6666-4666-8666-666666666666" : null,
      requested_by: { id: "alice", kind: "user" },
      session_id: stored.target.replace(/^session:/, ""),
      state: stored.state,
      ...(stored.withdrawn && { withdrawn_at: at }),
    };
  }

  async #read(id: string, headers: Record<string, string>): Promise<Response> {
    this.reads.push(id);
    await this.readsWaitFor;
    if (this.silent) {
      return Response.json({ code: "UNAVAILABLE", error: "no answer" }, { status: 503, headers });
    }
    if (this.refusesReads !== undefined) {
      const { status, code } = this.refusesReads;
      return Response.json({ code, error: "the read is refused" }, { status, headers });
    }
    const sent = this.#of(id);
    const latest = sent.at(-1);
    if (latest === undefined) {
      return Response.json({ code: "NOT_FOUND", error: "no message" }, { status: 404, headers });
    }
    const post = {
      author: { id: "alice", kind: "user" },
      body: latest.body,
      broadcast_id: null,
      created_at: new Date().toISOString(),
      deleted_at: null,
      deleted_by: null,
      deliveries: sent.map((attempt) => this.#row(attempt)),
      edited_at: null,
      id,
      issue_key: null,
      reply_block: null,
    };
    if (latest.resource === "comment") {
      const comment = this.givesCommentItems
        ? asCommentItem(post)
        : { ...post, mentions: [], resolved: false };
      return Response.json(
        { comment: { ...comment, artifact_id: null }, replies: [] },
        { headers }
      );
    }
    return Response.json(
      { message: { ...post, in_reply_to: null, target: latest.target }, replies: [] },
      { headers }
    );
  }

  #reply(
    path: string,
    id: string,
    body: Reply,
    key: string | null,
    headers: Record<string, string>
  ): Response {
    if (key !== null && this.#replyKeys.has(key)) {
      return Response.json({}, { status: 201, headers });
    }
    if (key !== null) this.#replyKeys.add(key);
    this.replies.push({ path, body });
    const stored = this.#attempts.get(`${id}#${body.attempt}`);
    if (stored !== undefined && !stored.replied) {
      if (body.error === undefined) {
        Object.assign(stored, { replied: true, state: "sent", error: null });
      } else if (stored.state !== "failed") {
        Object.assign(stored, { state: "failed", error: body.error });
      }
    }
    return Response.json({}, { status: 201, headers });
  }

  answer(url: URL, init: RequestInit | undefined): Response | Promise<Response> | undefined {
    const path = /^\/api\/v[12]\/(?:messages|comments)\/([^/]+)(?:\/(.*))?$/.exec(url.pathname);
    const id = path?.[1];
    if (path === null || id === undefined) return undefined;
    const key = new Headers(init?.headers).get("Idempotency-Key");
    const headers: Record<string, string> = key === null ? {} : { "Idempotency-Key": key };
    const accept = /^deliveries\/(\d+)\/state$/.exec(path[2] ?? "");
    if (accept !== null) return this.#accept(id, Number(accept[1]), key, headers);
    if (init?.method === "POST" && REPLIES.test(url.pathname)) {
      const body = JSON.parse(init.body?.toString() ?? "{}") as Reply;
      const refusal = this.#refusedKeys.get(key ?? "") ?? this.refusesReplies;
      if (refusal !== undefined) {
        const { status, code } = refusal;
        if (this.keepsRefusals && key !== null) this.#refusedKeys.set(key, refusal);
        this.refusedReplies.push({ code, body });
        return Response.json({ code, error: "the reply is refused" }, { status, headers });
      }
      const reply = (): Response => this.#reply(url.pathname, id, body, key, headers);
      return this.repliesWaitFor?.then(reply) ?? reply();
    }
    if (path[2] === undefined) return this.#read(id, headers);
    return Response.json({ code: "NOT_FOUND", error: "no message" }, { status: 404, headers });
  }
}
