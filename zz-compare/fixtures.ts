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
  blankItemWrittenBare,
  checkedHtmlBlocks,
  codeSpanAsFence,
  emptyItemHoldsMore,
  HARD_BREAK,
  HTML_PARAGRAPH,
  htmlStartAsBlock,
  blocksAsTasks,
  definitionsOf,
  type GfmItem,
  type HtmlTail,
  keyCaretAt,
  laterBlockReadAsLazyLine,
  leadingLineFeedsWritten,
  leadingSpaceAsPadding,
  linkEdgeNbspMoved,
  linkEndSpaceDropped,
  type Leaf,
  htmlBlockValue,
  listBlocks,
  listItems,
  markdownLeaves,
  markEdgeDelimitersAsText,
  marksLostOnLoad,
  type MdNode,
  personCaret,
  paragraphOwnership,
  proseWords,
  quotedEmptyItemAsWords,
  restoreHtmlPrefixes,
  sameBlocks,
  sameItems,
  serializeLeaves,
  startHtmlFails,
  joinLinksSplitAtBreaks,
  linkSplitAlike,
  terminalItemRunsBackslashed,
  terminalItemRunsDropped,
  terminalLinkBreakDropped,
  WRITER_EJECTION,
  wordsAndHtmlOnOneLine,
  wordsBeforeHtml,
} from "./items.ts";
import {
  againstOwnDocument,
  blankBeforeMarkerOnlyLines,
  blankParagraphCarried,
  BOX_THREW,
  boxMarkerLines,
  boxReadingSeed,
  classify,
  type Compared,
  FAILING,
  HELD_EDITOR_MOVED,
  HELD_NO_OP,
  HELD_UNWITNESSED,
  judgedClass,
  htmlReadingOfBox,
  markerLinesUnderWords,
  MARK_LOST_ON_LOAD,
  NAMED,
  NATIVE_EDIT_BREACH,
  NO_OP_CHANGED,
  ownMarkerUnderWords,
  pathsDiffering,
  tabPaddedEmpty,
  UNNEEDED_DROP,
  UNNEEDED_RESPELLING,
} from "./named.ts";
import {
  afterCodeMatrix,
  type CaseSpec,
  definitionQuoteMatrix,
  dimensionMatrix,
  DIMENSIONS,
  emptyFirstMatrix,
  hChainMatrix,
  pieceFamilyErrors,
  pieceMatrix,
  type ItemPlaces,
  editorPlace,
  itemPlaces,
  offsetOf,
  placeLabel,
  planSet,
  RAW_INTENT_ROWS,
  rawIntentMatrix,
  r7Offset,
  seededPlaces,
  withPlaceholders,
} from "./cases.ts";
import { boxEmptySinkColumns, boxReadingText, dropJudgment, independentTypingAt, KEPT_TAB_BOX, movedEmptyMarkersAt, movedLinesAt, movedQuoteLinesAt, newItemLineAt, newlineFormRefusalAt, newlineIntentAt, noOpOf, plainMoveAt, plainNewlineAt, READ_BACK_REASONS, readBackRefusalAt, respellingJudgment, splitColumnKept, wordlessNewLine } from "./noop.ts";
import { editorBlocks, editorItems, editorPlaceOf, loadEditor, type MarksEditor, type PmNode } from "./editor.ts";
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
  readonly keyItem?: Compared["keyItem"];
  readonly atKey?: Compared["atKey"];
  readonly personCaret?: Compared["personCaret"];
  readonly typing?: Compared["typing"];
  readonly noOp?: Compared["noOp"];
  readonly refusedMove?: Compared["refusedMove"];
  readonly boxEmptySink?: Compared["boxEmptySink"];
  readonly newItemLine?: Compared["newItemLine"];
  readonly splitColumn?: Compared["splitColumn"];
  readonly movedQuoteLines?: Compared["movedQuoteLines"];
  readonly movedEmptyMarkers?: Compared["movedEmptyMarkers"];
  readonly movedLines?: Compared["movedLines"];
  readonly docItems?: readonly GfmItem[];
  readonly docBlocks?: readonly Block[];
  /** The stored blocks `classify` compares, as run.ts passes `checkedHtmlBlocks`' `stored`; by
   *  default the blocks of the stored Markdown as read. */
  readonly editorBlocks?: readonly Block[];
  readonly htmlReading?: Compared["htmlReading"];
  /** Markdown that reads as the editor's own document, its items and blocks; by default the
   *  editor's stored Markdown, a document the writer wrote as it is. */
  readonly document?: string;
  readonly boxTaken?: boolean;
  readonly editorTaken?: boolean;
  /** Both boxes read through the joined-link reading, as run.ts reads a link-split text. */
  readonly linkSplit?: boolean;
  readonly markLostOnLoad?: Compared["markLostOnLoad"];
}
export async function fixtureHelpers(root: string) {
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
/** The reader `checkedHtmlBlocks` reads stored Markdown again with, as `stored` was read. */
const readStored = (markdown: string) => ({ blocks: readBlocks(markdown), items: read(markdown) });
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

const classOf = (fixture: Fixture) => {
  const reader = fixture.linkSplit === true ? (text: string) => joinLinksSplitAtBreaks(read(text)) : read;
  const documentMarkdown = fixture.document ?? fixture.editor;
  const docItems = fixture.docItems ?? reader(documentMarkdown);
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
      keyItem: fixture.keyItem,
      leaves,
      noOp: fixture.noOp,
      refusedMove: fixture.refusedMove,
      boxEmptySink: fixture.boxEmptySink,
      newItemLine: fixture.newItemLine,
      splitColumn: fixture.splitColumn,
      movedQuoteLines: fixture.movedQuoteLines,
      movedEmptyMarkers: fixture.movedEmptyMarkers,
      markLostOnLoad: fixture.markLostOnLoad,
      movedLines: fixture.movedLines,
      parse,
      personCaret: fixture.personCaret,
      typing: fixture.typing,
      read: reader,
      readBlocks,
      scope: fixture.scope ?? "caret",
      shape: fixture.shape ?? "fixture",
      textareaBlocks: readBlocks(fixture.box),
      textareaItems: reader(fixture.box),
      textareaText: fixture.box,
      typedAt: fixture.typedAt ?? (fixture.box.includes("Zed") ? fixture.box.indexOf("Zed") : undefined),
    },
    {
      blocks: fixture.editorBlocks ?? readBlocks(fixture.editor),
      document: { blocks: fixture.docBlocks ?? readBlocks(documentMarkdown), items: docItems },
      items: reader(fixture.editor),
      markdown: fixture.editor,
    },
    fixture.boxTaken ?? true,
    fixture.editorTaken ?? true
  );
};
  return { classOf, isReference, leaves, parse, read, readBlocks, readStored };
}

let rows = 0;
export const want = (name: string, got: unknown, expected: unknown) => {
  assert.deepEqual(got, expected, `${name}: got ${JSON.stringify(got)}, want ${JSON.stringify(expected)}`);
  rows++;
  console.log(`PASS ${name}: ${JSON.stringify(got)}`);
};

export interface FixtureReaders {
  readonly read: (text: string) => GfmItem[];
  readonly readBlocks: (text: string) => Block[];
  readonly readStored: (text: string) => { readonly blocks: Block[]; readonly items: GfmItem[] };
}

// Each group is one writer loss: the editor's document and the Markdown its writer stored. A
// carrier counts an editor defect apart, so its check must carry its own loss and nothing more:
// not another path's shape, and not its own shape with a second word changed.
export function writerCarrierControls({ read, readBlocks, readStored }: FixtureReaders) {
const writerChecks: [string, (own: { items: GfmItem[]; blocks: Block[] }, stored: string) => boolean][] = [
  ["A", (own, stored) => laterBlockReadAsLazyLine(own, readStored(stored))],
  ["C", (own, stored) => leadingLineFeedsWritten(own, stored, readStored)],
  ["D", (own, stored) => blankItemWrittenBare(own, stored, readStored)],
  ["E", (own, stored) => leadingSpaceAsPadding(own, stored, readStored)],
  ["G", (own, stored) => markEdgeDelimitersAsText(own, readStored(stored))],
  ["H", (own, stored) => htmlStartAsBlock(own, stored, readStored)],
  ["B", (own, stored) => linkEndSpaceDropped(own, readStored(stored))],
  ["I", (own, stored) => linkEdgeNbspMoved(own, readStored(stored))],
  ["J", (own, stored) => codeSpanAsFence(own, stored, readStored)],
];
for (const [group, carrier, items, blocks, stored] of [
  ["A", "A", [["Alpha", null, 1, null], ["Bravo", "Alpha", 2, null], ["Charlie", "Alpha", 2, null], ["Delta", null, 1, null]], [["paragraph", "Zed", "Alpha", 1, 0, 2]], "* Alpha\n  * Bravo\n  Zed\n  * Charlie\n* Delta\n"],
  ["B", "B", [["Alpha", null, 1, null], ["", null, 1, null], ["[Bold ](https://x.y)", null, 1, null], ["Charlie", null, 1, null]], [], "* Alpha\n*\n* [Bold](https://x.y) \n* Charlie\n"],
  ["C1", "C", [["Alpha", null, 1, null], ["", null, 1, null], ["\n\nZed", null, 1, null], ["Bravo", "\n\nZed", 2, null], ["Charlie", null, 1, null]], [], "* Alpha\n*\n*\n\n  Zed\n  * Bravo\n* Charlie\n"],
  ["C2", "C", [["Alpha", null, 1, null], ["\nZed", "Alpha", 2, null], ["Bravo", "\nZed", 3, null], ["Charlie", null, 1, null]], [], "* Alpha\n  *\n    Zed\n    * Bravo\n* Charlie\n"],
  ["D", "D", [["Alpha", null, 1, null], [" ", "Alpha", 2, null], ["Zed", "Alpha", 2, null], ["Bravo", "Zed", 3, null], ["Charlie", null, 1, null]], [], "* Alpha\n  *  \n  * Zed\n    * Bravo\n* Charlie\n"],
  ["E", "E", [["Alpha", null, 1, null], [" **Bold text**", null, 1, null], ["Bravo", " **Bold text**", 2, null], ["Charlie", null, 1, null]], [], "* Alpha\n*  **Bold text**\n  * Bravo\n* Charlie\n"],
  ["F", "E", [["Alpha", null, 1, null], [" `js\nBravo`", null, 1, null], ["Charlie", null, 1, null]], [], "* Alpha\n*  `js\n  Bravo`\n* Charlie\n"],
  ["G", "G", [["Alpha **Bold\u00a0**", null, 1, null], ["**Zedtext**", null, 1, null], ["Bravo", "**Zedtext**", 2, null], ["Charlie", null, 1, null]], [], "* Alpha **Bold\u00a0**\n* **Zedtext**\n  * Bravo\n* Charlie\n"],
  ["H", "H", [["Alpha <kbd>Ctrl", null, 1, null], ["</kbd>", null, 1, null], ["Bravo", "</kbd>", 2, null], ["Charlie", null, 1, null]], [], "* Alpha <kbd>Ctrl\n* </kbd>\n  * Bravo\n* Charlie\n"],
  ["I", "I", [["Alpha", null, 1, null], ["[Bold\u00a0](https://x.y)", null, 1, null], ["[ \u00a0more](https://x.y)", null, 1, null], ["Charlie", null, 1, null]], [], "* Alpha\n* [Bold\u00a0](https://x.y)\n*  \u00a0[more](https://x.y)\n* Charlie\n"],
  ["J", "J", [["Alpha ", null, 1, null], ["`js\nBravo\n\\`b\\` \\`\\`c\\`\\` Delta`", null, 1, null], ["Charlie", null, 1, null]], [], "* Alpha \n* ```js\n  Bravo `b` ``c`` Delta```\n* Charlie\n"],
] as [string, string, GfmItem[], Block[], string][]) {
  const own = { blocks, items };
  want(`B uncarried ${group}: the stored Markdown reads otherwise than the document, and only its own writer path's check carries it`, [
    sameItems(read(stored), items) && sameBlocks(readBlocks(stored), blocks),
    writerChecks.filter(([, carried]) => carried(own, stored)).map(([name]) => name),
  ], [false, [carrier]]);
  want(`B carrier ${group}: its real loss is carried, a second changed word is not`, [
    writerChecks.find(([name]) => name === carrier)![1](own, stored),
    writerChecks.filter(([, carried]) => carried(own, stored.replace("Charlie", "Charly"))).map(([name]) => name),
  ], [true, []]);
}
}

// A newline refusal and the prefix-loss retry each let a case pass without reading as the
// editor's document, so each real case is paired with a neighbor that must not take the excuse:
// a text whose key moves, or a stored Markdown with a loss beyond the located one.
export async function excuseControls(root: string) {
  const { classOf, isReference, parse, readBlocks, readStored } = await fixtureHelpers(root);
  const { editor } = await loadEditor(root);
  for (const [name, text, caret, reason, moving, movingCaret] of [
    ["X1", "- Alpha\n- \n\n      code", 10, "outside-block-changed", "- Alpha\n- \n- Charlie", 10],
    ["X2", "- a\n  - \n\n  para", 8, "outside-block-changed", "- a\n  - b\n  - ", 14],
    ["X3", "- P\n  - B\n  -\npara", 13, "typed-word-changes-later-block", "- P\n  - B\n  -", 13],
    ["X4", "- a\n\n      code\n  - b", 20, "empty-item-read-as-words", "- a\n\n  ```\n  code\n  ```\n  - b", 28],
  ] as const) {
    const probe = async (source: string, offset: number) => {
      const places = itemPlaces(source, parse(source), isReference);
      const spec: Pick<CaseSpec, "from" | "key" | "scope"> = {
        from: { item: places.findLastIndex((item) => item.lineStart <= offset), name: `at-${offset}` },
        key: "Enter", scope: "caret",
      };
      let before: GfmItem[] = [];
      let after: GfmItem[] = [];
      let blocks: Block[] = [];
      let markdown = "";
      let taken = false;
      let editorChanged = false;
      await editor.open(withPlaceholders(source, places), ({ view, handle }) => {
        const own = editorItems(view.state.doc);
        const at = editorPlaceOf(source, places, own, spec.from, spec.key, spec.scope, true);
        editor.select(view, at, at);
        before = own.map(({ item }) => item);
        const document = JSON.stringify(view.state.doc.toJSON());
        taken = editor.pressKey(view, "Enter").defaultPrevented;
        editorChanged = JSON.stringify(view.state.doc.toJSON()) !== document;
        after = editorItems(view.state.doc).map(({ item }) => item);
        blocks = editorBlocks(view.state.doc);
        markdown = handle.getMarkdown();
      });
      const refusal = readBackRefusalAt(source, parse, places, spec);
      const kind = noOpOf(source, parse, places, spec, { before, after, taken });
      const witness = refusal === undefined ? undefined : { ...refusal, input: source, plainMove: plainMoveAt(source, parse, places, spec) };
      const keptClass = classOf({
        beforeKey: source, box: source, editor: markdown, docItems: after, docBlocks: blocks,
        editorTaken: taken, noOp: kind === undefined ? undefined : { kept: true, kind },
      });
      const heldKey = (proof: typeof witness) => (kind === undefined ? undefined : { editorChanged, kept: true, kind, witness: proof });
      const changed = classOf({
        beforeKey: source, box: `${source}x`, editor: markdown, docItems: after, docBlocks: blocks,
        editorTaken: taken, noOp: kind === undefined ? undefined : { kept: false, kind },
      });
      return {
        changed, held: judgedClass(keptClass, undefined, heldKey(witness)), kind, reason: refusal?.reason,
        unwitnessed: judgedClass(keptClass, undefined, heldKey(undefined)),
      };
    };
    const real = await probe(text, caret);
    const neighbor = await probe(moving, movingCaret);
    want(`Excuse ${name}: a real refusal is held; applying it to its moving neighbor fails`, [
      real.reason, real.kind, real.held, real.unwitnessed, real.changed, neighbor.reason, neighbor.kind, neighbor.held,
    ], [reason, "read-back-refusal", HELD_NO_OP, HELD_UNWITNESSED, NO_OP_CHANGED, undefined, undefined, "differs"]);
  }
  const box = "- Alpha\n- Para\n- Charlie\n\n  <pre>\n  literal\n  </pre>";
  const stored = "* Alpha\n* Para\n* Charlie\n\n  <pre>\nliteral\n</pre>\n";
  const items: GfmItem[] = [["Alpha", null, 1, null], ["", null, 1, null], ["Charlie", null, 1, null]];
  const raw: Block[] = [["paragraph", "Para", "", 1, 0, 2], [HTML_PARAGRAPH, "<pre>\nliteral\n</pre>", "Charlie", 1, 0, 3]];
  const retried = (textarea: string, markdown: string) => {
    const at = (written: string) => {
      const checked = checkedHtmlBlocks(raw, readBlocks(textarea), readBlocks(written), written, items, [], readStored);
      return classOf({
        box: textarea, docBlocks: checked.blocks, docItems: items, editor: checked.markdown ?? written,
        editorBlocks: checked.stored ?? undefined, htmlReading: checked.reading,
      });
    };
    const first = at(markdown);
    const undo = FAILING.includes(first) ? restoreHtmlPrefixes(markdown, ["<pre>\nliteral\n</pre>"]) : undefined;
    const next = undo === undefined ? undefined : at(undo.markdown);
    const accepted = next !== undefined && !FAILING.includes(next);
    return [first, accepted ? next : first, accepted ? undo?.restored : 0];
  };
  want("Excuse prefix-loss retry: only the located prefix loss is undone before ordinary classification", [
    retried(box, stored),
    retried(box, stored.replace("Charlie", "Charly")),
    retried(box, stored.replace("literal", "other")),
    retried(box.replace("Para", "Pare"), stored),
  ], [["differs", "same", 1], ["differs", "differs", 0], ["differs", "differs", 0], ["differs", "differs", 0]]);
}

// The seeds, and after them the families from nested marker-words to the escape-scale family, are
// appended after every earlier case so no recorded case id moves, and an appended text that repeats
// an earlier text would count one shape twice.
export async function appendedGroupControls(root: string) {
  const { isReference, parse } = await fixtureHelpers(root);
  const set = planSet((text) => itemPlaces(text, parse(text), isReference));
  const groups = [
    { holds: (id: string) => id.startsWith("seeds/"), name: "seeds" },
    { holds: (id: string) => id.includes("/nested-marker-words/"), name: "nested marker words" },
    { holds: (id: string) => id.includes("/footnote-list/"), name: "footnote lists" },
    ...["list-respell", "tab-box", "closed-html", "box-below-sweep", "tab-box-below", "moved-tab-boxes", "definition-task-below", "link-break-run", "mark-split", "mark-family", "tab-audit", "link-crossing", "escape-scale"].map((group) => ({ holds: (id: string) => id.includes(`/${group}/`), name: group })),
  ];
  const appended = groups.map(({ holds }) => set.plans.filter(({ spec }) => holds(spec.id)));
  const all = appended.flat();
  const earlier = set.plans.slice(0, set.plans.length - all.length);
  const idsOf = (plans: typeof set.plans) => plans.flatMap(({ cases }) => cases.map(({ id }) => id)).sort((a, b) => a - b);
  const lastEarlier = earlier.reduce((last, { cases }) => cases.reduce((max, { id }) => Math.max(max, id), last), -1);
  const ids = appended.flatMap(idsOf);
  const texts = new Set(all.map(({ spec }) => spec.text));
  const lacking = all.flatMap(({ cases, items, spec }) => {
    const families = new Set(cases.map(({ key, scope }) => `${key} ${scope}`));
    const wanted = ["Enter caret", "Tab caret", "Shift-Tab caret", ...(items.filter((item) => item.places.size > 0).length > 1 ? ["Tab selection", "Shift-Tab selection"] : [])];
    return wanted.filter((family) => !families.has(family)).map((family) => `${spec.id} ${family}`);
  });
  want("seeds and the appended families after them (nested marker-words to the escape-scale family) append both phases after every earlier case, each text with every key family", [
    earlier.every(({ spec }) => !groups.some(({ holds }) => holds(spec.id))) && set.plans.slice(earlier.length).every((plan, index) => plan === all[index]),
    appended.every((plans) => plans.length > 0) && ids.every((id, index) => id === lastEarlier + 1 + index),
    texts.size === all.length,
    earlier.some(({ spec }) => texts.has(spec.text)),
    lacking,
  ], [true, true, true, false, []]);
  console.log(`planned set: ${set.plans.length} texts, ${set.total} cases; ${groups.map(({ name }, index) => `${name} ${appended[index].length} texts, ${idsOf(appended[index]).length} cases`).join("; ")}`);
}

if (import.meta.main) {
const root = process.argv[2];
if (root === undefined) throw new Error("usage: bun fixtures.ts <root>");
const { classOf, isReference, leaves, parse, read, readBlocks, readStored } = await fixtureHelpers(root);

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
for (const [left, right] of [
  ["`co  de`", "`co de`"],
  ["` code`", "`code`"],
  ["`code `", "`code`"],
  ["`co\tde`", "`co de`"],
  ["**`co  de`**", "**`co de`**"],
  ["`co\\`  de`", "`co\\` de`"],
] as const) {
  want("T1 inline code bytes differ in items, parents and later prose blocks", [
    sameItems([[left, null, 1, null]], [[right, null, 1, null]]),
    sameItems([["kid", left, 2, null]], [["kid", right, 2, null]]),
    sameBlocks([["paragraph", left, null, 0, 0, 0]], [["paragraph", right, null, 0, 0, 0]]),
    sameBlocks([["code", "kept", left, 1, 0, 1]], [["code", "kept", right, 1, 0, 1]]),
  ], [false, false, false, false]);
}
want("T1 prose whitespace still normalizes outside exact inline code", sameItems(
  [["  prose \t `co  de` \n tail ", null, 1, null]], [["prose `co  de` tail", null, 1, null]]
), true);
want("T1 escaped literal backticks do not open a code span", sameItems(
  [["\\`co  de\\`", null, 1, null]], [["\\`co de\\`", null, 1, null]]
), true);
// The same through `classify`, where an old squash read each of these as `same`.
for (const afterTyping of [false, true]) {
  want(
    `T1 an inline-code-only whitespace change in an item, a parent or a later paragraph differs ${afterTyping ? "after typing" : "after the key"}`,
    [
      ["- Alpha `co  de`\n- Bravo", "- Alpha `co de`\n- Bravo"],
      ["- Alpha `co  de`\n  - Bravo", "- Alpha `co de`\n  - Bravo"],
      ["- Alpha\n\n  Para `co  de`\n- Bravo", "- Alpha\n\n  Para `co de`\n- Bravo"],
      ["- Alpha\n\n  Para `x\ty`\n- Bravo", "- Alpha\n\n  Para `x y`\n- Bravo"],
    ].map(([box, editor]) => classOf({ afterTyping, box, editor })),
    ["differs", "differs", "differs", "differs"]
  );
}
want("T1 the same inline code bytes with prose spacing changed are same", classOf({ box: "- Alpha   `co  de`\n- Bravo", editor: "- Alpha `co  de`\n- Bravo" }), "same");
// A line ending inside inline code reads as one space, as CommonMark reads code (micromark gives
// `<code>js </code>` for both): the editor's writer keeps a span's line ending where the textarea
// writes the span on one line. Every other byte of the code still counts, a blank that a continued
// line keeps past the content column too, and inline HTML and a hard break keep their own.
want("T1 a line ending in inline code reads as one space in items, parents and later prose blocks", [
  ["`js\n`", "`js `"],
  ["`x\ny`", "`x y`"],
  ["`x\n y`", "`x  y`"],
  ["**`a\r\nb`**", "**`a b`**"],
].map(([left, right]) => [
  sameItems([[left, null, 1, null]], [[right, null, 1, null]]),
  sameItems([["kid", left, 2, null]], [["kid", right, 2, null]]),
  sameBlocks([["paragraph", left, null, 0, 0, 0]], [["paragraph", right, null, 0, 0, 0]]),
]), [[true, true, true], [true, true, true], [true, true, true], [true, true, true]]);
want("T1 a line ending in inline code against no space, two spaces, a lost blank, a tab or another character differs; inline HTML and a hard break keep theirs", [
  ["`js\n`", "`js`"],
  ["`js\n`", "`js  `"],
  ["`x\n y`", "`x y`"],
  ["`x\ny`", "`x\ty`"],
  ["`x\ny`", "`xzy`"],
  ["<b\ntitle=\"x\">", "<b title=\"x\">"],
  ["`a\\\nb`", "`a\nb`"],
].map(([left, right]) => sameItems([[left, null, 1, null]], [[right, null, 1, null]])), [false, false, false, false, false, false, false]);
for (const afterTyping of [false, true]) {
  want(
    `T1 a code span the editor writes over a line break and the textarea on one line is the same code ${afterTyping ? "after typing" : "after the key"}`,
    [
      ["- Alpha ```js ```\n- ```Bravo```\n- Charlie", "* Alpha `js\n  `\n* `Bravo`\n* Charlie\n"],
      ["- a ```x ```\n- ``` y``` z", "* a `x\n  `\n* ` y` z\n"],
      ["> - Alpha ```js ```\n> - ```Bravo```\n> - Charlie", "> * Alpha `js\n>   `\n> * `Bravo`\n> * Charlie\n"],
      ["- Alpha ``` js  ```\n- ``` Bravo ```\n- Charlie", "* Alpha `js\n  `\n* `Bravo`\n* Charlie\n"],
      ["- Alpha\n\n  Para ```js ```\n- Bravo", "* Alpha\n\n  Para `js\n  `\n* Bravo\n"],
    ].map(([box, editor]) => classOf({ afterTyping, box, editor })),
    ["same", "same", "same", "same", "same"]
  );
  want(
    `T1 a code span over a line break against a lost line ending, two spaces or a blank kept past the content column differs ${afterTyping ? "after typing" : "after the key"}`,
    [
      ["- Alpha ```js```\n- Bravo", "* Alpha `js\n  `\n* Bravo\n"],
      ["- Alpha ```js  ```\n- Bravo", "* Alpha `js\n  `\n* Bravo\n"],
      ["- Alpha\n- Bravo `js\n   Delta`\n- Charlie", "* Alpha\n* Bravo `js\n  Delta`\n* Charlie\n"],
    ].map(([box, editor]) => classOf({ afterTyping, box, editor })),
    ["differs", "differs", "differs"]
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
// Plan item 37, T2: the lost typed span is the only loss the editor document may show. Each
// control keeps that genuine loss and changes one other thing in the document.
const lostZed = (document?: string) => classOf({
  afterTyping: true,
  beforeTyping: { text: "- \n  - Bravo\n- Charlie `co  de`", caret: 2 },
  box: "- **Zed**\n  - Bravo\n- Charlie `co  de`",
  document,
  editor: "* * Bravo\n* Charlie `co  de`\n",
  typing: { words: "**Zed**", path: "insert-text", pathDiffers: false },
});
want("T2 the lost typed span alone is the editor's defect", lostZed(), "editor-defect");
want("T2 the lost span with another item's words changed in the document differs", lostZed("* * Bravo\n* Charly `co  de`\n"), "differs");
want("T2 the lost span with an unrelated mark in the document differs", lostZed("* * Bravo\n* *Charlie* `co  de`\n"), "differs");
want("T2 the lost span with another item's inline code changed in the document differs", lostZed("* * Bravo\n* Charlie `co de`\n"), "differs");
want("T2 the lost span with an item's depth changed in the document differs", lostZed("* * Bravo\n  * Charlie `co  de`\n"), "differs");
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
  [{ admitted: 1, carried: 0, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 0 }, "typed-after-blank-paragraph"]
);
want(
  "F1 a changed later HTML byte is not a shifted-block match",
  checkedHtmlBlocks(shiftedHtmlDocument, readBlocks(shiftedHtmlBox), readBlocks(shiftedHtmlStored.replace("literal", "other"))).reading,
  { admitted: 0, carried: 0, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 1, valueDiffers: 0 }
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
// Plan item 37, L1: a document block faces GFM's block of its holder and place, not its array
// slot. A later paragraph only the document holds, in another item, shifts every slot after it.
const htmlInCharlie: Block = ["html", "<div>\nx\n</div>", "Charlie", 1, 0, 3];
const htmlParagraphInCharlie: Block = [HTML_PARAGRAPH, "<div>\nx\n</div>", "Charlie", 1, 0, 3];
want(
  "L1 an earlier paragraph only the document holds does not shift its HTML block's match",
  checkedHtmlBlocks([["paragraph", "Para", "", 1, 0, 2], htmlParagraphInCharlie], [htmlInCharlie], [htmlInCharlie]).reading,
  { admitted: 1, carried: 0, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 0 }
);
want(
  "L1 two HTML paragraphs where GFM holds one HTML block at that holder and place are not admitted",
  checkedHtmlBlocks([htmlParagraphInCharlie, htmlParagraphInCharlie], [htmlInCharlie], [htmlInCharlie, htmlInCharlie]).reading,
  { admitted: 0, carried: 0, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 2 }
);
want(
  "L1 an HTML block of another holder is no match",
  checkedHtmlBlocks([htmlParagraphInCharlie], [["html", "<div>\nx\n</div>", "Delta", 1, 0, 3]], [htmlInCharlie]).reading,
  { admitted: 0, carried: 0, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 1 }
);
want(
  "L1 stored Markdown holding fewer HTML blocks at that holder and place than the document is no round trip",
  checkedHtmlBlocks([htmlParagraphInCharlie, htmlParagraphInCharlie], [htmlInCharlie, htmlInCharlie], [htmlInCharlie]).reading,
  { admitted: 0, carried: 0, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 2, valueDiffers: 0 }
);
want(
  "L1 a paragraph with words where GFM holds an HTML block of that holder and place is no HTML",
  checkedHtmlBlocks([["paragraph", "<b>x</b> y", "Charlie", 1, 0, 3]], [htmlInCharlie], [htmlInCharlie]).reading,
  { admitted: 0, carried: 0, leadingBreaks: 0, notHtmlOnly: 1, roundTripDiffers: 0, valueDiffers: 0 }
);
// L2: item 33's opening-indent allowance holds wherever the box and the editor document are
// compared, the stored blocks included once the round trip held, so the editor's value without
// its opening blanks is no editor defect; a later changed byte still fails.
const indentedHtml = "  <div>\nliteral\n</div>";
const allowance = (stored: string) => {
  const checked = checkedHtmlBlocks([[HTML_PARAGRAPH, "<div>\nliteral\n</div>", null, 0, 0, 0]], readBlocks(indentedHtml), readBlocks(stored));
  return classOf({ box: indentedHtml, docBlocks: checked.blocks, editor: stored, editorBlocks: checked.stored ?? undefined, htmlReading: checked.reading });
};
want("L2 an editor document without the box's opening HTML blanks is same", allowance("<div>\nliteral\n</div>\n"), "same");
want("L2 the same with a later HTML byte changed in the stored Markdown differs", allowance("<div>\nliteral \n</div>\n"), "differs");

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
want("1 typed-after-blank-paragraph: after Tab too (spec v94)", classOf({ afterTyping: true, box: joined, editor: split, key: "Tab" }), "typed-after-blank-paragraph");
// Spec v94: where that later content is a list that starts at a number other than 1, or indented
// code, neither of which can interrupt a paragraph, the typed words' paragraph takes in its lines
// (`empty-first-block`: Tab 277655, 277280, Shift-Tab 279397). A `1.` line taken in, which only
// its indent kept from interrupting, the list at a column the key did not give it, and a lost or
// changed word still differ.
const fromTwo = { afterTyping: true, beforeKey: "- z\n-\n  2. kid", key: "Tab" } as const;
const fromTwoStored = "* z\n  * Zed\n\n    2. kid\n";
want("1 typed-after-blank-paragraph: a later list from 2 or indented code that the typed words took in, after Tab or Shift+Tab", [
  classOf({ ...fromTwo, box: "- z\n  - Zed\n    2. kid", editor: fromTwoStored }),
  classOf({ afterTyping: true, beforeKey: "- z\n-\n      code", box: "- z\n  - Zed\n        code", editor: "* z\n  * Zed\n    ```\n    code\n    ```\n", key: "Tab" }),
  classOf({ afterTyping: true, beforeKey: "1. z\n2.\n       code", box: "1. z\n   1. Zed\n          code", editor: "1. z\n   1. Zed\n      ```\n      code\n      ```\n", key: "Tab" }),
  classOf({ afterTyping: true, beforeKey: "- y\n  - z\n  -\n    2. kid", box: "- y\n  - z\n- Zed\n  2. kid", editor: "* y\n  * z\n* Zed\n\n  2. kid\n", key: "Shift-Tab" }),
  classOf({ ...fromTwo, box: "- z\n  - Zed\n        1. kid", editor: "* z\n  * Zed\n\n    1. kid\n" }),
  classOf({ ...fromTwo, box: "- z\n  - Zed\n   2. kid", editor: fromTwoStored }),
  classOf({ ...fromTwo, box: "- z\n  - Zed\n    2. kid", editor: fromTwoStored.replace("kid", "kit") }),
  classOf({ ...fromTwo, box: "- z\n  - Zed\n    2. kid", editor: "* z\n  * Zed\n" }),
], ["typed-after-blank-paragraph", "typed-after-blank-paragraph", "typed-after-blank-paragraph", "typed-after-blank-paragraph", "differs", "differs", "differs", "differs"]);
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
// (1) box-only excuses the box, not an unrelated later block. The box must hold the box of the
// empty task the editor's own document holds, as run.ts reads that document.
const boxed = "- [ ] \n- [x] Bravo\n\n  Para";
want("1 box-only with the same later block", classOf({ box: boxed, document: boxed, editor: "- \n- [x] Bravo\n\n  Para\n" }), "box-only");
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
// Plan v250: on a line of markers where CommonMark starts the outer item and reads the inner
// marker as a word of that item (`- -`, `1. -`), as in `f4-quoted` and `dash-chain`, each key and
// typed stage acts on the two readings, the item's words (`2. C` under `- -`) in the run. A lost
// word, a word the editor holds otherwise, an item after the run that moves, an editor that holds
// a word but no marker there, and one that holds the line as items (the f3 lifts) still differ.
const f4Quoted = "> - b\n>   1. -";
const dashChain = "- A\n  - -\n    2. C";
const dashTyped = { afterTyping: true, beforeKey: dashChain, beforeTyping: { caret: 6, text: "- A\n- - \n  2. C" }, scope: "mid-line", typing: typedKeys } as const;
const f3Dashes = "- Alpha\n  - - \n      - Bravo";
want(
  "2 plan v250: the inner marker a word of the item CommonMark finds on the line, f4-quoted and dash-chain",
  [
    classOf({ beforeKey: f4Quoted, box: "> - b\n> 1. - ", editor: "> * b\n>\n>   1.\n>   2. \\-\n", scope: "mid-line" }),
    classOf({ afterTyping: true, beforeKey: f4Quoted, beforeTyping: { caret: 11, text: "> - b\n> 1. - " }, box: "> - b\n> 1. Zed\n>\n>    - ", editor: "> * b\n>\n>   1.\n>   2. Zed-\n", scope: "mid-line", typing: typedKeys }),
    classOf({ beforeKey: f4Quoted, box: "> - b\n> 1. - ", editor: "> * b\n> * \\-\n", key: "Shift-Tab" }),
    classOf({ beforeKey: dashChain, box: "- A\n- \n  - -\n    2. C", editor: "* A\n* * \\- 2. C\n" }),
    classOf({ ...dashTyped, box: "- A\n- Zed\n\n  - \n  2. C", editor: "* A\n\n  *\n  * Zed- 2. C\n" }),
    classOf({ beforeKey: f4Quoted, box: "> - \n> 1. - ", editor: "> * b\n>\n>   1.\n>   2. \\-\n", scope: "mid-line" }),
    classOf({ ...dashTyped, box: "- A\n- Zed\n\n  - \n  2. ", editor: "* A\n\n  *\n  * Zed- 2. C\n" }),
    classOf({ ...dashTyped, box: "- A\n- Zed\n\n  - \n  2. C", editor: "* A\n\n  *\n  * Zed- 2. D\n" }),
    classOf({ beforeKey: `${dashChain}\n- D`, box: "- A\n- - \n  2. C\n  - D", editor: "* A\n* \\- 2. C\n* D\n", key: "Shift-Tab" }),
    classOf({ ...dashTyped, box: "- A\n- Zed\n\n  - \n  2. C", editor: "* A\n\n  *\n  * Zed x 2. C\n" }),
    classOf({ afterTyping: true, beforeKey: f3Dashes, beforeTyping: { caret: 10, text: "- Alpha\n- - \n    - Bravo" }, box: "- Alpha\n- Zed\n\n  - \n    - Bravo", editor: "* Alpha\n\n  *\n  * Zed\n    * * Bravo\n", scope: "mid-line", typing: typedKeys }),
  ],
  ["tab-empty-under-words", "tab-empty-under-words", "tab-empty-under-words", "tab-empty-under-words", "tab-empty-under-words", "differs", "differs", "differs", "differs", "differs", "differs"]
);
// Typed syntax and pasted line breaks in the item Shift+Tab lifted from `f4-quoted`'s line (338745):
// each typed word with its shape's syntax comes out of the run's words in both readings, a blank
// it took kept, so the editor's marker `-` after `**Zed**` stays a word of its own; a pasted break
// is a blank in the box and a hard break in the editor; after a pasted blank line the editor holds
// the marker in the item's later paragraph. Another word beside them, a changed pasted word, that
// paragraph outside the item, and a typed `-` that is the editor's only marker word (the seeded
// f3 text, 338279) still differ.
const f4Lifted = (box: string, editor: string, words: string, path: TypingPath = "keys") =>
  classOf({ afterTyping: true, beforeKey: f4Quoted, beforeTyping: { caret: 11, text: "> - b\n> 1. - " }, box, editor, key: "Shift-Tab", typing: { path, pathDiffers: false, words } });
want("2 typed syntax and pasted breaks in the lifted outer item of `> 1. -`", [
  f4Lifted("> - b\n> 1. **Zed**\n>\n>    - ", "> * b\n> * **Zed**-\n", "**Zed**"),
  f4Lifted("> - b\n> 1. - Zed\n>\n>    - ", "> * b\n> * \\- Zed-\n", "- Zed"),
  f4Lifted("> - b\n> 1. 1. Zed\n>\n>    - ", "> * b\n> * Zed-\n", "1. Zed", "paste"),
  f4Lifted("> - b\n> 1. Zed\n>    More\n>\n>    - ", "> * b\n> * Zed\\\n>   More-\n", "Zed\nMore", "paste"),
  f4Lifted("> - b\n> 1. Zed\n>\n>    More\n>\n>    - ", "> * b\n> * Zed\n>\n>   More-\n", "Zed\n\nMore", "paste"),
  f4Lifted("> - b\n> 1. **Zed**\n>\n>    - ", "> * b\n> * **Zed** x-\n", "**Zed**"),
  f4Lifted("> - b\n> 1. Zed\n>    More\n>\n>    - ", "> * b\n> * Zed\\\n>   Mare-\n", "Zed\nMore", "paste"),
  f4Lifted("> - b\n> 1. Zed\n>\n>    More\n>\n>    - ", "> * b\n> * Zed\n>\n> More-\n", "Zed\n\nMore", "paste"),
  classOf({ afterTyping: true, beforeKey: f3Dashes, beforeTyping: { caret: 10, text: "- Alpha\n- - \n    - Bravo" }, box: "- Alpha\n- - Zed\n\n  - \n    - Bravo", editor: "* Alpha\n\n  *\n  * \\- Zed\n    * * Bravo\n", scope: "mid-line", typing: { ...typedKeys, words: "- Zed" } }),
], ["tab-empty-under-words", "tab-empty-under-words", "tab-empty-under-words", "tab-empty-under-words", "tab-empty-under-words", "differs", "differs", "differs", "differs"]);
// `dash-chain` and `f6-code` after Shift+Tab: typed words join `2. C` to the box's lifted item as
// they join `- 2. C` in the editor, `2.` a word in both (336817); the editor's paragraph after a
// pasted blank line holds the line item's words (336814); what the box's lifted empty item holds
// stands below it as the editor's lifted `-` item's stands below that one (338865), also once
// typed words take in the code, as difference (3) lets them. A marker word the text did not hold
// (`3.`), a word that is neither typed nor the run's, an item that moves off the run, and changed
// code still differ.
const f6Code = "- A\n  - -\n\n        code\n    - C";
const f6Lifted = "* A\n* \\-\n\n  ```\n  code\n  ```\n\n  * C\n";
const dashLineEnd = { afterTyping: true, beforeKey: dashChain, beforeTyping: { caret: 12, text: "- A\n  -\n  - \n    2. C" }, key: "Shift-Tab", typing: typedKeys } as const;
const dashPasted = { afterTyping: true, beforeKey: dashChain, beforeTyping: { caret: 6, text: "- A\n- - \n  2. C" }, key: "Shift-Tab", typing: { path: "paste", pathDiffers: false, words: "Zed\n\nMore" } } as const;
const f6Typed = { afterTyping: true, beforeKey: f6Code, beforeTyping: { caret: 12, text: "- A\n  -\n  - \n        code\n    - C" }, key: "Shift-Tab", typing: typedKeys } as const;
want("2 Shift+Tab on `- -` at its end and at its start: words joined in both readings, and what each lifted item holds", [
  classOf({ ...dashLineEnd, box: "- A\n  -\n  - Zed\n    2. C", editor: "* A\n* -Zed 2. C\n" }),
  classOf({ ...dashPasted, box: "- A\n- Zed\n\n  More\n\n  - \n  2. C", editor: "* A\n* Zed\n\n  More- 2. C\n" }),
  classOf({ beforeKey: f6Code, box: "- A\n  -\n  - \n        code\n    - C", editor: f6Lifted, key: "Shift-Tab" }),
  classOf({ ...f6Typed, box: "- A\n  -\n  - Zed\n        code\n    - C", editor: "* A\n* -Zed\n\n  ```\n  code\n  ```\n\n  * C\n" }),
  classOf({ ...dashLineEnd, box: "- A\n  -\n  - Zed\n    2. C", editor: "* A\n* -Zed 3. C\n" }),
  classOf({ ...dashPasted, box: "- A\n- Zed\n\n  More\n\n  - \n  2. C", editor: "* A\n* Zed\n\n  More x- 2. C\n" }),
  classOf({ beforeKey: f6Code, box: "- A\n  -\n  - \n        code\n    - C", editor: "* A\n* \\-\n\n  ```\n  code\n  ```\n* C\n", key: "Shift-Tab" }),
  classOf({ ...f6Typed, box: "- A\n  -\n  - Zed\n        code\n    - C", editor: "* A\n* -Zed\n\n  ```\n  cade\n  ```\n\n  * C\n" }),
], ["tab-empty-under-words", "tab-empty-under-words", "tab-empty-under-words", "tab-empty-under-words", "differs", "differs", "differs", "differs"]);
// A `1.` line under `- A` and `2. C` after it, which Markdown reads as words of A (`bul-num`,
// Shift+Tab 337123 at `cont-1-start`): A's paragraph as GFM read the text the key met gives the run its
// words, `C` included, and its markers held as words. A marker word the text did not hold and a
// changed word still differ.
const bulNum = { beforeKey: "- A\n  1. \n  2. C", box: "- A\n1. \n   1. C", key: "Shift-Tab" } as const;
want("2 a later item that Markdown reads as words of the item above", [
  classOf({ ...bulNum, editor: "* A 1. 2. C\n" }),
  classOf({ ...bulNum, editor: "* A 1. 2. 3. C\n" }),
  classOf({ ...bulNum, editor: "* A 1. 2. D\n" }),
], ["tab-empty-under-words", "differs", "differs"]);
// A `-` line that the editor reads as a heading underline (B2-heading). The task's box at the
// heading's start is the box the box reads on Alpha (`task/own-marker-dash`, Shift+Tab 94015, Enter
// 75470 and Zed); the item that the key made after Charlie and typing filled stays outside the run
// (`readback-v78-padded-empty-sibling`, 96058, 96522); the key's own split of Charlie leaves
// `Cha` and `rlie` in both (96064). Another box state, Zed's item moved, a split that lost a letter
// in the box and a piece the editor lost still differ.
const ownTask = "- [ ] Alpha\n  -\n- [x] Charlie";
const paddedSibling = "- Alpha\n  -    \n  - Charlie";
const afterCharlie = { afterTyping: true, beforeKey: paddedSibling, beforeTyping: { caret: 33, text: "- Alpha\n\n  -    \n  - Charlie\n  - " }, typing: typedKeys } as const;
const charlieSplit = { beforeKey: paddedSibling, scope: "mid-line" } as const;
want("2 a heading underline under a task's words, and a new item or a split after the run", [
  classOf({ beforeKey: ownTask, box: "- [ ] Alpha\n- \n- [x] Charlie", editor: "* ## \\[ ] Alpha\n* [x] Charlie\n", key: "Shift-Tab" }),
  classOf({ afterTyping: true, beforeKey: ownTask, beforeTyping: { caret: 18, text: "- [ ] Alpha\n- [ ] \n  -\n- [x] Charlie" }, box: "- [ ] Alpha\n- [ ] Zed\n  -\n- [x] Charlie", editor: "*\n* Zed\n  ## \\[ ] Alpha\n* [x] Charlie\n", typing: typedKeys }),
  classOf({ ...afterCharlie, box: "- Alpha\n\n  -    \n  - Charlie\n  - Zed", editor: "* ## Alpha\n  * Charlie\n  * Zed\n" }),
  classOf({
    afterTyping: true,
    beforeKey: "1. Alpha\n   1.   \n   1. Charlie",
    beforeTyping: { caret: 39, text: "1. Alpha\n\n   1.   \n   1. Charlie\n   2. " },
    box: "1. Alpha\n\n   1.   \n   1. Charlie\n   2. Zed",
    editor: "1. Alpha 1.\n   1. Charlie\n   2. Zed\n",
    typing: typedKeys,
  }),
  classOf({ ...charlieSplit, box: "- Alpha\n\n  -    \n  - Cha\n  - rlie", editor: "* ## Alpha\n  * Cha\n  * rlie\n" }),
  classOf({ beforeKey: ownTask, box: "- [ ] Alpha\n- \n- [x] Charlie", editor: "* ## \\[x] Alpha\n* [x] Charlie\n", key: "Shift-Tab" }),
  classOf({ ...afterCharlie, box: "- Alpha\n\n  -    \n  - Charlie\n  - Zed", editor: "* ## Alpha\n  * Charlie\n* Zed\n" }),
  classOf({ ...charlieSplit, box: "- Alpha\n\n  -    \n  - Cha\n  - lie", editor: "* ## Alpha\n  * Cha\n  * rlie\n" }),
  classOf({ ...charlieSplit, box: "- Alpha\n\n  -    \n  - Cha\n  - rlie", editor: "* ## Alpha\n  * Cha\n" }),
], ["tab-empty-under-words", "tab-empty-under-words", "tab-empty-under-words", "tab-empty-under-words", "tab-empty-under-words", "differs", "differs", "differs", "differs"]);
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
    // Spec v84: (4) is a tab that no key moved, so the text before the key holds the same line.
    beforeKey: text,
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
  const movedFrom = text.split("\n").map((line, index) => (index === 0 ? line : `${kind === "bullet" ? "  " : "   "}${line}`)).join("\n");
  want(`(4) ${kind} a tab the key moved is no (4) spelling (spec v84)`, classOf({ ...fixture, atKey: undefined, beforeKey: movedFrom }), "differs");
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
      beforeKey: text,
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
// These exact text/id boundary assertions describe the preserved group, before dimensions and the
// groups appended after them.
const appendedLast = (id: string) => id.startsWith("seeds/") || ["/nested-marker-words/", "/footnote-list/", "/list-respell/", "/tab-box/", "/closed-html/", "/box-below-sweep/", "/tab-box-below/", "/moved-tab-boxes/", "/definition-task-below/", "/link-break-run/", "/mark-split/", "/mark-family/", "/tab-audit/", "/link-crossing/", "/escape-scale/"].some((group) => id.includes(group));
const plans = allPlans.filter((plan) => !plan.spec.id.includes("/dimensions/") && !appendedLast(plan.spec.id));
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
// Plan v251: a link reference definition on an item's marker line is no paragraph, so R7 reads that
// line as no list item line and the newline key has no case on it (`ItemPlaces.newlineLine`); R2
// moves the item from a caret anywhere in it, so Tab and Shift+Tab keep its places and selections.
// The item after it, and an item after a definition outside the list, keep the newline key.
want(
  "5 a definition on the marker line: no newline key there, Tab and Shift+Tab kept; the next item and an item after a definition outside the list keep every key",
  ["bullet/dimensions/definition-quote/def-in-item-none", "bullet/dimensions/definition-quote/def-in-item-blank", "bullet/dimensions/definition-quote/def-top-none"].map((id) => {
    const plan = allPlans.find((each) => each.spec.id === id);
    assert.ok(plan !== undefined, `${id} generated`);
    return [
      plan.items.map((item) => [item.itemLine, item.newlineLine, item.places.size]),
      plan.items.map((_, item) => [...new Set(plan.specs.filter((each) => each.from.item === item).map((each) => each.key))]),
    ];
  }),
  [
    [[[true, false, 3], [true, true, 4]], [["Tab", "Shift-Tab"], ["Enter", "Tab", "Shift-Tab"]]],
    [[[true, false, 3], [true, true, 4]], [["Tab", "Shift-Tab"], ["Enter", "Tab", "Shift-Tab"]]],
    [[[true, true, 4]], [["Enter", "Tab", "Shift-Tab"]]],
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
// Difference (7) excuses only the typed words' side of the code span's edge: the code's own bytes
// stay exact, so two spaces the editor writes inside the code, where the box holds one line
// break, differ, though every mark off reads them alike.
want("7 Zed before the code with another space run inside the code differs", codeTyped("1. Alpha\n2. [Zed`co  de`](https://x.y)\n3. Charlie\n"), "differs");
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
// A continuation line's start is where the paragraph's words go on as Dispatch reads them
// (`lineWordsStart`): before a blank that a code span keeps past the content column (`<code>x  y`)
// and before `>` of a lazy line (`ab\n&gt; kid`), not past them; the editor's place there is right
// after the soft break, the same place. Further in, that blank and that `>` are characters of the
// words in the editor too, so the lazy line's middle stands inside kid in both boxes.
want(
  "7 a continuation line's start before a code span's kept blank or a lazy `>`, in the textarea and in the editor, and one character further in",
  ["- a ```x\n   y``` z", "- a ```x\n  \ty``` z", "> - a ```x\n>    y``` z", "-    ab\n    > kid"].map((text) => {
    const items = itemPlaces(text, parse(text), isReference);
    const start = offsetOf(items, { item: 0, name: "cont-1-start" });
    return [text.slice(start, start + 2), editorPlace(items[0], 0, start, false), editorPlace(items[0], 0, start + 1, false)];
  }),
  [[" y", 4, 5], ["\ty", 4, 5], [" y", 4, 5], ["> ", 3, 4]]
);
const lazyQuote = itemPlaces("-    ab\n    > kid", parse("-    ab\n    > kid"), isReference);
want(
  "7 the lazy line's middle: inside kid in the textarea and in the editor's words ab, soft break, > kid",
  [offsetOf(lazyQuote, { item: 0, name: "cont-1-middle" }), editorPlace(lazyQuote[0], 0, offsetOf(lazyQuote, { item: 0, name: "cont-1-middle" }), false)],
  [15, 6]
);
// The blanks that end a line of the paragraph are no words either (CommonMark strips them before
// the soft break), so they are part of that soft break: in `- A` / `  1. ` / `  2. C`, whose words
// are `A`, `1.`, `2. C` on three lines, the second line's end is right after `1.` and the third
// line's start right before `2.`, in the editor as in the textarea. The same text with no blank
// after `*` keeps its places.
want(
  "7 a line's stripped trailing blank is part of its soft break: the line's end and the next line's start in the editor, and with no trailing blank",
  ["- A\n  1. \n  2. C", "- A\n  *\n  2. C"].map((text) => {
    const items = itemPlaces(text, parse(text), isReference);
    return (["cont-1-end", "cont-2-start"] as const).map((name) => {
      const offset = offsetOf(items, { item: 0, name });
      return [text.slice(offset - 1, offset + 1), editorPlace(items[0], 0, offset, false)];
    });
  }),
  [[[" \n", 4], [" 2", 5]], [["*\n", 3], [" 2", 4]]]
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
want("9 one insertText of `**Zed**` keeps the document's new words and strong mark", strongDocument, ["1:Alpha", "1:Bravo", "1:**Zed**", "1:Charlie"]);
want("9 whole input cannot replace character input: Enter makes a new item", itemsOf(markdownOf("Zed\nMore", "keys")), ["1:Alpha", "1:Bravo", "1:Zed", "1:More", "1:Charlie"]);
want("9 character input cannot replace whole input: the line break stays in one item", itemsOf(markdownOf("Zed\nMore", "insert-text")), ["1:Alpha", "1:Bravo", "1:Zed More", "1:Charlie"]);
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
want("10 before the inner marker: every word shape", shapesAt(twoMarkerLine, twoMarkerLine.indexOf("- Bravo"), parse), [...WORD_SHAPES]);
want("10 at the start of the line of two markers: every word shape", shapesAt(twoMarkerLine, twoMarkerLine.indexOf("\n") + 1, parse), [...WORD_SHAPES]);
want("10 in the outer marker's padding of a quoted line of two markers: every word shape", shapesAt("> - Alpha\n> - - Bravo", 13, parse), [...WORD_SHAPES]);
want("10 at the end of an item's words: Zed alone", shapesAt(twoMarkerLine, "- Alpha".length, parse), ["Zed"]);
want("10 before the inner item's words: Zed alone", shapesAt(twoMarkerLine, twoMarkerLine.indexOf("Bravo"), parse), ["Zed"]);
want("10 a line of one marker: Zed alone", shapesAt("- Alpha\n- Bravo", 8, parse), ["Zed"]);
want("10 marker-like bytes in fenced code: Zed alone", shapesAt("```\n- - Bravo\n```", 4, parse), ["Zed"]);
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
// Plan v250: reviewer-item37 a3 is (9). Its text's own words are `Zed`, so the typed `Zed` is the
// one at the caret the words went in at (run.ts's `typedAt`), not the first in the text; a lost
// later item outside the typed words still differs.
const ownZedBox = "- Zed\n\n- - Zed\n\n  2. \n     kid";
const ownZedEditor = "* Zed\n* \\- Zed\n\n  2. kid\n";
want("10 (9) where the text's own words hold Zed, the typed Zed at its caret", [
  classOf({ afterTyping: true, box: ownZedBox, editor: ownZedEditor, typing: typedAs("- Zed", "keys"), typedAt: ownZedBox.indexOf("Zed", 8) }),
  classOf({ afterTyping: true, box: ownZedBox, editor: ownZedEditor, typing: typedAs("- Zed", "keys"), typedAt: ownZedBox.indexOf("Zed") }),
  classOf({ afterTyping: true, box: ownZedBox.replace("kid", "kit"), editor: ownZedEditor, typing: typedAs("- Zed", "keys"), typedAt: ownZedBox.indexOf("Zed", 8) }),
], ["typed-syntax", "differs", "differs"]);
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
  classOf({ box: markBox, document: markDocument, editor: markLost, keyCaret: splitCaret, keyItem: 1 }),
  "editor-defect"
);
want(
  "10 the same with no split at a blank inside the mark: differs",
  classOf({ box: markBox, document: markDocument, editor: markLost }),
  "differs"
);
want(
  "10 the same with other words than the document's: differs",
  classOf({ box: markBox.replace("text", "test"), document: markDocument, editor: markLost, keyCaret: splitCaret, keyItem: 1 }),
  "differs"
);
// Plan item 37, T3: the lost split mark is only the one on the item the split made. Each
// control keeps that genuine loss and changes the place of the trim or another item.
want(
  "T3 the trimmed blank on another item than the split's differs",
  classOf({ box: markBox, document: markDocument, editor: markLost, keyCaret: splitCaret, keyItem: 0 }),
  "differs"
);
want(
  "T3 the same loss with no split item located differs",
  classOf({ box: markBox, document: markDocument, editor: markLost, keyCaret: splitCaret }),
  "differs"
);
for (const [name, box, document] of [
  ["an unrelated mark on another item", `${markBox}\n- Third`, `${markDocument}\n- *Third*`],
  ["another item's words", `${markBox}\n- Third`, `${markDocument}\n- Thirds`],
  ["another item's inline code", `${markBox}\n- \`co  de\``, `${markDocument}\n- \`co de\``],
] as const) {
  want(
    `T3 the lost split mark with ${name} changed in the document differs`,
    classOf({ box, document, editor: `${markLost}- Third\n`, keyCaret: splitCaret, keyItem: 1 }),
    "differs"
  );
}
want(
  "T3 the lost split mark with every other item the document's is the editor's defect",
  classOf({ box: `${markBox}\n- \`co  de\``, document: `${markDocument}\n- \`co  de\``, editor: `${markLost}- \`co  de\`\n`, keyCaret: splitCaret, keyItem: 1 }),
  "editor-defect"
);
// Plan v126, L3: Enter at the end of `Alpha` leaves the editor's new item an empty first
// paragraph before `Para`, which Markdown cannot write; the textarea holds `Para` as that item's
// first words. That is difference (3)'s state, read as the document only where the paragraph is
// the same byte for byte and everything else is the document's exactly; the stored Markdown,
// which writes the empty `2.` alone before `Para` and so loses Bravo and Charlie as items, is the
// writer's defect. The document is case 190599's kept state after the key.
const l3Box = "1. Alpha\n\n2. \n   Para\n2. Bravo\n3. Charlie\n\n       literal";
const l3Stored = "1. Alpha\n2.\n\n   Para\n3. Bravo\n4. Charlie\n\n   ```\n   literal\n   ```\n";
const l3Items: GfmItem[] = [["Alpha", null, 1, null], ["", null, 1, null], ["Bravo", null, 1, null], ["Charlie", null, 1, null]];
const l3Blocks: Block[] = [["paragraph", "Para", "", 1, 0, 2], ["code", "literal", "Charlie", 1, 0, 4]];
const l3State = (docItems: GfmItem[], docBlocks: Block[]) =>
  classOf({ box: l3Box, docBlocks, docItems, editor: l3Stored, keyItem: 1 });
want("L3 plan v126: the key's empty first paragraph before Para, with the stored marker alone, is the writer's defect", [
  l3State(l3Items, l3Blocks),
  blankParagraphCarried(
    { afterTyping: false, key: "Enter", keyItem: 1, parse, textareaBlocks: readBlocks(l3Box), textareaItems: read(l3Box), textareaText: l3Box },
    { blocks: l3Blocks, items: l3Items }, l3Stored
  ),
], ["editor-defect", true]);
want("L3 plan v126 controls: other words in that paragraph, another owner, another depth, another quote depth or a changed later block differ", [
  l3State(l3Items, [["paragraph", "Para more", "", 1, 0, 2], l3Blocks[1]]),
  l3State(l3Items, [["paragraph", "Para", "Alpha", 1, 0, 1], l3Blocks[1]]),
  l3State([["Alpha", null, 1, null], ["", "Alpha", 2, null], ["Bravo", null, 1, null], ["Charlie", null, 1, null]], [["paragraph", "Para", "", 2, 0, 2], l3Blocks[1]]),
  l3State(l3Items, [["paragraph", "Para", "", 1, 1, 2], l3Blocks[1]]),
  l3State(l3Items, [l3Blocks[0], ["code", "literal changed", "Charlie", 1, 0, 4]]),
], ["differs", "differs", "differs", "differs", "differs"]);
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
want(
  "10 the same lost Zed with Bravo also lost in the editor: differs",
  overTyped(emptyOver, "- Zero\n- Zed\n\n  more\n- Bravo", "- Zero\n- \n\nmore\n"),
  "differs"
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
  const plan = allPlans.find((each) => each.spec.id === id);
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
    const placeOf = (place: CaseSpec["from"], end = false) =>
      editorPlaceOf(plan.spec.text, plan.items, own, place, spec.key, spec.scope, true, end);
    const from = placeOf(spec.from);
    editor.select(view, from, spec.to === undefined ? from : placeOf(spec.to, true));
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
// The outer item of `- -` or `1. -` under an item's words is one of difference (2)'s empty items,
// which CommonMark reads with the inner marker as its word. A Shift+Tab selection from the
// first-level item to that line's start touches it in the box's reading, where its words are empty
// at its marker, and not in the editor's, where the selection ends before its word: R2's first level
// is then read from the box's reading, which lifts it, so the key is no held no-op, and the box's
// lift is compared under (2). An ordinary sub-item the selection takes no character of stays
// first-level, and Tab over the same selection stays first-item.
const dashChainLift = { from: { item: 0, name: "line-start" }, key: "Shift-Tab", scope: "selection", to: { item: 1, name: "line-start" } } as const;
want(
  "11 Shift+Tab from a first-level item into a line of two markers is no held no-op; an ordinary sub-item and Tab stay held",
  [
    await noOpAt("mixed/dimensions/raw-intent/dash-chain", dashChainLift),
    await noOpAt("mixed/dimensions/newline-intent/f4-tab", dashChainLift),
    await noOpAt("mixed/dimensions/newline-intent/f4-quoted", { ...dashChainLift, to: { item: 1, name: "in-marker" } }),
    await noOpIn(adHoc("- A\n  - x\n    2. C"), { ...dashChainLift, to: { item: 1, name: "in-marker" } }),
    await noOpAt("mixed/dimensions/raw-intent/dash-chain", { ...dashChainLift, key: "Tab" }),
  ],
  [undefined, undefined, undefined, "first-level", "first-item"]
);
want(
  "11 that Shift+Tab compared: the box's lift of the outer item is (2) against the editor's unchanged item; a lost word still differs",
  [
    classOf({ beforeKey: "- A\n  - -\n    2. C", box: "- A\n- - \n  2. C", editor: "* A\n  * \\- 2. C\n", key: "Shift-Tab", scope: "selection" }),
    classOf({ beforeKey: "- A\n  - -\n    2. C", box: "- A\n- - \n  2. ", editor: "* A\n  * \\- 2. C\n", key: "Shift-Tab", scope: "selection" }),
  ],
  ["tab-empty-under-words", "differs"]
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
    "- Alpha\n- Bravo\n\n  para",
    // The emptied quoted line keeps the quote's space, as table v35's O7 row `"> - One\n> - ‸"`
    // → `"> - One\n>\n> ‸"` writes it.
    "- Alpha\n>\n> ",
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
// Spec v84 rewrites plan v78 item 21's kept padding of a moved empty marker: the lifted empty
// sub-item's marker gets one space, a tab or a run of spaces replaced.
want(
  "11 plan v78 constructed plain moves: padded empty sub-items, whitespace-only code lines, a whitespace-only line outside code",
  v78Moves.map(([id, spec]) => plainMoveAt(planOf(id).spec.text, parse, planOf(id).items, spec)),
  [
    "- Alpha\n- \n    Para",
    "- Alpha\n- \n      code",
    "1. Alpha\n2. \n      Para",
    "- Alpha\n- \n  - Charlie",
    "1. Step\n2. sub\n\n   ```py\n   def f():\n       x = 1\n       \n       return x\n   ```",
    "- Zero\n\n  10. Alpha\n\n      1. Bravo\n\n         ```\n         x\n             \n         ```",
    "- Zero\n\n- Alpha\n\n  1. Bravo\n\n     ```\n     x\n         \n     ```",
    "- a\n  - b\n\n    ```\n    x\n        \n    ```",
    "1. Zero\n   1. a\n      - b\n    \n      para",
    "1. Zero\n2. a\n3. b\n    \n   para",
    "1. Alpha\n2. \n   1. Charlie",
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
  ["1. Alpha\n   - Bravo\n\n   <pre>\n   x\n       \n   </pre>", caretAt(1, "Shift-Tab"), "1. Alpha\n2. Bravo\n\n   <pre>\n   x\n       \n   </pre>"],
  ["1. Alpha\n   - Bravo\n\n   ```\n   x\n\t\n   ```", caretAt(1, "Shift-Tab"), "1. Alpha\n2. Bravo\n\n   ```\n   x\n\t\n   ```"],
  ["1. Alpha\n   - Bravo\n\n   ```\n   x\n   \t\n   ```", caretAt(1, "Shift-Tab"), "1. Alpha\n2. Bravo\n\n   ```\n   x\n   \t\n   ```"],
  [
    "> 1. Alpha\n> 2. Bravo\n>\n>    ```\n>    x\n> \t\t\n>    ```",
    caretAt(1, "Tab"),
    `> 1. Alpha\n>    1. Bravo\n>\n>${" ".repeat(7)}\`\`\`\n>${" ".repeat(7)}x\n>${" ".repeat(10)}\n>${" ".repeat(7)}\`\`\``,
  ],
  ["1. Alpha\n2. Bravo\n\n   ```\n   x\n\t\n   ```", caretAt(1, "Tab"), `1. Alpha\n   1. Bravo\n\n      \`\`\`\n      x\n${" ".repeat(7)}\n      \`\`\``],
  ["1. Alpha\n2. Bravo\n\n   ```\n   x\n   \t\n   ```", caretAt(1, "Tab"), "1. Alpha\n   1. Bravo\n\n      ```\n      x\n      \t\n      ```"],
  ["1. Alpha\n   - Bravo\n\n     ```\n     x\n\t\t\n     ```", caretAt(1, "Shift-Tab"), `1. Alpha\n2. Bravo\n\n   \`\`\`\n   x\n${" ".repeat(6)}\n   \`\`\``],
  ["1. Alpha\n   - Bravo\n\n     ```\n     x\n     \t\n     ```", caretAt(1, "Shift-Tab"), "1. Alpha\n2. Bravo\n\n   ```\n   x\n   \t\n   ```"],
  [
    "1. Alpha\n   - Bravo\n   - Charlie\n\n     ```\n     x\n\t\t\n     ```",
    caretAt(1, "Shift-Tab"),
    "1. Alpha\n2. Bravo\n   - Charlie\n\n     ```\n     x\n\t\t\n     ```",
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
// An adopted HTML block is preservation-checked: Shift+Tab on b lifts it with the parent list's
// next marker, `2. b`, whose content column, 3, is the one b had, so a's block keeps its opening
// tab and every byte where it stands, and the read-back passes.
const htmlAdopted = "1. a\n   - b\n\n   \t<pre>\n   x\n   </pre>";
want(
  "11 plan v86: an adopted HTML block's opening tab moves as its columns and the read-back passes",
  [plainMoveAt(htmlAdopted, parse, adHoc(htmlAdopted).items, caretAt(1, "Shift-Tab")), readBackRefusalAt(htmlAdopted, parse, adHoc(htmlAdopted).items, caretAt(1, "Shift-Tab"))],
  ["1. a\n2. b\n\n   \t<pre>\n   x\n   </pre>", undefined]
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
// Plan v125: difference (2)'s chain is decided by its line alone, as at aa58e87c. A lone marker
// under words stays the box's empty item, with its blank line, whatever block its item holds next.
want(
  "11 plan v125 a lone marker under words is a boxed empty chain by its line alone, whatever block follows",
  [
    "- z\n  -\n    ```\n    x\n    ```", "- z\n  -\n    > q", "- z\n  -\n        code", "- z\n  -\n    # h", "- z\n  -\n    2. kid", "- z\n  -\n- y",
  ].map((text) => [markerLinesUnderWords(text, parse).length, blankBeforeMarkerOnlyLines(text, parse)]),
  [
    [1, "- z\n\n  -\n    ```\n    x\n    ```"], [1, "- z\n\n  -\n    > q"], [1, "- z\n\n  -\n        code"],
    [1, "- z\n\n  -\n    # h"], [1, "- z\n\n  -\n    2. kid"], [1, "- z\n\n  -\n- y"],
  ]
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
const firstItem = (editorChanged: boolean) => ({ editorChanged, kept: true, kind: "first-item" as const, witness: undefined });
want(
  "11 a condition holds and the box kept its text and caret: held where the editor changed nothing, held-editor-moved where it moved an item",
  [
    judgedClass(classOf({ box: flatBox, editor: bravoNested, key: "Tab", noOp: firstItem(true) }), undefined, firstItem(true)),
    judgedClass(classOf({ box: flatBox, editor: `${flatBox}\n`, editorTaken: false, key: "Tab", noOp: firstItem(false) }), undefined, firstItem(false)),
  ],
  [HELD_EDITOR_MOVED, HELD_NO_OP]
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
  "11 v37: classify alone takes R2's first-item, first-level and read-back-refusal conditions before a refused move",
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
// Plan item 37's piece matrix holds the same shape in each layout and padding: a task's box alone
// on its marker line, a blank line, and a paragraph of that item (`keptBoxAt`). No other leaf is
// a later paragraph, so no other piece cell has the stage.
const keptPieces = ["newline-widens", "newline-narrows", "tab-sinks", "shift-lifts"].flatMap((layout) =>
  ["space", "spaces-3", "tab"].map((padding) => `mixed/dimensions/pieces/${layout}-task-${padding}-empty-paragraph`));
const textareaEnter = (text: string, from: number) => {
  const edit = helper.listNewlineEdit(text, from);
  return edit === undefined
    ? { caretAfterKey: from + 1, text: `${text.slice(0, from)}\n${text.slice(from)}` }
    : { caretAfterKey: edit.caret, text: text.slice(0, edit.start) + edit.text + text.slice(edit.end) };
};
const newItemCases = allPlans.flatMap((plan) =>
  plan.specs.flatMap((spec) => {
    if (spec.key !== "Enter") return [];
    const after = (() => { try { return textareaEnter(plan.spec.text, offsetOf(plan.items, spec.from)); } catch { return undefined; } })();
    const above = after === undefined ? undefined : newItemAbove(plan.spec.text, plan.items, spec, after, parse);
    return above === undefined || after === undefined ? [] : [{ above, after, plan, spec }];
  })
);
want(
  "4 the new-item stage stands only on Enter cases on the five kept-box families and the 12 kept-box piece cells",
  [...new Set(newItemCases.map((each) => each.plan.spec.id))],
  [...keptFamilies, ...keptPieces]
);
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
  [matrix.cells.length, matrix.cells.filter((cell) => !planById.has(cell.textId)).length, matrix.cells.filter((cell) => cell.reused).length,
    dimensionPlans.length - tabAfterPlans.length - item34Plans.length - dimensionPlans.filter((plan) => /\/(reviewer-item37|empty-first-block|pieces|reviewer-v10|reviewer-v12|reviewer-v14|spec-v84|reviewer-v15|reviewer-v17|spec-v92|same-line-quote|definition-quote|h-chain|raw-intent|newline-intent|thematic-marker)\//.test(plan.spec.id)).length],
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
  // GFM leaves the blanks after a task's box past its one separator in the item's words (`- [ ]  b`
  // reads ` b`), which the comparison reads as prose blanks.
  item34Plans.filter((plan) => plan.spec.id.includes("/new-item-marker/")).filter((plan) =>
    proseWords(read(plan.spec.text)[0]?.[0] ?? "") !== "b" || readBlocks(plan.spec.text).length !== 1).map((plan) => plan.spec.id),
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
// structure up to the empty marker; the moved empty marker itself gets one space (spec v84), a bare
// marker and a tab alike.
const enterLiftText = "> - a\n>   - b\n>\t-";
const enterLiftTab = "> - a\n>   - b\n>   -\t";
want(
  "M Enter's empty-item lift uses the same quote and marker boundary rule",
  [
    plainMoveAt(enterLiftText, parse, adHoc(enterLiftText).items, { from: { item: 2, name: "line-end" }, key: "Enter", scope: "caret" }),
    plainMoveAt(enterLiftTab, parse, adHoc(enterLiftTab).items, { from: { item: 2, name: "line-end" }, key: "Enter", scope: "caret" }),
  ],
  ["> - a\n>   - b\n> - ", "> - a\n>   - b\n> - "]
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
// The seed group and the groups appended after it come after every other case
// (`appendedGroupControls`), so the dimension group ends right before them.
const appendedCount = allPlans.filter(({ spec }) => appendedLast(spec.id)).reduce((count, plan) => count + plan.specs.length, 0);
want(
  "M the dimension group's ids follow every earlier id, each once, with every key family per text",
  [
    Math.min(...dimensionSpecs.map((each) => each.id)),
    Math.max(...dimensionSpecs.map((each) => each.id)),
    new Set(dimensionSpecs.map((each) => each.id)).size,
    total - appendedCount,
    // As `coverage` requires: selections where at least two items have places.
    dimensionPlans.filter((plan) => ![
      "Enter caret", "Tab caret", "Shift-Tab caret",
      ...(plan.items.filter((item) => item.places.size > 0).length > 1 ? ["Tab selection", "Shift-Tab selection"] : []),
    ].every((family) => plan.specs.some((each) => `${each.key} ${each.scope}` === family))).map((plan) => plan.spec.id),
  ],
  [99134, total - appendedCount - 1, total - appendedCount - 99134, 99134 + dimensionSpecs.length, []]
);
console.log(`dimension group: ids 99134–${total - appendedCount - 1}, ${dimensionSpecs.length} cases over ${dimensionPlans.length} texts`);
const pieces = pieceMatrix();
const emptyFirst = emptyFirstMatrix();
want("P the piece-family matrix is closed, with no repeated cell", [
  new Set(pieces.cells.map(({ textId }) => textId)).size === pieces.cells.length,
  new Set(emptyFirst.cells.map(({ textId }) => textId)).size === emptyFirst.cells.length,
  pieceFamilyErrors(set.plans),
], [true, true, []]);
want("P a missing piece cell fails the family gate", pieceFamilyErrors(set.plans.filter(({ spec }) => spec.id !== pieces.cells[0].textId)), [
  `piece-family cell has 0 texts: ${pieces.cells[0].textId}`,
]);
const item37Plans = allPlans.filter(({ spec }) => spec.id.includes("/reviewer-item37/"));
want("P all 64 A3 parent/kind/padding inputs are kept, 63 appended and the exact existing witness", [
  item37Plans.filter(({ spec }) => /\/a3-/.test(spec.id)).length,
  allPlans.some(({ spec }) => spec.text === "-  Zed\n\n      2.\t\n         kid"),
  allPlans.some(({ spec }) => spec.text === "1.    Zed\n\n         -    \n           kid"),
], [63, true, true]);
const model37 = [
  ["A1-2", "- z\n  - a\n    -\t-\tb", "Shift-Tab", 1, "line-end", "- z\n- a\n  -   -   b"],
  ["A1-3", "- z\n- a\n  > -\t> q", "Tab", 1, "line-end", "- z\n  - a\n    > -   > q"],
  ["A1-4", "- z\n- a\n  - >\t-\tb", "Tab", 1, "line-end", "- z\n  - a\n    - >   -   b"],
  ["A1-5", "- z\n- a\n    >\t> q", "Tab", 1, "line-end", "- z\n  - a\n      >   > q"],
  ["A1-6", "- z\n-\n  1.\t-\tkid", "Tab", 1, "line-end", "- z\n  - 1.    -   kid"],
  ["A2-tab", "- z\n- a\n  > p\n        >\tq", "Tab", 1, "line-end", "- z\n  - a\n    > p\n          >\tq"],
  ["A2-stab", "- z\n  - a\n    > p\n          >\tq", "Shift-Tab", 1, "line-end", "- z\n- a\n  > p\n        >\tq"],
  ["Q-nested", "- z\n- a\n   > > p\n   >\tq", "Tab", 1, "line-end", "- z\n  - a\n     > > p\n     >    q"],
  ["J-words", "- z\n-\n  more", "Tab", 1, "line-end", "- z\n  - more"],
  ["J-list", "- z\n-\n  - kid", "Tab", 1, "line-end", "- z\n  - - kid"],
] as const;
for (const [name, text, key, item, place, expected] of model37) {
  const spec: KeySpec = { key, scope: "caret", from: { item, name: place } };
  const items = adHoc(text).items;
  want(`P ${name} has its approved plain move and no refusal`, [
    allPlans.some(({ spec }) => spec.text === text),
    plainMoveAt(text, parse, items, spec), readBackRefusalAt(text, parse, items, spec),
  ], [true, expected, undefined]);
}
// The set's caret case for `key` at a reviewer row's exact caret offset, whichever place name it
// is pressed under; undefined where the set has none.
const tabCaretAt = (text: string, caret: number, key: KeySpec["key"] = "Tab") => {
  const plan = allPlans.find((each) => each.spec.text === text);
  const spec = plan?.specs.find((each) => each.key === key && each.scope === "caret" && offsetOf(plan.items, each.from) === caret);
  return plan === undefined || spec === undefined ? undefined : { plan, spec };
};
// Plan v127, reviewer v9: Shift+Tab adds no blank line either. The plain move is written, a line
// of two markers split with its outer marker left alone there, and the read-back decides: four
// shapes move, and `- 2. x` under a's words refuses, since GFM then reads `2. x` as that item's
// words and its list item is lost.
// Plan v136: the empty sibling the lift puts under `a` at its own columns keeps its column, marker
// and words, so it is no moved line and keeps every byte, its bare marker included.
for (const [name, text, caret, plain, refusal] of [
  ["L-empty", "- z\n  - a\n  -", 9, "- z\n- a\n  -", undefined],
  ["L-empty-quote", "- z\n  - a\n  -\n    > q", 9, "- z\n- a\n  -\n    > q", undefined],
  ["L-two-2", "- z\n  - a\n  - 2. x", 9, "- z\n- a\n  - 2. x", "moved-item-not-preserved"],
  ["L-chain-lift", "- z\n  - - a\n  - b", 11, "- z\n  -\n  - a\n  - b", undefined],
  ["L-chain-lift-lazy", "- y\n  z\n  - - a", 15, "- y\n  z\n  -\n  - a", undefined],
] as const) {
  const found = tabCaretAt(text, caret, "Shift-Tab");
  want(`P ${name}: the set's Shift+Tab at offset ${caret} has its plain move and read-back`, found === undefined ? undefined : [
    plainMoveAt(text, parse, found.plan.items, found.spec),
    readBackRefusalAt(text, parse, found.plan.items, found.spec)?.reason,
  ], [plain, refusal]);
}
for (const [name, text, caret, expected] of [
  ["P-code", "-    ab\n\n    code", 6, "-    a\n-    b\n\n    code"],
  ["P-sibling", "-  ab\n  - kid", 4, "-  a\n-  b\n  - kid"],
  ["P-lazy-dash", "-    ab\n    - kid", 6, "-    a\n-    b\n    - kid"],
  ["P-lazy-quote", "-    ab\n    > kid", 6, "-    a\n-    b\n    > kid"],
  ["P-digit", "9.   ab\n\n    code", 6, "9.   a\n10.  b\n\n    code"],
  ["P-quoted", "> -    ab\n>\n>     code", 8, "> -    a\n> -    b\n>\n>     code"],
  ["P-tab", "-\t ab\n\n    code", 4, "-\t a\n-    b\n\n    code"],
] as const) {
  const plan = allPlans.find((each) => each.spec.text === text);
  const edit = helper.listNewlineEdit(text, caret);
  const actual = edit === undefined ? undefined : text.slice(0, edit.start) + edit.text + text.slice(edit.end);
  const afterCaret = expected.indexOf("b");
  const line = expected.lastIndexOf("\n", afterCaret - 1) + 1;
  const marker = /^((?:> )?(?:[-+*]|\d+[.)]))[ \t]+/;
  const oneSpace = expected.slice(0, line) + expected.slice(line).replace(marker, "$1 ");
  const tabCopy = expected.slice(0, line) + expected.slice(line).replace(marker, "$1\t ");
  want(`P v128 ${name}: exact Enter case, spaces at the split column, later lines unchanged; one space or a tab fails`, [
    plan?.specs.some((each) => each.key === "Enter" && offsetOf(plan.items, each.from) === caret),
    actual,
    splitColumnKept(text, caret, expected, afterCaret, parse),
    splitColumnKept(text, caret, oneSpace, oneSpace.indexOf("b"), parse),
    splitColumnKept(text, caret, tabCopy, tabCopy.indexOf("b"), parse),
  ], [true, expected, true, false, false]);
}
want("P v128 a lost split column fails even when items and blocks otherwise read alike", [
  classOf({ box: "- a\n- b", editor: "- a\n- b", splitColumn: false }),
  classOf({ box: "- a\n- b", editor: "- a\n- b", splitColumn: true }),
], ["differs", "same"]);
want("P v128 the end-of-words key of case 296348, whose new line holds the moved empty item `-\\t`, is no split", splitColumnKept(
  "- z\n- a\n\n  -\t\n    <pre>\n    code\n    </pre>", 7, "- z\n- a\n- -\t\n    <pre>\n    code\n    </pre>", 10, parse
), undefined);
// Plan v140: at the start of an item's words the key writes a new empty item above and the split
// item's own line keeps its bytes, a tab after its marker included, with the caret before its
// words; no padding was written there, so the line holds its column as kept (as the link's `[`
// row below). A line the key did rewrite is still held to the padding rule.
for (const [text, caret, after] of [
  ["9. a\n   -\t[ ] b\n\n        kid", 8, "9. a\n   - [ ] \n   -\t[ ] b\n\n        kid"],
  ["-   a\n    -\tb\n\n        kid", 10, "-   a\n\n    - \n    -\tb\n\n        kid"],
] as const) {
  const edit = helper.listNewlineEdit(text, caret);
  const actual = edit === undefined ? undefined : text.slice(0, edit.start) + edit.text + text.slice(edit.end);
  const rewritten = after.replace("-\t", "-  ");
  want(`P v140 the split item's kept line is no written padding: ${JSON.stringify(text)}`, [
    actual,
    splitColumnKept(text, caret, after, edit?.caret ?? -1, parse),
    typeof splitColumnKept(text, caret, rewritten, (edit?.caret ?? -1) + 1, parse),
  ], [after, true, "boolean"]);
}
// O3's numbered split item counts on (`1.<TAB>b` to `2.<TAB>b`, `9.<TAB>b` to `10.<TAB>b`) and
// keeps every other byte of its line, its tab included: only its number differs, so the line holds
// its column as kept. A number that does not count on by one is held to the padding rule, where
// the kept tab fails.
for (const [text, caret, after, skipped] of [
  ["9. a\n   1.\tb\n\n        kid", 8, "9. a\n\n   1. \n   2.\tb\n\n        kid", "9. a\n\n   1. \n   3.\tb\n\n        kid"],
  ["1.\tb\n\n\t    code", 0, "1. \n2.\tb\n\n\t    code", "1. \n3.\tb\n\n\t    code"],
  ["9.\tb\n\n\t    code", 3, "9. \n10.\tb\n\n\t    code", "9. \n11.\tb\n\n\t    code"],
] as const) {
  const edit = helper.listNewlineEdit(text, caret);
  const actual = edit === undefined ? undefined : text.slice(0, edit.start) + edit.text + text.slice(edit.end);
  want(`P v140 the numbered split item's line counted on is kept, its tab included: ${JSON.stringify(text)}`, [
    actual,
    splitColumnKept(text, caret, after, edit?.caret ?? -1, parse),
    splitColumnKept(text, caret, skipped, edit?.caret ?? -1, parse),
  ], [after, true, false]);
}
for (const [name, text, caret] of [
  ["I-code-blank", "- a ```x\n   y``` z", 11],
  ["I-code-blank-indent", "- a ```x\n   y``` z", 9],
  ["I-code-blank-tab", "- a ```x\n  \ty``` z", 11],
  ["I-code-blank-quote", "> - a ```x\n>    y``` z", 15],
] as const) {
  const plan = allPlans.find((each) => each.spec.text === text);
  const edit = helper.listNewlineEdit(text, caret);
  const after = edit === undefined ? text : text.slice(0, edit.start) + edit.text + text.slice(edit.end);
  const codeSpans: MdNode[] = [];
  const codeBlocks: MdNode[] = [];
  const visit = (node: MdNode) => {
    if (node.type === "inlineCode") codeSpans.push(node);
    if (node.type === "code") codeBlocks.push(node);
    for (const child of node.children ?? []) visit(child);
  };
  visit(parse(after));
  want(`P v128 ${name}: exact Enter caret, two inline code spans, no fenced block, a and z remain`, [
    plan?.specs.some((each) => each.key === "Enter" && offsetOf(plan.items, each.from) === caret),
    codeBlocks.length,
    codeSpans.length,
    leaves(after).map((own) => proseWords(own.filter((leaf) => !leaf.marks.includes("code")).map((leaf) => leaf.value).join(""))),
  ], [true, 0, 2, ["a", "z"]]);
}
for (const [name, text, key, caret, expected] of [
  ["Z-shift0", "- z\n  - a\n  -\tb", "Shift-Tab", 9, "- z\n- a\n  -\tb"],
  ["Z-shift0-quote", "> - z\n>   - a\n>   -\tb", "Shift-Tab", 13, "> - z\n> - a\n>   -\tb"],
] as const) {
  const found = tabCaretAt(text, caret, key);
  want(`P v128 ${name}: exact caret plain move keeps an unmoved sibling's tab`, found === undefined ? undefined : [
    plainMoveAt(text, parse, found.plan.items, found.spec),
    readBackRefusalAt(text, parse, found.plan.items, found.spec),
  ], [expected, undefined]);
}
// Spec v84 R2 (reviewer v10's Q row, rewritten by v84): on a moved line, a list marker that nothing
// follows gets one space, a tab replaced even where it spans one column, its HTML block or child
// moving with it, under Tab and Shift-Tab; an empty quote line's whitespace after `>` is written as
// spaces of its width before the key (a tab from column 3 to 4 is one space). An empty line the
// key leaves at its column keeps every byte, its tab included (plan v136).
for (const [name, text, key, caret, expected] of [
  ["Q-empty-quote-tab", "- old\n- move\n  >\t", "Tab", 12, "- old\n  - move\n    > "],
  ["v84 Shift-Tab HTML", "- z\n- a\n\n  -\t\n    <pre>\n    code\n    </pre>", "Shift-Tab", 9, "- z\n- a\n\n- \n  <pre>\n  code\n  </pre>"],
  ["v84 Tab HTML", "- z\n-\t\n  <pre>\n  code\n  </pre>", "Tab", 4, "- z\n  - \n    <pre>\n    code\n    </pre>"],
  ["v84 equal-column tab", "- a\n  -\t", "Shift-Tab", 4, "- a\n- "],
  ["v84 bullet child", "- a\n  -\t\n    - kid", "Shift-Tab", 4, "- a\n- \n  - kid"],
  ["v84 numbered child", "- a\n  1.\t\n     - kid", "Shift-Tab", 4, "- a\n- \n  - kid"],
  ["v84 empty quote line", "- old\n- move\n  > p\n  >\t\n  > q", "Tab", 6, "- old\n  - move\n    > p\n    > \n    > q"],
  ["v84 empty sibling at its own columns", "- z\n  - a\n  -\t", "Shift-Tab", 9, "- z\n- a\n  -\t"],
] as const) {
  const found = tabCaretAt(text, caret, key);
  want(`P ${name}: the set's caret key has spec v84's plain move and no refusal`, found === undefined ? undefined : [
    plainMoveAt(text, parse, found.plan.items, found.spec),
    readBackRefusalAt(text, parse, found.plan.items, found.spec),
  ], [expected, undefined]);
}
// Spec v86, reviewer v15's QF row (a regression row: aa58e87c and c8eace33 pass it): the empty-quote
// clause leaves code alone, so Tab on Item moves the quoted fence under Parent with the tab after
// `> ` kept as code; the code stays `before\n\t\nafter`, and the box's own Tab gives that text.
{
  const text = "- Parent\n- Item\n  > ```\n  > before\n  > \t\n  > after\n  > ```";
  const expected = "- Parent\n  - Item\n    > ```\n    > before\n    > \t\n    > after\n    > ```";
  const found = tabCaretAt(text, 15, "Tab");
  const edit = helper.listTabEdit(text, 15, false);
  want("P v86 QF-quoted-fence-tab: plain move, no refusal, the code byte for byte, and the box's Tab and caret", found === undefined ? undefined : [
    plainMoveAt(text, parse, found.plan.items, found.spec),
    readBackRefusalAt(text, parse, found.plan.items, found.spec),
    readBlocks(expected).filter(([kind]) => kind === "code").map(([, value]) => value),
    edit === undefined ? undefined : text.slice(0, edit.start) + edit.replacement + text.slice(edit.end),
    edit?.map(15),
  ], [expected, undefined, ["before\n\t\nafter"], expected, 17]);
}
// Spec v86, reviewer v17: Tab on an empty item whose marker a tab follows sinks it with its marker
// and one space, a numbered one counted from 1 (aa58e87c, 45a2a5f0 and c8eace33 fail both M rows);
// Tab on `a` above such an item moves `a` alone and leaves the empty item's bytes (U, which those
// heads pass). Each row checks the set's plan, the plain move, no refusal, the box's text and caret.
for (const [name, text, caret, expected, expectedCaret] of [
  ["M-empty-tab", "- z\n-\t", 6, "- z\n  - ", 8],
  ["M-empty-tab-numbered", "1. z\n2.\t", 8, "1. z\n   1. ", 11],
  ["U-empty-tab-kept", "- z\n- a\n-\t", 7, "- z\n  - a\n-\t", 9],
] as const) {
  const found = tabCaretAt(text, caret, "Tab");
  const edit = helper.listTabEdit(text, caret, false);
  want(`P v86 ${name}: plain move, no refusal, and the box's Tab and caret`, found === undefined ? undefined : [
    plainMoveAt(text, parse, found.plan.items, found.spec),
    readBackRefusalAt(text, parse, found.plan.items, found.spec),
    edit === undefined ? undefined : text.slice(0, edit.start) + edit.replacement + text.slice(edit.end),
    edit?.map(caret),
  ], [expected, undefined, expected, expectedCaret]);
}
// Plan v130 and v133 (specs v81 and v85, pending approval), reviewer v12 to v14: the newline key
// that leaves its new item's marker line without words, at the end of an item's words or at the
// end of a line inside them (a link's closing `](…)` on the next line is no words), changes nothing
// where that new item would take a later block that stood outside the split item, even past the
// split item's own child; the rest of the paragraph and the split item's blocks move into it, a
// lazy line at its column, and with no later block, or one that stays outside, the key moves. The
// 45a2a5f0 outputs are the old head's failing controls: each takes kid where the model refuses.
for (const [name, text, caret, plain, refusal] of [
  ["V-bullet", "-  a\n  - kid", 4, "-  a\n- \n  - kid", "outside-block-changed"],
  ["V-ord3", "1.  a\n   - kid", 5, "1.  a\n2. \n   - kid", "outside-block-changed"],
  ["V-ord3-sibling", "1.  a\n   2. kid", 5, "1.  a\n2. \n   2. kid", "outside-block-changed"],
  ["V-ord2-moves", "1.  a\n  - kid", 5, "1.  a\n2. \n  - kid", undefined],
  ["V-child-moves", "- a\n  - kid", 3, "- a\n- \n  - kid", undefined],
  ["V-no-later", "-  a", 4, "-  a\n- ", undefined],
  ["V-bullet-after-child", "-  a\n   - inner\n  - kid", 4, "-  a\n- \n  - inner\n  - kid", "outside-block-changed"],
  ["V-inside-child-moves", "-  a\n   - inner", 4, "-  a\n- \n  - inner", undefined],
  // Table v35 line 74 (O2): a split inside a link keeps the line break in its brackets.
  ["link-close", "-  [a\n  ](https://x.y)\n  - kid", 5, "-  [a](https://x.y)\n- [ ](https://x.y)\n  - kid", "outside-block-changed"],
  // Table v35 line 74: a caret after a hard break takes the break's later edge, and the link
  // closes after the break; nothing but its closing syntax follows, so the new item comes after.
  ["link-close-backslash", "-  [a\\\n  ](https://x.y)\n  - kid", 6, "-  [a\\\n  ](https://x.y)\n- \n  - kid", "outside-block-changed"],
  ["link-close-spaces", "-  [a  \n  ](https://x.y)\n  - kid", 7, "-  [a  \n  ](https://x.y)\n- \n  - kid", "outside-block-changed"],
  ["W-lazy-sibling", "-  a\n  b\n  - kid", 4, "-  a\n- \n  b\n  - kid", "outside-block-changed"],
  ["W-lazy-sibling-3", "-  a\n   b\n  - kid", 4, "-  a\n- \n  b\n  - kid", "outside-block-changed"],
  ["W-lazy-code", "-    a\n    b\n\n    code", 6, "-    a\n- \n  b\n\n    code", "outside-block-changed"],
  ["W-lazy-moves", "-    a\n    b", 6, "-    a\n- \n  b", undefined],
  ["W-one-space-child-moves", "- a\n  b\n  - kid", 3, "- a\n- \n  b\n  - kid", undefined],
] as const) {
  const plan = allPlans.find((each) => each.spec.text === text);
  const spec = plan?.specs.find((each) => each.key === "Enter" && each.scope === "caret" && offsetOf(plan.items, each.from) === caret);
  want(`P v133 ${name}: the set's Enter that leaves a new line without words has its plain move and read-back`, plan === undefined || spec === undefined ? undefined : [
    wordlessNewLine(text, parse, plan.items, spec),
    plainMoveAt(text, parse, plan.items, spec),
    readBackRefusalAt(text, parse, plan.items, spec)?.reason,
  ], [true, plain, refusal]);
}
want("P v130 a capture the box still takes fails (45a2a5f0's V-bullet); one it leaves alone is held", [
  classOf({ beforeKey: "-  a\n  - kid", box: "-  a\n- \n  - kid", editor: "-  a\n  - kid", noOp: { kept: false, kind: "read-back-refusal" } }),
  classOf({ box: "-  a\n  - kid", editor: "-  a\n  - kid", noOp: { kept: true, kind: "read-back-refusal" } }),
], ["no-op-changed", "held-no-op"]);
want("P v133 a caret with words after it on its line is no wordless new line", (() => {
  const plan = allPlans.find((each) => each.spec.text === "-  ab\n  - kid");
  const spec = plan?.specs.find((each) => each.key === "Enter" && offsetOf(plan.items, each.from) === 4);
  return plan === undefined || spec === undefined ? undefined : [wordlessNewLine(plan.spec.text, parse, plan.items, spec), readBackRefusalAt(plan.spec.text, parse, plan.items, spec)];
})(), [false, undefined]);
// The box's own Enter (the adapter) on reviewer v14's W rows and the link-close texts: the text
// stays where the model refuses, and is the reviewer's exact text where it moves.
for (const [name, text, caret, expected] of [
  ["link-close", "-  [a\n  ](https://x.y)\n  - kid", 5, "-  [a\n  ](https://x.y)\n  - kid"],
  ["link-close-backslash", "-  [a\\\n  ](https://x.y)\n  - kid", 6, "-  [a\\\n  ](https://x.y)\n  - kid"],
  ["link-close-spaces", "-  [a  \n  ](https://x.y)\n  - kid", 7, "-  [a  \n  ](https://x.y)\n  - kid"],
  ["W-lazy-sibling", "-  a\n  b\n  - kid", 4, "-  a\n  b\n  - kid"],
  ["W-lazy-sibling-3", "-  a\n   b\n  - kid", 4, "-  a\n   b\n  - kid"],
  ["W-lazy-code", "-    a\n    b\n\n    code", 6, "-    a\n    b\n\n    code"],
  ["W-lazy-moves", "-    a\n    b", 6, "-    a\n- \n  b"],
  ["W-one-space-child-moves", "- a\n  b\n  - kid", 3, "- a\n- \n  b\n  - kid"],
] as const) {
  const edit = helper.listNewlineEdit(text, caret);
  want(`P v133 ${name}: the box's newline key`, edit === undefined ? undefined : text.slice(0, edit.start) + edit.text + text.slice(edit.end), expected);
}
want("P A1-4's selection from its line start to its words' end has A1-4's plain move", [
  plainMoveAt("- z\n- a\n  - >\t-\tb", parse, adHoc("- z\n- a\n  - >\t-\tb").items, { from: { item: 1, name: "line-start" }, key: "Tab", scope: "selection", to: { item: 1, name: "line-end" } }),
  readBackRefusalAt("- z\n- a\n  - >\t-\tb", parse, adHoc("- z\n- a\n  - >\t-\tb").items, { from: { item: 1, name: "line-start" }, key: "Tab", scope: "selection", to: { item: 1, name: "line-end" } }),
], ["- z\n  - a\n    - >   -   b", undefined]);
want("P the task-box join needs no join in the plain move: its box opens the item", readBackRefusalAt(
  "- z\n- [ ]\n  more", parse, adHoc("- z\n- [ ]\n  more").items, { from: { item: 1, name: "line-end" }, key: "Tab", scope: "caret" }
), undefined);
// Plan v125, reviewer v7 and v8: no blank line goes in, and the plain move holds. On a line of two
// markers the outer item's own places (A1-1's caret 5, C-chain's caret 4) act on the outer item,
// which moves with the inner one; a bare empty item moves at its line's end. The chains whose
// last item holds a quote or a fence move too: the box reads the chain's line as empty items by
// that line alone, so every moved item reads at its new place. The plain move writes one space
// after each moved marker that nothing follows (spec v84), as the box does. The editor moves each,
// so no no-change holds.
for (const [name, text, caret, plain] of [
  ["A1-1", "- z\n-\t- b", 5, "- z\n  -   - b"],
  ["E-empty", "- z\n-", 5, "- z\n  - "],
  ["C-chain", "- z\n- -", 4, "- z\n  - - "],
  ["C-chain-quote", "- z\n- -\n    > q", 4, "- z\n  - - \n      > q"],
  ["C-chain-fence", "- z\n- -\n    ```\n    x\n    ```", 4, "- z\n  - - \n      ```\n      x\n      ```"],
] as const) {
  const found = tabCaretAt(text, caret);
  want(`P ${name}: the set's Tab at offset ${caret} moves item 1 by its plain move`, found === undefined ? undefined : [
    found.spec.from.item,
    plainMoveAt(text, parse, found.plan.items, found.spec),
    readBackRefusalAt(text, parse, found.plan.items, found.spec),
    await noOpIn(found.plan, found.spec),
  ], [1, plain, undefined, undefined]);
}
// Reviewer v8: at the end of a line of two markers the keys act on the inner item (R7), the first
// of its list, so Tab is `first-item`, and the plain move moves nothing.
for (const [name, text, caret] of [["C-chain-inner", "- z\n- -", 7], ["C-chain-quote-inner", "- z\n- -\n    > q", 7], ["A1-1-inner", "- z\n-\t- b", 9]] as const) {
  const found = tabCaretAt(text, caret);
  want(`P ${name}: the set's Tab at offset ${caret} acts on the inner item and is first-item`, found === undefined ? undefined : [
    found.spec.from.item,
    plainMoveAt(text, parse, found.plan.items, found.spec),
    await noOpIn(found.plan, found.spec),
  ], [2, text, "first-item"]);
}
// The eight B rows: an empty item whose first block cannot open its words moves under z's words
// as its plain move, with no blank line (at aa58e87c and 634779c1 the box adds one), its moved bare
// marker with one space (spec v84).
for (const [text, plain] of [
  ["- z\n-\n  ```\n  x\n  ```", "- z\n  - \n    ```\n    x\n    ```"],
  ["- z\n-\n  > q", "- z\n  - \n    > q"],
  ["- z\n-\n      code", "- z\n  - \n        code"],
  ["- z\n-\n  # h", "- z\n  - \n    # h"],
  ["- z\n-\n  <div>\n  x\n  </div>", "- z\n  - \n    <div>\n    x\n    </div>"],
  ["- z\n-\n  | a |\n  | - |\n  | b |", "- z\n  - \n    | a |\n    | - |\n    | b |"],
  ["- z\n-\n  ***", "- z\n  - \n    ***"],
  ["- z\n-\n  2. kid", "- z\n  - \n    2. kid"],
] as const) {
  const spec: KeySpec = { key: "Tab", scope: "caret", from: { item: 1, name: "line-end" } };
  const items = adHoc(text).items;
  want(`P the plain move of an empty first block holds with no added blank: ${JSON.stringify(text)}`, [
    allPlans.some(({ spec }) => spec.text === text),
    plainMoveAt(text, parse, items, spec),
    readBackRefusalAt(text, parse, items, spec),
  ], [true, plain, undefined]);
}
// Tester v122: the same first blocks after a blank line under z's words; every plain move holds.
for (const block of ["```\n  x\n  ```", "> q", "    code", "# h", "<div>\n  x\n  </div>", "| a |\n  | - |\n  | b |", "***", "2. kid", "more", "- kid"]) {
  const text = `- z\n\n-\n  ${block}`;
  const spec: KeySpec = { key: "Tab", scope: "caret", from: { item: 1, name: "line-end" } };
  want(`P after a blank line an empty first block's plain move holds: ${JSON.stringify(text)}`, [
    allPlans.some(({ spec }) => spec.text === text),
    readBackRefusalAt(text, parse, adHoc(text).items, spec),
  ], [true, undefined]);
}
want("L3 paragraph ownership is named without changing the comparison's class", [
  paragraphOwnership(
    { items: [["Para", null, 1, null]], blocks: [] },
    { items: [["", null, 1, null]], blocks: [["paragraph", "Para", "", 1, 0, 1]] }
  ),
  paragraphOwnership({ items: read("- Para"), blocks: [] }, { items: read("- Para"), blocks: [] }),
], [["Para"], []]);
// The item 37 families are read the same way, apart: a text whose editor document differs from
// GFM before any key fails the gate, so none may be generated; their carried count is printed.
const item37Family = (id: string) => /\/dimensions\/(reviewer-item37|empty-first-block|pieces|reviewer-v10|reviewer-v12|reviewer-v14|spec-v84|reviewer-v15|reviewer-v17|spec-v92|same-line-quote|definition-quote|h-chain|raw-intent)\//.test(id);
const dimensionBaselines: string[] = [];
const item37Baselines: string[] = [];
const linkSplitBaselines: string[] = [];
const carriedBaselines: string[] = [];
const baselineReading = { admitted: 0, carried: 0, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 0 };
const item37Reading = { ...baselineReading };
for (const plan of dimensionPlans) {
  await editor.open(withPlaceholders(plan.spec.text, plan.items), ({ view, handle }) => {
    const own = editorItems(view.state.doc);
    const stored = handle.getMarkdown();
    const checked = checkedHtmlBlocks(
      editorBlocks(view.state.doc), readBlocks(plan.spec.text), readBlocks(stored), stored,
      own.map((each) => each.item), own.flatMap((each, index) => (each.htmlOnly ? [index] : [])), readStored
    );
    const tally = item37Family(plan.spec.id) ? item37Reading : baselineReading;
    for (const key of Object.keys(tally) as (keyof typeof tally)[]) tally[key] += checked.reading[key];
    if (checked.reading.carried > 0 && !item37Family(plan.spec.id)) carriedBaselines.push(plan.spec.id);
    // As run.ts's baseline reads it: through the joined-link reading where only that reads alike.
    const linkSplit = linkSplitAlike(read(plan.spec.text), checked.items ?? []);
    if (linkSplit) linkSplitBaselines.push(plan.spec.id);
    const aligned =
      (linkSplit || sameItems(checked.items ?? [], read(plan.spec.text))) &&
      sameBlocks(checked.blocks, readBlocks(plan.spec.text)) &&
      plan.items.every((item, index) =>
        (checked.firstHtml.includes(index) ? 0 : own[index]?.paragraphSize) === (item.box !== undefined ? 0 : item.paragraphSize));
    if (!aligned) (item37Family(plan.spec.id) ? item37Baselines : dimensionBaselines).push(plan.spec.id);
  });
}
console.log(`dimension baselines through the checked HTML reading: ${JSON.stringify(baselineReading)}; baseline-differs ${JSON.stringify(dimensionBaselines)}`);
console.log(`item 37 family baselines through the checked HTML reading: ${JSON.stringify(item37Reading)}; baseline-differs ${JSON.stringify(item37Baselines)}`);
// Plan v101 item 33: the 14 bullet and numbered HTML blocks after an empty last item differ only by
// their first line's indentation. The tested base's writer, renderer 10, writes an emptied task's
// marker alone and its box alone on the next line (LINUX-3425's ejection), so exactly the seven task
// texts of that family are carried as that writer path (plan v246).
const ejectedTasks = Array.from({ length: 7 }, (_, index) => `task/dimensions/empty-last/html-${index + 1}`);
console.log(`dimension baselines carried as a writer ejection: ${JSON.stringify(carriedBaselines)}`);
want("M every dimension baseline reads as GFM's through the checked HTML reading, the seven task texts carried", [
  dimensionBaselines,
  [...carriedBaselines].sort(),
  baselineReading.carried,
], [[], ejectedTasks, 7]);
want("P every item 37 family baseline reads as GFM's through the checked HTML reading", item37Baselines, []);
want("P no baseline is admitted through plan v129's leading-blank-lines writer path", [baselineReading.leadingBreaks, item37Reading.leadingBreaks], [0, 0]);
// Plan v137 (architect 7151d363): the joined-link reading covers a hard break that ends a link's
// words, as run.ts's baseline reads it (`linkSplitAlike`). GFM's link `a` with its break, and the
// editor's linked `a` then an unmarked break, are one tree only where every word, break, mark and
// block is otherwise exact; each control changes one of them and must fail. The stored Markdown
// writes no such break: LINUX-3425 R4's final break (plan v138), editor-defect on that writer path
// (`terminalLinkBreakDropped`), never the same and never a named difference.
want("P v137 exactly the two link-close break texts read as GFM's only through the joined-link reading", linkSplitBaselines, [
  "bullet/dimensions/reviewer-v14/link-close-backslash",
  "bullet/dimensions/reviewer-v14/link-close-spaces",
]);
const linkEdgeTexts = linkSplitBaselines.map((id) => planOf(id).spec.text);
const linkEdgeStates: { docBlocks: Block[]; docItems: GfmItem[]; stored: string }[] = [];
for (const text of linkEdgeTexts)
  await editor.open(text, ({ view, handle }) => {
    linkEdgeStates.push({ docBlocks: editorBlocks(view.state.doc), docItems: editorItems(view.state.doc).map((each) => each.item), stored: handle.getMarkdown() });
  });
const linkEdgeWords = (first: string, second = "kid"): GfmItem[] => [[first, null, 1, null], [second, null, 1, null]];
want(
  "P v137 the editor holds each text's last link break unmarked after the link, and its writer drops it",
  linkEdgeStates,
  linkEdgeTexts.map(() => ({ docBlocks: [], docItems: linkEdgeWords(`[a](https://x.y)${HARD_BREAK}`), stored: "* [a](https://x.y)\n* kid\n" }))
);
const linkEdgeTree = (text: string, docItems: readonly GfmItem[], docBlocks: readonly Block[] = []) =>
  (sameItems(read(text), docItems) || linkSplitAlike(read(text), docItems)) && sameBlocks(readBlocks(text), docBlocks);
for (const [index, text] of linkEdgeTexts.entries()) {
  const { docBlocks, docItems, stored } = linkEdgeStates[index];
  want(`P v137 ${JSON.stringify(text)}: one tree with the editor's document; a missing or moved break, another word, mark or destination, or another block fails`, [
    linkEdgeTree(text, docItems, docBlocks),
    linkEdgeTree(text, linkEdgeWords("[a](https://x.y)")),
    linkEdgeTree(text, linkEdgeWords(`[${HARD_BREAK}a](https://x.y)`)),
    linkEdgeTree(text, linkEdgeWords(`${HARD_BREAK}[a](https://x.y)`)),
    linkEdgeTree(text, linkEdgeWords("[a](https://x.y)", `kid${HARD_BREAK}`)),
    linkEdgeTree(text, linkEdgeWords(`[b](https://x.y)${HARD_BREAK}`)),
    linkEdgeTree(text, linkEdgeWords(`[a](https://x.y)${HARD_BREAK}`, "kin")),
    linkEdgeTree(text, linkEdgeWords(`[a](https://x.z)${HARD_BREAK}`)),
    linkEdgeTree(text, linkEdgeWords(`a${HARD_BREAK}`)),
    linkEdgeTree(text, linkEdgeWords(`[**a**](https://x.y)${HARD_BREAK}`)),
    linkEdgeTree(text, docItems, [["paragraph", "Para", "kid", 1, 0, 2]]),
  ], [true, false, false, false, false, false, false, false, false, false, false]);
  const writer = (editorMarkdown: string) => [
    classOf({ box: text, docBlocks, docItems, editor: editorMarkdown, key: "Tab", linkSplit: true }),
    terminalLinkBreakDropped({ blocks: docBlocks, items: docItems }, { blocks: readBlocks(editorMarkdown), items: joinLinksSplitAtBreaks(read(editorMarkdown)) }),
  ];
  want(`P v137 ${JSON.stringify(text)}: the dropped break is the writer's, editor-defect on its own path; a kept break is the same; any other loss is not that path`, [
    writer(stored),
    writer("* [a\\\n  ](https://x.y)\n* kid\n"),
    writer("* [b](https://x.y)\n* kid\n"),
    writer("* [a](https://x.z)\n* kid\n"),
    writer("* a\n* kid\n"),
    writer("* [a](https://x.y)\n* kid\n\n  Para\n"),
  ], [
    ["editor-defect", true],
    ["same", false],
    ["editor-defect", false],
    ["editor-defect", false],
    ["editor-defect", false],
    ["editor-defect", false],
  ]);
  // Plan v138: the textarea that lost the break itself, where the stored Markdown dropped it too, is
  // the textarea's own loss, never the writer's.
  want(`P v138 ${JSON.stringify(text)}: a textarea that lost the closing-edge break differs`, classOf({ box: "- [a](https://x.y)\n- kid", docBlocks, docItems, editor: stored, key: "Tab", linkSplit: true }), "differs");
}
// The joined-link reading also moves a soft break that ends a link's words out of the link, and
// keeps it soft: only the closing edge's link mark is normalized, never the break's kind. A
// missing or moved break, another address, another mark, or a hard break there reads otherwise.
const softLinkCloseRead = read("-  [a\n  ](https://x.y)\n  - kid");
const softLinkClose = joinLinksSplitAtBreaks(softLinkCloseRead);
want("P v137 a soft break that ends a link's words reads right after the link, still soft; a missing or moved break, another address or mark, or a hard break differs", [
  JSON.stringify(softLinkCloseRead) === JSON.stringify(linkEdgeWords("[a\n](https://x.y)")),
  JSON.stringify(softLinkClose) === JSON.stringify(linkEdgeWords("[a](https://x.y)\n")),
  ...[
    linkEdgeWords("[a](https://x.y)"),
    linkEdgeWords("[\na](https://x.y)"),
    linkEdgeWords("\n[a](https://x.y)"),
    linkEdgeWords("[a\n](https://x.z)"),
    linkEdgeWords("[**a**\n](https://x.y)"),
    linkEdgeWords(`[a${HARD_BREAK}](https://x.y)`),
  ].map((other) => JSON.stringify(softLinkClose) === JSON.stringify(joinLinksSplitAtBreaks(other))),
], [true, true, false, false, false, false, false, false]);
// Table v35 line 74 keeps a run of hard breaks inside the link that ends with them, where the
// editor holds every break of the run unmarked after the link: the joined-link reading moves the
// whole run out, and a break that other words of the link follow stays inside it.
want("P v35 the joined-link reading moves the whole run of hard breaks that ends a link's words, and only that run", joinLinksSplitAtBreaks([
  [`[Zed${HARD_BREAK}${HARD_BREAK}](/u)`, null, 1, null],
  [`[Zed${HARD_BREAK}](/u)`, null, 1, null],
  [`[Zed${HARD_BREAK}More](/u)`, null, 1, null],
  [`[Zed${HARD_BREAK}More${HARD_BREAK}](/u)`, null, 1, null],
]).map(([words]) => words), [
  `[Zed](/u)${HARD_BREAK}${HARD_BREAK}`,
  `[Zed](/u)${HARD_BREAK}`,
  `[Zed${HARD_BREAK}More](/u)`,
  `[Zed${HARD_BREAK}More](/u)${HARD_BREAK}`,
]);
// The joined-link reading changes only a break's link mark; the items keep their own equality, so
// prose blanks elsewhere read alike while a hard break and code and HTML bytes stay exact. Beside
// the joined link, `Alpha  Beta`, `Alpha<TAB>Beta` and `Alpha` / `  Beta` read as the document's
// `Alpha Beta`, and a hard break there, another word or mark, or other inline code or HTML fail.
const linkBeside = (box: string, document: string) =>
  linkSplitAlike(read(`- [a\\\n](https://x.y)\n- ${box}`), [[`[a](https://x.y)${HARD_BREAK}`, null, 1, null], ...read(`- ${document}`)]);
want("P v137 the joined-link reading keeps prose equality beside the link; a hard break, another word or mark, or other inline code or HTML differ", [
  linkBeside("Alpha  Beta", "Alpha Beta"),
  linkBeside("Alpha\tBeta", "Alpha Beta"),
  linkBeside("Alpha\n  Beta", "Alpha Beta"),
  linkBeside("Alpha\\\n  Beta", "Alpha Beta"),
  linkBeside("Alpha  Bete", "Alpha Beta"),
  linkBeside("**Alpha**  Beta", "Alpha Beta"),
  linkBeside("`x  y`", "`x y`"),
  linkBeside('a <b title="x  y">z</b>', 'a <b title="x y">z</b>'),
], [true, true, true, false, false, false, false, false]);
// Plan v139 (architect 26d74bf8): difference (2) holds whichever key or typing leaves a marker
// line alone under an item's words, its chain ending in an empty item with no other block on that
// line: after Tab, Shift+Tab and the newline key, at the key and after typing. Group (c): Shift+Tab
// on `a` keeps the empty sibling's bytes (plan v136), which then stands under a's words. Every
// other word, mark, block and the typed words' place must match: each control changes one.
const keptPlace = { beforeKey: "- z\n  - a\n  -\t", key: "Shift-Tab" as const };
const keptEditor = "* z\n* a\n\n  *\n";
const keptTyped = { afterTyping: true, beforeTyping: { caret: 6, text: "- z\n- a\n  -\t" }, typing: { path: "keys" as const, pathDiffers: false, words: "Zed" } };
want("P v139 (2) group c: Shift+Tab's kept empty sibling under a's words, at the key and after typing; another word, mark or block, moved typed words, a marker line holding a block, a thematic break or code fails", [
  classOf({ ...keptPlace, box: "- z\n- a\n  -\t", editor: keptEditor }),
  classOf({ ...keptPlace, ...keptTyped, box: "- z\n- Zeda\n  -\t", editor: "* z\n* Zeda\n\n  *\n" }),
  classOf({ ...keptPlace, box: "- z\n- b\n  -\t", editor: keptEditor }),
  classOf({ ...keptPlace, box: "- z\n- *a*\n  -\t", editor: keptEditor }),
  classOf({ ...keptPlace, box: "- z\n- a\n  -\t\n\npara", editor: keptEditor }),
  classOf({ ...keptPlace, ...keptTyped, box: "- z\n- aZed\n  -\t", editor: "* z\n* Zeda\n\n  *\n" }),
  classOf({ ...keptPlace, box: "- z\n- a\n  - x", editor: keptEditor }),
  classOf({ ...keptPlace, box: "- z\n- a\n  - - -", editor: "* z\n* a\n\n  *\n    *\n      *\n" }),
  classOf({ ...keptPlace, box: "- z\n- a\n\n      -\t", editor: keptEditor }),
], ["tab-empty-under-words", "tab-empty-under-words", "differs", "differs", "differs", "differs", "differs", "differs", "differs"]);
// Groups (a) and (b): the empty item holds a later block in the box's reading, so the editor starts
// from that reading (`boxReadingSeed`), never from GFM's heading or words; a text whose marker
// line's empty item holds nothing keeps its own text as the seed.
const seedOf = (text: string) => boxReadingSeed(text, parse)?.seed;
const bulletChild = "- a\n  -\t\n    - kid";
const numberedChild = "- a\n  1.\t\n     - kid";
want("P v139 the box-reading seed fills the empty item of the two later-block texts only", [
  seedOf(bulletChild),
  seedOf(numberedChild),
  seedOf("- a\n  -\t"),
  seedOf("- Alpha\n  -\n- Charlie"),
  seedOf("- Alpha\n  -    \n\n    Para"),
], ["- a\n  - Qqq\n    - kid", "- a\n  1. Qqq\n     - kid", undefined, undefined, undefined]);
for (const text of [bulletChild, numberedChild]) {
  const seed = boxReadingSeed(text, parse);
  assert.ok(seed !== undefined, `${JSON.stringify(text)} is seeded`);
  const spaced = blankBeforeMarkerOnlyLines(text, parse);
  const documents: { blocks: Block[]; items: GfmItem[] }[] = [];
  let places: number[] = [];
  for (const start of [seed.seed, text])
    await editor.open(start, ({ view }) => {
      const own = editorItems(view.state.doc);
      documents.push({ blocks: editorBlocks(view.state.doc), items: own.map((each) => each.item) });
      if (start !== seed.seed) return;
      // R7's places of the text, mapped into the seeded document: the empty item's line start and
      // kid's line start each stand in their own item of the box's reading.
      const mapped = { offsetIn: seed.offsetIn, places: seededPlaces(itemPlaces(seed.seed, parse(seed.seed), isReference), seed.filled) };
      const items = itemPlaces(text, parse(text), isReference);
      places = [
        editorPlaceOf(text, items, own, { item: 0, name: "at-4" }, "Shift-Tab", "caret", true, false, mapped) - (own[1].paragraphStart ?? -1),
        editorPlaceOf(text, items, own, { item: 1, name: "line-start" }, "Shift-Tab", "caret", true, false, mapped) - (own[2].paragraphStart ?? -1),
      ];
    });
  want(
    `P v139 ${JSON.stringify(text)}: the seeded editor starts as the box's (2) reading and the text's places map into its items; the editor over the text itself, GFM's reading, does not start so`,
    [documents.map((document) => sameItems(document.items, read(spaced)) && sameBlocks(document.blocks, readBlocks(spaced))), places],
    [[true, false], [0, 0]]
  );
}
want("P v139 (2) groups a and b against the seeded editor: Shift+Tab on kid and words typed after Enter; kid at another depth from the run fails", [
  classOf({ beforeKey: bulletChild, box: "- a\n  -\t\n  - kid", editor: "* a\n\n  *\n  * kid\n", key: "Shift-Tab" }),
  classOf({ beforeKey: numberedChild, box: "- a\n  1.\t\n  - kid", editor: "* a\n\n  1.\n  2. kid\n", key: "Shift-Tab" }),
  classOf({
    afterTyping: true, beforeKey: bulletChild, beforeTyping: { caret: 6, text: "- a\n- \n  -\t\n    - kid" }, box: "- a\n- Zed\n  -\t\n    - kid",
    editor: "* a\n* Zed\n  * * kid\n", key: "Enter", typing: { path: "keys", pathDiffers: false, words: "Zed" },
  }),
  classOf({ beforeKey: bulletChild, box: "- a\n  -\t\n  - kid", editor: "* a\n\n  *\n    * kid\n", key: "Shift-Tab" }),
  classOf({ beforeKey: bulletChild, box: "- a\n  -\t\n  - kid", editor: "* a\n\n  *\n* kid\n", key: "Shift-Tab" }),
], ["tab-empty-under-words", "tab-empty-under-words", "tab-empty-under-words", "differs", "differs"]);
// Plan v139 (architect 1d278d20): difference (9) for words typed in the empty item the newline key
// made after a lazy line, over code whose indent is the person's (case 328788): the box reads that
// code as Zed's paragraph, the editor keeps it outside. Only that block's owner, and its kind, may
// differ, where the key's own text kept every block outside the list as it was.
const lazyCode = {
  afterTyping: true,
  beforeKey: "-    a\n    b\n\n    code",
  beforeTyping: { caret: 15, text: "-    a\n    b\n- \n\n    code" },
  key: "Enter" as const,
  typing: { path: "keys" as const, pathDiffers: false, words: "Zed" },
};
const lazyCodeBox = "-    a\n    b\n- Zed\n\n    code";
const lazyCodeEditor = "* a b\n* Zed\n\n```\ncode\n```\n";
want("P v139 (9) the person's indent under typed words: another word in that block, a block outside the list changed at the key, a second block changed, words typed outside the empty item, or an indent the key wrote fails", [
  classOf({ ...lazyCode, box: lazyCodeBox, editor: lazyCodeEditor }),
  classOf({ ...lazyCode, box: lazyCodeBox.replace("code", "cxde"), editor: lazyCodeEditor }),
  classOf({ ...lazyCode, box: lazyCodeBox, editor: lazyCodeEditor.replace("code", "cxde") }),
  classOf({ ...lazyCode, beforeKey: "-    a\n    b\n\n    code\n\ntail", box: lazyCodeBox, editor: lazyCodeEditor }),
  classOf({ ...lazyCode, box: `${lazyCodeBox}\n\nmore`, editor: lazyCodeEditor }),
  classOf({ ...lazyCode, beforeTyping: { caret: 12, text: "-    a\n    b\n- \n\n    code" }, box: "-    a\n    bZed\n- \n\n    code", editor: lazyCodeEditor }),
  classOf({ ...lazyCode, beforeKey: "-    a\n    b\n\n  code", box: lazyCodeBox, editor: lazyCodeEditor }),
], ["typed-syntax", "differs", "differs", "differs", "differs", "differs", "differs"]);
// A block that stays code under the typed words keeps its value byte for byte: `  more`, top-level
// code before typing, read as `more` under `- Zed` is another value, so no (9) reading.
const codeStays = "- a\n- \n\n      more";
want(
  "P v139 (9) a block that stays code but changes its value under the typed words differs",
  classOf({ afterTyping: true, beforeKey: codeStays, beforeTyping: { caret: codeStays.indexOf("- \n") + 2, text: codeStays }, box: "- a\n- Zed\n\n      more", editor: "* a\n* Zed\n\n```\n  more\n```\n", key: "Enter", typing: { path: "keys", pathDiffers: false, words: "Zed" } }),
  "differs"
);
// A physical blank before the empty chain parent makes the new and retained children read at
// their original depth in both the box and the real seeded editor. A second blank before the
// children closes that parent, so that form must still differ.
const childPlan = planOf("mixed/dimensions/spec-v84/numbered-child");
const childSeed = boxReadingSeed(numberedChild, parse);
assert.ok(childSeed !== undefined, "the numbered child is seeded");
const childMapped = { offsetIn: childSeed.offsetIn, places: seededPlaces(itemPlaces(childSeed.seed, parse(childSeed.seed), isReference), childSeed.filled) };
for (const name of ["line-start", "in-marker", "words-start"] as const) {
  const spec = childPlan.specs.find((each) => each.key === "Enter" && each.from.item === 1 && each.from.name === name);
  assert.ok(spec !== undefined, `the numbered child's Enter at 2:${name} is generated`);
  const caret = offsetOf(childPlan.items, spec.from);
  const edit = helper.listNewlineEdit(numberedChild, caret);
  assert.ok(edit !== undefined, `the box takes Enter at 2:${name}`);
  const box = numberedChild.slice(0, edit.start) + edit.text + numberedChild.slice(edit.end);
  const typedBox = box.slice(0, edit.caret) + "Zed" + box.slice(edit.caret);
  const states: { items: GfmItem[]; stored: string }[] = [];
  await editor.open(childSeed.seed, ({ view, handle }) => {
    const at = editorPlaceOf(numberedChild, childPlan.items, editorItems(view.state.doc), spec.from, "Enter", spec.scope, true, false, childMapped);
    editor.select(view, at, at);
    editor.pressKey(view, "Enter");
    states.push({ items: editorItems(view.state.doc).map((each) => each.item), stored: handle.getMarkdown() });
    editor.put(view, "keys", "Zed");
    states.push({ items: editorItems(view.state.doc).map((each) => each.item), stored: handle.getMarkdown() });
  });
  const [atKey, typed] = states;
  const spaced = blankBeforeMarkerOnlyLines(box, parse);
  const doubled = "- a\n\n  1.\t\n\n     - \n     - kid";
  want(`P v139 the numbered child's Enter at 2:${name}: one physical blank before the chain parent matches the real seeded editor at the key and after typing; a second blank before its children does not`, [
    box,
    edit.caret,
    spaced,
    sameItems(read(spaced), atKey.items) && sameItems(read(spaced), read(atKey.stored)),
    sameItems(read(doubled), read(atKey.stored)),
    classOf({ beforeKey: numberedChild, box, docItems: atKey.items, editor: atKey.stored, key: "Enter", scope: "mid-line" }),
    classOf({
      afterTyping: true, beforeKey: numberedChild, beforeTyping: { caret: edit.caret, text: box }, box: typedBox, docItems: typed.items,
      editor: typed.stored, key: "Enter", scope: "mid-line", typing: { path: "keys", pathDiffers: false, words: "Zed" },
    }),
  ], [
    "- a\n\n  1.\t\n     - \n     - kid",
    26,
    "- a\n\n  1.\t\n     - \n     - kid",
    true,
    false,
    "same",
    "same",
  ]);
}
want("P v139 the spacing keeps a blank before a same-level sibling, a line short of the empty item's content column, a thematic break and code, and never touches a marker line with words", [
  blankBeforeMarkerOnlyLines("- a\n  1.\t\n  2.\t", parse),
  blankBeforeMarkerOnlyLines("- a\n  1.\t\n    -", parse),
  blankBeforeMarkerOnlyLines("- a\n  1.\t\n     - - -", parse),
  blankBeforeMarkerOnlyLines("- a\n  1.\t\n\n         -", parse),
  blankBeforeMarkerOnlyLines("- a\n  1.\t\n     - x", parse),
  blankBeforeMarkerOnlyLines("- a\n  -\n    -", parse),
], [
  "- a\n\n  1.\t\n\n  2.\t",
  "- a\n\n  1.\t\n\n    -",
  "- a\n\n  1.\t\n\n     - - -",
  "- a\n\n  1.\t\n\n         -",
  "- a\n\n  1.\t\n     - x",
  "- a\n\n  -\n    -",
]);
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
    ["positive: one HTML block", "html", { admitted: 1, carried: 0, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 0 }],
    ["HTML plus words <b>x</b> y", "paragraph", { admitted: 0, carried: 0, leadingBreaks: 0, notHtmlOnly: 1, roundTripDiffers: 0, valueDiffers: 0 }],
    ["HTML value differing from GFM's block", "paragraph", { admitted: 0, carried: 0, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 1 }],
    ["one paragraph across GFM's blank line", "paragraph", { admitted: 0, carried: 0, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 1 }],
    ["stored Markdown changes the HTML", "paragraph", { admitted: 0, carried: 0, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 1, valueDiffers: 0 }],
    ["first-line indentation up to three columns", "html", { admitted: 1, carried: 0, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 0 }],
    ["a later line's HTML value changes", "paragraph", { admitted: 0, carried: 0, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 1 }],
  ]
);
const htmlText = "- Alpha\n\n  <div>\n  literal\n  </div>";
want(
  "M a failed HTML condition fails the comparison, even where the stored Markdown reads alike",
  htmlControls.map(([, { reading }]) => classOf({ box: htmlText, editor: htmlText, htmlReading: reading })),
  ["same", "differs", "differs", "differs", "differs", "same", "differs"]
);
// Plan item 37: item 31's three conditions hold for an item's first paragraph too. Over the piece
// cell whose empty item opens with HTML, the editor, opened as `collect` opens a text, holds that
// HTML block as the item's first paragraph, HTML alone; admitted, the item's words read as "" and
// the paragraph as GFM's block. HTML with one word, another value, or a stored Markdown that
// changes the HTML each fails, as for a later paragraph.
const firstHtmlPlan = planOf("bullet/dimensions/pieces/tab-sinks-bullet-tab-empty-html");
const firstHtmlText = firstHtmlPlan.spec.text;
let firstHtmlEditor: { blocks: Block[]; htmlFirst: number[]; items: GfmItem[]; stored: string } = { blocks: [], htmlFirst: [], items: [], stored: "" };
await editor.open(withPlaceholders(firstHtmlText, firstHtmlPlan.items), ({ view, handle }) => {
  const own = editorItems(view.state.doc);
  firstHtmlEditor = {
    blocks: editorBlocks(view.state.doc),
    htmlFirst: own.flatMap((each, index) => (each.htmlOnly ? [index] : [])),
    items: own.map((each) => each.item),
    stored: handle.getMarkdown(),
  };
});
const firstHtmlReading = (items: readonly GfmItem[], htmlFirst: readonly number[], stored = firstHtmlEditor.stored) => {
  const checked = checkedHtmlBlocks(firstHtmlEditor.blocks, readBlocks(firstHtmlText), readBlocks(stored), stored, items, htmlFirst, readStored);
  return [checked.reading, checked.firstHtml, sameItems(checked.items ?? [], read(firstHtmlText)) && sameBlocks(checked.blocks, readBlocks(firstHtmlText))];
};
const firstWords = (words: string): GfmItem[] =>
  firstHtmlEditor.items.map((item, index): GfmItem => (index === 2 ? [words, item[1], item[2], item[3]] : item));
const noHtml = { admitted: 0, carried: 0, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 0 };
want(
  "H the editor holds the HTML block that opens GFM's empty item as the item's first paragraph, HTML alone",
  [firstHtmlEditor.items, firstHtmlEditor.htmlFirst, firstHtmlEditor.blocks],
  [[["z", null, 1, null], ["a", null, 1, null], ["<pre>\ncode\n</pre>", "a", 2, null]], [2], []]
);
want(
  "H an item's first paragraph: admitted under item 31's conditions; HTML plus one word, another value or a changed round trip fails",
  [
    firstHtmlReading(firstHtmlEditor.items, firstHtmlEditor.htmlFirst),
    firstHtmlReading(firstWords("<pre>\ncode\n</pre> y"), []),
    firstHtmlReading(firstWords("<pre>\nother\n</pre>"), [2]),
    firstHtmlReading(firstHtmlEditor.items, firstHtmlEditor.htmlFirst, firstHtmlEditor.stored.replace("code", "other")),
  ],
  [
    [{ ...noHtml, admitted: 1 }, [2], true],
    [{ ...noHtml, notHtmlOnly: 1 }, [], false],
    [{ ...noHtml, valueDiffers: 1 }, [], false],
    [{ ...noHtml, roundTripDiffers: 1 }, [], false],
  ]
);
// Plan v129 (1): words typed at the start of an HTML block the editor holds as an HTML-only
// paragraph. Enter at the end of the empty item that holds it, then `Zed` typed at the caret
// (case 296349): the editor's new item holds `Zed` and then the HTML nodes as one paragraph, and
// the textarea's `- Zed` keeps the HTML block under it in that item. Read as those words and that
// block, the document agrees, so the stored `Zed<pre>` line is the editor's defect, carried by
// LINUX-3729. The four controls of plan v129, and a block between the words and the HTML,
// still fail.
const typedState = async (key: KeySpec["key"], item: number, name: "line-end" | "line-start", path: TypingPath, words: string) => {
  let state: { blocks: Block[]; htmlFirst: number[]; items: GfmItem[]; stored: string; tails: HtmlTail[] } =
    { blocks: [], htmlFirst: [], items: [], stored: "", tails: [] };
  await editor.open(withPlaceholders(firstHtmlText, firstHtmlPlan.items), ({ view, handle }) => {
    const at = editorPlaceOf(firstHtmlText, firstHtmlPlan.items, editorItems(view.state.doc), { item, name }, key, "caret", true);
    editor.select(view, at, at);
    editor.pressKey(view, key);
    editor.put(view, path, words);
    const own = editorItems(view.state.doc);
    state = {
      blocks: editorBlocks(view.state.doc),
      htmlFirst: own.flatMap((each, index) => (each.htmlOnly ? [index] : [])),
      items: own.map((each) => each.item),
      stored: handle.getMarkdown(),
      tails: own.flatMap((each, index): HtmlTail[] => (each.htmlTail === undefined ? [] : [[index, each.htmlTail.words, each.htmlTail.html]])),
    };
  });
  return state;
};
const typedReading = (state: Awaited<ReturnType<typeof typedState>>, box: string, beforeTyping: { text: string; caret: number }, path: TypingPath, words: string) => {
  const checked = checkedHtmlBlocks(state.blocks, readBlocks(box), readBlocks(state.stored), state.stored, state.items, state.htmlFirst, readStored);
  const projected = wordsBeforeHtml({ blocks: checked.blocks, items: checked.items ?? state.items }, state.tails, { blocks: readBlocks(box), items: read(box) });
  return [
    projected.read.length,
    checked.reading.leadingBreaks,
    classOf({
      afterTyping: true, beforeKey: firstHtmlText, beforeTyping, box, docBlocks: projected.blocks, docItems: projected.items,
      editor: state.stored, htmlReading: checked.reading, typing: { path, pathDiffers: false, words },
    }),
  ];
};
const enterHtml = await typedState("Enter", 2, "line-end", "keys", "Zed");
const enterHtmlBox = "- z\n- a\n\n  -\t\n  - Zed\n    <pre>\n    code\n    </pre>";
const enterHtmlBefore = { caret: 18, text: "- z\n- a\n\n  -\t\n  - \n    <pre>\n    code\n    </pre>" };
want(
  "H v129 the editor holds Zed and the HTML nodes as one paragraph of the new item (296349's state)",
  [enterHtml.items, enterHtml.tails, enterHtml.stored, enterHtml.tails.map((tail) => wordsAndHtmlOnOneLine(enterHtml.stored, tail))],
  [
    [["z", null, 1, null], ["a", null, 1, null], ["", "a", 2, null], ["Zed<pre>\ncode\n</pre>", "a", 2, null]],
    [[3, "Zed", "<pre>\ncode\n</pre>"]],
    "* z\n* a\n\n  *\n  * Zed<pre>\n    code\n    </pre>\n",
    [true],
  ]
);
want(
  "H v129 words before an HTML block: read as the words and GFM's block, editor-defect; other words, another HTML value, the block in another item, another word elsewhere or a block between fail",
  [
    enterHtmlBox,
    enterHtmlBox.replace("Zed", "Zod"),
    enterHtmlBox.replace("code", "other"),
    "- z\n- a\n\n  -\t\n  - Zed\n\n  <pre>\n  code\n  </pre>",
    enterHtmlBox.replace("- z", "- y"),
    "- z\n- a\n\n  -\t\n  - Zed\n\n    Para\n\n    <pre>\n    code\n    </pre>",
  ].map((box) => typedReading(enterHtml, box, enterHtmlBefore, "keys", "Zed")),
  [[1, 0, "editor-defect"], [0, 0, "differs"], [0, 0, "differs"], [0, 0, "differs"], [1, 0, "differs"], [0, 0, "differs"]]
);
// Item 33's first-line allowance holds here too: the HTML block's first line up to three columns
// past the item's content column is the same block (`sameHtmlValue`), and the textarea's block is
// the one the item holds.
want(
  "H v129 words before an HTML block whose first line is indented within three columns: editor-defect, as without the indent",
  typedReading(enterHtml, "- z\n- a\n\n  -\t\n  - Zed\n      <pre>\n    code\n    </pre>", enterHtmlBefore, "keys", "Zed"),
  [1, 0, "editor-defect"]
);
// Shift+Tab at the empty item's line start, then `Zed` (cases 296377 to 296379). Spec v84 writes
// the moved empty item's marker with one space, so the box's `- Zed` keeps the HTML block under it
// in the same item, and the words-before-HTML reading holds: the stored `Zed<pre>` loss is the
// editor's defect (LINUX-3729). The old helper's `-\tZed`, whose tab moved the item's content
// column past the HTML so that GFM reads it outside the list, stays failing: not the same item, and
// difference (4) covers no tab that a key moved.
const shiftHtml = await typedState("Shift-Tab", 2, "line-start", "keys", "Zed");
want(
  "H v129 the Shift+Tab state: the v84 box's `- Zed` reads as the words and the HTML block; the old `-\\tZed` stays failing",
  [
    shiftHtml.items,
    shiftHtml.tails,
    typedReading(shiftHtml, "- z\n- a\n\n- Zed\n  <pre>\n  code\n  </pre>", { caret: 11, text: "- z\n- a\n\n- \n  <pre>\n  code\n  </pre>" }, "keys", "Zed"),
    typedReading(shiftHtml, "- z\n- a\n\n-\tZed\n  <pre>\n  code\n  </pre>", { caret: 11, text: "- z\n- a\n\n-\t\n  <pre>\n  code\n  </pre>" }, "keys", "Zed"),
  ],
  [[["z", null, 1, null], ["a", null, 1, null], ["Zed<pre>\ncode\n</pre>", null, 1, null]], [[2, "Zed", "<pre>\ncode\n</pre>"]], [1, 0, "editor-defect"], [0, 0, "differs"]]
);
// Plan v129 (2), item 33's case: `\n\nZed` put in by insert-text after Enter at the end of `a`
// (case 296348). The document holds the new item's words as `\n\nZed`, line breaks as characters
// of its text and no hard breaks, prose `Zed`, with its
// HTML-only child paragraph, and agrees with the textarea; the stored Markdown writes the marker
// alone and a blank line before `Zed`, which loses the HTML's holder. Counted apart as
// editor-defect. Other words, another writer loss, words that do not open with blank lines, or
// another number of blank lines fail.
const breaksHtml = await typedState("Enter", 1, "line-end", "insert-text", "\n\nZed");
const breaksBox = "- z\n- a\n- Zed\n\n  -\t\n    <pre>\n    code\n    </pre>";
const breaksBefore = { caret: 10, text: "- z\n- a\n- -\t\n    <pre>\n    code\n    </pre>" };
want(
  "H v129 the document holds the item's words as \\n\\nZed with its HTML-only child paragraph (296348's state)",
  [breaksHtml.items, breaksHtml.htmlFirst, breaksHtml.blocks, breaksHtml.stored],
  [
    [["z", null, 1, null], ["a", null, 1, null], ["\n\nZed", null, 1, null], ["<pre>\ncode\n</pre>", "\n\nZed", 2, null]],
    [3],
    [],
    "* z\n* a\n*\n\n  Zed\n\n  * <pre>\n    code\n    </pre>\n",
  ]
);
want(
  "H v129 item words opening with blank lines: carried apart as editor-defect; other words, another writer loss, words without blank lines or another blank count fail",
  [
    typedReading(breaksHtml, breaksBox, breaksBefore, "insert-text", "\n\nZed"),
    typedReading(breaksHtml, breaksBox.replace("Zed", "Zod"), breaksBefore, "insert-text", "\n\nZed"),
    typedReading({ ...breaksHtml, stored: breaksHtml.stored.replace("code", "other") }, breaksBox, breaksBefore, "insert-text", "\n\nZed"),
    typedReading({ ...breaksHtml, items: breaksHtml.items.map((item): GfmItem => (item[0] === "\n\nZed" ? ["Zed", item[1], item[2], item[3]] : item)) }, breaksBox, breaksBefore, "insert-text", "\n\nZed"),
    typedReading({ ...breaksHtml, stored: breaksHtml.stored.replace("*\n\n  Zed", "*\n\n\n  Zed") }, breaksBox, breaksBefore, "insert-text", "\n\nZed"),
  ],
  [[0, 1, "editor-defect"], [0, 1, "differs"], [0, 0, "differs"], [0, 0, "differs"], [0, 0, "differs"]]
);
// The decision's controls in the compared box itself, beside `Zod` above: another HTML value, the
// block in another item, and another word elsewhere.
want(
  "H v129 item words opening with blank lines: the box's other HTML value, the block in another item, or another word elsewhere fails",
  [
    typedReading(breaksHtml, breaksBox.replace("code", "other"), breaksBefore, "insert-text", "\n\nZed"),
    typedReading(breaksHtml, "- z\n- a\n  -\t\n    <pre>\n    code\n    </pre>\n- Zed", breaksBefore, "insert-text", "\n\nZed"),
    typedReading(breaksHtml, breaksBox.replace("- z", "- y"), breaksBefore, "insert-text", "\n\nZed"),
  ],
  [[0, 0, "differs"], [0, 0, "differs"], [0, 1, "differs"]]
);
// Parent review: the leading-break writer path admits that one located loss and nothing else. With
// the genuine loss and the HTML value kept, another stored item's word, mark or depth, a deleted
// item, another stored block or an extra one is another writer loss and fails; so does a reading
// given no reader to read the stored Markdown again.
const leadingReading = (stored: string, blocks: readonly Block[] = breaksHtml.blocks, gfmText = breaksBox, reader: typeof readStored | null = readStored) =>
  checkedHtmlBlocks(blocks, readBlocks(gfmText), readBlocks(stored), stored, breaksHtml.items, breaksHtml.htmlFirst, reader ?? undefined).reading;
const withTail: Block[] = [...breaksHtml.blocks, ["paragraph", "tail", null, 0, 0, 4]];
const leadingAdmitted = { admitted: 1, carried: 0, leadingBreaks: 1, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 0 };
const leadingRefused = { admitted: 0, carried: 0, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 1, valueDiffers: 0 };
want("H v129 the leading-break loss alone: another stored item's word, mark or depth, a deleted item, another or an extra stored block, or no reader fails", [
  leadingReading(breaksHtml.stored),
  leadingReading(`${breaksHtml.stored}\ntail\n`, withTail, `${breaksBox}\n\ntail`),
  leadingReading(breaksHtml.stored.replace("* z", "* other")),
  leadingReading(breaksHtml.stored.replace("* z", "* *z*")),
  leadingReading(breaksHtml.stored.replace("* a", "  * a")),
  leadingReading(breaksHtml.stored.replace("* a\n", "")),
  leadingReading(`${breaksHtml.stored}\ntale\n`, withTail, `${breaksBox}\n\ntail`),
  leadingReading(`${breaksHtml.stored}\nextra\n`),
  leadingReading(breaksHtml.stored, breaksHtml.blocks, breaksBox, null),
], [leadingAdmitted, leadingAdmitted, leadingRefused, leadingRefused, leadingRefused, leadingRefused, leadingRefused, leadingRefused, leadingRefused]);
// Plan v101 item 33: an emptied task's HTML that a writer ejects through LINUX-3425's exact path
// is judged against the editor document. A document that already differs from GFM, or any other
// writer loss, still fails the comparison. The tested base's writer, renderer 10, writes that exact
// ejection, `ejectedTask`, which is carried (plan v246).
const taskHtml = "- [ ] Alpha\n- [x] Bravo\n- [ ] \n\n  <pre>\n  literal\n  </pre>";
const ejectedTask = "* [ ] Alpha\n* [x] Bravo\n*\n[ ] \n  <pre>\n  literal\n  </pre>\n";
const taskPlan = adHoc(taskHtml);
let taskDocument: { blocks: Block[]; items: GfmItem[]; stored: string } = { blocks: [], items: [], stored: "" };
await editor.open(withPlaceholders(taskHtml, taskPlan.items), ({ view, handle }) => {
  taskDocument = { blocks: editorBlocks(view.state.doc), items: editorItems(view.state.doc).map((each) => each.item), stored: handle.getMarkdown() };
});
const taskReading = (document: readonly Block[], stored: string, items = taskDocument.items) => checkedHtmlBlocks(document, readBlocks(taskHtml), readBlocks(stored), stored, items, [], readStored);
const taskCases = [
  ["carried writer ejection", taskReading(taskDocument.blocks, ejectedTask)],
  ["task document already differs from GFM", taskReading(taskDocument.blocks.map((block): Block => [block[0], block[1].replace("literal", "other"), block[2], block[3], block[4], block[5]]), ejectedTask)],
  ["another writer loss", taskReading(taskDocument.blocks, ejectedTask.replace("\n[ ] \n  <pre>\n  literal\n  </pre>", "\n\n<pre>\nliteral\n</pre>"))],
] as const;
want(
  "M item 33's task-text reading: the checkout's writer writes the exact ejection, which alone is carried",
  [taskDocument.stored, taskReading(taskDocument.blocks, taskDocument.stored).reading, ...taskCases.map(([name, { reading }]) => [name, reading])],
  [
    ejectedTask,
    { admitted: 1, carried: 1, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 0 },
    ["carried writer ejection", { admitted: 1, carried: 1, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 0 }],
    ["task document already differs from GFM", { admitted: 0, carried: 0, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 1 }],
    ["another writer loss", { admitted: 0, carried: 0, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 1, valueDiffers: 0 }],
  ]
);
want(
  "M the carried task loss is editor-defect, not difference (3); the two task controls fail",
  taskCases.map(([, { blocks, reading }]) =>
    classOf({ box: taskHtml, docBlocks: blocks, docItems: taskDocument.items, editor: ejectedTask, htmlReading: reading })
  ),
  ["editor-defect", "differs", "differs"]
);
// Difference (2) before a later HTML block: the box reads `   1. ` under `Alpha` as an empty item,
// GFM one item fewer, so the HTML block's place, the items before it, differs by that item. The
// HTML reading is taken at the box's reading only where the one as GFM reads the text fails and
// the box's passes; the HTML's own value still decides, and difference (2)'s test the class.
const boxHtmlText = "1. Alpha\n2. \n3. Bravo\n\n   <pre>\n   literal\n   </pre>";
const boxHtmlTab = "1. Alpha\n   1. \n3. Bravo\n\n   <pre>\n   literal\n   </pre>";
const boxHtmlPlan = adHoc(boxHtmlText);
let boxHtmlDocument: { blocks: Block[]; items: GfmItem[]; htmlFirst: number[]; stored: string } = { blocks: [], items: [], htmlFirst: [], stored: "" };
await editor.open(boxHtmlText, ({ view, handle }) => {
  const at = editorPlaceOf(boxHtmlText, boxHtmlPlan.items, editorItems(view.state.doc), { item: 1, name: "line-start" }, "Tab", "caret", true);
  editor.select(view, at, at);
  editor.pressKey(view, "Tab");
  const own = editorItems(view.state.doc);
  boxHtmlDocument = {
    blocks: editorBlocks(view.state.doc),
    items: own.map((each) => each.item),
    htmlFirst: own.flatMap((each, index) => (each.htmlOnly ? [index] : [])),
    stored: handle.getMarkdown(),
  };
});
const boxHtmlAgainst = (blocks: readonly Block[], document = boxHtmlDocument.blocks) =>
  checkedHtmlBlocks(document, blocks, readBlocks(boxHtmlDocument.stored), boxHtmlDocument.stored, boxHtmlDocument.items, boxHtmlDocument.htmlFirst, readStored);
const boxHtmlClass = (box: string, document = boxHtmlDocument.blocks) => {
  const reading = htmlReadingOfBox(box, parse, readBlocks, (blocks) => boxHtmlAgainst(blocks, document));
  return [reading.reading.valueDiffers, classOf({
    beforeKey: boxHtmlText, box, docItems: boxHtmlDocument.items, docBlocks: document, editor: boxHtmlDocument.stored,
    editorBlocks: reading.stored ?? undefined, htmlReading: reading.reading, key: "Tab",
  })];
};
want("D2 HTML the place GFM gives the HTML block differs from the box's by the empty item", boxHtmlAgainst(readBlocks(boxHtmlTab)).reading.valueDiffers, 1);
want("D2 HTML difference (2) before a later HTML block: read at the box's reading, the HTML value still exact", [
  boxHtmlClass(boxHtmlTab),
  boxHtmlClass(boxHtmlTab.replace("   literal", "   other")),
  boxHtmlClass(boxHtmlTab, boxHtmlDocument.blocks.map((block): Block => [block[0], block[1].replace("literal", "other"), block[2], block[3], block[4], block[5]])),
  boxHtmlClass(boxHtmlTab.replace("   1. \n", "")),
], [[0, "tab-empty-under-words"], [1, "differs"], [1, "differs"], [1, "differs"]]);
// Plan v248: the Go renderer writes a multiline HTML value's later lines with no prefix
// (LINUX-3831 R1). The reading takes the stored Markdown with exactly that loss undone where it
// then reads as the document, in a list and in a quote; a changed value line, a second loss, or a
// later line the writer prefixed are not that loss and still fail the round trip.
const prefixCases = [
  ["list", "- Alpha\n- Charlie\n\n  <pre>\n  literal\n  </pre>", "* Alpha\n* Charlie\n\n  <pre>\nliteral\n</pre>\n"],
  ["quote", "> - Alpha\n> - Charlie\n>\n>   <div>\n>   literal\n>   </div>", "> * Alpha\n> * Charlie\n>\n>   <div>\nliteral\n</div>\n"],
] as const;
for (const [name, text, goStored] of prefixCases) {
  let own: { blocks: Block[]; items: GfmItem[]; htmlFirst: number[] } = { blocks: [], items: [], htmlFirst: [] };
  await editor.open(text, ({ view }) => {
    const items = editorItems(view.state.doc);
    own = { blocks: editorBlocks(view.state.doc), items: items.map((each) => each.item), htmlFirst: items.flatMap((each, index) => (each.htmlOnly ? [index] : [])) };
  });
  const restoredOf = (stored: string) => {
    const checked = checkedHtmlBlocks(own.blocks, readBlocks(text), readBlocks(stored), stored, own.items, own.htmlFirst, readStored);
    return [checked.prefixesRestored, checked.reading.admitted, checked.reading.roundTripDiffers, checked.prefixesRestored > 0 && sameItems(read(checked.markdown ?? ""), read(text)) && sameBlocks(readBlocks(checked.markdown ?? ""), readBlocks(text))];
  };
  want(`R1 HTML prefix ${name}: only LINUX-3831 R1's located loss is undone`, [
    restoredOf(goStored),
    restoredOf(goStored.replace("\nliteral\n", "\nother\n")),
    restoredOf(goStored.replace("Alpha", "Alfa")),
    restoredOf(goStored.replace("\nliteral\n", "\n  literal\n")),
  ], [[1, 1, 0, true], [0, 0, 1, false], [0, 0, 1, false], [0, 0, 1, false]]);
}
// Plan v250: LINUX-3425 R1 carries an editor defect where the document holds an item whose first
// paragraph is empty and that holds a block of its own or a sublist, or a task whose words were
// deleted; an empty item followed only by its sibling, or one with nothing after it, is no R1 shape.
want("R1 shape: an empty item that holds more, or a deleted task", [
  emptyItemHoldsMore({ items: [["a", null, 1, null], ["", null, 1, null]], blocks: [["html", "<pre>\nx\n</pre>", "", 1, 0, 2]] }),
  emptyItemHoldsMore({ items: [["a", null, 1, null], ["", "a", 2, false]], blocks: [] }),
  emptyItemHoldsMore({ items: read("- a\n-\n  - b"), blocks: readBlocks("- a\n-\n  - b") }),
  emptyItemHoldsMore({ items: read("> - \n> - b"), blocks: readBlocks("> - \n> - b") }),
  emptyItemHoldsMore({ items: read("- a\n- "), blocks: readBlocks("- a\n- ") }),
], [true, true, true, false, false]);
// Plan v251: LINUX-3425 carries, by its subject, an empty item before its sibling as the first
// items of a quote's list right after the parent's words, which the writer writes as its marker
// alone (`> *`) and GFM reads as the quote's words; R1's shape test does not see it. An empty item
// before its sibling outside a quote, a stored Markdown that reads as the document, and one that
// lost another word too are not that path.
want(
  "LINUX-3425 quoted one-marker shape: R1's test, then the quoted shape, for the writer's `> *`, outside a quote, a stored Markdown read as the document, and another word lost",
  [
    ["9. a\n\n   > - \n   > -\tb", "9. a\n   > *\n   > * b\n"],
    ["- z\n- a\n\n  > - \n  > -\tb", "* z\n* a\n  > *\n  > * b\n"],
    ["9. a\n\n   - \n   - b", "9. a\n   *\n   * b\n"],
    ["9. a\n\n   > - \n   > -\tb", "9. a\n\n   > *\n   > * b\n"],
    ["9. a\n\n   > - \n   > -\tb", "9. a\n   > *\n   > * c\n"],
  ].map(([document, stored]) => [emptyItemHoldsMore(readStored(document)), quotedEmptyItemAsWords(readStored(document), readStored(stored))]),
  [[false, true], [false, true], [false, false], [false, false], [false, false]]
);
// Plan item 37: the ejection's evidence, each changed alone while the writer pattern stays in the
// stored Markdown: its ejected bytes, its box state, and its place (more items before it, or a
// block between the box and the HTML). None is the carried path.
const ejectionControls = [
  ["ejected HTML bytes changed", ejectedTask.replace("  literal", "  other")],
  ["box state changed", ejectedTask.replace("*\n[ ] \n", "*\n[x] \n")],
  ["more items before the ejected box", ejectedTask.replace("*\n[ ] \n", "* Extra\n*\n[ ] \n")],
  ["a block between the box and the HTML", ejectedTask.replace("[ ] \n  <pre>", "[ ] \n\n  Para\n\n  <pre>")],
] as const;
want(
  "M a changed ejection with the writer pattern present is no carried path",
  ejectionControls.map(([name, stored]) => {
    const { blocks, reading } = taskReading(taskDocument.blocks, stored);
    return [name, stored !== ejectedTask && WRITER_EJECTION.test(stored), reading,
      classOf({ box: taskHtml, docBlocks: blocks, docItems: taskDocument.items, editor: stored, htmlReading: reading })];
  }),
  ejectionControls.map(([name]) => [name, true, { admitted: 0, carried: 0, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 1, valueDiffers: 0 }, "differs"])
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
// Every refusal names its unit, a reason of the model's (spec v88/v90 adds the typed-word refusal
// to the two read-back ones, and spec v92 the empty item read as words after indented code), the
// plain move it judged, which is not the input (for a split, the split as written), and two
// readings that differ.
const REFUSAL_REASONS = READ_BACK_REASONS;
want(
  "M each dimension refusal has its own complete witness",
  dimensionWitnesses.filter((each) => each.unit === "" || !REFUSAL_REASONS.includes(each.reason) || each.plainMove === each.input || each.expected === each.actual).length,
  0
);
console.log(`dimension read-back refusals: ${dimensionWitnesses.length} (${[...new Set(dimensionWitnesses.map((each) => each.spec.textId))].join(", ")})`);

// Across the set, each read-back refusal names a source block. Outside changes come from blank
// lines that end empty items, blocks after a newline lift, and sinks that put later lines in a
// new container. The moved-item control turns an adopted thematic break into a setext underline.
// Plan v133's wordless-new-line refusals are listed apart, each a later outside block the new
// item takes.
const refusals = plans.flatMap((plan) =>
  plan.specs.flatMap((spec) => {
    const refusal = readBackRefusalAt(plan.spec.text, parse, plan.items, spec);
    return refusal === undefined ? [] : [{ ...refusal, text: plan.spec.id, wordless: wordlessNewLine(plan.spec.text, parse, plan.items, spec) }];
  })
);
const refusedTexts = (reason: string) => [...new Set(refusals.filter((each) => each.reason === reason && !each.wordless).map((each) => each.text))].sort();
const wordlessRefusals = refusals.filter((each) => each.wordless);
want(
  "11 plan v133: every wordless-new-line refusal is an outside block that reads otherwise, or a later block a typed word would change (spec v88/v90), with its unit and both readings",
  wordlessRefusals.filter((each) => !["outside-block-changed", "typed-word-changes-later-block"].includes(each.reason) || each.unit === "" || each.expected === each.actual).length,
  0
);
console.log(`plan v133 wordless-new-line refusals outside the dimension group: ${wordlessRefusals.length} (${[...new Set(wordlessRefusals.map((each) => each.text))].join(", ")})`);
// The three lazy-marker-column-0 texts hold a lone `+ ` item between two lists, whose O7 would
// join them into one list: table v35 X1 (the sweep's H-2 decision) changes nothing there.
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
  "bullet/lazy-marker-column-0",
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
  "numbered/lazy-marker-column-0",
  "numbered/lift-fence-outdented-content",
  "numbered/readback-v78-padded-empty-para",
  "task/blank-child-para",
  "task/lazy-marker-column-0",
]);
want("11 the texts whose correctly moved adopted block is not preserved", refusedTexts("moved-item-not-preserved"), [
  "mixed/readback-adopted-break-setext",
]);
console.log(
  `cases of the set the plain move's read-back refuses: ${refusals.length} (${REFUSAL_REASONS.map((reason) => `${refusals.filter((each) => each.reason === reason).length} ${reason}`).join(", ")})`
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
// Plan item 37, the reviewer's audit of the old head (C1-C8): each named difference undoes only
// its one located span or mark, then every other word, mark, order, value, address and task state
// must match. Each valid form keeps its class and each mutant fails. C1's inline-code rows are T1's.
for (const [name, box, editor] of [
  ["an item", '- a <b  title="x  y">z</b>', '- a <b title="x y">z</b>'],
  ["a later paragraph", '- a\n\n  a <b  title="x  y">z</b>', '- a\n\n  a <b title="x y">z</b>'],
] as const) want(`C1 a whitespace change inside an inline HTML tag in ${name} differs`, classOf({ box, editor }), "differs");
const reviewZed = { path: "keys" as const, pathDiffers: false, words: "Zed" };
const reviewC2Before = "- **Alpha**\n  - **Bravo**";
const reviewC2 = (box: string) =>
  classOf({
    afterTyping: true,
    beforeKey: "- **Alpha**\n- **Bravo**",
    beforeTyping: { caret: reviewC2Before.indexOf("**Bravo"), text: reviewC2Before },
    box,
    editor: "- **Alpha**\n  - **ZedBravo**",
    key: "Tab",
    personCaret: { kept: true, where: "edge" },
    typing: reviewZed,
  });
want(
  "C2 (7) words typed at a kept strong edge; Alpha's or Bravo's strong mark dropped differs",
  [reviewC2("- **Alpha**\n  - Zed**Bravo**"), reviewC2("- Alpha\n  - Zed**Bravo**"), reviewC2("- **Alpha**\n  - ZedBravo")],
  ["typed-at-person-caret", "differs", "differs"]
);
// C2 siblings (reviewer F3, tester's follow-up): only the characters typing put in, located by the
// caret and the typed length, may carry other marks; a `Zed` the text held before, in another item
// or earlier in the typed item, keeps its marks in both boxes.
const reviewOldZed = (before: string, beforeKey: string, box: string, editor: string) =>
  classOf({ afterTyping: true, beforeKey, beforeTyping: { caret: before.indexOf("**Bravo"), text: before }, box, editor, key: "Tab", personCaret: { kept: true, where: "edge" }, typing: reviewZed });
const reviewOtherZed = "- **Alpha**\n  - **Bravo**\n- **Zed** x";
const reviewSameZed = "- **Alpha**\n  - **Zed** **Bravo**";
want(
  "C2 (7) a Zed already in another item or earlier in the typed item keeps its mark: valid forms named; that Zed's mark lost in either box differs",
  [
    reviewOldZed(reviewOtherZed, "- **Alpha**\n- **Bravo**\n- **Zed** x", "- **Alpha**\n  - Zed**Bravo**\n- **Zed** x", "- **Alpha**\n  - **ZedBravo**\n- **Zed** x"),
    reviewOldZed(reviewOtherZed, "- **Alpha**\n- **Bravo**\n- **Zed** x", "- **Alpha**\n  - Zed**Bravo**\n- Zed x", "- **Alpha**\n  - **ZedBravo**\n- **Zed** x"),
    reviewOldZed(reviewOtherZed, "- **Alpha**\n- **Bravo**\n- **Zed** x", "- **Alpha**\n  - Zed**Bravo**\n- **Zed** x", "- **Alpha**\n  - **ZedBravo**\n- Zed x"),
    reviewOldZed(reviewSameZed, "- **Alpha**\n- **Zed** **Bravo**", "- **Alpha**\n  - **Zed** Zed**Bravo**", "- **Alpha**\n  - **Zed** **ZedBravo**"),
    reviewOldZed(reviewSameZed, "- **Alpha**\n- **Zed** **Bravo**", "- **Alpha**\n  - Zed **ZedBravo**", "- **Alpha**\n  - **Zed** **ZedBravo**"),
  ],
  ["typed-at-person-caret", "differs", "differs", "typed-at-person-caret", "differs"]
);
const testerC2 = (beforeKey: string, before: string, box: string, editor: string) =>
  classOf({ afterTyping: true, beforeKey, beforeTyping: { caret: before.indexOf("**Bravo"), text: before }, box, editor, key: "Tab", personCaret: { kept: true, where: "edge" }, typedAt: box.indexOf("Zed**Bravo"), typing: reviewZed });
want(
  "C2 (7) the tester's follow-up: another item's or an earlier strong Zed kept is named, and lost differs",
  [
    testerC2("- **Zed**\n- **Bravo**", "- **Zed**\n  - **Bravo**", "- **Zed**\n  - Zed**Bravo**", "- **Zed**\n  - **ZedBravo**"),
    testerC2("- **Zed**\n- **Bravo**", "- **Zed**\n  - **Bravo**", "- Zed\n  - Zed**Bravo**", "- **Zed**\n  - **ZedBravo**"),
    testerC2("- Alpha\n- **Zed** **Bravo**", "- Alpha\n  - **Zed** **Bravo**", "- Alpha\n  - **Zed** Zed**Bravo**", "- Alpha\n  - **Zed** **ZedBravo**"),
    testerC2("- Alpha\n- **Zed** **Bravo**", "- Alpha\n  - **Zed** **Bravo**", "- Alpha\n  - Zed Zed**Bravo**", "- Alpha\n  - **Zed** **ZedBravo**"),
  ],
  ["typed-at-person-caret", "differs", "typed-at-person-caret", "differs"]
);
const reviewC3 = (box: string) =>
  classOf({
    afterTyping: true,
    beforeTyping: { caret: 10, text: "- Alpha\n- \n  - Bravo\n- Charlie" },
    box,
    editor: "* Alpha\n* * Bravo\n* Charlie",
    typing: { ...reviewZed, words: "**Zed**" },
  });
want(
  "C3 the lost strong span alone is the editor's defect; an extra Zed in Alpha, Bravo or Charlie differs",
  [
    reviewC3("- Alpha\n- **Zed**\n  - Bravo\n- Charlie"),
    reviewC3("- ZedAlpha\n- **Zed**\n  - Bravo\n- Charlie"),
    reviewC3("- Alpha\n- **Zed**\n  - ZedBravo\n- Charlie"),
    reviewC3("- Alpha\n- \n  - Bravo\n- ZedCharlie"),
  ],
  ["editor-defect", "differs", "differs", "differs"]
);
const reviewC4Before = "- Alpha\n  - <https://x.y>\n- Charlie";
const reviewC4 = (address: string) =>
  classOf({
    afterTyping: true,
    beforeTyping: { caret: reviewC4Before.indexOf("<"), text: reviewC4Before },
    box: "- Alpha\n  - Zed<https://x.y>\n- Charlie",
    editor: `- Alpha\n  - [Zedhttps://x.y](${address})\n- Charlie`,
    key: "Tab",
    typing: reviewZed,
  });
want("C4 (6) the editor's link keeps its own address; another address differs", [reviewC4("https://x.y"), reviewC4("https://wrong.invalid")], [
  "typed-at-address-edge",
  "differs",
]);
// (6), reviewer F1: the run is the typed characters and the characters the link at the caret's
// edge held before typing; the editor's links there carry that link's own address, and the box
// keeps every character's marks from before typing, but at a bare address.
const reviewAddress = (before: string, box: string, editor: string) =>
  classOf({ afterTyping: true, beforeTyping: { caret: before.indexOf("<", before.indexOf("\n")), text: before }, box, editor, key: "Tab", typing: reviewZed });
want(
  "C4 (6) another link's address, the box's autolink taking the typed words, the editor's link over a neighbour, or another mark elsewhere differs; that mark kept is named",
  [
    reviewAddress("- <https://a.b>\n  - <https://x.y>\n- Charlie", "- <https://a.b>\n  - Zed<https://x.y>\n- Charlie", "- <https://a.b>\n  - [Zedhttps://x.y](https://a.b)\n- Charlie"),
    reviewAddress(reviewC4Before, "- Alpha\n  - <Zedhttps://x.y>\n- Charlie", "- Alpha\n  - [Zedhttps://x.y](https://x.y)\n- Charlie"),
    reviewAddress("- Alpha\n  - <https://x.y>foo\n- Charlie", "- Alpha\n  - Zed<https://x.y>foo\n- Charlie", "- Alpha\n  - [Zedhttps://x.yfoo](https://x.y)\n- Charlie"),
    reviewAddress("- Alpha\n  - <https://x.y> **b**\n- Charlie", "- Alpha\n  - Zed<https://x.y> **b**\n- Charlie", "- Alpha\n  - [Zedhttps://x.y](https://x.y) *b*\n- Charlie"),
    reviewAddress("- Alpha\n  - <https://x.y> **b**\n- Charlie", "- Alpha\n  - Zed<https://x.y> **b**\n- Charlie", "- Alpha\n  - [Zedhttps://x.y](https://x.y) **b**\n- Charlie"),
  ],
  ["differs", "differs", "differs", "differs", "typed-at-address-edge"]
);
const reviewC5 = (box: string, words = "Alpha", task = "") =>
  classOf({ beforeKey: `* ${task}${words}\n  *\n* Charlie`, box, editor: `* ${task}${words} \\*\n* Charlie`, key: "Shift-Tab" });
want(
  "C5 (2) the marker read as Alpha's word; Alpha's mark, a duplicate, the order, a dropped `!` or the task box changed differs",
  [
    reviewC5("* Alpha\n*\n* Charlie"),
    reviewC5("* **Alpha**\n*\n* Charlie"),
    reviewC5("* AlphaAlpha\n*\n* Charlie"),
    reviewC5("* Beta Alpha\n*\n* Charlie", "Alpha Beta"),
    reviewC5("* Alpha\n*\n* Charlie", "Alpha!"),
    reviewC5("* [x] Alpha\n*\n* Charlie", "Alpha", "[ ] "),
  ],
  ["tab-empty-under-words", "differs", "differs", "differs", "differs", "differs"]
);
const reviewC6Before = "- Alpha\n- Para\n\n  Tail\n- Bravo";
want(
  "C6 (3) needs an empty first paragraph: words typed before Para's words are no merge",
  classOf({
    afterTyping: true,
    beforeKey: "- Alpha\n  - Para\n\n    Tail\n- Bravo",
    beforeTyping: { caret: reviewC6Before.indexOf("Para"), text: reviewC6Before },
    box: "- Alpha\n- ZedPara\n  Tail\n- Bravo",
    editor: "- Alpha\n- ZedPara\n\n  Tail\n- Bravo",
    key: "Shift-Tab",
    typing: reviewZed,
  }) === "typed-after-blank-paragraph",
  false
);
// C7, spec v86: Shift+Tab moves the empty item to a new place, so the model writes its marker with
// one space (`movedEmptyMarkersAt`); a box that keeps the tab differs right after the key though
// GFM reads both alike, and words typed after that kept tab are no (4).
const reviewC7Before = "- Parent\n\n  -\t\n    - Charlie";
const reviewC7At = "- Parent\n\n-\t\n  - Charlie";
const reviewC7Plan = itemPlaces(reviewC7Before, parse(reviewC7Before), isReference);
const reviewC7Moved = movedEmptyMarkersAt(reviewC7Before, parse, reviewC7Plan, { from: { item: 1, name: "line-start" }, key: "Shift-Tab", scope: "caret" });
want("C7 the model writes the lifted empty marker with one space", reviewC7Moved, [{ line: 2, lines: 4, text: "- " }]);
want(
  "C7 right after the key: the model's one space is the same, the kept tab differs",
  [reviewC7At.replace("-\t", "- "), reviewC7At].map((box) =>
    classOf({ beforeKey: reviewC7Before, box, editor: "- Parent\n\n- \n  - Charlie", key: "Shift-Tab", movedEmptyMarkers: reviewC7Moved })),
  ["same", "differs"]
);
want(
  "C7 words typed after the kept tab of a moved empty marker are no (4)",
  classOf({
    afterTyping: true,
    beforeKey: reviewC7Before,
    beforeTyping: { caret: reviewC7At.indexOf("\t") + 1, text: reviewC7At },
    box: "- Parent\n\n-\tZed\n  - Charlie",
    editor: "- Parent\n\n- Zed\n  - Charlie",
    key: "Shift-Tab",
    movedEmptyMarkers: reviewC7Moved,
    typing: reviewZed,
  }) === "bare-marker-typed",
  false
);
// Reviewer F8: where the textarea has the plain move's lines, the whole moved empty-marker line is
// the model's bytes: the same marker one column in, with a tab or one space, differs though GFM
// reads Charlie one column further as the same child.
want(
  "C7 a moved empty marker at another indent differs, with its tab or with one space",
  [" -\t", " - "].map((line) =>
    classOf({ beforeKey: reviewC7Before, box: `- Parent\n\n${line}\n   - Charlie`, editor: "- Parent\n\n- \n  - Charlie", key: "Shift-Tab", movedEmptyMarkers: reviewC7Moved })),
  ["differs", "differs"]
);
// Model 4 F1: spec v86's one space on a moved empty marker of a line of two markers, per key; the
// newline key's lift on the inner empty item splits the line as Shift+Tab does. The model's bytes
// are the same; the line copied with no space after the marker, or with a tab, differs.
const chainPlan = planOf("bullet/dimensions/reviewer-item37/c-chain");
for (const [key, item] of [["Tab", 1], ["Shift-Tab", 2], ["Enter", 2]] as const) {
  const spec = chainPlan.specs.find((each) => each.key === key && each.scope === "caret" && each.from.item === item);
  assert.ok(spec !== undefined, `c-chain has ${key} on item ${item}`);
  const plain = plainMoveAt(chainPlan.spec.text, parse, chainPlan.items, spec);
  const moved = movedEmptyMarkersAt(chainPlan.spec.text, parse, chainPlan.items, spec);
  const padded = (padding: string) =>
    plain.split("\n").map((line, index) => (moved.some((each) => each.line === index) ? `${line.trimEnd()}${padding}` : line)).join("\n");
  want(
    `Model4 c-chain ${key} at ${placeLabel(spec)}: the plain move and the moved marker line; the model's bytes are the same, no space or a tab differs`,
    [plain, moved.map(({ line, text }) => [line, text]), ...[" ", "", "\t"].map((padding) => classOf({ beforeKey: chainPlan.spec.text, box: padded(padding), editor: plain, key, movedEmptyMarkers: moved }))],
    [key === "Tab" ? "- z\n  - - " : "- z\n-\n- ", key === "Tab" ? [[1, "  - - "]] : [[2, "- "]], "same", "differs", "differs"]
  );
}
const reviewC8 = (box: string) =>
  classOf({ beforeKey: "- Alpha\n- [ ] ", box, document: "- Alpha\n\n  - [ ] ", editor: "- Alpha\n\n  - ", key: "Tab", scope: "selection" });
want(
  "C8 (1) the box must hold the document's unchecked empty task: a checked or dropped box differs",
  [reviewC8("- Alpha\n\n  - [ ] "), reviewC8("- Alpha\n\n  - [x] "), reviewC8("- Alpha\n\n  - ")],
  ["box-only", "differs", "differs"]
);
// Reviewer F2: the box check runs before every named test, whether or not the readings are alike,
// and the named tests read the stored Markdown with the document's empty-task boxes put back. A box
// dropped under difference (2) differs; the same text with the box kept is (2).
const reviewTwoBefore = "- Alpha\n- \n- [ ] ";
const reviewTwo = (box: string) =>
  classOf({ beforeKey: reviewTwoBefore, box, document: "- Alpha\n\n  - \n- [ ] ", editor: "- Alpha\n\n  - \n- ", key: "Tab" });
want("C8 under difference (2): a dropped empty-task box differs, the kept box is (2)", [reviewTwo("- Alpha\n  -\n- "), reviewTwo("- Alpha\n  -\n- [ ] ")], [
  "differs",
  "tab-empty-under-words",
]);
// Reviewer F9: the typed words are told apart from a `Zed` the text held before by their place, so
// an editor that lost only the typed words, in a text that already holds `Zed`, is its defect, and
// one that lost the old `Zed` instead differs.
const oldZedBefore = "- Zed\n- \n- Bravo";
const oldZed = (editor: string) =>
  classOf({ afterTyping: true, beforeKey: oldZedBefore, beforeTyping: { caret: oldZedBefore.indexOf("\n- \n") + 3, text: oldZedBefore }, box: "- Zed\n- Zed\n- Bravo", editor, typing: reviewZed });
want("F9 in a text that holds Zed: the typed words alone lost is editor-defect, the old Zed lost differs", [oldZed("- Zed\n- \n- Bravo\n"), oldZed("- \n- Zed\n- Bravo\n")], [
  "editor-defect",
  "differs",
]);
// Model 4 F2: the moved empty marker is found by its line, whatever its number. A box that
// renumbers the lifted empty item keeps the one-space rule; a tab or no space after any number
// differs. Where GFM reads no item on the model's line (an empty marker right under words), the
// line is found the same way.
const numberLiftPlan = planOf("numbered/empty-child-middle");
const numberLiftSpec = numberLiftPlan.specs.find((each) => each.key === "Shift-Tab" && each.scope === "caret" && each.from.item === 2 && each.from.name === "line-start");
assert.ok(numberLiftSpec !== undefined, "numbered/empty-child-middle has Shift+Tab at item 2's line start");
const numberLiftPlain = "1. Alpha\n   1. Bravo\n2. \n   1. Charlie\n2. Delta";
const numberLiftMoved = movedEmptyMarkersAt(numberLiftPlan.spec.text, parse, numberLiftPlan.items, numberLiftSpec);
want("Model4 F2 the numbered lift's plain move and its moved empty marker", [plainMoveAt(numberLiftPlan.spec.text, parse, numberLiftPlan.items, numberLiftSpec), numberLiftMoved], [
  numberLiftPlain,
  [{ line: 2, lines: 5, text: "2. " }],
]);
want(
  "Model4 F2 a renumbered moved empty marker: one space is the same; a tab or no space after another number differs",
  ["3. ", "1. ", "3.\t", "1.\t", "3."].map((line) =>
    classOf({ beforeKey: numberLiftPlan.spec.text, box: numberLiftPlain.replace("\n2. \n", `\n${line}\n`), editor: numberLiftPlain, key: "Shift-Tab", movedEmptyMarkers: numberLiftMoved })),
  ["same", "same", "differs", "differs", "differs"]
);
const underWordsPlan = planOf("bullet/empty-middle");
const underWordsSpec = underWordsPlan.specs.find((each) => each.key === "Tab" && each.scope === "caret" && each.from.item === 1 && each.from.name === "line-start");
assert.ok(underWordsSpec !== undefined, "bullet/empty-middle has Tab at item 1's line start");
const underWordsMoved = movedEmptyMarkersAt(underWordsPlan.spec.text, parse, underWordsPlan.items, underWordsSpec);
want("Model4 F2 an empty marker GFM reads as no item is found by its line", underWordsMoved, [{ line: 1, lines: 3, text: "  - " }]);
want(
  "Model4 F2 that line: the model's one space is the same; a tab, no space or another indent differs",
  ["  - ", "  -\t", "  -", " - "].map((line) =>
    classOf({ beforeKey: underWordsPlan.spec.text, box: `- Alpha\n${line}\n- Bravo`, editor: "- Alpha\n  - \n- Bravo", key: "Tab", movedEmptyMarkers: underWordsMoved })),
  ["same", "differs", "differs", "differs"]
);
// Shift+Tab's v122 join covers the later siblings it puts under the lifted item: the adopted empty
// item writes its first paragraph on its marker line, as the box does.
const adoptedPlan = planOf("numbered/empty-line-paragraph-dot");
const adoptedSpec = adoptedPlan.specs.find((each) => each.key === "Shift-Tab" && each.scope === "caret" && each.from.item === 1 && each.from.name === "line-start");
assert.ok(adoptedSpec !== undefined, "numbered/empty-line-paragraph-dot has Shift+Tab at Alpha's line start");
want("Model4 F2 the adopted sibling's paragraph is joined on its marker line", [
  plainMoveAt(adoptedPlan.spec.text, parse, adoptedPlan.items, adoptedSpec).split("\n")[2],
  readBackRefusalAt(adoptedPlan.spec.text, parse, adoptedPlan.items, adoptedSpec),
], ["   1. more", undefined]);
// Model 4 F3: the newline key's new empty item takes the split item's blocks, so no blank line ends
// it before them, and its first list item goes on its marker line; a later outside block it would
// capture refuses.
const enterAt = (text: string, caret: number): KeySpec => {
  const items = adHoc(text).items;
  return { from: { item: items.findLastIndex((each) => each.lineStart <= caret), name: `at-${caret}` }, key: "Enter", scope: "caret" };
};
for (const row of [
  {
    name: "plain",
    before: "- A\n  1.\n\n  2. \n  3. C",
    caret: 10,
    after: "- A\n\n  1.\n\n  \n\n  3. C",
    afterCaret: 13,
    typed: "- A\n\n  1.\n\n  Zed\n\n  3. C",
    quote: false,
  },
  {
    name: "quoted",
    before: "> - A\n>   1.\n>\n>   2. \n>   3. C",
    caret: 15,
    after: "> - A\n>\n>   1.\n>\n>   \n>\n>   3. C",
    afterCaret: 21,
    typed: "> - A\n>\n>   1.\n>\n>   Zed\n>\n>   3. C",
    quote: true,
  },
] as const) {
  const plan = adHoc(row.before);
  const spec = enterAt(row.before, row.caret);
  const expected: readonly GfmItem[] = [["A", null, 1, null], ["", "A", 2, null], ["C", "A", 2, null]];
  const typedBlocks: readonly Block[] = [
    ...(row.quote ? [["blockquote", "", null, 0, 0, 0] as const] : []),
    ["paragraph", "Zed", "A", 1, row.quote ? 1 : 0, 2],
  ];
  want(`v23 O6 ${row.name}: only form 3 may follow the row's mandatory separators`, [
    newlineIntentAt(row.before, parse, plan.items, spec),
    plainNewlineAt(row.before, parse, plan.items, spec),
    readBackRefusalAt(row.before, parse, plan.items, spec),
    read(row.after),
    independentTypingAt(row.after, row.afterCaret, "Zed", parse),
    read(row.typed), readBlocks(row.typed),
  ], [{ operation: "O6", form: 3 }, { text: row.after, caret: row.afterCaret }, undefined, expected, row.typed, expected, typedBlocks]);
  const withoutPredecessor = row.after.replace(row.quote ? ">   1.\n" : "  1.\n", "");
  want(`v23 O6 ${row.name}: a missing predecessor is not the eligible-run blank`, sameItems(read(withoutPredecessor), expected), false);
}
const unrelatedRunRemoval = "- Parent\n  *\n- \n- Tail";
want("v23 O7 does not normalize an unrelated run held inside the preceding item", [
  newlineIntentAt(unrelatedRunRemoval, parse, adHoc(unrelatedRunRemoval).items, enterAt(unrelatedRunRemoval, 13)),
  plainNewlineAt(unrelatedRunRemoval, parse, adHoc(unrelatedRunRemoval).items, enterAt(unrelatedRunRemoval, 13)),
], [{ operation: "O7", form: 1 }, { text: "- Parent\n  *\n\n\n\n- Tail", caret: 14 }]);
const logicalEmptyHolder = "- a\n  - - \n  b\n  - - \n  b";
const logicalEmptyPlan = adHoc(logicalEmptyHolder);
const logicalOuter = logicalEmptyPlan.items.findIndex((item) => item.lineStart === 4);
assert.ok(logicalOuter !== -1, "the logical-empty holder has its own original line-start place");
// Plan v251: an empty item that holds a sublist, the box's empty outer holder of a line of two
// markers included, splits as O3 says, so its parent's later paragraph stays where it was and X2
// does not apply.
for (const spec of [
  enterAt(logicalEmptyHolder, 4),
  { key: "Enter", scope: "caret", from: { item: logicalOuter, name: "line-start" } } satisfies KeySpec,
]) {
  want(`v251 O3 at ${spec.from.name} splits the box's empty outer holder before its parent's later paragraph`, [
    newlineIntentAt(logicalEmptyHolder, parse, logicalEmptyPlan.items, spec),
    plainNewlineAt(logicalEmptyHolder, parse, logicalEmptyPlan.items, spec),
    readBackRefusalAt(logicalEmptyHolder, parse, logicalEmptyPlan.items, spec),
  ], [{ operation: "O3", form: 4 }, { text: "- a\n\n  - \n  - - \n  b\n\n  - - \n  b", caret: 14 }, undefined]);
}
for (const row of [
  {
    name: "plain",
    before: "- a\n\n  b\n  - - \n  c\n  - - \n  d",
    caret: 3,
    after: "- a\n\n- \n  b\n\n  - - \n  c\n\n  - - \n  d",
    afterCaret: 7,
    firstRun: "  b\n\n",
    secondRun: "  c\n\n",
    blocks: [["paragraph", "c", "b", 1, 0, 4], ["paragraph", "d", "b", 1, 0, 6]],
  },
  {
    name: "quoted",
    before: "> - a\n>\n>   b\n>   - - \n>   c\n>   - - \n>   d",
    caret: 5,
    after: "> - a\n>\n> - \n>   b\n>\n>   - - \n>   c\n>\n>   - - \n>   d",
    afterCaret: 12,
    firstRun: ">   b\n>\n",
    secondRun: ">   c\n>\n",
    blocks: [["blockquote", "", null, 0, 0, 0], ["paragraph", "c", "b", 1, 1, 4], ["paragraph", "d", "b", 1, 1, 6]],
  },
] as const) {
  const plan = adHoc(row.before);
  const spec = enterAt(row.before, row.caret);
  const items: readonly GfmItem[] = [["a", null, 1, null], ["b", null, 1, null], ["", "b", 2, null], ["", "", 3, null], ["", "b", 2, null], ["", "", 3, null]];
  want(`v24 O1 ${row.name}: form 3 writes one blank before each moved run`, [
    newlineIntentAt(row.before, parse, plan.items, spec),
    plainNewlineAt(row.before, parse, plan.items, spec),
    readBackRefusalAt(row.before, parse, plan.items, spec),
    read(row.after), readBlocks(row.after),
  ], [{ operation: "O1", form: 3 }, { text: row.after, caret: row.afterCaret }, undefined, items, row.blocks]);
  for (const [missing, blank] of [["first", row.firstRun], ["second", row.secondRun]] as const) {
    const without = row.after.replace(blank, blank.slice(0, blank.indexOf("\n") + 1));
    want(`v24 O1 ${row.name}: without the ${missing} run blank Dispatch absorbs that moved run`, sameItems(read(without), items), false);
  }
}
const alternatingWitness = "- a\n  - - \n  b\n  - - \n  b\n  - - \n  b";
const alternatingPlan = adHoc(alternatingWitness);
const alternatingSpec = enterAt(alternatingWitness, 3);
const alternatingAfter = "- a\n- \n  - - \n  b\n\n  - - \n  b\n\n  - - \n  b";
const alternatingV24 = "- a\n- \n\n  - - \n  b\n\n  - - \n  b\n\n  - - \n  b";
const alternatingItems: readonly GfmItem[] = [
  ["a", null, 1, null], ["", null, 1, null], ["", "", 2, null], ["", "", 3, null], ["", "", 2, null], ["", "", 3, null], ["", "", 2, null], ["", "", 3, null],
];
const alternatingRefusal = newlineFormRefusalAt(alternatingWitness, parse, alternatingPlan.items, alternatingSpec, {
  caret: 6, left: undefined, madeLine: 1, madeMarker: 0, markerLine: 1, oldLine: 0, oldMarker: 0,
  sources: [0, 0, undefined, 1, 2, undefined, 3, 4, undefined, 5, 6], text: alternatingV24,
});
want("v25 O1 alternating witness: no blank ends the new empty item before its first held run", [
  newlineIntentAt(alternatingWitness, parse, alternatingPlan.items, alternatingSpec),
  plainNewlineAt(alternatingWitness, parse, alternatingPlan.items, alternatingSpec),
  readBackRefusalAt(alternatingWitness, parse, alternatingPlan.items, alternatingSpec),
  read(alternatingAfter),
  sameItems(read(alternatingV24), alternatingItems),
  alternatingRefusal?.reason,
  alternatingRefusal !== undefined && alternatingRefusal.actual !== alternatingRefusal.expected,
], [{ operation: "O1", form: 3 }, { text: alternatingAfter, caret: 6 }, undefined, alternatingItems, false, "moved-item-not-preserved", true]);
const reachWitness = "1. A\n   1. \n      1. \n      2. C\n         1. D";
const reachPlan = adHoc(reachWitness);
const reachSpec = enterAt(reachWitness, 33);
const reachAfter = "1. A\n\n   1. \n      1. \n      2. C\n\n         1. \n         2. D";
const reachTyped = "1. A\n\n   1. \n      1. \n      2. C\n\n         1. Zed\n         2. D";
const reachItems: readonly GfmItem[] = [["A", null, 1, null], ["", "A", 2, null], ["", "", 3, null], ["C", "", 3, null], ["", "C", 4, null], ["D", "C", 4, null]];
const reachTypedItems: readonly GfmItem[] = [...reachItems.slice(0, 4), ["Zed", "C", 4, null], ["D", "C", 4, null]];
want("v26 O3 reach-through witness: A's paragraph before the key takes the run at 5 through 2. C to D's line, so form 4 is the first that passes", [
  read(reachWitness).map(([, parent, depth]) => [parent, depth]),
  newlineIntentAt(reachWitness, parse, reachPlan.items, reachSpec),
  plainNewlineAt(reachWitness, parse, reachPlan.items, reachSpec),
  readBackRefusalAt(reachWitness, parse, reachPlan.items, reachSpec),
  read(reachAfter), read(blankBeforeMarkerOnlyLines(reachAfter, parse)),
  independentTypingAt(reachAfter, 47, "Zed", parse),
  read(reachTyped), read(blankBeforeMarkerOnlyLines(reachTyped, parse)), readBlocks(reachTyped),
], [[[null, 1]], { operation: "O3", form: 4 }, { text: reachAfter, caret: 60 }, undefined, reachItems, reachItems, reachTyped, reachTypedItems, reachTypedItems, []]);
// v25's run selection stops at `2. C`, so it tries only the plain form and form 2, which is form 4
// without the reach-through line; form 3 alone has that line without form 2's.
const reachForm = (text: string, caret: number, sources: readonly (number | undefined)[], markerLine: number) => ({
  caret, left: { lifted: false, line: markerLine, marker: 9 }, madeLine: markerLine, madeMarker: 9, markerLine, oldLine: markerLine + 1, oldMarker: 9, sources, text,
});
want("v26 O3 reach-through controls: the plain form, form 2 and form 3 alone are refused, so no form passes without the rule", [
  reachForm("1. A\n   1. \n      1. \n      2. C\n         1. \n         2. D", 58, [0, 1, 2, 3, 4, 4], 4),
  reachForm("1. A\n   1. \n      1. \n      2. C\n\n         1. \n         2. D", 59, [0, 1, 2, 3, undefined, 4, 4], 5),
  reachForm("1. A\n\n   1. \n      1. \n      2. C\n         1. \n         2. D", 59, [0, undefined, 1, 2, 3, 4, 4], 5),
].map((form) => {
  const refusal = newlineFormRefusalAt(reachWitness, parse, reachPlan.items, reachSpec, form);
  return [refusal?.reason, refusal !== undefined && refusal.actual !== refusal.expected];
}), [["moved-item-not-preserved", true], ["moved-item-not-preserved", true], ["moved-item-not-preserved", true]]);
const blockBeforeWitness = "- A\n  1.\n  2. C\n\n  3. |";
const blockBeforePlan = adHoc(blockBeforeWitness);
const blockBeforeSpec = enterAt(blockBeforeWitness, 23);
const blockBeforeAfter = "- A\n\n  1.\n  2. C\n\n  3. |\n  4. ";
const blockBeforeTyped = "- A\n\n  1.\n  2. C\n\n  3. |\n  4. Zed";
const blockBeforeItems: readonly GfmItem[] = [["A", null, 1, null], ["", "A", 2, null], ["C", "A", 2, null], ["|", "A", 2, null], ["", "A", 2, null]];
const blockBeforeTypedItems: readonly GfmItem[] = [...blockBeforeItems.slice(0, 4), ["Zed", "A", 2, null]];
want("v28 O1 block-before witness: A's paragraph before the key takes the run at 4 through 2. C, the block just before the split item, so form 3 is the first that passes", [
  read(blockBeforeWitness).map(([, , depth]) => depth),
  newlineIntentAt(blockBeforeWitness, parse, blockBeforePlan.items, blockBeforeSpec),
  plainNewlineAt(blockBeforeWitness, parse, blockBeforePlan.items, blockBeforeSpec),
  readBackRefusalAt(blockBeforeWitness, parse, blockBeforePlan.items, blockBeforeSpec),
  read(blockBeforeAfter), read(blankBeforeMarkerOnlyLines(blockBeforeAfter, parse)),
  independentTypingAt(blockBeforeAfter, 30, "Zed", parse),
  read(blockBeforeTyped), read(blankBeforeMarkerOnlyLines(blockBeforeTyped, parse)), readBlocks(blockBeforeTyped),
], [[1, 2], { operation: "O1", form: 3 }, { text: blockBeforeAfter, caret: 30 }, undefined, blockBeforeItems, blockBeforeItems, blockBeforeTyped, blockBeforeTypedItems, blockBeforeTypedItems, []]);
// Without plan v214's places the run at 4 holds no place of this key, so only the plain form and
// form 2 are tried, and Dispatch then reads 2. C as A's words.
const blockBeforeForm = (text: string, caret: number, sources: readonly (number | undefined)[], markerLine: number) => ({
  caret, left: undefined, madeLine: markerLine, madeMarker: 2, markerLine, oldLine: 4, oldMarker: 2, sources, text,
});
want("v28 O1 block-before controls: the plain form and form 2, without the run's blank line, are refused", [
  blockBeforeForm("- A\n  1.\n  2. C\n\n  3. |\n  4. ", 29, [0, 1, 2, 3, 4, 4], 5),
  blockBeforeForm("- A\n  1.\n  2. C\n\n  3. |\n\n  4. ", 30, [0, 1, 2, 3, 4, undefined, 4], 6),
].map((form) => {
  const refusal = newlineFormRefusalAt(blockBeforeWitness, parse, blockBeforePlan.items, blockBeforeSpec, form);
  return [refusal?.reason, refusal !== undefined && refusal.actual !== refusal.expected];
}), [["moved-item-not-preserved", true], ["moved-item-not-preserved", true]]);
const holderWitness = "1. Alpha\n   1.  \n   2. Zed\n      1. Bravo\n2. Charlie\n";
const holderPlan = adHoc(holderWitness);
const holderSpec = enterAt(holderWitness, 27);
const holderAfter = "1. Alpha\n\n   1.  \n   2. Zed\n\n      1. \n      2. Bravo\n2. Charlie\n";
const holderTyped = "1. Alpha\n\n   1.  \n   2. Zed\n\n      1. Zed\n      2. Bravo\n2. Charlie\n";
const holderItems: readonly GfmItem[] = [
  ["Alpha", null, 1, null], ["", "Alpha", 2, null], ["Zed", "Alpha", 2, null], ["", "Zed", 3, null], ["Bravo", "Zed", 3, null], ["Charlie", null, 1, null],
];
const holderTypedItems: readonly GfmItem[] = [...holderItems.slice(0, 3), ["Zed", "Zed", 3, null], ...holderItems.slice(4)];
want("v28 O3 holder witness: Alpha's paragraph before the key takes the run at 9 through 2. Zed, the split item's holder, so form 4 is the first that passes", [
  read(holderWitness).map(([, , depth]) => depth),
  newlineIntentAt(holderWitness, parse, holderPlan.items, holderSpec),
  plainNewlineAt(holderWitness, parse, holderPlan.items, holderSpec),
  readBackRefusalAt(holderWitness, parse, holderPlan.items, holderSpec),
  read(holderAfter), read(blankBeforeMarkerOnlyLines(holderAfter, parse)),
  independentTypingAt(holderAfter, 38, "Zed", parse),
  read(holderTyped), read(blankBeforeMarkerOnlyLines(holderTyped, parse)), readBlocks(holderTyped),
], [[1, 2, 1], { operation: "O3", form: 4 }, { text: holderAfter, caret: 48 }, undefined, holderItems, holderItems, holderTyped, holderTypedItems, holderTypedItems, []]);
// Without plan v214's places the run at 9 holds no place of this key, so only the plain form and
// form 2 are tried, and Dispatch then reads Bravo under Alpha; form 3 alone leaves the new item
// and Bravo in Zed's words.
const holderForm = (text: string, caret: number, sources: readonly (number | undefined)[], markerLine: number) => ({
  caret, left: { lifted: false, line: markerLine, marker: 6 }, madeLine: markerLine, madeMarker: 6, markerLine, oldLine: markerLine + 1, oldMarker: 6, sources, text,
});
want("v28 O3 holder controls: the plain form and form 2, without the run's blank line, and form 3 alone are refused", [
  holderForm("1. Alpha\n   1.  \n   2. Zed\n      1. \n      2. Bravo\n2. Charlie\n", 46, [0, 1, 2, 3, 3, 4, 5], 3),
  holderForm("1. Alpha\n   1.  \n   2. Zed\n\n      1. \n      2. Bravo\n2. Charlie\n", 47, [0, 1, 2, undefined, 3, 3, 4, 5], 4),
  holderForm("1. Alpha\n\n   1.  \n   2. Zed\n      1. \n      2. Bravo\n2. Charlie\n", 47, [0, undefined, 1, 2, 3, 3, 4, 5], 4),
].map((form) => {
  const refusal = newlineFormRefusalAt(holderWitness, parse, holderPlan.items, holderSpec, form);
  return [refusal?.reason, refusal !== undefined && refusal.actual !== refusal.expected];
}), [["moved-item-not-preserved", true], ["moved-item-not-preserved", true], ["moved-item-not-preserved", true]]);
// Table v28's examples of the chained rule. The box reads a line of markers under an item's words
// as empty items and reads the text again after each such line (`boxMarkerLines`), so it reads
// every chain as items, also a chain that only its own reading puts under `b`; Dispatch reads some
// chains as words, before the key and after it.
const boxRead = (text: string) => read(boxReadingText(text, parse));
const chainItems: readonly GfmItem[] = [["", "a", 2, null], ["", "", 3, null], ["", "", 3, null], ["", "", 4, null]];
const chainedOne = "- a\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n- Last x";
const chainedOnePlan = adHoc(chainedOne);
const chainedOneSpec = enterAt(chainedOne, 11);
const chainedOneAfter = "- a\n\n  - - \n    1. \n    2. 1.\n  b\n\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n- Last x";
const chainedOneTyped = "- a\n\n  - - \n    1. \n    2. Zed\n\n       1.\n  b\n\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n- Last x";
const chainedOneSplit: readonly GfmItem[] = [["", "a", 2, null], ["", "", 3, null], ["", "", 3, null], ["", "", 3, null], ["", "", 4, null]];
const chainedOneTypedSplit: readonly GfmItem[] = [...chainedOneSplit.slice(0, 3), ["Zed", "", 3, null], ["", "Zed", 4, null]];
const chainedOneWords: readonly GfmItem[] = [["-", "a", 2, null], ["1.\nb", "-", 3, null]];
const first: GfmItem = ["a", null, 1, null];
const last: GfmItem = ["Last x", null, 1, null];
want("v28 O3 V1 chained witness: Dispatch takes the first b into chain 1's words and chain 2 stands directly under it, so form 3 gives chain 2 a blank line too", [
  read(chainedOne).map(([, , depth]) => depth),
  [...boxMarkerLines(chainedOne, parse).keys()],
  newlineIntentAt(chainedOne, parse, chainedOnePlan.items, chainedOneSpec),
  plainNewlineAt(chainedOne, parse, chainedOnePlan.items, chainedOneSpec),
  readBackRefusalAt(chainedOne, parse, chainedOnePlan.items, chainedOneSpec),
  read(chainedOneAfter), boxRead(chainedOneAfter),
  independentTypingAt(chainedOneAfter, 27, "Zed", parse),
  read(chainedOneTyped), boxRead(chainedOneTyped), readBlocks(chainedOneTyped),
], [
  [1, 2, 3, 2, 3, 3, 4, 2, 3, 2, 3, 3, 4, 1],
  [1, 4, 7, 10],
  { operation: "O3", form: 3 },
  { text: chainedOneAfter, caret: 27 },
  undefined,
  [first, ...chainedOneSplit, ...chainItems, ...chainedOneWords, ...chainItems, last],
  [first, ...chainedOneSplit, ...chainItems, ...chainItems, ...chainItems, last],
  chainedOneTyped,
  [first, ...chainedOneTypedSplit, ...chainItems, ...chainedOneWords, ...chainItems, last],
  [first, ...chainedOneTypedSplit, ...chainItems, ...chainItems, ...chainItems, last],
  [["paragraph", "b", "a", 1, 0, 6], ["paragraph", "b", "a", 1, 0, 10], ["paragraph", "b", "a", 1, 0, 16]],
]);
// Without the chained rule (`formRunLines`' `under`) form 3 has only the blank line before chain 1,
// and Dispatch then reads chain 2's inner marker as its outer item's words.
const chainedForm = (text: string, caret: number, sources: readonly (number | undefined)[], madeLine: number, marker: number) => ({
  caret, left: undefined, madeLine, madeMarker: marker, markerLine: madeLine, oldLine: madeLine + 1, oldMarker: marker, sources, text,
});
want("v28 O3 V1 chained control: form 3 without the blank line before chain 2 is refused", [
  chainedForm("- a\n\n  - - \n    1. \n    2. 1.\n  b\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n- Last x", 27,
    [0, undefined, 1, 2, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13], 3, 4),
].map((form) => {
  const refusal = newlineFormRefusalAt(chainedOne, parse, chainedOnePlan.items, chainedOneSpec, form);
  return [refusal?.reason, refusal !== undefined && refusal.actual !== refusal.expected];
}), [["outside-block-changed", true]]);
const chainedSeven = "- a\n  - - \n  b\n  1.\n  - - \n  b\n  1.\n  - - \n  b\n  1.\n  - - \n  b\n  1.";
const chainedSevenPlan = adHoc(chainedSeven);
const chainedSevenSpec = enterAt(chainedSeven, 36);
const chainedSevenAfter = "- a\n  - - \n  b\n  1.\n  - - \n  b\n\n  1.\n  - \n  - - \n  b\n\n  1.\n  - - \n  b\n  1.";
const chainedSevenTyped = "- a\n  - - \n  b\n  1.\n  - - \n  b\n\n  1.\n  - \n  - Zed\n\n    - \n  b\n\n  1.\n  - - \n  b\n  1.";
const empty: GfmItem = ["", "a", 2, null];
const inner: GfmItem = ["", "", 3, null];
const chainedSevenItems: readonly GfmItem[] = [first, ["-\nb", "a", 2, null], empty, empty, inner, empty, empty, empty, inner, empty, empty, inner];
const chainedSevenBox: readonly GfmItem[] = [first, empty, inner, empty, empty, inner, empty, empty, empty, inner, empty, empty, inner, empty];
const typedOuter: readonly GfmItem[] = [["Zed", "a", 2, null], ["", "Zed", 3, null]];
want("v28 O3 V7 chained witness: the run 1. at 31 stands just before item 38 and Dispatch takes the b at 43 into item 38's words, so form 3 gives the run 1. at 47 a blank line too", [
  read(chainedSeven).map(([, , depth]) => depth),
  [...boxMarkerLines(chainedSeven, parse).keys()],
  newlineIntentAt(chainedSeven, parse, chainedSevenPlan.items, chainedSevenSpec),
  plainNewlineAt(chainedSeven, parse, chainedSevenPlan.items, chainedSevenSpec),
  readBackRefusalAt(chainedSeven, parse, chainedSevenPlan.items, chainedSevenSpec),
  read(chainedSevenAfter), boxRead(chainedSevenAfter),
  independentTypingAt(chainedSevenAfter, 46, "Zed", parse),
  read(chainedSevenTyped), boxRead(chainedSevenTyped), readBlocks(chainedSevenTyped),
], [
  [1, 2, 2, 2, 3, 2, 2, 2, 3],
  [1, 3, 6, 9, 12],
  { operation: "O3", form: 3 },
  { text: chainedSevenAfter, caret: 46 },
  undefined,
  chainedSevenItems,
  chainedSevenBox,
  chainedSevenTyped,
  [...chainedSevenItems.slice(0, 7), ...typedOuter, ...chainedSevenItems.slice(9)],
  [...chainedSevenBox.slice(0, 8), ...typedOuter, ...chainedSevenBox.slice(10)],
  [["paragraph", "b", "a", 1, 0, 5], ["paragraph", "b", "a", 1, 0, 9], ["paragraph", "b\n1.", "a", 1, 0, 12]],
]);
// Without the chained rule form 3 has only the blank line before the run at 31, and Dispatch then
// takes the run at 47 into item 38's words.
want("v28 O3 V7 chained control: form 3 without the blank line before the run at 47 is refused", [
  chainedForm("- a\n  - - \n  b\n  1.\n  - - \n  b\n\n  1.\n  - \n  - - \n  b\n  1.\n  - - \n  b\n  1.", 46,
    [0, 1, 2, 3, 4, 5, undefined, 6, 7, 7, 8, 9, 10, 11, 12], 8, 2),
].map((form) => {
  const refusal = newlineFormRefusalAt(chainedSeven, parse, chainedSevenPlan.items, chainedSevenSpec, form);
  return [refusal?.reason, refusal !== undefined && refusal.actual !== refusal.expected];
}), [["outside-block-changed", true]]);
const untouchedQuoteRun = "- a\n\n  > B\n  >   *\n  >     - C";
want("v24 a moved quote keeps its untouched internal run in the passing plain form", [
  newlineIntentAt(untouchedQuoteRun, parse, adHoc(untouchedQuoteRun).items, enterAt(untouchedQuoteRun, 3)),
  plainNewlineAt(untouchedQuoteRun, parse, adHoc(untouchedQuoteRun).items, enterAt(untouchedQuoteRun, 3)),
], [{ operation: "O1", form: 1 }, { text: "- a\n\n- \n  > B\n  >   *\n  >     - C", caret: 7 }]);
const ordinaryTwoMarkers = "- - Bravo";
want("an ordinary two-marker line with real words still splits as O3", [
  newlineIntentAt(ordinaryTwoMarkers, parse, adHoc(ordinaryTwoMarkers).items, enterAt(ordinaryTwoMarkers, 4)),
  plainNewlineAt(ordinaryTwoMarkers, parse, adHoc(ordinaryTwoMarkers).items, enterAt(ordinaryTwoMarkers, 4)),
], [{ operation: "O3", form: 1 }, { text: "- - \n  - Bravo", caret: 9 }]);
// One witness of each case of the key sweep (33,835 Enter keys, tools 49e2032f) that the analysts
// decided against the model, with the result intent tables v32 and v33 require, and of each group
// of census set 2's newline keys that tables v36 to v38 decide (plans v233 to v238).
const alternatingChains = "- - a\n  - - \n    - -\n  a\n  a\n      -\n  - - \n    - -\n  a\n  a\n      -\n  - - \n    - -\n  a\n  a\n      -\n- end 8ae57144-c018-4a7c-af0e-454ec738a79b";
const heldCodeQuote = "- a\n  -\n\n      code\n  - > - \n    > - b";
const heldCodeParagraph = "   - a\n      - 1.\n    -\n       code\n   1)\n\t- 1.\n   1. a\n  # h";
for (const [name, text, caret, operation, form, after, afterCaret] of [
  ["B-C a tab after a moved line's marker is written as spaces", "9. a\n   -\tb\n\n\t\t```\n\t\tcode\n\t\t```", 0, "O3", 1, "9. \n10. a\n    -    b\n\n         ```\n         code\n         ```", 8],
  ["B-D a moved empty item's tab after its marker becomes one space", "9. a\n\n   -\t\n     kid", 0, "O3", 1, "9. \n10. a\n\n    - \n      kid", 8],
  ["B-E a tab after a moved quote's > is written as spaces", "9. a\n   >\tb\n   >\n   >\tkid", 0, "O3", 1, "9. \n10. a\n    >    b\n    >\n    >    kid", 8],
  ["B-F the caret, not the place's item, picks the item of a tab-indented two-marker line", "- A\n\t1. -", 9, "O5", 3, "- A\n\n\t1.\n    1. ", 16],
  ["C-1 a split before strong words puts the caret past the opener", "- Alpha **Bold text**\n  - Bravo\n- Charlie", 8, "O2", 1, "- Alpha \n- **Bold text**\n  - Bravo\n- Charlie", 13],
  ["C-2 a split before an inline link puts the caret past its bracket", "- Alpha [link text](https://example.com)\n  - Bravo\n- Charlie", 8, "O2", 1, "- Alpha \n- [link text](https://example.com)\n  - Bravo\n- Charlie", 12],
  ["C-3 a split before a full reference puts the caret past its bracket", "- Alpha [ref text][r]\n  - Bravo\n- Charlie\n\n[r]: https://example.com", 8, "O2", 1, "- Alpha \n- [ref text][r]\n  - Bravo\n- Charlie\n\n[r]: https://example.com", 12],
  ["C-4 a no-break space at a split inside strong words stays a word", "- Alpha **Bold\u00a0text**\n  - Bravo\n- Charlie", 14, "O2", 1, "- Alpha **Bold**\n- \u00a0**text**\n  - Bravo\n- Charlie", 19],
  ["C-5 a caret at the end of an empty marker line before a collapsed reference", "- Alpha\n- [Bold\n  text][]\n- Charlie\n\n[Bold text]: https://x.y", 15, "O3", 1, "- Alpha\n- \n- [Bold\n  text][]\n- Charlie\n\n[Bold text]: https://x.y", 13],
  ["C-6 a split inside a code span inside a link", "1. Alpha\n2. [`co\n   de`](https://x.y)\n3. Charlie", 21, "O2", 1, "1. Alpha\n2. [`co\n   d`](https://x.y)\n3. [`e`](https://x.y)\n3. Charlie", 41],
  ["C-7 (plan v251) a caret before the inner marker splits the outer item, which holds the chain", "- A\n  - -\n    2. C", 4, "O3", 2, "- A\n\n  - \n  - -\n    2. C", 14],
  ["D-2 O7 writes the emptied quote line with its space", "- Alpha\n> - ", 12, "O7", 1, "- Alpha\n>\n> ", 12],
  ["D-3 a moved empty marker gets one space where the number gains a digit", "9. a\n\n   -   \n     kid", 0, "O3", 1, "9. \n10. a\n\n    - \n      kid", 8],
  ["D-4a a lazy line in a moved sublist keeps its bytes", "- Alpha\n  - Bravo\n  - Charlie\nLazy\n- Delta", 7, "O1", 1, "- Alpha\n- \n  - Bravo\n  - Charlie\nLazy\n- Delta", 10],
  ["D-4b a lazy line after a moved line keeps its bytes", "- Alpha\n- Bravo\n  Indented\nLazy\n- Charlie", 15, "O2", 1, "- Alpha\n- Bravo\n- \n  Indented\nLazy\n- Charlie", 18],
  ["D-4c a lazy line under a number that gains a digit keeps its bytes", "9. Alpha\nLazy\n10. Bravo\n    Indented\n11. Charlie", 0, "O3", 1, "9. \n10. Alpha\nLazy\n10. Bravo\n    Indented\n11. Charlie", 8],
  ["P-digit the split item's line takes one padding space fewer where its number gains a digit", "9.   ab\n\n    code", 0, "O3", 1, "9. \n10.  ab\n\n    code", 9],
  ["P-digit the same from inside the marker", "9.   ab\n\n    code", 1, "O3", 1, "9. \n10.  ab\n\n    code", 9],
  ["P-digit the same at the words' start", "9.   ab\n\n    code", 5, "O3", 1, "9. \n10.  ab\n\n    code", 9],
  ["E words that open under an empty marker line join the new item's marker", "- Zero\n  - Alpha\n  - \n    more\n    even\n- Bravo", 21, "O3", 1, "- Zero\n  - Alpha\n  - \n  - more\n    even\n- Bravo", 26],
  ["E1 a task whose box ends its marker line keeps its box under a new empty task", "- z\n- [ ]\n  more", 9, "O3", 1, "- z\n- [ ] \n- [ ]\n  more", 19],
  ["v34 a task whose box ends its marker line, its words on the next line, splits before them as one task", "- [x]\n  words", 0, "O3", 1, "- [ ] \n- [x]\n  words", 15],
  ["F-1 an HTML tag that opens the new item's words takes an empty link before it", "- Alpha <kbd>Ctrl</kbd>\n  - Bravo\n- Charlie", 17, "O2", 1, "- Alpha <kbd>Ctrl\n- []()</kbd>\n  - Bravo\n- Charlie", 20],
  ["F-2 a trailing no-break space is a word, so the key splits before it", "- Alpha Alpha\u00a0\n  - Bravo\n- Charlie", 13, "O2", 1, "- Alpha Alpha\n- \u00a0\n  - Bravo\n- Charlie", 16],
  ["F-3 a hard break inside a link stays inside it", "- Alpha\n- [Bold\\\n  text](https://x.y)\n- Charlie", 19, "O2", 1, "- Alpha\n- [Bold\\\n  ](https://x.y)\n- [text](https://x.y)\n- Charlie", 37],
  ["F-5 a directive start that opens the new item's words is escaped", "- Alpha :::note Bravo\n- Charlie", 7, "O2", 1, "- Alpha\n-  \\:::note Bravo\n- Charlie", 10],
  ["F-6 a code span after a new task's box keeps its backticks", "- [ ] Alpha ```js\n  Bravo```\n- [x] Charlie", 17, "O2", 1, "- [ ] Alpha \n- [ ] ```js\n  Bravo```\n- [x] Charlie", 19],
  ["F-7 a split at a line start inside a linked code span", "1. Alpha\n2. [`co\n   de`](https://x.y)\n3. Charlie", 20, "O2", 1, "1. Alpha\n2. [`co\n   `](https://x.y)\n3. [`de`](https://x.y)\n3. Charlie", 40],
  ["F-8 words under an empty marker line join the new item's marker", "- Zero\n- \n  more\n  even\n- Bravo", 9, "O3", 1, "- Zero\n- \n- more\n  even\n- Bravo", 12],
  ["F-9 (plan v251) the inner item of an indented two-marker line, which holds Bravo, splits", "- Alpha\n  - - \n      - Bravo", 14, "O3", 2, "- Alpha\n\n  - - \n    - \n      - Bravo", 22],
  ["v251 F3: the inner item of a line of two stars, which holds Bravo, splits", "* Alpha\n  * * \n      * Bravo", 14, "O3", 2, "* Alpha\n\n  * * \n    * \n      * Bravo", 22],
  ["v251 F3: the inner item of a line of two numbers, which holds Bravo, splits and counts on", "1. Alpha\n   1. 1. \n         1. Bravo", 18, "O3", 2, "1. Alpha\n\n   1. 1. \n      2. \n         1. Bravo", 29],
  ...[8, 10, 12].map((caret) => [
    `v251 plan v220's shape at ${caret}: the outer item, which holds the inner item and Bravo, splits, the caret right after its marker`,
    "- Alpha\n  - - \n    - Bravo", caret, "O3", 2, "- Alpha\n\n  - \n  - - \n    - Bravo", 18,
  ] as const),
  ...[8, 10, 12].map((caret) => [
    `v251 plan v220's F3 shape at ${caret}: the outer item, which holds the inner item that holds Bravo, splits, the caret right after its marker`,
    "- Alpha\n  - - \n      - Bravo", caret, "O3", 2, "- Alpha\n\n  - \n  - - \n      - Bravo", 18,
  ] as const),
  ["v251 control: a difference-(2) empty item that holds nothing still lifts (O5)", "- Alpha\n  - \n- Charlie", 12, "O5", 1, "- Alpha\n- \n- Charlie", 10],
  ["v251 control: an ordinary empty last item that holds nothing still lifts (O5)", "- A\n  - b\n  - ", 13, "O5", 1, "- A\n  - b\n- ", 12],
  ["G-A a quote whose first line is empty moves under the new item", "9. a\n\n   > \n   > kid", 4, "O1", 1, "9. a\n\n10. \n    > \n    > kid", 10],
  ["G-B a moved tab after a marker before indented code", "9. a\n   -\tb\n\n\t\t    code", 0, "O3", 1, "9. \n10. a\n    -    b\n\n             code", 8],
  ["G-C1 code spans read as CommonMark reads them", "- Alpha ```js\n  `b` ``c`` Bravo```\n- Charlie", 7, "O2", 1, "- Alpha\n-  ```js `b` ``c`` Bravo```\n- Charlie", 10],
  ["v252 a split before the blank in front of a code span that goes on puts the span on its first line, its fence kept", "- Alpha ```js\n  Bravo```\n- Charlie", 7, "O2", 1, "- Alpha\n-  ```js Bravo```\n- Charlie", 10],
  ["v252 the same with a one-backtick span in a quote", "> - Alpha `js\n>   Bravo`\n> - Charlie", 9, "O2", 1, "> - Alpha\n> -  `js Bravo`\n> - Charlie", 14],
  ["v252 the same in a numbered list, a span over three lines after words", "1. Alpha x `a\n   b\n   c` d\n2. Charlie", 8, "O2", 1, "1. Alpha\n2.  x `a b c` d\n2. Charlie", 12],
  ["v252 control: a split after the blank keeps no blank as padding, so the span keeps its line ending", "- Alpha ```js\n  Bravo```\n- Charlie", 8, "O2", 1, "- Alpha \n- `js\n  Bravo`\n- Charlie", 11],
  ["G-C2 a split at a code span's nearer edge moves the whole span", "- Alpha ```js\n  `b` ``c`` Bravo```\n- Charlie", 13, "O2", 1, "- Alpha \n- ```js `b` ``c`` Bravo```\n- Charlie", 11],
  ["G-C3 a short code span closes on the caret's line", "- a ```x\n   y``` z", 12, "O2", 1, "- a ```x  ```\n- ```y``` z", 16],
  ["G-C3 a caret before a continuation line's extra code column leaves the column to the right span", "- a ```x\n   y``` z", 11, "O2", 1, "- a ```x ```\n- ``` y``` z", 15],
  ["G-C3 a caret in the structural indent stands right after the code's line ending", "- a ```x\n   y``` z", 9, "O2", 1, "- a ```x ```\n- ``` y``` z", 15],
  ["G-C3 a tab past the content column goes to the right span whole", "- a ```x\n  \ty``` z", 11, "O2", 1, "- a ```x ```\n- ```\ty``` z", 15],
  ["G-C3 the extra column of a quoted line", "> - a ```x\n>    y``` z", 15, "O2", 1, "> - a ```x ```\n> - ``` y``` z", 19],
  ["G-D1 marks close at the line end and open on the line after", "- Alpha\n- [Bold\n  text](https://x.y)\n- Charlie", 15, "O2", 1, "- Alpha\n- [Bold](https://x.y)\n- \n  [text](https://x.y)\n- Charlie", 32],
  ["G-D2 a line of link closing syntax after the caret", "- Alpha\n- [Bold\n](https://x.y)\n- Charlie", 16, "O1", 1, "- Alpha\n- [Bold\n](https://x.y)\n- \n- Charlie", 33],
  ["G-D3 a link destination's title line after the caret", "- Alpha\n- [Docs](https://x.y\n  \"Guide\")\n- Charlie", 28, "O1", 1, "- Alpha\n- [Docs](https://x.y\n  \"Guide\")\n- \n- Charlie", 42],
  ["G-D4 the line break at a split inside a link stays in its brackets", "- Alpha\n- [Bold\n](https://x.y)\n- Charlie", 15, "O2", 1, "- Alpha\n- [Bold](https://x.y)\n- [ ](https://x.y)\n- Charlie", 33],
  ["G-D4 an ordinary space at a split inside a link goes with the right part", "- Alpha [link text](https://x.y)\n- Charlie", 13, "O2", 1, "- Alpha [link](https://x.y)\n- [ text](https://x.y)\n- Charlie", 31],
  ["G-D4 an ordinary space at a split inside a link stays with the left part", "- Alpha [link text](https://x.y)\n- Charlie", 14, "O2", 1, "- Alpha [link ](https://x.y)\n- [text](https://x.y)\n- Charlie", 32],
  ["G-D4 the table's no-break spaces stay in the link's brackets", "- Alpha\n- [Bold\u00a0\n  \u00a0more](https://x.y)\n- Charlie", 16, "O2", 1, "- Alpha\n- [Bold\u00a0](https://x.y)\n- \n  [\u00a0more](https://x.y)\n- Charlie", 33],
  ["G-D5 a caret after a hard break takes the break's later edge", "- Alpha\n- [Bold\\\n  text](https://x.y)\n- Charlie", 16, "O2", 1, "- Alpha\n- [Bold\\\n  ](https://x.y)\n- [text](https://x.y)\n- Charlie", 37],
  ["G-E1 a task's box line with words on the lines under it", "- [ ] Zero\n  - [ ] Alpha\n  - [x] \n    more\n    even\n- [x] Bravo", 33, "O3", 1, "- [ ] Zero\n  - [ ] Alpha\n  - [ ] \n  - [x] \n    more\n    even\n- [x] Bravo", 47],
  ["G-E2 a split inside the words under a task's box line", "- [ ] Zero\n  - [ ] Alpha\n  - [x] \n    more\n    even\n- [x] Bravo", 40, "O2", 1, "- [ ] Zero\n  - [ ] Alpha\n  - [x] \n    mo\n  - [ ] re\n    even\n- [x] Bravo", 49],
  ["G-F1 a lazy + under a task's words follows the new empty task", "- [ ] Alpha\n  +\n- [x] Charlie", 11, "O1", 1, "- [ ] Alpha\n- [ ] \n  +\n- [x] Charlie", 18],
  ["G-F1 a lazy 2. under a task's words follows the new empty task", "- [ ] Alpha\n  2.\n- [x] Charlie", 11, "O1", 1, "- [ ] Alpha\n- [ ] \n  2.\n- [x] Charlie", 18],
  ["G-F2 a lone - stays the new empty task's underline", "- [ ] Alpha\n  -\n- [x] Charlie", 11, "O1", 1, "- [ ] Alpha\n- [ ] \n  -\n- [x] Charlie", 18],
  ["G-F3 form 3 after a task whose own dash underlines it", "- [ ] Alpha\n  -\n- [x] Charlie", 29, "O1", 3, "- [ ] Alpha\n\n  -\n- [x] Charlie\n- [ ] ", 37],
  ["G-G a lazy > that the split leaves opening a line is escaped", "-    ab\n    > kid", 7, "O2", 1, "-    ab\n- \n  \\> kid", 10],
  ["H-1 a caret at the line start of a two-marker line splits the outer item", "- Alpha\n- - Bravo\n- Charlie", 8, "O3", 1, "- Alpha\n- \n- - Bravo\n- Charlie", 13],
  ["H-4 a lifted bare box gets its space", "- [ ] Alpha\n  - [x] Bravo\n  - [ ]\n- [x] Charlie", 33, "O5", 1, "- [ ] Alpha\n  - [x] Bravo\n- [ ] \n- [x] Charlie", 32],
  ["H-5 (plan v251) a caret before the inner marker splits the outer item, which holds the chain and indented code", "- A\n  - -\n\n        code\n    - C", 4, "O3", 2, "- A\n\n  - \n  - -\n\n        code\n    - C", 14],
  ["gap 3: an O1 before a difference-(2) run that is not its own", "- a\n\n  b\n  - - \n  c\n  2. d", 3, "O1", 3, "- a\n\n- \n  b\n\n  - - \n  c\n  2. d", 7],
  ["gap 3: a split before a lazy 2. escapes it", "- a\n\n  b\n  - - \n  c\n  2. d", 21, "O2", 1, "- a\n\n  b\n  - - \n  c\n- 2\\. d", 22],
  ["gap 3: a split after a lazy 2. escapes it", "- a\n\n  b\n  - - \n  c\n  2. d", 25, "O2", 1, "- a\n\n  b\n  - - \n  c\n  2\\. \n- d", 29],
  ["v33 a bullet's line keeps its tab under the new empty item", "-\tAlpha", 0, "O3", 1, "- \n-\tAlpha", 5],
  ["v33 a number's line keeps its tab and counts on", "1.\tAlpha", 0, "O3", 1, "1. \n2.\tAlpha", 7],
  ["v33 a task's line keeps its tab under the new empty task", "-\t[ ] b\n\n\t    code", 0, "O3", 1, "- [ ] \n-\t[ ] b\n\n\t    code", 13],
  ["v33 a quoted item's line keeps the tab after its >", ">\t- z\n>\t- b", 0, "O3", 1, ">   - \n>\t- z\n>\t- b", 11],
  ["v33 a tab-indented item's line keeps its indent", "- a\n- b\n  \t- c", 8, "O3", 2, "- a\n- b\n\n    - \n  \t- c", 21],
  ["v33 control: an inner item's words leave the outer marker's line, written with spaces", "- -\tBravo", 4, "O3", 1, "- - \n  - Bravo", 9],
  ["v33 the new empty inner item after an outer marker gets one space, not the inner marker's tab", "- z\n- a\n  - -\tb\n\n\t\t    code", 13, "O3", 2, "- z\n- a\n\n  - - \n    -   b\n\n\t\t    code", 24],
  ["control: a quote between two markers ends the two markers, so a line start is the inner item's", "para\n- > - b", 5, "O3", 2, "para\n\n- > - \n  > - b", 19],
  ["v39 line 54: a sublist joins the new marker line where that form passes every check, each item at the new content column", "- Zed\n\n    2. Kid\n   3. Next\n- Charlie", 5, "O1", 1, "- Zed\n\n- 2. Kid\n  3. Next\n- Charlie", 9],
  ["v39 line 54: a sublist indented with a tab joins at the new content column", "- Alpha\n\n\t- \n\t- Bravo\n- Charlie", 7, "O1", 1, "- Alpha\n\n- - \n  - Bravo\n- Charlie", 11],
  ["v39 line 54: a joined item's own lines move with its marker", "-  Zed\n\n      2. Kid\n         - Deep\n- Charlie", 6, "O1", 1, "-  Zed\n\n- 2. Kid\n     - Deep\n- Charlie", 10],
  ["v39 line 54: where the join fails a check, the new marker takes a line of its own above the moved sublist", "* a\n*  b\n\n\n     - \n         - [ ] t\n      <div>\n- [ ] t", 8, "O1", 1, "* a\n*  b\n\n\n* \n    - \n        - [ ] t\n     <div>\n- [ ] t", 13],
  ["v36 line 12: a marker line under a quoted item's words and a lazy line is an empty item", ">   1.\n> a\n  > - a\n    - -\n>   -\n> 1.\n  > - a\n    [ ]\n>   -\n> - -", 18, "O2", 3, ">   1.\n> a\n  > - a\n  > - \n  >   \\- -\n>\n>   -\n> 1.\n  > - a\n    [ ]\n>   -\n> - -", 25],
  ["a lazy line outside the split item's quote opens the new item's words inside it", "> - a\nb", 5, "O2", 1, "> - a\n> - \n>   b", 10],
  ["a lazy marker line outside the split item's quote is escaped inside it", "> - a\n    - -", 5, "O2", 1, "> - a\n> - \n>   \\- -", 10],
  ["v36 line 27: check 2 skips the block before the new item that Dispatch read in held-open code", heldCodeQuote, 35, "O3", 2, "- a\n  -\n\n      code\n  - > - \n    >\n    > - \n    > - b", 52],
  ["v36 line 27: the split at the end of the words after that block", heldCodeQuote, 38, "O1", 1, "- a\n  -\n\n      code\n  - > - \n    > - b\n    > - ", 47],
  ["v36 line 27: the block before the split item is a paragraph that Dispatch reads as an item and code", heldCodeParagraph, 51, "O3", 2, "   - a\n      - 1.\n    -\n       code\n   1)\n\t- 1.\n\n   1. \n   2. a\n  # h", 62],
  ["v36 line 37: form 3 puts a blank line before the marker line that a lift leaves under words", "- Parent\n- First\n  - - [ ] \n  - Tail", 23, "O5", 3, "- Parent\n- First\n\n  -\n  - [ ] \n  - Tail", 30],
  ["v36 line 12: a split at the start of alternating chains leaves their markers unescaped", alternatingChains, 0, "O3", 1, `- \n${alternatingChains}`, 5],
  ["v36 line 12: a split before the paragraph after the first chain gives each later chain a blank line", alternatingChains, 23, "O2", 3, "- - a\n  - - \n    - -\n- a\n  a\n      -\n\n  - - \n    - -\n  a\n  a\n      -\n\n  - - \n    - -\n  a\n  a\n      -\n- end 8ae57144-c018-4a7c-af0e-454ec738a79b", 23],
  ["v36 line 12: a split before the paragraph after the second chain gives that chain and the later one a blank line", alternatingChains, 54, "O2", 3, "- - a\n  - - \n    - -\n  a\n  a\n      -\n\n  - - \n    - -\n- a\n  a\n      -\n\n  - - \n    - -\n  a\n  a\n      -\n- end 8ae57144-c018-4a7c-af0e-454ec738a79b", 55],
  ["v36 line 12: a caret at the start of a chain's second line splits its outer item", alternatingChains, 79, "O3", 1, "- - a\n  - - \n    - -\n  a\n  a\n      -\n  - - \n    - -\n  a\n  a\n      -\n  - - \n    - \n    - -\n  a\n  a\n      -\n- end 8ae57144-c018-4a7c-af0e-454ec738a79b", 88],
  ...[48, 49, 50].map((caret) => [
    `v39 line 37 (plan v242): splitting chain 2's second line at ${caret}, form 3 also spaces chain 3, under the paragraph Dispatch took into item 48's heading`,
    alternatingChains, caret, "O3", 3,
    "- - a\n  - - \n    - -\n  a\n  a\n      -\n\n  - - \n    - \n    - -\n  a\n  a\n      -\n\n  - - \n    - -\n  a\n  a\n      -\n- end 8ae57144-c018-4a7c-af0e-454ec738a79b", 58,
  ] as const),
  ["v39 line 37: form 3 spaces a run right under a new task's box line, which a blank line does not end (audit/12)", " # h\n  b\n   - [ ]\n\t-\n        1. -\n        -\t", 20, "O1", 3, " # h\n  b\n   - [ ]\n\t-\n   - [ ] \n\n        1. -\n        -\t", 30],
  ...[42, 45, 47].map((caret) => [
    `v39 line 27: check 2 compares the block just before the new item at ${caret} though Dispatch read it otherwise before the key, so form 3 (audit/256)`,
    "  - 1.\n-\n* a\n    1.\n        -\n      - [ ]\n   - -", caret, "O3", 3, "  - 1.\n-\n* a\n\n    1.\n        -\n      - [ ]\n   - \n   - -", 54,
  ] as const),
  ["v40 line 54: a joined item's lazy line gives up the shift from its blanks on a move left", "- Zed\n\n    2. Kid\n  lazy\n- Charlie", 5, "O1", 1, "- Zed\n\n- 2. Kid\nlazy\n- Charlie", 9],
  ["v40 line 54: a joined item's lazy line gains the shift as spaces on a move right", "9. Zed\n\n   2. Kid\n lazy\n10. x", 6, "O1", 1, "9. Zed\n\n10. 2. Kid\n  lazy\n10. x", 12],
  ["v40 line 37: a lift counts the holder its item leaves, not the one it enters (audit/256)", "  - 1.\n-\n* a\n    1.\n        -\n      - [ ]\n   - -", 48, "O5", 3, "  - 1.\n-\n* a\n    1.\n        -\n      - [ ]\n\n   -\n   - ", 53],
  ["v40 line 37: a destination's run holds the lifted item's new place", "- Z\n  - \n    1. A\n       1. ", 28, "O5", 3, "- Z\n\n  - \n    1. A\n    2. ", 26],
  ["v251: the empty 1. that holds C splits as O3, where table v40 line 37 lifted it", "- Z\n  - \n    1. A\n       1. \n          1. C", 27, "O3", 2, "- Z\n  - \n    1. A\n\n       1. \n       2. \n          1. C", 40],
  ["v251: the chain's empty outer item that holds the chain splits where its holder holds a paragraph after its sublist, where X2 refused its lift", alternatingChains, 70, "O3", 4, "- - a\n  - - \n    - -\n  a\n  a\n      -\n\n  - - \n    - -\n  a\n  a\n      -\n\n  - \n  - - \n    - -\n  a\n  a\n      -\n- end 8ae57144-c018-4a7c-af0e-454ec738a79b", 79],
  ["v41 line 37: no blank line under the empty item the lift leaves markers in", "- A\n   2. \n       - - \n   1. ", 22, "O5", 3, "- A\n\n   2. \n       -\n       - \n   1. ", 30],
  ["v41 line 37: no blank line under an empty item that Dispatch reads as words (audit/219)", "- a\n   1. -\n        - -\n2.\n    b\n   a", 23, "O5", 3, "- a\n\n   1. -\n        -\n        - \n2.\n    b\n   a", 33],
  ["v42 line 37: the line a lift leaves is a run wherever it stands (audit/334)", "      +\n* a\n\t- \n        b\n  - 1.", 31, "O5", 3, "      +\n* a\n\n\t- \n        b\n\n  -\n  - ", 36],
  ["v42 line 37: the line a lift leaves keeps a tab after a quote's marker", "> 1. A\n>   - - \n>     * b\n>        2. \n>        \t- -\n>       1. -\n>", 52, "O5", 3, "> 1. A\n>   - - \n>     * b\n>\n>        2. \n>        \t-\n>           - \n>       1. -\n>", 67],
  ["v42 line 37: the run an item stands right after holds a lift's place", ">- A\n>    1. -\n>        - -\n>            - - \n>          - [ ] ", 45, "O5", 3, ">- A\n>\n>    1. -\n>        - -\n>            -\n>            - \n>          - [ ] ", 60],
  ["v41 line 37: the same lift with the caret before the line's last blank (census set 1)", "- A\n   2. \n       - - \n       1. ", 21, "O5", 3, "- A\n\n   2. \n       -\n       - \n       1. ", 30],
  ["v41 line 37: a quoted lift that form 3 writes, so the indented-code refusal does not apply (census set 1)", ">+ A\n>\t- \n>\t    1. -\n>\t  * \n>\t  \t1. -", 20, "O5", 3, ">+ A\n>\n>\t- \n>\t    1.\n>       1. \n>\t  * \n>\t  \t1. -", 32],
] as const) {
  const plan = adHoc(text);
  const spec = enterAt(text, caret);
  want(`sweep ${name}`, [
    newlineIntentAt(text, parse, plan.items, spec),
    plainNewlineAt(text, parse, plan.items, spec),
    readBackRefusalAt(text, parse, plan.items, spec),
  ], [{ operation, form }, { text: after, caret: afterCaret }, undefined]);
}
for (const [name, text, caret, operation] of [
  ["H-2 removing a lone + item would join the lists around it (X1)", "- Alpha\n+ \n- Charlie", 10, "O7"],
  ["H-3 lifting dash-chain's inner item would change a later block (X2)", "- A\n  - -\n    2. C", 9, "O5"],
  ["v251 control: lifting an empty sub-item that holds nothing before its parent's later paragraph (X2)", "- a\n  - \n\n  para", 8, "O5"],
] as const) {
  const plan = adHoc(text);
  const spec = enterAt(text, caret);
  want(`sweep ${name}`, [newlineIntentAt(text, parse, plan.items, spec)?.operation, readBackRefusalAt(text, parse, plan.items, spec)?.reason], [operation, "outside-block-changed"]);
}
const definitionLine = "- [r]: /u\n  - b";
want("sweep H-6 a marker line that holds a link reference definition takes no newline key", [0, 9].map((caret) => {
  const spec = enterAt(definitionLine, caret);
  const items = adHoc(definitionLine).items;
  return [newlineIntentAt(definitionLine, parse, items, spec), plainNewlineAt(definitionLine, parse, items, spec), readBackRefusalAt(definitionLine, parse, items, spec)];
}), [[undefined, undefined, undefined], [undefined, undefined, undefined]]);
// Plan v251: Tab and Shift-Tab with the caret on that marker line move the item with its
// definition, as R2 moves an item with its blocks, and at the first item and the first level they
// change nothing; the editor's own key decides those, as for any item. Control: an item whose
// definition stands under an empty marker line moves the same way.
const definitionKeys: (readonly [text: string, spec: KeySpec, plain: string, noOp: string | undefined])[] = [
  [definitionLine, { from: { item: 0, name: "line-start" }, key: "Tab", scope: "caret" }, definitionLine, "first-item"],
  [definitionLine, { from: { item: 0, name: "words-start" }, key: "Shift-Tab", scope: "caret" }, definitionLine, "first-level"],
  [definitionLine, { from: { item: 0, name: "line-start" }, key: "Shift-Tab", scope: "selection", to: { item: 1, name: "words-start" } }, definitionLine, "first-level"],
  ["- a\n- [r]: /u\n  - b", { from: { item: 1, name: "line-start" }, key: "Tab", scope: "caret" }, "- a\n  - [r]: /u\n    - b", undefined],
  ["- a\n  - [r]: /u\n    - b", { from: { item: 1, name: "line-start" }, key: "Shift-Tab", scope: "caret" }, "- a\n- [r]: /u\n  - b", undefined],
  ["- a\n-\n  [r]: /u\n  - b", { from: { item: 1, name: "line-start" }, key: "Tab", scope: "caret" }, "- a\n  - \n    [r]: /u\n    - b", undefined],
];
const definitionResults: unknown[] = [];
for (const [text, spec] of definitionKeys) {
  const plan = adHoc(text);
  definitionResults.push([plainMoveAt(text, parse, plan.items, spec), readBackRefusalAt(text, parse, plan.items, spec), await noOpIn(plan, spec)]);
}
want("v251 Tab and Shift-Tab on a definition's marker line move its item under R2, first-item and first-level where it cannot move", definitionResults,
  definitionKeys.map(([, , plain, noOp]) => [plain, undefined, noOp]));
// The comparison reads no definition as a block, so only its bytes show a box that lost it: the
// model's moved definition line (`movedLinesAt`, marked `definition`) must keep its bytes after its
// markers. A box that drops or changes the definition differs; one that moves it with its bytes is
// the same as the editor, which drops the definition itself. A moved paragraph line keeps the rule
// for structure only, so a trailing blank there still reads alike.
const definitionMove = "- a\n- [r]: /u\n  - b";
const definitionMoveLines = movedLinesAt(definitionMove, parse, adHoc(definitionMove).items, { from: { item: 1, name: "line-start" }, key: "Tab", scope: "caret" });
const paragraphMove = "- a\n- b\n  c";
const paragraphMoveLines = movedLinesAt(paragraphMove, parse, adHoc(paragraphMove).items, { from: { item: 1, name: "line-start" }, key: "Tab", scope: "caret" });
want("v251 a moved definition line keeps its bytes after its markers; a moved paragraph line keeps the structure rule", [
  definitionMoveLines,
  paragraphMoveLines,
  ...["- a\n  - [r]: /u\n    - b", "- a\n  - \n    - b", "- a\n  - [r]: /v\n    - b"].map((box) =>
    classOf({ beforeKey: definitionMove, box, editor: "* a\n  * * b\n", key: "Tab", movedLines: definitionMoveLines })),
  classOf({ beforeKey: paragraphMove, box: "- a\n  - b\n    c ", editor: "* a\n  * b\n    c\n", key: "Tab", movedLines: paragraphMoveLines }),
], [
  { at: [{ definition: true, line: 1, text: "  - [r]: /u" }, { line: 2, text: "    - b" }], lines: 3 },
  { at: [{ line: 1, text: "  - b" }, { line: 2, text: "    c" }], lines: 3 },
  "same",
  "differs",
  "differs",
  "same",
]);
const ownLineTyped = "- a b\n  1. Zed\n\n  Zed\n\n   2. c\n     * c\n     [ ] x";
want("v39 line 54: where the join fails a check and the own-line form fails check 4, the key takes X3", [
  newlineIntentAt(ownLineTyped, parse, adHoc(ownLineTyped).items, enterAt(ownLineTyped, 21))?.operation,
  readBackRefusalAt(ownLineTyped, parse, adHoc(ownLineTyped).items, enterAt(ownLineTyped, 21))?.reason,
  plainNewlineAt(ownLineTyped, parse, adHoc(ownLineTyped).items, enterAt(ownLineTyped, 21)),
], ["O1", "typed-word-changes-later-block", { text: "- a b\n  1. Zed\n\n  Zed\n\n- \n   2. c\n     * c\n     [ ] x", caret: 25 }]);
want("a marker that the box reads into a paragraph after indented code takes no newline key", [39, 41].map((caret) => {
  const spec = enterAt(heldCodeParagraph, caret);
  const items = adHoc(heldCodeParagraph).items;
  return [newlineIntentAt(heldCodeParagraph, parse, items, spec), plainNewlineAt(heldCodeParagraph, parse, items, spec), readBackRefusalAt(heldCodeParagraph, parse, items, spec)];
}), [[undefined, undefined, undefined], [undefined, undefined, undefined]]);
// Plan v235: table v36 line 12 reads the quoted cascade's last `+` as an empty item under `a`,
// whatever stands above it, so the reading is the same at every cascade length.
const quotedCascade = (units: number) =>
  `> - a\n${Array.from({ length: units }, () => ">   - -\n>    a").join("\n")}\n>* a\n\t- 1.\n>     + a\n>         +`;
want("v36 line 12: the quoted cascade's last + is an empty item under a at 10, 20 and 40 units",
  [10, 20, 40].map((units) => boxRead(quotedCascade(units)).slice(-3)),
  [10, 20, 40].map(() => [["a\n- 1.", null, 1, null], ["a", "a\n- 1.", 2, null], ["", "a", 3, null]]));
const quotedPipe = "> - [Bold|\n> ](https://x.y)";
const quotedPipeAfter = "> - [B](https://x.y)\n> - [old|\n> ](https://x.y)";
const quotedPipePlan = adHoc(quotedPipe);
const quotedPipeSpec = enterAt(quotedPipe, 6);
const quotedPipeItems: readonly GfmItem[] = [["[B](https://x.y)", null, 1, null], ["[old| ](https://x.y)", null, 1, null]];
want("a relocated quoted-link closer contains only delimiters, never the structural quote prefix", [
  plainNewlineAt(quotedPipe, parse, quotedPipePlan.items, quotedPipeSpec),
  readBackRefusalAt(quotedPipe, parse, quotedPipePlan.items, quotedPipeSpec),
  sameItems(read(quotedPipeAfter), quotedPipeItems),
], [{ text: quotedPipeAfter, caret: 26 }, undefined, true]);
await editor.open(quotedPipe, ({ view }) => {
  const at = editorPlaceOf(quotedPipe, quotedPipePlan.items, editorItems(view.state.doc), quotedPipeSpec.from, "Enter", quotedPipeSpec.scope, true);
  editor.select(view, at, at);
  editor.pressKey(view, "Enter");
  const docItems = editorItems(view.state.doc).map((each) => each.item);
  const docBlocks = editorBlocks(view.state.doc);
  want("native Enter keeps linked B and linked old-pipe; a leaked quote is a real word mismatch", [
    sameItems(docItems, quotedPipeItems),
    classOf({ beforeKey: quotedPipe, box: quotedPipeAfter, docItems, docBlocks, editor: quotedPipeAfter }),
    classOf({ beforeKey: quotedPipe, box: quotedPipeAfter.replace("[B](", "[B> ]("), docItems, docBlocks, editor: quotedPipeAfter }),
  ], [true, "same", "differs"]);
});
const hardBreakContentTree = (node: PmNode): unknown => {
  // ProseMirror gives a node's attrs a null prototype; the expected trees are plain objects.
  if (node.isLeaf || node.isText) return JSON.parse(JSON.stringify(node.toJSON()));
  const children: unknown[] = [];
  node.forEach((child) => children.push(hardBreakContentTree(child)));
  return [node.type.name, ...children];
};
// `stored` is what the tested base's writer, renderer 10, stores after the editor's own Enter: the
// run less its last break, so Zed's paragraph ends in a literal backslash. That backslash is the
// defect LINUX-3425's R4 carries on this writer path (plan v247).
const completedBreakRuns: readonly {
  readonly name: string;
  readonly before: string;
  readonly caret: number;
  readonly after: string;
  readonly afterCaret: number;
  readonly stored: string;
  readonly indent: string;
  readonly items: readonly GfmItem[];
  readonly blocks: readonly Block[];
  readonly tree: unknown;
}[] = [
  {
    name: "full ownership",
    before: "- Alpha\n  - Zed\\\n    \\\n    More\n\n    - Bravo\n\n    Para\n- Charlie\n",
    caret: 23,
    after: "- Alpha\n  - Zed\\\n    \\\n    []()\n  - More\n\n    - Bravo\n\n    Para\n- Charlie\n",
    afterCaret: 36,
    stored: "* Alpha\n  * Zed\\\n\n  * More\n\n    * Bravo\n\n    Para\n* Charlie\n",
    indent: "    ",
    items: [["Alpha", null, 1, null], ["Zed\\\n\\\n", "Alpha", 2, null], ["More", "Alpha", 2, null], ["Bravo", "More", 3, null], ["Charlie", null, 1, null]],
    blocks: [["paragraph", "Para", "More", 2, 0, 4]],
    tree: ["doc", ["bullet_list",
      ["list_item",
        ["paragraph", { type: "text", text: "Alpha" }],
        ["bullet_list",
          ["list_item", ["paragraph",
            { type: "text", text: "Zed" },
            { type: "hardbreak", attrs: { isInline: false } },
            { type: "hardbreak", attrs: { isInline: false } },
          ]],
          ["list_item",
            ["paragraph", { type: "text", text: "More" }],
            ["bullet_list", ["list_item", ["paragraph", { type: "text", text: "Bravo" }]]],
            ["paragraph", { type: "text", text: "Para" }],
          ],
        ],
      ],
      ["list_item", ["paragraph", { type: "text", text: "Charlie" }]],
    ]],
  },
  {
    name: "reduced",
    before: "- Zed\\\n  \\\n  More\n",
    caret: 13,
    after: "- Zed\\\n  \\\n  []()\n- More\n",
    afterCaret: 20,
    stored: "* Zed\\\n\n* More\n",
    indent: "  ",
    items: [["Zed\\\n\\\n", null, 1, null], ["More", null, 1, null]],
    blocks: [],
    tree: ["doc", ["bullet_list",
      ["list_item", ["paragraph",
        { type: "text", text: "Zed" },
        { type: "hardbreak", attrs: { isInline: false } },
        { type: "hardbreak", attrs: { isInline: false } },
      ]],
      ["list_item", ["paragraph", { type: "text", text: "More" }]],
    ]],
  },
];
for (const row of completedBreakRuns) {
  const plan = adHoc(row.before);
  const spec = enterAt(row.before, row.caret);
  want(`completed breaks ${row.name}: O2 uses the plain empty-link spelling and mapped caret`, [
    newlineIntentAt(row.before, parse, plan.items, spec),
    plainNewlineAt(row.before, parse, plan.items, spec),
    readBackRefusalAt(row.before, parse, plan.items, spec),
  ], [{ form: 1, operation: "O2" }, { caret: row.afterCaret, text: row.after }, undefined]);
  want(`completed breaks ${row.name}: the parsed carrier keeps both breaks and original ownership`, [
    read(row.after), readBlocks(row.after),
  ], [row.items, row.blocks]);
  await editor.open(row.before, ({ view, handle }) => {
    const at = editorPlaceOf(row.before, plan.items, editorItems(view.state.doc), spec.from, "Enter", spec.scope, true);
    editor.select(view, at, at);
    editor.pressKey(view, "Enter");
    const docItems = editorItems(view.state.doc).map((each) => each.item);
    const docBlocks = editorBlocks(view.state.doc);
    const stored = handle.getMarkdown();
    want(`completed breaks ${row.name}: native Enter keeps the independent tree, while the writer leaves R4's literal backslash`, [
      hardBreakContentTree(view.state.doc), docItems, docBlocks,
      sameItems(read(stored), read(row.stored)) && sameBlocks(readBlocks(stored), readBlocks(row.stored)),
      terminalItemRunsBackslashed({ blocks: docBlocks, items: docItems }, { blocks: readBlocks(stored), items: read(stored) }),
      terminalItemRunsDropped({ blocks: docBlocks, items: docItems }, { blocks: readBlocks(stored), items: read(stored) }),
      classOf({ beforeKey: row.before, box: row.after, docItems, docBlocks, editor: stored }),
    ], [row.tree, row.items, row.blocks, true, true, false, "editor-defect"]);
  });
  const token = `\\\n${row.indent}`;
  const first = row.after.indexOf(token);
  const second = row.after.indexOf(token, first + token.length);
  assert.ok(first !== -1 && second !== -1, `${row.name} has two complete break tokens`);
  const missingFirst = row.after.slice(0, first) + row.after.slice(first + token.length);
  const missingSecond = row.after.slice(0, second) + row.after.slice(second + token.length);
  want(`completed breaks ${row.name}: first and second deletions are one unique source`, missingFirst, missingSecond);
  const controls = [
    ["both breaks", row.after, true],
    ["one break removed", missingFirst, false],
    ["both breaks removed", missingFirst.replace(token, ""), false],
    ["added HTML", row.after.replace("[]()", "[]()<br>"), false],
    ["added image", row.after.replace("[]()", "[]()![](x)"), false],
    ["changed mark", row.after.replace("Zed", "**Zed**"), false],
    ["the writer's literal backslash", row.stored, false],
  ] as const;
  for (const [name, source, accepted] of controls) {
    want(`completed breaks ${row.name} ${name}: real Markdown items stay strict`, sameItems(read(source), row.items) && sameBlocks(readBlocks(source), row.blocks), accepted);
    want(`completed breaks ${row.name} ${name}: writer comparison cannot hide a textarea loss`, classOf({
      beforeKey: row.before, box: source, docItems: row.items, docBlocks: row.blocks, editor: row.stored,
    }), accepted ? "editor-defect" : "differs");
    await editor.open(source, ({ view }) => {
      const docItems = editorItems(view.state.doc).map((each) => each.item);
      const docBlocks = editorBlocks(view.state.doc);
      want(`completed breaks ${row.name} ${name}: actual native parsing faces the independent tree`, [
        JSON.stringify(hardBreakContentTree(view.state.doc)) === JSON.stringify(row.tree),
        sameItems(docItems, row.items) && sameBlocks(docBlocks, row.blocks),
        classOf({ beforeKey: row.before, box: source, docItems: row.items, docBlocks: row.blocks, editor: row.after }),
      ], [accepted, accepted, accepted ? "same" : "differs"]);
    });
  }
}
for (const row of [
  {
    name: "strong",
    before: "- **Zed\\\n  \\\n  More**\n",
    caret: 15,
    after: "- **Zed**\\\n  \\\n  []()\n- **More**\n",
    afterCaret: 26,
    left: "**Zed**\\\n\\\n",
    right: "**More**",
    mark: "strong",
  },
  {
    name: "emphasis",
    before: "- *Zed\\\n  \\\n  More*\n",
    caret: 14,
    after: "- *Zed*\\\n  \\\n  []()\n- *More*\n",
    afterCaret: 23,
    left: "*Zed*\\\n\\\n",
    right: "*More*",
    mark: "emphasis",
  },
  {
    name: "link",
    before: "- [Zed\\\n  \\\n  More](/u)\n",
    caret: 14,
    // Table v35 line 74 (O2): a break inside a link stays inside it, and the link closes after it.
    after: "- [Zed\\\n  \\\n  ](/u)\n- [More](/u)\n",
    afterCaret: 23,
    left: "[Zed](/u)\\\n\\\n",
    right: "[More](/u)",
    mark: "link:/u",
  },
] as const) {
  const plan = adHoc(row.before);
  const spec = enterAt(row.before, row.caret);
  const expectedItems: readonly GfmItem[] = [[row.left, null, 1, null], [row.right, null, 1, null]];
  const expectedLeaves: readonly (readonly Leaf[])[] = [
    [
      { kind: "text", value: "Zed", marks: [row.mark] },
      { kind: "atom", value: HARD_BREAK, marks: [] },
      { kind: "atom", value: HARD_BREAK, marks: [] },
    ],
    [{ kind: "text", value: "More", marks: [row.mark] }],
  ];
  // Table v35 line 74: the box keeps a link's breaks inside it, so GFM marks them as the link's,
  // where the editor holds them unmarked after it; Dispatch reads both as one tree, the joined-link
  // reading's.
  const linked = row.mark.startsWith("link:");
  const boxLeaves = expectedLeaves.map((paragraph) => paragraph.map((leaf) => (linked && leaf.kind === "atom" ? { ...leaf, marks: [row.mark] } : leaf)));
  want(`completed marked breaks ${row.name}: O2 retains the native mark scopes and both atoms in form 1`, [
    newlineIntentAt(row.before, parse, plan.items, spec),
    plainNewlineAt(row.before, parse, plan.items, spec),
    readBackRefusalAt(row.before, parse, plan.items, spec),
    joinLinksSplitAtBreaks(read(row.after)),
    leaves(row.after).map((paragraph) => paragraph.map(({ kind, value, marks }) => ({ kind, value, marks }))),
  ], [{ form: 1, operation: "O2" }, { caret: row.afterCaret, text: row.after }, undefined, expectedItems, boxLeaves]);
  await editor.open(row.before, ({ view, handle }) => {
    const at = editorPlaceOf(row.before, plan.items, editorItems(view.state.doc), spec.from, "Enter", spec.scope, true);
    editor.select(view, at, at);
    editor.pressKey(view, "Enter");
    const nativeLeaves: Leaf[][] = [];
    const breakAttrs: unknown[] = [];
    const visit = (node: PmNode) => {
      if (node.type.name === "paragraph") {
        const paragraph: Leaf[] = [];
        node.forEach((child) => {
          paragraph.push({
            kind: child.isText ? "text" : "atom",
            value: child.isText ? child.text ?? "" : child.type.name === "hardbreak" ? HARD_BREAK : `{${child.type.name}}`,
            marks: child.marks.map((mark) => mark.type.name === "link" ? `link:${String(mark.attrs.href ?? "")}` : mark.type.name),
          });
          if (child.type.name === "hardbreak") breakAttrs.push(child.attrs.isInline);
        });
        nativeLeaves.push(paragraph);
      } else node.forEach(visit);
    };
    visit(view.state.doc);
    const docItems = editorItems(view.state.doc).map((each) => each.item);
    const docBlocks = editorBlocks(view.state.doc);
    const stored = handle.getMarkdown();
    want(`completed marked breaks ${row.name}: actual native Enter has marked words and two unmarked breaks`, [
      nativeLeaves, breakAttrs, docItems, docBlocks,
      classOf({ beforeKey: row.before, box: row.after, docItems, docBlocks, editor: stored, linkSplit: linked }),
      classOf({ beforeKey: row.before, box: row.after.replace("\\\n  ", ""), docItems, docBlocks, editor: stored, linkSplit: linked }),
      classOf({ beforeKey: row.before, box: row.after.replace(row.right, "More"), docItems, docBlocks, editor: stored, linkSplit: linked }),
    ], [expectedLeaves, [false, false], expectedItems, [], "editor-defect", "differs", "differs"]);
  });
}
const openFenceEnds: readonly {
  readonly name: string;
  readonly before: string;
  readonly caret: number;
  readonly after: string;
  readonly afterCaret: number;
  readonly typed: string;
  readonly items: readonly GfmItem[];
  readonly blocks: readonly Block[];
  readonly typedBlocks: readonly Block[];
  readonly closing: string;
}[] = [
  {
    name: "full task-aware ownership",
    before: "* [ ] Zero\n  * [ ] Alpha\n  *\n  [x]   ```\n    x\n    ```\n*\n* [x] ZedBravo\n",
    caret: 55,
    after: "* [ ] Zero\n  * [ ] Alpha\n  *\n  [x]   ```\n    x\n    ```\n  ```\n\n\n\n* [x] ZedBravo\n",
    afterCaret: 62,
    typed: "* [ ] Zero\n  * [ ] Alpha\n  *\n  [x]   ```\n    x\n    ```\n  ```\n\nZed\n\n* [x] ZedBravo\n",
    items: [["Zero", null, 1, true], ["Alpha", "Zero", 2, false], ["", "Zero", 2, null], ["ZedBravo", null, 1, true]],
    blocks: [["paragraph", "   \\`\\`\\`\nx", "Zero", 1, 0, 3], ["code", "", "Zero", 1, 0, 3]],
    typedBlocks: [["paragraph", "   \\`\\`\\`\nx", "Zero", 1, 0, 3], ["code", "", "Zero", 1, 0, 3], ["paragraph", "Zed", null, 0, 0, 3]],
    closing: "  ```",
  },
  {
    name: "reduced with protected outside blocks",
    before: "- Alpha\n  ```\n-\n- Bravo\n\n# Protected\n\noutside\n",
    caret: 14,
    after: "- Alpha\n  ```\n  ```\n\n\n\n- Bravo\n\n# Protected\n\noutside\n",
    afterCaret: 21,
    typed: "- Alpha\n  ```\n  ```\n\nZed\n\n- Bravo\n\n# Protected\n\noutside\n",
    items: [["Alpha", null, 1, null], ["Bravo", null, 1, null]],
    blocks: [["code", "", "Alpha", 1, 0, 1], ["heading-1", "Protected", null, 0, 0, 2], ["paragraph", "outside", null, 0, 0, 2]],
    typedBlocks: [["code", "", "Alpha", 1, 0, 1], ["paragraph", "Zed", null, 0, 0, 1], ["heading-1", "Protected", null, 0, 0, 2], ["paragraph", "outside", null, 0, 0, 2]],
    closing: "  ```",
  },
  {
    name: "long tilde fence at its owner's content column",
    before: "- Alpha\n    ~~~~~lang\n    body\n-\n- Bravo\n",
    caret: 31,
    after: "- Alpha\n    ~~~~~lang\n    body\n  ~~~~~\n\n\n\n- Bravo\n",
    afterCaret: 40,
    typed: "- Alpha\n    ~~~~~lang\n    body\n  ~~~~~\n\nZed\n\n- Bravo\n",
    items: [["Alpha", null, 1, null], ["Bravo", null, 1, null]],
    blocks: [["code", "body", "Alpha", 1, 0, 1]],
    typedBlocks: [["code", "body", "Alpha", 1, 0, 1], ["paragraph", "Zed", null, 0, 0, 1]],
    closing: "  ~~~~~",
  },
];
for (const row of openFenceEnds) {
  const plan = adHoc(row.before);
  const spec = enterAt(row.before, row.caret);
  want(`O7 open fence ${row.name}: source-derived closure keeps every separator in plain form`, [
    newlineIntentAt(row.before, parse, plan.items, spec),
    plainNewlineAt(row.before, parse, plan.items, spec),
    readBackRefusalAt(row.before, parse, plan.items, spec),
  ], [{ form: 1, operation: "O7" }, { caret: row.afterCaret, text: row.after }, undefined]);
  want(`O7 open fence ${row.name}: only the removed marker span changes`, row.after, `${row.before.slice(0, row.caret)}${row.closing}\n\n\n${row.before.slice(row.caret + 1)}`);
  want(`O7 open fence ${row.name}: real task-aware readers keep original code, state and holders`, [
    read(row.after), readBlocks(row.after),
    independentTypingAt(row.after, row.afterCaret, "Zed", parse),
    read(row.typed), readBlocks(row.typed),
  ], [row.items, row.blocks, row.typed, row.items, row.typedBlocks]);
  // The editor's own reading of the box's result and of the typed text: its parser keeps a
  // literal `[x]` after an empty item as text, where GFM's reader takes it as the holder's box,
  // so the native key is judged against what the editor reads in the box's text.
  const editorReading = async (text: string) => {
    let reading: { readonly items: GfmItem[]; readonly blocks: readonly Block[] } = { blocks: [], items: [] };
    await editor.open(text, ({ view }) => {
      reading = { blocks: editorBlocks(view.state.doc), items: editorItems(view.state.doc).map((each) => each.item) };
    });
    return reading;
  };
  const afterReading = await editorReading(row.after);
  const typedReading = await editorReading(row.typed);
  await editor.open(row.before, ({ view }) => {
    const at = editorPlaceOf(row.before, plan.items, editorItems(view.state.doc), spec.from, "Enter", spec.scope, true);
    editor.select(view, at, at);
    editor.pressKey(view, "Enter");
    const docItems = editorItems(view.state.doc).map((each) => each.item);
    const docBlocks = editorBlocks(view.state.doc);
    want(`O7 open fence ${row.name}: native Enter preserves the same independent content and ownership`, [
      docItems, sameBlocks(docBlocks, afterReading.blocks),
      classOf({ beforeKey: row.before, box: row.after, docItems, docBlocks, editor: row.after }),
    ], [afterReading.items, true, "same"]);
    editor.put(view, "keys", "Zed");
    want(`O7 open fence ${row.name}: native typed Zed is a root paragraph, not code or a child`, [
      editorItems(view.state.doc).map((each) => each.item),
      sameBlocks(editorBlocks(view.state.doc), typedReading.blocks),
      typedReading.blocks.some(([kind, words, parent, depth]) => kind === "paragraph" && words === "Zed" && parent === null && depth === 0),
    ], [typedReading.items, true, true]);
  });
  for (const [name, closing] of [
    ["absent closer", ""],
    ["wrong delimiter", row.closing.replace(/`/g, "~").replace(/^  (~{5})$/, "  `````")],
  ] as const) {
    const wrong = row.after.replace(`${row.closing}\n\n\n\n`, `${closing}\n\n\n\n`);
    want(`O7 open fence ${row.name}: ${name} does not preserve the actual parsed blocks`, [
      sameBlocks(readBlocks(wrong), row.blocks),
      classOf({ beforeKey: row.before, box: wrong, docItems: row.items, docBlocks: row.blocks, editor: row.after }),
    ], [false, "differs"]);
  }
}
const alreadyClosedFence = "- Alpha\n  ```\n  ```\n-\n- Bravo\n";
want("O7 an already closed fence gets only the ordinary separators, never another delimiter", [
  plainNewlineAt(alreadyClosedFence, parse, adHoc(alreadyClosedFence).items, enterAt(alreadyClosedFence, 20)),
  readBackRefusalAt(alreadyClosedFence, parse, adHoc(alreadyClosedFence).items, enterAt(alreadyClosedFence, 20)),
], [{ caret: 21, text: "- Alpha\n  ```\n  ```\n\n\n\n- Bravo\n" }, undefined]);
const fenceOutsideDamage = "- ```\n- \n\n  - \n  ```\n- Charlie";
for (const caret of [6, 7, 8]) {
  const spec = enterAt(fenceOutsideDamage, caret);
  const refused = readBackRefusalAt(fenceOutsideDamage, parse, adHoc(fenceOutsideDamage).items, spec);
  want(`O7 fence${caret}: closing a preceding fence cannot waive later outside damage`, [
    newlineIntentAt(fenceOutsideDamage, parse, adHoc(fenceOutsideDamage).items, spec),
    refused?.reason,
    refused !== undefined && refused.actual !== refused.expected,
  ], [{ form: undefined, operation: "O7" }, "outside-block-changed", true]);
}
for (const [before, caret, after, afterCaret] of [
  ["- Zed\n  More", 8, "- Zed\n- More", 8],
  ["- Zed\\\n  More", 11, "- Zed\\\n  Mo\n- re", 14],
] as const) {
  want(`completed-break boundary ${JSON.stringify(before)} at ${caret} needs no carrier`, plainNewlineAt(before, parse, adHoc(before).items, enterAt(before, caret)), { caret: afterCaret, text: after });
}
for (const [name, text, caret, plain, refusal] of [
  ["newline-empty-number-tab", "-  Zed\n\n      2.\t\n         kid", 6, "-  Zed\n- 2. \n     kid", undefined],
  ["outside capture", "-   a\n\n    - x\n\n  b", 5, "-   a\n- \n  - x\n\n  b", "outside-block-changed"],
  ["lazy outside line", "-   a\n\n    - x\n  b", 5, "-   a\n- \n  - x\n  b", undefined],
] as const) {
  want(`Model4 F3 ${name}: plain move and read-back`, [
    plainMoveAt(text, parse, adHoc(text).items, enterAt(text, caret)),
    readBackRefusalAt(text, parse, adHoc(text).items, enterAt(text, caret))?.reason,
  ], [plain, refusal]);
}
// Model 4 F4: the new item's one space is checked at every wordless Enter, at a continuation
// line's end too (`newItemLineAt`, as run.ts computes it).
const contText = "- a\n  b\n  c";
const contSpec: KeySpec = { from: { item: 0, name: "cont-1-end" }, key: "Enter", scope: "caret" };
want(
  "Model4 F4 Enter at a continuation end: the new item's line and class",
  ["- ", "-\t", "-", "-   "].map((line) => {
    const box = `- a\n  b\n${line}\n  c`;
    const newItemLine = newItemLineAt(contText, parse, adHoc(contText).items, contSpec, box, box.indexOf(`\n${line}\n`) + 1 + line.length);
    return [newItemLine, classOf({ beforeKey: contText, box, editor: "- a\n  b\n- \n  c", newItemLine })];
  }),
  [["- ", "same"], ["-\t", "differs"], ["-", "differs"], ["-   ", "differs"]]
);
// Model 4 F5: spec v86 R2 writes each structural whitespace piece of a moved line as spaces of its
// width, an empty quote line's whole whitespace after `>` included; a box tab there differs.
const quoteTabPlan = planOf("bullet/dimensions/reviewer-v10/q-empty-quote-tab");
const quoteTabSpec = quoteTabPlan.specs.find((each) => each.key === "Tab" && each.scope === "caret" && each.from.item === 1 && each.from.name === "line-start");
assert.ok(quoteTabSpec !== undefined, "q-empty-quote-tab has Tab at item 1's line start");
const quoteTabLines = movedLinesAt(quoteTabPlan.spec.text, parse, quoteTabPlan.items, quoteTabSpec);
want("Model4 F5 the empty quote line's plain move and moved lines", [plainMoveAt(quoteTabPlan.spec.text, parse, quoteTabPlan.items, quoteTabSpec), quoteTabLines], [
  "- old\n  - move\n    > ",
  { at: [{ line: 1, text: "  - move" }, { line: 2, text: "    > " }], lines: 3 },
]);
want(
  "Model4 F5 the empty quote line: the model's bytes are the same; a tab, no space or three spaces differs",
  ["    > ", "    >\t", "    >", "    >   "].map((line) =>
    classOf({ beforeKey: quoteTabPlan.spec.text, box: `- old\n  - move\n${line}`, editor: "- old\n  - move\n    > ", key: "Tab", movedLines: quoteTabLines })),
  ["same", "differs", "differs", "differs"]
);
const tabAt1 = { from: { item: 1, name: "line-end" }, key: "Tab", scope: "caret" } as const;
for (const [text, plain, tabbed] of [
  ["- old\n- move\n  >  \t", "- old\n  - move\n    >     ", "- old\n  - move\n    >\t  "],
  ["- z\n-\tb", "- z\n  -   b", "- z\n  -\tb"],
  ["- z\n- a\n  >\tq", "- z\n  - a\n    > q", "- z\n  - a\n    >\tq"],
  ["- z\n- a\n\n  \tpara", "- z\n  - a\n\n      para", "- z\n  - a\n\n  \t  para"],
] as const) {
  const movedLines = movedLinesAt(text, parse, adHoc(text).items, tabAt1);
  want(`Model4 F5 ${JSON.stringify(text)}: plain move, no refusal; the model's bytes are the same, a structural tab differs`, [
    plainMoveAt(text, parse, adHoc(text).items, tabAt1),
    readBackRefusalAt(text, parse, adHoc(text).items, tabAt1),
    classOf({ beforeKey: text, box: plain, editor: plain, key: "Tab", movedLines }),
    classOf({ beforeKey: text, box: tabbed, editor: plain, key: "Tab", movedLines }),
  ], [plain, undefined, "same", "differs"]);
}
// R2's byte rule on a moved line reads the textarea's own bytes, apart from the reading: on the
// moved line a code span goes on over, the editor's stored Markdown may write the span on one line,
// which reads as the same code, while a tab the textarea writes in that line's structure differs,
// though the readings alone read it alike.
const codeMove = "- z\n- a `x\n  y`";
const codeMoveLines = movedLinesAt(codeMove, parse, adHoc(codeMove).items, tabAt1);
want("Model4 F5 a moved line a code span goes on over: plain move and moved lines; the editor's one-line span is the same code, a structural tab differs only by the byte rule", [
  plainMoveAt(codeMove, parse, adHoc(codeMove).items, tabAt1),
  codeMoveLines,
  classOf({ beforeKey: codeMove, box: "- z\n  - a `x\n    y`", editor: "* z\n  * a `x y`\n", key: "Tab", movedLines: codeMoveLines }),
  classOf({ beforeKey: codeMove, box: "- z\n  - a `x\n\ty`", editor: "* z\n  * a `x y`\n", key: "Tab", movedLines: codeMoveLines }),
  classOf({ beforeKey: codeMove, box: "- z\n  - a `x\n\ty`", editor: "* z\n  * a `x y`\n", key: "Tab" }),
], ["- z\n  - a `x\n    y`", { at: [{ line: 1, text: "  - a `x" }, { line: 2, text: "    y`" }], lines: 3 }, "same", "differs", "same"]);
// Model 4 F7, plan v140: the split column is the marker and padding the key wrote up to the caret;
// a blank the new item keeps at its words' start, inside marks (difference (5)) or outside them,
// counts nothing, and a tab in the padding fails.
const splitText = "- Alpha **Bold text**\n- Charlie";
want("Model4 F7 split columns inside and outside marks, with spaces and with a tab", [
  splitColumnKept(splitText, 14, "- Alpha **Bold**\n-  **text**\n- Charlie", 19, parse),
  splitColumnKept(splitText, 14, "- Alpha **Bold**\n-\t **text**\n- Charlie", 19, parse),
  splitColumnKept(splitText, 7, "- Alpha\n-  **Bold text**\n- Charlie", 10, parse),
  splitColumnKept(splitText, 7, "- Alpha\n-\t **Bold text**\n- Charlie", 10, parse),
], [true, false, true, false]);
want(
  "Model4 F7 difference (5)'s own spelling with the split column run.ts passes",
  classOf({ ...opening, box: openingBox, editor: openingEditor, splitColumn: splitColumnKept(splitText, 14, openingBox, openingBox.indexOf("\n-  ") + 3, parse) }),
  "split-space-in-mark"
);
// Spec v88 R7 (plan v142), reviewer v20: the newline key also changes nothing where a word typed at
// its caret would change a later block, other than the paragraph the word stands in.
for (const [name, text, caret, refusal] of [
  ["B-blank-split-code", "- a b\n\n      code", 3, "typed-word-changes-later-block"],
  ["E-end-code-moves", "-    a\n    b\n\n    code", 12, "typed-word-changes-later-block"],
  ["X-heading", "- a\n\n  ===", 3, "typed-word-changes-later-block"],
  ["X-code", "- a\n\n      code", 3, "typed-word-changes-later-block"],
  ["Y-heading", "-    a\n    ===", 6, "typed-word-changes-later-block"],
  ["Y-code", "-    a\n\n          code", 6, "typed-word-changes-later-block"],
] as const) {
  want(`v88 ${name} refuses`, readBackRefusalAt(text, parse, adHoc(text).items, enterAt(text, caret))?.reason, refusal);
}
for (const [name, text, caret, plain] of [
  ["W-lazy-moves", "-    a\n    b", 6, "-    a\n- \n  b"],
  ["W-one-space-child-moves", "- a\n  b\n  - kid", 3, "- a\n- \n  b\n  - kid"],
  ["Y-code2", "-    a\n    b\n\n          code", 6, "-    a\n- \n  b\n\n       code"],
  ["Y-underline", "-    a\n    -", 6, "-    a\n- \n  \\-"],
  ["Y-ordered2", "-    a\n    2. kid", 6, "-    a\n- \n  2\\. kid"],
  ["X-para-control", "- a\n\n  b", 3, "- a\n- \n  b"],
  ["Q-quote-control", "- a\n  > b", 3, "- a\n- \n  > b"],
  ["Q-quote-blank-control", "- a\n\n  > b", 3, "- a\n- \n  > b"],
] as const) {
  want(`v88 ${name} moves`, [
    plainMoveAt(text, parse, adHoc(text).items, enterAt(text, caret)),
    readBackRefusalAt(text, parse, adHoc(text).items, enterAt(text, caret)),
  ], [plain, undefined]);
}
const a3Plans = allPlans.filter(({ spec }) => spec.id.includes("/dimensions/reviewer-item37/a3-") || spec.id === "bullet/dimensions/move-regressions/newline-empty-number-tab");
want("v88 the 64 A3 texts' Enter after Zed moves", [
  a3Plans.length,
  a3Plans.flatMap(({ spec, items, specs }) => {
    const caret = spec.text.indexOf("Zed") + 3;
    const enter = specs.find((each) => each.key === "Enter" && each.scope === "caret" && offsetOf(items, each.from) === caret);
    return enter === undefined ? [`${spec.id}: no Enter after Zed`] : readBackRefusalAt(spec.text, parse, items, enter) === undefined ? [] : [spec.id];
  }),
], [64, []]);
// The app writer's eleven v88 rows: the new empty item takes the split item's indented code right
// under its marker line (the blank before it goes), so a word typed at the caret would make that
// code words of the typed paragraph; the key changes nothing.
for (const [name, text, caret] of [
  ["v88-sublist-code-1", "-\tb\n\n\t    code", 3],
  ["v88-sublist-code-2", "-  b\n\n\t   code", 4],
  ["v88-sublist-code-3", "-   b\n\n\t    code", 5],
  ["v88-sublist-code-4", "-    b\n\n\t\t code", 6],
  ["v88-sublist-code-5", "1.\tb\n\n\t    code", 4],
  ["v88-sublist-code-6", "1.  b\n\n\t    code", 5],
  ["v88-sublist-code-7", "1.   b\n\n\t\t code", 6],
  ["v88-sublist-code-8", "1.    b\n\n\t\t  code", 7],
  ["v88-sublist-code-9", "-\tb\n\n\t    \tcode", 3],
  ["v88-sublist-code-10", "- z\n- a\n  - -\tb\n\n\t\t    code", 15],
  ["v88-sublist-code-11", "- One\n\n      - \n- Two", 5],
] as const) {
  want(`v88 ${name} refuses`, readBackRefusalAt(text, parse, adHoc(text).items, enterAt(text, caret))?.reason, "typed-word-changes-later-block");
}
// v88 on the newline key's empty-item paths: after the lift of the last empty sub-item or the
// removal of an empty item's marker, the word is typed at the end of that item's line; where no
// later block is one a typed word would swallow, each moves. A later block close enough to join
// the lifted item already changes its holding item, since the lift takes none of the parent's later
// blocks (`plainMoveFor`'s newline branch, `lift`), so the outside read-back refuses it first.
want("v88 empty-item paths: the lift and the removal move; a parent's later code after the lift refuses as an outside block", [
  [plainMoveAt("- a\n  - \n- b", parse, adHoc("- a\n  - \n- b").items, enterAt("- a\n  - \n- b", 8)), readBackRefusalAt("- a\n  - \n- b", parse, adHoc("- a\n  - \n- b").items, enterAt("- a\n  - \n- b", 8))],
  [plainMoveAt("- a\n- \n- b", parse, adHoc("- a\n- \n- b").items, enterAt("- a\n- \n- b", 6)), readBackRefusalAt("- a\n- \n- b", parse, adHoc("- a\n- \n- b").items, enterAt("- a\n- \n- b", 6))],
  readBackRefusalAt("- a\n  - \n\n        code", parse, adHoc("- a\n  - \n\n        code").items, enterAt("- a\n  - \n\n        code", 8))?.reason,
], [["- a\n- \n- b", undefined], ["- a\n\n\n\n- b", undefined], "outside-block-changed"]);
// The newline key at a place before an item's words writes the new empty item above and the split
// item keeps its line (table v35 Words, v33's kept line), the box's caret after the link's `[`:
// the padding is only the blank run before the caret's words, so the split item's two spaces are
// kept; a tab or one space fails.
const linkCloseText = "-  [a\\\n  ](https://x.y)\n  - kid";
want("split column with the box caret after a link's `[`: spaces kept, a tab or a dropped space fails", [
  splitColumnKept(linkCloseText, 0, "- \n-  [a\\\n  ](https://x.y)\n  - kid", 7, parse),
  splitColumnKept(linkCloseText, 0, "- \n-\t[a\\\n  ](https://x.y)\n  - kid", 6, parse),
  splitColumnKept(linkCloseText, 0, "- \n- [a\\\n  ](https://x.y)\n  - kid", 6, parse),
], [true, false, false]);
// Plan v143 decision A, difference (9): a pasted line break is soft in the textarea and may be hard
// in the editor only inside the pasted words. Prose blanks elsewhere read alike; other words, marks
// or items there, a break that stood before the key changing kind, or other code or HTML, inline or
// in a block, differ.
const pasteTyping = { path: "paste" as const, pathDiffers: false, words: "Zed\nMore" };
const pasted = (before: string, box: string, editor: string) =>
  classOf({ afterTyping: true, beforeKey: before, beforeTyping: { caret: before.length, text: before }, box, editor, typing: pasteTyping });
want("v143 A: a pasted break is (9) only inside the pasted words; their words, marks or items, an earlier break, or other code or HTML changed differ", [
  pasted("- Alpha\n- ", "- Alpha\n- Zed\n  More", "* Alpha\n* Zed\\\n  More\n"),
  pasted("- Alpha\n- ", "- Alpha\n- Zed\n  More", "* Alpha\n* Zod\\\n  More\n"),
  pasted("- Alpha\n- ", "- Alpha\n- Zed\n  More", "* Alpha\n* **Zed**\\\n  More\n"),
  pasted("- Alpha\n- ", "- Alpha\n- Zed\n  More", "* Alpha\n* Zed\n* More\n"),
  pasted("- Alpha\\\n  Beta\n- ", "- Alpha\\\n  Beta\n- Zed\n  More", "* Alpha\\\n  Beta\n* Zed\\\n  More\n"),
  pasted("- Alpha\\\n  Beta\n- ", "- Alpha\\\n  Beta\n- Zed\n  More", "* Alpha\n  Beta\n* Zed\\\n  More\n"),
  pasted("- Alpha  Beta\n- ", "- Alpha  Beta\n- Zed\n  More", "* Alpha Beta\n* Zed\\\n  More\n"),
  pasted("- Alpha\tBeta\n- ", "- Alpha\tBeta\n- Zed\n  More", "* Alpha Beta\n* Zed\\\n  More\n"),
  pasted("- Alpha\n  Beta\n- ", "- Alpha\n  Beta\n- Zed\n  More", "* Alpha Beta\n* Zed\\\n  More\n"),
  pasted("```\nAlpha  Beta\n```\n\n- ", "```\nAlpha  Beta\n```\n\n- Zed\n  More", "```\nAlpha Beta\n```\n\n* Zed\\\n  More\n"),
  pasted("<pre>Alpha  Beta</pre>\n\n- ", "<pre>Alpha  Beta</pre>\n\n- Zed\n  More", "<pre>Alpha Beta</pre>\n\n* Zed\\\n  More\n"),
  pasted("- `x  y`\n- ", "- `x  y`\n- Zed\n  More", "* `x y`\n* Zed\\\n  More\n"),
  pasted('- a <b title="x  y">z</b>\n- ', '- a <b title="x  y">z</b>\n- Zed\n  More', '* a <b title="x y">z</b>\n* Zed\\\n  More\n'),
], ["typed-syntax", "differs", "differs", "differs", "typed-syntax", "differs", "typed-syntax", "typed-syntax", "typed-syntax", "differs", "differs", "differs", "differs"]);
// The typing rule that rewrites a line of two markers puts the pasted words into the outer item,
// which the box read as an empty item: the break inside them is (9) there too, and the editor's
// inner item lost or the pasted words changed differ.
const outerPaste = (editor: string) =>
  classOf({ afterTyping: true, beforeKey: "- z\n- -", beforeTyping: { caret: 8, text: "- z\n  - - " }, box: "- z\n  - Zed\n    More\n\n    - ", editor, key: "Tab", typing: pasteTyping });
want("v143 A: a paste into the outer item of a line of two markers is (9); the inner item lost or the words changed differ", [
  outerPaste("* z\n  * Zed\\\n    More\n\n    *\n"),
  outerPaste("* z\n  * Zed\\\n    More\n"),
  outerPaste("* z\n  * Zed\\\n    Moore\n\n    *\n"),
], ["typed-syntax", "differs", "differs"]);
// The same rule in a quote writes `>` and the indent at the start of `More`'s line, which are no
// typed characters (`tester-two-markers-quoted`, 60519); the typed item's words, so read, also
// name its later paragraph's holder (`blank-child-para`, 62147). Bravo lost, More changed, and Para
// under another item still differ.
const quotedPaste = (editor: string) =>
  classOf({ afterTyping: true, beforeKey: "> - Alpha\n> - - Bravo\n> - Charlie", beforeTyping: { caret: 19, text: "> - Alpha\n> - \n> - - Bravo\n> - Charlie" }, box: "> - Alpha\n> - \n> - Zed\n>   More\n>   - Bravo\n> - Charlie", editor, scope: "mid-line", typing: pasteTyping });
const paraPaste = (editor: string) =>
  classOf({ afterTyping: true, beforeKey: "- Alpha\n- Echo\n\n    - \n\n  Para\n- Charlie", beforeTyping: { caret: 18, text: "- Alpha\n- Echo\n\n- - \n\n  Para\n- Charlie" }, box: "- Alpha\n- Echo\n\n- Zed\n  More\n\n  - \n\n  Para\n- Charlie", editor, typing: pasteTyping });
want("v143 A: a paste the rule writes in a quote, and one whose item holds a later paragraph", [
  quotedPaste("> * Alpha\n> *\n> * Zed\\\n>   More\n>   * Bravo\n> * Charlie\n"),
  paraPaste("* Alpha\n* Echo\n* Zed\\\n  More\n\n  *\n\n  Para\n* Charlie\n"),
  quotedPaste("> * Alpha\n> *\n> * Zed\\\n>   More\n> * Charlie\n"),
  quotedPaste("> * Alpha\n> *\n> * Zed\\\n>   Mare\n>   * Bravo\n> * Charlie\n"),
  paraPaste("* Alpha\n* Echo\n* Zed\\\n  More\n\n  *\n* Charlie\n\n  Para\n"),
], ["typed-syntax", "typed-syntax", "differs", "differs", "differs"]);
// Spec v90, reviewer v22: the only block a typed word may change is a paragraph already in the
// caret's item that the word begins. A top-level paragraph the typed words would swallow after the
// lift refuses; a later paragraph of the split item that stays its own moves; an indented one the
// lift would take into its item already refuses as an outside block.
want("v90 P-lift-para refuses, B-blank-split-more moves, P-lift-para-indented refuses as an outside block", [
  readBackRefusalAt("- P\n  - B\n  -\npara", parse, adHoc("- P\n  - B\n  -\npara").items, enterAt("- P\n  - B\n  -\npara", 13))?.reason,
  readBackRefusalAt("- a b\n\n  more", parse, adHoc("- a b\n\n  more").items, enterAt("- a b\n\n  more", 3)),
  readBackRefusalAt("- P\n  - B\n  -\n  para", parse, adHoc("- P\n  - B\n  -\n  para").items, enterAt("- P\n  - B\n  -\n  para", 13))?.reason,
], ["typed-word-changes-later-block", undefined, "outside-block-changed"]);
// Spec v92 R7 and spec v93 R2 (plans v147 and v151): Dispatch's readers let no empty item start
// where they still hold indented code open. Where the item the newline key leaves empty follows
// indented code, the box's reader reads the key's result back; Tab's read-back already reads each
// item it moves so. Reviewer fixture v30's keys that change nothing, by their generated ids, each
// with the text the read-back judged and its witness: for the newline key, the item it leaves
// empty, that empty item as the read-back needed it, and the paragraph the reader holds there
// instead; for Tab, the empty item it moves, which no longer reads as an item.
const v92Case = (id: string, key: KeySpec["key"], caret: number) => {
  const plan = planOf(id);
  const spec = plan.specs.find((each) => each.key === key && each.scope !== "selection" && offsetOf(plan.items, each.from) === caret);
  assert.ok(spec !== undefined, `${id} has ${key} at ${caret}`);
  return { plan, spec };
};
for (const [id, key, caret, plain, witness] of [
  ["mixed/dimensions/spec-v92/j-begin-in-item", "Enter", 21, "- a\n\n      code\n  1) \n  2) b",
    { actual: '["paragraph","1) 2) b","0:item:0",1,0,null]', expected: '["item","","0:item:0",2,0,null]', reason: "empty-item-read-as-words", unit: "3:item:0" }],
  ["numbered/dimensions/spec-v92/j-begin-top", "Enter", 12, "    code\n1) \n2) b",
    { actual: '["paragraph","1) 2) b",null,0,0,null]', expected: '["item","",null,1,0,null]', reason: "empty-item-read-as-words", unit: "1:item:0" }],
  ["bullet/dimensions/spec-v92/k-code-bullet", "Enter", 20, "- a\n\n      code\n  - \n  - b",
    { actual: '["paragraph","-","0:item:0",1,0,null]', expected: '["item","","0:item:0",2,0,null]', reason: "empty-item-read-as-words", unit: "3:item:0" }],
  ["bullet/dimensions/spec-v92/k-code-bullet-blank", "Enter", 21, "- a\n\n      code\n\n  - \n  - b",
    { actual: '["paragraph","-","0:item:0",1,0,null]', expected: '["item","","0:item:0",2,0,null]', reason: "empty-item-read-as-words", unit: "4:item:0" }],
  ["numbered/dimensions/spec-v92/k-code-top-blank", "Enter", 13, "    code\n\n1) \n2) b",
    { actual: '["paragraph","1) 2) b",null,0,0,null]', expected: '["item","",null,1,0,null]', reason: "empty-item-read-as-words", unit: "2:item:0" }],
  ["bullet/dimensions/spec-v92/k-code-quote", "Enter", 27, "> - a\n>\n>       code\n>   - \n>   - b",
    { actual: '["paragraph","-","0:item:0",1,1,null]', expected: '["item","","0:item:0",2,1,null]', reason: "empty-item-read-as-words", unit: "3:item:0" }],
  ["bullet/dimensions/spec-v92/k-code-deeper", "Enter", 30, "- x\n  - a\n\n        code\n    - \n    - b",
    { actual: '["paragraph","-","1:item:0",2,0,null]', expected: '["item","","1:item:0",3,0,null]', reason: "empty-item-read-as-words", unit: "4:item:0" }],
  ["bullet/dimensions/spec-v92/k-tab-code", "Tab", 18, "- a\n\n      code\n  - ",
    { actual: null, expected: '["item","",null,1,0,null]', reason: "moved-item-not-preserved", unit: "3:item:0" }],
] as const) {
  const { plan, spec } = v92Case(id, key, caret);
  const text = plan.spec.text;
  want(`v92 ${id}: ${key} changes nothing, the item it would leave or move after indented code read as words`, [
    plainMoveAt(text, parse, plan.items, spec),
    readBackRefusalAt(text, parse, plan.items, spec),
    await noOpIn(plan, spec),
  ], [plain, witness, "read-back-refusal"]);
}
// The application before the newline key's rule writes the split on K-code-bullet and
// K-code-quote (v29's outcome at aa58e87c): the comparison fails that box as no-op-changed, never
// `same` though the editor's text reads the marker as the same word, and holds a kept box.
for (const [id, caret, oldBox] of [
  ["bullet/dimensions/spec-v92/k-code-bullet", 20, "- a\n\n      code\n  - \n  - b"],
  ["bullet/dimensions/spec-v92/k-code-quote", 27, "> - a\n>\n>       code\n>   - \n>   - b"],
] as const) {
  const { plan, spec } = v92Case(id, "Enter", caret);
  const text = plan.spec.text;
  const kind = await noOpIn(plan, spec);
  want(`v92 ${id}: the box that writes the split fails the gate, the kept box is held`, [
    classOf({ beforeKey: text, box: oldBox, editor: oldBox, noOp: kind === undefined ? undefined : { kept: false, kind } }),
    classOf({ beforeKey: text, box: text, editor: oldBox, noOp: kind === undefined ? undefined : { kept: true, kind } }),
  ], [NO_OP_CHANGED, HELD_NO_OP]);
}
// Regression rows, not failing controls, since the key moves there before these rules and after
// them: fenced code, code that an item or a quote ended before the empty item (the E rows, code
// after a list or a quoted heading), a split inside the words after code, a task's box left after
// code, which the reader reads as an item whose words are the box, and Tab after fenced code.
for (const [id, key, caret, plain] of [
  ["bullet/dimensions/spec-v92/k-fence-bullet", "Enter", 28, "- a\n\n  ```\n  code\n  ```\n  - \n  - b"],
  ["numbered/dimensions/spec-v92/e-list-end", "Enter", 13, "    code\n1) a\n2) "],
  ["numbered/dimensions/spec-v92/e-list-start", "Enter", 17, "    code\n1) a\n2) \n3) b"],
  ["bullet/dimensions/spec-v92/e-quote-earlier", "Enter", 15, "    code\n>\n> - \n> - b"],
  ["bullet/dimensions/spec-v92/e-heading-quote", "Enter", 19, "    code\n> # x\n> - \n> - b"],
  ["mixed/dimensions/spec-v92/e-code-after-list", "Enter", 21, "-    a\n\n    code\n\n1) \n2) b"],
  ["numbered/dimensions/spec-v92/e-heading-quote-code", "Enter", 19, "> # x\n    code\n\n1) \n2) b"],
  ["mixed/dimensions/spec-v92/j-begin-control", "Enter", 23, "- a\n\n      code\n  1) b \n  2) c"],
  ["numbered/dimensions/spec-v92/after-list-code", "Enter", 16, "1.\n\n    code\n2. \n3. b"],
  ["bullet/dimensions/spec-v92/after-heading-quote-code", "Enter", 17, "> # x\n    code\n- \n- b"],
  // Table v35 O3 (T-task-start): the new empty task is unchecked and the split item keeps its box.
  ["mixed/dimensions/spec-v92/task-after-code", "Enter", 24, "- a\n\n      code\n  - [ ] \n  - [x] b"],
  ["bullet/dimensions/spec-v92/k-tab-fence", "Tab", 26, "- a\n\n  ```\n  code\n  ```\n  - "],
] as const) {
  const { plan, spec } = v92Case(id, key, caret);
  want(`v92 ${id}: ${key} moves`, [
    plainMoveAt(plan.spec.text, parse, plan.items, spec),
    readBackRefusalAt(plan.spec.text, parse, plan.items, spec),
  ], [plain, undefined]);
}
// Verification v40's six moves: Dispatch's readers read each result back with the intended items,
// the empty item an item of its own and never the word `-`, and the code where it stood.
for (const [id, key, caret, items, code] of [
  ["bullet/dimensions/spec-v92/k-fence-bullet", "Enter", 28, [["a", null, 1, null], ["", "a", 2, null], ["b", "a", 2, null]], ["code", "code", "a", 1, 0, 1]],
  ["numbered/dimensions/spec-v92/e-list-end", "Enter", 13, [["a", null, 1, null], ["", null, 1, null]], ["code", "code", null, 0, 0, 0]],
  ["mixed/dimensions/spec-v92/e-code-after-list", "Enter", 21, [["a", null, 1, null], ["", null, 1, null], ["b", null, 1, null]], ["code", "code", null, 0, 0, 1]],
  ["numbered/dimensions/spec-v92/e-heading-quote-code", "Enter", 19, [["", null, 1, null], ["b", null, 1, null]], ["code", "code", null, 0, 0, 0]],
  ["bullet/dimensions/spec-v92/e-quote-earlier", "Enter", 15, [["", null, 1, null], ["b", null, 1, null]], ["code", "code", null, 0, 0, 0]],
  ["bullet/dimensions/spec-v92/k-tab-fence", "Tab", 26, [["a", null, 1, null], ["", "a", 2, null]], ["code", "code", "a", 1, 0, 1]],
] as const) {
  const { plan, spec } = v92Case(id, key, caret);
  const result = plainMoveAt(plan.spec.text, parse, plan.items, spec);
  want(`v40 ${id}: the result read back holds the intended items and the code`, [read(result), readBlocks(result).filter(([kind]) => kind === "code")], [items, [code]]);
}
// The after-code family: before Bravo's words, the key refuses right after indented code, with a
// blank line between or none, and moves after fenced code; after code and then Alpha, it refuses
// before Alpha's words and moves before Bravo's. Inside Bravo's words it splits as anywhere.
const afterCode = afterCodeMatrix();
want("v92 the after-code family is closed: 48 cells, none repeated; a missing cell fails the family gate", [
  afterCode.cells.length,
  new Set(afterCode.cells.map(({ textId }) => textId)).size,
  pieceFamilyErrors(set.plans.filter(({ spec }) => spec.id !== afterCode.cells[0].textId)),
], [48, 48, [`piece-family cell has 0 texts: ${afterCode.cells[0].textId}`]]);
want(
  "v92 the after-code family's newline key before the words of the item after the block, and inside Bravo's",
  afterCode.cells.map(({ block, textId }) => {
    const plan = planOf(textId);
    const bravo = plan.items.length - 1;
    const reasonAt = (item: number, name: "words-start" | "word-middle") => {
      const spec = plan.specs.find((each) => each.key === "Enter" && each.from.item === item && each.from.name === name);
      return spec === undefined ? "no case" : (readBackRefusalAt(plan.spec.text, parse, plan.items, spec)?.reason ?? "moves");
    };
    return [textId, ...(block === "code-then-item" ? [reasonAt(bravo - 1, "words-start")] : []), reasonAt(bravo, "words-start"), reasonAt(bravo, "word-middle")];
  }),
  afterCode.cells.map(({ block, textId }) => [
    textId,
    ...(block === "code-then-item" ? ["empty-item-read-as-words"] : []),
    block === "indented-code" ? "empty-item-read-as-words" : "moves",
    "moves",
  ])
);
// No other text of the set gains this refusal: only spec v92's texts whose item follows indented code.
want(
  "v92 the texts whose newline key leaves an item empty that the reader reads as words",
  [...new Set([...refusals, ...dimensionWitnesses.map((each) => ({ ...each, text: each.spec.textId }))]
    .filter((each) => each.reason === "empty-item-read-as-words").map((each) => each.text))].sort(),
  [
    ...afterCode.cells.filter(({ block }) => block !== "fenced-code").map(({ textId }) => textId),
    "mixed/dimensions/spec-v92/j-begin-in-item",
    "numbered/dimensions/spec-v92/j-begin-top",
    "mixed/dimensions/spec-v92/j-begin-control",
    "bullet/dimensions/spec-v92/k-code-bullet",
    "bullet/dimensions/spec-v92/k-code-bullet-blank",
    "bullet/dimensions/spec-v92/k-code-deeper",
    "numbered/dimensions/spec-v92/k-code-top-blank",
    "bullet/dimensions/spec-v92/k-code-quote",
    "numbered/dimensions/spec-v92/e-list-end",
    "numbered/dimensions/spec-v92/e-list-start",
    "bullet/dimensions/same-line-quote/q-code-same-line",
    "bullet/dimensions/same-line-quote/q-code-same-line-nested",
    "bullet/dimensions/same-line-quote/q-code-top-same-line",
  ].sort()
);
// Spec v88 with v90, the typed-word read-back: it judges the split as the box's reader must read
// it. The generated splits right before block syntax that the rest would open first in the new
// item move, with a backslash before that syntax, and so do the dash and number splits, which a
// rest written as it was read as a sublist; each is typed after, since both boxes change.
for (const [id, plain] of [
  ["bullet/block-heading", "- Alpha\n-  \\# Bravo\n- Charlie"],
  ["bullet/block-break", "- Alpha\n-  \\---\n- Charlie"],
  ["bullet/block-quote", "- Alpha\n-  \\> Bravo\n- Charlie"],
  ["bullet/block-fence", "- Alpha\n-  \\```js\n- Charlie"],
  ["bullet/block-tilde-fence", "- Alpha\n-  \\~~~ Bravo\n- Charlie"],
  // Decision dcc345f9 (the sweep's F-1): an empty link `[]()` before the tag keeps it inline HTML.
  ["bullet/block-html", "- Alpha\n-  []()<div> Bravo\n- Charlie"],
  ["bullet/block-dash", "- Alpha\n-  \\- Bravo\n- Charlie"],
  ["bullet/block-ordered", "- Alpha\n-  1\\. Bravo\n- Charlie"],
] as const) {
  const { plan, spec } = v92Case(id, "Enter", 7);
  const pressed = await editorKey(plan, spec);
  want(`split ${id}: the syntax the rest opens is escaped, its caret before the rest; the key moves and is typed after`, [
    plainNewlineAt(plan.spec.text, parse, plan.items, spec),
    readBackRefusalAt(plan.spec.text, parse, plan.items, spec),
    typedStage(plan.spec.text, plain, { before: 0, doc: sameItems(pressed.before, pressed.after) ? 0 : 1 }),
  ], [{ caret: 10, text: plain }, undefined, true]);
}
// A split inside strong, a link, inline code or emphasis closes the construct before the caret and
// opens it again before the rest, so the rest opens no heading or quote; a rest that opens no block
// (`===` first in an item) is left as written; and a lazy `===` line the split moves under its rest
// is escaped, not that rest's underline.
for (const [text, caret, moved] of [
  ["- **a # b**\n- Charlie", 5, { caret: 10, text: "- **a**\n-  **# b**\n- Charlie" }],
  // Table v35 line 74 (D4): a blank at a split inside a link stays in its brackets; the caret
  // stands past the new link's `[`.
  ["- [a # b](https://x.y)\n- Charlie", 4, { caret: 22, text: "- [a](https://x.y)\n- [ # b](https://x.y)\n- Charlie" }],
  ["- `a # b`\n- Charlie", 4, { caret: 8, text: "- `a`\n- ` # b`\n- Charlie" }],
  ["- *a > b*\n- Charlie", 4, { caret: 8, text: "- *a*\n-  *> b*\n- Charlie" }],
  ["- a ===\n- Charlie", 3, { caret: 6, text: "- a\n-  ===\n- Charlie" }],
  ["- a b\n===", 3, { caret: 6, text: "- a\n-  b\n   \\===" }],
] as const) {
  want(`split ${JSON.stringify(text)} at ${caret}: the rest reads as the words it held, and the key moves`, [
    plainNewlineAt(text, parse, adHoc(text).items, enterAt(text, caret)),
    readBackRefusalAt(text, parse, adHoc(text).items, enterAt(text, caret)),
  ], [moved, undefined]);
}
// A code span whose own three backticks the split puts first in the new item would open fenced
// code there. The span stays a code span: both fences shorten to one where its code holds no lone
// backtick, else the span closes on its opening line, as GFM reads the same code either way.
for (const [text, caret, moved, code] of [
  ["- Alpha ```js\n  Bravo```\n- Charlie", 8, { caret: 11, text: "- Alpha \n- `js\n  Bravo`\n- Charlie" }, ["js Bravo"]],
  ["- Alpha ```js\n  `b` ``c`` Bravo```\n- Charlie", 8, { caret: 11, text: "- Alpha \n- ```js `b` ``c`` Bravo```\n- Charlie" }, ["js `b` ``c`` Bravo"]],
  ["- a ```x\n  y``` z", 4, { caret: 7, text: "- a \n- `x\n  y` z" }, ["x y"]],
] as const) {
  const moved_ = plainNewlineAt(text, parse, adHoc(text).items, enterAt(text, caret));
  const codes: string[] = [];
  const visit = (node: MdNode) => {
    if (node.type === "inlineCode") codes.push((node.value ?? "").replace(/\r\n?|\n/g, " "));
    for (const child of node.children ?? []) visit(child);
  };
  if (moved_ !== undefined) visit(parse(moved_.text));
  want(`split ${JSON.stringify(text)} before its span: the span stays inline code, and the key moves`, [
    moved_,
    codes,
    readBackRefusalAt(text, parse, adHoc(text).items, enterAt(text, caret)),
  ], [moved, code, undefined]);
}
// A split that leaves block syntax on the line it splits keeps those words as words, and literal
// box words the split puts first in an item that held no task stay words, not a new task.
for (const [text, caret, moved, items] of [
  ["- #x", 3, { caret: 7, text: "- \\#\n- x" }, [["#", null, 1, null], ["x", null, 1, null]]],
  ["- a [x] b", 4, { caret: 7, text: "- a \n- \\[x] b" }, [["a", null, 1, null], ["[x] b", null, 1, null]]],
  ["- a [ ] b", 4, { caret: 7, text: "- a \n- \\[ ] b" }, [["a", null, 1, null], ["[ ] b", null, 1, null]]],
] as const) {
  const moved_ = plainNewlineAt(text, parse, adHoc(text).items, enterAt(text, caret));
  want(`split ${JSON.stringify(text)} at ${caret}: both halves keep their words and list kind`, [
    moved_,
    moved_ === undefined ? undefined : read(moved_.text),
  ], [moved, items]);
}
// The split of a task keeps the task's box on the new item, so a box there is no literal.
want("split a task's words: the new item is a task, its box unchecked", [
  plainNewlineAt("- [x] a b", parse, adHoc("- [x] a b").items, enterAt("- [x] a b", 8)),
], [{ caret: 15, text: "- [x] a \n- [ ] b" }]);
// Plan v133's new item takes the rest of the paragraph from the next line on; a line there that
// opens a list from 2, or indented code past the new content column, goes at that column with a
// backslash before its number's `.`, so the new item holds the words and the key moves.
for (const [id, caret, plain, at] of [
  ["bullet/block-continued", 7, "- Alpha\n- \n  2\\. Bravo\n- Charlie", 10],
  ["bullet/block-continued-code", 7, "- Alpha\n- \n  2\\. Bravo\n- Charlie", 10],
  ["bullet/nl-later-code-line", 14, "- Alpha\n  more\n- \n  2\\. Bravo\n- Charlie", 17],
] as const) {
  const { plan, spec } = v92Case(id, "Enter", caret);
  want(`plan v133 ${id}: the line that opens the new item's words stays words, and the key moves`, [
    plainNewlineAt(plan.spec.text, parse, plan.items, spec),
    plainMoveAt(plan.spec.text, parse, plan.items, spec),
    readBackRefusalAt(plan.spec.text, parse, plan.items, spec),
  ], [{ caret: at, text: plain }, plain, undefined]);
}
// Plan v154, reviewer fixtures v34 and v35: an item that opens inside a quote on its own marker
// line, which the newline key before its words leaves empty. Right after indented code the readers
// still hold the code open at its marker, so the key changes nothing, with the empty item's witness.
for (const [id, caret, plain, witness] of [
  ["bullet/dimensions/same-line-quote/q-code-same-line", 15, "    code\n- > - \n  > - b",
    { actual: '["paragraph","-","1:blockquote:0",1,1,null]', expected: '["item","","1:blockquote:0",2,1,null]', reason: "empty-item-read-as-words", unit: "1:item:0" }],
  ["bullet/dimensions/same-line-quote/q-code-same-line-nested", 17, "    code\n- > > - \n  > > - b",
    { actual: '["paragraph","-","1:blockquote:0",1,2,null]', expected: '["item","","1:blockquote:0",2,2,null]', reason: "empty-item-read-as-words", unit: "1:item:0" }],
  ["bullet/dimensions/same-line-quote/q-code-top-same-line", 13, "    code\n> - \n> - b",
    { actual: '["paragraph","-","1:blockquote:0",0,1,null]', expected: '["item","","1:blockquote:0",1,1,null]', reason: "empty-item-read-as-words", unit: "1:item:0" }],
] as const) {
  const { plan, spec } = v92Case(id, "Enter", caret);
  want(`v154 ${id}: the key changes nothing, the item it would leave on its quote's line after indented code read as words`, [
    plainMoveAt(plan.spec.text, parse, plan.items, spec),
    readBackRefusalAt(plan.spec.text, parse, plan.items, spec),
    await noOpIn(plan, spec),
  ], [plain, witness, "read-back-refusal"]);
}
// Right after a paragraph, a blank line goes before the item the key leaves, which no paragraph
// line can be interrupted by, and the key moves: the model's own result reads as the reviewer's
// items, keeps `para` and `b`, and leaves its caret right before `b`.
for (const [id, caret, items] of [
  ["bullet/dimensions/same-line-quote/p-para-quote", 11, [["", 1], ["", 2], ["b", 2]]],
  ["bullet/dimensions/same-line-quote/p-para-quote-nested", 13, [["", 1], ["", 2], ["b", 2]]],
  ["bullet/dimensions/same-line-quote/p-para-top-quote", 9, [["", 1], ["b", 1]]],
  ["bullet/dimensions/same-line-quote/p-para-in-item", 20, [["x", 1], ["", 2], ["", 3], ["b", 3]]],
] as const) {
  const { plan, spec } = v92Case(id, "Enter", caret);
  const moved = plainNewlineAt(plan.spec.text, parse, plan.items, spec);
  want(`v154 ${id}: the key moves, a blank line before the item it leaves`, [
    moved === undefined ? undefined : read(moved.text).map(([words, , depth]) => [words, depth]),
    moved?.text.includes("para"),
    moved === undefined ? undefined : moved.text.slice(moved.caret),
    readBackRefusalAt(plan.spec.text, parse, plan.items, spec),
  ], [items, true, "b", undefined]);
}
// The controls: a quote that opened on the line before leaves no code held open and follows no
// paragraph line, so the key moves with no blank line.
for (const [id, caret, moved] of [
  ["bullet/dimensions/same-line-quote/q-code-earlier-line", 19, { caret: 26, text: "    code\n- >\n  > - \n  > - b" }],
  ["bullet/dimensions/same-line-quote/p-para-earlier-line", 15, { caret: 22, text: "para\n- >\n  > - \n  > - b" }],
] as const) {
  const { plan, spec } = v92Case(id, "Enter", caret);
  want(`v154 ${id}: the key moves`, [
    plainNewlineAt(plan.spec.text, parse, plan.items, spec),
    readBackRefusalAt(plan.spec.text, parse, plan.items, spec),
  ], [moved, undefined]);
}
// Plan v156's model rules, each on a generated case the model refused while the key moved. Where
// the newline key removes an empty sub-item's marker, the line stays at the parent's text column,
// in a quote, on a tab-indented line and on a marker line that only the box reads as an item; a
// task's box alone before later content of its item gets an unchecked empty task above it, from
// any place of its line, a space after it where none stood; after a join the caret stands before
// the joined marker, in the new item; no join where only the box's reading put a blank line before
// the marker line; and a split that would leave `- - - ` takes the other bullet. Each is the
// model's own move and caret, and the key moves.
for (const [id, caret, moved] of [
  ["bullet/empty-child-middle", 22, { caret: 21, text: "- Alpha\n  - Bravo\n\n  \n\n  - Charlie\n- Delta" }],
  ["bullet/dimensions/empty-child-middle/quotes", 28, { caret: 28, text: "> - Alpha\n>   - Bravo\n>\n>   \n>\n>   - Charlie\n> - Delta" }],
  ["bullet/dimensions/empty-child-middle/tab-indent", 20, { caret: 20, text: "- Alpha\n\t- Bravo\n\n  \n\n\t- Charlie\n- Delta" }],
  ["bullet/readback-v78-padded-empty-sibling", 10, { caret: 11, text: "- Alpha\n\n  \n\n  - Charlie" }],
  ["task/dimensions/empty-last/fenced-code", 30, { caret: 37, text: "- [ ] Alpha\n- [x] Bravo\n- [ ] \n- [ ] \n\n  ```\n  literal\n  ```" }],
  ["task/empty-box-no-space", 5, { caret: 13, text: "- [ ] \n- [x] \n\n  more" }],
  ["task/empty-line-sublist-box", 30, { caret: 42, text: "- [ ] Zero\n  - [ ] Alpha\n  - [ ] \n  - [x] \n    - [ ] kid\n- [x] Bravo" }],
  // Table v35 check 1 (line 26): the blank line that stood before the sublist is a source line no
  // form writes, so it stays above the new item that takes the sublist on its marker line.
  ["mixed/dimensions/pieces/newline-widens-bullet-space-empty-indented-code", 4, { caret: 10, text: "9. a\n\n10. - \n          code" }],
  ["bullet/readback-v78-padded-empty-para", 7, { caret: 10, text: "- Alpha\n- \n  -    \n\n    Para" }],
  ["bullet/tester-three-markers", 14, { caret: 21, text: "- Alpha\n- - * \n    * Bravo\n- Charlie" }],
] as const) {
  const { plan, spec } = v92Case(id, "Enter", caret);
  want(`v156 ${id} at ${caret}: the model's move and caret, and the key moves`, [
    plainNewlineAt(plan.spec.text, parse, plan.items, spec),
    readBackRefusalAt(plan.spec.text, parse, plan.items, spec),
  ], [moved, undefined]);
}
// Their boundaries: a lone box with nothing after it in its item still ends the list, with no item
// above it; and two markers make no thematic break, so their split keeps the list's bullet.
const loneBox = "- [ ] Alpha\n- [ ] ";
const twoMarkerSplit = v92Case("bullet/two-markers", "Enter", 12);
want("v156 a lone box with no later content ends the list; a split of two markers keeps its bullet", [
  plainNewlineAt(loneBox, parse, adHoc(loneBox).items, enterAt(loneBox, 18)),
  plainNewlineAt(twoMarkerSplit.plan.spec.text, parse, twoMarkerSplit.plan.items, twoMarkerSplit.spec),
], [{ caret: 13, text: "- [ ] Alpha\n\n" }, { caret: 17, text: "- Alpha\n- - \n  - Bravo\n- Charlie" }]);
// A tab in the blanks a split moves after a quote reaches the next multiple of four columns of the
// whole new line, quotes included: blanks that then reach five columns past the marker would open
// code, so all but one space of them go, and blanks that reach four stay.
for (const [text, caret, moved] of [
  ["> - Alpha \tB\n> - Charlie", 9, { caret: 14, text: "> - Alpha\n> -  B\n> - Charlie" }],
  [">  - Alpha \tB\n>  - Charlie", 10, { caret: 16, text: ">  - Alpha\n>  -  \tB\n>  - Charlie" }],
] as const) {
  want(`v156 ${JSON.stringify(text)} at ${caret}: a quoted tab counted from the line's start, and the key moves`, [
    plainNewlineAt(text, parse, adHoc(text).items, enterAt(text, caret)),
    readBackRefusalAt(text, parse, adHoc(text).items, enterAt(text, caret)),
  ], [moved, undefined]);
}
// Plan v156's group: a definition right before an item and a `>` right before a marker, closed
// families whose cells hold reviewer fixture v37's twelve rows byte for byte, appended right after
// the 335716 earlier case ids, which stay; plan v161's group follows it. A missing cell of either
// family fails the family gate.
const definitionQuote = definitionQuoteMatrix();
const definitionQuoteIds = definitionQuote.cells.map(({ textId }) => textId);
const definitionQuotePlans = allPlans.filter(({ spec }) => spec.id.includes("/dimensions/definition-quote/"));
const definitionQuoteCases = definitionQuotePlans.flatMap(({ specs }) => specs.map(({ id }) => id)).sort((a, b) => a - b);
const definitionQuoteStart = allPlans.findIndex(({ spec }) => spec.id === definitionQuoteIds[0]);
const earlierCases = allPlans.slice(0, definitionQuoteStart).flatMap(({ specs }) => specs.map(({ id }) => id));
want("v156 the group follows every earlier text in one run, its cells in order, its case ids right after the 335716 earlier ones", [
  definitionQuotePlans.map(({ spec }) => spec.id),
  allPlans.slice(definitionQuoteStart, definitionQuoteStart + definitionQuoteIds.length).map(({ spec }) => spec.id),
  definitionQuoteCases.every((id, index) => id === 335716 + index),
  earlierCases.length,
  earlierCases.reduce((most, id) => Math.max(most, id), -1),
], [definitionQuoteIds, definitionQuoteIds, true, 335716, 335715]);
want("v156 the families are closed: 26 cells, none repeated; a missing definition or tight-quote cell fails the family gate", [
  new Set(definitionQuoteIds).size,
  pieceFamilyErrors(set.plans.filter(({ spec }) => spec.id !== definitionQuoteIds[0])),
  pieceFamilyErrors(set.plans.filter(({ spec }) => spec.id !== definitionQuoteIds[definitionQuoteIds.length - 1])),
], [26, [`piece-family cell has 0 texts: ${definitionQuoteIds[0]}`], [`piece-family cell has 0 texts: ${definitionQuoteIds[definitionQuoteIds.length - 1]}`]]);
const definitionQuotePlan = (text: string) => {
  const found = definitionQuotePlans.filter(({ spec }) => spec.text === text);
  assert.equal(found.length, 1, `${JSON.stringify(text)} is one text of plan v156's group`);
  return found[0];
};
// The ten rows that must move: Dispatch's reader reads each row's items in the model's own result,
// a blank line before an emptied marker right after a definition, and every quote boundary of a
// `>` with no space after it kept on the new line; the caret right before `b`, or at the end.
for (const [row, text, caret, items, tail] of [
  ["D-def-item", "[r]: /u\n- b", 10, [["", 1], ["b", 1]], "b"],
  ["D-def-quote", "[r]: /u\n- > - b", 14, [["", 1], ["", 2], ["b", 2]], "b"],
  ["D-def-top-quote", "[r]: /u\n> - b", 12, [["", 1], ["b", 1]], "b"],
  ["D-def-in-quote", "> [r]: /u\n> - b", 14, [["", 1], ["b", 1]], "b"],
  ["D-def-in-item", "- [r]: /u\n  - b", 14, [["", 1], ["", 2], ["b", 2]], "b"],
  ["Q-nospace-start", ">- > - b", 7, [["", 1], ["", 2], ["b", 2]], "b"],
  ["Q-nospace-end", ">- > - b", 8, [["", 1], ["b", 2], ["", 2]], ""],
  ["Q-nospace-num", ">1. > 1. b", 9, [["", 1], ["", 2], ["b", 2]], "b"],
  ["Q-nospace-in-item", "- >- > - b", 9, [["", 1], ["", 2], ["", 3], ["b", 3]], "b"],
  ["Q-nospace-tab", ">-\t> - b", 7, [["", 1], ["", 2], ["b", 2]], "b"],
] as const) {
  const { plan, spec } = v92Case(definitionQuotePlan(text).spec.id, "Enter", caret);
  const moved = plainNewlineAt(text, parse, plan.items, spec);
  want(`v156 ${row}: the key moves, its result reads the row's items, and only ${JSON.stringify(tail)} follows its caret`, [
    moved === undefined ? undefined : read(moved.text).map(([words, , depth]) => [words, depth]),
    moved === undefined ? undefined : moved.text.slice(moved.caret),
    readBackRefusalAt(text, parse, plan.items, spec),
  ], [items, tail, undefined]);
}
// The two controls keep their exact texts and carets: a blank line already after the definition,
// and a quote that takes its space.
for (const [row, text, caret, moved] of [
  ["D-def-blank", "[r]: /u\n\n- b", 11, { caret: 14, text: "[r]: /u\n\n- \n- b" }],
  ["Q-space-start", "> - > - b", 8, { caret: 17, text: "> - > - \n>   > - b" }],
] as const) {
  const { plan, spec } = v92Case(definitionQuotePlan(text).spec.id, "Enter", caret);
  want(`v156 ${row}: the key moves to the row's exact text and caret`, [
    plainNewlineAt(text, parse, plan.items, spec),
    readBackRefusalAt(text, parse, plan.items, spec),
  ], [moved, undefined]);
}
// Plan v161's group, right after plan v156's, so every earlier case id stays: a closed family of
// four texts at whose places reviewer fixture v39's five H-chain rows are keys. Plan v165's group
// follows it, so its span stays where it was: one run of case ids right after plan v156's, ending
// right before plan v165's first. A missing cell fails the family gate.
const hChain = hChainMatrix();
const hChainIds = hChain.cells.map(({ textId }) => textId);
const hChainPlans = allPlans.filter(({ spec }) => spec.id.includes("/dimensions/h-chain/"));
const hChainCases = hChainPlans.flatMap(({ specs }) => specs.map(({ id }) => id)).sort((a, b) => a - b);
const hChainStart = allPlans.findIndex(({ spec }) => spec.id === hChainIds[0]);
const rawIntent = rawIntentMatrix();
const rawIntentIds = rawIntent.cells.map(({ textId }) => textId);
const rawIntentPlans = allPlans.filter(({ spec }) => spec.id.includes("/dimensions/raw-intent/"));
const rawIntentCases = rawIntentPlans.flatMap(({ specs }) => specs.map(({ id }) => id)).sort((a, b) => a - b);
want("v161 the group follows plan v156's in one run, its cells in order, its case ids right after plan v156's and right before plan v165's", [
  hChainPlans.map(({ spec }) => spec.id),
  allPlans.slice(hChainStart, hChainStart + hChainIds.length).map(({ spec }) => spec.id),
  hChainStart === definitionQuoteStart + definitionQuoteIds.length,
  hChainCases.every((id, index) => id === (definitionQuoteCases.at(-1) ?? 0) + 1 + index),
  allPlans[hChainStart + hChainIds.length]?.spec.id,
  rawIntentCases[0],
], [hChainIds, hChainIds, true, true, rawIntentIds[0], (hChainCases.at(-1) ?? 0) + 1]);
console.log(`v161 H-chain group: case ids ${hChainCases[0]}–${hChainCases.at(-1)}, ${hChainCases.length} cases over ${hChainPlans.length} texts`);
want("v161 the family is closed: 4 cells, none repeated; a missing first or last cell fails the family gate", [
  new Set(hChainIds).size,
  pieceFamilyErrors(set.plans.filter(({ spec }) => spec.id !== hChainIds[0])),
  pieceFamilyErrors(set.plans.filter(({ spec }) => spec.id !== hChainIds[hChainIds.length - 1])),
], [4, [`piece-family cell has 0 texts: ${hChainIds[0]}`], [`piece-family cell has 0 texts: ${hChainIds[hChainIds.length - 1]}`]]);
// The five rows, each the model's own move at a generated place of its text: at the end of
// Charlie's words a new empty item of Charlie's list; at their start Charlie's marker left empty
// with a blank line before it, since no empty item can interrupt Bravo's words in raw GFM. Raw GFM
// then reads Bravo's own sublist in each result, and the key changes something.
for (const [row, id, text, caret, moved, words] of [
  ["H-chain-end", "bullet/dimensions/h-chain/plain", "- Alpha\n  - \n    - Bravo\n      - Charlie", 40,
    { caret: 49, text: "- Alpha\n  - \n    - Bravo\n      - Charlie\n      - " }, ["Charlie", ""]],
  ["H-chain-end-num", "mixed/dimensions/h-chain/numbered", "- Alpha\n  - \n    1. Bravo\n       1. Charlie", 43,
    { caret: 54, text: "- Alpha\n  - \n    1. Bravo\n       1. Charlie\n       2. " }, ["Charlie", ""]],
  ["H-chain-end-quote", "bullet/dimensions/h-chain/quoted", "> - Alpha\n>   - \n>     - Bravo\n>       - Charlie", 48,
    { caret: 59, text: "> - Alpha\n>   - \n>     - Bravo\n>       - Charlie\n>       - " }, ["Charlie", ""]],
  ["H-chain-end-blank", "bullet/dimensions/h-chain/blank", "- Alpha\n  - \n    - Bravo\n\n      - Charlie", 41,
    { caret: 50, text: "- Alpha\n  - \n    - Bravo\n\n      - Charlie\n      - " }, ["Charlie", ""]],
  ["H-chain-start", "bullet/dimensions/h-chain/plain", "- Alpha\n  - \n    - Bravo\n      - Charlie", 33,
    { caret: 43, text: "- Alpha\n  - \n    - Bravo\n\n      - \n      - Charlie" }, ["", "Charlie"]],
] as const) {
  const { plan, spec } = v92Case(id, "Enter", caret);
  const result = plainNewlineAt(plan.spec.text, parse, plan.items, spec);
  want(`v161 ${row}: the key moves to the row's exact text and caret, and raw GFM reads Bravo's sublist`, [
    plan.spec.text,
    result,
    result === undefined ? undefined : read(result.text).filter(([, parent]) => parent === "Bravo").map(([word]) => word),
    readBackRefusalAt(plan.spec.text, parse, plan.items, spec),
  ], [text, moved, words, undefined]);
}
// Plan v251: the empty item under Alpha's words that holds Bravo splits as O3 says, where plan v163
// lifted it: a new empty item right before it, and the split item, which keeps Bravo and Charlie,
// on the next line with the caret at its end, so Zed typed there holds them.
for (const [row, id, text, caret, moved] of [
  ["H-lift-bullet-marker", "bullet/dimensions/h-chain/plain", "- Alpha\n  - \n    - Bravo\n      - Charlie", 10,
    { caret: 18, text: "- Alpha\n\n  - \n  - \n    - Bravo\n      - Charlie" }],
  ["H-lift-bullet-end", "bullet/dimensions/h-chain/plain", "- Alpha\n  - \n    - Bravo\n      - Charlie", 12,
    { caret: 18, text: "- Alpha\n\n  - \n  - \n    - Bravo\n      - Charlie" }],
  ["H-lift-num-marker", "mixed/dimensions/h-chain/numbered", "- Alpha\n  - \n    1. Bravo\n       1. Charlie", 10,
    { caret: 18, text: "- Alpha\n\n  - \n  - \n    1. Bravo\n       1. Charlie" }],
  ["H-lift-num-end", "mixed/dimensions/h-chain/numbered", "- Alpha\n  - \n    1. Bravo\n       1. Charlie", 12,
    { caret: 18, text: "- Alpha\n\n  - \n  - \n    1. Bravo\n       1. Charlie" }],
  ["H-lift-quote-marker", "bullet/dimensions/h-chain/quoted", "> - Alpha\n>   - \n>     - Bravo\n>       - Charlie", 14,
    { caret: 25, text: "> - Alpha\n>\n>   - \n>   - \n>     - Bravo\n>       - Charlie" }],
  ["H-lift-quote-end", "bullet/dimensions/h-chain/quoted", "> - Alpha\n>   - \n>     - Bravo\n>       - Charlie", 16,
    { caret: 25, text: "> - Alpha\n>\n>   - \n>   - \n>     - Bravo\n>       - Charlie" }],
  ["H-lift-blank-marker", "bullet/dimensions/h-chain/blank", "- Alpha\n  - \n    - Bravo\n\n      - Charlie", 10,
    { caret: 18, text: "- Alpha\n\n  - \n  - \n    - Bravo\n\n      - Charlie" }],
  ["H-lift-blank-end", "bullet/dimensions/h-chain/blank", "- Alpha\n  - \n    - Bravo\n\n      - Charlie", 12,
    { caret: 18, text: "- Alpha\n\n  - \n  - \n    - Bravo\n\n      - Charlie" }],
] as const) {
  const { plan, spec } = v92Case(id, "Enter", caret);
  const result = plainNewlineAt(plan.spec.text, parse, plan.items, spec);
  const typed = result === undefined ? undefined : `${result.text.slice(0, result.caret)}Zed${result.text.slice(result.caret)}`;
  want(`v251 ${row}: the empty holder of Bravo splits as O3, with its exact text and caret and its descendants held after Zed`, [
    plan.spec.text,
    offsetOf(plan.items, spec.from),
    newlineIntentAt(plan.spec.text, parse, plan.items, spec),
    result,
    plainMoveAt(plan.spec.text, parse, plan.items, spec),
    readBackRefusalAt(plan.spec.text, parse, plan.items, spec),
    result === undefined ? undefined : read(result.text).map(([words, parent, depth]) => [words, parent, depth]),
    typed === undefined ? undefined : read(typed).map(([words, parent, depth]) => [words, parent, depth]),
  ], [
    text,
    caret,
    { form: 2, operation: "O3" },
    moved,
    moved.text,
    undefined,
    [["Alpha", null, 1], ["", "Alpha", 2], ["", "Alpha", 2], ["Bravo", "", 3], ["Charlie", "Bravo", 4]],
    [["Alpha", null, 1], ["", "Alpha", 2], ["Zed", "Alpha", 2], ["Bravo", "Zed", 3], ["Charlie", "Bravo", 4]],
  ]);
}
for (const [number, text, expected] of [
  ["1", "- Alpha\n- \n  1. kid", "- Alpha\n  - 1. kid"],
  ["01", "- Alpha\n- \n  01. kid", "- Alpha\n  - \n    01. kid"],
  ["10", "- Alpha\n- \n  10. kid", "- Alpha\n  - \n    10. kid"],
] as const) {
  const { items } = adHoc(text);
  const spec = caretAt(1, "Tab");
  const plain = plainMoveAt(text, parse, items, spec);
  want(`v163 Tab with numbered child ${number}: only a lone 1 joins the marker line, and kid stays an item`, [
    offsetOf(items, spec.from),
    plain,
    readBackRefusalAt(text, parse, items, spec),
    read(blankBeforeMarkerOnlyLines(plain, parse)).map(([words, parent, depth]) => [words, parent, depth]),
  ], [
    10,
    expected,
    undefined,
    [["Alpha", null, 1], ["", "Alpha", 2], ["kid", "", 3]],
  ]);
}
want("v165 the group keeps its span after plan v161's and before the appended intent rows", [
  rawIntentPlans.map(({ spec }) => spec.id),
  allPlans.slice(hChainStart + hChainIds.length, hChainStart + hChainIds.length + rawIntentIds.length).map(({ spec }) => spec.id),
  rawIntentCases.every((id, index) => id === (hChainCases.at(-1) ?? 0) + 1 + index),
  allPlans[hChainStart + hChainIds.length + rawIntentIds.length]?.spec.id,
], [rawIntentIds, rawIntentIds, true, "bullet/dimensions/newline-intent/f1-child"]);
console.log(`v165 raw-intent group: case ids ${rawIntentCases[0]}–${rawIntentCases.at(-1)}, ${rawIntentCases.length} cases over ${rawIntentPlans.length} texts`);
const bulNumId = rawIntent.cells.find(({ input }) => input === "bul-num")?.textId ?? "";
const withoutExactCaret = set.plans.map((plan) =>
  plan.spec.id !== bulNumId ? plan : { ...plan, cases: plan.cases.filter((each) => !(each.key === "Enter" && offsetOf(plan.items, each.from) === 15)) });
want("v165 the family is closed: 12 inputs, none repeated, for 14 rows; a missing first or last cell, or a row's missing exact offset, fails the family gate", [
  new Set(rawIntentIds).size,
  RAW_INTENT_ROWS.length,
  pieceFamilyErrors(set.plans.filter(({ spec }) => spec.id !== rawIntentIds[0])),
  pieceFamilyErrors(set.plans.filter(({ spec }) => spec.id !== rawIntentIds[rawIntentIds.length - 1])),
  pieceFamilyErrors(withoutExactCaret),
], [
  12,
  14,
  [`piece-family cell has 0 texts: ${rawIntentIds[0]}`],
  [`piece-family cell has 0 texts: ${rawIntentIds[rawIntentIds.length - 1]}`],
  [`raw-intent row N1-bul-num-start has no Enter at 15: ${bulNumId}`],
]);
// Raw GFM's items as reviewer fixture v43's rows read them: each item's first paragraph's words
// with their line breaks, or "" where its first block is no paragraph, and its depth.
const rawItemDepths = (text: string): [string, number][] => {
  const words = (node: MdNode): string => node.value ?? (node.children ?? []).map(words).join("");
  const out: [string, number][] = [];
  const visit = (node: MdNode, depth: number) => {
    const inner = depth + Number(node.type === "listItem");
    const first = node.children?.[0];
    if (node.type === "listItem") out.push([first?.type === "paragraph" ? words(first) : "", inner]);
    for (const child of node.children ?? []) visit(child, inner);
  };
  visit(parse(text), 0);
  return out;
};
const rawIntentRows: Record<string, readonly [text: string, expect: string, expectCaret: number, items: readonly (readonly [string, number])[], typed: readonly (readonly [string, number])[] | null]> = {
  "N1-num-end": ["1. A\n   1. \n   2. C", "1. A\n\n   1. \n   2. C\n   3. ", 27, [["A", 1], ["", 2], ["C", 2], ["", 2]], [["A", 1], ["", 2], ["C", 2], ["Zed", 2]]],
  "N1-bul-num-end": ["- A\n  1. \n  2. C", "- A\n\n  1. \n  2. C\n  3. ", 23, [["A", 1], ["", 2], ["C", 2], ["", 2]], [["A", 1], ["", 2], ["C", 2], ["Zed", 2]]],
  "N1-bul-num-start": ["- A\n  1. \n  2. C", "- A\n\n  1. \n  2. \n  3. C", 22, [["A", 1], ["", 2], ["", 2], ["C", 2]], null],
  "N1-star-num-end": ["- A\n  *\n  2. C", "- A\n\n  *\n  2. C\n  3. ", 21, [["A", 1], ["", 2], ["C", 2], ["", 2]], [["A", 1], ["", 2], ["C", 2], ["Zed", 2]]],
  "N1-chain-para-end": ["- A\n  - \n    C", "- A\n\n  - \n    C\n  - ", 20, [["A", 1], ["C", 2], ["", 2]], [["A", 1], ["C", 2], ["Zed", 2]]],
  "N1-chain-para-star": ["- A\n  *\n    C", "- A\n\n  *\n    C\n  * ", 19, [["A", 1], ["C", 2], ["", 2]], [["A", 1], ["C", 2], ["Zed", 2]]],
  "N1-num-end-quote": ["> 1. A\n>    1. \n>    2. C", "> 1. A\n>\n>    1. \n>    2. C\n>    3. ", 36, [["A", 1], ["", 2], ["C", 2], ["", 2]], [["A", 1], ["", 2], ["C", 2], ["Zed", 2]]],
  "N1-dash-chain-end": ["- A\n  - -\n    2. C", "- A\n\n  - -\n    2. C\n    3. ", 27, [["A", 1], ["", 2], ["", 3], ["C", 3], ["", 3]], [["A", 1], ["", 2], ["", 3], ["C", 3], ["Zed", 3]]],
  "N1-dash-chain-start": ["- A\n  - -\n    2. C", "- A\n\n  - -\n    2. \n    3. C", 26, [["A", 1], ["", 2], ["", 3], ["", 3], ["C", 3]], null],
  "N2-num-start": ["1. A\n   1. \n      1. C", "1. A\n\n   1. \n      1. \n      2. C", 32, [["A", 1], ["", 2], ["", 3], ["C", 3]], null],
  "N2-star-start": ["* A\n  * \n    * C", "* A\n\n  * \n    * \n    * C", 23, [["A", 1], ["", 2], ["", 3], ["C", 3]], null],
  "N2-plus-start": ["+ A\n  + \n    + C", "+ A\n\n  + \n    + \n    + C", 23, [["A", 1], ["", 2], ["", 3], ["C", 3]], null],
  "N2-star-chain-dash": ["- A\n  *\n    - C", "- A\n\n  *\n    - \n    - C", 22, [["A", 1], ["", 2], ["", 3], ["C", 3]], null],
  "N2-para-sublist": ["- A\n  - \n    B\n    - D", "- A\n\n  - \n    B\n\n    - \n    - D", 30, [["A", 1], ["B", 2], ["", 3], ["D", 3]], null],
};
want("v165 every N1 and N2 row of reviewer fixture v44 has its model row", RAW_INTENT_ROWS.map(({ row }) => row).sort(), Object.keys(rawIntentRows).sort());
for (const { caret, input, row } of RAW_INTENT_ROWS) {
  const [text, expect, expectCaret, items, typed] = rawIntentRows[row];
  const { plan, spec } = v92Case(rawIntent.cells.find((cell) => cell.input === input)?.textId ?? "", "Enter", caret);
  const result = plainNewlineAt(plan.spec.text, parse, plan.items, spec);
  want(`v165 ${row}: the key moves to the row's exact text and caret, raw GFM reads its new item, and typed words stay in it`, [
    plan.spec.text,
    result,
    plainMoveAt(plan.spec.text, parse, plan.items, spec),
    readBackRefusalAt(plan.spec.text, parse, plan.items, spec),
    result === undefined ? undefined : rawItemDepths(result.text),
    typed === null || result === undefined ? null : rawItemDepths(`${result.text.slice(0, result.caret)}Zed${result.text.slice(result.caret)}`),
  ], [text, { caret: expectCaret, text: expect }, expect, undefined, items, typed]);
}
// Plan v166 settles plan v160's three N-chain rows: raw GFM reads the plain form's `     - ` as a
// heading underline of a's words, and the new empty item is lost; a blank line before the emptied
// marker would end the `1.` chain item in the box's reading and move kid out of it. So the blank
// line goes before the chain line, and both readings hold the new item and kid in the `1.` item.
// The caret stands before kid, where typed words would join kid.
for (const caret of [10, 16, 17]) {
  const { plan, spec } = v92Case("mixed/dimensions/spec-v84/numbered-child", "Enter", caret);
  const result = plainNewlineAt(plan.spec.text, parse, plan.items, spec);
  want(`v165 N-chain-num-${caret}: the key writes a blank line before the chain line, and raw GFM reads the new item and kid in the 1. item`, [
    plan.spec.text,
    result,
    plainMoveAt(plan.spec.text, parse, plan.items, spec),
    readBackRefusalAt(plan.spec.text, parse, plan.items, spec),
    result === undefined ? undefined : rawItemDepths(result.text),
  ], [
    numberedChild,
    { caret: 26, text: "- a\n\n  1.\t\n     - \n     - kid" },
    "- a\n\n  1.\t\n     - \n     - kid",
    undefined,
    [["a", 1], ["", 2], ["", 3], ["kid", 3]],
  ]);
}
for (const [marked, expected, position] of [
  ["- One\n\n  Two‸", "- One\n\n  Two\n- ", 11],
  ["- One\n\n  ‸Two", "- One\n\n- Two", 8],
  ["1. One\n\n   ‸Two", "1. One\n\n2. Two", 8],
] as const) {
  const text = marked.replace("‸", "");
  const caret = marked.indexOf("‸");
  const items = itemPlaces(text, parse(text), isReference);
  const place = { item: 0, name: `at-${caret}` as const };
  await editor.open(text, ({ view }) => {
    const own = editorItems(view.state.doc);
    const at = editorPlaceOf(text, items, own, place, "Enter", "caret", true);
    want(`later own paragraph ${JSON.stringify(marked)}: Enter reaches that paragraph`, at, position);
    want(`later own paragraph ${JSON.stringify(marked)}: Tab mappings do not change`, [
      editorPlaceOf(text, items, own, place, "Tab", "caret", true),
      editorPlaceOf(text, items, own, place, "Shift-Tab", "caret", true),
    ], [6, 6]);
    want(`later own paragraph ${JSON.stringify(marked)}: missing editor paragraph is rejected`, (() => {
      try {
        editorPlaceOf(text, items, own.map((item) => ({ ...item, ownParagraphs: item.ownParagraphs.filter(({ block }) => block === 0) })), place, "Enter", "caret", true);
        return false;
      } catch (error) {
        return error instanceof Error;
      }
    })(), true);
    editor.select(view, at, at);
    want(`later own paragraph ${JSON.stringify(marked)}: Enter is taken`, editor.pressKey(view, "Enter").defaultPrevented, true);
    want(`later own paragraph ${JSON.stringify(marked)}: the live document has the intended items and blocks`, [
      editorItems(view.state.doc).map(({ item }) => item),
      editorBlocks(view.state.doc),
    ], [read(expected), readBlocks(expected)]);
  });
}
for (const text of ["- One\n\n  > Two", "- One\n\n  > Later\n  > Two"]) {
  const items = itemPlaces(text, parse(text), isReference);
  await editor.open(text, ({ view }) => {
    want(`nested quote paragraph ${JSON.stringify(text)}: it is not the outer item's later own paragraph`,
      editorPlaceOf(text, items, editorItems(view.state.doc), { item: 0, name: `at-${text.length}` }, "Enter", "caret", true), 6);
  });
}
// O2 (plans v202, v220, v222): the newline key's caret at the end of a line that ends in a hard
// break takes the break's later edge. The editor is pressed after the break, one place past Tab's
// caret there, and its Enter then keeps the break in the split item as the textarea's row writes
// it; a caret between a two-space break's spaces is at no line end and stays before the break.
for (const [text, place, box] of [
  ["- Alpha\n- [Bold\\\n  text](https://x.y)\n- Charlie", { item: 1, name: "line-end" }, "- Alpha\n- [Bold\\\n  ](https://x.y)\n- [text](https://x.y)\n- Charlie"],
  ["- Alpha\n  -\\\n  Bravo\n- Charlie", { item: 0, name: "cont-1-end" }, "- Alpha\n  -\\\n  []()\n- Bravo\n- Charlie"],
] as const) {
  const items = itemPlaces(text, parse(text), isReference);
  await editor.open(text, ({ view }) => {
    const own = editorItems(view.state.doc);
    const enter = editorPlaceOf(text, items, own, place, "Enter", "caret", true);
    const tab = editorPlaceOf(text, items, own, place, "Tab", "caret", true);
    editor.select(view, enter, enter);
    editor.pressKey(view, "Enter");
    want(`O2 hard break ${JSON.stringify(text)}: Enter at the line's end is pressed after the break, Tab before it, and the editor's split reads as the textarea's row`, [
      enter - tab,
      sameItems(joinLinksSplitAtBreaks(editorItems(view.state.doc).map(({ item }) => item)), joinLinksSplitAtBreaks(read(box))),
    ], [1, true]);
  });
}
const twoSpaceBreak = "- a  \n  b\n- c";
const twoSpaceItems = itemPlaces(twoSpaceBreak, parse(twoSpaceBreak), isReference);
await editor.open(twoSpaceBreak, ({ view }) => {
  const own = editorItems(view.state.doc);
  const place = (name: "line-end" | "at-4", key: "Enter" | "Tab") =>
    editorPlaceOf(twoSpaceBreak, twoSpaceItems, own, { item: 0, name }, key, key === "Enter" ? "mid-line" : "caret", true);
  want("O2 a two-space hard break: Enter at the line's end after the break; a caret between its spaces before it, where Tab's stands", [
    place("line-end", "Enter") - place("line-end", "Tab"),
    place("at-4", "Enter") - place("at-4", "Tab"),
  ], [1, 0]);
});
// Section B §2 (plan v251 point 2; table v44 "Words" and its O4 row "Plan v220, F3 shape, caret
// at 8 to 12"): in the seeded editor of `f3-lift-*`, a caret right before the inner marker of
// `  - - ` (2:words-start) stands in the outer item, and Enter there writes the textarea's row; a
// caret in the inner marker still stands in the inner item.
for (const [text, row] of [
  ["- Alpha\n  - - \n      - Bravo", "- Alpha\n\n  - \n  - - \n      - Bravo"],
  ["1. Alpha\n   1. 1. \n         1. Bravo", "1. Alpha\n\n   1. \n   2. 1. \n         1. Bravo"],
] as const) {
  const seed = boxReadingSeed(text, parse);
  assert.ok(seed !== undefined, `${JSON.stringify(text)} is seeded`);
  const items = itemPlaces(text, parse(text), isReference);
  const mapped = { offsetIn: seed.offsetIn, places: seededPlaces(itemPlaces(seed.seed, parse(seed.seed), isReference), seed.filled) };
  const inner = text.indexOf(text.startsWith("1.") ? "1. \n" : "- \n");
  await editor.open(seed.seed, ({ view }) => {
    const own = editorItems(view.state.doc);
    const at = editorPlaceOf(text, items, own, { item: 1, name: "words-start" }, "Enter", "mid-line", true, false, mapped);
    const inMarker = editorPlaceOf(text, items, own, { item: 1, name: `at-${inner + 1}` as const }, "Enter", "mid-line", true, false, mapped);
    editor.select(view, at, at);
    editor.pressKey(view, "Enter");
    want(`B2 f3 ${JSON.stringify(text)}: right before the inner marker the outer item, in the marker the inner one; Enter there writes the row`, [
      at - (own[1].paragraphStart ?? -1),
      inMarker - (own[2].paragraphStart ?? -1),
      sameItems(editorItems(view.state.doc).map(({ item }) => item), read(row)),
    ], [0, 0, true]);
  });
}
// Section B §3b (R7: "a key that changes nothing under R2 or R7 is held to no editor result"): a
// held no-op is not judged through the checked HTML reading that the editor's own key moved
// (`bullet/dimensions/flat/html-7` X3, `empty-last/html-1` X1). A key that acts, or a box that
// changed its text where the model says no change, still fails.
for (const [name, box, stored, docItems, docRaw] of [
  ["X3 flat/html-7", "- Alpha\n- Bravo\n- Charlie\n\n  <custom>\n  literal\n  </custom>", "* Alpha\n* Bravo\n* Charlie\n*\n\n  <custom>\n  literal\n  </custom>\n",
    [["Alpha", null, 1, null], ["Bravo", null, 1, null], ["Charlie", null, 1, null], ["", null, 1, null]], [[HTML_PARAGRAPH, "<custom>\nliteral\n</custom>", "", 1, 0, 4]]],
  ["X1 empty-last/html-1", "- Alpha\n- Bravo\n- \n\n  <pre>\n  literal\n  </pre>", "* Alpha\n* Bravo\n\n\n\n<pre>\n  literal\n  </pre>\n",
    [["Alpha", null, 1, null], ["Bravo", null, 1, null]], [[HTML_PARAGRAPH, "<pre>\n  literal\n  </pre>", null, 0, 0, 2]]],
] as [string, string, string, GfmItem[], Block[]][]) {
  const checked = checkedHtmlBlocks(docRaw, readBlocks(box), readBlocks(stored), stored, docItems, [], readStored);
  const held = (noOp?: Compared["noOp"]) =>
    classOf({ box, docBlocks: checked.blocks, docItems, editor: stored, editorBlocks: checked.stored ?? undefined, htmlReading: checked.reading, noOp });
  want(`B3b ${name}: the HTML reading fails; the held no-op is held-no-op; a key that acts, or a changed box, fails`, [
    checked.reading.valueDiffers,
    held({ kind: "read-back-refusal", kept: true }),
    held(),
    held({ kind: "read-back-refusal", kept: false }),
  ], [1, HELD_NO_OP, "differs", NO_OP_CHANGED]);
}
// Section B §3a (difference (9)): `- Zed` typed into the outer item of `- -<TAB>b` before an HTML
// block (`tab-sinks-html-6`, Enter at 3:line-start) gives the box one item more than the editor,
// which holds `- Zed` as words, so the HTML block stands after one item more in the box. Read at
// (9)'s one edit the HTML reading holds and (9) classes it; an HTML value the box changed fails.
const sinksHtml = "- z\n- a\n  - -\tb\n\n\t\t<div>\n\t\tcode\n\t\t</div>";
const sinksAfterKey = "- z\n- a\n\n  - \n  - -\tb\n\n\t\t<div>\n\t\tcode\n\t\t</div>";
const sinksTyped = "- z\n- a\n\n  - \n  - - Zed\n    -\tb\n\n\t\t<div>\n\t\tcode\n\t\t</div>";
const sinksPlan = adHoc(sinksHtml);
let sinksDocument: { blocks: Block[]; items: GfmItem[]; htmlFirst: number[]; stored: string } = { blocks: [], items: [], htmlFirst: [], stored: "" };
await editor.open(sinksHtml, ({ view, handle }) => {
  const at = editorPlaceOf(sinksHtml, sinksPlan.items, editorItems(view.state.doc), { item: 2, name: "line-start" }, "Enter", "mid-line", true);
  editor.select(view, at, at);
  editor.pressKey(view, "Enter");
  editor.put(view, "keys", "- Zed");
  const own = editorItems(view.state.doc);
  sinksDocument = { blocks: editorBlocks(view.state.doc), items: own.map((each) => each.item), htmlFirst: own.flatMap((each, index) => (each.htmlOnly ? [index] : [])), stored: handle.getMarkdown() };
});
const sinksClass = (box: string) => {
  const typing = { path: "keys", pathDiffers: false, words: "- Zed" } as const;
  const typedAt = box.indexOf("Zed");
  const reading = htmlReadingOfBox(box, parse, readBlocks, (blocks) =>
    checkedHtmlBlocks(sinksDocument.blocks, blocks, readBlocks(sinksDocument.stored), sinksDocument.stored, sinksDocument.items, sinksDocument.htmlFirst, readStored), { typedAt, typing });
  return [reading.reading.valueDiffers, classOf({
    afterTyping: true, beforeKey: sinksHtml, beforeTyping: { caret: 18, text: sinksAfterKey }, box, docBlocks: reading.blocks, docItems: reading.items ?? sinksDocument.items,
    editor: sinksDocument.stored, editorBlocks: reading.stored ?? undefined, htmlReading: reading.reading, scope: "mid-line", typedAt, typing,
  })];
};
want("B3a (9) `- Zed` before an HTML block: the HTML read at (9)'s one edit, (9) the class; a changed HTML value fails", [
  sinksDocument.items,
  sinksClass(sinksTyped),
  sinksClass(sinksTyped.replace("\t\tcode", "\t\tcxde")),
], [[["z", null, 1, null], ["a", null, 1, null], ["", "a", 2, null], ["- Zed", "a", 2, null], ["b", "- Zed", 3, null]], [0, "typed-syntax"], [1, "differs"]]);
// Section B §1 and §6 (difference (3) at the key stage, plan v126, spec v37's Shift-Tab): the
// editor's item holds an empty first paragraph and then a paragraph that the textarea holds as
// its words; with that paragraph folded in, the textarea reads as the document, and the stored
// Markdown writes the marker alone before a blank line, inside a quote the quotes alone. Shift-Tab
// lifting such an item (`blank-child-para`, `readback-review-quote-lazy` with its lazy line) and
// Enter in a quote (`blank-paragraph/quotes`) are the writer's defect. Another word in that
// paragraph, the same state after Tab (plan v251 point 4 keeps Tab out), and a stored Markdown
// with words after the marker's line still differ.
const liftPara = { beforeKey: "- Alpha\n- Echo\n\n    - \n\n  Para\n- Charlie", box: "- Alpha\n- Echo\n\n- \n  Para\n- Charlie", editor: "* Alpha\n* Echo\n*\n\n  Para\n* Charlie\n",
  docItems: [["Alpha", null, 1, null], ["Echo", null, 1, null], ["", null, 1, null], ["Charlie", null, 1, null]] as GfmItem[], docBlocks: [["paragraph", "Para", "", 1, 0, 3]] as Block[] };
const liftLazy = { beforeKey: "> - p\n>   - a\n>   -\n>\n>     para\n    - x", box: "> - p\n>   - a\n> - \n>     para\n    - x", editor: "> * p\n>   * a\n> *\n>\n>   para - x\n",
  docItems: [["p", null, 1, null], ["a", "p", 2, null], ["", null, 1, null]] as GfmItem[], docBlocks: [["blockquote", "", null, 0, 0, 0], ["paragraph", "para - x", "", 1, 1, 3]] as Block[] };
const quotedPara = { beforeKey: "> - Alpha\n>\n>   Para\n> - Bravo\n> - Charlie", box: "> - Alpha\n>\n> - \n>   Para\n> - Bravo\n> - Charlie", editor: "> * Alpha\n> *\n>\n>   Para\n> * Bravo\n> * Charlie\n",
  docItems: [["Alpha", null, 1, null], ["", null, 1, null], ["Bravo", null, 1, null], ["Charlie", null, 1, null]] as GfmItem[], docBlocks: [["blockquote", "", null, 0, 0, 0], ["paragraph", "Para", "", 1, 1, 2]] as Block[], keyItem: 1 };
want("B1 (3) at the key stage: Shift-Tab's lift into the holder's later paragraph, in a quote with a lazy line, and Enter in a quote are the writer's defect", [
  classOf({ ...liftPara, key: "Shift-Tab", scope: "selection" }),
  classOf({ ...liftPara, key: "Shift-Tab" }),
  classOf({ ...liftLazy, key: "Shift-Tab" }),
  classOf(quotedPara),
], ["editor-defect", "editor-defect", "editor-defect", "editor-defect"]);
want("B1 (3) controls: another word in the paragraph, Tab, words after the stored marker line, a lazy line's other words", [
  classOf({ ...liftPara, docBlocks: [["paragraph", "Para more", "", 1, 0, 3]], key: "Shift-Tab" }),
  classOf({ ...liftPara, key: "Tab" }),
  classOf({ ...quotedPara, editor: quotedPara.editor.replace("> *\n>\n", "> *\n>   x\n>\n") }),
  classOf({ ...liftLazy, docBlocks: [liftLazy.docBlocks[0], ["paragraph", "para - y", "", 1, 1, 3]], key: "Shift-Tab" }),
], ["differs", "differs", "differs", "differs"]);
// Section B §6 (`numbered/dimensions/blank-paragraph/html-*`): the stored Markdown loses the HTML
// block's owner with the paragraph's, so the HTML reading's round trip fails; judged again against
// the editor's own document (`againstOwnDocument`), the HTML-only paragraph is the block it faces
// and difference (3)'s state is the writer's defect. A later paragraph the key changed still fails.
const htmlPara = "1. Alpha\n\n2. \n   Para\n2. Bravo\n3. Charlie\n\n   <pre>\n   literal\n   </pre>";
const htmlParaStored = "1. Alpha\n2.\n\n   Para\n3. Bravo\n4. Charlie\n\n   <pre>\n   literal\n   </pre>\n";
const htmlParaItems: GfmItem[] = [["Alpha", null, 1, null], ["", null, 1, null], ["Bravo", null, 1, null], ["Charlie", null, 1, null]];
const htmlParaAgain = (paragraph: string) => {
  const raw: Block[] = [["paragraph", paragraph, "", 1, 0, 2], [HTML_PARAGRAPH, "<pre>\nliteral\n</pre>", "Charlie", 1, 0, 4]];
  const checked = checkedHtmlBlocks(raw, readBlocks(htmlPara), readBlocks(htmlParaStored), htmlParaStored, htmlParaItems, [], readStored);
  const judged = againstOwnDocument({ blocks: checked.asGfm, items: htmlParaItems }, htmlParaStored, checked.reading);
  return [checked.reading.roundTripDiffers, classify({
    afterTyping: false, atKey: undefined, beforeKey: "1. Alpha\n\n   Para\n2. Bravo\n3. Charlie\n\n   <pre>\n   literal\n   </pre>", beforeTyping: undefined,
    docItems: htmlParaItems, htmlReading: judged.htmlReading, key: "Enter", keyCaret: undefined, keyItem: 1, leaves, parse, read, readBlocks,
    scope: "caret", shape: "fixture", textareaBlocks: readBlocks(htmlPara), textareaItems: read(htmlPara), textareaText: htmlPara, typedAt: undefined,
  }, judged.editor, true, true)];
};
want("B6 (3) before HTML after the list, judged against the document: the writer's defect; another word in the paragraph differs", [
  htmlParaAgain("Para"),
  htmlParaAgain("Para more"),
], [[1, "editor-defect"], [1, "differs"]]);
// Section B §7 (plan v250: `dash-chain` is difference (2)): Enter before `C` in `- A` / `  - -` /
// `    2. C`, judged against the editor's document, which holds `- 2.` as an item's words: that
// item of marker words alone stays in the chain's run. A marker the text did not hold as a word
// (`7.`) or another word there is no (2).
const dashKey = { beforeKey: "- A\n  - -\n    2. C", box: "- A\n\n  - -\n    2. \n    3. C", scope: "mid-line" } as const;
const dashKeyTyped = { ...dashKey, afterTyping: true, beforeTyping: { caret: 26, text: dashKey.box }, box: "- A\n\n  - -\n    2. \n    3. ZedC", typing: { path: "keys", pathDiffers: false, words: "Zed" } } as const;
want("B7 (2) dash-chain at the key and typed: the marker-words item in the run; another marker or a word there differs", [
  read("* A\n  * \\- 2.\n  * C\n"),
  classOf({ ...dashKey, editor: "* A\n  * \\- 2.\n  * C\n" }),
  classOf({ ...dashKeyTyped, editor: "* A\n  * \\- 2.\n  * ZedC\n" }),
  classOf({ ...dashKey, editor: "* A\n  * \\- 7.\n  * C\n" }),
  classOf({ ...dashKeyTyped, editor: "* A\n  * \\- 2. x\n  * ZedC\n" }),
], [[["A", null, 1, null], ["- 2.", "A", 2, null], ["C", "A", 2, null]], "tab-empty-under-words", "tab-empty-under-words", "differs", "differs"]);
// Section B §9 (`spec-v84/bullet-child`): form 2's blank line makes `  -<TAB>` an item in GFM's
// reading of the box's text, so the moved marker is found by the line it stands on, not by an item
// index. The kept `-<TAB>` line keeps its tab; a moved marker on the wrong line, or with a tab,
// differs.
const bulletChildText = "- a\n  -\t\n    - kid";
const bulletChildItems = itemPlaces(bulletChildText, parse(bulletChildText), isReference);
for (const [name, scope] of [["cont-1-end", "caret"], ["cont-1-start", "mid-line"]] as const) {
  const moved = movedEmptyMarkersAt(bulletChildText, parse, bulletChildItems, { from: { item: 0, name }, key: "Enter", scope });
  const bulletChild = (box: string) => classOf({ beforeKey: bulletChildText, box, editor: "* a\n\n  *\n  * * kid\n", key: "Enter", movedEmptyMarkers: moved, scope });
  want(`B9 bullet-child Enter at 1:${name}: the model's line, then the row same; the marker on the wrong line or with a tab differs`, [
    moved,
    bulletChild("- a\n\n  -\t\n  - \n    - kid"),
    bulletChild("- a\n\n  - \n  -\t\n    - kid"),
    bulletChild("- a\n\n  -\t\n  -\t\n    - kid"),
  ], [[{ line: 2, lines: 4, text: "  - " }], "same", "differs", "differs"]);
}
// Section B §8 (plan v254 point 2: difference (2)): Enter at the end of a lone marker under a
// task's words (`task/lazy-marker-plus`, `-ordered`): the box lifts the line's plain item, which
// never had a box, where the editor holds the marker as Alpha's word and makes a new empty task.
// The empty-task guard leaves that to (2)'s own test. A task that both readings hold whose box the
// textarea drops, a box dropped where no (2) line stands, and a box the textarea gave that item,
// still differ.
want("B8 (2) lazy-marker: the boxless (2) item under a task is (2); a dropped or changed box differs", [
  classOf({ beforeKey: "- [ ] Alpha\n  +\n- [x] Charlie", box: "- [ ] Alpha\n+ \n- [x] Charlie", document: "- [ ] Alpha +\n- [ ] \n- [x] Charlie", editor: "* [ ] Alpha +\n*\n* [x] Charlie\n" }),
  classOf({ beforeKey: "- [ ] Alpha\n  2.\n- [x] Charlie", box: "- [ ] Alpha\n2. \n- [x] Charlie", document: "- [ ] Alpha 2.\n- [ ] \n- [x] Charlie", editor: "* [ ] Alpha 2.\n*\n* [x] Charlie\n" }),
  classOf({ beforeKey: "- [ ] Alpha\n  +\n- [ ] \n- [x] Charlie", box: "- [ ] Alpha\n+ \n- \n- [x] Charlie", document: "- [ ] Alpha +\n- [ ] \n- [ ] \n- [x] Charlie", editor: "* [ ] Alpha +\n*\n*\n* [x] Charlie\n" }),
  classOf({ beforeKey: "- [ ] Alpha\n- [ ] \n- [x] Charlie", box: "- [ ] Alpha\n- \n- [x] Charlie", document: "- [ ] Alpha\n- [ ] \n- [x] Charlie", editor: "* [ ] Alpha\n*\n* [x] Charlie\n" }),
  classOf({ beforeKey: "- [ ] Alpha\n  +\n- [x] Charlie", box: "- [ ] Alpha\n+ [x] \n- [x] Charlie", document: "- [ ] Alpha +\n- [ ] \n- [x] Charlie", editor: "* [ ] Alpha +\n*\n* [x] Charlie\n" }),
], ["tab-empty-under-words", "tab-empty-under-words", "differs", "differs", "differs"]);
// Table v45 (plan v254 point 1, T-task-start-spaces): O3's caret at the start of a task's words
// stands right after the one blank that ends the box, where GFM and the editor start the words,
// so words typed there come before the other blanks (`after-box-spaces-*`). A task with one blank
// or a tab after its box keeps its caret.
for (const [text, caret, after, at, words] of [
  ["- [ ]  b", 0, "- [ ] \n- [ ]  b", 13, "Zed b"],
  ["- [ ]   a b", 8, "- [ ] \n- [ ]   a b", 13, "Zed a b"],
  ["1. [ ]  b", 0, "1. [ ] \n2. [ ]  b", 15, "Zed b"],
  ["> - [ ]  b", 0, "> - [ ] \n> - [ ]  b", 17, "Zed b"],
  ["- [ ] a", 0, "- [ ] \n- [ ] a", 13, "Zeda"],
  ["- [x]\ta", 6, "- [ ] \n- [x]\ta", 13, "Zeda"],
] as const) {
  const move = plainNewlineAt(text, parse, adHoc(text).items, { from: { item: 0, name: `at-${caret}` as const }, key: "Enter", scope: "mid-line" });
  want(`B4 v45 O3 ${JSON.stringify(text)} at ${caret}: the model's text and caret, and the words typed there`, [
    move,
    move === undefined ? undefined : proseWords(read(independentTypingAt(move.text, move.caret, "Zed", parse))[1]?.[0] ?? ""),
  ], [{ caret: at, text: after }, words]);
}
// Section B §10 (plan v254 point 3): the 8 texts whose seed (plan v139) left the filled paragraph
// open to the next line (`Qqq C`, `Qqq \*`, `Qqq 2.`) or left a marker line under words unfilled
// (`D 1.`). The seed ends the filled paragraph, and gives a marker line it does not fill the box's
// blank line before it, so the seeded editor reads as the box's reading, the baseline's own check;
// the seed that does not end the paragraph fails that check.
const seedCheck = async (seed: string, spaced: string) => {
  let reads = false;
  await editor.open(seed, ({ view }) => {
    reads = sameItems(editorItems(view.state.doc).map(({ item }) => item), read(spaced)) && sameBlocks(editorBlocks(view.state.doc), readBlocks(spaced));
  });
  return reads;
};
for (const [text, seed, open] of [
  ["- A\n  - \n    C", "- A\n\n  - \n    C", "- A\n  - Qqq\n    C"],
  ["- A\n  *\n    C", "- A\n\n  *\n    C", "- A\n  * Qqq\n    C"],
  ["- A\n  - \n    B\n    - D", "- A\n\n  - \n    B\n    - D", "- A\n  - Qqq\n    B\n    - D"],
  ["1. A\n   1. \n      1. C\n      2. D\n         1. ", "1. A\n   1. Qqq\n      1. C\n      2. D\n\n         1. ", "1. A\n   1. Qqq\n      1. C\n      2. D\n         1. "],
  ["* Alpha\n  * \n    * \n      * Bravo", "* Alpha\n  * Qqq\n\n    * \n      * Bravo", "* Alpha\n  * Qqq\n    * \n      * Bravo"],
  ["+ Alpha\n  + \n    + \n      + Bravo", "+ Alpha\n  + Qqq\n\n    + \n      + Bravo", "+ Alpha\n  + Qqq\n    + \n      + Bravo"],
  ["1. Alpha\n   1. \n      1. \n         1. Bravo", "1. Alpha\n   1. Qqq\n\n      1. \n         1. Bravo", "1. Alpha\n   1. Qqq\n      1. \n         1. Bravo"],
  ["1. A\n   * \n      2. ", "1. A\n   * Qqq\n\n      2. ", "1. A\n   * Qqq\n      2. "],
] as const) {
  const spaced = blankBeforeMarkerOnlyLines(text, parse);
  const made = boxReadingSeed(text, parse)?.seed;
  want(`B10 seed ${JSON.stringify(text)}: ends the filled paragraph and reads as the box's reading; the open seed does not`, [
    made,
    made === undefined ? undefined : await seedCheck(made, spaced),
    await seedCheck(open, spaced),
  ], [seed, true, false]);
}
// The text's places map into the seed's items past the blank line it put in: in `f3-star-run`,
// the filled line's start and the start of the line after the blank stand in their own items.
const starRun = "* Alpha\n  * \n    * \n      * Bravo";
const starRunSeed = boxReadingSeed(starRun, parse);
assert.ok(starRunSeed !== undefined, "f3-star-run is seeded");
const starRunMapped = { offsetIn: starRunSeed.offsetIn, places: seededPlaces(itemPlaces(starRunSeed.seed, parse(starRunSeed.seed), isReference), starRunSeed.filled) };
await editor.open(starRunSeed.seed, ({ view }) => {
  const own = editorItems(view.state.doc);
  const items = itemPlaces(starRun, parse(starRun), isReference);
  want("B10 seed f3-star-run: the text's line starts map into their seed items", [
    editorPlaceOf(starRun, items, own, { item: 0, name: "at-8" }, "Enter", "mid-line", true, false, starRunMapped) - (own[1].paragraphStart ?? -1),
    editorPlaceOf(starRun, items, own, { item: 0, name: "at-13" }, "Enter", "mid-line", true, false, starRunMapped) - (own[2].paragraphStart ?? -1),
  ], [0, 0]);
});
writerCarrierControls({ read, readBlocks, readStored });
// Plan v255: an HTML-only paragraph that difference (2) leaves at another place in the textarea
// (`top-bullet-html`, Tab: `- z` / `  - ` reads as a heading) faces no block of the textarea's, so
// the prefix restore reads it at its own holder and place in the restored Markdown. Only the
// located loss is undone: Go's Markdown with an HTML line or an item's word changed is not
// restored, and the case still fails.
const ownPlaceText = "- z\n-\n  <div>\n  x\n  </div>";
const ownPlaceBox = "- z\n  - \n    <div>\n    x\n    </div>";
const ownPlaceGo = "- z\n  - <div>\nx\n</div>\n";
let ownPlace: { blocks: Block[]; items: GfmItem[]; htmlFirst: number[] } = { blocks: [], items: [], htmlFirst: [] };
await editor.open(ownPlaceText, ({ view }) => {
  const at = editorPlaceOf(ownPlaceText, adHoc(ownPlaceText).items, editorItems(view.state.doc), { item: 1, name: "line-start" }, "Tab", "caret", true);
  editor.select(view, at, at);
  editor.pressKey(view, "Tab");
  const items = editorItems(view.state.doc);
  ownPlace = { blocks: editorBlocks(view.state.doc), items: items.map((each) => each.item), htmlFirst: items.flatMap((each, index) => (each.htmlOnly ? [index] : [])) };
});
const ownPlaceClass = (stored: string) => {
  const reading = htmlReadingOfBox(ownPlaceBox, parse, readBlocks, (blocks) =>
    checkedHtmlBlocks(ownPlace.blocks, blocks, readBlocks(stored), stored, ownPlace.items, ownPlace.htmlFirst, readStored));
  return [reading.prefixesRestored, classOf({
    beforeKey: ownPlaceText, box: ownPlaceBox, docBlocks: ownPlace.blocks, docItems: ownPlace.items, editor: reading.markdown ?? stored,
    editorBlocks: reading.stored ?? undefined, htmlReading: reading.reading, key: "Tab",
  })];
};
want("v255 R1 restore at the HTML's own place: Go's prefix loss alone is undone, another change is not", [
  ownPlaceClass(ownPlaceGo),
  ownPlaceClass(ownPlaceGo.replace("\nx\n", "\ny\n")),
  ownPlaceClass(ownPlaceGo.replace("- z", "- q")),
], [[1, "tab-empty-under-words"], [0, "differs"], [0, "differs"]]);
want("v255 R1 restore finds a first line whose leading indent the writer dropped (item 33), and only with the later lines exact", [
  restoreHtmlPrefixes("9. a\n    > <pre>\n  code\n  </pre>\n", ["  <pre>\n  code\n  </pre>"])?.markdown,
  restoreHtmlPrefixes("9. a\n    > <pre>\n  codes\n  </pre>\n", ["  <pre>\n  code\n  </pre>"]),
], ["9. a\n    > <pre>\n    >   code\n    >   </pre>\n", undefined]);
// Plan v255: a start whose checked HTML reading fails only in the writer's round trip is compared
// case by case against the editor's document (`task/dimensions/empty-last/html-1`: Go drops the
// empty task's box and the HTML block's prefix). In that text, Enter after `Bravo` judged against
// the document reads as it; a textarea that moved the HTML block out of the item still fails.
const goStartText = "- [ ] Alpha\n- [x] Bravo\n- [ ] \n\n  <pre>\n  literal\n  </pre>";
const goStartStored = "- [ ] Alpha\n- [x] Bravo\n- <pre>\nliteral\n</pre>\n";
const goStartPlan = adHoc(goStartText);
let goStart: { blocks: Block[]; items: GfmItem[]; htmlFirst: number[] } = { blocks: [], items: [], htmlFirst: [] };
let goEnter: { blocks: Block[]; items: GfmItem[]; htmlFirst: number[] } = { blocks: [], items: [], htmlFirst: [] };
await editor.open(withPlaceholders(goStartText, goStartPlan.items), ({ view }) => {
  const ownOf = () => {
    const items = editorItems(view.state.doc);
    return { blocks: editorBlocks(view.state.doc), items: items.map((each) => each.item), htmlFirst: items.flatMap((each, index) => (each.htmlOnly ? [index] : [])) };
  };
  goStart = ownOf();
  const at = editorPlaceOf(goStartText, goStartPlan.items, editorItems(view.state.doc), { item: 1, name: "line-end" }, "Enter", "caret", true);
  editor.select(view, at, at);
  editor.pressKey(view, "Enter");
  goEnter = ownOf();
});
const goStartReading = checkedHtmlBlocks(goStart.blocks, readBlocks(goStartText), readBlocks(goStartStored), goStartStored, goStart.items, goStart.htmlFirst, readStored).reading;
const goEnterStored = "- [ ] Alpha\n- [x] Bravo\n- \n- <pre>\nliteral\n</pre>\n";
const goEnterAgainst = (box: string) => {
  const checked = htmlReadingOfBox(box, parse, readBlocks, (blocks) =>
    checkedHtmlBlocks(goEnter.blocks, blocks, readBlocks(goEnterStored), goEnterStored, goEnter.items, goEnter.htmlFirst, readStored));
  const judged = againstOwnDocument({ blocks: checked.asGfm, items: checked.items ?? goEnter.items }, goEnterStored, checked.reading);
  return classify({
    afterTyping: false, atKey: undefined, beforeKey: goStartText, beforeTyping: undefined, docItems: goEnter.items, htmlReading: judged.htmlReading,
    key: "Enter", keyCaret: undefined, keyItem: 2, leaves, parse, read, readBlocks, scope: "caret", shape: "fixture",
    textareaBlocks: readBlocks(box), textareaItems: read(box), textareaText: box, typedAt: undefined,
  }, judged.editor, true, true);
};
want("v255 writer-only start: compared; judged against the document, Enter reads as it, a moved HTML block fails", [
  goStartReading.roundTripDiffers > 0,
  startHtmlFails(goStartReading),
  startHtmlFails({ ...goStartReading, valueDiffers: 1 }),
  goEnterAgainst("- [ ] Alpha\n- [x] Bravo\n- [ ] \n- [ ] \n\n  <pre>\n  literal\n  </pre>"),
  goEnterAgainst("- [ ] Alpha\n- [x] Bravo\n- [ ] \n- [ ] \n\n<pre>\nliteral\n</pre>"),
], [true, false, true, "same", "differs"]);
// Plan v256 (F3, `thematic-marker/dash-recursive`, Enter in the third marker): Go writes the three
// empty nested items as `- - - `, a thematic break, LINUX-3425 R1's shape, which has no located
// restore. Judged against the editor's document, difference (9) reads that document's own leaves
// (`againstOwnDocument`'s `leaves`): a pasted line break the editor holds as a hard break, and a
// blank line typed in one text that it holds as line feeds, which Markdown writes as hard breaks.
// Without those leaves the case fails; a textarea that lost `Delta`, or a changed word, still fails.
const thematicGo = "- - - \n    - Zed\\\n      \\\n      More\n      - Bravo\n      - Charlie\n      * Delta\n";
const thematicBefore = { caret: 13, text: "- - * \n    * \n      - Bravo\n      - Charlie\n      * Delta" };
const thematicCase = (words: string, path: NonNullable<Compared["typing"]>["path"], held: Leaf[]) => {
  const typed = serializeLeaves(held);
  const own = {
    blocks: [] as Block[],
    items: [["", null, 1, null], ["", "", 2, null], ["", "", 3, null], [typed, "", 3, null], ["Bravo", typed, 4, null], ["Charlie", typed, 4, null], ["Delta", typed, 4, null]] as GfmItem[],
  };
  const documentLeaves: Leaf[][] = [[], [], [], held, ...["Bravo", "Charlie", "Delta"].map((value): Leaf[] => [{ kind: "text", marks: [], value }])];
  return (textarea: string, withLeaves = true) => {
    const judged = againstOwnDocument(own, thematicGo, { admitted: 0, carried: 0, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 0 }, withLeaves ? documentLeaves : undefined);
    return classify({
      afterTyping: true, atKey: undefined, beforeKey: "- - - - Bravo\n      - Charlie\n      * Delta", beforeTyping: thematicBefore, docItems: own.items,
      htmlReading: judged.htmlReading, key: "Enter", keyCaret: undefined, keyItem: 3, leaves, parse, read, readBlocks, scope: "caret", shape: "fixture",
      textareaBlocks: readBlocks(textarea), textareaItems: read(textarea), textareaText: textarea, typedAt: textarea.indexOf("Zed"),
      typing: { path, pathDiffers: false, words },
    }, judged.editor, true, true);
  };
};
const thematicBlank = thematicCase("Zed\n\nMore", "insert-text", [{ kind: "text", marks: [], value: "Zed\n\nMore" }]);
const thematicPasted = thematicCase("Zed\nMore", "paste", [{ kind: "text", marks: [], value: "Zed" }, { kind: "atom", marks: [], value: HARD_BREAK }, { kind: "text", marks: [], value: "More" }]);
const thematicBlankBox = "- - * \n    * Zed\n\n      More\n      - Bravo\n      - Charlie\n      * Delta";
const thematicPastedBox = "- - * \n    * Zed\n      More\n      - Bravo\n      - Charlie\n      * Delta";
want("v256 F3 (9) judged against the document reads its own leaves; without them, with Delta lost, or another word, it fails", [
  thematicBlank(thematicBlankBox),
  thematicPasted(thematicPastedBox),
  thematicBlank(thematicBlankBox, false),
  thematicPasted(thematicPastedBox, false),
  thematicBlank(thematicBlankBox.replace("\n      * Delta", "")),
  thematicPasted(thematicPastedBox.replace("\n      * Delta", "")),
  thematicBlank(thematicBlankBox.replace("Bravo", "Bravx")),
], ["typed-syntax", "typed-syntax", "differs", "differs", "differs", "differs", "differs"]);
const thematicPlans = allPlans.filter(({ spec }) => spec.id.includes("/dimensions/thematic-marker/"));
const thematicCases = thematicPlans.flatMap(({ specs }) => specs.map(({ id }) => id)).sort((a, b) => a - b);
const intentLastCase = allPlans.filter(({ spec }) => spec.id.includes("/dimensions/newline-intent/"))
  .reduce((last, plan) => plan.specs.reduce((last, { id }) => Math.max(last, id), last), 0);
want("thematic marker variants append both phases after every earlier intent case", [
  thematicPlans.map(({ spec }) => spec.id),
  allPlans.filter(({ spec }) => !appendedLast(spec.id)).slice(-4).map(({ spec }) => spec.id),
  thematicCases.length > 0 && thematicCases.every((id, index) => id === intentLastCase + 1 + index),
  Math.max(...thematicPlans.slice(0, 2).flatMap(({ specs }) => specs.map(({ id }) => id))) <
    Math.min(...thematicPlans.slice(2).flatMap(({ specs }) => specs.map(({ id }) => id))),
], [
  ["bullet/dimensions/thematic-marker/dash-adjacent", "bullet/dimensions/thematic-marker/star-adjacent",
    "bullet/dimensions/thematic-marker/dash-recursive", "bullet/dimensions/thematic-marker/star-recursive"],
  ["bullet/dimensions/thematic-marker/dash-adjacent", "bullet/dimensions/thematic-marker/star-adjacent",
    "bullet/dimensions/thematic-marker/dash-recursive", "bullet/dimensions/thematic-marker/star-recursive"],
  true,
  true,
]);
await appendedGroupControls(root);
await heldBlockControls(root);
await ruling6Controls(root);
await chainLineControls(root);
await movedWordsControls(root);
await footnoteListControls(root);
await listRespellControls(root);
await codeBlanksControls(root);
await openHtmlControls(root);
await keptTabBoxControls(root);
await tabBoxWordsControls(root);
await taskBelowAndBreakControls(root);
await markLostControls(root);
await markFamilyModelControls(root);
await markDropControls(root);
await markRespellingControls(root);
await excuseControls(root);
console.log(`${rows} fixtures passed (fixtures, not a Go run)`);
}

// The architect's ruling on `top-numbered-indented-code`: Tab writes the empty `2.` as `   1.`
// under `z`'s words, which the box reads as difference (2)'s empty item, and Dispatch reads the
// code that item holds as words of `z`, a block of another kind that difference (2) does not name,
// so every moving Tab changes nothing. `2. kid` read as words of `z` is the loss that difference
// (2) names, so in `top-numbered-numbered-list-from-2` every moving Tab still moves. In
// `seeds/tester/v203-closing-fence`, a Tab selection that sinks the empty `*` under `Alpha` and
// `ZedBravo` under `Zero` leaves `ZedBravo` inside the fence Dispatch opens in `Zero`, so that key
// changes nothing either. A Tab that sinks the empty `*` alone has Dispatch read the `[y]`
// paragraph of `Zero`, which it read as the box does before the key, as more of `Alpha`'s words,
// so it changes nothing too, while the `Bravo` that `- Bravo` / `    - ` reads as a heading over
// the sunk empty item is the loss difference (2) names, and that Tab still moves.
export async function heldBlockControls(root: string) {
  const { isReference, parse } = await fixtureHelpers(root);
  const set = planSet((text) => itemPlaces(text, parse(text), isReference));
  const tabs = (id: string, moves: (result: string, text: string) => boolean, key: "Tab" | "Shift-Tab" = "Tab") => {
    const plan = set.plans.find(({ spec }) => spec.id === id);
    assert.ok(plan !== undefined, `${id} generated`);
    return plan.cases
      .filter((spec) => spec.key === key && moves(plainMoveAt(plan.spec.text, parse, plan.items, spec), plan.spec.text))
      .map((spec) => readBackRefusalAt(plan.spec.text, parse, plan.items, spec));
  };
  const changes = (result: string, text: string) => result !== text;
  const code = tabs("numbered/dimensions/empty-first-block/top-numbered-indented-code", changes);
  const kid = tabs("numbered/dimensions/empty-first-block/top-numbered-numbered-list-from-2", changes);
  const fence = tabs("seeds/tester/v203-closing-fence", (result) => result === "* [ ] Zero\n  * [ ] Alpha\n    * \n  [y]   ```\n    x\n    ```\n  ```\n\n\n\n  * [x] ZedBravo\n");
  const words = tabs("seeds/tester/v203-closing-fence", (result) => result === "* [ ] Zero\n  * [ ] Alpha\n    * \n  [y]   ```\n    x\n    ```\n  ```\n\n\n\n* [x] ZedBravo\n");
  const heading = tabs("bullet/empty-child-middle", (result) => result === "- Alpha\n  - Bravo\n    - \n  - Charlie\n- Delta");
  // Shift+Tab splits the first chain, and the second chain's item then reads its inner `-` as
  // words that take the next `b` in as a lazy line: a paragraph taken into a chain item's words.
  const lazy = tabs("seeds/tester/v37-line37-chains", (result) => result === "- a\n  -\n  - \n  b\n  - - \n  b\n  - - \n  b", "Shift-Tab");
  want("held block: Tab never leaves the code an empty item holds read as z's words, nor ZedBravo, an item, in a fence, nor Zero's paragraph in Alpha's words, which no chain item starts, and still moves 2. kid, the empty item under Bravo, and a b that a chain item's words take in", [
    code.length, code.filter((refusal) => refusal?.reason !== "moved-item-not-preserved" || refusal.unit !== "2:leaf:0"),
    fence.length, fence.filter((refusal) => refusal?.reason !== "moved-item-not-preserved"),
    words.length, words.filter((refusal) => refusal?.reason !== "outside-block-changed" || refusal.unit !== "3:leaf:0"),
    kid.length, kid.filter((refusal) => refusal !== undefined),
    heading.length, heading.filter((refusal) => refusal !== undefined),
    lazy.length, lazy.filter((refusal) => refusal !== undefined),
  ], [12, [], 20, [], 48, [], 42, [], 60, [], 1, []]);
}

// Ruling 6, narrowed (dispatch://LINUX-2760/comment/d650fe13-be5a-4dad-be84-2ed204bb9989): a
// lifted item joins the parent's list with its marker, the next number or `1` where Dispatch reads
// no item at the parent's line; an item adopted right after an empty one under the lifted words
// takes `1`; a numbered item that Tab puts into a numbered sublist takes its delimiter and next
// number, into a sublist of bullets it counts from 1, and a bullet keeps its bullet, as the
// application does; Shift+Tab over several chains puts the parent's block after each chain into
// the item lifted from that chain. A respelled marker keeps the padding after it, its item's later
// lines moving with its content column (`10. b` sunk as `1. b`), and a moved bare `[x]` takes one
// space, as a moved empty marker does. The lift and join values fail at the model before the ruling.
export async function ruling6Controls(root: string) {
  const { isReference, parse } = await fixtureHelpers(root);
  const at = (text: string, item: number, key: "Tab" | "Shift-Tab" | "Enter", to?: number) => {
    const items = itemPlaces(text, parse(text), isReference);
    const spec = to === undefined
      ? { from: { item, name: "line-end" }, key, scope: "caret" } as const
      : { from: { item, name: "line-start" }, key, scope: "selection", to: { item: to, name: "line-end" } } as const;
    return key === "Enter" ? plainNewlineAt(text, parse, items, spec)?.text : plainMoveAt(text, parse, items, spec);
  };
  want("ruling 6: lifted, adopted and joined items take the list's marker", [
    at("9. a\n\n   - ", 1, "Shift-Tab"),
    at("9. a\n\n   - ", 1, "Enter"),
    at("1. Alpha\n   1. 1. Bravo\n   2. Charlie", 2, "Shift-Tab"),
    at("1. Parent\n   1. First\n   2. \n   3. Tail", 1, "Shift-Tab"),
    at("1. a\n   1) b\n2. c", 2, "Tab"),
    at("1. a\n   - b\n2. c", 2, "Tab"),
    at("- a\n  1. b\n- c", 2, "Tab"),
    at("1. a\n   1. b\n   2.\n      1. kid\n2. c", 4, "Tab"),
    at("- a\n  * b\n- c", 2, "Tab"),
    at("1. Alpha\n   1. Bravo\n   2. \n   3. Charlie\n2. Delta", 2, "Tab", 3),
    at("9. a\n10. b\n\n    para", 1, "Tab"),
    at("- [ ] Alpha\n- [x]\n- [ ] Bravo", 1, "Tab"),
    at("- [ ] Alpha\n  - [x]\n- [ ] Bravo", 1, "Shift-Tab"),
  ], [
    "9. a\n\n10. ",
    "9. a\n\n10. ",
    "1. Alpha\n   1.\n   1. Bravo\n   2. Charlie",
    "1. Parent\n2. First\n   1. \n   1. Tail",
    "1. a\n   1) b\n   2) c",
    "1. a\n   - b\n   1. c",
    "- a\n  1. b\n  - c",
    "1. a\n   1. b\n   2.\n      1. kid\n   2. c",
    "- a\n  * b\n  * c",
    "1. Alpha\n   1. Bravo\n      1. \n      1. Charlie\n2. Delta",
    "9. a\n   1. b\n\n      para",
    "- [ ] Alpha\n  - [x] \n- [ ] Bravo",
    "- [ ] Alpha\n- [x] \n- [ ] Bravo",
  ]);
  const set = planSet((text) => itemPlaces(text, parse(text), isReference));
  const chains = set.plans.find(({ spec }) => spec.id === "seeds/tester/v37-line37-chains");
  assert.ok(chains !== undefined, "seeds/tester/v37-line37-chains generated");
  const selections = chains.cases.filter((spec) => spec.key === "Shift-Tab" && spec.scope === "selection");
  want("ruling 6: Shift+Tab over several chains moves each chain's later block into the item lifted from it", [
    selections.length,
    selections.filter((spec) => readBackRefusalAt(chains.spec.text, parse, chains.items, spec) !== undefined).map(({ id }) => id),
  ], [118, []]);
}

// Difference (2) on the chain seeds, where Dispatch takes each `b` into the chain item above it
// and the box reads it as a later paragraph of `a`: Shift+Tab with the caret on a `b` line acts on
// the box's reading, a first-level item, and changes nothing. Enter at the first word of the `b`
// under the third chain moves that whole paragraph into the new item, so form 3 gives the chain
// just before it a blank line too; the chain under the `b` above stays absorbed in that `b`'s
// words in no form, as it is a later paragraph of `a`, which stays. At that `b`'s end the plain
// form passes, its last chain staying absorbed in the moved `b`.
export async function chainLineControls(root: string) {
  const { isReference, parse } = await fixtureHelpers(root);
  const set = planSet((text) => itemPlaces(text, parse(text), isReference));
  const plan = (id: string) => {
    const found = set.plans.find(({ spec }) => spec.id === id);
    assert.ok(found !== undefined, `${id} generated`);
    return found;
  };
  const onB = ["seeds/tester/v37-line37-chains", "seeds/tester/v37-line37-chains-numbered"].flatMap((id) => {
    const each = plan(id);
    return each.cases
      .filter((spec) => spec.key === "Shift-Tab" && spec.scope === "caret" && spec.from.name.startsWith("cont-1-"))
      .map((spec) => plainMoveAt(each.spec.text, parse, each.items, spec) === each.spec.text);
  });
  const numbered = plan("seeds/tester/v37-line37-chains-numbered");
  const enter = (caret: number) => {
    const spec = numbered.cases.find((each) => each.key === "Enter" && each.scope !== "selection" && offsetOf(numbered.items, each.from) === caret);
    assert.ok(spec !== undefined, `Enter at ${caret} generated`);
    return [newlineIntentAt(numbered.spec.text, parse, numbered.items, spec), plainNewlineAt(numbered.spec.text, parse, numbered.items, spec)?.text];
  };
  want("chain lines: Shift+Tab on a b line changes nothing, and Enter on the third b writes form 3 with the chain above it, or the plain form", [
    onB.length, onB.filter((same) => !same).length,
    ...enter(45),
    ...enter(46),
  ], [
    8, 0,
    { form: 3, operation: "O2" }, "- a\n  - - \n  b\n  1.\n  - - \n  b\n\n  1.\n  - - \n- b\n\n  1.\n  - - \n  b\n\n  1.",
    { form: 1, operation: "O1" }, "- a\n  - - \n  b\n  1.\n  - - \n  b\n  1.\n  - - \n  b\n- \n  1.\n  - - \n  b\n  1.",
  ]);
  // Shift+Tab at the end of the first chain line moves no later chain, but Dispatch then reads the
  // second chain's items as holding their inner markers as words, the `    1. 1.` line included,
  // and takes the `b` under them in: difference (2)'s loss on every line of that run, so the key
  // acts. A selection from inside the inner `1.` of `    1. 1.` lifts that inner item.
  const shift = (id: string, label: string, scope: "caret" | "selection") => {
    const each = plan(id);
    const spec = each.cases.find((one) => one.key === "Shift-Tab" && one.scope === scope && placeLabel(one) === label);
    assert.ok(spec !== undefined, `${id} Shift-Tab ${label} generated`);
    return [plainMoveAt(each.spec.text, parse, each.items, spec), readBackRefusalAt(each.spec.text, parse, each.items, spec) ?? null];
  };
  want("chain lines: a later chain's items may hold their inner markers as words on every line of the run, and a selection end stands in the item the box reads", [
    ...shift("seeds/tester/v37-line37-v1", "2:line-end", "caret"),
    ...shift("seeds/tester/v37-line37-chains-numbered", "2:line-end", "caret"),
    ...shift("seeds/tester/v37-line37-v1", "3:word-middle..4:line-start", "selection"),
  ], [
    "- a\n  -\n  - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n- Last x", null,
    "- a\n  -\n  - \n  b\n  1.\n  - - \n  b\n  1.\n  - - \n  b\n  1.\n  - - \n  b\n  1.", null,
    "- a\n  - - \n    1.\n    1. \n  b\n- - \n  1. 1. \n  b\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n- Last x", null,
  ]);
}

// The newline key escapes the first character of the words it moves where CommonMark would read it
// as block syntax, by the server's writer's rules: Enter at the end of a parent's words puts an
// empty marker line above a nested item whose words open with a number other than 1, which then
// reads as a list, so the model writes `2\.` there, as the application and the editor's writer
// do. A bullet that already read as a list, and a task's words after its box, keep their bytes.
// Tab and Shift+Tab write no escape: a move after which Dispatch reads such words as a list
// changes nothing, and a join, which puts an item on an empty item's line, still moves.
export async function movedWordsControls(root: string) {
  const { isReference, parse } = await fixtureHelpers(root);
  const set = planSet((text) => itemPlaces(text, parse(text), isReference));
  const atParentEnd = (id: string, parent: number) => {
    const plan = set.plans.find(({ spec }) => spec.id === id);
    assert.ok(plan !== undefined, `${id} generated`);
    const spec = plan.cases.find((each) => each.key === "Enter" && each.from.item === parent && each.from.name === "line-end");
    assert.ok(spec !== undefined, `${id}: Enter at the end of item ${parent} generated`);
    return [newlineIntentAt(plan.spec.text, parse, plan.items, spec), plainNewlineAt(plan.spec.text, parse, plan.items, spec), readBackRefusalAt(plan.spec.text, parse, plan.items, spec) ?? null];
  };
  want("moved words: the newline key escapes a moved item's words that would read as a list under the new empty item, as the server's writer does", [
    atParentEnd("bullet/nested-marker-words/depth-2-number-dot", 0),
    atParentEnd("numbered/nested-marker-words/depth-3-number-paren", 1),
    atParentEnd("bullet/nested-marker-words/depth-2-dash", 0),
    atParentEnd("task/nested-marker-words/depth-2-number-dot", 0),
  ], [
    [{ form: 1, operation: "O1" }, { caret: 10, text: "- Alpha\n- \n  - 2\\. Bravo" }, null],
    [{ form: 1, operation: "O1" }, { caret: 27, text: "1. Alpha\n   1. Bravo\n   2. \n      1. 3\\) Charlie" }, null],
    [{ form: 1, operation: "O1" }, { caret: 10, text: "- Alpha\n- \n  - - Bravo" }, null],
    [{ form: 1, operation: "O1" }, { caret: 18, text: "- [ ] Alpha\n- [ ] \n  - [x] 2. Bravo" }, null],
  ]);
  const moveAt = (id: string, key: "Tab" | "Shift-Tab", item: number) => {
    const plan = set.plans.find(({ spec }) => spec.id === id);
    assert.ok(plan !== undefined, `${id} generated`);
    const spec = plan.cases.find((each) => each.key === key && each.scope === "caret" && each.from.item === item && each.from.name === "line-start");
    assert.ok(spec !== undefined, `${id}: ${key} at the start of item ${item} generated`);
    return [plainMoveAt(plan.spec.text, parse, plan.items, spec), readBackRefusalAt(plan.spec.text, parse, plan.items, spec)?.reason ?? null];
  };
  want("moved words: Shift+Tab that would read a moved item's words as a list changes nothing; a join still moves", [
    moveAt("bullet/nested-marker-words/depth-2-number-dot", "Shift-Tab", 1),
    moveAt("numbered/nested-marker-words/depth-3-number-wide", "Shift-Tab", 2),
    moveAt("task/nested-marker-words/depth-2-number-dot", "Shift-Tab", 1),
    moveAt("bullet/dimensions/empty-first-block/top-bullet-bullet-list", "Tab", 1),
  ], [
    ["- Alpha\n- 2. Bravo", "moved-item-not-preserved"],
    ["1. Alpha\n   1. Bravo\n   2. 10. Charlie", "moved-item-not-preserved"],
    ["- [ ] Alpha\n- [x] 2. Bravo", null],
    ["- z\n  - - kid", null],
  ]);
}

// A footnote definition holds the list its label line opens as a list of its own: the keys act on
// that list, its first level lifts no further, and its later lines and the new lines a key writes
// stand 4 columns past the label, whatever the label's width (ruling 9). The family holds the
// texts and carets where the newline key threw (`- [^1]: - a` at 10 and 11, in a quote at 13,
// after a sibling at 15, on an item's later line at 15 and 16) and the Shift+Tab that changed
// nothing on `b` under `a` on such a line; the same lists without their label are the controls. An
// empty sub-item the newline key removes leaves its line at its parent's content column there too.
export async function footnoteListControls(root: string) {
  const { classOf, isReference, parse, read } = await fixtureHelpers(root);
  const set = planSet((text) => itemPlaces(text, parse(text), isReference));
  const caseAt = (id: string, key: CaseSpec["key"], offset: number) => {
    const plan = set.plans.find(({ spec }) => spec.id === id);
    assert.ok(plan !== undefined, `${id} generated`);
    const spec = plan.cases.find((each) => each.key === key && each.scope !== "selection" && offsetOf(plan.items, each.from) === offset);
    assert.ok(spec !== undefined, `${id}: ${key} at ${offset} generated`);
    return { plan, spec };
  };
  const enter = (text: string, places: readonly ItemPlaces[], spec: Pick<CaseSpec, "from" | "key" | "scope">) => [
    newlineIntentAt(text, parse, places, spec),
    plainNewlineAt(text, parse, places, spec),
    readBackRefusalAt(text, parse, places, spec)?.reason ?? null,
  ];
  const atFamily = (id: string, offset: number) => {
    const { plan, spec } = caseAt(id, "Enter", offset);
    return enter(plan.spec.text, plan.items, spec);
  };
  const plain = (text: string) => itemPlaces(text, parse(text), isReference);
  want("footnote lists: the newline key writes the new item 4 columns past the label, in the definition's list; without the label, at the list's own column", [
    atFamily("bullet/footnote-list/item-one", 11),
    atFamily("bullet/footnote-list/item-one", 10),
    atFamily("bullet/footnote-list/item-in-quote-one", 13),
    atFamily("bullet/footnote-list/sibling-one", 15),
    atFamily("bullet/footnote-list/later-one", 15),
    atFamily("bullet/footnote-list/later-one", 16),
    enter("- x\n\n  - a\n", plain("- x\n\n  - a\n"), { from: { item: 1, name: "line-end" }, key: "Enter", scope: "caret" }),
  ], [
    [{ form: 1, operation: "O1" }, { caret: 20, text: "- [^1]: - a\n      - \n" }, null],
    [{ form: 1, operation: "O3" }, { caret: 19, text: "- [^1]: - \n      - a\n" }, null],
    [{ form: 1, operation: "O1" }, { caret: 24, text: "> - [^1]: - a\n>       - \n" }, null],
    [{ form: 1, operation: "O1" }, { caret: 24, text: "- x\n- [^1]: - a\n      - \n" }, null],
    [{ form: 1, operation: "O3" }, { caret: 24, text: "- x\n\n  [^1]: - \n      - a\n" }, null],
    [{ form: 1, operation: "O1" }, { caret: 25, text: "- x\n\n  [^1]: - a\n      - \n" }, null],
    [{ form: 1, operation: "O1" }, { caret: 15, text: "- x\n\n  - a\n  - \n" }, null],
  ]);
  const removal = "[^9]: - p\n      - q\n      - \n      - y";
  const outside = "- p\n  - q\n  - \n  - y";
  want("footnote lists: removing an empty sub-item between two leaves its line at the parent's content column, 6 in the definition, as outside it", [
    enter(removal, plain(removal), { from: { item: 2, name: "at-22" }, key: "Enter", scope: "caret" }),
    enter(removal, plain(removal), { from: { item: 2, name: "at-28" }, key: "Enter", scope: "caret" }),
    enter(outside, plain(outside), { from: { item: 2, name: "at-14" }, key: "Enter", scope: "caret" }),
  ], [
    [{ form: 1, operation: "O6" }, { caret: 27, text: "[^9]: - p\n      - q\n\n      \n\n      - y" }, null],
    [{ form: 1, operation: "O6" }, { caret: 27, text: "[^9]: - p\n      - q\n\n      \n\n      - y" }, null],
    [{ form: 1, operation: "O6" }, { caret: 13, text: "- p\n  - q\n\n  \n\n  - y" }, null],
  ]);
  const sublist = "bullet/footnote-list/later-sublist";
  const move = (key: "Tab" | "Shift-Tab", offset: number) => {
    const { plan, spec } = caseAt(sublist, key, offset);
    return [plainMoveAt(plan.spec.text, parse, plan.items, spec), readBackRefusalAt(plan.spec.text, parse, plan.items, spec)?.reason ?? null];
  };
  const noOpAt = (key: "Tab" | "Shift-Tab", offset: number, after: string) => {
    const { plan, spec } = caseAt(sublist, key, offset);
    return noOpOf(plan.spec.text, parse, plan.items, spec, { after: read(after), before: read(plan.spec.text), taken: true }) ?? null;
  };
  const control = "- x\n\n  - a\n    - b\n";
  want("footnote lists: Shift+Tab lifts b beside a at the definition's columns at each of its places, a moves no further, and Tab on b, its list's first item, is held; without the label a lifts", [
    move("Shift-Tab", 17),
    move("Shift-Tab", 26),
    move("Shift-Tab", 27),
    move("Shift-Tab", 28),
    noOpAt("Shift-Tab", 28, "* x\n\n  [^1]: * a\n      * b\n"),
    noOpAt("Tab", 28, "- x\n\n  [^1]: - a\n        - b\n"),
    move("Shift-Tab", 15),
    plainMoveAt(control, parse, plain(control), { from: { item: 1, name: "line-end" }, key: "Shift-Tab", scope: "caret" }),
  ], [
    ["- x\n\n  [^1]: - a\n      - b\n", null],
    ["- x\n\n  [^1]: - a\n      - b\n", null],
    ["- x\n\n  [^1]: - a\n      - b\n", null],
    ["- x\n\n  [^1]: - a\n      - b\n", null],
    null,
    "first-item",
    ["- x\n\n  [^1]: - a\n        - b\n", null],
    "- x\n\n- a\n  - b\n",
  ]);
  // The architect's ruling B: words typed at the caret Tab or Shift+Tab leaves right before a
  // footnote definition's label that opens the moved item's marker line join that label in the
  // box, where the editor keeps them as the item's own paragraph before the definition: difference
  // (3), every typed word and every word of the definition kept in both boxes.
  const typedBeforeLabel = (beforeKey: string, afterKey: string, caret: number, box: string, editor: string, key: "Tab" | "Shift-Tab") =>
    classOf({ afterTyping: true, beforeKey, beforeTyping: { caret, text: afterKey }, box, editor, key, typing: { path: "keys", pathDiffers: false, words: "Zed" } });
  const lifted = ["- x\n  - [^1]: - a\n        - b\n", "- x\n- [^1]: - a\n      - b\n", 6] as const;
  want("footnote lists: words typed before a label the moved item's line opens with are difference (3); typed elsewhere, or with a word lost in either box, they differ", [
    typedBeforeLabel(...lifted, "- x\n- Zed[^1]: - a\n      - b\n", "* x\n* Zed\n  [^1]: * a\n      * b\n", "Shift-Tab"),
    typedBeforeLabel("1. x\n   1. [^1]: - a\n", "1. x\n2. [^1]: - a\n", 8, "1. x\n2. Zed[^1]: - a\n", "1. x\n2. Zed\n   [^1]: * a\n", "Shift-Tab"),
    typedBeforeLabel("- x\n- [^1]: - a\n", "- x\n  - [^1]: - a\n", 8, "- x\n  - Zed[^1]: - a\n", "* x\n  * Zed\n    [^1]: * a\n", "Tab"),
    typedBeforeLabel(...lifted, "- x\n- [^1]: - Zeda\n      - b\n", "* x\n* Zed\n  [^1]: * a\n      * b\n", "Shift-Tab"),
    typedBeforeLabel(...lifted, "- x\n- Zed[^1]: - a\n", "* x\n* Zed\n  [^1]: * a\n      * b\n", "Shift-Tab"),
    typedBeforeLabel(...lifted, "- x\n- Zed[^1]: - a\n      - b\n", "* x\n* Zed\n  [^1]: * a\n", "Shift-Tab"),
    typedBeforeLabel(...lifted, "- x\n- Zed[^1]: - a\n      - b\n", "* x\n* Zed\n  [^1]: * a\n      * c\n", "Shift-Tab"),
  ], ["typed-after-blank-paragraph", "typed-after-blank-paragraph", "typed-after-blank-paragraph", "differs", "differs", "differs", "differs"]);
}

// Shift+Tab on `b` puts the lists after `b`'s old list into `b`, right after `b`'s own sublist;
// the editor keeps each a list of its own. Where the first shares the sublist's mark, the model
// writes it with another mark, each number kept, one the list after it does not use where one is
// left; where the other delimiter is that list's own, that list takes the other delimiter in turn,
// and so on. A following list with another mark needs no respell.
export async function listRespellControls(root: string) {
  const { isReference, parse } = await fixtureHelpers(root);
  // Where the list holding each item whose first paragraph is `words` starts, in one reading of `text`.
  const listsOf = (text: string, ...words: string[]) => {
    const found = new Map<string, number | undefined>();
    const visit = (node: MdNode, list: MdNode | undefined) => {
      const first = node.children?.[0]?.position;
      if (node.type === "listItem") found.set(text.slice(first?.start.offset ?? 0, first?.end?.offset ?? 0), list?.position?.start.offset);
      for (const child of node.children ?? []) visit(child, node.type === "list" ? node : list);
    };
    visit(parse(text), undefined);
    return words.map((each) => found.get(each));
  };
  // The move, whether `c` and each item after it stand in a list apart from the one before, and the refusal.
  const lift = (text: string) => {
    const places = itemPlaces(text, parse(text), isReference);
    const spec = { from: { item: 1, name: "line-end" }, key: "Shift-Tab", scope: "caret" } as const;
    const moved = plainMoveAt(text, parse, places, spec);
    const lists = listsOf(moved, ...["c", "d", "e", "f"].filter((each) => moved.includes(` ${each}`)));
    return [moved, lists.every((list, index) => index === 0 || list !== lists[index - 1]), readBackRefusalAt(text, parse, places, spec)?.reason ?? null];
  };
  want("list respell: Shift+Tab keeps each list after the old list apart from the list before it with another mark, each number kept, in turn where the only other delimiter is the next list's; another mark needs no respell", [
    lift("- a\n  - b\n    * c\n  * d"),
    lift("- a\n  - b\n    * c\n  * d\n  + e"),
    lift("1. a\n   1. b\n      1) c\n   5) d"),
    lift("> - a\n>   - b\n>     * c\n>   * d"),
    lift("[^1]: - a\n      - b\n        * c\n      * d"),
    lift("1. a\n   1. b\n      1) c\n   5) d\n   7. e"),
    lift("1. a\n   1. b\n      1) c\n   5) d\n   7. e\n   9) f"),
    lift("- a\n  - b\n    * c\n  * d\n  - e\n  + f"),
    lift("- a\n  - b\n    + c\n  * d"),
  ], [
    ["- a\n- b\n  * c\n  - d", true, null],
    ["- a\n- b\n  * c\n  - d\n  + e", true, null],
    ["1. a\n2. b\n   1) c\n   5. d", true, null],
    ["> - a\n> - b\n>   * c\n>   - d", true, null],
    ["[^1]: - a\n    - b\n      * c\n      - d", true, null],
    ["1. a\n2. b\n   1) c\n   5. d\n   7) e", true, null],
    ["1. a\n2. b\n   1) c\n   5. d\n   7) e\n   9. f", true, null],
    ["- a\n- b\n  * c\n  + d\n  - e\n  + f", true, null],
    ["- a\n- b\n  + c\n  * d", true, null],
  ]);
}

// The newline key's split inside words: blanks after the caret that would open code at the new
// item's content column go, but one space stays as its padding, the caret before it, so a word
// typed there stays apart from the words after it; past a marker padded to four columns none stays
// and the caret stands after the padding's first space. Blanks with no words after them are the
// line's end, and blanks that open no code all stay.
export async function codeBlanksControls(root: string) {
  const { isReference, parse } = await fixtureHelpers(root);
  // The model's move at `caret`, its read-back refusal, and the move with `Zed` typed at its caret.
  const enter = (text: string, caret: number) => {
    const places = itemPlaces(text, parse(text), isReference);
    const spec = { from: { item: places.findLastIndex((each) => each.lineStart <= caret), name: `at-${caret}` }, key: "Enter", scope: "caret" } as const;
    const moved = plainNewlineAt(text, parse, places, spec);
    return [moved, readBackRefusalAt(text, parse, places, spec)?.reason ?? null, moved && `${moved.text.slice(0, moved.caret)}Zed${moved.text.slice(moved.caret)}`];
  };
  want("code blanks: a split before blanks that would open code keeps one space of padding, or puts the caret in a padding of four columns, so a typed word stays apart", [
    enter("- a     b", 3),
    enter("- a\t\tb", 3),
    enter("- **a     b**", 5),
    enter("- Bold    text\n  - Kid", 6),
    enter("-    a b", 6),
    enter("-    Bold text\n     - Kid", 9),
    enter("- a     ", 3),
    enter("- Bold  text\n  - Kid", 6),
  ], [
    [{ caret: 6, text: "- a\n-  b" }, null, "- a\n- Zed b"],
    [{ caret: 6, text: "- a\n-  b" }, null, "- a\n- Zed b"],
    [{ caret: 10, text: "- **a**\n-  **b**" }, null, "- **a**\n- Zed **b**"],
    [{ caret: 9, text: "- Bold\n-  text\n   - Kid" }, null, "- Bold\n- Zed text\n   - Kid"],
    [{ caret: 9, text: "-    a\n-    b" }, null, "-    a\n- Zed   b"],
    [{ caret: 12, text: "-    Bold\n-    text\n     - Kid" }, null, "-    Bold\n- Zed   text\n     - Kid"],
    [{ caret: 11, text: "- a     \n- " }, null, "- a     \n- Zed"],
    [{ caret: 9, text: "- Bold\n-   text\n    - Kid" }, null, "- Bold\n- Zed  text\n    - Kid"],
  ]);
}

// The newline key's change on an empty item (O5 to O7) right after an HTML block of CommonMark's
// kinds 1 to 5 that stays open there changes nothing, under the later-block refusal, in every
// holder, and throws nothing. The same text with that block closed, or with a block of kind 6,
// which a blank line ends, still moves.
export async function openHtmlControls(root: string) {
  const { isReference, parse } = await fixtureHelpers(root);
  // The model's operation at `caret`, its read-back refusal's reason, the no-change condition, and
  // the class of a kept box whose editor moved, which the refusal's witness decides.
  const enter = (text: string, caret: number) => {
    const places = itemPlaces(text, parse(text), isReference);
    const spec = { from: { item: places.findLastIndex((each) => each.lineStart <= caret), name: `at-${caret}` }, key: "Enter", scope: "caret" } as const;
    const refusal = readBackRefusalAt(text, parse, places, spec);
    const kind = noOpOf(text, parse, places, spec, { after: [], before: [], taken: true });
    const witness = refusal === undefined ? undefined : { ...refusal, input: text, plainMove: plainMoveAt(text, parse, places, spec) };
    return [
      newlineIntentAt(text, parse, places, spec)?.operation ?? null,
      refusal?.reason ?? null,
      kind ?? null,
      kind === undefined ? null : judgedClass(HELD_NO_OP, undefined, { editorChanged: true, kept: true, kind, witness }),
    ];
  };
  const held = (operation: string) => [operation, "outside-block-changed", "read-back-refusal", HELD_NO_OP];
  want("open HTML (L2): an empty item's change right after an open HTML block of kinds 1 to 5 changes nothing under X1 in every holder", [
    enter("- y\n  <!--\n- \n- x", 11),
    enter("- y\n  <!--\n- \n- x", 13),
    enter("- y\n  <pre>\n- \n- x", 12),
    enter("- y\n  <?php\n- \n- x", 12),
    enter("- y\n  <!DOCTYPE\n- \n- x", 16),
    enter("- y\n  <![CDATA[\n- \n- x", 16),
    enter("- a\n  - y\n    <!--\n  - \n  - x", 23),
    enter("- a\n  - y\n    <!--\n  - ", 23),
    enter("- > - y\n  >   <!--\n  > - \n  > - x", 25),
    enter("> - y\n>   <!--\n> - \n> - x", 19),
    enter("[^1]: - y\n      <!--\n    - \n    - x", 27),
    enter("[^9]: * <!--\n    * [x] \n    - x", 13),
    enter("[^9]: * <!--\n    * [x] \n    - x", 23),
    enter("[^9]: - y\n      <!--\n    - [ ] \n    - x", 21),
  ], [held("O7"), held("O7"), held("O7"), held("O7"), held("O7"), held("O7"), held("O6"), held("O5"), held("O6"), held("O7"), held("O7"), held("O7"), held("O7"), held("O7")]);
  want("open HTML (L2) controls: the block closed, on its line or a later one, or of kind 6, and the key moves", [
    enter("- y\n  <!-- x -->\n- \n- x", 19),
    enter("- y\n  <!--\n  -->\n- \n- x", 19),
    enter("- a\n  - y\n    <!-- z -->\n  - ", 29),
    enter("[^1]: - y\n      <!-- z -->\n    - \n    - x", 33),
    enter("[^9]: * <!-- z -->\n    * [x] \n    - x", 19),
    enter("- y\n  <div>\n- \n- x", 12),
  ], [["O7", null, null, null], ["O7", null, null, null], ["O5", null, null, null], ["O7", null, null, null], ["O7", null, null, null], ["O7", null, null, null]]);
}

// GFM reads `[\t]` as a task's box only where its tab takes one column. Where a line the newline
// key moves keeps a task's `[\t]` box, its bytes kept, and the move makes it words, the key
// changes nothing, a refusal of its own name (`KEPT_TAB_BOX`). A moved `[ ]` box, and a `[\t]` box
// whose line keeps its column, move as they stand; a `[\t]` box of words that the move would make
// a task's takes a backslash before it, and the key moves.
export async function keptTabBoxControls(root: string) {
  const { isReference, parse } = await fixtureHelpers(root);
  // The model's operation at `caret`, its read-back refusal's reason, the no-change condition, the
  // class of a kept box whose editor moved, which the refusal's witness decides, and the move.
  const enter = (text: string, caret: number) => {
    const places = itemPlaces(text, parse(text), isReference);
    const spec = { from: { item: places.findLastIndex((each) => each.lineStart <= caret), name: `at-${caret}` }, key: "Enter", scope: "caret" } as const;
    const refusal = readBackRefusalAt(text, parse, places, spec);
    const kind = noOpOf(text, parse, places, spec, { after: [], before: [], taken: true });
    const witness = refusal === undefined ? undefined : { ...refusal, input: text, plainMove: plainMoveAt(text, parse, places, spec) };
    return [
      newlineIntentAt(text, parse, places, spec)?.operation ?? null,
      refusal?.reason ?? null,
      kind ?? null,
      kind === undefined ? null : judgedClass(HELD_NO_OP, undefined, { editorChanged: true, kept: true, kind, witness }),
      kind === undefined ? plainNewlineAt(text, parse, places, spec) ?? null : null,
    ];
  };
  const held = (operation: string) => [operation, KEPT_TAB_BOX, "read-back-refusal", HELD_NO_OP, null];
  const moves = (operation: string, caret: number, text: string) => [operation, null, null, null, { caret, text }];
  want(`kept tab box (PL5): a move that would make a task's [\\t] box words changes nothing, as ${KEPT_TAB_BOX}`, [
    enter("99. a\n    - [\t] b", 0),
    enter("99. a\n    - [\t] b", 5),
    enter("[^1]: 99. a\n        - [\t] b", 6),
  ], [held("O3"), held("O1"), held("O3")]);
  want("kept tab box (PL5) controls: a moved [ ] box and a [\\t] box whose line keeps its column move as they stand; words a move would make a task's box take a backslash", [
    enter("99. a\n    - [ ] b", 0),
    enter("- a\n  - [\t] b", 0),
    enter("9. a\n   - [\t] b", 0),
    enter("9. a\n   - [\t] b", 4),
    enter("[^1]: 9. a\n       - [\t] b", 6),
  ], [
    moves("O3", 10, "99. \n100. a\n     - [ ] b"),
    moves("O3", 5, "- \n- a\n  - [\t] b"),
    moves("O3", 8, "9. \n10. a\n    - \\[\t] b"),
    moves("O1", 9, "9. a\n10. \n    - \\[\t] b"),
    moves("O3", 18, "[^1]: 9. \n    10. a\n        - \\[\t] b"),
  ]);
  // A lift that makes a `[\t]` box's task words changes nothing (`moved-item-not-preserved`); one
  // that makes its words a task's box writes a backslash before the box and moves; a `[ ]` box
  // lifts as it stands.
  const lift = (text: string) => {
    const places = itemPlaces(text, parse(text), isReference);
    const spec = { from: { item: 1, name: "line-start" }, key: "Shift-Tab", scope: "caret" } as const;
    return [readBackRefusalAt(text, parse, places, spec)?.reason ?? null, plainMoveAt(text, parse, places, spec)];
  };
  want("kept tab box (PL5): Shift+Tab that would make a [\\t] box's task words changes nothing, words that would read as a task take a backslash, and a [ ] box lifts", [
    lift("99. a\n    - [\t] b"),
    lift("1. a\n    - [\t] b"),
    lift("> 9. a\n>      - [\t] b"),
    lift("99. a\n    - [ ] b"),
  ], [
    ["moved-item-not-preserved", "99. a\n100. [\t] b"],
    ["moved-item-not-preserved", "1. a\n2. [\t] b"],
    [null, "> 9. a\n> 10. \\[\t] b"],
    [null, "99. a\n100. [ ] b"],
  ]);
}

// GFM reads `[\t]` as a task's box only where its tab takes one column. Where Tab or Shift+Tab
// moves a line whose `[\t]` opens an item's words, and the move puts it at a column where GFM would
// read a task, the key writes a backslash before the box, keeps its tab and moves, as the editor
// stores it; that holds for the moved item and its descendants, on the marker line and where a
// join puts the box onto the marker line, in a quote and in a footnote definition. A task the move
// would make words still changes nothing.
export async function tabBoxWordsControls(root: string) {
  const { isReference, parse } = await fixtureHelpers(root);
  // The model's read-back refusal and plain move for `key` with the caret at the start of `word`.
  const press = (key: "Tab" | "Shift-Tab", text: string, word: string) => {
    const places = itemPlaces(text, parse(text), isReference);
    const caret = text.indexOf(word);
    const spec = { from: { item: places.findLastIndex((each) => each.lineStart <= caret), name: `at-${caret}` }, key, scope: "caret" } as const;
    return [readBackRefusalAt(text, parse, places, spec)?.reason ?? null, plainMoveAt(text, parse, places, spec)];
  };
  const refused = (plain: string) => ["moved-item-not-preserved", plain];
  want("tab box words: Tab and Shift+Tab that would make [\\t] words a task write \\[\\t] and move, in each holder and for a descendant", [
    press("Shift-Tab", "- Al0x\n  - [\t] Qu9x", "Qu9x"),
    press("Tab", "1. Al0x\n2. [\t] Qu9x", "Qu9x"),
    press("Tab", "- Al0x\n- Br1x\n  - [\t] Qu9x", "Br1x"),
    press("Tab", "> - Al0x\n> - [\t] Qu9x", "Qu9x"),
    press("Shift-Tab", "> - Al0x\n>   - Br1x\n>     - [\t] Qu9x", "Qu9x"),
    press("Shift-Tab", "> - Al0x\n>   - Br1x\n>     - [\t] Qu9x", "Br1x"),
    press("Shift-Tab", "[^1]: - Al0x\n      - [\t] Qu9x", "Qu9x"),
    press("Tab", "[^1]: - Al0x\n    - Br1x\n      - [\t] Qu9x", "Br1x"),
    press("Tab", "[^1]: 1. Al0x\n    2. [\t] Qu9x", "Qu9x"),
  ], [
    [null, "- Al0x\n- \\[\t] Qu9x"],
    [null, "1. Al0x\n   1. \\[\t] Qu9x"],
    [null, "- Al0x\n  - Br1x\n    - \\[\t] Qu9x"],
    [null, "> - Al0x\n>   - \\[\t] Qu9x"],
    [null, "> - Al0x\n>   - Br1x\n>   - \\[\t] Qu9x"],
    [null, "> - Al0x\n> - Br1x\n>   - \\[\t] Qu9x"],
    [null, "[^1]: - Al0x\n    - \\[\t] Qu9x"],
    [null, "[^1]: - Al0x\n      - Br1x\n        - \\[\t] Qu9x"],
    [null, "[^1]: 1. Al0x\n       1. \\[\t] Qu9x"],
  ]);
  want("tab box words controls: a move that would make a [\\t] task words changes nothing, in each holder", [
    press("Tab", "- Al0x\n- [\t] Qu9x", "Qu9x"),
    press("Shift-Tab", "- Al0x\n  - Br1x\n    - [\t] Qu9x", "Qu9x"),
    press("Shift-Tab", "- Al0x\n  - Br1x\n    - [\t] Qu9x", "Br1x"),
    press("Shift-Tab", "> - Al0x\n>   - [\t] Qu9x", "Qu9x"),
    press("Tab", "[^1]: - Al0x\n    - [\t] Qu9x", "Qu9x"),
  ], [
    refused("- Al0x\n  - [\t] Qu9x"),
    refused("- Al0x\n  - Br1x\n  - [\t] Qu9x"),
    refused("- Al0x\n- Br1x\n  - [\t] Qu9x"),
    refused("> - Al0x\n> - [\t] Qu9x"),
    refused("[^1]: - Al0x\n      - [\t] Qu9x"),
  ]);
  want("tab box words: a join that would make [\\t] words under a bare marker a task writes \\[\\t] and moves; one that would make a task words changes nothing", [
    press("Tab", "1. Al0x\n2.\n   [\t] Qu9x", "Qu9x"),
    press("Tab", "- Pa0x\n  - Al0x\n  -\n    [\t] Qu9x", "Qu9x"),
    press("Tab", "> - Al0x\n> -\n>   [\t] Qu9x", "Qu9x"),
    press("Tab", "[^1]: - Pa0x\n      - Al0x\n      -\n        [\t] Qu9x", "Qu9x"),
    press("Tab", "[^1]: 1. Al0x\n    2.\n       [\t] Qu9x", "Qu9x"),
    press("Tab", "- Pa0x\n  - Al0x\n  - \n    [\t] Qu9x", "Qu9x"),
    press("Tab", "- Al0x\n-\n  [\t] Qu9x", "Qu9x"),
    press("Tab", "> - Pa0x\n>   - Al0x\n>   -\n>     [\t] Qu9x", "Qu9x"),
    press("Tab", "[^1]: - Al0x\n    -\n      [\t] Qu9x", "Qu9x"),
    press("Shift-Tab", "- Pa0x\n  - Al0x\n    - Br1x\n    -\n      [\t] Qu9x", "Qu9x"),
  ], [
    [null, "1. Al0x\n   1. \\[\t] Qu9x"],
    [null, "- Pa0x\n  - Al0x\n    - \\[\t] Qu9x"],
    [null, "> - Al0x\n>   - \\[\t] Qu9x"],
    [null, "[^1]: - Pa0x\n      - Al0x\n        - \\[\t] Qu9x"],
    [null, "[^1]: 1. Al0x\n       1. \\[\t] Qu9x"],
    [null, "- Pa0x\n  - Al0x\n    - \\[\t] Qu9x"],
    refused("- Al0x\n  - [\t] Qu9x"),
    refused("> - Pa0x\n>   - Al0x\n>     - [\t] Qu9x"),
    refused("[^1]: - Al0x\n      - [\t] Qu9x"),
    refused("- Pa0x\n  - Al0x\n    - Br1x\n  - [\t] Qu9x"),
  ]);
}

// A task whose box opens the line under its bare marker keeps that marker bare where a key moves
// or respells it, since a blank after the marker would make the box words, and Enter before its
// words splits it as any kept-box task, a new empty task above, its box alone on its line too; the
// newline key splits a task on a footnote definition's first line, its words below, the same way,
// the label staying on the new task's line; a two-space break after the caret, at a link's end or
// not, goes into the new item written as a backslash, as the editor's Enter carries it; a selection
// whose two ends meet at an item's words acts as a caret there, as the editor collapses it, and an
// end on the first line of words below a marker line that holds none stands at those words; and a
// `[\t]` box alone that a move puts where a box with words would be a task's takes a backslash, as
// the editor escapes it.
export async function taskBelowAndBreakControls(root: string) {
  const { isReference, parse } = await fixtureHelpers(root);
  const specAt = (text: string, caret: number, key: "Enter" | "Tab" | "Shift-Tab") => {
    const places = itemPlaces(text, parse(text), isReference);
    return { places, spec: { from: { item: places.findLastIndex((each) => each.lineStart <= caret), name: `at-${caret}` }, key, scope: "caret" } as const };
  };
  // The model's read-back refusal and plain move for Tab or Shift+Tab at `caret`.
  const press = (key: "Tab" | "Shift-Tab", text: string, caret: number) => {
    const { places, spec } = specAt(text, caret, key);
    return [readBackRefusalAt(text, parse, places, spec)?.reason ?? null, plainMoveAt(text, parse, places, spec)];
  };
  // The model's newline operation, read-back refusal and result at `caret`.
  const enter = (text: string, caret: number) => {
    const { places, spec } = specAt(text, caret, "Enter");
    return [newlineIntentAt(text, parse, places, spec)?.operation ?? null, readBackRefusalAt(text, parse, places, spec)?.reason ?? null, plainNewlineAt(text, parse, places, spec) ?? null];
  };
  want("bare marker over a task box: Tab and Shift+Tab keep the moved or respelled marker bare; over words it takes a space", [
    press("Shift-Tab", "9. a\n\n   -\n     [ ] c", 6),
    press("Tab", "- a\n-\n  [x]\n  q", 4),
    press("Shift-Tab", "9. a\n\n   -\n     c", 6),
  ], [
    [null, "9. a\n\n10.\n    [ ] c"],
    [null, "- a\n  -\n    [x]\n    q"],
    [null, "9. a\n\n10. \n    c"],
  ]);
  want("bare marker over a task box: a split whose number gains a digit moves the marker bare; over words, or with no digit gained, as before", [
    enter("9. a\n\n   -\n     [ ] c", 0),
    enter("9. a\n\n   -\n     [ ] c", 4),
    enter("> 9. a\n>\n>    -\n>      [ ] c", 2),
    enter("9. a\n\n   -\n     c", 0),
    enter("1. a\n\n   -\n     [ ] c", 0),
  ], [
    ["O3", null, { caret: 8, text: "9. \n10. a\n\n    -\n      [ ] c" }],
    ["O1", null, { caret: 10, text: "9. a\n\n10. \n    -\n      [ ] c" }],
    ["O3", null, { caret: 12, text: "> 9. \n> 10. a\n>\n>     -\n>       [ ] c" }],
    ["O3", null, { caret: 8, text: "9. \n10. a\n\n    - \n      c" }],
    ["O3", null, { caret: 7, text: "1. \n2. a\n\n   -\n     [ ] c" }],
  ]);
  want("definition task below: the label stays on the new task's line and the kept task goes at the definition's columns; a [\\t] box made words changes nothing; words on the box's line or no box split as before", [
    enter("[^9]: 99. [ ]\n        a", 6),
    enter("> [^9]: 99. [ ]\n>         a", 8),
    enter("[^9]: 99. [\t]\n        a", 6),
    enter("[^9]: 99. [ ] a", 6),
    enter("[^9]: 99. a\n        b", 6),
  ], [
    ["O3", null, { caret: 37, text: "[^9]: 99. [ ] \n    100. [ ] \n         a" }],
    ["O3", null, { caret: 43, text: "> [^9]: 99. [ ] \n>     100. [ ] \n>          a" }],
    ["O3", KEPT_TAB_BOX, { caret: 37, text: "[^9]: 99. [ ] \n    100. [\t]\n         a" }],
    ["O3", null, { caret: 28, text: "[^9]: 99. [ ] \n    100. [ ] a" }],
    ["O3", null, { caret: 20, text: "[^9]: 99. \n    100. a\n         b" }],
  ]);
  want("break after the caret: a two-space break goes into the new item as a backslash, after a link's end too; a caret past the break, and a backslash break, as before", [
    enter("- a  \n  b", 3),
    enter("- [a](u)  \n  b", 8),
    enter("- [a  \n  ](u)  \n  b", 13),
    enter("> - [a  \n>   ](u)  \n>   b", 17),
    enter("- a  \n  b", 5),
    enter("- a\\\n  b", 3),
  ], [
    ["O2", null, { caret: 6, text: "- a\n- \\\n  b" }],
    ["O2", null, { caret: 11, text: "- [a](u)\n- \\\n  b" }],
    ["O2", null, { caret: 16, text: "- [a  \n  ](u)\n- \\\n  b" }],
    ["O2", null, { caret: 22, text: "> - [a  \n>   ](u)\n> - \\\n>   b" }],
    ["O2", null, { caret: 15, text: "- a  \n  []()\n- b" }],
    ["O2", null, { caret: 6, text: "- a\n- \\\n  b" }],
  ]);
  want("bare marker over a task box: Enter before the task's words writes a new empty task above and keeps the marker bare, counting it on, the box alone on its line too; over words, or with the box on the marker line, as before", [
    enter("- a\n-\n  [x] q", 5),
    enter("1. a\n2.\n   [ ] q", 7),
    enter("9. a\n9.\n   [ ] q", 7),
    enter("- a\n-\n  [x]\n  q", 5),
    enter("- a\n-\n  [x]\n  q", 11),
    enter("1. a\n2.\n   [ ]\n   q", 7),
    enter("- a\n-\n  q", 5),
    enter("- a\n- [x]\n  q", 9),
    enter("- a\n- \n  [x]\n  q", 6),
  ], [
    ["O3", null, { caret: 19, text: "- a\n- [ ] \n-\n  [x] q" }],
    ["O3", null, { caret: 23, text: "1. a\n2. [ ] \n3.\n   [ ] q" }],
    ["O3", null, { caret: 25, text: "9. a\n9. [ ] \n10.\n    [ ] q" }],
    ["O3", null, { caret: 21, text: "- a\n- [ ] \n-\n  [x]\n  q" }],
    ["O3", null, { caret: 21, text: "- a\n- [ ] \n-\n  [x]\n  q" }],
    ["O3", null, { caret: 26, text: "1. a\n2. [ ] \n3.\n   [ ]\n   q" }],
    ["O3", null, { caret: 8, text: "- a\n-\n- q" }],
    ["O3", null, { caret: 19, text: "- a\n- [ ] \n- [x]\n  q" }],
    ["O3", null, { caret: 9, text: "- a\n- \n- \\[x]\n  q" }],
  ]);
  // The model's read-back refusal and plain move for Tab or Shift+Tab over a selection between two
  // named places.
  const select = (key: "Tab" | "Shift-Tab", text: string, from: readonly [number, string], to: readonly [number, string]) => {
    const places = itemPlaces(text, parse(text), isReference);
    const spec = { from: { item: from[0], name: from[1] }, key, scope: "selection", to: { item: to[0], name: to[1] } } as CaseSpec;
    return [readBackRefusalAt(text, parse, places, spec)?.reason ?? null, plainMoveAt(text, parse, places, spec)];
  };
  want("collapsed selection: a selection from an item's marker line to the very start of its words acts as a caret there; one that takes a character of the words, or ends in another item, as before", [
    select("Tab", "- a\n-\n  [x] q", [1, "line-start"], [1, "cont-1-start"]),
    select("Shift-Tab", "- a\n  - b\n  -\n    [x] q", [2, "line-start"], [2, "cont-1-start"]),
    select("Tab", "- Al0x\n-\n  [\t] Qu9x", [1, "line-start"], [1, "cont-1-start"]),
    select("Tab", "- a\n- b", [1, "line-start"], [1, "words-start"]),
    select("Tab", "- a\n-\n  [x] q", [1, "line-start"], [1, "cont-1-end"]),
    select("Tab", "- a\n- b", [0, "words-start"], [1, "line-start"]),
  ], [
    [null, "- a\n  - [x] q"],
    [null, "- a\n  - b\n- [x] q"],
    ["moved-item-not-preserved", "- Al0x\n  - [\t] Qu9x"],
    [null, "- a\n  - b"],
    [null, "- a\n  - [x] q"],
    [null, "- a\n- b"],
  ]);
  want("words below a bare marker: a selection end on their first line touches the item, whose box-shaped words a join would make a task take a backslash; a task box below, and an empty task's box, stay as they are", [
    select("Tab", "- a\n- \n  [x] q", [1, "at-9"], [1, "at-13"]),
    select("Tab", "- a\n- \n  [x] q", [1, "at-7"], [1, "at-9"]),
    select("Tab", "- a\n- b\n- \n  [x] q", [1, "at-4"], [2, "at-17"]),
    select("Tab", "- a\n- \n  q", [1, "at-7"], [1, "at-8"]),
    select("Tab", "1. a\n2. \n   [x] q", [1, "at-11"], [1, "at-15"]),
    select("Tab", "- a\n-\n   [ ] q", [1, "at-9"], [1, "at-13"]),
    select("Tab", "- a\n-\n  [x] q", [1, "at-8"], [1, "at-12"]),
    select("Tab", "- [ ] Alpha\n- [x] \n- [ ] Bravo", [1, "line-start"], [1, "line-end"]),
  ], [
    [null, "- a\n  - \\[x] q"],
    [null, "- a\n  - \\[x] q"],
    [null, "- a\n  - b\n  - \\[x] q"],
    [null, "- a\n  - q"],
    [null, "1. a\n   1. \\[x] q"],
    [null, "- a\n  - \\[ ] q"],
    [null, "- a\n  - [x] q"],
    [null, "- [ ] Alpha\n  - [x] \n- [ ] Bravo"],
  ]);
  want("a [\\t] box alone that a move puts where a box with words would be a task takes a backslash after Enter and Tab alike; words after it as before; one that stood where a box with words was a task stays as it is", [
    enter("8. a\n9. b\n   - [\t]", 9),
    enter("8. a\n9. b\n   - [\t]\n   - c", 9),
    enter("8. a\n9. b\n   - [\t] q", 9),
    press("Tab", "- a\n  - b\n   - [\t]", 15),
    press("Tab", "- a\n  - b\n   - [\t] q", 15),
    enter("- a\n- [\t]", 3),
  ], [
    ["O1", null, { caret: 14, text: "8. a\n9. b\n10. \n    - \\[\t]" }],
    ["O1", null, { caret: 14, text: "8. a\n9. b\n10. \n    - \\[\t]\n    - c" }],
    ["O1", null, { caret: 14, text: "8. a\n9. b\n10. \n    - \\[\t] q" }],
    [null, "- a\n  - b\n    - \\[\t]"],
    [null, "- a\n  - b\n    - \\[\t] q"],
    ["O1", null, { caret: 6, text: "- a\n- \n- [\t]" }],
  ]);
}

// The editor holds no mark inside a mark of its own kind, so it loses one when it loads emphasis
// right inside emphasis; GFM's reading of the text the key met then judges the box. A box whose
// split keeps every mark of that reading is the editor's defect; one that drops a mark, or that
// reads as the editor's own lossy result, differs, and so does the same box where the editor
// loaded the text whole.
export async function markLostControls(root: string) {
  const { classOf, isReference, leaves, parse } = await fixtureHelpers(root);
  const { editor } = await loadEditor(root);
  // The editor over `text`: its loaded leaves; and after its own `key` at `caret`, and the `typed`
  // words, its stored Markdown and document items.
  const editorOf = async (text: string, key: "Enter" | "Shift-Tab", caret: number, typed?: string) => {
    const places = itemPlaces(text, parse(text), isReference);
    const item = places.findLastIndex((each) => each.lineStart <= caret);
    const scope = key === "Enter" && caret !== places[item].lineEnd ? "mid-line" : "caret";
    let out: { readonly items: GfmItem[]; readonly loaded: (readonly Leaf[])[]; readonly markdown: string } | undefined;
    await editor.open(withPlaceholders(text, places), ({ view, handle }) => {
      const own = editorItems(view.state.doc);
      const at = editorPlaceOf(text, places, own, { item, name: `at-${caret}` }, key, scope, true);
      editor.select(view, at, at);
      editor.pressKey(view, key);
      if (typed !== undefined) editor.put(view, "keys", typed);
      out = { items: editorItems(view.state.doc).map((each) => each.item), loaded: own.map((each) => each.leaves), markdown: handle.getMarkdown() };
    });
    if (out === undefined) throw new Error(`the editor never ran over ${JSON.stringify(text)}`);
    return out;
  };
  const text = "- **x * a* y** b";
  const loaded: boolean[] = [];
  for (const each of [text, "- ~~w ~~x y~~ z~~", "- *x ** b*"]) loaded.push(marksLostOnLoad(leaves(each), (await editorOf(each, "Enter", each.length)).loaded));
  want("mark lost on load: the editor's loaded document of emphasis right inside emphasis and of strikethrough inside strikethrough holds fewer marks than GFM's reading; of a literal run beside a closer it holds every one, and a document with a mark more is no such loss", [
    ...loaded,
    marksLostOnLoad(leaves("- *x* b"), leaves("- ***x*** b")),
  ], [true, true, false, false]);
  const at5 = await editorOf(text, "Enter", 5);
  const at9 = await editorOf(text, "Enter", 9);
  const split = (box: string, pressed: Awaited<ReturnType<typeof editorOf>>, markLostOnLoad = true) =>
    classOf({ beforeKey: text, box, docItems: pressed.items, editor: pressed.markdown, keyItem: 1, markLostOnLoad });
  want("mark lost on load: Enter at 5 and at 9, where the box's split keeps every mark GFM reads (`*_x_*`, `*_x * a_*`), is the editor's defect", [
    split("- *_x_*\n-  **\\* a* y** b", at5),
    split("- *_x * a_*\n-  *y** b", at9),
  ], [MARK_LOST_ON_LOAD, MARK_LOST_ON_LOAD]);
  want("mark lost on load control: the split with one mark dropped (`*x*` for `*_x_*`), the editor's own lossy result as the box, or the same box where the editor loaded the text whole, differs", [
    split("- *x*\n-  **\\* a* y** b", at5),
    split(at5.markdown, at5),
    split("- *_x_*\n-  **\\* a* y** b", at5, false),
  ], ["differs", "differs", "differs"]);
  const typedAt5 = await editorOf(text, "Enter", 5, "Zed");
  const typed = (before: string, caret: number) =>
    classOf({
      afterTyping: true,
      beforeKey: text,
      beforeTyping: { caret, text: before },
      box: `${before.slice(0, caret)}Zed${before.slice(caret)}`,
      docItems: typedAt5.items,
      editor: typedAt5.markdown,
      keyItem: 1,
      markLostOnLoad: true,
      typing: { path: "keys", pathDiffers: false, words: "Zed" },
    });
  want("mark lost on load after typing: Zed typed at the split's caret alone keeps the class; after a split that dropped a mark it differs", [
    typed("- *_x_*\n-  **\\* a* y** b", 10),
    typed("- *x*\n-  **\\* a* y** b", 8),
  ], [MARK_LOST_ON_LOAD, "differs"]);
  const nested = "- p\n  - **x * a* y** b";
  const lifted = await editorOf(nested, "Shift-Tab", 8);
  const lift = (box: string) => classOf({ beforeKey: nested, box, docItems: lifted.items, editor: lifted.markdown, key: "Shift-Tab", markLostOnLoad: true });
  want("mark lost on load: Shift+Tab that lifts the nested item with every mark GFM reads is the editor's defect; one that drops a mark differs", [
    lift("- p\n- **x * a* y** b"),
    lift("- p\n- *x \\* a* y\\* b"),
  ], [MARK_LOST_ON_LOAD, "differs"]);
  const task = "- [ ] **x * a* y** b";
  const atEnd = await editorOf(task, "Enter", task.length);
  const taskSplit = (box: string) => classOf({ beforeKey: task, box, docItems: atEnd.items, editor: atEnd.markdown, keyItem: 1, markLostOnLoad: true });
  want("mark lost on load: Enter at the end of a task's words writes an empty task where the editor's document holds one, the class; the same new item without its box differs", [
    taskSplit("- [ ] **x * a* y** b\n- [ ] "),
    taskSplit("- [ ] **x * a* y** b\n- "),
  ], [MARK_LOST_ON_LOAD, "differs"]);
  const strike = "- ~~w ~~x y~~ z~~";
  const struck = await editorOf(strike, "Enter", 5);
  const strikeSplit = (box: string) => classOf({ beforeKey: strike, box, docItems: struck.items, editor: struck.markdown, keyItem: 1, markLostOnLoad: true });
  want("mark lost on load: a strikethrough inside a strikethrough is one strike on each character, so Enter at 5 that writes one strike on each side of the cut is the class; a box that drops the strike of one character differs", [
    strikeSplit("- ~~w~~\n-  ~~x y z~~"),
    strikeSplit("- ~~w~~\n-  ~~x y~~ z"),
    strikeSplit("- w\n-  ~~x y z~~"),
  ], [MARK_LOST_ON_LOAD, "differs", "differs"]);
}

// The newline key's split inside nested marks (R7, with the architect's rulings A and A″): the
// model writes a cut mark, or one that closes or opens in the delimiters at the cut, with the
// other emphasis character on a side where the person's would join, pair otherwise or not pair,
// escapes a literal run of delimiters there, and only where no such spelling keeps every mark
// drops the fewest emphases or strongs whose kind a mark over the same characters still gives
// them, or a strikethrough right inside a strikethrough. Without that spelling the model throws
// on every row's text and caret, so each form row is its own control; the controls beside them
// read the person's own spelling of the same split, which loses a mark, and the marks each
// character keeps.
export async function markFamilyModelControls(root: string) {
  const { isReference, leaves, parse } = await fixtureHelpers(root);
  const enterAt = (text: string, caret: number) => {
    const places = itemPlaces(text, parse(text), isReference);
    return { places, spec: { from: { item: places.findLastIndex((each) => each.lineStart <= caret), name: `at-${caret}` }, key: "Enter", scope: "caret" } as const };
  };
  const enter = (text: string, caret: number) => {
    const { places, spec } = enterAt(text, caret);
    return [newlineIntentAt(text, parse, places, spec), plainNewlineAt(text, parse, places, spec), readBackRefusalAt(text, parse, places, spec)?.reason ?? null];
  };
  const split = (text: string, caret: number) => {
    const { places, spec } = enterAt(text, caret);
    return plainNewlineAt(text, parse, places, spec)?.text ?? "";
  };
  // Every item's characters but blanks, in order, each with the kinds of the marks over it: a mark
  // inside one of its own kind counted again, or (`once`) each kind once, as the editor holds it.
  const characters = (text: string, once = false) => leaves(text).flatMap((paragraph) => paragraph.flatMap((leaf) => {
    const marks = [...(once ? new Set(leaf.marks) : leaf.marks)].sort().join("+");
    return (leaf.kind === "atom" ? [leaf.value] : [...leaf.value].filter((character) => /\S/.test(character))).map((character) => `${character}:${marks}`);
  })).join(" ");
  const O1 = { form: 1, operation: "O1" };
  const O2 = { form: 1, operation: "O2" };
  const v4 = "- *a _b *c _d *e x y* d_ c* b_ a*";
  const glued = "- *a _b *c _d x y_*_*";
  const struck = "- [ ] p ~a ~x y~ a~";
  const nbsp = "1. p **a\u00a0\n   *x\u00a0\n   y*\u00a0\n   a** q";
  const definitions = "\n\n[1]: /u\n[r]: /v\n[^1]: n";
  const call = `[^9]: - p *a _x y_ a* q [^1]${definitions}`;
  const rows: (readonly [string, string, number, unknown, unknown])[] = [
    ["same-kind nesting at depth 5 respells the fewest marks on the right, the innermost first, and keeps all five", v4, 18, O2,
      { caret: 26, text: "- *a _b *c _d *e x*_*_*\n-  *____y_ d_ c_ b_ a*" }],
    ["same-kind nesting at depth 6 in a task", "- [ ] p *a _b *c _d *e _x y_ e* d_ c* b_ a* q", 25, O2,
      { caret: 38, text: "- [ ] p *a _b *c _d *e _x_*_*_*\n- [ ]  *_____y_ e_ d_ c_ b_ a* q" }],
    ["four emphases glued at both ends of the right side have no spelling: one inner emphasis drops there (A′)", glued, 15, O2,
      { caret: 22, text: "- *a _b *c _d x_*_*\n-  _*_y_*_" }],
    ["the same inside strong keeps the strong", "- **w *a _b *c _d x y_*_* z**", 19, O2,
      { caret: 28, text: "- **w *a _b *c _d x_*_***\n-  **_*_y_*_ z**" }],
    ["the same inside strikethrough keeps the strikethrough", "- ~~*a _b *c _d x y_*_*~~", 17, O2,
      { caret: 26, text: "- ~~*a _b *c _d x_*_*~~\n-  ~~_*_y_*_~~" }],
    ["two emphases glued at one end respell the inner one, a literal run beside the cut escaped", "- **x * a* y** b", 5, O2,
      { caret: 10, text: "- *_x_*\n-  **\\* a* y** b" }],
    ["a run of six delimiters respells the outer emphasis on the left", "> - p ******x y*** a*** q", 13, O2,
      { caret: 24, text: "> - p _*****x*****_\n> -  ******y*** a*** q" }],
    ["`***` runs around strong of underscores respell the outer emphasis on both sides", "1. p ***a ***__x y__ b******", 16, O2,
      { caret: 28, text: "1. p ***a ***__x__******\n2.  _*****__y__ b*****_" }],
    ["a strikethrough right inside a strikethrough loses its tildes on each side where they would stand beside the outer one's (A)", struck, 13, O2,
      { caret: 20, text: "- [ ] p ~a x~\n- [ ]  ~y a~" }],
    ["at a line's end the inner strikethrough that opens the next line loses its tildes in the new item", "- [ ] p ~~a\n  ~~x\n  y~~\n  a~~ q", 11, O2,
      { caret: 20, text: "- [ ] p ~~a~~\n- [ ] \n  ~~x\n  y\n  a~~ q" }],
    ["before a no-break space that ends the line the space stays on the new marker line and the marks open on the next", nbsp, 8, O2,
      { caret: 14, text: "1. p **a**\n2. \u00a0\n   ***x\u00a0\n   y*\u00a0\n   a** q" }],
    ["at the next line's start the marks close before the no-break space that ends the line above", nbsp, 13, O2,
      { caret: 18, text: "1. p **a**\u00a0\n2. ***x\u00a0\n   y*\u00a0\n   a** q" }],
    ["a no-break space at a line's end inside a cut reference stays inside its brackets", `- p __[x\u00a0\n  y][1]\u00a0\n  a__${definitions}`, 8, O2,
      { caret: 20, text: `- p __[x][1]__\n- __[\u00a0\n  y][1]\u00a0\n  a__${definitions}` }],
    ["a caret right after a footnote call's `[` stands at its nearer edge, before it", call, 25, O2,
      { caret: 31, text: `[^9]: - p *a _x y_ a* q \n    - [^1]${definitions}` }],
    ["a caret as near both edges of a footnote call stands at its start", call, 26, O2,
      { caret: 31, text: `[^9]: - p *a _x y_ a* q \n    - [^1]${definitions}` }],
    ["a caret right before a footnote call's `]` stands after it, at the end of the words", call, 27, O1,
      { caret: 35, text: `[^9]: - p *a _x y_ a* q [^1]\n    - ${definitions}` }],
    ["a literal run the cut divides takes backslashes where its part would strike", "> - ~~a ~x y~~~", 13, O2,
      { caret: 19, text: "> - ~~a ~x y\\~\n> - ~~" }],
    ["a backtick string that ends the split item's words would close a code span: the earlier string takes the backslash", "[^9]: - p ~~a `x y``` a~~ q", 19, O2,
      { caret: 31, text: "[^9]: - p ~~a \\`x y`~~\n    - ~~`` a~~ q" }],
    ["after a run of hard breaks the marks closed before it are respelled too", "- **x *  \n  a* y** b", 12, O2,
      { caret: 23, text: "- *_x *_*  \n  []()\n- **a* y** b" }],
  ];
  const alternating = "- a *w0 __w1 *w2 __w3 *w4 __w5 *w6 k*__*__*__* b";
  want("mark family: emphasis and strong alternating seven deep, their closers glued: the right side respells its runs into one that keeps all seven marks, so nothing drops though A″ would allow it", enter(alternating, 34), [O2,
    { caret: 47, text: "- a *w0 __w1 *w2 __w3 *w4 __w5 *w6*__*__*__*\n-  *___*****_k_*****___* b" }, null]);
  const spelled = "- a *w0 __w1 *w2 __w3 *w4 __w5 *w6 k* v5__ v4* v3__ v2* v1__ v0* b";
  want("mark family control (A″): a drop is taken only where no spelling keeps every mark: the person's spelling of the glued split loses marks, the model's keeps every mark of every character, glued and with words between the closers", [
    characters("- a *w0 __w1 *w2 __w3 *w4 __w5 *w6*__*__*__*\n-  *__*__*__*k*__*__*__* b") === characters(alternating),
    characters(split(alternating, 34)) === characters(alternating),
    characters(split(spelled, 34)) === characters(spelled),
  ], [false, true, true]);
  for (const [name, text, caret, intent, plain] of rows) want(`mark family: ${name}`, enter(text, caret), [intent, plain, null]);
  want("mark family control: the person's spelling of the depth-5 split reads fewer emphases over y than the model's, and the model's keeps every mark of every character", [
    characters("- *a _b *c _d *e x*_*_*\n- *_*_*y* d_ c* b_ a*") === characters(v4),
    characters(split(v4, 18)) === characters(v4),
  ], [false, true]);
  const dropped: readonly (readonly [string, number])[] = [[glued, 15], ["- **w *a _b *c _d x y_*_* z**", 19], ["- ~~*a _b *c _d x y_*_*~~", 17]];
  want("mark family control (A′): where no spelling keeps every emphasis, every character keeps each kind of mark it had, strong and strikethrough included, and only the dropped emphasis is read once", dropped.map(([text, caret]) => {
    const form = split(text, caret);
    return [characters(form, true) === characters(text, true), characters(form) === characters(text), characters(form).split(" ").filter((each) => each.startsWith("y:"))];
  }), [
    [true, false, ["y:emphasis+emphasis+emphasis"]],
    [true, false, ["y:emphasis+emphasis+emphasis+strong"]],
    [true, false, ["y:delete+emphasis+emphasis+emphasis"]],
  ]);
  want("mark family control (A): the person's own split of a strikethrough inside a strikethrough strikes neither side's words as GFM read them; the model's strikes every character once", [
    characters("- [ ] p ~a ~x~~\n- [ ]  ~~y~ a~", true) === characters(struck, true),
    characters(split(struck, 13), true) === characters(struck, true),
  ], [false, true]);
  want("mark family control: the split inside a footnote call reads no call on either side; the model's split before it moves the call whole", [
    characters(`[^9]: - p *a _x y_ a* q [\n    - ^1]${definitions}`).includes("[^1]"),
    characters(split(call, 26)).includes("[^1]:"),
  ], [false, true]);
  want("mark family control: before a no-break space that ends the line, the person's openers written after it on the marker line open nothing", [
    characters("1. p **a**\n2. \u00a0**\n   *x\u00a0\n   y*\u00a0\n   a** q") === characters(nbsp),
    characters(split(nbsp, 8)) === characters(nbsp),
  ], [false, true]);
}

// The newline key may drop marks only on a side where no spelling keeps every mark, and there the
// fewest (rulings A and A″), so the independent model judges a box's drops against its own split's
// (`dropJudgment`); here a planted result stands for the box's. Each row's editor reads as the box,
// so the class the result has otherwise is `same`.
export async function markDropControls(root: string) {
  const { classOf, isReference, parse } = await fixtureHelpers(root);
  const judged = (text: string, caret: number, after: { readonly text: string; readonly caret: number }, conduct?: { readonly errors?: readonly string[]; readonly breaches?: readonly string[] }) => {
    const places = itemPlaces(text, parse(text), isReference);
    const spec = { from: { item: places.findLastIndex((each) => each.lineStart <= caret), name: `at-${caret}` }, key: "Enter", scope: "caret" } as const;
    const drops = dropJudgment(text, parse, places, spec, after);
    return [drops ?? null, judgedClass(classOf({ beforeKey: text, box: after.text, editor: after.text }), conduct, undefined, { drops })];
  };
  const glued = "- *a _b *c _d x y_*_*";
  const v4 = "- *a _b *c _d *e x y* d_ c* b_ a*";
  const gluedTwice = { caret: 22, text: "- *a _b *c _d x_*_*\n-  _*y*_" };
  want("unneeded drop: on the glued shape at 15 a result that drops two emphases over `y` where the model's split drops one, and on the depth-5 shape at 18 one that drops an emphasis where the model's split respells every mark, take the class; the result with the model's own drop passes", [
    judged(glued, 15, gluedTwice),
    judged(glued, 15, { caret: 22, text: "- *a _b *c _d x_*_*\n-  _*_y_*_" }),
    judged(v4, 18, { caret: 26, text: "- *a _b *c _d *e x*_*_*\n-  *___y d_ c_ b_ a*" }),
  ], [
    [{ keyDrops: [[], ["emphasis", "emphasis"]], modelDrops: [[], ["emphasis"]], verdict: "unneeded" }, UNNEEDED_DROP],
    [{ keyDrops: [[], ["emphasis"]], modelDrops: [[], ["emphasis"]], verdict: "confirmed" }, "same"],
    [{ keyDrops: [[], ["emphasis"]], modelDrops: [[], []], verdict: "unneeded" }, UNNEEDED_DROP],
  ]);
  want("unneeded drop controls: the model's own depth-5 result and a strikethrough right inside a strikethrough that loses its tildes drop nothing the judgment counts; a result that loses the only emphasis of `y` drops a mark the model keeps; the box's own throw and native edit breach come first", [
    judged(v4, 18, { caret: 26, text: "- *a _b *c _d *e x*_*_*\n-  *____y_ d_ c_ b_ a*" }),
    judged("- [ ] p ~a ~x y~ a~", 13, { caret: 20, text: "- [ ] p ~a x~\n- [ ]  ~y a~" }),
    judged("- p *x y* q", 6, { caret: 10, text: "- p *x*\n-  y q" }),
    judged(glued, 15, gluedTwice, { errors: ["thrown"] }),
    judged(glued, 15, gluedTwice, { breaches: ["two commands"] }),
  ], [
    [null, "same"],
    [null, "same"],
    [{ keyDrops: [[], ["emphasis"]], modelDrops: [[], []], verdict: "unneeded" }, UNNEEDED_DROP],
    [{ keyDrops: [[], ["emphasis", "emphasis"]], modelDrops: [[], ["emphasis"]], verdict: "unneeded" }, BOX_THREW],
    [{ keyDrops: [[], ["emphasis", "emphasis"]], modelDrops: [[], ["emphasis"]], verdict: "unneeded" }, NATIVE_EDIT_BREACH],
  ]);
}

// The newline key respells a mark or escapes a literal run only where GFM would read the words
// otherwise without it, so the independent model undoes each respelling and escape of a box's
// result alone and reads the result again (`respellingJudgment`); here a planted result stands for
// the box's. Each row's editor reads as the box, so the class the result has otherwise is `same`.
export async function markRespellingControls(root: string) {
  const { classOf, isReference, parse } = await fixtureHelpers(root);
  const judged = (text: string, caret: number, after: { readonly text: string; readonly caret: number }, conduct?: { readonly errors?: readonly string[] }) => {
    const places = itemPlaces(text, parse(text), isReference);
    const spec = { from: { item: places.findLastIndex((each) => each.lineStart <= caret), name: `at-${caret}` }, key: "Enter", scope: "caret" } as const;
    const respellings = respellingJudgment(text, parse, places, spec, after);
    return [respellings ?? null, judgedClass(classOf({ beforeKey: text, box: after.text, editor: after.text }), conduct, undefined, { respellings })];
  };
  const words = "- p *x y* q";
  const respelt = { caret: 10, text: "- p _x_\n-  *y* q" };
  want("unneeded respelling: the model's split of the depth-5 shape at 18 respells two emphases on the right and needs each; a result that writes `- p *x y* q`'s cut emphasis with `_` reads alike with `*` and takes the class; the model's backslash before the tilde its split leaves in `> - ~~a ~x y~~~` at 13 is needed, one before the literal `*` of `- p * x y q` reads alike without and takes the class", [
    judged("- *a _b *c _d *e x y* d_ c* b_ a*", 18, { caret: 26, text: "- *a _b *c _d *e x*_*_*\n-  *____y_ d_ c_ b_ a*" }),
    judged(words, 6, respelt),
    judged("> - ~~a ~x y~~~", 13, { caret: 19, text: "> - ~~a ~x y\\~\n> - ~~" }),
    judged("- p * x y q", 7, { caret: 11, text: "- p \\* x\n-  y q" }),
  ], [
    [{ changes: [{ at: 29, kind: "respelling", needed: true }, { at: 31, kind: "respelling", needed: true }], verdict: "needed" }, "same"],
    [{ changes: [{ at: 4, kind: "respelling", needed: false }], verdict: "unneeded" }, UNNEEDED_RESPELLING],
    [{ changes: [{ at: 12, kind: "escape", needed: true }], verdict: "needed" }, "same"],
    [{ changes: [{ at: 4, kind: "escape", needed: false }], verdict: "unneeded" }, UNNEEDED_RESPELLING],
  ]);
  want("unneeded respelling controls: the person's own spelling of the split writes no respelling and no escape; the model's split of `- **x * a* y** b` at 5 needs its respelling and its escape; the box's own throw comes first, and an unneeded drop before an unneeded respelling", [
    judged(words, 6, { caret: 10, text: "- p *x*\n-  *y* q" }),
    judged("- **x * a* y** b", 5, { caret: 10, text: "- *_x_*\n-  **\\* a* y** b" }),
    judged(words, 6, respelt, { errors: ["thrown"] }),
    judgedClass("same", undefined, undefined, { drops: { keyDrops: [[], ["emphasis"]], modelDrops: [[], []], verdict: "unneeded" }, respellings: { changes: [{ at: 4, kind: "respelling", needed: false }], verdict: "unneeded" } }),
  ], [
    [null, "same"],
    [{ changes: [{ at: 3, kind: "respelling", needed: true }, { at: 13, kind: "escape", needed: true }], verdict: "needed" }, "same"],
    [{ changes: [{ at: 4, kind: "respelling", needed: false }], verdict: "unneeded" }, BOX_THREW],
    UNNEEDED_DROP,
  ]);
}
