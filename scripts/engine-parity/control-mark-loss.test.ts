import { expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import type { JSONNode } from "./engine.ts";

test("losing a mark beside U+000B or U+0085 is kind c, including when replacement text is repaired", () => {
  const scratch = mkdtempSync(join(process.env.TMPDIR ?? tmpdir(), "parity-control-loss."));
  try {
    const inputs = [];
    const reference = [];
    const candidate = [];
    for (const control of ["\u000b", "\u0085"]) {
      for (const mark of ["strong", "emphasis", "strike_through"]) {
        for (const replacement of [false, true]) {
          const id = `${control.codePointAt(0)}:${mark}:${replacement}`;
          const source = "fixture:control-mark-loss";
          const tree: JSONNode = {
            type: "doc",
            content: [
              {
                type: "paragraph",
                content: [
                  { type: "text", text: `x${control}` },
                  { type: "text", text: "!Zed", marks: [{ type: mark }] },
                  { type: "text", text: " y" },
                ],
              },
            ],
          };
          const lost: JSONNode = {
            type: "doc",
            content: [
              { type: "paragraph", content: [{ type: "text", text: `x${control}!Zed y` }] },
            ],
          };
          const old = structuredClone(tree);
          if (replacement) {
            const prefix = old.content?.[0]?.content?.[0];
            if (!prefix) throw new Error("the fixture has no prefix");
            prefix.text = "x\uFFFD";
          }
          inputs.push({ id, source, tree });
          reference.push({ id, source, write: { markdown: "before", read_back: { tree: old } } });
          candidate.push({ id, source, write: { markdown: "after", read_back: { tree: lost } } });
        }
      }
    }
    for (const [name, rows] of [
      ["inputs", inputs],
      ["reference", reference],
      ["candidate", candidate],
    ] as const) {
      writeFileSync(
        join(scratch, `${name}.jsonl`),
        rows.map((row) => JSON.stringify(row)).join("\n")
      );
    }
    const report = join(scratch, "report.jsonl");
    const run = Bun.spawnSync(
      [
        "bun",
        join(import.meta.dir, "compare.ts"),
        "--stage",
        "2",
        "--root",
        resolve(import.meta.dir, "../.."),
        "--inputs",
        join(scratch, "inputs.jsonl"),
        "--reference",
        join(scratch, "reference.jsonl"),
        "--candidate",
        join(scratch, "candidate.jsonl"),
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
    for (const field of ["write:markdown", "write:read_back"]) {
      const rows = differences.filter((row) => row.field === field);
      expect(rows).toHaveLength(12);
      expect(rows.every((row) => row.kind === "c")).toBe(true);
    }
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
});
