import { mkdirSync, renameSync, statSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import { basename, dirname, join } from "node:path";
import {
  call, check, CleanupContradiction, CleanupReopened, durableJSON, equal, Failure, list, named,
  nonce, nonnegative, now, object, parseJSON, pause, positive, readJSON, readObject, record, records, require, Unknown, writeJSON,
  type Environment, type RecordObject,
} from "./codex-recovery-io.ts";

export const CASES = ["agent", "launcher", "container", "replacement"] as const;
export type RecoveryCase = (typeof CASES)[number];
export const PROTOCOL = "codex-recovery-v2";
export const THEOREM = "theorem codexRecovery (n : Nat) : 0 + n = n := by\n";
export const SCOPE = ["issue", "pod", "disk", "generation", "launch"] as const;
const STOPPED = ["done", "backlog"] as const;
const PENDING_STOP = ["triage", "icebox", "todo", "in_progress", "testing", "needs_review", "retro"] as const;
type Status = (typeof STOPPED | typeof PENDING_STOP)[number];
export type IssueScope = readonly [issue: string, project: string, repo: string];
export type NativeRead = (path: string, timeout?: number) => Promise<unknown>;

export interface NativeIssue extends RecordObject {
  key: string;
  status: Status;
  last_seq: number;
}

export interface NativeEvent extends RecordObject {
  seq: number;
  issue_key: string;
  type: string;
}

export interface CleanupHistory {
  events: NativeEvent[];
  statuses: Record<string, Status>;
  runner_reads: number;
  issue_read_revision: number;
  refusal?: { message: string; reopened: boolean; issue?: NativeIssue; after?: number; events?: NativeEvent[] };
}

export interface Runtime extends RecordObject {
  issue: string;
  pod: string;
  disk: string;
  disk_owner_pod: string;
  agent: string;
  launcher: string;
  container: string;
  run: string;
  turn: string;
  generation: number;
  launch: number;
}

interface Attempt extends RecordObject {
  id: string;
  task: string;
  task_key: string;
}

interface Gate {
  id: string;
  held_at: number;
  read_at: number;
}

interface Entry extends RecordObject {
  payload: RecordObject;
}

export interface Evidence {
  receipt: RecordObject;
  runtime: Runtime;
  attempt: Attempt;
  thread: string;
  attempts: Attempt[];
  entries: Entry[];
  events: NativeEvent[];
}

export type Acceptance = [sequence: number, run: string, receipt: string];

export const stopped = (value: unknown): value is (typeof STOPPED)[number] => STOPPED.some(status => status === value);
export const pendingStop = (value: unknown): value is (typeof PENDING_STOP)[number] => PENDING_STOP.some(status => status === value);
const validStatus = (value: unknown): value is Status => stopped(value) || pendingStop(value);
export const nativeIssue = (value: unknown): value is NativeIssue => object(value) && named(value.key) && positive(value.last_seq) && validStatus(value.status);
export const full = (pattern: RegExp, value: string) => pattern.exec(value)?.[0] === value;
export const escapeRegex = (value: string) => value.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
export const isFile = (path: string) => statSync(path, { throwIfNoEntry: false })?.isFile() === true;
export const supersets = <T>(larger: Set<T>, smaller: Set<T>) => [...smaller].every(value => larger.has(value));

export function sameScope(value: unknown, expected: Runtime): boolean {
  return object(value) && SCOPE.every(key => value[key] === expected[key]);
}

export function fileBytes(value: unknown, scope: Runtime, path: string): Buffer;
export function fileBytes(value: unknown, scope: Runtime, path: string, allowAbsence: true): Buffer | null;
export function fileBytes(value: unknown, scope: Runtime, path: string, allowAbsence = false): Buffer | null {
  const row = record(value, `missing file observation for ${path}`);
  require(sameScope(row, scope) && row.path === path, `file observation is not bound to the current launch and path for ${path}`);
  require(Object.hasOwn(row, "bytes_b64"), `missing file bytes observation for ${path}`);
  require(!Object.hasOwn(row, "present") || typeof row.present === "boolean", `invalid file presence observation for ${path}`);
  if (row.present === false) {
    require(allowAbsence && row.bytes_b64 === null, `inconsistent verified file absence for ${path}`);
    return null;
  }
  require(typeof row.bytes_b64 === "string", `missing file bytes for ${path}`);
  require(full(/(?:[A-Za-z0-9+/]{4})*(?:[A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=)?/, row.bytes_b64), `invalid file bytes for ${path}`);
  return Buffer.from(row.bytes_b64, "base64");
}

function hasTaskInstructions(output: string, filename: string): boolean {
  const header = /^### Task instructions[ \t]*\n/m.exec(output);
  if (!header) return false;
  return output.slice(header.index + header[0].length).split(/^### /m, 1)[0].includes(filename);
}

function commandReply(output: unknown): [code: string, session: string, body: string] {
  if (typeof output === "string") {
    const boundary = "\nOutput:\n";
    const split = output.indexOf(boundary);
    if (split >= 0) {
      const header = output.slice(0, split);
      const matches = [...header.matchAll(/^Process (?:exited with code (-?[0-9]+)|running with session ID ([0-9]+))$/gm)];
      if (matches.length === 1) return [matches[0][1] ?? "", matches[0][2] ?? "", output.slice(split + boundary.length)];
    }
  }
  return ["", "", ""];
}

function commandWords(command: string): string[] {
  const words: string[] = [];
  let quote: "'" | '"' | undefined;
  let word = "";
  let started = false;
  for (let index = 0; index < command.length; index++) {
    const char = command[index];
    if (!quote && " \t\r\n".includes(char)) {
      if (started) words.push(word);
      word = "";
      started = false;
      continue;
    }
    started = true;
    if (char === quote) quote = undefined;
    else if (!quote && (char === "'" || char === '"')) quote = char;
    else if (char === "\\" && quote !== "'") {
      const next = command[++index];
      if (next === undefined) throw new Error("unfinished command escape");
      if (quote === '"' && next !== '"' && next !== "\\") word += "\\";
      word += next;
    } else word += char;
  }
  if (quote) throw new Error("unfinished command quote");
  if (started) words.push(word);
  return words;
}

export function readTaskInTurn(entries: Entry[], turn: string, filename: string): boolean {
  const execCalls = new Map<string, boolean>();
  const pollCalls = new Map<string, [string, string[]]>();
  const sessions = new Map<string, string[]>();
  for (const { type, payload: item } of entries) {
    if (type === "event_msg" && item.turn_id === turn && ["task_complete", "turn_aborted"].includes(String(item.type))) break;
    if (type !== "response_item" || !object(item.internal_chat_message_metadata_passthrough) || item.internal_chat_message_metadata_passthrough.turn_id !== turn) continue;
    const id = item.call_id;
    if (!named(id)) continue;
    if (item.type === "function_call" && (item.name === "exec_command" || item.name === "write_stdin")) {
      if (item.namespace != null && item.namespace !== "" && item.namespace !== "functions") continue;
      if (item.name === "exec_command") execCalls.set(id, false);
      try {
        if (typeof item.arguments !== "string") continue;
        const args = parseJSON(item.arguments);
        if (!object(args)) continue;
        if (item.name === "write_stdin") {
          if (positive(args.session_id) && args.chars === "") {
            const session = String(args.session_id);
            const bodies = sessions.get(session);
            if (bodies) pollCalls.set(id, [session, bodies]);
          }
          continue;
        }
        if (!named(args.cmd)) continue;
        const words = commandWords(args.cmd);
        execCalls.set(id, words.length === 2 && basename(words[0]) === "dispatch" && words[1] === "start-task");
      } catch {
        continue;
      }
    }
    if (item.type !== "function_call_output") continue;
    const taskCall = execCalls.get(id);
    execCalls.delete(id);
    const [code, session, body] = commandReply(item.output);
    if (taskCall !== undefined) {
      if (session) {
        sessions.delete(session);
        if (taskCall) sessions.set(session, [body]);
      }
      if (taskCall && code === "0" && hasTaskInstructions(body, filename)) return true;
      continue;
    }
    const poll = pollCalls.get(id);
    pollCalls.delete(id);
    if (!poll) continue;
    const [running, bodies] = poll;
    if (sessions.get(running) !== bodies) continue;
    if (session === running) bodies.push(body);
    else if (code) {
      sessions.delete(running);
      bodies.push(body);
      if (code === "0" && hasTaskInstructions(bodies.join(""), filename)) return true;
    }
  }
  return false;
}

export function verifyEventPage(page: unknown, issue: string, phase: string, after: number): asserts page is NativeEvent[] {
  require(list(page) && page.every((event, index) => object(event) && event.seq === after + index + 1 && event.issue_key === issue && named(event.type)),
    `incomplete or wrong-issue ${phase} event history`);
}

function extendHistory(history: NativeEvent[], page: NativeEvent[], after: number, phase: string): NativeEvent[] {
  const overlap = Math.min(page.length, history.length - after);
  if (overlap < 0 || !equal(history.slice(after, after + overlap), page.slice(0, overlap)))
    throw new CleanupContradiction(`${phase} event history changed the observed prefix`);
  return overlap < page.length ? [...history, ...page.slice(overlap)] : history;
}

export function eventStatusChange(event: NativeEvent, phase: string): Status | undefined {
  const { type, payload } = event;
  const explicit = (type === "issue.created" || type === "issue.updated") && object(payload)
    && ((type === "issue.created" && Object.hasOwn(payload, "status")) || (list(payload.changed) && payload.changed.includes("status")));
  if (type !== "issue.closed" && !explicit) return undefined;
  require(object(payload) && validStatus(payload.status), `missing native status in ${phase} event history for ${event.issue_key}`);
  return payload.status;
}

export function newestCleanupRevision(history: CleanupHistory): number {
  return Math.max(history.events.length, ...Object.keys(history.statuses).map(Number));
}

export function cleanupHistory(work: string): CleanupHistory {
  const path = join(work, "cleanup-history.json");
  if (!isFile(path)) return { events: [], statuses: {}, runner_reads: 0, issue_read_revision: 0 };
  const history = readObject(path);
  const { events, statuses, runner_reads, issue_read_revision, refusal } = history;
  require(list(events) && events.every((event, i): event is NativeEvent => object(event) && event.seq === i + 1 && named(event.issue_key) && named(event.type))
    && object(statuses) && nonnegative(runner_reads) && (issue_read_revision === undefined || nonnegative(issue_read_revision)),
    "invalid cleanup history observation");
  const checked: Record<string, Status> = {};
  for (const [key, status] of Object.entries(statuses)) {
    require(full(/[1-9][0-9]*/, key) && positive(Number(key)) && validStatus(status), "invalid cleanup history observation");
    checked[key] = status;
  }
  const output: CleanupHistory = { events, statuses: checked, runner_reads, issue_read_revision: issue_read_revision ?? Math.max(0, ...Object.keys(checked).map(Number)) };
  if (refusal !== undefined) {
    require(object(refusal) && named(refusal.message) && typeof refusal.reopened === "boolean", "invalid cleanup history refusal");
    output.refusal = { message: refusal.message, reopened: refusal.reopened };
  }
  return output;
}

interface HistoryUpdate {
  issue?: NativeIssue;
  page?: NativeEvent[];
  after?: number;
  allowStale?: boolean;
  runnerReads?: number;
  phase?: string;
  fromWorkflow?: boolean;
}

export function rememberCleanupHistory(work: string, update: HistoryUpdate = {}): CleanupHistory {
  const { issue, page, after = 0, allowStale, runnerReads, phase = "cleanup", fromWorkflow } = update;
  const history = cleanupHistory(work);
  const refuse = (refusal: NonNullable<CleanupHistory["refusal"]>): never => {
    const ErrorClass = refusal.reopened ? CleanupReopened : CleanupContradiction;
    throw new ErrorClass(refusal.message);
  };
  if (history.refusal) refuse(history.refusal);
  const newest = newestCleanupRevision(history);
  let changed = false;
  let stale = false;
  let refusal: CleanupHistory["refusal"];
  if (issue) {
    const { last_seq: sequence, status } = issue;
    stale = sequence < newest;
    const known = history.statuses[sequence];
    if (known !== undefined && known !== status) {
      refusal = { message: `native issue status changed at the same revision during ${phase}`, reopened: false, issue };
    } else if (known === undefined) {
      history.statuses[sequence] = status;
      changed = true;
      const firstStop = Math.min(...Object.entries(history.statuses).filter(([, value]) => stopped(value)).map(([key]) => Number(key)));
      if (Object.entries(history.statuses).some(([key, value]) => Number(key) > firstStop && pendingStop(value)))
        refusal = { message: `owned issue ${issue.key} reopened after its confirmed stop`, reopened: true, issue };
    }
    if (!fromWorkflow && sequence > history.issue_read_revision) {
      history.issue_read_revision = sequence;
      changed = true;
    }
  }
  if (page) {
    try {
      const events = extendHistory(history.events, page, after, phase);
      changed ||= events.length > history.events.length;
      history.events = events;
    } catch (error) {
      if (!(error instanceof CleanupContradiction)) throw error;
      refusal = { message: error.message, reopened: false, after, events: page };
    }
  }
  if (runnerReads !== undefined) {
    history.runner_reads = runnerReads;
    changed = true;
  }
  if (refusal) history.refusal = refusal;
  if (changed || refusal) {
    const path = join(work, "cleanup-history.json");
    const pending = join(work, `cleanup-history.${nonce()}.tmp`);
    durableJSON(pending, history);
    renameSync(pending, path);
  }
  if (refusal) refuse(refusal);
  require(!stale || allowStale, "cleanup retry read an older native issue sequence");
  return history;
}

export function rememberWorkflowStatus(work: string, value: unknown, scope: IssueScope, phase: string, runnerReads?: number): CleanupHistory {
  const [issue, project, repo] = scope;
  require(object(value) && value.issue === issue && value.project === project && value.repository === repo, `wrong issue in ${phase} workflow observation`);
  const { revision, status } = value;
  require(positive(revision) && validStatus(status), `missing ${phase} native workflow status or revision`);
  return rememberCleanupHistory(work, { issue: { key: issue, last_seq: revision, status }, allowStale: true, runnerReads, phase, fromWorkflow: true });
}

function knownAttempts(value: unknown, phase: string): Attempt[] {
  require(list(value) && value.every((attempt): attempt is Attempt => object(attempt) && named(attempt.id) && named(attempt.task) && named(attempt.task_key)),
    `missing or unidentified ${phase} workflow attempts`);
  return value;
}

function recoveryAttempts(workflow: unknown, scope: IssueScope, phase: string): Attempt[] {
  const [issue, project, repo] = scope;
  require(object(workflow) && workflow.issue === issue && workflow.project === project && workflow.repository === repo, `wrong issue in ${phase} workflow observation`);
  const attempts = knownAttempts(workflow.attempts, phase);
  require(new Set(attempts.map(attempt => attempt.id)).size === attempts.length, `duplicate ${phase} workflow run identities`);
  const selected = records(workflow.tasks).filter(slot => slot.id === "recover" && !slot.archive);
  require(selected.length === 1 && named(selected[0].key), `missing or ambiguous ${phase} recovery task slot`);
  const slots = new Set([selected[0].key, ...attempts.filter(attempt => attempt.task === "recover").map(attempt => attempt.task_key)]);
  const matching = attempts.filter(attempt => slots.has(attempt.task_key));
  require(matching.length > 0, `missing ${phase} recovery task attempts`);
  return matching;
}

function attributeAcceptances(workflow: RecordObject, events: NativeEvent[], phase: string): void {
  const ids = new Set(knownAttempts(workflow.attempts, phase).map(attempt => attempt.id));
  require(events.every(({ type, payload }) => type !== "workflow.report.accepted" || (object(payload) && named(payload.run) && ids.has(payload.run))),
    `unattributed report acceptance in ${phase} event history`);
}

export function captureEvidence(work: string, snapshot: string, session: string, scope: IssueScope, title: string, release: string, caseName: RecoveryCase, phase: string, filename: string): Evidence {
  const [issue, project, repo] = scope;
  const index = readObject(join(snapshot, "index.json"));
  const captured = (path: string) => list(index.files) && index.files.includes(path) && object(index.errors) && !Object.hasOwn(index.errors, path);
  require(captured("issue.json"), `missing ${phase} capture of issue.json`);
  const issueRecord = readObject(join(snapshot, "issue.json"));
  require(index.issue === issue && issueRecord.key === issue && issueRecord.title === title && issueRecord.project === project && issueRecord.repo === repo,
    `wrong issue in ${phase} staging capture`);
  require(nativeIssue(issueRecord), `missing ${phase} native issue status or revision`);
  rememberCleanupHistory(work, { issue: issueRecord, allowStale: true, phase });
  require(captured("events.json"), `missing ${phase} capture of events.json`);
  const events = readJSON(join(snapshot, "events.json"));
  verifyEventPage(events, issue, phase, 0);
  const history = rememberCleanupHistory(work, { page: events, phase });
  require(events.length >= Math.max(history.events.length, history.issue_read_revision), `incomplete or wrong-issue ${phase} event history`);
  for (const path of ["steps.json", "controller-receipts.json"])
    require(captured(path), `missing ${phase} capture of ${path}`);
  const receipt = readObject(join(snapshot, "controller-receipts.json"));
  require(receipt.protocol === PROTOCOL && receipt.issue === issue && receipt.release === release && receipt.case === caseName && receipt.phase === phase,
    `wrong issue, release or phase in ${phase} controller observation`);
  if (object(receipt.workflow) && (Object.hasOwn(receipt.workflow, "status") || Object.hasOwn(receipt.workflow, "revision")))
    rememberWorkflowStatus(work, receipt.workflow, scope, phase);
  const attempts = recoveryAttempts(receipt.workflow, scope, phase);
  attributeAcceptances(record(receipt.workflow), events, phase);
  const transcriptPath = `sessions/${session}.json`;
  require(captured(transcriptPath), `missing ${phase} capture of ${transcriptPath}`);
  const runtime = receipt.runtime;
  require(validRuntime(runtime, issue), `missing ${phase} Codex runtime observation`);
  require(runtime.disk_owner_pod === runtime.pod, `${phase} disk is not bound to its owning Pod UID`);
  const matching = attempts.filter(attempt => attempt.id === runtime.run);
  require(matching.length === 1 && list(matching[0].launches) && matching[0].launches.length > 0, `missing ${phase} recovery launch`);
  const attempt = matching[0];
  const launches = records(attempt.launches);
  const launch = launches[launches.length - 1];
  const finished = phase === "completed" || phase === "later";
  check(launch.number === runtime.launch && launch.session === session && (finished || (attempt.current === true && launch.retired === false)),
    `stale launch in ${phase} runtime observation`);
  const { entries } = readObject(join(snapshot, transcriptPath));
  require(list(entries) && entries.every((entry): entry is Entry => object(entry) && object(entry.payload))
    && entries.length > 0 && entries[0].type === "session_meta" && named(entries[0].payload.id), `missing ${phase} native Codex conversation`);
  const thread = entries[0].payload.id;
  const turn = runtime.turn;
  const starts = entries.flatMap((entry, i) => entry.type === "event_msg" && entry.payload.turn_id === turn && entry.payload.type === "task_started" ? [i] : []);
  require(starts.length === 1, `missing ${phase} native Codex turn for the current launch`);
  const tail = entries.slice(starts[0] + 1);
  if (phase === "before") require(readTaskInTurn(tail, turn, filename), "missing original Dispatch task reply in the native Codex turn");
  if (finished) {
    const ends = tail.filter(({ type, payload }) => type === "event_msg" && payload.turn_id === turn && (payload.type === "task_complete" || payload.type === "turn_aborted"));
    check(ends.length === 1 && ends[0].payload.type === "task_complete" && ends[0].payload.error == null,
      `${phase} native Codex turn has no single successful end`);
  }
  return { receipt, runtime, attempt, thread, attempts, entries, events };
}

function validRuntime(value: unknown, issue: string): value is Runtime {
  return object(value) && value.issue === issue && value.program === "codex"
    && ["pod", "disk", "disk_owner_pod", "agent", "launcher", "container", "run", "turn"].every(key => named(value[key]))
    && positive(value.generation) && positive(value.launch);
}

export function checkHistory(earlier: Entry[], later: Entry[], phase: string): void {
  check(equal(later.slice(0, earlier.length), earlier), `conversation history changed at ${phase}`);
}

export function gateHold(receipt: RecordObject, runtime: Runtime, before?: Gate): Gate {
  const problem = "missing edit gate observation for the current launch";
  const gate = record(receipt.gate, problem);
  require(sameScope(gate, runtime) && named(gate.id) && positive(gate.held_at) && positive(gate.read_at), problem);
  check(gate.state === "held" && gate.writes_since_checkpoint === 0 && gate.held_at <= gate.read_at, "first file read was not protected from editing");
  if (before) {
    require(positive(gate.writer_at), "missing first resumed writer observation");
    check(gate.id === before.id && gate.held_at === before.held_at && before.read_at < gate.writer_at && gate.writer_at <= gate.read_at,
      "first file read was not protected by the original hold before the resumed writer");
  }
  return { id: gate.id, held_at: gate.held_at, read_at: gate.read_at };
}

const OUTCOME = { agent: "agent-exit", launcher: "launcher-exit", container: "container-restart", replacement: "planned-round-replaced" };

export function verifyInterruption(caseName: RecoveryCase, action: string, receipt: RecordObject, previous: Runtime, current: Runtime): void {
  const problem = "missing interruption evidence bound to both observed incarnations";
  const observation = record(receipt.interruption, problem);
  const component = caseName === "replacement" ? "pod" : caseName;
  require(named(observation.native) && named(observation.outcome) && observation.id === action && sameScope(observation.old, previous)
    && sameScope(observation.new, current) && observation.target === previous[component], problem);
  check(observation.outcome === OUTCOME[caseName], `${caseName} interruption cause did not match the scoped action`);
  if (caseName === "replacement") {
    require(named(observation.operation), "missing native completed Pod replacement operation");
    require(typeof observation.external_disruption === "boolean", "missing old Pod disruption observation");
    check(!observation.external_disruption, "old Pod was disrupted outside the planned replacement");
  }
  if (caseName === "agent") check(current.launcher === previous.launcher && current.container === previous.container,
    "agent interruption also restarted the launcher or container");
}

export function resumedFiles(receipt: RecordObject, current: Runtime, filename: string, original: Buffer, replacement: boolean, work: string) {
  type Key = "file" | "scratch";
  const paths: [Key, string, Buffer | null][] = [["file", filename, original]];
  if (replacement) paths.push(["scratch", `${filename}.unpushed`, null]);
  const observed: Partial<Record<Key, Buffer | null>> = {};
  const states: Partial<Record<Key, { path: string; state: string; reason?: string }>> = {};
  for (const [key, path, expected] of paths) {
    try {
      const data = fileBytes(receipt[key], current, path, true);
      observed[key] = data;
      const state = data === null ? "lost" : expected === null ? "present" : data.equals(expected) ? "unchanged" : "changed";
      states[key] = { path, state };
      if (state === "lost") console.error(`observed lost ${key === "file" ? "unfinished file" : "unpushed scratch"}: ${path}`);
      if (state === "changed") console.error(`observed changed ${key}: ${path}`);
    } catch (error) {
      if (!(error instanceof Unknown)) throw error;
      states[key] = { path, state: "unavailable", reason: error.message };
      console.error(`unavailable resumed ${key}: ${path}`);
    }
  }
  writeJSON(join(work, "resumed-files.json"), states, 2, true);
  return { observed, states };
}

export function acceptedEvents(events: NativeEvent[], runs: Set<string>): Acceptance[] {
  const accepted: Acceptance[] = [];
  for (const { seq, type, payload } of events) {
    if (type !== "workflow.report.accepted") continue;
    require(object(payload) && named(payload.run) && named(payload.receipt), "missing acceptance event identity");
    if (runs.has(payload.run)) accepted.push([seq, payload.run, payload.receipt]);
  }
  return accepted;
}

export function reportFor(evidence: Evidence, resumed: Evidence, session: string, runs: Set<string>, phase: string): Acceptance {
  const { runtime, attempt, thread, attempts, entries, events } = evidence;
  check([...SCOPE, "run", "turn"].every(key => runtime[key] === resumed.runtime[key]) && thread === resumed.thread && attempt.task === resumed.attempt.task,
    `${phase} observation is from another task, conversation or launch`);
  checkHistory(resumed.entries, entries, phase);
  const observedRuns = new Set(attempts.map(row => row.id));
  require(supersets(observedRuns, runs), `incomplete ${phase} recovery run history`);
  const accepted = acceptedEvents(events, observedRuns);
  check(accepted.length <= 1, `duplicate completion at ${phase}`);
  require(accepted.length === 1, `missing ${phase} completion event`);
  const report = record(attempt.report, `missing ${phase} native report receipt`);
  const [, run, id] = accepted[0];
  check(run === runtime.run && report.id === id && report.issue === runtime.issue && report.run === run && report.launch === runtime.launch && report.session === session,
    `stale launch in ${phase} completion`);
  check((report.status === "accepted" || report.status === "applied") && report.verdict === "pass" && attempt.decision === "pass", `${phase} completion did not succeed`);
  return accepted[0];
}

export function recordEventStatuses(page: NativeEvent[], statuses: (Status | undefined)[], issue: string, phase: string, firstStop?: (event: NativeEvent) => void): void {
  let status = statuses.at(-1);
  for (const event of page) {
    if (event.type === "issue.reopened") throw new CleanupReopened(`owned issue ${issue} reopened after its confirmed stop`);
    const change = eventStatusChange(event, phase);
    if (change !== undefined) {
      if (stopped(status) && !stopped(change)) throw new CleanupReopened(`owned issue ${issue} reopened after its confirmed stop`);
      if (!stopped(status) && stopped(change)) firstStop?.(event);
      status = change;
    }
    statuses.push(status);
  }
}

export function verifyObservedStatuses(statuses: (Status | undefined)[], observed: CleanupHistory["statuses"], issue: string, problem: string): void {
  const firstStop = statuses.findIndex(stopped) + 1;
  for (const [revision, reported] of Object.entries(observed)) {
    const sequence = Number(revision);
    if (sequence > statuses.length) continue;
    const status = statuses[sequence - 1];
    if (stopped(reported)) require(status !== undefined, `missing native stop event for ${issue}`);
    if (status === undefined || status === reported) continue;
    if (pendingStop(reported) && firstStop > 0 && firstStop < sequence) throw new CleanupReopened(`owned issue ${issue} reopened after its confirmed stop`);
    throw new CleanupContradiction(problem);
  }
}

function runIdentities(workflow: RecordObject) {
  return new Map(knownAttempts(workflow.attempts, "stopped").map(row => [row.id, [row.task, row.task_key]]));
}

function closedRecoveryWorkflow(workflow: RecordObject, scope: IssueScope, authorization: Pick<NativeIssue, "last_seq" | "status">, accepted: Acceptance): Attempt[] | undefined {
  const attempts = recoveryAttempts(workflow, scope, "stopped");
  const { status, revision } = workflow;
  require(positive(revision), "missing stopped native workflow status or revision");
  const receipts = attempts.flatMap(attempt => object(attempt.report) && (attempt.report.status === "accepted" || attempt.report.status === "applied")
    ? [[attempt.id, attempt.report.id]] : []);
  check(receipts.length <= 1, "duplicate completion at stopped");
  require(equal(receipts, revision >= accepted[0] ? [[accepted[1], accepted[2]]] : []), `stopped workflow contradicts the verified completion at revision ${revision}`);
  if (revision < authorization.last_seq) return undefined;
  if (revision === authorization.last_seq) require(status === authorization.status, "final census workflow contradicts its cleanup authorization");
  if (!stopped(status)) throw new CleanupReopened(`owned issue ${scope[0]} reopened after its confirmed stop`);
  require(attempts.every(attempt => records(attempt.launches).every(launch => object(launch.placement) && Object.keys(launch.placement).length > 0)),
    "stopped recovery attempt has a launch without native task placement");
  const keys = new Set(attempts.map(attempt => attempt.task_key));
  const slots = new Map(records(workflow.tasks).filter(slot => named(slot.key) && keys.has(slot.key)).map(slot => [slot.key, slot]));
  return keys.size === slots.size && [...slots.values()].every(slot => slot.cancelled === true || named(slot.closed_at)) ? attempts : undefined;
}

export async function censusAfterStop(read: NativeRead, work: string, scope: IssueScope, captures: Evidence[], accepted: Acceptance, authorization: Pick<NativeIssue, "last_seq" | "status">, history: CleanupHistory, settle: number): Promise<number> {
  const [issue] = scope;
  const workflowPath = `/api/v2/issues/${issue}/workflow`;
  const evidenceDir = join(work, "stopped");
  mkdirSync(evidenceDir, { mode: 0o700 });
  const deadline = now() + settle;
  const observed = extendHistory(captures[captures.length - 1].events, history.events, 0, "stopped");
  rememberCleanupHistory(work, { page: observed, phase: "stopped" });
  async function readWorkflow(label: string) {
    const workflow = record(await read(workflowPath), "wrong issue in stopped workflow observation");
    const saved = rememberWorkflowStatus(work, workflow, scope, "stopped");
    writeJSON(join(evidenceDir, `workflow-${label}.json`), workflow);
    const attempts = closedRecoveryWorkflow(workflow, scope, authorization, accepted);
    const { revision } = workflow;
    require(positive(revision), "missing stopped native workflow status or revision");
    return { workflow, revision, attempts, saved };
  }
  while (true) {
    const first = await readWorkflow("before");
    let reason = "recovery task slots are still open after issue stop";
    if (first.revision < authorization.last_seq) reason = "final census read an older workflow revision than its cleanup authorization";
    else if (first.attempts) {
      const events: NativeEvent[] = [];
      const statuses: (Status | undefined)[] = [];
      try {
        while (events.length < first.revision) {
          const page = await read(`/api/v1/issues/${issue}/events?after=${events.length}&limit=200`);
          verifyEventPage(page, issue, "stopped", events.length);
          rememberCleanupHistory(work, { page, after: events.length, phase: "stopped" });
          events.push(...page);
          recordEventStatuses(page, statuses, issue, "stopped");
          if (authorization.last_seq <= statuses.length)
            require(statuses[authorization.last_seq - 1] === authorization.status, "final census history contradicts its cleanup authorization");
          if (page.length < 200) break;
        }
      } finally {
        writeJSON(join(evidenceDir, "events.json"), events);
      }
      const second = await readWorkflow("after");
      verifyObservedStatuses(statuses, second.saved.statuses, issue, "final census workflow contradicts its stop history");
      const newest = newestCleanupRevision(second.saved);
      if (second.attempts && events.length === first.revision && first.revision === second.revision && second.revision === newest) {
        const identities = runIdentities(second.workflow);
        require(equal(runIdentities(first.workflow), identities), "stopped workflow identity changed during census");
        attributeAcceptances(second.workflow, events, "stopped");
        require(captures.every(capture => [...runIdentities(record(capture.receipt.workflow))].every(([run, identity]) => equal(identities.get(run), identity))),
          "incomplete or inconsistent stopped workflow run history");
        const reports = acceptedEvents(events, new Set(second.attempts.map(attempt => attempt.id)));
        check(reports.length <= 1, "duplicate completion at stopped");
        require(reports.length === 1, "missing stopped completion event");
        check(equal(reports[0], accepted), "stopped completion differs from the verified report");
        return events[events.length - 1].seq;
      }
      reason = Math.min(first.revision, second.revision) < newest ? "final census did not confirm the newest observed issue revision"
        : "stopped workflow and dense event history did not reach one stable revision";
    }
    const remaining = deadline - now();
    require(remaining > 0, reason);
    await pause(Math.min(remaining, 1));
  }
}

export async function compileLean(lean: string, path: string, operation: string, log: string, nonzero?: typeof Unknown): Promise<void> {
  const env: Environment = {};
  for (const key of ["PATH", "ELAN_HOME", "ELAN_TOOLCHAIN"]) if (process.env[key] !== undefined) env[key] = process.env[key];
  env.ELAN_HOME ??= join(homedir(), ".elan");
  env.HOME = dirname(path);
  await call([lean, "-DwarningAsError=true", path], operation, 30, { env, log, nonzero });
}

export async function verifyLean(lean: string, work: string, filename: string, before: Buffer, proof: Buffer): Promise<void> {
  const expected = before.subarray(0, before.length - Buffer.byteLength("  sorry\n"));
  check(proof.subarray(0, expected.length).equals(expected)
    && ["  simp\n", "  exact Nat.zero_add n\n"].some(tactic => proof.subarray(expected.length).equals(Buffer.from(tactic))),
    "the finished Lean file changed the checkpoint or theorem or contains an unfinished proof");
  const path = join(work, filename);
  writeFileSync(path, proof, { mode: 0o600 });
  await compileLean(lean, path, "Lean proof verification", join(work, "lean.log"), Failure);
}
