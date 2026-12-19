/**
 * What a Yjs document parks (`../src/parked-updates.ts`): a struct whose dependency it lacks and a
 * delete of an item it does not hold each read as parked more than before, and a frame that parks
 * nothing new, or brings what was missing, does not.
 */

import { expect, test } from "bun:test";
import * as Y from "yjs";

import { parkedOf, parksMore } from "../src/parked-updates";

/** A writer of client 1 that types `letters` one at a time, and each frame it wrote. */
function typed(letters: string): { readonly writer: Y.Doc; readonly frames: Uint8Array[] } {
  const writer = new Y.Doc();
  writer.clientID = 1;
  const frames: Uint8Array[] = [];
  writer.on("update", (update: Uint8Array) => frames.push(update));
  const text = writer.getText("text");
  for (const letter of letters) text.insert(text.length, letter);
  return { frames, writer };
}

/** Whether `doc` parks more after it applies `frame` than it parked before. */
function parksMoreAfter(doc: Y.Doc, frame: Uint8Array): boolean {
  const before = parkedOf(doc);
  Y.applyUpdate(doc, frame);
  return parksMore(before, doc);
}

test("a struct whose dependency the document lacks is parked more, once; the missing frame parks nothing", () => {
  const { frames } = typed("abc");
  const [a, b, c] = frames;
  const page = new Y.Doc();
  expect(parksMoreAfter(page, b)).toBe(true);
  expect(parksMoreAfter(page, b)).toBe(false);
  expect(parksMoreAfter(page, c)).toBe(true);
  expect(parksMoreAfter(page, a)).toBe(false);
  expect(page.getText("text").toString()).toBe("abc");
  expect(parkedOf(page).structs).toBeNull();
});

test("a delete of an item the document does not hold is parked more, once; the item's frame parks nothing", () => {
  const { frames, writer } = typed("ab");
  const deletes: Uint8Array[] = [];
  writer.on("update", (update: Uint8Array) => deletes.push(update));
  writer.getText("text").delete(1, 1);
  const page = new Y.Doc();
  expect(parksMoreAfter(page, frames[0])).toBe(false);
  expect(parksMoreAfter(page, deletes[0])).toBe(true);
  expect(parksMoreAfter(page, deletes[0])).toBe(false);
  expect(parksMoreAfter(page, frames[1])).toBe(false);
  expect(page.getText("text").toString()).toBe("a");
  expect(parkedOf(page).deletes).toBeNull();
});
