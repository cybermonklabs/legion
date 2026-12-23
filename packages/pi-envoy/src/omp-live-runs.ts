// What this Oh My Pi process's own events say of the sessions it serves and of their subagents'
// runs, kept once for the module: the release binds the extension's factory once for each session
// it runs, a subagent's included (`sdk.ts:2350-2380` at 18.18.6-sami.20261221-233719, the release
// `.omp-pin` names), and a subagent's hooks reach its own binding, never the session's. Each
// binding reports its hooks through a handle of its own (`OmpLiveRuns.bind`), which owns the
// servings it begins and lets go of them as the binding stops. A subagent's facts are kept with
// the serving of the session it belongs to, so they go with that serving: the release names a
// subagent only within the agent session that runs it (one output manager each, `sdk.ts:3202`,
// `task/output-manager.ts:43`, `:139-146`), so two root sessions of this process can each have a
// subagent of one name.

import type { AgentWorkEnd } from "@legion/pi-shared/agent-work";
import { rememberBounded, rememberBoundedEntry } from "@legion/pi-shared/bounded-set";
import type {
  OmpLiveAgent,
  OmpLiveBinding,
  OmpLiveLeft,
  OmpLiveProgress,
} from "./omp-live-binding";
import {
  EndedServings,
  goesOn,
  type OmpLiveBinder,
  type OmpLiveRunRecord as Run,
} from "./omp-live-ended";
import { FRAME_ENDS, lifecycleFrame } from "./omp-live-frames";
import type { OmpLiveSource } from "./omp-live-source";
import { fields, text } from "./omp-tool-kinds";
import {
  ASYNC_RESULT,
  type CallResult,
  callResult,
  isTime,
  replyEnd,
  startsTurnMessage,
  terminalYield,
} from "./omp-turn-rules";

/** The registry id the release gives a top-level session's agent (`sdk.ts:4112-4118`), where the
 *  context names none. */
export const MAIN_AGENT = "Main";

/** How many calls of one binding, their results its binding heard and the branch does not hold
 *  yet among them, and subagents of one session, are remembered by id, and how many of each kind
 *  of what the process keeps of the servings it left. */
const REMEMBERED = 4_096;

/** How many of a subagent's newest runs are kept: one per wake turn would grow for good. */
const RUNS_KEPT = 8;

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
  /** The binding of this process that ran its session last, whose stop ends the records it writes
   *  there, its dispose's exit among them (`session/agent-session.ts:10036-10042`). */
  binding?: OmpLiveBinder;
  /** The runs let go of past `RUNS_KEPT` that this process saw start, the newest `REMEMBERED` of
   *  them. */
  past?: Run[];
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

/** The subagent a binding of this process runs, with the serving of the session it belongs to
 *  that it reports to. */
interface LiveSub {
  readonly id: string;
  serving: Serving;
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
  #runs = 0;
  readonly #sessions = new Map<string, Serving>();
  /** The session each top-level agent serves, by its registry id. */
  readonly #mains = new Map<string, string>();
  readonly #listeners = new Set<(session: string, agent: string) => void>();
  /** What the process keeps of the servings it left, which a later take-up of a session in this
   *  process gives (`OmpLiveSource.served`, `cutOf`, `earlierEnd`). */
  readonly #kept = new EndedServings(REMEMBERED);
  /** The sessions each binding began a serving of, whose cuts, ended servings and earlier ends
   *  go as it stops. */
  readonly #begunBy = new WeakMap<object, Set<string>>();
  /** The subagent each binding of this process that has not stopped runs, with the serving of the
   *  session it belongs to: the release runs it on across the host's moves, so its run that goes
   *  on, an open one or one parked at a terminal `yield`, goes on into the session's next serving
   *  (`#begin`). */
  readonly #subs = new Set<LiveSub>();

  /** A handle for one binding's hooks, which loaded at `loadedAt`; `changed` hears of each new
   *  fact of a subagent's run or calls until the binding stops. */
  bind(changed: (session: string, agent: string) => void, loadedAt: number): OmpLiveBinding {
    const owner = {};
    const binder: { stoppedAt?: number } = {};
    /** The subagent this binding runs, with the serving of the session it belongs to, which a
     *  heal of that session's id moves to the new id, and the session's next serving takes up. */
    let sub: LiveSub | undefined;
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
    /** Hands `facts` this binding's reads of its own session, and its last run, where no binding of
     *  this process ran it yet, the one its start frame opened, this binding. */
    const ownReads = (facts: Agent): void => {
      facts.entries = ownEntries;
      if (ownOpenedAt !== undefined) facts.openedAt = ownOpenedAt;
      facts.entry = ownEntry;
      facts.binding = binder;
      const last = facts.runs.at(-1);
      if (last !== undefined) last.binding ??= binder;
    };
    this.#listeners.add(changed);
    /** The subagent with the serving it reports to: the newest serving of its session, which a
     *  later serving holds from then, the host back on it, as the release keeps the subagent alive
     *  across the host's moves and its binding reports to the session it belongs to, with the
     *  calls its binding saw start, whose subagents' first frames may come only then; while that
     *  session's facts went, the serving they went with, so its open run's end is known when the
     *  host comes back (`#begin`). */
    const served = (): LiveSub | undefined => {
      if (sub === undefined) return undefined;
      const now = this.#sessions.get(sub.serving.key);
      if (now === undefined || now === sub.serving) return sub;
      if (now.number < sub.serving.number) return undefined;
      const calls = sub.serving.agents.get(sub.id)?.calls ?? [];
      const facts = this.#agent(now.key, sub.id, subSpawner);
      if (facts === undefined) return undefined;
      for (const call of calls) rememberBounded(facts.calls, call, REMEMBERED);
      ownReads(facts);
      sub.serving = now;
      return sub;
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
      if (leaving !== undefined) this.#kept.end(leaving.key, leaving.start, at, ended?.file);
      const cancelled = left !== undefined && left !== session && cancels;
      if (cancelled) this.#kept.cancelled(left, at);
      this.#begin(session, main, owner, at);
      return cancelled ? { at, file: ended?.file, left } : undefined;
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
        const yielded = terminalYield(event.messages?.at(-1));
        this.#settled(own.serving, own.id, at, event.willContinue, reply, yielded);
      },
      agentStarted: (agent, session) => {
        const main = mainOf(agent);
        const own = served();
        if (main !== undefined) {
          if (move === undefined) this.#serving(session, main, owner, firstStart());
          else if (!move.branch && session === move.from) move = undefined;
        } else if (own !== undefined) {
          this.#started(own.serving, own.id, Date.now());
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
        if (role !== "sub") return;
        const own = served();
        if (own !== undefined) this.#frame(own, data, at);
        // The session's work forgot the subagent: its children's end frames still end their runs.
        else if (sub !== undefined) this.#endUnplaced(lifecycleFrame(data), at, sub.serving.key);
      },
      cut: (left, jobs) =>
        this.#kept.cut(
          left,
          jobs,
          (agent) => this.#sessions.get(left.left)?.agents.get(agent)?.runs.at(-1)?.first === false
        ),
      dropped: (session) => this.#drop(session),
      messageEnded: (agent, message) => {
        const facts = mainOf(agent) === undefined ? subFacts() : undefined;
        const own = served();
        if (facts === undefined || own === undefined || sub === undefined) return;
        if (this.#turnStarted(facts, own.serving, message)) this.#changedRun(own.serving, own.id);
        // The release's record of the end of the subagent's own background jobs, which its
        // records give the work, so they are read again.
        const delivered = fields(message);
        if (delivered?.role === "custom" && delivered.customType === ASYNC_RESULT) {
          this.#notify(own.serving.key, own.id);
        }
        const result = callResult(message);
        if (result === undefined) return;
        const heard = { ...result, at: result.at ?? Date.now() };
        rememberBoundedEntry(facts.results, result.toolCallId, heard, REMEMBERED);
        this.#notify(own.serving.key, own.id);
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
        if (sub !== undefined) this.#subs.add(sub);
        subSpawner = sub?.serving.agents.get(sub.id)?.spawner;
      },
      stop: () => {
        const stoppedAt = Date.now();
        binder.stoppedAt = stoppedAt;
        this.#listeners.delete(changed);
        if (sub !== undefined) this.#subs.delete(sub);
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
          const open = this.#open(facts, own.serving);
          if (open !== undefined) {
            open.end = stoppedAt;
            open.state = "incomplete";
            open.stopped = true;
            this.#changedRun(own.serving, own.id);
          }
        }
        for (const [session, serving] of this.#sessions) {
          if (serving.owner === owner) this.#drop(session);
        }
        for (const session of this.#begunBy.get(owner) ?? []) this.#kept.forget(session);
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
        this.#notify(own.serving.key, own.id);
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
        this.#notify(own.serving.key, own.id);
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
        this.#notify(own.serving.key, own.id);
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
      owned: (ids, rootCall, child, at) => {
        const serving = this.#sessions.get(session);
        if (serving === undefined) return false;
        if (rootCall !== undefined && serving.calls.has(rootCall)) return true;
        const own = child === undefined ? undefined : serving.agents.get(child);
        if (own?.runs.some((run) => run.serving === serving.number) === true) return true;
        if (at === undefined) return false;
        return ids.some(
          (id) =>
            id !== child &&
            this.#kept.covers(session, this.#records(session, id), at, "owns", serving.number)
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
          ...(run.framedEnd && { framed: true }),
          ...(run.parked === true && { parked: true }),
        }));
      },
      served: () => {
        const serving = this.#sessions.get(session);
        const current = [...this.#mains.values()].includes(session) ? serving : undefined;
        return {
          earlier: this.#kept.earlier(session),
          ran: (id, at) =>
            this.#kept.covers(session, this.#records(session, id, [serving]), at, "until"),
          start: current?.start ?? Number.POSITIVE_INFINITY,
        };
      },
      cutOf: (id, startTime) => this.#kept.cutOf(session, id, startTime),
      earlierEnd: (id) => (facts(id) === undefined ? this.#kept.kept(session, id) : undefined),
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

  /** Keeps what each subagent `serving` holds gave its last run (`EndedServings.keepLast`). */
  #keepEnds(serving: Serving): void {
    for (const [id, facts] of serving.agents) this.#kept.keepLast(serving.key, id, facts);
  }

  /** A fact of the subagent `id`'s run in `serving` changed: its session hears of it, and where
   *  that serving's facts went, a later take-up of the session in this process gives it. */
  #changedRun(serving: Serving, id: string): void {
    const facts = serving.agents.get(id);
    if (facts !== undefined && this.#sessions.get(serving.key) !== serving) {
      this.#kept.keepLast(serving.key, id, facts);
    }
    this.#notify(serving.key, id);
  }

  /** The sessions and subagents (`session:id`) held, and sessions kept past their facts; with
   *  `withOpen`, subagents whose newest run owns the work begun now. */
  record(withOpen = false): {
    readonly sessions: readonly string[];
    readonly agents: readonly string[];
    readonly kept: readonly string[];
    readonly open?: readonly string[];
  } {
    const held = [...this.#sessions].flatMap(([session, serving]) =>
      [...serving.agents.keys()].map((id): readonly [string, string] => [session, id])
    );
    const now = Date.now();
    const open = (withOpen ? [...held, ...this.#kept.subagents()] : []).filter(([session, id]) => {
      const window = this.#kept.windows(session, this.#records(session, id)).at(-1);
      return window !== undefined && window.from <= now && now <= window.owns;
    });
    const named = (pairs: readonly (readonly [string, string])[]) =>
      [...new Set(pairs.map(([session, id]) => `${session}:${id}`))].sort();
    return {
      agents: named(held),
      kept: [...this.#kept.sessions()].sort(),
      ...(withOpen && { open: named(open) }),
      sessions: [...this.#sessions.keys()].sort(),
    };
  }

  /** The top-level agent `main` begins serving `session` at `start` for the binding `owner`: what
   *  an earlier serving saw starts no work of this one, but each subagent's run that an earlier
   *  serving saw start and that goes on (`#goesOn`) goes on in it, with its start and whether its
   *  `task` call began it, and the runs it kept of each subagent number this serving's runs on
   *  (`Serving.earlierRuns`). Such a run is found in the earlier serving whose facts are kept, or
   *  in the one a subagent bound in this process reports to though its facts went. */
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
    const before = new Set<Serving>(earlier === undefined ? [] : [earlier]);
    for (const sub of this.#subs) if (sub.serving.key === session) before.add(sub.serving);
    for (const from of before) {
      for (const [id, facts] of from.agents) {
        const run = this.#goesOn(facts, from);
        if (run === undefined || serving.agents.has(id)) continue;
        // A move away cancelled the job of each of the session's own subagents, which aborts its
        // run, so that run goes on in no serving.
        const cut = this.#kept.cutAt(session, run.start ?? Number.NEGATIVE_INFINITY);
        if (facts.spawner === undefined && cut !== undefined) continue;
        facts.dropped += facts.runs.length - 1;
        run.serving = serving.number;
        facts.runs.splice(0, facts.runs.length, run);
        serving.agents.set(id, facts);
      }
    }
    for (const sub of this.#subs) {
      const facts = sub.serving.agents.get(sub.id);
      if (facts !== undefined && before.has(sub.serving) && serving.agents.get(sub.id) === facts) {
        sub.serving = serving;
      }
    }
    this.#sessions.set(session, serving);
    this.#mains.set(main, session);
    this.#servedBy(owner).add(session);
    return serving;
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

  /** Keeps `serving` under the id `key` from now on, with what the process keeps of the session
   *  under its id before, whose records the session under `key` holds too. */
  #rekey(serving: Serving, key: string): void {
    this.#kept.rekey(serving.key, key);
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
  ): LiveSub | undefined {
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
   *  which its start frame or a stop that waited on its work left open. A prompt with no start
   *  frame before it, after the run's own `agent_end` and before its end frame, goes on with that
   *  run: the release's own reminder to answer through `yield`, which it sends inside the run a
   *  call began (`task/executor.ts:2736-2790`, through `session.prompt`, `:2666-2697`), and its
   *  notice to a run it parked at a terminal `yield` while the run's own jobs ran (`:2845-2868`),
   *  each with an `agent_end` of its own (`session/agent-session.ts:8850-8857`), while a later
   *  run, a wake or a follow-up, sends its start frame first (`task/executor.ts:3615-3626`,
   *  `:4152-4167`). */
  #started(serving: Serving, id: string, at: number): void {
    const facts = serving.agents.get(id);
    if (facts === undefined) return;
    const open = this.#open(facts, serving);
    const last = facts.runs.at(-1);
    if (open !== undefined) {
      open.source = "hook";
    } else if (
      facts.reason === "prompt" &&
      last?.serving === serving.number &&
      last.source === "hook" &&
      !last.framedEnd &&
      last.stopped !== true
    ) {
      last.end = undefined;
      last.state = undefined;
      last.parked = undefined;
    } else {
      this.#push(facts, facts.reason === undefined || facts.reason === "prompt", {
        framedEnd: false,
        serving: serving.number,
        source: "hook",
        start: at,
      });
    }
    facts.reason = undefined;
    this.#changedRun(serving, id);
  }

  /** The subagent `id`'s `agent_end` at `at`: its run ends, as its last reply `reply` says until
   *  its end frame judges it, unless the release goes on with it (`willContinue`, which a stop
   *  waiting on its background work also sets, `agent-session.ts:8876-8888`). One whose last
   *  message is a terminal `yield`'s result (`yielded`) may be one the release parked there while
   *  the run's own jobs ran, which it goes on from with a notice turn rather than finalize
   *  (`task/executor.ts:2143-2150`, `:1673-1684`, `:2845-2868`): only its end frame or its
   *  binding's stop says it was finalized (`OmpLiveRun.parked`). A run an earlier serving of the
   *  session saw start that this serving did not take up ends here too, by an end run with no
   *  start, since the release runs the subagent on across the host's moves, as a late end frame of
   *  such a run does (`#frame`); where the session's work forgot the subagent, the run that went
   *  on, wherever this process holds it. */
  #settled(
    serving: Serving,
    id: string,
    at: number,
    willContinue: unknown,
    reply: unknown,
    yielded: boolean
  ): void {
    if (willContinue === true) return;
    const facts = serving.agents.get(id);
    const open = facts === undefined ? this.#wentOn(serving.key, id) : this.#open(facts, serving);
    const settled = Date.now();
    // A run's `agent_end` ended it, so a last reply whose calls ran first, a terminal `yield`'s
    // among them (`terminalYield`), completed it.
    const state = replyEnd(reply) ?? "completed";
    if (open !== undefined) {
      open.end = at;
      open.settled = settled;
      open.state = state;
      open.parked = yielded || undefined;
    } else if (facts !== undefined && facts.runs.at(-1)?.serving !== serving.number) {
      this.#push(facts, false, {
        end: at,
        framedEnd: false,
        serving: serving.number,
        settled,
        source: "hook",
        state,
        ...(yielded && { parked: true }),
      });
    } else {
      return;
    }
    this.#changedRun(serving, id);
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
    if (!startsTurnMessage(message)) return false;
    open.startRecorded = true;
    open.start = at;
    return true;
  }

  /**
   * A lifecycle frame at `at` on the bus of the binding of `sub`, or of the session's own: the
   * start or end of a run of the subagent it names, the one report of a subagent the release runs
   * in a worker thread, whose hooks reach no binding here (`thread/services/integrations.ts:
   * 17-21`). An end frame after the run's `agent_end` gives the release's judgment of that run,
   * its end keeping the hook's time, and finalizes a run the release parked, wherever this
   * process holds it. A frame of a subagent the record does not know makes its facts only where
   * its `task` call is one the frame's binding started in this serving, so a late frame of an
   * earlier serving's subagent lands nowhere, but an end frame on a subagent's own bus, or of a
   * subagent the session's work forgot, ends the run of it that went on (`#endUnplaced`); one of
   * no known shape changes nothing. A frame on the session's own bus whose call no serving holds
   * is of the session the host is on (`host.current`) where the file its own lies beside is that
   * session's file (`host.hostFile`, `parentFile`): a wake or revive turn's frame names the call
   * that first spawned the subagent (`task/executor.ts:3615-3626`), which a later serving of that
   * session never saw start. The run a `task` call of the spawner began is the first.
   */
  #frame(
    sub: LiveSub | undefined,
    data: unknown,
    at: number,
    host: { readonly current?: string; readonly hostFile?: string } = {}
  ): void {
    const frame = lifecycleFrame(data);
    if (frame === undefined) return;
    const byCall = sub?.serving.key ?? this.#framedSession(frame);
    const besideHost = frame.parentFile !== undefined && frame.parentFile === host.hostFile;
    const byFile = byCall === undefined && besideHost ? host.current : undefined;
    const session = byCall ?? byFile;
    const serving =
      sub?.serving ?? (session === undefined ? undefined : this.#sessions.get(session));
    if (session === undefined || serving === undefined) {
      this.#endUnplaced(frame, at);
      return;
    }
    const calls = sub === undefined ? serving.calls : serving.agents.get(sub.id)?.calls;
    const named = frame.parentToolCallId !== undefined && calls?.has(frame.parentToolCallId);
    const known = serving.agents.get(frame.id);
    const makes = named === true || byFile !== undefined;
    const facts = known ?? (makes ? this.#agent(session, frame.id, sub?.id) : undefined);
    if (facts === undefined) {
      if (sub !== undefined || serving.forgotten.has(frame.id)) {
        this.#endUnplaced(frame, at, session);
      }
      return;
    }
    const open = this.#open(facts, serving);
    const last = facts.runs.at(-1);
    const state = FRAME_ENDS[frame.status];
    if (state === undefined) {
      if (open !== undefined) return;
      this.#push(facts, named === true, {
        framedEnd: false,
        serving: serving.number,
        source: "frame",
        start: at,
      });
    } else if (open !== undefined) {
      this.#endRun(session, open, at, state);
    } else if (last?.serving === serving.number && !last.framedEnd) {
      this.#endRun(session, last, at, state);
    } else if (last?.serving !== serving.number) {
      // The end of a run this serving did not take up, which ends the run that went on by an end
      // run with no start, and finalizes it where the release parked it.
      const went = this.#wentOn(session, frame.id);
      if (went?.end !== undefined) this.#endRun(session, went, at, state);
      this.#push(facts, named === true, {
        end: at,
        framedEnd: true,
        serving: serving.number,
        source: "frame",
        state,
      });
    } else {
      return;
    }
    this.#changedRun(serving, frame.id);
  }

  /** An end frame at `at` that no serving placed, of `session` where it came on a subagent's own
   *  bus, else of the session a move of this process left from the file the frame's own file lies
   *  beside, else of the one where a move cut its subagent's job: it ends the run of that
   *  subagent that went on, wherever this process holds it, and a take-up of the session in this
   *  process gives its judgment (`EndedServings.ended`). */
  #endUnplaced(frame: ReturnType<typeof lifecycleFrame>, at: number, session?: string): void {
    const state = frame === undefined ? undefined : FRAME_ENDS[frame.status];
    if (frame === undefined || state === undefined) return;
    const ends = session ?? this.#kept.leftSession(frame) ?? this.#kept.cutSession(frame, at);
    if (ends === undefined) return;
    const went = this.#wentOn(ends, frame.id);
    if (went !== undefined) this.#endRun(ends, went, at, state);
    this.#kept.ended(ends, frame.id, at, state);
    this.#notify(ends, frame.id);
  }

  /** Ends `run` of a subagent of `session` by an end frame at `at` that judged it `state`: then,
   *  or where the end of the run its spawner's `task` call began reaped it before, at that end
   *  (`#reaped`); a run that ended already, one the release parked at a terminal `yield` among
   *  them, it finalizes, keeping its end. */
  #endRun(session: string, run: Run, at: number, state: AgentWorkEnd): void {
    run.end ??= this.#reaped(session, run, at) ?? at;
    run.state = state;
    run.framedEnd = true;
    run.stopped = false;
  }

  /** When the end of the run its spawner's `task` call began reaped `run`, where the spawner's
   *  `agent_end` dated that end before the frame that ends `run` came at `at`: the release reaps
   *  the jobs a subagent owns once that run settles (`task/executor.ts:5413-5425` at the pinned
   *  release), so that frame, which carries no time, tells of an end that came then. None where
   *  the spawner's end came by its own frame or its binding's stop. */
  #reaped(session: string, run: Run, at: number): number | undefined {
    const spawner = run.spawner === undefined ? [] : this.#records(session, run.spawner);
    const first = spawner.find((each) => each.first);
    if (first?.end === undefined || first.framedEnd || first.stopped === true) return undefined;
    const reaped = run.start !== undefined && run.start <= first.end && first.end <= at;
    return reaped ? first.end : undefined;
  }

  /** The one record of each run of the subagent `id` of `session` this process holds, oldest
   *  first: those the facts of `servings` hold, by default the session's serving and each one a
   *  binding of this process reports to, and those kept as facts went (`EndedServings.runs`). */
  #records(
    session: string,
    id: string,
    servings = [this.#sessions.get(session), ...[...this.#subs].map((live) => live.serving)]
  ): Run[] {
    const held = servings.flatMap((serving) => {
      const facts = serving?.key === session ? serving.agents.get(id) : undefined;
      return facts === undefined ? [] : [...(facts.past ?? []), ...facts.runs];
    });
    return this.#kept.runs(session, id, held);
  }

  /** The newest run of the subagent `id` of `session`, where it goes on (`goesOn`). */
  #wentOn(session: string, id: string): Run | undefined {
    const run = this.#records(session, id).at(-1);
    return run !== undefined && goesOn(run) ? run : undefined;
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

  /** Lets go of the facts of the subagent `id` of `serving` and of every subagent below it, keeping
   *  what their runs give (`EndedServings.keepLast`), since the work those runs began runs on. */
  #release(serving: Serving, id: string): void {
    const released = serving.agents.get(id);
    if (released !== undefined) this.#kept.keepLast(serving.key, id, released);
    serving.agents.delete(id);
    for (const [below, facts] of serving.agents) {
      if (facts.spawner === id) this.#release(serving, below);
    }
  }

  /** Adds `run` to the runs of `facts` as its one record, with the binding of this process that
   *  runs the subagent, letting go of the oldest past `RUNS_KEPT` (`Agent.past`): the run its
   *  `task` call began where it is the subagent's first and `began` says that call began it. */
  #push(facts: Agent, began: boolean, run: Omit<Run, "first" | "id" | "spawner">): void {
    this.#runs += 1;
    const first = began && facts.runs.length === 0 && facts.dropped === 0;
    const binding = facts.binding?.stoppedAt === undefined ? facts.binding : undefined;
    const made = { ...run, first, id: this.#runs, spawner: facts.spawner };
    facts.runs.push(binding === undefined ? made : { ...made, binding });
    for (const gone of facts.runs.splice(0, facts.runs.length - RUNS_KEPT)) {
      facts.dropped += 1;
      facts.past ??= [];
      facts.past.push(gone);
      if (facts.past.length > REMEMBERED) facts.past.shift();
    }
  }

  /** The run of `facts`, where given, this serving started and nothing ended yet. */
  #open(facts: Agent | undefined, serving: Serving): Run | undefined {
    const last = facts?.runs.at(-1);
    return last?.end === undefined && last?.serving === serving.number ? last : undefined;
  }

  /** The run of `facts` this serving started that goes on (`goesOn`), where for one the release
   *  parked at a terminal `yield`, the binding that ran it still runs: the stop marks only an open
   *  run, so a parked one reads it off its binding. */
  #goesOn(facts: Agent, serving: Serving): Run | undefined {
    const last = facts.runs.at(-1);
    if (last?.serving !== serving.number || !goesOn(last)) return undefined;
    return last.end === undefined || last.binding?.stoppedAt === undefined ? last : undefined;
  }

  #notify(session: string, agent: string): void {
    for (const listener of this.#listeners) listener(session, agent);
  }
}
