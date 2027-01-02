#!/usr/bin/env bun
import { spawnSync } from "node:child_process";
import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import type { Comment, IssueCoverage, MessageRead, StepRecord } from "@legion/contracts";
import { MAX_ISSUE_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";
import type { IssueListPageV2, PageOfStepTask, StepTask } from "@legion/contracts/dispatch-api-v2";
import { COMMIT_ID_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import { everyRow, rowsOfEveryPage } from "@legion/contracts/whole-list";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { listMoved } from "@legion/envoy-client/dispatch-http";
import {
  mapLimit,
  ProductionDispatch,
  REQUEST_TIMEOUT_MS,
  type Sleep,
} from "../skill-scenarios/production-dispatch";

const DAY_MS = 86_400_000;
const STORE_RESULT_BYTES = 40_000;

const COMMIT_ID = COMMIT_ID_PATTERN.source.slice(1, -1);
const MATCH_HEAD_COMMIT = new RegExp(String.raw`--match-head-commit[= ]+(${COMMIT_ID})\b`);
const HEAD_REF_OID = new RegExp(String.raw`"headRefOid"\s*:\s*"(${COMMIT_ID})"`);
const HEAD_SHA = new RegExp(String.raw`"head"\s*:\s*\{[^}]*"sha"\s*:\s*"(${COMMIT_ID})"`);

type Phase = "retro" | "merge";
type ReadState = "read" | "unread";

const CAUSES = [
  "merge-blocked",
  "ci",
  "failed-check",
  "news",
  "goal-check",
  "person-request",
] as const;
type StatedCause = (typeof CAUSES)[number];

type RecordState = "established" | "absent" | "undetermined" | "unread";

type AnswerValue = "blocked" | "clear" | "indeterminate";

export interface Answer {
  source: "transcript" | "timeline";
  place: string;
  at: string | null;
  value: AnswerValue;
  head: string | null;
}

export interface MergeBlockedRead {
  head: string | null;
  transcript: { state: ReadState; answers: Answer[] };
  timeline: { state: ReadState; items: Answer[] };
}

export interface PersonRequestRead {
  ref: string | null;
  state: ReadState;
  authorKind: "person" | "session" | "role" | "app" | null;
  at: string | null;
  asksForReturn: boolean | null;
  why?: string;
}

interface CauseRecord {
  cause: StatedCause;
  state: RecordState;
  step: number | null;
}

interface CheckRead {
  blockId: string;
  ciCheck: string | null;
  passStands: "yes" | "no" | "unknown";
  passReason: string;
}

export interface ReturnFacts {
  kind: Phase;
  at: string;
  stepStartedAt: string | null;
  head: string | null;
  reason: string | null;
  reasonRead: boolean;
  checks: CheckRead[] | null;
  approvals: { at: string }[] | null;
  taskSteps: { role: string; kind: string; type: string }[];
  requirementIds: string[] | null;
  mergeBlocked: MergeBlockedRead;
  personRequest: PersonRequestRead;
}

export interface ReturnLine {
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
  heldBy: ("steps" | "transcript")[];
  sources: {
    transcript: ReadState;
    timeline: ReadState;
    results: ReadState;
    coverage: ReadState;
  };
  causes: CauseRecord[];
  answers: Answer[];
}

export interface Reading {
  return: string;
  reader: "1" | "2" | "resolver";
  model: string;
  own: boolean;
  confirmed: Partial<Record<StatedCause, boolean>>;
}

type ResolvedClass = "against-R23" | "mixed" | `exempt:${StatedCause}` | "unexplained" | "pending";

interface ResolvedLine extends ReturnLine {
  readings: Reading[];
  final: Reading | null;
  class: ResolvedClass;
  why: string;
}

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

function timeOf(at: string | null | undefined): number | null {
  if (at === null || at === undefined || at === "") return null;
  const parsed = Date.parse(at);
  return Number.isNaN(parsed) ? null : parsed;
}

export interface TranscriptEntry {
  index: number;
  at: string | null;
  kind: "call" | "result" | "assistant" | "delivery" | "user" | "system";
  tool?: string;
  callId?: string;
  command?: string;
  args?: Record<string, unknown>;
  text?: string;
  resultLength?: number;
  isError?: boolean;
}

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
      const head = MATCH_HEAD_COMMIT.exec(command)?.[1] ?? null;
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

function answerOfPayload(text: string): { value: AnswerValue; head: string | null } | null {
  const mergeable = /"mergeable"\s*:\s*"?(MERGEABLE|CONFLICTING|UNKNOWN|true|false|null)"?/i.exec(
    text
  )?.[1];
  const status =
    /"mergeStateStatus"\s*:\s*"([A-Za-z_]+)"/.exec(text)?.[1] ??
    /"mergeable_state"\s*:\s*"([A-Za-z_]+)"/.exec(text)?.[1];
  if (mergeable === undefined && status === undefined) return null;
  const head = HEAD_REF_OID.exec(text)?.[1] ?? HEAD_SHA.exec(text)?.[1] ?? null;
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

function refusedByGitHub(text: string): boolean {
  const lower = text.toLowerCase();
  return MERGE_REFUSAL_WORDS.some((word) => lower.includes(word));
}

function backwardMoveCall(entry: TranscriptEntry): boolean {
  if (entry.kind !== "call") return false;
  if (isObject(entry.args) && entry.args.op === "request_backward_move") return true;
  return (entry.command ?? "").includes("request_backward_move");
}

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

interface ReasonFacts {
  kind: Phase;
  reason: string | null;
  checkIds: string[];
  ciJobNames: string[];
  requirementIds: string[];
  checksRead: boolean;
  coverageRead: boolean;
}

const BLOCK_WORDS = [
  "CONFLICTING",
  "DIRTY",
  "BLOCKED",
  "conflict",
  "CHANGES_REQUESTED",
  "requested changes",
  "merge queue",
];

const CI_WORDS = ["failed_checks", "merge_group", "required check"];

const CHECK_WORDS = ["check", "verification"];
const GOAL_WORDS = ["requirement", "unmet", "the goal"];

const PERSON_WORDS = ["person", "owner", "human", "operator"];
const ASK_WORDS = ["request", "requested", "asked", "asks", "wants"];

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

export function requestReference(reason: string): string | null {
  const found = /dispatch:\/\/[A-Z][A-Z0-9]*-\d+(?:\/[A-Za-z-]+\/[0-9a-f-]+)?/.exec(reason);
  return found === null ? null : found[0];
}

const NEWS = /\b(spec|verification)\b[^.\n]{0,60}?\bv(?:ersion)?\s?(\d+)/i;

function namesWord(text: string, name: string): boolean {
  if (name === "") return false;
  const escaped = name.replace(/[.*+?^${}()|[\]\\-]/g, "\\$&");
  return new RegExp(`(^|[^A-Za-z0-9_-])${escaped}([^A-Za-z0-9_-]|$)`, "i").test(text);
}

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

function personRequestRecord(facts: ReturnFacts): RecordState {
  const read = facts.personRequest;
  if (read.ref === null) return "absent";
  if (read.state === "unread") return "unread";
  if (read.authorKind !== "person") return "absent";
  if (read.at === null || read.at >= facts.at) return "absent";
  return read.asksForReturn === true ? "established" : "absent";
}

const RETURN_WORDS = ["back", "revert", "undo", "redo", "return", "reopen"];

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

function authorKindOf(kind: string): PersonRequestRead["authorKind"] {
  const lower = kind.toLowerCase();
  if (lower === "user" || lower === "person") return "person";
  if (lower === "session" || lower === "agent") return "session";
  if (lower === "role") return "role";
  if (lower === "app" || lower === "bot") return "app";
  return null;
}

function otherRecord(
  cause: Exclude<StatedCause, "merge-blocked" | "person-request">,
  facts: ReturnFacts
): RecordState {
  if (facts.head === null || facts.head === "") return "unread";
  const reason = facts.reason ?? "";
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
      if (facts.requirementIds === null) return "unread";
      const reviewed = facts.taskSteps.some(
        (step) => step.role === "reviewer" || step.role === "acceptance"
      );
      return reviewed ? "absent" : "established";
    }
  }
}

function causeHolds(record: CauseRecord, confirmed: boolean): boolean | "pending" {
  if (!confirmed) return false;
  if (record.state === "established") return true;
  if (record.state === "absent") return false;
  return "pending";
}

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

function readingsAgree(ret: ReturnLine, one: Reading, two: Reading): boolean {
  if (one.own !== two.own) return false;
  return ret.causes.every(
    (record) => (one.confirmed[record.cause] === true) === (two.confirmed[record.cause] === true)
  );
}

function classWith(ret: ReturnLine, reading: Reading): ResolvedClass {
  const request = ret.causes.find((record) => record.cause === "person-request");
  if (request !== undefined && request.state === "absent") return "unexplained";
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

export function resolveReturn(
  ret: ReturnLine,
  readings: Reading[]
): { class: ResolvedClass; final: Reading | null; why: string } {
  if (!ret.reasonRead) return { class: "pending", final: null, why: "the reason was not read" };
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

interface SummaryReturn {
  issue: string;
  class: ResolvedClass;
}

interface Unknown {
  project: string;
  day: string | null;
}

export function summaryOf(input: {
  returns: SummaryReturn[];
  lastStepsPassed: number;
  unknown: Unknown[];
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

class ReadFailed extends Error {}

interface DispatchReader {
  get<T>(route: string): Promise<T>;
}

class GitHub {
  private calls = 0;
  private readonly answers = new Map<string, unknown>();

  constructor(
    private readonly api: string,
    private readonly token: string,
    private readonly timeoutMs: number
  ) {}

  private viaGh(): boolean {
    return this.token === "";
  }

  madeCalls(): number {
    return this.calls;
  }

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

  hosts(): string[] {
    const hosts = ["api.github.com"];
    try {
      hosts.push(new URL(this.api).host.toLowerCase());
    } catch {}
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

function ghApi(args: string[], timeout: number): unknown {
  const operation = `gh ${args.slice(0, 2).join(" ")}`;
  const output = commandOutput(operation, "gh", args, 64 * 1024 * 1024, timeout);
  try {
    return JSON.parse(output);
  } catch (error) {
    throw new ReadFailed(`${operation} answered no JSON: ${messageOf(error)}`);
  }
}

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

function text(row: Record<string, unknown>, key: string): string {
  const value = row[key];
  return typeof value === "string"
    ? value
    : value === null || value === undefined
      ? ""
      : String(value);
}

function sqlDay(day: string, what: string): string {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(day)) throw new ReadFailed(`${what} is no day: ${day}`);
  return day;
}

function sqlSession(session: string): string {
  if (!/^[0-9A-Za-z-]+$/.test(session))
    throw new ReadFailed(`the store holds no session of this id: ${session.slice(0, 80)}`);
  return `'${session}'`;
}

function dayAfter(day: string): string {
  const at = Date.parse(`${sqlDay(day, "the window's last day")}T00:00:00Z`) + DAY_MS;
  return new Date(at).toISOString().slice(0, 10);
}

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

interface Batch {
  from: string;
  to: string;
  projects: string[];
  transcripts: string;
  reasons: string;
  collectedAt: string;
  clock?: string;
  lastStepsPassed: { project: string; count: number }[];
  unknown: Unknown[];
}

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
  dispatchUrl: string;
  token: string;
  githubApiUrl: string;
  githubToken: string;
  projects: string[];
  from: string;
  to: string;
  transcripts: { kind: "tq" } | { kind: "dir"; path: string } | { kind: "none" };
  reasons: "all" | "none";
  out: string;
  now?: Date;
  timeoutMs?: number;
  sleep?: Sleep;
}

export async function collect(args: CollectArgs): Promise<void> {
  const started = new Date();
  const clock = args.now ?? started;
  const timeout = args.timeoutMs ?? REQUEST_TIMEOUT_MS;
  const dispatch = new ProductionDispatch(
    { url: args.dispatchUrl, credential: bearerCredential(args.token) },
    fetch,
    args.sleep ?? Bun.sleep,
    timeout
  );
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
    const phaseSteps = new Map<string, { issue: string; task: string; record: StepRecord }>();
    const reads = await mapLimit(issues, 8, async (issue) => {
      try {
        return { issue: issue.key, tasks: await issueStepTasks(dispatch, issue.key) };
      } catch (error) {
        cannotRead(project, `the steps of ${issue.key} did not answer: ${messageOf(error)}`);
        return null;
      }
    });
    for (const read of reads) {
      if (read === null) continue;
      for (const task of read.tasks) {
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

async function listIssues(
  dispatch: DispatchReader,
  project: string,
  from: string
): Promise<{ key: string }[]> {
  const query = new URLSearchParams({
    project,
    updated_from: `${from}T00:00:00Z`,
    sort: "created",
    limit: `${MAX_ISSUE_PAGE_LIMIT}`,
  });
  return rowsOfEveryPage(`/api/v2/issues?${query}`, async (address) => {
    const page = await dispatch.get<Partial<IssueListPageV2>>(address);
    const { items, next } = page;
    if (!Array.isArray(items) || next === undefined)
      throw new ReadFailed("the issue listing is not a page of issues");
    return { items, next };
  });
}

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

  let reason: string | null = null;
  if (args.reasons === "all") {
    try {
      reason = await reasonOf(dispatch, row.issue, record, at);
      if (reason === null)
        process.stderr.write(`${row.issue}: no post of the move stands near ${at}\n`);
    } catch (error) {
      process.stderr.write(`${row.issue}: the posts did not answer: ${messageOf(error)}\n`);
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

function issueStepTasks(dispatch: DispatchReader, issue: string): Promise<StepTask[]> {
  const route = ["api", "v2", "issues", issue, "step-tasks"];
  return everyRow<StepTask>(
    ({ limit, offset }) =>
      dispatch.get<PageOfStepTask>(`/${route.join("/")}?limit=${limit}&offset=${offset}`),
    ({ task }) => task,
    listMoved(route)
  );
}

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

function approvalsOf(events: EventRead[]): { at: string }[] {
  return events
    .filter((event) => event.type === "artifact.approved")
    .filter((event) => {
      const name = typeof event.payload.name === "string" ? event.payload.name : "";
      return name !== "plan.md";
    })
    .map((event) => ({ at: event.created_at }));
}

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

export async function headOf(
  dispatch: DispatchReader,
  github: Pick<GitHub, "rest" | "graphql">,
  record: Pick<StepRecord, "report">,
  pull: { repo: string; number: number } | null,
  at: string
): Promise<string | null> {
  if (record.report !== null && record.report !== "") {
    try {
      const handoff = await dispatch.get<{ body: string }>(`/api/v2/handoffs/${record.report}`);
      const report: unknown = JSON.parse(handoff.body);
      const head = isObject(report) ? report.head : undefined;
      if (typeof head === "string" && COMMIT_ID_PATTERN.test(head)) return head;
    } catch {}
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
      if (seen >= 250) return await headFromCommitConnection(github, pull, moment);
      if (commits.length < 100) return head;
    }
  } catch {
    return null;
  }
}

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

export async function reasonOf(
  dispatch: DispatchReader,
  issue: string,
  record: { role: string },
  at: string
): Promise<string | null> {
  const route = `/api/v1/issues/${issue}`;
  const posts = [
    ...(await dispatch.get<Comment[]>(`${route}/comments`)),
    ...(await dispatch.get<MessageRead[]>(`${route}/messages`)).map(({ message }) => message),
  ];
  const moment = timeOf(at);
  const form =
    /^Legion moved this issue from (\S+) back to (\S+) at the ([a-z]+)'s request(?::\s*|,\s*)?([\s\S]*)$/;
  let found: { at: number; reason: string } | null = null;
  for (const post of posts) {
    const body = post.body ?? "";
    const match = form.exec(body.trim());
    if (match === null) continue;
    if (match[3] !== record.role) continue;
    const when = timeOf(post.created_at);
    if (when === null || moment === null) continue;
    if (when < moment - 120_000 || when > moment + 900_000) continue;
    const reason = (match[4] ?? "").split("\n\n<!--")[0]?.trim() ?? "";
    if (found === null || Math.abs(when - moment) < Math.abs(found.at - moment))
      found = { at: when, reason };
  }
  return found === null ? null : found.reason;
}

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

export interface PlantedLine extends ReturnLine {
  true: Pick<Reading, "own" | "confirmed">;
  note: string;
}

const PLANTED_FILE = path.join(import.meta.dir, "planted.jsonl");

function plantedLines(): PlantedLine[] {
  return parseJsonLines<PlantedLine>(readFileSync(PLANTED_FILE, "utf8"));
}

export function plantedForReaders(planted: PlantedLine[]): string {
  return planted
    .map((line) => {
      const { true: _answer, note: _note, ...rest } = line;
      return `${JSON.stringify(rest)}\n`;
    })
    .join("");
}

export function plantedFaults(planted: PlantedLine[], readings: Reading[]): string[] {
  const faults: string[] = [];
  for (const line of planted) {
    for (const reading of readings.filter((one) => one.return === line.id)) {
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

const USAGE = `usage:
  bun forward-count.ts collect --dispatch-url <url> --token-file <file> [--github-api-url <url>] \\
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
  const required = ["dispatch-url", "token-file", "projects", "from", "to", "out"];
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
  await collect({
    dispatchUrl: (given.get("dispatch-url") ?? "").replace(/\/+$/, ""),
    token: fileText(given.get("token-file") ?? "", "--token-file"),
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
  });
}

if (import.meta.main) {
  await main(process.argv.slice(2));
}
