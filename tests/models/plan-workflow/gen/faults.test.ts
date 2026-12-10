import { expect, test } from "bun:test";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { FAULTS, MODEL_DIR } from "./faults";
import { at } from "./plans";

/** A file of the model's directory, without its `//` comments. */
async function code(file: string): Promise<string> {
  return (await readFile(join(MODEL_DIR, file), "utf8")).replace(/\/\/[^\n]*/g, "");
}

/** The quoted names in the value of `pure val <name> ... = Set(...)`, `Map(...)` or `[...]`, in order. */
function quotedNames(source: string, name: string, item: RegExp): string[] {
  const start = source.indexOf(`pure val ${name}`);
  expect(start).toBeGreaterThan(-1);
  const open = source.slice(start).search(/= *(?:Set|Map)?[([]/) + start;
  let end = open;
  for (let depth = 0; end < source.length; end++) {
    const ch = at(source, end);
    if ("([".includes(ch)) depth++;
    if (")]".includes(ch) && --depth === 0) break;
  }
  return [...source.slice(open, end).matchAll(item)].map((m) => at(m, 1));
}

/**
 * The properties that workflow.qnt declares (`invariant <name> = ...`), with the entry of `viol`
 * that each property reads, where it reads one, and the property that each twin reads on the
 * fixtures that name it (`onFixtures`).
 */
async function properties() {
  const source = await code("workflow.qnt");
  const declared = new Set([...source.matchAll(/^ *invariant (\w+) =/gm)].map((m) => at(m, 1)));
  const byViol = new Map(
    [...source.matchAll(/^ *invariant (\w+) = not\(viol\.contains\("(\w+)"\)\)/gm)].map((m) => [
      at(m, 2),
      at(m, 1),
    ])
  );
  const twinOf = new Map(
    [...source.matchAll(/^ *invariant (\w+) = onFixtures\("(\w+)"/gm)].map((m) => [
      at(m, 1),
      at(m, 2),
    ])
  );
  return { declared, byViol, twinOf };
}

/** One `run` of a test file, with the instance of the one fault that it runs. */
interface FaultTest {
  run: string;
  alias: string;
  fault: string;
  /** The `FIXTURE` of the instance, where it binds one. */
  fixture: string | undefined;
  /**
   * The properties of workflow.qnt that its `expect` reads broken: `not(<alias>::<property>)`,
   * `<alias>::viol.contains("<entry>")` and `Set("<entry>", ...).subseteq(<alias>::viol)`.
   */
  breaks: string[];
}

/**
 * The fixed-action tests of `file`: each `run`, with the instance that it runs, an
 * `import <module>(...) as <alias>` whose arguments name the fault (`FAULT = "..."` or
 * `DROP = "..."`). Fails when a run uses no instance or more than one, or no instance of a fault.
 */
async function faultTests(file: string): Promise<{ tests: FaultTest[]; aliases: string[] }> {
  const source = await code(file);
  const { declared, byViol } = await properties();
  const instances = new Map<string, { fault: string; fixture: string | undefined }>();
  for (const m of source.matchAll(/import\s+\w+\(([\s\S]*?)\)\s+as\s+(\w+)/g)) {
    const args = at(m, 1);
    const fault = /\b(?:FAULT|DROP)\s*=\s*"([^"]+)"/.exec(args)?.[1];
    if (fault === undefined) continue;
    const alias = at(m, 2);
    expect({ file, alias, once: !instances.has(alias) }).toEqual({ file, alias, once: true });
    instances.set(alias, { fault, fixture: /\bFIXTURE\s*=\s*"([^"]*)"/.exec(args)?.[1] });
  }
  expect(instances.size).toBeGreaterThan(0);
  const runs = [...source.matchAll(/\brun\s+(\w+)\s*=/g)];
  expect(runs.length).toBeGreaterThan(0);
  const tests = runs.map((r, i) => {
    const run = at(r, 1);
    const end = runs[i + 1]?.index ?? source.lastIndexOf("}");
    const body = source.slice((r.index ?? 0) + r[0].length, end);
    const aliases = [...new Set([...body.matchAll(/\b(\w+)::/g)].map((m) => at(m, 1)))];
    const [alias] = aliases;
    const instance = alias === undefined ? undefined : instances.get(alias);
    expect({ file, run, aliases: aliases.length, instance: instance !== undefined }).toEqual({
      file,
      run,
      aliases: 1,
      instance: true,
    });
    const entries = [
      ...[...body.matchAll(new RegExp(`${alias}::viol\\.contains\\("(\\w+)"\\)`, "g"))].map((m) =>
        at(m, 1)
      ),
      ...[
        ...body.matchAll(new RegExp(`Set\\(([^)]*)\\)\\.subseteq\\(${alias}::viol\\)`, "g")),
      ].flatMap((m) => [...at(m, 1).matchAll(/"(\w+)"/g)].map((e) => at(e, 1))),
    ];
    const breaks = [
      ...[...body.matchAll(new RegExp(`not\\(\\s*${alias}::(\\w+)\\s*\\)`, "g"))]
        .map((m) => at(m, 1))
        .filter((p) => declared.has(p)),
      ...entries.map((e) => byViol.get(e) ?? `the viol entry ${e}`),
    ];
    return { run, alias: alias ?? "", ...(instance ?? { fault: "", fixture: undefined }), breaks };
  });
  return { tests, aliases: [...instances.keys()] };
}

/** The faults of workflow.qnt: its RULES, the refusals of its refusalFaults and its action faults. */
async function modelFaults() {
  const source = await code("workflow.qnt");
  const rules = quotedNames(source, "RULES", /"([a-z0-9-]+)"/g);
  const refusals = quotedNames(source, "refusalFaults", /"([a-z0-9-]+)" ->/g);
  const actions = [
    ...new Set([...source.matchAll(/actionOn\(\w+, "(action-[^"]+)"\)/g)].map((m) => at(m, 1))),
  ];
  return { rules, refusals, actions };
}

const breaking = new Map(FAULTS.flatMap((f) => (f.breaks ? [[f.name, f]] : [])));

test("the catalog names each fault of workflow.qnt, its RULES, refusals and action faults, and no other", async () => {
  const { rules, refusals, actions } = await modelFaults();
  for (const names of [rules, refusals, actions]) expect(names.length).toBeGreaterThan(0);
  const names = FAULTS.map((f) => f.name);
  expect(new Set(names).size).toBe(names.length);
  expect([...names].sort()).toEqual([...rules, ...refusals, ...actions].sort());
});

test("each fault breaks a property that workflow.qnt declares, or says why it breaks none", async () => {
  const { declared } = await properties();
  expect(declared.size).toBeGreaterThan(0);
  for (const { name, breaks, why } of FAULTS) {
    expect({
      name,
      one: (breaks === undefined) !== (why === undefined),
      declared: breaks === undefined || declared.has(breaks),
    }).toEqual({ name, one: true, declared: true });
  }
});

test("each fault's fixture is a fixture of examples.qnt FIXTURES", async () => {
  const fixtures = quotedNames(await code("examples.qnt"), "FIXTURES", /fixture\("([a-z0-9-]+)"/g);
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

test("each test of faults_deep_test.qnt starts a fault that breaks a property from its fixture and checks that property", async () => {
  const { tests, aliases } = await faultTests("faults_deep_test.qnt");
  for (const alias of aliases) {
    const runs = tests.filter((t) => t.alias === alias).map((t) => t.run);
    expect({ alias, runs: runs.length }).toEqual({ alias, runs: 1 });
  }
  for (const { run, fault, fixture, breaks } of tests) {
    const entry = breaking.get(fault);
    expect({
      run,
      fault,
      fixture,
      checks: entry !== undefined && breaks.includes(entry.breaks ?? ""),
    }).toEqual({
      run,
      fault,
      fixture: entry?.fixture ?? "",
      checks: true,
    });
  }
});

test("each test of faults_test.qnt runs a fault that breaks a property, and checks that property", async () => {
  const { twinOf } = await properties();
  const { tests, aliases } = await faultTests("faults_test.qnt");
  for (const alias of aliases) {
    const runs = tests.filter((t) => t.alias === alias).map((t) => t.run);
    expect({ alias, runs: runs.length }).toEqual({ alias, runs: 1 });
  }
  for (const { run, fault, breaks } of tests) {
    // An instance of faults_test.qnt starts from a plan, which no fixture's twin reads: a test of a
    // fault that breaks a twin reads broken the property that the twin reads on its fixtures.
    const property = breaking.get(fault)?.breaks;
    const checks = property !== undefined && breaks.includes(twinOf.get(property) ?? property);
    expect({ run, fault, checks }).toEqual({ run, fault, checks: true });
  }
});

test("each v44 fault test drops one rule and checks its property or its cataloged unmonitored behavior", async () => {
  const { tests, aliases } = await faultTests("faults_v44_test.qnt");
  for (const alias of aliases) {
    expect(tests.filter((t) => t.alias === alias)).toHaveLength(1);
  }
  for (const { run, fault, breaks } of tests) {
    const entry = FAULTS.find((f) => f.name === fault);
    if (entry?.breaks !== undefined) {
      expect({ run, fault, checks: breaks.includes(entry.breaks) }).toEqual({
        run,
        fault,
        checks: true,
      });
    } else {
      expect(entry?.why).toBeDefined();
      expect(entry?.behaviorTest).toBe(run);
      expect(breaks).toEqual([]);
    }
  }
});

test("each cataloged unmonitored behavior has its named fixed-action fault test", async () => {
  const { tests } = await faultTests("faults_v44_test.qnt");
  for (const { name, why, behaviorTest } of FAULTS) {
    if (behaviorTest === undefined) continue;
    expect(why).toBeDefined();
    expect(tests.filter((t) => t.fault === name).map((t) => t.run)).toEqual([behaviorTest]);
  }
});

test("each fault that breaks a property has one test in faults_deep_test.qnt, or else tests in faults_test.qnt", async () => {
  const { twinOf } = await properties();
  const deep = (await faultTests("faults_deep_test.qnt")).tests;
  const plain = (await faultTests("faults_test.qnt")).tests;
  const composed = (await faultTests("faults_v44_test.qnt")).tests;
  for (const [fault, { breaks: property = "" }] of breaking) {
    const inDeep = deep.filter((t) => t.fault === fault).length;
    const want = twinOf.get(property) ?? property;
    const inPlain = plain.filter((t) => t.fault === fault && t.breaks.includes(want)).length;
    const inComposed = composed.filter((t) => t.fault === fault && t.breaks.includes(want)).length;
    expect({
      fault,
      tested: inDeep === 1 || (inDeep === 0 && (inPlain > 0 || inComposed === 1)),
    }).toEqual({
      fault,
      tested: true,
    });
  }
});
