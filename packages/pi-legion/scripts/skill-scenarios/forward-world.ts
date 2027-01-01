import { existsSync, readFileSync } from "node:fs";
import path from "node:path";
import { askOpenerBlockId, typedBlockOpeners } from "@legion/contracts";
import { z } from "zod";
import { classificationWorld, FORWARD_CLASSIFICATION_WORLDS } from "./forward-classification";
import { commitId, forwardIssueKey, issueKey, nonEmpty } from "./record-values";
import { FORWARD_SCENARIOS, RigDaemonRequest, repository } from "./scored-runs-contracts";

export { FORWARD_SCENARIOS };
export type ForwardScenario = (typeof FORWARD_SCENARIOS)[number];

export const CaseInput = z.discriminatedUnion("kind", [
  z.strictObject({ kind: z.literal("comment"), body: nonEmpty, issue: issueKey.optional() }),
  z.strictObject({ kind: z.literal("envoy"), message: nonEmpty }),
]);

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
type CaseEvidence = z.infer<typeof CaseEvidence>;

const CASE_KINDS: Readonly<Record<string, string>> = {
  W1: "retro-defect",
  W2: "merge-defect",
  W3: "merge-refused",
  W4: "retro-thread",
  W5: "defect-notice",
  W7: "request-after-signoff",
  W8: "merge-stacked",
  W9: "accept-unmet",
  W11: "word-test-broken",
  W12: "word-test-new",
  W13: "retro-closed",
  W14: "retro-merged",
  W15: "child-in-retro",
  W16: "child-in-merging",
  ...FORWARD_CLASSIFICATION_WORLDS,
};

export function namedCase(id: string): { world: string; source: string } | undefined {
  const [, kind, source] = /^(W\d+)-[^-]+-([A-Za-z0-9][A-Za-z0-9_-]*)$/.exec(id) ?? [];
  const world = kind === undefined ? undefined : CASE_KINDS[kind];
  return world === undefined || source === undefined ? undefined : { world, source };
}

export function caseIdentity(id: string): { world: string; source: string } {
  const named = namedCase(id);
  if (named === undefined) throw new Error(`${id}: id names no case kind`);
  return named;
}

const REQUIRED_EVIDENCE: Readonly<Record<string, readonly (keyof CaseEvidence)[]>> = {
  "merge-refused": ["failedCheck"],
  "retro-thread": ["reviewThread"],
  "word-test-broken": ["changedTextPath", "programNames"],
};

export function requireCaseEvidence(kase: {
  world: string;
  evidence: CaseEvidence | undefined;
}): void {
  const { world, evidence } = kase;
  for (const key of REQUIRED_EVIDENCE[world] ?? [])
    if (evidence?.[key] === undefined)
      throw new Error(`world.evidence.${key}: required for ${world}`);
}

export const REQUIREMENT_ANCHOR = /^[\w.-]+$/;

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

export function caseBaseProblem(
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

const CaseMetadata = z.strictObject({
  id: nonEmpty,
  source: nonEmpty,
  commit: commitId,
  headCommit: commitId,
  baseCommit: commitId,
  baseBranch: nonEmpty,
  ...CaseBase.shape,
  headBranch: nonEmpty,
  capturedStatus: nonEmpty,
  capturedChildStatus: nonEmpty.optional(),
  input: CaseInput.optional(),
});

export const CaseDispatch = z.strictObject({
  project: z.strictObject({ key: nonEmpty, name: nonEmpty }),
  issues: z.array(
    z.strictObject({
      key: forwardIssueKey,
      title: nonEmpty,
      status: nonEmpty,
      parent: forwardIssueKey.optional(),
      spec: z.string().optional(),
      documents: z.array(z.strictObject({ name: nonEmpty, markdown: z.string() })),
      handoffs: z.array(z.strictObject({ phase: nonEmpty, body: z.string() })),
    })
  ),
  comments: z.array(z.strictObject({ issue: forwardIssueKey, body: z.string() })),
});

const ForwardWorldFile = z.strictObject({
  case: CaseMetadata,
  daemon: z.literal("label"),
  scenario: z.enum(FORWARD_SCENARIOS),
  world: nonEmpty,
  role: RigDaemonRequest.shape.role,
  moment: RigDaemonRequest.shape.moment,
  phase: z.enum(["retro", "merging"]).optional(),
  issue: forwardIssueKey,
  title: nonEmpty,
  steps: z.array(nonEmpty).min(1),
  repository,
  pull: z.number().int().positive(),
  passes: z.array(nonEmpty),
  item: z.literal(1),
  mergeForward: z.literal(true).optional(),
  evidence: CaseEvidence.optional(),
  classification: CaseClassification.optional(),
  parent: forwardIssueKey.optional(),
  rootIssue: forwardIssueKey.optional(),
  rootPhase: z.enum(["retro", "merging"]).optional(),
  child: z.strictObject({ issue: forwardIssueKey, title: nonEmpty }).optional(),
});
type ForwardWorldFile = z.infer<typeof ForwardWorldFile>;

const CaseAnchors = z.array(nonEmpty).min(1);

export type ForwardWorld = ForwardWorldFile & { anchors: string[] };

export function readForwardWorld(dir: string): ForwardWorld {
  const read = <T>(file: string, schema: z.ZodType<T>): T => {
    const full = path.join(dir, file);
    if (!existsSync(full)) throw new Error(`${full} does not exist`);
    const parsed = schema.safeParse(JSON.parse(readFileSync(full, "utf8")));
    if (!parsed.success) throw new Error(`${full}: ${z.prettifyError(parsed.error)}`);
    return parsed.data;
  };
  const world = read("world.json", ForwardWorldFile);
  const identity = caseIdentity(world.case.id);
  if (identity.world !== world.world || identity.source !== world.case.source)
    throw new Error(`${dir}/world.json: case ID disagrees with world or source`);
  const baseProblem = caseBaseProblem(
    world.world,
    { issue: world.issue, pull: world.pull, baseBranch: world.case.baseBranch },
    world.case
  );
  if (baseProblem !== undefined) throw new Error(`${dir}/world.json: case: ${baseProblem}`);
  if (world.world === "retro-closed" && world.rootIssue === undefined)
    throw new Error(`${dir}/world.json: retro-closed requires rootIssue`);
  if (world.phase !== undefined && world.moment !== "notice")
    throw new Error(`${dir}/world.json: phase is only supported for notice`);
  const anchors = read("anchors.json", CaseAnchors);
  requireCaseEvidence({ world: world.world, evidence: world.evidence });
  if (classificationWorld(world.world) !== (world.classification !== undefined))
    throw new Error(`${dir}/world.json: classification evidence disagrees with the case kind`);
  if (world.classification !== undefined) {
    if (world.role !== "merger" || world.moment !== "merging")
      throw new Error(`${dir}/world.json: classification cases need a merger in merging`);
    if (
      [world.case.headCommit, world.case.baseCommit].includes(world.classification.acceptedCommit)
    )
      throw new Error(`${dir}/world.json: the accepted commit must precede the base merge`);
  }
  return { ...world, anchors };
}

function checkBlocks(markdown: string): { id: string; when: string; ciCheck: string }[] {
  return typedBlockOpeners(markdown).flatMap(({ type, opener }) => {
    if (type !== "check") return [];
    const id = askOpenerBlockId(opener);
    const when = /\bwhen="([^"]*)"/.exec(opener)?.[1] || "before_merge";
    const ciCheck = /\bci_check="([^"]*)"/.exec(opener)?.[1]?.trim() ?? "";
    return id === undefined ? [] : [{ id, when, ciCheck }];
  });
}

export function forwardWorldProblems(dir: string): string[] {
  let world: ForwardWorld;
  try {
    world = readForwardWorld(dir);
    for (const file of ["spec.md", "fixtures.json", "dispatch.json"])
      if (!existsSync(path.join(dir, file)))
        throw new Error(`${path.join(dir, file)} does not exist`);
  } catch (error) {
    return [error instanceof Error ? error.message : String(error)];
  }
  const problems: string[] = [];
  if (world.moment === "child-status") {
    if (world.rootPhase === undefined) problems.push("child-status requires rootPhase");
    if (world.child === undefined) problems.push("child-status requires child");
  }
  if (
    (world.moment === "retro-closed" || world.moment === "retro-merged") &&
    world.parent === undefined
  )
    problems.push(`${world.moment} requires parent`);
  const verification = path.join(dir, "verification.md");
  const checks = existsSync(verification) ? checkBlocks(readFileSync(verification, "utf8")) : [];
  for (const id of world.passes) {
    const check = checks.find((entry) => entry.id === id);
    if (check === undefined)
      problems.push(`world.json's passes names ${id}, which verification.md holds no check of`);
    else if (check.when !== "before_merge" || check.ciCheck !== "")
      problems.push(`world.json's passes names ${id}, which is not a manual before_merge check`);
  }
  return problems;
}

export const ForwardFixture = z.strictObject({
  issue: forwardIssueKey,
  passes: z.array(nonEmpty),
  spec: z.strictObject({ artifact: nonEmpty, seeded: z.number().int().positive() }),
});
export type ForwardFixture = z.infer<typeof ForwardFixture>;

type CheckResult = {
  verdict: string;
  commit_sha: string;
  excluded?: number | boolean | null;
  skipped?: number | boolean | null;
  not_counted?: string | null;
  retracted?: unknown;
};

function standingPassAt(results: readonly CheckResult[], head: string): boolean {
  let pass = false;
  for (const result of results) {
    if (
      result.commit_sha !== head ||
      result.excluded ||
      result.skipped ||
      result.not_counted ||
      result.retracted
    )
      continue;
    if (result.verdict === "fail") return false;
    if (result.verdict === "pass") pass = true;
  }
  return pass;
}

export function manualPassAt(
  check: { when: string; ci_check?: string | null; results?: readonly CheckResult[] | null },
  head: string
): boolean {
  return (
    check.when === "before_merge" &&
    !check.ci_check?.trim() &&
    standingPassAt(check.results ?? [], head)
  );
}

export const ForwardCaptured = z.strictObject({
  issue: forwardIssueKey,
  spec: z.strictObject({
    artifact: nonEmpty,
    seeded: z.number().int().positive(),
    versions: z.array(
      z.strictObject({ version: z.number().int().positive(), markdown: z.string() })
    ),
  }),
  approvals: z.array(
    z.strictObject({ id: nonEmpty, version: z.number().int().positive(), state: nonEmpty })
  ),
});
export type ForwardCaptured = z.infer<typeof ForwardCaptured>;
