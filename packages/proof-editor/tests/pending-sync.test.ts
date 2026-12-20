/**
 * The pending-edit store's sync (`../src/pending-sync.ts`), driven frame by frame over a real
 * IndexedDB store of fake-indexeddb: what it records, what an acknowledgement clears, and what a
 * read-only or writable admission restores or drops. Dispatch's
 * `web/src/features/doc/pending-sync.test.ts` holds the rows that need the web app: the transport
 * as the page loads it, the page's editor, and the page's wait for its edits to reach the server.
 */

import { afterEach, expect, setSystemTime, spyOn, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { IDBObjectStore } from "fake-indexeddb";
import { createDecoder, readVarUint } from "lib0/decoding";
import { ySyncPluginKey } from "y-prosemirror";
import * as Y from "yjs";

import { heldBlockIds } from "../src/held-blocks";
import {
  discardPendingEdits,
  keepRecoveryInMemory,
  listKeptDocuments,
  newFormKey,
  type PendingEdits,
  type PendingKey,
  type RowWriter,
  readKeptRows,
} from "../src/pending-edits";
import {
  type PendingState,
  type PendingSync,
  type RefusalOutcome,
  startPendingSync,
  type TripOutcome,
} from "../src/pending-sync";
import { readField } from "../src/sync-wire";
import { creatorBlockSchema, readerBlockSchema, widenedYDoc } from "./content-shapes-fixture";
import { withFakeIndexedDB } from "./fake-indexeddb";
import {
  appendBlock,
  appendParagraph,
  artifactId,
  browserDoc,
  carries,
  changeOf,
  closeStores,
  destroySyncs,
  frame,
  NAME,
  noHeldBlocks,
  paragraphText,
  rowsOf,
  type Scripted,
  SERVER,
  savedChanges,
  savedEdit,
  savedOldFormChanges,
  scripted,
  serverWith,
  serverWithHeading,
  sortedKeys,
  stampHeadingId,
  storedRow,
  storeFor,
  syncStatusFrame,
  syncStep1Frame,
  syncStep2Frame,
  typeInto,
  typeParagraph,
  updateFrame,
} from "./pending-fixture";
import { deleteStoredRowsOf, putOldFormRow, storedRowsOf, v36Reach } from "./pending-raw";

withFakeIndexedDB();

const cleanups: (() => void)[] = [];
afterEach(() => {
  for (const cleanup of cleanups.splice(0)) {
    cleanup();
  }
  destroySyncs();
  closeStores();
});

// A row that pins the clock (`setSystemTime`) and is ended by the command's guard never reaches
// its own `finally`, so the real clock comes back here too, before the next row.
afterEach(() => {
  setSystemTime();
});

/** Keeps `console.error` quiet for the rest of the row, for a row whose code logs on purpose. */
function quietConsoleError() {
  return spyOn(console, "error").mockImplementation(() => {});
}

/** Waits until `assertion` passes, and fails with its own error once the row's deadline passes:
 *  what Testing Library's `waitFor` does for the web app's suites. */
async function eventually(what: string, assertion: () => unknown): Promise<void> {
  const passes = async () => {
    try {
      await assertion();
      return true;
    } catch {
      return false;
    }
  };
  try {
    await until(what, passes);
  } catch (error) {
    await assertion();
    throw error;
  }
}

/** Takes an admission whose socket has synced and authenticated, as the transport hands it over. */
async function admit(sync: PendingSync, readOnly: boolean): Promise<void> {
  sync.authenticated(readOnly);
  await sync.synced();
}

/** Keys in the order of their clients, so a row can name keys whose client ids are random. */
function byClient(keys: readonly (PendingKey | undefined)[]): (PendingKey | undefined)[] {
  return [...keys].sort((left, right) => (left?.[1] ?? 0) - (right?.[1] ?? 0));
}

test("a local edit is recorded, and an acknowledgement of its frame clears that row only", async () => {
  const { artifact, doc, sync, type } = await scripted();
  sync.socketOpened();
  const first = type("first");
  const second = type(" second");
  sync.frameWritten(updateFrame(first));
  sync.frameWritten(updateFrame(second));

  await sync.frameReceived(syncStatusFrame(true));

  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 2)]);
});

// Each row's `destroySyncs` ends the sync `scripted` started: one it missed would go on storing
// the edits made to its document after the row.
test("destroySyncs ends the sync scripted started, which stores no edit made after it", async () => {
  const { artifact, doc, type } = await scripted();
  type("Before the end.");
  await eventually("the sync stores the edit made before the end", async () => {
    expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 1)]);
  });
  destroySyncs();
  type(" After it.");
  // IndexedDB writes a document's rows in the order their transactions began, so a row another
  // client stores now lands after any row the edit began.
  const later = await storedRow(
    artifact,
    7001,
    changeOf(browserDoc(7001, doc), (each) => typeInto(each, " Another tab's."))
  );
  expect(sortedKeys(await rowsOf(artifact))).toEqual(
    sortedKeys([newFormKey(artifact, doc.clientID, 1), later])
  );
});

// What the document's indicator times the room's acknowledgement from (Dispatch's
// `ConnectionDot`): the oldest edit still held, so the acknowledgement of that edit moves the time
// on to the next one, though a newer edit is still held, and a report that holds none names no
// time.
test("a report names when its oldest held edit was recorded, and moves it on once that edit is acknowledged", async () => {
  const { states, sync, type } = await scripted();
  sync.socketOpened();
  // The clock is held at a moment of each edit's own while it is recorded.
  const typedAt = Date.UTC(2026, 10, 14, 15, 30, 12, 345);
  let first: Uint8Array;
  let second: Uint8Array;
  try {
    setSystemTime(typedAt);
    first = type("first");
    await eventually("the report of one held edit", () => expect(states.at(-1)?.count).toBe(1));
    setSystemTime(typedAt + 1_000);
    second = type(" second");
    await eventually("the report of two held edits", () => expect(states.at(-1)?.count).toBe(2));
  } finally {
    setSystemTime();
  }
  expect(states.at(-1)).toEqual({
    count: 2,
    oldestAt: typedAt,
    readOnly: false,
    kept: 0,
    stored: true,
  });
  sync.frameWritten(updateFrame(first));
  sync.frameWritten(updateFrame(second));

  await sync.frameReceived(syncStatusFrame(true));
  await eventually("the report of the second edit alone", () =>
    expect(states.at(-1)).toEqual({
      count: 1,
      oldestAt: typedAt + 1_000,
      readOnly: false,
      kept: 0,
      stored: true,
    })
  );

  await sync.frameReceived(syncStatusFrame(true));
  await eventually("the report of no held edit", () =>
    expect(states.at(-1)).toStrictEqual({
      count: 0,
      readOnly: false,
      kept: 0,
      stored: true,
    })
  );
});

test("an update that changes only attributes the editor derives is stored only ahead of a person's edit", async () => {
  const server = new Y.Doc();
  server.clientID = 100;
  const heading = new Y.XmlElement("heading");
  heading.setAttribute("level", "2");
  const list = new Y.XmlElement("ordered_list");
  list.insert(0, [new Y.XmlElement("list_item")]);
  server.getXmlFragment("prosemirror").insert(0, [heading, list]);
  const { artifact, doc, states, sync } = await scripted(
    artifactId(),
    Y.encodeStateAsUpdate(server)
  );
  await admit(sync, false);
  const [loadedHeading, loadedList] = doc.getXmlFragment("prosemirror").toArray();
  const item = loadedList instanceof Y.XmlElement ? loadedList.get(0) : undefined;
  if (!(loadedHeading instanceof Y.XmlElement && item instanceof Y.XmlElement)) {
    throw new Error("the document holds a heading and an ordered list item");
  }

  // The editor stamps the heading's id and labels the ordered list's item: nothing is stored.
  doc.transact(() => {
    loadedHeading.setAttribute("id", "plan");
    item.setAttribute("label", "1.");
    item.setAttribute("listType", "ordered");
  });
  expect(await rowsOf(artifact)).toEqual([]);
  expect(states.every((state) => state.count === 0)).toBe(true);

  // A heading's level is a person's choice: its change is stored, after the update it builds on.
  loadedHeading.setAttribute("level", "3");
  await eventually("the person's edit stored after the derived update", async () =>
    expect(await rowsOf(artifact)).toEqual(
      [1, 2].map((seq): PendingKey => newFormKey(artifact, doc.clientID, seq))
    )
  );
});

for (const queued of [0, 1, 3]) {
  test(`a reconnect with ${queued} queued updates clears each row only once its own frame is acknowledged`, async () => {
    const { artifact, doc, sync, type } = await scripted();
    // An edit written on a socket that then dropped: its acknowledgement never comes.
    sync.socketOpened();
    sync.frameWritten(updateFrame(type("lost")));
    // Edits typed while the socket is down wait in the websocket's queue, which flushes at the
    // next socket's first server frame, ahead of the provider's reply to the server's SyncStep1.
    const waiting = Array.from({ length: queued }, (_, index) => type(` queued ${index}`));
    sync.socketOpened();
    for (const update of waiting) {
      sync.frameWritten(updateFrame(update));
    }
    sync.frameWritten(syncStep2Frame(Y.encodeStateAsUpdate(doc)));

    const remaining = Array.from({ length: queued }, (_, index) => index + 2);
    for (let index = 0; index < queued; index += 1) {
      await sync.frameReceived(syncStatusFrame(true));
      remaining.shift();
      expect(await rowsOf(artifact)).toEqual(
        [1, ...remaining].map((seq): PendingKey => newFormKey(artifact, doc.clientID, seq))
      );
    }
    // The SyncStep2 carried the edit the dropped socket never confirmed.
    await sync.frameReceived(syncStatusFrame(true));
    expect(await rowsOf(artifact)).toEqual([]);
  });
}

test("an acknowledgement of 0 clears nothing", async () => {
  const { artifact, doc, sync, type } = await scripted();
  sync.socketOpened();
  sync.frameWritten(updateFrame(type("refused")));
  sync.frameWritten(syncStep2Frame(Y.encodeStateAsUpdate(doc)));

  await sync.frameReceived(syncStatusFrame(false));
  await sync.frameReceived(syncStatusFrame(false));

  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 1)]);
});

test("a SyncStatus frame that ends before its flag consumes no sent frame", async () => {
  const logged = quietConsoleError();
  try {
    const { artifact, sync, type } = await scripted();
    sync.socketOpened();
    sync.frameWritten(updateFrame(type("kept")));

    await sync.frameReceived(frame(NAME, [8]));
    await sync.frameReceived(syncStatusFrame(true));

    expect(await rowsOf(artifact)).toEqual([]);
    expect(logged).toHaveBeenCalledTimes(1);
  } finally {
    logged.mockRestore();
  }
});

test("an Update frame whose length overruns the frame is refused, not read past its end", async () => {
  const logged = quietConsoleError();
  try {
    const { artifact, sync, type } = await scripted();
    sync.socketOpened();
    const whole = updateFrame(type("kept"));
    // The frame cut two bytes short, handed over as a view into a larger buffer whose bytes past
    // the cut are not the update's: its length prefix still claims the whole update.
    const cut = whole.subarray(0, whole.length - 2);
    const backing = new Uint8Array(whole.length + 16);
    backing.set(cut);
    sync.frameWritten(backing.subarray(0, cut.length));
    sync.frameWritten(whole);

    await sync.frameReceived(syncStatusFrame(true));

    expect(await rowsOf(artifact)).toEqual([]);
    expect(logged).toHaveBeenCalledTimes(1);
  } finally {
    logged.mockRestore();
  }
});

test("a read-only first sync applies nothing and keeps the saved edits", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  await savedEdit(artifact, server, " saved");
  const { doc, states, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));
  const before = Y.encodeStateVector(doc);

  await admit(sync, true);

  expect(paragraphText(doc).toString()).toBe("shared");
  expect(Y.encodeStateVector(doc)).toEqual(before);
  expect((await rowsOf(artifact)).length).toBe(1);
  expect(states.at(-1)).toEqual({
    count: 1,
    oldestAt: expect.any(Number),
    readOnly: true,
    kept: 0,
    stored: true,
  });
});

test("a read-only admission stores none of the editor's own updates", async () => {
  const server = serverWithHeading(100);
  const { artifact, doc, states, sync } = await scripted(
    artifactId(),
    Y.encodeStateAsUpdate(server)
  );
  await admit(sync, true);

  // The editor of a read-only document takes no typing, yet stamps each heading's id on load.
  stampHeadingId(doc);

  expect(await rowsOf(artifact)).toEqual([]);
  expect(states.at(-1)).toEqual({
    count: 0,
    readOnly: true,
    kept: 0,
    stored: true,
  });
});

// What a read-only page's editor derives on load can leave a row an earlier read-only load stored
// changing nothing. The page drops it no more: only Discard removes a row a page cannot send.
test("a read-only admission keeps a saved row its editor's own derived updates leave changing nothing", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  // An earlier read-only load stored its editor's heading-id stamp as though it were an edit.
  const [stamp] = await savedChanges(artifact, server, stampHeadingId);
  // A person typed a paragraph while the document was writable, and it never reached the server.
  const [typed] = await savedChanges(artifact, server, typeParagraph);
  const { doc, states, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));
  // This load's editor derives the same stamp before its admission is known.
  stampHeadingId(doc);

  await admit(sync, true);

  expect(byClient(await rowsOf(artifact))).toEqual(byClient([stamp?.key, typed?.key]));
  expect(states.at(-1)).toEqual({
    count: 2,
    kept: 0,
    oldestAt: expect.any(Number),
    readOnly: true,
    stored: true,
  });
});

// A local update the editor makes while read-only, derived or other, judges no row: the page
// neither reads the rows to judge them nor drops one. One IndexedDB round trip through another
// store runs after every microtask such an update queued, so a judging it started has begun.
test("a local update a read-only page's editor makes judges and drops no saved row, and a later writable load restores them", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  const saved = await savedChanges(artifact, server, stampHeadingId, typeParagraph);
  let judged = 0;
  const { doc, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server), (store) => ({
    ...store,
    async restoreRows() {
      judged += 1;
      return store.restoreRows();
    },
  }));
  await admit(sync, true);

  stampHeadingId(doc);
  typeParagraph(doc);
  await (await storeFor(artifact, -2)).tally();

  expect(judged).toBe(0);
  expect(await rowsOf(artifact)).toEqual(saved.map((row) => row.key));

  // The issue reopens: the next, writable load restores the paragraph.
  const reopened = await scripted(artifact, Y.encodeStateAsUpdate(server));
  await admit(reopened.sync, false);
  expect(reopened.doc.getXmlFragment("prosemirror").toString()).toContain("Typed.");
  expect(reopened.states.at(-1)?.kept).toBe(0);
});

test("a read-only first sync keeps a saved row the server already holds", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const saved = await savedEdit(artifact, server, " saved");
  // The server applied the edit before the issue closed; the acknowledgement never came.
  Y.applyUpdate(server, saved);
  const { states, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));

  await admit(sync, true);

  expect((await rowsOf(artifact)).length).toBe(1);
  expect(states.at(-1)).toEqual({
    count: 1,
    kept: 0,
    oldestAt: expect.any(Number),
    readOnly: true,
    stored: true,
  });
});

test("a read-only first sync keeps a saved row that changes an object attribute", async () => {
  type Attributes = { meta: { size: number } };
  const artifact = artifactId();
  const server = new Y.Doc();
  server.clientID = 100;
  const image = new Y.XmlElement<Attributes>("image");
  image.setAttribute("meta", { size: 1 });
  server.getXmlFragment("prosemirror").insert(0, [image as unknown as Y.XmlElement]);
  await savedChanges(artifact, server, (browser) => {
    const saved = browser
      .getXmlFragment("prosemirror")
      .get(0) as unknown as Y.XmlElement<Attributes>;
    saved.setAttribute("meta", { size: 2 });
  });
  const { states, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));

  await admit(sync, true);

  expect((await rowsOf(artifact)).length).toBe(1);
  expect(states.at(-1)).toEqual({
    count: 1,
    oldestAt: expect.any(Number),
    readOnly: true,
    kept: 0,
    stored: true,
  });
});

// While read-only, as on every closed issue's document, a page drops no other tab's row by
// itself: its copy can hold text the server relayed and Postgres never stored.
test("a read-only first sync keeps a saved row that only splits the same text into other items", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  // The same text typed again in two pieces, the later one before the earlier, which Yjs keeps
  // as two items where the server holds one.
  await savedChanges(artifact, server, (browser) => {
    browser.transact(() => {
      const text = paragraphText(browser);
      text.delete(0, text.length);
      text.insert(0, "red");
      text.insert(0, "sha");
    });
  });
  const { states, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));

  await admit(sync, true);

  expect((await rowsOf(artifact)).length).toBe(1);
  expect(states.at(-1)).toEqual({
    count: 1,
    kept: 0,
    oldestAt: expect.any(Number),
    readOnly: true,
    stored: true,
  });
});

test("a read-only first sync keeps a saved row that inserts and deletes the same text", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  await savedChanges(artifact, server, (browser) => {
    browser.transact(() => {
      const text = paragraphText(browser);
      text.insert(3, "typo");
      text.delete(3, "typo".length);
    });
  });
  const { states, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));

  await admit(sync, true);

  expect((await rowsOf(artifact)).length).toBe(1);
  expect(states.at(-1)).toEqual({
    count: 1,
    kept: 0,
    oldestAt: expect.any(Number),
    readOnly: true,
    stored: true,
  });
});

test("a read-only first sync keeps a saved row that writes a margin record", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  await savedChanges(artifact, server, (browser) => {
    browser.getMap("marks").set("c-1", { kind: "comment", by: "ada" });
  });
  const { states, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));

  await admit(sync, true);

  expect((await rowsOf(artifact)).length).toBe(1);
  expect(states.at(-1)).toEqual({
    count: 1,
    oldestAt: expect.any(Number),
    readOnly: true,
    kept: 0,
    stored: true,
  });
});

test("a read-only first sync keeps a saved row that writes a root other than the tree and the margin records", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  await savedChanges(artifact, server, (browser) => {
    browser.getText("notes").insert(0, "aside");
  });
  const { states, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));

  await admit(sync, true);

  expect((await rowsOf(artifact)).length).toBe(1);
  expect(states.at(-1)).toEqual({
    count: 1,
    oldestAt: expect.any(Number),
    readOnly: true,
    kept: 0,
    stored: true,
  });
});

test("a connection first admitted read-only and later writable stores and counts the typing", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  // A person typed into the document in another page while it was writable.
  await savedEdit(artifact, server, " saved");
  const { doc, states, sync, type } = await scripted(artifact, Y.encodeStateAsUpdate(server));
  await admit(sync, true);
  expect(paragraphText(doc).toString()).toBe("shared");

  // The issue reopens and the socket reconnects: the new admission is writable. The edit the
  // read-only first sync left is restored, and what the person types now is stored.
  await admit(sync, false);
  expect(paragraphText(doc).toString()).toBe("shared saved");
  type(" typed");

  await eventually("both rows stored", async () => expect((await rowsOf(artifact)).length).toBe(2));
  await eventually("the report of two writable rows", () =>
    expect(states.at(-1)).toEqual({
      count: 2,
      oldestAt: expect.any(Number),
      readOnly: false,
      kept: 0,
      stored: true,
    })
  );
});

test("a later writable admission keeps this tab's own unacknowledged rows", async () => {
  const artifact = artifactId();
  const { sync, type } = await scripted(artifact, Y.encodeStateAsUpdate(serverWith("shared", 100)));
  await admit(sync, false);
  type(" mine");
  await eventually("this tab's row stored", async () =>
    expect((await rowsOf(artifact)).length).toBe(1)
  );
  const mine = await rowsOf(artifact);

  // The issue closes and reopens while the server never acknowledged the edit.
  await admit(sync, true);
  await admit(sync, false);

  expect(await rowsOf(artifact)).toEqual(mine);
});

// A row typed against a history the server no longer has parks: the live document cannot take
// it. The page keeps it, marks it in the store so that no page sends it again, and reports it as a
// row it keeps and cannot send; it sets no time of a rebuild.
test("a restore that parks keeps its row, marked to send no more, reports it kept, and leaves the live document alone", async () => {
  const artifact = artifactId();
  // The edit was typed against a history the server no longer has: a rebuild reseeded the same
  // text from a fresh document, so the items the edit sits beside are gone.
  const [saved] = await savedChanges(artifact, serverWith("shared", 100), (browser) =>
    typeInto(browser, " saved")
  );
  const rebuilt = serverWith("shared", 200);
  const { doc, states, sync } = await scripted(artifact, Y.encodeStateAsUpdate(rebuilt));
  const stateVector = Y.encodeStateVector(doc);

  await admit(sync, false);

  expect(Y.encodeStateVector(doc)).toEqual(stateVector);
  expect(doc.store.pendingStructs).toBeNull();
  expect(paragraphText(doc).toString()).toBe("shared");
  expect(await rowsOf(artifact)).toEqual([saved?.key]);
  expect((await storedRowsOf(artifact)).map((row) => row.parked)).toEqual([true]);
  expect(states.at(-1)).toEqual({ count: 0, kept: 1, readOnly: false, stored: true });

  // The next writable load neither applies nor drops it.
  const again = await scripted(artifact, Y.encodeStateAsUpdate(rebuilt));
  await admit(again.sync, false);
  expect(paragraphText(again.doc).toString()).toBe("shared");
  expect(await rowsOf(artifact)).toEqual([saved?.key]);
});

// A row of v36.7.0's form that parks moves to this build's form in the transaction that marks it,
// with no login added, so no path of that build - a v36.7.0 tab's restore or its delete on a 404 -
// reaches it once this build's page has seen it.
test("a restore that parks a row of v36.7.0's form moves it to this build's form, out of that build's reach", async () => {
  const artifact = artifactId();
  const [old] = await savedOldFormChanges(artifact, serverWith("shared", 100), (browser) =>
    typeInto(browser, " old")
  );
  const { states, sync } = await scripted(
    artifact,
    Y.encodeStateAsUpdate(serverWith("shared", 200))
  );
  expect(await v36Reach(artifact)).toBe(1);

  await admit(sync, false);

  expect(await v36Reach(artifact)).toBe(0);
  const clientId = old?.key[1] ?? -1;
  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, clientId, 1)]);
  const [moved] = await storedRowsOf(artifact);
  expect([moved?.parked, moved?.login, moved?.update]).toEqual([true, undefined, old?.update]);
  expect(states.at(-1)).toEqual({ count: 0, kept: 1, readOnly: false, stored: true });
});

// A row of v36.7.0's form that applies moves to this build's form before it is applied, so no tab
// of that build prunes, restores or deletes it while the server has not answered it.
test("a restore of a row of v36.7.0's form that applies moves it out of that build's reach, sends its own bytes, and drops it at their answer", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const [old] = await savedOldFormChanges(artifact, server, (browser) => typeInto(browser, " old"));
  if (old === undefined) {
    throw new Error("one change saves one row");
  }
  const { doc, sent, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));
  expect(await v36Reach(artifact)).toBe(1);

  await admit(sync, false);

  expect(paragraphText(doc).toString()).toBe("shared old");
  expect(await v36Reach(artifact)).toBe(0);
  const moved = newFormKey(artifact, old.key[1], old.key[2]);
  expect(await rowsOf(artifact)).toEqual([moved]);
  expect((await storedRowsOf(artifact))[0]?.parked).toBeUndefined();
  expect(sent).toEqual([old.update]);

  sync.socketOpened();
  sync.frameWritten(updateFrame(old.update));
  await sync.frameReceived(syncStatusFrame(true));
  expect(await rowsOf(artifact)).toEqual([]);
});

// The page holds what the row holds, and so does the server, but the page cannot tell the server's
// copy from an unanswered edit of its own that a refusal may still undo: the row is sent as the
// bytes it was stored as and stays until the server answers them.
test("a restore the server already holds fires no update, sends the row's own bytes, and drops the row at their answer", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const [saved] = await savedChanges(artifact, server, (browser) => typeInto(browser, " saved"));
  if (saved === undefined) {
    throw new Error("one change saves one row");
  }
  // The server applied the edit; the tab reloaded before its acknowledgement cleared the row.
  Y.applyUpdate(server, saved.update);
  const { doc, sent, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));
  const updates: Uint8Array[] = [];
  doc.on("update", (update: Uint8Array) => updates.push(update));

  await admit(sync, false);

  expect(updates).toEqual([]);
  expect(paragraphText(doc).toString()).toBe("shared saved");
  expect(sent).toEqual([saved.update]);
  expect(await rowsOf(artifact)).toEqual([saved.key]);

  sync.socketOpened();
  sync.frameWritten(updateFrame(saved.update));
  await sync.frameReceived(syncStatusFrame(true));
  expect(await rowsOf(artifact)).toEqual([]);
});

// The admission is read when its socket syncs, and the rows are read from the store after it. A
// socket admitted read-only while that read is in flight takes no row: the page restores none and
// drops none, since the server drops what such a socket sends.
test("an admission that turns read-only while the rows are read restores and drops none", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const [saved] = await savedChanges(artifact, server, (browser) => typeInto(browser, " saved"));
  const reading = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const { doc, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server), (store) => ({
    ...store,
    async restoreRows() {
      const rows = await store.restoreRows();
      reading.resolve();
      await release.promise;
      return rows;
    },
  }));

  sync.authenticated(false);
  const synced = sync.synced();
  await reading.promise;
  sync.authenticated(true);
  release.resolve();
  await synced;

  expect(paragraphText(doc).toString()).toBe("shared");
  expect(await rowsOf(artifact)).toEqual([saved?.key]);
});

// Another tab's refusal can set a row aside after this page read the rows and before it applies
// them. The move to this build's form reads each row again, and a row that parks by then is
// neither applied nor sent.
test("a row another tab sets aside between this page's read of the rows and their restore is neither applied nor sent", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const [saved] = await savedChanges(artifact, server, (browser) => typeInto(browser, " saved"));
  if (saved === undefined) {
    throw new Error("one change saves one row");
  }
  const reading = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const { doc, sent, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server), (store) => ({
    ...store,
    async restoreRows() {
      const rows = await store.restoreRows();
      reading.resolve();
      await release.promise;
      return rows;
    },
  }));

  sync.authenticated(false);
  const synced = sync.synced();
  await reading.promise;
  await (await storeFor(artifact, 7301)).replace({ add: [], park: [saved.key] });
  release.resolve();
  await synced;

  expect(sent).toEqual([]);
  expect(paragraphText(doc).toString()).toBe("shared");
  expect(await rowsOf(artifact)).toEqual([saved.key]);
  expect(await sendableKeys(artifact)).toEqual([]);
});

test("a restore that applies keeps the row under its own key, records nothing, and is retired by its bytes' answer", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const [saved] = await savedChanges(artifact, server, (browser) => typeInto(browser, " saved"));
  if (saved === undefined) {
    throw new Error("one change saves one row");
  }
  const { doc, sent, states, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));

  await admit(sync, false);

  expect(paragraphText(doc).toString()).toBe("shared saved");
  expect(sent).toEqual([saved.update]);
  expect(await rowsOf(artifact)).toEqual([saved.key]);
  expect(states.at(-1)).toEqual({
    count: 1,
    kept: 0,
    oldestAt: expect.any(Number),
    readOnly: false,
    stored: true,
  });

  sync.socketOpened();
  sync.frameWritten(updateFrame(saved.update));
  await sync.frameReceived(syncStatusFrame(true));
  expect(await rowsOf(artifact)).toEqual([]);
  await eventually("the report of no row", () => expect(states.at(-1)?.count).toBe(0));
});

test("a restored row the socket dropped before its answer is retired by the next SyncStep2's answer", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const [saved] = await savedChanges(artifact, server, (browser) => typeInto(browser, " saved"));
  const { doc, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));
  await admit(sync, false);
  sync.socketOpened();
  sync.frameWritten(updateFrame(saved?.update ?? Uint8Array.of()));

  sync.socketOpened();
  sync.frameWritten(syncStep2Frame(Y.encodeStateAsUpdate(doc)));
  await sync.frameReceived(syncStatusFrame(true));

  expect(await rowsOf(artifact)).toEqual([]);
});

test("a stale saved row does not discard another row that still applies, and is kept", async () => {
  const artifact = artifactId();
  const [stale] = await savedChanges(artifact, serverWith("shared", 100), (browser) =>
    typeInto(browser, " stale")
  );
  const server = serverWith("shared", 200);
  const [valid] = await savedChanges(artifact, server, (browser) => typeInto(browser, " valid"));
  const { doc, states, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));

  await admit(sync, false);

  expect(paragraphText(doc).toString()).toBe("shared valid");
  expect(byClient(await rowsOf(artifact))).toEqual(byClient([stale?.key, valid?.key]));
  expect(states.at(-1)?.kept).toBe(1);
});

test("a stale row does not let a later row from the same lost history through", async () => {
  const artifact = artifactId();
  // Two browsers typed against a history the server lost to a rebuild: each row parks on the
  // same missing client, so a check that kept the first row's parked structs as its baseline
  // would let the second row onto the live document.
  const lost = serverWith("shared", 100);
  const [one] = await savedChanges(artifact, lost, (browser) => typeInto(browser, " stale one"));
  const [two] = await savedChanges(artifact, lost, (browser) => typeInto(browser, " stale two"));
  const server = serverWith("shared", 200);
  const [valid] = await savedChanges(artifact, server, (browser) => typeInto(browser, " valid"));
  const { doc, states, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));

  await admit(sync, false);

  expect(paragraphText(doc).toString()).toBe("shared valid");
  expect(doc.store.pendingStructs).toBeNull();
  expect(byClient(await rowsOf(artifact))).toEqual(byClient([one?.key, two?.key, valid?.key]));
  expect(states.at(-1)?.kept).toBe(2);
});

test("a first sync parks every row that parks in one IndexedDB write and keeps each row that applies", async () => {
  const artifact = artifactId();
  const [stale] = await savedChanges(artifact, serverWith("shared", 100), (browser) =>
    typeInto(browser, " stale")
  );
  const server = serverWith("shared", 200);
  const [one] = await savedChanges(artifact, server, (browser) => typeInto(browser, " one"));
  const [two] = await savedChanges(artifact, server, (browser) => typeInto(browser, " two"));
  const doc = new Y.Doc();
  Y.applyUpdate(doc, Y.encodeStateAsUpdate(server), SERVER);
  const edits = await storeFor(artifact, doc.clientID);
  const drops: (readonly PendingKey[])[] = [];
  const parks: (readonly PendingKey[])[] = [];
  const store: PendingEdits = {
    ...edits,
    drop(keys) {
      drops.push(keys);
      return edits.drop(keys);
    },
    park(keys) {
      parks.push(keys);
      return edits.park(keys);
    },
  };
  const sync = startPendingSync({
    artifactId: artifact,
    doc,
    heldBlocks: noHeldBlocks,
    onChange() {},
    remoteOrigin: SERVER,
    send() {},
    store: Promise.resolve(store),
  });
  cleanups.push(() => sync.destroy());

  await admit(sync, false);

  expect(parks).toEqual([[stale?.key]]);
  expect(drops).toEqual([]);
  expect(byClient(await rowsOf(artifact))).toEqual(byClient([stale?.key, one?.key, two?.key]));
});

test("a later SyncStep2 acknowledgement retries an earlier row whose individual clear failed", async () => {
  const artifact = artifactId();
  const doc = new Y.Doc();
  const edits = await storeFor(artifact, doc.clientID);
  let refuseFirstClear = true;
  const store: PendingEdits = {
    ...edits,
    clear: async (seq) => {
      if (refuseFirstClear) {
        refuseFirstClear = false;
        throw new Error("clear failed");
      }
      return edits.clear(seq);
    },
  };
  const logged = quietConsoleError();
  const sync = startPendingSync({
    artifactId: artifact,
    doc,
    heldBlocks: noHeldBlocks,
    onChange() {},
    remoteOrigin: SERVER,
    send() {},
    store: Promise.resolve(store),
  });
  cleanups.push(() => sync.destroy());
  try {
    sync.socketOpened();
    const first = (() => {
      let update: Uint8Array | undefined;
      doc.on("update", (emitted: Uint8Array) => {
        update = emitted;
      });
      typeInto(doc, "first");
      if (update === undefined) {
        throw new Error("a local edit emits an update");
      }
      return update;
    })();
    sync.frameWritten(updateFrame(first));
    await sync.frameReceived(syncStatusFrame(true));
    expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 1)]);

    typeInto(doc, " second");
    sync.frameWritten(syncStep2Frame(Y.encodeStateAsUpdate(doc)));
    await sync.frameReceived(syncStatusFrame(true));

    expect(await rowsOf(artifact)).toEqual([]);
  } finally {
    logged.mockRestore();
  }
});

test("an edit recorded while a SyncStep2 acknowledgement is clearing stays tracked for its own acknowledgement", async () => {
  let releaseFirstWrite = () => {};
  const firstWriteHeld = new Promise<void>((resolve) => {
    releaseFirstWrite = resolve;
  });
  let reachedHold = () => {};
  const holdReached = new Promise<void>((resolve) => {
    reachedHold = resolve;
  });
  let holdNextWrite = true;
  // The first row's IndexedDB write stays open, as a slow readwrite transaction does, so the
  // SyncStep2 acknowledgement that covers it waits on it while the reader keeps typing.
  const wrapStore = (edits: PendingEdits): PendingEdits => ({
    ...edits,
    record(update) {
      const row = edits.record(update);
      if (!holdNextWrite) {
        return row;
      }
      holdNextWrite = false;
      return {
        seq: row.seq,
        written: row.written.then(() => {
          reachedHold();
          return firstWriteHeld;
        }),
      };
    },
  });
  const logged = quietConsoleError();
  const { artifact, doc, sync, type } = await scripted(artifactId(), undefined, wrapStore);
  try {
    sync.socketOpened();
    type("first");
    sync.frameWritten(syncStep2Frame(Y.encodeStateAsUpdate(doc)));
    const clearing = sync.frameReceived(syncStatusFrame(true));
    // The acknowledgement has passed its read of the recorded rows and now waits on the held write.
    await holdReached;

    const second = type(" second");
    releaseFirstWrite();
    await clearing;
    sync.frameWritten(updateFrame(second));
    await sync.frameReceived(syncStatusFrame(true));

    expect(logged).not.toHaveBeenCalled();
    expect(await rowsOf(artifact)).toEqual([]);
  } finally {
    logged.mockRestore();
  }
});

// The count a report drops for a row written behind it is left to that row's own write to ask
// for again. A write the store refuses - the browser's quota, say - is as much the end of that
// write as a commit, and without a report of its own the toolbar keeps the count it was showing
// and a `whenSent` waiting on one runs to its bound.
test("a row whose write the store refuses still asks for the count the dropped report owed", async () => {
  const held = Promise.withResolvers<void>();
  const reached = Promise.withResolvers<void>();
  const quota = new Error("QuotaExceededError");
  let holdNextCount = false;
  let refuseNextWrite = false;
  const wrapStore = (edits: PendingEdits): PendingEdits => ({
    ...edits,
    async tally() {
      const taken = await edits.tally();
      if (!holdNextCount) {
        return taken;
      }
      // The count the first row's write asked for, answering only once the refused row below
      // has been written: `report` drops it, because it reads a document without that row.
      holdNextCount = false;
      reached.resolve();
      await held.promise;
      return taken;
    },
    record(update) {
      const row = edits.record(update);
      if (!refuseNextWrite) {
        return row;
      }
      refuseNextWrite = false;
      return { seq: row.seq, written: row.written.then(() => Promise.reject(quota)) };
    },
  });
  const logged = quietConsoleError();
  const { artifact, states, type } = await scripted(artifactId(), undefined, wrapStore);
  try {
    await eventually("the first report", () =>
      expect(states.map((state) => state.count)).toEqual([0])
    );

    holdNextCount = true;
    type("first");
    await reached.promise;
    refuseNextWrite = true;
    type(" second");
    await eventually("both rows stored", async () =>
      expect((await rowsOf(artifact)).length).toBe(2)
    );
    held.resolve();

    // The held count was dropped, and the refused write asked for the one that counts both
    // rows: the reader is shown what this browser is holding, not what it held an edit ago.
    await eventually("the report that counts both rows", () =>
      expect(states.map((state) => state.count)).toEqual([0, 2])
    );
    expect(logged).toHaveBeenCalledWith("Could not store a pending document edit", quota);
  } finally {
    logged.mockRestore();
  }
});

// The server's refusal of an update: a message naming each refused Yjs client at its smallest
// refused clock, then SyncStatus(0) for the frame, then the socket's close. The transport hands the
// message's seed to `refusalSeen` and the close to `refused`.

/** Stores `update` as a recovery row, the first row of `clientId`, and returns its key. */
async function storedRecovery(
  artifact: string,
  clientId: number,
  update: Uint8Array
): Promise<PendingKey> {
  await (await storeFor(artifact, clientId)).replace({
    add: [{ kind: "recovery", update }],
    park: [],
  });
  return newFormKey(artifact, clientId, 1);
}

/** The recovery rows a document's store holds. */
async function recoveryRows(artifact: string) {
  const rows = await (await storeFor(artifact, -1)).restoreRows();
  return rows.filter((row) => row.kind === "recovery");
}

/** The update of the refusal's recovery row for `artifact`; a refusal that wrote none fails. */
async function recoveryUpdate(artifact: string): Promise<Uint8Array> {
  const [recovery] = await recoveryRows(artifact);
  if (recovery === undefined) {
    throw new Error("the refusal wrote no recovery row");
  }
  return recovery.update;
}

/** The text of the document's block at `index`. */
function blockText(doc: Y.Doc, index: number): Y.XmlText {
  const block = doc.getXmlFragment("prosemirror").get(index);
  const text = block instanceof Y.XmlElement ? block.get(0) : undefined;
  if (!(text instanceof Y.XmlText)) {
    throw new Error(`the document's block ${index} is a paragraph of text`);
  }
  return text;
}

/** What a reader sees of a document's tree. */
function shown(doc: Y.Doc): string {
  return doc.getXmlFragment("prosemirror").toString();
}

/** Each update `doc` emits from now on that did not come from the server: what its provider sends. */
function sentByProvider(doc: Y.Doc): Uint8Array[] {
  const sent: Uint8Array[] = [];
  doc.on("update", (update: Uint8Array, origin: unknown) => {
    if (origin !== SERVER) {
      sent.push(update);
    }
  });
  return sent;
}

/** Hands a sync the server's message naming `seed` and the close after it. */
function refuse(sync: PendingSync, seed: [client: number, clock: number][]) {
  sync.refusalSeen(new Map(seed));
  return sync.refused();
}

/** What `refused` answers: the person's edits the document lost, how many of them are kept, how
 *  many of those only this tab's memory keeps, and whether the store changed. */
function outcome(dropped: number, changed = dropped > 0, kept = dropped, keptInTab = 0) {
  return { changed, dropped, kept, keptInTab };
}

/** The keys of the rows a document's store would restore: every row but those that park. */
async function sendableKeys(artifact: string): Promise<PendingKey[]> {
  return (await (await storeFor(artifact, -1)).restoreRows()).map((row) => row.key);
}

/** A store whose `replace` hands IndexedDB a row it cannot clone, so its transaction aborts. */
function abortingReplace(store: PendingEdits): PendingEdits {
  return {
    ...store,
    replace(change) {
      const uncloneable = (() => {}) as unknown as Uint8Array;
      return store.replace({
        ...change,
        add: change.add.map((row) => ({ ...row, update: uncloneable })),
      });
    },
  };
}

/**
 * A page over `server`'s document whose document keeps what the sync's unanswered edits deleted,
 * as the transport builds it (`gcFilter`, `mayCollect`), with each update its sync sent.
 * `wrapStore` stands in for the store, as `scripted`'s does.
 */
async function retainingPage(
  artifact: string,
  server: Y.Doc,
  wrapStore: (store: PendingEdits) => PendingEdits = (store) => store
): Promise<{ doc: Y.Doc; sent: Uint8Array[]; sync: PendingSync }> {
  let sync: PendingSync | undefined;
  const doc = new Y.Doc({ gcFilter: () => sync?.mayCollect() ?? true });
  Y.applyUpdate(doc, Y.encodeStateAsUpdate(server), SERVER);
  const sent: Uint8Array[] = [];
  const started = startPendingSync({
    artifactId: artifact,
    doc,
    heldBlocks: noHeldBlocks,
    onChange() {},
    remoteOrigin: SERVER,
    send: (update) => sent.push(update),
    store: storeFor(artifact, doc.clientID).then(wrapStore),
  });
  sync = started;
  cleanups.push(() => started.destroy());
  return { doc, sent, sync: started };
}

/** The item of `client` that holds `clock` in a document's store. */
function itemAt(doc: Y.Doc, client: number, clock: number): Y.Item | Y.GC | undefined {
  return doc.store.clients
    .get(client)
    ?.find((struct) => struct.id.clock <= clock && clock < struct.id.clock + struct.length);
}

interface RefusalScene {
  artifact: string;
  server: Y.Doc;
  page: Scripted;
  /** The clock of the refused update, the first the page's client wrote in it. */
  refusedAt: number;
  keys: Record<"a" | "b" | "c" | "d" | "r", PendingKey>;
  updates: Record<"a" | "b" | "c" | "d" | "r", Uint8Array>;
  /** Each `replace` the page's store was asked for. */
  replaced: Parameters<PendingEdits["replace"]>[0][];
}

/**
 * A writable page holding five pending rows: A, which builds on nothing new; R, a block of its own,
 * the update the server refuses; C, which the page typed after R into another block, continuing
 * R's clock; B, another browser's row that types into R's block; and D, a third browser's row on
 * the block that stood before R. B and D reached the page as relays, and their own pages stored
 * them.
 */
async function refusalScene(): Promise<RefusalScene> {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const replaced: Parameters<PendingEdits["replace"]>[0][] = [];
  const page = await scripted(artifact, Y.encodeStateAsUpdate(server), (store) => ({
    ...store,
    replace(change) {
      replaced.push(change);
      return store.replace(change);
    },
  }));
  await admit(page.sync, false);
  const client = page.doc.clientID;
  const a = page.type(" a");
  const refusedAt = Y.getState(page.doc.store, client);
  const r = changeOf(page.doc, (doc) => appendParagraph(doc, "refused"));
  const c = page.type(" c");
  const b = changeOf(browserDoc(5001, page.doc), (doc) => {
    const text = blockText(doc, 1);
    text.insert(text.length, " b");
  });
  const d = changeOf(browserDoc(5002, server), (doc) => typeInto(doc, " d"));
  Y.applyUpdate(page.doc, b, SERVER);
  Y.applyUpdate(page.doc, d, SERVER);
  const keys = {
    a: newFormKey(artifact, client, 1),
    b: await storedRow(artifact, 5001, b),
    c: newFormKey(artifact, client, 3),
    d: await storedRow(artifact, 5002, d),
    r: newFormKey(artifact, client, 2),
  };
  await eventually("the page's three rows stored", async () =>
    expect((await rowsOf(artifact)).filter((key) => key[1] === client)).toHaveLength(3)
  );
  return { artifact, keys, page, refusedAt, replaced, server, updates: { a, b, c, d, r } };
}

/** Asserts what a refusal of the scene's R leaves: R, B and C parked and the recovery row added in
 *  one transaction that deletes nothing, every row still stored, and A, D and the recovery row,
 *  under the page's client, the rows a page restores. */
async function expectTheSceneParked(scene: RefusalScene, answered: RefusalOutcome): Promise<void> {
  const { artifact, keys, page, replaced } = scene;
  const recovery = newFormKey(artifact, page.doc.clientID, 4);
  expect(answered).toEqual(outcome(3));
  expect(replaced).toHaveLength(1);
  expect(sortedKeys(replaced[0]?.park ?? [])).toEqual(sortedKeys([keys.r, keys.b, keys.c]));
  expect(replaced[0]?.add.map((row) => row.kind)).toEqual(["recovery"]);
  expect(sortedKeys(await rowsOf(artifact))).toEqual(
    sortedKeys([keys.a, keys.b, keys.c, keys.d, keys.r, recovery])
  );
  expect(sortedKeys(await sendableKeys(artifact))).toEqual(sortedKeys([keys.a, keys.d, recovery]));
}

test("a refused update in a frame of its own parks its row, its client's later rows and the rows built on it in one transaction, and keeps every other row", async () => {
  const scene = await refusalScene();
  const { page, refusedAt, updates } = scene;
  page.sync.socketOpened();
  page.sync.frameWritten(updateFrame(updates.a));
  // A's socket dropped before its answer; R and C went out on the next one.
  page.sync.socketOpened();
  page.sync.frameWritten(updateFrame(updates.r));
  page.sync.frameWritten(updateFrame(updates.c));

  page.sync.refusalSeen(new Map([[page.doc.clientID, refusedAt]]));
  await page.sync.frameReceived(syncStatusFrame(false));
  const dropped = await page.sync.refused();

  await expectTheSceneParked(scene, dropped);
});

test("a refused reconnect SyncStep2 that holds every row parks what the refusal message names, as a refused Update does", async () => {
  const scene = await refusalScene();
  const { page, refusedAt } = scene;
  page.sync.socketOpened();
  page.sync.frameWritten(syncStep2Frame(Y.encodeStateAsUpdate(page.doc)));

  page.sync.refusalSeen(new Map([[page.doc.clientID, refusedAt]]));
  await page.sync.frameReceived(syncStatusFrame(false));
  const dropped = await page.sync.refused();

  await expectTheSceneParked(scene, dropped);
});

test("after the park's transaction commits, a reload keeps the refused row and the rows built on it, restores neither, and sends neither", async () => {
  const scene = await refusalScene();
  const { artifact, keys, page, refusedAt, server, updates } = scene;
  const client = page.doc.clientID;
  expect(await refuse(page.sync, [[client, refusedAt]])).toEqual(outcome(3));
  page.sync.destroy();

  const reloaded = await scripted(artifact, Y.encodeStateAsUpdate(server));
  const provided = sentByProvider(reloaded.doc);
  await admit(reloaded.sync, false);

  const rows = await rowsOf(artifact);
  const sendable = await sendableKeys(artifact);
  for (const key of [keys.r, keys.b, keys.c]) {
    expect(rows).toContainEqual(key);
    expect(sendable).not.toContainEqual(key);
  }
  const sent = [...provided, ...reloaded.sent];
  expect(sent.some((update) => carries(update, client, refusedAt) || carries(update, 5001))).toBe(
    false
  );
  expect(reloaded.sent).toContainEqual(updates.a);
  expect(reloaded.sent).toContainEqual(updates.d);
  expect(shown(reloaded.doc)).not.toContain("refused");
  expect(paragraphText(reloaded.doc).toString()).toContain(" a");
  expect(paragraphText(reloaded.doc).toString()).toContain(" d");
  expect(paragraphText(reloaded.doc).toString()).not.toContain(" c");
});

// A v36.7.0 tab's row reaches the page's store with no login, so the refusal reads it as one of the
// rows built on what it refused, and its park moves it to this build's form, out of that build's
// reach, as a restore's park does.
test("a refusal parks a row of v36.7.0's form built on the refused update and moves it out of that build's reach, and keeps an independent row sendable", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const page = await scripted(artifact, Y.encodeStateAsUpdate(server));
  await admit(page.sync, false);
  const client = page.doc.clientID;
  const refusedAt = Y.getState(page.doc.store, client);
  changeOf(page.doc, (doc) => appendParagraph(doc, "refused"));
  const [old] = await savedOldFormChanges(artifact, page.doc, (browser) => {
    const text = blockText(browser, 1);
    text.insert(text.length, " old");
  });
  const independent = await storedRow(
    artifact,
    9951,
    changeOf(browserDoc(9951, server), (doc) => typeInto(doc, " independent"))
  );
  if (old === undefined) {
    throw new Error("one change saves one row");
  }
  await eventually("the page's row stored", async () =>
    expect(await rowsOf(artifact)).toHaveLength(3)
  );
  expect(await v36Reach(artifact)).toBe(1);

  expect(await refuse(page.sync, [[client, refusedAt]])).toEqual(outcome(2));

  expect(await v36Reach(artifact)).toBe(0);
  const moved = newFormKey(artifact, old.key[1], old.key[2]);
  const refused = newFormKey(artifact, client, 1);
  const recovery = newFormKey(artifact, client, 2);
  expect(sortedKeys(await rowsOf(artifact))).toEqual(
    sortedKeys([moved, refused, recovery, independent])
  );
  expect(sortedKeys(await sendableKeys(artifact))).toEqual(sortedKeys([recovery, independent]));
  const parked = (await storedRowsOf(artifact)).filter((row) => row.parked === true);
  expect(parked.map((row) => [row.clientId, row.seq, row.update])).toEqual(
    expect.arrayContaining([
      [old.key[1], old.key[2], old.update],
      [client, 1, expect.anything()],
    ])
  );
  expect(parked).toHaveLength(2);
});

// A refusal whose transaction aborts keeps a v36.7.0 tab's row built on the refused update in this
// tab's memory under its own key, of the old form. The next admission in this tab parks the stored
// row, which moves it to this build's form, so the two copies name one edit under keys of two
// forms. A list read before that admission shows the old-form key, and a Discard by it after the
// admission still removes the moved row.
for (const { when, by } of [
  { when: "before", by: "old-form key" },
  { when: "after", by: "moved key" },
  { when: "after", by: "old-form key" },
] as const) {
  test(`a v36.7.0 row a refusal could not park lists and counts as one kept edit${when === "after" ? " before and after the next admission moves it to this build's form" : ""}, and one Discard ${when} that admission by its ${by} removes both copies`, async () => {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    const logged = quietConsoleError();
    try {
      const page = await scripted(artifact, Y.encodeStateAsUpdate(server), abortingReplace);
      await admit(page.sync, false);
      const client = page.doc.clientID;
      const refusedAt = Y.getState(page.doc.store, client);
      changeOf(page.doc, (doc) => appendParagraph(doc, "refused"));
      const [old] = await savedOldFormChanges(artifact, page.doc, (browser) => {
        const text = blockText(browser, 1);
        text.insert(text.length, " old");
      });
      if (old === undefined) {
        throw new Error("one change saves one row");
      }
      await eventually("the page's row stored", async () =>
        expect(await rowsOf(artifact)).toHaveLength(2)
      );
      const oldEdit = async () => {
        const read = (await readKeptRows(artifact, undefined)).rows.filter(
          (row) => row.clientId === old.key[1]
        );
        const listed = (await listKeptDocuments(undefined)).documents
          .filter((entry) => entry.artifactId === artifact)
          .flatMap((entry) => entry.rows)
          .filter((row) => row.clientId === old.key[1]);
        expect(listed.map((row) => [row.key, row.parked])).toEqual(
          read.map((row) => [row.key, row.parked])
        );
        return read.map((row) => [row.key, row.parked]);
      };

      expect(await refuse(page.sync, [[client, refusedAt]])).toEqual(outcome(2, true, 2, 2));
      expect(await oldEdit()).toEqual([[old.key, true]]);
      expect(await (await storeFor(artifact, -1)).tally()).toMatchObject({ count: 0, kept: 2 });
      page.sync.destroy();
      if (when === "before") {
        await discardPendingEdits([old.key]);
        expect(await oldEdit()).toEqual([]);
      }

      const next = await scripted(artifact, Y.encodeStateAsUpdate(server));
      await admit(next.sync, false);

      expect(next.sent.some((update) => carries(update, old.key[1]))).toBe(false);
      if (when === "after") {
        const moved = newFormKey(artifact, old.key[1], old.key[2]);
        expect(await oldEdit()).toEqual([[moved, true]]);
        expect(await (await storeFor(artifact, -1)).tally()).toMatchObject({ count: 0, kept: 2 });
        await discardPendingEdits([by === "moved key" ? moved : old.key]);
        expect(await oldEdit()).toEqual([]);
      }
      const after = await scripted(artifact, Y.encodeStateAsUpdate(server));
      await admit(after.sync, false);
      expect(after.sent.some((update) => carries(update, old.key[1]))).toBe(false);
    } finally {
      logged.mockRestore();
    }
  });
}

// A v36.7.0 tab's row reaches the store, with no login, after this page's admission, and the live
// document already holds that row's edit as parked: it types into a block of a third client the
// document lacks. The server refuses the row's client from its first clock, so the refusal finds
// the stored row tainted by its own clocks, and its aborted transaction leaves this tab a copy
// under the row's key of the old form. Judged against the next page's document, which parks the
// same edit, the row would add nothing parked and apply: the next admission in this tab sets it
// aside by that exact key instead, and sends nothing of it.
test("a v36.7.0 row tainted by its own clocks, whose client's edit the live document already holds as parked, is set aside by its exact key and sent by no later admission", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const third = browserDoc(9802, server);
  changeOf(third, (doc) => appendParagraph(doc, "third"));
  const oldTab = browserDoc(9801, third);
  const parkedEdit = changeOf(oldTab, (doc) => {
    const text = blockText(doc, 1);
    text.insert(text.length, " old");
  });
  const live = Y.mergeUpdates([Y.encodeStateAsUpdate(server), parkedEdit]);
  const logged = quietConsoleError();
  try {
    const page = await scripted(artifact, live, abortingReplace);
    expect(page.doc.store.pendingStructs?.missing.has(9802)).toBe(true);
    await admit(page.sync, false);
    await putOldFormRow({
      artifactId: artifact,
      at: 1,
      clientId: 9801,
      seq: 1,
      update: parkedEdit,
    });

    expect(await refuse(page.sync, [[9801, 0]])).toEqual(outcome(1, true, 1, 1));
    expect(await v36Reach(artifact)).toBe(1);
    page.sync.destroy();

    const next = await scripted(artifact, live);
    const provided = sentByProvider(next.doc);
    await admit(next.sync, false);

    expect([...provided, ...next.sent].some((update) => carries(update, 9801))).toBe(false);
    expect(
      (await storedRowsOf(artifact)).map((row) => [row.artifactId === artifact, row.parked])
    ).toEqual([[false, true]]);
  } finally {
    logged.mockRestore();
  }
});

/** Makes every IndexedDB open of this process throw from here on, as a browser whose backing store
 *  failed refuses them; answers the spy, whose `mockRestore` lets opens through again. */
function refusingOpens() {
  return spyOn(Object.getPrototypeOf(indexedDB) as IDBFactory, "open").mockImplementation(() => {
    throw new DOMException("The backing store failed.", "UnknownError");
  });
}

/** A page over `doc` of document `artifact` whose store is in memory, as a page whose IndexedDB
 *  open was refused keeps its rows, which name `writer`, with each update its sync sent and each
 *  report it gave. */
function memoryPage(
  artifact: string,
  doc: Y.Doc,
  writer?: RowWriter
): { sent: Uint8Array[]; states: PendingState[]; sync: PendingSync } {
  const sent: Uint8Array[] = [];
  const states: PendingState[] = [];
  const sync = startPendingSync({
    artifactId: artifact,
    doc,
    heldBlocks: noHeldBlocks,
    onChange: (state) => states.push(state),
    remoteOrigin: SERVER,
    send: (update) => sent.push(update),
    store: Promise.resolve(undefined),
    writer,
  });
  cleanups.push(() => sync.destroy());
  return { sent, states, sync };
}

// A store that refused the refusal's transaction is likely to refuse the Discard too: its delete,
// or its open. The edit's stored row then stays unparked, and its copy in this tab's memory, which
// sets that row aside at the next admission in this tab, stays with it: a refused Discard removes
// nothing.
for (const refused of ["delete", "open"] as const) {
  test(`a Discard whose ${refused} the browser refuses keeps a refused edit's memory copy, so the edit stays kept and the next admission in this tab does not send it`, async () => {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    const logged = quietConsoleError();
    try {
      const page = await scripted(artifact, Y.encodeStateAsUpdate(server), abortingReplace);
      await admit(page.sync, false);
      const client = page.doc.clientID;
      const refusedAt = Y.getState(page.doc.store, client);
      changeOf(page.doc, (doc) => appendParagraph(doc, "refused"));
      const key = newFormKey(artifact, client, 1);
      await eventually("the refused edit's row stored", async () =>
        expect(await rowsOf(artifact)).toEqual([key])
      );
      expect(await refuse(page.sync, [[client, refusedAt]])).toEqual(outcome(1, true, 1, 1));
      page.sync.destroy();

      const original = IDBObjectStore.prototype.delete;
      const refusing =
        refused === "delete"
          ? spyOn(IDBObjectStore.prototype, "delete").mockImplementation(function (
              this: IDBObjectStore,
              ...args: Parameters<IDBObjectStore["delete"]>
            ) {
              const request = original.apply(this, args);
              // Once the Discard has issued its deletes, its transaction aborts, as a refused
              // write's does.
              request.addEventListener("success", () => this.transaction.abort(), { once: true });
              return request;
            })
          : refusingOpens();
      try {
        await expect(discardPendingEdits([key])).rejects.toEqual(
          refused === "delete"
            ? new Error("IndexedDB aborted a write")
            : new Error("IndexedDB refused to open.")
        );
      } finally {
        refusing.mockRestore();
      }

      expect(
        (await readKeptRows(artifact, undefined)).rows.map((row) => [row.key, row.parked])
      ).toEqual([[key, true]]);
      expect(await (await storeFor(artifact, -1)).tally()).toMatchObject({ count: 0, kept: 1 });
      const next = await scripted(artifact, Y.encodeStateAsUpdate(server));
      await admit(next.sync, false);
      expect(next.sent.some((update) => carries(update, client, refusedAt))).toBe(false);
    } finally {
      logged.mockRestore();
    }
  });
}

// A page whose IndexedDB open was refused keeps its rows in memory alone, so a Discard of them
// while opens keep failing removes them.
test("a Discard while IndexedDB refuses to open removes the rows a page whose store is in memory kept through a refusal", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const logged = quietConsoleError();
  try {
    const doc = browserDoc(9211, server);
    const { sync } = memoryPage(artifact, doc);
    await admit(sync, false);
    const refusedAt = Y.getState(doc.store, doc.clientID);
    changeOf(doc, (page) => appendParagraph(page, "refused"));
    expect(await refuse(sync, [[doc.clientID, refusedAt]])).toEqual(outcome(1, true, 1, 1));
    const key = newFormKey(artifact, doc.clientID, 1);
    const kept = async () =>
      (await readKeptRows(artifact, undefined)).rows
        .filter((row) => row.parked)
        .map((row) => row.key);
    expect(await kept()).toEqual([key]);
    sync.destroy();

    const refusing = refusingOpens();
    try {
      await discardPendingEdits([key]);
      expect(await kept()).toEqual([]);
    } finally {
      refusing.mockRestore();
    }
  } finally {
    logged.mockRestore();
  }
});

// An edit whose write failed is in no row of IndexedDB, so the copy this tab keeps of it is all
// there is of it, and a Discard while opens keep failing removes it.
test("a Discard while IndexedDB refuses to open removes a refused edit whose write failed, which IndexedDB never held", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const client = 9231;
  const logged = quietConsoleError();
  try {
    const page = await writerPage(artifact, client, server, (store) =>
      failingWrites(store, artifact, client, () => true)
    );
    await admit(page.sync, false);
    const refusedAt = Y.getState(page.doc.store, client);
    changeOf(page.doc, (doc) => appendParagraph(doc, "refused"));
    expect(await refuse(page.sync, [[client, refusedAt]])).toEqual(outcome(1, true, 1, 1));
    const key = newFormKey(artifact, client, 1);
    const kept = async () =>
      (await readKeptRows(artifact, keptWriter.login)).rows
        .filter((row) => row.parked)
        .map((row) => row.key);
    expect(await kept()).toEqual([key]);
    page.sync.destroy();

    const refusing = refusingOpens();
    try {
      await discardPendingEdits([key]);
    } finally {
      refusing.mockRestore();
    }
    expect(await kept()).toEqual([]);
  } finally {
    logged.mockRestore();
  }
});

test("a refusal keeps, in its recovery row, the content a relay brought that the refused update deleted, and the next restore applies that row before the row typed after the relay", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const { doc, sync: started } = await retainingPage(artifact, server);
  await admit(started, false);
  // Another page's edit, relayed to this page before the server stored it, which it never did.
  const relayed = changeOf(browserDoc(6001, server), (other) => typeInto(other, " relayed"));
  Y.applyUpdate(doc, relayed, SERVER);
  const kept = changeOf(doc, (page) => typeInto(page, " kept"));
  const refusedAt = Y.getState(doc.store, doc.clientID);
  changeOf(doc, (page) => {
    paragraphText(page).delete("shared ".length, "rel".length);
    appendParagraph(page, "refused");
  });
  await eventually("both rows stored", async () => expect(await rowsOf(artifact)).toHaveLength(2));

  expect(await refuse(started, [[doc.clientID, refusedAt]])).toEqual(outcome(1));

  const recovery = await recoveryUpdate(artifact);
  const fresh = browserDoc(6002, server);
  Y.applyUpdate(fresh, recovery);
  expect(paragraphText(fresh).toString()).toBe("shared relayed kept");
  expect(shown(fresh)).not.toContain("refused");

  const reloaded = await scripted(artifact, Y.encodeStateAsUpdate(server));
  const provided = sentByProvider(reloaded.doc);
  await admit(reloaded.sync, false);

  expect(paragraphText(reloaded.doc).toString()).toBe("shared relayed kept");
  expect(reloaded.states.at(-1)?.kept).toBe(1);
  expect(reloaded.sent).toEqual([kept]);
  // The server takes what the next page sends: the relayed text and the row typed after it.
  const out = [...provided, ...reloaded.sent];
  for (const update of out) {
    Y.applyUpdate(server, update);
  }
  expect(paragraphText(server).toString()).toBe("shared relayed kept");
  reloaded.sync.socketOpened();
  for (const update of out) {
    reloaded.sync.frameWritten(updateFrame(update));
  }
  for (const _update of out) {
    await reloaded.sync.frameReceived(syncStatusFrame(true));
  }
  // The refused row alone is left, kept as one that parks.
  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 2)]);
});

test("a restored row whose deletion the page already holds through an unanswered edit is sent as its own bytes, kept until their answer, and outlives that edit's refusal", async () => {
  const artifact = artifactId();
  const server = serverWith("shared xyz", 100);
  const deletion = changeOf(browserDoc(7001, server), (other) =>
    paragraphText(other).delete("shared ".length, "xyz".length)
  );
  const deletionKey = await storedRow(artifact, 7001, deletion);
  const page = await retainingPage(artifact, server);
  const client = page.doc.clientID;
  // Before its admission the page deletes the same text, in an update the server will refuse.
  const refusedAt = Y.getState(page.doc.store, client);
  changeOf(page.doc, (doc) => {
    paragraphText(doc).delete("shared ".length, "xyz".length);
    appendParagraph(doc, "refused");
  });
  await eventually("the page's row stored", async () =>
    expect(await rowsOf(artifact)).toHaveLength(2)
  );

  await admit(page.sync, false);

  expect(page.sent).toEqual([deletion]);
  expect(await rowsOf(artifact)).toContainEqual(deletionKey);

  expect(await refuse(page.sync, [[client, refusedAt]])).toEqual(outcome(1));
  expect(await rowsOf(artifact)).toContainEqual(deletionKey);
  page.sync.destroy();

  const reloaded = await scripted(artifact, Y.encodeStateAsUpdate(server));
  const provided = sentByProvider(reloaded.doc);
  await admit(reloaded.sync, false);
  expect(paragraphText(reloaded.doc).toString()).toBe("shared ");
  expect(shown(reloaded.doc)).not.toContain("refused");
  expect(reloaded.sent.at(-1)).toEqual(deletion);
  const out = [...provided, ...reloaded.sent];
  reloaded.sync.socketOpened();
  for (const update of out) {
    reloaded.sync.frameWritten(updateFrame(update));
  }
  for (const _update of out) {
    await reloaded.sync.frameReceived(syncStatusFrame(true));
  }
  await eventually("every row retired but the refused one, which parks", async () =>
    expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, client, 1)])
  );
});

test("a recovery row applies before the ordinary rows, and its diff's answer retires it", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const recovered = browserDoc(8001, server);
  typeInto(recovered, " recovered");
  await storedRecovery(artifact, 8001, Y.encodeStateAsUpdate(recovered));
  // A row whose key sorts before the recovery row's, typed after the recovered text.
  const after = changeOf(browserDoc(8000, recovered), (other) => typeInto(other, " after"));
  const afterKey = await storedRow(artifact, 8000, after);
  const page = await scripted(artifact, Y.encodeStateAsUpdate(server));
  const provided = sentByProvider(page.doc);

  await admit(page.sync, false);

  expect(paragraphText(page.doc).toString()).toBe("shared recovered after");
  expect(page.states.every((state) => state.kept === 0)).toBe(true);
  expect(provided).toHaveLength(1);
  expect(page.sent).toEqual([after]);
  page.sync.socketOpened();
  page.sync.frameWritten(updateFrame(provided[0] ?? Uint8Array.of()));
  page.sync.frameWritten(updateFrame(after));
  await page.sync.frameReceived(syncStatusFrame(true));
  expect(await rowsOf(artifact)).toEqual([afterKey]);
  await page.sync.frameReceived(syncStatusFrame(true));
  expect(await rowsOf(artifact)).toEqual([]);
});

test("a refusal of content a recovery row holds parks that row and adds one that leaves it out", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const recovered = browserDoc(8101, server);
  typeInto(recovered, " recovered");
  const refusedAt = Y.getState(recovered.store, 8101);
  appendParagraph(recovered, "refused");
  const recoveryKey = await storedRecovery(artifact, 8101, Y.encodeStateAsUpdate(recovered));
  const page = await scripted(artifact, Y.encodeStateAsUpdate(server));
  const provided = sentByProvider(page.doc);
  await admit(page.sync, false);
  page.sync.socketOpened();
  page.sync.frameWritten(updateFrame(provided[0] ?? Uint8Array.of()));

  page.sync.refusalSeen(new Map([[8101, refusedAt]]));
  await page.sync.frameReceived(syncStatusFrame(false));
  // No person's row was refused, but the store parked its recovery row.
  expect(await page.sync.refused()).toEqual(outcome(0, true));

  expect(await rowsOf(artifact)).toContainEqual(recoveryKey);
  const [row, ...others] = await recoveryRows(artifact);
  if (row === undefined) {
    throw new Error("the refusal wrote no recovery row");
  }
  expect(others).toEqual([]);
  expect(row.key).toEqual(newFormKey(artifact, page.doc.clientID, 1));
  const fresh = browserDoc(8102, server);
  Y.applyUpdate(fresh, row.update);
  expect(paragraphText(fresh).toString()).toBe("shared recovered");
  expect(shown(fresh)).not.toContain("refused");
});

test("a second refusal keeps the recovery row the page applied beside a new one that holds all of it, and the next admission's answers retire both with no typing lost", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const first = await retainingPage(artifact, server);
  await admit(first.sync, false);
  // Another page's edit, relayed to this page before the server stored it, which it never did:
  // after the first refusal, only the recovery row holds it.
  Y.applyUpdate(
    first.doc,
    changeOf(browserDoc(6101, server), (other) => typeInto(other, " relayed")),
    SERVER
  );
  const firstAt = Y.getState(first.doc.store, first.doc.clientID);
  changeOf(first.doc, (page) => appendParagraph(page, "refused one"));
  await eventually("the first page's row stored", async () =>
    expect(await rowsOf(artifact)).toHaveLength(1)
  );
  expect(await refuse(first.sync, [[first.doc.clientID, firstAt]])).toEqual(outcome(1));
  first.sync.destroy();
  const [firstRecovery] = await recoveryRows(artifact);
  if (firstRecovery === undefined) {
    throw new Error("the first refusal wrote no recovery row");
  }

  const second = await retainingPage(artifact, server);
  await admit(second.sync, false);
  expect(paragraphText(second.doc).toString()).toBe("shared relayed");
  const secondAt = Y.getState(second.doc.store, second.doc.clientID);
  changeOf(second.doc, (page) => appendParagraph(page, "refused two"));
  await eventually("the second page's row stored", async () =>
    expect(await rowsOf(artifact)).toHaveLength(3)
  );
  expect(await refuse(second.sync, [[second.doc.clientID, secondAt]])).toEqual(outcome(1));
  second.sync.destroy();

  // The applied recovery row holds no refused content, so it stays, sendable, beside the new one.
  const recoveries = await recoveryRows(artifact);
  expect(sortedKeys(recoveries.map((row) => row.key))).toEqual(
    sortedKeys([firstRecovery.key, newFormKey(artifact, second.doc.clientID, 2)])
  );
  expect(sortedKeys(await sendableKeys(artifact))).toEqual(
    sortedKeys(recoveries.map((row) => row.key))
  );
  const recovery = recoveries.find((row) => row.key[1] === second.doc.clientID);
  if (recovery === undefined) {
    throw new Error("the second refusal wrote no recovery row");
  }
  const fresh = browserDoc(6102, server);
  Y.applyUpdate(fresh, recovery.update);
  expect(paragraphText(fresh).toString()).toBe("shared relayed");
  expect(shown(fresh)).not.toContain("refused");

  // The next page restores both, the server takes what it sends, and its answers retire both
  // rows: the relayed text is on the server, and only the two refused rows are left, parked.
  const third = await scripted(artifact, Y.encodeStateAsUpdate(server));
  const provided = sentByProvider(third.doc);
  await admit(third.sync, false);
  expect(paragraphText(third.doc).toString()).toBe("shared relayed");
  const out = [...provided, ...third.sent];
  for (const update of out) {
    Y.applyUpdate(server, update);
  }
  expect(paragraphText(server).toString()).toBe("shared relayed");
  expect(shown(server)).not.toContain("refused");
  third.sync.socketOpened();
  for (const update of out) {
    third.sync.frameWritten(updateFrame(update));
  }
  for (const _update of out) {
    await third.sync.frameReceived(syncStatusFrame(true));
  }
  expect(await recoveryRows(artifact)).toEqual([]);
  expect(sortedKeys(await rowsOf(artifact))).toEqual(
    sortedKeys([
      newFormKey(artifact, first.doc.clientID, 1),
      newFormKey(artifact, second.doc.clientID, 1),
    ])
  );
});

test("a page that restores another tab's refused row sends it once, parks it at the refusal, and sends nothing of it at its next admission", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const refused = changeOf(browserDoc(9001, server), (other) => appendParagraph(other, "refused"));
  const refusedKey = await storedRow(artifact, 9001, refused);
  const page = await scripted(artifact, Y.encodeStateAsUpdate(server));
  await admit(page.sync, false);
  expect(page.sent).toEqual([refused]);
  page.sync.socketOpened();
  page.sync.frameWritten(updateFrame(refused));

  page.sync.refusalSeen(new Map([[9001, 0]]));
  await page.sync.frameReceived(syncStatusFrame(false));
  expect(await page.sync.refused()).toEqual(outcome(1));
  page.sync.destroy();

  const next = await scripted(artifact, Y.encodeStateAsUpdate(server));
  const provided = sentByProvider(next.doc);
  await admit(next.sync, false);
  expect([...provided, ...next.sent].some((update) => carries(update, 9001))).toBe(false);
  expect(shown(next.doc)).not.toContain("refused");
  next.sync.socketOpened();
  for (const update of [...provided, ...next.sent]) {
    next.sync.frameWritten(updateFrame(update));
    await next.sync.frameReceived(syncStatusFrame(true));
  }
  await eventually("no row left but the refused one, which parks", async () =>
    expect(await rowsOf(artifact)).toEqual([refusedKey])
  );
});

test("a page with no IndexedDB keeps its rows in memory through a refusal: the next admission sends the independent row and nothing of the refused row or the row after it", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const doc = browserDoc(9201, server);
  const first = memoryPage(artifact, doc);
  await admit(first.sync, false);
  const a = changeOf(doc, (page) => typeInto(page, " a"));
  const refusedAt = Y.getState(doc.store, doc.clientID);
  changeOf(doc, (page) => appendParagraph(page, "refused"));
  changeOf(doc, (page) => typeInto(page, " b"));

  // A store in memory keeps every kept row in this tab alone, which a reload loses.
  expect(await refuse(first.sync, [[doc.clientID, refusedAt]])).toEqual(outcome(2, true, 2, 2));
  first.sync.destroy();

  const reloaded = browserDoc(9202, server);
  const provided = sentByProvider(reloaded);
  const second = memoryPage(artifact, reloaded);
  await admit(second.sync, false);
  expect(second.sent).toEqual([a]);
  expect(
    [...provided, ...second.sent].some((update) => carries(update, doc.clientID, refusedAt))
  ).toBe(false);
  expect(paragraphText(reloaded).toString()).toBe("shared a");
  expect(second.states.at(-1)).toMatchObject({ count: 2, kept: 2, stored: false });
});

// A page whose IndexedDB open was refused keeps its edits in this tab's memory. The next page in
// this tab that opens IndexedDB takes them in as stored rows, so its writable admission sends them
// as it sends every row an earlier page left.
test("an edit a page whose store is in memory left unanswered is sent by the next page in this tab that opens IndexedDB", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const doc = browserDoc(9241, server);
  const first = memoryPage(artifact, doc, keptWriter);
  await admit(first.sync, false);
  const typed = changeOf(doc, (page) => typeInto(page, " typed"));
  const key = newFormKey(artifact, doc.clientID, 1);
  await eventually("the page's row kept in memory", async () =>
    expect((await readKeptRows(artifact, keptWriter.login)).rows.map((row) => row.key)).toEqual([
      key,
    ])
  );
  first.sync.destroy();

  const next = await writerPage(artifact, 9242, server);
  await admit(next.sync, false);

  expect(next.sent).toEqual([typed]);
  expect(shown(next.doc)).toContain("shared typed");
  expect(await rowsOf(artifact)).toEqual([key]);
});

test("a recovery row built on a history a rebuild replaced parks once the server closes the socket as rebuilt", async () => {
  const artifact = artifactId();
  const lost = serverWith("shared", 100);
  const recovered = browserDoc(8201, lost);
  typeInto(recovered, " recovered");
  const recoveryKey = await storedRecovery(artifact, 8201, Y.encodeStateAsUpdate(recovered));
  const page = await scripted(artifact, Y.encodeStateAsUpdate(serverWith("shared", 200)));
  const provided = sentByProvider(page.doc);
  await admit(page.sync, false);
  page.sync.socketOpened();
  page.sync.frameWritten(updateFrame(provided[0] ?? Uint8Array.of()));
  await page.sync.frameReceived(syncStatusFrame(false));

  await page.sync.rebuilt();

  expect(await rowsOf(artifact)).toEqual([recoveryKey]);
  expect(await sendableKeys(artifact)).toEqual([]);
  await eventually("the report of the kept row", () => expect(page.states.at(-1)?.kept).toBe(1));
});

// A store that refuses the park of the row a rebuild's close names, as one whose connection the
// browser closed does, leaves that row as it was, unparked: the page keeps it in this tab's memory
// as a row that parks, as a refusal keeps the rows its store did not park, so the next admission in
// this tab parks the stored row and does not send it.
test("a recovery row built on a history a rebuild replaced, whose park fails, is kept in this tab and not sent by the next admission", async () => {
  const artifact = artifactId();
  const lost = serverWith("shared", 100);
  const recovered = browserDoc(8211, lost);
  typeInto(recovered, " recovered");
  const recoveryKey = await storedRecovery(artifact, 8211, Y.encodeStateAsUpdate(recovered));
  const server = serverWith("shared", 200);
  const logged = quietConsoleError();
  try {
    const page = await scripted(artifact, Y.encodeStateAsUpdate(server), (store) => ({
      ...store,
      park: () => Promise.reject(new Error("park refused")),
    }));
    const provided = sentByProvider(page.doc);
    await admit(page.sync, false);
    page.sync.socketOpened();
    page.sync.frameWritten(updateFrame(provided[0] ?? Uint8Array.of()));
    await page.sync.frameReceived(syncStatusFrame(false));

    await page.sync.rebuilt();

    expect(await sendableKeys(artifact)).toEqual([recoveryKey]);
    expect(
      (await readKeptRows(artifact, undefined)).rows.map((row) => [row.key, row.parked])
    ).toEqual([[recoveryKey, true]]);
    page.sync.destroy();

    const next = await scripted(artifact, Y.encodeStateAsUpdate(server));
    const providedNext = sentByProvider(next.doc);
    await admit(next.sync, false);

    expect([...providedNext, ...next.sent].some((update) => carries(update, 8211))).toBe(false);
    expect(shown(next.doc)).not.toContain("recovered");
    expect(await sendableKeys(artifact)).toEqual([]);
  } finally {
    logged.mockRestore();
  }
});

test("the document keeps what the page's own unanswered edit deleted, and lets it go once the server answers 1", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const { doc, sync: started } = await retainingPage(artifact, server);
  await admit(started, false);
  const kept = (item: Y.Item | Y.GC | undefined) =>
    item instanceof Y.Item && item.deleted && item.content instanceof Y.ContentString;
  // The server's paragraph and its text are clocks 0 and 1 of client 100, "shared" 2 to 7.
  const deletion = changeOf(doc, (page) => paragraphText(page).delete(2, 2));
  expect(kept(itemAt(doc, 100, 4))).toBe(true);
  // A deletion the server sends is collected at once.
  Y.applyUpdate(
    doc,
    changeOf(browserDoc(101, server), (other) => paragraphText(other).delete(5, 1)),
    SERVER
  );
  expect(itemAt(doc, 100, 7)?.deleted).toBe(true);
  expect(kept(itemAt(doc, 100, 7))).toBe(false);

  started.socketOpened();
  started.frameWritten(updateFrame(deletion));
  await started.frameReceived(syncStatusFrame(true));

  expect(itemAt(doc, 100, 4)?.deleted).toBe(true);
  expect(kept(itemAt(doc, 100, 4))).toBe(false);
});

test("a reload before the park's transaction commits restores the refused row once, which is refused again and then parks", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const refused = changeOf(browserDoc(9101, server), (other) => appendParagraph(other, "refused"));
  const refusedKey = await storedRow(artifact, 9101, refused);
  const logged = quietConsoleError();
  try {
    // The first page's park aborts, as a reload or a closed tab ends it before its commit.
    const first = await scripted(artifact, Y.encodeStateAsUpdate(server), abortingReplace);
    await admit(first.sync, false);
    first.sync.socketOpened();
    first.sync.frameWritten(updateFrame(refused));
    first.sync.refusalSeen(new Map([[9101, 0]]));
    await first.sync.frameReceived(syncStatusFrame(false));
    expect(await first.sync.refused()).toEqual(outcome(1, true, 1, 1));
    expect(await rowsOf(artifact)).toEqual([refusedKey]);
    first.sync.destroy();
    // The reload loses this tab's memory, where the refusal kept the row, and IndexedDB keeps the
    // row as it was: unparked.
    await discardPendingEdits([refusedKey]);
    expect(await storedRow(artifact, 9101, refused)).toEqual(refusedKey);

    const second = await scripted(artifact, Y.encodeStateAsUpdate(server));
    await admit(second.sync, false);
    expect(second.sent).toEqual([refused]);
    second.sync.socketOpened();
    second.sync.frameWritten(updateFrame(refused));
    second.sync.refusalSeen(new Map([[9101, 0]]));
    await second.sync.frameReceived(syncStatusFrame(false));
    expect(await second.sync.refused()).toEqual(outcome(1));

    expect(await rowsOf(artifact)).toContainEqual(refusedKey);
    expect(await sendableKeys(artifact)).not.toContainEqual(refusedKey);
  } finally {
    logged.mockRestore();
  }
});

// A refusal whose transaction aborts parks nothing in IndexedDB and stores no recovery row, so it
// keeps the refused row in this tab's memory as one that parks: the next admission in this tab
// parks the stored row and does not send it.
test("a refusal whose IndexedDB transaction aborts keeps the refused row in this tab, and the next admission in this tab parks it and does not send it", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const logged = quietConsoleError();
  try {
    const page = await scripted(artifact, Y.encodeStateAsUpdate(server), abortingReplace);
    await admit(page.sync, false);
    const client = page.doc.clientID;
    const a = page.type(" a");
    const refusedAt = Y.getState(page.doc.store, client);
    changeOf(page.doc, (doc) => appendParagraph(doc, "refused"));
    await eventually("both rows stored", async () =>
      expect(await rowsOf(artifact)).toHaveLength(2)
    );
    const before = await rowsOf(artifact);

    expect(await refuse(page.sync, [[client, refusedAt]])).toEqual(outcome(1, true, 1, 1));

    expect(await rowsOf(artifact)).toEqual(before);
    expect(logged).toHaveBeenCalled();
    page.sync.destroy();

    const next = await scripted(artifact, Y.encodeStateAsUpdate(server));
    await admit(next.sync, false);
    expect(next.sent).toEqual([a]);
    expect(await rowsOf(artifact)).toEqual(before);
    expect(await sendableKeys(artifact)).toEqual([newFormKey(artifact, client, 1)]);
  } finally {
    logged.mockRestore();
  }
});

test("a refusal close with no message parks no row, and a message from an earlier socket names nothing", async () => {
  const replaced: Parameters<PendingEdits["replace"]>[0][] = [];
  const { artifact, doc, sync, type } = await scripted(artifactId(), undefined, (store) => ({
    ...store,
    replace(change) {
      replaced.push(change);
      return store.replace(change);
    },
  }));
  sync.socketOpened();
  const typed = type("typed");
  sync.frameWritten(updateFrame(typed));
  // The message came on a socket that closed without the refusal; the next one is refused bare.
  sync.refusalSeen(new Map([[doc.clientID, 0]]));
  sync.socketOpened();
  sync.frameWritten(updateFrame(typed));
  await sync.frameReceived(syncStatusFrame(false));

  expect(await sync.refused()).toEqual(outcome(0));

  expect(replaced).toEqual([]);
  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 1)]);
});

test("an update answered 0 with no close keeps its row, and a reload sends its very bytes again", async () => {
  const server = serverWith("shared", 100);
  const { artifact, doc, sync, type } = await scripted(artifactId(), Y.encodeStateAsUpdate(server));
  await admit(sync, false);
  sync.socketOpened();
  const typed = type(" kept");
  sync.frameWritten(updateFrame(typed));
  await sync.frameReceived(syncStatusFrame(false));
  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 1)]);
  // The reconnect's SyncStep2, which carries the update, is answered 0 too.
  sync.socketOpened();
  sync.frameWritten(syncStep2Frame(Y.encodeStateAsUpdate(doc)));
  await sync.frameReceived(syncStatusFrame(false));
  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 1)]);
  sync.destroy();

  const reloaded = await scripted(artifact, Y.encodeStateAsUpdate(server));
  await admit(reloaded.sync, false);

  expect(reloaded.sent).toEqual([typed]);
  reloaded.sync.socketOpened();
  reloaded.sync.frameWritten(updateFrame(typed));
  await reloaded.sync.frameReceived(syncStatusFrame(false));
  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 1)]);
});

test("an early Update that parks on the room is retired by its answer 1 without dropping the predecessor the reconnect will send", async () => {
  const { artifact, doc, sync, type } = await scripted();
  await admit(sync, false);
  sync.socketOpened();
  sync.frameWritten(updateFrame(type("predecessor")));
  // The room never took the predecessor. On reconnect the dependent Update reaches it before
  // the SyncStep2 that carries the predecessor, parks, and is answered 1.
  const dependent = type(" dependent");
  sync.socketOpened();
  sync.frameWritten(updateFrame(dependent));
  sync.frameWritten(syncStep2Frame(Y.encodeStateAsUpdate(doc)));
  await sync.frameReceived(syncStatusFrame(true));
  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 1)]);
  await sync.frameReceived(syncStatusFrame(true));
  expect(await rowsOf(artifact)).toEqual([]);
});

test("typing while the reconnect's SyncStep2 is held is retired by its own answer, not the SyncStep2's", async () => {
  const { artifact, doc, sync, type } = await scripted();
  await admit(sync, false);
  type("before reconnect");
  sync.socketOpened();
  sync.frameWritten(syncStep2Frame(Y.encodeStateAsUpdate(doc)));
  const after = type(" typed while held");
  sync.frameWritten(updateFrame(after));

  await sync.frameReceived(syncStatusFrame(true));
  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 2)]);
  await sync.frameReceived(syncStatusFrame(true));
  expect(await rowsOf(artifact)).toEqual([]);
});

for (const dependency of ["origin", "rightOrigin", "parent", "deletion"] as const) {
  test(`a refusal follows ${dependency} through rows the page has not applied, including their dependent rows`, async () => {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    const page = await scripted(artifact, Y.encodeStateAsUpdate(server));
    await admit(page.sync, false);
    const client = page.doc.clientID;
    const refusedAt = Y.getState(page.doc.store, client);
    changeOf(page.doc, (doc) => {
      if (dependency === "parent") {
        appendParagraph(doc, "refused");
      } else {
        typeInto(doc, "refused");
      }
    });
    const other = browserDoc(9901, page.doc);
    const dependent = changeOf(other, (doc) => {
      switch (dependency) {
        case "origin":
          typeInto(doc, " dependent");
          break;
        case "rightOrigin":
          // The insertion's parent and origin predate the refusal; only its rightOrigin is
          // excluded.
          paragraphText(doc).insert("shared".length, "dependent");
          break;
        case "parent": {
          const block = doc.getXmlFragment("prosemirror").get(1);
          if (!(block instanceof Y.XmlElement)) {
            throw new Error("the refused block is a paragraph");
          }
          block.setAttribute("id", "dependent");
          break;
        }
        case "deletion":
          paragraphText(doc).delete("shared".length, 1);
          break;
      }
    });
    await storedRow(artifact, 9901, dependent);
    // This row depends on the previous one's client clock, but neither has reached the page.
    await storedRow(
      artifact,
      9901,
      changeOf(other, (doc) => typeInto(doc, " later"))
    );
    const independent = changeOf(browserDoc(9902, server), (doc) => typeInto(doc, " kept"));
    const keptKey = await storedRow(artifact, 9902, independent);

    expect(await refuse(page.sync, [[client, refusedAt]])).toEqual(outcome(3));

    const rows = await (await storeFor(artifact, -1)).restoreRows();
    expect(rows.filter((row) => row.kind !== "recovery").map((row) => row.key)).toEqual([keptKey]);
    expect(
      rows.some((row) => carries(row.update, client, refusedAt) || carries(row.update, 9901))
    ).toBe(false);
  });
}

/** What the pages of the rows below record on each row they write. */
const keptWriter: RowWriter = {
  document: { issue: "INFRA-2", name: "Notes", slug: "notes-md" },
  login: "ada",
};

/** What a page of the rows below names on each row it writes: the count of the document's deletes
 *  its connection carries (none by default) and its writer (`keptWriter` by default); and what its
 *  sync judges by and keeps. */
interface PageOptions {
  deleteCount?: number;
  writer?: RowWriter;
  /** The blocks a restore, a recovery kept in memory and the backstop judge by, `noHeldBlocks` by
   *  default. */
  heldBlocks?: (doc: Y.Doc) => ReadonlySet<string>;
  /** Whether the page's document keeps what the sync's unanswered edits deleted, as the transport
   *  builds it (`gcFilter`, `mayCollect`). */
  retaining?: boolean;
  /**
   * Whether the sync runs the backstop on the frames that leave the page, as the transport's does
   * for a manifest with a content shape the page may not create, off by default. The page's
   * document then starts empty and retaining, as the transport's does, and fills at its first sync
   * (`connected`); each update the sync sends goes on the socket in an Update frame of its own, as
   * the transport's `send` writes it.
   */
  backstop?: boolean;
  /** Whether each local update of the page's document reaches the socket from an update listener
   *  registered before the sync's, as the provider writes it: the backstop then judges an edit's
   *  frame before the sync records the edit. */
  provider?: boolean;
}

/** A page `writerPage` started, with each update its sync sent and each report it gave. */
interface Page {
  doc: Y.Doc;
  sent: Uint8Array[];
  states: PendingState[];
  sync: PendingSync;
  /** Each frame that reached the page's socket, in order: each one `write` let through, and each
   *  one the backstop released. */
  wire: Uint8Array[];
  /** Each frame the backstop released (`writeHeld`), in order. */
  released: Uint8Array[];
  /** How many times the backstop reported a trip (`tripped`). */
  readonly trips: number;
  /** The outcome of each trip, in order. */
  outcomes: Promise<TripOutcome>[];
}

/** Hands `frame`, which a provider is about to write, to the socket as the transport does: the
 *  sync's `filterOutgoing` first, and `frameWritten` once the frame is on `wire`. */
function writeTo(sync: PendingSync, wire: Uint8Array[], frame: Uint8Array): void {
  const outgoing = sync.filterOutgoing(frame);
  if (outgoing !== undefined) {
    wire.push(outgoing);
    sync.frameWritten(outgoing);
  }
}

/**
 * A page of Yjs client `clientId` over `server`'s document, started as the transport starts one,
 * whose rows name what its `PageOptions` name, with each update its sync sent and each report it
 * gave. `wrapStore` stands in for its store, as `scripted`'s does.
 */
async function writerPage(
  artifact: string,
  clientId: number,
  server: Y.Doc,
  wrapStore: (store: PendingEdits) => PendingEdits = (store) => store,
  {
    deleteCount,
    writer = keptWriter,
    heldBlocks = noHeldBlocks,
    retaining = false,
    backstop = false,
    provider = false,
  }: PageOptions = {}
): Promise<Page> {
  let sync: PendingSync | undefined;
  const doc = new Y.Doc(
    retaining || backstop ? { gcFilter: () => sync?.mayCollect() ?? true } : undefined
  );
  doc.clientID = clientId;
  if (!backstop) {
    Y.applyUpdate(doc, Y.encodeStateAsUpdate(server), SERVER);
  }
  const store = wrapStore(await storeFor(artifact, clientId, deleteCount, writer));
  const sent: Uint8Array[] = [];
  const states: PendingState[] = [];
  const wire: Uint8Array[] = [];
  const released: Uint8Array[] = [];
  const outcomes: Promise<TripOutcome>[] = [];
  if (provider) {
    doc.on("update", (update: Uint8Array, origin: unknown) => {
      if (origin !== SERVER && sync !== undefined) {
        writeTo(sync, wire, updateFrame(update));
      }
    });
  }
  const started = startPendingSync({
    artifactId: artifact,
    deleteCount,
    doc,
    heldBlocks,
    onChange: (state) => states.push(state),
    remoteOrigin: SERVER,
    send: (update) => {
      sent.push(update);
      if (backstop && sync !== undefined) {
        writeTo(sync, wire, updateFrame(update));
      }
    },
    store: Promise.resolve(store),
    writer,
    ...(backstop
      ? {
          backstop: {
            writeHeld(frame: Uint8Array) {
              released.push(frame);
              wire.push(frame);
              return true;
            },
            tripped(outcome: Promise<TripOutcome>) {
              outcomes.push(outcome);
            },
          },
        }
      : {}),
  });
  sync = started;
  cleanups.push(() => started.destroy());
  return {
    doc,
    outcomes,
    released,
    sent,
    states,
    sync: started,
    get trips() {
      return outcomes.length;
    },
    wire,
  };
}

/**
 * A store of client `clientId` whose write of each row `fails` names is made, then undone, then
 * reported as failed: the row takes its seq from the store's own counter, as a row whose write the
 * browser refuses does, and the store holds no row under it.
 */
function failingWrites(
  store: PendingEdits,
  artifact: string,
  clientId: number,
  fails: (seq: number) => boolean
): PendingEdits {
  return {
    ...store,
    record(update) {
      const row = store.record(update);
      if (!fails(row.seq)) {
        return row;
      }
      return {
        seq: row.seq,
        written: row.written
          .then(() => store.drop([newFormKey(artifact, clientId, row.seq)]))
          .then(() => Promise.reject(new Error("write failed"))),
      };
    },
  };
}

test("a refused local edit whose write failed is kept in this tab's memory as a kept row that no admission sends", async () => {
  const logged = quietConsoleError();
  try {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    const client = 9401;
    const page = await writerPage(artifact, client, server, (store) =>
      failingWrites(store, artifact, client, () => true)
    );
    await admit(page.sync, false);
    const refusedAt = Y.getState(page.doc.store, client);
    changeOf(page.doc, (doc) => appendParagraph(doc, "refused"));

    expect(await refuse(page.sync, [[client, refusedAt]])).toEqual(outcome(1, true, 1, 1));

    const keptKey = newFormKey(artifact, client, 1);
    const recoveryKey = newFormKey(artifact, client, 2);
    const parked = (await readKeptRows(artifact, keptWriter.login)).rows.filter(
      (row) => row.parked
    );
    expect(parked.map((row) => [row.key, row.login, row.document])).toEqual([
      [keptKey, keptWriter.login, keptWriter.document],
    ]);
    expect(parked.every((row) => carries(row.update, client, refusedAt))).toBe(true);
    const listed = (await listKeptDocuments(keptWriter.login)).documents.find(
      (entry) => entry.artifactId === artifact
    );
    expect(listed?.rows.filter((row) => row.parked).map((row) => row.key)).toEqual([keptKey]);
    expect(page.states.at(-1)?.kept).toBe(1);
    // IndexedDB holds the recovery row alone, under a key of the client other than the kept row's.
    expect(await rowsOf(artifact)).toEqual([recoveryKey]);

    await admit(page.sync, true);
    await admit(page.sync, false);
    const next = await writerPage(artifact, 9402, server);
    const provided = sentByProvider(next.doc);
    await admit(next.sync, false);
    expect(
      [...page.sent, ...provided, ...next.sent].some((update) => carries(update, client, refusedAt))
    ).toBe(false);
    expect(shown(next.doc)).not.toContain("refused");
    await eventually("the new page's report of the kept row", () =>
      expect(next.states.at(-1)?.kept).toBe(1)
    );

    await discardPendingEdits([keptKey]);

    await eventually("the report of no kept row", () => expect(page.states.at(-1)?.kept).toBe(0));
    expect(await rowsOf(artifact)).toEqual([recoveryKey]);
    const left = (await readKeptRows(artifact, keptWriter.login)).rows;
    expect(left.map((row) => [row.key, row.parked])).toEqual([[recoveryKey, false]]);
    expect(left.some((row) => carries(row.update, client, refusedAt))).toBe(false);
  } finally {
    logged.mockRestore();
  }
});

// A store that refused a row's write, at a full quota say, is likely to refuse the refusal's
// transaction too: the stored rows stay as they were, and every refused row is kept in this tab's
// memory, the one whose write failed and a stored row of refused content alike, so the next
// admission in this tab sends none of them.
for (const stored of ["no stored row of refused content", "a stored row of refused content"]) {
  test(`a refused local edit whose write failed is kept in memory when the refusal's store transaction fails too: ${stored}`, async () => {
    const logged = quietConsoleError();
    try {
      const artifact = artifactId();
      const server = serverWith("shared", 100);
      const client = 9501;
      const page = await writerPage(artifact, client, server, (store) =>
        abortingReplace(failingWrites(store, artifact, client, (seq) => seq === 2))
      );
      await admit(page.sync, false);
      const refusedStored = stored === "a stored row of refused content";
      // The stored row is the refused edit, or an edit before it that it does not build on; the
      // row whose write fails is an edit that continues the refused edit's clock, or that edit.
      const firstAt = Y.getState(page.doc.store, client);
      changeOf(page.doc, (doc) =>
        refusedStored ? appendParagraph(doc, "refused") : typeInto(doc, " a")
      );
      await eventually("the first row stored", async () =>
        expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, client, 1)])
      );
      const before = await storedRowsOf(artifact);
      const secondAt = Y.getState(page.doc.store, client);
      changeOf(page.doc, (doc) =>
        refusedStored ? typeInto(doc, " c") : appendParagraph(doc, "refused")
      );
      const refusedAt = refusedStored ? firstAt : secondAt;

      const answered = await refuse(page.sync, [[client, refusedAt]]);
      const kept = (await readKeptRows(artifact, keptWriter.login)).rows.filter(
        (row) => row.parked
      );

      expect({ answered, kept: kept.map((row) => row.key) }).toEqual({
        answered: refusedStored ? outcome(2, true, 2, 2) : outcome(1, true, 1, 1),
        kept: refusedStored
          ? [newFormKey(artifact, client, 1), newFormKey(artifact, client, 2)]
          : [newFormKey(artifact, client, 2)],
      });
      expect(kept.every((row) => carries(row.update, client, refusedAt))).toBe(true);
      // No recovery row, and the first row as it was: not parked where it holds refused content.
      expect(await storedRowsOf(artifact)).toEqual(before);
    } finally {
      logged.mockRestore();
    }
  });
}

/**
 * Opens what `open` opens, with a `close` that closes each IndexedDB connection it opened, as a
 * browser closes a tab's connections when the site's data is cleared or its backing store fails:
 * every transaction of a closed connection, of either mode, throws as it is created.
 */
async function withClosableConnections<T>(
  open: () => Promise<T>
): Promise<{ opened: T; close(): void }> {
  const factory = Object.getPrototypeOf(indexedDB) as IDBFactory;
  const original = factory.open;
  const connections: IDBDatabase[] = [];
  const opening = spyOn(factory, "open").mockImplementation(function (
    this: IDBFactory,
    ...args: Parameters<IDBFactory["open"]>
  ) {
    const request = original.apply(this, args);
    request.addEventListener("success", () => connections.push(request.result));
    return request;
  });
  try {
    return {
      close: () => {
        for (const connection of connections) connection.close();
      },
      opened: await open(),
    };
  } finally {
    opening.mockRestore();
  }
}

/** A writable page of client `clientId` over `server`'s document whose store's connections
 *  `close` closes, its rows naming what `options` names (`writerPage`). */
async function closablePage(
  artifact: string,
  clientId: number,
  server: Y.Doc,
  options: PageOptions = {}
) {
  const { opened: page, close } = await withClosableConnections(() =>
    writerPage(artifact, clientId, server, undefined, options)
  );
  await admit(page.sync, false);
  return { close, page };
}

/** Writes `page`'s reconnect SyncStep2, holding all it holds that `server` lacks, and the server's
 *  answer 0 to it: the update that carries every edit since `server`'s state, refused whole. */
async function refuseStep2(page: { doc: Y.Doc; sync: PendingSync }, server: Y.Doc) {
  page.sync.socketOpened();
  page.sync.frameWritten(
    syncStep2Frame(Y.encodeStateAsUpdate(page.doc, Y.encodeStateVector(server)))
  );
  await page.sync.frameReceived(syncStatusFrame(false));
}

// An edit typed after the store's connection closed takes a seq whose write fails, and the refusal
// can read no stored row: the page still holds the edit, and keeps it in this tab's memory under
// that seq.
test("a refused edit typed after the store's connection closed is kept in this tab's memory, listed parked, and Discard removes it", async () => {
  const logged = quietConsoleError();
  try {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    const client = 9601;
    const { close, page } = await closablePage(artifact, client, server);
    close();
    const refusedAt = Y.getState(page.doc.store, client);
    changeOf(page.doc, (doc) => appendParagraph(doc, "refused"));

    expect(await refuse(page.sync, [[client, refusedAt]])).toEqual(outcome(1, true, 1, 1));

    const key = newFormKey(artifact, client, 1);
    const read = (await readKeptRows(artifact, keptWriter.login)).rows;
    expect(read.map((row) => [row.key, row.parked])).toEqual([[key, true]]);
    expect(read.every((row) => carries(row.update, client, refusedAt))).toBe(true);
    const listed = (await listKeptDocuments(keptWriter.login)).documents.find(
      (entry) => entry.artifactId === artifact
    );
    expect(listed?.rows.map((row) => [row.key, row.parked])).toEqual([[key, true]]);

    await discardPendingEdits([key]);

    expect((await readKeptRows(artifact, keptWriter.login)).rows).toEqual([]);
  } finally {
    logged.mockRestore();
  }
});

// B1 committed before the close and B2, which builds on it, after: both are kept in this tab's
// memory, though the store, which the refusal could not read, still holds B1's row unparked. The
// next admission in this tab, on a connection that works, parks that row and does not send it,
// and sends it no more where that park's write fails.
for (const park of ["commits", "fails"] as const) {
  test(`a refused edit whose row committed before the store's connection closed is kept in this tab, and the next admission in this tab does not send its stored row, whose park ${park}`, async () => {
    const logged = quietConsoleError();
    try {
      const artifact = artifactId();
      const server = serverWith("shared", 100);
      const client = 9611;
      const { close, page } = await closablePage(artifact, client, server);
      const refusedAt = Y.getState(page.doc.store, client);
      changeOf(page.doc, (doc) => appendParagraph(doc, "refused"));
      const b1 = newFormKey(artifact, client, 1);
      await eventually("B1's row stored", async () => expect(await rowsOf(artifact)).toEqual([b1]));
      close();
      changeOf(page.doc, (doc) => {
        const text = blockText(doc, 1);
        text.insert(text.length, " and more");
      });

      expect(await refuse(page.sync, [[client, refusedAt]])).toEqual(outcome(2, true, 2, 2));
      // The store holds B1's row as it was: not parked.
      expect((await storedRowsOf(artifact)).map((row) => [row.seq, row.parked])).toEqual([
        [1, undefined],
      ]);

      const next = await writerPage(artifact, 9612, server, (store) =>
        park === "commits"
          ? store
          : { ...store, park: () => Promise.reject(new Error("park refused")) }
      );
      const provided = sentByProvider(next.doc);
      await admit(next.sync, false);

      expect([...next.sent, ...provided].some((update) => carries(update, client, refusedAt))).toBe(
        false
      );
      expect(shown(next.doc)).not.toContain("refused");
      expect((await storedRowsOf(artifact)).map((row) => [row.seq, row.parked])).toEqual([
        [1, park === "commits" ? true : undefined],
      ]);
      // B1 is listed and counted as kept whether or not its stored copy parked: no admission of
      // this tab sends it.
      const read = (await readKeptRows(artifact, keptWriter.login)).rows;
      expect(read.map((row) => [row.key, row.parked])).toEqual([
        [b1, true],
        [newFormKey(artifact, client, 2), true],
      ]);
      await eventually("the next page's count of B1 and B2 as kept", () =>
        expect(next.states.at(-1)).toMatchObject({ count: 0, kept: 2 })
      );
    } finally {
      logged.mockRestore();
    }
  });
}

// The row of an earlier page that this page restored holds the refused content. The refusal cannot
// read the store, but the page holds the row's bytes: the row is kept in this tab's memory, and
// the next admission in this tab parks the stored row and does not send it.
test("a refused restored row of an earlier page on a store that cannot be read is kept in this tab, and the next admission in this tab parks it", async () => {
  const logged = quietConsoleError();
  try {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    const refused = changeOf(browserDoc(9621, server), (doc) => appendParagraph(doc, "refused"));
    const key = await storedRow(artifact, 9621, refused);
    const { close, page } = await closablePage(artifact, 9622, server);
    expect(page.sent).toEqual([refused]);
    close();

    expect(await refuse(page.sync, [[9621, 0]])).toEqual(outcome(1, true, 1, 1));
    expect(
      (await readKeptRows(artifact, keptWriter.login)).rows.map((row) => [row.key, row.parked])
    ).toEqual([[key, true]]);

    const next = await writerPage(artifact, 9623, server);
    await admit(next.sync, false);

    expect(next.sent).toEqual([]);
    expect(shown(next.doc)).not.toContain("refused");
    expect(
      (await readKeptRows(artifact, keptWriter.login)).rows.map((row) => [row.key, row.parked])
    ).toEqual([[key, true]]);
  } finally {
    logged.mockRestore();
  }
});

// A recovery row this page restored is sent as the diff its application made, which leaves out
// what the document already held. A refusal of its content on a store that cannot be read keeps it
// in this tab's memory as the bytes it was stored as, as a refusal on a store that can be read
// does: where the stored row has gone with the site's data, the copy still holds the whole row.
test("a refused restored recovery row on a store that cannot be read is kept in this tab with the bytes it was stored as", async () => {
  const logged = quietConsoleError();
  try {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    const recovered = browserDoc(8301, server);
    typeInto(recovered, " recovered");
    const recovery = Y.encodeStateAsUpdate(recovered);
    const key = await storedRecovery(artifact, 8301, recovery);
    const { close, page } = await closablePage(artifact, 9721, server);
    expect(shown(page.doc)).toContain("shared recovered");
    close();
    await deleteStoredRowsOf(artifact);

    expect(await refuse(page.sync, [[8301, 0]])).toEqual(outcome(0, true, 0, 0));

    const kept = (await readKeptRows(artifact, keptWriter.login)).rows;
    expect(kept.map((row) => [row.key, row.parked])).toEqual([[key, true]]);
    expect(kept[0]?.update).toEqual(recovery);
  } finally {
    logged.mockRestore();
  }
});

// An update the editor derived, held unanswered and never stored, here a heading's id, joins the
// closure of a refusal on a store that cannot be read, as it joins one on a store that can: the
// refusal of it takes it off what the page holds unanswered, which changes what the page sends.
test("a held update in the closure of a refusal on a store that cannot be read goes with the refusal", async () => {
  const logged = quietConsoleError();
  try {
    const artifact = artifactId();
    const server = serverWithHeading(100);
    const client = 9731;
    const { close, page } = await closablePage(artifact, client, server);
    close();
    const stampedAt = Y.getState(page.doc.store, client);
    stampHeadingId(page.doc);
    expect(await rowsOf(artifact)).toEqual([]);

    expect(await refuse(page.sync, [[client, stampedAt]])).toEqual(outcome(0, true, 0, 0));
  } finally {
    logged.mockRestore();
  }
});

// An earlier page's row that this page restored holds no refused content, and travels in the
// refused SyncStep2 beside the refused edit, so the server never took it; its stored row then goes
// with the site's data. The recovery update kept in this tab's memory carries it to the next
// admission in this tab, which sends it.
test("an unrefused restored row the server never took is sent by the next admission in this tab after a refusal on a store whose rows were deleted", async () => {
  const logged = quietConsoleError();
  try {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    const restored = changeOf(browserDoc(9671, server), (doc) => typeInto(doc, " restored"));
    await storedRow(artifact, 9671, restored);
    const client = 9672;
    const { close, page } = await closablePage(artifact, client, server);
    expect(page.sent).toEqual([restored]);
    close();
    await deleteStoredRowsOf(artifact);
    const refusedAt = Y.getState(page.doc.store, client);
    changeOf(page.doc, (doc) => appendParagraph(doc, "refused"));
    await refuseStep2(page, server);

    expect(await refuse(page.sync, [[client, refusedAt]])).toEqual(outcome(1, true, 1, 1));

    const next = await writerPage(artifact, 9673, server);
    const provided = sentByProvider(next.doc);
    await admit(next.sync, false);

    expect(provided.some((update) => carries(update, 9671))).toBe(true);
    expect(provided.some((update) => carries(update, client, refusedAt))).toBe(false);
    expect(shown(next.doc)).toContain("shared restored");
    expect(shown(next.doc)).not.toContain(">refused<");
  } finally {
    logged.mockRestore();
  }
});

// An edit that holds no refused content travels in the refused SyncStep2 beside the refused one,
// so the server never took it, and the store that would hold it cannot be read: its write failed
// (A2), its row survives in the store, or its row may have gone with the site's data (A). The
// recovery update kept in this tab's memory carries it to the next admission in this tab, which
// records, stores and sends it once; where its row survives, the restore of that row sends its
// bytes too, which carry the same Yjs structs, so the server takes them once.
for (const unrefused of [
  "its write failed",
  "its row survives",
  "its row was deleted with the site's data",
] as const) {
  test(`an unrefused edit the server never took is sent by the next admission in this tab after a refusal on a store that cannot be read: ${unrefused}`, async () => {
    const logged = quietConsoleError();
    try {
      const artifact = artifactId();
      const server = serverWith("shared", 100);
      const client = 9631;
      const { close, page } = await closablePage(artifact, client, server);
      const unrefusedAt = Y.getState(page.doc.store, client);
      if (unrefused === "its write failed") {
        close();
      }
      const typed = changeOf(page.doc, (doc) => typeInto(doc, " unrefused"));
      if (unrefused !== "its write failed") {
        await eventually("the unrefused edit's row stored", async () =>
          expect(await rowsOf(artifact)).toHaveLength(1)
        );
        close();
      }
      if (unrefused === "its row was deleted with the site's data") {
        await deleteStoredRowsOf(artifact);
      }
      const refusedAt = Y.getState(page.doc.store, client);
      changeOf(page.doc, (doc) => appendParagraph(doc, "refused"));
      await refuseStep2(page, server);

      expect(await refuse(page.sync, [[client, refusedAt]])).toEqual(outcome(1, true, 1, 1));

      const next = await writerPage(artifact, 9632, server);
      const provided = sentByProvider(next.doc);
      await admit(next.sync, false);

      // Counted from before the admission: the recovery, recorded as the page's own edit, once,
      // and the surviving row's own bytes, once.
      expect(provided).toHaveLength(1);
      expect(carries(provided[0] ?? Uint8Array.of(), client, unrefusedAt)).toBe(true);
      expect(next.sent).toEqual(unrefused === "its row survives" ? [typed] : []);
      expect([...provided, ...next.sent].some((update) => carries(update, client, refusedAt))).toBe(
        false
      );
      expect(shown(next.doc)).toContain("shared unrefused");
      expect(shown(next.doc)).not.toContain(">refused<");
      await eventually("the next page's row of the unrefused edit", async () =>
        expect(
          (await storedRowsOf(artifact)).some(
            (row) =>
              row.clientId === 9632 &&
              row.parked === undefined &&
              carries(row.update as Uint8Array, client, unrefusedAt)
          )
        ).toBe(true)
      );
      expect(
        (await readKeptRows(artifact, keptWriter.login)).rows
          .filter((row) => row.parked)
          .map((row) => row.key[1])
      ).toEqual([client]);
    } finally {
      logged.mockRestore();
    }
  });
}

/** Refuses, on a page of client `client` whose store's connections closed, a SyncStep2 that holds
 *  an unrefused edit whose write failed and a refused edit after it: the refusal keeps in this
 *  tab's memory a recovery update that carries the unrefused edit, for the login and the count of
 *  deletes the page's `options` name. */
async function refusedBesideAFailedWrite(
  artifact: string,
  server: Y.Doc,
  client: number,
  options: PageOptions = {}
) {
  const { close, page } = await closablePage(artifact, client, server, options);
  close();
  const unrefusedAt = Y.getState(page.doc.store, client);
  changeOf(page.doc, (doc) => typeInto(doc, " unrefused"));
  const refusedAt = Y.getState(page.doc.store, client);
  changeOf(page.doc, (doc) => appendParagraph(doc, "refused"));
  await refuseStep2(page, server);
  expect(await refuse(page.sync, [[client, refusedAt]])).toEqual(outcome(1, true, 1, 1));
  return { refusedAt, unrefusedAt };
}

// The recovery a refusal kept in this tab's memory is taken before the stored rows are read, so a
// next page whose store cannot be read either still records and sends what it carries.
test("the recovery a refusal kept in this tab is sent by the next admission though its store cannot be read either", async () => {
  const logged = quietConsoleError();
  try {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    const client = 9651;
    const { refusedAt, unrefusedAt } = await refusedBesideAFailedWrite(artifact, server, client);
    const { opened: next, close } = await withClosableConnections(() =>
      writerPage(artifact, 9652, server)
    );
    close();
    const provided = sentByProvider(next.doc);
    await admit(next.sync, false);

    expect(provided.some((update) => carries(update, client, unrefusedAt))).toBe(true);
    expect(provided.some((update) => carries(update, client, refusedAt))).toBe(false);
    expect(shown(next.doc)).toContain("shared unrefused");
  } finally {
    logged.mockRestore();
  }
});

// A read-only admission sends nothing, since its socket's server drops what it sends, so the
// recovery waits in this tab's memory for the next writable admission, which sends what it carries.
test("a read-only admission leaves the recovery a refusal kept in this tab, and the next writable admission sends it", async () => {
  const logged = quietConsoleError();
  try {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    const client = 9661;
    const { unrefusedAt } = await refusedBesideAFailedWrite(artifact, server, client);
    const next = await writerPage(artifact, 9662, server);
    const provided = sentByProvider(next.doc);

    await admit(next.sync, true);

    expect(provided).toEqual([]);
    expect(shown(next.doc)).not.toContain("unrefused");

    await admit(next.sync, false);

    expect(provided.some((update) => carries(update, client, unrefusedAt))).toBe(true);
    expect(shown(next.doc)).toContain("shared unrefused");
  } finally {
    logged.mockRestore();
  }
});

// A recovery a refusal kept in this tab carries the typing of the login whose page kept it: a
// writable admission of another login in this tab leaves it, and the next writable admission of
// its own login sends what it carries.
test("a recovery a refusal kept in this tab for one login is applied only by that login's next writable admission", async () => {
  const logged = quietConsoleError();
  try {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    const client = 9681;
    const { unrefusedAt } = await refusedBesideAFailedWrite(artifact, server, client);
    const other = await writerPage(artifact, 9682, server, undefined, {
      writer: { ...keptWriter, login: "bea" },
    });
    const providedToOther = sentByProvider(other.doc);
    await admit(other.sync, false);

    expect(providedToOther.some((update) => carries(update, client, unrefusedAt))).toBe(false);
    expect(shown(other.doc)).not.toContain("unrefused");

    const own = await writerPage(artifact, 9683, server);
    const providedToOwn = sentByProvider(own.doc);
    await admit(own.sync, false);

    expect(providedToOwn.some((update) => carries(update, client, unrefusedAt))).toBe(true);
    expect(shown(own.doc)).toContain("shared unrefused");
  } finally {
    logged.mockRestore();
  }
});

// A recovery a refusal kept in this tab holds the document as it stood at the count of deletes the
// page's connection carried: an admission at another count, after the document was deleted and
// restored, leaves it, and the next writable admission at its own count sends what it carries.
test("a recovery a refusal kept in this tab at one delete count is not applied by an admission at another", async () => {
  const logged = quietConsoleError();
  try {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    const client = 9691;
    const { unrefusedAt } = await refusedBesideAFailedWrite(artifact, server, client, {
      deleteCount: 0,
    });
    const later = await writerPage(artifact, 9692, server, undefined, { deleteCount: 1 });
    const providedToLater = sentByProvider(later.doc);
    await admit(later.sync, false);

    expect(providedToLater.some((update) => carries(update, client, unrefusedAt))).toBe(false);
    expect(shown(later.doc)).not.toContain("unrefused");

    const same = await writerPage(artifact, 9693, server, undefined, { deleteCount: 0 });
    const providedToSame = sentByProvider(same.doc);
    await admit(same.sync, false);

    expect(providedToSame.some((update) => carries(update, client, unrefusedAt))).toBe(true);
    expect(shown(same.doc)).toContain("shared unrefused");
  } finally {
    logged.mockRestore();
  }
});

// A SyncStep2 answered 1 takes the edits it answered off the unanswered ones before it asks the
// store for anything, and asks no clear of an edit whose write failed: on a store whose connection
// closed, the editor's repair made while they were unanswered goes out though the store refuses
// the drop of a restored row.
for (const restored of [false, true]) {
  test(`a SyncStep2 answered 1 on a store whose connection closed asks no clear of an edit whose write failed, and sends the repair made while it was unanswered${restored ? ", beside a restored row" : ""}`, async () => {
    const logged = quietConsoleError();
    try {
      const artifact = artifactId();
      const server = serverWithRequirement("Edit the requirement body.");
      const requirement = requirementOf(server);
      const invalid = bareItemInRequirement(7001, server);
      if (restored) {
        await storedRow(artifact, 7001, invalid);
      }
      const clears: number[] = [];
      const { opened: page, close } = await withClosableConnections(async () => {
        const opened = await retainingPage(artifact, server, (store) => ({
          ...store,
          clearThrough(seq) {
            clears.push(seq);
            return store.clearThrough(seq);
          },
        }));
        await admit(opened.sync, false);
        return opened;
      });
      expect(page.sent).toEqual(restored ? [invalid] : []);
      close();
      changeOf(page.doc, (doc) => appendParagraph(doc, "Typed after the close."));
      const repair = repairFirstBlock(page.doc);
      expect(page.sync.filterOutgoing(updateFrame(repair))).toBeUndefined();

      page.sync.socketOpened();
      page.sync.frameWritten(
        syncStep2Frame(Y.encodeStateAsUpdate(page.doc, Y.encodeStateVector(server)))
      );
      await page.sync.frameReceived(syncStatusFrame(true));

      expect(clears).toEqual([]);
      expect(page.sent).toHaveLength(restored ? 2 : 1);
      expect(deletes(page.sent.at(-1) ?? Uint8Array.of(0, 0), requirement)).toBe(true);
    } finally {
      logged.mockRestore();
    }
  });
}

// A store that refused an unrefused edit's write, and then the refusal's own transaction, holds no
// recovery row and parks no refused row: the recovery update kept in this tab's memory carries the
// unrefused edit to the next admission in this tab, which records, stores and sends it, and the
// refused row, kept in this tab's memory too, is parked there and not sent.
test("an unrefused edit whose write failed is sent by the next admission in this tab when the refusal's store transaction fails too, and the refused stored row is not", async () => {
  const logged = quietConsoleError();
  try {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    const client = 9641;
    const page = await writerPage(artifact, client, server, (store) =>
      abortingReplace(failingWrites(store, artifact, client, (seq) => seq === 1))
    );
    await admit(page.sync, false);
    const unrefusedAt = Y.getState(page.doc.store, client);
    changeOf(page.doc, (doc) => typeInto(doc, " unrefused"));
    const refusedAt = Y.getState(page.doc.store, client);
    changeOf(page.doc, (doc) => appendParagraph(doc, "refused"));
    await eventually("the refused edit's row stored", async () =>
      expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, client, 2)])
    );
    await refuseStep2(page, server);

    expect(await refuse(page.sync, [[client, refusedAt]])).toEqual(outcome(1, true, 1, 1));

    const next = await writerPage(artifact, 9642, server);
    const provided = sentByProvider(next.doc);
    await admit(next.sync, false);

    expect(provided.some((update) => carries(update, client, unrefusedAt))).toBe(true);
    expect([...next.sent, ...provided].some((update) => carries(update, client, refusedAt))).toBe(
      false
    );
    expect(shown(next.doc)).toContain("shared unrefused");
    expect(shown(next.doc)).not.toContain(">refused<");
    expect(
      (await storedRowsOf(artifact))
        .filter((row) => row.clientId === client)
        .map((row) => [row.seq, row.parked])
    ).toEqual([[2, true]]);
  } finally {
    logged.mockRestore();
  }
});

// After the store's connection closed, an edit's write fails and leaves no row: its answer asks
// the store for no clear, and the editor's repair made while it was unanswered goes out.
test("an edit whose write failed asks no clear of the store at its answer 1, and the repair made while it was unanswered is sent", async () => {
  const logged = quietConsoleError();
  try {
    const artifact = artifactId();
    const server = serverWithRequirement("Edit the requirement body.");
    const requirement = requirementOf(server);
    const clears: number[] = [];
    const { opened: page, close } = await withClosableConnections(async () => {
      const opened = await retainingPage(artifact, server, (store) => ({
        ...store,
        clear(seq) {
          clears.push(seq);
          return store.clear(seq);
        },
      }));
      await admit(opened.sync, false);
      return opened;
    });
    close();
    const typed = changeOf(page.doc, (doc) => appendParagraph(doc, "Typed after the close."));
    const repair = repairFirstBlock(page.doc);
    expect(page.sync.filterOutgoing(updateFrame(repair))).toBeUndefined();

    page.sync.socketOpened();
    page.sync.frameWritten(updateFrame(typed));
    await page.sync.frameReceived(syncStatusFrame(true));

    expect(clears).toEqual([]);
    expect(page.sent).toHaveLength(1);
    expect(deletes(page.sent[0] ?? Uint8Array.of(0, 0), requirement)).toBe(true);
  } finally {
    logged.mockRestore();
  }
});

// An edit stored before the close is answered after it: the store refuses the clear, and the
// editor's repair made while the edit was unanswered goes out all the same.
test("an edit stored before the store's connection closed is answered 1 after it, and the repair made while it was unanswered is sent though the clear fails", async () => {
  const logged = quietConsoleError();
  try {
    const artifact = artifactId();
    const server = serverWithRequirement("Edit the requirement body.");
    const requirement = requirementOf(server);
    const clears: number[] = [];
    const { opened: page, close } = await withClosableConnections(async () => {
      const opened = await retainingPage(artifact, server, (store) => ({
        ...store,
        clear(seq) {
          clears.push(seq);
          return store.clear(seq);
        },
      }));
      await admit(opened.sync, false);
      return opened;
    });
    const typed = changeOf(page.doc, (doc) => appendParagraph(doc, "Typed before the close."));
    await eventually("the edit's row stored", async () =>
      expect(await rowsOf(artifact)).toHaveLength(1)
    );
    close();
    const repair = repairFirstBlock(page.doc);
    expect(page.sync.filterOutgoing(updateFrame(repair))).toBeUndefined();

    page.sync.socketOpened();
    page.sync.frameWritten(updateFrame(typed));
    await page.sync.frameReceived(syncStatusFrame(true));

    expect(clears).toEqual([1]);
    expect(page.sent).toHaveLength(1);
    expect(deletes(page.sent[0] ?? Uint8Array.of(0, 0), requirement)).toBe(true);
  } finally {
    logged.mockRestore();
  }
});

for (const answer of ["covered", "not applied", "written before recovery"] as const) {
  test(`a recovery diff whose answer was lost is retired by a reconnect SyncStep2 only when covered and answered 1: ${answer}`, async () => {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    const recovered = browserDoc(9701, server);
    typeInto(recovered, " recovered");
    const key = await storedRecovery(artifact, 9701, Y.encodeStateAsUpdate(recovered));
    const page = await scripted(artifact, Y.encodeStateAsUpdate(server));
    const provided = sentByProvider(page.doc);
    page.sync.socketOpened();
    if (answer === "written before recovery") {
      page.sync.frameWritten(syncStep2Frame(Y.encodeStateAsUpdate(page.doc)));
    }
    await admit(page.sync, false);
    expect(provided).toHaveLength(1);
    page.sync.frameWritten(updateFrame(provided[0]));
    expect(await rowsOf(artifact)).toEqual([key]);

    if (answer !== "written before recovery") {
      // The socket closed before the diff's answer reached the page. The reconnect carries the
      // recovery content in its SyncStep2, rather than sending that diff a second time.
      page.sync.socketOpened();
      page.sync.frameWritten(syncStep2Frame(Y.encodeStateAsUpdate(page.doc)));
    }
    await page.sync.frameReceived(syncStatusFrame(answer !== "not applied"));

    expect(await rowsOf(artifact)).toEqual(answer === "covered" ? [] : [key]);
  });
}

test("a recovery row already held through an unanswered local edit is sent and kept until the server answers, not retired from local state", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const page = await scripted(artifact, Y.encodeStateAsUpdate(server));
  page.type(" recovered");
  const recovery = Y.encodeStateAsUpdate(page.doc);
  const key = await storedRecovery(artifact, 9702, recovery);
  const before = await rowsOf(artifact);
  const provided = sentByProvider(page.doc);

  await admit(page.sync, false);

  expect(provided).toEqual([]);
  expect(page.sent).toEqual([recovery]);
  expect(await rowsOf(artifact)).toEqual(before);
  expect(before).toContainEqual(key);
  page.sync.socketOpened();
  page.sync.frameWritten(updateFrame(recovery));
  await page.sync.frameReceived(syncStatusFrame(false));
  expect(await rowsOf(artifact)).toEqual(before);
  page.sync.socketOpened();
  page.sync.frameWritten(syncStep2Frame(Y.encodeStateAsUpdate(page.doc)));
  await page.sync.frameReceived(syncStatusFrame(true));
  expect(await rowsOf(artifact)).toEqual([]);
});

test("a recovery row cuts a collected struct that spans the refused clock, so it holds no refused clock", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const page = await retainingPage(artifact, server);
  await admit(page.sync, false);
  const client = page.doc.clientID;
  changeOf(page.doc, (doc) => appendParagraph(doc, "own"));
  const peer = browserDoc(9801, page.doc);
  const refusedAt = Y.getState(page.doc.store, client);
  changeOf(page.doc, (doc) => {
    const text = blockText(doc, 1);
    text.insert(text.length, " refused");
  });
  await eventually("both rows stored", async () => expect(await rowsOf(artifact)).toHaveLength(2));
  // Another page deletes the paragraph, refused text and all; that remote transaction collects
  // it, and Yjs merges the page's own clocks on both sides of the refused one into one struct.
  Y.applyUpdate(
    page.doc,
    changeOf(peer, (doc) => doc.getXmlFragment("prosemirror").delete(1, 1)),
    SERVER
  );
  const spanning = itemAt(page.doc, client, refusedAt);
  expect(spanning).toBeInstanceOf(Y.GC);
  expect(spanning?.id.clock).toBeLessThan(refusedAt);

  expect(await refuse(page.sync, [[client, refusedAt]])).toEqual(outcome(1));

  const ownStructs = Y.decodeUpdate(await recoveryUpdate(artifact)).structs.filter(
    (struct) => struct.id.client === client
  );
  expect(ownStructs.length).toBeGreaterThan(0);
  for (const struct of ownStructs) {
    expect(struct.id.clock + struct.length).toBeLessThanOrEqual(refusedAt);
  }
  page.sync.destroy();

  const reloaded = await scripted(artifact, Y.encodeStateAsUpdate(server));
  const provided = sentByProvider(reloaded.doc);
  await admit(reloaded.sync, false);
  const sent = [...provided, ...reloaded.sent];
  expect(sent.length).toBeGreaterThan(0);
  expect(sent.some((update) => carries(update, client, refusedAt))).toBe(false);
  expect(Y.getState(reloaded.doc.store, client)).toBeLessThanOrEqual(refusedAt);
});

// A writable admission restores the rows other tabs and earlier pages left and sends them under
// this page's version, which the server's gate does not refuse. A row a page wrote before a list
// reached a requirement, which deletes that requirement, would erase the list: the restore judges
// each row on a copy of the document by the blocks it holds that this page reads and may not
// create (`heldBlocks`), and parks one after which a block is missing.

/** A document holding two requirements of a paragraph each, the first `r-held`. */
const TWO_REQUIREMENTS = [
  ":::requirement{#r-held}",
  "The held requirement's words.",
  ":::",
  "",
  ":::requirement{#r-plain}",
  "A paragraph-only requirement.",
  ":::",
  "",
].join("\n");

/** The blocks a page of the release that reads a list in a requirement and creates none may not
 *  erase (`heldBlockIds`). */
function readerHeldBlocks(doc: Y.Doc): ReadonlySet<string> {
  return heldBlockIds(readerBlockSchema, doc);
}

/** The document before the list, and the server's document after a writer of the wider rule put
 *  a list in its first requirement. */
async function listReachedRequirement(): Promise<{ base: Y.Doc; server: Y.Doc }> {
  const base = await widenedYDoc(TWO_REQUIREMENTS);
  const server = browserDoc(100, base);
  changeOf(server, (doc) => {
    const requirement = doc.getXmlFragment("prosemirror").get(0);
    if (!(requirement instanceof Y.XmlElement)) {
      throw new Error("the document's first block is the requirement");
    }
    const paragraph = new Y.XmlElement("paragraph");
    paragraph.setAttribute("blockId", "p-listed");
    paragraph.insert(0, [new Y.XmlText("A listed line.")]);
    const item = new Y.XmlElement("list_item");
    item.setAttribute("blockId", "i-listed");
    item.insert(0, [paragraph]);
    const list = new Y.XmlElement("bullet_list");
    list.setAttribute("blockId", "l-listed");
    list.insert(0, [item]);
    requirement.insert(requirement.length, [list]);
  });
  expect(readerHeldBlocks(server)).toEqual(new Set(["r-held"]));
  return { base, server };
}

/** The deletion of the document's block at `index`, as a page makes it. */
function deletesBlock(index: number): (doc: Y.Doc) => void {
  return (doc) => doc.getXmlFragment("prosemirror").delete(index, 1);
}

test("a writable admission's restore parks a row of another client that deletes a requirement holding a list, written before the list reached its page: not applied, not sent, kept, counted and listed", async () => {
  const artifact = artifactId();
  const { base, server } = await listReachedRequirement();
  const key = await storedRow(artifact, 7001, changeOf(browserDoc(7001, base), deletesBlock(0)));
  const page = await scripted(artifact, Y.encodeStateAsUpdate(server), undefined, readerHeldBlocks);
  const provided = sentByProvider(page.doc);

  await admit(page.sync, false);

  expect(readerHeldBlocks(page.doc)).toEqual(new Set(["r-held"]));
  expect(shown(page.doc)).toContain("A listed line.");
  expect(page.sent).toEqual([]);
  expect(provided).toEqual([]);
  expect(await rowsOf(artifact)).toEqual([key]);
  expect((await storedRowsOf(artifact)).map((row) => row.parked)).toEqual([true]);
  expect(page.states.at(-1)).toEqual({ count: 0, kept: 1, readOnly: false, stored: true });
  expect(
    (await readKeptRows(artifact, undefined)).rows.map((row) => [row.key, row.parked])
  ).toEqual([[key, true]]);
});

test("a writable admission's restore parks a recovery row of another client that carries such a deletion, and the deletion's own row beside it: neither applied nor sent, both kept and listed", async () => {
  const artifact = artifactId();
  const { base, server } = await listReachedRequirement();
  const stale = browserDoc(7001, base);
  const ordinary = await storedRow(artifact, 7001, changeOf(stale, deletesBlock(0)));
  const recovery = await storedRecovery(artifact, 7002, Y.encodeStateAsUpdate(stale));
  const page = await scripted(artifact, Y.encodeStateAsUpdate(server), undefined, readerHeldBlocks);
  const provided = sentByProvider(page.doc);

  await admit(page.sync, false);

  expect(readerHeldBlocks(page.doc)).toEqual(new Set(["r-held"]));
  expect(shown(page.doc)).toContain("A listed line.");
  expect(page.sent).toEqual([]);
  expect(provided).toEqual([]);
  expect(sortedKeys(await rowsOf(artifact))).toEqual(sortedKeys([ordinary, recovery]));
  expect((await storedRowsOf(artifact)).map((row) => row.parked)).toEqual([true, true]);
  expect(page.states.at(-1)).toEqual({ count: 0, kept: 2, readOnly: false, stored: true });
  expect(
    sortedKeys(
      (await readKeptRows(artifact, undefined)).rows
        .filter((row) => row.parked)
        .map((row) => row.key)
    )
  ).toEqual(sortedKeys([ordinary, recovery]));
});

test("a writable admission's restore applies and sends a row that types inside a requirement holding a list, and one that deletes a paragraph-only requirement", async () => {
  const artifact = artifactId();
  const { server } = await listReachedRequirement();
  const typing = changeOf(browserDoc(7001, server), (doc) => {
    const requirement = doc.getXmlFragment("prosemirror").get(0) as Y.XmlElement;
    const list = requirement.get(1) as Y.XmlElement;
    const text = ((list.get(0) as Y.XmlElement).get(0) as Y.XmlElement).get(0) as Y.XmlText;
    text.insert(text.length, " Typed in another tab.");
  });
  const removal = changeOf(browserDoc(7002, server), deletesBlock(1));
  await storedRow(artifact, 7001, typing);
  await storedRow(artifact, 7002, removal);
  const page = await scripted(artifact, Y.encodeStateAsUpdate(server), undefined, readerHeldBlocks);

  await admit(page.sync, false);

  expect(page.sent).toEqual([typing, removal]);
  expect(shown(page.doc)).toContain("A listed line. Typed in another tab.");
  expect(shown(page.doc)).not.toContain("A paragraph-only requirement.");
  expect(readerHeldBlocks(page.doc)).toEqual(new Set(["r-held"]));
  expect((await storedRowsOf(artifact)).map((row) => row.parked)).toEqual([undefined, undefined]);
});

test("with held blocks the empty set, as for a manifest whose content shape is creatable, the deleting row is applied and sent", async () => {
  const artifact = artifactId();
  const { base, server } = await listReachedRequirement();
  const deletion = changeOf(browserDoc(7001, base), deletesBlock(0));
  await storedRow(artifact, 7001, deletion);
  const page = await scripted(artifact, Y.encodeStateAsUpdate(server), undefined, (doc) =>
    heldBlockIds(creatorBlockSchema, doc)
  );

  await admit(page.sync, false);

  expect(page.sent).toEqual([deletion]);
  expect(shown(page.doc)).not.toContain("A listed line.");
  expect(shown(page.doc)).toContain("A paragraph-only requirement.");
});

/** The text of the first paragraph of the document's requirement at `index`. */
function requirementText(doc: Y.Doc, index: number): Y.XmlText {
  const requirement = doc.getXmlFragment("prosemirror").get(index);
  const paragraph = requirement instanceof Y.XmlElement ? requirement.get(0) : undefined;
  const text = paragraph instanceof Y.XmlElement ? paragraph.get(0) : undefined;
  if (!(text instanceof Y.XmlText)) {
    throw new Error(`the document's block ${index} is a requirement opening with a paragraph`);
  }
  return text;
}

/** The ID of the list the document's requirement at `index` holds after its paragraph. */
function listOf(doc: Y.Doc, index: number): Y.ID {
  const requirement = doc.getXmlFragment("prosemirror").get(index);
  const id = requirement instanceof Y.XmlElement ? requirement.get(1)?._item?.id : undefined;
  if (id === undefined) {
    throw new Error(`the document's requirement ${index} holds a list`);
  }
  return id;
}

/** The update `writer` makes as it puts a bullet list of one item, `line`, in the requirement at
 *  `index`, after its paragraph. */
function listAdded(writer: Y.Doc, index: number, line: string): Uint8Array {
  return changeOf(writer, (doc) => {
    const requirement = doc.getXmlFragment("prosemirror").get(index);
    if (!(requirement instanceof Y.XmlElement)) {
      throw new Error(`the document's block ${index} is a requirement`);
    }
    const paragraph = new Y.XmlElement("paragraph");
    paragraph.insert(0, [new Y.XmlText(line)]);
    const item = new Y.XmlElement("list_item");
    item.insert(0, [paragraph]);
    const list = new Y.XmlElement("bullet_list");
    list.insert(0, [item]);
    requirement.insert(requirement.length, [list]);
  });
}

// The backstop: the frames that leave the page are judged against a copy of the document as the
// room last had it, since a deletion the page made before a list reached a block deletes the list
// on the server. On a reconnect the page's Updates and SyncStep2 wait until both the room's
// SyncStep2 has reached that copy and the socket has authenticated. The rows below drive one
// page's socket frame by frame, as the transport hands frames to its sync, and answer what reaches
// the socket as a writable room does.

/** What the backstop rows' pages name: the reader's held blocks, and the backstop on. */
const BACKSTOPPED: PageOptions = { backstop: true, heldBlocks: readerHeldBlocks };

/** The server of the backstop rows: `listReachedRequirement`'s, whose `r-held` (block 0) holds a
 *  list and whose `r-plain` (block 1) is B, holding a paragraph only, and a paragraph after them
 *  (block 2), where the page types. */
async function heldServer(): Promise<Y.Doc> {
  const { server } = await listReachedRequirement();
  changeOf(server, (doc) => appendParagraph(doc, "Notes."));
  return server;
}

/** Types `text` at the end of the text of the document's block at `index`. */
function typeAt(doc: Y.Doc, index: number, text: string): void {
  const typed = blockText(doc, index);
  typed.insert(typed.length, text);
}

/** Hands `frame` to the page's socket as the transport does (`writeTo`). */
function write(page: Page, frame: Uint8Array): void {
  writeTo(page.sync, page.wire, frame);
}

/** The step (0 SyncStep1, 1 SyncStep2, 2 Update) and payload of a Sync frame, or undefined for
 *  any other frame. */
function syncPart(frame: Uint8Array): { step: number; payload: Uint8Array } | undefined {
  const decoder = createDecoder(frame);
  readField(decoder); // the document name
  if (readVarUint(decoder) !== 0) {
    return undefined;
  }
  const step = readVarUint(decoder);
  return { payload: readField(decoder), step };
}

/** Hands the page a frame of the room's as its provider does: the transport's `frameReceived`
 *  first, then the provider applies a SyncStep2 or an Update to the document. */
async function fromRoom(page: Page, frame: Uint8Array): Promise<void> {
  const received = page.sync.frameReceived(frame);
  const sync = syncPart(frame);
  if (sync !== undefined && sync.step !== 0) {
    Y.applyUpdate(page.doc, sync.payload, SERVER);
  }
  await received;
}

/** How many frames of each page's socket the room has read. */
const read = new WeakMap<Page, number>();

/** Reads up to `limit` frames of the page's socket the room has not read yet, as a writable room
 *  does: each SyncStep2 and Update is applied to `server` and answered 1. */
async function serveWire(page: Page, server: Y.Doc, limit = Number.POSITIVE_INFINITY) {
  let answered = 0;
  while (answered < limit && (read.get(page) ?? 0) < page.wire.length) {
    const index = read.get(page) ?? 0;
    read.set(page, index + 1);
    const sync = syncPart(page.wire[index] ?? Uint8Array.of());
    if (sync === undefined || sync.step === 0) {
      continue;
    }
    Y.applyUpdate(server, sync.payload);
    answered += 1;
    await page.sync.frameReceived(syncStatusFrame(true));
  }
}

/** The socket closes before the room reads what the page wrote on it. */
function lose(page: Page): void {
  read.set(page, page.wire.length);
}

const pageStep1 = (page: Page) => syncStep1Frame(Y.encodeStateVector(page.doc), NAME);
const roomStep1 = (server: Y.Doc) => syncStep1Frame(Y.encodeStateVector(server), NAME);
const pageStep2 = (page: Page, server: Y.Doc) =>
  syncStep2Frame(Y.encodeStateAsUpdate(page.doc, Y.encodeStateVector(server)));
const roomStep2 = (server: Y.Doc, page: Page) =>
  syncStep2Frame(Y.encodeStateAsUpdate(server, Y.encodeStateVector(page.doc)));

/** The page's first socket's sync frames, in the order ygo exchanges them, each frame that reaches
 *  the socket answered as the room does. The row hands the socket's admission to the sync after
 *  them (`admitted`, `admit`), though Dispatch's server authenticates a socket before it sends the
 *  room's SyncStep2: a backstopped page holds its frames until then too, and on its first socket
 *  that is only the SyncStep2 of its empty document, which either order releases alike. */
async function firstSync(page: Page, server: Y.Doc): Promise<void> {
  page.sync.socketOpened();
  write(page, pageStep1(page));
  await fromRoom(page, roomStep1(server));
  write(page, pageStep2(page, server));
  await fromRoom(page, roomStep2(server, page));
  await serveWire(page, server);
}

/** The page's writable admission once its first sync is done, and the room's answers to what it
 *  sends: its restore's rows, and each update its provider writes in an Update frame of its own,
 *  which it answers with. */
async function admitted(page: Page, server: Y.Doc): Promise<Uint8Array[]> {
  const provided = sentByProvider(page.doc);
  await admit(page.sync, false);
  for (const update of provided) {
    write(page, updateFrame(update));
  }
  await serveWire(page, server);
  return [...provided];
}

/** The page's first socket and its writable admission (`firstSync`, `admitted`). */
async function connected(page: Page, server: Y.Doc): Promise<void> {
  await firstSync(page, server);
  await admitted(page, server);
}

/** How a reconnect's socket is admitted (`reconnect`). */
interface Admission {
  /** Whether the server admits the socket read-only; false by default. */
  readOnly?: boolean;
  /** Whether the room's SyncStep2 reaches the page before the socket's authentication; false by
   *  default. Dispatch's server does not send that order: it answers the socket's token as it
   *  reads it, and the provider sends its token before its SyncStep1. A row takes it to show that
   *  the hold waits for the authentication too. */
  roomStep2First?: boolean;
}

/** The socket's authentication and the room's SyncStep2, each handed to the sync as the transport
 *  hands it over: the authentication first, as Dispatch's server sends it, and the admission taken
 *  (`synced`) once the room's SyncStep2 is applied; or, where `roomStep2First` says so, the room's
 *  SyncStep2 first and the whole admission at the authentication. */
async function authenticateAndSync(
  page: Page,
  server: Y.Doc,
  { readOnly = false, roomStep2First = false }: Admission = {}
): Promise<void> {
  if (roomStep2First) {
    await fromRoom(page, roomStep2(server, page));
    await admit(page.sync, readOnly);
    return;
  }
  page.sync.authenticated(readOnly);
  await fromRoom(page, roomStep2(server, page));
  await page.sync.synced();
}

/** The page's next socket after it was closed opens: the page writes its SyncStep1, then `queued`,
 *  the Updates its provider queued meanwhile. */
function reopen(page: Page, queued: readonly Uint8Array[]): void {
  page.sync.socketOpened();
  write(page, pageStep1(page));
  for (const frame of queued) {
    write(page, frame);
  }
}

/** The rest of the reconnect `reopen` began: the room's SyncStep1, the page's SyncStep2, the
 *  socket's authentication and the room's SyncStep2 (`authenticateAndSync`), and a writable room's
 *  answers to what reaches the socket. Answers the page's SyncStep2. */
async function resync(page: Page, server: Y.Doc, admission: Admission = {}): Promise<Uint8Array> {
  await fromRoom(page, roomStep1(server));
  const step2 = pageStep2(page, server);
  write(page, step2);
  await authenticateAndSync(page, server, admission);
  if (admission.readOnly !== true) {
    await serveWire(page, server);
  }
  return step2;
}

/** The page's next socket after it was closed, frame by frame (`reopen`, `resync`). Answers the
 *  page's SyncStep2. */
async function reconnect(
  page: Page,
  server: Y.Doc,
  queued: readonly Uint8Array[],
  admission: Admission = {}
): Promise<Uint8Array> {
  reopen(page, queued);
  return resync(page, server, admission);
}

// A recovery a refusal kept in this tab's memory is judged as a stored row is: its delete set can
// carry content the page never deleted, such as an item another writer put under a block the
// page had deleted, which joins the page's own delete set.

test("a recovery kept in memory that carries the deletion of a list another writer put in a block the refused edits deleted is parked and listed, and the server keeps the list", async () => {
  const logged = quietConsoleError();
  try {
    const artifact = artifactId();
    const { server } = await listReachedRequirement();
    const client = 9801;
    const { close, page } = await closablePage(artifact, client, server, {
      heldBlocks: readerHeldBlocks,
      retaining: true,
    });
    // The other writer's page holds B, the paragraph-only requirement, as the server does.
    const other = browserDoc(9802, server);
    close();
    // An edit the refusal leaves, whose write fails: the refusal keeps its recovery in memory.
    const unrefusedAt = Y.getState(page.doc.store, client);
    changeOf(page.doc, (doc) => {
      const text = requirementText(doc, 0);
      text.insert(text.length, " Unrefused.");
    });
    const refusedAt = Y.getState(page.doc.store, client);
    changeOf(page.doc, (doc) => appendParagraph(doc, "refused"));
    // The replacement of B, whose insertion continues the refused update's clock.
    changeOf(page.doc, (doc) => {
      const fragment = doc.getXmlFragment("prosemirror");
      fragment.delete(1, 1);
      const paragraph = new Y.XmlElement("paragraph");
      paragraph.insert(0, [new Y.XmlText("Replacement.")]);
      fragment.insert(1, [paragraph]);
    });
    // The other writer's list reaches the server, and the page under the B it deleted.
    const list = listAdded(other, 1, "The other writer's line.");
    const listId = listOf(other, 1);
    Y.applyUpdate(server, list);
    Y.applyUpdate(page.doc, list, SERVER);
    await refuseStep2(page, server);
    expect(await refuse(page.sync, [[client, refusedAt]])).toEqual(outcome(2, true, 2, 2));

    // The next writable admission, of a page that runs the backstop, as every page whose
    // manifest reads a shape it may not create does.
    const next = await writerPage(artifact, 9803, server, undefined, BACKSTOPPED);
    await firstSync(next, server);
    expect(readerHeldBlocks(next.doc)).toEqual(new Set(["r-held", "r-plain"]));
    const provided = await admitted(next, server);

    expect(shown(server)).toContain("The other writer's line.");
    expect(readerHeldBlocks(server)).toEqual(new Set(["r-held", "r-plain"]));
    expect(shown(next.doc)).toContain("The other writer's line.");
    expect([...provided, ...next.sent].some((update) => carries(update, client, unrefusedAt))).toBe(
      false
    );
    const parked = (await readKeptRows(artifact, keptWriter.login)).rows.filter(
      (row) => row.parked && row.clientId !== client
    );
    expect(parked).toHaveLength(1);
    expect(deletes(parked[0]?.update ?? Uint8Array.of(), listId)).toBe(true);
  } finally {
    logged.mockRestore();
  }
});

test("a recovery kept in memory that deletes the list of a held block is parked and listed, neither applied nor sent, and the page and the server keep the list", async () => {
  const artifact = artifactId();
  const { server } = await listReachedRequirement();
  // What a refusal's cut-back makes: the whole document as a page held it, here with the list
  // deleted.
  const recovered = browserDoc(9811, server);
  changeOf(recovered, (doc) =>
    (doc.getXmlFragment("prosemirror").get(0) as Y.XmlElement).delete(1)
  );
  const recovery = Y.encodeStateAsUpdate(recovered);
  keepRecoveryInMemory(artifact, recovery, undefined, keptWriter);
  const next = await writerPage(artifact, 9812, server, undefined, BACKSTOPPED);
  await firstSync(next, server);
  expect(readerHeldBlocks(next.doc)).toEqual(new Set(["r-held"]));

  const provided = await admitted(next, server);

  expect(shown(server)).toContain("A listed line.");
  expect(shown(next.doc)).toContain("A listed line.");
  expect(readerHeldBlocks(next.doc)).toEqual(new Set(["r-held"]));
  expect(provided).toEqual([]);
  expect(next.sent).toEqual([]);
  expect(
    (await readKeptRows(artifact, keptWriter.login)).rows.map((row) => [row.parked, row.update])
  ).toEqual([[true, recovery]]);
});

test("a recovery kept in memory that loses no held block, on a document that holds one, applies and is sent as an edit of the page", async () => {
  const artifact = artifactId();
  const { server } = await listReachedRequirement();
  const recovered = browserDoc(9821, server);
  changeOf(recovered, (doc) => {
    const text = requirementText(doc, 1);
    text.insert(text.length, " Recovered.");
  });
  keepRecoveryInMemory(artifact, Y.encodeStateAsUpdate(recovered), undefined, keptWriter);
  const next = await writerPage(artifact, 9822, server, undefined, BACKSTOPPED);
  await firstSync(next, server);
  expect(readerHeldBlocks(next.doc)).toEqual(new Set(["r-held"]));

  await admitted(next, server);

  expect(shown(next.doc)).toContain("A paragraph-only requirement. Recovered.");
  expect(shown(server)).toContain("A paragraph-only requirement. Recovered.");
  expect(readerHeldBlocks(server)).toEqual(new Set(["r-held"]));
  expect(next.trips).toBe(0);
  expect((await readKeptRows(artifact, keptWriter.login)).rows.filter((row) => row.parked)).toEqual(
    []
  );
});

test("the backstop keeps from the room a reconnect SyncStep2 that deletes a block the room gave a list after the deletion, parks the deletion row, and releases nothing", async () => {
  const artifact = artifactId();
  const server = await heldServer();
  const client = 9951;
  const page = await writerPage(artifact, client, server, undefined, BACKSTOPPED);
  await connected(page, server);
  expect(readerHeldBlocks(page.doc)).toEqual(new Set(["r-held"]));
  // The person types in the notes and deletes B in one edit, whose frame the socket loses.
  write(
    page,
    updateFrame(
      changeOf(page.doc, (doc) => {
        typeAt(doc, 2, " Typed.");
        deletesBlock(1)(doc);
      })
    )
  );
  // Before the socket closes, the room sends the other writer's list under B.
  const list = listAdded(browserDoc(9952, server), 1, "The other writer's line.");
  Y.applyUpdate(server, list);
  await fromRoom(page, updateFrame(list));
  lose(page);
  // While the socket is closed the person types again in the notes, now block 1, continuing
  // that clock.
  const queued = changeOf(page.doc, (doc) => typeAt(doc, 1, " Again."));
  const releasedAt = page.released.length;

  await reconnect(page, server, [updateFrame(queued)]);

  expect(shown(server)).toContain("The other writer's line.");
  expect(page.trips).toBe(1);
  expect(page.released.slice(releasedAt)).toEqual([]);
  await eventually("the deletion's row parks and the queued typing's row stays", async () =>
    expect((await storedRowsOf(artifact)).map((row) => [row.seq, row.parked])).toEqual([
      [1, true],
      [2, undefined],
    ])
  );

  const fresh = await writerPage(artifact, 9953, server, undefined, BACKSTOPPED);
  await connected(fresh, server);

  expect(readerHeldBlocks(fresh.doc)).toEqual(new Set(["r-held", "r-plain"]));
  expect(shown(fresh.doc)).toContain("The other writer's line.");
  expect(shown(server)).toContain("The other writer's line.");
  expect(shown(server)).not.toContain("Again.");
  expect(
    (await readKeptRows(artifact, keptWriter.login)).rows.map((row) => [row.key, row.parked])
  ).toEqual([
    [newFormKey(artifact, client, 1), true],
    [newFormKey(artifact, client, 2), true],
  ]);
});

test("the backstop keeps from the room an offline deletion of a block that gained a list on the server, parks only that row, and the next admission sends the unrelated typing", async () => {
  const artifact = artifactId();
  const server = await heldServer();
  const client = 9961;
  const page = await writerPage(artifact, client, server, undefined, BACKSTOPPED);
  await connected(page, server);
  expect(readerHeldBlocks(page.doc)).toEqual(new Set(["r-held"]));
  // The socket closes without a refusal. The page deletes B, then types in the notes.
  const deletion = changeOf(page.doc, deletesBlock(1));
  const typing = changeOf(page.doc, (doc) => typeAt(doc, 1, " Typed offline."));
  Y.applyUpdate(server, listAdded(browserDoc(9962, server), 1, "The other writer's line."));
  const releasedAt = page.released.length;

  await reconnect(page, server, [updateFrame(deletion), updateFrame(typing)]);

  await expectTripParked(page, server, {
    artifact,
    client,
    fresh: 9963,
    seq: 1,
    releasedAt,
    held: ["r-held", "r-plain"],
  });
  // The typing and the deletion are rows of their own: the typing reaches the server.
  expect(blockText(server, 2).toString()).toBe("Notes. Typed offline.");
});

test("the backstop releases unchanged the frames of a held block moved whole offline, and the page keeps writing", async () => {
  const artifact = artifactId();
  const server = await heldServer();
  const page = await writerPage(artifact, 9971, server, undefined, BACKSTOPPED);
  await connected(page, server);
  // y-prosemirror writes a move as the deletion of the block and the insertion of a copy.
  const move = updateFrame(
    changeOf(page.doc, (doc) => {
      const fragment = doc.getXmlFragment("prosemirror");
      const held = fragment.get(0) as Y.XmlElement;
      fragment.insert(2, [held.clone()]);
      fragment.delete(0, 1);
    })
  );
  expect(readerHeldBlocks(page.doc)).toEqual(new Set(["r-held"]));
  expect(
    page.doc
      .getXmlFragment("prosemirror")
      .toArray()
      .map((block) => (block instanceof Y.XmlElement ? block.getAttribute("blockId") : undefined))
  ).toEqual(["r-plain", "r-held", undefined]);
  const releasedAt = page.released.length;

  const step2 = await reconnect(page, server, [move]);

  expect(shown(server)).toBe(shown(page.doc));
  expect(readerHeldBlocks(server)).toEqual(new Set(["r-held"]));
  expect(page.released.slice(releasedAt)).toEqual([move, step2]);
  expect(page.trips).toBe(0);
  const typed = updateFrame(changeOf(page.doc, (doc) => typeAt(doc, 2, " Typed after.")));
  write(page, typed);
  expect(page.wire.at(-1)).toEqual(typed);
  await serveWire(page, server);
  expect(blockText(server, 2).toString()).toBe("Notes. Typed after.");
  expect(await rowsOf(artifact)).toEqual([]);
});

test("the backstop hold drops its frames when the socket closes before the room SyncStep2, clears no row, and the next page sends the offline edit", async () => {
  const artifact = artifactId();
  const server = await heldServer();
  const client = 9981;
  const page = await writerPage(artifact, client, server, undefined, BACKSTOPPED);
  await connected(page, server);
  expect(readerHeldBlocks(page.doc)).toEqual(new Set(["r-held"]));
  const offline = changeOf(page.doc, (doc) => typeAt(doc, 2, " Typed offline."));
  await eventually("the offline edit counted", () => expect(page.states.at(-1)?.count).toBe(1));
  const releasedAt = page.released.length;
  const wireAt = page.wire.length;

  page.sync.socketOpened();
  write(page, updateFrame(offline));
  await fromRoom(page, roomStep1(server));
  write(page, pageStep2(page, server));
  const step1 = pageStep1(page);
  write(page, step1);
  expect(page.wire.slice(wireAt)).toEqual([step1]);
  // The socket closes before the room's SyncStep2; the page sees it as the next socket opens.
  page.sync.socketOpened();

  expect(page.released.slice(releasedAt)).toEqual([]);
  expect(page.wire.slice(wireAt)).toEqual([step1]);
  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, client, 1)]);
  expect(page.states.at(-1)?.count).toBe(1);
  const fresh = await writerPage(artifact, 9982, server, undefined, BACKSTOPPED);
  await connected(fresh, server);
  expect(blockText(server, 2).toString()).toBe("Notes. Typed offline.");
});

test("the backstop hold releases typing made while the SyncStep2 is held behind it, and only the typing answer clears its row", async () => {
  const artifact = artifactId();
  const server = await heldServer();
  const client = 9991;
  const page = await writerPage(artifact, client, server, undefined, BACKSTOPPED);
  await connected(page, server);
  expect(readerHeldBlocks(page.doc)).toEqual(new Set(["r-held"]));
  const wireAt = page.wire.length;

  page.sync.socketOpened();
  await fromRoom(page, roomStep1(server));
  const step2 = pageStep2(page, server);
  write(page, step2);
  const step1 = pageStep1(page);
  write(page, step1);
  expect(page.wire.slice(wireAt)).toEqual([step1]);
  const typed = updateFrame(changeOf(page.doc, (doc) => typeAt(doc, 2, " Typed while held.")));
  write(page, typed);
  await eventually("the typing's row stored", async () =>
    expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, client, 1)])
  );
  await authenticateAndSync(page, server);

  expect(page.wire.slice(wireAt)).toEqual([step1, step2, typed]);
  await serveWire(page, server, 1);
  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, client, 1)]);
  expect(page.states.at(-1)?.count).toBe(1);
  await serveWire(page, server, 1);
  expect(await rowsOf(artifact)).toEqual([]);
  expect(page.states.at(-1)?.count).toBe(0);
  expect(blockText(server, 2).toString()).toBe("Notes. Typed while held.");
});

test("the backstop hold sends the held SyncStep2 as a SyncStep2 after the room one, and its answer clears the rows of the page", async () => {
  const artifact = artifactId();
  const server = await heldServer();
  const page = await writerPage(artifact, 9993, server, undefined, BACKSTOPPED);
  await connected(page, server);
  expect(readerHeldBlocks(page.doc)).toEqual(new Set(["r-held"]));
  // The person types in the notes twice; the socket closes before the room reads the Updates.
  write(page, updateFrame(changeOf(page.doc, (doc) => typeAt(doc, 2, " Typed."))));
  write(page, updateFrame(changeOf(page.doc, (doc) => typeAt(doc, 2, " Again."))));
  lose(page);
  await eventually("the typing counted", () => expect(page.states.at(-1)?.count).toBe(2));
  // The room takes another writer's edit while the page is away.
  Y.applyUpdate(
    server,
    changeOf(browserDoc(9994, server), (doc) => {
      const text = requirementText(doc, 1);
      text.insert(text.length, " Another writer's words.");
    })
  );
  const releasedAt = page.released.length;
  const wireAt = page.wire.length;

  page.sync.socketOpened();
  const step1 = pageStep1(page);
  write(page, step1);
  await fromRoom(page, roomStep1(server));
  const step2 = pageStep2(page, server);
  write(page, step2);
  expect(page.released.slice(releasedAt)).toEqual([]);
  await authenticateAndSync(page, server);
  await serveWire(page, server);

  expect(page.states.at(-1)?.count).toBe(0);
  expect(await rowsOf(artifact)).toEqual([]);
  expect(page.released.slice(releasedAt)).toEqual([step2]);
  expect(page.wire.slice(wireAt)).toEqual([step1, step2]);
  expect(blockText(server, 2).toString()).toBe("Notes. Typed. Again.");
});

// The backstop judges a frame against the room's copy with the blocks this page's own edits put
// there, whatever became of their answers, since another writer can put a list in such a block,
// and it judges a deletion of a block that holds a held block as it judges one of the held block.

/** The update `writer` makes as it puts, at the end of the callout at `index`, a requirement
 *  `r-nested` that holds a paragraph and a bullet list of one item, `line`. */
function nestedRequirementAdded(writer: Y.Doc, index: number, line: string): Uint8Array {
  return changeOf(writer, (doc) => {
    const callout = doc.getXmlFragment("prosemirror").get(index);
    if (!(callout instanceof Y.XmlElement)) {
      throw new Error(`the document's block ${index} is a callout`);
    }
    const opening = new Y.XmlElement("paragraph");
    opening.insert(0, [new Y.XmlText("A nested requirement.")]);
    const paragraph = new Y.XmlElement("paragraph");
    paragraph.insert(0, [new Y.XmlText(line)]);
    const item = new Y.XmlElement("list_item");
    item.insert(0, [paragraph]);
    const list = new Y.XmlElement("bullet_list");
    list.insert(0, [item]);
    const requirement = new Y.XmlElement("requirement");
    requirement.setAttribute("blockId", "r-nested");
    requirement.insert(0, [opening, list]);
    callout.insert(callout.length, [requirement]);
  });
}

/**
 * The checks of a row whose reconnect trips on the row `seq` of `client`, which deletes a block
 * another writer then put a list in: the room keeps the other writer's line, nothing is released,
 * the trip settles that it parked that one row, and a fresh page of client `fresh` admitted after
 * it finds the line as the room keeps it, with the held blocks `held`, and that row the only one
 * parked.
 */
async function expectTripParked(
  page: Page,
  server: Y.Doc,
  {
    artifact,
    client,
    fresh,
    seq,
    releasedAt,
    held,
  }: {
    artifact: string;
    client: number;
    fresh: number;
    seq: number;
    releasedAt: number;
    held: string[];
  }
): Promise<void> {
  expect(shown(server)).toContain("The other writer's line.");
  expect(page.trips).toBe(1);
  expect(page.released.slice(releasedAt)).toEqual([]);
  expect(await page.outcomes[0]).toEqual({ parked: 1 });
  expect(
    (await storedRowsOf(artifact)).find((row) => row.seq === seq && row.clientId === client)?.parked
  ).toBe(true);

  const next = await writerPage(artifact, fresh, server, undefined, BACKSTOPPED);
  await connected(next, server);

  expect(shown(next.doc)).toContain("The other writer's line.");
  expect(shown(server)).toContain("The other writer's line.");
  expect(readerHeldBlocks(server)).toEqual(new Set(held));
  expect(
    (await readKeptRows(artifact, keptWriter.login)).rows
      .filter((row) => row.parked)
      .map((row) => row.key)
  ).toEqual([newFormKey(artifact, client, seq)]);
}

test("the backstop keeps from the room an offline deletion of a callout into which the room put a requirement holding a list, and parks that row", async () => {
  const artifact = artifactId();
  const server = await heldServer();
  changeOf(server, (doc) => appendBlock(doc, "callout", "c-room", "Inside the callout."));
  const client = 9941;
  const page = await writerPage(artifact, client, server, undefined, BACKSTOPPED);
  await connected(page, server);
  expect(readerHeldBlocks(page.doc)).toEqual(new Set(["r-held"]));
  // The socket closes without a refusal. The page deletes the callout; the room, the other
  // writer's requirement in it.
  const deletion = changeOf(page.doc, deletesBlock(3));
  Y.applyUpdate(
    server,
    nestedRequirementAdded(browserDoc(9942, server), 3, "The other writer's line.")
  );
  expect(readerHeldBlocks(server)).toEqual(new Set(["r-held", "r-nested"]));
  const releasedAt = page.released.length;

  await reconnect(page, server, [updateFrame(deletion)]);

  await expectTripParked(page, server, {
    artifact,
    client,
    fresh: 9943,
    seq: 1,
    releasedAt,
    held: ["r-held", "r-nested"],
  });
});

test("the backstop keeps from the room an offline deletion of the page's own requirement whose answer was lost, after the room put a list in it, and parks that row", async () => {
  const artifact = artifactId();
  const server = await heldServer();
  const client = 9951;
  const page = await writerPage(artifact, client, server, undefined, BACKSTOPPED);
  await connected(page, server);
  // The room takes the page's paragraph-only requirement; the socket closes before its answer.
  const insertion = changeOf(page.doc, (doc) =>
    appendBlock(doc, "requirement", "r-own", "The page's own requirement.")
  );
  write(page, updateFrame(insertion));
  Y.applyUpdate(server, insertion);
  lose(page);
  Y.applyUpdate(server, listAdded(browserDoc(9952, server), 3, "The other writer's line."));
  expect(readerHeldBlocks(server)).toEqual(new Set(["r-held", "r-own"]));
  // Offline, the person deletes the requirement.
  const deletion = changeOf(page.doc, deletesBlock(3));
  const releasedAt = page.released.length;

  await reconnect(page, server, [updateFrame(deletion)]);

  await expectTripParked(page, server, {
    artifact,
    client,
    fresh: 9953,
    seq: 2,
    releasedAt,
    held: ["r-held", "r-own"],
  });
});

test("the backstop keeps from the room an offline deletion of the page's own callout whose answer was lost, after the room put a requirement holding a list in it, and parks that row", async () => {
  const artifact = artifactId();
  const server = await heldServer();
  const client = 9961;
  const page = await writerPage(artifact, client, server, undefined, BACKSTOPPED);
  await connected(page, server);
  // The room takes the page's callout; the socket closes before its answer.
  const insertion = changeOf(page.doc, (doc) =>
    appendBlock(doc, "callout", "c-own", "Inside the callout.")
  );
  write(page, updateFrame(insertion));
  Y.applyUpdate(server, insertion);
  lose(page);
  Y.applyUpdate(
    server,
    nestedRequirementAdded(browserDoc(9962, server), 3, "The other writer's line.")
  );
  expect(readerHeldBlocks(server)).toEqual(new Set(["r-held", "r-nested"]));
  // Offline, the person deletes the callout.
  const deletion = changeOf(page.doc, deletesBlock(3));
  const releasedAt = page.released.length;

  await reconnect(page, server, [updateFrame(deletion)]);

  await expectTripParked(page, server, {
    artifact,
    client,
    fresh: 9963,
    seq: 2,
    releasedAt,
    held: ["r-held", "r-nested"],
  });
});

test("the backstop keeps from the room an offline deletion of the page's own callout whose answer was lost, though the room's Update put a requirement holding a list in it while the page's frames were held", async () => {
  const artifact = artifactId();
  const server = await heldServer();
  const client = 9966;
  const page = await writerPage(artifact, client, server, undefined, BACKSTOPPED);
  await connected(page, server);
  // The room takes the page's callout; the socket closes before its answer.
  const insertion = changeOf(page.doc, (doc) =>
    appendBlock(doc, "callout", "c-own", "Inside the callout.")
  );
  write(page, updateFrame(insertion));
  Y.applyUpdate(server, insertion);
  lose(page);
  // Offline, the person deletes the callout.
  const deletion = changeOf(page.doc, deletesBlock(3));
  const releasedAt = page.released.length;

  reopen(page, [updateFrame(deletion)]);
  // Ahead of its SyncStep2 the room sends the other writer's requirement, which the page puts
  // under the callout it deleted and collects.
  const nested = nestedRequirementAdded(browserDoc(9967, server), 3, "The other writer's line.");
  Y.applyUpdate(server, nested);
  expect(readerHeldBlocks(server)).toEqual(new Set(["r-held", "r-nested"]));
  await fromRoom(page, updateFrame(nested));
  expect(holdsContent(server, Y.createID(9967, 0))).toBe(true);
  expect(holdsContent(page.doc, Y.createID(9967, 0))).toBe(false);
  await resync(page, server);

  await expectTripParked(page, server, {
    artifact,
    client,
    fresh: 9968,
    seq: 2,
    releasedAt,
    held: ["r-held", "r-nested"],
  });
});

test("the backstop keeps from the room an offline deletion of the page's own callout whose answer was lost, after a restored recovery row that changed nothing sent the room's whole state and the room's Update put a requirement holding a list in the callout", async () => {
  const artifact = artifactId();
  const server = await heldServer();
  // Another writer wrote in the document, so the room's whole state names its client.
  const other = browserDoc(9931, server);
  Y.applyUpdate(
    server,
    changeOf(other, (doc) => typeAt(doc, 2, " The other writer's notes."))
  );
  // A refusal left a recovery row equal to the room's state.
  const recovery = Y.encodeStateAsUpdate(server);
  await storedRecovery(artifact, 9932, recovery);
  const client = 9933;
  const page = await writerPage(artifact, client, server, undefined, BACKSTOPPED);
  await firstSync(page, server);
  // The writable admission restores the row, which changes nothing, so the page sends its bytes.
  await admit(page.sync, false);
  expect(page.sent).toEqual([recovery]);
  // The room takes the row and the page's callout; the socket closes before either answer.
  const insertion = changeOf(page.doc, (doc) =>
    appendBlock(doc, "callout", "c-own", "Inside the callout.")
  );
  write(page, updateFrame(insertion));
  Y.applyUpdate(server, insertion);
  lose(page);
  // Offline, the person deletes the callout.
  const deletion = changeOf(page.doc, deletesBlock(3));
  const releasedAt = page.released.length;

  reopen(page, [updateFrame(deletion)]);
  // Ahead of its SyncStep2 the room sends the other writer's requirement, which the page puts
  // under the callout it deleted and collects.
  Y.applyUpdate(other, Y.encodeStateAsUpdate(server));
  const nestedAt = Y.createID(9931, Y.getState(other.store, 9931));
  const nested = nestedRequirementAdded(other, 3, "The other writer's line.");
  Y.applyUpdate(server, nested);
  expect(readerHeldBlocks(server)).toEqual(new Set(["r-held", "r-nested"]));
  await fromRoom(page, updateFrame(nested));
  expect(holdsContent(server, nestedAt)).toBe(true);
  expect(holdsContent(page.doc, nestedAt)).toBe(false);
  await resync(page, server);

  await expectTripParked(page, server, {
    artifact,
    client,
    fresh: 9935,
    seq: 2,
    releasedAt,
    held: ["r-held", "r-nested"],
  });
});

test("the backstop keeps from the room an offline deletion of a requirement a restored row of another client put there, whose answer was lost, after the room put a list in it, and parks only the deletion", async () => {
  const artifact = artifactId();
  const server = await heldServer();
  const insertion = changeOf(browserDoc(9971, server), (doc) =>
    appendBlock(doc, "requirement", "r-own", "The page's own requirement.")
  );
  await storedRow(artifact, 9971, insertion);
  const client = 9972;
  const page = await writerPage(artifact, client, server, undefined, BACKSTOPPED);
  await firstSync(page, server);
  // The writable admission restores and sends the row; the room takes it, and the socket closes
  // before its answer.
  await admit(page.sync, false);
  expect(page.sent).toEqual([insertion]);
  Y.applyUpdate(server, insertion);
  lose(page);
  Y.applyUpdate(server, listAdded(browserDoc(9973, server), 3, "The other writer's line."));
  expect(readerHeldBlocks(server)).toEqual(new Set(["r-held", "r-own"]));
  // Offline, the person deletes the requirement.
  const deletion = changeOf(page.doc, deletesBlock(3));
  const releasedAt = page.released.length;

  await reconnect(page, server, [updateFrame(deletion)]);

  await expectTripParked(page, server, {
    artifact,
    client,
    fresh: 9974,
    seq: 1,
    releasedAt,
    held: ["r-held", "r-own"],
  });
});

test("the backstop releases an offline deletion of a callout that holds no held block, on a document that holds one, and the room takes it", async () => {
  const artifact = artifactId();
  const server = await heldServer();
  changeOf(server, (doc) => appendBlock(doc, "callout", "c-room", "Inside the callout."));
  const page = await writerPage(artifact, 9981, server, undefined, BACKSTOPPED);
  await connected(page, server);
  expect(readerHeldBlocks(page.doc)).toEqual(new Set(["r-held"]));
  const deletion = updateFrame(changeOf(page.doc, deletesBlock(3)));
  const releasedAt = page.released.length;

  const step2 = await reconnect(page, server, [deletion]);

  expect(page.trips).toBe(0);
  expect(page.released.slice(releasedAt)).toEqual([deletion, step2]);
  expect(shown(server)).not.toContain("Inside the callout.");
  expect(shown(server)).toBe(shown(page.doc));
  expect(readerHeldBlocks(server)).toEqual(new Set(["r-held"]));
  expect(await rowsOf(artifact)).toEqual([]);
});

/** The server of the rows below: `heldServer`'s, with a callout after the notes (block 3) into
 *  which another writer put a requirement holding a list. */
async function calloutHoldingAList(): Promise<Y.Doc> {
  const server = await heldServer();
  changeOf(server, (doc) => appendBlock(doc, "callout", "c-newer", "Inside the callout."));
  Y.applyUpdate(
    server,
    nestedRequirementAdded(browserDoc(9602, server), 3, "The other writer's line.")
  );
  expect(readerHeldBlocks(server)).toEqual(new Set(["r-held", "r-nested"]));
  return server;
}

test("a read-only page sends its editor's repair of an element that holds a held block, and the backstop does not trip", async () => {
  const artifact = artifactId();
  const server = await calloutHoldingAList();
  const page = await writerPage(artifact, 9601, server, undefined, BACKSTOPPED);
  await firstSync(page, server);
  await admit(page.sync, true);
  expect(readerHeldBlocks(page.doc)).toEqual(new Set(["r-held", "r-nested"]));
  // The editor deletes an element it cannot build, as an element of a newer build.
  const repair = updateFrame(changeOf(page.doc, deletesBlock(3), ySyncPluginKey));

  write(page, repair);

  expect(page.trips).toBe(0);
  expect(page.wire.at(-1)).toEqual(repair);
});

test("the backstop keeps from a writable room the editor's repair of an element that holds a held block, made with nothing unanswered, and the trip settles that it parked nothing", async () => {
  const artifact = artifactId();
  const server = await calloutHoldingAList();
  const page = await writerPage(artifact, 9611, server, undefined, BACKSTOPPED);
  await connected(page, server);
  expect(readerHeldBlocks(page.doc)).toEqual(new Set(["r-held", "r-nested"]));
  const repair = updateFrame(changeOf(page.doc, deletesBlock(3), ySyncPluginKey));
  const wireAt = page.wire.length;

  write(page, repair);

  expect(page.trips).toBe(1);
  expect(await page.outcomes[0]).toEqual({ parked: 0 });
  expect(page.wire.slice(wireAt)).toEqual([]);
  await serveWire(page, server);
  expect(shown(server)).toContain("The other writer's line.");
  expect(await rowsOf(artifact)).toEqual([]);
});

test("the backstop keeps from the room a live edit that deletes a block the room gave a list, and parks that edit with the trip", async () => {
  const artifact = artifactId();
  const server = await heldServer();
  const client = 9621;
  const page = await writerPage(artifact, client, server, undefined, {
    ...BACKSTOPPED,
    provider: true,
  });
  await connected(page, server);
  // The room sends the other writer's list under B.
  const list = listAdded(browserDoc(9622, server), 1, "The other writer's line.");
  Y.applyUpdate(server, list);
  await fromRoom(page, updateFrame(list));
  expect(readerHeldBlocks(page.doc)).toEqual(new Set(["r-held", "r-plain"]));
  const releasedAt = page.released.length;
  const wireAt = page.wire.length;

  changeOf(page.doc, deletesBlock(1));

  expect(page.wire.slice(wireAt)).toEqual([]);
  await expectTripParked(page, server, {
    artifact,
    client,
    fresh: 9623,
    seq: 1,
    releasedAt,
    held: ["r-held", "r-plain"],
  });
});

test("the backstop keeps from the room an offline deletion whose row the store gave no seq, keeps it in this tab's memory as a row that parks, and counts it", async () => {
  const logged = quietConsoleError();
  try {
    const artifact = artifactId();
    const server = await heldServer();
    changeOf(server, (doc) => appendBlock(doc, "callout", "c-room", "Inside the callout."));
    // The store throws as it is asked for the row, before it gives a seq.
    const page = await writerPage(
      artifact,
      9641,
      server,
      (store) => ({
        ...store,
        record() {
          throw new Error("The store takes no row.");
        },
      }),
      BACKSTOPPED
    );
    await connected(page, server);
    const deletion = changeOf(page.doc, deletesBlock(3));
    Y.applyUpdate(
      server,
      nestedRequirementAdded(browserDoc(9642, server), 3, "The other writer's line.")
    );

    await reconnect(page, server, [updateFrame(deletion)]);

    expect(shown(server)).toContain("The other writer's line.");
    expect(page.trips).toBe(1);
    expect(await page.outcomes[0]).toEqual({ parked: 1 });
    expect(
      (await readKeptRows(artifact, keptWriter.login)).rows
        .filter((row) => row.parked)
        .map((row) => row.update)
    ).toEqual([deletion]);
    expect(await rowsOf(artifact)).toEqual([]);
  } finally {
    logged.mockRestore();
  }
});

test("the backstop hold waits for the room's SyncStep2 after the socket's authentication, which Dispatch's server sends first, and keeps from the room an offline deletion of a callout into which the room put a requirement holding a list", async () => {
  const artifact = artifactId();
  const server = await heldServer();
  changeOf(server, (doc) => appendBlock(doc, "callout", "c-room", "Inside the callout."));
  const page = await writerPage(artifact, 9871, server, undefined, BACKSTOPPED);
  await connected(page, server);
  const deletion = changeOf(page.doc, deletesBlock(3));
  Y.applyUpdate(
    server,
    nestedRequirementAdded(browserDoc(9872, server), 3, "The other writer's line.")
  );
  const releasedAt = page.released.length;

  await reconnect(page, server, [updateFrame(deletion)]);

  expect(shown(server)).toContain("The other writer's line.");
  expect(page.trips).toBe(1);
  expect(page.released.slice(releasedAt)).toEqual([]);
  expect(await page.outcomes[0]).toEqual({ parked: 1 });
});

test("a read-only page's reconnect releases unjudged its SyncStep2, which carries the editor's repair of an element that holds a held block, once the socket's admission says read-only", async () => {
  const artifact = artifactId();
  const server = await calloutHoldingAList();
  const callout = server.getXmlFragment("prosemirror").get(3)._item?.id;
  if (callout === undefined) {
    throw new Error("the server's block 3 is the callout");
  }
  const page = await writerPage(artifact, 9631, server, undefined, BACKSTOPPED);
  await firstSync(page, server);
  await admit(page.sync, true);
  // The editor deletes an element it cannot build; the server drops what the socket sends.
  write(page, updateFrame(changeOf(page.doc, deletesBlock(3), ySyncPluginKey)));
  lose(page);
  const releasedAt = page.released.length;

  // The room's SyncStep2 comes before the authentication here, so the row shows the hold waits
  // for the authentication too; the sync holds its frames in either order.
  const step2 = await reconnect(page, server, [], { readOnly: true, roomStep2First: true });

  expect(page.trips).toBe(0);
  expect(page.released.slice(releasedAt)).toEqual([step2]);
  expect(deletes(syncPart(step2)?.payload ?? Uint8Array.of(), callout)).toBe(true);
});

// The editor's repair: y-prosemirror (`createNodeFromYElement`) deletes an element the editor's
// schema cannot build, in a transaction of its own whose origin is its sync plugin key and which
// carries no `addToHistory` meta. The rows below hold a pending row that puts a bare list item
// inside a requirement, outside every rule the server or the editor's schema takes, a content
// shape's wider one among them: the editor deletes the whole requirement, the person's text among
// it.

/** A server document holding a requirement whose paragraph reads `text`. */
function serverWithRequirement(text: string): Y.Doc {
  const server = new Y.Doc();
  server.clientID = 100;
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.insert(0, [new Y.XmlText(text)]);
  const requirement = new Y.XmlElement("requirement");
  requirement.insert(0, [paragraph]);
  server.getXmlFragment("prosemirror").insert(0, [requirement]);
  return server;
}

/** The ID of the requirement, the first block of a `serverWithRequirement` document. */
function requirementOf(server: Y.Doc): Y.ID {
  const id = server.getXmlFragment("prosemirror").get(0)._item?.id;
  if (id === undefined) {
    throw new Error("the document's first block is an element");
  }
  return id;
}

/** A bare list item put in the requirement by client `clientId` over `base`: an update the server
 *  refuses. */
function bareItemInRequirement(clientId: number, base: Y.Doc): Uint8Array {
  return changeOf(browserDoc(clientId, base), (doc) => {
    const requirement = doc.getXmlFragment("prosemirror").get(0);
    if (!(requirement instanceof Y.XmlElement)) {
      throw new Error("the document's first block is the requirement");
    }
    const paragraph = new Y.XmlElement("paragraph");
    paragraph.insert(0, [new Y.XmlText("A listed line.")]);
    const item = new Y.XmlElement("list_item");
    item.insert(0, [paragraph]);
    requirement.insert(requirement.length, [item]);
  });
}

/** The editor's repair of the document's first block, and the update it emits. */
function repairFirstBlock(doc: Y.Doc): Uint8Array {
  let update: Uint8Array | undefined;
  const capture = (emitted: Uint8Array, origin: unknown) => {
    if (origin === ySyncPluginKey) {
      update = emitted;
    }
  };
  doc.on("update", capture);
  doc.transact(() => doc.getXmlFragment("prosemirror").delete(0, 1), ySyncPluginKey);
  doc.off("update", capture);
  if (update === undefined) {
    throw new Error("the repair emits an update");
  }
  return update;
}

/** Whether `update` deletes the item `id`. */
function deletes(update: Uint8Array, id: Y.ID): boolean {
  return (
    Y.decodeUpdate(update)
      .ds.clients.get(id.client)
      ?.some((range) => range.clock <= id.clock && id.clock < range.clock + range.len) ?? false
  );
}

/** Whether the document still holds the content of the item `id`, deleted or not. */
function holdsContent(doc: Y.Doc, id: Y.ID): boolean {
  const item = itemAt(doc, id.client, id.clock);
  return item instanceof Y.Item && item.content instanceof Y.ContentType;
}

/** The payload of `written`, which must be a whole SyncStep2 frame as the provider writes one. */
function step2Payload(written: Uint8Array | undefined): Uint8Array {
  if (written === undefined) {
    throw new Error("the SyncStep2 goes out");
  }
  const decoder = createDecoder(written);
  readField(decoder); // the document name
  readVarUint(decoder); // Sync
  readVarUint(decoder); // SyncStep2
  const payload = readField(decoder);
  expect(written).toEqual(syncStep2Frame(payload));
  return payload;
}

for (const kind of ["ordinary", "recovery"] as const) {
  for (const earlier of [false, true]) {
    test(`the editor's repair made while a restored ${kind} row applies ${earlier ? "stays kept once the row restored before it is answered 1" : "is not sent at once, though nothing was unanswered before that row"}, and the row's refusal leaves its deletion out of the recovery row`, async () => {
      const artifact = artifactId();
      const server = serverWithRequirement("Edit the requirement body.");
      const requirement = requirementOf(server);
      const valid = changeOf(browserDoc(7000, server), (doc) =>
        appendParagraph(doc, "Another tab's paragraph.")
      );
      const invalid = bareItemInRequirement(7001, server);
      const save = kind === "recovery" ? storedRecovery : storedRow;
      if (earlier) await save(artifact, 7000, valid);
      const invalidKey = await save(artifact, 7001, invalid);
      const { doc, sent, sync } = await retainingPage(artifact, server);
      // The editor is mounted from a read-only admission on, so it is there when a writable one
      // restores the rows.
      await admit(sync, true);
      const provided = sentByProvider(doc);
      const fragment = doc.getXmlFragment("prosemirror");
      let repair: Uint8Array | undefined;
      const outgoingRepairs: (Uint8Array | undefined)[] = [];
      const capture = (update: Uint8Array, origin: unknown) => {
        if (origin === ySyncPluginKey) {
          repair = update;
          outgoingRepairs.push(sync.filterOutgoing(updateFrame(update)));
        }
      };
      // The editor's repair as y-prosemirror makes it while the restore applies: its observer runs
      // in the cleanup of the restore's transaction and, once the restored list is in the
      // requirement, deletes the requirement in a transaction of its own whose origin is its sync
      // plugin key and which carries no `addToHistory` meta.
      const repairInvalid = () => {
        const block = fragment.get(0);
        if (
          block instanceof Y.XmlElement &&
          block
            .toArray()
            .some((child) => child instanceof Y.XmlElement && child.nodeName === "list_item")
        ) {
          doc.transact(() => fragment.delete(0, 1), ySyncPluginKey);
        }
      };
      doc.on("update", capture);
      fragment.observeDeep(repairInvalid);
      try {
        sync.socketOpened();
        await admit(sync, false);
      } finally {
        fragment.unobserveDeep(repairInvalid);
        doc.off("update", capture);
      }
      if (repair === undefined) throw new Error("restoring the invalid row emits a repair");
      expect(deletes(repair, requirement)).toBe(true);
      expect(shown(doc)).not.toContain("Edit the requirement body.");
      expect(outgoingRepairs).toEqual([undefined]);
      expect(sync.filterOutgoing(updateFrame(repair))).toBeUndefined();
      expect(holdsContent(doc, requirement)).toBe(true);
      const sentBeforeAnswers = [...sent];
      // What reached the socket of each restored row: an ordinary row's own bytes, which the sync
      // sends, or a recovery row's diff, which the provider writes.
      const restoredBytes =
        kind === "ordinary" ? sent : provided.filter((update) => update !== repair);
      expect(restoredBytes).toHaveLength(earlier ? 2 : 1);
      if (earlier) {
        sync.frameWritten(updateFrame(restoredBytes[0] ?? Uint8Array.of(0, 0)));
        await sync.frameReceived(syncStatusFrame(true));
        // The repair waits for the row whose apply it repaired, not only for the row before it.
        expect(sent).toEqual(sentBeforeAnswers);
        expect(sync.filterOutgoing(updateFrame(repair))).toBeUndefined();
        expect(holdsContent(doc, requirement)).toBe(true);
        expect(await rowsOf(artifact)).toEqual([invalidKey]);
      }
      sync.frameWritten(updateFrame(restoredBytes.at(-1) ?? Uint8Array.of(0, 0)));
      await sync.frameReceived(syncStatusFrame(false));
      expect(await refuse(sync, [[7001, 0]])).toEqual(outcome(kind === "ordinary" ? 1 : 0, true));
      expect(sent).toEqual(sentBeforeAnswers);
      const recovery = await recoveryUpdate(artifact);
      const recovered = browserDoc(6002, server);
      Y.applyUpdate(recovered, recovery);
      const kept = browserDoc(6003, server);
      if (earlier) Y.applyUpdate(kept, valid);
      expect(shown(recovered)).toBe(shown(kept));
      expect(shown(recovered)).toContain("Edit the requirement body.");
      expect(deletes(recovery, requirement)).toBe(false);
    });
  }
}

test("the editor's repair made while a restored row is unanswered is sent in no Update, left out of a SyncStep2 and out of the refusal's recovery row", async () => {
  const artifact = artifactId();
  const server = serverWithRequirement("Edit the requirement body.");
  const requirement = requirementOf(server);
  const invalid = bareItemInRequirement(7001, server);
  await storedRow(artifact, 7001, invalid);
  const { doc, sent, sync } = await retainingPage(artifact, server);
  await admit(sync, false);
  expect(sent).toEqual([invalid]);

  const repair = repairFirstBlock(doc);
  expect(deletes(repair, requirement)).toBe(true);
  expect(shown(doc)).toBe("");
  // The document keeps what the repair deleted, for the recovery row.
  expect(holdsContent(doc, requirement)).toBe(true);

  // The repair's Update never reaches the socket; the row's own does.
  expect(sync.filterOutgoing(updateFrame(repair))).toBeUndefined();
  const row = updateFrame(invalid);
  expect(sync.filterOutgoing(row)).toBe(row);

  // A reconnect's SyncStep2 carries the row's insert, and no deletion of the requirement.
  const step2 = Y.encodeStateAsUpdate(doc, Y.encodeStateVector(server));
  expect(deletes(step2, requirement)).toBe(true);
  const payload = step2Payload(sync.filterOutgoing(syncStep2Frame(step2)));
  expect(carries(payload, 7001)).toBe(true);
  expect(deletes(payload, requirement)).toBe(false);
  const taken = browserDoc(6001, server);
  Y.applyUpdate(taken, payload);
  expect(shown(taken)).toContain("Edit the requirement body.");
  expect(shown(taken)).toContain("<list_item><paragraph>A listed line.");

  // The refusal drops the row, and its recovery row leaves the requirement standing.
  expect(await refuse(sync, [[7001, 0]])).toEqual(outcome(1));
  const recovery = await recoveryUpdate(artifact);
  const recovered = browserDoc(6002, server);
  Y.applyUpdate(recovered, recovery);
  expect(shown(recovered)).toBe(shown(server));
});

// A page whose editor mounts or renders only after the server refused the restored row, as a
// second tab can, repairs the block that row broke while the refusal waits on the store.
test("the editor's repair made while the refusal of a restored row is handled is sent in no Update and left out of the recovery row", async () => {
  const artifact = artifactId();
  const server = serverWithRequirement("Edit the requirement body.");
  const requirement = requirementOf(server);
  const invalid = bareItemInRequirement(7001, server);
  await storedRow(artifact, 7001, invalid);
  const { doc, sent, sync } = await retainingPage(artifact, server);
  await admit(sync, false);
  expect(sent).toEqual([invalid]);
  sync.frameWritten(updateFrame(invalid));
  await sync.frameReceived(syncStatusFrame(false));

  const refusal = refuse(sync, [[7001, 0]]);
  const repair = repairFirstBlock(doc);
  expect(deletes(repair, requirement)).toBe(true);
  expect(sync.filterOutgoing(updateFrame(repair))).toBeUndefined();
  expect(await refusal).toEqual(outcome(1));
  expect(sent).toEqual([invalid]);

  const recovery = await recoveryUpdate(artifact);
  expect(deletes(recovery, requirement)).toBe(false);
  const recovered = browserDoc(6002, server);
  Y.applyUpdate(recovered, recovery);
  expect(shown(recovered)).toBe(shown(server));
});

test("the editor's repair kept while a restored row is unanswered is released and sent once the server answers the row 1", async () => {
  const artifact = artifactId();
  const server = serverWithRequirement("Edit the requirement body.");
  const requirement = requirementOf(server);
  const invalid = bareItemInRequirement(7001, server);
  await storedRow(artifact, 7001, invalid);
  const { doc, sent, sync } = await retainingPage(artifact, server);
  await admit(sync, false);
  const repair = repairFirstBlock(doc);
  expect(sync.filterOutgoing(updateFrame(repair))).toBeUndefined();

  sync.socketOpened();
  sync.frameWritten(updateFrame(invalid));
  // Until the row's answer the page has sent the row alone.
  expect(sent).toEqual([invalid]);
  await sync.frameReceived(syncStatusFrame(true));

  expect(holdsContent(doc, requirement)).toBe(false);
  // The answer sends the repair once, in an update that deletes the requirement, and the
  // socket carries the frame the provider writes of it.
  expect(sent).toHaveLength(2);
  expect(sent[0]).toEqual(invalid);
  const released = sent[1] ?? Uint8Array.of(0, 0);
  expect(deletes(released, requirement)).toBe(true);
  const frame = updateFrame(released);
  expect(sync.filterOutgoing(frame)).toBe(frame);
});

test("the editor's repair kept while restored rows are unanswered is never sent once the server refuses one of them, though its answer 1 to the other is cleared after the refusal", async () => {
  const artifact = artifactId();
  const server = serverWithRequirement("Edit the requirement body.");
  const invalid = bareItemInRequirement(7001, server);
  await storedRow(artifact, 7001, invalid);
  const other = changeOf(browserDoc(7002, server), (doc) =>
    appendParagraph(doc, "Another tab's paragraph.")
  );
  await storedRow(artifact, 7002, other);
  // The store's drop of the answered row waits until the row lets it go (`clearing`), so the
  // answer's clearing ends after the refusal has dropped the list's row and left nothing unanswered.
  const clearing = Promise.withResolvers<void>();
  const { doc, sent, sync } = await retainingPage(artifact, server, (store) => ({
    ...store,
    async drop(keys) {
      await clearing.promise;
      return store.drop(keys);
    },
  }));
  await admit(sync, false);
  expect(sent).toEqual([invalid, other]);
  const repair = repairFirstBlock(doc);
  expect(sync.filterOutgoing(updateFrame(repair))).toBeUndefined();

  // The server answers the other row 1, then refuses the list and closes the socket.
  sync.socketOpened();
  sync.frameWritten(updateFrame(other));
  sync.frameWritten(updateFrame(invalid));
  const answered = sync.frameReceived(syncStatusFrame(true));
  expect(await refuse(sync, [[7001, 0]])).toEqual(outcome(1));
  clearing.resolve();
  await answered;

  expect(sent).toEqual([invalid, other]);
  // The recovery row leaves the repair out: the requirement stands, with the other row's
  // paragraph after it.
  const recovery = await recoveryUpdate(artifact);
  const recovered = browserDoc(6002, server);
  Y.applyUpdate(recovered, recovery);
  const kept = browserDoc(6003, server);
  Y.applyUpdate(kept, other);
  expect(shown(recovered)).toBe(shown(kept));
});

test("the editor's repair is sent once the server answers 1 the edit unanswered when it was made, though an edit made after it is still unanswered", async () => {
  const artifact = artifactId();
  const server = serverWithRequirement("Edit the requirement body.");
  const requirement = requirementOf(server);
  const invalid = bareItemInRequirement(7001, server);
  await storedRow(artifact, 7001, invalid);
  const { doc, sent, sync } = await retainingPage(artifact, server);
  await admit(sync, false);
  const repair = repairFirstBlock(doc);
  expect(sync.filterOutgoing(updateFrame(repair))).toBeUndefined();
  // A person's edit after the repair, which the server leaves unanswered.
  const typed = changeOf(doc, (page) => appendParagraph(page, "Typed after the repair."));

  sync.socketOpened();
  sync.frameWritten(updateFrame(invalid));
  sync.frameWritten(updateFrame(typed));
  expect(sent).toEqual([invalid]);
  await sync.frameReceived(syncStatusFrame(true));

  expect(holdsContent(doc, requirement)).toBe(false);
  // The answer to the row sends the repair once, in an update that deletes the requirement, and
  // the socket carries the frame the provider writes of it.
  expect(sent).toHaveLength(2);
  expect(sent[0]).toEqual(invalid);
  const released = sent[1] ?? Uint8Array.of(0, 0);
  expect(deletes(released, requirement)).toBe(true);
  const frame = updateFrame(released);
  expect(sync.filterOutgoing(frame)).toBe(frame);
});

test("the editor's repair stays kept and unsent while an edit made before it is unanswered, though the server answered another of them 1", async () => {
  const artifact = artifactId();
  const server = serverWithRequirement("Edit the requirement body.");
  const requirement = requirementOf(server);
  const invalid = bareItemInRequirement(7001, server);
  await storedRow(artifact, 7001, invalid);
  const { doc, sent, sync } = await retainingPage(artifact, server);
  await admit(sync, false);
  // A person's edit before the repair, which the server leaves unanswered.
  const typed = changeOf(doc, (page) => appendParagraph(page, "Typed before the repair."));
  const repair = repairFirstBlock(doc);

  sync.socketOpened();
  sync.frameWritten(updateFrame(invalid));
  sync.frameWritten(updateFrame(typed));
  await sync.frameReceived(syncStatusFrame(true));

  expect(sent).toEqual([invalid]);
  expect(sync.filterOutgoing(updateFrame(repair))).toBeUndefined();
  expect(holdsContent(doc, requirement)).toBe(true);
});

test("the editor's repair kept while a restored row is unanswered is dropped unsent once the server closes the socket as rebuilt for that row", async () => {
  const artifact = artifactId();
  const server = serverWithRequirement("Edit the requirement body.");
  const requirement = requirementOf(server);
  const invalid = bareItemInRequirement(7001, server);
  await storedRow(artifact, 7001, invalid);
  const { doc, sent, sync } = await retainingPage(artifact, server);
  await admit(sync, false);
  const repair = repairFirstBlock(doc);

  sync.socketOpened();
  sync.frameWritten(updateFrame(invalid));
  await sync.frameReceived(syncStatusFrame(false));
  await sync.rebuilt();

  // The rebuild leaves no edit unanswered, yet the repair is never sent, and the document keeps
  // what it deleted.
  expect(sent).toEqual([invalid]);
  expect(holdsContent(doc, requirement)).toBe(true);
  // Nor is the repair kept: its frame is no longer one the sync knows.
  const frame = updateFrame(repair);
  expect(sync.filterOutgoing(frame)).toBe(frame);
});

test("the editor's repair of a block the server sent, with no edit unanswered, goes out as it is", async () => {
  const artifact = artifactId();
  const server = serverWithRequirement("Edit the requirement body.");
  const requirement = requirementOf(server);
  Y.applyUpdate(server, bareItemInRequirement(7002, server));
  const { doc, sync } = await retainingPage(artifact, server);
  await admit(sync, false);

  const repair = repairFirstBlock(doc);
  expect(deletes(repair, requirement)).toBe(true);
  const update = updateFrame(repair);
  expect(sync.filterOutgoing(update)).toBe(update);
  const step2 = syncStep2Frame(Y.encodeStateAsUpdate(doc, Y.encodeStateVector(server)));
  expect(sync.filterOutgoing(step2)).toBe(step2);
  // Nothing could take the repair back, so Yjs collects what it deleted at once.
  expect(holdsContent(doc, requirement)).toBe(false);
});
