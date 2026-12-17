/**
 * The pending-edit store's sync (`../src/pending-sync.ts`), driven frame by frame over a real
 * IndexedDB store of fake-indexeddb: what it records, what an acknowledgement clears, and what a
 * read-only or writable admission restores or drops. Dispatch's
 * `web/src/features/doc/pending-sync.test.ts` holds the rows that need the web app: the transport
 * as the page loads it, the page's editor, and the page's wait for its edits to reach the server.
 */

import { afterEach, expect, setSystemTime, spyOn, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import * as Y from "yjs";

import { newFormKey, type PendingEdits, type PendingKey } from "../src/pending-edits";
import { type PendingSync, startPendingSync } from "../src/pending-sync";
import { withFakeIndexedDB } from "./fake-indexeddb";
import { holdWrite } from "./held-write";
import {
  artifactId,
  closeStores,
  destroySyncs,
  frame,
  NAME,
  paragraphText,
  rowsOf,
  SERVER,
  savedChanges,
  savedEdit,
  savedOldFormChanges,
  scripted,
  serverWith,
  serverWithHeading,
  stampHeadingId,
  storeFor,
  syncStatusFrame,
  syncStep2Frame,
  typeInto,
  typeParagraph,
  updateFrame,
} from "./pending-fixture";
import { storedRowsOf, v36Reach } from "./pending-raw";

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

test("a restore of a row of v36.7.0's form that applies sends it under the new client and drops the old row", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  await savedOldFormChanges(artifact, server, (browser) => typeInto(browser, " old"));
  const { doc, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));

  await admit(sync, false);

  expect(paragraphText(doc).toString()).toBe("shared old");
  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 1)]);
});

// A row the document already holds adds nothing, so its replay records no new row, and the
// page's own copy of the document is no receipt: the page sends the row's bytes as an Update
// frame and deletes the row only on that frame's SyncStatus of 1, which the server gives only once
// it stores what the frame carries.
test("a restored row the document already holds is sent as an Update and kept until that frame's 1", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const saved = await savedEdit(artifact, server, " saved");
  // The server applied the edit; the tab reloaded before its acknowledgement cleared the row.
  Y.applyUpdate(server, saved);
  const { doc, sent, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));
  const [row] = await rowsOf(artifact);
  const updates: Uint8Array[] = [];
  doc.on("update", (update: Uint8Array) => updates.push(update));
  sync.socketOpened();

  await admit(sync, false);

  expect(updates).toEqual([]);
  expect(paragraphText(doc).toString()).toBe("shared saved");
  expect(sent).toEqual([saved]);
  expect(await rowsOf(artifact)).toEqual([row]);

  sync.frameWritten(updateFrame(saved));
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

  sync.frameWritten(updateFrame(saved));
  sync.frameWritten(syncStep2Frame(new Uint8Array([0, 0])));
  for (const answer of received) {
    await sync.frameReceived(answer);
  }

  expect(await rowsOf(artifact)).toEqual([row]);
});

// A writable restore records each row it applies under this tab's client, and drops the old row
// once the new copy is stored. Where the store refuses the new copy - the browser's quota, say -
// the old row is the edit's only copy outside this page, so it stays.
test("a restore whose new copy the store refuses keeps the old row", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const [saved] = await savedChanges(artifact, server, (browser) => typeInto(browser, " saved"));
  const logged = quietConsoleError();
  try {
    const { doc, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server), (store) => ({
      ...store,
      record(update) {
        const row = store.record(update);
        // The write the store was asked for is refused, and nothing is stored under the row.
        void row.written.then(() => store.clear(row.seq));
        return {
          seq: row.seq,
          written: row.written.then(() => {
            throw new DOMException("The quota has been exceeded.", "QuotaExceededError");
          }),
        };
      },
    }));

    await admit(sync, false);

    expect(paragraphText(doc).toString()).toBe("shared saved");
    expect(await rowsOf(artifact)).toEqual([saved?.key]);
  } finally {
    logged.mockRestore();
  }
});

// The admission is read when its socket syncs, and the rows are read from the store after it. A
// socket admitted read-only while that read is in flight takes no row: the page restores none and
// drops none, since this listener records nothing while the admission is read-only.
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

test("a restore that merges is recorded under the new client and the old rows are dropped", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  await savedEdit(artifact, server, " saved");
  const { doc, states, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));

  await admit(sync, false);

  expect(paragraphText(doc).toString()).toBe("shared saved");
  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 1)]);
  expect(states.at(-1)).toEqual({
    count: 1,
    kept: 0,
    oldestAt: expect.any(Number),
    readOnly: false,
    stored: true,
  });
});

test("a stale saved row does not discard another row that still applies, and is kept", async () => {
  const artifact = artifactId();
  const [stale] = await savedChanges(artifact, serverWith("shared", 100), (browser) =>
    typeInto(browser, " stale")
  );
  const server = serverWith("shared", 200);
  await savedEdit(artifact, server, " valid");
  const { doc, states, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));

  await admit(sync, false);

  expect(paragraphText(doc).toString()).toBe("shared valid");
  expect(byClient(await rowsOf(artifact))).toEqual(
    byClient([stale?.key, newFormKey(artifact, doc.clientID, 1)])
  );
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
  await savedEdit(artifact, server, " valid");
  const { doc, states, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));

  await admit(sync, false);

  expect(paragraphText(doc).toString()).toBe("shared valid");
  expect(doc.store.pendingStructs).toBeNull();
  expect(byClient(await rowsOf(artifact))).toEqual(
    byClient([one?.key, two?.key, newFormKey(artifact, doc.clientID, 1)])
  );
  expect(states.at(-1)?.kept).toBe(2);
});

test("a first sync deletes every row it applied in one IndexedDB write, and none that parks", async () => {
  const artifact = artifactId();
  const [stale] = await savedChanges(artifact, serverWith("shared", 100), (browser) =>
    typeInto(browser, " stale")
  );
  const server = serverWith("shared", 200);
  await savedEdit(artifact, server, " one");
  await savedEdit(artifact, server, " two");
  const doc = new Y.Doc();
  Y.applyUpdate(doc, Y.encodeStateAsUpdate(server), SERVER);
  const edits = await storeFor(artifact, doc.clientID);
  const drops: (readonly PendingKey[])[] = [];
  const store: PendingEdits = {
    ...edits,
    drop(keys) {
      drops.push(keys);
      return edits.drop(keys);
    },
  };
  const sync = startPendingSync({
    doc,
    onChange() {},
    remoteOrigin: SERVER,
    send() {},
    store: Promise.resolve(store),
  });
  cleanups.push(() => sync.destroy());

  await admit(sync, false);

  expect(drops).toHaveLength(1);
  expect(drops[0]).toHaveLength(2);
  expect(drops[0]).not.toContainEqual(stale?.key);
  expect(byClient(await rowsOf(artifact))).toEqual(
    byClient([
      stale?.key,
      newFormKey(artifact, doc.clientID, 1),
      newFormKey(artifact, doc.clientID, 2),
    ])
  );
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
// admitted read-only during it, apply no further row, and every edit stays saved: the row applied
// before the pause is saved again under this tab's client, and the row after it stays as it was.
// The read-only page, still running, drops the applied row its new copy replaces, as any replay
// does; the torn-down page drops nothing.
test.each([
  ["torn down", (sync: PendingSync) => sync.destroy(), true],
  ["admitted read-only", (sync: PendingSync) => sync.authenticated(true), false],
] as const)(
  "a replay held between its rows and %s meanwhile applies no further row and keeps every edit saved",
  async (_how, meanwhile, keepsAppliedRow) => {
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
    expect(byClient(await rowsOf(artifact))).toEqual(
      byClient([
        ...(keepsAppliedRow ? [one?.key] : []),
        two?.key,
        newFormKey(artifact, doc.clientID, 1),
      ])
    );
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
      return { seq: row.seq, written: row.written.then(() => write.promise) };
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

// A browser that keeps no store - a private window, a storage policy - holds each edit in this page
// alone until the server acknowledges it, so `saved` names each edit no acknowledgement has
// cleared, whichever frame carried it.
test("with no store, saved names each edit the server has not acknowledged as unsaved", async () => {
  const doc = new Y.Doc();
  const sync = startPendingSync({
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
