import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { existsSync, writeFileSync } from "node:fs";
import { symlink, writeFile } from "node:fs/promises";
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
import { DEFAULT_STALL_LIMITS } from "@legion/pi-shared/stall-limits";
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
} from "@legion/pi-shared/test/omp-harness";
import { observeAction } from "@legion/test-fixtures/action-observation";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { namesMissing } from "@legion/test-fixtures/names-whole";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary, jjBinary, runTool } from "@legion/test-fixtures/version-control-tools";
import { settled } from "@legion/test-fixtures/wait";
import { connect, headers, StringCodec } from "nats";
import { ACTIVITY_ROUTE, wakeReportsAfter } from "../test/activity-wakes";

const { skip, setup } = ompNatsGuard();

interface StallPane extends Omit<LegionPane, "resume"> {
  readonly completions: () => unknown[];
  readonly publishes: () => Record<string, unknown>[];
  readonly phaseEntries: () => Promise<unknown[]>;
  readonly pushedTip: string;
  readonly roundReport: string;
  readonly owedAnswers: () => LegionOwed[];
  readonly recordReads: () => number;
  readonly askReads: () => AskReadKind[];
  readonly resume: (
    replies: readonly Reply[],
    prompt: string | readonly (string | StallStep)[]
  ) => Promise<void>;
}

function daemonRoutes(pane: Pick<LegionPane, "requests">): string[] {
  return pane.requests
    .map((request) => request.path)
    .filter((requested) => requested.startsWith("/legion/") && requested !== ACTIVITY_ROUTE);
}

function calls(pane: LegionPaneProgress, route: string): number {
  return pane.requests.filter((request) => request.path === route).length;
}

const COMPLETE_ROUTE = "/legion/v1/handoff/complete";
const OWED_ROUTE = "/legion/v1/claims/owed";
const ASKS_ROUTE = "/api/v1/asks/open";

type AskReadKind = "arming" | "turn-end" | "self-check";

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

function stallCounts(entries: readonly unknown[]): number[] {
  const counts = entries.map((entry) =>
    typeof entry === "object" && entry !== null && "count" in entry
      ? Number(entry.count)
      : Number.NaN
  );
  return counts.filter((count, index) => index === 0 || count !== counts[index - 1]);
}

function wakesAfter(pane: LegionPaneProgress, turn: number): number[] {
  return wakeReportsAfter(pane, turn).filter((wake): wake is number => wake !== null);
}

function wakeClearedAfter(pane: LegionPaneProgress, turn: number): boolean {
  const reports = wakeReportsAfter(pane, turn);
  const armed = reports.findIndex((wake) => wake !== null);
  return armed >= 0 && reports.slice(armed + 1).includes(null);
}

function noWakeAfterNewestTurn(pane: LegionPaneProgress): boolean {
  return wakeReportsAfter(pane, pane.turns().length).at(-1) === null;
}

const SETTLED_WITH_NO_WAKE: NonNullable<LegionPaneOptions["settledWhen"]> = {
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

const PANE_IDENTITY = { JJ_USER: "Legion Test", JJ_EMAIL: "legion-test@example.invalid" };

const ROUND_REPORT = "<the round's report>";

const COMPLETE: Reply = [
  {
    type: "tool_use",
    name: "legion",
    input: { op: "handoff_complete", summary: "Stall proof done.", report: ROUND_REPORT },
  },
];

const STALL_WORK = "the implementing phase of STALL-2";

const OWES_NOTHING = { owes: false, work: "" };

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

interface StallRecord {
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

function refuseNotCurrentPhase(record: StallRecord): Response {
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

const COLD_PANE_GUARD_MS = 300_000;

const TWO_LIFE_GUARD_MS = 360_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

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

function toolNames(request: Request): string[] {
  const tools = Array.isArray(request.body.tools) ? request.body.tools : [];
  return tools.map((tool: unknown) =>
    typeof tool === "object" && tool !== null && "name" in tool ? String(tool.name) : ""
  );
}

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
  readonly prompt?: string | readonly (string | StallStep)[];
}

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
  let connection: RelayConnection | undefined;
  let relayed = 0;
  const topic = roleTopic(`legion-stall-stall-2-${role}`);
  const roleMessage = async (requests: readonly Request[], summary: string): Promise<void> => {
    if (connection === undefined) {
      const opened = await connect({ servers: run.nats });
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
        const own = options.answer?.(url, body);
        if (own !== undefined) return own;
        if (url.pathname === "/legion/v1/issues/STALL-2/record") {
          reads += 1;
          const issue = {
            ...STALL_STATE.issues["STALL-2"],
            phase: record.phase,
            completionPhase: record.completionPhase,
            completionRetroReport: false,
          };
          if (options.slowRecord !== true && reads <= explained) return Response.json(issue);
          return Bun.sleep(RECORD_ANSWER_MS).then(() => Response.json(issue));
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

const THIS_FILE = "packages/pi-legion/extensions/legion-phase-stall-omp.test.ts";

type PaneRead<T> = { readonly value: T } | { readonly error: unknown };

function paneRead<T>(read: Promise<T>): Promise<PaneRead<T>> {
  return read.then(
    (value) => ({ value }),
    (error: unknown) => ({ error })
  );
}

function readValue<T>(read: PaneRead<T>): T {
  if ("error" in read) throw read.error;
  return read.value;
}

interface SettledStall extends LegionPaneProgress {
  readonly toolResults: readonly ToolResult[];
  readonly completions: readonly unknown[];
  readonly publishes: readonly Record<string, unknown>[];
  readonly owedAnswers: readonly LegionOwed[];
  readonly recordReads: number;
  readonly pushedTip: string;
  readonly roundReport: string;
}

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
    roundReport: pane.roundReport,
  };
}

interface SettledEntries {
  readonly settled: SettledStall;
  readonly phaseEntries: PaneRead<readonly unknown[]>;
}

interface ReminderReads {
  readonly reminders: PaneRead<readonly unknown[]>;
  readonly phaseEntries: PaneRead<readonly unknown[]>;
}

async function readReminders(pane: StallPane): Promise<ReminderReads> {
  return {
    reminders: await paneRead(pane.transcriptEntries("legion-phase-reminder")),
    phaseEntries: await paneRead(pane.phaseEntries()),
  };
}

interface SettledNothing {
  readonly settled: SettledStall;
  readonly reads: ReminderReads;
}

const RECORD_READING_OPS: readonly unknown[] = [
  "handoff_complete",
  "read_record",
  "ready_for_update",
];

function recordReadingCalls(pane: Pick<LegionPaneProgress, "turns">): number {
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
      COMPLETE,
      [{ type: "text", text: "Reported." }],
    ],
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
    ).toEqual([]);
    expect(settled.completions).toEqual([
      {
        grantId: "stall-grant-1",
        summary: "Stall proof done.",
        verdict: "",
        commit: settled.pushedTip,
        report: settled.roundReport,
      },
    ]);
    const turns = settled.turns();
    expect(turns).toHaveLength(3);
    expect(toolNames(turns[0] as Request)).toContain("legion");
    const offered = legionToolDescription(turns[0] as Request);
    expect(namesMissing(offered, ["`verdict`", "pass|fail"])).toEqual([]);
    expect(userText(turns[0] as Request)).not.toContain("handoff_complete");
    expect(userText(turns[1] as Request)).toContain("written as text");
    expect(userText(turns[1] as Request)).toContain(
      `Your turn ended with ${STALL_WORK} still owed`
    );
    expect(userText(turns[1] as Request)).toContain("repeats at the end of every turn");
    const entries = readValue(phaseEntries);
    expect(stallCounts(entries)).toEqual([0, 1, 0]);
    expect(entries.at(-1)).toMatchObject({ state: "active", count: 0 });
  },
  COLD_PANE_GUARD_MS
);

async function observeKeepsSettling(run: OmpNatsRun): Promise<SettledEntries> {
  const pane = await stallPane(
    run,
    [
      [{ type: "text", text: "Pushed the change." }],
      [{ type: "text", text: "Still pushing." }],
      [{ type: "text", text: "Nearly there." }],
      COMPLETE,
      [{ type: "text", text: "Reported." }],
    ],
    {
      env: { LEGION_STALL_REMINDER_MS: "500", LEGION_STALL_ARCHITECT_AFTER: "2" },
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
    expect(turns).toHaveLength(5);
    for (const index of [1, 2, 3]) {
      expect(userText(turns[index] as Request)).toContain(STALL_WORK);
      expect(userText(turns[index] as Request)).toContain("handoff_complete");
      expect(userText(turns[index] as Request)).toContain("repeats at the end of every turn");
    }
    const entries = readValue(phaseEntries);
    expect(stallCounts(entries)).toEqual([0, 1, 2, 3, 0]);
    expect(entries.at(-1)).toMatchObject({ state: "active", count: 0 });
    expect(
      daemonRoutes(settled)
        .filter((route) => route !== "/legion/v1/claims/turn-outcome")
        .at(-1)
    ).toBe("/legion/v1/claims/owed");
    expect(settled.publishes).toHaveLength(1);
    expect(settled.completions).toHaveLength(1);
    expect(wakesAfter(settled, 5)).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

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
      COMPLETE,
      [{ type: "text", text: "Reported." }],
    ],
    {
      env: { LEGION_STALL_REMINDER_MS: String(reminderMs), LEGION_STALL_ARCHITECT_AFTER: "2" },
      settledWhen: {
        what: "the notice the listener took, the completion, the reply to its tool result, and the report that the reminder its settle armed was cleared",
        done: (progress) =>
          calls(progress, "/v1/messages/publish") >= 2 &&
          calls(progress, COMPLETE_ROUTE) >= 1 &&
          progress.turns().length >= 7 &&
          wakeClearedAfter(progress, 7),
      },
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
    expect(notices[1]?.idempotency_key).toBe(String(notices[0]?.idempotency_key));
    expect(notices[1]?.topic).toBe("notifications.role.legion-stall-stall-1-architect");
    expect(String(notices[1]?.message)).toContain("STALL-2");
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
    expect(settled.turns()).toHaveLength(7);
    expect(settled.completions).toHaveLength(1);
    const wakes = wakesAfter(settled, 7);
    expect(wakes.length).toBeGreaterThan(0);
    for (const wake of wakes) expect(wake).toBeLessThanOrEqual(reminderMs);
    expect(settled.owedAnswers.at(-1)).toEqual(OWES_NOTHING);
    expect(wakeReportsAfter(settled, 7).at(-1)).toBeNull();
  },
  COLD_PANE_GUARD_MS
);

async function observeToolCallResets(run: OmpNatsRun): Promise<SettledEntries> {
  const pane = await stallPane(
    run,
    [
      [{ type: "text", text: "Pushed." }],
      [{ type: "text", text: "Still pushing." }],
      [{ type: "tool_use", name: "bash", input: { command: "echo ran" } }],
      [{ type: "text", text: "Ran the check." }],
      [{ type: "text", text: "Nothing new." }],
      COMPLETE,
      [{ type: "text", text: "Reported." }],
      NEVER,
    ],
    {
      env: { LEGION_STALL_REMINDER_MS: "500", LEGION_STALL_ARCHITECT_AFTER: "3" },
      settledWhen: {
        what: "the completion, the reply to its tool result, and an activity report after that reply that names no reminder wake",
        done: (progress) =>
          calls(progress, COMPLETE_ROUTE) >= 1 &&
          progress.turns().length >= 7 &&
          noWakeAfterNewestTurn(progress),
      },
    }
  );
  return { settled: settledStall(pane), phaseEntries: await paneRead(pane.phaseEntries()) };
}

test.skipIf(skip)(
  "a real tool call between reminders puts the count back to zero, so the architect of a working worker is not told",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, phaseEntries } = await observeAction(
      {
        file: THIS_FILE,
        name: "a real tool call between reminders puts the count back to zero, so the architect of a working worker is not told",
      },
      () => observeToolCallResets(run)
    );

    expect(settled.turns()).toHaveLength(7);
    expect(stallCounts(readValue(phaseEntries))).toEqual([0, 1, 2, 0, 1, 2, 0]);
    expect(settled.publishes).toEqual([]);
    expect(settled.completions).toHaveLength(1);
    expect(settled.owedAnswers.at(-1)).toEqual(OWES_NOTHING);
  },
  COLD_PANE_GUARD_MS
);

async function observeOwesNothing(run: OmpNatsRun): Promise<SettledEntries> {
  const pane = await stallPane(
    run,
    [
      [{ type: "text", text: "I completed this from the shell." }],
      [{ type: "text", text: "Understood." }],
    ],
    {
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

    expect(settled.turns()).toHaveLength(1);
    expect(daemonRoutes(settled)).toContain("/legion/v1/claims/owed");
    expect(settled.publishes).toEqual([]);
    expect(settled.completions).toEqual([]);
    expect(stallCounts(readValue(phaseEntries))).toEqual([0]);
    expect(wakesAfter(settled, 1)).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

interface OwedAsked extends SettledEntries {
  readonly asked: number;
}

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
      settledWhen: {
        what: "the timer's owed check after the continuation reminder's turn, and the report that it cleared the wake",
        done: (progress) =>
          asked >= 2 && progress.turns().length >= 2 && wakeClearedAfter(progress, 2),
      },
      answer: (url) => {
        if (url.pathname !== "/legion/v1/claims/owed") return undefined;
        asked += 1;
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

async function observeDaemonUnreachable(run: OmpNatsRun): Promise<OwedAsked> {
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
      settledWhen: {
        what: "the timer's failed owed read after the continuation reminder's turn, and the report that it cleared the wake",
        done: (progress) =>
          asked >= 2 && progress.turns().length >= 2 && wakeClearedAfter(progress, 2),
      },
      answer: (url) => {
        if (url.pathname !== OWED_ROUTE) return undefined;
        asked += 1;
        return asked === 1
          ? Response.json({ owes: true, work: STALL_WORK })
          : new Response("upstream connect error", { status: 503 });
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
  "with the daemon unreachable when the reminder's timer is due, nothing more is sent and the session reports no reminder wake",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, asked, phaseEntries } = await observeAction(
      {
        file: THIS_FILE,
        name: "with the daemon unreachable when the reminder's timer is due, nothing more is sent and the session reports no reminder wake",
      },
      () => observeDaemonUnreachable(run)
    );

    expect(settled.turns()).toHaveLength(2);
    expect(asked).toBe(2);
    expect(settled.publishes).toEqual([]);
    expect(stallCounts(readValue(phaseEntries))).toEqual([0, 1]);
    const wakes = wakesAfter(settled, 2);
    expect(wakes.length).toBeGreaterThan(0);
    for (const wake of wakes) expect(wake).toBeLessThanOrEqual(500);
    expect(wakeReportsAfter(settled, 2).at(-1)).toBeNull();
  },
  COLD_PANE_GUARD_MS
);

const QUICK_LIMITS = {
  LEGION_STALL_REMINDER_MS: "500",
  LEGION_STALL_ARCHITECT_AFTER: "2",
};

const NEVER: Reply = [{ type: "text", text: "A turn that should never start." }];

function relaunched(cause: string): string {
  return (
    `Your previous process ended because ${cause}. You were not in a turn then. ` +
    "No result of that work will come to you. Your transcript does not say so. " +
    "Before you start any of that work again, check what it already did."
  );
}

const UPDATE_ROUND = "pod:5b2e9d41-7c3a-4f0e-9a61-2d8c4b7e1f03";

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

const ROLE_MESSAGE_WAKE =
  "Your issue's pod had been released while it was idle, and this wake brought it back. " +
  "Your session, your workspace and any work you had not pushed are as you left them. " +
  "The wake is a message somebody published to your role topic (legion-stall-stall-2-implementer) " +
  "while your pod was gone. Envoy keeps a role message for one hour: a message kept for your role " +
  "reaches this session as an Envoy card that shows kept_at, possibly before this task, unless its " +
  "hour ended before you came back, and Envoy tells its sender when it drops one. " +
  "A message sent with keep: false is not kept, and its sender sends it again.";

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

async function observeRefusedCompletion(run: OmpNatsRun): Promise<SettledNothing> {
  const pane = await stallPane(
    run,
    [
      COMPLETE,
      [
        {
          type: "text",
          text: "The daemon refused the completion HANDOFF_NOT_CURRENT_PHASE; the daemon sends my next task.",
        },
      ],
      [{ type: "text", text: "Nothing of STALL-2 is mine until the daemon sends my next task." }],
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

test.skipIf(skip)(
  "a role whose completion was refused HANDOFF_NOT_CURRENT_PHASE is reminded of nothing at the turn ends after it",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { settled, reads } = await observeAction(
      {
        file: THIS_FILE,
        name: "a role whose completion was refused HANDOFF_NOT_CURRENT_PHASE is reminded of nothing at the turn ends after it",
      },
      () => observeRefusedCompletion(run)
    );

    expect(settled.turns()).toHaveLength(3);
    expect(settled.completions).toHaveLength(1);
    expect(settled.toolResults).toContainEqual(
      expect.objectContaining({
        is_error: true,
        text: expect.stringContaining("HANDOFF_NOT_CURRENT_PHASE"),
      })
    );
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  COLD_PANE_GUARD_MS
);

interface HeadPushed extends SettledNothing {
  readonly pushed: string;
  readonly originHead: PaneRead<string>;
}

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

    expect(settled.turns()).toHaveLength(4);
    expect(settled.completions).toHaveLength(1);
    expect(pushed).not.toBe(settled.pushedTip);
    expect(readValue(originHead)).toBe(pushed);
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  COLD_PANE_GUARD_MS
);

async function observeMovedOutInTurn(
  run: OmpNatsRun,
  record: StallRecord
): Promise<SettledNothing> {
  const pane = await stallPane(
    run,
    [
      [call("bash", { command: "echo ran the suite" })],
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

    expect(settled.turns()).toHaveLength(4);
    expect(settled.completions).toEqual([]);
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  COLD_PANE_GUARD_MS
);

interface MovedBack extends SettledNothing {
  readonly phase: LegionPhase;
}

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
    expect(settled.owedAnswers).toEqual([OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  COLD_PANE_GUARD_MS
);

interface Relaunched extends SettledNothing {
  readonly firstLifePhase: LegionPhase;
}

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

    expect(
      settled.requests.filter((request) => request.path === "/legion/v1/claims/register")
    ).toHaveLength(2);
    expect(settled.turns()).toHaveLength(4);
    expect(settled.completions).toHaveLength(1);
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  TWO_LIFE_GUARD_MS
);

interface Replaced extends SettledNothing {
  readonly firstLifeRequests: readonly Request[];
}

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
    expect(settled.turns()).toHaveLength(5);
    expect(settled.completions).toHaveLength(1);
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  TWO_LIFE_GUARD_MS
);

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

    expect(settled.turns()).toHaveLength(4);
    expect(settled.completions).toHaveLength(1);
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
  },
  COLD_PANE_GUARD_MS
);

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

const FRESH_LIMITS = { ...QUICK_LIMITS, LEGION_STALL_RESUME_MS: "500" };

interface BootReminder {
  readonly answer: (url: URL, body: Record<string, unknown>) => undefined;
  readonly asked: () => Promise<void>;
  readonly cleared: () => Promise<void>;
}

function bootReminder(): BootReminder {
  const asked = Promise.withResolvers<void>();
  const cleared = Promise.withResolvers<void>();
  let question = false;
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

    expect(settled.turns()).toHaveLength(1);
    expect(settled.completions).toEqual([]);
    expect(settled.owedAnswers).toEqual([OWES_NOTHING, OWES_NOTHING]);
    expectRemindedOfNothing(settled, reads);
    const reports = settled.requests
      .filter((request) => request.path === ACTIVITY_ROUTE)
      .map((request) => request.body);
    expect(reports.at(-1)).toMatchObject({ activity: { phase: { nextReminderAt: null } } });
  },
  COLD_PANE_GUARD_MS
);

interface FreshControl extends SettledEntries {
  readonly phase: LegionPhase;
}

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

    const turns = settled.turns();
    expect(turns).toHaveLength(3);
    expect(userText(turns[0] as Request)).toContain(
      `Your turn ended with ${STALL_WORK} still owed`
    );
    expect(userText(turns[0] as Request)).toContain("repeats at the end of every turn");
    expect(userText(turns[1] as Request).split("repeats at the end of every turn")).toHaveLength(3);
    expect(settled.owedAnswers).toEqual([owed, owed, OWES_NOTHING]);
    expect(settled.completions).toHaveLength(1);
    expect(phase).toBe("testing");
    expect(stallCounts(readValue(phaseEntries)).filter((count) => count !== 0)).toEqual([1, 2]);
    expect(settled.publishes).toHaveLength(1);
  },
  COLD_PANE_GUARD_MS
);

interface SettledAskReads {
  readonly settled: SettledStall;
  readonly askReads: readonly AskReadKind[];
}

async function observeProceedingSelfCheck(run: OmpNatsRun): Promise<SettledAskReads> {
  const pane = await stallPane(
    run,
    [[{ type: "text", text: "Done." }], [{ type: "text", text: "Understood." }]],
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

    expect(settled.turns()).toHaveLength(1);
    expect(toolNames(settled.turns()[0] as Request)).not.toContain("legion");
    expect(
      settled.requests.map((request) => request.path).filter((p) => p.startsWith("/legion/"))
    ).toEqual([]);
    const selfChecks = settled.selfChecks();
    expect(selfChecks).toHaveLength(1);
    expect(userText(selfChecks[0] as Request)).toContain("WAITING or PROCEEDING");
    expect(askReads).toEqual(["arming", "turn-end", "self-check"]);
  },
  COLD_PANE_GUARD_MS
);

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
    expect(turns).toHaveLength(2);
    expect(userText(turns[0] as Request)).not.toContain("no open ask in Dispatch");
    expect(userText(turns[1] as Request)).toContain(
      "You just said you are waiting on a human for something no open ask in Dispatch covers."
    );
    expect(userText(turns[1] as Request)).toContain("dispatch ask");
    const selfChecks = settled.selfChecks();
    expect(selfChecks).toHaveLength(1);
    expect(userText(selfChecks[0] as Request)).toContain(heldQuestion);
    expect(askReads).toEqual(["arming", "turn-end", "self-check", "turn-end"]);
  },
  COLD_PANE_GUARD_MS
);

const releaseDirectory = temporaryDirectories("legion-phase-stall-release");

const PARKED_ON_JOB_MS = 4_000;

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
      [{ type: "text", text: "The build is done." }],
      [{ type: "text", text: "Still on the change." }],
      NEVER,
    ],
    {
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
        what: "the turn the background job's result woke, the reminder's turn after it, and the activity report of the timer that turn's settle armed",
        done: (progress) =>
          progress.turns().some((turn) => userText(turn).includes("background-done")) &&
          progress.turns().length >= 4 &&
          wakesAfter(progress, 4).length > 0,
      },
    }
  );
  return { settled: settledStall(pane), phaseEntries: await paneRead(pane.phaseEntries()) };
}

test.skipIf(skip)(
  "a turn that ends while the session waits on its own background job gets no reminder, and the job's result wakes it into a turn that is reminded as any other",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const releaseDir = releaseDirectory();
    const { settled, phaseEntries } = await observeAction(
      {
        file: THIS_FILE,
        name: "a turn that ends while the session waits on its own background job gets no reminder, and the job's result wakes it into a turn that is reminded as any other",
      },
      () => observeBackgroundJob(run, releaseDir)
    );

    const turns = settled.turns();
    expect(turns).toHaveLength(4);
    expect(userText(turns[2] as Request)).toContain("background-done");
    expect(
      turns.map((turn) => userText(turn).includes(`Your turn ended with ${STALL_WORK}`))
    ).toEqual([false, false, false, true]);
    const entries = readValue(phaseEntries);
    expect(stallCounts(entries).filter((count) => count !== 0)).toEqual([1]);
    expect(entries.at(-1)).toMatchObject({ state: "active", count: 1 });
    expect(settled.completions).toHaveLength(0);
    const wakes = wakesAfter(settled, 4);
    expect(wakes.length).toBeGreaterThan(0);
    for (const wake of wakes) expect(wake).toBeLessThanOrEqual(DEFAULT_STALL_LIMITS.reminderMs);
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
