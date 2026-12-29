import {
  type DeploymentReads,
  deploymentUrl,
  type Environment,
  environmentOf,
  positiveId,
  type Run,
  rows,
  runOf,
} from "../deployments/api.ts";
import { newerRun } from "../deployments/order.ts";
import { packetGateJob } from "../deployments/workflow-job.ts";
import { type BoundDeployment, currentRun, pendingGate } from "./act-deployment-binding.ts";

export async function gateReviews(api: DeploymentReads, runId: number, gate: Environment) {
  const history = await api.pages(`/actions/runs/${runId}/approvals?per_page=100`);
  return history.filter((review) =>
    rows(review.environments, "deployment review environments")
      .map(environmentOf)
      .some(({ id, name }) => id === gate.id && name === gate.name)
  );
}

export function approvalState(
  reviews: readonly Record<string, unknown>[],
  run: Run,
  confirmedComment?: string
): "approved" | "unknown" | "none" {
  const applicable = reviews.filter(
    ({ run_attempt }) => run_attempt === undefined || positiveId(run_attempt) === run.attempt
  );
  const approvals = applicable.filter(({ state }) => state === "approved");
  if (!approvals.length) return "none";
  if (applicable.some(({ state }) => state === "rejected")) return "unknown";
  return approvals.some((row) =>
    confirmedComment
      ? row.comment === confirmedComment
      : run.attempt === 1 || row.run_attempt === run.attempt
  )
    ? "approved"
    : "unknown";
}

export async function readNewerGate(
  api: DeploymentReads,
  run: Run,
  bound: BoundDeployment,
  selection: "waiting_or_approved" | "approved"
) {
  const query = new URLSearchParams({ created: `>=${run.created}`, per_page: "100" });
  const candidates = (await api.pages(`/actions/runs?${query}`, "workflow_runs", 1000))
    .map(runOf)
    .filter(
      (candidate) =>
        candidate.workflowFile === run.workflowFile && newerRun(candidate, run) !== false
    )
    .sort(
      (a, b) =>
        Date.parse(b.created) - Date.parse(a.created) ||
        (a.workflowId === b.workflowId ? b.number - a.number : 0)
    );
  let newest: Run | undefined;
  for (const candidate of candidates) {
    if (newest && newerRun(newest, candidate) === true) break;
    const current = await currentRun(api, candidate.id);
    if (current.workflowFile !== bound.workflow || newerRun(current, run) === false) continue;
    const pending =
      current.status === "waiting" && (await pendingGate(api, current.id, bound.environment));
    if (
      pending &&
      (selection === "approved" || pending.environment.name !== bound.environment.name)
    )
      continue;
    const approval = pending
      ? "none"
      : approvalState(await gateReviews(api, current.id, bound.environment), current);
    if (!pending && approval === "none") continue;
    const { job } = await packetGateJob(api, current, bound.environment, Boolean(pending));
    if (job && job.name !== bound.job.name) continue;
    if (!job || approval === "unknown" || newerRun(current, run) === undefined || newest) {
      throw new Error(
        "GitHub could not establish the newest run of the judged job and environment."
      );
    }
    newest = current;
  }
  return newest && deploymentUrl(api.repository, newest.id, bound.environment.id);
}
