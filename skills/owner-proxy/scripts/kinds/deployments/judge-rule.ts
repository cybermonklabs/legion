import { ATTRIBUTION } from "../../lib/judge-model.ts";
import type { JudgeVerdict } from "../../lib/judge-stages.ts";
import { type DeploymentFacts, deploymentVerdict } from "./rule.ts";

export function applyDeploymentRule(
  facts: { deploymentFacts?: DeploymentFacts },
  proposed: JudgeVerdict
): JudgeVerdict {
  if (proposed.verdict === "hold") return proposed;
  if (!facts.deploymentFacts)
    throw new Error("The deployment facts packet has no fixed-rule evidence");
  const verdict = deploymentVerdict(facts.deploymentFacts);
  return verdict.verdict === "act"
    ? { ...verdict, act_text: `${verdict.act_text}\n\n${ATTRIBUTION}` }
    : verdict;
}
