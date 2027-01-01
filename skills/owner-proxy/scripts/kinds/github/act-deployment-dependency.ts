import { isDeepStrictEqual } from "node:util";
import type { ActContext } from "../../lib/act-types.ts";
import { asObject, field, stringField } from "../../lib/json.ts";
import { deploymentUrl } from "../deployments/api.ts";
import { deploymentRevision } from "../deployments/gate.ts";
import { newerRun } from "../deployments/order.ts";
import { type DeploymentReads, positiveId, type Run } from "../deployments/reads.ts";
import { packetGateJob } from "../deployments/workflow-job.ts";
import { type BoundDeployment, currentRun, pendingGate } from "./act-deployment-binding.ts";
import { approvalState, gateReviews, readNewerGate } from "./act-deployment-order.ts";

export type ReplacementRefusal = { status: "changed" | "wait"; reason: string };

export async function replacementApproval(
  ctx: ActContext,
  api: DeploymentReads,
  run: Run,
  bound: BoundDeployment
): Promise<ReplacementRefusal | undefined> {
  const dependency = asObject(ctx.entry.depends_on);
  if (ctx.entry.depends_on !== undefined && !dependency) {
    return { status: "changed", reason: "The judged replacement reference is invalid." } as const;
  }
  const supersession = Array.isArray(ctx.entry.supersession) ? ctx.entry.supersession : [];
  const reference =
    dependency ?? asObject(supersession.find((row) => field(row, "confirmation") === "approved"));
  const evidence = Array.isArray(ctx.entry.evidence) ? ctx.entry.evidence : [];
  const prefix = `https://github.com/${api.repository}/actions/runs/`;
  const item = reference
    ? stringField(reference, "item")
    : evidence
        .map((row) => stringField(row, "link"))
        .find(
          (link) =>
            link !== ctx.entry.item &&
            link.startsWith(prefix) &&
            link.endsWith(`#environment-${bound.environment.id}`)
        );
  if (!item && !reference) return;
  const id =
    item?.startsWith(prefix) && positiveId(Number(item.slice(prefix.length).split("#", 1)[0]));
  if (!id || item !== deploymentUrl(api.repository, id, bound.environment.id)) {
    return {
      status: "changed",
      reason: "The replacement does not name the same repository and environment.",
    } as const;
  }
  const revision = reference?.revision;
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
    (reference &&
      (current.attempt !== field(revision, "run_attempt") ||
        current.head !== field(revision, "head")))
  ) {
    return {
      status: "changed",
      reason: `The replacement run no longer matches the judgement. ${item}`,
    } as const;
  }
  const latest = await readNewerGate(api, run, bound, "approved", ctx.records);
  if (latest && latest.run.id !== id && newerRun(latest.run, current) !== false) {
    return {
      status: "changed",
      reason: `The judged replacement is no longer the latest approved run. ${latest.link}`,
    } as const;
  }
  const pending = await pendingGate(api, id, bound.environment);
  const review = field(confirmation?.read_back, "review");
  const comment = stringField(review, "comment");
  const attempt = positiveId(field(confirmation?.read_back, "approved_attempt"));
  const owner = stringField(field(review, "user"), "login").toLowerCase();
  const confirmed = comment
    ? { comment, attempt, owner: owner || ctx.config.owner.github.toLowerCase() }
    : undefined;
  const approved = approvalState(await gateReviews(api, id, bound.environment), current, confirmed);
  if (pending && (!comment || approved !== "approved")) {
    return {
      status: "wait",
      reason: `The replacement environment is still pending. ${item}`,
    } as const;
  }
  const { job } = await packetGateJob(api, current, bound.environment, Boolean(pending));
  const live = await pendingGate(api, id, bound.environment);
  if (
    job?.name !== bound.job.name ||
    approved !== "approved" ||
    (live !== undefined &&
      (!confirmed || !pending || live.environment.name !== bound.environment.name)) ||
    (reference && !isDeepStrictEqual(deploymentRevision(current, bound.environment, job), revision))
  ) {
    return {
      status: "changed",
      reason: `GitHub no longer shows approval for the bound replacement job. ${item}`,
    } as const;
  }
  const latestApproval = approvalState(
    await gateReviews(api, id, bound.environment),
    current,
    confirmed
  );
  const final = await currentRun(api, id);
  if (
    latestApproval !== "approved" ||
    final.attempt !== current.attempt ||
    final.head !== current.head ||
    final.workflowFile !== current.workflowFile
  ) {
    return {
      status: "changed",
      reason: `The replacement changed while GitHub was read. ${item}`,
    } as const;
  }
}
