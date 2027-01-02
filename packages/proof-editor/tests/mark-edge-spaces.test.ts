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
  ["bold around a link that ends in it", "**x[w ](u)**&#110;ext"],
  ["italic around a link that ends in it", "*x[w ](u)*&#110;ext"],
  ["strikethrough around a link that ends in it", "~~x[w ](u)~~&#110;ext"],
  ["bold around a link that ends in it, beside an emoji", "**x[w ](u)**&#128512;"],
  ["bold around strikethrough, beside an emoji", "**~~a&#32;~~**&#128512;"],
  ["bold around a link that ends in it, before italic", "**x[w ](u)***&#233;&#32;*"],
  ["after a backslash and a letter", "a\\\\&#98;**&#32;z**"],
  ["after a backslash inside the mark", "**a\\\\&#32;**&#98;"],
])("a space at a mark's edge is read back: %s", (_, text) => expectWritten(text, text));

test.each([
  ["a full stop in strikethrough", "~~x.~~&#116;wo"],
  ["a full stop in bold before italic", "**x.***&#98;*"],
  ["code in bold", "**`a`**&#98;"],
])("a letter beside a mark that holds %s at its edge is read back beside it", (_, text) =>
  expectWritten(text, text)
);

test.each([
  ["spaces beside marks", "a **b** c *d* ~~e~~ [f](u) g"],
  ["letters beside marks", "a**b**c*d*e~~f~~g[h](u)i"],
  ["a letter after bold around strikethrough", "**~~x.~~**a"],
  ["a letter before italic around strikethrough", "b*~~\\*~~*"],
  ["a letter after bold that ends in a sign", "***\\_***x."],
  ["marks of two signs side by side", "~~(y)~~***b*** [*ab cd*~~(y)~~](u) **x.***~~1~~*"],
])("%s are written as they stand", (_, text) =>
  onThePage(text, ({ handle }) => expect(handle.getMarkdown()).toBe(`${text}\n`))
);

test.each([
  ["after it", "a \u0001z", [1, 3, "strong"], "**a** \u0001z"],
  ["before it", "z\u0001 a", [3, 5, "strong"], "z\u0001 **a**"],
  ["that is no character, after it", "a \ufffez", [1, 3, "strong"], "**a** \ufffez"],
  ["of two code units", "a \u{1fffe}z", [1, 3, "emphasis"], "*a* \u{1fffe}z"],
  ["beside a space alone in it", "a \u0001z", [2, 3, "strong"], "a \u0001z"],
  ["behind a letter of its own", "b a \u0001z", [3, 5, "strike_through"], "b ~~a~~ \u0001z"],
  ["beside a link in it", "x[w ](u)\u0001z", [1, 4, "strong"], "**x[w](u)** \u0001z"],
] as const)(
  "a mark's space goes outside it where a character has no reference: %s",
  (_, seed, [from, to, mark], written) =>
    onThePage(seed, ({ view, handle }) => {
      view.dispatch(view.state.tr.addMark(from, to, view.state.schema.marks[mark].create()));
      expect(handle.getMarkdown()).toBe(`${written}\n`);
      const held = engine.schema.nodeFromJSON(view.state.doc.toJSON());
      expect(engine.serializeMarkdown(held)).toBe(`${written}\n`);
    })
);

test.each([
  ["www.a", "strong", "www\\.&#97;**&#32;z**"],
  ["WWW.b", "strike_through", "WWW\\.&#98;~~&#32;z~~"],
] as const)("a space marked after the typed address %s is read back", (address, mark, written) =>
  onThePage("", ({ view, handle }) => {
    const end = address.length + 1;
    view.dispatch(view.state.tr.insertText(`${address} z`, 1));
    view.dispatch(view.state.tr.addMark(end, end + 2, view.state.schema.marks[mark].create()));
    expect(handle.getMarkdown()).toBe(`${written}\n`);
    expect(engine.parseMarkdown(written).textContent).toBe(`${address} z`);
  })
);

test("bold in an ask inside a comment stays bare beside a letter", async () => {
  const comment = '<span data-proof="comment" data-id="c1" data-by="user:alice">';
  const text = `${comment}a**b**</span>`;
  await onThePage(text, ({ view, handle }) => {
    const ask = view.state.schema.marks.dispatchAsk.create({ id: "q1", by: "user:alice" });
    view.dispatch(view.state.tr.addMark(2, 3, ask));
    expect(handle.getMarkdown()).toBe(`${text}\n`);
  });
});

test.each([
  ["words that end in punctuation", "Done!😀", 6, "**Done!**😀"],
  ["code", "`a`😀", 2, "**`a`**😀"],
  ["a picture", "![x](y)😀", 2, "**![x](y)**😀"],
] as const)("an emoji beside bold %s is written as it stands", (_, seed, end, written) =>
  onThePage(seed, ({ view, handle }) => {
    view.dispatch(view.state.tr.addMark(1, end, view.state.schema.marks.strong.create()));
    expect(handle.getMarkdown()).toBe(`${written}\n`);
  })
);

test("an emoji after a bold letter that is written as a reference is one too", () =>
  expectWritten("*a.***&#98;**&#128512;", "*a.***&#98;**&#128512;"));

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
