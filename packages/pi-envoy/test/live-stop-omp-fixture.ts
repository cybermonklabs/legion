import { afterEach } from "bun:test";
import { randomUUID } from "node:crypto";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import {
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
  deleteRelayCapturingStreams,
  deliveryFor,
  messageStream,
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
import { connect, headers, StringCodec } from "nats";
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

export const UserEntry = z.object({
  type: z.literal("message"),
  message: z.object({
    role: z.literal("user"),
    tag: z.string().optional(),
    content: z.unknown(),
  }),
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
    startSession: (options?: { readonly extensions?: readonly string[] }) =>
      startSession(setup, cleanup, options),
    close: async () => {
      for (const step of cleanup.splice(0).reverse()) await step();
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

function diagFirstExtension(file: string): string {
  return `import { appendFileSync } from "node:fs";
import { isMainThread } from "node:worker_threads";
const file = ${JSON.stringify(file)};
const stamp = (label, at = Date.now()) =>
  appendFileSync(file, JSON.stringify({ at, label, pid: process.pid }) + "\\n");
stamp("diag-first.ts module evaluated" + (isMainThread ? "" : " (worker)"));
if (isMainThread) {
  let last = Date.now();
  const timer = setInterval(() => {
    const now = Date.now();
    if (now - last >= 250) stamp("omp event loop blocked " + (now - last) + " ms from here", last);
    last = now;
  }, 50);
  timer.unref();
}
export default function diagFirst(pi) {
  stamp("diag-first.ts factory called");
  pi.on("session_start", () => {
    stamp("diag-first.ts session_start");
  });
}
`;
}

interface DiagRow {
  readonly at: number;
  readonly label: string;
  readonly pid?: number;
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

async function startSession(
  setup: OmpNatsGuard["setup"],
  cleanup: Cleanup,
  { extensions = [] }: { readonly extensions?: readonly string[] } = {}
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

async function openSession<H>(
  setup: OmpNatsGuard["setup"],
  cleanup: Cleanup,
  extensions: readonly string[],
  launch: HostLaunch<H>
) {
  const diagEntered = Date.now();
  const { binary, nats } = setup();
  const { root, home, workspace, sessions } = await ompRoot(binary, "live-stop-omp-", cleanup);
  const diagRooted = Date.now();
  const diagParseCache = join(home, ".omp", "cache", "legacy-pi-extension-cache.db");
  let diagSeeded = "absent";
  try {
    diagSeeded = `${statSync(diagParseCache).size} bytes`;
  } catch {}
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
  const diagFile = join(root, "diag-timeline.jsonl");
  const diagFirst = join(root, "diag-first.ts");
  await writeFile(diagFirst, diagFirstExtension(diagFile));
  const diagFixture: DiagRow[] = [
    { at: diagEntered, label: "fixture: openSession entered" },
    { at: diagRooted, label: `fixture: ompRoot done; seeded parse cache ${diagSeeded}` },
  ];
  const diagLaunch = Date.now();
  const diagAt = () => `+${Date.now() - diagLaunch}ms`;
  const diagTimeline = (when: string) => {
    let lines: string[] = [];
    try {
      lines = readFileSync(diagFile, "utf8")
        .split("\n")
        .filter((line) => line !== "");
    } catch (error) {
      console.error(`[diag] no timeline file: ${String(error)}`);
    }
    const rows = [...diagFixture, ...lines.map((line) => JSON.parse(line) as DiagRow)].sort(
      (a, b) => a.at - b.at
    );
    console.error(
      `[diag] timeline ${when}; ms after the fixture's launch stamp | label | pid:\n${rows
        .map(
          (row) => `[diag]   ${String(row.at - diagLaunch).padStart(7)} | ${row.label} | ${row.pid ?? "test"}`
        )
        .join("\n")}`
    );
    let cacheNow = "absent";
    try {
      cacheNow = `${statSync(diagParseCache).size} bytes`;
    } catch {}
    console.error(`[diag] parse cache ${when}: ${cacheNow} (seeded: ${diagSeeded})`);
    const logs = join(home, ".omp", "logs");
    try {
      for (const name of readdirSync(logs, { recursive: true }).map(String)) {
        const file = join(logs, name);
        if (!statSync(file).isFile()) continue;
        const tail = readFileSync(file, "utf8").split("\n").slice(-60);
        console.error(
          `[diag] omp log ${name} ${when}, last lines:\n${tail.map((line) => `[diag]   ${line.slice(0, 400)}`).join("\n")}`
        );
      }
    } catch (error) {
      console.error(`[diag] no omp logs: ${String(error)}`);
    }
  };
  let diagSeen = 0;
  const diagTimer = setInterval(() => {
    for (; diagSeen < requests.length; diagSeen++) {
      const request = requests[diagSeen];
      console.error(`[diag] ${diagAt()} stand-in request ${request?.path}`);
    }
  }, 25);
  cleanup.push(async () => clearInterval(diagTimer));
  diagFixture.push({ at: diagLaunch, label: "fixture: launch stamp (before transcript write and spawn)" });
  const host = launch.start(
    binary,
    {
      extensions: [diagFirst, join(import.meta.dir, "../extensions/envoy.ts"), ...extensions],
      home,
      workspace,
      sessions,
      env: {
        ENVOY_URL: base,
        ENVOY_NATS_URL: nats,
        DISPATCH_URL: base,
        DISPATCH_TOKEN: fixtureSecret("dsp"),
        ENVOY_DIAG_TIMELINE: diagFile,
        PI_DEBUG_STARTUP: "1",
      },
    },
    (error) => {
      closed.error = error;
    }
  );
  diagFixture.push({ at: Date.now(), label: "fixture: launch.start returned (transcript written, omp spawned)" });
  for (const name of readdirSync(sessions).filter((file) => file.endsWith(".jsonl"))) {
    diagFixture.push({
      at: Date.now(),
      label: `fixture: transcript ${name} holds ${statSync(join(sessions, name)).size} bytes`,
    });
  }
  const diagScreen = () =>
    typeof host === "object" && host !== null && "screen" in host && typeof host.screen === "function"
      ? String(host.screen()).split("\n").slice(-40).join("\n")
      : undefined;
  const diagScreens = setInterval(() => {
    const screen = diagScreen();
    if (screen !== undefined) console.error(`[diag] screen at ${diagAt()}:\n${screen}\n[diag] end of screen`);
  }, 5_000);
  cleanup.push(async () => clearInterval(diagScreens));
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
  }).catch((error: unknown) => {
    clearInterval(diagScreens);
    diagFixture.push({ at: Date.now(), label: "fixture: gave up waiting for the registration" });
    diagTimeline("at the give-up");
    console.error(`[diag] stand-in paths: ${JSON.stringify(requests.map((request) => request.path))}`);
    console.error(`[diag] screen at the give-up (${diagAt()}):\n${diagScreen()}\n[diag] end of screen`);
    throw error;
  });
  clearInterval(diagScreens);
  const diagSeenMarks = new Set<string>();
  const diagAfter = setInterval(() => {
    const whole = typeof host === "object" && host !== null && "screen" in host && typeof host.screen === "function" ? String(host.screen()) : "";
    for (const mark of ["Session compacted", "Model scope:", "Resumed", "compacted"]) {
      if (!diagSeenMarks.has(`screen:${mark}`) && whole.includes(mark)) {
        diagSeenMarks.add(`screen:${mark}`);
        diagFixture.push({ at: Date.now(), label: `fixture: screen first shows ${JSON.stringify(mark)}` });
        const line = whole.split("\n").find((row) => row.includes(mark));
        console.error(`[diag] ${diagAt()} screen first shows ${JSON.stringify(mark)}: ${line}`);
      }
    }
    try {
      for (const name of readdirSync(join(home, ".omp", "logs"), { recursive: true }).map(String)) {
        const text = readFileSync(join(home, ".omp", "logs", name), "utf8");
        for (const mark of ["InteractiveMode.renderInitialMessages:start", "InteractiveMode.renderInitialMessages:done", "InteractiveMode.init:done"]) {
          if (!diagSeenMarks.has(`log:${mark}`) && text.includes(mark)) {
            diagSeenMarks.add(`log:${mark}`);
            diagFixture.push({ at: Date.now(), label: `fixture: omp log first shows ${mark}` });
          }
        }
      }
    } catch {}
  }, 50);
  const diagAfterScreens = setInterval(() => {
    const screen = diagScreen();
    if (screen !== undefined) console.error(`[diag] screen after registration at ${diagAt()}:\n${screen.split("\n").slice(-14).join("\n")}\n[diag] end of screen`);
  }, 2_000);
  cleanup.push(async () => {
    clearInterval(diagAfter);
    clearInterval(diagAfterScreens);
  });
  diagFixture.push({ at: Date.now(), label: "fixture: saw POST /v1/interests/subscribe" });
  diagTimeline("at the registration");
  cleanup.push(async () => diagTimeline("at cleanup"));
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
    async interrupt(turnId: string, limitMs = Math.floor(timeLeft())) {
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
