import { expect, test } from "bun:test";
import { readdir, readFile } from "node:fs/promises";
import { join } from "node:path";
import { FAULTS, FAULTS_CI, FAULTS_DIR, MODEL_DIR, writeFaults } from "./faults";
import { at } from "./plans";
import { expectCommitted, scratchDirectories } from "./testing";

const scratch = scratchDirectories("plan-faults-");

/** The quoted names in the value of `pure val <name> ... = Set(...)`, `Map(...)` or `[...]`, in order. */
function quotedNames(source: string, name: string, item: RegExp): string[] {
  const code = source.replace(/\/\/[^\n]*/g, "");
  const start = code.indexOf(`pure val ${name}`);
  expect(start).toBeGreaterThan(-1);
  const open = code.slice(start).search(/= *(?:Set|Map)?[([]/) + start;
  let end = open;
  for (let depth = 0; end < code.length; end++) {
    const ch = at(code, end);
    if ("([".includes(ch)) depth++;
    if (")]".includes(ch) && --depth === 0) break;
  }
  return [...code.slice(open, end).matchAll(item)].map((m) => at(m, 1));
}

test("every committed faults/*.patch and faults_ci.qnt is the output of gen/faults.ts", async () => {
  const out = await scratch();
  const written = (await writeFaults(out)).sort();
  const patches = (await readdir(FAULTS_DIR)).map((f) => join("faults", f));
  expect([...patches, FAULTS_CI].sort()).toEqual(written);
  await expectCommitted(
    out,
    MODEL_DIR,
    written,
    "bun tests/models/plan-workflow/gen/faults.ts write"
  );
});

test("FAULTS has each rule of RULES, each refusal fault and only actions that workflow.qnt drops", async () => {
  const source = await readFile(join(MODEL_DIR, "workflow.qnt"), "utf8");
  const rules = quotedNames(source, "RULES", /"([a-z0-9-]+)"/g);
  const refusals = quotedNames(source, "refusalFaults", /"([a-z0-9-]+)" ->/g);
  expect(rules.length).toBeGreaterThan(0);
  expect(refusals.length).toBeGreaterThan(0);
  const names = FAULTS.map((f) => f.name);
  expect(new Set(names).size).toBe(names.length);
  const actions = names.filter((n) => n.startsWith("action-"));
  for (const action of actions) expect(source).toContain(`actionOn(w, "${action}")`);
  expect(names.sort()).toEqual([...rules, ...refusals, ...actions].sort());
});

test("each fault either breaks a property or says why none breaks", () => {
  for (const f of FAULTS)
    expect({ name: f.name, one: !f.breaks !== !f.why }).toEqual({ name: f.name, one: true });
});

test("each fault's weight is a positive integer", () => {
  for (const { name, weight = 1 } of FAULTS)
    expect({ name, positive: Number.isInteger(weight) && weight > 0 }).toEqual({
      name,
      positive: true,
    });
});

test("each fault's fixture is a fixture of examples.qnt FIXTURES", async () => {
  const examples = await readFile(join(MODEL_DIR, "examples.qnt"), "utf8");
  const fixtures = quotedNames(examples, "FIXTURES", /fixture\("([a-z0-9-]+)"/g);
  expect(new Set(fixtures).size).toBe(fixtures.length);
  for (const { name, fixture } of FAULTS) {
    if (fixture !== undefined) {
      expect({ name, fixture, known: fixtures.includes(fixture) }).toEqual({
        name,
        fixture,
        known: true,
      });
    }
  }
});

test("the manifest's plan-workflow faults are the faults whose break the ci simulation reaches", async () => {
  const manifest = JSON.parse(await readFile(join(MODEL_DIR, "..", "manifest.json"), "utf8"));
  const model = manifest.models.find((m: { id: string }) => m.id === "plan-workflow");
  expect(model).toBeDefined();
  expect(model.faults).toEqual(
    FAULTS.filter((f) => f.breaks && !f.unreached).map((f) => ({
      name: f.name,
      patch: `tests/models/plan-workflow/faults/${f.name}.patch`,
      violates: f.breaks,
    }))
  );
});

test("faults_deep_test.qnt tests every manifest fault and no others", async () => {
  const [manifestText, source] = await Promise.all([
    readFile(join(MODEL_DIR, "..", "manifest.json"), "utf8"),
    readFile(join(MODEL_DIR, "faults_deep_test.qnt"), "utf8"),
  ]);
  const model = JSON.parse(manifestText).models.find(
    (m: { id: string }) => m.id === "plan-workflow"
  );
  expect(model).toBeDefined();
  const manifestFaults: { name: string; violates: string }[] = model.faults;
  const manifestByName = new Map(manifestFaults.map((f) => [f.name, f.violates]));

  const code = source.replace(/\/\/[^\n]*/g, "");
  const modStart = code.indexOf("module faults_deep_test");
  expect(modStart).toBeGreaterThan(-1);
  const body = code.slice(modStart);

  const instances = new Map<string, { fault: string; fixture: string }>();
  for (const m of body.matchAll(
    /import\s+deep_fault\(\s*FAULT\s*=\s*"([^"]+)"\s*,\s*FIXTURE\s*=\s*"([^"]*)"\s*\)\s+as\s+([A-Za-z0-9_]+)/g
  )) {
    const fault = at(m, 1);
    const fixture = at(m, 2);
    const alias = at(m, 3);
    expect(instances.has(alias)).toBe(false);
    instances.set(alias, { fault, fixture });
  }
  expect(instances.size).toBe(manifestFaults.length);

  const runMatches = [...body.matchAll(/\brun\s+([A-Za-z0-9_]+)\s*=/g)];
  expect(runMatches.length).toBeGreaterThan(0);
  const testedFaults = new Map<string, { run: string; alias: string; runBody: string }>();
  for (const [i, run] of runMatches.entries()) {
    const runName = at(run, 1);
    const matchIndex = run.index ?? 0;
    const start = matchIndex + run[0].length;
    const following = runMatches[i + 1];
    const end = following !== undefined ? (following.index ?? body.length) : body.lastIndexOf("}");
    const runBody = body.slice(start, end);
    const aliases = [
      ...new Set([...runBody.matchAll(/\b([A-Za-z0-9_]+)::/g)].map((m) => at(m, 1))),
    ];
    expect({ run: runName, aliases }).toEqual({
      run: runName,
      aliases:
        aliases.length === 1 && instances.has(at(aliases, 0)) ? aliases : ["<one fault instance>"],
    });
    const [alias] = aliases;
    const info = alias === undefined ? undefined : instances.get(alias);
    expect(info).toBeDefined();
    if (alias === undefined || !info) continue;
    const { fault, fixture } = info;
    expect({ run: runName, fault, inManifest: manifestByName.has(fault) }).toEqual({
      run: runName,
      fault,
      inManifest: true,
    });
    const expectedFixture = FAULTS.find((f) => f.name === fault)?.fixture ?? "";
    expect({ run: runName, fault, fixture }).toEqual({
      run: runName,
      fault,
      fixture: expectedFixture,
    });
    expect(testedFaults.has(fault)).toBe(false);
    testedFaults.set(fault, { run: runName, alias, runBody });
  }

  for (const { name, violates } of manifestFaults) {
    const entry = testedFaults.get(name);
    expect({ fault: name, hasTest: entry !== undefined }).toEqual({ fault: name, hasTest: true });
    if (!entry) continue;
    const { run, alias, runBody } = entry;
    expect({
      fault: name,
      run,
      checksProperty: runBody.includes(`${alias}::${violates}`),
    }).toEqual({ fault: name, run, checksProperty: true });
  }
});
