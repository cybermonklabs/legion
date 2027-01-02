import type { Point, Rect } from "./view-layout";

const step = 4;
export const cardClearance = 8;
const clearance = cardClearance;
const lineGap = 8;
const comfort = 16;
const portInset = 6;
const bendCost = 24,
  crossCost = 200,
  nearCost = 2,
  frameCost = 120,
  hullSlack = 28,
  hullCost = 60;
const edgeInset = 8;
const offCenterCost = 16;

export const acrossRun = (depth: number) => [
  ...new Set([depth / 2, ...(depth > 2 * edgeInset + 2 ? [edgeInset, depth - edgeInset] : [])]),
];

type Kind = "in" | "out" | "mixed";
interface Port {
  cell: number;
  dir: number;
  border: Point;
  stub: number;
  off: number;
}
export interface LegibleInput {
  width: number;
  height: number;
  cards: Map<string, Rect>;
  frame: Rect | null;
  room: string | null;
  inside: Set<string>;
  blocked: Rect[];
  edges: { key: string; a: string; b: string; labels: { w: number; h: number }[] }[];
  reserve?: boolean;
}
export interface LegibleDrawing {
  routes: Map<string, Point[]>;
  labels: Map<string, { rect: Rect; option: number }>;
}

const DX = [1, -1, 0, 0],
  DY = [0, 0, 1, -1];
const reverse = [1, 0, 3, 2];

class Heap {
  private keys = new Float64Array(1024);
  private items = new Int32Array(1024);
  size = 0;
  push(key: number, item: number) {
    if (this.size === this.keys.length) {
      const keys = new Float64Array(this.size * 2),
        items = new Int32Array(this.size * 2);
      keys.set(this.keys);
      items.set(this.items);
      this.keys = keys;
      this.items = items;
    }
    let i = this.size++;
    while (i > 0) {
      const parent = (i - 1) >> 1;
      if (this.keys[parent] <= key) break;
      this.keys[i] = this.keys[parent];
      this.items[i] = this.items[parent];
      i = parent;
    }
    this.keys[i] = key;
    this.items[i] = item;
  }
  pop(): number {
    const top = this.items[0];
    const key = this.keys[--this.size],
      item = this.items[this.size];
    let i = 0;
    for (;;) {
      let child = 2 * i + 1;
      if (child >= this.size) break;
      if (child + 1 < this.size && this.keys[child + 1] < this.keys[child]) child++;
      if (this.keys[child] >= key) break;
      this.keys[i] = this.keys[child];
      this.items[i] = this.items[child];
      i = child;
    }
    this.keys[i] = key;
    this.items[i] = item;
    return top;
  }
}

export function legibleRoutes(input: LegibleInput): LegibleDrawing | null {
  const { cards, frame, room, inside, edges } = input;
  if (!edges.length) return { routes: new Map(), labels: new Map() };
  const shapes = [...cards.values(), ...(frame ? [frame] : [])];
  const x0 = Math.max(0, Math.floor((Math.min(...shapes.map((r) => r.x)) - 48) / step) * step);
  const y0 = Math.max(0, Math.floor((Math.min(...shapes.map((r) => r.y)) - 48) / step) * step);
  const x1 = Math.min(input.width, Math.max(...shapes.map((r) => r.x + r.w)) + 48);
  const y1 = Math.min(input.height, Math.max(...shapes.map((r) => r.y + r.h)) + 48);
  const columns = Math.floor((x1 - x0) / step) + 1,
    rows = Math.floor((y1 - y0) / step) + 1;
  const cells = columns * rows;
  const X = (cell: number) => x0 + (cell % columns) * step;
  const Y = (cell: number) => y0 + Math.floor(cell / columns) * step;
  const region = new Uint8Array(cells);
  const within = (x: number, y: number, r: Rect, pad: number) =>
    x > r.x - pad && x < r.x + r.w + pad && y > r.y - pad && y < r.y + r.h + pad;
  for (let cell = 0; cell < cells; cell++) {
    const x = X(cell),
      y = Y(cell);
    let value = 0;
    if (frame) {
      const nearV =
        (Math.abs(x - frame.x) < clearance || Math.abs(x - frame.x - frame.w) < clearance) &&
        y > frame.y - clearance &&
        y < frame.y + frame.h + clearance;
      const nearH =
        (Math.abs(y - frame.y) < clearance || Math.abs(y - frame.y - frame.h) < clearance) &&
        x > frame.x - clearance &&
        x < frame.x + frame.w + clearance;
      value = nearV && nearH ? 4 : nearV ? 2 : nearH ? 3 : within(x, y, frame, 0) ? 1 : 0;
    }
    if (value !== 4) {
      for (const card of cards.values())
        if (within(x, y, card, clearance)) {
          value = 4;
          break;
        }
    }
    if (value !== 4)
      for (const r of input.blocked)
        if (within(x, y, r, clearance / 2)) {
          value = 4;
          break;
        }
    region[cell] = value;
  }
  const lineCount = edges.length;
  const hOcc = new Int16Array(cells),
    vOcc = new Int16Array(cells),
    bends = new Int16Array(cells);
  const labelOcc = new Int16Array(cells);
  const avoid = new Uint8Array(cells);
  const paths: (number[] | null)[] = new Array(lineCount).fill(null);
  const portsOf: { from: Port; to: Port }[] = new Array(lineCount);

  const cellAt = (x: number, y: number) => {
    const i = Math.round((x - x0) / step),
      j = Math.round((y - y0) / step);
    return i >= 0 && j >= 0 && i < columns && j < rows ? j * columns + i : -1;
  };
  const kindOf = (a: string, b: string): Kind => {
    const side = (id: string, other: string) =>
      id === room ? (inside.has(other) ? "in" : "out") : inside.has(id) ? "in" : "out";
    const sa = side(a, b),
      sb = side(b, a);
    return sa === sb ? sa : "mixed";
  };
  const ports = (id: string, other: string, kind: Kind): Port[] => {
    const out: Port[] = [];
    const add = (bx: number, by: number, dir: number, distance: number, off: number) => {
      const cell = cellAt(bx + DX[dir] * distance, by + DY[dir] * distance);
      if (cell < 0) return;
      const x = X(cell),
        y = Y(cell);
      if (
        Math.abs(x - (bx + DX[dir] * distance)) > 0.01 ||
        Math.abs(y - (by + DY[dir] * distance)) > 0.01
      )
        return;
      const r = region[cell];
      const across = (r === 2 && dir < 2) || (r === 3 && dir >= 2);
      if (r === 4 || ((r === 2 || r === 3) && !(kind === "mixed" && across))) return;
      if (kind === "in" && r !== 1) return;
      if (kind === "out" && r !== 0) return;
      out.push({ cell, dir, border: { x: bx, y: by }, stub: distance, off });
    };
    const rect = id === room ? frame! : cards.get(id)!;
    const towardInside = id === room && inside.has(other);
    const faces: [number, number, number, number, number][] = [
      [3, rect.y, rect.x, rect.x + rect.w, 0],
      [2, rect.y + rect.h, rect.x, rect.x + rect.w, 0],
      [1, rect.x, rect.y, rect.y + rect.h, 1],
      [0, rect.x + rect.w, rect.y, rect.y + rect.h, 1],
    ];
    for (const [outward, fixed, low, high, axis] of faces) {
      const dir = towardInside ? reverse[outward] : outward;
      const sign = axis === 0 ? DY[dir] : DX[dir];
      const origin = axis === 0 ? y0 : x0;
      const target = fixed + sign * clearance;
      const grid =
        sign > 0
          ? Math.ceil((target - origin) / step - 1e-9) * step + origin
          : Math.floor((target - origin) / step + 1e-9) * step + origin;
      const distance = Math.abs(grid - fixed);
      const startAt =
        Math.ceil((low + portInset - (axis === 0 ? x0 : y0)) / step) * step +
        (axis === 0 ? x0 : y0);
      const mid = (low + high) / 2,
        half = Math.max(step, (high - low) / 2);
      for (let at = startAt; at <= high - portInset + 1e-9; at += step) {
        if (axis === 0) add(at, fixed, dir, distance, Math.abs(at - mid) / half);
        else add(fixed, at, dir, distance, Math.abs(at - mid) / half);
      }
    }
    return out;
  };

  const hull = (a: string, b: string) => {
    const r = [a === room ? frame! : cards.get(a)!, b === room ? frame! : cards.get(b)!];
    return {
      x0: Math.min(r[0].x, r[1].x),
      y0: Math.min(r[0].y, r[1].y),
      x1: Math.max(r[0].x + r[0].w, r[1].x + r[1].w),
      y1: Math.max(r[0].y + r[0].h, r[1].y + r[1].h),
    };
  };

  const gScore = new Float64Array(cells * 4);
  const parent = new Int32Array(cells * 4);
  const closed = new Uint8Array(cells * 4);

  const parallelBlocked = (cell: number, horizontal: boolean, self: number, range: number) => {
    const occ = horizontal ? hOcc : vOcc;
    const i = cell % columns,
      j = Math.floor(cell / columns);
    for (let d = -range; d <= range; d++) {
      const ii = horizontal ? i : i + d,
        jj = horizontal ? j + d : j;
      if (ii < 0 || jj < 0 || ii >= columns || jj >= rows) continue;
      const o = occ[jj * columns + ii];
      if (o && o !== self + 1) return true;
    }
    return false;
  };
  const hardRange = Math.ceil(lineGap / step) - 1,
    softRange = Math.ceil(comfort / step) - 1;

  const route = (
    index: number
  ): { cells: number[]; from: Port; to: Port; cost: number; crossings: number } | null => {
    const { a, b } = edges[index];
    const kind = kindOf(a, b);
    const starts = ports(a, b, kind),
      goals = ports(b, a, kind);
    if (!starts.length || !goals.length) return null;
    const goalAt = new Map<number, Port>();
    for (const goal of goals) {
      if (
        avoid[goal.cell] ||
        parallelBlocked(goal.cell, goal.dir < 2, index, hardRange) ||
        (labelOcc[goal.cell] && labelOcc[goal.cell] !== index + 1)
      )
        continue;
      goalAt.set(goal.cell * 4 + reverse[goal.dir], goal);
    }
    const box = hull(a, b);
    const target = b === room ? frame! : cards.get(b)!;
    const heuristic = (cell: number) => {
      const x = X(cell),
        y = Y(cell);
      return (
        Math.max(0, target.x - clearance - x, x - target.x - target.w - clearance) +
        Math.max(0, target.y - clearance - y, y - target.y - target.h - clearance)
      );
    };
    gScore.fill(Infinity);
    closed.fill(0);
    const heap = new Heap();
    for (const start of starts) {
      if (
        avoid[start.cell] ||
        parallelBlocked(start.cell, start.dir < 2, index, hardRange) ||
        (labelOcc[start.cell] && labelOcc[start.cell] !== index + 1)
      )
        continue;
      const state = start.cell * 4 + start.dir,
        cost = start.stub + offCenterCost * start.off;
      if (cost < gScore[state]) {
        gScore[state] = cost;
        parent[state] = -1 - starts.indexOf(start);
        heap.push(cost + heuristic(start.cell), state);
      }
    }
    let found = -1;
    while (heap.size) {
      const state = heap.pop();
      if (closed[state]) continue;
      closed[state] = 1;
      if (goalAt.has(state)) {
        found = state;
        break;
      }
      const cell = state >> 2,
        dir = state & 3;
      const i = cell % columns,
        j = Math.floor(cell / columns);
      const here = region[cell];
      const occupied =
        (hOcc[cell] && hOcc[cell] !== index + 1) || (vOcc[cell] && vOcc[cell] !== index + 1);
      for (let next = 0; next < 4; next++) {
        if (next === reverse[dir]) continue;
        if (next !== dir && (occupied || here === 2 || here === 3)) continue;
        const ii = i + DX[next],
          jj = j + DY[next];
        if (ii < 0 || jj < 0 || ii >= columns || jj >= rows) continue;
        const to = jj * columns + ii;
        const r = region[to];
        if (r === 4 || avoid[to]) continue;
        if (labelOcc[to] && labelOcc[to] !== index + 1) continue;
        const horizontal = next < 2;
        if (r === 2 && !horizontal) continue;
        if (r === 3 && horizontal) continue;
        if (kind === "in" && r !== 1) continue;
        if (kind === "out" && r !== 0) continue;
        let cost = step + (next !== dir ? bendCost : 0);
        if ((r === 2 || r === 3) && here !== r) cost += frameCost;
        if (parallelBlocked(to, horizontal, index, hardRange)) continue;
        if (parallelBlocked(to, horizontal, index, softRange)) cost += nearCost * step;
        const across = horizontal ? vOcc[to] : hOcc[to];
        if (across && across !== index + 1) {
          if (bends[to] && bends[to] !== index + 1) continue;
          cost += crossCost;
        }
        const x = X(to),
          y = Y(to);
        const outside = Math.max(box.x0 - x, x - box.x1, box.y0 - y, y - box.y1);
        if (outside > hullSlack) cost += hullCost * step;
        const nextState = to * 4 + next;
        const reached = goalAt.get(nextState);
        if (reached) cost += offCenterCost * reached.off;
        const g = gScore[state] + cost;
        if (g < gScore[nextState]) {
          gScore[nextState] = g;
          parent[nextState] = state;
          heap.push(g + heuristic(to), nextState);
        }
      }
    }
    if (found < 0) return null;
    const goal = goalAt.get(found)!;
    const trail: number[] = [];
    let state = found,
      startIndex = -1;
    for (;;) {
      trail.push(state >> 2);
      const p = parent[state];
      if (p < 0) {
        startIndex = -1 - p;
        break;
      }
      state = p;
    }
    trail.reverse();
    let crossings = 0;
    for (const cell of trail)
      if (
        (hOcc[cell] && vOcc[cell] === 0 && hOcc[cell] !== index + 1) ||
        (vOcc[cell] && hOcc[cell] === 0 && vOcc[cell] !== index + 1)
      )
        crossings++;
    return {
      cells: trail,
      from: starts[startIndex],
      to: goal,
      cost: gScore[found] + goal.stub,
      crossings,
    };
  };

  const mark = (index: number, trail: number[], on: boolean) => {
    const value = on ? index + 1 : 0;
    for (let k = 0; k < trail.length; k++) {
      const cell = trail[k],
        prev = trail[k - 1],
        next = trail[k + 1];
      const horizontalIn = prev !== undefined && Math.abs(prev - cell) === 1;
      const horizontalOut = next !== undefined && Math.abs(next - cell) === 1;
      const verticalIn = prev !== undefined && !horizontalIn,
        verticalOut = next !== undefined && !horizontalOut;
      const write = (occ: Int16Array) => {
        if (on ? !occ[cell] : occ[cell] === index + 1) occ[cell] = value;
      };
      if (horizontalIn || horizontalOut) write(hOcc);
      if (verticalIn || verticalOut) write(vOcc);
      if ((horizontalIn && verticalOut) || (verticalIn && horizontalOut)) write(bends);
    }
  };
  const stubCells = (port: Port) => {
    const out: number[] = [];
    for (let d = 0; d < port.stub; d += step) {
      const cell = cellAt(port.border.x + DX[port.dir] * d, port.border.y + DY[port.dir] * d);
      if (
        cell >= 0 &&
        Math.abs(X(cell) - (port.border.x + DX[port.dir] * d)) < 0.01 &&
        Math.abs(Y(cell) - (port.border.y + DY[port.dir] * d)) < 0.01
      )
        out.push(cell);
    }
    return out;
  };
  const full = (result: { cells: number[]; from: Port; to: Port }) => [
    ...stubCells(result.from),
    ...result.cells,
    ...stubCells(result.to).reverse(),
  ];

  const pointsOf = (result: { cells: number[]; from: Port; to: Port }) => {
    const raw: Point[] = [
      result.from.border,
      ...result.cells.map((cell) => ({ x: X(cell), y: Y(cell) })),
      result.to.border,
    ];
    return raw.filter((p, k) => {
      const a = raw[k - 1],
        b = raw[k + 1];
      return (
        !a ||
        !b ||
        !(
          (Math.abs(p.x - a.x) < 1e-6 && Math.abs(p.x - b.x) < 1e-6) ||
          (Math.abs(p.y - a.y) < 1e-6 && Math.abs(p.y - b.y) < 1e-6)
        )
      );
    });
  };
  const labelGap = 2,
    labelClear = 6;
  const reserved: ({ rect: Rect; option: number; on: boolean } | null)[] = new Array(
    lineCount
  ).fill(null);
  const touches = (a: Rect, b: Rect, pad: number) =>
    a.x < b.x + b.w + pad &&
    a.x + a.w + pad > b.x &&
    a.y < b.y + b.h + pad &&
    a.y + a.h + pad > b.y;
  const cellsIn = (r: Rect, pad: number, visit: (cell: number) => boolean | void) => {
    const i0 = Math.max(0, Math.ceil((r.x - pad - x0) / step)),
      i1 = Math.min(columns - 1, Math.floor((r.x + r.w + pad - x0) / step));
    const j0 = Math.max(0, Math.ceil((r.y - pad - y0) / step)),
      j1 = Math.min(rows - 1, Math.floor((r.y + r.h + pad - y0) / step));
    for (let j = j0; j <= j1; j++)
      for (let i = i0; i <= i1; i++) if (visit(j * columns + i) === false) return false;
    return true;
  };
  const frameLines = frame
    ? [
        { x: frame.x, y: frame.y, w: 0, h: frame.h },
        { x: frame.x + frame.w, y: frame.y, w: 0, h: frame.h },
        { x: frame.x, y: frame.y, w: frame.w, h: 0 },
        { x: frame.x, y: frame.y + frame.h, w: frame.w, h: 0 },
      ]
    : [];
  const perForm = 16;
  const placeLabel = (
    index: number,
    points: Point[],
    collect?: { rect: Rect; option: number }[]
  ) => {
    const runs = points
      .slice(1)
      .map((p, k) => ({
        a: points[k],
        b: p,
        length: Math.abs(p.x - points[k].x) + Math.abs(p.y - points[k].y),
      }))
      .filter((run) => run.length >= 12)
      .sort((u, v) => v.length - u.length);
    const own = (r: Rect) =>
      points.slice(1).some((p, k) => {
        const a = points[k];
        const seg = {
          x: Math.min(a.x, p.x),
          y: Math.min(a.y, p.y),
          w: Math.abs(a.x - p.x),
          h: Math.abs(a.y - p.y),
        };
        return touches(seg, r, -0.5);
      });
    const fits = (r: Rect) =>
      r.x >= x0 + 1 &&
      r.y >= y0 + 1 &&
      r.x + r.w <= x1 - 1 &&
      r.y + r.h <= y1 - 1 &&
      ![...cards.values()].some((card) => touches(card, r, 3)) &&
      !input.blocked.some((b) => touches(b, r, 3)) &&
      !frameLines.some((line) => touches(line, r, 3)) &&
      !reserved.some((other) => other && touches(other.rect, r, 4)) &&
      !own(r) &&
      cellsIn(
        r,
        labelClear - 0.01,
        (cell) =>
          !((hOcc[cell] && hOcc[cell] !== index + 1) || (vOcc[cell] && vOcc[cell] !== index + 1))
      );
    const ownOther = (r: Rect, run: { a: Point; b: Point }) =>
      points.slice(1).some((p, k) => {
        const a = points[k];
        if (a === run.a && p === run.b) return false;
        const seg = {
          x: Math.min(a.x, p.x),
          y: Math.min(a.y, p.y),
          w: Math.abs(a.x - p.x),
          h: Math.abs(a.y - p.y),
        };
        return touches(seg, r, 0);
      });
    const onFits = (r: Rect, run: { a: Point; b: Point }) =>
      r.x >= x0 + 1 &&
      r.y >= y0 + 1 &&
      r.x + r.w <= x1 - 1 &&
      r.y + r.h <= y1 - 1 &&
      ![...cards.values()].some((card) => touches(card, r, 3)) &&
      !input.blocked.some((b) => touches(b, r, 3)) &&
      !frameLines.some((line) => touches(line, r, 3)) &&
      !reserved.some((other) => other && touches(other.rect, r, 4)) &&
      !ownOther(r, run) &&
      cellsIn(
        r,
        labelClear - 0.01,
        (cell) =>
          !((hOcc[cell] && hOcc[cell] !== index + 1) || (vOcc[cell] && vOcc[cell] !== index + 1))
      );
    forms: for (const [option, { w, h }] of edges[index].labels.entries()) {
      let count = 0;
      for (const inset of [false, true])
        for (const run of runs) {
          const { a, b } = run;
          const vertical = Math.abs(a.x - b.x) < 1e-6;
          const low = vertical ? Math.min(a.y, b.y) : Math.min(a.x, b.x),
            high = vertical ? Math.max(a.y, b.y) : Math.max(a.x, b.x);
          const span = vertical ? h : w,
            mid = (low + high) / 2,
            room = (high - low - span) / 2 - 6;
          const depth = vertical ? w : h,
            at = vertical ? a.x : a.y;
          for (const across of acrossRun(depth).slice(inset ? 1 : 0, inset ? undefined : 1))
            for (let shift = 0; shift <= room; shift += step)
              for (const center of shift ? [mid - shift, mid + shift] : [mid]) {
                const r = vertical
                  ? { x: at - across, y: center - span / 2, w, h }
                  : { x: center - span / 2, y: at - across, w, h };
                if (!onFits(r, run)) continue;
                if (!collect) return { rect: r, option, on: true };
                collect.push({ rect: r, option });
                if (++count === perForm) continue forms;
              }
        }
    }
    if (collect) return null;
    for (const [option, { w, h }] of edges[index].labels.entries()) {
      for (const { a, b } of runs) {
        const vertical = Math.abs(a.x - b.x) < 1e-6;
        const low = vertical ? Math.min(a.y, b.y) : Math.min(a.x, b.x),
          high = vertical ? Math.max(a.y, b.y) : Math.max(a.x, b.x);
        const span = vertical ? h : w,
          mid = (low + high) / 2;
        for (let shift = 0; shift <= (high - low) / 2; shift += step)
          for (const center of shift ? [mid - shift, mid + shift] : [mid]) {
            for (const side of [1, -1]) {
              const r = vertical
                ? { x: side > 0 ? a.x + labelGap : a.x - labelGap - w, y: center - span / 2, w, h }
                : { x: center - span / 2, y: side > 0 ? a.y + labelGap : a.y - labelGap - h, w, h };
              if (fits(r)) return { rect: r, option, on: false };
            }
          }
      }
    }
    return null;
  };
  const markLabel = (index: number, label: { rect: Rect } | null, on: boolean) => {
    if (!label) return;
    cellsIn(label.rect, labelClear - 0.01, (cell) => {
      if (on ? !labelOcc[cell] : labelOcc[cell] === index + 1) labelOcc[cell] = on ? index + 1 : 0;
    });
  };

  const order = edges
    .map((_, index) => index)
    .sort((p, q) => {
      const span = (k: number) => {
        const h = hull(edges[k].a, edges[k].b);
        return h.x1 - h.x0 + h.y1 - h.y0;
      };
      return span(p) - span(q) || (edges[p].key < edges[q].key ? -1 : 1);
    });
  type Result = { cells: number[]; from: Port; to: Port; cost: number; crossings: number };
  const results: (Result | null)[] = new Array(lineCount).fill(null);
  const settle = (index: number, result: Result) => {
    results[index] = result;
    mark(index, full(result), true);
    reserved[index] = placeLabel(index, pointsOf(result));
    if (input.reserve !== false) markLabel(index, reserved[index], true);
  };
  const lift = (index: number) => {
    markLabel(index, reserved[index], false);
    reserved[index] = null;
    mark(index, full(results[index]!), false);
  };
  for (const index of order) {
    const result = route(index);
    if (!result) return null;
    settle(index, result);
  }
  const labelled = (index: number) => !edges[index].labels.length || !!reserved[index]?.on;
  const tries = 4;
  if (input.reserve === false) placeTogether();
  else
    for (let round = 0; round < 2; round++) {
      let changed = false;
      for (const index of order) {
        const old = results[index]!,
          oldLabel = reserved[index],
          oldOn = labelled(index);
        if (!old.crossings && oldOn) continue;
        lift(index);
        let best: Result | null = null,
          bestOn = false;
        const consider = (fresh: Result | null) => {
          if (!fresh) return false;
          settle(index, fresh);
          const on = labelled(index);
          lift(index);
          if (
            fresh.crossings < old.crossings ||
            (fresh.crossings === old.crossings &&
              ((on && !oldOn) || (!oldLabel && !!reserved[index])))
          ) {
            if (
              !best ||
              fresh.crossings < best.crossings ||
              (fresh.crossings === best.crossings && on && !bestOn)
            ) {
              best = fresh;
              bestOn = on;
            }
          }
          return on;
        };
        let trail = full(old),
          on = consider(route(index));
        for (let attempt = 0; attempt < tries && !on && edges[index].labels.length; attempt++) {
          for (const cell of trail)
            for (let d = -2; d <= 2; d++)
              for (const next of [cell + d, cell + d * columns])
                if (next >= 0 && next < cells) avoid[next] = 1;
          const fresh = route(index);
          if (!fresh) break;
          trail = full(fresh);
          on = consider(fresh);
        }
        avoid.fill(0);
        settle(index, best ?? old);
        if (best) changed = true;
      }
      if (!changed) break;
    }
  function placeTogether() {
    const crossingsOn = (trail: number[]) =>
      trail.filter((cell) => hOcc[cell] && vOcc[cell] && hOcc[cell] !== vOcc[cell]).length;
    const crossingTotal = () => {
      let n = 0;
      for (let cell = 0; cell < cells; cell++)
        if (hOcc[cell] && vOcc[cell] && hOcc[cell] !== vOcc[cell]) n++;
      return n;
    };
    const arrange = () => {
      reserved.fill(null);
      const places = new Map<number, { rect: Rect; option: number }[]>();
      for (const index of order)
        if (edges[index].labels.length) {
          const list: { rect: Rect; option: number }[] = [];
          placeLabel(index, pointsOf(results[index]!), list);
          if (list.length) places.set(index, list);
        }
      const list = [...places.keys()].sort((p, q) => places.get(p)!.length - places.get(q)!.length);
      const chosen: number[] = new Array(list.length).fill(-1);
      let best = { count: -1, cost: Infinity, pick: [] as number[] },
        budget = 20000;
      const walk = (depth: number, count: number, cost: number) => {
        if (--budget < 0) return;
        const most = count + list.length - depth;
        if (most < best.count || (most === best.count && cost >= best.cost)) return;
        if (depth === list.length) {
          best = { count, cost, pick: [...chosen] };
          return;
        }
        const mine = places.get(list[depth])!;
        for (let c = 0; c < mine.length && budget >= 0; c++) {
          const r = mine[c].rect;
          let clash = false;
          for (let d = 0; d < depth && !clash; d++)
            if (chosen[d] >= 0 && touches(places.get(list[d])![chosen[d]].rect, r, 4)) clash = true;
          if (clash) continue;
          chosen[depth] = c;
          walk(depth + 1, count + 1, cost + c);
        }
        chosen[depth] = -1;
        walk(depth + 1, count, cost);
      };
      walk(0, 0, 0);
      for (const [d, index] of list.entries())
        if ((best.pick[d] ?? -1) >= 0)
          reserved[index] = { ...places.get(index)![best.pick[d]], on: true };
      for (const index of order)
        if (edges[index].labels.length && !reserved[index])
          reserved[index] = placeLabel(index, pointsOf(results[index]!));
      return order.filter(labelled).length;
    };
    let score = { on: arrange(), crossings: crossingTotal() },
      moves = 24;
    const move = (index: number, keepOut: Uint8Array | null) => {
      const before = results[index]!;
      mark(index, full(before), false);
      if (keepOut) avoid.set(keepOut);
      const fresh = route(index);
      avoid.fill(0);
      moves--;
      if (fresh) {
        results[index] = fresh;
        mark(index, full(fresh), true);
        const on = arrange(),
          crossings = crossingTotal();
        if (
          crossings < score.crossings
            ? on >= score.on
            : crossings === score.crossings && on > score.on
        ) {
          score = { on, crossings };
          return { moved: true, trail: full(fresh) };
        }
        mark(index, full(fresh), false);
      }
      results[index] = before;
      mark(index, full(before), true);
      arrange();
      return { moved: false, trail: fresh ? full(fresh) : [] };
    };
    const widen = (mask: Uint8Array, trail: number[], reach: number) => {
      for (const cell of trail) {
        const i = cell % columns,
          j = (cell - i) / columns;
        for (let jj = Math.max(0, j - reach); jj <= Math.min(rows - 1, j + reach); jj++)
          for (let ii = Math.max(0, i - reach); ii <= Math.min(columns - 1, i + reach); ii++)
            mask[jj * columns + ii] = 1;
      }
    };
    for (let round = 0; round < 2 && moves > 0; round++) {
      let changed = false;
      for (const index of order) {
        if (moves <= 0) break;
        if (labelled(index) && !crossingsOn(full(results[index]!))) continue;
        const keepOut = new Uint8Array(cells);
        let trail = full(results[index]!),
          moved = false;
        for (let attempt = 0; attempt <= tries && !moved && trail.length && moves > 0; attempt++) {
          if (attempt) widen(keepOut, trail, 2);
          ({ moved, trail } = move(index, attempt ? keepOut : null));
        }
        if (!moved && !labelled(index)) {
          const size = Math.max(...edges[index].labels.map((l) => Math.max(l.w, l.h)));
          const near = new Uint8Array(cells);
          widen(near, full(results[index]!), Math.ceil((size / 2 + labelClear) / step));
          for (const other of order) {
            if (other === index || moves <= 0 || !full(results[other]!).some((cell) => near[cell]))
              continue;
            if (move(other, near).moved) {
              moved = true;
              break;
            }
          }
        }
        if (moved) changed = true;
      }
      if (!changed) break;
    }
  }
  const routes = new Map<string, Point[]>(),
    labels = new Map<string, { rect: Rect; option: number }>();
  for (const [index, result] of results.entries()) {
    routes.set(edges[index].key, pointsOf(result!));
    if (reserved[index] && (input.reserve !== false || reserved[index]!.on))
      labels.set(edges[index].key, reserved[index]!);
  }
  return { routes, labels };
}
