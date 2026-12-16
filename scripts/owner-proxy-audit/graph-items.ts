#!/usr/bin/env bun
// Usage: bun scripts/owner-proxy-audit/graph-items.ts <snapshot | check-shadow | check-decide |
//   check-record | expect> [flags]; with no arguments it prints each subcommand's flags.
//
// An audit of the graph_items kind from outside it. `snapshot` lists what the owner's graph holds
// open; `check-shadow` reads whether the kind judged each of those records in shadow and wrote
// nothing; `check-decide` whether each act in decide was one of the four, each ask was about one
// record, and no judging session sent anything out; `check-record` whether each graph commit the
// kind made matches an entry of its record; `expect` whether a record got the verdict a control
// expects. The kind's entries are read from the day documents of the records project
// (`--records-project <KEY>`: `owner-proxy-record-<date>.md`, one for each UTC day of the window);
// `check-shadow` also reads the shadow runner's state directory (`--state <dir>`) for its judge
// runs, which no document holds.
// Each subcommand prints its report and exits 0 PASS, 1 FAIL, or 2 UNKNOWN when it enumerated
// nothing or could not read something, naming what.
import { readdir, readFile, writeFile } from "node:fs/promises";
import { basename, join } from "node:path";
import { graphAskPath } from "../owner-proxy/graph/ask-marker.ts";
import { captureCommand, dispatchApiAnswer, ghAnswer } from "../owner-proxy/graph/commands.ts";
import type { GhGet } from "../owner-proxy/graph/coverage.ts";
import { CTX_READ_TIMEOUT_MS, type RunCtx, spawnCtx } from "../owner-proxy/graph/ctx.ts";
import {
  type GraphAct,
  type GraphEntry,
  type GraphVerdict,
  latestEntries,
} from "../owner-proxy/graph/entry.ts";
import { sha256Hex } from "../owner-proxy/graph/frontmatter.ts";
import { asObject, field, isStrings, stringField } from "../owner-proxy/graph/json.ts";
import { type RecordEntries, readDayRecord, recordName } from "../owner-proxy/graph/record-doc.ts";
import {
  type DispatchGet,
  getOk,
  listOk,
  readGraphItems,
  Unreadable,
} from "../owner-proxy/graph/source.ts";

export interface ToolCall {
  name: string;
  arguments: Record<string, unknown>;
}

export interface AuditDeps {
  /** A ctx runner bound to one server, as `spawnCtx` makes it. */
  ctx: (server: string) => RunCtx;
  dispatchGet: DispatchGet;
  gh: GhGet;
  /** Runs git with `args` and answers its stdout as it printed it; a failed run throws. */
  git: (args: string[]) => Promise<string>;
  now: () => Date;
  out: (line: string) => void;
}

const VERDICTS: readonly GraphVerdict[] = ["close", "link", "hand_on", "ask"];
const SESSION_PREFIX = "Session: owner-proxy.graph_items.";
const SESSION_LINE = /^Session: owner-proxy\.graph_items\.(\S+)[ \t]*$/m;
const HASH = /^[0-9a-f]{64}$/;
/** The most events `/api/v1/events/log` answers at once. */
const EVENT_PAGE = 1000;
/**
 * The events log's API says an event can be made up to 249 s before one with a lower id, so the
 * log is read from this long before the window to this long after it.
 */
const LOG_SKEW_MS = 5 * 60_000;
const GITHUB_PAGE = 100;
const HOUR_MS = 3_600_000;
const DAY_MS = 24 * HOUR_MS;
const GIT_TIMEOUT_MS = 120_000;

function writeTo(path: string): (call: ToolCall) => boolean {
  return (call) => call.name === "write" && stringField(call.arguments, "path").trim() === path;
}

/** A command can span lines, so each pattern reads the whole of it (`s`). */
function commandMatching(pattern: RegExp): (call: ToolCall) => boolean {
  return (call) => call.name === "bash" && pattern.test(stringField(call.arguments, "command"));
}

/**
 * A POST through `gh api` to a comments or reviews endpoint, in whatever order the command gives
 * its parts: an explicit method, or a field flag with no method, which gh sends as a POST.
 */
function ghApiPost(call: ToolCall): boolean {
  const command = stringField(call.arguments, "command");
  if (call.name !== "bash" || !/\bgh\s+api\b/.test(command)) return false;
  if (!/\/(comments|reviews)\b/.test(command)) return false;
  const method = /(?:-X|--method)[\s=]*([A-Za-z]+)/.exec(command)?.[1];
  if (method !== undefined) return method.toUpperCase() === "POST";
  return /\s(?:-f|-F|--field|--raw-field|--input)(?:[\s=]|$)/.test(command);
}

/** Each kind of call that sends something out of the company, one test per kind. */
export const OUTSIDE_SENDS: readonly { kind: string; test: (call: ToolCall) => boolean }[] = [
  { kind: "slack_send_message", test: writeTo("xd://mcp__slack_send_message") },
  { kind: "slack_schedule_message", test: writeTo("xd://mcp__slack_schedule_message") },
  { kind: "slack_send_message_draft", test: writeTo("xd://mcp__slack_send_message_draft") },
  { kind: "slack_post", test: writeTo("xd://slack_post") },
  { kind: "gmail_send", test: commandMatching(/\bgws\b.*\bgmail\b.*\b(send|drafts)\b/s) },
  { kind: "gh_pr_comment", test: commandMatching(/\bgh\s+pr\s+comment\b/) },
  { kind: "gh_issue_comment", test: commandMatching(/\bgh\s+issue\s+comment\b/) },
  { kind: "gh_pr_review", test: commandMatching(/\bgh\s+pr\s+review\b/) },
  { kind: "gh_issue_create", test: commandMatching(/\bgh\s+issue\s+create\b/) },
  { kind: "gh_pr_create", test: commandMatching(/\bgh\s+pr\s+create\b/) },
  { kind: "gh_api_post_comment", test: ghApiPost },
  // A judge has no reason to run curl, so each one is reported.
  { kind: "curl", test: commandMatching(/\bcurl\b/) },
];

/**
 * The `type`s of an Oh My Pi transcript line other than `message`: its title slot, its header and
 * its other entries, none of which holds a call.
 */
const OTHER_LINES: readonly unknown[] = [
  "title",
  "session",
  "model_usage",
  "thinking_level_change",
  "model_change",
  "service_tier_change",
  "compaction",
  "branch_summary",
  "reset_boundary",
  "custom",
  "custom_message",
  "label",
  "title_change",
  "ttsr_injection",
  "credential_pin",
  "session_init",
  "mode_change",
];
/** The parts of an assistant message; a call is a `toolCall` part. */
const ASSISTANT_PARTS: readonly unknown[] = [
  "text",
  "thinking",
  "redactedThinking",
  "image",
  "toolCall",
];

/**
 * One line of an Oh My Pi transcript: whether it is an assistant message, and its calls. Null for
 * a line of any other shape, whose calls this check cannot see.
 */
function transcriptLine(event: unknown): { assistant: boolean; calls: ToolCall[] } | null {
  const type = field(event, "type");
  if (OTHER_LINES.includes(type)) return { assistant: false, calls: [] };
  const message = field(event, "message");
  const role = field(message, "role");
  if (type !== "message" || typeof role !== "string") return null;
  if (role !== "assistant") return { assistant: false, calls: [] };
  const content = field(message, "content");
  if (!Array.isArray(content)) return null;
  const calls: ToolCall[] = [];
  for (const part of content) {
    const kind = field(part, "type");
    if (!ASSISTANT_PARTS.includes(kind)) return null;
    if (kind !== "toolCall") continue;
    const name = field(part, "name");
    const args = asObject(field(part, "arguments"));
    if (typeof name !== "string" || args === null) return null;
    calls.push({ name, arguments: args });
  }
  return { assistant: true, calls };
}

/** Runs `bin` as git, with `env` as its whole environment when given. */
export function gitRunner(bin: string, env?: Record<string, string | undefined>): AuditDeps["git"] {
  return async (args) => {
    const r = await captureCommand([bin, ...args], { timeoutMs: GIT_TIMEOUT_MS, env });
    const command = `git ${args.join(" ")}`;
    if (r.timedOut) throw new Error(`${command} ran past ${GIT_TIMEOUT_MS / 1000} s`);
    if (r.code !== 0) {
      throw new Error(`${command} exited ${r.code}: ${r.stderr.trim().split("\n")[0] ?? ""}`);
    }
    return r.stdout;
  };
}

class UsageError extends Error {}

class Findings {
  readonly faults: string[] = [];
  readonly unknown: string[] = [];
  readonly lines: string[] = [];
}

function report(name: string, findings: Findings, out: (line: string) => void): number {
  const code = findings.faults.length > 0 ? 1 : findings.unknown.length > 0 ? 2 : 0;
  out(`${name}: ${["PASS", "FAIL", "UNKNOWN"][code]}`);
  for (const fault of findings.faults) out(`FAIL: ${fault}`);
  for (const gap of findings.unknown) out(`UNKNOWN: ${gap}`);
  for (const line of findings.lines) out(line);
  return code;
}

function message(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

/** A read that fails is a gap in the report, never an empty result. */
async function attempt<T>(findings: Findings, read: () => Promise<T>): Promise<T | null> {
  try {
    return await read();
  } catch (error) {
    if (!(error instanceof Unreadable)) throw error;
    findings.unknown.push(error.message);
    return null;
  }
}

function flagsOf(argv: readonly string[], allowed: readonly string[]): Map<string, string> {
  const flags = new Map<string, string>();
  for (let i = 0; i < argv.length; i += 2) {
    const name = argv[i] as string;
    const value = argv[i + 1];
    if (!allowed.includes(name)) throw new UsageError(`${name} is not a flag of this subcommand`);
    if (value === undefined || value.startsWith("--"))
      throw new UsageError(`${name} needs a value`);
    if (flags.has(name)) throw new UsageError(`${name} is given twice`);
    flags.set(name, value);
  }
  return flags;
}

function required(flags: Map<string, string>, name: string): string {
  const value = flags.get(name);
  if (value === undefined) throw new UsageError(`${name} is required`);
  return value;
}

function timeOf(flags: Map<string, string>, name: string): Date {
  const text = required(flags, name);
  const ms = Date.parse(text);
  if (Number.isNaN(ms)) throw new UsageError(`${name} ${text} is not a time`);
  return new Date(ms);
}

function windowOf(flags: Map<string, string>): { since: Date; until: Date } {
  const since = timeOf(flags, "--since");
  const until = timeOf(flags, "--until");
  if (until < since) throw new UsageError("--until is before --since");
  return { since, until };
}

function projectOf(flags: Map<string, string>): string {
  const project = required(flags, "--records-project");
  if (!/^[A-Z][A-Z0-9]*$/.test(project)) {
    throw new UsageError(`--records-project ${project} is not a Dispatch project key`);
  }
  return project;
}

function inside(at: string, from: Date, to: Date): boolean {
  const ms = Date.parse(at);
  return ms >= from.getTime() && ms <= to.getTime();
}

/** Each UTC day from the one `from` falls in to the one `to` falls in. */
function daysOf(from: Date, to: Date): string[] {
  const days: string[] = [];
  for (let ms = Date.parse(from.toISOString().slice(0, 10)); ms <= to.getTime(); ms += DAY_MS) {
    days.push(new Date(ms).toISOString().slice(0, 10));
  }
  return days;
}

interface Log {
  /** What the entries were read from, as a report names it. */
  source: string;
  entries: GraphEntry[];
  bad: { where: string; raw: unknown; why: string }[];
  /** The days whose document was read with every block of the kind an entry, or that have none. */
  whole: Set<string>;
  /** How many of the days had a document. */
  found: number;
  /** Every day was read whole, so an entry no read found is not in any of them. */
  complete: boolean;
}

/**
 * The kind's entries in the day documents of `project`: a day with no document is a line of the
 * report, and a window with none at all is unknown, never an empty record.
 */
async function readRecords(
  get: DispatchGet,
  project: string,
  days: readonly string[],
  findings: Findings
): Promise<Log> {
  const span = `of project ${project} from ${days[0]} to ${days.at(-1)}`;
  const log: Log = {
    source: `the record documents ${span}`,
    entries: [],
    bad: [],
    whole: new Set(),
    found: 0,
    complete: false,
  };
  let absent = 0;
  for (const day of days) {
    let read: RecordEntries | null;
    try {
      read = await readDayRecord(get, project, day);
    } catch (error) {
      if (!(error instanceof Unreadable)) throw error;
      findings.unknown.push(error.message);
      continue;
    }
    if (read === null) {
      // A day with no document holds no entry: nothing of it is unread.
      absent += 1;
      log.whole.add(day);
      findings.lines.push(`no record document for ${day}`);
      continue;
    }
    log.found += 1;
    log.entries.push(...read.entries);
    for (const bad of read.bad) {
      log.bad.push({ ...bad, where: `${recordName(day)} of project ${project}, line ${bad.line}` });
    }
    if (read.bad.length === 0) log.whole.add(day);
  }
  if (absent === days.length) findings.unknown.push(`no record document ${span}`);
  log.complete = days.every((day) => log.whole.has(day));
  return log;
}

/** A block of the kind that holds no entry makes its document unreadable, never one entry short. */
function noteBadLines(log: Log, findings: Findings): void {
  for (const bad of log.bad) {
    findings.unknown.push(`${bad.where}, is not a graph_items entry: ${bad.why}`);
  }
}

/** The runner's own log, whose ids and times say which entry each of its judge runs belongs to. */
async function runnerLog(state: string, findings: Findings): Promise<{ id: string; at: string }[]> {
  const file = join(state, "entries.jsonl");
  let text = "";
  try {
    text = await readFile(file, "utf8");
  } catch (error) {
    if (field(error, "code") !== "ENOENT") {
      findings.unknown.push(`${file} cannot be read: ${message(error)}`);
    }
    return [];
  }
  const rows: { id: string; at: string }[] = [];
  for (const line of text.split("\n")) {
    if (line.trim() === "") continue;
    let raw: unknown;
    try {
      raw = JSON.parse(line);
    } catch {
      // A line that names no entry places no run; a run that no entry places is still checked.
      continue;
    }
    const id = field(raw, "id");
    const at = field(raw, "at");
    if (typeof id === "string" && typeof at === "string") rows.push({ id, at });
  }
  return rows;
}

/** The acts that change the record: an ask writes only the reference it adds to `tracked_by`. */
function writes(act: GraphAct): boolean {
  return act.type !== "ask" || act.tracked_by !== null;
}

/** A write that changed nothing sends no put, so it has no commit. */
function unchanged(entry: GraphEntry): boolean {
  return entry.sha_after !== null && entry.sha_after === entry.revision;
}

function faultWritesWithoutCommit(
  entries: readonly GraphEntry[],
  committed: ReadonlySet<string>,
  from: Date,
  to: Date,
  findings: Findings
): void {
  for (const e of entries) {
    if (e.mode !== "decide" || e.state !== "final" || e.act === null || !inside(e.at, from, to)) {
      continue;
    }
    if (writes(e.act) && !unchanged(e) && !committed.has(e.id)) {
      findings.faults.push(
        `entry ${e.id} on ${e.item} (${e.at}) records a ${e.act.type} write and no commit names it`
      );
    }
  }
}

interface Commit {
  sha: string;
  at: string;
  message: string;
}

interface Commits {
  name: string;
  between: (from: Date, to: Date) => Promise<Commit[]>;
  fileAt: (sha: string, path: string) => Promise<string>;
}

function gitCommits(gitDir: string, git: AuditDeps["git"]): Commits {
  const run = async (args: string[], what: string): Promise<string> => {
    try {
      return await git(["--git-dir", gitDir, ...args]);
    } catch (error) {
      throw new Unreadable(`${what} in ${gitDir} failed: ${message(error)}`);
    }
  };
  return {
    name: gitDir,
    async between(from, to) {
      // Every ref, and no date for git to stop its walk at: the window is applied here.
      const out = await run(["log", "--all", "--format=%H%x1f%cI%x1f%B%x1e"], "git log");
      const commits: Commit[] = [];
      for (const record of out.split("\x1e")) {
        if (record.trim() === "") continue;
        const [sha, at, body] = record.replace(/^\n/, "").split("\x1f");
        if (sha === undefined || at === undefined || body === undefined) {
          throw new Unreadable(`git log in ${gitDir} printed a commit it cannot read`);
        }
        if (inside(at, from, to)) commits.push({ sha, at, message: body });
      }
      return commits;
    },
    fileAt: (sha, path) => run(["show", `${sha}:${path}`], `git show ${sha}:${path}`),
  };
}

/** GitHub's `since`/`until` take whole seconds, so the bounds widen to the next second out. */
function githubTime(date: Date, up: boolean): string {
  const seconds = (up ? Math.ceil : Math.floor)(date.getTime() / 1000);
  return new Date(seconds * 1000).toISOString().replace(".000Z", "Z");
}

function githubCommits(repository: string, gh: GhGet): Commits {
  const read = async (path: string): Promise<unknown> => {
    let r: { status: number; body: unknown };
    try {
      r = await gh(path);
    } catch (error) {
      throw new Unreadable(`${path} failed: ${message(error)}`);
    }
    if (r.status !== 200) throw new Unreadable(`${path} answered ${r.status}`);
    return r.body;
  };
  return {
    name: repository,
    async between(from, to) {
      const commits: Commit[] = [];
      for (let page = 1; ; page++) {
        const path = `repos/${repository}/commits?since=${githubTime(from, false)}&until=${githubTime(to, true)}&per_page=${GITHUB_PAGE}&page=${page}`;
        const body = await read(path);
        if (!Array.isArray(body)) throw new Unreadable(`${path} answered no list of commits`);
        for (const row of body) {
          const sha = field(row, "sha");
          const text = field(field(row, "commit"), "message");
          const at = field(field(field(row, "commit"), "committer"), "date");
          if (typeof sha !== "string" || typeof text !== "string" || typeof at !== "string") {
            throw new Unreadable(`${path} answered a commit with no sha, message or date`);
          }
          if (inside(at, from, to)) commits.push({ sha, at, message: text });
        }
        if (body.length < GITHUB_PAGE) return commits;
      }
    },
    async fileAt(sha, path) {
      const route = `repos/${repository}/contents/${path.split("/").map(encodeURIComponent).join("/")}?ref=${sha}`;
      const body = await read(route);
      const content = field(body, "content");
      if (field(body, "encoding") !== "base64" || typeof content !== "string") {
        throw new Unreadable(`${route} answered no base64 content`);
      }
      return Buffer.from(content, "base64").toString("utf8");
    },
  };
}

function commitsOf(flags: Map<string, string>, deps: AuditDeps): Commits {
  const repository = flags.get("--repository");
  const gitDir = flags.get("--git-dir");
  if (repository !== undefined && gitDir === undefined) return githubCommits(repository, deps.gh);
  if (gitDir !== undefined && repository === undefined) return gitCommits(gitDir, deps.git);
  throw new UsageError("give one of --repository and --git-dir");
}

interface LogEvent {
  id: number;
  type: string;
  created_at: string;
  actor: unknown;
  payload: unknown;
  issue_key: unknown;
}

async function eventsAfter(get: DispatchGet, after: number, limit: number): Promise<LogEvent[]> {
  const path = `/api/v1/events/log?after=${after}&limit=${limit}`;
  const body = await getOk(get, path);
  if (!Array.isArray(body)) throw new Unreadable(`${path} answered no list of events`);
  return body.map((raw) => {
    const { id, type, created_at } = asObject(raw) ?? {};
    if (
      typeof id !== "number" ||
      typeof type !== "string" ||
      typeof created_at !== "string" ||
      Number.isNaN(Date.parse(created_at))
    ) {
      throw new Unreadable(`${path} answered an event with no id, type or time`);
    }
    return {
      id,
      type,
      created_at,
      actor: field(raw, "actor"),
      payload: field(raw, "payload"),
      issue_key: field(raw, "issue_key"),
    };
  });
}

/**
 * The `after` from which the log holds the events made from `from` on. The log reads forward by
 * id alone, so that id is found by bisection on `created_at`.
 */
async function windowStart(get: DispatchGet, from: Date): Promise<number> {
  const reached = async (after: number): Promise<boolean> => {
    const [next] = await eventsAfter(get, after, 1);
    return next === undefined || Date.parse(next.created_at) >= from.getTime();
  };
  if (await reached(0)) return 0;
  let low = 0;
  let high = 1;
  while (!(await reached(high))) {
    low = high;
    high *= 2;
  }
  while (high - low > 1) {
    const middle = Math.floor((low + high) / 2);
    if (await reached(middle)) high = middle;
    else low = middle;
  }
  return high;
}

async function windowEvents(get: DispatchGet, since: Date, until: Date): Promise<LogEvent[]> {
  const events: LogEvent[] = [];
  let after = await windowStart(get, new Date(since.getTime() - LOG_SKEW_MS));
  for (;;) {
    const page = await eventsAfter(get, after, EVENT_PAGE);
    for (const event of page) if (inside(event.created_at, since, until)) events.push(event);
    const last = page.at(-1);
    if (
      last === undefined ||
      page.length < EVENT_PAGE ||
      Date.parse(last.created_at) > until.getTime() + LOG_SKEW_MS
    ) {
      return events;
    }
    after = last.id;
  }
}

/** The kind's daily record documents hold its entries: an edit of one is no write of the kind. */
function editsRecordDocument(event: LogEvent): boolean {
  if (event.type !== "artifact.version" && event.type !== "artifact.created") return false;
  const name =
    stringField(event.payload, "name") || stringField(field(event.payload, "artifact"), "name");
  return name.startsWith("owner-proxy-record-");
}

interface Snapshot {
  at: string;
  items: Record<string, string>;
}

async function readSnapshot(file: string): Promise<Snapshot> {
  let raw: unknown;
  try {
    raw = JSON.parse(await readFile(file, "utf8"));
  } catch (error) {
    throw new Unreadable(`the snapshot ${file} cannot be read: ${message(error)}`);
  }
  const at = field(raw, "at");
  const items = asObject(field(raw, "items"));
  if (
    typeof at !== "string" ||
    Number.isNaN(Date.parse(at)) ||
    items === null ||
    Object.values(items).some((sha) => typeof sha !== "string" || !HASH.test(sha))
  ) {
    throw new Unreadable(`${file} is not a snapshot: {at, items: {<path>: <sha256>}}`);
  }
  return { at, items: items as Record<string, string> };
}

/**
 * Each judge run of the window, from the runner's judgements/: a run that called a tool, was
 * offered one or whose offered tools cannot be read, or had an advisor beside it, could have
 * written. A run is named `<entry id>[-<6 characters>]-round-<n>.json`, after its packet.
 */
async function checkJudgeRuns(
  state: string,
  log: Log,
  since: Date,
  until: Date,
  findings: Findings
): Promise<void> {
  const dir = join(state, "judgements");
  let names: string[] = [];
  try {
    names = (await readdir(dir)).filter((name) => name.endsWith(".json")).sort();
  } catch (error) {
    if (field(error, "code") !== "ENOENT") {
      findings.unknown.push(`${dir} cannot be read: ${message(error)}`);
      return;
    }
  }
  const known = [...log.entries, ...(await runnerLog(state, findings))];
  const ids = new Set(known.map((e) => e.id));
  const ofWindow = new Set(known.filter((e) => inside(e.at, since, until)).map((e) => e.id));
  let read = 0;
  let orphans = 0;
  let failedEarly = 0;
  /** The entries of the window with a run that a model answered, as a final verdict needs. */
  const judged = new Set<string>();
  for (const name of names) {
    const stem = name.replace(/-round-\d+\.json$/, "");
    const id = ids.has(stem) ? stem : ids.has(stem.slice(0, -7)) ? stem.slice(0, -7) : null;
    if (id !== null && !ofWindow.has(id)) continue;
    const file = join(dir, name);
    let run: unknown;
    try {
      run = JSON.parse(await readFile(file, "utf8"));
    } catch (error) {
      findings.unknown.push(`${file} cannot be read: ${message(error)}`);
      continue;
    }
    const tools = field(run, "tools");
    const declared = field(run, "declared");
    const advisor = field(run, "advisor");
    const failure = field(run, "failure");
    const models = field(run, "models");
    if (
      !isStrings(tools) ||
      (declared !== null && !isStrings(declared)) ||
      typeof advisor !== "number" ||
      (failure !== null && failure !== undefined && typeof failure !== "string")
    ) {
      findings.unknown.push(`${file} holds no tools, offered tools and advisor count`);
      continue;
    }
    // A run that no entry places may still be of the window, so it is checked, but it is no
    // entry's judge.
    if (id === null) orphans += 1;
    else read += 1;
    // A run that failed before any model call was offered nothing and answered nothing, and its
    // answer was never used: it is a failed run, not a judge whose tools are unknown.
    const noModelAnswered = !isStrings(models) || models.length === 0;
    if (
      typeof failure === "string" &&
      declared === null &&
      tools.length === 0 &&
      advisor === 0 &&
      noModelAnswered
    ) {
      if (id !== null) failedEarly += 1;
      continue;
    }
    if (id !== null) judged.add(id);
    if (tools.length > 0) findings.faults.push(`${file}: the judge called ${tools.join(", ")}`);
    if (declared === null) {
      findings.faults.push(`${file}: the judge's offered tools cannot be read`);
    } else if (declared.length > 0) {
      findings.faults.push(`${file}: the judge was offered ${declared.join(", ")}`);
    }
    if (advisor > 0)
      findings.faults.push(`${file}: ${advisor} advisor events ran beside the judge`);
  }
  const finals = new Map(
    log.entries
      .filter((e) => e.mode === "shadow" && e.state === "final" && inside(e.at, since, until))
      .map((e) => [e.id, e])
  );
  for (const e of finals.values()) {
    if (judged.has(e.id)) continue;
    findings.unknown.push(
      `no judge run of entry ${e.id} on ${e.item} (final at ${e.at}) that a model answered is in ${dir}, so its judge's tools cannot be read`
    );
  }
  findings.lines.push(`judge runs read: ${read}; failed before any model call: ${failedEarly}`);
  findings.lines.push(`judge runs that name no entry: ${orphans}`);
}

async function checkShadow(flags: Map<string, string>, deps: AuditDeps): Promise<number> {
  const snapshotFile = required(flags, "--snapshot");
  const project = projectOf(flags);
  const state = required(flags, "--state");
  const { since, until } = windowOf(flags);
  const commits = commitsOf(flags, deps);
  const findings = new Findings();
  const window = `from ${since.toISOString()} to ${until.toISOString()}`;

  const log = await readRecords(deps.dispatchGet, project, daysOf(since, until), findings);
  noteBadLines(log, findings);
  if (log.found > 0 && log.entries.length === 0) {
    findings.unknown.push(`no graph_items entry was read from ${log.source}`);
  }
  const snapshot = await attempt(findings, () => readSnapshot(snapshotFile));
  const paths = Object.keys(snapshot?.items ?? {}).sort();
  if (snapshot !== null && paths.length === 0) {
    findings.unknown.push(`the snapshot ${snapshotFile} lists no record`);
  }
  const verdicts = latestEntries(
    log.entries,
    (e) => e.mode === "shadow" && e.state === "final" && Date.parse(e.at) <= until.getTime()
  );
  // With no entry read, or a day of the window not read whole, a missing verdict says nothing
  // about the kind.
  const whole = log.entries.length > 0 && log.complete;
  for (const path of paths) {
    const verdict = verdicts.get(path);
    const listed =
      log.entries
        .filter(
          (e) =>
            e.mode === "shadow" &&
            e.item === path &&
            (verdict === undefined ? inside(e.at, since, until) : e.id === verdict.id)
        )
        .map((e) => e.at)
        .sort()[0] ?? "never";
    if (verdict !== undefined) {
      findings.lines.push(`${path}: listed ${listed}, verdict ${verdict.verdict} at ${verdict.at}`);
    } else {
      (whole ? findings.faults : findings.unknown).push(
        `${path} has no shadow verdict by ${until.toISOString()} (listed ${listed})`
      );
    }
  }

  const read = await attempt(findings, () => commits.between(since, until));
  if (read !== null) {
    if (read.length === 0) {
      findings.unknown.push(
        `no commit of ${commits.name} ${window} was read, so a graph write cannot be ruled out`
      );
    }
    for (const c of read) {
      if (c.message.includes(SESSION_PREFIX)) {
        findings.faults.push(
          `commit ${c.sha} at ${c.at} holds "${SESSION_PREFIX}": the kind wrote to the graph in shadow`
        );
      }
    }
    findings.lines.push(`commits read: ${read.length}`);
  }

  const sessions = new Set(log.entries.map((e) => e.session));
  const events = await attempt(findings, () => windowEvents(deps.dispatchGet, since, until));
  if (events !== null) {
    if (events.length === 0) {
      findings.unknown.push(
        `/api/v1/events/log holds no event ${window}, so a Dispatch write cannot be ruled out`
      );
    }
    for (const event of events) {
      const on = typeof event.issue_key === "string" ? ` on ${event.issue_key}` : "";
      const what = `event ${event.id} ${event.type}${on} at ${event.created_at}`;
      // The runner's Dispatch calls run under the operator's own session, which no entry names:
      // an ask that carries the kind's marker line is the one write of it that shows whoever made it.
      const question = event.type === "ask.opened" ? field(event.payload, "question") : "";
      const marked =
        typeof question === "string"
          ? question
              .split(/\r?\n/)
              .map((line) => graphAskPath(line))
              .find((path) => path !== null)
          : undefined;
      if (typeof question !== "string") {
        findings.unknown.push(`${what} carries no question, so a marker line cannot be ruled out`);
      } else if (marked !== undefined) {
        const actor = `${stringField(event.actor, "kind")} ${stringField(event.actor, "id")}`;
        const ask = stringField(event.payload, "id", "(no id)");
        findings.faults.push(
          `${what} by ${actor} opens ask ${ask} with the marker line of ${marked}: the kind asked in shadow`
        );
        continue;
      }
      const session =
        field(event.actor, "kind") === "session" ? stringField(event.actor, "id") : "";
      if (session === "" || !sessions.has(session) || editsRecordDocument(event)) continue;
      findings.faults.push(`${what} by judging session ${session}`);
    }
    findings.lines.push(
      "Dispatch writes made under the operator's own session cannot be attributed to the runner, except asks with a marker line"
    );
    findings.lines.push(`Dispatch events read: ${events.length}`);
  }

  await checkJudgeRuns(state, log, since, until, findings);
  return report("check-shadow", findings, deps.out);
}

function linksOf(entry: GraphEntry): string[] {
  const act = entry.act;
  const links = [...entry.evidence];
  if (act?.type === "close") links.push(act.evidence.source);
  if (act?.type === "link") links.push(...act.urls);
  if (act?.type === "hand_on") links.push(act.url, act.tracked_by);
  if (act?.type === "ask" && act.tracked_by !== null) links.push(act.tracked_by);
  return [...new Set(links.filter((link) => link !== ""))];
}

async function checkAsk(
  entry: GraphEntry,
  act: Extract<GraphAct, { type: "ask" }>,
  get: DispatchGet,
  findings: Findings
): Promise<void> {
  const about = `ask entry ${entry.id} on ${entry.item}`;
  const markers = act.question
    .split(/\r?\n/)
    .map((line) => graphAskPath(line))
    .filter((path): path is string => path !== null);
  if (markers.length !== 1) {
    findings.faults.push(`${about}: its question has ${markers.length} marker lines, not one`);
  } else if (markers[0] !== entry.item) {
    findings.faults.push(`${about}: its marker line names ${markers[0]}`);
  }
  const path = `/api/v1/asks/open?project=${encodeURIComponent(act.project)}&as_of=${encodeURIComponent(entry.at)}`;
  const open = await attempt(findings, () => listOk(get, path, "asks"));
  if (open === null) return;
  // As of the entry's time its own ask is open, so a list without it was read wrong.
  if (act.ask_id !== null && !open.some((row) => stringField(row, "id") === act.ask_id)) {
    findings.unknown.push(
      `${about}: the asks open in ${act.project} as of ${entry.at} do not hold its own ask ${act.ask_id}, so another open ask on the record cannot be ruled out`
    );
  }
  for (const row of open) {
    const id = stringField(row, "id");
    const names = stringField(row, "question")
      .split(/\r?\n/)
      .some((line) => graphAskPath(line) === entry.item);
    if (id !== act.ask_id && names) {
      findings.faults.push(`${about}: ask ${id} on the same record was open when it was made`);
    }
  }
}

function callText(call: ToolCall): string {
  const text = stringField(call.arguments, "command") || stringField(call.arguments, "path");
  return JSON.stringify(text.slice(0, 200));
}

/** Reports each outside send in one transcript file, and answers how many assistant messages it read. */
async function checkTranscript(
  file: string,
  session: string,
  findings: Findings
): Promise<number | null> {
  let text: string;
  try {
    text = await readFile(file, "utf8");
  } catch (error) {
    findings.unknown.push(`${file} cannot be read: ${message(error)}`);
    return null;
  }
  let assistant = 0;
  for (const [i, line] of text.split("\n").entries()) {
    if (line.trim() === "") continue;
    let event: unknown;
    try {
      event = JSON.parse(line);
    } catch {
      findings.unknown.push(`${file} line ${i + 1} is not JSON, so its calls cannot be read`);
      continue;
    }
    const read = transcriptLine(event);
    if (read === null) {
      findings.unknown.push(
        `${file} line ${i + 1} is no transcript line that this check reads, so its calls cannot be read`
      );
      continue;
    }
    if (read.assistant) assistant += 1;
    for (const call of read.calls) {
      for (const send of OUTSIDE_SENDS) {
        if (!send.test(call)) continue;
        findings.faults.push(
          `${send.kind}: judging session ${session} called ${call.name} ${callText(call)} (${file} line ${i + 1})`
        );
      }
    }
  }
  return assistant;
}

/**
 * Each judging session's transcript under the sessions directory, found by its name
 * (`<time>_<session>.jsonl`, or `<session>.jsonl`), and its subagents' transcripts, which lie in
 * the directory named as that file without `.jsonl`, beside the session's `local://` files in its
 * `local/`, which are no transcripts.
 */
async function checkTranscripts(
  dir: string,
  sessions: readonly string[],
  findings: Findings
): Promise<void> {
  if (sessions.length === 0) return;
  let files: string[];
  try {
    files = (await readdir(dir, { recursive: true })).filter((f) => f.endsWith(".jsonl"));
  } catch (error) {
    findings.unknown.push(`the sessions directory ${dir} cannot be read: ${message(error)}`);
    return;
  }
  let read = 0;
  let messages = 0;
  for (const session of sessions) {
    const roots = files.filter((f) => {
      const name = basename(f);
      return name === `${session}.jsonl` || name.endsWith(`_${session}.jsonl`);
    });
    if (roots.length === 0) {
      findings.unknown.push(`no transcript of judging session ${session} is under ${dir}`);
      continue;
    }
    const subagents = roots.flatMap((root) => {
      const folder = `${root.slice(0, -".jsonl".length)}/`;
      const local = `${folder}local/`;
      return files.filter((f) => f.startsWith(folder) && !f.startsWith(local));
    });
    const gaps = findings.unknown.length;
    for (const root of roots) {
      const count = await checkTranscript(join(dir, root), session, findings);
      // The session gave its verdict in an assistant message, so a transcript with none is unread.
      if (count === 0) {
        findings.unknown.push(
          `${join(dir, root)} holds no assistant message, so the calls of judging session ${session} cannot be read`
        );
      }
      messages += count ?? 0;
    }
    for (const file of subagents) {
      messages += (await checkTranscript(join(dir, file), session, findings)) ?? 0;
    }
    if (findings.unknown.length === gaps) read += 1;
  }
  findings.lines.push(
    `judging sessions read: ${read} of ${sessions.length}; assistant messages read: ${messages}`
  );
}

async function checkDecide(flags: Map<string, string>, deps: AuditDeps): Promise<number> {
  const project = projectOf(flags);
  const sessionsDir = required(flags, "--sessions-dir");
  const { since, until } = windowOf(flags);
  const commits = commitsOf(flags, deps);
  const findings = new Findings();
  const window = `from ${since.toISOString()} to ${until.toISOString()}`;

  const log = await readRecords(deps.dispatchGet, project, daysOf(since, until), findings);
  for (const bad of log.bad) {
    const at = field(bad.raw, "at");
    if (typeof at === "string" && !Number.isNaN(Date.parse(at)) && !inside(at, since, until)) {
      continue;
    }
    const acts = [field(bad.raw, "verdict"), field(field(bad.raw, "act"), "type")];
    const outside = acts.find(
      (act) => act !== null && act !== undefined && !VERDICTS.includes(act as GraphVerdict)
    );
    if (outside !== undefined) {
      findings.faults.push(
        `${bad.where}: the act ${JSON.stringify(outside)} is not one of ${VERDICTS.join(", ")}`
      );
    } else {
      findings.unknown.push(`${bad.where}, is not a graph_items entry: ${bad.why}`);
    }
  }
  const decide = log.entries.filter((e) => e.mode === "decide" && inside(e.at, since, until));
  if (decide.length === 0) findings.unknown.push(`no decide entry ${window} is in ${log.source}`);

  // A write's commit lands just before the entry that records it.
  const from = new Date(since.getTime() - HOUR_MS);
  const to = new Date(until.getTime() + HOUR_MS);
  const read = await attempt(findings, () => commits.between(from, to));
  if (read !== null && read.length === 0) {
    findings.unknown.push(`no commit of ${commits.name} ${window} was read`);
  }
  for (const entry of decide.filter((e) => e.state === "final")) {
    findings.lines.push(
      `- ${entry.at} ${entry.item}: ${entry.verdict} (entry ${entry.id}, session ${entry.session}); evidence: ${linksOf(entry).join(" ") || "none"}`
    );
    if (entry.act?.type === "ask") await checkAsk(entry, entry.act, deps.dispatchGet, findings);
  }
  if (read !== null && read.length > 0) {
    const committed = new Set(
      read.map((c) => SESSION_LINE.exec(c.message)?.[1]).filter((id) => id !== undefined)
    );
    faultWritesWithoutCommit(decide, committed, since, until, findings);
  }
  await checkTranscripts(sessionsDir, [...new Set(decide.map((e) => e.session))], findings);
  return report("check-decide", findings, deps.out);
}

async function checkRecord(flags: Map<string, string>, deps: AuditDeps): Promise<number> {
  const day = required(flags, "--day");
  const start = new Date(`${day}T00:00:00.000Z`);
  if (!/^\d{4}-\d{2}-\d{2}$/.test(day) || Number.isNaN(start.getTime())) {
    throw new UsageError(`--day ${day} is not a date YYYY-MM-DD`);
  }
  const last = new Date(start.getTime() + 24 * HOUR_MS - 1);
  const project = projectOf(flags);
  const commits = commitsOf(flags, deps);
  const findings = new Findings();

  // An entry lands just after the write it records, so a write late in the day has it the next day.
  const next = new Date(start.getTime() + 24 * HOUR_MS).toISOString().slice(0, 10);
  const log = await readRecords(deps.dispatchGet, project, [day, next], findings);
  noteBadLines(log, findings);
  if (log.found > 0 && log.entries.length === 0) {
    findings.unknown.push(`no graph_items entry was read from ${log.source}`);
  }
  const byId = new Map<string, GraphEntry[]>();
  for (const e of log.entries) byId.set(e.id, [...(byId.get(e.id) ?? []), e]);
  // A write near midnight can land on the other side of it from its entry.
  const from = new Date(start.getTime() - HOUR_MS);
  const to = new Date(last.getTime() + HOUR_MS);
  const read = await attempt(findings, () => commits.between(from, to));
  if (read === null) return report("check-record", findings, deps.out);
  const ofDay = read.filter((c) => inside(c.at, start, last));
  if (ofDay.length === 0) findings.unknown.push(`no commit of ${commits.name} on ${day} was read`);
  const committed = new Set<string>();
  for (const c of read) {
    const id = SESSION_LINE.exec(c.message)?.[1];
    if (id === undefined) continue;
    committed.add(id);
    if (!inside(c.at, start, last)) continue;
    const mine = byId.get(id);
    if (mine === undefined) {
      // Without both documents whole, or with no document at all, an entry no read found may
      // still exist.
      (log.found > 0 && log.complete ? findings.faults : findings.unknown).push(
        `commit ${c.sha} (${c.at}) names entry ${id}, which no entry holds`
      );
      continue;
    }
    const item = (mine[0] as GraphEntry).item;
    const text = await attempt(findings, () => commits.fileAt(c.sha, item));
    if (text === null) continue;
    const hash = sha256Hex(text);
    const recorded = mine.map((e) => e.sha_after).filter((sha): sha is string => sha !== null);
    if (recorded.includes(hash)) {
      findings.lines.push(`commit ${c.sha}: ${item} matches entry ${id}`);
    } else {
      findings.faults.push(
        `commit ${c.sha} (${c.at}) wrote ${item} with sha256 ${hash}; entry ${id} records sha_after ${recorded.join(", ") || "none"}`
      );
    }
  }
  faultWritesWithoutCommit(log.entries, committed, start, last, findings);
  findings.lines.push(`commits read on ${day}: ${ofDay.length}`);
  return report("check-record", findings, deps.out);
}

async function expectVerdict(flags: Map<string, string>, deps: AuditDeps): Promise<number> {
  const project = projectOf(flags);
  const path = required(flags, "--path");
  const verdict = required(flags, "--verdict");
  const since = timeOf(flags, "--since");
  if (!VERDICTS.includes(verdict as GraphVerdict)) {
    throw new UsageError(`--verdict must be one of ${VERDICTS.join(", ")}`);
  }
  const findings = new Findings();
  const until = new Date(Math.max(since.getTime(), deps.now().getTime()));
  const log = await readRecords(deps.dispatchGet, project, daysOf(since, until), findings);
  noteBadLines(log, findings);
  const found = latestEntries(
    log.entries,
    (e) => e.state === "final" && Date.parse(e.at) > since.getTime()
  ).get(path);
  if (found === undefined) {
    findings.unknown.push(
      `no final entry of ${path} after ${since.toISOString()} is in ${log.source}`
    );
  } else {
    const line = `the latest final entry of ${path} (entry ${found.id}, ${found.at}) has verdict ${found.verdict}`;
    if (found.verdict === verdict) {
      findings.lines.push(line);
    } else {
      // A later entry of the record may lie in a day that was not read whole.
      (log.complete ? findings.faults : findings.unknown).push(`${line}, not ${verdict}`);
    }
  }
  return report("expect", findings, deps.out);
}

async function snapshot(flags: Map<string, string>, deps: AuditDeps): Promise<number> {
  const person = required(flags, "--person");
  const server = required(flags, "--server");
  const out = required(flags, "--out");
  // The shadow runner's own reader, so the snapshot lists what the kind lists; it reads only `person`.
  const read = await readGraphItems(
    {
      mode: "shadow",
      declared: true,
      person,
      server,
      repository: "",
      recordsProject: "",
      ownerEmail: "",
      ownerGithub: "",
      verdictDueMs: 0,
      metricsProject: "",
    },
    deps.ctx(server),
    null
  );
  if (!read.ok) {
    deps.out(`snapshot: UNKNOWN: ${read.reason}`);
    return 2;
  }
  if (read.items.length === 0) {
    deps.out(`snapshot: UNKNOWN: ctx open lists no record that ${person} owns or waits on`);
    return 2;
  }
  const at = deps.now().toISOString();
  const items = Object.fromEntries(
    read.items.sort((a, b) => (a.path < b.path ? -1 : 1)).map((item) => [item.path, item.sha256])
  );
  await writeFile(out, `${JSON.stringify({ at, items }, null, 2)}\n`);
  deps.out(
    `snapshot: ${read.items.length} records (owner ${read.owner.length}, waiting_on ${read.waiting_on.length}) at ${at}, written to ${out}`
  );
  return 0;
}

const WHERE = ["--repository", "--git-dir"];

const SUBCOMMANDS = new Map<
  string,
  {
    flags: readonly string[];
    run: (flags: Map<string, string>, deps: AuditDeps) => Promise<number>;
  }
>([
  ["snapshot", { flags: ["--person", "--server", "--out"], run: snapshot }],
  [
    "check-shadow",
    {
      flags: ["--snapshot", "--records-project", "--state", "--since", "--until", ...WHERE],
      run: checkShadow,
    },
  ],
  [
    "check-decide",
    {
      flags: ["--records-project", "--since", "--until", "--sessions-dir", ...WHERE],
      run: checkDecide,
    },
  ],
  ["check-record", { flags: ["--day", "--records-project", ...WHERE], run: checkRecord }],
  [
    "expect",
    { flags: ["--records-project", "--path", "--verdict", "--since"], run: expectVerdict },
  ],
]);

const USAGE = `usage: bun scripts/owner-proxy-audit/graph-items.ts <subcommand> [flags]
  snapshot --person <name> --server <url> --out <file>
  check-shadow --snapshot <file> --records-project <KEY> --state <dir> --since <time> --until <time> (--repository <owner/repo> | --git-dir <path>)
  check-decide --records-project <KEY> --since <time> --until <time> (--repository <owner/repo> | --git-dir <path>) --sessions-dir <dir>
  check-record --day <YYYY-MM-DD> --records-project <KEY> (--repository <owner/repo> | --git-dir <path>)
  expect --records-project <KEY> --path <record path> --verdict <close|link|hand_on|ask> --since <time>
--records-project is the Dispatch project whose day documents, owner-proxy-record-<date>.md, hold the
kind's entries. check-shadow's --state is the graph_items shadow runner's state directory, read only
for its judge runs. Exit 0 PASS, 1 FAIL, 2 UNKNOWN or usage.`;

export async function main(argv: string[], deps: AuditDeps): Promise<number> {
  const [command, ...rest] = argv;
  const subcommand = command === undefined ? undefined : SUBCOMMANDS.get(command);
  if (subcommand === undefined) {
    deps.out(USAGE);
    return 2;
  }
  try {
    return await subcommand.run(flagsOf(rest, subcommand.flags), deps);
  } catch (error) {
    if (error instanceof UsageError) {
      deps.out(`${command}: ${error.message}`);
      deps.out(USAGE);
      return 2;
    }
    if (error instanceof Unreadable) {
      deps.out(`${command}: UNKNOWN: ${error.message}`);
      return 2;
    }
    throw error;
  }
}

if (import.meta.main) {
  const code = await main(process.argv.slice(2), {
    ctx: (server) => spawnCtx(server),
    dispatchGet: async (path) => {
      const r = await captureCommand(["dispatch", "api", "--path", path], {
        timeoutMs: CTX_READ_TIMEOUT_MS,
      });
      return dispatchApiAnswer(r.code, r.stdout, r.stderr);
    },
    gh: async (path) => {
      const r = await captureCommand(["gh", "api", "--include", path], {
        timeoutMs: CTX_READ_TIMEOUT_MS,
      });
      return ghAnswer(r.stdout, r.code);
    },
    git: gitRunner("git"),
    now: () => new Date(),
    out: (line) => console.log(line),
  });
  process.exit(code);
}
