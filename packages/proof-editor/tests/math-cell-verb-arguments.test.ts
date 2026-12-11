import { expect, test } from "bun:test";
import { canonicalInlineSource } from "../src/math";
import { withDomWindow } from "./dom-window";
import { type CellVerbArgumentWitness, drawingException, drawn } from "./math-canonical-drawing";
import { mathCanonicalData } from "./math-testdata";

// Go owns each source, both canonical forms and the scope of its drawing exception.
test("cell macro and accent argument splits may draw differently but both forms draw", async () => {
  expect(mathCanonicalData.cell_verb_arguments.length).toBe(8);
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (source: string) => drawn(target, source);
    for (const row of mathCanonicalData.cell_verb_arguments) {
      const { name, source, canonical, cell, accepted_scope } = row;
      const before = draw(source);
      const after = draw(canonical);
      expect([name, cell, before === null, after === null]).toEqual([name, cell, false, false]);
      if (accepted_scope === "cell-verb-argument") {
        expect(cell).toBe(true);
        expect([name, before === after]).toEqual([name, false]);
        expect(drawingException(source, canonical, { cell }, before, after, draw)).toEqual([
          "splits",
        ]);
      } else {
        expect([name, cell, after]).toEqual([name, false, before]);
      }
    }
  });
});

// KaTeX's `\char` macro pops the token after its backtick unexpanded (src/macros.ts) and reads the
// character after that token's backslash. In the declared row that token is the source's only
// verb, so the source draws as `\char`v`, with nothing of the verb's content: the macro takes the
// verb. The cell split leaves the macro the first piece, so the cell form draws the same `v` and
// then the second piece, and outside a cell the source keeps its bytes and its drawing.
test("the char macro takes the declared row's only verb as its character", async () => {
  const rows = mathCanonicalData.cell_verb_arguments.filter(({ name }) => name === "char macro");
  expect(rows.map(({ source, cell }) => [source, cell])).toEqual([
    ["\\char`\\verb!a\\|b!", false],
    ["\\char`\\verb!a\\|b!", true],
  ]);
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (source: string) => drawn(target, source);
    const letter = draw("\\char`v");
    expect(letter).not.toBeNull();
    for (const { source, canonical, cell } of rows) {
      expect([cell, draw(source)]).toEqual([cell, letter]);
      expect([cell, draw(canonical) === letter]).toEqual([cell, !cell]);
    }
    // The macro's character is the verb's `v`: the cell form draws that letter, then the second
    // piece as a verb of its own, and the verb alone draws its own content.
    expect(draw("\\char`\\verb!a\\!\\verb!|b!")).toBe(draw("\\char`v\\verb!|b!"));
    expect(draw("\\verb!a\\|b!")).not.toBe(letter);
  });
});

test("cell argument splits refuse added glyphs, rendering errors and the same split outside a cell", async () => {
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (source: string) => drawn(target, source);
    for (const { name, source, canonical, cell } of mathCanonicalData.cell_verb_arguments) {
      if (!cell) continue;
      const before = draw(source);
      const after = draw(canonical);
      expect([name, before === null, after === null, before === after]).toEqual([
        name,
        false,
        false,
        false,
      ]);
      const wrong = `${canonical}z`;
      const wrongDrawing = draw(wrong);
      expect([name, wrongDrawing === null, wrongDrawing === after]).toEqual([name, false, false]);
      expect(drawingException(source, wrong, { cell }, before, wrongDrawing, draw)).toBeNull();
      const error = `${canonical}\\notARegisteredFunction`;
      const errorDrawing = draw(error);
      expect([name, errorDrawing]).toEqual([name, null]);
      expect(drawingException(source, error, { cell }, before, errorDrawing, draw)).toBeNull();
      expect(drawingException(source, canonical, { cell: false }, before, after, draw)).toBeNull();
    }
  });
});

test("a non-argument cell split keeps strict visible text even beside a macro definition", async () => {
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (source: string) => drawn(target, source);
    for (const prefix of ["", "\\def\\a{}"]) {
      const source = `${prefix}\\verb!a\\|b!x`;
      const canonical = `${prefix}\\verb!a\\!\\verb!|b!x`;
      const before = draw(source);
      const after = draw(canonical);
      expect([before === null, after === null, before === after]).toEqual([false, false, false]);
      expect(drawingException(source, canonical, { cell: true }, before, after, draw)).toEqual([
        "splits",
      ]);
      const wrong = `${prefix}\\verb!a\\!\\verb!|b!y`;
      const wrongDrawing = draw(wrong);
      expect([wrongDrawing === null, wrongDrawing === after]).toEqual([false, false]);
      expect(
        drawingException(source, wrong, { cell: true }, before, wrongDrawing, draw)
      ).toBeNull();
    }
  });
});

test("an unknown macro split fails closed without a source-bound argument witness", async () => {
  // This test declares the argument independently: the local one-parameter macro discards it,
  // and its call stands directly before the source's only verb. The classifier expands nothing.
  const source = "\\def\\drop#1{}\\drop\\verb!a\\|b!x";
  const canonical = "\\def\\drop#1{}\\drop\\verb!a\\!\\verb!|b!x";
  const argumentWitness: CellVerbArgumentWitness = {
    source,
    verbIndexes: [0],
    reason: "the one-parameter empty drop macro immediately consumes the sole verb token",
  };
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (text: string) => drawn(target, text);
    const before = draw(source);
    const after = draw(canonical);
    expect([before === null, after === null, before === after]).toEqual([false, false, false]);
    expect(drawingException(source, canonical, { cell: true }, before, after, draw)).toBeNull();
    expect(
      drawingException(source, canonical, { cell: true, argumentWitness }, before, after, draw)
    ).toEqual(["splits"]);
    for (const context of [
      { cell: false, argumentWitness },
      { cell: true, argumentWitness: { ...argumentWitness, source: `${source}z` } },
      { cell: true, argumentWitness: { ...argumentWitness, verbIndexes: [1] } },
    ]) {
      expect(drawingException(source, canonical, context, before, after, draw)).toBeNull();
    }
    // Rejoining alone is insufficient: every cut must be the odd-backslash-pipe cut, and no
    // unrelated glyph or command may change, even a consumed verb's starred command.
    for (const wrong of [
      `${canonical}z`,
      "\\def\\drop#1{}\\drop\\verb!a!\\verb!\\|b!x",
      "\\def\\drop#1{}\\drop\\verb*!a\\!\\verb!|b!x",
      canonical.replace("#1{}", "#1{\\relax}"),
    ]) {
      const wrongDrawing = draw(wrong);
      expect(wrongDrawing).not.toBeNull();
      expect(
        drawingException(source, wrong, { cell: true, argumentWitness }, before, wrongDrawing, draw)
      ).toBeNull();
    }
  });
});

test("a rejected drawing is never rescued by whitespace or verb-dollar normalization", async () => {
  const rows = [
    ["\\text{a %c\n b}\\verb!$!", "\\text{a b}\\verb!\\$!"],
    ["\\text{a\\\n\nb}\\verb!$!", "\\text{a\\ b}\\verb!\\$!"],
  ];
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (source: string) => drawn(target, source);
    for (const [source, canonical] of rows) {
      const before = draw(source);
      const after = draw(canonical);
      expect([before === null, after === null, before === after]).toEqual([false, false, false]);
      expect(
        drawingException(source, canonical, { cell: true }, before, after, draw)
      ).not.toBeNull();
      // Exercise the classifier's null input directly: a renderer's rejection is authoritative,
      // even when rendering a normalized intermediate would succeed.
      expect(drawingException(source, canonical, { cell: true }, before, null, draw)).toBeNull();
      expect(drawingException(source, canonical, { cell: true }, null, after, draw)).toBeNull();
    }
  });
});

test("witnessed cell argument splits allow only the existing whitespace and control-space fold", async () => {
  const verbSource = "\\def\\drop#1{}\\drop\\verb!a\\|b!x";
  const verbCanonical = "\\def\\drop#1{}\\drop\\verb!a\\!\\verb!|b!x";
  const spellings = [
    ["\r\n\\text{p\r\n q}\\LaTeX\r\n ", "\\text{p q}\\LaTeX ", "\r\n", ""],
    ["\\text{p\\\r\n q}", "\\text{p\\ q}", "\\\r\n ", "\\space"],
  ];
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (source: string) => drawn(target, source);
    for (const [prefix, foldedPrefix, ending, foldedEnding] of spellings) {
      const source = prefix + verbSource + ending;
      const canonical = foldedPrefix + verbCanonical + foldedEnding;
      const argumentWitness: CellVerbArgumentWitness = {
        source,
        verbIndexes: [0],
        reason: "the one-parameter empty drop macro immediately consumes verb zero",
      };
      const before = draw(source);
      const after = draw(canonical);
      expect([before === null, after === null, before === after]).toEqual([false, false, false]);
      // Establish the benign fold independently of the split's changed argument consumption.
      const rejoined = canonical.replace("\\verb!a\\!\\verb!|b!", "\\verb!a\\|b!");
      expect(draw(rejoined)).toBe(before);
      expect(drawingException(source, canonical, { cell: true }, before, after, draw)).toBeNull();
      expect(
        drawingException(source, canonical, { cell: true, argumentWitness }, before, after, draw)
      ).toEqual(["splits"]);
      for (const wrong of [`${canonical}{z}`, canonical.replace("#1{}", "#1{\\relax}")]) {
        const wrongDrawing = draw(wrong);
        expect(wrongDrawing).not.toBeNull();
        expect(
          drawingException(
            source,
            wrong,
            { cell: true, argumentWitness },
            before,
            wrongDrawing,
            draw
          )
        ).toBeNull();
      }
    }
  });
});

test("argument witnesses do not excuse unaccounted comment, delimiter, space or dollar changes", async () => {
  const verbSource = "\\def\\drop#1{}\\drop\\verb!a\\|b!x";
  const verbCanonical = "\\def\\drop#1{}\\drop\\verb!a\\!\\verb!|b!x";
  const unaccounted = [
    ["\\LaTeX%c\n", "\\LaTeX ", "", ""],
    ["", "", "\\verb?a?", "\\verb|a|"],
    ["\\text{a  b}", "\\text{a b}", "", ""],
    // A held pair's `$` respelled `\(` draws alike in text mode, but it is no `\char` character.
    ["", "", "\\text{$x$}", "\\text{\\(x\\)}"],
  ];
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (source: string) => drawn(target, source);
    for (const [prefix, changedPrefix, suffix, changedSuffix] of unaccounted) {
      const source = prefix + verbSource + suffix;
      const canonical = changedPrefix + verbCanonical + changedSuffix;
      const argumentWitness: CellVerbArgumentWitness = {
        source,
        verbIndexes: [0],
        reason: "the one-parameter empty drop macro immediately consumes verb zero",
      };
      const before = draw(source);
      const after = draw(canonical);
      expect([before === null, after === null, before === after]).toEqual([false, false, false]);
      const rejoined = canonical.replace("\\verb!a\\!\\verb!|b!", "\\verb!a\\|b!");
      // Draw-equivalence of the rejoined form alone would conceal these non-fold token changes.
      expect(draw(rejoined)).toBe(before);
      expect(
        drawingException(source, canonical, { cell: true, argumentWitness }, before, after, draw)
      ).toBeNull();
    }
  });
});

// Generated char row 50340 (seed 2026121120) in a cell. Its runner's witness is the rendering
// trace: `\=` takes the source's only verb, and the cell split leaves it only the first piece. Its
// other differences are the existing line-ending fold and `\$` for the character the top-level
// `\char` takes, which Markdown cannot hold bare there.
test("the witnessed generated char row accepts only its accent-argument split", async () => {
  const source = "\\char`$\\text{\\char`$\r\n\\LaTeX\n\n\n \\\\verb*=\\=\\verb*{/==\\|{\r\\char`$}";
  const canonical =
    "\\char`\\$\\text{\\char`$ \\LaTeX \\\\verb*=\\=\\verb*!/==\\!\\verb*!|! \\char`$}";
  expect(canonicalInlineSource(source, true)).toBe(canonical);
  const argumentWitness: CellVerbArgumentWitness = {
    source,
    verbIndexes: [0],
    reason: "rendering trace: \\= takes the sole verb, whose cell split leaves it the first piece",
  };
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (text: string) => drawn(target, text);
    const before = draw(source);
    const after = draw(canonical);
    expect([before === null, after === null, before === after]).toEqual([false, false, false]);
    expect(drawingException(source, canonical, { cell: true }, before, after, draw)).toBeNull();
    expect(
      drawingException(source, canonical, { cell: true, argumentWitness }, before, after, draw)
    ).toEqual(["splits"]);
    expect(
      drawingException(source, canonical, { cell: false, argumentWitness }, before, after, draw)
    ).toBeNull();
    // An unrelated glyph, and an unrelated control word that draws nothing, are still refused.
    for (const wrong of [`${canonical}z`, canonical.replace("\\LaTeX ", "\\LaTeX\\relax ")]) {
      const wrongDrawing = draw(wrong);
      expect(wrongDrawing).not.toBeNull();
      expect(
        drawingException(source, wrong, { cell: true, argumentWitness }, before, wrongDrawing, draw)
      ).toBeNull();
    }
  });
});
