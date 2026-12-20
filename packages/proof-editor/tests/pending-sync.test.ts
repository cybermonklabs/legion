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

import { discardPendingEdits, listKeptDocuments, readKeptRows } from "../src/pending-edits";
import {
  newFormKey,
  type PendingEdits,
  type PendingKey,
  type RowWriter,
} from "../src/pending-rows";
import {
  type PendingState,
  type PendingSync,
  type RefusalOutcome,
  startPendingSync,
} from "../src/pending-sync";
import { readField } from "../src/sync-wire";
import { withFakeIndexedDB } from "./fake-indexeddb";
import { holdWrite } from "./held-write";
import {
  appendParagraph,
  artifactId,
  browserDoc,
  carries,
  changeOf,
  closeStores,
  destroySyncs,
  frame,
  NAME,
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
  syncStep2Frame,
  typeInto,
  typeParagraph,
  updateFrame,
} from "./pending-fixture";
import { deleteStoredRowsOf, putNewFormRow, storedRowsOf, v36Reach } from "./pending-raw";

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
  sync.socketOpened();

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

// An answer of 0 to the resent row's frame is no receipt, and a socket that closes before any
// answer leaves the next socket's answers to that socket's frames: neither deletes the row.
test("a resent row stays on a 0, and on a close before its answer", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const saved = await savedEdit(artifact, server, " saved");
  Y.applyUpdate(server, saved);
  const { sent, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));
  const [row] = await rowsOf(artifact);
  sync.socketOpened();
  await admit(sync, false);
  expect(sent).toEqual([saved]);

  sync.frameWritten(updateFrame(saved));
  await sync.frameReceived(syncStatusFrame(false));
  expect(await rowsOf(artifact)).toEqual([row]);

  sync.frameWritten(updateFrame(saved));
  sync.socketOpened();
  const logged = quietConsoleError();
  try {
    await sync.frameReceived(syncStatusFrame(true));
  } finally {
    logged.mockRestore();
  }
  expect(await rowsOf(artifact)).toEqual([row]);
});

// The SyncStatus messages a read-only document socket of envoy-dispatch received for an Update it
// sent while the room held an unstored edit and then for a SyncStep2 (the Go row "a read-only
// socket receives the 0 for its Update before the 1 for its SyncStep2" in
// packages/envoy/internal/dispatch/docs/receipt_test.go writes them). The page pairs each answer
// with its own frame, so the 1 for the SyncStep2 deletes nothing the 0 kept: the resent row stays.
test("the answers envoy-dispatch sends an Update and then a SyncStep2 keep the Update's row", async () => {
  const fixture = (await Bun.file(
    new URL("./fixtures/receipt-pairing.json", import.meta.url)
  ).json()) as {
    received: string[];
  };
  const received = fixture.received.map((hex) => Uint8Array.from(Buffer.from(hex, "hex")));
  expect(received).toHaveLength(2);
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const saved = await savedEdit(artifact, server, " saved");
  Y.applyUpdate(server, saved);
  const { sent, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));
  const [row] = await rowsOf(artifact);
  sync.socketOpened();
  await admit(sync, false);
  expect(sent).toEqual([saved]);

  // The socket the fixture was captured on was admitted read-only: its admission reaches the page
  // before it writes either frame.
  sync.authenticated(true);
  sync.frameWritten(updateFrame(saved));
  sync.frameWritten(syncStep2Frame(new Uint8Array([0, 0])));
  for (const answer of received) {
    await sync.frameReceived(answer);
  }

  expect(await rowsOf(artifact)).toEqual([row]);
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

/** Sets the page's pause between replayed rows (`window.__dispatchReplayPause`), which a browser
 *  check sets before the page loads, for the rest of the row. */
function pauseReplays(pause: (rowsApplied: number) => Promise<void>): void {
  const previous = Object.getOwnPropertyDescriptor(globalThis, "window");
  Object.defineProperty(globalThis, "window", {
    configurable: true,
    value: { __dispatchReplayPause: pause },
    writable: true,
  });
  cleanups.push(() => {
    if (previous === undefined) Reflect.deleteProperty(globalThis, "window");
    else Object.defineProperty(globalThis, "window", previous);
  });
}

// A browser check holds a replay between two of its rows (`window.__dispatchReplayPause`), and
// deletes the document or closes the page meanwhile. A page torn down during the pause, and one
// admitted read-only during it, apply no further row, and every edit stays saved: a restored row
// stays in the store until the server answers a frame that carried it, so the row applied before
// the pause and the row after it both stay as they were.
test.each([
  ["torn down", (sync: PendingSync) => sync.destroy()],
  ["admitted read-only", (sync: PendingSync) => sync.authenticated(true)],
] as const)(
  "a replay held between its rows and %s meanwhile applies no further row and keeps every edit saved",
  async (_how, meanwhile) => {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    const [one, two] = await savedChanges(
      artifact,
      server,
      (browser) => typeInto(browser, " one"),
      (browser) => typeInto(browser, " two")
    );
    const pauses: number[] = [];
    const held = Promise.withResolvers<void>();
    pauseReplays(async (rowsApplied) => {
      pauses.push(rowsApplied);
      await held.promise;
    });
    const { doc, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));

    sync.authenticated(false);
    const replay = sync.synced();
    await eventually("the replay pauses after its first row", () => expect(pauses).toEqual([1]));
    meanwhile(sync);
    held.resolve();
    await replay;

    expect(paragraphText(doc).toString()).toBe("shared one");
    expect(byClient(await rowsOf(artifact))).toEqual(byClient([one?.key, two?.key]));
  }
);

// A replay held between its rows, after a row that parks, and torn down meanwhile: the page's
// store is closed, so the replay marks nothing, logs nothing, and every row stays as it was for
// the next admission to judge.
test("a replay torn down during its pause after a row that parks marks none and logs nothing", async () => {
  const artifact = artifactId();
  const lost = serverWith("shared", 100);
  const [one, two] = await savedChanges(
    artifact,
    lost,
    (browser) => typeInto(browser, " stale one"),
    (browser) => typeInto(browser, " stale two")
  );
  const pauses: number[] = [];
  const held = Promise.withResolvers<void>();
  pauseReplays(async (rowsApplied) => {
    pauses.push(rowsApplied);
    await held.promise;
  });
  const logged = spyOn(console, "error");
  cleanups.push(() => logged.mockRestore());
  const { doc, sync } = await scripted(artifact, Y.encodeStateAsUpdate(serverWith("shared", 200)));

  sync.authenticated(false);
  const replay = sync.synced();
  await eventually("the replay pauses after its parked row", () => expect(pauses).toEqual([0]));
  sync.destroy();
  held.resolve();
  await replay;

  expect(logged).not.toHaveBeenCalled();
  expect(paragraphText(doc).toString()).toBe("shared");
  expect(await storedRowsOf(artifact)).toEqual([
    expect.not.objectContaining({ parked: true }),
    expect.not.objectContaining({ parked: true }),
  ]);
  expect(byClient(await rowsOf(artifact))).toEqual(byClient([one?.key, two?.key]));
});

// A document takes updates from its socket while a replay is held. The row after the pause is
// judged against the document as it then stands: a row typed after an update the document took
// meanwhile applies, rather than parking as a row typed against a history the document lacks.
// The update is another tab's, typed after the first row, and the second row is typed after it.
test("a replay held between its rows judges the next row against what the document took meanwhile", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  // The other tab's update, which the second row's browser took before it typed.
  const meanwhile: Uint8Array[] = [];
  await savedChanges(
    artifact,
    server,
    (browser) => typeInto(browser, " one"),
    (browser) => {
      const other = new Y.Doc();
      Y.applyUpdate(other, Y.encodeStateAsUpdate(browser));
      other.on("update", (update: Uint8Array) => meanwhile.push(update));
      typeInto(other, " meanwhile");
      for (const update of meanwhile) Y.applyUpdate(browser, update);
      typeInto(browser, " two");
    }
  );
  const pauses: number[] = [];
  const held = Promise.withResolvers<void>();
  pauseReplays(async (rowsApplied) => {
    pauses.push(rowsApplied);
    await held.promise;
  });
  const { doc, states, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));

  sync.authenticated(false);
  const replay = sync.synced();
  await eventually("the replay pauses after its first row", () => expect(pauses).toEqual([1]));
  for (const update of meanwhile) Y.applyUpdate(doc, update, SERVER);
  held.resolve();
  await replay;

  expect(pauses).toEqual([1]);
  expect(paragraphText(doc).toString()).toBe("shared one meanwhile two");
  expect(states.at(-1)?.kept).toBe(0);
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
        written: row.written.then(async (seq) => {
          reachedHold();
          await firstWriteHeld;
          return seq;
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

// The store writes a row above a number another tab took under this client
// (`PendingEdits.record`), so the row of a covered edit can hold a number no frame named, with
// that tab's row below it. A SyncStep2 acknowledgement clears the rows it answered - the covered
// edit's and the other tab's - and leaves the later edit's row, which it did not answer, to that
// edit's own acknowledgement.
test("a SyncStep2 acknowledgement leaves the row of an edit it did not answer, beside rows written above a taken number", async () => {
  const logged = quietConsoleError();
  const { artifact, doc, sync, type } = await scripted();
  try {
    // Another tab takes this client's next number, which the store this sync opened does not know.
    await putNewFormRow({
      artifactId: artifact,
      at: 1,
      clientId: doc.clientID,
      seq: 1,
      update: Uint8Array.of(0, 0),
    });
    sync.socketOpened();
    type("first");
    sync.frameWritten(syncStep2Frame(Y.encodeStateAsUpdate(doc)));
    const second = type(" second");
    await sync.saved();
    // The first edit met the taken number, so its row and the second's stand above that tab's,
    // in the order they were typed (`PendingEdits.record`).
    expect(await rowsOf(artifact)).toEqual(
      [1, 3, 4].map((seq) => newFormKey(artifact, doc.clientID, seq))
    );

    await sync.frameReceived(syncStatusFrame(true));
    expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 4)]);

    sync.frameWritten(updateFrame(second));
    await sync.frameReceived(syncStatusFrame(true));
    expect(await rowsOf(artifact)).toEqual([]);
    expect(logged).not.toHaveBeenCalled();
  } finally {
    logged.mockRestore();
  }
});

// A host that cannot wait for `saved`, as one whose page is unmounted, only starts the save and
// tears the connection down in the same task (Dispatch's `ProofDocument`). The edit the editor
// took then is still stored: its write is asked of the store before the teardown closes it.
test("an edit recorded in the task that tears the sync down is stored", async () => {
  const { artifact, doc, states, sync, type } = await scripted();
  // The store is open and the first count given, as it is long before a page tears down.
  await eventually("the first report", () => expect(states).toHaveLength(1));

  type("typed as the page closes");
  sync.destroy();

  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 1)]);
});

// The same with a write already out: the store runs its writes one after another (`inOrder`), so
// the last edit's transaction is made only once the one before it is done, and the store's close
// that `destroy` queues must wait for it too, or the closed connection refuses the person's last
// input.
test("two edits recorded in the task that tears the sync down are both stored", async () => {
  const logged = quietConsoleError();
  try {
    const { artifact, states, sync, type } = await scripted();
    await eventually("the first report", () => expect(states).toHaveLength(1));

    type("the keystroke before");
    type(" the last input the unmount read");
    sync.destroy();

    await eventually("both edits are stored rows", async () =>
      expect(await rowsOf(artifact)).toHaveLength(2)
    );
    expect(logged).not.toHaveBeenCalled();
  } finally {
    logged.mockRestore();
  }
});

// A page about to tear its editor down waits until what the editor last took is a saved row
// (Dispatch's `ProofDocument`, `saveInputBeforeTeardown`): `saved` settles once the store has
// answered the write of each edit recorded before it, and of each recorded while it waits.
test("saved settles once the write of each edit recorded before it or while it waits is answered", async () => {
  // Each recorded edit's write, answered once the row calls its resolver.
  const writes: (() => void)[] = [];
  const wrapStore = (edits: PendingEdits): PendingEdits => ({
    ...edits,
    record(update) {
      const row = edits.record(update);
      const write = Promise.withResolvers<void>();
      writes.push(write.resolve);
      return {
        seq: row.seq,
        written: row.written.then(async (seq) => {
          await write.promise;
          return seq;
        }),
      };
    },
  });
  const { artifact, doc, sync, type } = await scripted(artifactId(), undefined, wrapStore);
  await sync.saved();

  sync.socketOpened();
  const first = type("first");
  let settled = false;
  const saving = sync.saved().then(() => {
    settled = true;
  });
  type(" second");
  await eventually("both writes are asked for", () => expect(writes).toHaveLength(2));
  writes[0]?.();
  // The acknowledgement clears the first row only once its write is answered, so once it has
  // cleared it, a `saved` that waited for the first edit alone would have settled.
  sync.frameWritten(updateFrame(first));
  await sync.frameReceived(syncStatusFrame(true));
  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 2)]);
  expect(settled, "saved waits for the edit recorded while it waited").toBe(false);
  writes[1]?.();
  await saving;
});

/** A store that refuses the write of each row recorded while `refusing()` holds, as a browser over
 *  its quota does, and answers every other write as `edits` does. */
function refusingStore(
  refusing: () => boolean,
  quota: unknown
): (edits: PendingEdits) => PendingEdits {
  return (edits) => ({
    ...edits,
    record(update) {
      const row = edits.record(update);
      return refusing()
        ? { seq: row.seq, written: row.written.then(() => Promise.reject(quota)) }
        : row;
    },
  });
}

// `saved` answers whether the store holds each edit it waited for. An edit whose write the store
// refused - the browser's quota, say - is held by nothing but this page, so `saved` names it as
// unsaved, with the text it inserts; an edit the store holds it does not name.
test("saved names each edit whose write the store refused as unsaved, with the text it inserts", async () => {
  const quota = new DOMException("The quota has been exceeded.", "QuotaExceededError");
  let refusing = false;
  const logged = quietConsoleError();
  try {
    const { sync, type } = await scripted(
      artifactId(),
      undefined,
      refusingStore(() => refusing, quota)
    );
    type("stored");
    expect((await sync.saved()).unsaved).toEqual([]);
    refusing = true;
    type(" refused");
    type(" twice");

    const outcome = await sync.saved();

    expect(outcome.unsaved).toEqual([
      { from: expect.any(Number), text: " refused twice", to: expect.any(Number) },
    ]);
    expect(logged).toHaveBeenCalledWith("Could not store a pending document edit", quota);
  } finally {
    logged.mockRestore();
  }
});

// An edit the store refused that the server then acknowledges is held by Postgres: `saved` no
// longer names it.
test("saved no longer names a refused edit once the server acknowledges it", async () => {
  const logged = quietConsoleError();
  try {
    const { sync, type } = await scripted(
      artifactId(),
      undefined,
      refusingStore(() => true, new Error("QuotaExceededError"))
    );
    sync.socketOpened();
    const refused = type("refused");
    expect((await sync.saved()).unsaved).toHaveLength(1);

    sync.frameWritten(updateFrame(refused));
    await sync.frameReceived(syncStatusFrame(true));

    expect((await sync.saved()).unsaved).toEqual([]);
  } finally {
    logged.mockRestore();
  }
});

// The store writes a row above a key another tab took under this client, and answers the number
// the row holds (`PendingEdits.record`). An Update frame's acknowledgement clears that edit's row
// by the number the write answered: the number the edit first asked for is the other tab's row,
// which this page never sent and must keep.
test("an acknowledgement clears the row the store moved, and keeps the row whose key it was moved off", async () => {
  const { artifact, doc, sync, type } = await scripted();
  // The other tab's row, written straight to the store under this client, as a move of the input
  // a going page kept writes one (`./unload-fallback.ts`).
  await putNewFormRow({
    artifactId: artifact,
    at: 1,
    clientId: doc.clientID,
    seq: 1,
    update: Uint8Array.of(0, 0),
  });
  sync.socketOpened();
  const typed = type("typed");
  await sync.saved();
  expect(await rowsOf(artifact)).toEqual(
    [1, 2].map((seq) => newFormKey(artifact, doc.clientID, seq))
  );

  sync.frameWritten(updateFrame(typed));
  await sync.frameReceived(syncStatusFrame(true));

  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 1)]);
});

// The server refuses the update that carried the moved row's edit. The row the store moved is the
// one that parks, under the number it holds: the key the edit first asked for is the other tab's
// row, which this page never sent.
test("a refusal parks the row the store moved, and leaves the row whose key it was moved off", async () => {
  const { artifact, doc, sync, type } = await scripted();
  await putNewFormRow({
    artifactId: artifact,
    at: 1,
    clientId: doc.clientID,
    seq: 1,
    update: Uint8Array.of(0, 0),
  });
  sync.socketOpened();
  const typed = type("typed");
  await sync.saved();

  sync.frameWritten(updateFrame(typed));
  sync.refusalSeen(new Map([[doc.clientID, 0]]));
  await sync.frameReceived(syncStatusFrame(false));
  await sync.refused();

  // The refusal also writes its recovery row, which holds the refused content.
  const stored = await storedRowsOf(artifact);
  expect(
    stored.filter((row) => row.parked === true).map((row) => row.seq),
    "the moved row is the one that parks"
  ).toEqual([2]);
  expect(
    stored.find((row) => row.seq === 1),
    "the row whose key the write was moved off is left as it was"
  ).toEqual(expect.not.objectContaining({ parked: true }));
});

// What a page shows as not saved is the edits no store holds, which it reads again at each report
// (Dispatch's `UnsavedInput`, through `editing-session.ts`). One refused edit leaving that list as
// another joins it changes no count: the rows stored stay 0 and the edits no store holds stay 1.
// The report is owed all the same, or the page keeps showing the text of an edit the server has
// since taken in place of the one it is still holding.
test("a report is given where one refused edit leaves the unsaved list as another joins it", async () => {
  const held = Promise.withResolvers<void>();
  const reached = Promise.withResolvers<void>();
  let holdNextCount = false;
  let refusals = 0;
  const quota = new Error("QuotaExceededError");
  const wrapStore = (edits: PendingEdits): PendingEdits => ({
    ...edits,
    record() {
      // The store takes nothing, as a browser over its quota takes nothing: no row is written, so
      // no count of the document's rows changes as the edits no store holds change. The row counts
      // each refusal before the sync reads it: the sync's own handler runs on the turn after.
      refusals += 1;
      return { seq: 0, written: Promise.reject(quota) };
    },
    async tally() {
      const taken = await edits.tally();
      if (!holdNextCount) {
        return taken;
      }
      // The report the acknowledgement asks for, held open while the second edit is refused: both
      // changes are then in one report, which is where a count tells them apart from no change.
      holdNextCount = false;
      reached.resolve();
      await held.promise;
      return taken;
    },
  });
  const logged = quietConsoleError();
  try {
    const { states, sync, type } = await scripted(artifactId(), undefined, wrapStore);
    sync.socketOpened();
    const first = type("first");
    await eventually("the first edit is shown as not saved", async () =>
      expect((await sync.saved()).unsaved).toHaveLength(1)
    );
    const reportsBefore = states.length;

    holdNextCount = true;
    sync.frameWritten(updateFrame(first));
    const acknowledged = sync.frameReceived(syncStatusFrame(true));
    await reached.promise;
    const refusalsBefore = refusals;
    type(" second");
    // No `saved` here: it waits for the report this row is holding open.
    await eventually("the second edit's write is refused", () =>
      expect(refusals).toBeGreaterThan(refusalsBefore)
    );
    for (let turn = 0; turn < 20; turn += 1) await Promise.resolve();
    held.resolve();
    await acknowledged;

    await eventually("the report that names the edits no store holds now", () =>
      expect(states.length).toBeGreaterThan(reportsBefore)
    );
    expect((await sync.saved()).unsaved).toEqual([
      { from: expect.any(Number), text: " second", to: expect.any(Number) },
    ]);
  } finally {
    logged.mockRestore();
  }
});

// A browser that keeps no store - a private window, a storage policy - holds each edit in this
// page's memory alone until the server acknowledges it, which a reload loses, so `saved` names
// each edit no acknowledgement has cleared, whichever frame carried it.
test("with no store, saved names each edit the server has not acknowledged as unsaved", async () => {
  const doc = new Y.Doc();
  const sync = startPendingSync({
    artifactId: artifactId(),
    doc,
    onChange() {},
    remoteOrigin: SERVER,
    send() {},
    store: Promise.resolve(undefined),
  });
  cleanups.push(() => sync.destroy());
  expect((await sync.saved()).unsaved).toEqual([]);
  sync.socketOpened();
  const updates: Uint8Array[] = [];
  doc.on("update", (update: Uint8Array) => updates.push(update));
  typeInto(doc, "acknowledged");
  typeInto(doc, " unsent");

  sync.frameWritten(updateFrame(updates[0] ?? new Uint8Array()));
  await sync.frameReceived(syncStatusFrame(true));
  expect((await sync.saved()).unsaved.map((entry) => entry.text)).toEqual([" unsent"]);

  sync.frameWritten(syncStep2Frame(Y.encodeStateAsUpdate(doc)));
  await sync.frameReceived(syncStatusFrame(true));
  expect((await sync.saved()).unsaved).toEqual([]);
});

// The toolbar draws each report (`PendingState`). An edit whose write to the store is still in
// flight, or that the store then refuses - the browser's quota, say - is held by no store, so no
// report counts it: the page never shows it as saved, while its write is out or after.
test("no report counts an edit whose write is in flight or that the store refuses", async () => {
  let refused: Uint8Array | undefined;
  const held = holdWrite((row) => refused !== undefined && row.update === refused);
  cleanups.push(() => held.restore());
  const logged = quietConsoleError();
  cleanups.push(() => logged.mockRestore());
  const { states, type } = await scripted();
  await eventually("the first report", () =>
    expect(states.map((state) => state.count)).toEqual([0])
  );

  type("stored");
  refused = type(" refused");
  // The refused edit's write runs only once the stored edit's has committed and that commit's
  // report has been given or dropped.
  await held.running;
  expect(
    states.map((state) => state.count),
    "while the write is in flight"
  ).toEqual([0]);
  held.refuse();

  await eventually("the report after the refusal", () =>
    expect(states.map((state) => state.count)).toEqual([0, 1])
  );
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
        const read = (await readKeptRows(artifact, undefined)).filter(
          (row) => row.clientId === old.key[1]
        );
        const listed = (await listKeptDocuments(undefined))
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
          : spyOn(Object.getPrototypeOf(indexedDB) as IDBFactory, "open").mockImplementation(() => {
              throw new DOMException("The backing store failed.", "UnknownError");
            });
      try {
        await expect(discardPendingEdits([key])).rejects.toBeDefined();
      } finally {
        refusing.mockRestore();
      }

      expect((await readKeptRows(artifact, undefined)).map((row) => [row.key, row.parked])).toEqual(
        [[key, true]]
      );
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
// while opens keep failing removes them, in a tab that once opened IndexedDB too.
test("a Discard while IndexedDB refuses to open removes the rows a page whose store is in memory kept through a refusal", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const logged = quietConsoleError();
  try {
    expect(await readKeptRows(artifact, undefined)).toEqual([]);
    const doc = browserDoc(9211, server);
    const sync = startPendingSync({
      artifactId: artifact,
      doc,
      onChange: () => {},
      remoteOrigin: SERVER,
      send: () => {},
      store: Promise.resolve(undefined),
    });
    cleanups.push(() => sync.destroy());
    await admit(sync, false);
    const refusedAt = Y.getState(doc.store, doc.clientID);
    changeOf(doc, (page) => appendParagraph(page, "refused"));
    expect(await refuse(sync, [[doc.clientID, refusedAt]])).toEqual(outcome(1, true, 1, 1));
    const key = newFormKey(artifact, doc.clientID, 1);
    const kept = async () =>
      (await readKeptRows(artifact, undefined)).filter((row) => row.parked).map((row) => row.key);
    expect(await kept()).toEqual([key]);
    sync.destroy();

    const refusing = spyOn(
      Object.getPrototypeOf(indexedDB) as IDBFactory,
      "open"
    ).mockImplementation(() => {
      throw new DOMException("The backing store failed.", "UnknownError");
    });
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
  const start = (doc: Y.Doc) => {
    const sent: Uint8Array[] = [];
    const states: PendingState[] = [];
    const started = startPendingSync({
      artifactId: artifact,
      doc,
      onChange: (state) => states.push(state),
      remoteOrigin: SERVER,
      send: (update) => sent.push(update),
      store: Promise.resolve(undefined),
    });
    cleanups.push(() => started.destroy());
    return { sent, states, sync: started };
  };
  const doc = browserDoc(9201, server);
  const first = start(doc);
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
  const second = start(reloaded);
  await admit(second.sync, false);
  expect(second.sent).toEqual([a]);
  expect(
    [...provided, ...second.sent].some((update) => carries(update, doc.clientID, refusedAt))
  ).toBe(false);
  expect(paragraphText(reloaded).toString()).toBe("shared a");
  expect(second.states.at(-1)).toMatchObject({ count: 2, kept: 2, stored: false });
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

// A server that does not judge a parked Update answers it 1; Dispatch answers it 0, which the next
// test plays.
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

// Dispatch answers 0 a frame part of which waits outside its store - a guarded
// part not yet judged, or a parked deletion - so the page keeps the frame's row. Once that part
// lands, the room asks the page for its state again (Server.ResyncPeer), the provider answers
// with a SyncStep2 on the same socket, and that SyncStep2's 1 retires the row (envoy's
// docs/parked_resync_test.go plays the server's side).
test("an Update answered 0 keeps its row until the SyncStep2 that answers the room's resync is answered 1, with no reconnect", async () => {
  const { artifact, doc, sync, type } = await scripted();
  await admit(sync, false);
  sync.socketOpened();
  sync.frameWritten(updateFrame(type("waits on the room")));
  await sync.frameReceived(syncStatusFrame(false));
  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 1)]);

  sync.frameWritten(syncStep2Frame(Y.encodeStateAsUpdate(doc)));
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

/**
 * A page of Yjs client `clientId` over `server`'s document, started as the transport starts one,
 * whose rows name `keptWriter`, with each update its sync sent and each report it gave.
 * `wrapStore` stands in for its store, as `scripted`'s does.
 */
async function writerPage(
  artifact: string,
  clientId: number,
  server: Y.Doc,
  wrapStore: (store: PendingEdits) => PendingEdits = (store) => store
): Promise<{ doc: Y.Doc; sent: Uint8Array[]; states: PendingState[]; sync: PendingSync }> {
  const doc = browserDoc(clientId, server);
  const store = wrapStore(await storeFor(artifact, clientId, undefined, keptWriter));
  const sent: Uint8Array[] = [];
  const states: PendingState[] = [];
  const sync = startPendingSync({
    artifactId: artifact,
    doc,
    onChange: (state) => states.push(state),
    remoteOrigin: SERVER,
    send: (update) => sent.push(update),
    store: Promise.resolve(store),
    writer: keptWriter,
  });
  cleanups.push(() => sync.destroy());
  return { doc, sent, states, sync };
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
    const parked = (await readKeptRows(artifact, keptWriter.login)).filter((row) => row.parked);
    expect(parked.map((row) => [row.key, row.login, row.document])).toEqual([
      [keptKey, keptWriter.login, keptWriter.document],
    ]);
    expect(parked.every((row) => carries(row.update, client, refusedAt))).toBe(true);
    const listed = (await listKeptDocuments(keptWriter.login)).find(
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
    const left = await readKeptRows(artifact, keptWriter.login);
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
      const kept = (await readKeptRows(artifact, keptWriter.login)).filter((row) => row.parked);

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
 *  `close` closes. */
async function closablePage(artifact: string, clientId: number, server: Y.Doc) {
  const { opened: page, close } = await withClosableConnections(() =>
    writerPage(artifact, clientId, server)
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
    const read = await readKeptRows(artifact, keptWriter.login);
    expect(read.map((row) => [row.key, row.parked])).toEqual([[key, true]]);
    expect(read.every((row) => carries(row.update, client, refusedAt))).toBe(true);
    const listed = (await listKeptDocuments(keptWriter.login)).find(
      (entry) => entry.artifactId === artifact
    );
    expect(listed?.rows.map((row) => [row.key, row.parked])).toEqual([[key, true]]);

    await discardPendingEdits([key]);

    expect(await readKeptRows(artifact, keptWriter.login)).toEqual([]);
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
      const read = await readKeptRows(artifact, keptWriter.login);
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
      (await readKeptRows(artifact, keptWriter.login)).map((row) => [row.key, row.parked])
    ).toEqual([[key, true]]);

    const next = await writerPage(artifact, 9623, server);
    await admit(next.sync, false);

    expect(next.sent).toEqual([]);
    expect(shown(next.doc)).not.toContain("refused");
    expect(
      (await readKeptRows(artifact, keptWriter.login)).map((row) => [row.key, row.parked])
    ).toEqual([[key, true]]);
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
// (A2), or its row may have gone with the site's data (A). The recovery update kept in this tab's
// memory carries it to the next admission in this tab, which records, stores and sends it.
for (const unrefused of ["its write failed", "its row was deleted with the site's data"] as const) {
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
        changeOf(page.doc, (doc) => typeInto(doc, " unrefused"));
      } else {
        changeOf(page.doc, (doc) => typeInto(doc, " unrefused"));
        await eventually("the unrefused edit's row stored", async () =>
          expect(await rowsOf(artifact)).toHaveLength(1)
        );
        close();
        await deleteStoredRowsOf(artifact);
      }
      const refusedAt = Y.getState(page.doc.store, client);
      changeOf(page.doc, (doc) => appendParagraph(doc, "refused"));
      await refuseStep2(page, server);

      expect(await refuse(page.sync, [[client, refusedAt]])).toEqual(outcome(1, true, 1, 1));

      const next = await writerPage(artifact, 9632, server);
      const provided = sentByProvider(next.doc);
      await admit(next.sync, false);

      expect(provided.some((update) => carries(update, client, unrefusedAt))).toBe(true);
      expect(provided.some((update) => carries(update, client, refusedAt))).toBe(false);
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
        (await readKeptRows(artifact, keptWriter.login))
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
 *  tab's memory a recovery update that carries the unrefused edit. */
async function refusedBesideAFailedWrite(artifact: string, server: Y.Doc, client: number) {
  const { close, page } = await closablePage(artifact, client, server);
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
      const invalid = listInRequirement(7001, server);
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

// The editor's repair: y-prosemirror (`createNodeFromYElement`) deletes an element the editor's
// schema cannot build, in a transaction of its own whose origin is its sync plugin key and which
// carries no `addToHistory` meta. The rows below hold a pending row that puts a bullet list inside
// a requirement, which neither the server nor the editor's schema takes: the editor deletes the
// whole requirement, the person's text among it.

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

/** A bullet list put in the requirement by client `clientId` over `base`: an update the server
 *  refuses. */
function listInRequirement(clientId: number, base: Y.Doc): Uint8Array {
  return changeOf(browserDoc(clientId, base), (doc) => {
    const requirement = doc.getXmlFragment("prosemirror").get(0);
    if (!(requirement instanceof Y.XmlElement)) {
      throw new Error("the document's first block is the requirement");
    }
    const paragraph = new Y.XmlElement("paragraph");
    paragraph.insert(0, [new Y.XmlText("A listed line.")]);
    const item = new Y.XmlElement("list_item");
    item.insert(0, [paragraph]);
    const list = new Y.XmlElement("bullet_list");
    list.insert(0, [item]);
    requirement.insert(requirement.length, [list]);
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
      const invalid = listInRequirement(7001, server);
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
            .some((child) => child instanceof Y.XmlElement && child.nodeName === "bullet_list")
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
  const invalid = listInRequirement(7001, server);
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
  expect(shown(taken)).toContain("<bullet_list><list_item><paragraph>A listed line.");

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
  const invalid = listInRequirement(7001, server);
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
  const invalid = listInRequirement(7001, server);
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
  const invalid = listInRequirement(7001, server);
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
  const invalid = listInRequirement(7001, server);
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
  const invalid = listInRequirement(7001, server);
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
  const invalid = listInRequirement(7001, server);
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
  Y.applyUpdate(server, listInRequirement(7002, server));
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
