/**
 * What a kept row's Yjs update changes, read from the saved edits alone
 * (`../src/update-summary.ts`): the text it inserts, whether it deletes text, and whether it
 * changes formatting. Updates are captured from real Yjs documents, as a page records them, so no
 * expected byte comes from the code under test. What an entry changes in the document the page
 * holds is read by `../src/document-diff.ts` (`./document-diff.test.ts`).
 */

import { expect, test } from "bun:test";
import * as Y from "yjs";

import { summarizeUpdate, summarizeUpdates } from "../src/update-summary";
import {
  paragraphText,
  serverWith,
  serverWithHeading,
  stampHeadingId,
  typeInto,
} from "./pending-fixture";

/** A browser that applied `server`, as a page's document does once it has synced. */
function browserOf(server: Y.Doc, clientId = 7): Y.Doc {
  const browser = new Y.Doc();
  browser.clientID = clientId;
  Y.applyUpdate(browser, Y.encodeStateAsUpdate(server));
  return browser;
}

/** The one update `browser` emits for `change`. */
function updateOf(browser: Y.Doc, change: (browser: Y.Doc) => void): Uint8Array {
  let update: Uint8Array | undefined;
  const capture = (emitted: Uint8Array) => {
    update = emitted;
  };
  browser.on("update", capture);
  browser.transact(() => change(browser));
  browser.off("update", capture);
  if (update === undefined) {
    throw new Error("a change emits an update");
  }
  return update;
}

/** The first block of `doc`, an element. */
function firstBlock(doc: Y.Doc): Y.XmlElement {
  const block = doc.getXmlFragment("prosemirror").get(0);
  if (!(block instanceof Y.XmlElement)) throw new Error("the first block is an element");
  return block;
}

const nothing = {
  changesFormatting: false,
  deletesText: false,
  exact: true,
  insertedText: "",
  insertsText: false,
};

test("an update that types text inserts that text and deletes nothing", () => {
  const browser = browserOf(serverWith("shared", 100));

  expect(summarizeUpdate(updateOf(browser, (doc) => typeInto(doc, " typed")))).toEqual({
    ...nothing,
    insertedText: " typed",
    insertsText: true,
  });
});

// A delete names the items it removes, not what they held: a delete of an item the update does
// not carry reads as deleted text, and the summary says it is not exact.
test("an update that only deletes text deletes text and inserts none, not exactly", () => {
  const browser = browserOf(serverWith("shared text", 100));
  const deleting = updateOf(browser, (doc) => paragraphText(doc).delete("shared".length, 5));

  expect(summarizeUpdate(deleting)).toEqual({ ...nothing, deletesText: true, exact: false });
});

// The same holds for a removed format: its delete names items, which read as deleted text.
test("removing a format reads as deleted text, not exactly", () => {
  const server = serverWith("shared text", 100);
  paragraphText(server).format(0, 6, { bold: true });
  const browser = browserOf(server);
  const unbold = updateOf(browser, (doc) => paragraphText(doc).format(0, 6, { bold: null }));

  expect(summarizeUpdate(unbold)).toEqual({ ...nothing, deletesText: true, exact: false });
});

// The editor types with its authorship mark: a pair of formats around each run it types.
test("text typed with a mark inserts that text and changes no formatting", () => {
  const browser = browserOf(serverWith("shared", 100));
  const typed = updateOf(browser, (doc) =>
    paragraphText(doc).insert("shared".length, " typed", { proofAuthored: { by: "human:ada" } })
  );

  expect(summarizeUpdate(typed)).toEqual({ ...nothing, insertedText: " typed", insertsText: true });
});

test("a new block, with the attributes the editor stamps on it, inserts its text and changes no formatting", () => {
  const browser = browserOf(serverWith("shared", 100));
  const added = updateOf(browser, (doc) => {
    const paragraph = new Y.XmlElement("paragraph");
    paragraph.setAttribute("blockId", "a-new-block");
    paragraph.insert(0, [new Y.XmlText("A new paragraph.")]);
    doc.getXmlFragment("prosemirror").insert(1, [paragraph]);
  });

  expect(summarizeUpdate(added)).toEqual({
    ...nothing,
    insertedText: "A new paragraph.",
    insertsText: true,
  });
});

// The editor stamps a block id on a block the server wrote with none (`stampsAttribute`), and a
// table cell's `alignment="none"`, the schema's default, where the table stored none
// (`writesDefault`): no person set either.
test.each([
  ["a block id on an existing block", "blockId", "a-block-id"],
  ["the default alignment on an existing cell", "alignment", "none"],
] as const)("an update that stamps %s changes nothing", (_name, key, value) => {
  const browser = browserOf(serverWith("shared", 100));

  expect(
    summarizeUpdate(updateOf(browser, (doc) => firstBlock(doc).setAttribute(key, value)))
  ).toEqual(nothing);
});

test("an update that only formats text changes formatting, and inserts and deletes no text", () => {
  const browser = browserOf(serverWith("shared text", 100));

  expect(
    summarizeUpdate(updateOf(browser, (doc) => paragraphText(doc).format(0, 6, { bold: true })))
  ).toEqual({ ...nothing, changesFormatting: true });
});

test("an update that sets an attribute an existing block had none of changes formatting", () => {
  const browser = browserOf(serverWith("shared", 100));

  expect(
    summarizeUpdate(updateOf(browser, (doc) => firstBlock(doc).setAttribute("level", "2")))
  ).toEqual({ ...nothing, changesFormatting: true });
});

// A new value of an attribute names the value it replaces and not its key, so the saved edits
// alone cannot say which attribute of which block it is.
test("replacing an attribute's value is named nowhere, not exactly", () => {
  const server = serverWith("shared", 100);
  firstBlock(server).setAttribute("level", "1");
  const setLevel = updateOf(browserOf(server), (doc) => firstBlock(doc).setAttribute("level", "2"));

  expect(summarizeUpdate(setLevel)).toEqual({ ...nothing, exact: false });
});

// The editor stamps a heading's id from its text as it loads the document (`derivesAttribute`).
test("a heading id the editor stamps again changes nothing it can name, not exactly", () => {
  const stamped = updateOf(browserOf(serverWithHeading(100)), stampHeadingId);

  expect(summarizeUpdate(stamped)).toEqual({ ...nothing, exact: false });
});

test("text an update types and deletes again is neither inserted nor deleted", () => {
  const browser = browserOf(serverWith("shared", 100));

  expect(
    summarizeUpdate(
      updateOf(browser, (doc) => {
        typeInto(doc, " typo");
        paragraphText(doc).delete("shared".length, " typo".length);
      })
    )
  ).toEqual(nothing);
});

test("updates applied in turn are summed: text one types and a later one deletes is neither", () => {
  const browser = browserOf(serverWith("shared", 100));
  const typed = updateOf(browser, (doc) => typeInto(doc, " keep typo"));
  const deleted = updateOf(browser, (doc) =>
    paragraphText(doc).delete("shared keep".length, " typo".length)
  );

  expect(summarizeUpdates([typed, deleted])).toEqual({
    ...nothing,
    insertedText: " keep",
    insertsText: true,
  });
});
