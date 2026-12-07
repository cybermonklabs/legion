import { expect, test } from "bun:test";
import { canonicalInlineSource } from "../src/math";
import { renderFormula } from "../src/math-katex";
import { withDomWindow } from "./dom-window";

/**
 * A `\verb` whose closing delimiter is a backslash, with a formula right after it, in a `\text`
 * group that Pandoc's brace count does not hold whole, because the verb's content holds a brace
 * or a `%`. KaTeX 0.16.47 reads that backslash as the verb's delimiter, so the `$` after it opens
 * a formula, and it draws each source below. The canonical inline source must read the delimiter
 * as the verb's too, never as an escape of that `$`, and KaTeX must draw what it writes
 * (`packages/envoy/internal/dispatch/pmdoc/math.go`, `CanonicalInlineSource`; LINUX-2768's plan,
 * "A source the dollars cannot hold": "KaTeX draws each canonical form as it draws the source").
 */
const sources = [
  "\\text{\\verb\\a}a\\$y$}",
  "\\text{ \\verb\\a{\\$y$}",
  "\\text{a\\verb\\%{\\$y$}",
  "\\text{$x$\\verb\\}{{\\$y$}",
  "\\text{\\text{b}\\verb\\{a{\\$y$}",
  "\\text{\\verb\\a}}{\\$y$}",
];

/** The text KaTeX shows for `source`, as the editor draws an inline formula, or null where it refuses. */
function shown(target: HTMLElement, source: string): string | null {
  try {
    renderFormula(source, target, false);
  } catch {
    return null;
  }
  for (const annotation of Array.from(target.querySelectorAll("annotation"))) annotation.remove();
  return target.querySelector(".katex-html")?.textContent ?? null;
}

test("a formula after a verb's closing backslash keeps drawing in its canonical source", async () => {
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const failures: string[] = [];
    for (const source of sources) {
      const before = shown(target, source);
      expect(before).not.toBeNull();
      for (const cell of [false, true]) {
        const canonical = canonicalInlineSource(source, cell);
        const after = shown(target, canonical);
        if (after !== before) {
          failures.push(
            `${JSON.stringify(source)}${cell ? " in a cell" : ""} as ${JSON.stringify(canonical)}: ${after === null ? "a KaTeX error" : `shows ${JSON.stringify(after)}, not ${JSON.stringify(before)}`}`
          );
        }
      }
    }
    expect(failures).toEqual([]);
  });
});
