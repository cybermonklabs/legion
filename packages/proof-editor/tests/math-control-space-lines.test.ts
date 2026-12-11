import { expect, test } from "bun:test";
import { withDomWindow } from "./dom-window";
import { drawingException, drawn } from "./math-canonical-drawing";

// The generated char case, outside a table cell: the second LF and its following space
// draw a second text space, which the canonical form folds into the control space.
const charRow = {
  source: "\\char`$\\text{\\char`$\\verb;b\\|%|=;\\\n\n \\\\\\\\\\{|\\char`$}",
  canonical: "\\char`\\$\\text{\\char`$\\verb;b\\|%|=;\\ \\\\\\\\\\{|\\char`$}",
};

const minimal = {
  source: "\\text{\\char`$a\\\n\nb}",
  canonical: "\\text{\\char`$a\\ b}",
};

test("controlSpaceLines explains exactly one lost text space in the char row", async () => {
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (source: string) => drawn(target, source);
    const before = draw(charRow.source);
    const beforeText = target.querySelector("math")?.textContent?.replaceAll("\u00a0", " ");
    const after = draw(charRow.canonical);
    const afterText = target.querySelector("math")?.textContent?.replaceAll("\u00a0", " ");
    expect([before === null, after === null, before === after]).toEqual([false, false, false]);
    expect(beforeText).toContain("  ");
    expect(afterText).not.toContain("  ");
    expect(beforeText?.replace("  ", " ")).toBe(afterText);
    // Remove just the whitespace token starting at the second LF, not the control space.
    expect(draw(charRow.source.replace("\\\n\n ", "\\\n"))).toBe(after);
    expect(
      drawingException(charRow.source, charRow.canonical, { cell: false }, before, after, draw)
    ).toEqual(["controlSpaceLines"]);
  });
});

test("controlSpaceLines recognizes a dollar consumed by char in a text group", async () => {
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (source: string) => drawn(target, source);
    const before = draw(minimal.source);
    const after = draw(minimal.canonical);
    expect([before === null, after === null, before === after]).toEqual([false, false, false]);
    expect(draw("\\text{\\char`$a\\\nb}")).toBe(after);
    expect(
      drawingException(minimal.source, minimal.canonical, { cell: false }, before, after, draw)
    ).toEqual(["controlSpaceLines"]);
  });
});

test("char consumes one unexpanded token across lexer whitespace and comments", async () => {
  const characters = [
    "\\char \t\r\n`$",
    "\\char%before\n`$",
    "\\char`%after\n$",
    "\\char%before\n`%after\n$",
    "\\char`\\$",
  ];
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (source: string) => drawn(target, source);
    for (const character of characters) {
      const source = `\\text{${character}a\\\n\nb}`;
      const canonical = `\\text{${character}a\\ b}`;
      const before = draw(source);
      const after = draw(canonical);
      expect([character, before === null, after === null, before === after]).toEqual([
        character,
        false,
        false,
        false,
      ]);
      expect(before).toBe(draw(minimal.source));
      expect(after).toBe(draw(minimal.canonical));
      expect([
        character,
        drawingException(source, canonical, { cell: false }, before, after, draw),
      ]).toEqual([character, ["controlSpaceLines"]]);
    }
  });
});

test("char-consumed control words do not open text arguments", async () => {
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (source: string) => drawn(target, source);
    const source = "\\char`\\text{a\\\n\nb}";
    const canonical = "\\char`\\text{a\\ b}";
    const before = draw(source);
    const after = draw(canonical);
    expect(before).not.toBeNull();
    expect(after).toBe(before);
    expect(drawingException(source, canonical, { cell: false }, before, after, draw)).toBeNull();
  });
});

test("the classifier refuses an extra glyph beside char controlSpaceLines", async () => {
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (source: string) => drawn(target, source);
    for (const { source, canonical } of [charRow, minimal]) {
      const before = draw(source);
      const right = draw(canonical);
      const wrong = `${canonical}z`;
      const after = draw(wrong);
      expect([
        before === null,
        right === null,
        before === right,
        after === null,
        after === right,
      ]).toEqual([false, false, false, false, false]);
      expect(drawingException(source, wrong, { cell: false }, before, after, draw)).toBeNull();
    }
  });
});

test("real text-mode dollar math keeps control-space line whitespace in math", async () => {
  const sources = [
    "\\text{$a\\\n\nb$}",
    "\\text{\\char`$$a\\\n\nb$}",
    "\\text{\\char`\\char`$a\\\n\nb$}",
  ];
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (source: string) => drawn(target, source);
    for (const source of sources) {
      const canonical = source.replace("\\\n\n", "\\ ");
      const before = draw(source);
      const after = draw(canonical);
      expect([source, before === null, after === before]).toEqual([source, false, true]);
      expect([
        source,
        drawingException(source, canonical, { cell: false }, before, after, draw),
      ]).toEqual([source, null]);
    }
  });
});

test("controlSpaceLines composes with verb splits after a char-consumed dollar", async () => {
  const source = "\\text{\\char`$\\verb!a\\|b!\\\n\nx}";
  const canonical = "\\text{\\char`$\\verb!a\\!\\verb!|b!\\ x}";
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (source: string) => drawn(target, source);
    const before = draw(source);
    const after = draw(canonical);
    expect([before === null, after === null, before === after]).toEqual([false, false, false]);
    expect(drawingException(source, canonical, { cell: true }, before, after, draw)).toEqual([
      "controlSpaceLines",
      "splits",
    ]);
  });
});

test("a char-consumed control word keeps commentControlWords lexer adjacency", async () => {
  const source = "\\text{\\char`\\LaTeX%c\n b}";
  const canonical = "\\text{\\char`\\LaTeX b}";
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    const draw = (source: string) => drawn(target, source);
    const before = draw(source);
    const after = draw(canonical);
    expect([before === null, after === null, before === after]).toEqual([false, false, false]);
    expect(drawingException(source, canonical, { cell: false }, before, after, draw)).toEqual([
      "commentControlWords",
    ]);
  });
});
