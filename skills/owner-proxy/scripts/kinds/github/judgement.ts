import { field } from "../../lib/json.ts";
import type { JudgeFacts } from "../../lib/judge-packet.ts";
import type { JudgeVerdict } from "../../lib/judge-stages.ts";
import { FIRST_PROMPT, parseVerdict, routeDeploymentRule } from "../../lib/judge-verdict.ts";
import { applyDeploymentRule } from "../deployments/judge-rule.ts";
import type { DeploymentFacts } from "../deployments/rule.ts";

export function promptFor(kind: string): string {
  if (kind === "code_owner_reviews") {
    return `${FIRST_PROMPT}\nApply mandatory holds to the complete fullDiff. Judge the merits against ownerDiff at the head and the linked Dispatch decision. Use approve or request_changes for an act.`;
  }
  if (kind === "deployments") {
    return `${FIRST_PROMPT}\nApply mandatory holds to the entire deployment preview. The deployment rule determines approve or reject. If no hold applies after the required reads, respond with verdict cannot_judge, cannot_judge_reason "apply deployment rule", and an evidence list.`;
  }
  return FIRST_PROMPT;
}

export function verdictFor(
  kind: string,
  facts: JudgeFacts,
  raw: unknown,
  alwaysAsk: readonly string[]
): JudgeVerdict {
  const github = kind === "deployments" || kind === "code_owner_reviews";
  if (facts.cannotRead && (!github || field(raw, "verdict") !== "hold")) {
    return { verdict: "cannot_judge", cannot_judge_reason: facts.cannotRead, evidence: [] };
  }
  if (kind === "deployments") {
    const deploymentFacts = field(facts, "deploymentFacts") as DeploymentFacts | undefined;
    const selected = routeDeploymentRule(raw, (evidence) =>
      applyDeploymentRule(
        { deploymentFacts },
        { verdict: "cannot_judge", cannot_judge_reason: "apply deployment rule", evidence }
      )
    );
    return selected ?? applyDeploymentRule({ deploymentFacts }, parseVerdict(raw, alwaysAsk));
  }
  const verdict = parseVerdict(raw, alwaysAsk);
  if (
    kind === "code_owner_reviews" &&
    verdict.verdict === "act" &&
    verdict.action !== "approve" &&
    verdict.action !== "request_changes"
  ) {
    throw new Error("A GitHub review must approve or request changes at the judged head");
  }
  return verdict;
}
