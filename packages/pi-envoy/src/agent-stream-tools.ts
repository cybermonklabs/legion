import { readFile } from "node:fs/promises";
import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamHistoryPage,
  type AgentStreamSubagent,
  type AgentStreamSubagentCall,
  type AgentStreamSubagentState,
  type AgentStreamToolStatus,
  agentStreamFirstLine,
  agentStreamSubagentEnded,
  capAgentStreamLine,
  capAgentStreamText,
} from "@legion/contracts";
import type {
  AgentStreamHostCall,
  AgentStreamHostImage,
  AgentStreamToolCallFields,
  AgentStreamToolDescriber,
  AgentStreamToolResultFields,
} from "@legion/pi-shared/agent-stream";
import { AgentWork, type AgentWorkEnd } from "@legion/pi-shared/agent-work";
import { branchCalls, jobRecord, jobStateIn, type NamedJob, namedJob } from "./omp-jobs";
import { childSessionFile, SessionFileCalls, sessionBranch } from "./omp-session-file";
import {
  callView,
  EMPTY_PLAN,
  fields,
  ompToolKind,
  type PlanSnapshot,
  planSnapshot,
  resultView,
  text,
  todoPlan,
} from "./omp-tool-kinds";
import { transcriptHistoryStart, transcriptMessages } from "./transcript-messages";

/** Oh My Pi's prefix for an image its session file keeps in its blob store, not inline. */
const BLOB_REFERENCE = "blob:";

/** The journal entry Oh My Pi appends as each call starts (`TOOL_EXECUTION_START_CUSTOM_TYPE`). */
const TOOL_EXECUTION_START = "tool_execution_start";

function isTime(value: unknown): value is number {
  return typeof value === "number" && Number.isFinite(value);
}

function isCount(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

/** The run time a record gives a child: Oh My Pi writes 0 for one that has not run yet. */
function runTime(value: unknown): number | undefined {
  return isCount(value) && value > 0 ? value : undefined;
}

/** When the journal wrote the entry `raw`, by its own stamp. */
function entryTime(raw: unknown): number | undefined {
  const at = Date.parse(String(fields(raw)?.timestamp));
  return Number.isFinite(at) ? at : undefined;
}

/** The key an image's cursor names its message by: a tool result by its call, any other message
 *  by its role and time. */
function imageOwner(message: Record<string, unknown>): string | undefined {
  if (message.role === "toolResult") {
    const toolCallId = text(message.toolCallId);
    return toolCallId === undefined ? undefined : `r:${toolCallId}`;
  }
  return typeof message.role === "string" && isTime(message.timestamp)
    ? `m:${message.role}:${message.timestamp}`
    : undefined;
}

/** The inline base64 bytes of an image part, and its type. */
function inlineImage(
  raw: unknown
): { readonly data: string; readonly mimeType: string } | undefined {
  const part = fields(raw);
  if (part?.type !== "image") return undefined;
  const data = text(part.data);
  const mimeType = text(part.mimeType);
  return data === undefined || mimeType === undefined || data.startsWith(BLOB_REFERENCE)
    ? undefined
    : { data, mimeType };
}

const PROGRESS_STATES: Readonly<Record<string, AgentStreamSubagentState>> = {
  aborted: "failed",
  completed: "completed",
  failed: "failed",
  pending: "pending",
  running: "running",
};

/** What a child does now, in one line: the call it runs, else its newest words, else its last
 *  call. Oh My Pi lists both its recent output and its recent calls newest first. */
function activityOf(progress: Record<string, unknown>): string | undefined {
  const output = Array.isArray(progress.recentOutput) ? text(progress.recentOutput[0]) : undefined;
  const last = fields(Array.isArray(progress.recentTools) ? progress.recentTools[0] : undefined);
  const said =
    text(progress.currentToolIntent) ??
    text(progress.currentTool) ??
    output ??
    text(last?.intent) ??
    text(last?.tool);
  return said === undefined
    ? undefined
    : capAgentStreamText(agentStreamFirstLine(said), AGENT_STREAM_TOOL_LIMITS.activityChars);
}

/** A child's last calls, oldest first, from Oh My Pi's newest-first list of its finished calls,
 *  which keeps only whether each failed (`recentTools`): what a child's card shows until the
 *  child's own session file is read (`SessionFileCalls`). */
function recentCallsOf(recentTools: unknown): AgentStreamSubagentCall[] | undefined {
  if (!Array.isArray(recentTools)) return undefined;
  return recentTools
    .slice(0, AGENT_STREAM_TOOL_LIMITS.recentCalls)
    .flatMap((raw): AgentStreamSubagentCall[] => {
      const call = fields(raw);
      const toolName = text(call?.tool);
      if (call === undefined || toolName === undefined) return [];
      const intent = text(call.intent);
      return [
        {
          kind: ompToolKind(toolName),
          status: call.isError === true ? "failed" : "completed",
          toolName: capAgentStreamLine(toolName),
          ...(intent && { title: capAgentStreamLine(agentStreamFirstLine(intent)) }),
        },
      ];
    })
    .reverse();
}

/** What a list of finished calls holds of the calls Oh My Pi reports in `recentTools`, as a key
 *  that changes when one more finishes. */
function recentKey(recentTools: unknown): string | undefined {
  if (!Array.isArray(recentTools)) return undefined;
  return JSON.stringify(recentTools.map((raw) => [fields(raw)?.tool, fields(raw)?.endMs]));
}

interface CallRecord {
  startedAt?: number;
  endedAt?: number;
  intent?: string;
  ended?: "completed" | "failed";
}

/** What the session keeps of a child beyond the state of its work, which is `AgentWork`'s. */
interface Child {
  readonly title: string;
  readonly agent: string | undefined;
  /** When its call started, else when the first record of it was written: a record that says it
   *  runs dates its run from here, so such a record is older news than any end. */
  readonly since: number | undefined;
  /** What the newest record of the end it has says: its output, or what failed. */
  outcome?: string;
  durationMs?: number;
  toolCount?: number;
  activity?: string;
  recentCalls?: readonly AgentStreamSubagentCall[];
  transcript?: string;
  /** `recentKey` of the newest progress, and whether the child had ended, at the last read of its
   *  own file. */
  readKey?: string;
  /** `recentKey` of its newest progress. */
  progressKey?: string;
  /** Whether its last calls come from its own file, which progress then no longer replaces. */
  callsFromFile?: boolean;
  /** Its own file, read on from where its last read ended. */
  file?: SessionFileCalls;
  reading?: boolean;
  readAgain?: boolean;
}

/** A job as the host's own snapshot lists it (`getAsyncJobSnapshot`'s running and recent jobs). */
export interface OmpJob {
  readonly id: string;
  readonly agentId?: string;
  readonly status: string;
  readonly endTime?: number;
}

/** What a session's adapter needs of its host to mint and answer cursors. */
export interface OmpAgentStreamHost {
  /** `AgentStreamPublisher.mintCursor` of the session's publisher. */
  readonly mint: (body: string) => string | undefined;
  /** The session's own file, beside which Oh My Pi keeps each subagent's; undefined where the
   *  session keeps none. */
  readonly sessionFile: () => string | undefined;
  /** The records changed outside any host event: a child's own file was read. */
  readonly changed: () => void;
}

/** What answering a cursor reads, at the moment a viewer asks. */
export interface OmpCursorSource {
  /** The session's active branch, or undefined once its host serves another session. */
  readonly branch: () => readonly unknown[] | undefined;
  /** `AgentStreamPublisher.adapterPage` of the session's publisher. */
  readonly page: (
    messages: readonly unknown[],
    earlier: (start: number) => string | undefined
  ) => AgentStreamHistoryPage;
}

/** The older part of a restored branch whose call starts are read only when a page needs one. */
interface UnreadStarts {
  readonly branch: readonly unknown[];
  /** Entries before this index are not read yet. */
  end: number;
  /** A message stamped before this time may be among them. */
  readonly before: number;
}

/**
 * What one Oh My Pi session's records say of its tool calls beyond their names and text, for its
 * publisher: each call's kind, title, status, times and views (`describer`), its to-do list
 * (`plan`), the subagents it started (`subagents`), the results whose status a later record moved
 * (`takeRedraws`), and the answers to the cursors and images those carry (`answer`, `image`).
 * Everything is read from Oh My Pi's own structured records: the calls' arguments and `intent`,
 * the live `tool_execution_*` events, the journal's `tool_execution_start` entries, each result's
 * `details`, the `async-result` messages and `wait` results, and each child's session file. Of
 * the work a call starts, each subagent and background job, the records give only the lifecycle
 * events, and `AgentWork` alone derives its state: each child's, and the status of each call
 * that started any.
 */
export class OmpAgentStreamTools {
  readonly #host: OmpAgentStreamHost;
  readonly #calls = new Map<string, CallRecord>();
  #unread: UnreadStarts | undefined;
  #plan: PlanSnapshot = EMPTY_PLAN;
  /** The calls whose status the work they started moved since the last `takeRedraws`. */
  readonly #moved = new Set<string>();
  readonly #work = new AgentWork<Child>({
    callsMoved: (toolCallIds) => {
      for (const toolCallId of toolCallIds) this.#moved.add(toolCallId);
    },
  });
  /** The child whose own rows a page is being built of, so its images name its file, and the
   *  status its own file gives each of its calls. */
  #scope:
    | { readonly child: string; readonly statuses: ReadonlyMap<string, AgentStreamToolStatus> }
    | undefined;

  constructor(host: OmpAgentStreamHost) {
    this.#host = host;
  }

  readonly describer: AgentStreamToolDescriber = {
    call: (call, message, streaming) => this.#describeCall(call, message, streaming),
    // `content` is what the publisher read of the message for its parts: read again, a cold
    // entry's body would come back from Oh My Pi's store a second time.
    images: (message, content) => {
      const found = fields(message);
      return found === undefined ? undefined : this.#images(found, content);
    },
    result: (message, content) => this.#describeResult(message, content),
  };

  /**
   * Reads `branch` again from its start: the call starts of its live part (from `liveStart`, the
   * part the publisher restores) now and those before it when a page asks, its newest to-do list,
   * and the events of every subagent and background job the live part's records report. Behind a
   * compaction's cut Oh My Pi keeps in memory a message's role, tool name and error flag and the
   * newest to-do snapshot whole (`entriesKeptWholeOnPath`), which the to-do walk reads, and a
   * result's details only in its store, so a subagent or a job recorded only there is not read.
   * The host's `jobs` (its running and recently ended jobs) end each piece of work they list as
   * ended, an end its `async-result` message has not recorded yet included, and each they no
   * longer list ends `incomplete`. The events a restore maps move no call to draw again: the
   * publisher draws a restored session from these records.
   */
  restore(branch: readonly unknown[], liveStart: number, jobs?: readonly OmpJob[]): void {
    this.#calls.clear();
    this.#work.clear();
    this.#plan = EMPTY_PLAN;
    for (let index = liveStart; index < branch.length; index += 1) this.#noteCall(branch[index]);
    this.#unread =
      liveStart > 0
        ? {
            before: entryTime(branch[liveStart]) ?? Number.POSITIVE_INFINITY,
            branch,
            end: liveStart,
          }
        : undefined;
    for (let index = branch.length - 1; index >= 0; index -= 1) {
      const snapshot = planSnapshot(branch[index]);
      if (snapshot === undefined) continue;
      this.#plan = snapshot;
      break;
    }
    for (let index = liveStart; index < branch.length; index += 1) {
      this.#noteChildren(branch[index]);
    }
    if (jobs !== undefined) {
      for (const id of this.#work.open()) {
        const job = jobs.find((each) => each.agentId === id || each.id === id);
        const state = job === undefined ? "incomplete" : jobStateIn(job.status);
        const child = this.#work.facts(id);
        if (state === "running") {
          if (child !== undefined) this.#work.running(id, child.since);
        } else if (job === undefined) {
          this.#work.ended(id, { state: "incomplete" });
        } else if (state !== undefined) {
          this.#ended(id, state, { settledAt: isTime(job.endTime) ? job.endTime : undefined });
        }
        if (child !== undefined && this.#work.state(id)?.state === state) {
          this.#readCalls(id, child);
        }
      }
    }
    this.#moved.clear();
  }

  /** One journal entry the session appended after those read. */
  entry(raw: unknown): void {
    this.#noteCall(raw);
    this.#noteChildren(raw);
    const snapshot = planSnapshot(raw);
    if (snapshot !== undefined) this.#plan = snapshot;
  }

  /** The host's `tool_execution_start`, at `at`. */
  started(toolCallId: string, intent: unknown, at: number): void {
    const call = this.#call(toolCallId);
    call.startedAt ??= at;
    call.intent ??= text(intent);
  }

  /** The host's `tool_execution_update`, at `at`: a `task` call's progress, while it runs and
   *  after it returned for its background children, or the state of the background job a call's
   *  result names. Whether it was either; the host streams every other call's output through it
   *  too. */
  updated(toolCallId: string, toolName: string, partialResult: unknown, at: number): boolean {
    const details = fields(partialResult)?.details;
    if (toolName !== "task") return this.#noteJob(toolCallId, namedJob(details));
    this.#noteTask(toolCallId, details, this.#calls.get(toolCallId)?.startedAt, at);
    return true;
  }

  /** The host's `tool_execution_end`, at `at`. */
  ended(toolCallId: string, toolName: string, result: unknown, isError: boolean, at: number): void {
    const call = this.#call(toolCallId);
    call.endedAt ??= at;
    call.ended = isError ? "failed" : "completed";
    const details = fields(result)?.details;
    if (toolName === "task") {
      this.#noteTask(toolCallId, details, call.startedAt, at);
      return;
    }
    this.#noteJob(toolCallId, namedJob(details));
    if (toolName === "todo" && !isError) {
      const plan = todoPlan(details);
      if (plan !== undefined) this.#plan = { plan, toolCallId };
    } else if (toolName === "wait") {
      this.#noteJobs(fields(details)?.jobs, at);
    }
  }

  /** The calls whose status the work they started moved since the last take (`AgentWork`'s
   *  `callsMoved`), each once: the publisher shows the result of each again (`redrawResult`). */
  takeRedraws(): string[] {
    const moved = [...this.#moved];
    this.#moved.clear();
    return moved;
  }

  /** The session's to-do list as its runtime last wrote it: empty where it wrote none. */
  plan(): PlanSnapshot {
    return this.#plan;
  }

  /** The subagents the session started, oldest first, each with a cursor for its own rows where
   *  the session keeps its children's files. */
  subagents(): AgentStreamSubagent[] {
    const sessionFile = this.#host.sessionFile();
    return this.#work
      .children()
      .map(({ endedAt, facts: child, id, startedAt, state, toolCallId }) => {
        if (
          child.transcript === undefined &&
          sessionFile !== undefined &&
          childSessionFile(sessionFile, id) !== undefined
        ) {
          child.transcript = this.#host.mint(JSON.stringify(["c", id]));
        }
        const { transcript } = child;
        return {
          id: capAgentStreamLine(id),
          state,
          title: child.title,
          toolCallId: capAgentStreamLine(toolCallId),
          ...(child.agent && { agent: child.agent }),
          ...(child.outcome && { outcome: child.outcome }),
          ...(startedAt !== undefined && { startedAt }),
          ...(endedAt !== undefined && { endedAt }),
          ...(child.toolCount !== undefined && { toolCount: child.toolCount }),
          ...(child.activity && { activity: child.activity }),
          ...(child.recentCalls !== undefined && { recentCalls: child.recentCalls }),
          ...(transcript && { transcript }),
        };
      });
  }

  /** The children the session started that `subagents` no longer lists (`setSubagents`'s
   *  `omitted`). */
  omittedSubagents(): number {
    return this.#work.omitted;
  }

  /** Of those, the ones with no recorded end (`setSubagents`'s `runningOmitted`). */
  runningOmittedSubagents(): number {
    return this.#work.runningOmitted;
  }

  /**
   * The answer to a cursor this session minted: a page of a subagent's own rows (`["c", id,
   * end?]`, the newest that fit before the `end`th), each call with the status the child's own
   * file gives it. A child is found among the session's own records and its file beside the
   * session's, never by a path a cursor names. Undefined for any other body.
   */
  async answer(body: string, source: OmpCursorSource): Promise<AgentStreamHistoryPage | undefined> {
    let parsed: unknown;
    try {
      parsed = JSON.parse(body);
    } catch {
      return undefined;
    }
    if (!Array.isArray(parsed)) return undefined;
    const [kind, child, end, ...rest] = parsed as unknown[];
    if (kind !== "c" || typeof child !== "string" || rest.length > 0) return undefined;
    if (end !== undefined && !isCount(end)) return undefined;
    const branch = await this.#childBranch(child);
    if (branch === undefined) return undefined;
    const { messages } = transcriptMessages(branch, branch.slice(transcriptHistoryStart(branch)));
    this.#scope = {
      child,
      statuses: new Map(branchCalls(branch).map((call) => [call.toolCallId, call.status])),
    };
    try {
      return source.page(end === undefined ? messages : messages.slice(0, end), (start) =>
        this.#host.mint(JSON.stringify(["c", child, start]))
      );
    } finally {
      this.#scope = undefined;
    }
  }

  /** The base64 bytes of the image `locator` names (`#images`), found again among the session's
   *  own records or, for a child's, in its file beside the session's. Undefined for any other
   *  locator and an image the records no longer hold. */
  async image(locator: string, source: OmpCursorSource): Promise<string | undefined> {
    let parsed: unknown;
    try {
      parsed = JSON.parse(locator);
    } catch {
      return undefined;
    }
    if (!Array.isArray(parsed)) return undefined;
    const [child, owner, part] = parsed as unknown[];
    if (typeof child !== "string" || typeof owner !== "string" || !isCount(part)) return undefined;
    const branch = child === "" ? source.branch() : await this.#childBranch(child);
    return branch === undefined ? undefined : imageIn(branch, owner, part)?.data;
  }

  async #childBranch(id: string): Promise<unknown[] | undefined> {
    const sessionFile = this.#host.sessionFile();
    const file =
      sessionFile === undefined || this.#work.facts(id) === undefined
        ? undefined
        : childSessionFile(sessionFile, id);
    if (file === undefined) return undefined;
    try {
      return sessionBranch(await readFile(file, "utf8"));
    } catch {
      return undefined;
    }
  }

  #call(toolCallId: string): CallRecord {
    let call = this.#calls.get(toolCallId);
    if (call === undefined) {
      call = {};
      this.#calls.set(toolCallId, call);
    }
    return call;
  }

  /** A call's start from its journal entry, or its end from its result's. */
  #noteCall(raw: unknown): void {
    const entry = fields(raw);
    if (entry?.type === "custom" && entry.customType === TOOL_EXECUTION_START) {
      const data = fields(entry.data);
      const toolCallId = text(data?.toolCallId);
      if (data === undefined || toolCallId === undefined) return;
      const startedAt = Date.parse(String(data.startedAt));
      const call = this.#call(toolCallId);
      if (Number.isFinite(startedAt)) call.startedAt ??= startedAt;
      call.intent ??= text(data.intent);
      return;
    }
    const message = entry?.type === "message" ? fields(entry.message) : undefined;
    const toolCallId = text(message?.toolCallId);
    if (message?.role !== "toolResult" || toolCallId === undefined) return;
    const call = this.#call(toolCallId);
    if (isTime(message.timestamp)) call.endedAt ??= message.timestamp;
    call.ended ??= message.isError === true ? "failed" : "completed";
  }

  /** A call's record, reading the older part of the branch back for a call stamped there. */
  #callRecord(toolCallId: string, timestamp: unknown): CallRecord | undefined {
    const known = this.#calls.get(toolCallId);
    if (known?.startedAt !== undefined) return known;
    const unread = this.#unread;
    if (unread === undefined || !isTime(timestamp) || timestamp >= unread.before) return known;
    // Newest first, so a page read back from the newest needs only the entries since the last.
    while (unread.end > 0 && this.#calls.get(toolCallId)?.startedAt === undefined) {
      unread.end -= 1;
      this.#noteCall(unread.branch[unread.end]);
    }
    if (unread.end === 0) this.#unread = undefined;
    return this.#calls.get(toolCallId);
  }

  #describeCall(
    call: AgentStreamHostCall,
    message: unknown,
    streaming: boolean
  ): AgentStreamToolCallFields {
    // A child's page reads the child's calls, which this session's records do not hold.
    const record =
      this.#scope !== undefined
        ? undefined
        : streaming
          ? this.#calls.get(call.id)
          : this.#callRecord(call.id, fields(message)?.timestamp);
    const intent = text(fields(call.part)?.intent) ?? record?.intent;
    const status: AgentStreamToolStatus | undefined =
      record?.ended !== undefined
        ? this.#status(call.id, record.ended === "failed")
        : record?.startedAt !== undefined
          ? "in_progress"
          : streaming
            ? "pending"
            : this.#scope?.statuses.get(call.id);
    const view = callView(call.name, call.arguments);
    return {
      kind: ompToolKind(call.name, call.arguments),
      ...(intent && { title: intent }),
      ...(status && { status }),
      ...(record?.startedAt !== undefined && { startedAt: record.startedAt }),
      ...(view && { view }),
    };
  }

  #describeResult(raw: unknown, content: unknown): AgentStreamToolResultFields | undefined {
    const message = fields(raw);
    if (message === undefined) return undefined;
    const toolCallId = text(message.toolCallId);
    const scope = this.#scope;
    const record =
      scope === undefined && toolCallId !== undefined ? this.#calls.get(toolCallId) : undefined;
    const endedAt = record?.endedAt ?? (isTime(message.timestamp) ? message.timestamp : undefined);
    const view = resultView(text(message.toolName) ?? "", message);
    const images = this.#images(message, content);
    const failed = message.isError === true;
    let status: AgentStreamToolStatus = failed ? "failed" : "completed";
    if (toolCallId !== undefined) {
      status =
        scope === undefined
          ? this.#status(toolCallId, failed)
          : (scope.statuses.get(toolCallId) ?? status);
    }
    return {
      status,
      ...(endedAt !== undefined && { endedAt }),
      ...(view && { view }),
      ...(images && { images }),
    };
  }

  /** A message's inline images, in its order, each named by its message and place (and by the
   *  child whose file holds it, on a child's page) for the publisher to list and answer. */
  #images(message: Record<string, unknown>, content: unknown): AgentStreamHostImage[] | undefined {
    const owner = imageOwner(message);
    if (!Array.isArray(content) || owner === undefined) return undefined;
    const images: AgentStreamHostImage[] = [];
    for (let part = 0; part < content.length; part += 1) {
      const image = inlineImage(content[part]);
      if (image === undefined) continue;
      images.push({
        bytes: Buffer.byteLength(image.data, "base64"),
        locator: JSON.stringify([this.#scope?.child ?? "", owner, part]),
        mimeType: image.mimeType,
      });
    }
    return images.length === 0 ? undefined : images;
  }

  /** The status a call has once it returned: the work it started gives it where it started any
   *  (`AgentWork.callStatus`), else its own error flag. */
  #status(toolCallId: string, failed: boolean): AgentStreamToolStatus {
    return this.#work.callStatus(toolCallId) ?? (failed ? "failed" : "completed");
  }

  /** The background job a call's result or update names (`namedJob`): the call started it, and
   *  it ended where the record says so. Whether the record moved the job. No `task` call comes
   *  here: the job its result names is its first background child, whose records `#noteTask`
   *  reads. */
  #noteJob(toolCallId: string, named: NamedJob | undefined): boolean {
    if (named === undefined) return false;
    const started = this.#work.jobStarted(named.job, toolCallId);
    const ended = named.state !== "running" && this.#work.ended(named.job, { state: named.state });
    return started || ended;
  }

  /** The events a journal entry records (`jobRecord`): a result's job, a `task` result's
   *  children, the jobs a `wait` result or an `async-result` message reports, and the end of the
   *  session's process. */
  #noteChildren(raw: unknown): void {
    const record = jobRecord(raw);
    if (record?.kind === "exit") {
      this.#work.processGone(entryTime(raw));
      return;
    }
    if (record?.kind === "jobs") {
      this.#noteJobs(record.jobs, entryTime(raw));
      return;
    }
    if (record?.kind !== "result") return;
    const { message, toolCallId } = record;
    const toolName = text(message.toolName) ?? "";
    const at = isTime(message.timestamp) ? message.timestamp : undefined;
    if (toolName === "task") {
      const details = fields(message.details);
      const took = details?.totalDurationMs;
      const startedAt =
        this.#calls.get(toolCallId)?.startedAt ??
        (at !== undefined && isCount(took) ? at - took : undefined);
      this.#noteTask(toolCallId, details, startedAt, at);
      return;
    }
    this.#noteJob(toolCallId, record.named);
    if (toolName === "wait") this.#noteJobs(fields(message.details)?.jobs, at);
  }

  /** A `task` call's details (`TaskToolDetails`), written at `at`: each child's progress, and
   *  each one's result once it ended. A child the session forgot takes only its end from them. */
  #noteTask(
    toolCallId: string,
    raw: unknown,
    startedAt: number | undefined,
    at: number | undefined
  ): void {
    const details = fields(raw);
    if (details === undefined) return;
    const since = startedAt ?? at;
    for (const item of Array.isArray(details.progress) ? details.progress : []) {
      const progress = fields(item);
      const id = text(progress?.id);
      if (progress === undefined || id === undefined) continue;
      const { status } = progress;
      const state =
        typeof status === "string" && Object.hasOwn(PROGRESS_STATES, status)
          ? PROGRESS_STATES[status]
          : undefined;
      const child = this.#child(id, toolCallId, progress, since, state);
      if (state === undefined) continue;
      const durationMs = runTime(progress.durationMs);
      if (agentStreamSubagentEnded(state)) {
        this.#ended(id, state, { at, durationMs });
      } else if (state === "running" && child !== undefined) {
        this.#work.running(id, child.since);
      }
      if (child === undefined || this.#work.state(id)?.state !== state) continue;
      if (isCount(progress.toolCount)) child.toolCount = progress.toolCount;
      if (durationMs !== undefined) child.durationMs = durationMs;
      child.activity = activityOf(progress) ?? child.activity;
      if (child.callsFromFile !== true) {
        child.recentCalls = recentCallsOf(progress.recentTools) ?? child.recentCalls;
      }
      child.progressKey = recentKey(progress.recentTools) ?? child.progressKey;
      this.#readCalls(id, child);
    }
    for (const item of Array.isArray(details.results) ? details.results : []) {
      const result = fields(item);
      const id = text(result?.id);
      if (result === undefined || id === undefined) continue;
      const error = text(result.error);
      // Oh My Pi's own rule (`task/index.ts` at the pinned release): a run that exited 0 and
      // carries an error, a failed merge of its work included, needs recovery, so it failed.
      const failed = result.aborted === true || result.exitCode !== 0 || error !== undefined;
      const end = failed ? "failed" : "completed";
      const child = this.#child(id, toolCallId, result, since, end);
      const current = this.#ended(id, end, {
        at,
        durationMs: runTime(result.durationMs),
        outcome: failed ? (error ?? text(result.output)) : text(result.output),
      });
      if (child !== undefined && current) this.#readCalls(id, child);
    }
  }

  /** The jobs a `wait` result or an `async-result` message written at `at` reports (Oh My Pi's
   *  job snapshots): each task job's state, run time, end and outcome, for the child it runs, and
   *  each other job's end. */
  #noteJobs(jobs: unknown, at: number | undefined): void {
    if (!Array.isArray(jobs)) return;
    for (const item of jobs) {
      const job = fields(item);
      const state = jobStateIn(job?.status);
      if (job === undefined || state === undefined) continue;
      if (job.type !== undefined && job.type !== "task") {
        const id = text(job.jobId) ?? text(job.id);
        if (id !== undefined && state !== "running") this.#work.ended(id, { state });
        continue;
      }
      const id = text(job.agentId) ?? text(job.agentUrlId) ?? text(job.jobId) ?? text(job.id) ?? "";
      const child = this.#work.facts(id);
      if (state === "running") {
        if (child !== undefined) this.#work.running(id, child.since);
      } else {
        this.#ended(id, state, {
          at,
          durationMs: runTime(job.durationMs),
          outcome:
            state === "completed"
              ? text(job.resultText)
              : (text(job.errorText) ?? text(job.resultText)),
          settledAt: isTime(job.settledAtMs) ? job.settledAtMs : undefined,
        });
      }
      if (child !== undefined && this.#work.state(id)?.state === state) this.#readCalls(id, child);
    }
  }

  /**
   * The child or job `id` ended as `end`, as a record written at `at` says: at `settledAt` where
   * the record says when it settled, else its run time (`durationMs`, else the last its progress
   * gave) after its start, else at `at`. A child still pending ran first, from `settledAt -
   * durationMs` where the record gives both, else from its `since`. Whether it has that end now,
   * so the rest of the record is no older news; the outcome a child keeps is then the record's.
   */
  #ended(
    id: string,
    end: AgentWorkEnd,
    record: {
      readonly at?: number;
      readonly settledAt?: number;
      readonly durationMs?: number;
      readonly outcome?: string;
    }
  ): boolean {
    const known = this.#work.state(id);
    if (known === undefined) return false;
    const child = this.#work.facts(id);
    const { at, settledAt } = record;
    const durationMs = record.durationMs ?? child?.durationMs;
    const startedAt =
      known.startedAt ??
      (settledAt !== undefined && durationMs !== undefined ? settledAt - durationMs : child?.since);
    if (known.state === "pending" && startedAt !== undefined) this.#work.running(id, startedAt);
    this.#work.ended(id, {
      at:
        settledAt ??
        (startedAt !== undefined && durationMs !== undefined ? startedAt + durationMs : at),
      state: end,
    });
    if (this.#work.state(id)?.state !== end) return false;
    if (child !== undefined) {
      if (record.durationMs !== undefined) child.durationMs = record.durationMs;
      if (record.outcome !== undefined) {
        child.outcome = capAgentStreamText(record.outcome, AGENT_STREAM_TOOL_LIMITS.outcomeChars);
      }
    }
    return true;
  }

  /**
   * Reads a child's last calls from its own session file once one more of its calls finished or
   * it ended: Oh My Pi's progress keeps only whether each call failed, while the child's file
   * keeps each result's background job and that job's end. One read runs at a time per child, and
   * a call that finishes during it reads the file again after it.
   */
  #readCalls(id: string, child: Child): void {
    const state = this.#work.state(id)?.state;
    const ended = state !== undefined && agentStreamSubagentEnded(state);
    const key = `${ended ? "ended" : "runs"}:${child.progressKey ?? ""}`;
    const sessionFile = this.#host.sessionFile();
    const file = sessionFile === undefined ? undefined : childSessionFile(sessionFile, id);
    if (key === child.readKey || file === undefined) return;
    child.readKey = key;
    if (child.reading === true) {
      child.readAgain = true;
      return;
    }
    child.reading = true;
    child.file ??= new SessionFileCalls(file);
    const calls = child.file;
    void (async () => {
      try {
        do {
          child.readAgain = false;
          const read = await calls
            .read(AGENT_STREAM_TOOL_LIMITS.recentCalls)
            .catch(() => undefined);
          if (read === undefined || this.#work.facts(id) !== child) return;
          child.recentCalls = read.map((call) => ({
            kind: ompToolKind(call.toolName),
            status: call.status,
            toolName: capAgentStreamLine(call.toolName),
            ...(call.intent && { title: capAgentStreamLine(agentStreamFirstLine(call.intent)) }),
          }));
          child.callsFromFile = true;
        } while (child.readAgain);
      } finally {
        child.reading = false;
      }
      this.#host.changed();
    })();
  }

  /** The child `id` a progress or result record of the call `toolCallId` names, made from it the
   *  first time: pending where the record says nothing more, else running from `since`. None for
   *  a child the session forgot past the most a `subagents` frame lists (`AgentWork`). */
  #child(
    id: string,
    toolCallId: string,
    record: Record<string, unknown>,
    since: number | undefined,
    state: AgentStreamSubagentState | undefined
  ): Child | undefined {
    return this.#work.child(
      id,
      toolCallId,
      () => {
        const words =
          text(record.description) ?? text(record.assignment) ?? text(record.task) ?? id;
        const agent = text(record.agent);
        return {
          agent: agent === undefined ? undefined : capAgentStreamLine(agent),
          since,
          title: capAgentStreamText(
            agentStreamFirstLine(words),
            AGENT_STREAM_TOOL_LIMITS.entryChars
          ),
        };
      },
      { at: since, state: state === undefined || state === "pending" ? "pending" : "running" }
    );
  }
}

/** The inline image at `part` of the newest message `owner` names in `branch`. */
function imageIn(
  branch: readonly unknown[],
  owner: string,
  part: number
): { readonly data: string; readonly mimeType: string } | undefined {
  for (let index = branch.length - 1; index >= 0; index -= 1) {
    const entry = fields(branch[index]);
    const message = entry?.type === "message" ? fields(entry.message) : undefined;
    if (message === undefined || imageOwner(message) !== owner) continue;
    return Array.isArray(message.content) ? inlineImage(message.content[part]) : undefined;
  }
  return undefined;
}
