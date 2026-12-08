import { afterAll, beforeAll } from "bun:test";
import { IDBKeyRange, indexedDB } from "fake-indexeddb";

/** The two globals the pending-edit store reads (`../src/pending-edits.ts`). */
const NAMES = ["indexedDB", "IDBKeyRange"] as const;

/**
 * Gives the file's rows fake-indexeddb's in-memory IndexedDB, which keeps IndexedDB's transaction
 * ordering, as the browser's own: happy-dom and Bun have none. Call it once, at the test file's
 * module scope. It puts the two globals on in a `beforeAll` and the ones it found back in the
 * matching `afterAll`, so the package's later files read the globals they would have read. The
 * database is fake-indexeddb's one for the whole process, so each row names its own artifact.
 */
export function withFakeIndexedDB(): void {
  let found: (PropertyDescriptor | undefined)[] = [];
  beforeAll(() => {
    found = NAMES.map((name) => Object.getOwnPropertyDescriptor(globalThis, name));
    Object.defineProperty(globalThis, "indexedDB", {
      configurable: true,
      value: indexedDB,
      writable: true,
    });
    Object.defineProperty(globalThis, "IDBKeyRange", {
      configurable: true,
      value: IDBKeyRange,
      writable: true,
    });
  });
  afterAll(() => {
    NAMES.forEach((name, index) => {
      const descriptor = found[index];
      if (descriptor === undefined) {
        delete (globalThis as Record<string, unknown>)[name];
      } else {
        Object.defineProperty(globalThis, name, descriptor);
      }
    });
  });
}
