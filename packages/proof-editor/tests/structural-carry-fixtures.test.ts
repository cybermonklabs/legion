/**
 * The frames real Chromium pages sent and received while a witness harness held each writer's
 * frames both ways, one fixture per record (fixtures/structural-carry/README.md says where each
 * comes from and how it was taken), and the room relay of ./two-editors.ts, which hands a page what
 * a server room re-encodes rather than the sender's own bytes.
 */

import { expect, test } from "bun:test";
import { readdirSync } from "node:fs";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as Y from "yjs";
import { pressKey, typeText } from "./marks-editor";
import { placeCaret } from "./paste";
import {
  bytes,
  type Capture,
  FIXTURES,
  type RecordNode,
  readCapture,
  replay,
  SYNC_STEP2_CAPTURE,
} from "./structural-carry-fixture";
import { withTwoEditors } from "./two-editors";

/** The 28 original records and the real reconnect capture are required by the replay and carry
 *  rows; the reconnect retains the room's SyncStep2 and the severed connection's unsent frames. */
const RECORDS = 28;

interface DeltaOp {
  insert: unknown;
  attributes?: Record<string, unknown>;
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
  expect(files.filter((name) => name !== SYNC_STEP2_CAPTURE)).toHaveLength(RECORDS);
  // Every page whose frames the record holds, the typist among them: both pages of a
  // `T-two-header-deletes` record, where neither types, and page B alone beside an API write.
  const replayed: Record<string, unknown> = {};
  const recorded: Record<string, unknown> = {};
  for (const file of files) {
    const capture = readCapture(file);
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

test("a severed connection's never-sent local edit is replayed, but its never-sent incoming frame is not", () => {
  const seed = new Y.Doc();
  seed.getText("t").insert(0, "seed");
  const state = Y.encodeStateAsUpdate(seed);
  const vector = Y.encodeStateVector(seed);
  const own = new Y.Doc();
  const remote = new Y.Doc();
  const lost = new Y.Doc();
  for (const doc of [own, remote, lost]) Y.applyUpdate(doc, state);
  own.getText("t").insert(4, "-own");
  remote.getText("t").insert(0, "kept-");
  lost.getText("t").insert(0, "dropped-");
  const hex = (doc: Y.Doc) => Buffer.from(Y.encodeStateAsUpdate(doc, vector)).toString("hex");
  const capture: Capture = {
    document: "synthetic wire ordering",
    events: [
      { at: 3, what: "severed B's connections while its step was held" },
      { at: 6, what: "released B's incoming frames" },
    ],
    heading: "the local edit survives a sever; the queued incoming frame does not",
    pages: {
      B: {
        client: own.clientID,
        frames: [
          { at: 1, direction: "out", fate: "never sent", hex: hex(own) },
          { at: 2, direction: "in", fate: "never sent", hex: hex(lost) },
          { at: 5, direction: "in", fate: "released", hex: hex(remote), step: "step2" },
        ],
      },
    },
    seed: Buffer.from(state).toString("hex"),
    tree: { type: "doc" },
  };
  const doc = replay(capture, "B");
  expect(doc.getText("t").toString()).toBe("kept-seed-own");
  expect(doc.clientID).toBe(own.clientID);
  expect(() => replay({ ...capture, events: [] }, "B")).toThrow("not released");
  for (const item of [seed, own, remote, lost, doc]) item.destroy();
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
  const capture = readCapture(file);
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
