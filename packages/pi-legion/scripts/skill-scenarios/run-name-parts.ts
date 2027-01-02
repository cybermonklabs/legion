export const FORWARD_SCENARIOS = ["forward-only", "forward-owner"] as const;
export const OWNER_WALK_FORMS = ["A", "B", "C", "D", "E"] as const;
export const OWNER_WALK_KINDS = ["root", "child"] as const;
export const FAMILIES = ["claude", "gpt"] as const;
export const SEPARATE_POD_KINDS = ["root", "child", "implementer", "tester", "fits"] as const;
export const SEPARATE_POD_SOURCES = ["guard", "oom", "task", "fits"] as const;
export const OWNER_CASES_ARMS = ["h", "n", "d", "e", "r", "a"] as const;
export const OWNER_CASES_SETS = ["twelve", "b2", "b3", "split"] as const;
export type OwnerCasesSet = (typeof OWNER_CASES_SETS)[number];
export const ISSUE_KEY_PATTERN = /^[A-Z][A-Z0-9]*-[1-9]\d*$/;

export function isOwnerCasesSet(set: unknown): set is OwnerCasesSet {
  return OWNER_CASES_SETS.some((known) => known === set);
}

export const ownerCaseName = (issue: string, set: OwnerCasesSet) =>
  `${issue.toLowerCase().replace("-", "")}${set === "b3" ? "b3" : ""}`;
