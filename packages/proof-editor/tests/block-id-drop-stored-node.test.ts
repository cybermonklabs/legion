import { describe, expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { blockOf, caretAtEndOf, everyBlock, withEditor } from "./block-id-paste-fixture";
import { drag, pointerBelow, withHTMLElementGlobal } from "./paste";

function imagesIn(doc: ProseMirrorNode): number[] {
  const holders: number[] = [];
  doc.forEach((block, _offset, index) => {
    block.descendants((node) => {
      if (node.type.name === "image") holders.push(index);
    });
  });
  return holders;
}

describe("a drop of the editor's own drag that stored a node", () => {
  test("a drag of an image away from the caret moves the image its dragstart stored, and the paragraphs it left and passed keep their ids", async () => {
    await withEditor("Before ![x](https://example.com/a.png)\n\nOther\n", ({ view }) => {
      const ids = everyBlock(view.state.doc).map((block) => block.id);
      caretAtEndOf(view, "Other");
      const image = view.dom.querySelector("img");
      if (image === null) throw new Error("the editor draws no image");
      const dataTransfer = new window.DataTransfer();
      const start = new window.DragEvent("dragstart", { bubbles: true, cancelable: true });
      Object.defineProperty(start, "dataTransfer", { value: dataTransfer });
      withHTMLElementGlobal(() => image.dispatchEvent(start));
      expect(view.dragging?.move).toBe(true);
      expect(view.state.selection.empty).toBe(true);
      const other = blockOf(view.state.doc, "Other");
      const { clientY } = pointerBelow(view, other.pos);
      const end = other.pos + other.node.nodeSize - 1;
      const drop = withHTMLElementGlobal(() =>
        drag(view, "drop", dataTransfer, { inside: -1, pos: end }, clientY)
      );

      expect(drop.defaultPrevented).toBe(true);
      expect(imagesIn(view.state.doc)).toEqual([2]);
      expect(view.state.doc.child(0).childCount).toBe(1);
      expect(view.state.doc.child(0).textContent).toBe("Before ");
      const after = everyBlock(view.state.doc).map((block) => block.id);
      expect(after.slice(0, 2)).toEqual(ids);
      expect(after).toHaveLength(3);
      expect(ids).not.toContain(after[2]);
    });
  });
});
