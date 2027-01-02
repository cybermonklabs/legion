import { expect, test } from "bun:test";
import { NodeSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as Y from "yjs";
import { selectItem, selectRange, selectWords, startOfWords } from "./block-id-paste-fixture";
import { pressKey, typeText, words } from "./marks-editor";
import {
  cellHolding,
  copySelection,
  endOfText,
  pasteEvent,
  placeCaret,
  replayDrag,
  selectCells,
  tableRows,
  withHTMLElementGlobal,
} from "./paste";
import { SHARED_UNDO, withTwoEditors } from "./two-editors";

const LIST = "first\n\n- one\n- two\n- three\n\nlast\n";

function typeAfter(view: EditorView, text: string, letters: string): void {
  placeCaret(view, endOfText(view.state.doc, text));
  typeText(view, letters);
}

function selectPicture(view: EditorView): void {
  const pictures: number[] = [];
  view.state.doc.descendants((node, pos) => {
    if (node.type.name === "image") pictures.push(pos);
  });
  view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, pictures[0])));
}

const PICTURE = "![p](https://example.com/p.png)";
const SECOND_PICTURE = "![q](https://example.com/q.png)";

interface Loss {
  stored: string;
  select: (view: EditorView) => void;
  change: (alice: EditorView) => void;
  markdown: string;
}

function deleteAndTypeAfter(text: string): (alice: EditorView) => void {
  return (alice) => {
    alice.dispatch(alice.state.tr.deleteSelection());
    typeAfter(alice, text, " word");
  };
}

function dragItemBelow(text: string): (alice: EditorView) => void {
  return (alice) =>
    withHTMLElementGlobal(() =>
      replayDrag(alice, true, () => ({ after: startOfWords(alice.state.doc, text) - 2 }))
    );
}

const FOUR = "- one\n- two\n- three\n- four\n";

const SAME_PICTURE = `- one ${PICTURE}\n- two ${PICTURE}\n- three ${PICTURE}\n- end\n`;

const SENTENCES = "- Ask one.\n- Ask two.\n- Ask three.\n- end\n";

function dragItem(item: string, below: string): (alice: EditorView) => void {
  return (alice) => {
    selectItem(alice, item);
    dragItemBelow(below)(alice);
  };
}

const LOSSES: Record<string, Loss> = {
  "the last item of a list selected whole, which another page deletes": {
    stored: LIST,
    select: (view) => selectItem(view, "three"),
    change: deleteAndTypeAfter("first"),
    markdown: "first word\n\n* one\n* two\n\nXlast\n",
  },
  "an item with another below it selected whole, which another page deletes": {
    stored: LIST,
    select: (view) => selectItem(view, "two"),
    change: deleteAndTypeAfter("three"),
    markdown: "first\n\n* one\n* Xthree word\n\nlast\n",
  },
  "the last item of a list with a divider below it selected whole, which another page deletes": {
    stored: "first\n\n- one\n- two\n\n---\n\nlast\n",
    select: (view) => selectItem(view, "two"),
    change: deleteAndTypeAfter("first"),
    markdown: "first word\n\n* one\n\n***\n\nXlast\n",
  },
  "a picture at the end of a paragraph selected whole, which another page deletes": {
    stored: `first\n\nsee ${PICTURE}\n`,
    select: selectPicture,
    change: deleteAndTypeAfter("first"),
    markdown: "first word\n\nsee X\n",
  },
  "a picture between words and another picture selected whole, which another page deletes": {
    stored: `first\n\nsee ${PICTURE}${SECOND_PICTURE}\n`,
    select: selectPicture,
    change: deleteAndTypeAfter("first"),
    markdown: `first word\n\nsee X${SECOND_PICTURE}\n`,
  },
  "an item selected whole, which another page drags to the end of its list": {
    stored: FOUR,
    select: (view) => selectItem(view, "two"),
    change: dragItemBelow("four"),
    markdown: "* one\n* Xthree\n* four\n* two\n",
  },
  "an item selected whole, in front of which another page drags a later item": {
    stored: FOUR,
    select: (view) => selectItem(view, "two"),
    change: dragItem("four", "one"),
    markdown: "* one\n* Xfour\n* two\n* three\n",
  },
  "an item selected whole, over which another page pastes an item": {
    stored: FOUR,
    select: (view) => selectItem(view, "two"),
    change(alice) {
      selectItem(alice, "four");
      const copy = copySelection(alice);
      selectItem(alice, "two");
      withHTMLElementGlobal(() => pasteEvent(alice, copy));
    },
    markdown: "* one\n* Xfour\n* three\n* four\n",
  },
  "a picture selected whole, which another page moves behind another in its line": {
    stored: `see ${PICTURE}${SECOND_PICTURE}\n`,
    select: selectPicture,
    change(alice) {
      const { from, node, to } = alice.state.selection as NodeSelection;
      alice.dispatch(alice.state.tr.insert(to + 1, node).delete(from, to));
    },
    markdown: `see X${SECOND_PICTURE}${PICTURE}\n`,
  },
  "the text of an item selected, which ends as the next one does and which another page drags below that":
    {
      stored: SENTENCES,
      select: (view) => selectWords(view, "Ask one."),
      change: dragItem("Ask one.", "Ask two."),
      markdown: "* XAsk two.\n* Ask one.\n* Ask three.\n* end\n",
    },
  "text from one item into the next selected, the first of which another page drags away": {
    stored: SENTENCES,
    select: (view) =>
      selectRange(
        view,
        startOfWords(view.state.doc, "one."),
        startOfWords(view.state.doc, "Ask two.") + 3
      ),
    change: dragItem("Ask one.", "Ask three."),
    markdown: "* Ask Xtwo.\n* Ask three.\n* Ask one.\n* end\n",
  },
  "the picture of an item selected whole, which another page drags below an item with the same picture":
    {
      stored: SAME_PICTURE,
      select: selectPicture,
      change: dragItem("one ", "two "),
      markdown: `* two X${PICTURE}\n* one ${PICTURE}\n* three ${PICTURE}\n* end\n`,
    },
};

for (const [what, { stored, select, change, markdown }] of Object.entries(LOSSES)) {
  test(`a page with ${what}, takes the change, and its next letter replaces nothing`, async () => {
    await withTwoEditors(
      stored,
      ({ alice, aliceHandle, bob, bobHandle, sync }) => {
        select(bob);
        select(alice);
        change(alice);
        sync();
        typeText(bob, "X");
        sync();
        for (const handle of [aliceHandle, bobHandle]) expect(words(handle)).toBe(markdown);
      },
      SHARED_UNDO
    );
  });
}

test("a page with cells of a table selected, whose row another page moves, takes the change, and its next letter replaces nothing", async () => {
  await withTwoEditors(
    "| One | Two |\n| - | - |\n| a | b |\n| c | d |\n",
    ({ alice, bob, sync }) => {
      selectCells(bob, cellHolding(bob.state.doc, "a"), cellHolding(bob.state.doc, "b"));
      const $row = alice.state.doc.resolve(cellHolding(alice.state.doc, "a"));
      const end = alice.state.doc.resolve($row.after()).end();
      alice.dispatch(alice.state.tr.insert(end, $row.parent).delete($row.before(), $row.after()));
      sync();
      typeText(bob, "X");
      sync();
      for (const { state } of [alice, bob]) {
        expect(tableRows(state.doc).slice(1)).toEqual([
          ["table_cell:c", "table_cell:Xd"],
          ["table_cell:a", "table_cell:b"],
        ]);
      }
    },
    SHARED_UNDO
  );
});

const SERVER_LINES: Record<string, { stored: string; emptyText?: true; markdown: string }> = {
  "between two texts": { stored: `see ${PICTURE} there\n`, markdown: "see X there\n" },
  "behind an empty text": { stored: `see ${PICTURE}\n`, emptyText: true, markdown: "see X\n" },
  "between an empty text and another picture": {
    stored: `see ${PICTURE}${SECOND_PICTURE}\n`,
    emptyText: true,
    markdown: `see X${SECOND_PICTURE}\n`,
  },
  "between a text and the same picture": {
    stored: `see ${PICTURE}${PICTURE}\n`,
    markdown: `see X${PICTURE}\n`,
  },
};

function lineOf(server: Y.Doc): Y.XmlElement {
  const line = server.getXmlFragment("prosemirror").get(0);
  if (!(line instanceof Y.XmlElement)) throw new Error("the document holds no line");
  return line;
}

for (const [where, { stored, emptyText, markdown }] of Object.entries(SERVER_LINES)) {
  test(`a page with a picture selected whole, which the server takes from ${where}, types its next letter in its place`, async () => {
    await withTwoEditors(
      stored,
      ({ bob, bobHandle, server, sync }) => {
        selectPicture(bob);
        lineOf(server).delete(emptyText ? 2 : 1, 1);
        sync();
        typeText(bob, "X");
        sync();
        expect(words(bobHandle)).toBe(markdown);
        expect(lineOf(server).toString()).toContain("X");
      },
      {
        ...SHARED_UNDO,
        store: (server) => emptyText && lineOf(server).insert(1, [new Y.XmlText()]),
      }
    );
  });
}

interface Stay {
  stored: string;
  select: (view: EditorView) => void;
  change: (alice: EditorView) => void;
  text: string;
}

const STAYS: Record<string, Stay> = {
  "an item, while another page types beside it and in it": {
    stored: LIST,
    select: (view) => selectItem(view, "two"),
    change: (alice) => {
      typeAfter(alice, "one", " word");
      typeAfter(alice, "two", " word");
    },
    text: "first|one word|two word|three|last",
  },
  "a nested list, while another page presses Enter in the item around it": {
    stored: "- hello\n  - nested\n- next\n",
    select: (view) => {
      const $nested = view.state.doc.resolve(startOfWords(view.state.doc, "nested"));
      const list = $nested.before($nested.depth - 2);
      view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, list)));
    },
    change: (alice) => {
      placeCaret(alice, startOfWords(alice.state.doc, "hello") + 3);
      pressKey(alice, "Enter");
    },
    text: "hel|lo|nested|next",
  },
  "a picture behind words, while another page types elsewhere": {
    stored: `first\n\nsee ${PICTURE} there\n`,
    select: selectPicture,
    change: (alice) => typeAfter(alice, "first", " word"),
    text: "first word|see  there",
  },
  "a picture behind words, while another page types on those words": {
    stored: `first\n\nsee ${PICTURE}\n`,
    select: selectPicture,
    change: (alice) => typeAfter(alice, "see ", "word "),
    text: "first|see word ",
  },
  "a picture behind words that another page deletes": {
    stored: `first\n\nsee ${PICTURE} there\n`,
    select: selectPicture,
    change: (alice) => {
      const end = endOfText(alice.state.doc, "see ");
      alice.dispatch(alice.state.tr.delete(end - "see ".length, end));
    },
    text: "first| there",
  },
};

for (const [what, { stored, select, change, text }] of Object.entries(STAYS)) {
  test(`a page keeps its whole selection of ${what}`, async () => {
    await withTwoEditors(
      stored,
      ({ alice, bob, sync }) => {
        select(bob);
        const { node } = bob.state.selection as NodeSelection;
        change(alice);
        sync();
        const { doc, selection } = bob.state;
        expect(doc.textBetween(0, doc.content.size, "|").replace(/\|+/g, "|")).toBe(text);
        expect(selection).toBeInstanceOf(NodeSelection);
        expect((selection as NodeSelection).node.attrs).toEqual(node.attrs);
      },
      SHARED_UNDO
    );
  });
}
