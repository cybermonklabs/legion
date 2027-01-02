import { z } from "zod";
import { FORWARD_CLASSIFICATION_WORLDS } from "./forward-classification";
import { commitId, forwardIssueKey, nonEmpty } from "./record-values";

export const CaseEvidence = z.strictObject({
  failedCheck: nonEmpty.optional(),
  reviewThread: z
    .strictObject({
      id: nonEmpty,
      url: nonEmpty,
      comment: z.number().int().positive().optional(),
    })
    .optional(),
  changedTextPath: nonEmpty.optional(),
  programNames: z
    .array(z.strictObject({ name: nonEmpty, definingPath: nonEmpty }))
    .nonempty()
    .optional(),
});

export const CaseClassification = z.strictObject({
  acceptedCommit: commitId,
  conflictPath: nonEmpty,
});
export type CaseClassification = z.infer<typeof CaseClassification>;

const CASE_KINDS: Readonly<Record<string, string>> = {
  W1: "retro-defect",
  W2: "merge-defect",
  W3: "merge-refused",
  W4: "retro-thread",
  W8: "merge-stacked",
  W9: "accept-unmet",
  W11: "word-test-broken",
  W12: "word-test-new",
  W13: "retro-closed",
  W14: "retro-merged",
  ...FORWARD_CLASSIFICATION_WORLDS,
};

export function namedCase(id: string): { world: string; source: string } | undefined {
  const [, kind, source] = /^(W\d+)-[^-]+-([A-Za-z0-9][A-Za-z0-9_-]*)$/.exec(id) ?? [];
  const world = kind === undefined ? undefined : CASE_KINDS[kind];
  return world === undefined || source === undefined ? undefined : { world, source };
}

export const CaseBase = z.strictObject({
  baseIssue: forwardIssueKey.optional(),
  baseNumber: z.number().int().positive().optional(),
  baseHead: commitId.optional(),
  baseSource: z.string().regex(/\S/).optional(),
  baseState: z.enum(["open", "closed"]).optional(),
});
type CaseBase = z.infer<typeof CaseBase>;
const CASE_BASE_FIELDS = ["baseIssue", "baseNumber", "baseHead", "baseSource"] as const;

const CASE_DEFAULT_BRANCH = "main";

function caseBaseProblem(
  world: string | undefined,
  own: { issue: string; pull: number; baseBranch: string },
  base: CaseBase
): string | undefined {
  const missing = CASE_BASE_FIELDS.filter((field) => base[field] === undefined);
  if (missing.length === CASE_BASE_FIELDS.length && base.baseState === undefined)
    return world === "merge-stacked"
      ? "merge-stacked needs the recorded pull request of another issue that its base branch heads: give baseIssue, baseNumber, baseHead and baseSource"
      : undefined;
  if (missing.length > 0)
    return `baseIssue, baseNumber, baseHead and baseSource come together, and the record lacks ${missing.join(", ")}`;
  if (base.baseIssue === own.issue)
    return `baseIssue ${base.baseIssue} is the case's own issue, and the base pull request is another issue's`;
  if (base.baseNumber === own.pull)
    return `baseNumber ${base.baseNumber} is the case's own pull request`;
  if (own.baseBranch === CASE_DEFAULT_BRANCH)
    return `the base branch ${CASE_DEFAULT_BRANCH} is the default branch, which no other issue's pull request heads`;
  return undefined;
}

export function pullBaseProblem(
  world: string | undefined,
  issue: string,
  pull: { number: number; base: string } & CaseBase
): string | undefined {
  return caseBaseProblem(world, { issue, pull: pull.number, baseBranch: pull.base }, pull);
}
