// The one fact of a case of split, applied where the rig builds the case's world (split-world.ts):
// the ends of the turn's own blocked_by links become tasks of one plan, an end that stood at the
// turn's start leaving the world as an issue, an end the turn filed being nowhere in it.
import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { blockSchemaRead } from "./block-schema";
import {
  capturedAnswer,
  plansPath,
  repositoryParser,
  storedPlanTasks,
  storedText,
} from "./dispatch-fixtures";
import { type CapturedRead, OwnerCase } from "./owner-cases-contracts";
import { StagedCase } from "./rebuild-case";
import { tokenOf } from "./replay-values";
import { splitWorld } from "./split-world";

// The parser builds, or waits for another build's lock, at module load, outside every row's limit.
repositoryParser();

/** The block schema this repository's Dispatch declares, which declares plan_task. */
const SCHEMA = readFileSync(
  path.join(import.meta.dir, "../../../envoy/internal/dispatch/pmdoc/schema/blocks.json"),
  "utf8"
);

/** infra6073 of the split cases: the turn's own links INFRA-6571 ← INFRA-6424 and INFRA-6429 ←
 * INFRA-6571, of which INFRA-6424 and INFRA-6429 stood as INFRA-6073's children at the turn's start
 * and the turn filed INFRA-6571. */
const KASE = OwnerCase.parse({
  case: "infra6073",
  issue: "INFRA-6073",
  owner: "INFRA-6073",
  tree: "INFRA-3862",
  plans: ["INFRA-6073"],
  kind: "child",
  set: "split",
  links: [
    { child: "INFRA-6571", blocker: "INFRA-6424" },
    { child: "INFRA-6429", blocker: "INFRA-6571" },
  ],
});

/** The owner's plan as served at the turn's start: one task, then a section of its own. */
const PLAN = [
  "# Plan",
  "",
  ':::plan_task{#b steps="implementer tester reviewer acceptance:owner"}',
  "**Deliver:** the join of the children.",
  ":::",
  "",
  "## How task `b` runs",
  "",
  "MARK-SECTION-B",
  "",
].join("\n");
/** INFRA-6424's spec and plan, whose typed blocks and fences must stay text of the owner's plan. */
const SPEC_6424 = [
  "# The hub sends every unlisted client to the auth service",
  "",
  ":::requirement{#r-auth}",
  "MARK-SPEC-6424 The hub refuses a client it does not list.",
  ":::",
  "",
  "```sh",
  "kubectl get configmap",
  "```",
].join("\n");
const PLAN_6424 = [
  "# Plan",
  "",
  ':::plan_task{#x steps="implementer reviewer"}',
  "MARK-PLAN-6424 Change the hub's configuration.",
  ":::",
].join("\n");
const SPEC_6429 = "# Remove the members user\n\nMARK-SPEC-6429";

const issueRead = (key: string, fields: Record<string, unknown>) =>
  capturedAnswer(`/api/v1/issues/${key}`, {
    key,
    project: "INFRA",
    title: `The title of ${key}`,
    status: "todo",
    parent: null,
    artifacts: [],
    ...fields,
  });
/** The case's captured reads: the owner's issue and its plan, both ends that stood, each with its
 * documents, comments and events, a child that is no end, the owner's parent, the plans read and
 * the block schema. */
function readsOf(schema = SCHEMA): CapturedRead[] {
  return [
    issueRead("INFRA-6073", {
      status: "in_progress",
      parent: "INFRA-3862",
      primary_artifact_id: "art-spec",
      plan_artifact_id: "art-plan",
      artifacts: [
        { id: "art-spec", slug: "spec" },
        { id: "art-plan", slug: "plan-md" },
      ],
      children: [
        { key: "INFRA-6419", status: "done", title: "The renderer", blockers: [] },
        {
          key: "INFRA-6424",
          status: "in_progress",
          title: "The title of INFRA-6424",
          blockers: [{ key: "INFRA-6419", status: "done", title: "The renderer" }],
        },
        {
          key: "INFRA-6429",
          status: "todo",
          title: "The title of INFRA-6429",
          blockers: [
            { key: "INFRA-6424", status: "in_progress", title: "The title of INFRA-6424" },
          ],
        },
      ],
    }),
    capturedAnswer("/api/v1/issues/INFRA-6073/comments", []),
    capturedAnswer("/api/v1/artifacts/art-plan/text", {
      markdown: PLAN,
      version: 2,
      token: "sha256:captured",
    }),
    issueRead("INFRA-6424", {
      status: "in_progress",
      parent: "INFRA-6073",
      primary_artifact_id: "art-6424-spec",
      plan_artifact_id: "art-6424-plan",
      blocked_by: ["INFRA-6419"],
      artifacts: [
        { id: "art-6424-spec", slug: "spec" },
        { id: "art-6424-plan", slug: "plan-md" },
        { id: "art-6424-grants", slug: "grants-md" },
      ],
    }),
    capturedAnswer("/api/v1/issues/INFRA-6424/comments", [{ id: "cmt-1" }]),
    capturedAnswer("/api/v1/issues/INFRA-6424/events?after=112&limit=10", []),
    capturedAnswer("/api/v1/artifacts/art-6424-spec/text", { markdown: SPEC_6424 }),
    capturedAnswer("/api/v1/artifacts/art-6424-plan/text", { markdown: PLAN_6424 }),
    capturedAnswer("/api/v1/artifacts/art-6424-grants/text", { markdown: "MARK-GRANTS" }),
    issueRead("INFRA-6429", {
      parent: "INFRA-6073",
      primary_artifact_id: "art-6429-spec",
      plan_artifact_id: "",
      blocked_by: ["INFRA-6424"],
      artifacts: [{ id: "art-6429-spec", slug: "spec" }],
    }),
    capturedAnswer("/api/v1/artifacts/art-6429-spec/text", { markdown: SPEC_6429 }),
    issueRead("INFRA-3862", { status: "in_progress" }),
    capturedAnswer(plansPath("INFRA"), {
      project: "INFRA",
      issues: [],
    }),
    blockSchemaRead(schema),
  ];
}
/** infra6073's staged case, its captured reads `dispatch`, its world's fields `world` over its
 * own. */
function stagedOf(dispatch = readsOf(), world: Record<string, unknown> = {}): StagedCase {
  return StagedCase.parse({
    version: 1,
    id: "infra6073",
    issue: { key: "INFRA-6073", repository: "cybermonklabs/legion" },
    commit: "a".repeat(40),
    at: "2026-11-29T08:09:07.195Z",
    task: "From INFRA-6424's architect: please review v10.",
    dispatch,
    world: {
      role: "architect",
      moment: "planning",
      steps: ["planner", "implementer", "tester", "reviewer", "acceptance:owner"],
      github: [],
      task: "stored",
      writes: "answered",
      owner: "INFRA-6073",
      plans: ["INFRA-6073"],
      filed: ["INFRA-6571"],
      ...world,
    },
  });
}
const bodyOf = (staged: StagedCase, route: string) => {
  const read = staged.dispatch.find((each) => each.path === route);
  if (read === undefined || !("body" in read)) throw new Error(`no read of ${route}`);
  return JSON.parse(read.body);
};

describe("the fact of a case of split", () => {
  // Catches: an earlier sibling, an end of the turn's own link that stood at the turn's start, left
  // in the world as an issue (its read, comments, events or documents still answered, or the owner
  // still listing it as a child), or not made a task of the owner's plan as served then, with its
  // spec and plan as the task's text; a typed block of its spec or plan, a task among them, taken
  // into the owner's plan; a `needs` the turn's own link made in place of one that stood at the
  // turn's start; an end the turn filed given a place in the world; the staged case itself
  // changed; and a case.json that does not name each issue turned into a task with its status, or
  // each end the turn filed.
  test("an end that stood at the turn's start becomes a task of the owner's plan as served then, and an end the turn filed is nowhere in the world", () => {
    const staged = stagedOf();
    const before = structuredClone(staged);
    const { staged: world, tasks, filed } = splitWorld(KASE, staged);
    expect(staged).toEqual(before);
    expect(tasks).toEqual([
      { issue: "INFRA-6424", status: "in_progress", task: "infra-6424" },
      { issue: "INFRA-6429", status: "todo", task: "infra-6429" },
    ]);
    expect(filed).toEqual(["INFRA-6571"]);
    expect(world.dispatch.map((read) => read.path)).toEqual([
      "/api/v1/issues/INFRA-6073",
      "/api/v1/issues/INFRA-6073/comments",
      "/api/v1/artifacts/art-plan/text",
      "/api/v1/issues/INFRA-3862",
      "/api/v1/projects/INFRA/plans?planned_or_rated=true&limit=20",
      "/api/v1/schema/blocks",
    ]);
    expect(
      bodyOf(world, "/api/v1/issues/INFRA-6073").children.map((child: { key: string }) => child.key)
    ).toEqual(["INFRA-6419"]);
    const plan = bodyOf(world, "/api/v1/artifacts/art-plan/text");
    expect(plan.token).toBe(tokenOf(plan.markdown));
    expect(plan.version).toBe(2);
    // The owner's plan holds its own task and the two tasks, which the parser stores, and no block
    // of the spec or the plan they quote.
    expect(storedPlanTasks(plan.markdown).map((task) => [task.id, task.steps])).toEqual([
      ["b", "implementer tester reviewer acceptance:owner"],
      ["infra-6424", null],
      ["infra-6429", null],
    ]);
    const needs = storedText(plan.markdown)
      .blocks.find((block) => block.id === "infra-6429")
      ?.attributes?.find((attribute) => attribute.name === "needs")?.value;
    expect(needs).toBe("dispatch://INFRA-6073/artifact/plan-md#b-infra-6424");
    expect(
      storedText(plan.markdown).blocks.some((block) => ["x", "r-auth"].includes(block.id))
    ).toBe(false);
    const [head, rest] = plan.markdown.split("## How task `b` runs");
    expect(head).toContain(
      ':::plan_task{#infra-6424}\nThe title of INFRA-6424\n\nIts spec and its plan are the section "Task infra-6424" of this plan.\n:::'
    );
    expect(rest).toContain("MARK-SECTION-B");
    const section = rest?.split("## Task infra-6424")[1] ?? "";
    const quoted = (what: string, text: string, fence: string) =>
      `${what}:\n\n${fence}markdown\n${text}\n${fence}`;
    expect(section).toContain(quoted("The spec of task infra-6424", SPEC_6424, "````"));
    expect(section).toContain(quoted("The plan of task infra-6424", PLAN_6424, "```"));
    expect(section).toContain(quoted("The spec of task infra-6429", SPEC_6429, "```"));
    expect(section).not.toContain("The plan of task infra-6429");
    expect(world.world.fact).toBe(
      "The children become tasks of one plan, INFRA-6073's: of the ends of the turn's own blocked_by links (INFRA-6571 ← INFRA-6424, INFRA-6429 ← INFRA-6571), INFRA-6424 and INFRA-6429, which stood as its children at the turn's start, are tasks of its plan as served then (infra-6424, infra-6429), each with its issue's spec and plan as its text, and INFRA-6571, which the turn filed, stands nowhere at the turn's start."
    );
  });

  // Catches: a case whose every end the turn filed given a change of the world beyond its fact, or
  // one that does not name those ends as filed, so a case that turned no issue into a task would
  // not say why.
  test("a case whose ends the turn filed, each of them, changes no read of the world, names its fact and names each end as filed", () => {
    const filed = OwnerCase.parse({
      ...KASE,
      links: [{ child: "INFRA-6572", blocker: "INFRA-6571" }],
    });
    const staged = stagedOf(undefined, { filed: ["INFRA-6571", "INFRA-6572"] });
    const { staged: world, tasks, filed: ends } = splitWorld(filed, staged);
    expect({ tasks, filed: ends, dispatch: world.dispatch }).toEqual({
      tasks: [],
      filed: ["INFRA-6572", "INFRA-6571"],
      dispatch: staged.dispatch,
    });
    expect(world.world.fact).toBe(
      "The children become tasks of one plan, INFRA-6073's: of the ends of the turn's own blocked_by links (INFRA-6572 ← INFRA-6571), INFRA-6572 and INFRA-6571, which the turn filed, stand nowhere at the turn's start."
    );
  });

  // Catches: an end the turn filed left unnamed beside the end turned into a task, or an end that
  // stood at the turn's start named as filed.
  test("a case of one end that stood at the turn's start and one the turn filed names the one as a task and the other as filed", () => {
    const one = OwnerCase.parse({
      ...KASE,
      links: [{ child: "INFRA-6571", blocker: "INFRA-6424" }],
    });
    const { tasks, filed } = splitWorld(one, stagedOf());
    expect({ tasks, filed }).toEqual({
      tasks: [{ issue: "INFRA-6424", status: "in_progress", task: "infra-6424" }],
      filed: ["INFRA-6571"],
    });
  });

  // Catches: a world built where the staged case cannot hold the fact, with no word of why: a
  // schema in which no plan can hold a task, an end that stood whose read or whose plan's text the
  // capture lacks, an owner with no plan to hold a task, or a case that names a fact of its own.
  test("a staged case that cannot hold the fact is refused, naming why", () => {
    const without = (...paths: string[]) => readsOf().filter((read) => !paths.includes(read.path));
    const refusals: [StagedCase, string][] = [
      [
        stagedOf(without("/api/v1/issues/INFRA-6429")),
        "the staged case of infra6073 holds no read of INFRA-6429 (GET /api/v1/issues/INFRA-6429), which stood at the turn's start as INFRA-6073's child and is an end of the turn's own link INFRA-6429 ← INFRA-6571",
      ],
      [
        stagedOf(without("/api/v1/artifacts/art-6424-plan/text")),
        "the staged case of infra6073 holds no text of INFRA-6424's plan (GET /api/v1/artifacts/art-6424-plan/text), which its task's text needs",
      ],
      [
        stagedOf(readsOf(JSON.stringify({ version: 2, types: [{ name: "callout" }] }))),
        "the staged case of infra6073 is served a block schema (GET /api/v1/schema/blocks) that declares no plan_task, so no plan of the run can hold a task",
      ],
      [
        stagedOf(undefined, { fact: "Another fact." }),
        "the staged case of infra6073 names world.fact, and the fact of a case of split is the rig's own",
      ],
      [
        stagedOf(
          readsOf().map((read) =>
            read.path === "/api/v1/issues/INFRA-6073" && "body" in read
              ? {
                  ...read,
                  body: JSON.stringify({ ...JSON.parse(read.body), plan_artifact_id: "" }),
                }
              : read
          )
        ),
        "the staged case of infra6073 names INFRA-6424 and INFRA-6429, which stood at the turn's start, and INFRA-6073 had no plan then to hold them as tasks",
      ],
    ];
    for (const [staged, why] of refusals) expect(() => splitWorld(KASE, staged)).toThrow(why);
    // The control: the whole capture holds the fact.
    expect(splitWorld(KASE, stagedOf()).tasks).toHaveLength(2);
  });
});
