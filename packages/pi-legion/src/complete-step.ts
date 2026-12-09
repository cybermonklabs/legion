import {
  LegionCompleteStepRequest,
  LegionIssueRecordResponse,
  type LegionPhase,
  legionReviewedCommit,
} from "@legion/contracts/legion-api";
import { type DaemonRestartRetry, type LegionDaemonClient, retryWhileDaemonRestarts } from "@legion/pi-shared/daemon-client";
import type { HandoffRecordFields, HandoffReport, HandoffReporter } from "@legion/pi-shared/handoff-record";
import { type ClaimCapability, mintClaimGrant } from "@legion/pi-shared/legion-phase-ops";
import { newestOwnerStep } from "./owner-step-notice";

const roleAt: Readonly<Partial<Record<LegionPhase, string>>> = {
  planning: "planner", implementing: "implementer", testing: "tester", reviewing: "reviewer", accepting: "acceptance", retro: "implementer",
};

/** Captures task/run and report evidence once. A restart renews only the grant. */
export async function completeOwnerStep(
  client: LegionDaemonClient,
  claim: ClaimCapability,
  reporter: HandoffReporter,
  input: Readonly<Record<string, unknown>>,
  entries: readonly unknown[],
  restart: DaemonRestartRetry,
): Promise<Record<string, never>> {
  const issue = input.issue;
  const step = input.step;
  if (issue !== claim.issue) throw new Error(`complete_step reports only this architect's own issue ${claim.issue}`);
  if (typeof step !== "number" || !Number.isSafeInteger(step) || step < 0) throw new Error("complete_step requires step, a whole number from 0 (retro) or 1 (first step)");
  if (input.task !== undefined && (typeof input.task !== "string" || input.task.trim() === "")) throw new Error("complete_step's task is the nonblank task id its owner-step names");
  if (input.run !== undefined && (typeof input.run !== "number" || !Number.isSafeInteger(input.run) || input.run < 0)) throw new Error("complete_step's run is a whole number from 0, as its owner-step names");
  const told = newestOwnerStep(entries, issue, step);
  const task = input.task ?? told?.task;
  const run = input.run ?? told?.run;
  if (task === undefined || run === undefined) throw new Error("complete_step requires task and run from the owner-step notice; nothing was sent");
  if (input.commit !== undefined && !legionReviewedCommit.safeParse(input.commit).success) throw new Error("complete_step's commit is the full lower-case SHA you read; nothing was sent");
  let phase: LegionPhase | undefined = LegionIssueRecordResponse.shape.completionPhase
    .unwrap()
    .options.find((value) => value === told?.phase);
  let role = told?.role ?? (phase === undefined ? undefined : roleAt[phase]);
  if (step !== 0 && (phase === "reviewing" || phase === "accepting") && input.commit === undefined) {
    throw new Error("complete_step of a review step requires commit, the SHA you reviewed; it never reads a later workspace head");
  }
  // An unknown acted role captures every possible writer before the daemon read.
  // A known review keeps the explicit reviewed commit, never a later workspace head.
  const captured = step === 0 || phase === "accepting" || (phase !== undefined && role === undefined)
    ? undefined
    : await reporter(phase === undefined ? undefined : role);
  let record: HandoffRecordFields | undefined = phase === undefined ? undefined : {
    phase, completionPhase: phase, ...(phase === "step" ? { stepRole: role } : {}),
  };
  if (phase === undefined && step !== 0) {
    const answer = await retryWhileDaemonRestarts("complete_step", () => client.record(issue, { claim: claim.claimToken }), restart);
    if (answer === undefined) throw new Error(`the daemon has no record of ${issue}`);
    record = answer;
    phase = answer.completionPhase ?? answer.phase;
    role = phase === "step" ? answer.stepRole : roleAt[phase];
  }
  let report: HandoffReport = {};
  if (step !== 0 && phase !== undefined && record !== undefined) {
    if (phase === "reviewing" || phase === "accepting") {
      if (typeof input.commit !== "string") throw new Error("complete_step of a review step requires commit, the SHA you reviewed; it never reads a later workspace head");
      if (phase === "reviewing" && role !== undefined && captured !== undefined) report = await captured(record, role);
      report = { ...report, commit: input.commit };
    } else if (role !== undefined && captured !== undefined) {
      report = await captured(record, role);
      if (phase === "step" && typeof input.commit === "string") report = { ...report, commit: input.commit };
      else if (input.commit !== undefined) throw new Error("this step reports its handoff commit; leave commit out");
    }
  }
  const body = LegionCompleteStepRequest.parse({
    grantId: "not-minted", issue, step, task, run,
    summary: input.summary, ...report,
    ...(input.verdict === undefined ? {} : { verdict: input.verdict }),
    ...(input.return_to === undefined ? {} : { returnTo: input.return_to }),
    ...(input.plan_rating === undefined ? {} : { planRating: input.plan_rating }),
    ...(input.plan_reason === undefined ? {} : { planReason: input.plan_reason }),
  });
  await retryWhileDaemonRestarts("complete_step", async () => client.completeStep({ ...body, grantId: await mintClaimGrant(client, claim) }), restart);
  return {};
}
