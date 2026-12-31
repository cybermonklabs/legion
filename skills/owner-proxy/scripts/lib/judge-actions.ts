export const JUDGE_ACTIONS = {
  approvals: ["approve", "request_changes"],
  questions: ["answer"],
  code_owner_reviews: ["approve", "request_changes"],
  deployments: ["approve", "reject"],
} as const;

export type JudgeActionKind = keyof typeof JUDGE_ACTIONS;

export interface JudgeArgumentChoices {
  option_labels?: readonly string[];
  multiple?: boolean;
  allowedActions?: readonly string[];
}
