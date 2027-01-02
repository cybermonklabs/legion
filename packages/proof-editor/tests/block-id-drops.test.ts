import { describe, expect, test } from "bun:test";
import { NodeSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import type * as Y from "yjs";
import { COPY_TOKEN_ATTR } from "../src/clipboard-html";
import type { ProofEditorHandle } from "../src/lib";
import {
  BLOCKS,
  BY,
  blockOf,
  caretAtEndOf,
  caretAtTheEnd,
  cellIds,
  childElement,
  closedSlice,
  commentOn,
  DOCUMENT,
  dragByHandle,
  dropFromOutside,
  everyBlock,
  expectEachIdOnce,
  giveInlineId,
  holdersOf,
  idOf,
  imagesIn,
  inlineHtml,
  paragraph,
  peerUpdate,
  selectBlock,
  selectRange,
  selectWords,
  withEditor,
} from "./block-id-paste-fixture";
import { blocks, serverBlockSchema } from "./block-schema-fixture";
import { markedText } from "./mark-text";
import { withMarksEditor } from "./marks-editor";
import {
  cellHolding,
  cutSelection,
  drag,
  endOfText,
  pasteEvent,
  pointerBelow,
  replayDrag,
  selectCells,
  serializedSelection,
  tableRows,
  withDomGlobals,
  withHTMLElementGlobal,
} from "./paste";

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

function markedInBlock(view: EditorView, text: string, nth: number, id: string): string {
  return markedText(blockOf(view.state.doc, text, nth).node, id);
}

function png(): File {
  return new window.File(["png"], "shot.png", { type: "image/png" });
}

function acceptFiles(handle: ProofEditorHandle): number[] {
  const calls: number[] = [];
  handle.setInsertHost({
    menus: true,
    receiveFiles: (insertions) => calls.push(insertions.length),
  });
  return calls;
}

const CELLS_TO_DROP_ON = "Words.\n\n| Left | Right |\n| --- | --- |\n| alpha | bee words |\n";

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
        dragByHandle(view, "Delta.", "End.", { copyModifier });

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
      dragByHandle(view, "Delta.", "Delta.");
      expect(blocks(view.state.doc)).toEqual(before);

      caretAtTheEnd(view);
      pasteEvent(view, cut);
      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
      expect(markedText(view.state.doc, mark)).toBe("Beta gamma.");
    });
  });

  test("a drag by a block's handle whose block a peer deleted before the drop moves nothing, not the block now where it stood", async () => {
    await withEditor("Alpha.\n\nDelta.\n\nOmega.\n\nEnd.\n", ({ view, ydoc }) => {
      const omega = idOf(view.state.doc, "Omega.");
      const mark = commentOn(view, "Omega.");
      dragByHandle(view, "Delta.", "End.", {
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
  for (const withFiles of [false, true]) {
    test(`a drop from outside the editor of ${withFiles ? "files and " : ""}HTML naming block ids and a comment${withFiles ? ", with no host for files," : ""} gives its blocks new ids and no mark`, async () => {
      await withEditor(DOCUMENT, ({ view }) => {
        const beta = idOf(view.state.doc, "Beta gamma.");
        const mark = commentOn(view, "Beta gamma.");
        selectBlock(view, "Beta gamma.");
        const copied = serializedSelection(view);
        const foreign = closedSlice(view, [paragraph(view, "Foreign words.", "foreign-1")]);
        dropFromOutside(
          view,
          { html: copied.html + foreign.html, text: copied.text },
          "End.",
          withFiles ? [png()] : []
        );

        expect(imagesIn(view.state.doc)).toEqual([]);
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
  }

  test("a drop from outside the editor of a cut's HTML without its token takes new ids and no mark and spends the cut, and the cut pasted next takes a new id and the comment", async () => {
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
      expect(markedInBlock(view, "Beta gamma.", 0, mark)).toBe("");
      expect(markedInBlock(view, "Beta gamma.", 1, mark)).toBe("Beta gamma.");
    });
  });

  test("a drag that moves another block after a cut keeps that block's id and comment, and spends the cut's id alone", async () => {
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
      expect(markedText(view.state.doc, betaMark)).toBe("Beta gamma.");
    });
  });

  test("a drag that copies another block after a cut gives the copy a new id and no mark, and spends the cut's id alone", async () => {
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
      expect(markedText(view.state.doc, betaMark)).toBe("Beta gamma.");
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
      expect(imagesIn(view.state.doc)).toHaveLength(1);
      expect(blocks(view.state.doc).map(([, text]) => text)).toEqual(["Alpha.", "Delta.", "End."]);

      caretAtTheEnd(view);
      pasteEvent(view, cut);
      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
      expect(markedText(view.state.doc, mark)).toBe("Beta gamma.");
    });
  });
});

describe("the ids a local drop carries", () => {
  test("a copy drag of a quote whose inline node holds a paragraph's id drops a copy whose inline node holds no id", async () => {
    await withEditor("> Q words.\n\nP words.\n\nB words.\n", ({ view, ydoc }) => {
      const k = idOf(view.state.doc, "P words.");
      const quote = idOf(view.state.doc, "Q words.");
      giveInlineId(ydoc, [0, 0], k);
      expect(inlineHtml(view.state.doc)).toEqual([["X", k]]);
      view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, 0)));
      replayDrag(view, false, () => ({ after: blockOf(view.state.doc, "B words.").pos }));

      expect(blocks(view.state.doc).map(([type]) => type)).toEqual([
        "blockquote",
        "paragraph",
        "paragraph",
        "blockquote",
      ]);
      expect(inlineHtml(view.state.doc)).toEqual([
        ["X", k],
        ["X", null],
      ]);
      expect(view.state.doc.child(0).attrs.blockId).toBe(quote);
      expect(view.state.doc.child(3).attrs.blockId).not.toBe(quote);
      expect(holdersOf(view.state.doc, k)).toEqual(["P words."]);
      expectEachIdOnce(view.state.doc);
    });
  });

  test("a move drag of a quote whose inline node holds a paragraph's id moves the quote with its id and its inline node with none", async () => {
    await withEditor("P words.\n\n> Q words.\n\nB words.\n", ({ view, ydoc }) => {
      const k = idOf(view.state.doc, "P words.");
      giveInlineId(ydoc, [1, 0], k);
      expect(inlineHtml(view.state.doc)).toEqual([["X", k]]);
      const quote = view.state.doc.child(1).attrs.blockId;
      const at = view.state.doc.child(0).nodeSize;
      view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, at)));
      replayDrag(view, true, () => ({ after: 0, pointer: 0 }));

      expect(blocks(view.state.doc).map(([type]) => type)).toEqual([
        "blockquote",
        "paragraph",
        "paragraph",
      ]);
      expect(view.state.doc.child(0).attrs.blockId).toBe(quote);
      expect(inlineHtml(view.state.doc)).toEqual([["X", null]]);
      expect(holdersOf(view.state.doc, k)).toEqual(["P words."]);
      expectEachIdOnce(view.state.doc);
    });
  });
});

describe("the ids, marks and landing of a drag or a drop", () => {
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

  test("a drag of a whole commented block that begins with the copy modifier and is dropped without it moves it with its id and its comment", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const mark = commentOn(view, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      replayDrag(
        view,
        false,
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
      expect(imagesIn(view.state.doc)).toHaveLength(1);
      expect(view.state.doc.childCount).toBe(3);
      expect(view.state.doc.child(0).childCount).toBe(1);
      expect(view.state.doc.child(2).firstChild?.type.name).toBe("image");
      const after = everyBlock(view.state.doc).map((block) => block.id);
      expect(after.slice(0, 2)).toEqual(ids);
      expect(after).toHaveLength(3);
      expect(ids).not.toContain(after[2]);
    });
  });
});
