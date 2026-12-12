import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { readdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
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
  parseCorpusArgs,
  parseProbeArgs,
  patternAssignments,
  permuteBasePlan,
  planShape,
  renderCorpusData,
  renderFamilyPlan,
  renderShard,
  SHAPES_FILE,
  SHARDS_DIR,
  samplePlans,
  shapeEquals,
  shardPlans,
  TEXTS,
  writeCommand,
  writeCorpusData,
  writeFamily,
  writeFamilyPlan,
  writeProbeData,
  writeShard,
} from "./families";
import {
  at,
  CORPUS_DIR,
  get,
  type Plan,
  planOf,
  type Role,
  renderPlanValue,
  type StepDef,
  shape,
  type TaskDef,
  writeFiles,
} from "./plans";
import { expectCommitted } from "./testing";

const scratch = temporaryDirectories("plan-families-");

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
  const out = scratch();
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

test("shards splits ci_shape_1232 into 16 shards of every 16th plan, each with its main module, and refuses what names no shard", async () => {
  const plans = ciShape1232Plans();
  const sizes = Array.from({ length: 16 }, (_, k) => shardPlans(plans, 16, k).length);
  expect(sizes).toEqual([...Array(9).fill(1_024), ...Array(7).fill(1_023)]);
  expect(sizes.reduce((a, b) => a + b)).toBe(16_377);

  // The files emitted by `families.ts shards ci_shape_1232 16 3`.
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
  const out = scratch();
  await writeFiles(
    out,
    renderShard("ci_shape_1232", FAMILIES.ci_shape_1232, 16, 3, plans, writeCommand(args))
  );
  const files = (await readdir(out)).sort();
  expect(files).toEqual(["approved_3.qnt", "plans_3.qnt", "plans_data_3.tla"]);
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
  const refused = scratch();
  await expect(
    writeShard("ci_shape_1232", FAMILIES.ci_shape_1232, 8, 0, refused, "test")
  ).rejects.toThrow(
    "refusing to write shard 0 of 8 of ci_shape_1232: 2,048 plans exceeds limit of 2,000"
  );
  expect(await readdir(refused)).toEqual([]);
});

/** The name each definition `p<n>` of a shard's file gives its plan, by the pattern of the definition's first line. */
function planNames(text: string, definition: RegExp): Map<string, string> {
  return new Map([...text.matchAll(definition)].map((m) => [at(m, 1), at(m, 2)]));
}

test("the deep run's 512 shards of ci_shape_1232 hold each plan of the family once and no other plan, 32 plans each to shard 504 and 31 from 505, and each shard's data module holds the plans of plans_<shard>.qnt in their order", () => {
  const plans = ciShape1232Plans();
  const shards = Array.from({ length: 512 }, (_, k) => {
    const files = renderShard(
      "ci_shape_1232",
      FAMILIES.ci_shape_1232,
      512,
      k,
      plans,
      writeCommand(["shards", "ci_shape_1232", "512", `${k}`])
    );
    const data = files.get(`plans_data_${k}.tla`) ?? "";
    // The shard's plan list, PlansData, which the shard's TLC part binds, and the name of each plan it defines.
    const dataList = (/^PlansData == <<(.*)>>$/m.exec(data)?.[1] ?? "").split(", ");
    const dataNames = planNames(data, /^(p\d+) == \[name \|-> "([^"]+)",$/gm);
    return { files, data, dataList, dataNames };
  });
  // Each plan name that the 512 data modules list, with the shard of each listing: a plan listed twice has two.
  const seen = new Map<string, number[]>();
  for (const [k, { dataList, dataNames }] of shards.entries()) {
    for (const p of dataList) {
      const name = dataNames.get(p) ?? `${p}, which shard ${k} lists and does not define`;
      seen.set(name, [...(seen.get(name) ?? []), k]);
    }
  }
  const family = new Set(plans.map((p) => p.name));
  const missing = [...family].filter((name) => !seen.has(name));
  const duplicates = [...seen]
    .filter(([, ks]) => ks.length > 1)
    .map(([name, ks]) => `${name} in shards ${ks.join(", ")}`);
  const extra = [...seen.keys()].filter((name) => !family.has(name));
  expect(missing, `no data module of the 512 lists ${missing.join(", ")}`).toEqual([]);
  expect(duplicates, `a plan is listed more than once: ${duplicates.join("; ")}`).toEqual([]);
  expect(extra, `the data modules list plans ci_shape_1232 lacks: ${extra.join(", ")}`).toEqual([]);
  const sizes = shards.map(({ dataList }) => dataList.length);
  expect(sizes).toEqual([...Array(505).fill(32), ...Array(7).fill(31)]);
  expect(sizes.reduce((a, b) => a + b)).toBe(16_377);
  for (const [k, { files, data, dataList, dataNames }] of shards.entries()) {
    expect([...files.keys()].sort()).toEqual([
      `approved_${k}.qnt`,
      `plans_${k}.qnt`,
      `plans_data_${k}.tla`,
    ]);
    const quint = files.get(`plans_${k}.qnt`) ?? "";
    // The shard's plan list: PLANS of plans_<k>.qnt, which the shard's main module checks, each by its name.
    const quintList =
      quint.slice(quint.indexOf("  pure val PLANS: List[Plan] = ")).match(/\bp\d+\b/g) ?? [];
    const quintNames = planNames(quint, /^ {2}pure val (p\d+): Plan = \{\n {4}name: "([^"]+)",$/gm);
    expect(dataList).toEqual(quintList);
    expect(dataList.map((p) => dataNames.get(p))).toEqual(quintList.map((p) => quintNames.get(p)));
    expect(dataList.map((p) => dataNames.get(p))).toEqual(
      shardPlans(plans, 512, k).map((p) => p.name)
    );
    expect(data.startsWith(`---- MODULE plans_data_${k} ----\n`)).toBe(true);
  }
});

/**
 * The definitions of a TLA+ text by name, each body with no whitespace: its comments, its module's first and last
 * lines and its EXTENDS left out, and a definition being what one blank line ends.
 */
function tlaDefinitions(text: string): Map<string, string> {
  const chunks = text
    .replace(/\(\*[\s\S]*?\*\)/g, "")
    .replace(/^(?:\\\*.*|-+ MODULE .*|EXTENDS .*|====)$/gm, "")
    .split(/\n\s*\n/);
  const definitions = new Map<string, string>();
  for (const chunk of chunks) {
    const m = /^\s*(\w+) ==([\s\S]*)$/.exec(chunk);
    if (m) definitions.set(at(m, 1), at(m, 2).replace(/\s+/g, ""));
  }
  return definitions;
}

test("the data module of shard 0 of 2048 writes each plan and the sequence of them as Quint's compile of the shard's own main module does", async () => {
  const compiled = tlaDefinitions(
    await readFile(join(import.meta.dir, "testdata", "compiled-plans-shard-2048-0.txt"), "utf8")
  );
  // The compiled module names each role constructor's value and each plan with the prefix of its import, `shard_`.
  const roles = ["Impl", "Tester", "Review", "Other"];
  for (const role of roles)
    expect(compiled.get(`shard_${role}`)).toBe(`Variant("${role}",[tag|->"UNIT"])`);
  const inline = (body: string) =>
    body
      .replace(
        /\bshard_(Impl|Tester|Review|Other)\b/g,
        (_, role: string) => `Variant("${role}",[tag|->"UNIT"])`
      )
      .replace(/\(shard_(p\d+)\)|\bshard_(p\d+)\b/g, (_, a?: string, b?: string) => a ?? b ?? "");
  const plans = shardPlans(ciShape1232Plans(), 2048, 0);
  expect(plans.map((p) => p.name)).toEqual([0, 1, 2, 3, 4, 5, 6, 7].map((i) => `p${i * 2048}`));
  const data = tlaDefinitions(
    renderShard("ci_shape_1232", FAMILIES.ci_shape_1232, 2048, 0, ciShape1232Plans(), "test").get(
      "plans_data_0.tla"
    ) ?? ""
  );
  expect([...data.keys()]).toEqual([...plans.map((_, i) => `p${i}`), "PlansData"]);
  for (const [i] of plans.entries()) {
    expect(data.get(`p${i}`)).toBe(inline(compiled.get(`shard_p${i}`) ?? ""));
  }
  expect(data.get("PlansData")).toBe(inline(compiled.get("shard_PLANS") ?? ""));
  // The kinds these eight plans hold, each in the compiled module's own notation: a record, a map as SetAsFun, a
  // negative integer, FALSE, an empty and a nonempty set of integers, and every role.
  const all = [...data.values()].join("");
  for (const kind of [
    "[name|->",
    "SetAsFun({<<",
    "parent|->-1",
    "sub|->FALSE",
    "attests|->{}",
    "needs|->{1,2}",
  ]) {
    expect(all).toContain(kind);
  }
  for (const role of roles) expect(all).toContain(`role|->Variant("${role}",[tag|->"UNIT"])`);
});

test("corpus writes a corpus plan alone as a data module that holds each field of its committed Quint value in the compiled encoding, and refuses what names no corpus plan", async () => {
  expect(parseCorpusArgs(["corpus", "INFRA-1232-normal"])).toEqual({
    planName: "INFRA-1232-normal",
    outDir: SHARDS_DIR,
  });
  expect(parseCorpusArgs(["corpus", "INFRA-1232-normal", "--out", "elsewhere"]).outDir).toBe(
    "elsewhere"
  );
  expect(() => parseCorpusArgs(["corpus"])).toThrow(
    "usage: families.ts corpus <plan> [--out <dir>]"
  );
  expect(() => parseCorpusArgs(["corpus", "INFRA-1232-normal", "--shapes", "x"])).toThrow(
    'unknown option "--shapes"'
  );
  const refused = scratch();
  await expect(writeCorpusData("INFRA-1-normal", refused, "test")).rejects.toThrow(
    `no corpus plan "INFRA-1-normal" in ${CORPUS_DIR} (known: INFRA-1042-normal, INFRA-1042-speed, INFRA-1232-normal,`
  );
  expect(await readdir(refused)).toEqual([]);

  // Each field of the committed corpus/<plan>.qnt, which corpus_<plan>_approved.qnt compiles, in the notation of
  // testdata/compiled-plans-shard-2048-0.txt: a bool TRUE or FALSE, a set of integers in braces, a role a Variant.
  const bool = (quint: string) => quint.toUpperCase();
  const set = (quint: string) => `{${quint}}`;
  const task =
    /^ {6}(\d+) -> \{ parent: (-?\d+), sub: (\w+), subAgent: (-?\d+), needs: Set\(([^)]*)\), merges: (\w+), attests: Set\(([^)]*)\), hasAttests: (\w+), added: (\w+) \}/gm;
  const step = /^ {6}(\d+) -> \{ task: (\d+), role: (\w+), agent: (\d+), pos: (\d+) \}/gm;
  const names = (await readdir(CORPUS_DIR))
    .filter((f) => /^INFRA-.*\.md$/.test(f))
    .map((f) => f.slice(0, -3));
  expect(names.length).toBe(14);
  let trues = 0;
  for (const name of names) {
    const out = scratch();
    const command = writeCommand(["corpus", name]);
    const path = await writeCorpusData(name, out, command);
    const module = `plans_data_${name.replaceAll("-", "_")}`;
    expect(path).toBe(join(out, `${module}.tla`));
    const text = await readFile(path, "utf8");
    expect(text).toBe(
      renderCorpusData(
        planOf(name, await readFile(join(CORPUS_DIR, `${name}.md`), "utf8")),
        command
      )[1]
    );
    expect(text.startsWith(`---- MODULE ${module} ----\n`)).toBe(true);
    const quint = await readFile(join(CORPUS_DIR, `${name}.qnt`), "utf8");
    const tasks = [...quint.matchAll(task)].map(
      (m) =>
        `<<${at(m, 1)},[parent|->${at(m, 2)},sub|->${bool(at(m, 3))},subAgent|->${at(m, 4)},needs|->${set(at(m, 5))},` +
        `merges|->${bool(at(m, 6))},attests|->${set(at(m, 7))},hasAttests|->${bool(at(m, 8))},added|->${bool(at(m, 9))}]>>`
    );
    const steps = [...quint.matchAll(step)].map(
      (m) =>
        `<<${at(m, 1)},[task|->${at(m, 2)},role|->Variant("${at(m, 3)}",[tag|->"UNIT"]),agent|->${at(m, 4)},pos|->${at(m, 5)}]>>`
    );
    expect(tasks.length).toBeGreaterThan(0);
    expect(steps.length).toBeGreaterThan(0);
    const want = `[name|->"${name}",tasks|->SetAsFun({${tasks.join(",")}}),steps|->SetAsFun({${steps.join(",")}})]`;
    const definitions = tlaDefinitions(text);
    expect(definitions.get("p0")).toBe(want.replace(/\s+/g, ""));
    expect(definitions.get("PlansData")).toBe("<<p0>>");
    trues += (want.match(/TRUE/g) ?? []).length;
  }
  // The corpus holds TRUE, which no plan of the family holds.
  expect(trues).toBeGreaterThan(0);
});

test("probe writes deep.qnt's DROP and FOCUS of one TLC run as the data module probe_data, both empty for the setups part's own hold, and refuses a drop or a focus outside [a-z0-9-]* and a command line with no --out", async () => {
  expect(
    parseProbeArgs(["probe", "probe-plain-cycle", "plain-cycle", "--out", "elsewhere"])
  ).toEqual({
    drop: "probe-plain-cycle",
    focus: "plain-cycle",
    outDir: "elsewhere",
  });
  expect(parseProbeArgs(["probe", "", "", "--out", "elsewhere"])).toEqual({
    drop: "",
    focus: "",
    outDir: "elsewhere",
  });
  for (const args of [
    ["probe"],
    ["probe", ""],
    ["probe", "", ""],
    ["probe", "", "", "--out", ""],
    ["probe", "--out", "elsewhere"],
    ["probe", "", "--out", "elsewhere"],
  ]) {
    expect(() => parseProbeArgs(args)).toThrow(
      "usage: families.ts probe <drop> <focus> --out <dir>"
    );
  }
  expect(() => parseProbeArgs(["probe", "", "", "--out"])).toThrow("missing value for --out");
  expect(() => parseProbeArgs(["probe", "", "", "--out", "x", "--shapes", "y"])).toThrow(
    'unknown option "--shapes"'
  );

  const out = scratch();
  const command = writeCommand(["probe", "probe-plain-cycle", "plain-cycle", "--out", out]);
  const path = await writeProbeData("probe-plain-cycle", "plain-cycle", out, command);
  expect(path).toBe(join(out, "probe_data.tla"));
  expect(await readFile(path, "utf8")).toBe(
    [
      "---- MODULE probe_data ----",
      "\\* Generated by tests/models/plan-workflow/gen/families.ts; do not edit.",
      `\\* Command: bun tests/models/plan-workflow/gen/families.ts probe probe-plain-cycle plain-cycle --out ${out}`,
      "\\* The fault and the setup of one TLC run on the compile of deep.qnt, which binds its constants DROP and FOCUS",
      '\\* to ProbeDrop and ProbeFocus: both "" for the setups part\'s own hold. The deeper run writes it at run time,',
      "\\* by the command above.",
      "",
      'ProbeDrop == "probe-plain-cycle"',
      "",
      'ProbeFocus == "plain-cycle"',
      "====",
      "",
    ].join("\n")
  );

  // The setups part's own hold: both empty, and its command line names each empty argument.
  const hold = scratch();
  const holdText = await readFile(
    await writeProbeData("", "", hold, writeCommand(["probe", "", "", "--out", hold])),
    "utf8"
  );
  expect(holdText).toContain(
    `\n\\* Command: bun tests/models/plan-workflow/gen/families.ts probe "" "" --out ${hold}\n`
  );
  expect([...tlaDefinitions(holdText)]).toEqual([
    ["ProbeDrop", '""'],
    ["ProbeFocus", '""'],
  ]);

  // Each case: the drop, the focus, and the one of them refused.
  for (const [drop, focus, what] of [
    ["action-subReport", "", "drop"],
    ["probe-plain-cycle", "plain_cycle", "focus"],
    ['probe"', "plain-cycle", "drop"],
    ["", "plain cycle", "focus"],
    ["refuse-cycle", "plain-cycle\n", "focus"],
  ] as const) {
    const value = what === "drop" ? drop : focus;
    const refused = scratch();
    await expect(writeProbeData(drop, focus, refused, "test")).rejects.toThrow(
      `the ${what} must be lower-case letters, digits and - alone, got ${JSON.stringify(value)}`
    );
    expect(await readdir(refused)).toEqual([]);
  }
});

/** The plan `id` of the shape `s`, with a blank id for each task and a blank label for each step. */
function planOfShape(id: string, s: PlanShape): Plan {
  return {
    name: id,
    tasks: s.tasks.map((d) => ({ id: "", ...d })),
    steps: s.steps.map((step) => ({ ...step, label: "" })),
    addedFor: [],
  };
}

// The plans of ci_shape_1232 whose breaks earlier deep runs measured (README.md, "Findings" and "Historical deep
// results"), which `plan` writes for a control or an investigation (README.md, "Run it"), each under the approved
// text, and the shard of 16 that holds it and its place there.
const FAMILY_PLANS = [
  { id: "p662", text: "approved", shard: 6, local: 41 },
  { id: "p6406", text: "approved", shard: 6, local: 400 },
  { id: "p6031", text: "approved", shard: 15, local: 376 },
] as const;

test("plan writes p662, p6406 and p6031 of ci_shape_1232 each alone under its text, with its shard's plans, as its committed shape", async () => {
  const plans = ciShape1232Plans();
  const spec = FAMILIES.ci_shape_1232;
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
    const out = scratch();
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
  }
});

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
      "approved",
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
  const dir = scratch();
  const shapes = JSON.parse(await readFile(SHAPES_FILE, "utf8"));
  shapes.ci_shape_1232.p6031.steps[4].role = "Impl";
  const file = join(dir, "plan-shapes.json");
  await writeFile(file, JSON.stringify(shapes));
  await expect(
    writeFamilyPlan("ci_shape_1232", spec, 16, "p6031", "approved", join(dir, "out"), "test", file)
  ).rejects.toThrow(
    `plan p6031 of ci_shape_1232 differs from its committed shape in ${file}: at steps[4].role, the committed shape has "Impl" and the generator's plan "Other"`
  );
  expect(await readdir(dir)).toEqual(["plan-shapes.json"]);
});

test("plan refuses a plan id that is not p<n> or has no committed shape, a text that is none of the model's, and a shard of more than 2,000 plans", async () => {
  const spec = FAMILIES.ci_shape_1232;
  expect(
    parseArgs([
      "plan",
      "ci_shape_1232",
      "16",
      "p6031",
      "approved",
      "--out",
      "elsewhere",
      "--shapes",
      "shapes.json",
    ])
  ).toMatchObject({ text: "approved", outDir: "elsewhere", shapesFile: "shapes.json" });
  expect(() => parseArgs(["plan", "ci_shape_1232", "16", "p6031"])).toThrow(
    "usage: families.ts plan <family> <count> <plan id> <text>"
  );
  expect(() => parseArgs(["plan", "ci_shape", "16", "p6031", "approved"])).toThrow(
    'unknown family "ci_shape"'
  );
  expect(() => parseArgs(["plan", "ci_shape_1232", "0", "p6031", "approved"])).toThrow(
    'the count of shards must be an integer of at least 1, got "0"'
  );
  for (const id of ["6031", "p06031", "p-1", "q6031", "p6031x"]) {
    expect(() => parseArgs(["plan", "ci_shape_1232", "16", id, "approved"])).toThrow(
      `the plan id must be p<n>, the plan's place in the family, got "${id}"`
    );
  }
  expect(TEXTS).toEqual(["approved"]);
  // v37 is a text of workflow_test.qnt's tests of findings 1 to 7 alone: no generated module runs it.
  for (const text of ["v37", "Approved", ""]) {
    expect(() => parseArgs(["plan", "ci_shape_1232", "16", "p6031", text])).toThrow(
      `unknown text "${text}" (known: approved)`
    );
  }
  expect(() =>
    parseArgs(["plan", "ci_shape_1232", "16", "p6031", "approved", "--shard", "15"])
  ).toThrow('unknown option "--shard"');
  expect(() => parseArgs(["plan", "ci_shape_1232", "16", "p6031", "approved", "--shapes"])).toThrow(
    "missing value for --shapes"
  );

  const out = scratch();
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
    writeFamilyPlan("ci_shape_1232", spec, 8, "p6031", "approved", out, "test")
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
      "approved",
      committed,
      "test"
    )
  ).toThrow("no plan p16377 in ci_shape_1232, whose 16,377 plans are p0 to p16376");
});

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
  const out = scratch();
  const families: Readonly<Record<string, FamilySpec>> = FAMILIES;
  for (const file of committed) {
    const familyName = file.slice(0, -".qnt".length);
    const spec = get(families, familyName);
    const command = writeCommand(["write", familyName]);
    await writeFamily(familyName, spec, out, command);
    await expectCommitted(out, PLANS_DIR, [file], command);
  }
});

test("prototype names are not named families in any command", () => {
  for (const name of ["constructor", "toString", "__proto__"]) {
    for (const args of [
      ["count", name],
      ["write", name],
      ["shards", name, "1", "0"],
      ["plan", name, "1", "p0", "approved"],
    ]) {
      expect(() => parseArgs(args)).toThrow(`unknown family "${name}"`);
    }
  }
});

test("role alphabets reject repeated normalized roles and keep either alias for Other", () => {
  const spec = { ...FAMILIES.ci_small, tasks: 1, steps: 1, canonical: false };
  const other = enumeratePlans({ ...spec, roles: "O" });
  expect(enumeratePlans({ ...spec, roles: "A" })).toEqual(other);
  expect(countFamily({ ...spec, roles: "O" }).familyCount).toBe(4n);
  for (const roles of ["OO", "AA", "OA", "AO", "ITROA", "II"]) {
    expect(() => countFamily({ ...spec, roles })).toThrow("duplicate role");
    expect(() => parseArgs(["count", "--roles", roles])).toThrow("duplicate role");
  }
});

test("numeric CLI flags refuse non-integers and negative counts", () => {
  for (const flag of ["--tasks", "--steps", "--subowners", "--levels", "--sample", "--seed"]) {
    for (const value of ["bogus", "NaN", "Infinity", "-Infinity", "1.5", "", " ", "--roles"]) {
      expect(() => parseArgs(["count", flag, value])).toThrow(`${flag} must be`);
    }
    expect(() => parseArgs(["count", flag])).toThrow(`missing value for ${flag}`);
    if (flag !== "--seed") {
      expect(() => parseArgs(["count", flag, "-1"])).toThrow(
        `${flag} must be a non-negative integer`
      );
    }
  }
});

test("numeric CLI flags preserve zero bounds, an empty sample and signed integer seeds", () => {
  const zero = parseArgs([
    "count",
    "--tasks",
    "0",
    "--steps",
    "0",
    "--subowners",
    "0",
    "--levels",
    "0",
    "--sample",
    "0",
  ]).spec;
  expect(zero).toMatchObject({ tasks: 0, steps: 0, subowners: 0, levels: 0, sample: 0 });
  expect(countFamily(zero).familyCount).toBe(0n);
  const spec: FamilySpec = {
    ...FAMILIES.ci_small,
    tasks: 1,
    steps: 1,
    roles: "ITRO",
    keys: "fresh",
    canonical: false,
    sample: 3,
  };
  for (const seed of [0, -1, 42]) {
    const parsed = parseArgs([
      "count",
      "--tasks",
      "1",
      "--steps",
      "1",
      "--keys",
      "fresh",
      "--sample",
      "3",
      "--seed",
      `${seed}`,
    ]).spec;
    expect(parsed.seed).toBe(seed);
    expect(samplePlans(parsed)).toEqual(samplePlans({ ...spec, seed }));
  }
  expect(parseArgs(["count", "--seed", "0x2a"]).spec.seed).toBe(42);
});

test("numeric shapes require all seven fields and shard counts must be finite integers", () => {
  for (const shape of ["1,,1,1,0,1,1", "1, ,1,1,0,1,1", "1,0,1.5,1,0,1,1", "1,0,-1,1,0,1,1"]) {
    expect(() => parseArgs(["count", "--shape", shape])).toThrow(
      "--shape must be 7 non-negative integers"
    );
  }
  expect(parseArgs(["count", "--shape", "0,0,0,0,0,0,0"]).spec.shape).toEqual({
    tasks: 0,
    parts: 0,
    depth: 0,
    steps: 0,
    sharedKeys: 0,
    separateMerges: 0,
    longestChain: 0,
  });
  const overflow = "9".repeat(309);
  for (const args of [
    ["shards", "ci_small", overflow, "0"],
    ["plan", "ci_small", overflow, "p0", "approved"],
  ]) {
    expect(() => parseArgs(args)).toThrow("the count of shards must be an integer of at least 1");
  }
});

/**
 * The error of `allowedGroupMasks(roles, mode)`, which must refuse before it lists one mask. An
 * unrefused request would list 2^32 masks, so the first push of a mask throws, and the row fails
 * at once rather than run out of memory.
 */
function refusalBeforeAnyMask(roles: Role[], mode: "any" | "tr"): unknown {
  const push = Array.prototype.push;
  let pushed = 0;
  Array.prototype.push = () => {
    pushed++;
    throw new Error("allowedGroupMasks started to list masks");
  };
  try {
    allowedGroupMasks(roles, mode);
    return undefined;
  } catch (error) {
    return error;
  } finally {
    Array.prototype.push = push;
    expect({ mode, pushed }).toEqual({ mode, pushed: 0 });
  }
}

test("join masks preserve their 32 bits and refuse a sequence or array beyond their representation", () => {
  expect(allowedGroupMasks([...Array(30).fill("Impl"), "Test", "Review"], "tr")).toEqual([
    0,
    2 ** 30,
  ]);
  expect(allowedGroupMasks([...Array(31).fill("Impl"), "Test", "Review"], "tr")).toEqual([
    0,
    -(2 ** 31),
  ]);
  const tooMany = (mode: string) =>
    `groups=${mode} for 33 steps requires 4294967296 masks, more than the 4294967295 entries of a JavaScript array`;
  expect(refusalBeforeAnyMask(Array(33).fill("Impl"), "any")).toEqual(new Error(tooMany("any")));
  const free: Role[][] = [
    Array(33).fill("Test"),
    Array(33).fill("Review"),
    Array.from({ length: 33 }, (_, i) => (i % 2 === 0 ? "Test" : "Review")),
    [...Array(32).fill("Review"), "Other"],
  ];
  for (const roles of free) {
    expect(refusalBeforeAnyMask(roles, "tr")).toEqual(new Error(tooMany("tr")));
  }
  for (const mode of ["any", "tr"] as const) {
    expect(() => allowedGroupMasks(Array(34).fill("Impl"), mode)).toThrow(
      "the joins of 34 steps take 33 bits, more than the 32 of a join mask"
    );
  }
});
