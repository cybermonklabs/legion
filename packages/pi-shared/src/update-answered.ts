const UPDATE_ANSWERED_KEY = Symbol.for("legion.pi-shared.update-answered-sessions");

interface GlobalUpdateAnsweredStore {
  [key: symbol]: Set<string> | undefined;
}

const store = globalThis as typeof globalThis & GlobalUpdateAnsweredStore;

export function markUpdateAnswered(sessionID: string): void {
  let sessions = store[UPDATE_ANSWERED_KEY];
  if (sessions === undefined) {
    sessions = new Set();
    store[UPDATE_ANSWERED_KEY] = sessions;
  }
  sessions.add(sessionID);
}

export function hasUpdateAnswered(sessionID: string): boolean {
  return store[UPDATE_ANSWERED_KEY]?.has(sessionID) ?? false;
}

export function clearUpdateAnswered(sessionID: string): void {
  store[UPDATE_ANSWERED_KEY]?.delete(sessionID);
}
