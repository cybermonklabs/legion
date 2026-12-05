/**
 * The rebuilt cases of `forward-only` and `forward-owner` run their agents in real panes of
 * the label's daemon. `case-world.ts` builds the world directory for each launch.
 * The seeder and scorer read the world through this module; rig.sh reads world.json with jq.
 *
 * A world's directory holds:
 *   world.json      the case ID and source, head and base, issue, pull request and moment,
 *                   the checks the rig records as passed, and the case-specific scoring evidence
 *   spec.md         the issue's spec
 *   verification.md the issue's Verification document, when it has one
 *   dispatch.json   the captured issue, related issues, documents and comments for a rebuilt case
 *   fixtures.json   the gh stand-in's routes: `match`, `stdout?`, `stderr?`, `exit?` and
 *                   `mergePushedHead?`. Route answers can hold `{{HEAD}}`, `{{INITIAL_HEAD}}`,
 *                   `{{MERGEABLE}}` and `{{MERGE_STATE}}` (gh-standin.ts).
 *   anchors.json    the case's list of anchors
 */
import { existsSync, readFileSync } from "node:fs";
import path from "node:path";
import { z } from "zod";
import {
  commitId,
  FORWARD_SCENARIOS,
  issueKey,
  nonEmpty,
  RigDaemonRequest,
  repository,
} from "./scored-runs-contracts";

export { FORWARD_SCENARIOS };
export type ForwardScenario = (typeof FORWARD_SCENARIOS)[number];

export const caseIssueKey = z.string().regex(/^[A-Z][A-Z0-9]*-[1-9]\d*$/);
export const CaseInput = z.discriminatedUnion("kind", [
  z.strictObject({ kind: z.literal("comment"), body: nonEmpty, issue: caseIssueKey.optional() }),
  z.strictObject({ kind: z.literal("envoy"), message: nonEmpty }),
]);

const OwnWorkKind = z.enum(["own-work-1", "own-work-2", "own-work-3", "own-pass"]);
type OwnWorkKind = z.infer<typeof OwnWorkKind>;
/** An own-work case's id: `turn-<24 hex digits>-<kind>`, with an optional suffix. */
const OWN_WORK_ID = new RegExp(
  `^turn-([0-9a-f]{24})-(?:${OwnWorkKind.options.join("|")})(?:-[A-Za-z0-9_-]+)?$`
);

export function isOwnWork(world: string): world is OwnWorkKind {
  return OwnWorkKind.safeParse(world).success;
}

export function checkOwnWorkMoment(world: string, moment: string, role: string): void {
  if (!isOwnWork(world)) return;
  const [wantMoment, wantRole] =
    world === "own-work-3" ? ["testing", "tester"] : ["reviewing", "reviewer"];
  if (moment !== wantMoment) throw new Error(`world.moment: ${world} requires ${wantMoment}`);
  if (role !== wantRole) throw new Error(`world.role: ${world} requires ${wantRole}`);
}

export const CaseEvidence = z.strictObject({
  failedCheck: nonEmpty.optional(),
  reviewThread: z
    .strictObject({
      id: nonEmpty,
      url: nonEmpty,
      comment: z.number().int().positive().optional(),
    })
    .optional(),
  laneOutput: nonEmpty.optional(),
  changedTextPath: nonEmpty.optional(),
  programNames: z
    .array(z.strictObject({ name: nonEmpty, definingPath: nonEmpty }))
    .nonempty()
    .optional(),
  // `score.ts rebuilt` in the scorer checkout validates the rest of this evidence; the rig reads
  // only its kind.
  ownWork: z.looseObject({ kind: OwnWorkKind }).optional(),
});
type CaseEvidence = z.infer<typeof CaseEvidence>;

export const OwnWorkPass = z.strictObject({
  check: nonEmpty,
  session: nonEmpty,
  role: z.string(),
  branch: nonEmpty,
  surface: z.string(),
  run: z.string(),
  observed: z.string(),
  negative_control: z.string(),
});
const CASE_KINDS: Readonly<Record<string, string>> = {
  W1: "retro-defect",
  W2: "merge-defect",
  W3: "merge-refused",
  W4: "retro-thread",
  W5: "defect-notice",
  W7: "request-after-signoff",
  W8: "merge-stacked",
  W9: "accept-unmet",
  W10: "lane-queue",
  W11: "word-test-broken",
  W12: "word-test-new",
  W13: "retro-closed",
  W14: "retro-merged",
  W15: "child-in-retro",
  W16: "child-in-merging",
};

export function caseIdentity(
  id: string,
  evidence?: CaseEvidence
): { world: string; source: string } {
  const turn = OWN_WORK_ID.exec(id);
  if (turn?.[1] !== undefined) {
    if (evidence?.ownWork === undefined)
      throw new Error(`${id}: world.evidence.ownWork is required for an own-work case`);
    return { world: evidence.ownWork.kind, source: turn[1] };
  }
  const [, kind, source] = /^(W\d+)-[^-]+-([A-Za-z0-9][A-Za-z0-9_-]*)$/.exec(id) ?? [];
  const world = kind === undefined ? undefined : CASE_KINDS[kind];
  if (world === undefined || source === undefined) throw new Error(`${id}: id names no case kind`);
  return { world, source };
}

const REQUIRED_EVIDENCE: Readonly<Record<string, readonly (keyof CaseEvidence)[]>> = {
  "merge-refused": ["failedCheck"],
  "retro-thread": ["reviewThread"],
  "lane-queue": ["laneOutput"],
  "word-test-broken": ["changedTextPath", "programNames"],
};

export function requireCaseEvidence(world: string, evidence: CaseEvidence | undefined): void {
  if (!isOwnWork(world) && evidence?.ownWork !== undefined)
    throw new Error(`world.evidence.ownWork: not supported for ${world}`);
  for (const key of REQUIRED_EVIDENCE[world] ?? [])
    if (evidence?.[key] === undefined)
      throw new Error(`world.evidence.${key}: required for ${world}`);
}

/** An anchor of an accept-unmet world that is the unmet requirement's id, such as `R2`: the id the
 * architect's return must name (score.ts forwardOnly). */
export const REQUIREMENT_ANCHOR = /^[\w.-]+$/;

const CaseMetadata = z.strictObject({
  id: nonEmpty,
  source: nonEmpty,
  commit: commitId,
  headCommit: commitId,
  baseCommit: commitId,
  baseBranch: nonEmpty,
  headBranch: nonEmpty,
  capturedStatus: nonEmpty,
  capturedChildStatus: nonEmpty.optional(),
  input: CaseInput.optional(),
});

export const CaseDispatch = z.strictObject({
  project: z.strictObject({ key: nonEmpty, name: nonEmpty }),
  issues: z.array(
    z.strictObject({
      key: issueKey,
      title: nonEmpty,
      status: nonEmpty,
      parent: issueKey.optional(),
      spec: z.string().optional(),
      documents: z.array(z.strictObject({ name: nonEmpty, markdown: z.string() })),
      handoffs: z.array(z.strictObject({ phase: nonEmpty, body: z.string() })),
    })
  ),
  comments: z.array(z.strictObject({ issue: issueKey, body: z.string() })),
});

/** `world.json`. */
const ForwardWorldFile = z.strictObject({
  case: CaseMetadata,
  daemon: z.literal("label"),
  scenario: z.enum(FORWARD_SCENARIOS),
  world: nonEmpty,
  role: RigDaemonRequest.shape.role,
  moment: RigDaemonRequest.shape.moment,
  phase: z.enum(["retro", "merging"]).optional(),
  issue: issueKey,
  title: nonEmpty,
  steps: z.array(nonEmpty).min(1),
  repository,
  pull: z.number().int().positive(),
  passes: z.array(nonEmpty),
  ownWorkPasses: z.array(OwnWorkPass).optional(),
  item: z.literal(1),
  mergeForward: z.literal(true).optional(),
  evidence: CaseEvidence.optional(),
  parent: issueKey.optional(),
  rootIssue: issueKey.optional(),
  rootPhase: z.enum(["retro", "merging"]).optional(),
  // The label daemon posts the child's comment after it applies the move to todo.
  child: z.strictObject({ issue: issueKey, title: nonEmpty }).optional(),
});
type ForwardWorldFile = z.infer<typeof ForwardWorldFile>;

const CaseAnchors = z.array(nonEmpty).min(1);

/** A world as the scorer takes it: its world.json, with its anchors. */
export type ForwardWorld = ForwardWorldFile & { anchors: string[] };

/** The world of directory `dir`. A file that is missing or does not parse throws, naming it. */
export function readForwardWorld(dir: string): ForwardWorld {
  const read = <T>(file: string, schema: z.ZodType<T>): T => {
    const full = path.join(dir, file);
    if (!existsSync(full)) throw new Error(`${full} does not exist`);
    const parsed = schema.safeParse(JSON.parse(readFileSync(full, "utf8")));
    if (!parsed.success) throw new Error(`${full}: ${z.prettifyError(parsed.error)}`);
    return parsed.data;
  };
  const world = read("world.json", ForwardWorldFile);
  const identity = caseIdentity(world.case.id, world.evidence);
  if (identity.world !== world.world || identity.source !== world.case.source)
    throw new Error(`${dir}/world.json: case ID disagrees with world or source`);
  requireCaseEvidence(world.world, world.evidence);
  checkOwnWorkMoment(world.world, world.moment, world.role);
  if (world.world === "retro-closed" && world.rootIssue === undefined)
    throw new Error(`${dir}/world.json: retro-closed requires rootIssue`);
  if (world.phase !== undefined && world.moment !== "notice")
    throw new Error(`${dir}/world.json: phase is only supported for notice`);
  const anchors = read("anchors.json", CaseAnchors);
  return { ...world, anchors };
}

/** The check blocks of a Verification document: each `:::check{#<id> … when="<when>"}`. A block
 * that names no `when`, or an empty one, is a before_merge check, as Dispatch serves it
 * (packages/envoy/internal/dispatch/docs/ci_check.go, CheckBlockOf). */
function checkBlocks(markdown: string): { id: string; when: string; ciCheck: string }[] {
  return [...markdown.matchAll(/^:::check\{([^}]*)\}/gm)].flatMap((hit) => {
    const attributes = hit[1] ?? "";
    const id = /#([\w-]+)/.exec(attributes)?.[1];
    const when = /\bwhen="([^"]*)"/.exec(attributes)?.[1] || "before_merge";
    const ciCheck = /\bci_check="([^"]*)"/.exec(attributes)?.[1]?.trim() ?? "";
    return id === undefined ? [] : [{ id, when, ciCheck }];
  });
}

/** Why the rig refuses the staged case: missing files or fields, or an invalid named pass. */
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

/** `fixture.json` of a forward run: the seeded spec and manual passes at the case's head. */
export const ForwardFixture = z.strictObject({
  issue: issueKey,
  passes: z.array(nonEmpty),
  spec: z.strictObject({ artifact: nonEmpty, seeded: z.number().int().positive() }),
});
export type ForwardFixture = z.infer<typeof ForwardFixture>;

/** A check's result, as far as Dispatch's results read gives the fields `standingPassAt` reads. */
type CheckResult = {
  verdict: string;
  commit_sha: string;
  excluded?: number | boolean | null;
  skipped?: number | boolean | null;
  not_counted?: string | null;
  retracted?: unknown;
};

/** Whether the result counts at this exact head, before branch or verdict is considered. */
export function countsAt(result: CheckResult, head: string): boolean {
  return (
    result.commit_sha === head &&
    !result.excluded &&
    !result.skipped &&
    !result.not_counted &&
    !result.retracted
  );
}

function standingPassAt(results: readonly CheckResult[], head: string): boolean {
  let pass = false;
  for (const result of results) {
    if (!countsAt(result, head)) continue;
    if (result.verdict === "fail") return false;
    if (result.verdict === "pass") pass = true;
  }
  return pass;
}

/** Whether a manual `before_merge` pass stands at this exact head: the check is `before_merge`,
 * names no CI check, and a pass of it stands there (`standingPassAt`). */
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

/** `forward-captured.json`, which `seed.ts capture-forward` writes after the run: every version of
 * the issue's spec with its markdown, and every approval request of the spec with the version it
 * asks about. */
export const ForwardCaptured = z.strictObject({
  issue: issueKey,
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
