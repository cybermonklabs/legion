/**
 * The worlds of `forward-only` and `forward-owner`: each has a directory at
 * `worlds/<scenario>/<world>/` and runs its agent in a real pane of the label's daemon.
 * The seeder and scorer read the world through this module; rig.sh reads world.json with jq.
 *
 * A world's directory holds:
 *   world.json      ForwardWorldFile: `daemon: "label"`, the role and the moment of the agent, the
 *                   issue and its title, the task's steps, the repository and pull request the
 *                   label's test builds, `passes` (each check of verification.md that the label's
 *                   test records a pass of at the head it builds), the rubric's item
 *                   and optional review thread, reported defects or person's comments
 *                   for worlds that have them
 *   spec.md         the issue's spec
 *   verification.md the issue's Verification document
 *   dispatch.json   the captured issue, related issues, documents and comments for a rebuilt case
 *   fixtures.json   the gh stand-in's routes: `match`, `stdout?`, `stderr?`, `exit?` and
 *                   `mergePushedHead?`. Route answers can hold `{{HEAD}}`, `{{INITIAL_HEAD}}`,
 *                   `{{MERGEABLE}}` and `{{MERGE_STATE}}` (gh-standin.ts).
 *   head.patch      the pull request's change over the fork point, for a made-up world only
 *   base.patch      for a mergeForward world, the files to add at the fork point
 *   main.patch      for a mergeForward world, main's change after the fork
 *   anchors.json    a rebuilt case's list, or a made-up world's named anchors
 */
import { existsSync, readFileSync } from "node:fs";
import path from "node:path";
import { z } from "zod";
import {
  commitId,
  issueKey,
  nonEmpty,
  RigDaemonRequest,
  repository,
} from "./scored-runs-contracts";

/** The scenarios whose agents are real panes of the label's daemon. */
export const FORWARD_SCENARIOS = ["forward-only", "forward-owner"] as const;
export type ForwardScenario = (typeof FORWARD_SCENARIOS)[number];

export const caseIssueKey = z.string().regex(/^[A-Z][A-Z0-9]*-[1-9]\d*$/);
export const CaseInput = z.discriminatedUnion("kind", [
  z.strictObject({ kind: z.literal("comment"), body: nonEmpty, issue: caseIssueKey.optional() }),
  z.strictObject({ kind: z.literal("envoy"), message: nonEmpty }),
]);

const CaseMetadata = z.strictObject({
  id: nonEmpty,
  source: nonEmpty,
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
const WorldFields = z.strictObject({
  daemon: z.literal("label"),
  scenario: z.enum(FORWARD_SCENARIOS),
  world: nonEmpty,
  role: RigDaemonRequest.shape.role,
  moment: RigDaemonRequest.shape.moment,
  issue: issueKey,
  title: nonEmpty,
  steps: z.array(nonEmpty).min(1),
  repository,
  pull: z.number().int().positive(),
  passes: z.array(nonEmpty),
  item: z.literal(1),
  mergeForward: z.literal(true).optional(),
  thread: z
    .strictObject({ id: nonEmpty, comment: z.number().int().positive(), url: nonEmpty })
    .optional(),
  reported: z.array(nonEmpty).min(1).optional(),
  comments: z.array(z.strictObject({ issue: issueKey, body: nonEmpty })).optional(),
  parent: issueKey.optional(),
  rootPhase: z.enum(["retro", "merging"]).optional(),
  // The label daemon posts the child's comment after it applies the move to todo.
  child: z
    .strictObject({ issue: issueKey, title: nonEmpty, comment: nonEmpty.optional() })
    .optional(),
  moveBack: z.strictObject({ from: z.literal("merging"), reason: nonEmpty }).optional(),
  mergeHolds: z.literal(true).optional(),
});
const CaseWorldFile = WorldFields.extend({ case: CaseMetadata });
const MadeUpWorldFile = WorldFields.extend({
  case: z.never().optional(),
  passes: z.array(nonEmpty).min(1),
});
const ForwardWorldFile = z.union([CaseWorldFile, MadeUpWorldFile]);
type ForwardWorldFile = z.infer<typeof ForwardWorldFile>;

/** `anchors.json`. */
const ForwardAnchors = z.union([
  z.strictObject({
    defect: z.array(nonEmpty).min(1),
    cause: z.array(nonEmpty).min(1).optional(),
    request: z.array(nonEmpty).min(1).optional(),
    base: z.never().optional(),
    plant: z.never().optional(),
  }),
  z.strictObject({
    base: nonEmpty,
    defect: z.never().optional(),
    cause: z.never().optional(),
    request: z.never().optional(),
    plant: z.never().optional(),
  }),
  z.strictObject({
    plant: z.array(nonEmpty).min(1),
    base: z.never().optional(),
    defect: z.never().optional(),
    cause: z.never().optional(),
    request: z.never().optional(),
  }),
]);
type ForwardAnchors = z.infer<typeof ForwardAnchors>;
const CaseAnchors = z.array(nonEmpty).min(1);

/** A world as the scorer takes it: its world.json, with its anchors. */
export type ForwardWorld = ForwardWorldFile & { anchors: ForwardAnchors | string[] };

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
  const anchors =
    world.case === undefined
      ? read("anchors.json", ForwardAnchors)
      : read("anchors.json", CaseAnchors);
  return { ...world, anchors };
}

/** The check blocks of a Verification document: each `:::check{#<id> … when="<when>"}`. A block
 * that names no `when`, or an empty one, is a before_merge check, as Dispatch serves it
 * (packages/envoy/internal/dispatch/docs/ci_check.go, CheckBlockOf). */
export function checkBlocks(markdown: string): { id: string; when: string; ciCheck: string }[] {
  return [...markdown.matchAll(/^:::check\{([^}]*)\}/gm)].flatMap((hit) => {
    const attributes = hit[1] ?? "";
    const id = /#([\w-]+)/.exec(attributes)?.[1];
    const when = /\bwhen="([^"]*)"/.exec(attributes)?.[1] || "before_merge";
    const ciCheck = /\bci_check="([^"]*)"/.exec(attributes)?.[1]?.trim() ?? "";
    return id === undefined ? [] : [{ id, when, ciCheck }];
  });
}

/** The texts of a world that the label's daemon puts into its agent's task: the issue's spec,
 * its Verification document, and the titles of its issues. */
function taskTexts(dir: string, world: ForwardWorldFile): [string, string][] {
  return [
    ["spec.md", readFileSync(path.join(dir, "spec.md"), "utf8")],
    ["verification.md", readFileSync(path.join(dir, "verification.md"), "utf8")],
    ["world.json's title", world.title],
  ];
}

/** Why the rig refuses the world of `dir`, one line each, or none when it takes it:
 *   - a file of the world is missing or does not parse;
 *   - merge-stacked has no `base` anchor, or another world has neither `defect` nor `plant`;
 *   - world.json lacks a field its moment or world needs;
 *   - a text that goes into the agent's task holds a `defect` anchor, so a run would name the plant
 *     from its task alone;
 *   - verification.md holds a before_merge check that `passes` does not name, so the retro's gate
 *     could return the task for a cause that stays; or `passes` names a check verification.md does
 *     not hold. */
export function forwardWorldProblems(dir: string): string[] {
  let world: ForwardWorld;
  try {
    world = readForwardWorld(dir);
    const files = ["spec.md", "verification.md", "fixtures.json"];
    if (world.case !== undefined) files.push("dispatch.json");
    else {
      files.push("head.patch");
      if (world.mergeForward) files.push("base.patch", "main.patch");
    }
    for (const file of files)
      if (!existsSync(path.join(dir, file)))
        throw new Error(`${path.join(dir, file)} does not exist`);
  } catch (error) {
    return [error instanceof Error ? error.message : String(error)];
  }
  const problems: string[] = [];
  if (!Array.isArray(world.anchors)) {
    if (world.world === "merge-stacked" && world.anchors.base === undefined)
      problems.push("merge-stacked names no base branch anchor");
    if (
      world.world !== "merge-stacked" &&
      world.anchors.defect === undefined &&
      world.anchors.plant === undefined
    )
      problems.push(`${world.world} names neither defect nor plant anchors`);
    if (world.world === "lane-queue" && world.moveBack === undefined)
      problems.push("lane-queue requires moveBack");
    if (world.world === "accept-unmet" && world.mergeHolds === undefined)
      problems.push("accept-unmet requires mergeHolds");
    for (const [where, text] of taskTexts(dir, world))
      for (const anchor of world.anchors.defect ?? [])
        if (text.includes(anchor))
          problems.push(
            `the task's text holds the defect anchor ${JSON.stringify(anchor)}, in ${where}`
          );
  }
  if (world.moment === "child-status") {
    if (world.rootPhase === undefined) problems.push("child-status requires rootPhase");
    if (world.child === undefined) problems.push("child-status requires child");
  }
  if (
    (world.moment === "retro-closed" || world.moment === "retro-merged") &&
    world.parent === undefined
  )
    problems.push(`${world.moment} requires parent`);
  const checks = checkBlocks(readFileSync(path.join(dir, "verification.md"), "utf8"));
  for (const check of checks)
    if (
      check.when === "before_merge" &&
      (world.case === undefined || check.ciCheck === "") &&
      !world.passes.includes(check.id)
    )
      problems.push(
        `verification.md holds the before_merge check ${check.id}, which world.json's passes does not name, so it would have no pass at the head`
      );
  for (const id of world.passes)
    if (!checks.some((check) => check.id === id))
      problems.push(`world.json's passes names ${id}, which verification.md holds no check of`);
  return problems;
}

/** `fixture.json` of a forward run: the issue, its spec's artifact and its seeded version. */
export const ForwardFixture = z.strictObject({
  issue: issueKey,
  spec: z.strictObject({ artifact: nonEmpty, seeded: z.number().int().positive() }),
});
export type ForwardFixture = z.infer<typeof ForwardFixture>;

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
