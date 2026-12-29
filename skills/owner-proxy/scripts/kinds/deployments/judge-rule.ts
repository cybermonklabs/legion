import type { JudgeVerdict } from "../../lib/judge-stages.ts";
import { type DeploymentFacts, deploymentVerdict } from "./rule.ts";

export function applyDeploymentRule(
  facts: { deploymentFacts?: DeploymentFacts },
  proposed: JudgeVerdict
): JudgeVerdict {
  if (proposed.verdict === "hold") return proposed;
  if (!facts.deploymentFacts)
    throw new Error("The deployment facts packet has no fixed-rule evidence");
  return deploymentVerdict(facts.deploymentFacts);
}
