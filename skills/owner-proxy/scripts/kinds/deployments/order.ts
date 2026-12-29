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
import type { Comparison, DeploymentCandidate, Order } from "./rule.ts";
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
): Promise<"approved" | "none" | { reason: string }> {
  const history = await api.pages(`/actions/runs/${run.id}/approvals?per_page=100`);
  const decisions = history.filter((review) =>
    rows(review.environments, "deployment review environments").some(
      (env) => environmentOf(env).id === environmentId
    )
  );
  if (!decisions.some(({ state }) => state === "approved")) return "none";
  if (decisions.some(({ state }) => state !== "approved"))
    return {
      reason:
        "unreadable approval evidence: GitHub returned conflicting approval decisions for the newer environment",
    };
  if (run.attempt !== 1)
    return {
      reason: "unreadable approval evidence: GitHub did not bind approval to the newer run attempt",
    };
  return "approved";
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
  const provenCandidates: DeploymentCandidate[] = [];
  const unknownOrder = (reason: string): Order => ({
    status: "unknown",
    reason,
    ...(provenCandidates.length && { candidates: provenCandidates }),
  });
  try {
    const query = new URLSearchParams({ created: `>=${run.created}`, per_page: "100" });
    const newer = (await api.pages(`/actions/runs?${query}`, "workflow_runs", 1000))
      .map(runOf)
      .filter(
        (candidate) =>
          candidate.workflowFile === run.workflowFile && newerRun(candidate, run) !== false
      )
      .sort(newestFirst);
    const unboundGate =
      "unreadable gate evidence: a possibly newer environment decision could not be ordered or bound to the job and attempt";
    let uncertainty: string | undefined;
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
      if (!proof.job || newerRun(candidate, run) === undefined) {
        uncertainty ??= unboundGate;
        continue;
      }
      const item = deploymentUrl(api.repository, candidate.id, gate.id);
      const revision = deploymentRevision(candidate, gate, proof.job);
      if (typeof approval === "object") {
        provenCandidates.push({ item, revision, reason: approval.reason });
        uncertainty ??= approval.reason;
        continue;
      }
      provenCandidates.push({ item, revision });
      if (approval === "approved")
        return { status: "newer", replacement: { item, revision, confirmation: "approved" } };
      if (latest === undefined)
        latest = {
          run: candidate,
          job: proof.job,
          sourceJob: proof.sourceJob,
          eligible: pending?.owned === true && pending.eligible,
        };
      else if (newerRun(candidate, latest.run) === undefined) uncertainty ??= unboundGate;
    }
    if (uncertainty) return unknownOrder(uncertainty);
    if (!latest) return { status: "newest" };
    const item = deploymentUrl(api.repository, latest.run.id, gate.id);
    const revision = deploymentRevision(latest.run, gate, latest.job);
    const unconfirmed = (reason: string): Order => ({
      status: "newer",
      replacement: {
        item,
        revision,
        confirmation: "unconfirmed",
        reason,
      },
    });
    if (!latest.eligible)
      return unconfirmed(
        "rule with no clause: the newer gate does not request an eligible review from the owner"
      );
    const preview = await readPreview(api, latest.run, artifact, item);
    if (preview.status !== "readable")
      return unconfirmed(`unreadable newer preview (${preview.artifact}): ${preview.reason}`);
    let comparison: Comparison;
    try {
      ({ comparison } = await readDeploymentComparison(
        api,
        latest.run,
        { ...gate, job: latest.job },
        preview,
        false
      ));
    } catch (error) {
      return unconfirmed(
        `unreadable newer run comparison: ${error instanceof Error ? error.message : String(error)}`
      );
    }
    if (comparison.status === "incomplete") return unconfirmed(comparison.reason);
    if (comparison.status === "unreviewed")
      return unconfirmed("rule with no clause: the newer preview includes an unreviewed change");
    if (comparison.status === "not_merged")
      return unconfirmed("rule with no clause: the newer run's head is not merged");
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
    return unknownOrder(
      `unreadable run order: ${error instanceof Error ? error.message : String(error)}`
    );
  }
}
