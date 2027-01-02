import type { ELK, ElkExtendedEdge, ElkNode, ElkShape } from "elkjs/lib/elk.bundled.js";

export interface Point {
  x: number;
  y: number;
}
export interface Rect extends Point {
  w: number;
  h: number;
}
export type Side = "inside" | "left" | "right" | "bottom";
type PortSide = "NORTH" | "EAST" | "SOUTH" | "WEST";
interface ViewCard {
  id: string;
  side: Side;
  w: number;
  h: number;
}
interface ViewEdge {
  key: string;
  from: string;
  to: string;
  labelWidth: number;
  labelHeight: number;
}
interface ViewInput {
  room: string | null;
  cards: ViewCard[];
  edges: ViewEdge[];
  width: number;
  height: number;
  headingHeight?: number;
  headingWidth?: number;
  grid?: string[][];
  fillGridEdges?: boolean;
}
interface ViewLayout {
  height: number;
  requiredWidth?: number;
  cards: Map<string, Rect>;
  frame: Rect | null;
  routes: Map<string, Point[]>;
}

let elk: Promise<ELK> | undefined;

function layoutEngine() {
  elk ??= import("elkjs/lib/elk.bundled.js")
    .then(({ default: ELK }) => new ELK())
    .catch((error: unknown) => {
      elk = undefined;
      throw error;
    });
  return elk;
}
const compare = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0);
const rank: Record<Side, number> = { left: 0, inside: 1, right: 2, bottom: 3 };
const partition: Record<Side, number> = { left: 0, inside: 1, bottom: 1, right: 2 };
const frameHeader = 38;
const framePadding = 14;
const margin = 12;
const compactWidth = 900;
const compactHeight = 700;
const maxScale = 1.3;
const routeClearance = 8;
const edgeClearance = 4;
const lowerMargin = 10;
const epsilon = 1e-6;

export const touches = (a: Rect, b: Rect, pad = 0) =>
  a.x < b.x + b.w + pad && a.x + a.w + pad > b.x && a.y < b.y + b.h + pad && a.y + a.h + pad > b.y;
const distance = (a: Point, b: Point) => Math.abs(a.x - b.x) + Math.abs(a.y - b.y);
const segment = (a: Point, b: Point): Rect => ({
  x: Math.min(a.x, b.x),
  y: Math.min(a.y, b.y),
  w: Math.abs(a.x - b.x),
  h: Math.abs(a.y - b.y),
});
const samePoint = (a: Point, b: Point) => distance(a, b) < epsilon;

function rectangle(shape: ElkShape): Rect | null {
  const { x, y, width: w, height: h } = shape;
  if (x === undefined || y === undefined || w === undefined || h === undefined) return null;
  return [x, y, w, h].every(Number.isFinite) ? { x, y, w, h } : null;
}

function routeOf(edge: ElkExtendedEdge): Point[] {
  const sections = edge.sections ?? [];
  if (!sections.length) return [];
  const remaining = new Map(sections.map((section) => [section.id, section]));
  let next =
    sections.find((section) => section.incomingShape === edge.sources[0]) ??
    sections.find((section) => !section.incomingSections?.length);
  const points: Point[] = [];
  while (next) {
    const { id, startPoint, bendPoints, endPoint, outgoingSections } = next;
    remaining.delete(id);
    if (points.length && !samePoint(points[points.length - 1], startPoint)) return [];
    for (const raw of [startPoint, ...(bendPoints ?? []), endPoint]) {
      if (!Number.isFinite(raw.x) || !Number.isFinite(raw.y)) return [];
      const previous = points[points.length - 1];
      const point = { ...raw };
      if (previous) {
        if (Math.abs(previous.x - point.x) < epsilon) point.x = previous.x;
        if (Math.abs(previous.y - point.y) < epsilon) point.y = previous.y;
        if (samePoint(previous, point)) continue;
        if (previous.x !== point.x && previous.y !== point.y) return [];
      }
      points.push(point);
    }
    next =
      outgoingSections?.length === 1
        ? remaining.get(outgoingSections[0])
        : [...remaining.values()].find((section) => samePoint(endPoint, section.startPoint));
  }
  return !remaining.size && points.length > 1 ? points : [];
}

function joinRoute(points: Point[], path: Point[]): boolean {
  const last = points.at(-1),
    first = path[0];
  if (!first) return false;
  if (!last) {
    points.push(...path);
    return true;
  }
  if (!samePoint(last, first)) {
    if (distance(last, first) > 0.5 + epsilon) return false;
    const axis = last.x === first.x ? "y" : last.y === first.y ? "x" : null;
    if (!axis) return false;
    if (path[1]?.[axis] === first[axis]) {
      const original = first[axis];
      for (const point of path) {
        if (point[axis] !== original) break;
        point[axis] = last[axis];
      }
    } else if (points.at(-2)?.[axis] === last[axis]) {
      const original = last[axis];
      for (let i = points.length - 1; i >= 0 && points[i][axis] === original; i--)
        points[i][axis] = first[axis];
    } else return false;
  }
  points.push(...path.slice(1));
  return true;
}

interface BelowFrameRoute {
  key: string;
  bottom: string;
  reversed: boolean;
  prefix: Point[];
  start: Point;
  end: Point;
}

function routeBelowFrame(
  result: ViewLayout,
  room: string,
  edges: ViewEdge[],
  sides: Map<string, Side>
): void {
  const frame = result.frame;
  if (!frame) return;
  const frameBottom = frame.y + frame.h;
  const floor = Math.max(
    frameBottom,
    ...[...result.cards].flatMap(([id, card]) =>
      sides.get(id) === "bottom" ? [] : [card.y + card.h]
    )
  );
  const lower: BelowFrameRoute[] = [];
  let bottomEdges = 0;
  for (const { key, from, to } of edges) {
    const source = sides.get(from),
      target = sides.get(to);
    if (source !== "bottom" && target !== "bottom") continue;
    bottomEdges++;
    const reversed = source === "bottom";
    const [top, bottom] = reversed ? [to, from] : [from, to];
    const route = result.routes.get(key),
      card = result.cards.get(bottom);
    if ((top !== room && sides.get(top) !== "inside") || !route || !card) continue;
    const points = reversed ? [...route].reverse() : route;
    const end = points.at(-1)!;
    if (Math.abs(end.y - card.y) > epsilon) continue;
    const exit = points.findIndex((point, i) => {
      const next = points[i + 1];
      return (
        next &&
        Math.abs(point.y - frameBottom) < epsilon &&
        point.x >= frame.x - epsilon &&
        point.x <= frame.x + frame.w + epsilon &&
        point.x === next.x &&
        next.y > point.y
      );
    });
    if (exit >= 0)
      lower.push({
        key,
        bottom,
        reversed,
        prefix: points.slice(0, exit + 1),
        start: points[exit],
        end,
      });
  }
  if (!lower.length) return;
  const first = floor + lowerMargin,
    last = Math.min(...lower.map(({ end }) => end.y)) - lowerMargin;
  if (last - first + epsilon < routeClearance * (lower.length - 1)) return;

  const cards = new Map(result.cards);
  const row = [...cards]
    .filter(([id]) => sides.get(id) === "bottom")
    .sort(([, a], [, b]) => a.x - b.x);
  if (
    lower.length === bottomEdges &&
    row.every(([, card]) => Math.abs(card.y - row[0][1].y) < epsilon)
  ) {
    const groups = new Map<string, BelowFrameRoute[]>();
    for (const route of lower) {
      const group = groups.get(route.bottom) ?? [];
      group.push(route);
      groups.set(route.bottom, group);
    }
    const medians = new Map(
      [...groups].map(([id, group]) => {
        group.sort((a, b) => a.start.x - b.start.x);
        const mid = Math.floor(group.length / 2);
        return [id, (group[mid].start.x + group[Math.floor((group.length - 1) / 2)].start.x) / 2];
      })
    );
    const gaps = row.slice(1).map(([, card], i) => card.x - row[i][1].x - row[i][1].w);
    const byPort = [...row].sort(
      ([a], [b]) => (medians.get(a) ?? Infinity) - (medians.get(b) ?? Infinity) || compare(a, b)
    );
    let x = row[0][1].x;
    for (const [i, [id, card]] of byPort.entries()) {
      const group = groups.get(id) ?? [];
      const ports = group.map(({ end }) => end.x).sort((a, b) => a - b);
      for (const [j, route] of group.entries())
        route.end = { x: x + ports[j] - card.x, y: route.end.y };
      cards.set(id, { ...card, x });
      x += card.w + (gaps[i] ?? 0);
    }
  }

  const between = (x: number, { start, end }: BelowFrameRoute) =>
    x > Math.min(start.x, end.x) + epsilon && x < Math.max(start.x, end.x) - epsilon;
  const crossings = (a: BelowFrameRoute, b: BelowFrameRoute) =>
    Number(between(b.start.x, a)) + Number(between(a.end.x, b));
  const lanes: BelowFrameRoute[] = [];
  for (const route of lower.sort((a, b) => a.start.x - b.start.x || a.end.x - b.end.x)) {
    let cost = lanes.reduce((total, other) => total + crossings(route, other), 0);
    let best = cost,
      index = 0;
    for (const [i, other] of lanes.entries()) {
      cost += crossings(other, route) - crossings(route, other);
      if (cost <= best) {
        best = cost;
        index = i + 1;
      }
    }
    lanes.splice(index, 0, route);
  }
  const obstacles = [...cards.values()];
  const routes = new Map<string, Point[]>();
  for (const [i, { key, reversed, prefix, start, end }] of lanes.entries()) {
    const y =
      lanes.length === 1 ? (first + last) / 2 : first + ((last - first) * i) / (lanes.length - 1);
    const tail = start.x === end.x ? [end] : [{ x: start.x, y }, { x: end.x, y }, end];
    const stems = tail.map((point, j) => segment(j === 0 ? start : tail[j - 1], point));
    if (stems.some((stem) => obstacles.some((card) => touches(stem, card)))) return;
    const points = [...prefix, ...tail];
    routes.set(key, reversed ? points.reverse() : points);
  }
  result.cards = cards;
  for (const [key, points] of routes) result.routes.set(key, points);
}

interface AxisSpan {
  start: number;
  end: number;
  size: number;
  heading?: boolean;
  spacing?: boolean;
}

function routeLaneSpans(
  routes: Map<string, { points: Point[] }>,
  boxes: Rect[],
  axis: "x" | "y",
  minScale: number
): AxisSpan[] {
  const along = axis === "x" ? "y" : "x";
  const size = axis === "x" ? "w" : "h",
    length = axis === "x" ? "h" : "w";
  const lanes = [...routes]
    .flatMap(([key, { points }]) =>
      points.slice(1).flatMap((point, i) => {
        const previous = points[i];
        if (point[axis] !== previous[axis] || point[along] === previous[along]) return [];
        return [
          {
            key,
            at: point[axis],
            start: Math.min(point[along], previous[along]),
            end: Math.max(point[along], previous[along]),
          },
        ];
      })
    )
    .sort((a, b) => a.at - b.at);
  const spans = new Map<string, AxisSpan>();
  const reserve = (a: number, b: number, gap: number) => {
    const start = Math.min(a, b),
      end = Math.max(a, b);
    if (end - start <= epsilon || (end - start) * minScale >= gap) return;
    const key = `${start}:${end}`;
    if ((spans.get(key)?.size ?? 0) < gap) spans.set(key, { start, end, size: gap, spacing: true });
  };
  for (const [i, a] of lanes.entries()) {
    for (let j = i + 1; j < lanes.length; j++) {
      const b = lanes[j];
      if ((b.at - a.at) * minScale >= routeClearance) break;
      if (a.key !== b.key && Math.min(a.end, b.end) - Math.max(a.start, b.start) > epsilon)
        reserve(a.at, b.at, routeClearance);
    }
    for (const box of boxes) {
      if (Math.min(a.end, box[along] + box[length]) - Math.max(a.start, box[along]) <= epsilon)
        continue;
      if (a.at <= box[axis]) reserve(a.at, box[axis], edgeClearance);
      if (a.at >= box[axis] + box[size]) reserve(a.at, box[axis] + box[size], edgeClearance);
    }
  }
  return [...spans.values()];
}

function fitAxis(
  start: number,
  end: number,
  available: number,
  spans: AxisSpan[],
  mode: "width" | "height" | "natural" = "width"
) {
  if (start === end) return { at: () => 0, size: 0, normalSize: 0 };
  const stops = [...new Set([start, end, ...spans.flatMap((span) => [span.start, span.end])])].sort(
    (a, b) => a - b
  );
  const indexes = new Map(stops.map((point, i) => [point, i]));
  const limits = stops.map(
    () => [] as { from: number; size: number; heading?: boolean; spacing?: boolean }[]
  );
  const minScale = Math.min(0.05, available / (end - start));
  for (const span of spans) {
    if (span.start >= span.end) continue;
    limits[indexes.get(span.end)!].push({
      from: indexes.get(span.start)!,
      size: span.size,
      heading: span.heading,
      spacing: span.spacing,
    });
  }
  const position = (scale: number, cardScale: number, spacingScale: number, headingScale = 1) => {
    const fitted = [0];
    for (let i = 1; i < stops.length; i++) {
      let value = fitted[i - 1] + scale * (stops[i] - stops[i - 1]);
      for (const limit of limits[i]) {
        const ratio = limit.spacing ? spacingScale : limit.heading ? headingScale : cardScale;
        value = Math.max(value, fitted[limit.from] + limit.size * ratio);
      }
      fitted.push(value);
    }
    return fitted;
  };
  const fits = (points: number[]) => points[points.length - 1] <= available + epsilon;
  const largestFit = (low: number, high: number, valid: (ratio: number) => boolean) => {
    if (valid(high)) return high;
    for (let i = 0; i < 30; i++) {
      const middle = (low + high) / 2;
      if (valid(middle)) low = middle;
      else high = middle;
    }
    return low;
  };
  const normal = position(minScale, 1, 1);
  const normalSize = normal.at(-1)!;
  const grow = mode === "natural" || (mode === "height" && !fits(normal));
  let cardScale = 1,
    spacingScale = 1,
    headingScale = 1;
  if (!grow && !fits(normal)) {
    headingScale = largestFit(0, 1, (fraction) => fits(position(minScale, 0, 0, fraction)));
    cardScale = largestFit(0, 1, (fraction) => fits(position(minScale, fraction, 0, headingScale)));
    spacingScale = largestFit(0, 1, (fraction) =>
      fits(position(minScale, cardScale, fraction, headingScale))
    );
  }
  const scale = grow
    ? 1
    : largestFit(minScale, maxScale, (fraction) =>
        fits(position(fraction, cardScale, spacingScale, headingScale))
      );
  const fitted = position(scale, cardScale, spacingScale, headingScale);
  const at = (point: number) => {
    let from = 0,
      to = stops.length - 1;
    while (to - from > 1) {
      const middle = Math.floor((from + to) / 2);
      if (point < stops[middle]) to = middle;
      else from = middle;
    }
    const fraction = (point - stops[from]) / (stops[to] - stops[from]);
    return fitted[from] + fraction * (fitted[to] - fitted[from]);
  };
  return { at, size: fitted.at(-1)!, normalSize };
}

function rowsForChains(cards: ElkNode[], edges: ViewEdge[]): Map<string, number> | null {
  const neighbors = new Map(cards.map((card) => [card.id, new Set<string>()]));
  const exterior = new Map<string, number>();
  for (const { from, to } of edges) {
    if (from === to) continue;
    const a = neighbors.get(from),
      b = neighbors.get(to);
    if (a && b) {
      a.add(to);
      b.add(from);
    } else if (a || b) {
      const id = a ? from : to;
      exterior.set(id, (exterior.get(id) ?? 0) + 1);
    }
  }
  if ([...neighbors.values()].some((links) => links.size > 2)) return null;
  const ordered = [...neighbors].sort(([a, left], [b, right]) => {
    const order = (links: Set<string>) => links.size || 3;
    return (
      order(left) - order(right) || (exterior.get(a) ?? 0) - (exterior.get(b) ?? 0) || compare(a, b)
    );
  });
  const rows = new Map<string, number>();
  const sizes: number[] = [];
  for (const [first] of ordered) {
    let id: string | undefined = first;
    let row = 0;
    while (id !== undefined && !rows.has(id)) {
      while (sizes[row] === 2) row++;
      rows.set(id, row);
      sizes[row] = (sizes[row] ?? 0) + 1;
      id = [...neighbors.get(id)!].find((next) => !rows.has(next));
      row++;
    }
  }
  return rows;
}

type Packing = "normal" | "inside" | "bottom" | "sides";
const isUnsupportedLayout = (error: unknown) =>
  String(error).includes("UnsupportedConfigurationException");

export function placeGrid(input: ViewInput, grid: string[][]): ViewLayout {
  const byId = new Map(input.cards.map((card) => [card.id, card]));
  const named = new Set(grid.flat());
  const rows = grid.map((row) => row.map((id) => (byId.has(id) ? id : "")));
  const columns = Math.max(0, ...grid.map((row) => row.length));
  const at = new Map<string, [number, number]>();
  rows.forEach((row, r) => {
    row.forEach((id, c) => {
      if (id) at.set(id, [r, c]);
    });
  });
  interface GridBlock {
    r0: number;
    r1: number;
    c0: number;
    c1: number;
  }
  const insideBlock = (entries: Iterable<[string, [number, number]]>): GridBlock | null => {
    const cells = [...entries].flatMap(([id, cell]) =>
      byId.get(id)!.side === "inside" ? [cell] : []
    );
    return input.room === null || !cells.length
      ? null
      : {
          r0: Math.min(...cells.map(([r]) => r)),
          r1: Math.max(...cells.map(([r]) => r)),
          c0: Math.min(...cells.map(([, c]) => c)),
          c1: Math.max(...cells.map(([, c]) => c)),
        };
  };
  const fitsFrame = (entries: [string, [number, number]][], block: GridBlock | null) =>
    !block ||
    !entries.some(
      ([id, [r, c]]) =>
        byId.get(id)!.side !== "inside" &&
        r >= block.r0 &&
        r <= block.r1 &&
        c >= block.c0 &&
        c <= block.c1
    );
  if (input.fillGridEdges !== false) {
    const free: [number, number][] = grid.flatMap((row, r) =>
      row.flatMap((id, c): [number, number][] =>
        !id && (r === 0 || r === rows.length - 1 || c === 0 || c === columns - 1) ? [[r, c]] : []
      )
    );
    for (const { id } of input.cards) {
      if (named.has(id)) continue;
      const slot = free.findIndex((cell) => {
        const entries: [string, [number, number]][] = [...at, [id, cell]];
        return fitsFrame(entries, insideBlock(entries));
      });
      if (slot < 0) continue;
      const [[r, c]] = free.splice(slot, 1);
      rows[r][c] = id;
      at.set(id, [r, c]);
    }
  }
  const widths = Array.from(
    { length: columns },
    (_, c) => Math.max(0, ...rows.map((row) => byId.get(row[c] ?? "")?.w ?? 0)) || 112
  );
  const heights = rows.map((row) => Math.max(0, ...row.map((id) => byId.get(id)?.h ?? 0)) || 32);
  const sumW = widths.reduce((a, b) => a + b, 0),
    sumH = heights.reduce((a, b) => a + b, 0);
  const minGapX = 40,
    minGapY = 52,
    maxGap = 160;
  const gaps = (count: number, axis: 0 | 1, spare: number) => {
    const weight = Array.from(
      { length: Math.max(0, count - 1) },
      (_, i) =>
        1 +
        input.edges.filter(({ from, to }) => {
          const a = at.get(from)?.[axis],
            b = at.get(to)?.[axis];
          return a !== undefined && b !== undefined && Math.min(a, b) <= i && Math.max(a, b) > i;
        }).length
    );
    const total = weight.reduce((a, b) => a + b, 0);
    const min = axis === 0 ? minGapY : minGapX;
    return weight.map((w) =>
      Math.min(maxGap, min + (Math.max(0, spare - min * weight.length) * w) / total)
    );
  };
  const envelope = insideBlock(at);
  const block = fitsFrame([...at], envelope) ? envelope : null;
  const header = Math.max(frameHeader, input.headingHeight ?? 0);
  const detachedFrame = input.room !== null && !block;
  const headingWidth = Math.ceil((input.headingWidth ?? 2 * framePadding) / 4) * 4;
  const headingSpace = detachedFrame ? header + framePadding + 2 * routeClearance : 0;
  const band = framePadding + 2 * routeClearance;
  const frameX = (gapsArr: number[]) => {
    if (block) {
      if (block.c0 > 0) gapsArr[block.c0 - 1] += band;
      if (block.c1 < columns - 1) gapsArr[block.c1] += band;
    }
    return gapsArr;
  };
  const frameY = (gapsArr: number[]) => {
    if (block) {
      if (block.r0 > 0) gapsArr[block.r0 - 1] += header + 2 * routeClearance;
      if (block.r1 < rows.length - 1) gapsArr[block.r1] += band;
    }
    return gapsArr;
  };
  const frameW = block
    ? (block.c0 === 0 ? framePadding : 0) + (block.c1 === columns - 1 ? framePadding : 0)
    : 0;
  const frameH = block
    ? (block.r0 === 0 ? header : 0) + (block.r1 === rows.length - 1 ? framePadding : 0)
    : 0;
  const frameExtraX = block
    ? band * ((block.c0 > 0 ? 1 : 0) + (block.c1 < columns - 1 ? 1 : 0)) + frameW
    : 0;
  const frameExtraY = block
    ? (block.r0 > 0 ? header + 2 * routeClearance : 0) +
      (block.r1 < rows.length - 1 ? band : 0) +
      frameH
    : 0;
  const gapsX = frameX(gaps(columns, 1, input.width - 2 * margin - sumW - frameExtraX));
  const needW = Math.max(
    sumW + gapsX.reduce((a, b) => a + b, 0) + 2 * margin + frameW,
    detachedFrame ? headingWidth + 2 * margin : 0
  );
  if (needW > input.width + epsilon)
    return {
      height: input.height,
      cards: new Map(),
      frame: null,
      routes: new Map(),
      requiredWidth: Math.ceil(needW),
    };
  const gapsY = frameY(
    gaps(rows.length, 0, input.height - 2 * margin - sumH - frameExtraY - headingSpace)
  );
  const left = (input.width - (needW - 2 * margin)) / 2 + (block?.c0 === 0 ? framePadding : 0);
  const snap = (v: number) => Math.round(v / 4) * 4;
  const cards = new Map<string, Rect>();
  let y = margin + (block?.r0 === 0 ? header : 0) + headingSpace;
  rows.forEach((row, r) => {
    let x = left;
    for (let c = 0; c < columns; c++) {
      const card = byId.get(row[c] ?? "");
      if (card)
        cards.set(card.id, {
          x: snap(x + (widths[c] - card.w) / 2),
          y: snap(y + (heights[r] - card.h) / 2),
          w: card.w,
          h: card.h,
        });
      x += widths[c] + (gapsX[c] ?? 0);
    }
    y += heights[r] + (gapsY[r] ?? 0);
  });
  let frame: Rect | null = detachedFrame
    ? { x: margin, y: margin, w: headingWidth, h: header + framePadding }
    : null;
  if (block) {
    const inner = [...cards]
      .filter(([id]) => byId.get(id)!.side === "inside")
      .map(([, rect]) => rect);
    const x0 = Math.min(...inner.map((r) => r.x)) - framePadding,
      y0 = Math.min(...inner.map((r) => r.y)) - header;
    const x1 = Math.max(...inner.map((r) => r.x + r.w)) + framePadding,
      y1 = Math.max(...inner.map((r) => r.y + r.h)) + framePadding;
    const w = Math.max(x1 - x0, input.headingWidth ?? 0);
    frame = { x: snap(x0), y: snap(y0), w: Math.ceil(w / 4) * 4, h: Math.ceil((y1 - y0) / 4) * 4 };
  }
  const height = Math.ceil(y + margin);
  return { height: Math.max(input.height, height), cards, frame, routes: new Map() };
}

export async function layoutView(input: ViewInput, useRows = true): Promise<ViewLayout> {
  if (input.grid) return placeGrid(input, input.grid);
  const normal = await placeView(input, useRows, "normal");
  if (normal.requiredWidth === undefined) return normal;
  let best = normal;
  let bestWidth = normal.requiredWidth;
  const alternatives: Packing[] = [];
  if (input.cards.filter((card) => card.side === "inside").length > 1) alternatives.push("inside");
  if (input.cards.filter((card) => card.side === "bottom").length > 1) alternatives.push("bottom");
  if (input.cards.some((card) => card.side === "left" || card.side === "right"))
    alternatives.push("sides");
  for (const packing of alternatives) {
    let candidate: ViewLayout;
    try {
      candidate = await placeView(input, useRows, packing);
    } catch (error) {
      if (!isUnsupportedLayout(error)) throw error;
      continue;
    }
    if (candidate.requiredWidth === undefined) return candidate;
    if (candidate.requiredWidth < bestWidth) {
      best = candidate;
      bestWidth = candidate.requiredWidth;
    }
  }
  return best;
}

async function placeView(
  input: ViewInput,
  useRows: boolean,
  packing: Packing
): Promise<ViewLayout> {
  const { room, cards, edges, width, height, headingHeight, headingWidth } = input;
  const result: ViewLayout = { height, cards: new Map(), frame: null, routes: new Map() };
  if (room === null && !cards.length) return result;
  const orderedCards = [...cards].sort(
    (a, b) => rank[a.side] - rank[b.side] || compare(a.id, b.id)
  );
  const orderedEdges = [...edges].sort((a, b) => compare(a.key, b.key));
  const hasOutside = orderedCards.some((card) => card.side !== "inside");
  const sides = new Map(orderedCards.map((card) => [card.id, card.side]));
  const usedIds = new Set([room, ...sides.keys(), ...edges.map((edge) => edge.key)]);
  let sequence = 0;
  const freshId = () => {
    let id: string;
    do {
      id = `@layout:${sequence++}`;
    } while (usedIds.has(id));
    usedIds.add(id);
    return id;
  };
  const nodes = new Map<string, ElkNode>();
  const parents = new Map<string, ElkNode>();
  const options = {
    "elk.algorithm": "layered",
    "elk.hierarchyHandling": "SEPARATE_CHILDREN",
    "elk.edgeRouting": "ORTHOGONAL",
    "elk.json.shapeCoords": "ROOT",
    "elk.json.edgeCoords": "ROOT",
    "elk.layered.considerModelOrder.strategy": "NODES_AND_EDGES",
    "elk.layered.crossingMinimization.forceNodeModelOrder": "true",
    "elk.layered.nodePlacement.strategy": "NETWORK_SIMPLEX",
    "elk.randomSeed": "1",
    "elk.layered.spacing.nodeNodeBetweenLayers": "36",
    "elk.layered.spacing.edgeNodeBetweenLayers": "16",
    "elk.spacing.nodeNode": "22",
    "elk.spacing.edgeNode": "14",
    "elk.spacing.edgeEdge": "9",
    "elk.spacing.edgeLabel": "4",
    "elk.aspectRatio": "1.6",
  };
  const group = (
    id: string,
    children: ElkNode[],
    direction: "RIGHT" | "DOWN",
    partitioned = false
  ): ElkNode => {
    const node = {
      id,
      children,
      edges: [],
      layoutOptions: {
        ...options,
        "elk.direction": direction,
        "elk.partitioning.activate": String(partitioned),
        "elk.separateConnectedComponents": String(!partitioned),
      },
    };
    nodes.set(id, node);
    for (const child of children) parents.set(child.id, node);
    return node;
  };
  const cardNode = ({ id, side, w, h }: ViewCard): ElkNode => {
    const node = {
      id,
      width: w,
      height: h,
      layoutOptions: { "elk.partitioning.partition": String(partition[side]) },
    };
    nodes.set(id, node);
    return node;
  };
  const inside = orderedCards.filter((card) => card.side === "inside").map(cardNode);
  const left = orderedCards.filter((card) => card.side === "left").map(cardNode);
  const bottom = orderedCards.filter((card) => card.side === "bottom").map(cardNode);
  const right = orderedCards.filter((card) => card.side === "right").map(cardNode);
  const header = Math.max(frameHeader, headingHeight ?? 0);
  const minFrameHeight = Math.max(72, header + 14);
  const minFrameWidth = Math.max(152, headingWidth ?? 0);
  const hasInnerLinks = orderedEdges.some(
    (edge) =>
      edge.from !== edge.to && sides.get(edge.from) === "inside" && sides.get(edge.to) === "inside"
  );
  const stackInside = packing !== "normal";
  const stackBottom = packing === "bottom" || packing === "sides";
  const stackUpper = packing === "sides" || (room === null && stackInside);
  const rowsOfCards = useRows && (inside.length > 5 || (stackInside && inside.length > 1));
  const chainRows = rowsOfCards && !stackInside ? rowsForChains(inside, orderedEdges) : null;
  const centerDirection =
    stackInside || rowsOfCards || !hasOutside || hasInnerLinks ? "DOWN" : "RIGHT";
  const centerNode = room === null ? null : group(room, inside, centerDirection, rowsOfCards);
  if (rowsOfCards)
    for (const [index, node] of inside.entries()) {
      node.layoutOptions!["elk.partitioning.partition"] = String(
        stackInside ? index : (chainRows?.get(node.id) ?? Math.floor(index / 2))
      );
    }
  if (centerNode) {
    Object.assign(centerNode.layoutOptions!, {
      "elk.partitioning.partition": "1",
      "elk.padding": `[top=${header},left=${framePadding},bottom=${framePadding},right=${framePadding}]`,
      "elk.nodeSize.constraints": "MINIMUM_SIZE",
      "elk.nodeSize.minimum": `(${minFrameWidth},${minFrameHeight})`,
    });
    if (!inside.length) Object.assign(centerNode, { width: minFrameWidth, height: minFrameHeight });
  }
  const main = [...left, ...(centerNode ? [centerNode] : inside), ...right];
  const hasLateral = left.length > 0 || right.length > 0;
  const upperDirection = stackUpper || (room === null && !hasLateral) ? "DOWN" : "RIGHT";
  const setPartition = (node: ElkNode, index: number) => {
    node.layoutOptions!["elk.partitioning.partition"] = String(index);
  };
  if (stackUpper) main.forEach(setPartition);
  const upper =
    bottom.length && main.length
      ? group(freshId(), main, upperDirection, hasLateral || stackUpper)
      : null;
  if (upper) setPartition(upper, 0);
  if (stackBottom)
    for (const [index, node] of bottom.entries())
      setPartition(node, (upper ? 1 : main.length) + index);
  const graph = upper
    ? group(freshId(), [upper, ...bottom], "DOWN", true)
    : group(
        freshId(),
        [...main, ...bottom],
        hasLateral && !stackUpper ? "RIGHT" : "DOWN",
        hasLateral || stackUpper || stackBottom
      );

  const addPort = (id: string, side: PortSide) => {
    const node = nodes.get(id)!;
    const port = freshId();
    node.layoutOptions!["elk.portConstraints"] = "FIXED_SIDE";
    node.layoutOptions!["elk.separateConnectedComponents"] = "false";
    node.ports ??= [];
    node.ports.push({ id: port, width: 0, height: 0, layoutOptions: { "elk.port.side": side } });
    return port;
  };
  const addEdge = (container: ElkNode, source: string, target: string, label?: ViewEdge) => {
    const id = freshId();
    container.edges!.push({
      id,
      sources: [source],
      targets: [target],
      labels:
        label && label.labelWidth > 0 && label.labelHeight > 0
          ? [
              {
                id: freshId(),
                text: label.key,
                width:
                  chainRows || stackInside ? Math.min(label.labelWidth, 144) : label.labelWidth,
                height: label.labelHeight,
                layoutOptions: { "elk.edgeLabels.placement": "CENTER" },
              },
            ]
          : [],
    });
    return id;
  };
  const ancestors = (id: string) => {
    const chain = [id];
    for (let parent = parents.get(id); parent; parent = parents.get(parent.id))
      chain.push(parent.id);
    return chain;
  };
  const outward: Record<Side, PortSide> = {
    left: stackUpper ? "NORTH" : "WEST",
    right: stackUpper ? "SOUTH" : "EAST",
    bottom: "SOUTH",
    inside: "EAST",
  };
  const plans = new Map<string, { reversed: boolean; parts: string[] }>();
  const anchored = new Set<string>();
  for (const edge of orderedEdges) {
    const a = sides.get(edge.from),
      b = sides.get(edge.to);
    const fromKind = edge.from === room ? "inside" : a;
    const toKind = edge.to === room ? "inside" : b;
    if (!fromKind || !toKind) continue;
    const reversed =
      rank[fromKind] > rank[toKind] || (fromKind === toKind && compare(edge.from, edge.to) > 0);
    const [from, to, fromSide, toSide] = reversed
      ? [edge.to, edge.from, toKind, fromKind]
      : [edge.from, edge.to, fromKind, toKind];
    const toAncestors = new Set(ancestors(to));
    const common =
      from === to ? parents.get(from)!.id : ancestors(from).find((id) => toAncestors.has(id))!;
    const container = nodes.get(common)!;
    const project = (id: string, opposite: Side, source: boolean) => {
      const parts: string[] = [];
      if (id === common) {
        const down = container.layoutOptions?.["elk.direction"] === "DOWN";
        const side = source ? (down ? "NORTH" : "WEST") : down ? "SOUTH" : "EAST";
        return { port: addPort(id, side), parts };
      }
      let port = id === room && from !== to ? addPort(id, outward[opposite]) : id;
      for (let parent = parents.get(id)!; parent.id !== common; parent = parents.get(parent.id)!) {
        const outerPort = addPort(parent.id, parent === upper ? "SOUTH" : outward[opposite]);
        parts.push(source ? addEdge(parent, port, outerPort) : addEdge(parent, outerPort, port));
        port = outerPort;
      }
      return { port, parts };
    };
    const source = project(from, toSide, true),
      target = project(to, fromSide, false);
    const centralEdge = addEdge(container, source.port, target.port, edge);
    plans.set(edge.key, {
      reversed,
      parts: [...source.parts, centralEdge, ...target.parts.reverse()],
    });
    if (fromSide === "left" && toSide === "inside") anchored.add(from);
    if (fromSide === "inside" && toSide === "right") anchored.add(to);
    if (fromSide !== "bottom" && toSide === "bottom") anchored.add(to);
  }
  if (centerNode) {
    for (const { id } of left)
      if (!anchored.has(id)) addEdge(upper ?? graph, id, addPort(centerNode.id, outward.left));
    for (const { id } of right)
      if (!anchored.has(id)) addEdge(upper ?? graph, addPort(centerNode.id, outward.right), id);
  }
  if (upper)
    for (const { id } of bottom)
      if (!anchored.has(id)) addEdge(graph, addPort(upper.id, "SOUTH"), id);

  let drawing: ElkNode;
  try {
    drawing = await (await layoutEngine()).layout(graph);
  } catch (error) {
    if (!rowsOfCards || !isUnsupportedLayout(error)) throw error;
    return placeView(input, false, packing);
  }
  const rectangles = new Map<string, Rect>();
  const sections = new Map<string, ElkExtendedEdge>();
  const collect = (node: ElkNode) => {
    if (node.id === room || sides.has(node.id)) {
      const rect = rectangle(node);
      if (rect) rectangles.set(node.id, rect);
    }
    for (const edge of node.edges ?? []) sections.set(edge.id, edge);
    node.children?.forEach(collect);
  };
  collect(drawing);
  const routed = new Map<string, { points: Point[] }>();
  for (const [key, { parts, reversed }] of plans) {
    const points: Point[] = [];
    for (const id of parts) {
      const section = sections.get(id);
      const path = section ? routeOf(section) : [];
      if (!joinRoute(points, path)) {
        points.length = 0;
        break;
      }
    }
    if (!points.length) continue;
    if (reversed) points.reverse();
    routed.set(key, { points });
  }

  const bounds = [...rectangles.values()];
  for (const { points } of routed.values()) {
    for (const point of points) bounds.push({ ...point, w: 0, h: 0 });
  }
  if (!bounds.length) return result;
  const minX = Math.min(...bounds.map((rect) => rect.x)),
    minY = Math.min(...bounds.map((rect) => rect.y));
  const maxX = Math.max(...bounds.map((rect) => rect.x + rect.w)),
    maxY = Math.max(...bounds.map((rect) => rect.y + rect.h));
  const w = Math.min(compactWidth, width),
    h = Math.min(compactHeight, height);
  const gutterX = Math.min(margin, w / 4),
    gutterY = Math.min(margin, h / 4);
  const frame = room === null ? undefined : rectangles.get(room);
  const horizontal: AxisSpan[] = [],
    vertical: AxisSpan[] = [];
  for (const card of orderedCards) {
    const rect = rectangles.get(card.id);
    if (!rect) continue;
    horizontal.push({ start: rect.x, end: rect.x + rect.w, size: card.w });
    vertical.push({ start: rect.y, end: rect.y + rect.h, size: card.h });
  }
  const titleBottom = frame ? frame.y + Math.min(frame.h, header) : 0;
  if (frame) {
    horizontal.push(
      { start: frame.x, end: frame.x + frame.w, size: headingWidth ?? 0, heading: true },
      { start: frame.x, end: frame.x + framePadding, size: 8 },
      { start: frame.x + frame.w - framePadding, end: frame.x + frame.w, size: 8 }
    );
    vertical.push({ start: frame.y, end: titleBottom, size: header, heading: true });
    const firstBottom = Math.min(...bottom.map((card) => rectangles.get(card.id)?.y ?? Infinity));
    const lastUpper = Math.max(
      frame.y + frame.h,
      ...[...left, ...right].map((card) => {
        const rect = rectangles.get(card.id);
        return rect ? rect.y + rect.h : 0;
      })
    );
    const lowerRoutes = orderedEdges.filter(
      (edge) => sides.get(edge.from) === "bottom" || sides.get(edge.to) === "bottom"
    ).length;
    if (Number.isFinite(firstBottom) && firstBottom > lastUpper) {
      vertical.push({
        start: lastUpper,
        end: firstBottom,
        size: Math.max(52, 2 * lowerMargin + routeClearance * lowerRoutes),
        spacing: true,
      });
    }
  }
  const availableWidth = w - 2 * gutterX;
  const availableHeight = h - 2 * gutterY;
  const cardRects = [...rectangles].filter(([id]) => id !== room).map(([, rect]) => rect);
  horizontal.push(
    ...routeLaneSpans(routed, cardRects, "x", Math.min(0.05, availableWidth / (maxX - minX)))
  );
  vertical.push(
    ...routeLaneSpans(routed, cardRects, "y", Math.min(0.05, availableHeight / (maxY - minY)))
  );
  let xAxis = fitAxis(minX, maxX, availableWidth, horizontal);
  if (xAxis.normalSize > availableWidth + epsilon && w < width) {
    xAxis = fitAxis(minX, maxX, width - 2 * gutterX, horizontal);
  }
  if (xAxis.normalSize > width - 2 * gutterX + epsilon)
    result.requiredWidth = Math.ceil(xAxis.normalSize + 2 * gutterX);

  const yAxis = fitAxis(
    minY,
    maxY,
    availableHeight,
    vertical,
    rowsOfCards || stackInside ? "natural" : "height"
  );
  const contentHeight = yAxis.size + 2 * gutterY;
  if (contentHeight > height + epsilon) result.height = Math.ceil(contentHeight);
  const fitX = xAxis.at,
    fitY = yAxis.at;
  const fitPoint = ({ x, y }: Point): Point => ({ x: gutterX + fitX(x), y: gutterY + fitY(y) });
  const fitRect = (rect: Rect): Rect => ({
    ...fitPoint(rect),
    w: fitX(rect.x + rect.w) - fitX(rect.x),
    h: fitY(rect.y + rect.h) - fitY(rect.y),
  });
  for (const { id } of orderedCards) {
    const rect = rectangles.get(id);
    if (rect) result.cards.set(id, fitRect(rect));
  }
  if (frame) result.frame = fitRect(frame);
  for (const edge of orderedEdges) {
    const route = routed.get(edge.key);
    if (route) result.routes.set(edge.key, route.points.map(fitPoint));
  }

  if (room !== null) routeBelowFrame(result, room, orderedEdges, sides);

  return result;
}
