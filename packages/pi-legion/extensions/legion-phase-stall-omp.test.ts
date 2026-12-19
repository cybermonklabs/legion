import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { readFile, symlink, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { roleTopic } from "@legion/contracts";
import {
  LEGION_PHASES,
  LegionActivityRequest,
  type LegionOwed,
  type LegionPhase,
} from "@legion/contracts/legion-api";
import { OWED_READ_BOUND_MS } from "@legion/pi-shared/phase-reminder";
import { PHASE_STALL_ENTRY } from "@legion/pi-shared/phase-stall";
import {
  type Block,
  type Cleanup,
  call,
  deleteRelayCapturingStreams,
  type LegionPane,
  type LegionPaneOptions,
  type LegionPaneProgress,
  type OmpNatsRun,
  ompNatsGuard,
  type PaneStep,
  type RelayConnection,
  type Reply,
  type Request,
  roleLaneEnvelope,
  runLegionPane,
  sendRelayFrame,
  type ToolResult,
  type TranscriptRecord,
} from "@legion/pi-shared/test/omp-harness";
import { observeAction } from "@legion/test-fixtures/action-observation";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { namesMissing } from "@legion/test-fixtures/names-whole";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  TIMER_RECORD_FILE,
  TIMER_RECORD_ROOTS,
  type TimerStep,
} from "@legion/test-fixtures/timer-record";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary, jjBinary, runTool } from "@legion/test-fixtures/version-control-tools";
import { settled } from "@legion/test-fixtures/wait";
import { connect, headers, StringCodec } from "nats";
import { ACTIVITY_ROUTE, wakeReportsAfter } from "../test/activity-wakes";

// The phase-stall follow-up on the real Oh My Pi (src/phase-stall.ts): only the real binary
// shows when the host fires `session_stop`, how it turns the returned follow-up into the next turn,
// what the model is sent, and that the transcript keeps the state a resumed worker restores.
// LEGION_TEST_OMP names the binary: the fork pin in the repository's .omp-pin, which ci.yaml's
// test-x86_64 leg installs; on the devbox, `mise where <pin>`/bin/omp. LEGION_TEST_NATS_URL
// names the NATS server each pane runs against: a session's only inbound is the consumer the
// listener builds for it, relayed on its own relay subject, so a pane with no NATS server
// registers nothing and claims nothing (INFRA-771). A run without both skips, except on GitHub
// Actions, where a skip would hide the only run of the check on the host that ships it
// (`ompNatsGuard`).
// It is also the only check that the run-end nudge's hidden self-check starts no run: the nudge
// treats any `agent_start` after a settle as a newer run and withholds its steer, so a host that
// counted the side turn as a run would silence the nudge with every unit test still green.
// The WAITING self-check case below fails if that ever changes.
const { skip, setup } = ompNatsGuard();

/** The phase-worker pane the phase-stall cases run, with what its stand-in daemon recorded and
 * its transcript's phase-stall entries. */
interface StallPane extends Omit<LegionPane, "resume"> {
  /** The body of each `POST /legion/v1/handoff/complete` the pane made, in order. */
  readonly completions: () => unknown[];
  /** The body of each `POST /v1/messages/publish` the pane made, in order: the architect notice
   * a run of unanswered reminders earns, and every retry of one the listener refused. */
  readonly publishes: () => Record<string, unknown>[];
  /** The persisted transcript's phase-stall entries, in order. */
  readonly phaseEntries: () => Promise<unknown[]>;
  /** The same entries with the moment the host stamped each, on the pane's own clock. */
  readonly phaseRecords: () => Promise<TranscriptRecord[]>;
  /** The commit `legion/STALL-2@origin` names in the pane's workspace: the pushed tip its
   * `handoff_complete` reports beside the record. */
  readonly pushedTip: string;
  /** Each answer the stand-in's owed route gave from its record (`owedOf`), in order. An answer a
   * case gives through its own `answer` is not among them. */
  readonly owedAnswers: () => LegionOwed[];
  /** How many times the pane read STALL-2's record (`GET /legion/v1/issues/STALL-2/record`). */
  readonly recordReads: () => number;
  /** What each open-ask read the pane made was for, in the order it made them
   *  (`askReadKinds`). */
  readonly askReads: () => AskReadKind[];
  /** `LegionPane.resume`, with this file's steps (`StallStep`) among the prompts. */
  readonly resume: (
    replies: readonly Reply[],
    prompt: string | readonly (string | StallStep)[]
  ) => Promise<void>;
}

/** Every daemon route the pane called, in order, the activity heartbeat left out. */
function daemonRoutes(pane: Pick<LegionPane, "requests">): string[] {
  return pane.requests
    .map((request) => request.path)
    .filter((requested) => requested.startsWith("/legion/") && requested !== ACTIVITY_ROUTE);
}

/** How many requests the pane has made to `route` so far: what a case's `settledWhen` reads. */
function calls(pane: LegionPaneProgress, route: string): number {
  return pane.requests.filter((request) => request.path === route).length;
}

const COMPLETE_ROUTE = "/legion/v1/handoff/complete";
/** What the reminder asks before it is sent: what the claim owes now. */
const OWED_ROUTE = "/legion/v1/claims/owed";
const ASKS_ROUTE = "/api/v1/asks/open";

/**
 * What one open-ask read (`ASKS_ROUTE`) of a pane given one prompt was for, told apart by its
 * `since` query and by whether a turn of the conversation came before it:
 * - `arming`: the read a typed prompt's `before_agent_start` makes to arm the run-end ask check's
 *   period (`armAskAwarenessForPersonInput` in packages/pi-envoy/extensions/envoy.ts), with no
 *   `since`, before the run's first Messages request;
 * - `turn-end`: the turn-end stale-ask check's read at a settled turn's `session_stop`
 *   (packages/pi-envoy/src/stale-asks-stop.ts), with no `since`, after that turn's Messages
 *   request;
 * - `self-check`: the run-end self-check's read (`checkAtSettle` in envoy.ts), whose `since` is
 *   the period's baseline, right before the hidden side turn.
 */
type AskReadKind = "arming" | "turn-end" | "self-check";

/**
 * The kind of each open-ask read among `requests`, in order. The harness records a request's path
 * and body, so the query of each read is the stand-in's record of it (`queries`), kept in the
 * order the reads arrived, which is the order `requests` holds them in. `turns` are the requests
 * that were turns of the conversation (`LegionPane.turns`).
 */
function askReadKinds(
  requests: readonly Request[],
  turns: readonly Request[],
  queries: readonly URLSearchParams[]
): AskReadKind[] {
  const conversation = new Set(turns);
  let turnsBefore = 0;
  const kinds: AskReadKind[] = [];
  for (const request of requests) {
    if (conversation.has(request)) turnsBefore += 1;
    if (request.path !== ASKS_ROUTE) continue;
    const query = queries[kinds.length];
    if (query === undefined) {
      throw new Error(`the stand-in kept no query of open-ask read ${kinds.length + 1}`);
    }
    if (query.has("since")) kinds.push("self-check");
    else kinds.push(turnsBefore === 0 ? "arming" : "turn-end");
  }
  return kinds;
}

/**
 * The reminder count each phase-stall entry recorded, with a repeat of the value before it
 * dropped: what is left is the count's own climb, one step per reminder the host put in front of
 * the worker. The repeats are the writes that carry no count of their own — the architect notice
 * minting its key and then marking itself sent — and the closing entry, which follows a
 * `message_end` that already put the count back to zero, in whichever order the host delivers
 * the two.
 */
function stallCounts(entries: readonly unknown[]): number[] {
  const counts = entries.map((entry) =>
    typeof entry === "object" && entry !== null && "count" in entry
      ? Number(entry.count)
      : Number.NaN
  );
  return counts.filter((count, index) => index === 0 || count !== counts[index - 1]);
}

/** One field of a phase-stall entry's data (`PhaseStallEntry`), or undefined where it has none. */
function entryField(data: unknown, field: "state" | "count"): unknown {
  return typeof data === "object" && data !== null && field in data
    ? (data as Record<string, unknown>)[field]
    : undefined;
}

/** The live wakes of `wakeReportsAfter`: a report that names no live wake is left out. */
function wakesAfter(pane: LegionPaneProgress, turn: number): number[] {
  return wakeReportsAfter(pane, turn).filter((wake): wake is number => wake !== null);
}

/** Whether, after the pane's `turn`th turn's model request, one activity report named a live wake
 *  and a later one named none: the timer of that wake fired, its check decided not to remind, and
 *  it cleared the wake and reported that it had (`armReminder` and `wakeChanged` in pi-shared's
 *  phase-reminder.ts), which leaves the session no timer that could remind it. */
function wakeClearedAfter(pane: LegionPaneProgress, turn: number): boolean {
  const reports = wakeReportsAfter(pane, turn);
  const armed = reports.findIndex((wake) => wake !== null);
  return armed >= 0 && reports.slice(armed + 1).includes(null);
}

/** Whether the pane's newest turn left no reminder wake: the last activity report after that
 *  turn's model request names none. A settle whose owed check answered that nothing is owed arms
 *  no timer and reports that; one that armed a wait, a WAITING line's, reports the wake, and its
 *  timer, once its check decides not to remind, clears it and reports that (`armReminder` and
 *  `wakeChanged` in pi-shared's phase-reminder.ts). Either way no timer of the reminder is left
 *  to remind the session. */
function noWakeAfterNewestTurn(pane: LegionPaneProgress): boolean {
  return wakeReportsAfter(pane, pane.turns().length).at(-1) === null;
}

/**
 * The settle of each step of a row whose steps end with nothing owed, or with nothing read
 * (`LegionPaneOptions.settledWhen`): the harness's own fact, the host ending a run after the
 * newest turn the gateway took, and the pane's report that no reminder wake is left after that
 * turn (`noWakeAfterNewestTurn`). That report is the session's own word that nothing of the
 * reminder follows: the reminder starts a turn only from a timer it armed or from a settle's
 * continuation, the settle has run, and no timer of it is left.
 */
const SETTLED_WITH_NO_WAKE: NonNullable<LegionPaneOptions["settledWhen"]> = {
  what: "the newest turn's settle, and an activity report after that turn that names no reminder wake",
  done: noWakeAfterNewestTurn,
};

/** The listener's answer to a publish it accepted: an envelope, which the client parses before
 * it answers its caller (`EnvelopeSchema`, packages/contracts/src/envelope.ts). */
function published(body: Record<string, unknown>): Response {
  const key = String(body.idempotency_key ?? "");
  return Response.json({
    event_id: `evt-${key}`,
    source: "agent",
    source_event_id: key,
    topic: String(body.topic ?? ""),
    dedupe_key: `publish.${key}`,
    issued_at: 1,
    payload_summary: "a worker has let its phase reminders go unanswered",
    trace_id: `trace-${key}`,
  });
}

/** The identity the daemon puts on every pane (runtime.GitIdentity), which the pane's jj commits
 * as. */
const PANE_IDENTITY = { JJ_USER: "Legion Test", JJ_EMAIL: "legion-test@example.invalid" };

/** The handoff the worker wrote to the stand-in Dispatch with `dispatch handoff-write` before
 * completing: version 1 of the record of the phase its role works (`ROLE_PHASE`), the newest
 * record of that phase its own session wrote, which its `handoff_complete` reads and names. Its
 * body names the head the round pushed, which the workspace this file builds decides, so the body
 * is written once that push has happened; its author is the pane's session, which the stand-in
 * learns once the pane registers with the listener (`stallPane`). */
const STALL_RECORD = {
  id: "0c9e7d2a-41b6-4f58-9a3e-6d1b2c8f5e70",
  issue_key: "STALL-2",
  phase: "implement",
  version: 1,
  created_at: "2026-10-09T08:00:00Z",
};

/** One handoff record of STALL-2 as the stand-in Dispatch holds it: `phase` is the phase's word,
 * `author` the actor that wrote it, undefined for `STALL_RECORD`, which the pane's own session
 * wrote, and `body` the text the writer sent. */
interface HandoffRecord {
  readonly id: string;
  readonly issue_key: string;
  readonly phase: string;
  readonly version: number;
  readonly author?: unknown;
  readonly created_at: string;
  readonly body: string;
}

/** What the stand-in daemon calls the work it answers the implementer owes
 * (`POST /legion/v1/claims/owed`), which the reminder and the architect notice name. */
const STALL_WORK = "the implementing phase of STALL-2";

/** The stand-in daemon's answer that the claim owes nothing: its record has moved on. */
const OWES_NOTHING = { owes: false, work: "" };

/** The daemon's state as the pane's `handoff_complete` reads it, with STALL-2 at the phase the
 * stand-in's record holds: at implementing, the phase whose handoff is the `implement` record,
 * unless a case moves it. */
const STALL_STATE = {
  daemon: {
    project: "STALL",
    schemaVersion: 1,
    boots: 1,
    firstBootAt: "2026-09-18T14:03:27Z",
    startedAt: "2026-09-22T09:15:02Z",
  },
  admission: { cap: 1, active: ["STALL-1"], waiting: [], trees: ["STALL-1"], blocked: [] },
  issues: {
    "STALL-2": {
      key: "STALL-2",
      generation: 1,
      phase: "implementing",
      status: "in_progress",
      repo: "acme/widgets",
      defaultBranch: "main",
      workers: {},
    },
  },
  pendingStatusWrites: [],
  heldOutboxRows: [],
  strandedClaims: [],
  wakesWaiting: [],
  capabilities: [],
  repositories: {
    live: [{ repo: "acme/widgets", apps: { implement: true, review: true } }],
    withoutWebhookApp: [],
    caches: [],
  },
  settings: { review_round_cap: 3, worker_boot_timeout_seconds: 120 },
  consumers: [],
};

/** The roles a stall pane's claim holds in these cases. Each works one phase of STALL-2 and ends
 * it with a handoff record of that phase's word: the daemon's `phase.Handoff` table, which
 * `FILE_BACKED` in packages/pi-shared/src/handoff-record.ts mirrors. */
const ROLE_PHASE = {
  planner: { phase: "planning", word: "plan" },
  implementer: { phase: "implementing", word: "implement" },
  tester: { phase: "testing", word: "test" },
  reviewer: { phase: "reviewing", word: "review" },
} as const satisfies Readonly<
  Record<string, { readonly phase: LegionPhase; readonly word: string }>
>;

type StallRole = keyof typeof ROLE_PHASE;

/** The phase a completion the stand-in takes moves STALL-2 to: the one after the phase it took
 * the completion of, as the workflow moves an issue on. */
const NEXT_PHASE: Partial<Record<LegionPhase, LegionPhase>> = {
  planning: "implementing",
  implementing: "testing",
  testing: "reviewing",
  reviewing: "accepting",
};

/**
 * The stand-in daemon's record of STALL-2. A case owns it and may change it while its pane runs:
 * a change is the daemon moving the issue, and the next owed answer and state read follow it.
 */
interface StallRecord {
  /** The phase STALL-2 stands in. */
  phase: LegionPhase;
  /** The phase of the claim's current or latest run, the completion phase the daemon names for
   * the claim: a run keeps its phase when the issue moves on. */
  completionPhase: LegionPhase;
}

/**
 * The stand-in's owed answer from its record, as `owedBy` (packages/daemon/internal/api/owed.go)
 * answers in the shapes this file runs: the claim owes its phase while STALL-2 stands in the
 * phase its role works, and owes nothing while the issue stands in a phase of another role.
 */
function owedOf(role: StallRole, record: StallRecord): LegionOwed {
  return record.phase === ROLE_PHASE[role].phase
    ? { owes: true, work: `the ${record.phase} phase of STALL-2` }
    : OWES_NOTHING;
}

/** The stand-in's answer to a completion it takes, its default: the workflow takes the completion
 * of the phase the issue stands in, and STALL-2 moves on to its next phase. */
function takeCompletion(record: StallRecord): Response {
  record.phase = NEXT_PHASE[record.phase] ?? record.phase;
  return Response.json({});
}

/** The daemon's refusal of a completion of a phase the issue no longer stands in
 * (`HANDOFF_NOT_CURRENT_PHASE`, packages/daemon/internal/api/handoff.go), which records nothing
 * and moves nothing. */
function refuseNotCurrentPhase(record: StallRecord): Response {
  return Response.json(
    {
      error: `STALL-2 stands in ${record.phase}, a phase this claim's role does not work`,
      code: "HANDOFF_NOT_CURRENT_PHASE",
    },
    { status: 409 }
  );
}

/**
 * How long the stand-in takes to answer a read of STALL-2's record
 * (`GET /legion/v1/issues/STALL-2/record`) that the pane's own `legion` calls do not explain
 * (`stallPane`): past the owed read's bound, as INFRA's daemon answered the whole state the
 * `legion` tool read before dispatch://INFRA-2694 in 9.2 s to 9.6 s (the measurement under
 * `OWED_READ_BOUND_MS` in packages/pi-shared/src/phase-reminder.ts). Only the `legion` tool's own
 * calls read it (`recordReadingCalls`), and the both-sides rows assert that nothing else did: a
 * reminder that read the daemon's record of the issue, the whole state then, is what reminded
 * every finished role on INFRA (D6 of dispatch://INFRA-2746/artifact/plan-md). A read those calls
 * explain is answered at once: only the row that shows `handoff_complete` completing on a record
 * answered past that bound needs its own read answered late, and that row asks for it
 * (`PaneOptions.slowRecord`).
 *
 * A late answer takes `main`'s full second past the bound, not less: the row that asks for one
 * shows that `handoff_complete` survives a record read that long, so a bound the completion's read
 * gained anywhere up to that second fails it, and no row gains time from a shorter hold.
 */
const RECORD_ANSWER_MS = OWED_READ_BOUND_MS + 1_000;

/** What a step of a stall pane's life (`StallStep`) is handed. */
interface StallScene {
  /** The stand-in daemon's record of STALL-2, which the step may move. */
  readonly record: StallRecord;
  /** The bare repository the pane's workspace pushes to, which holds `legion/STALL-2`. */
  readonly origin: string;
  /** Sends the session one message published to its claim's role topic, as the listener's role
   * lane forwards it to the session's own subject, and resolves once the session has taken it.
   * The message starts a turn of an idle session. */
  readonly roleMessage: (summary: string) => Promise<void>;
}

/** One thing a case does to its running stall pane in place of the daemon's prompt (`PaneStep`). */
type StallStep = (scene: StallScene) => Promise<void>;

/** The session id the pane registered with the listener: the one its newest registration names. */
function sessionOf(requests: readonly Request[]): string {
  const named = requests
    .filter((request) => request.path === "/v1/interests/subscribe")
    .map((request) => request.body.session_id)
    .filter((id): id is string => typeof id === "string" && id !== "")
    .at(-1);
  if (named === undefined) throw new Error("the pane has not registered with the listener");
  return named;
}

// Each case starts a cold Oh My Pi pane (a pinned binary spawning and registering over NATS, which
// reads 5-6 s) and runs it to its settle, so it needs more than Bun's 5000 ms default in every
// mode: `bun run test`'s workers declare 300000 ms (`test-timeout-preload.ts`), but a run of this
// file alone takes no worker and keeps 5000 ms. Each case therefore takes a guard of its own, as
// the cases of `legion-stall-watchdog-omp.test.ts` do: the case calls `useRowGuard` for the shared
// wait's deadline, which the pane's settle (`settledWhen`) and its spans end at, and passes the
// same value as `test`'s third argument for Bun's row kill, and the afterEach, whose cleanup kills
// a real Oh My Pi, passes it as its own hook timeout.
const COLD_PANE_GUARD_MS = 300_000;

/** The guard of a case that starts the pane a second time (`pane.resume`): it starts two cold
 * panes, so it keeps the minute past `COLD_PANE_GUARD_MS` that `main` gave such a case. The guard
 * covers the panes' starts as well as the waits, which end at it (`useRowGuard`). */
const TWO_LIFE_GUARD_MS = 360_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

/** The text of every user message in a Messages request, joined. */
function userText(request: Request): string {
  const messages = Array.isArray(request.body.messages) ? request.body.messages : [];
  return JSON.stringify(
    messages.filter(
      (message: unknown) =>
        typeof message === "object" &&
        message !== null &&
        "role" in message &&
        message.role === "user"
    )
  );
}

/** The names of the tools a Messages request offers the model. */
function toolNames(request: Request): string[] {
  const tools = Array.isArray(request.body.tools) ? request.body.tools : [];
  return tools.map((tool: unknown) =>
    typeof tool === "object" && tool !== null && "name" in tool ? String(tool.name) : ""
  );
}

/** The description of the `legion` tool a Messages request offers the model. */
function legionToolDescription(request: Request): string {
  const tools = Array.isArray(request.body.tools) ? request.body.tools : [];
  const tool = tools.find(
    (candidate: unknown) =>
      typeof candidate === "object" &&
      candidate !== null &&
      "name" in candidate &&
      candidate.name === "legion"
  );
  return String(tool?.description ?? "");
}

/** How one pane differs from the implementer pane the phase-stall cases run: the runner's
 * `legion`, `settledWhen`, `selfCheck`, `onFrame` and environment, what the stand-in answers ahead
 * of this file's own routes, the stand-in's open-ask snapshot, the claim's role, the stand-in
 * daemon's record, its completion answer and its pace on the pane's own record reads, and the
 * prompts and steps of the pane's first life. */
interface PaneOptions
  extends Pick<
    LegionPaneOptions,
    "legion" | "settledWhen" | "selfCheck" | "onFrame" | "env" | "answer"
  > {
  /** The count the stand-in Dispatch's open-ask snapshot answers with. */
  readonly openAsks?: number;
  /** The held ask questions the stand-in returns in the session's open-ask snapshot. */
  readonly openAskQuestions?: readonly string[];
  /** Where the pane keeps the tests' record of the timers its plugins arm, each with its delay and
   *  the line that armed it (`@legion/test-fixtures/timer-record`); no record unless given. */
  readonly timerRecord?: string;
  /** The role the pane's claim holds; the implementer by default. */
  readonly role?: StallRole;
  /** The stand-in daemon's record of STALL-2, which the case may move while the pane runs;
   * STALL-2 in the phase `role` works by default. */
  readonly record?: StallRecord;
  /** What the stand-in answers a completion (`POST /legion/v1/handoff/complete`), given its
   * record; `takeCompletion` by default. */
  readonly complete?: (record: StallRecord) => Response;
  /** Whether the stand-in answers the pane's own reads of STALL-2's record after
   * `RECORD_ANSWER_MS` too, as it answers every read those calls do not explain: for a case that
   * shows a `legion` call reads the record with no bound as short as the owed read's. */
  readonly slowRecord?: boolean;
  /** The daemon's prompts and the case's steps of the pane's first life, in order
   * (`LegionPaneOptions.prompt`); the implementer's assignment by default. */
  readonly prompt?: string | readonly (string | StallStep)[];
}

/** The plugins' own sources, the roots the timer record places an arming under. */
const PANE_ROOTS = [
  import.meta.dir,
  path.resolve(import.meta.dir, "../src"),
  path.resolve(import.meta.dir, "../../pi-shared/src"),
  path.resolve(import.meta.dir, "../../pi-envoy/extensions"),
  path.resolve(import.meta.dir, "../../pi-envoy/src"),
  path.resolve(import.meta.dir, "../../envoy-client/src"),
];

/** Where a case keeps its pane's timer record. */
const timerRecordDirectory = temporaryDirectories("legion-phase-stall-timers");

/** The line of pi-shared's phase reminder that arms its timer (`armReminder`'s `deps.armTimer`),
 *  as the timer record names the place of an arming, `<file>:<line>`: the first frame of the
 *  plugins' own code the arming's stack shows, past the host's. */
const ARM_TIMER_LINE = (() => {
  const file = path.resolve(import.meta.dir, "../../pi-shared/src/phase-reminder.ts");
  const lines = readFileSync(file, "utf8").split("\n");
  const arming = (line: string) => line.includes("deps.armTimer(");
  const index = lines.findIndex(arming);
  if (index === -1 || lines.filter(arming).length !== 1) {
    throw new Error(`${file} arms its reminder at no one deps.armTimer call`);
  }
  return `${file}:${index + 1}`;
})();

/**
 * Runs one phase-worker pane on the real Oh My Pi (`runLegionPane`), the stand-in answering the
 * daemon's state, owed, completion, backward-move and update-answer routes and, as Dispatch, the
 * issue's handoff records and the open-ask snapshot, until its run settles.
 *
 * The stand-in daemon answers from one record of STALL-2 (`StallRecord`), which the case may
 * own and move while the pane runs. Its owed route answers `owedOf` that record: `STALL_WORK` for
 * the implementer while the issue stands in implementing, and nothing once a completion has
 * moved it on, as the daemon's own record does once the workflow takes a completion (`owedBy` in
 * `packages/daemon/internal/api/owed.go`); a case that answers `claims/owed` itself decides
 * otherwise. Its record route for STALL-2 answers at once a read the pane's own `legion` calls
 * explain: one that brings the reads so far to no more than the `RECORD_READING_OPS` calls in the
 * replies the gateway has served so far, `resume`'s among them, each counted as it is served
 * (`recordReadsOf`). Every other read, and every read of a pane given
 * `slowRecord`, is answered after `RECORD_ANSWER_MS`. A `request_backward_move` moves the record
 * to the phase it names.
 *
 * The pane's workspace is a jj repository whose change is committed and pushed to a bare
 * origin's `legion/STALL-2`, and the stand-in Dispatch holds the record of the role's phase
 * written to it, as a worker leaves both before completing, so the pane's `handoff_complete`
 * finds the record and the pushed tip. The Dispatch takes a `dispatch handoff-write` as the next
 * version of the phase it names.
 */
async function stallPane(
  run: { readonly binary: string; readonly nats: string },
  replies: readonly Reply[],
  options: PaneOptions = {}
): Promise<StallPane> {
  const role = options.role ?? "implementer";
  const record: StallRecord = options.record ?? {
    phase: ROLE_PHASE[role].phase,
    completionPhase: ROLE_PHASE[role].phase,
  };
  const complete = options.complete ?? takeCompletion;
  let pushedTip = "";
  let origin = "";
  /** The stand-in Dispatch's handoff records of STALL-2, oldest first. */
  const records: HandoffRecord[] = [];
  /** The session the pane last registered with the listener, the author of `STALL_RECORD`. */
  let paneSession = "";
  const owedAnswers: LegionOwed[] = [];
  /** The query of each open-ask read the pane made, in order (`askReadKinds`). */
  const askQueries: URLSearchParams[] = [];
  /** How many reads of STALL-2's record the `legion` calls in the replies the gateway has served
   * so far explain (`recordReadsOf`): the first life's, then each `resume`'s. */
  let explained = 0;
  /** How many times the pane has read STALL-2's record so far. */
  let reads = 0;
  /** `reply` as the gateway serves it, which counts the record reads its `legion` calls explain
   * the moment it is served: before the host runs any of those calls, and whatever a reply given
   * as a function turns out to call. */
  const counted =
    (reply: Reply): Reply =>
    (request) => {
      const blocks = typeof reply === "function" ? reply(request) : reply;
      explained += recordReadsOf(blocks);
      return blocks;
    };
  /** The connection the case's role messages are relayed on, opened by the first of them. */
  let connection: RelayConnection | undefined;
  /** The stream sequence of the last frame relayed: one stream for the whole case. */
  let relayed = 0;
  /** The claim's role topic: the harness names the claim `legion-<name>-<issue>-<role>`. */
  const topic = roleTopic(`legion-stall-stall-2-${role}`);
  /** Sends the session one message published to its claim's role topic
   * (`StallScene.roleMessage`), relayed on the connection the first of them opens. `requests`
   * are the pane's requests so far, which name the session the listener relays to. */
  const roleMessage = async (requests: readonly Request[], summary: string): Promise<void> => {
    if (connection === undefined) {
      const opened = await connect({ servers: run.nats });
      cleanup.push(() => opened.close());
      // No stream another suite left on this server may answer the frames
      // (`deleteRelayCapturingStreams`).
      await deleteRelayCapturingStreams(opened);
      connection = opened;
    }
    relayed += 1;
    const sessionID = sessionOf(requests);
    await sendRelayFrame({
      connection,
      newHeaders: headers,
      sessionID,
      subject: `notifications.agent.${sessionID}`,
      seq: relayed,
      payload: StringCodec().encode(
        roleLaneEnvelope(topic, summary, `stall-${relayed}-${randomUUID()}`)
      ),
    });
  };
  const stepsOf = (
    prompt: string | readonly (string | StallStep)[]
  ): string | readonly (string | PaneStep)[] =>
    typeof prompt === "string"
      ? prompt
      : prompt.map((step) =>
          typeof step === "string"
            ? step
            : (requests) =>
                step({ record, origin, roleMessage: (summary) => roleMessage(requests, summary) })
        );
  const pane = await runLegionPane(
    run.binary,
    replies.map(counted),
    {
      name: "stall",
      nats: run.nats,
      role,
      tree: "STALL-1",
      issue: "STALL-2",
      prompt: stepsOf(options.prompt ?? "Implement STALL-2."),
      dispatch: true,
      legion: options.legion,
      settledWhen: options.settledWhen,
      selfCheck: options.selfCheck,
      onFrame: options.onFrame,
      // The record's module first, so it holds every timer the plugins arm.
      extensions:
        options.timerRecord === undefined
          ? []
          : [Bun.resolveSync("@legion/test-fixtures/timer-record-preload", import.meta.dir)],
      env: {
        ...PANE_IDENTITY,
        // The daemon puts the project token on every pane, and the architect notice's role topic
        // is built from it (`roleToken`).
        ...(options.legion === false ? {} : { LEGION_PROJECT: "stall" }),
        ...(options.timerRecord === undefined
          ? {}
          : {
              [TIMER_RECORD_FILE]: options.timerRecord,
              [TIMER_RECORD_ROOTS]: PANE_ROOTS.join(":"),
            }),
        ...options.env,
      },
      prepare: async ({ workspace, bin }) => {
        // The pane's PATH is the harness's fixed one plus `bin`: the jj and git binaries this test
        // process's `jj` and `git` run (`jjBinary`, `gitBinary`) are linked into `bin`, so the
        // pane's `handoff_complete` runs the ones that made its workspace. The fixtures below run
        // them too, with `bin` first on their PATH, so the git `jj git push` runs is that git.
        const scratch = path.dirname(workspace);
        const jj = await jjBinary(scratch);
        const git = await gitBinary(scratch);
        await symlink(jj, path.join(bin, "jj"));
        await symlink(git, path.join(bin, "git"));
        const env = {
          PATH: `${bin}:${process.env.PATH ?? ""}`,
          ...versionControlEnvironment(path.join(scratch, "fixture-home")),
          ...PANE_IDENTITY,
        };
        origin = path.join(scratch, "origin.git");
        await runTool(git, scratch, env, ["init", "--bare", "--quiet", origin]);
        await runTool(jj, scratch, env, ["git", "init", workspace]);
        // From here on, every command runs in the workspace, as the pane's own shell does.
        const jjIn = (...args: string[]) => runTool(jj, workspace, env, args);
        await jjIn("git", "remote", "add", "origin", origin);
        await writeFile(path.join(workspace, "main.py"), 'print("stall")\n');
        await jjIn("describe", "-m", "implement: the change");
        await jjIn("new");
        await jjIn("bookmark", "set", "legion/STALL-2", "-r", "@-");
        await jjIn("git", "push", "--bookmark", "legion/STALL-2");
        pushedTip = await jjIn("log", "-r", "@-", "--no-graph", "-T", "commit_id");
        // The worker's `dispatch handoff-write --issue STALL-2 --phase <word>`, whose body names
        // the tip it just pushed.
        const { word } = ROLE_PHASE[role];
        records.push({
          ...STALL_RECORD,
          phase: word,
          body: JSON.stringify({
            schemaVersion: 1,
            phase: word,
            issue: "STALL-2",
            head: pushedTip,
          }),
        });
      },
      answer: (url, body) => {
        if (url.pathname === "/v1/interests/subscribe" && typeof body.session_id === "string") {
          paneSession = body.session_id;
        }
        // Kept ahead of the case's own answer, so every open-ask read has its query here,
        // whoever answers it.
        if (url.pathname === ASKS_ROUTE) askQueries.push(url.searchParams);
        const own = options.answer?.(url, body);
        if (own !== undefined) return own;
        // These ops read the claim's issue record for its completion or delivered task, never the
        // whole project body (`RECORD_READING_OPS`).
        if (url.pathname === "/legion/v1/issues/STALL-2/record") {
          reads += 1;
          const issue = {
            ...STALL_STATE.issues["STALL-2"],
            phase: record.phase,
            completionPhase: record.completionPhase,
            completionRetroReport: false,
          };
          if (options.slowRecord !== true && reads <= explained) return Response.json(issue);
          // A real clock, deliberately: the reader is a real Oh My Pi process, whose own clock
          // decides whether an answer this late is inside any bound it reads with.
          return Bun.sleep(RECORD_ANSWER_MS).then(() => Response.json(issue));
        }
        if (url.pathname === "/legion/v1/claims/owed") {
          const owed = owedOf(role, record);
          owedAnswers.push(owed);
          return Response.json(owed);
        }
        if (url.pathname === "/legion/v1/handoff/complete") return complete(record);
        // A phase worker's own `request_backward_move`, which the daemon takes: STALL-2 goes back
        // to the phase it names.
        if (url.pathname === "/legion/v1/phase/backward") {
          const to = LEGION_PHASES.find((phase) => phase === body.to);
          if (to === undefined) {
            return Response.json({ error: `no phase ${String(body.to)}` }, { status: 400 });
          }
          record.phase = to;
          return Response.json({});
        }
        // The worker's answer to an update round (`ready_for_update`), which the daemon
        // acknowledges with no body.
        if (url.pathname === "/legion/v1/claims/ready-for-update") {
          return new Response(null, { status: 204 });
        }
        // Every handoff of STALL-2, newest first and without bodies, and one with its body by id.
        const withAuthor = (written: HandoffRecord): HandoffRecord => ({
          ...written,
          author: written.author ?? { kind: "session", id: paneSession },
        });
        if (url.pathname === "/api/v1/issues/STALL-2/handoffs") {
          return Response.json(
            [...records].reverse().map((written) => {
              const { body: _, ...summary } = withAuthor(written);
              return summary;
            })
          );
        }
        const byId = /^\/api\/v1\/handoffs\/([^/]+)$/.exec(url.pathname);
        if (byId !== null) {
          const found = records.find((written) => written.id === byId[1]);
          return found === undefined
            ? Response.json(
                { error: `handoff ${byId[1]} not found`, code: "HANDOFF_NOT_FOUND" },
                { status: 404 }
              )
            : Response.json(withAuthor(found));
        }
        // A `dispatch handoff-write`: the next version of the phase it names, written by the actor
        // it names.
        const write = /^\/api\/v1\/issues\/STALL-2\/handoffs\/([a-z]+)$/.exec(url.pathname);
        if (write !== null) {
          const word = write[1] ?? "";
          const written = {
            id: randomUUID(),
            issue_key: "STALL-2",
            phase: word,
            version: records.filter((one) => one.phase === word).length + 1,
            author: body.actor,
            created_at: new Date().toISOString(),
            body: String(body.body),
          };
          records.push(written);
          const { body: _, ...summary } = written;
          return Response.json(summary, { status: 201 });
        }
        // The Envoy listener takes the architect notice unless a case refuses it.
        if (url.pathname === "/v1/messages/publish") return published(body);
        if (url.pathname !== "/api/v1/asks/open") return undefined;
        const questions = options.openAskQuestions ?? [];
        return Response.json({
          session_id: "",
          as_of: new Date().toISOString(),
          opened_since: false,
          count: options.openAsks ?? questions.length,
          waiting_on_human: 0,
          waiting_on_agent: 0,
          asks: questions.map((question, index) => ({
            id: `ask-${index}`,
            ref: `/issues/LEGION-${index}#ask-${index}`,
            question,
            kind: "question",
            urgency: "normal",
            created_at: "2026-09-13T00:00:00Z",
            age_seconds: 0,
            priority: null,
            owner: { issue: { key: `LEGION-${index}`, title: "Test" } },
            human_replied: false,
            last_reply: null,
            waiting_on: "human",
          })),
        });
      },
    },
    cleanup
  );
  return {
    ...pane,
    completions: () =>
      pane.requests
        .filter((request) => request.path === "/legion/v1/handoff/complete")
        .map((request) => request.body),
    publishes: () =>
      pane.requests
        .filter((request) => request.path === "/v1/messages/publish")
        .map((request) => request.body),
    phaseEntries: () => pane.transcriptEntries(PHASE_STALL_ENTRY),
    phaseRecords: () => pane.transcriptRecords(PHASE_STALL_ENTRY),
    pushedTip,
    owedAnswers: () => [...owedAnswers],
    askReads: () => askReadKinds(pane.requests, pane.turns(), askQueries),
    recordReads: () =>
      pane.requests.filter((request) => request.path === "/legion/v1/issues/STALL-2/record").length,
    resume: (more, prompt) => pane.resume(more.map(counted), stepsOf(prompt)),
  };
}

/** This file as a timing driver names its rows, from the repository's root. Each case hands
 * `observeAction` its own title, the full name the driver selects it by, and asserts on what the
 * action returned once the action's time is recorded. */
const THIS_FILE = "packages/pi-legion/extensions/legion-phase-stall-omp.test.ts";

/**
 * One read of what a settled pane left on disk (its transcript, its timer record, its origin's
 * branch): what it gave, or the error it threw. A transcript the host left a defect in throws
 * (`LegionPane.transcript`), and a case names that error where it reads it, after what it asserts
 * before that read, so the error is part of what the pane left rather than an end of the action,
 * as `legion-model-fallback-omp.test.ts` reads its transcripts.
 */
type PaneRead<T> = { readonly value: T } | { readonly error: unknown };

/** Reads `read` to its outcome, its value or the error it threw, and throws nothing itself. */
function paneRead<T>(read: Promise<T>): Promise<PaneRead<T>> {
  return read.then(
    (value) => ({ value }),
    (error: unknown) => ({ error })
  );
}

/** What `read` gave; the error it threw is thrown here, where the case reads it. */
function readValue<T>(read: PaneRead<T>): T {
  if ("error" in read) throw read.error;
  return read.value;
}

/**
 * What a stall pane's stand-in held once the pane's last life had ended, copied then: every
 * request it served, the turns and self-checks among them, and `StallPane`'s accessors of the
 * same names. A life ends with omp's exit, so nothing is added after it; a case asserts on the
 * copy its action took, never on the pane.
 */
interface SettledStall extends LegionPaneProgress {
  /** `LegionPane.toolResults`. */
  readonly toolResults: readonly ToolResult[];
  /** `StallPane.completions`. */
  readonly completions: readonly unknown[];
  /** `StallPane.publishes`. */
  readonly publishes: readonly Record<string, unknown>[];
  /** `StallPane.owedAnswers`. */
  readonly owedAnswers: readonly LegionOwed[];
  /** `StallPane.recordReads`. */
  readonly recordReads: number;
  /** `StallPane.pushedTip`. */
  readonly pushedTip: string;
}

/** Copies what `pane`'s stand-in holds now (`SettledStall`). */
function settledStall(pane: StallPane): SettledStall {
  const requests = [...pane.requests];
  const turns = pane.turns();
  const selfChecks = pane.selfChecks();
  return {
    requests,
    turns: () => turns,
    selfChecks: () => selfChecks,
    toolResults: pane.toolResults(),
    completions: pane.completions(),
    publishes: pane.publishes(),
    owedAnswers: pane.owedAnswers(),
    recordReads: pane.recordReads(),
    pushedTip: pane.pushedTip,
  };
}

/** What a case took of its settled pane: what its stand-in held, and its transcript's phase-stall
 * entries, read once its last life had ended. */
interface SettledEntries {
  readonly settled: SettledStall;
  readonly phaseEntries: PaneRead<readonly unknown[]>;
}

/** The same, with those entries as the host stamped them (`StallPane.phaseRecords`), read right
 * after. */
interface SettledRecords extends SettledEntries {
  readonly phaseRecords: PaneRead<readonly TranscriptRecord[]>;
}

/** The reads of a settled pane's transcript that `expectRemindedOfNothing` asserts on. */
interface ReminderReads {
  /** The transcript's reminder entries (`legion-phase-reminder`). */
  readonly reminders: PaneRead<readonly unknown[]>;
  /** The transcript's phase-stall entries. */
  readonly phaseEntries: PaneRead<readonly unknown[]>;
}

/** Reads `pane`'s transcript for `expectRemindedOfNothing`, in the order it asserts on it. */
async function readReminders(pane: StallPane): Promise<ReminderReads> {
  return {
    reminders: await paneRead(pane.transcriptEntries("legion-phase-reminder")),
    phaseEntries: await paneRead(pane.phaseEntries()),
  };
}

/** What a both-sides row took of its settled pane: what its stand-in held, and the transcript
 * reads `expectRemindedOfNothing` asserts on, read once its last life had ended. */
interface SettledNothing {
  readonly settled: SettledStall;
  readonly reads: ReminderReads;
}

/** The `legion` ops that read the issue's record, once each (`executePhaseOp`,
 * packages/pi-shared/src/legion-phase-ops.ts): nothing else a pane runs reads it.
 * `ready_for_update` reads it for the delivered step's task (`stepCopy`), whose branch head at
 * origin it reports. */
const RECORD_READING_OPS: readonly unknown[] = [
  "handoff_complete",
  "read_record",
  "ready_for_update",
];

/**
 * How many `legion` calls the pane's conversation holds that read the issue's record
 * (`RECORD_READING_OPS`). A pane that read it more often than this read it for something else.
 */
function recordReadingCalls(pane: Pick<LegionPaneProgress, "turns">): number {
  // Every turn carries the whole conversation so far, the lives before a resume included, so a
  // call is counted once by its id.
  const calls = new Set<string>();
  for (const turn of pane.turns()) {
    const messages: unknown[] = Array.isArray(turn.body.messages) ? turn.body.messages : [];
    for (const message of messages) {
      if (typeof message !== "object" || message === null || !("content" in message)) continue;
      if (!Array.isArray(message.content)) continue;
      for (const block of message.content as unknown[]) {
        if (typeof block !== "object" || block === null) continue;
        if (!("type" in block) || block.type !== "tool_use") continue;
        if (!("name" in block) || block.name !== "legion" || !("id" in block)) continue;
        const input = "input" in block ? block.input : undefined;
        const op = typeof input === "object" && input !== null && "op" in input ? input.op : "";
        if (RECORD_READING_OPS.includes(op)) calls.add(String(block.id));
      }
    }
  }
  return calls.size;
}

/** How many reads of the issue's record the `legion` calls among the blocks of one served reply
 * explain (`RECORD_READING_OPS`). */
function recordReadsOf(blocks: readonly Block[]): number {
  return blocks.filter(
    (block) =>
      block.type === "tool_use" &&
      block.name === "legion" &&
      RECORD_READING_OPS.includes(block.input.op)
  ).length;
}

/**
 * What every both-sides row asserts of a role that owes nothing
 * (dispatch://INFRA-2746/spec#b-r3 and #b-r5): no reminder reached it, as a turn's text, as a
 * timer's message or as a count its transcript records; its architect was told nothing; and the
 * pane read the issue's record only for its own `legion` calls, never for the reminder
 * (`RECORD_ANSWER_MS`). It reads what the row's action took: what the stand-in held
 * (`settledStall`) and the transcript's reads (`readReminders`).
 */
function expectRemindedOfNothing(settled: SettledStall, reads: ReminderReads): void {
  for (const turn of settled.turns()) {
    expect(JSON.stringify(turn.body.messages ?? null)).not.toContain(
      "repeats at the end of every turn"
    );
  }
  expect(readValue(reads.reminders)).toEqual([]);
  expect(stallCounts(readValue(reads.phaseEntries)).filter((count) => count !== 0)).toEqual([]);
  expect(settled.publishes).toEqual([]);
  expect(settled.recordReads).toBe(recordReadingCalls(settled));
}

/**
 * The whole action of the case below: runs its implementer pane, whose first turn ends on a
 * `legion` call written as text, whose second makes the real call and whose third replies to its
 * result, until its run settles, and reads what the stand-in held and the transcript's phase-stall
 * entries. It asserts nothing.
 */
async function observeTextCallReminder(run: OmpNatsRun): Promise<SettledEntries> {
  const pane = await stallPane(
    run,
    [
      [
        {
          type: "text",
          text: 'court\n<invoke name="legion">\n<parameter name="op">handoff_complete</parameter>\n<parameter name="summary">Stall proof done.</parameter>\n</invoke>',
        },
      ],
      [
        {
          type: "tool_use",
          name: "legion",
          input: { op: "handoff_complete", summary: "Stall proof done." },
        },
      ],
      [{ type: "text", text: "Reported." }],
    ],
    // The stand-in answers this pane's own read of the record late too, past the owed read's
    // bound (`RECORD_ANSWER_MS`), so the completion below shows that `handoff_complete` reads
    // the record with no bound that short.
    { slowRecord: true }
  );
  return { settled: settledStall(pane), phaseEntries: await paneRead(pane.phaseEntries()) };
}

test.skipIf(skip)(
  "a turn that ends on a legion tool call written as text is reminded that it did not run, and the next turn's real legion tool call posts the completion",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, phaseEntries } = await observeAction(
      {
        file: THIS_FILE,
        name: "a turn that ends on a legion tool call written as text is reminded that it did not run, and the next turn's real legion tool call posts the completion",
      },
      () => observeTextCallReminder(run)
    );

    // The worker registered through the daemon's routes; the reminder asked the daemon what the
    // claim owes before it was sent, and the handoff_complete read the issue's record, listed the
    // issue's handoffs in the pane's Dispatch and read the newest implement record its own session
    // wrote, held the head that record names to the commit the pane's workspace stands on, pushed
    // to legion/STALL-2@origin, with the pane's jj,
    // minted a grant in-process and posted the completion at that head with the record: no grant
    // file, no `legion` command, and no handoff file. Each of the two runs the host settled also
    // reported the turn it ended to the daemon (`src/turn-outcome.ts`); the turn that ended on the
    // tool call ends no run of its own, so it earns no report.
    expect(daemonRoutes(settled)).toEqual([
      "/legion/v1/claims/register",
      "/legion/v1/claims/ready",
      "/legion/v1/claims/owed",
      "/legion/v1/claims/turn-outcome",
      "/legion/v1/issues/STALL-2/record",
      "/legion/v1/grants",
      "/legion/v1/handoff/complete",
      "/legion/v1/claims/turn-outcome",
    ]);
    expect(settled.pushedTip).toMatch(/^[0-9a-f]{40}$/);
    expect(
      settled.requests
        .map((request) => request.path)
        .filter(
          (path) =>
            path.startsWith("/api/v1/issues/STALL-2/handoffs") ||
            path.startsWith("/api/v1/handoffs/")
        )
    ).toEqual(["/api/v1/issues/STALL-2/handoffs", `/api/v1/handoffs/${STALL_RECORD.id}`]);
    expect(settled.completions).toEqual([
      {
        grantId: "stall-grant-1",
        summary: "Stall proof done.",
        verdict: "",
        commit: settled.pushedTip,
        handoffId: STALL_RECORD.id,
        handoffVersion: STALL_RECORD.version,
      },
    ]);
    const turns = settled.turns();
    // Three turns in one run: the text-only one, the reminder's continuation, and the reply to
    // the tool result. None after: the run had had its one continuation, so the last settle armed
    // the ordinary timer, minutes away.
    expect(turns).toHaveLength(3);
    // A Legion pane, both entries loaded: the host offers the model the `legion` tool.
    expect(toolNames(turns[0] as Request)).toContain("legion");
    // The tool text the model is offered names the report's `verdict` and its two values. The
    // roles the daemon takes it from, the tester and a role of the deployment, are not held: the
    // text names them in other sentences too, so a check of them could not fail.
    const offered = legionToolDescription(turns[0] as Request);
    expect(namesMissing(offered, ["`verdict`", "pass|fail"])).toEqual([]);
    expect(userText(turns[0] as Request)).not.toContain("handoff_complete");
    // The sentence the settling message earned still leads the reminder it earned.
    expect(userText(turns[1] as Request)).toContain("written as text");
    expect(userText(turns[1] as Request)).toContain(
      `Your turn ended with ${STALL_WORK} still owed`
    );
    expect(userText(turns[1] as Request)).toContain("WAITING");
    expect(userText(turns[1] as Request)).toContain("repeats at the end of every turn");
    // The transcript holds every change, which a worker relaunched with --resume restores: one
    // reminder was counted, and the completion's tool call put the count back to zero. The record
    // holds the rhythm alone: what is owed is the daemon's to answer.
    const entries = readValue(phaseEntries);
    expect(stallCounts(entries)).toEqual([0, 1, 0]);
    expect(entries.at(-1)).toMatchObject({ state: "active", count: 0 });
  },
  COLD_PANE_GUARD_MS
);

/**
 * The whole action of the case below: runs its implementer pane, whose first three turns end with
 * work still owed and whose fourth completes, until the completion and the reply to its tool
 * result, and reads what the stand-in held and the transcript's phase-stall entries. It asserts
 * nothing.
 */
async function observeKeepsSettling(run: OmpNatsRun): Promise<SettledEntries> {
  const pane = await stallPane(
    run,
    [
      [{ type: "text", text: "Pushed the change." }],
      [{ type: "text", text: "Still pushing." }],
      [{ type: "text", text: "Nearly there." }],
      [
        {
          type: "tool_use",
          name: "legion",
          input: { op: "handoff_complete", summary: "Stall proof done." },
        },
      ],
      [{ type: "text", text: "Reported." }],
    ],
    {
      env: { LEGION_STALL_REMINDER_MS: "500", LEGION_STALL_ARCHITECT_AFTER: "2" },
      // The two reminders after the first come on the pane's own timer, each after its run has
      // settled, so the run ends on the turn the completion leads to: the completion made the
      // daemon answer that nothing is owed, which leaves no reminder to follow that turn.
      settledWhen: {
        what: "the completion and the reply to its tool result, the fifth turn",
        done: (progress) => calls(progress, COMPLETE_ROUTE) >= 1 && progress.turns().length >= 5,
      },
    }
  );
  return { settled: settledStall(pane), phaseEntries: await paneRead(pane.phaseEntries()) };
}

test.skipIf(skip)(
  "a worker the daemon says owes work and that keeps settling is reminded at the end of every turn, past the architect threshold, and of nothing once the daemon answers that the claim owes nothing",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, phaseEntries } = await observeAction(
      {
        file: THIS_FILE,
        name: "a worker the daemon says owes work and that keeps settling is reminded at the end of every turn, past the architect threshold, and of nothing once the daemon answers that the claim owes nothing",
      },
      () => observeKeepsSettling(run)
    );

    const turns = settled.turns();
    // One turn per reminder: the prompt's own, three the reminders started — the first the
    // `session_stop` continuation, the two after it the host's own timer, each of which lets the
    // run settle first — and the reply to the tool result.
    expect(turns).toHaveLength(5);
    for (const index of [1, 2, 3]) {
      expect(userText(turns[index] as Request)).toContain(STALL_WORK);
      expect(userText(turns[index] as Request)).toContain("handoff_complete");
      expect(userText(turns[index] as Request)).toContain("repeats at the end of every turn");
    }
    // One entry per delivered reminder is what proves each landed at a turn boundary of its own,
    // which the continuation alone does not show: the count climbs 1, 2, 3, and the completion
    // puts it back to 0. The reply to the tool result settled a fresh run, whose continuation
    // asked the daemon again and was answered that nothing is owed: no sixth turn.
    const entries = readValue(phaseEntries);
    expect(stallCounts(entries)).toEqual([0, 1, 2, 3, 0]);
    expect(entries.at(-1)).toMatchObject({ state: "active", count: 0 });
    // The run that settled reported its turn's end too (`src/turn-outcome.ts`), which is no
    // question of what is owed: past those reports, the daemon's last word was the owed answer.
    expect(
      daemonRoutes(settled)
        .filter((route) => route !== "/legion/v1/claims/turn-outcome")
        .at(-1)
    ).toBe("/legion/v1/claims/owed");
    // The threshold was crossed at the second reminder; the notice the architect took there
    // stopped nothing, and the third reminder earned no second notice.
    expect(settled.publishes).toHaveLength(1);
    expect(settled.completions).toHaveLength(1);
    // And no reminder follows the fifth turn: the report its settle sent names no live wake
    // (`phaseWake`), so that settle armed no timer, which is what the case settled on rather than
    // on a quiet window.
    expect(wakesAfter(settled, 5)).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

/** What the case of the WAITING wait took of its settled pane: what its stand-in held, every
 * request it served in order, the pane's timer record, and the transcript's phase-stall entries
 * with and without the host's stamps. */
interface WaitingWait extends SettledRecords {
  /** Every request the stand-in served, each with its query, in the order it served them
   * (`answer`), copied once the pane's life had ended. */
  readonly seen: readonly (Request & { readonly query: URLSearchParams })[];
  /** The pane's record of the timers its plugins armed, read once the pane's life had ended, or
   * the error that read threw. */
  readonly timerRecordSteps: PaneRead<readonly TimerStep[]>;
}

/**
 * The whole action of the case below: runs its implementer pane, whose first turn ends on a
 * WAITING line that buys `waitMs` and which keeps its timer record at `timerRecord`, until the
 * completion and the reply to its tool result, and reads what the stand-in held and served in
 * order, the timer record, and the transcript's phase-stall entries with and without the host's
 * stamps. It asserts nothing.
 */
async function observeWaitingWait(
  run: OmpNatsRun,
  waitMs: number,
  timerRecord: string
): Promise<WaitingWait> {
  // Every request the stand-in served, in the order it served them: the proposition is that
  // nothing reached the session until the wait was over, which the pane's own record of the
  // reminder it armed and the order of what it did then show.
  const seen: {
    readonly path: string;
    readonly body: Record<string, unknown>;
    readonly query: URLSearchParams;
  }[] = [];
  const pane = await stallPane(
    run,
    [
      [{ type: "text", text: "Pushed the change.\nWAITING: CI on the pull request." }],
      [
        {
          type: "tool_use",
          name: "legion",
          input: { op: "handoff_complete", summary: "CI passed." },
        },
      ],
      [{ type: "text", text: "Reported." }],
    ],
    {
      env: { LEGION_STALL_WAITING_MS: String(waitMs) },
      timerRecord,
      // The reminder comes on the pane's own timer once the wait is over, after its run has
      // settled, so the run ends on the turn the completion leads to, after which the daemon
      // answers that nothing is owed.
      settledWhen: {
        what: "the completion and the reply to its tool result, the third turn",
        done: (progress) => calls(progress, COMPLETE_ROUTE) >= 1 && progress.turns().length >= 3,
      },
      answer: (url, body) => {
        seen.push({ path: url.pathname, body, query: url.searchParams });
        return undefined;
      },
    }
  );
  return {
    settled: settledStall(pane),
    seen: [...seen],
    timerRecordSteps: await paneRead(
      readFile(timerRecord, "utf8").then((text) =>
        text
          .trim()
          .split("\n")
          .map((line): TimerStep => JSON.parse(line))
      )
    ),
    phaseEntries: await paneRead(pane.phaseEntries()),
    phaseRecords: await paneRead(pane.phaseRecords()),
  };
}

test.skipIf(skip)(
  "a WAITING reply buys its quiet wait, and the reminder comes again when the wait is over",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    // The quiet wait a WAITING line buys.
    const waitMs = 500;
    const timerRecord = path.join(timerRecordDirectory(), "timer-record.jsonl");
    const { settled, seen, timerRecordSteps, phaseEntries, phaseRecords } = await observeAction(
      {
        file: THIS_FILE,
        name: "a WAITING reply buys its quiet wait, and the reminder comes again when the wait is over",
      },
      () => observeWaitingWait(run, waitMs, timerRecord)
    );

    const turns = settled.turns();
    expect(turns).toHaveLength(3);
    const modelRequests = seen.flatMap((request, index) =>
      request.path === "/anthropic/v1/messages" ? [index] : []
    );
    const [waitingTurn = -1, reminderTurn = -1] = modelRequests;
    const between = seen.slice(waitingTurn + 1, reminderTurn);
    // The WAITING line bought the wait: the settle that read it armed the reminder's timer
    // (`armReminder`, pi-shared's phase-reminder.ts) for the wait, which the pane's own record of
    // its timers holds with the delay it chose, and reported the wake at once (`session_stop` in
    // extensions/legion.ts), which therefore lies no further ahead of the report than the wait.
    const timerSteps = readValue(timerRecordSteps);
    const reminderDelays = timerSteps.flatMap((step) =>
      "timer" in step && step.from === ARM_TIMER_LINE ? [step.delayMs] : []
    );
    expect(
      reminderDelays,
      `the timers armed at ${ARM_TIMER_LINE}; the pane's whole record: ${JSON.stringify(timerSteps.filter((step) => !("fired" in step)))}`
    ).toContain(waitMs);
    const armedAt = between.findIndex(
      (request) =>
        request.path === ACTIVITY_ROUTE &&
        LegionActivityRequest.parse(request.body).activity.phase.nextReminderAt !== null
    );
    expect(armedAt).toBeGreaterThanOrEqual(0);
    const armed = LegionActivityRequest.parse(between[armedAt]?.body).activity;
    const armedFor = Date.parse(armed.phase.nextReminderAt ?? "") - Date.parse(armed.at);
    expect(armedFor).toBeLessThanOrEqual(waitMs);
    // No turn started while it ran: the reminder's own question of what the claim owes is the
    // first thing the pane did once its timer fired, and the reminder's turn came after it.
    const fired = between.findIndex(
      (request, index) => index > armedAt && request.path === OWED_ROUTE
    );
    expect(fired).toBeGreaterThan(armedAt);
    // Nothing arrived from outside in between: in that gap the pane spoke only to the daemon,
    // for the reminder's own question of what the claim owes, the outcome of the turn that bought
    // the wait and the activity report its settle sends, and to the listener for its session
    // registration. The stand-in also serves as Dispatch, which holds the handoff record, so the
    // session makes one open-ask read (with no `since`) at the WAITING turn's own `session_stop`
    // for pi-envoy's turn-end stale-ask check — before the wait timer fires — and reads its
    // people's answers before every model request (pi-envoy's answers line), the reminder's
    // included. That answers read belongs to the reminder's turn, so it comes only once the timer
    // fired.
    const answersRead = /^\/api\/v1\/agents\/[^/]+\/answers$/;
    for (const [index, request] of between.entries()) {
      if (answersRead.test(request.path)) expect(index).toBeGreaterThan(fired);
    }
    const askReads = between.flatMap((request, index) =>
      request.path === ASKS_ROUTE ? [{ index, hasSince: request.query.has("since") }] : []
    );
    expect(askReads).toHaveLength(1);
    expect(askReads[0]?.hasSince).toBe(false);
    expect(askReads[0]?.index).toBeLessThan(fired);
    expect(
      between
        .map((request) => request.path)
        .filter(
          (path) =>
            path !== OWED_ROUTE &&
            path !== "/legion/v1/claims/turn-outcome" &&
            path !== ACTIVITY_ROUTE &&
            path !== "/v1/interests/subscribe" &&
            path !== ASKS_ROUTE &&
            !answersRead.test(path)
        )
    ).toEqual([]);
    // What the worker is told once its wait is over: the reminding repeats, rather than this
    // being the last it hears until something arrives.
    expect(userText(turns[1] as Request)).toContain(STALL_WORK);
    expect(userText(turns[1] as Request)).toContain("handoff_complete");
    expect(userText(turns[1] as Request)).toContain("repeats at the end of every turn");
    expect(userText(turns[1] as Request)).not.toContain(
      "nothing more will be sent until a new event arrives"
    );
    expect(userText(turns[1] as Request)).not.toContain("written as text");
    const entries = readValue(phaseEntries);
    expect(stallCounts(entries)).toEqual([0, 1, 0]);
    expect(entries.at(-1)).toMatchObject({ state: "active", count: 0 });
    expect(settled.completions).toHaveLength(1);
    // And no reminder follows the third turn: the report its settle sent names no live wake.
    expect(wakesAfter(settled, 3)).toEqual([]);
    // The wait itself, on the pane's own records, never the test's clock: the WAITING settle
    // writes its entry (state `waiting`) before it arms the reminder, and the reminder writes the
    // entry that counts it (count 1) only once its timer has fired and its question of what the
    // claim owes answered, so the host's stamps on the two are at least the wait apart. A timer
    // fires no sooner than its delay and both stamps are the pane's own clock, so load only moves
    // them further apart; a host `setTimeout` that fired early is what brings them closer.
    const records = readValue(phaseRecords);
    const waiting = records.findIndex((record) => entryField(record.data, "state") === "waiting");
    const reminded = records.findIndex(
      (record, index) => index > waiting && entryField(record.data, "count") === 1
    );
    expect(waiting).toBeGreaterThanOrEqual(0);
    expect(reminded).toBeGreaterThan(waiting);
    expect(
      (records[reminded]?.at ?? Number.NaN) - (records[waiting]?.at ?? Number.NaN)
    ).toBeGreaterThanOrEqual(waitMs);
  },
  COLD_PANE_GUARD_MS
);

/**
 * The whole action of the case below: runs its implementer pane at `reminderMs` between reminders,
 * whose listener refuses the first architect notice and takes the second, until the notice the
 * listener took, the completion, the reply to its tool result and the report that the reminder
 * its settle armed was cleared, and reads what the stand-in held. It asserts nothing.
 */
async function observeArchitectNotice(run: OmpNatsRun, reminderMs: number): Promise<SettledStall> {
  let publishes = 0;
  const pane = await stallPane(
    run,
    [
      [{ type: "text", text: "Pushed the change." }],
      [{ type: "text", text: "Still pushing." }],
      [{ type: "text", text: "The architect has not answered my question yet." }],
      [{ type: "tool_use", name: "legion", input: { op: "read_record", issue: "STALL-2" } }],
      [{ type: "text", text: "The record still says implementing." }],
      [
        {
          type: "tool_use",
          name: "legion",
          input: { op: "handoff_complete", summary: "Stall proof done." },
        },
      ],
      [{ type: "text", text: "Reported." }],
    ],
    {
      env: { LEGION_STALL_REMINDER_MS: String(reminderMs), LEGION_STALL_ARCHITECT_AFTER: "2" },
      // The reminders after the first come on the pane's own timer, each after its run has
      // settled, so the run ends on the turn the completion leads to, once the listener has
      // taken the notice. That turn's settle arms one more reminder, whose timer asks the daemon
      // when it is due: the completion made the daemon answer that nothing is owed, so the
      // timer sends nothing, clears the wake and reports that it did, and the case settles on
      // that report.
      settledWhen: {
        what: "the notice the listener took, the completion, the reply to its tool result, and the report that the reminder its settle armed was cleared",
        done: (progress) =>
          calls(progress, "/v1/messages/publish") >= 2 &&
          calls(progress, COMPLETE_ROUTE) >= 1 &&
          progress.turns().length >= 7 &&
          wakeClearedAfter(progress, 7),
      },
      // No live session holds the architect's role the first time, as the listener answers
      // while that architect is between sessions; the second is taken.
      answer: (url) => {
        if (url.pathname !== "/v1/messages/publish") return undefined;
        publishes += 1;
        return publishes === 1
          ? Response.json({ reason: "unclaimed" }, { status: 404 })
          : undefined;
      },
    }
  );
  return settledStall(pane);
}

test.skipIf(skip)(
  "a run of unanswered reminders tells the issue's architect over Envoy, retried under its own key until the listener takes it, and never again",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    /** The pace of the reminders after a run's first. */
    const reminderMs = 500;
    const settled = await observeAction(
      {
        file: THIS_FILE,
        name: "a run of unanswered reminders tells the issue's architect over Envoy, retried under its own key until the listener takes it, and never again",
      },
      () => observeArchitectNotice(run, reminderMs)
    );

    const notices = settled.publishes;
    expect(notices).toHaveLength(2);
    // The refused notice is sent again under the key it was minted with, so a listener that took
    // one whose answer was lost does not deliver it twice.
    expect(notices[1]?.idempotency_key).toBe(String(notices[0]?.idempotency_key));
    // The stand-in's owed answer names no architect as the claim's owner, so the tree's architect
    // is told.
    expect(notices[1]?.topic).toBe("notifications.role.legion-stall-stall-1-architect");
    expect(String(notices[1]?.message)).toContain("STALL-2");
    // The notice names the work the daemon answered was owed.
    expect(String(notices[1]?.message)).toContain(
      `its turns keep ending with ${STALL_WORK} still owed`
    );
    expect(String(notices[1]?.message)).toContain(
      "The architect has not answered my question yet."
    );
    expect(JSON.parse(String(notices[1]?.payload))).toMatchObject({
      issue: "STALL-2",
      role: "implementer",
      work: STALL_WORK,
      reminders: 3,
    });
    // The worker then called a tool, which put the count back to zero: the reminder after it is
    // a run's first again, so it told the architect nothing.
    expect(settled.turns()).toHaveLength(7);
    expect(settled.completions).toHaveLength(1);
    // The seventh turn's settle arms the next reminder's timer, at the reminders' pace: the fifth
    // turn's settle continued this run (`continued` in pi-shared's phase-reminder.ts), and the
    // sixth turn's tool call put the count back to zero but not that, so the run's next reminder
    // is the timer's, which asks the daemon what is owed only when it is due. Its settle's activity
    // report names that wake: the reminders' pace, less what the pane did between arming it and
    // reporting, and not the longer wait a WAITING line buys.
    const wakes = wakesAfter(settled, 7);
    expect(wakes.length).toBeGreaterThan(0);
    for (const wake of wakes) expect(wake).toBeLessThanOrEqual(reminderMs);
    // And that reminder is never sent: the timer's question was answered that nothing is owed,
    // since the completion has landed, so it cleared the wake and reported no wake at all
    // (`armReminder` in phase-reminder.ts), which leaves no timer to remind the worker; the
    // seventh turn is the last.
    expect(settled.owedAnswers.at(-1)).toEqual(OWES_NOTHING);
    expect(wakeReportsAfter(settled, 7).at(-1)).toBeNull();
  },
  COLD_PANE_GUARD_MS
);

/**
 * The whole action of the case below: runs its implementer pane, whose third turn makes a real
 * tool call between reminders and whose sixth ends on a WAITING line, until the pane reports the
 * wake that line armed, and reads what the stand-in held and the transcript's phase-stall entries
 * with and without the host's stamps. It asserts nothing.
 */
async function observeToolCallResets(run: OmpNatsRun): Promise<SettledRecords> {
  const pane = await stallPane(
    run,
    [
      [{ type: "text", text: "Pushed." }],
      [{ type: "text", text: "Still pushing." }],
      // The timer's reminder is answered with a real tool call: the worker is working.
      [{ type: "tool_use", name: "bash", input: { command: "echo ran" } }],
      [{ type: "text", text: "Ran the check." }],
      [{ type: "text", text: "Nothing new." }],
      [{ type: "text", text: "WAITING: CI on the pull request." }],
    ],
    {
      env: {
        LEGION_STALL_REMINDER_MS: "500",
        LEGION_STALL_ARCHITECT_AFTER: "3",
        LEGION_STALL_WAITING_MS: "600000",
      },
      // The reminders come on the pane's own timer, each after its run has settled, so the run
      // ends on the sixth turn, whose WAITING line arms the next reminder ten minutes ahead, and
      // the case settles once the pane has reported that wake.
      settledWhen: {
        what: "the sixth turn, and the activity report of the wake its WAITING line armed",
        done: (progress) => wakesAfter(progress, 6).length > 0,
      },
    }
  );
  return {
    settled: settledStall(pane),
    phaseEntries: await paneRead(pane.phaseEntries()),
    phaseRecords: await paneRead(pane.phaseRecords()),
  };
}

test.skipIf(skip)(
  "a real tool call between reminders puts the count back to zero, so the architect of a working worker is not told",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, phaseEntries, phaseRecords } = await observeAction(
      {
        file: THIS_FILE,
        name: "a real tool call between reminders puts the count back to zero, so the architect of a working worker is not told",
      },
      () => observeToolCallResets(run)
    );

    expect(settled.turns()).toHaveLength(6);
    // Two reminders, the tool call putting the count back to zero, then two more: never three
    // unanswered in a row, so the threshold is never reached.
    expect(stallCounts(readValue(phaseEntries))).toEqual([0, 1, 2, 0, 1, 2]);
    expect(settled.publishes).toEqual([]);
    // And the sixth turn's WAITING line holds off a seventh: the only wake the pane armed after
    // that turn, as its own activity reports name it, is the ten minutes the line bought, not the
    // half second between reminders. A report names only a live timer (`phaseWake`), and the
    // pane's moment and the wake it names are the wait apart, less what the pane did between
    // arming and reporting - two reads of its clock a loaded pod can put any time apart, so the
    // row reads no slack between them: a wake past five minutes is the ten-minute wait, and the
    // reminder's half second, the defect this reads, is far below it.
    const wakes = wakesAfter(settled, 6);
    expect(wakes.length).toBeGreaterThan(0);
    for (const wake of wakes) {
      expect(wake).toBeGreaterThan(300_000);
      expect(wake).toBeLessThanOrEqual(600_000);
    }
    expect(entryField(readValue(phaseRecords).at(-1)?.data, "state")).toBe("waiting");
  },
  COLD_PANE_GUARD_MS
);

/**
 * The whole action of the case below: runs its implementer pane against a daemon that answers the
 * claim owes nothing, until the owed check after the prompt's turn, and reads what the stand-in
 * held and the transcript's phase-stall entries. It asserts nothing.
 */
async function observeOwesNothing(run: OmpNatsRun): Promise<SettledEntries> {
  const pane = await stallPane(
    run,
    // A second reply is scripted so a turn that should not happen shows up as a turn rather
    // than as the gateway's "no reply scripted" refusal.
    [
      [{ type: "text", text: "I completed this from the shell." }],
      [{ type: "text", text: "Understood." }],
    ],
    {
      // The owed check runs in `session_stop`, whose follow-up the host starts under the same
      // run (the first case's three turns in one run), so the host ending the run after its one
      // turn is its own word that the check started no continuation.
      settledWhen: {
        what: "the owed check that answered nothing is owed, after the prompt's turn",
        done: (progress) => calls(progress, OWED_ROUTE) >= 1 && progress.turns().length >= 1,
      },
      answer: (url) =>
        url.pathname === "/legion/v1/claims/owed" ? Response.json(OWES_NOTHING) : undefined,
    }
  );
  return { settled: settledStall(pane), phaseEntries: await paneRead(pane.phaseEntries()) };
}

test.skipIf(skip)(
  "a worker the daemon says owes nothing is reminded of nothing: its run settles where it is",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, phaseEntries } = await observeAction(
      {
        file: THIS_FILE,
        name: "a worker the daemon says owes nothing is reminded of nothing: its run settles where it is",
      },
      () => observeOwesNothing(run)
    );

    // One turn, the prompt's own, and no second: the daemon answered that the claim owes
    // nothing, so `session_stop` ran no continuation at all.
    expect(settled.turns()).toHaveLength(1);
    expect(daemonRoutes(settled)).toContain("/legion/v1/claims/owed");
    expect(settled.publishes).toEqual([]);
    expect(settled.completions).toEqual([]);
    // Nothing was put in front of the worker, so nothing was counted.
    expect(stallCounts(readValue(phaseEntries))).toEqual([0]);
    // And no timer carries one: the report the turn's settle sent names no live wake.
    expect(wakesAfter(settled, 1)).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

/** What the case whose daemon stops the reminders took of its settled pane: what its stand-in
 * held, how often the pane asked what the claim owes, and its transcript's phase-stall entries. */
interface OwedAsked extends SettledEntries {
  /** How many times the pane asked the stand-in what the claim owes. */
  readonly asked: number;
}

/**
 * The whole action of the case below: runs its implementer pane against a daemon that answers the
 * first owed question that the claim owes and every later one that it owes nothing, until the
 * timer's owed check after the continuation reminder's turn and the report that it cleared the
 * wake, and reads what the stand-in held, how often the pane asked and the transcript's
 * phase-stall entries. It asserts nothing.
 */
async function observeOwedStops(run: OmpNatsRun): Promise<OwedAsked> {
  let asked = 0;
  const pane = await stallPane(
    run,
    [
      [{ type: "text", text: "Pushed the change." }],
      [{ type: "text", text: "Still pushing." }],
      [{ type: "text", text: "A turn that should never start." }],
    ],
    {
      env: { LEGION_STALL_REMINDER_MS: "500" },
      // The timer fires once the second run has settled, and its owed check is the stand-in's
      // second owed answer. A timer whose check decides not to remind clears its wake and
      // reports that it did (`armReminder` in pi-shared's phase-reminder.ts), so that report is
      // the pane's own word that the reminder was dropped and that no timer is left to send one.
      settledWhen: {
        what: "the timer's owed check after the continuation reminder's turn, and the report that it cleared the wake",
        done: (progress) =>
          asked >= 2 && progress.turns().length >= 2 && wakeClearedAfter(progress, 2),
      },
      answer: (url) => {
        if (url.pathname !== "/legion/v1/claims/owed") return undefined;
        asked += 1;
        // The first question is the continuation reminder's own; by the timer's the daemon's
        // record has moved on.
        return Response.json(asked === 1 ? { owes: true, work: STALL_WORK } : OWES_NOTHING);
      },
    }
  );
  return {
    settled: settledStall(pane),
    asked,
    phaseEntries: await paneRead(pane.phaseEntries()),
  };
}

test.skipIf(skip)(
  "a daemon that answers between reminders that the claim owes nothing stops them: the reminder its timer carried is never sent",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, asked, phaseEntries } = await observeAction(
      {
        file: THIS_FILE,
        name: "a daemon that answers between reminders that the claim owes nothing stops them: the reminder its timer carried is never sent",
      },
      () => observeOwedStops(run)
    );

    // Two turns: the prompt's and the continuation reminder's. The timer the second settle armed
    // was answered that nothing is owed, sent the reminder it carried to nobody, and reported that
    // no reminder is due: the second turn's settle reported the reminders' half second, and the
    // last report names no wake.
    expect(settled.turns()).toHaveLength(2);
    expect(asked).toBe(2);
    expect(settled.publishes).toEqual([]);
    const entries = readValue(phaseEntries);
    expect(stallCounts(entries)).toEqual([0, 1]);
    expect(entries.at(-1)).toMatchObject({ state: "active", count: 1 });
    const wakes = wakesAfter(settled, 2);
    expect(wakes.length).toBeGreaterThan(0);
    for (const wake of wakes) expect(wake).toBeLessThanOrEqual(500);
    expect(wakeReportsAfter(settled, 2).at(-1)).toBeNull();
  },
  COLD_PANE_GUARD_MS
);

/**
 * The whole action of the case below: runs its implementer pane against a daemon its proxy cannot
 * reach, whose turn ends on a WAITING line, until its settle leaves no wake, and reads what the
 * stand-in held and the transcript's phase-stall entries. It asserts nothing.
 */
async function observeDaemonUnreachable(run: OmpNatsRun): Promise<SettledEntries> {
  const pane = await stallPane(
    run,
    [
      [{ type: "text", text: "WAITING: the daemon to come back." }],
      [{ type: "text", text: "A turn that should never start." }],
    ],
    {
      env: { LEGION_STALL_WAITING_MS: "500" },
      settledWhen: SETTLED_WITH_NO_WAKE,
      answer: (url) =>
        url.pathname === "/legion/v1/claims/owed"
          ? new Response("upstream connect error", { status: 503 })
          : undefined,
    }
  );
  return { settled: settledStall(pane), phaseEntries: await paneRead(pane.phaseEntries()) };
}

// Where the daemon's answer does not arrive the worker is reminded of nothing (`UNREAD_CHECK` in
// packages/pi-shared/src/phase-reminder.ts): a stalled worker is sent its task again by the
// daemon's own silence sweep. The stand-in answers `claims/owed` as a proxy does for a daemon it
// cannot reach: a 503 whose body is not the daemon's (`daemonUnreachable` in
// packages/pi-shared/src/daemon-client.ts). The worker's WAITING reply arms a timer, whose read
// fails as well: the timer clears the wake it armed, and the session reports at once that no
// reminder is due, so no wake past its time holds the pod from its idle release.
test.skipIf(skip)(
  "with the daemon unreachable the worker is reminded of nothing, and its session reports no reminder wake",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, phaseEntries } = await observeAction(
      {
        file: THIS_FILE,
        name: "with the daemon unreachable the worker is reminded of nothing, and its session reports no reminder wake",
      },
      () => observeDaemonUnreachable(run)
    );

    // One turn, the prompt's own: the timer the WAITING reply armed asked the daemon, read no
    // answer, and sent nothing.
    expect(settled.turns()).toHaveLength(1);
    expect(daemonRoutes(settled)).toContain("/legion/v1/claims/owed");
    expect(settled.publishes).toEqual([]);
    expect(stallCounts(readValue(phaseEntries))).toEqual([0]);

    // The settle reported the wake the WAITING reply armed, and the timer, once its read failed,
    // reported that no reminder is due.
    const reports = settled.requests
      .filter((request) => request.path === ACTIVITY_ROUTE)
      .map((request) => request.body);
    expect(reports).toContainEqual(
      expect.objectContaining({
        activity: expect.objectContaining({ phase: { nextReminderAt: expect.any(String) } }),
      })
    );
    expect(reports.at(-1)).toMatchObject({ activity: { phase: { nextReminderAt: null } } });
  },
  COLD_PANE_GUARD_MS
);

// Both sides on a real Oh My Pi (dispatch://INFRA-2746/spec#b-r3, #b-r5, #b-r8): a role that owes
// nothing ends its turns with no reminder, and its architect is told nothing, in each shape in
// which INFRA's finished roles were reminded at every turn end, while the control above, a role
// whose phase is current and whose work is undone, is still reminded. In every row the stand-in
// daemon answers what the claim owes from its record (`owedOf`), which the row sets and moves as
// the daemon would, and it answers late a read of the issue's record that the pane's own calls do
// not explain (`RECORD_ANSWER_MS`), so a reminder that read the record would show as such a read,
// answered past the owed read's bound as INFRA's daemon answered it.

/** The limits the both-sides rows run on: the reminder after a reminder and the wait a WAITING
 * reply buys each last half a second, and the architect is told at the second reminder of a run,
 * the least the limit takes. So a reminder, a timer's reminder or an architect notice that a row
 * earned would come within a second of the settle that earned it, before the timer that carried it
 * could report its wake cleared (`SETTLED_WITH_NO_WAKE`). */
const QUICK_LIMITS = {
  LEGION_STALL_REMINDER_MS: "500",
  LEGION_STALL_WAITING_MS: "500",
  LEGION_STALL_ARCHITECT_AFTER: "2",
};

/** The worker's completion: the `legion` tool's `handoff_complete`. */
const COMPLETE: Reply = [
  {
    type: "tool_use",
    name: "legion",
    input: { op: "handoff_complete", summary: "Stall proof done." },
  },
];

/** Scripted after a row's last expected turn, so a turn that should not happen shows up as a turn
 * rather than as the gateway's "no reply scripted" refusal. */
const NEVER: Reply = [{ type: "text", text: "A turn that should never start." }];

/** What the daemon tells a role's next process of the let-go that ended its last one while it was
 * in no turn (`RelaunchSentence`, packages/daemon/internal/supervise/relaunch.go): the prompt a
 * role relaunched with no task is given. */
function relaunched(cause: string): string {
  return (
    `Your previous process ended because ${cause}. You were not in a turn then. ` +
    "No result of that work will come to you. Your transcript does not say so. " +
    "Before you start any of that work again, check what it already did."
  );
}

/** The update round the daemon asks STALL-2's roles about: a pod round (`PodRound`,
 * packages/daemon/internal/supervise/machine.go). */
const UPDATE_ROUND = "pod:5b2e9d41-7c3a-4f0e-9a61-2d8c4b7e1f03";

/** The daemon's ask of that round, as it publishes it to each role's topic (`UpdateTask`,
 * packages/daemon/internal/supervise/table.go). */
const UPDATE_ASK = [
  "The daemon must replace the pod that runs this issue's roles. The reasons are: the worker image changed.",
  "",
  `The round is ${UPDATE_ROUND}. The round ends at 2026-11-19T20:30:00Z (UTC). When the round ends, the daemon deletes the pod and the disk. The disk holds your workspace. Only your own push keeps your work. Work that you do not push before the pod goes is lost.`,
  "",
  "If every role answers, the round can end before that moment. The round then ends when no role is in a turn. If a role does not answer, the round still ends at 2026-11-19T20:30:00Z. A turn in progress does not delay that moment.",
  "",
  "This message can arrive while you are in a turn. Do these three steps now:",
  "",
  "1. Push every commit that you want to keep to this issue's branch.",
  `2. Call the \`legion\` tool with op: "ready_for_update" and round: "${UPDATE_ROUND}".`,
  "3. End your turn.",
  "",
  'If your `legion` tool has no "ready_for_update" operation, do step 1 now. Then end your turn. The round ends at 2026-11-19T20:30:00Z whatever you do.',
  "",
  "These things go with the pod when the round ends:",
  "",
  "- The turn that is in progress.",
  "- The background jobs of that turn.",
  "- Each commit and each file that you did not push.",
  "- The pod's test database.",
  "- The pod's caches.",
  "",
  "The daemon starts your process again on the new pod, in this same session. The daemon holds your next task until your process runs again. Do not start new work now.",
].join("\n");

/** The daemon's task for the implementer of STALL-2, released and woken by a message on its role
 * topic (`WakeTask` with `pods.WakeRoleMessage`, packages/daemon/internal/workflow/wake.go, which
 * names the role's claim): a start that names no phase, so it is no work of any phase. */
const ROLE_MESSAGE_WAKE =
  "Your issue's pod had been released while it was idle, and this wake brought it back. " +
  "Your session, your workspace and any work you had not pushed are as you left them. " +
  "The wake is a message somebody published to your role topic (legion-stall-stall-2-implementer) " +
  "while your pod was gone. Envoy keeps a role message for one hour: a message kept for your role " +
  "reaches this session as an Envoy card that shows kept_at, possibly before this task, unless its " +
  "hour ended before you came back, and Envoy tells its sender when it drops one. " +
  "A message sent with keep: false is not kept, and its sender sends it again.";

/**
 * Pushes one commit to `legion/STALL-2` at `origin` from a clone of its own, as another role of
 * the issue pushes from its own checkout: a child of the branch's tip, made as the pane's
 * identity. Answers the commit it pushed.
 */
async function pushAsAnotherRole(origin: string): Promise<string> {
  const scratch = path.dirname(origin);
  const clone = path.join(scratch, "another-role");
  const binary = await gitBinary(scratch);
  const env = {
    PATH: process.env.PATH ?? "",
    ...versionControlEnvironment(path.join(scratch, "fixture-home")),
    ...PANE_IDENTITY,
  };
  await runTool(binary, scratch, env, [
    "clone",
    "--quiet",
    "--branch",
    "legion/STALL-2",
    origin,
    clone,
  ]);
  await writeFile(path.join(clone, "test_main.py"), "import main\n");
  const gitArgs = [
    "-c",
    `user.name=${PANE_IDENTITY.JJ_USER}`,
    "-c",
    `user.email=${PANE_IDENTITY.JJ_EMAIL}`,
  ];
  await runTool(binary, clone, env, [...gitArgs, "add", "test_main.py"]);
  await runTool(binary, clone, env, [...gitArgs, "commit", "--quiet", "-m", "test: the stall"]);
  await runTool(binary, clone, env, [
    ...gitArgs,
    "push",
    "--quiet",
    "origin",
    "HEAD:legion/STALL-2",
  ]);
  return runTool(binary, clone, env, ["rev-parse", "HEAD"]);
}

/** The `dispatch` command's own source, which a pane runs with bun: the plugin's `bin/dispatch`
 * runs the bundle a build makes, and a checkout holds none. */
const DISPATCH_CLI = path.resolve(import.meta.dir, "../../envoy-client/bin/dispatch.ts");

/**
 * The whole action of the case below: runs its implementer pane while STALL-2 stands in testing,
 * its completion refused HANDOFF_NOT_CURRENT_PHASE, then relays a message on its role topic,
 * until the last run settles with no wake, and reads what the stand-in held and the transcript
 * reads of a role that owes nothing. It asserts nothing.
 */
async function observeRefusedCompletion(run: OmpNatsRun): Promise<SettledNothing> {
  const pane = await stallPane(
    run,
    [
      COMPLETE,
      [
        {
          type: "text",
          text: "The daemon refused the completion HANDOFF_NOT_CURRENT_PHASE.\nWAITING: the daemon to send my next task.",
        },
      ],
      [{ type: "text", text: "WAITING: the daemon to send my next task." }],
      NEVER,
    ],
    {
      record: { phase: "testing", completionPhase: "implementing" },
      complete: refuseNotCurrentPhase,
      env: QUICK_LIMITS,
      settledWhen: SETTLED_WITH_NO_WAKE,
      prompt: [
        "Implement STALL-2.",
        (scene) => scene.roleMessage("The tester has taken STALL-2 and runs its tests now."),
      ],
    }
  );
  return { settled: settledStall(pane), reads: await readReminders(pane) };
}

// INFRA-4567's implementer, whose second completion was refused: STALL-2 stands in testing, which
// the implementer does not work, so the daemon refuses its completion HANDOFF_NOT_CURRENT_PHASE
// and answers that it owes nothing. The turn after the refusal ends with a WAITING line, and so
// does the turn an Envoy message starts: each buys a wait of half a second, and each wait ends
// with the daemon asked again and nothing sent.
test.skipIf(skip)(
  "a role whose completion was refused HANDOFF_NOT_CURRENT_PHASE is reminded of nothing, and its WAITING lines after it change nothing",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, reads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a role whose completion was refused HANDOFF_NOT_CURRENT_PHASE is reminded of nothing, and its WAITING lines after it change nothing",
      },
      () => observeRefusedCompletion(run)
    );

    // Three turns: the completion's, the reply to its refusal, and the Envoy message's.
    expect(settled.turns()).toHaveLength(3);
    expect(settled.completions).toHaveLength(1);
    expect(settled.toolResults).toContainEqual(
      expect.objectContaining({
        is_error: true,
        text: expect.stringContaining("HANDOFF_NOT_CURRENT_PHASE"),
      })
    );
    // Each WAITING line's wait ended with the daemon asked what the claim owes, and both times it
    // answered nothing.
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  COLD_PANE_GUARD_MS
);

/** What the role whose head another role pushed took of its pane: the commit the other role
 * pushed, what origin's `legion/STALL-2` names once the pane's life had ended, and what the pane
 * left. */
interface HeadPushed extends SettledNothing {
  /** The commit the other role pushed to `legion/STALL-2`. */
  readonly pushed: string;
  /** What `git rev-parse` answered for origin's `refs/heads/legion/STALL-2`, or the error it
   * threw. */
  readonly originHead: PaneRead<string>;
}

/**
 * The whole action of the case below: runs its implementer pane, whose completion is taken, then
 * pushes a commit to `legion/STALL-2` as another role and relays a message on its role topic,
 * until the last run settles with no wake, and reads what the stand-in held, the commit origin's
 * branch names and the transcript reads of a role that owes nothing. It asserts nothing.
 */
async function observeHeadPushedByAnother(run: OmpNatsRun): Promise<HeadPushed> {
  let origin = "";
  let pushed = "";
  const pane = await stallPane(
    run,
    [
      COMPLETE,
      [{ type: "text", text: "Completed STALL-2." }],
      [call("bash", { command: "jj git fetch" })],
      [{ type: "text", text: "The tester's commit is on legion/STALL-2; it is the tester's." }],
      NEVER,
    ],
    {
      env: QUICK_LIMITS,
      settledWhen: SETTLED_WITH_NO_WAKE,
      prompt: [
        "Implement STALL-2.",
        async (scene) => {
          origin = scene.origin;
          pushed = await pushAsAnotherRole(scene.origin);
          await scene.roleMessage("I pushed a test of the change to legion/STALL-2.");
        },
      ],
    }
  );
  const settled = settledStall(pane);
  const originHead = await paneRead(
    gitBinary(path.dirname(origin)).then((git) =>
      runTool(git, origin, undefined, [
        "--git-dir",
        origin,
        "rev-parse",
        "refs/heads/legion/STALL-2",
      ])
    )
  );
  return { settled, pushed, originHead, reads: await readReminders(pane) };
}

// INFRA-3082's tester and reviewer: a role's completion was taken, STALL-2 moved on to testing,
// and then the tester pushed to `legion/STALL-2` from its own checkout and told the implementer
// so on its role topic. The implementer reads the new head and ends its turn.
test.skipIf(skip)(
  "a role whose completion is recorded while another role pushes the head is reminded of nothing and its architect is told nothing",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, pushed, originHead, reads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a role whose completion is recorded while another role pushes the head is reminded of nothing and its architect is told nothing",
      },
      () => observeHeadPushedByAnother(run)
    );

    // Four turns: the completion's, the reply to it, and the two of the Envoy message's run.
    expect(settled.turns()).toHaveLength(4);
    expect(settled.completions).toHaveLength(1);
    // The head moved after the completion was taken: the branch at origin is the other role's
    // commit, and not the one the completion named.
    expect(pushed).not.toBe(settled.pushedTip);
    expect(readValue(originHead)).toBe(pushed);
    // Both runs ended with the daemon asked what the claim owes, and both times it answered
    // nothing: the completion had moved STALL-2 on to testing.
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  COLD_PANE_GUARD_MS
);

/**
 * The whole action of the case below: runs its tester pane while `record` stands in testing, the
 * daemon moving it back to implementing between the turn's two tool calls, then relays a card on
 * its role topic, until the last run settles with no wake, and reads what the stand-in held and
 * the transcript reads of a role that owes nothing. It asserts nothing.
 */
async function observeMovedOutInTurn(
  run: OmpNatsRun,
  record: StallRecord
): Promise<SettledNothing> {
  const pane = await stallPane(
    run,
    [
      [call("bash", { command: "echo ran the suite" })],
      // The move lands while the turn runs, between its two tool calls.
      () => {
        record.phase = "implementing";
        return [call("bash", { command: "echo read the results" })];
      },
      [{ type: "text", text: "The suite passed; the test report comes next." }],
      [
        {
          type: "text",
          text: "STALL-2 is back in implementing: its testing waits for the change.",
        },
      ],
      NEVER,
    ],
    {
      role: "tester",
      record,
      env: QUICK_LIMITS,
      settledWhen: SETTLED_WITH_NO_WAKE,
      prompt: [
        "Test STALL-2.",
        (scene) =>
          scene.roleMessage(
            "STALL-2 went back to implementing: the architect asked for a change first."
          ),
      ],
    }
  );
  return { settled: settledStall(pane), reads: await readReminders(pane) };
}

// INFRA-4337's tester: the daemon moves STALL-2 back to implementing while the tester's turn runs
// (the move a hold, an architect or a review makes), so the owed answer the tester's turn end reads
// is nothing, though it owed its testing phase when the turn began. Then the daemon's card on the
// tester's role topic starts one more turn.
test.skipIf(skip)(
  "a tester the daemon moves out of its phase while in a turn is reminded of nothing at its next turn end, with no handoff_complete call",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const record: StallRecord = { phase: "testing", completionPhase: "testing" };
    const run = setup();
    const { settled, reads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a tester the daemon moves out of its phase while in a turn is reminded of nothing at its next turn end, with no handoff_complete call",
      },
      () => observeMovedOutInTurn(run, record)
    );

    // Four turns: the three of the task's run, and the card's.
    expect(settled.turns()).toHaveLength(4);
    expect(settled.completions).toEqual([]);
    // The task's run ended after the move, and so did the card's: the daemon was asked at each end,
    // and both times it answered nothing.
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  COLD_PANE_GUARD_MS
);

/** What the reviewer that moved its issue back took of its pane: the phase the stand-in's record
 * stood in once the pane's life had ended, and what the pane left. */
interface MovedBack extends SettledNothing {
  /** The phase the stand-in's record of STALL-2 stood in once the pane's life had ended. */
  readonly phase: LegionPhase;
}

/**
 * The whole action of the case below: runs its reviewer pane while `record` stands in reviewing,
 * whose own `request_backward_move` sends STALL-2 back to implementing, until its run settles with
 * no wake, and reads what the stand-in held, the phase `record` then stands in and the transcript
 * reads of a role that owes nothing. It asserts nothing.
 */
async function observeBackwardMove(run: OmpNatsRun, record: StallRecord): Promise<MovedBack> {
  const pane = await stallPane(
    run,
    [
      [call("bash", { command: "cat main.py" })],
      [
        {
          type: "tool_use",
          name: "legion",
          input: {
            op: "request_backward_move",
            to: "implementing",
            reason: "main.py prints the wrong word.",
          },
        },
      ],
      [
        {
          type: "text",
          text: "Sent STALL-2 back to implementing: main.py prints the wrong word.",
        },
      ],
      NEVER,
    ],
    {
      role: "reviewer",
      record,
      env: QUICK_LIMITS,
      settledWhen: SETTLED_WITH_NO_WAKE,
      prompt: "Review STALL-2.",
    }
  );
  return { settled: settledStall(pane), phase: record.phase, reads: await readReminders(pane) };
}

// OSSV-732's reviewer: the reviewer reads the change, finds it wrong and sends STALL-2 back to
// implementing with its own `request_backward_move`, which the daemon takes. It made no
// completion call, and from the move on the daemon answers that it owes nothing.
test.skipIf(skip)(
  "a reviewer whose own request_backward_move moved the issue back is reminded of nothing",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const record: StallRecord = { phase: "reviewing", completionPhase: "reviewing" };
    const run = setup();
    const { settled, phase, reads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a reviewer whose own request_backward_move moved the issue back is reminded of nothing",
      },
      () => observeBackwardMove(run, record)
    );

    expect(settled.turns()).toHaveLength(3);
    expect(settled.completions).toEqual([]);
    expect(
      settled.requests
        .filter((request) => request.path === "/legion/v1/phase/backward")
        .map((request) => request.body.to)
    ).toEqual(["implementing"]);
    expect(phase).toBe("implementing");
    // The run's end asked the daemon once, after the move, and it answered nothing.
    expect(settled.owedAnswers).toEqual([OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  COLD_PANE_GUARD_MS
);

/** What the relaunched role took of its pane: the phase the stand-in's record stood in once the
 * first life had ended, before the second began, and what both lives left. */
interface Relaunched extends SettledNothing {
  /** The phase the stand-in's record of STALL-2 stood in once the first life had ended. */
  readonly firstLifePhase: LegionPhase;
}

/**
 * The whole action of the case below: runs its planner pane, whose first life completes planning,
 * until that life settles with no wake, reads the phase `record` then stands in, runs the second
 * life over the same transcript with the daemon's relaunch prompt until it settles with no wake,
 * and reads what the stand-in held and the transcript reads of a role that owes nothing. It
 * asserts nothing.
 */
async function observeRelaunched(run: OmpNatsRun, record: StallRecord): Promise<Relaunched> {
  const pane = await stallPane(run, [COMPLETE, [{ type: "text", text: "Planned STALL-2." }]], {
    role: "planner",
    record,
    env: QUICK_LIMITS,
    settledWhen: SETTLED_WITH_NO_WAKE,
    prompt: "Plan STALL-2.",
  });
  const firstLifePhase = record.phase;

  await pane.resume(
    [
      [call("bash", { command: "jj log -r @- --no-graph -T description" })],
      [{ type: "text", text: "My plan stands, and nothing of planning is open." }],
      NEVER,
    ],
    [relaunched("role planner reports generation 5 exited (code 1)")]
  );
  return { firstLifePhase, settled: settledStall(pane), reads: await readReminders(pane) };
}

// INFRA-1253's planner, and INFRA-4567's implementer on the other side of the same cause: a role
// whose completion was taken and moved its issue on is relaunched, and its new process ends turns
// in which the issue stands in a phase of another role. The first life completes planning, which
// moves STALL-2 on to implementing. The second is a fresh Oh My Pi over the same transcript
// (`pane.resume`), its claim registered again, which holds the planner's claim while STALL-2
// stands in implementing: the stand-in answers that it owes nothing from that fact alone.
test.skipIf(skip)(
  "a finished role relaunched over its transcript is reminded of nothing",
  async () => {
    useRowGuard(TWO_LIFE_GUARD_MS);
    const record: StallRecord = { phase: "planning", completionPhase: "planning" };
    const run = setup();
    const { firstLifePhase, settled, reads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a finished role relaunched over its transcript is reminded of nothing",
      },
      () => observeRelaunched(run, record)
    );
    expect(firstLifePhase).toBe("implementing");

    // Two processes, each of which registered its claim: the first life and the relaunch.
    expect(
      settled.requests.filter((request) => request.path === "/legion/v1/claims/register")
    ).toHaveLength(2);
    // Four turns: two in each life.
    expect(settled.turns()).toHaveLength(4);
    expect(settled.completions).toHaveLength(1);
    // Each life's run ended with the daemon asked what the claim owes, and the answer was nothing
    // in both: the first after its completion moved STALL-2 on, the second in a process that had
    // seen no completion at all.
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  TWO_LIFE_GUARD_MS
);

/** What the replaced role took of its pane: the first life's requests, copied once that life had
 * ended, before the replacement began, and what both lives left. */
interface Replaced extends SettledNothing {
  /** Every request the stand-in served in the first life, copied once that life had ended. */
  readonly firstLifeRequests: readonly Request[];
}

/**
 * The whole action of the case below: runs its implementer pane, whose first life completes and
 * then answers the daemon's update round, until that life settles with no wake, copies the
 * requests the stand-in served, runs the replacement over the same transcript with the daemon's
 * relaunch prompt until it settles with no wake, and reads what the stand-in held and the
 * transcript reads of a role that owes nothing. It asserts nothing.
 */
async function observeUpdateRoundReplaced(run: OmpNatsRun): Promise<Replaced> {
  const pane = await stallPane(
    run,
    [
      COMPLETE,
      [{ type: "text", text: "Completed STALL-2." }],
      [
        {
          type: "tool_use",
          name: "legion",
          input: { op: "ready_for_update", round: UPDATE_ROUND },
        },
      ],
      [{ type: "text", text: "Everything of mine is pushed, and the daemon has my answer." }],
    ],
    {
      env: QUICK_LIMITS,
      settledWhen: SETTLED_WITH_NO_WAKE,
      prompt: ["Implement STALL-2.", (scene) => scene.roleMessage(UPDATE_ASK)],
    }
  );
  const firstLifeRequests = [...pane.requests];

  await pane.resume(
    [[{ type: "text", text: "STALL-2 stands in testing; nothing of it is mine to do." }], NEVER],
    [relaunched(`the daemon replaced the pod in update round ${UPDATE_ROUND}`)]
  );
  return { firstLifeRequests, settled: settledStall(pane), reads: await readReminders(pane) };
}

// A role whose completion was taken answers the daemon's update round in testing, a phase it does
// not work: it calls `ready_for_update` and ends its turn. The round replaces its process, and the
// replacement, a fresh Oh My Pi over the same transcript, is told of the relaunch and ends its
// turn with no reminder.
test.skipIf(skip)(
  "a role that answered an update round in a phase that is not current runs in the replacement process with no reminder, and its architect gets no notice",
  async () => {
    useRowGuard(TWO_LIFE_GUARD_MS);
    const run = setup();
    const { firstLifeRequests, settled, reads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a role that answered an update round in a phase that is not current runs in the replacement process with no reminder, and its architect gets no notice",
      },
      () => observeUpdateRoundReplaced(run)
    );
    expect(
      firstLifeRequests
        .filter((request) => request.path === "/legion/v1/claims/ready-for-update")
        .map((request) => request.body.round)
    ).toEqual([UPDATE_ROUND]);

    expect(
      settled.requests.filter((request) => request.path === "/legion/v1/claims/register")
    ).toHaveLength(2);
    // Five turns: the completion's run, the update ask's run, and the replacement's one turn.
    expect(settled.turns()).toHaveLength(5);
    expect(settled.completions).toHaveLength(1);
    // The answer to the round ended its turn in the wait the daemon ends, which asks nothing. The
    // completion's run and the replacement's turn each ended with the daemon asked, and both
    // times it answered nothing.
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  TWO_LIFE_GUARD_MS
);

/**
 * The whole action of the case below: runs its implementer pane, whose completion is taken, then
 * relays a message on its role topic and gives it the daemon's wake task, until the last run
 * settles with no wake, and reads what the stand-in held and the transcript reads of a role that
 * owes nothing. It asserts nothing.
 */
async function observeRoleTopicWake(run: OmpNatsRun): Promise<SettledNothing> {
  const pane = await stallPane(
    run,
    [
      COMPLETE,
      [{ type: "text", text: "Completed STALL-2." }],
      [{ type: "text", text: "Noted: the tester has STALL-2." }],
      [{ type: "text", text: "Nothing of STALL-2 is mine to do now." }],
      NEVER,
    ],
    {
      env: QUICK_LIMITS,
      settledWhen: SETTLED_WITH_NO_WAKE,
      prompt: [
        "Implement STALL-2.",
        (scene) => scene.roleMessage("Thank you for the change: the tester has STALL-2 now."),
        ROLE_MESSAGE_WAKE,
      ],
    }
  );
  return { settled: settledStall(pane), reads: await readReminders(pane) };
}

// INFRA-4567's implementer: its completion is taken and moves STALL-2 on to testing, and just
// after it a message on its role topic wakes it, as a released role's pod is woken: the kept
// message reaches the session as an Envoy card, and then the daemon's wake task arrives as a
// user message, a task that names no phase.
test.skipIf(skip)(
  "a finished role woken by a role-topic message after its accepted completion, holding a task with no phase, is reminded of nothing and its architect is told nothing",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, reads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a finished role woken by a role-topic message after its accepted completion, holding a task with no phase, is reminded of nothing and its architect is told nothing",
      },
      () => observeRoleTopicWake(run)
    );

    // Four turns: the completion's run, the card's and the wake task's.
    expect(settled.turns()).toHaveLength(4);
    expect(settled.completions).toHaveLength(1);
    // Each of the three runs ended with the daemon asked, and each time it answered nothing.
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  COLD_PANE_GUARD_MS
);

/**
 * The whole action of the case below: runs its implementer pane, whose completion is taken and
 * which then writes version 2 of its handoff record with `dispatch handoff-write`, its body
 * `body`, until its run settles with no wake, and reads what the stand-in held and the transcript
 * reads of a role that owes nothing. It asserts nothing.
 */
async function observeLateHandoffRecord(run: OmpNatsRun, body: string): Promise<SettledNothing> {
  const pane = await stallPane(
    run,
    [
      COMPLETE,
      [
        call("bash", {
          command: `printf '%s' '${body}' | ${process.execPath} ${DISPATCH_CLI} handoff-write --issue STALL-2 --phase implement --body-file -`,
        }),
      ],
      [{ type: "text", text: "Recorded version 2 of the implement handoff." }],
      NEVER,
    ],
    { env: QUICK_LIMITS, settledWhen: SETTLED_WITH_NO_WAKE }
  );
  return { settled: settledStall(pane), reads: await readReminders(pane) };
}

// A role whose completion was taken writes a handoff record of its phase after it, with the
// `dispatch handoff-write` command, in the same run: the record is newer than the completion, and
// the daemon answers that the claim owes nothing all the same.
test.skipIf(skip)(
  "a finished role that writes a handoff record after its accepted completion is reminded of nothing",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const body = JSON.stringify({
      schemaVersion: 1,
      phase: "implement",
      issue: "STALL-2",
      note: "the evidence the completion left out",
    });
    const run = setup();
    const { settled, reads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a finished role that writes a handoff record after its accepted completion is reminded of nothing",
      },
      () => observeLateHandoffRecord(run, body)
    );

    expect(settled.turns()).toHaveLength(3);
    expect(settled.completions).toHaveLength(1);
    // The write reached the stand-in Dispatch after the completion, as version 2 of the phase.
    const routes = settled.requests.map((request) => request.path);
    expect(routes.indexOf("/api/v1/issues/STALL-2/handoffs/implement")).toBeGreaterThan(
      routes.indexOf("/legion/v1/handoff/complete")
    );
    expect(settled.toolResults.map((result) => result.text)).toContainEqual(
      expect.stringContaining("Recorded the implement handoff of STALL-2, version 2")
    );
    expect(settled.owedAnswers).toEqual([OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  COLD_PANE_GUARD_MS
);

/**
 * The whole action of the case below: runs its planner pane while STALL-2 stands in implementing,
 * relaunched with no task and then asked for work on its role topic, until the last run settles
 * with no wake, and reads what the stand-in held and the transcript reads of a role that owes
 * nothing. It asserts nothing.
 */
async function observeFinishedPlannerWork(run: OmpNatsRun): Promise<SettledNothing> {
  const pane = await stallPane(
    run,
    [
      [{ type: "text", text: "My plan stands, and nothing of planning is open." }],
      [
        call("bash", {
          command: "printf '%s\\n' 'The parser change' 'The CI time' > plan-risks.md",
        }),
      ],
      [call("bash", { command: "cat plan-risks.md" })],
      [{ type: "text", text: "Wrote the plan's two open risks to plan-risks.md." }],
      NEVER,
    ],
    {
      role: "planner",
      record: { phase: "implementing", completionPhase: "planning" },
      env: QUICK_LIMITS,
      settledWhen: SETTLED_WITH_NO_WAKE,
      prompt: [
        relaunched("role planner reports generation 5 exited (code 1)"),
        (scene) =>
          scene.roleMessage(
            "From the architect: write the plan's two open risks to plan-risks.md for the implementer."
          ),
      ],
    }
  );
  return { settled: settledStall(pane), reads: await readReminders(pane) };
}

// INFRA-4011's planner: STALL-2 stands in implementing, long past its planning. The planner is
// relaunched with no task, and then its architect asks it on its role topic for a piece of work:
// it runs real tool calls and ends the turn.
test.skipIf(skip)(
  "a finished planner that ends a turn of work its architect asked for is reminded of nothing",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, reads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a finished planner that ends a turn of work its architect asked for is reminded of nothing",
      },
      () => observeFinishedPlannerWork(run)
    );

    // Four turns: the relaunch's, and the three of the architect's request.
    expect(settled.turns()).toHaveLength(4);
    expect(settled.completions).toEqual([]);
    expect(settled.toolResults.map((result) => result.text)).toContainEqual(
      expect.stringContaining("The CI time")
    );
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  COLD_PANE_GUARD_MS
);

/** The both-sides limits with the resume reminder every phase worker's boot arms
 * (`armResumeReminder`) due half a second after the boot, so the fresh-session rows below see it
 * come due and ask the daemon before anything else reaches the session. */
const FRESH_LIMITS = { ...QUICK_LIMITS, LEGION_STALL_RESUME_MS: "500" };

/** What `bootReminder` hands a fresh-session row: the stand-in's hook, and its two waits. */
interface BootReminder {
  readonly answer: (url: URL, body: Record<string, unknown>) => undefined;
  readonly asked: () => Promise<void>;
  readonly cleared: () => Promise<void>;
}

/**
 * The boot's resume reminder of a fresh session, which the fresh-session rows watch through the
 * stand-in (`answer`). `asked` waits for the first `POST /legion/v1/claims/owed` the pane makes:
 * nothing else asks the daemon what the claim owes before the session's first turn ends, so that
 * question is the boot's. `cleared` waits, after that question, for an activity report that names
 * no reminder wake, read through the contract's own parse (`LegionActivityRequest`), as
 * `wakeReportsAfter` reads it: the report the reminder sends once its check decided not to remind
 * (`wakeChanged`). A report the contract does not describe fails `cleared` at once, naming it.
 * Neither starts a turn, so a row's step goes on to start one.
 */
function bootReminder(): BootReminder {
  const asked = Promise.withResolvers<void>();
  const cleared = Promise.withResolvers<void>();
  let question = false;
  // A row that waits on `asked` alone leaves `cleared` unread: its failure is still `cleared`'s
  // to give the row that reads it, and no rejection goes unhandled.
  cleared.promise.catch(() => undefined);
  return {
    answer: (url, body) => {
      if (url.pathname === "/legion/v1/claims/owed") {
        question = true;
        asked.resolve();
      }
      if (question && url.pathname === ACTIVITY_ROUTE) {
        const report = LegionActivityRequest.safeParse(body);
        if (!report.success) {
          cleared.reject(
            new Error(`an activity report the contract does not describe: ${report.error.message}`)
          );
        } else if (report.data.activity.phase.nextReminderAt === null) {
          cleared.resolve();
        }
      }
      return undefined;
    },
    asked: () =>
      settled("the boot's resume reminder to ask the daemon what the claim owes", asked.promise),
    cleared: () =>
      settled(
        "the boot's resume reminder to report, after its question, that it armed no reminder wake",
        cleared.promise
      ),
  };
}

/**
 * The whole action of the case below: runs its fresh implementer pane while the stand-in's record
 * of STALL-2 stands in testing, waits for the boot's resume reminder to clear its wake and then
 * sends a role message, until the run that message starts settles with no wake, and reads what the
 * stand-in held and the transcript reads of a role that owes nothing. It asserts nothing.
 */
async function observeFreshOtherPhase(
  run: OmpNatsRun,
  boot: BootReminder
): Promise<SettledNothing> {
  const pane = await stallPane(
    run,
    [[{ type: "text", text: "STALL-2 stands in testing; nothing of it is mine to do." }], NEVER],
    {
      record: { phase: "testing", completionPhase: "implementing" },
      env: FRESH_LIMITS,
      settledWhen: SETTLED_WITH_NO_WAKE,
      answer: boot.answer,
      prompt: [
        async (scene) => {
          await boot.cleared();
          await scene.roleMessage("The tester has STALL-2 and runs its tests now.");
        },
      ],
    }
  );
  return { settled: settledStall(pane), reads: await readReminders(pane) };
}

// L12, which INFRA-3118's architect asked for
// (dispatch://INFRA-2746/comment/6332db57-454d-4ea4-9237-0b3ad7efb0c8): a fresh implementer
// session, started with no transcript and no completion of its own, while the stand-in daemon's
// record of STALL-2 already stands in testing, a phase of another role. The resume reminder its
// boot arms comes due first, asks the daemon and decides not to remind; then a message on its role
// topic starts a turn, which ends with no completion. The control after it is the same pane while
// the record stands in implementing, so the stand-in answers that the claim owes.
test.skipIf(skip)(
  "a fresh session whose record already stands in another role's phase is reminded of nothing at startup or at a later turn end, and its architect is told nothing",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const boot = bootReminder();
    const run = setup();
    const { settled, reads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a fresh session whose record already stands in another role's phase is reminded of nothing at startup or at a later turn end, and its architect is told nothing",
      },
      () => observeFreshOtherPhase(run, boot)
    );

    // One turn, the role message's: the boot's reminder started none.
    expect(settled.turns()).toHaveLength(1);
    expect(settled.completions).toEqual([]);
    // The boot's reminder and the turn's end each asked the daemon what the claim owes, and both
    // times it answered nothing.
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
    // No reminder wake is left armed: the session's last activity report names none.
    const reports = settled.requests
      .filter((request) => request.path === ACTIVITY_ROUTE)
      .map((request) => request.body);
    expect(reports.at(-1)).toMatchObject({ activity: { phase: { nextReminderAt: null } } });
  },
  COLD_PANE_GUARD_MS
);

/** What the control of a fresh session took of its settled pane: what its stand-in held, the phase
 * its record of STALL-2 stood in then, and its transcript's phase-stall entries. */
interface FreshControl extends SettledEntries {
  /** The phase the stand-in's record of STALL-2 stood in once the pane's life had ended. */
  readonly phase: LegionPhase;
}

/**
 * The whole action of the case below: runs its fresh implementer pane while `record` stands in
 * implementing, waits for the boot's resume reminder to ask the daemon, until the run it starts
 * settles with no wake, and reads what the stand-in held, the phase `record` then stands in and the
 * transcript's phase-stall entries. It asserts nothing.
 */
async function observeFreshOwnPhase(
  run: OmpNatsRun,
  boot: BootReminder,
  record: StallRecord
): Promise<FreshControl> {
  const pane = await stallPane(
    run,
    [
      [{ type: "text", text: "Reading STALL-2." }],
      COMPLETE,
      [{ type: "text", text: "Completed STALL-2." }],
      NEVER,
    ],
    {
      record,
      env: FRESH_LIMITS,
      settledWhen: SETTLED_WITH_NO_WAKE,
      answer: boot.answer,
      prompt: [() => boot.asked()],
    }
  );
  return {
    settled: settledStall(pane),
    phase: record.phase,
    phaseEntries: await paneRead(pane.phaseEntries()),
  };
}

// L12's control: the same fresh implementer session while the stand-in's record stands in
// implementing, its own phase, so the daemon answers that the claim owes. The boot's reminder puts
// the owed work in front of the worker and starts a turn, the end of that turn reminds it again
// and tells its architect at that second reminder, and its completion then moves STALL-2 on to
// testing, after which nothing is owed and the reminding stops.
test.skipIf(skip)(
  "the control of a fresh session: one whose record stands in its own phase is reminded at startup and at its turn end, and its architect is told",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const boot = bootReminder();
    const owed = { owes: true, work: STALL_WORK };
    const record: StallRecord = { phase: "implementing", completionPhase: "implementing" };
    const run = setup();
    const { settled, phase, phaseEntries } = await observeAction(
      {
        file: THIS_FILE,
        name: "the control of a fresh session: one whose record stands in its own phase is reminded at startup and at its turn end, and its architect is told",
      },
      () => observeFreshOwnPhase(run, boot, record)
    );

    // Three turns: the boot's reminder's, the turn-end reminder's, and the reply to the
    // completion's tool result.
    const turns = settled.turns();
    expect(turns).toHaveLength(3);
    expect(userText(turns[0] as Request)).toContain(
      `Your turn ended with ${STALL_WORK} still owed`
    );
    expect(userText(turns[0] as Request)).toContain("repeats at the end of every turn");
    // Each turn carries the whole conversation, so the second turn's holds both reminders.
    expect(userText(turns[1] as Request).split("repeats at the end of every turn")).toHaveLength(3);
    expect(settled.owedAnswers).toEqual([owed, owed, OWES_NOTHING]);
    expect(settled.completions).toHaveLength(1);
    expect(phase).toBe("testing");
    expect(stallCounts(readValue(phaseEntries)).filter((count) => count !== 0)).toEqual([1, 2]);
    // The architect was told at the second reminder, the threshold these limits set.
    expect(settled.publishes).toHaveLength(1);
  },
  COLD_PANE_GUARD_MS
);

/** What a self-check case took of its settled pane: what its stand-in held, and what each
 * open-ask read the pane made was for (`StallPane.askReads`), read then. */
interface SettledAskReads {
  readonly settled: SettledStall;
  readonly askReads: readonly AskReadKind[];
}

/**
 * The whole action of the case below: runs its pane as an ordinary session, whose run-end
 * self-check answers PROCEEDING with no open ask, until the self-check and all three open-ask
 * reads after the prompt's turn and the quiet span after them, and reads what the stand-in held
 * and what each open-ask read was for. It asserts nothing.
 */
async function observeProceedingSelfCheck(run: OmpNatsRun): Promise<SettledAskReads> {
  const pane = await stallPane(
    run,
    // A second reply is scripted so a turn that should not happen shows up as a turn rather
    // than as the gateway's "no reply scripted" refusal.
    [[{ type: "text", text: "Done." }], [{ type: "text", text: "Understood." }]],
    // An ordinary session, not a Legion pane: a Legion-driven one is excluded from the nudge.
    {
      legion: false,
      openAsks: 0,
      selfCheck: "PROCEEDING",
      settledWhen: {
        what: "the run-end self-check and all three open-ask reads, after the prompt's turn",
        done: (progress) =>
          progress.selfChecks().length >= 1 &&
          calls(progress, ASKS_ROUTE) >= 3 &&
          progress.turns().length >= 1,
        quiet: {
          ms: 8_000,
          why:
            "a nudge's steer starts its turn after the run's terminal agent_end, and a " +
            "PROCEEDING verdict leaves no record the stand-in sees that no steer is coming",
        },
      },
    }
  );
  return { settled: settledStall(pane), askReads: pane.askReads() };
}

// The run-end ask nudge (extensions/envoy.ts) is a hidden side-turn self-check whose
// WAITING verdict — and nothing else — buys one steered turn. Two host behaviours carry it, and
// only the real binary can say either: an ephemeral call is served as a Messages request over a
// snapshot of the conversation that the transcript never keeps, and a `triggerTurn` continuation
// of an agent-attributed custom message re-enters no `before_agent_start`, so it arms no period.
// The check the period owes is re-armed by the agent's own work, and a continuation that only
// replies calls no tool, so it owes none: those two together are why the nudge cannot nudge
// itself. If either changed, an ordinary session would nudge itself to the per-period cap after
// every settle. This is what a pin bump is re-run against.
test.skipIf(skip)(
  "a PROCEEDING self-check leaves an ask-free stop with no visible turn at all",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, askReads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a PROCEEDING self-check leaves an ask-free stop with no visible turn at all",
      },
      () => observeProceedingSelfCheck(run)
    );

    // One turn, and the span proves no second: the user's own. The agent said it is not waiting
    // on anyone, so the whole stop cost one hidden call the user never saw.
    expect(settled.turns()).toHaveLength(1);
    // Both entries loaded but no LEGION_* in the environment: a person's own session gets no
    // `legion` tool, and the Legion entry never speaks to the daemon.
    expect(toolNames(settled.turns()[0] as Request)).not.toContain("legion");
    expect(
      settled.requests.map((request) => request.path).filter((p) => p.startsWith("/legion/"))
    ).toEqual([]);
    const selfChecks = settled.selfChecks();
    expect(selfChecks).toHaveLength(1);
    expect(userText(selfChecks[0] as Request)).toContain("WAITING or PROCEEDING");
    // Three open-ask reads: before_agent_start's arming read (no since, before the first turn),
    // the turn-end stale-ask check's read at session_stop (no since, after the turn), and the
    // run-end self-check's read (carrying since) right before the hidden side turn.
    expect(askReads).toEqual(["arming", "turn-end", "self-check"]);
  },
  COLD_PANE_GUARD_MS
);

/**
 * The whole action of the case below: runs its pane as an ordinary session, whose run-end
 * self-check answers WAITING while Dispatch holds `heldQuestion` open, until the self-check, all
 * four open-ask reads, the one nudge continuation and the quiet span after them, and reads what
 * the stand-in held and what each open-ask read was for. It asserts nothing.
 */
async function observeWaitingSelfCheck(
  run: OmpNatsRun,
  heldQuestion: string
): Promise<SettledAskReads> {
  const pane = await stallPane(
    run,
    [[{ type: "text", text: "Done." }], [{ type: "text", text: "Understood." }]],
    {
      legion: false,
      openAskQuestions: [heldQuestion],
      selfCheck: "WAITING",
      settledWhen: {
        what: "the self-check, all four open-ask reads and the one nudge continuation",
        done: (progress) =>
          progress.selfChecks().length >= 1 &&
          calls(progress, ASKS_ROUTE) >= 4 &&
          progress.turns().length >= 2,
        quiet: {
          ms: 8_000,
          why:
            "the continuation's own stop would run a second self-check after its run's " +
            "terminal agent_end, and a stop that runs none leaves no record the stand-in sees",
        },
      },
    }
  );
  return { settled: settledStall(pane), askReads: pane.askReads() };
}

test.skipIf(skip)(
  "a WAITING self-check with a held ask runs exactly one nudge and lists the ask",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const heldQuestion = "Which deployment window should I use?";
    const { settled, askReads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a WAITING self-check with a held ask runs exactly one nudge and lists the ask",
      },
      () => observeWaitingSelfCheck(run, heldQuestion)
    );

    const turns = settled.turns();
    // Two, and the span proves no third: the user's turn, and the one nudge continuation.
    expect(turns).toHaveLength(2);
    expect(userText(turns[0] as Request)).not.toContain("no open ask in Dispatch");
    expect(userText(turns[1] as Request)).toContain(
      "You just said you are waiting on a human for something no open ask in Dispatch covers."
    );
    expect(userText(turns[1] as Request)).toContain("dispatch ask");
    const selfChecks = settled.selfChecks();
    expect(selfChecks).toHaveLength(1);
    expect(userText(selfChecks[0] as Request)).toContain(heldQuestion);
    // Four open-ask reads: the arming read before the user's turn, the turn-end stale-ask check
    // after it, the self-check's read (carrying since), and one stale-ask read at the
    // continuation's own session_stop (a new run, so stop_hook_active is false). The continuation's
    // own stop found the period already fired, so it ran no second self-check and made no second
    // self-check read: one nudge per period, and no loop.
    expect(askReads).toEqual(["arming", "turn-end", "self-check", "turn-end"]);
  },
  COLD_PANE_GUARD_MS
);

/** Where a case keeps the file whose existence ends its pane's background job. */
const releaseDirectory = temporaryDirectories("legion-phase-stall-release");

/**
 * How long the session waits parked on its own background job before the case ends it: 4 s, the
 * wait `main`'s `sleep 4` job gave the row (4,047 ms from the parked `agent_end` to the job's wake
 * in one measured run). A reminder the host lets through while it waits on the job, at any point
 * up to then, reaches the worker inside the row: a host whose `session_stop` deferral gave up
 * after 1 s fails it. No event can stand for the wait, since what the row proves is that nothing
 * comes during it; a real clock is the only way to give the host the time a reminder would take.
 */
const PARKED_ON_JOB_MS = 4_000;

/**
 * The whole action of the case below: runs its implementer pane, whose first turn starts a
 * background job that ends once `releaseDir` holds its release file or is gone, makes that file
 * `PARKED_ON_JOB_MS` after the first end the host parks on the job, until the turn the job's
 * result wakes, and reads what the stand-in held and the transcript's phase-stall entries. It
 * asserts nothing.
 */
async function observeBackgroundJob(run: OmpNatsRun, releaseDir: string): Promise<SettledEntries> {
  const release = path.join(releaseDir, "release");
  let released = false;
  const pane = await stallPane(
    run,
    [
      [
        call("bash", {
          command: `until [ -e '${release}' ] || [ ! -d '${releaseDir}' ]; do sleep 0.2; done; echo background-done`,
          async: true,
        }),
      ],
      [{ type: "text", text: "I started the build; I will be woken when it is done." }],
      [{ type: "text", text: "WAITING: nothing more." }],
    ],
    // The job's end wakes the third turn after the second run has settled: the run ends on
    // that turn, whose WAITING line arms the next reminder the default fifteen minutes ahead.
    {
      // The second run ends with the job still running, and the host publishes that end as an
      // `agent_end` that is not terminal and waits on the job (`awaitingAsyncWork`), with no
      // `session_stop` pass. The row's proposition is that no reminder comes while the session
      // waits there, and a reminder that never comes leaves no signal, so the session must wait
      // parked for as long as `main`'s `sleep 4` job held it: the case releases the job
      // `PARKED_ON_JOB_MS` after the first such end, never before it, so the wait is that long
      // on every run and its result can only wake the next run; a non-terminal end without the
      // mark starts nothing. A row that fails sooner removes the job's directory, which ends
      // the job and makes the release write nothing.
      onFrame: (frame) => {
        const parked =
          "type" in frame &&
          frame.type === "agent_end" &&
          "awaitingAsyncWork" in frame &&
          frame.awaitingAsyncWork === true;
        if (!parked || released) return;
        released = true;
        setTimeout(() => {
          if (existsSync(releaseDir)) writeFileSync(release, "");
        }, PARKED_ON_JOB_MS);
      },
      settledWhen: {
        what: "the turn the background job's result wakes",
        done: (progress) =>
          progress.turns().some((turn) => userText(turn).includes("background-done")),
      },
    }
  );
  return { settled: settledStall(pane), phaseEntries: await paneRead(pane.phaseEntries()) };
}

// Background work is on for every role, so a worker can end its turn with a job of its own
// still running. The pinned Oh My Pi holds `session_stop` back until its agent-owned async jobs
// are idle (omp://extensions.md: it "defers until agent-owned background jobs are fully idle"),
// so the phase reminder — which rides that hook — never fires into such a wait, and the job's own
// result wakes the session into the next turn. Nothing in the plugin decides this, which is
// exactly why only the real binary can say it: a pin that stopped deferring would remind a
// working worker that it has done nothing, with every unit test still green. The job here ends
// only once the case makes a file, which it does `PARKED_ON_JOB_MS` after the end the host parks
// on the job, so the job is still running at that end however long the host takes to reach it,
// and the session waits on it for that long.
test.skipIf(skip)(
  "a turn that ends while the session waits on its own background job gets no reminder, and the job's result wakes it",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    /** The directory of the file whose existence ends the background job. The job also ends once
     * the directory is gone, which the row's `afterEach` removes, so a row that fails before the
     * release leaves no job polling after it. */
    const releaseDir = releaseDirectory();
    const { settled, phaseEntries } = await observeAction(
      {
        file: THIS_FILE,
        name: "a turn that ends while the session waits on its own background job gets no reminder, and the job's result wakes it",
      },
      () => observeBackgroundJob(run, releaseDir)
    );

    const turns = settled.turns();
    // Three turns: the assignment's, the one its tool result continued, and the one the finished
    // job woke. Nothing prompted the third.
    expect(turns).toHaveLength(3);
    expect(userText(turns[2] as Request)).toContain("background-done");
    // No reminder reached the worker in between: the turn that ended with the job running earned
    // none, because `session_stop` never fired while the job was pending.
    for (const turn of turns) {
      expect(userText(turn as Request)).not.toContain(`Your turn ended with ${STALL_WORK}`);
    }
    const entries = readValue(phaseEntries);
    expect(stallCounts(entries).filter((count) => count !== 0)).toEqual([]);
    // The WAITING line of the woken turn is what quiets the rhythm underneath.
    expect(entries.at(-1)).toMatchObject({ state: "waiting", count: 0 });
    expect(settled.completions).toHaveLength(0);
    // And that WAITING line holds off a fourth turn: the only wake the pane armed after the woken
    // turn, as its own activity reports name it, is the default fifteen-minute wait.
    const wakes = wakesAfter(settled, 3);
    expect(wakes.length).toBeGreaterThan(0);
    for (const wake of wakes) {
      expect(wake).toBeGreaterThan(300_000);
      expect(wake).toBeLessThanOrEqual(900_000);
    }
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a real declaration stays quiet across a daemon prompt until real Envoy news ends the wait",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const delay = 300;
    let wait: LegionOwed["wait"];
    const news: Record<string, unknown>[] = [];
    const pane = await stallPane(
      setup(),
      [
        [
          call("legion", {
            op: "declare_wait",
            waiting_on: "the check result",
            wake_at: "2030-01-01T13:00:00Z",
          }),
        ],
        [{ type: "text", text: "The check has not finished." }],
        () => {
          expect(news).toEqual([]);
          return [{ type: "text", text: "The daemon prompt changes no work." }];
        },
        [{ type: "text", text: "The check result arrived." }],
        COMPLETE,
        [{ type: "text", text: "The work is complete." }],
        NEVER,
      ],
      {
        env: {
          LEGION_STALL_REMINDER_MS: String(delay),
          LEGION_STALL_RESUME_MS: String(delay),
        },
        settledWhen: {
          ...SETTLED_WITH_NO_WAKE,
          quiet: {
            ms: 3 * delay,
            why: "the declaration must stay quiet beyond the real child process's reminder delay",
          },
        },
        answer: (url, body) => {
          if (url.pathname === "/legion/v1/claims/wait") {
            expect(body.waitingOn).toBe("the check result");
            const declared = new Date();
            wait = {
              id: "real-host-wait",
              issue: "STALL-2",
              generation: 1,
              task: "default",
              kind: "step",
              position: 2,
              attempt: 1,
              claim: String(body.claimToken),
              waitingOn: String(body.waitingOn),
              declaredAt: declared.toISOString(),
              wakeAt: new Date(declared.getTime() + 3_600_000).toISOString(),
              takenEntry: 1,
            };
            return Response.json({ wait });
          }
          if (url.pathname === OWED_ROUTE && wait !== undefined) {
            return Response.json({ owes: true, work: STALL_WORK, wait });
          }
          if (url.pathname === "/legion/v1/claims/wait-news") {
            news.push(body);
            expect(body.waitId).toBe("real-host-wait");
            wait = undefined;
            return Response.json({ ended: true });
          }
          return undefined;
        },
        prompt: [
          "Implement STALL-2.",
          "Daemon status prompt: continue only the work already given.",
          async (scene) => {
            // This quiet-interval proof must span the child's real reminder delay.
            await Bun.sleep(3 * delay);
            expect(news).toEqual([]);
            await scene.roleMessage("The check result is ready.");
          },
        ],
      }
    );
    const quietTurns = pane
      .turns()
      .filter((turn) => !userText(turn).includes("The check result is ready."));
    // The real declaration's tool result and the daemon prompt cause three model requests.
    // An ordinary reminder during either quiet interval adds another and fails this assertion.
    expect(quietTurns).toHaveLength(3);
    expect(news).toHaveLength(1);
    expect(typeof news[0]?.deliveryKey).toBe("string");
    expect(
      pane.turns().some((turn) => userText(turn).includes(`Your turn ended with ${STALL_WORK}`))
    ).toBe(true);
    expect(pane.completions()).toHaveLength(1);
  },
  COLD_PANE_GUARD_MS
);
