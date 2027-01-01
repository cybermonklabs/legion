import { isDeepStrictEqual } from "node:util";
import { matchesActText, matchesActWrite, withoutActAttribution } from "../../lib/act-state.ts";
import type {
  ActCheck,
  ActContext,
  ActWrite,
  PreparedAct,
  UndoCheck,
} from "../../lib/act-types.ts";
import { field, stringField } from "../../lib/json.ts";
import { ATTRIBUTION } from "../../lib/judge-verdict.ts";
import { instant, positiveId } from "../deployments/reads.ts";
import { packetGateJob } from "../deployments/workflow-job.ts";
import {
  type BoundDeployment,
  changedDeploymentIdentity,
  currentRun,
  deploymentAct,
  deploymentReceipt,
  deploymentWrite,
  deploymentWriteSourceId,
  matchesDeploymentJob,
  ownerPendingGate,
  pendingGate,
  releasedJob,
} from "./act-deployment-binding.ts";
import { type ReplacementRefusal, replacementApproval } from "./act-deployment-dependency.ts";
import { gateReviews, readNewerGate } from "./act-deployment-order.ts";
import type { GitHubRead } from "./transport.ts";

export { deploymentWriteSourceId };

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
    if (!matchesDeploymentJob(bound, run, job)) {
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
  const observedIdentity = changedDeploymentIdentity(observed, bound);
  if (observedIdentity || observed.attempt < bound.attempt)
    return {
      status: "changed",
      reason: observedIdentity ?? "GitHub returned an older workflow attempt.",
    };
  let refusal: ReplacementRefusal | undefined;
  let probeFailure: { error: unknown } | undefined;
  if (bound.state === "rejected") {
    try {
      const { job } = await packetGateJob(api, observed, bound.environment, true);
      refusal = matchesDeploymentJob(bound, observed, job)
        ? await replacementApproval(ctx, api, observed, bound)
        : {
            status: "changed",
            reason: "GitHub did not bind the pending environment to the judged job.",
          };
    } catch (error) {
      probeFailure = { error };
    }
  }
  const live = await ownerPendingGate(api, bound).catch((error: unknown) => ({ error }));
  const final = await currentRun(api, bound.id);
  const moved = changedDeploymentIdentity(final, bound);
  if (moved || final.attempt < bound.attempt)
    return { status: "changed", reason: moved ?? "GitHub returned an older workflow attempt." };
  if (observed.attempt !== final.attempt)
    return {
      status: "rerun",
      reason: "The deployment attempt changed while GitHub read its gate.",
      observed_attempt: final.attempt,
    };
  if (typeof live !== "boolean") throw live.error;
  if (final.status !== "waiting" || !live) {
    return {
      status: "answered",
      reason: "The judged environment no longer waits for this owner's decision.",
    };
  }
  if (probeFailure) throw probeFailure.error;
  if (refusal) return refusal;
  return { status: "ready", write, observed_attempt: final.attempt };
}

export async function refreshDeploymentRejection(
  ctx: ActContext,
  write: ActWrite,
  read: GitHubRead
): Promise<boolean | Extract<PreparedAct, { status: "rerun" }>> {
  if (ctx.entry.action !== "reject") return false;
  const result = await refreshDeploymentAct(ctx, write, read).catch(() => undefined);
  const earlierAttempt = positiveId(field(ctx.entry, "write_observed_attempt"));
  if (result?.status === "rerun") return result;
  if (result?.status !== "ready" || result.observed_attempt === undefined) return false;
  if (earlierAttempt !== undefined && result.observed_attempt !== earlierAttempt) {
    return {
      status: "rerun",
      reason: "The deployment attempt changed before the final GitHub rejection.",
      observed_attempt: result.observed_attempt,
    };
  }
  const { api, bound } = deploymentAct(ctx, read);
  return ownerPendingGate(api, bound).catch(() => false);
}

function witnessedSuccess(status: unknown): boolean {
  return typeof status === "number" && Number.isInteger(status) && status >= 200 && status < 300;
}

function originalDeploymentWrite(ctx: ActContext) {
  const sourceId = stringField(ctx.entry, "write_source_id");
  const tokenId = stringField(ctx.entry, "token_id").trim();
  if (!sourceId || !tokenId || !witnessedSuccess(ctx.entry.http_status)) return;
  try {
    if (sourceId === deploymentWriteSourceId(ctx)) return { sourceId, tokenId };
  } catch {
    return;
  }
}

function exactReview(
  ctx: ActContext,
  review: Record<string, unknown>,
  text: string,
  state: BoundDeployment["state"]
) {
  return (
    review.state === state &&
    matchesActText(review.comment, text) &&
    Array.isArray(review.environments) &&
    review.environments.length === 1 &&
    stringField(review.user, "login").toLowerCase() === ctx.config.owner.github.toLowerCase()
  );
}

function reversalComment(ctx: ActContext) {
  return `${withoutActAttribution(ctx.text)}\n\nThe owner's proxy rejects this superseded deployment.\n\n${ATTRIBUTION}`;
}

export async function verifyDeploymentAct(ctx: ActContext, read: GitHubRead): Promise<ActCheck> {
  const attribution = originalDeploymentWrite(ctx);
  if (!attribution) {
    return {
      status: "unknown",
      reason:
        "The deployment write has no matching intent marker, token ID and successful response.",
    };
  }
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
  const { sourceId, tokenId } = attribution;
  const runReceipt = deploymentReceipt(bound, sourceId, tokenId, review, run);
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
  const confirmedRunDecision = {
    status: "confirmed",
    reason:
      "GitHub recorded the decision for the judged run and environment. The run still showed the attempt observed before the write, but read-back could not verify the deployment job.",
    receipt: runReceipt,
  } as const;
  const rerunUnknown = {
    status: "unknown",
    reason:
      "GitHub recorded the decision for the judged run and environment, but the run changed attempts and read-back could not prove which attempt received it.",
    read_back: readBack,
  } as const;
  if (run.attempt !== writeAttempt) return rerunUnknown;

  const evidence = await (async () => {
    const gate = await pendingGate(api, bound.id, bound.environment);
    const { job } = await packetGateJob(api, run, bound.environment, Boolean(gate));
    return { job, checked: await currentRun(api, bound.id) };
  })().catch(() => undefined);
  if (!evidence) return confirmedRunDecision;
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
    return rerunUnknown;
  }
  if (!job) return confirmedRunDecision;
  if (!matchesDeploymentJob(bound, run, job)) {
    return {
      status: "unknown",
      reason: "GitHub did not bind the decision to the judged job.",
      read_back: readBack,
    };
  }

  const receipt = deploymentReceipt(bound, sourceId, tokenId, review, checked, job);
  if (observedAttempt !== undefined) receipt.read_back.write_observed_attempt = observedAttempt;
  const confirmed = {
    status: "confirmed",
    receipt,
    ...(checked.attempt !== bound.attempt && {
      reason: `GitHub recorded the decision on attempt ${checked.attempt}. The judgement named attempt ${bound.attempt}. GitHub accepts the write by run and environment, so a rerun can receive it.`,
    }),
  } as const;
  if (bound.state !== "approved") return confirmed;

  try {
    const replacement = await readNewerGate(api, checked, bound, "approved", ctx.records);
    if (replacement) {
      receipt.read_back.replacement = replacement.link;
      receipt.read_back.replacement_run = replacement.run;
      receipt.read_back.replacement_job = replacement.job;
      receipt.read_back.supersession = "order_unknown";
    }
    const pending = replacement ? await pendingGate(api, bound.id, bound.environment) : undefined;
    const released =
      replacement && !pending
        ? await releasedJob(api, bound, checked.attempt, job).catch(() => undefined)
        : undefined;
    const current = await currentRun(api, bound.id);
    if (current.attempt !== checked.attempt || changedDeploymentIdentity(current, bound)) {
      receipt.read_back.current_run = current;
      return {
        status: "confirmed",
        receipt,
        reason: `GitHub recorded the decision on attempt ${checked.attempt}. The run changed during read-back. Its current attempt is ${current.attempt}.`,
      };
    }
    if (!replacement) return confirmed;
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
        return confirmed;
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

export async function refreshDeploymentUndo(
  ctx: ActContext,
  write: ActWrite,
  read: GitHubRead
): Promise<boolean> {
  const { api, bound } = deploymentAct(ctx, read);
  const replacementLink = stringField(ctx.entry.read_back, "replacement");
  const approvedAttempt = positiveId(field(ctx.entry.read_back, "approved_attempt"));
  const approvedJob = field(ctx.entry.read_back, "job");
  if (
    bound.state !== "approved" ||
    !originalDeploymentWrite(ctx) ||
    field(ctx.entry.read_back, "deployment_rejection") !== "superseded_pending_gate" ||
    !approvedAttempt ||
    approvedAttempt < bound.attempt ||
    !replacementLink ||
    !matchesActWrite(
      write,
      deploymentWrite(api, bound, "rejected", reversalComment(ctx)),
      "comment"
    )
  )
    return false;
  const run = await currentRun(api, bound.id);
  if (run.attempt !== approvedAttempt || changedDeploymentIdentity(run, bound)) return false;
  if (!(await ownerPendingGate(api, bound))) return false;
  const { job } = await packetGateJob(api, run, bound.environment, true);
  if (!matchesDeploymentJob(bound, run, job) || !isDeepStrictEqual(job, approvedJob)) return false;
  const replacement = await readNewerGate(api, run, bound, "approved", ctx.records).catch(
    () => undefined
  );
  const expectedRun = field(ctx.entry.read_back, "replacement_run");
  if (
    !replacement ||
    replacement.link !== replacementLink ||
    replacement.run.id !== field(expectedRun, "id") ||
    replacement.run.attempt !== field(expectedRun, "attempt") ||
    replacement.run.head !== field(expectedRun, "head") ||
    replacement.run.workflowFile !== field(expectedRun, "workflowFile") ||
    !isDeepStrictEqual(replacement.job, field(ctx.entry.read_back, "replacement_job"))
  )
    return false;
  const final = await currentRun(api, bound.id);
  const live = await ownerPendingGate(api, bound);
  return final.attempt === approvedAttempt && !changedDeploymentIdentity(final, bound) && live;
}

export async function verifyDeploymentUndo(
  ctx: ActContext,
  write: ActWrite,
  read: GitHubRead
): Promise<UndoCheck> {
  const { api, bound } = deploymentAct(ctx, read);
  const comment = reversalComment(ctx);
  if (
    bound.state !== "approved" ||
    !originalDeploymentWrite(ctx) ||
    !stringField(ctx.entry, "undo_judge_session").trim() ||
    ctx.entry.undo_judge_session !== ctx.entry.session ||
    !stringField(ctx.entry, "undo_token_id").trim() ||
    !witnessedSuccess(ctx.entry.undo_http_status) ||
    !isDeepStrictEqual(write, ctx.entry.undo_write) ||
    !matchesActWrite(write, deploymentWrite(api, bound, "rejected", comment), "comment")
  ) {
    return { confirmed: false };
  }
  const approvedAttempt =
    positiveId(field(ctx.entry.read_back, "approved_attempt")) ?? bound.attempt;
  const observed = await currentRun(api, bound.id);
  const history = await gateReviews(api, bound.id, bound.environment);
  const run = await currentRun(api, bound.id);
  const matches = history.filter((row) => exactReview(ctx, row, comment, "rejected"));
  const review = matches.length === 1 ? matches[0] : undefined;
  if (!review) return { confirmed: false };
  return {
    confirmed:
      observed.attempt === approvedAttempt &&
      run.attempt === approvedAttempt &&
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
