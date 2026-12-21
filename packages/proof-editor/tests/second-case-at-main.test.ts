/**
 * Main's result in the five examples of the structural carry's second case: a delete of a break
 * or letter of Bob's, the typist's, that reaches his page in one frame with the copy that Alice's
 * stale Tab writes, and a delete that reaches the room after that copy; and in one example of its
 * sixth case: a letter Bob typed again where he deleted one, where Alice's copy holds the deleted
 * one and Carol's equal letter, which Alice never had, reaches his page in one frame with that
 * copy. Each row plays the steps and the delivery of the head's row for its example on Bob's real
 * editor, main's page, and reads every page and the room once every write has gone round. Where
 * the head's row writes as the binding does on a bare document, so does the row here.
 *
 * The rows hold main's result only where the tree under test is main's, the merge base of the
 * change that adds the carry. So they run only where `PROOF_EDITOR_MERGE_BASE` is set, as the check
 * that lays this file over the merge base sets it to that commit, and where the package has no
 * `src/structural-carry.ts`, the carry's module, which the merge base lacks and every tree with the
 * carry holds. Every other tree runs its own editor, which carries, so the rows skip there, with
 * the variable set or not. Besides `./ygo-answer.ts`, a model of how ygo cuts a state answer that
 * the check lays over the merge base with this file, the file imports only modules the merge base
 * has.
 */

import { describe, expect, test } from "bun:test";
import { existsSync } from "node:fs";
import type { Node, Schema } from "@milkdown/kit/prose/model";
import { EditorState, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { sinkListItem } from "@milkdown/prose/schema-list";
import { initProseMirrorDoc, updateYFragment, ySyncPluginKey } from "y-prosemirror";
import * as Y from "yjs";
import { createHeadlessProof, withBlockIds } from "../src/lib-headless";
import { pressKey, typeText } from "./marks-editor";
import { placeCaret } from "./paste";
import { RELAY, withTwoEditors } from "./two-editors";
import { cutAsYgo } from "./ygo-answer";

const ITEM_BCD = "- first\n- bc\\\n  d\n";
const ITEM_AB = "- first\n- a\\\n  b\n";
const ITEM_X = "- first\n- x\n";
const FIRST = "first";

/**
 * The room of a play: Bob's page, Alice's and Carol's documents, each an editor's page or a
 * document that writes as the binding does, as the head's row plays each, and the room's.
 */
interface Played {
  readonly bob: EditorView;
  readonly bobDoc: Y.Doc;
  /** The other editor's page: Alice's or Carol's, as `play` names; unused where neither. */
  readonly editor: EditorView;
  readonly aliceDoc: Y.Doc;
  readonly carolDoc: Y.Doc;
  readonly server: Y.Doc;
  readonly schema: Schema;
  /** What `doc` wrote of its own since the last call, each update as it wrote it. */
  take(doc: Y.Doc): Uint8Array[];
  /** Applies each of `frames` to each of `docs`, a frame at a time, as the room relays a sender's. */
  relay(frames: readonly Uint8Array[], docs: readonly Y.Doc[]): void;
  /** Each frame `relay` has applied to Bob's page, in order. */
  readonly toBob: readonly Uint8Array[];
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

/** Where the content of the unit starts and ends in `doc`, and the unit as `textOf` writes it. */
function unitIn(doc: Node): {
  readonly start: number;
  readonly end: number;
  readonly text: string;
} {
  let start = -1;
  let end = -1;
  let text = "";
  doc.descendants((node, pos) => {
    if (start >= 0) return false;
    if (node.type.name !== "paragraph" || node.textContent === FIRST) return true;
    start = pos + 1;
    end = start + node.content.size;
    node.forEach((child) => {
      text += child.isText ? child.text : `<${child.type.name}>`;
    });
    return false;
  });
  if (start < 0) throw new Error("the document holds no unit");
  return { end, start, text };
}

/** Where the text node of `view` that reads `text` starts. */
function textNode(view: EditorView, text: string): number {
  let found = -1;
  view.state.doc.descendants((node, pos) => {
    if (found < 0 && node.isText && node.text === text) found = pos;
    return found < 0;
  });
  if (found < 0) throw new Error(`no text node reads ${text}`);
  return found;
}

function caretAt(view: EditorView, pos: number): void {
  view.dom.focus();
  placeCaret(view, pos);
}

/** Deletes the token at `offset` of the unit in `view`. */
function deleteAt(view: EditorView, offset: number): void {
  const { start } = unitIn(view.state.doc);
  view.dispatch(view.state.tr.delete(start + offset, start + offset + 1));
}

/** Puts a hard break at `offset` of the unit in `view`. */
function breakAt(view: EditorView, offset: number): void {
  const { start } = unitIn(view.state.doc);
  view.dispatch(view.state.tr.insert(start + offset, view.state.schema.nodes.hardbreak.create()));
}

/** Tabs the unit in `view` with its caret at the unit's start, as a person presses the key. */
function presses(view: EditorView): void {
  caretAt(view, unitIn(view.state.doc).start);
  expect(pressKey(view, "Tab").defaultPrevented).toBe(true);
}

/**
 * Writes `change` of `doc` as the binding writes a ProseMirror transaction, after the block-id
 * plugin has given a block a command made without one its id.
 */
function writeAsBinding(doc: Y.Doc, schema: Schema, change: (state: EditorState) => Node): void {
  const fragment = doc.getXmlFragment("prosemirror");
  const { doc: current, meta } = initProseMirrorDoc(fragment, schema);
  const next = withBlockIds(change(EditorState.create({ doc: current, schema })));
  doc.transact(() => updateYFragment(doc, fragment, next, meta), ySyncPluginKey);
}

/** Tabs the unit of `doc`, written as the binding writes it, with the caret at the unit's start. */
function tabs(doc: Y.Doc, schema: Schema): void {
  writeAsBinding(doc, schema, (state) => {
    const caret = TextSelection.create(state.doc, unitIn(state.doc).start);
    let written: Node | undefined;
    sinkListItem(schema.nodes.list_item)(state.apply(state.tr.setSelection(caret)), (tr) => {
      written = tr.doc;
    });
    if (written === undefined) throw new Error("the Tab did not apply");
    return written;
  });
}

/** Writes `edit` into `doc` straight through Yjs, as the binding's origin does. */
function writeRaw(doc: Y.Doc, edit: () => void): void {
  doc.transact(edit, ySyncPluginKey);
}

/** A hard break, written straight through Yjs with the attributes the binding gives one. */
function rawBreak(): Y.XmlElement {
  const hardbreak = new Y.XmlElement("hardbreak");
  hardbreak.setAttribute("isInline", false as unknown as string);
  return hardbreak;
}

/** What the room holds and `doc` lacks, in one frame, as the room's SyncStep2 answers a reconnect. */
function answer(server: Y.Doc, doc: Y.Doc): Uint8Array {
  return Y.encodeStateAsUpdate(server, Y.encodeStateVector(doc));
}

/** What the room's own document writes while it applies `frame`: what it relays of that frame. */
function throughRoom(server: Y.Doc, frame: Uint8Array): Uint8Array[] {
  const written: Uint8Array[] = [];
  const keep = (update: Uint8Array): void => {
    written.push(update);
  };
  server.on("update", keep);
  try {
    Y.applyUpdate(server, frame, RELAY);
  } finally {
    server.off("update", keep);
  }
  return written;
}

/** Whether `frame` deletes the item `id`, and whether it writes a struct of `client`. */
function holds(frame: Uint8Array, id: Y.ID, client: number): [boolean, boolean] {
  const { ds, structs } = Y.decodeUpdate(frame);
  return [Y.isDeleted(ds, id), structs.some((struct) => struct.id.client === client)];
}

/** Hands every document what each other one holds until no document changes. */
async function settle(docs: readonly Y.Doc[]): Promise<void> {
  let last: Y.Snapshot | undefined;
  for (let round = 0; round < 20; round += 1) {
    await Promise.resolve();
    for (const from of docs) {
      for (const to of docs) if (to !== from) Y.applyUpdate(to, answer(from, to), RELAY);
    }
    const [now, ...others] = docs.map((doc) => Y.snapshot(doc));
    if (others.every((each) => Y.equalSnapshots(now, each)) && last !== undefined) {
      if (Y.equalSnapshots(now, last)) return;
    }
    last = now;
  }
  throw new Error("the pages did not settle");
}

type Reads = Record<"Alice" | "Bob" | "Carol" | "the room", string[]>;

/**
 * Opens two editors on `markdown`, Bob's page and another, which plays `editor`, with a document
 * for each of Alice and Carol whom no editor plays and the room's, all at the seed; plays
 * `example` on them, which hands each write on as it says; then hands every document what the
 * others hold and reads each one.
 */
async function play(
  markdown: string,
  editor: "Alice" | "Carol" | "neither",
  example: (played: Played) => void
): Promise<Reads> {
  let read: Reads | undefined;
  const { schema } = await createHeadlessProof();
  await withTwoEditors(
    markdown,
    async ({ alice: other, aliceDoc: otherDoc, bob, bobDoc, server }) => {
      await settle([otherDoc, bobDoc, server]);
      const bare = [new Y.Doc(), new Y.Doc()];
      try {
        for (const doc of bare) Y.applyUpdate(doc, Y.encodeStateAsUpdate(server), RELAY);
        const aliceDoc = editor === "Alice" ? otherDoc : bare[0];
        const carolDoc = editor === "Carol" ? otherDoc : bare[1];
        const written = new Map<Y.Doc, Uint8Array[]>();
        for (const doc of [aliceDoc, bobDoc, carolDoc]) {
          written.set(doc, []);
          doc.on("update", (update: Uint8Array, origin: unknown) => {
            if (origin !== RELAY) written.get(doc)?.push(update);
          });
        }
        const toBob: Uint8Array[] = [];
        example({
          aliceDoc,
          bob,
          bobDoc,
          carolDoc,
          editor: other,
          relay: (frames, docs) => {
            for (const frame of frames) {
              for (const doc of docs) {
                if (doc === bobDoc) toBob.push(frame);
                Y.applyUpdate(doc, frame, RELAY);
              }
            }
          },
          schema,
          server,
          take: (doc) => written.get(doc)?.splice(0) ?? [],
          toBob,
        });
        await settle([aliceDoc, bobDoc, carolDoc, server]);
        const paragraphs = (doc: Y.Doc) => paragraphElements(doc).map(textOf);
        read = {
          Alice: paragraphs(aliceDoc),
          Bob: paragraphs(bobDoc),
          Carol: paragraphs(carolDoc),
          "the room": paragraphs(server),
        };
      } finally {
        for (const doc of bare) doc.destroy();
      }
    }
  );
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
 * The head's row's steps in bc, a break and d: Bob puts a break at the start, which the room
 * relays to every page, then deletes d and the seed's break and puts a break at the end. Answers
 * the item of his first break.
 */
function bobsBreaksAroundBc({
  aliceDoc,
  bob,
  bobDoc,
  carolDoc,
  relay,
  server,
  take,
}: Played): Y.ID {
  breakAt(bob, 0);
  relay(take(bobDoc), [server, aliceDoc, carolDoc]);
  const first = unitElement(bobDoc).get(0);
  if (!(first instanceof Y.XmlElement) || first._item === null) throw new Error("no break of his");
  deleteAt(bob, 4);
  deleteAt(bob, 3);
  breakAt(bob, 3);
  expect(unitIn(bob.state.doc).text).toBe("<hardbreak>bc<hardbreak>");
  return first._item.id;
}

const atMergeBase =
  (process.env.PROOF_EDITOR_MERGE_BASE ?? "") !== "" &&
  !existsSync(new URL("../src/structural-carry.ts", import.meta.url));

describe.skipIf(!atMergeBase)(
  "the second case's examples as main runs them, at the merge base `PROOF_EDITOR_MERGE_BASE` names",
  () => {
    test("in bc, a break and d, Bob puts a break at the start, which every page has, then deletes d and the seed's break and puts a break at the end; Alice deletes his first break and Tabs; his edits reach the room first, a frame each, then her delete and her Tab reach his page in one merged frame, which holds both: every page and the room read bc, a break and d, her copy, and his first break stays deleted", async () => {
      const read = await play(ITEM_BCD, "Alice", (played) => {
        const { aliceDoc, bobDoc, carolDoc, editor: alice, relay, server, take, toBob } = played;
        const firstBreak = bobsBreaksAroundBc(played);
        deleteAt(alice, 0);
        presses(alice);
        relay(take(bobDoc), [server, aliceDoc, carolDoc]);
        const sent = toBob.length;
        relay([Y.mergeUpdates(take(aliceDoc))], [server, carolDoc, bobDoc]);
        expect(
          toBob.slice(sent).map((frame) => holds(frame, firstBreak, aliceDoc.clientID))
        ).toEqual([[true, true]]);
      });
      expect(read).toEqual(onEveryPage("bc<hardbreak>d"));
    });

    test("in bc, a break and d, Bob puts a break at the start, which every page has, then, offline, deletes d and the seed's break and puts a break at the end; Carol deletes his first break, which the room relays to Alice, and Alice Tabs; Bob's reconnect gets the room's state answer as ygo cuts it, with no marker, each message read alone, and the room gets what he wrote offline: every page and the room read bc, a break and d, Alice's copy, and his first break stays deleted", async () => {
      const read = await play(ITEM_BCD, "Alice", (played) => {
        const { aliceDoc, bobDoc, carolDoc, editor: alice, relay, schema, server, take } = played;
        bobsBreaksAroundBc(played);
        writeAsBinding(carolDoc, schema, (state) => {
          const { start } = unitIn(state.doc);
          return state.tr.delete(start, start + 1).doc;
        });
        relay(take(carolDoc), [server, aliceDoc]);
        presses(alice);
        relay(take(aliceDoc), [server, carolDoc]);
        take(bobDoc);
        relay(cutAsYgo(server, answer(server, bobDoc), bobDoc), [bobDoc]);
        relay([answer(bobDoc, server)], [server, aliceDoc, carolDoc]);
      });
      expect(read).toEqual(onEveryPage("bc<hardbreak>d"));
    });

    /**
     * Plays the example where Bob writes his break and x after b and Carol deletes his break,
     * with her delete and Alice's Tab reaching Bob in one frame as `delivery` says, and answers
     * what every page and the room read.
     */
    const deletedBreak = (delivery: "one catch-up batch" | "one SyncStep2") =>
      play(ITEM_AB, "neither", (played) => {
        const { aliceDoc, bobDoc, carolDoc, relay, schema, server, take, toBob } = played;
        writeRaw(bobDoc, () => {
          const unit = unitElement(bobDoc);
          unit.insert(unit.length, [rawBreak(), new Y.XmlText("x")]);
        });
        const his = unitElement(bobDoc).get(3);
        if (!(his instanceof Y.XmlElement) || his._item === null) throw new Error("no break");
        const hisBreak = his._item.id;
        relay(take(bobDoc), [carolDoc, server]);
        writeRaw(carolDoc, () => {
          const unit = unitElement(carolDoc);
          const token = unit.get(3);
          if (!(token instanceof Y.XmlElement) || token.nodeName !== "hardbreak") {
            throw new Error("Bob's break is not where he wrote it");
          }
          unit.delete(3, 1);
        });
        const deleted = take(carolDoc);
        tabs(aliceDoc, schema);
        const tabbed = take(aliceDoc);
        const sent = toBob.length;
        if (delivery === "one catch-up batch") {
          relay([Y.mergeUpdates([...deleted, ...tabbed])], [bobDoc]);
        } else {
          relay([...deleted, ...tabbed], [server]);
          relay([answer(server, bobDoc)], [bobDoc]);
        }
        expect(toBob.slice(sent).map((frame) => holds(frame, hisBreak, aliceDoc.clientID))).toEqual(
          [[true, true]]
        );
      });

    test("in a, a break and b, Bob writes his break and x after b, which Carol and the room get; Carol deletes his break, and Alice, who never had his break or x, Tabs from the seed's view; the delete and the Tab reach Bob in one catch-up batch, which holds both: every page and the room read a, a break and b, her copy, without his break or x", async () => {
      expect(await deletedBreak("one catch-up batch")).toEqual(onEveryPage("a<hardbreak>b"));
    });

    test("in a, a break and b, Bob writes his break and x after b, which Carol and the room get; Carol deletes his break, and Alice, who never had his break or x, Tabs from the seed's view; the delete and the Tab reach Bob in the room's SyncStep2, which holds both: every page and the room read a, a break and b, her copy, without his break or x", async () => {
      expect(await deletedBreak("one SyncStep2")).toEqual(onEveryPage("a<hardbreak>b"));
    });

    for (const [typed, named] of [
      ["a break", "break"],
      ["x", "letter x"],
    ] as const) {
      test(`in a, a break and b, Bob types ${typed} after b, which the room relays to Carol; Alice, who never had it, Tabs from the seed's view, and the room relays her Tab to Carol and Bob after Carol has deleted his ${named}; her delete reaches the room after the Tab: every page and the room read a, a break and b, her copy, without his ${named}`, async () => {
        const read = await play(ITEM_AB, "Carol", (played) => {
          const {
            aliceDoc,
            bob,
            bobDoc,
            carolDoc,
            editor: carol,
            relay,
            schema,
            server,
            take,
          } = played;
          caretAt(bob, textNode(bob, "b") + 1);
          if (typed === "a break") {
            bob.dispatch(
              bob.state.tr.replaceSelectionWith(bob.state.schema.nodes.hardbreak.create())
            );
          } else typeText(bob, "x");
          for (const frame of take(bobDoc)) relay(throughRoom(server, frame), [carolDoc]);
          const at = typed === "a break" ? textNode(carol, "b") + 1 : textNode(carol, "x");
          tabs(aliceDoc, schema);
          const tabbed = take(aliceDoc).flatMap((frame) => throughRoom(server, frame));
          carol.dispatch(carol.state.tr.delete(at, at + 1));
          relay(tabbed, [carolDoc, bobDoc]);
          for (const frame of take(carolDoc)) relay(throughRoom(server, frame), [bobDoc]);
          relay([answer(server, aliceDoc)], [aliceDoc]);
        });
        expect(read).toEqual(onEveryPage("a<hardbreak>b"));
      });
    }
  }
);

describe.skipIf(!atMergeBase)(
  "the sixth case's example as main runs it, at the merge base `PROOF_EDITOR_MERGE_BASE` names",
  () => {
    /**
     * Plays the sixth case's example, with Bob's edits and Alice's Tab reaching Carol as
     * `delivery` says, and answers what every page and the room read.
     */
    const sixthCase = (delivery: "his edits, then the Tab" | "both in one frame") =>
      play(ITEM_X, "neither", (played) => {
        const { aliceDoc, bob, bobDoc, carolDoc, relay, schema, server, take } = played;
        // Yjs orders inserts after the same item by client, the lower first: Carol's c before
        // Bob's b.
        carolDoc.clientID = 1;
        const carolTypes = (letter: string, before?: string) =>
          writeAsBinding(carolDoc, schema, (state) => {
            const { end, start, text } = unitIn(state.doc);
            const at = before === undefined ? end : start + text.indexOf(before);
            return state.tr.insertText(letter, at).doc;
          });
        carolTypes("b");
        relay(take(carolDoc), [server, aliceDoc, bobDoc]);
        deleteAt(bob, 1);
        const { end } = unitIn(bob.state.doc);
        const strong = bob.state.schema.text("b", [bob.state.schema.marks.strong.create()]);
        bob.dispatch(bob.state.tr.insert(end, strong));
        const edits = take(bobDoc);
        relay(edits, [server]);
        carolTypes("c");
        relay(take(carolDoc), [server, aliceDoc, bobDoc]);
        expect(unitIn(bob.state.doc).text).toBe("xcb");
        tabs(aliceDoc, schema);
        const tabbed = take(aliceDoc);
        carolTypes("b", "c");
        const secondB = take(carolDoc);
        relay([...secondB, ...tabbed], [server]);
        relay([Y.mergeUpdates([...secondB, ...tabbed])], [bobDoc]);
        if (delivery === "both in one frame") {
          relay([Y.mergeUpdates([...edits, ...tabbed])], [carolDoc]);
        } else relay([...edits, ...tabbed], [carolDoc]);
      });

    test("in x, Carol types b after x, which every page has; Bob deletes it, which only the room gets, and types b again at its place, strong; Carol, unseen, types c at the end, which Yjs orders before his b, and Alice, who has the c and none of his edits, Tabs; Carol, who has not had the Tab, types a second b before her c, which Alice never has; her b and the Tab reach Bob in one frame, and his edits, then the Tab, reach Carol a frame each: every page and the room read x, b and c, Alice's copy, without his b or Carol's second b", async () => {
      expect(await sixthCase("his edits, then the Tab")).toEqual(onEveryPage("xbc"));
    });

    test("in x, Carol types b after x, which every page has; Bob deletes it, which only the room gets, and types b again at its place, strong; Carol, unseen, types c at the end, which Yjs orders before his b, and Alice, who has the c and none of his edits, Tabs; Carol, who has not had the Tab, types a second b before her c, which Alice never has; her b and the Tab reach Bob in one frame, and his edits and the Tab reach Carol in one frame: every page and the room read x, b and c, Alice's copy, without his b or Carol's second b", async () => {
      expect(await sixthCase("both in one frame")).toEqual(onEveryPage("xbc"));
    });
  }
);
