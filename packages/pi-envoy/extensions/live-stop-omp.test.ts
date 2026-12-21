import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { open, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import {
  AGENT_STREAM_INTERRUPT_ANSWER_MS,
  AGENT_STREAM_INTERRUPT_LATE_ANSWER_MS,
  AGENT_STREAM_PROTOCOL,
  type AgentStreamInterruptAnswer,
  type AgentStreamTurnFrame,
  agentStreamControlSubject,
  agentStreamFramesSubject,
  isAgentStreamTurnFrame,
  legacyAgentSubject,
  parseAgentStreamInterruptAnswer,
  type SessionAnswer,
} from "@legion/contracts";
import { SESSION_ANSWERS_MARKER } from "@legion/envoy-client/session-answers";
import {
  type Block,
  type Cleanup,
  call,
  deleteRelayCapturingStreams,
  deliveryFor,
  messageStream,
  newestMessage,
  ompNatsGuard,
  ompRoot,
  ownMessages,
  type Request,
  roleLaneEnvelope,
  sendRelayFrame,
  serveStandin,
  spawnInteractive,
  spawnRpc,
  transcriptRecordsIn,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, span, timeLeft, until } from "@legion/test-fixtures/wait";
import { connect, headers, StringCodec } from "nats";
import { z } from "zod";
import { STOP_WITHDRAWN_ENTRY } from "../src/stop-withdrawn";
import { writeLongSession } from "../test/long-session";

// Run these rows on their own: bun run test extensions/live-stop-omp.test.ts.
// The model and Dispatch are stand-ins. Only the pinned host and real NATS can show that Stop
// withdraws queued Sends without recording them or passing them to a later model request.
const { skip, setup } = ompNatsGuard();
const STOP_LIMIT_MS = 2_000;
const cleanup: Cleanup = [];
// The extensions a case writes, which the host loads as modules.
const extensionDirectory = temporaryDirectories("live-stop-omp", { root: bunModuleRoot() });
const stopped: AgentStreamInterruptAnswer = {
  outcome: "stopped",
  v: AGENT_STREAM_PROTOCOL,
  withdrawn: [],
};

afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
});

const RpcState = z.object({
  isSettled: z.boolean(),
  queuedMessages: z.object({ steering: z.array(z.string()) }),
  sessionFile: z.string(),
  sessionId: z.string(),
});

const AssistantEntry = z.object({
  type: z.literal("message"),
  message: z.object({ role: z.literal("assistant"), stopReason: z.string().optional() }),
});

const UserEntry = z.object({
  type: z.literal("message"),
  message: z.object({
    role: z.literal("user"),
    tag: z.string().optional(),
    content: z.unknown(),
  }),
});

interface ModelTurn {
  readonly request: Request;
  reply(blocks: readonly Block[]): void;
  stream(text: string): void;
}

/** How the stand-in answers a model request: with these blocks at once, with the start of a reply
 *  of `stream` whose rest it holds, or `case`: held until the case answers it (`nextModel`). */
type ModelAnswer = readonly Block[] | { readonly stream: string } | "case";

/** The start of a real SSE reply of `text` that never finishes its block or message: the host
 *  cannot settle the request while the stand-in holds the rest. */
function heldStream(text: string, id: string): ReadableStream<Uint8Array> {
  const wire = messageStream([{ type: "text", text }], id);
  const prefix = wire.slice(0, wire.indexOf("event: content_block_stop"));
  return new ReadableStream<Uint8Array>({
    start: (stream) => stream.enqueue(new TextEncoder().encode(prefix)),
  });
}

/** The entries of the last MiB of the newest transcript under `sessions`, whole lines only: a
 *  stored session of hundreds of megabytes is not read whole to find its newest entries. */
async function newestEntries(sessions: string): Promise<unknown[]> {
  const newest = (await readdir(sessions))
    .filter((name) => name.endsWith(".jsonl"))
    .sort()
    .at(-1);
  if (newest === undefined) throw new Error(`no transcript under ${sessions}`);
  const file = await open(join(sessions, newest), "r");
  try {
    const { size } = await file.stat();
    const length = Math.min(size, 1 << 20);
    const tail = Buffer.alloc(length);
    await file.read(tail, 0, length, size - length);
    const lines = tail.toString("utf8").split("\n");
    if (length < size) lines.shift();
    return lines.filter((line) => line !== "").map((line) => JSON.parse(line));
  } finally {
    await file.close();
  }
}

/** How a case runs Oh My Pi: the host it starts and what the stand-ins tell that host. */
interface HostLaunch<H> {
  /** Lines of the profile's config, beside the stand-in model's. */
  readonly profile: readonly string[];
  /** Whether Dispatch's list of what people wrote to the session holds the person's Sends. */
  readonly listsSends: boolean;
  /** Starts the host; `failed` takes an exit or error the case did not cause. */
  start(binary: string, host: OmpHostOptions, failed: (error: unknown) => void): H;
}

/** What either host takes: its extension files, the profile's directories and the stand-ins. */
interface OmpHostOptions {
  readonly extensions: readonly string[];
  readonly home: string;
  readonly workspace: string;
  readonly sessions: string;
  readonly env: Record<string, string>;
}

/** RPC mode on a new session, which loads these extension files after envoy.ts. */
async function startSession({ extensions = [] }: { readonly extensions?: readonly string[] } = {}) {
  const waiting = new Map<string, (frame: Record<string, unknown>) => void>();
  const events: object[] = [];
  const session = await openSession(extensions, {
    profile: [],
    listsSends: false,
    start(binary, host, failed) {
      const rpc = spawnRpc(
        binary,
        {
          ...host,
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
  const state = async () => {
    const id = randomUUID();
    const answer = Promise.withResolvers<Record<string, unknown>>();
    waiting.set(id, answer.resolve);
    try {
      rpc.send({ id, type: "get_state" });
      const response = await settled("get_state", Promise.race([answer.promise, rpc.closed]));
      if (response.success !== true)
        throw new Error(`get_state failed: ${JSON.stringify(response)}`);
      return RpcState.parse(response.data);
    } finally {
      waiting.delete(id);
    }
  };
  return {
    ...session,
    events,
    state,
    async waitForIdle() {
      return await session.observe("the host to settle", async () => {
        const current = await state();
        return current.isSettled ? current : undefined;
      });
    },
  };
}

/** The terminal UI, with compacted history shown inline, resuming a stored session of this many
 *  tool turns (`writeLongSession`). Dispatch's list of people's answers holds the person's Sends:
 *  pi-envoy shows each only once the session's record proves it took it, which it reads before
 *  each model request, so on a long session that read is part of the work the case measures. */
async function startLongSession(storedSteps: number, extensions: readonly string[] = []) {
  return await openSession(extensions, {
    profile: ["display:", "  collapseCompacted: false"],
    listsSends: true,
    start(binary, host, failed) {
      const resumed = writeLongSession(host.sessions, host.workspace, storedSteps);
      const terminal = spawnInteractive(binary, { ...host, args: ["--resume", resumed] }, cleanup);
      // Pushed after the terminal's own stop, so it runs first: an exit the cleanup causes is no
      // failure, and the screen is gone by then.
      let stopping = false;
      cleanup.push(async () => {
        stopping = true;
      });
      void terminal.exited.then((code) => {
        if (stopping) return;
        failed(
          new Error(
            `omp exited with ${code}; its screen ended:\n${terminal.screen().split("\n").slice(-20).join("\n")}`
          )
        );
      });
      return terminal;
    },
  });
}

async function openSession<H>(extensions: readonly string[], launch: HostLaunch<H>) {
  const { binary, nats } = setup();
  const { root, home, workspace, sessions } = await ompRoot(binary, "live-stop-omp-", cleanup);
  const modelTurns: ModelTurn[] = [];
  const releaseModel: (() => void)[] = [];
  let answerModel: (request: Request) => ModelAnswer = () => "case";
  let modelRequests = 0;
  const stored = new Map<string, string>();
  // Newest first, as Dispatch lists what people wrote to a session.
  const written: SessionAnswer[] = [];
  // When the case sent each Send's frame, and when the session's accept of it reached Dispatch,
  // both on this process's clock.
  const sentAt = new Map<string, number>();
  const accepted = new Map<string, number>();
  const { requests, base } = serveStandin(cleanup, async (url, body) => {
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
    // Do not arm the stop-time open-ask nudge: every model request is from the tested run.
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
      if (!accepted.has(accept[1])) accepted.set(accept[1], performance.now());
      return Response.json({
        message_id: accept[1],
        body: message,
        delivery: "steer",
        accepted_as: "user_turn",
        attempt: Number(accept[2]),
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
      extensions: [join(import.meta.dir, "envoy.ts"), ...extensions],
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
  const connection = await connect({ servers: nats });
  cleanup.push(() => connection.close());
  await deleteRelayCapturingStreams(connection);
  const codec = StringCodec();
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
      const frame: unknown = JSON.parse(codec.decode(message.data));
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
  // Arm the publisher as Dispatch does. The separate host uses its real clock, so send
  // real watch pings too. The tests await events rather than wait for a ping to pass. A host that
  // resumes a long session answers once its loop is free of the resume's work.
  await connection.request(
    control,
    codec.encode(JSON.stringify({ type: "replay", v: AGENT_STREAM_PROTOCOL })),
    { timeout: Math.floor(timeLeft()) }
  );
  const ping = setInterval(() => {
    connection.publish(
      control,
      codec.encode(JSON.stringify({ type: "watch", v: AGENT_STREAM_PROTOCOL }))
    );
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
      payload: codec.encode(payload),
      seq,
      stopped: closed,
    });
  };

  return {
    accepted,
    frames,
    host,
    requests,
    observe,
    root,
    sentAt,
    sessions,
    sid,
    /** Sets how the stand-in answers each model request from now on. */
    answerModels(answer: (request: Request) => ModelAnswer) {
      answerModel = answer;
    },
    /** Relays an Envoy message on a role topic, which the session shows as a card. */
    async card(text: string) {
      await relay(roleLaneEnvelope("notifications.role.live-stop", text, randomUUID()));
    },
    async send(body: string) {
      const id = randomUUID();
      const label = `send-${id.slice(0, 8)}`;
      stored.set(id, body);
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
    async nextModel(what: string) {
      const turn = await observe(what, () => modelTurns[modelIndex]);
      modelIndex += 1;
      return turn;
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
    async interrupt(turnId: string, limitMs = STOP_LIMIT_MS) {
      // The extension publishes its settled turn frame before answering this request. A
      // successful answer therefore bounds both settlement and the reply from the real host.
      const data = codec.encode(
        JSON.stringify({ type: "interrupt", turnId, v: AGENT_STREAM_PROTOCOL })
      );
      const answer = await connection.request(control, data, { timeout: limitMs });
      const parsed = parseAgentStreamInterruptAnswer(JSON.parse(codec.decode(answer.data)));
      if (parsed === null) throw new Error(`Invalid stop answer: ${codec.decode(answer.data)}`);
      return parsed;
    },
  };
}

test.skipIf(skip)(
  "an interrupt during a sleeping bash tool ends the turn within 2 s and the same session takes the next Dispatch message",
  async () => {
    const session = await startSession();
    const firstLine = "Run a command that waits.";
    await session.send(firstLine);
    const first = await session.nextModel("the first Dispatch message to reach the model");
    expect(newestMessage(first.request.body)).toContain(firstLine);
    const turnId = await session.runningAfter(1);
    const started = join(session.root, "tool-started");
    const release = join(session.root, "tool-release");
    cleanup.push(() => writeFile(release, ""));
    first.reply([
      call("bash", {
        command: `touch '${started}'; while [ ! -e '${release}' ]; do sleep 0.1; done`,
      }),
    ]);
    await session.observe("bash to start sleeping", async () => await Bun.file(started).exists());
    expect(await session.interrupt(turnId)).toEqual(stopped);
    const before = await session.waitForIdle();
    const last = (await readFile(before.sessionFile, "utf8"))
      .trimEnd()
      .split("\n")
      .map((line) => AssistantEntry.safeParse(JSON.parse(line)))
      .findLast((entry) => entry.success);
    expect(last?.data?.message.stopReason).toBe("aborted");

    const nextLine = "Answer the next message in the same session.";
    await session.send(nextLine);
    const next = await session.nextModel(
      "the next Dispatch message to reach the same model process"
    );
    expect(newestMessage(next.request.body)).toContain(nextLine);
    expect(await session.runningAfter(3)).not.toBe(turnId);
    next.reply([{ type: "text", text: "I received it." }]);
    const after = await session.waitForIdle();
    expect(after.sessionId).toBe(session.sid);
    expect(after.sessionFile).toBe(before.sessionFile);
  }
);

test.skipIf(skip)(
  "an interrupt during a streaming model reply ends the turn within 2 s",
  async () => {
    const session = await startSession();
    await session.send("Stream a reply and wait.");
    const model = await session.nextModel("the streaming request");
    const turnId = await session.runningAfter(1);
    const partial = "This is only the beginning.";
    model.stream(partial);
    await session.observe("the host's partial text event", () =>
      session.events.find(
        (event) =>
          "type" in event &&
          event.type === "message_update" &&
          JSON.stringify(event).includes(partial)
      )
    );
    expect(await session.interrupt(turnId)).toEqual(stopped);
    await session.waitForIdle();
    await session.observe("the stopped turn frame", () => session.frames[2]);
    expect(session.frames.map((frame) => frame.running)).toEqual([false, true, false]);
  }
);

test.skipIf(skip)(
  "a stop whose turn end a blocked event loop holds past Dispatch's 5 s wait, withdrawing nothing, is still answered within the late window",
  async () => {
    // A turn whose end a blocked event loop holds: the stop's abort reaches the host, and the
    // host's event loop then runs one piece of synchronous work, longer than Dispatch's 5 s wait,
    // before the turn's end reaches pi-envoy. An extension of the case's own does that work, a
    // busy loop, when the aborted reply ends. The block is real time, as the wait it outlasts is.
    const blockMs = AGENT_STREAM_INTERRUPT_ANSWER_MS + 3_000;
    const blocker = join(extensionDirectory(), "block-after-abort.ts");
    await writeFile(
      blocker,
      `export default function blockAfterAbort(pi) {
  pi.on("message_end", (event) => {
    if (event.message?.role !== "assistant" || event.message.stopReason !== "aborted") return;
    const end = performance.now() + ${blockMs};
    while (performance.now() < end);
  });
}
`
    );
    const session = await startSession({ extensions: [blocker] });
    await session.send("Hold this turn until stopped.");
    await session.nextModel("the request the stop will abort");
    const turnId = await session.runningAfter(1);
    const pressed = performance.now();
    const answer = await session.interrupt(
      turnId,
      AGENT_STREAM_INTERRUPT_ANSWER_MS + AGENT_STREAM_INTERRUPT_LATE_ANSWER_MS
    );
    expect(performance.now() - pressed).toBeGreaterThan(AGENT_STREAM_INTERRUPT_ANSWER_MS);
    expect(answer).toEqual(stopped);
  }
);

test.skipIf(skip)(
  "an interrupt naming the previous turn leaves the running turn to its end",
  async () => {
    const session = await startSession();
    await session.send("Finish the first turn.");
    const first = await session.nextModel("the first request");
    const old = await session.runningAfter(1);
    first.reply([{ type: "text", text: "Finished." }]);
    await session.waitForIdle();
    await session.send("Hold the next turn.");
    const next = await session.nextModel("the second request");
    const live = await session.runningAfter(3);
    expect(live).not.toBe(old);
    expect(await session.interrupt(old)).toEqual({
      outcome: "nothing_to_stop",
      v: AGENT_STREAM_PROTOCOL,
    });
    expect((await session.state()).isSettled).toBe(false);
    const complete = "The second turn ended normally.";
    next.reply([{ type: "text", text: complete }]);
    const state = await session.waitForIdle();
    expect(await readFile(state.sessionFile, "utf8")).toContain(complete);
    await session.observe("the second turn's settled frame", () => session.frames[4]);
    expect(session.frames.map((frame) => frame.running)).toEqual([false, true, false, true, false]);
  }
);

test.skipIf(skip)(
  "a real host Stop withdraws a queued tagged Dispatch Send, records it privately and delivers a new resend once",
  async () => {
    const session = await startSession();
    await session.send("Hold this turn until stopped.");
    await session.nextModel("the request the stop will abort");
    const turnId = await session.runningAfter(1);
    const queued = `Withdraw this queued Dispatch Send: ${randomUUID()}`;
    const withdrawnID = await session.send(queued);
    await session.observe("the Send in the host's steering queue", async () =>
      (await session.state()).queuedMessages.steering.some((message) => message.includes(queued))
    );
    const before = await session.state();
    // The host can keep the first turn in memory until it has an assistant message.
    let beforeEntries: unknown[] = [];
    try {
      beforeEntries = (await readFile(before.sessionFile, "utf8"))
        .trimEnd()
        .split("\n")
        .map((line) => JSON.parse(line));
    } catch (error) {
      if (
        typeof error !== "object" ||
        error === null ||
        !("code" in error) ||
        error.code !== "ENOENT"
      ) {
        throw error;
      }
    }
    expect(
      beforeEntries.some((entry) => {
        const user = UserEntry.safeParse(entry);
        return user.success && user.data.message.tag === withdrawnID;
      })
    ).toBe(false);

    expect(await session.interrupt(turnId)).toEqual({
      ...stopped,
      withdrawn: [withdrawnID],
    });
    const stoppedState = await session.waitForIdle();
    expect(stoppedState.queuedMessages.steering).toEqual([]);
    const afterStop: unknown[] = (await readFile(stoppedState.sessionFile, "utf8"))
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line));
    const withdrawals = transcriptRecordsIn(afterStop, STOP_WITHDRAWN_ENTRY);
    expect(withdrawals).toHaveLength(1);
    expect(withdrawals[0]?.data).toEqual({
      turnId,
      messageIds: [withdrawnID],
      at: expect.any(Number),
    });
    const stoppedUsers = afterStop.flatMap((entry) => {
      const user = UserEntry.safeParse(entry);
      return user.success ? [user.data.message] : [];
    });
    expect(stoppedUsers).not.toContainEqual(expect.objectContaining({ tag: withdrawnID }));
    expect(stoppedUsers.some((message) => JSON.stringify(message.content).includes(queued))).toBe(
      false
    );

    const resend = `A new resend after Stop: ${randomUUID()}`;
    const resendID = await session.send(resend);
    const next = await session.nextModel("the new resend, not the withdrawn Send, to start a turn");
    expect(newestMessage(next.request.body)).toContain(resend);
    expect(JSON.stringify(ownMessages(next.request.body))).not.toContain(queued);
    expect(await session.runningAfter(3)).not.toBe(turnId);
    next.reply([{ type: "text", text: "Read the new resend once." }]);
    const after = await session.waitForIdle();
    expect(after.sessionId).toBe(session.sid);
    expect(after.sessionFile).toBe(before.sessionFile);
    const finalEntries: unknown[] = (await readFile(after.sessionFile, "utf8"))
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line));
    const users = finalEntries.flatMap((entry) => {
      const user = UserEntry.safeParse(entry);
      return user.success ? [user.data.message] : [];
    });
    expect(users.filter((message) => message.tag === withdrawnID)).toEqual([]);
    expect(users.some((message) => JSON.stringify(message.content).includes(queued))).toBe(false);
    expect(users.filter((message) => message.tag === resendID)).toHaveLength(1);
    expect(
      users.filter((message) => JSON.stringify(message.content).includes(resend))
    ).toHaveLength(1);
    expect(transcriptRecordsIn(finalEntries, STOP_WITHDRAWN_ENTRY)).toEqual(withdrawals);
    const modelRequests = session.requests.filter(
      (request) => request.path === "/anthropic/v1/messages"
    );
    expect(modelRequests).toHaveLength(2);
    for (const request of modelRequests) {
      // Read the whole request too: private entries must not leak through system context.
      const serialized = JSON.stringify(request.body);
      expect(serialized).not.toContain(queued);
      expect(serialized).not.toContain(STOP_WITHDRAWN_ENTRY);
      expect(serialized).not.toContain(withdrawnID);
    }
    expect(
      session.requests.filter((request) => request.path === `/api/v1/messages/${withdrawnID}/reply`)
    ).toEqual([]);
  }
);

/** The tool turns of the stored session the terminal-UI case resumes: 341,626 entries, 298 MB. */
const LONG_SESSION_STEPS = 52_606;

/** A block of the host's event loop this long or longer, after a Stop, fails the terminal-UI case:
 *  the stopped turn's end must not hold a Send or the next Stop. */
const LONG_BLOCK_MS = 2_000;

/** One line of the loop timer's log: the wall time a block began and how long it lasted. */
const LoopBlock = z.object({ at: z.number(), ms: z.number() });

/** How long a responsive host takes at most to end a turn after its last model response: the
 *  Sends after a turn go once its settled frame arrives or this long after that response, whichever
 *  comes first, so a host that blocks at the turn's end reads them inside the block. */
const TURN_END_MS = 400;

/** The turn the newest turn frame shows running, if it shows one that a Stop can end. */
function runningTurn(frames: readonly AgentStreamTurnFrame[]): string | undefined {
  const newest = frames.at(-1);
  return newest?.running === true && newest.stoppable ? newest.turnId : undefined;
}

// A long session in the terminal UI with compacted history shown inline. On such a session a
// card's turn can end with a redraw that reads the whole stored history back, for longer while a
// background job runs, and pi-envoy can read every stored card again before each model request:
// while either runs, the host reads no Send and no Stop. The case resumes a stored session of that
// shape (`writeLongSession`). A card opens a turn that starts a background job, Sends go through
// that turn, its end and the 90 s after it, and a second turn, which another card opens while the
// job still runs, is stopped as the host sets up its streaming model request: its aborted end runs
// the same redraw. pi-envoy answers the Stop as that turn settles, which on some builds comes before
// the redraw, so a loop timer in the session process also watches the time after the Stop.
test.skipIf(skip)(
  "in the terminal UI on a long session with compacted history shown inline, Sends are accepted within 1 s at the 90th percentile through a turn's end, and a Stop is answered within 2 s with no long block after it",
  async () => {
    const timerDirectory = extensionDirectory();
    const blocksFile = join(timerDirectory, "loop-blocks.jsonl");
    const loopTimer = join(timerDirectory, "loop-timer.ts");
    // Each block of the host's event loop, timed from the tick before it so that none reads short,
    // and a line each second.
    // A block is written only when it ends, so the case reads the log once a later line shows the
    // loop ran past the window: every block that began in it has then ended and been written.
    await writeFile(
      loopTimer,
      `import { appendFileSync } from "node:fs";
import { isMainThread } from "node:worker_threads";
export default function loopTimer() {
  if (!isMainThread) return;
  const tick = 50;
  const write = (at, ms) => appendFileSync(${JSON.stringify(blocksFile)}, JSON.stringify({ at, ms }) + "\\n");
  let last = Date.now();
  let beat = last;
  setInterval(() => {
    const now = Date.now();
    const ms = now - last;
    if (ms >= 300) write(last, ms);
    if (now - beat >= 1000) {
      write(now, 0);
      beat = now;
    }
    last = now;
  }, tick).unref();
}
`
    );
    const session = await startLongSession(LONG_SESSION_STEPS, [loopTimer]);
    const sends: { readonly body: string; readonly id: Promise<string> }[] = [];
    const sendNow = (body: string) => {
      const id = session.send(body);
      // Read below, once every Send has gone; a send that fails fails the case there.
      id.catch(() => undefined);
      sends.push({ body, id });
    };
    const read = [{ type: "text", text: "Read." }] as const;

    const background = join(session.root, "background-job");
    await writeFile(background, "");
    await session.card("The nightly build finished; check its result.");
    const opening = await session.nextModel("the request of the turn the card opens");
    const cardTurn = await session.observe("the card's running turn", () =>
      runningTurn(session.frames)
    );
    // A settled frame names no turn: the card's turn has ended at the first frame after its own
    // that shows no turn, or another one, running.
    const cardFrame = session.frames.length - 1;
    const cardTurnEnded = () =>
      session.frames
        .slice(cardFrame + 1)
        .some((frame) => !frame.running || frame.turnId !== cardTurn);
    sendNow("A Send while the card's turn runs.");
    opening.reply([
      call("bash", { command: `while [ -e '${background}' ]; do sleep 1; done`, async: true }),
    ]);
    sendNow("A Send while the background job starts.");
    const inTurn = [...sends];
    const turnRequests: Request[] = [opening.request];
    let request = await session.nextModel("the request after the background job started");
    let lastResponse: number;
    // Each Send of the turn the host accepts before its next request joins that request; the
    // response to the request that holds them all is the turn's last.
    for (;;) {
      turnRequests.push(request.request);
      const ids = await settled("the turn's Sends", Promise.all(inTurn.map(({ id }) => id)));
      await session.observe("the session's accept of each Send of the turn", () =>
        ids.every((id) => session.accepted.has(id))
      );
      // The people's answers list a request carries prints the Sends too, so only a message of
      // the conversation counts.
      const carried = inTurn.every(({ body }) =>
        turnRequests.some((turnRequest) =>
          ownMessages(turnRequest.body).some((message) => {
            const text = JSON.stringify(message);
            return text.includes(body) && !text.includes(SESSION_ANSWERS_MARKER);
          })
        )
      );
      if (carried) session.answerModels(() => read);
      lastResponse = performance.now();
      request.reply([{ type: "text", text: "The job runs in the background; I will report." }]);
      if (carried) break;
      request = await session.nextModel("the request that holds the turn's steered Sends");
    }
    const turnEnd = lastResponse;
    await session.observe(
      "the card's turn to end",
      () => cardTurnEnded() || performance.now() - turnEnd >= TURN_END_MS
    );
    for (let count = 1; count <= 4; count++) {
      if (count > 1) {
        await span(500, "a person's Sends in the 2 s after a turn's last model response");
      }
      sendNow(`A Send after the card's turn, number ${count}.`);
    }
    for (let count = 1; performance.now() < turnEnd + 90_000; count++) {
      await span(4_000, "a person's Sends in the 90 s after the turn, while its job runs");
      sendNow(`A Send while the background job runs, number ${count}.`);
    }

    const opener = "Run the check, then answer at length.";
    const done = "check-done";
    const partial = "This is only the beginning of the answer.";
    session.answerModels((modelRequest) => {
      const newest = newestMessage(modelRequest.body);
      if (newest.includes(done)) return { stream: partial };
      return newest.includes(opener) ? "case" : read;
    });
    const windowIds = await settled("the Sends' frames", Promise.all(sends.map(({ id }) => id)));
    // The card must find the host idle, so that it opens a turn of its own rather than joining a
    // Send's. The host takes queued Sends in order, so once the newest is a message of the
    // conversation and no turn runs, no Send waits to start one.
    const newestSend = windowIds.at(-1);
    await session.observe("the host to settle after the Sends", async () => {
      if (session.frames.at(-1)?.running !== false) return false;
      const taken = (await newestEntries(session.sessions)).some(
        (entry) => UserEntry.safeParse(entry).data?.message.tag === newestSend
      );
      return taken && session.frames.at(-1)?.running === false;
    });
    await session.card(opener);
    const check = await session.nextModel("the request of the turn the Stop ends");
    const stoppedTurn = await session.observe("the turn's running frame", () =>
      runningTurn(session.frames)
    );
    const started = join(session.root, "check-started");
    const hold = join(session.root, "check-hold");
    await writeFile(hold, "");
    check.reply([
      call("bash", {
        command: `touch '${started}'; while [ -e '${hold}' ]; do sleep 0.05; done; echo ${done}`,
      }),
    ]);
    await session.observe("the check to start", async () => await Bun.file(started).exists());
    const answersReads = () =>
      session.requests.filter((request) => request.path.endsWith("/answers")).length;
    const readsBefore = answersReads();
    await rm(hold);
    // pi-envoy reads people's answers as the host sets its next model request up, then reads what
    // the session's record proves it took of them: on a long session that work can hold the loop
    // for seconds, so the Stop goes just after the read's answer, into that work.
    await session.observe(
      "the next request's read of people's answers",
      () => answersReads() > readsBefore
    );
    await span(50, "the read's answer reaches the host before the Stop does");
    const pressed = performance.now();
    const pressedAt = Date.now();
    const stop = session
      .interrupt(
        stoppedTurn,
        AGENT_STREAM_INTERRUPT_ANSWER_MS + AGENT_STREAM_INTERRUPT_LATE_ANSWER_MS
      )
      .then(
        (answer) => ({ answer, ms: performance.now() - pressed }),
        (error: unknown) => ({ error, ms: performance.now() - pressed })
      );
    await span(1_000, "a person's Send 1 s after the Stop");
    sendNow("A Send one second after the Stop.");
    const stopOutcome = await settled("the Stop's answer", stop);
    const ids = await settled("every Send's frame", Promise.all(sends.map(({ id }) => id)));
    await session.observe("the session's accept of every Send", () =>
      ids.every((id) => session.accepted.has(id))
    );
    await session.observe("the host to settle after the Stop", () => !runningTurn(session.frames));
    const windowEnd = Date.now() + 10_000;
    const blocks = await session.observe(
      "the loop timer to run past the 10 s after the stopped turn's end",
      async () => {
        const logged = (await readFile(blocksFile, "utf8").catch(() => ""))
          .split("\n")
          .filter((line) => line !== "")
          .map((line) => LoopBlock.parse(JSON.parse(line)));
        return logged.some((block) => block.at > windowEnd) ? logged : undefined;
      }
    );
    const longAfterStop = blocks.filter(
      (block) => block.ms >= LONG_BLOCK_MS && block.at >= pressedAt && block.at <= windowEnd
    );
    const aborted = (await newestEntries(session.sessions)).some(
      (entry) => AssistantEntry.safeParse(entry).data?.message.stopReason === "aborted"
    );

    const waits = ids.map(
      (id) => (session.accepted.get(id) ?? Number.NaN) - (session.sentAt.get(id) ?? Number.NaN)
    );
    const ordered = waits.toSorted((a, b) => a - b);
    const p90 = ordered[Math.ceil(ordered.length * 0.9) - 1] ?? Number.NaN;
    const longest = ordered.at(-1) ?? Number.NaN;
    const afterTurn = ids.filter((id) => {
      const at = session.sentAt.get(id) ?? Number.NaN;
      return at >= turnEnd && at <= turnEnd + 2_000;
    }).length;
    const lastSend = Math.max(...ids.map((id) => session.sentAt.get(id) ?? Number.NaN));
    const failures: string[] = [];
    if (turnRequests.length < 2) {
      failures.push(`the card's turn made ${turnRequests.length} model request`);
    }
    if (!cardTurnEnded()) failures.push("the card's turn did not end");
    if (ids.length < 20) failures.push(`${ids.length} Sends went, not 20`);
    if (afterTurn < 3) {
      failures.push(`${afterTurn} Sends went in the 2 s after the turn's last response, not 3`);
    }
    if (lastSend < turnEnd + 90_000) {
      failures.push(`the last Send went ${Math.round(lastSend - turnEnd)} ms after the turn`);
    }
    if (!(p90 <= 1_000)) {
      failures.push(`the Sends' 90th percentile wait was ${Math.round(p90)} ms`);
    }
    if (!(longest < 3_000)) failures.push(`a Send waited ${Math.round(longest)} ms`);
    if ("error" in stopOutcome) {
      failures.push(`the Stop had no answer in ${Math.round(stopOutcome.ms)} ms`);
    } else {
      if (!Bun.deepEquals(stopOutcome.answer, stopped)) {
        failures.push(`the Stop's answer was ${JSON.stringify(stopOutcome.answer)}`);
      }
      if (!(stopOutcome.ms <= STOP_LIMIT_MS)) {
        failures.push(`the Stop's answer came after ${Math.round(stopOutcome.ms)} ms`);
      }
    }
    if (!aborted) failures.push("the session file holds no aborted reply");
    for (const block of longAfterStop) {
      failures.push(
        `the session's event loop blocked ${block.ms} ms, ${block.at - pressedAt} ms after the Stop`
      );
    }
    expect(failures).toEqual([]);
  }
);
