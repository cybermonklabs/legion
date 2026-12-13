import { expect, mock, test } from "bun:test";
import { Schema } from "@milkdown/kit/prose/model";
import { EditorState, type Transaction } from "@milkdown/kit/prose/state";
import { changedSince } from "../src/changed-document-range";
import { createPlacementReader, type EditorPlacements } from "../src/editor-placements";
import { OUTLINE_HIDDEN_ATTR } from "../src/fold-anchor";
import { withDomWindow } from "./dom-window";

const schema = new Schema({
  nodes: {
    doc: { content: "(paragraph | decision)+" },
    paragraph: { attrs: { blockId: { default: null }, margin: { default: 0 } }, content: "text*" },
    decision: { attrs: { blockId: { default: null } }, content: "paragraph+" },
    text: {},
  },
  marks: { proofComment: { attrs: { id: {} } }, dispatchAsk: { attrs: { id: {} } } },
});

/** Lays out `blocks` paragraphs of 20 px each from the root's top. `minHeight` holds the root at
 *  least that tall, as the editor's 24rem minimum height does. `rounded` rounds every box value
 *  as Chromium does at a zoom of 1.25: to the 1/64 px unit it lays the zoomed page out in, then
 *  back to CSS px in single precision; `grid` rounds it to the nearest 1/`grid` px instead. The
 *  last block holds a comment, `below`; each block `asks` names holds an ask, `a<index>`; and
 *  each block `decisions` names is a decision whose option, `o<index>`, holds an ask, `ao<index>`,
 *  and has no box, as a decision's option list has while the caret is outside it. Each change of
 *  a block's box that no transaction makes reaches the reader as the block observer reports it,
 *  through `sizes`, else through the reader's `moved`. */
function fixture(
  window: Window,
  blocks: number,
  {
    minHeight = 0,
    rounded = false,
    grid = 0,
    asks = [],
    decisions = [],
    sizes,
  }: {
    minHeight?: number;
    rounded?: boolean;
    grid?: number;
    asks?: readonly number[];
    decisions?: readonly number[];
    sizes?: (elements: readonly Element[]) => void;
  } = {}
) {
  const noted = schema.marks.proofComment.create({ id: "below" });
  const markOf = (index: number) =>
    index === blocks - 1
      ? noted
      : asks.includes(index)
        ? schema.marks.dispatchAsk.create({ id: `a${index}` })
        : undefined;
  const paragraph = (index: number) => {
    const mark = markOf(index);
    return schema.node(
      "paragraph",
      { blockId: `b${index}` },
      schema.text("Words", mark ? [mark] : [])
    );
  };
  let state = EditorState.create({
    doc: schema.node(
      "doc",
      null,
      Array.from({ length: blocks }, (_, i) =>
        decisions.includes(i)
          ? schema.node(
              "decision",
              { blockId: `b${i}` },
              schema.node(
                "paragraph",
                { blockId: `o${i}` },
                schema.text("Option", [schema.marks.dispatchAsk.create({ id: `ao${i}` })])
              )
            )
          : paragraph(i)
      )
    ),
  });
  const root = window.document.createElement("div");
  const markRoot = window.document.createElement("div");
  markRoot.append(root);
  let width = 240;
  let scrolled = 0;
  // Layout is keyed by block ID, so each inserted block takes an ID no other block has.
  let inserted = blocks;
  let reads = 0;
  let visits = 0;
  let indexVisits = 0;
  const heights = Array<number>(blocks).fill(20);
  const margins = Array<number>(blocks).fill(0);
  const tops = new Map<string, { top: number; height: number }>();
  const markOffsets = new Map<string, number>();
  let totalHeight = 0;
  function layout() {
    totalHeight = 0;
    Array.from(root.children).forEach((block, index) => {
      const height = heights[index];
      totalHeight += margins[index];
      tops.set(block.getAttribute("data-block-id") ?? "", { top: totalHeight, height });
      totalHeight += height;
    });
  }
  const box = (value: number) =>
    grid
      ? Math.round(value * grid) / grid
      : rounded
        ? Math.fround(Math.round(value * 1.25 * 64) / 64 / 1.25)
        : value;
  function rect(top: number, height: number) {
    return {
      top: box(top - scrolled),
      height: box(height),
      bottom: box(top - scrolled + height),
      width: box(width),
    } as DOMRect;
  }
  markRoot.getBoundingClientRect = () => {
    reads++;
    return rect(0, 0);
  };
  root.getBoundingClientRect = () => {
    reads++;
    return rect(0, Math.max(totalHeight, minHeight));
  };
  function createBlock(index: number) {
    const id = `b${index}`;
    const block = window.document.createElement("p");
    block.dataset.blockId = id;
    block.getBoundingClientRect = () => {
      reads++;
      const placement = tops.get(id);
      if (!placement) throw new Error(`no layout for ${id}`);
      return rect(placement.top, placement.height);
    };
    const markId = markOf(index)?.attrs.id;
    if (markId !== undefined) {
      const mark = window.document.createElement("span");
      mark.dataset.id = markId;
      mark.getBoundingClientRect = () => {
        reads++;
        return rect((tops.get(id)?.top ?? 0) + (markOffsets.get(markId) ?? 3), 10);
      };
      block.append(mark);
    }
    if (decisions.includes(index)) {
      const option = window.document.createElement("li");
      option.dataset.blockId = `o${index}`;
      const ask = window.document.createElement("span");
      ask.dataset.id = `ao${index}`;
      option.append(ask);
      for (const hidden of [option, ask]) {
        hidden.getBoundingClientRect = () => {
          reads++;
          return { top: 0, bottom: 0, height: 0, width: 0 } as DOMRect;
        };
        hidden.getClientRects = () => [] as unknown as DOMRectList;
      }
      block.append(option);
    }
    return block;
  }
  const elements = Array.from({ length: blocks }, (_, index) => createBlock(index));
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
    posAtDOM(node: Node) {
      const index = Array.from(root.children).indexOf(node as Element);
      return state.doc.resolve(0).posAtIndex(index) + 1;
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
  // What changed since the reader's last read, `readDoc`: the transactions, and the blocks whose
  // box changed with no transaction. The browser reports a frame's sizes after its animation-frame
  // callbacks, where the host reads, so the report of a block that the frame's transactions
  // changed, which that read measures, can come after it, in the next frame (`nextFrame`); the
  // report of any other block comes before the read it schedules.
  let readDoc: EditorState["doc"] | undefined;
  let held: Transaction[] = [];
  const resized = new Set<Element>();
  let delayed: Element[] = [];
  let deferReports = false;
  function note(tr: Transaction) {
    held.push(tr);
    reader.note(tr);
  }
  function report(indexes: Iterable<number>) {
    const elements = [...indexes].flatMap((index) => root.children.item(index) ?? []);
    for (const element of elements) resized.add(element);
    sizes?.(elements);
  }
  return {
    read: () => {
      if (sizes === undefined) {
        const change =
          deferReports && readDoc !== undefined && held.length > 0
            ? changedSince(readDoc, state.doc, held)
            : undefined;
        const immediate: Element[] = [];
        for (const element of resized) {
          const index = Array.from(root.children).indexOf(element);
          if (change && index >= change.from && index < change.newEnd) delayed.push(element);
          else immediate.push(element);
        }
        reader.moved(immediate);
      }
      const placements = reader.read(view, markRoot);
      readDoc = state.doc;
      held = [];
      resized.clear();
      return placements;
    },
    /** What a reader that never read this editor before measures now: every block. */
    readAfresh: () => createPlacementReader().read(view, markRoot),
    /** Delivers the last frame's late reports, then chooses when this frame reports the blocks
     *  its transactions have the reader measure: before its read, or after it, at the next frame.
     *  A late-reported block can grow again in that frame before the next read. */
    nextFrame(late: boolean) {
      reader.moved(delayed);
      delayed = [];
      deferReports = late;
    },
    /** Whether a read may keep every block it does not measure: each block whose box changed
     *  with no transaction since the last read, of those the editor still holds, is one that the
     *  transactions since then changed, and with no transaction there is none. A late report
     *  names no such block unless it changed again, when this frame reports it too. */
    changedOnly() {
      if (readDoc === undefined) return false;
      const change =
        held.length === 0 ? { from: 0, newEnd: 0 } : changedSince(readDoc, state.doc, held);
      if (change === undefined) throw new Error("the transactions since the last read name none");
      const changed = Array.from(root.children).slice(change.from, change.newEnd);
      return [...resized].every((block) => block.parentNode !== root || changed.includes(block));
    },
    /** The reader's block observer on the editor's root (`watch`). */
    watch: (onMoved: () => void) => reader.watch(root, onMoved),
    /** What the host does on `document.fonts` `loadingdone` (`forget`). */
    forget: () => reader.forget(),
    element(index: number) {
      const element = root.children.item(index);
      if (element === null) throw new Error(`no block at ${index}`);
      return element;
    },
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
      note(tr);
    },
    insertBlock(index: number, remote = false) {
      const id = inserted++;
      const pos = state.doc.resolve(0).posAtIndex(index);
      const insert = state.tr.insert(pos, paragraph(id));
      const tr = remote
        ? state.tr.replaceWith(0, state.doc.content.size, insert.doc.content)
        : insert;
      state = state.apply(tr);
      const block = createBlock(id);
      const next = root.children.item(index);
      if (next) next.before(block);
      else root.append(block);
      heights.splice(index, 0, 20);
      margins.splice(index, 0, 0);
      layout();
      note(tr);
      // The block observer's first report of a block it starts to watch.
      report([index]);
    },
    deleteBlock(index: number) {
      const pos = state.doc.resolve(0).posAtIndex(index);
      const tr = state.tr.delete(pos, pos + state.doc.child(index).nodeSize);
      state = state.apply(tr);
      root.children.item(index)?.remove();
      heights.splice(index, 1);
      margins.splice(index, 1);
      layout();
      note(tr);
    },
    wrap(index: number) {
      heights[index] = 40;
      layout();
      report([index]);
    },
    /** Gives block `index` a top margin, as a heading has: its own box starts lower, and the box
     *  of the block above stays. */
    topMargin(index: number, margin: number) {
      margins[index] = margin;
      layout();
    },
    setWidth(next: number) {
      width = next;
      layout();
      report(heights.keys());
    },
    /** Narrows the root and every block with it, and block `index` wraps onto two more lines. */
    resize(index: number) {
      width = 120;
      heights[index] = 60;
      layout();
      report(heights.keys());
    },
    /** Folds blocks `from` to `to`, `to` left out, as an outline fold hides them: each a box of
     *  no height where its fold closes. */
    fold(from: number, to: number) {
      const folded: number[] = [];
      for (let index = from; index < to; index++) {
        heights[index] = 0;
        root.children.item(index)?.setAttribute(OUTLINE_HIDDEN_ATTR, "");
        folded.push(index);
      }
      layout();
      report(folded);
    },
    /** Opens every fold, each block it hid at its 20 px again, as a change inside a fold does. */
    unfold() {
      const opened: number[] = [];
      Array.from(root.children).forEach((block, index) => {
        if (!block.hasAttribute(OUTLINE_HIDDEN_ATTR)) return;
        block.removeAttribute(OUTLINE_HIDDEN_ATTR);
        heights[index] = 20;
        opened.push(index);
      });
      layout();
      report(opened);
    },
    /** Grows block `index` by `px`, which may be a fraction of a pixel or below zero, with no
     *  transaction, as a picture, a diagram or a decision's option list does once it draws. */
    grow(index: number, px: number) {
      heights[index] += px;
      layout();
      report([index]);
    },
    /** A transaction on block `index` alone that gives it the markup of a block with a top margin
     *  of `margin`, and that margin in the same frame, as a paragraph turned into a heading has. */
    retype(index: number, margin: number) {
      const pos = state.doc.resolve(0).posAtIndex(index);
      const tr = state.tr.setNodeMarkup(pos, undefined, {
        ...state.doc.child(index).attrs,
        margin,
      });
      state = state.apply(tr);
      margins[index] = margin;
      layout();
      note(tr);
    },
    /** Moves mark `id` by `px` inside its block, with no transaction and no block's box resized,
     *  as a font face that arrives moves a mark's inline box or the line it stands on. */
    moveMark(id: string, px: number) {
      markOffsets.set(id, (markOffsets.get(id) ?? 3) + px);
    },
    /** Scrolls the page by `px`: every box moves up by it, the root's and the mark root's with
     *  the blocks', and a box of nothing stays at zero. */
    scroll(px: number) {
      scrolled += px;
    },
    blocks: () => state.doc.childCount,
    block: (index: number) => ({
      height: heights[index],
      margin: margins[index],
      hidden: root.children.item(index)?.hasAttribute(OUTLINE_HIDDEN_ATTR) ?? false,
    }),
  };
}
type Fixture = ReturnType<typeof fixture>;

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
// an edit. Above the edit, the block above the edited one no longer stands where it did; below
// it, the last block's bottom moves by more than the boundary does.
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

// The untouched block above a change keeps its box and the blocks below it move as one, so a read
// of the changed blocks alone places every block: past the last block, where no block stands
// below, and for a block whose own box starts lower, as a paragraph turned into a heading does.
test.each([
  ["a peer's block appended at the end", (document: Fixture) => document.insertBlock(8, true)],
  ["a delete of the last block", (document: Fixture) => document.deleteBlock(7)],
  [
    "an edited block whose own box starts lower while the block above keeps its box",
    (document: Fixture) => {
      document.insertText(3);
      document.topMargin(3, 12);
    },
  ],
] as const)(
  "%s places every block as a fresh read does without reading every block",
  async (_, change) => {
    await withDomWindow((window) => {
      const document = fixture(window as unknown as Window, 8);
      document.read();
      change(document);
      const placements = document.read();
      const fresh = document.readAfresh();
      expect([...placements.blocks]).toEqual([...fresh.blocks]);
      expect([...placements.marks]).toEqual([...fresh.marks]);
      expect(placements.readEveryBlock).toBe(false);
    });
  }
);

// Box reads round: Chromium lays a box out at a zoom of 1.25 in 1/64 px units and reads it back
// in single precision (`rounded`).
test("an edit that wraps a line, every box read rounded, moves the block below without reading every block, each top within half a pixel of a fresh read's", async () => {
  await withDomWindow((window) => {
    const document = fixture(window as unknown as Window, 8, { rounded: true });
    document.topMargin(0, 3);
    document.read();
    document.insertText(6);
    document.wrap(6);
    const placements = document.read();
    const fresh = document.readAfresh();
    expect(placements.readEveryBlock).toBe(false);
    for (const kind of ["blocks", "marks"] as const) {
      const positions = ([id, { pos }]: [string, { pos: number }]) => [id, pos];
      expect([...placements[kind]].map(positions)).toEqual([...fresh[kind]].map(positions));
      for (const [id, { top }] of placements[kind]) {
        expect(Math.abs(top - (fresh[kind].get(id)?.top ?? Number.NaN))).toBeLessThanOrEqual(0.5);
      }
    }
  });
});

// A margin that changes with no resize, as a block's class can change it, moves every block below
// it and resizes none, so no report names them. A move under half a pixel passes each read's
// checks, and such moves add up over reads.
test("moves under half a pixel that no report names, each passing a read's checks, have a read read every block once they add up past half a pixel", async () => {
  await withDomWindow((window) => {
    const document = fixture(window as unknown as Window, 8);
    document.read();
    document.topMargin(1, 0.4);
    document.insertText(3);
    expect(firstDifference(document.read(), document.readAfresh())).toBeUndefined();
    document.topMargin(1, 0.8);
    document.insertText(6);
    expect(firstDifference(document.read(), document.readAfresh())).toBeUndefined();
  });
});

test.each(["mark", "suffix"] as const)(
  "retained placement maps follow repeated sub-half-pixel measured moves of a %s",
  async (kind) => {
    await withDomWindow((window) => {
      const document = fixture(window as unknown as Window, 8, { asks: [2] });
      let retained = document.read();
      for (let frame = 0; frame < 4; frame++) {
        document.insertText(2);
        if (kind === "mark") document.moveMark("a2", 0.4);
        else document.grow(2, 0.4);
        const read = document.read();
        if (read.layout !== retained.layout) retained = read;
        const fresh = document.readAfresh();
        for (const [id, place] of fresh.marks) {
          expect(
            Math.abs((retained.marks.get(id)?.top ?? Number.NaN) - place.top),
            `${kind}, frame ${frame}, retained mark ${id}`
          ).toBeLessThanOrEqual(0.5);
        }
      }
    });
  }
);

test("a quarter-pixel width change remeasures marks even when every block keeps its height", async () => {
  await withDomWindow((window) => {
    const document = fixture(window as unknown as Window, 8, { asks: [2] });
    document.read();
    document.setWidth(239.75);
    document.moveMark("a2", 20);
    const read = document.read();
    expect(firstDifference(read, document.readAfresh())).toBeUndefined();
    expect(read.readEveryBlock).toBe(true);
  });
});

test("resize-only frames accumulate absorbed moves between reported blocks", async () => {
  await withDomWindow((window) => {
    const document = fixture(window as unknown as Window, 8);
    document.read();
    document.grow(1, 0.4);
    document.grow(3, -0.4);
    expect(firstDifference(document.read(), document.readAfresh())).toBeUndefined();
    document.grow(0, 0.4);
    document.grow(4, -0.4);
    expect(firstDifference(document.read(), document.readAfresh())).toBeUndefined();
  });
});

// The browser reports a frame's sizes after its animation-frame callbacks, where the host reads,
// so the report of a block that an edit added or wrapped comes after the read that measured it.
test("the report of a block that an Enter added, after the read that measured it, has the next read read no other block, as a fresh read places them", async () => {
  await withDomWindow((window) => {
    const document = fixture(window as unknown as Window, 8);
    document.read();
    document.nextFrame(true);
    document.insertBlock(3);
    expect(document.read().readEveryBlock).toBe(false);
    document.nextFrame(false);
    const placements = document.read();
    const fresh = document.readAfresh();
    expect(placements.readEveryBlock).toBe(false);
    expect([...placements.blocks]).toEqual([...fresh.blocks]);
    expect([...placements.marks]).toEqual([...fresh.marks]);
  });
});

test("late reports of folded blocks match their zero-height boxes after a scroll without reading every block", async () => {
  await withDomWindow((window) => {
    const document = fixture(window as unknown as Window, 8);
    document.read();
    document.nextFrame(true);
    document.insertText(2);
    document.insertText(4);
    document.fold(2, 5);
    expect(document.read().readEveryBlock).toBe(false);
    document.nextFrame(false);
    document.scroll(100);
    const placements = document.read();
    const fresh = document.readAfresh();
    expect(placements.readEveryBlock).toBe(false);
    expect([...placements.blocks]).toEqual([...fresh.blocks]);
    expect([...placements.marks]).toEqual([...fresh.marks]);
  });
});

// A block that grows at its foot keeps its top, so only its bottom shows that the blocks below it
// moved; the margin below them, which changes with no resize, puts the last block back where it
// was.
test("a block reported after the read that measured it, which then grows at its foot, has the next read read every block, as a fresh read places them", async () => {
  await withDomWindow((window) => {
    const document = fixture(window as unknown as Window, 8);
    document.topMargin(5, 20);
    document.read();
    document.nextFrame(true);
    document.insertText(2);
    document.wrap(2);
    document.read();
    document.nextFrame(false);
    document.grow(2, 20);
    document.topMargin(5, 0);
    const placements = document.read();
    const fresh = document.readAfresh();
    expect(placements.readEveryBlock).toBe(true);
    expect([...placements.blocks]).toEqual([...fresh.blocks]);
    expect([...placements.marks]).toEqual([...fresh.marks]);
  });
});

// On a document shorter than the editor's minimum height the root keeps its box when a fold
// closes, and a fold's transaction changes no document, so the reader holds no change: the blocks
// the fold hid resized, and the block observer reports them.
test("a fold closed in a document shorter than the editor's minimum height places every block as a fresh read does", async () => {
  await withDomWindow((window) => {
    const document = fixture(window as unknown as Window, 8, { minHeight: 384 });
    document.read();
    document.fold(2, 5);
    const placements = document.read();
    const fresh = document.readAfresh();
    expect([...placements.blocks]).toEqual([...fresh.blocks]);
    expect([...placements.marks]).toEqual([...fresh.marks]);
    expect(placements.readEveryBlock).toBe(true);
  });
});

// A font face that arrives can move a mark's inline box, or the line it stands on, and leave every
// block's box as it was: no transaction says that anything moved, and no block observer reports
// it, so the host has the reader forget its last read on `document.fonts` `loadingdone`.
test("a mark that moves inside a block whose box keeps its size places as a fresh read does", async () => {
  await withDomWindow((window) => {
    const document = fixture(window as unknown as Window, 8, { minHeight: 384, asks: [3] });
    document.read();
    document.moveMark("a3", 6);
    document.forget();
    const placements = document.read();
    const fresh = document.readAfresh();
    expect([...placements.blocks]).toEqual([...fresh.blocks]);
    expect([...placements.marks]).toEqual([...fresh.marks]);
  });
});

// A decision hides its option list while the caret is outside it, and a hidden element has no box:
// its box reads as zeros, so its top against the root is the root's own top negated, which a
// scroll changes. A block or a mark with no box stands where its nearest ancestor with a box does,
// inside its top-level block, as a fold's hidden blocks stand at the fold.
test("a nested block and its mark with no box, such as a decision's hidden option, stand at their top-level block's top after a scroll and an edit elsewhere, as a fresh read places them", async () => {
  await withDomWindow((window) => {
    const document = fixture(window as unknown as Window, 8, { decisions: [2] });
    const first = document.read();
    document.scroll(100);
    document.insertText(5);
    const placements = document.read();
    const fresh = document.readAfresh();
    expect([...placements.blocks]).toEqual([...fresh.blocks]);
    expect([...placements.marks]).toEqual([...fresh.marks]);
    for (const read of [first, placements, fresh]) {
      expect(read.blocks.get("b2")?.top).toBe(40);
      expect(read.blocks.get("o2")?.top).toBe(40);
      expect(read.marks.get("ao2")?.top).toBe(40);
    }
  });
});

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
      {
        dom: root,
        nodeDOM: () => root.firstChild,
        posAtDOM: () => 1,
        state: EditorState.create({ doc }),
      },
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
      { dom: root, nodeDOM: () => null, posAtDOM: () => 1, state: EditorState.create({ doc }) },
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

/** Installs a stand-in for `window`'s `ResizeObserver`, which in happy-dom never reports: it holds
 *  what each observer observes, and refuses any box but the border box. Answers the report of a
 *  layout that resized `elements`: each observer that observes some of them is called with
 *  those, as the browser calls it once it has laid a frame out. */
function reportedSizes(window: Window): (elements: readonly Element[]) => void {
  const built: ReportedSizes[] = [];
  class ReportedSizes {
    readonly observed = new Set<Element>();
    readonly callback: ResizeObserverCallback;
    constructor(callback: ResizeObserverCallback) {
      this.callback = callback;
      built.push(this);
    }
    observe(target: Element, options?: ResizeObserverOptions) {
      if (options?.box !== "border-box") throw new Error("a block's size is its border box");
      this.observed.add(target);
    }
    unobserve(target: Element) {
      this.observed.delete(target);
    }
    disconnect() {
      this.observed.clear();
    }
  }
  Object.assign(window, { ResizeObserver: ReportedSizes });
  return (elements) => {
    for (const observer of built) {
      const entries = elements
        .filter((element) => observer.observed.has(element))
        .map((target) => ({ target }) as ResizeObserverEntry);
      if (entries.length > 0) observer.callback(entries, observer as unknown as ResizeObserver);
    }
  };
}

/** The records of a watch's `MutationObserver`, which happy-dom hands over in a microtask. */
async function recorded(): Promise<void> {
  await Promise.resolve();
}

test("a block added after the watch began is watched for its size, and its resize calls the watch", async () => {
  await withDomWindow(async (window) => {
    const sizes = reportedSizes(window as unknown as Window);
    const document = fixture(window as unknown as Window, 8, { sizes });
    let moves = 0;
    document.watch(() => {
      moves++;
    });
    document.read();
    document.insertBlock(3);
    await recorded();
    document.read();
    document.grow(3, 20);
    expect(moves).toBe(1);
    expect(firstDifference(document.read(), document.readAfresh())).toBeUndefined();
  });
});

test("a block taken out of the editor is watched no more", async () => {
  await withDomWindow(async (window) => {
    const sizes = reportedSizes(window as unknown as Window);
    const document = fixture(window as unknown as Window, 8, { sizes });
    let moves = 0;
    document.watch(() => {
      moves++;
    });
    const taken = document.element(2);
    document.deleteBlock(2);
    await recorded();
    // Drawn elsewhere, it resizes there.
    sizes([taken]);
    expect(moves).toBe(0);
    document.grow(2, 20);
    expect(moves).toBe(1);
  });
});

test("the function a watch answers stops that watch alone: no resize, no block added later and no forgotten read reaches it", async () => {
  await withDomWindow(async (window) => {
    const sizes = reportedSizes(window as unknown as Window);
    const document = fixture(window as unknown as Window, 8, { sizes });
    const moves = { stopped: 0, kept: 0 };
    const stop = document.watch(() => {
      moves.stopped++;
    });
    document.watch(() => {
      moves.kept++;
    });
    document.forget();
    expect(moves).toEqual({ stopped: 1, kept: 1 });
    stop();
    document.grow(1, 20);
    document.insertBlock(3);
    await recorded();
    document.grow(3, 20);
    document.forget();
    expect(moves).toEqual({ stopped: 1, kept: 4 });
  });
});

test("two opposite resizes that leave the root's height as it was have the next read read every block, as a fresh read places them", async () => {
  await withDomWindow((window) => {
    const sizes = reportedSizes(window as unknown as Window);
    const document = fixture(window as unknown as Window, 8, { sizes });
    document.watch(() => {});
    document.read();
    // The second block grows by what the fifth shrinks: the root keeps its height, and every
    // block below the fifth keeps its box.
    document.grow(1, 20);
    document.grow(4, -20);
    const placements = document.read();
    const fresh = document.readAfresh();
    expect(placements.readEveryBlock).toBe(true);
    expect([...placements.blocks]).toEqual([...fresh.blocks]);
    expect([...placements.marks]).toEqual([...fresh.marks]);
  });
});

/** mulberry32: numbers in [0, 1), the same sequence for the same seed. */
function seeded(seed: number) {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = Math.imul(state ^ (state >>> 15), state | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 2 ** 32;
  };
}

/** A top within half a pixel of a fresh read's is the same place, as the reader's own
 *  `samePlace` has it, because box reads round. */
function firstDifference(read: EditorPlacements, fresh: EditorPlacements) {
  for (const kind of ["blocks", "marks"] as const) {
    for (const id of new Set([...read[kind].keys(), ...fresh[kind].keys()])) {
      const got = read[kind].get(id);
      const want = fresh[kind].get(id);
      if (
        got === undefined ||
        want === undefined ||
        got.pos !== want.pos ||
        Math.abs(got.top - want.top) > 0.5
      ) {
        return `${kind} ${id}: read ${JSON.stringify(got)}, fresh read ${JSON.stringify(want)}`;
      }
    }
  }
  return undefined;
}

// Six blocks of at most 48 px below a margin of at most 12 px stay shorter than the 384 px
// minimum height, so a short document's root keeps its box whatever moves inside it.
const documents = {
  short: { blocks: 4, fewest: 1, most: 6, asks: [0, 2] },
  long: { blocks: 40, fewest: 30, most: 50, asks: [0, 7, 14, 21, 28, 35] },
} as const;
type Shape = (typeof documents)[keyof typeof documents];
/** Each model's box reads, and the step they round to: Chromium's 1/64 of a pixel of the page
 *  zoomed to 1.25 is 1/80 px. */
const roundings = {
  "not rounded": { options: {}, step: 0 },
  "rounded as Chromium at a zoom of 1.25": { options: { rounded: true }, step: 1 / 80 },
  "rounded to a 1/4 px grid": { options: { grid: 4 }, step: 1 / 4 },
  "rounded to a 1/64 px grid": { options: { grid: 64 }, step: 1 / 64 },
} as const;
/** The deltas a read adds to the reader's drift sum (`outsideMove`): the larger of the moves of
 *  the block above the change's top and bottom, the last bottom's move past the shift, and the
 *  largest move of a reported block outside the change. With no move they can show, each is at
 *  most one step of rounding, so the sum passes half a pixel no sooner than every
 *  `Math.ceil(0.5 / (deltasPerRead * step))` reads. */
const deltasPerRead = 3;
const shortest = 4;
const tallest = 48;
const growths = [-20, -12, -1.5, -0.4, 0.25, 0.4, 0.6, 1.5, 12, 20];
const lineGrowths = [0.4, 1.5, 19.2, 20];
const headingMargins = [0, 6, 9.6, 12];

/** Returns each change it made, named as the fixture's call, for a failure to list. */
function drawFrame(document: Fixture, random: () => number, shape: Shape): string[] {
  const below = (count: number) => Math.floor(random() * count);
  const draw = (values: readonly number[]) => values[below(values.length)];
  // A block a fold hides is a box of no height whatever it holds (`outliner.css`), and the caret
  // cannot stand in it, so only a shown block grows, takes the reader's typing or a new margin.
  const someShown = () => {
    const shown: number[] = [];
    for (let index = 0; index < document.blocks(); index++) {
      if (!document.block(index).hidden) shown.push(index);
    }
    return shown.length === 0 ? undefined : shown[below(shown.length)];
  };
  const steps: string[] = [];
  const grow = (index: number, px: number) => {
    document.grow(index, px);
    steps.push(`grow(${index}, ${px})`);
  };
  const late = random() < 0.5;
  document.nextFrame(late);
  steps.push(`nextFrame(${late})`);
  if (random() < 0.6) {
    // A burst of a peer's keys, or fast typing, lands several transactions between two reads.
    for (let transaction = 1 + below(3); transaction > 0; transaction--) {
      const count = document.blocks();
      const kind = below(5);
      if (kind === 0 || kind === 1) {
        const remote = kind === 1;
        const index = remote ? below(count) : someShown();
        if (index !== undefined) {
          document.insertText(index, remote);
          steps.push(`insertText(${index}${remote ? ", remote" : ""})`);
          const px = draw(lineGrowths);
          const { height, hidden } = document.block(index);
          if (random() < 0.5 && !hidden && height + px <= tallest) grow(index, px);
        }
      } else if (kind === 2 && count < shape.most) {
        const index = random() < 0.25 ? count : below(count + 1);
        const remote = random() < 0.5;
        document.insertBlock(index, remote);
        steps.push(`insertBlock(${index}${remote ? ", remote" : ""})`);
      } else if (kind === 3 && count > shape.fewest) {
        const index = random() < 0.25 ? count - 1 : below(count);
        document.deleteBlock(index);
        steps.push(`deleteBlock(${index})`);
      } else if (kind === 4) {
        const index = someShown();
        if (index !== undefined) {
          const { margin } = document.block(index);
          const next = draw(headingMargins.filter((other) => other !== margin));
          document.retype(index, next);
          steps.push(`retype(${index}, ${next})`);
        }
      }
    }
  }
  for (let change = below(4); change > 0; change--) {
    const kind = below(4);
    if (kind < 2) {
      const index = someShown();
      if (index !== undefined) {
        const { height } = document.block(index);
        const px = draw(growths);
        grow(index, height + px < shortest || height + px > tallest ? -px : px);
      }
    } else if (kind === 2 && document.blocks() > 1) {
      const from = 1 + below(document.blocks() - 1);
      const to = from + 1 + below(document.blocks() - from);
      document.fold(from, to);
      steps.push(`fold(${from}, ${to})`);
    } else if (kind === 3) {
      document.unfold();
      steps.push("unfold()");
    }
  }
  return steps;
}

// A frame applies the transactions that arrived since the last read and any changes of layout
// that no transaction made, a fold or a picture that finishes drawing, then reads once. Two such
// moves in one frame can cancel at the last block's bottom, and moves under half a pixel pass
// each read's tolerance and add up over frames. Where every block that resized with no transaction
// is one the frame's transactions changed, none where there is no transaction, a read of the
// changed blocks alone places every block, and so does the read after a late report of a block
// that the last read measured.
// Such a read reads no other block where box reads are exact, and where they round the drift sum
// has one read every block only as often as rounding alone can take the sum past half a pixel;
// both hold until a read keeps the blocks around a resize outside its change, a move under half a
// pixel that the drift sum then adds, and from the next read of every block again.
test.each(
  Array.from({ length: 20 }, (_, index) => index + 1).flatMap((seed) =>
    (Object.keys(documents) as (keyof typeof documents)[]).flatMap((length) =>
      (Object.keys(roundings) as (keyof typeof roundings)[]).map(
        (rounding) => [seed, length, rounding] as const
      )
    )
  )
)(
  "a seeded sequence of frames places every block and mark as a fresh read does (seed %i, %s document, box reads %s)",
  async (seed, length, rounding) => {
    await withDomWindow((window) => {
      const shape = documents[length];
      const { options, step } = roundings[rounding];
      const document = fixture(window as unknown as Window, shape.blocks, {
        minHeight: 384,
        asks: shape.asks,
        ...options,
      });
      const random = seeded(seed);
      const steps: string[] = [];
      let changedOnly = 0;
      const readEveryBlock: number[] = [];
      let absorbed = false;
      for (let frame = 0; frame < 40; frame++) {
        const changes = drawFrame(document, random, shape);
        steps.push(`frame ${frame}: ${changes.join(", ") || "no change"}`);
        const explained = document.changedOnly();
        const counted = explained && !absorbed;
        const read = document.read();
        const difference = firstDifference(read, document.readAfresh());
        expect(
          difference,
          `seed ${seed}, frame ${frame}: ${difference}\n${steps.join("\n")}`
        ).toBeUndefined();
        if (read.readEveryBlock) absorbed = false;
        else if (!explained) absorbed = true;
        if (!counted) continue;
        changedOnly++;
        if (read.readEveryBlock) readEveryBlock.push(frame);
        if (step === 0) {
          expect(
            read.readEveryBlock,
            `seed ${seed}, frame ${frame}: every block that resized with no transaction since the last read is one the frame's transactions changed, and the read read every block\n${steps.join("\n")}`
          ).toBe(false);
        }
      }
      if (step > 0) {
        const bound = Math.floor(changedOnly / Math.ceil(0.5 / (deltasPerRead * step))) + 1;
        expect(
          readEveryBlock.length,
          `seed ${seed}: of the ${changedOnly} frames whose blocks resized with no transaction are ones the frame's transactions changed, frames ${readEveryBlock.join(", ")} read every block, more than ${bound}\n${steps.join("\n")}`
        ).toBeLessThanOrEqual(bound);
      }
    });
  }
);
