/**
 * What a kept row's Yjs update changes (`../src/update-summary.ts`): the text it inserts, whether
 * it deletes text, and whether it changes formatting. Updates are captured from real Yjs documents,
 * as a page records them, so no expected byte comes from the code under test.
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

const nothing = {
  changesFormatting: false,
  deletesText: false,
  exact: true,
  insertedText: "",
  insertsText: false,
};

/** The first block of `doc`, an element. */
function firstBlock(doc: Y.Doc): Y.XmlElement {
  const block = doc.getXmlFragment("prosemirror").get(0);
  if (!(block instanceof Y.XmlElement)) throw new Error("the first block is an element");
  return block;
}

test("an update that types text inserts that text and deletes nothing", () => {
  const browser = browserOf(serverWith("shared", 100));

  expect(summarizeUpdate(updateOf(browser, (doc) => typeInto(doc, " typed")))).toEqual({
    ...nothing,
    insertedText: " typed",
    insertsText: true,
  });
});

// A delete names the items it removes, not what they held: without the document, a delete of an
// item the update does not carry reads as deleted text, and the summary says it is not exact.
test("an update that only deletes text deletes text and inserts none, not exactly without the document", () => {
  const server = serverWith("shared text", 100);
  const browser = browserOf(server);
  const deleting = updateOf(browser, (doc) => paragraphText(doc).delete("shared".length, 5));

  expect(summarizeUpdate(deleting)).toEqual({ ...nothing, deletesText: true, exact: false });
  expect(summarizeUpdates([deleting], server)).toEqual({ ...nothing, deletesText: true });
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

// A new value of an attribute names the value it replaces and not its key, so only the document
// says which attribute of which block it is.
test("replacing an attribute's value changes formatting read against the document, and is named nowhere without it", () => {
  const server = serverWith("shared", 100);
  firstBlock(server).setAttribute("level", "1");
  const browser = browserOf(server);
  const setLevel = updateOf(browser, (doc) => firstBlock(doc).setAttribute("level", "2"));

  expect(summarizeUpdates([setLevel], server)).toEqual({ ...nothing, changesFormatting: true });
  expect(summarizeUpdate(setLevel)).toEqual({ ...nothing, exact: false });
});

// The editor stamps a heading's id from its text as it loads the document (`derivesAttribute`).
test("a heading id the editor stamps again changes nothing, read against the document", () => {
  const server = serverWithHeading(100);
  const browser = browserOf(server);
  const stamped = updateOf(browser, stampHeadingId);

  expect(summarizeUpdates([stamped], server)).toEqual(nothing);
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

// A delete names the items it removes, not what they held: where the page holds the document
// they are in, a removed format reads as a change of formatting, not as deleted text.
test("removing a format the document holds changes formatting and deletes no text, read against that document", () => {
  const server = serverWith("shared text", 100);
  paragraphText(server).format(0, 6, { bold: true });
  const browser = browserOf(server);
  const unbold = updateOf(browser, (doc) => paragraphText(doc).format(0, 6, { bold: null }));

  expect(summarizeUpdates([unbold], server)).toEqual({ ...nothing, changesFormatting: true });
  expect(
    summarizeUpdates([updateOf(browser, (doc) => paragraphText(doc).delete(0, 2))], server)
  ).toEqual({ ...nothing, deletesText: true });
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
