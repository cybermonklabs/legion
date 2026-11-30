import { expect, test } from "bun:test";
import { readdir, readFile } from "node:fs/promises";
import { join } from "node:path";
import { FAULTS, FAULTS_CI, FAULTS_DIR, MODEL_DIR, writeFaults } from "./faults";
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
    if ("([".includes(code[end])) depth++;
    if (")]".includes(code[end]) && --depth === 0) break;
  }
  return [...code.slice(open, end).matchAll(item)].map((m) => m[1]);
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

test("each fault's ciBounds names only fields of plan_form.qnt Bounds", async () => {
  const form = await readFile(join(MODEL_DIR, "plan_form.qnt"), "utf8");
  const fields = [...(form.match(/type Bounds = \{([^}]*)\}/)?.[1] ?? "").matchAll(/(\w+):/g)].map(
    (m) => m[1]
  );
  expect(fields).toContain("ciTasks");
  for (const { name, ciBounds } of FAULTS) {
    if (ciBounds !== undefined) {
      const unknown = Object.keys(ciBounds).filter((field) => !fields.includes(field));
      expect({ name, unknown }).toEqual({ name, unknown: [] });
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
