// What an Oh My Pi session's newest turn pins in the live view, as its records give it: the to-do
// list its runtime last wrote, which leaves once a turn starts after the update that left it
// done, and the subagents whose end that turn took, as `agentStreamPlanDone` and
// `agentStreamSubagentPinned` rule for every runtime.
import {
  type AgentStreamSubagentState,
  agentStreamPlanDone,
  agentStreamSubagentPinned,
} from "@legion/contracts";
import { EMPTY_PLAN, type PlanSnapshot, planSnapshot } from "./omp-tool-kinds";
import { OmpTurns } from "./omp-turns";

/** The pinned list and the newest turn of one session (`OmpAgentStreamTools`). */
export class OmpTurnPins {
  #plan: PlanSnapshot = EMPTY_PLAN;
  readonly #turns = new OmpTurns();
  /** Whether the newest turn started after the newest update of the list. */
  #turnSincePlan = false;

  /** Reads `branch` again from its start: its newest to-do list, and its turns, those behind the
   *  compaction's cut at `liveStart` included, read by what Oh My Pi keeps of them in memory
   *  (`OmpTurns.note`), since the turn the live part is in can have started behind that cut. */
  restore(branch: readonly unknown[], liveStart: number): void {
    this.#plan = EMPTY_PLAN;
    this.#turns.clear();
    this.#turnSincePlan = false;
    let planAt = -1;
    for (let index = branch.length - 1; index >= 0; index -= 1) {
      const snapshot = planSnapshot(branch[index]);
      if (snapshot === undefined) continue;
      this.#plan = snapshot;
      planAt = index;
      break;
    }
    for (let index = 0; index < branch.length; index += 1) {
      if (this.#turns.note(branch[index], index < liveStart)) this.#turnSincePlan = index > planAt;
    }
  }

  /** One journal entry the session appended after those read. */
  entry(raw: unknown): void {
    if (this.#turns.note(raw)) this.#turnSincePlan = true;
    const snapshot = planSnapshot(raw);
    if (snapshot !== undefined) this.updated(snapshot);
  }

  /** A `todo` call's result wrote the list `snapshot`. */
  updated(snapshot: PlanSnapshot): void {
    this.#plan = snapshot;
    this.#turnSincePlan = false;
  }

  /** The list as the `plan` frame pins it: as the runtime last wrote it, empty where it wrote
   *  none, and empty once a turn started after the update that left it done. */
  plan(): PlanSnapshot {
    return this.#turnSincePlan && agentStreamPlanDone(this.#plan.plan) ? EMPTY_PLAN : this.#plan;
  }

  /** When the newest turn started, for the count of the children left out that are still pinned
   *  (`AgentWorkOptions.turnStartedAt`): a turn an `async-result` started at the earliest end
   *  among the children it reports, `endedAt` giving each child's end, so none it reports leaves
   *  the count early; undefined before the first turn. */
  startedAt(endedAt: (id: string) => number | undefined): number | undefined {
    const turn = this.#turns.newest;
    if (turn === undefined) return undefined;
    let at = turn.at;
    for (const id of turn.reported) {
      const end = endedAt(id);
      if (end !== undefined && end < at) at = end;
    }
    return at;
  }

  /** Whether the `subagents` frame pins the child `id` that is in `state`, ended at `endedAt`:
   *  one with no end, one whose end the newest turn took, and one the newest turn's
   *  `async-result` reports, which a batch of results delivers at once
   *  (`buildAsyncResultBatchMessage`, `session/agent-session.ts:4331-4334`), so that turn took
   *  its end however long before the turn it came. */
  pinned(
    id: string,
    child: { readonly endedAt?: number; readonly state: AgentStreamSubagentState }
  ): boolean {
    const turn = this.#turns.newest;
    return agentStreamSubagentPinned(child, turn?.at) || turn?.reported.includes(id) === true;
  }
}
