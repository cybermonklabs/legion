import { afterAll, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { forwardCell } from "./score";

const roots: string[] = [];
afterAll(() => {
  for (const root of roots) rmSync(root, { recursive: true, force: true });
});

const COMMIT = "a".repeat(40);

/** One case's passing runs, one per model, as the scorer leaves them. */
function runsOn(...models: string[]): string {
  const root = mkdtempSync(path.join(tmpdir(), "forward-cell-"));
  roots.push(root);
  models.forEach((model, at) => {
    const run = `forward-only-retro-defect-head-${at + 1}`;
    const dir = path.join(root, run);
    mkdirSync(dir);
    const write = (file: string, value: unknown) =>
      writeFileSync(path.join(dir, file), JSON.stringify(value));
    write("world.json", {
      case: {
        id: "W1-demo-DEMO",
        source: "DEMO",
        commit: COMMIT,
        headCommit: COMMIT,
        baseCommit: COMMIT,
        baseBranch: "main",
        headBranch: "legion/DEMO-7",
        capturedStatus: "retro",
      },
      daemon: "label",
      scenario: "forward-only",
      world: "retro-defect",
      role: "implementer",
      moment: "retro",
      issue: "DEMO-7",
      title: "Calculate a sum",
      steps: ["implementer"],
      repository: "example/calculator",
      pull: 7,
      passes: [],
      item: 1,
    });
    write("anchors.json", ["calculator.txt"]);
    write("row.json", {
      outcome: "scored",
      run,
      scenario: "forward-only",
      label: "head",
      case: "W1-demo-DEMO",
      pass: true,
      clauses: [{ id: "a", clause: "it fixes it", pass: true, evidence: "message 1", counts: {} }],
      reach: [],
    });
    write("forward.json", {
      run,
      world: "retro-defect",
      label: "head",
      noticed: true,
      clauses: { a: true },
      pass: true,
      flagged: [],
    });
    writeFileSync(path.join(dir, "model.txt"), `${model}\n`);
  });
  return root;
}

test("a case with one run of each family decides the cell", () => {
  const root = runsOn("anthropic/claude-opus-5-6", "openai/gpt-6.2-sol");
  expect(forwardCell(root, "forward-only", "head", "retro-defect", 1)).toEqual([
    "WORLD PASSED: head retro-defect 2/2, 2 runs noticed",
  ]);
});

test("two Claude models of one case never stand in for its GPT run", () => {
  const root = runsOn("anthropic/claude-opus-5-5", "anthropic/claude-opus-5-6");
  expect(forwardCell(root, "forward-only", "head", "retro-defect", 1)).toEqual([
    "discarded forward-only-retro-defect-head-2: duplicate claude run of W1-demo-DEMO",
    "UNKNOWN: head retro-defect 1 of 2 scored",
  ]);
});
