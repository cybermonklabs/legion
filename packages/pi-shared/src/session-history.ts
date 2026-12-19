// The one place a plugin here reaches Oh My Pi's `SessionHistoryNotLoadedError`: the fence a
// session read from its newest compaction on puts on every read that needs older entries. A
// reducer that can throw it takes `historyFence` as an argument, so its own module imports no host
// module and its tests run without one. The host package stays external to each plugin's bundle,
// and the class is read through the namespace, since a build before session reducers has none and
// a named import of a missing export would fail the whole extension's load.
import * as host from "@oh-my-pi/pi-coding-agent";
import type { HistoryFence, SessionContext } from "./pi-types";

/** The host's class of the fence, or undefined on a build before session reducers. */
function fenceClass(): (new (operation: string, pastBound?: boolean) => Error) | undefined {
  const fence: typeof host.SessionHistoryNotLoadedError | undefined =
    host.SessionHistoryNotLoadedError;
  return fence;
}

/**
 * The fence's error for a read past what a reducer's stored state retains, `operation` naming what
 * the read needed. `pastBound` is true for a read the bound left out by design, which the host
 * answers with a planned whole read, and false for a state or loaded entries that do not hold
 * what they should. Only a host with session reducers stores a state a reducer bounds, so a host
 * without the class never reaches here; one that did is told so rather than handed another error.
 */
export const historyFence: HistoryFence = (operation, pastBound = true) => {
  const Fence = fenceClass();
  if (Fence === undefined) {
    throw new Error(
      `${operation} needs the session's older entries, and this Oh My Pi build has no SessionHistoryNotLoadedError to say so`
    );
  }
  return new Fence(operation, pastBound);
};

/** Whether `error` is the fence's: Oh My Pi's `SessionHistoryNotLoadedError`. */
export function isHistoryNotLoaded(error: unknown): boolean {
  const Fence = fenceClass();
  return Fence !== undefined && error instanceof Fence;
}

/** The members of a session's manager a read that may need older entries takes. */
export type HistoryManager = Pick<
  SessionContext["sessionManager"],
  "isHistoryLoaded" | "loadHistory"
>;

/** Whether `error` is a fence this manager can lift by loading the session's older entries. */
function liftable(manager: HistoryManager, error: unknown): boolean {
  return (
    isHistoryNotLoaded(error) &&
    manager.loadHistory !== undefined &&
    manager.isHistoryLoaded !== undefined &&
    !manager.isHistoryLoaded()
  );
}

/**
 * `read()`: a read of the session's state (reducer reads, each through `readReducer` of
 * `./session-reducers`) that throws the fence, synchronously, before it does anything else, so
 * its caller acts on its answer only once it has one. Where it throws the fence, the session's
 * older entries are loaded (`reason` says why, for the host's log) and `read` runs again once. No
 * side effect runs twice and none runs on a shorter history's answer. The answer is handed back
 * at once when `read` needs no load, so a caller that awaits only a promise changes nothing in the
 * order of its steps then. A fence on a manager that holds every entry, or any other error, is
 * thrown on.
 */
export function readHistory<T>(
  manager: HistoryManager,
  read: () => T,
  reason: string
): T | Promise<T> {
  try {
    return read();
  } catch (error) {
    if (!liftable(manager, error)) throw error;
    return loadThenRead(manager, read, reason);
  }
}

async function loadThenRead<T>(manager: HistoryManager, read: () => T, reason: string): Promise<T> {
  await manager.loadHistory?.(reason);
  return read();
}
