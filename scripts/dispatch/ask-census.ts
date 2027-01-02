import { readFile } from "node:fs/promises";
import { parseArgs } from "node:util";
import type {
  ArtifactReviewEventPayload,
  Ask,
  AskApproval,
  DispatchEvent,
} from "../../packages/contracts/src/dispatch-api";
import { MAX_ISSUE_PAGE_LIMIT } from "../../packages/contracts/src/dispatch-api-constants";
import type { IssueListPageV2 } from "../../packages/contracts/src/dispatch-api-v2";
import { requireProjects, rowsOfEveryPage } from "../../packages/contracts/src/whole-list";
import type { ActiveDispatchConfig } from "../../packages/envoy-client/src/dispatch-config";
import {
  DISPATCH_TOOL_DEADLINE_MS,
  DispatchClient,
} from "../../packages/envoy-client/src/dispatch-http";
import { formatDispatchWarning } from "../../packages/envoy-client/src/dispatch-warning";
import {
  sessionConfigFile,
  sessionDispatchSettings,
} from "../../packages/envoy-client/src/session-settings";

const CODES = ["to-do", "design", "may-I-proceed", "operations"] as const;
const EVENT_PAGE_SIZE = 200;
export const ISSUE_CONCURRENCY = 8;

type Code = (typeof CODES)[number];

type DispatchConfig = Pick<ActiveDispatchConfig, "url" | "credential">;

export type CensusAsk = Pick<
  Ask,
  "id" | "created_at" | "kind" | "block_id" | "block_artifact" | "question" | "author"
>;

type RecordedApproval = Pick<AskApproval, "artifact_id">;

interface CensusActor {
  readonly kind: string;
  readonly id: string;
}

export interface CensusEvent {
  readonly id: DispatchEvent["id"];
  readonly type: string;
  readonly actor?: CensusActor;
  readonly payload: {
    readonly id?: Ask["id"];
    readonly kind?: Ask["kind"] | ArtifactReviewEventPayload["kind"];
    readonly ask_id?: ArtifactReviewEventPayload["ask_id"];
    readonly approval?: RecordedApproval;
  };
}

type RecordedEvent = CensusEvent & Pick<DispatchEvent, "seq" | "created_at">;

interface ApprovalRound {
  readonly artifactId: string;
  readonly inboxRows: number;
  readonly arrivals: number;
  readonly humanTurns: number;
  readonly exceedsHumanTurnBudget: boolean;
}

interface AskSummary {
  readonly asks: number;
  readonly decisionBlocks: number;
  readonly standaloneQuestions: number;
  readonly approvalRequests: number;
}

interface SessionSummary {
  readonly sessionId: string;
  readonly machine: string;
  readonly title: string;
  readonly firstAsk: string;
  readonly lastAsk: string;
  readonly asks: number;
}

export interface CensusOptions {
  readonly from: string;
  readonly to: string;
  readonly projects: readonly string[];
  readonly excludedSessionIds: ReadonlySet<string>;
  readonly codesPath?: string;
}

interface RunOptions extends CensusOptions {
  readonly json: boolean;
}

interface MutableApprovalRound {
  readonly start: number;
  inboxRows: number;
  arrivals: number;
  humanTurnKeys: Set<string>;
}

export interface IssueCensus {
  readonly windowAsks: readonly CensusAsk[];
  readonly asks: readonly CensusAsk[];
  readonly issueRow: (AskSummary & { issue: string }) | undefined;
  readonly approvalRounds: Array<ApprovalRound & { issue: string }>;
  readonly standaloneQuestions: Array<CensusAsk & { issue: string }>;
}

interface QuestionRow {
  readonly issue: string;
  readonly ask: string;
  readonly code: Code | "";
  readonly question: string;
}

export interface CensusReport {
  readonly totals: AskSummary;
  readonly issues: readonly (AskSummary & { issue: string })[];
  readonly approvalRounds: readonly (ApprovalRound & { issue: string })[];
  readonly standaloneQuestions: readonly QuestionRow[];
  readonly codingTotals: Record<Code | "uncoded", number>;
  readonly droppedAsks: number;
  readonly sessions: readonly SessionSummary[];
}

function date(value: string, name: string): number {
  const parsed = Date.parse(value);
  if (Number.isNaN(parsed)) throw new Error(`${name} must be an ISO timestamp: ${value}`);
  return parsed;
}

function inWindow(timestamp: string, from: number, to: number): boolean {
  const value = date(timestamp, "timestamp");
  return value >= from && value < to;
}

function printable(text: string): string {
  return text.replace(
    /\p{Cc}/gu,
    (character) => `\\u${(character.codePointAt(0) ?? 0).toString(16).padStart(4, "0")}`
  );
}

function fromExcludedSession(
  actor: CensusActor | undefined,
  excludedSessionIds: ReadonlySet<string>
): boolean {
  return actor?.kind === "session" && excludedSessionIds.has(actor.id);
}

export function filterAsksInWindow<T extends Pick<CensusAsk, "created_at">>(
  asks: readonly T[],
  from: string,
  to: string
): T[] {
  const fromTime = date(from, "from");
  const toTime = date(to, "to");
  return asks.filter((ask) => inWindow(ask.created_at, fromTime, toTime));
}

export function excludeSessionAsks<T extends Pick<CensusAsk, "author">>(
  asks: readonly T[],
  excludedSessionIds: ReadonlySet<string>
): T[] {
  return asks.filter((ask) => !fromExcludedSession(ask.author, excludedSessionIds));
}

function isStandaloneQuestion(ask: Pick<CensusAsk, "kind" | "block_id">): boolean {
  return ask.kind === "question" && ask.block_id === null;
}

export function summarizeAsks(asks: readonly Pick<CensusAsk, "kind" | "block_id">[]): AskSummary {
  let decisionBlocks = 0;
  let standaloneQuestions = 0;
  let approvalRequests = 0;
  for (const ask of asks) {
    if (ask.block_id !== null && ask.block_id !== undefined) decisionBlocks += 1;
    if (isStandaloneQuestion(ask)) standaloneQuestions += 1;
    if (ask.kind === "approval") approvalRequests += 1;
  }
  return { asks: asks.length, decisionBlocks, standaloneQuestions, approvalRequests };
}

function approvalRound(
  rounds: Map<string, MutableApprovalRound>,
  artifactId: string,
  start: number
): MutableApprovalRound {
  const existing = rounds.get(artifactId);
  if (existing !== undefined) return existing;
  const created = { start, inboxRows: 0, arrivals: 0, humanTurnKeys: new Set<string>() };
  rounds.set(artifactId, created);
  return created;
}

export function summarizeApprovalRounds(
  events: readonly CensusEvent[],
  asks: readonly Pick<CensusAsk, "id" | "block_artifact">[]
): ApprovalRound[] {
  const rounds = new Map<string, MutableApprovalRound>();
  const approvalAskArtifacts = new Map<string, string>();
  const blockAskArtifacts = new Map<string, string>();
  for (const ask of asks) {
    if (ask.block_artifact !== undefined) blockAskArtifacts.set(ask.id, ask.block_artifact.id);
  }

  for (const [index, { type, payload }] of events.entries()) {
    if (payload.id === undefined || payload.kind !== "approval" || payload.approval === undefined) {
      continue;
    }
    const artifactId = payload.approval.artifact_id;
    approvalAskArtifacts.set(payload.id, artifactId);
    const round = approvalRound(rounds, artifactId, index);
    if (type === "ask.opened") round.inboxRows += 1;
    if (type === "ask.opened" || type === "ask.handed_back") round.arrivals += 1;
  }

  for (const [index, event] of events.entries()) {
    if (event.actor?.kind !== "user") continue;
    const askId = event.payload.ask_id ?? event.payload.id;
    if (askId === undefined) continue;
    const approvalArtifactId = approvalAskArtifacts.get(askId);
    const artifactId = approvalArtifactId ?? blockAskArtifacts.get(askId);
    const round = artifactId === undefined ? undefined : rounds.get(artifactId);
    if (round === undefined) continue;
    if (approvalArtifactId === undefined && index < round.start) continue;
    if (event.type === "comment.created") round.humanTurnKeys.add(`comment:${event.id}`);
    if (
      event.type === "ask.answered" ||
      event.type === "artifact.approved" ||
      event.type === "artifact.changes_requested"
    ) {
      round.humanTurnKeys.add(`answer:${askId}`);
    }
  }

  return [...rounds]
    .map(([artifactId, round]) => ({
      artifactId,
      inboxRows: round.inboxRows,
      arrivals: round.arrivals,
      humanTurns: round.humanTurnKeys.size,
      exceedsHumanTurnBudget: round.arrivals > round.humanTurnKeys.size + 1,
    }))
    .sort((left, right) => left.artifactId.localeCompare(right.artifactId));
}

export function applyCodes(
  asks: readonly Pick<CensusAsk, "id" | "kind" | "block_id">[],
  codes: Readonly<Record<string, Code>>
): Record<Code | "uncoded", number> {
  const totals: Record<Code | "uncoded", number> = {
    "to-do": 0,
    design: 0,
    "may-I-proceed": 0,
    operations: 0,
    uncoded: 0,
  };
  for (const ask of asks) {
    if (!isStandaloneQuestion(ask)) continue;
    totals[codes[ask.id] ?? "uncoded"] += 1;
  }
  return totals;
}

export function summarizeSessions(
  asks: readonly Pick<CensusAsk, "created_at" | "author">[],
  excludedSessionIds: ReadonlySet<string>
): { dropped: number; sessions: SessionSummary[] } {
  const sessions = new Map<string, SessionSummary>();
  let dropped = 0;
  for (const { author, created_at } of asks) {
    if (author.kind !== "session") continue;
    if (fromExcludedSession(author, excludedSessionIds)) {
      dropped += 1;
      continue;
    }
    const current = sessions.get(author.id);
    sessions.set(
      author.id,
      current === undefined
        ? {
            sessionId: author.id,
            machine: author.origin?.machine ?? "unknown",
            title: author.origin?.session_title ?? "unknown",
            firstAsk: created_at,
            lastAsk: created_at,
            asks: 1,
          }
        : {
            ...current,
            firstAsk: current.firstAsk < created_at ? current.firstAsk : created_at,
            lastAsk: current.lastAsk > created_at ? current.lastAsk : created_at,
            asks: current.asks + 1,
          }
    );
  }
  return {
    dropped,
    sessions: [...sessions.values()].sort(
      (left, right) => right.asks - left.asks || left.sessionId.localeCompare(right.sessionId)
    ),
  };
}

export function parseCodes(source: string): Record<string, Code> {
  const parsed: Record<string, Code> = {};
  for (const [index, line] of source.split("\n").entries()) {
    const trimmed = line.trim();
    if (trimmed === "" || trimmed.startsWith("#")) continue;
    const [askId, code, extra] = trimmed.split(",").map((part) => part.trim());
    if (
      askId === "" ||
      code === undefined ||
      extra !== undefined ||
      !CODES.includes(code as Code)
    ) {
      throw new Error(`invalid code at line ${index + 1}: ${line}`);
    }
    parsed[askId] = code as Code;
  }
  return parsed;
}

function parseArguments(argv: readonly string[]): RunOptions {
  const { values } = parseArgs({
    args: [...argv],
    options: {
      from: { type: "string" },
      to: { type: "string" },
      project: { type: "string", multiple: true },
      "exclude-session": { type: "string", multiple: true },
      codes: { type: "string" },
      json: { type: "boolean" },
    },
    strict: true,
  });
  const { from, to, codes: codesPath } = values;
  const projects = values.project ?? [];
  const excludedSessionIds = new Set(values["exclude-session"]);
  if (from === undefined || to === undefined) throw new Error("--from and --to are required");
  if (date(from, "from") >= date(to, "to")) throw new Error("--from must be before --to");
  if (projects.length === 0) throw new Error("--project is required: name each project to read");
  if (projects.includes("")) throw new Error("--project requires a project key");
  if (excludedSessionIds.has("")) throw new Error("--exclude-session requires a session id");
  if (codesPath === "") throw new Error("--codes requires a file path");
  return {
    from,
    to,
    projects,
    excludedSessionIds,
    json: values.json === true,
    ...(codesPath === undefined ? {} : { codesPath }),
  };
}

export async function get<T>(config: DispatchConfig, path: string): Promise<T> {
  const url = `${config.url}${path}`;
  const deadline = AbortSignal.timeout(DISPATCH_TOOL_DEADLINE_MS);
  const response = await fetch(url, {
    headers: await config.credential.headers("GET", url, undefined, deadline),
    signal: deadline,
  });
  if (!response.ok) throw new Error(`GET ${path}: ${response.status} ${await response.text()}`);
  return (await response.json()) as T;
}

export async function fetchIssueEvents(
  client: DispatchClient,
  issueKey: string
): Promise<RecordedEvent[]> {
  const events: RecordedEvent[] = [];
  let after = 0;
  while (true) {
    const page = (await client.getIssueEvents(
      issueKey,
      after,
      EVENT_PAGE_SIZE
    )) as readonly RecordedEvent[];
    events.push(...page);
    if (page.length < EVENT_PAGE_SIZE) return events;
    const last = page.at(-1);
    if (last === undefined || last.seq <= after) {
      throw new Error(`GET /api/v1/issues/${issueKey}/events returned no seq after ${after}`);
    }
    after = last.seq;
  }
}

async function censusIssue(
  config: DispatchConfig,
  issue: string,
  options: CensusOptions
): Promise<IssueCensus> {
  const fromTime = date(options.from, "from");
  const toTime = date(options.to, "to");
  const client = new DispatchClient(config.url, config.credential);
  const issueAsks = await client.listIssueAsks(issue);
  const windowAsks = filterAsksInWindow(issueAsks, options.from, options.to);
  const asks = excludeSessionAsks(windowAsks, options.excludedSessionIds);
  const events = issueAsks.some((ask) => ask.kind === "approval")
    ? (await fetchIssueEvents(client, issue)).filter(
        (event) =>
          inWindow(event.created_at, fromTime, toTime) &&
          !fromExcludedSession(event.actor, options.excludedSessionIds)
      )
    : [];
  return {
    windowAsks,
    asks,
    issueRow: asks.length === 0 ? undefined : { issue, ...summarizeAsks(asks) },
    approvalRounds: summarizeApprovalRounds(events, issueAsks).map((round) => ({
      issue,
      ...round,
    })),
    standaloneQuestions: asks.filter(isStandaloneQuestion).map((ask) => ({ ...ask, issue })),
  };
}

export async function censusIssues(
  config: DispatchConfig,
  issues: readonly string[],
  options: CensusOptions
): Promise<IssueCensus[]> {
  const census: IssueCensus[] = [];
  let next = 0;
  const reader = async (): Promise<void> => {
    while (next < issues.length) {
      const index = next++;
      census[index] = await censusIssue(config, issues[index], options);
    }
  };
  await Promise.all(Array.from({ length: Math.min(ISSUE_CONCURRENCY, issues.length) }, reader));
  return census;
}

export function censusReport(
  census: readonly IssueCensus[],
  codes: Readonly<Record<string, Code>>,
  excludedSessionIds: ReadonlySet<string>
): CensusReport {
  const questions = census
    .flatMap((issue) => issue.standaloneQuestions)
    .sort((left, right) => left.created_at.localeCompare(right.created_at));
  const sessions = summarizeSessions(
    census.flatMap((issue) => issue.windowAsks),
    excludedSessionIds
  );
  return {
    totals: summarizeAsks(census.flatMap((issue) => issue.asks)),
    issues: census
      .flatMap((issue) => (issue.issueRow === undefined ? [] : [issue.issueRow]))
      .sort((left, right) => right.asks - left.asks || left.issue.localeCompare(right.issue)),
    approvalRounds: census.flatMap((issue) => issue.approvalRounds),
    standaloneQuestions: questions.map((ask) => ({
      issue: ask.issue,
      ask: ask.id,
      code: codes[ask.id] ?? "",
      question: printable(ask.question),
    })),
    codingTotals: applyCodes(questions, codes),
    droppedAsks: sessions.dropped,
    sessions: sessions.sessions.map((session) => ({
      ...session,
      sessionId: printable(session.sessionId),
      machine: printable(session.machine),
      title: printable(session.title),
    })),
  };
}

function printCensus(report: CensusReport): void {
  console.log("Ask totals");
  console.table([report.totals]);
  console.log("Issue counts");
  console.table(report.issues);
  console.log("Approval rounds");
  console.table(report.approvalRounds);
  console.log("Standalone question asks");
  console.table(report.standaloneQuestions);
  console.log("Coding totals");
  console.table([report.codingTotals]);
  console.log(`Excluded asks from old-plugin sessions: ${report.droppedAsks}`);
  console.log("Sessions");
  console.table(report.sessions);
  const flagged = report.approvalRounds.filter((round) => round.exceedsHumanTurnBudget);
  if (flagged.length > 0) {
    console.log("Approval rounds above the human-turn budget");
    console.table(flagged);
  }
}

async function run(options: RunOptions): Promise<void> {
  const { dispatch: resolution, warnings } = await sessionDispatchSettings(
    sessionConfigFile("command", process.env),
    process.env,
    { cwd: process.cwd() }
  );
  for (const warning of warnings) console.error(formatDispatchWarning(warning));
  if (!resolution.enabled) {
    throw new Error(
      resolution.error === null
        ? `Dispatch is not configured: ${resolution.notice}`
        : `dispatch config: ${resolution.error}`
    );
  }
  const config = resolution;
  const codes =
    options.codesPath === undefined ? {} : parseCodes(await readFile(options.codesPath, "utf8"));
  await requireProjects((address) => get(config, address), options.projects);
  const projectIssues = await Promise.all(
    options.projects.map((project) => {
      const query = new URLSearchParams({
        project,
        updated_from: options.from,
        sort: "created",
        limit: `${MAX_ISSUE_PAGE_LIMIT}`,
      });
      return rowsOfEveryPage(`/api/v2/issues?${query}`, (address) =>
        get<IssueListPageV2>(config, address)
      );
    })
  );
  const census = await censusIssues(
    config,
    projectIssues.flat().map((issue) => issue.key),
    options
  );
  const report = censusReport(census, codes, options.excludedSessionIds);
  if (options.json) console.log(JSON.stringify(report));
  else printCensus(report);
}

if (import.meta.main) await run(parseArguments(Bun.argv.slice(2)));
