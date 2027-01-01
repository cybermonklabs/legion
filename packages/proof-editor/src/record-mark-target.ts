import type { EditorView } from "@milkdown/kit/prose/view";
import { findRecordMark } from "./record-mark-retype";

const MARK_SELECTOR = "span[data-proof][data-id], span[data-dispatch][data-id]";

export function asElement(target: EventTarget | null): Element | null {
  return target !== null && typeof (target as Partial<Element>).closest === "function"
    ? (target as Element)
    : null;
}

function markIdsAround(view: EditorView, target: EventTarget | null): string[] {
  const ids: string[] = [];
  let span = asElement(target)?.closest<HTMLElement>(MARK_SELECTOR) ?? null;
  while (span !== null && view.dom.contains(span)) {
    if (span.dataset.id) ids.push(span.dataset.id);
    span = span.parentElement?.closest<HTMLElement>(MARK_SELECTOR) ?? null;
  }
  return ids;
}

function rangeSize(view: EditorView, markId: string): number {
  const held = findRecordMark(view.state.doc, markId);
  if (held === null) return Number.POSITIVE_INFINITY;
  return held.ranges.reduce((size, { from, to }) => size + to - from, 0);
}

export function markIdAt(view: EditorView, target: EventTarget | null): string | null {
  const [innermost, ...outer] = markIdsAround(view, target);
  if (innermost === undefined) return null;
  if (outer.length === 0) return innermost;
  let narrowest = innermost;
  let smallest = rangeSize(view, innermost);
  for (const id of outer) {
    const size = rangeSize(view, id);
    if (size < smallest) {
      narrowest = id;
      smallest = size;
    }
  }
  return narrowest;
}
