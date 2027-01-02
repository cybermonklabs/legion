import { afterEach, expect, setSystemTime, spyOn, test } from "bun:test";
import { settled } from "@legion/test-fixtures/wait";
import { IDBObjectStore } from "fake-indexeddb";
import * as Y from "yjs";

import { createUndoHistoryConnection } from "../src/durable-undo-history";
import {
  applyKeptRows,
  discardPendingEdits,
  listKeptForInbox,
  listKeptRows,
  openPendingEdits,
  readKeptRows,
} from "../src/pending-edits";
import {
  keepInMemory,
  keepUnloadRowInMemory,
  memoryDocumentRows,
  memoryPendingEdits,
  setAsideInMemory,
} from "../src/pending-memory";
import {
  freezeUndoLater,
  readPendingUndoHistory,
  settlePendingUndo,
  UNDO_HISTORY,
  withProtectedDatabase,
  writeProtected,
} from "../src/pending-move-store";
import {
  newFormKey,
  type PendingEdits,
  type PendingKey,
  type RowWriter,
} from "../src/pending-rows";
import { failEveryTransaction } from "./failing-store";
import { withFakeIndexedDB } from "./fake-indexeddb";
import { holdWrite } from "./held-write";
import { deleteAsV36, putNewFormRow, putOldFormRow, storedRowsOf, v36Reach } from "./pending-raw";

withFakeIndexedDB();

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

function textOf(updates: readonly Uint8Array[]): string {
  const doc = new Y.Doc();
  for (const update of updates) {
    Y.applyUpdate(doc, update);
  }
  return doc.getText("t").toString();
}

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

test("queued edits share one freeze and commit its history only with the last edit in the batch", async () => {
  const artifact = artifactId();
  const doc = new Y.Doc();
  try {
    const connection = createUndoHistoryConnection({
      scope: { artifactId: artifact, tabId: "tab", login: "alice", generation: "1:0" },
    });
    let reads = 0;
    connection.port.setSnapshotReader(() => {
      reads += 1;
      return { version: 1, undo: [], redo: [] };
    });
    const store = await open(artifact, 1, 0, alice);
    const [first, second, third] = edits(1, ["first ", "second ", "third"]);
    if (!first || !second || !third) throw new Error("Expected three edits");
    const earlier = freezeUndoLater(doc, connection.pending);
    settlePendingUndo(doc);
    const prefix = freezeUndoLater(doc, connection.pending);
    const tail = freezeUndoLater(doc, connection.pending);

    await store.record(first, undefined, { undo: await earlier }).written;
    await store.record(second, undefined, { undo: await prefix }).written;
    expect((await readPendingUndoHistory(connection.pending.scope))?.revision).toBe(1);
    const beforeTail = await store.restoreRows();
    expect(textOf(beforeTail.map(({ update }) => update))).toBe("first second ");
    expect(beforeTail.map(({ undo }) => undo?.revision)).toEqual([1, 2]);
    await store.record(third, undefined, { undo: await tail }).written;

    expect(reads).toBe(2);
    expect((await readPendingUndoHistory(connection.pending.scope))?.revision).toBe(2);
    expect((await store.restoreRows()).map(({ undo }) => undo?.revision)).toEqual([1, 2, 2]);
  } finally {
    doc.destroy();
  }
});

test("an advancing checkpoint replaces only its own archive and a stale writer cannot overwrite it", async () => {
  const artifact = artifactId();
  const scope = [artifact, "tab", "alice", "1:0"] as const;
  const otherScope = [artifact, "another-tab", "alice", "1:0"] as const;
  const empty = { version: 1, undo: [], redo: [] };
  const inline = { revision: 1, history: { ...empty, deletedContent: Uint8Array.of(1) } };
  await withProtectedDatabase<void>(undefined, (database) =>
    writeProtected(database, [UNDO_HISTORY], (transaction) => {
      const records = transaction.objectStore(UNDO_HISTORY);
      records.put(inline, [...scope]);
      records.put(inline, [...otherScope]);
    })
  );
  expect(await readPendingUndoHistory(scope)).toEqual(inline);

  const earlier = await open(artifact, 91, 0, alice);
  const current = await open(artifact, 92, 0, alice);
  const next = { revision: 3, history: { ...empty, deletedContent: Uint8Array.of(3) } };
  await current.record(edit(92, "current"), undefined, { undo: { scope, frozen: next } }).written;
  await earlier.record(edit(91, "late"), undefined, {
    undo: { scope, frozen: { revision: 2, history: inline.history } },
  }).written;
  expect(await readPendingUndoHistory(scope)).toEqual(next);
  expect(await readPendingUndoHistory(otherScope)).toEqual(inline);
  expect(textOf((await current.restoreRows()).map(({ update }) => update))).toBe("latecurrent");

  const cleared = { revision: 4, history: empty };
  await current.record(edit(93, "cleared"), undefined, { undo: { scope, frozen: cleared } })
    .written;
  expect(await readPendingUndoHistory(scope)).toEqual(cleared);
  expect(await readPendingUndoHistory(otherScope)).toEqual(inline);
});

test("closing the pending store lets an invalidated tally reread both databases", async () => {
  const artifact = artifactId();
  const store = await open(artifact, 1);
  await store.record(edit(1, "words kept at close")).written;
  await store.record(edit(1, "words in protected custody"), undefined, { protect: true }).written;

  const counting = store.tally();
  store.refresh();
  store.close();

  expect(await counting).toMatchObject({ count: 2, kept: 0 });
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

test("a store reads the rows of both forms, v36.7.0's beside its own", async () => {
  const artifact = artifactId();
  await putOldFormRow({ artifactId: artifact, at: 5, clientId: 51, seq: 1, update: edit(51, "a") });
  const store = await open(artifact, 52, 0, alice);
  await store.record(edit(52, "b")).written;

  expect(await keysOf(store)).toEqual([newFormKey(artifact, 52, 1), [artifact, 51, 1]]);
  expect((await store.tally()).count).toBe(2);
});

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
  const listed = (await listKeptForInbox("bob")).documents.find(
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

  const listed = (await listKeptForInbox("alice")).documents.filter((entry) =>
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

test("a key IndexedDB holds and this tab's memory holds parked is listed once and counted as parked", async () => {
  const artifact = artifactId();
  const writer = await open(artifact, 84, 0, alice);
  const update = edit(84, "kept twice");
  await writer.record(update).written;
  const key = newFormKey(artifact, 84, 1);
  await keepInMemory(artifact, [{ key, update }], 0, alice);

  const read = await readKeptRows(artifact, "alice");
  const listed = (await listKeptForInbox("alice")).documents.find(
    (entry) => entry.artifactId === artifact
  );
  const reader = await open(artifact, 9, 0, alice);

  expect(read.map((row) => [row.key, row.parked])).toEqual([[key, true]]);
  expect(listed?.rows.map((row) => [row.key, row.parked])).toEqual([[key, true]]);
  expect(await reader.tally()).toEqual({ count: 0, kept: 1, oldestAt: undefined });
});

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
  const taken = await open(artifact, 4242, 1, alice);
  await taken.record(edit(4242, "t")).written;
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

test("applying a refused edit whose stored row another tab parked since leaves it listed once", async () => {
  const { artifact, oldKey, update } = await refusalCopyWhoseRowAnotherTabParked();
  expect((await readKeptRows(artifact, "alice")).length, "listed once before the Apply").toBe(1);

  await applyKeptRows([oldKey], { deleteCount: 1, login: "alice" });

  const read = await readKeptRows(artifact, "alice");
  expect(read.map((row) => [row.parked, row.deletes, [...row.update]])).toEqual([
    [false, 1, [...update]],
  ]);
});

test("discarding a refused edit whose stored row another tab parked since leaves nothing", async () => {
  const { artifact, oldKey } = await refusalCopyWhoseRowAnotherTabParked();
  await discardPendingEdits([oldKey]);
  expect(await readKeptRows(artifact, "alice")).toEqual([]);
});

async function whileTheStoreFails<T>(run: () => Promise<T>): Promise<T> {
  const failing = failEveryTransaction();
  const logged = spyOn(console, "error").mockImplementation(() => {});
  try {
    return await run();
  } finally {
    failing.mockRestore();
    logged.mockRestore();
  }
}

async function discardAll(artifact: string, login: string): Promise<void> {
  await discardPendingEdits((await readKeptRows(artifact, login)).map((row) => row.key));
}

test("a kept row says whether only this tab holds it", async () => {
  const artifact = artifactId();
  await (await open(artifact, 401, 0, alice)).record(edit(401, "stored")).written;
  await keepInMemory(
    artifact,
    [
      { key: newFormKey(artifact, 402, 1), update: edit(402, "its row is stored") },
      { key: newFormKey(artifact, 403, 1), unwritten: true, update: edit(403, "its write failed") },
    ],
    0,
    alice
  );
  const withNoStore = memoryPendingEdits(artifact, 404, 0, alice);
  opened.push(withNoStore);
  await withNoStore.record(edit(404, "typed with no store")).written;
  keepUnloadRowInMemory(
    {
      artifactId: artifact,
      at: 1,
      clientId: 405,
      deletes: 0,
      document: alice.document,
      login: "alice",
      update: edit(405, "kept in localStorage"),
    },
    { key: "kept", storage: { removeItem: () => {} } as unknown as Storage }
  );

  const rows = await readKeptRows(artifact, "alice");
  await discardAll(artifact, "alice");

  expect(rows.map((row) => [row.clientId, row.tabOnly])).toEqual([
    [401, false],
    [402, false],
    [403, true],
    [404, true],
    [405, false],
  ]);
});

test("each copy set aside in this tab is a parked recovery row of its own", async () => {
  const artifact = artifactId();
  const copies = [edit(411, "one copy"), edit(412, "another copy")];
  for (const copy of copies) setAsideInMemory(artifact, copy, 0, alice);

  const rows = await readKeptRows(artifact, "alice");
  await discardAll(artifact, "alice");

  expect(
    rows.map((row) => [row.kind, row.parked, row.tabOnly, row.deletes, row.login, row.document])
  ).toEqual(copies.map(() => ["recovery", true, true, 0, "alice", alice.document]));
  expect(rows.map((row) => [...row.update])).toEqual(
    expect.arrayContaining(copies.map((copy) => [...copy]))
  );
});

test("a store that opens and then fails still lists what this tab holds, for its document and for the Inbox", async () => {
  const artifact = artifactId();
  await (await open(artifact, 421, 0, alice)).record(edit(421, "stored")).written;
  const copy = edit(422, "a whole copy");
  setAsideInMemory(artifact, copy, 0, alice);

  const { inbox, ofBob, ofDocument } = await whileTheStoreFails(async () => ({
    inbox: await listKeptForInbox("alice"),
    ofBob: await listKeptRows(artifact, "bob"),
    ofDocument: await listKeptRows(artifact, "alice"),
  }));
  const working = await listKeptRows(artifact, "alice");
  await discardAll(artifact, "alice");

  expect(ofDocument.storageFailed).toBe(true);
  expect(ofDocument.rows.map((row) => [row.tabOnly, [...row.update]])).toEqual([[true, [...copy]]]);
  expect(inbox.storageFailed).toBe(true);
  expect(
    inbox.documents
      .filter((document) => document.artifactId === artifact)
      .map((document) => document.rows.map((row) => [...row.update]))
  ).toEqual([[[...copy]]]);
  expect(ofBob).toEqual({ rows: [], storageFailed: true });
  expect([working.storageFailed, working.rows.length]).toEqual([false, 2]);
});

test("a store that opens and then fails lists nothing and says that it failed where this tab holds nothing", async () => {
  const artifact = artifactId();
  for (const document of (await listKeptForInbox("carol")).documents) {
    await discardPendingEdits(document.rows.map((row) => row.key));
  }
  await (await open(artifact, 431, 0, { document: undefined, login: "carol" })).record(
    edit(431, "stored")
  ).written;

  await whileTheStoreFails(async () => {
    expect(await listKeptRows(artifact, "carol")).toEqual({ rows: [], storageFailed: true });
    expect(await listKeptForInbox("carol")).toEqual({ documents: [], storageFailed: true });
  });
});

test("while a store that opened fails, the read that a page trusts for what is stored rejects", async () => {
  const artifact = artifactId();
  setAsideInMemory(artifact, edit(441, "a whole copy"), 0, alice);
  try {
    await whileTheStoreFails(async () => {
      await expect(readKeptRows(artifact, "alice")).rejects.toMatchObject({ name: "UnknownError" });
    });
  } finally {
    await discardAll(artifact, "alice");
  }
});

test("while a store that opened fails, Discard removes a copy set aside in this tab and a refused edit whose own write failed", async () => {
  const artifact = artifactId();
  setAsideInMemory(artifact, edit(451, "a whole copy"), 0, alice);
  await keepInMemory(
    artifact,
    [{ key: newFormKey(artifact, 452, 1), unwritten: true, update: edit(452, "refused") }],
    0,
    alice
  );
  const keys = memoryDocumentRows(artifact).map(
    (row): PendingKey => [row.artifactId, row.clientId, row.seq]
  );
  expect(keys).toHaveLength(2);

  await whileTheStoreFails(() => discardPendingEdits(keys));

  expect(await readKeptRows(artifact, "alice")).toEqual([]);
});

test("where the store does not open, Discard removes a refused edit whose own write failed and keeps the copy of a stored one", async () => {
  const artifact = artifactId();
  const unwritten = newFormKey(artifact, 461, 1);
  const stored = newFormKey(artifact, 462, 1);
  await keepInMemory(
    artifact,
    [
      { key: unwritten, unwritten: true, update: edit(461, "never stored") },
      { key: stored, update: edit(462, "stored") },
    ],
    0,
    alice
  );
  const logged = spyOn(console, "error").mockImplementation(() => {});
  const refusing = spyOn(Object.getPrototypeOf(indexedDB) as IDBFactory, "open").mockImplementation(
    () => {
      throw new DOMException("The backing store failed.", "UnknownError");
    }
  );
  try {
    await discardPendingEdits([unwritten]);
    await expect(discardPendingEdits([stored])).rejects.toBeDefined();
  } finally {
    refusing.mockRestore();
    logged.mockRestore();
  }

  const left = await readKeptRows(artifact, "alice");
  await discardAll(artifact, "alice");
  expect(left.map((row) => row.key)).toEqual([stored]);
});

test("while a store that opened fails, a Discard that names a stored row removes nothing", async () => {
  const artifact = artifactId();
  const writer = await open(artifact, 471, 0, alice);
  await writer.record(edit(471, "stored")).written;
  const copied = edit(471, "stored, and refused");
  await writer.record(copied).written;
  await keepInMemory(artifact, [{ key: newFormKey(artifact, 471, 2), update: copied }], 0, alice);
  setAsideInMemory(artifact, edit(472, "a whole copy"), 0, alice);
  const before = await readKeptRows(artifact, "alice");
  const [stored, refused, copy] = before.sort(
    (left, right) => Number(left.tabOnly) - Number(right.tabOnly) || left.seq - right.seq
  );
  if (stored === undefined || refused === undefined || copy === undefined) {
    throw new Error("three rows");
  }

  await whileTheStoreFails(async () => {
    for (const keys of [[stored.key], [refused.key], [copy.key, stored.key]]) {
      await expect(discardPendingEdits(keys)).rejects.toMatchObject({ name: "UnknownError" });
    }
  });

  const after = await readKeptRows(artifact, "alice");
  await discardAll(artifact, "alice");
  expect(after).toHaveLength(3);
  expect(copy.tabOnly).toBe(true);
});

test("applying a refused edit whose own write failed leaves one new stored row and no copy in this tab", async () => {
  const artifact = artifactId();
  const update = edit(481, "never stored");
  const key = newFormKey(artifact, 481, 1);
  await keepInMemory(artifact, [{ key, unwritten: true, update }], 0, alice);

  await applyKeptRows([key], { deleteCount: 1, login: "alice" });

  expect(memoryDocumentRows(artifact)).toEqual([]);
  const rows = await readKeptRows(artifact, "alice");
  expect(rows.map((row) => [row.parked, row.tabOnly, row.deletes, [...row.update]])).toEqual([
    [false, false, 1, [...update]],
  ]);
});

test("a record whose key another tab took is written above it, never dropped", async () => {
  const artifact = artifactId();
  const writer = await open(artifact, 211, 0, alice);
  await writer.record(edit(211, "a")).written;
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

test("a retried write cannot put a later edit's row below the row of an earlier one", async () => {
  const artifact = artifactId();
  const writer = await open(artifact, 311, 0, alice);
  await putNewFormRow({
    artifactId: artifact,
    at: 1,
    clientId: 311,
    seq: 1,
    update: edit(311, "another tab"),
  });
  const first = edit(311, "typed first");
  const second = edit(311, "typed second");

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
    await held.reached("the refused row");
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

test("a store counts a row another tab announces, and tells its listener", async () => {
  const artifact = artifactId();
  const store = await open(artifact, 121);
  expect((await store.tally()).count).toBe(0);
  const told = Promise.withResolvers<void>();
  const stop = store.onChangedElsewhere(() => told.resolve());
  try {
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
    await settled("the store telling its listener of the row another tab announced", told.promise);
    expect((await store.tally()).count).toBe(1);
  } finally {
    stop();
  }
});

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
