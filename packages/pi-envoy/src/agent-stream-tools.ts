import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamHistoryPage,
  type AgentStreamStartedChild,
  type AgentStreamSubagent,
  type AgentStreamToolStatus,
  agentStreamFirstLine,
  agentStreamPlanDone,
  agentStreamSubagentEnded,
  agentStreamSubagentPinned,
  capAgentStreamLine,
  capAgentStreamText,
} from "@legion/contracts";
import {
  type AgentStreamHostCall,
  type AgentStreamToolCallFields,
  type AgentStreamToolDescriber,
  type AgentStreamToolResultFields,
  agentStreamKey,
} from "@legion/pi-shared/agent-stream";
import { AgentWork, type AgentWorkResult } from "@legion/pi-shared/agent-work";
import type { HostSessionStorage } from "@legion/pi-shared/pi-types";
import { OmpCallRecords } from "./omp-call-records";
import { activityOf, recentKey } from "./omp-child-cards";
import { imageIn, messageImages } from "./omp-images";
import {
  type BranchCall,
  type ChildKeeper,
  type ChildTimes,
  entryTime,
  isCount,
  isTime,
  jobRecord,
  liveRunState,
  noteRuns,
  noteWork,
  type OmpJob,
  type OpenTaskCall,
  openTaskCalls,
  type RunsNoted,
  workEnded,
} from "./omp-jobs";
import type { OmpLiveSource } from "./omp-live-runs";
import { StoredExits } from "./omp-session-exits";
import {
  childSessionKey,
  readSessionRecords,
  SessionFileCalls,
  type SessionRecords,
  type SessionSource,
  sessionStored,
} from "./omp-session-file";
import {
  callView,
  EMPTY_PLAN,
  fields,
  ompToolKind,
  type PlanSnapshot,
  planBefore,
  planSnapshot,
  resultView,
  text,
  todoPlan,
} from "./omp-tool-kinds";
import { OmpTurns } from "./omp-turns";
import { transcriptHistoryStart } from "./transcript-branch";
import { transcriptMessages } from "./transcript-messages";

/** What the session keeps of a child beyond the state of its work, which is `AgentWork`'s: what
 *  its row shows of it, and its own file, which holds its own children. */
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
  toolCount?: number;
  activity?: string;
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
  reading?: boolean;
  readAgain?: boolean;
  /** What the work holds of the runs this process's events gave it (`noteRuns`). */
  applied?: RunsNoted;
  /** Whether the work took the end this process's events gave its last run in an earlier serving
   *  (`#applyEarlierEnd`). */
  earlierEnd?: boolean;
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
  /** The session's active branch, or undefined once its host serves another session. */
  readonly branch: () => readonly unknown[] | undefined;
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

/**
 * What one Oh My Pi session's records say of its tool calls beyond their names and text, for its
 * publisher: each call's kind, title, status, times and views (`describer`), its to-do list
 * (`plan`), the subagents it started (`subagents`), each as the session's newest turn pins it
 * (`OmpTurns`), the results whose status or children a later record moved (`takeRedraws`), and
 * the answers to the cursors and images those carry (`answer`, `image`).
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
  readonly #calls = new OmpCallRecords();
  #plan: PlanSnapshot = EMPTY_PLAN;
  /** The session's turns as its records read so far give them, and whether its newest turn
   *  started after the newest update of its list. */
  readonly #turns = new OmpTurns();
  #turnSincePlan = false;
  /** The calls whose status the work they started moved since the last `takeRedraws`. */
  readonly #moved = new Set<string>();
  /** The children each call that started any showed in its result when the publisher last drew
   *  it (`#startedNow`). */
  #startedDrawn = new Map<string, string>();
  readonly #work: AgentWork<Child>;
  /** Keeps each of the session's own children (`#keeper`). */
  readonly #sessionKeeper = this.#keeper(() => this.#host.sessionFile(), []);
  /** How the session follows the file of each kept child that runs or whose own records started
   *  work that runs: by a poll of the storage, while no binding of this process reports the
   *  child, else by that binding's events (`liveChanged`). */
  readonly #following = new Map<
    Child,
    { readonly by: "poll"; readonly stop: () => void } | { readonly by: "binding" }
  >();
  /** Moves on at each `stop`, so a read begun before it changes nothing. */
  #generation = 0;
  /** Each open `task` call and name a child was looked for under (`#claimRequested`). */
  readonly #claimed = new Set<string>();
  /** Whether `stop` came after the last event of the records: no file is watched until the next
   *  one, since only those come while the host serves the session. */
  #stopped = false;
  /** The child whose own rows a page is being built of, so its images name its file, what its
   *  own file gives each of its calls, and its own branch, from which a to-do update's previous
   *  list is read. */
  #scope:
    | {
        readonly child: string;
        readonly calls: ReadonlyMap<string, BranchCall>;
        readonly branch: readonly unknown[];
      }
    | undefined;
  /** The ring key of the newest assistant message read, and of the newest a `session_exit` read
   *  since the last `takeExitedTurn` follows. */
  #newestReply: string | undefined;
  #exitedReply: string | undefined;
  /** The exits of the processes before this one that the session's stored transcript holds off
   *  its branch. */
  readonly #exits: StoredExits;
  /** The exits a move back found off the branch that no read gave before, each to end its work
   *  once the records the move gained are read (`movedBack`, `exitsOffBranch`). */
  #offBranch: number[] = [];

  constructor(host: OmpAgentStreamHost) {
    this.#host = host;
    this.#work = new AgentWork<Child>({
      callsMoved: (toolCallIds) => {
        for (const toolCallId of toolCallIds) this.#moved.add(toolCallId);
      },
      forget: (id, child, pastLimit) => {
        this.#unwatch(child);
        if (pastLimit) this.#host.live.forgotten(id);
      },
      served: () => host.live.served(),
    });
    this.#exits = new StoredExits(host.sessionFile, host.storage, (at) => {
      this.#work.lateExit(at, host.live.owned);
      this.#syncWatches();
      host.changed();
    });
  }

  readonly describer: AgentStreamToolDescriber = {
    call: (call, message, streaming) => this.#describeCall(call, message, streaming),
    // `content` is what the publisher read of the message for its parts: read again, a cold
    // entry's body would come back from Oh My Pi's store a second time.
    images: (message, content) => {
      const found = fields(message);
      return found === undefined
        ? undefined
        : messageImages(found, content, this.#scope?.child ?? "");
    },
    result: (message, content) => this.#describeResult(message, content),
  };

  /**
   * Reads `branch` again from its start: the call starts of its live part (from `liveStart`, the
   * part the publisher restores) now and those before it when a page asks, its newest to-do list,
   * the time of each of its records, the turns its live part starts (`OmpTurns`), and the events
   * of every subagent and background job the live part's records report. Behind a compaction's
   * cut Oh My Pi keeps in memory a message's role, tool name and error flag and the newest to-do
   * snapshot whole (`entriesKeptWholeOnPath`), which the to-do walk reads, and a result's details
   * only in its store, so a subagent or a job recorded only there is not read. The exits of
   * processes before this one that the session's file holds off the branch, among `entries`
   * (every entry of it the host holds, each branch's; the branch alone by default) or read before,
   * end their work (`AgentWork.lateExit`) before anything is drawn, and so do those a later read
   * of its stored transcript finds (`entry`). The host's `jobs` (its running and recently ended
   * jobs, the session's own) end each piece of work they list as ended, an end its `async-result`
   * message has not recorded yet included, and the take-up ends each piece no event of the serving
   * process saw start, with all the work below it, read now or from a child's file later
   * (`AgentWork.takeUp`); the live progress of the session's `task` calls that its journal keeps
   * none of names their children first. Every child file read before is let go of, its watch
   * stopped. The events a restore maps move no call to draw again: the publisher draws a restored
   * session from these records.
   */
  restore(
    branch: readonly unknown[],
    liveStart: number,
    jobs?: readonly OmpJob[],
    entries: readonly unknown[] = branch
  ): void {
    this.stop();
    this.#claimed.clear();
    this.#work.clear();
    this.#plan = EMPTY_PLAN;
    this.#turns.clear();
    this.#turnSincePlan = false;
    this.#newestReply = undefined;
    this.#exitedReply = undefined;
    this.#offBranch = [];
    for (const entry of branch) {
      const at = entryTime(entry);
      if (at !== undefined) this.#work.recorded(at);
    }
    this.#calls.restore(branch, liveStart);
    let planAt = -1;
    for (let index = branch.length - 1; index >= 0; index -= 1) {
      const snapshot = planSnapshot(branch[index]);
      if (snapshot === undefined) continue;
      this.#plan = snapshot;
      planAt = index;
      break;
    }
    for (let index = liveStart; index < branch.length; index += 1) {
      if (this.#turns.note(branch[index])) this.#turnSincePlan = index > planAt;
      this.#noteRecord(branch[index]);
    }
    for (const { at, partialResult, toolCallId, toolName } of this.#host.live.progress()) {
      this.#noteProgress(toolCallId, toolName, partialResult, at);
    }
    for (const at of this.#exits.restore(branch, entries)) {
      this.#work.lateExit(at, this.#host.live.owned);
    }
    if (jobs !== undefined) this.#takeUp(jobs);
    this.#stopped = false;
    this.#syncWatches();
    this.#moved.clear();
    this.#startedDrawn = this.#startedNow();
    this.#claimRequested(
      [],
      this.#host.sessionFile(),
      this.#sessionKeeper,
      openTaskCalls(branch.slice(liveStart))
    );
    this.#exits.read();
  }

  /** The host moved back to the session while its records were kept, its branch now `branch`,
   *  and `entries` every entry of its file the host holds, each branch's: each exit among them off
   *  the branch that no read gave before ends its work once the records the move gained are read
   *  (`exitsOffBranch`), before anything of them is drawn and before the take-up, so no end those
   *  records give is drawn before an earlier process's exit moves it back. */
  movedBack(branch: readonly unknown[], entries: readonly unknown[]): void {
    this.#offBranch = this.#exits.moved(branch, entries);
  }

  /** Ends the work of each exit a move back found off the branch (`movedBack`), as an exit read
   *  late does. Read where the records pass its time instead, such an exit would end work the
   *  next process ran before it, a child of that process with no start of its own among it, which
   *  its recorded end could then no longer end. */
  exitsOffBranch(): void {
    for (const at of this.#offBranch.splice(0)) this.#work.lateExit(at, this.#host.live.owned);
  }

  /** The host moved back to the session while its records were kept, which takes the session up
   *  as a restore does: the records it gained while the host was away count as an earlier
   *  process's where they lie in no serving of this one (`entry`), the exits off the branch end
   *  their work (`exitsOffBranch`), and the host's `jobs` end each piece of work no event of the
   *  current serving saw start that they leave out. */
  takeUp(jobs: readonly OmpJob[]): void {
    this.exitsOffBranch();
    this.#takeUp(jobs);
    this.#stopped = false;
    this.#syncWatches();
  }

  /** The host's `jobs` at a take-up (`noteListed`). */
  #takeUp(jobs: readonly OmpJob[]): void {
    const listed = {
      at: Date.now(),
      cutOf: this.#host.live.cutOf,
      jobs,
      kind: "listed",
      owned: this.#host.live.owned,
    } as const;
    noteWork(this.#work, listed, this.#sessionKeeper);
  }

  /**
   * Keeps each child an open `task` call of the file of `scope` requests and no record names: a
   * foreground child, whose call registers no job and whose progress no file keeps
   * (`task/index.ts:2098`, `session/agent-session.ts:6286-6289` at the pinned release), so once
   * its process ended only the call's arguments and the child's own file name it. That file lies
   * beside `parentFile`, at the first id the release gives the name that no other child of the
   * session holds in any letter case, keeping the request's own case: the name, then `-2`, `-3`,
   * after the spawner's id and a dot for a child's own call (`task/output-manager.ts:130-145`).
   * A stored file makes the child, which the file's read starts and the take-up ends
   * (`AgentWork.child`); a free name with no file never ran. A call whose work the records give
   * already is left as they give it.
   */
  #claimRequested(
    scope: readonly string[],
    parentFile: string | undefined,
    keeper: ChildKeeper<Child>,
    calls: readonly OpenTaskCall[]
  ): void {
    const storage = this.#host.storage();
    if (storage === undefined || parentFile === undefined) return;
    const asks = calls
      .filter((call) => this.#work.callStatus(call.toolCallId) === undefined)
      .flatMap((call) =>
        call.names.map((name) => ({ call, key: JSON.stringify([call.toolCallId, name]), name }))
      )
      .filter(({ key }) => !this.#claimed.has(key));
    if (asks.length === 0) return;
    for (const { key } of asks) this.#claimed.add(key);
    const generation = this.#generation;
    void (async () => {
      let found = false;
      for (const { call, name } of asks) {
        const base = scope.length === 0 ? name : `${scope.at(-1)}.${name}`;
        for (let suffix = 1; ; suffix += 1) {
          const id = suffix === 1 ? base : `${base}-${suffix}`;
          const key = childSessionKey(parentFile, id);
          if (key === undefined) break;
          const stored = await sessionStored(storage, key);
          if (generation !== this.#generation) return;
          const folded = id.toLowerCase();
          const held =
            this.#work.state(id) !== undefined ||
            this.#work.children().some((child) => child.id.toLowerCase() === folded);
          if (held) continue;
          if (!stored) break;
          this.#work.child(id, call.toolCallId, () => keeper.make(id, {}, call.at), {
            at: call.at,
            scope,
            startKnown: false,
            state: "pending",
          });
          found = true;
          break;
        }
      }
      if (!found || generation !== this.#generation) return;
      this.#syncWatches();
      this.#host.changed();
    })();
  }

  /** One journal entry the session appended after those read: a record of its time, as a restore
   *  reads each, which counts only where it lies in no serving of this process
   *  (`AgentWork.recorded`), one another process wrote while the host was away; the turn it
   *  starts (`OmpTurns`); and a time to read the session's stored transcript again for an exit an
   *  earlier process appended off the branch (`StoredExits`). */
  entry(raw: unknown): void {
    const at = entryTime(raw);
    if (at !== undefined) this.#work.recorded(at);
    if (this.#turns.note(raw)) this.#turnSincePlan = true;
    this.#calls.note(raw);
    this.#noteRecord(raw);
    const snapshot = planSnapshot(raw);
    if (snapshot !== undefined) {
      this.#plan = snapshot;
      this.#turnSincePlan = false;
    }
    this.#stopped = false;
    this.#syncWatches();
    this.#exits.read();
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
    this.#calls.started(toolCallId, intent, at);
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
    const call = this.#calls.ended(toolCallId, isError, at);
    const details = fields(result)?.details;
    noteWork(
      this.#work,
      { at, details, kind: "call", startedAt: call.startedAt, toolCallId, toolName },
      this.#sessionKeeper
    );
    if (toolName === "todo" && !isError) {
      const plan = todoPlan(details);
      if (plan !== undefined) {
        this.#plan = { plan, toolCallId };
        this.#turnSincePlan = false;
      }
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
   * The host left the session for another with `/new`, `/resume` or a branch, each of which
   * cancels every job the session owns (`#cancelOwnAsyncJobs`, `session/agent-session.ts:
   * 5310-5323`, at `:17966`, `:20304`, `:20790` and `:20935`): each of the session's own jobs
   * ends at `at`, no cancelled job writing a result, and each subagent run such a job holds is
   * cut there with the work below it (`AgentWork.jobsCancelled`).
   */
  cancelled(at: number): void {
    this.#work.jobsCancelled(at);
    this.#syncWatches();
  }

  /** The calls whose status the work they started moved since the last take (`AgentWork`'s
   *  `callsMoved`), and those any of whose children their result lists changed, as its row shows
   *  it (`#startedNow`), each once: the publisher shows the result of each again
   *  (`redrawResult`). */
  takeRedraws(): string[] {
    const moved = new Set(this.#moved);
    this.#moved.clear();
    const drawn = this.#startedNow();
    for (const [toolCallId, started] of drawn) {
      if (this.#startedDrawn.get(toolCallId) !== started) moved.add(toolCallId);
    }
    this.#startedDrawn = drawn;
    return [...moved];
  }

  /** Each call that started a child the work keeps, with its children as its result's row shows
   *  them now (`#startedChild`), as a key that changes with any of them. */
  #startedNow(): Map<string, string> {
    const byCall = new Map<string, AgentStreamStartedChild[]>();
    for (const { id, toolCallId } of this.#work.children()) {
      const started = this.#startedChild(id);
      if (started === undefined) continue;
      const listed = byCall.get(toolCallId);
      if (listed === undefined) byCall.set(toolCallId, [started]);
      else listed.push(started);
    }
    return new Map(
      [...byCall].map(([toolCallId, started]) => [toolCallId, JSON.stringify(started)])
    );
  }

  /** The child `id` as the row of the call that started it shows it: its title, kind, state and
   *  the cursor of its own rows, the one the `subagents` frame gives it; undefined for a child the
   *  work does not keep. */
  #startedChild(id: string): AgentStreamStartedChild | undefined {
    const child = this.#work.facts(id);
    const state = this.#work.state(id)?.state;
    if (child === undefined || state === undefined) return undefined;
    const transcript = this.#transcriptOf(id, child);
    return {
      id,
      state,
      title: child.title,
      ...(child.agent && { agent: child.agent }),
      ...(transcript && { transcript }),
    };
  }

  /** The cursor of the child `id`'s own rows, minted once, where its session keeps a file. */
  #transcriptOf(id: string, child: Child): string | undefined {
    if (child.transcript === undefined && child.path !== undefined) {
      child.transcript = this.#host.mint(JSON.stringify(["c", id]));
    }
    return child.transcript;
  }

  /** The session's to-do list as the `plan` frame pins it: as its runtime last wrote it, empty
   *  where it wrote none, and empty once a turn started after the update that left it done
   *  (`agentStreamPlanDone`). */
  plan(): PlanSnapshot {
    return this.#turnSincePlan && agentStreamPlanDone(this.#plan.plan) ? EMPTY_PLAN : this.#plan;
  }

  /** The children the `subagents` frame lists, in pi-shared's first-heard order, under the call
   *  that started each: each that has not ended, and each whose end the session's newest turn
   *  took (`agentStreamSubagentPinned`). */
  subagents(): AgentStreamSubagent[] {
    const turnStartedAt = this.#turnStartedAt();
    return this.#work
      .children()
      .flatMap(({ endedAt, facts: child, id, startedAt, state, toolCallId }) => {
        if (!agentStreamSubagentPinned({ endedAt, state }, turnStartedAt)) return [];
        const transcript = this.#transcriptOf(id, child);
        return [
          {
            id: capAgentStreamLine(id),
            state,
            title: child.title,
            toolCallId: capAgentStreamLine(toolCallId),
            ...(child.agent && { agent: child.agent }),
            ...(startedAt !== undefined && { startedAt }),
            ...(endedAt !== undefined && { endedAt }),
            ...(child.toolCount !== undefined && { toolCount: child.toolCount }),
            ...(child.activity && { activity: child.activity }),
            ...(transcript && { transcript }),
          },
        ];
      });
  }

  /** When the session's newest turn started, as the `subagents` frame reads it: a turn an
   *  `async-result` started at the earliest end among the children it reports, so each stays
   *  through the turn its end started; undefined before its first turn. */
  #turnStartedAt(): number | undefined {
    const turn = this.#turns.newest;
    if (turn === undefined) return undefined;
    let at = turn.at;
    for (const id of turn.reported) {
      const endedAt = this.#work.state(id)?.endedAt;
      if (endedAt !== undefined && endedAt < at) at = endedAt;
    }
    return at;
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
    for (const following of this.#following.values()) {
      if (following.by === "poll") following.stop();
    }
    this.#following.clear();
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
      .calls(current)
      .catch(() => undefined);
    const records = calls === undefined ? undefined : await this.#childRecords(child, found);
    if (calls === undefined || records === undefined || !current()) return undefined;
    const { branch, entryOf } = records;
    const { messages } = transcriptMessages(
      branch,
      branch.slice(transcriptHistoryStart(branch)),
      undefined,
      entryOf
    );
    this.#scope = {
      branch,
      calls: new Map(calls.map((call) => [call.toolCallId, call])),
      child,
    };
    this.#syncWatches();
    try {
      return source.page(
        end === undefined ? messages : messages.slice(0, end),
        (start) => this.#host.mint(JSON.stringify(["c", child, start])),
        workEnded(this.#work, child)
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
      child === ""
        ? source.branch()
        : (await this.#childRecords(child, this.#work.facts(child)))?.branch;
    return branch === undefined ? undefined : imageIn(branch, owner, part)?.data;
  }

  /** The records of `child`'s own session, where it keeps one. */
  async #childRecords(id: string, child: Child | undefined): Promise<SessionRecords | undefined> {
    if (child?.path === undefined) return undefined;
    try {
      return await readSessionRecords(child.path, this.#sourceOf(id));
    } catch {
      return undefined;
    }
  }

  /** Where the child `id`'s own session is read: its binding's live branch and entries, with the
   *  call results that binding heard, else the storage. */
  #sourceOf(id: string): SessionSource {
    return {
      confirmed: (toolCallId) => this.#host.live.confirmed(id, toolCallId),
      entry: (entryId) => this.#host.live.entry(id, entryId),
      live: () => this.#host.live.entries(id),
      openedAt: () => this.#host.live.openedAt(id),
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

  /** Keeps each child the records of the file of `scope` name, its own file beside
   *  `parentFile()`: its title and agent from the first record that names it, and from each record
   *  no older than its state its progress, after which its own file is read again
   *  (`#readCalls`). */
  #keeper(parentFile: () => string | undefined, scope: readonly string[]): ChildKeeper<Child> {
    return {
      heard: (id, child, { progress }) => {
        if (progress !== undefined) {
          if (isCount(progress.toolCount)) child.toolCount = progress.toolCount;
          child.activity = activityOf(progress) ?? child.activity;
          child.progressKey = recentKey(progress.recentTools) ?? child.progressKey;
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
      live: (id) => liveRunState(this.#host.live.runs(id), this.#host.live.reported(id)),
    };
  }

  /** Gives the work each start and end of a kept child's runs that this process's events gave
   *  and the work does not hold yet (`noteRuns`), then the newest live progress of each of the
   *  child's own `task` calls, which its session keeps no entry of, names the children it starts
   *  under the child's scope; for a child the current serving's facts do not hold, the end its
   *  last run had in an earlier serving (`#applyEarlierEnd`). */
  #applyLive(): void {
    for (const { id, facts: child } of this.#work.children()) {
      const runs = this.#host.live.runs(id);
      if (runs === undefined) this.#applyEarlierEnd(id, child);
      if (runs === undefined || runs.length === 0) continue;
      child.applied = noteRuns(this.#work, id, runs, child.applied);
      this.#applyProgress(id, child);
    }
  }

  /** Gives the work, once it takes it, what this process's events gave the last run of the child
   *  `id` in an earlier serving of the session (`OmpLiveSource.earlierEnd`): no record need hold
   *  it, so a take-up of the session reads the move's cut or the child's own records in its
   *  place. A later run's start keeps its time where the records read it as part of the run
   *  before, whose end they do not hold; an end of its own replaces a cut's, and its judgment a
   *  completed one's. */
  #applyEarlierEnd(id: string, child: Child): void {
    const earlier = child.earlierEnd === true ? undefined : this.#host.live.earlierEnd(id);
    if (earlier === undefined) return;
    if (earlier.start !== undefined) this.#work.laterStart(id, earlier.start);
    const { end } = earlier;
    if (end === undefined) return;
    const ended = this.#work.ended(id, { ...end, ran: earlier.ran });
    const judged = end.state !== "completed" && this.#work.endJudged(id, end.state, end.at);
    child.earlierEnd = ended || judged;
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
          : this.#calls.record(call.id, fields(message)?.timestamp);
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

  /** A result's status, end, view and images: a to-do update's view says what it changed in the
   *  list before it, read from the branch the result is on, the session's or the child's whose
   *  page this is (`planBefore`), so a page that lacks the earlier list says it too; a `task`
   *  call's view gives each child it started as its row shows it now (`#startedChild`). */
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
    const view = resultView(text(message.toolName) ?? "", message, {
      planBefore: () => {
        const branch = scope === undefined ? this.#host.branch() : scope.branch;
        return toolCallId === undefined || branch === undefined
          ? undefined
          : planBefore(branch, toolCallId);
      },
      startedChild: (id) => this.#startedChild(id),
    });
    const images = messageImages(message, content, scope?.child ?? "");
    return {
      status,
      ...(endedAt !== undefined && { endedAt }),
      ...(view && { view }),
      ...(images && { images }),
    };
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
    const following = this.#following.get(child);
    if (following?.by === "poll") following.stop();
    this.#following.delete(child);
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
        const by = this.#host.live.reported(id) ? "binding" : "poll";
        if (this.#following.get(child)?.by === by) continue;
        this.#unwatch(child);
        const path = child.path;
        this.#following.set(
          child,
          by === "poll"
            ? { by, stop: this.#host.watch(path, () => this.#readCalls(id, child, true)) }
            : { by }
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
    const key = `${workEnded(this.#work, id) ? "ended" : "runs"}:${child.progressKey ?? ""}`;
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
          const read = await calls.read(current).catch(() => false);
          if (!read || !current()) return;
          changed = true;
        } while (child.readAgain);
      } finally {
        child.reading = false;
        if (changed && current()) {
          this.#syncWatches();
          this.#host.changed();
          this.#claimRequested(
            [...child.scope, id],
            child.path,
            this.#childKeeper(id, child),
            calls.openTasks()
          );
        } else if (child.readAgain && (current() || this.#following.has(child))) {
          // A change during a read that failed, as a read of a file not yet written does, reads
          // again, though the child's end has let go of its watch.
          this.#readCalls(id, child, true);
        }
      }
    })();
  }
}
