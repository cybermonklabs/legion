import { beforeAll, expect, test } from "bun:test";
import { Fragment, type Node as PMNode, type Schema } from "@milkdown/kit/prose/model";
import { Transform } from "@milkdown/kit/prose/transform";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { parsedWithinCostBounds } from "./cpu-time";
import { type MarksEditor, withMarksEditor } from "./marks-editor";

let engine: HeadlessProofEditor;
beforeAll(async () => {
  engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
});

const onThePage = (seed: string, run: (editor: MarksEditor) => void) =>
  withMarksEditor(seed, run, { blockSchema: serverBlockSchema });

const marks = {
  bold: { type: "strong" },
  bold_: { type: "strong", attrs: { marker: "_" } },
  italic: { type: "emphasis" },
  italic_: { type: "emphasis", attrs: { marker: "_" } },
  struck: { type: "strike_through" },
  link: { type: "link", attrs: { href: "u" } },
};

type Part = string | readonly [words: string, ...marks: readonly (keyof typeof marks)[]];

function blockOf(parts: readonly Part[], heading?: number): PMNode {
  const content = parts.map((part) => {
    if (part === "\n") return { type: "hardbreak" };
    const [text, ...names] = typeof part === "string" ? [part] : part;
    return { type: "text", text, marks: names.map((name) => marks[name]) };
  });
  const block = heading
    ? { type: "heading", attrs: { level: heading }, content }
    : { type: "paragraph", content };
  return engine.schema.nodeFromJSON({ type: "doc", content: [block] });
}

const withTextsJoined = (node: PMNode): PMNode =>
  node.isText ? node : node.copy(Fragment.fromArray(node.children.map(withTextsJoined)));

function everything(doc: PMNode): string {
  const isOwn = (key: string) => key === "blockId" || key === "marker";
  const held = JSON.stringify(doc, (key, value) => (isOwn(key) ? undefined : value));
  return JSON.stringify(withTextsJoined(doc.type.schema.nodeFromJSON(JSON.parse(held))));
}
const allButLinks = (doc: PMNode) =>
  everything(new Transform(doc).removeMark(0, doc.content.size, doc.type.schema.marks.link).doc);
const itsWords = (doc: PMNode) => doc.textBetween(0, doc.content.size, "\n", "\n");

const inSchema = (doc: PMNode, schema: Schema) => schema.nodeFromJSON(doc.toJSON());

async function expectReadBack(
  doc: PMNode,
  onPage: string,
  { onServer = onPage, keeps = everything } = {}
): Promise<void> {
  const onServerNow = engine.serializeMarkdown(doc);
  expect(onServerNow).toBe(`${onServer}\n`);
  expect(keeps(engine.parseMarkdown(onServerNow))).toBe(keeps(doc));
  await onThePage("", ({ view, handle }) => {
    const { tr, doc: empty, schema } = view.state;
    view.dispatch(tr.replaceWith(0, empty.content.size, inSchema(doc, schema).content));
    const onPageNow = handle.getMarkdown();
    expect(onPageNow).toBe(`${onPage}\n`);
    expect(keeps(engine.parseMarkdown(onPageNow))).toBe(keeps(doc));
  });
}

const expectWritten = (text: string, written: string) =>
  expectReadBack(engine.parseMarkdown(text), written);

test.each([
  ["**a <b> b**", "**a&#32;**<b>**&#32;b**"],
  ["~~a <b> b~~", "~~a&#32;~~<b>~~&#32;b~~"],
  ['*a ![x](y "z") b*', '*a&#32;*![x](y "z")*&#32;b*'],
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
  [
    "in a table cell",
    "| **a&#32;**&#98; | [a ](u) |\n| --------------- | ------- |\n| c               | d       |",
  ],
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
  ["an address in angle brackets", "<https://a\u00a0>"],
])("a space at a mark's edge is read back: %s", (_, text) => expectWritten(text, text));

test.each<[string, readonly Part[], page: string, server: string]>([
  [
    "after bold, before it",
    [
      ["a ", "bold"],
      ["b", "italic_"],
    ],
    "**a&#32;**_b_",
    "**a&#32;***&#98;*",
  ],
  [
    "before bold",
    [
      ["a", "italic_"],
      [" b", "bold"],
    ],
    "_a_**&#32;b**",
    "*&#97;***&#32;b**",
  ],
  [
    "in bold of two, before italic",
    [
      ["a ", "bold_"],
      ["b", "italic"],
    ],
    "__a&#32;__*b*",
    "**a&#32;***&#98;*",
  ],
  ["after a letter", ["a", ["b ", "italic_"]], "&#97;_b&#32;_", "a*b&#32;*"],
  ["between two letters", ["x", [" a", "italic_"], "b"], "&#120;_&#32;a_&#98;", "&#120;*&#32;a*b"],
  ["beside no space", ["a", ["b", "italic_"], "c"], "&#97;_b_&#99;", "a*b*c"],
  [
    "that has a space on each side",
    [
      "a ",
      ["b", "italic_"],
      " c ",
      ["d", "bold_"],
      " ",
      ["e ", "italic_"],
      ["f", "italic_", "bold"],
    ],
    "a _b_ c __d__ _e **f**_",
    "a *b* c **d** *e **f***",
  ],
  [
    "after italic with an asterisk",
    [
      ["a ", "italic"],
      ["b", "italic_"],
    ],
    "*a&#32;*_b_",
    "*a b*",
  ],
  [
    "after bold that ends in struck words",
    [
      ["a ", "bold", "struck"],
      ["b", "bold_"],
    ],
    "**~~a&#32;~~**__b__",
    "**~~a&#32;~~&#98;**",
  ],
])("a mark that the page writes with a low line is read back: %s", (_, parts, page, server) =>
  expectReadBack(blockOf(parts), page, { onServer: server })
);

test.each<[string, readonly Part[], string]>([
  ["a brace", [":0{a", [" z", "bold"]], "\\:0{&#97;**&#32;z**"],
  ["a name", [":a", [" z", "bold"]], "\\:&#97;**&#32;z**"],
])("a colon before %s keeps its backslash beside a mark's space", (_, parts, written) =>
  expectReadBack(blockOf(parts), written)
);

test("a heading of two lines whose words are all references stays one heading", () => {
  const line: readonly Part[] = ["a", ["\u00a0", "italic"]];
  return expectReadBack(
    blockOf([...line, "\n", ...line], 1),
    "&#97;*&#160;*\\\n&#97;*&#160;*\n============="
  );
});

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

test.each<[string, readonly Part[], string]>([
  ["after it", [["a ", "bold"], "\u0001z"], "**a** \u0001z"],
  ["before it", ["z\u0001", [" a", "bold"]], "z\u0001 **a**"],
  ["that is no character, after it", [["a ", "bold"], "\ufffez"], "**a** \ufffez"],
  ["of two code units", [["a ", "italic"], "\u{1fffe}z"], "*a* \u{1fffe}z"],
  ["beside a space alone in it", ["a", [" ", "bold"], "\u0001z"], "a \u0001z"],
  ["behind a letter of its own", ["b ", ["a ", "struck"], "\u0001z"], "b ~~a~~ \u0001z"],
  [
    "beside a link in it",
    [["x", "bold"], ["w ", "bold", "link"], "\u0001z"],
    "**x[w](u)** \u0001z",
  ],
  [
    "and a link behind it holds one",
    [["x ", "bold"], "\u0001", ["\u00a0", "link"], "y"],
    "**x** \u0001[\u00a0](u)y",
  ],
  [
    "and another mark behind it ends in one",
    [["x ", "bold"], "\u0001 and ", ["two ", "bold"], "three"],
    "**x** \u0001 and **two&#32;**&#116;hree",
  ],
])("a mark's space goes outside it where a character has no reference: %s", (_, parts, written) =>
  expectReadBack(blockOf(parts), written, { keeps: itsWords })
);

test.each<[string, readonly Part[], page: string, server: string]>([
  [
    "between two marks",
    [
      ["x.", "bold"],
      ["x\u0001", "italic"],
      ["!", "bold"],
    ],
    "**x.***x\u0001***!**",
    "**x.***x\u0001***!**",
  ],
  [
    "in italic before bold italic",
    ["x.", ["\u0001", "italic_"], ["\u{1fffe}", "italic", "bold", "struck"]],
    "x._\u0001_***~~\u{1fffe}~~***",
    "x.*\u0001****~~\u{1fffe}~~***",
  ],
  [
    "behind bold that begins in a space",
    ["one", [" two", "bold"], " and ", ["x.", "bold"], ["x\u0001", "italic"], ["!", "bold"]],
    "one **two** and **x.***x\u0001***!**",
    "one **two** and **x.***x\u0001***!**",
  ],
  [
    "before two marks",
    ["x\u0001", [" b", "bold", "struck"]],
    "x\u0001**~~&#32;b~~**",
    "x\u0001 **~~b~~**",
  ],
])("a character with no reference %s keeps its words", (_, parts, page, server) =>
  expectReadBack(blockOf(parts), page, { onServer: server, keeps: itsWords })
);

test.each<[string, readonly Part[], string]>([
  ["a marked space", ["x ", "\n", [" w ", "italic"]], "### x *&#32;w&#32;*"],
  ["a mark that begins in punctuation", ["x ", "\n", ["!", "bold"]], "### x **!**"],
  ["a mark at the start of the heading", ["\n", ["!", "bold"], "x"], "### **!**&#120;"],
])(
  "a break that a heading of one line does not write is no character before %s",
  (_, parts, written) =>
    expectReadBack(blockOf(parts, 3), written, { keeps: (doc) => itsWords(doc).replace("\n", "") })
);

test("a letter alone between two marks is one reference for both, where the writer needs one", () =>
  expectReadBack(
    blockOf([
      ["a ", "bold", "italic", "struck"],
      ["b", "italic"],
      ["cd", "bold"],
    ]),
    "***~~a&#32;~~**b***cd**",
    { onServer: "***~~a&#32;~~**&#98;***&#99;d**" }
  ));

test.each<[string, readonly Part[], string]>([
  ["www.a", ["www.a", [" z", "bold"]], "www\\.&#97;**&#32;z**"],
  ["WWW.b", ["WWW.b", [" z", "struck"]], "WWW\\.&#98;~~&#32;z~~"],
  ["www.é", ["www.é", [" z", "bold"]], "www\\.&#233;**&#32;z**"],
  ["www.éa", ["www.éa", [" z", "bold"]], "www\\.é&#97;**&#32;z**"],
  ["www.é", ["www.é", [" z", "link"]], "www\\.é[ z](u)"],
])("the typed address %s ends before a marked space", (_, parts, written) =>
  expectReadBack(blockOf(parts), written, { keeps: allButLinks })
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
] as const)(
  "bold %s before an emoji is written as it stands, which is not yet read as bold",
  (_, seed, end, written) =>
    onThePage(seed, ({ view, handle }) => {
      view.dispatch(view.state.tr.addMark(1, end, view.state.schema.marks.strong.create()));
      expect(handle.getMarkdown()).toBe(`${written}\n`);
      expect(engine.parseMarkdown(written).textContent).toStartWith("**");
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

test.each([
  {
    name: "a link whose text holds a run of spaces",
    grow: (size: number) => `[\\*${" ".repeat(size)}x](u)\n`,
    full: 80_000,
  },
  {
    name: "bold with a run of spaces before an emoji",
    grow: (size: number) => `**a${" ".repeat(size)}b&#32;**&#128512;\n`,
    full: 80_000,
  },
  {
    name: "many short paragraphs",
    grow: (size: number) => "word\n\n".repeat(size),
    full: 20_000,
  },
])(
  "$name are written at a cost proportional to their length",
  (shape) => {
    const read = new Map<string, PMNode>();
    const written = parsedWithinCostBounds(`the writing of ${shape.name}`, shape, (body) => {
      const doc = read.get(body) ?? engine.parseMarkdown(body);
      read.set(body, doc);
      return engine.serializeMarkdown(doc);
    });
    expect(written.trim()).toBe(shape.grow(shape.full).trim());
  },
  300_000
);
