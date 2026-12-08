import { expect, spyOn, test } from "bun:test";
import type { DocumentJSON } from "../src/document-json";
import { canonicalInlineSource } from "../src/math";
import { withDomWindow } from "./dom-window";
import { type DrawingException, drawingException, drawn } from "./math-canonical-drawing";
import { mathCanonicalData, mathLargeCanonicalRows, mathPropertyRows } from "./math-testdata";

// A shared row of each of the first three exceptions, which must still draw otherwise, in a cell
// and out of one, and which its own rule alone explains.
const namedExceptions: [string, DrawingException][] = [
  ["\\text{a %c\n b}", "commentSpaces"],
  ["\\text{\\LaTeX%c\n b}", "commentControlWords"],
  ["\\verb|$|", "verbDollars"],
];

/** Whether `source` is one closed `\verb` whose content holds each code point once. */
function oneClosedVerbOfDistinctCodePoints(source: string): boolean {
  const delimiter = source.charAt("\\verb".length);
  const content = Array.from(source.slice("\\verb".length + 1, -1));
  return (
    source.startsWith("\\verb") &&
    source.endsWith(delimiter) &&
    !content.includes(delimiter) &&
    new Set(content).size === content.length
  );
}

// Compare every shared row and property source inside and outside a cell, and each large row
// that one closed verb holding each code point once makes, which splits out of a cell too. Every
// source that draws keeps its drawing, but where the named exceptions explain it by their rules,
// one alone or several together.
test("KaTeX draws each canonical inline source as it draws the source, where the source draws", async () => {
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (source: string) => drawn(target, source);
    // Held text keeps its dollars, whose drawing matches `\(` and `\)` inside a text group.
    expect(canonicalInlineSource("\\text{if $x>0$}")).toBe("\\text{if $x>0$}");
    expect(draw("\\text{if $x>0$}")).not.toBeNull();
    expect(draw("\\text{if $x>0$}")).toBe(draw("\\text{if \\(x>0\\)}"));
    expect(draw("a % note\nb")).not.toBeNull();
    expect(draw("a % note\nb")).toBe(draw("ab"));
    expect(draw("\\text{a%c\nb}")).toBe(draw("\\text{ab}"));
    expect(draw("a % note b")).toBeNull();
    expect(draw("x\\ ")).not.toBeNull();
    expect(draw("x\\ ")).toBe(draw("x\\space"));
    const failures = new Set<string>();
    const counts = {
      compared: 0,
      commentSpaces: 0,
      commentControlWords: 0,
      verbDollars: 0,
      splits: 0,
      combined: 0,
    };
    // The exceptions that explain each source's canonical drawing in a cell or out of one: none
    // where it draws as the source, and no entry where the source draws nothing, is its own
    // canonical form, or draws otherwise than any exception explains. `name` names a failure.
    const explained = new Map<string, DrawingException[]>();
    const drawings = new Map<string, string | null>();
    const explain = (source: string, cell: boolean, name: string) => {
      const key = JSON.stringify([source, cell]);
      if (!drawings.has(source)) drawings.set(source, draw(source));
      const before = drawings.get(source) ?? null;
      const canonical = canonicalInlineSource(source, cell);
      if (explained.has(key) || before === null || canonical === source) return;
      const after = draw(canonical);
      const exceptions =
        after === before ? [] : drawingException(source, canonical, before, after, draw);
      if (exceptions === null) {
        failures.add(`${name}: ${after === null ? "a KaTeX error" : "drawn otherwise"}`);
        return;
      }
      counts.compared++;
      for (const exception of exceptions) counts[exception]++;
      if (exceptions.length > 1) counts.combined++;
      explained.set(key, exceptions);
    };
    for (const { source } of [...mathCanonicalData.canonical, ...mathPropertyRows]) {
      for (const cell of [false, true]) {
        const canonical = JSON.stringify(canonicalInlineSource(source, cell));
        explain(
          source,
          cell,
          `${JSON.stringify(source)}${cell ? " in a cell" : ""} as ${canonical}`
        );
      }
    }
    // KaTeX warns of each code point it holds no metrics for, tens of thousands in a large row.
    const warn = spyOn(console, "warn").mockImplementation(() => {});
    let outOfCellSplits = 0;
    try {
      for (const [index, { source, cell }] of mathLargeCanonicalRows.entries()) {
        if (!oneClosedVerbOfDistinctCodePoints(source)) continue;
        explain(source, cell, `large row ${index}${cell ? " in a cell" : ""}`);
        expect([index, cell, explained.get(JSON.stringify([source, cell]))]).toEqual([
          index,
          cell,
          ["splits"],
        ]);
        if (!cell) outOfCellSplits++;
      }
    } finally {
      warn.mockRestore();
    }
    expect([...failures]).toEqual([]);
    for (const [source, exception] of namedExceptions) {
      for (const cell of [false, true]) {
        expect([source, cell, explained.get(JSON.stringify([source, cell]))]).toEqual([
          source,
          cell,
          [exception],
        ]);
      }
    }
    expect(counts.compared).toBeGreaterThan(0);
    expect(counts.verbDollars).toBeGreaterThan(0);
    expect(counts.splits).toBeGreaterThan(0);
    expect(counts.combined).toBeGreaterThan(0);
    expect(outOfCellSplits).toBeGreaterThan(0);
    console.info(
      `KaTeX canonical exceptions by rule: ${JSON.stringify(counts)}, of which large rows split out of a cell: ${outOfCellSplits}`
    );
  });
});

test("KaTeX rejects both contextual spellings of every rewritten incomplete group", async () => {
  const sources = (tree: DocumentJSON): string[] =>
    tree.type === "math_inline"
      ? [(tree.content ?? []).map((child) => child.text ?? "").join("")]
      : (tree.content ?? []).flatMap(sources);
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    let changed = 0;
    for (const row of mathCanonicalData.boundaries) {
      const before = sources(row.tree);
      const after = sources(row.canonical);
      for (const [index, source] of before.entries()) {
        if (source === after[index]) continue;
        expect(after[index].replaceAll("\\text {", "\\text{")).toBe(source);
        expect(drawn(target, source)).toBeNull();
        expect(drawn(target, after[index])).toBeNull();
        changed++;
      }
    }
    expect(changed).toBeGreaterThan(0);
  });
});
