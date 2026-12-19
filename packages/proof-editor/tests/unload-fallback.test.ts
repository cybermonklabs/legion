/**
 * The input a page keeps in `localStorage` as it goes, where its own write to IndexedDB, started
 * in `pagehide`, may never commit: each edit under a key of its own, which only the tab that went
 * writes, and which the next load of the page moves into the store of saved rows before a
 * document opens, removing only the keys it read and recorded. A browser with no IndexedDB keeps
 * each such edit in the page's memory instead, and its key until the server answers it.
 */
import { afterEach, expect, spyOn, test } from "bun:test";
import { IDBObjectStore } from "fake-indexeddb";
import { Window } from "happy-dom";
import * as Y from "yjs";

import {
  discardPendingEdits,
  openPendingEdits,
  readKeptRows,
  setPageHiding,
} from "../src/pending-edits";
import { startPendingSync } from "../src/pending-sync";
import {
  moveUnloadFallback,
  UNLOAD_FALLBACK_PREFIX,
  type UnloadRow,
  writeUnloadFallback,
} from "../src/unload-fallback";
import { withFakeIndexedDB } from "./fake-indexeddb";
import { holdWrite } from "./held-write";
import {
  artifactId,
  paragraphText,
  SERVER,
  serverWith,
  syncStatusFrame,
  typeInto,
  updateFrame,
} from "./pending-fixture";
import { storedRowsOf } from "./pending-raw";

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

/** `storage` as a second tab listed it before the first tab's move removed its keys: reads answer
 *  `listed`, and every write goes to `storage`, as both tabs' writes go to one `localStorage`. */
function asListedBefore(listed: Record<string, string>, storage: Storage): Storage {
  const keys = Object.keys(listed);
  return {
    clear: () => storage.clear(),
    getItem: (key) => listed[key] ?? null,
    key: (index) => keys[index] ?? null,
    get length() {
      return keys.length;
    },
    removeItem: (key) => storage.removeItem(key),
    setItem: (key, value) => storage.setItem(key, value),
  } as Storage;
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

  expect(await moveUnloadFallback(storage)).toEqual({ inMemory: 0, recorded: 2, unrecorded: [] });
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

  expect(await moveUnloadFallback(storage)).toEqual({ inMemory: 0, recorded: 2, unrecorded: [] });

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
  expect(refusedKeys.length, "the refused edit has a key to keep").toBe(1);
  expect(refusedKeys.every((key) => storage.getItem(key) !== null)).toBe(true);

  held.restore();
  expect(await moveUnloadFallback(storage)).toEqual({ inMemory: 0, recorded: 1, unrecorded: [] });
  expect(await recorded(refused)).toBe(true);
  expect(refusedKeys.map((key) => storage.getItem(key))).toEqual([null]);
});

// Another tab that loaded at the same time is moving the same kept input under the same client,
// and takes every key this store reaches for. The store's own tries are bounded (`record`), so the
// move meets the refusal itself: it opens the store afresh, which reads the client's last row
// again, and records the edit there. The edit is one of the person's, and no page may drop it.
test("a kept edit whose keys are taken through the store's own tries is recorded on a store opened afresh", async () => {
  const storage = profileStorage();
  const artifact = artifactId();
  const [kept] = rowsTyped(artifact, 17, " typed as the page went");
  if (kept === undefined) throw new Error("rows");
  const keys = changedBy(storage, () => writeUnloadFallback([kept], storage, "tab-a"));
  // Every write of the first store is answered as a key another tab holds: its first try and the
  // five after it. The store the move opens afresh writes.
  let taken = 0;
  const add = IDBObjectStore.prototype.add;
  const adding = spyOn(IDBObjectStore.prototype, "add").mockImplementation(function (
    this: IDBObjectStore,
    value: unknown,
    key?: IDBValidKey
  ) {
    if (taken < 6) {
      taken += 1;
      throw new DOMException("A row of that key is already stored.", "ConstraintError");
    }
    return add.call(this, value, key);
  });
  cleanups.push(() => adding.mockRestore());

  const outcome = await moveUnloadFallback(storage);

  expect(taken, "the store's own tries were all refused").toBe(6);
  expect(outcome).toEqual({ inMemory: 0, recorded: 1, unrecorded: [] });
  expect(await recorded(kept)).toBe(true);
  expect(keys.map((key) => storage.getItem(key))).toEqual([null]);
});

// Two tabs of one profile load at the same time and both move the same kept input. The second
// listed the keys before the first removed them, and opens its store after the first tab's rows
// are written, so no key of its own is taken and nothing refuses its writes. Every edit the going
// page kept is one edit: the store must hold it once, whichever tab records it.
test("a kept edit two tabs both move is stored once", async () => {
  const storage = profileStorage();
  const artifact = artifactId();
  const kept = rowsTyped(artifact, 19, " one", " two", " three");
  const [sample] = kept;
  if (sample === undefined) throw new Error("rows");
  writeUnloadFallback(kept, storage, "tab-a");
  const asTheSecondTabListedThem = asListedBefore(snapshot(storage), storage);

  const first = await moveUnloadFallback(storage);
  const second = await moveUnloadFallback(asTheSecondTabListedThem);

  expect(first.recorded, "the first tab moved all three").toBe(3);
  const stored = await readKeptRows(artifact, sample.login);
  expect(
    stored.map((row) => Buffer.from(row.update).toString("base64")),
    "each edit is stored once"
  ).toEqual(kept.map((row) => Buffer.from(row.update).toString("base64")));
  expect(second.unrecorded, "the second tab holds nothing back").toEqual([]);
  expect(Object.keys(snapshot(storage)), "no key is left behind").toEqual([]);
});

/** Gives this process the Web Locks API, as a browser gives it to every tab of one profile: each
 *  name's holders run one after another. */
function withWebLocks(): void {
  const chains = new Map<string, Promise<unknown>>();
  const locks = {
    request: (name: string, run: () => Promise<unknown>) => {
      const before = chains.get(name) ?? Promise.resolve();
      const done = before.then(run, run);
      chains.set(
        name,
        done.then(
          () => {},
          () => {}
        )
      );
      return done;
    },
  };
  Object.defineProperty(globalThis.navigator, "locks", { configurable: true, value: locks });
  cleanups.push(() => Reflect.deleteProperty(globalThis.navigator, "locks"));
}

// The Web Locks API, where the browser has it: one tab of a browser moves kept input at a time,
// so two tabs that load together never record one edit twice, in any order of their lists, opens
// and writes. The second tab's move waits, and lists nothing once the first has removed the keys.
test("one tab moves kept input at a time where the browser has Web Locks", async () => {
  const storage = profileStorage();
  const artifact = artifactId();
  const kept = rowsTyped(artifact, 23, " one", " two");
  const [sample] = kept;
  if (sample === undefined) throw new Error("rows");
  writeUnloadFallback(kept, storage, "tab-a");
  withWebLocks();

  const [first, second] = await Promise.all([
    moveUnloadFallback(storage),
    moveUnloadFallback(storage),
  ]);

  expect([first.recorded, second.recorded], "one move did it all, the other found nothing").toEqual(
    [2, 0]
  );
  const stored = await readKeptRows(artifact, sample.login);
  expect(stored.map((row) => Buffer.from(row.update).toString("base64"))).toEqual(
    kept.map((row) => Buffer.from(row.update).toString("base64"))
  );
  expect(Object.keys(snapshot(storage))).toEqual([]);
});

// A page environment whose `navigator.locks` is null rather than absent - happy-dom's is - moves
// as a browser without Web Locks does, and the byte check keeps a second copy out.
test("a page whose navigator answers no Web Locks still moves the kept input", async () => {
  const storage = profileStorage();
  const artifact = artifactId();
  const kept = rowsTyped(artifact, 29, " one");
  const [sample] = kept;
  if (sample === undefined) throw new Error("rows");
  writeUnloadFallback(kept, storage, "tab-a");
  Object.defineProperty(globalThis.navigator, "locks", { configurable: true, value: null });
  cleanups.push(() => Reflect.deleteProperty(globalThis.navigator, "locks"));

  expect(await moveUnloadFallback(storage)).toEqual({ inMemory: 0, recorded: 1, unrecorded: [] });
  expect(await recorded(sample)).toBe(true);
});

// A run whose store fails to open - a browser that refuses the read of its client's last row -
// keeps its keys for the next load and is answered as unrecorded, for the page to show as not
// saved, and the move goes on: every other run is moved and its keys go.
test("a run whose store fails to open keeps its keys, and every other run is still moved", async () => {
  const storage = profileStorage();
  const [refused] = rowsTyped(artifactId(), 41, " refused");
  const [moved] = rowsTyped(artifactId(), 42, " moved");
  if (refused === undefined || moved === undefined) throw new Error("rows");
  const refusedKeys = changedBy(storage, () => writeUnloadFallback([refused], storage, "tab-a"));
  const movedKeys = changedBy(storage, () => writeUnloadFallback([moved], storage, "tab-a"));
  const openKeyCursor = IDBObjectStore.prototype.openKeyCursor;
  const opening = spyOn(IDBObjectStore.prototype, "openKeyCursor").mockImplementation(function (
    this: IDBObjectStore,
    query?: IDBValidKey | IDBKeyRange | null,
    direction?: IDBCursorDirection
  ) {
    const lower = query instanceof IDBKeyRange ? query.lower : undefined;
    if (Array.isArray(lower) && lower[1] === refused.clientId) {
      throw new DOMException("The browser refused the read.", "UnknownError");
    }
    return openKeyCursor.call(this, query, direction);
  });
  cleanups.push(() => opening.mockRestore());
  const logged = spyOn(console, "error").mockImplementation(() => {});
  cleanups.push(() => logged.mockRestore());

  const { recorded: count, unrecorded } = await moveUnloadFallback(storage);

  expect(count).toBe(1);
  expect(unrecorded.map((row) => [...row.update])).toEqual([[...refused.update]]);
  expect(await recorded(moved)).toBe(true);
  expect(movedKeys.map((key) => storage.getItem(key))).toEqual([null]);
  expect(refusedKeys.length, "the run that failed to open has a key to keep").toBe(1);
  expect(refusedKeys.every((key) => storage.getItem(key) !== null)).toBe(true);
});

/** Has the rest of the row run as a browser with no IndexedDB. */
function withoutIndexedDB(): void {
  const real = Object.getOwnPropertyDescriptor(globalThis, "indexedDB");
  Object.defineProperty(globalThis, "indexedDB", { configurable: true, value: undefined });
  cleanups.push(() => {
    if (real !== undefined) Object.defineProperty(globalThis, "indexedDB", real);
  });
}

/** A page of `artifact`, signed in as alice at the rows' count of deletes, whose browser has no
 *  IndexedDB, over a document that holds what `server` holds: admitted writable, its socket
 *  opened, and each update its admission sends in `sent`. */
async function pageWithNoStore(artifact: string, server: Y.Doc) {
  const doc = new Y.Doc();
  Y.applyUpdate(doc, Y.encodeStateAsUpdate(server), SERVER);
  const sent: Uint8Array[] = [];
  const sync = startPendingSync({
    artifactId: artifact,
    deleteCount: 2,
    doc,
    onChange: () => {},
    remoteOrigin: SERVER,
    send: (update) => sent.push(update),
    store: Promise.resolve(undefined),
    writer: { document: WRITER, login: "alice" },
  });
  cleanups.push(() => sync.destroy());
  sync.socketOpened();
  sync.authenticated(false);
  await sync.synced();
  return { sent, sync };
}

// A browser with no IndexedDB keeps each kept edit in the page's memory, as it keeps the edits it
// types, and answers none as unrecorded, so none shows as not saved or holds a Reload. Its key
// stays: the document's admission sends the edit again, and the key goes only once the server
// answers 1 to a frame that carried it - not at the send, and not at an answer 0.
test("with no IndexedDB a kept edit is sent again from memory, and its key goes only at the answer 1 to a frame that carried it", async () => {
  const storage = profileStorage();
  const artifact = artifactId();
  const [row] = rowsTyped(artifact, 17, " kept");
  if (row === undefined) throw new Error("rows");
  const keys = changedBy(storage, () => writeUnloadFallback([row], storage, "tab-a"));
  withoutIndexedDB();
  const keyStays = () => keys.length === 1 && keys.every((key) => storage.getItem(key) !== null);

  expect(await moveUnloadFallback(storage)).toEqual({ inMemory: 1, recorded: 0, unrecorded: [] });
  expect(keyStays(), "the move keeps the key").toBe(true);

  const { sent, sync } = await pageWithNoStore(artifact, serverWith("Seed", 100));
  expect(
    sent.map((update) => [...update]),
    "the admission sends the kept edit"
  ).toEqual([[...row.update]]);
  expect(keyStays(), "a send keeps the key").toBe(true);
  sync.frameWritten(updateFrame(row.update));
  await sync.frameReceived(syncStatusFrame(false));
  expect(keyStays(), "an answer 0 keeps the key").toBe(true);

  sync.frameWritten(updateFrame(row.update));
  await sync.frameReceived(syncStatusFrame(true));
  expect(keys.map((key) => storage.getItem(key))).toEqual([null]);
  expect(await readKeptRows(artifact, "alice")).toEqual([]);
});

// With no IndexedDB, a kept edit the document's admission cannot apply - typed over a history the
// document no longer holds - parks in memory and is never sent. It is listed with the page's kept
// rows, whose panel offers its text to copy and Discard, and its key stays until that Discard.
test("with no IndexedDB a kept edit the admission cannot apply parks, keeps its key, and goes with it at Discard", async () => {
  const storage = profileStorage();
  const artifact = artifactId();
  const [row] = rowsTyped(artifact, 19, " typed over a lost history");
  if (row === undefined) throw new Error("rows");
  const keys = changedBy(storage, () => writeUnloadFallback([row], storage, "tab-a"));
  withoutIndexedDB();

  expect(await moveUnloadFallback(storage)).toEqual({ inMemory: 1, recorded: 0, unrecorded: [] });
  const { sent } = await pageWithNoStore(artifact, serverWith("Rebuilt", 200));

  expect(sent, "the admission sends nothing of it").toEqual([]);
  const kept = await readKeptRows(artifact, "alice");
  expect(kept.map(({ parked, update }) => [parked, [...update]])).toEqual([
    [true, [...row.update]],
  ]);
  expect(
    keys.every((key) => storage.getItem(key) !== null),
    "a parked edit keeps its key"
  ).toBe(true);

  await discardPendingEdits(kept.map(({ key }) => key));
  expect(keys.map((key) => storage.getItem(key))).toEqual([null]);
  expect(await readKeptRows(artifact, "alice")).toEqual([]);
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
  expect(moved).toEqual({ inMemory: 0, recorded: 1, unrecorded: [] });
  expect(await recorded(first)).toBe(true);
  expect(await recorded(second)).toBe(false);

  expect(await moveUnloadFallback(storage)).toEqual({ inMemory: 0, recorded: 1, unrecorded: [] });
  expect(await recorded(second)).toBe(true);
  expect(Object.keys(snapshot(storage))).toEqual([]);
});

// Two tabs load at once, as a browser restoring its session opens them, and each moves the same
// kept edits under the going tab's client: one tab's record meets the key the other's took. No
// edit is lost, and neither tab answers as unrecorded - so shows as not saved, and holds a Reload
// for - an edit the other stored. Every key goes, each once the edit it holds is stored.
test("two tabs moving the same kept edits at once answer none unrecorded, and lose none", async () => {
  const storage = profileStorage();
  const artifact = artifactId();
  const rows = rowsTyped(artifact, 29, " one", " two", " three");
  writeUnloadFallback(rows, storage, "tab-a");

  const [first, second] = await Promise.all([
    moveUnloadFallback(storage),
    moveUnloadFallback(storage),
  ]);

  expect({ first: first.unrecorded, second: second.unrecorded }).toEqual({ first: [], second: [] });
  expect(await Promise.all(rows.map(recorded))).toEqual([true, true, true]);
  // One row of each edit, not two: a record that meets a key the other tab took answers that
  // row's number where it holds the same bytes, rather than writing the edit again above it
  // (`openPendingEdits`, `heldSeq`).
  expect(await storedRowsOf(artifact)).toHaveLength(3);
  expect(Object.keys(snapshot(storage))).toEqual([]);
});

// A page the back-forward cache brings back (`pageshow`) keeps the keys its `pagehide` wrote: the
// page lives on, and nothing removes them. Its next `pagehide` keeps an edit no store has
// confirmed yet a second time, under a key of its own. The next load records both copies, each a
// saved row, and removes both keys; the document's admission applies the edit once and sends each
// copy, and each row goes only at the answer 1 to a frame that carried it.
test("an edit kept twice across a back-forward cache return is applied once, and each copy goes at its own answer", async () => {
  const storage = profileStorage();
  const artifact = artifactId();
  const [row] = rowsTyped(artifact, 31, " kept twice");
  if (row === undefined) throw new Error("rows");
  cleanups.push(() => setPageHiding(false));

  setPageHiding(true);
  const firstKeys = changedBy(storage, () => writeUnloadFallback([row], storage, "tab-a"));
  setPageHiding(false);
  expect(
    firstKeys.every((key) => storage.getItem(key) !== null),
    "the page shown again keeps the key"
  ).toBe(true);
  setPageHiding(true);
  const laterKeys = changedBy(storage, () => writeUnloadFallback([row], storage, "tab-a"));
  expect([...firstKeys, ...laterKeys].every((key) => storage.getItem(key) !== null)).toBe(true);
  expect(laterKeys).toHaveLength(1);
  setPageHiding(false);

  expect(await moveUnloadFallback(storage)).toEqual({ inMemory: 0, recorded: 2, unrecorded: [] });
  expect(Object.keys(snapshot(storage))).toEqual([]);
  expect(await readKeptRows(artifact, "alice")).toHaveLength(2);

  const doc = new Y.Doc();
  Y.applyUpdate(doc, Y.encodeStateAsUpdate(serverWith("Seed", 100)), SERVER);
  const sent: Uint8Array[] = [];
  const sync = startPendingSync({
    artifactId: artifact,
    deleteCount: 2,
    doc,
    onChange: () => {},
    remoteOrigin: SERVER,
    send: (update) => sent.push(update),
    store: openPendingEdits(artifact, doc.clientID, 2, { document: WRITER, login: "alice" }),
    writer: { document: WRITER, login: "alice" },
  });
  cleanups.push(() => sync.destroy());
  sync.socketOpened();
  sync.authenticated(false);
  await sync.synced();

  expect(paragraphText(doc).toString(), "the edit applies once").toBe("Seed kept twice");
  expect(sent.map((update) => [...update])).toEqual([[...row.update], [...row.update]]);
  sync.frameWritten(updateFrame(row.update));
  await sync.frameReceived(syncStatusFrame(true));
  expect(await readKeptRows(artifact, "alice"), "one answer drops one copy").toHaveLength(1);
  sync.frameWritten(updateFrame(row.update));
  await sync.frameReceived(syncStatusFrame(true));
  expect(await readKeptRows(artifact, "alice")).toEqual([]);
});
