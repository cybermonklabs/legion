import { matchesActText } from "../../lib/act-state.ts";
import type { ProxyEntry } from "../../lib/entry.ts";
import { field, stringField } from "../../lib/json.ts";
import {
  deploymentUrl,
  type Environment,
  environmentOf,
  workflowCursor,
  workflowPage,
} from "../deployments/api.ts";
import type { GateJob } from "../deployments/gate.ts";
import { newerRun } from "../deployments/order.ts";
import { type DeploymentReads, positiveId, type Run, rows, runOf } from "../deployments/reads.ts";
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
  confirmed?: { comment: string; attempt?: number; owner?: string }
): "approved" | "unknown" | "none" {
  const approvals = reviews.filter(({ state }) => state === "approved");
  if (!approvals.length) return "none";
  if (reviews.some(({ state }) => state === "rejected")) return "unknown";
  if (
    confirmed &&
    !approvals.some(
      ({ comment, user }) =>
        matchesActText(comment, confirmed.comment) &&
        (!confirmed.owner || stringField(user, "login").toLowerCase() === confirmed.owner)
    )
  )
    return "unknown";
  return run.attempt === 1 || confirmed?.attempt === run.attempt ? "approved" : "unknown";
}

function recordedApproval(
  records: readonly ProxyEntry[],
  item: string,
  current: Run,
  environment: Environment
) {
  const receipt = records.findLast((record) => {
    if (record.kind !== "deployments" || record.item !== item) return false;
    if (record.type !== "confirmed" && record.type !== "stale_caught") return false;
    const run = field(record.read_back, "run");
    return (
      field(run, "id") === current.id &&
      field(run, "attempt") === current.attempt &&
      field(run, "head") === current.head &&
      field(run, "workflowFile") === current.workflowFile
    );
  });
  if (receipt?.type !== "confirmed" || receipt.action !== "approve") return;
  const env = field(receipt.read_back, "environment");
  const review = field(receipt.read_back, "review");
  const comment = stringField(review, "comment");
  const owner = stringField(field(review, "user"), "login").toLowerCase();
  const job = field(receipt.read_back, "job");
  const jobId = positiveId(field(job, "id"));
  const jobName = stringField(job, "name");
  if (
    field(receipt.read_back, "approved_attempt") === current.attempt &&
    field(env, "id") === environment.id &&
    field(env, "name") === environment.name &&
    field(review, "state") === "approved" &&
    comment &&
    owner &&
    jobId &&
    jobName
  ) {
    return { comment, owner, attempt: current.attempt, jobId, jobName };
  }
}

export async function readNewerGate(
  api: DeploymentReads,
  run: Run,
  bound: BoundDeployment,
  selection: "waiting_or_approved" | "approved",
  records: readonly ProxyEntry[]
) {
  const query = new URLSearchParams({ created: `>=${run.created}`, per_page: "100" });
  const cursor = workflowCursor();
  const runs: Run[] = [];
  while (cursor.page !== null) {
    const { entries, failures } = await workflowPage(api, `/actions/runs?${query}`, cursor);
    if (failures[0]) throw new Error(failures[0]);
    runs.push(...entries.map(runOf));
  }
  const candidates = runs
    .filter(
      (candidate) =>
        candidate.workflowFile === run.workflowFile && newerRun(candidate, run) !== false
    )
    .sort(
      (a, b) =>
        Date.parse(b.created) - Date.parse(a.created) ||
        (a.workflowId === b.workflowId ? b.number - a.number : 0)
    );
  let newest: { run: Run; job: GateJob } | undefined;
  for (const candidate of candidates) {
    if (newest && newerRun(newest.run, candidate) === true) break;
    const current = await currentRun(api, candidate.id);
    if (current.workflowFile !== bound.workflow || newerRun(current, run) === false) continue;
    const pending = await pendingGate(api, current.id, bound.environment);
    if (
      pending &&
      (selection === "approved" || pending.environment.name !== bound.environment.name)
    )
      continue;
    const link = deploymentUrl(api.repository, current.id, bound.environment.id);
    const recorded = recordedApproval(records, link, current, bound.environment);
    const approval = pending
      ? "none"
      : approvalState(await gateReviews(api, current.id, bound.environment), current, recorded);
    if (!pending && approval === "none") continue;
    const { job } = await packetGateJob(api, current, bound.environment, Boolean(pending));
    if (!pending && recorded && (recorded.jobId !== job?.id || recorded.jobName !== job?.name)) {
      throw new Error("GitHub did not confirm the job named by the replacement receipt.");
    }
    if (
      selection === "approved" &&
      job?.name === bound.job.name &&
      approval === "approved" &&
      ((await pendingGate(api, current.id, bound.environment)) ||
        approvalState(await gateReviews(api, current.id, bound.environment), current, recorded) !==
          "approved")
    ) {
      throw new Error("GitHub changed a possible replacement approval while its job was read.");
    }
    const final = await currentRun(api, current.id);
    if (
      final.attempt !== current.attempt ||
      final.head !== current.head ||
      final.workflowFile !== current.workflowFile
    ) {
      throw new Error("GitHub changed a possible replacement run while its gate was read.");
    }
    if (job && job.name !== bound.job.name) continue;
    if (!job || approval === "unknown" || newerRun(current, run) === undefined || newest) {
      throw new Error(
        "GitHub could not establish the newest run of the judged job and environment."
      );
    }
    newest = { run: final, job };
  }
  if (newest)
    return { ...newest, link: deploymentUrl(api.repository, newest.run.id, bound.environment.id) };
}
