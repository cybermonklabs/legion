import { LegionActivityRequest } from "@legion/contracts/legion-api";
import type { LegionPaneProgress } from "@legion/pi-shared/test/omp-harness";
import { inSendOrder } from "@legion/pi-shared/test/standin-send-order";

export const ACTIVITY_ROUTE = "/legion/v1/claims/activity";

type ReportingPane = Pick<LegionPaneProgress, "requests" | "turns">;

function activitiesAfter(pane: ReportingPane, turn: number, before?: number) {
  const turns = pane.turns();
  const conversation = new Set(turns);
  const sent = inSendOrder(
    pane.requests,
    (request) => conversation.has(request) || request.path === ACTIVITY_ROUTE
  );
  const request = turns[turn - 1];
  const from = request === undefined ? -1 : sent.indexOf(request);
  if (from < 0) return [];
  let to = sent.length;
  if (before !== undefined) {
    const bound = turns[before - 1];
    if (bound === undefined) {
      throw new Error(`the pane served no turn ${before}, the bound of its wake reports`);
    }
    to = sent.indexOf(bound);
  }
  return sent.slice(from + 1, to).flatMap((later) => {
    if (later.path !== ACTIVITY_ROUTE) return [];
    const { activity } = LegionActivityRequest.parse(later.body);
    return activity === undefined ? [] : [activity];
  });
}

export function wakeReportsAfter(
  pane: ReportingPane,
  turn: number,
  before?: number
): (number | null)[] {
  return activitiesAfter(pane, turn, before).map(({ at, phase }) =>
    phase.nextReminderAt === null ? null : Date.parse(phase.nextReminderAt) - Date.parse(at)
  );
}

export function reminderTimesAfter(
  pane: ReportingPane,
  turn: number,
  before?: number
): (number | null)[] {
  return activitiesAfter(pane, turn, before).map(({ phase }) =>
    phase.nextReminderAt === null ? null : Date.parse(phase.nextReminderAt)
  );
}
