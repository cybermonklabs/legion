import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamHistoryPage,
  type AgentStreamSubagent,
  type AgentStreamSubagentCall,
  type AgentStreamToolStatus,
  agentStreamFirstLine,
  agentStreamSubagentEnded,
  capAgentStreamLine,
  capAgentStreamText,
} from "@legion/contracts";
import {
  type AgentStreamHostCall,
  type AgentStreamHostImage,
  type AgentStreamToolCallFields,
  type AgentStreamToolDescriber,
  type AgentStreamToolResultFields,
  agentStreamKey,
} from "@legion/pi-shared/agent-stream";
import { AgentWork, type AgentWorkOwned, type AgentWorkResult } from "@legion/pi-shared/agent-work";
import { cardCallStatus } from "@legion/pi-shared/call-status";
import type { HostSessionStorage } from "@legion/pi-shared/pi-types";
import {
  type BranchCall,
  type ChildKeeper,
  type ChildTimes,
  entryTime,
  isCount,
  isTime,
  jobRecord,
  type LiveRunState,
  noteWork,
  type OmpJob,
  TOOL_EXECUTION_START,
} from "./omp-jobs";
import type { OmpLiveProgress, OmpLiveRun } from "./omp-live-runs";
import {
  childSessionKey,
  readSessionBranch,
  SessionFileCalls,
  type SessionSource,
} from "./omp-session-file";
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

/** A call of a child's own file as its card lists it, as on the child's page (`cardCallStatus`):
 *  `work` is what the file says of the work its calls started. */
function cardCall<T extends ChildTimes>(
  call: BranchCall,
  work: AgentWork<T>,
  childEnded: boolean
): AgentStreamSubagentCall {
  const status = cardCallStatus(
    work,
    call.toolCallId,
    call.status,
    call.result !== undefined,
    childEnded
  );
  return {
    kind: ompToolKind(call.toolName),
    toolName: capAgentStreamLine(call.toolName),
    ...(status && { status }),
    ...(call.intent && { title: capAgentStreamLine(agentStreamFirstLine(call.intent)) }),
  };
}

interface CallRecord {
  startedAt?: number;
  endedAt?: number;
  intent?: string;
  ended?: "completed" | "failed";
}

/** What the session keeps of a child beyond the state of its work, which is `AgentWork`'s: its
 *  card, and its own file, which holds its own children. */
interface Child extends ChildTimes {
  readonly title: string;
  readonly agent: string | undefined;
  /** Its own session's key in the session's storage: beside the session's for a child of the
   *  session, and beside its parent's for a child of a child, as Oh My Pi keeps them; undefined
   *  where the session has no key. */
  readonly path: string | undefined;
  /** The ids of the children whose own files hold the file that recorded it, root first, and that
   *  file's own child last; empty for the session's own records. */
  readonly scope: readonly string[];
  /** What the newest record of the end it has says: its output, or what failed. */
  outcome?: string;
  toolCount?: number;
  activity?: string;
  /** Its last calls as Oh My Pi's progress lists them, until its own file is read. */
  recentCalls?: readonly AgentStreamSubagentCall[];
  /** Its last calls as its own file holds them, which progress then no longer replaces. */
  fileCalls?: readonly BranchCall[];
  transcript?: string;
  /** `recentKey` of the newest progress, and whether the child had ended, at the last read of its
   *  own file. */
  readKey?: string;
  /** `recentKey` of its newest progress. */
  progressKey?: string;
  /** Its own session, read on from where its last read ended: its calls, and the work they
   *  started, its own children among it. */
  file?: SessionFileCalls<Child>;
  /** Keeps the children its own session's records name. */
  keeper?: ChildKeeper<Child>;
  /** Whether its watch polls the storage, as for a child no binding of this process reports. */
  polled?: boolean;
  reading?: boolean;
  readAgain?: boolean;
  /** How many of the runs this process's events gave it the work holds, and whether the last of
   *  those had its end then (`#applyLive`). */
  applied?: { readonly runs: number; readonly ended: boolean };
}

/** What this process's own events say of the session (`OmpLiveRuns`, for one session). */
export interface OmpLiveSource {
  /** The runs of the child `id`, oldest first: empty for one whose own binding took its session
   *  but started none, undefined for one no event of this process reported. */
  readonly runs: (id: string) => readonly OmpLiveRun[] | undefined;
  /** The active branch of the child `id`'s own session, read off its binding in this process;
   *  undefined where none reports it. */
  readonly entries: (id: string) => readonly unknown[] | undefined;
  /** Whether a binding of this process reports the child `id`'s own session (`entries`), asked
   *  without reading its branch. */
  readonly reported: (id: string) => boolean;
  /** The newest call results the binding of the child `id` heard end, each as the entry its
   *  session will record of it, which its branch may not hold yet. */
  readonly results: (id: string) => Iterable<unknown>;
  /** Whether work under the session's call `rootCall`, and under the children `ids`, is work the
   *  serving process saw start. */
  readonly owned: AgentWorkOwned;
  /** The newest progress of each `task` call of the session's own (`agent` undefined), or of its
   *  child `agent`, that the serving process saw, which no journal keeps an entry of. */
  readonly progress: (agent?: string) => Iterable<OmpLiveProgress>;
  /** The session's work forgot the child `id` past its limit. */
  readonly forgotten: (id: string) => void;
}

/** What a session's adapter needs of its host to mint and answer cursors. */
export interface OmpAgentStreamHost {
  /** `AgentStreamPublisher.mintCursor` of the session's publisher. */
  readonly mint: (body: string) => string | undefined;
  /** The session's own key, beside which Oh My Pi keeps each subagent's; undefined where the
   *  session has none. */
  readonly sessionFile: () => string | undefined;
  /** The session's own storage, which holds its subagents' sessions (`getStorage`). */
  readonly storage: () => HostSessionStorage | undefined;
  /** The records changed outside any host event: a child's own session was read. */
  readonly changed: () => void;
  /** Follows the child's session at the key `path`, made or not yet, calling `changed` when it
   *  grows, until the function it returns is called: `watchChildSession` in the extension. */
  readonly watch: (path: string, changed: () => void) => () => void;
  /** What this process's own events say of the session's subagents and calls. */
  readonly live: OmpLiveSource;
}

/** What answering a cursor reads, at the moment a viewer asks. */
export interface OmpCursorSource {
  /** The session's active branch, or undefined once its host serves another session. */
  readonly branch: () => readonly unknown[] | undefined;
  /** `AgentStreamPublisher.adapterPage` of the session's publisher; `ended` says the page's child
   *  has ended. */
  readonly page: (
    messages: readonly unknown[],
    earlier: (start: number) => string | undefined,
    ended: boolean
  ) => AgentStreamHistoryPage;
}

/** Follows a child's own session that no binding of this process reports, another process's run
 *  or a worker thread's, for `OmpAgentStreamHost.watch`. The release's storage has no change event
 *  (`session/session-storage.ts:474-960`), so a poll every 250 ms of the size it holds at the key
 *  puts a record the session gains in the bar within a second, also one made after the watch
 *  began: `readStoredSize` under SQL storage, a fresh read that sees every process's appends
 *  (`session/indexed-session-storage.ts:1529-1542`), else the size a read from past the end
 *  gives, one stat under file storage (`session/session-storage.ts:2212-2217`). */
export function watchChildSession(
  storage: () => HostSessionStorage | undefined,
  path: string,
  changed: () => void
): () => void {
  let size: number | undefined;
  let polling = false;
  const timer = setInterval(() => {
    const read = storage();
    if (read === undefined || polling) return;
    polling = true;
    void storedSize(read, path)
      .then((now) => {
        if (now === undefined || now === size) return;
        size = now;
        changed();
      })
      .finally(() => {
        polling = false;
      });
  }, 250);
  timer.unref?.();
  return () => clearInterval(timer);
}

/** The size `storage` holds at `path`, undefined where it holds none there yet. */
async function storedSize(storage: HostSessionStorage, path: string): Promise<number | undefined> {
  try {
    if (storage.readStoredSize !== undefined) return await storage.readStoredSize(path);
    if (storage.readTextFrom !== undefined) {
      return (await storage.readTextFrom(path, Number.MAX_SAFE_INTEGER)).size;
    }
    return Buffer.byteLength(await storage.readText(path));
  } catch {
    return undefined;
  }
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
 * `details`, the `async-result` messages and `wait` results, and each child's session file, and
 * from what this process's own events say of each subagent's runs (`OmpAgentStreamHost.live`).
 * Of the work a call starts, each subagent and background job, these give only the lifecycle
 * events (`noteWork`, which maps a child's own file the same way, and `#applyLive`), and
 * `AgentWork` alone derives its state: each child's, and the status of each call that started
 * any.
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
    forget: (id, child, pastLimit) => {
      this.#unwatch(child);
      if (pastLimit) this.#host.live.forgotten(id);
    },
  });
  /** Keeps a card of each of the session's own children (`#keeper`). */
  readonly #sessionKeeper = this.#keeper(() => this.#host.sessionFile(), []);
  /** The way to stop watching the file of each kept child that runs or whose own records started
   *  work that runs. */
  readonly #watchers = new Map<Child, () => void>();
  /** Moves on at each `stop`, so a read begun before it changes nothing. */
  #generation = 0;
  /** Whether `stop` came after the last event of the records: no file is watched until the next
   *  one, since only those come while the host serves the session. */
  #stopped = false;
  /** The child whose own rows a page is being built of, so its images name its file, and what its
   *  own file gives each of its calls. */
  #scope: { readonly child: string; readonly calls: ReadonlyMap<string, BranchCall> } | undefined;
  /** The ring key of the newest assistant message read, and of the newest a `session_exit` read
   *  since the last `takeExitedTurn` follows. */
  #newestReply: string | undefined;
  #exitedReply: string | undefined;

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
   * The host's `jobs` (its running and recently ended jobs, the session's own) end each piece of
   * work they list as ended, an end its `async-result` message has not recorded yet included, and
   * the take-up ends each piece no event of the serving process saw start, with all the work below
   * it, read now or from a child's file later (`AgentWork.takeUp`); the live progress of the
   * session's `task` calls that its journal keeps none of names their children first. Every child
   * file read before is let go of, its watch stopped. The events a restore maps move no call to
   * draw again: the publisher draws a restored session from these records.
   */
  restore(branch: readonly unknown[], liveStart: number, jobs?: readonly OmpJob[]): void {
    this.stop();
    this.#calls.clear();
    this.#work.clear();
    this.#plan = EMPTY_PLAN;
    this.#newestReply = undefined;
    this.#exitedReply = undefined;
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
      this.#noteRecord(branch[index]);
    }
    for (const { at, partialResult, toolCallId, toolName } of this.#host.live.progress()) {
      this.#noteProgress(toolCallId, toolName, partialResult, at);
    }
    if (jobs !== undefined) {
      noteWork(
        this.#work,
        {
          at: Date.now(),
          jobs,
          kind: "listed",
          lastAt: entryTime(branch.at(-1)),
          owned: this.#host.live.owned,
        },
        this.#sessionKeeper
      );
    }
    this.#stopped = false;
    this.#syncWatches();
    this.#moved.clear();
  }

  /** One journal entry the session appended after those read. */
  entry(raw: unknown): void {
    this.#noteCall(raw);
    this.#noteRecord(raw);
    const snapshot = planSnapshot(raw);
    if (snapshot !== undefined) this.#plan = snapshot;
    this.#stopped = false;
    this.#syncWatches();
  }

  /**
   * The ring key of the newest assistant message a `session_exit` read since the last take
   * follows, taken once: that exit ended its turn. Oh My Pi's journal keeps no entry of a turn's
   * own end, and each call gets its result before its turn ends, so a call with none is one whose
   * process ended first.
   */
  takeExitedTurn(): string | undefined {
    const ended = this.#exitedReply;
    this.#exitedReply = undefined;
    return ended;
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
    this.#stopped = false;
    const revision = this.#work.revision;
    const changed = this.#noteProgress(toolCallId, toolName, partialResult, at);
    if (this.#work.revision !== revision) this.#syncWatches();
    return changed;
  }

  /** A `task` call's progress, or the state of the job a call's result names, at `at`. */
  #noteProgress(toolCallId: string, toolName: string, partialResult: unknown, at: number): boolean {
    return noteWork(
      this.#work,
      {
        at,
        details: fields(partialResult)?.details,
        kind: "call",
        startedAt: this.#calls.get(toolCallId)?.startedAt,
        toolCallId,
        toolName,
      },
      this.#sessionKeeper
    );
  }

  /** The host's `tool_execution_end`, at `at`. */
  ended(toolCallId: string, toolName: string, result: unknown, isError: boolean, at: number): void {
    const call = this.#call(toolCallId);
    call.endedAt ??= at;
    call.ended = isError ? "failed" : "completed";
    const details = fields(result)?.details;
    noteWork(
      this.#work,
      { at, details, kind: "call", startedAt: call.startedAt, toolCallId, toolName },
      this.#sessionKeeper
    );
    if (toolName === "todo" && !isError) {
      const plan = todoPlan(details);
      if (plan !== undefined) this.#plan = { plan, toolCallId };
    }
    this.#stopped = false;
    this.#syncWatches();
  }

  /**
   * This process's events gave a fact of the run of the child `id` (`OmpLiveRuns`): its start or
   * end goes into the work, and a call it ran has the child's own file read again, as a growth of
   * that file would. Whether the work changed.
   */
  liveChanged(id: string): boolean {
    const revision = this.#work.revision;
    this.#syncWatches();
    const child = this.#work.facts(id);
    if (child !== undefined) this.#readCalls(id, child, true);
    return this.#work.revision !== revision;
  }

  /**
   * The host left the session for another with `/new` or `/resume`, which first cancels every job
   * the session owns (`#cancelOwnAsyncJobs`, `session/agent-session.ts:5296-5309`, at `:17910` and
   * `:20250`): each of the session's own jobs that is no child ends at `at`, no cancelled job
   * writing a result, and each subagent run such a job holds ends by its own events, the cancel
   * cutting it (`task/executor.ts:1583-1594`).
   */
  cancelled(at: number): void {
    this.#work.jobsCancelled(at);
    this.#syncWatches();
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

  /** The children in pi-shared's first-heard order, under the call that started each. */
  subagents(): AgentStreamSubagent[] {
    return this.#work
      .children()
      .map(({ endedAt, facts: child, id, startedAt, state, toolCallId }) => {
        if (child.transcript === undefined && child.path !== undefined) {
          child.transcript = this.#host.mint(JSON.stringify(["c", id]));
        }
        const { transcript } = child;
        const ended = agentStreamSubagentEnded(state);
        const { fileCalls } = child;
        const recentCalls =
          fileCalls === undefined
            ? child.recentCalls
            : fileCalls.map((call) => cardCall(call, this.#work, ended));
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
          ...(recentCalls !== undefined && { recentCalls }),
          ...(transcript && { transcript }),
        };
      });
  }

  /** The children `subagents` no longer lists (`setSubagents`'s `omitted`). */
  omittedSubagents(): number {
    return this.#work.omitted;
  }

  /** Of those, the ones with no recorded end (`setSubagents`'s `runningOmitted`). */
  runningOmittedSubagents(): number {
    return this.#work.runningOmitted;
  }

  /** Stops watching every child's file, and keeps each read begun before from changing anything.
   *  The next event of the records watches each file again; an answer to a cursor reads the
   *  child's file but watches none. */
  stop(): void {
    this.#generation += 1;
    this.#stopped = true;
    for (const close of this.#watchers.values()) close();
    this.#watchers.clear();
  }

  /**
   * The answer to a cursor this session minted: a page of a subagent's own rows (`["c", id,
   * end?]`, the newest that fit before the `end`th), each call with what the child's own file
   * gives it, and each with no result `incomplete` once the child has ended. A child is found
   * among the session's own records or a child's own file, and its file beside the session's or
   * that child's, never by a path a cursor names. Undefined for any other body.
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
    const found = this.#work.facts(child);
    if (found?.path === undefined) return undefined;
    const generation = this.#generation;
    const current = () => generation === this.#generation && this.#work.facts(child) === found;
    const calls = await this.#fileOf(child, found, found.path)
      .read(undefined, current)
      .catch(() => undefined);
    const branch = calls === undefined ? undefined : await this.#childBranch(child, found);
    if (calls === undefined || branch === undefined || !current()) return undefined;
    const { messages } = transcriptMessages(branch, branch.slice(transcriptHistoryStart(branch)));
    found.fileCalls = calls.slice(-AGENT_STREAM_TOOL_LIMITS.recentCalls);
    this.#scope = {
      calls: new Map(calls.map((call) => [call.toolCallId, call])),
      child,
    };
    this.#syncWatches();
    const state = this.#work.state(child)?.state;
    try {
      return source.page(
        end === undefined ? messages : messages.slice(0, end),
        (start) => this.#host.mint(JSON.stringify(["c", child, start])),
        state !== undefined && agentStreamSubagentEnded(state)
      );
    } finally {
      this.#scope = undefined;
    }
  }

  /** The base64 bytes of the image `locator` names (`#images`), found again among the session's
   *  own records or, for a child's, in its own file. Undefined for any other locator and an image
   *  the records no longer hold. */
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
    const branch =
      child === "" ? source.branch() : await this.#childBranch(child, this.#work.facts(child));
    return branch === undefined ? undefined : imageIn(branch, owner, part)?.data;
  }

  /** The branch of `child`'s own session, where it keeps one. */
  async #childBranch(
    id: string,
    child: Child | undefined
  ): Promise<readonly unknown[] | undefined> {
    if (child?.path === undefined) return undefined;
    try {
      return await readSessionBranch(child.path, this.#sourceOf(id));
    } catch {
      return undefined;
    }
  }

  /** Where the child `id`'s own session is read: its binding's live branch, with the call results
   *  that binding heard, else the storage. */
  #sourceOf(id: string): SessionSource {
    return {
      live: () => this.#host.live.entries(id),
      results: () => this.#host.live.results(id),
      storage: () => this.#host.storage(),
    };
  }

  /** The child `id`'s own session at `path`, read on from where its last read ended. */
  #fileOf(id: string, child: Child, path: string): SessionFileCalls<Child> {
    child.file ??= new SessionFileCalls(
      path,
      this.#sourceOf(id),
      this.#work,
      this.#childKeeper(id, child),
      [...child.scope, id]
    );
    return child.file;
  }

  /** Keeps the children the child `id`'s own session's records name. */
  #childKeeper(id: string, child: Child): ChildKeeper<Child> {
    child.keeper ??= this.#keeper(() => child.path, [...child.scope, id]);
    return child.keeper;
  }

  /** Keeps a card of each child the records of the file of `scope` name, its own file beside
   *  `parentFile()`: its title and agent from the first record that names it, and from each record
   *  no older than its state its progress and its end's outcome, after which its own file is read
   *  again (`#readCalls`). */
  #keeper(parentFile: () => string | undefined, scope: readonly string[]): ChildKeeper<Child> {
    return {
      heard: (id, child, { outcome, progress }) => {
        if (progress !== undefined) {
          if (isCount(progress.toolCount)) child.toolCount = progress.toolCount;
          child.activity = activityOf(progress) ?? child.activity;
          if (child.fileCalls === undefined) {
            child.recentCalls = recentCallsOf(progress.recentTools) ?? child.recentCalls;
          }
          child.progressKey = recentKey(progress.recentTools) ?? child.progressKey;
        }
        if (outcome !== undefined) {
          child.outcome = capAgentStreamText(outcome, AGENT_STREAM_TOOL_LIMITS.outcomeChars);
        }
        this.#readCalls(id, child);
      },
      make: (id, record, since) => {
        const words =
          text(record.description) ?? text(record.assignment) ?? text(record.task) ?? id;
        const agent = text(record.agent);
        const file = parentFile();
        return {
          agent: agent === undefined ? undefined : capAgentStreamLine(agent),
          path: file === undefined ? undefined : childSessionKey(file, id),
          scope,
          since,
          title: capAgentStreamText(
            agentStreamFirstLine(words),
            AGENT_STREAM_TOOL_LIMITS.entryChars
          ),
        };
      },
      live: (id) => this.#liveState(id),
    };
  }

  /** How far this process's events give the runs of the child `id` (`ChildKeeper.live`): a run
   *  that started in an earlier serving of the session and never ended gives none, its process
   *  having let it go. */
  #liveState(id: string): LiveRunState | undefined {
    const runs = this.#host.live.runs(id);
    if (runs === undefined) return undefined;
    const last = runs.at(-1);
    if (last === undefined || last.end !== undefined) return "held";
    if (!last.current) return undefined;
    // A run its start frame opened is the binding's once one reports the child, before the
    // binding's `agent_start` comes.
    return last.source === "frame" && !this.#host.live.reported(id) ? "framed" : "held";
  }

  /**
   * Gives the work each start and end of a kept child's runs that this process's events gave and
   * the work does not hold yet: a run's start, but for one that started in an earlier serving of
   * the session and never ended, and its end, at which the run its `task` call began also ends
   * all the work the child's own records started, as the release reaps it then
   * (`task/executor.ts:5417`, `:5456` and `:5461`), and a later run ends none; and an end frame's
   * judgment that a run its `agent_end` ended `completed` failed. A start only a frame reported
   * moves no start the child's own session gave before, the frame coming late. Then the newest
   * live progress of each of the child's own `task` calls, which its session keeps no entry of,
   * names the children it starts under the child's scope.
   */
  #applyLive(): void {
    for (const { id, facts: child, state } of this.#work.children()) {
      const runs = this.#host.live.runs(id);
      if (runs === undefined || runs.length === 0) continue;
      const applied = child.applied ?? { ended: false, runs: 0 };
      let ended = agentStreamSubagentEnded(state);
      for (const run of runs) {
        if (run.index < applied.runs - 1) continue;
        const fresh = run.index >= applied.runs;
        if (fresh && run.start !== undefined && (run.current || run.end !== undefined)) {
          if (run.source === "frame" && !ended) this.#work.running(id, run.start);
          else this.#work.restarted(id, run.start);
          ended = false;
        }
        if (run.end !== undefined && (fresh || !applied.ended)) {
          this.#work.ended(id, { at: run.end, state: run.state ?? "completed" });
          if (run.first) this.#work.processGone(run.end, id);
          ended = true;
        }
        if (run.state === "failed" && run.index === runs.at(-1)?.index) {
          this.#work.endFailed(id, run.end);
        }
      }
      const last = runs.at(-1);
      child.applied = {
        ended: last?.end !== undefined,
        runs: last === undefined ? 0 : last.index + 1,
      };
      this.#applyProgress(id, child);
    }
  }

  /** Gives the work the newest live progress of each of the child `id`'s own `task` calls, under
   *  the child's scope, on every pass: a move of the child's records to another branch forgets
   *  the work they named (`AgentWork.clear`), and the progress names it again. */
  #applyProgress(id: string, child: Child): void {
    for (const { at, partialResult, toolCallId, toolName } of this.#host.live.progress(id)) {
      noteWork(
        this.#work,
        {
          at,
          details: fields(partialResult)?.details,
          kind: "call",
          startedAt: undefined,
          toolCallId,
          toolName,
        },
        this.#childKeeper(id, child),
        [...child.scope, id]
      );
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
        ? this.#work.result(call.id, { status: record.ended }).status
        : record?.startedAt !== undefined
          ? "in_progress"
          : streaming
            ? "pending"
            : this.#scope?.calls.get(call.id)?.status;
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
    const ownEnd = record?.endedAt ?? (isTime(message.timestamp) ? message.timestamp : undefined);
    const own: AgentWorkResult = {
      status: message.isError === true ? "failed" : "completed",
      ...(ownEnd !== undefined && { endedAt: ownEnd }),
    };
    const { endedAt, status } = toolCallId === undefined ? own : this.#work.result(toolCallId, own);
    const view = resultView(text(message.toolName) ?? "", message);
    const images = this.#images(message, content);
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

  /** The events a journal entry records (`jobRecord`, `noteWork`), a call's dated from its start
   *  where the session's records hold it, and the newest assistant message, whose turn a
   *  `session_exit` ends (`takeExitedTurn`). */
  #noteRecord(raw: unknown): void {
    const record = jobRecord(raw);
    if (record === undefined) {
      const entry = fields(raw);
      const message = entry?.type === "message" ? fields(entry.message) : undefined;
      if (message?.role === "assistant") this.#newestReply = agentStreamKey(message) ?? undefined;
      return;
    }
    if (record.kind === "exit") this.#exitedReply = this.#newestReply;
    noteWork(
      this.#work,
      record.kind === "call"
        ? { ...record, startedAt: this.#calls.get(record.toolCallId)?.startedAt }
        : record,
      this.#sessionKeeper
    );
  }

  #unwatch(child: Child): void {
    this.#watchers.get(child)?.();
    this.#watchers.delete(child);
  }

  /** Gives the work the runs this process's events gave (`#applyLive`), then follows the session
   *  of each kept child that runs, or whose own records started work that has no end, since only
   *  that session records the end of such work, unless the reader was stopped: through the
   *  storage for one no binding of this process reports, whose binding's events read it
   *  otherwise (`liveChanged`); reads each session once as its following starts, since it may
   *  have grown before; and reads once more the session of each other child. */
  #syncWatches(): void {
    this.#applyLive();
    const open = this.#work.openScopes();
    for (const { id, facts: child, state } of this.#work.children()) {
      if (agentStreamSubagentEnded(state) && !open.has(id)) {
        this.#unwatch(child);
        this.#readCalls(id, child);
      } else if (!this.#stopped && child.path !== undefined) {
        // A child is polled only while no binding of this process reports it, which can start
        // after its card does, as a `task` call's progress lists it before it binds.
        const polled = !this.#host.live.reported(id);
        if (this.#watchers.has(child) && child.polled === polled) continue;
        this.#unwatch(child);
        const path = child.path;
        child.polled = polled;
        this.#watchers.set(
          child,
          polled ? this.#host.watch(path, () => this.#readCalls(id, child, true)) : () => undefined
        );
        this.#readCalls(id, child, true);
      }
    }
  }

  /**
   * Reads a child's own session file on from its last read: when it grows, when one more of its
   * calls finished or when it ended. Oh My Pi's progress keeps only whether each call failed, while
   * the child's file keeps each result's background job and that job's end, and the children its
   * own `task` calls start, each mapped onto the session's one work under the child's scope. One
   * read runs at a time per child, and a change during it reads the file again after it, also
   * where a `stop` cut it off and a watch of the file started since.
   */
  #readCalls(id: string, child: Child, grew = false): void {
    const state = this.#work.state(id)?.state;
    const ended = state !== undefined && agentStreamSubagentEnded(state);
    const key = `${ended ? "ended" : "runs"}:${child.progressKey ?? ""}`;
    const path = child.path;
    if ((!grew && key === child.readKey) || path === undefined) return;
    child.readKey = key;
    if (child.reading === true) {
      child.readAgain = true;
      return;
    }
    child.reading = true;
    const calls = this.#fileOf(id, child, path);
    const generation = this.#generation;
    const current = () => generation === this.#generation && this.#work.facts(id) === child;
    void (async () => {
      let changed = false;
      try {
        do {
          child.readAgain = false;
          const read = await calls
            .read(AGENT_STREAM_TOOL_LIMITS.recentCalls, current)
            .catch(() => undefined);
          if (read === undefined || !current()) return;
          child.fileCalls = read;
          changed = true;
        } while (child.readAgain);
      } finally {
        child.reading = false;
        if (changed && current()) {
          this.#syncWatches();
          this.#host.changed();
        } else if (child.readAgain && this.#watchers.has(child)) {
          this.#readCalls(id, child, true);
        }
      }
    })();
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
