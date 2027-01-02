import { afterEach } from "bun:test";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import {
  AGENT_STREAM_PROTOCOL,
  type AgentStreamInterruptAnswer,
  type AgentStreamTurnFrame,
  agentStreamControlSubject,
  agentStreamFramesSubject,
  IDEMPOTENCY_KEY_HEADER,
  isAgentStreamTurnFrame,
  legacyAgentSubject,
  parseAgentStreamInterruptAnswer,
  type SessionAnswer,
} from "@legion/contracts";
import {
  type Block,
  type Cleanup,
  deleteRelayCapturingStreams,
  deliveryFor,
  messageStream,
  natsConnection,
  type OmpNatsGuard,
  ompNatsGuard,
  ompRoot,
  type Request,
  roleLaneEnvelope,
  sendRelayFrame,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import {
  type TemporaryDirectoryMaker,
  temporaryDirectories,
} from "@legion/test-fixtures/temporary-directories";
import { settled, timeLeft, until } from "@legion/test-fixtures/wait";
import { headers } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { z } from "zod";

export const stopped = {
  outcome: "stopped",
  v: AGENT_STREAM_PROTOCOL,
  withdrawn: [],
} satisfies AgentStreamInterruptAnswer;

export const AssistantEntry = z.object({
  type: z.literal("message"),
  message: z.object({ role: z.literal("assistant"), stopReason: z.string().optional() }),
});

export const ConversationLine = z.object({ type: z.enum(["message", "custom_message"]) });

export const UserEntry = z.object({
  type: z.literal("message"),
  message: z.object({
    role: z.literal("user"),
    tag: z.string().optional(),
    content: z.unknown(),
  }),
});

export const CardEntry = z.object({
  type: z.literal("custom_message"),
  content: z.unknown(),
  details: z.object({ handOver: z.string() }),
});

export function liveStopFixture(extensionDirectory: TemporaryDirectoryMaker) {
  const { skip, setup } = ompNatsGuard();
  const cleanup: Cleanup = [];
  return {
    skip,
    cleanup,
    extensionDirectory,
    openSession: <H>(extensions: readonly string[], launch: HostLaunch<H>) =>
      openSession(setup, cleanup, extensions, launch),
    startSession: (options?: SessionOptions) => startSession(setup, cleanup, options),
    close: async () => {
      const failures: unknown[] = [];
      for (const step of cleanup.splice(0).reverse()) {
        try {
          await step();
        } catch (error) {
          failures.push(error);
        }
      }
      if (failures.length === 1) throw failures[0];
      if (failures.length > 1) {
        throw new AggregateError(failures, `${failures.length} cleanup steps failed`, {
          cause: failures[0],
        });
      }
    },
  };
}

export function createLiveStopFixture() {
  const fixture = liveStopFixture(temporaryDirectories("live-stop-omp", { root: bunModuleRoot() }));
  afterEach(fixture.close);
  return fixture;
}

const RpcState = z.object({
  isSettled: z.boolean(),
  queuedMessages: z.object({ steering: z.array(z.string()) }),
  sessionFile: z.string(),
  sessionId: z.string(),
});

interface ModelTurn {
  readonly request: Request;
  reply(blocks: readonly Block[]): void;
  stream(text: string): void;
}

type ModelAnswer = readonly Block[] | { readonly stream: string } | "case";

function heldStream(text: string, id: string): ReadableStream<Uint8Array> {
  const wire = messageStream([{ type: "text", text }], id);
  const prefix = wire.slice(0, wire.indexOf("event: content_block_stop"));
  return new ReadableStream<Uint8Array>({
    start: (stream) => stream.enqueue(new TextEncoder().encode(prefix)),
  });
}

interface HostLaunch<H> {
  readonly profile: readonly string[];
  readonly listsSends: boolean;
  start(binary: string, host: OmpHostOptions, failed: (error: unknown) => void): H;
}

interface OmpHostOptions {
  readonly extensions: readonly string[];
  readonly home: string;
  readonly workspace: string;
  readonly sessions: string;
  readonly env: Record<string, string>;
}

interface SessionOptions {
  readonly extensions?: readonly string[];
  readonly heartbeatMs?: number;
}

async function startSession(
  setup: OmpNatsGuard["setup"],
  cleanup: Cleanup,
  { extensions = [], heartbeatMs }: SessionOptions = {}
) {
  const waiting = new Map<string, (frame: Record<string, unknown>) => void>();
  const events: object[] = [];
  const session = await openSession(setup, cleanup, extensions, {
    profile: [],
    listsSends: false,
    start(binary, host, failed) {
      const rpc = spawnRpc(
        binary,
        {
          ...host,
          env: {
            ...host.env,
            ...(heartbeatMs === undefined ? {} : { ENVOY_HEARTBEAT_MS: String(heartbeatMs) }),
          },
          onFrame: (frame) => {
            if ("type" in frame && frame.type === "response" && "id" in frame) {
              waiting.get(String(frame.id))?.(frame as Record<string, unknown>);
            } else {
              events.push(frame);
            }
          },
        },
        cleanup
      );
      void rpc.closed.catch(failed);
      return rpc;
    },
  });
  const rpc = session.host;
  const command = async (type: "abort" | "get_state") => {
    const id = randomUUID();
    const answer = Promise.withResolvers<Record<string, unknown>>();
    waiting.set(id, answer.resolve);
    try {
      rpc.send({ id, type });
      const response = await settled(type, Promise.race([answer.promise, rpc.closed]));
      if (response.success !== true) throw new Error(`${type} failed: ${JSON.stringify(response)}`);
      return response.data;
    } finally {
      waiting.delete(id);
    }
  };
  const state = async () => RpcState.parse(await command("get_state"));
  return {
    ...session,
    events,
    state,
    async escape() {
      await command("abort");
    },
    async waitForIdle() {
      return await session.observe("the host to settle", async () => {
        const current = await state();
        return current.isSettled ? current : undefined;
      });
    },
  };
}

async function openSession<H>(
  setup: OmpNatsGuard["setup"],
  cleanup: Cleanup,
  extensions: readonly string[],
  launch: HostLaunch<H>
) {
  const { binary, nats } = setup();
  const { root, home, workspace, sessions } = await ompRoot(binary, "live-stop-omp-", cleanup);
  const modelTurns: ModelTurn[] = [];
  const releaseModel: (() => void)[] = [];
  let answerModel: (request: Request) => ModelAnswer = () => "case";
  let modelRequests = 0;
  const stored = new Map<string, string>();
  const written: SessionAnswer[] = [];
  const sentAt = new Map<string, number>();
  const accepted = new Map<string, number>();
  const pluginAccept = new Map<string, number>();
  let heldAccept:
    | { asked: PromiseWithResolvers<string>; released: PromiseWithResolvers<void> }
    | undefined;
  const refused = new Set<string>();
  const { requests, base } = serveStandin(cleanup, async (url, body, incoming) => {
    if (url.pathname === "/anthropic/v1/messages") {
      const id = `msg_${modelRequests++}`;
      const sse = { headers: { "content-type": "text/event-stream" } };
      const request = { path: url.pathname, body };
      const answer = answerModel(request);
      if (answer !== "case" && "stream" in answer) {
        return new Response(heldStream(answer.stream, id), sse);
      }
      if (answer !== "case") return new Response(messageStream(answer, id), sse);
      const response = Promise.withResolvers<string | ReadableStream<Uint8Array>>();
      modelTurns.push({
        request,
        reply: (blocks) => response.resolve(messageStream(blocks, id)),
        stream: (text) => response.resolve(heldStream(text, id)),
      });
      releaseModel.push(() => response.resolve(messageStream([], id)));
      return new Response(await response.promise, sse);
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === "/api/v1/asks/open") return new Response("unavailable", { status: 503 });
    const answers = /^\/api\/v1\/agents\/([^/]+)\/answers$/.exec(url.pathname);
    if (answers?.[1] !== undefined) {
      const items = launch.listsSends ? written : [];
      return Response.json({
        session_id: decodeURIComponent(answers[1]),
        since: new Date(Date.now() - 72 * 3_600_000).toISOString(),
        total: items.length,
        items,
      });
    }
    const accept = /^\/api\/v1\/messages\/([^/]+)\/deliveries\/(\d+)\/accept$/.exec(url.pathname);
    if (accept?.[1] !== undefined) {
      const message = stored.get(accept[1]);
      if (message === undefined) return Response.json({ code: "NOT_FOUND" }, { status: 404 });
      if (refused.has(accept[1])) {
        const key = incoming.headers.get(IDEMPOTENCY_KEY_HEADER) ?? "";
        return Response.json(
          { code: "UNAUTHENTICATED", error: "the take is refused" },
          { status: 401, headers: { [IDEMPOTENCY_KEY_HEADER]: key } }
        );
      }
      const held = heldAccept;
      heldAccept = undefined;
      held?.asked.resolve(accept[1]);
      await held?.released.promise;
      if (!accepted.has(accept[1])) {
        accepted.set(accept[1], performance.now());
        const receiptToAccept = Number(body.plugin_receipt_to_accept_ms);
        if (Number.isFinite(receiptToAccept)) pluginAccept.set(accept[1], receiptToAccept);
      }
      return Response.json({
        message_id: accept[1],
        body: message,
        delivery: "steer",
        accepted_as: "user_turn",
        attempt: Number(accept[2]),
      });
    }
    const take = /^\/api\/v2\/comments\/([^/]+)\/deliveries\/(\d+)\/state$/.exec(url.pathname);
    if (take?.[1] !== undefined) {
      const post = stored.get(take[1]);
      if (post === undefined) return Response.json({ code: "DELIVERY_NOT_FOUND" }, { status: 404 });
      return Response.json({
        comment_id: take[1],
        body: post,
        delivery: "steer",
        accepted_as: "user_turn",
        attempt: Number(take[2]),
      });
    }
    const sid = typeof body.session_id === "string" ? body.session_id : "";
    return Response.json({
      session_id: sid,
      machine_id: "live-stop-machine",
      dir: workspace,
      topics: [],
      ...deliveryFor(url.pathname, body, sid),
    });
  });
  cleanup.push(async () => {
    for (const release of releaseModel) release();
  });
  await writeStandinProfile(home, base, launch.profile);

  const closed: { error?: unknown } = {};
  const host = launch.start(
    binary,
    {
      extensions: [join(import.meta.dir, "../extensions/envoy.ts"), ...extensions],
      home,
      workspace,
      sessions,
      env: {
        ENVOY_URL: base,
        ENVOY_NATS_URL: nats,
        DISPATCH_URL: base,
        DISPATCH_TOKEN: fixtureSecret("dsp"),
      },
    },
    (error) => {
      closed.error = error;
    }
  );
  function observe<T>(what: string, probe: () => T | Promise<T>) {
    return until(what, () => {
      if (closed.error !== undefined) throw closed.error;
      return probe();
    });
  }
  const sid = await observe("the session's registration", () => {
    const id = requests.find((request) => request.path === "/v1/interests/subscribe")?.body
      .session_id;
    return typeof id === "string" && id !== "" ? id : undefined;
  });
  const connection = await natsConnection(connect, nats, "the session's stream");
  cleanup.push(() => connection.close());
  await deleteRelayCapturingStreams(connection);
  const encoder = new TextEncoder();
  const control = agentStreamControlSubject(sid);
  const subject = legacyAgentSubject(sid);
  const frames: AgentStreamTurnFrame[] = [];
  let invalidFrame: unknown;
  const subscription = connection.subscribe(agentStreamFramesSubject(sid), {
    callback(error, message) {
      if (error !== null) {
        invalidFrame = error;
        return;
      }
      const frame: unknown = message.json();
      if (
        typeof frame !== "object" ||
        frame === null ||
        !("kind" in frame) ||
        frame.kind !== "turn"
      ) {
        return;
      }
      if (isAgentStreamTurnFrame(frame)) frames.push(frame);
      else invalidFrame = frame;
    },
  });
  await connection.flush();
  await connection.request(control, JSON.stringify({ type: "replay", v: AGENT_STREAM_PROTOCOL }), {
    timeout: Math.floor(timeLeft()),
  });
  const ping = setInterval(() => {
    connection.publish(control, JSON.stringify({ type: "watch", v: AGENT_STREAM_PROTOCOL }));
  }, 5_000);
  cleanup.push(async () => {
    clearInterval(ping);
    subscription.unsubscribe();
  });
  let seq = 0;
  let modelIndex = 0;
  const relay = async (payload: string) => {
    seq += 1;
    await sendRelayFrame({
      connection,
      newHeaders: headers,
      sessionID: sid,
      subject,
      payload: encoder.encode(payload),
      seq,
      stopped: closed,
    });
  };

  return {
    accepted,
    frames,
    host,
    pluginAccept,
    requests,
    observe,
    root,
    sentAt,
    sessions,
    sid,
    answerModels(answer: (request: Request) => ModelAnswer) {
      answerModel = answer;
    },
    holdNextAccept() {
      const held = {
        asked: Promise.withResolvers<string>(),
        released: Promise.withResolvers<void>(),
      };
      heldAccept = held;
      cleanup.push(async () => held.released.resolve());
      return { asked: held.asked.promise, release: () => held.released.resolve() };
    },
    async card(text: string) {
      await relay(roleLaneEnvelope("notifications.role.live-stop", text, randomUUID()));
    },
    async send(body: string, { isAccepted = true }: { readonly isAccepted?: boolean } = {}) {
      const id = randomUUID();
      const label = `send-${id.slice(0, 8)}`;
      stored.set(id, body);
      if (!isAccepted) refused.add(id);
      const actor = { id: "alice", kind: "user" };
      const createdAt = new Date().toISOString();
      written.unshift({
        kind: "message",
        relation: "sent_you_a_message",
        id,
        at: createdAt,
        author: actor,
        text: body,
        owner: null,
        ref: null,
        href: `/agents/${sid}/live`,
        targeted: true,
      });
      const envelope = {
        controller_delivery: "deliberate",
        dedupe_key: label,
        event_id: `dispatch-${label}`,
        issued_at: Date.now(),
        payload: JSON.stringify({
          event: {
            actor,
            issue_key: null,
            payload: {
              author: actor,
              body,
              created_at: createdAt,
              deliveries: [],
              id,
              in_reply_to: null,
              issue_key: null,
              target: `session:${sid}`,
            },
            type: "message.created",
          },
          delivery: { attempt: 1, mode: "steer" },
        }),
        payload_summary: body,
        source: "dispatch",
        source_event_id: "1",
        topic: subject,
        trace_id: label,
      };
      sentAt.set(id, performance.now());
      await relay(JSON.stringify(envelope));
      return id;
    },
    async post(body: string) {
      const id = randomUUID();
      const label = `post-${id.slice(0, 8)}`;
      stored.set(id, body);
      const actor = { id: "alice", kind: "user" };
      const target = `session:${sid}`;
      const createdAt = new Date().toISOString();
      const envelope = {
        controller_delivery: "deliberate",
        dedupe_key: label,
        event_id: `dispatch-${label}`,
        issued_at: Date.now(),
        payload: JSON.stringify({
          event: {
            id: 0,
            seq: 0,
            type: "comment.created",
            issue_key: null,
            artifact_id: null,
            project: "",
            actor,
            notify: false,
            created_at: createdAt,
            payload: {
              id,
              issue_key: null,
              artifact_id: null,
              artifact_name: "",
              direct_session_id: sid,
              broadcast_id: null,
              author: actor,
              body,
              reply_to: null,
              answers: null,
              ask_id: null,
              created_at: createdAt,
              edited_at: null,
              deleted_at: null,
              deleted_by: null,
              mentions: [{ target, delivery: "steer", session_id: sid }],
              deliveries: [],
              reply_block: null,
            },
          },
          delivery: { attempt: 1, mode: "steer", comment_id: id, target },
        }),
        payload_summary: body,
        source: "dispatch",
        source_event_id: "1",
        topic: subject,
        trace_id: label,
      };
      await relay(JSON.stringify(envelope));
      return id;
    },
    async nextModel(what: string) {
      const turn = await observe(what, () => modelTurns[modelIndex]);
      modelIndex += 1;
      return turn;
    },
    async heartbeats(count: number) {
      const registrations = () =>
        requests.filter(({ path }) => path === "/v1/interests/subscribe").length;
      const due = registrations() + count;
      await observe(`${count} more heartbeats`, () => registrations() >= due);
    },
    async runningAfter(index: number) {
      return await observe("the live view's running turn", () => {
        if (invalidFrame !== undefined) {
          throw new Error(`Invalid turn frame: ${JSON.stringify(invalidFrame)}`);
        }
        const frame = frames[index];
        if (frame === undefined) return undefined;
        if (!frame.running || !frame.stoppable)
          throw new Error(`Expected a stoppable turn: ${JSON.stringify(frame)}`);
        return frame.turnId;
      });
    },
    async interrupt(turnId: string, limitMs = Math.floor(timeLeft())) {
      const data = JSON.stringify({ type: "interrupt", turnId, v: AGENT_STREAM_PROTOCOL });
      const answer = await connection.request(control, data, { timeout: limitMs });
      const parsed = parseAgentStreamInterruptAnswer(answer.json());
      if (parsed === null) throw new Error(`Invalid stop answer: ${answer.string()}`);
      return parsed;
    },
  };
}
