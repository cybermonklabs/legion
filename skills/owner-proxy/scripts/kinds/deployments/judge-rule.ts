import { ATTRIBUTION } from "../../lib/judge-model.ts";
import type { JudgeVerdict } from "../../lib/judge-stages.ts";
import {
  type DeploymentFacts,
  type DeploymentVerdict,
  deploymentSupersession,
  deploymentVerdict,
} from "./rule.ts";

export function applyDeploymentRule(facts: DeploymentFacts | undefined): JudgeVerdict {
  if (!facts) throw new Error("The deployment facts packet has no fixed-rule evidence");
  const verdict = retainSupersession(facts, deploymentVerdict(facts));
  return verdict.verdict === "act"
    ? { ...verdict, act_text: `${verdict.act_text}\n\n${ATTRIBUTION}` }
    : verdict;
}

export function retainSupersession(
  facts: DeploymentFacts | undefined,
  verdict: JudgeVerdict
): DeploymentVerdict {
  const supersession =
    facts && !("supersession" in verdict) ? deploymentSupersession(facts.order) : [];
  return {
    ...verdict,
    ...(facts?.judgedJob && { judged_job: facts.judgedJob }),
    ...(supersession.length && { supersession }),
  };
}
