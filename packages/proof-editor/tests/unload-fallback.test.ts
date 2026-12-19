/**
 * The input a page keeps in `localStorage` as it goes, where its own write to IndexedDB, started
 * in `pagehide`, may never commit: each edit under a key of its own, which only the tab that went
 * writes, and which the next load of the page moves into the store of saved rows before a
 * document opens, removing only the keys it read and recorded.
 */
import { afterEach, expect, spyOn, test } from "bun:test";
import { Window } from "happy-dom";
import * as Y from "yjs";

import { readKeptRows } from "../src/pending-edits";
import {
  moveUnloadFallback,
  UNLOAD_FALLBACK_PREFIX,
  type UnloadRow,
  writeUnloadFallback,
} from "../src/unload-fallback";
import { withFakeIndexedDB } from "./fake-indexeddb";
import { holdWrite } from "./held-write";
import { artifactId, serverWith, typeInto } from "./pending-fixture";

withFakeIndexedDB();

const cleanups: (() => void)[] = [];
afterEach(async () => {
  for (const cleanup of cleanups.splice(0)) cleanup();
});

/** The `localStorage` every tab of one browser profile shares, as happy-dom keeps it. */
function profileStorage(): Storage {
  const window = new Window();
  cleanups.push(() => void window.happyDOM.close());
  return window.localStorage as unknown as Storage;
}

const WRITER = { issue: "CORE-1", name: "spec.md", slug: "spec" };

/** The rows a tab of Yjs client `clientId` keeps for `artifact` as it goes: one edit each of
 *  `texts`, typed in turn over a document holding "Seed". */
function rowsTyped(artifact: string, clientId: number, ...texts: string[]): UnloadRow[] {
  const browser = new Y.Doc();
  browser.clientID = clientId;
  Y.applyUpdate(browser, Y.encodeStateAsUpdate(serverWith("Seed", 100)));
  const rows: UnloadRow[] = [];
  browser.on("update", (update: Uint8Array) => {
    rows.push({
      artifactId: artifact,
      at: 1_800_000_000_000 + rows.length,
      clientId,
      deletes: 2,
      document: WRITER,
      login: "alice",
      update,
    });
  });
  for (const text of texts) typeInto(browser, text);
  return rows;
}

/** The keys whose value `write` changed in `storage`: what it wrote, and what it rewrote. */
function changedBy(storage: Storage, write: () => void): string[] {
  const before = new Map(Object.entries(snapshot(storage)));
  write();
  return Object.entries(snapshot(storage))
    .filter(([key, value]) => before.get(key) !== value)
    .map(([key]) => key);
}

function snapshot(storage: Storage): Record<string, string> {
  const items: Record<string, string> = {};
  for (let index = 0; index < storage.length; index += 1) {
    const key = storage.key(index);
    if (key !== null) items[key] = storage.getItem(key) ?? "";
  }
  return items;
}

/** Whether the store holds `row` as a saved row of its document, for its login. */
async function recorded(row: UnloadRow): Promise<boolean> {
  const rows = await readKeptRows(row.artifactId, row.login);
  return rows.some((kept) => Buffer.from(kept.update).equals(Buffer.from(row.update)));
}

// Each edit is a key of its own, under the tab's id, written at once: two edits of one document
// in the same millisecond take two keys, and a later write rewrites no key an earlier one wrote.
test("each kept edit is a key of its own under the tab's id, and no write rewrites an earlier key", () => {
  const storage = profileStorage();
  const artifact = artifactId();
  const [first, second, third] = rowsTyped(artifact, 7, " one", " two", " three");
  if (first === undefined || second === undefined || third === undefined) throw new Error("rows");
  const now = spyOn(Date, "now").mockReturnValue(1_800_000_000_000);
  cleanups.push(() => now.mockRestore());

  const firstKeys = changedBy(storage, () =>
    writeUnloadFallback([first, second], storage, "tab-a")
  );
  const before = snapshot(storage);
  const laterKeys = changedBy(storage, () => writeUnloadFallback([third], storage, "tab-a"));

  expect(firstKeys).toHaveLength(2);
  expect(laterKeys).toHaveLength(1);
  for (const key of [...firstKeys, ...laterKeys]) {
    expect(key.startsWith(`${UNLOAD_FALLBACK_PREFIX}tab-a:${artifact}:`)).toBe(true);
  }
  for (const key of firstKeys) expect(storage.getItem(key)).toBe(before[key] ?? null);
});

/** `storage` as a browser at its quota answers it: the writes `refuses` names by their place in
 *  turn, from 1, throw `QuotaExceededError`, and every other read and write goes to `storage`. */
function storageRefusing(storage: Storage, refuses: (write: number) => boolean): Storage {
  let writes = 0;
  return {
    clear: () => storage.clear(),
    getItem: (key) => storage.getItem(key),
    key: (index) => storage.key(index),
    get length() {
      return storage.length;
    },
    removeItem: (key) => storage.removeItem(key),
    setItem(key, value) {
      writes += 1;
      if (refuses(writes)) {
        throw new DOMException("The quota has been exceeded.", "QuotaExceededError");
      }
      storage.setItem(key, value);
    },
  };
}

// A storage that refuses one edit's write - a full quota, say - keeps nothing more of that edit's
// run, since each later row of it builds on the one refused, and still keeps every row of every
// other run: another document's, written after the refusal, among them. The write never throws,
// and the next load moves what it kept.
test("a write the storage refuses keeps no later row of its run and every row of the others", async () => {
  const storage = profileStorage();
  const artifact = artifactId();
  const [first, refused, after] = rowsTyped(artifact, 31, " first", " refused", " after");
  const [elsewhere] = rowsTyped(artifactId(), 32, " elsewhere");
  if (first === undefined || refused === undefined || after === undefined) throw new Error("rows");
  if (elsewhere === undefined) throw new Error("rows");
  const logged = spyOn(console, "error").mockImplementation(() => {});
  cleanups.push(() => logged.mockRestore());

  const full = storageRefusing(storage, (write) => write === 2);
  expect(() =>
    writeUnloadFallback([first, refused, after, elsewhere], full, "tab-a")
  ).not.toThrow();

  expect(await moveUnloadFallback(storage)).toEqual({ recorded: 2, unrecorded: [] });
  expect({
    after: await recorded(after),
    elsewhere: await recorded(elsewhere),
    first: await recorded(first),
    refused: await recorded(refused),
  }).toEqual({ after: false, elsewhere: true, first: true, refused: false });
});

// The next load moves every kept edit into the store as a saved row of its document, with what
// the going page would have stored - its client, count of deletes, login, document and time - in
// the order the page made them, and removes those keys alone: a key of anything else stays.
test("moveUnloadFallback records each kept edit as a saved row, in order, and removes only its keys", async () => {
  const storage = profileStorage();
  const artifact = artifactId();
  const rows = rowsTyped(artifact, 11, " first", " second");
  storage.setItem("dispatch.chunk-reloads", "[]");
  writeUnloadFallback(rows, storage, "tab-a");

  expect(await moveUnloadFallback(storage)).toEqual({ recorded: 2, unrecorded: [] });

  const kept = await readKeptRows(artifact, "alice");
  expect(
    kept.map(({ at, clientId, deletes, document, login, update }) => ({
      at,
      clientId,
      deletes,
      document,
      login,
      update: [...update],
    }))
  ).toEqual(
    rows.map(({ at, clientId, deletes, document, login, update }) => ({
      at,
      clientId,
      deletes,
      document,
      login,
      update: [...update],
    }))
  );
  expect(Object.keys(snapshot(storage))).toEqual(["dispatch.chunk-reloads"]);
});

// A kept edit whose record the store refuses - the browser's quota, say - stays in
// `localStorage` for the next load, and the move answers it as unrecorded, for the page to show as
// not saved; the one beside it the store took goes.
test("a kept edit whose record the store refuses keeps its key for the next load", async () => {
  const storage = profileStorage();
  const artifact = artifactId();
  const [taken, refused] = rowsTyped(artifact, 13, " taken", " refused");
  if (taken === undefined || refused === undefined) throw new Error("rows");
  const takenKeys = changedBy(storage, () => writeUnloadFallback([taken], storage, "tab-a"));
  const refusedKeys = changedBy(storage, () => writeUnloadFallback([refused], storage, "tab-a"));
  const held = holdWrite(
    (row) => row.update !== undefined && Buffer.from(row.update).equals(Buffer.from(refused.update))
  );
  cleanups.push(() => held.restore());
  const logged = spyOn(console, "error").mockImplementation(() => {});
  cleanups.push(() => logged.mockRestore());

  const moving = moveUnloadFallback(storage);
  await held.running;
  held.refuse();

  const { recorded: moved, unrecorded } = await moving;
  expect(moved).toBe(1);
  expect(unrecorded.map((row) => [...row.update])).toEqual([[...refused.update]]);
  expect(await recorded(taken)).toBe(true);
  expect(await recorded(refused)).toBe(false);
  expect(takenKeys.map((key) => storage.getItem(key))).toEqual([null]);
  expect(refusedKeys.every((key) => storage.getItem(key) !== null)).toBe(true);

  held.restore();
  expect(await moveUnloadFallback(storage)).toEqual({ recorded: 1, unrecorded: [] });
  expect(await recorded(refused)).toBe(true);
  expect(refusedKeys.map((key) => storage.getItem(key))).toEqual([null]);
});

// A browser with no IndexedDB records nothing, and every kept edit stays, answered as unrecorded.
test("with no IndexedDB every kept edit stays", async () => {
  const storage = profileStorage();
  const [row] = rowsTyped(artifactId(), 17, " kept");
  if (row === undefined) throw new Error("rows");
  const keys = changedBy(storage, () => writeUnloadFallback([row], storage, "tab-a"));
  const real = Object.getOwnPropertyDescriptor(globalThis, "indexedDB");
  Object.defineProperty(globalThis, "indexedDB", { configurable: true, value: undefined });
  cleanups.push(() => {
    if (real !== undefined) Object.defineProperty(globalThis, "indexedDB", real);
  });

  const { recorded: moved, unrecorded } = await moveUnloadFallback(storage);
  expect(moved).toBe(0);
  expect(unrecorded.map((kept) => [...kept.update])).toEqual([[...row.update]]);
  expect(keys.every((key) => storage.getItem(key) !== null)).toBe(true);
});

// Two tabs go while a third loads: the first tab's edit is kept before the third lists the keys,
// and the second tab's lands after that list and before the third removes what it recorded. No
// edit is lost: each is a saved row or still a key, and the second's is moved by the next load.
test("two tabs going while a third moves the kept edits lose none of them", async () => {
  const storage = profileStorage();
  const artifact = artifactId();
  const [first] = rowsTyped(artifact, 21, " from the first tab");
  const [second] = rowsTyped(artifact, 22, " from the second tab");
  if (first === undefined || second === undefined) throw new Error("rows");

  const firstKeys = changedBy(storage, () => writeUnloadFallback([first], storage, "tab-a"));
  const moving = moveUnloadFallback(storage);
  const secondKeys = changedBy(storage, () => writeUnloadFallback([second], storage, "tab-b"));
  const moved = await moving;

  const kept = async (row: UnloadRow, keys: readonly string[]) =>
    (await recorded(row)) ||
    (keys.length > 0 && keys.every((key) => storage.getItem(key) !== null));
  expect(
    { first: await kept(first, firstKeys), second: await kept(second, secondKeys) },
    "every entry is recorded or still in localStorage"
  ).toEqual({ first: true, second: true });
  expect(moved).toEqual({ recorded: 1, unrecorded: [] });
  expect(await recorded(first)).toBe(true);
  expect(await recorded(second)).toBe(false);

  expect(await moveUnloadFallback(storage)).toEqual({ recorded: 1, unrecorded: [] });
  expect(await recorded(second)).toBe(true);
  expect(Object.keys(snapshot(storage))).toEqual([]);
});
