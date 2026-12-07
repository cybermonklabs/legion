/**
 * A sub-owner's launch, which the label's own entry composes (`label-texts.sh launch`, the label's
 * TestRigLaunch), as it composes an owner's: the request, the owner's launch request
 * (`OwnerCasesLaunchRequest`) whose claim is a task's sub-owner's and which names the version of
 * the issue's plan that the label's own `register_plan` route took, and the answer, the owner's
 * launch answer with the agent the claim is of and the text the label starts the sub-owner with.
 * label-features.ts probes it (`subOwners.launch`), and owner-cases.sh's owner_cases_launch gives
 * it to the label for each sub-owner a run starts (owner-cases-run.ts).
 */
import { z } from "zod";
import { OwnerCasesLaunchRequest } from "./deployment-roles";
import { nonEmpty, taskId } from "./record-values";
import { LaunchAnswer, PlanRequest } from "./scored-runs-contracts";

/** The claim of a task's sub-owner: the tree, the issue whose plan holds the task, the role
 * `sub-owner` (`claim.RoleSubOwner`), and the task's id. The label makes the claim's own token
 * from them, and reads the role the sub-owner takes from the task's block (its `owner`). */
export const SubOwnerClaim = z.strictObject({
  tree: nonEmpty,
  issue: nonEmpty,
  role: z.literal("sub-owner"),
  task: taskId,
});
export type SubOwnerClaim = z.infer<typeof SubOwnerClaim>;

/** The launch request of a task's sub-owner: the owner's launch request (the same project, state
 * directory, workspace, daemon, Envoy, NATS, boot token, gh, PATH, repository, instructions,
 * notices, plan guidance of an arm that gives it and roles of a case of B3) with the sub-owner's
 * claim, and `plan`, the version of the issue's plan the label's own `register_plan` route took,
 * as the plan check reads it (PlanRequest), whose block of the claim's task names an `owner`. */
export const SubOwnerLaunchRequest = OwnerCasesLaunchRequest.extend({
  claim: SubOwnerClaim,
  plan: PlanRequest,
}).refine(
  (request) =>
    request.plan.blocks.some(
      (block) =>
        block.type === "plan_task" &&
        block.id === request.claim.task &&
        (block.attributes.owner ?? "") !== ""
    ),
  { path: ["plan"], message: "the plan holds the claim's task, and its block names an owner" }
);
export type SubOwnerLaunchRequest = z.infer<typeof SubOwnerLaunchRequest>;

/** The answer to a sub-owner's launch request: the owner's launch answer, `agent`, the name of the
 * agent the claim is of, the last part of its token, as the label's daemon names the agent of the
 * task's sub-owner (Part E: `plan.SubOwnerAgent`), which the daemon stand-in serves the claim under
 * (owner-cases.sh owner_cases_launch writes it to the stand-in's `--agent-file`), and `task`, the
 * text the label's daemon starts the sub-owner with, its first prompt. A sub-owner's session whose
 * answer names no `task` is refused as a rig error (owner-cases.sh owner_cases_session): the rig
 * sends no notice to start a turn later. */
export const SubOwnerLaunchAnswer = LaunchAnswer.extend({
  agent: nonEmpty,
  task: nonEmpty.optional(),
});
export type SubOwnerLaunchAnswer = z.infer<typeof SubOwnerLaunchAnswer>;
