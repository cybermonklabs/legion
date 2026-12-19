import { Schema } from "@milkdown/kit/prose/model";
import { EditorState, type Transaction } from "@milkdown/kit/prose/state";
import { changedSince } from "../src/changed-document-range";
import { createPlacementReader } from "../src/editor-placements";
import { OUTLINE_HIDDEN_ATTR } from "../src/fold-anchor";

// The stand-in editor the placement reader's rows read (`editor-placements.test.ts`): its blocks'
// boxes, and the size reports a browser makes of them.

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

export type { Fixture };
export { fixture, recorded, reportedSizes, schema };
