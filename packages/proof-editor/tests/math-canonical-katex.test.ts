import { expect, test } from "bun:test";
import type { DocumentJSON } from "../src/document-json";
import { canonicalInlineSource } from "../src/math";
import { withDomWindow } from "./dom-window";
import { drawingException, drawn, drawingExceptions as exceptions } from "./math-canonical-drawing";
import { mathCanonicalData, mathLargeCanonicalRows, mathPropertyRows } from "./math-testdata";

// Compare every shared row and property source inside and outside a cell. Each named exception
// must still draw otherwise. Every other source that draws keeps its drawing, but for a dollar
// that a respelled verb's content holds (the third exception's rule), and a split verb.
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
    const cases = [...mathCanonicalData.canonical, ...mathPropertyRows].flatMap(
      ({ source }): [string, boolean][] => [
        [source, false],
        [source, true],
      ]
    );
    // The single-set probe exercises the split exception outside a cell too. Its repeated-set
    // counterpart has the same split seams and is held to exact bytes and read-back separately.
    cases.push(
      ...mathLargeCanonicalRows
        .slice(0, 2)
        .map(({ source, cell }): [string, boolean] => [source, cell])
    );
    const drawings = new Map<string, string | null>();
    let compared = 0;
    let verbDollars = 0;
    let split = 0;
    for (const [source, cell] of cases) {
      if (!drawings.has(source)) drawings.set(source, draw(source));
      const before = drawings.get(source) ?? null;
      const canonical = canonicalInlineSource(source, cell);
      if (before === null || canonical === source) continue;
      compared++;
      const after = draw(canonical);
      if (after === before) continue;
      const exception = drawingException(source, canonical, before, after, draw);
      if (exception === "verbDollars") {
        verbDollars++;
      } else if (exception === "split") {
        split++;
      } else {
        failures.add(
          `${JSON.stringify(source)}${cell ? " in a cell" : ""} as ${JSON.stringify(canonical)}: ${after === null ? "a KaTeX error" : "drawn otherwise"}`
        );
      }
    }
    expect([...failures].sort()).toEqual(
      exceptions
        .flatMap((source) =>
          [false, true].map(
            (cell) =>
              `${JSON.stringify(source)}${cell ? " in a cell" : ""} as ${JSON.stringify(canonicalInlineSource(source, cell))}: drawn otherwise`
          )
        )
        .sort()
    );
    expect(compared).toBeGreaterThan(0);
    expect(verbDollars).toBeGreaterThan(0);
    expect(split).toBeGreaterThan(0);
    console.info(
      `KaTeX canonical exceptions (${exceptions.length + 1}): ${exceptions.map((source) => JSON.stringify(source)).join(", ")} and ${verbDollars} rows of its rule, and a split verb (${split} rows)`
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
