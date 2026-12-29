import { messageFor } from "@legion/envoy-client/errors";
import { logger } from "@oh-my-pi/pi-utils";
import { ENVOY_PLUGIN_INTERFACE_VERSION, envoyPluginInterface } from "./interface";
import { LoopSlice } from "./loop-slice";
import type {
  AnySessionReducer,
  HostEntry,
  PiApi,
  SessionContext,
  SessionReducer,
} from "./pi-types";

/**
 * Declares, at load, what a compaction's resume record keeps of a plugin's entries.
 *
 * On a host that reads through session reducers (`sessionReducerReads` of 1 or more): each reducer
 * of `reducers`, whose state the record stores, and the carry rule `none` for each name of
 * `uncarried`, every `customType` the plugin writes or once wrote, so the record copies none of
 * their entries: the plugin's readers read their reducers, and a resumed session's raw entry reads
 * stop at the host's history fence. On any other host no reducer is registered, not even where
 * `registerSessionReducer` is offered: one registered reducer tells the host that the plugin's hooks
 * can take a session read from its newest compaction on, and a host without the number has not said
 * that its own readers can. The plugin then keeps the host's full-history admission, so no reader takes the record's copies:
 * `none` for every name of `uncarried` too. A host without carry rules either is left as it is.
 *
 * The first copy registers each id once per process and publishes that exact object through the
 * shared interface, and only that copy declares the carry rules, so a later copy never declares a
 * rule again under its own module hash. Each later copy, a re-bound factory or an independently
 * bundled copy, hands the host that object, so the host admits the copy's hooks as reading it on a
 * session read from its newest compaction on: it rebinds a re-bound factory's own registration, and
 * joins a copy at another path to the first copy's, which neither takes the host's ownership nor
 * replaces its module hash in the reducer digest. A host that predates the join refuses a copy at
 * another path with its ownership error: that copy declares nothing, and its hooks keep the host's
 * full-history admission for extensions with no registered reducers. Any other error from a
 * reducer's registration propagates. A carry rule the host refuses is warned about, naming its kind
 * and the host's error, and the other kinds are still declared: the record copies that kind whole.
 * A foreign interface is left untouched, as at publish: this copy declares nothing there, rather
 * than failing its load on an id the other build already owns.
 */
export function declareSessionReducers(
  pi: Pick<PiApi, "registerCarryRule" | "registerSessionReducer" | "sessionReducerReads">,
  uncarried: readonly string[],
  reducers: readonly AnySessionReducer[]
): void {
  const readsReducers = (pi.sessionReducerReads ?? 0) >= 1;
  if (!readsReducers && pi.registerCarryRule === undefined) return;
  const iface = envoyPluginInterface();
  if (iface.version !== ENVOY_PLUGIN_INTERFACE_VERSION) return;
  let registered = false;
  for (const reducer of reducers) {
    const shared = iface.sessionReducers.get(reducer.id);
    if (shared !== undefined) {
      if (!readsReducers) continue;
      try {
        pi.registerSessionReducer?.(shared);
      } catch (error) {
        if (!isOwnershipRefusal(error, shared.id)) throw error;
      }
      continue;
    }
    if (readsReducers) pi.registerSessionReducer?.(reducer);
    iface.sessionReducers.set(reducer.id, reducer);
    registered = true;
  }
  if (!registered) return;
  for (const name of uncarried) {
    try {
      pi.registerCarryRule?.(name, "none");
    } catch (error) {
      logger.warn("the host refused a carry rule; its resume records copy that kind whole", {
        name,
        error: messageFor(error),
      });
    }
  }
}

const SESSION_REDUCER_OWNED = "SESSION_REDUCER_OWNED";

function isOwnershipRefusal(error: unknown, id: string): boolean {
  if (!(error instanceof Error)) return false;
  if ("code" in error) return error.code === SESSION_REDUCER_OWNED;
  const owned = `Session reducer "${id}" belongs to "`;
  return error.message.startsWith(owned) && error.message.endsWith('" cannot register it');
}

/** The members of a session's manager a reducer read takes. */
export type ReducerManager = Pick<
  SessionContext["sessionManager"],
  "readReducer" | "getBranch" | "getEntries"
>;

/** Every entry of the session's file, or its branch on a host that lists no entries. */
function everyEntry(manager: ReducerManager): readonly unknown[] {
  return typeof manager.getEntries === "function"
    ? manager.getEntries()
    : (manager.getBranch?.() ?? []);
}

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

interface FallbackWalk {
  readonly state: unknown;
  readonly root: unknown;
  entries: number;
  entryTip: unknown;
  branch: number;
  branchTip: unknown;
  ahead: { readonly branch: number; readonly tip: unknown } | undefined;
}

interface FallbackRead {
  readonly walk: FallbackWalk;
  readonly list: readonly unknown[];
  readonly onPath: ReadonlySet<unknown> | undefined;
}

const fallbackWalks = new WeakMap<object, FallbackWalk>();

function fallbackRead(
  reducer: AnySessionReducer,
  entries: readonly unknown[],
  branch: readonly unknown[]
): FallbackRead {
  const list = reducer.scope === "path" ? branch : entries;
  const known = fallbackWalks.get(reducer);
  if (
    known !== undefined &&
    known.root === list[0] &&
    known.entries <= list.length &&
    (known.entries === 0 || list[known.entries - 1] === known.entryTip)
  ) {
    if (reducer.scope === "path") return { walk: known, list, onPath: undefined };
    const labelled = known.ahead ?? { branch: known.branch, tip: known.branchTip };
    if (
      labelled.branch <= branch.length &&
      (labelled.branch === 0 || branch[labelled.branch - 1] === labelled.tip)
    ) {
      const added = new Set(list.slice(known.entries).map(entryId));
      if (branch.slice(labelled.branch).every((entry) => added.has(entryId(entry)))) {
        return { walk: known, list, onPath: new Set(branch.slice(known.branch).map(entryId)) };
      }
    }
  }
  const walk: FallbackWalk = {
    state: reducer.init(),
    root: list[0],
    entries: 0,
    entryTip: undefined,
    branch: 0,
    branchTip: undefined,
    ahead: undefined,
  };
  fallbackWalks.set(reducer, walk);
  return {
    walk,
    list,
    onPath: reducer.scope === "path" ? undefined : new Set(branch.map(entryId)),
  };
}

function stepFallback(reducer: AnySessionReducer, { walk, list, onPath }: FallbackRead): void {
  const entry = list[walk.entries];
  if (typeof entry === "object" && entry !== null) {
    reducer.step(walk.state, entry as HostEntry, {
      onPath: onPath === undefined || onPath.has(entryId(entry)),
    });
  }
  walk.entries += 1;
  walk.entryTip = entry;
}

function grownState<State>(
  reducer: SessionReducer<State, unknown, never>,
  entries: readonly unknown[],
  branch: readonly unknown[]
): State {
  const any = reducer as AnySessionReducer;
  const read = fallbackRead(any, entries, branch);
  while (read.walk.entries < read.list.length) stepFallback(any, read);
  read.walk.branch = branch.length;
  read.walk.branchTip = branch.at(-1);
  read.walk.ahead = undefined;
  return read.walk.state as State;
}

/**
 * Advances the fallback folds of `reducers` over what the session gained, in slices of the event
 * loop, on a host without session reducers. While a file-scope walk is part done it records the
 * branch it labels entries against: a read keeps the walk only when its branch extends that one,
 * and a read-ahead stops once a read or another read-ahead takes the walk over. Once the host has
 * moved to another session during a slice, it reads and folds nothing more.
 */
export async function readReducersAhead(
  manager: ReducerManager & Pick<SessionContext["sessionManager"], "getSessionId">,
  reducers: readonly AnySessionReducer[]
): Promise<void> {
  if (manager.readReducer !== undefined) return;
  const session = manager.getSessionId();
  const slice = new LoopSlice();
  for (const reducer of reducers) {
    const branch = manager.getBranch?.() ?? [];
    const read = fallbackRead(reducer, reducer.scope === "file" ? everyEntry(manager) : [], branch);
    const ahead =
      reducer.scope === "file" && read.walk.entries < read.list.length
        ? { branch: branch.length, tip: branch.at(-1) }
        : undefined;
    if (ahead !== undefined) read.walk.ahead = ahead;
    let finished = true;
    while (read.walk.entries < read.list.length) {
      if (slice.spent) {
        const at = read.walk.entries;
        await slice.next();
        if (manager.getSessionId() !== session) return;
        if (
          fallbackWalks.get(reducer) !== read.walk ||
          read.walk.entries !== at ||
          read.walk.ahead !== ahead
        ) {
          finished = false;
          break;
        }
      }
      stepFallback(reducer, read);
    }
    if (finished) {
      read.walk.branch = branch.length;
      read.walk.branchTip = branch.at(-1);
      read.walk.ahead = undefined;
    }
  }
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
  const state = grownState(
    reducer as SessionReducer<State, unknown, never>,
    reducer.scope === "file" ? everyEntry(manager) : [],
    manager.getBranch?.() ?? []
  );
  return reducer.read(state, Date.now(), query);
}
