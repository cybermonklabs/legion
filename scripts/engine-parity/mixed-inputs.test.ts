import { expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { writeMixedInputs } from "./mixed-inputs.ts";

test("the mixed build takes the head's bytes only where they differ and the head reads them back", () => {
  const scratch = mkdtempSync(join(process.env.TMPDIR ?? tmpdir(), "parity-mixed-inputs."));
  try {
    const source = "fixture:mixed";
    const tree = { type: "doc" };
    const rows = [
      { id: "rewritten", md: "- a\n", write: { markdown: "* a\n", read_back: { tree } } },
      { id: "same-bytes", md: "a\n", write: { markdown: "a\n", read_back: { tree } } },
      { id: "no-read-back", md: "- b\n", write: { markdown: "* b\n" } },
      { id: "refused", md: "<div>\n" },
    ];
    const jsonl = (name: string, values: unknown[]) => {
      const path = join(scratch, name);
      writeFileSync(path, values.map((value) => `${JSON.stringify(value)}\n`).join(""));
      return path;
    };
    const inputs = jsonl("inputs.jsonl", [
      ...rows.map(({ id, md }) => ({ id, source, md })),
      { id: "tree", source, tree },
    ]);
    const candidate = jsonl("candidate.jsonl", [
      ...rows.map(({ id, write }) => ({ id, source, write })),
      { id: "tree", source },
    ]);
    const out = join(scratch, "mixed-inputs.jsonl");
    expect(writeMixedInputs(inputs, candidate, out)).toBe(1);
    expect(readFileSync(out, "utf8")).toBe(
      `${JSON.stringify({ id: "rewritten", source, md: "* a\n" })}\n`
    );
    const shifted = jsonl("shifted.jsonl", [{ id: "other", source }]);
    expect(() => writeMixedInputs(inputs, shifted, out)).toThrow();
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
});
