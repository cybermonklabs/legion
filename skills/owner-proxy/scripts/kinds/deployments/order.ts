import type { Evidence } from "../../lib/judge-stages.ts";
import { type DeploymentReads, deploymentUrl, type Run } from "./api.ts";
import { candidateGate, unreadable } from "./candidate-gate.ts";
import { readDeploymentComparison } from "./compare.ts";
import { deploymentRevision, type GateJob } from "./gate.ts";
import { listNewerRuns, newerRun } from "./order-history.ts";
import { readPreview } from "./preview.ts";
import type { Comparison, DeploymentCandidate, DeploymentRef, Order } from "./rule.ts";
import { packetGateJob } from "./workflow-job.ts";

export { newerRun } from "./order-history.ts";

export async function readOrder(
  api: DeploymentReads,
  run: Run,
  gate: { id: number; name: string; job?: GateJob },
  artifact: string,
  listingApi = api
): Promise<Order> {
  if (!gate.job)
    return {
      status: "unknown",
      reason: "unreadable gate evidence: GitHub did not bind this environment to a job",
    };
  const candidates: DeploymentCandidate[] = [];
  const unread: string[] = [];
  const unknownOrder = (reason: string): Order => ({
    status: "unknown",
    reason,
    ...(candidates.length && { candidates }),
    ...(unread.length && { unread }),
  });
  try {
    const unboundGate =
      "unreadable gate evidence: a possibly newer environment decision could not be ordered or bound to the job and attempt";
    let uncertainty: string | undefined;
    const recordUnknown = (ref: DeploymentRef, reason: string) => {
      candidates.push({ ...ref, reason });
      uncertainty ??= reason;
    };
    const unknownPage = (reason: string) => {
      unread.push(reason);
      uncertainty ??= reason;
    };
    const sorted = await listNewerRuns(listingApi, run, gate, unknownPage, recordUnknown);
    let latest: { run: Run; job: GateJob; sourceJob?: GateJob; eligible: boolean } | undefined;
    for (const candidate of sorted) {
      const decision = await candidateGate(api, candidate, gate);
      if (decision.unread) unread.push(...decision.unread);
      if (decision.state === "none") continue;
      const item = deploymentUrl(api.repository, candidate.id, gate.id);
      const waiting =
        decision.state === "unknown" ? decision.waiting : decision.state === "waiting";
      const proof = await packetGateJob(api, candidate, gate, waiting).catch((error: unknown) => ({
        error: unreadable("newer job evidence", error),
      }));
      if ("error" in proof) {
        recordUnknown(
          { item, revision: deploymentRevision(candidate, gate) },
          decision.state === "unknown" ? `${decision.reason}. ${proof.error}` : proof.error
        );
        continue;
      }
      if (proof.job && proof.job.name !== gate.job.name) continue;
      const ref = { item, revision: deploymentRevision(candidate, gate, proof.job) };
      if (decision.state === "unknown") {
        recordUnknown(ref, decision.reason);
        continue;
      }
      if (!proof.job || newerRun(candidate, run) === undefined) {
        recordUnknown(ref, unboundGate);
        continue;
      }
      if (decision.state === "approved") {
        const unreadableCandidates = candidates.filter(({ reason }) => reason !== undefined);
        return {
          status: "newer",
          replacement: { ...ref, confirmation: "approved", evidence: decision.evidence },
          ...(unread.length && { unread }),
          ...(unreadableCandidates.length && { candidates: unreadableCandidates }),
        };
      }
      candidates.push(ref);
      if (latest === undefined)
        latest = {
          run: candidate,
          job: proof.job,
          sourceJob: proof.sourceJob,
          eligible: decision.eligible,
        };
      else if (newerRun(candidate, latest.run) === undefined) uncertainty ??= unboundGate;
    }
    if (uncertainty) return unknownOrder(uncertainty);
    if (!latest) return { status: "newest", ...(unread.length && { unread }) };
    const item = deploymentUrl(api.repository, latest.run.id, gate.id);
    const revision = deploymentRevision(latest.run, gate, latest.job);
    const unconfirmed = (reason: string, evidence?: readonly Evidence[]): Order => ({
      status: "newer",
      ...(unread.length && { unread }),
      replacement: {
        item,
        revision,
        confirmation: "unconfirmed",
        reason,
        ...(evidence && { evidence }),
      },
    });
    const unreadableReplacement = (reason: string, evidence?: readonly Evidence[]): Order => {
      if (!unread.includes(reason)) unread.push(reason);
      return unconfirmed(reason, evidence);
    };
    if (!latest.eligible)
      return unconfirmed(
        "rule with no clause: the newer gate does not request an eligible review from the owner"
      );
    const preview = await readPreview(api, latest.run, artifact, item);
    if (preview.status !== "readable")
      return unreadableReplacement(
        `unreadable newer preview (${preview.artifact}): ${preview.reason}`
      );
    let comparison: Comparison;
    try {
      const result = await readDeploymentComparison(
        api,
        latest.run,
        { ...gate, job: latest.job },
        preview,
        false
      );
      comparison = result.comparison;
      unread.push(...result.review.readErrors);
    } catch (error) {
      return unreadableReplacement(unreadable("newer run comparison", error));
    }
    if (comparison.status === "incomplete")
      return unreadableReplacement(comparison.reason, comparison.evidence);
    if (comparison.status === "unreviewed")
      return unconfirmed(
        "rule with no clause: the newer preview includes an unreviewed change",
        comparison.evidence
      );
    if (comparison.status === "not_merged")
      return unconfirmed(
        "rule with no clause: the newer run's head is not merged",
        comparison.evidence
      );
    return {
      status: "newer",
      ...(unread.length && { unread }),
      replacement: {
        item,
        revision,
        ...(latest.sourceJob === undefined && {
          sourceRevision: deploymentRevision(latest.run, gate),
        }),
        confirmation: "waiting",
        evidence: comparison.evidence,
      },
    };
  } catch (error) {
    return unknownOrder(unreadable("run order", error));
  }
}
