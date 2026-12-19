import { describe, expect, test } from "bun:test";
import { cpSync, existsSync, readFileSync, renameSync } from "node:fs";
import { dirname, join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { loadRegister } from "../../packages/contracts/scripts/contracts-register";
import { bun, DERIVED, edit, fixtureSuite, write } from "./fixture";
import { checkContracts } from "./run";
import { type PlannedStep, runSteps } from "./steps";

// The step graph and its isolation: the order the steps run in, and in check mode what each Go
// compile reads. Each row plants one fault in a copy of the generated, committed fixture tree
// (scripts/contracts/fixture.ts).

const suite = fixtureSuite("contracts-steps");

/** Makes fixture-doc's generator write a second file at `outside`, a path relative to its output
 * root that leads out of it, and names that file as an output of its step. */
function escapingOutput(root: string, outside: string) {
  edit(
    root,
    "packages/contracts/scripts/gen-api.ts",
    "writeFileSync(target,",
    `writeFileSync(join(args[args.indexOf("--out-root") + 1], ${JSON.stringify(outside)}), "{}\\n");\nwriteFileSync(target,`
  );
  edit(
    root,
    "contracts/register/fixture-doc.yaml",
    `      - {path: ${DERIVED}}`,
    `      - {path: ${DERIVED}}\n      - {path: ${outside}}`
  );
}

describe("graph and isolation", () => {
  test("fails on a cycle between two steps, naming both", () => {
    const root = suite.copy();
    edit(
      root,
      "contracts/register/fixture-consts.yaml",
      "inputs: {ts_closure: packages/contracts/scripts/gen-go.ts}",
      `inputs: {ts_closure: packages/contracts/scripts/gen-go.ts, paths: [${DERIVED}]}`
    );
    const done = suite.run(root, ["--check"]);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("cycle");
    expect(done.stderr).toContain("gen-go-fixture");
    expect(done.stderr).toContain("emit-fixture");
  }, 120_000);

  test("compiles the emitter from the regenerated Go, not the stale committed Go", () => {
    const root = suite.copy();
    edit(root, "packages/contracts/src/consts.ts", '"A"', '"B"');
    const done = suite.run(root, ["--check"]);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("drift: gomod/consts/generated.go");
    expect(done.stderr).toContain("drift: doc/emitted.json");
  }, 120_000);

  // The emitted document copies the embedded pages.json, so it can differ from the committed
  // document only when the compile read the regenerated pages.json through the overlay.
  test("an embedded generated file is overlaid: the emitted document that embeds it is named", () => {
    const root = suite.copy();
    edit(root, "packages/contracts/src/consts.ts", '["/a"]', '["/a", "/b"]');
    const done = suite.run(root, ["--check"]);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("drift: gomod/pages/pages.json");
    expect(done.stderr).toContain("drift: doc/emitted.json");
  }, 120_000);

  // The counter-control: without the overlay the compile reads the stale committed pages.json,
  // so the embedded file's own drift is named and the document's is not. The row above can fail.
  // The command runs in this process here, so its go and git take the suite's environment from
  // process.env for the row.
  test("with the overlay off, only the embedded file's own drift is named", async () => {
    const root = suite.copy();
    edit(root, "packages/contracts/src/consts.ts", '["/a"]', '["/a", "/b"]');
    const restore = captureEnvironment(Object.keys(suite.environment));
    let files: (string | undefined)[];
    try {
      Object.assign(process.env, suite.environment);
      const problems = await checkContracts(root, { overlay: false });
      files = problems.map((problem) => problem.file);
    } finally {
      restore();
    }
    expect(files).toContain("gomod/pages/pages.json");
    expect(files).not.toContain("doc/emitted.json");
  }, 120_000);

  test("a hand-edited tracked document changes nothing a scratch generator reads", () => {
    const root = suite.copy();
    edit(root, "doc/emitted.json", '"sign":"A"', '"sign":"Z"');
    const done = suite.run(root, ["--check"]);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("drift: doc/emitted.json");
    expect(done.stderr).not.toContain(DERIVED);
  }, 120_000);

  test("fails on one step id that names two different invocations", () => {
    const root = suite.copy();
    write(
      root,
      "contracts/register/fixture-twin.yaml",
      readFileSync(join(root, "contracts/register/fixture-consts.yaml"), "utf8")
        .replace("id: fixture-consts", "id: fixture-twin")
        .replace("--out-root {out}", "--out-root {out} --twin")
    );
    const done = suite.run(root, ["--check"]);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("gen-go-fixture");
    expect(done.stderr).toContain("two different invocations");
  }, 120_000);

  test("fails on a step that writes no file at an output it declares, naming the step and the output", () => {
    const root = suite.copy();
    const missing = "packages/contracts/generated/fixture-doc/missing.json";
    edit(
      root,
      "contracts/register/fixture-doc.yaml",
      `      - {path: ${DERIVED}}`,
      `      - {path: ${DERIVED}}\n      - {path: ${missing}}`
    );
    const done = suite.run(root, ["--check"]);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain(`step derive-fixture wrote no ${missing}`);
  }, 120_000);
});

describe("prebuilt Dispatch eligibility", () => {
  for (const row of [
    { name: "overlay checks", overlay: true },
    { name: "another working directory spelling", cwd: "./packages/envoy" },
    { name: "another Go closure", closure: "./cmd/emit" },
    {
      name: "other go run flags",
      run: "go run -trimpath ./cmd/dispatch --out {out}/doc/emitted.json",
    },
    {
      name: "another Go command prefix",
      run: "go -C . run ./cmd/dispatch --out {out}/doc/emitted.json",
    },
    { name: "changed compile inputs", untouched: false },
  ]) {
    test(`keeps the registered command for ${row.name}`, () => {
      const root = suite.copy();
      cpSync(join(root, "gomod"), join(root, "packages/envoy"), { recursive: true });
      renameSync(join(root, "packages/envoy/cmd/emit"), join(root, "packages/envoy/cmd/dispatch"));
      const entry = loadRegister(root).find((entry) => entry.id === "fixture-doc");
      if (entry === undefined) throw new Error("fixture-doc is not registered");
      const emitter = entry.steps[0];
      if (emitter === undefined) throw new Error("fixture-doc has no emitter step");
      const step: PlannedStep = {
        ...emitter,
        entries: [entry.file],
        env: suite.environment,
        cwd: row.cwd ?? "packages/envoy",
        inputs: { go_closure: row.closure ?? "./cmd/dispatch" },
        run: row.run ?? "go run {overlay} ./cmd/dispatch --out {out}/doc/emitted.json",
      };
      const out = suite.scratch();
      let calls = 0;
      const written = runSteps([step], root, out, {
        overlay: row.overlay ?? false,
        prebuiltDispatch: {
          // Bun cannot accept the emitter's --out flag: an incorrect substitution fails.
          binary: bun,
          untouched() {
            calls++;
            return row.untouched ?? true;
          },
        },
      });
      expect(written).toEqual(["doc/emitted.json"]);
      expect(JSON.parse(readFileSync(join(out, "doc/emitted.json"), "utf8")).sign).toBe("A");
      expect(calls).toBe(row.untouched === false ? 1 : 0);
    }, 120_000);
  }
});

// An output path and a step's directory are read inside the tree, and in check mode the outputs
// inside the scratch directory: one that leads out of them is refused before any step runs,
// naming the register file that declares it. Each copy lies one level below a directory of the
// row's own, so a planted `..` that got through would land there.
describe("paths that lead out of the tree", () => {
  test("a write refuses an output path outside the repository root, writing nothing there", () => {
    const root = suite.copy();
    escapingOutput(root, "../escaped.json");
    const done = suite.run(root, []);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("contracts/register/fixture-doc.yaml");
    expect(done.stderr).toContain("its output ../escaped.json lies outside the repository root");
    expect(existsSync(join(dirname(root), "escaped.json"))).toBe(false);
  }, 120_000);

  test("a check refuses an output path outside its scratch directory, writing nothing there", () => {
    const root = suite.copy();
    const scratchParent = suite.scratch();
    escapingOutput(root, "../escaped.json");
    const done = suite.run(root, ["--check"], { ...suite.environment, TMPDIR: scratchParent });
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("contracts/register/fixture-doc.yaml");
    expect(done.stderr).toContain("its output ../escaped.json lies outside the repository root");
    expect(existsSync(join(scratchParent, "escaped.json"))).toBe(false);
  }, 120_000);

  test("refuses a step directory outside the repository root", () => {
    const root = suite.copy();
    edit(
      root,
      "contracts/register/fixture-doc.yaml",
      "  - id: derive-fixture\n",
      "  - id: derive-fixture\n    cwd: ..\n"
    );
    const done = suite.run(root, ["--check"]);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("contracts/register/fixture-doc.yaml");
    expect(done.stderr).toContain("its cwd .. lies outside the repository root");
  }, 120_000);
});
