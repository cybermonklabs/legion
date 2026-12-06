import type {
  AnySessionReducer,
  HostEntry,
  PiApi,
  SessionContext,
  SessionReducer,
} from "./pi-types";

/**
 * Declares, at load, what a compaction's resume record keeps of a plugin's entries: each reducer
 * of `reducers`, whose state the record stores, and the carry rule `none` for each name of
 * `uncarried`, every `customType` the plugin writes, so the record copies none of their entries:
 * the plugin's readers read their reducers. A host with no session reducers is left as it is: a
 * build that has carry rules but no reducers reads these entries from the record's copies, which
 * `none` would leave out, and an older build has neither.
 */
export function declareSessionReducers(
  pi: Pick<PiApi, "registerCarryRule" | "registerSessionReducer">,
  uncarried: readonly string[],
  reducers: readonly AnySessionReducer[]
): void {
  if (pi.registerSessionReducer === undefined) return;
  for (const reducer of reducers) pi.registerSessionReducer(reducer);
  for (const name of uncarried) pi.registerCarryRule?.(name, "none");
}

/** The members of a session's manager a reducer read takes. */
export type ReducerManager = Pick<
  SessionContext["sessionManager"],
  "readReducer" | "getBranch" | "getEntries"
>;

/** `entry`'s id, as the branch's ids are matched. */
function entryId(entry: unknown): unknown {
  return typeof entry === "object" && entry !== null && "id" in entry ? entry.id : undefined;
}

/**
 * `reducer`'s state folded from `init()` over every object of `entries` (file order) or of
 * `branch` (root first), as Oh My Pi folds a full read: a `path` reducer steps over the branch, a
 * `file` reducer over every entry, told whether it lies on the branch. No bound limits it.
 */
export function foldReducer<State>(
  reducer: SessionReducer<State, unknown, never>,
  entries: readonly unknown[],
  branch: readonly unknown[]
): State {
  const state = reducer.init();
  const objects = (list: readonly unknown[]) =>
    list.filter((entry): entry is HostEntry => typeof entry === "object" && entry !== null);
  if (reducer.scope === "path") {
    for (const entry of objects(branch)) reducer.step(state, entry, { onPath: true });
    return state;
  }
  const onPath = new Set(branch.map(entryId));
  for (const entry of objects(entries)) {
    reducer.step(state, entry, { onPath: onPath.has(entryId(entry)) });
  }
  return state;
}

/**
 * `reducer`'s answer for `query`: the host's own read (`readReducer`), from the newest resume
 * record that stores its state plus the entries from that record's cut on, which throws Oh My
 * Pi's `SessionHistoryNotLoadedError` where the answer needs older entries the session has not
 * loaded (`./session-history`'s `readHistory` loads them and reads again); on a host with no
 * session reducers, the same fold over every entry it holds (`foldReducer`), the one way each
 * reader here reads on every host.
 */
export function readReducer<State, Answer, Query>(
  manager: ReducerManager,
  reducer: SessionReducer<State, Answer, Query>,
  query: Query
): Answer {
  if (manager.readReducer !== undefined) return manager.readReducer(reducer, query);
  const state = foldReducer(
    reducer as SessionReducer<State, unknown, never>,
    reducer.scope === "file" ? manager.getEntries() : [],
    manager.getBranch?.() ?? []
  );
  return reducer.read(state, Date.now(), query);
}
