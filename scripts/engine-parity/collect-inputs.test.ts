// The tests set keeps inputs from tests and fixture answers removed at the head.
import { expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

test("the tests set unions head and base files, including removed engine answers", () => {
  const scratch = mkdtempSync(join(process.env.TMPDIR ?? tmpdir(), "parity-inputs-test."));
  try {
    const head = join(scratch, "head");
    const base = join(scratch, "base");
    const out = join(scratch, "out");
    for (const directory of [head, base, out]) mkdirSync(directory);
    writeFileSync(join(head, "test.go"), 'package test\nvar cases = []string{"shared", "new"}\n');
    writeFileSync(join(base, "test.go"), 'package test\nvar cases = []string{"shared", "old"}\n');
    const tree = { type: "doc", content: [{ type: "paragraph", content: [{ type: "text", text: "tree" }] }] };
    writeFileSync(join(base, "engine-answers.json"), JSON.stringify([
      { kind: "markdown", input: "retired Markdown input", output: {} },
      { kind: "serialize", input: JSON.stringify(tree), output: "retired output" },
    ]));
    const patterns = join(scratch, "sources.txt");
    writeFileSync(patterns, "test.go\nengine-answers.json\n");
    const command = Bun.spawnSync([
      "bun", join(import.meta.dir, "collect-inputs.ts"), "--root", head,
      "--base-root", base, "--out", out, "--sets", "tests", "--test-sources", patterns,
    ], { stdout: "pipe", stderr: "pipe" });
    expect(command.exitCode).toBe(0);
    const inputs = readFileSync(join(out, "tests.jsonl"), "utf8").trim().split("\n")
      .map((line) => JSON.parse(line) as { id: string; md?: string });
    const texts = inputs.map((input) => input.md);
    expect(texts.filter((text) => text === "shared")).toHaveLength(1);
    for (const text of ["new", "old", "retired Markdown input", JSON.stringify(tree)]) {
      expect(texts).toContain(text);
    }
    expect(inputs.find((input) => input.md === "old")?.id).toContain("#base");
    expect(new Set(inputs.map((input) => input.id)).size).toBe(inputs.length);
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
});
