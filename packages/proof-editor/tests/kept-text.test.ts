/**
 * The text the view of kept rows shows for each entry (`../src/kept-text.ts`): one client's
 * consecutive rows joined into one entry, and the inserted text its rows carry and did not delete,
 * each run in the order the page last showed it. Rows are built from real Yjs documents, as a page
 * records them, so no expected byte comes from the code under test.
 */

import { expect, test } from "bun:test";
import * as Y from "yjs";

import { type KeptTextSteps, keptEntries } from "../src/kept-text";
import { type KeptRow, newFormKey } from "../src/pending-edits";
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
      setAside: false,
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
      from: 1_000,
      keys: rows.map((row) => row.key),
      runs: [" check the floor first"],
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

  expect(keptEntries([first, third, other]).map((entry) => [entry.keys, entry.runs])).toEqual([
    [[first.key], [" one"]],
    [[third.key], [" three"]],
    [[other.key], [" else"]],
  ]);
});

test("text typed inside the entry's own earlier typing reads as the page showed it", () => {
  const server = serverWith("shared", 100);
  const rows = rowsOf(server, 7, [
    (browser) => typeInto(browser, " hello world"),
    (browser) => paragraphText(browser).insert("shared hello ".length, "big "),
  ]);

  expect(keptEntries(rows).map((entry) => entry.runs)).toEqual([[" hello big world"]]);
});

test("text the entry typed and deleted again is not shown, and an entry of deletions alone shows none", () => {
  const server = serverWith("shared", 100);
  const typed = rowsOf(server, 7, [
    (browser) => typeInto(browser, " keep typo"),
    (browser) => paragraphText(browser).delete("shared keep".length, " typo".length),
  ]);
  const deleting = rowsOf(server, 8, [(browser) => paragraphText(browser).delete(0, 3)]);

  expect(keptEntries(typed).map((entry) => entry.runs)).toEqual([[" keep"]]);
  expect(keptEntries(deleting).map((entry) => entry.runs)).toEqual([[]]);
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

  expect(keptEntries(rows).map((entry) => entry.runs)).toEqual([
    [" end", "start ", "A new paragraph."],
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

  expect(entry?.runs).toEqual([" typed elsewhere"]);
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
  expect(keptEntries(rows).map((entry) => entry.runs)).toEqual([["YX"]]);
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
    setAside: false,
    seq: index + 1,
    update: empty,
  }));

  const [entry, ...others] = keptEntries(rows);

  expect(others).toHaveLength(0);
  expect([entry?.from, entry?.to, entry?.keys.length, entry?.runs]).toEqual([
    2_000_000 - count + 1,
    2_000_000,
    count,
    [],
  ]);
});

// One entry can hold a long run: a person typing offline for an hour, or a paste. Its text is
// read by placing each character against the others, which must cost the run's length and not its
// square. The row counts the steps the placing reports (`KeptTextSteps`): every placed item, every
// item a placing walks past or reads, and every one it moves. A linear placing takes a few steps
// per character; one that searches or shifts the run in its own loops for each character reports
// about half the run's length for each, 10,000 at this length, so the count tells the two apart
// where a clock would only tell a slow machine from a fast one.
test("an entry of one run of twenty thousand characters reads its text in a few steps per character", () => {
  const server = serverWith("shared", 100);
  const typed = "A sentence of the person's own. ".repeat(625);
  expect(typed.length).toBe(20_000);
  const rows = rowsOf(server, 7, [(browser) => typeInto(browser, typed)]);
  const steps: KeptTextSteps = { count: 0 };

  const [entry] = keptEntries(rows, steps);

  expect(entry?.runs).toEqual([typed]);
  expect(steps.count).toBeGreaterThanOrEqual(typed.length);
  expect(steps.count).toBeLessThanOrEqual(8 * typed.length);
});

// The count sees only the steps the placing reports. A placing that searches or shifts an array
// for each character does that work inside indexOf and splice, which report nothing, so it can
// stay under the bound above. This row holds a run long enough that such a placing runs past the
// deadline the suite gives every row (`bun test --timeout 47000`, with the row deadline preload):
// measured, the quadratic placing took 9.2 s at 60,000 characters, so about 100 s at 200,000, and
// the linear one a fraction of a second.
test("an entry of one run of two hundred thousand characters reads its text", () => {
  const server = serverWith("shared", 100);
  const typed = "A sentence of the person's own. ".repeat(6_250);
  expect(typed.length).toBe(200_000);
  const rows = rowsOf(server, 7, [(browser) => typeInto(browser, typed)]);

  const [entry] = keptEntries(rows);

  expect(entry?.runs).toEqual([typed]);
});
