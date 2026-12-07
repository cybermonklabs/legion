/**
 * y-prosemirror's in-view test, `_isDomSelectionInView` of its `ProsemirrorBinding`, as the root
 * `package.json` patches it (`patches/y-prosemirror@1.3.7.patch`, listed in `docs/upstream.md`).
 * On each remote change, while the editor has focus, the sync plugin asks it whether the reader's
 * selection is in the viewport (`_isLocalCursorInView`), and scrolls the selection into view if
 * so. Upstream measured the range from the selection's anchor to its focus, so a selection over a
 * whole document laid out and measured all of it for each character another reader typed
 * (dispatch://LINUX-2763/spec#b-r-selection-cost). The patched test measures the focus alone.
 * Upstream's range spans the selection only when the anchor comes first, as Mod+A leaves it:
 * when the focus comes first, `setEnd` collapses the range to the focus, so the rows whose focus
 * comes first hold an answer upstream gave as well.
 *
 * Each row calls the function as the plugin does, on a stand-in `this` whose `prosemirrorView`
 * holds only the `_root` the function reads, and records each rect the function reads: the call,
 * and the range or the element it was called on. happy-dom lays nothing out, so the rows give
 * the page a layout of their own: block `i` of the editor is `BLOCK_HEIGHT` px tall at
 * `i * BLOCK_HEIGHT` px, and the page is scrolled down `SCROLLED_BLOCKS` blocks in happy-dom's
 * 1024 x 768 viewport, so blocks 100 to 138 are in view, the blocks before them above it and the
 * blocks after them below it. A collapsed range in a text node has the zero-width caret rect a
 * browser gives it, and one at an element boundary has none, as a browser gives none at the
 * start of an empty line.
 */

import { expect, test } from "bun:test";
import type { Window } from "happy-dom";
import { ProsemirrorBinding } from "y-prosemirror";
import { withDomWindow } from "./dom-window";

const BLOCKS = 200;
const BLOCK_HEIGHT = 20;
const BLOCK_WIDTH = 600;
/** The blocks that are an empty line, `<p><br></p>`, as ProseMirror draws an empty paragraph. */
const EMPTY_LINES = [20, 110, 180];
/** How many blocks the page is scrolled past, which puts block 100 at the viewport's top. */
const SCROLLED_BLOCKS = 100;
const TEXT_NODE = 3;

/** A boundary point: a node and an offset in it. */
type Point = { node: Node; offset: number };

/** One rect the in-view test read: the call, and the range it was called on, by its two ends. */
type Read = { call: string; start: Point; end: Point };

/** The page a row selects in: its window, its document and the editor's root. */
type Page = { window: Window; document: Document; root: HTMLElement };

/** A boundary point of a page, found once the page is built. */
type Locate = (page: Page) => Point;

/** A selection from `anchor` to `focus`, and whether the in-view test must read it as in view. */
type Case = { name: string; anchor: Locate; focus: Locate; inView: boolean };

/** The rect of block `index` in the viewport of the scrolled page. */
function blockRect(page: Page, index: number): DOMRect {
  const { DOMRect } = page.window as unknown as typeof globalThis;
  return new DOMRect(0, (index - SCROLLED_BLOCKS) * BLOCK_HEIGHT, BLOCK_WIDTH, BLOCK_HEIGHT);
}

/** The index of the editor's block that holds `node`, or -1 for the editor's root itself. */
function blockIndex(root: HTMLElement, node: Node): number {
  if (node === root) return -1;
  let at: Node | null = node;
  while (at !== null && at.parentNode !== root) at = at.parentNode;
  if (at === null) throw new Error("the in-view test measured a node outside the editor");
  return Array.prototype.indexOf.call(root.childNodes, at);
}

/** The rects a browser gives `range` in this layout. */
function rangeRects(page: Page, range: Range): DOMRect[] {
  const { DOMRect } = page.window as unknown as typeof globalThis;
  if (range.collapsed) {
    if (range.startContainer.nodeType !== TEXT_NODE) return [];
    const line = blockRect(page, blockIndex(page.root, range.startContainer));
    return [new DOMRect(line.left, line.top, 0, line.height)];
  }
  const rects: DOMRect[] = [];
  for (const [index, block] of Array.from(page.root.childNodes).entries()) {
    if (range.intersectsNode(block)) rects.push(blockRect(page, index));
  }
  return rects;
}

/** The union of `rects`, or the zero rect a browser gives a range that has none. */
function union(page: Page, rects: DOMRect[]): DOMRect {
  const { DOMRect } = page.window as unknown as typeof globalThis;
  if (rects.length === 0) return new DOMRect();
  const top = Math.min(...rects.map((rect) => rect.top));
  const left = Math.min(...rects.map((rect) => rect.left));
  const bottom = Math.max(...rects.map((rect) => rect.bottom));
  const right = Math.max(...rects.map((rect) => rect.right));
  return new DOMRect(left, top, right - left, bottom - top);
}

/**
 * Runs `run` with this layout's rect methods in place of the three the in-view test can call - a
 * range's `getClientRects` and `getBoundingClientRect`, and an element's `getBoundingClientRect`
 * - each recording its call in `reads`; then puts back what was there.
 */
function withLayout<T>(page: Page, reads: Read[], run: () => T): T {
  const { Element, Range } = page.window as unknown as typeof globalThis;
  const replaced: [object, string, PropertyDescriptor | undefined][] = [];
  const replace = (target: object, name: string, value: unknown) => {
    replaced.push([target, name, Object.getOwnPropertyDescriptor(target, name)]);
    Object.defineProperty(target, name, { configurable: true, value, writable: true });
  };
  replace(Range.prototype, "getClientRects", function (this: Range) {
    reads.push({
      call: "Range.getClientRects",
      end: { node: this.endContainer, offset: this.endOffset },
      start: { node: this.startContainer, offset: this.startOffset },
    });
    return rangeRects(page, this);
  });
  replace(Range.prototype, "getBoundingClientRect", function (this: Range) {
    reads.push({
      call: "Range.getBoundingClientRect",
      end: { node: this.endContainer, offset: this.endOffset },
      start: { node: this.startContainer, offset: this.startOffset },
    });
    return union(page, rangeRects(page, this));
  });
  replace(Element.prototype, "getBoundingClientRect", function (this: Element) {
    const parent = this.parentNode;
    if (parent === null) throw new Error("the in-view test measured an element outside the page");
    const index = Array.prototype.indexOf.call(parent.childNodes, this);
    reads.push({
      call: "Element.getBoundingClientRect",
      end: { node: parent, offset: index + 1 },
      start: { node: parent, offset: index },
    });
    const block = blockIndex(page.root, this);
    if (block >= 0) return blockRect(page, block);
    return union(
      page,
      Array.from(page.root.childNodes, (_, at) => blockRect(page, at))
    );
  });
  try {
    return run();
  } finally {
    for (const [target, name, descriptor] of replaced.reverse()) {
      if (descriptor === undefined) Reflect.deleteProperty(target, name);
      else Object.defineProperty(target, name, descriptor);
    }
  }
}

/** Runs `run` on a page whose editor holds `BLOCKS` blocks, each `Line <i>` or an empty line. */
async function withPage(run: (page: Page) => void): Promise<void> {
  await withDomWindow((window) => {
    const document = window.document as unknown as Document;
    const root = document.createElement("div");
    root.className = "ProseMirror";
    for (let index = 0; index < BLOCKS; index++) {
      const block = document.createElement("p");
      if (EMPTY_LINES.includes(index)) block.appendChild(document.createElement("br"));
      else block.appendChild(document.createTextNode(`Line ${index}`));
      root.appendChild(block);
    }
    document.body.appendChild(root);
    run({ document, root, window });
  });
}

function blockOf(page: Page, index: number): Node {
  const block = page.root.childNodes[index];
  if (block === undefined) throw new Error(`the editor holds no block ${index}`);
  return block;
}

function textOf(page: Page, index: number): Text {
  const text = blockOf(page, index).firstChild;
  if (text === null || text.nodeType !== TEXT_NODE) throw new Error(`block ${index} holds no text`);
  return text as Text;
}

/** `offset` characters into the text of block `index`, which reads `Line <index>`. */
function inText(index: number, offset: number): Locate {
  return (page) => ({ node: textOf(page, index), offset });
}

/** The end of the text of block `index`. */
function atTextEnd(index: number): Locate {
  return (page) => {
    const text = textOf(page, index);
    return { node: text, offset: text.length };
  };
}

/** The start of block `index`, an element boundary: before its `<br>` on an empty line. */
function atBlockStart(index: number): Locate {
  return (page) => ({ node: blockOf(page, index), offset: 0 });
}

/** An element boundary in the editor's root: before its block `offset`, or after its last. */
function inRoot(offset: number): Locate {
  return (page) => ({ node: page.root, offset });
}

/**
 * Selects from `anchor` to `focus` and asks the in-view test, called as the sync plugin calls it,
 * whether the selection is in view; with every rect the test read.
 */
function askInView(page: Page, anchor: Point, focus: Point) {
  const selection = page.document.getSelection();
  if (selection === null) throw new Error("the page has no selection");
  selection.setBaseAndExtent(anchor.node, anchor.offset, focus.node, focus.offset);
  const reads: Read[] = [];
  const standIn = { prosemirrorView: { _root: page.document } };
  const inView = withLayout(page, reads, () =>
    ProsemirrorBinding.prototype._isDomSelectionInView.call(standIn)
  );
  return { inView, reads };
}

/**
 * The node that bounds what the in-view test may measure for a focus at `focus`: the text node
 * the focus is in, or, at an element boundary, the node next to the focus - the child at the
 * focus offset, else the one before it.
 */
function focusOwnNode(focus: Point): Node {
  if (focus.node.nodeType === TEXT_NODE) return focus.node;
  const { childNodes } = focus.node;
  return childNodes[focus.offset] ?? childNodes[focus.offset - 1] ?? focus.node;
}

/** Each read whose range starts before `node` or ends after it, with the text it spans. */
function readsBeyond(page: Page, reads: Read[], node: Node): string[] {
  const around = page.document.createRange();
  around.selectNode(node);
  const beyond: string[] = [];
  for (const read of reads) {
    const inside =
      around.isPointInRange(read.start.node, read.start.offset) &&
      around.isPointInRange(read.end.node, read.end.offset);
    if (inside) continue;
    const range = page.document.createRange();
    range.setStart(read.start.node, read.start.offset);
    range.setEnd(read.end.node, read.end.offset);
    const text = range.toString();
    const opening = JSON.stringify(text.slice(0, 20));
    beyond.push(`${read.call} over ${text.length} characters from ${opening}`);
  }
  return beyond;
}

/**
 * Holds each case to its answer, and to reading no rect beyond its focus's own node (`beyond`):
 * both in one assertion, so a failure shows the answer and each rect read beyond that node.
 */
async function holds(cases: readonly Case[]): Promise<void> {
  await withPage((page) => {
    for (const { anchor, focus, inView, name } of cases) {
      const at = focus(page);
      const asked = askInView(page, anchor(page), at);
      expect(asked.reads.length, `${name}: the rects the in-view test read`).toBeGreaterThan(0);
      const beyond = readsBeyond(page, asked.reads, focusOwnNode(at));
      expect({ beyond, inView: asked.inView }, name).toEqual({ beyond: [], inView });
    }
  });
}

test("a focus out of the viewport reads as out of view, wherever the anchor is", async () => {
  await holds([
    { anchor: inText(160, 2), focus: inText(160, 2), inView: false, name: "a caret in block 160" },
    { anchor: inText(40, 2), focus: inText(40, 2), inView: false, name: "a caret in block 40" },
    {
      anchor: inText(112, 0),
      focus: inText(160, 3),
      inView: false,
      name: "a selection from block 112, in view, to block 160",
    },
    {
      anchor: inText(120, 0),
      focus: inText(40, 3),
      inView: false,
      name: "a selection from block 120, in view, back to block 40",
    },
  ]);
});

test("a focus in the viewport reads as in view, while the anchor is far out of view", async () => {
  await holds([
    { anchor: inText(105, 1), focus: inText(105, 1), inView: true, name: "a caret in block 105" },
    {
      anchor: inText(0, 0),
      focus: inText(120, 4),
      inView: true,
      name: "a selection from block 0 to block 120",
    },
    {
      anchor: inText(199, 4),
      focus: inText(120, 1),
      inView: true,
      name: "a selection from block 199 back to block 120",
    },
  ]);
});

// Mod+A leaves the focus at the end of the last block's text, and Shift+Mod+Home from a caret at
// that end leaves the same range the other way round, its focus at the start of the first block.
test("a selection over the whole document reads no rect of the range beyond its focus's own node", async () => {
  await holds([
    {
      anchor: inText(0, 0),
      focus: atTextEnd(BLOCKS - 1),
      inView: false,
      name: "the whole document, its focus at the end of the last block",
    },
    {
      anchor: inText(0, 0),
      focus: atTextEnd(130),
      inView: true,
      name: "the document from its start to the end of block 130",
    },
    {
      anchor: atTextEnd(BLOCKS - 1),
      focus: inText(0, 0),
      inView: false,
      name: "the whole document, its focus at the start of the first block",
    },
  ]);
});

test("a focus on an element boundary that has no rect is classed by the node next to it", async () => {
  await holds([
    {
      anchor: inText(105, 0),
      focus: atBlockStart(180),
      inView: false,
      name: "a selection from block 105 to the start of the empty line 180",
    },
    {
      anchor: inText(0, 0),
      focus: atBlockStart(110),
      inView: true,
      name: "a selection from block 0 to the start of the empty line 110",
    },
    {
      anchor: atBlockStart(180),
      focus: atBlockStart(180),
      inView: false,
      name: "a caret at the start of the empty line 180",
    },
    {
      anchor: atBlockStart(20),
      focus: atBlockStart(20),
      inView: false,
      name: "a caret at the start of the empty line 20",
    },
    {
      anchor: inRoot(160),
      focus: inRoot(160),
      inView: false,
      name: "a caret in the editor's root before block 160",
    },
    {
      anchor: inRoot(120),
      focus: inRoot(120),
      inView: true,
      name: "a caret in the editor's root before block 120",
    },
    {
      anchor: inRoot(BLOCKS),
      focus: inRoot(BLOCKS),
      inView: false,
      name: "a caret in the editor's root after its last block",
    },
  ]);
});
