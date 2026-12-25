import { type StaleAskLedger, staleAskLedgerOf } from "@legion/envoy-client/stale-asks";
import { customData } from "@legion/pi-shared/custom-entry";
import type { SessionReducer } from "@legion/pi-shared/pi-types";

export const STALE_ASKS_PROMPTED_ENTRY = "envoy-stale-asks-prompted";

/** The ledger `data` records for `sessionID`, if it is one: what the turn-end read takes. */
export function sessionLedgerOf(data: unknown, sessionID: string): StaleAskLedger | undefined {
  if (
    typeof data !== "object" ||
    data === null ||
    !("session_id" in data) ||
    data.session_id !== sessionID
  ) {
    return undefined;
  }
  return staleAskLedgerOf(data);
}

interface StaleAskLedgers {
  ledgers: Record<string, Record<string, string>>;
}

function isPlainObject(value: unknown): value is object {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/**
 * The `prompted` map of each session's newest valid stale-ask ledger (`sessionLedgerOf`) in the
 * file, on every branch and at any age: the one the turn-end check takes for its session. A ledger
 * replaces its session's map, and names only asks the session had open when it was written, so
 * the state is never larger than the newest valid ledger of each session id the file's ledgers
 * name (the session's own and those of the sessions it was forked from), and no bound drops any
 * of it.
 */
export const STALE_ASK_LEDGERS: SessionReducer<
  StaleAskLedgers,
  Readonly<Record<string, string>> | undefined,
  string
> = {
  id: "pi-envoy.stale-asks",
  version: 1,
  scope: "file",
  retains: "the asks and stamps of each session's newest valid stale-ask ledger, on every branch",
  init: () => ({ ledgers: {} }),
  step(state, entry) {
    const data = customData(entry, STALE_ASKS_PROMPTED_ENTRY);
    if (!isPlainObject(data) || !("session_id" in data) || typeof data.session_id !== "string") {
      return;
    }
    const ledger = sessionLedgerOf(data, data.session_id);
    if (ledger === undefined) return;
    Object.defineProperty(state.ledgers, data.session_id, {
      value: ledger.prompted,
      enumerable: true,
      writable: true,
      configurable: true,
    });
  },
  read: (state, _now, sessionID) =>
    Object.hasOwn(state.ledgers, sessionID) ? state.ledgers[sessionID] : undefined,
  validate: (state): state is StaleAskLedgers =>
    isPlainObject(state) &&
    "ledgers" in state &&
    isPlainObject(state.ledgers) &&
    Object.values(state.ledgers).every(
      (prompted: unknown) =>
        isPlainObject(prompted) &&
        Object.values(prompted).every((stamp: unknown) => typeof stamp === "string")
    ),
};
