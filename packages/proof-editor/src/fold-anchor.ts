export const OUTLINE_HIDDEN_ATTR = "data-outline-hidden";
export const OUTLINE_ZOOMED_ATTR = "data-outline-zoomed";
export const OUTLINE_ZOOM_IN_ATTR = "data-outline-zoom-in";
export const OUTLINE_ZOOM_OUT_ATTR = "data-outline-zoom-out";

const HIDDEN = `[${OUTLINE_HIDDEN_ATTR}]`;

export function zoomHides(element: Element): boolean {
  if (element.closest(`[${OUTLINE_ZOOM_OUT_ATTR}]`) !== null) return true;
  const zoomed = element.closest(`[${OUTLINE_ZOOMED_ATTR}]`);
  if (zoomed === null || zoomed === element) return false;
  let top = element;
  while (top.parentElement !== null && top.parentElement !== zoomed) top = top.parentElement;
  return !top.hasAttribute(OUTLINE_ZOOM_IN_ATTR);
}

const START_TO_END = 1;
const END_TO_START = 3;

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

export function openSourceAround(words: Element): void {
  const source = words.closest("details");
  if (source?.open === false) source.open = true;
}

function scrollPaddingOf(style: CSSStyleDeclaration): number {
  return (
    (Number.parseFloat(style.scrollPaddingTop) || 0) +
    (Number.parseFloat(style.scrollPaddingBottom) || 0)
  );
}

function roomAround(element: Element): number {
  const view = element.ownerDocument.defaultView;
  if (view === null) return Number.POSITIVE_INFINITY;
  for (let box = element.parentElement; box !== null; box = box.parentElement) {
    const style = view.getComputedStyle(box);
    const scrolls = style.overflowY === "auto" || style.overflowY === "scroll";
    if (scrolls && box.scrollHeight > box.clientHeight) {
      return box.clientHeight - scrollPaddingOf(style);
    }
  }
  return (
    view.innerHeight - scrollPaddingOf(view.getComputedStyle(element.ownerDocument.documentElement))
  );
}

export function scrollAnchorIntoView(element: Element): void {
  const anchor = foldAnchor(element);
  const tall = anchor.getBoundingClientRect().height > roomAround(anchor);
  anchor.scrollIntoView({ behavior: "auto", block: tall ? "start" : "center" });
}

export function rangeBoxOutsideFolds(range: Range): DOMRect {
  const common = range.commonAncestorContainer;
  const element = common.nodeType === 1 ? (common as Element) : common.parentElement;
  if (element === null) return range.getBoundingClientRect();
  if (element.closest(HIDDEN) !== null) return foldAnchor(element).getBoundingClientRect();
  if (element.querySelector(HIDDEN) === null) return range.getBoundingClientRect();
  const boxes: DOMRect[] = [];
  const visible = element.ownerDocument.createRange();
  const run = element.ownerDocument.createRange();
  visible.setStart(range.startContainer, range.startOffset);
  const inRuns = new Set<Element>();
  for (const hidden of element.querySelectorAll(HIDDEN)) {
    if (inRuns.has(hidden) || hidden.parentElement?.closest(HIDDEN)) continue;
    let last = hidden;
    inRuns.add(hidden);
    for (let next = last.nextElementSibling; next?.hasAttribute(OUTLINE_HIDDEN_ATTR); ) {
      last = next;
      inRuns.add(next);
      next = next.nextElementSibling;
    }
    run.setStartBefore(hidden);
    run.setEndAfter(last);
    if (
      range.compareBoundaryPoints(START_TO_END, run) <= 0 ||
      range.compareBoundaryPoints(END_TO_START, run) >= 0
    )
      continue;
    visible.setEndBefore(hidden);
    if (!visible.collapsed) boxes.push(visible.getBoundingClientRect());
    boxes.push(hidden.getBoundingClientRect());
    visible.setStartAfter(last);
  }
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
