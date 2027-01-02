import { afterEach, expect, spyOn, test } from "bun:test";
import { IDBObjectStore } from "fake-indexeddb";
import { Window } from "happy-dom";
import * as Y from "yjs";

import { bindSharedUndoHistory, createUndoHistoryConnection } from "../src/durable-undo-history";
import { BLOCK_ID_ATTR } from "../src/editor/schema/block-ids";
import { moveOutlineRange } from "../src/outliner-structure";
import {
  discardPendingEdits,
  openPendingEdits,
  readKeptRows,
  setPageHiding,
} from "../src/pending-edits";
import { keepInMemory } from "../src/pending-memory";
import {
  bindPendingUndoHistory,
  putUndoHistory,
  readPendingUndoHistory,
  UNDO_HISTORY,
  withProtectedDatabase,
  writeProtected,
} from "../src/pending-move-store";
import { newFormKey, PROTECTED_FORM } from "../src/pending-rows";
import { startPendingSync } from "../src/pending-sync";
import { createProofDoc } from "../src/proof-doc";
import { dispatchAsOwnUndoStep, separateUndoStep } from "../src/shared-undo";
import {
  moveUnloadFallback,
  PROTECTED_UNLOAD_PREFIX,
  UNLOAD_FALLBACK_PREFIX,
  type UnloadRow,
  writeUnloadFallback,
} from "../src/unload-fallback";
import { failEveryTransaction } from "./failing-store";
import { withFakeIndexedDB } from "./fake-indexeddb";
import { holdWrite } from "./held-write";
import { typeText, withMarksEditor } from "./marks-editor";
import { endOfText, placeCaret } from "./paste";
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

function profileStorage(): Storage {
  const window = new Window();
  cleanups.push(() => void window.happyDOM.close());
  return window.localStorage as unknown as Storage;
}

const WRITER = { issue: "CORE-1", name: "spec.md", slug: "spec" };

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

async function recorded(row: UnloadRow): Promise<boolean> {
  const rows = await readKeptRows(row.artifactId, row.login);
  return rows.some((kept) => Buffer.from(kept.update).equals(Buffer.from(row.update)));
}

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

function storageWithQuota(storage: Storage, chars: number): Storage {
  return {
    clear: () => storage.clear(),
    getItem: (key) => storage.getItem(key),
    key: (index) => storage.key(index),
    get length() {
      return storage.length;
    },
    removeItem: (key) => storage.removeItem(key),
    setItem(key, value) {
      const before = snapshot(storage);
      before[key] = value;
      const used = Object.entries(before).reduce(
        (sum, [name, text]) => sum + name.length + text.length,
        0
      );
      if (used > chars)
        throw new DOMException("The quota has been exceeded.", "QuotaExceededError");
      storage.setItem(key, value);
    },
  };
}

const filler = "x".repeat(3_072);
const firstBlock = "981598ba-f434-40f6-a346-209b75058a5e";
const secondBlock = "1dbd40ab-4ca3-4a25-8786-d76f62ba9e32";

async function pendingMoveAndTyping() {
  const artifact = artifactId();
  const scope = { artifactId: artifact, tabId: "reloaded-tab", login: "alice", generation: "1:2" };
  const connection = createUndoHistoryConnection({ scope });
  const server = serverWith("Seed", 100);
  const root = server.getXmlFragment("prosemirror");
  const first = root.get(0);
  if (!(first instanceof Y.XmlElement)) throw new Error("Expected a fixture paragraph");
  first.setAttribute(BLOCK_ID_ATTR, firstBlock);
  const paragraph = new Y.XmlElement("paragraph");
  const text = new Y.XmlText();
  text.insert(0, `${filler}!`);
  paragraph.setAttribute(BLOCK_ID_ATTR, secondBlock);
  paragraph.insert(0, [text]);
  root.push([paragraph]);
  const seed = Y.encodeStateAsUpdate(server);
  server.destroy();

  const author = createProofDoc();
  Y.applyUpdate(author, seed, SERVER);
  const unbindHistory = bindSharedUndoHistory(author, connection.port);
  const unbindPending = bindPendingUndoHistory(author, connection.pending);
  const writer = { document: WRITER, login: "alice" };
  const sync = startPendingSync({
    artifactId: artifact,
    deleteCount: 2,
    doc: author,
    onChange: () => {},
    remoteOrigin: SERVER,
    send: () => {},
    store: Promise.resolve(undefined),
    writer,
  });
  const metadata = {
    artifactId: artifact,
    clientId: author.clientID,
    deletes: 2,
    ...writer,
  };
  const rows: UnloadRow[] = [];
  try {
    await withMarksEditor(
      author,
      async ({ view }) => {
        await sync.saved();
        const siblingEnd = endOfText(view.state.doc, `${filler}!`);
        dispatchAsOwnUndoStep(view, view.state.tr.delete(siblingEnd - 1, siblingEnd));
        await sync.saved();
        const { doc, tr } = view.state;
        expect(moveOutlineRange(tr, 0, doc.child(0).nodeSize, doc.content.size)).toBe(true);
        dispatchAsOwnUndoStep(view, tr);
        await sync.saved();
        separateUndoStep(view);
        placeCaret(view, endOfText(view.state.doc, "Seed"));
        typeText(view, " again");
        await sync.saved();
        rows.push(...sync.unconfirmed().map((row) => ({ ...metadata, ...row })));
      },
      { access: "edit", undo: "shared" }
    );
  } finally {
    sync.destroy();
    unbindPending();
    unbindHistory();
    author.destroy();
  }
  const inMemory = await readKeptRows(artifact, "alice");
  await discardPendingEdits(inMemory.map(({ key }) => key));
  expect(rows).toHaveLength(3);
  expect(rows.map(({ move }) => move?.record.destination[0]?.blockId)).toEqual([
    undefined,
    firstBlock,
    undefined,
  ]);
  expect(rows.map(({ undo }) => undo?.revision)).toEqual([1, 2, 3]);
  return { artifact, connection, rows, scope, seed, writer };
}

test.each([
  ["one full checkpoint fits", 10_000, true],
  ["even one checkpoint is too large", 3_000, false],
] as const)(
  "quota keeps raw Yjs updates and move provenance when %s",
  async (_, quota, keepsUndo) => {
    const { artifact, connection, rows, scope, seed, writer } = await pendingMoveAndTyping();
    const storage = profileStorage();
    const logged = spyOn(console, "error").mockImplementation(() => {});
    cleanups.push(() => logged.mockRestore());

    writeUnloadFallback(rows, storageWithQuota(storage, quota), "tab-a");
    expect(await moveUnloadFallback(storage)).toEqual({ inMemory: 0, recorded: 3, unrecorded: [] });
    expect(Object.keys(snapshot(storage))).toEqual([]);

    const store = await openPendingEdits(artifact, 999, 2, writer);
    if (store === undefined) throw new Error("Expected IndexedDB on reload");
    const reload = createProofDoc();
    try {
      const restored = await store.restoreRows();
      expect(restored.map(({ update, move }) => ({ update, move }))).toEqual(
        rows.map(({ update, move }) => ({ update, move }))
      );
      Y.applyUpdate(reload, seed);
      for (const { update } of restored) Y.applyUpdate(reload, update);
      const saved = await readPendingUndoHistory(connection.pending.scope);
      expect(saved?.revision).toBe(keepsUndo ? 3 : undefined);
      const reloadedHistory = createUndoHistoryConnection({
        scope,
        ...(saved && { stored: saved }),
      });
      bindSharedUndoHistory(reload, reloadedHistory.port);
      await withMarksEditor(
        reload,
        ({ view, press }) => {
          const textOf = () => view.state.doc.children.map((node) => node.textContent);
          expect(textOf()).toEqual([filler, "Seed again"]);
          press("Mod-z");
          expect(textOf()).toEqual([filler, keepsUndo ? "Seed" : "Seed again"]);
          if (keepsUndo) {
            press("Mod-z");
            expect(textOf()).toEqual(["Seed", filler]);
            press("Mod-z");
            expect(textOf()).toEqual(["Seed", `${filler}!`]);
          }
        },
        { access: "edit", undo: "shared" }
      );
    } finally {
      store.close();
      reload.destroy();
    }
  }
);

test("distinct revisions that hold the same deleted text write the archive to IndexedDB once", async () => {
  const { artifact, connection, rows, writer } = await pendingMoveAndTyping();
  const first = rows[0];
  const state = first?.undo?.history as { deletedContent?: Uint8Array } | undefined;
  const archive = state?.deletedContent;
  if (first === undefined || archive === undefined) throw new Error("Expected a real Undo archive");
  expect(archive.byteLength).toBeGreaterThan(filler.length);

  const sizes: number[] = [];
  const put = IDBObjectStore.prototype.put;
  const writes = spyOn(IDBObjectStore.prototype, "put").mockImplementation(function (
    this: IDBObjectStore,
    value: unknown,
    key?: IDBValidKey
  ) {
    if (this.name === UNDO_HISTORY) {
      const content = value as {
        bytes?: Uint8Array;
        history?: { deletedContent?: Uint8Array };
      };
      const bytes = content.bytes ?? content.history?.deletedContent;
      if (bytes !== undefined) sizes.push(bytes.byteLength);
    }
    return put.call(this, value, key);
  });
  cleanups.push(() => writes.mockRestore());
  const store = await openPendingEdits(artifact, first.clientId, 2, writer);
  if (store === undefined) throw new Error("Expected a pending store");
  try {
    for (const { at, update, move, undo } of rows) {
      if (undo === undefined) throw new Error("Expected an independent revision");
      const history = undo.history as { deletedContent?: Uint8Array };
      expect(history.deletedContent).toBe(archive);
      await store.record(update, at, {
        move,
        undo: { scope: undo.scope, frozen: { revision: undo.revision, history: undo.history } },
      }).written;
    }
    expect(sizes).toEqual([archive.byteLength]);
    const saved = await readPendingUndoHistory(connection.pending.scope);
    const restored = saved?.history as { deletedContent?: Uint8Array } | undefined;
    expect(saved?.revision).toBe(3);
    expect(restored?.deletedContent).toEqual(archive);
    expect((await store.restoreRows()).map(({ update }) => update)).toEqual(
      rows.map(({ update }) => update)
    );
    if (saved === undefined) throw new Error("Expected the stored checkpoint");
    await withProtectedDatabase<void>(undefined, (database) =>
      writeProtected(database, [UNDO_HISTORY], (transaction) =>
        putUndoHistory(transaction, {
          scope: connection.pending.scope,
          frozen: { history: saved.history, revision: 4 },
        })
      )
    );
    expect(sizes).toEqual([archive.byteLength]);
    expect((await readPendingUndoHistory(connection.pending.scope))?.revision).toBe(4);
  } finally {
    store.close();
  }
});

test("when the newest checkpoint is too large, an earlier fitting checkpoint survives", async () => {
  const { connection, rows } = await pendingMoveAndTyping();
  const storage = profileStorage();
  writeUnloadFallback(rows, storageWithQuota(storage, 7_000), "tab-a");
  expect(await moveUnloadFallback(storage)).toEqual({ inMemory: 0, recorded: 3, unrecorded: [] });
  expect((await readPendingUndoHistory(connection.pending.scope))?.revision).toBe(1);
});

test("a declined raw row leaves the checkpoint of the last row of the saved prefix", async () => {
  const { artifact, connection, rows } = await pendingMoveAndTyping();
  const storage = profileStorage();
  const logged = spyOn(console, "error").mockImplementation(() => {});
  cleanups.push(() => logged.mockRestore());
  writeUnloadFallback(
    rows,
    storageRefusing(storage, (write) => write === 3),
    "tab-a"
  );
  expect(await moveUnloadFallback(storage)).toEqual({ inMemory: 0, recorded: 2, unrecorded: [] });
  const restored = await readKeptRows(artifact, "alice");
  expect(restored.map(({ update }) => update)).toEqual(
    rows.slice(0, 2).map(({ update }) => update)
  );
  expect((await readPendingUndoHistory(connection.pending.scope))?.revision).toBe(2);
});

test("an IndexedDB checkpoint quota refusal commits the raw updates and leaves the checkpoint to retry", async () => {
  const { artifact, connection, rows, writer } = await pendingMoveAndTyping();
  const storage = profileStorage();
  writeUnloadFallback(rows, storage, "tab-a");
  const logged = spyOn(console, "error").mockImplementation(() => {});
  const put = IDBObjectStore.prototype.put;
  const quota = spyOn(IDBObjectStore.prototype, "put").mockImplementation(function (
    this: IDBObjectStore,
    value: unknown,
    key?: IDBValidKey
  ) {
    const request = put.call(this, value, key);
    if (this.name === UNDO_HISTORY && Array.isArray(key) && key.length === 4) {
      request.addEventListener("success", () => {
        Object.defineProperty(this.transaction, "error", {
          value: new DOMException("The quota has been exceeded.", "QuotaExceededError"),
        });
        this.transaction.abort();
      });
    }
    return request;
  });
  cleanups.push(
    () => logged.mockRestore(),
    () => quota.mockRestore()
  );
  const store = await openPendingEdits(artifact, 999, 2, writer);
  if (store === undefined) throw new Error("Expected IndexedDB on reload");
  try {
    expect(await moveUnloadFallback(storage)).toEqual({ inMemory: 0, recorded: 3, unrecorded: [] });
    expect((await store.restoreRows()).map(({ update, move }) => ({ update, move }))).toEqual(
      rows.map(({ update, move }) => ({ update, move }))
    );
    expect(await readPendingUndoHistory(connection.pending.scope)).toBeUndefined();
    expect(storage.length).toBe(1);

    quota.mockRestore();
    expect(await moveUnloadFallback(storage)).toEqual({ inMemory: 0, recorded: 1, unrecorded: [] });
    expect((await readPendingUndoHistory(connection.pending.scope))?.revision).toBe(3);
    expect(await store.restoreRows()).toHaveLength(3);
    expect(storage.length).toBe(0);
  } finally {
    store.close();
  }
});

test("a tab adopting raw rows leaves a checkpoint that the departing tab adds meanwhile", async () => {
  const { artifact, connection, rows } = await pendingMoveAndTyping();
  const storage = profileStorage();
  let adopting: Promise<unknown> | undefined;
  writeUnloadFallback(
    rows,
    storageRefusing(storage, (write) => {
      if (write === rows.length + 1) adopting = moveUnloadFallback(storage);
      return false;
    }),
    "tab-a"
  );

  if (adopting === undefined) throw new Error("Expected checkpoint storage after the raw rows");
  expect(await adopting).toEqual({ inMemory: 0, recorded: 3, unrecorded: [] });
  expect(await readPendingUndoHistory(connection.pending.scope)).toBeUndefined();
  expect(storage.length).toBe(1);
  expect(await moveUnloadFallback(storage)).toEqual({ inMemory: 0, recorded: 1, unrecorded: [] });
  expect((await readPendingUndoHistory(connection.pending.scope))?.revision).toBe(3);
  expect(await readKeptRows(artifact, "alice")).toHaveLength(3);
  expect(storage.length).toBe(0);
});

test("an existing newer Undo checkpoint cannot retire the original bytes of a legacy fallback row", async () => {
  const { artifact, connection, rows, writer } = await pendingMoveAndTyping();
  const [first, move, last] = rows;
  if (first?.undo === undefined || move?.undo === undefined || last?.undo === undefined) {
    throw new Error("Expected a checkpoint for each of the three operations");
  }
  const storage = profileStorage();
  for (const [index, { update, ...row }] of [first, move, last].entries()) {
    storage.setItem(
      `${PROTECTED_UNLOAD_PREFIX}old-tab:${artifact}:${index}`,
      JSON.stringify(
        {
          ...row,
          key: [PROTECTED_FORM + artifact, row.clientId, index + 1],
          update: Buffer.from(update).toString("base64"),
        },
        (_, value) =>
          value instanceof Uint8Array ? { $bytes: Buffer.from(value).toString("base64") } : value
      )
    );
  }

  const store = await openPendingEdits(artifact, last.clientId, 2, writer);
  if (store === undefined) throw new Error("Expected IndexedDB on reload");
  try {
    await store.record(first.update, first.at, { protect: true }).written;
    await store.record(move.update, move.at, { protect: true }).written;
    await store.record(last.update, last.at, {
      undo: {
        frozen: { history: last.undo.history, revision: last.undo.revision },
        scope: last.undo.scope,
      },
    }).written;
    await store.clear(1);
    await store.clear(2);
    await moveUnloadFallback(storage);
    const restored = await store.restoreRows();
    expect(restored.map(({ update, move }) => ({ update, move }))).toEqual(
      rows.map(({ update, move }) => ({ update, move }))
    );
    expect((await readPendingUndoHistory(connection.pending.scope))?.revision).toBe(3);
    expect(Object.keys(snapshot(storage))).toEqual([]);
  } finally {
    store.close();
  }
});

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
  await held.reached("the refused kept edit");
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

test("a kept edit whose keys are taken through the store's own tries is recorded on a store opened afresh", async () => {
  const storage = profileStorage();
  const artifact = artifactId();
  const [kept] = rowsTyped(artifact, 17, " typed as the page went");
  if (kept === undefined) throw new Error("rows");
  const keys = changedBy(storage, () => writeUnloadFallback([kept], storage, "tab-a"));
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

test("a store that opens and then fails drops no kept edit, though this tab's memory holds the same edit", async () => {
  const storage = profileStorage();
  const artifact = artifactId();
  const [kept] = rowsTyped(artifact, 43, " kept");
  if (kept === undefined) throw new Error("rows");
  const keys = changedBy(storage, () => writeUnloadFallback([kept], storage, "tab-a"));
  const inMemory = newFormKey(artifact, 43, 1);
  await keepInMemory(artifact, [{ key: inMemory, unwritten: true, update: kept.update }], 2, {
    document: WRITER,
    login: "alice",
  });
  const failing = failEveryTransaction({ after: 1 });
  cleanups.push(() => failing.mockRestore());
  const logged = spyOn(console, "error").mockImplementation(() => {});
  cleanups.push(() => logged.mockRestore());

  const outcome = await moveUnloadFallback(storage);
  failing.mockRestore();
  await discardPendingEdits([inMemory]);

  expect(outcome.recorded).toBe(0);
  expect(outcome.unrecorded.map((row) => [...row.update])).toEqual([[...kept.update]]);
  expect(keys.map((key) => storage.getItem(key) !== null)).toEqual([true]);
});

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

function withoutIndexedDB(): void {
  const real = Object.getOwnPropertyDescriptor(globalThis, "indexedDB");
  Object.defineProperty(globalThis, "indexedDB", { configurable: true, value: undefined });
  cleanups.push(() => {
    if (real !== undefined) Object.defineProperty(globalThis, "indexedDB", real);
  });
}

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
  expect(await storedRowsOf(artifact)).toHaveLength(3);
  expect(Object.keys(snapshot(storage))).toEqual([]);
});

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
