import { expect, test } from "bun:test";
import type { DocumentJSON } from "../src/document-json";
import { canonicalInlineSource } from "../src/math";
import { renderFormula } from "../src/math-katex";
import { withDomWindow } from "./dom-window";
import { mathCanonicalData, mathPropertyRows } from "./math-testdata";

/**
 * What KaTeX draws of `source` as the editor draws an inline formula (`renderFormula`, with its
 * options), or null where KaTeX refuses it. MathML's annotation, which spells the source itself,
 * is left out.
 */
function drawn(target: HTMLElement, source: string): string | null {
  try {
    renderFormula(source, target, false);
  } catch {
    return null;
  }
  for (const annotation of Array.from(target.querySelectorAll("annotation"))) annotation.remove();
  return target.innerHTML;
}

const exceptions = [
  // A space on both sides of a comment's line ending draws twice in KaTeX, once in TeX.
  "\\text{a %c\n b}",
  // A control word before a comment and leading whitespace draws a space in KaTeX, none in TeX.
  "\\text{\\LaTeX%c\n b}",
  // A dollar inside a verb region gains a visible backslash so Markdown can hold it.
  "\\verb|$|",
];

// Compare every shared row and property source inside and outside a cell. Each named exception
// must still draw otherwise, and every other source that draws must keep its drawing.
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
    const drawings = new Map<string, string | null>();
    let compared = 0;
    for (const [source, cell] of cases) {
      if (!drawings.has(source)) drawings.set(source, draw(source));
      const before = drawings.get(source);
      const canonical = canonicalInlineSource(source, cell);
      if (before === null || canonical === source) continue;
      compared++;
      const after = draw(canonical);
      if (after !== before)
        failures.add(
          `${JSON.stringify(source)}${cell ? " in a cell" : ""} as ${JSON.stringify(canonical)}: ${after === null ? "a KaTeX error" : "drawn otherwise"}`
        );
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
    console.info(
      `KaTeX canonical exceptions (${exceptions.length}): ${exceptions.map((source) => JSON.stringify(source)).join(", ")}`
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
