import { afterEach, expect, setSystemTime, spyOn, test } from "bun:test";
import { IDBObjectStore } from "fake-indexeddb";
import * as Y from "yjs";

import {
  applyKeptRows,
  discardPendingEdits,
  listKeptDocuments,
  openPendingEdits,
  readKeptRows,
} from "../src/pending-edits";
import { keepInMemory, memoryPendingEdits } from "../src/pending-memory";
import {
  newFormKey,
  type PendingEdits,
  type PendingKey,
  type RowWriter,
} from "../src/pending-rows";
import { withFakeIndexedDB } from "./fake-indexeddb";
import { holdWrite } from "./held-write";
import { deleteAsV36, putNewFormRow, putOldFormRow, storedRowsOf, v36Reach } from "./pending-raw";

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

// The same database at the same version holds both forms, and a store reads both: the rows of
// v36.7.0's tabs, which carry no count, no login and no name, are restored and counted for
// whoever is signed in, beside the rows of this build.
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
  expect((await readKeptRows(artifact, "bob")).map((row) => row.clientId)).toEqual([72, 73]);
  const listed = (await listKeptDocuments("bob")).find((entry) => entry.artifactId === artifact);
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

  const listed = (await listKeptDocuments("alice")).filter((entry) =>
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
  await keepInMemory(artifact, [{ key, update }], 0, alice);

  const read = await readKeptRows(artifact, "alice");
  const listed = (await listKeptDocuments("alice")).find((entry) => entry.artifactId === artifact);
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
  await keepInMemory(artifact, [{ key, update }], 0, alice);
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
  await keepInMemory(artifact, [{ key, update }], 0, alice);

  const read = await readKeptRows(artifact, bob.login);
  const reader = await open(artifact, 9, 0, bob);

  expect(read.map((row) => [row.key, row.parked])).toEqual([[key, true]]);
  expect(await reader.tally()).toEqual({ count: 0, kept: 1, oldestAt: undefined });
});

// A new-form key deletes only its row, and an old-form key that holds a row deletes only that row:
// two rows of one client and seq under the two forms are two entries.
test("discarding deletes exactly the keys it is given, in either form", async () => {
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

// Apply to this document saves an entry's rows again as new rows at the document's current count,
// which a page of the document at that count restores and sends, and deletes the source rows in
// the transaction that stores the new ones: a source goes only once its new row is stored.
test("applying kept rows saves them again, in order, as one new client's rows at the current count for the reader, and deletes them", async () => {
  const artifact = artifactId();
  const before = await open(artifact, 111, 0, alice);
  const typed = edits(111, ["a", "b"]);
  for (const update of typed) {
    await before.record(update).written;
  }
  const oldUpdate = edit(112, "o");
  await putOldFormRow({ artifactId: artifact, at: 5, clientId: 112, seq: 1, update: oldUpdate });
  const atCurrentCount = await open(artifact, 9, 1, alice);
  expect(await atCurrentCount.restoreRows()).toEqual([]);
  const sourceTimes = (await storedRowsOf(artifact)).map((row) => row.at);

  await applyKeptRows(
    [newFormKey(artifact, 111, 1), newFormKey(artifact, 111, 2), [artifact, 112, 1]],
    { deleteCount: 1, login: "alice" }
  );

  const stored = await storedRowsOf(artifact);
  expect(new Set(stored.map((row) => row.clientId)).size).toBe(1);
  expect(stored.map((row) => [row.clientId === 111, row.seq, row.deletes, row.login])).toEqual([
    [false, 1, 1, "alice"],
    [false, 2, 1, "alice"],
    [false, 3, 1, "alice"],
  ]);
  expect(stored.map((row) => [row.document, row.at])).toEqual([
    [alice.document, sourceTimes[0]],
    [alice.document, sourceTimes[1]],
    [undefined, 5],
  ]);
  const reader = await open(artifact, 10, 1, alice);
  expect((await reader.restoreRows()).map((row) => row.update)).toEqual([...typed, oldUpdate]);
});

// A recovery row - the document a page held when the server refused one of its updates, less the
// refused content - stays one through Apply, as an ordinary row stays ordinary: a restore applies
// the new copy first, under its own origin, and sends the change it makes, as it does the source.
test("applying kept rows keeps each row's kind, a recovery row's among them", async () => {
  const artifact = artifactId();
  const before = await open(artifact, 113, 0, alice);
  const [typed, recovery] = edits(113, ["a", "b"]);
  if (typed === undefined || recovery === undefined)
    throw new Error("two inserts emit two updates");
  await before.record(typed).written;
  await before.replace({ add: [{ kind: "recovery", update: recovery }], park: [] });

  await applyKeptRows([newFormKey(artifact, 113, 1), newFormKey(artifact, 113, 2)], {
    deleteCount: 1,
    login: "alice",
  });

  const reader = await open(artifact, 10, 1, alice);
  expect((await reader.restoreRows()).map((row) => [row.kind, [...row.update]])).toEqual([
    [undefined, [...typed]],
    ["recovery", [...recovery]],
  ]);
});

test("applying kept rows deletes no row where the store refuses one of the new rows", async () => {
  const artifact = artifactId();
  const writer = await open(artifact, 121, 0, alice);
  await writer.record(edit(121, "a")).written;
  // A row already holds the first key the new client would write, so its add fails and the
  // transaction, the source's delete with it, aborts.
  const taken = await open(artifact, 4242, 1, alice);
  await taken.record(edit(4242, "t")).written;
  // Replaced through its descriptor and put back the same way, as tests/uuid.test.ts does: bun's
  // spyOn leaves crypto.getRandomValues unconfigurable once restored, so a later file of the same
  // run could not replace it again.
  const own = Object.getOwnPropertyDescriptor(crypto, "getRandomValues");
  Object.defineProperty(crypto, "getRandomValues", {
    configurable: true,
    value: <T>(array: T): T => {
      (array as unknown as Uint32Array).fill(4242);
      return array;
    },
    writable: true,
  });

  try {
    await expect(
      applyKeptRows([newFormKey(artifact, 121, 1)], { deleteCount: 1, login: "alice" })
    ).rejects.toMatchObject({ name: "ConstraintError" });
  } finally {
    if (own === undefined) Reflect.deleteProperty(crypto, "getRandomValues");
    else Object.defineProperty(crypto, "getRandomValues", own);
  }

  expect((await storedRowsOf(artifact)).map((row) => [row.clientId, row.seq, row.deletes])).toEqual(
    [
      [121, 1, 0],
      [4242, 1, 1],
    ]
  );
});

// A refusal on a store it could not read keeps each refused edit in this tab's memory, parked, and
// IndexedDB may still hold the edit's row (`keepInMemory`): the kept rows list it once, and Apply
// is offered on it as on any parked row. Apply copies the stored row, as it copies any, and once
// IndexedDB holds the copy the memory copy goes too: the edit is then one new row, not a new row
// beside a parked copy that lists it again, and no copy of it is left in memory.
test("applying a refused edit this tab keeps in memory and IndexedDB holds leaves one new row and no memory copy", async () => {
  const artifact = artifactId();
  const writer = await open(artifact, 131, 0, alice);
  const update = edit(131, "kept twice");
  await writer.record(update).written;
  const key = newFormKey(artifact, 131, 1);
  await keepInMemory(artifact, [{ key, update }], 0, alice);

  await applyKeptRows([key], { deleteCount: 1, login: "alice" });

  const read = await readKeptRows(artifact, "alice");
  expect(
    read.map((row) => [row.clientId === 131, row.parked, row.deletes, [...row.update]])
  ).toEqual([[false, false, 1, [...update]]]);
  const reader = await open(artifact, 10, 1, alice);
  expect((await reader.restoreRows()).map((row) => [...row.update])).toEqual([[...update]]);
});

// A refused edit whose own write the store refused is in no row: the refusal keeps it only in this
// tab's memory (`keepInMemory`). Apply on a page whose browser opens IndexedDB stores its new copy
// there, where the page's restore reads it, and the memory copy goes once that copy is stored.
test("applying a refused edit this tab keeps only in memory stores its copy in IndexedDB and drops the memory copy", async () => {
  const artifact = artifactId();
  const update = edit(132, "never stored");
  const key = newFormKey(artifact, 132, 1);
  await keepInMemory(artifact, [{ key, update }], 0, alice);

  await applyKeptRows([key], { deleteCount: 1, login: "alice" });

  const stored = await storedRowsOf(artifact);
  expect(
    stored.map((row) => [row.clientId === 132, row.deletes, [...(row.update as Uint8Array)]])
  ).toEqual([[false, 1, [...update]]]);
  expect((await readKeptRows(artifact, "alice")).map((row) => row.parked)).toEqual([false]);
  const reader = await open(artifact, 10, 1, alice);
  expect((await reader.restoreRows()).map((row) => [...row.update])).toEqual([[...update]]);
});

/** A v36.7.0 row a refusal of this tab could not park, so it keeps a parked copy in memory under
 *  the row's old-form key; another tab's refusal then parks the stored row, which moves it to the
 *  new form under the same client and seq. */
async function refusalCopyWhoseRowAnotherTabParked(): Promise<{
  artifact: string;
  oldKey: PendingKey;
  update: Uint8Array;
}> {
  const artifact = artifactId();
  const update = edit(201, "kept in the old form");
  await putOldFormRow({ artifactId: artifact, at: 1, clientId: 201, seq: 1, update });
  const oldKey: PendingKey = [artifact, 201, 1];
  await keepInMemory(artifact, [{ key: oldKey, update }], 0, alice);
  const otherTab = await open(artifact, 9, 0, alice);
  await otherTab.park([oldKey]);
  otherTab.close();
  return { artifact, oldKey, update };
}

// Apply, like Discard, reads both key forms: a park moves a row of the old form to the new form,
// maybe after the key was read, so the old key that holds no row applies the new-form row of its
// edit, and the memory copy goes with it. The edit is then one new row, listed once.
test("applying a refused edit whose stored row another tab parked since leaves it listed once", async () => {
  const { artifact, oldKey, update } = await refusalCopyWhoseRowAnotherTabParked();
  expect((await readKeptRows(artifact, "alice")).length, "listed once before the Apply").toBe(1);

  await applyKeptRows([oldKey], { deleteCount: 1, login: "alice" });

  const read = await readKeptRows(artifact, "alice");
  expect(read.map((row) => [row.parked, row.deletes, [...row.update]])).toEqual([
    [false, 1, [...update]],
  ]);
});

// The control of the row above: Discard of the same key, which reads both key forms, leaves
// nothing.
test("discarding a refused edit whose stored row another tab parked since leaves nothing", async () => {
  const { artifact, oldKey } = await refusalCopyWhoseRowAnotherTabParked();
  await discardPendingEdits([oldKey]);
  expect(await readKeptRows(artifact, "alice")).toEqual([]);
});

// A tab the back-forward cache brings back holds its store open, with the last row number it read
// when it opened. Another tab wrote rows of the same client while it was away - a move of the
// input a going page kept (`./unload-fallback.ts`) writes them under the going tab's client - so
// the number this store takes next is a key that tab already took. The row is the person's
// typing: the store reads the client's last number again and writes the row above it, and the
// number its write answers is the number the row holds.
test("a record whose key another tab took is written above it, never dropped", async () => {
  const artifact = artifactId();
  const writer = await open(artifact, 211, 0, alice);
  await writer.record(edit(211, "a")).written;
  // The other tab's rows, written straight to the store under the same client: this store knows
  // nothing of them, and its next number is one of theirs.
  await putNewFormRow({
    artifactId: artifact,
    at: 2,
    clientId: 211,
    seq: 2,
    update: edit(211, "b"),
  });
  await putNewFormRow({
    artifactId: artifact,
    at: 3,
    clientId: 211,
    seq: 3,
    update: edit(211, "c"),
  });
  const typed = edit(211, "typed here");

  const seq = await writer.record(typed).written;

  expect(seq, "the row holds the number above the keys the other tab took").toBe(4);
  const stored = await storedRowsOf(artifact);
  expect(stored.map((each) => [each.seq, [...(each.update as Uint8Array)]])).toEqual([
    [1, [...edit(211, "a")]],
    [2, [...edit(211, "b")]],
    [3, [...edit(211, "c")]],
    [4, [...typed]],
  ]);
});

// A person types two edits, and the first's key is one another tab took. The store writes that
// row above the key, and the second edit's row must still come after it: a restore replays this
// client's rows in the order their numbers give, and an edit replayed before the one it was typed
// after parks and is never sent (`./pending-sync.ts`).
test("a retried write cannot put a later edit's row below the row of an earlier one", async () => {
  const artifact = artifactId();
  const writer = await open(artifact, 311, 0, alice);
  // The other tab holds the key this store takes first, as a tab back from the back-forward cache
  // does: the first record below retries above it.
  await putNewFormRow({
    artifactId: artifact,
    at: 1,
    clientId: 311,
    seq: 1,
    update: edit(311, "another tab"),
  });
  const first = edit(311, "typed first");
  const second = edit(311, "typed second");

  // Typed one after the other, with no wait between them, as a person types them.
  const firstWrite = writer.record(first).written;
  const secondWrite = writer.record(second).written;
  const [firstSeq, secondSeq] = await Promise.all([firstWrite, secondWrite]);

  expect(secondSeq, "the second edit's row is above the first's").toBeGreaterThan(firstSeq);
  const stored = await storedRowsOf(artifact);
  expect(
    stored.map((each) => [...(each.update as Uint8Array)]),
    "the rows of this client are in the order they were typed"
  ).toEqual([[...edit(311, "another tab")], [...first], [...second]]);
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

// A row whose write is still in flight is held by no store, so the tally counts it only once its
// write commits. A write the store refuses - the browser's quota, say - leaves the count as it was,
// kept in memory with no read of the rows.
test("the tally counts a row once its write commits, and a refused write leaves the count as it was", async () => {
  const artifact = artifactId();
  const store = await open(artifact, 102);
  const [first, refused] = edits(102, ["a", "b"]);
  if (first === undefined || refused === undefined) throw new Error("two edits");
  const held = holdWrite((row) => row.update === refused);
  const getAll = spyOn(IDBObjectStore.prototype, "getAll");
  try {
    await store.record(first).written;
    expect(await store.tally()).toMatchObject({ count: 1, kept: 0 });
    const reads = getAll.mock.calls.length;

    const written = store.record(refused).written.then(
      () => "stored",
      () => "refused"
    );
    await held.running;
    expect(await store.tally(), "while the write is in flight").toMatchObject({ count: 1 });
    held.refuse();

    expect(await written).toBe("refused");
    expect(await store.tally(), "after the refusal").toMatchObject({ count: 1, kept: 0 });
    expect(getAll.mock.calls.length, "the refusal read no row").toBe(reads);
    expect(await storedRowsOf(artifact)).toHaveLength(1);
  } finally {
    getAll.mockRestore();
    held.restore();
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

// A row whose write the store refuses is not counted: here the browser refuses the add itself - a
// quota it will not grow - which no number of tries can place. A key another tab took is not such
// a refusal: the store writes the row above it (see "a record whose key another tab took").
test("a store does not count a row whose write failed", async () => {
  const artifact = artifactId();
  const store = await open(artifact, 131);
  const twin = await open(artifact, 131);
  await store.tally();
  await twin.record(edit(131, "first")).written;
  const add = spyOn(IDBObjectStore.prototype, "add").mockImplementation(() => {
    throw new DOMException("The quota has been exceeded.", "QuotaExceededError");
  });
  try {
    const refused = store.record(edit(131, "second"));
    await expect(refused.written).rejects.toBeDefined();
  } finally {
    add.mockRestore();
  }
  expect((await store.tally()).count).toBe(1);
});

// A refusal keeps a row its store refused to write in this tab's memory, parked. A store of
// IndexedDB counts this tab's kept rows there for its login as it counts its own, and none it could
// send, since it restores no row from memory.
test("a store's tally counts this tab's in-memory kept rows of its login", async () => {
  const artifact = artifactId();
  const reader = await open(artifact, 143, 0, alice);
  expect(await reader.tally()).toEqual({ count: 0, kept: 0, oldestAt: undefined });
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

    expect(await reader.tally()).toEqual({ count: 0, kept: 1, oldestAt: undefined });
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
// for after its transaction was created: this store's own clear is made on its answer, its own
// record once the record's write commits, and another store's write makes it read again.
test("a record asked for while a tally reads is counted once its write commits, and once only", async () => {
  const artifact = artifactId();
  const store = await open(artifact, 151);
  const [first, second] = edits(151, ["a", "b"]);
  await store.record(first ?? new Uint8Array()).written;
  store.refresh();
  const reading = store.tally();
  const recorded = store.record(second ?? new Uint8Array());
  expect((await reading).count, "the row is not counted before its write commits").toBe(1);
  await recorded.written;
  const counted = await store.tally();
  expect(counted).toEqual(await (await open(artifact, 152)).tally());
  expect(counted.count).toBe(2);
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
