/**
 * The frames real Chromium pages sent and received while a witness harness held each writer's
 * frames both ways, one fixture per record (fixtures/structural-carry/README.md says where each
 * comes from and how it was taken), and the room relay of ./two-editors.ts, which hands a page what
 * a server room re-encodes rather than the sender's own bytes.
 */

import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as Y from "yjs";
import { pressKey, typeText } from "./marks-editor";
import { placeCaret } from "./paste";
import { withTwoEditors } from "./two-editors";

const FIXTURES = join(import.meta.dir, "fixtures", "structural-carry");

/** The records of the six classes, every order and process count the witness documents hold. */
const RECORDS = 28;

interface Frame {
  direction: "in" | "out";
  at: number;
  fate: string;
  hex: string;
}

interface Capture {
  document: string;
  heading: string;
  seed: string;
  pages: Record<string, { client: number; frames: Frame[] }>;
  events: { at: number; what: string }[];
  tree: RecordNode;
}

/** A node of a record's tree: the shape the record writes `.merged.tree` in. */
interface RecordNode {
  type: string;
  attrs?: Record<string, unknown>;
  content?: RecordNode[];
  text?: string;
  marks?: { type: string; attrs?: Record<string, unknown> }[];
}

interface DeltaOp {
  insert: unknown;
  attributes?: Record<string, unknown>;
}

/** The bytes `hex` writes, refusing a string that is not canonical lower-case hex of even length. */
function bytes(hex: string): Uint8Array {
  if (hex.length % 2 !== 0 || !/^[0-9a-f]*$/.test(hex)) {
    throw new Error(`not canonical lower-case hex: ${hex.slice(0, 24)}…`);
  }
  return Buffer.from(hex, "hex");
}

/**
 * `page`'s frames in the order the page applied them. The page applied its own edit as it sent
 * each outgoing frame, since the hold delayed only the wire, so an outgoing frame is placed at its
 * own moment. An incoming frame reached the page when the harness released the page's incoming
 * frames, so it is placed at the first `released <page>'s incoming frames` at or after its moment.
 */
function pageOrder(capture: Capture, page: string): Frame[] {
  const releases = capture.events
    .filter(({ what }) => what === `released ${page}'s incoming frames`)
    .map(({ at }) => at)
    .sort((a, b) => a - b);
  const placed = capture.pages[page].frames.map((frame, index) => {
    if (frame.fate !== "released") {
      throw new Error(`${page}'s frame of ${frame.at} has the fate ${frame.fate}, not released`);
    }
    if (frame.direction === "out") return { at: frame.at, frame, index };
    const release = releases.find((at) => at >= frame.at);
    if (release === undefined) {
      throw new Error(`${page}'s incoming frame of ${frame.at} has no release at or after it`);
    }
    return { at: release, frame, index };
  });
  return placed.sort((a, b) => a.at - b.at || a.index - b.index).map(({ frame }) => frame);
}

const OWN_EDIT = "the page's own edit";
const FROM_SERVER = "the server";

/**
 * A bare document, with no editor and so no carry, that takes the page's client, the seed, and
 * the page's frames in the order it applied them. `Y.applyUpdate` marks the transaction it runs in
 * remote, the page's own outer one too (yjs src/utils/encoding.js, readUpdateV2), and Yjs gives a
 * document whose own client's clock moved under a remote transaction a new client, taking it for a
 * clash of client IDs (src/utils/Transaction.js:357-359). So an outgoing frame runs inside the
 * page's own transaction, which marks itself local again before it ends.
 */
function replay(capture: Capture, page: string): Y.Doc {
  const doc = new Y.Doc();
  doc.clientID = capture.pages[page].client;
  Y.applyUpdate(doc, bytes(capture.seed), FROM_SERVER);
  for (const frame of pageOrder(capture, page)) {
    const update = bytes(frame.hex);
    if (frame.direction === "in") {
      Y.applyUpdate(doc, update, FROM_SERVER);
      continue;
    }
    doc.transact((transaction) => {
      Y.applyUpdate(doc, update, OWN_EDIT);
      transaction.local = true;
    }, OWN_EDIT);
  }
  return doc;
}

/**
 * The nodes under `parent` in the record's own tree shape: an element's name and the attributes it
 * holds, and one text node for each run of the text's delta, its formatting written as marks.
 * ProseMirror's reading (`yXmlFragmentToProseMirrorRootNode`) does not match the record: it joins
 * two adjacent runs of the same marks into one text node, where the records of
 * `T-two-header-deletes` hold "A" and "A1" as two, and it writes the attributes an element holds
 * no value for (`colwidth: null`), which the record leaves out.
 */
function recordNodes(parent: Y.XmlFragment): RecordNode[] {
  return parent.toArray().flatMap((child): RecordNode[] => {
    if (child instanceof Y.XmlText) return (child.toDelta() as DeltaOp[]).map(recordText);
    if (child instanceof Y.XmlElement) {
      const node: RecordNode = { type: child.nodeName };
      const attrs: Record<string, unknown> = child.getAttributes();
      if (Object.keys(attrs).length > 0) node.attrs = attrs;
      const content = recordNodes(child);
      if (content.length > 0) node.content = content;
      return [node];
    }
    throw new Error(`the record's tree has no shape for a ${child.constructor.name}`);
  });
}

function recordText({ insert, attributes = {} }: DeltaOp): RecordNode {
  if (typeof insert !== "string") throw new Error("the record's tree has no shape for an embed");
  const marks = Object.entries(attributes).map(([type, attrs]) =>
    attrs !== null && typeof attrs === "object" && Object.keys(attrs).length > 0
      ? { attrs: attrs as Record<string, unknown>, type }
      : { type }
  );
  return marks.length > 0 ? { marks, text: insert, type: "text" } : { text: insert, type: "text" };
}

test("TestCaptureReplaysTheRecord", () => {
  const files = readdirSync(FIXTURES)
    .filter((name) => name.endsWith(".json"))
    .sort();
  expect(files.length).toBe(RECORDS);
  // Every page whose frames the record holds, the typist among them: both pages of a
  // `T-two-header-deletes` record, where neither types, and page B alone beside an API write.
  const replayed: Record<string, unknown> = {};
  const recorded: Record<string, unknown> = {};
  for (const file of files) {
    const capture = JSON.parse(readFileSync(join(FIXTURES, file), "utf8")) as Capture;
    expect(Object.keys(capture.pages).length, file).toBeGreaterThan(0);
    for (const [page, { client }] of Object.entries(capture.pages)) {
      const key = `${file}: ${capture.heading} (${capture.document}), page ${page}`;
      // The record's merged tree, the loss included: the typed word is in no record's tree.
      recorded[key] = { client, pending: false, tree: capture.tree };
      try {
        const doc = replay(capture, page);
        replayed[key] = {
          client: doc.clientID,
          pending: doc.store.pendingStructs !== null || doc.store.pendingDs !== null,
          tree: { content: recordNodes(doc.getXmlFragment("prosemirror")), type: "doc" },
        };
        doc.destroy();
      } catch (error) {
        replayed[key] = { error: String(error) };
      }
    }
  }
  expect(replayed).toStrictEqual(recorded);
});

function clockRange(from: number, to: number): number[] {
  return Array.from({ length: to - from }, (_, index) => from + index);
}

/** The clocks of `client` that `updates` insert. */
function insertedClocks(updates: Uint8Array[], client: number): number[] {
  const clocks = new Set<number>();
  for (const update of updates) {
    for (const { id, length } of Y.decodeUpdate(update).structs) {
      if (id.client !== client) continue;
      for (const clock of clockRange(id.clock, id.clock + length)) clocks.add(clock);
    }
  }
  return [...clocks].sort((a, b) => a - b);
}

/** The clocks of `client` that the delete sets of `updates` name. */
function deletedClocks(updates: Uint8Array[], client: number): number[] {
  const clocks = new Set<number>();
  for (const update of updates) {
    for (const { clock, len } of Y.decodeUpdate(update).ds.clients.get(client) ?? []) {
      for (const deleted of clockRange(clock, clock + len)) clocks.add(deleted);
    }
  }
  return [...clocks].sort((a, b) => a - b);
}

/** What page B of a record typed, and which of those clocks its incoming frames delete. */
function recordedTypist(file: string): { typed: number[]; named: number[] } {
  const capture = JSON.parse(readFileSync(join(FIXTURES, file), "utf8")) as Capture;
  const { client, frames } = capture.pages.B;
  const sent: Uint8Array[] = [];
  const received: Uint8Array[] = [];
  for (const { direction, hex } of frames) {
    (direction === "out" ? sent : received).push(bytes(hex));
  }
  return { named: deletedClocks(received, client), typed: insertedClocks(sent, client) };
}

function caretAfter(view: EditorView, word: string): void {
  let caret = -1;
  view.state.doc.descendants((node, pos) => {
    if (node.isText && node.text === word) caret = pos + word.length;
  });
  if (caret < 0) throw new Error(`no text node reads ${word}`);
  view.dom.focus();
  placeCaret(view, caret);
}

/**
 * Bob types into item B, then Alice presses Tab on it, before either update reaches the server,
 * so the relay hands the server Bob's typing first. Answers the clocks Bob typed, and which of
 * them the delete sets of the updates the relay then handed Bob name; both are empty when the room
 * never ran.
 */
async function typingBeforeTab(relay: "room" | "sender") {
  const seen = { named: [] as number[], typed: [] as number[] };
  await withTwoEditors(
    "- A\n- B\n",
    (room) => {
      const { alice, bob, bobDoc } = room;
      room.sync();
      caretAfter(bob, "B");
      const from = Y.getState(bobDoc.store, bobDoc.clientID);
      typeText(bob, "x");
      seen.typed = clockRange(from, Y.getState(bobDoc.store, bobDoc.clientID));
      caretAfter(alice, "B");
      expect(pressKey(alice, "Tab").defaultPrevented).toBe(true);
      const handed = room.delivered.length;
      room.sync();
      const toBob = room.delivered
        .slice(handed)
        .filter(({ to }) => to === bobDoc)
        .map(({ update }) => update);
      const deleted = deletedClocks(toBob, bobDoc.clientID);
      seen.named = seen.typed.filter((clock) => deleted.includes(clock));
    },
    { relay }
  );
  return seen;
}

test("the room relay re-encodes", async () => {
  // The record: page B's typing reached the room before page A's row delete, and B's one incoming
  // update names every clock B typed; when A's delete reached the room first, it names none.
  const bFirst = recordedTypist("T-menu-delete-type-b-first-2-processes.json");
  expect(bFirst.typed.length).toBeGreaterThan(0);
  expect(bFirst.named).toEqual(bFirst.typed);
  expect(recordedTypist("T-menu-delete-type-a-first-2-processes.json").named).toEqual([]);

  // The room's re-encoding of Alice's Tab names Bob's typing, which its delete cascaded over on
  // the server; Alice's own bytes cannot, since she never held it.
  const room = await typingBeforeTab("room");
  expect(room.typed.length).toBeGreaterThan(0);
  expect(room.named).toEqual(room.typed);
  const sender = await typingBeforeTab("sender");
  expect(sender.typed.length).toBeGreaterThan(0);
  expect(sender.named).toEqual([]);
});
