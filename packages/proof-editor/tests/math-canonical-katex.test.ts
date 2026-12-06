import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { canonicalInlineSource } from "../src/math";
import { renderFormula } from "../src/math-katex";
import { withDomWindow } from "./dom-window";

// The sources Go's property test draws (pmdoc's mathPropertySources), and the rows of its
// TestMathCanonicalInlineSource, which Go writes to these files and holds them to.
const sources = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/testdata/math-property-sources.json",
      import.meta.url
    ),
    "utf8"
  )
) as string[];
const shared = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/testdata/math-canonical-source.json",
      import.meta.url
    ),
    "utf8"
  )
) as { canonical: { source: string; cell: boolean; canonical: string }[] };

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

// The one source whose canonical form draws otherwise: in a text group, a space on both sides of a
// comment's line ending is one space in the canonical form, where KaTeX draws two and TeX one.
const exception = "\\text{a %c\n b}";

// KaTeX draws each canonical form as it draws the source, or draws a formula where the source was
// an error: over every row of pmdoc's TestMathCanonicalInlineSource and every property source, in
// a table cell and outside one, but for the exception above, which a row holds and which must
// still draw otherwise. A cell row's source and canonical form are both formula sources, what a
// cell's reader gives once it has taken one backslash off each `|` the writer escaped.
test("KaTeX draws each canonical inline source as it draws the source, where the source draws", async () => {
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (source: string) => drawn(target, source);
    // The measured readings the rule rests on: a pair of dollars inside `\text{…}` draws as `\(`
    // and `\)` do, a `%` comment ends with its line ending, one with no line ending after it is an
    // error under `strict: "error"`, and `\space` draws as a control space does.
    expect(draw("\\text{if $x>0$}")).not.toBeNull();
    expect(draw("\\text{if $x>0$}")).toBe(draw("\\text{if \\(x>0\\)}"));
    expect(draw("a % note\nb")).not.toBeNull();
    expect(draw("a % note\nb")).toBe(draw("ab"));
    expect(draw("\\text{a%c\nb}")).toBe(draw("\\text{ab}"));
    expect(draw("a % note b")).toBeNull();
    expect(draw("x\\ ")).not.toBeNull();
    expect(draw("x\\ ")).toBe(draw("x\\space"));
    const failures: string[] = [];
    const cases: [string, boolean][] = [
      ...shared.canonical.map(({ source, cell }): [string, boolean] => [source, cell]),
      ...sources.flatMap((source): [string, boolean][] => [
        [source, false],
        [source, true],
      ]),
    ];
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
        failures.push(
          `${JSON.stringify(source)}${cell ? " in a cell" : ""} as ${JSON.stringify(canonical)}: ${after === null ? "a KaTeX error" : "drawn otherwise"}`
        );
    }
    expect(failures).toEqual([
      `${JSON.stringify(exception)} as ${JSON.stringify("\\text{a  b}")}: drawn otherwise`,
    ]);
    expect(compared).toBeGreaterThan(0);
  });
});
