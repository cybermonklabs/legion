import { afterAll, afterEach, beforeAll } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import {
  type Block,
  type Cleanup,
  deleteRelayCapturingStreams,
  messageStream,
  ompRoot,
  type Request,
  type Rpc,
  sendRelayFrame,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { nativePhase } from "@legion/pi-shared/test/omp-natives";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled, span, until as waitUntil } from "@legion/test-fixtures/wait";
import { connect, ErrorCode, headers, type NatsConnection, NatsError, StringCodec } from "nats";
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

let surfaceCase = "fixture";
let surfaceWait = 0;
const surfaceCases = new Map<string, string>();

export function surfacePhase(phase: string, fields: Record<string, unknown> = {}): void {
  if (phase === "brief-start-begin") surfaceCase = "the brief a role message brings is in the live view's replay, saying who sent it, before the reply it started";
  if (phase === "restart-start-begin") surfaceCase = "after omp restarts on the session it resumes, the live view's replay holds the turns it held before";
  if (phase === "move-start-begin") surfaceCase = "after omp moves off the session and back onto it, the replay holds each turn once, the newest last";
  if (phase === "root-ready" && typeof fields.root === "string") surfaceCases.set(fields.root, surfaceCase);
  const caseName = typeof fields.root === "string" ? surfaceCases.get(fields.root) ?? surfaceCase : phase.startsWith("cleanup-") ? "fixture-cleanup" : surfaceCase;
  nativePhase(`replay:${phase}`, { case: caseName, ...fields });
}

export function createSurfaceFixture() {
  const cleanup: Cleanup = [];
  const caseCleanup: Cleanup = [];
  beforeAll(async () => {
    if (skip) return;
    const probe = await connect({ servers: setup().nats });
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
  surfacePhase("cleanup-begin", { steps: steps.length });
  const failures: unknown[] = [];
  let index = 0;
  for (const step of steps.splice(0).reverse()) {
    surfacePhase("cleanup-step-begin", { index });
    try {
      await step();
    } catch (error) {
      failures.push(error);
    }
    surfacePhase("cleanup-step-end", { index });
    index += 1;
  }
  surfacePhase("cleanup-end", { failures: failures.length });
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
  reply(blocks: readonly Block[], inputTokens?: number): void;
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
  release(): Promise<void>;
  contextTiming(): Promise<{ readonly at: number }>;
  entries(): Promise<string[]>;
  shellRecord(): Promise<ShellCommandRecord[]>;
  until<T>(what: string, probe: () => T | undefined | Promise<T | undefined>): Promise<T>;
}

async function until<T>(
  what: string,
  probe: () => T | undefined | Promise<T | undefined>,
  closed: { readonly error?: unknown; readonly root?: string }
): Promise<T> {
  const wait = ++surfaceWait;
  surfacePhase("until-begin", { root: closed.root, what, wait });
  try {
    const { value } = await waitUntil(what, async () => {
      if (closed.error !== undefined) throw closed.error;
      const read = await probe();
      return read === undefined ? undefined : { value: read };
    });
    surfacePhase("until-end", { root: closed.root, what, wait });
    return value;
  } catch (error) {
    surfacePhase("until-fail", { root: closed.root, what, wait });
    throw error;
  }
}

interface SurfaceSessionOptions {
  readonly config?: readonly string[];
  readonly env?: Record<string, string>;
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
  const { config = [], env = {}, noWindowModel = false, prepare, teardown = cleanup } = options;
  const { binary, nats } = setup();
  surfacePhase("root-begin");
  const { home, workspace, sessions, root } = await ompRoot(
    binary,
    "session-surface-omp-",
    teardown
  );
  surfacePhase("root-ready", { root });
  const shellRecordFile = path.join(root, "shell-record.jsonl");
  const contextObserver = path.join(root, "context-timer-observer.ts");
  const contextTimerRecord = path.join(root, "context-timer-record.jsonl");
  await prepare?.({ home, workspace });

  const turns: Turn[] = [];
  const stored = new Map<string, { readonly body: string; readonly mode: "aside" | "steer" }>();
  const { requests, base } = serveStandin(teardown, async (url, body) => {
    if (url.pathname === "/anthropic/v1/messages") {
      surfacePhase("model-request", { root, turn: turns.length });
      const index = turns.length;
      const answer = Promise.withResolvers<string>();
      turns.push({
        request: { path: url.pathname, body },
        index,
        reply: (blocks, inputTokens) => {
          surfacePhase("model-reply", { root, turn: index });
          answer.resolve(messageStream(blocks, `msg_${index}`, inputTokens));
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
    const accept = url.pathname.match(/^\/api\/v1\/messages\/([^/]+)\/deliveries\/(\d+)\/accept$/);
    if (accept !== null) {
      const messageID = accept[1] as string;
      const message = stored.get(messageID);
      if (message === undefined) return Response.json({ code: "NOT_FOUND" }, { status: 404 });
      return Response.json({
        message_id: messageID,
        body: message.body,
        delivery: message.mode,
        accepted_as: "user_turn",
        attempt: Number(accept[2]),
      });
    }
    if (/^\/api\/v1\/messages\/[^/]+\/reply$/.test(url.pathname)) {
      return Response.json({}, { status: 201 });
    }
    if (url.pathname === "/v1/interests/subscribe") {
      surfacePhase("registration", { root, session: body.session_id });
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
  surfacePhase("profile-begin", { root });
  await writeStandinProfile(home, base, config, {
    registered: noWindowModel ? [NO_WINDOW_MODEL.provider] : [],
  });
  surfacePhase("profile-ready", { root });
  surfacePhase("observer-write-begin", { root });
  await Bun.write(
    contextObserver,
    `import { appendFileSync } from "node:fs";
import { recordTimers } from ${JSON.stringify(import.meta.resolve("@legion/test-fixtures/timer-record"))};

export default function (pi) {
  let timer;
  let at;
  const write = (pending) => appendFileSync(
    ${JSON.stringify(contextTimerRecord)},
    JSON.stringify({ pending, at }) + "\\n"
  );
  const completed = (refreshed, completedTimer) => {
    if (refreshed) at = Date.now();
    if (timer === completedTimer) timer = undefined;
    write(timer !== undefined);
  };
  const stopRecording = recordTimers(
    [${JSON.stringify(path.join(import.meta.dir, "..", "extensions"))}],
    (step) => {
      if ("timer" in step && /\\bat refreshAgentStreamContext\\b/.test(new Error().stack ?? "")) {
        timer = step.timer;
        write(true);
      } else if ("fired" in step && step.fired === timer) {
        const fired = timer;
        queueMicrotask(() => completed(true, fired));
      }
    }
  );
  const clear = globalThis.clearTimeout;
  globalThis.clearTimeout = (handle) => {
    const stack = new Error().stack ?? "";
    const refreshed = /\\bat refreshAgentStreamContext\\b/.test(stack);
    if (refreshed || /\\bat forgetAgentStreamContext\\b/.test(stack)) {
      const cleared = timer;
      queueMicrotask(() => completed(refreshed, cleared));
    }
    return clear(handle);
  };
  pi.on("session_shutdown", () => {
    globalThis.clearTimeout = clear;
    stopRecording();
  });
}
`
  );
  surfacePhase("observer-write-ready", { root });

  const responses = new Map<string, PromiseWithResolvers<Record<string, unknown>>>();
  const closed: { error?: unknown; readonly root: string } = { root };
  const start = (args: readonly string[]): Rpc => {
    surfacePhase("spawn-begin", { root, args });
    const life = spawnRpc(
      binary,
      {
        extensions: [
          ...(env.ENVOY_CONTEXT_FRAME_INTERVAL_MS === undefined ? [] : [contextObserver]),
          path.join(import.meta.dir, "..", "extensions", "envoy.ts"),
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
    surfacePhase("spawned", { root, child_pid: life.pid });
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
  surfacePhase("registered", { root, sid });
  const connection: NatsConnection = await connect({ servers: nats });
  teardown.push(() => connection.close());
  await deleteRelayCapturingStreams(connection);
  const codec = StringCodec();
  const subject = `notifications.agent.${sid}`;
  const control = `agentstream.${sid}.control`;

  const framesSubject = `agentstream.${sid}.frames`;
  const frames: SeenFrame[] = [];
  const markers = new Set<string>();
  const stream = connection.subscribe(framesSubject);
  void (async () => {
    for await (const message of stream) {
      const frame = JSON.parse(codec.decode(message.data));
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
      const answer = await connection.request(control, codec.encode(asked), { timeout });
      return JSON.parse(codec.decode(answer.data)) as Record<string, unknown>;
    } catch (error) {
      if (error instanceof NatsError && error.code === ErrorCode.NoResponders) return undefined;
      if (error instanceof NatsError && error.code === ErrorCode.Timeout) return undefined;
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
      surfacePhase("next-turn-begin", { root, what, turn: taken });
      const turn = await until(what, () => turns[taken], closed);
      taken += 1;
      surfacePhase("next-turn-ready", { root, what, turn: turn.index });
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
          payload: codec.encode(envelope),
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
              id: messageID,
              in_reply_to: null,
              issue_key: null,
              target: `session:${sid}`,
            },
            type: "message.created",
          },
          delivery: { attempt: 1, mode },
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
              request.path.startsWith(`/api/v1/messages/${messageID}/deliveries/`)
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
          requests.find((request) => request.path === `/api/v1/messages/${message.messageID}/reply`)
            ?.body,
        closed
      );
      return typeof body.body === "string" ? body.body : JSON.stringify(body);
    },
    replied(message) {
      return requests.some(
        (request) => request.path === `/api/v1/messages/${message.messageID}/reply`
      );
    },
    async arm() {
      surfacePhase("arm-begin", { root });
      await until(
        "the session's agent stream to answer a replay",
        async () => ((await askReplay(1_000)) === undefined ? undefined : true),
        closed
      );
      const ping = setInterval(() => {
        connection.publish(control, codec.encode(JSON.stringify({ type: "watch", v: 1 })));
      }, 5_000);
      teardown.push(async () => clearInterval(ping));
      surfacePhase("arm-ready", { root });
    },
    async replay() {
      surfacePhase("replay-begin", { root });
      const answer = await until(
        "the session's replay",
        async () => await askReplay(5_000),
        closed
      );
      const replayed = answer as { readonly frames?: readonly Record<string, unknown>[] };
      surfacePhase("replay-ready", { root });
      return { frames: replayed.frames ?? [] };
    },
    async flushed() {
      await session.replay();
      const marker = randomUUID();
      connection.publish(framesSubject, codec.encode(JSON.stringify({ flushMarker: marker })));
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
      surfacePhase("command-begin", { root, child_pid: live.pid, command: command.type, id });
      live.send({ ...command, id });
      const response = await settled(
        `omp's answer to ${String(command.type)}`,
        Promise.race([waiting.promise, live.closed])
      );
      surfacePhase("command-end", { root, child_pid: live.pid, command: command.type, id, success: response.success === true });
      if (response.success !== true) {
        throw new Error(`omp refused ${String(command.type)}: ${JSON.stringify(response)}`);
      }
      return response;
    },
    async restart() {
      surfacePhase("restart-end-begin", { root, child_pid: rpc?.pid });
      const ending = rpc;
      rpc = undefined;
      await ending?.end();
      surfacePhase("restart-end-ready", { root });
      const before = registrations();
      rpc = start(["--continue"]);
      surfacePhase("restart-registration-begin", { root, child_pid: rpc.pid });
      await until(
        "the resumed session's registration with the listener",
        () => (registrations() > before ? true : undefined),
        closed
      );
      surfacePhase("restart-registration-ready", { root, child_pid: rpc.pid });
    },
    async moveAwayAndBack() {
      const state = RpcStateSchema.parse((await session.command({ type: "get_state" })).data);
      const sessionPath = state.sessionFile;
      if (sessionPath === undefined) throw new Error("get_state named no session file");
      const before = registrations();
      surfacePhase("move-new-begin", { root });
      await session.command({ type: "new_session" });
      surfacePhase("move-new-ready", { root });
      surfacePhase("move-switch-begin", { root });
      await session.command({ type: "switch_session", sessionPath });
      surfacePhase("move-switch-ready", { root });
      surfacePhase("move-registration-begin", { root, child_pid: rpc?.pid });
      await until(
        "this session's registration with the listener after the move back",
        () => (registrations() > before ? true : undefined),
        closed
      );
      surfacePhase("move-registration-end", { root, child_pid: rpc?.pid });
    },
    async settled() {
      surfacePhase("settled-begin", { root });
      await until(
        "the session to settle",
        async () => {
          const response = await session.command({ type: "get_state" });
          return RpcStateSchema.parse(response.data).isSettled ? true : undefined;
        },
        closed
      );
      surfacePhase("settled-ready", { root });
    },
    async release() {
      const response = await session.command({ type: "get_state" });
      if (!RpcStateSchema.parse(response.data).isSettled) {
        for (const turn of turns) turn.reply([text("Case over.")]);
        await session.until("the released session to settle", async () => {
          for (const turn of turns) turn.reply([text("Case over.")]);
          const state = await session.command({ type: "get_state" });
          return RpcStateSchema.parse(state.data).isSettled ? true : undefined;
        });
      }
      taken = turns.length;
    },
    async contextTiming() {
      return await session.until("the context publisher's trailing callback to finish", async () => {
        if (!(await Bun.file(contextTimerRecord).exists())) return undefined;
        const record = await readFile(contextTimerRecord, "utf8");
        if (!record.endsWith("\n")) return undefined;
        const last = record.trimEnd().split("\n").at(-1);
        if (last === undefined || last === "") return undefined;
        const timing = z
          .object({ pending: z.boolean(), at: z.number().optional() })
          .parse(JSON.parse(last));
        return !timing.pending && timing.at !== undefined ? { at: timing.at } : undefined;
      });
    },
    async entries() {
      const response = await session.command({ type: "get_state" });
      const file = RpcStateSchema.parse(response.data).sessionFile;
      if (file === undefined) throw new Error("get_state named no session file");
      return (await readFile(file, "utf8")).split("\n");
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
  surfacePhase("session-ready", { root, sid });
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
  for (;;) {
    const timing = await session.contextTiming();
    const left = timing.at + CONTEXT_INTERVAL_MS - Date.now();
    if (left > 0) {
      await span(
        left,
        "the context publisher's observed run opened an interval whose end has no event; " +
          "the next reading must arrive after that interval to publish immediately"
      );
    }
    await session.flushed();
    if ((await session.contextTiming()).at === timing.at) {
      return contextFrames(session.frames).at(-1);
    }
  }
}
