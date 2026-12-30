import { isDeepStrictEqual } from "node:util";
import type {
  ActCheck,
  ActContext,
  ActWrite,
  PreparedAct,
  UndoCheck,
} from "../../lib/act-types.ts";
import { field, stringField } from "../../lib/json.ts";
import { instant, positiveId } from "../deployments/api.ts";
import { packetGateJob } from "../deployments/workflow-job.ts";
import {
  type BoundDeployment,
  changedDeploymentIdentity,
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
  const changed = changedDeploymentIdentity(run, bound);
  if (changed || run.attempt < bound.attempt)
    return { status: "changed", reason: changed ?? "GitHub returned an older workflow attempt." };
  if (run.status !== "waiting")
    return { status: "answered", reason: "The deployment run stopped waiting." };
  const pending = await pendingGate(api, bound.id, bound.environment);
  if (!pending)
    return { status: "answered", reason: "The deployment environment stopped waiting." };
  if (bound.state === "approved") {
    const replacement = await readNewerGate(api, run, bound, "waiting_or_approved", ctx.records);
    if (replacement)
      return {
        status: "changed",
        reason: `GitHub shows a newer run of the judged job. ${replacement.link}`,
      };
    const { job } = await packetGateJob(api, run, bound.environment, true);
    if (
      job?.name !== bound.job.name ||
      (run.attempt === bound.attempt && job.id !== bound.job.id)
    ) {
      return {
        status: "changed",
        reason: "GitHub did not bind the pending environment to the judged job.",
      };
    }
  }
  const write = deploymentWrite(api, bound, bound.state, ctx.text);
  const refreshed = await refreshDeploymentAct(ctx, write, read);
  return refreshed.status === "ready" ? { status: "ready", write } : refreshed;
}

export async function refreshDeploymentAct(
  ctx: ActContext,
  write: ActWrite,
  read: GitHubRead
): Promise<PreparedAct & { observed_attempt?: number }> {
  const { api, bound } = deploymentAct(ctx, read);
  if (!isDeepStrictEqual(write, deploymentWrite(api, bound, bound.state, ctx.text)))
    return { status: "changed", reason: "The prepared deployment request changed." };
  const observed = await currentRun(api, bound.id);
  if (bound.state === "rejected") {
    const refusal = await replacementApproval(ctx, api, observed, bound);
    if (refusal) return refusal;
    const { job } = await packetGateJob(api, observed, bound.environment, true);
    if (
      job?.name !== bound.job.name ||
      (observed.attempt === bound.attempt && job.id !== bound.job.id)
    ) {
      return {
        status: "changed",
        reason: "GitHub did not bind the pending environment to the judged job.",
      };
    }
  }
  const live = await pendingGate(api, bound.id, bound.environment);
  const final = await currentRun(api, bound.id);
  const moved = changedDeploymentIdentity(final, bound);
  if (moved || final.attempt < bound.attempt)
    return { status: "changed", reason: moved ?? "GitHub returned an older workflow attempt." };
  if (observed.attempt !== final.attempt || changedDeploymentIdentity(observed, bound))
    return { status: "changed", reason: "The deployment run changed while GitHub read its gate." };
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
  return { status: "ready", write, observed_attempt: final.attempt };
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
  const history = await gateReviews(api, bound.id, bound.environment);
  const matches = history.filter((review) => exactReview(ctx, review, ctx.text, bound.state));
  const [review] = matches;
  if (matches.length !== 1 || !review) {
    return {
      status: "unknown",
      reason:
        "GitHub did not return one decision by the owner with the exact act text and environment.",
    };
  }
  const observedAttempt = positiveId(field(ctx.entry, "write_observed_attempt"));
  const writeAttempt = observedAttempt ?? bound.attempt;
  const runReceipt = deploymentReceipt(bound, review, run);
  const readBack = runReceipt.read_back;
  if (observedAttempt !== undefined) readBack.write_observed_attempt = observedAttempt;
  const changed = changedDeploymentIdentity(run, bound);
  if (changed || writeAttempt < bound.attempt || run.attempt < bound.attempt) {
    return {
      status: "unknown",
      reason: changed ?? "GitHub did not return the judged deployment run or a later attempt.",
      read_back: readBack,
    };
  }
  const attemptUnknown = {
    status: "confirmed",
    reason:
      "GitHub recorded the decision for the judged run and environment. The write has no attempt condition, and the read-back could not prove which attempt received it.",
    receipt: runReceipt,
  } as const;
  if (run.attempt !== writeAttempt) return attemptUnknown;

  const evidence = await (async () => {
    const gate = await pendingGate(api, bound.id, bound.environment);
    const { job } = await packetGateJob(api, run, bound.environment, Boolean(gate));
    return { job, checked: await currentRun(api, bound.id) };
  })().catch(() => undefined);
  if (!evidence) return attemptUnknown;
  const { checked, job } = evidence;
  const changedDuringRead = changedDeploymentIdentity(checked, bound);
  if (changedDuringRead) {
    return {
      status: "unknown",
      reason: changedDuringRead,
      read_back: { ...readBack, current_run: checked },
    };
  }
  if (checked.attempt !== run.attempt) {
    readBack.current_run = checked;
    return attemptUnknown;
  }
  if (!job) return attemptUnknown;
  if (job.name !== bound.job.name || (run.attempt === bound.attempt && job.id !== bound.job.id)) {
    return {
      status: "unknown",
      reason: "GitHub did not bind the decision to the judged job.",
      read_back: readBack,
    };
  }

  const receipt = deploymentReceipt(bound, review, checked, job);
  if (checked.attempt !== bound.attempt) {
    return {
      status: "confirmed",
      receipt,
      reason: `GitHub recorded the decision on attempt ${checked.attempt}. The judgement named attempt ${bound.attempt}. GitHub accepts the write by run and environment, so a rerun can receive it.`,
    };
  }
  if (bound.state !== "approved") return { status: "confirmed", receipt };

  try {
    const replacement = await readNewerGate(api, checked, bound, "approved", ctx.records);
    if (replacement) {
      receipt.read_back.replacement = replacement.link;
      receipt.read_back.replacement_run = replacement.run;
      receipt.read_back.supersession = "order_unknown";
    }
    const pending = replacement ? await pendingGate(api, bound.id, bound.environment) : undefined;
    const released =
      replacement && !pending ? await releasedJob(api, bound).catch(() => undefined) : undefined;
    const current = await currentRun(api, bound.id);
    if (current.attempt !== checked.attempt || changedDeploymentIdentity(current, bound)) {
      receipt.read_back.current_run = current;
      return {
        status: "confirmed",
        receipt,
        reason: `GitHub recorded the decision on attempt ${checked.attempt}. The run changed during read-back. Its current attempt is ${current.attempt}.`,
      };
    }
    if (!replacement) return { status: "confirmed", receipt };
    receipt.read_back.outcome = pending ? "pending" : released ? "released" : "unavailable";
    if (pending?.owned && pending.eligible && pending.environment.name === bound.environment.name) {
      receipt.read_back.deployment_rejection = "superseded_pending_gate";
      return {
        status: "stale",
        receipt,
        reason: `GitHub showed the original gate pending and a newer approved run of the same job at ${replacement.link}.`,
        undo: deploymentWrite(api, bound, "rejected", reversalComment(ctx)),
      };
    }
    if (released) {
      receipt.read_back.released_job = released;
      const acceptedAt = instant(field(ctx.entry, "write_accepted_at"));
      if (acceptedAt && Date.parse(replacement.run.created) > Date.parse(acceptedAt)) {
        receipt.read_back.supersession = "replacement_created_after_write";
        return { status: "confirmed", receipt };
      }
      return {
        status: "stale",
        receipt,
        reason: `The original job passed its gate before it could be rejected. GitHub shows a newer approved run at ${replacement.link}.`,
      };
    }
    return {
      status: "confirmed",
      receipt,
      reason: `GitHub shows a newer approved run at ${replacement.link}. GitHub could not confirm that the original job can be rejected or that it passed its gate.`,
    };
  } catch (error) {
    receipt.read_back.supersession = "lookup_failed";
    return {
      status: "confirmed",
      receipt,
      reason: `GitHub recorded the original decision. The replacement lookup could not be completed. ${error instanceof Error ? error.message : String(error)}`,
    };
  }
}

export async function refreshDeploymentUndo(ctx: ActContext, write: ActWrite, read: GitHubRead) {
  const { api, bound } = deploymentAct(ctx, read);
  const replacementLink = stringField(ctx.entry.read_back, "replacement");
  if (
    bound.state !== "approved" ||
    field(ctx.entry.read_back, "deployment_rejection") !== "superseded_pending_gate" ||
    field(ctx.entry.read_back, "approved_attempt") !== bound.attempt ||
    !replacementLink ||
    !isDeepStrictEqual(write, deploymentWrite(api, bound, "rejected", reversalComment(ctx)))
  )
    return false;
  const run = await currentRun(api, bound.id);
  if (run.attempt !== bound.attempt || changedDeploymentIdentity(run, bound)) return false;
  const replacement = await readNewerGate(api, run, bound, "approved", ctx.records);
  if (!replacement || replacement.run.id === bound.id || replacement.link !== replacementLink)
    return false;
  const pending = await pendingGate(api, bound.id, bound.environment);
  if (!pending?.owned || !pending.eligible || pending.environment.name !== bound.environment.name)
    return false;
  const { job } = await packetGateJob(api, run, bound.environment, true);
  const final = await currentRun(api, bound.id);
  const live = await pendingGate(api, bound.id, bound.environment);
  return Boolean(
    job?.id === bound.job.id &&
      job.name === bound.job.name &&
      final.attempt === bound.attempt &&
      !changedDeploymentIdentity(final, bound) &&
      live?.owned &&
      live.eligible &&
      live.environment.name === bound.environment.name
  );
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
  const observed = await currentRun(api, bound.id);
  const history = await gateReviews(api, bound.id, bound.environment);
  const run = await currentRun(api, bound.id);
  const matches = history.filter((row) => exactReview(ctx, row, comment, "rejected"));
  const review = matches.length === 1 ? matches[0] : undefined;
  if (!review) return { confirmed: false };
  return {
    confirmed:
      observed.attempt === bound.attempt &&
      run.attempt === bound.attempt &&
      !changedDeploymentIdentity(observed, bound) &&
      !changedDeploymentIdentity(run, bound),
    read_back: {
      review,
      run,
      judged_attempt: bound.attempt,
      write_binding: "run_and_environment",
      attempt_condition: "unsupported",
    },
  };
}
