import { spyOn } from "bun:test";
import { settled } from "@legion/test-fixtures/wait";
import { IDBObjectStore } from "fake-indexeddb";

export interface HeldWrite {
  reached(row: string): Promise<void>;
  refuse(): void;
  restore(): void;
}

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
    reached: (row) => settled(`${row}'s write reaching its hold`, running.promise),
    refuse() {
      refused = true;
    },
    restore() {
      refused = true;
      spy.mockRestore();
    },
  };
}
