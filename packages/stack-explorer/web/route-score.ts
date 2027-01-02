import type { Point, Rect } from "./view-layout";

export interface Legibility {
  crossings: number;
  parallel: number;
  detours: number;
  labels: number;
  behind: number;
  bends: number;
}
interface Run {
  key: string;
  vertical: boolean;
  at: number;
  low: number;
  high: number;
}

const runsOf = (key: string, points: Point[]) => {
  const runs: Run[] = [];
  for (let i = 1; i < points.length; i++) {
    const a = points[i - 1],
      b = points[i];
    const vertical = Math.abs(a.x - b.x) < 0.01;
    const run = {
      key,
      vertical,
      at: vertical ? a.x : a.y,
      low: Math.min(vertical ? a.y : a.x, vertical ? b.y : b.x),
      high: Math.max(vertical ? a.y : a.x, vertical ? b.y : b.x),
    };
    if (run.high - run.low < 0.01) continue;
    const last = runs.at(-1);
    if (last && last.vertical === vertical && Math.abs(last.at - run.at) < 0.01) {
      last.low = Math.min(last.low, run.low);
      last.high = Math.max(last.high, run.high);
    } else runs.push(run);
  }
  return runs;
};
const gap = (rect: Rect, run: Run) => {
  const across = run.vertical
    ? Math.max(0, rect.x - run.at, run.at - rect.x - rect.w)
    : Math.max(0, rect.y - run.at, run.at - rect.y - rect.h);
  const along = run.vertical
    ? Math.max(0, rect.y - run.high, run.low - rect.y - rect.h)
    : Math.max(0, rect.x - run.high, run.low - rect.x - rect.w);
  return Math.hypot(across, along);
};

export const under = (rect: { x: number; y: number; w: number; h: number }, run: Run) =>
  run.vertical
    ? run.at > rect.x + 1 &&
      run.at < rect.x + rect.w - 1 &&
      run.low < rect.y + 1 &&
      run.high > rect.y + rect.h - 1
    : run.at > rect.y + 1 &&
      run.at < rect.y + rect.h - 1 &&
      run.low < rect.x + 1 &&
      run.high > rect.x + rect.w - 1;
export function legibility(
  routes: Map<string, Point[]>,
  labels: Map<string, Rect>,
  ends: Map<string, [Rect, Rect]>,
  cards: Map<string, Rect>
): Legibility {
  const score: Legibility = {
    crossings: 0,
    parallel: 0,
    detours: 0,
    labels: 0,
    behind: 0,
    bends: 0,
  };
  const byLine = new Map([...routes].map(([key, points]) => [key, runsOf(key, points)]));
  const all = [...byLine.values()].flat();
  for (const [i, a] of all.entries())
    for (let j = i + 1; j < all.length; j++) {
      const b = all[j];
      if (a.key === b.key) continue;
      if (a.vertical !== b.vertical) {
        const [v, h] = a.vertical ? [a, b] : [b, a];
        if (v.at > h.low + 0.5 && v.at < h.high - 0.5 && h.at > v.low + 0.5 && h.at < v.high - 0.5)
          score.crossings++;
      } else if (
        Math.abs(a.at - b.at) <= 6 + 1e-6 &&
        Math.min(a.high, b.high) - Math.max(a.low, b.low) >= 20 - 1e-6
      )
        score.parallel++;
    }
  for (const [key, points] of routes) {
    score.bends += Math.max(0, (byLine.get(key)?.length ?? 1) - 1);
    const pair = ends.get(key);
    if (pair) {
      const x0 = Math.min(pair[0].x, pair[1].x),
        y0 = Math.min(pair[0].y, pair[1].y);
      const x1 = Math.max(pair[0].x + pair[0].w, pair[1].x + pair[1].w),
        y1 = Math.max(pair[0].y + pair[0].h, pair[1].y + pair[1].h);
      if (points.some((p) => Math.max(x0 - p.x, p.x - x1, y0 - p.y, p.y - y1) > 40))
        score.detours++;
    }
    const own = byLine.get(key) ?? [];
    for (const run of own)
      for (const [id, box] of cards) {
        if (key.split("⇄").includes(id)) continue;
        const [lo, hi, a0, a1] = run.vertical
          ? [box.x, box.x + box.w, box.y, box.y + box.h]
          : [box.y, box.y + box.h, box.x, box.x + box.w];
        if (
          run.at > lo + 0.5 &&
          run.at < hi - 0.5 &&
          Math.min(run.high, a1 - 0.5) - Math.max(run.low, a0 + 0.5) > 0
        )
          score.behind++;
      }
    const label = labels.get(key);
    if (!label) {
      score.labels++;
      continue;
    }
    let other = Infinity;
    for (const run of all) if (run.key !== key) other = Math.min(other, gap(label, run));
    if (!own.some((run) => under(label, run)) || other < 6) score.labels++;
  }
  return score;
}

export function moreLegible(b: Legibility, a: Legibility) {
  const rules = ["parallel", "detours", "labels", "behind", "crossings"] as const;
  if (rules.some((rule) => b[rule] > a[rule])) return false;
  const faults = (s: Legibility) => s.parallel + s.detours + s.labels + s.behind;
  return faults(b) < faults(a) || b.crossings < a.crossings;
}
