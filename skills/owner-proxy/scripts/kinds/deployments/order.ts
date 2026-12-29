import {
  type DeploymentReads,
  deploymentUrl,
  environmentOf,
  pendingEnvironments,
  type Run,
  rows,
  runOf,
} from "./api.ts";
import { readDeploymentComparison } from "./compare.ts";
import { deploymentRevision, type GateJob } from "./gate.ts";
import { readPreview } from "./preview.ts";
import type { Order } from "./rule.ts";
import { packetGateJob } from "./workflow-job.ts";

export function newerRun(candidate: Run, current: Run): boolean | undefined {
  if (candidate.id === current.id) return false;
  const created = Date.parse(candidate.created) - Date.parse(current.created);
  if (created !== 0) return created > 0;
  if (candidate.workflowId === current.workflowId && candidate.number !== current.number) {
    return candidate.number > current.number;
  }
  return undefined;
}

function newestFirst(a: Run, b: Run): number {
  return (
    Date.parse(b.created) - Date.parse(a.created) ||
    (a.workflowId === b.workflowId ? b.number - a.number : 0)
  );
}

async function approvalState(
  api: DeploymentReads,
  run: Run,
  environmentId: number
): Promise<"approved" | "unknown" | "none"> {
  const history = await api.pages(`/actions/runs/${run.id}/approvals?per_page=100`);
  const decisions = history.filter((review) =>
    rows(review.environments, "deployment review environments").some(
      (env) => environmentOf(env).id === environmentId
    )
  );
  if (!decisions.some(({ state }) => state === "approved")) return "none";
  return run.attempt === 1 && decisions.every(({ state }) => state === "approved")
    ? "approved"
    : "unknown";
}

export async function readOrder(
  api: DeploymentReads,
  run: Run,
  gate: { id: number; name: string; job?: GateJob },
  artifact: string
): Promise<Order> {
  if (!gate.job)
    return {
      status: "unknown",
      reason: "unreadable gate evidence: GitHub did not bind this environment to a job",
    };
  try {
    const query = new URLSearchParams({ created: `>=${run.created}`, per_page: "100" });
    const newer = (await api.pages(`/actions/runs?${query}`, "workflow_runs", 1000))
      .map(runOf)
      .filter(
        (candidate) =>
          candidate.workflowFile === run.workflowFile && newerRun(candidate, run) !== false
      )
      .sort(newestFirst);
    let uncertain = false;
    let latest: { run: Run; job: GateJob; sourceJob?: GateJob; eligible: boolean } | undefined;
    for (const candidate of newer) {
      const pending =
        candidate.status === "waiting"
          ? (await pendingEnvironments(api, candidate.id)).find(
              ({ environment }) => environment.id === gate.id && environment.name === gate.name
            )
          : undefined;
      const approval = pending ? "none" : await approvalState(api, candidate, gate.id);
      if (!pending && approval === "none") continue;
      const proof = await packetGateJob(api, candidate, gate, pending !== undefined);
      if (proof.job && proof.job.name !== gate.job.name) continue;
      if (!proof.job || newerRun(candidate, run) === undefined || approval === "unknown") {
        uncertain = true;
        continue;
      }
      const item = deploymentUrl(api.repository, candidate.id, gate.id);
      const revision = deploymentRevision(candidate, gate, proof.job);
      if (approval === "approved")
        return { status: "newer", replacement: { item, revision, confirmation: "approved" } };
      if (latest === undefined)
        latest = {
          run: candidate,
          job: proof.job,
          sourceJob: proof.sourceJob,
          eligible: pending?.owned === true && pending.eligible,
        };
      else if (newerRun(candidate, latest.run) === undefined) uncertain = true;
    }
    if (uncertain)
      return {
        status: "unknown",
        reason:
          "unreadable gate evidence: a possibly newer environment decision could not be bound to the job and attempt",
      };
    if (!latest) return { status: "newest" };
    const item = deploymentUrl(api.repository, latest.run.id, gate.id);
    if (!latest.eligible) return { status: "newer" };
    const preview = await readPreview(api, latest.run, artifact, item);
    if (preview.status !== "readable") return { status: "newer" };
    const { comparison } = await readDeploymentComparison(
      api,
      latest.run,
      { ...gate, job: latest.job },
      preview,
      false
    );
    if (comparison.status !== "covered") return { status: "newer" };
    return {
      status: "newer",
      replacement: {
        item,
        revision: deploymentRevision(latest.run, gate, latest.sourceJob),
        confirmation: "waiting",
        evidence: comparison.evidence,
      },
    };
  } catch (error) {
    return {
      status: "unknown",
      reason: `unreadable run order: ${error instanceof Error ? error.message : String(error)}`,
    };
  }
}
