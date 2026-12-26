import {
  type AgentStreamSubagentState,
  agentStreamPlanDone,
  agentStreamSubagentPinned,
} from "@legion/contracts";
import { EMPTY_PLAN, type PlanSnapshot, planSnapshot } from "./omp-tool-kinds";
import { OmpTurns } from "./omp-turns";

export class OmpTurnPins {
  #plan: PlanSnapshot = EMPTY_PLAN;
  readonly #turns = new OmpTurns();
  #turnSincePlan = false;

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

  entry(raw: unknown): void {
    if (this.#turns.note(raw)) this.#turnSincePlan = true;
    const snapshot = planSnapshot(raw);
    if (snapshot !== undefined) this.updated(snapshot);
  }

  updated(snapshot: PlanSnapshot): void {
    this.#plan = snapshot;
    this.#turnSincePlan = false;
  }

  plan(): PlanSnapshot {
    return this.#turnSincePlan && agentStreamPlanDone(this.#plan.plan) ? EMPTY_PLAN : this.#plan;
  }

  turnStartedAt(): number | undefined {
    return this.#turns.newest?.at;
  }

  pinned(
    id: string,
    child: { readonly endedAt?: number | undefined; readonly state: AgentStreamSubagentState }
  ): boolean {
    const turn = this.#turns.newest;
    return agentStreamSubagentPinned(child, turn?.at) || turn?.reported.includes(id) === true;
  }
}
