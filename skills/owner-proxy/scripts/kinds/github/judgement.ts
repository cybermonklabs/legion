import { field } from "../../lib/json.ts";
import type { JudgeFacts } from "../../lib/judge-packet.ts";
import { type JudgeVerdict, REVISION_PROMPT } from "../../lib/judge-stages.ts";
import { FIRST_PROMPT, parseVerdict, routeDeploymentRule } from "../../lib/judge-verdict.ts";
import { applyDeploymentRule, retainSupersession } from "../deployments/judge-rule.ts";
import type { DeploymentFacts } from "../deployments/rule.ts";

const DEPLOYMENT_RULE_SIGNAL = "apply deployment rule";
const DEPLOYMENT_RULE_PROMPT = `Apply mandatory holds to the entire deployment preview. When a required fact is unreadable, name that fact in cannot_judge_reason. If all required facts are readable and no hold applies, respond with verdict cannot_judge, cannot_judge_reason "${DEPLOYMENT_RULE_SIGNAL}", and an evidence list. The deployment rule then determines approve or reject.`;

const githubKinds: readonly string[] = ["deployments", "code_owner_reviews"];

export function keepJudgement(kind: string, before: JudgeVerdict): boolean {
  return (
    before.verdict === "hold" || (githubKinds.includes(kind) && before.verdict === "cannot_judge")
  );
}

function decisionSupportLimit(reads: string): string | undefined {
  const decision = reads
    .trim()
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line) as unknown)
    .findLast((entry) => field(entry, "name") === "dispatch_decision_support");
  const limits = field(field(decision, "value"), "limits");
  return Array.isArray(limits)
    ? limits.find((limit): limit is string => typeof limit === "string" && limit.trim() !== "")
    : undefined;
}

export function promptFor(kind: string): string {
  if (kind === "code_owner_reviews") {
    return `${FIRST_PROMPT}\nApply mandatory holds to the complete fullDiff. Judge the merits against ownerDiff at the head and the linked Dispatch decision. Use approve or request_changes for an act.`;
  }
  if (kind === "deployments") {
    return `${FIRST_PROMPT}\n${DEPLOYMENT_RULE_PROMPT}`;
  }
  return FIRST_PROMPT;
}

export function revisePrompt(
  kind: string,
  context: { before: JudgeVerdict; argument: string; link: string },
  initialPrompt?: string
): string {
  const tools = initialPrompt
    ? `${initialPrompt}\nReread the tools before the revised judgement. `
    : "";
  const deployment = kind === "deployments" ? `\n${DEPLOYMENT_RULE_PROMPT}` : "";
  return `${tools}${REVISION_PROMPT}${deployment}\n${JSON.stringify(context)}`;
}

export function verdictFor(
  kind: string,
  facts: JudgeFacts,
  raw: unknown,
  alwaysAsk: readonly string[],
  reads = ""
): JudgeVerdict {
  const github = githubKinds.includes(kind);
  const deploymentFacts =
    kind === "deployments"
      ? (field(facts, "deploymentFacts") as DeploymentFacts | undefined)
      : undefined;
  const cannotRead = facts.cannotRead ?? (github ? decisionSupportLimit(reads) : undefined);
  if (cannotRead && (!github || field(raw, "verdict") !== "hold")) {
    const refusal: JudgeVerdict =
      field(raw, "verdict") === "cannot_judge" && field(raw, "cannot_judge_reason") === cannotRead
        ? parseVerdict(raw, alwaysAsk, { unreadableFact: cannotRead })
        : { verdict: "cannot_judge", cannot_judge_reason: cannotRead, evidence: [] };
    return retainSupersession(deploymentFacts, refusal);
  }
  if (kind === "deployments") {
    const fixed = routeDeploymentRule(raw, () => applyDeploymentRule(deploymentFacts));
    if (fixed) return fixed;
  }
  const verdict = parseVerdict(raw, alwaysAsk);
  if (kind === "deployments" && verdict.verdict === "act") {
    if (verdict.action !== "approve") throw new Error("The deployment rule determines the action");
    return applyDeploymentRule(deploymentFacts);
  }
  if (
    kind === "code_owner_reviews" &&
    verdict.verdict === "act" &&
    verdict.action !== "approve" &&
    verdict.action !== "request_changes"
  ) {
    throw new Error("A GitHub review must approve or request changes at the judged head");
  }
  return retainSupersession(deploymentFacts, verdict);
}
