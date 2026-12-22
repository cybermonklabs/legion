// The real Oh My Pi session and wire observations shared by the session-surface cases.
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
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled, span, until as waitUntil } from "@legion/test-fixtures/wait";
import { connect, ErrorCode, headers, type NatsConnection, NatsError, StringCodec } from "nats";
import { z } from "zod";
import { SHELL_RECORD_FILE, type ShellCommandRecord } from "../src/typed-shell";
import { NO_WINDOW_MODEL } from "./no-window-provider";

// What the live view's three session-side surfaces do on the real Oh My Pi (dispatch://INFRA-812,
// R3 and R4, and dispatch://INFRA-5271, R1): the `context` frame the session publishes about how
// full its context window is (extensions/envoy.ts's `refreshAgentStreamContext` over
// `@legion/pi-shared/agent-stream`'s `setContext`), with the `context-cleared` frame that takes it
// away once the session reports no window (dispatch://INFRA-4325); a person's `!command`, which
// the session runs itself before the host is handed the line (src/typed-shell.ts, read in
// `runTypedInput`); and the Envoy card the session displays, which the stream carries as the
// terminal shows it. All are read off the wire: the frames over a real NATS server, as the
// Dispatch relay reads them, and the reply over the stand-in Dispatch. What reached the model is
// read off the requests the binary sends the stand-in gateway, each held until the test answers it.
// LEGION_TEST_OMP names the binary, as in card-delivery-omp.test.ts, and LEGION_TEST_NATS_URL the
// NATS server. A run without both skips, except on GitHub Actions, where the target declares both,
// the omp tool and its own NATS service.
// The delivery workers run without envoy.test.ts's process-wide NATS mock; the probe below
// also detects that mock when a developer runs the test files directly.
const omp = process.env.LEGION_TEST_OMP;
const natsUrl = process.env.LEGION_TEST_NATS_URL;
const onActions = process.env.GITHUB_ACTIONS === "true";
export const skip = (omp === undefined || natsUrl === undefined) && !onActions;
/** The Dispatch token the session is handed. */
const DISPATCH_TOKEN = fixtureSecret("dsp");

/** The binary and NATS server a case runs against; throws on GitHub Actions without them. */
function setup(): { readonly binary: string; readonly nats: string } {
  if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
  if (natsUrl === undefined) throw new Error("LEGION_TEST_NATS_URL is unset on GitHub Actions");
  return { binary: omp, nats: natsUrl };
}

/** Each test file owns both its shared sessions and those it tears down after one case. */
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

/** How often one session may put its context usage on the wire in these cases, the interval the
 *  check names (`ENVOY_CONTEXT_FRAME_INTERVAL_MS`). */
export const CONTEXT_INTERVAL_MS = 2_000;

/** Runs every step of `steps`, the last registered first, whichever step failed before it, and
 *  throws the failures once every step has run: one as it is, several together. A step that fails
 *  must not leave running the Oh My Pi a later step stops. */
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

/** Every message of a Messages request as JSON, in conversation order. */
export function messagesOf(request: Request): string[] {
  const messages = Array.isArray(request.body.messages) ? request.body.messages : [];
  return messages.map((message) => JSON.stringify(message));
}

/** A Messages request's conversation, as one string to find texts in. */
export function conversation(request: Request): string {
  return JSON.stringify(request.body.messages ?? null);
}

/** One Messages request the stand-in holds until the test answers it. */
interface Turn {
  readonly request: Request;
  /** Its position among every Messages request the session sent, from 0. */
  readonly index: number;
  /** Answers it with `blocks`, reporting `inputTokens` of input usage. */
  reply(blocks: readonly Block[], inputTokens?: number): void;
}

/** The fields of `get_state`'s answer (the pin's `RpcSessionState`) the cases read. */
export const RpcStateSchema = z.object({
  isSettled: z.boolean(),
  sessionFile: z.string().optional(),
  model: z.object({ provider: z.string(), id: z.string(), contextWindow: z.number() }).optional(),
});

/** One frame the session published on its stream. */
interface SeenFrame {
  readonly frame: Record<string, unknown>;
}

/** What a person sent the session from Dispatch's Agents page: the message Dispatch stored, and
 *  the frame the listener hands the session. */
interface Sent {
  readonly messageID: string;
  readonly eventID: string;
}

/** A running session with pi-envoy, a real NATS connection to its subjects, and what it sent the
 *  stand-in. */
export interface SurfaceSession {
  /** The directory the session runs in, which its `!command` runs in too. */
  readonly workspace: string;
  /** The HOME the binary runs with, which its `!command` runs with too. */
  readonly home: string;
  /** Every Messages request so far, in arrival order. */
  readonly turns: readonly Turn[];
  /** Every frame the session published on its agent stream, in arrival order. */
  readonly frames: readonly SeenFrame[];
  /** Every request the stand-in served, in arrival order. */
  readonly requests: readonly Request[];
  /** The next Messages request after the ones already taken, once it arrives. */
  nextTurn(what: string): Promise<Turn>;
  /** Relays `envelope` to the session as the listener relays its consumer, the frame naming the
   *  session's own inbox as the subject the stream stored it on, and resolves once the session
   *  has taken the frame. */
  relay(envelope: string, what: string): Promise<void>;
  /** Sends a person's direct message and resolves once the session has taken the frame: a Send or
   *  an Aside once Dispatch was asked to accept it, any other mode once the session answered or
   *  acted on it. */
  send(
    body: string,
    options?: {
      readonly mode?: "aside" | "btw" | "steer";
      readonly broadcastID?: string;
      readonly accepted?: boolean;
    }
  ): Promise<Sent>;
  /** The reply the session posted on Dispatch for `message`, once it is there. */
  reply(message: Sent, what: string): Promise<string>;
  /** Whether the session has posted a reply for `message` yet. */
  replied(message: Sent): boolean;
  /** Arms this session's publisher as the Dispatch relay does, and keeps it armed. */
  arm(): Promise<void>;
  /** What the session answers a replay request with, as the relay asks for it. */
  replay(): Promise<{ readonly frames: readonly Record<string, unknown>[] }>;
  /** Resolves once every frame the session published before this call is in `frames`. */
  flushed(): Promise<void>;
  /** Sends one RPC command and resolves with its response frame. */
  command(command: Record<string, unknown>): Promise<Record<string, unknown>>;
  /** Ends this omp and starts another on the same session with `--continue`, as a pod's restart
   *  does, and resolves once the new one has registered the session with the listener. */
  restart(): Promise<void>;
  /** Moves this omp off the session onto a fresh one and straight back onto it, as a person's
   *  `/new` and `/resume` do, and resolves once it has taken this session up again: one process,
   *  the same session, and whatever its ring still holds. */
  moveAwayAndBack(): Promise<void>;
  /** Resolves once `get_state` reports the session settled. */
  settled(): Promise<void>;
  /** The session file's lines, as raw JSON. */
  entries(): Promise<string[]>;
  /** Every line of the session's record of the `!command`s it ran (`SHELL_RECORD_FILE`,
   *  src/typed-shell.ts), one per command that ended, in order. */
  shellRecord(): Promise<ShellCommandRecord[]>;
  /** Polls `probe` until it returns a value, failing at the row's deadline or when omp exits. */
  until<T>(what: string, probe: () => T | undefined | Promise<T | undefined>): Promise<T>;
}

/** Polls `probe` until it returns a value, failing on `what` at the row's deadline or as soon as
 *  omp exits. What the cases wait on (a request reaching the stand-in, a frame, the host's state)
 *  has no event the test can await, so it is polled. */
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
  readonly noWindowModel?: boolean;
  readonly prepare?: (paths: {
    readonly home: string;
    readonly workspace: string;
  }) => Promise<void>;
  readonly teardown?: Cleanup;
}

/**
 * Starts the real Oh My Pi in RPC mode with only envoy.ts loaded, against one stand-in that is the
 * model gateway, the Envoy listener and Dispatch, and the NATS server `setup` names. `config` lines
 * go into the profile's config.yml and `env` beside the plugin's own variables, and `prepare` is
 * handed the two directories before the binary starts, for a case whose point is a file the
 * binary must read at its launch. `noWindowModel` loads test/no-window-provider.ts beside
 * envoy.ts and enables its provider, so `set_model` can switch the session to `NO_WINDOW_MODEL`,
 * whose context window is zero. `teardown` is the list the session's teardown goes on: the file's
 * shared one, unless a case tears its own session down as it ends (`caseCleanup`). Resolves once
 * the session has registered its id with the listener, the test holds a NATS connection, and this
 * test's subscription to the session's stream is live.
 */
async function startSession(
  cleanup: Cleanup,
  options: SurfaceSessionOptions = {}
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
  /** The body and mode each published message id carries, which the accept answers with. */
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
    // An unavailable open-asks read arms no run-end self-check, so every Messages request is a
    // turn of the conversation, a side turn or a compaction's summary call.
    if (url.pathname === "/api/v1/asks/open") return new Response("unavailable", { status: 503 });
    // The answers route, as a Dispatch answers it with nothing for the session.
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
    // The Envoy listener: registration and any read answer with an interest.
    return Response.json({
      session_id: typeof body.session_id === "string" ? body.session_id : "",
      machine_id: "session-surface-machine",
      dir: workspace,
      topics: [],
    });
  });
  // A request still held at the end (an aborted one, a command's own turn) is answered, so the
  // server stops at once.
  teardown.push(async () => {
    for (const turn of turns) turn.reply([text("Case over.")]);
  });
  await writeStandinProfile(home, base, config, {
    registered: noWindowModel ? [NO_WINDOW_MODEL.provider] : [],
  });

  const responses = new Map<string, PromiseWithResolvers<Record<string, unknown>>>();
  const closed: { error?: unknown } = {};
  /** omp over the session's directories, with `args` after the harness's flags: the first life
   *  with none, and a restart's with `--continue`. The end of a life fails the case only while it
   *  is the live one: a restart ends the life before it on purpose. */
  const start = (args: readonly string[]): Rpc => {
    const life = spawnRpc(
      binary,
      {
        extensions: [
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
  // No stream another suite left on this server may answer the frames
  // (`deleteRelayCapturingStreams`).
  await deleteRelayCapturingStreams(connection);
  const codec = StringCodec();
  const subject = `notifications.agent.${sid}`;
  const control = `agentstream.${sid}.control`;

  const framesSubject = `agentstream.${sid}.frames`;
  const frames: SeenFrame[] = [];
  /** The markers `flushed` put on the frames subject, which are this test's and no frame of the
   *  session's. */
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

  /** The replay request the relay sends, which arms the publisher and answers what it holds. */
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

  // One stream for the whole case: every frame of it carries the sequence after the last.
  let streamSeq = 0;
  let taken = 0;
  /** How many times this session has registered itself with the listener: once for each process
   *  or pass that has taken it up. */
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
      // The one path a session receives on: a frame of its own consumer's relay, carrying the
      // subject the stream stored the message on (INFRA-771). The session subscribes that
      // subject after it registers, so until it does the server reports no responder and the
      // frame goes again, as the one frame it is; the word it answers is what says it took it.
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
      // A replay arms the publisher for `AGENT_STREAM_WATCH_TTL_MS`, as the relay's first pair of
      // control messages does, and the first one answers before it arms, so a case reads its
      // frames from a later replay. The keep-alive is the relay's watch ping, well inside the
      // window, so no case loses the stream by running long.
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
      // The session publishes its frames and its replay answer on one connection, which the
      // server reads in order, so by the time the answer is here every earlier frame is queued
      // to this connection ahead of it. A marker this test publishes next is queued behind them
      // on the frames subscription, so once it is read, so is every one of them.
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
      // omp exits once its stdin closes, as a pod's omp ends at its restart.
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
      // The file the live session writes, which is this life's own: a session resumed with
      // `--continue` keeps its id and starts another file under it.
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
      // The session writes its first line as its first command ends.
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

/** One frame of the context slot as a case sees it: a reading's two figures, or the clearing
 *  frame, which carries none and so reads NaN for both (no figure a row expects of a reading
 *  holds of it); its kind; and the session's own record of it: its place in the stream (`seq`),
 *  the number of the interval the publisher sent it in (`interval`), when it went out under that
 *  number (`at`) and when it was read (`readAt`), both on the session's clock. The clearing frame
 *  carries the same record as a reading. */
export interface Reading {
  readonly kind: "context" | "context-cleared";
  readonly seq: number;
  readonly interval: number;
  readonly at: number;
  readonly readAt: number;
  readonly tokens: number;
  readonly contextWindow: number;
}

/** The frames of the context slot among `seen`: each reading, and each clearing frame. */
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

/** One `message` frame the session published, and its place in the session's stream (`seq`). */
interface SeenMessage {
  readonly seq: number;
  readonly message: Record<string, unknown>;
}

/** The `message` frames among `seen`: what the session published about its conversation. */
export function messageFrames(seen: readonly SeenFrame[]): SeenMessage[] {
  return seen
    .filter((each) => each.frame.kind === "message")
    .map((each) => ({
      seq: Number(each.frame.seq),
      message: each.frame.message as Record<string, unknown>,
    }));
}

/** The text every part of a stream message carries. */
export function frameText(message: Record<string, unknown>): string {
  const parts = Array.isArray(message.parts) ? message.parts : [];
  return parts.map((part: { readonly text?: string }) => part.text ?? "").join("");
}

/**
 * The frames the session published for `message`, once at least one of them is here.
 *
 * The session publishes a `!command`'s frame and posts its Dispatch reply in the same run, but
 * the frame reaches this test over the NATS server and the reply over the stand-in, so the frame
 * can arrive after the reply: a row that reads the frames the moment the reply arrives is reading
 * a race. Measured in this pod, the `!exit 3` row read no frame at all once, and an earlier row's
 * frame once. The wait ends on this message's first frame, so a second frame the session should
 * not have published is still there for the row's own count to fail on.
 */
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

/**
 * The newest frame of the context slot (a reading or the clearing frame) once the publisher owes
 * nothing and its interval has run out, so the next reading the session takes goes out at once.
 * The caller has seen the session take its last reading: it is settled, or it waits on a model
 * request the caller holds.
 *
 * Each step waits on the publisher's own schedule rather than on how long this runner takes.
 * Readings come only from the session's events, so every one was taken before this call, and
 * the timer a held reading arms falls due an interval after it at the latest. A reading the
 * publisher held and then found unchanged sends no frame, so that timer's run, which starts the
 * next interval, cannot be seen on the wire; it is waited for through the binary's event loop.
 * That loop runs a timer that is due before it reads the next input, though it may read input
 * already waiting first (measured on Bun), so the second of two `get_state` round trips is
 * answered only after the timer ran. The interval it started is up an interval after that.
 * Real timers, as the subject is the real binary's own timer.
 */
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
