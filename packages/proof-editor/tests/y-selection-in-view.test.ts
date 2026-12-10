/**
 * y-prosemirror's in-view test, `_isDomSelectionInView` of its `ProsemirrorBinding`, as the root
 * `package.json` patches it (`patches/y-prosemirror@1.3.7.patch`, listed in `docs/upstream.md`).
 * On each remote change, while the editor has focus, the sync plugin asks it whether the reader's
 * selection is in the viewport (`_isLocalCursorInView`), and scrolls the selection into view if
 * so. Upstream measured the range from the selection's anchor to its focus, so a selection over a
 * whole document laid out and measured all of it for each character another reader typed. The
 * patched test measures the focus alone: an element next to the focus by the edge of it that the
 * focus touches, and a focus in an empty text node by the nearest node beside it that is not
 * empty text. Where nothing it measures has a box, it answers "out of view".
 * Upstream's range spans the selection only when the anchor comes first, as Mod+A leaves it:
 * when the focus comes first, `setEnd` collapses the range to the focus, so the rows whose focus
 * comes first hold an answer upstream gave as well.
 *
 * Each row calls the function as the plugin does, on a stand-in `this` whose `prosemirrorView`
 * holds only the `_root` the function reads, and records each rect the function reads: the call,
 * and the range or the element it was called on. happy-dom lays nothing out, so the rows give
 * the page a layout of their own: line `i` is `LINE_HEIGHT` px tall at `i * LINE_HEIGHT` px,
 * and the page is scrolled down `SCROLLED_LINES` lines in happy-dom's 1024 x 768 viewport, so
 * lines 100 to 138 are in view, the lines before them above it and the lines after them below
 * it. On a page of blocks, block `i` of the editor is line `i`, whatever it holds. A page of
 * nested or tall blocks, built from its HTML, is laid out by its lines instead: each non-empty
 * text node and each `<br>` is one line, in document order, and an element's box spans its
 * lines. On both, a collapsed range in a non-empty text node has the zero-width caret rect a
 * browser gives it, and one at an element boundary or in an empty text node has none, as a
 * browser gives none at the start of an empty line.
 */

import { expect, test } from "bun:test";
import type { Window } from "happy-dom";
import { ProsemirrorBinding } from "y-prosemirror";
import { withDomWindow } from "./dom-window";

const BLOCKS = 200;
const LINE_HEIGHT = 20;
const LINE_WIDTH = 600;
/** The blocks that are an empty line, `<p><br></p>`, as ProseMirror draws an empty paragraph. */
const EMPTY_LINES = [20, 110, 180];
/**
 * The blocks whose text empty text nodes follow, and how many, as a browser's edit can leave
 * them: a focus in one is a shape ProseMirror's own drawing never makes.
 */
const EMPTY_TEXTS_AFTER = new Map([
  [120, 1],
  [160, 2],
]);
/** The blocks that hold no node at all, `<p></p>`. */
const EMPTY_BLOCKS = [170];
/** How many lines the page is scrolled past, which puts line 100 at the viewport's top. */
const SCROLLED_LINES = 100;
const TEXT_NODE = 3;

/** A boundary point: a node and an offset in it. */
type Point = { node: Node; offset: number };

/** One rect the in-view test read: the call, and the range it was called on, by its two ends. */
type Read = { call: string; start: Point; end: Point };

/** How a page is laid out: the rects a browser gives a range on it, and an element's box. */
type Layout = {
  box: (page: Page, element: Element) => DOMRect;
  rangeRects: (page: Page, range: Range) => DOMRect[];
};

/** The page a row selects in: its window, its document, the editor's root and its layout. */
type Page = { window: Window; document: Document; root: HTMLElement; layout: Layout };

/** Builds a page and runs `run` on it. */
type Build = (run: (page: Page) => void) => Promise<void>;

/** A boundary point of a page, found once the page is built. */
type Locate = (page: Page) => Point;

/**
 * A selection from `anchor` to `focus`, whether the in-view test must read it as in view, and,
 * for a row that names them, each rect it must read, in order, as `described` names them.
 */
type Case = { name: string; anchor: Locate; focus: Locate; inView: boolean; reads?: string[] };

/** The rect of line `index` in the viewport of the scrolled page. */
function lineRect(page: Page, index: number): DOMRect {
  const { DOMRect } = page.window as unknown as typeof globalThis;
  return new DOMRect(0, (index - SCROLLED_LINES) * LINE_HEIGHT, LINE_WIDTH, LINE_HEIGHT);
}

/** The zero-width rect a browser gives a caret on line `index`. */
function caretRect(page: Page, index: number): DOMRect {
  const { DOMRect } = page.window as unknown as typeof globalThis;
  const line = lineRect(page, index);
  return new DOMRect(line.left, line.top, 0, line.height);
}

/** The index of the editor's block that holds `node`, or -1 for the editor's root itself. */
function blockIndex(root: HTMLElement, node: Node): number {
  if (node === root) return -1;
  let at: Node | null = node;
  while (at !== null && at.parentNode !== root) at = at.parentNode;
  if (at === null) throw new Error("the in-view test measured a node outside the editor");
  return Array.prototype.indexOf.call(root.childNodes, at);
}

function isNonEmptyText(node: Node): boolean {
  return node.nodeType === TEXT_NODE && (node as Text).length > 0;
}

/** The lines of `node`, itself included: each non-empty text node and `<br>`, in document order. */
function linesIn(node: Node): Node[] {
  const lines: Node[] = [];
  const walk = (at: Node) => {
    if (isNonEmptyText(at) || at.nodeName === "BR") lines.push(at);
    at.childNodes.forEach(walk);
  };
  walk(node);
  return lines;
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

/** A page of blocks: block `i` of the editor is line `i`, whatever it holds. */
const BLOCK_LAYOUT: Layout = {
  box(page, element) {
    const block = blockIndex(page.root, element);
    if (block >= 0) return lineRect(page, block);
    return union(
      page,
      Array.from(page.root.childNodes, (_, at) => lineRect(page, at))
    );
  },
  rangeRects(page, range) {
    if (range.collapsed) {
      if (!isNonEmptyText(range.startContainer)) return [];
      return [caretRect(page, blockIndex(page.root, range.startContainer))];
    }
    const rects: DOMRect[] = [];
    for (const [index, block] of Array.from(page.root.childNodes).entries()) {
      if (range.intersectsNode(block)) rects.push(lineRect(page, index));
    }
    return rects;
  },
};

/** A page of nested or tall blocks: line `i` is the editor's `i`th line, and a box spans lines. */
const LINE_LAYOUT: Layout = {
  box(page, element) {
    const lines = linesIn(page.root);
    return union(
      page,
      linesIn(element).map((line) => lineRect(page, lines.indexOf(line)))
    );
  },
  rangeRects(page, range) {
    const lines = linesIn(page.root);
    if (range.collapsed) {
      if (!isNonEmptyText(range.startContainer)) return [];
      return [caretRect(page, lines.indexOf(range.startContainer))];
    }
    return lines.flatMap((line, index) =>
      range.intersectsNode(line) ? [lineRect(page, index)] : []
    );
  },
};

/**
 * Runs `run` with the page's layout in place of the three rect methods the in-view test can call
 * - a range's `getClientRects` and `getBoundingClientRect`, and an element's
 * `getBoundingClientRect` - each recording its call in `reads`; then puts back what was there.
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
    return page.layout.rangeRects(page, this);
  });
  replace(Range.prototype, "getBoundingClientRect", function (this: Range) {
    reads.push({
      call: "Range.getBoundingClientRect",
      end: { node: this.endContainer, offset: this.endOffset },
      start: { node: this.startContainer, offset: this.startOffset },
    });
    return union(page, page.layout.rangeRects(page, this));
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
    return page.layout.box(page, this);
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

/**
 * Runs `run` on a page of blocks whose editor holds `BLOCKS` blocks, each `Line <i>`, an empty
 * line or nothing, laid out by blocks.
 */
async function withPage(run: (page: Page) => void): Promise<void> {
  await withDomWindow((window) => {
    const document = window.document as unknown as Document;
    const root = document.createElement("div");
    root.className = "ProseMirror";
    for (let index = 0; index < BLOCKS; index++) {
      const block = document.createElement("p");
      if (EMPTY_LINES.includes(index)) block.appendChild(document.createElement("br"));
      else if (!EMPTY_BLOCKS.includes(index)) {
        block.appendChild(document.createTextNode(`Line ${index}`));
      }
      for (let empty = 0; empty < (EMPTY_TEXTS_AFTER.get(index) ?? 0); empty++) {
        block.appendChild(document.createTextNode(""));
      }
      root.appendChild(block);
    }
    document.body.appendChild(root);
    run({ document, layout: BLOCK_LAYOUT, root, window });
  });
}

/** Builds a page of nested or tall blocks whose editor holds `html`, laid out by its lines. */
function linesPage(html: string): Build {
  return (run) =>
    withDomWindow((window) => {
      const document = window.document as unknown as Document;
      const root = document.createElement("div");
      root.className = "ProseMirror";
      root.innerHTML = html;
      document.body.appendChild(root);
      run({ document, layout: LINE_LAYOUT, root, window });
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
  return inBlock(index, 0);
}

/** An element boundary in block `index`: before its child `offset`, or after its last. */
function inBlock(index: number, offset: number): Locate {
  return inNode([index], offset);
}

/** The first of the empty text nodes that follow the text of block `index` (`EMPTY_TEXTS_AFTER`). */
function inEmptyText(index: number): Locate {
  return (page) => {
    const empty = textOf(page, index).nextSibling;
    if (empty === null) throw new Error(`no empty text node follows the text of block ${index}`);
    return { node: empty, offset: 0 };
  };
}

/** An element boundary in the editor's root: before its block `offset`, or after its last. */
function inRoot(offset: number): Locate {
  return inNode([], offset);
}

/** `offset` in the node reached from the editor's root through the child at each of `path`. */
function inNode(path: readonly number[], offset: number): Locate {
  return (page) => {
    let node: Node = page.root;
    for (const index of path) {
      const child = node.childNodes[index];
      if (child === undefined) throw new Error(`the editor holds no node at ${path.join(" > ")}`);
      node = child;
    }
    return { node, offset };
  };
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

/** `node`, or the first sibling from it on, after it or before it, that is not an empty text node. */
function skipEmptyText(node: Node | null, sibling: "nextSibling" | "previousSibling"): Node | null {
  let at = node;
  while (at !== null && at.nodeType === TEXT_NODE && !isNonEmptyText(at)) at = at[sibling];
  return at;
}

/**
 * The node that bounds what the in-view test may measure for a focus at `focus`: the text node
 * the focus is in, or, at an element boundary or in an empty text node, the nearest node beside
 * the focus that is not an empty text node - the first after it, else the last before it.
 */
function focusOwnNode(focus: Point): Node {
  const { node, offset } = focus;
  if (isNonEmptyText(node)) return node;
  const empty = node.nodeType === TEXT_NODE;
  const next = empty ? node.nextSibling : (node.childNodes[offset] ?? null);
  const previous = empty ? node.previousSibling : (node.childNodes[offset - 1] ?? null);
  return skipEmptyText(next, "nextSibling") ?? skipEmptyText(previous, "previousSibling") ?? node;
}

/** The text the range of `read` spans. */
function spanned(page: Page, read: Read): string {
  const range = page.document.createRange();
  range.setStart(read.start.node, read.start.offset);
  range.setEnd(read.end.node, read.end.offset);
  return range.toString();
}

/** `read` named as a row lists it: a range by its length, an element by its tag and its lines. */
function described(page: Page, read: Read): string {
  if (read.call !== "Element.getBoundingClientRect") return `${spanned(page, read).length} chars`;
  const element = read.start.node.childNodes[read.start.offset];
  if (element === undefined) throw new Error("the in-view test measured an element it left");
  return `<${element.nodeName}> of ${linesIn(element).length} lines`;
}

/**
 * Each read whose range starts before the focus and its own node, or ends after them, with the
 * text it spans. The focus stands outside its own node when it is in an empty text node.
 */
function readsBeyond(page: Page, reads: Read[], focus: Point): string[] {
  const around = page.document.createRange();
  around.selectNode(focusOwnNode(focus));
  if (around.comparePoint(focus.node, focus.offset) < 0) {
    around.setStart(focus.node, focus.offset);
  } else if (around.comparePoint(focus.node, focus.offset) > 0) {
    around.setEnd(focus.node, focus.offset);
  }
  const beyond: string[] = [];
  for (const read of reads) {
    const inside =
      around.isPointInRange(read.start.node, read.start.offset) &&
      around.isPointInRange(read.end.node, read.end.offset);
    if (inside) continue;
    const text = spanned(page, read);
    const opening = JSON.stringify(text.slice(0, 20));
    beyond.push(`${read.call} over ${text.length} characters from ${opening}`);
  }
  return beyond;
}

/**
 * Holds each case, on the page `build` builds, to its answer, to reading no rect beyond its
 * focus's own node (`beyond`), and to the rects it names, if any: all in one assertion, so a
 * failure shows the answer and each rect read.
 */
async function holds(cases: readonly Case[], build: Build = withPage): Promise<void> {
  await build((page) => {
    for (const { anchor, focus, inView, name, reads } of cases) {
      const at = focus(page);
      const asked = askInView(page, anchor(page), at);
      expect(asked.reads.length, `${name}: the rects the in-view test read`).toBeGreaterThan(0);
      const beyond = readsBeyond(page, asked.reads, at);
      const named = reads && asked.reads.map((read) => described(page, read));
      expect({ beyond, inView: asked.inView, reads: named }, name).toEqual({
        beyond: [],
        inView,
        reads,
      });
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
    {
      anchor: inText(199, 3),
      focus: inRoot(40),
      inView: false,
      name: "a selection from block 199 back to the editor's root before block 40",
      reads: ["0 chars", "<P> of 1 lines"],
    },
  ]);
});

/** `<p>Line <i></p>` for each `i` from `from` up to `to`. */
function paragraphs(from: number, to: number): string {
  return Array.from({ length: to - from }, (_, at) => `<p>Line ${from + at}</p>`).join("");
}

/** `<li><p>Item <i></p></li>` for each `i` from `from` up to `to`. */
function items(from: number, to: number): string {
  return Array.from({ length: to - from }, (_, at) => `<li><p>Item ${from + at}</p></li>`).join("");
}

/** A quote holding a list item that holds `outer` and a list of one item that holds `inner`. */
function nested(inner: string): string {
  return `<blockquote><ul><li><p>outer</p><ul><li><p>${inner}</p></li></ul></li></ul></blockquote>`;
}

/**
 * Lines 0 to 49 are paragraphs, then the editor's root child 50 is a list of 100 items, lines 50
 * to 149, above the viewport at its top and below it at its bottom, then 50 more paragraphs.
 */
const TALL_LIST = `${paragraphs(0, 50)}<ul>${items(50, 150)}</ul>${paragraphs(150, 200)}`;
/** 50 paragraphs, then a last block that is a list of 150 items, lines 50 to 199. */
const TALL_LAST_LIST = `${paragraphs(0, 50)}<ul>${items(50, 200)}</ul>`;
/** 160 paragraphs, then the nested blocks as root child 160, lines 160 and 161, then 38 more. */
const DEEP_TEXT = `${paragraphs(0, 160)}${nested("Deep text")}${paragraphs(162, 200)}`;
/**
 * 120 paragraphs, then the nested blocks as root child 120, its deepest an empty line, lines 120
 * and 121, then 78 more paragraphs: the last block is root child 198.
 */
const DEEP_EMPTY_LINE = `${paragraphs(0, 120)}${nested("<br>")}${paragraphs(122, 200)}`;
/** The path from root child `block` of `nested` to its inner paragraph. */
const innerParagraph = (block: number) => [block, 0, 0, 1, 0, 0];

test("a focus at an element boundary next to a tall list is classed by the edge the focus touches", async () => {
  await holds(
    [
      {
        anchor: inRoot(50),
        focus: inRoot(50),
        inView: false,
        name: "a caret in the editor's root before a list that straddles the viewport, its top above it",
      },
    ],
    linesPage(TALL_LIST)
  );
  await holds(
    [
      {
        anchor: inRoot(51),
        focus: inRoot(51),
        inView: false,
        name: "a caret in the editor's root after a last list that straddles the viewport, its bottom below it",
      },
    ],
    linesPage(TALL_LAST_LIST)
  );
});

test("a focus at the start of a list item is classed by the top edge of its first paragraph", async () => {
  await holds(
    [
      {
        anchor: inNode([0, 0], 0),
        focus: inNode([50, 60], 0),
        inView: true,
        name: "a selection from line 0 to the start of item 110, in view",
      },
      {
        anchor: inNode([80, 0], 0),
        focus: inNode([50, 10], 0),
        inView: false,
        name: "a selection from line 179 back to the start of item 60, above the viewport",
      },
    ],
    linesPage(TALL_LIST)
  );
});

test("a focus deep in nested blocks reads its own caret, or the box of the empty line it starts", async () => {
  await holds(
    [
      {
        anchor: inNode([0, 0], 0),
        focus: inNode([...innerParagraph(160), 0], 3),
        inView: false,
        name: "a selection from line 0 into the nested text on line 161",
        reads: ["0 chars"],
      },
    ],
    linesPage(DEEP_TEXT)
  );
  await holds(
    [
      {
        anchor: inNode([198, 0], 2),
        focus: inNode(innerParagraph(120), 0),
        inView: true,
        name: "a selection from line 199 back to the start of the nested empty line 121",
        reads: ["0 chars", "<BR> of 1 lines"],
      },
    ],
    linesPage(DEEP_EMPTY_LINE)
  );
});

test("a focus in an empty text node is classed by the nearest node beside it that is not empty text", async () => {
  await holds([
    {
      anchor: inEmptyText(160),
      focus: inEmptyText(160),
      inView: false,
      name: "a caret in the first of two empty text nodes after the text of block 160",
    },
    {
      anchor: inEmptyText(120),
      focus: inEmptyText(120),
      inView: true,
      name: "a caret in the empty text node after the text of block 120",
    },
    {
      anchor: inBlock(160, 1),
      focus: inBlock(160, 1),
      inView: false,
      name: "a caret in block 160 between its text and its two empty text nodes",
    },
  ]);
});

test("a focus where nothing the in-view test measures has a box reads as out of view", async () => {
  await holds([
    {
      anchor: atBlockStart(170),
      focus: atBlockStart(170),
      inView: false,
      name: "a caret in block 170, which holds no node",
    },
  ]);
});

test("the in-view test makes one range for its binding, however often the binding asks", async () => {
  await withPage((page) => {
    let made = 0;
    const root = {
      createRange: () => {
        made += 1;
        return page.document.createRange();
      },
      getSelection: () => page.document.getSelection(),
    };
    const binding = { prosemirrorView: { _root: root } };
    const answers = [inText(105, 1), inText(160, 2), atBlockStart(110)].map((locate) => {
      const { node, offset } = locate(page);
      page.document.getSelection()?.collapse(node, offset);
      return withLayout(page, [], () =>
        ProsemirrorBinding.prototype._isDomSelectionInView.call(binding)
      );
    });
    expect({ answers, made }).toEqual({ answers: [true, false, true], made: 1 });
  });
});
