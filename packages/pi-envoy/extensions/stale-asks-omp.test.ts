import { afterEach, expect, test } from "bun:test";
import { link, readdir, readFile, rm, writeFile } from "node:fs/promises";
import * as path from "node:path";
import {
  type Block,
  type Cleanup,
  deliveryFor,
  isSelfCheck,
  isSummarization,
  messageStream,
  newestMessage,
  ompRoot,
  ownMessages,
  type Request,
  type Rpc,
  resumeId,
  serveStandin,
  spawnRpc,
  transcriptRecordsIn,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";

const omp = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";
const skipped = omp === undefined && !onActions;
const binary = (): string => {
  if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
  return omp;
};

const DISPATCH_TOKEN = fixtureSecret("dsp");

const HOUR = 3_600;
const T = "2026-12-01T12:00:00.000Z";
const T_MS = Date.parse(T);
const OPENED_MS = T_MS - 25 * HOUR * 1000;
const ASK_ID = "00000000-0000-4000-8000-0000000000a1";
const QUESTION = "Which window should the deploy use?";

const REMINDER_HEAD = "Before you end this turn, check the old asks you have open in Dispatch.";
const STAMP_ENTRY = "envoy-stale-asks-prompted";

function at(seconds: number): string {
  return new Date(T_MS + seconds * 1000).toISOString();
}

function openAsks(session: string, asOf: string | undefined): Record<string, unknown> {
  const asks =
    asOf === undefined
      ? []
      : [
          {
            id: ASK_ID,
            ref: `/issues/ACME-1/asks/${ASK_ID}`,
            question: QUESTION,
            kind: "question",
            urgency: "med",
            created_at: new Date(OPENED_MS).toISOString(),
            age_seconds: Math.floor((Date.parse(asOf) - OPENED_MS) / 1000),
            priority: null,
            priority_from: null,
            resolved_priority: null,
            owner: { issue: { key: "ACME-1", title: "The deploy", assignee: null } },
            human_replied: false,
            last_reply: null,
            waiting_on: "human",
            waiting_on_person: "person@example.org",
          },
        ];
  return {
    session_id: session,
    as_of: asOf ?? T,
    opened_since: false,
    count: asks.length,
    waiting_on_human: asks.length,
    waiting_on_agent: 0,
    asks,
  };
}

interface Read {
  readonly index: number;
  readonly step: number;
  readonly session: string;
  readonly kind: "arming" | "stop" | "self-check";
  aborted: boolean;
}

interface Turn {
  readonly index: number;
  readonly step: number;
  readonly request: Request;
}

type StopAnswer = "snapshot" | "unavailable" | "hold";

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
});

const makeDirectory = temporaryDirectories("stale-asks-omp");

function standIn(
  workspace: string,
  options: {
    readonly arm?: boolean;
    readonly reply?: (step: number, turn: number) => readonly Block[] | undefined;
  }
) {
  const reads: Read[] = [];
  const turns: Turn[] = [];
  const selfChecks: Request[] = [];
  const state = {
    step: 0,
    turnsInStep: 0,
    asOf: undefined as string | undefined,
    stopAnswer: "snapshot" as StopAnswer,
    owner: undefined as string | undefined,
  };
  let held = Promise.withResolvers<Read>();
  let letGo = Promise.withResolvers<void>();
  cleanup.push(async () => letGo.resolve());
  let answered = 0;
  const { requests, base } = serveStandin(cleanup, async (url, body, request) => {
    const index = requests.length - 1;
    if (url.pathname === "/anthropic/v1/messages") {
      answered += 1;
      const record: Request = { path: url.pathname, body };
      let blocks: readonly Block[];
      if (isSelfCheck(record)) {
        selfChecks.push(record);
        blocks = [{ type: "text", text: "PROCEEDING" }];
      } else if (isSummarization(record) || !(Array.isArray(body.tools) && body.tools.length > 0)) {
        blocks = [{ type: "text", text: "Label." }];
      } else {
        turns.push({ index, step: state.step, request: record });
        blocks = options.reply?.(state.step, state.turnsInStep) ?? [
          { type: "text", text: `Answer ${answered}.` },
        ];
        state.turnsInStep += 1;
      }
      return new Response(messageStream(blocks, `msg_${answered}`), {
        headers: { "content-type": "text/event-stream" },
      });
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === "/api/v1/asks/open") {
      const session = url.searchParams.get("author_session") ?? "";
      const read: Read = {
        index,
        step: state.step,
        session,
        kind: url.searchParams.has("since")
          ? "self-check"
          : state.turnsInStep === 0
            ? "arming"
            : "stop",
        aborted: false,
      };
      reads.push(read);
      const snapshot = () =>
        Response.json(
          openAsks(
            session,
            state.owner === undefined || state.owner === session ? state.asOf : undefined
          )
        );
      if (read.kind === "arming" && options.arm !== true) {
        return new Response("unavailable", { status: 503 });
      }
      if (read.kind !== "stop" || state.stopAnswer === "snapshot") return snapshot();
      if (state.stopAnswer === "unavailable") return new Response("unavailable", { status: 503 });
      held.resolve(read);
      const over = Promise.withResolvers<void>();
      request.signal.addEventListener("abort", () => {
        read.aborted = true;
        over.resolve();
      });
      void letGo.promise.then(over.resolve);
      await over.promise;
      return snapshot();
    }
    if (/^\/api\/v1\/agents\/[^/]+\/answers$/.test(url.pathname)) {
      return Response.json(
        {
          code: "NOT_FOUND",
          error: `no route for GET ${url.pathname}`,
          hint: "GET /api/v1 lists every route",
        },
        { status: 404 }
      );
    }
    const id = typeof body.session_id === "string" ? body.session_id : "";
    return Response.json({
      session_id: id,
      machine_id: "stale-asks-machine",
      dir: workspace,
      topics: [],
      ...deliveryFor(url.pathname, body, id),
    });
  });
  return {
    base,
    state,
    reads,
    turns,
    selfChecks,
    held: () => held.promise,
    releaseHold: () => {
      letGo.resolve();
      letGo = Promise.withResolvers<void>();
      held = Promise.withResolvers<Read>();
    },
  };
}

async function stamps(
  sessions: string
): Promise<{ readonly file: string; readonly data: unknown }[]> {
  const files = (await readdir(sessions, { recursive: true }))
    .filter((file) => file.endsWith(".jsonl"))
    .sort();
  const found: { readonly file: string; readonly data: unknown }[] = [];
  for (const file of files) {
    const entries = (await readFile(path.join(sessions, file), "utf8"))
      .split("\n")
      .filter(Boolean)
      .map((line) => JSON.parse(line) as unknown);
    for (const { data } of transcriptRecordsIn(entries, STAMP_ENTRY)) found.push({ file, data });
  }
  return found;
}

function conversationOf(request: Request): string {
  return JSON.stringify(ownMessages(request.body));
}

async function staleSession(
  ompBinary: string,
  options: {
    readonly arm?: boolean;
    readonly reply?: (step: number, turn: number) => readonly Block[] | undefined;
    readonly extension?: string;
    readonly twoCopies?: boolean;
    readonly env?: Readonly<Record<string, string>>;
  } = {}
) {
  const { home, workspace, sessions, root } = await ompRoot(ompBinary, "stale-asks-omp-", cleanup);
  const stand = standIn(workspace, options);
  await writeStandinProfile(home, stand.base);
  const envoy = path.join(import.meta.dir, "envoy.ts");
  const extensions = [envoy];
  if (options.twoCopies === true) {
    const copy = path.join(import.meta.dir, `.envoy-copy-${process.pid}-${Date.now()}.ts`);
    await link(envoy, copy);
    cleanup.push(() => rm(copy, { force: true }));
    extensions.push(copy);
  }
  if (options.extension !== undefined) {
    const file = path.join(root, "beside.ts");
    await writeFile(file, options.extension);
    extensions.push(file);
  }
  let runEnded = Promise.withResolvers<void>();
  const responses = new Map<string, PromiseWithResolvers<Record<string, unknown>>>();
  let commands = 0;
  const start = (args: readonly string[]): Rpc =>
    spawnRpc(
      ompBinary,
      {
        extensions,
        home,
        workspace,
        sessions,
        env: { ENVOY_URL: stand.base, DISPATCH_URL: stand.base, DISPATCH_TOKEN, ...options.env },
        args,
        onFrame: (frame) => {
          if (
            "type" in frame &&
            frame.type === "agent_end" &&
            !("isTerminal" in frame && frame.isTerminal === false) &&
            stand.state.turnsInStep > 0
          ) {
            runEnded.resolve();
          }
          if ("type" in frame && frame.type === "response" && "id" in frame) {
            responses.get(String(frame.id))?.resolve(frame as Record<string, unknown>);
          }
        },
      },
      cleanup
    );
  let rpc = start([]);
  const sendPrompt = (message: string): void => {
    stand.state.step += 1;
    stand.state.turnsInStep = 0;
    runEnded = Promise.withResolvers<void>();
    rpc.send({ type: "prompt", message });
  };
  const prompt = (message: string): Promise<void> => {
    sendPrompt(message);
    return settled(
      `the run of "${message}" to settle`,
      Promise.race([runEnded.promise, rpc.closed])
    );
  };
  return {
    ...stand,
    sessions,
    sendPrompt,
    prompt,
    command: async (command: Record<string, unknown>): Promise<Record<string, unknown>> => {
      commands += 1;
      const id = `stale-asks-${commands}`;
      const response = Promise.withResolvers<Record<string, unknown>>();
      responses.set(id, response);
      rpc.send({ ...command, id });
      const frame = await settled(
        `omp to answer ${String(command.type)}`,
        Promise.race([response.promise, rpc.closed])
      );
      if (frame.success !== true) {
        throw new Error(`omp refused ${String(command.type)}: ${JSON.stringify(frame)}`);
      }
      return (frame.data ?? {}) as Record<string, unknown>;
    },
    restart: async () => {
      await rpc.end();
      rpc = start(["--resume", await resumeId(sessions)]);
    },
    end: () => rpc.end(),
    stepOf: (step: number) => {
      const turns = stand.turns.filter((turn) => turn.step === step);
      const reads = stand.reads.filter((read) => read.step === step && read.kind !== "self-check");
      const first = turns[0]?.index ?? Number.POSITIVE_INFINITY;
      const last = turns.at(-1)?.index ?? Number.NEGATIVE_INFINITY;
      return {
        turns,
        before: reads.filter((read) => read.index < first),
        between: reads.filter((read) => read.index > first && read.index < last),
        after: reads.filter((read) => read.index > last),
      };
    },
  };
}

function isReminder(turn: Turn): boolean {
  return newestMessage(turn.request.body).includes(REMINDER_HEAD);
}

function reminderOf(turns: readonly Turn[]): string {
  expect(turns.map(isReminder)).toEqual([false, true]);
  return newestMessage((turns[1] as Turn).request.body);
}

test.skipIf(skipped)(
  "(a) a 25-hour ask continues the turn once with its age, stays quiet a span less a second, through a resume and a move along the tree, and is named again a full span later",
  async () => {
    const session = await staleSession(binary());
    const id = String((await session.command({ type: "get_state" })).sessionId);

    session.state.asOf = at(-HOUR - 1);
    await session.prompt("First question.");
    const young = session.stepOf(1);
    expect(young.after.map((read) => read.session)).toEqual([id]);
    expect(young.turns.map(isReminder)).toEqual([false]);

    session.state.asOf = T;
    await session.prompt("Second question.");
    const due = session.stepOf(2);
    expect(due.between).toHaveLength(2);
    expect(due.after).toEqual([]);
    const reminder = reminderOf(due.turns);
    expect(reminder).toContain(REMINDER_HEAD);
    expect(reminder).toContain(`1d 1h · question · waiting on human · ACME-1: The deploy`);
    expect(reminder).toContain(QUESTION);
    expect(reminder).toContain(`ask ${ASK_ID}`);

    session.state.asOf = at(24 * HOUR - 1);
    await session.prompt("Third question.");
    expect(session.stepOf(3).after).toHaveLength(1);
    expect(session.stepOf(3).turns.map(isReminder)).toEqual([false]);

    await session.restart();
    await session.prompt("Fourth question.");
    expect(session.stepOf(4).after).toHaveLength(1);
    expect(session.stepOf(4).turns.map(isReminder)).toEqual([false]);

    const { entries } = await session.command({ type: "get_entries" });
    const firstId = (Array.isArray(entries) ? entries : []).flatMap((entry: unknown) =>
      typeof entry === "object" &&
      entry !== null &&
      "type" in entry &&
      entry.type === "message" &&
      "id" in entry &&
      typeof entry.id === "string" &&
      JSON.stringify(entry).includes("First question.")
        ? [entry.id]
        : []
    )[0];
    if (firstId === undefined) throw new Error("no entry holds the first question");
    await session.command({ type: "navigate_tree", entryId: firstId, summarize: false });
    await session.prompt("Fifth question.");
    const moved = session.stepOf(5);
    expect(moved.after).toHaveLength(1);
    expect(moved.turns.map(isReminder)).toEqual([false]);
    expect(conversationOf((moved.turns[0] as Turn).request)).not.toContain("Second question.");

    session.state.asOf = at(24 * HOUR);
    await session.prompt("Sixth question.");
    expect(session.stepOf(6).between).toHaveLength(2);
    expect(session.stepOf(6).after).toEqual([]);
    expect(reminderOf(session.stepOf(6).turns)).toContain("2d 1h · question");

    await session.end();
    expect([
      ...new Set((await stamps(session.sessions)).map(({ data }) => JSON.stringify(data))),
    ]).toEqual([
      JSON.stringify({ session_id: id, prompted: { [ASK_ID]: T } }),
      JSON.stringify({ session_id: id, prompted: { [ASK_ID]: at(24 * HOUR) } }),
    ]);
  }
);

test.skipIf(skipped)(
  "(b) the run-end self-check lists each open ask with its formatted age",
  async () => {
    const session = await staleSession(binary(), { arm: true });
    session.state.asOf = new Date(OPENED_MS + (2 * HOUR + 15 * 60) * 1000).toISOString();
    await session.prompt("First question.");
    const check = await until("the run-end self-check side turn", () => session.selfChecks[0]);
    await session.end();

    const step = session.stepOf(1);
    expect(step.turns.map(isReminder)).toEqual([false]);
    expect(step.before).toHaveLength(1);
    expect(step.after).toHaveLength(1);
    expect(newestMessage(check.body)).toContain(`- 2h 15m · ${QUESTION}`);
  }
);

test.skipIf(skipped)(
  "(c) a mandatory stop (successful yield), whose reply ends on a tool call, makes no stop read and does not stamp cooldown",
  async () => {
    const yieldTool = `import { appendFileSync } from "node:fs";
export default function yieldTool(pi) {
  pi.registerTool({
    name: "yield",
    label: "yield",
    description: "End the run with a terminal yield",
    parameters: pi.zod.object({}),
    execute: async () => ({ content: [{ type: "text", text: "Yielded." }] }),
  });
  pi.on("session_stop", () => {
    appendFileSync(process.env.STALE_ASKS_STOP_PASSES, "pass\\n");
  });
}
`;
    const stopPasses = path.join(makeDirectory("passes"), "stop-passes");
    await writeFile(stopPasses, "");
    const session = await staleSession(binary(), {
      extension: yieldTool,
      env: { STALE_ASKS_STOP_PASSES: stopPasses },
      reply: (step, turn) =>
        step === 1 && turn === 0 ? [{ type: "tool_use", name: "yield", input: {} }] : undefined,
    });
    const id = String((await session.command({ type: "get_state" })).sessionId);
    session.state.asOf = T;

    await session.prompt("Yield now.");
    const yielded = session.stepOf(1);
    const passes = (await readFile(stopPasses, "utf8")).split("\n").filter(Boolean).length;
    expect([0, 1]).toContain(passes);
    if (onActions) expect(passes).toBe(1);
    expect(yielded.after).toEqual([]);
    expect(yielded.turns.map(isReminder)).toEqual([false]);
    expect(await stamps(session.sessions)).toEqual([]);

    await session.prompt("Settle now.");
    const settledStep = session.stepOf(2);
    expect(settledStep.between).toHaveLength(2);
    expect(settledStep.after).toEqual([]);
    expect(reminderOf(settledStep.turns)).toContain(`1d 1h · question`);

    await session.end();
    expect((await stamps(session.sessions)).map(({ data }) => data)).toEqual([
      { session_id: id, prompted: { [ASK_ID]: T } },
    ]);
  }
);

test.skipIf(skipped)(
  "(d) /fork mints a new session id and inherits none of the parent's cooldown",
  async () => {
    const session = await staleSession(binary());
    const parentId = String((await session.command({ type: "get_state" })).sessionId);

    session.state.asOf = T;
    await session.prompt("Parent turn.");
    expect(reminderOf(session.stepOf(1).turns)).toContain("1d 1h · question");

    const forked = await session.command({ type: "fork" });
    expect(forked.cancelled).toBe(false);
    const childId = String((await session.command({ type: "get_state" })).sessionId);
    expect(childId).not.toBe(parentId);

    session.state.asOf = at(HOUR);
    await session.prompt("Forked turn.");
    const child = session.stepOf(2);
    expect(child.between).toHaveLength(2);
    expect(child.after).toEqual([]);
    expect(reminderOf(child.turns)).toContain("1d 2h · question");

    await session.end();
    const recorded = await stamps(session.sessions);
    expect(recorded.map(({ data }) => data)).toContainEqual({
      session_id: parentId,
      prompted: { [ASK_ID]: T },
    });
    expect(recorded.map(({ data }) => data)).toContainEqual({
      session_id: childId,
      prompted: { [ASK_ID]: at(HOUR) },
    });
  }
);

test.skipIf(skipped)(
  "(e) two loaded copies make one stop read, one continuation and one stamp",
  async () => {
    const session = await staleSession(binary(), { twoCopies: true });
    const id = String((await session.command({ type: "get_state" })).sessionId);

    session.state.asOf = T;
    await session.prompt("First question.");
    const first = session.stepOf(1);
    expect(first.before).toHaveLength(2);
    expect(first.between).toHaveLength(3);
    expect(first.after).toEqual([]);
    const reminder = reminderOf(first.turns);
    expect(reminder.split(REMINDER_HEAD)).toHaveLength(2);

    session.state.asOf = at(HOUR);
    await session.prompt("Second question.");
    const second = session.stepOf(2);
    expect(second.before).toHaveLength(2);
    expect(second.after).toHaveLength(1);
    expect(second.turns.map(isReminder)).toEqual([false]);

    await session.end();
    expect((await stamps(session.sessions)).map(({ data }) => data)).toEqual([
      { session_id: id, prompted: { [ASK_ID]: T } },
    ]);
  }
);

test.skipIf(skipped)(
  "(f) a session that answered ready_for_update makes no stop read or continuation until its next run",
  async () => {
    const updateAnsweredModule = path.resolve(
      import.meta.dir,
      "../../pi-shared/src/update-answered.ts"
    );
    const marker = `import { markUpdateAnswered } from ${JSON.stringify(updateAnsweredModule)};
export default function updateMarker(pi) {
  pi.registerTool({
    name: "mark_update",
    label: "mark_update",
    description: "Record that this session answered ready_for_update",
    parameters: pi.zod.object({}),
    execute: async (_id, _params, _signal, _onUpdate, context) => {
      markUpdateAnswered(context.sessionManager.getSessionId());
      return { content: [{ type: "text", text: "Marked." }] };
    },
  });
}
`;
    const session = await staleSession(binary(), {
      extension: marker,
      reply: (step, turn) =>
        step === 1 && turn === 0
          ? [{ type: "tool_use", name: "mark_update", input: {} }]
          : undefined,
    });
    session.state.asOf = T;

    await session.prompt("Ready for update.");
    const marked = session.stepOf(1);
    expect(marked.turns.map(isReminder)).toEqual([false, false]);
    expect(marked.after).toEqual([]);

    await session.prompt("Next turn.");
    const next = session.stepOf(2);
    expect(next.between).toHaveLength(2);
    expect(next.after).toEqual([]);
    expect(reminderOf(next.turns)).toContain("1d 1h · question");

    await session.end();
  }
);

test.skipIf(skipped)(
  "(g) a hanging or 503 Dispatch never blocks turn end and leaves the ledger intact",
  async () => {
    const session = await staleSession(binary());
    const id = String((await session.command({ type: "get_state" })).sessionId);

    session.state.asOf = T;
    await session.prompt("First question.");
    expect(reminderOf(session.stepOf(1).turns)).toContain("1d 1h · question");

    session.state.asOf = at(HOUR);
    session.state.stopAnswer = "hold";
    await session.prompt("Second question.");
    const hung = session.stepOf(2);
    expect(hung.turns.map(isReminder)).toEqual([false]);
    expect(hung.after).toHaveLength(1);
    expect(hung.after[0]?.aborted).toBe(true);

    session.state.asOf = at(2 * HOUR);
    session.state.stopAnswer = "unavailable";
    await session.prompt("Third question.");
    const refused = session.stepOf(3);
    expect(refused.turns.map(isReminder)).toEqual([false]);
    expect(refused.after).toHaveLength(1);

    session.state.asOf = at(24 * HOUR - 1);
    session.state.stopAnswer = "snapshot";
    await session.prompt("Fourth question.");
    expect(session.stepOf(4).turns.map(isReminder)).toEqual([false]);

    session.state.asOf = at(24 * HOUR);
    await session.prompt("Fifth question.");
    expect(reminderOf(session.stepOf(5).turns)).toContain("2d 1h · question");

    await session.end();
    expect((await stamps(session.sessions)).map(({ data }) => data)).toEqual([
      { session_id: id, prompted: { [ASK_ID]: T } },
      { session_id: id, prompted: { [ASK_ID]: at(24 * HOUR) } },
    ]);
  }
);

test.skipIf(skipped)(
  "(h) ENVOY_STALE_ASK_HOURS=0 makes no stop read and never continues",
  async () => {
    const session = await staleSession(binary(), { env: { ENVOY_STALE_ASK_HOURS: "0" } });
    session.state.asOf = T;
    await session.prompt("First question.");
    await session.end();

    const step = session.stepOf(1);
    expect(step.turns.map(isReminder)).toEqual([false]);
    expect(step.after).toEqual([]);
    expect(await stamps(session.sessions)).toEqual([]);
  }
);

test.skipIf(skipped)(
  "(i) a run with no UI (`omp -p`) makes no open-asks read and never continues",
  async () => {
    const { home, workspace, sessions } = await ompRoot(binary(), "stale-asks-print-", cleanup);
    const stand = standIn(workspace, {});
    stand.state.asOf = T;
    stand.state.step = 1;
    await writeStandinProfile(home, stand.base);
    const child = Bun.spawn(
      [
        binary(),
        "-p",
        "First question.",
        "--no-extensions",
        "-e",
        path.join(import.meta.dir, "envoy.ts"),
        "--no-skills",
        "--no-rules",
        "--no-lsp",
        "--no-title",
        "--session-dir",
        sessions,
        "--cwd",
        workspace,
      ],
      {
        cwd: workspace,
        env: {
          ...bunCacheOff,
          HOME: home,
          PATH: "/usr/local/bin:/usr/bin:/bin",
          TOKIO_WORKER_THREADS: "4",
          RAYON_NUM_THREADS: "4",
          PI_WALK_WORKERS: "4",
          UV_THREADPOOL_SIZE: "4",
          ENVOY_URL: stand.base,
          DISPATCH_URL: stand.base,
          DISPATCH_TOKEN,
        },
        stdin: "ignore",
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    cleanup.push(async () => {
      child.kill("SIGKILL");
      await child.exited;
    });
    const [exit, stderr] = await settled(
      "omp -p to exit",
      Promise.all([child.exited, new Response(child.stderr).text()])
    );
    expect({ exit, stderr }).toMatchObject({ exit: 0 });
    expect(stand.reads).toEqual([]);
    expect(stand.turns.map(isReminder)).toEqual([false]);
  }
);

test.skipIf(skipped)(
  "(j) switching to a new session while A's stop read is held leaks neither prompt nor stamp into B",
  async () => {
    const session = await staleSession(binary());
    const idA = String((await session.command({ type: "get_state" })).sessionId);
    session.state.owner = idA;
    session.state.asOf = T;
    session.state.stopAnswer = "hold";

    session.sendPrompt("Question in A.");
    const heldRead = await settled("A's stop read to reach the stand-in", session.held());
    expect(heldRead.session).toBe(idA);

    const switched = await session.command({ type: "new_session" });
    expect(switched.cancelled).toBe(false);
    session.releaseHold();
    const idB = String((await session.command({ type: "get_state" })).sessionId);
    expect(idB).not.toBe(idA);

    session.state.stopAnswer = "snapshot";
    await session.prompt("Question in B.");
    await session.end();

    const stepB = session.stepOf(2);
    expect(stepB.turns.map(isReminder)).toEqual([false]);
    expect(conversationOf((stepB.turns[0] as Turn).request)).not.toContain(REMINDER_HEAD);
    expect(await stamps(session.sessions)).toEqual([]);
  }
);
