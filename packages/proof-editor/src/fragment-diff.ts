import type { Fragment, Node } from "@milkdown/kit/prose/model";
import { blockIdOf } from "./editor/schema/block-ids";

export function fragmentDiff(
  a: Fragment,
  b: Fragment
): { start: number; endA: number; endB: number } | null {
  const start = a.findDiffStart(b);
  const end = start === null ? null : a.findDiffEnd(b);
  if (start === null || end === null) return null;
  const overlap = Math.max(0, start - Math.min(end.a, end.b));
  return { start, endA: end.a + overlap, endB: end.b + overlap };
}

export function readingDiff(
  a: Fragment,
  b: Fragment
): { start: number; endA: number; endB: number } | null {
  const start = readingDiffStart(a, b, 0);
  const end = start === null ? null : readingDiffEnd(a, b, a.size, b.size);
  if (start === null || end === null) return null;
  const overlap = Math.max(0, start - Math.min(end.a, end.b));
  return { start, endA: end.a + overlap, endB: end.b + overlap };
}

function sameAsRead(a: Node, b: Node): boolean {
  return b.hasMarkup(
    a.type,
    a.type.name === "heading" ? { ...a.attrs, id: b.attrs.id } : a.attrs,
    a.marks
  );
}

function readingDiffStart(a: Fragment, b: Fragment, pos: number): number | null {
  let at = pos;
  for (let index = 0; ; index += 1) {
    if (index === a.childCount || index === b.childCount)
      return a.childCount === b.childCount ? null : at;
    const childA = a.child(index);
    const childB = b.child(index);
    if (childA === childB) {
      at += childA.nodeSize;
      continue;
    }
    if (!sameAsRead(childA, childB)) return at;
    if (childA.isText && childA.text !== childB.text) {
      const textA = childA.text ?? "";
      const textB = childB.text ?? "";
      let same = 0;
      while (same < textA.length && textA[same] === textB[same]) same += 1;
      return at + same;
    }
    if (childA.content.size > 0 || childB.content.size > 0) {
      const inner = readingDiffStart(childA.content, childB.content, at + 1);
      if (inner !== null) return inner;
    }
    at += childA.nodeSize;
  }
}

function readingDiffEnd(
  a: Fragment,
  b: Fragment,
  posA: number,
  posB: number
): { a: number; b: number } | null {
  let atA = posA;
  let atB = posB;
  for (let indexA = a.childCount, indexB = b.childCount; ; ) {
    if (indexA === 0 || indexB === 0) return indexA === indexB ? null : { a: atA, b: atB };
    indexA -= 1;
    indexB -= 1;
    const childA = a.child(indexA);
    const childB = b.child(indexB);
    const size = childA.nodeSize;
    if (childA === childB) {
      atA -= size;
      atB -= size;
      continue;
    }
    if (!sameAsRead(childA, childB)) return { a: atA, b: atB };
    if (childA.isText && childA.text !== childB.text) {
      const textA = childA.text ?? "";
      const textB = childB.text ?? "";
      let same = 0;
      const shorter = Math.min(textA.length, textB.length);
      while (same < shorter && textA[textA.length - same - 1] === textB[textB.length - same - 1]) {
        same += 1;
        atA -= 1;
        atB -= 1;
      }
      return { a: atA, b: atB };
    }
    if (childA.content.size > 0 || childB.content.size > 0) {
      const inner = readingDiffEnd(childA.content, childB.content, atA - 1, atB - 1);
      if (inner !== null) return inner;
    }
    atA -= size;
    atB -= size;
  }
}

export function isInlineChange(
  before: Node,
  after: Node,
  start: number,
  endA: number,
  endB: number
): boolean {
  const $start = before.resolve(start);
  const $after = after.resolve(start);
  return (
    $start.parent.isTextblock &&
    $start.sameParent(before.resolve(endA)) &&
    $after.parent.isTextblock &&
    $after.sameParent(after.resolve(endB)) &&
    blockIdOf($after.parent) === blockIdOf($start.parent)
  );
}
