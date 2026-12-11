#!/usr/bin/env bun
import { spawnSync } from "node:child_process";
// The count of returns from the retro and the merge, in two phases:
//
//   bun forward-count.ts collect [--dispatch-url <url>] [--token-file <file>] [--github-api-url <url>] \
//     [--github-token-file <file>] --projects <K1,K2,…> --from <YYYY-MM-DD> --to <YYYY-MM-DD> \
//     [--transcripts tq|dir:<path>|none] [--reasons all|none] [--now <RFC 3339 time>] --out <dir>
//   bun forward-count.ts resolve --out <dir> [--readings <readings.jsonl>]
//
// Dispatch resolves as it does for this session. A broker credential trades read-only, without
// a historical cut; an operator's bearer keeps its same-server rule. `--token-file` explicitly
// overrides that resolution for the hosted control and requires `--dispatch-url` beside it.
//
// With `--github-token-file`, the reads are HTTP requests to `--github-api-url` carrying that
// bearer, which is what the hosted control gives its own stand-in. Without it, the
// reads run `gh api`: a session of this fleet may not read a person's own `gh auth token`, and
// `gh` routes each call to the role App of the repository its path names.
// Each GitHub read, transcript-store query and Dispatch attempt has a 60-second deadline.
// Dispatch retries outages and lost connections with backoff. A timed-out read counts as unanswered.
//
// A return is a failed `retro` or `merge` step record, or a `request_backward_move` call from
// one of those roles that no failed step record holds (`addStoreOnly`).
// `collect` reads Dispatch for the returns and their reasons, GitHub for the pull request's
// timeline, and the role's own transcript, and writes one line per return to `<out>/returns.jsonl`
// with the state of each stated cause's record. `resolve` adds the readers' readings and writes
// `<out>/resolved.jsonl`, `<out>/summary.txt` for the batch and `<out>/summary-<PROJECT>.txt` for
// each project.
//
// Two rules decide what the count may believe about a block by GitHub, and they are the reason
// this program is longer than a word count of reasons would be:
//
//   * an answer from GitHub is known by its channel, never by its content. Only a timeline item
//     this program read itself, and the result of a tool call that is a GitHub read in the role's
//     transcript, are answers. Text the role wrote is never one, and no delivery to the role is
//     one, whoever sent it: the store keeps a delivery's text and drops its separate fields, so a
//     rule that read the rendered `from:` line would judge a message by its words again.
//   * the classification of `merge-blocked`'s record runs in order, and the first step that gives
//     a state decides (classifyMergeBlocked). Read as unordered tests, the case of a last `clear`
//     answer with an unread timeline and no timeline item obtained would give `absent` where the
//     ordered steps give `unread`.
//
// Neither `collect` nor `resolve` writes anything outside `--out`, and neither calls any route
// that writes.
import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import type {
  Comment,
  IssueCoverage,
  IssueSteps,
  MessageRead,
  StepRecord,
} from "@legion/contracts";
import { bearerCredential } from "@legion/envoy-client/bearer";
import {
  type DispatchCredentials,
  mapLimit,
  ProductionDispatch,
  REQUEST_TIMEOUT_MS,
  resolveDispatch,
  type Sleep,
} from "../skill-scenarios/production-dispatch";

const DAY_MS = 86_400_000;
const STORE_RESULT_BYTES = 40_000;

type Phase = "retro" | "merge";
type ReadState = "read" | "unread";

// ---------------------------------------------------------------------------
// The words and the shapes
// ---------------------------------------------------------------------------

/** The stated causes, in the order a summary and a class name them. */
const CAUSES = [
  "merge-blocked",
  "ci",
  "failed-check",
  "news",
  "goal-check",
  "person-request",
] as const;
type StatedCause = (typeof CAUSES)[number];

/** The state of the record that would establish one stated cause. */
type RecordState = "established" | "absent" | "undetermined" | "unread";

/** The value of one answer about a head: what it says of the merge. */
type AnswerValue = "blocked" | "clear" | "indeterminate";

/** One answer that counts: where it came from, when, what it says, and the head it is about. */
export interface Answer {
  source: "transcript" | "timeline";
  /** The call or the timeline item the answer came from, as the return's line prints it. */
  place: string;
  /** The answer's own time, null where it cannot be read. */
  at: string | null;
  value: AnswerValue;
  /** The head the answer names, null where it names none. */
  head: string | null;
}

/** The two sources of one return, as `merge-blocked`'s classification reads them. */
export interface MergeBlockedRead {
  /** The head the role read, null where it cannot be determined. */
  head: string | null;
  /** The transcript's answers, in transcript order, up to the role's `request_backward_move`. */
  transcript: { state: ReadState; answers: Answer[] };
  /** The timeline's items that stand before the return. */
  timeline: { state: ReadState; items: Answer[] };
}

/**
 * The reference a reason names for a person's request, as it resolves. The three facts the rule
 * reads from it are the author's kind, the time it was written, and whether its text asks for
 * that return on that issue. A reference that was not read decides nothing.
 */
export interface PersonRequestRead {
  /** The reference the reason names, null where it names none. */
  ref: string | null;
  state: ReadState;
  /** The kind of the author, as Dispatch names it. A person is the only kind that establishes. */
  authorKind: "person" | "session" | "role" | "app" | null;
  /** When it was written, null where that cannot be read. */
  at: string | null;
  /** Whether its text asks for that return on that issue. */
  asksForReturn: boolean | null;
  why?: string;
}

/** One stated cause with the state of its record, and the step that gave it for `merge-blocked`. */
interface CauseRecord {
  cause: StatedCause;
  state: RecordState;
  step: number | null;
}

/** One check of the issue's Verification document, as the results read answers it at the head. */
interface CheckRead {
  blockId: string;
  /** The name of the check run a CI job writes, null for every other check. */
  ciCheck: string | null;
  passStands: "yes" | "no" | "unknown";
  /**
   * Dispatch's own reason for that answer: `fail` where a fail stands at the head, `no_result`
   * where no result does, `read_failed` or `repository_unreadable` where a read did not answer,
   * and `pass_and_fail` where a pass and a fail both count there. A pass that does not stand is
   * not a check that failed: only `fail` says a result failed, and every other reason says the
   * head was not read to an answer.
   */
  passReason: string;
}

/** Everything one return's records are read from. A null read is a read that did not answer. */
export interface ReturnFacts {
  kind: Phase;
  /** The return's own time: the end of the run that failed. */
  at: string;
  /** The start of that run, null where the record holds none. */
  stepStartedAt: string | null;
  head: string | null;
  reason: string | null;
  reasonRead: boolean;
  checks: CheckRead[] | null;
  /** Each approval of a new version of the issue's spec or Verification document, by its time. */
  approvals: { at: string }[] | null;
  /** The step records of the return's own task. */
  taskSteps: { role: string; kind: string; type: string }[];
  requirementIds: string[] | null;
  mergeBlocked: MergeBlockedRead;
  /** The reference of a person's request, read where the reason states that cause. */
  personRequest: PersonRequestRead;
}

/** One return, as `collect` writes it to returns.jsonl. */
export interface ReturnLine {
  /** `<issue>/<task>/<kind>/<attempt>`, the name a reading names the return by. */
  id: string;
  project: string;
  issue: string;
  task: string;
  kind: Phase;
  attempt: number;
  role: string;
  session: string;
  at: string;
  day: string;
  head: string | null;
  reason: string | null;
  reasonRead: boolean;
  /** The sources that hold the return itself: Dispatch's step records, the transcript store, or both. */
  heldBy: ("steps" | "transcript")[];
  /**
   * Whether each source of the line answered. `results` is the issue's results read at the head
   * and `coverage` its requirements read, which state `ci`, `failed-check` and `goal-check`: a
   * read that did not answer leaves its cause unread, never absent.
   */
  sources: {
    transcript: ReadState;
    timeline: ReadState;
    results: ReadState;
    coverage: ReadState;
  };
  causes: CauseRecord[];
  answers: Answer[];
}

/** One reading of one return, as readings.jsonl holds it. */
export interface Reading {
  return: string;
  reader: "1" | "2" | "resolver";
  model: string;
  /** Whether the role's own defect caused the return, alone or with another cause. */
  own: boolean;
  /** For each stated cause, whether it caused this return. */
  confirmed: Partial<Record<StatedCause, boolean>>;
}

/** The class a return resolves to. */
type ResolvedClass = "against-R23" | "mixed" | `exempt:${StatedCause}` | "unexplained" | "pending";

/** One resolved return, as resolve.jsonl holds it. */
interface ResolvedLine extends ReturnLine {
  readings: Reading[];
  final: Reading | null;
  class: ResolvedClass;
  why: string;
}

// ---------------------------------------------------------------------------
// The classification of merge-blocked's record
// ---------------------------------------------------------------------------

/**
 * The state of `merge-blocked`'s record and the step that gave it. The steps run in order
 * and the first that gives a state decides, so each case gets exactly one state. The order
 * matters: step 5 answers `unread` for a last `clear` answer with an unread timeline, which an
 * unordered reading would answer `absent` at step 7.
 */
export function classifyMergeBlocked(read: MergeBlockedRead): { state: RecordState; step: number } {
  if (read.head === null || read.head === "") return { state: "unread", step: 1 };
  if (read.transcript.state === "unread") return { state: "unread", step: 2 };
  const about = (answer: Answer) => answer.head === read.head;
  const eligible = read.transcript.answers.filter(
    (answer) => about(answer) && (answer.value === "blocked" || answer.value === "clear")
  );
  const last = eligible.at(-1);
  if (last !== undefined && last.value === "blocked") return { state: "established", step: 3 };
  const counted = read.timeline.items.filter(about);
  if (last === undefined) {
    if (read.timeline.state === "unread") return { state: "unread", step: 4 };
    return counted.length > 0
      ? { state: "established", step: 4 }
      : { state: "undetermined", step: 4 };
  }
  if (read.timeline.state === "unread") return { state: "unread", step: 5 };
  const lastAt = timeOf(last.at);
  const after = counted.filter((item) => {
    const at = timeOf(item.at);
    return lastAt !== null && at !== null && at > lastAt;
  });
  if (after.length > 0) return { state: "established", step: 6 };
  const unordered = counted.filter((item) => {
    const at = timeOf(item.at);
    return lastAt === null || at === null || at === lastAt;
  });
  if (unordered.length === 0) return { state: "absent", step: 7 };
  return { state: "undetermined", step: 8 };
}

/** The milliseconds of a time, null where it cannot be read. */
function timeOf(at: string | null | undefined): number | null {
  if (at === null || at === undefined || at === "") return null;
  const parsed = Date.parse(at);
  return Number.isNaN(parsed) ? null : parsed;
}

// ---------------------------------------------------------------------------
// The transcript: what a session holds, and which of it is an answer
// ---------------------------------------------------------------------------

/** One entry of a session, in the form the transcript store imports. */
export interface TranscriptEntry {
  index: number;
  at: string | null;
  kind: "call" | "result" | "assistant" | "delivery" | "user" | "system";
  tool?: string;
  callId?: string;
  /** A call's command, or the text of its arguments for a tool that takes no command. */
  command?: string;
  args?: Record<string, unknown>;
  text?: string;
  /** Full byte length when the store returns only a prefix of the result. */
  resultLength?: number;
  isError?: boolean;
}

/** The text of a `content` array of parts, as the store's parser reads one. */
function partsText(content: unknown): string {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return "";
  return content
    .map((part) => (isObject(part) && typeof part.text === "string" ? part.text : ""))
    .join("");
}

function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/**
 * One session file, parsed: the session the header names, and every entry, in order. The form is
 * the one the transcript store imports (`transcript_store/parsers.py`'s OmpParser): a `session`
 * header, `message` entries whose role is assistant, toolResult, user, developer or system, and
 * `custom_message` entries, which are deliveries.
 */
export function parseSession(text: string): { session: string | null; entries: TranscriptEntry[] } {
  let session: string | null = null;
  const entries: TranscriptEntry[] = [];
  for (const line of text.split("\n")) {
    if (line.trim() === "") continue;
    let parsed: unknown;
    try {
      parsed = JSON.parse(line);
    } catch {
      continue;
    }
    if (!isObject(parsed)) continue;
    const at = typeof parsed.timestamp === "string" ? parsed.timestamp : null;
    const add = (entry: Omit<TranscriptEntry, "index">) =>
      entries.push({ ...entry, index: entries.length });
    if (parsed.type === "session") {
      if (typeof parsed.id === "string") session = parsed.id;
      continue;
    }
    if (parsed.type === "custom_message") {
      add({ at, kind: "delivery", text: partsText(parsed.content) });
      continue;
    }
    if (parsed.type === "compaction") {
      add({ at, kind: "system", text: typeof parsed.summary === "string" ? parsed.summary : "" });
      continue;
    }
    if (parsed.type !== "message" || !isObject(parsed.message)) continue;
    const message = parsed.message;
    const role = typeof message.role === "string" ? message.role : "";
    if (role === "assistant") {
      const content = Array.isArray(message.content) ? message.content : [];
      for (const part of content) {
        if (!isObject(part)) continue;
        if (part.type === "toolCall") {
          const args = isObject(part.arguments) ? part.arguments : {};
          add({
            at,
            kind: "call",
            tool: typeof part.name === "string" ? part.name : "",
            callId: typeof part.id === "string" ? part.id : "",
            args,
            command: commandOf(args),
          });
        } else if (part.type === "text" && typeof part.text === "string") {
          add({ at, kind: "assistant", text: part.text });
        }
      }
      continue;
    }
    if (role === "toolResult") {
      add({
        at,
        kind: "result",
        tool: typeof message.toolName === "string" ? message.toolName : "",
        callId: typeof message.toolCallId === "string" ? message.toolCallId : "",
        text: partsText(message.content),
        isError: message.isError === true,
      });
      continue;
    }
    add({ at, kind: role === "user" ? "user" : "system", text: partsText(message.content) });
  }
  return { session, entries };
}

/** A call's command: its `command` argument, else every string of its arguments, joined. */
function commandOf(args: Record<string, unknown>): string {
  if (typeof args.command === "string") return args.command;
  const strings: string[] = [];
  const walk = (value: unknown, depth: number) => {
    if (depth > 4) return;
    if (typeof value === "string") strings.push(value);
    else if (Array.isArray(value)) for (const item of value) walk(item, depth + 1);
    else if (isObject(value)) for (const item of Object.values(value)) walk(item, depth + 1);
  };
  walk(args, 0);
  return strings.join(" ");
}

/**
 * The words of one simple command: its program, with any leading `VAR=value` assignments taken
 * off. A command that holds a shell operator outside its quotes is no simple command, and this
 * answers null for it. GitHub's answer is known by its channel, so a command that runs a second
 * program — `echo '<payload>'; gh pr view 41` — must not be read as GitHub's: the payload in it
 * is text the role wrote.
 */
function simpleCommand(command: string): string[] | null {
  let quote = "";
  for (let at = 0; at < command.length; at++) {
    const letter = command[at] ?? "";
    if (quote !== "") {
      if (letter === quote) quote = "";
      continue;
    }
    if (letter === "'" || letter === '"') {
      quote = letter;
      continue;
    }
    if (letter === "\\") {
      at++;
      continue;
    }
    if (";&|()`\n".includes(letter)) return null;
    if (letter === "$" && command[at + 1] === "(") return null;
  }
  if (quote !== "") return null;
  const words = command.trim().split(/\s+/);
  while (words.length > 0 && /^[A-Za-z_][A-Za-z0-9_]*=/.test(words[0] ?? "")) words.shift();
  return words.length === 0 ? null : words;
}

/** Whether a call is a GitHub read: one simple `gh` command, or one request to a host of GitHub's API. */
function githubRead(
  entry: TranscriptEntry,
  apiHosts: string[]
): { place: string; merge: string | null } | null {
  const command = entry.command ?? "";
  if (command === "") return null;
  const tool = entry.tool ?? "";
  if (tool === "envoy_publish" || tool === "envoy_send" || tool === "legion") return null;
  const words = simpleCommand(command);
  if (words === null) return null;
  const program = (words[0] ?? "").split("/").pop() ?? "";
  if (program === "gh") {
    const after = words.slice(1);
    if (after[0] === "api") return { place: "gh api", merge: null };
    if (after[0] === "pr" && after[1] === "merge") {
      const head = /--match-head-commit[= ]+([0-9a-f]{40})/.exec(command)?.[1] ?? null;
      return { place: "gh pr merge --match-head-commit", merge: head };
    }
    if (after[0] === "pr" && after[1] !== undefined)
      return { place: `gh ${after[0]} ${after[1]}`, merge: null };
    return { place: "gh", merge: null };
  }
  for (const url of command.matchAll(/https?:\/\/([A-Za-z0-9.:-]+)(\/[^\s"'\\]*)?/g)) {
    const host = (url[1] ?? "").toLowerCase();
    if (!apiHosts.includes(host)) continue;
    return { place: `${program} ${url[0]}`, merge: null };
  }
  return null;
}

/** GitHub's answer about a head, read from a payload: its value and the head it names. */
function answerOfPayload(text: string): { value: AnswerValue; head: string | null } | null {
  const mergeable = /"mergeable"\s*:\s*"?(MERGEABLE|CONFLICTING|UNKNOWN|true|false|null)"?/i.exec(
    text
  )?.[1];
  const status =
    /"mergeStateStatus"\s*:\s*"([A-Za-z_]+)"/.exec(text)?.[1] ??
    /"mergeable_state"\s*:\s*"([A-Za-z_]+)"/.exec(text)?.[1];
  if (mergeable === undefined && status === undefined) return null;
  const head =
    /"headRefOid"\s*:\s*"([0-9a-f]{40})"/.exec(text)?.[1] ??
    /"head"\s*:\s*\{[^}]*"sha"\s*:\s*"([0-9a-f]{40})"/.exec(text)?.[1] ??
    null;
  const state = (status ?? "").toUpperCase();
  const merge = (mergeable ?? "").toUpperCase();
  const blocked =
    merge === "CONFLICTING" ||
    merge === "FALSE" ||
    ["DIRTY", "BLOCKED", "BEHIND", "DRAFT"].includes(state);
  if (blocked) return { value: "blocked", head };
  const clear =
    (merge === "MERGEABLE" || merge === "TRUE") &&
    (state === "" || ["CLEAN", "HAS_HOOKS", "UNSTABLE"].includes(state));
  return { value: clear ? "clear" : "indeterminate", head };
}

/**
 * The words GitHub itself writes when it refuses a merge for the head's own state. A `gh pr
 * merge` that failed for anything else — `gh: command not found`, a shim's refusal, an
 * authentication error, a timeout — says nothing about the merge, so it is no answer about the
 * head: the exit alone would make every failed call a block.
 */
const MERGE_REFUSAL_WORDS = [
  "not mergeable",
  "merge conflict",
  "conflicts with the base branch",
  "head branch was modified",
  "base branch was modified",
  "required status check",
  "unstable status",
  "approving review is required",
  "merge commit cannot be created",
  "protected branch",
  "merge queue",
  "changes requested",
];

/** Whether a failed `gh pr merge` says GitHub refused the merge, in GitHub's own words. */
function refusedByGitHub(text: string): boolean {
  const lower = text.toLowerCase();
  return MERGE_REFUSAL_WORDS.some((word) => lower.includes(word));
}

/** Whether a call is the role's own `request_backward_move`, the cut every answer stands before. */
function backwardMoveCall(entry: TranscriptEntry): boolean {
  if (entry.kind !== "call") return false;
  if (isObject(entry.args) && entry.args.op === "request_backward_move") return true;
  return (entry.command ?? "").includes("request_backward_move");
}

/**
 * Reads a session's answers about the merge in transcript order, before the role's own
 * `request_backward_move` call. A cut GitHub result gives no answer and leaves the transcript
 * `unread`. A complete result with no payload about the merge gives no answer. A `gh pr merge`
 * that GitHub refused in its own words (MERGE_REFUSAL_WORDS) gives a `blocked` answer about the
 * head its own `--match-head-commit` names. The transcript joins each result to the call by id.
 * Assistant text, call arguments, deliveries and results from other tools give no answer.
 */
export function transcriptReadOf(
  entries: TranscriptEntry[] | undefined,
  options: { apiHosts: string[] }
): MergeBlockedRead["transcript"] {
  if (entries === undefined) return { state: "unread", answers: [] };
  const cut = entries.findIndex(backwardMoveCall);
  const upTo = cut === -1 ? entries : entries.slice(0, cut);
  let state: ReadState = "read";
  const calls = new Map<string, TranscriptEntry>();
  for (const entry of upTo)
    if (entry.kind === "call" && entry.callId !== undefined) calls.set(entry.callId, entry);
  const answers: Answer[] = [];
  for (const entry of upTo) {
    if (entry.kind !== "result" || entry.callId === undefined) continue;
    const call = calls.get(entry.callId);
    if (call === undefined) continue;
    const read = githubRead(call, options.apiHosts);
    if (read === null) continue;
    if (entry.resultLength !== undefined && entry.resultLength > STORE_RESULT_BYTES) {
      state = "unread";
      continue;
    }
    if (read.merge !== null && entry.isError === true && refusedByGitHub(entry.text ?? "")) {
      answers.push({
        source: "transcript",
        place: read.place,
        at: entry.at,
        value: "blocked",
        head: read.merge,
      });
      continue;
    }
    const payload = answerOfPayload(entry.text ?? "");
    if (payload === null) continue;
    answers.push({
      source: "transcript",
      place: read.place,
      at: entry.at,
      value: payload.value,
      head: payload.head,
    });
  }
  return { state, answers };
}

// ---------------------------------------------------------------------------
// The stated causes of a reason, and the record of each
// ---------------------------------------------------------------------------

/** What the stated causes are read from. */
interface ReasonFacts {
  kind: Phase;
  reason: string | null;
  /** The block ids of the issue's Verification document. */
  checkIds: string[];
  /** The names of the check runs a CI job writes for this issue. */
  ciJobNames: string[];
  /** The block ids of the issue's spec's requirements. */
  requirementIds: string[];
  /**
   * Whether the results read answered, and whether the coverage read did. Where one did not, its
   * ids are empty for a reason other than a reason that names none, so the cause it would state
   * is read from the reason's own words instead, and its record is `unread`. Without this a
   * failed read drops the cause, and the return resolves on evidence nothing was read for.
   */
  checksRead: boolean;
  coverageRead: boolean;
}

/** The words of `merge-blocked`, matched at the start of a word, in any case. */
const BLOCK_WORDS = [
  "CONFLICTING",
  "DIRTY",
  "BLOCKED",
  "conflict",
  "CHANGES_REQUESTED",
  "requested changes",
  "merge queue",
];

/** The words of `ci`, matched anywhere, in any case. */
const CI_WORDS = ["failed_checks", "merge_group", "required check"];

/**
 * The words by which a reason names a check of the issue's Verification document, and the words
 * by which it names an unmet requirement of its spec. They are read where the results or the
 * coverage did not answer, so that the cause is stated with an `unread` record rather than left
 * out of the line.
 */
const CHECK_WORDS = ["check", "verification"];
const GOAL_WORDS = ["requirement", "unmet", "the goal"];

/** The words by which a reason names a person, and the words by which it names an asking. */
const PERSON_WORDS = ["person", "owner", "human", "operator"];
const ASK_WORDS = ["request", "requested", "asked", "asks", "wants"];

/**
 * Whether a reason names a person's request: a word naming a person and a word naming an asking,
 * within eighty characters of one another. The rule reads the role's own words, never a text of a
 * prompt or a skill.
 */
export function namesPersonRequest(reason: string): boolean {
  const lower = reason.toLowerCase();
  for (const person of PERSON_WORDS) {
    for (let at = lower.indexOf(person); at !== -1; at = lower.indexOf(person, at + 1)) {
      const near = lower.slice(Math.max(0, at - 80), at + person.length + 80);
      if (ASK_WORDS.some((ask) => new RegExp(`\\b${ask}\\b`).test(near))) return true;
    }
  }
  return false;
}

/** The dispatch reference a reason names, the first one, or null where it names none. */
export function requestReference(reason: string): string | null {
  const found = /dispatch:\/\/[A-Z][A-Z0-9]*-\d+(?:\/[A-Za-z-]+\/[0-9a-f-]+)?/.exec(reason);
  return found === null ? null : found[0];
}

/** A new version of the design, as a reason names one: `spec v4`, `Verification document version 9`. */
const NEWS = /\b(spec|verification)\b[^.\n]{0,60}?\bv(?:ersion)?\s?(\d+)/i;

/** Whether text holds name as a name of its own, with neither a letter, a digit nor a hyphen beside it. */
function namesWord(text: string, name: string): boolean {
  if (name === "") return false;
  const escaped = name.replace(/[.*+?^${}()|[\]\\-]/g, "\\$&");
  return new RegExp(`(^|[^A-Za-z0-9_-])${escaped}([^A-Za-z0-9_-]|$)`, "i").test(text);
}

/**
 * The causes a reason states, in the order of CAUSES. Each rule stands by itself, so one reason
 * can state several causes. No rule says what a reason does not hold, and nothing here decides
 * that the role's own defect caused the return. A reason that was not read states nothing.
 *
 * Where the results or the coverage did not answer, the ids that would be matched are missing for
 * a reason of the read, not of the reason, so a retro's `failed-check` and `goal-check` are
 * stated from the reason's own words instead. The record of each is then `unread`, not absent.
 */
export function statedCauses(facts: ReasonFacts): StatedCause[] {
  const reason = facts.reason;
  if (reason === null || reason === "") return [];
  const stated: StatedCause[] = [];
  const lower = reason.toLowerCase();
  if (BLOCK_WORDS.some((word) => new RegExp(`\\b${word.toLowerCase()}`).test(lower)))
    stated.push("merge-blocked");
  const ci =
    CI_WORDS.some((word) => lower.includes(word.toLowerCase())) ||
    facts.ciJobNames.some((name) => namesWord(reason, name));
  if (ci) stated.push("ci");
  const namesCheck = facts.checksRead
    ? facts.checkIds.some((id) => namesWord(reason, id))
    : CHECK_WORDS.some((word) => lower.includes(word));
  if (facts.kind === "retro" && namesCheck) stated.push("failed-check");
  if (NEWS.test(reason)) stated.push("news");
  const namesGoal = facts.coverageRead
    ? facts.requirementIds.some((id) => namesWord(reason, id))
    : GOAL_WORDS.some((word) => lower.includes(word));
  if (facts.kind === "retro" && namesGoal) stated.push("goal-check");
  if (namesPersonRequest(reason)) stated.push("person-request");
  return CAUSES.filter((cause) => stated.includes(cause));
}

function reasonFacts(
  facts: Pick<ReturnFacts, "kind" | "reason" | "reasonRead" | "checks" | "requirementIds">
): ReasonFacts {
  return {
    kind: facts.kind,
    reason: facts.reasonRead ? facts.reason : null,
    checkIds: (facts.checks ?? []).map((check) => check.blockId),
    ciJobNames: (facts.checks ?? []).flatMap((check) =>
      check.ciCheck === null ? [] : [check.ciCheck]
    ),
    requirementIds: facts.requirementIds ?? [],
    checksRead: facts.checks !== null,
    coverageRead: facts.requirementIds !== null,
  };
}

/**
 * The record of each stated cause, with its state. `merge-blocked`'s comes from the classification
 * above, with the step that gave it. Each other cause reads one source of Dispatch — its results,
 * its events or its step records — and its record is `unread` when the head or that read failed,
 * `established` when the read finds the record, and `absent` when it does not: those sources keep
 * their history, so a read that finds nothing is `absent`.
 */
export function causeRecords(
  facts: ReturnFacts,
  stated = statedCauses(reasonFacts(facts))
): CauseRecord[] {
  const records: CauseRecord[] = [];
  for (const cause of stated) {
    if (cause === "merge-blocked") {
      const { state, step } = classifyMergeBlocked(facts.mergeBlocked);
      records.push({ cause, state, step });
      continue;
    }
    if (cause === "person-request") {
      records.push({ cause, state: personRequestRecord(facts), step: null });
      continue;
    }
    records.push({ cause, state: otherRecord(cause, facts), step: null });
  }
  return records;
}

/**
 * The state of a person's request. The reference must resolve, and three facts must hold: the
 * author is a person, it was written before the call, and its text asks for that return on that
 * issue. A reference that fails one of the three, and a reason with no reference, are `absent`.
 * A reference that could not be read is `unread`, since it could hold any of them.
 */
function personRequestRecord(facts: ReturnFacts): RecordState {
  const read = facts.personRequest;
  if (read.ref === null) return "absent";
  if (read.state === "unread") return "unread";
  if (read.authorKind !== "person") return "absent";
  if (read.at === null || read.at >= facts.at) return "absent";
  return read.asksForReturn === true ? "established" : "absent";
}

/** The words by which a request asks for a return. */
const RETURN_WORDS = ["back", "revert", "undo", "redo", "return", "reopen"];

/**
 * The reference a reason names, resolved against Dispatch. A comment and a message of the issue
 * are read from the issue's own lists, so a reference to another issue's comment resolves to
 * nothing and stays `absent`. A read that fails is `unread`, never `absent`.
 */
export async function requestRead(
  dispatch: DispatchReader,
  reason: string,
  issue: string
): Promise<PersonRequestRead> {
  const ref = requestReference(reason);
  const none: PersonRequestRead = {
    ref,
    state: "read",
    authorKind: null,
    at: null,
    asksForReturn: null,
  };
  if (ref === null) return none;
  const parts = /^dispatch:\/\/([A-Z][A-Z0-9]*-\d+)(?:\/(comment|message)\/([0-9a-f-]+))?$/.exec(
    ref
  );
  if (parts === null || parts[2] === undefined) return none;
  const [, key, what, id] = parts;
  if (key !== issue) return none;
  let found: Pick<Comment, "id" | "body" | "created_at" | "author"> | undefined;
  try {
    const route = `/api/v1/issues/${issue}`;
    const read =
      what === "comment"
        ? await dispatch.get<Comment[]>(`${route}/comments`)
        : (await dispatch.get<MessageRead[]>(`${route}/messages`)).flatMap(
            ({ message, replies }) => [message, ...(replies ?? [])]
          );
    found = read.find((one) => one.id === id);
  } catch (error) {
    return { ...none, state: "unread", why: messageOf(error) };
  }
  if (found === undefined) return none;
  const body = found.body ?? "";
  return {
    ref,
    state: "read",
    authorKind: authorKindOf(found.author?.kind ?? ""),
    at: found.created_at === "" ? null : found.created_at,
    asksForReturn: namesWord(body, issue) && RETURN_WORDS.some((word) => namesWord(body, word)),
  };
}

/** The kind of an author, as Dispatch names it, read into the four kinds the rule knows. */
function authorKindOf(kind: string): PersonRequestRead["authorKind"] {
  const lower = kind.toLowerCase();
  if (lower === "user" || lower === "person") return "person";
  if (lower === "session" || lower === "agent") return "session";
  if (lower === "role") return "role";
  if (lower === "app" || lower === "bot") return "app";
  return null;
}

/**
 * The state of the record of a cause that is not `merge-blocked`.
 *
 * A check establishes `ci` or `failed-check` only where Dispatch says a fail stands at the head
 * (`passStands` `no` for the reason `fail`). Every other answer — `no` for `no_result`, and
 * `unknown` for `read_failed`, `repository_unreadable` or `pass_and_fail` — is a head that was
 * not read to an answer, which gives `unread`: a pass that does not stand is not a check that
 * failed, and a return must not be exempted on a read that found nothing.
 */
function otherRecord(
  cause: Exclude<StatedCause, "merge-blocked" | "person-request">,
  facts: ReturnFacts
): RecordState {
  if (facts.head === null || facts.head === "") return "unread";
  const reason = facts.reason ?? "";
  /** The state a set of checks gives: a fail establishes, an unanswered read is unread. */
  const stateOf = (checks: CheckRead[]): RecordState => {
    if (checks.some((check) => check.passStands === "no" && check.passReason === "fail"))
      return "established";
    return checks.some((check) => check.passStands !== "yes") ? "unread" : "absent";
  };
  switch (cause) {
    case "ci": {
      if (facts.checks === null) return "unread";
      const ciChecks = facts.checks.filter(
        (check) => check.ciCheck !== null && check.ciCheck !== ""
      );
      return stateOf(ciChecks);
    }
    case "failed-check": {
      if (facts.checks === null) return "unread";
      return stateOf(facts.checks.filter((check) => namesWord(reason, check.blockId)));
    }
    case "news": {
      if (facts.approvals === null) return "unread";
      const start = timeOf(facts.stepStartedAt);
      const end = timeOf(facts.at);
      const inRun = facts.approvals.some((approval) => {
        const at = timeOf(approval.at);
        if (at === null || end === null) return false;
        return (start === null || at >= start) && at <= end;
      });
      return inRun ? "established" : "absent";
    }
    case "goal-check": {
      // The coverage read names the requirements; where it did not answer, the cause stands on
      // the reason's words alone and no record decides it.
      if (facts.requirementIds === null) return "unread";
      const reviewed = facts.taskSteps.some(
        (step) => step.role === "reviewer" || step.role === "acceptance"
      );
      return reviewed ? "absent" : "established";
    }
  }
}

// ---------------------------------------------------------------------------
// The resolution of a return, and the summary of a batch
// ---------------------------------------------------------------------------

/**
 * Whether a stated cause holds, from its record's state and the final reading: `true` where it
 * holds, `false` where it does not, and `"pending"` where the pair leaves the return pending — an
 * `undetermined` or `unread` record that the reading confirms. A reading that a cause did not
 * cause the return needs no record.
 */
function causeHolds(record: CauseRecord, confirmed: boolean): boolean | "pending" {
  if (!confirmed) return false;
  if (record.state === "established") return true;
  if (record.state === "absent") return false;
  return "pending";
}

/** The reading that decides a return, or null where none does. */
function finalReading(ret: ReturnLine, readings: Reading[]): Reading | null {
  const mine = readings.filter((reading) => reading.return === ret.id);
  const resolver = mine.find((reading) => reading.reader === "resolver");
  if (resolver !== undefined) return resolver;
  const one = mine.find((reading) => reading.reader === "1");
  if (one === undefined) return null;
  if (classWith(ret, one) === "against-R23") return one;
  const two = mine.find((reading) => reading.reader === "2");
  if (two === undefined) return null;
  return readingsAgree(ret, one, two) ? one : null;
}

/** Whether two readings of one return say the same thing of its own defect and of each cause. */
function readingsAgree(ret: ReturnLine, one: Reading, two: Reading): boolean {
  if (one.own !== two.own) return false;
  return ret.causes.every(
    (record) => (one.confirmed[record.cause] === true) === (two.confirmed[record.cause] === true)
  );
}

/** The class one reading alone gives a return. */
function classWith(ret: ReturnLine, reading: Reading): ResolvedClass {
  // If the reason names a person's request, its reference must resolve to a person's own words
  // asking for that return before the call: a role cannot authorise its own return. Otherwise,
  // even a retro's return is unexplained first.
  const request = ret.causes.find((record) => record.cause === "person-request");
  if (request !== undefined && request.state === "absent") return "unexplained";
  // A retro returns no task. Once a reading decides the return, it counts against R23 for any cause.
  if (ret.kind === "retro") return "against-R23";
  const outcomes = ret.causes.map((record) => ({
    cause: record.cause,
    holds: causeHolds(record, reading.confirmed[record.cause] === true),
  }));
  if (outcomes.some((outcome) => outcome.holds === "pending")) return "pending";
  const holds = outcomes
    .filter((outcome) => outcome.holds === true)
    .map((outcome) => outcome.cause);
  if (reading.own) return holds.length === 0 ? "against-R23" : "mixed";
  const first = CAUSES.find((cause) => holds.includes(cause));
  return first === undefined ? "unexplained" : `exempt:${first}`;
}

/**
 * The class a return resolves to, with the reading that decided it and why. A return whose reason
 * was not read is `pending`: it rests on no claim about any cause, and the role's own defect
 * cannot be judged without the reason.
 */
export function resolveReturn(
  ret: ReturnLine,
  readings: Reading[]
): { class: ResolvedClass; final: Reading | null; why: string } {
  if (!ret.reasonRead) return { class: "pending", final: null, why: "the reason was not read" };
  // A named person's request with no reference that establishes it makes the return unexplained,
  // even for a retro. The record decides this before any reading.
  const request = ret.causes.find((record) => record.cause === "person-request");
  if (request !== undefined && request.state === "absent")
    return {
      class: "unexplained",
      final: null,
      why: "the reason names a person's request whose reference does not establish it",
    };
  const final = finalReading(ret, readings);
  if (final === null) {
    const mine = readings.filter((reading) => reading.return === ret.id);
    const why =
      mine.length === 0
        ? "no reader read it"
        : mine.some((reading) => reading.reader === "2")
          ? "the two readers disagree and no resolver read it"
          : "reader 1 leaves it out of the count and reader 2 did not read it";
    return { class: "pending", final: null, why };
  }
  const name = classWith(ret, final);
  const why =
    name === "pending"
      ? "a cause the reading confirms has no record that decides it"
      : `the reading of reader ${final.reader}`;
  return { class: name, final, why };
}

/**
 * Each reading of reader 2 that breaks the rule: reader 2 reads each return that reader 1's
 * reading leaves out of the count, and no other. Reader 1's reading counts a return only where it
 * resolves the return alone (resolveReturn), so a return whose reason was not read, or that the
 * record leaves unexplained, is counted by no reading, and a reading of reader 2 there breaks no rule.
 */
export function readerTwoFaults(returns: ReturnLine[], readings: Reading[]): string[] {
  const faults: string[] = [];
  for (const ret of returns) {
    const mine = readings.filter((reading) => reading.return === ret.id);
    const one = mine.find((reading) => reading.reader === "1");
    const two = mine.find((reading) => reading.reader === "2");
    if (one === undefined || two === undefined) continue;
    if (resolveReturn(ret, [one]).class === "against-R23") {
      faults.push(
        `reader 2 read ${ret.id}, which reader 1's reading counts against R23: reader 2 reads each return that reader 1 leaves out of the count, and no other`
      );
    }
  }
  return faults;
}

/** One return of a summary: the issue it is of, and the class it resolved to. */
interface SummaryReturn {
  issue: string;
  class: ResolvedClass;
}

/** A day or a project the batch could not read. */
interface Unknown {
  project: string;
  day: string | null;
}

/**
 * The summary of one batch: the count of each class, how many last steps passed, what could not
 * be read, the verdict, and one line for each issue with a return. A day or a project that could
 * not be read is `unknown`, never a zero.
 */
export function summaryOf(input: {
  returns: SummaryReturn[];
  lastStepsPassed: number;
  unknown: Unknown[];
  /** The time `--now` gave collect, printed so that no verdict hides the clock it was read on. */
  clock?: string;
}): string {
  const count = (name: ResolvedClass) => input.returns.filter((ret) => ret.class === name).length;
  const lines = [
    `against R23: ${count("against-R23")}`,
    `mixed: ${count("mixed")}`,
    ...CAUSES.map((cause) => `exempt ${cause}: ${count(`exempt:${cause}`)}`),
    `unexplained: ${count("unexplained")}`,
    `pending: ${count("pending")}`,
    `last steps passed: ${input.lastStepsPassed}`,
    `unknown: ${
      input.unknown.length === 0
        ? "none"
        : input.unknown
            .map((entry) =>
              entry.day === null
                ? `${entry.project} (every day of the window)`
                : `${entry.project} ${entry.day}`
            )
            .join(", ")
    }`,
    ...(input.clock === undefined ? [] : [`clock: ${input.clock} (given with --now)`]),
  ];
  const failed = count("against-R23") > 0;
  // An unexplained return holds the verdict at unknown. It rests on a cause no record establishes,
  // so a batch holding one has not been read to the end, and it is never left out of the count.
  const pass =
    !failed &&
    count("pending") === 0 &&
    count("unexplained") === 0 &&
    input.unknown.length === 0 &&
    input.lastStepsPassed > 0;
  lines.push(`verdict: ${failed ? "fail" : pass ? "pass" : "unknown"}`);
  for (const ret of input.returns) lines.push(`${ret.issue} ${ret.class}`);
  return `${lines.join("\n")}\n`;
}

// ---------------------------------------------------------------------------
// The readers: Dispatch, GitHub and the transcripts
// ---------------------------------------------------------------------------

/** A read that did not answer, with the words a return's source keeps. */
class ReadFailed extends Error {}

interface DispatchReader {
  get<T>(route: string): Promise<T>;
}

/**
 * GitHub, read one of two ways. With a token (the hosted control, whose GitHub is a stand-in of
 * the run's own) the reads are HTTP requests to `--github-api-url` carrying that bearer. With no
 * token the reads run `gh api`, which is the one GitHub channel a session of this fleet may use:
 * a reader's own `gh auth token` is refused there ("A call that acts as that login is the
 * owner's own signature on GitHub; no agent process may use it"), and `gh` routes the call to the
 * role App of the repository the path names. Either way this program reads GitHub's own answer.
 * Answers are memoized only within one collect, which reads them after the returns it classifies.
 * A later collect reads GitHub again even when it uses the same output directory.
 */
class GitHub {
  /** How many calls this run has made, which collect prints at its end. */
  private calls = 0;
  private readonly answers = new Map<string, unknown>();

  constructor(
    private readonly api: string,
    private readonly token: string,
    private readonly timeoutMs: number
  ) {}

  /** Whether the reads run `gh api`: the run named no token. */
  private viaGh(): boolean {
    return this.token === "";
  }

  /** How many calls this run made. */
  madeCalls(): number {
    return this.calls;
  }

  /**
   * Reads the App's rate limit before a run that will make more than `calls` calls, and refuses
   * to start one while fewer than 5,000 core calls are left: the budget is shared with every
   * other session, and a count that spends it is worse than a count that waits. The probe itself
   * costs nothing, and a run through the stand-in (a token) reads no budget at all.
   */
  budget(calls: number): void {
    if (!this.viaGh() || calls <= 500) return;
    const limit = ghApi(["api", "rate_limit"], this.timeoutMs) as {
      resources?: { core?: { remaining?: number; limit?: number } };
    };
    const remaining = limit.resources?.core?.remaining ?? 0;
    process.stderr.write(
      `github: ${remaining} of ${limit.resources?.core?.limit ?? 0} core calls left, and this run makes about ${calls}\n`
    );
    if (remaining < 5000) {
      throw new ReadFailed(
        `GitHub's budget is shared: ${remaining} core calls are left, under the 5,000 this count holds back. Run it again after the limit resets.`
      );
    }
  }

  /** The hosts a transcript's request must name for its result to be an answer. */
  hosts(): string[] {
    const hosts = ["api.github.com"];
    try {
      hosts.push(new URL(this.api).host.toLowerCase());
    } catch {
      // An API the run names badly reaches nothing, and its reads say so on their own.
    }
    return [...new Set(hosts)];
  }

  async graphql(query: string, variables: Record<string, unknown>): Promise<unknown> {
    const key = `graphql ${query} ${JSON.stringify(variables)}`;
    const already = this.answers.get(key);
    if (already !== undefined) return already;
    this.calls++;
    let data: unknown;
    if (this.viaGh()) {
      const args = ["api", "graphql", "-f", `query=${query}`];
      for (const [name, value] of Object.entries(variables)) {
        args.push(typeof value === "number" ? "-F" : "-f", `${name}=${String(value)}`);
      }
      const body = ghApi(args, this.timeoutMs) as { data?: unknown; errors?: unknown };
      if (body.errors !== undefined)
        throw new ReadFailed(`gh api graphql: ${JSON.stringify(body.errors).slice(0, 200)}`);
      data = body.data;
    } else {
      const body = await this.http<{ data?: unknown; errors?: unknown }>("/graphql", {
        method: "POST",
        headers: { Authorization: `Bearer ${this.token}`, "Content-Type": "application/json" },
        body: JSON.stringify({ query, variables }),
      });
      if (body.errors !== undefined)
        throw new ReadFailed(`POST /graphql: ${JSON.stringify(body.errors).slice(0, 200)}`);
      data = body.data;
    }
    this.answers.set(key, data);
    return data;
  }

  async rest<T>(route: string): Promise<T> {
    const key = `rest ${route}`;
    const already = this.answers.get(key);
    if (already !== undefined) return already as T;
    this.calls++;
    const answer = this.viaGh()
      ? ghApi(["api", route.replace(/^\/+/, "")], this.timeoutMs)
      : await this.http<T>(route, {
          headers: { Authorization: `Bearer ${this.token}`, Accept: "application/vnd.github+json" },
        });
    this.answers.set(key, answer);
    return answer as T;
  }

  private async http<T>(route: string, request: RequestInit): Promise<T> {
    const operation = `${request.method ?? "GET"} ${route}`;
    const signal = AbortSignal.timeout(this.timeoutMs);
    try {
      const response = await fetch(`${this.api.replace(/\/+$/, "")}${route}`, {
        ...request,
        signal,
      });
      if (!response.ok)
        throw new ReadFailed(
          `${operation}: ${response.status} ${(await response.text()).slice(0, 200)}`
        );
      return (await response.json()) as T;
    } catch (error) {
      if (signal.aborted)
        throw new ReadFailed(`${operation}: timed out after ${this.timeoutMs} ms`);
      if (error instanceof ReadFailed) throw error;
      throw new ReadFailed(`${operation}: ${messageOf(error)}`);
    }
  }
}

function commandOutput(
  operation: string,
  command: string,
  args: string[],
  maxBuffer: number,
  timeout: number
): string {
  // Keep the default SIGTERM so the Legion wrapper can forward it to the real gh.
  const run = spawnSync(command, args, {
    encoding: "utf8",
    maxBuffer,
    timeout,
  });
  if (run.error != null) {
    if ("code" in run.error && run.error.code === "ETIMEDOUT")
      throw new ReadFailed(`${operation}: timed out after ${timeout} ms`);
    throw new ReadFailed(`${operation}: ${run.error.message}`);
  }
  if (run.status !== 0)
    throw new ReadFailed(
      `${operation} exited ${run.status}: ${(run.stderr ?? "").trim().slice(0, 300)}`
    );
  return run.stdout ?? "";
}

/** One `gh api` call, answered as JSON. A refusal is a read that did not answer. */
function ghApi(args: string[], timeout: number): unknown {
  const operation = `gh ${args.slice(0, 2).join(" ")}`;
  const output = commandOutput(operation, "gh", args, 64 * 1024 * 1024, timeout);
  try {
    return JSON.parse(output);
  } catch (error) {
    throw new ReadFailed(`${operation} answered no JSON: ${messageOf(error)}`);
  }
}

/** One page of merge queue removals and reviews, newest page first. */
const TIMELINE_QUERY = `query($owner:String!,$name:String!,$number:Int!,$before:String){
  repository(owner:$owner,name:$name){
    pullRequest(number:$number){
      timelineItems(itemTypes:[REMOVED_FROM_MERGE_QUEUE_EVENT,PULL_REQUEST_REVIEW],last:50,before:$before){
        nodes{
          __typename
          ... on RemovedFromMergeQueueEvent{createdAt beforeCommit{oid}}
          ... on PullRequestReview{createdAt submittedAt state commit{oid}}
        }
        pageInfo{hasPreviousPage startCursor}
      }
    }
  }
}`;

/** `tq sql` over the transcript store, as JSON lines. */
function tqSql(sql: string, timeout: number): Record<string, unknown>[] {
  const output = commandOutput(
    "tq sql",
    "tq",
    ["sql", "--format", "JSONEachRow", sql],
    512 * 1024 * 1024,
    timeout
  );
  return parseJsonLines<Record<string, unknown>>(output);
}

function parseJsonLines<T>(body: string): T[] {
  return body
    .split("\n")
    .filter((line) => line.trim() !== "")
    .map((line) => JSON.parse(line) as T);
}

/** A string of a row, "" where the row holds none. */
function text(row: Record<string, unknown>, key: string): string {
  const value = row[key];
  return typeof value === "string"
    ? value
    : value === null || value === undefined
      ? ""
      : String(value);
}

/**
 * One day, as the SQL may hold it. The window's days reach the store's query as text, so each is
 * checked here rather than in the shell alone: a day that is not a day reaches no query at all.
 */
function sqlDay(day: string, what: string): string {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(day)) throw new ReadFailed(`${what} is no day: ${day}`);
  return day;
}

/**
 * One session id, as the SQL may hold it. A session id of the daemon is letters, digits and
 * hyphens; anything else is refused rather than quoted, since a backslash escapes a quote in a
 * ClickHouse string and a dropped quote would not be enough.
 */
function sqlSession(session: string): string {
  if (!/^[0-9A-Za-z-]+$/.test(session))
    throw new ReadFailed(`the store holds no session of this id: ${session.slice(0, 80)}`);
  return `'${session}'`;
}

/** The day after a day, so a window that ends on `to` holds every call of that day. */
function dayAfter(day: string): string {
  const at = Date.parse(`${sqlDay(day, "the window's last day")}T00:00:00Z`) + DAY_MS;
  return new Date(at).toISOString().slice(0, 10);
}

/** The entries of each session the store holds, built from its calls and their results. */
function storeSessions(
  sessions: string[],
  from: string,
  timeout: number
): Map<string, TranscriptEntry[]> {
  const held = new Map<string, TranscriptEntry[]>();
  if (sessions.length === 0) return held;
  const list = sessions.map(sqlSession).join(",");
  const start = sqlDay(from, "the window's first day");
  const rows = tqSql(
    `SELECT c.session_id AS session_id, c.call_id AS call_id, c.tool AS tool,
            toString(c.started_at) AS started_at, toString(c.ended_at) AS ended_at,
            c.is_error AS is_error, c.command AS command,
            tupleElement(m.payload, 1) AS result, tupleElement(m.payload, 2) AS result_length
     FROM calls c
     LEFT JOIN (SELECT session_id, host, tool_call_id,
                       any(tuple(substring(text, 1, ${STORE_RESULT_BYTES}), length(text))) AS payload
                FROM messages
                WHERE kind = 'tool_result' AND ts >= '${start}' AND session_id IN (${list})
                GROUP BY session_id, host, tool_call_id) m
       ON m.session_id = c.session_id AND m.host = c.host AND m.tool_call_id = c.call_id
     WHERE c.session_id IN (${list}) AND c.started_at >= '${start}'
     ORDER BY c.session_id, c.started_at`,
    timeout
  );
  for (const row of rows) {
    const session = text(row, "session_id");
    const entries = held.get(session) ?? [];
    const command = text(row, "command");
    const at = text(row, "started_at");
    const ended = text(row, "ended_at");
    entries.push({
      index: entries.length,
      at: at === "" ? null : `${at.replace(" ", "T")}Z`,
      kind: "call",
      tool: text(row, "tool"),
      callId: text(row, "call_id"),
      args: {},
      command,
    });
    entries.push({
      index: entries.length,
      at: ended === "" ? null : `${ended.replace(" ", "T")}Z`,
      kind: "result",
      tool: text(row, "tool"),
      callId: text(row, "call_id"),
      text: text(row, "result"),
      resultLength: Number(row.result_length),
      isError: row.is_error === true || row.is_error === 1 || row.is_error === "1",
    });
    held.set(session, entries);
  }
  return held;
}

interface StoreBackwardMove {
  session: string;
  at: string;
  issue: string | null;
}

/**
 * Every `request_backward_move` call the store holds in the window, by session and time. The
 * window runs to the end of `to`, the day the batch names, as every other read of the window
 * does: a bound at that day's midnight would drop its whole last day. A call the tool refused is
 * no return — the phase did not move — so a result marked an error is left out here, where the
 * count can still tell the two apart.
 */
function storeBackwardMoves(from: string, to: string, timeout: number): StoreBackwardMove[] {
  const rows = tqSql(
    `SELECT c.session_id AS session_id, toString(c.started_at) AS started_at, c.command AS command,
            c.is_error AS is_error
     FROM calls c
     WHERE c.tool = 'legion' AND c.command ILIKE '%request_backward_move%'
       AND c.started_at >= '${sqlDay(from, "the window's first day")}'
       AND c.started_at < '${dayAfter(to)}'
     ORDER BY c.started_at`,
    timeout
  );
  return rows
    .filter((row) => !(row.is_error === true || row.is_error === 1 || row.is_error === "1"))
    .map((row) => {
      const command = text(row, "command");
      const issue = /"issue"\s*:\s*"([A-Z][A-Z0-9]*-\d+)"/.exec(command)?.[1] ?? null;
      return {
        session: text(row, "session_id"),
        at: `${text(row, "started_at").replace(" ", "T")}Z`,
        issue,
      };
    });
}

/** The entries of each session file of a directory, in the form the store imports. */
function directorySessions(dir: string): Map<string, TranscriptEntry[]> {
  const held = new Map<string, TranscriptEntry[]>();
  for (const name of readdirSync(dir)) {
    if (!name.endsWith(".jsonl")) continue;
    const parsed = parseSession(readFileSync(path.join(dir, name), "utf8"));
    const session = parsed.session ?? name.replace(/\.jsonl$/, "");
    held.set(session, parsed.entries);
  }
  return held;
}

// ---------------------------------------------------------------------------
// collect
// ---------------------------------------------------------------------------

interface EventRead {
  seq: number;
  type: string;
  created_at: string;
  payload: Record<string, unknown>;
}

interface ResultsRead {
  checks: {
    block_id: string;
    ci_check?: string;
    pass_stands: { answer: string; reason?: string };
  }[];
}

/** The batch `collect` wrote, which `resolve` reads beside returns.jsonl. */
interface Batch {
  from: string;
  to: string;
  projects: string[];
  transcripts: string;
  reasons: string;
  collectedAt: string;
  /** The time `--now` gave, which the days were read against; absent when collect read its own clock. */
  clock?: string;
  lastStepsPassed: { project: string; count: number }[];
  unknown: Unknown[];
}

/** Each day of the window, as the unknown list names them. */
function daysOf(from: string, to: string): string[] {
  const days: string[] = [];
  for (
    let at = Date.parse(`${from}T00:00:00Z`);
    at <= Date.parse(`${to}T00:00:00Z`);
    at += DAY_MS
  ) {
    days.push(new Date(at).toISOString().slice(0, 10));
  }
  return days;
}

interface CollectArgs {
  dispatch: DispatchCredentials;
  githubApiUrl: string;
  githubToken: string;
  projects: string[];
  from: string;
  to: string;
  transcripts: { kind: "tq" } | { kind: "dir"; path: string } | { kind: "none" };
  reasons: "all" | "none";
  out: string;
  /**
   * The time collect reads the window's days against, in place of its own clock: a day that has
   * not ended by then is unknown. A control whose records are made the same day it counts them
   * gives the end of its window here; every summary then prints the time it was given.
   */
  now?: Date;
  timeoutMs?: number;
  sleep?: Sleep;
}

export async function collect(args: CollectArgs): Promise<void> {
  const started = new Date();
  const clock = args.now ?? started;
  const timeout = args.timeoutMs ?? REQUEST_TIMEOUT_MS;
  const dispatch = new ProductionDispatch(args.dispatch, fetch, args.sleep ?? Bun.sleep, timeout);
  const heldReads = new Map<string, Promise<unknown>>();
  const returnDispatch: DispatchReader = {
    get<T>(route: string): Promise<T> {
      let read = heldReads.get(route);
      if (read === undefined) {
        read = dispatch.get<T>(route).catch((error) => {
          heldReads.delete(route);
          throw error;
        });
        heldReads.set(route, read);
      }
      return read as Promise<T>;
    },
  };
  const github = new GitHub(args.githubApiUrl, args.githubToken, timeout);
  mkdirSync(args.out, { recursive: true });
  const unknown: Unknown[] = [];
  const lastStepsPassed: { project: string; count: number }[] = [];
  const lines: ReturnLine[] = [];
  const windowFrom = Date.parse(`${args.from}T00:00:00Z`);
  const windowTo = Date.parse(`${args.to}T00:00:00Z`) + DAY_MS;
  const days = daysOf(args.from, args.to);
  const unfinished = days.filter(
    (day) => Date.parse(`${day}T00:00:00Z`) + DAY_MS > clock.getTime()
  );
  let directoryTranscripts: Map<string, TranscriptEntry[]> | undefined;
  let storeMoves: { rows: StoreBackwardMove[] } | { error: unknown } | undefined;

  /** Every day of a project is unknown once one of its reads did not answer. */
  const cannotRead = (project: string, why: string) => {
    process.stderr.write(`unknown: ${project}: ${why}\n`);
    for (const day of days) {
      if (!unknown.some((entry) => entry.project === project && entry.day === day))
        unknown.push({ project, day });
    }
  };

  for (const project of args.projects) {
    for (const day of unfinished) unknown.push({ project, day });
    let issues: { key: string }[] = [];
    try {
      issues = await listIssues(dispatch, project, args.from);
    } catch (error) {
      cannotRead(project, `the issue listing did not answer: ${messageOf(error)}`);
      lastStepsPassed.push({ project, count: 0 });
      continue;
    }
    process.stderr.write(`${project}: ${issues.length} issues updated since ${args.from}\n`);
    const newestStep = new Map<string, { ended: number; passed: boolean }>();
    const found: { issue: string; record: StepRecord; task: string; steps: StepRecord[] }[] = [];
    // Every retro and merge step record of the project, by the session that ran it, whatever its
    // result and whatever day it ended: `addStoreOnly` files a `request_backward_move` the store
    // holds only where one of these says that session ran a retro or a merge.
    const phaseSteps = new Map<string, { issue: string; task: string; record: StepRecord }>();
    const reads = await mapLimit(issues, 8, async (issue) => {
      try {
        return await dispatch.get<IssueSteps>(`/api/v1/issues/${issue.key}/steps`);
      } catch (error) {
        cannotRead(project, `the steps of ${issue.key} did not answer: ${messageOf(error)}`);
        return null;
      }
    });
    for (const read of reads) {
      if (read === null) continue;
      for (const task of read.tasks ?? []) {
        const steps = task.steps ?? [];
        for (const record of steps) {
          if (record.kind !== "retro" && record.kind !== "merge") continue;
          if (record.session !== "")
            phaseSteps.set(record.session, { issue: read.issue, task: task.task, record });
          const ended = timeOf(record.ended_at);
          if (ended === null || ended < windowFrom || ended >= windowTo) continue;
          const previous = newestStep.get(read.issue);
          if (previous === undefined || ended > previous.ended)
            newestStep.set(read.issue, { ended, passed: record.result === "passed" });
          if (record.result !== "failed") continue;
          found.push({ issue: read.issue, record, task: task.task, steps });
        }
      }
    }
    let passed = 0;
    for (const step of newestStep.values()) if (step.passed) passed++;
    lastStepsPassed.push({ project, count: passed });
    process.stderr.write(
      `${project}: ${found.length} returns of the retro and the merge in the window\n`
    );
    // Estimate one page of commits and one timeline per return. The fleet shares the budget.
    github.budget(found.length * 2);

    const sessions = [
      ...new Set(found.map((row) => row.record.session).filter((session) => session !== "")),
    ];
    let transcripts = new Map<string, TranscriptEntry[]>();
    if (args.transcripts.kind === "tq") {
      try {
        transcripts = storeSessions(sessions, args.from, timeout);
      } catch (error) {
        process.stderr.write(
          `${project}: the transcript store did not answer: ${messageOf(error)}\n`
        );
      }
    } else if (args.transcripts.kind === "dir") {
      transcripts = directoryTranscripts ??= directorySessions(args.transcripts.path);
    }

    const collected = await mapLimit(found, 4, async (row) =>
      lineOf({ dispatch: returnDispatch, github, args, project, row, transcripts })
    );
    for (const line of collected) if (line !== null) lines.push(line);

    if (args.transcripts.kind === "tq") {
      try {
        if (storeMoves === undefined) {
          try {
            storeMoves = { rows: storeBackwardMoves(args.from, args.to, timeout) };
          } catch (error) {
            storeMoves = { error };
          }
        }
        if ("error" in storeMoves) throw storeMoves.error;
        addStoreOnly(lines, found, project, storeMoves.rows, args, phaseSteps);
      } catch (error) {
        cannotRead(project, `the store's backward moves did not answer: ${messageOf(error)}`);
      }
    }
  }

  writeFileSync(
    path.join(args.out, "returns.jsonl"),
    lines.map((line) => `${JSON.stringify(line)}\n`).join(""),
    { mode: 0o644 }
  );
  // The planted returns the readers read first, with the right reading and its note taken out.
  // The key stays in the program's own file, which `resolve` grades the readings against.
  const planted = plantedLines();
  writeFileSync(path.join(args.out, "planted-for-readers.jsonl"), plantedForReaders(planted), {
    mode: 0o644,
  });
  const batch: Batch = {
    from: args.from,
    to: args.to,
    projects: args.projects,
    transcripts:
      args.transcripts.kind === "dir" ? `dir:${args.transcripts.path}` : args.transcripts.kind,
    reasons: args.reasons,
    collectedAt: started.toISOString(),
    ...(args.now === undefined ? {} : { clock: args.now.toISOString() }),
    lastStepsPassed,
    unknown,
  };
  writeFileSync(path.join(args.out, "batch.json"), `${JSON.stringify(batch, null, 2)}\n`, {
    mode: 0o644,
  });
  process.stdout.write(
    `collected ${lines.length} returns of ${args.projects.join(", ")} into ${args.out}; ` +
      `${planted.length} planted returns for the readers; GitHub calls: ${github.madeCalls()}\n`
  );
}

function messageOf(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

/** Every issue of a project that changed since the window's first day. */
async function listIssues(
  dispatch: DispatchReader,
  project: string,
  from: string
): Promise<{ key: string }[]> {
  const query = new URLSearchParams({ project, updated_since: `${from}T00:00:00Z` });
  const issues = await dispatch.get<unknown>(`/api/v1/issues?${query}`);
  if (!Array.isArray(issues)) throw new ReadFailed("the issue listing is not an array");
  return issues as { key: string }[];
}

/** One return's line, read from Dispatch, GitHub and the role's transcript. */
async function lineOf(input: {
  dispatch: DispatchReader;
  github: GitHub;
  args: CollectArgs;
  project: string;
  row: { issue: string; record: StepRecord; task: string; steps: StepRecord[] };
  transcripts: Map<string, TranscriptEntry[]>;
}): Promise<ReturnLine | null> {
  const { dispatch, github, args, project, row, transcripts } = input;
  const record = row.record;
  const at = record.ended_at ?? record.started_at ?? "";
  const kind = record.kind === "retro" ? "retro" : "merge";

  let events: EventRead[] | null = null;
  try {
    events = await issueEvents(dispatch, row.issue);
  } catch (error) {
    process.stderr.write(`${row.issue}: the events did not answer: ${messageOf(error)}\n`);
  }

  const pull = pullRequestOf(events, at);
  const head = await headOf(dispatch, github, record, pull, at);

  // With `--reasons none` the program reads no reason at all, so the return rests on no claim
  // about any cause and resolves `pending`, whatever the readings say: that is what the first
  // control of `v-forward-count` asks of this run. A read that answered no message of the move
  // is no reason read either: the reason is what the causes are read from, and a return with
  // none rests on nothing, so `reasonRead` follows the reason itself, never the call's success.
  let reason: string | null = null;
  if (args.reasons === "all") {
    try {
      reason = await reasonOf(dispatch, row.issue, record, at);
      if (reason === null)
        process.stderr.write(`${row.issue}: no message of the move stands near ${at}\n`);
    } catch (error) {
      process.stderr.write(`${row.issue}: the messages did not answer: ${messageOf(error)}\n`);
    }
  }
  const reasonRead = reason !== null;

  let checks: CheckRead[] | null = null;
  if (head !== null) {
    try {
      const read = await dispatch.get<ResultsRead>(
        `/api/v1/issues/${row.issue}/results?at=${head}`
      );
      checks = read.checks.map((check) => ({
        blockId: check.block_id,
        ciCheck:
          check.ci_check === undefined || check.ci_check.trim() === ""
            ? null
            : check.ci_check.trim(),
        passStands: (check.pass_stands.answer === "yes"
          ? "yes"
          : check.pass_stands.answer === "no"
            ? "no"
            : "unknown") as CheckRead["passStands"],
        passReason: check.pass_stands.reason ?? "",
      }));
    } catch (error) {
      process.stderr.write(`${row.issue}: the results did not answer: ${messageOf(error)}\n`);
    }
  }

  let requirementIds: string[] | null = null;
  if (kind === "retro") {
    try {
      const read = await dispatch.get<IssueCoverage>(`/api/v1/issues/${row.issue}/coverage`);
      if (read.requirements === null)
        throw new ReadFailed("the response holds no requirements array");
      requirementIds = read.requirements.map((requirement) => requirement.block_id);
    } catch (error) {
      process.stderr.write(`${row.issue}: the coverage did not answer: ${messageOf(error)}\n`);
    }
  } else {
    requirementIds = [];
  }

  const approvals = events === null ? null : approvalsOf(events);

  const transcript = transcriptReadOf(transcripts.get(record.session), {
    apiHosts: github.hosts(),
  });

  const stated = statedCauses(reasonFacts({ kind, reason, reasonRead, checks, requirementIds }));
  let timeline: MergeBlockedRead["timeline"] = { state: "read", items: [] };
  if (stated.includes("merge-blocked")) {
    timeline = pull === null ? { state: "unread", items: [] } : await timelineOf(github, pull, at);
  }
  const personRequest: PersonRequestRead = stated.includes("person-request")
    ? await requestRead(dispatch, reason ?? "", row.issue)
    : { ref: null, state: "read", authorKind: null, at: null, asksForReturn: null };

  const facts: ReturnFacts = {
    kind,
    at,
    stepStartedAt: record.started_at,
    head,
    reason,
    reasonRead,
    checks,
    approvals,
    taskSteps: row.steps.map((step) => ({ role: step.role, kind: step.kind, type: step.type })),
    requirementIds,
    mergeBlocked: { head, transcript, timeline },
    personRequest,
  };
  return buildReturnLine(
    {
      project,
      issue: row.issue,
      task: row.task,
      attempt: record.attempt,
      role: record.role,
      session: record.session,
      heldBy: ["steps"],
    },
    facts,
    stated
  );
}

type ReturnIdentity = Pick<
  ReturnLine,
  "project" | "issue" | "task" | "attempt" | "role" | "session" | "heldBy"
>;

/** Build the same return line from either source, with unread sources kept distinct from empty ones. */
export function buildReturnLine(
  identity: ReturnIdentity,
  facts: ReturnFacts,
  stated?: StatedCause[]
): ReturnLine {
  const { kind, at, head, reason, reasonRead, checks, requirementIds, mergeBlocked } = facts;
  const { transcript, timeline } = mergeBlocked;
  return {
    id: `${identity.issue}/${identity.task}/${kind}/${identity.attempt}`,
    ...identity,
    kind,
    at,
    day: at.slice(0, 10),
    head,
    reason,
    reasonRead,
    sources: {
      transcript: transcript.state,
      timeline: timeline.state,
      results: checks === null ? "unread" : "read",
      coverage: requirementIds === null ? "unread" : "read",
    },
    causes: causeRecords(facts, stated),
    answers: [...transcript.answers, ...timeline.items],
  };
}

/** Every event of an issue, oldest first. */
async function issueEvents(dispatch: DispatchReader, issue: string): Promise<EventRead[]> {
  const events: EventRead[] = [];
  const limit = 200;
  for (let after = 0; ; ) {
    const page = await dispatch.get<EventRead[]>(
      `/api/v1/issues/${issue}/events?after=${after}&limit=${limit}`
    );
    events.push(...page);
    if (page.length < limit) return events;
    after = page[page.length - 1]?.seq ?? after + limit;
  }
}

/** Each approval of a new version of the issue's spec or Verification document, by its time. */
function approvalsOf(events: EventRead[]): { at: string }[] {
  return events
    .filter((event) => event.type === "artifact.approved")
    .filter((event) => {
      const name = typeof event.payload.name === "string" ? event.payload.name : "";
      return name !== "plan.md";
    })
    .map((event) => ({ at: event.created_at }));
}

/** The pull request the issue's events attribute to it, newest at or before the return. */
function pullRequestOf(
  events: EventRead[] | null,
  at: string
): { repo: string; number: number } | null {
  if (events === null) return null;
  const moment = timeOf(at);
  let found: { repo: string; number: number } | null = null;
  for (const event of events) {
    if (event.type !== "issue.pull_request_attribution_changed") continue;
    const when = timeOf(event.created_at);
    if (moment !== null && when !== null && when > moment && found !== null) continue;
    const repo = typeof event.payload.repo === "string" ? event.payload.repo : "";
    const number = typeof event.payload.number === "number" ? event.payload.number : 0;
    if (repo === "" || number === 0) continue;
    found = { repo, number };
  }
  return found;
}

/**
 * The head the role read: the commit the step's own handoff record names, where it names one, else
 * the newest commit of the pull request whose committer time is before the return. A step record
 * holds no commit of its own in this release, so the handoff record it names is the first source.
 */
export async function headOf(
  dispatch: DispatchReader,
  github: Pick<GitHub, "rest" | "graphql">,
  record: Pick<StepRecord, "report">,
  pull: { repo: string; number: number } | null,
  at: string
): Promise<string | null> {
  if (record.report !== null && record.report !== "") {
    try {
      const handoff = await dispatch.get<{ body: string }>(`/api/v1/handoffs/${record.report}`);
      const head = /"head"\s*:\s*"([0-9a-f]{40})"/.exec(handoff.body)?.[1];
      if (head !== undefined) return head;
    } catch {
      // The pull request's commits answer the head where the handoff does not.
    }
  }
  if (pull === null) return null;
  try {
    const moment = timeOf(at);
    if (moment === null) return null;
    let head: string | null = null;
    let seen = 0;
    for (let page = 1; ; page++) {
      const commits = await github.rest<{ sha: string; commit: { committer: { date: string } } }[]>(
        `/repos/${pull.repo}/pulls/${pull.number}/commits?per_page=100${page === 1 ? "" : `&page=${page}`}`
      );
      for (const commit of commits) {
        const when = timeOf(commit.commit?.committer?.date ?? null);
        if (when !== null && when <= moment) head = commit.sha;
      }
      seen += commits.length;
      // GitHub's REST pull request commit list stops after 250. Do not mistake that for the tip.
      if (seen >= 250) return await headFromCommitConnection(github, pull, moment);
      if (commits.length < 100) return head;
    }
  } catch {
    return null;
  }
}

/** Page the GitHub commit connection when the REST list may have omitted newer commits. */
async function headFromCommitConnection(
  github: Pick<GitHub, "graphql">,
  pull: { repo: string; number: number },
  moment: number
): Promise<string | null> {
  const query = `query($owner:String!,$name:String!,$number:Int!,$after:String){
    repository(owner:$owner,name:$name){
      pullRequest(number:$number){
        commits(first:100,after:$after){
          nodes{commit{oid committedDate}}
          pageInfo{hasNextPage endCursor}
        }
      }
    }
  }`;
  type Page = {
    nodes: { commit: { oid: string; committedDate: string } }[];
    pageInfo: { hasNextPage: boolean; endCursor: string | null };
  };
  const [owner, name] = pull.repo.split("/");
  let after: string | null = null;
  let head: string | null = null;
  for (;;) {
    const data = (await github.graphql(query, {
      owner,
      name,
      number: pull.number,
      ...(after === null ? {} : { after }),
    })) as { repository?: { pullRequest?: { commits: Page } } };
    const commits = data.repository?.pullRequest?.commits;
    if (commits === undefined) return null;
    const match = commits.nodes.findLast(({ commit }) => {
      const when = timeOf(commit.committedDate);
      return when !== null && when <= moment;
    });
    if (match !== undefined) head = match.commit.oid;
    const { hasNextPage, endCursor } = commits.pageInfo;
    if (!hasNextPage) return head;
    if (endCursor === null || endCursor === after) return null;
    after = endCursor;
  }
}

/**
 * The reason of a return: the daemon's own message of the move, as backwardMoveReason writes it.
 * It answers null where no message of this role's move stands in the window around the return,
 * and the line that reads it holds `reasonRead` to that answer: a reason nothing answered is a
 * reason not read, and the return rests on no claim at all.
 */
export async function reasonOf(
  dispatch: DispatchReader,
  issue: string,
  record: { role: string },
  at: string
): Promise<string | null> {
  const messages = await dispatch.get<MessageRead[]>(`/api/v1/issues/${issue}/messages`);
  const moment = timeOf(at);
  const form =
    /^Legion moved this issue from (\S+) back to (\S+) at the ([a-z]+)'s request(?::\s*|,\s*)?([\s\S]*)$/;
  let found: { at: number; reason: string } | null = null;
  for (const read of messages) {
    const body = read.message.body ?? "";
    const match = form.exec(body.trim());
    if (match === null) continue;
    if (match[3] !== record.role) continue;
    const when = timeOf(read.message.created_at);
    if (when === null || moment === null) continue;
    if (when < moment - 120_000 || when > moment + 900_000) continue;
    const reason = (match[4] ?? "").split("\n\n<!--")[0]?.trim() ?? "";
    if (found === null || Math.abs(when - moment) < Math.abs(found.at - moment))
      found = { at: when, reason };
  }
  return found === null ? null : found.reason;
}

/** Read every page back to the start of the timeline. */
async function timelineNodes(
  github: GitHub,
  pull: { repo: string; number: number }
): Promise<unknown[]> {
  const [owner, name] = pull.repo.split("/");
  const pages: unknown[][] = [];
  const seen = new Set<string>();
  let before: string | null = null;
  type Page = { nodes?: unknown[]; pageInfo?: { hasPreviousPage?: boolean; startCursor?: string } };
  for (;;) {
    const data = (await github.graphql(TIMELINE_QUERY, {
      owner,
      name,
      number: pull.number,
      ...(before === null ? {} : { before }),
    })) as { repository?: { pullRequest?: { timelineItems?: Page } } };
    const page = data?.repository?.pullRequest?.timelineItems;
    if (!Array.isArray(page?.nodes)) throw new ReadFailed("the timeline page holds no nodes array");
    pages.push(page.nodes);
    if (page.pageInfo?.hasPreviousPage === false) break;
    const cursor = page.pageInfo?.startCursor;
    if (page.pageInfo?.hasPreviousPage !== true || !cursor || seen.has(cursor))
      throw new ReadFailed("the timeline page holds no usable previous cursor");
    seen.add(cursor);
    before = cursor;
  }
  return pages.reverse().flat();
}

/** The timeline items of a pull request that count: each about a head, before the return. */
async function timelineOf(
  github: GitHub,
  pull: { repo: string; number: number },
  at: string
): Promise<MergeBlockedRead["timeline"]> {
  const moment = timeOf(at);
  try {
    const nodes = await timelineNodes(github, pull);
    const items: Answer[] = [];
    for (const node of nodes) {
      if (!isObject(node)) continue;
      const kind = typeof node.__typename === "string" ? node.__typename : "";
      const createdAt = typeof node.createdAt === "string" ? node.createdAt : null;
      const when = timeOf(createdAt);
      if (moment !== null && when !== null && when >= moment) continue;
      if (kind === "RemovedFromMergeQueueEvent") {
        const before =
          isObject(node.beforeCommit) && typeof node.beforeCommit.oid === "string"
            ? node.beforeCommit.oid
            : null;
        items.push({
          source: "timeline",
          place: "REMOVED_FROM_MERGE_QUEUE_EVENT",
          at: createdAt,
          value: "blocked",
          head: before,
        });
        continue;
      }
      if (kind === "PullRequestReview" && node.state === "CHANGES_REQUESTED") {
        const commit =
          isObject(node.commit) && typeof node.commit.oid === "string" ? node.commit.oid : null;
        const submitted = typeof node.submittedAt === "string" ? node.submittedAt : createdAt;
        const reviewed = timeOf(submitted);
        if (moment !== null && reviewed !== null && reviewed >= moment) continue;
        items.push({
          source: "timeline",
          place: "PULL_REQUEST_REVIEW CHANGES_REQUESTED",
          at: submitted,
          value: "blocked",
          head: commit,
        });
      }
    }
    return { state: "read", items };
  } catch {
    return { state: "unread", items: [] };
  }
}

/**
 * Each `request_backward_move` the store holds that Dispatch's step records do not: a return of
 * that source alone, listed with it.
 *
 * It files a call only where Dispatch's step records say that session ran a retro or a merge of
 * this project. R23 is about those two steps, and nothing else returns a task the same way: an
 * architect's move at its acceptance is a return the spec keeps, and its call is the one a
 * `request_backward_move` names an issue in (`tools.test.ts`), so filing every call that names an
 * issue would file every architect's move as a retro of unknown role that nothing can resolve,
 * and no window holding one could ever read `pass`. The step record also gives the line its
 * issue, its task, its kind and its role, so a store-only return is named as the step names it.
 */
export function addStoreOnly(
  lines: ReturnLine[],
  found: { issue: string; record: StepRecord; task: string; steps: StepRecord[] }[],
  project: string,
  calls: StoreBackwardMove[],
  args: { from: string; to: string },
  phaseSteps: Map<string, { issue: string; task: string; record: StepRecord }>
): void {
  const byId = new Map(lines.map((line) => [line.id, line]));
  const collected = new Set(found.map((row) => row.record.session));
  const windowFrom = Date.parse(`${args.from}T00:00:00Z`);
  const windowTo = Date.parse(`${args.to}T00:00:00Z`) + DAY_MS;
  for (const call of calls) {
    if (collected.has(call.session)) {
      for (const line of byId.values()) {
        if (line.session === call.session && !line.heldBy.includes("transcript"))
          line.heldBy.push("transcript");
      }
      continue;
    }
    const step = phaseSteps.get(call.session);
    if (step === undefined) continue;
    const when = timeOf(call.at);
    if (when === null || when < windowFrom || when >= windowTo) continue;
    if (!step.issue.startsWith(`${project}-`)) continue;
    const kind = step.record.kind === "retro" ? "retro" : "merge";
    const line = buildReturnLine(
      {
        project,
        issue: step.issue,
        task: step.task,
        attempt: step.record.attempt,
        role: step.record.role,
        session: call.session,
        heldBy: ["transcript"],
      },
      {
        kind,
        at: call.at,
        stepStartedAt: step.record.started_at,
        head: null,
        reason: null,
        reasonRead: false,
        checks: null,
        approvals: null,
        taskSteps: [],
        requirementIds: null,
        mergeBlocked: {
          head: null,
          transcript: { state: "read", answers: [] },
          timeline: { state: "unread", items: [] },
        },
        personRequest: {
          ref: null,
          state: "unread",
          authorKind: null,
          at: null,
          asksForReturn: null,
        },
      }
    );
    if (byId.has(line.id)) continue;
    byId.set(line.id, line);
    lines.push(line);
  }
}

// ---------------------------------------------------------------------------
// The planted returns, and the readings of them
// ---------------------------------------------------------------------------

/** One planted return: a line of the same shape as a real one, with the reading it must get. */
export interface PlantedLine extends ReturnLine {
  /** The reading of this return that is right, which a reader must not be given. */
  true: Pick<Reading, "own" | "confirmed">;
  /** Why that reading is right, for the person who reads the grades, not for the reader. */
  note: string;
}

/** The file of the planted returns, which stands beside this program. */
const PLANTED_FILE = path.join(import.meta.dir, "planted.jsonl");

/** Every planted return from the committed file. */
function plantedLines(): PlantedLine[] {
  return parseJsonLines<PlantedLine>(readFileSync(PLANTED_FILE, "utf8"));
}

/**
 * A reader gets the same line as a real return, without the right reading or its note.
 */
export function plantedForReaders(planted: PlantedLine[]): string {
  return planted
    .map((line) => {
      const { true: _answer, note: _note, ...rest } = line;
      return `${JSON.stringify(rest)}\n`;
    })
    .join("");
}

/**
 * Each reading of a planted return that is wrong, by its reader. The planted returns are the
 * readers' own control: a reader that reads one of them wrongly has shown that it reads the rule
 * wrongly, so `resolve` refuses its readings rather than counting them. `resolve` also refuses
 * live readings from each reader that did not read every planted return.
 */
export function plantedFaults(planted: PlantedLine[], readings: Reading[]): string[] {
  const faults: string[] = [];
  for (const line of planted) {
    for (const reading of readings.filter((one) => one.return === line.id)) {
      // Check unknown keys from JSON too: they cannot confirm a cause the key does not name.
      const causes = new Set([
        ...(Object.keys(line.true.confirmed) as StatedCause[]),
        ...(Object.keys(reading.confirmed) as StatedCause[]),
      ]);
      const wrong: string[] = [];
      if (reading.own !== line.true.own)
        wrong.push(`own ${reading.own}, where the return is ${line.true.own}`);
      for (const cause of causes) {
        const read = reading.confirmed[cause] === true;
        const right = line.true.confirmed[cause] === true;
        if (read !== right) wrong.push(`${cause} ${read}, where it is ${right}`);
      }
      if (wrong.length > 0)
        faults.push(
          `reader ${reading.reader} (${reading.model}) read the planted return ${line.id} wrongly: ${wrong.join("; ")}. ${line.note}`
        );
    }
  }
  return faults;
}

// ---------------------------------------------------------------------------
// resolve
// ---------------------------------------------------------------------------

/** Each reader and model that read a live return must read every plant. */
function missingPlants(
  planted: PlantedLine[],
  returns: ReturnLine[],
  readings: Reading[]
): string[] {
  const ids = new Set(returns.map((ret) => ret.id));
  const liveReaders = new Set<string>();
  const readBy = new Map<string, Set<string>>();
  for (const reading of readings) {
    const reader = `reader ${reading.reader} (${reading.model})`;
    if (ids.has(reading.return)) liveReaders.add(reader);
    const idsRead = readBy.get(reader) ?? new Set<string>();
    idsRead.add(reading.return);
    readBy.set(reader, idsRead);
  }
  const faults: string[] = [];
  for (const reader of liveReaders) {
    const missing = planted.filter((line) => !readBy.get(reader)?.has(line.id));
    if (missing.length > 0)
      faults.push(
        `${reader} did not read planted returns: ${missing.map((line) => line.id).join(", ")}`
      );
  }
  return faults;
}

function resolve(out: string, readingsFile: string): void {
  const returns = parseJsonLines<ReturnLine>(readFileSync(path.join(out, "returns.jsonl"), "utf8"));
  const batch = JSON.parse(readFileSync(path.join(out, "batch.json"), "utf8")) as Batch;
  const readings =
    readingsFile === "" ? [] : parseJsonLines<Reading>(readFileSync(readingsFile, "utf8"));

  const planted = plantedLines();
  const faults = [
    ...plantedFaults(planted, readings),
    ...missingPlants(planted, returns, readings),
    ...readerTwoFaults(returns, readings),
  ];
  if (faults.length > 0) {
    for (const fault of faults) process.stderr.write(`readings refused: ${fault}\n`);
    process.exit(1);
  }

  const resolved: ResolvedLine[] = returns.map((ret) => {
    const mine = readings.filter((reading) => reading.return === ret.id);
    const answer = resolveReturn(ret, readings);
    return { ...ret, readings: mine, final: answer.final, class: answer.class, why: answer.why };
  });
  writeFileSync(
    path.join(out, "resolved.jsonl"),
    resolved.map((line) => `${JSON.stringify(line)}\n`).join(""),
    { mode: 0o644 }
  );

  const everyProject = [...new Set([...batch.projects, ...resolved.map((ret) => ret.project)])];
  for (const project of everyProject) {
    const text = summaryOf({
      returns: resolved.filter((ret) => ret.project === project),
      lastStepsPassed: batch.lastStepsPassed.find((entry) => entry.project === project)?.count ?? 0,
      unknown: batch.unknown.filter((entry) => entry.project === project),
      clock: batch.clock,
    });
    writeFileSync(path.join(out, `summary-${project}.txt`), text, { mode: 0o644 });
  }
  const whole = summaryOf({
    returns: resolved,
    lastStepsPassed: batch.lastStepsPassed.reduce((sum, entry) => sum + entry.count, 0),
    unknown: batch.unknown,
    clock: batch.clock,
  });
  writeFileSync(path.join(out, "summary.txt"), whole, { mode: 0o644 });
  process.stdout.write(whole);
}

// ---------------------------------------------------------------------------
// The command line
// ---------------------------------------------------------------------------

const USAGE = `usage:
  bun forward-count.ts collect [--dispatch-url <url>] [--token-file <file>] [--github-api-url <url>] \\
    [--github-token-file <file>] --projects <K1,K2,…> --from <YYYY-MM-DD> --to <YYYY-MM-DD> \\
    [--transcripts tq|dir:<path>|none] [--reasons all|none] [--now <RFC 3339 time>] --out <dir>
  bun forward-count.ts resolve --out <dir> [--readings <readings.jsonl>]`;

function flags(argv: string[]): Map<string, string> {
  const given = new Map<string, string>();
  for (let place = 0; place < argv.length; place++) {
    const word = argv[place] ?? "";
    if (!word.startsWith("--")) continue;
    const equals = word.indexOf("=", 2);
    if (equals !== -1) {
      given.set(word.slice(2, equals), word.slice(equals + 1));
      continue;
    }
    const next = argv[place + 1];
    given.set(word.slice(2), next !== undefined && !next.startsWith("--") ? next : "true");
    if (next !== undefined && !next.startsWith("--")) place++;
  }
  return given;
}

function fileText(file: string, what: string): string {
  if (!existsSync(file)) {
    process.stderr.write(`${what} names ${file}, which is no file\n`);
    process.exit(2);
  }
  return readFileSync(file, "utf8").trim();
}

async function main(argv: string[]): Promise<void> {
  const command = argv[0];
  const given = flags(argv.slice(1));
  if (command === "resolve") {
    const out = given.get("out") ?? "";
    if (out === "") {
      process.stderr.write(`${USAGE}\n`);
      process.exit(2);
    }
    resolve(out, given.get("readings") ?? "");
    return;
  }
  if (command !== "collect") {
    process.stderr.write(`${USAGE}\n`);
    process.exit(2);
  }
  const transcripts = given.get("transcripts") ?? "none";
  const required = ["projects", "from", "to", "out"];
  if (given.has("token-file")) required.push("dispatch-url");
  const missing = required.filter((name) => (given.get(name) ?? "") === "");
  if (missing.length > 0) {
    process.stderr.write(`collect needs ${missing.join(", ")}\n${USAGE}\n`);
    process.exit(2);
  }
  const nowText = given.get("now");
  const now = nowText === undefined ? undefined : new Date(nowText);
  if (now !== undefined && Number.isNaN(now.getTime())) {
    process.stderr.write(`--now takes an RFC 3339 time, not ${nowText}\n${USAGE}\n`);
    process.exit(2);
  }
  let dispatch: DispatchCredentials;
  try {
    if (given.has("token-file")) {
      dispatch = {
        url: (given.get("dispatch-url") ?? "").replace(/\/+$/, ""),
        credential: bearerCredential(fileText(given.get("token-file") ?? "", "--token-file")),
      };
    } else {
      const env = {
        ...process.env,
        ...(given.has("dispatch-url") ? { DISPATCH_URL: given.get("dispatch-url") } : {}),
        AGENT_SECRETS_SESSION: process.env.AGENT_SECRETS_SESSION ?? process.env.DISPATCH_SESSION_ID,
        DISPATCH_BROKER_TOKEN_FILE: undefined,
        DISPATCH_BROKER_DPOP_KEY_FILE: undefined,
        DISPATCH_TOKEN_BROKER_AS_OF: undefined,
        PERSON_SIGNIN_TRADE: "off",
      };
      dispatch = await resolveDispatch(env, process.cwd());
      // Resolution is lazy: no trade happens until headers are requested. Narrow only the
      // broker route, since forcing it in an operator's bearer-only shell would refuse it.
      if (dispatch.credential.scheme === "DPoP") {
        dispatch = await resolveDispatch(
          { ...env, DISPATCH_TOKEN_BROKER_READ: "1" },
          process.cwd()
        );
      }
    }
    // A missing or refused credential means nothing can be collected, not an empty window.
    // Make the initial trade here so its refusal keeps the shell's UNKNOWN/exit-2 contract.
    await dispatch.credential.headers(
      "GET",
      `${dispatch.url}/api/v1/issues`,
      undefined,
      AbortSignal.timeout(REQUEST_TIMEOUT_MS)
    );
  } catch (error) {
    process.stdout.write(`UNKNOWN: ${messageOf(error)}\n`);
    process.exit(2);
  }
  const args: CollectArgs = {
    dispatch,
    githubApiUrl: given.get("github-api-url") ?? "https://api.github.com",
    githubToken:
      given.get("github-token-file") === undefined
        ? ""
        : fileText(given.get("github-token-file") ?? "", "--github-token-file"),
    projects: (given.get("projects") ?? "")
      .split(",")
      .map((project) => project.trim())
      .filter((project) => project !== ""),
    from: given.get("from") ?? "",
    to: given.get("to") ?? "",
    transcripts: transcripts.startsWith("dir:")
      ? { kind: "dir", path: transcripts.slice(4) }
      : transcripts === "tq"
        ? { kind: "tq" }
        : { kind: "none" },
    reasons: given.get("reasons") === "none" ? "none" : "all",
    out: given.get("out") ?? "",
    ...(now === undefined ? {} : { now }),
  };
  const githubSource =
    args.githubToken === "" ? "GitHub through gh api" : "GitHub through --github-token-file";
  process.stdout.write(
    `== collect\n   ${args.projects.join(",")}, ${args.from} to ${args.to}, reasons ${args.reasons}, ` +
      `transcripts ${transcripts}, Dispatch ${dispatch.url}, ${githubSource} (${args.githubApiUrl})\n`
  );
  await collect(args);
}

if (import.meta.main) {
  await main(process.argv.slice(2));
}
