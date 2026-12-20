// What this Oh My Pi process's own events say of the sessions it serves and of their subagents'
// runs, kept once for the module: the release binds the extension's factory once for each session
// it runs, a subagent's included (`sdk.ts:2347-2377` at 18.18.6-sami.20261219-064046, the release
// `.omp-pin` names), and a subagent's hooks reach its own binding, never the session's. Each
// binding reports its hooks through a handle of its own (`OmpLiveRuns.bind`), which owns the
// servings it begins and lets go of them as the binding stops. A subagent's facts are kept with
// the serving of the session it belongs to, so they go with that serving: the release names a
// subagent only within the agent session that runs it (one output manager each, `sdk.ts:3199`,
// `task/output-manager.ts:43`, `:139-146`), so two root sessions of this process can each have a
// subagent of one name.

import path from "node:path";
import type { AgentWorkEnd, AgentWorkOwned, AgentWorkServed } from "@legion/pi-shared/agent-work";
import { rememberBounded, rememberBoundedEntry } from "@legion/pi-shared/bounded-set";
import { ASYNC_RESULT, type CallResult, callResult, isTime, type OmpLiveRun } from "./omp-jobs";
import { fields, text } from "./omp-tool-kinds";

/** The channel of the session's bus the release sends each subagent run's start and end on
 *  (`TASK_SUBAGENT_LIFECYCLE_CHANNEL`, `packages/tui/src/overlays/session-observer-registry.ts:7`).
 *  A run a `task` call begins sends its start as the launch makes the subagent's session, before
 *  the subagent's own extensions bind (`task/executor.ts:5122-5135`,
 *  `task/subagent-session-options.ts:479-526`); a follow-up turn and a wake turn send theirs as
 *  they begin (`task/executor.ts:4152-4167`, `:3615-3626`); each run sends its end once the run is
 *  finalized, after its `agent_end`, with the release's own judgment of how it went
 *  (`:3225-3244`), and `failed` for a run lost with its worker (`thread/executor-routing.ts:76-86`).
 *  A subagent's frames go on its spawner's bus, the session's for its own subagents and a
 *  subagent's own for those it spawns (`sdk.ts:3006`). */
export const TASK_SUBAGENT_LIFECYCLE = "task:subagent:lifecycle";

/** The registry id the release gives a top-level session's agent (`sdk.ts:4112-4118`), where the
 *  context names none. */
export const MAIN_AGENT = "Main";

/** What a binding's context names of its agent (`ctx.agent`, `extensibility/extensions/types.ts:
 *  635-658`). */
export interface OmpLiveAgent {
  readonly kind?: "main" | "sub";
  readonly id?: string;
  readonly parentId?: string;
}

/** How a lifecycle frame's end reads: an abort cut the run, which neither completed nor failed on
 *  its own. */
const FRAME_ENDS: Readonly<Record<string, AgentWorkEnd>> = {
  aborted: "incomplete",
  completed: "completed",
  failed: "failed",
};

/** How many calls of one binding, their results its binding heard and the branch does not hold
 *  yet among them, and subagents of one session, are remembered by id. */
const REMEMBERED = 4_096;

/** How many of a subagent's newest runs are kept: one per wake turn would grow for good. */
const RUNS_KEPT = 8;

/** The newest live progress of one `task` call, which no journal keeps an entry of. */
export interface OmpLiveProgress {
  readonly toolCallId: string;
  readonly toolName: string;
  /** The `tool_execution_update`'s `partialResult`, whose `details` the progress is. */
  readonly partialResult: unknown;
  readonly at: number;
}

interface Run {
  start?: number;
  end?: number;
  state?: AgentWorkEnd;
  first: boolean;
  source: "hook" | "frame";
  /** Whether its end frame came, whose end state is the release's own judgment of the run. */
  framedEnd: boolean;
  /** Whether its binding's stop ended it, which says nothing of how it went: the release's end
   *  frame that may follow still judges it (`task/executor.ts:5436`, then `:5583`). */
  stopped?: boolean;
  /** Whether its start is the record of the message that started its turn (`#turnStarted`). */
  startRecorded?: boolean;
  /** The serving of its session it started in. */
  readonly serving: number;
}

interface Agent {
  readonly runs: Run[];
  /** How many of its oldest runs were let go of, those of the earlier servings of its session
   *  included (`Serving.earlierRuns`). */
  dropped: number;
  /** The reason the latest `before_agent_start` gave, for the run the next `agent_start` begins. */
  reason?: string;
  /** The subagent that spawned it; none for one of the session's own calls. */
  readonly spawner: string | undefined;
  /** The calls its own binding started, which the first start frame of each subagent it spawns
   *  names. */
  readonly calls: Set<string>;
  /** The newest progress of each of its own `task` calls that has not returned yet. */
  readonly progress: Map<string, OmpLiveProgress>;
  /** Its own session's active branch, read off its binding's session manager. */
  entries?: () => readonly unknown[] | undefined;
  /** When its own session's header was written, read off its binding's session manager. */
  openedAt?: () => number | undefined;
  /** Any entry of its own session by its id, read off its binding's session manager. */
  entry?: (entryId: string) => unknown;
  /** The results of its calls its binding heard end that a read of its branch has not found there
   *  yet, by call id (`messageEnded`, `OmpLiveSource.confirmed`). */
  readonly results: Map<string, CallResult>;
}

/** One serving of a session by this process: from its `session_start` or `session_switch` on. */
interface Serving {
  /** The session id it serves under now, which a heal of the id moves (`#serving`). */
  key: string;
  readonly number: number;
  /** When it began: when its binding loaded, for the session it started on, since the release
   *  writes records of its own on a resume before `session_start`, an interrupted turn's end and
   *  a model or service tier (`sdk.ts:2520-2537`, `:4063-4077`, `:5591-5596`), after it loads the
   *  extensions (`:2386`); else when the move to it came, its first hook, since the release writes
   *  records of the session it moves to only after that hook. */
  readonly start: number;
  /** The binding whose stop lets go of it. */
  readonly owner: object;
  /** The calls the session's own binding saw start in this serving. */
  readonly calls: Set<string>;
  /** The newest progress of each of the session's own `task` calls that has not returned yet. */
  readonly progress: Map<string, OmpLiveProgress>;
  readonly agents: Map<string, Agent>;
  /** How many runs each subagent had in the earlier servings of the session this one replaced
   *  while their facts were kept, which a view of the session kept since then has counted: this
   *  serving numbers that subagent's runs on from there (`OmpLiveRun.index`). */
  readonly earlierRuns: ReadonlyMap<string, number>;
  /** The subagents the session's work forgot past its limit, whose facts are let go of. */
  readonly forgotten: Set<string>;
}

/** The session a move left with a cancel of every job it owns, and when the move's first hook
 *  came, the cut of that session's work; `file`, that session's file, beside which its
 *  subagents' own files lie (`session/session-manager.ts:673-675`). */
export interface OmpLiveLeft {
  readonly left: string;
  readonly at: number;
  readonly file?: string;
}

/** What the events of this process gave of a subagent's last run in a serving whose facts went:
 *  whether this process saw a run of it start, the start of that run where it was a later run (a
 *  wake's or a revive's), and when and how it ended. */
export interface OmpLiveEarlier {
  readonly ran: boolean;
  readonly start?: number;
  readonly end?: { readonly at: number; readonly state: AgentWorkEnd };
}

/** The events of one binding of the extension, each hook's own entry: the agent its context
 *  names, the session id the hook reads, and the hook's event. */
export interface OmpLiveBinding {
  /** Its `session_start`; a subagent's binding passes the active branch of its own session, when
   *  that session's header was written, as the session was made for its first run, and the read
   *  of any of its entries by id. */
  sessionStarted(
    agent: OmpLiveAgent | undefined,
    session: string,
    subagent: boolean,
    entries?: () => readonly unknown[] | undefined,
    openedAt?: () => number | undefined,
    entry?: (entryId: string) => unknown
  ): void;
  /** Its `session_before_switch`, or its `session_before_branch` where `branch` says so, from
   *  `session`, whose file is `file`, at `at`, which comes before the release's awaits of the move
   *  (`session/agent-session.ts:20084-20200`, `:20717-20770`). */
  beforeSwitch(
    agent: OmpLiveAgent | undefined,
    session: string,
    branch: boolean,
    at: number,
    file?: string
  ): void;
  /** Its `session_switch` to `session` for `reason`: a new serving begins, but for a reload of the
   *  session it serves. The session left, where the release cancelled every job it owns first
   *  (`/new`, `/resume`), and when the move's first hook came. */
  switched(
    agent: OmpLiveAgent | undefined,
    session: string,
    reason: unknown
  ): OmpLiveLeft | undefined;
  /** Its `session_branch` to `session`: a new serving begins. The session left, whose every job
   *  the release cancelled as the branch made the new session (`session/agent-session.ts:20790`,
   *  `:20935`), and when the move's first hook came. */
  branched(agent: OmpLiveAgent | undefined, session: string): OmpLiveLeft | undefined;
  /** Its pass found the host serving `session`, with no event: a heal of the id. */
  served(agent: OmpLiveAgent | undefined, session: string): void;
  toolStarted(
    agent: OmpLiveAgent | undefined,
    session: string,
    event: { readonly toolCallId: string }
  ): void;
  toolUpdated(
    agent: OmpLiveAgent | undefined,
    session: string,
    event: {
      readonly toolCallId: string;
      readonly toolName: unknown;
      readonly partialResult: unknown;
    }
  ): void;
  toolEnded(
    agent: OmpLiveAgent | undefined,
    session: string,
    event: { readonly toolCallId: string }
  ): void;
  beforeAgentStart(agent: OmpLiveAgent | undefined, event: { readonly reason?: unknown }): void;
  agentStarted(agent: OmpLiveAgent | undefined, session: string): void;
  agentEnded(
    agent: OmpLiveAgent | undefined,
    event: {
      readonly willContinue?: unknown;
      readonly messages?: readonly {
        readonly role?: unknown;
        readonly stopReason?: unknown;
        readonly completedAt?: unknown;
      }[];
    }
  ): void;
  /** A frame on the binding's own bus (`TASK_SUBAGENT_LIFECYCLE`), at `at`, while the host is on
   *  the session file `hostFile`. */
  frame(data: unknown, at: number, hostFile?: string): void;
  /** Its `message_end` of `message`. The host queues a call's result for the session's journal
   *  behind that session's earlier writes before the extensions hear its `message_end`
   *  (`session/agent-session.ts:7165-7170`, then `:7222`), so the branch may not hold it yet when
   *  they do: a subagent's call takes its result from here, and its session's branch only
   *  confirms it. */
  messageEnded(agent: OmpLiveAgent | undefined, message: unknown): void;
  /** Its view of `session` was let go of while the host no longer serves that session: the
   *  session's facts go, with its subagents'. */
  dropped(session: string): void;
  /** The host left a session with a move that cancelled every job it owns (`left`), which `jobs`,
   *  the host's list at the move's event, give as cancelled: each such job was that session's,
   *  and its work ended at that cut in this process (`OmpLiveSource.cutOf`). */
  cut(
    left: OmpLiveLeft,
    jobs: readonly { readonly id: string; readonly status: string; readonly startTime?: number }[]
  ): void;
  /** The binding stopped: every serving it began goes, with its subagents' facts. */
  stop(): void;
}

/** What this process's own events say of one session (`OmpLiveRuns.source`). */
export interface OmpLiveSource {
  /** The runs of the child `id`, oldest first: empty for one whose own binding took its session
   *  but started none, undefined for one no event of this process reported. */
  readonly runs: (id: string) => readonly OmpLiveRun[] | undefined;
  /** The active branch of the child `id`'s own session, read off its binding in this process;
   *  undefined where none reports it. */
  readonly entries: (id: string) => readonly unknown[] | undefined;
  /** Any entry of the child `id`'s own session by its id, one off its branch included, read off
   *  its binding's session manager (`getEntry`); undefined where no binding reports the session.
   *  It throws where the release refuses the read (an entry behind the newest compaction's
   *  cut). */
  readonly entry: (id: string, entryId: string) => unknown;
  /** When the child `id`'s own session's header was written, read off its binding in this
   *  process; undefined where none reports it. */
  readonly openedAt: (id: string) => number | undefined;
  /** Whether a binding of this process reports the child `id`'s own session (`entries`), asked
   *  without reading its branch. */
  readonly reported: (id: string) => boolean;
  /** The call results the binding of the child `id` heard end that its branch may not hold
   *  yet. */
  readonly results: (id: string) => Iterable<CallResult>;
  /** A read of the child `id`'s branch found there the result of its call `toolCallId`, which
   *  `results` then leaves out. */
  readonly confirmed: (id: string, toolCallId: string) => void;
  /** Whether work under the session's call `rootCall`, and under the children `ids`, is work the
   *  serving process saw start. */
  readonly owned: AgentWorkOwned;
  /** The newest progress of each `task` call of the session's own (`agent` undefined), or of its
   *  child `agent`, that the serving process saw, which no journal keeps an entry of. */
  readonly progress: (agent?: string) => Iterable<OmpLiveProgress>;
  /** The session's work forgot the child `id` past its limit: its facts go with those of every
   *  subagent below it, and no later fact of it is kept, one that comes before any other
   *  included. */
  readonly forgotten: (id: string) => void;
  /** The times this process served the session (`AgentWorkServed`): the start of the serving it
   *  is in now, `Infinity` while the host is on another session, and each earlier serving, to the
   *  move that left it, oldest first, under whatever id it was served, which a heal moved to this
   *  one. A record dated in one of them is this process's own, and work this process ran in an
   *  earlier one that no record ended ended as the move left it. */
  readonly served: () => AgentWorkServed;
  /** The cut that ended the job `id` the host's list gives with `startTime`, made by a move of
   *  this process away from the session that job was of (`OmpLiveBinding.cut`): when, and whether
   *  that session is this one. The host lists the jobs of every session the process served under
   *  its one agent (`session/async-job-views.ts:32-44`), whose ids name work within one session,
   *  so a job another session's move cut is none of this session's work. Undefined for a job no
   *  move cut here. */
  readonly cutOf: (
    id: string,
    startTime: number | undefined
  ) => { readonly at: number; readonly here: boolean } | undefined;
  /** What this process's events gave the last run of the child `id` in a serving of the session
   *  whose facts went, the end frame of a run a move cut that came after them included; undefined
   *  where the current serving's facts hold the child, or none was heard. A take-up of the
   *  session in this process gives it, since no record need hold it. */
  readonly earlierEnd: (id: string) => OmpLiveEarlier | undefined;
}

/** A lifecycle frame's own fields, where it has them; any other value is no frame. The release's
 *  frame carries no time of its own (`SubagentLifecyclePayload`,
 *  `session-observer-registry.ts:23-40`), so a frame is dated as it arrives. */
function lifecycleFrame(data: unknown):
  | {
      readonly id: string;
      readonly status: string;
      readonly parentToolCallId?: string;
      readonly sessionFile?: string;
    }
  | undefined {
  const frame = fields(data);
  const id = text(frame?.id);
  const status = text(frame?.status);
  if (id === undefined || status === undefined) return undefined;
  if (status !== "started" && !Object.hasOwn(FRAME_ENDS, status)) return undefined;
  const parentToolCallId = text(frame?.parentToolCallId);
  const sessionFile = text(frame?.sessionFile);
  return {
    id,
    status,
    ...(parentToolCallId && { parentToolCallId }),
    ...(sessionFile && { sessionFile }),
  };
}

/** How a run's `agent_end` says it ended, by its last reply's stop, where no end frame judges
 *  it. */
function settledEnd(stopReason: unknown): AgentWorkEnd {
  if (stopReason === "error") return "failed";
  return stopReason === "aborted" ? "incomplete" : "completed";
}

/** Whether `message`, as a binding hears it end, starts a turn of its session: a prompt, or a
 *  delivery the release marks as starting one (`startedTurn`), which it sets as the message ends,
 *  before the extensions hear it (`session/agent-session.ts:6531-6537`, `:7166-7170`). */
function startsTurn(message: unknown): boolean {
  const heard = fields(message);
  return heard?.role === "user" || (heard?.role === "custom" && heard.startedTurn === true);
}

/** The top-level agent a context names, undefined for a subagent's. */
function mainOf(agent: OmpLiveAgent | undefined): string | undefined {
  return agent?.kind === "sub" ? undefined : (agent?.id ?? MAIN_AGENT);
}

/**
 * The facts this process's events gave of the sessions it serves: each serving's start, the calls
 * each binding saw start and the newest progress of its `task` calls, and each subagent's runs,
 * from its own binding's `before_agent_start`, `agent_start` and `agent_end` and from the
 * lifecycle frames on its spawner's bus. A session's facts go when its view is let go of
 * (`OmpLiveBinding.dropped`) or the binding that began its serving stops, a subagent's with its
 * spawner's, when the session's work forgets it (`OmpLiveSource.forgotten`), or past the
 * record's bound.
 */
export class OmpLiveRuns {
  #servings = 0;
  readonly #sessions = new Map<string, Serving>();
  /** The session each top-level agent serves, by its registry id. */
  readonly #mains = new Map<string, string>();
  readonly #listeners = new Set<(session: string, agent: string) => void>();
  /** Each job a move of this process away from a session cut, by its id and start: that session
   *  and its file, the job's id and the cut's time, the newest `REMEMBERED`
   *  (`OmpLiveBinding.cut`). */
  readonly #cuts = new Map<
    string,
    {
      readonly session: string;
      readonly file?: string;
      readonly id: string;
      readonly at: number;
    }
  >();
  /** The servings of each session this process ended, the newest `REMEMBERED` sessions, which
   *  outlive them (`OmpLiveSource.served`). */
  readonly #ended = new Map<string, { readonly start: number; readonly end: number }[]>();
  /** Of each subagent of a serving whose facts went, by session and subagent, the newest
   *  `REMEMBERED`: what this process's events gave its last run, or the end frame of a run a move
   *  cut gave after them (`OmpLiveSource.earlierEnd`). */
  readonly #earlierEnds = new Map<string, OmpLiveEarlier & { readonly session: string }>();
  /** The sessions each binding began a serving of, whose cuts, ended servings and earlier ends
   *  go as it stops. */
  readonly #begunBy = new WeakMap<object, Set<string>>();

  /** A handle for one binding's hooks, which loaded at `loadedAt`; `changed` hears of each new
   *  fact of a subagent's run or calls until the binding stops. */
  bind(changed: (session: string, agent: string) => void, loadedAt: number): OmpLiveBinding {
    const owner = {};
    /** The subagent this binding runs, with the serving of the session it belongs to, which a
     *  heal of that session's id moves to the new id. */
    let sub: { readonly id: string; readonly serving: Serving } | undefined;
    /** The read of its own session's branch this binding handed the record (`sessionStarted`). */
    let ownEntries: (() => readonly unknown[] | undefined) | undefined;
    /** The move under way, from its `session_before_switch` or `session_before_branch` to its own
     *  event: the session it leaves (`from`), whether it is a branch, when its first hook came,
     *  and the id a pass since then found the host on and moved the session's serving to as a heal
     *  does (`healedTo`). The move's event, which comes after the host took its new id
     *  (`session/agent-session.ts:20190-20309`), moves that serving back under the session left.
     *  A move another extension cancelled sends no event (`:20092-20094`, `:20725-20727`), so a
     *  heal after it stands. An `agent_start` of the top-level agent while the host's id is still
     *  the session left ends a switch, since a run starts only once a switch returned and a switch
     *  sends its event before it returns (`:20309-20313`, `:20473`), but no branch, since a turn
     *  may start while a branch's hook awaits (`:20729`): a cancelled branch is under way until
     *  the next move. */
    let move:
      | {
          readonly from: string;
          readonly file?: string;
          readonly branch: boolean;
          readonly at: number;
          healedTo?: string;
        }
      | undefined;
    /** Whose binding this is, once its `session_start` came: frames before it are of no run this
     *  binding can place. */
    let role: "main" | "sub" | undefined;
    /** The top-level agent this binding serves, once its `session_start` came. */
    let mainId: string | undefined;
    /** The subagent that spawned the one this binding runs; none for the session's own. */
    let subSpawner: string | undefined;
    let ownOpenedAt: (() => number | undefined) | undefined;
    let ownEntry: ((entryId: string) => unknown) | undefined;
    /** Hands `facts` this binding's reads of its own session. */
    const ownReads = (facts: Agent): void => {
      facts.entries = ownEntries;
      if (ownOpenedAt !== undefined) facts.openedAt = ownOpenedAt;
      facts.entry = ownEntry;
    };
    this.#listeners.add(changed);
    /** The subagent with the id its session is served under now, while it is served. A later
     *  serving of that session, the host back on it, holds the subagent from then: the release
     *  keeps the subagent alive across the host's moves, and its binding reports to the session
     *  it belongs to. */
    const served = (): { readonly id: string; readonly session: string } | undefined => {
      if (sub === undefined) return undefined;
      const now = this.#sessions.get(sub.serving.key);
      if (now === undefined || now.number < sub.serving.number) return undefined;
      if (now !== sub.serving) {
        const facts = this.#agent(now.key, sub.id, subSpawner);
        if (facts === undefined) return undefined;
        ownReads(facts);
        sub = { id: sub.id, serving: now };
      }
      return { id: sub.id, session: sub.serving.key };
    };
    const subFacts = (): Agent | undefined =>
      sub !== undefined && served() !== undefined ? sub.serving.agents.get(sub.id) : undefined;
    /** The host moved its top-level agent to `session`, which a new serving begins, but for a
     *  reload, a switch to the session it serves (`reload`, `session/agent-session.ts:
     *  20025-20029`), whose serving goes on with every subagent bound to it. The serving of the
     *  session left ends, and the new one begins, as the move's first hook came. The session left,
     *  where the move cancelled every job it owns (`cancels`), with the move's cut. */
    const moved = (
      agent: OmpLiveAgent | undefined,
      session: string,
      cancels: boolean
    ): OmpLiveLeft | undefined => {
      const main = mainOf(agent);
      if (main === undefined) return undefined;
      const ended = move;
      move = undefined;
      const at = ended?.at ?? Date.now();
      const left = ended?.from || this.#mains.get(main);
      const kept = ended?.healedTo === session ? this.#sessions.get(session) : undefined;
      if (left !== undefined && left !== session && kept !== undefined) {
        this.#rekey(kept, left);
        for (const id of kept.agents.keys()) this.#notify(left, id);
      }
      if (left === session && this.#sessions.has(session)) return undefined;
      const leaving = left === undefined ? undefined : this.#sessions.get(left);
      if (left !== undefined && leaving !== undefined) this.#end(left, leaving.start, at);
      this.#begin(session, main, owner, at);
      if (left === undefined || left === session || !cancels) return undefined;
      return { at, file: ended?.file, left };
    };
    /** When a serving that no move begins would begin: when the binding loaded, for the first
     *  session it serves, a fresh terminal's whose id comes after its `session_start` included,
     *  else now. */
    const firstStart = (): number => (this.#begunBy.has(owner) ? Date.now() : loadedAt);
    /** The serving a hook of the top-level agent `main` names by the host's id `session`: while a
     *  move is under way, that of the session it leaves, wherever a pass moved it, since the host
     *  may hold its new id before the move's own event (`session/agent-session.ts:17987`, then
     *  `:18063-18069`) and a background job of the session left goes on reporting; else that of
     *  `session`, healing the id where `heal` says so (`#serving`). */
    const mainServing = (session: string, main: string, heal: boolean): Serving | undefined => {
      if (move !== undefined) return this.#sessions.get(move.healedTo ?? move.from);
      return heal ? this.#serving(session, main, owner, firstStart()) : this.#sessions.get(session);
    };
    return {
      agentEnded: (agent, event) => {
        const own = served();
        if (own === undefined || mainOf(agent) !== undefined) return;
        const reply = event.messages?.findLast((message) => message.role === "assistant");
        // The run ended with its last reply, which the release stamps at that reply's
        // `message_end` (`session/agent-session.ts:7161-7163`), before this hook comes.
        const at = Number.isFinite(reply?.completedAt) ? Number(reply?.completedAt) : Date.now();
        this.#settled(own.session, own.id, at, event.willContinue, reply?.stopReason);
      },
      agentStarted: (agent, session) => {
        const main = mainOf(agent);
        const own = served();
        if (main !== undefined) {
          if (move === undefined) this.#serving(session, main, owner, firstStart());
          else if (!move.branch && session === move.from) move = undefined;
        } else if (own !== undefined) {
          this.#started(own.session, own.id, Date.now());
        }
      },
      beforeAgentStart: (agent, event) => {
        const facts = mainOf(agent) === undefined ? subFacts() : undefined;
        if (facts !== undefined) facts.reason = text(event.reason);
      },
      beforeSwitch: (agent, session, branch, at, file) => {
        if (mainOf(agent) !== undefined) move = { at, branch, file, from: session };
      },
      branched: (agent, session) => moved(agent, session, true),
      frame: (data, at, hostFile) => {
        if (role === "main") {
          const current = mainId === undefined ? undefined : this.#mains.get(mainId);
          this.#frame(undefined, data, at, { current, hostFile });
        }
        if (role !== "sub" || sub === undefined) return;
        // The session this subagent belongs to, though its facts went with an earlier serving.
        this.#frame(served() ?? { id: sub.id, session: sub.serving.key }, data, at);
      },
      cut: ({ at, file, left: session }, jobs) => {
        for (const job of jobs) {
          const key = JSON.stringify([job.id, job.startTime ?? null]);
          if (job.status !== "cancelled" || this.#cuts.has(key)) continue;
          rememberBoundedEntry(this.#cuts, key, { at, file, id: job.id, session }, REMEMBERED);
        }
      },
      dropped: (session) => this.#drop(session),
      messageEnded: (agent, message) => {
        const facts = mainOf(agent) === undefined ? subFacts() : undefined;
        const own = served();
        if (facts === undefined || own === undefined || sub === undefined) return;
        if (this.#turnStarted(facts, sub.serving, message)) this.#notify(own.session, own.id);
        // The release's record of the end of the subagent's own background jobs, which its
        // records give the work, so they are read again.
        const delivered = fields(message);
        if (delivered?.role === "custom" && delivered.customType === ASYNC_RESULT) {
          this.#notify(own.session, own.id);
        }
        const result = callResult(message);
        if (result === undefined) return;
        const heard = { ...result, at: result.at ?? Date.now() };
        rememberBoundedEntry(facts.results, result.toolCallId, heard, REMEMBERED);
        this.#notify(own.session, own.id);
      },
      served: (agent, session) => {
        const main = mainOf(agent);
        if (main === undefined) return;
        const healed = this.#heal(session, main);
        this.#serving(session, main, owner, firstStart());
        if (move !== undefined && healed) move.healedTo = session;
      },
      sessionStarted: (agent, session, subagent, entries, openedAt, entry) => {
        role = subagent ? "sub" : "main";
        if (!subagent) {
          const main = mainOf(agent);
          mainId = main;
          if (main !== undefined) this.#begin(session, main, owner, loadedAt);
          return;
        }
        if (agent?.kind !== "sub" || agent.id === undefined) return;
        ownEntries = entries;
        ownOpenedAt = openedAt;
        ownEntry = entry;
        sub = this.#bound(agent.id, agent.parentId, ownReads);
        subSpawner = sub === undefined ? undefined : this.#spawnerOf(sub);
      },
      stop: () => {
        this.#listeners.delete(changed);
        // A disposing session stops its binding (`session/agent-session.ts:10042`) before the
        // release empties its entries (`:10239`, `session/session-manager.ts:9311-9328`), so its
        // records are read from the storage from here on, which needs none of the results kept.
        // A run still open ran until then, an end its end frame can still judge.
        const own = served();
        const facts = subFacts();
        if (own !== undefined && facts !== undefined && facts.entries === ownEntries) {
          facts.entries = undefined;
          facts.entry = undefined;
          facts.results.clear();
          const open = sub === undefined ? undefined : this.#open(facts, sub.serving);
          if (open !== undefined) {
            open.end = Date.now();
            open.state = "incomplete";
            open.stopped = true;
            this.#notify(own.session, own.id);
          }
        }
        for (const [session, serving] of this.#sessions) {
          if (serving.owner === owner) this.#drop(session);
        }
        // The process's cuts, ended servings and earlier ends of the sessions this binding served
        // go with it.
        for (const session of this.#begunBy.get(owner) ?? []) {
          this.#ended.delete(session);
          for (const [key, cut] of this.#cuts) if (cut.session === session) this.#cuts.delete(key);
          for (const [key, kept] of this.#earlierEnds) {
            if (kept.session === session) this.#earlierEnds.delete(key);
          }
        }
        this.#begunBy.delete(owner);
      },
      switched: (agent, session, reason) =>
        reason === undefined
          ? undefined
          : moved(agent, session, reason === "new" || reason === "resume"),
      toolEnded: (agent, session, { toolCallId }) => {
        const main = mainOf(agent);
        if (main !== undefined) {
          mainServing(session, main, false)?.progress.delete(toolCallId);
          return;
        }
        const facts = subFacts();
        const own = served();
        if (own === undefined || facts === undefined) return;
        facts.progress.delete(toolCallId);
        this.#notify(own.session, own.id);
      },
      toolStarted: (agent, session, { toolCallId }) => {
        const main = mainOf(agent);
        if (main !== undefined) {
          const serving = mainServing(session, main, true);
          if (serving !== undefined) rememberBounded(serving.calls, toolCallId, REMEMBERED);
          return;
        }
        const facts = subFacts();
        const own = served();
        if (own === undefined || facts === undefined) return;
        rememberBounded(facts.calls, toolCallId, REMEMBERED);
        // A call the release runs again under its id, as its tool replay does
        // (`session/turn-recovery.ts:345-362`), is a run of its own, which no earlier result ends.
        facts.results.delete(toolCallId);
        this.#notify(own.session, own.id);
      },
      toolUpdated: (agent, session, { partialResult, toolCallId, toolName }) => {
        if (toolName !== "task") return;
        const progress = { at: Date.now(), partialResult, toolCallId, toolName };
        const main = mainOf(agent);
        if (main !== undefined) {
          mainServing(session, main, true)?.progress.set(toolCallId, progress);
          return;
        }
        const facts = subFacts();
        const own = served();
        if (own === undefined || facts === undefined) return;
        facts.progress.set(toolCallId, progress);
        this.#notify(own.session, own.id);
      },
    };
  }

  /** What this process's events say of `session` and its subagents, read afresh at each ask, so
   *  a heal that moves the session's serving to a new id leaves it to that id's source. */
  source(session: string): OmpLiveSource {
    const facts = (id: string) => this.#sessions.get(session)?.agents.get(id);
    return {
      confirmed: (id, toolCallId) => facts(id)?.results.delete(toolCallId),
      entries: (id) => facts(id)?.entries?.(),
      entry: (id, entryId) => facts(id)?.entry?.(entryId),
      openedAt: (id) => facts(id)?.openedAt?.(),
      forgotten: (id) => {
        const serving = this.#sessions.get(session);
        if (serving === undefined) return;
        this.#release(serving, id);
        rememberBounded(serving.forgotten, id, REMEMBERED);
      },
      owned: (ids, rootCall) => {
        const serving = this.#sessions.get(session);
        if (serving === undefined) return false;
        if (rootCall !== undefined && serving.calls.has(rootCall)) return true;
        return ids.some(
          (id) =>
            serving.agents.get(id)?.runs.some((run) => run.serving === serving.number) === true
        );
      },
      progress: (agent) => {
        const serving = this.#sessions.get(session);
        const progress = agent === undefined ? serving?.progress : facts(agent)?.progress;
        return progress?.values() ?? [];
      },
      reported: (id) => facts(id)?.entries !== undefined,
      results: (id) => facts(id)?.results.values() ?? [],
      runs: (id) => {
        const serving = this.#sessions.get(session);
        const known = serving?.agents.get(id);
        if (serving === undefined || known === undefined) return undefined;
        return known.runs.map((run, place) => ({
          current: run.serving === serving.number,
          first: run.first,
          index: known.dropped + place,
          source: run.source,
          ...(run.start !== undefined && { start: run.start }),
          ...(run.end !== undefined && { end: run.end }),
          ...(run.state !== undefined && { state: run.state }),
          ...(run.stopped === true && { stopped: true }),
        }));
      },
      served: () => ({
        earlier: this.#ended.get(session) ?? [],
        start: this.#sessions.get(session)?.start ?? Number.POSITIVE_INFINITY,
      }),
      cutOf: (id, startTime) => {
        const cut = this.#cuts.get(JSON.stringify([id, startTime ?? null]));
        return cut === undefined ? undefined : { at: cut.at, here: cut.session === session };
      },
      earlierEnd: (id) => (facts(id) === undefined ? this.#earlierEnded(session, id) : undefined),
    };
  }

  /** Lets go of `session`'s facts and its subagents', keeping each subagent's last run end. */
  #drop(session: string): void {
    const serving = this.#sessions.get(session);
    if (serving === undefined) return;
    this.#keepEnds(serving);
    this.#sessions.delete(session);
    for (const [main, served] of this.#mains) if (served === session) this.#mains.delete(main);
  }

  /** Keeps what each subagent `serving` holds gave its last run, but an end its binding's stop
   *  gave, since that says nothing of how the run went (`#earlierEnds`). */
  #keepEnds(serving: Serving): void {
    for (const [id, facts] of serving.agents) {
      const last = facts.runs.at(-1);
      this.#keepEnd(serving.key, id, {
        ...(last?.end !== undefined &&
          last.state !== undefined &&
          last.stopped !== true && { end: { at: last.end, state: last.state } }),
        ran: facts.runs.some((run) => run.start !== undefined),
        ...(last?.first === false && last.start !== undefined && { start: last.start }),
      });
    }
  }

  #keepEnd(session: string, id: string, earlier: OmpLiveEarlier): void {
    const key = JSON.stringify([session, id]);
    const kept = this.#earlierEnds.get(key);
    const end = earlier.end ?? kept?.end;
    const start = earlier.start ?? kept?.start;
    const now = {
      ran: earlier.ran || kept?.ran === true,
      session,
      ...(end !== undefined && { end }),
      ...(start !== undefined && { start }),
    };
    if (!now.ran && end === undefined) return;
    rememberBoundedEntry(this.#earlierEnds, key, now, REMEMBERED);
  }

  /** What was kept of the subagent `id` of `session` (`#earlierEnds`). */
  #earlierEnded(session: string, id: string): OmpLiveEarlier | undefined {
    const kept = this.#earlierEnds.get(JSON.stringify([session, id]));
    if (kept === undefined || (kept.end === undefined && kept.start === undefined))
      return undefined;
    const { session: _session, ...earlier } = kept;
    return earlier;
  }

  /** The sessions and the subagents (`session:id`) the record holds facts of, and the sessions it
   *  keeps a cut, an ended serving or an earlier end of (`kept`), each sorted. */
  record(): {
    readonly sessions: readonly string[];
    readonly agents: readonly string[];
    readonly kept: readonly string[];
  } {
    const agents = [...this.#sessions].flatMap(([session, serving]) =>
      [...serving.agents.keys()].map((id) => `${session}:${id}`)
    );
    const kept = new Set([
      ...this.#ended.keys(),
      ...[...this.#cuts.values()].map((cut) => cut.session),
      ...[...this.#earlierEnds.values()].map((kept) => kept.session),
    ]);
    return {
      agents: agents.sort(),
      kept: [...kept].sort(),
      sessions: [...this.#sessions.keys()].sort(),
    };
  }

  /** The top-level agent `main` begins serving `session` at `start` for the binding `owner`: what
   *  an earlier serving saw starts no work of this one, but the runs it kept of each subagent
   *  number this serving's runs on (`Serving.earlierRuns`). */
  #begin(session: string, main: string, owner: object, start: number): Serving | undefined {
    if (session === "") return undefined;
    this.#servings += 1;
    const earlier = this.#sessions.get(session);
    if (earlier !== undefined) this.#keepEnds(earlier);
    const earlierRuns = new Map(earlier?.earlierRuns);
    for (const [id, facts] of earlier?.agents ?? []) {
      earlierRuns.set(id, facts.dropped + facts.runs.length);
    }
    const serving: Serving = {
      agents: new Map(),
      calls: new Set(),
      earlierRuns,
      forgotten: new Set(),
      key: session,
      number: this.#servings,
      owner,
      progress: new Map(),
      start,
    };
    this.#sessions.set(session, serving);
    this.#mains.set(main, session);
    this.#servedBy(owner).add(session);
    return serving;
  }

  /** Keeps the serving of `session` that began at `start` as ended at `end`, the newest
   *  `REMEMBERED` of them. */
  #end(session: string, start: number, end: number): void {
    const ended = [...(this.#ended.get(session) ?? []), { end, start }].slice(-REMEMBERED);
    rememberBoundedEntry(this.#ended, session, ended, REMEMBERED);
  }

  /** The sessions the binding `owner` began a serving of, under every id a heal gave them. */
  #servedBy(owner: object): Set<string> {
    let served = this.#begunBy.get(owner);
    if (served === undefined) {
      served = new Set();
      this.#begunBy.set(owner, served);
    }
    return served;
  }

  /** The serving of `session` by `main`, after a heal of its id (`#heal`); a session no serving
   *  went before, a fresh terminal's whose id comes after its `session_start`, begins one at
   *  `start`. */
  #serving(session: string, main: string, owner: object, start: number): Serving | undefined {
    if (session === "") return undefined;
    this.#heal(session, main);
    const serving = this.#sessions.get(session) ?? this.#begin(session, main, owner, start);
    this.#mains.set(main, session);
    return serving;
  }

  /** Where no serving of `session` is kept, the serving `main` had goes on under this id, its
   *  calls and subagents with it: the release moves a running session to a new id when another
   *  process takes its file (`session/session-manager.ts:3088`, `:3879-3925`;
   *  `session/agent-session.ts:4670-4675`) and no event reports it. Whether it moved one. */
  #heal(session: string, main: string): boolean {
    const previous = this.#mains.get(main);
    const moved = previous === undefined ? undefined : this.#sessions.get(previous);
    if (session === "" || this.#sessions.has(session) || previous === session) return false;
    if (moved === undefined) return false;
    this.#rekey(moved, session);
    return true;
  }

  /** Keeps `serving` under the id `key` from now on, with the ended servings of the session under
   *  its id before, whose records the session under `key` holds too. */
  #rekey(serving: Serving, key: string): void {
    const ended = this.#ended.get(serving.key) ?? [];
    const kept = this.#ended.get(key) ?? [];
    const starts = new Set(kept.map(({ start }) => start));
    const merged = [...kept, ...ended.filter(({ start }) => !starts.has(start))];
    if (merged.length > 0) {
      merged.sort((one, other) => one.start - other.start);
      rememberBoundedEntry(this.#ended, key, merged, REMEMBERED);
    }
    for (const [old, kept] of this.#earlierEnds) {
      if (kept.session !== serving.key) continue;
      this.#earlierEnds.delete(old);
      const [, id] = JSON.parse(old) as [string, string];
      this.#keepEnd(key, id, kept);
    }
    this.#sessions.delete(serving.key);
    serving.key = key;
    this.#sessions.set(key, serving);
    this.#servedBy(serving.owner).add(key);
  }

  /** The subagent `id`, spawned by `parentId`, bound its own session: the session it belongs to,
   *  the one its spawner serves or belongs to; none where this process serves neither. */
  #bound(
    id: string,
    parentId: string | undefined,
    reads: (facts: Agent) => void
  ): { readonly id: string; readonly serving: Serving } | undefined {
    if (parentId === undefined) return undefined;
    let session = this.#mains.get(parentId);
    let spawner: string | undefined;
    if (session === undefined) {
      for (const [served, serving] of this.#sessions) {
        if (!serving.agents.has(parentId)) continue;
        session = served;
        spawner = parentId;
        break;
      }
    }
    const serving = session === undefined ? undefined : this.#sessions.get(session);
    if (session === undefined || serving === undefined) return undefined;
    const facts = this.#agent(session, id, spawner);
    if (facts === undefined) return undefined;
    reads(facts);
    this.#notify(session, id);
    return { id, serving };
  }

  /** The subagent `id`'s `agent_start` at `at`: a run starts, unless one of this serving is open,
   *  which its start frame or a stop that waited on its work left open. */
  #started(session: string, id: string, at: number): void {
    const serving = this.#sessions.get(session);
    const facts = serving?.agents.get(id);
    if (serving === undefined || facts === undefined) return;
    const open = this.#open(facts, serving);
    if (open !== undefined) {
      open.source = "hook";
    } else {
      this.#push(facts, facts.reason === undefined || facts.reason === "prompt", {
        framedEnd: false,
        serving: serving.number,
        source: "hook",
        start: at,
      });
    }
    facts.reason = undefined;
    this.#notify(session, id);
  }

  /** The subagent `id`'s `agent_end` at `at`: its run ends, as its last reply's stop says until
   *  its end frame judges it, unless the release goes on with it (`willContinue`, which a stop
   *  waiting on its background work also sets, `agent-session.ts:8876-8888`). A run an earlier
   *  serving of the session saw start ends here too, since the release runs the subagent on
   *  across the host's moves, as a late end frame of such a run does (`#frame`). */
  #settled(
    session: string,
    id: string,
    at: number,
    willContinue: unknown,
    stopReason: unknown
  ): void {
    const serving = this.#sessions.get(session);
    const facts = serving?.agents.get(id);
    if (serving === undefined || facts === undefined || willContinue === true) return;
    const open = this.#open(facts, serving);
    const state = settledEnd(stopReason);
    if (open !== undefined) {
      open.end = at;
      open.state = state;
    } else if (facts.runs.at(-1)?.serving !== serving.number) {
      this.#push(facts, false, {
        end: at,
        framedEnd: false,
        serving: serving.number,
        source: "hook",
        state,
      });
    } else {
      return;
    }
    this.#notify(session, id);
  }

  /** The subagent's own message `message` ended: where it starts the turn of a later run this
   *  serving opened, that run started when the release recorded it, as a later read of the
   *  subagent's records dates that run (`prompted`), not when its start frame or `agent_start`
   *  arrived. The run its `task` call began starts with its session's header. Whether the start
   *  moved. */
  #turnStarted(facts: Agent, serving: Serving, message: unknown): boolean {
    const open = this.#open(facts, serving);
    const at = fields(message)?.timestamp;
    if (open === undefined || open.first || open.startRecorded === true || !isTime(at)) {
      return false;
    }
    if (!startsTurn(message)) return false;
    open.startRecorded = true;
    open.start = at;
    return true;
  }

  /**
   * A lifecycle frame at `at` on the bus of the binding of `sub`, or of the session's own: the
   * start or end of a run of the subagent it names, the one report of a subagent the release runs
   * in a worker thread, whose hooks reach no binding here (`thread/services/integrations.ts:
   * 17-21`). An end frame after the run's `agent_end` gives the release's judgment of that run,
   * its end keeping the hook's time. A frame of a subagent the record does not know makes its
   * facts only where its `task` call is one the frame's binding started in this serving, so a late
   * frame of an earlier serving's subagent lands nowhere, but an end frame on a subagent's own bus
   * ends its child's last run in the session that subagent belongs to, as a take-up of it gives
   * (`OmpLiveSource.earlierEnd`); one of no known shape changes nothing.
   * A frame on the session's own bus whose call no serving holds is of the session the host is on
   * (`host.current`) where its `sessionFile`, the subagent's own file, lies beside that session's
   * file (`host.hostFile`), as the release finds a session's parent (`session/session-manager.ts:
   * 673-675`): a wake or revive turn's frame names the call that first spawned the subagent
   * (`task/executor.ts:3615-3626`), which a later serving of that session never saw start. The
   * run a `task` call of the spawner began is the first.
   */
  #frame(
    sub: { readonly id: string; readonly session: string } | undefined,
    data: unknown,
    at: number,
    host: { readonly current?: string; readonly hostFile?: string } = {}
  ): void {
    const frame = lifecycleFrame(data);
    if (frame === undefined) return;
    const byCall = sub?.session ?? this.#framedSession(frame);
    const besideHost =
      frame.sessionFile !== undefined &&
      `${path.dirname(frame.sessionFile)}.jsonl` === host.hostFile;
    const byFile = byCall === undefined && besideHost ? host.current : undefined;
    const session = byCall ?? byFile;
    const serving = session === undefined ? undefined : this.#sessions.get(session);
    if (session === undefined || serving === undefined) {
      const state = FRAME_ENDS[frame.status];
      if (state === undefined) return;
      // A subagent's own bus names the session the subagent belongs to.
      const cut = sub === undefined ? this.#cutSession(frame, at) : sub.session;
      if (cut === undefined) return;
      this.#keepEnd(cut, frame.id, { end: { at, state }, ran: false });
      this.#notify(cut, frame.id);
      return;
    }
    const calls = sub === undefined ? serving.calls : serving.agents.get(sub.id)?.calls;
    const named = frame.parentToolCallId !== undefined && calls?.has(frame.parentToolCallId);
    const known = serving.agents.get(frame.id);
    const makes = named === true || byFile !== undefined;
    const facts = known ?? (makes ? this.#agent(session, frame.id, sub?.id) : undefined);
    if (facts === undefined) {
      const state = sub === undefined ? undefined : FRAME_ENDS[frame.status];
      if (state === undefined) return;
      this.#keepEnd(session, frame.id, { end: { at, state }, ran: false });
      this.#notify(session, frame.id);
      return;
    }
    const open = this.#open(facts, serving);
    const last = facts.runs.at(-1);
    if (frame.status === "started") {
      if (open !== undefined) return;
      this.#push(facts, named === true, {
        framedEnd: false,
        serving: serving.number,
        source: "frame",
        start: at,
      });
    } else if (open !== undefined) {
      open.end = this.#reaped(serving, facts, open, at) ?? at;
      open.state = FRAME_ENDS[frame.status];
      open.framedEnd = true;
    } else if (last?.serving === serving.number && !last.framedEnd) {
      last.state = FRAME_ENDS[frame.status];
      last.framedEnd = true;
      last.stopped = false;
    } else if (last?.serving !== serving.number) {
      this.#push(facts, named === true, {
        end: at,
        framedEnd: true,
        serving: serving.number,
        source: "frame",
        state: FRAME_ENDS[frame.status],
      });
    } else {
      return;
    }
    this.#notify(session, frame.id);
  }

  /** When the end of the run its spawner's `task` call began reaped `run` of `facts`, where the
   *  spawner's `agent_end` dated that end before the frame that ends `run` came at `at`: the
   *  release reaps the jobs a subagent owns once that run settles (`task/executor.ts:5413-5425`
   *  at the pinned release), so that frame, which carries no time, tells of an end that came then.
   *  None where the spawner's end came by its own frame or its binding's stop. */
  #reaped(serving: Serving, facts: Agent, run: Run, at: number): number | undefined {
    const spawner = facts.spawner === undefined ? undefined : serving.agents.get(facts.spawner);
    const first = spawner?.runs.find((each) => each.first);
    if (first?.end === undefined || first.framedEnd || first.stopped === true) return undefined;
    const reaped = run.start !== undefined && run.start <= first.end && first.end <= at;
    return reaped ? first.end : undefined;
  }

  /** The session of the end frame at `at` of the subagent `frame.id` that no serving placed by its
   *  call or file: the one where a move of this process away cut that subagent's job, whose run
   *  the frame ends, as a later take-up of it in this process gives (`OmpLiveSource.earlierEnd`).
   *  Where moves cut a job of that id in several sessions, the frame is of the one whose file its
   *  own file lies beside (`#frame`). */
  #cutSession(frame: { readonly id: string; readonly sessionFile?: string }, at: number) {
    const sessions = new Map<string, string | undefined>();
    for (const cut of this.#cuts.values()) {
      if (cut.id === frame.id && cut.at <= at) sessions.set(cut.session, cut.file);
    }
    const beside =
      frame.sessionFile === undefined ? undefined : `${path.dirname(frame.sessionFile)}.jsonl`;
    const cuts = [...sessions];
    const found =
      cuts.length > 1 && beside !== undefined ? cuts.filter(([, file]) => file === beside) : cuts;
    const [session, ...others] = found.map(([key]) => key);
    return others.length === 0 ? session : undefined;
  }

  /** The session a frame on a session's own bus is of: the one whose serving saw the `task` call
   *  it names start, and for a frame that names none, the one that knows its subagent; a frame of
   *  a call no serving holds is of a session whose facts went, though another may have a subagent
   *  of its name. */
  #framedSession(frame: {
    readonly id: string;
    readonly parentToolCallId?: string;
  }): string | undefined {
    const call = frame.parentToolCallId;
    for (const [session, serving] of this.#sessions) {
      if (call === undefined ? serving.agents.has(frame.id) : serving.calls.has(call)) {
        return session;
      }
    }
    return undefined;
  }

  /** The facts of the subagent `id` of `session`, spawned by `spawner`, made where none are kept;
   *  none for one the session's work forgot. Past the bound, the oldest subagent with no open run
   *  is let go of. */
  #agent(session: string, id: string, spawner: string | undefined): Agent | undefined {
    const serving = this.#sessions.get(session);
    if (serving === undefined || serving.forgotten.has(id)) return undefined;
    const known = serving.agents.get(id);
    if (known !== undefined) return known;
    const made: Agent = {
      calls: new Set(),
      dropped: serving.earlierRuns.get(id) ?? 0,
      progress: new Map(),
      results: new Map(),
      runs: [],
      spawner,
    };
    serving.agents.set(id, made);
    if (serving.agents.size > REMEMBERED) {
      for (const [old, facts] of serving.agents) {
        if (old === id || this.#open(facts, serving) !== undefined) continue;
        this.#release(serving, old);
        break;
      }
    }
    return made;
  }

  /** The subagent that spawned the bound subagent `sub`; none for one of the session's own. */
  #spawnerOf(sub: { readonly id: string; readonly serving: Serving }): string | undefined {
    return sub.serving.agents.get(sub.id)?.spawner;
  }

  /** Lets go of the facts of the subagent `id` of `serving` and of every subagent below it. */
  #release(serving: Serving, id: string): void {
    serving.agents.delete(id);
    for (const [below, facts] of serving.agents) {
      if (facts.spawner === id) this.#release(serving, below);
    }
  }

  /** Adds `run` to the runs of `facts`, letting go of the oldest past `RUNS_KEPT`: the run its
   *  `task` call began where it is the subagent's first and `began` says that call began it. */
  #push(facts: Agent, began: boolean, run: Omit<Run, "first">): void {
    facts.runs.push({ ...run, first: began && facts.runs.length === 0 && facts.dropped === 0 });
    while (facts.runs.length > RUNS_KEPT) {
      facts.runs.shift();
      facts.dropped += 1;
    }
  }

  /** The run of `facts` this serving started and nothing ended yet. */
  #open(facts: Agent, serving: Serving): Run | undefined {
    const last = facts.runs.at(-1);
    return last?.end === undefined && last?.serving === serving.number ? last : undefined;
  }

  #notify(session: string, agent: string): void {
    for (const listener of this.#listeners) listener(session, agent);
  }
}
