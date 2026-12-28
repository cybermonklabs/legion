import { describe, expect, test } from "bun:test";
import { join } from "node:path";
import { settled, until } from "@legion/test-fixtures/wait";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { NodeSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import { COPY_TOKEN_ATTR } from "../src/clipboard-html";
import { saveInputBeforeTeardown } from "../src/flush-input";
import { createProofEditor, type ProofEditorHandle } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import { afterTheComposition, endOfTask } from "../src/progressive-build";
import {
  BLOCKS,
  BY,
  blockOf,
  caretAtEndOf,
  caretAtTheEnd,
  cellIds,
  childElement,
  closedSlice,
  DIRECTIVE,
  DOCUMENT,
  endTheComposition,
  everyBlock,
  holdersOf,
  idOf,
  inputOf,
  offerToTheDomHandlers,
  paragraph,
  peerUpdate,
  selectBlock,
  selectRange,
  selectWords,
  withEditor,
} from "./block-id-paste-fixture";
import { blocks, serverBlockSchema } from "./block-schema-fixture";
import { withDomWindow } from "./dom-window";
import { markedText } from "./mark-text";
import { withMarksEditor } from "./marks-editor";
import {
  type Clipboard,
  cellHolding,
  clipboardPasteEvent,
  cutSelection,
  drag,
  endOfText,
  pasteEvent,
  placeCaret,
  pointerBelow,
  replayDrag,
  selectCells,
  serializedSelection,
  tableRows,
  withDomGlobals,
  withHTMLElementGlobal,
  withHTMLElementGlobalUntil,
} from "./paste";
import { paragraph as ledgerLine, paragraphs, textOf } from "./progressive-build-fixture";

function pasteEventOf(formats: Readonly<Record<string, string>>): ClipboardEvent {
  const clipboardData = new window.DataTransfer();
  for (const [type, data] of Object.entries(formats)) clipboardData.setData(type, data);
  return new window.ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData });
}

async function endTheCompositionAndItsWait(view: EditorView): Promise<void> {
  const waited = afterTheComposition(view);
  view.dispatchEvent(new window.Event("compositionend"));
  inputOf(view).composing = false;
  await settled("the editor's wait for the composition ends", waited);
  await endOfTask();
}

function theCatch(view: EditorView): HTMLElement {
  const hidden = view.dom.parentNode?.lastElementChild;
  if (!(hidden instanceof window.HTMLElement)) throw new Error("the editor caught no paste");
  return hidden as unknown as HTMLElement;
}

function shapeOf(view: EditorView): unknown[][] {
  const shape: unknown[][] = [];
  view.state.doc.forEach((block) => {
    shape.push([block.type.name, block.textContent, block.attrs.language ?? null]);
  });
  return shape;
}

async function pastedShape(
  formats: Readonly<Record<string, string>>,
  during: "a composition" | "no composition",
  select: (view: EditorView) => void = (view) => caretAtEndOf(view, "End.")
): Promise<unknown[][]> {
  let shape: unknown[][] = [];
  await withEditor(DOCUMENT, async ({ view }) => {
    select(view);
    const event = pasteEventOf(formats);
    if (during === "a composition") {
      inputOf(view).composing = true;
      offerToTheDomHandlers(view, event);
      expect(event.defaultPrevented, "the paste was put off").toBe(true);
      await endTheComposition(view);
    } else {
      view.dispatchEvent(event);
    }
    shape = shapeOf(view);
  });
  return shape;
}

function dropTheDrag(view: EditorView, after: number): void {
  try {
    const block = view.state.doc.nodeAt(after);
    if (block === null) throw new Error(`no block starts at ${after}`);
    const { clientX, clientY } = pointerBelow(view, after);
    view.posAtCoords = () => ({ inside: -1, pos: after + block.nodeSize });
    const event = new window.DragEvent("drop", { cancelable: true });
    Object.defineProperties(event, {
      clientX: { value: clientX },
      clientY: { value: clientY },
      dataTransfer: { value: new window.DataTransfer() },
    });
    view.dispatchEvent(event);
  } finally {
    view.dragging = null;
  }
}

function commentOn(view: EditorView, text: string): string {
  const { node, pos } = blockOf(view.state.doc, text);
  const range = { from: pos + 1, to: pos + 1 + node.textContent.length };
  return comment(view, text, BY, "", range).id as string;
}

function markedInBlock(view: EditorView, text: string, nth: number, id: string): string {
  return markedText(blockOf(view.state.doc, text, nth).node, id);
}

function dropFromOutside(
  view: EditorView,
  { html = "", text = "" }: Clipboard,
  below: string,
  files: readonly File[] = []
): DragEvent {
  const dataTransfer = new window.DataTransfer();
  for (const file of files) dataTransfer.items.add(file);
  if (html !== "") dataTransfer.setData("text/html", html);
  if (text !== "") dataTransfer.setData("text/plain", text);
  const { node, pos } = blockOf(view.state.doc, below);
  const { clientY } = pointerBelow(view, pos);
  return withHTMLElementGlobal(() =>
    drag(view, "drop", dataTransfer, { inside: -1, pos: pos + node.nodeSize - 1 }, clientY)
  );
}

function dragByItsHandle(
  view: EditorView,
  text: string,
  below: string,
  { copyModifier = false, during }: { copyModifier?: boolean; during?: () => void } = {}
): void {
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
  withHTMLElementGlobal(() => handle.dispatchEvent(start));
  during?.();
  const { pos } = blockOf(view.state.doc, below);
  const { clientX, clientY } = pointerBelow(view, pos);
  const target = view.nodeDOM(pos);
  if (!(target instanceof window.HTMLElement)) throw new Error(`no element draws ${below}`);
  view.root.elementFromPoint = () => target;
  const drop = new window.DragEvent("drop", { bubbles: true, cancelable: true });
  Object.defineProperties(drop, {
    altKey: { value: copyModifier },
    clientX: { value: clientX },
    clientY: { value: clientY },
    ctrlKey: { value: copyModifier },
    dataTransfer: { value: dataTransfer },
  });
  withHTMLElementGlobal(() => {
    target.dispatchEvent(drop);
    handle.dispatchEvent(new window.DragEvent("dragend", { bubbles: true }));
  });
}

function png(): File {
  return new window.File(["png"], "shot.png", { type: "image/png" });
}

function imagesIn(doc: ProseMirrorNode): number {
  let found = 0;
  doc.descendants((node) => {
    if (node.type.name === "image") found += 1;
  });
  return found;
}

function acceptFiles(handle: ProofEditorHandle): number[] {
  const calls: number[] = [];
  handle.setInsertHost({ receiveFiles: (insertions) => calls.push(insertions.length) });
  return calls;
}

const VSCODE_COPY = {
  "text/plain": DIRECTIVE,
  "text/html": "<div><div><span>Shifted.</span></div></div>",
  "vscode-editor-data": JSON.stringify({
    version: 1,
    isFromEmptySelection: false,
    mode: "markdown",
  }),
};

const URIS = "https://example.com/a\r\nhttps://example.com/b";

const CELLS_TO_DROP_ON = "Words.\n\n| Left | Right |\n| --- | --- |\n| alpha | bee words |\n";

const HELD_BLOCKS = 12;
const UNDRAWN = 9;
const COMMENT = "comment-1";
const LEDGER_WORDS = "of the ledger";

interface Held {
  readonly fragment: Y.XmlFragment;
  readonly view: EditorView;
  readonly ydoc: Y.Doc;
}

async function duringAHeldBuild(
  act: (held: Held) => void,
  {
    afterwards,
    blockSchema,
    seed,
  }: {
    afterwards?: (held: Held) => void;
    blockSchema?: typeof serverBlockSchema;
    seed?: (fragment: Y.XmlFragment) => void;
  } = {}
): Promise<void> {
  const { parseMarkdown } = await createHeadlessProof({ blockSchema });
  const ydoc = new Y.Doc();
  const fragment = ydoc.getXmlFragment("prosemirror");
  prosemirrorToYXmlFragment(parseMarkdown(paragraphs(HELD_BLOCKS)), fragment);
  seed?.(fragment);
  await withDomWindow(async (window) => {
    const root = window.document.body.appendChild(
      window.document.createElement("div")
    ) as unknown as HTMLElement;
    let built: EditorView | undefined;
    let acted: { failed: unknown } | undefined;
    const handle = await createProofEditor(root, {
      beforeBuild: (view) => {
        built = view;
      },
      betweenBatches: async (batchesDone) => {
        await endOfTask();
        if (batchesDone !== 1 || built === undefined) return;
        try {
          if (built.state.doc.childCount >= fragment.length) {
            throw new Error("the build had drawn the whole document when the row acted");
          }
          act({ fragment, view: built, ydoc });
          acted = { failed: null };
        } catch (failed) {
          acted = { failed };
        }
      },
      blockSchema,
      heatMapMode: "hidden",
      onMarkClick: () => {},
      onMarkHover: () => {},
      user: { color: "#0369a1", name: "alice" },
      ydoc,
    });
    try {
      if (acted === undefined) throw new Error("the build drew the document without holding it");
      if (acted.failed !== null) throw acted.failed;
      afterwards?.({ fragment, view: handle.view, ydoc });
    } finally {
      await handle.destroy();
    }
  });
}

function storedId(fragment: Y.XmlFragment, index: number): string {
  const id = childElement(fragment, index).getAttribute("blockId");
  if (typeof id !== "string" || id === "") throw new Error(`the block ${index} carries no id`);
  return id;
}

function storedIndex(fragment: Y.XmlFragment, text: string): number {
  const index = fragment.toArray().findIndex((block) => textOf(block) === text);
  if (index < 0) throw new Error(`no stored block reads ${JSON.stringify(text)}`);
  return index;
}

function commentLedgerWords(fragment: Y.XmlFragment, index: number): void {
  const text = childElement(fragment, index).get(0);
  if (!(text instanceof Y.XmlText)) throw new Error(`the block ${index} holds no text`);
  const at = textOf(text).indexOf(LEDGER_WORDS);
  text.format(at, LEDGER_WORDS.length, { proofComment: { by: BY, id: COMMENT } });
}

interface StoredBlock {
  readonly comments: string[];
  readonly id: string;
  readonly text: string;
}

function storedBlocks(fragment: Y.XmlFragment): StoredBlock[] {
  return fragment.toArray().map((block) => {
    const comments = new Set<string>();
    const element = block instanceof Y.XmlElement ? block : null;
    for (const child of element?.toArray() ?? []) {
      if (!(child instanceof Y.XmlText)) continue;
      for (const op of child.toDelta() as { attributes?: Record<string, { id?: unknown }> }[]) {
        for (const [key, mark] of Object.entries(op.attributes ?? {})) {
          if (key.split("--")[0] === "proofComment" && typeof mark.id === "string") {
            comments.add(mark.id);
          }
        }
      }
    }
    const id = element?.getAttribute("blockId");
    return { comments: [...comments], id: typeof id === "string" ? id : "", text: textOf(block) };
  });
}

function selectLedgerBlock(view: EditorView, index: number): void {
  const pos = view.state.doc.resolve(0).posAtIndex(index);
  view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, pos)));
}

function caretAfterLedgerLine(view: EditorView, index: number): void {
  const block = view.state.doc.child(index);
  const end = view.state.doc.resolve(0).posAtIndex(index) + block.nodeSize - 1;
  placeCaret(view, end);
}

describe("a paste the editor puts off, pasted later", () => {
  test("a paste put off past a composition writes nothing once edit access ends before the composition does", async () => {
    await withEditor(DOCUMENT, async ({ handle, view }) => {
      caretAtEndOf(view, "End.");
      const before = view.state.doc;
      inputOf(view).composing = true;
      const event = clipboardPasteEvent({ html: "<p>Late words.</p>", text: "Late words." });
      offerToTheDomHandlers(view, event);
      expect(event.defaultPrevented).toBe(true);
      handle.setAccess("comment");
      await endTheCompositionAndItsWait(view);

      expect(view.state.doc.textContent).not.toContain("Late words.");
      expect(view.state.doc.eq(before)).toBe(true);
    });
  });

  test("a paste caught with no clipboard data writes nothing once edit access ends before the catch is read", async () => {
    await withEditor(DOCUMENT, async ({ handle, view }) => {
      caretAtEndOf(view, "End.");
      const before = view.state.doc;
      view.dispatchEvent(new window.Event("paste"));
      const hidden = theCatch(view);
      expect(hidden.tagName).toBe("DIV");
      hidden.innerHTML = "<p>Late words.</p>";
      handle.setAccess("read");
      await until("the editor reads its catch", () => !hidden.isConnected);

      expect(view.state.doc.textContent).not.toContain("Late words.");
      expect(view.state.doc.eq(before)).toBe(true);
    });
  });

  test("a paste of source code copied from VS Code during a composition makes the code block a paste outside one makes", async () => {
    const outside = await pastedShape(VSCODE_COPY, "no composition");
    expect(outside.map(([type, , language]) => [type, language])).toContainEqual([
      "code_block",
      "markdown",
    ]);
    expect(outside.map(([type]) => type)).not.toContain("callout");

    expect(await pastedShape(VSCODE_COPY, "a composition")).toEqual(outside);
  });

  test("a paste of a clipboard holding a URI list alone during a composition puts in the text a paste outside one puts in", async () => {
    const overGamma = (view: EditorView) => selectWords(view, "gamma");
    const outside = await pastedShape({ "text/uri-list": URIS }, "no composition", overGamma);
    expect(outside[1]).toEqual([
      "paragraph",
      "Beta https://example.com/a https://example.com/b.",
      null,
    ]);

    expect(await pastedShape({ "text/uri-list": URIS }, "a composition", overGamma)).toEqual(
      outside
    );
  });

  test("a teardown pastes a paste caught with no clipboard data before its catch is read, and the catch then pastes nothing", async () => {
    await withEditor("Alpha.\n\nBeta *gamma*.\n\nEnd.\n", async ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const clipboard = cutSelection(view);
      caretAtEndOf(view, "End.");
      view.dispatchEvent(new window.Event("paste"));
      theCatch(view).innerHTML = clipboard.html;
      let saved: [string, string][] = [];
      await saveInputBeforeTeardown(view, async () => {
        saved = blocks(view.state.doc);
      });

      const pasted: [string, string][] = [
        ["paragraph", "Alpha."],
        ["paragraph", "End."],
        ["paragraph", "Beta gamma."],
      ];
      expect(saved).toEqual(pasted);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);

      caretAtEndOf(view, "Alpha.");
      view.dispatchEvent(new window.Event("paste"));
      theCatch(view).innerHTML = "<p>Later.</p>";
      await until("a later caught paste lands", () =>
        view.state.doc.textContent.includes("Later.")
      );
      expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha.Later."], ...pasted.slice(1)]);
    });
  });

  test("a paste into commented code text during a composition, in an editor without proof marks, carries no mark of the comment", async () => {
    await withMarksEditor(
      "Words.\n\n```\nabc def\n```\n",
      async ({ view }) => {
        const { pos } = blockOf(view.state.doc, "abc def");
        const { id } = comment(view, "abc def", BY, "", { from: pos + 1, to: pos + 8 });
        expect(markedText(view.state.doc, id)).toBe("abc def");
        placeCaret(view, pos + 4);
        inputOf(view).composing = true;
        offerToTheDomHandlers(view, clipboardPasteEvent({ html: "<p>XYZ</p>", text: "XYZ" }));
        await endTheComposition(view);

        expect(blockOf(view.state.doc, "abcXYZ def").node.type.name).toBe("code_block");
        expect(markedText(view.state.doc, id)).toBe("abc def");
      },
      { blockSchema: serverBlockSchema, proofMarks: false }
    );
  });

  test("a paste of a cut during a composition, after a drag by a block's handle spent the cut, takes a new id and no mark", async () => {
    await withEditor(DOCUMENT, async ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const mark = commentOn(view, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      dragByItsHandle(view, "Delta.", "End.");
      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "End."],
        ["paragraph", "Delta."],
      ]);
      caretAtTheEnd(view);
      inputOf(view).composing = true;
      offerToTheDomHandlers(view, clipboardPasteEvent(cut));
      await endTheComposition(view);

      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
      expect(markedText(view.state.doc, mark)).toBe("");
    });
  });
});

describe("a drag whose source another person's change moved", () => {
  test("a drag that moves a block a peer deleted deletes nothing of the next block, its comment included", async () => {
    await withEditor(DOCUMENT, ({ view, ydoc }) => {
      const delta = idOf(view.state.doc, "Delta.");
      const mark = commentOn(view, "Delta.");
      selectBlock(view, "Beta gamma.");
      replayDrag(
        view,
        true,
        () => ({ after: blockOf(view.state.doc, "End.").pos }),
        () => peerUpdate(ydoc, (fragment) => fragment.delete(1, 1))
      );

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "Delta."],
        ["paragraph", "End."],
      ]);
      expect(idOf(view.state.doc, "Delta.")).toBe(delta);
      expect(markedText(view.state.doc, mark)).toBe("Delta.");
    });
  });

  test("a drag that stored the block it moves, which a peer then deleted, puts nothing back and changes no other block", async () => {
    await withEditor(DOCUMENT, ({ view, ydoc }) => {
      const delta = idOf(view.state.doc, "Delta.");
      const mark = commentOn(view, "Delta.");
      caretAtEndOf(view, "Alpha.");
      const source = NodeSelection.create(
        view.state.doc,
        blockOf(view.state.doc, "Beta gamma.").pos
      );
      const dragging = { slice: source.content(), move: true, node: source };
      view.dragging = dragging;
      peerUpdate(ydoc, (fragment) => fragment.delete(1, 1));
      dropTheDrag(view, blockOf(view.state.doc, "End.").pos);

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "Delta."],
        ["paragraph", "End."],
      ]);
      expect(idOf(view.state.doc, "Delta.")).toBe(delta);
      expect(markedText(view.state.doc, mark)).toBe("Delta.");
    });
  });

  test("a drag that moves a block still moves it after a peer's change to another block", async () => {
    await withEditor(DOCUMENT, ({ view, ydoc }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      replayDrag(
        view,
        true,
        () => ({ after: blockOf(view.state.doc, "End.").pos }),
        () =>
          peerUpdate(ydoc, (fragment) =>
            (childElement(fragment, 0).get(0) as Y.XmlText).insert(0, "First ")
          )
      );

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "First Alpha."],
        ["paragraph", "Delta."],
        ["paragraph", "End."],
        ["paragraph", "Beta gamma."],
      ]);
      expect(holdersOf(view.state.doc, beta)).toEqual(["Beta gamma."]);
    });
  });
});

describe("a drag by a block's handle", () => {
  for (const copyModifier of [false, true]) {
    test(`a drag of a commented block by its handle${copyModifier ? " with the copy modifier held" : ""} moves it, its id and its comment with it`, async () => {
      await withEditor(DOCUMENT, ({ view }) => {
        const delta = idOf(view.state.doc, "Delta.");
        const mark = commentOn(view, "Delta.");
        dragByItsHandle(view, "Delta.", "End.", { copyModifier });

        expect(blocks(view.state.doc)).toEqual([
          ["paragraph", "Alpha."],
          ["paragraph", "Beta gamma."],
          ["paragraph", "End."],
          ["paragraph", "Delta."],
        ]);
        expect(holdersOf(view.state.doc, delta)).toEqual(["Delta."]);
        expect(markedText(view.state.doc, mark)).toBe("Delta.");
      });
    });
  }

  test("a drag by a block's handle onto the place it stands moves nothing and spends the cut", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const mark = commentOn(view, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      const before = blocks(view.state.doc);
      dragByItsHandle(view, "Delta.", "Delta.");
      expect(blocks(view.state.doc)).toEqual(before);

      caretAtTheEnd(view);
      pasteEvent(view, cut);
      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
      expect(markedText(view.state.doc, mark)).toBe("");
    });
  });

  test("a drag by a block's handle whose block a peer deleted before the drop moves nothing, not the block now where it stood", async () => {
    await withEditor("Alpha.\n\nDelta.\n\nOmega.\n\nEnd.\n", ({ view, ydoc }) => {
      const omega = idOf(view.state.doc, "Omega.");
      const mark = commentOn(view, "Omega.");
      dragByItsHandle(view, "Delta.", "End.", {
        during: () => peerUpdate(ydoc, (fragment) => fragment.delete(1, 1)),
      });

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "Omega."],
        ["paragraph", "End."],
      ]);
      expect(idOf(view.state.doc, "Omega.")).toBe(omega);
      expect(markedText(view.state.doc, mark)).toBe("Omega.");
    });
  });
});

describe("a drop", () => {
  test("a drop from outside the editor of HTML naming block ids and a comment gives its blocks new ids and no mark", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const mark = commentOn(view, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const copied = serializedSelection(view);
      const foreign = closedSlice(view, [paragraph(view, "Foreign words.", "foreign-1")]);
      dropFromOutside(view, { html: copied.html + foreign.html, text: copied.text }, "End.");

      expect(blocks(view.state.doc).slice(-2)).toEqual([
        ["paragraph", "Beta gamma."],
        ["paragraph", "Foreign words."],
      ]);
      expect(holdersOf(view.state.doc, beta)).toEqual(["Beta gamma."]);
      expect(idOf(view.state.doc, "Beta gamma.", 1)).not.toBe(beta);
      expect(holdersOf(view.state.doc, "foreign-1")).toEqual([]);
      expect(markedText(view.state.doc, mark)).toBe("Beta gamma.");
    });
  });

  test("a drop from outside the editor of a cut's HTML without its token takes new ids and spends the cut", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const mark = commentOn(view, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      const token = new RegExp(` ${COPY_TOKEN_ATTR}="[^"]*"`, "g");
      expect(cut.html).toMatch(token);
      const tokenless = cut.html.replaceAll(token, "");
      dropFromOutside(view, { html: tokenless, text: cut.text }, "End.");

      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
      expect(markedText(view.state.doc, mark)).toBe("");

      caretAtTheEnd(view);
      pasteEvent(view, cut);
      expect(blocks(view.state.doc).slice(-2)).toEqual([
        ["paragraph", "Beta gamma."],
        ["paragraph", "Beta gamma."],
      ]);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
      expect(markedText(view.state.doc, mark)).toBe("");
    });
  });

  test("a drag that moves another block after a cut keeps that block's id and comment, and spends the cut", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const delta = idOf(view.state.doc, "Delta.");
      const betaMark = commentOn(view, "Beta gamma.");
      const deltaMark = commentOn(view, "Delta.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      selectBlock(view, "Delta.");
      replayDrag(view, true, () => ({ after: blockOf(view.state.doc, "End.").pos }));

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "End."],
        ["paragraph", "Delta."],
      ]);
      expect(holdersOf(view.state.doc, delta)).toEqual(["Delta."]);
      expect(markedText(view.state.doc, deltaMark)).toBe("Delta.");

      caretAtTheEnd(view);
      pasteEvent(view, cut);
      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
      expect(markedText(view.state.doc, betaMark)).toBe("");
    });
  });

  test("a drag that copies another block after a cut gives the copy a new id and no mark, and spends the cut", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const delta = idOf(view.state.doc, "Delta.");
      const betaMark = commentOn(view, "Beta gamma.");
      const deltaMark = commentOn(view, "Delta.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      selectBlock(view, "Delta.");
      replayDrag(view, false, () => ({ after: blockOf(view.state.doc, "End.").pos }));

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "Delta."],
        ["paragraph", "End."],
        ["paragraph", "Delta."],
      ]);
      expect(holdersOf(view.state.doc, delta)).toEqual(["Delta."]);
      expect(idOf(view.state.doc, "Delta.")).toBe(delta);
      expect(markedText(view.state.doc, deltaMark)).toBe("Delta.");

      caretAtTheEnd(view);
      pasteEvent(view, cut);
      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
      expect(markedText(view.state.doc, betaMark)).toBe("");
    });
  });

  for (const undo of ["local", "shared"] as const) {
    test(`an undo of a drag that moves a block puts it back with its id and comment (${undo} undo)`, async () => {
      await withMarksEditor(
        DOCUMENT,
        ({ view, press }) => {
          const beta = idOf(view.state.doc, "Beta gamma.");
          const mark = commentOn(view, "Beta gamma.");
          selectBlock(view, "Beta gamma.");
          replayDrag(view, true, () => ({ after: blockOf(view.state.doc, "End.").pos }));
          expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);

          withDomGlobals(["getComputedStyle"], () => press("Mod-z"));
          expect(blocks(view.state.doc)).toEqual(BLOCKS);
          expect(holdersOf(view.state.doc, beta)).toEqual(["Beta gamma."]);
          expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
          expect(markedText(view.state.doc, mark)).toBe("Beta gamma.");
        },
        { blockSchema: serverBlockSchema, undo }
      );
    });

    test(`an undo of a drag that copies a block takes the copy alone away (${undo} undo)`, async () => {
      await withMarksEditor(
        DOCUMENT,
        ({ view, press }) => {
          const ids = everyBlock(view.state.doc).map((block) => block.id);
          const mark = commentOn(view, "Beta gamma.");
          selectBlock(view, "Beta gamma.");
          replayDrag(view, false, () => ({ after: blockOf(view.state.doc, "End.").pos }));
          expect(blocks(view.state.doc)).toEqual([...BLOCKS, ["paragraph", "Beta gamma."]]);

          withDomGlobals(["getComputedStyle"], () => press("Mod-z"));
          expect(blocks(view.state.doc)).toEqual(BLOCKS);
          expect(everyBlock(view.state.doc).map((block) => block.id)).toEqual(ids);
          expect(markedText(view.state.doc, mark)).toBe("Beta gamma.");
        },
        { blockSchema: serverBlockSchema, undo }
      );
    });
  }

  test("a drop of files and a cut's HTML that the host takes puts in the pictures alone and spends the cut", async () => {
    await withEditor(DOCUMENT, ({ handle, view }) => {
      const calls = acceptFiles(handle);
      const beta = idOf(view.state.doc, "Beta gamma.");
      const mark = commentOn(view, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      const drop = dropFromOutside(view, cut, "End.", [png()]);

      expect(drop.defaultPrevented).toBe(true);
      expect(calls).toEqual([1]);
      expect(imagesIn(view.state.doc)).toBe(1);
      expect(blocks(view.state.doc).map(([, text]) => text)).toEqual(["Alpha.", "Delta.", "End."]);

      caretAtTheEnd(view);
      pasteEvent(view, cut);
      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
      expect(markedText(view.state.doc, mark)).toBe("");
    });
  });

  test("a drop of files and HTML naming a block's id and comment, with no host for files, puts in the HTML with a new id and no mark", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const mark = commentOn(view, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const copied = serializedSelection(view);
      const foreign = closedSlice(view, [paragraph(view, "Foreign words.", "foreign-1")]);
      dropFromOutside(view, { html: copied.html + foreign.html, text: copied.text }, "End.", [
        png(),
      ]);

      expect(imagesIn(view.state.doc)).toBe(0);
      expect(blocks(view.state.doc)).toEqual([
        ...BLOCKS,
        ["paragraph", "Beta gamma."],
        ["paragraph", "Foreign words."],
      ]);
      expect(holdersOf(view.state.doc, beta)).toEqual(["Beta gamma."]);
      expect(idOf(view.state.doc, "Beta gamma.", 1)).not.toBe(beta);
      expect(holdersOf(view.state.doc, "foreign-1")).toEqual([]);
      expect(markedText(view.state.doc, mark)).toBe("Beta gamma.");
    });
  });
});

describe("a transfer while the build holds blocks it has not drawn", () => {
  test("a cut of a drawn block whose id an undrawn block repeats, pasted, takes a new id and carries the comment no other block holds", async () => {
    let k = "";
    let stored: StoredBlock[] = [];
    await duringAHeldBuild(
      ({ fragment, view }) => {
        k = storedId(fragment, UNDRAWN);
        selectLedgerBlock(view, 1);
        const cut = cutSelection(view);
        caretAfterLedgerLine(view, 0);
        withHTMLElementGlobal(() => pasteEvent(view, cut));
        stored = storedBlocks(fragment);
      },
      {
        seed: (fragment) => {
          childElement(fragment, 1).setAttribute("blockId", storedId(fragment, UNDRAWN));
          commentLedgerWords(fragment, 1);
        },
      }
    );

    expect(stored.map((block) => block.text).slice(0, 3)).toEqual([0, 1, 2].map(ledgerLine));
    expect(stored[1]?.id).not.toBe("");
    expect(stored[1]?.id).not.toBe(k);
    expect(stored.filter((block) => block.id === k).map((block) => block.text)).toEqual([
      ledgerLine(UNDRAWN),
    ]);
    expect(stored[1]?.comments).toEqual([COMMENT]);
  });

  test("a cut of a drawn block no other block holds the id of, pasted before the next batch, keeps its id and its comment", async () => {
    let k = "";
    let stored: StoredBlock[] = [];
    await duringAHeldBuild(
      ({ fragment, view }) => {
        k = storedId(fragment, 1);
        selectLedgerBlock(view, 1);
        const cut = cutSelection(view);
        caretAfterLedgerLine(view, 0);
        withHTMLElementGlobal(() => pasteEvent(view, cut));
        stored = storedBlocks(fragment);
      },
      { seed: (fragment) => commentLedgerWords(fragment, 1) }
    );

    expect(stored.map((block) => block.text).slice(0, 3)).toEqual([0, 1, 2].map(ledgerLine));
    expect(stored[1]?.id).toBe(k);
    expect(stored[1]?.comments).toEqual([COMMENT]);
  });

  test("a cut of a drawn block whose id an undrawn block repeats, pasted once a peer deleted that undrawn block, keeps the id and the comment", async () => {
    let k = "";
    let stored: StoredBlock[] = [];
    await duringAHeldBuild(
      ({ fragment, view, ydoc }) => {
        k = storedId(fragment, 1);
        const third = view.state.doc.resolve(0).posAtIndex(2);
        view.dispatch(view.state.tr.setNodeAttribute(third, "blockId", "set-before-the-cut"));
        selectLedgerBlock(view, 1);
        const cut = cutSelection(view);
        peerUpdate(ydoc, (blocks) => blocks.delete(storedIndex(blocks, ledgerLine(UNDRAWN)), 1));
        caretAfterLedgerLine(view, 0);
        withHTMLElementGlobal(() => pasteEvent(view, cut));
        stored = storedBlocks(fragment);
      },
      {
        seed: (fragment) => {
          childElement(fragment, UNDRAWN).setAttribute("blockId", storedId(fragment, 1));
          commentLedgerWords(fragment, 1);
        },
      }
    );

    expect(stored.map((block) => block.text)).not.toContain(ledgerLine(UNDRAWN));
    expect(stored[1]?.text).toBe(ledgerLine(1));
    expect(stored[1]?.id).toBe(k);
    expect(stored[1]?.comments).toEqual([COMMENT]);
  });

  test("a drop of a cut's HTML, after a peer gave an undrawn block the cut block's id and comment, takes a new id and no mark", async () => {
    let k = "";
    let stored: StoredBlock[] = [];
    await duringAHeldBuild(
      ({ fragment, view, ydoc }) => {
        k = storedId(fragment, 1);
        selectLedgerBlock(view, 1);
        const cut = cutSelection(view);
        peerUpdate(ydoc, (blocks) => {
          const tail = storedIndex(blocks, ledgerLine(UNDRAWN));
          childElement(blocks, tail).setAttribute("blockId", k);
          commentLedgerWords(blocks, tail);
        });
        dropFromOutside(view, cut, ledgerLine(0));
        stored = storedBlocks(fragment);
      },
      { seed: (fragment) => commentLedgerWords(fragment, 1) }
    );

    const dropped = stored[1];
    expect(dropped?.text).toBe(ledgerLine(1));
    expect(dropped?.id).not.toBe("");
    expect(dropped?.id).not.toBe(k);
    expect(dropped?.comments).toEqual([]);
    const tail = stored.find((block) => block.text === ledgerLine(UNDRAWN));
    expect(tail?.id).toBe(k);
    expect(tail?.comments).toEqual([COMMENT]);
  });

  test("a drop from outside the editor of HTML naming an undrawn block's id and comment takes a new id and no mark", async () => {
    let k = "";
    let stored: StoredBlock[] = [];
    await duringAHeldBuild(
      ({ fragment, view }) => {
        k = storedId(fragment, UNDRAWN);
        const { schema } = view.state;
        const mark = schema.marks.proofComment.create({ by: BY, id: COMMENT });
        const copy = schema.nodes.paragraph.create(
          { blockId: k },
          schema.text(LEDGER_WORDS, [mark])
        );
        dropFromOutside(view, closedSlice(view, [copy]), ledgerLine(0));
        stored = storedBlocks(fragment);
      },
      { seed: (fragment) => commentLedgerWords(fragment, UNDRAWN) }
    );

    expect(stored[1]?.text).toBe(LEDGER_WORDS);
    expect(stored[1]?.id).not.toBe("");
    expect(stored[1]?.id).not.toBe(k);
    expect(stored[1]?.comments).toEqual([]);
    const tail = stored.find((block) => block.text === ledgerLine(UNDRAWN));
    expect(tail?.id).toBe(k);
    expect(tail?.comments).toEqual([COMMENT]);
  });

  test("a drag that moves a drawn block whose id an undrawn block repeats gives the moved block a new id", async () => {
    let k = "";
    let stored: StoredBlock[] = [];
    await duringAHeldBuild(
      ({ fragment, view }) => {
        k = storedId(fragment, UNDRAWN);
        selectLedgerBlock(view, 1);
        replayDrag(view, true, () => ({ after: view.state.doc.resolve(0).posAtIndex(3) }));
        stored = storedBlocks(fragment);
      },
      {
        seed: (fragment) =>
          childElement(fragment, 1).setAttribute("blockId", storedId(fragment, UNDRAWN)),
      }
    );

    expect(stored.map((block) => block.text).slice(0, 4)).toEqual([0, 2, 3, 1].map(ledgerLine));
    expect(stored[3]?.id).not.toBe("");
    expect(stored[3]?.id).not.toBe(k);
    expect(stored.filter((block) => block.id === k).map((block) => block.text)).toEqual([
      ledgerLine(UNDRAWN),
    ]);
  });

  test("a plain-text paste of a typed block under a free id keeps it once the build draws the rest", async () => {
    let held: string[] = [];
    let drawn: string[] = [];
    let marked = "";
    let stored: StoredBlock[] = [];
    await duringAHeldBuild(
      ({ view }) => {
        caretAfterLedgerLine(view, 0);
        withHTMLElementGlobal(() =>
          pasteEvent(view, { text: ':::callout{#k9 kind="note" title="T"}\nPasted.\n:::\n' })
        );
        held = holdersOf(view.state.doc, "k9");
      },
      {
        afterwards: ({ fragment, view }) => {
          drawn = holdersOf(view.state.doc, "k9");
          marked = markedText(view.state.doc, COMMENT);
          stored = storedBlocks(fragment);
        },
        blockSchema: serverBlockSchema,
        seed: (fragment) => commentLedgerWords(fragment, UNDRAWN),
      }
    );

    expect(held).toEqual(["Pasted."]);
    expect(drawn).toEqual(["Pasted."]);
    expect(marked).toBe(LEDGER_WORDS);
    expect(stored.filter((block) => block.id === "k9").map((block) => block.text)).toEqual([
      "Pasted.",
    ]);
    expect(
      stored.filter((block) => block.comments.includes(COMMENT)).map((block) => block.text)
    ).toEqual([ledgerLine(UNDRAWN)]);
  });

  test("a plain-text paste of a typed block under an undrawn block's id never takes that id, before or after the build draws that block", async () => {
    let k = "";
    let held: string[] = [];
    let drawn: string[] = [];
    let pasted = "";
    let stored: StoredBlock[] = [];
    await duringAHeldBuild(
      ({ fragment, view }) => {
        k = storedId(fragment, UNDRAWN);
        caretAfterLedgerLine(view, 0);
        withHTMLElementGlobal(() =>
          pasteEvent(view, { text: `:::callout{#${k} kind="note" title="T"}\nPasted.\n:::\n` })
        );
        held = holdersOf(view.state.doc, k);
      },
      {
        afterwards: ({ fragment, view }) => {
          drawn = holdersOf(view.state.doc, k);
          pasted = everyBlock(view.state.doc).find((block) => block.type === "callout")?.id ?? "";
          stored = storedBlocks(fragment);
        },
        blockSchema: serverBlockSchema,
      }
    );

    expect(held).toEqual([]);
    expect(drawn).toEqual([ledgerLine(UNDRAWN)]);
    expect(pasted).not.toBe("");
    expect(pasted).not.toBe(k);
    expect(stored.filter((block) => block.id === k).map((block) => block.text)).toEqual([
      ledgerLine(UNDRAWN),
    ]);
  });

  test("a plain-text paste of a typed block under a free id keeps it after a peer gives an undrawn block that id and the build draws it", async () => {
    let drawn: { id: string; type: string }[] = [];
    let holders: string[] = [];
    let stored: StoredBlock[] = [];
    await duringAHeldBuild(
      ({ view, ydoc }) => {
        caretAfterLedgerLine(view, 0);
        withHTMLElementGlobal(() =>
          pasteEvent(view, { text: ':::callout{#k9 kind="note" title="T"}\nPasted.\n:::\n' })
        );
        peerUpdate(ydoc, (blocks) =>
          childElement(blocks, storedIndex(blocks, ledgerLine(UNDRAWN))).setAttribute(
            "blockId",
            "k9"
          )
        );
      },
      {
        afterwards: ({ fragment, view }) => {
          drawn = everyBlock(view.state.doc)
            .filter((block) => block.type === "callout")
            .map(({ id, type }) => ({ id, type }));
          holders = holdersOf(view.state.doc, "k9");
          stored = storedBlocks(fragment);
        },
        blockSchema: serverBlockSchema,
      }
    );

    expect(drawn).toEqual([{ id: "k9", type: "callout" }]);
    expect(holders).toEqual(["Pasted.", ledgerLine(UNDRAWN)]);
    expect(stored.filter((block) => block.id === "k9").map((block) => block.text)).toEqual([
      "Pasted.",
      ledgerLine(UNDRAWN),
    ]);
  });
});

describe("the sweep's partial rows, read for ids, marks and landing", () => {
  for (const [how, move] of [
    ["copies throughout", false],
    ["begins as a move and is dropped with the copy modifier", true],
  ] as const) {
    test(`a drag of a commented block that ${how}, dropped before its source, gives the copy a new id and no mark, and the source keeps both`, async () => {
      await withEditor(DOCUMENT, ({ view }) => {
        const beta = idOf(view.state.doc, "Beta gamma.");
        const mark = commentOn(view, "Beta gamma.");
        selectBlock(view, "Beta gamma.");
        replayDrag(
          view,
          move,
          () => ({ after: blockOf(view.state.doc, "Alpha.").pos }),
          undefined,
          false
        );

        expect(blocks(view.state.doc)).toEqual([
          ["paragraph", "Alpha."],
          ["paragraph", "Beta gamma."],
          ["paragraph", "Beta gamma."],
          ["paragraph", "Delta."],
          ["paragraph", "End."],
        ]);
        expect(idOf(view.state.doc, "Beta gamma.", 1)).toBe(beta);
        expect(idOf(view.state.doc, "Beta gamma.", 0)).not.toBe(beta);
        expect(markedInBlock(view, "Beta gamma.", 1, mark)).toBe("Beta gamma.");
        expect(markedInBlock(view, "Beta gamma.", 0, mark)).toBe("");
      });
    });
  }

  for (const [how, move] of [
    ["moves throughout", true],
    ["begins with the copy modifier and is dropped without it", false],
  ] as const) {
    test(`a drag of a whole commented block that ${how} moves it with its id and its comment`, async () => {
      await withEditor(DOCUMENT, ({ view }) => {
        const beta = idOf(view.state.doc, "Beta gamma.");
        const mark = commentOn(view, "Beta gamma.");
        selectBlock(view, "Beta gamma.");
        replayDrag(
          view,
          move,
          () => ({ after: blockOf(view.state.doc, "End.").pos }),
          undefined,
          true
        );

        expect(blocks(view.state.doc)).toEqual([
          ["paragraph", "Alpha."],
          ["paragraph", "Delta."],
          ["paragraph", "End."],
          ["paragraph", "Beta gamma."],
        ]);
        expect(holdersOf(view.state.doc, beta)).toEqual(["Beta gamma."]);
        expect(markedText(view.state.doc, mark)).toBe("Beta gamma.");
      });
    });
  }

  test("a drag that moves part of a comment's words leaves the rest its paragraph's id and the comment, and gives the moved words a paragraph with a new id and no mark", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const mark = commentOn(view, "Beta gamma.");
      selectWords(view, "gamma");
      replayDrag(view, true, () => ({ after: blockOf(view.state.doc, "End.").pos }));

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "Beta ."],
        ["paragraph", "Delta."],
        ["paragraph", "End."],
        ["paragraph", "gamma"],
      ]);
      expect(idOf(view.state.doc, "Beta .")).toBe(beta);
      expect(idOf(view.state.doc, "gamma")).not.toBe(beta);
      expect(markedText(view.state.doc, mark)).toBe("Beta .");
    });
  });

  test("a drag that copies a commented block a peer then deleted gives the copy a new id and no mark", async () => {
    await withEditor(DOCUMENT, ({ view, ydoc }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const mark = commentOn(view, "Beta gamma.");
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
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
      expect(markedText(view.state.doc, mark)).toBe("");
    });
  });

  test("a drag of another block by its handle after a cut keeps that block's comment, and the cut pasted after it carries none", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const delta = idOf(view.state.doc, "Delta.");
      const betaMark = commentOn(view, "Beta gamma.");
      const deltaMark = commentOn(view, "Delta.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      dragByItsHandle(view, "Delta.", "End.");
      expect(holdersOf(view.state.doc, delta)).toEqual(["Delta."]);
      expect(markedText(view.state.doc, deltaMark)).toBe("Delta.");

      caretAtTheEnd(view);
      pasteEvent(view, cut);
      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
      expect(markedText(view.state.doc, betaMark)).toBe("");
    });
  });

  for (const undo of ["local", "shared"] as const) {
    test(`a drag of a commented block by its handle keeps its id and comment through an undo and a redo of the move (${undo} undo)`, async () => {
      await withMarksEditor(
        DOCUMENT,
        ({ view, press }) => {
          const delta = idOf(view.state.doc, "Delta.");
          const mark = commentOn(view, "Delta.");
          dragByItsHandle(view, "Delta.", "End.");
          const moved: [string, string][] = [
            ["paragraph", "Alpha."],
            ["paragraph", "Beta gamma."],
            ["paragraph", "End."],
            ["paragraph", "Delta."],
          ];
          expect(blocks(view.state.doc)).toEqual(moved);
          expect(markedText(view.state.doc, mark)).toBe("Delta.");

          withDomGlobals(["getComputedStyle"], () => press("Mod-z"));
          expect(blocks(view.state.doc)).toEqual(BLOCKS);
          expect(holdersOf(view.state.doc, delta)).toEqual(["Delta."]);
          expect(markedText(view.state.doc, mark)).toBe("Delta.");

          withDomGlobals(["getComputedStyle"], () => press("Mod-Shift-z"));
          expect(blocks(view.state.doc)).toEqual(moved);
          expect(holdersOf(view.state.doc, delta)).toEqual(["Delta."]);
          expect(markedText(view.state.doc, mark)).toBe("Delta.");
        },
        { blockSchema: serverBlockSchema, undo }
      );
    });
  }

  test("a drop from outside the editor at a table cell while two cells are selected makes one insertion, with a new id and no mark, and leaves both selected cells as they were", async () => {
    await withEditor(CELLS_TO_DROP_ON, ({ view }) => {
      const before = ["alpha", "bee words"].map((text) => cellIds(view, text));
      const at = endOfText(view.state.doc, "bee words");
      const mark = comment(view, "bee words", BY, "", { from: at - 9, to: at }).id as string;
      selectRange(view, at - 9, at);
      const copied = serializedSelection(view);
      const { doc } = view.state;
      selectCells(view, cellHolding(doc, "alpha"), cellHolding(doc, "bee words"));
      const dataTransfer = new window.DataTransfer();
      dataTransfer.setData("text/html", copied.html);
      dataTransfer.setData("text/plain", copied.text);
      const alpha = endOfText(view.state.doc, "alpha");
      const $alpha = view.state.doc.resolve(alpha);
      const { clientY } = pointerBelow(view, $alpha.before());
      withHTMLElementGlobal(() =>
        drag(view, "drop", dataTransfer, { inside: -1, pos: alpha }, clientY)
      );

      expect(tableRows(view.state.doc)).toEqual([
        ["table_header:Left", "table_header:Right", "table_header:"],
        ["table_cell:alpha", "table_cell:bee words", "table_cell:bee words"],
      ]);
      const cells = view.state.doc
        .child(1)
        .child(1)
        .children.map((cell) => ({
          cell: cell.attrs.blockId,
          marked: markedText(cell, mark),
          paragraph: cell.firstChild?.attrs.blockId,
          text: cell.textContent,
        }));
      expect(cells.filter(({ cell }) => cell === before[0]?.cell)).toEqual([
        { ...before[0], marked: "", text: "alpha" },
      ]);
      expect(cells.filter(({ cell }) => cell === before[1]?.cell)).toEqual([
        { ...before[1], marked: "bee words", text: "bee words" },
      ]);
      const dropped = cells.filter(
        ({ cell }) => cell !== before[0]?.cell && cell !== before[1]?.cell
      );
      expect(dropped.map(({ marked, text }) => ({ marked, text }))).toEqual([
        { marked: "", text: "bee words" },
      ]);
      expect(typeof dropped[0]?.paragraph).toBe("string");
      expect(before.map(({ paragraph }) => paragraph)).not.toContain(dropped[0]?.paragraph);
    });
  });

  test("a drag of the document's own image with file data moves it once, takes no file, and gives the paragraph made for it a new id", async () => {
    await withEditor("Before ![x](https://example.com/a.png)\n\nOther\n", ({ handle, view }) => {
      const calls = acceptFiles(handle);
      const ids = everyBlock(view.state.doc).map((block) => block.id);
      let image = -1;
      view.state.doc.descendants((node, pos) => {
        if (node.type.name === "image") image = pos;
      });
      view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, image)));
      const dataTransfer = new window.DataTransfer();
      withHTMLElementGlobal(() =>
        drag(view, "dragstart", dataTransfer, { inside: image, pos: image })
      );
      expect(view.dragging).not.toBeNull();
      dataTransfer.items.add(png());
      const other = blockOf(view.state.doc, "Other");
      const { clientY } = pointerBelow(view, other.pos);
      const end = other.pos + other.node.nodeSize - 1;
      const drop = withHTMLElementGlobal(() =>
        drag(view, "drop", dataTransfer, { inside: -1, pos: end }, clientY)
      );

      expect(drop.defaultPrevented).toBe(true);
      expect(calls).toEqual([]);
      expect(imagesIn(view.state.doc)).toBe(1);
      expect(view.state.doc.childCount).toBe(3);
      expect(view.state.doc.child(0).childCount).toBe(1);
      expect(view.state.doc.child(2).firstChild?.type.name).toBe("image");
      const after = everyBlock(view.state.doc).map((block) => block.id);
      expect(after.slice(0, 2)).toEqual(ids);
      expect(after).toHaveLength(3);
      expect(ids).not.toContain(after[2]);
    });
  });

  test("a cut pasted without Shift during a composition, Shift pressed before it ends, keeps the cut's id and its comment", async () => {
    await withEditor(DOCUMENT, async ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const mark = commentOn(view, "Beta gamma.");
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
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
      expect(markedText(view.state.doc, mark)).toBe("Beta gamma.");
    });
  });

  test("a cut pasted during a composition goes in at a teardown with its id and comment, in the editor and the Yjs document, and the composition's end then pastes nothing", async () => {
    await withEditor(DOCUMENT, async ({ view, ydoc }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const mark = commentOn(view, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const clipboard = cutSelection(view);
      caretAtEndOf(view, "End.");
      inputOf(view).composing = true;
      offerToTheDomHandlers(view, clipboardPasteEvent(clipboard));
      let saved: [string, string][] = [];
      let savedMark = "";
      let stored: StoredBlock[] = [];
      await saveInputBeforeTeardown(view, async () => {
        saved = blocks(view.state.doc);
        savedMark = markedText(view.state.doc, mark);
        stored = storedBlocks(ydoc.getXmlFragment("prosemirror"));
      });

      const pasted: [string, string][] = [
        ["paragraph", "Alpha."],
        ["paragraph", "Delta."],
        ["paragraph", "End."],
        ["paragraph", "Beta gamma."],
      ];
      expect(saved).toEqual(pasted);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
      expect(savedMark).toBe("Beta gamma.");
      expect(stored.at(-1)).toEqual({ comments: [mark], id: beta, text: "Beta gamma." });

      await endTheCompositionAndItsWait(view);
      expect(blocks(view.state.doc)).toEqual(pasted);
    });
  });

  test("a Shift paste of a cut's HTML alone during a composition goes in by HTML's rules, the cut's block keeping its id and comment", async () => {
    await withEditor(DOCUMENT, async ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const mark = commentOn(view, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const clipboard = cutSelection(view);
      caretAtEndOf(view, "End.");
      inputOf(view).composing = true;
      inputOf(view).shiftKey = true;
      inputOf(view).lastKeyCode = 86;
      offerToTheDomHandlers(view, clipboardPasteEvent({ html: clipboard.html }));
      inputOf(view).shiftKey = false;
      await endTheComposition(view);

      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
      expect(markedText(view.state.doc, mark)).toBe("Beta gamma.");
    });
  });

  test("a grid paste of cut cells during a composition keeps their paragraphs' ids, and the comment in the cell whose words it covered alone", async () => {
    await withEditor("| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |\n", async ({ view }) => {
      const cut = ["A1", "A2"].map((text) => cellIds(view, text).paragraph);
      const at = endOfText(view.state.doc, "A1");
      const mark = comment(view, "A1", BY, "", { from: at - 2, to: at }).id as string;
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
      expect([0, 1].map((column) => (row ? markedText(row.child(column), mark) : null))).toEqual([
        "A1",
        "",
      ]);
    });
  });

  test("a paste with no clipboard data, caught, keeps the cut's id and comment, and a later paste of the same cut carries neither", async () => {
    await withEditor("Alpha.\n\nBeta *gamma*.\n\nEnd.\n", async ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const mark = commentOn(view, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const clipboard = cutSelection(view);
      caretAtEndOf(view, "End.");
      const before = view.state.doc;
      view.dispatchEvent(new window.Event("paste"));
      theCatch(view).innerHTML = clipboard.html;
      await until("the captured paste lands", () => !view.state.doc.eq(before));

      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
      expect(markedText(view.state.doc, mark)).toBe("Beta gamma.");
      caretAtTheEnd(view);
      pasteEvent(view, clipboard);
      expect(idOf(view.state.doc, "Beta gamma.", 1)).not.toBe(beta);
      expect(markedInBlock(view, "Beta gamma.", 1, mark)).toBe("");
    });
  });
});

describe("a paste during a composition on Android", () => {
  test("its rows pass where the editor's modules load under an Android user agent, in a child run of bun test", async () => {
    const child = Bun.spawn(
      [
        process.execPath,
        "test",
        "--timeout",
        "47000",
        "--preload",
        "@legion/test-fixtures/row-deadline",
        "--preload",
        "./tests/android-user-agent.ts",
        "./tests/android-composition-paste.rows.ts",
      ],
      { cwd: join(import.meta.dir, ".."), stderr: "pipe", stdout: "pipe" }
    );
    const [out, err, exit] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    const report = `${out}${err}`;

    expect(exit, report).toBe(0);
    expect(report).toContain(
      "(pass) a paste during a composition on Android > the editor's modules loaded under an Android user agent"
    );
    expect(report).toContain(
      "(pass) a paste during a composition on Android > a paste of a cut during a composition goes in at once and moves the cut's block with its id and comment"
    );
    expect(report).toContain(
      "(pass) a paste during a composition on Android > a Shift paste of both formats during a composition goes in at once as its Markdown, with the id it writes"
    );
    expect(report).toMatch(/\b3 pass\b/);
    expect(report).toMatch(/\b0 fail\b/);
  });
});
