/** One attempt of a person's message or direct post, with the fields that Dispatch answers a read with. */
interface StoredAttempt {
  readonly resource: "message" | "comment";
  readonly id: string;
  readonly attempt: number;
  readonly body: string;
  readonly mode: string;
  readonly target: string;
  acceptKey: string | null | undefined;
  state: "sent" | "failed";
  error: string | null;
  replied: boolean;
  withdrawn: boolean;
}

/** What a session posts as its reply to one attempt. */
interface Reply extends Record<string, unknown> {
  readonly attempt?: number;
  readonly error?: string;
}

/** Dispatch's side of what a person sends a session. It takes one accept of an attempt, as the service does. */
export class RecordedDispatch {
  readonly replies: { readonly path: string; readonly body: Reply }[] = [];
  /** The attempts it was asked to accept, as `<message>#<attempt>`. */
  readonly accepts: string[] = [];
  /** The messages it was asked to read. */
  readonly reads: string[] = [];
  /** Whether it answers each read of a message with an outage. */
  silent = false;
  /** What each read of a message waits for before it is answered. */
  readsWaitFor: Promise<void> | undefined;
  /** Whether it takes one attempt of a message in all, and only the latest, as the service does. */
  oncePerMessage: boolean;
  /** Whether it refuses the accept of a message that a Stop withdrew, as it always does for a comment. */
  refusesWithdrawn: boolean;
  readonly #attempts: Map<string, StoredAttempt>;

  constructor(earlier?: RecordedDispatch) {
    this.oncePerMessage = earlier?.oncePerMessage ?? false;
    this.refusesWithdrawn = earlier?.refusesWithdrawn ?? false;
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

  /** Stores a message that an earlier process of the session had accepted. */
  storesAccepted(raw: string): void {
    const stored = this.stores(raw);
    if (stored !== undefined) stored.acceptKey = "an earlier process";
  }

  /** Stores a message whose attempt failed before any session accepted it. */
  storesFailed(raw: string, error: string): void {
    const stored = this.stores(raw);
    if (stored !== undefined) Object.assign(stored, { state: "failed", error });
  }

  /** Takes a Stop's answer, which marks each message it names. */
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
      return taken === stored && taken.acceptKey === key ? undefined : "ACCEPT_ALREADY_ACCEPTED";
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
    const stored = this.#attempts.get(`${id}#${attempt}`);
    if (stored === undefined) {
      return Response.json({ code: "NOT_FOUND", error: "no attempt" }, { status: 404, headers });
    }
    const code = this.#refusal(stored, key);
    if (code !== undefined) {
      return Response.json({ code, error: "not accepted" }, { status: 409, headers });
    }
    stored.acceptKey = key;
    return Response.json({ ...this.#row(stored), body: stored.body }, { headers });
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
    return latest.resource === "comment"
      ? Response.json({ comment: { ...post, artifact_id: null }, replies: [] }, { headers })
      : Response.json(
          { message: { ...post, in_reply_to: null, target: latest.target }, replies: [] },
          { headers }
        );
  }

  #reply(path: string, id: string, body: Reply, headers: Record<string, string>): Response {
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
    const accept = /^deliveries\/(\d+)\/(?:accept|state)$/.exec(path[2] ?? "");
    if (accept !== null) return this.#accept(id, Number(accept[1]), key, headers);
    if (init?.method === "POST" && (path[2] === "reply" || path[2] === "direct-replies")) {
      const body = JSON.parse(init.body?.toString() ?? "{}") as Reply;
      return this.#reply(url.pathname, id, body, headers);
    }
    if (path[2] === undefined) return this.#read(id, headers);
    return Response.json({ code: "NOT_FOUND", error: "no message" }, { status: 404, headers });
  }
}
