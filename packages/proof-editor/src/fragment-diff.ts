import type { Fragment } from "@milkdown/kit/prose/model";

/**
 * Where `a` and `b` differ, as the one replacement that turns `a` into `b`: from `start` to `endA`
 * in `a`, and from `start` to `endB` in `b`; null where the two are equal. Where a run is repeated
 * on both sides of the change - a letter inserted after the same letter, or one of two such letters
 * deleted - the comparison from the end runs back past the start the comparison from the front
 * found. Both ends then move forward by that overlap, as prosemirror-view's own reading of a DOM
 * change does (`findDiff`), so neither end comes before `start`.
 */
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
