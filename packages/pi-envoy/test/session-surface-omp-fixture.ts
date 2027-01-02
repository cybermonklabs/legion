import { afterAll, afterEach, beforeAll } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import {
  type Block,
  type Cleanup,
  deleteRelayCapturingStreams,
  messageStream,
  natsConnection,
  ompRoot,
  type Request,
  type Rpc,
  sendRelayFrame,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { settled, span, until as waitUntil } from "@legion/test-fixtures/wait";
import { errors, headers, type NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { z } from "zod";
import { SHELL_RECORD_FILE, type ShellCommandRecord } from "../src/typed-shell";
import { NO_WINDOW_MODEL } from "./no-window-provider";

const omp = process.env.LEGION_TEST_OMP;
const natsUrl = process.env.LEGION_TEST_NATS_URL;
const onActions = process.env.GITHUB_ACTIONS === "true";
export const skip = (omp === undefined || natsUrl === undefined) && !onActions;
const DISPATCH_TOKEN = fixtureSecret("dsp");

function setup(): { readonly binary: string; readonly nats: string } {
  if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
  if (natsUrl === undefined) throw new Error("LEGION_TEST_NATS_URL is unset on GitHub Actions");
  return { binary: omp, nats: natsUrl };
}

export function createSurfaceFixture() {
  const cleanup: Cleanup = [];
  const caseCleanup: Cleanup = [];
  beforeAll(async () => {
    if (skip) return;
    const probe = await natsConnection(connect, setup().nats, "the check that NATS is real");
    try {
      if (typeof probe.getServer !== "function") {
        throw new Error("NATS is mocked; run the surface tests with `bun run test:delivery-omp`");
      }
    } finally {
      await probe.close();
    }
  });
  afterAll(() => runSteps(cleanup));
  afterEach(() => runSteps(caseCleanup));
  return {
    startSession: (options?: SurfaceSessionOptions) => startSession(cleanup, options),
    caseCleanup,
  };
}

export const CONTEXT_INTERVAL_MS = 2_000;

export async function runSteps(steps: Cleanup): Promise<void> {
  const failures: unknown[] = [];
  for (const step of steps.splice(0).reverse()) {
    try {
      await step();
    } catch (error) {
      failures.push(error);
    }
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1) {
    throw new AggregateError(failures, `${failures.length} cleanup steps failed`);
  }
}

export function text(reply: string): Block {
  return { type: "text", text: reply };
}

export function messagesOf(request: Request): string[] {
  const messages = Array.isArray(request.body.messages) ? request.body.messages : [];
  return messages.map((message) => JSON.stringify(message));
}

export function conversation(request: Request): string {
  return JSON.stringify(request.body.messages ?? null);
}

interface Turn {
  readonly request: Request;
  readonly index: number;
  readonly client: AbortSignal;
  reply(blocks: readonly Block[], inputTokens?: number, outputTokens?: number): void;
}

export const RpcStateSchema = z.object({
  isSettled: z.boolean(),
  sessionFile: z.string().optional(),
  model: z.object({ provider: z.string(), id: z.string(), contextWindow: z.number() }).optional(),
});

interface SeenFrame {
  readonly frame: Record<string, unknown>;
}

interface Sent {
  readonly messageID: string;
  readonly eventID: string;
}

export interface SurfaceSession {
  readonly workspace: string;
  readonly home: string;
  readonly turns: readonly Turn[];
  readonly frames: readonly SeenFrame[];
  readonly requests: readonly Request[];
  nextTurn(what: string): Promise<Turn>;
  relay(envelope: string, what: string): Promise<void>;
  send(
    body: string,
    options?: {
      readonly mode?: "aside" | "btw" | "steer";
      readonly broadcastID?: string;
      readonly accepted?: boolean;
    }
  ): Promise<Sent>;
  reply(message: Sent, what: string): Promise<string>;
  replied(message: Sent): boolean;
  arm(): Promise<void>;
  replay(): Promise<{ readonly frames: readonly Record<string, unknown>[] }>;
  flushed(): Promise<void>;
  command(command: Record<string, unknown>): Promise<Record<string, unknown>>;
  restart(): Promise<void>;
  moveAwayAndBack(): Promise<void>;
  settled(): Promise<void>;
  entries(): Promise<string[]>;
  shellRecord(): Promise<ShellCommandRecord[]>;
  until<T>(what: string, probe: () => T | undefined | Promise<T | undefined>): Promise<T>;
}

async function until<T>(
  what: string,
  probe: () => T | undefined | Promise<T | undefined>,
  closed: { readonly error?: unknown }
): Promise<T> {
  const { value } = await waitUntil(what, async () => {
    if (closed.error !== undefined) throw closed.error;
    const read = await probe();
    return read === undefined ? undefined : { value: read };
  });
  return value;
}

interface SurfaceSessionOptions {
  readonly config?: readonly string[];
  readonly env?: Record<string, string>;
  readonly extension?: string;
  readonly noWindowModel?: boolean;
  readonly prepare?: (paths: {
    readonly home: string;
    readonly workspace: string;
  }) => Promise<void>;
  readonly teardown?: Cleanup;
}

async function startSession(
  cleanup: Cleanup,
  options: SurfaceSessionOptions = {}
): Promise<SurfaceSession> {
  const {
    config = [],
    env = {},
    extension = path.join(import.meta.dir, "..", "extensions", "envoy.ts"),
    noWindowModel = false,
    prepare,
    teardown = cleanup,
  } = options;
  const { binary, nats } = setup();
  const { home, workspace, sessions, root } = await ompRoot(
    binary,
    "session-surface-omp-",
    teardown
  );
  const shellRecordFile = path.join(root, "shell-record.jsonl");
  await prepare?.({ home, workspace });

  const turns: Turn[] = [];
  const unanswered = new Set<AbortSignal>();
  const stored = new Map<string, { readonly body: string; readonly mode: "aside" | "steer" }>();
  const { requests, base } = serveStandin(teardown, async (url, body, request) => {
    if (url.pathname === "/anthropic/v1/messages") {
      const index = turns.length;
      const answer = Promise.withResolvers<string>();
      const client = request.signal;
      unanswered.add(client);
      client.addEventListener("abort", () => unanswered.delete(client), { once: true });
      turns.push({
        request: { path: url.pathname, body },
        index,
        client,
        reply: (blocks, inputTokens, outputTokens) => {
          unanswered.delete(client);
          answer.resolve(messageStream(blocks, `msg_${index}`, inputTokens, outputTokens));
        },
      });
      return new Response(await answer.promise, {
        headers: { "content-type": "text/event-stream" },
      });
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === "/api/v1/asks/open") return new Response("unavailable", { status: 503 });
    const answers = /^\/api\/v1\/agents\/([^/]+)\/answers$/.exec(url.pathname);
    if (answers !== null) {
      return Response.json({
        session_id: decodeURIComponent(answers[1] ?? ""),
        since: new Date(Date.now() - 72 * 3_600_000).toISOString(),
        total: 0,
        items: [],
      });
    }
    const accept = url.pathname.match(/^\/api\/v2\/comments\/([^/]+)\/deliveries\/(\d+)\/state$/);
    if (accept !== null) {
      const messageID = accept[1] as string;
      const message = stored.get(messageID);
      if (message === undefined) return Response.json({ code: "NOT_FOUND" }, { status: 404 });
      return Response.json({
        comment_id: messageID,
        body: message.body,
        delivery: message.mode,
        accepted_as: "user_turn",
        attempt: Number(accept[2]),
      });
    }
    if (/^\/api\/v1\/comments\/[^/]+\/direct-replies$/.test(url.pathname)) {
      return Response.json({}, { status: 201 });
    }
    return Response.json({
      session_id: typeof body.session_id === "string" ? body.session_id : "",
      machine_id: "session-surface-machine",
      dir: workspace,
      topics: [],
    });
  });
  teardown.push(async () => {
    for (const turn of turns) turn.reply([text("Case over.")]);
  });
  await writeStandinProfile(home, base, config, {
    registered: noWindowModel ? [NO_WINDOW_MODEL.provider] : [],
  });

  const responses = new Map<string, PromiseWithResolvers<Record<string, unknown>>>();
  const closed: { error?: unknown } = {};
  const start = (args: readonly string[]): Rpc => {
    const life = spawnRpc(
      binary,
      {
        extensions: [
          extension,
          ...(noWindowModel ? [path.join(import.meta.dir, "no-window-provider.ts")] : []),
        ],
        home,
        workspace,
        sessions,
        env: {
          ENVOY_URL: base,
          ENVOY_NATS_URL: nats,
          DISPATCH_URL: base,
          DISPATCH_TOKEN,
          [SHELL_RECORD_FILE]: shellRecordFile,
          ...(noWindowModel && { NO_WINDOW_PROVIDER_BASE_URL: `${base}/anthropic` }),
          ...env,
        },
        args,
        onFrame: (frame) => {
          if ("type" in frame && frame.type === "response" && "id" in frame) {
            responses.get(String(frame.id))?.resolve(frame as Record<string, unknown>);
          }
        },
      },
      teardown
    );
    life.closed.catch((error: unknown) => {
      if (rpc === life) closed.error = error;
    });
    return life;
  };
  let rpc: Rpc | undefined = start([]);

  const sid = await until(
    "the session's registration with the listener",
    () => {
      const subscribe = requests.find((request) => request.path === "/v1/interests/subscribe");
      const id = subscribe?.body.session_id;
      return typeof id === "string" && id !== "" ? id : undefined;
    },
    closed
  );
  const connection: NatsConnection = await natsConnection(connect, nats, "the session's frames");
  teardown.push(() => connection.close());
  await deleteRelayCapturingStreams(connection);
  const encoder = new TextEncoder();
  const subject = `notifications.agent.${sid}`;
  const control = `agentstream.${sid}.control`;

  const framesSubject = `agentstream.${sid}.frames`;
  const frames: SeenFrame[] = [];
  const markers = new Set<string>();
  const stream = connection.subscribe(framesSubject);
  void (async () => {
    for await (const message of stream) {
      const frame = message.json<Record<string, unknown>>();
      if (typeof frame.flushMarker === "string") {
        markers.add(frame.flushMarker);
        continue;
      }
      frames.push({ frame });
    }
  })();

  const askReplay = async (timeout: number): Promise<Record<string, unknown> | undefined> => {
    const asked = JSON.stringify({ type: "replay", v: 1 });
    try {
      const answer = await connection.request(control, asked, { timeout });
      return answer.json<Record<string, unknown>>();
    } catch (error) {
      if (error instanceof errors.RequestError && error.isNoResponders()) return undefined;
      if (error instanceof errors.TimeoutError) return undefined;
      throw error;
    }
  };

  let streamSeq = 0;
  let taken = 0;
  const registrations = () =>
    requests.filter(
      (request) => request.path === "/v1/interests/subscribe" && request.body.session_id === sid
    ).length;
  const session: SurfaceSession = {
    home,
    workspace,
    turns,
    frames,
    requests,
    async nextTurn(what) {
      const turn = await until(
        what,
        () => {
          while (turns[taken]?.client.aborted) taken += 1;
          return turns[taken];
        },
        closed
      );
      taken += 1;
      return turn;
    },
    async relay(envelope, what) {
      streamSeq += 1;
      try {
        await sendRelayFrame({
          connection,
          newHeaders: headers,
          sessionID: sid,
          subject,
          payload: encoder.encode(envelope),
          seq: streamSeq,
          stopped: closed,
        });
      } catch (error) {
        throw new Error(`${what} was taken by no session: ${String(error)}`);
      }
    },
    async send(body, sendOptions = {}) {
      const { mode = "steer", broadcastID, accepted = mode !== "btw" } = sendOptions;
      const messageID = randomUUID();
      const label = `send-${messageID.slice(0, 8)}`;
      const eventID = `dispatch-${label}`;
      if (mode !== "btw") stored.set(messageID, { body, mode });
      const actor = { id: "alice", kind: "user" };
      const target = `session:${sid}`;
      const envelope = JSON.stringify({
        dedupe_key: label,
        event_id: eventID,
        issued_at: Date.now(),
        payload: JSON.stringify({
          event: {
            actor,
            issue_key: null,
            payload: {
              author: actor,
              body,
              ...(broadcastID === undefined ? {} : { broadcast_id: broadcastID }),
              created_at: "2026-11-07T00:00:00Z",
              deliveries: [],
              artifact_id: null,
              artifact_name: "",
              ask_id: null,
              direct_session_id: sid,
              id: messageID,
              issue_key: null,
              mentions: [{ target, delivery: mode, session_id: sid }],
              reply_to: null,
            },
            type: "comment.created",
          },
          delivery: { attempt: 1, mode, comment_id: messageID, target },
        }),
        payload_summary: body,
        source: "dispatch",
        source_event_id: "1",
        topic: subject,
        trace_id: label,
      });
      await session.relay(envelope, label);
      const sent = { eventID, messageID };
      if (accepted) {
        await until(
          `Dispatch's accept of ${label}`,
          () =>
            requests.some((request) =>
              request.path.startsWith(`/api/v2/comments/${messageID}/deliveries/`)
            )
              ? true
              : undefined,
          closed
        );
      }
      return sent;
    },
    async reply(message, what) {
      const body = await until(
        what,
        () =>
          requests.find(
            (request) => request.path === `/api/v1/comments/${message.messageID}/direct-replies`
          )?.body,
        closed
      );
      return typeof body.body === "string" ? body.body : JSON.stringify(body);
    },
    replied(message) {
      return requests.some(
        (request) => request.path === `/api/v1/comments/${message.messageID}/direct-replies`
      );
    },
    async arm() {
      await until(
        "the session's agent stream to answer a replay",
        async () => ((await askReplay(1_000)) === undefined ? undefined : true),
        closed
      );
      const ping = setInterval(() => {
        connection.publish(control, JSON.stringify({ type: "watch", v: 1 }));
      }, 5_000);
      teardown.push(async () => clearInterval(ping));
    },
    async replay() {
      const answer = await until(
        "the session's replay",
        async () => await askReplay(5_000),
        closed
      );
      const replayed = answer as { readonly frames?: readonly Record<string, unknown>[] };
      return { frames: replayed.frames ?? [] };
    },
    async flushed() {
      await session.replay();
      const marker = randomUUID();
      connection.publish(framesSubject, JSON.stringify({ flushMarker: marker }));
      await until(
        "this test's marker behind the session's frames",
        () => (markers.has(marker) ? true : undefined),
        closed
      );
    },
    async command(command) {
      const live = rpc;
      if (live === undefined)
        throw new Error(`omp is restarting: ${String(command.type)} not sent`);
      const id = randomUUID();
      const waiting = Promise.withResolvers<Record<string, unknown>>();
      responses.set(id, waiting);
      live.send({ ...command, id });
      const response = await settled(
        `omp's answer to ${String(command.type)}`,
        Promise.race([waiting.promise, live.closed])
      );
      if (response.success !== true) {
        throw new Error(`omp refused ${String(command.type)}: ${JSON.stringify(response)}`);
      }
      return response;
    },
    async restart() {
      const ending = rpc;
      rpc = undefined;
      await ending?.end();
      const before = registrations();
      rpc = start(["--continue"]);
      await until(
        "the resumed session's registration with the listener",
        () => (registrations() > before ? true : undefined),
        closed
      );
    },
    async moveAwayAndBack() {
      const state = RpcStateSchema.parse((await session.command({ type: "get_state" })).data);
      const sessionPath = state.sessionFile;
      if (sessionPath === undefined) throw new Error("get_state named no session file");
      const before = registrations();
      await session.command({ type: "new_session" });
      await session.command({ type: "switch_session", sessionPath });
      await until(
        "this session's registration with the listener after the move back",
        () => (registrations() > before ? true : undefined),
        closed
      );
    },
    async settled() {
      await until(
        "the session to settle",
        async () => {
          const response = await session.command({ type: "get_state" });
          return RpcStateSchema.parse(response.data).isSettled ? true : undefined;
        },
        closed
      );
      await until(
        "the model requests that no test answered to close",
        () => (unanswered.size === 0 ? true : undefined),
        closed
      );
    },
    async entries() {
      const response = await session.command({ type: "get_state" });
      const file = RpcStateSchema.parse(response.data).sessionFile;
      if (file === undefined) throw new Error("get_state named no session file");
      return completeLines(await readFile(file, "utf8"));
    },
    async shellRecord() {
      if (!(await Bun.file(shellRecordFile).exists())) return [];
      return (await readFile(shellRecordFile, "utf8"))
        .split("\n")
        .filter((line) => line !== "")
        .map((line) => JSON.parse(line) as ShellCommandRecord);
    },
    until: (what, probe) => until(what, probe, closed),
  };
  return session;
}

export interface Reading {
  readonly kind: "context" | "context-cleared";
  readonly seq: number;
  readonly interval: number;
  readonly at: number;
  readonly readAt: number;
  readonly tokens: number;
  readonly contextWindow: number;
}

export function contextFrames(seen: readonly SeenFrame[]): Reading[] {
  return seen
    .filter((each) => each.frame.kind === "context" || each.frame.kind === "context-cleared")
    .map((each) => ({
      kind: each.frame.kind === "context" ? "context" : "context-cleared",
      seq: Number(each.frame.seq),
      interval: Number(each.frame.interval),
      at: Number(each.frame.at),
      readAt: Number(each.frame.readAt),
      contextWindow: Number(each.frame.contextWindow),
      tokens: Number(each.frame.tokens),
    }));
}

interface SeenMessage {
  readonly seq: number;
  readonly message: Record<string, unknown>;
}

export function messageFrames(seen: readonly SeenFrame[]): SeenMessage[] {
  return seen
    .filter((each) => each.frame.kind === "message")
    .map((each) => ({
      seq: Number(each.frame.seq),
      message: each.frame.message as Record<string, unknown>,
    }));
}

export function frameText(message: Record<string, unknown>): string {
  const parts = Array.isArray(message.parts) ? message.parts : [];
  return parts.map((part: { readonly text?: string }) => part.text ?? "").join("");
}

export async function framesFor(
  session: SurfaceSession,
  message: Sent,
  what: string
): Promise<SeenMessage[]> {
  return await session.until(what, () => {
    const published = messageFrames(session.frames).filter(
      (each) => each.message.dispatchMessageId === message.messageID
    );
    return published.length > 0 ? published : undefined;
  });
}

export async function settledReading(session: SurfaceSession): Promise<Reading | undefined> {
  await span(
    CONTEXT_INTERVAL_MS,
    "the timer a held reading arms falls due up to an interval after that reading, and its run " +
      "sends no frame when the reading is unchanged: the publisher runs in the omp child, which " +
      "reports no state for it, and no later action shows a frame it did not send"
  );
  await session.command({ type: "get_state" });
  await session.command({ type: "get_state" });
  await span(
    CONTEXT_INTERVAL_MS,
    "the interval that timer's run opened ends with no event: nothing the session publishes or " +
      "answers marks it, and the only action whose effect shows it is the next reading, which is " +
      "the caller's to take"
  );
  await session.flushed();
  return contextFrames(session.frames).at(-1);
}
