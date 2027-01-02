import { describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { shortened, shorterTexts, shortestDocuments } from "./shorten.ts";

describe("the shorter texts", () => {
  test("leave out one stretch of lines first, and of letters after that", () => {
    expect(shorterTexts("a\nb\nc\n", 0).sort()).toEqual([
      "a\n",
      "a\nb\n",
      "a\nc\n",
      "b\nc\n",
      "c\n",
    ]);
    expect(shorterTexts("a🎉b", 1).sort()).toEqual(["a", "ab", "a🎉", "b", "🎉b"]);
  });

  test("have a fixed bound for a long text", () => {
    expect(shorterTexts("word ".repeat(2_000), 1).length).toBeLessThan(80);
    expect(shorterTexts("a\n".repeat(2_000), 0).length).toBeLessThan(80);
  });
});

test("a fault that no text shows names the shortest document with it", () => {
  const at = mkdtempSync(join(tmpdir(), "shorten-"));
  try {
    const long = { type: "doc", content: [{ type: "hr" }] };
    const rows = [
      { state: "NEW", kind: "editor's text", head: { md: "", doc: long } },
      { state: "NEW", kind: "editor's text", head: { md: "", doc: { type: "doc" } } },
      { state: "NEW", kind: "server's text", head: { md: "", doc: long } },
      { state: "NEW", kind: "server's text", head: { md: "a\n" } },
      { state: "HELD", kind: "editor's spacing", head: { md: "", doc: long } },
    ];
    const report = join(at, "report.jsonl");
    writeFileSync(report, rows.map((row) => `${JSON.stringify(row)}\n`).join(""));
    expect(shortestDocuments(report)).toEqual([
      { fault: "NEW editor's text", md: '{"type":"doc"}' },
    ]);
  } finally {
    rmSync(at, { recursive: true, force: true });
  }
});

test("a step stays only where the same fault stays", () => {
  const at = mkdtempSync(join(tmpdir(), "shorten-"));
  try {
    const report = (name: string, rows: [string, string, string][]) => {
      const path = join(at, name);
      const text = rows.map(([state, kind, md]) => JSON.stringify({ state, kind, head: { md } }));
      writeFileSync(path, `${text.join("\n")}\n`);
      return path;
    };
    const read = report("read", [
      ["NEW", "reading", "a\nlonger\n"],
      ["NEW", "reading", "a\nbc\n"],
      ["HELD", "display", "h\n"],
      ["NEW", "display", "d\n"],
    ]);
    const lines = report("lines", [
      ["NEW", "display", "a\n"],
      ["HELD", "reading", "a\n"],
      ["NEW", "reading", "bc\n"],
    ]);
    const letters = report("letters", [["NEW", "reading", "b"]]);
    expect(shortened([read, lines, letters])).toEqual([
      { fault: "NEW reading", md: "b" },
      { fault: "NEW display", md: "d\n" },
    ]);
  } finally {
    rmSync(at, { recursive: true, force: true });
  }
});
