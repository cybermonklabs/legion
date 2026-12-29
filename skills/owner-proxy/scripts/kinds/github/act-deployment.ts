import { isDeepStrictEqual } from "node:util";
import type {
  ActCheck,
  ActContext,
  ActWrite,
  PreparedAct,
  UndoCheck,
} from "../../lib/act-types.ts";
import { stringField } from "../../lib/json.ts";
import { packetGateJob } from "../deployments/workflow-job.ts";
import {
  type BoundDeployment,
  changedDeploymentReceipt,
  changedRun,
  currentRun,
  deploymentAct,
  deploymentReceipt,
  deploymentWrite,
  pendingGate,
  releasedJob,
} from "./act-deployment-binding.ts";
import { replacementApproval } from "./act-deployment-dependency.ts";
import { gateReviews, readNewerGate } from "./act-deployment-order.ts";
import type { GitHubRead } from "./transport.ts";

export async function prepareDeploymentAct(
  ctx: ActContext,
  read: GitHubRead
): Promise<PreparedAct> {
  const { api, bound } = deploymentAct(ctx, read);
  const run = await currentRun(api, bound.id);
  const changed = changedRun(run, bound);
  if (changed) return { status: "changed", reason: changed };
  if (run.status !== "waiting")
    return { status: "answered", reason: "The deployment run stopped waiting." };
  const pending = await pendingGate(api, bound.id, bound.environment);
  if (!pending)
    return { status: "answered", reason: "The deployment environment stopped waiting." };
  if (bound.state === "approved") {
    const replacement = await readNewerGate(api, run, bound, "waiting_or_approved");
    if (replacement)
      return {
        status: "changed",
        reason: `GitHub shows a newer run of the judged job. ${replacement}`,
      };
  } else {
    const refusal = await replacementApproval(ctx, api, run, bound);
    if (refusal) return refusal;
  }
  const { job } = await packetGateJob(api, run, bound.environment, true);
  const live = await pendingGate(api, bound.id, bound.environment);
  const final = await currentRun(api, bound.id);
  const moved = changedRun(final, bound);
  if (moved) return { status: "changed", reason: moved };
  if (
    final.status !== "waiting" ||
    !live ||
    live.environment.name !== bound.environment.name ||
    !live.owned ||
    !live.eligible
  ) {
    return {
      status: "answered",
      reason: "The judged environment no longer waits for this owner's decision.",
    };
  }
  if (job?.id !== bound.job.id || job.name !== bound.job.name) {
    return {
      status: "changed",
      reason: "GitHub did not bind the pending environment to the judged job.",
    };
  }
  return { status: "ready", write: deploymentWrite(api, bound, bound.state, ctx.text) };
}

function exactReview(
  ctx: ActContext,
  review: Record<string, unknown>,
  text: string,
  state: BoundDeployment["state"]
) {
  return (
    review.state === state &&
    review.comment === text &&
    Array.isArray(review.environments) &&
    review.environments.length === 1 &&
    stringField(review.user, "login").toLowerCase() === ctx.config.owner.github.toLowerCase()
  );
}

function reversalComment(ctx: ActContext) {
  return `${ctx.text}\n\nThe owner's proxy rejects this superseded deployment.`;
}

export async function verifyDeploymentAct(ctx: ActContext, read: GitHubRead): Promise<ActCheck> {
  const { api, bound } = deploymentAct(ctx, read);
  const run = await currentRun(api, bound.id);
  const matchingReviews = async () => {
    const history = await gateReviews(api, bound.id, bound.environment);
    return {
      history,
      matches: history.filter((review) => exactReview(ctx, review, ctx.text, bound.state)),
    };
  };
  const { history, matches } = await matchingReviews();
  const moved = changedRun(run, bound);
  if (moved) return changedDeploymentReceipt(bound, run, matches, moved);
  const [review] = matches;
  if (matches.length !== 1 || !review) {
    return {
      status: "unknown",
      reason:
        "GitHub did not return one decision by the owner with the exact act text and environment.",
    };
  }
  if (review.run_attempt !== undefined && review.run_attempt !== bound.attempt)
    return changedDeploymentReceipt(bound, run, matches, "The review names a different attempt.");
  const initialGate = await pendingGate(api, bound.id, bound.environment);
  const { job } = await packetGateJob(api, run, bound.environment, Boolean(initialGate));
  if (job?.id !== bound.job.id || job.name !== bound.job.name) {
    const current = await currentRun(api, bound.id);
    const changed = changedRun(current, bound);
    if (changed)
      return changedDeploymentReceipt(bound, current, (await matchingReviews()).matches, changed);
    return { status: "unknown", reason: "GitHub did not bind the decision to the judged job." };
  }
  let replacement: string | undefined;
  if (bound.state === "approved") {
    try {
      replacement = await readNewerGate(api, run, bound, "approved");
    } catch (error) {
      return {
        status: "unknown",
        reason: error instanceof Error ? error.message : String(error),
        read_back: deploymentReceipt(bound, review, run, job).read_back,
      };
    }
  }
  const pending = replacement ? await pendingGate(api, bound.id, bound.environment) : undefined;
  const pendingJob = pending
    ? (await packetGateJob(api, run, bound.environment, true).catch(() => undefined))?.job
    : undefined;
  const live =
    pendingJob?.id === bound.job.id && pendingJob.name === bound.job.name
      ? await pendingGate(api, bound.id, bound.environment)
      : undefined;
  const comment = reversalComment(ctx);
  const rejections = history.filter((row) => exactReview(ctx, row, comment, "rejected"));
  const rejected = rejections.length === 1 && rejections[0]?.run_attempt === bound.attempt;
  const released =
    replacement &&
    !live &&
    rejections.length === 0 &&
    (await releasedJob(api, bound).catch(() => undefined));
  const final = await currentRun(api, bound.id);
  const changed = changedRun(final, bound);
  if (changed)
    return changedDeploymentReceipt(bound, final, (await matchingReviews()).matches, changed);
  const receipt = deploymentReceipt(bound, review, final, job);
  if (!replacement) return { status: "confirmed", receipt };
  const reason = `GitHub accepted an approval of a superseded run. The newer run is ${replacement}.`;
  const reviewable =
    live?.environment.name === bound.environment.name && live.owned && live.eligible;
  const outcome = rejected
    ? "rejected"
    : rejections.length
      ? "unconfirmed_rejection"
      : reviewable
        ? "pending"
        : released
          ? "released"
          : "unavailable";
  receipt.read_back = {
    ...receipt.read_back,
    replacement,
    outcome,
    ...(rejections.length > 0 && { observed_rejections: rejections }),
    ...(released && { released_job: released }),
  };
  if (reviewable && rejections.length === 0) {
    return {
      status: "stale",
      receipt,
      reason,
      undo: deploymentWrite(api, bound, "rejected", comment),
    };
  }
  const result = {
    rejected: "GitHub recorded the proxy's rejection.",
    unconfirmed_rejection: "GitHub did not prove a unique rejection of the judged attempt.",
    pending: "The deployment is still pending.",
    unavailable: "GitHub offers no rejection for this gate and did not confirm job release.",
    released: "GitHub shows that the judged job has passed its gate.",
  }[outcome];
  return { status: "stale", receipt, reason: `${reason} ${result}` };
}

export async function verifyDeploymentUndo(
  ctx: ActContext,
  write: ActWrite,
  read: GitHubRead
): Promise<UndoCheck> {
  const { api, bound } = deploymentAct(ctx, read);
  const comment = reversalComment(ctx);
  if (!isDeepStrictEqual(write, deploymentWrite(api, bound, "rejected", comment)))
    return { confirmed: false };
  const history = await gateReviews(api, bound.id, bound.environment);
  const run = await currentRun(api, bound.id);
  const matches = history.filter((row) => exactReview(ctx, row, comment, "rejected"));
  const review = matches.length === 1 ? matches[0] : undefined;
  if (!review) return { confirmed: false };
  return {
    confirmed: review.run_attempt === bound.attempt,
    read_back: deploymentReceipt(bound, review, run).read_back,
  };
}
