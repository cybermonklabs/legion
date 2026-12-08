/** The attribute the outliner's folds put on each block they hide (`./outliner-folds.ts`), beside
 *  `hidden="until-found"`, which the browser draws as `content-visibility: hidden`
 *  (`./outliner.css`). */
export const OUTLINE_HIDDEN_ATTR = "data-outline-hidden";

const HIDDEN = `[${OUTLINE_HIDDEN_ATTR}]`;

/**
 * The element whose layout stands for `element` where folds hide it: the outermost
 * ancestor-or-self that carries `OUTLINE_HIDDEN_ATTR`, or `element` itself where none does.
 *
 * A reader of a box measures this element rather than `element`, for two reasons. A box read
 * inside hidden content makes the browser lay that content out for the read, which it skips
 * otherwise: one read for each block a fold hides, at each update, is a cost that grows with the
 * fold. And that box gives a wrong place: the hidden block is a box of no height where its fold
 * closes, and what it holds is laid out below it, over the visible blocks that follow the fold.
 * The hidden block stands where its fold closes, and the outermost one has no hidden ancestor, so
 * reading its box lays out nothing hidden.
 *
 * It reads no layout and no style: it walks the ancestors with `closest`.
 */
export function foldAnchor(element: Element): Element {
  let anchor = element;
  for (
    let hidden = element.closest(HIDDEN);
    hidden !== null;
    hidden = hidden.parentElement?.closest(HIDDEN) ?? null
  ) {
    anchor = hidden;
  }
  return anchor;
}

/**
 * The box of `range` in viewport coordinates, as `Range.getBoundingClientRect` gives it, except
 * that what a fold hides is measured at its fold (`foldAnchor`): each outermost hidden block the
 * range meets stands at its own box, where its fold closes, and only the words around those
 * blocks are measured as a range. So an end inside a fold stands at that fold, as the selection
 * bar's ends do, and no part of the read lays out hidden content.
 *
 * A part with no width and no height, such as a range across block boundaries alone gives, is
 * left out, and a range with no drawn part has an empty box.
 */
export function rangeBoxOutsideFolds(range: Range): DOMRect {
  const common = range.commonAncestorContainer;
  const element = common.nodeType === 1 ? (common as Element) : common.parentElement;
  if (element === null) return range.getBoundingClientRect();
  if (element.closest(HIDDEN) !== null) return foldAnchor(element).getBoundingClientRect();
  if (element.querySelector(HIDDEN) === null) return range.getBoundingClientRect();
  const boxes: DOMRect[] = [];
  const visible = element.ownerDocument.createRange();
  visible.setStart(range.startContainer, range.startOffset);
  // The hidden blocks of one fold are boxes of no height at the same place, where it closes, so a
  // run of them with no visible words between them is measured once.
  let atFold = false;
  for (const hidden of element.querySelectorAll(HIDDEN)) {
    if (hidden.parentElement?.closest(HIDDEN) || !range.intersectsNode(hidden)) continue;
    // A range that starts inside `hidden` collapses here, onto the boundary before it.
    visible.setEndBefore(hidden);
    if (!visible.collapsed) {
      boxes.push(visible.getBoundingClientRect());
      atFold = false;
    }
    if (!atFold) boxes.push(hidden.getBoundingClientRect());
    atFold = true;
    visible.setStartAfter(hidden);
  }
  // A range that ends inside the last hidden block collapses here, onto its end.
  visible.setEnd(range.endContainer, range.endOffset);
  if (!visible.collapsed) boxes.push(visible.getBoundingClientRect());
  const drawn = boxes.filter((box) => box.width > 0 || box.height > 0);
  const Box = element.ownerDocument.defaultView?.DOMRect ?? DOMRect;
  if (drawn.length === 0) return new Box();
  const left = Math.min(...drawn.map((box) => box.left));
  const top = Math.min(...drawn.map((box) => box.top));
  const right = Math.max(...drawn.map((box) => box.right));
  const bottom = Math.max(...drawn.map((box) => box.bottom));
  return new Box(left, top, right - left, bottom - top);
}
