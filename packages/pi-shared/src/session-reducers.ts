import { ENVOY_PLUGIN_INTERFACE_VERSION, envoyPluginInterface } from "./interface";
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
 *
 * The first copy registers each id once per process and publishes that exact object through the
 * shared interface. Re-bound factories and independently bundled copies join those declarations;
 * they neither take the host's ownership nor replace its module hashes in the reducer digest.
 * A foreign interface is left untouched, as at publish: this copy declares nothing there, rather
 * than failing its load on an id the other build already owns. Its hooks retain the host's
 * full-history admission for extensions with no registered reducers.
 */
export function declareSessionReducers(
  pi: Pick<PiApi, "registerCarryRule" | "registerSessionReducer">,
  uncarried: readonly string[],
  reducers: readonly AnySessionReducer[]
): void {
  if (pi.registerSessionReducer === undefined) return;
  const iface = envoyPluginInterface();
  if (iface.version !== ENVOY_PLUGIN_INTERFACE_VERSION) return;
  let registered = false;
  for (const reducer of reducers) {
    if (iface.sessionReducers.has(reducer.id)) continue;
    pi.registerSessionReducer(reducer);
    iface.sessionReducers.set(reducer.id, reducer);
    registered = true;
  }
  if (registered) {
    for (const name of uncarried) pi.registerCarryRule?.(name, "none");
  }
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
 * On a reducer host, same-interface copies read through the first copy's registered object:
 * an unregistered lookalike cannot read an extension owner's stored state. Resolve the interface
 * on every read; neither the declaration nor this helper keeps a session manager.
 */
export function readReducer<State, Answer, Query>(
  manager: ReducerManager,
  reducer: SessionReducer<State, Answer, Query>,
  query: Query
): Answer {
  if (manager.readReducer !== undefined) {
    const iface = envoyPluginInterface();
    const canonical =
      iface.version === ENVOY_PLUGIN_INTERFACE_VERSION
        ? iface.sessionReducers.get(reducer.id)
        : undefined;
    return manager.readReducer(
      (canonical ?? reducer) as SessionReducer<State, Answer, Query>,
      query
    );
  }
  const state = foldReducer(
    reducer as SessionReducer<State, unknown, never>,
    reducer.scope === "file" ? manager.getEntries() : [],
    manager.getBranch?.() ?? []
  );
  return reducer.read(state, Date.now(), query);
}
