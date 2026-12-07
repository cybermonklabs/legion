import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { readdir, readFile } from "node:fs/promises";
import { join } from "node:path";
import {
  allowedGroupMasks,
  allPermutations,
  canonicalise,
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
  parseArgs,
  patternAssignments,
  permuteBasePlan,
  renderShard,
  SHARD_HOLDS,
  SHARD_KEEPS,
  SHARDS_DIR,
  samplePlans,
  shapeEquals,
  shardPlans,
  writeCommand,
  writeFamily,
  writeShard,
} from "./families";
import {
  at,
  CORPUS_DIR,
  get,
  type Plan,
  planOf,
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
  // `cat approved_3.qnt plans_3.qnt variant2_3.qnt | sha256sum` in the directory it writes.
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
  const out = await scratch();
  await writeFiles(
    out,
    renderShard("ci_shape_1232", FAMILIES.ci_shape_1232, 16, 3, plans, writeCommand(args))
  );
  const files = (await readdir(out)).sort();
  expect(files).toEqual(["approved_3.qnt", "plans_3.qnt", "variant2_3.qnt"]);
  const hash = createHash("sha256");
  for (const file of files) hash.update(await readFile(join(out, file)));
  expect(hash.digest("hex")).toBe(
    "e8cbc3b9b9f326a342916841e4394daa3b5c72f563cca18c68bfdcd0ff405be6"
  );
  // Each main module declares each `hold` property of README.md's table of properties (its Kind
  // column), which the deeper run's TLC checks on a shard.
  const readme = await readFile(join(PLANS_DIR, "..", "README.md"), "utf8");
  const start = readme.indexOf("\n## Properties\n");
  const end = readme.indexOf("\n## ", start + 1);
  expect(start).toBeGreaterThan(-1);
  const holds = [
    ...readme.slice(start, end).matchAll(/^\| [^|]+ \| `(\w+)` \| .* \| hold \|$/gm),
  ].map((m) => at(m, 1));
  expect(holds.length).toBeGreaterThan(0);
  expect([...SHARD_HOLDS].sort()).toEqual(holds.sort());
  // Each main module declares, after them, the `violate` properties of SHARD_KEEPS for its text,
  // each a `violate` property of that table: its `val <name> = wf::<name>` lines, as the deep run's
  // shard step reads them (sed's `^  val \([A-Za-z]*\) = wf::.*` in ci-job-models.yaml), are
  // exactly the properties of its one TLC run.
  const violates = [
    ...readme.slice(start, end).matchAll(/^\| [^|]+ \| `(\w+)` \| .* \| violate \(finding\) \|$/gm),
  ].map((m) => at(m, 1));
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
