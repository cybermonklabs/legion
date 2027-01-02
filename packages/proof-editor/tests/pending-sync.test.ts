import { afterEach, expect, setSystemTime, spyOn, test } from "bun:test";
import { settled, until } from "@legion/test-fixtures/wait";
import { NodeSelection } from "@milkdown/kit/prose/state";
import { IDBObjectStore } from "fake-indexeddb";
import { createDecoder, readVarUint } from "lib0/decoding";
import { ySyncPluginKey } from "y-prosemirror";
import * as Y from "yjs";

import { keptEntries } from "../src/kept-text";
import { documentContainsSnapshot } from "../src/parking";
import {
  applyKeptRows,
  discardPendingEdits,
  listKeptForInbox,
  listKeptRows,
  readKeptRows,
} from "../src/pending-edits";
import { keepRecoveryInMemory } from "../src/pending-memory";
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
import { createProofDoc } from "../src/proof-doc";
import { readField } from "../src/sync-wire";
import { failEveryTransaction } from "./failing-store";
import { withFakeIndexedDB } from "./fake-indexeddb";
import { holdWrite } from "./held-write";
import { withMarksEditor } from "./marks-editor";
import { pasteHtml, withHTMLElementGlobal } from "./paste";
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

afterEach(() => {
  setSystemTime();
});

test("a later insert cannot stand in for a held deletion dependency", () => {
  const author = new Y.Doc();
  const writer = new Y.Doc();
  const editor = new Y.Doc();
  const lagging = new Y.Doc();
  author.clientID = 1;
  writer.clientID = 2;
  try {
    author.getText("decision").insert(0, "obsolete");
    const dependency = Y.encodeStateAsUpdate(author);
    Y.applyUpdate(writer, dependency);
    const before = Y.encodeStateVector(writer);
    writer.getMap("witness").set("rewrite", true);
    const inserted = Y.encodeStateAsUpdate(writer, before);
    writer.getText("decision").delete(0, 8);
    const deletion = Y.encodeStateAsUpdate(writer, Y.encodeStateVector(writer));
    const update = Y.mergeUpdates([inserted, deletion]);
    const witness = Uint8Array.of(1, 1, 1, 0, 8, 2, 2, 1, 1, 8).toBase64();
    Y.applyUpdate(lagging, update);
    expect(lagging.getMap("witness").get("rewrite")).toBe(true);
    expect(documentContainsSnapshot(lagging, witness)).toBe(false);
    Y.applyUpdate(lagging, dependency);
    expect(lagging.getText("decision").toString()).toBe("");
    expect(documentContainsSnapshot(lagging, witness)).toBe(true);

    Y.applyUpdate(editor, dependency);
    Y.applyUpdate(editor, inserted);
    expect(Y.decodeStateVector(Y.encodeStateVector(editor))).toEqual(
      new Map([
        [1, 8],
        [2, 1],
      ])
    );
    expect(editor.getText("decision").toString()).toBe("obsolete");
    expect(documentContainsSnapshot(editor, witness)).toBe(false);
    Y.applyUpdate(editor, deletion);
    expect(editor.getText("decision").toString()).toBe("");
    expect(documentContainsSnapshot(editor, witness)).toBe(true);
    editor.getText("decision").insert(0, "newer wording");
    expect(documentContainsSnapshot(editor, witness)).toBe(true);
  } finally {
    lagging.destroy();
    editor.destroy();
    writer.destroy();
    author.destroy();
  }
});

function quietConsoleError() {
  return spyOn(console, "error").mockImplementation(() => {});
}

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

async function admit(sync: PendingSync, readOnly: boolean): Promise<void> {
  sync.authenticated(readOnly);
  await sync.synced();
}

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

for (const source of ["browser", "tab"] as const) {
  for (const answer of ["update", "step2"] as const) {
    test(`only a user edit acknowledged after recovery reports that a later edit saved: ${source}, ${answer}`, async () => {
      const artifact = artifactId();
      const server = serverWith("shared", 100);
      const recovered = browserDoc(200, server);
      typeInto(recovered, " recovered");
      const recovery = Y.encodeStateAsUpdate(recovered);
      if (source === "browser") {
        await storedRecovery(artifact, 200, recovery);
      } else {
        keepRecoveryInMemory(artifact, recovery, undefined, {
          document: undefined,
          login: undefined,
        });
      }
      const doc = browserDoc(300, server);
      let saved = 0;
      const sync = startPendingSync({
        artifactId: artifact,
        doc,
        onChange() {},
        onUserEditSaved: () => {
          saved += 1;
        },
        remoteOrigin: SERVER,
        send() {},
        store: Promise.resolve(await storeFor(artifact, doc.clientID)),
      });
      cleanups.push(() => sync.destroy());
      const provided = sentByProvider(doc);
      sync.socketOpened();
      await admit(sync, false);
      expect(provided).toHaveLength(1);
      const update = provided[0];
      if (update === undefined) throw new Error("the recovered text was not sent");
      sync.frameWritten(
        answer === "update" ? updateFrame(update) : syncStep2Frame(Y.encodeStateAsUpdate(doc))
      );
      await sync.frameReceived(syncStatusFrame(true));
      expect(saved, "an acknowledged recovery is not a later user edit").toBe(0);

      const first = changeOf(doc, (doc) => typeInto(doc, " later"));
      sync.frameWritten(updateFrame(first));
      await sync.frameReceived(syncStatusFrame(false));
      expect(saved, "a refusal is not a saved edit").toBe(0);
      sync.socketOpened();
      sync.frameWritten(syncStep2Frame(Y.encodeStateAsUpdate(doc)));
      await sync.frameReceived(syncStatusFrame(true));
      expect(saved, "a reconnect's combined acknowledgement saves the user's edit").toBe(1);

      const second = changeOf(doc, (doc) => typeInto(doc, " again"));
      sync.frameWritten(updateFrame(second));
      await sync.frameReceived(syncStatusFrame(true));
      expect(saved, "a direct acknowledgement saves the user's edit").toBe(2);
    });
  }
}

test("acknowledging a derived update recorded ahead of a user edit does not report that edit saved", async () => {
  const artifact = artifactId();
  const doc = browserDoc(300, serverWithHeading(100));
  let saved = 0;
  const sync = startPendingSync({
    artifactId: artifact,
    doc,
    onChange() {},
    onUserEditSaved: () => {
      saved += 1;
    },
    remoteOrigin: SERVER,
    send() {},
    store: Promise.resolve(await storeFor(artifact, doc.clientID)),
  });
  cleanups.push(() => sync.destroy());
  sync.socketOpened();
  await admit(sync, false);
  const derived = changeOf(doc, stampHeadingId);
  const typed = changeOf(doc, typeParagraph);
  sync.frameWritten(updateFrame(derived));
  sync.frameWritten(updateFrame(typed));
  await sync.frameReceived(syncStatusFrame(true));
  expect(saved).toBe(0);
  await sync.frameReceived(syncStatusFrame(true));
  expect(saved).toBe(1);
});

test("a report names when its oldest held edit was recorded, and moves it on once that edit is acknowledged", async () => {
  const { states, sync, type } = await scripted();
  sync.socketOpened();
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

  doc.transact(() => {
    loadedHeading.setAttribute("id", "plan");
    item.setAttribute("label", "1.");
    item.setAttribute("listType", "ordered");
  });
  expect(await rowsOf(artifact)).toEqual([]);
  expect(states.every((state) => state.count === 0)).toBe(true);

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
    sync.socketOpened();
    sync.frameWritten(updateFrame(type("lost")));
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

  stampHeadingId(doc);

  expect(await rowsOf(artifact)).toEqual([]);
  expect(states.at(-1)).toEqual({
    count: 0,
    readOnly: true,
    kept: 0,
    stored: true,
  });
});

test("a read-only admission keeps a saved row its editor's own derived updates leave changing nothing", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  const [stamp] = await savedChanges(artifact, server, stampHeadingId);
  const [typed] = await savedChanges(artifact, server, typeParagraph);
  const { doc, states, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));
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

  const reopened = await scripted(artifact, Y.encodeStateAsUpdate(server));
  await admit(reopened.sync, false);
  expect(reopened.doc.getXmlFragment("prosemirror").toString()).toContain("Typed.");
  expect(reopened.states.at(-1)?.kept).toBe(0);
});

test("a read-only first sync keeps a saved row the server already holds", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const saved = await savedEdit(artifact, server, " saved");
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

test("a read-only first sync keeps a saved row that only splits the same text into other items", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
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
  await savedEdit(artifact, server, " saved");
  const { doc, states, sync, type } = await scripted(artifact, Y.encodeStateAsUpdate(server));
  await admit(sync, true);
  expect(paragraphText(doc).toString()).toBe("shared");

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

  await admit(sync, true);
  await admit(sync, false);

  expect(await rowsOf(artifact)).toEqual(mine);
});

test("a restore that parks keeps its row, marked to send no more, reports it kept, and leaves the live document alone", async () => {
  const artifact = artifactId();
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

  const again = await scripted(artifact, Y.encodeStateAsUpdate(rebuilt));
  await admit(again.sync, false);
  expect(paragraphText(again.doc).toString()).toBe("shared");
  expect(await rowsOf(artifact)).toEqual([saved?.key]);
});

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

test("a restore the server already holds fires no update, sends the row's own bytes, and drops the row at their answer", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const [saved] = await savedChanges(artifact, server, (browser) => typeInto(browser, " saved"));
  if (saved === undefined) {
    throw new Error("one change saves one row");
  }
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

  sync.authenticated(true);
  sync.frameWritten(updateFrame(saved));
  sync.frameWritten(syncStep2Frame(new Uint8Array([0, 0])));
  for (const answer of received) {
    await sync.frameReceived(answer);
  }

  expect(await rowsOf(artifact)).toEqual([row]);
});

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
  await settled("the restore's read of the rows reaching its hold", reading.promise);
  sync.authenticated(true);
  release.resolve();
  await synced;

  expect(paragraphText(doc).toString()).toBe("shared");
  expect(await rowsOf(artifact)).toEqual([saved?.key]);
});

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
  await settled("the restore's read of the rows reaching its hold", reading.promise);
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

test("a row of another history that the browser cannot park is kept in this tab, and no later admission sends it", async () => {
  const logged = quietConsoleError();
  try {
    const artifact = artifactId();
    const [stale] = await savedChanges(artifact, serverWith("shared", 100), (browser) =>
      typeInto(browser, " stale")
    );
    const doc = new Y.Doc();
    Y.applyUpdate(doc, Y.encodeStateAsUpdate(serverWith("shared", 200)), SERVER);
    const edits = await storeFor(artifact, doc.clientID);
    const sent: Uint8Array[] = [];
    const states: PendingState[] = [];
    const sync = startPendingSync({
      artifactId: artifact,
      doc,
      onChange: (state) => states.push(state),
      remoteOrigin: SERVER,
      send: (update) => sent.push(update),
      store: Promise.resolve({ ...edits, park: () => Promise.reject(new Error("park failed")) }),
    });
    cleanups.push(() => sync.destroy());

    await admit(sync, false);
    const kept = (await readKeptRows(artifact, undefined)).filter((row) => row.parked);
    expect(kept.map((row) => row.key)).toEqual([stale?.key]);
    expect(states.at(-1)?.kept).toBe(1);

    await admit(sync, true);
    await admit(sync, false);
    expect(sent).toEqual([]);
    expect(paragraphText(doc).toString()).toBe("shared");
    expect(states.at(-1)?.kept).toBe(1);
  } finally {
    logged.mockRestore();
  }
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

function serverWithLinkedImage(clientId: number): Y.Doc {
  const server = new Y.Doc();
  server.clientID = clientId;
  const image = new Y.XmlElement("image");
  image.setAttribute("src", "i.png");
  image.setAttribute("alt", "x");
  image.setAttribute("title", "t");
  image.setAttribute("link", "https://u.com");
  image.setAttribute("linkTitle", "lt");
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.insert(0, [new Y.XmlText("See "), image]);
  server.getXmlFragment("prosemirror").insert(0, [paragraph]);
  return server;
}

function firstParagraph(doc: Y.Doc): Y.XmlElement {
  const paragraph = doc.getXmlFragment("prosemirror").get(0);
  if (!(paragraph instanceof Y.XmlElement)) {
    throw new Error("the document's first block is a paragraph");
  }
  return paragraph;
}

function linkedImageOf(doc: Y.Doc): Y.XmlElement {
  const image = firstParagraph(doc).get(1);
  if (!(image instanceof Y.XmlElement) || image.nodeName !== "image") {
    throw new Error("the document's paragraph holds its image second");
  }
  return image;
}

test("a restored row that takes only an image's link away parks with the row built on it, and a row that keeps the link applies", async () => {
  const artifact = artifactId();
  const server = serverWithLinkedImage(100);
  const [old, built] = await savedChanges(
    artifact,
    server,
    (browser) =>
      browser.transact(() => {
        paragraphText(browser).insert(4, "old ");
        const image = linkedImageOf(browser);
        image.removeAttribute("link");
        image.removeAttribute("linkTitle");
      }),
    (browser) => paragraphText(browser).insert(8, "again ")
  );
  const [kept] = await savedChanges(artifact, server, (browser) =>
    paragraphText(browser).insert(4, "new ")
  );
  if (old === undefined || built === undefined || kept === undefined) {
    throw new Error("each change saves one row");
  }
  const { doc, sent, states, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));

  await admit(sync, false);

  const image = linkedImageOf(doc);
  expect(image.getAttribute("link")).toBe("https://u.com");
  expect(image.getAttribute("linkTitle")).toBe("lt");
  expect(paragraphText(doc).toString()).toBe("See new ");
  expect(doc.store.pendingStructs).toBeNull();
  expect(sent).toEqual([kept.update]);
  const parked = new Map(
    (await storedRowsOf(artifact)).map((row) => [`${row.clientId}/${row.seq}`, row.parked])
  );
  expect([old, built, kept].map(({ key }) => parked.get(`${key[1]}/${key[2]}`))).toEqual([
    true,
    true,
    undefined,
  ]);
  expect(states.at(-1)).toMatchObject({ count: 1, kept: 2, readOnly: false });
});

test("a restored row that writes a linked image again in a new paragraph, without its link, parks", async () => {
  const artifact = artifactId();
  const server = serverWithLinkedImage(100);
  const [split] = await savedChanges(artifact, server, (browser) =>
    browser.transact(() => {
      firstParagraph(browser).delete(1, 1);
      const image = new Y.XmlElement("image");
      for (const [name, value] of [
        ["src", "i.png"],
        ["alt", "x"],
        ["title", "t"],
      ] as const) {
        image.setAttribute(name, value);
      }
      const paragraph = new Y.XmlElement("paragraph");
      paragraph.insert(0, [image]);
      browser.getXmlFragment("prosemirror").insert(1, [paragraph]);
    })
  );
  if (split === undefined) {
    throw new Error("one change saves one row");
  }
  const { doc, sent, states, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));

  await admit(sync, false);

  expect(linkedImageOf(doc).getAttribute("link")).toBe("https://u.com");
  expect(sent).toEqual([]);
  expect((await storedRowsOf(artifact)).map((row) => row.parked)).toEqual([true]);
  expect(states.at(-1)).toMatchObject({ count: 0, kept: 1 });
});

test("a restored row that deletes a linked image whole applies", async () => {
  const artifact = artifactId();
  const server = serverWithLinkedImage(100);
  const [saved] = await savedChanges(artifact, server, (browser) =>
    firstParagraph(browser).delete(1, 1)
  );
  if (saved === undefined) {
    throw new Error("one change saves one row");
  }
  const { doc, sent, states, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));

  await admit(sync, false);

  expect(firstParagraph(doc).toArray()).toHaveLength(1);
  expect(sent).toEqual([saved.update]);
  expect(await rowsOf(artifact)).toEqual([saved.key]);
  expect(states.at(-1)).toMatchObject({ count: 1, kept: 0 });
});

for (const [name, src] of [
  ["another picture", "j.png"],
  ["an unlinked copy of the same picture", "i.png"],
] as const) {
  test(`a restored row that replaces a linked picture with ${name} applies`, async () => {
    const artifact = artifactId();
    const server = serverWithLinkedImage(100);
    const browser = browserDoc(7401, server);
    const element = linkedImageOf(browser);
    const updates: Uint8Array[] = [];
    browser.on("update", (update: Uint8Array, origin: unknown) => {
      if (origin !== SERVER) {
        updates.push(update);
      }
    });
    await withMarksEditor(browser, ({ view }) => {
      let picture = -1;
      view.state.doc.descendants((node, pos) => {
        if (node.type.name === "image") {
          picture = pos;
        }
      });
      view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, picture)));
      withHTMLElementGlobal(() => pasteHtml(view, `<img src="${src}" alt="y">`));
    });
    expect(firstParagraph(browser).get(1)).toBe(element);
    expect(element.getAttribute("src")).toBe(src);
    expect(element.getAttribute("link")).toBeUndefined();
    expect(updates.length).toBeGreaterThan(0);
    const store = await storeFor(artifact, browser.clientID);
    const keys: PendingKey[] = [];
    for (const update of updates) {
      const row = store.record(update);
      await row.written;
      keys.push(newFormKey(artifact, browser.clientID, row.seq));
    }
    const { doc, sent, states, sync } = await scripted(artifact, Y.encodeStateAsUpdate(server));

    await admit(sync, false);

    const image = linkedImageOf(doc);
    expect(image.getAttribute("src")).toBe(src);
    expect(image.getAttribute("link")).toBeUndefined();
    expect(sent).toEqual(updates);
    expect((await storedRowsOf(artifact)).map((row) => row.parked)).toEqual(
      keys.map(() => undefined)
    );
    expect(states.at(-1)).toMatchObject({ count: keys.length, kept: 0 });
  });
}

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

test("a replay held between its rows judges the next row against what the document took meanwhile", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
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
    await settled("the first row's write reaching its hold", holdReached);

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

test("a SyncStep2 acknowledgement leaves the row of an edit it did not answer, beside rows written above a taken number", async () => {
  const logged = quietConsoleError();
  const { artifact, doc, sync, type } = await scripted();
  try {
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

test("an edit recorded in the task that tears the sync down is stored", async () => {
  const { artifact, doc, states, sync, type } = await scripted();
  await eventually("the first report", () => expect(states).toHaveLength(1));

  type("typed as the page closes");
  sync.destroy();

  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 1)]);
});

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

test("saved settles once the write of each edit recorded before it or while it waits is answered", async () => {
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
  sync.frameWritten(updateFrame(first));
  await sync.frameReceived(syncStatusFrame(true));
  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 2)]);
  expect(settled, "saved waits for the edit recorded while it waited").toBe(false);
  writes[1]?.();
  await saving;
});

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

test("an acknowledgement clears the row the store moved, and keeps the row whose key it was moved off", async () => {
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
  expect(await rowsOf(artifact)).toEqual(
    [1, 2].map((seq) => newFormKey(artifact, doc.clientID, seq))
  );

  sync.frameWritten(updateFrame(typed));
  await sync.frameReceived(syncStatusFrame(true));

  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 1)]);
});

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

test("a report is given where one refused edit leaves the unsaved list as another joins it", async () => {
  const held = Promise.withResolvers<void>();
  const reached = Promise.withResolvers<void>();
  let holdNextCount = false;
  let refusals = 0;
  const quota = new Error("QuotaExceededError");
  const wrapStore = (edits: PendingEdits): PendingEdits => ({
    ...edits,
    record() {
      refusals += 1;
      return { seq: 0, written: Promise.reject(quota) };
    },
    async tally() {
      const taken = await edits.tally();
      if (!holdNextCount) {
        return taken;
      }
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
    await settled("the acknowledgement's count reaching its hold", reached.promise);
    const refusalsBefore = refusals;
    type(" second");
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
  await held.reached("the refused row");
  expect(
    states.map((state) => state.count),
    "while the write is in flight"
  ).toEqual([0]);
  held.refuse();

  await eventually("the report after the refusal", () =>
    expect(states.map((state) => state.count)).toEqual([0, 1])
  );
});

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
    await settled("the first row's count reaching its hold", reached.promise);
    refuseNextWrite = true;
    type(" second");
    await eventually("both rows stored", async () =>
      expect((await rowsOf(artifact)).length).toBe(2)
    );
    held.resolve();

    await eventually("the report that counts both rows", () =>
      expect(states.map((state) => state.count)).toEqual([0, 2])
    );
    expect(logged).toHaveBeenCalledWith("Could not store a pending document edit", quota);
  } finally {
    logged.mockRestore();
  }
});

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

async function recoveryRows(artifact: string) {
  const rows = await (await storeFor(artifact, -1)).restoreRows();
  return rows.filter((row) => row.kind === "recovery");
}

async function recoveryUpdate(artifact: string): Promise<Uint8Array> {
  const [recovery] = await recoveryRows(artifact);
  if (recovery === undefined) {
    throw new Error("the refusal wrote no recovery row");
  }
  return recovery.update;
}

function blockText(doc: Y.Doc, index: number): Y.XmlText {
  const block = doc.getXmlFragment("prosemirror").get(index);
  const text = block instanceof Y.XmlElement ? block.get(0) : undefined;
  if (!(text instanceof Y.XmlText)) {
    throw new Error(`the document's block ${index} is a paragraph of text`);
  }
  return text;
}

function shown(doc: Y.Doc): string {
  return doc.getXmlFragment("prosemirror").toString();
}

function sentByProvider(doc: Y.Doc): Uint8Array[] {
  const sent: Uint8Array[] = [];
  doc.on("update", (update: Uint8Array, origin: unknown) => {
    if (origin !== SERVER) {
      sent.push(update);
    }
  });
  return sent;
}

function refuse(sync: PendingSync, seed: [client: number, clock: number][]) {
  sync.refusalSeen(new Map(seed));
  return sync.refused();
}

function outcome(dropped: number, changed = dropped > 0, kept = dropped, keptInTab = 0) {
  return { changed, dropped, kept, keptInTab };
}

async function sendableKeys(artifact: string): Promise<PendingKey[]> {
  return (await (await storeFor(artifact, -1)).restoreRows()).map((row) => row.key);
}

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

async function retainingPage(
  artifact: string,
  server: Y.Doc,
  wrapStore: (store: PendingEdits) => PendingEdits = (store) => store
): Promise<{ doc: Y.Doc; sent: Uint8Array[]; sync: PendingSync }> {
  let sync: PendingSync | undefined;
  const doc = createProofDoc({ gcFilter: () => sync?.mayCollect() ?? true });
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

function itemAt(doc: Y.Doc, client: number, clock: number): Y.Item | Y.GC | undefined {
  return doc.store.clients
    .get(client)
    ?.find((struct) => struct.id.clock <= clock && clock < struct.id.clock + struct.length);
}

interface RefusalScene {
  artifact: string;
  server: Y.Doc;
  page: Scripted;
  refusedAt: number;
  keys: Record<"a" | "b" | "c" | "d" | "r", PendingKey>;
  updates: Record<"a" | "b" | "c" | "d" | "r", Uint8Array>;
  replaced: Parameters<PendingEdits["replace"]>[0][];
}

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
        const listed = (await listKeptForInbox(undefined)).documents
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
  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 2)]);
});

for (const { where, type, dropped } of [
  {
    where: "beside",
    type: (page: Y.Doc) => typeInto(page, " typed"),
    dropped: 0,
  },
  {
    where: "into",
    type: (page: Y.Doc) => blockText(page, 1).insert("refused".length, " typed"),
    dropped: 1,
  },
]) {
  test(`what a person typed ${where} another person's refused text is ${dropped === 0 ? "sent at the next admission" : "set apart with it"}`, async () => {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    const { doc, sync: started } = await retainingPage(artifact, server);
    await admit(started, false);
    Y.applyUpdate(
      doc,
      changeOf(browserDoc(6001, server), (other) => appendParagraph(other, "refused")),
      SERVER
    );
    const typed = changeOf(doc, type);
    await eventually("the row stored", async () => expect(await rowsOf(artifact)).toHaveLength(1));

    expect(await refuse(started, [[6001, 0]])).toEqual(outcome(dropped));

    const reloaded = await scripted(artifact, Y.encodeStateAsUpdate(server));
    await admit(reloaded.sync, false);
    expect(shown(reloaded.doc)).not.toContain("refused");
    expect(reloaded.sent).toEqual(dropped === 0 ? [typed] : []);
    expect(reloaded.states.at(-1)?.kept).toBe(dropped);
  });
}

test("a restored row whose deletion the page already holds through an unanswered edit is sent as its own bytes, kept until their answer, and outlives that edit's refusal", async () => {
  const artifact = artifactId();
  const server = serverWith("shared xyz", 100);
  const deletion = changeOf(browserDoc(7001, server), (other) =>
    paragraphText(other).delete("shared ".length, "xyz".length)
  );
  const deletionKey = await storedRow(artifact, 7001, deletion);
  const page = await retainingPage(artifact, server);
  const client = page.doc.clientID;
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
  expect(await page.sync.refused()).toEqual(outcome(1));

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

test("an edit that another tab sent too, and set apart at its refusal, counts as kept in the tab that made it", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const page = await scripted(artifact, Y.encodeStateAsUpdate(server));
  await admit(page.sync, false);
  const refusedAt = Y.getState(page.doc.store, page.doc.clientID);
  changeOf(page.doc, (doc) => appendParagraph(doc, "refused"));
  await eventually("the row of the edit", async () =>
    expect(await rowsOf(artifact)).toHaveLength(1)
  );
  const other = await scripted(artifact, Y.encodeStateAsUpdate(server));
  await admit(other.sync, false);
  expect(await refuse(other.sync, [[page.doc.clientID, refusedAt]])).toEqual(outcome(1));

  expect(await refuse(page.sync, [[page.doc.clientID, refusedAt]])).toEqual(outcome(1));
});

function replaceText(doc: Y.Doc, index: number, replacement = "replacement"): void {
  doc.transact(() => {
    const text = blockText(doc, index);
    text.delete(0, text.length);
    text.insert(0, replacement);
  });
}

async function openRetaining(artifact: string, server: Y.Doc) {
  const page = await retainingPage(artifact, server);
  await admit(page.sync, false);
  return page;
}

async function parkedKeys(artifact: string): Promise<PendingKey[]> {
  const { rows } = await listKeptRows(artifact, undefined);
  return sortedKeys(rows.filter((row) => row.parked).map((row) => row.key)) as PendingKey[];
}

async function sendsNoDeletion(artifact: string, server: Y.Doc): Promise<void> {
  const before = shown(server);
  const next = await retainingPage(artifact, server);
  const provided = sentByProvider(next.doc);
  await admit(next.sync, false);
  for (const update of [...provided, ...next.sent]) {
    Y.applyUpdate(server, update);
  }
  expect(shown(next.doc)).toBe(before);
  expect(shown(server)).toBe(before);
}

test("a refused replacement that two tabs restored leaves the document's text and is kept once, though one of them set it apart before the other's refusal", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const key = await storedRow(
    artifact,
    9001,
    changeOf(browserDoc(9001, server), (doc) => replaceText(doc, 0))
  );
  const first = await retainingPage(artifact, server);
  await admit(first.sync, false);
  const second = await retainingPage(artifact, server);
  await admit(second.sync, false);

  expect(await refuse(first.sync, [[9001, 0]])).toEqual(outcome(1));
  expect(await refuse(second.sync, [[9001, 0]])).toEqual(outcome(1));
  first.sync.destroy();
  second.sync.destroy();

  await sendsNoDeletion(artifact, server);
  const { rows } = await listKeptRows(artifact, undefined);
  expect(rows.filter((row) => row.parked).map((row) => row.key)).toEqual([key]);
});

async function firstOfTwoRefusedInTwoTabs(artifact: string, server: Y.Doc) {
  const first = await openRetaining(artifact, server);
  const second = await openRetaining(artifact, server);
  expect(await refuse(first.sync, [[9001, 0]])).toEqual(outcome(1));
  first.sync.destroy();
  const firstAgain = await openRetaining(artifact, server);
  expect(await refuse(second.sync, [[9001, 0]])).toEqual(outcome(1));
  second.sync.destroy();
  return firstAgain;
}

for (const reopened of ["before", "after"] as const) {
  test(`a second refused replacement, which the recovery rows of two tabs hold, leaves the document's text and is kept once: a tab opened ${reopened} the other tab set it apart`, async () => {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    appendParagraph(server, "second");
    const keys: PendingKey[] = [];
    for (const [index, client] of [9001, 9002].entries()) {
      const change = changeOf(browserDoc(client, server), (doc) => replaceText(doc, index));
      keys.push(await storedRow(artifact, client, change));
    }
    const firstAgain = await firstOfTwoRefusedInTwoTabs(artifact, server);
    const secondAgain = reopened === "before" ? await openRetaining(artifact, server) : undefined;

    expect(await refuse(firstAgain.sync, [[9002, 0]])).toEqual(outcome(1));
    firstAgain.sync.destroy();
    if (secondAgain !== undefined) {
      expect(await refuse(secondAgain.sync, [[9002, 0]])).toEqual(outcome(1));
      secondAgain.sync.destroy();
    }

    await sendsNoDeletion(artifact, server);
    expect(await parkedKeys(artifact)).toEqual(keys);
  });
}

async function sendsNothingLonger(artifact: string, server: Y.Doc): Promise<void> {
  const longest = shown(server).length;
  const next = await retainingPage(artifact, server);
  const provided = sentByProvider(next.doc);
  await admit(next.sync, false);
  for (const update of [...provided, ...next.sent]) {
    Y.applyUpdate(server, update);
    expect(shown(server).length).toBeLessThanOrEqual(longest);
  }
}

test("a replacement that recovery rows hold beside two refused edits is sent with what it deletes", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  appendParagraph(server, "second");
  appendParagraph(server, "a long text");
  const keys: PendingKey[] = [];
  for (const [index, client, text] of [
    [0, 9001, "refused one"],
    [1, 9002, "refused two"],
    [2, 9003, "as long now"],
  ] as const) {
    const change = changeOf(browserDoc(client, server), (doc) => replaceText(doc, index, text));
    keys.push(await storedRow(artifact, client, change));
  }
  const firstAgain = await firstOfTwoRefusedInTwoTabs(artifact, server);
  firstAgain.sync.destroy();
  const third = await openRetaining(artifact, server);
  expect(await refuse(third.sync, [[9002, 0]])).toEqual(outcome(1));
  third.sync.destroy();

  await sendsNothingLonger(artifact, server);
  expect(shown(server)).toContain(">as long now<");
  expect(shown(server)).not.toContain("refused");
  expect(await parkedKeys(artifact)).toEqual(keys.slice(0, 2));
});

test("a replacement with a row of its own is sent with what it deletes, though a recovery row that is set apart holds it too", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const author = browserDoc(9003, server);
  await storedRow(
    artifact,
    9003,
    changeOf(author, (doc) => replaceText(doc, 0, "spared"))
  );
  const refused = browserDoc(9004, author);
  appendParagraph(refused, "refused");
  const recoveryKey = await storedRecovery(artifact, 9004, Y.encodeStateAsUpdate(refused));
  const page = await openRetaining(artifact, server);
  expect(await refuse(page.sync, [[9004, 0]])).toEqual(outcome(1));
  page.sync.destroy();

  await sendsNothingLonger(artifact, server);
  expect(shown(server)).toContain(">spared<");
  expect(shown(server)).not.toContain("refused");
  expect(await parkedKeys(artifact)).toEqual([recoveryKey]);
});

async function typedThenReplaced(artifact: string, server: Y.Doc) {
  const author = browserDoc(9003, server);
  const typed = changeOf(author, (doc) => typeInto(doc, " typed"));
  const replacedAt = Y.getState(author.store, 9003);
  await storedRow(artifact, 9003, typed);
  const replacement = changeOf(author, (doc) => replaceText(doc, 0));
  const key = await storedRow(artifact, 9003, replacement);
  return { author, key, replacedAt };
}

async function savesWhatWasTyped(artifact: string, server: Y.Doc): Promise<void> {
  const next = await retainingPage(artifact, server);
  const provided = sentByProvider(next.doc);
  await admit(next.sync, false);
  for (const update of [...provided, ...next.sent]) {
    Y.applyUpdate(server, update);
  }
  expect(paragraphText(server).toString()).toBe("shared typed");
}

test("text typed before a refused replacement took it out is sent, though the recovery row of an earlier refusal held the replacement", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const { key, replacedAt } = await typedThenReplaced(artifact, server);
  const refusedKey = await storedRow(
    artifact,
    9001,
    changeOf(browserDoc(9001, server), (doc) => appendParagraph(doc, "refused"))
  );
  const first = await openRetaining(artifact, server);
  expect(await refuse(first.sync, [[9001, 0]])).toEqual(outcome(1));
  first.sync.destroy();
  const second = await openRetaining(artifact, server);
  expect(await refuse(second.sync, [[9003, replacedAt]])).toEqual(outcome(1));
  second.sync.destroy();

  await savesWhatWasTyped(artifact, server);
  expect(await parkedKeys(artifact)).toEqual([refusedKey, key]);
});

test("a recovery row that no longer holds the text a set apart edit took out is set apart, and that text is sent", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const { author, key } = await typedThenReplaced(artifact, server);
  const recoveryKey = await storedRecovery(artifact, 9004, Y.encodeStateAsUpdate(author));
  await (await storeFor(artifact, 9003)).park([key]);

  await savesWhatWasTyped(artifact, server);
  expect(await parkedKeys(artifact)).toEqual([key, recoveryKey]);
});

test("a refused edit that is applied again before another tab handles its refusal is still sent, and counts as one edit kept", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const refused = changeOf(browserDoc(9001, server), (doc) => appendParagraph(doc, "refused"));
  const key = await storedRow(artifact, 9001, refused);
  const first = await openRetaining(artifact, server);
  const second = await openRetaining(artifact, server);
  expect(await refuse(first.sync, [[9001, 0]])).toEqual(outcome(1));
  first.sync.destroy();
  await applyKeptRows([key], { deleteCount: undefined, login: undefined });

  expect(await refuse(second.sync, [[9001, 0]])).toEqual(outcome(1));
  second.sync.destroy();

  expect(await parkedKeys(artifact)).toEqual([]);
  expect((await openRetaining(artifact, server)).sent).toContainEqual(refused);
});

test("a refused edit that another tab set apart is not reported lost where the browser cannot read which edits are set apart", async () => {
  const logged = quietConsoleError();
  try {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    await storedRow(
      artifact,
      9001,
      changeOf(browserDoc(9001, server), (doc) => appendParagraph(doc, "refused"))
    );
    const first = await openRetaining(artifact, server);
    const second = await retainingPage(artifact, server, (store) => ({
      ...store,
      setApart: () => Promise.reject(new Error("the store could not be read")),
    }));
    await admit(second.sync, false);
    expect(await refuse(first.sync, [[9001, 0]])).toEqual(outcome(1));

    expect(await refuse(second.sync, [[9001, 0]])).toEqual(outcome(1, true, 1, 1));
  } finally {
    logged.mockRestore();
  }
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

test("a recovery row of a history a rebuild replaced is neither applied nor sent, and parks", async () => {
  const artifact = artifactId();
  const recovered = browserDoc(8201, serverWith("shared", 100));
  typeInto(recovered, " recovered");
  const recoveryKey = await storedRecovery(artifact, 8201, Y.encodeStateAsUpdate(recovered));
  const rebuilt = serverWith("shared", 200);
  const page = await scripted(artifact, Y.encodeStateAsUpdate(rebuilt));
  const provided = sentByProvider(page.doc);

  await admit(page.sync, false);

  expect(shown(page.doc)).toBe(shown(rebuilt));
  expect([...provided, ...page.sent]).toEqual([]);
  expect(await rowsOf(artifact)).toEqual([recoveryKey]);
  expect(await sendableKeys(artifact)).toEqual([]);
  await eventually("the report of the kept row", () => expect(page.states.at(-1)?.kept).toBe(1));
});

test("a restored row the server refuses as it closes the socket as rebuilt parks", async () => {
  const artifact = artifactId();
  const typed = changeOf(browserDoc(8211, new Y.Doc()), (doc) => typeInto(doc, "typed first"));
  const key = await storedRow(artifact, 8211, typed);
  const page = await scripted(artifact, Y.encodeStateAsUpdate(serverWith("shared", 200)));
  await admit(page.sync, false);
  expect(page.sent).toEqual([typed]);
  page.sync.socketOpened();
  page.sync.frameWritten(updateFrame(typed));
  await page.sync.frameReceived(syncStatusFrame(false));

  await page.sync.rebuilt();

  expect(await rowsOf(artifact)).toEqual([key]);
  expect(await sendableKeys(artifact)).toEqual([]);
  await eventually("the report of the kept row", () => expect(page.states.at(-1)?.kept).toBe(1));
});

test("a restored row the server refuses as rebuilt stays kept in this tab and is not sent again where the browser cannot store that it parks", async () => {
  const logged = quietConsoleError();
  const artifact = artifactId();
  const typed = changeOf(browserDoc(8211, new Y.Doc()), (doc) => typeInto(doc, "typed first"));
  const key = await storedRow(artifact, 8211, typed);
  const rebuilt = Y.encodeStateAsUpdate(serverWith("shared", 200));
  const page = await scripted(artifact, rebuilt);
  await admit(page.sync, false);
  expect(page.sent).toEqual([typed]);
  page.sync.socketOpened();
  page.sync.frameWritten(updateFrame(typed));
  await page.sync.frameReceived(syncStatusFrame(false));
  const failing = failEveryTransaction();
  try {
    await page.sync.rebuilt();
    const { rows, storageFailed } = await listKeptRows(artifact, undefined);
    expect(storageFailed).toBe(true);
    expect(rows.map((row) => [row.key, row.parked])).toEqual([[key, true]]);
  } finally {
    failing.mockRestore();
    logged.mockRestore();
  }

  const next = await scripted(artifact, rebuilt);
  await admit(next.sync, false);
  expect(next.sent).toEqual([]);
  expect(await rowsOf(artifact)).toEqual([key]);
});

const recoveryEndings: [string, (sync: PendingSync, refusedAt: number) => Promise<unknown>][] = [
  ["the server has rebuilt the document", (sync) => sync.rebuilt()],
  ["the server names a part that it refuses", (sync, at) => refuse(sync, [[8221, at]])],
];
for (const [answer, end] of recoveryEndings) {
  test(`the list shows all the text of a refused recovery row while the browser's storage fails, where ${answer}`, async () => {
    const logged = quietConsoleError();
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    const recovered = browserDoc(8221, server);
    typeInto(recovered, " recovered");
    const refusedAt = Y.getState(recovered.store, 8221);
    appendParagraph(recovered, "refused");
    const key = await storedRecovery(artifact, 8221, Y.encodeStateAsUpdate(recovered));
    const page = await scripted(artifact, Y.encodeStateAsUpdate(server));
    const provided = sentByProvider(page.doc);
    await admit(page.sync, false);
    page.sync.socketOpened();
    page.sync.frameWritten(updateFrame(provided[0] ?? Uint8Array.of()));
    await page.sync.frameReceived(syncStatusFrame(false));
    const failing = failEveryTransaction();
    try {
      await end(page.sync, refusedAt);

      const { rows, storageFailed } = await listKeptRows(artifact, undefined);
      expect(storageFailed).toBe(true);
      expect(keptEntries(rows).map((entry) => [entry.keys, entry.summary.insertedText])).toEqual([
        [[key], "shared recovered\nrefused"],
      ]);
    } finally {
      failing.mockRestore();
      logged.mockRestore();
    }
  });
}

test("the document keeps what the page's own unanswered edit deleted, and lets it go once the server answers 1", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const { doc, sync: started } = await retainingPage(artifact, server);
  await admit(started, false);
  const kept = (item: Y.Item | Y.GC | undefined) =>
    item instanceof Y.Item && item.deleted && item.content instanceof Y.ContentString;
  const deletion = changeOf(doc, (page) => paragraphText(page).delete(2, 2));
  expect(kept(itemAt(doc, 100, 4))).toBe(true);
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
    const first = await scripted(artifact, Y.encodeStateAsUpdate(server), abortingReplace);
    await admit(first.sync, false);
    first.sync.socketOpened();
    first.sync.frameWritten(updateFrame(refused));
    first.sync.refusalSeen(new Map([[9101, 0]]));
    await first.sync.frameReceived(syncStatusFrame(false));
    expect(await first.sync.refused()).toEqual(outcome(1, true, 1, 1));
    expect(await rowsOf(artifact)).toEqual([refusedKey]);
    first.sync.destroy();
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
  const dependent = type(" dependent");
  sync.socketOpened();
  sync.frameWritten(updateFrame(dependent));
  sync.frameWritten(syncStep2Frame(Y.encodeStateAsUpdate(doc)));
  await sync.frameReceived(syncStatusFrame(true));
  expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 1)]);
  await sync.frameReceived(syncStatusFrame(true));
  expect(await rowsOf(artifact)).toEqual([]);
});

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

const keptWriter: RowWriter = {
  document: { issue: "INFRA-2", name: "Notes", slug: "notes-md" },
  login: "ada",
};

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
    expect(parked.map((row) => [row.key, row.login, row.document, row.tabOnly])).toEqual([
      [keptKey, keptWriter.login, keptWriter.document, true],
    ]);
    expect(parked.every((row) => carries(row.update, client, refusedAt))).toBe(true);
    const listed = (await listKeptForInbox(keptWriter.login)).documents.find(
      (entry) => entry.artifactId === artifact
    );
    expect(listed?.rows.filter((row) => row.parked).map((row) => row.key)).toEqual([keptKey]);
    expect(page.states.at(-1)?.kept).toBe(1);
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
      expect(await storedRowsOf(artifact)).toEqual(before);
    } finally {
      logged.mockRestore();
    }
  });
}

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

async function closablePage(artifact: string, clientId: number, server: Y.Doc) {
  const { opened: page, close } = await withClosableConnections(() =>
    writerPage(artifact, clientId, server)
  );
  await admit(page.sync, false);
  return { close, page };
}

async function refuseStep2(page: { doc: Y.Doc; sync: PendingSync }, server: Y.Doc) {
  page.sync.socketOpened();
  page.sync.frameWritten(
    syncStep2Frame(Y.encodeStateAsUpdate(page.doc, Y.encodeStateVector(server)))
  );
  await page.sync.frameReceived(syncStatusFrame(false));
}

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
    expect(read.map((row) => [row.key, row.parked, row.tabOnly])).toEqual([[key, true, true]]);
    expect(read.every((row) => carries(row.update, client, refusedAt))).toBe(true);
    const listed = (await listKeptForInbox(keptWriter.login)).documents.find(
      (entry) => entry.artifactId === artifact
    );
    expect(listed?.rows.map((row) => [row.key, row.parked])).toEqual([[key, true]]);

    await discardPendingEdits([key]);

    expect(await readKeptRows(artifact, keptWriter.login)).toEqual([]);
  } finally {
    logged.mockRestore();
  }
});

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
      const read = await readKeptRows(artifact, keptWriter.login);
      expect(read.map((row) => [row.key, row.parked, row.tabOnly])).toEqual([
        [b1, true, false],
        [newFormKey(artifact, client, 2), true, true],
      ]);
      await eventually("the next page's count of B1 and B2 as kept", () =>
        expect(next.states.at(-1)).toMatchObject({ count: 0, kept: 2 })
      );
    } finally {
      logged.mockRestore();
    }
  });
}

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

test("what only the second of two overlapping recovery rows holds is sent by the next admission in this tab after a refusal of what both hold, on a store whose rows were deleted", async () => {
  const logged = quietConsoleError();
  try {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    const first = browserDoc(9681, server);
    appendParagraph(first, "refused");
    const firstKey = await storedRecovery(artifact, 9681, Y.encodeStateAsUpdate(first));
    const second = browserDoc(9682, server);
    appendParagraph(second, "own");
    Y.applyUpdate(second, Y.encodeStateAsUpdate(first));
    const secondKey = await storedRecovery(artifact, 9682, Y.encodeStateAsUpdate(second));
    const { close, page } = await closablePage(artifact, 9683, server);
    expect(shown(page.doc)).toContain(">own<");
    expect(shown(page.doc)).toContain(">refused<");
    close();
    await deleteStoredRowsOf(artifact);
    await refuseStep2(page, server);

    expect(await refuse(page.sync, [[9681, 0]])).toEqual(outcome(2, true, 2, 2));

    const { rows } = await listKeptRows(artifact, keptWriter.login);
    expect(
      keptEntries(rows).map((entry) => [entry.keys, entry.summary.insertedText.split("\n").sort()])
    ).toEqual([
      [[firstKey], ["refused", "shared"]],
      [[secondKey], ["own", "refused", "shared"]],
    ]);

    const next = await writerPage(artifact, 9684, server);
    const provided = sentByProvider(next.doc);
    await admit(next.sync, false);

    const sent = [...provided, ...next.sent];
    expect(sent.some((update) => carries(update, 9682))).toBe(true);
    expect(sent.some((update) => carries(update, 9681))).toBe(false);
    expect(shown(next.doc)).toContain(">own<");
    expect(shown(next.doc)).not.toContain(">refused<");
  } finally {
    logged.mockRestore();
  }
});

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

test("a recovery a refusal kept in this tab, of a history a rebuild replaced, is neither applied nor sent, and stays kept in this tab", async () => {
  const logged = quietConsoleError();
  try {
    const artifact = artifactId();
    const client = 9661;
    await refusedBesideAFailedWrite(artifact, serverWith("shared", 100), client);
    const rebuilt = serverWith("shared", 200);
    const next = await writerPage(artifact, 9662, rebuilt);
    const provided = sentByProvider(next.doc);
    await admit(next.sync, false);

    expect(shown(next.doc)).toBe(shown(rebuilt));
    expect([...provided, ...next.sent]).toEqual([]);
    const [copy, ...others] = (await readKeptRows(artifact, keptWriter.login)).filter(
      (row) => row.key[1] !== client
    );
    expect(others).toEqual([]);
    expect([copy?.parked, copy?.login, copy?.document]).toEqual([
      true,
      keptWriter.login,
      keptWriter.document,
    ]);
    expect(copy !== undefined && carries(copy.update, 100) && carries(copy.update, client)).toBe(
      true
    );
    await eventually("the next page's report of the refused edit and the copy", () =>
      expect(next.states.at(-1)?.kept).toBe(2)
    );
  } finally {
    logged.mockRestore();
  }
});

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

test("what a recovery row holds beside refused content is sent by the next admission in this tab when the refusal's store transaction fails", async () => {
  const logged = quietConsoleError();
  try {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    const refused = browserDoc(9691, server);
    appendParagraph(refused, "refused");
    const earlier = browserDoc(9692, server);
    appendParagraph(earlier, "own");
    Y.applyUpdate(earlier, Y.encodeStateAsUpdate(refused));
    await storedRecovery(artifact, 9692, Y.encodeStateAsUpdate(earlier));
    const page = await writerPage(artifact, 9693, server, abortingReplace);
    await admit(page.sync, false);
    expect(shown(page.doc)).toContain(">own<");
    expect(shown(page.doc)).toContain(">refused<");
    await refuseStep2(page, server);

    expect(await refuse(page.sync, [[9691, 0]])).toEqual(outcome(1, true, 1, 1));

    const next = await writerPage(artifact, 9694, server);
    const provided = sentByProvider(next.doc);
    await admit(next.sync, false);

    const sent = [...provided, ...next.sent];
    expect(sent.some((update) => carries(update, 9692))).toBe(true);
    expect(sent.some((update) => carries(update, 9691))).toBe(false);
    expect(shown(next.doc)).toContain(">own<");
    expect(shown(next.doc)).not.toContain(">refused<");
  } finally {
    logged.mockRestore();
  }
});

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

function requirementOf(server: Y.Doc): Y.ID {
  const id = server.getXmlFragment("prosemirror").get(0)._item?.id;
  if (id === undefined) {
    throw new Error("the document's first block is an element");
  }
  return id;
}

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

function deletes(update: Uint8Array, id: Y.ID): boolean {
  return (
    Y.decodeUpdate(update)
      .ds.clients.get(id.client)
      ?.some((range) => range.clock <= id.clock && id.clock < range.clock + range.len) ?? false
  );
}

function holdsContent(doc: Y.Doc, id: Y.ID): boolean {
  const item = itemAt(doc, id.client, id.clock);
  return item instanceof Y.Item && item.content instanceof Y.ContentType;
}

function step2Payload(written: Uint8Array | undefined): Uint8Array {
  if (written === undefined) {
    throw new Error("the SyncStep2 goes out");
  }
  const decoder = createDecoder(written);
  readField(decoder);
  readVarUint(decoder);
  readVarUint(decoder);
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
      const save = (clientId: number, update: Uint8Array) =>
        kind === "recovery"
          ? storedRecovery(
              artifact,
              clientId,
              Y.mergeUpdates([Y.encodeStateAsUpdate(server), update])
            )
          : storedRow(artifact, clientId, update);
      if (earlier) await save(7000, valid);
      const invalidKey = await save(7001, invalid);
      const { doc, sent, sync } = await retainingPage(artifact, server);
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
      const restoredBytes =
        kind === "ordinary" ? sent : provided.filter((update) => update !== repair);
      expect(restoredBytes).toHaveLength(earlier ? 2 : 1);
      if (earlier) {
        sync.frameWritten(updateFrame(restoredBytes[0] ?? Uint8Array.of(0, 0)));
        await sync.frameReceived(syncStatusFrame(true));
        expect(sent).toEqual(sentBeforeAnswers);
        expect(sync.filterOutgoing(updateFrame(repair))).toBeUndefined();
        expect(holdsContent(doc, requirement)).toBe(true);
        expect(await rowsOf(artifact)).toEqual([invalidKey]);
      }
      sync.frameWritten(updateFrame(restoredBytes.at(-1) ?? Uint8Array.of(0, 0)));
      await sync.frameReceived(syncStatusFrame(false));
      expect(await refuse(sync, [[7001, 0]])).toEqual(outcome(1));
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
  expect(holdsContent(doc, requirement)).toBe(true);

  expect(sync.filterOutgoing(updateFrame(repair))).toBeUndefined();
  const row = updateFrame(invalid);
  expect(sync.filterOutgoing(row)).toBe(row);

  const step2 = Y.encodeStateAsUpdate(doc, Y.encodeStateVector(server));
  expect(deletes(step2, requirement)).toBe(true);
  const payload = step2Payload(sync.filterOutgoing(syncStep2Frame(step2)));
  expect(carries(payload, 7001)).toBe(true);
  expect(deletes(payload, requirement)).toBe(false);
  const taken = browserDoc(6001, server);
  Y.applyUpdate(taken, payload);
  expect(shown(taken)).toContain("Edit the requirement body.");
  expect(shown(taken)).toContain("<bullet_list><list_item><paragraph>A listed line.");

  expect(await refuse(sync, [[7001, 0]])).toEqual(outcome(1));
  const recovery = await recoveryUpdate(artifact);
  const recovered = browserDoc(6002, server);
  Y.applyUpdate(recovered, recovery);
  expect(shown(recovered)).toBe(shown(server));
});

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
  expect(sent).toEqual([invalid]);
  await sync.frameReceived(syncStatusFrame(true));

  expect(holdsContent(doc, requirement)).toBe(false);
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

  sync.socketOpened();
  sync.frameWritten(updateFrame(other));
  sync.frameWritten(updateFrame(invalid));
  const answered = sync.frameReceived(syncStatusFrame(true));
  expect(await refuse(sync, [[7001, 0]])).toEqual(outcome(1));
  clearing.resolve();
  await answered;

  expect(sent).toEqual([invalid, other]);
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
  const typed = changeOf(doc, (page) => appendParagraph(page, "Typed after the repair."));

  sync.socketOpened();
  sync.frameWritten(updateFrame(invalid));
  sync.frameWritten(updateFrame(typed));
  expect(sent).toEqual([invalid]);
  await sync.frameReceived(syncStatusFrame(true));

  expect(holdsContent(doc, requirement)).toBe(false);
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

  expect(sent).toEqual([invalid]);
  expect(holdsContent(doc, requirement)).toBe(true);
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
  expect(holdsContent(doc, requirement)).toBe(false);
});
