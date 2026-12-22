/** What a `grownFold` has walked of one array: how far, the entry it ended at, and its state. */
interface Walk<S> {
  length: number;
  tip: unknown;
  readonly state: S;
}

/** How many arrays of one session a `grownFold` keeps a walk of: a reader is handed one kind. */
const WALKS_KEPT = 4;

/** How long `GrownFold.advance` folds before it lets the event loop run. */
const SLICE_MS = 10;

/** A fold of a session's entries that folds only what an array gained since its last walk. */
export interface GrownFold<S> {
  /** The state of `entries`, folded to their end. Later calls and advances fold more entries into
   *  it in place: a caller that keeps it sees it gain what later entries add, and nothing else,
   *  since a walk takes up only an array that holds the entries it walked. */
  (entries: readonly unknown[]): S;
  /** Folds what `entries` gained into the walk the next call takes up, a slice of the event loop
   *  at a time, so that call folds nothing it read here. */
  advance(entries: readonly unknown[]): Promise<void>;
}

/**
 * A walk of a session's entries (`sessionManager.getBranch` or `getEntries`) that folds each into
 * a state made by `start` (`step`, in order) and, handed an array again as it grows at its end,
 * folds only the entries it gained. A request reads every entry of a long session this way once,
 * not on each request: the host builds a new array on each call, and an older entry's fields sit
 * behind accessors. An array is known by its first entry and by the entry at the end of what was
 * walked: of two branches from one root, or a branch and the entries in the order written, one
 * that holds that entry at that place holds the same entries before it. The longest walk an array
 * holds is taken up, and any other array is walked from its start.
 */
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
  // The walk ends after each entry it folded, so a step that throws leaves it at the entries
  // folded before, and the next call folds none of them again.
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
    let sliceStart = performance.now();
    // A call can take the walk past `entries` while this one yields, or along another array: it
    // goes on only while the walk still ends where `entries` holds its tip.
    while (
      walk.length < entries.length &&
      (walk.length === 0 || entries[walk.length - 1] === walk.tip)
    ) {
      stepNext(walk, entries);
      if (performance.now() - sliceStart < SLICE_MS) continue;
      await new Promise<void>((resolve) => setImmediate(resolve));
      sliceStart = performance.now();
    }
  };
  return Object.assign(fold, { advance });
}

/** A `grownFold` that keeps, in order, what `pick` finds in each entry. */
export function grownWalk<T>(pick: (entry: unknown) => T | undefined): GrownFold<readonly T[]> {
  return grownFold<T[]>(
    () => [],
    (found, entry) => {
      const kept = pick(entry);
      if (kept !== undefined) found.push(kept);
    }
  );
}
