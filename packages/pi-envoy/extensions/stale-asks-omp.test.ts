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

// The turn-end stale-ask check (src/stale-asks-stop.ts) on the real Oh My Pi: only the real binary
// shows when it runs a `session_stop` pass, what it hands every handler, how it turns the answer
// into a hidden turn of the same run, when it drops that answer, what `stop_hook_active` reads on
// the continuation's own stop, and what a resume, a move along the session tree and a `/fork` do
// to the session file the cooldown is read from. One stand-in is the model gateway, the Envoy
// listener and Dispatch, whose `/api/v1/asks/open` answers one ask at a time the row sets: the
// snapshot's `as_of` and the ask's age are the stand-in's own, so T, T+24h-1s and T+24h are values
// of the row, never a reading of a clock. A read is told apart by when it comes: the run-end
// self-check's carries `since`; one before the step's first turn is the prompt's arming read,
// which the stand-in answers 503 unless the row arms the self-check, so no side turn runs; any
// other is the stop's. A continuation is a turn whose newest message is the reminder.
// LEGION_TEST_OMP names the binary, as in session-answers-omp.test.ts. A run without one skips,
// except on GitHub Actions.
const omp = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";
const skipped = omp === undefined && !onActions;
const binary = (): string => {
  if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
  return omp;
};

/** The Dispatch token the session is handed. */
const DISPATCH_TOKEN = fixtureSecret("dsp");

const HOUR = 3_600;
/** The moment of the first reminder, as the stand-in's own clock. */
const T = "2026-12-01T12:00:00.000Z";
const T_MS = Date.parse(T);
/** When the session's one ask was opened: 25 hours before T. */
const OPENED_MS = T_MS - 25 * HOUR * 1000;
const ASK_ID = "00000000-0000-4000-8000-0000000000a1";
const QUESTION = "Which window should the deploy use?";

// What the extension writes, as literals of this file rather than imports, so the file fails on
// the bytes a request and a transcript carry.

/** The reminder's first sentence (`headerText`, packages/envoy-client/src/stale-asks.ts). */
const REMINDER_HEAD = "Before you end this turn, check the old asks you have open in Dispatch.";
/** The transcript entry a reminder the host took leaves. */
const STAMP_ENTRY = "envoy-stale-asks-prompted";

/** `T` moved by `seconds`, as an ISO time. */
function at(seconds: number): string {
  return new Date(T_MS + seconds * 1000).toISOString();
}

/** Dispatch's open asks for `session` at `asOf`: the one ask, as old as `asOf` makes it, or none. */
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

/** One open-asks read the stand-in served: its place among every request, the prompt it came
 *  under (`step`, from 1), the session it was made as, what it was, and whether the client gave
 *  it up before an answer. */
interface Read {
  readonly index: number;
  readonly step: number;
  readonly session: string;
  readonly kind: "arming" | "stop" | "self-check";
  aborted: boolean;
}

/** One turn of the conversation the stand-in answered, and the prompt it came under. */
interface Turn {
  readonly index: number;
  readonly step: number;
  readonly request: Request;
}

/** What the stop read answers: the snapshot, a 503, or nothing until the client gives it up or
 *  the row lets it go (`releaseHold`), then the snapshot. */
type StopAnswer = "snapshot" | "unavailable" | "hold";

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, 266_000);

/** A directory of a row's own, outside the case's root, for what the row hands omp before omp
 *  starts: row (c)'s count of stop passes. */
const makeDirectory = temporaryDirectories("stale-asks-omp");

/**
 * The stand-in: the gateway, which answers each turn `reply(step, turn)` or `Answer N.` and the
 * self-check PROCEEDING; Dispatch's open-asks route, beside no answers route; and the Envoy
 * listener. `arm` answers the arming read, so a prompt arms the run-end self-check.
 */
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
    /** Turns served under the current step. */
    turnsInStep: 0,
    /** The `as_of` the open-asks route answers at, or undefined for no ask. */
    asOf: undefined as string | undefined,
    stopAnswer: "snapshot" as StopAnswer,
    /** The one session whose reads list the ask; every session's when undefined. */
    owner: undefined as string | undefined,
  };
  let held = Promise.withResolvers<Read>();
  let letGo = Promise.withResolvers<void>();
  cleanup.push(async () => letGo.resolve());
  let answered = 0;
  const { requests, base } = serveStandin(cleanup, async (url, body, request) => {
    // The harness records each request just before it hands it here.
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
    // A Dispatch with no answers route, as a build older than the route answers (routes/router.go's
    // fallback): the session reads it once, carries no line, and reads it no more for 5 minutes
    // (`readSessionAnswers`). Served, the route was read before every model request, and a read
    // that missed its 800 ms put the answers failure line after the reminder, where `isReminder`
    // looks (the pr-10206 merge group's run 50347992983, row (c)).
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
    // The Envoy listener: registration and any read answer with an interest, and a registration
    // the consumer the listener gave the session (`deliveryFor`).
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
    /** Resolves with the next stop read the stand-in holds. */
    held: () => held.promise,
    /** Answers every held stop read with the snapshot, and holds the next one anew. */
    releaseHold: () => {
      letGo.resolve();
      letGo = Promise.withResolvers<void>();
      held = Promise.withResolvers<Read>();
    },
  };
}

/** The data of every stamp entry in the transcripts under `sessions`, with the file it is in. */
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

/** The text of every message of a request, as JSON: what a check for the reminder anywhere in a
 *  conversation reads. */
function conversationOf(request: Request): string {
  return JSON.stringify(ownMessages(request.body));
}

/**
 * One session of the Envoy extension from this checkout over `omp --mode rpc`, Dispatch and Envoy
 * on the stand-in, and `extension` beside it when given: its source, written into the case's root.
 * With `twoCopies`, the extension loads twice, the second time through a hard link beside it,
 * which omp and Bun both take for another file.
 */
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
  // A run has settled at its terminal agent_end once it served a turn: an earlier run's late end
  // settles no later prompt.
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
  /** Sends `message` as the next step's prompt without waiting for its run to settle. */
  const sendPrompt = (message: string): void => {
    stand.state.step += 1;
    stand.state.turnsInStep = 0;
    runEnded = Promise.withResolvers<void>();
    rpc.send({ type: "prompt", message });
  };
  /** Sends `message` as the next step's prompt; resolves once its run has settled. */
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
    /** Sends one RPC command and resolves with its answer's `data`; a refusal throws. */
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
    /** Ends omp and starts it again over the newest session (`--resume`). */
    restart: async () => {
      await rpc.end();
      rpc = start(["--resume", await resumeId(sessions)]);
    },
    end: () => rpc.end(),
    /** The turns of `step` and its non-`since` open-asks reads, split by where they fell:
     *  before the first turn (`before`: `before_agent_start`), between the first turn and the
     *  last (`between`: the stop read and the continuation's `before_agent_start`, when the run
     *  continued), and after the last turn (`after`: the final stop pass's reads). */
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

/** Whether `turn` is a continuation the reminder started: its newest message is the reminder. */
function isReminder(turn: Turn): boolean {
  return newestMessage(turn.request.body).includes(REMINDER_HEAD);
}

/** The reminder `turns` continued with, as the request carries it: exactly one of them, the last. */
function reminderOf(turns: readonly Turn[]): string {
  expect(turns.map(isReminder)).toEqual([false, true]);
  return newestMessage((turns[1] as Turn).request.body);
}

test.skipIf(skipped)(
  "(a) a 25-hour ask continues the turn once with its age, stays quiet a span less a second, through a resume and a move along the tree, and is named again a full span later",
  async () => {
    const session = await staleSession(binary());
    const id = String((await session.command({ type: "get_state" })).sessionId);

    // A second short of 24 hours old: the stop reads, and nothing continues.
    session.state.asOf = at(-HOUR - 1);
    await session.prompt("First question.");
    const young = session.stepOf(1);
    expect(young.after.map((read) => read.session)).toEqual([id]);
    expect(young.turns.map(isReminder)).toEqual([false]);

    // T, 25 hours old: one continuation of the same run, naming the ask's age and id. Between
    // the two turns fall the one stop read and the continuation's own `before_agent_start` read;
    // after the continuation turn, `stop_hook_active` is true, so zero reads follow.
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

    // T+24h-1s: quiet.
    session.state.asOf = at(24 * HOUR - 1);
    await session.prompt("Third question.");
    expect(session.stepOf(3).after).toHaveLength(1);
    expect(session.stepOf(3).turns.map(isReminder)).toEqual([false]);

    // A new process over the same session (`--resume`) reads the stamp off the session file.
    await session.restart();
    await session.prompt("Fourth question.");
    expect(session.stepOf(4).after).toHaveLength(1);
    expect(session.stepOf(4).turns.map(isReminder)).toEqual([false]);

    // A move along the tree to before the first question: the stamp stays on the branch left
    // behind, which the next turn's conversation no longer holds, and still holds.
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

    // T+24h, 49 hours old: named again, and its continuation's own stop makes no read.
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
    // 2h 15m old: below the stale threshold, so no stop continuation runs, and the self-check
    // lists the ask with `2h 15m`.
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
    // A stand-in `yield` tool: a non-error result from a tool named `yield` routes the run's end
    // to `successful-yield`, where the host runs every `session_stop` handler and drops every
    // continuation. Beside it, a `session_stop` handler that answers nothing and appends one line
    // to the file `STALE_ASKS_STOP_PASSES` names: run with every other handler there, it counts
    // the passes the host ran.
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

    // Step 1 yields. The yield's last assistant message ends on a tool call (`toolUse`), so each
    // pass the host runs on `successful-yield` ends before any stop read: no second turn runs and
    // no stamp is written. The pinned Oh My Pi (from 18.18.6-sami.20261128-225428 on, which CI
    // installs) runs the pass once, so on CI the row proves the pass ran and the check skipped
    // it; the pod's older binary runs no pass on a yield.
    await session.prompt("Yield now.");
    const yielded = session.stepOf(1);
    const passes = (await readFile(stopPasses, "utf8")).split("\n").filter(Boolean).length;
    expect([0, 1]).toContain(passes);
    if (onActions) expect(passes).toBe(1);
    expect(yielded.after).toEqual([]);
    expect(yielded.turns.map(isReminder)).toEqual([false]);
    expect(await stamps(session.sessions)).toEqual([]);

    // Step 2 settles normally: the ask was not stamped, so this turn continues with it.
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

    // Parent stamps the ask at T.
    session.state.asOf = T;
    await session.prompt("Parent turn.");
    expect(reminderOf(session.stepOf(1).turns)).toContain("1d 1h · question");

    // Fork carries the parent's transcript into a fresh session id; one hour later, well inside
    // the parent's 24h cooldown, the fork prompts under its own id.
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

    // Step 1: both copies run `before_agent_start` (2 reads before turn 1, 2 before the
    // continuation), while `session_stop` runs once (1 read between turn 1 and turn 2, for 3 in
    // all; a second unguarded copy would make 4 and double the prompt text).
    session.state.asOf = T;
    await session.prompt("First question.");
    const first = session.stepOf(1);
    expect(first.before).toHaveLength(2);
    expect(first.between).toHaveLength(3);
    expect(first.after).toEqual([]);
    const reminder = reminderOf(first.turns);
    expect(reminder.split(REMINDER_HEAD)).toHaveLength(2);

    // Step 2: both copies still run `before_agent_start` (2 reads), while `session_stop` makes
    // one read and stays quiet.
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
    // Stands in for pi-legion's `legion` tool calling `markUpdateAnswered` on `ready_for_update`.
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

    // Step 1 marks the session during the turn: its stop makes zero reads and no continuation.
    await session.prompt("Ready for update.");
    const marked = session.stepOf(1);
    expect(marked.turns.map(isReminder)).toEqual([false, false]);
    expect(marked.after).toEqual([]);

    // Step 2's `agent_start` clears the mark, so its stop reads and continues once.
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

    // Stamp at T.
    session.state.asOf = T;
    await session.prompt("First question.");
    expect(reminderOf(session.stepOf(1).turns)).toContain("1d 1h · question");

    // Hanging Dispatch: the client gives up at its 3 s bound and the turn settles.
    session.state.asOf = at(HOUR);
    session.state.stopAnswer = "hold";
    await session.prompt("Second question.");
    const hung = session.stepOf(2);
    expect(hung.turns.map(isReminder)).toEqual([false]);
    expect(hung.after).toHaveLength(1);
    expect(hung.after[0]?.aborted).toBe(true);

    // 503 Dispatch: same, turn settles with no continuation.
    session.state.asOf = at(2 * HOUR);
    session.state.stopAnswer = "unavailable";
    await session.prompt("Third question.");
    const refused = session.stepOf(3);
    expect(refused.turns.map(isReminder)).toEqual([false]);
    expect(refused.after).toHaveLength(1);

    // Healthy again at T+24h-1s: the stamp from T still holds.
    session.state.asOf = at(24 * HOUR - 1);
    session.state.stopAnswer = "snapshot";
    await session.prompt("Fourth question.");
    expect(session.stepOf(4).turns.map(isReminder)).toEqual([false]);

    // At T+24h: due again.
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

    // Switch to a fresh session B while A's read is still open, then release A's read.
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
