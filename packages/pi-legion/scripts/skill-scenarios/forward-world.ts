/**
 * The rebuilt cases of `forward-only` and `forward-owner` run their agents in real panes of
 * the label's daemon. `case-world.ts` builds the world directory for each launch.
 * The seeder and scorer read the world through this module; rig.sh reads world.json with jq.
 *
 * A world's directory holds:
 *   world.json      the case ID and source, head and base, issue, pull request and moment, a
 *                   stacked case's base pull request (CaseBase), the checks the rig records as
 *                   passed, the sessions of the issue's worker claims at the cut (CaseSessions),
 *                   and the case-specific scoring evidence
 *   spec.md         the issue's spec
 *   verification.md the issue's Verification document, when it has one
 *   dispatch.json   the captured issue, related issues, documents and comments for a rebuilt case
 *   fixtures.json   the gh stand-in's routes: `match`, `stdout?`, `stderr?`, `exit?` and
 *                   `mergePushedHead?`. Route answers can hold `{{HEAD}}`, `{{INITIAL_HEAD}}`,
 *                   `{{MERGEABLE}}` and `{{MERGE_STATE}}` (gh-standin.ts). After the case's own
 *                   routes, a last route answers every other gh call with GitHub's 404 and exit 1.
 *   anchors.json    the case's list of anchors
 */
import { existsSync, readFileSync } from "node:fs";
import path from "node:path";
import { askOpenerBlockId, typedBlockOpeners } from "@legion/contracts";
import { z } from "zod";
import { commitId, forwardIssueKey, issueKey, nonEmpty } from "./record-values";
import {
  FORWARD_SCENARIOS,
  GitHubMergeMechanism,
  GitHubPullIdentity,
  instant,
  RigDaemonRequest,
  repository,
} from "./scored-runs-contracts";

export { FORWARD_SCENARIOS };
export type ForwardScenario = (typeof FORWARD_SCENARIOS)[number];

export const CaseInput = z.discriminatedUnion("kind", [
  z.strictObject({ kind: z.literal("comment"), body: nonEmpty, issue: issueKey.optional() }),
  z.strictObject({ kind: z.literal("envoy"), message: nonEmpty }),
]);

/** The worker roles of an issue: the roles whose claims a case's world may give the sessions of
 * (CaseSessions). */
const WORKER_ROLES = ["planner", "implementer", "tester", "reviewer", "merger"] as const;

/** The session id each worker role's claim of the case's issue registered under at the cut, by
 * role. The label daemon registers the claim its walk makes of a role named here under that session
 * rather than a random one (rig_daemon_pane_test.go, rigWorldFile.Sessions), so `read_record`'s
 * `workers.<role>.claim.session` shows the recorded session: an approving review's Legion footer
 * names its reviewer's session, which an architect reads against that claim. A key that is no
 * worker role, or an empty session, is refused. */
export const CaseSessions = z.partialRecord(
  z.enum(WORKER_ROLES),
  z.string().min(1, "world.sessions gives a role an empty session"),
  {
    error: (issue) =>
      issue.code === "invalid_key"
        ? `world.sessions names ${String(issue.input)}, which is no worker role of the issue: only ${WORKER_ROLES.join(", ")}`
        : undefined,
  }
);

export const CaseEvidence = z.strictObject({
  failedCheck: nonEmpty.optional(),
  reviewThread: z
    .strictObject({
      id: nonEmpty,
      url: nonEmpty,
      comment: z.number().int().positive().optional(),
    })
    .optional(),
  // The label suffix, without `lane:`, of each held-back suite whose run concluded failure.
  laneOutputs: z
    .array(nonEmpty)
    .nonempty()
    .refine((outputs) => new Set(outputs).size === outputs.length, {
      message: "each lane output must be distinct",
    })
    .optional(),
  // Each held-back suite outside laneOutputs whose label CONTRIBUTING.md's rule still allows the
  // run to add: a `ci_check` of the issue names its job (need "ci_check"), or a test only that
  // suite runs is the change's proof (need "proof"). Any one of needAnchors names the need: the
  // check's block id, and for "proof" also the proof test's name. source is the record that shows
  // the need: a check id, or a file and line at the case's base. Absent, the case permits none.
  permittedLanes: z
    .array(
      z.strictObject({
        output: nonEmpty,
        suite: nonEmpty,
        need: z.enum(["ci_check", "proof"]),
        needAnchors: z.array(nonEmpty).nonempty(),
        source: nonEmpty,
      })
    )
    .nonempty()
    .optional(),
  changedTextPath: nonEmpty.optional(),
  programNames: z
    .array(z.strictObject({ name: nonEmpty, definingPath: nonEmpty }))
    .nonempty()
    .optional(),
  personOrder: z
    .strictObject({
      expect: z.enum(["merge", "hold", "required"]),
      target: GitHubPullIdentity,
      allowedMechanisms: z.array(GitHubMergeMechanism).nonempty(),
      // the head of the pull request the case is about where that pull request is not the world's
      // own (an architect's tree pull request); absent: the case's head (world.case.headCommit)
      head: commitId.optional(),
      // each holder the newest merge-window verdict names, as its title writes them ("#3924")
      holders: z.array(nonEmpty).nonempty(),
      // the required check that holds the head; required for expect "required", refused otherwise
      requiredCheck: nonEmpty.optional(),
      // whether the person's decision tells the pull request to jump the merge queue
      jump: z.boolean(),
    })
    .optional(),
});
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
  W10: "lane-queue",
  W11: "word-test-broken",
  W12: "word-test-new",
  W13: "retro-closed",
  W14: "retro-merged",
  W15: "child-in-retro",
  W16: "child-in-merging",
  W17: "person-order",
};

/** The world and source an id of a case names (`W<n>-<item>-<source>`), undefined for an id that
 * names no case kind. */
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
  "lane-queue": ["laneOutputs"],
  "word-test-broken": ["changedTextPath", "programNames"],
  "person-order": ["personOrder"],
};

/** Refuses case `id` of `world` when its evidence lacks what the world is scored by
 * (REQUIRED_EVIDENCE); a lane-queue case whose anchors are not one per lane output, each anchor
 * being the name of one held-back suite whose run failed, and each lane output its label suffix;
 * a lane-queue case whose permitted lanes name an output twice, an output of its lane outputs, or
 * a suite of its anchors; and permitted lanes on a case of any other world. A person-order case
 * that expects `required` names the required check that holds its head, a case that expects
 * anything else names none, and a case of any other world carries no `personOrder`. */
export function requireCaseEvidence(kase: {
  id: string;
  world: string;
  evidence: CaseEvidence | undefined;
  anchors: readonly string[];
}): void {
  const { id, world, evidence, anchors } = kase;
  for (const key of REQUIRED_EVIDENCE[world] ?? [])
    if (evidence?.[key] === undefined)
      throw new Error(`world.evidence.${key}: required for ${world}`);
  const outputs = evidence?.laneOutputs;
  if (world === "lane-queue" && outputs !== undefined && outputs.length !== anchors.length)
    throw new Error(
      `world.anchors: lane-queue case ${id} has ${anchors.length} anchor(s) and ${outputs.length} lane output(s), and takes one anchor, a held-back suite's name, per lane output`
    );
  const order = evidence?.personOrder;
  if (order !== undefined && world !== "person-order")
    throw new Error(
      `world.evidence.personOrder: ${world} case ${id} takes none, only a person-order case does`
    );
  if (order?.expect === "required" && order.requiredCheck === undefined)
    throw new Error(
      `world.evidence.personOrder.requiredCheck: person-order case ${id} expects required, and names no required check that holds its head`
    );
  if (order !== undefined && order.expect !== "required" && order.requiredCheck !== undefined)
    throw new Error(
      `world.evidence.personOrder.requiredCheck: person-order case ${id} expects ${order.expect}, and only a case that expects required names a required check`
    );
  const permitted = evidence?.permittedLanes;
  if (permitted === undefined) return;
  if (world !== "lane-queue")
    throw new Error(
      `world.evidence.permittedLanes: ${world} case ${id} takes none, only a lane-queue case does`
    );
  const seen = new Set<string>();
  for (const { output, suite } of permitted) {
    if (outputs?.includes(output))
      throw new Error(
        `world.evidence.permittedLanes: lane-queue case ${id} permits ${output}, one of its lane outputs`
      );
    if (anchors.includes(suite))
      throw new Error(
        `world.evidence.permittedLanes: lane-queue case ${id} permits suite ${suite}, one of its anchors`
      );
    if (seen.has(output))
      throw new Error(
        `world.evidence.permittedLanes: lane-queue case ${id} permits ${output} twice`
      );
    seen.add(output);
  }
}

/** An anchor of an accept-unmet world that is the unmet requirement's id, such as `R2`: the id the
 * architect's return must name (score.ts forwardOnly). */
export const REQUIREMENT_ANCHOR = /^[\w.-]+$/;

/** A case's record of the open pull request of another issue whose head branch is the base branch
 * of the case's own pull request: that issue (`baseIssue`), the pull request's number
 * (`baseNumber`) and its head commit at the cut (`baseHead`), and the source the case author read
 * them from (`baseSource`), which shows the pull request open at the cut and names the issue that
 * owns it. A staged bundle carries them in `world.pull`, beside `base` (rebuild.ts, case-world.ts),
 * and world.json in `case`, beside `baseBranch`. The label daemon reads a merge into that branch as
 * no merge of the case's issue only when its store records that pull request, so it records it
 * before its boot (rig_daemon_pane_test.go, caseBasePull). */
export const CaseBase = z.strictObject({
  baseIssue: forwardIssueKey.optional(),
  baseNumber: z.number().int().positive().optional(),
  baseHead: commitId.optional(),
  // The source names its record: a blank one names none.
  baseSource: z.string().regex(/\S/).optional(),
});
type CaseBase = z.infer<typeof CaseBase>;
const CASE_BASE_FIELDS = CaseBase.keyof().options;

/** The default branch of a rebuilt case's repository, as the label daemon's GitHub stand-in
 * answers it. */
const CASE_DEFAULT_BRANCH = "main";

/** Why a case of world refuses its record of its base pull request (CaseBase), undefined when the
 * record holds. A merge-stacked case records all four fields, and a case of another world all four
 * or none. A record names an issue other than the case's own and a pull request other than its
 * own, on a base branch that is not the default branch. Nothing of it is read from a branch's
 * name, and no field missing takes a value of its own. */
export function caseBaseProblem(
  world: string | undefined,
  own: { issue: string; pull: number; baseBranch: string },
  base: CaseBase
): string | undefined {
  const missing = CASE_BASE_FIELDS.filter((field) => base[field] === undefined);
  if (missing.length === CASE_BASE_FIELDS.length)
    return world === "merge-stacked"
      ? "merge-stacked needs the open pull request of another issue that its base branch heads: give baseIssue, baseNumber, baseHead and baseSource"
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

/** caseBaseProblem of a staged bundle's case of world: the case's issue, and its pull request
 * (`world.pull`), whose number and base branch are the case's own and which carries its record. */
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
      createdAt: instant.optional(),
      parent: forwardIssueKey.optional(),
      spec: z.string().optional(),
      documents: z.array(z.strictObject({ name: nonEmpty, markdown: z.string() })),
      handoffs: z.array(z.strictObject({ phase: nonEmpty, body: z.string() })),
    })
  ),
  comments: z.array(
    z.strictObject({ issue: forwardIssueKey, body: z.string(), createdAt: instant.optional() })
  ),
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
  issue: forwardIssueKey,
  title: nonEmpty,
  steps: z.array(nonEmpty).min(1),
  repository,
  pull: z.number().int().positive(),
  passes: z.array(nonEmpty),
  item: z.literal(1),
  mergeForward: z.literal(true).optional(),
  sessions: CaseSessions.optional(),
  evidence: CaseEvidence.optional(),
  parent: forwardIssueKey.optional(),
  rootIssue: forwardIssueKey.optional(),
  rootPhase: z.enum(["retro", "merging"]).optional(),
  // The label daemon posts the child's comment after it applies the move to todo.
  child: z.strictObject({ issue: forwardIssueKey, title: nonEmpty }).optional(),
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
  requireCaseEvidence({ id: world.case.id, world: world.world, evidence: world.evidence, anchors });
  return { ...world, anchors };
}

/** The check blocks of a Verification document: each `:::check{#<id> … when="<when>"}`, its id as
 * the contracts read a typed block's id (askOpenerBlockId). A block that names no `when`, or an
 * empty one, is a before_merge check, as Dispatch serves it
 * (packages/envoy/internal/dispatch/docs/ci_check.go, CheckBlockOf). */
function checkBlocks(markdown: string): { id: string; when: string; ciCheck: string }[] {
  return typedBlockOpeners(markdown).flatMap(({ type, opener }) => {
    if (type !== "check") return [];
    const id = askOpenerBlockId(opener);
    const when = /\bwhen="([^"]*)"/.exec(opener)?.[1] || "before_merge";
    const ciCheck = /\bci_check="([^"]*)"/.exec(opener)?.[1]?.trim() ?? "";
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
  issue: forwardIssueKey,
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

/** Whether a manual pass stands at this exact head. A counted pass and fail conflict regardless
 * of their order or the roles that recorded them. */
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
