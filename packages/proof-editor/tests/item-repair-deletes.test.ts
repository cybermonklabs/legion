/**
 * The writes the editor makes as it draws a change, rather than as the person edits, which the
 * log of deliberate deletes reads as another writer's, on real editors in a room.
 *
 * A checked list item `[ALPHA, BRAVO, ---]` whose two paragraphs two pages delete, neither seeing
 * the other's delete, is the browser witness `witness L-checked-rule-only`. A page that draws both
 * deletes finds an item that no longer starts with a paragraph, which y-prosemirror deletes as it
 * draws it: the binding's redraw, once the page has adopted its document, or the progressive
 * build's drawing before that. Where a page's redraw throws as it restores a node selection, its
 * provider catches the error; in the browser that page's view then keeps its old item and its next
 * write puts it back, which those rows play by writing the page's old document from its view.
 *
 * Two letters typed into one empty paragraph by two pages that do not see each other stand in two
 * texts, and the binding's redraw on the page whose text stands second moves its letter into the
 * first text and deletes its own, in transactions with no origin.
 */

import { expect, test } from "bun:test";
import type { Node } from "@milkdown/kit/prose/model";
import { EditorState, NodeSelection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import { blockIdOf } from "../src/editor/schema/block-ids";
import { createHeadlessProof } from "../src/lib-headless";
import { endOfTask } from "../src/progressive-build";
import { structuralCarryOf } from "../src/structural-carry-plugin";
import { nodeById, textblockId } from "./carry-documents";
import { type Room, withRoom } from "./carry-test-room";
import { press } from "./marks-editor";

/** `view` deletes the paragraph reading `text` as the witness's producer does: Ctrl-click, then Delete. */
function deleteParagraph(view: EditorView, text: string): void {
  const { pos } = nodeById(view.state.doc, textblockId(view.state.doc, text));
  view.dispatch(
    view.state.tr.setSelection(NodeSelection.create(view.state.doc, pos)).setMeta("pointer", true)
  );
  expect(press(view, "Delete", { keyCode: 46 })).toBe(true);
}

/** `view` deletes the paragraph reading `text` by its range, which leaves no node selection. */
function deleteParagraphRange(view: EditorView, text: string): void {
  const { node, pos } = nodeById(view.state.doc, textblockId(view.state.doc, text));
  view.dispatch(view.state.tr.delete(pos, pos + node.nodeSize));
}

/** Runs `deliver` as a page's provider applies a frame: it catches an error a redraw throws. */
function asTheProvider(deliver: () => void): void {
  try {
    deliver();
  } catch {}
}

/**
 * Relays what each page writes for ten rounds of the pages' microtasks and tasks, each delivery
 * as its provider makes it: the room's own `settle` stops at the first error a redraw throws.
 */
async function settle(room: Room): Promise<void> {
  for (let round = 0; round < 10; round += 1) {
    await endOfTask();
    asTheProvider(() => room.sync());
  }
}

/** Each list item of `doc`: whether it is checked, and its text. */
function items(doc: Node): { checked: unknown; text: string }[] {
  const found: { checked: unknown; text: string }[] = [];
  doc.descendants((node) => {
    if (node.type.name === "list_item")
      found.push({ checked: node.attrs.checked, text: node.textContent });
  });
  return found;
}

/** Enough paragraphs after the item for the build of the document to take several batches. */
const PARAGRAPHS = Array.from({ length: 40 }, (_, index) => `Paragraph ${index}.`).join("\n\n");

/** `Intro`, then a list item whose one paragraph holds no text, so no Yjs text stands in it yet. */
async function emptyItem(): Promise<Node> {
  const parsed = (await createHeadlessProof()).parseMarkdown("Intro\n\n- x\n");
  let at = -1;
  parsed.descendants((node, pos) => {
    if (node.text === "x") at = pos;
  });
  return EditorState.create({ doc: parsed }).tr.delete(at, at + 1).doc;
}

for (const relay of ["sender", "room"] as const) {
  test(`Alice deletes ALPHA and Bob BRAVO of a checked item, neither seeing the other's delete, and Bob's redraw throws: the item y-prosemirror deletes as Alice's page redraws is no deliberate delete, so Bob's old item, written back, stands on every page with its box and ALPHA, through the ${relay} relay`, async () => {
    await withRoom("Intro\n\n- [x] ALPHA\n\n  BRAVO\n\n  ---\n", { relay }, async (room) => {
      const { alice, bob } = room;
      const itemId = blockIdOf(alice.view.state.doc.child(1).child(0));
      deleteParagraph(alice.view, "ALPHA");
      deleteParagraph(bob.view, "BRAVO");
      const old = bob.view.state.doc;
      // Bob's redraw of Alice's delete throws; he is the last page the room hands a frame, so
      // that stops no other page's delivery.
      asTheProvider(() => room.send(alice));
      asTheProvider(() => room.send(bob));
      // Alice's redraw of Bob's delete found the item without its leading paragraph and deleted it.
      expect(items(alice.view.state.doc)).toEqual([]);
      expect(itemId).not.toBeNull();
      const logged = structuralCarryOf(alice.view)?.log.element(itemId ?? "");
      await settle(room);
      bob.view.dispatch(
        bob.view.state.tr.replaceWith(0, bob.view.state.doc.content.size, old.content)
      );
      await settle(room);
      const server = yXmlFragmentToProseMirrorRootNode(
        room.server.getXmlFragment("prosemirror"),
        alice.view.state.schema
      );
      for (const doc of [alice.view.state.doc, bob.view.state.doc, server]) {
        expect(items(doc)).toEqual([{ checked: true, text: "ALPHA" }]);
      }
      expect(logged).toBeUndefined();
    });
  });

  test(`Bob's page, held between two batches of its build, draws Alice's delete of ALPHA and Carol's of BRAVO of a checked item, neither seeing the other's delete: the item the build deletes as it draws them is no deliberate delete, so Carol's old item, written back, stands on every page with its box and ALPHA, through the ${relay} relay`, async () => {
    const { promise: released, resolve: release } = Promise.withResolvers<void>();
    const betweenBatches = async (batchesDone: number): Promise<void> => {
      if (batchesDone === 1) await released;
    };
    await withRoom(
      `Intro\n\n- [x] ALPHA\n\n  BRAVO\n\n  ---\n\n${PARAGRAPHS}\n`,
      { bob: { betweenBatches }, carol: true, relay },
      async (room) => {
        const { alice, bob, carol } = room;
        if (carol === undefined) throw new Error("the room opened no page for Carol");
        await endOfTask();
        const itemId = blockIdOf(alice.view.state.doc.child(1).child(0));
        deleteParagraphRange(alice.view, "ALPHA");
        deleteParagraphRange(carol.view, "BRAVO");
        const old = carol.view.state.doc;
        asTheProvider(() => room.send(alice));
        asTheProvider(() => room.send(carol));
        // Bob's build, still held, drew the item without its leading paragraph and deleted it.
        expect(bob.handle).toBeUndefined();
        expect(items(bob.view.state.doc)).toEqual([]);
        expect(itemId).not.toBeNull();
        const logged = structuralCarryOf(bob.view)?.log.element(itemId ?? "");
        await settle(room);
        carol.view.dispatch(
          carol.view.state.tr.replaceWith(0, carol.view.state.doc.content.size, old.content)
        );
        await settle(room);
        release();
        await bob.bound;
        await settle(room);
        const server = yXmlFragmentToProseMirrorRootNode(
          room.server.getXmlFragment("prosemirror"),
          alice.view.state.schema
        );
        for (const doc of [
          alice.view.state.doc,
          bob.view.state.doc,
          carol.view.state.doc,
          server,
        ]) {
          expect(items(doc)).toEqual([{ checked: true, text: "ALPHA" }]);
        }
        expect(logged).toBeUndefined();
      }
    );
  });

  test(`Alice and Bob each type a letter into one empty paragraph of a list item, neither seeing the other's, and Bob's text stands first: the letter y-prosemirror moves out of Alice's own text as her page redraws Bob's is no deliberate delete, so her log holds no entry and ba stands on every page, through the ${relay} relay`, async () => {
    // Concurrent texts at one place stand in the order of their writers' client ids, lowest
    // first, so Bob's text comes before Alice's, and her redraw moves her letter into his.
    const clients = { alice: 4, bob: 3, carol: 2 };
    await withRoom(await emptyItem(), { clients, relay }, async (room) => {
      const { alice, bob } = room;
      const paragraphId = blockIdOf(alice.view.state.doc.child(1).child(0).child(0)) ?? "";
      for (const [page, letter] of [
        [alice, "a"],
        [bob, "b"],
      ] as const) {
        const { doc } = page.view.state;
        const caret = TextSelection.create(doc, nodeById(doc, paragraphId).pos + 1);
        page.view.dispatch(page.view.state.tr.setSelection(caret).insertText(letter));
      }
      asTheProvider(() => room.send(alice));
      asTheProvider(() => room.send(bob));
      await settle(room);
      const server = yXmlFragmentToProseMirrorRootNode(
        room.server.getXmlFragment("prosemirror"),
        alice.view.state.schema
      );
      for (const doc of [alice.view.state.doc, bob.view.state.doc, server]) {
        expect(items(doc)).toEqual([{ checked: null, text: "ba" }]);
      }
      expect(structuralCarryOf(alice.view)?.log.characters(paragraphId)).toEqual([]);
    });
  });
}
