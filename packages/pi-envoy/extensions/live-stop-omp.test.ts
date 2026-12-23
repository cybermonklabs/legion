import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFile, writeFile } from "node:fs/promises";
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
  spawnRpc,
  transcriptRecordsIn,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, timeLeft, until } from "@legion/test-fixtures/wait";
import { connect, headers, StringCodec } from "nats";
import { z } from "zod";
import { STOP_WITHDRAWN_ENTRY } from "../src/stop-withdrawn";

const { skip, setup } = ompNatsGuard();
const STOP_LIMIT_MS = 2_000;
const cleanup: Cleanup = [];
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

async function openSession<H>(extensions: readonly string[], launch: HostLaunch<H>) {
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
    // The take of a person's direct post, which answers the body the post stored.
    const take = /^\/api\/v1\/comments\/([^/]+)\/deliveries\/(\d+)\/state$/.exec(url.pathname);
    if (take?.[1] !== undefined) {
      const post = stored.get(take[1]);
      if (post === undefined) return Response.json({ code: "COMMENT_NOT_FOUND" }, { status: 404 });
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
    answerModels(answer: (request: Request) => ModelAnswer) {
      answerModel = answer;
    },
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
    /** Relays a person's post to the session's direct conversation, the frame a direct post's
     *  sender builds, and returns the post's id. */
    async post(body: string) {
      const id = randomUUID();
      const label = `post-${id.slice(0, 8)}`;
      stored.set(id, body);
      const actor = { id: "alice", kind: "user" };
      const target = `session:${sid}`;
      const createdAt = new Date().toISOString();
      const envelope = {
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
      seq += 1;
      await sendRelayFrame({
        connection,
        newHeaders: headers,
        sessionID: sid,
        subject,
        payload: codec.encode(JSON.stringify(envelope)),
        seq,
        stopped: closed,
      });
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

// A person's post to the session's direct conversation is taken at the comment take route as the
// person's own turn; a second post queued behind it is withdrawn by Stop as a Send is.
test.skipIf(skip)(
  "a person's direct post is taken as the turn, and a real host Stop withdraws a second queued post",
  async () => {
    const session = await startSession();
    const first = `Hold this turn until stopped: ${randomUUID()}`;
    await session.post(first);
    const held = await session.nextModel("the request the post started");
    expect(newestMessage(held.request.body)).toContain(first);
    const turnId = await session.runningAfter(1);
    const queued = `Withdraw this queued direct post: ${randomUUID()}`;
    const withdrawnID = await session.post(queued);
    await session.observe("the second post in the host's steering queue", async () =>
      (await session.state()).queuedMessages.steering.some((message) => message.includes(queued))
    );

    expect(await session.interrupt(turnId)).toEqual({ ...stopped, withdrawn: [withdrawnID] });
    const stoppedState = await session.waitForIdle();
    expect(stoppedState.queuedMessages.steering).toEqual([]);
    const afterStop: unknown[] = (await readFile(stoppedState.sessionFile, "utf8"))
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(transcriptRecordsIn(afterStop, STOP_WITHDRAWN_ENTRY).map(({ data }) => data)).toEqual([
      { turnId, messageIds: [withdrawnID], at: expect.any(Number) },
    ]);
    const users = afterStop.flatMap((entry) => {
      const user = UserEntry.safeParse(entry);
      return user.success ? [user.data.message] : [];
    });
    expect(users.filter((message) => message.tag === withdrawnID)).toEqual([]);
    expect(users.some((message) => JSON.stringify(message.content).includes(queued))).toBe(false);
    expect(
      session.requests.filter((request) => request.path.endsWith("/state")).map(({ path }) => path)
    ).toEqual(
      expect.arrayContaining([
        expect.stringMatching(/^\/api\/v1\/comments\/[^/]+\/deliveries\/1\/state$/),
      ])
    );
  }
);
