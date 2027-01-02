import { cardClearance } from "./legible-routes";
import type { Point, Rect } from "./view-layout";

const epsilon = 0.05;
const overlap = (a: number, endA: number, b: number, endB: number) =>
  Math.min(endA, endB) - Math.max(a, b);
const distance = (a: Rect, b: Rect) =>
  Math.max(0, a.x - b.x - b.w, b.x - a.x - a.w, a.y - b.y - b.h, b.y - a.y - a.h);

export function hasSpacingFinding(
  cards: Rect[],
  frame: Rect | null,
  routes: Map<string, Rect[]>,
  labels: Map<string, Rect>,
  changedRoute?: string
) {
  if (
    !changedRoute &&
    cards.some((a, i) => cards.slice(i + 1).some((b) => distance(a, b) <= epsilon))
  )
    return true;
  const runs = [...routes].flatMap(([key, parts]) =>
    parts.filter((part) => part.w + part.h > epsilon).map((part) => ({ key, ...part }))
  );
  const shapes = frame ? [...cards, frame] : cards;
  for (const [i, a] of runs.entries()) {
    const horizontal = a.h <= epsilon;
    if (
      (!changedRoute || a.key === changedRoute) &&
      shapes.some((b) =>
        horizontal
          ? (Math.abs(a.y - b.y) <= epsilon || Math.abs(a.y - b.y - b.h) <= epsilon) &&
            overlap(a.x, a.x + a.w, b.x, b.x + b.w) > epsilon
          : (Math.abs(a.x - b.x) <= epsilon || Math.abs(a.x - b.x - b.w) <= epsilon) &&
            overlap(a.y, a.y + a.h, b.y, b.y + b.h) > epsilon
      )
    )
      return true;
    if (
      runs
        .slice(i + 1)
        .some(
          (b) =>
            a.key !== b.key &&
            (!changedRoute || a.key === changedRoute || b.key === changedRoute) &&
            horizontal === b.h <= epsilon &&
            (horizontal
              ? Math.abs(a.y - b.y) < 8 - epsilon &&
                overlap(a.x, a.x + a.w, b.x, b.x + b.w) > epsilon
              : Math.abs(a.x - b.x) < 8 - epsilon &&
                overlap(a.y, a.y + a.h, b.y, b.y + b.h) > epsilon)
        )
    )
      return true;
  }
  for (const [key, label] of labels) {
    if (
      routes.get(key)?.some((part) => distance(part, label) <= 3 + epsilon) &&
      runs.some(
        (part) =>
          part.key !== key &&
          (!changedRoute || key === changedRoute || part.key === changedRoute) &&
          distance(part, label) < 6 - epsilon
      )
    )
      return true;
  }
  return false;
}

export function labelDetours(
  cards: Rect[],
  routes: Map<string, Point[]>,
  labels: Map<string, Rect>
): string[] {
  const found: string[] = [];
  const bounds = (a: Point, b: Point): Rect => ({
    x: Math.min(a.x, b.x),
    y: Math.min(a.y, b.y),
    w: Math.abs(a.x - b.x),
    h: Math.abs(a.y - b.y),
  });
  for (const [key, points] of routes) {
    const label = labels.get(key);
    if (!label || points.length < 6) continue;
    const hasDetour = points.some((start, i) => {
      const next = points[i + 1];
      if (!next) return false;
      const axis = start.y === next.y ? "y" : "x";
      return points.slice(i + 5).some((end, offset) => {
        const j = i + 5 + offset;
        if (end[axis] !== start[axis] || points[j - 1][axis] !== end[axis]) return false;
        const chord = bounds(start, end);
        if (chord.w + chord.h <= epsilon || distance(chord, label) <= 3 + epsilon) return false;
        const blocked = cards.some((card) =>
          axis === "y"
            ? chord.y > card.y - cardClearance &&
              chord.y < card.y + card.h + cardClearance &&
              overlap(chord.x, chord.x + chord.w, card.x, card.x + card.w) > epsilon
            : chord.x > card.x - cardClearance &&
              chord.x < card.x + card.w + cardClearance &&
              overlap(chord.y, chord.y + chord.h, card.y, card.y + card.h) > epsilon
        );
        return (
          !blocked &&
          points
            .slice(i + 2, j)
            .some((point, k) => distance(bounds(points[i + k + 1], point), label) <= 3 + epsilon)
        );
      });
    });
    if (hasDetour) found.push(key);
  }
  return found;
}
