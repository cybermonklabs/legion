import { LegionActivityRequest } from "@legion/contracts/legion-api";
import type { LegionPaneProgress } from "@legion/pi-shared/test/omp-harness";

export const ACTIVITY_ROUTE = "/legion/v1/claims/activity";

type ReportingPane = Pick<LegionPaneProgress, "requests" | "turns">;

export function activitiesAfter(pane: ReportingPane, turn: number) {
  const turns = pane.turns();
  const request = turns[turn - 1];
  const from = request === undefined ? -1 : pane.requests.indexOf(request);
  if (from < 0) throw new Error(`the pane served no turn ${turn}`);
  return pane.requests
    .slice(from + 1)
    .flatMap((later) =>
      later.path === ACTIVITY_ROUTE ? [LegionActivityRequest.parse(later.body).activity] : []
    );
}
