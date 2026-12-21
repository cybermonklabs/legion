import { afterEach, expect, setSystemTime, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import { IDBObjectStore } from "fake-indexeddb";
import * as Y from "yjs";

import {
  discardPendingEdits,
  keepInMemory,
  listKeptDocuments,
  memoryPendingEdits,
  newFormKey,
  openPendingEdits,
  type PendingEdits,
  type PendingKey,
  type RowWriter,
  readKeptRows,
} from "../src/pending-edits";
import { startPendingSync } from "../src/pending-sync";
import { withFakeIndexedDB } from "./fake-indexeddb";
import {
  allRowsIn,
  databaseVersions,
  deleteAsV36,
  PREVIOUS_DATABASE,
  putOldFormRow,
  putPreviousReleaseRow,
  ROWS_DATABASE,
  storedRowsIn,
  storedRowsOf,
  v36Reach,
} from "./pending-raw";

withFakeIndexedDB();

// Each test names its own artifact, and its rows are discarded after it: fake-indexeddb keeps one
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
  for (const artifact of named.splice(0)) {
    const rows = await storedRowsOf(artifact);
    await discardPendingEdits(
      rows.map((row) => [row.artifactId, row.clientId, row.seq] as PendingKey)
    );
  }
});

// A row that pins the clock (`setSystemTime`) and is ended by the command's guard never reaches
// its own `finally`, so the real clock comes back here too, before the next row.
afterEach(() => {
  setSystemTime();
});

async function open(
  artifact: string,
  clientId: number,
  deleteCount?: number,
  writer?: RowWriter
): Promise<PendingEdits> {
  const store = await openPendingEdits(artifact, clientId, deleteCount, writer);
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

const alice: RowWriter = {
  document: { issue: "INFRA-1", name: "Notes", slug: "notes-md" },
  login: "alice",
};
const bob: RowWriter = { document: undefined, login: "bob" };

test("two clients on one document keep their own rows, under the same sequence numbers", async () => {
  const artifact = artifactId();
  const first = await open(artifact, 1);
  const second = await open(artifact, 2);

  const recordedA = first.record(edit(1, "a"));
  const recordedB = second.record(edit(2, "b"));
  await Promise.all([recordedA.written, recordedB.written]);

  expect([recordedA.seq, recordedB.seq]).toEqual([1, 1]);
  expect((await first.tally()).count).toBe(2);
  await first.clear(1);
  expect((await second.tally()).count).toBe(1);
  expect(textOf((await second.restoreRows()).map((row) => row.update))).toBe("b");
});

test("clear deletes this client's row at exactly that sequence number", async () => {
  const artifact = artifactId();
  const store = await open(artifact, 7);
  for (const update of edits(7, ["a", "b", "c"])) {
    store.record(update);
  }

  await store.clear(2);

  expect(await keysOf(store)).toEqual([newFormKey(artifact, 7, 1), newFormKey(artifact, 7, 3)]);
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
  expect(await keysOf(store)).toEqual([newFormKey(artifact, 9, 3)]);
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
    newFormKey(artifact, 11, 1),
    newFormKey(artifact, 11, 2),
    newFormKey(artifact, 12, 1),
  ]);
  expect(rows.map((row) => row.update)).toEqual([...firstUpdates, secondUpdate]);
  expect(rows.map((row) => row.at)).toEqual([recordedAt, recordedAt, recordedAt]);
});

test("restoreRows of a document with no rows reads none", async () => {
  const store = await open(artifactId(), 3);
  expect(await store.restoreRows()).toEqual([]);
});

test("the tally's oldest time is when the oldest row of the document, from any client, was recorded", async () => {
  const artifact = artifactId();
  const first = await open(artifact, 21);
  const second = await open(artifact, 22);
  const other = await open(artifactId(), 21);
  expect((await first.tally()).oldestAt).toBeUndefined();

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

  expect((await second.tally()).oldestAt).toBe(recordedAt + 1_000);
  await first.clear(1);
  expect((await first.tally()).oldestAt).toBe(recordedAt + 2_000);
  await second.clear(1);
  expect((await first.tally()).oldestAt).toBe(recordedAt + 3_000);
  await first.clear(2);
  expect((await first.tally()).oldestAt).toBeUndefined();
  expect((await other.tally()).oldestAt).toBe(recordedAt);
});

test("drop deletes exactly the keys it is given", async () => {
  const artifact = artifactId();
  const first = await open(artifact, 21);
  const second = await open(artifact, 22);
  await Promise.all([
    ...edits(21, ["a", "b"]).map((update) => first.record(update).written),
    second.record(edit(22, "c")).written,
  ]);

  await first.drop([newFormKey(artifact, 21, 1), newFormKey(artifact, 22, 1)]);

  expect(await keysOf(first)).toEqual([newFormKey(artifact, 21, 2)]);
});

test("a client reopened on a document continues after its last sequence number", async () => {
  const artifact = artifactId();
  const before = await open(artifact, 31);
  await Promise.all(edits(31, ["a", "b"]).map((update) => before.record(update).written));

  const after = await open(artifact, 31);

  expect(after.record(edit(31, "c")).seq).toBe(3);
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

// legion-envoy-v36.7.0's page reaches the store only through one document's range,
// `[artifactId] .. [artifactId, []]`, and deletes that whole range when its admission read
// answers 404 ARTIFACT_NOT_FOUND. A row this build writes lies outside that range, so no read and
// no delete of that build reaches it; the control is a row of v36.7.0's own form, which its delete
// does reach.
test("a row is stored under a key that v36.7.0's reads and deletes of the document never reach", async () => {
  const artifact = artifactId();
  const store = await open(artifact, 41, 0, alice);
  await store.record(edit(41, "kept")).written;
  await putOldFormRow({ artifactId: artifact, at: 1, clientId: 42, seq: 1, update: edit(42, "o") });

  expect(await v36Reach(artifact)).toBe(1);
  await deleteAsV36(artifact);

  expect(await v36Reach(artifact)).toBe(0);
  expect((await storedRowsOf(artifact)).map((row) => row.clientId)).toEqual([41]);
  expect(textOf((await store.restoreRows()).map((row) => row.update))).toBe("kept");
});

// A store reads both forms: the rows of v36.7.0's tabs, which carry no count, no login and no
// name, are restored and counted for whoever is signed in, beside the rows of this build.
test("a store reads the rows of both forms, v36.7.0's beside its own", async () => {
  const artifact = artifactId();
  await putOldFormRow({ artifactId: artifact, at: 5, clientId: 51, seq: 1, update: edit(51, "a") });
  const store = await open(artifact, 52, 0, alice);
  await store.record(edit(52, "b")).written;

  expect(await keysOf(store)).toEqual([newFormKey(artifact, 52, 1), [artifact, 51, 1]]);
  expect((await store.tally()).count).toBe(2);
});

// A row stamped below the document's delete count was written before the document's last delete.
// It is kept and shown, never sent and never deleted: rows of every client and every form, a row
// that names no count reading as count 0. A row stamped above it is another tab's, left alone.
test("the rows stamped below the document's delete count are kept, never restored, and counted as kept", async () => {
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

  expect((await reader.restoreRows()).map((row) => row.key[1])).toEqual([3]);
  expect(await reader.tally()).toEqual({ count: 2, kept: 2, oldestAt: expect.any(Number) });
  expect((await storedRowsOf(artifact)).map((row) => row.clientId)).toEqual([1, 2, 3, 4]);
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
    expect((await reader.tally()).count).toBe(2);
  }
});

// A row that parks is kept, marked, and never sent again. The mark is written in one transaction
// that first reads the row, so a row another page sent and cleared meanwhile does not come back;
// a row of v36.7.0's form moves to this build's in that same transaction, with no login added,
// so no path of v36.7.0 reaches it once it parks.
test("park marks a row of this build's form and moves a row of v36.7.0's form to it, and brings back no cleared row", async () => {
  const artifact = artifactId();
  const oldUpdate = edit(61, "old");
  await putOldFormRow({ artifactId: artifact, at: 7, clientId: 61, seq: 1, update: oldUpdate });
  const writer = await open(artifact, 62, 0, alice);
  await writer.record(edit(62, "new")).written;
  const reader = await open(artifact, 9, 0, alice);

  await reader.park([[artifact, 61, 1], newFormKey(artifact, 62, 1), newFormKey(artifact, 63, 1)]);

  expect(await v36Reach(artifact)).toBe(0);
  const stored = await storedRowsOf(artifact);
  expect(stored.map((row) => [row.artifactId, row.clientId, row.parked, row.login])).toEqual([
    [newFormKey(artifact, 0, 0)[0], 61, true, undefined],
    [newFormKey(artifact, 0, 0)[0], 62, true, "alice"],
  ]);
  expect(stored[0]?.update).toEqual(oldUpdate);
  expect(stored[0]?.at).toBe(7);
  expect(await reader.restoreRows()).toEqual([]);
  expect(await reader.tally()).toEqual({ count: 0, kept: 2, oldestAt: undefined });
});

// A kept row is the typing of the login that made it. A row of another login is not restored,
// counted, kept or listed, and stays stored; a row with no login, which v36.7.0's tabs write, is
// for whoever is signed in.
test("a row of another login is neither restored, counted nor listed, and stays; a row with no login is anyone's", async () => {
  const artifact = artifactId();
  const byAlice = await open(artifact, 71, 0, alice);
  await byAlice.record(edit(71, "alice")).written;
  const byBob = await open(artifact, 72, 0, bob);
  await byBob.record(edit(72, "bob")).written;
  await putOldFormRow({ artifactId: artifact, at: 1, clientId: 73, seq: 1, update: edit(73, "o") });

  const reader = await open(artifact, 9, 0, bob);

  expect((await reader.restoreRows()).map((row) => row.key[1])).toEqual([72, 73]);
  expect((await reader.tally()).count).toBe(2);
  expect((await readKeptRows(artifact, "bob")).rows.map((row) => row.clientId)).toEqual([72, 73]);
  const listed = (await listKeptDocuments("bob")).documents.find(
    (entry) => entry.artifactId === artifact
  );
  expect(listed?.rows.map((row) => row.clientId)).toEqual([72, 73]);
  expect((await storedRowsOf(artifact)).map((row) => row.clientId)).toEqual([71, 72, 73]);
});

test("the kept documents name each document holding rows once, in either form, with what its rows record", async () => {
  const oldOnly = artifactId();
  const named = artifactId();
  const othersOnly = artifactId();
  await putOldFormRow({ artifactId: oldOnly, at: 3, clientId: 81, seq: 1, update: edit(81, "a") });
  const writer = await open(named, 82, 0, alice);
  await writer.record(edit(82, "b")).written;
  await writer.record(edit(82, "c")).written;
  const other = await open(othersOnly, 83, 0, bob);
  await other.record(edit(83, "d")).written;

  const listed = (await listKeptDocuments("alice")).documents.filter((entry) =>
    [oldOnly, named, othersOnly].includes(entry.artifactId)
  );

  expect(listed.map((entry) => entry.artifactId).sort()).toEqual([named, oldOnly].sort());
  const namedRows = listed.find((entry) => entry.artifactId === named)?.rows ?? [];
  expect(namedRows.map((row) => [row.seq, row.login, row.document, row.parked])).toEqual([
    [1, "alice", alice.document, false],
    [2, "alice", alice.document, false],
  ]);
  const oldRows = listed.find((entry) => entry.artifactId === oldOnly)?.rows ?? [];
  expect(oldRows.map((row) => [row.key, row.login, row.document, row.deletes])).toEqual([
    [[oldOnly, 81, 1], undefined, undefined, undefined],
  ]);
});

// A refusal on a store it could not read keeps each refused edit in this tab's memory under its
// own key, parked, which the store may hold too, unparked: the kept rows list that edit once, as
// parked, and the count holds it as kept, since no admission of this tab sends it.
test("a key IndexedDB holds and this tab's memory holds parked is listed once and counted as parked", async () => {
  const artifact = artifactId();
  const writer = await open(artifact, 84, 0, alice);
  const update = edit(84, "kept twice");
  await writer.record(update).written;
  const key = newFormKey(artifact, 84, 1);
  await keepInMemory(artifact, [{ key, mayBeStored: true, update }], 0, alice);

  const read = (await readKeptRows(artifact, "alice")).rows;
  const listed = (await listKeptDocuments("alice")).documents.find(
    (entry) => entry.artifactId === artifact
  );
  const reader = await open(artifact, 9, 0, alice);

  expect(read.map((row) => [row.key, row.parked])).toEqual([[key, true]]);
  expect(listed?.rows.map((row) => [row.key, row.parked])).toEqual([[key, true]]);
  expect(await reader.tally()).toEqual({ count: 0, kept: 1, oldestAt: undefined });
});

// A Discard drops a memory copy only once IndexedDB has deleted the stored row, so a tally read
// while the Discard runs can still see the copy: the count holds no kept edit once it settles.
test("a tally read while a Discard runs counts no kept edit once the Discard has removed both copies", async () => {
  const artifact = artifactId();
  const writer = await open(artifact, 85, 0, alice);
  const update = edit(85, "discarded");
  await writer.record(update).written;
  const key = newFormKey(artifact, 85, 1);
  await keepInMemory(artifact, [{ key, mayBeStored: true, update }], 0, alice);
  const reader = await open(artifact, 9, 0, alice);
  expect(await reader.tally()).toEqual({ count: 0, kept: 1, oldestAt: undefined });

  const discarding = discardPendingEdits([key]);
  const during = reader.tally();
  await discarding;
  await during;

  expect(await reader.tally()).toEqual({ count: 0, kept: 0, oldestAt: undefined });
});

// A copy names the login of the page whose refusal kept it, and a v36.7.0 stored row names none, so
// another login signed in to this tab sees the stored row. The admission of this tab sets that row
// aside for any login, so the count marks it parked from the copy, as the lists do.
test("a v36.7.0 row this tab keeps in memory under one login is listed and counted as kept for another login", async () => {
  const artifact = artifactId();
  const update = edit(86, "kept by alice");
  await putOldFormRow({ artifactId: artifact, at: 1, clientId: 86, seq: 1, update });
  const key: PendingKey = [artifact, 86, 1];
  await keepInMemory(artifact, [{ key, mayBeStored: true, update }], 0, alice);

  const read = (await readKeptRows(artifact, bob.login)).rows;
  const reader = await open(artifact, 9, 0, bob);

  expect(read.map((row) => [row.key, row.parked])).toEqual([[key, true]]);
  expect(await reader.tally()).toEqual({ count: 0, kept: 1, oldestAt: undefined });
});

// The lists match this tab's copies to the stored rows and then keep the rows that show to the
// login, and so does the count: a copy naming the signed-in login, of an edit whose stored row names
// another login, is counted only as the lists show it.
test("a tally counts a kept edit as the kept rows list it when this tab's copy names another login than its stored row", async () => {
  const artifact = artifactId();
  const byBob = await open(artifact, 87, 0, bob);
  const update = edit(87, "typed by bob");
  await byBob.record(update).written;
  const key = newFormKey(artifact, 87, 1);
  await keepInMemory(artifact, [{ key, mayBeStored: true, update }], 0, alice);

  const read = await readKeptRows(artifact, alice.login);
  const reader = await open(artifact, 9, 0, alice);

  expect(read.rows).toEqual([]);
  expect(await reader.tally()).toEqual({ count: 0, kept: 0, oldestAt: undefined });
});

// IndexedDB can open and still refuse a read, as a backing store that fails does. The kept rows
// are then this tab's rows in memory alone, and the read says the stored rows could not be read.
test("a read of the kept rows whose stored read fails still lists this tab's kept rows", async () => {
  const artifact = artifactId();
  const writer = await open(artifact, 89, 0, alice);
  await writer.record(edit(89, "stored")).written;
  const update = edit(89, "write failed");
  const key = newFormKey(artifact, 89, 2);
  await keepInMemory(artifact, [{ key, mayBeStored: false, update }], 0, alice);
  const reading = spyOn(IDBObjectStore.prototype, "getAll").mockImplementation(() => {
    throw new DOMException("The backing store failed.", "UnknownError");
  });
  const logged = spyOn(console, "error").mockImplementation(() => {});
  try {
    const read = await readKeptRows(artifact, alice.login);
    const listed = await listKeptDocuments(alice.login);

    expect({ keys: read.rows.map((row) => row.key), unread: read.unread }).toEqual({
      keys: [key],
      unread: true,
    });
    expect({
      keys: listed.documents
        .filter((entry) => entry.artifactId === artifact)
        .map((entry) => entry.rows.map((row) => row.key)),
      unread: listed.unread,
    }).toEqual({ keys: [[key]], unread: true });
  } finally {
    reading.mockRestore();
    logged.mockRestore();
  }
  await discardPendingEdits([key]);
});

// A new-form key deletes only its row, and an old-form key that holds a row deletes only that row:
// two rows of one client and seq under the two forms are two entries.
test("discarding by a key that holds a row deletes that row alone, in either form", async () => {
  const artifact = artifactId();
  await putOldFormRow({ artifactId: artifact, at: 1, clientId: 91, seq: 1, update: edit(91, "a") });
  await putOldFormRow({ artifactId: artifact, at: 1, clientId: 91, seq: 2, update: edit(91, "b") });
  await putOldFormRow({ artifactId: artifact, at: 1, clientId: 92, seq: 1, update: edit(92, "e") });
  await putOldFormRow({ artifactId: artifact, at: 1, clientId: 93, seq: 1, update: edit(93, "f") });
  const writer = await open(artifact, 92, 0, alice);
  await writer.record(edit(92, "c")).written;
  await writer.record(edit(92, "d")).written;
  await (await open(artifact, 93, 0, alice)).record(edit(93, "g")).written;

  await discardPendingEdits([[artifact, 91, 2], newFormKey(artifact, 92, 1), [artifact, 93, 1]]);

  expect(
    (await storedRowsOf(artifact)).map((row) => [
      row.artifactId === artifact,
      row.clientId,
      row.seq,
    ])
  ).toEqual([
    [false, 92, 2],
    [false, 93, 1],
    [true, 91, 1],
    [true, 92, 1],
  ]);
});

// A Discard whose open the browser refuses deletes nothing in IndexedDB: a row only IndexedDB
// holds stays, so the Discard says it removed nothing rather than resolve as if it had.
test("a Discard while IndexedDB refuses to open rejects for a row only IndexedDB holds, and the row stays", async () => {
  const artifact = artifactId();
  const store = await open(artifact, 96, 0, alice);
  await store.record(edit(96, "stored")).written;
  const key = newFormKey(artifact, 96, 1);
  const real = globalThis.indexedDB;
  const refusing = {
    open() {
      throw new DOMException("The backing store failed.", "UnknownError");
    },
  };
  const logged = spyOn(console, "error").mockImplementation(() => {});
  Object.defineProperty(globalThis, "indexedDB", { configurable: true, value: refusing });
  try {
    await expect(discardPendingEdits([key])).rejects.toThrow("IndexedDB refused to open.");
  } finally {
    Object.defineProperty(globalThis, "indexedDB", { configurable: true, value: real });
    logged.mockRestore();
  }

  expect((await readKeptRows(artifact, "alice")).rows.map((row) => row.key)).toEqual([key]);
});

// A page reports its count after every row it stores and every row the server acknowledges, so a
// tally that read the whole document each time cost every keystroke of a long offline session a
// read of every row before it. After its first count, a store keeps the count in memory and reads
// no row again until something it cannot follow changes the document.
test("a store reads the document's rows for its first tally and for none after its own records and clears", async () => {
  const artifact = artifactId();
  const store = await open(artifact, 101);
  const getAll = spyOn(IDBObjectStore.prototype, "getAll");
  try {
    await store.tally();
    const firstReads = getAll.mock.calls.length;
    expect(firstReads).toBeGreaterThan(0);
    const updates = edits(
      101,
      Array.from({ length: 20 }, (_, index) => `${index}`)
    );
    for (const update of updates) {
      await store.record(update).written;
      await store.tally();
    }
    await store.clearThrough(10);
    await store.tally();
    await store.clear(15);
    expect(await store.tally()).toMatchObject({ count: 9, kept: 0 });
    expect(getAll.mock.calls.length).toBe(firstReads);
  } finally {
    getAll.mockRestore();
  }
});

// What the store keeps in memory must stay what a read of the store would count. Each step is
// checked against a store opened afresh, whose first tally reads every row.
test("a store's count after records, clears and another store's rows equals a fresh read at every step", async () => {
  const artifact = artifactId();
  const store = await open(artifact, 111);
  const other = await open(artifact, 112);
  const fresh = async () => (await open(artifact, 113)).tally();
  const updates = edits(
    111,
    Array.from({ length: 12 }, (_, index) => `${index}`)
  );
  const steps: (() => Promise<unknown>)[] = [
    ...updates.slice(0, 6).map((update) => () => store.record(update).written),
    () => store.clear(2),
    () => other.record(edit(112, "elsewhere")).written,
    () => store.clearThrough(4),
    ...updates.slice(6).map((update) => () => store.record(update).written),
    () => store.clearThrough(9),
    () => other.clearThrough(1),
  ];
  await store.tally();
  for (const step of steps) {
    await step();
    expect(await store.tally()).toEqual(await fresh());
  }
});

// A row another store of this browser writes - another tab's, or a write this store did not make
// - is counted at the next tally: the writer tells this tab's stores of the document at once, and
// the stores of every other tab through the channel `dispatch-pending-edits`, and a store told so
// reads the document again.
test("a store counts a row another tab announces, and tells its listener", async () => {
  const artifact = artifactId();
  const store = await open(artifact, 121);
  expect((await store.tally()).count).toBe(0);
  const told = Promise.withResolvers<void>();
  const stop = store.onChangedElsewhere(() => told.resolve());
  try {
    // Another tab's write: the row put below the store, and the tab's word on the channel.
    await putOldFormRow({
      artifactId: artifact,
      at: 1,
      clientId: 122,
      seq: 1,
      update: edit(122, "x"),
    });
    const elsewhere = new BroadcastChannel("dispatch-pending-edits");
    elsewhere.postMessage({ artifactId: artifact });
    elsewhere.close();
    await told.promise;
    expect((await store.tally()).count).toBe(1);
  } finally {
    stop();
  }
});

// A row whose write the store refuses is not counted: here another store of the same client took
// the sequence number first, so the add meets a key already stored.
test("a store does not count a row whose write failed", async () => {
  const artifact = artifactId();
  const store = await open(artifact, 131);
  const twin = await open(artifact, 131);
  await store.tally();
  await twin.record(edit(131, "first")).written;
  const refused = store.record(edit(131, "second"));
  await expect(refused.written).rejects.toBeDefined();
  expect((await store.tally()).count).toBe(1);
});

// A refusal keeps a row its store refused to write in this tab's memory, parked. A store of
// IndexedDB counts this tab's kept rows there for its login as it counts its own, and none there as
// one it could send, since it restores no row from memory: the unparked row of its login that a
// store in memory left there is one to send once the next store of IndexedDB in this tab has taken
// it in.
test("a store's tally counts this tab's in-memory kept rows of its login", async () => {
  const artifact = artifactId();
  const reader = await open(artifact, 143, 0, alice);
  expect(await reader.tally()).toEqual({ count: 0, kept: 0, oldestAt: undefined });
  setSystemTime(new Date(5000));
  const byAlice = memoryPendingEdits(artifact, 141, 0, alice);
  const byBob = memoryPendingEdits(artifact, 142, 0, bob);
  opened.push(byAlice, byBob);
  const keys = [
    newFormKey(artifact, 141, byAlice.record(edit(141, "kept")).seq),
    newFormKey(artifact, 141, byAlice.record(edit(141, "sendable")).seq),
    newFormKey(artifact, 142, byBob.record(edit(142, "bob's")).seq),
  ];
  try {
    await byAlice.park([keys[0]]);
    await byBob.park([keys[2]]);
    await open(artifact, 144, 0, alice);

    expect(await reader.tally()).toEqual({ count: 1, kept: 1, oldestAt: 5000 });
  } finally {
    await discardPendingEdits(keys);
  }
});

// A clearThrough whose delete fails leaves its rows stored, and the store reads them back. A later
// clearThrough deletes from this client's first row, so its count must drop the rows the failed
// one left too, or the count keeps rows the store no longer holds.
test("a clearThrough after one whose delete failed drops every row it deletes from the count", async () => {
  const artifact = artifactId();
  const store = await open(artifact, 141);
  for (const update of edits(141, ["a", "b", "c", "d", "e", "f"])) {
    await store.record(update).written;
  }
  expect((await store.tally()).count).toBe(6);
  const original = IDBObjectStore.prototype.delete;
  const deleting = spyOn(IDBObjectStore.prototype, "delete").mockImplementationOnce(function (
    this: IDBObjectStore,
    ...args: Parameters<IDBObjectStore["delete"]>
  ) {
    const request = original.apply(this, args);
    // The delete's transaction aborts, as a refused write's does.
    this.transaction.abort();
    return request;
  });
  try {
    await expect(store.clearThrough(3)).rejects.toBeDefined();
  } finally {
    deleting.mockRestore();
  }
  expect((await store.tally()).count).toBe(6);
  await store.clearThrough(5);
  expect(await store.tally()).toEqual(await (await open(artifact, 142)).tally());
  expect((await store.tally()).count).toBe(1);
});

// A tally whose read is in flight answers for the rows that read sees and for every change asked
// for after its transaction was created: this store's own record and clear are made on its answer,
// and another store's write makes it read again.
test("a record asked for while a tally reads is counted in its answer", async () => {
  const artifact = artifactId();
  const store = await open(artifact, 151);
  const [first, second] = edits(151, ["a", "b"]);
  await store.record(first ?? new Uint8Array()).written;
  store.refresh();
  const reading = store.tally();
  const recorded = store.record(second ?? new Uint8Array());
  const answered = await reading;
  await recorded.written;
  expect(answered).toEqual(await (await open(artifact, 152)).tally());
  expect(answered.count).toBe(2);
});

test("a clear asked for while a tally reads is made in its answer", async () => {
  const artifact = artifactId();
  const store = await open(artifact, 153);
  for (const update of edits(153, ["a", "b"])) {
    await store.record(update).written;
  }
  store.refresh();
  const reading = store.tally();
  const cleared = store.clear(1);
  const answered = await reading;
  await cleared;
  expect(answered).toEqual(await (await open(artifact, 154)).tally());
  expect(answered.count).toBe(1);
});

test("another store's write while a tally reads makes the tally read again", async () => {
  const artifact = artifactId();
  const store = await open(artifact, 161);
  const other = await open(artifact, 162);
  await store.record(edit(161, "a")).written;
  store.refresh();
  const reading = store.tally();
  await other.record(edit(162, "b")).written;
  const answered = await reading;
  expect(answered).toEqual(await (await open(artifact, 163)).tally());
  expect(answered.count).toBe(2);
});

// A tab of v36.7.0 or v37.0.0 tells no tab of its writes: once the server acknowledges one of its
// rows, it deletes the row unannounced. A store whose last read counted any row of that form
// reads the document again at every tally, so such a delete lowers its count at the next one.
test("a row of v36.7.0's form deleted by its tab, which announces nothing, leaves the count at the next tally", async () => {
  const artifact = artifactId();
  await putOldFormRow({
    artifactId: artifact,
    at: 1,
    clientId: 171,
    seq: 1,
    update: edit(171, "o"),
  });
  const store = await open(artifact, 172);
  await store.record(edit(172, "n")).written;
  expect((await store.tally()).count).toBe(2);
  await deleteAsV36(artifact);
  expect(await store.tally()).toEqual(await (await open(artifact, 173)).tally());
  expect((await store.tally()).count).toBe(1);
});

// A person typing offline writes a row for each keystroke. Another store of the document - another
// tab's page - must not read every row of the document once for each of them: it is told once the
// writes in flight have settled, and its count is right at that point.
test("a burst of writes tells another store once, and leaves its count right", async () => {
  const artifact = artifactId();
  const store = await open(artifact, 181);
  const other = await open(artifact, 182);
  await other.tally();
  let told = 0;
  const stop = other.onChangedElsewhere(() => {
    told += 1;
  });
  try {
    const updates = edits(
      181,
      Array.from({ length: 8 }, (_, index) => `${index}`)
    );
    await Promise.all(updates.map((update) => store.record(update).written));
    expect(told).toBe(1);
    expect(await other.tally()).toEqual(await (await open(artifact, 183)).tally());
    expect((await other.tally()).count).toBe(8);
  } finally {
    stop();
  }
});

// A tally between a burst's writes still answers for the rows the store holds then: the follower
// lets go of its count as each write is asked for, and only the notice waits for the burst.
test("a tally taken during another store's burst counts the rows stored by then", async () => {
  const artifact = artifactId();
  const store = await open(artifact, 191);
  const other = await open(artifact, 192);
  await other.tally();
  const updates = edits(191, ["a", "b", "c"]);
  await store.record(updates[0] ?? new Uint8Array()).written;
  expect((await other.tally()).count).toBe(1);
  await Promise.all(updates.slice(1).map((update) => store.record(update).written));
  expect(await other.tally()).toEqual(await (await open(artifact, 193)).tally());
});

/** A row of the previous release's form, as its page writes it to its database: keyed by the
 *  document's id behind "\u0001", naming its count of deletes, login and document. */
function previousReleaseRow(
  artifact: string,
  clientId: number,
  seq: number,
  update: Uint8Array,
  extra: Record<string, unknown> = {}
): Record<string, unknown> {
  return {
    artifactId: newFormKey(artifact, clientId, seq)[0],
    at: 1,
    clientId,
    deletes: 0,
    document: alice.document,
    login: "alice",
    seq,
    update,
    ...extra,
  };
}

// This release's page keeps its rows in a database no build before it opens, so a reload onto the
// previous release's page never restores one; that page's own database, which this page reads,
// gains no row of this page's, the recovery row of a refusal among them, and stays at version 1.
test("this release's rows live in dispatch-pending-rows, and dispatch-pending-edits stays at version 1", async () => {
  const artifact = artifactId();
  await putPreviousReleaseRow(previousReleaseRow(artifact, 201, 1, edit(201, "earlier")));
  const store = await open(artifact, 202, 0, alice);
  await store.record(edit(202, "typed")).written;
  await store.replace({
    add: [{ kind: "recovery", update: edit(202, "recovered") }],
    park: [{ key: newFormKey(artifact, 202, 1) }],
  });

  expect(
    (await storedRowsIn(ROWS_DATABASE, artifact)).map((row) => [row.clientId, row.seq, row.kind])
  ).toEqual([
    [202, 1, undefined],
    [202, 2, "recovery"],
  ]);
  // Every row of the old database that names the document, under any key form.
  expect(
    (await allRowsIn(PREVIOUS_DATABASE))
      .filter((row) => String(row.artifactId).endsWith(artifact))
      .map((row) => [row.artifactId, row.clientId])
  ).toEqual([[newFormKey(artifact, 201, 1)[0], 201]]);
  expect(await databaseVersions()).toMatchObject({
    [PREVIOUS_DATABASE]: 1,
    [ROWS_DATABASE]: 1,
  });
});

// In the previous release's database this page changes a row only as that release's page does:
// it deletes a row the server acknowledged (`drop`, after a restore sent it) or the person
// discarded, and marks a refused row as one that parks under its own key, with no field that
// release does not write, whatever held creation.
test("in dispatch-pending-edits an acknowledged row and a discarded row are deleted and a refused row is rewritten as parked, in main's form at version 1", async () => {
  const artifact = artifactId();
  const acknowledged = previousReleaseRow(artifact, 211, 1, edit(211, "acknowledged"));
  const discarded = previousReleaseRow(artifact, 212, 1, edit(212, "discarded"));
  const refused = previousReleaseRow(artifact, 213, 1, edit(213, "refused"));
  for (const row of [acknowledged, discarded, refused]) await putPreviousReleaseRow(row);
  const store = await open(artifact, 214, 0, alice);
  expect((await store.restoreRows()).map((row) => row.key[1])).toEqual([211, 212, 213]);

  await store.drop([newFormKey(artifact, 211, 1)]);
  await discardPendingEdits([newFormKey(artifact, 212, 1)]);
  await store.replace({
    add: [{ kind: "recovery", update: edit(214, "recovered") }],
    park: [{ held: { state: "unread" }, key: newFormKey(artifact, 213, 1) }],
  });

  expect(await storedRowsIn(PREVIOUS_DATABASE, artifact)).toEqual([{ ...refused, parked: true }]);
  expect(await databaseVersions()).toMatchObject({ [PREVIOUS_DATABASE]: 1 });
  const next = await open(artifact, 215, 0, alice);
  expect((await next.restoreRows()).map((row) => row.key[1])).toEqual([214]);
});

/** The row `tests/fixtures/pending-edits-previous-release.json` holds: written once by the deployed
 *  release's `pending-edits.ts`, with the document it was typed against. */
const PREVIOUS_RELEASE = JSON.parse(
  readFileSync(new URL("./fixtures/pending-edits-previous-release.json", import.meta.url), "utf8")
) as { artifactId: string; base: string; row: Record<string, unknown> & { update: string } };

test("a row the previous release wrote to dispatch-pending-edits is sent by this release's page", async () => {
  const artifact = artifactId();
  const { row } = PREVIOUS_RELEASE;
  const update = Uint8Array.from(Buffer.from(row.update, "base64"));
  await putPreviousReleaseRow({
    ...row,
    artifactId: String(row.artifactId).replace(PREVIOUS_RELEASE.artifactId, artifact),
    update,
  });
  const server = { server: true };
  const doc = new Y.Doc();
  Y.applyUpdate(doc, Buffer.from(PREVIOUS_RELEASE.base, "base64"), server);
  const writer: RowWriter = { document: undefined, login: String(row.login) };
  const deleteCount = Number(row.deletes);
  const sent: Uint8Array[] = [];
  const sync = startPendingSync({
    artifactId: artifact,
    deleteCount,
    doc,
    onChange: () => {},
    remoteOrigin: server,
    send: (bytes) => sent.push(bytes),
    store: open(artifact, doc.clientID, deleteCount, writer),
    writer,
  });
  try {
    sync.authenticated(false);
    await sync.synced();
    expect(sent).toEqual([update]);
    expect(doc.getXmlFragment("prosemirror").toString()).toContain(
      "Saved text. Typed on the previous release."
    );
  } finally {
    sync.destroy();
  }
});
