import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { cpSync, mkdirSync, readFileSync, realpathSync, symlinkSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { captureEnvironment, type EnvironmentRestore } from "@legion/test-fixtures/environment";
import {
  type Entry,
  FIXTURE_REGISTER,
  FIXTURE_ROOTS,
  fileId,
  loadRegister,
} from "../../packages/contracts/scripts/contracts-register";
import { edit, fixtureSuite, write } from "./fixture";
import { resolveInputs } from "./inputs";
import { checkRegister } from "./register-check";
import { checkContracts } from "./run";
import { collectSteps, runSteps } from "./steps";

// The fixture roots use the production register's reader and checks. The positive check runs on
// fixtureSuite's miniature repository with the actual fixture entries and their source files,
// not on the production checkout. contracts-fixture's registered emitter still
// builds its document with the swaggest openapi-go the Dispatch server's emitter uses.

const root = resolve(import.meta.dir, "../..");
const FIXTURE = "contracts-fixture";
const DOCUMENT = `packages/contracts/generated/${FIXTURE}/openapi.json`;
const VALUES = `packages/contracts/generated/${FIXTURE}/values.json`;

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

/** The miniature production tree with the real fixture register, sources, pins and recordings. */
function fixtureRepository(): string {
  const tree = suite.copy();
  const copy = (path: string, target = path) => {
    mkdirSync(dirname(join(tree, target)), { recursive: true });
    cpSync(join(root, path), join(tree, target), { recursive: true });
  };
  for (const path of [
    ".github/workflows/release-envoy-listener.yaml",
    "packages/contracts/package.json",
    ...FIXTURE_ROOTS,
    "packages/contracts/scripts/testdata/gotypes",
    "packages/contracts/scripts/contracts-ajv.test.ts",
    "packages/envoy/go.mod",
    "packages/envoy/go.sum",
    "go.work",
    "go.work.sum",
    "packages/daemon/go.mod",
    "packages/daemon/go.sum",
    "packages/envoy/infra/go.mod",
    "packages/envoy/infra/go.sum",
    "packages/envoy/contracttest/internal/fixturedoc",
    "packages/envoy/contracttest/internal/replayfixture",
    "packages/envoy/contracttest/answer_test.go",
    "packages/envoy/contracttest/replay_test.go",
    "packages/test-fixtures/src/contracts.test.ts",
    "packages/test-fixtures/testdata/cases/integer-bounds-and-null-lists.json",
    "scripts/contracts/fixture-register.test.ts",
    "contracts/replay/contracts-test-replay",
    "tools/go.mod",
    "tools/go.sum",
  ]) {
    copy(path);
  }

  // go in gomod reads this go.work, so it lists fixture-doc's ./gomod beside the copied modules.
  edit(tree, "go.work", "use (\n", "use (\n\t./gomod\n");

  // gen-reader imports gen-api as a library. Keep its unchanged source closure together without
  // replacing the miniature gen-api generator, whose own output list belongs to fixture-doc.
  // The registered path links only to this row's copied source, never to the checkout.
  const scripts = "packages/contracts/scripts";
  const readerSource = `${scripts}/fixture-reader`;
  for (const file of ["gen-reader.ts", "gen-api.ts", "contracts-ajv.ts", "contracts-register.ts"]) {
    copy(`${scripts}/${file}`, `${readerSource}/${file}`);
  }
  symlinkSync("fixture-reader/gen-reader.ts", join(tree, scripts, "gen-reader.ts"));

  // Commit the actual Go output and replay recordings, not a freshly generated replacement, so
  // drift compares the committed output and replay compares the recordings against origin/main.
  suite.git(tree, "add", "-A");
  suite.git(tree, "commit", "-qm", "fixture register");
  suite.git(tree, "update-ref", "refs/remotes/origin/main", "HEAD");

  // Only installed packages are shared. Every repository source the generator reads is copied.
  const modules = "packages/contracts/node_modules";
  mkdirSync(join(tree, modules), { recursive: true });
  for (const name of [
    "ajv",
    "ajv-formats",
    "json-schema-to-typescript",
    "openapi-typescript",
    "yaml",
    "zod",
  ]) {
    symlinkSync(realpathSync(join(root, modules, name)), join(tree, modules, name), "dir");
  }
  return tree;
}

describe("the fixture register", () => {
  test("passes every check of contracts:check, through the same check code", async () => {
    expect(await checkContracts(fixtureRepository(), { register: FIXTURE_REGISTER })).toEqual([]);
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

  // The fixture's emitter is a package of the Dispatch server's module, so it reflects with the
  // swaggest openapi-go that module's go.mod pins for the Dispatch server's emitter.
  test("its emitter is pinned and run as the Dispatch server's emitter is", () => {
    const entries = loadRegister(root, FIXTURE_REGISTER);
    const [emit] = fixtureEntry(entries).steps;
    const [v2Emit] = (entries.find((entry) => entry.id === "dispatch-api-v2") as Entry).steps;
    if (emit === undefined || v2Emit === undefined) throw new Error("no emitter step");
    expect({ generator: emit.generator, cwd: emit.cwd, env: emit.env }).toEqual({
      generator: v2Emit.generator,
      cwd: v2Emit.cwd,
      env: v2Emit.env,
    });
    expect(emit.generator.pin).toBe("packages/envoy/go.mod");
  });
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
