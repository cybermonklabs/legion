import { expect, spyOn, test } from "bun:test";
import type { DocumentJSON } from "../src/document-json";
import { canonicalInlineSource, readsBackAsItself } from "../src/math";
import { withDomWindow } from "./dom-window";
import { type DrawingException, drawingException, drawn } from "./math-canonical-drawing";
import { mathCanonicalData, mathLargeCanonicalRows, mathPropertyRows } from "./math-testdata";

// Sources that must still draw otherwise, in a cell and out of one, each with the exceptions
// whose rules alone explain it: each of the first three; commentSpaces in each named text-mode
// argument beside `\text`'s; commentControlWords in `\fbox`; the first and third together; and
// the fifth, alone and beside a comment and a verb whose canonical spellings draw alike.
const namedExceptions: [string, DrawingException[]][] = [
  ["\\text{a %c\n b}", ["commentSpaces"]],
  ["\\text{\\LaTeX%c\n b}", ["commentControlWords"]],
  ["\\verb|$|", ["verbDollars"]],
  ["\\fbox{a %c\n b}", ["commentSpaces"]],
  ["\\colorbox{red}{a %c\n b}", ["commentSpaces"]],
  ["\\fcolorbox{red}{blue}{a %c\n b}", ["commentSpaces"]],
  ["\\raisebox{1pt}{a %c\n b}", ["commentSpaces"]],
  ["\\underbar{a %c\n b}", ["commentSpaces"]],
  ["\\fbox{\\LaTeX%c\n b}", ["commentControlWords"]],
  [
    // biome-ignore lint/suspicious/noTemplateCurlyInString: `\verb{${` is a verb whose delimiter is `{`, not a template.
    "%c\nb\\text{\\\\verb*\n%}\\/%\n \\verb{${\\\\}\\verb*\r:/\r\\verb b ",
    ["commentSpaces", "verbDollars"],
  ],
  ["\\text{a\\\n\nb}", ["controlSpaceLines"]],
  ["\\text{\\\n\n\\$%c\nb\\verb=/;}=}|a\\\\", ["controlSpaceLines"]],
];

// Wrong canonical forms the classifier must refuse, as (source, wrong canonical form, why it is
// wrong), grouped by the exception that explains the source's right canonical form. Each wrong
// form draws, and draws otherwise than its source beside a difference that exception explains, so
// only the exception's rule refuses it.
// biome-ignore format: each row stays on one line, so the table reads row by row.
const wrongForms: [string, string, string][] = [
  // `\text{a %c\n b}` is `\text{a  b}`: commentSpaces.
  ["\\text{a %c\n b}", "\\text{a  c}", "a letter after the comment changed"],
  ["\\text{a %c\n b}", "\\text{a  }", "the letter after the comment dropped"],
  ["\\text{a %c\n b}", "\\text{ab}", "the space TeX draws dropped"],
  ["\\fbox{a %c\n b}", "\\fbox{a  c}", "a letter after the comment changed in a box"],
  ["\\colorbox{red}{a %c\n b}", "\\colorbox{blue}{a  b}", "the colour argument changed"],
  ["\\fcolorbox{red}{blue}{a %c\n b}", "\\fcolorbox{red}{blue}{ab}", "the space TeX draws dropped"],
  ["\\raisebox{1pt}{a %c\n b}", "\\raisebox{2pt}{a  b}", "the size argument changed"],
  ["\\underbar{a %c\n b}", "\\underbar{a  }", "the letter after the comment dropped"],
  ["\\text{a %c\n b\\verb|$|}", "\\text{a  b\\verb|\\$|}", "a backslash in a verb a held group holds"],
  ["\\text{a %c\n b}\\texttt{ab}\\verb|cd|", "\\text{a  b}\\texttt{a}\\verb|b|\\verb|cd|", "a split outside a verb"],
  // `\text{\LaTeX%c\n b}` is `\text{\LaTeX b}`: commentControlWords.
  ["\\text{\\LaTeX%c\n b}", "\\text{\\LaTeX c}", "a letter after the comment changed"],
  ["\\text{\\LaTeX%c\n b}", "\\text{\\LaTeX}", "the letter after the comment dropped"],
  ["\\text{\\LaTeX%c\n b}", "\\text{\\TeX b}", "the control word before the comment changed"],
  ["\\fbox{\\LaTeX%c\n b}", "\\fbox{\\LaTeX c}", "a letter after the comment changed in a box"],
  ["\\text{\\LaTeX%c\n b\\verb|$|}", "\\text{\\LaTeX b\\verb|\\$|}", "a backslash in a verb a held group holds"],
  ["\\text{\\LaTeX%c\n b}\\texttt{ab}\\verb|cd|", "\\text{\\LaTeX b}\\texttt{a}\\verb|b|\\verb|cd|", "a split outside a verb"],
  // `\verb|$|` is `\verb|\$|`: verbDollars.
  ["\\verb|$|a", "\\verb|\\$|b", "a letter after the verb changed"],
  ["\\verb|a$|", "\\verb|\\$|", "the verb's letter dropped"],
  ["\\verb|a$|", "\\verb|\\a\\$|", "a backslash before the verb's letter"],
  ["\\text{if $x$}\\verb|$|", "\\text{if \\$x\\$}\\verb|\\$|", "dollars outside a verb in a held group escaped"],
  ["\\text{\\verb|$|}\\verb|$|", "\\text{\\verb|\\$|}\\verb|\\$|", "a backslash in a verb a held group holds"],
  ["\\text{\\verb\r}\\text{$a$}$\r$y$}", "\\text{\\verb|}\\text{\\$a\\$}\\$|\\(y\\)}", "a backslash in a verb a held group in the verb holds"],
  ["\\verb|$\\text{\\text{$x$}a}|", "\\verb|\\$\\text{\\text{\\$x\\$}a}|", "a backslash in a verb a nested held group in the verb holds"],
  ["\\text{\\verb*}$\\text{$x$}}", "\\text{\\verb*|\\$\\text{\\$x\\$|}", "a backslash in a verb a held group the new delimiter moves holds"],
  ["\\texttt{ab}\\verb|$|", "\\texttt{a}\\verb|b|\\verb|\\$|", "a split outside a verb"],
  // `\verb!a\|b!` is `\verb!a\!\verb!|b!` in a cell: splits.
  ["\\verb!a\\|b!x", "\\verb!a\\!\\verb!|b!y", "a letter after the verb changed"],
  ["x\\verb!a\\|b!", "\\verb!a\\!\\verb!|b!", "the letter before the verb dropped"],
  ["\\verb!a\\|b!", "\\verb!\\a\\!\\verb!|b!", "a backslash before the verb's letter"],
  ["\\verb!a\\|b!", "\\verb!a\\!\\verb!|!", "a split that loses the verb's last letter"],
  ["\\verb!a\\|b!", "\\verb!|b!\\verb!a\\!", "a split that reorders the verb's parts"],
  ["\\verb|ab|\\verb|cd|", "\\verb|a|\\verb|bc|\\verb|d|", "a split that merges two verbs"],
  ["\\text{\\verb|$|}\\verb!a\\|b!", "\\text{\\verb|\\$|}\\verb!a\\!\\verb!|b!", "a backslash in a verb a held group holds"],
  ["\\texttt{ab}\\verb|cd|", "\\texttt{a}\\verb|b|\\verb|cd|", "a split outside a verb"],
  ["\\verb|ab|\\texttt{cd}", "\\verb|ab|\\verb|c|\\texttt{d}", "a split outside a verb"],
  ["\\fbox{\\texttt{ab}\\verb|cd|}", "\\fbox{\\texttt{a}\\verb|b|\\verb|cd|}", "a split outside a verb in a box"],
  // `\text{a\` with two line endings before `b}` is `\text{a\ b}`: controlSpaceLines.
  ["\\text{a\\\n\nb}", "\\text{a\\ c}", "a letter after the control space changed"],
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

// Compare shared rows other than the open dollar-macro cases, property sources and named sources
// inside and outside a cell, and each large row that one closed verb holding each code point once
// makes, after a space where only the editor makes it, which splits out of a cell too. Every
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
      controlSpaceLines: 0,
      combined: 0,
    };
    // The exceptions that explain each source's canonical drawing in a cell or out of one: none
    // where it draws as the source, and no entry where the source draws nothing, is its own
    // canonical form, or draws otherwise than any exception explains. `name` names a failure.
    const explained = new Map<string, DrawingException[]>();
    const drawings = new Map<string, string | null>();
    // KaTeX expands these typed macros before it reads the dollar the canonical form rewrites, so
    // the rewrite can change what such a formula draws, a KaTeX error among them. Their drawing is
    // an open case this comparison leaves out.
    const dollarMacros = new Set(mathCanonicalData.dollar_macros.map(({ source }) => source));
    const explain = (source: string, cell: boolean, name: string) => {
      if (dollarMacros.has(source)) return;
      const key = JSON.stringify([source, cell]);
      if (!drawings.has(source)) drawings.set(source, draw(source));
      const before = drawings.get(source) ?? null;
      const canonical = canonicalInlineSource(source, cell);
      if (explained.has(key) || before === null || canonical === source) return;
      const after = draw(canonical);
      const exceptions =
        after === before ? [] : drawingException(source, canonical, { cell }, before, after, draw);
      if (exceptions === null) {
        failures.add(`${name}: ${after === null ? "a KaTeX error" : "drawn otherwise"}`);
        return;
      }
      counts.compared++;
      for (const exception of exceptions) counts[exception]++;
      if (exceptions.length > 1) counts.combined++;
      explained.set(key, exceptions);
    };
    const sources = [
      ...[...mathCanonicalData.canonical, ...mathPropertyRows].map(({ source }) => source),
      ...namedExceptions.map(([source]) => source),
    ];
    for (const source of sources) {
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
      for (const [index, { source, cell, canonical }] of mathLargeCanonicalRows.entries()) {
        // A row whose dollar spelling reads back keeps its bytes, so it has no drawing to compare.
        if (canonical === source || !oneClosedVerbOfDistinctCodePoints(source.trimStart()))
          continue;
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
    for (const [source, exceptions] of namedExceptions) {
      for (const cell of [false, true]) {
        expect([source, cell, explained.get(JSON.stringify([source, cell]))]).toEqual([
          source,
          cell,
          exceptions,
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

// A row whose dollar spelling reads back keeps its bytes, so the same source after a space, which
// only the editor makes, holds the pair's rewrite to its drawing.
test("a dollar pair across a Markdown-held text group keeps its KaTeX math body", async () => {
  const rows = [
    " \\text{ $\\verb*%}|ab}\\$\\verb|;}%;$|}",
    "\\def\\a{} \\text{ $\\verb*%}|ab}\\$\\verb|;}%;$|}",
    "\\text{$\\verb|}|$}",
    "\\text{$\\verb*%}%$}",
    "\\text{$x{\\verb|}|a}y$}",
    "\\fbox{$\\verb|\\text{|x$}",
    "\\text{\\char`$\\verb|}|$x$}",
    "\\text{\\char`$\\verb|}|\\char`$}",
    "\\text{\\char`\\char`$\\verb|}|$}",
    "\\text{\\char`\\alpha`$\\verb|}|$}",
    "\\text{$\\verb|}|\\verb|\\text{|x$}",
    " \\text{$\\verb|}|\\verb|\\text{|x$}",
    "\\text{$\\\\{}$}",
    "\\char`$x\\char`$",
  ];
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    for (const source of rows) {
      const before = drawn(target, source);
      expect(before).not.toBeNull();
      for (const cell of [false, true]) {
        if (readsBackAsItself(source, cell)) {
          expect([source, cell, canonicalInlineSource(source, cell)]).toEqual([
            source,
            cell,
            source,
          ]);
        }
      }
      const forms = new Set([false, true].map((cell) => canonicalInlineSource(source, cell)));
      for (const canonical of forms) {
        expect(drawn(target, canonical)).toBe(before);
      }
    }
  });
});

// The token a `\char` takes after its backtick is data (KaTeX's src/macros.ts): an escaped pipe
// there in a cell, and whitespace or a control space there that ends the source. Each canonical
// form keeps that character, so it draws exactly as its source and is its own canonical form. The
// last two rows are controls: a control space after the character is a command, and the whitespace
// after a control word `\char` takes is no part of the character. The forms these sources took
// before draw another character, or nothing.
test("KaTeX draws the character a char takes alike where a cell or the end trim respells its token", async () => {
  const rows: [string, boolean, string][] = [
    ["\\char`\\|", true, "\\char`|"],
    ["\\char`\\|\\|b", true, "\\char`|\\Vert b"],
    ["\\char` ", false, "\\char32"],
    ["\\char`\\ ", false, "\\char32"],
    ["\\char`\t", false, "\\char32"],
    ["\\char`\n", false, "\\char32"],
    ["\\char`\\\n", false, "\\char32"],
    ["\\char` ", true, "\\char32"],
    ["\\char`\\ ", true, "\\char32"],
    ["\\char` \\ ", false, "\\char` \\space"],
    ["\\char`\\alpha ", false, "\\char`\\alpha"],
  ];
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (source: string) => drawn(target, source);
    for (const [source, cell, canonical] of rows) {
      const forms = [canonicalInlineSource(source, cell), canonicalInlineSource(canonical, cell)];
      expect([source, cell, ...forms]).toEqual([source, cell, canonical, canonical]);
      const before = draw(source);
      expect([source, before === null]).toEqual([source, false]);
      expect([source, cell, draw(canonical)]).toEqual([source, cell, before]);
    }
    // The character is a bar in the first rows and a space, number 32, in the next.
    expect(draw("\\char`\\|")).toBe(draw("\\char124"));
    expect(draw("\\char` ")).toBe(draw("\\char32"));
    const vert = draw("\\char`\\Vert");
    expect([vert === null, vert === draw("\\char`\\|")]).toEqual([false, false]);
    const space = draw("\\char`\\space");
    expect([space === null, space === draw("\\char`\\ ")]).toEqual([false, false]);
    expect(draw("\\char`")).toBeNull();
  });
});

// A verb a `\char` takes, or the control word `\verb` whose delimiter closes nothing on its line,
// gives the character `v` (KaTeX's src/macros.ts), and the canonical form writes that token `v`:
// Go's shared rows hold each source's canonical form in a cell and out of one, which this engine
// gives too, which is its own, and which draws exactly as the source draws. The forms these
// sources took before, a new delimiter or a cell's split of the taken verb, draw otherwise or not
// at all.
test("KaTeX draws a verb a char takes alike once its canonical form writes it v", async () => {
  const sources = [
    "\\char`\\verb!a\\|b!",
    "\\$\\char`\\verb{\r\\alpha\\char`\\alpha}|\\$",
    "\\char`\\text{%c\nb\\char`\\verb}",
    "a\n{\\LaTeX\\verb|;|\\alpha\\char`\\verb}",
    "\n\\char`\\verb{\\ \n}",
    "%c\nb\\char`\\verb{\\char`\\text}%c\nb\\verb¡a{\\¡",
    "{x}\\text{\\char`\\verb*V:;;}\\}%c\nb",
    "\\text{$x$}\\text{\\char`\\verb*+b}ab!\\|+{}}",
    "a\\char`\\verb*\ra|",
    "\\char`\\verb*|a b|x ",
    " {\\char`\\verb x}",
    "\\char`\\char`\\verb|a|",
  ];
  const rows = mathCanonicalData.canonical.filter(({ source }) => sources.includes(source));
  expect(rows.map(({ source, cell }) => [source, cell])).toEqual(
    sources.flatMap((source) => [
      [source, false],
      [source, true],
    ])
  );
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (source: string) => drawn(target, source);
    for (const { source, cell, canonical } of rows) {
      const forms = [canonicalInlineSource(source, cell), canonicalInlineSource(canonical, cell)];
      expect([source, cell, ...forms]).toEqual([source, cell, canonical, canonical]);
      const before = draw(source);
      expect([source, before === null]).toEqual([source, false]);
      expect([source, cell, draw(canonical)]).toEqual([source, cell, before]);
    }
    const earlierForms: [string, string][] = [
      ["\\char`\\verb!a\\|b!", "\\char`\\verb!a\\!\\verb!|b!"],
      [
        "\\$\\char`\\verb{\r\\alpha\\char`\\alpha}|\\$",
        "\\$\\char`\\verb! \\alpha\\char`\\alpha}|\\$",
      ],
      ["{x}\\text{\\char`\\verb*V:;;}\\}%c\nb", "{x}\\text{\\char`\\verb*|:;;}\\}b"],
    ];
    for (const [source, earlier] of earlierForms) {
      expect([source, draw(earlier) === draw(source)]).toEqual([source, false]);
    }
  });
});

// Cell sources a seeded generator found, each holding a verb a `\char` takes, which the canonical
// form writes `v`, beside a verb the cell splits at an escaped pipe, or whose dollar it writes
// `\$`. Go's shared rows hold each cell form, which this engine gives too and which is its own. It
// draws as the source but for the split exception, and for three the verb-dollar exception too:
// the taken verb draws as the character `v` in both forms and is no verb either exception reads.
// The same form with another letter for the taken verb, or with a glyph more, is refused, and so
// is a cell split of the taken verb itself, which the canonical form no longer writes.
test("a cell split beside a verb a char takes is explained by its exceptions alone", async () => {
  const rows: [string, DrawingException[]][] = [
    ["\\char`\\text{\\char`\\verb$|  \\$\\\\verb }!\\| \\verb*{+/\\|+\\char` {\\LaTeX", ["splits"]],
    [
      "\\char`\\verb$\\verb{+%|b:${|a}\\char`\\verb{}\\$%c\nb\\verb¡\\|$b¡",
      ["verbDollars", "splits"],
    ],
    [
      "\\char`\\verb$\\char`\\text{\\char`\\char`}\\char`\\text$\\verb*\t\\|:;\t \\verb*V\\|V\\verb*!b:!\n",
      ["splits"],
    ],
    ["\r\\alpha\n\\char`\\verb{a\\char` {%c\nb\\verb}+a}\\verb\t+\\|\\|}\t\n", ["splits"]],
    ["\\verb\r\\|${\r\\char`\\verb}}\n", ["verbDollars", "splits"]],
    [
      "\\verb$a|$|\\char`\\verb{$\\verb*+{:+\\verb¡;b}:\\|\\|¡\\verb*¡a;¡a\\verb*|}ba/=|",
      ["splits"],
    ],
    ["\\verb*$\\||;%{a$%c\nb\\char`\\verb$}\\char`\\text$\\LaTeX\\$", ["splits"]],
    ["\\char`\\verb{{\\\\\\verb*%!=}%\\alpha\\verb\r!b\\|\r", ["splits"]],
    ["\\char`\\verb{\\char`\\verb{\\verb!/=;\\|;!\\verb*\t!$}\\=;\t|", ["verbDollars", "splits"]],
    ["a\\verb/\\|/\\verb*V+%}a%V\n%c\nb\\char`\\verb$\\char`\\verb$\\LaTeX%c\nb%c\nb ", ["splits"]],
    ["\\char`\\verb{\\verb=/=\\text{%c\nb\\verb*;\\||\\%/;", ["splits"]],
  ];
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (source: string) => drawn(target, source);
    const inCell = { cell: true };
    for (const [source, exceptions] of rows) {
      const row = mathCanonicalData.canonical.find((item) => item.cell && item.source === source);
      expect([source, row === undefined]).toEqual([source, false]);
      const canonical = row?.canonical ?? "";
      const forms = [canonicalInlineSource(source, true), canonicalInlineSource(canonical, true)];
      expect([source, ...forms]).toEqual([source, canonical, canonical]);
      const before = draw(source);
      const after = draw(canonical);
      expect([source, before === null, after === null, before === after]).toEqual([
        source,
        false,
        false,
        false,
      ]);
      const explained = drawingException(source, canonical, inCell, before, after, draw);
      expect([source, explained]).toEqual([source, exceptions]);
      for (const wrong of [canonical.replace("\\char`v", "\\char`w"), `${canonical}z`]) {
        const drawing = draw(wrong);
        // A wrong form KaTeX refuses to draw is never asked about.
        if (drawing === null) continue;
        const wrongExplained = drawingException(source, wrong, inCell, before, drawing, draw);
        expect([source, wrong, wrongExplained]).toEqual([source, wrong, null]);
      }
    }
    const source = "\\char`\\verb!a\\|b!";
    const split = "\\char`\\verb!a\\!\\verb!|b!";
    const before = draw(source);
    const after = draw(split);
    expect([before === null, after === null, before === after]).toEqual([false, false, false]);
    expect(drawingException(source, split, inCell, before, after, draw)).toBeNull();
  });
});

test("the classifier refuses each wrong canonical form beside the difference an exception explains", async () => {
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (source: string) => drawn(target, source);
    const failures: string[] = [];
    for (const [source, wrong, why] of wrongForms) {
      const name = `${JSON.stringify(source)} as ${JSON.stringify(wrong)} (${why})`;
      const before = draw(source);
      const after = draw(wrong);
      if (before === null || after === null) failures.push(`${name}: a KaTeX error`);
      else if (after === before) failures.push(`${name}: drawn as the source`);
      else {
        const exceptions = drawingException(source, wrong, { cell: true }, before, after, draw);
        if (exceptions !== null) failures.push(`${name}: accepted as ${exceptions.join(", ")}`);
      }
    }
    expect(failures).toEqual([]);
  });
});

// A new verb delimiter can expose a brace that closes the written form's held group before a
// dollar. That dollar gains a backslash under the verb-dollar exception, unlike a dollar that
// remains inside a held group. The source's leading space keeps its dollar spelling from opening
// a formula, so only the editor makes it, and its canonical form is rewritten.
test("the classifier uses the written form's held groups when a new verb delimiter moves a boundary", async () => {
  const source = " \\text{\\text{b}\\verb\\}$b;b+=\\b}";
  const written = "\\text{\\text{b}\\verb|}\\$b;b+=|b}";
  expect(readsBackAsItself(source, false)).toBe(false);
  expect(canonicalInlineSource(source)).toBe(written);
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (text: string) => drawn(target, text);
    const before = draw(source);
    const after = draw(written);
    expect([before === null, after === null, after === before]).toEqual([false, false, false]);
    expect(drawingException(source, written, { cell: false }, before, after, draw)).toEqual([
      "verbDollars",
    ]);
  });
});

test("contextual openers either remain KaTeX errors or use the drawing classifier's verb split", async () => {
  const sources = (tree: DocumentJSON): string[] =>
    tree.type === "math_inline"
      ? [(tree.content ?? []).map((child) => child.text ?? "").join("")]
      : (tree.content ?? []).flatMap(sources);
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    let changed = 0;
    let splits = 0;
    for (const row of mathCanonicalData.boundaries) {
      // Argument splits have their separate no-error contract below, not exact-drawing parity.
      if (row.name.endsWith(" argument before adjacent raw HTML")) continue;
      const before = sources(row.tree);
      const after = sources(row.canonical);
      for (const [index, source] of before.entries()) {
        if (source === after[index]) continue;
        if (after[index].replaceAll("\\text {", "\\text{") === source) {
          expect(drawn(target, source)).toBeNull();
          expect(drawn(target, after[index])).toBeNull();
        } else {
          const draw = (value: string) => drawn(target, value);
          const original = draw(source);
          const written = draw(after[index]);
          expect([row.name, original === null, written === null]).toEqual([row.name, false, false]);
          expect(
            drawingException(source, after[index], { cell: false }, original, written, draw)
          ).toEqual(["splits"]);
          splits++;
        }
        changed++;
      }
    }
    expect(changed).toBeGreaterThan(0);
    expect(splits).toBeGreaterThan(0);
  });
});

// Reinstating the old space inside the valid verb changes a visible character, not merely a
// verb wrapper. Keep this negative control separate from parser and byte-round-trip assertions.
test("the drawing classifier refuses the old spaced-verb boundary fallback", async () => {
  const row = mathCanonicalData.boundaries.find(
    ({ name }) => name === "verb before adjacent raw HTML"
  );
  expect(row).toBeDefined();
  if (row === undefined) throw new Error("the shared adjacent-HTML verb row is missing");
  const source = row.tree.content?.[0].content?.[0].content?.[0].text ?? "";
  const split = row.canonical.content?.[0].content?.[0].content?.[0].text ?? "";
  expect(source).toBe("\\verb|\\text{a|");
  expect(split).toBe("\\verb|\\text|\\verb|{a|");
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (value: string) => drawn(target, value);
    const before = draw(source);
    const after = draw(split);
    expect([before === null, after === null]).toEqual([false, false]);
    expect(drawingException(source, split, { cell: false }, before, after, draw)).toEqual([
      "splits",
    ]);
    const spaced = "\\verb|\\text {a|";
    const wrong = draw(spaced);
    expect(wrong).not.toBeNull();
    expect(wrong).not.toBe(before);
    expect(drawingException(source, spaced, { cell: false }, before, wrong, draw)).toBeNull();
    expect(drawingException(source, split, { cell: false }, before, null, draw)).toBeNull();
  });
});

test("contextual argument splits stay one drawable argument, including operator limits", async () => {
  const rows = [
    ["operator", "\\mathop\\verb|\\text{a|\\limits", "\\mathop{\\verb|\\text|\\verb|{a|}\\limits"],
    ["superscript", "x^\\verb|\\text{a|", "x^{\\verb|\\text|\\verb|{a|}"],
    ["subscript", "x_\\verb|\\text{a|", "x_{\\verb|\\text|\\verb|{a|}"],
  ];
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    for (const [name, source, stored] of rows) {
      const row = mathCanonicalData.boundaries.find(
        (row) => row.name === `${name} argument before adjacent raw HTML`
      );
      expect(row).toBeDefined();
      if (row === undefined) throw new Error(`missing shared ${name} argument row`);
      expect(row.tree.content?.[0].content?.[0].content?.[0].text).toBe(source);
      expect(row.canonical.content?.[0].content?.[0].content?.[0].text).toBe(stored);
      expect([name, drawn(target, source) === null, drawn(target, stored) === null]).toEqual([
        name,
        false,
        false,
      ]);
      // No exact-drawing classifier here: one grouped argument may draw differently. The
      // shared full-tree suites check one formula, fixed storage and both writers' spelling.
    }
  });
});
