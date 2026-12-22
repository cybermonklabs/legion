/**
 * A checked list item `[ALPHA, BRAVO, ---]` whose two paragraphs two pages delete, neither seeing
 * the other's delete: the browser witness `witness L-checked-rule-only`, on real editors in a
 * room. Each page's redraw of the other's delete finds an item that no longer starts with a
 * paragraph, which y-prosemirror deletes as it redraws. Bob's redraw also throws as it restores
 * his node selection, which his provider catches. In the browser his view then keeps his old item
 * and his next write puts it back; the row writes his old document from his view.
 */

import { expect, test } from "bun:test";
import type { Node } from "@milkdown/kit/prose/model";
import { NodeSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import { blockIdOf } from "../src/editor/schema/block-ids";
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

/**
 * Runs `deliver` as a page's provider applies a frame: it catches an error a redraw throws. Bob's
 * page is the last the room hands a frame, so his redraw's error stops no other page's delivery.
 */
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

for (const relay of ["sender", "room"] as const) {
  test(`Alice deletes ALPHA and Bob BRAVO of a checked item, neither seeing the other's delete, and Bob's redraw throws: the item y-prosemirror deletes as Alice's page redraws is no deliberate delete, so Bob's old item, written back, stands on every page with its box and ALPHA, through the ${relay} relay`, async () => {
    await withRoom("Intro\n\n- [x] ALPHA\n\n  BRAVO\n\n  ---\n", { relay }, async (room) => {
      const { alice, bob } = room;
      const itemId = blockIdOf(alice.view.state.doc.child(1).child(0));
      deleteParagraph(alice.view, "ALPHA");
      deleteParagraph(bob.view, "BRAVO");
      const old = bob.view.state.doc;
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
}
