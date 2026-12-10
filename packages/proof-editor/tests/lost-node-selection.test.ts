/**
 * A page whose selected node another page removes. y-prosemirror's binding replaces the editor's
 * document with the Yjs one and restores the page's selection in the same transaction
 * (`ProsemirrorBinding._typeChanged`, `restoreRelativeSelection`). For a node selection it made a
 * `NodeSelection` at the restored place, which throws where no node starts there any more: the
 * replace was never dispatched, the editor kept the document it had, and its next write sent back
 * what the other page had removed. The patched binding selects near that place instead, and keeps
 * a node selection wherever a node starts there (`patches/y-prosemirror@1.3.7.patch`).
 */

import { describe, expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { NodeSelection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yXmlFragmentToProsemirrorJSON } from "y-prosemirror";
import * as Y from "yjs";
import { textOf } from "./progressive-build-fixture";
import {
  deleteNode,
  endOfParagraph,
  nodeAt,
  ownUpdates,
  selectNode,
  storedAsTheServerStoresIt,
  withTwoEditors,
} from "./two-editors";

/** The box each kind of item opens with. */
const KINDS = { checked: "[x] ", plain: "", unchecked: "[ ] " } as const;
type Kind = keyof typeof KINDS;

/** The relay hands the first page's delete over first, or the second's. */
const ORDERS = ["A's delete relayed first", "B's delete relayed first"] as const;

/** The node name of each element `update` inserts, and each run of text it inserts. */
function inserted(update: Uint8Array): { elements: string[]; texts: string[] } {
  const elements: string[] = [];
  const texts: string[] = [];
  for (const struct of Y.decodeUpdate(update).structs) {
    if (!(struct instanceof Y.Item)) continue;
    if (struct.content instanceof Y.ContentType && struct.content.type instanceof Y.XmlElement) {
      elements.push(struct.content.type.nodeName);
    } else if (struct.content instanceof Y.ContentString) {
      texts.push(struct.content.str);
    }
  }
  return { elements, texts };
}

/** `view`'s Yjs document read back without the binding, which repairs nothing as it reads. */
function storedDocument(view: EditorView, doc: Y.Doc): ProseMirrorNode {
  return view.state.schema.nodeFromJSON(
    yXmlFragmentToProsemirrorJSON(doc.getXmlFragment("prosemirror"))
  );
}

/** Whether `view`'s selection resolves in its own document, inside it. */
function selectionInside(view: EditorView): boolean {
  const { doc, selection } = view.state;
  return (
    selection.$anchor.doc === doc &&
    selection.$head.doc === doc &&
    selection.from >= 0 &&
    selection.to <= doc.content.size
  );
}

/** Every element of `parent` named `name`, at any depth. */
function storedNodes(parent: Y.XmlFragment, name: string): Y.XmlElement[] {
  return parent
    .toArray()
    .flatMap((child) =>
      child instanceof Y.XmlElement
        ? [...(child.nodeName === name ? [child] : []), ...storedNodes(child, name)]
        : []
    );
}

test("a page whose selected rule another page deletes takes the deletion and sends the rule nowhere", async () => {
  await withTwoEditors("Intro\n\n---\n", ({ alice, bob, bobDoc, server, sync }) => {
    selectNode(bob, nodeAt(bob.state.doc, "hr"));
    expect(bob.state.selection).toBeInstanceOf(NodeSelection);
    deleteNode(alice, nodeAt(alice.state.doc, "hr"));
    const sent = ownUpdates(bobDoc);

    expect(() => sync()).not.toThrow();
    expect(bob.state.doc.toJSON()).toEqual(storedDocument(bob, bobDoc).toJSON());
    expect(selectionInside(bob)).toBe(true);

    bob.dispatch(
      bob.state.tr.setSelection(
        TextSelection.create(bob.state.doc, endOfParagraph(bob.state.doc, 0))
      )
    );
    bob.dispatch(bob.state.tr.insertText(" KEPT"));
    sync();

    expect(textOf(server.getXmlFragment("prosemirror"))).toBe("Intro KEPT");
    expect(sent.length).toBeGreaterThan(0);
    expect(sent.flatMap((update) => inserted(update).elements)).not.toContain("hr");
    expect(storedNodes(server.getXmlFragment("prosemirror"), "hr")).toEqual([]);
  });
});

for (const kind of Object.keys(KINDS) as Kind[]) {
  for (const order of ORDERS) {
    describe(`the ${kind} item, ${order}`, () => {
      test("a page left selecting an item's rule when the merge removes the item writes back nothing it removed", async () => {
        await withTwoEditors(
          `Intro\n\n- ${KINDS[kind]}ALPHA\n\n  BRAVO\n\n  ---\n`,
          ({ alice, aliceDoc, bob, bobDoc, server, sync }) => {
            const sent = [aliceDoc, bobDoc].map(ownUpdates);
            const deletes = [
              () => deleteNode(alice, nodeAt(alice.state.doc, "paragraph", "ALPHA")),
              () => deleteNode(bob, nodeAt(bob.state.doc, "paragraph", "BRAVO")),
            ];
            for (const step of order === ORDERS[0] ? deletes : [...deletes].reverse()) step();
            // B's `deleteSelection` selects the rule after BRAVO, a selectable leaf.
            expect(bob.state.selection).toBeInstanceOf(NodeSelection);
            expect((bob.state.selection as NodeSelection).node.type.name).toBe("hr");

            expect(() => sync()).not.toThrow();
            expect(bob.state.doc.toJSON()).toEqual(storedDocument(bob, bobDoc).toJSON());

            // B's next edit is the write that would carry back what its editor kept.
            bob.dispatch(
              bob.state.tr.setSelection(
                TextSelection.create(bob.state.doc, endOfParagraph(bob.state.doc, 0))
              )
            );
            bob.dispatch(bob.state.tr.insertText(" KEPT"));
            sync();

            const fragment = server.getXmlFragment("prosemirror");
            for (const [surface, text] of Object.entries({
              alice: alice.state.doc.textContent,
              bob: bob.state.doc.textContent,
              relay: textOf(fragment),
            })) {
              const words = ["ALPHA", "BRAVO"].filter((word) => text.includes(word));
              expect({ surface, words }).toEqual({ surface, words: [] });
            }
            const updates = sent.flat().map(inserted);
            expect(updates.flatMap(({ elements }) => elements)).not.toContain("bullet_list");
            expect(updates.flatMap(({ elements }) => elements)).not.toContain("list_item");
            expect(
              updates.flatMap(({ texts }) => texts).filter((text) => text.includes("ALPHA"))
            ).toEqual([]);
            expect(bob.state.doc.toJSON()).toEqual(storedDocument(bob, bobDoc).toJSON());
          },
          { stored: storedAsTheServerStoresIt }
        );
      });
    });
  }
}

test("a page whose selected rule is deleted while a block follows it selects that block, as at main", async () => {
  await withTwoEditors("Intro\n\n---\n\nOutro\n", ({ alice, bob, bobDoc, sync }) => {
    selectNode(bob, nodeAt(bob.state.doc, "hr"));
    deleteNode(alice, nodeAt(alice.state.doc, "hr"));
    const sent = ownUpdates(bobDoc);
    sync();

    const { selection } = bob.state;
    expect(selection).toBeInstanceOf(NodeSelection);
    expect((selection as NodeSelection).node.type.name).toBe("paragraph");
    expect((selection as NodeSelection).node.textContent).toBe("Outro");
    expect(sent.flatMap((update) => inserted(update).elements)).not.toContain("hr");
  });
});

test("a page keeps its node selection when another page edits beside the node", async () => {
  await withTwoEditors("Intro\n\n---\n\nOutro\n", ({ alice, bob, sync }) => {
    selectNode(bob, nodeAt(bob.state.doc, "hr"));
    alice.dispatch(
      alice.state.tr.setSelection(
        TextSelection.create(alice.state.doc, endOfParagraph(alice.state.doc, 0))
      )
    );
    alice.dispatch(alice.state.tr.insertText(" words"));
    sync();

    expect(bob.state.doc.child(0).textContent).toBe("Intro words");
    const { selection } = bob.state;
    expect(selection).toBeInstanceOf(NodeSelection);
    expect((selection as NodeSelection).node.type.name).toBe("hr");
    expect(selection.from).toBe(nodeAt(bob.state.doc, "hr"));
  });
});
