import { expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";

test("broker extracts compare their exact output text, not Markdown parses or minted-id normalization", () => {
  const scratch = mkdtempSync(join(process.env.TMPDIR ?? tmpdir(), "parity-spec-compare."));
  try {
    const source = "fixture:spec-extract";
    const rows = [
      { id: "changed", before: "Before.", after: "After." },
      { id: "id-like-text", before: "parity-minted-000001", after: "parity-minted-000002" },
      { id: "control", before: "Same.", after: "Same." },
    ];
    const files: Record<string, string> = {};
    for (const name of ["inputs", "reference", "candidate", "spec-reference", "spec-candidate"]) {
      const records = rows.map((row) => {
        if (name === "inputs") return { id: row.id, source, md: "One parsed tree.\n" };
        if (name.startsWith("spec-")) {
          return {
            id: row.id,
            source,
            facts: { spec_extract: { value: name === "spec-reference" ? row.before : row.after } },
          };
        }
        return { id: row.id, source };
      });
      const path = join(scratch, `${name}.jsonl`);
      writeFileSync(path, records.map((row) => JSON.stringify(row)).join("\n"));
      files[name] = path;
    }
    const report = join(scratch, "report.jsonl");
    const run = Bun.spawnSync(
      [
        "bun",
        join(import.meta.dir, "compare.ts"),
        "--root",
        resolve(import.meta.dir, "../.."),
        ...Object.entries(files).flatMap(([name, path]) => [`--${name}`, path]),
        "--report",
        report,
      ],
      { stdout: "pipe", stderr: "pipe" }
    );
    expect(run.exitCode).toBe(0);
    const differences = readFileSync(report, "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    const extracts = differences.filter((row) => row.field === "fact:spec_extract");
    expect(extracts.map((row) => row.id)).toEqual(["changed", "id-like-text"]);
    expect(extracts.every((row) => row.kind === "c")).toBe(true);
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
});
