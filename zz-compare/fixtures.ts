// Fixtures for the comparison's reading and classes, through the tool's own `classify`,
// `personCaret`, typing paths and editor side and the checkout's GFM parser, happy-dom and Proof
// editor: each row names the class or value it must get, with negative controls. Run from
// <root>/packages/proof-editor:
//   bun <tool>/fixtures.ts <root>
// It exits non-zero at the first row that does not hold.
import { strict as assert } from "node:assert";
import { dirname } from "node:path";
import {
  asTasks,
  type Block,
  checkedHtmlBlocks,
  HTML_PARAGRAPH,
  blocksAsTasks,
  definitionsOf,
  type GfmItem,
  keyCaretAt,
  type Leaf,
  htmlBlockValue,
  listBlocks,
  listItems,
  markdownLeaves,
  type MdNode,
  personCaret,
  sameBlocks,
  sameItems,
} from "./items.ts";
import {
  blankBeforeMarkerOnlyLines,
  classify,
  type Compared,
  FAILING,
  HELD_NO_OP,
  markerLinesUnderWords,
  NAMED,
  NO_OP_CHANGED,
  ownMarkerUnderWords,
  pathsDiffering,
  tabPaddedEmpty,
} from "./named.ts";
import {
  type CaseSpec,
  dimensionMatrix,
  DIMENSIONS,
  type ItemPlaces,
  editorPlace,
  itemPlaces,
  offsetOf,
  placeLabel,
  planSet,
  r7Offset,
  withPlaceholders,
} from "./cases.ts";
import { boxEmptySinkColumns, movedQuoteLinesAt, noOpOf, plainMoveAt, readBackRefusalAt } from "./noop.ts";
import { editorBlocks, editorItems, editorPlaceOf, loadEditor, type MarksEditor } from "./editor.ts";
import {
  holdsShapesAndPaths,
  newItemAbove,
  openTyping,
  type PathTyped,
  shapesAt,
  TYPING_PATHS,
  type TypingHelper,
  type TypingPath,
  typedStage,
  WORD_SHAPES,
} from "./typing.ts";

const root = process.argv[2];
if (root === undefined) throw new Error("usage: bun fixtures.ts <root>");
const tests = `${root}/packages/dispatch/web/src/__tests__`;
const parser = Bun.resolveSync("mdast-util-from-markdown", tests);
const { fromMarkdown } = await import(parser);
const { gfm } = await import(Bun.resolveSync("micromark-extension-gfm", tests));
const { gfmFromMarkdown } = await import(Bun.resolveSync("mdast-util-gfm", tests));
// The parser's own dependency, as run.ts resolves it: a checkout need not declare it itself.
const { decodeNamedCharacterReference } = await import(
  Bun.resolveSync("decode-named-character-reference", dirname(parser))
);
const isReference = (name: string) => decodeNamedCharacterReference(name) !== false;
const parse = (text: string): MdNode => fromMarkdown(text, { extensions: [gfm()], mdastExtensions: [gfmFromMarkdown()] });
const read = (text: string) => asTasks(listItems(text, parse(text)));
const readBlocks = (text: string) => blocksAsTasks(listBlocks(text, parse(text)));
const leaves = (text: string): Leaf[][] => {
  const tree = parse(text);
  const definitions = definitionsOf(tree);
  const out: Leaf[][] = [];
  const visit = (node: MdNode) => {
    if (node.type === "listItem") {
      const first = node.children?.[0];
      out.push(first?.type === "paragraph" ? markdownLeaves(text, first.children ?? [], definitions) : []);
    }
    for (const child of node.children ?? []) visit(child);
  };
  visit(tree);
  return out;
};

interface Fixture {
  readonly key?: Compared["key"];
  readonly scope?: Compared["scope"];
  readonly shape?: string;
  readonly afterTyping?: boolean;
  /** The text the key met; by default the box's text. */
  readonly beforeKey?: string;
  readonly box: string;
  readonly editor: string;
  readonly typedAt?: number;
  readonly beforeTyping?: Compared["beforeTyping"];
  readonly keyCaret?: Compared["keyCaret"];
  readonly atKey?: Compared["atKey"];
  readonly personCaret?: Compared["personCaret"];
  readonly typing?: Compared["typing"];
  readonly noOp?: Compared["noOp"];
  readonly refusedMove?: Compared["refusedMove"];
  readonly boxEmptySink?: Compared["boxEmptySink"];
  readonly newItemLine?: Compared["newItemLine"];
  readonly movedQuoteLines?: Compared["movedQuoteLines"];
  readonly docItems?: readonly GfmItem[];
  readonly docBlocks?: readonly Block[];
  readonly htmlReading?: Compared["htmlReading"];
  /** Markdown that reads as the editor's own document, its items and blocks; by default the
   *  editor's stored Markdown, a document the writer wrote as it is. */
  readonly document?: string;
  readonly boxTaken?: boolean;
  readonly editorTaken?: boolean;
}
const classOf = (fixture: Fixture) => {
  const documentMarkdown = fixture.document ?? fixture.editor;
  const docItems = fixture.docItems ?? read(documentMarkdown);
  return classify(
    {
      afterTyping: fixture.afterTyping ?? false,
      atKey: fixture.atKey,
      beforeKey: fixture.beforeKey ?? fixture.box,
      beforeTyping: fixture.beforeTyping,
      docItems,
      htmlReading: fixture.htmlReading,
      key: fixture.key ?? "Enter",
      keyCaret: fixture.keyCaret,
      leaves,
      noOp: fixture.noOp,
      refusedMove: fixture.refusedMove,
      boxEmptySink: fixture.boxEmptySink,
      newItemLine: fixture.newItemLine,
      movedQuoteLines: fixture.movedQuoteLines,
      parse,
      personCaret: fixture.personCaret,
      typing: fixture.typing,
      read,
      readBlocks,
      scope: fixture.scope ?? "caret",
      shape: fixture.shape ?? "fixture",
      textareaBlocks: readBlocks(fixture.box),
      textareaItems: read(fixture.box),
      textareaText: fixture.box,
      typedAt: fixture.typedAt ?? (fixture.box.includes("Zed") ? fixture.box.indexOf("Zed") : undefined),
    },
    {
      blocks: readBlocks(fixture.editor),
      document: { blocks: fixture.docBlocks ?? readBlocks(documentMarkdown), items: docItems },
      items: read(fixture.editor),
      markdown: fixture.editor,
    },
    fixture.boxTaken ?? true,
    fixture.editorTaken ?? true
  );
};

let rows = 0;
const want = (name: string, got: unknown, expected: unknown) => {
  assert.deepEqual(got, expected, `${name}: got ${JSON.stringify(got)}, want ${JSON.stringify(expected)}`);
  rows++;
  console.log(`PASS ${name}: ${JSON.stringify(got)}`);
};

const fencedCodeValue = (value: string) => `- Zed\n\n  \`\`\`\n${value.split("\n").map((line) => `  ${line}`).join("\n")}\n  \`\`\``;
for (const afterTyping of [false, true]) {
  want(
    `R2 code values keep their bytes ${afterTyping ? "after typing" : "after the key"}`,
    [" code", "code ", "co  de", "\tcode", "code\nmore", "code\n\nmore"].map((value) =>
      classOf({ afterTyping, box: fencedCodeValue(value), editor: fencedCodeValue(value.replace(/\s+/g, " ").trim()) })
    ),
    ["differs", "differs", "differs", "differs", "differs", "differs"]
  );
  want(
    `R2 identical code values agree ${afterTyping ? "after typing" : "after the key"}`,
    classOf({ afterTyping, box: fencedCodeValue(" \tcode\n\nmore "), editor: fencedCodeValue(" \tcode\n\nmore ") }),
    "same"
  );
}
for (const [box, editorMarkdown] of [
  ["9. a\n10. \n    -\tb\n\n             code", "9. a\n10. * b\n\n      ```\n      code\n      ```\n"],
  ["9. a\n10. \n    -\t    code", "9. a\n10.\n    *\n      ```\n         code\n      ```\n"],
] as const) {
  want(
    "R2 v37 changed code is rejected at the key and after typing",
    [false, true].map((afterTyping) => classOf({ afterTyping, box, editor: editorMarkdown })),
    ["differs", "differs"]
  );
}

for (const [box, editorMarkdown, before, caret] of [
  ["- Alpha\n- \n- **Zed**\n  - Bravo", "* Alpha\n*\n* * Bravo\n* Charlie", "- Alpha\n- \n- \n  - Bravo\n- Charlie", 13],
  ["- **Zed**- Bravo", "* * Bravo", "- - Bravo", 2],
] as const) {
  want(
    "T2 missing typed words do not excuse another lost item or a changed item structure",
    classOf({ afterTyping: true, box, editor: editorMarkdown, beforeTyping: { text: before, caret }, typing: { words: "**Zed**", path: "insert-text", pathDiffers: false } }),
    "differs"
  );
}
want(
  "T2 a textarea preserving every pre-typing item still reports the editor's lost typed words",
  classOf({ afterTyping: true, box: "- **Zed**\n  - Bravo", editor: "* * Bravo", beforeTyping: { text: "- \n  - Bravo", caret: 2 }, typing: { words: "**Zed**", path: "insert-text", pathDiffers: false } }),
  "editor-defect"
);
want(
  "T3 a missing reopened mark in the textarea is not the writer's lost mark",
  classOf({ box: "- **Bold**\n- \u00a0text", document: "- **Bold**\n- **&#xA0;text**", editor: "- **Bold**\n- **\u00a0text**", keyCaret: { blank: true, blankBefore: false, marks: ["strong"], marksBefore: ["strong"] } }),
  "differs"
);

const shiftedHtmlBox = "- [ ] Alpha\n- [ ] \n\n  Para\n- [ ] Charlie\n\n  <div>\n  literal\n  </div>";
const shiftedHtmlStored = "- [ ] Alpha\n- Para\n- [ ] Charlie\n\n  <div>\n  literal\n  </div>";
const shiftedHtmlDocument = readBlocks(shiftedHtmlBox).map(([kind, ...rest]): Block => [kind === "html" ? HTML_PARAGRAPH : kind, ...rest]);
const shiftedHtml = checkedHtmlBlocks(shiftedHtmlDocument, readBlocks(shiftedHtmlBox), readBlocks(shiftedHtmlStored));
want(
  "F1 stored HTML keeps its same place when an earlier later paragraph becomes first",
  [shiftedHtml.reading, classOf({ box: shiftedHtmlBox, editor: shiftedHtmlStored, document: shiftedHtmlBox, docBlocks: shiftedHtml.blocks, htmlReading: shiftedHtml.reading })],
  [{ admitted: 1, carried: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 0 }, "typed-after-blank-paragraph"]
);
want(
  "F1 a changed later HTML byte is not a shifted-block match",
  checkedHtmlBlocks(shiftedHtmlDocument, readBlocks(shiftedHtmlBox), readBlocks(shiftedHtmlStored.replace("literal", "other"))).reading,
  { admitted: 0, carried: 0, notHtmlOnly: 0, roundTripDiffers: 1, valueDiffers: 0 }
);
want(
  "F3 opening HTML indentation up to three columns is the same reading only after admission",
  [1, 2, 3, 4].map((width) => {
    const checked = checkedHtmlBlocks(
      [[HTML_PARAGRAPH, "<div>\n  literal\n</div>", null, 0, 0, 2]],
      [["html", `${" ".repeat(width)}<div>\n  literal\n</div>`, null, 0, 0, 2]],
      [["html", "<div>\n  literal\n</div>", null, 0, 0, 2]]
    );
    return checked.reading.admitted === 1 && sameBlocks(checked.blocks, checked.stored ?? []);
  }),
  [true, true, true, false]
);
want(
  "F3 later HTML indentation remains exact",
  sameBlocks([["html", "  <div>\n  literal\n</div>", null, 0, 0, 2]], [["html", "<div>\n literal\n</div>", null, 0, 0, 2]]),
  false
);

// 1. Blocks outside items' first paragraphs.
const rightZed = "- Alpha\n\nZed\n\n- Bravo";
const wrongZed = "- Alpha\n\n  Zed\n\n- Bravo";
want("1 the wrong Zed parent reads as the same items", JSON.stringify(read(wrongZed)) === JSON.stringify(read(rightZed)), true);
want("1 the wrong Zed parent differs by its blocks", classOf({ afterTyping: true, box: wrongZed, editor: rightZed, shape: "empty-middle" }), "differs");
want("1 the right Zed is same", classOf({ afterTyping: true, box: rightZed, editor: rightZed, shape: "empty-middle" }), "same");
const para = "- [ ] Alpha\n\n  Para\n- [x] Bravo\n- [ ] Charlie";
want("1 a lost Para differs", classOf({ box: para, editor: "- [ ] Alpha\n- [x] Bravo\n- [ ] Charlie\n" }), "differs");
want("1 a changed Para differs", classOf({ box: para, editor: para.replace("Para", "Pare") }), "differs");
want("1 a Para under another item differs", classOf({ box: para, editor: "- [ ] Alpha\n- [x] Bravo\n\n  Para\n- [ ] Charlie\n" }), "differs");
want("1 a Para with another mark differs", classOf({ box: para, editor: para.replace("Para", "**Para**") }), "differs");
want("1 a Para as a top-level paragraph differs", classOf({ box: para, editor: "- [ ] Alpha\n\nPara\n\n- [x] Bravo\n- [ ] Charlie\n" }), "differs");
// (3) typed-after-blank-paragraph keeps its one merge, and only it.
const joined = "- Alpha\n- Zed\n  Para\n- Bravo";
const split = "- Alpha\n- Zed\n\n  Para\n- Bravo\n";
want("1 typed-after-blank-paragraph: the one merge", classOf({ afterTyping: true, box: joined, editor: split }), "typed-after-blank-paragraph");
want("1 typed-after-blank-paragraph: Para lost", classOf({ afterTyping: true, box: joined, editor: "- Alpha\n- Zed\n- Bravo\n" }), "differs");
want("1 typed-after-blank-paragraph: Para changed", classOf({ afterTyping: true, box: joined, editor: split.replace("Para", "Pare") }), "differs");
want("1 typed-after-blank-paragraph: after Shift+Tab too", classOf({ afterTyping: true, box: joined, editor: split, key: "Shift-Tab" }), "typed-after-blank-paragraph");
want("1 typed-after-blank-paragraph: not after Tab", classOf({ afterTyping: true, box: joined, editor: split, key: "Tab" }), "differs");
// A task keeps the paragraph boundary under (3)'s task exception. The plain-item merge above
// cannot excuse a task that turns the later paragraph into the typed words' continuation.
want(
  "1 typed-after-blank-paragraph: a task must keep its later paragraph apart",
  classOf({ afterTyping: true, box: "- Alpha\n- [ ] Zed\n  Para\n- Bravo", editor: "- Alpha\n- [ ] Zed\n\n  Para\n- Bravo\n" }),
  "differs"
);
// A task's box alone over a blank line and paragraph is kept wherever it occurs in the text:
// the editor's writer drops that box and writes the paragraph as its first. This is (3), even
// when the key or words act on another item. The comparison must reject any other changed block.
const boxKept = "- [ ] Zero\n  - [ ] Alpha\n  - \n  - [x] \n\n    more\n- [x] Bravo";
const boxKeptStored = "- [ ] Zero\n  - [ ] Alpha\n  - \n  - more\n- [x] Bravo\n";
for (const key of ["Enter", "Tab", "Shift-Tab"] as const) {
  want(`1 typed-after-blank-paragraph: the kept box after ${key}`, classOf({ box: boxKept, editor: boxKeptStored, docItems: read(boxKept), key }), "typed-after-blank-paragraph");
}
want("1 typed-after-blank-paragraph: the kept box after words in another item", classOf({ box: boxKept.replace("Alpha", "AlphaZed"), editor: boxKeptStored.replace("Alpha", "AlphaZed"), docItems: read(boxKept.replace("Alpha", "AlphaZed")), afterTyping: true }), "typed-after-blank-paragraph");
want("1 typed-after-blank-paragraph: the kept box, more lost", classOf({ box: boxKept, editor: "- [ ] Zero\n  - [ ] Alpha\n  - \n  - \n- [x] Bravo\n" }), "differs");
want("1 typed-after-blank-paragraph: the kept box, more changed", classOf({ box: boxKept, editor: boxKeptStored.replace("more", "mare") }), "differs");
want("1 typed-after-blank-paragraph: an uppercase box stays words", classOf({ box: boxKept.replace("[x] \n", "[X] \n"), editor: boxKeptStored }), "differs");
const boxKeptPlain = "- [ ] Zero\n  - [ ] Alpha\n  - \n  - \n\n    more\n- [x] Bravo";
want("1 typed-after-blank-paragraph: a non-task item at the key", classOf({ box: boxKeptPlain, editor: boxKeptStored }), "differs");
for (const [name, block, stored] of [
  ["heading", "    # Head", "  - # Head"],
  ["fence", "    ```\n    x\n    ```", "  - ```\n    x\n    ```"],
  ["html", "    <div>x</div>", "  - <div>x</div>"],
  ["break", "    ***", "  - ***"],
  ["table", "    | a |\n    | - |", "  - | a |\n    | - |"],
  ["setext", "    Head\n    ===", "  - Head\n    ==="],
] as const) {
  want(`1 typed-after-blank-paragraph: a ${name} never takes the paragraph exception`, classOf({ box: `- [ ] Zero\n  - [x] \n\n${block}\n- [x] Bravo`, editor: `- [ ] Zero\n${stored}\n- [x] Bravo\n` }) === "typed-after-blank-paragraph", false);
}
const literalBox = "~~~\n- [ ] \n\n  more\n~~~";
want("1 typed-after-blank-paragraph: no kept box inside literal code", classOf({ box: literalBox, editor: "~~~\n- more\n~~~\n" }), "differs");
want("1 typed-after-blank-paragraph: two kept boxes", classOf({ box: "- [ ] \n\n  Para\n- [x] \n\n  more", editor: "- Para\n- more\n", docItems: read("- [ ] \n\n  Para\n- [x] \n\n  more") }), "typed-after-blank-paragraph");
want("1 typed-after-blank-paragraph: a real task cannot excuse changed literal code", classOf({ box: `${boxKept}\n\n${literalBox}`, editor: `${boxKeptStored}\n~~~\n- more\n~~~\n` }), "differs");
const boxKeptOpen = boxKept.replace("  - [x] \n", "  - [ ] \n");
want("1 typed-after-blank-paragraph: the kept `[ ]`", classOf({ box: boxKeptOpen, editor: boxKeptStored, docItems: read(boxKeptOpen) }), "typed-after-blank-paragraph");
const boxKeptQuoted = "> - [ ] Zero\n>   - [ ] Alpha\n>   - \n>   - [x] \n>\n>     more\n> - [x] Bravo";
want(
  "1 typed-after-blank-paragraph: the kept box quoted",
  classOf({ box: boxKeptQuoted, editor: "> - [ ] Zero\n>   - [ ] Alpha\n>   - \n>   - more\n> - [x] Bravo\n", docItems: read(boxKeptQuoted) }),
  "typed-after-blank-paragraph"
);
// The same kept box can stand beside an empty task the key made elsewhere, which Markdown also
// writes without its box. This stays (3) only where the editor's document holds both tasks and
// every word, item, depth and block still reads alike after the kept-box edit.
const keptWithNew = "- [ ] Zero\n- [ ] \n  - [x]\n\n    more\n- [ ] Bravo";
const keptWithNewStored = "- [ ] Zero\n- - more\n- [ ] Bravo\n";
want("1 typed-after-blank-paragraph: the kept box beside a new empty task", classOf({ box: keptWithNew, editor: keptWithNewStored, docItems: read(keptWithNew) }), "typed-after-blank-paragraph");
const keptWithNewTyped = "- [ ] \n- [ ] ZedZero\n  - [x]\n\n    more\n- [ ] Bravo";
want(
  "1 typed-after-blank-paragraph: the kept box beside a new empty task, typed",
  classOf({ afterTyping: true, box: keptWithNewTyped, editor: "- \n- [ ] ZedZero\n  - more\n- [ ] Bravo\n", docItems: read(keptWithNewTyped) }),
  "typed-after-blank-paragraph"
);
for (const [name, fixture] of [
  ["the document lacks the tasks", { box: keptWithNew, editor: keptWithNewStored }],
  ["a later word changes", { box: keptWithNew, editor: keptWithNewStored.replace("more", "mare"), docItems: read(keptWithNew) }],
  ["a depth changes", { box: keptWithNew, editor: "- [ ] Zero\n- \n- more\n- [ ] Bravo\n", docItems: read(keptWithNew) }],
  ["an item is added", { box: keptWithNew, editor: `${keptWithNewStored}- Extra\n`, docItems: read(keptWithNew) }],
  ["an uppercase box is words", { box: keptWithNew.replace("[x]", "[X]"), editor: keptWithNewStored, docItems: read(keptWithNew) }],
] as const) {
  want(`1 typed-after-blank-paragraph: no kept box beside a new task when ${name}`, classOf(fixture) === "typed-after-blank-paragraph", false);
}

const d1Kept = "- [x]\n\n  more";
const d1Stored = "- more\n";
for (const [name, box, stored, snapshot, expected] of [
  ["snapshot holds the kept box", d1Kept, d1Stored, read(d1Kept), "typed-after-blank-paragraph"],
  ["snapshot has no task", d1Kept, d1Stored, read("- more"), "differs"],
  ["snapshot task unchecked, textarea checked", d1Kept, d1Stored, [["", null, 1, false]], "differs"],
  ["snapshot corrupt", d1Kept, d1Stored, [["CORRUPTED", null, 9, null]], "differs"],
  ["snapshot missing", d1Kept, d1Stored, [], "differs"],
  ["new item plain in textarea, unchecked task in snapshot", "- \n- [x] \n\n  more", "- \n- more\n", [["", null, 1, false], ["", null, 1, true]], "differs"],
  ["new unchecked task and kept checked task", "- [ ] \n- [x] \n\n  more", "- \n- more\n", [["", null, 1, false], ["", null, 1, true]], "typed-after-blank-paragraph"],
  ["new task lost from snapshot", "- [ ] \n- [x] \n\n  more", "- \n- more\n", [["", null, 1, true]], "differs"],
] as const) {
  want(`D1 ${name}`, classOf({ box, editor: stored, document: box, docItems: snapshot }), expected);
}
for (const [box, stored, snapshot] of [
  ["- [ ] Zed\n- [x] \n\n  more", "- [ ] Zed\n- more\n", [["Zed", null, 1, false], ["", null, 1, true]]],
  ["- Zed\n- [x] \n\n  more", "- [ ] Zed\n- more\n", [["Zed", null, 1, false], ["", null, 1, true]]],
] as const) {
  want(`D1 typed new-item task state ${JSON.stringify(box)}`, classOf({ afterTyping: true, box, editor: stored, document: box, docItems: snapshot }), box.startsWith("- [ ]") ? "typed-after-blank-paragraph" : "differs");
}
// (1) box-only excuses the box, not an unrelated later block.
const boxed = "- [ ] \n- [x] Bravo\n\n  Para";
want("1 box-only with the same later block", classOf({ box: boxed, editor: "- \n- [x] Bravo\n\n  Para\n" }), "box-only");
want("1 box-only with a changed later block", classOf({ box: boxed, editor: "- \n- [x] Bravo\n\n  Pare\n" }), "differs");

// 2. Taken parity, and difference (2): spacing and the two readings of marker chains under words
//    (spec v72), including a key on a later item of the list where the box reads the empty item.
const flat = "- Alpha\n- Bravo\n- Charlie";
want("2 flat Tab selection, only the editor took the key", classOf({ box: flat, boxTaken: false, editor: flat, key: "Tab", scope: "selection" }), "taken-differs");
want("2 flat Tab caret, only the editor took the key", classOf({ box: flat, boxTaken: false, editor: flat, key: "Tab" }), "taken-differs");
want(
  "2 flat Tab caret typed, only the editor took the key",
  classOf({ afterTyping: true, box: "- Alpha\n- BrZedavo\n- Charlie", boxTaken: false, editor: "- Alpha\n- BrZedavo\n- Charlie", key: "Tab" }),
  "taken-differs"
);
want(
  "2 a box-only difference where only one box took the key",
  classOf({ box: "- [ ] \n- [x] Bravo", boxTaken: false, editor: "- \n- [x] Bravo\n" }),
  "differs"
);
const stacked = "- Alpha\n  - - \n- Charlie";
want("2 tab-empty-under-words: the stacked markers", classOf({ box: stacked, editor: "* Alpha\n\n  *\n    *\n* Charlie\n", key: "Tab" }), "tab-empty-under-words");
want(
  "2 tab-empty-under-words: no marker-only line to space",
  classOf({ box: "- Alpha\n  - Bravo\n- Charlie", editor: "- Alpha\n- Bravo\n- Charlie\n", key: "Tab" }),
  "differs"
);
// A line holding only the item's own marker directly under its words, as the box was loaded with
// it: CommonMark and the editor read it as words of the item above (`-` as a heading underline),
// the box as the empty item Tab writes there. A key on that line or on the item above, and words
// typed on either, act on those two readings, and (2) takes them where every word of the text and
// every typed word is in both boxes: the box's empty item where the editor keeps the marker as a
// word of Alpha, beside an empty item of the editor's own, or as the words of the editor's new
// item; an item numbered 2 that Tab put after the empty `1.`, which Markdown reads as Alpha's
// words; `Zed` typed in the box's empty item where the editor types it into Alpha's words; and
// keys on Alpha's line where the editor holds Alpha as a heading. The editor's Markdown is the
// stand-in's.
const ownStar = "* Alpha\n  *\n* Charlie";
const ownDash = "- Alpha\n  -\n- Charlie";
const ownStarLifted = { box: "* Alpha\n*\n* Charlie", editor: "* Alpha \\*\n* Charlie\n", key: "Shift-Tab" } as const;
want("2 tab-empty-under-words: Shift+Tab lifts the box's empty `*`, a word of Alpha in the editor", classOf({ ...ownStarLifted, beforeKey: ownStar }), "tab-empty-under-words");
want(
  "2 tab-empty-under-words: the newline key at the `*` line's end lifts the box's empty item, the editor starts its own",
  classOf({ beforeKey: ownStar, box: "* Alpha\n* \n* Charlie", editor: "* Alpha \\*\n*\n* Charlie\n" }),
  "tab-empty-under-words"
);
want(
  "2 tab-empty-under-words: the newline key at the `*` line's start, the editor's new item holding `*` as its words",
  classOf({ beforeKey: ownStar, box: "* Alpha\n* \n* Charlie", editor: "* Alpha \n* \\*\n* Charlie\n" }),
  "tab-empty-under-words"
);
want(
  "2 tab-empty-under-words: Tab puts Charlie after the empty `1.` as 2, which Markdown reads as Alpha's words",
  classOf({
    beforeKey: "1. Alpha\n   1.\n2. Charlie",
    box: "1. Alpha\n   1.\n   2. Charlie",
    editor: "1. Alpha 1.\n   1. Charlie\n",
    key: "Tab",
    scope: "selection",
  }),
  "tab-empty-under-words"
);
want(
  "2 tab-empty-under-words: a `-` line the editor reads as a heading underline under Alpha",
  classOf({ beforeKey: ownDash, box: "- Alpha\n-\n- Charlie", editor: "* ## Alpha\n* Charlie\n", key: "Shift-Tab" }),
  "tab-empty-under-words"
);
const ownStarTyped = { afterTyping: true, beforeKey: ownStar, editor: "* Alpha Zed\\*\n* Charlie\n", key: "Shift-Tab" } as const;
want(
  "2 tab-empty-under-words: `Zed` typed in the empty item Shift+Tab lifted, typed into Alpha's words in the editor",
  classOf({ ...ownStarTyped, box: "* Alpha\n* Zed\n* Charlie" }),
  "tab-empty-under-words"
);
want(
  "2 tab-empty-under-words: the same in the empty item Tab left under Alpha",
  classOf({ ...ownStarTyped, box: "* Alpha\n  * Zed\n* Charlie", key: "Tab" }),
  "tab-empty-under-words"
);
const ownDashTyped = { afterTyping: true, beforeKey: ownDash, key: "Tab" } as const;
want(
  "2 tab-empty-under-words: `Zed` typed after Alpha in the box, before the heading Alpha in the editor",
  classOf({ ...ownDashTyped, box: "- AlphaZed\n  -\n- Charlie", editor: "* Zed\n  ## Alpha\n* Charlie\n" }),
  "tab-empty-under-words"
);
want(
  "2 the same with Charlie lost from the editor: differs",
  classOf({ ...ownDashTyped, box: "- AlphaZed\n  -\n- Charlie", editor: "* Zed\n  ## Alpha\n" }),
  "differs"
);
want(
  "2 `Zed` typed into the box's empty item with Charlie's words lost from the box, its marker kept: differs",
  classOf({ afterTyping: true, beforeKey: ownStar, box: "* Alpha\n* Zed\n* ", editor: "* Alpha \\*\n* Zed\n* Charlie\n" }),
  "differs"
);
want(
  "2 `*Zed`, words typed right after the bare `*` the box lifted, which turn it into a word: differs",
  classOf({ ...ownStarTyped, box: "* Alpha\n*Zed\n* Charlie" }),
  "differs"
);
want(
  "2 Shift+Tab lifting Charlie too: differs",
  classOf({ ...ownStarLifted, beforeKey: ownStar, box: "* Alpha\n*\n  * Charlie" }),
  "differs"
);
want(
  "2 G1: a marker that is not the item's own, `*` under `-`, is still (2)'s line",
  classOf({ beforeKey: "- Alpha\n  *\n- Charlie", box: "- Alpha\n*\n- Charlie", editor: "* Alpha \\*\n* Charlie\n", key: "Shift-Tab" }),
  "tab-empty-under-words"
);
want(
  "2 the `*` line an item already in the text the key met: differs",
  classOf({ ...ownStarLifted, beforeKey: "* Alpha\n*\n* Charlie" }),
  "differs"
);
const d2Fence = "- Alpha-x\n  ```\n  -\n  ```\n- Charlie";
const d2Html = "- Alpha-x\n  <div>\n  -\n  </div>\n- Charlie";
const d2Split = (text: string) => text.replace("- Alpha-x\n", "- Alpha\n- x\n");
want("D2 approved own-marker chain stays accepted", classOf({ beforeKey: ownStar, ...ownStarLifted }), "tab-empty-under-words");
for (const [name, text] of [
  ["fenced", d2Fence],
  ["HTML", d2Html],
  ["no marker in fence", d2Fence.replace("  -\n", "  x\n")],
  ["tilde fence", d2Fence.replaceAll("```", "~~~")],
  ["unclosed fence", "- Alpha-x\n  ```\n  -\n- Charlie"],
  ["indented code", "- Alpha-x\n\n      -\n- Charlie"],
  ["HTML type 1", "- Alpha-x\n  <script>\n  -\n  </script>\n- Charlie"],
  ["HTML type 2", "- Alpha-x\n  <!--\n  -\n  -->\n- Charlie"],
  ["HTML type 3", "- Alpha-x\n  <?x\n  -\n  ?>\n- Charlie"],
  ["HTML type 4", "- Alpha-x\n  <!DOCTYPE\n  -\n  >\n- Charlie"],
  ["HTML type 5", "- Alpha-x\n  <![CDATA[\n  -\n  ]]>\n- Charlie"],
  ["HTML type 7", "- Alpha-x\n\n  <custom>\n  -\n  </custom>\n- Charlie"],
  ["heading boundary", "- Alpha-x\n  # Heading\n  +\n- Charlie"],
] as const) {
  want(`D2 ${name}: no marker chain`, markerLinesUnderWords(text, parse).length, 0);
  want(`D2 ${name}: wrong split not excused`, classOf({ beforeKey: text, box: d2Split(text), editor: text, key: "Tab" }), "differs");
}
want("2 after typing with `Zed` in neither box: differs", classOf({ ...ownStarLifted, afterTyping: true, beforeKey: ownStar }), "differs");
// Tab over the empty item and Bravo's words in `- Alpha` / `-` / blank / `  - Bravo` / blank /
// `  Para`: the editor puts both under Alpha. A box that writes the empty item right under Alpha's
// words and keeps Bravo at the first level differs, though (2) puts a blank line before that empty
// item: Bravo's depth still differs. The same box with Bravo under Alpha too is (2).
const siblingText = "- Alpha\n-\n\n  - Bravo\n\n  Para";
const siblingEditor = "* Alpha\n\n  *\n  * Bravo\n\nPara\n";
const siblingTab = (box: string) => classOf({ beforeKey: siblingText, box, editor: siblingEditor, key: "Tab", scope: "selection" });
want("2 the empty item under Alpha's words, Bravo kept at the first level: differs", siblingTab("- Alpha\n  - \n\n- Bravo\n\nPara"), "differs");
want("2 the empty item and Bravo under Alpha's words: tab-empty-under-words", siblingTab("- Alpha\n  - \n  - Bravo\n\nPara"), "tab-empty-under-words");
// Spec v72's gate-failure triage: for each tool fix, a case it must now pass, with the box and
// editor results that run recorded; then the (B) box defects, which must still fail with their
// recorded box results, and word-loss controls.
const typedKeys = { path: "keys", pathDiffers: false, words: "Zed" } as const;
const lazyPlus = "- Alpha\n  +\n- Charlie";
want(
  "2 G1: a lazy `+` under Alpha's words is (2)'s line: Enter at Alpha's end (71005), Shift+Tab on it (92779) and over Alpha and it (71055)",
  [
    classOf({ beforeKey: lazyPlus, box: "- Alpha\n- \n  +\n- Charlie", editor: "- Alpha\n- &#32;\\+\n- Charlie\n" }),
    classOf({ beforeKey: lazyPlus, box: "- Alpha\n+ \n- Charlie", editor: "- Alpha +\n- Charlie\n", key: "Shift-Tab" }),
    classOf({ beforeKey: lazyPlus, box: "- Alpha\n+\n- Charlie", editor: "- Alpha +\n- Charlie\n", key: "Shift-Tab", scope: "selection" }),
  ],
  ["tab-empty-under-words", "tab-empty-under-words", "tab-empty-under-words"]
);
want(
  "2 G1 boundary: two different markers still form a chain under the S2 test",
  classOf({ beforeKey: "- Alpha\n  + -\n- Charlie", box: "- Alpha\n+ -\n- Charlie", editor: "- Alpha + -\n- Charlie\n", key: "Shift-Tab" }),
  "tab-empty-under-words"
);
const lazyTyped = { afterTyping: true, beforeKey: lazyPlus, beforeTyping: { caret: 10, text: "- Alpha\n+ \n- Charlie" }, scope: "mid-line", typing: typedKeys } as const;
want(
  "2 G1 typed (92775), and its word-loss controls: Zed lost from the box, Zed lost from the editor, Charlie lost from the box",
  [
    classOf({ ...lazyTyped, box: "- Alpha\n+ Zed\n- Charlie", editor: "- Alpha&#32;\n- Zed+\n- Charlie\n" }),
    classOf({ ...lazyTyped, box: "- Alpha\n+ \n- Charlie", editor: "- Alpha&#32;\n- Zed+\n- Charlie\n" }),
    classOf({ ...lazyTyped, box: "- Alpha\n+ Zed\n- Charlie", editor: "- Alpha&#32;\n- \\+\n- Charlie\n" }),
    classOf({ ...lazyTyped, box: "- Alpha\n+ Zed\n- ", editor: "- Alpha&#32;\n- Zed+\n- Charlie\n" }),
  ],
  ["tab-empty-under-words", "differs", "editor-defect", "differs"]
);
const oneBefore = "1. Alpha\n   1.\n2. Charlie";
const oneTyped = { afterTyping: true, beforeKey: oneBefore, key: "Tab", typing: typedKeys } as const;
want(
  "2 G2 and G3: Zed splitting Charlie (75364) and before Charlie (75361) stays in Charlie's own item",
  [
    classOf({ ...oneTyped, beforeTyping: { caret: 24, text: "1. Alpha\n   1.\n   2. Charlie" }, box: "1. Alpha\n   1.\n   2. ChaZedrlie", editor: "1. Alpha 1.\n   1. ChaZedrlie\n" }),
    classOf({ ...oneTyped, beforeTyping: { caret: 21, text: "1. Alpha\n   1.\n   2. Charlie" }, box: "1. Alpha\n   1.\n   2. ZedCharlie", editor: "1. Alpha 1.\n   1. ZedCharlie\n" }),
  ],
  ["tab-empty-under-words", "tab-empty-under-words"]
);
want(
  "2 G2's separate typed-word check: Zed in the box only, Charlie kept",
  classOf({ ...oneTyped, beforeTyping: { caret: 21, text: "1. Alpha\n   1.\n   2. Charlie" }, box: "1. Alpha\n   1.\n   2. ZedCharlie", editor: "1. Alpha 1.\n   1. Charlie\n" }),
  "editor-defect"
);
// The editor-defect above is the old typed-word rule only: the textarea holds the typed Zed and
// the stored Markdown has no Zed. Difference (2) never names it; without typing, that rule is
// off and the same boxes differ. A textarea that loses a typed word fails in each (2) shape.
want(
  "2 marker-chain word loss: editor loss without typing differs; textarea loss in Tab on Alpha's sibling and on a later v72 item differs",
  [
    classOf({ afterTyping: true, beforeKey: oneBefore, key: "Tab", beforeTyping: { caret: 21, text: "1. Alpha\n   1.\n   2. Charlie" }, box: "1. Alpha\n   1.\n   2. ZedCharlie", editor: "1. Alpha 1.\n   1. Charlie\n" }),
    classOf({ ...oneTyped, beforeTyping: { caret: 21, text: "1. Alpha\n   1.\n   2. Charlie" }, box: "1. Alpha\n   1.\n   2. Charlie", editor: "1. Alpha 1.\n   1. ZedCharlie\n" }),
    classOf({ afterTyping: true, beforeKey: "- Alpha\n  -\t\n  - Charlie", key: "Tab", typing: typedKeys, beforeTyping: { caret: 19, text: "- Alpha\n  -\t\n    - Charlie" }, box: "- Alpha\n  -\t\n    - Charlie", editor: "- ## Alpha\n  - ZedCharlie\n" }),
  ],
  ["differs", "differs", "differs"]
);
const keptZedDocument = "1. Alpha\n   1.\n   2. ZedCharlie";
want(
  "2 editor word loss uses the pre-existing document condition, not G1: the document keeps Zed, the stored Markdown loses it, even without a typed-stage exception",
  [
    classOf({ beforeKey: oneBefore, box: keptZedDocument, document: keptZedDocument, editor: "1. Alpha 1.\n   1. Charlie\n", key: "Tab" }),
    classOf({ beforeKey: oneBefore, box: keptZedDocument, editor: "1. Alpha 1.\n   1. Charlie\n", key: "Tab" }),
  ],
  ["editor-defect", "differs"]
);
const tabSibling = "1. Alpha\n   1.\t\n   1. Charlie";
want(
  "2 G3: Enter on Charlie followed by Zed in Charlie (P6, 96749) leaves Charlie outside the run",
  classOf({
    afterTyping: true, beforeKey: tabSibling,
    beforeTyping: { caret: 29, text: "1. Alpha\n   1.\t\n   1. \n   2. Charlie" },
    box: "1. Alpha\n   1.\t\n   1. \n   2. ZedCharlie",
    editor: "1. Alpha 1.\n\n   1. \n   2. ZedCharlie\n",
    scope: "mid-line", typing: typedKeys,
  }),
  "tab-empty-under-words"
);
want(
  "2 G4 and G5: Shift+Tab on the `1.\\t` line (96968), Charlie's empty parent the run's place; Enter at Alpha's end (96743), no blank line before the new `2. ` CommonMark already reads",
  [
    classOf({ beforeKey: tabSibling, box: "1. Alpha\n1.\t\n   1. Charlie", editor: "1. Alpha 1.\n   1. Charlie\n", key: "Shift-Tab" }),
    classOf({ beforeKey: tabSibling, box: "1. Alpha\n2. \n   1.\t\n   1. Charlie", editor: "1. Alpha\n2. &#32;1\\.\n   1. Charlie\n" }),
  ],
  ["tab-empty-under-words", "tab-empty-under-words"]
);
const removedAtKey = { editorMarkdown: "1. Alpha 1.\n2. 1. Charlie\n", textareaText: "1. Alpha\n\n   \n\n   1. Charlie" };
want(
  "2 G6 and G7: Enter on the `1.\\t` line removes its marker (96965), and Zed typed there is a paragraph of the run",
  [
    classOf({ atKey: removedAtKey, beforeKey: tabSibling, box: removedAtKey.textareaText, editor: removedAtKey.editorMarkdown, scope: "mid-line" }),
    classOf({ afterTyping: true, atKey: removedAtKey, beforeKey: tabSibling, beforeTyping: { caret: 13, text: removedAtKey.textareaText }, box: "1. Alpha\n\n   Zed\n\n   1. Charlie", editor: "1. Alpha 1.\n2. Zed\n   1. Charlie\n", scope: "mid-line", typing: typedKeys }),
  ],
  ["tab-empty-under-words", "tab-empty-under-words"]
);
want(
  "2 G6 only for the box's own newline key on that line: the same texts under Tab differ",
  classOf({ beforeKey: tabSibling, box: removedAtKey.textareaText, editor: removedAtKey.editorMarkdown, key: "Tab" }),
  "differs"
);
const paddedPara = "- Alpha\n  -    \n\n    Para";
want(
  "2 G7': Shift+Tab lifts the padded empty item, which adopts Para as its words (96595); the same texts under Tab differ",
  [
    classOf({ beforeKey: paddedPara, box: "- Alpha\n-    \n    Para", editor: "- ## Alpha\n\n  Para\n", key: "Shift-Tab" }),
    classOf({ beforeKey: paddedPara, box: "- Alpha\n-    \n    Para", editor: "- ## Alpha\n\n  Para\n", key: "Tab" }),
  ],
  ["tab-empty-under-words", "differs"]
);
const nestedPlus = { afterTyping: true, beforeKey: "- Alpha\n  - Bravo\n    +\n- Charlie", beforeTyping: { caret: 22, text: "- Alpha\n  - Bravo\n  + \n- Charlie" }, key: "Shift-Tab", typing: typedKeys } as const;
want(
  "2 G8, spec v72's reading (b): Shift+Tab on the `+` line under Bravo, the editor lifting Bravo (92889); not over a selection",
  [
    classOf({ beforeKey: nestedPlus.beforeKey, box: nestedPlus.beforeTyping.text, editor: "- Alpha\n- Bravo +\n- Charlie\n", key: "Shift-Tab" }),
    classOf({ ...nestedPlus, box: "- Alpha\n  - Bravo\n  + Zed\n- Charlie", editor: "- Alpha\n- Bravo Zed+\n- Charlie\n" }),
    classOf({ ...nestedPlus, box: "- Alpha\n  - Bravo\n  + Zed\n- Charlie", editor: "- Alpha\n- Bravo Zed+\n- Charlie\n", scope: "selection" }),
  ],
  ["tab-empty-under-words", "tab-empty-under-words", "differs"]
);
const tabPadded = "- Alpha\n  -\t\n  - Charlie";
want(
  "2 P4a, spec v72: Tab on Charlie nests it under the box's empty item, which reads as the editor's unchanged document (96700); a lost word or a moved empty item still differs",
  [
    classOf({ beforeKey: tabPadded, box: "- Alpha\n  -\t\n    - Charlie", editor: "- ## Alpha\n  - Charlie\n", key: "Tab" }),
    classOf({ beforeKey: tabPadded, box: "- Alpha\n  -\t\n    - ", editor: "- ## Alpha\n  - Charlie\n", key: "Tab" }),
    classOf({ beforeKey: tabPadded, box: "- Alpha\n      -\t\n    - Charlie", editor: "- ## Alpha\n  - Charlie\n", key: "Tab" }),
  ],
  ["same", "differs", "differs"]
);
want(
  "2 spec v72 later-item boundary: Tab on Charlie must not also move Delta",
  classOf({
    beforeKey: `${tabPadded}\n- Delta`,
    box: "- Alpha\n  -\t\n    - Charlie\n  - Delta",
    editor: "- ## Alpha\n  - Charlie\n- Delta\n",
    key: "Tab",
  }),
  "differs"
);
want(
  "2 (B) box defects stay failures: Charlie at the padding's end (P4b 96068), a selection nesting it there (P5 96776), Zed typed against `[x]` (group 5, 88010)",
  [
    classOf({ beforeKey: "- Alpha\n  -    \n  - Charlie", box: "- Alpha\n  -    \n       - Charlie", editor: "- ## Alpha\n  - Charlie\n", key: "Tab" }),
    classOf({ beforeKey: tabSibling, box: "1. Alpha\n   1.\t\n        1. Charlie", editor: "1. Alpha 1.\n   1. Charlie\n", key: "Tab", scope: "selection" }),
    classOf({
      afterTyping: true,
      beforeKey: "- [ ] Zero\n  - [x]\n\n    more\n- [ ] Bravo",
      beforeTyping: { caret: 16, text: "- [ ] Zero\n- [x]\n\n  more\n- [ ] Bravo" },
      box: "- [ ] Zero\n- [x]Zed\n\n  more\n- [ ] Bravo",
      editor: "- [ ] Zero\n- [x] Zed\n\n  more\n- [ ] Bravo\n",
      key: "Shift-Tab",
      typing: typedKeys,
    }),
  ],
  ["differs", "differs", "differs"]
);
// Five P4b rows (96997–97001) have the editor's GFM tree even at the wrong column: Charlie at
// column 5 under `  -\t ` still reads as a child. R2 requires column 4, from the INPUT's empty
// item. Check the model's plain-move column before classify's `same` shortcut, for carets and
// selections alike, not a text-id or result-count exception.
const paddedSinkInput = "- Alpha\n  -\t \n  - Charlie";
const paddedSink = boxEmptySinkColumns(paddedSinkInput, parse, itemPlaces(paddedSinkInput, parse(paddedSinkInput), isReference), {
  from: { item: 1, name: "line-start" }, key: "Tab", scope: "caret",
});
const selectedSink = boxEmptySinkColumns(tabSibling, parse, itemPlaces(tabSibling, parse(tabSibling), isReference), {
  from: { item: 0, name: "line-start" }, to: { item: 1, name: "word-middle" }, key: "Tab", scope: "selection",
});
want("2 R2's expected sink columns come from the independent plain move of the input", [paddedSink, selectedSink], [
  { at: [{ column: 4, line: 2 }], lines: 3 },
  { at: [{ column: 6, line: 2 }], lines: 3 },
]);
want(
  "2 P4b byte-only defect (96997): old column 5 differs despite GFM equality; correct column 4 is same",
  [
    sameItems(read("- Alpha\n  -\t \n     - Charlie"), read("- ## Alpha\n  - Charlie\n")),
    classOf({ beforeKey: paddedSinkInput, box: "- Alpha\n  -\t \n     - Charlie", editor: "- ## Alpha\n  - Charlie\n", key: "Tab", boxEmptySink: paddedSink }),
    classOf({ beforeKey: paddedSinkInput, box: "- Alpha\n  -\t \n    - Charlie", editor: "- ## Alpha\n  - Charlie\n", key: "Tab", boxEmptySink: paddedSink }),
  ],
  [true, "differs", "same"]
);
want(
  "2 P5 selection target column (96776): old column 8 differs; correct column 6 is same",
  [
    classOf({ beforeKey: tabSibling, box: "1. Alpha\n   1.\t\n        1. Charlie", editor: "1. Alpha 1.\n   1. Charlie\n", key: "Tab", scope: "selection", boxEmptySink: selectedSink }),
    classOf({ beforeKey: tabSibling, box: "1. Alpha\n   1.\t\n      1. Charlie", editor: "1. Alpha 1.\n   1. Charlie\n", key: "Tab", scope: "selection", boxEmptySink: selectedSink }),
  ],
  ["differs", "same"]
);
// A′: a table with no body row holds one empty row in both readers, as `parse.go` and the
// editor's `table-repair.ts` read it. No named difference: the key and typed stages of 95560
// read alike, and a body row with words still differs.
const tableBox = "- a\n  - b\n\n    | c | d |\n    | - | - |\nx | y";
const tableEditor = "- a\n  - b\n\n    | c | d |\n    | --- | --- |\n    |  |  |\n\nx | y\n";
want(
  "2 A′: a header-only table reads as holding one empty row (95560), key and typed; a row with words differs",
  [
    readBlocks("| c | d |\n| - | - |"),
    classOf({ beforeKey: "- a\n- b\n\n  | c | d |\n  | - | - |\nx | y", box: tableBox, editor: tableEditor, key: "Tab" }),
    classOf({ afterTyping: true, beforeKey: "- a\n- b\n\n  | c | d |\n  | - | - |\nx | y", box: tableBox.replace("- b", "- Zedb"), editor: tableEditor.replace("- b", "- Zedb"), key: "Tab", typing: typedKeys }),
    classOf({ beforeKey: "- a\n- b\n\n  | c | d |\n  | - | - |\nx | y", box: tableBox, editor: tableEditor.replace("|  |  |", "| e |  |"), key: "Tab" }),
  ],
  [[["table", "c | d\n | ", null, 0, 0, 0]], "same", "same", "differs"]
);

// (4) keeps its stable id for a bare marker and for tab-led padding on the empty item typed in.
// The real parser must see a former child become a sibling, not merely any tab in the text.
want("R7 still has nine numbered differences and (4)'s stable id", [NAMED.map((each) => each.number), NAMED[3].id], [[1, 2, 3, 4, 5, 6, 7, 8, 9], "bare-marker-typed"]);
for (const [kind, text, editorText] of [
  ["bullet", "- Alpha\n-\t\n  - Charlie", "- Alpha\n- Zed\n  - Charlie\n"],
  ["numbered", "1. Alpha\n1.\t\n   1. Charlie", "1. Alpha\n1. Zed\n   1. Charlie\n"],
] as const) {
  const caret = text.indexOf("\t") + 1;
  const box = `${text.slice(0, caret)}Zed${text.slice(caret)}`;
  const fixture: Fixture = {
    afterTyping: true,
    atKey: { editorMarkdown: text.replace("\t", " "), textareaText: text },
    beforeKey: "- Alpha\n- Bravo\n- Charlie",
    beforeTyping: { caret, text },
    box,
    editor: editorText,
    key: "Shift-Tab",
    typedAt: caret,
  };
  want(`(4) ${kind} empty tab item at the key matches`, classOf({ ...fixture, afterTyping: false, box: text, editor: fixture.atKey!.editorMarkdown }), "same");
  want(`(4) ${kind} real parser: Charlie is a child before typing`, read(text).map(([words, parent, depth]) => [words, parent, depth]), [["Alpha", null, 1], ["", null, 1], ["Charlie", "", 2]]);
  want(`(4) ${kind} real parser: Charlie becomes Zed's sibling`, read(box).map(([words, parent, depth]) => [words, parent, depth]), [["Alpha", null, 1], ["Zed", null, 1], ["Charlie", null, 1]]);
  want(`(4) ${kind} tab-led padding alone normalizes`, classOf(fixture), "bare-marker-typed");
  want(`(4) ${kind} without Enter's key snapshot too`, classOf({ ...fixture, atKey: undefined }), "bare-marker-typed");
  want(`(4) ${kind} no key-stage exception`, classOf({ ...fixture, afterTyping: false }), "differs");
  want(`(4) ${kind} different key-taken outcomes`, classOf({ ...fixture, boxTaken: false }), "differs");
  want(`(4) ${kind} changed words above the item`, classOf({ ...fixture, editor: editorText.replace("Alpha", "Alfa") }), "differs");
  want(`(4) ${kind} changed child words`, classOf({ ...fixture, editor: editorText.replace("Charlie", "Delta") }), "differs");
  want(`(4) ${kind} changed typed words`, classOf({ ...fixture, editor: editorText.replace("Zed", "Zedmore") }), "differs");
  want(`(4) ${kind} different child tree`, classOf({ ...fixture, editor: editorText.replace("Charlie", "Charlie\n      - Kid") }), "differs");
  want(`(4) ${kind} unrelated block changed`, classOf({ ...fixture, atKey: undefined, beforeTyping: { caret, text: `${text}\n\nTail` }, box: `${box}\n\nTail`, editor: `${editorText}\nOther` }), "differs");
  want(`(4) ${kind} key snapshot with changed words`, classOf({ ...fixture, atKey: { editorMarkdown: fixture.atKey!.editorMarkdown.replace("Alpha", "Alfa"), textareaText: text } }), "differs");
  want(`(4) ${kind} key snapshot with a different child tree`, classOf({ ...fixture, atKey: { editorMarkdown: "- Alpha\n- \n- Charlie", textareaText: text } }), "differs");
  want(`(4) ${kind} no pretyping text`, classOf({ ...fixture, beforeTyping: undefined }), "differs");
  want(`(4) ${kind} not at the mapped caret`, classOf({ ...fixture, beforeTyping: { caret: caret - 1, text } }), "differs");
  want(`(4) ${kind} changed text outside the insertion`, classOf({ ...fixture, beforeTyping: { caret, text: text.replace("Alpha", "Alfa") } }), "differs");
  const spaceTab = text.replace("\t", " \t");
  want(`(4) ${kind} first a space then a tab is outside this rule`, classOf({ ...fixture, atKey: undefined, beforeTyping: { caret: caret + 1, text: spaceTab }, box: box.replace("\t", " \t"), typedAt: caret + 1 }), "differs");
  const nonempty = text.replace("\t", "\tYan");
  want(`(4) ${kind} words already after the tab`, classOf({ ...fixture, atKey: undefined, beforeTyping: { caret, text: nonempty }, box: box.replace("Zed", "ZedYan"), editor: editorText.replace("Zed", "ZedYan") }), "differs");
  const task = text.replace("\t", "\t[ ] ");
  want(`(4) ${kind} a task box is not marker padding`, classOf({ ...fixture, atKey: undefined, beforeTyping: { caret: caret + 4, text: task }, box: box.replace("\t", "\t[ ] "), editor: editorText.replace("Zed", "[ ] Zed"), typedAt: caret + 4 }), "differs");
  const otherBefore = text.replace("\t", "\tDelta");
  const otherCaret = text.indexOf("Alpha") + 5;
  const otherLine = `${otherBefore.slice(0, otherCaret)}Zed${otherBefore.slice(otherCaret)}`;
  want(`(4) ${kind} Zed on a different line cannot normalize this tab`, classOf({ ...fixture, atKey: undefined, beforeTyping: { caret: otherCaret, text: otherBefore }, box: otherLine, editor: otherLine.replace("\t", " "), typedAt: otherCaret }), "differs");
}
const equalColumnTab = "9. Alpha\n10.\t\n    - Charlie";
const equalColumnCaret = equalColumnTab.indexOf("\t") + 1;
const equalColumnTyped = equalColumnTab.replace("\t", "\tZed");
want("(4) the exact empty and typed columns for bullet, numbered, 10. and quoted tab markers", [
  tabPaddedEmpty("-\t", 2),
  tabPaddedEmpty("1.\t", 3),
  tabPaddedEmpty("10.\t", 4),
  tabPaddedEmpty("> -\t", 4),
], [
  { emptyColumn: 2, markerAt: 0, paddingAt: 1, typedColumn: 4 },
  { emptyColumn: 3, markerAt: 0, paddingAt: 2, typedColumn: 4 },
  { emptyColumn: 4, markerAt: 0, paddingAt: 3, typedColumn: 4 },
  { emptyColumn: 4, markerAt: 2, paddingAt: 3, typedColumn: 4 },
]);
// Production maps the caret right after the first padding tab, so a space or tab may follow it.
want("(4) the mapped caret right after the first padding tab, with a space or a tab after it", [
  tabPaddedEmpty("-\t ", 2),
  tabPaddedEmpty("-\t\t", 2),
  tabPaddedEmpty("1.\t ", 3),
  tabPaddedEmpty("1.\t\t", 3),
], [
  { emptyColumn: 2, markerAt: 0, paddingAt: 1, typedColumn: 4 },
  { emptyColumn: 2, markerAt: 0, paddingAt: 1, typedColumn: 4 },
  { emptyColumn: 3, markerAt: 0, paddingAt: 2, typedColumn: 4 },
  { emptyColumn: 3, markerAt: 0, paddingAt: 2, typedColumn: 4 },
]);
want("(4) first-space-then-tab, words or a box after the tab, and a caret before the tab or past its suffix are no empty tab spelling", [
  tabPaddedEmpty("- \t", 3),
  tabPaddedEmpty("-\tYan", 2),
  tabPaddedEmpty("-\t[ ] ", 2),
  tabPaddedEmpty("-\t ", 1),
  tabPaddedEmpty("-\t ", 3),
  tabPaddedEmpty("-\t\t", 3),
], [undefined, undefined, undefined, undefined, undefined, undefined]);
for (const [kind, base, editorText] of [
  ["bullet", "- Alpha\n-\t\n  - Charlie", "- Alpha\n- Zed\n  - Charlie\n"],
  ["numbered", "1. Alpha\n1.\t\n   1. Charlie", "1. Alpha\n1. Zed\n   1. Charlie\n"],
] as const) {
  for (const [name, suffix] of [["space", " "], ["tab", "\t"]] as const) {
    const text = base.replace("\t", `\t${suffix}`);
    const caret = text.indexOf("\t") + 1;
    const pastSuffix = caret + 1;
    const fixture: Fixture = {
      afterTyping: true,
      beforeKey: flat,
      beforeTyping: { caret, text },
      box: `${text.slice(0, caret)}Zed${text.slice(caret)}`,
      editor: editorText,
      key: "Shift-Tab",
    };
    want(`(4) ${kind} tab then ${name}: Zed at the mapped caret after the first tab`, classOf(fixture), "bare-marker-typed");
    want(`(4) ${kind} tab then ${name}: changed child words`, classOf({ ...fixture, editor: editorText.replace("Charlie", "Delta") }), "differs");
    want(`(4) ${kind} tab then ${name}: Zed past the suffix is not the mapped caret`, classOf({ ...fixture, beforeTyping: { caret: pastSuffix, text }, box: `${text.slice(0, pastSuffix)}Zed${text.slice(pastSuffix)}` }), "differs");
    want(`(4) ${kind} tab then ${name}: no key-stage exception`, classOf({ ...fixture, afterTyping: false }), "differs");
  }
}
want("(4) 10. tab and empty content both reach column 4: Charlie stays a child", read(equalColumnTyped), [["Alpha", null, 1, null], ["Zed", null, 1, null], ["Charlie", "Zed", 2, null]]);
want("(4) equal columns match the editor without a named difference", classOf({ afterTyping: true, beforeTyping: { caret: equalColumnCaret, text: equalColumnTab }, box: equalColumnTyped, editor: "9. Alpha\n10. Zed\n    - Charlie\n", key: "Tab" }), "same");
want("(4) equal columns never excuse changed child words", classOf({ afterTyping: true, beforeTyping: { caret: equalColumnCaret, text: equalColumnTab }, box: equalColumnTyped, editor: "9. Alpha\n10. Zed\n    - Delta\n", key: "Tab" }), "differs");
const onlyParagraph = "- Alpha\n-\t\n\n  Para";
want("(4) different columns with only a paragraph, no child item becoming a sibling", classOf({ afterTyping: true, beforeKey: flat, beforeTyping: { caret: onlyParagraph.indexOf("\t") + 1, text: onlyParagraph }, box: onlyParagraph.replace("\t", "\tZed"), editor: "- Alpha\n- Zed\n\n  Para\n", key: "Shift-Tab" }), "differs");
const childBecomesWords = "- Alpha\n\n   1.\t\n       - Charlie";
want("(4) a child becoming words, not a sibling, is rejected", classOf({ afterTyping: true, beforeKey: flat, beforeTyping: { caret: childBecomesWords.indexOf("\t") + 1, text: childBecomesWords }, box: childBecomesWords.replace("\t", "\tZed"), editor: childBecomesWords.replace("\t", " Zed"), key: "Tab" }), "differs");
want("(4) bare marker behavior stays", classOf({ afterTyping: true, box: "- Alpha\n-Zed\n- Charlie", editor: "- Alpha\n- Zed\n- Charlie\n", shape: "empty-bare" }), "bare-marker-typed");
want("(4) bare marker does not excuse changed words", classOf({ afterTyping: true, box: "- Alpha\n-Zed\n- Charlie", editor: "- Alfa\n- Zed\n- Charlie\n", shape: "empty-bare" }), "differs");

// 3. split-space-in-mark after the space: the one dropped space, no mark on Zed.
const closingBox = "- Alpha **Bold** \n- **text**\n  - Bravo\n- Charlie";
const closingEditor = "* Alpha **Bold&#32;**\n* **text**\n  * Bravo\n* Charlie\n";
const closing = {
  atKey: { editorMarkdown: closingEditor, textareaText: closingBox },
  keyCaret: { blank: false, blankBefore: true, marks: ["strong"], marksBefore: ["strong"] },
  shape: "inline-strong",
};
want("3 after the space, at the key", classOf({ ...closing, box: closingBox, editor: closingEditor }), "split-space-in-mark");
want(
  "3 after the space, typed Zed marked in both",
  classOf({ ...closing, afterTyping: true, box: closingBox.replace("**text**", "**Zedtext**"), editor: closingEditor.replace("**text**", "**Zedtext**") }),
  "split-space-in-mark"
);
want(
  "3 after the space, box's caret before ** gives a plain Zed",
  classOf({ ...closing, afterTyping: true, box: closingBox.replace("**text**", "Zed**text**"), editor: closingEditor.replace("**text**", "**Zedtext**") }),
  "differs"
);
const openingBox = "- Alpha **Bold**\n-  **text**\n- Charlie";
const openingEditor = "* Alpha **Bold**\n* **&#32;text**\n* Charlie\n";
const opening = {
  atKey: { editorMarkdown: openingEditor, textareaText: openingBox },
  keyCaret: { blank: true, blankBefore: false, marks: ["strong"], marksBefore: ["strong"] },
  shape: "inline-strong",
};
want("3 before the space, at the key", classOf({ ...opening, box: openingBox, editor: openingEditor }), "split-space-in-mark");
want(
  "3 before the space, typed Zed takes the mark only in the editor",
  classOf({ ...opening, afterTyping: true, box: "- Alpha **Bold**\n- Zed **text**\n- Charlie", editor: "* Alpha **Bold**\n* **Zed text**\n* Charlie\n" }),
  "split-space-in-mark"
);
// A soft line break inside marked words, which the editor holds as a space, is the space of (5):
// the newline key at the start of the lazy line `Lazy**` under `- **Bravo` splits right after it,
// and the editor keeps it inside Bravo's strong (`**Bravo&#32;**`) where the box closes the strong
// at the line's end (`keyCaretAt`). Lazy's words changed besides still differ, and a hard break,
// which the editor holds as a node of its own, is no such space.
const lazyStrong = "- Alpha\n- **Bravo\nLazy**\n- Charlie";
const lazyCaret = keyCaretAt(lazyStrong, parse(lazyStrong), lazyStrong.indexOf("Lazy"));
want("3 a caret right after a soft line break inside strong has a blank before it, in the strong", [lazyCaret.blankBefore, lazyCaret.marksBefore], [true, ["strong"]]);
const lazyBox = "- Alpha\n- **Bravo**\n- **Lazy**\n- Charlie";
const lazyEditor = "- Alpha\n- **Bravo&#32;**\n- **Lazy**\n- Charlie\n";
const lazySplit = { atKey: { editorMarkdown: lazyEditor, textareaText: lazyBox }, keyCaret: lazyCaret };
want("3 after the line break, at the key", classOf({ ...lazySplit, box: lazyBox, editor: lazyEditor }), "split-space-in-mark");
want(
  "3 after the line break, typed Zed marked in both",
  classOf({ ...lazySplit, afterTyping: true, box: lazyBox.replace("**Lazy**", "**ZedLazy**"), editor: lazyEditor.replace("**Lazy**", "**ZedLazy**") }),
  "split-space-in-mark"
);
const lazyChanged = lazyEditor.replace("**Lazy**", "**Lazy more**");
want(
  "3 after the line break, Lazy's words changed in the editor: differs",
  classOf({ ...lazySplit, atKey: { editorMarkdown: lazyChanged, textareaText: lazyBox }, box: lazyBox, editor: lazyChanged }),
  "differs"
);
const hardStrong = "- Alpha\n- **Bravo  \nLazy**\n- Charlie";
want("3 a caret right after a hard break inside strong has no blank before it", keyCaretAt(hardStrong, parse(hardStrong), hardStrong.indexOf("Lazy")).blankBefore, false);
// The same split at a no-break space, where the writer lost the mark at the key (`** text**`
// reads as text): after typing, the editor's own document right after the key stands in for it.
const nbspBox = "- Alpha **Bold**\n- \u00a0**text**\n- Charlie";
const nbspAtKey = {
  atKey: {
    editorDocItems: read("* Alpha **Bold**\n* **&#xA0;text**\n* Charlie\n"),
    editorMarkdown: "* Alpha **Bold**\n* **\u00a0text**\n* Charlie\n",
    textareaText: nbspBox,
  },
  keyCaret: opening.keyCaret,
  shape: "inline-strong-nbsp",
};
want(
  "3 before a no-break space the writer lost the mark at, typed Zed takes the mark only in the editor",
  classOf({ ...nbspAtKey, afterTyping: true, box: "- Alpha **Bold**\n- Zed\u00a0**text**\n- Charlie", editor: "* Alpha **Bold**\n* **Zed\u00a0text**\n* Charlie\n" }),
  "split-space-in-mark"
);
want(
  "3 the same right after the key is no named difference",
  classOf({ ...nbspAtKey, box: nbspBox, editor: nbspAtKey.atKey.editorMarkdown }),
  "differs"
);
// A link inside strong, and emphasis inside a link, split at the line break inside their words:
// the editor's typed Zed carries both split marks, the link and the strong or emphasis, where the
// box's carries neither. Marks are read per character, so the order they nest in is no matter; a
// mark the split had not is still a difference.
const linkStrongBox = "- Alpha\n- **[Bold](https://x.y)**\n- \n  **[text](https://x.y)**\n- Charlie";
const linkStrongEditor = "- Alpha\n- [**Bold**](https://x.y)\n- [**&#32;text**](https://x.y)\n- Charlie\n";
const linkStrong = {
  atKey: { editorMarkdown: linkStrongEditor, textareaText: linkStrongBox },
  keyCaret: { blank: true, blankBefore: false, marks: ["strong", "link"], marksBefore: ["strong", "link"] },
  shape: "tester17-link-strong-end",
};
const linkStrongTyped = linkStrongBox.replace("- \n", "- Zed\n");
want("3 a link inside strong, at the key", classOf({ ...linkStrong, box: linkStrongBox, editor: linkStrongEditor }), "split-space-in-mark");
want(
  "3 a link inside strong, typed Zed takes the link and the strong only in the editor",
  classOf({
    ...linkStrong,
    afterTyping: true,
    box: linkStrongTyped,
    editor: "- Alpha\n- [**Bold**](https://x.y)\n- [**Zed text**](https://x.y)\n- Charlie\n",
  }),
  "split-space-in-mark"
);
want(
  "3 the same, the editor's Zed also in a code span, a mark the split had not: differs",
  classOf({
    ...linkStrong,
    afterTyping: true,
    box: linkStrongTyped,
    editor: "- Alpha\n- [**Bold**](https://x.y)\n- [**`Zed` text**](https://x.y)\n- Charlie\n",
  }),
  "differs"
);
const emLinkBox = "- Alpha\n- [*Bold*](https://x.y)\n- \n  [*text*](https://x.y)\n- Charlie";
want(
  "3 emphasis inside a link, typed Zed takes the link and the emphasis only in the editor",
  classOf({
    afterTyping: true,
    atKey: { editorMarkdown: "- Alpha\n- [*Bold*](https://x.y)\n- [*&#32;text*](https://x.y)\n- Charlie\n", textareaText: emLinkBox },
    box: emLinkBox.replace("- \n", "- Zed\n"),
    editor: "- Alpha\n- [*Bold*](https://x.y)\n- [*Zed text*](https://x.y)\n- Charlie\n",
    keyCaret: { blank: true, blankBefore: false, marks: ["link", "emphasis"], marksBefore: ["link", "emphasis"] },
    shape: "tester17-link-em-inside",
  }),
  "split-space-in-mark"
);

// (6) typed-at-address-edge at a bare address that ends in a backslash before a line break. GFM's
// address takes the backslash, so the line break after it is a soft break, and the editor keeps
// the backslash in the link's words. Words typed at the address's start end the address in the
// box, where the backslash then makes a hard break: read with the backslash the address takes,
// the box reads as the editor but for the link around Zed. An editor whose link lost the
// backslash, a hard break in its place, still differs.
const bareBackslash = "- Alpha\n  - https://x.y/a\\\n    more\n- Charlie";
const atAddress = bareBackslash.indexOf("https");
const bareTyped = (editor: string) =>
  classOf({
    afterTyping: true,
    beforeTyping: { caret: atAddress, text: bareBackslash },
    box: bareBackslash.replace("https", "Zedhttps"),
    editor,
    key: "Tab",
  });
want(
  "3 (6) words typed at a bare address that ends in a backslash: the backslash read as the address's",
  bareTyped("- Alpha\n  - [Zedhttps://x.y/a\\\\](https://x.y/a\\\\) more\n- Charlie\n"),
  "typed-at-address-edge"
);
want(
  "3 (6) the same, the editor's link without the backslash, a hard break in its place: differs",
  bareTyped("- Alpha\n  - [Zedhttps://x.y/a](https://x.y/a)\\\n    more\n- Charlie\n"),
  "differs"
);

// 4. Tab and Shift+Tab carets (R7, spec v32): a caret inside the words stays where the person put
//    it, inside a unit included, and is kept: words typed there are (7) at a mark's edge, (8)
//    inside a delimiter run or a unit. A caret before the words (line start, indent, quotes,
//    marker, box) goes to their start, even where nothing else moves: no kept caret, so words
//    typed there are compared whole, marks included. A caret the box moved otherwise is no kept
//    caret either.
const keptCaret = (text: string, caret: number, afterCaret = caret) =>
  personCaret({ after: text, afterCaret, caret, isReference, text, tree: parse(text) });
const auto = "- Alpha <https://example.com/a>\n  - Bravo\n- Charlie";
const afterAngle = auto.indexOf("<") + 1;
const autoEditor = "* Alpha Zed<https://example.com/a>\n  * Bravo\n* Charlie\n";
want("4 a caret right after < is kept and inside the autolink", keptCaret(auto, afterAngle), { kept: true, where: "unit" });
want(
  "4 <Zedhttps…> at a kept caret is (8)",
  classOf({
    afterTyping: true,
    beforeTyping: { caret: afterAngle, text: auto },
    box: "- Alpha <Zedhttps://example.com/a>\n  - Bravo\n- Charlie",
    editor: autoEditor,
    key: "Tab",
    personCaret: keptCaret(auto, afterAngle),
  }),
  "typed-in-delimiters"
);
const autoEnd = auto.indexOf(">") + 1;
want("4 a caret the box moved to the autolink's end is not kept", keptCaret(auto, afterAngle, autoEnd).kept, false);
want(
  "4 words typed where the box moved the caret differ",
  classOf({
    afterTyping: true,
    beforeTyping: { caret: autoEnd, text: auto },
    box: "- Alpha <https://example.com/a>Zed\n  - Bravo\n- Charlie",
    editor: autoEditor,
    key: "Tab",
    personCaret: keptCaret(auto, afterAngle, autoEnd),
  }),
  "differs"
);
const collapsed = "- Alpha [ref text][]\n  - Bravo\n- Charlie\n\n[ref text]: https://example.com";
const inBrackets = collapsed.indexOf("][]") + 2;
want("4 a caret inside ][] is kept and inside a delimiter run", keptCaret(collapsed, inBrackets), { kept: true, where: "inside" });
want(
  "4 [ref text][Zed] at a kept caret is (8)",
  classOf({
    afterTyping: true,
    beforeTyping: { caret: inBrackets, text: collapsed },
    box: collapsed.replace("[ref text][]", "[ref text][Zed]"),
    editor: "* Alpha [ref textZed](https://example.com)\n  * Bravo\n* Charlie\n",
    key: "Shift-Tab",
    personCaret: keptCaret(collapsed, inBrackets),
  }),
  "typed-in-delimiters"
);
const picture = "- Alpha ![alt text](https://example.com/p.png)\n  - Bravo\n- Charlie";
const inAlt = picture.indexOf("alt") + 1;
const pictureFixture = (editor: string) =>
  classOf({
    afterTyping: true,
    beforeTyping: { caret: inAlt, text: picture },
    box: picture.replace("![alt", "![aZedlt"),
    editor,
    key: "Tab",
    personCaret: keptCaret(picture, inAlt),
  });
want("4 a caret inside a picture's alt is inside a unit", keptCaret(picture, inAlt).where, "unit");
want("4 words typed inside a picture are (8)", pictureFixture("* Alpha Zed![alt text](https://example.com/p.png)\n  * Bravo\n* Charlie\n"), "typed-in-delimiters");
want("4 (8) with another depth differs", pictureFixture("* Alpha Zed![alt text](https://example.com/p.png)\n* Bravo\n* Charlie\n"), "differs");
const escape = "- Alpha a\\*b\n  - Bravo\n- Charlie";
want("4 a caret inside an escape is inside a unit", keptCaret(escape, escape.indexOf("\\") + 1).where, "unit");
// A character reference is a unit (spec v31): a kept caret inside it is (8); a name HTML does not
// name is no reference, so no unit.
const reference = "- Alpha a&amp;b\n  - Bravo\n- Charlie";
const inReference = reference.indexOf("&amp;") + 3;
const referenceFixture = (text: string, caret: number, box: string) =>
  classOf({
    afterTyping: true,
    beforeTyping: { caret, text },
    box,
    editor: "* Alpha a&Zedb\n  * Bravo\n* Charlie\n",
    key: "Tab",
    personCaret: keptCaret(text, caret),
  });
want("4 a caret inside a character reference is inside a unit", keptCaret(reference, inReference).where, "unit");
want("4 words typed inside a character reference are (8)", referenceFixture(reference, inReference, reference.replace("&amp;", "&amZedp;")), "typed-in-delimiters");
const unknown = "- Alpha a&nosuch;b\n  - Bravo\n- Charlie";
const inUnknown = unknown.indexOf("&nosuch;") + 3;
want("4 a caret inside an unknown &name; is no unit", keptCaret(unknown, inUnknown).where, undefined);
want("4 words typed inside an unknown &name; differ", referenceFixture(unknown, inUnknown, unknown.replace("&nosuch;", "&noZedsuch;")), "differs");
const strong = "- Alpha **Bold** x\n  - Bravo\n- Charlie";
const afterOpener = strong.indexOf("**") + 2;
want("4 a caret right after ** is at a mark's edge", keptCaret(strong, afterOpener), { kept: true, where: "edge" });
want(
  "4 words typed at a kept edge, marked otherwise, are (7)",
  classOf({
    afterTyping: true,
    beforeTyping: { caret: afterOpener, text: strong },
    box: strong.replace("**Bold", "**ZedBold"),
    editor: "* Alpha Zed**Bold** x\n  * Bravo\n* Charlie\n",
    key: "Tab",
    personCaret: keptCaret(strong, afterOpener),
  }),
  "typed-at-person-caret"
);
want(
  "4 (7) with other words differs",
  classOf({
    afterTyping: true,
    beforeTyping: { caret: afterOpener, text: strong },
    box: strong.replace("**Bold", "**ZedBold"),
    editor: "* Alpha Zed**Bolt** x\n  * Bravo\n* Charlie\n",
    key: "Tab",
    personCaret: keptCaret(strong, afterOpener),
  }),
  "differs"
);
// A caret before the words, which Tab moves to their start (spec v32), is not kept, wherever it
// stood: words typed there are compared with their marks, so a lead strong typed outside its
// mark in the box and inside it in the editor differs. A caret the person put at the words' start
// is kept, at the mark's edge: (7).
const lead = "- **Bold text** Alpha\n  - Bravo\n- Charlie";
const leadWords = lead.indexOf("**");
const leadBox = lead.replace("**Bold", "Zed**Bold");
const leadEditor = "* **ZedBold text** Alpha\n  * Bravo\n* Charlie\n";
want("4 a caret at line start that Tab moved to the words' start is not kept", keptCaret(lead, 0, leadWords).kept, false);
want("4 a caret in the marker that Tab moved to the words' start is not kept", keptCaret(lead, 1, leadWords).kept, false);
const leadTask = "- [ ] **Bold text** Alpha\n  - [x] Bravo\n- [ ] Charlie";
want("4 a caret in a task's box that Tab moved to the words' start is not kept", keptCaret(leadTask, 3, leadTask.indexOf("**")).kept, false);
const quoted = "> - **Bold text** Alpha\n>   - Bravo";
want("4 a caret in a quote prefix that Tab moved to the words' start is not kept", keptCaret(quoted, 1, quoted.indexOf("**")).kept, false);
const movedLead = (personCaret: Compared["personCaret"]) =>
  classOf({
    afterTyping: true,
    beforeTyping: { caret: leadWords, text: lead },
    box: leadBox,
    editor: leadEditor,
    key: "Tab",
    personCaret,
  });
want("4 words typed where Tab moved a line-start caret, marked otherwise, differ", movedLead(keptCaret(lead, 0, leadWords)), "differs");
want("4 the person's own caret at the words' start is kept at the mark's edge", keptCaret(lead, leadWords), { kept: true, where: "edge" });
want("4 words typed there, marked otherwise, are (7)", movedLead(keptCaret(lead, leadWords)), "typed-at-person-caret");
want(
  "4 words typed where Tab moved a line-start caret, read alike, are the same",
  classOf({
    afterTyping: true,
    beforeTyping: { caret: leadWords, text: lead },
    box: lead.replace("**Bold", "**ZedBold"),
    editor: leadEditor,
    key: "Tab",
    personCaret: keptCaret(lead, 0, leadWords),
  }),
  "same"
);
// A kept caret at the edge of a delimiter run, where the typed words change whether that run opens
// or closes a mark, is (8): `Zed` typed before `**[` at the start of an item's words leaves the
// `**` literal in the box, since GFM opens no strong right after a letter and before punctuation,
// so only the items, their depths and their boxes are compared. Words typed at a run they leave
// opening are compared as before.
const strongLink = "- Alpha\n  - **[Bold text](https://x.y)**\n- Charlie";
const strongLinkWords = strongLink.indexOf("**");
const turned = (editor: string) =>
  classOf({
    afterTyping: true,
    beforeTyping: { caret: strongLinkWords, text: strongLink },
    box: strongLink.replace("**[", "Zed**["),
    editor,
    key: "Tab",
    personCaret: keptCaret(strongLink, strongLinkWords),
  });
want("4 a caret before **[ is kept at a mark's edge", keptCaret(strongLink, strongLinkWords), { kept: true, where: "edge" });
want("4 Zed typed before **[, which turns ** literal, is (8)", turned("* Alpha\n  * [**ZedBold text**](https://x.y)\n* Charlie\n"), "typed-in-delimiters");
want("4 the same with another depth differs", turned("* Alpha\n* [**ZedBold text**](https://x.y)\n* Charlie\n"), "differs");
want(
  "4 Zed typed before a ** it leaves opening, other words in the editor: differs",
  classOf({
    afterTyping: true,
    beforeTyping: { caret: leadWords, text: lead },
    box: leadBox,
    editor: leadEditor.replace("Bold", "Bolt"),
    key: "Tab",
    personCaret: keptCaret(lead, leadWords),
  }),
  "differs"
);
// A caret at the same place in its item's words before and after the key is kept, whatever the
// key did before the words: Shift+Tab on the inner item of `- - [Bold` takes the line's outer
// marker off and keeps the caret before `[`, at the link's edge, so words typed there are (7). A
// caret the key moved within the words, from after `[` to before it, is not kept.
const twoLink = "- Alpha\n- - [Bold\n    text](https://x.y)\n- Charlie";
const twoLinkAfter = "- Alpha\n-\n- [Bold\n  text](https://x.y)\n- Charlie";
const twoLinkAt = twoLink.indexOf("[");
const liftedAt = twoLinkAfter.indexOf("[");
const lifted = (caret: number) =>
  personCaret({ after: twoLinkAfter, afterCaret: liftedAt, caret, isReference, text: twoLink, tree: parse(twoLink) });
const liftedTyped = (personCaretOf: Compared["personCaret"]) =>
  classOf({
    afterTyping: true,
    beforeTyping: { caret: liftedAt, text: twoLinkAfter },
    box: twoLinkAfter.replace("- [Bold", "- Zed[Bold"),
    editor: "* Alpha\n*\n* [ZedBold text](https://x.y)\n* Charlie\n",
    key: "Shift-Tab",
    personCaret: personCaretOf,
  });
want("4 a caret Shift+Tab keeps before [ as it takes the outer marker off is kept", lifted(twoLinkAt), { kept: true, where: "edge" });
want("4 words typed there, outside the link in the box and inside it in the editor, are (7)", liftedTyped(lifted(twoLinkAt)), "typed-at-person-caret");
want("4 a caret the key moved from after [ to before it is not kept", lifted(twoLinkAt + 1).kept, false);
want("4 words typed where the key moved the caret differ", liftedTyped(lifted(twoLinkAt + 1)), "differs");
// A hard break, which the editor holds as one node, is a unit for (8): a kept caret inside its
// source, after the first of its two spaces or between its backslash and its line break, is
// inside a unit, and words typed there change the syntax itself. A caret right before its spaces,
// or after a single space before a soft break, is in none.
const spacesBreak = "- Alpha\n  - [Bold  \n    text](https://x.y)\n- Charlie";
const spacesEnd = spacesBreak.indexOf("  \n") + 2;
want("4 a caret between a hard break's two spaces is inside a unit", keptCaret(spacesBreak, spacesEnd - 1).where, "unit");
want("4 a caret after a hard break's spaces, before its line break, is inside a unit", keptCaret(spacesBreak, spacesEnd).where, "unit");
want("4 a caret right before a hard break's spaces is in none", keptCaret(spacesBreak, spacesEnd - 2).where, undefined);
const backslashBreak = "- Alpha\n  - [Bold\\\n    text](https://x.y)\n- Charlie";
want(
  "4 a caret between a hard break's backslash and its line break is inside a unit",
  keptCaret(backslashBreak, backslashBreak.indexOf("\\\n") + 1).where,
  "unit"
);
const softBreak = "- Alpha\n  - [Bold \n    text](https://x.y)\n- Charlie";
const softEnd = softBreak.indexOf(" \n") + 1;
want("4 a caret after a single space before a soft break is in no unit", keptCaret(softBreak, softEnd).where, undefined);
const typedAtBreak = (text: string, caret: number, editor: string) =>
  classOf({
    afterTyping: true,
    beforeTyping: { caret, text },
    box: `${text.slice(0, caret)}Zed${text.slice(caret)}`,
    editor,
    key: "Tab",
    personCaret: keptCaret(text, caret),
  });
want(
  "4 words typed after a hard break's spaces are (8)",
  typedAtBreak(spacesBreak, spacesEnd, "* Alpha\n  * [BoldZed](https://x.y)\\\n    [text](https://x.y)\n* Charlie\n"),
  "typed-in-delimiters"
);
want(
  "4 words typed after a single space before a soft break, the editor's otherwise: differs",
  typedAtBreak(softBreak, softEnd, "* Alpha\n  * [BoldZed text](https://x.y)\n* Charlie\n"),
  "differs"
);
// A caret right after a hard break inside a link, before `text`: no delimiter run is there in the
// box, but Dispatch's tree holds marks on text only and the hard break unmarked, so the editor's
// link ends before the break and a second link of the same address starts after it, and the caret
// stands at that link's edge. Words typed there go inside the link in the box and before it in the
// editor (7). After a soft break, which the editor holds as a space inside the link, and after a
// hard break in no mark, the caret is at no edge.
const afterBreak = spacesBreak.indexOf("text");
want("4 a caret right after a hard break inside a link is at the editor's link edge", keptCaret(spacesBreak, afterBreak), { kept: true, where: "edge" });
want(
  "4 Zed typed there, inside the link in the box and before the second link in the editor, is (7)",
  typedAtBreak(spacesBreak, afterBreak, "* Alpha\n  * [Bold](https://x.y)\\\n    Zed[text](https://x.y)\n* Charlie\n"),
  "typed-at-person-caret"
);
want(
  "4 the same where the editor typed Zed one character on: differs",
  typedAtBreak(spacesBreak, afterBreak, "* Alpha\n  * [Bold](https://x.y)\\\n    [t](https://x.y)Zed[ext](https://x.y)\n* Charlie\n"),
  "differs"
);
const afterSoft = softBreak.indexOf("text");
want("4 a caret right after a soft break inside a link is at no edge", keptCaret(softBreak, afterSoft).where, undefined);
want(
  "4 Zed typed there, outside the link in the editor: differs",
  typedAtBreak(softBreak, afterSoft, "* Alpha\n  * [Bold](https://x.y) Zed[text](https://x.y)\n* Charlie\n"),
  "differs"
);
const plainBreak = "- Alpha\n  - Bold  \n    text\n- Charlie";
want("4 a caret right after a hard break in no mark is at no edge", keptCaret(plainBreak, plainBreak.indexOf("text")).where, undefined);
// A caret on a line that continues the item's words is kept where the box left the item's words
// before it as they were, each line's indent apart: Tab indents Bravo and its continuation line,
// and a caret at the end of `  Indented**` stays right after the strong's closing run, so `Zed`
// typed there stands outside the strong in the box and inside it in the editor (7). A caret the
// box moved to the line's words' start is no kept caret, and the words are compared whole.
const strongCont = "- Alpha\n- **Bravo\n  Indented**\n- Charlie";
const strongContTabbed = "- Alpha\n  - **Bravo\n    Indented**\n- Charlie";
const strongContEnd = strongCont.indexOf("**\n- Charlie") + 2;
const strongContTabbedEnd = strongContTabbed.indexOf("**\n- Charlie") + 2;
const contCaret = (afterCaret: number) =>
  personCaret({ after: strongContTabbed, afterCaret, caret: strongContEnd, isReference, text: strongCont, tree: parse(strongCont) });
want("4 a caret at a continuation line's end that Tab indented is kept at the strong's edge", contCaret(strongContTabbedEnd), { kept: true, where: "edge" });
const contTyped = (afterCaret: number) =>
  classOf({
    afterTyping: true,
    beforeKey: strongCont,
    beforeTyping: { caret: afterCaret, text: strongContTabbed },
    box: `${strongContTabbed.slice(0, afterCaret)}Zed${strongContTabbed.slice(afterCaret)}`,
    editor: "* Alpha\n  * **Bravo\n    IndentedZed**\n* Charlie\n",
    key: "Tab",
    personCaret: contCaret(afterCaret),
  });
want("4 Zed typed there, outside the strong in the box and inside it in the editor, is (7)", contTyped(strongContTabbedEnd), "typed-at-person-caret");
const contMoved = strongContTabbed.indexOf("Indented");
want("4 a caret the box moved to the continuation line's start is not kept", contCaret(contMoved).kept, false);
want("4 Zed typed where the box moved the caret: differs", contTyped(contMoved), "differs");

// 6. The typing paths. Each path's textarea text is compared with the editor's document along that
//    path. Where textarea paths disagree but the editor results read alike, both paths are
//    `path-differs`, whatever else holds. Where the editor's results differ too, neither is.
const typedFlat = "- Alpha\n- BravoZed\n- Charlie";
const typing = (pathDiffers: boolean) => ({ path: "paste" as const, pathDiffers, words: "Zed" });
want("6 a path that agrees: the comparison goes on", classOf({ afterTyping: true, box: typedFlat, editor: typedFlat, key: "Tab", typing: typing(false) }), "same");
want("6 a path that differs where the editor's agree", classOf({ afterTyping: true, box: typedFlat, editor: typedFlat, key: "Tab", typing: typing(true) }), "path-differs");
want(
  "6 a path that agrees, the items differ",
  classOf({ afterTyping: true, box: typedFlat, editor: "- Alpha\n- Zed\n- Charlie", key: "Tab", typing: typing(false) }),
  "differs"
);
const along = (path: TypingPath, text: string, markdown: string | undefined) => ({ markdown, path, text });
const differingOf = (paths: Parameters<typeof pathsDiffering>[0]) => [...pathsDiffering(paths, read, readBlocks)].sort();
want(
  "6 the textarea's paths disagree where the editor's agree: both paths differ",
  differingOf([along("keys", "- A Zed", "* A Zed\n"), along("paste", "- AZed", "* A Zed\n")]),
  ["keys", "paste"]
);
want(
  "6 the editor's paths disagree too: neither differs, each is compared on its own",
  differingOf([along("keys", "- A Zed", "* A Zed\n"), along("paste", "- AZed", "* AZed\n")]),
  []
);
want("6 the textarea's paths agree: none differs", differingOf([along("keys", "- A", "* A\n"), along("paste", "- A", "* B\n")]), []);
want("6 a path the writer refused agrees with none", differingOf([along("keys", "- A", undefined), along("paste", "- B", undefined)]), []);
want(
  "6 only the paths whose editor results agree",
  differingOf([
    along("keys", "- X", "* A\n"),
    along("insert-text", "- X", "* A\n"),
    along("paste", "- Y", "* B\n"),
    along("drop", "- Z", "* B\n"),
    along("composition", "- X", "* A\n"),
  ]),
  ["drop", "paste"]
);
want(
  "6 Markdown spelling alone does not make editor paths disagree",
  differingOf([along("keys", "- X", "* A Zed\n"), along("paste", "- Y", "- A   Zed\n")]),
  ["keys", "paste"]
);
want(
  "6 other editor marks are a path difference",
  differingOf([along("keys", "- X", "* **Zed**\n"), along("paste", "- Y", "* Zed\n")]),
  []
);
want(
  "6 other editor blocks are a path difference",
  differingOf([along("keys", "- X", "- A\n\nZed"), along("paste", "- Y", "- A\n\n  Zed")]),
  []
);
// The paths through a real DOM box (happy-dom, the harness's): each path's own events.
const happyDom = Bun.resolveSync("happy-dom", `${root}/packages/proof-editor`);
const twoMarkers = "- Alpha\n- - Bravo";
const outer = twoMarkers.indexOf("- Bravo");
const outerSplit = "- Alpha\n- Zed\n  - Bravo";
// A stand-in of the rule: words typed right before the inner marker go in with a line break and
// the indent before that marker, by one execCommand insertText, the caret after the words.
let splitRuns = false;
const splitAt = (field: HTMLTextAreaElement, words: string, start: number, end: number) => {
  field.setSelectionRange(start, end);
  splitRuns = true;
  try {
    field.ownerDocument.execCommand("insertText", false, `${words}\n  `);
  } finally {
    splitRuns = false;
  }
  field.setSelectionRange(start + words.length, start + words.length);
};
/** The rule on a `beforeinput` of one of `inputTypes` at the outer item's words, as a listener
 *  does: whether it took the input. */
const splitInput = (event: Event, field: HTMLTextAreaElement, inputTypes: readonly string[]) => {
  if (splitRuns || !("inputType" in event) || typeof event.inputType !== "string") return false;
  if (!inputTypes.includes(event.inputType) || field.selectionStart !== outer) return false;
  const data = "data" in event && typeof event.data === "string" ? event.data : null;
  const transfer = "dataTransfer" in event ? event.dataTransfer : null;
  const words = data ?? (transfer instanceof Object && "getData" in transfer && typeof transfer.getData === "function" ? String(transfer.getData("text/plain")) : "");
  splitAt(field, words, outer, outer);
  event.preventDefault();
  return true;
};
/** A `listenListTyping` of the rule on every path, as the helper's contract has it: insertText and
 *  a paste at their `beforeinput`; a drop at its `input`, over the dropped words the browser left
 *  selected, where its `beforeinput` found the caret at the outer item's words; and a composition
 *  at its end. */
const listenEveryPath = (field: HTMLTextAreaElement) => {
  let composedFrom = -1;
  let droppedFrom = -1;
  const isDrop = (event: Event) => "inputType" in event && event.inputType === "insertFromDrop";
  const onBeforeInput = (event: Event) => {
    droppedFrom = isDrop(event) ? field.selectionStart : -1;
    if (droppedFrom === -1) splitInput(event, field, ["insertText", "insertFromPaste"]);
  };
  const onInput = (event: Event) => {
    const from = droppedFrom;
    droppedFrom = -1;
    if (from !== outer || !isDrop(event)) return;
    const words = field.value.slice(field.selectionStart, field.selectionEnd);
    splitAt(field, words, outer, outer + words.length);
  };
  const onStart = () => {
    composedFrom = field.selectionStart;
  };
  const onEnd = (event: Event) => {
    const words = "data" in event && typeof event.data === "string" ? event.data : "";
    if (composedFrom === outer) splitAt(field, words, outer, outer + words.length);
  };
  field.addEventListener("beforeinput", onBeforeInput);
  field.addEventListener("input", onInput);
  field.addEventListener("compositionstart", onStart);
  field.addEventListener("compositionend", onEnd);
  return () => {
    field.removeEventListener("beforeinput", onBeforeInput);
    field.removeEventListener("input", onInput);
    field.removeEventListener("compositionstart", onStart);
    field.removeEventListener("compositionend", onEnd);
  };
};
const typed = async (helper: TypingHelper) => {
  const typing = await openTyping(happyDom, helper);
  try {
    return { listener: typing.listener, paths: typing.type(twoMarkers, outer, "Zed") };
  } finally {
    await typing.close();
  }
};
const texts = (paths: readonly PathTyped[]) => Object.fromEntries(paths.map((each) => [each.path, each.text]));
const carets = (paths: readonly PathTyped[]) => paths.map((each) => each.caret);
const plain = await typed({});
want("6 no listener: plain typing on every path", [plain.listener, texts(plain.paths)], [
  "none",
  Object.fromEntries(TYPING_PATHS.map((path) => [path, "- Alpha\n- Zed- Bravo"])),
]);
want("6 no listener: the caret after the typed words on every path", carets(plain.paths), TYPING_PATHS.map(() => outer + 3));
const everyPath = await typed({ listenListTyping: listenEveryPath });
const agree = (paths: readonly PathTyped[]) => paths.every((each) => each.text === paths[0]?.text);
want("6 a listener on every path: all paths agree", [everyPath.listener, agree(everyPath.paths), everyPath.paths[0]?.text], [
  "listenListTyping",
  true,
  outerSplit,
]);
want("6 a listener on every path: the caret after the typed words", carets(everyPath.paths), TYPING_PATHS.map(() => outer + 3));
// As older checkouts host it: `textareaListInput`, insertText only, is the beforeinput listener alone.
const insertTextOnly = await typed({ textareaListInput: (event, field) => splitInput(event, field, ["insertText"]) });
want("6 textareaListInput alone: keys and one insertText split, paste, drop and composition do not", [insertTextOnly.listener, texts(insertTextOnly.paths)], [
  "textareaListInput",
  { composition: "- Alpha\n- Zed- Bravo", drop: "- Alpha\n- Zed- Bravo", "insert-text": outerSplit, keys: outerSplit, paste: "- Alpha\n- Zed- Bravo" },
]);
want("6 so its paths disagree", agree(insertTextOnly.paths), false);

// 5. The set: lead constructs and character references, each kind at depth 1 and 2, with every
//    key family and selections ending before the first opener.
const set = planSet((text) => itemPlaces(text, parse(text), isReference));
const total = set.total;
const allPlans = set.plans.map(({ cases, items, spec }) => ({ items, spec, specs: cases }));
// These exact text/id boundary assertions describe the preserved group, before dimensions.
const plans = allPlans.filter((plan) => !plan.spec.id.includes("/dimensions/"));
const leads = ["strong", "emphasis", "strikethrough", "link", "reference-full", "code"];
for (const lead of leads) {
  for (const kind of ["bullet", "numbered", "task"]) {
    for (const depth of ["depth-1", "depth-2"]) {
      const id = `${kind}/inline-lead-${lead}/${depth}`;
      const plan = plans.find((each) => each.spec.id === id);
      assert.ok(plan !== undefined, `${id} generated`);
      const own = plan.items.findIndex((item) => item.wordsStart === plan.spec.text.indexOf(plan.spec.construct ?? ""));
      assert.ok(own !== -1, `${id}: the construct leads an item's words`);
      const opener = plan.items[own].wordsStart - plan.items[own].lineStart;
      const before = (each: { from: { item: number; name: string }; to?: { item: number; name: string } }) =>
        [each.from, each.to].some((place) => place?.item === own && place.name === `col-${opener}`);
      const families = new Set(plan.specs.filter(before).map((each) => `${each.key} ${each.scope}`));
      assert.deepEqual(
        [...families].sort(),
        ["Enter mid-line", "Shift-Tab caret", "Shift-Tab selection", "Tab caret", "Tab selection"],
        `${id}: every key at the first opener`
      );
    }
  }
}
want("5 lead texts with Enter, Tab, Shift-Tab and selections at the first opener", leads.length * 6, 36);
for (const kind of ["bullet", "numbered", "task"]) {
  for (const depth of ["depth-1", "depth-2"]) {
    const plan = plans.find((each) => each.spec.id === `${kind}/inline-char-ref/${depth}`);
    assert.ok(plan !== undefined);
    const item = plan.items.find((each) => each.units.length > 0);
    const text = plan.spec.text;
    assert.deepEqual(
      item?.units.map((unit) => text.slice(unit.start, unit.end)),
      ["&amp;", "&#42;"],
      `${kind}/${depth}: both references are units`
    );
  }
}
want("5 character references are units in all six texts", true, true);
const notReference = itemPlaces("- Alpha a&nosuchname;b", parse("- Alpha a&nosuchname;b"), isReference)[0].units.length;
want("5 an unknown name is no unit", notReference, 0);
// Each line that continues an item's first paragraph has places of its own (`cont-<n>-start`,
// `-middle`, `-end`), with every key family there; a paragraph after a blank line and an item at
// column 0 continue nothing. Their cases are numbered after every marker-line case of the set, so
// a marker-line case keeps its id. The texts of a line of the item's own marker under its words
// are in the set, the `*` line a continuation line of Alpha's words; the `-` line, which GFM reads
// as the underline of Alpha's words as a heading, keeps the box's reading, an empty item, with
// the places of a continuation line (difference (2)).
const contFamilies = (id: string) => {
  const plan = plans.find((each) => each.spec.id === id);
  assert.ok(plan !== undefined, `${id} generated`);
  const onCont = (place: { name: string } | undefined) => place?.name.startsWith("cont-") === true;
  return [...new Set(plan.specs.filter((each) => onCont(each.from) || onCont(each.to)).map((each) => `${each.key} ${each.scope}`))].sort();
};
const everyFamily = ["Enter caret", "Enter mid-line", "Shift-Tab caret", "Shift-Tab selection", "Tab caret", "Tab selection"];
const contTexts = plans.filter((plan) => plan.spec.id.split("/")[1].startsWith("cont-")).map((plan) => plan.spec.id);
want("5 the cont- texts", contTexts.length, 13);
for (const id of contTexts) assert.deepEqual(contFamilies(id), everyFamily, `${id}: every key family on its continuation line`);
want("5 every cont- text has every key family on its continuation lines", true, true);
want("5 bullet/continued's lazy and indented lines too", contFamilies("bullet/continued"), everyFamily);
want("5 a paragraph after a blank line continues nothing", contFamilies("bullet/blank-paragraph"), []);
want("5 an item at column 0 continues nothing", contFamilies("bullet/lazy-marker-column-0"), []);
const allSpecs = plans.flatMap((plan) => plan.specs);
const originalPlans = plans.slice(0, plans.findIndex((plan) => plan.spec.id === "bullet/readback-review-table"));
const originalSpecs = originalPlans.flatMap((plan) => plan.specs);
const onContLine = (each: (typeof allSpecs)[number]) => [each.from, each.to].some((place) => place?.name.startsWith("cont-"));
want(
  "5 original continuation-line cases keep their ids after the original marker-line cases",
  Math.max(...originalSpecs.filter((each) => !onContLine(each)).map((each) => each.id)) <
    Math.min(...originalSpecs.filter(onContLine).map((each) => each.id)),
  true
);
want("5 all 95,548 original case ids stay before the appended reviewer cases", [
  originalSpecs.length,
  Math.min(...originalSpecs.map((each) => each.id)),
  Math.max(...originalSpecs.map((each) => each.id)),
  new Set(originalSpecs.map((each) => each.id)).size,
  Math.min(...plans.slice(originalPlans.length).flatMap((plan) => plan.specs.map((each) => each.id))),
], [95548, 0, 95547, 95548, 95548]);
const v77Plans = plans.slice(
  originalPlans.length,
  plans.findIndex((plan) => plan.spec.id === "bullet/readback-v78-padded-empty-para")
);
const v77Specs = v77Plans.flatMap((plan) => plan.specs);
want("5 all 476 plan v77 case ids stay before the appended plan v78 cases", [
  v77Plans.length,
  v77Specs.length,
  Math.min(...v77Specs.map((each) => each.id)),
  Math.max(...v77Specs.map((each) => each.id)),
  new Set(v77Specs.map((each) => each.id)).size,
  Math.min(...plans.slice(originalPlans.length + v77Plans.length).flatMap((plan) => plan.specs.map((each) => each.id))),
], [7, 476, 95548, 96023, 476, 96024]);
const tabPlansStart = plans.findIndex((plan) => plan.spec.id === "bullet/empty-tab-sibling");
const v82PlansStart = plans.findIndex((plan) => plan.spec.id === "bullet/v82-empty-tab-space");
const v78Plans = plans.slice(originalPlans.length + v77Plans.length, tabPlansStart);
const v78Specs = v78Plans.flatMap((plan) => plan.specs);
want("5 all 665 plan v78 case ids stay before the tab texts", [
  v78Plans.length,
  v78Specs.length,
  Math.min(...v78Specs.map((each) => each.id)),
  Math.max(...v78Specs.map((each) => each.id)),
  new Set(v78Specs.map((each) => each.id)).size,
  Math.min(...plans.slice(tabPlansStart).flatMap((plan) => plan.specs.map((each) => each.id))),
], [9, 665, 96024, 96688, 665, 96689]);
const tabSpecs = plans.slice(tabPlansStart, v82PlansStart).flatMap((plan) => plan.specs);
want("5 all 297 spec v71 tab case ids stay before the plan v82 texts", [
  v82PlansStart - tabPlansStart,
  tabSpecs.length,
  Math.min(...tabSpecs.map((each) => each.id)),
  Math.max(...tabSpecs.map((each) => each.id)),
  new Set(tabSpecs.map((each) => each.id)).size,
  Math.min(...plans.slice(v82PlansStart).flatMap((plan) => plan.specs.map((each) => each.id))),
], [3, 297, 96689, 96985, 297, 96986]);
const v83PlansStart = plans.findIndex((plan) => plan.spec.id === "bullet/v83-tab-indent-paragraph");
const v82Specs = plans.slice(v82PlansStart, v83PlansStart).flatMap((plan) => plan.specs);
want("5 all 513 plan v82 case ids stay before the plan v83 texts", [
  v83PlansStart - v82PlansStart,
  v82Specs.length,
  Math.min(...v82Specs.map((each) => each.id)),
  Math.max(...v82Specs.map((each) => each.id)),
  new Set(v82Specs.map((each) => each.id)).size,
  Math.min(...plans.slice(v83PlansStart).flatMap((plan) => plan.specs.map((each) => each.id))),
], [9, 513, 96986, 97498, 513, 97499]);
const codeBoundaryStart = plans.findIndex((plan) => plan.spec.id === "bullet/code-boundary-lift");
const v83Specs = plans.slice(v83PlansStart, codeBoundaryStart).flatMap((plan) => plan.specs);
want("5 all 156 plan v83 case ids stay before the code-boundary texts", [
  codeBoundaryStart - v83PlansStart,
  v83Specs.length,
  Math.min(...v83Specs.map((each) => each.id)),
  Math.max(...v83Specs.map((each) => each.id)),
  new Set(v83Specs.map((each) => each.id)).size,
  Math.min(...plans.slice(codeBoundaryStart).flatMap((plan) => plan.specs.map((each) => each.id))),
], [2, 156, 97499, 97654, 156, 97655]);
const oldSpecs = plans.slice(0, codeBoundaryStart).flatMap((plan) => plan.specs);
const oldIds = oldSpecs.map((each) => each.id).sort((a, b) => a - b);
want("5 every old id 0–97654 is present exactly once", [oldIds.length, oldIds.findIndex((id, index) => id !== index)], [97655, -1]);
want("5 tab texts appended without excluding an existing shape", plans.slice(tabPlansStart, v82PlansStart).map((plan) => [plan.spec.id, plan.spec.text]), [
  ["bullet/empty-tab-sibling", "- Alpha\n  -\t\n  - Charlie"],
  ["numbered/empty-tab-sibling", "1. Alpha\n   1.\t\n   1. Charlie"],
  ["mixed/empty-tab-equal-column", equalColumnTab],
]);
want("5 plan v82 texts appended after the tab texts, none excluded", plans.slice(v82PlansStart, v83PlansStart).map((plan) => [plan.spec.id, plan.spec.text]), [
  ["bullet/v82-empty-tab-space", "- Alpha\n  -\t \n  - Charlie"],
  ["numbered/v82-empty-tab-space", "1. Alpha\n   1.\t \n   1. Charlie"],
  ["bullet/v82-empty-tab-tab", "- Alpha\n  -\t\t\n  - Charlie"],
  ["numbered/v82-empty-tab-tab", "1. Alpha\n   1.\t\t\n   1. Charlie"],
  ["bullet/v82-code-partial-tab", "- Alpha\n- Bravo\n\n  ```\n  x\n\t\n  ```"],
  ["bullet/v82-code-full-tab", "- Alpha\n- Bravo\n\n  ```\n  x\n  \t\n  ```"],
  ["numbered/v82-newline-code-spaces", "9. Alpha\n   ```\n   x\n       \n   ```"],
  ["numbered/v82-newline-code-partial-tab", "9. Alpha\n   ```\n   x\n\t\n   ```"],
  ["numbered/v82-newline-code-full-tab", "9. Alpha\n   ```\n   x\n   \t\n   ```"],
]);
want("5 plan v83 texts appended after the plan v82 texts, none excluded", plans.slice(v83PlansStart, codeBoundaryStart).map((plan) => [plan.spec.id, plan.spec.text]), [
  ["bullet/v83-tab-indent-paragraph", "- a\n- b\n\n  \tcode"],
  ["bullet/v83-tab-indent-child", "- a\n- b\n  \t- c"],
]);
want("5 code-boundary and plan v85 texts appended last, only plan v87's four HTML texts left out", plans.slice(codeBoundaryStart).map((plan) => [plan.spec.id, plan.spec.kind, plan.spec.text]), [
  ["bullet/code-boundary-lift", "bullet", "- a\n  - b\n\n    \tcode"],
  ["bullet/code-boundary-sink", "bullet", "- a\n- b\n\n  \t  code"],
  ["bullet/code-boundary-lift-more", "bullet", "- a\n  - b\n\n        code\n    \t  more"],
  ["bullet/code-boundary-nested", "bullet", "- a\n- b\n  - c\n\n    \tcode"],
  ["bullet/code-boundary-tab-container", "bullet", "- a\n- b\n\n\t  \tcode"],
  ["bullet/code-boundary-tab-inside", "bullet", "- a\n- b\n\n  \t\tcode"],
  ["bullet/fence-close-tab", "bullet", "- a\n- b\n\n  ```\n  x\n  \t```"],
  ["bullet/fence-unclosed-tab", "bullet", "- a\n- b\n\n  ```\n  x\n  \t  ```"],
  ["numbered/fence-close-newline", "numbered", "9. Alpha\n\n   ```\n   x\n   \t```"],
  ["bullet/fence-nested-sink", "bullet", "- a\n- b\n  - c\n    ```\n  \tx\n    ```"],
  ["bullet/fence-nested-lift", "bullet", "- a\n  - b\n    - c\n      ```\n     \tx\n      ```"],
  ["bullet/fence-open-sibling", "bullet", "- a\n- b\n  ```\n  x\n  y\n- c"],
  ["bullet/fence-open-sibling-tilde", "bullet", "- a\n- b\n  ~~~\n  x\n  y\n- c"],
  ["bullet/fence-open-sibling-lift", "bullet", "- a\n  - b\n    ```\n    x\n- c"],
  ["mixed/newline-nested-fence", "mixed", "9. a\n\t- c\n\t\t- d\n\n\t\t  ```\n\t\t  x\n\t\t  ```"],
  ["numbered/newline-fence-tab", "numbered", "9. a\n     ```\n   \tx\n     ```"],
  ["mixed/newline-99-nested-fence", "mixed", "99. a\n\t- c\n\t\t- d\n\n\t\t  ```\n\t\t  x\n\t\t  ```"],
  ["numbered/newline-99-fence-tab", "numbered", "99. a\n     ```\n   \tx\n     ```"],
  ["mixed/newline-nested-9-nested-fence", "mixed", "- x\n\n  9. a\n\t  - c\n\t\t  - d\n\n\t\t    ```\n\t\t    x\n\t\t    ```"],
  ["mixed/newline-nested-9-fence-tab", "mixed", "- x\n\n  9. a\n       ```\n     \tx\n       ```"],
]);
const ownMarkerPlans = plans.filter((plan) => plan.spec.id.split("/")[1].startsWith("own-marker-"));
want(
  "5 the own-marker- texts, and the places of their marker line under Alpha",
  ownMarkerPlans.map((plan) => [plan.spec.text, [...plan.items[0].contPlaces.keys()]]),
  [
    ["* Alpha\n  *\n* Charlie", ["cont-1-start", "cont-1-end"]],
    ["+ Alpha\n  +\n+ Charlie", ["cont-1-start", "cont-1-end"]],
    ["1. Alpha\n   1.\n2. Charlie", ["cont-1-start", "cont-1-end"]],
    ["- Alpha\n  -\n- Charlie", ["cont-1-start", "cont-1-end"]],
    ["- [ ] Alpha\n  -\n- [x] Charlie", ["cont-1-start", "cont-1-end"]],
  ]
);
// (2)'s reading of a line of only the item's own marker under its words, where CommonMark starts
// no item, applies to these five texts, plan v78's five padded empty sub-items and the two
// tab-padded sub-items. A bare `-` at column 0 (`empty-bare`) and a marker that is not the item's
// own (`lazy-marker-*`, or `10.` under `9. Alpha`) are none.
const v78OwnMarkerIds = [
  "bullet/readback-v78-padded-empty-para",
  "bullet/readback-v78-padded-empty-code",
  "numbered/readback-v78-padded-empty-para",
  "bullet/readback-v78-padded-empty-sibling",
  "numbered/readback-v78-padded-empty-sibling",
];
want(
  "5 the texts of the set with a line of only the item's own marker under its words",
  plans.filter((plan) => ownMarkerUnderWords(plan.spec.text, parse(plan.spec.text)) !== undefined).map((plan) => plan.spec.id),
  [
    ...ownMarkerPlans.map((plan) => plan.spec.id),
    ...v78OwnMarkerIds,
    "bullet/empty-tab-sibling",
    "numbered/empty-tab-sibling",
    "bullet/v82-empty-tab-space",
    "numbered/v82-empty-tab-space",
    "bullet/v82-empty-tab-tab",
    "numbered/v82-empty-tab-tab",
  ]
);
// A table inside a list item: a table row is no list item line, so no place stands in one, as
// none stands on a line outside a list; the carets are on Alpha's and Foxtrot's lines only. Both
// boxes read the table as a block of Alpha's item, its cells' words row by row (`tableWords`).
const tablePlan = plans.find((each) => each.spec.id === "bullet/table-in-item");
assert.ok(tablePlan !== undefined, "bullet/table-in-item generated");
const lineOf = (text: string, offset: number) => text.slice(0, offset).split("\n").length;
want(
  "5 the table text's places stand on Alpha's and Foxtrot's lines only, none in a table row",
  [
    ...new Set(
      tablePlan.specs
        .flatMap((each) => [each.from, each.to])
        .flatMap((place) => (place === undefined ? [] : [lineOf(tablePlan.spec.text, offsetOf(tablePlan.items, place))]))
    ),
  ].sort(),
  [1, 5]
);
want("5 the table read as a block of Alpha's item", readBlocks(tablePlan.spec.text), [["table", "Bravo | Charlie\nDelta | Echo", "Alpha", 1, 0, 1]]);
// An item of the outer list written two spaces in after an empty item and a blank line is a
// sibling of Alpha, and the paragraph after it at the same indent stands after the list.
const siblingPlan = plans.find((each) => each.spec.id === "bullet/indented-sibling-2");
assert.ok(siblingPlan !== undefined, "bullet/indented-sibling-2 generated");
want(
  "5 the sibling two spaces in, and the paragraph after the list",
  [read(siblingPlan.spec.text), readBlocks(siblingPlan.spec.text)],
  [[["Alpha", null, 1, null], ["", null, 1, null], ["Bravo", null, 1, null]], [["paragraph", "Para", null, 0, 0, 3]]]
);
// A list item line is the item's marker line or a line of its own paragraph (spec v49): a line
// that GFM reads as part of a heading, a quote, a table or code inside an item has no place, also
// an item's marker line (`ItemPlaces.itemLine`). A block around the list, as the quote of
// `> - Bravo`, takes no place away, and the bare `-` that GFM reads as the underline of an item's
// words keeps the box's reading (difference (2)).
want(
  "5 the first item's list item line, places and continuation places, by the block its marker line opens",
  ["- # Bravo", "- > Bravo", "- ```\n  x\n  ```", "-     code", "- | a |\n  | - |", "- Bravo", "> - Bravo", "- Alpha\n  -"].map((text) => {
    const [item] = itemPlaces(text, parse(text), isReference);
    return [text, item.itemLine, item.places.size, item.contPlaces.size];
  }),
  [
    ["- # Bravo", false, 0, 0],
    ["- > Bravo", false, 0, 0],
    ["- ```\n  x\n  ```", false, 0, 0],
    ["-     code", false, 0, 0],
    ["- | a |\n  | - |", false, 0, 0],
    ["- Bravo", true, 5, 0],
    ["> - Bravo", true, 5, 0],
    ["- Alpha\n  -", true, 3, 2],
  ]
);
// Across the set, no place stands on a line that GFM reads as part of a heading, a quote, a table
// or code inside an item (not inside a deeper item), but Alpha's two lines in the two
// `own-marker-dash` texts, plan v78's three padded `-` texts and the tab-padded `-`, which the box reads as an
// item's words and an empty item.
// A node's end offset is exclusive: an unclosed fence that a sibling's marker line closes ends at
// that line's start, which is the sibling's line, not the fence's.
const blockLines = (text: string): Set<number> => {
  const lines = new Set<number>();
  const visit = (node: MdNode, inItem: boolean) => {
    for (const child of node.children ?? []) {
      const start = child.position?.start.offset;
      const end = child.position?.end?.offset;
      if (inItem && ["heading", "blockquote", "table", "code"].includes(child.type) && start !== undefined && end !== undefined) {
        for (let line = lineOf(text, start); line <= lineOf(text, Math.max(start, end - 1)); line++) lines.add(line);
      } else visit(child, child.type === "listItem" || (inItem && child.type !== "list"));
    }
  };
  visit(parse(text), false);
  return lines;
};
want(
  "5 the places of the set on lines of a heading, a quote, a table or code inside an item",
  plans.flatMap((plan) => {
    const lines = blockLines(plan.spec.text);
    const onBlocks = plan.specs
      .flatMap((each) => [each.from, each.to])
      .flatMap((place) => (place === undefined ? [] : [lineOf(plan.spec.text, offsetOf(plan.items, place))]))
      .filter((line) => lines.has(line));
    return [...new Set(onBlocks)].sort().map((line) => `${plan.spec.id}:${line}`);
  }),
  [
    "bullet/own-marker-dash:1",
    "bullet/own-marker-dash:2",
    "task/own-marker-dash:1",
    "task/own-marker-dash:2",
    "bullet/readback-v78-padded-empty-para:1",
    "bullet/readback-v78-padded-empty-para:2",
    "bullet/readback-v78-padded-empty-code:1",
    "bullet/readback-v78-padded-empty-code:2",
    "bullet/readback-v78-padded-empty-sibling:1",
    "bullet/readback-v78-padded-empty-sibling:2",
    "bullet/empty-tab-sibling:1",
    "bullet/empty-tab-sibling:2",
    "bullet/v82-empty-tab-space:1",
    "bullet/v82-empty-tab-space:2",
    "bullet/v82-empty-tab-tab:1",
    "bullet/v82-empty-tab-tab:2",
  ]
);
// The `marker-` texts: the item whose marker line opens a heading or a quote has no place and no
// case; Alpha's and Charlie's lines have every key family. Both boxes read that item as one with
// no words of its own, and the heading, or the quote and its paragraph, as blocks of it.
const markerPlans = plans.filter((plan) => plan.spec.shape.startsWith("marker-"));
want(
  "5 the marker- texts: each item's list item line and places, and the items the cases stand on",
  markerPlans.map((plan) => [
    plan.spec.id,
    plan.items.map((item) => [item.itemLine, item.places.size]),
    [...new Set(plan.specs.flatMap((each) => [each.from, each.to]).flatMap((place) => (place === undefined ? [] : [place.item])))].sort(),
  ]),
  markerPlans.map((plan) => [plan.spec.id, [[true, 5], [false, 0], [true, 5]], [0, 2]])
);
want(
  "5 the marker- texts have every key family",
  markerPlans.map((plan) => [...new Set(plan.specs.map((each) => `${each.key} ${each.scope}`))].sort()),
  markerPlans.map(() => ["Enter caret", "Enter mid-line", "Shift-Tab caret", "Shift-Tab selection", "Tab caret", "Tab selection"])
);
want(
  "5 the marker- texts read: that item has no words of its own, its heading or its quote and paragraph are its blocks",
  markerPlans.map((plan) => [plan.spec.id, read(plan.spec.text)[1], readBlocks(plan.spec.text)]),
  [
    ["bullet/marker-heading", ["", null, 1, null], [["heading-1", "Bravo Delta", "", 1, 0, 2]]],
    ["bullet/marker-heading-2", ["", null, 1, null], [["heading-2", "Bravo Delta", "", 1, 0, 2]]],
    ["bullet/marker-quote", ["", null, 1, null], [["blockquote", "", "", 1, 0, 2], ["paragraph", "Bravo Delta", "", 1, 1, 2]]],
    ["bullet/marker-quote-lines", ["", null, 1, null], [["blockquote", "", "", 1, 0, 2], ["paragraph", "Bravo\nDelta", "", 1, 1, 2]]],
    ["numbered/marker-heading", ["", null, 1, null], [["heading-1", "Bravo Delta", "", 1, 0, 2]]],
    ["numbered/marker-quote", ["", null, 1, null], [["blockquote", "", "", 1, 0, 2], ["paragraph", "Bravo Delta", "", 1, 1, 2]]],
    ["bullet/marker-heading-nested", ["", "Alpha", 2, null], [["heading-1", "Bravo Delta", "", 2, 0, 2]]],
  ]
);

// 7. A selection end inside a unit is read at the unit's nearer edge (R7), for the editor too, while
//    a caret at the same place keeps its own offset. Case 20593 of a full Go run: the
//    editor, given the end inside the link's words, lifted Bravo with its children where the
//    textarea lifts Charlie alone.
const goCase = plans.flatMap((plan) => plan.specs.map((spec) => ({ plan, spec }))).find((each) => each.spec.id === 20593);
assert.ok(goCase !== undefined, "case 20593 generated");
const goText = "- Alpha\n  - Bravo [ref text][]\n    - Charlie\n  - Delta\n- Echo\n\n[ref text]: https://example.com";
want("7 case 20593 is the Go run's case", [goCase.plan.spec.text, goCase.spec.key, placeLabel(goCase.spec)], [goText, "Shift-Tab", "2:col-17..3:word-middle"]);
const referenceEnd = goText.indexOf("[ref text][]") + "[ref text][]".length;
const goEnds = [goCase.spec.from, goCase.spec.to ?? goCase.spec.from].map((place) => ({
  at: offsetOf(goCase.plan.items, place),
  read: r7Offset(goText, goCase.plan.items, place, goCase.spec.key, goCase.spec.scope),
}));
want("7 its start, inside the collapsed reference, reads at the reference's end", goEnds[0], { at: referenceEnd - 5, read: referenceEnd });
want("7 its end, in Charlie's word, reads where it is", goEnds[1].read, goEnds[1].at);
want(
  "7 a Shift-Tab caret at the same place keeps its own offset",
  r7Offset(goText, goCase.plan.items, goCase.spec.from, "Shift-Tab", "caret"),
  referenceEnd - 5
);
// A code span inside a link, its code going on past the marker line: an offset right after the
// link's `[` and the span's backtick is the start of the code's words in the editor, as an offset
// in other delimiters is, and each offset further in counts the code's characters, a line break
// with the indent after it as one. A kept caret there stands at the code span's edge, so words
// typed inside the code in the box and before it in the editor are (7); words the editor typed one
// character further in differ.
const codePlan = plans.find((each) => each.spec.id === "numbered/tester17-link-code-inside");
assert.ok(codePlan !== undefined, "numbered/tester17-link-code-inside generated");
const codeItem = codePlan.items[1];
const codeText = codePlan.spec.text;
const codeMiddle = offsetOf(codePlan.items, { item: 1, name: "word-middle" });
want("7 the code span's word-middle stands right after [`", codeText.slice(codeItem.wordsStart, codeMiddle), "[`");
want("7 there the editor's caret is the start of the code's words", editorPlace(codeItem, 0, codeMiddle, false), 0);
want("7 one character further, after c", editorPlace(codeItem, 0, codeMiddle + 1, false), 1);
want(
  "7 at the marker line's end, after o, of the code's 5 characters",
  [editorPlace(codeItem, 0, codeItem.lineEnd, false), codeItem.paragraphSize],
  [2, 5]
);
want("7 a caret right after [` is kept at the code span's edge", keptCaret(codeText, codeMiddle), { kept: true, where: "edge" });
const codeTyped = (editor: string) =>
  classOf({
    afterTyping: true,
    beforeTyping: { caret: codeMiddle, text: codeText },
    box: codeText.replace("`co", "`Zedco"),
    editor,
    key: "Shift-Tab",
    personCaret: keptCaret(codeText, codeMiddle),
  });
want(
  "7 Zed typed there, in the code in the box and before it in the editor, is (7)",
  codeTyped("1. Alpha\n2. [Zed`co\nde`](https://x.y)\n3. Charlie\n"),
  "typed-at-person-caret"
);
want("7 Zed the editor typed after c differs", codeTyped("1. Alpha\n2. [`cZedo\nde`](https://x.y)\n3. Charlie\n"), "differs");
// The places of a line that continues an item's paragraph map into it as its other words do: the
// line break, with the next line's quotes and indent, is one character, the soft break. In
// `> - Bravo` / `>   Indented`, the line's start is right after Bravo's soft break, the middle of
// Indented four characters on, and the line's end the paragraph's end; a lazy line at column 0
// starts right after the soft break too.
const contQuoted = plans.find((each) => each.spec.id === "bullet/cont-quoted");
assert.ok(contQuoted !== undefined, "bullet/cont-quoted generated");
const contQuotedItem = contQuoted.items[1];
const contOffsets = [...contQuotedItem.contPlaces.values()];
want(
  "7 the quoted continuation line's start, middle and end",
  contOffsets.map((at) => contQuoted.spec.text.slice(at - 2, at + 2)),
  ["  In", "dent", "ed\n>"]
);
want(
  "7 in the editor: after the soft break, inside Indented, at the paragraph's end",
  [...contOffsets.map((at) => editorPlace(contQuotedItem, 0, at, false)), contQuotedItem.paragraphSize],
  [6, 10, 14, 14]
);
const contLazy = plans.find((each) => each.spec.id === "bullet/cont-lazy");
assert.ok(contLazy !== undefined, "bullet/cont-lazy generated");
want(
  "7 the lazy line's start, at column 0, is right after the soft break",
  editorPlace(contLazy.items[1], 0, offsetOf(contLazy.items, { item: 1, name: "cont-1-start" }), false),
  6
);
// Enter on a continuation line inside a construct the editor holds as one unit reads at the
// unit's nearer edge, its start only where the unit goes on past that line: in `- [Bold` /
// `  text][]`, a collapsed reference that ends on the continuation line, the line's start reads at
// the reference's end, while Enter at the marker line's end, inside it too, reads at its start.
const refPlan = plans.find((each) => each.spec.id === "bullet/tester17-reference-collapsed-end");
assert.ok(refPlan !== undefined, "bullet/tester17-reference-collapsed-end generated");
const refText = refPlan.spec.text;
const refStart = refText.indexOf("[Bold");
const refEnd = refText.indexOf("][]") + 3;
want(
  "7 Enter at the continuation line's start inside the reference reads at its end",
  r7Offset(refText, refPlan.items, { item: 1, name: "cont-1-start" }, "Enter", "mid-line"),
  refEnd
);
want(
  "7 Enter at the marker line's end inside it reads at its start",
  r7Offset(refText, refPlan.items, { item: 1, name: "line-end" }, "Enter", "caret"),
  refStart
);

// 8. The word shapes, each put in along each path. In a box with no listener every path types
//    plainly, the caret after the words. A line break among keys typed one by one is the box's
//    newline key, an Enter keydown to the host's `textareaListNewline`; one insertText, a paste, a
//    drop and a composition of the same words put the line break in as it is.
want("8 the word shapes", [...WORD_SHAPES], [
  "Zed",
  " Zed",
  "Zed ",
  "Zed\nMore",
  "\nZed",
  "- Zed",
  "1. Zed",
  "**Zed**",
  "*Zed",
  "  Zed",
  "   Zed",
  "\n\nZed",
  " \nZed",
  "Zed\n",
  "Zed\n\nMore",
]);
want("8 each holds Zed once", WORD_SHAPES.map((words) => words.split("Zed").length - 1), WORD_SHAPES.map(() => 1));
const alpha = "- Alpha";
const typeShapes = async (helper: TypingHelper) => {
  const shapes = await openTyping(happyDom, helper);
  try {
    return WORD_SHAPES.map((words) => ({ paths: shapes.type(alpha, alpha.length, words), words }));
  } finally {
    await shapes.close();
  }
};
const plainShapes = await typeShapes({});
want(
  "8 no listener: each word shape along each path is the words at the caret, the caret after them",
  plainShapes.flatMap(({ words, paths }) =>
    paths
      .filter((each) => each.text !== alpha + words || each.caret !== alpha.length + words.length)
      .map((each) => `${JSON.stringify(words)} ${each.path}`)
  ),
  []
);
// A stand-in of the host's `textareaListNewline`: a new item at the caret by one native insertText,
// recording each key and the box's newline key it was given.
const pressed: string[] = [];
const keyed = await typeShapes({
  textareaListNewline: (event, field, newlineKey) => {
    pressed.push(`${event.key} ${newlineKey}`);
    const at = field.selectionStart;
    field.ownerDocument.execCommand("insertText", false, "\n- ");
    field.setSelectionRange(at + 3, at + 3);
    event.preventDefault();
    return true;
  },
});
const textsOf = (words: string, shapes: readonly { words: string; paths: readonly PathTyped[] }[]) =>
  texts(shapes.find((each) => each.words === words)?.paths ?? []);
want("8 a line break among keys is the box's newline key, the other paths put it in as it is", textsOf("Zed\nMore", keyed), {
  composition: "- AlphaZed\nMore",
  drop: "- AlphaZed\nMore",
  "insert-text": "- AlphaZed\nMore",
  keys: "- AlphaZed\n- More",
  paste: "- AlphaZed\nMore",
});
want("8 a line break before the words among keys is the newline key too", textsOf("\nZed", keyed).keys, "- Alpha\n- Zed");
// One per line break among the keys of every shape: `Zed\nMore`, `\nZed`, ` \nZed` and `Zed\n`
// one each, `\n\nZed` and `Zed\n\nMore` two each.
want(
  "8 the newline key is an Enter keydown with the box's newline key, once per line break among keys",
  pressed,
  Array.from({ length: 8 }, () => "Enter Enter")
);
const declined = await typeShapes({ textareaListNewline: () => false });
want("8 a newline key the host does not take is the browser's own line break", textsOf("Zed\nMore", declined).keys, "- AlphaZed\nMore");
const editOnly = await typeShapes({ listNewlineEdit: (_text, caret) => ({ caret: caret + 3, end: caret, start: caret, text: "\n- " }) });
want("8 a checkout with only listNewlineEdit: its edit, as the Enter stage applies it", textsOf("Zed\nMore", editOnly).keys, "- AlphaZed\n- More");
// A typed case holds its caret's word shapes, each along each path once (the coverage's test).
const full = WORD_SHAPES.map((words) => ({ paths: TYPING_PATHS.map((path) => ({ path })), words }));
want("8 every word shape along every path once", holdsShapesAndPaths(full, WORD_SHAPES), true);
want("8 a word shape missing", holdsShapesAndPaths(full.slice(1), WORD_SHAPES), false);
want("8 a word shape twice, in another's place", holdsShapesAndPaths(full.map((each, index) => (index === 0 ? full[1] : each)), WORD_SHAPES), false);
want(
  "8 a word shape short of a path",
  holdsShapesAndPaths(full.map((each, index) => (index === 3 ? { ...each, paths: each.paths.slice(1) } : each)), WORD_SHAPES),
  false
);
want(
  "8 a path twice, in another's place",
  holdsShapesAndPaths(full.map((each, index) => (index === 3 ? { ...each, paths: [each.paths[1], ...each.paths.slice(1)] } : each)), WORD_SHAPES),
  false
);
want("8 `Zed` alone along every path, at a caret that takes it alone", holdsShapesAndPaths(full.slice(0, 1), ["Zed"]), true);
want("8 every word shape at a caret that takes `Zed` alone", holdsShapesAndPaths(full, ["Zed"]), false);
// A case is typed after only where its key changed both the textarea's text and the editor's
// document (`typedStage`; the editor's two documents are indices of the store, one for equal
// documents): typing after a key that changed nothing in one box is outside R7 (spec v49), and the
// case is compared right after the key only. A key a box did not take changed nothing there.
want("8 a key that changed both boxes is typed after", typedStage("- Alpha", "- Alpha\n- ", { before: 0, doc: 1 }), true);
want("8 a key that changed the box's text only is not", typedStage("- Alpha", "  - Alpha", { before: 3, doc: 3 }), false);
want("8 a key that changed the editor's document only is not", typedStage("- Alpha", "- Alpha", { before: 0, doc: 1 }), false);

// 9. The editor's side of each path (`Editor.put`), in the checkout's Proof editor: keys one at a
//    time through ProseMirror's typing path, a line break as Enter; one insertText and a
//    composition through it at once; a paste and a drop through the editor's paste, whose
//    clipboard plugin parses text/plain as Markdown. Each word shape and path starts from the
//    editor's state right after the key, which gives what a fresh editor's press gives.
const { editor, helper } = await loadEditor(root);
// The checkout's own box in the DOM: its listener, and its `textareaListNewline` for a line break
// among keys, which makes a new item at the end of an item's words.
want(
  "9 the checkout's own newline key takes a line break among keys",
  [typeof helper.textareaListNewline, textsOf("Zed\nMore", await typeShapes(helper)).keys],
  ["function", "- AlphaZed\n- More"]
);
// The editor over a table inside a list item holds it as a block of the item, which its readers
// read as GFM's (`editorBlocks`).
let tableInEditor: unknown = undefined;
await editor.open(tablePlan.spec.text, ({ view }) => {
  tableInEditor = editorBlocks(view.state.doc);
});
want("9 the editor's table in an item reads as GFM's block of Alpha", tableInEditor, readBlocks(tablePlan.spec.text));
// The live editor initially loads a header-only table with one body row holding zero cells.
// A′ reads it as the same empty row of the header's width, not as a row with zero columns.
for (const text of ["| c | d |\n| - | - |", "- a\n- b\n\n  | c | d |\n  | - | - |\nx | y"]) {
  let blocks: unknown = undefined;
  await editor.open(text, ({ view }) => {
    blocks = editorBlocks(view.state.doc);
  });
  want(`9 a header-only table's live document and Markdown read alike: ${JSON.stringify(text)}`, blocks, readBlocks(text));
}
// Plan v82's generated code texts start matched: the editor reads their items and blocks as the
// comparison's readers read the textarea, so the real run compares their keys.
const v82CodeIds = [
  "bullet/v82-code-partial-tab",
  "bullet/v82-code-full-tab",
  "numbered/v82-newline-code-spaces",
  "numbered/v82-newline-code-partial-tab",
  "numbered/v82-newline-code-full-tab",
];
const v82Baselines: [string, boolean, boolean][] = [];
for (const id of v82CodeIds) {
  const text = plans.find((plan) => plan.spec.id === id)?.spec.text;
  assert.ok(text !== undefined, `${id} generated`);
  await editor.open(text, ({ view }) => {
    v82Baselines.push([id, sameItems(editorItems(view.state.doc).map((each) => each.item), read(text)), sameBlocks(editorBlocks(view.state.doc), readBlocks(text))]);
  });
}
want("9 the plan v82 code texts' editor baselines read as GFM's", v82Baselines, v82CodeIds.map((id) => [id, true, true]));
// So do the code-boundary and plan v85 texts, tabs in their indents included; this row is
// checked last, after every other row has run. Plan v87 took the four HTML texts out of the set:
// the editor holds their HTML block as a paragraph, so the documents differ before any key.
const boundaryPlans = plans.slice(codeBoundaryStart);
const boundaryBaselines: [string, boolean, boolean][] = [];
for (const plan of boundaryPlans) {
  await editor.open(plan.spec.text, ({ view }) => {
    boundaryBaselines.push([plan.spec.id, sameItems(editorItems(view.state.doc).map((each) => each.item), read(plan.spec.text)), sameBlocks(editorBlocks(view.state.doc), readBlocks(plan.spec.text))]);
  });
}
// The editor over each `marker-` text holds the heading's or the quote's item as an empty
// paragraph and then that block, whose items and blocks read as GFM's.
const markerInEditor: boolean[] = [];
for (const plan of markerPlans) {
  await editor.open(plan.spec.text, ({ view }) => {
    const items = editorItems(view.state.doc).map((each) => each.item);
    markerInEditor.push(sameItems(items, read(plan.spec.text)) && sameBlocks(editorBlocks(view.state.doc), readBlocks(plan.spec.text)));
  });
}
want("9 the editor's items and blocks of each marker- text read as GFM's", markerInEditor, markerPlans.map(() => true));
const seedFlat = "- Alpha\n- Bravo\n- Charlie";
/** Enter at the end of Bravo's words in a fresh editor, then `then` with the editor after it. */
const afterEnter = (then: (opened: MarksEditor) => void) =>
  editor.open(seedFlat, (opened) => {
    const bravo = editorItems(opened.view.state.doc)[1];
    const end = (bravo.paragraphStart ?? 0) + bravo.paragraphSize;
    editor.select(opened.view, end, end);
    editor.pressKey(opened.view, "Enter");
    then(opened);
  });
const fromAfterKey = new Map<string, string>();
// The editor's own document after one insertText of `**Zed**`, read as its items.
let strongDocument: string[] = [];
await afterEnter(({ view, handle }) => {
  const afterKey = view.state;
  for (const words of WORD_SHAPES) {
    for (const path of TYPING_PATHS) {
      view.updateState(afterKey);
      editor.put(view, path, words);
      fromAfterKey.set(`${words} ${path}`, handle.getMarkdown());
      if (words === "**Zed**" && path === "insert-text")
        strongDocument = editorItems(view.state.doc).map(({ item: [own, , depth] }) => `${depth}:${own}`);
    }
  }
});
const unlikeFresh: string[] = [];
for (const words of WORD_SHAPES) {
  for (const path of TYPING_PATHS) {
    await afterEnter(({ view, handle }) => {
      editor.put(view, path, words);
      if (handle.getMarkdown() !== fromAfterKey.get(`${words} ${path}`)) unlikeFresh.push(`${JSON.stringify(words)} ${path}`);
    });
  }
}
want("9 each word shape along each path from the state after the key is what a fresh editor gives", unlikeFresh, []);
let notPutBack = "";
await afterEnter(({ view, handle }) => {
  editor.put(view, "insert-text", "Zed");
  editor.put(view, "insert-text", " Zed");
  notPutBack = handle.getMarkdown();
});
want("9 without the state put back, the next words land after the last", notPutBack === fromAfterKey.get(" Zed insert-text"), false);
const markdownOf = (words: string, path: TypingPath) => fromAfterKey.get(`${words} ${path}`) ?? "";
const itemsOf = (markdown: string) => read(markdown).map(([words, , depth]) => `${depth}:${words.replace(/\s+/g, " ")}`);
want("9 a paste of `- Zed` gives a list item, not the words", itemsOf(markdownOf("- Zed", "paste")), ["1:Alpha", "1:Bravo", "1:Zed", "1:Charlie"]);
want("9 one insertText of `- Zed` gives the words `- Zed`", itemsOf(markdownOf("- Zed", "insert-text")), ["1:Alpha", "1:Bravo", "1:- Zed", "1:Charlie"]);
want(
  "9 character input runs the strong input rule",
  itemsOf(markdownOf("**Zed**", "keys")),
  ["1:Alpha", "1:Bravo", "1:**Zed**", "1:Charlie"]
);
want(
  "9 one whole marked string is not substituted for character input",
  markdownOf("**Zed**", "insert-text") === markdownOf("**Zed**", "keys"),
  false
);
// The document itself loses the words, not only its Markdown: so the rule of the lost `Zed`
// stays beside the document's own reading for `editor-defect` (section 10).
want("9 one insertText of `**Zed**` leaves the document's new item empty", strongDocument, ["1:Alpha", "1:Bravo", "1:", "1:Charlie"]);
want("9 a line break among keys is Enter: a new item", itemsOf(markdownOf("Zed\nMore", "keys")), ["1:Alpha", "1:Bravo", "1:Zed", "1:More", "1:Charlie"]);
want("9 one insertText of the same words: one item", itemsOf(markdownOf("Zed\nMore", "insert-text")), ["1:Alpha", "1:Bravo", "1:Zed More", "1:Charlie"]);
want(
  "9 a drop is the editor's paste, a composition its one insertText",
  WORD_SHAPES.filter(
    (words) => markdownOf(words, "drop") !== markdownOf(words, "paste") || markdownOf(words, "composition") !== markdownOf(words, "insert-text")
  ),
  []
);
// Each path is compared with the editor's document along that path: one box text against two.
const pastedBox = "- Alpha\n- Bravo\n- Zed\n- Charlie";
want(
  "9 a box text against the editor's paste",
  classOf({ afterTyping: true, box: pastedBox, editor: markdownOf("- Zed", "paste"), typing: { path: "paste", pathDiffers: false, words: "- Zed" } }),
  "same"
);
want(
  "9 the same box text against the editor's one insertText",
  classOf({
    afterTyping: true,
    box: pastedBox,
    editor: markdownOf("- Zed", "insert-text"),
    typing: { path: "insert-text", pathDiffers: false, words: "- Zed" },
  }),
  "differs"
);

// 10. Where the shapes go, the named difference (9) `typed-syntax`, and the counted
//     `editor-defect`. The shapes go where the checkout's typing rule rewrites words, the outer
//     item of a line of two markers, at its start or before its inner marker; `Zed` alone at every
//     other caret. (9) excuses one edit: the typed words replaced, where the textarea holds them,
//     by the words the editor holds (escaped where typed, read as Markdown where pasted, a blank
//     line typed in one text as hard breaks), after which both boxes' items and blocks must read
//     alike. `editor-defect`: the stored Markdown loses what the textarea keeps, the textarea
//     reading as the editor's own document, or the typed `Zed` lost with the document's words.
const twoMarkerLine = "- Alpha\n- - Bravo";
want("10 before the inner marker: every word shape", shapesAt(helper, twoMarkerLine, twoMarkerLine.indexOf("- Bravo")), [...WORD_SHAPES]);
want("10 at the start of the line of two markers: every word shape", shapesAt(helper, twoMarkerLine, twoMarkerLine.indexOf("\n") + 1), [...WORD_SHAPES]);
want("10 at the end of an item's words: Zed alone", shapesAt(helper, twoMarkerLine, "- Alpha".length), ["Zed"]);
want("10 a checkout with no typing rule: Zed alone", shapesAt({}, twoMarkerLine, twoMarkerLine.indexOf("- Bravo")), ["Zed"]);
const typedAs = (words: string, path: TypingPath) => ({ path, pathDiffers: false, words });
const marked = "- Alpha\n- \n- - Zed\n  - Bravo\n- Charlie";
want(
  "10 a typed marker the editor writes as literal words is (9)",
  classOf({ afterTyping: true, box: marked, editor: "* Alpha\n*\n* \\- Zed\n  * Bravo\n* Charlie\n", typing: typedAs("- Zed", "keys") }),
  "typed-syntax"
);
want(
  "10 (9) with another item's depth otherwise differs",
  classOf({ afterTyping: true, box: marked, editor: "* Alpha\n*\n* \\- Zed\n* Bravo\n* Charlie\n", typing: typedAs("- Zed", "keys") }),
  "differs"
);
want(
  "10 a pasted marker the editor reads as Markdown is (9)",
  classOf({ afterTyping: true, box: marked, editor: "* Alpha\n*\n* Zed\n  * Bravo\n* Charlie\n", typing: typedAs("- Zed", "paste") }),
  "typed-syntax"
);
want(
  "10 the same editor text for typed words differs: typed words are literal in the editor",
  classOf({ afterTyping: true, box: marked, editor: "* Alpha\n*\n* Zed\n  * Bravo\n* Charlie\n", typing: typedAs("- Zed", "insert-text") }),
  "differs"
);
want(
  "10 typed delimiters the editor writes as literal words are (9)",
  classOf({ afterTyping: true, box: "- Al**Zed**pha\n- - Bravo", editor: "* Al\\*\\*Zed\\*\\*pha\n* * Bravo\n", typing: typedAs("**Zed**", "keys") }),
  "typed-syntax"
);
want(
  "10 a lone pasted delimiter the editor reads as a literal one is (9)",
  classOf({
    afterTyping: true,
    box: "- Alpha \n- ***ZedBold text**\n  - Bravo",
    editor: "* Alpha \n* **\\*ZedBold text**\n  * Bravo\n",
    typing: typedAs("*Zed", "paste"),
  }),
  "typed-syntax"
);
want(
  "10 a pasted strong the box writes as the editor holds it is not (9)",
  classOf({
    afterTyping: true,
    box: "- Alpha \n- ****Zed**Bold text**\n  - Bravo",
    editor: "* Alpha \n* **ZedBold text**\n  * Bravo\n",
    typing: typedAs("**Zed**", "paste"),
  }),
  "differs"
);
const blankBox = "- Al Zedpha\n- - Bravo";
const blankEditor = "* AlZedpha\n* * Bravo\n";
want("10 a blank at the end of pasted words the editor's paste drops is (9)", classOf({ afterTyping: true, box: blankBox, editor: blankEditor, typing: typedAs(" Zed", "paste") }), "typed-syntax");
want("10 the same blank typed holds no syntax: differs", classOf({ afterTyping: true, box: blankBox, editor: blankEditor, typing: typedAs(" Zed", "keys") }), "differs");
want("10 (9) needs typed words", classOf({ box: marked, editor: "* Alpha\n*\n* \\- Zed\n  * Bravo\n* Charlie\n" }), "differs");
const strongBox = "- Alpha\n- \n- **Zed**\n  - Bravo\n- Charlie";
const strongBefore = "- Alpha\n- \n- \n  - Bravo\n- Charlie";
// The document lost the typed words, as one insertText of `**Zed**` loses them (section 9), and
// its Markdown with it: the textarea does not read as that document, so only the rule of the
// lost `Zed` takes it.
want(
  "10 the editor's Markdown holds no Zed the box holds: editor-defect",
  classOf({ afterTyping: true, beforeTyping: { text: strongBefore, caret: 13 }, box: strongBox, editor: "* Alpha\n*\n* * Bravo\n* Charlie\n", typing: typedAs("**Zed**", "insert-text") }),
  "editor-defect"
);
want(
  "10 the editor holds Zed, marked otherwise: differs",
  classOf({ afterTyping: true, box: strongBox, editor: "* Alpha\n*\n* Zed\n  * Bravo\n* Charlie\n", typing: typedAs("**Zed**", "insert-text") }),
  "differs"
);
want(
  "10 the lost Zed needs typed words; right after the key the document reads as its Markdown: differs",
  classOf({ box: strongBox, editor: "* Alpha\n*\n* * Bravo\n* Charlie\n" }),
  "differs"
);
// `editor-defect` by the editor's own document: the textarea's items and blocks read as the
// document's, and the stored Markdown reads otherwise, right after the key as after typing. A
// writer can lose items on Enter alone: an item and two empty ones under it stored as `* * *`, a
// thematic break, with the item under them an indented code block.
const keptBox = "- Alpha\n- \n  - \n    - Bravo\n- Charlie";
const lostItems = "* Alpha\n* * *\n\n      Bravo\n* Charlie\n";
want(
  "10 the stored Markdown loses items the textarea and the document keep, right after the key: editor-defect",
  classOf({ box: keptBox, document: keptBox, editor: lostItems }),
  "editor-defect"
);
want(
  "10 the same after typing, the typed Zed kept in the code block: editor-defect",
  classOf({
    afterTyping: true,
    box: keptBox.replace("Bravo", "ZedBravo"),
    document: keptBox.replace("Bravo", "ZedBravo"),
    editor: lostItems.replace("Bravo", "ZedBravo"),
    typing: typedAs("Zed", "insert-text"),
  }),
  "editor-defect"
);
want(
  "10 a textarea that reads otherwise than the document: differs",
  classOf({ box: keptBox, document: "- Alpha\n- \n  - Bravo\n- Charlie", editor: lostItems }),
  "differs"
);
want(
  "10 a textarea whose blocks read otherwise than the document's: differs",
  classOf({ box: `${keptBox}\n\nPara`, document: keptBox, editor: lostItems }),
  "differs"
);
want(
  "10 a stored Markdown that reads as the document and the textarea: same",
  classOf({ box: keptBox, document: keptBox, editor: "* Alpha\n*\n  *\n    * Bravo\n* Charlie\n" }),
  "same"
);
want(
  "10 a stored Markdown that reads as the document, the textarea otherwise: differs",
  classOf({ box: keptBox, document: "- Alpha\n- \n  - Bravo\n- Charlie", editor: "* Alpha\n*\n  * Bravo\n* Charlie\n" }),
  "differs"
);
// A writer that writes a mark's delimiters beside Unicode whitespace loses the mark, which GFM
// reads as text. At a split at a blank inside marked words the textarea keeps the blank outside
// the mark and the document inside it (difference (5)): with the stored Markdown reading
// otherwise than the document, that is the writer's loss.
const splitCaret = { blank: true, blankBefore: false, marks: ["strong"], marksBefore: ["strong"] };
const markBox = "- **Bold**\n- \u00a0**text**";
const markDocument = "- **Bold**\n- **&#xA0;text**";
const markLost = "- **Bold**\n- **\u00a0text**\n";
want(
  "10 the stored Markdown loses a mark the document keeps at a split at a blank: editor-defect",
  classOf({ box: markBox, document: markDocument, editor: markLost, keyCaret: splitCaret }),
  "editor-defect"
);
want(
  "10 the same with no split at a blank inside the mark: differs",
  classOf({ box: markBox, document: markDocument, editor: markLost }),
  "differs"
);
want(
  "10 the same with other words than the document's: differs",
  classOf({ box: markBox.replace("text", "test"), document: markDocument, editor: markLost, keyCaret: splitCaret }),
  "differs"
);
want(
  "10 a named difference comes first: box-only, though the document reads as the textarea",
  classOf({ box: "- [ ] \n- [x] Bravo", document: "- [ ] \n- [x] Bravo", editor: "- \n- [x] Bravo\n" }),
  "box-only"
);
want(
  "10 the document read so, only one box took the key: differs",
  classOf({ box: keptBox, boxTaken: false, document: keptBox, editor: lostItems }),
  "differs"
);
// (9) also takes words that hold a blank line put in as one text, by insert-text or composition: a
// blank line is Markdown's paragraph break, so it stays one in the textarea, whose typing rule
// writes each later line at the inner marker's column inside the quotes and an empty line as the
// quotes alone, where the editor holds line breaks inside one paragraph, which its stored
// Markdown writes as hard breaks. The one edit: that region in the editor's spelling.
const blankLineWords = "Zed\n\nMore";
const blankLineBox = "- Alpha\n- Zed\n\n  More\n  - Bravo\n- Charlie";
const blankLineEditor = "* Alpha\n* Zed\\\n  \\\n  More\n  * Bravo\n* Charlie\n";
const blankLine = (box: string, editor: string, path: TypingPath, words = blankLineWords) =>
  classOf({ afterTyping: true, box, editor, typing: typedAs(words, path) });
want("10 a blank line put in by one insertText, held as hard breaks, is (9)", blankLine(blankLineBox, blankLineEditor, "insert-text"), "typed-syntax");
want("10 the same by a composition is (9)", blankLine(blankLineBox, blankLineEditor, "composition"), "typed-syntax");
want(
  "10 the same in a quote, the empty line the quotes alone, is (9)",
  blankLine("> - Alpha\n> - Zed\n>\n>   More\n>   - Bravo\n> - Charlie", "> * Alpha\n> * Zed\\\n>   \\\n>   More\n>   * Bravo\n> * Charlie\n", "insert-text"),
  "typed-syntax"
);
want(
  "10 the same under a numbered item, its later lines at the inner marker's column, is (9)",
  blankLine("1. Alpha\n2. Zed\n\n   More\n   1. Bravo\n3. Charlie", "1. Alpha\n2. Zed\\\n   \\\n   More\n   1. Bravo\n3. Charlie\n", "insert-text"),
  "typed-syntax"
);
want("10 the blank line put in by a paste, no one text: differs", blankLine(blankLineBox, blankLineEditor, "paste"), "differs");
want(
  "10 the blank line typed, and another item's depth otherwise: differs",
  blankLine(blankLineBox, "* Alpha\n* Zed\\\n  \\\n  More\n* Bravo\n* Charlie\n", "insert-text"),
  "differs"
);
want("10 `Zed` alone typed, the blank line not typed: differs", blankLine(blankLineBox, blankLineEditor, "insert-text", "Zed"), "differs");
want(
  "10 a later line not at the inner marker's column is not the rule's writing: differs",
  blankLine("- Alpha\n- Zed\n\nMore\n  - Bravo\n- Charlie", blankLineEditor, "insert-text"),
  "differs"
);
// Words typed in an empty item over a paragraph after a blank line at the item's content column,
// which GFM read outside the list while the item was empty: in the box the paragraph's indent now
// makes it a later block of `Zed`'s item, where the editor, which read the text before the words,
// keeps it at the list's margin. (9) takes it where every typed word is in both boxes. The same
// words typed in an item that already held words, whose paragraph was the item's before them, and
// typed words the editor holds elsewhere, still differ; an editor that lost the typed words is the
// editor's defect, not (9).
const emptyOver = "- Zero\n- \n\n  more\n- Bravo";
const overTyped = (before: string, box: string, editor: string) =>
  classOf({
    afterTyping: true,
    beforeKey: before,
    beforeTyping: { caret: before.indexOf("\n\n"), text: before },
    box,
    editor,
    key: "Shift-Tab",
    typing: typedAs("Zed", "keys"),
  });
want(
  "10 Zed typed in the empty item over `  more`, more a block of Zed in the box and outside in the editor, is (9)",
  overTyped(emptyOver, "- Zero\n- Zed\n\n  more\n- Bravo", "- Zero\n- Zed\n\nmore\n\n- Bravo\n"),
  "typed-syntax"
);
want(
  "10 the same under a sublist's item before the empty item is (9)",
  overTyped("- Zero\n  - Kid\n- \n\n  more\n- Bravo", "- Zero\n  - Kid\n- Zed\n\n  more\n- Bravo", "- Zero\n  - Kid\n- Zed\n\nmore\n\n- Bravo\n"),
  "typed-syntax"
);
want(
  "10 Zed typed in an item that held words, whose paragraph was already the item's: differs",
  overTyped("- Zero\n- Yo\n\n  more\n- Bravo", "- Zero\n- YoZed\n\n  more\n- Bravo", "- Zero\n- YoZed\n\nmore\n\n- Bravo\n"),
  "differs"
);
want(
  "10 the empty item's case where the editor holds Zed in the paragraph outside the list: differs",
  overTyped(emptyOver, "- Zero\n- Zed\n\n  more\n- Bravo", "- Zero\n- \n\nmore Zed\n\n- Bravo\n"),
  "differs"
);
want(
  "10 the empty item's case where the editor lost the typed Zed is no (9): editor-defect",
  overTyped(emptyOver, "- Zero\n- Zed\n\n  more\n- Bravo", "- Zero\n- \n\nmore\n\n- Bravo\n"),
  "editor-defect"
);

// 11. Keys that change nothing under spec v70 and plan v77 item 20 and v78 item 21, never decided from the box's result:
//     `first-item` and `first-level` from the editor's own items (or difference (2)'s box items),
//     and `read-back-refusal` from the plain move read back by source line. A held key is not
//     compared with the editor; a changed one is `no-op-changed`; a box refusal where the model
//     says act is compared with the editor and fails.
type KeySpec = Pick<CaseSpec, "key" | "scope" | "from" | "to">;
interface KeyPlan {
  readonly spec: { readonly id: string; readonly text: string };
  readonly items: readonly ItemPlaces[];
}
const planOf = (id: string) => {
  const plan = plans.find((each) => each.spec.id === id);
  assert.ok(plan !== undefined, `${id} generated`);
  return plan;
};
// The editor's key on the case as `collect` presses it: a fresh editor over the text, each
// box-only line an empty task, the case's editor caret or selection (`editorPlaceOf`), then the
// key; its own items right before and right after it, its stored Markdown and whether it took it.
const editorKey = async (plan: KeyPlan, spec: KeySpec) => {
  let pressed: { before: GfmItem[]; after: GfmItem[]; markdown: string; taken: boolean } | undefined;
  await editor.open(withPlaceholders(plan.spec.text, plan.items), ({ view, handle }) => {
    const own = editorItems(view.state.doc);
    const placeOf = (place: CaseSpec["from"]) =>
      editorPlaceOf(plan.spec.text, plan.items, own, place, spec.key, spec.scope, true);
    const from = placeOf(spec.from);
    editor.select(view, from, spec.to === undefined ? from : placeOf(spec.to));
    const before = editorItems(view.state.doc).map((each) => each.item);
    const taken = editor.pressKey(view, spec.key).defaultPrevented;
    pressed = { after: editorItems(view.state.doc).map((each) => each.item), before, markdown: handle.getMarkdown(), taken };
  });
  assert.ok(pressed !== undefined, `the editor ran over ${plan.spec.id}`);
  return pressed;
};
const noOpIn = async (plan: KeyPlan, spec: KeySpec) =>
  noOpOf(plan.spec.text, parse, plan.items, spec, await editorKey(plan, spec));
const noOpAt = (id: string, spec: KeySpec) => noOpIn(planOf(id), spec);
const adHoc = (text: string): KeyPlan => ({ items: itemPlaces(text, parse(text), isReference), spec: { id: JSON.stringify(text), text } });
// P4a (96700), spec v72: Charlie is second in the box's input list, though first in the editor.
// Decide neither first-item nor first-level from that editor's no-move result in this list.
want(
  "11 P4a (96700): Tab and Shift+Tab on Charlie use the box's list, not the editor's no-op",
  [
    await noOpAt("bullet/empty-tab-sibling", { from: { item: 1, name: "line-start" }, key: "Tab", scope: "caret" }),
    noOpOf(tabPadded, parse, adHoc(tabPadded).items, { from: { item: 1, name: "line-start" }, key: "Shift-Tab", scope: "caret" }, { before: read(tabPadded), after: read(tabPadded), taken: true }),
  ],
  [undefined, undefined]
);
want(
  "11 P4a boundary: an empty item only the box reads in a different list changes no no-op decision for Charlie's list",
  noOpOf(lazyPlus, parse, adHoc(lazyPlus).items, { from: { item: 1, name: "line-start" }, key: "Tab", scope: "caret" }, { before: read(lazyPlus), after: read(lazyPlus), taken: true }),
  "first-item"
);
const judged = async (plan: KeyPlan, spec: KeySpec) => [
  await noOpIn(plan, spec),
  readBackRefusalAt(plan.spec.text, parse, plan.items, spec)?.reason,
];
want(
  "11 each kind, a caret and a selection: Tab on a first item, Shift+Tab at the first level; read-back refusals over indented code and an indented sibling",
  [
    await noOpAt("bullet/flat", { from: { item: 0, name: "line-end" }, key: "Tab", scope: "caret" }),
    await noOpAt("bullet/flat", { from: { item: 1, name: "words-start" }, key: "Shift-Tab", scope: "caret" }),
    await noOpAt("bullet/depths", { from: { item: 0, name: "words-start" }, key: "Tab", scope: "selection", to: { item: 1, name: "word-middle" } }),
    await noOpAt("bullet/code-after-empty", { from: { item: 1, name: "line-end" }, key: "Enter", scope: "caret" }),
    await noOpAt("bullet/code-after-empty", { from: { item: 1, name: "line-start" }, key: "Tab", scope: "caret" }),
    await noOpAt("bullet/code-after-bare", { from: { item: 1, name: "line-start" }, key: "Tab", scope: "caret" }),
    await noOpAt("bullet/flat", { from: { item: 0, name: "words-start" }, key: "Shift-Tab", scope: "selection", to: { item: 1, name: "word-middle" } }),
    await noOpAt("bullet/indented-sibling-2", { from: { item: 1, name: "line-start" }, key: "Tab", scope: "selection", to: { item: 2, name: "word-middle" } }),
    await noOpAt("bullet/indented-sibling-2", { from: { item: 1, name: "line-end" }, key: "Enter", scope: "caret" }),
  ],
  [
    "first-item",
    "first-level",
    "first-item",
    "read-back-refusal",
    "read-back-refusal",
    "read-back-refusal",
    "first-level",
    "read-back-refusal",
    "read-back-refusal",
  ]
);
want(
  "11 no condition: Tab on Bravo, a selection that reaches Delta, the newline key on an item with words",
  [
    await noOpAt("bullet/flat", { from: { item: 1, name: "line-end" }, key: "Tab", scope: "caret" }),
    await noOpAt("bullet/depths", { from: { item: 0, name: "words-start" }, key: "Tab", scope: "selection", to: { item: 3, name: "word-middle" } }),
    await noOpAt("bullet/flat", { from: { item: 1, name: "line-end" }, key: "Enter", scope: "caret" }),
  ],
  [undefined, undefined, undefined]
);
// The brief's v65 shapes and the reviewer's three Tab cases. Each sink leaves the item above
// non-empty, so no blank line goes. In the first, `x` moves under `a`; in the second, code
// becomes an item; the newline key lifts `- ` and leaves `para` outside `p`. Reviewer one splits
// the HTML block into `a` and the top level; reviewer two takes `para` into `a` and makes `x` an
// item; reviewer three takes `para` from `p` into `a`. Each is an outside-block change.
const outsideRefusal = ["read-back-refusal", "outside-block-changed"];
want(
  "11 v65 outside-block refusals: brief shapes and reviewer cases",
  [
    await judged(adHoc("- a\n-\n\n  - x"), { from: { item: 1, name: "line-end" }, key: "Tab", scope: "caret" }),
    await judged(adHoc("- a\n\n-\n\n    - x"), { from: { item: 1, name: "line-end" }, key: "Tab", scope: "caret" }),
    await judged(adHoc("- p\n  - \n\n  para"), { from: { item: 0, name: "cont-1-end" }, key: "Enter", scope: "caret" }),
    await judged(adHoc("- a\n-\n\n  <div>\n</div>"), { from: { item: 1, name: "line-end" }, key: "Tab", scope: "caret" }),
    await judged(adHoc("- a\n-\n\n  para\n    - x"), { from: { item: 1, name: "line-end" }, key: "Tab", scope: "caret" }),
    await judged(adHoc("> - p\n>   - a\n>   -\n>\n>     para\n    - x"), { from: { item: 2, name: "line-end" }, key: "Tab", scope: "caret" }),
  ],
  [outsideRefusal, outsideRefusal, outsideRefusal, outsideRefusal, outsideRefusal, outsideRefusal]
);
// The first touched item cannot sink, so the editor revisits its branches: `a` is also first,
// but the empty item after it can sink. A touched, unmoved ancestor must not hide that move.
want(
  "11 Tab selection through a first item revisits descendants: the reviewer's paragraph still moves outside the selected empty item",
  await judged(planOf("bullet/readback-review-quote-lazy"), {
    from: { item: 0, name: "line-start" },
    key: "Tab",
    scope: "selection",
    to: { item: 2, name: "line-start" },
  }),
  outsideRefusal
);
want(
  "11 v65 evidence names the moved x by source line and its new container a",
  readBackRefusalAt("- a\n-\n\n  - x", parse, adHoc("- a\n-\n\n  - x").items, { from: { item: 1, name: "line-end" }, key: "Tab", scope: "caret" }),
  { actual: '["item","x","0:item:0",2,0,null]', expected: '["item","x",null,1,0,null]', reason: "outside-block-changed", unit: "3:item:0" }
);
// Plan v77 item 20: Shift+Tab moves adopted parent lines by the lifted item's content column minus
// the parent's, preserving relative indentation and quote prefixes. They are moved-item lines,
// not outside lines. R2 still removes blanks that would end an empty item before adopted blocks.
want(
  "11 v66 accepted lifts: words, empty items, outdented fence/list/quote, empty-line blank",
  [
    await judged(adHoc("- Alpha\n  - Bravo\n\n  Para"), { from: { item: 1, name: "line-end" }, key: "Shift-Tab", scope: "caret" }),
    await judged(adHoc("- Alpha\n  -\n\n  Para"), { from: { item: 0, name: "cont-1-start" }, key: "Shift-Tab", scope: "caret" }),
    await judged(planOf("bullet/lift-fence-outdented-content"), { from: { item: 2, name: "line-start" }, key: "Shift-Tab", scope: "caret" }),
    await judged(planOf("bullet/lift-list-outdented-sibling"), { from: { item: 2, name: "line-start" }, key: "Shift-Tab", scope: "caret" }),
    await judged(planOf("bullet/lift-quote-outdented-line"), { from: { item: 2, name: "line-start" }, key: "Shift-Tab", scope: "caret" }),
    await judged(planOf("bullet/empty-line-blank-dash"), { from: { item: 2, name: "line-start" }, key: "Shift-Tab", scope: "caret" }),
  ],
  [
    [undefined, undefined],
    [undefined, undefined],
    [undefined, undefined],
    [undefined, undefined],
    [undefined, undefined],
    [undefined, undefined],
  ]
);
const movedRefusal = ["read-back-refusal", "moved-item-not-preserved"];
want(
  "11 plan v77 accepts adopted blocks under narrower, wider and mixed lifted markers, with quote prefixes kept",
  [
    await judged(adHoc("1.    Alpha\n      - Bravo\n\n      Para"), { from: { item: 1, name: "line-end" }, key: "Shift-Tab", scope: "caret" }),
    await judged(adHoc("- Alpha\n\n  10. Bravo\n\n  Para"), { from: { item: 1, name: "line-end" }, key: "Shift-Tab", scope: "caret" }),
    await judged(planOf("mixed/mixed"), { from: { item: 1, name: "line-end" }, key: "Shift-Tab", scope: "caret" }),
    await judged(adHoc("1.    Alpha\n      - Bravo\n\n      > Quote\n      > Reply"), { from: { item: 1, name: "line-end" }, key: "Shift-Tab", scope: "caret" }),
    await judged(adHoc("> - Alpha\n>   1. Bravo\n>\n>   > Quote"), { from: { item: 1, name: "line-end" }, key: "Shift-Tab", scope: "caret" }),
  ],
  [[undefined, undefined], [undefined, undefined], [undefined, undefined], [undefined, undefined], [undefined, undefined]]
);
want(
  "11 plan v77 reviewer plain moves are not read-back refusals: table, ordered block, quote boundary, empty sibling",
  [
    await judged(planOf("bullet/readback-review-table"), { from: { item: 1, name: "line-end" }, key: "Tab", scope: "caret" }),
    await judged(planOf("mixed/readback-review-ordered-parent-block"), { from: { item: 1, name: "line-end" }, key: "Shift-Tab", scope: "caret" }),
    await judged(planOf("bullet/readback-review-quote-empty"), { from: { item: 1, name: "line-end" }, key: "Enter", scope: "caret" }),
    await judged(planOf("bullet/readback-review-empty-sibling"), { from: { item: 1, name: "words-start" }, key: "Shift-Tab", scope: "caret" }),
  ],
  [[undefined, undefined], [undefined, undefined], [undefined, undefined], [undefined, undefined]]
);
// The actual plain text from the model's builder. R2 removes the empty item's blank before its
// first adopted sibling; a box-only task, whose `[ ]` paragraph is not ended by that blank, keeps it.
want(
  "11 plan v77 constructed plain moves: reviewer cases and box-only sibling boundary",
  [
    plainMoveAt("- a\n- b\n\n  | c | d |\n  | - | - |\nx | y", parse, planOf("bullet/readback-review-table").items, { from: { item: 1, name: "line-end" }, key: "Tab", scope: "caret" }),
    plainMoveAt("- Alpha\n  1. Bravo\n\n  para", parse, planOf("mixed/readback-review-ordered-parent-block").items, { from: { item: 1, name: "line-end" }, key: "Shift-Tab", scope: "caret" }),
    plainMoveAt("- Alpha\n> - ", parse, planOf("bullet/readback-review-quote-empty").items, { from: { item: 1, name: "line-end" }, key: "Enter", scope: "caret" }),
    plainMoveAt("- Alpha\n\n  - \n\n  - Charlie", parse, planOf("bullet/readback-review-empty-sibling").items, { from: { item: 1, name: "words-start" }, key: "Shift-Tab", scope: "caret" }),
    plainMoveAt("- [ ] Alpha\n\n  - [ ] \n\n  - [ ] Charlie", parse, adHoc("- [ ] Alpha\n\n  - [ ] \n\n  - [ ] Charlie").items, { from: { item: 1, name: "line-start" }, key: "Shift-Tab", scope: "caret" }),
  ],
  [
    "- a\n  - b\n\n    | c | d |\n    | - | - |\nx | y",
    "- Alpha\n1. Bravo\n\n   para",
    "- Alpha\n>\n>",
    "- Alpha\n\n- \n  - Charlie",
    "- [ ] Alpha\n\n- [ ] \n\n  - [ ] Charlie",
  ]
);
// A separator before an emptied quoted line keeps that line's source: the quote the line opened
// opens on the separator, so `Para` stays in the same nested quote.
want(
  "11 quote-only blank insertion keeps source-line identity at nested and empty-task boundaries",
  [
    await judged(planOf("bullet/readback-review-nested-quote-empty"), { from: { item: 1, name: "line-end" }, key: "Enter", scope: "caret" }),
    await judged(planOf("task/readback-review-quoted-empty-task"), { from: { item: 1, name: "line-end" }, key: "Enter", scope: "caret" }),
  ],
  [[undefined, undefined], [undefined, undefined]]
);
// The corrected move puts the adopted `---` at Bravo's content column right under its words,
// where CommonMark reads it as Bravo's setext underline: the adopted thematic break is gone.
want(
  "11 plan v77 moved-item refusal control: an adopted thematic break becomes the lifted item's setext underline",
  await judged(planOf("mixed/readback-adopted-break-setext"), { from: { item: 1, name: "line-end" }, key: "Shift-Tab", scope: "caret" }),
  movedRefusal
);
want(
  "11 plan v77 moved-item evidence names the adopted break's original source line",
  readBackRefusalAt("- Alpha\n  1. Bravo\n  ---", parse, planOf("mixed/readback-adopted-break-setext").items, { from: { item: 1, name: "line-end" }, key: "Shift-Tab", scope: "caret" }),
  { actual: null, expected: '["thematicBreak","","1:item:0",1,0,null]', reason: "moved-item-not-preserved", unit: "2:leaf:0" }
);
// Plan v78 item 21. An empty item's content column is one past its marker, however many blanks
// follow the marker, so Shift+Tab on a padded empty sub-item keeps `Para`, code and `Charlie` at
// their columns under the lifted item, in bullet and numbered lists. A line of only spaces inside
// fenced code moves with that code under Tab, a lift's adopted sibling and an adopted parent
// block. The line of four spaces outside code in `blank-outside-code` stays byte for byte under Tab
// and under Shift+Tab, as an empty line does. None of these plain moves is a read-back refusal.
const v78Moves: readonly (readonly [id: string, spec: KeySpec])[] = [
  ["bullet/readback-v78-padded-empty-para", { from: { item: 0, name: "cont-1-start" }, key: "Shift-Tab", scope: "caret" }],
  ["bullet/readback-v78-padded-empty-code", { from: { item: 0, name: "cont-1-start" }, key: "Shift-Tab", scope: "caret" }],
  ["numbered/readback-v78-padded-empty-para", { from: { item: 0, name: "cont-1-start" }, key: "Shift-Tab", scope: "caret" }],
  ["bullet/readback-v78-padded-empty-sibling", { from: { item: 0, name: "cont-1-start" }, key: "Shift-Tab", scope: "caret" }],
  ["mixed/readback-v78-code-blank-adopted", { from: { item: 1, name: "line-end" }, key: "Shift-Tab", scope: "caret" }],
  ["mixed/readback-v78-code-blank-ten", { from: { item: 2, name: "line-end" }, key: "Tab", scope: "caret" }],
  ["mixed/readback-v78-code-blank-ten", { from: { item: 1, name: "line-end" }, key: "Shift-Tab", scope: "caret" }],
  ["bullet/readback-v78-code-blank-sink", { from: { item: 1, name: "line-end" }, key: "Tab", scope: "caret" }],
  ["mixed/readback-v78-blank-outside-code", { from: { item: 1, name: "line-end" }, key: "Tab", scope: "caret" }],
  ["mixed/readback-v78-blank-outside-code", { from: { item: 2, name: "line-end" }, key: "Shift-Tab", scope: "caret" }],
  ["numbered/readback-v78-padded-empty-sibling", { from: { item: 0, name: "cont-1-start" }, key: "Shift-Tab", scope: "caret" }],
];
want(
  "11 plan v78 constructed plain moves: padded empty sub-items, whitespace-only code lines, a whitespace-only line outside code",
  v78Moves.map(([id, spec]) => plainMoveAt(planOf(id).spec.text, parse, planOf(id).items, spec)),
  [
    "- Alpha\n-    \n    Para",
    "- Alpha\n-  \n      code",
    "1. Alpha\n1.   \n      Para",
    "- Alpha\n-    \n  - Charlie",
    "1. Step\n- sub\n\n  ```py\n  def f():\n      x = 1\n      \n      return x\n  ```",
    "- Zero\n\n  10. Alpha\n\n      1.  Bravo\n\n          ```\n          x\n              \n          ```",
    "- Zero\n\n10. Alpha\n\n    1.  Bravo\n\n        ```\n        x\n            \n        ```",
    "- a\n  - b\n\n    ```\n    x\n        \n    ```",
    "1. Zero\n   1. a\n      - b\n    \n      para",
    "1. Zero\n2. a\n- b\n    \n  para",
    "1. Alpha\n1.   \n   1. Charlie",
  ]
);
want(
  "11 plan v78 plain moves are not read-back refusals",
  v78Moves.map(([id, spec]) => readBackRefusalAt(planOf(id).spec.text, parse, planOf(id).items, spec)),
  v78Moves.map(() => undefined)
);
// Plan v82 item 22: a move writes the moved block's new structural columns as spaces, then the
// bytes after its old structural columns unchanged. A tab the old boundary cuts keeps only its
// remaining columns, as spaces; a tab past it stays a tab. Whitespace-only lines inside code and
// HTML AST spans move with them; a type 6 HTML block ends before its blank line, which stays.
// Sink, a lift, a later sibling and an adopted parent block, bare, numbered and quoted.
const caretAt = (item: number, key: "Tab" | "Shift-Tab"): KeySpec => ({ from: { item, name: "line-end" }, key, scope: "caret" });
const literalValues = (text: string) => {
  const values: string[] = [];
  const visit = (node: MdNode) => {
    if (node.type === "code" || node.type === "html") values.push(node.value ?? "");
    for (const child of node.children ?? []) visit(child);
  };
  visit(parse(text));
  return values;
};
const htmlSink = (open: string, close: string): readonly [string, KeySpec, string] => [
  `- Alpha\n- Bravo\n\n  ${open}\n  x\n      \n  ${close}`,
  caretAt(1, "Tab"),
  `- Alpha\n  - Bravo\n\n    ${open}\n    x\n        \n    ${close}`,
];
const v82Moves: readonly (readonly [text: string, spec: KeySpec, plain: string])[] = [
  ["- Alpha\n- Bravo\n\n  ```\n  x\n\t\n  ```", caretAt(1, "Tab"), `- Alpha\n  - Bravo\n\n    \`\`\`\n    x\n${" ".repeat(6)}\n    \`\`\``],
  ["- Alpha\n- Bravo\n\n  ```\n  x\n  \t\n  ```", caretAt(1, "Tab"), "- Alpha\n  - Bravo\n\n    ```\n    x\n    \t\n    ```"],
  ["- Alpha\n- Bravo\n\n  ```\n\tx\n  ```", caretAt(1, "Tab"), `- Alpha\n  - Bravo\n\n    \`\`\`\n${" ".repeat(6)}x\n    \`\`\``],
  htmlSink("<pre>", "</pre>"),
  htmlSink("<script>", "</script>"),
  htmlSink("<style>", "</style>"),
  htmlSink("<textarea>", "</textarea>"),
  htmlSink("<!--", "-->"),
  htmlSink("<?", "?>"),
  htmlSink("<!X", ">"),
  htmlSink("<![CDATA[", "]]>"),
  ["- Alpha\n- Bravo\n\n  <div>\n  x\n      \n  y", caretAt(1, "Tab"), `- Alpha\n  - Bravo\n\n    <div>\n    x\n${" ".repeat(6)}\n    y`],
  ["1. Alpha\n   - Bravo\n\n   <pre>\n   x\n       \n   </pre>", caretAt(1, "Shift-Tab"), `1. Alpha\n- Bravo\n\n  <pre>\n  x\n${" ".repeat(6)}\n  </pre>`],
  ["1. Alpha\n   - Bravo\n\n   ```\n   x\n\t\n   ```", caretAt(1, "Shift-Tab"), "1. Alpha\n- Bravo\n\n  ```\n  x\n   \n  ```"],
  ["1. Alpha\n   - Bravo\n\n   ```\n   x\n   \t\n   ```", caretAt(1, "Shift-Tab"), "1. Alpha\n- Bravo\n\n  ```\n  x\n  \t\n  ```"],
  [
    "> 1. Alpha\n> 2. Bravo\n>\n>    ```\n>    x\n> \t\t\n>    ```",
    caretAt(1, "Tab"),
    `> 1. Alpha\n>    1. Bravo\n>\n>${" ".repeat(7)}\`\`\`\n>${" ".repeat(7)}x\n>${" ".repeat(10)}\n>${" ".repeat(7)}\`\`\``,
  ],
  ["1. Alpha\n2. Bravo\n\n   ```\n   x\n\t\n   ```", caretAt(1, "Tab"), `1. Alpha\n   1. Bravo\n\n      \`\`\`\n      x\n${" ".repeat(7)}\n      \`\`\``],
  ["1. Alpha\n2. Bravo\n\n   ```\n   x\n   \t\n   ```", caretAt(1, "Tab"), "1. Alpha\n   1. Bravo\n\n      ```\n      x\n      \t\n      ```"],
  ["1. Alpha\n   - Bravo\n\n     ```\n     x\n\t\t\n     ```", caretAt(1, "Shift-Tab"), `1. Alpha\n- Bravo\n\n  \`\`\`\n  x\n${" ".repeat(5)}\n  \`\`\``],
  ["1. Alpha\n   - Bravo\n\n     ```\n     x\n     \t\n     ```", caretAt(1, "Shift-Tab"), "1. Alpha\n- Bravo\n\n  ```\n  x\n  \t\n  ```"],
  [
    "1. Alpha\n   - Bravo\n   - Charlie\n\n     ```\n     x\n\t\t\n     ```",
    caretAt(1, "Shift-Tab"),
    `1. Alpha\n- Bravo\n  - Charlie\n\n    \`\`\`\n    x\n${" ".repeat(7)}\n    \`\`\``,
  ],
];
want(
  "11 plan v82 exact plain moves: partial, full and leading tabs, HTML types 1-5, a type 6 boundary, adopted HTML and code, quoted, numbered, lifted and sibling code",
  v82Moves.map(([text, spec]) => plainMoveAt(text, parse, adHoc(text).items, spec)),
  v82Moves.map(([, , plain]) => plain)
);
want(
  "11 plan v82 plain moves keep every code and HTML value and pass the read-back",
  v82Moves.map(([text, spec, plain]) => [literalValues(plain), readBackRefusalAt(text, parse, adHoc(text).items, spec)]),
  v82Moves.map(([text]) => [literalValues(text), undefined])
);
// Plan v83 item 22: outside code and HTML a moved line's leading blanks are only columns, so its
// whole indent becomes spaces at its old column plus the shift. Tab on b then keeps b's later
// paragraph and b's child where they were; keeping the tab byte would make code of the first and
// move the second.
const v83Moves: readonly (readonly [text: string, plain: string])[] = [
  ["- a\n- b\n\n  \tcode", `- a\n  - b\n\n${" ".repeat(6)}code`],
  ["- a\n- b\n  \t- c", `- a\n  - b\n${" ".repeat(6)}- c`],
];
const shapeOf = (text: string) => [read(text).map(([words, parent]) => [words, parent]), readBlocks(text).map(([kind, words, parent]) => [kind, words, parent])];
want(
  "11 plan v83 exact plain moves of tab-indented paragraph and child lines",
  v83Moves.map(([text]) => plainMoveAt(text, parse, adHoc(text).items, caretAt(1, "Tab"))),
  v83Moves.map(([, plain]) => plain)
);
want(
  "11 plan v83: b's paragraph stays a paragraph and c stays b's child, before and after, and the read-back passes",
  v83Moves.map(([text, plain]) => [shapeOf(text), shapeOf(plain), readBackRefusalAt(text, parse, adHoc(text).items, caretAt(1, "Tab"))]),
  [
    [[[["a", null], ["b", null]], [["paragraph", "code", "b"]]], [[["a", null], ["b", "a"]], [["paragraph", "code", "b"]]], undefined],
    [[[["a", null], ["b", null], ["c", "b"]], []], [[["a", null], ["b", "a"], ["c", "b"]], []], undefined],
  ]
);
// A code line is cut at its own block's content boundary on that line, inside the innermost item
// that holds it, not at the moved item's content column (plan v85 item 22): indented code's is that
// item's content column plus 4, a fenced line's that column plus the fence's indent. A tab inside
// those columns is structure and becomes spaces at its new column; the bytes past the boundary
// stay, so each block keeps its code. Lifts, a sink, a second code line, a nested child's code, a
// fence indented inside its item, a fenced line with a tab in a nested item's indent, sunk and
// lifted, and an item ending in an unclosed fence before a sibling, whose end is b's last own line:
// `- c` stays as it was.
const codeBoundaryMoves: readonly (readonly [text: string, spec: KeySpec, plain: string, code: string])[] = [
  ["- a\n  - b\n\n    \tcode", caretAt(1, "Shift-Tab"), `- a\n- b\n\n${" ".repeat(6)}code`, "code"],
  ["- a\n- b\n\n  \t  code", caretAt(1, "Tab"), `- a\n  - b\n\n${" ".repeat(8)}code`, "code"],
  ["- a\n  - b\n\n        code\n    \t  more", caretAt(1, "Shift-Tab"), `- a\n- b\n\n${" ".repeat(6)}code\n${" ".repeat(8)}more`, "code\n  more"],
  ["- a\n- b\n  - c\n\n    \tcode", caretAt(1, "Tab"), `- a\n  - b\n    - c\n\n${" ".repeat(10)}code`, "code"],
  ["- a\n- b\n\n    ```\n  \tx\n    ```", caretAt(1, "Tab"), "- a\n  - b\n\n      ```\n      x\n      ```", "x"],
  ["- a\n- b\n  - c\n    ```\n  \tx\n    ```", caretAt(1, "Tab"), "- a\n  - b\n    - c\n      ```\n      x\n      ```", "x"],
  ["- a\n  - b\n    - c\n      ```\n     \tx\n      ```", caretAt(1, "Shift-Tab"), "- a\n- b\n  - c\n    ```\n      x\n    ```", "  x"],
  ["- a\n- b\n  ```\n  x\n  y\n- c", caretAt(1, "Tab"), "- a\n  - b\n    ```\n    x\n    y\n- c", "x\ny"],
  ["- a\n- b\n  ~~~\n  x\n  y\n- c", caretAt(1, "Tab"), "- a\n  - b\n    ~~~\n    x\n    y\n- c", "x\ny"],
  ["- a\n  - b\n    ```\n    x\n- c", caretAt(1, "Shift-Tab"), "- a\n- b\n  ```\n  x\n- c", "x"],
];
want(
  "11 code boundaries: exact plain moves at indented code's and a fence's own boundary",
  codeBoundaryMoves.map(([text, spec]) => plainMoveAt(text, parse, adHoc(text).items, spec)),
  codeBoundaryMoves.map(([, , plain]) => plain)
);
want(
  "11 code boundaries: each code value before and after the move, and the read-back passes",
  codeBoundaryMoves.map(([text, spec, plain]) => [literalValues(text), literalValues(plain), readBackRefusalAt(text, parse, adHoc(text).items, spec)]),
  codeBoundaryMoves.map(([, , , code]) => [[code], [code], undefined])
);
// b's content column 2 falls inside the first tab of `\t  \tcode`, and the boundary, column 6, right
// before its second tab; in `  \t\tcode` the boundary falls inside the second tab, whose remaining two
// columns become spaces. The boundary is a column from the line's start, not a node offset. A
// closing fence indented with a tab is structure and takes the whole-indent rule; an unclosed
// fence's last line, 4 columns past b's content column, is code, so its bytes stay. Each code value
// is the one the parser reads at the input, which the move must keep.
const tabBoundaryMoves: readonly (readonly [text: string, plain: string])[] = [
  ["- a\n- b\n\n\t  \tcode", `- a\n  - b\n\n${" ".repeat(8)}\tcode`],
  ["- a\n- b\n\n  \t\tcode", `- a\n  - b\n\n${" ".repeat(10)}code`],
  ["- a\n- b\n\n  ```\n  x\n  \t```", "- a\n  - b\n\n    ```\n    x\n      ```"],
  ["- a\n- b\n\n  ```\n  x\n  \t  ```", "- a\n  - b\n\n    ```\n    x\n    \t  ```"],
];
want(
  "11 code boundaries inside a tab: exact plain moves",
  tabBoundaryMoves.map(([text]) => plainMoveAt(text, parse, adHoc(text).items, caretAt(1, "Tab"))),
  tabBoundaryMoves.map(([, plain]) => plain)
);
want(
  "11 code boundaries inside a tab and fence ends: one code block at the input, the same value after, and the read-back passes",
  tabBoundaryMoves.map(([text, plain]) => [literalValues(text).length, literalValues(plain), readBackRefusalAt(text, parse, adHoc(text).items, caretAt(1, "Tab"))]),
  tabBoundaryMoves.map(([text]) => [1, literalValues(text), undefined])
);
want("11 the closing fence indented with a tab keeps the code `x`", literalValues("- a\n  - b\n\n    ```\n    x\n      ```"), ["x"]);
console.log(`code values read at the input: ${JSON.stringify(tabBoundaryMoves.map(([text]) => literalValues(text)))}`);
// An HTML block's first line is structure: micromark starts the node at b's content column and
// keeps the line's tab in its value, but Markdown keeps no such indent, so the line takes the
// whole-indent rule, its tab becoming spaces at its old column plus the shift; the block's later
// lines keep their bytes past b's content column. Under the earlier rule the tab stayed a tab.
want(
  "11 an HTML block's first line takes the whole-indent rule, its later lines keep their bytes",
  plainMoveAt("- a\n- b\n\n  \t<pre>\n  x\n  </pre>", parse, adHoc("- a\n- b\n\n  \t<pre>\n  x\n  </pre>").items, caretAt(1, "Tab")),
  "- a\n  - b\n\n      <pre>\n    x\n    </pre>"
);
// The newline-key texts read as the shapes they name: one code block, in the item of `a` (and of
// `x`, `c` and `d` where they hold it), whose last line is the code, so no line of the block falls
// out of its item. Each value is printed whole.
const literalHolders = (text: string) => {
  const out: [string, string[], string][] = [];
  const visit = (node: MdNode, holders: readonly string[]) => {
    if (node.type === "code" || node.type === "html") out.push([node.type, [...holders], (node.value ?? "").split("\n").at(-1) ?? ""]);
    const inner = node.type === "listItem" ? [...holders, node.children?.[0]?.children?.[0]?.value ?? ""] : holders;
    for (const child of node.children ?? []) visit(child, inner);
  };
  visit(parse(text), []);
  return out;
};
const newlinePlans = plans.slice(codeBoundaryStart).filter((plan) => plan.spec.id.includes("newline"));
want("11 the newline-key texts' code blocks stay in their items", newlinePlans.map((plan) => [plan.spec.id, literalHolders(plan.spec.text)]), [
  ["numbered/fence-close-newline", [["code", ["Alpha"], "x"]]],
  ["mixed/newline-nested-fence", [["code", ["a", "c", "d"], "x"]]],
  ["numbered/newline-fence-tab", [["code", ["a"], "x"]]],
  ["mixed/newline-99-nested-fence", [["code", ["a", "c", "d"], "x"]]],
  ["numbered/newline-99-fence-tab", [["code", ["a"], "x"]]],
  ["mixed/newline-nested-9-nested-fence", [["code", ["x", "a", "c", "d"], "x"]]],
  ["mixed/newline-nested-9-fence-tab", [["code", ["x", "a"], " x"]]],
]);
// Plan v86: an HTML block's opening-line indent is read by its columns, tabs expanded from the
// node's real column; every other byte of the block exactly, in the comparison's block reader
// (`listBlocks`, `sameBlocks`) and, independently, in the model's read-back.
want("11 plan v86: an HTML value's opening blanks by columns from its column, later bytes exact", [
  htmlBlockValue("\t<pre>", 2),
  htmlBlockValue("\t<pre>", 0),
  htmlBlockValue(" \t<p>\n\tx", 1),
  htmlBlockValue("<p>\n  x", 3),
], ["  <pre>", "    <pre>", "   <p>\n\tx", "<p>\n  x"]);
const htmlOpenTab = "- a\n- b\n  \t<pre>\n  x\n  </pre>";
const htmlOpenTabMoved = "- a\n  - b\n      <pre>\n    x\n    </pre>";
const htmlValues = (text: string) => listBlocks(text, parse(text)).filter(([kind]) => kind === "html").map(([, words]) => words);
want(
  "11 plan v86: Tab on b moves an HTML block whose opening line has a tab, writing that tab as spaces at its columns",
  plainMoveAt(htmlOpenTab, parse, adHoc(htmlOpenTab).items, caretAt(1, "Tab")),
  htmlOpenTabMoved
);
want(
  "11 plan v86: that move passes the read-back, and the block's opening width and every later byte read the same",
  [readBackRefusalAt(htmlOpenTab, parse, adHoc(htmlOpenTab).items, caretAt(1, "Tab")), htmlValues(htmlOpenTab), htmlValues(htmlOpenTabMoved)],
  [undefined, ["  <pre>\nx\n</pre>"], ["  <pre>\nx\n</pre>"]]
);
// An adopted HTML block is preservation-checked: Shift+Tab on b writes a's block's opening tab, one
// column wide at column 3, as one space at b's content column, so the raw value changes from a tab
// to a space while its width stays one column.
const htmlAdopted = "1. a\n   - b\n\n   \t<pre>\n   x\n   </pre>";
want(
  "11 plan v86: an adopted HTML block's opening tab moves as its columns and the read-back passes",
  [plainMoveAt(htmlAdopted, parse, adHoc(htmlAdopted).items, caretAt(1, "Shift-Tab")), readBackRefusalAt(htmlAdopted, parse, adHoc(htmlAdopted).items, caretAt(1, "Shift-Tab"))],
  ["1. a\n- b\n\n   <pre>\n  x\n  </pre>", undefined]
);
want(
  "11 plan v86: the comparison reads an opening tab and spaces of one width alike, a different width or a later line's tab byte otherwise",
  [
    classOf({ box: htmlOpenTab, editor: "- a\n- b\n    <pre>\n  x\n  </pre>" }),
    classOf({ box: htmlOpenTab, editor: "- a\n- b\n   <pre>\n  x\n  </pre>" }),
    classOf({ box: "- a\n- b\n  \t<pre>\n  \tx\n  </pre>", editor: "- a\n- b\n  \t<pre>\n      x\n  </pre>" }),
  ],
  ["same", "differs", "differs"]
);
console.log(`newline-key texts' block values: ${JSON.stringify(newlinePlans.map((plan) => [plan.spec.id, literalValues(plan.spec.text)]))}`);
// v70 reads the adopted `+` as an empty sub-item of Bravo even though Bravo's own bullet is `-`.
// Unlike the earlier own-marker-only reading, the plain lift keeps that item inside Bravo.
want(
  "11 v70 accepts the adopted empty + item under lifted Bravo",
  await judged(planOf("bullet/lazy-marker-nested-column"), { from: { item: 1, name: "line-end" }, key: "Shift-Tab", scope: "caret" }),
  [undefined, undefined]
);
// v67: the box reads a line of stacked markers under an item's words as nested empty items.
// Tab over the outer item of `- - ` and Charlie writes `  - - ` under Alpha's words; read back
// with a blank line before it, Alpha keeps its words and nothing outside changes.
want(
  "11 v67 stacked marker-only line under words: Tab over two-markers-empty is no refusal",
  await judged(planOf("bullet/two-markers-empty"), { from: { item: 1, name: "line-start" }, key: "Tab", scope: "selection", to: { item: 3, name: "word-middle" } }),
  [undefined, undefined]
);
// v70: markers of any kind, read alone at a block's start, must form a chain of empty items to
// take the box's reading: the first need not be the holder's bullet. A thematic break keeps
// CommonMark's reading; so does a marker with five spaces before text or another marker (code).
want(
  "11 v70 marker lines under words: own and mixed empty chains yes; `- - -`, `-     x`, `-     -` keep CommonMark's reading",
  [
    markerLinesUnderWords("- Alpha\n  - - \n- Charlie", parse).map((line) => line.markers),
    markerLinesUnderWords("- Alpha\n  + - \n- Charlie", parse).map((line) => line.markers),
    markerLinesUnderWords("- Alpha\n  +\n- Charlie", parse).map((line) => line.markers),
    markerLinesUnderWords("- Alpha\n  - - -\n- Charlie", parse),
    markerLinesUnderWords("- Alpha\n  -     x\n- Charlie", parse),
    markerLinesUnderWords("- Alpha\n  -     -\n- Charlie", parse),
  ],
  [[2], [2], [1], [], [], []]
);
// A line of only the item's own marker under its words keeps the box's reading (difference (2)):
// it is an empty item of a sublist of Alpha, so Shift+Tab on it, or over it from Alpha's line, has
// an item to move, and Tab on it, the first item of its sublist, has none. The editor reads that
// line as part of Alpha's heading (`-`) or words (`*`), and its Shift+Tab moves nothing there.
want(
  "11 the box's empty item on an own-marker line: Shift+Tab on it and over it from Alpha, then Tab on it, in `-` and `*`",
  [
    await noOpAt("bullet/own-marker-dash", { from: { item: 0, name: "cont-1-start" }, key: "Shift-Tab", scope: "caret" }),
    await noOpAt("bullet/own-marker-dash", { from: { item: 0, name: "line-start" }, key: "Shift-Tab", scope: "selection", to: { item: 1, name: "line-start" } }),
    await noOpAt("bullet/own-marker-star", { from: { item: 0, name: "cont-1-end" }, key: "Shift-Tab", scope: "caret" }),
    await noOpAt("bullet/own-marker-dash", { from: { item: 0, name: "cont-1-start" }, key: "Tab", scope: "caret" }),
    await noOpAt("bullet/own-marker-star", { from: { item: 0, name: "cont-1-end" }, key: "Tab", scope: "caret" }),
  ],
  [undefined, undefined, undefined, "first-item", "first-item"]
);
// Both boxes' Tab or Shift+Tab on a case of the set, classed right after the key as `compare`
// classes it: the box's helper edit, the editor's key as `collect` presses it, and the no-op
// condition from the editor's own items and the text.
const bothAt = async (id: string, key: "Tab" | "Shift-Tab", place: string) => {
  const plan = planOf(id);
  const text = plan.spec.text;
  const spec = plan.specs.find((each) => each.key === key && placeLabel(each) === place);
  assert.ok(spec !== undefined, `${id} has ${key} at ${place}`);
  const pressed = await editorKey(plan, spec);
  const from = offsetOf(plan.items, spec.from);
  const to = spec.to === undefined ? from : offsetOf(plan.items, spec.to);
  const outdent = key === "Shift-Tab";
  const edit = spec.to === undefined ? helper.listTabEdit(text, from, outdent) : helper.listSelectionTabEdit(text, from, to, outdent);
  const box = edit === undefined ? text : text.slice(0, edit.start) + edit.replacement + text.slice(edit.end);
  const kept = edit !== undefined && box === text && edit.map(from) === from && edit.map(to) === to;
  const kind = noOpOf(text, parse, plan.items, spec, pressed);
  return classOf({
    beforeKey: text,
    box,
    boxTaken: edit !== undefined,
    docItems: pressed.after,
    editor: pressed.markdown,
    editorTaken: pressed.taken,
    key,
    noOp: kind === undefined ? undefined : { kept, kind },
    scope: spec.scope,
  });
};
// The families the text's own reading took for no item to move, where the editor's Tab or
// Shift+Tab moves one and the box moves the same (R7's places): a selection that reaches an empty
// item's place after its marker, here an empty task, which the editor writes with no box
// (`box-only`, (1)); a caret before the second marker of a line of two, which acts on the outer
// item; a selection whose end inside a construct the editor holds as one unit stands at its
// nearer edge, the line's end, so that the selection is a caret in a depth-2 item; a selection
// over an empty item and the line that continues it; one from an empty item over a blank line to
// an item after it; one over a picture whose words go past the marker line.
want(
  "11 the families the editor moves an item in, each as the box does: same, or box-only for the empty task",
  [
    await bothAt("task/empty-middle", "Tab", "1:line-start..2:line-start"),
    await bothAt("bullet/two-markers", "Tab", "2:line-start"),
    await bothAt("bullet/two-markers", "Tab", "2:in-marker"),
    await bothAt("bullet/inline-reference-collapsed/depth-2", "Shift-Tab", "2:col-17..2:line-end"),
    await bothAt("bullet/inline-autolink/depth-2", "Shift-Tab", "2:col-22..2:line-end"),
    await bothAt("bullet/inline-picture/depth-2", "Shift-Tab", "2:col-30..2:line-end"),
    await bothAt("bullet/empty-line-paragraph-dash", "Tab", "3:line-start..3:cont-1-start"),
    await bothAt("bullet/blank-child-para", "Tab", "3:line-start..4:line-start"),
    await bothAt("bullet/tester17-picture-end-line", "Tab", "2:line-start..2:cont-1-start"),
  ],
  ["box-only", "same", "same", "same", "same", "same", "same", "same", "same"]
);
// A selection from inside a link's destination to the start of the next item touches no item's
// words in the editor: the editor leaves Shift+Tab to the browser, and the box does too. No list
// key acts, so R2's no-op does not hold, and the two boxes are compared as usual.
want(
  "11 Shift+Tab from a link's destination to the next item's start, which neither box takes: same",
  [
    await bothAt("bullet/link-destination-title", "Shift-Tab", "2:word-middle..3:line-start"),
    await noOpAt("bullet/link-destination-title", {
      from: { item: 1, name: "word-middle" },
      key: "Shift-Tab",
      scope: "selection",
      to: { item: 2, name: "line-start" },
    }),
  ],
  ["same", undefined]
);
want(
  "11 the same texts' Tab on the first item and Shift+Tab at the first level, which the editor moves nothing on: held",
  [
    await bothAt("task/empty-middle", "Tab", "1:line-end"),
    await bothAt("bullet/two-markers", "Tab", "1:line-end"),
    await bothAt("bullet/inline-autolink/depth-2", "Shift-Tab", "1:line-start"),
  ],
  [HELD_NO_OP, HELD_NO_OP, HELD_NO_OP]
);
const flatBox = "- Alpha\n- Bravo\n- Charlie";
const bravoNested = "* Alpha\n  * Bravo\n* Charlie\n";
want(
  "11 a condition holds and the box kept its text and caret: held, where the editor moved an item and where it changed nothing",
  [
    classOf({ box: flatBox, editor: bravoNested, key: "Tab", noOp: { kept: true, kind: "first-item" } }),
    classOf({ box: flatBox, editor: `${flatBox}\n`, editorTaken: false, key: "Tab", noOp: { kept: true, kind: "first-item" } }),
  ],
  [HELD_NO_OP, HELD_NO_OP]
);
want(
  "11 a condition holds and the box changed its text: no-op-changed, which fails the gate",
  [
    classOf({ beforeKey: "- Alpha\n- \n\n      code", box: "- Alpha\n\n\n      code", editor: "* Alpha\n\n<!---->\n\n      code\n", noOp: { kept: false, kind: "read-back-refusal" } }),
    FAILING.includes(NO_OP_CHANGED),
    FAILING.includes(HELD_NO_OP),
  ],
  [NO_OP_CHANGED, true, false]
);
want(
  "11 a box that changed nothing where no condition holds is compared with the editor: differs",
  classOf({ box: flatBox, boxTaken: true, editor: bravoNested, key: "Tab" }),
  "differs"
);
// Binding point 2's negative control: where the plain move's read-back accepts the key, a box
// that refuses it gets no `noOp` and is compared with the editor's real move, so the case fails.
const refusedAt = async (plan: KeyPlan, spec: KeySpec) => {
  const pressed = await editorKey(plan, spec);
  const kind = noOpOf(plan.spec.text, parse, plan.items, spec, pressed);
  const verdict = classOf({
    beforeKey: plan.spec.text,
    box: plan.spec.text,
    boxTaken: true,
    docItems: pressed.after,
    editor: pressed.markdown,
    editorTaken: pressed.taken,
    key: spec.key,
    noOp: kind === undefined ? undefined : { kept: true, kind },
    refusedMove: kind === undefined && spec.key !== "Enter" && !sameItems(pressed.before, pressed.after),
    scope: spec.scope,
  });
  return [kind, verdict, FAILING.includes(verdict)];
};
want(
  "11 negative control: a box refusal where the plain move is accepted is not held and fails the gate",
  [
    await refusedAt(adHoc("- Alpha\n  - Bravo\n\n  Para"), { from: { item: 1, name: "line-end" }, key: "Shift-Tab", scope: "caret" }),
    await refusedAt(planOf("bullet/lift-fence-outdented-content"), { from: { item: 2, name: "line-start" }, key: "Shift-Tab", scope: "caret" }),
    await refusedAt(planOf("bullet/flat"), { from: { item: 1, name: "line-end" }, key: "Tab", scope: "caret" }),
  ],
  [
    [undefined, "differs", true],
    [undefined, "differs", true],
    [undefined, "differs", true],
  ]
);
// An unchanged stored Markdown can hide a move of the editor's document. The independent model
// still permits this move, so a refusing textarea fails before `same` or any named difference.
const refusalPlan = planOf("bullet/flat");
const refusalSpec: KeySpec = { from: { item: 1, name: "words-start" }, key: "Tab", scope: "caret" };
const refusalEditor = await editorKey(refusalPlan, refusalSpec);
const refusalKind = noOpOf(refusalPlan.spec.text, parse, refusalPlan.items, refusalSpec, refusalEditor);
const refusedMove = refusalKind === undefined && !sameItems(refusalEditor.before, refusalEditor.after);
want(
  "11 v37: an unjustified Tab refusal fails even if the moved editor document's stored Markdown still reads as the input",
  [
    readBackRefusalAt(refusalPlan.spec.text, parse, refusalPlan.items, refusalSpec),
    refusalKind,
    refusedMove,
    classOf({ box: refusalPlan.spec.text, editor: refusalPlan.spec.text, docItems: refusalEditor.after, key: "Tab", refusedMove }),
  ],
  [undefined, undefined, true, "differs"]
);
want(
  "11 v37: R2 first-item and first-level no-ops keep their treatment",
  ["first-item", "first-level", "read-back-refusal"].map((kind) =>
    classOf({ box: flatBox, editor: bravoNested, key: "Tab", refusedMove: true, noOp: { kept: true, kind: kind as "first-item" | "first-level" | "read-back-refusal" } })
  ),
  [HELD_NO_OP, HELD_NO_OP, HELD_NO_OP]
);
// The new-item stage: Enter on a kept box leaves the caret after it, and the person then types into
// the new item above. Each box starts from its state right after the key, as `collect` does.
const keptFamilies = [
  "task/empty-line-blank-box",
  "task/empty-box-no-space",
  "task/empty-box-no-space-unchecked",
  "task/empty-box-no-space-nested",
  "task/empty-box-no-space-quoted",
];
const textareaEnter = (text: string, from: number) => {
  const edit = helper.listNewlineEdit(text, from);
  return edit === undefined
    ? { caretAfterKey: from + 1, text: `${text.slice(0, from)}\n${text.slice(from)}` }
    : { caretAfterKey: edit.caret, text: text.slice(0, edit.start) + edit.text + text.slice(edit.end) };
};
const newItemCases = allPlans.flatMap((plan) =>
  plan.specs.flatMap((spec) => {
    if (spec.key !== "Enter") return [];
    const after = textareaEnter(plan.spec.text, offsetOf(plan.items, spec.from));
    const above = newItemAbove(plan.spec.text, plan.items, spec, after, parse);
    return above === undefined ? [] : [{ above, after, plan, spec }];
  })
);
want("4 the new-item stage stands only on Enter cases on the five kept-box families", [...new Set(newItemCases.map((each) => each.plan.spec.id))], keptFamilies);
const newItemTyping = await openTyping(happyDom, helper);
const newItemClasses: string[] = [];
const plainNewItemClasses: string[] = [];
for (const { above, after, plan, spec } of newItemCases) {
  const typed = newItemTyping.type(after.text, above.caret, "Zed");
  const editorPaths: { path: TypingPath; markdown: string; docItems: GfmItem[]; docBlocks: Block[] }[] = [];
  await editor.open(withPlaceholders(plan.spec.text, plan.items), ({ view, handle }) => {
    const at = editorPlaceOf(plan.spec.text, plan.items, editorItems(view.state.doc), spec.from, spec.key, spec.scope, true);
    editor.select(view, at, at);
    editor.pressKey(view, "Enter");
    const afterKey = view.state;
    const slot = editorItems(afterKey.doc)[above.item];
    assert.ok(slot?.paragraphStart !== undefined, `${plan.spec.id} ${placeLabel(spec)}: the editor has a new item above`);
    const target = slot.paragraphStart + slot.paragraphSize;
    for (const path of TYPING_PATHS) {
      view.updateState(afterKey);
      editor.select(view, target, target);
      editor.put(view, path, "Zed");
      editorPaths.push({ docBlocks: editorBlocks(view.state.doc), docItems: editorItems(view.state.doc).map((each) => each.item), markdown: handle.getMarkdown(), path });
    }
  });
  const differing = pathsDiffering(typed.map((each, index) => ({ markdown: editorPaths[index].markdown, path: each.path, text: each.text })), read, readBlocks);
  for (const [index, each] of typed.entries()) {
    const fixture: Fixture = {
      afterTyping: true,
      beforeKey: plan.spec.text,
      beforeTyping: { caret: above.caret, text: after.text },
      box: each.text,
      docItems: editorPaths[index].docItems,
      docBlocks: editorPaths[index].docBlocks,
      editor: editorPaths[index].markdown,
      scope: spec.scope,
      typing: { path: each.path, pathDiffers: differing.has(each.path), words: "Zed" },
    };
    newItemClasses.push(`${plan.spec.id} ${placeLabel(spec)} ${each.path} ${read(each.text).find(([words]) => words === "Zed")?.[3]} ${classOf(fixture)}`);
    plainNewItemClasses.push(classOf({ ...fixture, box: each.text.replace("[ ] Zed", "Zed"), typing: { ...fixture.typing!, pathDiffers: false } }));
  }
}
await newItemTyping.close();
console.log(`new-item stage classes: ${JSON.stringify(newItemClasses)}`);
want(
  "4 the new item above each kept box is an unchecked task holding Zed on every path, and no comparison fails",
  newItemClasses.filter((line) => !/ false (?:same|typed-after-blank-paragraph|box-only|editor-defect)$/.test(line)),
  []
);
want("4 the new-item stage covers each family, place and path", [newItemCases.length, newItemClasses.length], [newItemCases.length, newItemCases.length * TYPING_PATHS.length]);
want("4 a textarea plain item where the document holds an unchecked task fails after typing", [...new Set(plainNewItemClasses)], ["differs"]);

// The dimension matrix: every kind, every original shape and every dimension names one text. A
// reused cell is an original text that already has that dimension.
const matrix = dimensionMatrix();
const dimensionPlans = allPlans.filter((plan) => plan.spec.id.includes("/dimensions/"));
const tabAfterPlans = dimensionPlans.filter((plan) => plan.spec.id.includes("/tab-after-nested-marker/"));
const item34Plans = dimensionPlans.filter((plan) => /\/(new-item-marker|outer-quote-tab|move-regressions)\//.test(plan.spec.id));
const planById = new Map(allPlans.map((plan) => [plan.spec.id, plan]));
want(
  "M every kind × shape × dimension cell names a generated text: 3 × 16 × 16 cells, 48 + 6 + 3 reused, 711 appended",
  [matrix.cells.length, matrix.cells.filter((cell) => !planById.has(cell.textId)).length, matrix.cells.filter((cell) => cell.reused).length, dimensionPlans.length - tabAfterPlans.length - item34Plans.length],
  [768, 0, 57, 711]
);
want(
  "M item 34 appends 48 padded-newline, 9 outer-quote and 9 move-regression texts after every existing case id",
  [item34Plans.length, item34Plans.filter((plan) => plan.spec.id.includes("/new-item-marker/")).length,
    Math.min(...item34Plans.flatMap((plan) => plan.specs.map((spec) => spec.id)))],
  [66, 48, 271561]
);
want(
  "M item 34 every padded-newline text holds words and exactly one later code, fence or HTML block",
  item34Plans.filter((plan) => plan.spec.id.includes("/new-item-marker/")).filter((plan) =>
    read(plan.spec.text)[0]?.[0] !== "b" || readBlocks(plan.spec.text).length !== 1).map((plan) => plan.spec.id),
  []
);
want(
  "M item 34 new-item marker bytes are not hidden by equal empty-item readings",
  ["-\t", "-  ", "-   ", "-    ", "- ", "2.\t", "2. ", "-\t[ ] ", "- [ ]\t", "- [ ] "].map((newItemLine) => {
    const box = `- Alpha\n${newItemLine}`;
    return classOf({ box, editor: box, newItemLine });
  }),
  ["differs", "differs", "differs", "differs", "same", "differs", "same", "differs", "differs", "same"]
);
for (const [text, key, movedText, keptTab] of [
  [">\t- z\n>\t- b", "Tab", ">\t- z\n>     - b", ">\t- z\n>\t  - b"],
  [">\t- z\n>\t  - b", "Shift-Tab", ">\t- z\n>   - b", ">\t- z\n>\t- b"],
  ["> - z\n> - b\n>\tmore", "Tab", "> - z\n>   - b\n>     more", "> - z\n>   - b\n>\t  more"],
] as const) {
  const plan = adHoc(text);
  const spec: KeySpec = { from: { item: 1, name: "line-end" }, key, scope: "caret" };
  const movedQuoteLines = movedQuoteLinesAt(text, parse, plan.items, spec);
  want(
    `M item 34 ${key} outer quote padding follows the independent moved lines`,
    [plainMoveAt(text, parse, plan.items, spec), readBackRefusalAt(text, parse, plan.items, spec),
      classOf({ beforeKey: text, box: movedText, editor: movedText, key, movedQuoteLines }),
      classOf({ beforeKey: text, box: keptTab, editor: movedText, key, movedQuoteLines })],
    [movedText, undefined, "same", "differs"]
  );
}
for (const [name, key, place] of [
  ["stacked-tab", "Tab", "line-start"],
  ["lift-stacked-tabs", "Shift-Tab", "line-end"],
  ["inner-quote", "Tab", "line-end"],
  ["joined-empty", "Tab", "line-start"],
] as const) {
  const plan = planOf(`${name === "joined-empty" ? "mixed" : "bullet"}/dimensions/move-regressions/${name}`);
  want(
    `A1 ${name}: an unjustified refusal is not blessed by the independent model`,
    await refusedAt(plan, { from: { item: 1, name: place }, key, scope: "caret" }),
    [undefined, "differs", true]
  );
}
for (const [name, key, expected] of [
  ["lazy-literal-tab", "Tab", "- z\n  - a\n    > p\n          >\tq"],
  ["lift-lazy-literal-tab", "Shift-Tab", "- z\n- a\n  > p\n        >\tq"],
  ["inner-lazy-quote", "Tab", "- z\n  - a\n     > > p\n     >    q"],
] as const) {
  const plan = planOf(`bullet/dimensions/move-regressions/${name}`);
  const spec: KeySpec = { from: { item: 1, name: "line-end" }, key, scope: "caret" };
  const edit = helper.listTabEdit(plan.spec.text, offsetOf(plan.items, spec.from), key === "Shift-Tab");
  const actual = edit === undefined ? plan.spec.text : plan.spec.text.slice(0, edit.start) + edit.replacement + plan.spec.text.slice(edit.end);
  want(`A2 ${name}: the parsed quote boundary keeps literal tab bytes`, [
    plainMoveAt(plan.spec.text, parse, plan.items, spec),
    readBackRefusalAt(plan.spec.text, parse, plan.items, spec),
    actual,
  ], [expected, undefined, expected]);
}
const lazyNewline = textareaEnter(planOf("numbered/dimensions/move-regressions/newline-lazy-literal-tab").spec.text, 4);
want("A2 a widening newline keeps the lazy paragraph's literal tab", [
  lazyNewline.text.endsWith(">\tq"),
  lazyNewline.text.slice(lazyNewline.text.lastIndexOf("\n", lazyNewline.caretAfterKey - 1) + 1, lazyNewline.caretAfterKey),
], [true, "10. "]);
const emptyNumberNewline = textareaEnter(planOf("bullet/dimensions/move-regressions/newline-empty-number-tab").spec.text, 6);
want("A3 a new marker's one-space content column keeps kid under the empty numbered marker", [
  read(emptyNumberNewline.text),
  emptyNumberNewline.text.slice(emptyNumberNewline.text.lastIndexOf("\n", emptyNumberNewline.caretAfterKey - 1) + 1, emptyNumberNewline.caretAfterKey),
], [[["Zed", null, 1, null], ["", null, 1, null], ["kid", "", 2, null]], "- "]);
want(
  "M tab after a non-empty nested marker: 18 later-block texts, four same-line code, four quote-chain and two quoted-fence texts, the two original cases byte for byte",
  [
    tabAfterPlans.length,
    planById.get("numbered/dimensions/tab-after-nested-marker/newline-widens-indented-code")?.spec.text,
    planById.get("bullet/dimensions/tab-after-nested-marker/tab-sinks-indented-code")?.spec.text,
  ],
  [30, "9. a\n   -\tb\n\n\t\t    code", "- z\n- a\n  - -\tb\n\n\t\t    code"]
);
want(
  "M each tab-after text: GFM reads item b, with its later code or HTML block held by b",
  tabAfterPlans.filter((plan) => !/same-line|quote/.test(plan.spec.id)).filter((plan) => {
    const blocks = readBlocks(plan.spec.text);
    return !read(plan.spec.text).some(([words]) => words === "b") ||
      !blocks.some(([kind, words, parent]) => parent === "b" && (kind === "code" || kind === "html") && words.includes("code"));
  }).map((plan) => plan.spec.id),
  []
);
want(
  "M same-line code after a nested marker's or quote's tabs: GFM's code values at the input",
  tabAfterPlans.filter((plan) => /same-line|quote-code|quote-fence/.test(plan.spec.id)).map((plan) => [plan.spec.text, literalValues(plan.spec.text)]),
  [
    ["9. a\n   -\t\tcode", ["   code"]],
    ["9. a\n   -\t    \tcode", ["   \tcode"]],
    ["- z\n- a\n   -\t\tcode", ["   code"]],
    ["- z\n- a\n  -\t    \tcode", ["\tcode"]],
    ["9. a\n   >\t    code", ["   code"]],
    ["- z\n- a\n  >\t    code", ["code"]],
    ["9. a\n   > ```\n   > x\n   >\t\n   > ```", ["x\n   "]],
    ["- z\n- a\n   > ```\n   > x\n   >\t\n   > ```", ["x\n   "]],
    ["9. a\n   -\t    code", ["   code"]],
    ["- z\n- a\n  -\t    code", ["code"]],
  ]
);
want(
  "M Tab on a: each marker's and quote's structural columns become spaces, a cut tab's rest too, the code's own bytes stay",
  ["- z\n- a\n   -\t\tcode", "- z\n- a\n  -\t    \tcode", "- z\n- a\n  >\t    code", "- z\n- a\n  > -\tb", "- z\n- a\n   > ```\n   > x\n   >\t\n   > ```", "- z\n- a\n  -\t    code"].map((text) => {
    const move = plainMoveAt(text, parse, adHoc(text).items, { from: { item: 1, name: "line-end" }, key: "Tab", scope: "caret" });
    return [move, literalValues(move)];
  }),
  [
    ["- z\n  - a\n     -        code", ["   code"]],
    ["- z\n  - a\n    -     \tcode", ["\tcode"]],
    ["- z\n  - a\n    >     code", ["code"]],
    ["- z\n  - a\n    > -   b", []],
    ["- z\n  - a\n     > ```\n     > x\n     >    \n     > ```", ["x\n   "]],
    ["- z\n  - a\n    -     code", ["code"]],
  ]
);
for (const [id, text, key, at, code, place] of [
  ["numbered/dimensions/tab-after-nested-marker/newline-widens-indented-code", "9. a\n   -\tb\n\n\t\t    code", "Enter", 4, "code", "1:line-end"],
  ["bullet/dimensions/tab-after-nested-marker/tab-sinks-indented-code", "- z\n- a\n  - -\tb\n\n\t\t    code", "Tab", 6, "code", "2:words-start"],
  ["numbered/dimensions/tab-after-nested-marker/newline-widens-same-line-code-tab-spaces", "9. a\n   -\t    code", "Enter", 4, "   code", "1:line-end"],
  ["bullet/dimensions/tab-after-nested-marker/tab-sinks-same-line-code-tab-spaces", "- z\n- a\n  -\t    code", "Tab", 6, "code", "2:words-start"],
] as const) {
  const plan = planById.get(id);
  want(
    `M v37 exact input and key: ${id}`,
    [plan?.spec.text, plan === undefined ? [] : plan.specs.filter((spec) => spec.key === key && spec.scope === "caret" && offsetOf(plan.items, spec.from) === at).map(placeLabel), literalValues(text)],
    [text, [place], [code]]
  );
}
// Enter's independent plain move lifts the last empty sub-item. A tab after its quote is container
// structure up to the empty marker; the marker's own empty padding is outside this conversion.
const enterLiftText = "> - a\n>   - b\n>\t-";
const enterLiftTab = "> - a\n>   - b\n>   -\t";
want(
  "M Enter's empty-item lift uses the same quote and marker boundary rule",
  [
    plainMoveAt(enterLiftText, parse, adHoc(enterLiftText).items, { from: { item: 2, name: "line-end" }, key: "Enter", scope: "caret" }),
    plainMoveAt(enterLiftTab, parse, adHoc(enterLiftTab).items, { from: { item: 2, name: "line-end" }, key: "Enter", scope: "caret" }),
  ],
  ["> - a\n>   - b\n> -", "> - a\n>   - b\n> -\t"]
);
const tabAfterText = "- z\n- a\n  - -\tb\n\n\t\t    code";
const tabAfterSpec: KeySpec = { from: { item: 1, name: "line-end" }, key: "Tab", scope: "caret" };
const tabAfterMove = plainMoveAt(tabAfterText, parse, adHoc(tabAfterText).items, tabAfterSpec);
want(
  "M the independent plain move expands only a moved non-empty marker's tab padding at its old width, keeping its code",
  [tabAfterMove, literalValues(tabAfterMove), readBackRefusalAt(tabAfterText, parse, adHoc(tabAfterText).items, tabAfterSpec)],
  ["- z\n  - a\n    - -   b\n\n              code", ["code"], undefined]
);
const htmlOpeners: Record<string, RegExp> = {
  "html-1": /^<pre>/, "html-2": /^<!--/, "html-3": /^<\?/, "html-4": /^<![A-Z]/, "html-5": /^<!\[CDATA\[/, "html-6": /^<div>/, "html-7": /^<custom>/,
};
const holds = (cell: (typeof matrix.cells)[number]): boolean => {
  const text = planById.get(cell.textId)?.spec.text ?? "";
  const base = planById.get(`${cell.kind}/${cell.shape}`)?.spec.text ?? "";
  const depths = (markdown: string) => read(markdown).map(([, , depth]) => depth);
  const blocks = readBlocks(text);
  switch (cell.dimension) {
    case "space-indent": return !/^(?:> ?)*\t/m.test(text);
    case "tab-indent": return /^(?:> )*\t/m.test(text) && JSON.stringify(depths(text)) === JSON.stringify(depths(base));
    case "padded-marker": return /^(?:> )*[ \t]*(?:-|\d+\.)   \S/m.test(text) && JSON.stringify(depths(text)) === JSON.stringify(depths(base));
    case "bare-marker": return /^(?:> )*[ \t]*(?:-|\d+\.)(?: \[[ x]\])?$/m.test(text) && read(text).some(([words]) => words === "");
    case "fenced-code": case "indented-code": case "unclosed-code": return blocks.some(([kind, words]) => kind === "code" && words.trim() === "literal");
    case "quotes": return text.split("\n").every((line) => line.startsWith(">"));
    case "gaining-digit": return cell.kind === "numbered" ? /^(?:> )*9\. /m.test(text) && /^(?:> )*10\.(?: |$)/m.test(text) : read(text).some(([words]) => words === "Width");
    default: return blocks.some(([kind, words]) => kind === "html" && htmlOpeners[cell.dimension].test(words.trimStart()) && words.includes("literal"));
  }
};
want("M each cell's text holds its dimension, as GFM reads it", matrix.cells.filter((cell) => !holds(cell)).map((cell) => cell.textId), []);
for (const dimension of DIMENSIONS) {
  const cells = matrix.cells.filter((cell) => cell.dimension === dimension);
  console.log(`matrix ${dimension}: ${cells.length} cells (${cells.filter((cell) => cell.reused).length} reused), ${cells.map((cell) => cell.textId).join(", ")}`);
}
const dimensionSpecs = dimensionPlans.flatMap((plan) => plan.specs);
want(
  "M the dimension group's ids follow every earlier id, each once, with every key family per text",
  [
    Math.min(...dimensionSpecs.map((each) => each.id)),
    Math.max(...dimensionSpecs.map((each) => each.id)),
    new Set(dimensionSpecs.map((each) => each.id)).size,
    total,
    // As `coverage` requires: selections where at least two items have places.
    dimensionPlans.filter((plan) => ![
      "Enter caret", "Tab caret", "Shift-Tab caret",
      ...(plan.items.filter((item) => item.places.size > 0).length > 1 ? ["Tab selection", "Shift-Tab selection"] : []),
    ].every((family) => plan.specs.some((each) => `${each.key} ${each.scope}` === family))).map((plan) => plan.spec.id),
  ],
  [99134, total - 1, total - 99134, 99134 + dimensionSpecs.length, []]
);
console.log(`dimension group: ids 99134–${total - 1}, ${dimensionSpecs.length} cases over ${dimensionPlans.length} texts`);
const dimensionBaselines: string[] = [];
const baselineReading = { admitted: 0, carried: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 0 };
for (const plan of dimensionPlans) {
  await editor.open(withPlaceholders(plan.spec.text, plan.items), ({ view, handle }) => {
    const own = editorItems(view.state.doc);
    const stored = handle.getMarkdown();
    const checked = checkedHtmlBlocks(editorBlocks(view.state.doc), readBlocks(plan.spec.text), readBlocks(stored), stored, own.map((each) => each.item));
    for (const key of Object.keys(baselineReading) as (keyof typeof baselineReading)[]) baselineReading[key] += checked.reading[key];
    const aligned =
      sameItems(own.map((each) => each.item), read(plan.spec.text)) &&
      sameBlocks(checked.blocks, readBlocks(plan.spec.text)) &&
      plan.items.every((item, index) => own[index]?.paragraphSize === (item.box !== undefined ? 0 : item.paragraphSize));
    if (!aligned) dimensionBaselines.push(plan.spec.id);
  });
}
console.log(`dimension baselines through the checked HTML reading: ${JSON.stringify(baselineReading)}; baseline-differs ${JSON.stringify(dimensionBaselines)}`);
// Plan v101 item 33: the 14 bullet and numbered HTML blocks after an empty last item differ only by
// their first line's indentation; the seven task texts' writer ejection has carrier LINUX-3425.
want("M every dimension baseline reads as GFM's through the checked HTML reading", [dimensionBaselines, baselineReading.carried], [[], 7]);
// Plan v98 item 31's controls: each must stay a paragraph, and fail the comparison, if the reading
// admitted it. The editor's own documents are read where the editor can hold the shape.
const htmlBlocksOf = async (text: string) => {
  let blocks: Block[] = [];
  let stored = "";
  await editor.open(text, ({ view, handle }) => {
    blocks = editorBlocks(view.state.doc);
    stored = handle.getMarkdown();
  });
  return { blocks, stored };
};
const htmlPositive = await htmlBlocksOf("- Alpha\n\n  <div>\n  literal\n  </div>");
const htmlWords = await htmlBlocksOf("- Alpha\n\n  <b>x</b> y");
const htmlAt = (words: string): Block => [HTML_PARAGRAPH, words, "Alpha", 1, 0, 1];
const readingOf = (document: readonly Block[], gfmText: string, storedText: string) =>
  checkedHtmlBlocks(document, readBlocks(gfmText), readBlocks(storedText));
const htmlControls = [
  ["positive: one HTML block", readingOf(htmlPositive.blocks, "- Alpha\n\n  <div>\n  literal\n  </div>", htmlPositive.stored)],
  ["HTML plus words <b>x</b> y", checkedHtmlBlocks(htmlWords.blocks, [["html", "<b>x</b> y", "Alpha", 1, 0, 1]], [["html", "<b>x</b> y", "Alpha", 1, 0, 1]])],
  ["HTML value differing from GFM's block", readingOf([htmlAt("<div>\nliteral\n</div>")], "- Alpha\n\n  <div>\n  other\n  </div>", "- Alpha\n\n  <div>\n  literal\n  </div>")],
  ["one paragraph across GFM's blank line", readingOf([htmlAt("<div>\n\nliteral\n</div>")], "- Alpha\n\n  <div>\n\n  literal\n  </div>", "- Alpha\n\n  <div>\n\n  literal\n  </div>")],
  ["stored Markdown changes the HTML", readingOf([htmlAt("<div>\nliteral\n</div>")], "- Alpha\n\n  <div>\n  literal\n  </div>", "- Alpha\n\n  &lt;div&gt; literal &lt;/div&gt;")],
  ["first-line indentation up to three columns", readingOf([htmlAt("<div>\nliteral\n</div>")], "- Alpha\n\n     <div>\n  literal\n  </div>", "- Alpha\n\n  <div>\n  literal\n  </div>")],
  ["a later line's HTML value changes", readingOf([htmlAt("<div>\n  literal\n</div>")], "- Alpha\n\n  <div>\n  literal\n  </div>", "- Alpha\n\n  <div>\n    literal\n  </div>")],
] as const;
want(
  "M the HTML reading: the editor's kinds, and each control's admitted count and failure",
  [
    [htmlPositive.blocks[0]?.[0], htmlWords.blocks[0]?.[0]],
    ...htmlControls.map(([name, { blocks, reading }]) => [name, blocks[0]?.[0], reading]),
  ],
  [
    [HTML_PARAGRAPH, "paragraph"],
    ["positive: one HTML block", "html", { admitted: 1, carried: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 0 }],
    ["HTML plus words <b>x</b> y", "paragraph", { admitted: 0, carried: 0, notHtmlOnly: 1, roundTripDiffers: 0, valueDiffers: 0 }],
    ["HTML value differing from GFM's block", "paragraph", { admitted: 0, carried: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 1 }],
    ["one paragraph across GFM's blank line", "paragraph", { admitted: 0, carried: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 1 }],
    ["stored Markdown changes the HTML", "paragraph", { admitted: 0, carried: 0, notHtmlOnly: 0, roundTripDiffers: 1, valueDiffers: 0 }],
    ["first-line indentation up to three columns", "html", { admitted: 1, carried: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 0 }],
    ["a later line's HTML value changes", "paragraph", { admitted: 0, carried: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 1 }],
  ]
);
const htmlText = "- Alpha\n\n  <div>\n  literal\n  </div>";
want(
  "M a failed HTML condition fails the comparison, even where the stored Markdown reads alike",
  htmlControls.map(([, { reading }]) => classOf({ box: htmlText, editor: htmlText, htmlReading: reading })),
  ["same", "differs", "differs", "differs", "differs", "same", "differs"]
);
// Plan v101 item 33: an emptied task's HTML that the writer ejects through LINUX-3425's exact
// path is judged against the editor document. A document that already differs from GFM, or any
// other writer loss, still fails the comparison.
const taskHtml = "- [ ] Alpha\n- [x] Bravo\n- [ ] \n\n  <pre>\n  literal\n  </pre>";
const taskPlan = adHoc(taskHtml);
let taskDocument: { blocks: Block[]; items: GfmItem[]; stored: string } = { blocks: [], items: [], stored: "" };
await editor.open(withPlaceholders(taskHtml, taskPlan.items), ({ view, handle }) => {
  taskDocument = { blocks: editorBlocks(view.state.doc), items: editorItems(view.state.doc).map((each) => each.item), stored: handle.getMarkdown() };
});
const taskReading = (document: readonly Block[], stored: string, items = taskDocument.items) => checkedHtmlBlocks(document, readBlocks(taskHtml), readBlocks(stored), stored, items);
const taskCases = [
  ["carried writer ejection", taskReading(taskDocument.blocks, taskDocument.stored)],
  ["task document already differs from GFM", taskReading(taskDocument.blocks.map((block) => [block[0], block[1].replace("literal", "other"), ...block.slice(2)] as Block), taskDocument.stored)],
  ["another writer loss", taskReading(taskDocument.blocks, taskDocument.stored.replace("\n[ ] \n  <pre>\n  literal\n  </pre>", "\n\n<pre>\nliteral\n</pre>"))],
] as const;
want(
  "M item 33's task-text reading: only the exact writer ejection is carried",
  [taskDocument.stored, ...taskCases.map(([name, { reading }]) => [name, reading])],
  [
    "* [ ] Alpha\n* [x] Bravo\n*\n[ ] \n  <pre>\n  literal\n  </pre>\n",
    ["carried writer ejection", { admitted: 1, carried: 1, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 0 }],
    ["task document already differs from GFM", { admitted: 0, carried: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 1 }],
    ["another writer loss", { admitted: 0, carried: 0, notHtmlOnly: 0, roundTripDiffers: 1, valueDiffers: 0 }],
  ]
);
want(
  "M the carried task loss is editor-defect, not difference (3); the two task controls fail",
  taskCases.map(([, { blocks, reading }]) =>
    classOf({ box: taskHtml, docBlocks: blocks, docItems: taskDocument.items, editor: taskDocument.stored, htmlReading: reading })
  ),
  ["editor-defect", "differs", "differs"]
);
// D2 for the blank-line normalization too: a marker-only line inside code, a fence or HTML is that
// block's text, so (2) never puts a blank line before it; one directly under words still gets it.
want(
  "D2 blankBeforeMarkerOnlyLines leaves code, fence and HTML lines alone",
  [
    "* Alpha\n  *\n* Charlie",
    "- Alpha-x\n  ```\n  -\n  ```\n- Charlie",
    "- Alpha-x\n  <div>\n  -\n  </div>\n- Charlie",
    "- Alpha-x\n\n      -\n- Charlie",
    "- Alpha-x\n  <!--\n  -\n  -->\n- Charlie",
  ].map((text) => blankBeforeMarkerOnlyLines(text, parse) === text),
  [false, true, true, true, true]
);
const dimensionWitnesses = dimensionPlans.flatMap((plan) =>
  plan.specs.flatMap((spec) => {
    const refusal = readBackRefusalAt(plan.spec.text, parse, plan.items, spec);
    return refusal === undefined ? [] : [{ ...refusal, input: plan.spec.text, plainMove: plainMoveAt(plan.spec.text, parse, plan.items, spec), spec }];
  })
);
want(
  "M each dimension refusal has its own complete witness",
  dimensionWitnesses.filter((each) => each.unit === "" || !["outside-block-changed", "moved-item-not-preserved"].includes(each.reason) || each.plainMove === each.input || each.expected === each.actual).length,
  0
);
console.log(`dimension read-back refusals: ${dimensionWitnesses.length} (${[...new Set(dimensionWitnesses.map((each) => each.spec.textId))].join(", ")})`);

// Across the set, each read-back refusal names a source block. Outside changes come from blank
// lines that end empty items, blocks after a newline lift, and sinks that put later lines in a
// new container. The moved-item control turns an adopted thematic break into a setext underline.
const refusals = plans.flatMap((plan) =>
  plan.specs.flatMap((spec) => {
    const refusal = readBackRefusalAt(plan.spec.text, parse, plan.items, spec);
    return refusal === undefined ? [] : [{ reason: refusal.reason, text: plan.spec.id }];
  })
);
const refusedTexts = (reason: string) => [...new Set(refusals.filter((each) => each.reason === reason).map((each) => each.text))].sort();
want("11 the texts of the set whose plain move changes an outside block", refusedTexts("outside-block-changed"), [
  "bullet/blank-child-para",
  "bullet/code-after-bare",
  "bullet/code-after-empty",
  "bullet/empty-line-blank-dash",
  "bullet/empty-line-blank-plus",
  "bullet/empty-line-blank-star",
  "bullet/empty-line-top-blank",
  "bullet/empty-line-top-blank-kid",
  "bullet/fence-open-sibling",
  "bullet/fence-open-sibling-tilde",
  "bullet/indented-sibling-2",
  "bullet/indented-sibling-3",
  "bullet/indented-sibling-quoted",
  "bullet/lift-fence-outdented-close",
  "bullet/lift-fence-outdented-content",
  "bullet/lift-fence-outdented-quoted",
  "bullet/lift-list-outdented-sibling",
  "bullet/lift-quote-outdented-line",
  "bullet/readback-review-paragraph-list",
  "bullet/readback-review-quote-lazy",
  "bullet/readback-v78-padded-empty-code",
  "bullet/readback-v78-padded-empty-para",
  "numbered/empty-line-blank-dot",
  "numbered/empty-line-blank-paren",
  "numbered/lift-fence-outdented-content",
  "numbered/readback-v78-padded-empty-para",
  "task/blank-child-para",
]);
want("11 the texts whose correctly moved adopted block is not preserved", refusedTexts("moved-item-not-preserved"), [
  "mixed/readback-adopted-break-setext",
]);
console.log(
  `cases of the set the plain move's read-back refuses: ${refusals.length} (${refusals.filter((each) => each.reason === "outside-block-changed").length} outside-block-changed, ${refusals.filter((each) => each.reason === "moved-item-not-preserved").length} moved-item-not-preserved)`
);
const keyedCases = allPlans.reduce((sum, plan) => sum + plan.specs.filter((spec) => spec.scope !== "selection").length, 0);
console.log(
  `set: ${allPlans.length} texts, ${total} cases, ${keyedCases} of them Enter or a caret Tab or Shift+Tab, typed after where the key changes both boxes`
);
want(
  "9 the code-boundary and plan v85 texts' editor baselines read as GFM's",
  [boundaryPlans.length, boundaryBaselines],
  [20, boundaryPlans.map((plan) => [plan.spec.id, true, true])]
);
console.log(`${rows} fixtures passed (fixtures, not a Go run)`);
