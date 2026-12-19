/** JSON-persisted reducer states and independent full folds for reader comparisons across cuts. */
import { expect } from "bun:test";
import type { HostEntry, SessionReducer } from "../src/pi-types";
import { foldReducer } from "../src/session-reducers";

/** The state a compaction's record stores for one reducer, and the entry its cut is at. */
interface StoredState {
  readonly cut: string;
  readonly state: unknown;
}

/** The index in `entries` of the entry whose id is `id`; throws when there is none. */
function indexOf(entries: readonly HostEntry[], id: string): number {
  const index = entries.findIndex((entry) => entry.id === id);
  if (index === -1) throw new Error(`no entry ${id}`);
  return index;
}

/** `state` through JSON, as the record stores it. */
function throughJson(state: unknown): unknown {
  return JSON.parse(JSON.stringify(state)) as unknown;
}

/**
 * The state of `reducer` a compaction's record built at `builtAt` stores, with its cut at the
 * entry `cut`: `base`'s state (the previous record's), or `init()`, folded over the entries of
 * `entries` (file order) from `base`'s cut up to `cut`, each `path` reducer over those of them on
 * the branch (`onPath`, the ids of the branch the compaction is on), then bounded and through
 * JSON.
 */
export function storedState<State>(
  reducer: SessionReducer<State, unknown, never>,
  entries: readonly HostEntry[],
  onPath: ReadonlySet<unknown>,
  cut: string,
  builtAt: number,
  base?: StoredState
): StoredState {
  const state = base === undefined ? reducer.init() : (throughJson(base.state) as State);
  if (!reducer.validate(state)) throw new Error(`${reducer.id} refuses its stored state`);
  const end = indexOf(entries, cut);
  for (let index = base === undefined ? 0 : indexOf(entries, base.cut); index < end; index++) {
    const entry = entries[index];
    if (entry === undefined) continue;
    const on = onPath.has(entry.id);
    if (reducer.scope === "file" || on) reducer.step(state, entry, { onPath: on });
  }
  const bounded = reducer.bound === undefined ? state : reducer.bound(state, builtAt);
  return { cut, state: throughJson(bounded) };
}

/**
 * `reducer`'s answer for `query` at `now` as a session resumed from `stored` reads it: the stored
 * state, folded over the entries from its cut on, the branch's (`branch`, root first) for a `path`
 * reducer and every entry for a `file` one.
 */
function resumedAnswer<State, Answer, Query>(
  reducer: SessionReducer<State, Answer, Query>,
  entries: readonly HostEntry[],
  branch: readonly HostEntry[],
  stored: StoredState,
  now: number,
  query: Query
): Answer {
  const state = throughJson(stored.state);
  if (!reducer.validate(state)) throw new Error(`${reducer.id} refuses its stored state`);
  if (reducer.scope === "path") {
    for (const entry of branch.slice(indexOf(branch, stored.cut))) {
      reducer.step(state, entry, { onPath: true });
    }
  } else {
    const onPath = new Set(branch.map((entry) => entry.id));
    for (const entry of entries.slice(indexOf(entries, stored.cut))) {
      reducer.step(state, entry, { onPath: onPath.has(entry.id) });
    }
  }
  return reducer.read(state, now, query);
}

/** `reducer`'s answer for `query` at `now` from a full read: folded from `init()`. */
export function fullAnswer<State, Answer, Query>(
  reducer: SessionReducer<State, Answer, Query>,
  entries: readonly HostEntry[],
  branch: readonly HostEntry[],
  now: number,
  query: Query
): Answer {
  return reducer.read(
    foldReducer(reducer as SessionReducer<State, unknown, never>, entries, branch),
    now,
    query
  );
}

/** Compose JSON-persisted states across successive cuts, checking the bound's idempotence. */
export function resumedAcross<State, Answer, Query>(
  reducer: SessionReducer<State, Answer, Query>,
  entries: readonly HostEntry[],
  branch: readonly HostEntry[],
  query: Query,
  cuts: readonly string[],
  now: number
): Answer {
  let base: StoredState | undefined;
  const onPath = new Set(branch.map((entry) => entry.id));
  for (const cut of cuts) {
    const at = Date.parse(String(entries.find((entry) => entry.id === cut)?.timestamp));
    base = storedState(reducer, entries, onPath, cut, at, base);
    if (reducer.bound !== undefined) {
      expect(reducer.bound(structuredClone(base.state) as State, at)).toEqual(base.state as State);
    }
  }
  if (base === undefined) throw new Error("a resume needs a cut");
  return resumedAnswer(reducer, entries, branch, base, now, query);
}

/**
 * Seeded file-order entries and their final root-to-leaf branch. Every 47th entry returns to an
 * earlier ancestor, leaving an abandoned branch. Cuts lie on the final branch, at four successive
 * compaction boundaries. The payload callback supplies the plugin's actual entry kinds.
 */
export function generatedHistory(
  seed: number,
  count: number,
  start: number,
  interval: number,
  payload: (index: number, random: (limit: number) => number, at: number) => Record<string, unknown>
): { entries: HostEntry[]; branch: HostEntry[]; cuts: string[]; now: number } {
  let state = seed >>> 0;
  const random = (limit: number): number => {
    state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
    return Math.floor((state / 0x1_0000_0000) * limit);
  };
  const entries: HostEntry[] = [];
  const branch: HostEntry[] = [];
  for (let index = 0; index < count; index++) {
    if (index > 0 && index % 47 === 0) {
      branch.splice(Math.max(1, branch.length - 1 - random(8)));
    }
    const at = start + index * interval;
    const entry: HostEntry = {
      ...payload(index, random, at),
      id: `generated-${seed}-${index}`,
      parentId: branch.at(-1)?.id ?? null,
      timestamp: new Date(at).toISOString(),
    };
    entries.push(entry);
    branch.push(entry);
  }
  const cuts = [0.2, 0.4, 0.6, 0.8].map((fraction) =>
    String(branch[Math.floor(branch.length * fraction)]?.id)
  );
  return { entries, branch, cuts, now: start + count * interval };
}
