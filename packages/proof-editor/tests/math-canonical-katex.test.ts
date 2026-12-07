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

/**
 * `canonical` with the third exception taken back: no backslash before a dollar inside its verb
 * regions, the one a `$` left in a verb's content gains, whatever delimiter the verb now has.
 */
function withBareVerbDollars(canonical: string): string {
  return canonical.replace(
    /\\verb(\*?)([\s\S])(.*?)\2/gu,
    (verb, star: string, delimiter: string, content: string) =>
      star !== "" || !/[*A-Za-z]/.test(delimiter)
        ? `\\verb${star}${delimiter}${content.replaceAll("\\$", "$")}${delimiter}`
        : verb
  );
}

// The fourth exception: a verb whose backslash or White_Space delimiter ends the source,
// or whose closing backslash a backslash or, in a table cell, a `|` follows, is written with `{}`
// after it, which draws the same text with one more empty group: an empty `mord` in the HTML that
// KaTeX shows, and an empty `mrow` in the MathML, which can keep apart there two texts it would
// join, with the same words.
const emptyGroups = { html: '<span class="mord"></span>', mathml: "<mrow></mrow>" };

/** Whether `after` is `before` with one more empty group, and `canonical` one more `{}`. */
function oneMoreEmptyGroup(source: string, canonical: string, before: string, after: string) {
  if (canonical.split("{}").length !== source.split("{}").length + 1) return false;
  const parts = (drawing: string) => {
    const html = drawing.indexOf('<span class="katex-html"');
    return {
      html: drawing.slice(html).split(emptyGroups.html),
      mathml: drawing.slice(0, html).split(emptyGroups.mathml),
    };
  };
  const [kept, written] = [parts(before), parts(after)];
  const words = (pieces: string[]) => pieces.join("").replace(/<[^>]*>/g, "");
  return (
    written.html.length === kept.html.length + 1 &&
    written.mathml.length === kept.mathml.length + 1 &&
    written.html.join("") === kept.html.join("") &&
    words(written.mathml) === words(kept.mathml)
  );
}

// The fifth and last exception: in a table cell a verb whose content holds a backslash right
// before a `|` is split between the two, which draws the same MathML and the same text in one
// more `texttt` span per split.
const textttSeam = '</span></span><span class="mord text"><span class="mord texttt">';

/** Whether `after` is `before` with its text in one more `texttt` span per `\verb` `canonical` adds. */
function moreTextttSpans(source: string, canonical: string, before: string, after: string) {
  const splits = canonical.split("\\verb").length - source.split("\\verb").length;
  const mathml = (drawing: string) => drawing.slice(0, drawing.indexOf('<span class="katex-html"'));
  return (
    splits > 0 &&
    mathml(after) === mathml(before) &&
    after.split(textttSeam).length === before.split(textttSeam).length + splits &&
    after.replaceAll(textttSeam, "") === before.replaceAll(textttSeam, "")
  );
}

// Compare every shared row and property source inside and outside a cell. Each named exception
// must still draw otherwise. Every other source that draws keeps its drawing, but for a dollar
// that a respelled verb's content holds (the third exception's rule), the `{}` after a verb and a
// verb split in a cell.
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
    let spelled = 0;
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
      const bare = withBareVerbDollars(canonical);
      const undone = exceptions.includes(source) || bare === canonical ? after : draw(bare);
      if (undone !== after && undone === before) {
        verbDollars++;
      } else if (undone !== null && oneMoreEmptyGroup(source, canonical, before, undone)) {
        spelled++;
      } else if (undone !== null && moreTextttSpans(source, canonical, before, undone)) {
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
    expect(spelled).toBeGreaterThan(0);
    expect(verbDollars).toBeGreaterThan(0);
    expect(split).toBeGreaterThan(0);
    console.info(
      `KaTeX canonical exceptions (${exceptions.length + 2}): ${exceptions.map((source) => JSON.stringify(source)).join(", ")} and ${verbDollars} rows of its rule, the {} after a verb (${spelled} rows), and a verb split in a cell (${split} rows)`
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
