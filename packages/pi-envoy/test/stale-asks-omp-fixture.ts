// Real host and Dispatch stand-in shared by the stale-ask tests.
import { afterEach, expect } from "bun:test";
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
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled } from "@legion/test-fixtures/wait";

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
export const onActions = process.env.GITHUB_ACTIONS === "true";
export const skipped = omp === undefined && !onActions;
export const binary = (): string => {
  if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
  return omp;
};

/** The Dispatch token the session is handed. */
export const DISPATCH_TOKEN = fixtureSecret("dsp");

export const HOUR = 3_600;
/** The moment of the first reminder, as the stand-in's own clock. */
export const T = "2026-12-01T12:00:00.000Z";
const T_MS = Date.parse(T);
/** When the session's one ask was opened: 25 hours before T. */
export const OPENED_MS = T_MS - 25 * HOUR * 1000;
export const ASK_ID = "00000000-0000-4000-8000-0000000000a1";
export const QUESTION = "Which window should the deploy use?";

// What the extension writes, as literals of this file rather than imports, so the file fails on
// the bytes a request and a transcript carry.

/** The reminder's first sentence (`headerText`, packages/envoy-client/src/stale-asks.ts). */
export const REMINDER_HEAD =
  "Before you end this turn, check the old asks you have open in Dispatch.";
/** The transcript entry a reminder the host took leaves. */
const STAMP_ENTRY = "envoy-stale-asks-prompted";

/** `T` moved by `seconds`, as an ISO time. */
export function at(seconds: number): string {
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
export interface Turn {
  readonly index: number;
  readonly step: number;
  readonly request: Request;
}

/** What the stop read answers: the snapshot, a 503, or nothing until the client gives it up or
 *  the row lets it go (`releaseHold`), then the snapshot. */
type StopAnswer = "snapshot" | "unavailable" | "hold";

/** Each stale-ask test file tears down only its own row's processes and stand-in. */
export function createStaleAskFixture() {
  const cleanup: Cleanup = [];
  afterEach(async () => {
    for (const step of cleanup.splice(0).reverse()) await step();
  });
  return {
    cleanup,
    staleSession: (ompBinary: string, options?: Parameters<typeof staleSession>[2]) =>
      staleSession(cleanup, ompBinary, options),
    standIn: (workspace: string, options: Parameters<typeof standIn>[2]) =>
      standIn(cleanup, workspace, options),
  };
}

/**
 * The stand-in: the gateway, which answers each turn `reply(step, turn)` or `Answer N.` and the
 * self-check PROCEEDING; Dispatch's open-asks route, beside no answers route; and the Envoy
 * listener. `arm` answers the arming read, so a prompt arms the run-end self-check.
 */
function standIn(
  cleanup: Cleanup,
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
export async function stamps(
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
export function conversationOf(request: Request): string {
  return JSON.stringify(ownMessages(request.body));
}

/**
 * One session of the Envoy extension from this checkout over `omp --mode rpc`, Dispatch and Envoy
 * on the stand-in, and `extension` beside it when given: its source, written into the case's root.
 * With `twoCopies`, the extension loads twice, the second time through a hard link beside it,
 * which omp and Bun both take for another file.
 */
async function staleSession(
  cleanup: Cleanup,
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
  const stand = standIn(cleanup, workspace, options);
  await writeStandinProfile(home, stand.base);
  const extensionDir = path.join(import.meta.dir, "..", "extensions");
  const envoy = path.join(extensionDir, "envoy.ts");
  const extensions = [envoy];
  if (options.twoCopies === true) {
    const copy = path.join(extensionDir, `.envoy-copy-${process.pid}-${Date.now()}.ts`);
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
export function isReminder(turn: Turn): boolean {
  return newestMessage(turn.request.body).includes(REMINDER_HEAD);
}

/** The reminder `turns` continued with, as the request carries it: exactly one of them, the last. */
export function reminderOf(turns: readonly Turn[]): string {
  expect(turns.map(isReminder)).toEqual([false, true]);
  return newestMessage((turns[1] as Turn).request.body);
}
