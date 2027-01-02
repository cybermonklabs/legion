import { expect, jest, test } from "bun:test";
import * as Y from "yjs";

import { DOCUMENT_SETTLE_MS, keptEntries, watchDocument } from "../src/kept-text";
import { type KeptRow, newFormKey } from "../src/pending-rows";
import { browserDoc, paragraphText, serverWith, typeInto } from "./pending-fixture";

const ARTIFACT = "kept-text-document";

function rowsOf(
  server: Y.Doc,
  clientId: number,
  changes: readonly ((browser: Y.Doc) => void)[],
  { firstSeq = 1, firstAt = 1_000 } = {}
): KeptRow[] {
  const browser = new Y.Doc();
  browser.clientID = clientId;
  Y.applyUpdate(browser, Y.encodeStateAsUpdate(server));
  return changes.map((change, index) => {
    let update: Uint8Array | undefined;
    const capture = (emitted: Uint8Array) => {
      update = emitted;
    };
    browser.on("update", capture);
    change(browser);
    browser.off("update", capture);
    if (update === undefined) {
      throw new Error("a change emits an update");
    }
    const seq = firstSeq + index;
    return {
      at: firstAt + index * 1_000,
      clientId,
      deletes: undefined,
      document: undefined,
      key: newFormKey(ARTIFACT, clientId, seq),
      kind: undefined,
      login: undefined,
      parked: false,
      seq,
      tabOnly: false,
      update,
    };
  });
}

function wholeCopyOf(server: Y.Doc, row: KeptRow | undefined): KeptRow {
  if (row === undefined) throw new Error("a row to copy the document with");
  return {
    ...row,
    kind: "recovery",
    update: Y.mergeUpdates([Y.encodeStateAsUpdate(server), row.update]),
  };
}

test("one client's consecutive rows are one entry, with its time range and the text they typed", () => {
  const server = serverWith("shared", 100);
  const rows = rowsOf(server, 7, [
    (browser) => typeInto(browser, " check the"),
    (browser) => typeInto(browser, " floor first"),
  ]);

  expect(keptEntries(rows)).toEqual([
    {
      applies: false,
      from: 1_000,
      keys: rows.map((row) => row.key),
      summary: {
        alreadyHeld: false,
        changesFormatting: false,
        deletesText: false,
        exact: false,
        insertedText: " check the floor first",
        insertsText: true,
      },
      tabOnly: false,
      to: 2_000,
      wholeCopy: false,
    },
  ]);
});

test("a gap in a client's sequence numbers, and another client, start entries of their own", () => {
  const server = serverWith("shared", 100);
  const [first, , third] = rowsOf(server, 7, [
    (browser) => typeInto(browser, " one"),
    (browser) => typeInto(browser, " two"),
    (browser) => typeInto(browser, " three"),
  ]);
  const [other] = rowsOf(server, 8, [(browser) => typeInto(browser, " else")]);
  if (first === undefined || third === undefined || other === undefined) {
    throw new Error("three rows and one");
  }

  expect(
    keptEntries([first, third, other]).map((entry) => [entry.keys, entry.summary.insertedText])
  ).toEqual([
    [[first.key], " one"],
    [[third.key], " three"],
    [[other.key], " else"],
  ]);
});

test("text typed inside the entry's own earlier typing reads as the page showed it", () => {
  const server = serverWith("shared", 100);
  const rows = rowsOf(server, 7, [
    (browser) => typeInto(browser, " hello world"),
    (browser) => paragraphText(browser).insert("shared hello ".length, "big "),
  ]);

  expect(keptEntries(rows).map((entry) => entry.summary.insertedText)).toEqual([
    " hello big world",
  ]);
});

test("text the entry typed and deleted again is not shown, and an entry of deletions alone shows none", () => {
  const server = serverWith("shared", 100);
  const typed = rowsOf(server, 7, [
    (browser) => typeInto(browser, " keep typo"),
    (browser) => paragraphText(browser).delete("shared keep".length, " typo".length),
  ]);
  const deleting = rowsOf(server, 8, [(browser) => paragraphText(browser).delete(0, 3)]);

  expect(keptEntries(typed).map((entry) => entry.summary.insertedText)).toEqual([" keep"]);
  expect(keptEntries(deleting).map((entry) => entry.summary)).toEqual([
    {
      alreadyHeld: false,
      changesFormatting: false,
      deletesText: true,
      exact: false,
      insertedText: "",
      insertsText: false,
    },
  ]);
  expect(keptEntries(deleting, server).map((entry) => entry.summary)).toEqual([
    {
      alreadyHeld: false,
      changesFormatting: false,
      deletesText: true,
      exact: true,
      insertedText: "",
      insertsText: false,
    },
  ]);
});

test("runs the entry cannot place against each other follow the order of the rows that first carry them", () => {
  const server = serverWith("shared", 100);
  const rows = rowsOf(server, 7, [
    (browser) => typeInto(browser, " end"),
    (browser) => paragraphText(browser).insert(0, "start "),
    (browser) => {
      const paragraph = new Y.XmlElement("paragraph");
      paragraph.insert(0, [new Y.XmlText("A new paragraph.")]);
      browser.getXmlFragment("prosemirror").insert(1, [paragraph]);
    },
  ]);

  expect(keptEntries(rows).map((entry) => entry.summary.insertedText)).toEqual([
    " end\nstart \nA new paragraph.",
  ]);
});

test("a row that carries another client's items shows their text", () => {
  const server = serverWith("shared", 100);
  const [typed] = rowsOf(server, 7, [(browser) => typeInto(browser, " typed elsewhere")]);
  if (typed === undefined) {
    throw new Error("one row");
  }
  const restoring = new Y.Doc();
  restoring.clientID = 9;
  Y.applyUpdate(restoring, Y.encodeStateAsUpdate(server));
  let resaved: Uint8Array | undefined;
  restoring.on("update", (update: Uint8Array) => {
    resaved = update;
  });
  Y.applyUpdate(restoring, typed.update, { restored: true });
  if (resaved === undefined) {
    throw new Error("the restore emits an update");
  }

  const [entry] = keptEntries([
    { ...typed, clientId: 9, key: newFormKey(ARTIFACT, 9, 1), update: resaved },
  ]);

  expect(entry?.summary.insertedText).toBe(" typed elsewhere");
});

test("text typed concurrently by two of the entry's items at one place keeps Yjs's order", () => {
  const server = serverWith("ab", 100);
  const rows = rowsOf(server, 7, [
    (browser) => paragraphText(browser).insert(1, "X"),
    (browser) => paragraphText(browser).insert(1, "Y"),
  ]);
  const shown = new Y.Doc();
  Y.applyUpdate(shown, Y.encodeStateAsUpdate(server));
  for (const row of rows) {
    Y.applyUpdate(shown, row.update);
  }

  expect(paragraphText(shown).toString()).toBe("aYXb");
  expect(keptEntries(rows).map((entry) => entry.summary.insertedText)).toEqual(["YX"]);
});

test("an entry of a million rows reads its time range without overflowing the call stack", () => {
  const empty = Y.encodeStateAsUpdate(new Y.Doc());
  const count = 1_000_000;
  const rows: KeptRow[] = Array.from({ length: count }, (_, index) => ({
    at: 2_000_000 - index,
    clientId: 7,
    deletes: undefined,
    document: undefined,
    key: newFormKey(ARTIFACT, 7, index + 1),
    kind: undefined,
    login: undefined,
    parked: false,
    seq: index + 1,
    tabOnly: false,
    update: empty,
  }));

  const [entry, ...others] = keptEntries(rows);

  expect(others).toHaveLength(0);
  expect([entry?.from, entry?.to, entry?.keys.length, entry?.summary.insertedText]).toEqual([
    2_000_000 - count + 1,
    2_000_000,
    count,
    "",
  ]);
});

test("an entry applies to a document that holds what its rows were typed against, and not to a rebuilt one", () => {
  const server = serverWith("shared", 100);
  const rows = rowsOf(server, 7, [
    (browser) => typeInto(browser, " one"),
    (browser) => typeInto(browser, " two"),
  ]);
  const current = new Y.Doc();
  Y.applyUpdate(current, Y.encodeStateAsUpdate(server));
  const rebuilt = serverWith("shared", 200);

  expect(keptEntries(rows, current).map((entry) => [entry.applies, entry.summary])).toEqual([
    [
      true,
      {
        alreadyHeld: false,
        changesFormatting: false,
        deletesText: false,
        exact: true,
        insertedText: " one two",
        insertsText: true,
      },
    ],
  ]);
  expect(keptEntries(rows, rebuilt).map((entry) => [entry.applies, entry.summary])).toEqual([
    [
      false,
      {
        alreadyHeld: false,
        changesFormatting: false,
        deletesText: false,
        exact: false,
        insertedText: " one two",
        insertsText: true,
      },
    ],
  ]);
  expect(keptEntries(rows).map((entry) => entry.applies)).toEqual([false]);
  expect(paragraphText(current).toString()).toBe("shared");
});

test("a whole copy of another history does not apply and may hold the whole text, and an ordinary row whose client the document lacks still applies", () => {
  const server = serverWith("shared", 100);
  const [typed] = rowsOf(server, 7, [(browser) => typeInto(browser, " typed")]);
  const copy = wholeCopyOf(server, typed);
  if (typed === undefined) throw new Error("one row");
  const open = browserDoc(9, server);
  const rebuilt = browserDoc(9, serverWith("shared", 200));
  const read = (rows: KeptRow[], current?: Y.Doc) =>
    keptEntries(rows, current).map((entry) => [
      entry.applies,
      entry.wholeCopy,
      entry.summary.insertedText,
    ]);

  expect(read([copy], rebuilt), "a rebuilt document").toEqual([[false, true, "shared typed"]]);
  expect(read([copy]), "no document open").toEqual([[false, true, "shared typed"]]);
  expect(read([copy], open), "the copy's own document").toEqual([[true, false, " typed"]]);
  expect(read([typed], open), "an ordinary row").toEqual([[true, false, " typed"]]);
});

test("a refused edit and a whole copy that follow each other in one client are two entries", () => {
  const server = serverWith("shared", 100);
  const [refused, copied, later] = rowsOf(server, 7, [
    (browser) => typeInto(browser, " refused"),
    (browser) => typeInto(browser, " kept"),
    (browser) => typeInto(browser, " later"),
  ]);
  if (refused === undefined || later === undefined) throw new Error("three rows");
  const copy = wholeCopyOf(server, copied);

  expect(keptEntries([refused, copy, later]).map((entry) => [entry.keys, entry.wholeCopy])).toEqual(
    [
      [[refused.key], false],
      [[copy.key], true],
      [[later.key], false],
    ]
  );
});

test("a stored row and a row of only this tab that builds on it are two entries, and the second applies once the document holds the first", () => {
  const server = serverWith("shared", 100);
  const [stored, ...unsaved] = rowsOf(server, 7, [
    (browser) => typeInto(browser, " one"),
    (browser) => typeInto(browser, " two"),
    (browser) => typeInto(browser, " three"),
  ]);
  if (stored === undefined) throw new Error("three rows");
  const rows = [stored, ...unsaved.map((row) => ({ ...row, tabOnly: true }))];
  const current = new Y.Doc();
  Y.applyUpdate(current, Y.encodeStateAsUpdate(server));

  expect(
    keptEntries(rows, current).map((entry) => [entry.keys.length, entry.tabOnly, entry.applies])
  ).toEqual([
    [1, false, true],
    [2, true, false],
  ]);
  Y.applyUpdate(current, stored.update);
  expect(keptEntries(rows, current).map((entry) => entry.applies)).toEqual([false, true]);
});

test("an entry that applies past the diff's size limit is read from its saved edits alone", () => {
  const server = serverWith("a".repeat(12_000), 100);
  const rows = rowsOf(server, 7, [
    (browser) =>
      browser.transact(() => {
        paragraphText(browser).delete(0, 12_000);
        paragraphText(browser).insert(0, "b".repeat(12_000));
      }),
  ]);
  const current = new Y.Doc();
  Y.applyUpdate(current, Y.encodeStateAsUpdate(server));

  expect(
    keptEntries(rows, current).map((entry) => [
      entry.applies,
      entry.summary.exact,
      entry.summary.deletesText,
    ])
  ).toEqual([[true, false, true]]);
});

test("a whole copy that applies past the diff's size limit still may hold the whole text", () => {
  const server = serverWith("a".repeat(12_000), 100);
  const [replaced] = rowsOf(server, 7, [
    (browser) =>
      browser.transact(() => {
        paragraphText(browser).delete(0, 12_000);
        paragraphText(browser).insert(0, "b".repeat(12_000));
      }),
  ]);

  expect(
    keptEntries([wholeCopyOf(server, replaced)], browserDoc(9, server)).map((entry) => [
      entry.applies,
      entry.wholeCopy,
    ])
  ).toEqual([[true, true]]);
});

test("an entry whose rows need an earlier entry's rows does not apply alone", () => {
  const server = serverWith("shared", 100);
  const [first, , third] = rowsOf(server, 7, [
    (browser) => typeInto(browser, " one"),
    (browser) => typeInto(browser, " two"),
    (browser) => typeInto(browser, " three"),
  ]);
  if (first === undefined || third === undefined) {
    throw new Error("three rows");
  }
  const current = new Y.Doc();
  Y.applyUpdate(current, Y.encodeStateAsUpdate(server));

  expect(keptEntries([first, third], current).map((entry) => entry.applies)).toEqual([true, false]);
});

test("text a row types inside an element nested in a block of text shows, read against the document", () => {
  const server = serverWith("shared", 100);
  const rows = rowsOf(server, 7, [
    (browser) => {
      const block = browser.getXmlFragment("prosemirror").get(0);
      if (!(block instanceof Y.XmlElement)) throw new Error("the first block is a paragraph");
      const list = new Y.XmlElement("bullet_list");
      const item = new Y.XmlElement("list_item");
      const paragraph = new Y.XmlElement("paragraph");
      paragraph.insert(0, [new Y.XmlText("A second listed line.")]);
      item.insert(0, [paragraph]);
      list.insert(0, [item]);
      block.insert(block.length, [list]);
    },
  ]);
  const current = new Y.Doc();
  Y.applyUpdate(current, Y.encodeStateAsUpdate(server));

  expect(
    keptEntries(rows, current).map((entry) => [
      entry.summary.exact,
      entry.summary.insertsText,
      entry.summary.insertedText,
    ])
  ).toEqual([[true, true, "A second listed line."]]);
});

test("an entry whose edits the document already holds does not apply, and says so", () => {
  const server = serverWith("shared", 100);
  const rows = rowsOf(server, 7, [(browser) => typeInto(browser, " stored before the delete")]);
  const current = new Y.Doc();
  Y.applyUpdate(current, Y.encodeStateAsUpdate(server));
  for (const row of rows) Y.applyUpdate(current, row.update);

  expect(
    keptEntries(rows, current).map((entry) => [entry.applies, entry.summary.alreadyHeld])
  ).toEqual([[false, true]]);
});

test("an entry that only writes a margin record applies, and is not one the document holds", () => {
  const server = serverWith("shared", 100);
  const rows = rowsOf(server, 7, [
    (browser) =>
      browser.getMap("marks").set("c-1", { by: "human:alice", kind: "comment", text: "a note" }),
  ]);
  const current = new Y.Doc();
  Y.applyUpdate(current, Y.encodeStateAsUpdate(server));

  expect(keptEntries(rows, current).map((entry) => [entry.applies, entry.summary])).toEqual([
    [
      true,
      {
        alreadyHeld: false,
        changesFormatting: false,
        deletesText: false,
        exact: true,
        insertedText: "",
        insertsText: false,
      },
    ],
  ]);
});

test("an entry of one run of two hundred thousand characters reads its text", () => {
  const server = serverWith("shared", 100);
  const typed = "A sentence of the person's own. ".repeat(6_250);
  expect(typed.length).toBe(200_000);
  const rows = rowsOf(server, 7, [(browser) => typeInto(browser, typed)]);

  const [entry] = keptEntries(rows);

  expect(entry?.summary.insertedText).toBe(typed);
});

test("a burst of changes to the document gives one call once it settles, and none after it stops", () => {
  jest.useFakeTimers();
  try {
    const doc = serverWith("shared", 100);
    let calls = 0;
    const stop = watchDocument(doc, () => {
      calls += 1;
    });

    for (const word of [" one", " two", " three"]) {
      typeInto(doc, word);
      jest.advanceTimersByTime(DOCUMENT_SETTLE_MS / 4);
    }
    expect(calls).toBe(0);
    jest.advanceTimersByTime(DOCUMENT_SETTLE_MS);
    expect(calls).toBe(1);

    typeInto(doc, " four");
    stop();
    jest.advanceTimersByTime(DOCUMENT_SETTLE_MS * 2);
    expect(calls).toBe(1);

    typeInto(doc, " after the stop");
    jest.advanceTimersByTime(DOCUMENT_SETTLE_MS * 2);
    expect(calls).toBe(1);
  } finally {
    jest.useRealTimers();
  }
});
