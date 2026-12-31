import { field, stringField } from "../../lib/json.ts";
import type { Evidence } from "../../lib/judge-stages.ts";
import {
  type DeploymentReads,
  deploymentUrl,
  instant,
  positiveId,
  type Run,
  runOf,
  workflowCursor,
  workflowPage,
} from "./api.ts";
import { candidateGate, unreadable } from "./candidate-gate.ts";
import { readDeploymentComparison } from "./compare.ts";
import { deploymentRevision, type GateJob } from "./gate.ts";
import { readPreview } from "./preview.ts";
import type { Comparison, DeploymentCandidate, DeploymentRef, Order } from "./rule.ts";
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
  const candidates: DeploymentCandidate[] = [];
  const unread: string[] = [];
  const unknownOrder = (reason: string): Order => ({
    status: "unknown",
    reason,
    ...(candidates.length && { candidates }),
    ...(unread.length && { unread }),
  });
  try {
    const query = new URLSearchParams({ created: `>=${run.created}`, per_page: "100" });
    const unboundGate =
      "unreadable gate evidence: a possibly newer environment decision could not be ordered or bound to the job and attempt";
    let uncertainty: string | undefined;
    const recordUnknown = (ref: DeploymentRef, reason: string) => {
      candidates.push({ ...ref, reason });
      uncertainty ??= reason;
    };
    const newer = new Map<number, Run>();
    const repeated = new Set<number>();
    const cursor = workflowCursor();
    const unknownPage = (reason: string) => {
      unread.push(reason);
      uncertainty ??= reason;
    };
    while (cursor.page !== null) {
      const page = await workflowPage(api, `/actions/runs?${query}`, cursor).catch(
        (error: unknown) => {
          unknownPage(unreadable("run order", error));
          return undefined;
        }
      );
      if (!page) break;
      for (const failure of page.failures) unknownPage(`unreadable run order: ${failure}`);
      for (const row of page.entries) {
        try {
          const candidate = runOf(row);
          if (candidate.workflowFile !== run.workflowFile || newerRun(candidate, run) === false)
            continue;
          if (newer.has(candidate.id)) repeated.add(candidate.id);
          else newer.set(candidate.id, candidate);
        } catch (error) {
          const id = positiveId(field(row, "id"));
          const path = stringField(row, "path").split("@", 1)[0];
          const created = instant(field(row, "created_at"));
          if (
            id === run.id ||
            (path && path !== run.workflowFile) ||
            (created && Date.parse(created) < Date.parse(run.created))
          )
            continue;
          const reason = unreadable("run order", error);
          if (id === undefined) {
            unknownPage(reason);
            continue;
          }
          repeated.add(id);
          const attempt = positiveId(field(row, "run_attempt"));
          recordUnknown(
            {
              item: deploymentUrl(api.repository, id, gate.id),
              revision: {
                run_id: id,
                ...(attempt && { run_attempt: attempt }),
                environment_id: gate.id,
                environment: gate.name,
              },
            },
            reason
          );
        }
      }
    }
    for (const id of repeated) {
      if (
        newer.delete(id) &&
        !candidates.some(({ item }) => item === deploymentUrl(api.repository, id, gate.id))
      ) {
        unknownPage(`unreadable run order: GitHub repeated workflow run ${id}`);
      }
    }
    const sorted = [...newer.values()].sort(newestFirst);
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
