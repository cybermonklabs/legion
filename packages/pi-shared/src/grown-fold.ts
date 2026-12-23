import { LoopSlice } from "./loop-slice";

interface Walk<S> {
  length: number;
  tip: unknown;
  readonly state: S;
}

const WALKS_KEPT = 4;

export interface GrownFold<S> {
  (entries: readonly unknown[]): S;
  advance(entries: readonly unknown[]): Promise<void>;
}

export function grownFold<S>(
  start: () => S,
  step: (state: S, entry: unknown) => void
): GrownFold<S> {
  const walks = new WeakMap<object, Walk<S>[]>();
  const walkOf = (entries: readonly unknown[]): Walk<S> | undefined => {
    const root = entries[0];
    if (typeof root !== "object" || root === null) return undefined;
    const walked = walks.get(root) ?? [];
    let walk: Walk<S> | undefined;
    for (const known of walked) {
      if (known.length > entries.length || entries[known.length - 1] !== known.tip) continue;
      if (walk === undefined || known.length > walk.length) walk = known;
    }
    if (walk === undefined) {
      walk = { length: 0, state: start(), tip: undefined };
      walked.unshift(walk);
      if (walked.length > WALKS_KEPT) walked.pop();
      walks.set(root, walked);
    }
    return walk;
  };
  const stepNext = (walk: Walk<S>, entries: readonly unknown[]): void => {
    step(walk.state, entries[walk.length]);
    walk.length += 1;
    walk.tip = entries[walk.length - 1];
  };
  const fold = (entries: readonly unknown[]): S => {
    const walk = walkOf(entries);
    if (walk === undefined) {
      const state = start();
      for (const entry of entries) step(state, entry);
      return state;
    }
    while (walk.length < entries.length) stepNext(walk, entries);
    return walk.state;
  };
  const advance = async (entries: readonly unknown[]): Promise<void> => {
    const walk = walkOf(entries);
    if (walk === undefined) return;
    const slice = new LoopSlice();
    while (
      walk.length < entries.length &&
      (walk.length === 0 || entries[walk.length - 1] === walk.tip)
    ) {
      stepNext(walk, entries);
      if (slice.spent) await slice.next();
    }
  };
  return Object.assign(fold, { advance });
}

export function grownWalk<T>(pick: (entry: unknown) => T | undefined): GrownFold<readonly T[]> {
  return grownFold<T[]>(
    () => [],
    (found, entry) => {
      const kept = pick(entry);
      if (kept !== undefined) found.push(kept);
    }
  );
}
