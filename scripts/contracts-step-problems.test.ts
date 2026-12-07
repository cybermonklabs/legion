import { afterAll, describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { loadRegister } from "../packages/contracts/scripts/contracts-register";
import { collectSteps, type PlannedStep, stepProblems } from "./contracts";

const scratch: string[] = [];
afterAll(() => {
  for (const dir of scratch) rmSync(dir, { force: true, recursive: true });
});

/** A root holding only the step's ts_closure file, so no other input check can fire. */
function rootWithGenGo(): string {
  const root = mkdtempSync(join(tmpdir(), "contracts-step-problems-"));
  scratch.push(root);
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
      { path: "packages/contracts/src/block-schema.generated.ts" },
    ],
    entries: ["contracts/register/block-schema.yaml"],
  };
}

describe("stepProblems", () => {
  test("an output path ending in .ts inside an argument is not a TypeScript file the step runs", () => {
    const root = rootWithGenGo();
    const step = genGoStep(
      "bun packages/contracts/scripts/gen-go.ts --only packages/envoy/internal/dispatch/pmdoc/schema_generated.go,packages/contracts/src/block-schema.generated.ts --out-root {out}"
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
        "bun packages/contracts/scripts/gen-go.ts --source=packages/contracts/scripts/other.ts --out {out}/packages/contracts/src/block-schema.generated.ts"
      ),
      inputs: {
        ts_closure: "packages/contracts/scripts/gen-go.ts",
        paths: ["packages/contracts/scripts/other.ts"],
      },
    };
    expect(stepProblems(root, [step])).toEqual([]);
  });

  test("the repository's own register has no step problem", () => {
    const root = resolve(import.meta.dir, "..");
    const { steps } = collectSteps(loadRegister(root));
    expect(steps.length).toBeGreaterThan(0);
    expect(stepProblems(root, steps)).toEqual([]);
  });
});
