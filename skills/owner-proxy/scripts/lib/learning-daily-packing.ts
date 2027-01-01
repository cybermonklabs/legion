import { checkWakeDeadline } from "./wake-deadline.ts";

export const MAX_ASK_OPTIONS = 8;
export const MAX_ASK_WORDING = 32_000;

interface Bin {
  remaining: number;
  indexes: number[];
}

export function packLearningChoices(units: number[], capacity: number): number[][] {
  const fits = (bin: Bin, size: number) =>
    bin.indexes.length < MAX_ASK_OPTIONS && bin.remaining >= size;
  const ordered = units.map((size, index) => ({ size, index }));
  ordered.sort((left, right) => right.size - left.size || left.index - right.index);
  const greedy: Bin[] = [];
  for (const { size, index } of ordered) {
    let bin = greedy.find((candidate) => fits(candidate, size));
    if (!bin) {
      bin = { remaining: capacity, indexes: [] };
      greedy.push(bin);
    }
    bin.remaining -= size;
    bin.indexes.push(index);
  }

  let solution = greedy;
  const lower = Math.max(
    Math.ceil(units.length / MAX_ASK_OPTIONS),
    Math.ceil(units.reduce((total, size) => total + size, 0) / capacity)
  );
  for (let count = lower; count < greedy.length; count++) {
    const bins = Array.from({ length: count }, (): Bin => ({ remaining: capacity, indexes: [] }));
    const tried = new Set<string>();
    function place(next: number): boolean {
      if (next === ordered.length) return true;
      checkWakeDeadline();
      const { size, index } = ordered[next];
      const signature = bins.map((bin) => `${bin.indexes.length}:${bin.remaining}`);
      const state = `${next}/${signature.slice().sort().join(",")}`;
      if (tried.has(state)) return false;
      const equivalent = new Set<string>();
      for (const [slot, bin] of bins.entries()) {
        if (!fits(bin, size) || equivalent.has(signature[slot])) continue;
        equivalent.add(signature[slot]);
        bin.remaining -= size;
        bin.indexes.push(index);
        if (place(next + 1)) return true;
        bin.indexes.pop();
        bin.remaining += size;
      }
      tried.add(state);
      return false;
    }
    if (place(0)) {
      solution = bins;
      break;
    }
  }
  return solution
    .map(({ indexes }) => indexes.sort((left, right) => left - right))
    .sort((left, right) => left[0] - right[0]);
}
