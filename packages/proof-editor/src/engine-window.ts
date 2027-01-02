import { Node as PmNode, type Schema } from "@milkdown/kit/prose/model";
import type { StepMap } from "@milkdown/kit/prose/transform";
import { mapOf, runs, Text, unrun, type Went } from "./steps/carry";
import type { Commit, Waiting, Wire } from "./steps/side";

export interface Gap {
  readonly gap: number;
}

interface Place {
  at: number;
  readonly size: number;
}

const INNER = 2;
const SHELLS = 2;
const PLACES = ["from", "to", "gapFrom", "gapTo", "target", "pos"] as const;

export class Outside extends Error {}

const shrink = (gaps: readonly Place[], pos: number): number => {
  let less = 0;
  for (const { at, size } of gaps) {
    if (pos <= at) break;
    if (pos < at + size) throw new Outside(`the place ${pos} is in a part of the text that did not come`);
    less += size - INNER;
  }
  return pos - less;
};
const grow = (gaps: readonly Place[], pos: number): number => {
  let out = pos;
  for (const { at, size } of gaps) {
    if (pos <= at) break;
    if (pos < at + INNER) throw new Outside(`the place ${pos} is in a part of the text that did not come`);
    out += size - INNER;
  }
  return out;
};
const inMap = (map: Went, as: (pos: number) => number): Went => {
  if ("m" in map && map.m) return { m: map.m.map(as) as [number, number, number] };
  if ("r" in map && map.r) return { r: map.r.map((n, i) => (i % 3 ? n : as(n))) };
  return map;
};
const inStep = (step: unknown, as: (pos: number) => number): unknown => {
  const out = { ...(step as Record<string, unknown>) };
  for (const key of PLACES) if (typeof out[key] === "number") out[key] = as(out[key] as number);
  return out;
};
const through = (gaps: readonly Place[], map: { map(pos: number, assoc?: number): number }): Place[] =>
  gaps.map(({ at, size }) => ({ at: map.map(at, 1), size })).sort((a, b) => a.at - b.at);

export class Shrunk {
  private readonly left: [number, number][] = [];
  private constructor(
    private readonly first: readonly Place[],
    private readonly last: readonly Place[],
    readonly since: readonly Commit[]
  ) {}

  static of(
    blocks: readonly (object | Gap)[],
    doc: PmNode,
    since: readonly Commit[]
  ): Shrunk | null {
    const last: Place[] = [];
    let at = 0;
    blocks.forEach((one, i) => {
      const size = "gap" in one ? one.gap : doc.child(i).nodeSize;
      if ("gap" in one) last.push({ at, size });
      at += size;
    });
    if (!last.length) return null;
    let gaps = last;
    const out: Commit[] = [];
    for (let i = since.length - 1; i >= 0; i--) {
      const commit = since[i] as Commit;
      gaps = through(gaps, mapOf(commit.map).invert());
      const own = gaps;
      out.push({ ...commit, map: inMap(commit.map, (pos) => shrink(own, pos)) });
    }
    return new Shrunk(gaps, last, out.reverse());
  }

  steps(wires: readonly Wire[], mapFor: (step: unknown) => StepMap): Wire[] {
    let gaps = this.last;
    return wires.map((wire) => {
      const own = gaps;
      gaps = through(own, mapFor(wire.step));
      return { ...wire, step: inStep(wire.step, (pos) => shrink(own, pos)) };
    });
  }

  has(places: readonly (readonly [number, number])[]): boolean {
    return !this.first.some(({ at, size }) => places.some(([from, to]) => from < at + size && to > at));
  }

  waiting(given: Waiting): Waiting {
    const names: [number, number][] = [];
    this.left.length = 0;
    let at = 0;
    let next = 0;
    const leave = (from: number, n: number) => {
      if (n > 0) this.left.push([from, n]);
    };
    const put = (from: number, n: number) => {
      if (n <= 0) return;
      const last = names.at(-1);
      if (last && last[0] + last[1] === from) last[1] += n;
      else names.push([from, n]);
    };
    for (const [from, n] of given.side.names) {
      let done = 0;
      while (done < n) {
        const gap = this.first[next];
        if (!gap || gap.at >= at + n) {
          put(from + done, n - done);
          break;
        }
        const start = Math.max(0, gap.at - at);
        const end = gap.at + gap.size - at;
        if (gap.at >= at) {
          put(from + done, start + 1 - done);
          done = start + 1;
        }
        if (end <= n) {
          leave(from + done, end - 1 - done);
          put(from + end - 1, 1);
          done = end;
          next++;
        } else {
          leave(from + done, n - done);
          done = n;
        }
      }
      at += n;
    }
    return { ...given, side: { ...given.side, names } };
  }

  within<T>(run: () => T): T {
    const { find } = Text.prototype;
    const { left } = this;
    let missed: number | undefined;
    Text.prototype.find = function (id) {
      const at = find.call(this, id);
      if (at < 0 && missed === undefined && left.some(([from, n]) => id >= from && id < from + n)) missed = id;
      return at;
    };
    try {
      const out = run();
      if (missed !== undefined) throw new Outside(`the rules asked for ${missed}, in a part of the text that did not come`);
      return out;
    } finally {
      Text.prototype.find = find;
    }
  }

  grown<T extends Wire & { map: Went }>(steps: readonly T[]): T[] {
    let gaps: Place[] = this.last.map(({ at, size }) => ({ at: shrink(this.last, at), size }));
    return steps.map((wire) => {
      const own = gaps;
      const as = (pos: number) => grow(own, pos);
      gaps = through(own, mapOf(wire.map));
      return { ...wire, step: inStep(wire.step, as), map: inMap(wire.map, as) };
    });
  }
}

export interface Entry {
  readonly from: number;
  readonly to: number;
  readonly size: number;
}

export function seenIn(waiting: Waiting, schema: Schema): [number, number][] {
  let end = 0;
  const places = waiting.side.names.map(([from, n]) => {
    const at = end;
    end += n;
    return { from, n, at };
  });
  const out: [number, number][] = [];
  const add = (first: number, last: number) => {
    for (const { from, n, at } of places) {
      const start = Math.max(first, from);
      const stop = Math.min(last + 1, from + n);
      if (start < stop) out.push([at + start - from, at + stop - from]);
    }
  };
  for (const { near } of waiting.edits) {
    if (!near) continue;
    const [before, held, after, now] = near.seen;
    for (const [page, runsOf] of [
      [before, held],
      [after, now],
    ] as const) {
      const names = unrun(runsOf);
      const { children } = PmNode.fromJSON(schema, page);
      let offset = 0;
      children.forEach((node, n) => {
        const start = offset;
        offset += node.nodeSize;
        const ends = n <= SHELLS || n >= children.length - 1 - SHELLS;
        if (!ends && !children.slice(Math.max(0, n - SHELLS), n + SHELLS + 1).some(({ content }) => content.size)) return;
        let first = start;
        for (let i = start + 1; i <= offset; i++)
          if (i === offset || names[i] !== (names[i - 1] as number) + 1) {
            add(names[first] as number, names[i - 1] as number);
            first = i;
          }
      });
    }
  }
  return merged(out);
}

const merged = (places: readonly [number, number][]): [number, number][] => {
  const out: [number, number][] = [];
  for (const [from, to] of [...places].sort((a, b) => a[0] - b[0])) {
    const last = out.at(-1);
    if (last && from <= last[1]) last[1] = Math.max(last[1], to);
    else out.push([from, to]);
  }
  return out;
};

export function touchedBy(
  steps: readonly Wire[],
  mapFor: (step: unknown) => StepMap
): [number, number][] {
  const before: StepMap[] = [];
  const out: [number, number][] = [];
  for (const { step } of steps) {
    const own = step as Partial<Record<(typeof PLACES)[number], number>>;
    const { from, to, pos, target } = own;
    const back = (at: number, assoc: number) => before.reduceRight((place, map) => map.map(place, assoc), at);
    if (from !== undefined && to !== undefined) out.push([back(from, -1), back(to, 1)]);
    for (const one of [pos, target]) if (one !== undefined) out.push([back(one, -1), back(one, 1)]);
    before.push(mapFor(step).invert());
  }
  return out;
}

function changedBy(map: Went): [number, number][] {
  if ("m" in map && map.m) {
    const [from, to, target] = map.m;
    const size = to - from;
    return target >= to
      ? [
          [from, from],
          [target - size, target],
        ]
      : [
          [target, target + size],
          [to, to],
        ];
  }
  const out: [number, number][] = [];
  if (!("r" in map) || !map.r) return out;
  let diff = 0;
  for (let i = 0; i < map.r.length; i += 3) {
    const [start, old, size] = map.r.slice(i, i + 3) as [number, number, number];
    out.push([start + diff, start + diff + size]);
    diff += size - old;
  }
  return out;
}

export function windowOf(
  sizes: readonly number[],
  since: readonly Went[],
  at: readonly (readonly [number, number])[],
  beside = 1,
  ownAlone = false
): Entry[] {
  let places: [number, number][] = at.map(([from, to]) => [from, to]);
  for (const went of since) {
    const map = mapOf(went);
    places = places.map(([from, to]) => [map.map(from, -1), map.map(to, 1)]);
    if (!ownAlone) places.push(...changedBy(went));
  }
  const starts = [0];
  for (const size of sizes) starts.push((starts.at(-1) as number) + size);
  const wanted = sizes.map((_, i) =>
    places.some(([from, to]) => (starts[i + 1] as number) >= from && (starts[i] as number) <= to)
  );
  const near = wanted.map((_, i) => wanted.slice(Math.max(0, i - beside), i + beside + 1).some(Boolean));
  const out: Entry[] = [];
  for (let i = 0; i < sizes.length; ) {
    let end = i;
    while (end < sizes.length && !near[end]) end++;
    const size = (starts[end] as number) - (starts[i] as number);
    if (size > INNER) out.push({ from: i, to: end, size });
    else for (; i < end; i++) out.push({ from: i, to: i + 1, size: 0 });
    i = end;
    if (i < sizes.length) {
      out.push({ from: i, to: i + 1, size: 0 });
      i++;
    }
  }
  return out;
}

export function nearest(waiting: Waiting, most: number): Waiting {
  const first = (pairs: unknown): unknown => runs(unrun(pairs as number[]).slice(0, most));
  const spot = (given: unknown): unknown => {
    if (!given || typeof given !== "object") return given;
    const one = given as Record<string, unknown>;
    const out: Record<string, unknown> = { ...one, up: spot(one.up) };
    if (one.inline === false)
      for (const key of ["before", "tails", "lasts", "after", "heads"]) out[key] = first(one[key]);
    return out;
  };
  return {
    ...waiting,
    edits: waiting.edits.map((edit) => {
      const op = { ...(edit.op as Record<string, unknown>) };
      for (const key of ["spot", "place"]) if (key in op) op[key] = spot(op[key]);
      const { near } = edit;
      return {
        ...edit,
        op,
        ...(near
          ? {
              near: {
                ...near,
                then: near.then.map(
                  ([id, look, types, up, before, after, x, y, left]) =>
                    [id, look, types, up, before.slice(-most), after.slice(0, most), x, y, left] as (typeof near.then)[number]
                ),
              },
            }
          : {}),
      };
    }),
  };
}
