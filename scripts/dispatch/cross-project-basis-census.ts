import { readFile } from "node:fs/promises";
import { parseArgs } from "node:util";
import { ISSUE_KEY_PATTERN } from "../../packages/contracts/src/dispatch-block-ref";
import { PROJECT_KEY_PATTERN } from "../../packages/contracts/src/dispatch-tools";
import type { ActiveDispatchConfig } from "../../packages/envoy-client/src/dispatch-config";
import { DispatchClient } from "../../packages/envoy-client/src/dispatch-http";
import { formatDispatchWarning } from "../../packages/envoy-client/src/dispatch-warning";
import {
  sessionConfigFile,
  sessionDispatchSettings,
} from "../../packages/envoy-client/src/session-settings";
import { fetchIssueEvents, get, ISSUE_CONCURRENCY } from "./ask-census.ts";

const OPENED_LINE = "Design gate opened on an ancestor's approval.";

const ANCESTOR_LINE = /^- The ancestor is (\S+)\.$/;

const EVENT_LOG_PAGE = 1000;

type DispatchConfig = Pick<ActiveDispatchConfig, "url" | "credential">;

interface LogActor {
  readonly kind: string;
  readonly id: string;
}

interface LogPayload {
  readonly key?: string;
  readonly parent?: string | null;
  readonly status?: string;
  readonly primary_artifact_id?: string;
  readonly id?: string;
  readonly kind?: string;
  readonly approval?: { readonly artifact_id?: string; readonly version?: number };
  readonly answer?: { readonly selected?: readonly string[] } | null;
  readonly resolution?: { readonly kind?: string } | null;
  readonly artifact_id?: string;
  readonly version?: number | { readonly number?: number };
  readonly actor?: LogActor;
  readonly artifact?: {
    readonly id?: string;
    readonly versions?: readonly { readonly number?: number }[];
  };
  readonly body?: string;
}

interface LogEvent {
  readonly id: number;
  readonly seq?: number;
  readonly type: string;
  readonly issue_key: string | null;
  readonly created_at: string;
  readonly actor?: LogActor;
  readonly payload: LogPayload;
}

interface IssueFacts {
  readonly parent: string | null;
  readonly status: string;
  readonly primary: string;
}

interface ReviewFacts {
  readonly state: "approved" | "changes_requested";
  readonly version: number;
  readonly by: string;
}

interface DocumentFacts {
  readonly latestVersion: number;
  readonly review: ReviewFacts | null;
}

interface AnswerFacts {
  readonly by: string;
  readonly selected: readonly string[];
  readonly at: string;
}

interface ResolutionFacts {
  readonly kind: string;
  readonly at: string;
}

interface CensusLookups {
  issueAt(key: string, before: number): IssueFacts | undefined;
  documentAt(artifactId: string, before: number): DocumentFacts;
  closingOf(askId: string): { answer: AnswerFacts | null; resolution: ResolutionFacts | null };
  firstOpeningOf(askId: string): number | undefined;
}

interface CrossProjectAsk {
  readonly issue: string;
  readonly ask: string;
  readonly openedAt: string;
  readonly version: number | null;
  readonly ancestor: string;
  readonly ancestorVersion: number;
}

interface GateOpening {
  readonly issue: string;
  readonly message: string;
  readonly createdAt: string;
  readonly ancestor: string;
}

interface Pair {
  readonly root: string;
  readonly ancestor: string;
}

interface PairAsk {
  readonly ask: string;
  readonly openedAt: string;
  readonly version: number | null;
  readonly onChain: boolean;
  readonly ancestorLatestVersion: number;
  readonly ancestorReview: ReviewFacts | null;
  readonly answer: AnswerFacts | null;
  readonly resolution: ResolutionFacts | null;
}

interface PairReading extends Pair {
  readonly asks: readonly PairAsk[];
  readonly openings: readonly GateOpening[];
}

interface CensusReport {
  readonly asks: readonly CrossProjectAsk[];
  readonly openings: readonly GateOpening[];
  readonly pairs: readonly PairReading[];
}

interface CensusOptions {
  readonly projects: readonly string[];
  readonly from?: string;
  readonly to?: string;
  readonly pairs: readonly Pair[];
}

type RunOptions = CensusOptions & { readonly json: boolean } & (
    | { readonly eventsFile: string }
    | { readonly eventsFile?: undefined; readonly from: string; readonly to: string }
  );

class UnreadIssue extends Error {
  constructor(
    readonly key: string,
    before: number
  ) {
    super(`the log holds no issue event of ${key} before event ${before}`);
  }
}

function projectOf(key: string): string {
  if (!ISSUE_KEY_PATTERN.test(key)) throw new Error(`${key} is not an issue key`);
  return key.slice(0, key.indexOf("-"));
}

function ofAnotherProject(key: string, project: string): boolean {
  return projectOf(key) !== project;
}

function onNamedProject(event: LogEvent, options: CensusOptions): boolean {
  return event.issue_key !== null && options.projects.includes(projectOf(event.issue_key));
}

function actorName(actor: LogActor | undefined): string {
  return actor === undefined ? "" : `${actor.kind}:${actor.id}`;
}

function date(value: string, name: string): number {
  const parsed = Date.parse(value);
  if (Number.isNaN(parsed)) throw new Error(`${name} must be an RFC 3339 time: ${value}`);
  return parsed;
}

function lastBefore<T extends { readonly id: number }>(
  entries: readonly T[] | undefined,
  before: number
): T | undefined {
  let found: T | undefined;
  for (const entry of entries ?? []) {
    if (entry.id >= before) break;
    found = entry;
  }
  return found;
}

function pushTo<T>(map: Map<string, T[]>, key: string, value: T): void {
  const list = map.get(key);
  if (list === undefined) map.set(key, [value]);
  else list.push(value);
}

function eventLookups(events: readonly LogEvent[]): CensusLookups {
  const issues = new Map<string, Array<{ id: number; facts: IssueFacts }>>();
  const versions = new Map<string, Array<{ id: number; version: number }>>();
  const reviews = new Map<string, Array<{ id: number; review: ReviewFacts }>>();
  const answers = new Map<string, AnswerFacts>();
  const resolutions = new Map<string, ResolutionFacts>();
  const openings = new Map<string, number>();
  for (const event of [...events].sort((left, right) => left.id - right.id)) {
    const { payload } = event;
    switch (event.type) {
      case "issue.created":
      case "issue.updated":
      case "issue.closed": {
        const key = payload.key ?? event.issue_key;
        if (key === null || key === undefined) break;
        pushTo(issues, key, {
          id: event.id,
          facts: {
            parent: payload.parent ?? null,
            status: payload.status ?? "",
            primary: payload.primary_artifact_id ?? "",
          },
        });
        break;
      }
      case "artifact.created":
        for (const written of payload.artifact?.versions ?? []) {
          if (payload.artifact?.id !== undefined && written.number !== undefined) {
            pushTo(versions, payload.artifact.id, { id: event.id, version: written.number });
          }
        }
        break;
      case "artifact.version":
        if (
          payload.artifact_id !== undefined &&
          typeof payload.version === "object" &&
          payload.version.number !== undefined
        ) {
          pushTo(versions, payload.artifact_id, { id: event.id, version: payload.version.number });
        }
        break;
      case "artifact.approved":
      case "artifact.changes_requested":
        if (payload.artifact_id !== undefined && typeof payload.version === "number") {
          const reviewer = payload.actor ?? event.actor;
          pushTo(reviews, payload.artifact_id, {
            id: event.id,
            review: {
              state: event.type === "artifact.approved" ? "approved" : "changes_requested",
              version: payload.version,
              by: actorName(reviewer),
            },
          });
        }
        break;
      case "ask.opened":
        if (payload.id !== undefined && !openings.has(payload.id))
          openings.set(payload.id, event.id);
        break;
      case "ask.answered":
        if (payload.id !== undefined) {
          answers.set(payload.id, {
            by: actorName(event.actor),
            selected: payload.answer?.selected ?? [],
            at: event.created_at,
          });
        }
        break;
      case "ask.resolved":
      case "ask.declined":
        if (payload.id !== undefined) {
          resolutions.set(payload.id, {
            kind: payload.resolution?.kind ?? event.type,
            at: event.created_at,
          });
        }
        break;
    }
  }
  return {
    issueAt: (key, before) => lastBefore(issues.get(key), before)?.facts,
    documentAt: (artifactId, before) => {
      const review = lastBefore(reviews.get(artifactId), before)?.review ?? null;
      let latestVersion = Math.max(1, review?.version ?? 1);
      for (const written of versions.get(artifactId) ?? []) {
        if (written.id >= before) break;
        latestVersion = Math.max(latestVersion, written.version);
      }
      return { latestVersion, review };
    },
    closingOf: (askId) => ({
      answer: answers.get(askId) ?? null,
      resolution: resolutions.get(askId) ?? null,
    }),
    firstOpeningOf: (askId) => openings.get(askId),
  };
}

function known(lookups: CensusLookups, key: string, before: number): IssueFacts {
  const facts = lookups.issueAt(key, before);
  if (facts === undefined) throw new UnreadIssue(key, before);
  return facts;
}

function personsApprovalOfLatest(document: DocumentFacts): number | null {
  const { review } = document;
  return review !== null &&
    review.state === "approved" &&
    review.by.startsWith("user:") &&
    review.version === document.latestVersion
    ? review.version
    : null;
}

interface Chain {
  readonly ancestors: readonly string[];
  readonly other: string | null;
  readonly root: boolean;
}

function chainAt(key: string, issue: IssueFacts, before: number, lookups: CensusLookups): Chain {
  const project = projectOf(key);
  const ancestors: string[] = [];
  let root = true;
  let next = issue.parent;
  while (next !== null) {
    if (next === key || ancestors.includes(next)) {
      throw new Error(`the chain of ${key} at event ${before} returns to ${next}`);
    }
    ancestors.push(next);
    if (ofAnotherProject(next, project)) return { ancestors, other: next, root };
    const above = known(lookups, next, before);
    if (above.status !== "done") root = false;
    next = above.parent;
  }
  return { ancestors, other: null, root };
}

function specApprovalOpened(
  event: LogEvent,
  lookups: CensusLookups
): { issue: string; facts: IssueFacts; ask: string } | undefined {
  const { payload } = event;
  if (event.type !== "ask.opened" || payload.kind !== "approval" || event.issue_key === null) {
    return undefined;
  }
  if (payload.id === undefined) return undefined;
  const facts = known(lookups, event.issue_key, event.id);
  if (payload.approval?.artifact_id !== facts.primary) return undefined;
  return { issue: event.issue_key, facts, ask: payload.id };
}

function askRow(event: LogEvent, lookups: CensusLookups): CrossProjectAsk | undefined {
  const opened = specApprovalOpened(event, lookups);
  if (opened === undefined) return undefined;
  const chain = chainAt(opened.issue, opened.facts, event.id, lookups);
  if (!chain.root || chain.other === null) return undefined;
  const ancestor = known(lookups, chain.other, event.id);
  const approved = personsApprovalOfLatest(lookups.documentAt(ancestor.primary, event.id));
  if (approved === null) return undefined;
  return {
    issue: opened.issue,
    ask: opened.ask,
    openedAt: event.created_at,
    version: event.payload.approval?.version ?? null,
    ancestor: chain.other,
    ancestorVersion: approved,
  };
}

function firstOpenings(events: readonly LogEvent[], lookups: CensusLookups): LogEvent[] {
  const seen = new Set<string>();
  return [...events]
    .sort((left, right) => left.id - right.id)
    .filter((event) => {
      const ask = event.payload.id;
      if (event.type !== "ask.opened" || ask === undefined || seen.has(ask)) return false;
      seen.add(ask);
      return (lookups.firstOpeningOf(ask) ?? event.id) >= event.id;
    });
}

function crossProjectAsks(events: readonly LogEvent[], lookups: CensusLookups): CrossProjectAsk[] {
  return firstOpenings(events, lookups).flatMap((event) => askRow(event, lookups) ?? []);
}

function openingOf(event: LogEvent): GateOpening | undefined {
  const { body, id } = event.payload;
  if (event.type !== "comment.created" && event.type !== "message.created") return undefined;
  if (event.issue_key === null) return undefined;
  if (typeof body !== "string" || id === undefined) return undefined;
  const lines = body.split("\n");
  if (lines[0] !== OPENED_LINE) return undefined;
  for (const line of lines) {
    const ancestor = ANCESTOR_LINE.exec(line)?.[1];
    if (ancestor !== undefined && ISSUE_KEY_PATTERN.test(ancestor)) {
      return { issue: event.issue_key, message: id, createdAt: event.created_at, ancestor };
    }
  }
  return undefined;
}

function gateOpenings(events: readonly LogEvent[]): GateOpening[] {
  return events.flatMap((event) => {
    const opening = openingOf(event);
    return opening !== undefined && ofAnotherProject(opening.ancestor, projectOf(opening.issue))
      ? [opening]
      : [];
  });
}

function pairAsk(event: LogEvent, pair: Pair, lookups: CensusLookups): PairAsk | undefined {
  const opened = specApprovalOpened(event, lookups);
  if (opened === undefined || opened.issue !== pair.root) return undefined;
  const chain = chainAt(opened.issue, opened.facts, event.id, lookups);
  const ancestor = known(lookups, pair.ancestor, event.id);
  const document = lookups.documentAt(ancestor.primary, event.id);
  return {
    ask: opened.ask,
    openedAt: event.created_at,
    version: event.payload.approval?.version ?? null,
    onChain: chain.ancestors.includes(pair.ancestor),
    ancestorLatestVersion: document.latestVersion,
    ancestorReview: document.review,
    ...lookups.closingOf(opened.ask),
  };
}

function pairReading(events: readonly LogEvent[], pair: Pair, lookups: CensusLookups): PairReading {
  const onRoot = events.filter((event) => event.issue_key === pair.root);
  return {
    ...pair,
    asks: firstOpenings(onRoot, lookups).flatMap((event) => pairAsk(event, pair, lookups) ?? []),
    openings: onRoot.flatMap((event) => {
      const opening = openingOf(event);
      return opening?.ancestor === pair.ancestor ? [opening] : [];
    }),
  };
}

function inWindow(event: LogEvent, from: number, to: number): boolean {
  const at = date(event.created_at, "an event's created_at");
  return at >= from && at < to;
}

function windowOf(events: readonly LogEvent[], options: CensusOptions): LogEvent[] {
  const from = options.from === undefined ? -Infinity : date(options.from, "--from");
  const to = options.to === undefined ? Infinity : date(options.to, "--to");
  return events.filter((event) => inWindow(event, from, to));
}

function censusReport(
  events: readonly LogEvent[],
  options: CensusOptions,
  lookups: CensusLookups = eventLookups(events)
): CensusReport {
  const window = windowOf(events, options);
  const named = window.filter((event) => onNamedProject(event, options));
  return {
    asks: crossProjectAsks(named, lookups),
    openings: gateOpenings(named),
    pairs: options.pairs.map((pair) => pairReading(window, pair, lookups)),
  };
}

function parseEventsFile(text: string, path: string): LogEvent[] {
  return text.split("\n").flatMap((line, index) => {
    if (line.trim() === "") return [];
    let event: unknown;
    try {
      event = JSON.parse(line);
    } catch {
      throw new Error(`${path}:${index + 1} is not JSON`);
    }
    const { id, type, created_at: createdAt } = (event ?? {}) as Partial<LogEvent>;
    if (typeof id !== "number" || typeof type !== "string" || typeof createdAt !== "string") {
      throw new Error(
        `${path}:${index + 1} is no event: it needs a numeric id, a type and a created_at`
      );
    }
    return [event as LogEvent];
  });
}

async function nextEventId(config: DispatchConfig, after: number): Promise<number | undefined> {
  const [next] = await get<LogEvent[]>(config, `/api/v1/events/log?after=${after}&limit=1`);
  if (next !== undefined && next.id <= after) {
    throw new Error(`GET /api/v1/events/log returned no id after ${after}`);
  }
  return next?.id;
}

async function lastEventId(config: DispatchConfig): Promise<number> {
  let last = await nextEventId(config, 0);
  if (last === undefined) return 0;
  let beyond = last * 2;
  for (let next = await nextEventId(config, beyond); next !== undefined; ) {
    last = next;
    beyond = next * 2;
    next = await nextEventId(config, beyond);
  }
  while (last < beyond) {
    const middle = Math.floor((last + beyond) / 2);
    const next = await nextEventId(config, middle);
    if (next === undefined) beyond = middle;
    else last = next;
  }
  return last;
}

async function readWindow(config: DispatchConfig, from: string, to: string): Promise<LogEvent[]> {
  const fromTime = date(from, "--from");
  const toTime = date(to, "--to");
  const end = await lastEventId(config);
  const events: LogEvent[] = [];
  for (let after = 0; after < end; ) {
    const page = await get<LogEvent[]>(
      config,
      `/api/v1/events/log?after=${after}&limit=${EVENT_LOG_PAGE}`
    );
    const last = page.at(-1);
    if (last === undefined) {
      throw new Error(
        `GET /api/v1/events/log returned no event after ${after}, though the log reached event ${end} when the read began`
      );
    }
    if (last.id <= after) throw new Error(`GET /api/v1/events/log returned no id after ${after}`);
    events.push(...page.filter((event) => event.id <= end && inWindow(event, fromTime, toTime)));
    after = last.id;
  }
  return events;
}

async function readHistories(config: DispatchConfig, keys: readonly string[]): Promise<LogEvent[]> {
  const histories: LogEvent[][] = [];
  let next = 0;
  const reader = async (): Promise<void> => {
    while (next < keys.length) {
      const index = next++;
      const client = new DispatchClient(config.url, config.credential);
      histories[index] = (await fetchIssueEvents(client, keys[index])) as unknown as LogEvent[];
    }
  };
  await Promise.all(Array.from({ length: Math.min(ISSUE_CONCURRENCY, keys.length) }, reader));
  return histories.flat();
}

function unreadIssues(
  window: readonly LogEvent[],
  options: CensusOptions,
  lookups: CensusLookups
): Map<string, string> {
  const unread = new Map<string, string>();
  const step = (read: () => unknown) => {
    try {
      read();
    } catch (error) {
      if (!(error instanceof UnreadIssue)) throw error;
      unread.set(error.key, error.message);
    }
  };
  for (const event of firstOpenings(window, lookups)) {
    if (onNamedProject(event, options)) {
      step(() => askRow(event, lookups));
    }
    for (const pair of options.pairs) {
      if (event.issue_key === pair.root) step(() => pairAsk(event, pair, lookups));
    }
  }
  return unread;
}

async function liveCensus(
  config: DispatchConfig,
  options: CensusOptions & { readonly from: string; readonly to: string }
): Promise<CensusReport> {
  const window = await readWindow(config, options.from, options.to);
  const read = new Map<number, LogEvent>();
  const histories = new Set<string>();
  let fresh = [...new Set(options.pairs.flatMap((pair) => [pair.root, pair.ancestor]))];
  while (true) {
    for (const key of fresh) histories.add(key);
    for (const event of await readHistories(config, fresh)) read.set(event.id, event);
    const unread = unreadIssues(window, options, eventLookups([...read.values()]));
    fresh = [...unread.keys()].filter((key) => !histories.has(key));
    if (fresh.length > 0) continue;
    if (unread.size > 0) throw new Error([...unread.values()].join("; "));
    break;
  }
  for (const event of window) read.set(event.id, event);
  return censusReport(window, options, eventLookups([...read.values()]));
}

function parsePair(value: string): Pair {
  const [root, ancestor, extra] = value.split("=");
  if (
    root === undefined ||
    ancestor === undefined ||
    extra !== undefined ||
    !ISSUE_KEY_PATTERN.test(root) ||
    !ISSUE_KEY_PATTERN.test(ancestor)
  ) {
    throw new Error(`--pair takes ROOT=ANCESTOR, two issue keys: ${value}`);
  }
  return { root, ancestor };
}

function parseArguments(argv: readonly string[]): RunOptions {
  const { values } = parseArgs({
    args: [...argv],
    options: {
      project: { type: "string", multiple: true },
      from: { type: "string" },
      to: { type: "string" },
      pair: { type: "string", multiple: true },
      "events-file": { type: "string" },
      json: { type: "boolean" },
    },
    strict: true,
  });
  const { from, to, "events-file": eventsFile } = values;
  const projects = values.project ?? [];
  if (projects.length === 0) throw new Error("--project is required: name each project to read");
  for (const project of projects) {
    if (!PROJECT_KEY_PATTERN.test(project)) {
      throw new Error(`--project ${project} is not a project key`);
    }
  }
  const fromTime = from === undefined ? undefined : date(from, "--from");
  const toTime = to === undefined ? undefined : date(to, "--to");
  if (fromTime !== undefined && toTime !== undefined && fromTime >= toTime) {
    throw new Error("--from must be before --to");
  }
  const census = {
    projects,
    pairs: (values.pair ?? []).map(parsePair),
    json: values.json === true,
  };
  if (eventsFile === undefined) {
    if (from === undefined || to === undefined) {
      throw new Error("--from and --to are required without --events-file");
    }
    return { ...census, from, to };
  }
  if (eventsFile === "") throw new Error("--events-file requires a file path");
  return {
    ...census,
    eventsFile,
    ...(from === undefined ? {} : { from }),
    ...(to === undefined ? {} : { to }),
  };
}

async function dispatchConfig(): Promise<DispatchConfig> {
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
  return resolution;
}

function printedPairAsk(ask: PairAsk): Record<string, string | number | boolean | null> {
  const review = ask.ancestorReview;
  return {
    ask: ask.ask,
    openedAt: ask.openedAt,
    version: ask.version,
    onChain: ask.onChain,
    ancestorLatestVersion: ask.ancestorLatestVersion,
    ancestorReview: review === null ? null : `${review.state} v${review.version} by ${review.by}`,
    answer:
      ask.answer === null
        ? null
        : `${ask.answer.selected.join(", ")} by ${ask.answer.by} at ${ask.answer.at}`,
    resolution: ask.resolution === null ? null : `${ask.resolution.kind} at ${ask.resolution.at}`,
  };
}

function printCensus(report: CensusReport): void {
  console.log("Spec-approval asks on a root under an approved issue of another project");
  console.table(report.asks);
  console.log("Design gates opened on an ancestor of another project");
  console.table(report.openings);
  for (const pair of report.pairs) {
    console.log(`${pair.root} under ${pair.ancestor}: spec-approval asks`);
    console.table(pair.asks.map(printedPairAsk));
    console.log(`${pair.root} under ${pair.ancestor}: openings that name ${pair.ancestor}`);
    console.table(pair.openings);
  }
}

async function run(options: RunOptions): Promise<void> {
  const report =
    options.eventsFile === undefined
      ? await liveCensus(await dispatchConfig(), options)
      : censusReport(
          parseEventsFile(await readFile(options.eventsFile, "utf8"), options.eventsFile),
          options
        );
  if (options.json) console.log(JSON.stringify(report));
  else printCensus(report);
}

if (import.meta.main) await run(parseArguments(Bun.argv.slice(2)));
