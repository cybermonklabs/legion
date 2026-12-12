import { expect, test } from "bun:test";
import { readdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  CORPUS_DIR,
  checkPlans,
  extractPlans,
  planOf,
  readPlans,
  type Shape,
  shape,
  writeCorpus,
} from "./plans";
import { expectCommitted } from "./testing";

const scratch = temporaryDirectories("plan-corpus-");

const ref = (id: string) => `dispatch://ACME-1/artifact/plan-md#b-${id}`;

test("every committed corpus/*.qnt is the output of gen/plans.ts", async () => {
  const out = scratch();
  const written = (await writeCorpus(CORPUS_DIR, out)).sort();
  const committed = (await readdir(CORPUS_DIR)).filter((f) => f.endsWith(".qnt")).sort();
  expect(committed).toEqual(written);
  await expectCommitted(
    out,
    CORPUS_DIR,
    written,
    "bun tests/models/plan-workflow/gen/plans.ts write"
  );
});

test("the shape of INFRA-1232 normal is its hand count by the README's rule", async () => {
  const text = await readFile(join(CORPUS_DIR, "INFRA-1232-normal.md"), "utf8");
  const hand: Shape = {
    tasks: 3, // rollout-evidence, reader-record, root-verdict: no block has an added task above it
    parts: 0, // no block has a parent
    depth: 1, // each task's lineage is itself
    steps: 5, // implementer, implementer, then tester, reviewer and acceptance:owner of root-verdict
    sharedKeys: 0, // agent 0 (acceptance:owner) is in root-verdict alone, the rest are unkeyed
    separateMerges: 1, // root-verdict: at the top and no task needs it; no block has merges
    longestChain: 2, // rollout-evidence (or reader-record), then root-verdict, which needs both
  };
  expect(shape(planOf("INFRA-1232-normal", text))).toEqual(hand);
});

const FIELDS: Record<string, keyof Shape> = {
  Tasks: "tasks",
  Parts: "parts",
  Depth: "depth",
  Steps: "steps",
  "Shared keys": "sharedKeys",
  "Separate merges": "separateMerges",
  "Longest chain": "longestChain",
};

test("corpus/README.md has each plan's source row and its shape by the script in the Model column", async () => {
  const readme = (await readFile(join(CORPUS_DIR, "README.md"), "utf8")).split("\n");
  const plans = await readPlans(CORPUS_DIR);
  for (const p of plans) {
    const [, issue, variant] = /^(INFRA-\d+)-(normal|speed)$/.exec(p.name) ?? [];
    const source =
      `| [${p.name}.md](${p.name}.md) | dispatch://${issue} | ` +
      `dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section \`## ${issue}, ${variant}\` | ${variant} |`;
    expect(readme).toContain(source);
    const heading = readme.indexOf(`### ${p.name}`);
    expect(heading).toBeGreaterThan(-1);
    const rows = new Map<string, number>();
    for (const line of readme.slice(heading + 1)) {
      if (line.startsWith("#")) break;
      const [, label, value] = line.split("|").map((c) => c.trim());
      const field = label !== undefined && Object.hasOwn(FIELDS, label) ? FIELDS[label] : undefined;
      if (field !== undefined) rows.set(field, Number(value));
    }
    expect({ plan: p.name, ...Object.fromEntries(rows) }).toEqual({ plan: p.name, ...shape(p) });
  }
});

test("a task block with neither steps nor owner gets R5's default steps", () => {
  const p = planOf("default", `:::plan_task{#a}\n:::\n`);
  expect(p.steps.map(({ role, agent, pos, label }) => ({ role, agent, pos, label }))).toEqual([
    { role: "Other", agent: 1, pos: 0, label: "planner" },
    { role: "Impl", agent: 2, pos: 1, label: "implementer" },
    { role: "Test", agent: 3, pos: 2, label: "tester" },
    { role: "Review", agent: 4, pos: 2, label: "reviewer" },
    { role: "Other", agent: 0, pos: 3, label: "acceptance:owner" },
  ]);
});

test("unknown deployment roles, including prototype names, are Other", () => {
  const roles = [
    "implementer",
    "tester",
    "reviewer",
    "constructor",
    "toString",
    "__proto__",
    "planner",
  ];
  const p = planOf("roles", `:::plan_task{#a steps="${roles.join(" ")}"}`);
  expect(p.steps.map((s) => s.role)).toEqual([
    "Impl",
    "Test",
    "Review",
    "Other",
    "Other",
    "Other",
    "Other",
  ]);
  expect(p.steps.map((s) => s.label)).toEqual(roles);
});

test("agents: owner keys, keys shared across the plan, and the added part of a sub-owner task", () => {
  const p = planOf(
    "agents",
    [
      `:::plan_task{#a steps="implementer:k reviewer acceptance:owner"}`,
      `:::plan_task{#s owner="architect" merges="true"}`,
      `:::plan_task{#s1 parent="${ref("s")}" steps="implementer:k tester+reviewer:r"}`,
      `:::plan_task{#s2 parent="${ref("s")}" needs="${ref("s1")}" steps="reviewer:r acceptance:owner"}`,
      "",
    ].join("\n")
  );
  expect(
    p.tasks.map((d) => [d.id, d.parent, d.sub, d.subAgent, d.needs, d.merges, d.added])
  ).toEqual([
    ["a", -1, false, -1, [], false, false],
    ["s", -1, true, 1, [], true, false],
    ["s1", 1, false, -1, [], false, false],
    ["s2", 1, false, -1, [2], false, false],
    ["s+added1", 1, false, -1, [2, 3], false, true],
  ]);
  expect(p.steps.map((s) => [s.task, s.label, s.agent])).toEqual([
    [0, "implementer:k", 2],
    [0, "reviewer", 3],
    [0, "acceptance:owner", 0],
    [2, "implementer:k", 2],
    [2, "tester", 4],
    [2, "reviewer:r", 5],
    [3, "reviewer:r", 5],
    [3, "acceptance:owner", 1],
    [4, "implementer", 6],
    [4, "tester", 7],
  ]);
  expect(p.addedFor).toEqual([{ task: 1, reason: "it merges by itself" }]);
  expect(shape(p)).toEqual({
    tasks: 4,
    parts: 2,
    depth: 2,
    steps: 8,
    sharedKeys: 2,
    separateMerges: 2,
    longestChain: 2,
  });
});

test("a sub-owner task that a step outside it attests gets an added part; one only needed does not", () => {
  const plan = (attests: string) =>
    planOf(
      "attested",
      [
        `:::plan_task{#s owner="architect"}`,
        `:::plan_task{#s1 parent="${ref("s")}" steps="implementer reviewer"}`,
        `:::plan_task{#t needs="${ref("s")}" steps="${attests}"}`,
        "",
      ].join("\n")
    );
  expect(plan("tester").addedFor).toEqual([{ task: 0, reason: "a step outside it attests it" }]);
  expect(plan("implementer tester").addedFor).toEqual([]);
});

test.each([
  [
    "an element with steps",
    `:::plan_task{#a steps="implementer reviewer"}\n:::plan_task{#e parent="${ref("a")}" steps="implementer"}\n`,
    "element.md:2: block #e is an element: its parent #a has no owner, and a plan of the model has no element",
  ],
  [
    "a parent that names no block",
    `:::plan_task{#a parent="${ref("gone")}" steps="implementer reviewer"}\n`,
    "element.md:1: block #a has parent #gone, which is no block of the plan",
  ],
  [
    "a need that names no block",
    `:::plan_task{#a needs="${ref("gone")}" steps="implementer reviewer"}\n`,
    "element.md:1: block #a has needs #gone, which is no block of the plan",
  ],
  [
    "a reference that names no block id",
    `:::plan_task{#a attests="dispatch://ACME-1/artifact/plan-md" steps="tester"}\n`,
    'element.md:1: "dispatch://ACME-1/artifact/plan-md" names no block (#b-<id>)',
  ],
  [
    "two parents",
    `:::plan_task{#s owner="architect"}\n:::plan_task{#a parent="${ref("s")} ${ref("s")}" steps="implementer"}\n`,
    "element.md:2: block #a has two parents",
  ],
  [
    "a second block with one id",
    `:::plan_task{#a steps="implementer"}\n:::plan_task{#a steps="tester"}\n`,
    "element.md:2: a second block #a",
  ],
  [
    "a step that is not role or role:key",
    `:::plan_task{#a steps="implementer tester+:k"}\n`,
    'element.md:1: block #a has a step ":k" that is not role or role:key',
  ],
  [
    "a merges that is not true or false",
    `:::plan_task{#a steps="implementer reviewer" merges="yes"}\n`,
    'element.md:1: block #a has merges="yes"',
  ],
  [
    "a block with no id",
    `:::plan_task{steps="implementer reviewer"}\n`,
    "element.md:1: a plan_task with no #id",
  ],
  [
    "attributes that cannot be read",
    `:::plan_task{#a steps=implementer}\n`,
    'element.md:1: cannot read the attributes from " steps=implementer"',
  ],
  [
    "a second attribute of one name",
    `:::plan_task{#a steps="implementer" steps="tester"}\n`,
    "element.md:1: a second steps",
  ],
  ["a second id", `:::plan_task{#a #b}\n`, "element.md:1: a second id #b"],
  [
    "a plan_task line that is not a directive",
    `:::plan_task #a\n`,
    "element.md:1: a plan_task line",
  ],
])("refuses %s", (_, text, message) => {
  expect(() => planOf("element", text)).toThrow(message);
});

test("extract keeps each task block's opening line as written and its closing, and no text", () => {
  const a = `:::plan_task{#a needs="${ref("b")}" steps="implementer tester+reviewer" serves="x y"}`;
  const doc = [
    "# Plan corpus",
    "",
    "## INFRA-1, normal",
    "",
    "Issue: dispatch://INFRA-1.",
    "",
    "```md",
    "# A heading of the plan, with private words",
    "",
    a,
    "What task a does.",
    "## Not a section",
    ":::",
    "",
    "<!-- a comment between blocks -->",
    "```",
    "",
    "```md",
    ':::plan_task{#b steps="tester"}',
    ":::",
    "```",
    "",
    "### Shape",
    "",
    "## Notes",
    "",
    "```md",
    ':::plan_task{#n steps="tester"}',
    ":::",
    "```",
    "",
    "## INFRA-2, speed",
    "",
    "```md",
    ':::plan_task{#c owner="architect"}',
    "Text.",
    ":::",
    "```",
    "",
  ].join("\n");
  expect([...extractPlans(doc)]).toEqual([
    ["INFRA-1-normal", `${a}\n:::\n\n:::plan_task{#b steps="tester"}\n:::\n`],
    ["INFRA-2-speed", ':::plan_task{#c owner="architect"}\n:::\n'],
  ]);
  expect(() => extractPlans("## INFRA-1, normal\n## INFRA-1, normal\n")).toThrow(
    "plan-corpus.md:2: a second section ## INFRA-1, normal"
  );
  expect(() => extractPlans("## INFRA-1, normal\n```md\none\n")).toThrow(
    "plan-corpus.md: a fenced md block has no end"
  );
  expect(() => extractPlans("## INFRA-1, normal\n```md\nno block\n```\n")).toThrow(
    "plan-corpus.md: the section of INFRA-1-normal has no plan_task block"
  );
  expect(() =>
    extractPlans("## INFRA-1, normal\n```md\n:::plan_task{#a}\n:::plan_task{#b}\n:::\n```\n")
  ).toThrow("plan-corpus.md:3: a plan_task block with no closing ::: in its fenced block");
  expect(() => extractPlans("## INFRA-1, normal\n```md\n:::plan_task{#a}\ntext\n```\n")).toThrow(
    "plan-corpus.md:3: a plan_task block with no closing ::: in its fenced block"
  );
});

test("extract --check names each plan file that differs from the document, and writes nothing", async () => {
  const doc = [
    "## INFRA-1, normal",
    "```md",
    ':::plan_task{#a steps="implementer reviewer"}',
    "What a does.",
    ":::",
    "```",
    "## INFRA-2, speed",
    "```md",
    ':::plan_task{#b steps="implementer tester"}',
    ":::",
    "",
    ':::plan_task{#c needs="dispatch://ACME-1/artifact/plan-md#b-b" steps="reviewer"}',
    ":::",
    "```",
    "",
  ].join("\n");
  const corpus = scratch();
  const match = ':::plan_task{#a steps="implementer reviewer"}\n:::\n';
  const differs = ':::plan_task{#b steps="implementer"}\n:::\n';
  await writeFile(join(corpus, "INFRA-1-normal.md"), match);
  await writeFile(join(corpus, "INFRA-2-speed.md"), differs);
  expect(await checkPlans(doc, corpus)).toEqual({
    compared: 2,
    differences: [
      'corpus/INFRA-2-speed.md:1: committed ":::plan_task{#b steps=\\"implementer\\"}", ' +
        'extract writes ":::plan_task{#b steps=\\"implementer tester\\"}"',
    ],
  });
  expect(await readFile(join(corpus, "INFRA-1-normal.md"), "utf8")).toBe(match);
  expect(await readFile(join(corpus, "INFRA-2-speed.md"), "utf8")).toBe(differs);
  expect((await readdir(corpus)).sort()).toEqual(["INFRA-1-normal.md", "INFRA-2-speed.md"]);
  const other = scratch();
  await writeFile(join(other, "INFRA-3-normal.md"), match);
  expect(await checkPlans(doc, other)).toEqual({
    compared: 0,
    differences: [
      "corpus/INFRA-1-normal.md: no committed file",
      "corpus/INFRA-2-speed.md: no committed file",
      "corpus/INFRA-3-normal.md: no section of the document",
    ],
  });
});
