/**
 * The two cases that decide whether the editor can write a composition's text itself
 * (`src/composed-text.ts`) without taking from Chromium a composition it still holds. Each row
 * sends the composition's events through ProseMirror's own listeners on the editable, as the page
 * does, in the order the measured real-Chromium runs sent them, and puts in the reads ProseMirror
 * made of the page between them as transactions. These rows are scaffolding: happy-dom has no
 * native composition, so they show what the plugin writes for a given order of events, never
 * whether Chromium keeps its composition.
 *
 * 1. A composition of `Zed\nMores` before Bravo in a paragraph, which Chromium starts again at its
 *    update after the one whose text first holds a line break, then a press in `Bra|vo`, and a new
 *    composition of Q, Qu and Qui there, which ends with Chromium's commit, its cancel, or the
 *    commit Chromium sends as the editor loses focus.
 * 2. A composition of `Zed\nMore` in the outer item of `- - Bravo`, set once and set in steps,
 *    which Chromium holds until its commit while its reads leave the list malformed.
 */
import { expect, test } from "bun:test";
import type { Node } from "@milkdown/kit/prose/model";
import type { Transaction } from "@milkdown/kit/prose/state";
import { ReplaceStep } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { isComposedTextWrite } from "../src/composed-text";
import { endOfTask } from "../src/progressive-build";
import { type MarksEditor, withMarksEditor } from "./marks-editor";
import { placeCaret } from "./paste";

/** The position before the first occurrence of `quote` in the document's text. */
function before(doc: Node, quote: string): number {
  let found: number | undefined;
  doc.descendants((node, pos) => {
    if (found !== undefined) return false;
    const at = node.isText ? (node.text ?? "").indexOf(quote) : -1;
    if (at >= 0) found = pos + at;
    return true;
  });
  if (found === undefined) throw new Error(`the document holds no ${JSON.stringify(quote)}`);
  return found;
}

/** The position inside the document's first text block, which holds no text. */
function firstEmptyTextblock(doc: Node): number {
  let found: number | undefined;
  doc.descendants((node, pos) => {
    if (found !== undefined) return false;
    if (node.isTextblock) {
      if (node.content.size !== 0) throw new Error("the document's first text block holds text");
      found = pos + 1;
    }
    return true;
  });
  if (found === undefined) throw new Error("the document holds no text block");
  return found;
}

/** The words of `block`: its text, `⏎` for a hard break that stores a line break and `￼` for any
 *  other inline leaf, with those of each block it holds after them, each after a `|` where words
 *  came before. */
function wordsOf(block: Node): string {
  let words = "";
  block.forEach((child) => {
    if (child.isText) words += child.text;
    else if (child.type.name === "hardbreak" && child.attrs.isInline === false) words += "⏎";
    else if (child.isInline) words += "\uFFFC";
    else words += `${words ? "|" : ""}${wordsOf(child)}`;
  });
  return words;
}

/** Each text block of `doc`, in order, as its type and its words (`wordsOf`). */
function blocks(doc: Node): string[][] {
  const read: string[][] = [];
  doc.descendants((node) => {
    if (!node.isTextblock) return true;
    read.push([node.type.name, wordsOf(node)]);
    return false;
  });
  return read;
}

/** `node` as its nesting of blocks: a text block as its type and words, any other node as its
 *  type and its children's shapes. */
function shape(node: Node): string {
  if (node.isTextblock) return `${node.type.name}:${wordsOf(node)}`;
  const children: string[] = [];
  node.forEach((child) => {
    children.push(shape(child));
  });
  return `${node.type.name}(${children.join(", ")})`;
}

/** One read of a composition that puts `words` over `from`-`to` of a text block as one step,
 *  carrying ProseMirror's `"composition"` meta: each line break of `words` a split of the block. */
function readOver(view: EditorView, from: number, to: number, words: string): void {
  const scratch = view.state.tr.delete(from, to);
  let at = from;
  for (const [index, line] of words.split("\n").entries()) {
    if (index > 0) {
      scratch.split(at);
      at += 2;
    }
    if (line) scratch.insertText(line, at);
    at += line.length;
  }
  const read = new ReplaceStep(from, to, scratch.doc.slice(from, at));
  view.dispatch(view.state.tr.step(read).setMeta("composition", 1));
}

/** Sends a composition event carrying `data` through ProseMirror's own listener on the editable,
 *  as the page does, so that ProseMirror composes from a `compositionstart` until a
 *  `compositionend` reaches that listener. */
function composeOnThePage(
  view: EditorView,
  type: "compositionend" | "compositionstart" | "compositionupdate",
  data = ""
): void {
  view.dom.dispatchEvent(Object.assign(new window.CompositionEvent(type), { data }));
}

/** The updates of a composition at `caret`, through ProseMirror's own listeners, each carrying a
 *  text of `texts`, which ProseMirror reads over the one before it (`readOver`). */
function growAt(view: EditorView, caret: number, texts: readonly string[]): void {
  let read = 0;
  for (const text of texts) {
    composeOnThePage(view, "compositionupdate", text);
    readOver(view, caret, caret + read, text);
    read = text.length;
  }
}

/** Chromium starting the composition again, with no `compositionend` for the one it lost, through
 *  ProseMirror's own listeners: its update carries `text`, the whole text from the first start,
 *  which ProseMirror reads in at `at`, after what it read before. */
function startedAgain(view: EditorView, text: string, at: number): void {
  composeOnThePage(view, "compositionstart");
  composeOnThePage(view, "compositionupdate", text);
  readOver(view, at, at, text);
}

/** A press of the mouse on the editable, through its capture listeners and ProseMirror's own
 *  handler of it, which stops ProseMirror's composing. happy-dom lays nothing out, so the press
 *  finds no position, and the rows put the caret where the press puts it. */
function pressOnThePage(view: EditorView): void {
  view.posAtCoords = () => null;
  try {
    view.dom.dispatchEvent(new window.MouseEvent("mousedown", { bubbles: true, cancelable: true }));
  } finally {
    Reflect.deleteProperty(view, "posAtCoords");
  }
}

/** The editable losing focus: its `blur`, through its own listeners, ProseMirror's among them. */
function blurOnThePage(view: EditorView): void {
  view.dom.dispatchEvent(new window.FocusEvent("blur"));
}

/** What `view` applies from now on: every transaction, appended ones among them, and each
 *  document a dispatch leaves; and each composition event that reaches the editable. */
function watch(view: EditorView): {
  readonly applied: Transaction[];
  readonly docs: Node[];
  readonly heard: string[];
} {
  const applied: Transaction[] = [];
  const docs: Node[] = [];
  const heard: string[] = [];
  view.setProps({
    dispatchTransaction: (tr: Transaction) => {
      const { state, transactions } = view.state.applyTransaction(tr);
      applied.push(...transactions);
      docs.push(state.doc);
      view.updateState(state);
    },
  });
  for (const type of ["compositionstart", "compositionend"]) {
    view.dom.addEventListener(type, () => heard.push(type));
  }
  return { applied, docs, heard };
}

/** Presses Undo once for each document of `undone`, newest first, each giving back that
 *  document as `read` reads it. */
function undoesTo<T>(editor: MarksEditor, undone: readonly T[], read: (doc: Node) => T): void {
  for (const [index, back] of undone.entries()) {
    editor.press("Mod-z");
    expect(read(editor.view.state.doc), `Undo ${index + 1}`).toEqual(back);
  }
}

const TWO_PARAGRAPHS = "Alpha Bravo\n\nCharlie";

// The paragraph case, in the order of the measured runs: `Zed`, then `Zed\nMore`, which Chromium
// splits the paragraph for and ProseMirror reads as two paragraphs, then `Zed\nMores`, for which
// Chromium starts the composition again and puts the whole text in again after `More`. The plugin
// leaves the split read alone, since nothing says Chromium lost the composition yet, and writes
// the text over the restart's read in the transaction that reads it. After a press in `Bra|vo`,
// the new composition of Q, Qu and Qui is one Chromium holds: the plugin writes nothing while it
// composes, and its start redraws nothing.
for (const undo of ["local", "shared"] as const) {
  for (const ending of ["commit", "cancel", "blur"] as const) {
    test(`under ${undo} Undo, a composition of Q after a press in Bravo, which follows a composition of Zed\\nMores that Chromium started again, is never written while it composes, and its ${ending} gives the approved document and Undo`, async () => {
      await withMarksEditor(
        TWO_PARAGRAPHS,
        async (editor) => {
          const { view } = editor;
          const seed = blocks(view.state.doc);
          const { applied, docs, heard } = watch(view);
          const caret = before(view.state.doc, "Bravo");
          placeCaret(view, caret);
          composeOnThePage(view, "compositionstart");
          growAt(view, caret, ["Zed", "Zed\nMore"]);
          expect(blocks(view.state.doc), "Chromium's split read of a held composition").toEqual([
            ["paragraph", "Alpha Zed"],
            ["paragraph", "MoreBravo"],
            ["paragraph", "Charlie"],
          ]);
          expect(applied.filter(isComposedTextWrite), "no write while it is held").toHaveLength(0);
          startedAgain(view, "Zed\nMores", before(view.state.doc, "MoreBravo") + "More".length);
          const old = [
            ["paragraph", "Alpha Zed⏎MoresBravo"],
            ["paragraph", "Charlie"],
          ];
          expect(blocks(view.state.doc), "the restart's read is written over").toEqual(old);
          expect(
            docs.some((doc) => blocks(doc).some(([, words]) => words === "MoreZed")),
            "no document the view took held the doubled read"
          ).toBe(false);
          pressOnThePage(view);
          const at = before(view.state.doc, "Bravo") + "Bra".length;
          placeCaret(view, at);
          const reads = view.state.doc;
          const written = applied.filter(isComposedTextWrite).length;
          composeOnThePage(view, "compositionstart");
          expect(view.state.doc.eq(reads), "the new start redraws nothing").toBe(true);
          expect(view.state.selection.head, "the caret stays where the press put it").toBe(at);
          expect(view.composing).toBe(true);
          growAt(view, at, ["Q", "Qu", "Qui"]);
          expect(blocks(view.state.doc)).toEqual([
            ["paragraph", "Alpha Zed⏎MoresBraQuivo"],
            ["paragraph", "Charlie"],
          ]);
          if (ending === "cancel") {
            composeOnThePage(view, "compositionupdate", "");
            readOver(view, at, at + "Qui".length, "");
            composeOnThePage(view, "compositionend", "");
          } else {
            // A commit, and the commit Chromium sends as a press outside the editor takes the
            // focus, before the editable's blur.
            composeOnThePage(view, "compositionend", "Qui");
            if (ending === "blur") blurOnThePage(view);
          }
          await endOfTask();
          expect(
            applied.filter(isComposedTextWrite),
            "nothing written for the new composition"
          ).toHaveLength(written);
          expect(heard, "the plugin sent no composition event of its own").toEqual([
            "compositionstart",
            "compositionstart",
            "compositionstart",
            "compositionend",
          ]);
          if (ending === "cancel") {
            expect(blocks(view.state.doc)).toEqual(old);
            undoesTo(editor, [seed], blocks);
          } else {
            expect(blocks(view.state.doc)).toEqual([
              ["paragraph", "Alpha Zed⏎MoresBraQuivo"],
              ["paragraph", "Charlie"],
            ]);
            undoesTo(editor, [old, seed], blocks);
          }
        },
        { undo }
      );
    });
  }
}

const OUTER = "- - Bravo\n\nOther";

/** Puts in, as one read of the composition, the outer list of `view`'s document as Chromium's
 *  reads leave it in the measured runs: an item for each of `items`, the first holding a sublist
 *  of `sublist` where it is given. */
function readTheList(view: EditorView, items: readonly string[], sublist?: string): void {
  const { schema } = view.state;
  const { bullet_list: list, list_item: item, paragraph } = schema.nodes;
  const itemOf = (words: string, rest: Node[] = []) =>
    item.create(null, [paragraph.create(null, words ? schema.text(words) : null), ...rest]);
  const made = list.create(
    null,
    items.map((words, index) =>
      index === 0 && sublist !== undefined
        ? itemOf(words, [list.create(null, [itemOf(sublist)])])
        : itemOf(words)
    )
  );
  const outer = view.state.doc.firstChild;
  if (outer === null) throw new Error("the document holds no list");
  view.dispatch(view.state.tr.replaceWith(0, outer.nodeSize, made).setMeta("composition", 1));
}

// The outer item, which Chromium holds from its one start to its commit: every update's text is
// the whole composed text, and the reads leave the list malformed while it composes, in steps as
// the measured runs read it (`- Zed`, `- Z`, `- Moreed`, `- M`, with Bravo gone), set once as
// ProseMirror reads one split of the item's paragraph. The commit is an update, its reads, and a
// `compositionend`. The plugin writes nothing until the end, then puts the text in place of the
// caret of the document from before the composition, which keeps Bravo.
const OUTER_ROWS = [
  {
    name: "set once",
    compose: (view: EditorView, caret: number) => {
      growAt(view, caret, ["Zed\nMore"]);
    },
  },
  {
    name: "set in steps",
    compose: (view: EditorView, caret: number) => {
      growAt(view, caret, ["Z", "Ze", "Zed"]);
      composeOnThePage(view, "compositionupdate", "Zed\nM");
      readTheList(view, ["Zed", "M"], "Bravo");
      composeOnThePage(view, "compositionupdate", "Zed\nMo");
      readTheList(view, ["Zed", "Z", "MoedBravo", "M"]);
      composeOnThePage(view, "compositionupdate", "Zed\nMore");
      readTheList(view, ["Zed", "Z", "Moreed", "M"]);
      expect(
        blocks(view.state.doc).some(([, words]) => words.includes("Bravo")),
        "the reads have taken Bravo out"
      ).toBe(false);
      composeOnThePage(view, "compositionupdate", "Zed\nMore");
      readTheList(view, ["Zed", "Z", "Moreed", "M"]);
    },
  },
] as const;

for (const undo of ["local", "shared"] as const) {
  for (const { name, compose } of OUTER_ROWS) {
    test(`under ${undo} Undo, a composition of Zed\\nMore ${name} in the outer item of - - Bravo is never written while it composes, and its commit is the item's words with a hard break, its sublist Bravo kept, and one Undo takes it back`, async () => {
      await withMarksEditor(
        OUTER,
        async (editor) => {
          const { view } = editor;
          const seed = shape(view.state.doc);
          const { applied } = watch(view);
          const caret = firstEmptyTextblock(view.state.doc);
          placeCaret(view, caret);
          composeOnThePage(view, "compositionstart");
          compose(view, caret);
          expect(applied.filter(isComposedTextWrite), "no write while it is held").toHaveLength(0);
          composeOnThePage(view, "compositionend", "Zed\nMore");
          await endOfTask();
          expect(applied.filter(isComposedTextWrite), "one write at its end").toHaveLength(1);
          expect(shape(view.state.doc)).toBe(
            "doc(bullet_list(list_item(paragraph:Zed⏎More, bullet_list(list_item(paragraph:Bravo)))), paragraph:Other)"
          );
          undoesTo(editor, [seed], shape);
        },
        { undo }
      );
    });
  }
}
