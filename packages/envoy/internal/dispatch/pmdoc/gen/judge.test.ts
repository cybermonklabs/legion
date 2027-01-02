import { describe, expect, setDefaultTimeout, test } from "bun:test";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { type DocumentNode, judge, type Side, summarize, verdicts, type Written } from "./judge.ts";

setDefaultTimeout(30_000);

const text = (words: string, ...marks: string[]): DocumentNode => ({
  type: "text",
  text: words,
  ...(marks.length > 0 ? { marks: marks.map((type) => ({ type })) } : {}),
});
const paragraph = (...content: DocumentNode[]): DocumentNode => ({ type: "paragraph", content });
const doc = (...content: DocumentNode[]): DocumentNode => ({ type: "doc", content });
const list = (spread: boolean, words = "a"): DocumentNode => ({
  type: "bullet_list",
  attrs: { spread },
  content: [{ type: "list_item", attrs: { spread }, content: [paragraph(text(words))] }],
});
const picture = (link: string | null): DocumentNode => ({
  type: "image",
  attrs: { src: "i.png", alt: "x", link, linkTitle: null },
});
const cell = (type: string, ...content: DocumentNode[]): DocumentNode => ({
  type,
  attrs: { alignment: "left", colspan: 1, colwidth: null, rowspan: 1 },
  content: [paragraph(...content)],
});
const table = (...rows: DocumentNode[][]): DocumentNode => ({
  type: "table",
  content: rows.map((content, index) => ({
    type: index === 0 ? "table_header_row" : "table_row",
    content,
  })),
});

const callout = (blockId: string): DocumentNode => ({
  type: "callout",
  attrs: { blockId, tone: "info" },
  content: [paragraph(text("a"))],
});

const lineBreak: DocumentNode = { type: "hardbreak", attrs: { isInline: false } };
const heading = (...content: DocumentNode[]): DocumentNode => ({
  type: "heading",
  attrs: { id: "", level: 1 },
  content,
});
const item = (checked: boolean | null, spread: boolean, ...content: DocumentNode[]) =>
  doc({
    type: "bullet_list",
    attrs: { spread },
    content: [{ type: "list_item", attrs: { checked, spread }, content }],
  });

const read = doc(paragraph(text("a")));
const other = doc(paragraph(text("b")));

const wrote = (tree: DocumentNode, changed: Partial<Written> = {}): Written => ({
  text: "a\n",
  refusal: "",
  stored: tree,
  editor: { pm: tree },
  ...changed,
});

function side(tree: DocumentNode = read, changed: Partial<Side> = {}): Side {
  return {
    id: "one",
    md: "a\n",
    editor: { pm: tree },
    shown: { pm: tree },
    parsed: tree,
    parseRefusal: "",
    stored: tree,
    refusal: "",
    refusesOwnText: false,
    editorRefused: false,
    text: "a\n",
    textRefusal: "",
    textStored: tree,
    textEditor: { pm: tree },
    written: wrote(tree),
    display: tree,
    version: tree,
    panics: [],
    unprinted: [],
    ...changed,
  };
}

const refused: Partial<Side> = {
  parsed: null,
  parseRefusal: "a block of HTML",
  stored: null,
  refusal: "a block of HTML",
  text: null,
  textStored: null,
  textEditor: null,
};

const bothWrite = (from: DocumentNode, back: DocumentNode): Side =>
  side(from, { textStored: back, textEditor: { pm: back }, written: wrote(back) });

const serverWrote = (back: DocumentNode): Partial<Side> => ({
  textStored: back,
  textEditor: { pm: back },
});

const ofPage = (sent: DocumentNode, server: DocumentNode, editor: DocumentNode): Side =>
  side(sent, {
    md: "",
    doc: sent,
    shown: null,
    parsed: null,
    display: null,
    version: null,
    textStored: server,
    textEditor: { pm: server },
    written: wrote(editor),
  });

const twoCodes = (one: string, two: string): DocumentNode =>
  doc(paragraph(text(one, "inlineCode"), text("-"), text(two, "inlineCode")));

const emptyItem = (checked: boolean | null) => item(checked, false, paragraph());

const bold = doc(paragraph(text("a", "strong"), text(" b")));
const plain = doc(paragraph(text("a b")));
const between = doc(paragraph(text("a")), paragraph(), paragraph(text("b")));
const beside = doc(paragraph(text("a")), paragraph(text("b")));
const both = ["server's text", "editor's text"];

const losses: { loss: string; from: DocumentNode; back: DocumentNode; kinds: string[] }[] = [
  { loss: "an empty paragraph between two others", from: between, back: beside, kinds: [] },
  {
    loss: "one of two empty paragraphs that stand together",
    from: doc(paragraph(text("a")), paragraph(), paragraph()),
    back: doc(paragraph(text("a")), paragraph()),
    kinds: [],
  },
  {
    loss: "the line breaks at the end of a paragraph and of a heading",
    from: doc(heading(text("a"), lineBreak), paragraph(text("b"), lineBreak, lineBreak)),
    back: doc(heading(text("a")), paragraph(text("b"))),
    kinds: [],
  },
  {
    loss: "one of the line breaks at the end of a paragraph",
    from: doc(paragraph(text("a"), lineBreak, lineBreak)),
    back: doc(paragraph(text("a"), lineBreak)),
    kinds: [],
  },
  {
    loss: "a paragraph of line breaks between two lists",
    from: doc(list(false), paragraph(lineBreak), list(false, "b")),
    back: doc(list(false), list(false, "b")),
    kinds: [],
  },
  {
    loss: "the empty first paragraph of an item, and with it the item's spacing",
    from: item(null, true, paragraph(), paragraph(text("b"))),
    back: item(null, false, paragraph(text("b"))),
    kinds: [],
  },
  {
    loss: "the empty second paragraph of an item with a checkbox",
    from: item(true, true, paragraph(), paragraph(), paragraph(text("b"))),
    back: item(true, true, paragraph(), paragraph(text("b"))),
    kinds: [],
  },
  {
    loss: "the spacing of a list",
    from: doc(list(true)),
    back: doc(list(false)),
    kinds: [],
  },
  {
    loss: "the empty first paragraph of an item with a checkbox",
    from: item(false, true, paragraph(), paragraph(text("b"))),
    back: item(false, true, paragraph(text("b"))),
    kinds: both,
  },
  {
    loss: "the end of a list before an empty paragraph, so that two lists become one",
    from: doc(list(false), paragraph(), list(false, "b")),
    back: doc({
      ...list(false),
      content: [...(list(false).content ?? []), ...(list(false, "b").content ?? [])],
    }),
    kinds: both,
  },
  {
    loss: "a paragraph that holds a picture alone",
    from: doc(paragraph(text("a")), paragraph(picture(null))),
    back: read,
    kinds: both,
  },
  {
    loss: "an empty heading",
    from: doc(paragraph(text("a")), heading()),
    back: read,
    kinds: both,
  },
  {
    loss: "an empty paragraph that stands alone in its quote",
    from: doc({ type: "blockquote", content: [paragraph()] }),
    back: doc({ type: "blockquote", content: [] }),
    kinds: both,
  },
  {
    loss: "a line break between two words",
    from: doc(paragraph(text("a"), lineBreak, text("b"))),
    back: doc(paragraph(text("a"), text("b"))),
    kinds: both,
  },
  {
    loss: "a word beside an empty paragraph",
    from: between,
    back: read,
    kinds: both,
  },
  { loss: "nothing, and a paragraph comes in", from: beside, back: between, kinds: both },
  {
    loss: "nothing, and a line break comes in",
    from: read,
    back: doc(paragraph(text("a"), lineBreak)),
    kinds: both,
  },
];

const faults: { fault: string; of: Side; kinds: string[] }[] = [
  { fault: "none", of: side(), kinds: [] },
  { fault: "another document", of: side(read, { stored: other }), kinds: ["reading"] },
  {
    fault: "another spacing of a list in the reading",
    of: side(doc(list(true)), { stored: doc(list(false)) }),
    kinds: ["reading"],
  },
  {
    fault: "a text that the editor cannot read and the server stores",
    of: side(read, { editor: { err: "no" }, shown: { err: "no" } }),
    kinds: ["no reading from the editor", "no display from the editor"],
  },
  {
    fault: "a text of the server's that the server reads otherwise",
    of: side(read, { textStored: other }),
    kinds: ["server's text"],
  },
  {
    fault: "a text of the server's that the editor reads otherwise",
    of: side(read, { textEditor: { pm: other } }),
    kinds: ["server's text"],
  },
  {
    fault: "a text of the server's that the server refuses",
    of: side(read, { textRefusal: "no", textStored: null }),
    kinds: ["server's text"],
  },
  {
    fault: "a document that the server cannot write",
    of: side(read, { text: null, textRefusal: "no", textStored: null, textEditor: null }),
    kinds: ["no text from the server"],
  },
  {
    fault: "a text of the server's with another spacing of a list",
    of: side(doc(list(true)), { textStored: doc(list(false)) }),
    kinds: ["server's spacing"],
  },
  {
    fault: "an empty paragraph that the server alone loses",
    of: side(between, { textStored: beside, textEditor: { pm: beside } }),
    kinds: ["server's text"],
  },
  {
    fault: "an empty paragraph that the editor alone loses",
    of: side(between, { written: wrote(beside) }),
    kinds: ["editor's text"],
  },
  {
    fault: "an empty paragraph that both lose where the editor loses a word too",
    of: side(between, { textStored: beside, textEditor: { pm: beside }, written: wrote(read) }),
    kinds: ["editor's text"],
  },
  {
    fault: "an empty paragraph that the server loses where the editor writes no text",
    of: side(between, {
      textStored: beside,
      textEditor: { pm: beside },
      written: { text: null, refusal: "no", stored: null, editor: null },
    }),
    kinds: ["no text from the editor"],
  },
  {
    fault: "two empty paragraphs of which each writer loses another number",
    of: side(doc(paragraph(text("a")), paragraph(), paragraph()), {
      textStored: read,
      textEditor: { pm: read },
      written: wrote(doc(paragraph(text("a")), paragraph())),
    }),
    kinds: both,
  },
  {
    fault: "an empty paragraph of the server's text that the editor alone does not read back",
    of: side(between, { textEditor: { pm: beside } }),
    kinds: ["server's text"],
  },
  {
    fault: "a text of the editor's that the server reads as another document",
    of: side(read, { written: wrote(read, { stored: other }) }),
    kinds: ["editor's text"],
  },
  {
    fault: "a text of the editor's that the editor reads as another document",
    of: side(read, { written: wrote(read, { editor: { pm: other } }) }),
    kinds: ["editor's text"],
  },
  {
    fault: "a text of the editor's that the server refuses",
    of: side(read, { written: wrote(read, { refusal: "no", stored: null }) }),
    kinds: ["refused for the editor's text"],
  },
  {
    fault: "a document that the editor cannot write",
    of: side(read, {
      written: wrote(read, {
        text: null,
        refusal: "no",
        stored: null,
        editor: null,
      }),
    }),
    kinds: ["no text from the editor"],
  },
  {
    fault: "no answer on the text of the editor",
    of: side(read, { written: wrote(read, { stored: null, editor: null }) }),
    kinds: [
      "no answer on the editor's text",
      "no answer from the editor on its own text",
      "refused for the editor's text",
    ],
  },
  {
    fault: "a document of the page alone, of which the editor loses a word",
    of: ofPage(other, other, read),
    kinds: ["editor's text"],
  },
  {
    fault: "a document of the page alone, of which the server loses a word",
    of: ofPage(other, read, other),
    kinds: ["server's text"],
  },
  {
    fault: "a document of the page alone, of which both lose the same word",
    of: ofPage(other, read, read),
    kinds: both,
  },
  {
    fault: "two lists of a document of the page alone, which both write as one",
    of: ofPage(
      doc(list(false), paragraph(), list(false, "b")),
      doc(list(false, "a"), paragraph(text("b"))),
      doc(list(false, "a"), paragraph(text("b")))
    ),
    kinds: both,
  },
  {
    fault: "none where both write a document of the page alone with its space outside the mark",
    of: ofPage(
      doc(paragraph(text("a ", "strong"), text("b"))),
      doc(paragraph(text("a", "strong"), text(" b"))),
      doc(paragraph(text("a", "strong"), text(" b")))
    ),
    kinds: [],
  },
  {
    fault: "none where both write a reference to a footnote that the page's document lacks",
    of: ofPage(
      doc(paragraph({ type: "footnote_reference", attrs: { label: "1" } })),
      doc(paragraph(text("[^1]"))),
      doc(paragraph(text("[^1]")))
    ),
    kinds: [],
  },
  {
    fault: "an empty paragraph of a document of the page alone, which the server alone loses",
    of: ofPage(between, beside, between),
    kinds: ["server's text"],
  },
  {
    fault: "none where both leave out an empty paragraph of a document of the page alone",
    of: ofPage(between, beside, beside),
    kinds: [],
  },
  {
    fault: "the checkbox of an empty item of a document of the page alone, which both lose",
    of: ofPage(emptyItem(true), emptyItem(null), emptyItem(null)),
    kinds: both,
  },
  {
    fault: "a mark that the editor alone loses, where the server writes no comment",
    of: ofPage(
      doc(paragraph(text("a b", "proofComment"), text("c ", "strong"), text("d"))),
      doc(paragraph(text("a b"), text("c", "strong"), text(" d"))),
      doc(paragraph(text("a b", "proofComment"), text("c d")))
    ),
    kinds: ["editor's text"],
  },
  {
    fault: "an id of a page's document that the editor's text brings back as another",
    of: side(doc(callout("c1")), {
      md: "",
      doc: doc(callout("c1")),
      written: wrote(doc(callout("b-000001"))),
    }),
    kinds: ["editor's text"],
  },
  {
    fault: "a reading that the server's schema refuses, which the editor alone writes wrong",
    of: side(read, {
      editorRefused: true,
      stored: other,
      textStored: other,
      textEditor: { pm: other },
      written: wrote(other),
    }),
    kinds: ["reading", "editor's text", "server's schema"],
  },
  {
    fault: "a text that the page's own editor writes otherwise than the headless one",
    of: side(read, { written: wrote(read, { page: "b\n" }) }),
    kinds: ["page's own text"],
  },
  {
    fault: "a text of the editor's with another spacing of a list",
    of: side(doc(list(true)), { written: wrote(doc(list(false))) }),
    kinds: ["editor's spacing"],
  },
  {
    fault: "a text that the server refuses for its own text of it",
    of: side(read, { ...refused, refusesOwnText: true }),
    kinds: ["refused for the server's own text"],
  },
  { fault: "a text that the server refuses", of: side(read, refused), kinds: [] },
  {
    fault: "a reading of the editor that the server's schema refuses",
    of: side(read, { ...refused, editorRefused: true }),
    kinds: ["server's schema"],
  },
  {
    fault: "a display reading unlike the read-only editor's",
    of: side(read, { display: other }),
    kinds: ["display"],
  },
  {
    fault: "a version reading unlike the editor's",
    of: side(read, { version: other }),
    kinds: ["version"],
  },
  {
    fault: "a version reading with another spacing of a list",
    of: side(doc(list(true)), { version: doc(list(false)) }),
    kinds: ["version"],
  },
  {
    fault: "a display reading with another spacing of a list",
    of: side(doc(list(true)), { display: doc(list(false)) }),
    kinds: ["display"],
  },
  {
    fault: "display and version readings of a text that the server refuses",
    of: side(read, { ...refused, display: other, version: other }),
    kinds: [],
  },
  {
    fault: "a picture that loses its link",
    of: side(doc(paragraph(picture("https://u.test"))), { stored: doc(paragraph(picture(null))) }),
    kinds: ["picture's link", "reading"],
  },
  {
    fault: "a picture with a link in a text that the server refuses",
    of: side(doc(paragraph(picture("https://u.test"))), refused),
    kinds: ["picture's link"],
  },
  {
    fault: "another document from Parse alone",
    of: side(read, { parsed: other }),
    kinds: ["Parse's reading"],
  },
  {
    fault: "a run of text that the server splits in two",
    of: side(doc(paragraph(text("ab"))), { stored: doc(paragraph(text("a"), text("b"))) }),
    kinds: ["reading"],
  },
  {
    fault: "a comment mark that the server's text brings of its own",
    of: side(read, { textStored: doc(paragraph(text("a", "proofComment"))) }),
    kinds: ["server's text"],
  },
  {
    fault: "a comment mark that the editor reads in the server's text",
    of: side(read, { textEditor: { pm: doc(paragraph(text("a", "proofComment"))) } }),
    kinds: ["server's text"],
  },
  {
    fault: "no answer of the server",
    of: side(read, { ...refused, refusal: "" }),
    kinds: ["no answer from the server"],
  },
  {
    fault: "no answer of Parse",
    of: side(read, { parsed: null }),
    kinds: ["no answer from Parse"],
  },
  {
    fault: "no answer of the editor for a text that the server refuses",
    of: side(read, { ...refused, editor: null }),
    kinds: ["no answer from the editor"],
  },
  {
    fault: "no answer of the read-only editor for a text that the server refuses",
    of: side(read, { ...refused, shown: {} }),
    kinds: ["no answer from the editor"],
  },
  {
    fault: "an error of the read-only editor alone",
    of: side(read, { shown: { err: "no" } }),
    kinds: ["no display from the editor"],
  },
  {
    fault: "no display and no version reading of the server",
    of: side(read, { display: null, version: null }),
    kinds: ["no answer from the server's version read", "no answer from the server's display read"],
  },
  {
    fault: "an error of the editor on the server's text",
    of: side(read, { textEditor: { err: "no" } }),
    kinds: ["server's text"],
  },
  {
    fault: "no answer of the editor on the server's text",
    of: side(read, { textEditor: null }),
    kinds: ["no answer from the editor on the server's text", "server's text"],
  },
  {
    fault: "no answer of the server's writer",
    of: side(read, { text: null, textStored: null, textEditor: null }),
    kinds: ["no answer from the server's writer", "no text from the server"],
  },
  {
    fault: "a text that the server stores and Parse refuses",
    of: side(read, { parsed: null, parseRefusal: "no" }),
    kinds: ["refused by Parse"],
  },
  {
    fault: "a text that the editor cannot read and Parse alone reads",
    of: side(read, { ...refused, parsed: read, parseRefusal: "", editor: { err: "no" } }),
    kinds: ["no reading from the editor"],
  },
  {
    fault: "an id of the text's that the server loses",
    of: side(doc(callout("c1")), {
      md: ":::callout{#c1}\na\n:::\n",
      stored: doc(callout("b-000001")),
    }),
    kinds: ["reading"],
  },
  {
    fault: "an id of the text's that the server's text brings back as another",
    of: side(doc(callout("c1")), {
      md: ":::callout{#c1}\na\n:::\n",
      textStored: doc(callout("c2")),
    }),
    kinds: ["server's text"],
  },
  {
    fault: "a document for the page that cannot be printed, of a text that the server refuses",
    of: side(read, { ...refused, unprinted: ["display: no"] }),
    kinds: ["unprinted display"],
  },
  {
    fault: "a reading of the editor that the server's schema refuses, with the server's own text",
    of: side(read, {
      editorRefused: true,
      stored: other,
      textStored: other,
      textEditor: { pm: other },
    }),
    kinds: ["reading", "server's schema"],
  },
  {
    fault: "a panic",
    of: side(read, { ...refused, panics: ["write"] }),
    kinds: ["panic in write"],
  },
];

describe("the faults of one side", () => {
  test.each(faults)("$fault", ({ of, kinds }) => {
    expect(judge(of)).toEqual(kinds);
  });

  test.each(losses)("both writers lose $loss", ({ from, back, kinds }) => {
    expect(judge(bothWrite(from, back))).toEqual(kinds);
  });
});

const rowOf = (...cells: DocumentNode[]) =>
  doc(table([cell("table_header", text("a")), cell("table_header", text("b"))], cells));
const shortRow = rowOf(cell("table_cell", text("c")));
const fullRow = rowOf(cell("table_cell", text("c")), cell("table_cell"));
const tableText = (row: string) => `a | b\n- | -\n${row}\n`;

const allowed: { difference: string; of: Side }[] = [
  {
    difference: "the ids that each side makes, and attributes that hold nothing",
    of: side(
      doc({ type: "paragraph", attrs: { blockId: "b-1", align: null }, content: [text("a")] }),
      {
        parsed: read,
        stored: read,
        display: read,
        version: read,
      }
    ),
  },
  {
    difference: "a link definition, which no stored text holds and Parse refuses",
    of: side(read, {
      parsed: null,
      parseRefusal: "outside Proof schema: unsupported markdown block LinkReferenceDefinition",
    }),
  },
  {
    difference: "the order of marks",
    of: side(doc(paragraph(text("a", "strong", "emphasis"))), {
      stored: doc(paragraph(text("a", "emphasis", "strong"))),
    }),
  },
  {
    difference: "the empty cells that the server adds to a short row",
    of: side(fullRow, {
      md: tableText("c"),
      text: tableText("| c |"),
      editor: { pm: shortRow },
      shown: { pm: shortRow },
      textEditor: { pm: shortRow },
    }),
  },
  {
    difference: "the marks of comments, which do not stand in the server's text",
    of: side(doc(paragraph(text("a"), text("b", "proofComment"), text("c"))), {
      textStored: doc(paragraph(text("abc"))),
      textEditor: { pm: doc(paragraph(text("abc"))) },
      written: wrote(doc(paragraph(text("abc")))),
    }),
  },
];

describe("the differences that are allowed", () => {
  test.each(allowed)("$difference", ({ of }) => {
    expect(judge(of)).toEqual([]);
  });

  test("the marks of comments still count in a reading", () => {
    const marked = { pm: doc(paragraph(text("a", "proofComment"))) };
    expect(judge(side(read, { editor: marked, parsed: marked.pm, version: marked.pm }))).toEqual([
      "reading",
    ]);
  });

  test("a full cell that one copy drops from a row is a fault", () => {
    const whole = rowOf(cell("table_cell", text("c")), cell("table_cell", text("d")));
    expect(judge(side(whole, { stored: shortRow }))).toEqual(["reading"]);
  });

  test("an empty cell that the server does not add is a fault in each of its answers", () => {
    const short = {
      md: tableText("c"),
      editor: { pm: shortRow },
      shown: { pm: shortRow },
    };
    expect(judge(side(fullRow, { ...short, stored: shortRow }))).toEqual(["reading"]);
    expect(judge(side(fullRow, { ...short, parsed: shortRow }))).toEqual(["Parse's reading"]);
    expect(judge(side(fullRow, { ...short, display: shortRow }))).toEqual(["display"]);
    expect(judge(side(fullRow, { ...short, version: shortRow }))).toEqual(["version"]);
    expect(judge(side(fullRow, { ...short, textStored: shortRow }))).toEqual(["server's text"]);
  });
});

describe("an empty cell that the text writes", () => {
  const lost = { editor: { pm: shortRow }, shown: { pm: shortRow }, parsed: shortRow };
  const rows: { row: string; short: boolean }[] = [
    { row: "c", short: true },
    { row: "| c", short: true },
    { row: "c |", short: true },
    { row: "c \\|", short: true },
    { row: "c | |", short: false },
    { row: "| c | |", short: false },
    { row: "| c ||", short: false },
    { row: "c \\\\| |", short: false },
  ];
  const fault = (kinds: string[], short: boolean) => expect(kinds.includes("reading")).toBe(!short);

  test.each(rows)("is filled in $row: $short", ({ row, short }) => {
    fault(judge(side(fullRow, { ...lost, md: tableText(row) })), short);
    const quoted = tableText(row)
      .replaceAll(/^(?=.)/gm, "> - ")
      .replaceAll(/^> - (?!a)/gm, ">   ");
    fault(judge(side(fullRow, { ...lost, md: quoted })), short);
  });

  test("is not filled for a short row of another table or of plain text", () => {
    const wide = "a | b | c\n- | - | -\nd\n";
    for (const more of ["\nc\n", `\n${wide}`]) {
      fault(judge(side(fullRow, { ...lost, md: tableText("| c | |") + more })), false);
    }
  });

  test("is filled in as many rows as the text has too short", () => {
    const rowsOf = (...rows: DocumentNode[][]) =>
      doc(table([cell("table_header", text("a")), cell("table_header", text("b"))], ...rows));
    const short = [cell("table_cell", text("c"))];
    const full = [cell("table_cell", text("c")), cell("table_cell")];
    const md = tableText("c\n| c | |");
    const judged = (...rows: DocumentNode[][]) =>
      judge(side(rowsOf(full, full), { md, editor: { pm: rowsOf(...rows) } }));
    fault(judged(short, full), true);
    fault(judged(short, short), false);
  });
});

const against: { change: string; base: Side; head: Side; found: string[] }[] = [
  {
    change: "regression: the base stores the text right and the head does not",
    base: side(),
    head: side(read, { stored: other }),
    found: ["NEW reading"],
  },
  {
    change: "misread: the base refuses the text and the head stores another document",
    base: side(read, refused),
    head: side(read, { stored: other }),
    found: ["NEW reading"],
  },
  {
    change: "engine-tree regression: the base writes the editor's document right",
    base: side(read, { stored: other }),
    head: side(read, { stored: other, textStored: other }),
    found: ["HELD reading", "NEW server's text"],
  },
  {
    change: "newly refused",
    base: side(),
    head: side(read, refused),
    found: ["NEW refused", "NEW refused by Parse"],
  },
  {
    change: "newly refused by Parse alone",
    base: side(),
    head: side(read, {
      parsed: null,
      parseRefusal: "outside Proof schema: unsupported markdown block LinkReferenceDefinition",
    }),
    found: ["NEW refused by Parse"],
  },
  {
    change: "refused by Parse in the base too",
    base: side(read, { parsed: null, parseRefusal: "no" }),
    head: side(read, { parsed: null, parseRefusal: "no" }),
    found: ["HELD refused by Parse"],
  },
  {
    change: "newly stored, and refused by Parse in the base too",
    base: side(read, refused),
    head: side(read, { parsed: null, parseRefusal: "no" }),
    found: ["HELD refused by Parse"],
  },
  {
    change: "newly stored, and refused by Parse alone in the head",
    base: side(read, { ...refused, parsed: read, parseRefusal: "" }),
    head: side(read, { parsed: null, parseRefusal: "no" }),
    found: ["NEW refused by Parse"],
  },
  {
    change: "no answer of Parse, which is no refusal",
    base: side(),
    head: side(read, { parsed: null }),
    found: ["FOUND no answer from Parse"],
  },
  {
    change: "no answer of the server, which is no refusal",
    base: side(),
    head: side(read, { ...refused, refusal: "", parsed: read, parseRefusal: "" }),
    found: ["FOUND no answer from the server"],
  },
  {
    change: "a base with a document that cannot be printed",
    base: side(read, { ...refused, unprinted: ["display: no"] }),
    head: side(read, refused),
    found: ["FOUND no answer from the base's server"],
  },
  {
    change: "a base that gives no answer",
    base: side(read, { ...refused, refusal: "" }),
    head: side(),
    found: ["FOUND no answer from the base's server"],
  },
  {
    change: "no answer at either side: that is never held",
    base: side(read, { ...refused, shown: null }),
    head: side(read, { ...refused, shown: null }),
    found: ["FOUND no answer from the editor"],
  },
  {
    change: "newly refused by the writer",
    base: side(),
    head: side(read, { ...refused, refusesOwnText: true }),
    found: ["NEW refused for the server's own text", "NEW refused", "NEW refused by Parse"],
  },
  {
    change: "newly refused where the base read the text otherwise",
    base: side(read, { stored: other }),
    head: side(read, refused),
    found: ["NEW refused", "NEW refused by Parse"],
  },
  {
    change: "both refuse the text",
    base: side(read, refused),
    head: side(read, refused),
    found: [],
  },
  {
    change: "both have the same kind of fault",
    base: side(read, { stored: other }),
    head: side(read, { stored: doc(paragraph(text("c"))) }),
    found: ["HELD reading"],
  },
  {
    change: "a text that the base could not write and the head writes wrong",
    base: side(read, { text: null, textRefusal: "no", textStored: null, textEditor: null }),
    head: side(read, { textStored: other }),
    found: ["HELD server's text, which was: no text from the server"],
  },
  {
    change: "a text that the base wrote right and the head cannot write",
    base: side(),
    head: side(read, { text: null, textRefusal: "no", textStored: null, textEditor: null }),
    found: ["NEW no text from the server"],
  },
  {
    change: "the base loses a list's spacing and the head its words",
    base: side(doc(list(true)), { textStored: doc(list(false)) }),
    head: side(doc(list(true)), { textStored: doc(list(true, "b")) }),
    found: ["NEW server's text"],
  },
  {
    change: "the base loses a list's words and the head its spacing alone",
    base: side(doc(list(true)), { textStored: doc(list(true, "b")) }),
    head: side(doc(list(true)), { textStored: doc(list(false)) }),
    found: ["HELD server's spacing, which was: server's text"],
  },
  {
    change: "the head reads a text that the base misread, and its writers lose a part of it",
    base: side(other, { stored: read }),
    head: side(read, { textStored: other, written: wrote(read, { stored: other }) }),
    found: ["HELD server's text, which was: reading", "HELD editor's text, which was: reading"],
  },
  {
    change: "the head reads a text otherwise than the base, which read it right, and loses it",
    base: side(other),
    head: side(read, { textStored: other }),
    found: ["NEW server's text"],
  },
  {
    change: "another reader is wrong at the head than at the base",
    base: side(read, { version: other }),
    head: side(read, { stored: other }),
    found: ["NEW reading"],
  },
  {
    change: "an editor's text that the base refuses and the head reads otherwise",
    base: side(read, { written: wrote(read, { refusal: "no", stored: null }) }),
    head: side(read, { written: wrote(read, { stored: other }) }),
    found: ["HELD editor's text, which was: refused for the editor's text"],
  },
  {
    change: "an editor's text that the base reads right and the head refuses",
    base: side(),
    head: side(read, { written: wrote(read, { refusal: "no", stored: null }) }),
    found: ["NEW refused for the editor's text"],
  },
  {
    change: "the editor alone changed: each side is judged with its own editor",
    base: side(),
    head: side(read, { editor: { pm: other } }),
    found: [
      "NEW Parse's reading",
      "NEW reading",
      "NEW version",
      "NEW server's text",
      "NEW editor's text",
    ],
  },
  {
    change: "none, in a document of the page alone, which has no text for Parse",
    base: side(read, { doc: read, parsed: null, editor: null }),
    head: side(read, { doc: read, parsed: null, shown: null, display: null, version: null }),
    found: [],
  },
  {
    change:
      "the server keeps a line break of a page's document that both lost, the editor does not",
    base: ofPage(twoCodes("a\nb", "c\nd"), twoCodes("a b", "c d"), twoCodes("a b", "c d")),
    head: ofPage(twoCodes("a\nb", "c\nd"), twoCodes("a b", "c\nd"), twoCodes("a b", "c d")),
    found: ["HELD editor's text"],
  },
  {
    change:
      "the editor keeps a line break of a page's document that both lost, the server does not",
    base: ofPage(twoCodes("a\nb", "c\nd"), twoCodes("a b", "c d"), twoCodes("a b", "c d")),
    head: ofPage(twoCodes("a\nb", "c\nd"), twoCodes("a b", "c d"), twoCodes("a b", "c\nd")),
    found: ["HELD server's text"],
  },
  {
    change: "the server loses a mark of a page's document, of which both lost a line break alone",
    base: ofPage(twoCodes("a\nb", "c"), twoCodes("a b", "c"), twoCodes("a b", "c")),
    head: ofPage(
      twoCodes("a\nb", "c"),
      doc(paragraph(text("a b", "inlineCode"), text("-"), text("c"))),
      twoCodes("a b", "c")
    ),
    found: ["NEW server's text"],
  },
  {
    change: "both writers lose a mark of a page's document, which both kept",
    base: ofPage(bold, bold, bold),
    head: ofPage(bold, plain, plain),
    found: ["NEW server's text", "NEW editor's text"],
  },
  {
    change: "the server loses a mark of a page's document, which the editor lost before",
    base: ofPage(bold, bold, plain),
    head: ofPage(bold, plain, plain),
    found: ["NEW server's text", "HELD editor's text"],
  },
  {
    change: "none in a page's document of which both writers lose a mark",
    base: ofPage(bold, plain, plain),
    head: ofPage(bold, plain, plain),
    found: [],
  },
  {
    change: "both writers keep one of two line breaks of a page's document that both lost",
    base: ofPage(twoCodes("a\nb", "c\nd"), twoCodes("a b", "c d"), twoCodes("a b", "c d")),
    head: ofPage(twoCodes("a\nb", "c\nd"), twoCodes("a b", "c\nd"), twoCodes("a b", "c\nd")),
    found: [],
  },
  {
    change: "both writers stop keeping an empty paragraph of a page's document",
    base: ofPage(between, between, between),
    head: ofPage(between, beside, beside),
    found: [],
  },
  {
    change:
      "the editor writes right what it wrote wrong, and the server leaves out what it did before",
    base: side(between, { ...serverWrote(beside), written: wrote(other) }),
    head: side(between, serverWrote(beside)),
    found: ["HELD server's text, which was: editor's text"],
  },
  {
    change: "the editor writes right what it wrote wrong, and the server now loses a word",
    base: side(between, { ...serverWrote(beside), written: wrote(other) }),
    head: side(between, serverWrote(other)),
    found: ["NEW server's text"],
  },
  {
    change:
      "both read a mark that they did not read before, and the server alone does not write it",
    base: side(plain, { written: wrote(other) }),
    head: side(bold, serverWrote(plain)),
    found: ["NEW server's text"],
  },
  {
    change: "the editor keeps an empty paragraph that both left out, and the server does not",
    base: side(between, { ...serverWrote(beside), written: wrote(beside) }),
    head: side(between, serverWrote(beside)),
    found: ["NEW server's text"],
  },
  {
    change: "the head repairs the fault",
    base: side(read, { stored: other }),
    head: side(),
    found: [],
  },
];

describe("a change against its base", () => {
  test.each(against)("$change", ({ base, head, found }) => {
    const said = verdicts(head, base).map(
      ({ state, kind, before }) => `${state} ${kind}${before ? `, which was: ${before}` : ""}`
    );
    expect(said).toEqual(found);
  });

  test("with no base each fault is found, and none is new or held", () => {
    expect(verdicts(side(read, { stored: other }))).toEqual([{ state: "FOUND", kind: "reading" }]);
  });

  test("where the base's own editor did not read the text, no fault is held", () => {
    const wrong = side(read, { stored: other });
    expect(verdicts(wrong, { ...wrong, editor: null })).toEqual([
      { state: "FOUND", kind: "reading" },
    ]);
    expect(verdicts(side(read, refused), { ...side(), editor: null })).toEqual([
      { state: "NEW", kind: "refused" },
      { state: "NEW", kind: "refused by Parse" },
    ]);
  });
});

describe("the summary", () => {
  const long = side(read, { id: "long", md: "a long text\n", stored: other });
  const short = side(read, { id: "short", md: "b\n", stored: other });

  test("names the shortest text of a kind, counts the texts, and fails on a new fault", () => {
    const { lines, failed } = summarize(
      [
        { head: long, base: side() },
        { head: short, base: side() },
        { head: side(), base: side() },
      ],
      { failOnFound: false }
    );
    expect(failed).toBe(true);
    expect(lines).toContain("judged 3 texts, of which the server stores 3");
    expect(lines).toContain('NEW reading: 2 texts, the shortest "b\\n" (short)');
  });

  test("prints why the editor did not read the shortest text", () => {
    const head = side(read, { editor: { err: "Error: no such state" } });
    const { lines } = summarize([{ head, base: side() }], { failOnFound: false });
    const at = lines.findIndex((line) => line.startsWith("NEW no reading from the editor: 1 text"));
    expect(lines[at + 1]).toBe("  because: Error: no such state");
  });

  test("passes a fault that the base has too, and prints it as held", () => {
    const { lines, failed } = summarize([{ head: short, base: short }], { failOnFound: false });
    expect(failed).toBe(false);
    expect(lines).toContain('HELD reading: 1 text, the shortest "b\\n" (short)');
  });

  test("with no base fails on a fault only where it is asked to", () => {
    expect(summarize([{ head: short }], { failOnFound: false }).failed).toBe(false);
    expect(summarize([{ head: short }], { failOnFound: true }).failed).toBe(true);
    expect(summarize([{ head: side() }], { failOnFound: true }).failed).toBe(false);
  });

  test("with a base fails on each fault that is not held", () => {
    const base = { ...short, editor: null };
    expect(summarize([{ head: short, base }], { failOnFound: false }).failed).toBe(true);
  });

  test("counts changed bytes of texts that were right, and fails on none", () => {
    const base = side();
    const { lines, failed } = summarize([{ head: side(read, { text: "a\n\n" }), base }], {
      failOnFound: false,
    });
    expect(failed).toBe(false);
    const shortest = 'the shortest "a\\n" (one)';
    expect(lines).toContain(
      `REPORTED the server writes otherwise than the base: 1 text, ${shortest}`
    );
    expect(lines).toContain(
      `REPORTED the server no longer writes the text as it was sent: 1 text, ${shortest}`
    );
    expect(lines).toContain("REPORTED the server reads otherwise than the base: 0 texts");
  });

  test("fails where it judged no text, and where one reader gives a document for none", () => {
    expect(summarize([], { failOnFound: false }).failed).toBe(true);
    for (const head of [side(read, refused), side(read, { shown: { err: "no" } })]) {
      const { lines, failed } = summarize([{ head, base: head }], { failOnFound: false });
      expect(failed).toBe(true);
      expect(lines).toContain("FAILED: no text has a document from each reader");
    }
  });
});

type Row = Record<string, unknown>;

const answer = (id: string): Row => ({
  id,
  parsed: read,
  stored: read,
  render: "a\n",
  render_stored: read,
  display: read,
  display_version: read,
});

describe("the files of a run", () => {
  const files = (): Record<string, Row[]> => ({
    "corpus.jsonl": ["a", "b"].map((id) => ({ id, md: `${id}\n` })),
    "head/editor.jsonl": ["a", "b"].map((id) => ({ id, md: { pm: read } })),
    "head/shown.jsonl": ["a", "b"].map((id) => ({ id, md_readonly: { pm: read } })),
    "head/back.jsonl": ["a", "b"].map((id) => ({ id, render: { pm: read } })),
    "head/server.jsonl": ["a", "b"].map(answer),
    "head/written.jsonl": ["a", "b"].map((id) => ({ id, text: "a\n" })),
    "head/written/server.jsonl": [],
    "head/written/editor.jsonl": [],
    "base/server.jsonl": ["a", "b"].map(answer),
  });

  function run(changed: Record<string, Row[]> = {}, ...args: string[]) {
    const at = mkdtempSync(join(tmpdir(), "judge-"));
    try {
      for (const side of ["head/written", "base"]) mkdirSync(join(at, side), { recursive: true });
      for (const [path, rows] of Object.entries({ ...files(), ...changed })) {
        writeFileSync(join(at, path), rows.map((row) => `${JSON.stringify(row)}\n`).join(""));
      }
      const { exitCode, stdout, stderr } = Bun.spawnSync([
        process.execPath,
        join(import.meta.dir, "judge.ts"),
        ...args,
        at,
      ]);
      return { exitCode, out: stdout.toString() + stderr.toString() };
    } finally {
      rmSync(at, { recursive: true, force: true });
    }
  }

  test("pass where each side answers and both read alike", () => {
    const { exitCode, out } = run();
    expect(out).toContain("judged 2 texts, of which the server stores 2\n");
    expect(exitCode).toBe(0);
  });

  test("with --no-base are judged without the base's file", () => {
    expect(run({ "base/server.jsonl": [] }, "--no-base").exitCode).toBe(0);
    expect(run({ "base/server.jsonl": [] }).out).toContain("does not follow the texts at a");
  });

  const ends = (rows: Row[]) => [answer("a"), ...rows];
  const missing: {
    answer: string;
    changed: Record<string, Row[]>;
    says: string;
    withBase?: boolean;
  }[] = [
    {
      answer: "a document of the server's under another name",
      changed: { "head/server.jsonl": ends([{ ...answer("b"), stored: undefined, kept: read }]) },
      says: "FOUND no answer from the server: 1 text",
    },
    {
      answer: "the base's document",
      changed: { "base/server.jsonl": ends([{ id: "b", render: null }]) },
      says: "FOUND no answer from the base's server: 1 text",
      withBase: true,
    },
    {
      answer: "the display reading",
      changed: { "head/server.jsonl": ends([{ ...answer("b"), display: undefined }]) },
      says: "FOUND no answer from the server's display read: 1 text",
    },
    {
      answer: "the version reading",
      changed: { "head/server.jsonl": ends([{ ...answer("b"), display_version: undefined }]) },
      says: "FOUND no answer from the server's version read: 1 text",
    },
    {
      answer: "each reading of the read-only editor",
      changed: {
        "head/shown.jsonl": ["a", "b"].map((id) => ({ id, md_readonly: { err: "no" } })),
      },
      says: "FAILED: no text has a document from each reader",
    },
    {
      answer: "the editor's reading of the server's text",
      changed: {
        "head/back.jsonl": ["a", "b"].map((id) => ({ id, render: null })),
      },
      says: "FOUND no answer from the editor on the server's text: 2 texts",
    },
    {
      answer: "the server's answer on the editor's text",
      changed: {
        "head/written.jsonl": ["a\n", "*b*\n"].map((text, n) => ({ id: "ab"[n], text })),
        "head/written/server.jsonl": [{ id: "b", render: null }],
        "head/written/editor.jsonl": [{ id: "b", md: { pm: read } }],
      },
      says: "FOUND no answer on the editor's text: 1 text",
    },
    {
      answer: "the editor's answer on its own text",
      changed: {
        "head/written.jsonl": ["a\n", "*b*\n"].map((text, n) => ({ id: "ab"[n], text })),
        "head/written/server.jsonl": [answer("b")],
        "head/written/editor.jsonl": [{ id: "b", md: null }],
      },
      says: "FOUND no answer from the editor on its own text: 1 text",
    },
    {
      answer: "each stored text",
      changed: {
        "head/server.jsonl": ["a", "b"].map((id) => ({
          id,
          parse: "no",
          write: "no",
          render: null,
        })),
      },
      says: "FAILED: no text has a document from each reader",
    },
    {
      answer: "the last line",
      changed: { "head/server.jsonl": [answer("a")] },
      says: "does not follow the texts at b",
    },
    {
      answer: "the text of a further line",
      changed: { "head/editor.jsonl": ["a", "b", "c"].map((id) => ({ id, md: { pm: read } })) },
      says: "goes on after the last text",
    },
  ];

  test.each(missing)("fail where $answer is missing", ({ changed, says, withBase }) => {
    const { exitCode, out } = run(changed, ...(withBase ? [] : ["--no-base"]));
    expect(out).toContain(says);
    expect(exitCode).toBe(1);
  });
});

describe("the command line", () => {
  const right = { pm: read };
  const wrong = { pm: other };

  function run(
    texts: Record<
      string,
      {
        id?: string;
        doc?: DocumentNode;
        head: { pm: DocumentNode };
        base?: { pm: DocumentNode };
        wrote?: string;
      }
    >,
    ...args: string[]
  ) {
    const at = mkdtempSync(join(tmpdir(), "judge-"));
    const write = (path: string, keys: string[], line: (key: string) => object) =>
      writeFileSync(
        join(at, path),
        keys
          .map((key) => `${JSON.stringify({ id: texts[key].id ?? key, ...line(key) })}\n`)
          .join("")
      );
    const sideFiles = (path: string, ids: string[], reading: (id: string) => object) => {
      mkdirSync(join(at, path));
      write(`${path}/corpus.jsonl`, ids, (key) => ({ md: `${key}\n` }));
      write(`${path}/editor.jsonl`, ids, (id) => ({ md: reading(id) }));
      write(`${path}/shown.jsonl`, ids, (id) => ({ md_readonly: reading(id) }));
      write(`${path}/back.jsonl`, ids, () => ({ render: right }));
      write(`${path}/written.jsonl`, ids, (key) => ({ text: texts[key].wrote ?? "a\n" }));
      mkdirSync(join(at, path, "written"));
      const again = ids.filter((key) => texts[key].wrote);
      write(`${path}/written/editor.jsonl`, again, () => ({ md: wrong }));
      write(`${path}/written/server.jsonl`, again, () => ({ stored: other }));
      write(`${path}/server.jsonl`, ids, (key) => answer(texts[key].id ?? key));
    };
    try {
      const ids = Object.keys(texts);
      write("corpus.jsonl", ids, (key) => {
        const { doc } = texts[key];
        return doc ? { md: "", doc } : { md: `${key}\n` };
      });
      sideFiles("head", ids, (id) => texts[id].head);
      sideFiles("base", ids, () => right);
      const again = ids.filter((id) => texts[id].base);
      if (again.length > 0) sideFiles("base-read", again, (id) => texts[id].base ?? right);
      const { exitCode, stdout } = Bun.spawnSync(
        [process.execPath, join(import.meta.dir, "judge.ts"), ...args, at],
        { stderr: "inherit" }
      );
      const path = join(at, "report.jsonl");
      const report = existsSync(path) ? readFileSync(path, "utf8").split("\n") : [];
      return { exitCode, out: stdout.toString(), report };
    } finally {
      rmSync(at, { recursive: true, force: true });
    }
  }

  test("names the texts with a fault at the head, for the base's editor to read", () => {
    const { exitCode, out } = run({ a: { head: right }, b: { head: wrong } }, "--faults");
    expect(out).toBe('{"id":"b","md":"b\\n"}\n');
    expect(exitCode).toBe(0);
  });

  test("names each document of the page alone, for the base's editor to read", () => {
    const { exitCode, out } = run(
      { a: { head: right }, b: { doc: read, head: right } },
      "--faults"
    );
    expect(out).toBe(`${JSON.stringify({ id: "b", md: "", doc: read })}\n`);
    expect(exitCode).toBe(0);
  });

  test("holds a fault that the base's own editor shows too", () => {
    const { exitCode, out } = run({ a: { head: right }, b: { head: wrong, base: wrong } });
    expect(out).toContain("HELD reading: 1 text");
    expect(exitCode).toBe(0);
  });

  test("fails on a new fault beside one that the base has too", () => {
    const { exitCode, out, report } = run({
      b: { head: wrong, base: wrong },
      c: { head: wrong, base: right },
    });
    expect(out).toContain("HELD reading: 1 text");
    expect(out).toContain("NEW reading: 1 text");
    expect(exitCode).toBe(1);
    const found = report.slice(0, -1).map((line) => JSON.parse(line));
    expect(found.filter(({ kind }) => kind === "reading")).toMatchObject([
      { state: "HELD", head: { id: "b", stored: read }, base: { editor: wrong } },
      { state: "NEW", head: { id: "c", editor: wrong }, base: { editor: right } },
    ]);
  });

  test("reads the base's second reading for the text that it is of, where two texts share an id", () => {
    const { exitCode, out } = run({
      a: { id: "same", head: right },
      b: { id: "same", head: wrong, base: wrong },
    });
    expect(out).toContain("judged 2 texts");
    expect(out).toContain('HELD reading: 1 text, the shortest "b\\n"');
    expect(exitCode).toBe(0);
  });

  test("reads the editor's own text again only where the server writes another one", () => {
    const { exitCode, out } = run({ a: { head: right }, b: { head: right, wrote: "*a*\n" } });
    expect(out).toContain('FOUND editor\'s text: 1 text, the shortest "b\\n"');
    expect(exitCode).toBe(1);
  });

  test("with a base fails on a fault that the base's editor did not read", () => {
    expect(run({ b: { head: wrong } }).exitCode).toBe(1);
  });

  test("with no base fails on a fault only with --fail-on-main", () => {
    const { exitCode, out } = run({ b: { head: wrong } }, "--no-base");
    expect(out).toContain("FOUND reading: 1 text");
    expect(exitCode).toBe(0);
    expect(run({ b: { head: wrong } }, "--no-base", "--fail-on-main").exitCode).toBe(1);
  });
});
