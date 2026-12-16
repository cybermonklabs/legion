/**
 * A write to the browser's store of unsent edits that a test holds in flight and then refuses, as
 * a browser over its quota does: the row's transaction stays open until `refuse`, which aborts it,
 * and IndexedDB rolls the row back. It acts below `../src/pending-edits.ts`, on fake-indexeddb's
 * object store (`./fake-indexeddb.ts`), so the store under test meets a real refusal of its own
 * transaction.
 */
import { spyOn } from "bun:test";
import { IDBObjectStore } from "fake-indexeddb";

export interface HeldWrite {
  /** Settles once the held write's transaction runs: fake-indexeddb runs one object store's
   *  read-write transactions in the order they were made, so each write asked before it has then
   *  committed, and the tasks that followed its commit have run. */
  readonly running: Promise<void>;
  /** Aborts the held write's transaction at its next turn. */
  refuse(): void;
  /** Puts the object store's `add` back, and refuses a write still held, so a row that failed
   *  before its `refuse` leaves no transaction open for the next. */
  restore(): void;
}

/** Holds the write of the first row `matches` takes, from the moment the store adds it. */
export function holdWrite(matches: (row: { update?: Uint8Array }) => boolean): HeldWrite {
  const running = Promise.withResolvers<void>();
  let refused = false;
  let held = false;
  const add = IDBObjectStore.prototype.add;
  const spy = spyOn(IDBObjectStore.prototype, "add").mockImplementation(function (
    this: IDBObjectStore,
    value: unknown,
    key?: IDBValidKey
  ) {
    const request = add.call(this, value, key);
    if (held || !matches(value as { update?: Uint8Array })) return request;
    held = true;
    // A transaction commits once nothing asked of it is left: each count asked as the last is
    // answered keeps it open.
    const keepOpen = () => {
      running.resolve();
      if (refused) {
        this.transaction.abort();
        return;
      }
      this.count().addEventListener("success", keepOpen);
    };
    request.addEventListener("success", keepOpen);
    return request;
  });
  return {
    refuse() {
      refused = true;
    },
    restore() {
      refused = true;
      spy.mockRestore();
    },
    running: running.promise,
  };
}
