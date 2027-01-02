import { beforeAll, expect, test } from "bun:test";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { type MarksEditor, withMarksEditor } from "./marks-editor";

let engine: HeadlessProofEditor;
beforeAll(async () => {
  engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
});

const onThePage = (seed: string, run: (editor: MarksEditor) => void) =>
  withMarksEditor(seed, run, { blockSchema: serverBlockSchema });

async function expectWritten(text: string, written: string): Promise<void> {
  expect(engine.serializeMarkdown(engine.parseMarkdown(text))).toBe(`${written}\n`);
  await onThePage(text, ({ handle }) => expect(handle.getMarkdown()).toBe(`${written}\n`));
  expect(engine.serializeMarkdown(engine.parseMarkdown(written))).toBe(`${written}\n`);
}

test.each([
  ["**a <b> b**", "**a&#32;**<b>**&#32;b**"],
  ["~~a <b> b~~", "~~a&#32;~~<b>~~&#32;b~~"],
  ["*a ![x](y) b*", "*a&#32;*![x](y)*&#32;b*"],
  ["[a <https://u.test> b](u)", "[a ](u)<https://u.test>[ b](u)"],
  ["[<t> ](u)", "<t>[ ](u)"],
])("a mark that %s cuts keeps the space beside the cut", expectWritten);

test.each([
  ["bold", "**a&#32;**&#98;"],
  ["italic", "&#97;*&#32;b*"],
  ["strikethrough", "~~a&#32;~~&#98;"],
  ["a space alone in bold", "&#97;**&#32;**&#98;"],
  ["spaces alone in bold", "**&#32; &#32;**"],
  ["a space before a space", "**a &#32;**&#98;"],
  ["a space that does not break", "**&#160;a&#160;**&#98;"],
  ["nested marks", "***a&#32;***&#98;"],
  ["a mark that another mark follows", "**a&#32;***&#98;*"],
  ["a mark of one letter before it", "&#120;**&#98;***&#32;a*"],
  ["a mark of one letter after it", "*a&#32;***&#98;**&#120;"],
  ["a letter of two code units", "**a&#32;**&#128512;"],
  ["a space on both sides of the delimiter", "a **&#32;b&#32;** c"],
  ["beside an escaped character", "&#97;**&#32;\\<b>&#32;**&#99;"],
  ["in a heading", "# **a&#32;**&#98;"],
  ["in a table cell", "| **a&#32;**&#98; | [a ](u) |\n| --------------- | ------- |"],
  ["a link", "a[ b ](u)c"],
  ["a link's escaped character", "[\\<b> ](u)"],
  ["bold inside a link", "[**a&#32;**](u)b"],
])("a space at a mark's edge is read back: %s", (_, text) => expectWritten(text, text));

test.each([
  ["spaces beside marks", "a **b** c *d* ~~e~~ [f](u) g"],
  ["letters beside marks", "a**b**c*d*e~~f~~g[h](u)i"],
])("%s are written as they stand", (_, text) =>
  onThePage(text, ({ handle }) => expect(handle.getMarkdown()).toBe(`${text}\n`))
);

test("a space made bold on the page between two letters is read back bold", async () => {
  await onThePage("a b", ({ view, handle }) => {
    const bold = view.state.schema.marks.strong.create();
    view.dispatch(view.state.tr.addMark(2, 3, bold));
    expect(handle.getMarkdown()).toBe("&#97;**&#32;**&#98;\n");
  });
});

test("a comment over a space at a word's edge leaves the space outside its tag", () => {
  const written = (text: string) => engine.serializeMarkdown(engine.parseMarkdown(text));
  const tag = '<span data-proof="comment" data-id="c1" data-by="user:alice">';
  expect(written(`a${tag} b </span>c`)).toBe(`a ${tag}b</span> c\n`);
});
