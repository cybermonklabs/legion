// The browser editor's rule for a block id a paste or a drop brings:
// a cut and the next paste or drop in the same editor is a move, which keeps a block's id where
// the paste's clipboard names that cut and no block holds the id at the paste; any other paste of
// HTML - a copy, another document's block, a later paste of the same cut - gives each block a new
// id; a paste of plain text keeps an id its Markdown writes unless a block of the document held it
// before the paste; and the next paste or drop of any kind spends the cut, an undo or a redo
// spending nothing. Every row runs the real editor (`withMarksEditor`) with the document service's
// block schema, and asserts the blocks a paste made before it reads an id.
import { describe, expect, test } from "bun:test";
import { settled, until } from "@legion/test-fixtures/wait";
import { GapCursor } from "@milkdown/kit/prose/gapcursor";
import { Fragment, type Node as ProseMirrorNode, Slice } from "@milkdown/kit/prose/model";
import { AllSelection, EditorState, NodeSelection, TextSelection } from "@milkdown/kit/prose/state";
import { CellSelection } from "@milkdown/kit/prose/tables";
import { EditorView } from "@milkdown/kit/prose/view";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import * as Y from "yjs";
import { createBlockIdsPlugin } from "../src/editor/schema/block-ids-plugin";
import { afterTheComposition } from "../src/progressive-build";
import { blocks, serverBlockSchema } from "./block-schema-fixture";
import { markedText } from "./mark-text";
import { type MarksEditor, typeText, withMarksEditor } from "./marks-editor";
import {
  type Clipboard,
  cellHolding,
  clipboardPasteEvent,
  copySelection,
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
const TASK = ":::plan_task{#t1}\nBuild it.\n:::\n";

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

function inlineHtml(doc: ProseMirrorNode): unknown[][] {
  const found: unknown[][] = [];
  doc.descendants((node) => {
    if (node.type.name === "html") found.push([node.attrs.value, node.attrs.blockId]);
  });
  return found;
}

function drawnHolders(view: EditorView, id: string): string[] {
  const drawn = view.dom.querySelectorAll(`[data-block-id="${id}"]`);
  return Array.from(drawn, (element) => element.localName);
}

function selectBlock(view: EditorView, text: string, nth = 0): void {
  const { pos } = blockOf(view.state.doc, text, nth);
  view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, pos)));
}

function caretAtEndOf(view: EditorView, text: string): void {
  placeCaret(view, endOfText(view.state.doc, text));
}

/** Selects `from` to `to` as a reader's drag over the text selects it. */
function selectRange(view: EditorView, from: number, to: number): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
}

/** Where `words` start inside the first text node of `doc` that holds them. */
function startOfWords(doc: ProseMirrorNode, words: string): number {
  let from: number | undefined;
  doc.descendants((node, pos) => {
    if (from !== undefined) return false;
    const at = node.isText ? (node.text ?? "").indexOf(words) : -1;
    if (at >= 0) from = pos + at;
    return true;
  });
  if (from === undefined) throw new Error(`no text holds ${JSON.stringify(words)}`);
  return from;
}

/** Selects `words` inside the first text node of the document that holds them. */
function selectWords(view: EditorView, words: string): void {
  const from = startOfWords(view.state.doc, words);
  selectRange(view, from, from + words.length);
}

/** The id of the one block of `doc`, at any depth, of type `type` whose text is `text`. */
function idOfType(doc: ProseMirrorNode, type: string, text: string): string {
  const found = everyBlock(doc).filter((block) => block.type === type && block.text === text);
  if (found.length !== 1)
    throw new Error(`${found.length} blocks of type ${type} read ${JSON.stringify(text)}`);
  return found[0].id;
}

/**
 * A reader's drag of the block reading `text` by its handle, dropped below the block reading
 * `below`, as the outliner's own listeners take it: the handle serves the caret's block, its
 * `dragstart` writes the drag, the drop reaches the editor's capture-phase listener on its way
 * to the block under the pointer, and the handle's `dragend` comes after the drop, as a browser
 * sends it. happy-dom lays nothing out and implements no `setDragImage`, so the hit test answers
 * the block under the pointer (`pointerBelow` lays out the rest) and the drag image is set to
 * nothing.
 */
function dragByHandle(view: EditorView, text: string, below: string): void {
  caretAtEndOf(view, text);
  view.focus();
  const handle = view.dom.ownerDocument.querySelector<HTMLButtonElement>(
    '.proof-outline-controls button[aria-label="Move block"]'
  );
  if (handle === null) throw new Error("the editor shows no handle that moves a block");
  const dataTransfer = new window.DataTransfer();
  dataTransfer.setDragImage = () => {};
  const start = new window.DragEvent("dragstart", { bubbles: true, cancelable: true });
  Object.defineProperty(start, "dataTransfer", { value: dataTransfer });
  const { pos } = blockOf(view.state.doc, below);
  const { clientX, clientY } = pointerBelow(view, pos);
  const target = view.nodeDOM(pos);
  if (!(target instanceof window.HTMLElement)) throw new Error(`no element draws ${below}`);
  view.root.elementFromPoint = () => target;
  const drop = new window.DragEvent("drop", { bubbles: true, cancelable: true });
  Object.defineProperties(drop, {
    clientX: { value: clientX },
    clientY: { value: clientY },
    dataTransfer: { value: dataTransfer },
  });
  withHTMLElementGlobal(() => {
    handle.dispatchEvent(start);
    target.dispatchEvent(drop);
    handle.dispatchEvent(new window.DragEvent("dragend", { bubbles: true }));
  });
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

/** Ends the composition as `compositionend` ends it, through the view's own handler, and waits
 *  for the paste the editor put off to land: the editor reads `composing` again on page timers
 *  this harness does not replace (`afterTheComposition`). */
async function endTheComposition(view: EditorView): Promise<void> {
  const before = view.state.doc;
  view.dispatchEvent(new window.Event("compositionend"));
  inputOf(view).composing = false;
  await until("the paste put off for the composition lands", () => !view.state.doc.eq(before));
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

  test("a paste of HTML that names its block id in upper case gives the block a new id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      caretAtEndOf(view, "End.");
      pasteEvent(view, {
        html: '<p DATA-PM-SLICE="0 0 []" DATA-BLOCK-ID="foreign">Copy</p>',
        text: "Copy",
      });

      expect(blocks(view.state.doc)).toEqual([...BLOCKS, ["paragraph", "Copy"]]);
      expect(idOf(view.state.doc, "Copy")).not.toBe("foreign");
      expect(holdersOf(view.state.doc, "foreign")).toEqual([]);
    });
  });

  for (const [named, html, type] of [
    [
      "a quote with an id around the paragraph",
      `<p data-pm-slice='0 0 ["paragraph",{},"blockquote",{"blockId":"foreign"}]'>X</p>`,
      "blockquote",
    ],
    [
      "a paragraph around the paragraph, which names an id",
      `<p data-pm-slice='0 0 ["paragraph",{}]' data-block-id="foreign">X</p>`,
      "paragraph",
    ],
  ] as const) {
    test(`a paste over the whole document of a paragraph whose data-pm-slice names ${named} gives the block it inserts a new id`, async () => {
      await withEditor(DOCUMENT, ({ view }) => {
        view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
        withHTMLElementGlobal(() => pasteEvent(view, { html, text: "X" }));

        expect(blocks(view.state.doc)).toEqual([[type, "X"]]);
        expect(idOf(view.state.doc, "X")).not.toBe("foreign");
        expect(holdersOf(view.state.doc, "foreign")).toEqual([]);
      });
    });
  }

  test("a paste of an inline HTML node that names a block's id leaves that id on the block alone", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const end = idOf(view.state.doc, "End.");
      caretAtEndOf(view, "Alpha.");
      withHTMLElementGlobal(() =>
        pasteEvent(view, {
          html: `<p><span data-type="html" data-value="X" data-block-id="${end}">X</span></p>`,
          text: "X",
        })
      );

      expect(drawnHolders(view, end)).toEqual(["p"]);
      expect(inlineHtml(view.state.doc)).toEqual([["X", null]]);
      expect(holdersOf(view.state.doc, end)).toEqual(["End."]);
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

  test("a cut inside a quote whose id a block of the cut also holds, pasted once the quote is gone, keeps that id on the block alone", async () => {
    await withEditor("> > Alpha\n> >\n> > Beta\n> >\n> > Gamma\n\nEnd.\n", ({ view, ydoc }) => {
      const quote = idOf(view.state.doc, "AlphaBetaGamma");
      peerUpdate(ydoc, (fragment) =>
        childElement(childElement(childElement(fragment, 0), 0), 1).setAttribute("blockId", quote)
      );
      expect(holdersOf(view.state.doc, quote)).toEqual(["AlphaBetaGamma", "Beta"]);
      const end = endOfText(view.state.doc, "End.");
      view.dispatch(view.state.tr.delete(end - "End.".length, end));
      const { doc } = view.state;
      selectRange(view, startOfWords(doc, "Alpha") + 2, startOfWords(doc, "Gamma") + 2);
      const cut = cutSelection(view);
      const copied = view.dom.ownerDocument.createElement("div");
      copied.innerHTML = cut.html;
      const slice = copied.querySelector("[data-pm-slice]")?.getAttribute("data-pm-slice") ?? "";
      expect(slice.startsWith("2 2 ")).toBe(true);
      const context = JSON.parse(slice.slice("2 2 ".length)) as [string, { blockId: unknown }];
      expect([context[0], context[1].blockId]).toEqual(["blockquote", quote]);
      view.dispatch(view.state.tr.delete(0, view.state.doc.child(0).nodeSize));
      expect(blocks(view.state.doc)).toEqual([["paragraph", ""]]);
      placeCaret(view, 1);
      withHTMLElementGlobal(() => pasteEvent(view, cut));

      expect(holdersOf(view.state.doc, quote)).toEqual(["Beta"]);
      for (const { id } of everyBlock(view.state.doc)) {
        expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
      }
    });
  });

  test("a cut of a quote inside a quote whose id two of its paragraphs hold, pasted once the outer quote is gone, keeps that id on the first of them", async () => {
    await withEditor("> Lead\n>\n> > One\n> >\n> > Two\n\nEnd.\n", ({ view, ydoc }) => {
      const quote = idOf(view.state.doc, "LeadOneTwo");
      peerUpdate(ydoc, (fragment) => {
        const inner = childElement(childElement(fragment, 0), 1);
        for (const index of [0, 1]) childElement(inner, index).setAttribute("blockId", quote);
      });
      expect(holdersOf(view.state.doc, quote)).toEqual(["LeadOneTwo", "One", "Two"]);
      let inner = -1;
      view.state.doc.descendants((node, pos) => {
        if (node.type.name === "blockquote" && node.textContent === "OneTwo") inner = pos;
      });
      view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, inner)));
      const cut = cutSelection(view);
      view.dispatch(view.state.tr.delete(0, view.state.doc.child(0).nodeSize));
      expect(holdersOf(view.state.doc, quote)).toEqual([]);
      caretAtEndOf(view, "End.");
      withHTMLElementGlobal(() => pasteEvent(view, cut));

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "End."],
        ["blockquote", "OneTwo"],
      ]);
      expect(holdersOf(view.state.doc, quote)).toEqual(["One"]);
      for (const { id } of everyBlock(view.state.doc)) {
        expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
      }
    });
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

describe("a text cut across blocks", () => {
  test("a cut from the start of one paragraph to the end of the next, pasted into the emptied paragraph, keeps both paragraphs' ids", async () => {
    await withEditor("Alpha.\n\nBeta.\n\nGamma.\n\nEnd.\n", ({ view }) => {
      const texts = ["Alpha.", "Beta.", "Gamma.", "End."];
      const ids = texts.map((text) => idOf(view.state.doc, text));
      const beta = blockOf(view.state.doc, "Beta.").pos;
      selectRange(view, beta + 1, endOfText(view.state.doc, "Gamma."));
      const cut = cutSelection(view);
      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", ""],
        ["paragraph", "End."],
      ]);
      placeCaret(view, beta + 1);
      pasteEvent(view, cut);

      expect(blocks(view.state.doc)).toEqual(texts.map((text) => ["paragraph", text]));
      expect(texts.map((text) => idOf(view.state.doc, text))).toEqual(ids);
      for (const id of ids) expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
    });
  });

  test("a cut from the start of one paragraph to the start of a later one, pasted at the caret, keeps every paragraph's id", async () => {
    await withEditor("Alpha.\n\nBeta.\n\nGamma.\n\nEnd.\n", ({ view }) => {
      const texts = ["Alpha.", "Beta.", "Gamma.", "End."];
      const ids = texts.map((text) => idOf(view.state.doc, text));
      selectRange(
        view,
        blockOf(view.state.doc, "Beta.").pos + 1,
        blockOf(view.state.doc, "End.").pos + 1
      );
      const cut = cutSelection(view);
      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "End."],
      ]);
      pasteEvent(view, cut);

      expect(blocks(view.state.doc)).toEqual(texts.map((text) => ["paragraph", text]));
      expect(texts.map((text) => idOf(view.state.doc, text))).toEqual(ids);
      for (const id of ids) expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
    });
  });

  test("a cut from the end of one paragraph's text to the end of a later one's, pasted at the caret, keeps every paragraph's id", async () => {
    await withEditor("Alpha.\n\nBeta.\n\nGamma.\n\nEnd.\n", ({ view }) => {
      const texts = ["Alpha.", "Beta.", "Gamma.", "End."];
      const ids = texts.map((text) => idOf(view.state.doc, text));
      selectRange(view, endOfText(view.state.doc, "Alpha."), endOfText(view.state.doc, "Gamma."));
      const cut = cutSelection(view);
      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "End."],
      ]);
      pasteEvent(view, cut);

      expect(blocks(view.state.doc)).toEqual(texts.map((text) => ["paragraph", text]));
      expect(texts.map((text) => idOf(view.state.doc, text))).toEqual(ids);
      for (const id of ids) expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
    });
  });

  test("a cut from the start of one list item to the end of the next, pasted into the emptied item, keeps both items' and their paragraphs' ids", async () => {
    await withEditor("- one\n- two\n- three\n\nEnd.\n", ({ view }) => {
      const idsOf = (text: string): string[] =>
        ["list_item", "paragraph"].map((type) => idOfType(view.state.doc, type, text));
      const before = { two: idsOf("two"), three: idsOf("three") };
      const two = endOfText(view.state.doc, "two") - "two".length;
      selectRange(view, two, endOfText(view.state.doc, "three"));
      const cut = cutSelection(view);
      expect(blocks(view.state.doc)).toEqual([
        ["bullet_list", "one"],
        ["paragraph", "End."],
      ]);
      placeCaret(view, two);
      withHTMLElementGlobal(() => pasteEvent(view, cut));

      expect(blocks(view.state.doc)).toEqual([
        ["bullet_list", "onetwothree"],
        ["paragraph", "End."],
      ]);
      expect({ two: idsOf("two"), three: idsOf("three") }).toEqual(before);
      for (const { id } of everyBlock(view.state.doc)) {
        expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
      }
    });
  });

  test("a cut from the start of one list item's text to the start of a later item's, pasted at the caret, keeps every item's and its paragraph's id", async () => {
    await withEditor("- one\n- two\n- three\n- four\n\nEnd.\n", ({ view }) => {
      const texts = ["one", "two", "three", "four"];
      const idsOf = (text: string): string[] =>
        ["list_item", "paragraph"].map((type) => idOfType(view.state.doc, type, text));
      const before = texts.map(idsOf);
      selectRange(
        view,
        endOfText(view.state.doc, "two") - "two".length,
        endOfText(view.state.doc, "four") - "four".length
      );
      const cut = cutSelection(view);
      expect(blocks(view.state.doc)).toEqual([
        ["bullet_list", "onefour"],
        ["paragraph", "End."],
      ]);
      expect(idsOf("four")).toEqual(before[3]);
      withHTMLElementGlobal(() => pasteEvent(view, cut));

      expect(blocks(view.state.doc)).toEqual([
        ["bullet_list", "onetwothreefour"],
        ["paragraph", "End."],
      ]);
      expect(view.state.doc.firstChild?.childCount).toBe(4);
      expect(texts.map(idsOf)).toEqual(before);
      for (const { id } of everyBlock(view.state.doc)) {
        expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
      }
    });
  });

  test("a copy, no cut, pasted into an emptied list item moves no id to the blocks it puts there", async () => {
    await withEditor("- one\n- two\n- three\n\nEnd.\n", ({ view }) => {
      const idsOf = (text: string): string[] =>
        ["list_item", "paragraph"].map((type) => idOfType(view.state.doc, type, text));
      const emptied = idsOf("two");
      const two = endOfText(view.state.doc, "two") - "two".length;
      selectRange(view, two, endOfText(view.state.doc, "three"));
      const copy = serializedSelection(view);
      view.dispatch(view.state.tr.delete(two, two + "two".length));
      expect(idsOf("")).toEqual(emptied);
      placeCaret(view, two);
      withHTMLElementGlobal(() => pasteEvent(view, copy));

      expect(blocks(view.state.doc)).toEqual([
        ["bullet_list", "onetwothreethree"],
        ["paragraph", "End."],
      ]);
      for (const id of idsOf("two")) expect(emptied).not.toContain(id);
      for (const { id } of everyBlock(view.state.doc)) {
        expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
      }
    });
  });

  test("a cut from the start of one cell's text to the end of the next cell's, pasted back at the first cell, keeps both cells' and their paragraphs' ids", async () => {
    await withEditor("| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |\n", ({ view }) => {
      const before = { a1: cellIds(view, "A1"), a2: cellIds(view, "A2") };
      const a1 = cellHolding(view.state.doc, "A1");
      selectRange(view, a1 + 2, endOfText(view.state.doc, "A2"));
      const cut = cutSelection(view);
      expect(view.state.doc.firstChild?.textContent).toBe("H1H2B1B2");
      placeCaret(view, a1 + 2);
      withHTMLElementGlobal(() => pasteEvent(view, cut));

      expect(view.state.doc.firstChild?.textContent).toBe("H1H2A1A2B1B2");
      expect({ a1: cellIds(view, "A1"), a2: cellIds(view, "A2") }).toEqual(before);
      for (const { id } of everyBlock(view.state.doc)) {
        expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
      }
    });
  });

  // A move pasted into an empty block that the cut did not empty takes the ids a copy of the same
  // text pasted there takes, under the rules of any paste: the restore of an emptied block does
  // not reach it. Each shape runs the move and the copy over the same document.
  for (const shape of [
    {
      name: "a paragraph",
      markdown: "Alpha.\n\nBeta.\n\nGamma.\n\nEnd.\n\nX.\n",
      first: "Beta.",
      last: "Gamma.",
      empty: "X.",
    },
    {
      name: "a list item",
      markdown: "- one\n- two\n- three\n- four\n\nEnd.\n",
      first: "two",
      last: "three",
      empty: "four",
    },
    {
      name: "a table cell",
      markdown: "| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |\n| C1 | C2 |\n",
      first: "A1",
      last: "A2",
      empty: "C1",
    },
  ]) {
    test(`a move pasted into ${shape.name} the cut did not empty takes the ids a copy pasted there takes`, async () => {
      const pasteInto = async (move: boolean): Promise<string[]> => {
        let kept: string[] = [];
        await withEditor(shape.markdown, ({ view }) => {
          /** The last textblock reading `text`, with its id and its parent block's. */
          const holding = (text: string): { pos: number; ids: unknown[] } => {
            let found: { node: ProseMirrorNode; pos: number } | null = null;
            view.state.doc.descendants((node, pos) => {
              if (node.isTextblock && node.textContent === text) found = { node, pos };
              return true;
            });
            if (found === null) throw new Error(`no textblock reads ${JSON.stringify(text)}`);
            const { node, pos } = found as { node: ProseMirrorNode; pos: number };
            const $inside = view.state.doc.resolve(pos + 1);
            const parent = $inside.depth > 1 ? $inside.node($inside.depth - 1).attrs.blockId : null;
            return { pos, ids: [node.attrs.blockId, parent] };
          };
          const empty = holding(shape.empty);
          view.dispatch(view.state.tr.delete(empty.pos + 1, empty.pos + 1 + shape.empty.length));
          const first = holding(shape.first);
          const last = holding(shape.last);
          selectRange(view, first.pos + 1, last.pos + 1 + shape.last.length);
          const clipboard = move ? cutSelection(view) : serializedSelection(view);
          let emptyPos = -1;
          view.state.doc.descendants((node, pos) => {
            if (node.isTextblock && node.attrs.blockId === empty.ids[0]) emptyPos = pos;
            return true;
          });
          placeCaret(view, emptyPos + 1);
          withHTMLElementGlobal(() => pasteEvent(view, clipboard));

          kept = holding(shape.first).ids.map((id) =>
            id !== null && empty.ids.includes(id) ? "kept" : "fresh"
          );
          if (move) {
            expect(holding(shape.last).ids).toEqual(last.ids);
            expect(holdersOf(view.state.doc, first.ids[0] as string)).toEqual([""]);
          }
          for (const { id } of everyBlock(view.state.doc)) {
            expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
          }
        });
        return kept;
      };
      expect(await pasteInto(true)).toEqual(await pasteInto(false));
    });
  }
});

describe("a copy pasted into a paragraph's text", () => {
  const HEADED = "# One\n\nBody one.\n\n# Two\n\nBody two.\n\nTail end.\n";

  test("a copy of a paragraph pasted at its own start gives the copy a new id, and the paragraph keeps its id with its text", async () => {
    await withEditor(HEADED, ({ view }) => {
      const body = idOf(view.state.doc, "Body two.");
      const { doc } = view.state;
      selectRange(view, startOfWords(doc, "Body two."), startOfWords(doc, "Tail end."));
      const copy = copySelection(view);
      placeCaret(view, startOfWords(view.state.doc, "Body two."));
      withHTMLElementGlobal(() => pasteEvent(view, copy));

      expect(blocks(view.state.doc).map(([, text]) => text)).toEqual([
        "One",
        "Body one.",
        "Two",
        "Body two.",
        "Body two.",
        "Tail end.",
      ]);
      expect(idOf(view.state.doc, "Body two.", 1)).toBe(body);
      expect(idOf(view.state.doc, "Body two.", 0)).not.toBe(body);
      for (const { id } of everyBlock(view.state.doc)) {
        expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
      }
    });
  });

  test("a copy pasted at the start of another paragraph gives the pasted text new ids, and that paragraph keeps its id with its text", async () => {
    await withEditor(HEADED, ({ view }) => {
      const before = everyBlock(view.state.doc).map(({ id }) => id);
      const tail = idOf(view.state.doc, "Tail end.");
      const { doc } = view.state;
      selectRange(view, startOfWords(doc, "Body one."), startOfWords(doc, "Two"));
      const copy = copySelection(view);
      placeCaret(view, startOfWords(view.state.doc, "Tail end."));
      withHTMLElementGlobal(() => pasteEvent(view, copy));

      expect(view.state.doc.textContent).toBe("OneBody one.TwoBody two.Body one.Tail end.");
      expect(idOf(view.state.doc, "Tail end.")).toBe(tail);
      expect(before).not.toContain(idOf(view.state.doc, "Body one.", 1));
      for (const { id } of everyBlock(view.state.doc)) {
        expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
      }
    });
  });

  test("a copy of a whole paragraph pasted at the start of the next gives the copy a new id, and that paragraph keeps its id with its text", async () => {
    await withEditor(HEADED, ({ view }) => {
      const before = everyBlock(view.state.doc).map(({ id }) => id);
      const body = idOf(view.state.doc, "Body two.");
      const tail = idOf(view.state.doc, "Tail end.");
      const { doc } = view.state;
      selectRange(view, startOfWords(doc, "Body two."), startOfWords(doc, "Tail end."));
      const copy = copySelection(view);
      placeCaret(view, startOfWords(view.state.doc, "Tail end."));
      withHTMLElementGlobal(() => pasteEvent(view, copy));

      expect(blocks(view.state.doc).map(([, text]) => text)).toEqual([
        "One",
        "Body one.",
        "Two",
        "Body two.",
        "Body two.",
        "Tail end.",
      ]);
      expect(idOf(view.state.doc, "Body two.", 0)).toBe(body);
      expect(before).not.toContain(idOf(view.state.doc, "Body two.", 1));
      expect(idOf(view.state.doc, "Tail end.")).toBe(tail);
      for (const { id } of everyBlock(view.state.doc)) {
        expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
      }
    });
  });

  // The server's refresh stores the id of the block that holds the comment's mark, and anchor_block
  // is that block's path (api/anchors.go anchorBlock), so a mark left on the paragraph that keeps its
  // id keeps the anchor.
  const marksIn = (doc: ProseMirrorNode, blockId: string, markId: string): string[][] => {
    const holders: string[][] = [];
    doc.descendants((node) => {
      if (node.isTextblock && node.attrs.blockId === blockId)
        holders.push([node.textContent, markedText(node, markId)]);
      return true;
    });
    return holders;
  };

  for (const [span, from, to] of [
    ["the whole paragraph", 0, 9],
    ["part of it", 5, 8],
  ] as const) {
    test(`a copy of a paragraph pasted at its own start leaves a comment on ${span} in that paragraph, and the copy holds none of it`, async () => {
      await withEditor(HEADED, ({ view }) => {
        const body = idOf(view.state.doc, "Body two.");
        const at = startOfWords(view.state.doc, "Body two.");
        const words = view.state.doc.textBetween(at + from, at + to);
        const { id } = comment(view, words, BY, "", { from: at + from, to: at + to });
        selectRange(view, at, startOfWords(view.state.doc, "Tail end."));
        const copy = copySelection(view);
        placeCaret(view, at);
        withHTMLElementGlobal(() => pasteEvent(view, copy));

        expect(idOf(view.state.doc, "Body two.", 1)).toBe(body);
        expect(marksIn(view.state.doc, body, id)).toEqual([["Body two.", words]]);
        expect(marksIn(view.state.doc, idOf(view.state.doc, "Body two.", 0), id)).toEqual([
          ["Body two.", ""],
        ]);
      });
    });
  }

  test("a copy pasted at the start of another paragraph leaves a comment on that paragraph's words in it", async () => {
    await withEditor(HEADED, ({ view }) => {
      const before = everyBlock(view.state.doc).map(({ id }) => id);
      const tail = idOf(view.state.doc, "Tail end.");
      const at = startOfWords(view.state.doc, "Tail end.");
      const { id } = comment(view, "Tail", BY, "", { from: at, to: at + 4 });
      selectRange(
        view,
        startOfWords(view.state.doc, "Body one."),
        startOfWords(view.state.doc, "Two")
      );
      const copy = copySelection(view);
      placeCaret(view, at);
      withHTMLElementGlobal(() => pasteEvent(view, copy));

      expect(idOf(view.state.doc, "Tail end.")).toBe(tail);
      expect(marksIn(view.state.doc, tail, id)).toEqual([["Tail end.", "Tail"]]);
      expect(before).not.toContain(idOf(view.state.doc, "Body one.", 1));
      for (const { id: block } of everyBlock(view.state.doc)) {
        expect(holdersOf(view.state.doc, block), block).toHaveLength(1);
      }
    });
  });

  test("a copy pasted inside a paragraph's text leaves the paragraph's id on its text before the caret, as a split does", async () => {
    await withEditor(HEADED, ({ view }) => {
      const before = everyBlock(view.state.doc).map(({ id }) => id);
      const tail = idOf(view.state.doc, "Tail end.");
      const { doc } = view.state;
      selectRange(view, startOfWords(doc, "Body two."), startOfWords(doc, "Tail end."));
      const copy = copySelection(view);
      placeCaret(view, startOfWords(view.state.doc, "end."));
      withHTMLElementGlobal(() => pasteEvent(view, copy));

      expect(
        blocks(view.state.doc)
          .map(([, text]) => text)
          .slice(-2)
      ).toEqual(["Tail Body two.", "end."]);
      expect(idOf(view.state.doc, "Tail Body two.")).toBe(tail);
      expect(before).not.toContain(idOf(view.state.doc, "end."));
      for (const { id } of everyBlock(view.state.doc)) {
        expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
      }
    });
  });

  for (const [place, target, joined, texts] of [
    [
      "its own paragraph's text",
      "Body two.",
      "Body two.Body two.",
      ["One", "Body one.", "Two", "Body two.Body two.", "", "Tail end."],
    ],
    [
      "the next paragraph's text",
      "Tail end.",
      "Tail end.Body two.",
      ["One", "Body one.", "Two", "Body two.", "Tail end.Body two.", ""],
    ],
  ] as const) {
    test(`a copy pasted at the end of ${place} leaves that paragraph's id on its text, and the empty paragraph the copy's open end makes takes a new id`, async () => {
      await withEditor(HEADED, ({ view }) => {
        const before = everyBlock(view.state.doc).map(({ id }) => id);
        const own = idOf(view.state.doc, target);
        const { doc } = view.state;
        selectRange(view, startOfWords(doc, "Body two."), startOfWords(doc, "Tail end."));
        const copy = copySelection(view);
        caretAtEndOf(view, target);
        withHTMLElementGlobal(() => pasteEvent(view, copy));

        expect(blocks(view.state.doc).map(([, text]) => text)).toEqual([...texts]);
        expect(idOf(view.state.doc, joined)).toBe(own);
        expect(before).not.toContain(idOf(view.state.doc, ""));
        for (const { id } of everyBlock(view.state.doc)) {
          expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
        }
      });
    });
  }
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

  test("a cut of a row's cells, one holding an inline HTML node under the other's paragraph id, pasted into another row keeps that id on the paragraph alone", async () => {
    await withEditor("| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |\n", ({ view, ydoc }) => {
      const moved = cellIds(view, "A2").paragraph;
      peerUpdate(ydoc, (fragment) => {
        const html = new Y.XmlElement("html");
        html.setAttribute("value", "X");
        html.setAttribute("blockId", moved);
        const a1 = childElement(childElement(childElement(fragment, 0), 1), 0);
        childElement(a1, 0).insert(0, [html]);
      });
      expect(inlineHtml(view.state.doc)).toEqual([["X", moved]]);
      const { doc } = view.state;
      selectCells(view, cellHolding(doc, "A1"), cellHolding(doc, "A2"));
      const cut = cutSelection(view);
      selectCells(view, cellHolding(view.state.doc, "B1"), cellHolding(view.state.doc, "B2"));
      withHTMLElementGlobal(() => pasteEvent(view, cut));

      expect(cellIds(view, "A2").paragraph).toBe(moved);
      expect(drawnHolders(view, moved)).toEqual(["p"]);
      expect(inlineHtml(view.state.doc)).toEqual([["X", null]]);
    });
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

  test("a cut whole table pasted into another table's cells keeps each cell's paragraph id by its place, an empty cell's included", async () => {
    await withEditor(
      "| H1 | H2 |\n| --- | --- |\n| A1 |  |\n\n| W1 | W2 |\n| --- | --- |\n| X1 | X2 |\n",
      ({ view }) => {
        const paragraphIds = (table: ProseMirrorNode | null): unknown[][] => {
          const rows: unknown[][] = [];
          table?.forEach((row) => {
            const cells: unknown[] = [];
            row.forEach((cell) => {
              cells.push(cell.firstChild?.attrs.blockId);
            });
            rows.push(cells);
          });
          return rows;
        };
        const cut = paragraphIds(view.state.doc.firstChild);
        expect(view.state.doc.firstChild?.child(1).child(1).textContent).toBe("");
        expect(new Set(cut.flat().filter((id) => typeof id === "string" && id !== "")).size).toBe(
          4
        );
        view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, 0)));
        const clipboard = cutSelection(view);
        const { doc } = view.state;
        selectCells(view, cellHolding(doc, "W1"), cellHolding(doc, "X2"));
        withHTMLElementGlobal(() => pasteEvent(view, clipboard));

        expect(blocks(view.state.doc)).toEqual([["table", "H1H2A1"]]);
        expect(paragraphIds(view.state.doc.firstChild)).toEqual(cut);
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
    await withEditor(`Lead.\n\n${CALLOUT}\nAlpha beta.\n`, ({ view }) => {
      const alpha = blockOf(view.state.doc, "Alpha beta.").pos;
      comment(view, "beta", BY, "", { from: alpha + 7, to: alpha + 11 });
      const lead = blockOf(view.state.doc, "Lead.").pos;
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(view.state.doc, lead + 2, alpha + 12))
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

  test("words copied from inside a typed block are their words alone in the plain text", async () => {
    await withEditor(`${CALLOUT}\n${ASK}\n${TASK}`, ({ view }) => {
      for (const words of ["Mine", "Which one", "Option", "Build it"]) {
        selectWords(view, words);
        expect(copySelection(view).text, words).toBe(words);
      }
    });
  });

  test("words copied from inside an ask's question to inside one of its options write no directive of the ask", async () => {
    await withEditor(ASK, ({ view }) => {
      const { doc } = view.state;
      selectRange(view, startOfWords(doc, "ich one?"), startOfWords(doc, "Option A") + 3);
      const { text } = copySelection(view);
      expect(text).toContain("ich one?");
      expect(text).toContain("Opt");
      expect(text).not.toContain(":::");
    });
  });

  test("words copied from inside a callout to inside the next plan task write no directive of either", async () => {
    await withEditor(`${CALLOUT}\n${TASK}`, ({ view }) => {
      const { doc } = view.state;
      selectRange(view, startOfWords(doc, "ine."), startOfWords(doc, "Build it.") + 3);
      const { text } = copySelection(view);
      expect(text).toContain("ine.");
      expect(text).toContain("Bui");
      expect(text).not.toContain(":::");
    });
  });

  test("words copied across a bold run inside a callout's paragraph write no directive of the callout", async () => {
    await withEditor(
      ':::callout{#k kind="note" title="T"}\nMine **bold** text.\n:::\n',
      ({ view }) => {
        const { doc } = view.state;
        selectRange(view, startOfWords(doc, "ine "), startOfWords(doc, " text.") + 3);
        const { text } = copySelection(view);
        expect(text).toContain("ine ");
        expect(text).toContain("bold");
        expect(text).toContain(" te");
        expect(text).not.toContain(":::");
      }
    );
  });

  test("a copy of a whole typed block writes its Markdown with its written id", async () => {
    await withEditor(`${CALLOUT}\n${TASK}`, ({ view }) => {
      selectBlock(view, "Mine.");
      expect(copySelection(view).text).toBe(CALLOUT);
      selectBlock(view, "Build it.");
      expect(copySelection(view).text).toBe(TASK);
    });
  });

  test("a copy of a whole ask writes its directive with its written id", async () => {
    await withEditor(ASK, ({ view }) => {
      selectBlock(view, "Which one?Option AAfter");
      expect(copySelection(view).text).toBe(
        ':::ask{#a1 urgency="med" multiple="false"}\nWhich one?\n\n* Option A\n* After\n:::\n'
      );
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

  test("a paste without Shift during a composition in a code block keeps its HTML where the caret has left the code block when the composition ends", async () => {
    await withEditor(`${DOCUMENT}\n\`\`\`\nx\n\`\`\`\n`, async ({ view }) => {
      placeCaret(view, endOfText(view.state.doc, "x"));
      inputOf(view).composing = true;
      offerToTheDomHandlers(
        view,
        clipboardPasteEvent({ html: "<p>HTML words</p>", text: DIRECTIVE })
      );
      caretAtEndOf(view, "End.");
      await endTheComposition(view);

      expect(view.state.doc.textContent).toContain("HTML words");
      expect(blocks(view.state.doc).map(([type]) => type)).not.toContain("callout");
    });
  });

  test("a Shift paste during a composition of a clipboard that holds HTML alone pastes its HTML", async () => {
    await withEditor(DOCUMENT, async ({ view }) => {
      caretAtEndOf(view, "End.");
      inputOf(view).composing = true;
      inputOf(view).shiftKey = true;
      inputOf(view).lastKeyCode = 86;
      offerToTheDomHandlers(view, clipboardPasteEvent({ html: "<p>HTML words</p>" }));
      inputOf(view).shiftKey = false;
      await endTheComposition(view);

      expect(view.state.doc.textContent).toContain("HTML words");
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
      // The editor's own wait for the composition ends a task after `compositionend`, after every
      // wait the editor began before it, so the reads below come after any work they put off.
      const waited = afterTheComposition(view);
      view.dispatchEvent(new window.Event("compositionend"));
      inputOf(view).composing = false;
      await settled("the editor's wait for the composition ends", waited);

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
      const before = view.state.doc;
      view.dispatchEvent(new window.Event("paste"));
      const hidden = view.dom.parentNode?.lastElementChild as HTMLElement | null | undefined;
      expect(hidden?.tagName).toBe("DIV");
      if (hidden) hidden.innerHTML = clipboard.html;
      await until("the captured paste lands", () => !view.state.doc.eq(before));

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
      await until("the captured paste lands", () => view.state.doc.textContent.includes("Other."));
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
      const before = view.state.doc;
      view.dispatchEvent(new window.Event("paste"));
      const hidden = view.dom.parentNode?.lastElementChild as
        | HTMLTextAreaElement
        | null
        | undefined;
      expect(hidden?.tagName).toBe("TEXTAREA");
      if (hidden) hidden.value = DIRECTIVE;
      await until("the captured paste lands", () => !view.state.doc.eq(before));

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

  test("a drag of another block by its handle spends the cut", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const delta = idOf(view.state.doc, "Delta.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      dragByHandle(view, "Delta.", "End.");
      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "End."],
        ["paragraph", "Delta."],
      ]);
      expect(idOf(view.state.doc, "Delta.")).toBe(delta);

      caretAtTheEnd(view);
      pasteEvent(view, cut);
      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(idOf(view.state.doc, "Beta gamma.")).not.toBe(beta);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
    });
  });

  for (const undo of ["local", "shared"] as const) {
    test(`a drag of a block by its handle with no cut keeps its id, through an undo and a redo of the move (${undo} undo)`, async () => {
      await withMarksEditor(
        DOCUMENT,
        ({ view, press }) => {
          const delta = idOf(view.state.doc, "Delta.");
          dragByHandle(view, "Delta.", "End.");
          const moved: [string, string][] = [
            ["paragraph", "Alpha."],
            ["paragraph", "Beta gamma."],
            ["paragraph", "End."],
            ["paragraph", "Delta."],
          ];
          expect(blocks(view.state.doc)).toEqual(moved);
          expect(holdersOf(view.state.doc, delta)).toEqual(["Delta."]);

          press("Mod-z");
          expect(blocks(view.state.doc)).toEqual(BLOCKS);
          expect(holdersOf(view.state.doc, delta)).toEqual(["Delta."]);

          press("Mod-Shift-z");
          expect(blocks(view.state.doc)).toEqual(moved);
          expect(holdersOf(view.state.doc, delta)).toEqual(["Delta."]);
        },
        { blockSchema: serverBlockSchema, undo }
      );
    });
  }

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
