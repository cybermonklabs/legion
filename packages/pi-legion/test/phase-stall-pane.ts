// The real Oh My Pi phase-stall cases share this fixture, not their test workers.
import { afterEach, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { symlink, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { roleTopic } from "@legion/contracts";
import { LEGION_PHASES, type LegionOwed, type LegionPhase } from "@legion/contracts/legion-api";
import { OWED_READ_BOUND_MS } from "@legion/pi-shared/phase-reminder";
import { PHASE_STALL_ENTRY } from "@legion/pi-shared/phase-stall";
import {
  type Block,
  type Cleanup,
  deleteRelayCapturingStreams,
  type LegionPane,
  type LegionPaneOptions,
  type LegionPaneProgress,
  ompNatsGuard,
  type PaneStep,
  type RelayConnection,
  type Reply,
  type Request,
  roleLaneEnvelope,
  runLegionPane,
  sendRelayFrame,
} from "@legion/pi-shared/test/omp-harness";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary, jjBinary, runTool } from "@legion/test-fixtures/version-control-tools";
import { span } from "@legion/test-fixtures/wait";
import { connect, headers, StringCodec } from "nats";
import { ACTIVITY_ROUTE, wakeReportsAfter } from "./activity-wakes";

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
// The WAITING self-check case in the settle suite fails if that ever changes.
export const { skip, setup } = ompNatsGuard();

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
  /** The commit `legion/STALL-2@origin` names in the pane's workspace: the pushed tip the round's
   * report names as its head, which its `handoff_complete` sends as the completion's commit. */
  readonly pushedTip: string;
  /** The round's report the pane gave each scripted `handoff_complete` whose `report` is
   * `ROUND_REPORT`: the text of one JSON object that names `pushedTip` as its head. */
  readonly roundReport: string;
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
export function daemonRoutes(pane: Pick<LegionPane, "requests">): string[] {
  return pane.requests
    .map((request) => request.path)
    .filter((requested) => requested.startsWith("/legion/") && requested !== ACTIVITY_ROUTE);
}

/** How many requests the pane has made to `route` so far: what a case's `settledWhen` reads. */
export function calls(pane: LegionPaneProgress, route: string): number {
  return pane.requests.filter((request) => request.path === route).length;
}

export const COMPLETE_ROUTE = "/legion/v1/handoff/complete";
/** What the reminder asks before it is sent: what the claim owes now. */
export const OWED_ROUTE = "/legion/v1/claims/owed";
export const ASKS_ROUTE = "/api/v1/asks/open";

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
export function stallCounts(entries: readonly unknown[]): number[] {
  const counts = entries.map((entry) =>
    typeof entry === "object" && entry !== null && "count" in entry
      ? Number(entry.count)
      : Number.NaN
  );
  return counts.filter((count, index) => index === 0 || count !== counts[index - 1]);
}

/** The live wakes of `wakeReportsAfter`: a report that names no live wake is left out. */
export function wakesAfter(pane: LegionPaneProgress, turn: number): number[] {
  return wakeReportsAfter(pane, turn).filter((wake): wake is number => wake !== null);
}

/** Whether, after the pane's `turn`th turn's model request, one activity report named a live wake
 *  and a later one named none: the timer of that wake fired, its check decided not to remind, and
 *  it cleared the wake and reported that it had (`armReminder` and `wakeChanged` in pi-shared's
 *  phase-reminder.ts), which leaves the session no timer that could remind it. */
export function wakeClearedAfter(pane: LegionPaneProgress, turn: number): boolean {
  const reports = wakeReportsAfter(pane, turn);
  const armed = reports.findIndex((wake) => wake !== null);
  return armed >= 0 && reports.slice(armed + 1).includes(null);
}

/** Whether the pane's newest turn left no reminder wake: the last activity report after that
 *  turn's model request names none. A settle whose owed check answered that nothing is owed arms
 *  no timer and reports that; one that armed a timer reports the wake, and the timer, once its
 *  check decides not to remind, clears it and reports that (`armReminder` and `wakeChanged` in
 *  pi-shared's phase-reminder.ts). Either way no timer of the reminder is left to remind the
 *  session. */
export function noWakeAfterNewestTurn(pane: LegionPaneProgress): boolean {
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
export const SETTLED_WITH_NO_WAKE: NonNullable<LegionPaneOptions["settledWhen"]> = {
  what: "the newest turn's settle, and an activity report after that turn that names no reminder wake",
  done: noWakeAfterNewestTurn,
};

/** The limits the both-sides rows run on: the reminder after a reminder lasts half a second, and
 * the architect is told at the second reminder of a run, the least the limit takes. So a
 * reminder, a timer's reminder or an architect notice that a row earned would come within a
 * second of the settle that earned it, before the timer that carried it could report its wake
 * cleared (`SETTLED_WITH_NO_WAKE`). */
export const QUICK_LIMITS = {
  LEGION_STALL_REMINDER_MS: "500",
  LEGION_STALL_ARCHITECT_AFTER: "2",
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
export const PANE_IDENTITY = { JJ_USER: "Legion Test", JJ_EMAIL: "legion-test@example.invalid" };

/** What a scripted `handoff_complete` gives as its `report` for the round's own report
 * (`roundReport` in `stallPane`). That report names as its head the commit the pane's workspace
 * pushed, which exists only once the pane is prepared, so the pane puts the report in place of
 * this marker as the gateway serves the reply. */
const ROUND_REPORT = "<the round's report>";

/** The worker's completion: the `legion` tool's `handoff_complete` with the round's report. */
export const COMPLETE: Reply = [
  {
    type: "tool_use",
    name: "legion",
    input: { op: "handoff_complete", summary: "Stall proof done.", report: ROUND_REPORT },
  },
];

/** What the stand-in daemon calls the work it answers the implementer owes
 * (`POST /legion/v1/claims/owed`), which the reminder and the architect notice name. */
export const STALL_WORK = "the implementing phase of STALL-2";

/** The stand-in daemon's answer that the claim owes nothing: its record has moved on. */
export const OWES_NOTHING = { owes: false, work: "" };

/** Ensures an extra turn reaches the model rather than failing for lack of a scripted reply. */
export const NEVER: Reply = [{ type: "text", text: "A turn that should never start." }];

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
export interface StallRecord {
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
export function refuseNotCurrentPhase(record: StallRecord): Response {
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
export const COLD_PANE_GUARD_MS = 300_000;

/** The guard of a case that starts the pane a second time (`pane.resume`): it starts two cold
 * panes, so it keeps the minute past `COLD_PANE_GUARD_MS` that `main` gave such a case. The guard
 * covers the panes' starts as well as the waits, which end at it (`useRowGuard`). */
export const TWO_LIFE_GUARD_MS = 360_000;

const cleanup: Cleanup = [];
export function usePhaseStallPane() {
  afterEach(async () => {
    for (const step of cleanup.splice(0).reverse()) await step();
  }, COLD_PANE_GUARD_MS);
}

/** The text of every user message in a Messages request, joined. */
export function userText(request: Request): string {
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
export function toolNames(request: Request): string[] {
  const tools = Array.isArray(request.body.tools) ? request.body.tools : [];
  return tools.map((tool: unknown) =>
    typeof tool === "object" && tool !== null && "name" in tool ? String(tool.name) : ""
  );
}

/** The description of the `legion` tool a Messages request offers the model. */
export function legionToolDescription(request: Request): string {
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

/**
 * Runs one phase-worker pane on the real Oh My Pi (`runLegionPane`), the stand-in answering the
 * daemon's state, owed, completion, backward-move and update-answer routes and, as Dispatch, the
 * open-ask snapshot, until its run settles.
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
 * origin's `legion/STALL-2`, as a worker leaves it before completing, so the round's report
 * (`ROUND_REPORT`) names that pushed tip as its head and the pane's `handoff_complete` finds it
 * pushed. The stand-in serves none of Dispatch's handoff routes: a completion carries its report
 * to the daemon, and no part of the pane reads or writes a handoff record.
 */
export async function stallPane(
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
  const owedAnswers: LegionOwed[] = [];
  /** The query of each open-ask read the pane made, in order (`askReadKinds`). */
  const askQueries: URLSearchParams[] = [];
  /** How many reads of STALL-2's record the `legion` calls in the replies the gateway has served
   * so far explain (`recordReadsOf`): the first life's, then each `resume`'s. */
  let explained = 0;
  /** How many times the pane has read STALL-2's record so far. */
  let reads = 0;
  /** The round's report (`ROUND_REPORT`): the text of one JSON object of the role's phase that
   * names the tip the workspace pushed as its head, as a worker writes it once its push is done. */
  const roundReport = (): string =>
    JSON.stringify({
      schemaVersion: 1,
      phase: ROLE_PHASE[role].word,
      issue: "STALL-2",
      head: pushedTip,
    });
  /** `reply` as the gateway serves it, which counts the record reads its `legion` calls explain
   * the moment it is served: before the host runs any of those calls, and whatever a reply given
   * as a function turns out to call. A `legion` call whose `report` is `ROUND_REPORT` is served
   * with the round's report in its place. */
  const counted =
    (reply: Reply): Reply =>
    (request) => {
      const blocks = (typeof reply === "function" ? reply(request) : reply).map(
        (block): Block =>
          block.type === "tool_use" &&
          block.name === "legion" &&
          block.input.report === ROUND_REPORT
            ? { ...block, input: { ...block.input, report: roundReport() } }
            : block
      );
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
      env: {
        ...PANE_IDENTITY,
        // The daemon puts the project token on every pane, and the architect notice's role topic
        // is built from it (`roleToken`).
        ...(options.legion === false ? {} : { LEGION_PROJECT: "stall" }),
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
      },
      answer: (url, body) => {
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
          return span(
            RECORD_ANSWER_MS,
            "the real child must receive the issue record after its owed-read bound"
          ).then(() => Response.json(issue));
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
    pushedTip,
    roundReport: roundReport(),
    owedAnswers: () => [...owedAnswers],
    askReads: () => askReadKinds(pane.requests, pane.turns(), askQueries),
    recordReads: () =>
      pane.requests.filter((request) => request.path === "/legion/v1/issues/STALL-2/record").length,
    resume: (more, prompt) => pane.resume(more.map(counted), stepsOf(prompt)),
  };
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
function recordReadingCalls(pane: StallPane): number {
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
 * (`RECORD_ANSWER_MS`).
 */
export async function expectRemindedOfNothing(pane: StallPane): Promise<void> {
  for (const turn of pane.turns()) {
    expect(JSON.stringify(turn.body.messages ?? null)).not.toContain(
      "repeats at the end of every turn"
    );
  }
  expect(await pane.transcriptEntries("legion-phase-reminder")).toEqual([]);
  expect(stallCounts(await pane.phaseEntries()).filter((count) => count !== 0)).toEqual([]);
  expect(pane.publishes()).toEqual([]);
  expect(pane.recordReads()).toBe(recordReadingCalls(pane));
}
