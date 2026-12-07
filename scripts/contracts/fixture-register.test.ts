import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { captureEnvironment, type EnvironmentRestore } from "@legion/test-fixtures/environment";
import {
  type Entry,
  FIXTURE_REGISTER,
  FIXTURE_ROOTS,
  fileId,
  loadRegister,
  REGISTER_DIR,
} from "../../packages/contracts/scripts/contracts-register";
import { fixtureSuite, write } from "./fixture";
import { resolveInputs } from "./inputs";
import { checkRegister } from "./register-check";
import { checkContracts } from "./run";
import { spawn } from "./spawn";
import { collectSteps, runSteps } from "./steps";

// The fixture register of the repository itself: the production register's eight entries, apart,
// and each entry of the fixture roots beside them, read by the same reader and held by the same
// checks. The fixture contract, contracts-fixture, is a document its own emitter step writes with
// the swaggest openapi-go the Dispatch server's emitter uses.

const root = resolve(import.meta.dir, "../..");
const FIXTURE = "contracts-fixture";
const DOCUMENT = `packages/contracts/generated/${FIXTURE}/openapi.json`;
const VALUES = `packages/contracts/generated/${FIXTURE}/values.json`;
const PRODUCTION = [
  "block-schema",
  "capability-redaction",
  "dashboard-pages",
  "dispatch-api-v1",
  "dispatch-api-v2",
  "dispatch-frame",
  "dispatch-tools",
  "envelope",
];

// The fixture register is read by no command: these rows run the check code in this process, and
// it starts git, go and bun with this process's environment. So each row puts the environment the
// fixture suite gives the command on this process (a home of its own, no git or jj configuration
// of the host's, the programs themselves first on PATH), and puts the host's back after it.
const suite = fixtureSuite("contracts-fixture-register");
const hostVersionControl = Object.keys(process.env).filter((name) => /^(GIT|JJ)_/.test(name));
let restore: EnvironmentRestore | undefined;
beforeEach(() => {
  restore = captureEnvironment([...Object.keys(suite.environment), ...hostVersionControl]);
  for (const name of hostVersionControl) delete process.env[name];
  Object.assign(process.env, suite.environment);
});
afterEach(() => restore?.());

function fixtureEntry(entries: Entry[]): Entry {
  const entry = entries.find((found) => fileId(found) === FIXTURE);
  if (entry === undefined) throw new Error(`the fixture register holds no ${FIXTURE} entry`);
  return entry;
}

describe("the fixture register", () => {
  test("holds the production register's eight entries apart from the fixture roots' entries", () => {
    const production = loadRegister(root);
    expect(production.map(fileId)).toEqual(PRODUCTION);
    expect(production.every((entry) => entry.file.startsWith(`${REGISTER_DIR}/`))).toBe(true);
    const fixtures = loadRegister(root, FIXTURE_REGISTER);
    expect(fixtures.slice(0, production.length)).toEqual(production);
    const added = fixtures.slice(production.length);
    expect(added.map(fileId)).toContain(FIXTURE);
    expect(
      added.every((entry) => FIXTURE_ROOTS.some((dir) => entry.file.startsWith(`${dir}/`)))
    ).toBe(true);
  });

  test("passes every check of contracts:check, through the same check code", async () => {
    expect(await checkContracts(root, { register: FIXTURE_REGISTER })).toEqual([]);
  }, 600_000);

  // A fixture entry planted in a fixture root of a tree is held by the check code over the
  // fixture register, and `bun run contracts:check` over the tree's own register never sees it.
  test("is checked by the same check code, and the command never reads it", async () => {
    const tree = suite.copy();
    const [first] = FIXTURE_ROOTS;
    write(
      tree,
      `${first}/fixture-planted.yaml`,
      `id: fixture-planted
family: fixture
owner: fixture
release: [untagged-v]
baseline_path: {none: "a test fixture"}
source: {symbol: packages/contracts/src/consts.ts#SIGN, paths: [packages/contracts/src/consts.ts]}
writers: []
readers: []
compatibility: {none: "a test fixture"}
`
    );
    expect(await checkContracts(tree)).toEqual([]);
    expect(await checkContracts(tree, { register: FIXTURE_REGISTER })).toEqual([
      expect.objectContaining({
        entry: "fixture-planted",
        message: expect.stringContaining("release prefix untagged-v"),
      }),
    ]);
    const done = suite.run(tree, ["--check"]);
    expect(done.stderr).toBe("");
    expect(done.exitCode).toBe(0);
    expect(done.stdout).toContain("fixture-doc");
    expect(done.stdout).not.toContain("fixture-planted");
  }, 300_000);

  // No field of a fixture entry turns a check off, and a fixture entry that names a production
  // entry's step or output is two writers of one file, which the step graph refuses.
  test("holds a fixture entry to the pin check like any entry", () => {
    const entry = fixtureEntry(loadRegister(root, FIXTURE_REGISTER));
    const unpinned: Entry = {
      ...entry,
      steps: entry.steps.map((step) =>
        step.generator.kind === "go-library"
          ? {
              ...step,
              generator: { ...step.generator, module: "github.com/swaggest/unrequired-go" },
            }
          : step
      ),
    };
    expect(
      checkRegister(root, [unpinned], resolveInputs(root, unpinned.steps, { go: false }))
    ).toEqual([
      expect.objectContaining({
        kind: "pin",
        entry: FIXTURE,
        message: expect.stringContaining("github.com/swaggest/unrequired-go is not required"),
      }),
    ]);
  }, 60_000);

  test("refuses a fixture step that writes a production output, or names a production step with another invocation", () => {
    const entries = loadRegister(root, FIXTURE_REGISTER);
    const fixture = fixtureEntry(entries);
    const v2 = entries.find((entry) => entry.id === "dispatch-api-v2") as Entry;
    const [emit] = fixture.steps;
    const [v2Emit] = v2.steps;
    if (emit === undefined || v2Emit === undefined) throw new Error("no emitter step");
    const writesV2: Entry = {
      ...fixture,
      steps: [{ ...emit, outputs: [...emit.outputs, ...v2Emit.outputs] }],
    };
    expect(collectSteps([v2, writesV2]).problems.map((problem) => problem.message)).toEqual([
      expect.stringContaining("is written by two steps"),
    ]);
    const takesV2: Entry = { ...fixture, steps: [{ ...emit, id: v2Emit.id }] };
    expect(collectSteps([v2, takesV2]).problems.map((problem) => problem.message)).toEqual([
      expect.stringContaining(`step ${v2Emit.id} names two different invocations`),
    ]);
  });

  test("its emitter requires the swaggest versions the Dispatch server's emitter requires", () => {
    const step = fixtureEntry(loadRegister(root, FIXTURE_REGISTER)).steps[0];
    const versions = (gomod: string) => {
      const read = spawn(["go", "mod", "edit", "-json", gomod], root, { GOWORK: "off" });
      expect(read.stderr).toBe("");
      const requires: { Path: string; Version: string }[] = JSON.parse(read.stdout).Require;
      return Object.fromEntries(
        requires
          .filter((require) => require.Path.startsWith("github.com/swaggest/"))
          .filter((require) => require.Path !== "github.com/swaggest/refl")
          .map((require) => [require.Path, require.Version])
      );
    };
    const fixture = versions(step?.generator.pin as string);
    expect(Object.keys(fixture).sort()).toEqual([
      "github.com/swaggest/jsonschema-go",
      "github.com/swaggest/openapi-go",
    ]);
    const envoy = versions("packages/envoy/go.mod");
    for (const [module, version] of Object.entries(fixture)) expect(envoy[module]).toBe(version);
  }, 60_000);
});

/** A component schema of `document` by its `$ref`. */
function component(document: Document, ref: string): Schema {
  const name = ref.replace("#/components/schemas/", "");
  const schema = document.components.schemas[name];
  if (schema === undefined) throw new Error(`no component ${name}`);
  return schema;
}

interface Schema {
  $ref?: string;
  type?: string | string[];
  format?: string;
  maximum?: number;
  enum?: unknown[];
  "x-extensible-enum"?: unknown[];
  additionalProperties?: unknown;
  properties?: Record<string, Schema>;
}

interface MediaTypes {
  description?: string;
  content?: Record<string, { schema: Schema }>;
}

interface Document {
  paths: Record<
    string,
    Record<string, { requestBody?: MediaTypes; responses: Record<string, MediaTypes> }>
  >;
  components: { schemas: Record<string, Schema> };
}

/** The names of the components `schema` reaches through `$ref`, itself among them. */
function reached(document: Document, schema: Schema, into = new Set<string>()): Set<string> {
  if (schema.$ref !== undefined) {
    const name = schema.$ref.replace("#/components/schemas/", "");
    if (into.has(name)) return into;
    into.add(name);
    reached(document, component(document, schema.$ref), into);
  }
  for (const property of Object.values(schema.properties ?? {})) reached(document, property, into);
  return into;
}

describe("the fixture contract", () => {
  test("is the document its registered emitter step writes, holding each shape the checks read", () => {
    const entry = fixtureEntry(loadRegister(root, FIXTURE_REGISTER));
    const out = suite.scratch();
    const steps = entry.steps
      .filter((step) => step.kind === "emitter")
      .map((step) => ({ ...step, entries: [entry.file] }));
    expect(runSteps(steps, root, out, { overlay: false })).toEqual([DOCUMENT, VALUES]);
    const document: Document = JSON.parse(readFileSync(join(out, DOCUMENT), "utf8"));
    const answer = (path: string, method: string, status: string) =>
      document.paths[path]?.[method]?.responses[status];
    const json = (path: string, method: string, status: string) =>
      answer(path, method, status)?.content?.["application/json"]?.schema as Schema;

    // An open answer, and a closed one.
    const open = component(document, json("/things/{id}", "get", "200").$ref as string);
    expect(open.additionalProperties).toBeUndefined();
    const closed = component(document, json("/things", "post", "201").$ref as string);
    expect(closed.additionalProperties).toBe(false);

    // A component a request and an answer share.
    const request = document.paths["/things"]?.post?.requestBody?.content?.["application/json"]
      ?.schema as Schema;
    const requested = reached(document, request);
    const answered = reached(document, json("/things/{id}", "get", "200"));
    expect([...requested].filter((name) => answered.has(name))).toEqual(["Label"]);

    // An open set, and a bounded integer, in the open answer.
    const properties = Object.values(open.properties ?? {});
    expect(
      properties.filter(
        (property) =>
          property.type === "string" &&
          Array.isArray(property["x-extensible-enum"]) &&
          property.enum === undefined
      )
    ).toHaveLength(1);
    expect(
      properties.filter(
        (property) =>
          property.format === "int64" &&
          property.maximum !== undefined &&
          property.maximum <= Number.MAX_SAFE_INTEGER
      )
    ).toHaveLength(1);

    // A no-content answer, and a declared non-JSON content type.
    expect(answer("/things/{id}", "delete", "204")).toEqual({ description: "No Content" });
    expect(Object.keys(answer("/things/{id}/note", "get", "200")?.content ?? {})).toEqual([
      "text/plain",
    ]);

    // A values output, of the open answer's schema.
    const values = entry.steps
      .flatMap((step) => step.outputs)
      .find(({ kind }) => kind === "values");
    expect(values).toEqual({ path: VALUES, kind: "values", schema: "Thing" });
    expect(Object.keys(JSON.parse(readFileSync(join(out, VALUES), "utf8"))).sort()).toEqual(
      Object.keys(component(document, "#/components/schemas/Thing").properties ?? {}).sort()
    );
  }, 120_000);
});
