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
