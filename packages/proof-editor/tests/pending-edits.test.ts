import { afterEach, expect, setSystemTime, spyOn, test } from "bun:test";
import * as Y from "yjs";

import {
  deletePendingEdits,
  deleteStalePendingEdits,
  openPendingEdits,
  type PendingEdits,
  type PendingKey,
} from "../src/pending-edits";
import { withFakeIndexedDB } from "./fake-indexeddb";

withFakeIndexedDB();

// Each test names its own artifact, and its rows are deleted after it: fake-indexeddb keeps one
// database for the whole test process, and a rerun of this file names the same artifacts again.
let next = 0;
const named: string[] = [];
function artifactId(): string {
  next += 1;
  const artifact = `pending-edits-test-${next}`;
  named.push(artifact);
  return artifact;
}

const opened: PendingEdits[] = [];
afterEach(async () => {
  for (const store of opened.splice(0)) {
    store.close();
  }
  await Promise.all(named.splice(0).map(deletePendingEdits));
});

// A row that pins the clock (`setSystemTime`) and is ended by the command's guard never reaches
// its own `finally`, so the real clock comes back here too, before the next row.
afterEach(() => {
  setSystemTime();
});

async function open(
  artifact: string,
  clientId: number,
  deleteCount?: number
): Promise<PendingEdits> {
  const store = await openPendingEdits(artifact, clientId, deleteCount);
  if (store === undefined) {
    throw new Error("fake-indexeddb refused to open");
  }
  opened.push(store);
  return store;
}

/** The updates a document emits for `texts`, typed one after another into its "t" text. */
function edits(clientId: number, texts: string[]): Uint8Array[] {
  const doc = new Y.Doc();
  doc.clientID = clientId;
  const updates: Uint8Array[] = [];
  doc.on("update", (update: Uint8Array) => updates.push(update));
  for (const text of texts) {
    doc.getText("t").insert(doc.getText("t").length, text);
  }
  return updates;
}

function edit(clientId: number, text: string): Uint8Array {
  const [update] = edits(clientId, [text]);
  if (update === undefined) {
    throw new Error("an insert emits an update");
  }
  return update;
}

/** The text the document reads after applying `updates` in order. */
function textOf(updates: readonly Uint8Array[]): string {
  const doc = new Y.Doc();
  for (const update of updates) {
    Y.applyUpdate(doc, update);
  }
  return doc.getText("t").toString();
}

/** The keys a document's rows hold, as `restoreRows` reads them. */
async function keysOf(store: PendingEdits): Promise<PendingKey[]> {
  return (await store.restoreRows()).map((row) => row.key);
}

test("two clients on one document keep their own rows, under the same sequence numbers", async () => {
  const artifact = artifactId();
  const first = await open(artifact, 1);
  const second = await open(artifact, 2);

  const recordedA = first.record(edit(1, "a"));
  const recordedB = second.record(edit(2, "b"));
  await Promise.all([recordedA.written, recordedB.written]);

  expect([recordedA.seq, recordedB.seq]).toEqual([1, 1]);
  expect(await first.count()).toBe(2);
  await first.clear(1);
  expect(await second.count()).toBe(1);
  expect(textOf((await second.restoreRows()).map((row) => row.update))).toBe("b");
});

test("clear deletes this client's row at exactly that sequence number", async () => {
  const artifact = artifactId();
  const store = await open(artifact, 7);
  for (const update of edits(7, ["a", "b", "c"])) {
    store.record(update);
  }

  await store.clear(2);

  expect(await keysOf(store)).toEqual([
    [artifact, 7, 1],
    [artifact, 7, 3],
  ]);
});

test("clearThrough leaves a row recorded after the clear was queued", async () => {
  const artifact = artifactId();
  const store = await open(artifact, 9);
  const [a, b, c] = edits(9, ["a", "b", "c"]);
  store.record(a ?? new Uint8Array());
  store.record(b ?? new Uint8Array());
  // Not awaited: IndexedDB runs transactions on one store in the order they were created, so the
  // clear runs before the append queued after it, whichever the caller waits for first.
  const cleared = store.clearThrough(2);
  const third = store.record(c ?? new Uint8Array());
  await Promise.all([cleared, third.written]);

  expect(third.seq).toBe(3);
  expect(await keysOf(store)).toEqual([[artifact, 9, 3]]);
});

test("restoreRows reads every client's rows for the document, each with its key, update and time", async () => {
  const artifact = artifactId();
  const first = await open(artifact, 11);
  const second = await open(artifact, 12);
  const other = await open(artifactId(), 11);
  // The clock is held at a moment of the row's own while the edits are recorded, so each row
  // must carry that very moment as the time it was written.
  const recordedAt = Date.UTC(2026, 10, 14, 15, 30, 12, 345);
  const firstUpdates = edits(11, ["one ", "two "]);
  const secondUpdate = edit(12, "three");
  setSystemTime(recordedAt);
  try {
    await Promise.all([
      ...firstUpdates.map((update) => first.record(update).written),
      second.record(secondUpdate).written,
      other.record(edit(11, "elsewhere")).written,
    ]);
  } finally {
    setSystemTime();
  }

  const rows = await first.restoreRows();

  expect(rows.map((row) => row.key)).toEqual([
    [artifact, 11, 1],
    [artifact, 11, 2],
    [artifact, 12, 1],
  ]);
  expect(rows.map((row) => row.update)).toEqual([...firstUpdates, secondUpdate]);
  expect(rows.map((row) => row.at)).toEqual([recordedAt, recordedAt, recordedAt]);
});

test("restoreRows of a document with no rows reads none", async () => {
  const store = await open(artifactId(), 3);
  expect(await store.restoreRows()).toEqual([]);
});

test("oldestAt reads when the oldest row of the document, from any client, was recorded", async () => {
  const artifact = artifactId();
  const first = await open(artifact, 21);
  const second = await open(artifact, 22);
  const other = await open(artifactId(), 21);
  expect(await first.oldestAt()).toBeUndefined();

  // The clock is held at a moment of each row's own while it is recorded. The other document's
  // row is the oldest of all, and the second client's row comes between the first client's two.
  const recordedAt = Date.UTC(2026, 10, 14, 15, 30, 12, 345);
  const [one, two] = edits(21, ["one ", "two "]);
  try {
    setSystemTime(recordedAt);
    await other.record(edit(21, "elsewhere")).written;
    setSystemTime(recordedAt + 1_000);
    await first.record(one ?? new Uint8Array()).written;
    setSystemTime(recordedAt + 2_000);
    await second.record(edit(22, "three")).written;
    setSystemTime(recordedAt + 3_000);
    await first.record(two ?? new Uint8Array()).written;
  } finally {
    setSystemTime();
  }

  expect(await second.oldestAt()).toBe(recordedAt + 1_000);
  await first.clear(1);
  expect(await first.oldestAt()).toBe(recordedAt + 2_000);
  await second.clear(1);
  expect(await first.oldestAt()).toBe(recordedAt + 3_000);
  await first.clear(2);
  expect(await first.oldestAt()).toBeUndefined();
  expect(await other.oldestAt()).toBe(recordedAt);
});

test("drop deletes exactly the keys it is given", async () => {
  const artifact = artifactId();
  const first = await open(artifact, 21);
  const second = await open(artifact, 22);
  await Promise.all([
    ...edits(21, ["a", "b"]).map((update) => first.record(update).written),
    second.record(edit(22, "c")).written,
  ]);

  await first.drop([
    [artifact, 21, 1],
    [artifact, 22, 1],
  ]);

  expect(await keysOf(first)).toEqual([[artifact, 21, 2]]);
});

test("a client reopened on a document continues after its last sequence number", async () => {
  const artifact = artifactId();
  const before = await open(artifact, 31);
  await Promise.all(edits(31, ["a", "b"]).map((update) => before.record(update).written));

  const after = await open(artifact, 31);

  expect(after.record(edit(31, "c")).seq).toBe(3);
});

test("deleting a document's edits removes every client's rows and no other document's", async () => {
  const artifact = artifactId();
  const elsewhere = artifactId();
  const first = await open(artifact, 41);
  const second = await open(artifact, 42);
  const other = await open(elsewhere, 41);
  await Promise.all([
    first.record(edit(41, "a")).written,
    second.record(edit(42, "b")).written,
    other.record(edit(41, "c")).written,
  ]);

  await deletePendingEdits(artifact);

  expect(await first.count()).toBe(0);
  expect(await other.count()).toBe(1);
});

test("an IndexedDB that throws on open leaves the browser keeping no edits, and says so", async () => {
  const real = globalThis.indexedDB;
  const refusing = {
    open() {
      throw new DOMException("The user denied permission.", "SecurityError");
    },
  };
  const logged = spyOn(console, "error").mockImplementation(() => {});
  Object.defineProperty(globalThis, "indexedDB", { configurable: true, value: refusing });
  try {
    expect(await openPendingEdits(artifactId(), 1)).toBeUndefined();
    expect(logged).toHaveBeenCalledTimes(1);
  } finally {
    Object.defineProperty(globalThis, "indexedDB", { configurable: true, value: real });
    logged.mockRestore();
  }
});

test("a browser without IndexedDB keeps no edits", async () => {
  const real = globalThis.indexedDB;
  Object.defineProperty(globalThis, "indexedDB", { configurable: true, value: undefined });
  try {
    expect(await openPendingEdits(artifactId(), 1)).toBeUndefined();
  } finally {
    Object.defineProperty(globalThis, "indexedDB", { configurable: true, value: real });
  }
});

// A row names the count of the document's deletes its tab's connection carried. The rows of a
// document that has been deleted since - written at a lower count than the fresh read answered -
// are dropped, whichever tab wrote them, and the rows written at that count or a higher one stay.
// A row of an earlier build names none and reads as count 0. Another document's rows stay.
test("the rows written at a lower count of deletes than a fresh read answered are dropped, whoever wrote them", async () => {
  const artifact = artifactId();
  const elsewhere = artifactId();
  const written = [
    [1, 2],
    [2, 2],
    [3, undefined],
    [4, 3],
    [5, 4],
  ] as const;
  const stores: PendingEdits[] = [];
  for (const [client, count] of written) {
    const store = await open(artifact, client, count);
    await store.record(edit(client, "typed")).written;
    stores.push(store);
  }
  const other = await open(elsewhere, 1, 0);
  await other.record(edit(1, "elsewhere")).written;

  await deleteStalePendingEdits(artifact, 3);

  // Read through a store that holds its rows to no count of its own, so the sweep alone decides.
  const reader = await open(artifact, 9);
  expect((await keysOf(reader)).map(([, client]) => client)).toEqual([4, 5]);
  expect(await other.count()).toBe(1);
});

test("a fresh count of 0, or none, drops no row, one that names no count among them", async () => {
  const artifact = artifactId();
  const unnamed = await open(artifact, 1);
  await unnamed.record(edit(1, "earlier build")).written;
  const named = await open(artifact, 2, 0);
  await named.record(edit(2, "never deleted")).written;

  await deleteStalePendingEdits(artifact, 0);
  await deleteStalePendingEdits(artifact, undefined);

  expect(await unnamed.count()).toBe(2);
});

// The rows a connection replays are read by `restoreRows`, long after the sweep that ran as the
// connection opened, and a tab still open at a lower count can record one in between. The store
// holds each row it restores to its own count: a row written at a lower count is deleted in the
// transaction that reads the rows and is not returned, one written at the store's count is
// returned, and one written at a higher count is left where it is to the tab that wrote it: a tab
// that read the document after a restore this page has not heard of. A row that names no count
// reads as written at 0. A store with no count of its own, a server that answers none, restores
// every row.
test("a store restores the rows written at its own count alone, deletes the rows written at a lower one and leaves the rows written at a higher one", async () => {
  const artifact = artifactId();
  const written = [
    [1, 2],
    [2, undefined],
    [3, 3],
    [4, 4],
  ] as const;
  for (const [client, count] of written) {
    const writer = await open(artifact, client, count);
    await writer.record(edit(client, "typed")).written;
  }
  const reader = await open(artifact, 9, 3);

  const restored = await reader.restoreRows();

  expect(restored.map((row) => row.key[1])).toEqual([3]);
  expect(await reader.count()).toBe(2);
  // The row of the higher count stays for its own tab's store, which restores it at its count.
  const higher = await open(artifact, 8, 4);
  expect((await higher.restoreRows()).map((row) => row.key[1])).toEqual([4]);
});

// A page that has read a count of the document's deletes and then learns the document is deleted
// drops the rows written at that count or lower, and the rows of a tab that read it after a
// restore this page has not heard of stay; a page that has read none drops every row.
test("deletePendingEdits drops the rows through the count it is given, and every row where it is given none", async () => {
  const artifact = artifactId();
  const written = [
    [1, undefined],
    [2, 0],
    [3, 1],
    [4, 2],
  ] as const;
  for (const [client, count] of written) {
    const writer = await open(artifact, client, count);
    await writer.record(edit(client, "typed")).written;
  }
  const reader = await open(artifact, 9);

  await deletePendingEdits(artifact, 1);
  expect((await reader.restoreRows()).map((row) => row.key[1])).toEqual([4]);

  await deletePendingEdits(artifact);
  expect(await reader.count()).toBe(0);
});

test("a store of count 0, or of none, restores every row, one that names no count among them", async () => {
  for (const count of [0, undefined]) {
    const artifact = artifactId();
    const unnamed = await open(artifact, 1);
    await unnamed.record(edit(1, "earlier build")).written;
    const named = await open(artifact, 2, 0);
    await named.record(edit(2, "never deleted")).written;
    const reader = await open(artifact, 9, count);

    expect((await reader.restoreRows()).map((row) => row.key[1])).toEqual([1, 2]);
    expect(await reader.count()).toBe(2);
  }
});
