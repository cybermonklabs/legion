import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { readdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import {
  allowedGroupMasks,
  allPermutations,
  canonicalise,
  committedShape,
  countByBurnside,
  countFamily,
  countLabelledExact,
  enumeratePlans,
  FAMILIES,
  type FamilySpec,
  finalizePlan,
  fullBoundSpec,
  MAX_WRITE_PLANS,
  PLANS_DIR,
  type PlanShape,
  parseArgs,
  patternAssignments,
  permuteBasePlan,
  planShape,
  renderFamilyPlan,
  renderShard,
  SHAPES_FILE,
  SHARD_HOLDS,
  SHARD_KEEPS,
  SHARDS_DIR,
  samplePlans,
  shapeEquals,
  shardPlans,
  TEXTS,
  VIOLATES,
  writeCommand,
  writeFamily,
  writeFamilyPlan,
  writeShard,
} from "./families";
import {
  at,
  CORPUS_DIR,
  get,
  type Plan,
  planOf,
  renderPlanValue,
  type StepDef,
  shape,
  type TaskDef,
  writeFiles,
} from "./plans";
import { expectCommitted, scratchDirectories } from "./testing";

const scratch = scratchDirectories("plan-families-");

let ciShape1232: Plan[] | undefined;

/** The plans of ci_shape_1232, enumerated once for every test that reads them (about 15 s in the pod). */
function ciShape1232Plans(): Plan[] {
  ciShape1232 ??= enumeratePlans(FAMILIES.ci_shape_1232).plans;
  return ciShape1232;
}

/**
 * The `hold` and the `violate` properties of README.md's table of properties, by its Kind column: the properties
 * that the main modules of shards/ declare, each by its name.
 */
async function readmeProperties(): Promise<{ holds: string[]; violates: string[] }> {
  const readme = await readFile(join(PLANS_DIR, "..", "README.md"), "utf8");
  const start = readme.indexOf("\n## Properties\n");
  const end = readme.indexOf("\n## ", start + 1);
  expect(start).toBeGreaterThan(-1);
  const table = readme.slice(start, end);
  const named = (row: RegExp) => [...table.matchAll(row)].map((m) => at(m, 1));
  return {
    holds: named(/^\| [^|]+ \| `(\w+)` \| .* \| hold \|$/gm),
    violates: named(/^\| [^|]+ \| `(\w+)` \| .* \| violate \(finding\) \|$/gm),
  };
}

test("full-bound counter reproduces the first model's numbers", () => {
  const flat = (tasks: number, steps: number, roles: string): FamilySpec => ({
    tasks,
    steps,
    subowners: 0,
    levels: 1,
    roles,
    groups: "any",
    needs: "any",
    merges: "any",
    keys: "partitions",
    attests: "any",
    canonical: false,
  });

  expect(countLabelledExact(flat(2, 3, "ITRA"))).toBe(195_393n);
  expect(countLabelledExact(flat(3, 3, "ITRA"))).toBe(12_890_513n);
  expect(countLabelledExact(flat(3, 5, "ITRA"))).toBe(49_214_972_177n);
  expect(countLabelledExact(flat(3, 5, "ITR"))).toBe(13_258_129_623n);
  expect(countLabelledExact(flat(3, 4, "ITRA"))).toBe(933_386_513n);
  expect(countLabelledExact(flat(4, 5, "ITRA"))).toBe(36_829_495_783_441n);
  expect(countLabelledExact({ ...flat(3, 5, "ITRA"), keys: "fresh" })).toBe(992_438_017n);

  // Full CI bound with up to 1 sub-owner
  expect(countLabelledExact(fullBoundSpec(FAMILIES.ci_struct))).toBe(508_184_755_073n);
});

test("Burnside counter matches exact enumeration across options, sub-owners, and shape filters", () => {
  const specs: FamilySpec[] = [
    {
      tasks: 2,
      steps: 2,
      subowners: 0,
      levels: 1,
      roles: "ITRO",
      groups: "any",
      needs: "any",
      merges: "any",
      keys: "partitions",
      attests: "any",
      canonical: true,
    },
    {
      tasks: 2,
      steps: 3,
      subowners: 0,
      levels: 1,
      roles: "ITRO",
      groups: "tr",
      needs: "dag",
      merges: "any",
      keys: "patterns",
      attests: "any",
      canonical: true,
    },
    {
      tasks: 2,
      steps: 2,
      subowners: 1,
      levels: 1,
      roles: "ITRO",
      groups: "any",
      needs: "dag",
      merges: "any",
      keys: "patterns",
      attests: "any",
      canonical: true,
    },
    {
      tasks: 2,
      steps: 3,
      subowners: 1,
      levels: 1,
      roles: "ITRO",
      groups: "tr",
      needs: "dag",
      merges: "none",
      keys: "patterns",
      attests: "needs",
      canonical: true,
    },
    {
      tasks: 2,
      steps: 3,
      subowners: 0,
      levels: 1,
      roles: "ITRO",
      groups: "any",
      needs: "any",
      merges: "any",
      keys: "patterns",
      attests: "any",
      canonical: true,
      shape: {
        tasks: 2,
        parts: 0,
        depth: 1,
        steps: 3,
        sharedKeys: 1,
        separateMerges: 1,
        longestChain: 2,
      },
    },
  ];

  for (const spec of specs) {
    const b = countByBurnside(spec);
    const e = enumeratePlans(spec);
    expect(b.canonicalCount).toBe(BigInt(e.plans.length));
    expect(b.labelledCount).toBe(e.labelledCount);
  }
});

test("canonical form maps every renaming of the tasks of a flat or nested plan to one plan", () => {
  // 4-task nested plan with a sub-owner, two parts (one needing the other), a top-level attester,
  // a shared key across two tasks, and an owner-keyed acceptance step.
  const tasks: TaskDef[] = [
    {
      id: "sub",
      parent: -1,
      sub: true,
      subAgent: 1,
      needs: [],
      merges: true,
      attests: [],
      hasAttests: false,
      added: false,
    },
    {
      id: "p1",
      parent: 0,
      sub: false,
      subAgent: -1,
      needs: [],
      merges: false,
      attests: [],
      hasAttests: false,
      added: false,
    },
    {
      id: "p2",
      parent: 0,
      sub: false,
      subAgent: -1,
      needs: [1],
      merges: false,
      attests: [],
      hasAttests: false,
      added: false,
    },
    {
      id: "top",
      parent: -1,
      sub: false,
      subAgent: -1,
      needs: [0],
      merges: false,
      attests: [0],
      hasAttests: true,
      added: false,
    },
  ];
  const steps: StepDef[] = [
    { task: 1, role: "Impl", agent: 2, pos: 0, label: "implementer" },
    { task: 2, role: "Impl", agent: 2, pos: 0, label: "implementer" },
    { task: 2, role: "Other", agent: 1, pos: 1, label: "other" }, // sub-owner key
    { task: 3, role: "Test", agent: 3, pos: 0, label: "tester" },
    { task: 3, role: "Other", agent: 0, pos: 1, label: "other" }, // issue owner key
  ];

  const baseCanon = canonicalise(finalizePlan("base", tasks, steps));
  for (const perm of allPermutations(tasks.length)) {
    const renamed = permuteBasePlan(tasks, steps, perm);
    const permutedPlan: Plan = finalizePlan("renamed", renamed.tasks, renamed.steps);
    const c = canonicalise(permutedPlan);
    expect(c.key).toBe(baseCanon.key);
    expect(c.plan.tasks).toEqual(baseCanon.plan.tasks);
    expect(c.plan.steps).toEqual(baseCanon.plan.steps);
    expect(shape(permutedPlan)).toEqual(shape(baseCanon.plan));
  }
});

test("sampled families are deterministic for the same seed and differ for another", () => {
  const s1a = samplePlans({ ...FAMILIES.ci_sample, sample: 40, seed: 6542 });
  const s1b = samplePlans({ ...FAMILIES.ci_sample, sample: 40, seed: 6542 });
  const s2 = samplePlans({ ...FAMILIES.ci_sample, sample: 40, seed: 9999 });
  expect(s1a).toEqual(s1b);
  expect(s1a).not.toEqual(s2);
  // The exact sampler's plans at that seed, pinned, so that a change to the sampler that moves a draw fails here.
  expect(createHash("sha256").update(JSON.stringify(s1a)).digest("hex")).toBe(
    "c0c87bc726d8dea60120d199b2e2b6e5f2776b6562a1b325b9831be0fb97ec3c"
  );

  const sh1a = samplePlans(FAMILIES.ci_shape_1232_sample);
  const sh1b = samplePlans(FAMILIES.ci_shape_1232_sample);
  const sh2 = samplePlans({ ...FAMILIES.ci_shape_1232_sample, seed: 7777 });
  expect(sh1a).toEqual(sh1b);
  expect(sh1a).not.toEqual(sh2);
  expect(sh1a.length).toBeGreaterThan(0);
  expect(sh1a.length).toBeLessThanOrEqual(40);
  const wantSampleShape = FAMILIES.ci_shape_1232_sample.shape;
  expect(wantSampleShape).toBeDefined();
  if (wantSampleShape !== undefined) {
    for (const p of sh1a) {
      expect(shapeEquals(shape(p), wantSampleShape)).toBe(true);
    }
  }

  const l1a = samplePlans({ ...FAMILIES.sim12, sample: 25, seed: 6542 });
  const l1b = samplePlans({ ...FAMILIES.sim12, sample: 25, seed: 6542 });
  const l2 = samplePlans({ ...FAMILIES.sim12, sample: 25, seed: 1234 });
  expect(l1a).toEqual(l1b);
  expect(l1a).not.toEqual(l2);
});

test("groups=tr allows only Test/Review joined with following Test/Review/Other steps", () => {
  expect(allowedGroupMasks(["Test", "Review", "Other"], "tr")).toEqual([0, 2, 1, 3]);
  expect(allowedGroupMasks(["Impl", "Test", "Review"], "tr")).toEqual([0, 2]);
  expect(allowedGroupMasks(["Other", "Test", "Review"], "tr")).toEqual([0, 2]);
  expect(allowedGroupMasks(["Test", "Impl", "Review"], "tr")).toEqual([0]);
  expect(allowedGroupMasks(["Impl", "Test", "Review"], "any")).toEqual([0, 1, 2, 3]);
});

test("keys=patterns generates fresh plus each single-rule key sharing pattern", () => {
  const tasks: TaskDef[] = [
    {
      id: "t0",
      parent: -1,
      sub: false,
      subAgent: -1,
      needs: [],
      merges: false,
      attests: [],
      hasAttests: false,
      added: false,
    },
    {
      id: "t1",
      parent: -1,
      sub: false,
      subAgent: -1,
      needs: [0],
      merges: false,
      attests: [],
      hasAttests: false,
      added: false,
    },
  ];
  const steps: StepDef[] = [
    { task: 0, role: "Impl", agent: 1, pos: 0, label: "implementer" },
    { task: 0, role: "Review", agent: 2, pos: 1, label: "reviewer" },
    { task: 1, role: "Review", agent: 3, pos: 0, label: "reviewer" },
    { task: 1, role: "Other", agent: 4, pos: 1, label: "other" },
  ];
  // Expected:
  // 1. fresh: [1, 2, 3, 4]
  // 2b. self-attester Review(0) -> Impl(0): [1, 1, 2, 3]
  // 2b. cross-attester Review(1) -> Impl(0): [1, 2, 1, 3]
  // 2c. Review(0) + Review(1) shared: [1, 2, 2, 3]
  // 2d. Other(1) keyed owner (0): [1, 2, 3, 0]
  expect(patternAssignments(tasks, steps, 0)).toEqual([
    [1, 2, 3, 4],
    [1, 1, 2, 3],
    [1, 2, 1, 3],
    [1, 2, 2, 3],
    [1, 2, 3, 0],
  ]);
});

test("write refuses families exceeding 2,000 plans with their exact count", async () => {
  const out = await scratch();
  expect(countFamily(FAMILIES.ci_small).familyCount).toBe(100_321n);
  expect(countFamily(FAMILIES.ci_struct).familyCount).toBe(4_398_490n);
  expect(countFamily(FAMILIES.ci_shape_1232).familyCount).toBe(16_377n);
  expect(MAX_WRITE_PLANS).toBe(2_000);

  await expect(writeFamily("ci_small", FAMILIES.ci_small, out, "test")).rejects.toThrow("100,321");
  await expect(writeFamily("ci_struct", FAMILIES.ci_struct, out, "test")).rejects.toThrow(
    "4,398,490"
  );
  await expect(writeFamily("ci_shape_1232", FAMILIES.ci_shape_1232, out, "test")).rejects.toThrow(
    "16,377"
  );
});

test("the counters refuse a sibling group whose needs take more bits than a mask holds", () => {
  const sixFlat = {
    ...FAMILIES.ci_small,
    tasks: 6,
    steps: 6,
    shape: {
      tasks: 6,
      parts: 0,
      depth: 1,
      steps: 6,
      sharedKeys: 0,
      separateMerges: 6,
      longestChain: 1,
    },
  };
  expect(() => countFamily(sixFlat)).toThrow(
    "the needs of 6 tasks under one parent take 36 bits, more than the 30 of a needs mask"
  );
});

test("ci_shape_1232 contains canonicalised INFRA-1232-normal and every plan matches (3,0,1,5,0,1,2)", async () => {
  const corpusText = await readFile(join(CORPUS_DIR, "INFRA-1232-normal.md"), "utf8");
  const corpusPlan = planOf("INFRA-1232-normal", corpusText);
  const corpusKey = canonicalise(corpusPlan).key;

  const plans = ciShape1232Plans();
  expect(plans.length).toBe(16_377);
  const want = FAMILIES.ci_shape_1232.shape;
  expect(want).toBeDefined();
  let foundCorpus = false;
  if (want !== undefined) {
    for (const p of plans) {
      expect(shapeEquals(shape(p), want)).toBe(true);
      if (!foundCorpus && canonicalise(p).key === corpusKey) foundCorpus = true;
    }
  }
  expect(foundCorpus).toBe(true);
});

test("shards splits ci_shape_1232 into 16 shards of every 16th plan, each with two main modules, and refuses what names no shard", async () => {
  const plans = ciShape1232Plans();
  const sizes = Array.from({ length: 16 }, (_, k) => shardPlans(plans, 16, k).length);
  expect(sizes).toEqual([...Array(9).fill(1_024), ...Array(7).fill(1_023)]);
  expect(sizes.reduce((a, b) => a + b)).toBe(16_377);

  // The files of `families.ts shards ci_shape_1232 16 3`, whose hash is that of
  // `cat approved_3.qnt plans_3.qnt variant4_3.qnt | sha256sum` in the directory it writes.
  const args = ["shards", "ci_shape_1232", "16", "3"];
  expect(parseArgs(args)).toEqual({
    command: "shards",
    familyName: "ci_shape_1232",
    spec: FAMILIES.ci_shape_1232,
    count: 16,
    shard: 3,
    outDir: SHARDS_DIR,
  });
  expect(parseArgs([...args, "--out", "elsewhere"]).outDir).toBe("elsewhere");
  expect(() => parseArgs([...args, "--out"])).toThrow("missing value for --out");
  expect(() => parseArgs([...args, "--shapes", "shapes.json"])).toThrow(
    'unknown option "--shapes"'
  );
  const out = await scratch();
  await writeFiles(
    out,
    renderShard("ci_shape_1232", FAMILIES.ci_shape_1232, 16, 3, plans, writeCommand(args))
  );
  const files = (await readdir(out)).sort();
  expect(files).toEqual(["approved_3.qnt", "plans_3.qnt", "variant4_3.qnt"]);
  const hash = createHash("sha256");
  for (const file of files) hash.update(await readFile(join(out, file)));
  expect(hash.digest("hex")).toBe(
    "0d024c00d45ffb8e568ac4066fd54836fbf550c7949ee4460c5f8bcd571997f8"
  );
  // Each main module declares each `hold` property of README.md's table of properties (its Kind
  // column), which the deeper run's TLC checks on a shard.
  const { holds, violates } = await readmeProperties();
  expect(holds.length).toBeGreaterThan(0);
  expect([...SHARD_HOLDS].sort()).toEqual(holds.sort());
  // Each main module declares, after them, the `violate` properties of SHARD_KEEPS for its text,
  // each a `violate` property of that table: its `val <name> = wf::<name>` lines, as the deep run's
  // shard step reads them (sed's `^  val \([A-Za-z]*\) = wf::.*` in ci-job-models.yaml), are
  // exactly the properties of its one TLC run.
  expect(violates.length).toBeGreaterThan(0);
  for (const [text, keeps] of Object.entries(SHARD_KEEPS)) {
    for (const name of keeps) expect(violates).toContain(name);
    const main = await readFile(join(out, `${text}_3.qnt`), "utf8");
    const declared = [...main.matchAll(/^ {2}val ([A-Za-z]*) = wf::/gm)].map((m) => at(m, 1));
    expect(declared).toEqual([...SHARD_HOLDS, ...keeps]);
  }

  expect(() => parseArgs(["shards", "ci_shape", "16", "3"])).toThrow('unknown family "ci_shape"');
  for (const count of ["0", "-1", "1.5", "x"]) {
    expect(() => parseArgs(["shards", "ci_shape_1232", count, "0"])).toThrow(
      `the count of shards must be an integer of at least 1, got "${count}"`
    );
  }
  for (const shard of ["16", "-1", "1.5", "x"]) {
    expect(() => parseArgs(["shards", "ci_shape_1232", "16", shard])).toThrow(
      `the shard must be an integer in 0..15, got "${shard}"`
    );
  }
  const refused = await scratch();
  await expect(
    writeShard("ci_shape_1232", FAMILIES.ci_shape_1232, 8, 0, refused, "test")
  ).rejects.toThrow(
    "refusing to write shard 0 of 8 of ci_shape_1232: 2,048 plans exceeds limit of 2,000"
  );
  expect(await readdir(refused)).toEqual([]);
}, 60_000);

/** The plan `id` of the shape `s`, with a blank id for each task and a blank label for each step. */
function planOfShape(id: string, s: PlanShape): Plan {
  return {
    name: id,
    tasks: s.tasks.map((d) => ({ id: "", ...d })),
    steps: s.steps.map((step) => ({ ...step, label: "" })),
    addedFor: [],
  };
}

// The plans of the breaks over ci_shape_1232 that the deep run's setups part runs one by one, each with a text in
// which it breaks (README.md, "The deep run's parts"), and the shard of 16 that holds it and its place there.
const FAMILY_PLANS = [
  { id: "p662", text: "approved", shard: 6, local: 41 },
  { id: "p6406", text: "approved", shard: 6, local: 400 },
  { id: "p6031", text: "variant2", shard: 15, local: 376 },
] as const;

test("plan writes p662, p6406 and p6031 of ci_shape_1232 each alone under its text, with its shard's plans, as its committed shape", async () => {
  const plans = ciShape1232Plans();
  const spec = FAMILIES.ci_shape_1232;
  const { violates } = await readmeProperties();
  expect([...VIOLATES].sort()).toEqual(violates.sort());
  const uncommented = (quint: string) => quint.replace(/ \/\/ .*$/gm, "");
  for (const { id, text, shard, local } of FAMILY_PLANS) {
    const args = ["plan", "ci_shape_1232", "16", id, text];
    expect(parseArgs(args)).toEqual({
      command: "plan",
      familyName: "ci_shape_1232",
      spec,
      count: 16,
      planId: id,
      text,
      outDir: SHARDS_DIR,
      shapesFile: SHAPES_FILE,
    });
    const committed = await committedShape(SHAPES_FILE, "ci_shape_1232", id);
    const out = await scratch();
    await writeFiles(
      out,
      renderFamilyPlan("ci_shape_1232", spec, 16, plans, id, text, committed, writeCommand(args))
    );
    expect((await readdir(out)).sort()).toEqual([`${id}_${text}.qnt`, `plans_${shard}.qnt`]);
    // The shard's plans, as `shards` writes them, hold the plan of the committed shape under the name that the main
    // module imports.
    const shardFile = await readFile(join(out, `plans_${shard}.qnt`), "utf8");
    expect(
      renderShard("ci_shape_1232", spec, 16, shard, plans, writeCommand(args)).get(
        `plans_${shard}.qnt`
      )
    ).toBe(shardFile);
    const start = shardFile.indexOf(`  pure val p${local}: Plan = {\n`);
    expect(start).toBeGreaterThan(-1);
    const value = shardFile.slice(start, shardFile.indexOf("\n  }\n", start) + "\n  }".length);
    expect(uncommented(value)).toBe(
      uncommented(
        `  pure val p${local}: Plan = ${renderPlanValue(planOfShape(id, committed.shape as PlanShape))}`
      )
    );
    // The main module: that plan alone, under the text alone, at the family's bounds, as a shard's main module binds
    // them, with every `hold` and `violate` property by its name.
    const main = await readFile(join(out, `${id}_${text}.qnt`), "utf8");
    expect(main).toContain(`\nmodule ${id}_${text} {\n`);
    expect(main).toContain(
      `  import plans_ci_shape_1232_shard16_${shard} as shard from "./plans_${shard}"\n` +
        `  import workflow(PLANS = [shard::p${local}], TEXTS = Set("${text}"), SETUPS = List(), DROP = "", FOCUS = "",\n` +
        "    REDUCE = true, REDUCE_OUTSIDE = REDUCE_CHAINS_UNCODED, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,\n" +
        '    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = false) as wf from "../workflow"\n'
    );
    const declared = [...main.matchAll(/^ {2}val ([A-Za-z]*) = wf::/gm)].map((m) => at(m, 1));
    expect(declared).toEqual([...SHARD_HOLDS, ...VIOLATES]);
  }
}, 60_000);

test("plan refuses a plan that differs from its committed shape in one field, naming the plan and both shapes, and writes nothing", async () => {
  const plans = ciShape1232Plans();
  const spec = FAMILIES.ci_shape_1232;
  const committed = await committedShape(SHAPES_FILE, "ci_shape_1232", "p6031");
  const generated = JSON.stringify(planShape(at(plans, 6031)));
  expect(JSON.stringify(committed.shape)).toBe(generated);
  const refusal = (shape: unknown) => () =>
    renderFamilyPlan(
      "ci_shape_1232",
      spec,
      16,
      plans,
      "p6031",
      "variant2",
      { shape, file: "scratch.json" },
      "test"
    );
  const expectRefused = (shape: unknown, place: string) => {
    expect(refusal(shape)).toThrow(
      `plan p6031 of ci_shape_1232 differs from its committed shape in scratch.json: at ${place}, `
    );
    expect(refusal(shape)).toThrow(
      `\n  committed: ${JSON.stringify(shape)}\n  generator: ${generated}`
    );
  };
  // One field of each kind changed, each failing at its place.
  const changes: [list: string, index: number, field: string, value: unknown, place: string][] = [
    ["tasks", 0, "parent", 1, "tasks[0].parent"],
    ["tasks", 1, "sub", true, "tasks[1].sub"],
    ["tasks", 1, "subAgent", 5, "tasks[1].subAgent"],
    ["tasks", 0, "needs", [1], "tasks[0].needs[1]"],
    ["tasks", 2, "merges", true, "tasks[2].merges"],
    ["tasks", 0, "attests", [1], "tasks[0].attests[0]"],
    ["tasks", 0, "hasAttests", true, "tasks[0].hasAttests"],
    ["tasks", 2, "added", true, "tasks[2].added"],
    ["steps", 0, "task", 1, "steps[0].task"],
    ["steps", 1, "role", "Test", "steps[1].role"],
    ["steps", 2, "agent", 2, "steps[2].agent"],
    ["steps", 3, "pos", 1, "steps[3].pos"],
  ];
  for (const [list, index, field, value, place] of changes) {
    const shape = structuredClone(committed.shape) as Record<string, Record<string, unknown>[]>;
    at(get(shape, list), index)[field] = value;
    expectRefused(shape, place);
  }
  // A task more, and a step fewer.
  const more = structuredClone(committed.shape) as PlanShape;
  more.tasks.push({ ...at(more.tasks, 2) });
  expectRefused(more, "tasks[3]");
  const fewer = structuredClone(committed.shape) as PlanShape;
  fewer.steps.pop();
  expectRefused(fewer, "steps[4]");
  // The command checks before it writes: a scratch copy of the committed shapes with one field changed.
  const dir = await scratch();
  const shapes = JSON.parse(await readFile(SHAPES_FILE, "utf8"));
  shapes.ci_shape_1232.p6031.steps[4].role = "Impl";
  const file = join(dir, "plan-shapes.json");
  await writeFile(file, JSON.stringify(shapes));
  await expect(
    writeFamilyPlan("ci_shape_1232", spec, 16, "p6031", "variant2", join(dir, "out"), "test", file)
  ).rejects.toThrow(
    `plan p6031 of ci_shape_1232 differs from its committed shape in ${file}: at steps[4].role, the committed shape has "Impl" and the generator's plan "Other"`
  );
  expect(await readdir(dir)).toEqual(["plan-shapes.json"]);
}, 60_000);

test("plan refuses a plan id that is not p<n> or has no committed shape, a text that is none of the model's, and a shard of more than 2,000 plans", async () => {
  const spec = FAMILIES.ci_shape_1232;
  expect(
    parseArgs([
      "plan",
      "ci_shape_1232",
      "16",
      "p6031",
      "variant4",
      "--out",
      "elsewhere",
      "--shapes",
      "shapes.json",
    ])
  ).toMatchObject({ text: "variant4", outDir: "elsewhere", shapesFile: "shapes.json" });
  expect(() => parseArgs(["plan", "ci_shape_1232", "16", "p6031"])).toThrow(
    "usage: families.ts plan <family> <count> <plan id> <text>"
  );
  expect(() => parseArgs(["plan", "ci_shape", "16", "p6031", "variant2"])).toThrow(
    'unknown family "ci_shape"'
  );
  expect(() => parseArgs(["plan", "ci_shape_1232", "0", "p6031", "variant2"])).toThrow(
    'the count of shards must be an integer of at least 1, got "0"'
  );
  for (const id of ["6031", "p06031", "p-1", "q6031", "p6031x"]) {
    expect(() => parseArgs(["plan", "ci_shape_1232", "16", id, "variant2"])).toThrow(
      `the plan id must be p<n>, the plan's place in the family, got "${id}"`
    );
  }
  expect(TEXTS).toEqual(["approved", "variant", "variant2", "variant3", "variant4"]);
  for (const text of ["variant5", "Approved", ""]) {
    expect(() => parseArgs(["plan", "ci_shape_1232", "16", "p6031", text])).toThrow(
      `unknown text "${text}" (known: approved, variant, variant2, variant3, variant4)`
    );
  }
  expect(() =>
    parseArgs(["plan", "ci_shape_1232", "16", "p6031", "variant2", "--shard", "15"])
  ).toThrow('unknown option "--shard"');
  expect(() => parseArgs(["plan", "ci_shape_1232", "16", "p6031", "variant2", "--shapes"])).toThrow(
    "missing value for --shapes"
  );

  const out = await scratch();
  await expect(
    writeFamilyPlan("ci_shape_1232", spec, 16, "p1", "approved", out, "test")
  ).rejects.toThrow(
    `no committed shape of plan p1 of ci_shape_1232 in ${SHAPES_FILE}, which holds p662, p6031, p6406 of ci_shape_1232`
  );
  await expect(
    writeFamilyPlan("ci_small", FAMILIES.ci_small, 16, "p1", "approved", out, "test")
  ).rejects.toThrow(
    `no committed shape of plan p1 of ci_small in ${SHAPES_FILE}, which holds none of ci_small`
  );
  await expect(
    writeFamilyPlan("ci_shape_1232", spec, 8, "p6031", "variant2", out, "test")
  ).rejects.toThrow(
    "refusing to write shard 7 of 8 of ci_shape_1232: 2,047 plans exceeds limit of 2,000"
  );
  expect(await readdir(out)).toEqual([]);
  const committed = await committedShape(SHAPES_FILE, "ci_shape_1232", "p6031");
  expect(() =>
    renderFamilyPlan(
      "ci_shape_1232",
      spec,
      16,
      ciShape1232Plans(),
      "p16377",
      "variant2",
      committed,
      "test"
    )
  ).toThrow("no plan p16377 in ci_shape_1232, whose 16,377 plans are p0 to p16376");
}, 60_000);

test("sim12 generates plans with at least 12 tasks, 24 steps, and 3 levels of parts (depth 4)", () => {
  const plans = samplePlans(FAMILIES.sim12);
  expect(plans.length).toBe(FAMILIES.sim12.sample);
  for (const p of plans) {
    const s = shape(p);
    expect(s.tasks).toBeGreaterThanOrEqual(12);
    expect(s.steps).toBe(24);
    expect(s.depth).toBe(4);
    expect(s.parts).toBeGreaterThanOrEqual(3);
  }
  // Each step task has a step, so fewer steps than step tasks would pass the family's bound.
  expect(() => samplePlans({ ...FAMILIES.sim12, steps: 11 })).toThrow(
    "the sampler of large plans gives each of the --tasks 12 step tasks a step, so --steps must be at least 12, got 11"
  );
});

test("CLI parseArgs accepts named families and every flag", () => {
  const parsed = parseArgs([
    "count",
    "ci_struct",
    "--tasks",
    "2",
    "--steps",
    "4",
    "--subowners",
    "0",
    "--levels",
    "2",
    "--roles",
    "ITR",
    "--groups",
    "any",
    "--needs",
    "any",
    "--merges",
    "none",
    "--keys",
    "fresh",
    "--attests",
    "any",
    "--shape",
    "2,0,1,3,0,1,2",
    "--sample",
    "10",
    "--seed",
    "42",
    "--no-canonical",
  ]);
  expect(parsed.command).toBe("count");
  expect(parsed.familyName).toBe("ci_struct");
  expect(parsed.spec).toEqual({
    tasks: 2,
    steps: 4,
    subowners: 0,
    levels: 2,
    roles: "ITR",
    groups: "any",
    needs: "any",
    merges: "none",
    keys: "fresh",
    attests: "any",
    canonical: false,
    shape: {
      tasks: 2,
      parts: 0,
      depth: 1,
      steps: 3,
      sharedKeys: 0,
      separateMerges: 1,
      longestChain: 2,
    },
    sample: 10,
    seed: 42,
  });
});

test("every committed plans/*.qnt equals the writer's output", async () => {
  const committed = (await readdir(PLANS_DIR)).filter((f) => f.endsWith(".qnt")).sort();
  expect(committed).toEqual(["ci_shape_1232_sample.qnt", "sim12.qnt"]);
  const out = await scratch();
  const families: Readonly<Record<string, FamilySpec>> = FAMILIES;
  for (const file of committed) {
    const familyName = file.slice(0, -".qnt".length);
    const spec = get(families, familyName);
    const command = writeCommand(["write", familyName]);
    await writeFamily(familyName, spec, out, command);
    await expectCommitted(out, PLANS_DIR, [file], command);
  }
}, 60_000);
