import { describe, expect, test } from "bun:test";
import {
  blockOf,
  DOCUMENT,
  expectEachIdOnce,
  holdersOf,
  idOf,
  selectBlock,
  startOfWords,
  withEditor,
} from "./block-id-paste-fixture";
import { blocks } from "./block-schema-fixture";
import { copySelection, pasteEvent, placeCaret } from "./paste";

describe("a delete that the view API marks as a cut", () => {
  test("a delete marked as a cut, after a copy of a block an earlier delete removed, gives the pasted copy a new id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const copy = copySelection(view);
      const copied = blockOf(view.state.doc, "Beta gamma.");
      view.dispatch(view.state.tr.delete(copied.pos, copied.pos + copied.node.nodeSize));
      const cut = blockOf(view.state.doc, "Delta.");
      view.dispatch(
        view.state.tr.delete(cut.pos, cut.pos + cut.node.nodeSize).setMeta("uiEvent", "cut")
      );
      expect(blocks(view.state.doc).map(([, text]) => text)).toEqual(["Alpha.", "End."]);
      placeCaret(view, startOfWords(view.state.doc, "End."));
      pasteEvent(view, copy);

      expect(blocks(view.state.doc).map(([, text]) => text)).toEqual([
        "Alpha.",
        "Beta gamma.",
        "End.",
      ]);
      expect(idOf(view.state.doc, "Beta gamma.")).not.toBe(beta);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
      expectEachIdOnce(view.state.doc);
    });
  });
});
