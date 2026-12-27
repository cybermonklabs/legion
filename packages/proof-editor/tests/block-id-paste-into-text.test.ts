import { describe, expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import {
  BY,
  caretAtEndOf,
  everyBlock,
  holdersOf,
  idOf,
  selectRange,
  startOfWords,
  withEditor,
} from "./block-id-paste-fixture";
import { blocks } from "./block-schema-fixture";
import { markedText } from "./mark-text";
import { copySelection, pasteEvent, placeCaret, withHTMLElementGlobal } from "./paste";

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
