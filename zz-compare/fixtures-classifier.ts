// Controls of the classifier's readings that the seed triage found missing: each row keeps a real
// case of a seed beside a misapplied one, the same evidence with one thing changed, that must not
// take the class or the place. Run from <root>/packages/proof-editor:
//   bun <tool>/fixtures-classifier.ts <root>
// It exits non-zero at the first row that does not hold.
import { type CaseSpec, itemPlaces, offsetOf } from "./cases.ts";
import { editorItems, editorPlaceOf, loadEditor } from "./editor.ts";
import { fixtureHelpers, want } from "./fixtures.ts";
import type { GfmItem } from "./items.ts";
import { boxSplitColumnKept, classify, type Compared, HELD_EDITOR_MOVED, HELD_NO_OP, INTERLOCKED_CHAINS, interlockedChains, judgedClass } from "./named.ts";
import { boxEmptySinkColumns, movedEmptyMarkersAt, movedLinesAt, noOpDecision, type NoOpKind, plainMoveAt, plainNewlineAt } from "./noop.ts";

/** One comparison as `classify` reads it: the box's text, the editor's stored Markdown, which is
 *  also its document, and any other field of `Compared`. */
type Case = Partial<Omit<Compared, "editorItems" | "editorMarkdown" | "editorBlocks">> & { readonly box: string; readonly editor: string };

export async function classifierControls(root: string): Promise<number> {
  const { isReference, leaves, parse, read, readBlocks } = await fixtureHelpers(root);
  let rows = 0;
  const row = (name: string, got: unknown, expected: unknown) => {
    want(name, got, expected);
    rows++;
  };
  const places = (text: string) => itemPlaces(text, parse(text), isReference);
  const classed = ({ box, editor, ...fields }: Case) =>
    classify(
      {
        afterTyping: false,
        atKey: undefined,
        beforeKey: box,
        beforeTyping: undefined,
        docItems: read(editor),
        key: "Enter",
        keyCaret: undefined,
        leaves,
        parse,
        read,
        readBlocks,
        scope: "caret",
        shape: "classifier",
        textareaBlocks: readBlocks(box),
        textareaItems: read(box),
        textareaText: box,
        typedAt: undefined,
        ...fields,
      },
      { blocks: readBlocks(editor), document: { blocks: readBlocks(editor), items: read(editor) }, items: read(editor), markdown: editor },
      true,
      true
    );
  const heldAs = (decision: { readonly kind: NoOpKind; readonly byBox: boolean } | undefined) =>
    decision === undefined ? undefined : judgedClass(HELD_NO_OP, undefined, { ...decision, editorChanged: true, kept: true, witness: undefined });

  // B1: in the box's reading the second chain opens a list of its own under the paragraph `b`, so
  // Tab on it changes nothing; the editor reads it as `a`'s second sub-item and sinks it. The
  // editor's items are the seed run's documents right before and after its Tab.
  const chains = "- a\n  - - \n  b\n  - - \n  b\n  - - \n  b";
  const chainBefore: GfmItem[] = [["a", null, 1, null], ["- b", "a", 2, null], ["", "a", 2, null], ["", "", 3, null], ["- b", "a", 2, null]];
  const chainAfter: GfmItem[] = [["a", null, 1, null], ["- b", "a", 2, null], ["", "- b", 3, null], ["", "", 4, null], ["- b", "a", 2, null]];
  const boxDecided = noOpDecision(chains, parse, places(chains), { from: { item: 2, name: "line-start" }, key: "Tab", scope: "caret" }, { after: chainAfter, before: chainBefore, taken: true });
  row("B1 Tab on a chain the box reads first in its list is decided by the box's reading and held, whatever the editor's Tab does", [boxDecided, heldAs(boxDecided)], [{ byBox: true, kind: "first-item" }, HELD_NO_OP]);
  const flat = "- Alpha\n- Bravo";
  const editorDecided = noOpDecision(flat, parse, places(flat), { from: { item: 0, name: "line-start" }, key: "Tab", scope: "caret" }, { after: read(flat), before: read(flat), taken: true });
  row("B1 control: a first item that the editor's own items decide stays held-editor-moved where its document changed", [editorDecided, heldAs(editorDecided)], [{ byBox: false, kind: "first-item" }, HELD_EDITOR_MOVED]);

  // C3: a Tab over a selection from an empty sub-item to the first item of a later list touches
  // only first items; the editor's range Tab sinks the untouched parent `b` (the run's documents).
  const ownLine = "* a\n*  b\n\n\n     - \n         - [ ] t\n      <div>\n- [ ] t";
  const ownSpec: Pick<CaseSpec, "from" | "key" | "scope" | "to"> = { from: { item: 2, name: "line-start" }, key: "Tab", scope: "selection", to: { item: 4, name: "line-start" } };
  const ownBefore: GfmItem[] = [["a", null, 1, null], ["b", null, 1, null], ["", "b", 2, null], ["t", "", 3, false], ["t", null, 1, false]];
  const ownAfter: GfmItem[] = [["a", null, 1, null], ["b", "a", 2, null], ["", "b", 3, null], ["t", "", 4, false], ["t", null, 1, false]];
  const parentSunk = noOpDecision(ownLine, parse, places(ownLine), ownSpec, { after: ownAfter, before: ownBefore, taken: true });
  row("C3 the editor sinks only the untouched parent where every touched item is first: the box's reading decides, held", [parentSunk, heldAs(parentSunk)], [{ byBox: true, kind: "first-item" }, HELD_NO_OP]);
  // The selection touches the empty sub-item and its task, not the last task, whose words its end
  // at that line's start does not take in.
  const touchedMoved: GfmItem[] = [["a", null, 1, null], ["b", null, 1, null], ["", "b", 2, null], ["t", "b", 2, false], ["t", null, 1, false]];
  row("C3 control: an editor that moved a touched item is no evidence of an untouched move, so nothing is held", noOpDecision(ownLine, parse, places(ownLine), ownSpec, { after: touchedMoved, before: ownBefore, taken: true }), undefined);

  // B5: words typed after Shift+Tab with the caret after a hard break's backslash change the
  // break's syntax (difference (8)); the block `Para` names its holder by the typed item's words.
  const hard = "- Alpha\n  - Zed\\\n    \\\n    More\n\n    - Bravo\n\n    Para\n- Charlie\n";
  const hardKey = "- Alpha\n- Zed\\\n  \\\n  More\n\n  - Bravo\n\n  Para\n- Charlie\n";
  const inBreak: Case = {
    afterTyping: true,
    beforeKey: hard,
    beforeTyping: { caret: hardKey.indexOf("\\") + 1, text: hardKey },
    box: "- Alpha\n- Zed\\Zed\n  \\\n  More\n\n  - Bravo\n\n  Para\n- Charlie\n",
    editor: "* Alpha\n* ZedZed\\\n  \\\n  More\n\n  * Bravo\n\n  Para\n* Charlie\n",
    key: "Shift-Tab",
    personCaret: { kept: true, where: "unit" },
    typedAt: hardKey.indexOf("\\") + 1,
    typing: { path: "keys", pathDiffers: false, words: "Zed" },
  };
  row("B5 words typed inside a hard break's source: (8), the block Para held by the same item", classed(inBreak), "typed-in-delimiters");
  row("B5 control: Para moved out of that item, or its words changed, differs", [
    classed({ ...inBreak, editor: inBreak.editor.replace("\n  Para\n", "\nPara\n") }),
    classed({ ...inBreak, editor: inBreak.editor.replace("Para", "Parx") }),
  ], ["differs", "differs"]);

  // B6: a newline-key caret anywhere in the blanks after a task's box stands at the start of its
  // words (table v45, T-task-start-spaces), where the editor's Enter keeps those blanks.
  const { editor } = await loadEditor(root);
  const task = "- [ ]   a b";
  const taskPlaces = places(task);
  let mapped: number[] = [];
  let typed: GfmItem[] = [];
  await editor.open(task, ({ view }) => {
    const own = editorItems(view.state.doc);
    const start = own[0].paragraphStart ?? 0;
    const at = (offset: number, key: "Enter" | "Tab", scope: "caret" | "mid-line") =>
      editorPlaceOf(task, taskPlaces, own, { item: 0, name: `at-${offset}` }, key, scope, true);
    mapped = [at(8, "Enter", "mid-line") - start, at(8, "Tab", "caret") - start, at(9, "Enter", "mid-line") - start];
    editor.select(view, at(8, "Enter", "mid-line"), at(8, "Enter", "mid-line"));
    editor.pressKey(view, "Enter");
    editor.put(view, "keys", "Zed");
    typed = editorItems(view.state.doc).map(({ item }) => item);
  });
  row("B6 Enter at 8 stands at the start of the task's words; a Tab caret at 8 and Enter at 9 stay inside them", mapped, [0, 2, 3]);
  row("B6 the editor's Enter there leaves an empty task above and `Zed  a b`, the box's T-task-start-spaces result", typed, read("- [ ] \n- [ ] Zed  a b"));

  // B7: in the box's reading `1.` is difference (2)'s empty item, and `2. C` and `|` after the
  // blank line are later items of its list; the editor holds `1. 2. C` as A's words.
  const control = "- A\n  1.\n  2. C\n\n  3. |";
  const sinkSpec: Pick<CaseSpec, "from" | "key" | "scope" | "to"> = { from: { item: 0, name: "line-start" }, key: "Tab", scope: "selection", to: { item: 1, name: "line-end" } };
  const sunk: Case = {
    beforeKey: control,
    box: "- A\n  1.\n     1. C\n\n     3. |",
    boxEmptySink: boxEmptySinkColumns(control, parse, places(control), sinkSpec),
    editor: "* A 1. 2. C\n\n  3. |\n",
    key: "Tab",
    scope: "selection",
  };
  row("B7 Tab sinks C and `|` under the box's empty `1.`, where the editor holds `|` first in its list and changes nothing: (2)", classed(sunk), "tab-empty-under-words");
  row("B7 control: the same sink with `|` a column off the model's plain move differs", classed({ ...sunk, box: "- A\n  1.\n     1. C\n\n      3. |" }), "differs");
  const liftSpec: Pick<CaseSpec, "from" | "key" | "scope" | "to"> = { from: { item: 0, name: "line-start" }, key: "Shift-Tab", scope: "selection", to: { item: 1, name: "line-end" } };
  const lifted: Case = {
    beforeKey: control,
    box: "- A\n- \n- C\n\n- |",
    editor: "* A 1. 2. C\n* |\n",
    key: "Shift-Tab",
    movedEmptyMarkers: movedEmptyMarkersAt(control, parse, places(control), liftSpec),
    movedLines: movedLinesAt(control, parse, places(control), liftSpec),
    scope: "selection",
  };
  row("B7 Shift+Tab lifts the empty `1.` with the parent list's `-` (ruling 6), C and `|`: (2)", classed(lifted), "tab-empty-under-words");
  row("B7 control: the same lift with the empty item's marker line lost differs", classed({ ...lifted, box: "- A\n- C\n\n- |" }), "differs");

  // B3, one chain: the box reads `>   -` as an empty item under the words `a` / `- -` that a lazy
  // line ends, where GFM's first paragraph shows no such line.
  const lazy = ">   1.\n> a\n  > - a\n    - -\n>   -";
  const lazyEnter: Case = { beforeKey: lazy, box: ">   1.\n> a\n  > - a\n  > - \n  >   \\- -\n>   -", editor: "> 1.\n>\n> a\n>\n> *\n> * ## a - -\n" };
  row("B3 the newline key above a chain the box reads under words a lazy line ends: (2)", classed(lazyEnter), "tab-empty-under-words");
  row("B3 control: the same result where a blank line keeps that line from standing under words differs", classed({ ...lazyEnter, beforeKey: ">   1.\n> a\n  > - a\n    - -\n>\n>   -" }), "differs");

  // B3, interlocked chains (the architect's ruling (b)): Markdown reads each chain's inner marker
  // and the next `b` as words of the item on that chain's line, the box `b` as a paragraph of `a`
  // over the next chain.
  const liftChains: Pick<CaseSpec, "from" | "key" | "scope" | "to"> = { from: { item: 0, name: "line-start" }, key: "Shift-Tab", scope: "selection", to: { item: 1, name: "line-start" } };
  const plain = plainMoveAt(chains, parse, places(chains), liftChains);
  const interlocked: Case = {
    beforeKey: chains,
    box: plain,
    editor: "* a\n  * \\- b\n  *\n    *\n  b\n  * \\- b\n",
    key: "Shift-Tab",
    plainResult: { caret: undefined, text: plain },
    scope: "selection",
  };
  // V1 of intent table v28: Markdown reads each `b` as words of the inner `1.` under a chain.
  const v1 = "- a\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n  - - \n    1. 1.\n  b\n- Last x";
  row("B3 the chains and V1's interlock, and the model lifts the first chain's outer item", [interlockedChains(chains, parse), interlockedChains(v1, parse), plain], [true, true, "- a\n- - \n  b\n  - - \n  b\n  - - \n  b"]);
  row("B3 the box writes the model's own result and both boxes keep every word: interlocked-chains", classed(interlocked), INTERLOCKED_CHAINS);
  row("B3 control: a box that lifts the third chain in place of the first, or an editor that lost the words `b`, differs", [
    classed({ ...interlocked, box: "- a\n  - - \n  b\n  - - \n  b\n- - \n  b" }),
    classed({ ...interlocked, editor: "* a\n  * \\-\n  *\n    *\n  * \\-\n" }),
  ], ["differs", "differs"]);
  const single = "- Alpha\n  - - \n- Charlie";
  const apart = "- a\n  - - \n- b\n  - - ";
  row("B3 control: one difference (2) line, and two whose runs do not interlock, are no interlocked chains", [interlockedChains(single, parse), interlockedChains(apart, parse)], [false, false]);
  row("B3 control: there a box that writes the model's result is still compared with the editor's document, and differs", [
    classed({ beforeKey: single, box: "- Alpha\n- - \n- Charlie", editor: "* Alpha\n* Charlie\n", key: "Shift-Tab", plainResult: { caret: undefined, text: "- Alpha\n- - \n- Charlie" } }),
    classed({ beforeKey: apart, box: "- a\n- - \n- b\n  - - ", editor: "* a\n* b\n", key: "Shift-Tab", plainResult: { caret: undefined, text: "- a\n- - \n- b\n  - - " } }),
  ], ["differs", "differs"]);

  // B3, interlocked chains: Enter at the start of V1's first and third `b`, which the box reads as
  // later paragraphs of `a`, splits `a`, so the new item `- b` keeps `a`'s content column; GFM
  // reads each `b` as words of the chain above it, whose column the new item does not keep.
  const v1Places = places(v1);
  const splits = [2, 8].map((item) => {
    const spec = { from: { item, name: "cont-1-start" }, key: "Enter", scope: "mid-line" } as const;
    const offset = offsetOf(v1Places, spec.from);
    const result = plainNewlineAt(v1, parse, v1Places, spec);
    if (result === undefined) throw new Error(`no plain newline result at ${item + 1}:cont-1-start`);
    const padded = `${result.text.slice(0, result.caret - 1)} ${result.text.slice(result.caret - 1)}`;
    return { offset, padded, result };
  });
  row("B3 the model's split of `a` at a `b` keeps `a`'s content column as the box reads the text", splits.map(({ offset, result }) => boxSplitColumnKept(v1, offset, result.text, result.caret, parse)), [true, true]);
  row("B3 control: a split there whose padding is one space wider keeps no column", splits.map(({ offset, padded, result }) => boxSplitColumnKept(v1, offset, padded, result.caret + 1, parse)), [false, false]);
  const v1Enter = (text: string, caret: number, offset: number): Case => ({
    beforeKey: v1,
    box: text,
    editor: "* a\n  * \\-\n    1. 1. \n    2. b\n  *\n    *\n    1.\n       1.\n  b\n  * \\-\n    1. 1\\. b\n  *\n    *\n    1.\n       1.\n  b\n* Last x\n",
    plainResult: splits[0].result,
    scope: "mid-line",
    splitColumn: boxSplitColumnKept(v1, offset, text, caret, parse),
    textareaCaret: caret,
  });
  const [first] = splits;
  row("B3 the box writes the model's split at the first `b`: interlocked-chains; with the wider padding it differs", [
    classed(v1Enter(first.result.text, first.result.caret, first.offset)),
    classed(v1Enter(first.padded, first.result.caret + 1, first.offset)),
  ], [INTERLOCKED_CHAINS, "differs"]);

  // C2 (the architect's ruling): before the key Dispatch read the quote's `-` as words, its readers
  // holding the indented code above open; after the key it reads the box's empty item there, and
  // the editor keeps the words.
  const held = "- a\n  -\n\n      code\n  - > - \n    > - b";
  const heldEnter: Case = {
    beforeKey: held,
    box: "- a\n- \n  -\n\n      code\n  - > - \n    > - b",
    editor: "*\n* ## a\n\n  ```\n  code\n  ```\n\n  *\n    > \\-\n    >\n    > * b\n",
  };
  row("C2 Enter at the end of `a`: the quote's `-` that Dispatch read as words under held code is the box's empty item after the key: (2)", classed(heldEnter), "tab-empty-under-words");
  row("C2 control: where a fence, not indented code, stood above that line, Dispatch read it as the box did, and the same change differs", classed({
    beforeKey: "- a\n  -\n\n  ```\n  code\n  ```\n  - > - \n    > - b",
    box: "- a\n- \n  -\n\n  ```\n  code\n  ```\n  - > - \n    > - b",
    editor: heldEnter.editor,
  }), "differs");
  return rows;
}

if (import.meta.main) {
  const root = process.argv[2];
  if (root === undefined || process.argv.length > 3) throw new Error("usage: bun fixtures-classifier.ts <root>");
  console.log(`classifier fixtures: ${await classifierControls(root)} rows passed`);
}
