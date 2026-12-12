import { expect, mock, test } from "bun:test";
import { Schema } from "@milkdown/kit/prose/model";
import { EditorState } from "@milkdown/kit/prose/state";
import { createPlacementReader } from "../src/editor-placements";
import { OUTLINE_HIDDEN_ATTR } from "../src/fold-anchor";
import { withDomWindow } from "./dom-window";

const schema = new Schema({
  nodes: {
    doc: { content: "paragraph+" },
    paragraph: { attrs: { blockId: { default: null } }, content: "text*" },
    text: {},
  },
  marks: { proofComment: { attrs: { id: {} } }, dispatchAsk: { attrs: { id: {} } } },
});

function fixture(window: Window, blocks: number) {
  const noted = schema.marks.proofComment.create({ id: "below" });
  const paragraph = (index: number) =>
    schema.node(
      "paragraph",
      { blockId: `b${index}` },
      schema.text("Words", index === blocks - 1 ? [noted] : [])
    );
  let state = EditorState.create({
    doc: schema.node(
      "doc",
      null,
      Array.from({ length: blocks }, (_, i) => paragraph(i))
    ),
  });
  const root = window.document.createElement("div");
  const markRoot = window.document.createElement("div");
  markRoot.append(root);
  let width = 240;
  let reads = 0;
  let visits = 0;
  let indexVisits = 0;
  const heights = Array<number>(blocks).fill(20);
  const tops = new Map<string, { top: number; height: number }>();
  let totalHeight = 0;
  function layout() {
    totalHeight = 0;
    Array.from(root.children).forEach((block, index) => {
      const height = heights[index];
      tops.set(block.getAttribute("data-block-id") ?? "", { top: totalHeight, height });
      totalHeight += height;
    });
  }
  function rect(top: number, height: number) {
    return { top, height, bottom: top + height, width } as DOMRect;
  }
  markRoot.getBoundingClientRect = () => {
    reads++;
    return rect(0, 0);
  };
  root.getBoundingClientRect = () => {
    reads++;
    return rect(0, totalHeight);
  };
  function createBlock(id: string) {
    const block = window.document.createElement("p");
    block.dataset.blockId = id;
    block.getBoundingClientRect = () => {
      reads++;
      const placement = tops.get(id);
      if (!placement) throw new Error(`no layout for ${id}`);
      return rect(placement.top, placement.height);
    };
    if (id === `b${blocks - 1}`) {
      const mark = window.document.createElement("span");
      mark.dataset.id = "below";
      mark.getBoundingClientRect = () => {
        reads++;
        return rect((tops.get(id)?.top ?? 0) + 3, 10);
      };
      block.append(mark);
    }
    return block;
  }
  const elements = Array.from({ length: blocks }, (_, index) => createBlock(`b${index}`));
  root.append(...elements);
  layout();
  const view = {
    dom: root,
    get state() {
      return state;
    },
    nodeDOM(pos: number) {
      return root.children.item(state.doc.resolve(pos).index());
    },
  };
  const reader = createPlacementReader(
    () => {
      visits++;
    },
    () => {
      indexVisits++;
    }
  );
  return {
    read: () => reader.read(view, markRoot),
    /** What a reader that never read this editor before measures now: every block. */
    readAfresh: () => createPlacementReader().read(view, markRoot),
    counts: () => ({ reads, visits, indexVisits }),
    clear: () => {
      reads = 0;
      visits = 0;
      indexVisits = 0;
    },
    insertText(index: number, remote = false) {
      const pos = state.doc.resolve(0).posAtIndex(index) + 1;
      const edit = state.tr.insertText("x", pos);
      const tr = remote ? state.tr.replaceWith(0, state.doc.content.size, edit.doc.content) : edit;
      state = state.apply(tr);
      reader.note(tr);
    },
    insertBlock(index: number, remote = false) {
      const pos = state.doc.resolve(0).posAtIndex(index);
      const insert = state.tr.insert(pos, paragraph(blocks));
      const tr = remote
        ? state.tr.replaceWith(0, state.doc.content.size, insert.doc.content)
        : insert;
      state = state.apply(tr);
      root.children.item(index)?.before(createBlock(`b${blocks}`));
      heights.splice(index, 0, 20);
      layout();
      reader.note(tr);
    },
    wrap(index: number) {
      heights[index] = 40;
      layout();
    },
    resize(index: number) {
      width = 120;
      heights[index] = 60;
      layout();
    },
    /** Folds blocks `from` to `to`, `to` left out, as an outline fold hides them: each a box of
     *  no height where its fold closes. */
    fold(from: number, to: number) {
      for (let index = from; index < to; index++) {
        heights[index] = 0;
        root.children.item(index)?.setAttribute(OUTLINE_HIDDEN_ATTR, "");
      }
      layout();
    },
    /** Opens every fold, each block it hid at its 20 px again, as a change inside a fold does. */
    unfold() {
      Array.from(root.children).forEach((block, index) => {
        if (!block.hasAttribute(OUTLINE_HIDDEN_ATTR)) return;
        block.removeAttribute(OUTLINE_HIDDEN_ATTR);
        heights[index] = 20;
      });
      layout();
    },
  };
}

test.each(["local edit", "remote replacement"] as const)(
  "one character in 10,000 blocks measures only the changed block and boundary: %s",
  async (change) => {
    await withDomWindow((window) => {
      const document = fixture(window as unknown as Window, 10_000);
      const before = document.read();
      expect(before.blocks.size).toBe(10_000);
      const below = before.marks.get("below");
      expect(below).toEqual({ pos: 69_994, top: 199_983 });
      document.clear();
      document.insertText(4_999, change === "remote replacement");
      const after = document.read();
      expect(after.marks.get("below")).toEqual({ pos: 69_995, top: 199_983 });
      expect(after.blocks.get("b9999")).toEqual({ pos: 69_994, top: 199_980 });
      expect(before.blocks.get("b9999")).toEqual({ pos: 69_993, top: 199_980 });
      expect(after.layout).toBe(before.layout);
      const counts = document.counts();
      expect(counts.visits).toBeGreaterThan(0);
      expect(counts.visits).toBeLessThanOrEqual(4);
      expect(counts.reads).toBeLessThanOrEqual(6);
      expect(counts.indexVisits).toBeGreaterThan(0);
      expect(counts.indexVisits).toBeLessThanOrEqual(3);
    });
  }
);

test("an untouched block and its comment move after an insert, line wrap, and resize above them, and only the first read and the resize's read every block", async () => {
  await withDomWindow((window) => {
    const document = fixture(window as unknown as Window, 3);
    let placements = document.read();
    expect(placements.marks.get("below")).toEqual({ pos: 15, top: 43 });
    expect(placements.blocks.get("b2")).toEqual({ pos: 14, top: 40 });
    expect(placements.readEveryBlock).toBe(true);
    const initialLayout = placements.layout;
    document.insertBlock(1);
    placements = document.read();
    expect(placements.marks.get("below")).toEqual({ pos: 22, top: 63 });
    expect(placements.blocks.get("b2")).toEqual({ pos: 21, top: 60 });
    expect(placements.readEveryBlock).toBe(false);
    expect(placements.layout).not.toBe(initialLayout);
    const insertedLayout = placements.layout;
    document.insertText(1);
    document.wrap(1);
    placements = document.read();
    expect(placements.marks.get("below")).toEqual({ pos: 23, top: 83 });
    expect(placements.blocks.get("b2")).toEqual({ pos: 22, top: 80 });
    expect(placements.readEveryBlock).toBe(false);
    expect(placements.layout).not.toBe(insertedLayout);
    const wrappedLayout = placements.layout;
    document.resize(1);
    placements = document.read();
    expect(placements.marks.get("below")).toEqual({ pos: 23, top: 103 });
    expect(placements.blocks.get("b2")).toEqual({ pos: 22, top: 100 });
    expect(placements.readEveryBlock).toBe(true);
    expect(placements.layout).not.toBe(wrappedLayout);
    expect(document.read().readEveryBlock).toBe(false);
  });
});

// A change's read measures the blocks it touched and moves the blocks below them by the
// boundary's shift. Another reader's change in a fold opens that fold in the same transaction
// (`outliner-folds.ts`), so the blocks it hid take their height in the same frame, above and below
// the new block, and only a read of every block places them.
test("a peer's block inserted in a folded section, which opens the fold, places every block as a fresh read does", async () => {
  await withDomWindow((window) => {
    const document = fixture(window as unknown as Window, 8);
    document.fold(2, 5);
    document.read();
    document.insertBlock(3, true);
    document.unfold();
    const placements = document.read();
    const fresh = document.readAfresh();
    expect([...placements.blocks]).toEqual([...fresh.blocks]);
    expect([...placements.marks]).toEqual([...fresh.marks]);
    expect(placements.readEveryBlock).toBe(true);
  });
});

// An image, a diagram or a font can resize a block that no transaction touched, in the frame of
// an edit. Above the edit, the edited block no longer stands where it did; below it, the last
// block's bottom moves by more than the boundary does.
test.each([
  ["above", 5, 1],
  ["below", 1, 5],
] as const)(
  "a block that grows %s an edit in its frame places every block as a fresh read does",
  async (_, edited, grown) => {
    await withDomWindow((window) => {
      const document = fixture(window as unknown as Window, 8);
      document.read();
      document.insertText(edited);
      document.wrap(grown);
      const placements = document.read();
      const fresh = document.readAfresh();
      expect([...placements.blocks]).toEqual([...fresh.blocks]);
      expect([...placements.marks]).toEqual([...fresh.marks]);
      expect(placements.readEveryBlock).toBe(true);
    });
  }
);

test("a reader holds 64 changes made with no read between, and past them its next read measures every block", async () => {
  await withDomWindow((window) => {
    const document = fixture(window as unknown as Window, 100);
    document.read();
    document.clear();
    for (let change = 0; change < 64; change++) document.insertText(10);
    document.read();
    expect(document.counts().visits).toBeGreaterThan(0);
    expect(document.counts().visits).toBeLessThanOrEqual(4);
    document.clear();
    // Past 64 the reader drops the changes it holds, rather than keep each one's steps and
    // documents while no read comes, so its next read cannot tell which blocks changed.
    for (let change = 0; change < 1_000; change++) document.insertText(10);
    const placements = document.read();
    expect(document.counts().visits).toBeGreaterThanOrEqual(100);
    const fresh = document.readAfresh();
    expect([...placements.blocks]).toEqual([...fresh.blocks]);
    expect([...placements.marks]).toEqual([...fresh.marks]);
  });
});

test("placements use the first run of a repeated record mark", async () => {
  await withDomWindow((window) => {
    const root = window.document.createElement("div") as unknown as HTMLElement;
    root.innerHTML =
      '<p data-block-id="first">The <span data-id="comment">quick</span> brown <span data-id="ask">fox</span> and <span data-id="comment">quick</span></p>';
    const comment = schema.marks.proofComment.create({ id: "comment" });
    const ask = schema.marks.dispatchAsk.create({ id: "ask" });
    const doc = schema.node(
      "doc",
      null,
      schema.node("paragraph", { blockId: "first" }, [
        schema.text("The "),
        schema.text("quick", [comment]),
        schema.text(" brown "),
        schema.text("fox", [ask]),
        schema.text(" and "),
        schema.text("quick", [comment]),
      ])
    );
    for (const [index, span] of root.querySelectorAll("span").entries()) {
      span.getBoundingClientRect = () => ({ top: [40, 72, 90][index] }) as DOMRect;
    }
    const placement = createPlacementReader().read(
      { dom: root, nodeDOM: () => root.firstChild, state: EditorState.create({ doc }) },
      root
    );
    expect([...placement.marks]).toEqual([
      ["comment", { pos: 5, top: 40 }],
      ["ask", { pos: 17, top: 72 }],
    ]);
  });
});

// happy-dom lays nothing out, so each box is the one stated, every top a different one.
test("a block or a mark inside a fold takes its hidden block's top, reading that box once and not its own", async () => {
  await withDomWindow((window) => {
    const listSchema = new Schema({
      nodes: {
        doc: { content: "block+" },
        paragraph: { attrs: { blockId: { default: null } }, content: "text*", group: "block" },
        bulletList: { attrs: { blockId: { default: null } }, content: "listItem+", group: "block" },
        listItem: { attrs: { blockId: { default: null } }, content: "paragraph" },
        text: {},
      },
      marks: { proofComment: { attrs: { id: {} } } },
    });
    const folded = listSchema.marks.proofComment.create({ id: "folded" });
    const doc = listSchema.node("doc", null, [
      listSchema.node("paragraph", { blockId: "visible" }, listSchema.text("Shown")),
      listSchema.node("bulletList", { blockId: "hidden" }, [
        listSchema.node(
          "listItem",
          { blockId: "inside" },
          listSchema.node("paragraph", null, listSchema.text("Folded", [folded]))
        ),
        listSchema.node(
          "listItem",
          { blockId: "also-inside" },
          listSchema.node("paragraph", null, listSchema.text("Folded too"))
        ),
      ]),
    ]);
    const element = (tag: string) => window.document.createElement(tag) as unknown as HTMLElement;
    const root = element("div");
    root.getBoundingClientRect = () => ({ top: 100, height: 200, width: 240 }) as DOMRect;
    const visible = element("p");
    visible.setAttribute("data-block-id", "visible");
    visible.getBoundingClientRect = () => ({ top: 140 }) as DOMRect;
    const hidden = element("ul");
    hidden.setAttribute("data-block-id", "hidden");
    hidden.setAttribute(OUTLINE_HIDDEN_ATTR, "");
    hidden.setAttribute("hidden", "until-found");
    const hiddenBox = mock(() => ({ top: 172 }) as DOMRect);
    hidden.getBoundingClientRect = hiddenBox;
    const inside = element("li");
    inside.setAttribute("data-block-id", "inside");
    const insideBox = mock(() => ({ top: 900 }) as DOMRect);
    inside.getBoundingClientRect = insideBox;
    const mark = element("span");
    mark.setAttribute("data-id", "folded");
    const markBox = mock(() => ({ top: 910 }) as DOMRect);
    mark.getBoundingClientRect = markBox;
    inside.append(mark);
    const alsoInside = element("li");
    alsoInside.setAttribute("data-block-id", "also-inside");
    const alsoInsideBox = mock(() => ({ top: 932 }) as DOMRect);
    alsoInside.getBoundingClientRect = alsoInsideBox;
    hidden.append(inside, alsoInside);
    root.append(visible, hidden);

    const placements = createPlacementReader().read(
      { dom: root, nodeDOM: () => null, state: EditorState.create({ doc }) },
      root
    );
    expect([...placements.blocks].map(([id, { top }]) => [id, top])).toEqual([
      ["visible", 40],
      ["hidden", 72],
      ["inside", 72],
      ["also-inside", 72],
    ]);
    expect(placements.marks.get("folded")?.top).toBe(72);
    expect(insideBox).not.toHaveBeenCalled();
    expect(alsoInsideBox).not.toHaveBeenCalled();
    expect(markBox).not.toHaveBeenCalled();
    expect(hiddenBox).toHaveBeenCalledTimes(1);
  });
});
