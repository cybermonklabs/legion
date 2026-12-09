import { describe, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { loadRegister } from "../../packages/contracts/scripts/contracts-register";
import { collectSteps, type PlannedStep, stepProblems } from "./steps";

const scratch = temporaryDirectories("contracts-step-problems");

/** A root holding only the step's ts_closure file, so no other input check can fire. */
function rootWithGenGo(): string {
  const root = scratch();
  mkdirSync(join(root, "packages/contracts/scripts"), { recursive: true });
  writeFileSync(join(root, "packages/contracts/scripts/gen-go.ts"), "export {};\n");
  writeFileSync(join(root, "packages/contracts/scripts/other.ts"), "export {};\n");
  return root;
}

function genGoStep(run: string): PlannedStep {
  return {
    id: "gen-go-block-schema",
    kind: "generator",
    generator: { kind: "script", script: "packages/contracts/scripts/gen-go.ts" },
    run,
    list: "bun packages/contracts/scripts/gen-go.ts --list-outputs",
    inputs: { ts_closure: "packages/contracts/scripts/gen-go.ts" },
    outputs: [
      {
        path: "packages/envoy/internal/dispatch/pmdoc/schema_generated.go",
        exception: { child: "closed-sets" },
      },
      { path: "packages/contracts/generated/block-schema/types.ts" },
    ],
    entries: ["contracts/register/block-schema.yaml"],
  };
}

/** An emitter step that compiles Go in `packages/envoy`, as the register's two emitters do. */
function goStep(run: string, inputs: PlannedStep["inputs"]): PlannedStep {
  return {
    id: "dispatch-openapi-v9",
    kind: "emitter",
    generator: {
      kind: "go-library",
      module: "github.com/swaggest/openapi-go",
      pin: "packages/envoy/go.mod",
    },
    run,
    cwd: "packages/envoy",
    inputs,
    outputs: [{ path: "packages/contracts/schemas/dispatch-openapi-v9.json" }],
    entries: ["contracts/register/dispatch-api-v9.yaml"],
  };
}

describe("stepProblems", () => {
  test("an output path ending in .ts inside an argument is not a TypeScript file the step runs", () => {
    const root = rootWithGenGo();
    const step = genGoStep(
      "bun packages/contracts/scripts/gen-go.ts --only packages/envoy/internal/dispatch/pmdoc/schema_generated.go,packages/contracts/generated/block-schema/types.ts --out-root {out}"
    );
    expect(stepProblems(root, [step])).toEqual([]);
  });

  test("a TypeScript file the step starts and its ts_closure does not name is still a problem", () => {
    const root = rootWithGenGo();
    const step = genGoStep("bun packages/contracts/scripts/other.ts --out-root {out}");
    expect(stepProblems(root, [step])).toEqual([
      expect.objectContaining({
        kind: "register",
        file: "packages/contracts/scripts/other.ts",
        message: expect.stringContaining("gen-go-block-schema"),
      }),
    ]);
  });

  // A TypeScript file named in any runner form, other than the step's ts_closure, is a problem of
  // the step naming that file.
  const undeclared: [string, string, string][] = [
    [
      "node",
      "node packages/contracts/scripts/other.ts --out-root {out}",
      "packages/contracts/scripts/other.ts",
    ],
    [
      "bunx tsx",
      "bunx tsx packages/contracts/scripts/other.ts --out-root {out}",
      "packages/contracts/scripts/other.ts",
    ],
    [
      "bun --cwd",
      "bun --cwd packages/contracts scripts/other.ts --out-root {out}",
      "scripts/other.ts",
    ],
  ];
  for (const [form, run, file] of undeclared) {
    test(`a TypeScript file started by ${form} that its ts_closure does not name is a problem`, () => {
      const root = rootWithGenGo();
      expect(stepProblems(root, [genGoStep(run)])).toEqual([
        expect.objectContaining({
          kind: "register",
          file,
          message: expect.stringContaining("gen-go-block-schema"),
        }),
      ]);
    });
  }

  test("a TypeScript file the step declares as an input or writes as an output is no problem", () => {
    const root = rootWithGenGo();
    const step = {
      ...genGoStep(
        "bun packages/contracts/scripts/gen-go.ts --source=packages/contracts/scripts/other.ts --out {out}/packages/contracts/generated/block-schema/types.ts"
      ),
      inputs: {
        ts_closure: "packages/contracts/scripts/gen-go.ts",
        paths: ["packages/contracts/scripts/other.ts"],
      },
    };
    expect(stepProblems(root, [step])).toEqual([]);
  });

  // A step input names a file the step reads: one that matches nothing, as a path or as a glob,
  // and that no step writes, is a problem of the step naming that input.
  const missingInputs: [string, string, string][] = [
    [
      "a path",
      "packages/contracts/schemas/gone.json",
      "step gen-go-block-schema: its input packages/contracts/schemas/gone.json matches nothing, and no step writes it",
    ],
    [
      "a glob",
      "packages/contracts/schemas/*.json",
      "step gen-go-block-schema: its input packages/contracts/schemas/*.json matches nothing",
    ],
  ];
  for (const [form, input, named] of missingInputs) {
    test(`refuses a step input, ${form}, that matches nothing, naming it`, () => {
      const step = {
        ...genGoStep("bun packages/contracts/scripts/gen-go.ts --out-root {out}"),
        inputs: { ts_closure: "packages/contracts/scripts/gen-go.ts", paths: [input] },
      };
      expect(stepProblems(rootWithGenGo(), [step])).toEqual([
        expect.objectContaining({ kind: "register", file: input, message: named }),
      ]);
    });
  }

  test("refuses a ts_closure that is no file, naming it", () => {
    const step = {
      ...genGoStep("bun packages/contracts/scripts/gen-go.ts --out-root {out}"),
      inputs: { ts_closure: "packages/contracts/scripts" },
    };
    expect(stepProblems(rootWithGenGo(), [step])).toContainEqual(
      expect.objectContaining({
        kind: "register",
        file: "packages/contracts/scripts",
        message: "step gen-go-block-schema: its ts_closure packages/contracts/scripts is no file",
      })
    );
  });

  // In check mode a Go compile reads the regenerated files only through `{overlay}`, and the
  // stamp and the step order know what it reads only through its go_closure: a Go step without
  // either would read the committed Go with no error.
  const goSteps: [string, PlannedStep, string][] = [
    [
      "a step with a go_closure whose run has no {overlay}",
      goStep("go run ./cmd/dispatch openapi --out {out}/packages/contracts/schemas/v9.json", {
        go_closure: "./cmd/dispatch",
      }),
      "step dispatch-openapi-v9: it compiles Go, and its run has no {overlay}",
    ],
    [
      "a step whose run compiles Go with no go_closure",
      goStep(
        "go run {overlay} ./cmd/dispatch openapi --out {out}/packages/contracts/schemas/v9.json",
        {}
      ),
      "step dispatch-openapi-v9: it compiles Go, and it names no go_closure",
    ],
    [
      "a step whose run builds Go with neither",
      goStep("go build -o {out}/bin/dispatch ./cmd/dispatch", {}),
      "step dispatch-openapi-v9: it compiles Go, and its run has no {overlay}",
    ],
  ];
  for (const [name, step, named] of goSteps) {
    test(`refuses ${name}, naming the step`, () => {
      const problems = stepProblems(scratch(), [step]);
      expect(problems.map((problem) => problem.message)).toContainEqual(
        expect.stringContaining(named)
      );
    });
  }

  test("a Go step whose run passes {overlay} and that names its go_closure is no problem", () => {
    const step = goStep(
      "go run {overlay} ./cmd/dispatch openapi --out {out}/packages/contracts/schemas/v9.json",
      { go_closure: "./cmd/dispatch" }
    );
    expect(stepProblems(scratch(), [step])).toEqual([]);
  });

  test("refuses an output path that is absolute, naming its entry", () => {
    const step = {
      ...genGoStep("bun packages/contracts/scripts/gen-go.ts --out-root {out}"),
      outputs: [{ path: "/escaped.go", exception: { child: "closed-sets" } }],
    };
    expect(stepProblems(rootWithGenGo(), [step])).toEqual([
      expect.objectContaining({
        kind: "register",
        entry: "contracts/register/block-schema.yaml",
        file: "/escaped.go",
        message: expect.stringContaining("its output /escaped.go lies outside the repository root"),
      }),
    ]);
  });

  test("the repository's own register has no step problem", () => {
    const root = resolve(import.meta.dir, "../..");
    const { steps } = collectSteps(loadRegister(root));
    expect(steps.length).toBeGreaterThan(0);
    expect(stepProblems(root, steps)).toEqual([]);
  });
});
