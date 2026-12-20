// What this Oh My Pi process's own events say of the sessions it serves and of their subagents'
// runs, kept once for the module: the release binds the extension's factory once for each session
// it runs, a subagent's included (`sdk.ts:2350-2380` at 18.18.6-sami.20261216-034156, the release
// `.omp-pin` names), and a subagent's hooks reach its own binding, never the session's. Each
// binding reports its hooks through a handle of its own (`OmpLiveRuns.bind`), which owns the
// servings it begins and lets go of them as the binding stops. A subagent's facts are kept with
// the serving of the session it belongs to, so they go with that serving: the release names a
// subagent only within the session that holds it (`sdk.ts:3202`, `task/output-manager.ts:135-146`),
// so two sessions this process serves can each have a subagent of one name.
import type { AgentWorkEnd } from "@legion/pi-shared/agent-work";
import { rememberBounded, rememberBoundedEntry } from "@legion/pi-shared/bounded-set";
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
 *  subagent's own for those it spawns (`sdk.ts:3009`). */
export const TASK_SUBAGENT_LIFECYCLE = "task:subagent:lifecycle";

/** The registry id the release gives a top-level session's agent (`sdk.ts:4115-4121`), where the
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

/** How many calls of one binding, and subagents of one session, are remembered by id. */
const REMEMBERED = 4_096;

/** How many of a subagent's newest runs are kept: one per wake turn would grow for good. */
const RUNS_KEPT = 8;

/** How many of a subagent's newest call results its binding heard are kept: one is needed only
 *  until the host appends it to the subagent's session, behind that session's earlier writes. */
const RESULTS_KEPT = 16;

/** One run of a subagent as this process's events gave it. */
export interface OmpLiveRun {
  /** Its place among all the subagent's runs, the oldest kept ones let go of. */
  readonly index: number;
  /** When it started, by its start frame or its `agent_start`; none where only its end was
   *  heard. */
  readonly start?: number;
  /** When it ended, by its `agent_end` or its end frame; none while it runs or waits on work. */
  readonly end?: number;
  readonly state?: AgentWorkEnd;
  /** Whether it is the run the subagent's `task` call began, at whose end the release cancels
   *  and reaps every job the subagent owns (`task/executor.ts:5417`, `:5456`, `:5461`); a later
   *  run, a wake turn, reaps none. */
  readonly first: boolean;
  /** What reported its start: the subagent's own binding (`hook`), or only a lifecycle frame. */
  readonly source: "hook" | "frame";
  /** Whether it started while the process serves its session now, since its latest
   *  `session_start` or `session_switch`. */
  readonly current: boolean;
}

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
  /** The serving of its session it started in. */
  readonly serving: number;
}

interface Agent {
  readonly runs: Run[];
  /** How many of its oldest runs were let go of. */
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
  /** The newest results of its calls its binding heard end, each as the entry its session will
   *  record of it, by call id (`messageEnded`). */
  readonly results: Map<string, unknown>;
}

/** One serving of a session by this process: from its `session_start` or `session_switch` on. */
interface Serving {
  /** The session id it serves under now, which a heal of the id moves (`#serving`). */
  key: string;
  readonly number: number;
  /** The binding whose stop lets go of it. */
  readonly owner: object;
  /** The calls the session's own binding saw start in this serving. */
  readonly calls: Set<string>;
  /** The newest progress of each of the session's own `task` calls that has not returned yet. */
  readonly progress: Map<string, OmpLiveProgress>;
  readonly agents: Map<string, Agent>;
  /** The subagents the session's work forgot past its limit, whose facts are let go of. */
  readonly forgotten: Set<string>;
}

/** The events of one binding of the extension, each hook's own entry: the agent its context
 *  names, the session id the hook reads, and the hook's event. */
export interface OmpLiveBinding {
  /** Its `session_start`; a subagent's binding passes the active branch of its own session. */
  sessionStarted(
    agent: OmpLiveAgent | undefined,
    session: string,
    subagent: boolean,
    entries?: () => readonly unknown[] | undefined
  ): void;
  /** Its `session_before_switch` from `session`, which comes before the release's awaits of the
   *  switch (`session/agent-session.ts:20136-20255`). */
  beforeSwitch(agent: OmpLiveAgent | undefined, session: string): void;
  /** Its `session_switch` to `session` for `reason`: a new serving begins. The session left,
   *  where the release cancelled every job it owns first (`/new`, `/resume`). */
  switched(agent: OmpLiveAgent | undefined, session: string, reason: unknown): string | undefined;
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
    session: string,
    event: {
      readonly willContinue?: unknown;
      readonly messages?: readonly { readonly role?: unknown; readonly stopReason?: unknown }[];
    }
  ): void;
  /** A frame on the binding's own bus (`TASK_SUBAGENT_LIFECYCLE`), at `at`. */
  frame(data: unknown, at: number): void;
  /** Its `message_end` of `message`. The host appends a call's result to the session after the
   *  extensions hear both its `message_end` and the call's `tool_execution_end`, behind the
   *  session's earlier writes (`packages/agent/src/agent-loop.ts:4344-4351`,
   *  `session/agent-session.ts:7148-7153`, `:7205`), so a subagent's call takes its result from
   *  here, and its session's branch only confirms it. */
  messageEnded(agent: OmpLiveAgent | undefined, message: unknown): void;
  /** The binding stopped: every serving it began goes, with its subagents' facts. */
  stop(): void;
}

/** A lifecycle frame's own fields, where it has them; any other value is no frame. The release's
 *  frame carries no time of its own (`SubagentLifecyclePayload`,
 *  `session-observer-registry.ts:23-40`), so a frame is dated as it arrives. */
function lifecycleFrame(
  data: unknown
):
  | { readonly id: string; readonly status: string; readonly parentToolCallId?: string }
  | undefined {
  const frame = fields(data);
  const id = text(frame?.id);
  const status = text(frame?.status);
  if (id === undefined || status === undefined) return undefined;
  if (status !== "started" && !Object.hasOwn(FRAME_ENDS, status)) return undefined;
  const parentToolCallId = text(frame?.parentToolCallId);
  return { id, status, ...(parentToolCallId && { parentToolCallId }) };
}

/** How a run's `agent_end` says it ended, by its last reply's stop, where no end frame judges
 *  it. */
function settledEnd(stopReason: unknown): AgentWorkEnd {
  if (stopReason === "error") return "failed";
  return stopReason === "aborted" ? "incomplete" : "completed";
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
 * (`drop`) or the binding that began its serving stops, a subagent's with its spawner's, when the
 * session's work forgets it (`forget`), or past the record's bound.
 */
export class OmpLiveRuns {
  #servings = 0;
  readonly #sessions = new Map<string, Serving>();
  /** The session each top-level agent serves, by its registry id. */
  readonly #mains = new Map<string, string>();
  readonly #listeners = new Set<(session: string, agent: string) => void>();

  /** A handle for one binding's hooks; `changed` hears of each new fact of a subagent's run or
   *  calls until the binding stops. */
  bind(changed: (session: string, agent: string) => void): OmpLiveBinding {
    const owner = {};
    /** The subagent this binding runs, with the serving of the session it belongs to, which a
     *  heal of that session's id moves to the new id. */
    let sub: { readonly id: string; readonly serving: Serving } | undefined;
    /** The read of its own session's branch this binding handed the record (`sessionStarted`). */
    let ownEntries: (() => readonly unknown[] | undefined) | undefined;
    /** The session a switch is leaving, from its `session_before_switch` to its `session_switch`:
     *  a pass in between that finds the host's new id moves nothing. */
    let leaving: string | undefined;
    /** Whose binding this is, once its `session_start` came: frames before it are of no run this
     *  binding can place. */
    let role: "main" | "sub" | undefined;
    this.#listeners.add(changed);
    /** The subagent with the id its session is served under now, while it is served. */
    const served = (): { readonly id: string; readonly session: string } | undefined =>
      sub !== undefined && this.#sessions.get(sub.serving.key) === sub.serving
        ? { id: sub.id, session: sub.serving.key }
        : undefined;
    const subFacts = (): Agent | undefined =>
      sub !== undefined && served() !== undefined ? sub.serving.agents.get(sub.id) : undefined;
    return {
      agentEnded: (agent, _session, event) => {
        const own = served();
        if (own === undefined || mainOf(agent) !== undefined) return;
        const stopReason = event.messages?.findLast((message) => message.role === "assistant");
        this.#settled(own.session, own.id, Date.now(), event.willContinue, stopReason?.stopReason);
      },
      agentStarted: (agent, session) => {
        const main = mainOf(agent);
        const own = served();
        if (main !== undefined) {
          leaving = undefined;
          this.#serving(session, main, owner);
        } else if (own !== undefined) {
          this.#started(own.session, own.id, Date.now());
        }
      },
      beforeAgentStart: (agent, event) => {
        const facts = mainOf(agent) === undefined ? subFacts() : undefined;
        if (facts !== undefined) facts.reason = text(event.reason);
      },
      beforeSwitch: (agent, session) => {
        if (mainOf(agent) !== undefined) leaving = session;
      },
      frame: (data, at) => {
        if (role === "main") this.#frame(undefined, data, at);
        const own = served();
        if (role === "sub" && own !== undefined) this.#frame(own, data, at);
      },
      messageEnded: (agent, message) => {
        const result = fields(message);
        const facts = mainOf(agent) === undefined ? subFacts() : undefined;
        const own = served();
        const id = text(result?.toolCallId);
        if (result?.role !== "toolResult" || facts === undefined || own === undefined) return;
        if (id === undefined) return;
        const { details, isError, timestamp, toolName } = result;
        const at = typeof timestamp === "number" ? timestamp : Date.now();
        // The entry without the result's output, which only the page draws, from the branch.
        const entry = {
          message: {
            details,
            isError,
            role: "toolResult",
            timestamp: at,
            toolCallId: id,
            toolName,
          },
          timestamp: new Date(at).toISOString(),
          type: "message",
        };
        rememberBoundedEntry(facts.results, id, entry, RESULTS_KEPT);
        this.#notify(own.session, own.id);
      },
      served: (agent, session) => {
        const main = mainOf(agent);
        if (main !== undefined && leaving === undefined) this.#serving(session, main, owner);
      },
      sessionStarted: (agent, session, subagent, entries) => {
        role = subagent ? "sub" : "main";
        if (!subagent) {
          const main = mainOf(agent);
          if (main !== undefined) this.#begin(session, main, owner);
          return;
        }
        if (agent?.kind !== "sub" || agent.id === undefined) return;
        ownEntries = entries;
        sub = this.#bound(agent.id, agent.parentId, entries);
      },
      stop: () => {
        this.#listeners.delete(changed);
        // A disposing session stops its binding (`session/agent-session.ts:10020`) before the
        // release empties its entries (`:10214`, `session/session-manager.ts:9311-9328`), so its
        // records are read from the storage from here on.
        const facts = subFacts();
        if (facts !== undefined && facts.entries === ownEntries) facts.entries = undefined;
        for (const [session, serving] of this.#sessions) {
          if (serving.owner === owner) this.drop(session);
        }
      },
      switched: (agent, session, reason) => {
        const main = mainOf(agent);
        if (main === undefined || reason === undefined) return undefined;
        const left = leaving || this.#mains.get(main);
        leaving = undefined;
        this.#begin(session, main, owner);
        const cancels = reason === "new" || reason === "resume";
        return left !== undefined && left !== session && cancels ? left : undefined;
      },
      toolEnded: (agent, session, { toolCallId }) => {
        const main = mainOf(agent);
        if (main !== undefined) {
          this.#sessions.get(session)?.progress.delete(toolCallId);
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
          const serving = this.#serving(session, main, owner);
          if (serving !== undefined) rememberBounded(serving.calls, toolCallId, REMEMBERED);
          return;
        }
        const facts = subFacts();
        const own = served();
        if (own === undefined || facts === undefined) return;
        rememberBounded(facts.calls, toolCallId, REMEMBERED);
        this.#notify(own.session, own.id);
      },
      toolUpdated: (agent, session, { partialResult, toolCallId, toolName }) => {
        if (toolName !== "task") return;
        const progress = { at: Date.now(), partialResult, toolCallId, toolName };
        const main = mainOf(agent);
        if (main !== undefined) {
          this.#serving(session, main, owner)?.progress.set(toolCallId, progress);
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

  /** The runs of the subagent `id` of `session`, oldest kept first: empty for one whose own
   *  binding took its session but started no run yet, undefined for one no event of this process
   *  reported. */
  runs(session: string, id: string): OmpLiveRun[] | undefined {
    const serving = this.#sessions.get(session);
    const facts = serving?.agents.get(id);
    if (serving === undefined || facts === undefined) return undefined;
    return facts.runs.map(({ end, first, serving: number, source, start, state }, place) => ({
      current: number === serving.number,
      first,
      index: facts.dropped + place,
      source,
      ...(start !== undefined && { start }),
      ...(end !== undefined && { end }),
      ...(state !== undefined && { state }),
    }));
  }

  /** The active branch of the subagent `id`'s own session, read off its binding in this process;
   *  undefined where no binding here reported it. */
  entries(session: string, id: string): readonly unknown[] | undefined {
    return this.#sessions.get(session)?.agents.get(id)?.entries?.();
  }

  /** The newest call results the binding of the subagent `id` of `session` heard end, each as
   *  the entry its session will record of it (`OmpLiveBinding.messageEnded`). */
  results(session: string, id: string): Iterable<unknown> {
    return this.#sessions.get(session)?.agents.get(id)?.results.values() ?? [];
  }

  /** Whether a binding of this process reports the subagent `id`'s own session (`entries`). */
  reported(session: string, id: string): boolean {
    return this.#sessions.get(session)?.agents.get(id)?.entries !== undefined;
  }

  /** Whether the work of `session` under the session's call `rootCall`, and under the subagents
   *  `ids`, is work this serving saw start: that call started, or one of them ran. */
  owned(session: string, ids: readonly string[], rootCall: string | undefined): boolean {
    const serving = this.#sessions.get(session);
    if (serving === undefined) return false;
    if (rootCall !== undefined && serving.calls.has(rootCall)) return true;
    return ids.some(
      (id) => serving.agents.get(id)?.runs.some((run) => run.serving === serving.number) === true
    );
  }

  /** The newest progress of each `task` call of the session's own (`agent` undefined), or of its
   *  subagent `agent`, that this serving saw and that has not returned yet. */
  progress(session: string, agent?: string): Iterable<OmpLiveProgress> {
    const serving = this.#sessions.get(session);
    const progress = agent === undefined ? serving?.progress : serving?.agents.get(agent)?.progress;
    return progress?.values() ?? [];
  }

  /** Lets go of `session`'s facts and its subagents'. */
  drop(session: string): void {
    if (!this.#sessions.delete(session)) return;
    for (const [main, served] of this.#mains) if (served === session) this.#mains.delete(main);
  }

  /** The session's work forgot the subagent `id` past its limit: its facts go with those of every
   *  subagent below it, and no later fact of it is kept, one that comes before any other
   *  included. */
  forget(session: string, id: string): void {
    const serving = this.#sessions.get(session);
    if (serving === undefined) return;
    this.#release(serving, id);
    rememberBounded(serving.forgotten, id, REMEMBERED);
  }

  /** The sessions and the subagents (`session:id`) the record holds facts of, each sorted. */
  record(): { readonly sessions: readonly string[]; readonly agents: readonly string[] } {
    const agents = [...this.#sessions].flatMap(([session, serving]) =>
      [...serving.agents.keys()].map((id) => `${session}:${id}`)
    );
    return { agents: agents.sort(), sessions: [...this.#sessions.keys()].sort() };
  }

  /** The top-level agent `main` begins serving `session` for the binding `owner`: what an
   *  earlier serving saw starts no work of this one. */
  #begin(session: string, main: string, owner: object): Serving | undefined {
    if (session === "") return undefined;
    this.#servings += 1;
    const serving: Serving = {
      agents: new Map(),
      calls: new Set(),
      forgotten: new Set(),
      key: session,
      number: this.#servings,
      owner,
      progress: new Map(),
    };
    this.#sessions.set(session, serving);
    this.#mains.set(main, session);
    return serving;
  }

  /** The serving of `session` by `main`. With none, the serving `main` had goes on under this id,
   *  its calls and subagents with it: the release moves a running session to a new id when
   *  another process takes its file (`session/session-manager.ts:3088`, `:3879-3925`;
   *  `session/agent-session.ts:4654-4659`) and no event reports it. A session no serving went
   *  before, a fresh terminal's whose id comes after its `session_start`, begins one. */
  #serving(session: string, main: string, owner: object): Serving | undefined {
    if (session === "") return undefined;
    const previous = this.#mains.get(main);
    const moved = previous === undefined ? undefined : this.#sessions.get(previous);
    if (!this.#sessions.has(session) && previous !== session && moved !== undefined) {
      this.#sessions.delete(previous ?? "");
      this.#sessions.set(session, moved);
      moved.key = session;
    }
    const serving = this.#sessions.get(session) ?? this.#begin(session, main, owner);
    this.#mains.set(main, session);
    return serving;
  }

  /** The subagent `id`, spawned by `parentId`, bound its own session: the session it belongs to,
   *  the one its spawner serves or belongs to; none where this process serves neither. */
  #bound(
    id: string,
    parentId: string | undefined,
    entries: (() => readonly unknown[] | undefined) | undefined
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
    if (entries !== undefined) facts.entries = entries;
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
      this.#push(facts, {
        first:
          facts.runs.length === 0 &&
          facts.dropped === 0 &&
          (facts.reason === undefined || facts.reason === "prompt"),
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
   *  waiting on its background work also sets, `agent-session.ts:8811-8817`). */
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
    if (open === undefined) return;
    open.end = at;
    open.state = settledEnd(stopReason);
    this.#notify(session, id);
  }

  /**
   * A lifecycle frame at `at` on the bus of the binding of `sub`, or of the session's own: the
   * start or end of a run of the subagent it names, the one report of a subagent the release runs
   * in a worker thread, whose hooks reach no binding here (`thread/services/integrations.ts:
   * 17-21`). An end frame after the run's `agent_end` gives the release's judgment of that run,
   * its end keeping the hook's time. A frame of a subagent the record does not know makes its
   * facts only where its `task` call is one the frame's binding started in this serving, so a late
   * frame of an earlier serving's subagent lands nowhere; one of no known shape changes nothing.
   * The run a `task` call of the spawner began is the first.
   */
  #frame(
    sub: { readonly id: string; readonly session: string } | undefined,
    data: unknown,
    at: number
  ): void {
    const frame = lifecycleFrame(data);
    if (frame === undefined) return;
    const session = sub?.session ?? this.#framedSession(frame);
    const serving = session === undefined ? undefined : this.#sessions.get(session);
    if (session === undefined || serving === undefined) return;
    const calls = sub === undefined ? serving.calls : serving.agents.get(sub.id)?.calls;
    const named = frame.parentToolCallId !== undefined && calls?.has(frame.parentToolCallId);
    const known = serving.agents.get(frame.id);
    const facts = known ?? (named === true ? this.#agent(session, frame.id, sub?.id) : undefined);
    if (facts === undefined) return;
    const open = this.#open(facts, serving);
    const last = facts.runs.at(-1);
    if (frame.status === "started") {
      if (open !== undefined) return;
      this.#push(facts, {
        first: facts.runs.length === 0 && facts.dropped === 0 && named === true,
        framedEnd: false,
        serving: serving.number,
        source: "frame",
        start: at,
      });
    } else if (open !== undefined) {
      open.end = at;
      open.state = FRAME_ENDS[frame.status];
      open.framedEnd = true;
    } else if (last?.serving === serving.number && !last.framedEnd) {
      last.state = FRAME_ENDS[frame.status];
      last.framedEnd = true;
    } else if (last?.serving !== serving.number) {
      this.#push(facts, {
        end: at,
        first: facts.runs.length === 0 && facts.dropped === 0 && named === true,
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

  /** The session a frame on a session's own bus is of: the one whose serving saw its `task` call
   *  start, else the one that knows its subagent. */
  #framedSession(frame: {
    readonly id: string;
    readonly parentToolCallId?: string;
  }): string | undefined {
    const call = frame.parentToolCallId;
    for (const [session, serving] of this.#sessions) {
      if (call !== undefined && serving.calls.has(call)) return session;
    }
    for (const [session, serving] of this.#sessions) {
      if (serving.agents.has(frame.id)) return session;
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
      dropped: 0,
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

  /** Lets go of the facts of the subagent `id` of `serving` and of every subagent below it. */
  #release(serving: Serving, id: string): void {
    serving.agents.delete(id);
    for (const [below, facts] of serving.agents) {
      if (facts.spawner === id) this.#release(serving, below);
    }
  }

  /** Adds `run` to the runs of `facts`, letting go of the oldest past `RUNS_KEPT`. */
  #push(facts: Agent, run: Run): void {
    facts.runs.push(run);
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
