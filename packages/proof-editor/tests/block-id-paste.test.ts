// The browser editor's rule for a block id a paste or a drop brings (dispatch://INFRA-7439 R1):
// a cut and the next paste or drop in the same editor is a move, which keeps a block's id where
// the paste's clipboard names that cut and no block holds the id at the paste; any other paste of
// HTML - a copy, another document's block, a later paste of the same cut - gives each block a new
// id; a paste of plain text keeps an id its Markdown writes unless a block of the document held it
// before the paste; and the next paste or drop of any kind spends the cut, an undo or a redo
// spending nothing. Every row runs the real editor (`withMarksEditor`) with the document service's
// block schema, and asserts the blocks a paste made before it reads an id.
import { describe, expect, test } from "bun:test";
import { GapCursor } from "@milkdown/kit/prose/gapcursor";
import { Fragment, type Node as ProseMirrorNode, Slice } from "@milkdown/kit/prose/model";
import { EditorState, NodeSelection, TextSelection } from "@milkdown/kit/prose/state";
import { CellSelection } from "@milkdown/kit/prose/tables";
import { EditorView } from "@milkdown/kit/prose/view";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import * as Y from "yjs";
import { createBlockIdsPlugin } from "../src/editor/schema/block-ids-plugin";
import { blocks, serverBlockSchema } from "./block-schema-fixture";
import { markedText } from "./mark-text";
import { type MarksEditor, typeText, withMarksEditor } from "./marks-editor";
import {
  type Clipboard,
  cellHolding,
  clipboardPasteEvent,
  cutSelection,
  drag,
  endOfText,
  pasteClipboard,
  pasteEvent,
  pasteHtml,
  pastePreferringText,
  placeCaret,
  pointerBelow,
  replayDrag,
  selectCells,
  serializedSelection,
  withHTMLElementGlobal,
  withHTMLElementGlobalUntil,
} from "./paste";

const BY = "alice";
const DOCUMENT = "Alpha.\n\nBeta gamma.\n\nDelta.\n\nEnd.\n";
const CALLOUT = ':::callout{#k kind="note" title="T"}\nMine.\n:::\n';
const DIRECTIVE = ':::callout{#k9 kind="note" title="T"}\nShifted.\n:::\n';
const ASK = "Intro\n\n:::ask{#a1}\nWhich one?\n\n- Option A\n- After\n:::\n";

function withEditor(markdown: string, run: (editor: MarksEditor) => void | Promise<void>) {
  return withMarksEditor(markdown, run, { blockSchema: serverBlockSchema });
}

/** Every block of `doc` at any depth that carries a block id, with its type, text and id. */
function everyBlock(doc: ProseMirrorNode): { id: string; text: string; type: string }[] {
  const found: { id: string; text: string; type: string }[] = [];
  doc.descendants((node) => {
    if (node.isBlock && typeof node.attrs.blockId === "string") {
      found.push({ id: node.attrs.blockId, text: node.textContent, type: node.type.name });
    }
    return true;
  });
  return found;
}

/** The top-level block of `doc` whose text is `text`: the one, or the `nth` of several. */
function blockOf(
  doc: ProseMirrorNode,
  text: string,
  nth = 0
): { node: ProseMirrorNode; pos: number } {
  const found: { node: ProseMirrorNode; pos: number }[] = [];
  doc.forEach((node, pos) => {
    if (node.textContent === text) found.push({ node, pos });
  });
  const block = found[nth];
  if (block === undefined)
    throw new Error(`no top-level block ${nth} reads ${JSON.stringify(text)}`);
  return block;
}

function idOf(doc: ProseMirrorNode, text: string, nth = 0): string {
  const id = blockOf(doc, text, nth).node.attrs.blockId;
  if (typeof id !== "string" || id === "")
    throw new Error(`the block ${JSON.stringify(text)} holds no id`);
  return id;
}

/** The text of every block of `doc`, at any depth, that holds `id`. */
function holdersOf(doc: ProseMirrorNode, id: string): string[] {
  return everyBlock(doc)
    .filter((block) => block.id === id)
    .map((block) => block.text);
}

function selectBlock(view: EditorView, text: string, nth = 0): void {
  const { pos } = blockOf(view.state.doc, text, nth);
  view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, pos)));
}

function caretAtEndOf(view: EditorView, text: string): void {
  placeCaret(view, endOfText(view.state.doc, text));
}

/** Where a reader's paste at the end of the document goes: the end of its last block's text, or
 *  a gap after its last block where that block holds no text of its own, as a typed block does,
 *  whose own text a paste would go into. */
function caretAtTheEnd(view: EditorView): void {
  const { doc } = view.state;
  view.dispatch(
    view.state.tr.setSelection(
      doc.lastChild?.isTextblock
        ? TextSelection.atEnd(doc)
        : new GapCursor(doc.resolve(doc.content.size))
    )
  );
}

/** The clipboard HTML a view serializes for a closed slice of `nodes`. */
function closedSlice(view: EditorView, nodes: ProseMirrorNode[]): Required<Clipboard> {
  const { dom, text } = view.serializeForClipboard(new Slice(Fragment.from(nodes), 0, 0));
  return { html: dom.innerHTML, text };
}

function paragraph(view: EditorView, text: string, blockId: string | null = null): ProseMirrorNode {
  const { schema } = view.state;
  return schema.nodes.paragraph.create({ blockId }, schema.text(text));
}

/** The prosemirror-view input state a paste and a composition read, which the editor's view keeps
 *  in a field its declarations leave out. */
function inputOf(view: EditorView): {
  composing: boolean;
  lastKeyCode: number | null;
  shiftKey: boolean;
} {
  const withInput = view as unknown as {
    input: { composing: boolean; lastKeyCode: number | null; shiftKey: boolean };
  };
  return withInput.input;
}

/** The paste DOM handlers of the editor, offered `event` as prosemirror-view's listener offers it
 *  before its own handler, which is all a paste during a composition reaches. */
function offerToTheDomHandlers(view: EditorView, event: ClipboardEvent): void {
  view.someProp("handleDOMEvents", (handlers) => {
    const paste = handlers.paste;
    return paste ? paste(view, event) || event.defaultPrevented : false;
  });
}

/** Waits `ms` on the real clock. The editor's own waits run on page timers this harness does not
 *  replace: the capture of a paste with no clipboard data reads its hidden element 50 ms later, as
 *  prosemirror-view's `capturePaste` does, and the wait for a composition reads `composing` again
 *  every 100 ms (`afterTheComposition`), so a row waits past them on the same clock. */
function onTheRealClock(ms: number): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, ms);
  return promise;
}

/** Ends the composition as `compositionend` ends it, through the view's own handler, and waits
 *  past the editor's wait for it. */
async function endTheComposition(view: EditorView): Promise<void> {
  view.dispatchEvent(new window.Event("compositionend"));
  inputOf(view).composing = false;
  await onTheRealClock(250);
}

/** A peer's update applied to the editor's `ydoc`, which the block-id plugin, reading a remote
 *  transaction, does not repair. */
function peerUpdate(ydoc: Y.Doc, change: (fragment: Y.XmlFragment) => void): void {
  const peer = new Y.Doc();
  Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
  change(peer.getXmlFragment("prosemirror"));
  Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer, Y.encodeStateVector(ydoc)));
}

function childElement(parent: Y.XmlFragment | Y.XmlElement, index: number): Y.XmlElement {
  const child = parent.get(index);
  if (!(child instanceof Y.XmlElement)) throw new Error(`child ${index} is not an element`);
  return child;
}

/** The id of the cell holding `text` and of that cell's paragraph. */
function cellIds(view: EditorView, text: string): { cell: string; paragraph: string } {
  const cell = view.state.doc.nodeAt(cellHolding(view.state.doc, text));
  const id = (node: ProseMirrorNode | null | undefined): string => {
    const value = node?.attrs.blockId;
    if (typeof value !== "string" || value === "")
      throw new Error(`a block of ${text} holds no id`);
    return value;
  };
  return { cell: id(cell), paragraph: id(cell?.firstChild) };
}

const BLOCKS: [string, string][] = [
  ["paragraph", "Alpha."],
  ["paragraph", "Beta gamma."],
  ["paragraph", "Delta."],
  ["paragraph", "End."],
];

describe("a paste of HTML", () => {
  test("a paste of two paragraphs copied from another document gives each a new id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const copy = closedSlice(view, [
        paragraph(view, "First other.", "other-1"),
        paragraph(view, "Second other.", "other-2"),
      ]);
      caretAtEndOf(view, "End.");
      pasteHtml(view, copy.html, copy.text);

      expect(blocks(view.state.doc)).toEqual([
        ...BLOCKS,
        ["paragraph", "First other."],
        ["paragraph", "Second other."],
      ]);
      const ids = [idOf(view.state.doc, "First other."), idOf(view.state.doc, "Second other.")];
      for (const id of ids) {
        expect(id).not.toBe("");
        expect(["other-1", "other-2"]).not.toContain(id);
      }
      expect(new Set(ids).size).toBe(2);
    });
  });

  test("a paste of a callout copied from another document gives it a new id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const { schema } = view.state;
      const copy = closedSlice(view, [
        schema.nodes.callout.create({ blockId: "other-k", kind: "note", title: "T" }, [
          paragraph(view, "Theirs."),
        ]),
      ]);
      caretAtEndOf(view, "End.");
      pasteHtml(view, copy.html, copy.text);

      expect(blocks(view.state.doc)).toEqual([...BLOCKS, ["callout", "Theirs."]]);
      const id = idOf(view.state.doc, "Theirs.");
      expect(id).not.toBe("other-k");
      expect(holdersOf(view.state.doc, "other-k")).toEqual([]);
    });
  });

  test("a cut and a paste of a block in one editor keep its id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      caretAtEndOf(view, "End.");
      pasteEvent(view, cut);

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "Delta."],
        ["paragraph", "End."],
        ["paragraph", "Beta gamma."],
      ]);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
    });
  });

  test("a second paste of the same cut beside the first gives a new id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      caretAtEndOf(view, "End.");
      pasteEvent(view, cut);
      caretAtTheEnd(view);
      pasteEvent(view, cut);

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "Delta."],
        ["paragraph", "End."],
        ["paragraph", "Beta gamma."],
        ["paragraph", "Beta gamma."],
      ]);
      expect(idOf(view.state.doc, "Beta gamma.", 0)).toBe(beta);
      expect(idOf(view.state.doc, "Beta gamma.", 1)).not.toBe(beta);
    });
  });

  test("a second paste of the same cut over the first gives a new id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      caretAtEndOf(view, "End.");
      pasteEvent(view, cut);
      caretAtEndOf(view, "Beta gamma.");
      typeText(view, "x");
      selectBlock(view, "Beta gamma.x");
      pasteEvent(view, cut);

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "Delta."],
        ["paragraph", "End."],
        ["paragraph", "Beta gamma."],
      ]);
      expect(idOf(view.state.doc, "Beta gamma.")).not.toBe(beta);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
    });
  });

  test("a block of another editor under a cut block's id gives it a new id", async () => {
    await withEditor(`${DOCUMENT}\n${CALLOUT}`, ({ view }) => {
      selectBlock(view, "Mine.");
      const cut = cutSelection(view);
      expect(holdersOf(view.state.doc, "k")).toEqual([]);

      const { schema } = view.state;
      const host = view.dom.ownerDocument.body.appendChild(
        view.dom.ownerDocument.createElement("div")
      );
      const other = new EditorView(host, {
        state: EditorState.create({
          schema,
          doc: schema.nodes.doc.create(null, [
            schema.nodes.callout.create({ blockId: "k", kind: "note", title: "T" }, [
              paragraph(view, "Mine.", "theirs-p"),
            ]),
          ]),
          plugins: [createBlockIdsPlugin()],
        }),
      });
      other.dispatch(other.state.tr.setSelection(NodeSelection.create(other.state.doc, 0)));
      const theirs = serializedSelection(other);
      other.destroy();

      caretAtEndOf(view, "End.");
      pasteEvent(view, theirs);
      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "Beta gamma."],
        ["paragraph", "Delta."],
        ["paragraph", "End."],
        ["callout", "Mine."],
      ]);
      expect(idOf(view.state.doc, "Mine.")).not.toBe("k");
      expect(holdersOf(view.state.doc, "k")).toEqual([]);

      caretAtTheEnd(view);
      pasteEvent(view, cut);
      expect(blocks(view.state.doc).slice(4)).toEqual([
        ["callout", "Mine."],
        ["callout", "Mine."],
      ]);
      expect(holdersOf(view.state.doc, "k")).toEqual([]);
    });
  });

  test("a cut, a paste of something else, then the cut gives a new id", async () => {
    await withEditor(`${DOCUMENT}\n${CALLOUT}`, ({ view }) => {
      const { pos } = blockOf(view.state.doc, "Mine.");
      const { id } = comment(view, "Mine", BY, "", { from: pos + 2, to: pos + 6 });
      selectBlock(view, "Mine.");
      const cut = cutSelection(view);
      caretAtEndOf(view, "End.");
      pasteClipboard(view, closedSlice(view, [paragraph(view, "Other.", "o")]));
      caretAtTheEnd(view);
      pasteEvent(view, cut);

      expect(blocks(view.state.doc).slice(3)).toEqual([
        ["paragraph", "End."],
        ["paragraph", "Other."],
        ["callout", "Mine."],
      ]);
      expect(idOf(view.state.doc, "Mine.")).not.toBe("k");
      expect(markedText(view.state.doc, id)).toBe("");
    });
  });

  test("a cut of one of two holders of an id keeps it once the other is gone", async () => {
    await withEditor(
      "Alpha.\n\nBeta *gamma*.\n\nBeta *gamma*.\n\nEnd.\n",
      ({ view, ydoc, press }) => {
        const shared = idOf(view.state.doc, "Beta gamma.", 0);
        peerUpdate(ydoc, (fragment) => childElement(fragment, 2).setAttribute("blockId", shared));
        expect(holdersOf(view.state.doc, shared)).toEqual(["Beta gamma.", "Beta gamma."]);
        selectBlock(view, "Beta gamma.", 0);
        const cut = cutSelection(view);
        selectBlock(view, "Beta gamma.", 0);
        press("Backspace");
        expect(holdersOf(view.state.doc, shared)).toEqual([]);
        caretAtEndOf(view, "End.");
        pasteEvent(view, cut);

        expect(blocks(view.state.doc)).toEqual([
          ["paragraph", "Alpha."],
          ["paragraph", "End."],
          ["paragraph", "Beta gamma."],
        ]);
        const pasted = blockOf(view.state.doc, "Beta gamma.").node;
        expect(pasted.lastChild?.marks.map((mark) => mark.type.name) ?? []).toEqual([]);
        expect(pasted.child(1).marks.map((mark) => mark.type.name)).toEqual(["emphasis"]);
        expect(pasted.attrs.blockId).toBe(shared);
      }
    );
  });

  test("a drop of the cut's HTML is the cut's move", async () => {
    await withEditor("Alpha.\n\nBeta *gamma*.\n\nEnd.\n", ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      const dataTransfer = new window.DataTransfer();
      dataTransfer.setData("text/html", cut.html);
      dataTransfer.setData("text/plain", cut.text);
      expect(view.dragging).toBeNull();
      const { clientY } = pointerBelow(view, blockOf(view.state.doc, "End.").pos);
      drag(
        view,
        "drop",
        dataTransfer,
        { inside: -1, pos: endOfText(view.state.doc, "End.") },
        clientY
      );

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "End."],
        ["paragraph", "Beta gamma."],
      ]);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);

      caretAtTheEnd(view);
      pasteEvent(view, cut);
      expect(blocks(view.state.doc).slice(2)).toEqual([
        ["paragraph", "Beta gamma."],
        ["paragraph", "Beta gamma."],
      ]);
      expect(idOf(view.state.doc, "Beta gamma.", 1)).not.toBe(beta);
    });
  });

  test("a drop the ask guard declines spends the cut", async () => {
    await withEditor(`${ASK}\n${CALLOUT}`, ({ view, ydoc }) => {
      peerUpdate(ydoc, (fragment) => {
        const ask = childElement(fragment, 1);
        ask.insert(ask.length, [childElement(ask, 1).clone()]);
      });
      expect(blocks(view.state.doc).map(([type]) => type)).toEqual(["paragraph", "ask", "callout"]);
      selectBlock(view, "Mine.");
      const cut = cutSelection(view);

      // A drag that moves words from the question into the first option list: ProseMirror's own
      // drop deletes them across the ask's blocks, which throws in an ask its content rule refuses,
      // so `brokenAskInputGuards`' `handleDrop` tries it on the state and declines the drop.
      const question = endOfText(view.state.doc, "Which one?");
      // The question's close, then the first list's, its item's and its paragraph's opens.
      const option = question + 4 + "Option A".length;
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(view.state.doc, question - 3, option - 2))
      );
      const slice = view.state.selection.content();
      view.dragging = { slice, move: true };
      const intro = endOfText(view.state.doc, "Intro");
      view.posAtCoords = () => ({ inside: -1, pos: intro });
      const event = new window.DragEvent("drop", { cancelable: true });
      Object.defineProperty(event, "dataTransfer", { value: new window.DataTransfer() });
      const before = view.state.doc;
      try {
        const taken = view.someProp("handleDOMEvents", (handlers) => {
          const drop = handlers.drop;
          return drop ? drop(view, event) || event.defaultPrevented : false;
        });
        if (!taken) {
          expect(
            view.someProp("handleDrop", (handleDrop) => handleDrop(view, event, slice, true))
          ).toBe(true);
        }
      } finally {
        view.dragging = null;
      }
      expect(view.state.doc.eq(before)).toBe(true);

      caretAtTheEnd(view);
      pasteEvent(view, cut);
      expect(blocks(view.state.doc).map(([type]) => type)).toEqual(["paragraph", "ask", "callout"]);
      expect(idOf(view.state.doc, "Mine.")).not.toBe("k");
    });
  });
});

describe("a paste of a table's cells", () => {
  test("a cut of a whole table, pasted back after the emptied table is deleted, gives its table, rows and cells new ids", async () => {
    await withEditor("Alpha.\n\n| H1 | H2 |\n| --- | --- |\n| B1 | B2 |\n\nEnd.\n", ({ view }) => {
      const before = everyBlock(view.state.doc);
      const idsOf = (type: string) =>
        before.filter((block) => block.type === type).map((block) => block.id);
      const paragraphIds = new Map(
        before.filter((block) => block.type === "paragraph").map((block) => [block.text, block.id])
      );
      const { doc } = view.state;
      selectCells(view, cellHolding(doc, "H1"), cellHolding(doc, "B2"));
      const cut = cutSelection(view);
      const table = blockOf(view.state.doc, "").pos;
      view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, table)));
      view.dispatch(view.state.tr.deleteSelection());
      caretAtEndOf(view, "End.");
      withHTMLElementGlobal(() => pasteEvent(view, cut));

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "End."],
        ["table", "H1H2B1B2"],
      ]);
      const after = everyBlock(view.state.doc);
      for (const type of ["table", "table_header_row", "table_row", "table_header", "table_cell"]) {
        for (const block of after.filter((found) => found.type === type)) {
          expect(idsOf(type), `the pasted ${type} ${block.text}`).not.toContain(block.id);
        }
      }
      for (const text of ["H1", "H2", "B1", "B2"]) {
        const pasted = after.find((block) => block.type === "paragraph" && block.text === text);
        expect(pasted?.id, `the paragraph ${text}`).toBe(paragraphIds.get(text));
      }
    });
  });

  test("a cut of a row's cells, pasted into another row, keeps the paragraphs' ids", async () => {
    await withEditor(
      "| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |\n| C1 | C2 |\n",
      ({ view }) => {
        const cut1 = cellIds(view, "A1");
        const cut2 = cellIds(view, "A2");
        const { doc } = view.state;
        selectCells(view, cellHolding(doc, "A1"), cellHolding(doc, "A2"));
        const cut = cutSelection(view);
        selectCells(view, cellHolding(view.state.doc, "B1"), cellHolding(view.state.doc, "B2"));
        withHTMLElementGlobal(() => pasteEvent(view, cut));

        expect(blocks(view.state.doc)).toEqual([["table", "H1H2A1A2C1C2"]]);
        const pasted1 = cellIds(view, "A1");
        const pasted2 = cellIds(view, "A2");
        expect(pasted1.paragraph).toBe(cut1.paragraph);
        expect(pasted2.paragraph).toBe(cut2.paragraph);
        expect(pasted1.cell).not.toBe(cut1.cell);
        expect(pasted2.cell).not.toBe(cut2.cell);

        selectCells(view, cellHolding(view.state.doc, "C1"), cellHolding(view.state.doc, "C2"));
        withHTMLElementGlobal(() => pasteEvent(view, cut));
        const rows = view.state.doc.firstChild;
        const third = rows?.child(3);
        expect(third?.textContent).toBe("A1A2");
        expect(third?.child(0).firstChild?.attrs.blockId).not.toBe(cut1.paragraph);
        expect(third?.child(1).firstChild?.attrs.blockId).not.toBe(cut2.paragraph);
      }
    );
  });

  test("a cut of three body rows keeps each paragraph's id", async () => {
    const rows = [1, 2, 3, 4, 5, 6].map((row) => `| r${row}a | r${row}b |`).join("\n");
    await withEditor(`| H1 | H2 |\n| --- | --- |\n${rows}\n`, ({ view }) => {
      const cut = ["r1a", "r1b", "r2a", "r2b", "r3a", "r3b"].map(
        (text) => cellIds(view, text).paragraph
      );
      const { doc } = view.state;
      selectCells(view, cellHolding(doc, "r1a"), cellHolding(doc, "r3b"));
      const clipboard = cutSelection(view);
      selectCells(view, cellHolding(view.state.doc, "r4a"), cellHolding(view.state.doc, "r6b"));
      withHTMLElementGlobal(() => pasteEvent(view, clipboard));

      const table = view.state.doc.firstChild;
      expect(table?.textContent).toBe("H1H2r1ar1br2ar2br3ar3b");
      const pasted = [4, 5, 6].flatMap((row) =>
        [0, 1].map((column) => table?.child(row).child(column).firstChild?.attrs.blockId)
      );
      expect(pasted).toEqual(cut);
    });
  });

  test("a cut of a header row and a body row keeps each paragraph's id", async () => {
    await withEditor(
      "| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |\n| C1 | C2 |\n",
      ({ view }) => {
        const cut = ["H1", "H2", "A1", "A2"].map((text) => cellIds(view, text).paragraph);
        expect(new Set(cut).size).toBe(4);
        const { doc } = view.state;
        selectCells(view, cellHolding(doc, "H1"), cellHolding(doc, "A2"));
        const clipboard = cutSelection(view);
        selectCells(view, cellHolding(view.state.doc, "B1"), cellHolding(view.state.doc, "C2"));
        withHTMLElementGlobal(() => pasteEvent(view, clipboard));

        const table = view.state.doc.firstChild;
        expect(table?.textContent).toBe("H1H2A1A2");
        const pasted = [2, 3].flatMap((row) =>
          [0, 1].map((column) => table?.child(row).child(column).firstChild?.attrs.blockId)
        );
        expect(pasted).toEqual(cut);
      }
    );
  });

  test("a cut row pasted after another paste takes new ids", async () => {
    await withEditor(
      "Alpha.\n\n| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |\n\nEnd.\n",
      ({ view }) => {
        const cut = ["A1", "A2"].map((text) => cellIds(view, text).paragraph);
        const { doc } = view.state;
        selectCells(view, cellHolding(doc, "A1"), cellHolding(doc, "A2"));
        const clipboard = cutSelection(view);
        caretAtEndOf(view, "End.");
        const other = closedSlice(view, [paragraph(view, "Other.", "o")]);
        pasteHtml(view, other.html, other.text);
        expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Other."]);
        selectCells(view, cellHolding(view.state.doc, "B1"), cellHolding(view.state.doc, "B2"));
        withHTMLElementGlobal(() => pasteEvent(view, clipboard));

        const pasted = ["A1", "A2"].map((text) => cellIds(view, text).paragraph);
        expect(pasted[0]).not.toBe(cut[0]);
        expect(pasted[1]).not.toBe(cut[1]);
      }
    );
  });

  test("a cut whole table pasted into another table's cells keeps its cells' and its paragraphs' ids", async () => {
    await withEditor(
      "| P1 | P2 |\n| --- | --- |\n| Q1 | Q2 |\n\n| W1 | W2 |\n| --- | --- |\n| X1 | X2 |\n",
      ({ view }) => {
        const cut = ["P1", "P2", "Q1", "Q2"].map((text) => cellIds(view, text));
        view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, 0)));
        const clipboard = cutSelection(view);
        const { doc } = view.state;
        selectCells(view, cellHolding(doc, "W1"), cellHolding(doc, "X2"));
        withHTMLElementGlobal(() => pasteEvent(view, clipboard));

        expect(blocks(view.state.doc)).toEqual([["table", "P1P2Q1Q2"]]);
        const pasted = ["P1", "P2", "Q1", "Q2"].map((text) => cellIds(view, text));
        expect(pasted.map((ids) => ids.cell)).toEqual(cut.map((ids) => ids.cell));
        expect(pasted.map((ids) => ids.paragraph)).toEqual(cut.map((ids) => ids.paragraph));
      }
    );
  });

  test("a cut cell pasted over two cells keeps its paragraph's id in the first alone", async () => {
    await withEditor("| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |\n", ({ view }) => {
      expect(view.state.doc.firstChild?.childCount).toBe(3);
      const cut = cellIds(view, "A1").paragraph;
      const a1 = cellHolding(view.state.doc, "A1");
      selectCells(view, a1, a1);
      const clipboard = cutSelection(view);
      selectCells(view, cellHolding(view.state.doc, "B1"), cellHolding(view.state.doc, "B2"));
      const selection = view.state.selection;
      expect(selection instanceof CellSelection).toBe(true);
      const selected: string[] = [];
      (selection as CellSelection).forEachCell((cell) => {
        selected.push(cell.textContent);
      });
      expect(selected).toEqual(["B1", "B2"]);
      withHTMLElementGlobal(() => pasteEvent(view, clipboard));

      const row = view.state.doc.firstChild?.child(2);
      expect(row?.textContent).toBe("A1A1");
      expect(row?.child(0).firstChild?.attrs.blockId).toBe(cut);
      expect(row?.child(1).firstChild?.attrs.blockId).not.toBe(cut);
    });
  });

  test("a cut paragraph pasted onto two selected cells keeps its id in the first alone", async () => {
    await withEditor("Delta.\n\n| x | y |\n| --- | --- |\n", ({ view }) => {
      const delta = idOf(view.state.doc, "Delta.");
      selectBlock(view, "Delta.");
      const clipboard = cutSelection(view);
      selectCells(view, cellHolding(view.state.doc, "x"), cellHolding(view.state.doc, "y"));
      withHTMLElementGlobal(() => pasteEvent(view, clipboard));

      const row = view.state.doc.firstChild?.firstChild;
      expect(row?.textContent).toBe("Delta.Delta.");
      expect(row?.child(0).firstChild?.attrs.blockId).toBe(delta);
      expect(row?.child(1).firstChild?.attrs.blockId).not.toBe(delta);
    });
  });

  test("a cut of a table's cells keeps the id on the paragraph alone", async () => {
    await withEditor("| H1 | H2 |\n| --- | --- |\n| B1 | B2 |\n\nEnd.\n", ({ view, ydoc }) => {
      const tableId = view.state.doc.firstChild?.attrs.blockId as string;
      peerUpdate(ydoc, (fragment) => {
        const cell = childElement(childElement(childElement(fragment, 0), 0), 0);
        childElement(cell, 0).setAttribute("blockId", tableId);
      });
      expect(holdersOf(view.state.doc, tableId)).toEqual(["H1H2B1B2", "H1"]);
      const before = everyBlock(view.state.doc);
      const { doc } = view.state;
      selectCells(view, cellHolding(doc, "H1"), cellHolding(doc, "B2"));
      const clipboard = cutSelection(view);
      view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, 0)));
      view.dispatch(view.state.tr.deleteSelection());
      caretAtEndOf(view, "End.");
      withHTMLElementGlobal(() => pasteEvent(view, clipboard));

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "End."],
        ["table", "H1H2B1B2"],
      ]);
      expect(cellIds(view, "H1").paragraph).toBe(tableId);
      const structure = everyBlock(view.state.doc).filter((block) => block.type !== "paragraph");
      const old = new Set(before.map((block) => block.id));
      for (const block of structure) expect(old.has(block.id), block.type).toBe(false);
    });
  });
});

describe("a paste of plain text", () => {
  test("a plain-text paste keeps the ids its markdown writes", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      caretAtEndOf(view, "End.");
      pasteClipboard(view, { text: ':::callout{#c9 kind="note" title="T"}\nX.\n:::\n' });

      expect(blocks(view.state.doc)).toEqual([...BLOCKS, ["callout", "X."]]);
      expect(idOf(view.state.doc, "X.")).toBe("c9");
    });
  });

  test("the editor's copy writes its plain text with each typed block's id and no record mark", async () => {
    let copied = "";
    await withEditor(`${CALLOUT}\nAlpha beta.\n`, ({ view }) => {
      const alpha = blockOf(view.state.doc, "Alpha beta.").pos;
      comment(view, "beta", BY, "", { from: alpha + 7, to: alpha + 11 });
      const mine = blockOf(view.state.doc, "Mine.").pos;
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(view.state.doc, mine + 2, alpha + 12))
      );
      copied = serializedSelection(view).text;
    });
    expect(copied).toContain("{#k");
    expect(copied).toContain("Mine.");
    expect(copied).toContain("Alpha beta.");
    expect(copied).not.toContain("data-proof");

    await withEditor("Other.\n", ({ view }) => {
      caretAtEndOf(view, "Other.");
      pasteClipboard(view, { text: copied });
      expect(holdersOf(view.state.doc, "k")).toEqual(["Mine."]);
      const marks: string[] = [];
      view.state.doc.descendants((node) => {
        for (const mark of node.marks) marks.push(mark.type.name);
        return true;
      });
      expect(marks.filter((name) => name === "proofComment")).toEqual([]);
    });
  });

  test("a cut and a plain-text paste of a typed block keep its id", async () => {
    await withEditor(`${DOCUMENT}\n${CALLOUT}`, ({ view }) => {
      selectBlock(view, "Mine.");
      const { text } = cutSelection(view);
      caretAtTheEnd(view);
      pasteEvent(view, { text });

      expect(blocks(view.state.doc)).toEqual([...BLOCKS, ["callout", "Mine."]]);
      expect(idOf(view.state.doc, "Mine.")).toBe("k");
    });
  });

  test("a plain-text paste of an id over its only holder gives a new id", async () => {
    await withEditor(`${DOCUMENT}\n${CALLOUT}`, ({ view }) => {
      selectBlock(view, "Mine.");
      pasteClipboard(view, { text: ':::callout{#k kind="note" title="T"}\nNew.\n:::\n' });

      expect(blocks(view.state.doc)).toEqual([...BLOCKS, ["callout", "New."]]);
      expect(idOf(view.state.doc, "New.")).not.toBe("k");
      expect(holdersOf(view.state.doc, "k")).toEqual([]);
    });
  });

  test("a plain-text paste of a copy of a typed block gives it a new id", async () => {
    await withEditor(`${DOCUMENT}\n${CALLOUT}`, ({ view }) => {
      selectBlock(view, "Mine.");
      const { text } = serializedSelection(view);
      caretAtTheEnd(view);
      pasteClipboard(view, { text });

      expect(blocks(view.state.doc)).toEqual([
        ...BLOCKS,
        ["callout", "Mine."],
        ["callout", "Mine."],
      ]);
      expect(idOf(view.state.doc, "Mine.", 0)).toBe("k");
      expect(idOf(view.state.doc, "Mine.", 1)).not.toBe("k");
    });
  });

  test("a Shift paste of both formats parses the Markdown", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      caretAtEndOf(view, "End.");
      inputOf(view).shiftKey = true;
      inputOf(view).lastKeyCode = 86;
      pastePreferringText(view, { html: "<p>HTML words</p>", text: DIRECTIVE });

      expect(blocks(view.state.doc)).toEqual([...BLOCKS, ["callout", "Shifted."]]);
      expect(idOf(view.state.doc, "Shifted.")).toBe("k9");
    });
  });

  test("a Shift paste onto table cells reads the text", async () => {
    await withEditor("| A | B |\n| --- | --- |\n| c | d |\n", ({ view }) => {
      const { doc } = view.state;
      selectCells(view, cellHolding(doc, "A"), cellHolding(doc, "B"));
      inputOf(view).shiftKey = true;
      inputOf(view).lastKeyCode = 86;
      withHTMLElementGlobal(() =>
        pastePreferringText(view, {
          html: "<table><tr><td>H1</td><td>H2</td></tr></table>",
          text: "T1\tT2",
        })
      );

      const header = view.state.doc.firstChild?.firstChild;
      expect(header?.textContent).toBe("T1T2");
    });
  });
});

describe("a paste the editor puts off", () => {
  test("a paste during a composition is pasted after it ends, with a new id and no copied mark", async () => {
    await withEditor(DOCUMENT, async ({ view }) => {
      const beta = blockOf(view.state.doc, "Beta gamma.").pos;
      const { id } = comment(view, "Beta gamma.", BY, "", { from: beta + 1, to: beta + 12 });
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(view.state.doc, beta + 6, beta + 11))
      );
      const gamma = serializedSelection(view);
      const other = closedSlice(view, [paragraph(view, "Other words.", "other")]);
      caretAtEndOf(view, "End.");
      const before = view.state.doc;
      inputOf(view).composing = true;
      const event = clipboardPasteEvent({ html: other.html + gamma.html, text: "Other words." });
      offerToTheDomHandlers(view, event);
      expect(event.defaultPrevented).toBe(true);
      expect(view.state.doc.eq(before)).toBe(true);
      await endTheComposition(view);

      expect(blockOf(view.state.doc, "Other words.").node.attrs.blockId).not.toBe("other");
      expect(markedText(view.state.doc, id)).toBe("Beta gamma.");
    });
  });

  test("a paste into a code block during a composition is pasted as text after it ends, with no copied mark", async () => {
    await withEditor("Beta gamma.\n\n```\nx\n```\n", async ({ view }) => {
      const { id } = comment(view, "Beta gamma.", BY, "", { from: 1, to: 12 });
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 6, 11)));
      const gamma = serializedSelection(view);
      placeCaret(view, endOfText(view.state.doc, "x"));
      inputOf(view).composing = true;
      offerToTheDomHandlers(view, clipboardPasteEvent({ html: gamma.html, text: "gamma" }));
      await endTheComposition(view);

      const code = blockOf(view.state.doc, "xgamma").node;
      expect(code.type.name).toBe("code_block");
      let marked = false;
      code.descendants((node) => {
        marked ||= node.marks.some((mark) => mark.attrs.id === id);
        return true;
      });
      expect(marked).toBe(false);
      expect(markedText(view.state.doc, id)).toBe("Beta gamma.");
    });
  });

  test("two paragraphs pasted into a code block during a composition are pasted as its text", async () => {
    await withEditor("Alpha.\n\nBeta gamma.\n\n```\nx\n```\n", async ({ view }) => {
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1, 13)));
      const copy = serializedSelection(view);
      placeCaret(view, endOfText(view.state.doc, "x"));
      inputOf(view).composing = true;
      offerToTheDomHandlers(view, clipboardPasteEvent({ html: copy.html, text: copy.text }));
      await endTheComposition(view);

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "Beta gamma."],
        ["code_block", "xAlpha.\n\nBeta\n"],
      ]);
    });
  });

  test("a grid paste during a composition writes the same cells as one outside it", async () => {
    await withEditor("| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |\n", async ({ view }) => {
      const cut = ["A1", "A2"].map((text) => cellIds(view, text).paragraph);
      await withHTMLElementGlobalUntil(async () => {
        const { doc } = view.state;
        selectCells(view, cellHolding(doc, "A1"), cellHolding(doc, "A2"));
        const clipboard = cutSelection(view);
        selectCells(view, cellHolding(view.state.doc, "B1"), cellHolding(view.state.doc, "B2"));
        inputOf(view).composing = true;
        offerToTheDomHandlers(view, clipboardPasteEvent(clipboard));
        await endTheComposition(view);
      });

      const row = view.state.doc.firstChild?.child(2);
      expect(row?.textContent).toBe("A1A2");
      expect([0, 1].map((column) => row?.child(column).firstChild?.attrs.blockId)).toEqual(cut);
    });
  });

  test("composed typing is left to the composition", async () => {
    await withEditor(DOCUMENT, async ({ view }) => {
      const beta = blockOf(view.state.doc, "Beta gamma.").pos;
      const { id } = comment(view, "Beta gamma.", BY, "", { from: beta + 1, to: beta + 12 });
      const ids = everyBlock(view.state.doc).map((block) => block.id);
      inputOf(view).composing = true;
      view.dispatch(view.state.tr.insertText("x", beta + 5).setMeta("composition", 1));
      await endTheComposition(view);

      expect(everyBlock(view.state.doc).map((block) => block.id)).toEqual(ids);
      expect(markedText(view.state.doc, id)).toBe("Betax gamma.");
    });
  });

  test("a Shift paste during a composition keeps the preference after Shift is released", async () => {
    await withEditor(DOCUMENT, async ({ view }) => {
      caretAtEndOf(view, "End.");
      inputOf(view).composing = true;
      inputOf(view).shiftKey = true;
      inputOf(view).lastKeyCode = 86;
      offerToTheDomHandlers(
        view,
        clipboardPasteEvent({ html: "<p>HTML words</p>", text: DIRECTIVE })
      );
      inputOf(view).shiftKey = false;
      await endTheComposition(view);

      expect(blocks(view.state.doc)).toEqual([...BLOCKS, ["callout", "Shifted."]]);
      expect(idOf(view.state.doc, "Shifted.")).toBe("k9");
    });
  });

  test("a paste without Shift during a composition keeps its HTML after Shift is pressed", async () => {
    await withEditor(DOCUMENT, async ({ view }) => {
      const beta = blockOf(view.state.doc, "Beta gamma.").pos;
      const { id } = comment(view, "Beta gamma.", BY, "", { from: beta + 1, to: beta + 12 });
      selectBlock(view, "Beta gamma.");
      const clipboard = cutSelection(view);
      caretAtEndOf(view, "End.");
      inputOf(view).composing = true;
      inputOf(view).shiftKey = false;
      offerToTheDomHandlers(view, clipboardPasteEvent(clipboard));
      inputOf(view).shiftKey = true;
      inputOf(view).lastKeyCode = 86;
      await endTheComposition(view);

      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(markedText(view.state.doc, id)).toBe("Beta gamma.");
    });
  });

  test("a paste with no clipboard data is captured and keeps the cut's id", async () => {
    await withEditor("Alpha.\n\nBeta *gamma*.\n\nEnd.\n", async ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const clipboard = cutSelection(view);
      caretAtEndOf(view, "End.");
      view.dispatchEvent(new window.Event("paste"));
      const hidden = view.dom.parentNode?.lastElementChild as HTMLElement | null | undefined;
      expect(hidden?.tagName).toBe("DIV");
      if (hidden) hidden.innerHTML = clipboard.html;
      await onTheRealClock(60);

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "End."],
        ["paragraph", "Beta gamma."],
      ]);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
      caretAtTheEnd(view);
      pasteEvent(view, clipboard);
      expect(idOf(view.state.doc, "Beta gamma.", 1)).not.toBe(beta);
    });
  });

  test("a paste or drop no person makes spends the cut", async () => {
    await withEditor("Alpha.\n\nBeta *gamma*.\n\nEnd.\n", async ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const clipboard = cutSelection(view);
      caretAtEndOf(view, "End.");
      view.dispatchEvent(new window.Event("paste"));
      const hidden = view.dom.parentNode?.lastElementChild as HTMLElement | null | undefined;
      view.pasteHTML(clipboard.html, new window.ClipboardEvent("paste"));
      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(idOf(view.state.doc, "Beta gamma.")).not.toBe(beta);
      if (hidden) hidden.innerHTML = closedSlice(view, [paragraph(view, "Other.")]).html;
      await onTheRealClock(60);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
    });
    await withEditor("Alpha.\n\nBeta *gamma*.\n\nEnd.\n", ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const clipboard = cutSelection(view);
      caretAtEndOf(view, "End.");
      view.dispatchEvent(new window.Event("drop"));
      view.pasteHTML(clipboard.html, new window.ClipboardEvent("paste"));
      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(idOf(view.state.doc, "Beta gamma.")).not.toBe(beta);
    });
  });

  test("a captured Shift paste parses the Markdown", async () => {
    await withEditor(DOCUMENT, async ({ view }) => {
      caretAtEndOf(view, "End.");
      inputOf(view).shiftKey = true;
      view.dispatchEvent(new window.Event("paste"));
      const hidden = view.dom.parentNode?.lastElementChild as
        | HTMLTextAreaElement
        | null
        | undefined;
      expect(hidden?.tagName).toBe("TEXTAREA");
      if (hidden) hidden.value = DIRECTIVE;
      await onTheRealClock(60);

      expect(blocks(view.state.doc)).toEqual([...BLOCKS, ["callout", "Shifted."]]);
      expect(idOf(view.state.doc, "Shifted.")).toBe("k9");
      expect(view.state.doc.textContent).not.toContain("{#k9");
    });
  });
});

describe("a cut's paste and the edits between", () => {
  test("a cut, an undo and a redo, then the paste keep the id", async () => {
    await withEditor(`${DOCUMENT}\n${CALLOUT}`, ({ view, press }) => {
      const { pos } = blockOf(view.state.doc, "Mine.");
      const { id } = comment(view, "Mine", BY, "", { from: pos + 2, to: pos + 6 });
      selectBlock(view, "Mine.");
      const clipboard = cutSelection(view);
      press("Mod-z");
      expect(holdersOf(view.state.doc, "k")).toEqual(["Mine."]);
      press("Mod-Shift-z");
      expect(holdersOf(view.state.doc, "k")).toEqual([]);
      caretAtTheEnd(view);
      pasteEvent(view, clipboard);

      expect(blocks(view.state.doc)).toEqual([...BLOCKS, ["callout", "Mine."]]);
      expect(idOf(view.state.doc, "Mine.")).toBe("k");
      expect(markedText(view.state.doc, id)).toBe("Mine");
    });
  });

  test("a cut pasted over the blocks an undo restored takes new ids, since the restored blocks hold them", async () => {
    await withEditor(`${DOCUMENT}\n${CALLOUT}`, ({ view, press }) => {
      selectBlock(view, "Mine.");
      const clipboard = cutSelection(view);
      press("Mod-z");
      expect(holdersOf(view.state.doc, "k")).toEqual(["Mine."]);
      selectBlock(view, "Mine.");
      pasteEvent(view, clipboard);

      expect(blocks(view.state.doc)).toEqual([...BLOCKS, ["callout", "Mine."]]);
      expect(holdersOf(view.state.doc, "k")).toEqual([]);
    });
    await withEditor(
      "| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |\n",
      ({ view, press }) => {
        const before = ["A1", "A2"].map((text) => cellIds(view, text).paragraph);
        selectCells(view, cellHolding(view.state.doc, "A1"), cellHolding(view.state.doc, "A2"));
        const cut = cutSelection(view);
        press("Mod-z");
        selectCells(view, cellHolding(view.state.doc, "A1"), cellHolding(view.state.doc, "A2"));
        withHTMLElementGlobal(() => pasteEvent(view, cut));

        expect(view.state.doc.firstChild?.textContent).toBe("H1H2A1A2B1B2");
        const after = ["A1", "A2"].map((text) => cellIds(view, text).paragraph);
        for (const [index, id] of after.entries()) {
          expect(id).not.toBe(before[index]);
        }
      }
    );
  });

  test("a drag that moves a block keeps its id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      replayDrag(view, true, () => ({ after: blockOf(view.state.doc, "End.").pos }));

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "Delta."],
        ["paragraph", "End."],
        ["paragraph", "Beta gamma."],
      ]);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
    });
  });

  test("a drag that copies a block a peer deleted gives the copy a new id", async () => {
    await withEditor(DOCUMENT, ({ view, ydoc }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      replayDrag(
        view,
        false,
        () => ({ after: blockOf(view.state.doc, "End.").pos }),
        () => peerUpdate(ydoc, (fragment) => fragment.delete(1, 1))
      );

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "Delta."],
        ["paragraph", "End."],
        ["paragraph", "Beta gamma."],
      ]);
      expect(idOf(view.state.doc, "Beta gamma.")).not.toBe(beta);
    });
  });
});
