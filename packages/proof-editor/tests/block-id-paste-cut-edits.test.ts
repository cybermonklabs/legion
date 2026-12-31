import { describe, expect, test } from "bun:test";
import { AllSelection } from "@milkdown/kit/prose/state";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import {
  BLOCKS,
  BY,
  blockOf,
  CALLOUT,
  caretAtTheEnd,
  cellIds,
  commentOn,
  DOCUMENT,
  dragByHandle,
  holdersOf,
  idOf,
  peerUpdate,
  selectBlock,
  selectRange,
  withEditor,
} from "./block-id-paste-fixture";
import { blocks, serverBlockSchema } from "./block-schema-fixture";
import { markedText } from "./mark-text";
import { withMarksEditor } from "./marks-editor";
import {
  cellHolding,
  cutSelection,
  pasteEvent,
  replayDrag,
  selectCells,
  withDomGlobals,
  withHTMLElementGlobal,
} from "./paste";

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

  test("a cut of the whole document pasted over a block's text after an undo gives the pasted blocks new ids", async () => {
    await withEditor("A\n\nB\n", ({ view, press }) => {
      const a = idOf(view.state.doc, "A");
      const b = idOf(view.state.doc, "B");
      view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
      const cut = cutSelection(view);
      press("Mod-z");
      expect(holdersOf(view.state.doc, a)).toEqual(["A"]);
      expect(holdersOf(view.state.doc, b)).toEqual(["B"]);
      selectRange(view, 4, 5);
      pasteEvent(view, cut);

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "A"],
        ["paragraph", "A"],
        ["paragraph", "B"],
      ]);
      expect(holdersOf(view.state.doc, a)).toEqual(["A"]);
      expect(holdersOf(view.state.doc, b)).toEqual([]);
    });
  });

  test("a drag that moves a block keeps its id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const mark = commentOn(view, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      replayDrag(view, true, () => ({ after: blockOf(view.state.doc, "End.").pos }));

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "Delta."],
        ["paragraph", "End."],
        ["paragraph", "Beta gamma."],
      ]);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
      expect(holdersOf(view.state.doc, beta)).toEqual(["Beta gamma."]);
      expect(markedText(view.state.doc, mark)).toBe("Beta gamma.");
    });
  });

  test("a drag of another block by its handle spends the cut", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const delta = idOf(view.state.doc, "Delta.");
      const betaMark = commentOn(view, "Beta gamma.");
      const deltaMark = commentOn(view, "Delta.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      dragByHandle(view, "Delta.", "End.");
      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "End."],
        ["paragraph", "Delta."],
      ]);
      expect(idOf(view.state.doc, "Delta.")).toBe(delta);
      expect(holdersOf(view.state.doc, delta)).toEqual(["Delta."]);
      expect(markedText(view.state.doc, deltaMark)).toBe("Delta.");

      caretAtTheEnd(view);
      pasteEvent(view, cut);
      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(idOf(view.state.doc, "Beta gamma.")).not.toBe(beta);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
      expect(markedText(view.state.doc, betaMark)).toBe("Beta gamma.");
    });
  });

  for (const undo of ["local", "shared"] as const) {
    test(`a drag of a block by its handle with no cut keeps its id, through an undo and a redo of the move (${undo} undo)`, async () => {
      await withMarksEditor(
        DOCUMENT,
        ({ view, press }) => {
          const delta = idOf(view.state.doc, "Delta.");
          const mark = commentOn(view, "Delta.");
          dragByHandle(view, "Delta.", "End.");
          const moved: [string, string][] = [
            ["paragraph", "Alpha."],
            ["paragraph", "Beta gamma."],
            ["paragraph", "End."],
            ["paragraph", "Delta."],
          ];
          expect(blocks(view.state.doc)).toEqual(moved);
          expect(holdersOf(view.state.doc, delta)).toEqual(["Delta."]);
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

  test("a drag that copies a block a peer deleted gives the copy a new id", async () => {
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
      expect(idOf(view.state.doc, "Beta gamma.")).not.toBe(beta);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
      expect(markedText(view.state.doc, mark)).toBe("");
    });
  });
});
