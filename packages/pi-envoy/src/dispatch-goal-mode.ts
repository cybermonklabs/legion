import type { GoalModeRequest, SessionGoalModes } from "@legion/pi-shared/pi-types";

type Transition = boolean | "busy";

export interface GoalHost {
  readonly sessionId: string;
  readonly modes: SessionGoalModes;
  current(): boolean;
  branch(): readonly unknown[];
  entries(): readonly unknown[];
  append(customType: string, data: unknown): void;
  retry(): Promise<void>;
}

interface LocalEnd {
  readonly session_id: string;
  readonly host_goal_id: string;
  readonly kind: "complete" | "drop";
}

interface Dependencies {
  openGoal(host: GoalHost, id: string): Promise<{ id: string; objective: string } | undefined>;
  report(host: GoalHost, id: string, end: LocalEnd): Promise<void>;
  warn(error: unknown): void;
}

const BINDING = "dispatch-native-goal";
const LOCAL_END = "dispatch-native-goal-end";
const LOCAL_END_RECORDED = "dispatch-native-goal-end-recorded";

function fields(value: unknown): Record<string, unknown> | undefined {
  return typeof value === "object" && value !== null
    ? (value as Record<string, unknown>)
    : undefined;
}

function hostGoalId(host: GoalHost): string | undefined {
  // The mode API does not expose the native ID. The host writes it as part of each goal mode change.
  const branch = host.branch();
  for (let i = branch.length - 1; i >= 0; i--) {
    const entry = fields(branch[i]);
    if (entry?.type !== "mode_change") continue;
    if (entry.mode !== "goal" && entry.mode !== "goal_paused") return undefined;
    const id = fields(fields(entry.data)?.goal)?.id;
    return typeof id === "string" ? id : undefined;
  }
}

function goalRecord(entry: unknown, type: string, sessionId: string) {
  const row = fields(entry);
  if (row?.type !== "custom" || row.customType !== type) return undefined;
  const data = fields(row.data);
  if (
    data?.session_id === sessionId &&
    typeof data.goal_id === "string" &&
    typeof data.host_goal_id === "string"
  ) {
    return { id: data.goal_id, native: data.host_goal_id };
  }
}

function binding(host: GoalHost, native: string | undefined) {
  if (native === undefined) return undefined;
  const entries = host.entries();
  for (let i = entries.length - 1; i >= 0; i--) {
    const held = goalRecord(entries[i], BINDING, host.sessionId);
    if (held?.native === native) return held;
  }
}

function suppressed(host: GoalHost, id: string): boolean {
  return host.entries().some((entry) => goalRecord(entry, LOCAL_END, host.sessionId)?.id === id);
}

export class DispatchGoalMode {
  readonly #deps: Dependencies;
  #tail: Promise<unknown> = Promise.resolve();
  #reportTail: Promise<void> = Promise.resolve();
  #dropping: { readonly sessionId: string; readonly native: string } | undefined;

  constructor(deps: Dependencies) {
    this.#deps = deps;
  }

  #queue<T>(work: () => Promise<T>): Promise<T> {
    const result = this.#tail.then(work);
    this.#tail = result.catch(() => undefined);
    return result;
  }

  retryReports(host: GoalHost): Promise<void> {
    const result = this.#reportTail.then(() => this.#reportOwedEnds(host));
    this.#reportTail = result.catch(() => undefined);
    return result;
  }

  ready(host: GoalHost): Promise<Transition> {
    void this.retryReports(host).catch(this.#deps.warn);
    return this.#queue(() => this.#restoreMode(host, false));
  }

  async #reportOwedEnds(host: GoalHost): Promise<void> {
    if (!host.current()) return;
    const owed = new Map<string, LocalEnd>();
    for (const entry of host.entries()) {
      const end = goalRecord(entry, LOCAL_END, host.sessionId);
      if (end !== undefined) {
        const kind = fields(fields(entry)?.data)?.kind;
        if (kind === "complete" || kind === "drop") {
          owed.set(end.id, { session_id: host.sessionId, host_goal_id: end.native, kind });
        }
      } else {
        const recorded = goalRecord(entry, LOCAL_END_RECORDED, host.sessionId);
        if (recorded !== undefined) owed.delete(recorded.id);
      }
    }
    let firstFailure: { error: unknown } | undefined;
    for (const [id, end] of owed) {
      if (!host.current()) break;
      try {
        await this.#deps.report(host, id, end);
        if (host.current()) host.append(LOCAL_END_RECORDED, { ...end, goal_id: id });
      } catch (error) {
        firstFailure ??= { error };
      }
    }
    if (firstFailure !== undefined) throw firstFailure.error;
  }

  async #set(host: GoalHost, request: GoalModeRequest): Promise<Transition> {
    if (!host.current()) return false;
    const result = await host.modes.set(request);
    if (!host.current()) return false;
    if (result.ok) return result.changed;
    if (result.code === "busy") return "busy";
    this.#deps.warn(result.message);
    return false;
  }

  async #resume(host: GoalHost, id: string, native: string): Promise<Transition> {
    if (hostGoalId(host) !== native || suppressed(host, id)) return false;
    const result = await this.#set(host, { mode: "goal", action: "resume" });
    if (result === "busy") return result;
    return (
      host.current() &&
      hostGoalId(host) === native &&
      !suppressed(host, id) &&
      host.modes.getState().goal.status === "active"
    );
  }

  async #drop(host: GoalHost, native: string): Promise<Transition> {
    this.#dropping = { sessionId: host.sessionId, native };
    try {
      return await this.#set(host, { mode: "goal", action: "drop" });
    } finally {
      this.#dropping = undefined;
    }
  }

  async #restoreMode(host: GoalHost, startup: boolean): Promise<Transition> {
    if (!host.current()) return false;
    const held = binding(host, hostGoalId(host));
    if (held === undefined) return false;
    // A host can exit after journaling completion but before it removes the native mode and tool.
    if (suppressed(host, held.id)) return this.#drop(host, held.native);
    if (!startup && host.modes.getState().goal.status === "active") return false;
    if ((await this.#deps.openGoal(host, held.id)) === undefined || !host.current()) return false;
    return this.#resume(host, held.id, held.native);
  }

  async restore(host: GoalHost): Promise<void> {
    void this.retryReports(host).catch(this.#deps.warn);
    // A startup retry has no relay frame. Leave the mode queue free while the host restores it.
    while (host.current()) {
      if ((await this.#queue(() => this.#restoreMode(host, true))) !== "busy") return;
      await host.retry();
    }
  }

  start(host: GoalHost, id: string): Promise<Transition> {
    return this.#queue(async () => {
      if (!host.current() || suppressed(host, id)) return false;
      const goal = await this.#deps.openGoal(host, id);
      if (goal?.id !== id || !host.current()) return false;
      const held = binding(host, hostGoalId(host));
      if (held?.id === id) return this.#resume(host, id, held.native);
      if (host.modes.getState().goal.status !== "inactive") {
        if (held === undefined) return false;
        // Dispatch now holds a different goal for this session. Its start can arrive before the
        // old goal's stop; only replace a mode this plugin previously bound to Dispatch.
        const stopped = await this.#drop(host, held.native);
        if (stopped !== true) return stopped;
      }
      if (
        !host.current() ||
        suppressed(host, id) ||
        host.modes.getState().goal.status !== "inactive"
      )
        return false;
      const started = await this.#set(host, {
        mode: "goal",
        action: "enter",
        objective: goal.objective,
      });
      if (started !== true) return started;
      const native = hostGoalId(host);
      if (native === undefined) {
        throw new Error("Oh My Pi entered goal mode without a recorded goal ID");
      }
      host.append(BINDING, { session_id: host.sessionId, goal_id: id, host_goal_id: native });
      return true;
    });
  }

  end(host: GoalHost, id: string, { movedAway = false } = {}): Promise<Transition> {
    return this.#queue(async () => {
      if (!host.current()) return false;
      const held = binding(host, hostGoalId(host));
      if (held?.id !== id) return false;
      // Redelivery can put the old move-away after the goal has already moved back.
      if (movedAway && (await this.#deps.openGoal(host, id)) !== undefined) return false;
      if (!host.current() || hostGoalId(host) !== held.native) return false;
      return this.#drop(host, held.native);
    });
  }

  async updated(
    host: GoalHost,
    goal: { readonly id: string; readonly status: string }
  ): Promise<void> {
    if (!host.current() || (goal.status !== "complete" && goal.status !== "dropped")) return;
    if (this.#dropping?.sessionId === host.sessionId && this.#dropping.native === goal.id) return;
    const held = binding(host, goal.id);
    if (held === undefined || suppressed(host, held.id)) return;
    const end: LocalEnd = {
      session_id: host.sessionId,
      host_goal_id: goal.id,
      kind: goal.status === "complete" ? "complete" : "drop",
    };
    // Record this before the network call so a restart cannot re-enter the local goal.
    host.append(LOCAL_END, { ...end, goal_id: held.id });
    await this.retryReports(host);
  }
}
