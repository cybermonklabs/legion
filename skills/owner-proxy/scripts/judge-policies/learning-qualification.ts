import { registerJudgeKindPolicy } from "../lib/judge-kind-policy.ts";
import { decisionQualification } from "../lib/learning-decision-evidence.ts";

for (const kind of ["approvals", "questions", "code_owner_reviews", "deployments"] as const) {
  registerJudgeKindPolicy(kind, { qualify: decisionQualification });
}
