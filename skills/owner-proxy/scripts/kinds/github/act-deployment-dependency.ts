import { isDeepStrictEqual } from "node:util";
import type { ActContext } from "../../lib/act-types.ts";
import { asObject, field, stringField } from "../../lib/json.ts";
import { type DeploymentReads, deploymentUrl, positiveId, type Run } from "../deployments/api.ts";
import { deploymentRevision } from "../deployments/gate.ts";
import { newerRun } from "../deployments/order.ts";
import { packetGateJob } from "../deployments/workflow-job.ts";
import { type BoundDeployment, currentRun, pendingGate } from "./act-deployment-binding.ts";
import { approvalState, gateReviews } from "./act-deployment-order.ts";

export async function replacementApproval(
  ctx: ActContext,
  api: DeploymentReads,
  run: Run,
  bound: BoundDeployment
) {
  const dependency = asObject(ctx.entry.depends_on);
  if (ctx.entry.depends_on !== undefined && !dependency) {
    return { status: "changed", reason: "The judged replacement reference is invalid." } as const;
  }
  const evidence = Array.isArray(ctx.entry.evidence) ? ctx.entry.evidence : [];
  const prefix = `https://github.com/${api.repository}/actions/runs/`;
  const item = dependency
    ? stringField(dependency, "item")
    : evidence
        .map((row) => stringField(row, "link"))
        .find(
          (link) =>
            link !== ctx.entry.item &&
            link.startsWith(prefix) &&
            link.endsWith(`#environment-${bound.environment.id}`)
        );
  if (!item && !dependency) return;
  const id =
    item?.startsWith(prefix) && positiveId(Number(item.slice(prefix.length).split("#", 1)[0]));
  if (!id || item !== deploymentUrl(api.repository, id, bound.environment.id)) {
    return {
      status: "changed",
      reason: "The replacement does not name the same repository and environment.",
    } as const;
  }
  const revision = dependency?.revision;
  const confirmation =
    dependency &&
    ctx.records.findLast(
      (row) =>
        row.kind === "deployments" &&
        row.item === item &&
        isDeepStrictEqual(row.revision, revision) &&
        (row.type === "confirmed" || row.type === "stale_caught")
    );
  if (dependency && (confirmation?.type !== "confirmed" || confirmation.action !== "approve")) {
    return {
      status: "wait",
      reason: "The exact replacement revision has no confirmed approval.",
    } as const;
  }
  const current = await currentRun(api, id);
  if (
    newerRun(current, run) !== true ||
    current.workflowFile !== bound.workflow ||
    (dependency &&
      (current.attempt !== field(revision, "run_attempt") ||
        current.head !== field(revision, "head")))
  ) {
    return {
      status: "changed",
      reason: `The replacement run no longer matches the judgement. ${item}`,
    } as const;
  }
  const pending = await pendingGate(api, id, bound.environment);
  const comment = stringField(field(confirmation?.read_back, "review"), "comment");
  const attempt = positiveId(field(confirmation?.read_back, "approved_attempt"));
  const approved = approvalState(
    await gateReviews(api, id, bound.environment),
    current,
    comment ? { comment, attempt } : undefined
  );
  if (pending && (!comment || approved !== "approved")) {
    return {
      status: "wait",
      reason: `The replacement environment is still pending. ${item}`,
    } as const;
  }
  const { job } = await packetGateJob(api, current, bound.environment, Boolean(pending));
  if (
    job?.name !== bound.job.name ||
    approved !== "approved" ||
    (pending && pending.environment.name !== bound.environment.name) ||
    (dependency &&
      !isDeepStrictEqual(deploymentRevision(current, bound.environment, job), revision))
  ) {
    return {
      status: "changed",
      reason: `GitHub no longer shows approval for the bound replacement job. ${item}`,
    } as const;
  }
  const final = await currentRun(api, id);
  if (final.attempt !== current.attempt || final.head !== current.head) {
    return {
      status: "changed",
      reason: `The replacement changed while GitHub was read. ${item}`,
    } as const;
  }
}
