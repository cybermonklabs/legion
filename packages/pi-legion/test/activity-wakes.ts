import { LegionActivityRequest } from "@legion/contracts/legion-api";
import type { LegionPaneProgress } from "@legion/pi-shared/test/omp-harness";

export const ACTIVITY_ROUTE = "/legion/v1/claims/activity";

export function wakeReportsAfter(
  pane: Pick<LegionPaneProgress, "requests" | "turns">,
  turn: number,
  before?: number
): (number | null)[] {
  const turns = pane.turns();
  const request = turns[turn - 1];
  const from = request === undefined ? -1 : pane.requests.indexOf(request);
  if (from < 0) return [];
  let to = pane.requests.length;
  if (before !== undefined) {
    const bound = turns[before - 1];
    if (bound === undefined) {
      throw new Error(`the pane served no turn ${before}, the bound of its wake reports`);
    }
    to = pane.requests.indexOf(bound);
  }
  return pane.requests.slice(from + 1, to).flatMap((later) => {
    if (later.path !== ACTIVITY_ROUTE) return [];
    const { at, phase } = LegionActivityRequest.parse(later.body).activity;
    return [
      phase.nextReminderAt === null ? null : Date.parse(phase.nextReminderAt) - Date.parse(at),
    ];
  });
}
