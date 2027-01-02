import { type Point, type Rect, touches } from "./view-layout";

const bounds = (a: Point, b: Point): Rect => ({
  x: Math.min(a.x, b.x),
  y: Math.min(a.y, b.y),
  w: Math.abs(a.x - b.x),
  h: Math.abs(a.y - b.y),
});
export const within = (rect: Rect, area: Rect, inset = 1) =>
  rect.x >= area.x + inset &&
  rect.y >= area.y + inset &&
  rect.x + rect.w <= area.x + area.w - inset &&
  rect.y + rect.h <= area.y + area.h - inset;
const routeClearance = 8;
export const labelClearance = 6;
export function closeParallel(run: Rect, other: Rect) {
  if (run.w === 0 && other.w === 0)
    return (
      Math.abs(run.x - other.x) < routeClearance - 1e-6 &&
      Math.min(run.y + run.h, other.y + other.h) > Math.max(run.y, other.y) + 1e-6
    );
  if (run.h === 0 && other.h === 0)
    return (
      Math.abs(run.y - other.y) < routeClearance - 1e-6 &&
      Math.min(run.x + run.w, other.x + other.w) > Math.max(run.x, other.x) + 1e-6
    );
  return false;
}
const followsFrame = (run: Rect, frame: Rect[]) =>
  frame.some(
    (border) =>
      ((border.w === 0 && run.w === 0) || (border.h === 0 && run.h === 0)) &&
      touches(border, run, 3)
  );
const shorten = (points: Point[]) =>
  points.filter((p, i) => {
    const a = points[i - 1],
      b = points[i + 1];
    return !a || !b || !((p.x === a.x && p.x === b.x) || (p.y === a.y && p.y === b.y));
  });

function orthogonalPath(
  start: Point,
  end: Point,
  area: Rect,
  obstacles: Rect[],
  frame: Rect[],
  parallel?: Rect[],
  keepOut: Rect[] = []
) {
  const padding = parallel ? 3 : 0.8;
  const grid = (a: number, b: number, axis: "x" | "y", span: "w" | "h") => {
    const low = area[axis] + 2,
      high = area[axis] + area[span] - 2;
    const positions = new Set([a, b, low, high]);
    for (let at = area[axis] + 12; at < high; at += 12) positions.add(at);
    const addAround = (r: Rect, gap: number) => {
      for (const at of [r[axis] - gap, r[axis] + r[span] + gap])
        if (at >= low && at <= high) positions.add(at);
    };
    for (const r of obstacles) addAround(r, padding + 1);
    for (const r of keepOut) addAround(r, 2);
    for (const r of parallel ?? []) {
      if (r[span] === 0) addAround(r, routeClearance);
    }
    return [...positions].sort((x, y) => x - y);
  };
  const xs = grid(start.x, end.x, "x", "w"),
    ys = grid(start.y, end.y, "y", "h");
  const onAxis = (positions: number[], axis: "x" | "y", span: "w" | "h") =>
    positions.map((at) => ({
      boxes: obstacles.filter(
        (box) => at > box[axis] - padding && at < box[axis] + box[span] + padding
      ),
      keepOut: keepOut.filter(
        (rect) => at > rect[axis] - 0.8 && at < rect[axis] + rect[span] + 0.8
      ),
      parallel: (parallel ?? []).filter(
        (run) => run[span] === 0 && Math.abs(at - run[axis]) < routeClearance
      ),
    }));
  const vertical = onAxis(xs, "x", "w"),
    horizontal = onAxis(ys, "y", "h");
  const columns = xs.length;
  const key = (p: Point) => ys.indexOf(p.y) * columns + xs.indexOf(p.x);
  const point = (index: number) => ({ x: xs[index % columns], y: ys[Math.floor(index / columns)] });
  const first = key(start),
    last = key(end);
  const prior = new Int32Array(columns * ys.length).fill(-1);
  const queue = [first];
  prior[first] = first;
  for (let i = 0; i < queue.length && prior[last] === -1; i++) {
    const index = queue[i],
      a = point(index),
      col = index % columns;
    const neighbors = [
      index - columns,
      index + columns,
      ...(col ? [index - 1] : []),
      ...(col < columns - 1 ? [index + 1] : []),
    ];
    for (const next of neighbors) {
      if (next < 0 || next >= prior.length || prior[next] !== -1) continue;
      const b = point(next),
        run = bounds(a, b);
      const nearby = a.x === b.x ? vertical[col] : horizontal[Math.floor(index / columns)];
      if (nearby.boxes.some((box) => touches(box, run, padding)) || followsFrame(run, frame))
        continue;
      if (
        nearby.keepOut.some((rect) => touches(rect, run, 0.8)) ||
        nearby.parallel.some((other) => closeParallel(run, other))
      )
        continue;
      prior[next] = index;
      queue.push(next);
    }
  }
  if (prior[last] === -1) return null;
  const path = [end];
  for (let id = last; id !== first; ) {
    id = prior[id];
    path.push(point(id));
  }
  return shorten(path.reverse());
}

function portStub(at: Point, next: Point, singleSegment: boolean): Point {
  const length = Math.abs(next.x - at.x) + Math.abs(next.y - at.y);
  const factor = length
    ? singleSegment
      ? Math.min(0.25, 5 / length)
      : Math.min(5, Math.max(length, 1.2)) / length
    : 1;
  return { x: at.x + (next.x - at.x) * factor, y: at.y + (next.y - at.y) * factor };
}

export function routeThroughLabel(
  route: Point[],
  w: number,
  h: number,
  area: Rect,
  boxes: Rect[],
  otherRoutes: Rect[],
  clear: boolean
) {
  const frame = boxes.filter((box) => !box.w || !box.h);
  const obstacles = boxes.filter((box) => box.w && box.h);
  const occupied = [...boxes, ...otherRoutes];
  const parallel = clear ? otherRoutes : undefined;
  const segments = route.slice(1).map((p, i) => bounds(route[i], p));
  const distance = (rect: Rect, run: Rect) =>
    Math.max(rect.x - run.x - run.w, run.x - rect.x - rect.w, 0) +
    Math.max(rect.y - run.y - run.h, run.y - rect.y - rect.h, 0);
  const candidates: { rect: Rect; distance: number }[] = [];
  for (let y = area.y + 3; y + h < area.y + area.h - 2; y += 12)
    for (let x = area.x + 3; x + w < area.x + area.w - 2; x += 12) {
      const rect = { x, y, w, h };
      if (occupied.some((box) => touches(box, rect, 2))) continue;
      if (parallel?.some((run) => touches(run, rect, labelClearance))) continue;
      candidates.push({ rect, distance: Math.min(...segments.map((run) => distance(rect, run))) });
    }
  candidates.sort((a, b) => a.distance - b.distance);
  const first = route[0],
    last = route.at(-1)!;
  const start = portStub(first, route[1], route.length === 2),
    end = portStub(last, route.at(-2)!, route.length === 2);
  for (const { rect } of candidates.slice(0, 36)) {
    const { x, y } = rect;
    const center = { x: x + w / 2, y: y + h / 2 };
    const lanes = [y - 2, y + h + 2]
      .map((at) => [
        { x: center.x - 7, y: at },
        { x: center.x + 7, y: at },
      ])
      .concat(
        [x - 2, x + w + 2].map((at) => [
          { x: at, y: center.y - 7 },
          { x: at, y: center.y + 7 },
        ])
      );
    for (const lane of lanes) {
      const [a, b] = lane;
      const toward = (p: Point) =>
        Math.abs(start.x - p.x) +
        Math.abs(start.y - p.y) +
        Math.abs(end.x - (p === a ? b.x : a.x)) +
        Math.abs(end.y - (p === a ? b.y : a.y));
      if (toward(a) > toward(b)) lane.reverse();
      const [enter, leave] = lane;
      const run = bounds(enter, leave);
      if (
        !within(run, area) ||
        obstacles.some((box) => touches(box, run, clear ? 3 : 0.8)) ||
        followsFrame(run, frame)
      )
        continue;
      if (parallel?.some((other) => closeParallel(run, other))) continue;
      const into = orthogonalPath(start, enter, area, obstacles, frame, parallel, [
        rect,
        bounds(end, last),
      ]);
      if (!into) continue;
      const used = into.slice(1).map((p, i) => bounds(into[i], p));
      const away = orthogonalPath(leave, end, area, obstacles, frame, parallel, [
        rect,
        ...used,
        bounds(first, start),
      ]);
      if (!away) continue;
      return { rect, points: shorten([first, ...into, ...away, last]) };
    }
  }
  return null;
}

export function routeBetweenCards(
  a: Rect,
  b: Rect,
  width: number,
  height: number,
  boxes: Rect[],
  interior?: Rect,
  parallel?: Rect[],
  accept?: (points: Point[]) => boolean
) {
  const area = interior ?? { x: 0, y: 0, w: width, h: height };
  const frame = boxes.filter((box) => !box.w || !box.h);
  const obstacles = boxes.filter((box) => box.w && box.h);
  const ports = (rect: Rect) => {
    const { x, y, w, h } = rect;
    const out = rect === interior ? -4 : 4;
    const fractions = parallel ? [0.5, 0.2, 0.8, 0.35, 0.65] : [0.5];
    return fractions.flatMap((fraction) => [
      [
        { x: x + w * fraction, y },
        { x: x + w * fraction, y: y - out },
      ],
      [
        { x: x + w * fraction, y: y + h },
        { x: x + w * fraction, y: y + h + out },
      ],
      [
        { x, y: y + h * fraction },
        { x: x - out, y: y + h * fraction },
      ],
      [
        { x: x + w, y: y + h * fraction },
        { x: x + w + out, y: y + h * fraction },
      ],
    ]);
  };
  const choices = ports(a).flatMap(([first, start]) =>
    ports(b).map(([last, end]) => ({ first, start, last, end }))
  );
  const distance = (edge: (typeof choices)[number]) =>
    Math.abs(edge.start.x - edge.end.x) + Math.abs(edge.start.y - edge.end.y);
  choices.sort((left, right) => distance(left) - distance(right));
  for (const { first, start, last, end } of choices) {
    if (!within(bounds(start, end), area)) continue;
    if (
      obstacles.some((box) => touches(box, bounds(first, start)) || touches(box, bounds(last, end)))
    )
      continue;
    if (
      parallel?.some(
        (run) => closeParallel(bounds(first, start), run) || closeParallel(bounds(last, end), run)
      )
    )
      continue;
    const path = orthogonalPath(start, end, area, obstacles, frame, parallel);
    if (path) {
      const points = shorten([first, ...path, last]);
      if (!accept || accept(points)) return points;
    }
  }
  return null;
}
