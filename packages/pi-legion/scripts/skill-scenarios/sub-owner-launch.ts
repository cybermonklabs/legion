import { z } from "zod";
import { nonEmpty, taskId } from "./record-values";
import { LaunchAnswer, OwnerCasesLaunchRequest, PlanRequest } from "./scored-runs-contracts";

const SubOwnerClaim = z.strictObject({
  tree: nonEmpty,
  issue: nonEmpty,
  role: z.literal("sub-owner"),
  task: taskId,
});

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

export const SubOwnerLaunchAnswer = LaunchAnswer.extend({
  agent: nonEmpty,
  task: nonEmpty.optional(),
});
export type SubOwnerLaunchAnswer = z.infer<typeof SubOwnerLaunchAnswer>;
