/**
 * Main's result in the five examples of the structural carry's second case: a delete of a break
 * or letter of Bob's, the typist's, that reaches his page in one frame with the copy that Alice's
 * stale Tab writes, and a delete that reaches the room after that copy. Each row plays its example
 * in the real editors of `./two-editors.ts`, Bob's page and Alice's, with Carol as a third
 * document, and reads every page and the room once every write has gone round.
 *
 * The rows hold main's result only where the tree under test is main's, the merge base of the
 * change that adds the carry, so they run only where `PROOF_EDITOR_MERGE_BASE` names that commit,
 * as the check that lays this file over the merge base sets it. Every other tree runs its own
 * editor, which carries, so the rows skip there. The file imports only modules the merge base has.
 */

import { describe, expect, test } from "bun:test";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as Y from "yjs";
import { pressKey, typeText } from "./marks-editor";
import { placeCaret } from "./paste";
import { RELAY, withTwoEditors } from "./two-editors";

const ITEM_BCD = "- first\n- bc\\\n  d\n";
const ITEM_AB = "- first\n- a\\\n  b\n";
const FIRST = "first";

/** The pages and the room of a play, each document a page or the room holds. */
interface Played {
  readonly alice: EditorView;
  readonly bob: EditorView;
  readonly aliceDoc: Y.Doc;
  readonly bobDoc: Y.Doc;
  readonly carolDoc: Y.Doc;
  readonly server: Y.Doc;
  /** What `doc` has written of its own since the play began, each update as it wrote it. */
  writes(doc: Y.Doc): readonly Uint8Array[];
}

/** Each paragraph element of `doc`, in document order. */
function paragraphElements(doc: Y.Doc): Y.XmlElement[] {
  const found: Y.XmlElement[] = [];
  const walk = (parent: Y.XmlFragment | Y.XmlElement): void => {
    for (const child of parent.toArray()) {
      if (!(child instanceof Y.XmlElement)) continue;
      if (child.nodeName === "paragraph") found.push(child);
      else walk(child);
    }
  };
  walk(doc.getXmlFragment("prosemirror"));
  return found;
}

/** The text of `paragraph`, each inline node written `<name>` (a hard break `<hardbreak>`), marks left out. */
function textOf(paragraph: Y.XmlElement): string {
  return paragraph
    .toArray()
    .map((node) =>
      node instanceof Y.XmlText
        ? node
            .toDelta()
            .map(({ insert }: { insert: unknown }) => (typeof insert === "string" ? insert : ""))
            .join("")
        : `<${(node as Y.XmlElement).nodeName}>`
    )
    .join("");
}

/** The paragraph of `doc` other than the first item's, the one the examples write in. */
function unitElement(doc: Y.Doc): Y.XmlElement {
  const found = paragraphElements(doc).filter((paragraph) => textOf(paragraph) !== FIRST);
  if (found.length !== 1) throw new Error(`the document holds ${found.length} units`);
  return found[0];
}

/** Where the content of the unit starts and ends in `view`, and the unit as `textOf` writes it. */
function unitIn(view: EditorView): {
  readonly start: number;
  readonly end: number;
  readonly text: string;
} {
  let start = -1;
  let end = -1;
  let text = "";
  view.state.doc.descendants((node, pos) => {
    if (start >= 0) return false;
    if (node.type.name !== "paragraph" || node.textContent === FIRST) return true;
    start = pos + 1;
    end = start + node.content.size;
    node.forEach((child) => {
      text += child.isText ? child.text : `<${child.type.name}>`;
    });
    return false;
  });
  if (start < 0) throw new Error("the page holds no unit");
  return { end, start, text };
}

function caretAt(view: EditorView, pos: number): void {
  view.dom.focus();
  placeCaret(view, pos);
}

/** Deletes the token at `offset` of the unit in `view`. */
function deleteAt(view: EditorView, offset: number): void {
  const { start } = unitIn(view);
  view.dispatch(view.state.tr.delete(start + offset, start + offset + 1));
}

/** Tabs the unit in `view` with its caret at the unit's start, as a person presses the key. */
function tab(view: EditorView): void {
  caretAt(view, unitIn(view).start);
  expect(pressKey(view, "Tab").defaultPrevented).toBe(true);
}

/** Applies `updates` to `doc` in one frame, as the relay hands it what another document wrote. */
function deliver(doc: Y.Doc, updates: readonly Uint8Array[]): void {
  Y.applyUpdate(doc, Y.mergeUpdates([...updates]), RELAY);
}

/** What the room holds and `doc` lacks, in one frame, as the room's SyncStep2 answers a reconnect. */
function answer(server: Y.Doc, doc: Y.Doc): Uint8Array {
  return Y.encodeStateAsUpdate(server, Y.encodeStateVector(doc));
}

/**
 * Applies `updates` to the room's document and answers what the room relays for them: the updates
 * its own document wrote while it applied them.
 */
function throughRoom(server: Y.Doc, updates: readonly Uint8Array[]): Uint8Array[] {
  const relayed: Uint8Array[] = [];
  const keep = (update: Uint8Array): void => {
    relayed.push(update);
  };
  server.on("update", keep);
  try {
    deliver(server, updates);
  } finally {
    server.off("update", keep);
  }
  return relayed;
}

/** Hands every document what each other one holds until no document changes. */
async function settle(docs: readonly Y.Doc[]): Promise<void> {
  let last: Y.Snapshot | undefined;
  for (let round = 0; round < 20; round += 1) {
    await Promise.resolve();
    for (const from of docs) {
      for (const to of docs) if (to !== from) deliver(to, [answer(from, to)]);
    }
    const [now, ...others] = docs.map((doc) => Y.snapshot(doc));
    if (others.every((each) => Y.equalSnapshots(now, each)) && last !== undefined) {
      if (Y.equalSnapshots(now, last)) return;
    }
    last = now;
  }
  throw new Error("the pages did not settle");
}

/**
 * Opens Bob's page and Alice's on `markdown`, with Carol's document and the room's, all at the
 * seed; plays `example` on them, which hands each write on as it says; then hands every document
 * what the others hold and reads each one.
 */
async function play(
  markdown: string,
  example: (played: Played) => void
): Promise<Record<"Alice" | "Bob" | "Carol" | "the room", string[]>> {
  let read: Record<"Alice" | "Bob" | "Carol" | "the room", string[]> | undefined;
  await withTwoEditors(markdown, async ({ alice, aliceDoc, bob, bobDoc, server }) => {
    await settle([aliceDoc, bobDoc, server]);
    const carolDoc = new Y.Doc();
    try {
      deliver(carolDoc, [Y.encodeStateAsUpdate(server)]);
      const written = new Map<Y.Doc, Uint8Array[]>();
      for (const doc of [aliceDoc, bobDoc, carolDoc]) {
        const own: Uint8Array[] = [];
        written.set(doc, own);
        doc.on("update", (update: Uint8Array, origin: unknown) => {
          if (origin !== RELAY) own.push(update);
        });
      }
      const writes = (doc: Y.Doc) => [...(written.get(doc) ?? [])];
      example({ alice, aliceDoc, bob, bobDoc, carolDoc, server, writes });
      await settle([aliceDoc, bobDoc, carolDoc, server]);
      const paragraphs = (doc: Y.Doc) => paragraphElements(doc).map(textOf);
      read = {
        Alice: paragraphs(aliceDoc),
        Bob: paragraphs(bobDoc),
        Carol: paragraphs(carolDoc),
        "the room": paragraphs(server),
      };
    } finally {
      carolDoc.destroy();
    }
  });
  if (read === undefined) throw new Error("the room read nothing");
  return read;
}

/** Every page and the room reading `unit` after the first item. */
const onEveryPage = (unit: string) => ({
  Alice: [FIRST, unit],
  Bob: [FIRST, unit],
  Carol: [FIRST, unit],
  "the room": [FIRST, unit],
});

/**
 * In bc, a break and d, Bob puts a break at the start, which every page has, then deletes d and
 * the seed's break and puts a break at the end, which no other page has yet.
 */
function bobsBreaksAroundBc({ aliceDoc, bob, bobDoc, carolDoc, server, writes }: Played): void {
  const hardbreak = bob.state.schema.nodes.hardbreak;
  bob.dispatch(bob.state.tr.insert(unitIn(bob).start, hardbreak.create()));
  for (const doc of [aliceDoc, carolDoc, server]) deliver(doc, writes(bobDoc));
  const shown = writes(bobDoc).length;
  deleteAt(bob, 4);
  deleteAt(bob, 3);
  bob.dispatch(bob.state.tr.insert(unitIn(bob).start + 3, hardbreak.create()));
  expect(unitIn(bob).text).toBe("<hardbreak>bc<hardbreak>");
  expect(writes(bobDoc).length).toBeGreaterThan(shown);
}

/** In a, a break and b, Bob types `typed` after b: a break, or a break and x, or x. */
function bobTypesAfterB(bob: EditorView, typed: "a break" | "a break and x" | "x"): void {
  caretAt(bob, unitIn(bob).end);
  if (typed !== "x") {
    bob.dispatch(bob.state.tr.replaceSelectionWith(bob.state.schema.nodes.hardbreak.create()));
  }
  if (typed !== "a break") typeText(bob, "x");
}

/** Carol deletes, in her document, the child at `index` of the unit: Bob's break. */
function carolDeletesTheBreak(carolDoc: Y.Doc, index: number): void {
  const unit = unitElement(carolDoc);
  const child = unit.get(index);
  if (!(child instanceof Y.XmlElement) || child.nodeName !== "hardbreak") {
    throw new Error(`the unit's child ${index} is no hard break`);
  }
  unit.delete(index, 1);
}

describe.skipIf((process.env.PROOF_EDITOR_MERGE_BASE ?? "") === "")(
  "the second case's examples as main runs them, at the merge base `PROOF_EDITOR_MERGE_BASE` names",
  () => {
    test("in bc, a break and d, Bob puts a break at the start, which every page has, then deletes d and the seed's break and puts a break at the end; Alice deletes his first break and Tabs, and her delete and her Tab reach his page in one merged frame: every page and the room read bc, a break and d, her copy, and his first break stays deleted", async () => {
      const read = await play(ITEM_BCD, (played) => {
        const { alice, aliceDoc, bobDoc, carolDoc, server, writes } = played;
        bobsBreaksAroundBc(played);
        deleteAt(alice, 0);
        tab(alice);
        const frame = writes(aliceDoc);
        expect(frame.length).toBeGreaterThan(1);
        for (const doc of [bobDoc, carolDoc, server]) deliver(doc, frame);
      });
      expect(read).toEqual(onEveryPage("bc<hardbreak>d"));
    });

    test("in bc, a break and d, Bob puts a break at the start, which every page has, then, offline, deletes d and the seed's break and puts a break at the end; Carol deletes his first break, Alice has her delete and Tabs, and Bob's reconnect brings the delete and the Tab in one frame: every page and the room read bc, a break and d, Alice's copy, and his first break stays deleted", async () => {
      const read = await play(ITEM_BCD, (played) => {
        const { alice, aliceDoc, bobDoc, carolDoc, server, writes } = played;
        bobsBreaksAroundBc(played);
        carolDeletesTheBreak(carolDoc, 0);
        for (const doc of [aliceDoc, server]) deliver(doc, writes(carolDoc));
        tab(alice);
        deliver(server, writes(aliceDoc));
        deliver(bobDoc, [answer(server, bobDoc)]);
        deliver(server, [answer(bobDoc, server)]);
      });
      expect(read).toEqual(onEveryPage("bc<hardbreak>d"));
    });

    test("in a, a break and b, Bob types a break after b and x after it, which Carol and the room get; Carol deletes his break, and Alice, who never had his break or x, Tabs from the seed's view; the delete and the Tab reach Bob in one frame, as a catch-up batch or the room's SyncStep2: every page and the room read a, a break and b, her copy, without his break or x", async () => {
      for (const delivery of ["one catch-up batch", "one SyncStep2"] as const) {
        const read = await play(
          ITEM_AB,
          ({ alice, aliceDoc, bob, bobDoc, carolDoc, server, writes }) => {
            bobTypesAfterB(bob, "a break and x");
            expect(unitIn(bob).text).toBe("a<hardbreak>b<hardbreak>x");
            for (const doc of [carolDoc, server]) deliver(doc, writes(bobDoc));
            carolDeletesTheBreak(carolDoc, 3);
            tab(alice);
            const sent = [...writes(carolDoc), ...writes(aliceDoc)];
            deliver(server, sent);
            deliver(bobDoc, delivery === "one catch-up batch" ? sent : [answer(server, bobDoc)]);
          }
        );
        expect([delivery, read]).toEqual([delivery, onEveryPage("a<hardbreak>b")]);
      }
    });

    for (const [typed, named, index, typedRead] of [
      ["a break", "break", 3, "a<hardbreak>b<hardbreak>"],
      ["x", "letter x", 2, "a<hardbreak>bx"],
    ] as const) {
      test(`in a, a break and b, Bob types ${typed} after b, which the room relays to Carol; Alice, who never had it, Tabs from the seed's view, and her Tab reaches the room, which relays it to Bob; Carol, who has not had the Tab, deletes his ${named}, which reaches the room after the Tab: every page and the room read a, a break and b, her copy, without his ${named}`, async () => {
        const read = await play(
          ITEM_AB,
          ({ alice, aliceDoc, bob, bobDoc, carolDoc, server, writes }) => {
            bobTypesAfterB(bob, typed);
            deliver(carolDoc, throughRoom(server, writes(bobDoc)));
            const unit = unitElement(carolDoc);
            expect(textOf(unit)).toBe(typedRead);
            tab(alice);
            deliver(bobDoc, throughRoom(server, writes(aliceDoc)));
            const token = unit.get(index);
            if (token instanceof Y.XmlText) token.delete(1, 1);
            else unit.delete(index, 1);
            deliver(bobDoc, throughRoom(server, writes(carolDoc)));
          }
        );
        expect(read).toEqual(onEveryPage("a<hardbreak>b"));
      });
    }
  }
);
