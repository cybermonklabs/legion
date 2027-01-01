import { spyOn } from "bun:test";
import { IDBDatabase } from "fake-indexeddb";

export function failEveryTransaction({ after = 0 } = {}): { mockRestore(): void } {
  const transaction = IDBDatabase.prototype.transaction;
  let asked = 0;
  return spyOn(IDBDatabase.prototype, "transaction").mockImplementation(function (
    this: IDBDatabase,
    ...args: Parameters<IDBDatabase["transaction"]>
  ) {
    if ((args[1] as string | undefined) === "versionchange") {
      return transaction.apply(this, args);
    }
    asked += 1;
    if (asked <= after) {
      return transaction.apply(this, args);
    }
    throw new DOMException("The backing store failed.", "UnknownError");
  });
}
