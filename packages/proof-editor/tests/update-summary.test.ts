/**
 * What a kept row's Yjs update changes (`../src/update-summary.ts`): the text it inserts, whether
 * it deletes text, and whether it changes formatting. Updates are captured from real Yjs documents,
 * as a page records them, so no expected byte comes from the code under test.
 */

import { expect, test } from "bun:test";
import * as Y from "yjs";

import { summarizeUpdate, summarizeUpdates } from "../src/update-summary";
import { paragraphText, serverWith, typeInto } from "./pending-fixture";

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

test("an update that only deletes text deletes text and inserts none", () => {
  const browser = browserOf(serverWith("shared text", 100));

  expect(
    summarizeUpdate(updateOf(browser, (doc) => paragraphText(doc).delete("shared".length, 5)))
  ).toEqual({ ...nothing, deletesText: true });
});

test("an update that only formats text changes formatting, and inserts and deletes no text", () => {
  const browser = browserOf(serverWith("shared text", 100));

  expect(
    summarizeUpdate(updateOf(browser, (doc) => paragraphText(doc).format(0, 6, { bold: true })))
  ).toEqual({ ...nothing, changesFormatting: true });
});

test("an update that sets an element's attribute changes formatting, also where it replaces a value it does not carry", () => {
  const server = serverWith("shared", 100);
  const block = server.getXmlFragment("prosemirror").get(0);
  if (!(block instanceof Y.XmlElement)) throw new Error("the first block is an element");
  block.setAttribute("level", "1");
  const browser = browserOf(server);
  const setLevel = (doc: Y.Doc) => {
    const element = doc.getXmlFragment("prosemirror").get(0);
    if (!(element instanceof Y.XmlElement)) throw new Error("the first block is an element");
    element.setAttribute("level", "2");
  };

  expect(summarizeUpdate(updateOf(browser, setLevel))).toEqual({
    ...nothing,
    changesFormatting: true,
  });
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
