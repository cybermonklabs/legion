/**
 * A sub-owner's launch, which the label's own entry composes (`label-texts.sh launch`, the label's
 * TestRigLaunch), as it composes an owner's: the request, the owner's launch request
 * (`OwnerCasesLaunchRequest`) whose claim is a task's sub-owner's and which names the version of
 * the issue's plan that the label's own `register_plan` route took, and the answer, the owner's
 * launch answer with the text the label starts the sub-owner with. label-features.ts probes it
 * (`subOwners.launch`), and owner-cases.sh's owner_cases_launch gives it to the label for each
 * sub-owner a run starts (owner-cases-run.ts).
 */
import { z } from "zod";
import { OwnerCasesLaunchRequest } from "./deployment-roles";
import { taskId } from "./owner-cases-contracts";
import { nonEmpty } from "./record-values";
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

/** The answer to a sub-owner's launch request: the owner's launch answer, and `task`, the text the
 * label's daemon starts the sub-owner with, its first prompt. A label that starts a sub-owner with
 * a notice instead publishes that notice (`published`) and answers no `task`, and the sub-owner's
 * session then waits for the notice's turn. */
export const SubOwnerLaunchAnswer = LaunchAnswer.extend({ task: nonEmpty.optional() });
export type SubOwnerLaunchAnswer = z.infer<typeof SubOwnerLaunchAnswer>;
