// What this Oh My Pi process's own events say of the sessions it serves and of their subagents'
// runs, kept once for the module: the release binds the extension's factory once for each session
// it runs, a subagent's included (`sdk.ts:2350-2380` at 18.18.6-sami.20261216-034156, the release
// `.omp-pin` names), and a subagent's hooks reach its own binding, never the session's, so these
// facts are shared between the bindings here, keyed by session and agent id.
import type { AgentWorkEnd } from "@legion/pi-shared/agent-work";
import { rememberBounded } from "@legion/pi-shared/bounded-set";
import { fields, text } from "./omp-tool-kinds";

/** The channel of the session's bus the release sends each subagent run's start and end on
 *  (`TASK_SUBAGENT_LIFECYCLE_CHANNEL`, `packages/tui/src/overlays/session-observer-registry.ts:7`;
 *  sent at `task/executor.ts:3233-3244` and `:3615-3626`, and as `failed` for a run lost with its
 *  worker, `thread/executor-routing.ts:76-86`). */
export const TASK_SUBAGENT_LIFECYCLE = "task:subagent:lifecycle";

/** Why the release starts a run (`before_agent_start`'s `reason`, `types.ts:1274-1290`). */
export type OmpRunReason = "prompt" | "wake" | "revive";

/** How a lifecycle frame's end reads: an abort cut the run, which neither completed nor failed on
 *  its own. */
const FRAME_ENDS: Readonly<Record<string, AgentWorkEnd>> = {
  aborted: "incomplete",
  completed: "completed",
  failed: "failed",
};

/** How many calls of one serving, and forgotten subagents of one session, are remembered by id. */
const REMEMBERED = 4_096;

/** One run of a subagent as this process's events gave it. */
export interface OmpLiveRun {
  /** When it started, by its `agent_start` or its start frame; none where only its end was heard. */
  readonly start?: number;
  /** When it ended, by its `agent_end` or its end frame; none while it runs or waits on work. */
  readonly end?: number;
  readonly state?: AgentWorkEnd;
  /** Whether it is the run the subagent's `task` call began, at whose end the release cancels
   *  and reaps every job the subagent owns (`task/executor.ts:5417`, `:5456`, `:5461`); a later
   *  run, a wake turn, reaps none. */
  readonly first: boolean;
  /** Whether it started while the process serves its session now, since its latest
   *  `session_start` or `session_switch`. */
  readonly current: boolean;
}

/** The newest live progress of one of a session's `task` calls, which its journal keeps no entry
 *  of. */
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
  readonly first: boolean;
  /** The serving of its session it started in. */
  readonly serving: number;
}

interface Agent {
  readonly session: string;
  readonly runs: Run[];
  /** The reason the latest `before_agent_start` gave, for the run the next `agent_start` begins. */
  reason?: OmpRunReason;
}

/** One serving of a session by this process: from its `session_start` or `session_switch` on. */
interface Serving {
  readonly number: number;
  /** The session's own calls whose start this serving saw. */
  readonly calls: Set<string>;
  readonly progress: Map<string, OmpLiveProgress>;
  /** The subagents the session's work forgot past its limit, whose facts are let go of. */
  readonly forgotten: Set<string>;
  /** Whether a turn of the session runs. */
  turn: boolean;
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

/** How a run's `agent_end` says it ended, by its last reply's stop. */
function settledEnd(stopReason: unknown): AgentWorkEnd {
  if (stopReason === "error") return "failed";
  return stopReason === "aborted" ? "incomplete" : "completed";
}

/**
 * The facts this process's events gave of the sessions it serves: each serving's start, the
 * session's own calls it saw start and its `task` calls' newest progress, whether a turn runs,
 * and each subagent's runs, from its own binding's `before_agent_start`, `agent_start` and
 * `agent_end` and from the lifecycle frames on its parent's bus. A session's facts go when its
 * view is let go of (`drop`), a subagent's when the session's work forgets it (`forget`).
 */
export class OmpLiveRuns {
  #servings = 0;
  readonly #sessions = new Map<string, Serving>();
  readonly #agents = new Map<string, Agent>();
  /** The session each top-level agent serves, by its registry id. */
  readonly #mains = new Map<string, string>();
  readonly #listeners = new Set<(session: string, agent: string) => void>();

  /** The top-level agent `main` begins serving `session`: its `session_start`, or a
   *  `session_switch` to it. What an earlier serving saw starts no work of this one. */
  begin(session: string, main: string): void {
    if (session === "") return;
    this.#servings += 1;
    this.#sessions.set(session, {
      calls: new Set(),
      forgotten: new Set(),
      number: this.#servings,
      progress: new Map(),
      turn: false,
    });
    this.#mains.set(main, session);
  }

  /** The top-level agent `main` serves `session` now, whose serving already began, or begins with
   *  its first fact: a fresh terminal's session has no id at its `session_start`. */
  serving(session: string, main: string): void {
    this.#serving(session, main);
  }

  /** The session's own call `toolCallId` started. */
  called(session: string, main: string, toolCallId: string): void {
    const serving = this.#serving(session, main);
    if (serving !== undefined) rememberBounded(serving.calls, toolCallId, REMEMBERED);
  }

  /** The newest progress of the session's call `toolCallId`. */
  progressed(session: string, main: string, progress: OmpLiveProgress): void {
    this.#serving(session, main)?.progress.set(progress.toolCallId, progress);
  }

  /** The session's call `toolCallId` returned; its journal holds its result from here on. */
  returned(session: string, toolCallId: string): void {
    this.#sessions.get(session)?.progress.delete(toolCallId);
  }

  /** A turn of the session started, or ended. */
  turn(session: string, main: string, running: boolean): void {
    const serving = this.#serving(session, main);
    if (serving !== undefined) serving.turn = running;
  }

  /** Whether a turn of the session runs. */
  turnRuns(session: string): boolean {
    return this.#sessions.get(session)?.turn === true;
  }

  /** The subagent `agent`'s own binding took its session (`session_start`): its runs are this
   *  process's to report from here on, and no file starts or ends one. */
  bound(agent: { readonly id: string; readonly parentId?: string }): void {
    const facts = this.#agent(agent.id, agent.parentId);
    if (facts !== undefined) this.#notify(facts.session, agent.id);
  }

  /** The subagent `id`'s `before_agent_start`, with the reason of the run it prepares. */
  preparing(id: string, reason: unknown): void {
    const facts = this.#agents.get(id);
    if (facts === undefined) return;
    facts.reason =
      reason === "prompt" || reason === "wake" || reason === "revive" ? reason : undefined;
  }

  /** The subagent `agent`'s `agent_start` at `at`: a run starts, unless one of this serving is
   *  open, which a stop that waited on its work left open. */
  started(agent: { readonly id: string; readonly parentId?: string }, at: number): void {
    const facts = this.#agent(agent.id, agent.parentId);
    const serving = facts === undefined ? undefined : this.#sessions.get(facts.session);
    if (facts === undefined || serving === undefined || this.#open(facts, serving) !== undefined) {
      return;
    }
    facts.runs.push({
      first: facts.reason === undefined ? facts.runs.length === 0 : facts.reason === "prompt",
      serving: serving.number,
      start: at,
    });
    facts.reason = undefined;
    this.#notify(facts.session, agent.id);
  }

  /** The subagent `id`'s `agent_end` at `at`: its run ends, unless the release goes on with it
   *  (`willContinue`, which a stop waiting on its background work also sets,
   *  `agent-session.ts:8811-8817`). */
  settled(
    id: string,
    at: number,
    end: { readonly willContinue?: unknown; readonly stopReason?: unknown }
  ): void {
    const facts = this.#agents.get(id);
    const serving = facts === undefined ? undefined : this.#sessions.get(facts.session);
    if (facts === undefined || serving === undefined || end.willContinue === true) return;
    const open = this.#open(facts, serving);
    if (open === undefined) return;
    open.end = at;
    open.state = settledEnd(end.stopReason);
    this.#notify(facts.session, id);
  }

  /** The subagent `id`'s own binding started or ended a call: its own file holds new records. */
  touched(id: string): void {
    const facts = this.#agents.get(id);
    if (facts !== undefined) this.#notify(facts.session, id);
  }

  /**
   * A lifecycle frame on the bus of the agent `parentId`, at `at`: the start or end of a run of
   * the subagent it names, the one report of a subagent the release runs in a worker thread, whose
   * hooks reach no binding here (`thread/services/integrations.ts:17-21`). A frame of no known
   * shape changes nothing. A run of a subagent whose `task` call this serving saw start, heard
   * first, is the run that call began; an end that comes after the run's `agent_end` is that end.
   */
  frame(parentId: string | undefined, data: unknown, at: number): void {
    const frame = lifecycleFrame(data);
    const facts = frame === undefined ? undefined : this.#agent(frame.id, parentId);
    const serving = facts === undefined ? undefined : this.#sessions.get(facts.session);
    if (frame === undefined || facts === undefined || serving === undefined) return;
    const open = this.#open(facts, serving);
    const first =
      facts.runs.length === 0 &&
      frame.parentToolCallId !== undefined &&
      serving.calls.has(frame.parentToolCallId);
    if (frame.status === "started") {
      if (open !== undefined) return;
      facts.runs.push({ first, serving: serving.number, start: at });
    } else if (open !== undefined) {
      open.end = at;
      open.state = FRAME_ENDS[frame.status];
    } else if (facts.runs.at(-1)?.serving !== serving.number) {
      facts.runs.push({ end: at, first, serving: serving.number, state: FRAME_ENDS[frame.status] });
    } else {
      return;
    }
    this.#notify(facts.session, frame.id);
  }

  /** The runs of the subagent `id` of `session`, oldest first: empty for one whose own binding
   *  took its session but started no run yet, undefined for one no event of this process
   *  reported. */
  runs(session: string, id: string): OmpLiveRun[] | undefined {
    const facts = this.#agents.get(id);
    if (facts?.session !== session) return undefined;
    const now = this.#sessions.get(session)?.number;
    return facts.runs.map(({ end, first, serving, start, state }) => ({
      current: serving === now,
      first,
      ...(start !== undefined && { start }),
      ...(end !== undefined && { end }),
      ...(state !== undefined && { state }),
    }));
  }

  /** Whether the work of `session` under the session's call `rootCall`, and under the subagents
   *  `ids`, is work this serving saw start: that call started, or one of them ran. */
  owned(session: string, ids: readonly string[], rootCall: string | undefined): boolean {
    const serving = this.#sessions.get(session);
    if (serving === undefined) return false;
    if (rootCall !== undefined && serving.calls.has(rootCall)) return true;
    return ids.some((id) => {
      const facts = this.#agents.get(id);
      return facts?.session === session && facts.runs.some((run) => run.serving === serving.number);
    });
  }

  /** The newest progress of each of the session's `task` calls this serving saw that has not
   *  returned yet. */
  progress(session: string): Iterable<OmpLiveProgress> {
    return this.#sessions.get(session)?.progress.values() ?? [];
  }

  /** Lets go of `session`'s facts and its subagents'. */
  drop(session: string): void {
    if (!this.#sessions.delete(session)) return;
    for (const [id, facts] of this.#agents) if (facts.session === session) this.#agents.delete(id);
    for (const [main, served] of this.#mains) if (served === session) this.#mains.delete(main);
  }

  /** The session's work forgot the subagent `id` past its limit: its facts go, and no later fact
   *  of it is kept, one that comes before any other included. */
  forget(session: string, id: string): void {
    const serving = this.#sessions.get(session);
    if (serving === undefined) return;
    if (this.#agents.get(id)?.session === session) this.#agents.delete(id);
    rememberBounded(serving.forgotten, id, REMEMBERED);
  }

  /** Calls `listener` with the session and the subagent of each new fact of a subagent's run,
   *  until the function it answers is called. */
  subscribe(listener: (session: string, agent: string) => void): () => void {
    this.#listeners.add(listener);
    return () => this.#listeners.delete(listener);
  }

  /** The sessions and the subagents the record holds facts of, each sorted. */
  record(): { readonly sessions: readonly string[]; readonly agents: readonly string[] } {
    return { agents: [...this.#agents.keys()].sort(), sessions: [...this.#sessions.keys()].sort() };
  }

  #serving(session: string, main: string): Serving | undefined {
    if (session === "") return undefined;
    if (!this.#sessions.has(session)) this.begin(session, main);
    else this.#mains.set(main, session);
    return this.#sessions.get(session);
  }

  /** The facts of the subagent `id`, spawned by `parentId`: made with the session its spawner
   *  serves, or belongs to; none for one whose session this process serves no longer, or whose
   *  session's work forgot it. */
  #agent(id: string, parentId: string | undefined): Agent | undefined {
    const known = this.#agents.get(id);
    if (known !== undefined) return known;
    if (parentId === undefined) return undefined;
    const session = this.#mains.get(parentId) ?? this.#agents.get(parentId)?.session;
    const serving = session === undefined ? undefined : this.#sessions.get(session);
    if (session === undefined || serving === undefined || serving.forgotten.has(id)) {
      return undefined;
    }
    const made: Agent = { runs: [], session };
    this.#agents.set(id, made);
    return made;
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
