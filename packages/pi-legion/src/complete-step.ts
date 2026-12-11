import {
  LegionCompleteStepRequest,
  LegionIssueRecordResponse,
  type LegionPhase,
  legionPlanRatingLoneField,
  legionReviewedCommit,
} from "@legion/contracts/legion-api";
import {
  type DaemonRestartRetry,
  type LegionDaemonClient,
  retryWhileDaemonRestarts,
} from "@legion/pi-shared/daemon-client";
import type {
  HandoffRecordFields,
  HandoffReport,
  HandoffReporter,
} from "@legion/pi-shared/handoff-record";
import {
  type ClaimCapability,
  CompleteStepFields,
  mintClaimGrant,
  planRatingLoneRefusal,
} from "@legion/pi-shared/legion-phase-ops";
import { newestOwnerStep } from "./owner-step-notice";

/** The role the place of each phase runs as where a step of the owner's can stand, so the report
 * carries what a completion by that role would carry; at the retro the implementer. At `step` the
 * role is the issue's `stepRole`, or the one its owner-step notice names; every other phase runs no
 * step of the owner's. */
const roleAt: Readonly<Partial<Record<LegionPhase, string>>> = {
  planning: "planner",
  implementing: "implementer",
  testing: "tester",
  reviewing: "reviewer",
  accepting: "acceptance",
  retro: "implementer",
};

/** The phases whose step of the owner's is of the type review: its report names the commit the
 * owner reviewed, never one read from the workspace, which can move under the agent. */
const reviews = (phase: LegionPhase): boolean => phase === "reviewing" || phase === "accepting";

const REVIEW_COMMIT_REQUIRED =
  "complete_step of a review step names the commit you reviewed (commit): the daemon records it as the commit the step's next run reads from, and this tool takes none from the workspace, which can move under you. Nothing was sent";

/** The refusal of a commit the agent names at a place of the owner's outside the review phases and
 * `step`, whose report names the commit its handoff record and its workspace name. */
const commitNotTaken = (phase: string): string =>
  `complete_step of a step of the phase ${phase} reports the commit handoff_complete would report there, the head its handoff record names or the commit the workspace stands on, and takes none of yours: send it again without commit. Nothing was sent`;

/** Whether the report of the place a phase and its role name refuses a commit the agent names: a
 * place of the owner's outside the review phases and `step`, the retro's among them. A phase that
 * runs no step of the owner's (held among them) names no role, and the daemon answers its report. */
const refusesCommit = (phase: LegionPhase, role: string | undefined): boolean =>
  role !== undefined && !reviews(phase) && phase !== "step";

/** The phases a daemon's record names as the one a completion is of (`completionPhase`): an
 * owner-step notice's phase is read as one of them, and any other is no phase. */
const COMPLETION_PHASES = LegionIssueRecordResponse.shape.completionPhase.unwrap().options;

/** Posts the owner's report of a step of its own (`complete_step`). Every field is checked before
 * anything is read. The report is built once and a restart renews only the grant: where
 * a matching owner-step notice names the step's phase and role, from evidence captured at the call
 * before any daemon read; where no matching notice names them, from evidence captured at the call
 * and selected by the issue's record. The implementer's step at implementing reads the issue's
 * record after the capture too, for the pull request it holds: a pull request merged on a branch
 * GitHub deleted makes its head the round's commit (`handoff-record.ts`'s deleted-branch exception).
 * A named commit is refused before any read where the place refuses one and is known without the
 * record (the retro, step 0, or a notice's phase), and after the record read but before any grant
 * otherwise. */
export async function completeOwnerStep(
  client: LegionDaemonClient,
  claim: ClaimCapability,
  reporter: HandoffReporter,
  input: Readonly<Record<string, unknown>>,
  entries: readonly unknown[],
  restart: DaemonRestartRetry
): Promise<Record<string, never>> {
  const issue = input.issue;
  const step = input.step;
  if (typeof issue !== "string" || issue.trim() === "")
    throw new Error(
      `complete_step requires issue, ${claim.issue}, the issue this session is the architect of`
    );
  if (issue !== claim.issue)
    throw new Error(
      `complete_step reports a step of ${claim.issue}, the issue this session is the architect of. ${issue}'s steps are its own architect's`
    );
  if (typeof step !== "number" || !Number.isSafeInteger(step) || step < 0)
    throw new Error("complete_step requires step, a whole number from 0 (retro) or 1 (first step)");
  if (input.task !== undefined && (typeof input.task !== "string" || input.task.trim() === ""))
    throw new Error("complete_step's task is the nonblank task id its owner-step names");
  if (
    input.run !== undefined &&
    (typeof input.run !== "number" || !Number.isSafeInteger(input.run) || input.run < 0)
  )
    throw new Error("complete_step's run is a whole number from 0, as its owner-step names");
  if (typeof input.summary !== "string" || input.summary === "") {
    throw new Error(
      "complete_step requires summary, what the step did, in one or more characters. Nothing was sent"
    );
  }
  if (input.verdict !== undefined && input.verdict !== "pass" && input.verdict !== "fail") {
    throw new Error("complete_step's verdict is pass or fail. Nothing was sent");
  }
  const named = legionReviewedCommit.optional().safeParse(input.commit);
  if (!named.success) {
    throw new Error(
      "complete_step's commit is the commit you name, 40 lower-case hexadecimal characters as GitHub spells a head. Nothing was sent"
    );
  }
  const commit = named.data;
  const fields = CompleteStepFields.safeParse(input);
  if (!fields.success)
    throw new Error(fields.error.issues.map((problem) => problem.message).join("; "));
  if (fields.data.return_to !== undefined && input.verdict !== "fail") {
    throw new Error(
      "complete_step names return_to without the verdict fail. Only the report of a step that failed names the step its task returns to. Send it again without return_to"
    );
  }
  const lone = legionPlanRatingLoneField(fields.data.plan_rating, fields.data.plan_reason);
  if (lone !== undefined) throw new Error(planRatingLoneRefusal("complete_step", lone));
  const told = newestOwnerStep(entries, issue, step, {
    ...(typeof input.task === "string" ? { task: input.task } : {}),
    ...(typeof input.run === "number" ? { run: input.run } : {}),
  });
  const task = input.task ?? told?.task;
  const run = input.run ?? told?.run;
  if (task === undefined || run === undefined) {
    throw new Error(
      `complete_step names the run it reports by its task and its run, which the step's owner-step notice names (its ownerStep's task and starts), and no owner-step of step ${step} of ${issue}${
        input.task !== undefined || input.run !== undefined ? " for the task or run you named" : ""
      } reached this session: give task and run as that notice names them. Nothing was sent`
    );
  }
  // The retro (step 0) reports its rating and no commit.
  if (step === 0 && commit !== undefined) throw new Error(commitNotTaken("retro"));
  // A place that takes no commit of the agent's refuses one, and a review step refuses its report
  // without the commit it reviewed.
  const refuseCommitAt = (phase: LegionPhase, role: string | undefined): void => {
    if (commit !== undefined && refusesCommit(phase, role)) throw new Error(commitNotTaken(phase));
    if (reviews(phase) && commit === undefined) throw new Error(REVIEW_COMMIT_REQUIRED);
  };
  let phase: LegionPhase | undefined = COMPLETION_PHASES.find((value) => value === told?.phase);
  let role = told?.role ?? (phase === undefined ? undefined : roleAt[phase]);
  if (step !== 0 && phase !== undefined) refuseCommitAt(phase, role);
  let record: HandoffRecordFields | undefined =
    phase === undefined
      ? undefined
      : {
          phase,
          completionPhase: phase,
          ...(phase === "step" ? { stepRole: role } : {}),
        };
  // The record is read where no notice names the phase, and for the implementer's step at
  // implementing, whose report reads the pull request the record holds.
  const readsRecord =
    step !== 0 && (phase === undefined || (phase === "implementing" && role === "implementer"));
  // The capture comes before the daemon read. Where the notice names the phase and its record is
  // read no further, the reporter is given the record the notice stands for and reports at once.
  // With no notice, a named commit is used only at reviewing, so only the reviewer's evidence is
  // captured; with neither, every role's. A known review keeps the explicit reviewed commit, never
  // a later workspace head, and a step at `step` that names its commit reads nothing.
  const captured =
    step === 0 ||
    phase === "accepting" ||
    (phase === "step" && commit !== undefined) ||
    (phase !== undefined && role === undefined)
      ? undefined
      : await reporter(
          phase === undefined ? (commit === undefined ? undefined : "reviewer") : role,
          readsRecord ? undefined : record
        );
  if (readsRecord) {
    const answer = await retryWhileDaemonRestarts(
      "complete_step",
      () => client.record(issue, { claim: claim.claimToken }),
      restart
    );
    if (answer === undefined) throw new Error(`the daemon has no record of ${issue}`);
    if (record === undefined) {
      record = answer;
      phase = answer.completionPhase ?? answer.phase;
      role = phase === "step" ? answer.stepRole : roleAt[phase];
      refuseCommitAt(phase, role);
    } else {
      record = { ...record, pullRequest: answer.pullRequest };
    }
  }
  let report: HandoffReport = {};
  if (step !== 0 && phase !== undefined && record !== undefined) {
    if (reviews(phase)) {
      if (phase === "reviewing" && role !== undefined && captured !== undefined)
        report = await captured(record, role);
      report = { ...report, commit };
    } else if (phase === "step" && commit !== undefined) {
      report = { commit };
    } else if (role !== undefined && captured !== undefined) {
      report = await captured(record, role);
    } else if (commit !== undefined) {
      // No place of the owner's stands here: the daemon answers the report, naming where the task
      // stands.
      report = { commit };
    }
  }
  const body = LegionCompleteStepRequest.parse({
    grantId: "not-minted",
    issue,
    step,
    task,
    run,
    summary: input.summary,
    ...report,
    ...(input.verdict === undefined ? {} : { verdict: input.verdict }),
    ...(input.return_to === undefined ? {} : { returnTo: input.return_to }),
    ...(input.plan_rating === undefined ? {} : { planRating: input.plan_rating }),
    ...(input.plan_reason === undefined ? {} : { planReason: input.plan_reason }),
  });
  await retryWhileDaemonRestarts(
    "complete_step",
    async () => client.completeStep({ ...body, grantId: await mintClaimGrant(client, claim) }),
    restart
  );
  return {};
}
