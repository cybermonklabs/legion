import { readFileSync } from "node:fs";
import { testCall } from "@legion/test-fixtures/test-call";
import { connect } from "@nats-io/transport-node";
import { agentStreamControlSubject } from "../../../packages/contracts/src/agent-stream";
import type { Envelope } from "../../../packages/contracts/src/envelope";
import { expect, PERSON, type Rig, sleep, until } from "./session-settings-common";

const DELIVERY_REQUEST = { consumer: true, epoch: crypto.randomUUID() } as const;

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
    readonly created_at: string;
    readonly accepted_at: string | null;
    readonly error: string | null;
    readonly accepted_as: string | null;
    readonly session_id: string;
    readonly withdrawn_at?: string | null;
  }[];
}
export interface StoredThread extends StoredPost {
  readonly replies: readonly StoredPost[];
}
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
    const response = await fetch(url, {
      ...init,
      headers: { ...Object.fromEntries(new Headers(init.headers)), ...testCall },
      signal: AbortSignal.timeout(30_000),
    });
    const raw = await response.text();
    let body: unknown = raw;
    try {
      body = JSON.parse(raw);
    } catch {}
    return { body, status: response.status };
  }

  async thread(session: string, login = PERSON): Promise<StoredThread[]> {
    const { body, status } = await this.#json(
      `${this.#rig.dispatchUrl}/api/v2/agents/${encodeURIComponent(session)}/comments?limit=200`,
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

  async send(session: string, body: string, login: string): Promise<StoredPost> {
    const answer = await this.#json(
      `${this.#rig.dispatchUrl}/api/v2/agents/${encodeURIComponent(session)}/comments`,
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

  sendAsAgent(session: string, body: string): Promise<{ status: number; body: unknown }> {
    return this.#asAgent(`/api/v2/agents/${encodeURIComponent(session)}/comments`, {
      body,
      delivery: "steer",
    });
  }

  accept(id: string, attempt: number, session: string): Promise<{ status: number; body: unknown }> {
    return this.#asAgent(
      `/api/v2/comments/${id}/deliveries/${attempt}/state`,
      { actor: { id: session, kind: "session" }, state: "accepted" },
      "PUT"
    );
  }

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

  async envoyMessage(from: string, to: string, message: string, key: string): Promise<void> {
    await this.#listener("/v1/messages/send", {
      idempotency_key: key,
      message,
      source: "agent",
      source_session: from,
      target_session: to,
    });
  }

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

  publishFrame(session: string, frame: object): Promise<void> {
    return this.#publish(`agentstream.${session}.frames`, frame);
  }

  async #publish(subject: string, message: object): Promise<void> {
    const nc = await connect({
      name: "legion-e2e-session-settings",
      servers: this.#rig.natsUrl,
      timeout: 10_000,
    });
    try {
      nc.publish(subject, JSON.stringify(message));
      await nc.flush();
    } finally {
      await nc.close();
    }
  }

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
