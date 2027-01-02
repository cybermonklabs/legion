import type { Node as PmNode } from "@milkdown/kit/prose/model";
import type { StepMap } from "@milkdown/kit/prose/transform";
import { mapOf, type Went } from "./steps/carry";
import type { Commit, Waiting, Wire } from "./steps/side";

export interface Gap {
  readonly gap: number;
}

interface Place {
  at: number;
  readonly size: number;
}

const INNER = 2;
const PLACES = ["from", "to", "gapFrom", "gapTo", "target", "pos"] as const;

const shrink = (gaps: readonly Place[], pos: number): number => {
  let less = 0;
  for (const { at, size } of gaps) {
    if (pos <= at) break;
    if (pos < at + size) throw new Error(`the place ${pos} is in a part of the text that did not come`);
    less += size - INNER;
  }
  return pos - less;
};
const grow = (gaps: readonly Place[], pos: number): number => {
  let out = pos;
  for (const { at, size } of gaps) {
    if (pos <= at) break;
    if (pos < at + INNER) throw new Error(`the place ${pos} is in a part of the text that did not come`);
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

  waiting(given: Waiting): Waiting {
    const names: [number, number][] = [];
    let at = 0;
    let next = 0;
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
          put(from + end - 1, 1);
          done = end;
          next++;
        } else done = n;
      }
      at += n;
    }
    return { ...given, side: { ...given.side, names } };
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
