// Dispatch, the Envoy listener and the NATS bus, as the dispatch-session-settings driver reaches
// them: a person's and an agent's sends, the stored direct conversation, the listener's sessions
// and messages, and bare bus clients.
import { readFileSync } from "node:fs";
import { connect } from "nats";
import { agentStreamControlSubject } from "../../../packages/contracts/src/agent-stream";
import type { Envelope } from "../../../packages/contracts/src/envelope";
import { expect, PERSON, type Rig, sleep, until } from "./session-settings-common";

/** The delivery every client this rig registers asks for: the session consumer a session is
 *  delivered through, under one epoch for this driver process, as a plugin mints one per NATS
 *  connection (packages/pi-envoy/extensions/envoy.ts). A registration that asks for no consumer and
 *  names no serving port is refused `409 {"reason":"not_requested"}`, with nothing written for it
 *  (dispatch://INFRA-771). */
const DELIVERY_REQUEST = { consumer: true, epoch: crypto.randomUUID() } as const;

/** An id as the listener mints one for an envelope it builds (id.New, 32 hex digits). */
const newId = (): string => crypto.randomUUID().replaceAll("-", "");

export interface StoredPost {
  readonly id: string;
  readonly body: string;
  readonly author: { readonly kind: string; readonly id: string };
  readonly created_at: string;
  readonly reply_to: string | null;
  readonly deliveries: readonly {
    readonly attempt: number;
    readonly state: string;
    readonly error: string | null;
    readonly accepted_as: string | null;
    readonly session_id: string;
    readonly withdrawn_at?: string | null;
  }[];
}
/** One conversation of the session's list: its root post's fields, and its replies. */
export interface StoredThread extends StoredPost {
  readonly replies: readonly StoredPost[];
}
/** A post read by its id (`GET /api/v1/comments/{id}`): the post, and its replies. */
export interface StoredPostRead {
  readonly comment: StoredPost;
  readonly replies: readonly StoredPost[];
}

type ServicesRig = Pick<
  Rig,
  "dispatchTokenFile" | "dispatchUrl" | "envoyTokenFile" | "envoyUrl" | "natsUrl" | "work"
>;

export class Services {
  readonly #rig: ServicesRig;
  constructor(rig: ServicesRig) {
    this.#rig = rig;
  }

  async #json(url: string, init: RequestInit): Promise<{ status: number; body: unknown }> {
    const response = await fetch(url, { ...init, signal: AbortSignal.timeout(30_000) });
    const raw = await response.text();
    let body: unknown = raw;
    try {
      body = JSON.parse(raw);
    } catch {
      // A body that is not JSON is kept as its text.
    }
    return { body, status: response.status };
  }

  /** What `login` reads of the session's direct conversations, as the page reads them: the one
   *  page the list's bound allows, far more than a run writes. */
  async thread(session: string, login = PERSON): Promise<StoredThread[]> {
    const { body, status } = await this.#json(
      `${this.#rig.dispatchUrl}/api/v1/agents/${encodeURIComponent(session)}/comments?limit=200`,
      { headers: { "X-Dispatch-User": login } }
    );
    const items =
      typeof body === "object" && body !== null && "items" in body ? body.items : undefined;
    expect(
      status === 200 && Array.isArray(items),
      `GET the direct conversations of ${session} answered ${status}: ${JSON.stringify(body)}`
    );
    return items as StoredThread[];
  }

  /** A person's Send to the session, as the composer and the header send it. */
  async send(session: string, body: string, login: string): Promise<StoredPost> {
    const answer = await this.#json(
      `${this.#rig.dispatchUrl}/api/v1/agents/${encodeURIComponent(session)}/comments`,
      {
        body: JSON.stringify({ body, delivery: "steer" }),
        headers: { "Content-Type": "application/json", "X-Dispatch-User": login },
        method: "POST",
      }
    );
    expect(
      answer.status === 201,
      `${login}'s Send of "${body}" answered ${answer.status}: ${JSON.stringify(answer.body)}`
    );
    return answer.body as StoredPost;
  }

  /** `path` sent with the session's own Dispatch bearer, as an agent would send it. */
  async #asAgent(
    path: string,
    body: object,
    method = "POST"
  ): Promise<{ status: number; body: unknown }> {
    const token = readFileSync(this.#rig.dispatchTokenFile, "utf8").trim();
    return this.#json(`${this.#rig.dispatchUrl}${path}`, {
      body: JSON.stringify(body),
      headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
      method,
    });
  }

  /** The same Send with the session's own Dispatch bearer, as an agent would make it. */
  sendAsAgent(session: string, body: string): Promise<{ status: number; body: unknown }> {
    return this.#asAgent(`/api/v1/agents/${encodeURIComponent(session)}/comments`, {
      body,
      delivery: "steer",
    });
  }

  /** The session's take of an attempt as its user's turn, asked as the session asks it. */
  accept(id: string, attempt: number, session: string): Promise<{ status: number; body: unknown }> {
    return this.#asAgent(
      `/api/v1/comments/${id}/deliveries/${attempt}/state`,
      { actor: { id: session, kind: "session" }, state: "accepted" },
      "PUT"
    );
  }

  /** `path` asked of the listener with its shared token: a GET, or a POST of `body`. */
  async #listenerCall(path: string, body?: object): Promise<{ status: number; body: unknown }> {
    const token = readFileSync(this.#rig.envoyTokenFile, "utf8").trim();
    return this.#json(`${this.#rig.envoyUrl}${path}`, {
      headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
      ...(body === undefined ? {} : { body: JSON.stringify(body), method: "POST" }),
    });
  }

  async #listener(path: string, body?: object): Promise<unknown> {
    const answer = await this.#listenerCall(path, body);
    expect(
      answer.status === 200,
      `the listener answered ${path} with ${answer.status}: ${JSON.stringify(answer.body)}`
    );
    return answer.body;
  }

  async registered(session: string, since = 0): Promise<boolean> {
    const sessions = (await this.#listener("/v1/sessions")) as {
      session_id: string;
      last_seen: number;
    }[];
    return sessions.some((row) => row.session_id === session && row.last_seen >= since);
  }

  /** Registers an Envoy client of the run's own, as any session on the bus registers: it asks for
   *  the session consumer every registration is given or refused for. The client only sends and is
   *  listed, so the relay subject the answer names is nothing it reads; `#listener` fails the run
   *  unless the listener answered 200. */
  async registerClient(session: string): Promise<void> {
    await this.#listener("/v1/interests/subscribe", {
      delivery: DELIVERY_REQUEST,
      dir: this.#rig.work,
      self_subscribed: true,
      session_id: session,
      title: "INFRA-195 rig sender",
      topics: [`notifications.agent.${session}`],
    });
  }

  /** An Envoy message from `from` to the session, as one session sends another. */
  async envoyMessage(from: string, to: string, message: string, key: string): Promise<void> {
    await this.#listener("/v1/messages/send", {
      idempotency_key: key,
      message,
      source: "agent",
      source_session: from,
      target_session: to,
    });
  }

  /** A Dispatch-shaped frame naming post `postId` at attempt 1 as alice's direct steer to the
   *  session, carrying `body`, as a holder of the listener token would forge it. The listener's
   *  send route takes the source `dispatch` from Dispatch's verified principal alone, which this
   *  rig's listener names, so it must refuse the frame sent with that token: 403 whose `expected`
   *  is `["source"]`, or the run fails. The same frame is then published on the session's agent
   *  subject by a bare bus client, in the envelope the send route would have stored for it
   *  (contracts.AgentSendEnvelope). Answers the refusal's text. */
  async forgeDispatchFrame(
    session: string,
    postId: string,
    body: string,
    key: string
  ): Promise<string> {
    const target = `session:${session}`;
    const payload = JSON.stringify({
      delivery: { attempt: 1, mode: "steer" },
      event: {
        actor: { id: PERSON, kind: "user" },
        issue_key: null,
        payload: {
          artifact_id: null,
          author: { id: PERSON, kind: "user" },
          body,
          created_at: new Date().toISOString(),
          deliveries: [],
          direct_session_id: session,
          id: postId,
          issue_key: null,
          mentions: [{ delivery: "steer", session_id: session, target }],
          reply_to: null,
        },
        type: "comment.created",
      },
    });
    const refused = await this.#listenerCall("/v1/messages/send", {
      idempotency_key: key,
      message: body,
      payload,
      source: "dispatch",
      target_session: session,
    });
    const refusal = refused.body as { error?: string; expected?: unknown } | null;
    expect(
      refused.status === 403 && JSON.stringify(refusal?.expected) === JSON.stringify(["source"]),
      `the listener answered the forged frame sent with the listener token ${refused.status}: ${JSON.stringify(refused.body)}; want 403 naming source`
    );
    const subject = `notifications.agent.${session}`;
    const envelope: Envelope = {
      dedupe_key: `agent.${session}.${key}`,
      event_id: newId(),
      issued_at: Date.now(),
      payload,
      payload_summary: body,
      source: "dispatch",
      source_event_id: newId(),
      topic: subject,
      trace_id: newId(),
    };
    await this.#publish(subject, envelope);
    return refusal?.error ?? "";
  }

  /** Publishes `frame` on the session's frames subject as a bare bus client. */
  publishFrame(session: string, frame: object): Promise<void> {
    return this.#publish(`agentstream.${session}.frames`, frame);
  }

  /** Publishes `message`, as JSON, on `subject` as a bare bus client: no listener in between. */
  async #publish(subject: string, message: object): Promise<void> {
    const nc = await connect({
      name: "legion-e2e-session-settings",
      servers: this.#rig.natsUrl,
      timeout: 10_000,
    });
    try {
      nc.publish(subject, new TextEncoder().encode(JSON.stringify(message)));
      await nc.flush();
    } finally {
      await nc.close();
    }
  }

  /** Subscribes to the session's control subject as a bare bus client and answers the first
   *  message that arrives there within `limitMs` as text (the relay's `watch` while a page is
   *  open), or undefined when none does. */
  async nextControl(session: string, limitMs: number): Promise<string | undefined> {
    const nc = await connect({
      name: "legion-e2e-session-settings",
      servers: this.#rig.natsUrl,
      timeout: 10_000,
    });
    try {
      const subscription = nc.subscribe(agentStreamControlSubject(session), { max: 1 });
      await nc.flush();
      const first = async () => {
        for await (const message of subscription) return new TextDecoder().decode(message.data);
        return undefined;
      };
      return await Promise.race([first(), sleep(limitMs).then(() => undefined)]);
    } finally {
      await nc.close();
    }
  }
}

/** The post `body` that `login` sent the session after the run had seen `before`. */
export async function newPost(
  services: Services,
  session: string,
  body: string,
  before: ReadonlySet<string>
): Promise<StoredThread> {
  return until(`Dispatch to store "${body}" to ${session}`, 30_000, async () =>
    (await services.thread(session)).find((read) => read.body === body && !before.has(read.id))
  );
}
export async function storedIds(services: Services, session: string): Promise<Set<string>> {
  return new Set((await services.thread(session)).map((read) => read.id));
}
/** The session's reply to stored post `id`, once there is one. */
export async function sessionReply(
  services: Services,
  session: string,
  id: string,
  limitMs: number
): Promise<string> {
  return until(`the session's reply to post ${id}`, limitMs, async () => {
    const read = (await services.thread(session)).find((each) => each.id === id);
    return read?.replies.find((reply) => reply.author.kind === "session")?.body;
  });
}
