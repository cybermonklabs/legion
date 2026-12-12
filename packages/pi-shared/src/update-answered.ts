/**
 * The sessions of this process that answered the daemon's update message on their pod. pi-legion
 * marks a session when its `legion` tool's `ready_for_update` answered: the pod is about to be
 * replaced, so whatever a continued turn did would go with it. pi-envoy's turn-end stale-ask check
 * reads the mark to continue no turn of that session, and clears it when the session's next run
 * starts (`agent_start`).
 *
 * The record is a key of its own on `globalThis` rather than a member of `EnvoyPluginInterface`
 * (`./interface`), so the interface's shape and `ENVOY_PLUGIN_INTERFACE_VERSION` stay as they are,
 * and a pane that loads a plugin of an earlier release beside one of this release still passes the
 * daemon's boot gate. Each plugin bundles its own copy of this module, so the set is looked up on
 * `globalThis` at each use and never cached at module scope.
 */
const UPDATE_ANSWERED_KEY = Symbol.for("legion.pi-shared.update-answered-sessions");

interface GlobalUpdateAnsweredStore {
  [key: symbol]: Set<string> | undefined;
}

const store = globalThis as typeof globalThis & GlobalUpdateAnsweredStore;

/** Records that `sessionID` answered `ready_for_update`; the first mark of the process creates
 * the set. */
export function markUpdateAnswered(sessionID: string): void {
  let sessions = store[UPDATE_ANSWERED_KEY];
  if (sessions === undefined) {
    sessions = new Set();
    store[UPDATE_ANSWERED_KEY] = sessions;
  }
  sessions.add(sessionID);
}

/** Whether `sessionID` answered `ready_for_update` since its last clear. A read creates nothing,
 * so a process where no session answered holds no set. */
export function hasUpdateAnswered(sessionID: string): boolean {
  return store[UPDATE_ANSWERED_KEY]?.has(sessionID) ?? false;
}

/** Drops the mark of `sessionID`, as its next run starts; a session never marked is left as it
 * was. */
export function clearUpdateAnswered(sessionID: string): void {
  store[UPDATE_ANSWERED_KEY]?.delete(sessionID);
}
