import { afterAll, beforeAll } from "bun:test";
import { IDBKeyRange, indexedDB } from "fake-indexeddb";

const NAMES = ["indexedDB", "IDBKeyRange"] as const;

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
