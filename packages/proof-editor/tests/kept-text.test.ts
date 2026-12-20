/**
 * What the view of kept rows shows for each entry (`../src/kept-text.ts`): one client's
 * consecutive rows joined into one entry, what the entry changes, with the inserted text its rows
 * carry and did not delete, each run in the order the page last showed it, and whether its rows
 * apply to the current document without parking. An entry that applies is read from the document
 * itself (`../src/document-diff.ts`), every other one from its saved edits alone, hedged. Rows are
 * built from real Yjs documents, as a page records them, so no expected byte comes from the code
 * under test.
 */

import { expect, jest, test } from "bun:test";
import * as Y from "yjs";

import { DOCUMENT_SETTLE_MS, keptEntries, watchDocument } from "../src/kept-text";
import { type KeptRow, newFormKey } from "../src/pending-rows";
import { paragraphText, serverWith, typeInto } from "./pending-fixture";

const ARTIFACT = "kept-text-document";

/** The rows one browser keeps for `changes`, made in turn on a copy of `server`, one row each,
 *  numbered from `firstSeq` and stamped one second apart from `firstAt`. */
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
      login: undefined,
      parked: false,
      seq,
      update,
    };
  });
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
      to: 2_000,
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

// A tab of F0's release restores another tab's row through the live document, and its listener
// saves the result again as a new row under the restoring tab's client; a refusal's recovery row
// holds the whole document. Either row carries other clients' items, which the entry places and
// shows all the same.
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
  // Two rows of one client typed at the same place, the second before the first: Yjs places the
  // later insert before the earlier one when both sit between the same origins.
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

// A browser can keep one client's typing as many rows as it typed characters, and an entry joins
// them all. Its time range is read without spreading every row's time into one call's arguments,
// which a runtime refuses past its argument limit: Bun 1.4 throws RangeError between 600,000 and
// 800,000 of them. The rows hold empty updates, so the entry's text is none.
test("an entry of a million rows reads its time range without overflowing the call stack", () => {
  const empty = Y.encodeStateAsUpdate(new Y.Doc());
  const count = 1_000_000;
  const rows: KeptRow[] = Array.from({ length: count }, (_, index) => ({
    at: 2_000_000 - index,
    clientId: 7,
    deletes: undefined,
    document: undefined,
    key: newFormKey(ARTIFACT, 7, index + 1),
    login: undefined,
    parked: false,
    seq: index + 1,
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

// Apply to this document is offered for an entry whose rows apply to the current document without
// parking: a document that holds what they were typed against, as a restore keeps the document's
// history. One whose history was rebuilt lacks their origins, and they would park.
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
  // The rows park on the rebuilt document, so it is read from the saved edits alone, and never
  // as one the document already holds.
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

// Past the diff's size limit, an entry that applies is read from its saved edits alone, hedged,
// and Apply is still offered.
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

// A refused row can type text inside an element the editor cannot draw where it lands - a list
// inside a requirement's text, as the server's refusal of a bullet list in a requirement leaves
// one. Read against the live document, that element is one object in its textblock, and the text
// inside it is the person's typing all the same: the entry shows it, to read and copy.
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

// The server stored the rows' edits and their receipts never reached the page; a restore brings
// them back. Applying them again would add nothing, so no Apply is offered, and the entry says the
// document holds its edits.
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

// An entry that only writes a margin record changes no text and no formatting, but the document
// does not hold it: Apply is offered, and the entry is not one the document already holds.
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

// One entry can hold a long run: a person typing offline for an hour, or a paste. Its text is
// read by placing each character against the others, which must cost the run's length and not its
// square. The row holds no clock of its own: the run is long enough that a reading of the square's
// cost runs past the deadline the suite gives every row (`bun test --timeout 47000`). Measured
// here, the quadratic reading took 9.2 s at 60,000 characters, so about 100 s at 200,000, and the
// linear one a fraction of a second.
test("an entry of one run of two hundred thousand characters reads its text", () => {
  const server = serverWith("shared", 100);
  const typed = "A sentence of the person's own. ".repeat(6_250);
  expect(typed.length).toBe(200_000);
  const rows = rowsOf(server, 7, [(browser) => typeInto(browser, typed)]);

  const [entry] = keptEntries(rows);

  expect(entry?.summary.insertedText).toBe(typed);
});

// The view of kept rows reads its entries again as the document changes: a burst of edits, as
// remote edits arrive one frame after another, gives one reading once it settles. The stop clears
// a wait already started and removes the subscription, so a change after it gives none. The clock
// is the test's, so the window is moved past, not waited out.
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
