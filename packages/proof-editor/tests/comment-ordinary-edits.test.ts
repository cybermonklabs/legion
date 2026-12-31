import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import { BY, blockOf, selectBlock, selectRange } from "./block-id-paste-fixture";
import { type MarksEditor, press, typeText, withMarksEditor } from "./marks-editor";
import {
  type Clipboard,
  cellHolding,
  copySelection,
  cutSelection,
  pasteEvent,
  placeCaret,
  replayDrag,
  selectCells,
  withHTMLElementGlobal,
} from "./paste";

const WORDS = "beta gamma";
const PARAGRAPHS = "Alpha beta gamma.\n\nOther text.\n\nLast.\n";
const LIST = "- one\n- two beta gamma\n- three\n";
const TABLE = "| A | B |\n| --- | --- |\n| beta gamma | b |\n| c | d |\n\nOther text.\n";
const BESIDE_TABLE = "Alpha beta gamma.\n\n| A | B |\n| --- | --- |\n| a | b |\n";

function shownWords(block: ProseMirrorNode, id: string): string {
  let words = "";
  let open = false;
  block.descendants((node) => {
    if (!node.isText) return true;
    const marked = node.marks.some((mark) => mark.attrs.id === id);
    if (marked !== open) words += marked ? "[" : "]";
    open = marked;
    words += node.text;
    return true;
  });
  return open ? `${words}]` : words;
}

function shown(doc: ProseMirrorNode, id: string): string {
  const blocks: string[] = [];
  doc.descendants((node, pos) => {
    if (node.type.name.endsWith("_row")) {
      blocks.push(node.children.map((cell) => shownWords(cell, id)).join(" | "));
      return false;
    }
    if (!node.isTextblock) return true;
    const $pos = doc.resolve(pos);
    let items = "";
    for (let depth = $pos.depth; depth > 0; depth -= 1) {
      if ($pos.node(depth).type.name === "list_item") items += "- ";
    }
    blocks.push(items + shownWords(node, id));
    return false;
  });
  return blocks.join(" / ");
}

function rangeOf(view: EditorView, words: string): { from: number; to: number } {
  let from = -1;
  view.state.doc.descendants((node, pos) => {
    if (from >= 0) return false;
    if (!node.isTextblock) return true;
    const at = node.textContent.indexOf(words);
    if (at >= 0) from = pos + 1 + at;
    return false;
  });
  if (from < 0) throw new Error(`no block holds ${JSON.stringify(words)}`);
  return { from, to: from + words.length };
}

function selectWords(view: EditorView, words: string): void {
  const { from, to } = rangeOf(view, words);
  selectRange(view, from, to);
}

function pasteAfter(view: EditorView, words: string, clipboard: Required<Clipboard>): void {
  placeCaret(view, rangeOf(view, words).to);
  pasteEvent(view, clipboard);
}

function copyWords(view: EditorView, words: string): Required<Clipboard> {
  selectWords(view, words);
  return copySelection(view);
}

function cutWords(view: EditorView, words: string): Required<Clipboard> {
  selectWords(view, words);
  return cutSelection(view);
}

function copyThenDelete(view: EditorView, words: string): Required<Clipboard> {
  const copied = copyWords(view, words);
  view.dispatch(view.state.tr.deleteSelection());
  return copied;
}

function dragWords(view: EditorView, move: boolean): void {
  selectWords(view, WORDS);
  replayDrag(view, move, () => ({ after: blockOf(view.state.doc, "Other text.").pos }));
}

function moveItem(view: EditorView, key: "ArrowUp" | "ArrowDown"): void {
  placeCaret(view, rangeOf(view, "two").to);
  view.focus();
  expect(press(view, key, { altKey: true, shiftKey: true })).toBe(true);
}

function deleteBefore(view: EditorView, pos: number): void {
  view.dispatch(view.state.tr.delete(pos - 1, pos));
}

interface Row {
  readonly name: string;
  readonly document?: string;
  readonly act: (view: EditorView, press: MarksEditor["press"]) => void;
  readonly after: string;
}

const ROWS: readonly Row[] = [
  {
    act: (view) => pasteAfter(view, "Other text.", copyWords(view, WORDS)),
    after: "Alpha [beta gamma]. / Other text.beta gamma / Last.",
    name: "copy the words and paste them elsewhere",
  },
  {
    act: (view) => pasteAfter(view, "Other text.", cutWords(view, WORDS)),
    after: "Alpha . / Other text.[beta gamma] / Last.",
    name: "cut the words and paste them elsewhere",
  },
  {
    act: (view) => pasteAfter(view, "Alpha ", cutWords(view, WORDS)),
    after: "Alpha [beta gamma]. / Other text. / Last.",
    name: "cut the words and paste them back in place",
  },
  {
    act: (view) => pasteAfter(view, "beta ", cutWords(view, "gamma")),
    after: "Alpha [beta gamma]. / Other text. / Last.",
    name: "cut a part of the words and paste it back in place",
  },
  {
    act: (view) => pasteAfter(view, "gamma", cutWords(view, "beta ")),
    after: "Alpha [gammabeta ]. / Other text. / Last.",
    name: "cut the first of the words and paste it directly behind the rest",
  },
  {
    act: (view) => pasteAfter(view, "then", cutWords(view, "gamma")),
    after: "Alpha [beta ] thengamma more.",
    document: "Alpha beta gamma then more.\n",
    name: "cut a part of the words and paste it one word away from the rest",
  },
  {
    act: (view) => pasteAfter(view, "gamma", copyWords(view, "gamma")),
    after: "Alpha [beta gamma]gamma. / Other text. / Last.",
    name: "copy a part of the words and paste it directly behind them",
  },
  {
    act: (view) => {
      const cut = cutWords(view, "gamma");
      pasteAfter(view, "beta ", cut);
      pasteAfter(view, "gamma", cut);
    },
    after: "Alpha [beta gamma]gamma. / Other text. / Last.",
    name: "cut a part of the words, paste it back in place and paste it again behind them",
  },
  {
    act: (view) => {
      const cut = cutWords(view, "gamma");
      placeCaret(view, rangeOf(view, "beta ").to);
      typeText(view, "x");
      pasteAfter(view, "beta x", cut);
    },
    after: "Alpha [beta ]xgamma. / Other text. / Last.",
    name: "cut a part of the words, type a letter behind the rest and paste behind the letter",
  },
  {
    act: (view) => {
      const cut = cutWords(view, "gamma");
      placeCaret(view, rangeOf(view, "be").to);
      typeText(view, "x");
      pasteAfter(view, "bex", cut);
    },
    after: "Alpha [bex]gamma[ta ]. / Other text. / Last.",
    name: "cut a part of the words, type a letter inside the rest and paste behind the letter",
  },
  {
    act: (view) => pasteAfter(view, "Other text.", copyThenDelete(view, WORDS)),
    after: "Alpha . / Other text.[beta gamma] / Last.",
    name: "copy the words, delete them and paste them elsewhere",
  },
  {
    act: (view) => {
      selectBlock(view, "Alpha beta gamma.");
      const copied = copySelection(view);
      view.dispatch(view.state.tr.deleteSelection());
      pasteAfter(view, "Other text.", copied);
    },
    after: "Other text. / Alpha [beta gamma]. / Last.",
    name: "copy the whole paragraph, delete it and paste it elsewhere",
  },
  {
    act: (view) => {
      const copied = copyWords(view, "Other");
      selectWords(view, "Alpha beta gamma.");
      pasteEvent(view, copied);
    },
    after: "Other / Other text. / Last.",
    name: "paste other words over a selection that holds the words",
  },
  {
    act: (view) => {
      const copied = copyWords(view, "Other");
      selectWords(view, "gamma");
      pasteEvent(view, copied);
    },
    after: "Alpha [beta ]Other. / Other text. / Last.",
    name: "paste other words over a part of the words",
  },
  {
    act: (view) => {
      const copied = copyWords(view, WORDS);
      selectWords(view, WORDS);
      pasteEvent(view, copied);
    },
    after: "Alpha [beta gamma]. / Other text. / Last.",
    name: "copy the words and paste them over themselves",
  },
  {
    act: (view) => {
      const cut = cutWords(view, WORDS);
      pasteAfter(view, "Other text.", cut);
      pasteAfter(view, "Last.", cut);
    },
    after: "Alpha . / Other text.[beta gamma] / Last.beta gamma",
    name: "cut the words and paste them twice",
  },
  {
    act: (view) => {
      const copied = copyThenDelete(view, WORDS);
      pasteAfter(view, "Other text.", copied);
      pasteAfter(view, "Last.", copied);
    },
    after: "Alpha . / Other text.[beta gamma] / Last.beta gamma",
    name: "copy the words, delete them and paste them twice",
  },
  {
    act: (view, key) => {
      const cut = cutWords(view, WORDS);
      pasteAfter(view, "Other text.", cut);
      key("Mod-z");
      pasteAfter(view, "Last.", cut);
    },
    after: "Alpha . / Other text. / Last.[beta gamma]",
    name: "cut the words, paste them, undo the paste and paste them elsewhere",
  },
  {
    act: (view) => dragWords(view, true),
    after: "Alpha . / Other text. / [beta gamma] / Last.",
    name: "drag the words elsewhere",
  },
  {
    act: (view) => dragWords(view, false),
    after: "Alpha [beta gamma]. / Other text. / beta gamma / Last.",
    name: "drag a copy of the words elsewhere",
  },
  {
    act: (view, key) => {
      placeCaret(view, rangeOf(view, WORDS).from);
      key("Enter");
    },
    after: "Alpha  / [beta gamma]. / Other text. / Last.",
    name: "Enter before the words",
  },
  {
    act: (view, key) => {
      placeCaret(view, rangeOf(view, "beta").to);
      key("Enter");
    },
    after: "Alpha [beta] / [ gamma]. / Other text. / Last.",
    name: "Enter inside the words",
  },
  {
    act: (view, key) => {
      placeCaret(view, rangeOf(view, WORDS).to);
      key("Enter");
    },
    after: "Alpha [beta gamma] / . / Other text. / Last.",
    name: "Enter after the words",
  },
  {
    act: (view) => deleteBefore(view, rangeOf(view, WORDS).from),
    after: "Alpha[beta gamma]. / Other text. / Last.",
    name: "delete the character before the words",
  },
  {
    act: (view) => deleteBefore(view, rangeOf(view, "beta").to),
    after: "Alpha [bet gamma]. / Other text. / Last.",
    name: "delete a character inside the words",
  },
  {
    act: (view) => deleteBefore(view, rangeOf(view, "gamma.").to),
    after: "Alpha [beta gamma] / Other text. / Last.",
    name: "delete the character after the words",
  },
  {
    act: (view, key) => {
      placeCaret(view, rangeOf(view, "Other").from);
      key("Backspace");
    },
    after: "Alpha [beta gamma].Other text. / Last.",
    name: "join a paragraph to the one that holds the words",
  },
  {
    act: (view, key) => {
      placeCaret(view, rangeOf(view, "Alpha").from);
      key("Backspace");
    },
    after: "Other text.Alpha [beta gamma]. / Last.",
    document: "Other text.\n\nAlpha beta gamma.\n\nLast.\n",
    name: "join the paragraph that holds the words to the one before it",
  },
  {
    act: (view) => moveItem(view, "ArrowUp"),
    after: "- two [beta gamma] / - one / - three",
    document: LIST,
    name: "move the list item that holds the words up",
  },
  {
    act: (view) => moveItem(view, "ArrowDown"),
    after: "- one / - three / - two [beta gamma]",
    document: LIST,
    name: "move the list item that holds the words down",
  },
  {
    act: (view, key) => {
      placeCaret(view, rangeOf(view, "two").from);
      view.dom.focus();
      key("Tab");
    },
    after: "- one / - - two [beta gamma] / - three",
    document: LIST,
    name: "indent the list item that holds the words",
  },
  {
    act: (view) => {
      const cut = cutWords(view, WORDS);
      placeCaret(view, cellHolding(view.state.doc, "b") + 2);
      pasteEvent(view, cut);
    },
    after: "Alpha . / A | B / a | [beta gamma]b",
    document: BESIDE_TABLE,
    name: "cut the words and paste them into a table cell",
  },
  {
    act: (view) => {
      const copied = copyThenDelete(view, WORDS);
      placeCaret(view, cellHolding(view.state.doc, "b") + 2);
      pasteEvent(view, copied);
    },
    after: "Alpha . / A | B / a | [beta gamma]b",
    document: BESIDE_TABLE,
    name: "copy the words, delete them and paste them into a table cell",
  },
  {
    act: (view) => pasteAfter(view, "Other text.", cutWords(view, WORDS)),
    after: "A | B /  | b / c | d / Other text.[beta gamma]",
    document: TABLE,
    name: "cut the words out of a table cell and paste them into a paragraph",
  },
  {
    act: (view) => pasteAfter(view, "Other text.", copyThenDelete(view, WORDS)),
    after: "A | B /  | b / c | d / Other text.[beta gamma]",
    document: TABLE,
    name: "copy the words in a table cell, delete them and paste them into a paragraph",
  },
  {
    act: (view) => {
      const { doc } = view.state;
      selectCells(view, cellHolding(doc, WORDS), cellHolding(doc, "b"));
      const cut = cutSelection(view);
      selectCells(view, cellHolding(view.state.doc, "c"), cellHolding(view.state.doc, "d"));
      withHTMLElementGlobal(() => pasteEvent(view, cut));
    },
    after: "A | B /  |  / [beta gamma] | b / Other text.",
    document: TABLE,
    name: "cut whole cells and paste them onto other cells",
  },
];

test.each([...ROWS])(
  "a comment on words, and its place after undo and redo: $name",
  async ({ act, after, document = PARAGRAPHS }) => {
    await withMarksEditor(document, ({ depths, press: key, view }) => {
      const id = comment(view, WORDS, BY, "", rangeOf(view, WORDS)).id as string;
      const before = shown(view.state.doc, id);
      const start = depths().history;
      act(view, key);
      const acted = shown(view.state.doc, id);
      let steps = 0;
      while (depths().history > start && steps < 9) {
        key("Mod-z");
        steps += 1;
      }
      const undone = shown(view.state.doc, id);
      for (let step = 0; step < steps; step += 1) key("Mod-Shift-z");

      expect({ acted, redone: shown(view.state.doc, id), undone }).toEqual({
        acted: after,
        redone: after,
        undone: before,
      });
    });
  }
);
