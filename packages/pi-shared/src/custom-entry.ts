/**
 * The custom transcript entries a plugin reads back. A plugin state a worker keeps across a
 * `--resume` relaunch rides a `pi.appendEntry` custom entry of its own type
 * (`./phase-stall`'s `legion-phase-stall`), and is restored this way: newest first, and a record
 * this build cannot read is passed over rather than read in part.
 */

/** The data of every `customType` entry among a session's entries (`sessionManager.getBranch` or
 *  `getEntries`: a `pi.appendEntry` write is a `custom` entry holding its `data`), in the order
 *  written. An entry with no `data` is passed over. Each reader checks the data's shape itself:
 *  pi-envoy's replay ledger records (`missed-messages.ts`) and the answers messages a request sent
 *  (`session-answers-context.ts`), and the re-read messages of pi-legion's controller
 *  (`src/controller-open-records.ts`). */
export function customEntries(entries: readonly unknown[], customType: string): unknown[] {
  const found: unknown[] = [];
  for (const entry of entries) {
    if (typeof entry !== "object" || entry === null) continue;
    if (!("type" in entry) || entry.type !== "custom") continue;
    if (!("customType" in entry) || entry.customType !== customType) continue;
    if (!("data" in entry)) continue;
    found.push(entry.data);
  }
  return found;
}

/**
 * The newest `customType` entry of the branch whose data `read` answers for, or undefined when
 * the branch holds none: the walk goes newest first and stops at the first answer, so an entry
 * `read` answers undefined for — an older build's record, one with a field of the wrong type — is
 * passed over and an older readable entry behind it is still found.
 *
 * The branch is read as `readonly unknown[]` and narrowed field by field, as every reader of it
 * in this package is: a host whose entry shape differs leaves the caller with nothing rather than
 * throwing inside an event handler.
 */
export function lastCustomEntry<T>(
  branch: readonly unknown[],
  customType: string,
  read: (data: object) => T | undefined
): T | undefined {
  for (let index = branch.length - 1; index >= 0; index -= 1) {
    const entry = branch[index];
    if (
      typeof entry === "object" &&
      entry !== null &&
      "type" in entry &&
      entry.type === "custom" &&
      "customType" in entry &&
      entry.customType === customType &&
      "data" in entry &&
      typeof entry.data === "object" &&
      entry.data !== null
    ) {
      const value = read(entry.data);
      if (value !== undefined) return value;
    }
  }
  return undefined;
}

/** What a `grownFold` has walked of one array: how far, the entry it ended at, and its state. */
interface GrownState<S> {
  length: number;
  tip: unknown;
  readonly state: S;
}

/** How many arrays of one session a `grownFold` keeps a walk of: a reader is handed one kind. */
const GROWN_WALKS_KEPT = 4;

/**
 * A walk of a session's entries (`sessionManager.getBranch` or `getEntries`) that folds each into
 * a state made by `start` (`step`, in order) and, handed an array again as it grows at its end,
 * folds only the entries it gained. A request reads every entry of a long session this way once,
 * not on each request: the host builds a new array on each call, and an older entry's fields sit
 * behind accessors. An array is known by its first entry and by the entry at the end of what was
 * walked: of two branches from one root, or a branch and the entries in the order written, one
 * that holds that entry at that place holds the same entries before it. The longest walk an array
 * holds is taken up, and any other array is walked from its start. The state it answers goes on
 * growing with later calls, so a caller reads it before the next call and keeps none of it.
 */
export function grownFold<S>(
  start: () => S,
  step: (state: S, entry: unknown) => void
): (entries: readonly unknown[]) => S {
  const walks = new WeakMap<object, GrownState<S>[]>();
  return (entries) => {
    const root = entries[0];
    if (typeof root !== "object" || root === null) {
      const state = start();
      for (const entry of entries) step(state, entry);
      return state;
    }
    const walked = walks.get(root) ?? [];
    let walk: GrownState<S> | undefined;
    for (const known of walked) {
      if (known.length > entries.length || entries[known.length - 1] !== known.tip) continue;
      if (walk === undefined || known.length > walk.length) walk = known;
    }
    if (walk === undefined) {
      walk = { length: 0, state: start(), tip: undefined };
      walked.unshift(walk);
      if (walked.length > GROWN_WALKS_KEPT) walked.pop();
      walks.set(root, walked);
    }
    for (let index = walk.length; index < entries.length; index += 1) {
      step(walk.state, entries[index]);
    }
    walk.length = entries.length;
    walk.tip = entries.at(-1);
    return walk.state;
  };
}

/** A `grownFold` that keeps, in order, what `pick` finds in each entry. */
export function grownWalk<T>(
  pick: (entry: unknown) => T | undefined
): (entries: readonly unknown[]) => readonly T[] {
  return grownFold<T[]>(
    () => [],
    (found, entry) => {
      const kept = pick(entry);
      if (kept !== undefined) found.push(kept);
    }
  );
}
