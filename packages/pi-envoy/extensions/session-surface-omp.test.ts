import { afterAll, afterEach, beforeAll, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { realpathSync } from "node:fs";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import { SHELL_OUTPUT_MAX } from "@legion/contracts/agent-stream";
import {
  type Block,
  type Cleanup,
  deleteRelayCapturingStreams,
  isSummarization,
  messageStream,
  ompRoot,
  type Request,
  type Rpc,
  sendRelayFrame,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { shellQuote } from "@legion/pi-shared/test/test-paths";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled, span, timeLeft, until as waitUntil } from "@legion/test-fixtures/wait";
import { connect, ErrorCode, headers, type NatsConnection, NatsError, StringCodec } from "nats";
import { z } from "zod";
import { DISPATCH_FIRST_ENTRY } from "../src/transcript-messages";
import { SHELL_RECORD_FILE, type ShellCommandRecord } from "../src/typed-shell";
import { NO_WINDOW_MODEL } from "../test/no-window-provider";

const omp = process.env.LEGION_TEST_OMP;
const natsUrl = process.env.LEGION_TEST_NATS_URL;
const onActions = process.env.GITHUB_ACTIONS === "true";
const skip = (omp === undefined || natsUrl === undefined) && !onActions;
const DISPATCH_TOKEN = fixtureSecret("dsp");

function setup(): { readonly binary: string; readonly nats: string } {
  if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
  if (natsUrl === undefined) throw new Error("LEGION_TEST_NATS_URL is unset on GitHub Actions");
  return { binary: omp, nats: natsUrl };
}

beforeAll(async () => {
  if (skip) return;
  const probe = await connect({ servers: setup().nats });
  try {
    if (typeof probe.getServer !== "function") {
      throw new Error(
        "`nats` here is envoy.test.ts's mock: run this file in its own process with `bun run test`"
      );
    }
  } finally {
    await probe.close();
  }
});

const CONTEXT_INTERVAL_MS = 2_000;

const SHELL_LIMIT_MS = 2_000;

const COMMAND_GUARD_MS = 266_000;

const DEFAULT_SHELL_LIMIT_MS = 120_000;

const cleanup: Cleanup = [];
afterAll(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
});

async function runSteps(steps: Cleanup): Promise<void> {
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

const caseCleanup: Cleanup = [];
afterEach(() => runSteps(caseCleanup));

function text(reply: string): Block {
  return { type: "text", text: reply };
}

function messagesOf(request: Request): string[] {
  const messages = Array.isArray(request.body.messages) ? request.body.messages : [];
  return messages.map((message) => JSON.stringify(message));
}

function conversation(request: Request): string {
  return JSON.stringify(request.body.messages ?? null);
}

interface Turn {
  readonly request: Request;
  readonly index: number;
  reply(blocks: readonly Block[], inputTokens?: number): void;
}

const RpcStateSchema = z.object({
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

interface SurfaceSession {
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

async function startSession(
  options: {
    readonly config?: readonly string[];
    readonly env?: Record<string, string>;
    readonly noWindowModel?: boolean;
    readonly prepare?: (paths: {
      readonly home: string;
      readonly workspace: string;
    }) => Promise<void>;
    readonly teardown?: Cleanup;
  } = {}
): Promise<SurfaceSession> {
  const { config = [], env = {}, noWindowModel = false, prepare, teardown = cleanup } = options;
  const { binary, nats } = setup();
  const { home, workspace, sessions, root } = await ompRoot(
    binary,
    "session-surface-omp-",
    teardown
  );
  const shellRecordFile = path.join(root, "shell-record.jsonl");
  await prepare?.({ home, workspace });

  const turns: Turn[] = [];
  const stored = new Map<string, { readonly body: string; readonly mode: "aside" | "steer" }>();
  const { requests, base } = serveStandin(teardown, async (url, body) => {
    if (url.pathname === "/anthropic/v1/messages") {
      const index = turns.length;
      const answer = Promise.withResolvers<string>();
      turns.push({
        request: { path: url.pathname, body },
        index,
        reply: (blocks, inputTokens) =>
          answer.resolve(messageStream(blocks, `msg_${index}`, inputTokens)),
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
          path.join(import.meta.dir, "envoy.ts"),
          ...(noWindowModel
            ? [path.join(import.meta.dir, "..", "test", "no-window-provider.ts")]
            : []),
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
      const turn = await until(what, () => turns[taken], closed);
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
      await until(
        "the session's agent stream to answer a replay",
        async () => ((await askReplay(1_000)) === undefined ? undefined : true),
        closed
      );
      const ping = setInterval(() => {
        connection.publish(control, codec.encode(JSON.stringify({ type: "watch", v: 1 })));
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
  return session;
}

interface Reading {
  readonly kind: "context" | "context-cleared";
  readonly seq: number;
  readonly interval: number;
  readonly at: number;
  readonly readAt: number;
  readonly tokens: number;
  readonly contextWindow: number;
}

function contextFrames(seen: readonly SeenFrame[]): Reading[] {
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

function messageFrames(seen: readonly SeenFrame[]): SeenMessage[] {
  return seen
    .filter((each) => each.frame.kind === "message")
    .map((each) => ({
      seq: Number(each.frame.seq),
      message: each.frame.message as Record<string, unknown>,
    }));
}

function frameText(message: Record<string, unknown>): string {
  const parts = Array.isArray(message.parts) ? message.parts : [];
  return parts.map((part: { readonly text?: string }) => part.text ?? "").join("");
}

async function framesFor(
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

let contextSessionPromise: Promise<SurfaceSession> | undefined;
async function contextSession(): Promise<SurfaceSession> {
  contextSessionPromise ??= (async () => {
    const session = await startSession({
      config: [
        "compaction:",
        "  thresholdTokens: 100000",
        "  asyncEnabled: false",
        "  autoContinue: false",
        "  keepRecentTokens: 1",
        "  methodOrder: [soft]",
        "  midTurnEnabled: false",
      ],
      env: { ENVOY_CONTEXT_FRAME_INTERVAL_MS: String(CONTEXT_INTERVAL_MS) },
    });
    await session.arm();
    await session.until("the context frame the session's start was owed", () =>
      contextFrames(session.frames).length > 0 ? true : undefined
    );
    return session;
  })();
  return contextSessionPromise;
}

async function settledReading(session: SurfaceSession): Promise<Reading | undefined> {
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

test.skipIf(skip)(
  "a turn publishes its frame as it starts, its figures go out once an interval at most, each held no longer than the interval it was read in, and the figure after the reply follows it",
  async () => {
    const session = await contextSession();
    await settledReading(session);
    const from = session.frames.length;
    const before = contextFrames(session.frames.slice(0, from)).at(-1);
    if (before === undefined) throw new Error("no context frame went out before the turn");
    await session.command({ type: "prompt", message: "What is the first case?" });
    const turn = await session.nextTurn("the first model request");
    const words = Array.from({ length: 400 }, (_, index) => (index * 7_919 + 1_000).toString(36));
    turn.reply([text(words.join(" "))]);
    await session.settled();
    const { reply, after } = await session.until(
      "the frame carrying the reading the reply was owed",
      () => {
        const seen = session.frames.slice(from);
        const settledReply = messageFrames(seen).findLast(
          (each) => each.message.role === "assistant" && each.message.streaming === false
        );
        if (settledReply === undefined) return undefined;
        const next = contextFrames(seen).find((each) => each.seq > settledReply.seq);
        return next === undefined ? undefined : { reply: settledReply, after: next };
      }
    );
    const turnFrames = contextFrames(session.frames.slice(from)).filter(
      (each) => each.seq <= after.seq
    );
    const chain = [before, ...turnFrames];
    const I = CONTEXT_INTERVAL_MS;

    const steps = chain
      .slice(1)
      .map((frame, index) => ({ frame, previous: chain[index] as Reading }));
    const heldInside = steps.filter(({ frame, previous }) => frame.readAt < previous.at + I);
    expect(heldInside.map(({ frame }) => frame.interval)).toEqual(
      heldInside.map(({ previous }) => previous.interval + 1)
    );
    expect(
      chain
        .filter((each) => !(each.at >= each.readAt && each.at - each.readAt <= I))
        .map((each) => each.interval)
    ).toEqual([]);
    expect(
      steps
        .filter(
          ({ frame, previous }) =>
            frame.interval - previous.interval < 1 ||
            frame.interval - previous.interval > Math.floor((frame.at - previous.at) / I) ||
            frame.readAt < previous.readAt
        )
        .map(({ frame }) => frame.interval)
    ).toEqual([]);
    const first = turnFrames[0] as Reading;
    const firstMessage = messageFrames(session.frames.slice(from))
      .filter(({ message }) => typeof message.id === "string" && !message.id.startsWith("e:"))
      .sort((one, other) => one.seq - other.seq)[0];
    if (firstMessage === undefined) throw new Error("the turn published no ordinary message");
    expect(firstMessage.message.role).toBe("user");
    expect(frameText(firstMessage.message)).toBe("What is the first case?");
    expect(first.seq).toBeLessThan(firstMessage.seq);
    expect(after.seq).toBeGreaterThan(reply.seq);
    expect(first.contextWindow).toBe(200_000);
    expect(first.tokens).toBeGreaterThan(0);
    expect(after.tokens).toBeGreaterThan(first.tokens + 100);
    expect(after.tokens).toBeLessThan(200_000);
  }
);

test.skipIf(skip)(
  "a message after the interval publishes its frame at once, before its turn settles, the next the session numbers after that message's",
  async () => {
    const session = await contextSession();
    await settledReading(session);

    const from = session.frames.length;
    await session.command({ type: "prompt", message: "What is the second case?" });
    const turn = await session.nextTurn("the second model request");
    const atStart = await session.until("the turn's own context frame", () => {
      const published = contextFrames(session.frames.slice(from));
      return published.length > 0 ? published[0] : undefined;
    });
    await settledReading(session);
    const held = session.frames.length;
    turn.reply([text("The second case.")]);
    await session.settled();

    const replayed = await session.replay();
    const kept = replayed.frames.findLast((frame) => frame.kind === "context");
    expect(Number(kept?.tokens)).toBeGreaterThan(atStart.tokens);
    await session.flushed();
    const seen = session.frames.slice(held);
    const published = contextFrames(seen);
    expect(published).toHaveLength(1);
    const frame = published[0] as Reading;
    expect(frame.seq).toBe(Number(kept?.seq));
    expect(frame.tokens).toBe(Number(kept?.tokens));
    const replied = seen.findIndex(
      (each) =>
        each.frame.kind === "message" &&
        (each.frame.message as Record<string, unknown>).role === "assistant" &&
        (each.frame.message as Record<string, unknown>).streaming === false
    );
    expect(replied).not.toBe(-1);
    expect(seen.findIndex((each) => each.frame.kind === "context")).toBeGreaterThan(replied);
    const message = messageFrames(seen)
      .filter((each) => each.seq < frame.seq)
      .sort((one, other) => one.seq - other.seq)
      .at(-1);
    if (message === undefined) throw new Error("no message frame came before the context frame");
    expect(frame.seq).toBe(message.seq + 1);
    expect(frame.at).toBe(frame.readAt);
  }
);

test.skipIf(skip)(
  "a replay after the turn carries the context frame in its tail, beside the settings and the commands",
  async () => {
    const session = await contextSession();
    const live = await settledReading(session);
    if (live === undefined) throw new Error("no context frame was published before this case");
    const turnsBefore = session.turns.length;

    const replayed = await session.replay();
    expect(session.turns.length).toBe(turnsBefore);
    const tail = replayed.frames.slice(-3).map((frame) => frame.kind);
    expect(tail).toEqual(["settings", "context", "commands"]);
    const frame = replayed.frames.at(-2) as {
      readonly tokens: number;
      readonly contextWindow: number;
      readonly seq: number;
    };
    expect(frame.contextWindow).toBe(200_000);
    expect(frame.tokens).toBe(live.tokens);
    expect(frame.seq).toBe(live.seq);
  }
);

test.skipIf(skip)(
  "a compaction publishes a frame of its own, with no further message",
  async () => {
    const session = await contextSession();
    await settledReading(session);

    const opened = session.frames.length;
    await session.command({ type: "prompt", message: "What is the third case?" });
    const turn = await session.nextTurn("the third model request");
    turn.reply([text("The third case.")], 150_000);
    const summary = await session.nextTurn("the automatic compaction's summary request");
    expect(isSummarization(summary.request)).toBe(true);
    const atSummary = await session.until("the turn's own context frame", () =>
      contextFrames(session.frames.slice(opened)).at(-1)
    );
    const beforeCompaction = (await settledReading(session)) ?? atSummary;

    const from = session.frames.length;
    summary.reply([text("The conversation so far.")]);
    const after = await session.until("the compaction's context frame", async () => {
      for (const call of session.turns.slice(summary.index + 1)) {
        if (isSummarization(call.request)) call.reply([text("The conversation so far.")]);
      }
      const published = contextFrames(session.frames.slice(from));
      return published.length > 0 ? published[0] : undefined;
    });
    await session.settled();
    const recorded = (await session.entries())
      .filter(Boolean)
      .map((line) => JSON.parse(line) as Record<string, unknown>)
      .findLast((entry) => entry.type === "compaction");
    expect(recorded?.summary).toContain("The conversation so far.");

    expect(
      session.frames
        .slice(from)
        .map(({ frame }) => frame)
        .filter(
          ({ kind }) =>
            kind === "message" || kind === "tool-result" || kind === "conversation-cleared"
        )
        .map(({ kind, message }) => {
          if (kind !== "message") return { kind };
          const { id, parts, role, streaming } = message as Record<string, unknown>;
          return { kind, id, parts, role, streaming };
        })
    ).toEqual([
      {
        kind: "message",
        id: `e:omp:${recorded?.id}`,
        parts: [
          { text: "Oh My Pi compaction summary:", type: "text" },
          { text: recorded?.summary, type: "text" },
        ],
        role: "user",
        streaming: false,
      },
    ]);
    expect(
      session.turns.slice(summary.index + 1).filter((call) => !isSummarization(call.request))
    ).toEqual([]);
    expect(after.contextWindow).toBe(200_000);
    expect(after.tokens).not.toBe(beforeCompaction.tokens);
  }
);

test.skipIf(skip)(
  "a switch to a model with no context window publishes the clearing frame, and the replay keeps no reading",
  async () => {
    const session = await startSession({
      env: { ENVOY_CONTEXT_FRAME_INTERVAL_MS: String(CONTEXT_INTERVAL_MS) },
      noWindowModel: true,
    });
    await session.arm();

    const from = session.frames.length;
    await session.command({ type: "prompt", message: "What is the first case?" });
    (await session.nextTurn("the first model request")).reply([text("The first case.")]);
    await session.settled();
    await session.until("the turn's context reading", () =>
      contextFrames(session.frames.slice(from)).find((each) => each.kind === "context")
    );
    const reading = await settledReading(session);
    if (reading === undefined) throw new Error("no context frame was published by the first turn");
    expect(reading.kind).toBe("context");
    expect(reading.contextWindow).toBe(200_000);

    await session.command({ type: "set_model", ...NO_WINDOW_MODEL });
    const state = RpcStateSchema.parse((await session.command({ type: "get_state" })).data);
    expect(state.model).toEqual({
      provider: NO_WINDOW_MODEL.provider,
      id: NO_WINDOW_MODEL.modelId,
      contextWindow: 0,
    });

    const switched = session.frames.length;
    await session.command({ type: "prompt", message: "What is the second case?" });
    const turn = await session.nextTurn("the model request on the model with no window");
    expect(turn.request.body.model).toBe(NO_WINDOW_MODEL.modelId);
    turn.reply([text("The second case.")]);
    await session.settled();
    const cleared = await session.until("the clearing frame", () =>
      contextFrames(session.frames.slice(switched)).find((each) => each.kind === "context-cleared")
    );
    expect(cleared.seq).toBeGreaterThan(reading.seq);
    expect(cleared.at).toBe(cleared.readAt);
    expect(cleared.interval).toBeGreaterThan(reading.interval);
    await settledReading(session);
    expect(contextFrames(session.frames.slice(switched)).map((each) => each.kind)).toEqual([
      "context-cleared",
    ]);

    const replayed = await session.replay();
    const kinds = replayed.frames.map((frame) => frame.kind);
    expect(kinds.slice(-3)).toEqual(["settings", "context-cleared", "commands"]);
    expect(kinds).not.toContain("context");
    expect(replayed.frames.at(-2)?.seq).toBe(cleared.seq);
  }
);

let shellSessionPromise: Promise<SurfaceSession> | undefined;
async function shellSession(): Promise<SurfaceSession> {
  shellSessionPromise ??= (async () => {
    const session = await startSession({
      env: { ENVOY_SHELL_COMMAND_LIMIT_MS: String(COMMAND_GUARD_MS) },
    });
    await session.arm();
    return session;
  })();
  return shellSessionPromise;
}

const SHELL_HEADING = "A person ran this shell command in this session from Dispatch.";

async function probe(session: SurfaceSession): Promise<Request> {
  const expected = session.turns.length;
  await session.until("the session to settle with no turn of the command's own", async () => {
    const extra = session.turns[expected];
    if (extra !== undefined) {
      throw new Error(`a turn ran for the command, on ${conversation(extra.request)}`);
    }
    const response = await session.command({ type: "get_state" });
    return RpcStateSchema.parse(response.data).isSettled ? true : undefined;
  });
  const prompt = `PROBE-${randomUUID().slice(0, 8)}`;
  await session.command({ type: "prompt", message: prompt });
  const turn = await session.nextTurn("the probe's model request");
  expect(conversation(turn.request)).toContain(prompt);
  turn.reply([text("Probe answered.")]);
  await session.settled();
  return turn.request;
}

test.skipIf(skip)(
  "a Send of `printf hi` with no mark runs no command and reaches the model as a prompt",
  async () => {
    const session = await shellSession();
    const from = session.frames.length;
    const sent = await session.send("printf hi");
    const turn = await session.nextTurn("the turn the person's prompt started");
    expect(conversation(turn.request)).toContain("printf hi");
    turn.reply([text("Nothing was run.")]);
    await session.settled();

    expect(session.replied(sent)).toBe(false);
    const published = messageFrames(session.frames.slice(from)).map((each) =>
      frameText(each.message)
    );
    expect(published).toContain("printf hi");
    expect(published).not.toContain("printf hi\n\n```\nhi\n```");
    expect(conversation(turn.request)).not.toContain(SHELL_HEADING);
  }
);

test.skipIf(skip)(
  "a Send of `!printf hi` is run by the session, and all three answers carry it",
  async () => {
    const session = await shellSession();
    const turnsBefore = session.turns.length;

    const sent = await session.send("!printf hi");
    const reply = await session.reply(sent, "the reply to the person's command");
    expect(reply).toBe("!printf hi\n\n```\nhi\n```");

    const published = await framesFor(session, sent, "the frame of `!printf hi`");
    expect(published).toHaveLength(1);
    const message = published[0]?.message ?? {};
    expect(message.role).toBe("user");
    expect(frameText(message)).toBe("!printf hi\n\n```\nhi\n```");

    expect(session.turns.length).toBe(turnsBefore);
    const request = await probe(session);
    const messages = messagesOf(request);
    expect(messages.filter((each) => each.includes(SHELL_HEADING))).toHaveLength(1);
    expect(conversation(request)).toContain("!printf hi\\n\\n```\\nhi\\n```");
    expect(conversation(request).split("!printf hi").length - 1).toBe(1);

    const entries = await session.entries();
    expect(
      entries.filter(
        (entry) => entry.includes("envoy-replay-delivered") && entry.includes(sent.eventID)
      )
    ).toHaveLength(1);
    expect(
      entries.filter(
        (entry) =>
          entry.includes("envoy-dispatch-handled-attempt") && entry.includes(sent.messageID)
      )
    ).toHaveLength(1);
  }
);

test.skipIf(skip)(
  "a Send of `! printf hi` keeps the space after the mark in the reply and in the frame",
  async () => {
    const session = await shellSession();
    const sent = await session.send("! printf hi");
    const reply = await session.reply(sent, "the reply to `! printf hi`");
    expect(reply).toStartWith("! printf hi\n\n");
    expect(reply).toBe("! printf hi\n\n```\nhi\n```");
    const published = await framesFor(session, sent, "the frame of `! printf hi`");
    expect(published).toHaveLength(1);
    expect(frameText(published[0]?.message ?? {})).toBe("! printf hi\n\n```\nhi\n```");
  }
);

test.skipIf(skip)("a Send of `!pwd` answers the session's own directory", async () => {
  const session = await shellSession();
  const sent = await session.send("!pwd -P");
  expect(await session.reply(sent, "the reply to `!pwd -P`")).toBe(
    `!pwd -P\n\n\`\`\`\n${realpathSync(session.workspace)}\n\`\`\``
  );
});

test.skipIf(skip)(
  "a Send of a command reading the host's own variables answers with them set",
  async () => {
    const session = await shellSession();
    const command = `!printf '%s|%s|%s|%s' "$OMPCODE" "$CLAUDECODE" "$GIT_EDITOR" "$GPG_TTY"`;
    const sent = await session.send(command);
    expect(await session.reply(sent, "the reply to the command reading the host's variables")).toBe(
      `${command}\n\n\`\`\`\n1|1|true|not a tty\n\`\`\``
    );
  }
);

test.skipIf(skip)(
  "a Send reading `GIT_DIR` and a launch `.env` value answers with neither set",
  async () => {
    let limitMs = 0;
    const firstCleanup: Cleanup = [];
    caseCleanup.push(() => runSteps(firstCleanup));
    const session = await startSession({
      env: { GIT_DIR: "/elsewhere/.git" },
      teardown: firstCleanup,
      prepare: async ({ workspace }) => {
        const left = Math.ceil(timeLeft());
        limitMs = left === DEFAULT_SHELL_LIMIT_MS ? left + 1 : left;
        await Bun.write(
          path.join(workspace, ".env"),
          `LEGION_SURFACE_DOTENV=from the launch directory\nENVOY_SHELL_COMMAND_LIMIT_MS=${limitMs}\n`
        );
      },
    });
    const command = `!printf '%s|%s' "\${GIT_DIR-unset}" "\${LEGION_SURFACE_DOTENV-unset}"`;
    const sent = await session.send(command);
    expect(await session.reply(sent, "the reply to the command reading the two")).toBe(
      `${command}\n\n\`\`\`\nunset|unset\n\`\`\``
    );
    expect(await session.shellRecord()).toEqual([{ index: 0, armedMs: limitMs, endedBy: "exit" }]);
    await runSteps(firstCleanup);

    const limited = await startSession({
      teardown: caseCleanup,
      prepare: async ({ workspace }) => {
        await Bun.write(
          path.join(workspace, ".env"),
          `ENVOY_SHELL_COMMAND_LIMIT_MS=${SHELL_LIMIT_MS}\n`
        );
      },
    });
    const slept = await limited.send("!sleep 600");
    expect(await limited.reply(slept, "the reply to `!sleep 600` under the `.env` limit")).toBe(
      `!sleep 600\n\nThe command printed nothing.\n\nThe command was stopped after ${SHELL_LIMIT_MS} ms.`
    );
  }
);

test.skipIf(skip)(
  "a Send of `!pwd -P` answers the session's directory, though its HOME holds a profile",
  async () => {
    const session = await startSession({
      env: { ENVOY_SHELL_COMMAND_LIMIT_MS: String(Math.ceil(timeLeft())) },
      prepare: async ({ home }) => {
        const profile = `printf 'a banner\\n'\ncd ${shellQuote(home)}\n`;
        for (const name of [".profile", ".bash_profile", ".zprofile"]) {
          await Bun.write(path.join(home, name), profile);
        }
      },
    });
    const sent = await session.send("!pwd -P");
    expect(await session.reply(sent, "the reply to `!pwd -P` under a profile")).toBe(
      `!pwd -P\n\n\`\`\`\n${realpathSync(session.workspace)}\n\`\`\``
    );
  }
);

test.skipIf(skip)("an Aside of `!printf hi` behaves as the Send does", async () => {
  const session = await shellSession();
  const turnsBefore = session.turns.length;

  const sent = await session.send("!printf aside", { mode: "aside" });
  expect(await session.reply(sent, "the reply to the person's Aside")).toBe(
    "!printf aside\n\n```\naside\n```"
  );
  const published = await framesFor(session, sent, "the frame of the Aside's command");
  expect(published).toHaveLength(1);
  expect(frameText(published[0]?.message ?? {})).toBe("!printf aside\n\n```\naside\n```");
  expect(session.turns.length).toBe(turnsBefore);
});

test.skipIf(skip)("a Send of `!true` is answered, saying there was no output", async () => {
  const session = await shellSession();
  const sent = await session.send("!true");
  expect(await session.reply(sent, "the reply to `!true`")).toBe(
    "!true\n\nThe command printed nothing."
  );
});

test.skipIf(skip)(
  "a Send of a command printing a NUL is answered with the NUL dropped",
  async () => {
    const session = await shellSession();
    const sent = await session.send("!printf 'a\\0b'");
    expect(await session.reply(sent, "the reply to the command printing a NUL")).toBe(
      "!printf 'a\\0b'\n\n```\nab\n```"
    );
    const published = await framesFor(session, sent, "the frame of the command printing a NUL");
    expect(published).toHaveLength(1);
    expect(frameText(published[0]?.message ?? {})).toBe("!printf 'a\\0b'\n\n```\nab\n```");
  }
);

test.skipIf(skip)(
  "a Send of `!exit 3` names the status in the frame and in the reply",
  async () => {
    const session = await shellSession();
    const sent = await session.send("!exit 3");
    const answer =
      "!exit 3\n\nThe command printed nothing.\n\nThe command ended with exit status 3.";
    expect(await session.reply(sent, "the reply to `!exit 3`")).toBe(answer);
    const published = await framesFor(session, sent, "the frame of `!exit 3`");
    expect(published).toHaveLength(1);
    expect(frameText(published[0]?.message ?? {})).toBe(answer);
  }
);

test.skipIf(skip)("a Send of `!sleep 600` is stopped at the limit and says when", async () => {
  const session = await startSession({
    env: { ENVOY_SHELL_COMMAND_LIMIT_MS: String(SHELL_LIMIT_MS) },
    teardown: caseCleanup,
  });
  const recorded = (await session.shellRecord()).length;
  const sent = await session.send("!sleep 600");
  const reply = await session.reply(sent, "the reply to `!sleep 600`");
  expect(reply).toBe(
    `!sleep 600\n\nThe command printed nothing.\n\nThe command was stopped after ${SHELL_LIMIT_MS} ms.`
  );
  expect((await session.shellRecord()).slice(recorded)).toEqual([
    { index: recorded, armedMs: SHELL_LIMIT_MS, endedBy: "limit" },
  ]);
});

test.skipIf(skip)(
  "a second `!` sent while one runs is answered naming the command still running",
  async () => {
    const session = await startSession({
      env: { ENVOY_SHELL_COMMAND_LIMIT_MS: String(Math.ceil(timeLeft())) },
      teardown: caseCleanup,
    });
    const released = path.join(session.workspace, "released");
    const command =
      "!: > holding; while [ ! -f released ] && [ -f holding ]; do sleep 0.05; done; printf released";
    try {
      const first = await session.send(command);
      const second = await session.send("!printf hi");
      expect(await session.reply(second, "the reply to the second command")).toBe(
        `!printf hi\n\nThe command was not run: this session is still running ${command}.`
      );
      await Bun.write(released, "");
      expect(await session.reply(first, "the reply to the first command once released")).toBe(
        `${command}\n\n\`\`\`\nreleased\n\`\`\``
      );
    } finally {
      await Bun.write(released, "");
    }
  }
);

test.skipIf(skip)(
  "a Send whose command prints 20000 characters is cut at 8000 in the frame and the model's copy",
  async () => {
    const session = await shellSession();
    const command = "!printf 'a%.0s' $(seq 1 20000)";
    const sent = await session.send(command);
    const cut = `${command}\n\n\`\`\`\n${"a".repeat(SHELL_OUTPUT_MAX)}\n\`\`\`\n\nThe output was cut at ${SHELL_OUTPUT_MAX} characters.`;
    expect(await session.reply(sent, "the reply to the long command")).toBe(cut);
    const published = await framesFor(session, sent, "the frame of the long command");
    expect(published).toHaveLength(1);
    expect(frameText(published[0]?.message ?? {})).toBe(cut);

    const request = await probe(session);
    expect(conversation(request)).toContain("a".repeat(SHELL_OUTPUT_MAX));
    expect(conversation(request)).not.toContain("a".repeat(SHELL_OUTPUT_MAX + 1));
  }
);

test.skipIf(skip)(
  "a Send of `!!printf hi` runs `!printf hi` and answers with that shell's failure",
  async () => {
    const session = await shellSession();
    const sent = await session.send("!!printf hi");
    const reply = await session.reply(sent, "the reply to `!!printf hi`");
    expect(reply).toStartWith("!!printf hi\n\n```\n");
    expect(reply).toContain("!printf");
    expect(reply).toEndWith("The command ended with exit status 127.");

    const request = await probe(session);
    expect(conversation(request)).toContain("The command ended with exit status 127.");
  }
);

test.skipIf(skip)("a BTW runs no command", async () => {
  const session = await shellSession();
  const from = session.frames.length;
  const sent = await session.send("!printf hi", { mode: "btw" });
  const side = await session.nextTurn("the BTW's side turn");
  expect(conversation(side.request)).toContain("!printf hi");
  side.reply([text("The model's answer.")]);
  expect(await session.reply(sent, "the BTW's reply")).toBe("The model's answer.");
  expect(
    messageFrames(session.frames.slice(from)).map((each) => frameText(each.message))
  ).not.toContain("!printf hi\n\n```\nhi\n```");
  await session.settled();
});

test.skipIf(skip)("a broadcast runs no command", async () => {
  const session = await shellSession();
  const from = session.frames.length;
  const sent = await session.send("!printf hi", {
    accepted: false,
    broadcastID: "66666666-6666-4666-8666-666666666666",
  });
  const turn = await session.nextTurn("the turn the broadcast's card started");
  expect(conversation(turn.request)).toContain("!printf hi");
  turn.reply([text("Read the broadcast.")]);
  await session.settled();

  expect(session.replied(sent)).toBe(false);
  expect(
    messageFrames(session.frames.slice(from)).map((each) => frameText(each.message))
  ).not.toContain("!printf hi\n\n```\nhi\n```");
  expect(
    session.requests.some((request) =>
      request.path.startsWith(`/api/v1/messages/${sent.messageID}/deliveries/`)
    )
  ).toBe(false);
});

test.skipIf(skip)("a `!sleep` holds none of the session's other Dispatch messages", async () => {
  const session = await startSession({
    env: { ENVOY_SHELL_COMMAND_LIMIT_MS: String(Math.ceil(timeLeft())) },
    teardown: caseCleanup,
  });
  const release = path.join(session.workspace, "release");
  try {
    const waiting = await session.send(
      "!: > holding; while [ ! -f release ] && [ -f holding ]; do sleep 0.05; done; printf released"
    );

    const prompt = await session.send("Are you still taking messages?");
    const turn = await session.nextTurn("the turn the second message started");
    expect(conversation(turn.request)).toContain("Are you still taking messages?");
    expect(session.replied(waiting)).toBe(false);
    turn.reply([text("Still taking them.")]);
    await session.settled();
    expect(session.replied(waiting)).toBe(false);
    expect(session.replied(prompt)).toBe(false);

    await Bun.write(release, "");
    expect(await session.reply(waiting, "the reply once the command ended")).toEndWith(
      "```\nreleased\n```"
    );
  } finally {
    await Bun.write(release, "");
  }
});

test.skipIf(skip)(
  "the brief a role message brings is in the live view's replay, saying who sent it, before the reply it started",
  async () => {
    useRowGuard(120_000);
    const session = await startSession();
    await session.arm();
    const brief = [
      "alice started you with the session launcher; this is their request:",
      "",
      "Work on the Dispatch issue ACME-1: https://dispatch.example/issues/ACME-1.",
    ].join("\n");
    const label = `brief-${randomUUID()}`;
    await session.relay(
      JSON.stringify({
        event_id: `evt-${label}`,
        source: "envoy",
        source_event_id: `source-${label}`,
        topic: "notifications.role.alice-acme-1",
        dedupe_key: `envoy.role.forward.publish.${randomUUID().replaceAll("-", "")}`,
        issued_at: Date.now(),
        payload: brief,
        payload_summary: `${brief.slice(0, 60)}…`,
        expects_reply: false,
        trace_id: `trace-${label}`,
      }),
      "the brief"
    );
    const opening = brief.split(";")[0] ?? brief;
    const turn = await session.nextTurn("the turn the brief started");
    expect(conversation(turn.request)).toContain(opening);
    turn.reply([text("ready")]);
    await session.settled();

    const replayed = await session.replay();
    expect(JSON.stringify(replayed)).toContain(opening);
    const messages = replayed.frames
      .filter((frame) => frame.kind === "message")
      .map((frame) => frame.message as Record<string, unknown>);
    const card = messages.findIndex((message) => frameText(message).includes(brief));
    expect(String(messages[card]?.id)).toStartWith("c");
    expect(messages[card]).toMatchObject({ role: "user", streaming: false });
    expect(frameText(messages[card] ?? {})).toBe(`Envoy message from envoy:\n\n${brief}`);
    const reply = messages.findIndex((message) => frameText(message) === "ready");
    expect(reply).toBeGreaterThan(card);
  }
);

test.skipIf(skip)(
  "after omp restarts on the session it resumes, the live view's replay holds the turns it held before",
  async () => {
    useRowGuard(120_000);
    const session = await startSession();
    await session.arm();
    await session.command({ type: "prompt", message: "What is the first question?" });
    (await session.nextTurn("the prompt's model request")).reply([text("The first answer.")]);
    await session.settled();
    const sent = await session.send("What is the second question?");
    (await session.nextTurn("the turn the person's Send started")).reply([
      text("The second answer."),
    ]);
    await session.settled();
    const label = `card-${randomUUID()}`;
    const note = "Please check the second answer.";
    await session.relay(
      JSON.stringify({
        event_id: `evt-${label}`,
        source: "envoy",
        source_event_id: `source-${label}`,
        topic: "notifications.role.alice-acme-1",
        dedupe_key: `envoy.role.forward.publish.${randomUUID().replaceAll("-", "")}`,
        issued_at: Date.now(),
        payload: note,
        payload_summary: note,
        expects_reply: false,
        trace_id: `trace-${label}`,
      }),
      "the card"
    );
    (await session.nextTurn("the turn the card started")).reply([text("The card's answer.")]);
    await session.settled();

    const conversationOf = async () =>
      (await session.replay()).frames
        .filter((frame) => frame.kind === "message")
        .map(({ seq: _seq, message, ...frame }) => {
          const { order: _order, ...visible } = message as Record<string, unknown>;
          return { ...frame, message: visible };
        });
    const markerSchema = z.object({
      id: z.string().min(1),
      timestamp: z.string(),
      data: z.object({ content: z.string().min(1) }),
      content: z.undefined().optional(),
    });
    const instructionEntries = async () =>
      (await session.entries())
        .filter(Boolean)
        .map((line) => JSON.parse(line) as Record<string, unknown>)
        .filter((entry) => entry.type === "custom" && entry.customType === DISPATCH_FIRST_ENTRY)
        .map((entry) => markerSchema.parse(entry));
    const isInstructionsRow = ({ message }: { readonly message: Record<string, unknown> }) =>
      message.id === "e:omp:dispatch-first";
    const before = await conversationOf();
    const said = before.map((frame) => frameText(frame.message));
    expect(said).toEqual(
      expect.arrayContaining([
        "What is the first question?",
        "The first answer.",
        "What is the second question?",
        "The second answer.",
        `Envoy message from envoy:\n\n${note}`,
        "The card's answer.",
      ])
    );
    const send = before.find(
      (frame) => frameText(frame.message) === "What is the second question?"
    );
    expect(send?.message.dispatchMessageId).toBe(sent.messageID);
    const markers = await instructionEntries();
    expect(markers).toHaveLength(1);
    expect(markers[0]?.data.content).toContain("<dispatch-first-skill>");
    const instructions = before.filter(isInstructionsRow);
    expect(instructions).toMatchObject([
      {
        kind: "message",
        message: {
          at: Date.parse(markers[0]?.timestamp ?? ""),
          id: "e:omp:dispatch-first",
          parts: [
            { text: "Envoy Dispatch instructions:", type: "text" },
            { text: markers[0]?.data.content, type: "text" },
          ],
          role: "user",
          streaming: false,
        },
      },
    ]);

    await session.restart();
    await session.arm();
    const after = await conversationOf();
    expect(after.slice(0, before.length)).toEqual(before);
    expect(after.filter(isInstructionsRow)).toEqual(instructions);
    expect(await instructionEntries()).toEqual(markers);
    await session.command({ type: "prompt", message: "What is the question after restart?" });
    (await session.nextTurn("the prompt after restart")).reply([text("The answer after restart.")]);
    await session.settled();
    expect((await conversationOf()).filter(isInstructionsRow)).toEqual(instructions);
    expect(await instructionEntries()).toEqual(markers);
  }
);

test.skipIf(skip)(
  "after omp moves off the session and back onto it, the replay holds each turn once, the newest last",
  async () => {
    useRowGuard(120_000);
    const session = await startSession();
    await session.arm();
    await session.command({ type: "prompt", message: "What is the first question?" });
    (await session.nextTurn("the prompt's model request")).reply([text("The first answer.")]);
    await session.settled();

    await session.restart();
    await session.arm();
    await session.command({ type: "prompt", message: "What is the second question?" });
    (await session.nextTurn("the resumed session's model request")).reply([
      text("The second answer."),
    ]);
    await session.settled();

    const conversationOf = async () =>
      (await session.replay()).frames
        .filter((frame) => frame.kind === "message")
        .map((frame) => frameText(frame.message as Record<string, unknown>));
    const turns = [
      "What is the first question?",
      "The first answer.",
      "What is the second question?",
      "The second answer.",
    ];
    const before = await conversationOf();
    expect(before.filter((said) => turns.includes(said))).toEqual(turns);

    await session.moveAwayAndBack();
    await session.arm();
    const after = await conversationOf();
    expect(after.filter((said) => turns.includes(said))).toEqual(turns);
    expect(after.slice(0, before.length)).toEqual(before);
  }
);
