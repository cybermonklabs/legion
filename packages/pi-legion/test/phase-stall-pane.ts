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
  isSelfCheck,
  type LegionPane,
  type LegionPaneOptions,
  type LegionPaneProgress,
  messageStream,
  natsConnection,
  ompNatsGuard,
  type PaneStep,
  type RelayConnection,
  type Reply,
  type Request,
  roleLaneEnvelope,
  runLegionPane,
  sendRelayFrame,
} from "@legion/pi-shared/test/omp-harness";
import { inSendOrder } from "@legion/pi-shared/test/standin-send-order";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary, jjBinary, runTool } from "@legion/test-fixtures/version-control-tools";
import { settled, span, timeLeft } from "@legion/test-fixtures/wait";
import { headers } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { ACTIVITY_ROUTE, wakeReportsAfter } from "./activity-wakes";

export const QUICK_LIMITS = {
  LEGION_STALL_REMINDER_MS: "600000",
  LEGION_STALL_ARCHITECT_AFTER: "2",
};

export const NEVER: Reply = [{ type: "text", text: "A turn that should never start." }];

interface StallPane extends Omit<LegionPane, "resume"> {
  readonly completions: () => unknown[];
  readonly publishes: () => Record<string, unknown>[];
  readonly phaseEntries: () => Promise<unknown[]>;
  readonly pushedTip: string;
  readonly roundReport: string;
  readonly owedAnswers: () => LegionOwed[];
  readonly recordReads: () => number;
  readonly askReads: () => readonly AskRead[];
  readonly resume: (
    replies: readonly Reply[],
    prompt: string | readonly (string | StallStep)[]
  ) => Promise<void>;
}

export function daemonRoutes(pane: Pick<LegionPane, "requests">): string[] {
  return inSendOrder(
    pane.requests,
    (request) => request.path.startsWith("/legion/") && request.path !== ACTIVITY_ROUTE
  ).map((request) => request.path);
}

export function lastActivityReport(
  pane: Pick<LegionPane, "requests">
): Record<string, unknown> | undefined {
  return inSendOrder(pane.requests, (request) => request.path === ACTIVITY_ROUTE).at(-1)?.body;
}

export function calls(pane: LegionPaneProgress, route: string): number {
  return pane.requests.filter((request) => request.path === route).length;
}

export const COMPLETE_ROUTE = "/legion/v1/handoff/complete";
export const OWED_ROUTE = "/legion/v1/claims/owed";
export const TASK_ROUTE = "/legion/v1/claims/task";
const TURN_OUTCOME_ROUTE = "/legion/v1/claims/turn-outcome";
export const READY_ROUTE = "/legion/v1/claims/ready";
export const REGISTER_ROUTE = "/legion/v1/claims/register";
export const ASKS_ROUTE = "/api/v1/asks/open";

type AskReadKind = "arming" | "turn-end" | "self-check";

interface AskRead {
  readonly gap: number;
  readonly kind: AskReadKind;
}

interface Walked {
  readonly request: Request;
  readonly turnsBefore: number;
}

function turnsBeforeEach(
  requests: readonly Request[],
  turns: readonly Request[],
  kept: (path: string) => boolean
): Walked[] {
  const conversation = new Set(turns);
  let turnsBefore = 0;
  const walked: Walked[] = [];
  for (const request of inSendOrder(
    requests,
    (recorded) => conversation.has(recorded) || kept(recorded.path)
  )) {
    if (conversation.has(request)) turnsBefore += 1;
    else walked.push({ request, turnsBefore });
  }
  return walked;
}

function recordedWith<Kept>(
  requests: readonly Request[],
  route: string,
  kept: readonly Kept[]
): Map<Request, Kept> {
  const recorded = requests.filter((request) => request.path === route);
  if (recorded.length !== kept.length) {
    throw new Error(
      `the stand-in recorded ${recorded.length} requests to ${route} and kept ${kept.length} values for them: ${JSON.stringify(kept)}`
    );
  }
  return new Map(recorded.map((request, index) => [request, kept[index]]));
}

function askReadKinds(
  requests: readonly Request[],
  turns: readonly Request[],
  queries: readonly URLSearchParams[]
): AskRead[] {
  const queryOf = recordedWith(requests, ASKS_ROUTE, queries);
  return turnsBeforeEach(requests, turns, (path) => path === ASKS_ROUTE).map(
    ({ request, turnsBefore }) => ({
      gap: turnsBefore,
      kind: queryOf.get(request)?.has("since")
        ? "self-check"
        : turnsBefore === 0
          ? "arming"
          : "turn-end",
    })
  );
}

type OwedGap = { readonly turnEnd?: LegionOwed | "reported, no read" } & (
  | { readonly firstTimerRead?: LegionOwed; readonly timerReads?: undefined }
  | { readonly timerReads: "none"; readonly firstTimerRead?: undefined }
);

interface OwedGapReads {
  readonly reported: boolean;
  readonly turnEnd: LegionOwed | undefined;
  readonly timer: readonly LegionOwed[];
}

function answersTo(
  sent: readonly Walked[],
  answerOf: ReadonlyMap<Request, LegionOwed>
): LegionOwed[] {
  return sent.flatMap(({ request }) => answerOf.get(request) ?? []);
}

function isReport({ path, body }: Request): boolean {
  return (
    path === ACTIVITY_ROUTE ||
    path === TURN_OUTCOME_ROUTE ||
    (path === READY_ROUTE && body.capabilities !== undefined)
  );
}

function withoutBoot(sent: readonly Walked[]): Walked[] {
  const firstRead = sent.findIndex(({ request }) => request.path === OWED_ROUTE);
  return sent.filter(
    ({ request: { path } }, index) =>
      (firstRead >= 0 && index > firstRead) || (path !== REGISTER_ROUTE && path !== READY_ROUTE)
  );
}

function readsInGap(
  gap: number,
  sent: readonly Walked[],
  endsAtExit: boolean,
  answerOf: ReadonlyMap<Request, LegionOwed>
): OwedGapReads {
  const outcome = sent.findIndex(({ request }) => request.path === TURN_OUTCOME_ROUTE);
  const report = (outcome < 0 ? sent : sent.slice(0, outcome)).findLastIndex(
    ({ request }) => request.path === ACTIVITY_ROUTE
  );
  const asked = (gap === 0 ? withoutBoot(sent) : sent).filter(({ request }) => !isReport(request));
  const [first, second] = asked;
  const turnEndRead =
    gap > 0 &&
    first?.request.path === OWED_ROUTE &&
    second?.request.path !== TASK_ROUTE &&
    sent.indexOf(first) < report;
  const timer = asked.slice(turnEndRead ? 1 : 0);
  const inPairs = timer.every(
    ({ request }, index) => request.path === (index % 2 === 0 ? OWED_ROUTE : TASK_ROUTE)
  );
  const lastPairCut = timer.length % 2 === 1;
  if (!inPairs || (lastPairCut && !endsAtExit)) {
    throw new Error(
      `after ${gap} model requests, the requests are not at most one turn-end read and then the timer's pairs of an owed read and a task read: ${JSON.stringify(asked.map(({ request }) => request.path))}`
    );
  }
  return {
    reported: report >= 0,
    turnEnd: turnEndRead ? answerOf.get(first.request) : undefined,
    timer: answersTo(timer, answerOf),
  };
}

function owedReadsByGap(
  pane: Pick<LegionPaneProgress, "requests" | "turns">,
  answers: readonly LegionOwed[],
  namedGaps: readonly number[]
): [number, OwedGapReads][] {
  const turns = pane.turns();
  const walked = turnsBeforeEach(pane.requests, turns, (path) => path.startsWith("/legion/"));
  const readGaps = walked
    .filter(({ request }) => request.path === OWED_ROUTE)
    .map(({ turnsBefore }) => turnsBefore);
  const answerOf = recordedWith(pane.requests, OWED_ROUTE, answers);
  return [...new Set([...namedGaps, ...readGaps])]
    .sort((one, other) => one - other)
    .map((gap) => {
      const sent = walked.filter(({ turnsBefore }) => turnsBefore === gap);
      return [gap, readsInGap(gap, sent, gap === turns.length, answerOf)];
    });
}

function turnEndHolds(reads: OwedGapReads, turnEnd: OwedGap["turnEnd"]): boolean {
  if (turnEnd === undefined) return reads.turnEnd === undefined;
  if (turnEnd === "reported, no read") return reads.reported && reads.turnEnd === undefined;
  return reads.reported && Bun.deepEquals(reads.turnEnd, turnEnd);
}

function gapHolds(reads: OwedGapReads, expected: OwedGap | undefined): boolean {
  if (expected === undefined) return reads.turnEnd === undefined && reads.timer.length === 0;
  if (!turnEndHolds(reads, expected.turnEnd)) return false;
  if (expected.timerReads === "none" && reads.timer.length > 0) return false;
  const [first, ...later] = reads.timer;
  if (expected.firstTimerRead !== undefined && !Bun.deepEquals(first, expected.firstTimerRead)) {
    return false;
  }
  return (expected.firstTimerRead === undefined ? reads.timer : later).every((answer) =>
    Bun.deepEquals(answer, OWES_NOTHING)
  );
}

function gapLine(gap: number, reads: OwedGapReads, expected: OwedGap | undefined): string {
  const missing =
    expected?.turnEnd === undefined
      ? "with no turn end named, "
      : reads.reported
        ? ""
        : "with no turn-end report, ";
  return `after ${gap} model requests, ${missing}turn-end read: ${JSON.stringify(reads.turnEnd) ?? "none"}; timer reads: ${JSON.stringify(reads.timer)}`;
}

export function expectOwedAnswers(
  pane: Pick<LegionPaneProgress, "requests" | "turns">,
  answers: readonly LegionOwed[],
  expected: Readonly<Record<number, OwedGap>>
): void {
  const gaps = owedReadsByGap(pane, answers, Object.keys(expected).map(Number));
  if (gaps.every(([gap, reads]) => gapHolds(reads, expected[gap]))) return;
  throw new Error(
    [
      `expected the owed reads of each gap between model requests to be ${JSON.stringify(expected)}; the reads:`,
      ...gaps.map(([gap, reads]) => gapLine(gap, reads, expected[gap])),
    ].join("\n  ")
  );
}

const TURN_END_READ_THEN_TIMER_READS = new RegExp(
  `^${OWED_ROUTE}( ${OWED_ROUTE} ${TASK_ROUTE})*( ${OWED_ROUTE})?$`
);

export function expectNothingOwedAfterLastTurn(
  pane: Pick<StallPane, "requests" | "turns" | "owedAnswers">
): void {
  const turns = pane.turns();
  const sent = turnsBeforeEach(pane.requests, turns, (path) => path.startsWith("/legion/")).filter(
    ({ request, turnsBefore }) => turnsBefore === turns.length && !isReport(request)
  );
  expect(sent.map(({ request }) => request.path).join(" ")).toMatch(TURN_END_READ_THEN_TIMER_READS);
  const answers = answersTo(sent, recordedWith(pane.requests, OWED_ROUTE, pane.owedAnswers()));
  expect(answers).toEqual(answers.map(() => OWES_NOTHING));
}

export function stallCounts(entries: readonly unknown[]): number[] {
  const counts = entries.map((entry) =>
    typeof entry === "object" && entry !== null && "count" in entry
      ? Number(entry.count)
      : Number.NaN
  );
  return counts.filter((count, index) => index === 0 || count !== counts[index - 1]);
}

export function wakesAfter(pane: LegionPaneProgress, turn: number): number[] {
  return wakeReportsAfter(pane, turn).filter((wake): wake is number => wake !== null);
}

export function wakeClearedAfter(pane: LegionPaneProgress, turn: number): boolean {
  const reports = wakeReportsAfter(pane, turn);
  const armed = reports.findIndex((wake) => wake !== null);
  return armed >= 0 && reports.slice(armed + 1).includes(null);
}

export function noWakeAfterNewestTurn(pane: LegionPaneProgress): boolean {
  return wakeReportsAfter(pane, pane.turns().length).at(-1) === null;
}

export const SETTLED_WITH_NO_WAKE: NonNullable<LegionPaneOptions["settledWhen"]> = {
  what: "the newest turn's settle, and an activity report after that turn that names no reminder wake",
  done: noWakeAfterNewestTurn,
};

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

export const PANE_IDENTITY = { JJ_USER: "Legion Test", JJ_EMAIL: "legion-test@example.invalid" };

const ROUND_REPORT = "<the round's report>";

export const COMPLETE: Reply = [
  {
    type: "tool_use",
    name: "legion",
    input: { op: "handoff_complete", summary: "Stall proof done.", report: ROUND_REPORT },
  },
];

export const STALL_WORK = "the implementing phase of STALL-2";

export const OWES_NOTHING = { owes: false, work: "" };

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

const ROLE_PHASE = {
  planner: { phase: "planning", word: "plan" },
  implementer: { phase: "implementing", word: "implement" },
  tester: { phase: "testing", word: "test" },
  reviewer: { phase: "reviewing", word: "review" },
} as const satisfies Readonly<
  Record<string, { readonly phase: LegionPhase; readonly word: string }>
>;

type StallRole = keyof typeof ROLE_PHASE;

const NEXT_PHASE: Partial<Record<LegionPhase, LegionPhase>> = {
  planning: "implementing",
  implementing: "testing",
  testing: "reviewing",
  reviewing: "accepting",
};

export interface StallRecord {
  phase: LegionPhase;
  completionPhase: LegionPhase;
}

function owedOf(role: StallRole, record: StallRecord): LegionOwed {
  return record.phase === ROLE_PHASE[role].phase
    ? { owes: true, work: `the ${record.phase} phase of STALL-2` }
    : OWES_NOTHING;
}

function takeCompletion(record: StallRecord): Response {
  record.phase = NEXT_PHASE[record.phase] ?? record.phase;
  return Response.json({});
}

export function refuseNotCurrentPhase(record: StallRecord): Response {
  return Response.json(
    {
      error: `STALL-2 stands in ${record.phase}, a phase this claim's role does not work`,
      code: "HANDOFF_NOT_CURRENT_PHASE",
    },
    { status: 409 }
  );
}

const RECORD_ANSWER_MS = OWED_READ_BOUND_MS + 1_000;

interface StallScene {
  readonly record: StallRecord;
  readonly origin: string;
  readonly roleMessage: (summary: string) => Promise<void>;
}

type StallStep = (scene: StallScene) => Promise<void>;

function sessionOf(requests: readonly Request[]): string {
  const named = requests
    .filter((request) => request.path === "/v1/interests/subscribe")
    .map((request) => request.body.session_id)
    .filter((id): id is string => typeof id === "string" && id !== "")
    .at(-1);
  if (named === undefined) throw new Error("the pane has not registered with the listener");
  return named;
}

export const COLD_PANE_GUARD_MS = 300_000;

/**
 * The 60 s case cap of a row that bazel/test-case-exceptions.tsv does not list. The row passes
 * the literal 60_000 as Bun's guard, as the cap's timeout check requires; its shared waits give up
 * by name 3 s before it, far inside bun_test_plugin's 300 s Bazel deadline.
 */
export const PANE_ROW_GUARD_MS = 60_000;

const NOTICE_BY_MS = 30_000;

const SPAN_SLACK_MS = 1_000;

async function heldUntilNotice(notice: Promise<void>): Promise<void> {
  if (timeLeft() < NOTICE_BY_MS + SPAN_SLACK_MS) {
    return settled("the notice that releases the held reply", notice);
  }
  return Promise.race([
    notice,
    span(NOTICE_BY_MS, "a notice that never comes must fail the row's count and not its guard"),
  ]);
}

export function usePhaseStallPane() {
  const { skip, setup } = ompNatsGuard();
  const cleanup: Cleanup = [];
  afterEach(async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const failures: unknown[] = [];
    for (const step of cleanup.splice(0).reverse()) {
      try {
        await step();
      } catch (error) {
        failures.push(error);
      }
    }
    if (failures.length === 1) throw failures[0];
    if (failures.length > 1) {
      throw new AggregateError(failures, `${failures.length} cleanup steps failed`, {
        cause: failures[0],
      });
    }
  }, COLD_PANE_GUARD_MS);
  return { skip, setup, stallPane: stallPane.bind(undefined, cleanup) };
}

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

export function toolNames(request: Request): string[] {
  const tools = Array.isArray(request.body.tools) ? request.body.tools : [];
  return tools.map((tool: unknown) =>
    typeof tool === "object" && tool !== null && "name" in tool ? String(tool.name) : ""
  );
}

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

interface PaneOptions
  extends Pick<
    LegionPaneOptions,
    "legion" | "settledWhen" | "selfCheck" | "onFrame" | "env" | "answer"
  > {
  readonly openAsks?: number;
  readonly openAskQuestions?: readonly string[];
  readonly role?: StallRole;
  readonly record?: StallRecord;
  readonly complete?: (record: StallRecord) => Response;
  readonly slowRecord?: boolean;
  readonly repliesAfterNotice?: readonly number[];
  readonly prompt?: string | readonly (string | StallStep)[];
}

async function stallPane(
  cleanup: Cleanup,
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
  const askQueries: URLSearchParams[] = [];
  let explained = 0;
  let reads = 0;
  const roundReport = (): string =>
    JSON.stringify({
      schemaVersion: 1,
      phase: ROLE_PHASE[role].word,
      issue: "STALL-2",
      head: pushedTip,
    });
  const counted =
    (reply: Reply) =>
    (request: Request): readonly Block[] => {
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
  const scripted = replies.map(counted);
  const held = options.repliesAfterNotice ?? [];
  const notices = held.map(() => Promise.withResolvers<void>());
  let noticed = 0;
  let asked = 0;
  const heldReply = (url: URL, body: Record<string, unknown>): Promise<Response> | undefined => {
    const request: Request = { path: url.pathname, body };
    if (url.pathname !== "/anthropic/v1/messages" || isSelfCheck(request)) return undefined;
    const turn = asked;
    asked += 1;
    const reply = scripted[turn];
    const notice = notices[held.indexOf(turn)];
    if (reply === undefined || notice === undefined) return undefined;
    return heldUntilNotice(notice.promise).then(
      () =>
        new Response(messageStream(reply(request), `msg_held_${turn}`), {
          headers: { "content-type": "text/event-stream" },
        })
    );
  };
  let connection: RelayConnection | undefined;
  let relayed = 0;
  const topic = roleTopic(`legion-stall-stall-2-${role}`);
  const roleMessage = async (requests: readonly Request[], summary: string): Promise<void> => {
    if (connection === undefined) {
      const opened = await natsConnection(
        connect,
        run.nats,
        `the role message ${JSON.stringify(summary)}`
      );
      cleanup.push(() => opened.close());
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
      payload: new TextEncoder().encode(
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
    scripted.filter((_, turn) => !held.includes(turn)),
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
      ...(held.length === 0 ? {} : { standinIdleTimeout: 0 }),
      selfCheck: options.selfCheck,
      onFrame: options.onFrame,
      env: {
        ...PANE_IDENTITY,
        ...(options.legion === false ? {} : { LEGION_PROJECT: "stall" }),
        ...options.env,
      },
      prepare: async ({ workspace, bin }) => {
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
        if (url.pathname === ASKS_ROUTE) askQueries.push(url.searchParams);
        if (url.pathname === "/v1/messages/publish") {
          notices[noticed]?.resolve();
          noticed += 1;
        }
        const own = options.answer?.(url, body) ?? heldReply(url, body);
        if (own !== undefined) return own;
        if (url.pathname === ACTIVITY_ROUTE) return new Response(null, { status: 204 });
        if (url.pathname === "/legion/v1/issues/STALL-2/record") {
          reads += 1;
          const issue = {
            ...STALL_STATE.issues["STALL-2"],
            phase: record.phase,
            completionPhase: record.completionPhase,
            completionRetroReport: false,
          };
          if (options.slowRecord !== true && reads <= explained) return Response.json(issue);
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
        if (url.pathname === "/legion/v1/phase/backward") {
          const to = LEGION_PHASES.find((phase) => phase === body.to);
          if (to === undefined) {
            return Response.json({ error: `no phase ${String(body.to)}` }, { status: 400 });
          }
          record.phase = to;
          return Response.json({});
        }
        if (url.pathname === "/legion/v1/claims/ready-for-update") {
          return new Response(null, { status: 204 });
        }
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

const RECORD_READING_OPS: readonly unknown[] = [
  "handoff_complete",
  "read_record",
  "ready_for_update",
];

function recordReadingCalls(pane: StallPane): number {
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

function recordReadsOf(blocks: readonly Block[]): number {
  return blocks.filter(
    (block) =>
      block.type === "tool_use" &&
      block.name === "legion" &&
      RECORD_READING_OPS.includes(block.input.op)
  ).length;
}

export async function expectRemindedOfNothing(pane: StallPane): Promise<void> {
  const answers = pane.owedAnswers();
  const gaps = turnsBeforeEach(pane.requests, pane.turns(), (path) => path === OWED_ROUTE).map(
    ({ turnsBefore }) => turnsBefore
  );
  expect(gaps).toHaveLength(answers.length);
  expect(gaps).toEqual([...new Set(gaps)]);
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
