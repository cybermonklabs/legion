/**
 * A page's delete beside an ordered list, through y-prosemirror's diff (`updateYFragment`).
 * The server stores every list item labelled `•` and typed `bullet`, ordered or not, and Milkdown's
 * `syncListOrderPlugin` relabels an ordered list's items `1.` and `ordered` at a page's first
 * generic transaction. The diff of that transaction compares each child of a list item with the
 * stored one, so a nested ordered list whose labels alone differ matched neither from the left nor
 * from the right: the diff then rewrote the item's first paragraph to read the second, with the
 * second's block id, and deleted the second's element, with the words another page typed into it.
 * The list item's spec lists those attributes as derived (`derivedAttrs`), and the patched diff
 * leaves them out of its match but still writes them on the child it matches
 * (`patches/y-prosemirror@1.3.7.patch`).
 */

import { describe, expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Selection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as Y from "yjs";
import { textOf } from "./progressive-build-fixture";
import {
  deleteNode,
  type ElementReading,
  elementsAfterADelete,
  nodeAt,
  ownUpdates,
  type Room,
  storedAsTheServerStoresIt,
  withTwoEditors,
} from "./two-editors";

/** The box each kind of item opens with. */
const KINDS = { checked: "[x] ", plain: "", unchecked: "[ ] " } as const;
type Kind = keyof typeof KINDS;

/** The item alone, or between two sibling items. */
const PLACES = ["alone", "between siblings"] as const;
type Place = (typeof PLACES)[number];

/** The relay hands the first page's delete over first, or the second's. */
const ORDERS = ["A's delete relayed first", "B's delete relayed first"] as const;

const ORDERED = "1. CHARLIE **DELTA**";
const BULLET = "- CHARLIE **DELTA**";

/**
 * The document `Intro` then a list holding the item `[ALPHA, BRAVO, sublist]` of `kind`, alone or
 * between `SIBBEFORE` and `SIBAFTER`, as the witness seeds `witness-L-<kind>-ordered-list-<place>`
 * hold it.
 */
function itemSeed(kind: Kind, place: Place, sublist: string): string {
  const item = `- ${KINDS[kind]}ALPHA\n\n  BRAVO\n\n  ${sublist}`;
  return place === "alone"
    ? `Intro\n\n${item}\n`
    : `Intro\n\n- SIBBEFORE\n\n${item}\n\n- SIBAFTER\n`;
}

/** Deletes the paragraph that reads `words` as a Ctrl-click then Delete does (`deleteNode`). */
function deleteParagraph(view: EditorView, words: string): void {
  deleteNode(view, nodeAt(view.state.doc, "paragraph", words));
}

/** The label and list type of the one list item of `doc` that reads `words`. */
function itemLabel(doc: ProseMirrorNode, words: string): unknown {
  const { label, listType } = doc.nodeAt(nodeAt(doc, "list_item", words))?.attrs ?? {};
  return { label, listType };
}

/** The text of every paragraph under `parent`, in document order. */
function storedParagraphs(parent: Y.XmlFragment): string[] {
  return parent
    .toArray()
    .flatMap((child) =>
      child instanceof Y.XmlElement
        ? child.nodeName === "paragraph"
          ? [textOf(child)]
          : storedParagraphs(child)
        : []
    );
}

/** The text of every paragraph of `doc`, in document order. */
function paragraphs(doc: ProseMirrorNode): string[] {
  const found: string[] = [];
  doc.descendants((node) => {
    if (node.type.name === "paragraph") found.push(node.textContent);
  });
  return found;
}

/** The paragraphs each surface holds: both editors and the relay's document. */
function surfaces({ alice, bob, server }: Room): Record<string, string[]> {
  return {
    alice: paragraphs(alice.state.doc),
    bob: paragraphs(bob.state.doc),
    relay: storedParagraphs(server.getXmlFragment("prosemirror")),
  };
}

/** The `label` and `listType` each item of an ordered list holds in the Yjs document `seed`
 *  encodes once `updates` are applied to a copy of it. */
function orderedItemLabels(seed: Uint8Array, updates: readonly Uint8Array[]): unknown[] {
  const copy = new Y.Doc();
  try {
    Y.applyUpdate(copy, seed);
    for (const update of updates) Y.applyUpdate(copy, update);
    const labels: unknown[] = [];
    const visit = (parent: Y.XmlFragment): void => {
      for (const child of parent.toArray()) {
        if (!(child instanceof Y.XmlElement)) continue;
        if (parent instanceof Y.XmlElement && parent.nodeName === "ordered_list") {
          labels.push({
            label: child.getAttribute("label"),
            listType: child.getAttribute("listType"),
          });
        }
        visit(child);
      }
    };
    visit(copy.getXmlFragment("prosemirror"));
    return labels;
  } finally {
    copy.destroy();
  }
}

/** What page A's own update does to the seed: its elements (`elementsAfterADelete`) and the
 *  labels of its ordered list's items (`orderedItemLabels`). */
interface ADeleteRead {
  actual: ElementReading[];
  expected: ElementReading[];
  labels: unknown[];
}

/**
 * Opens the seed of `kind`, `place` and `sublist` as the server stores it, has page A delete
 * ALPHA, and reads the seed as A's own update leaves it. Nothing is relayed: the update read is
 * A's alone.
 */
async function aDeletesAlpha(kind: Kind, place: Place, sublist: string): Promise<ADeleteRead> {
  let read: ADeleteRead | undefined;
  await withTwoEditors(
    itemSeed(kind, place, sublist),
    ({ alice, aliceDoc, server }) => {
      const seed = Y.encodeStateAsUpdate(server);
      const ordered = sublist === ORDERED;
      if (ordered) {
        expect(itemLabel(alice.state.doc, "CHARLIE DELTA")).toEqual({
          label: "•",
          listType: "bullet",
        });
      }
      const updates = ownUpdates(aliceDoc);
      deleteParagraph(alice, "ALPHA");
      // The delete was the page's first generic transaction: the plugin relabelled the list with
      // it.
      if (ordered) {
        expect(itemLabel(alice.state.doc, "CHARLIE DELTA")).toEqual({
          label: "1.",
          listType: "ordered",
        });
      }
      expect(updates.length).toBeGreaterThan(0);
      read = {
        ...elementsAfterADelete(seed, "ALPHA", updates),
        labels: orderedItemLabels(seed, updates),
      };
    },
    { stored: storedAsTheServerStoresIt }
  );
  if (read === undefined) throw new Error("the room never ran");
  return read;
}

for (const kind of Object.keys(KINDS) as Kind[]) {
  for (const place of PLACES) {
    describe(`the ${kind} item ${place}`, () => {
      test("deleting an item's first paragraph beside an ordered list deletes that paragraph's element alone", async () => {
        const { actual, expected } = await aDeletesAlpha(kind, place, ORDERED);

        expect(actual).toEqual(expected);
      });

      // The labels decide no match, but the page still writes the ones `syncListOrderPlugin` gave
      // the nested items, as it writes every attribute of an element it updates.
      if (place === "alone") {
        test("a delete beside an ordered list still writes the nested items' labels, as at main", async () => {
          const { actual, expected, labels } = await aDeletesAlpha(kind, place, ORDERED);

          expect(labels).toEqual([{ label: "1.", listType: "ordered" }]);
          expect(actual).toEqual(expected);
        });

        // The binding rebuilds a changed element's node and reuses the mapped node of every other
        // one: a nested item the delete matched but left unmapped would come back from the node
        // the page held before its relabel.
        test("another page's later edit of one nested item leaves the page's labels on the others", async () => {
          await withTwoEditors(
            itemSeed(kind, place, `${ORDERED}\n  2. ECHO`),
            ({ alice, bob, sync }) => {
              deleteParagraph(alice, "ALPHA");
              sync();
              const echoEnd = nodeAt(bob.state.doc, "paragraph", "ECHO") + 1 + "ECHO".length;
              bob.dispatch(bob.state.tr.setSelection(TextSelection.create(bob.state.doc, echoEnd)));
              bob.dispatch(bob.state.tr.insertText(" KEPT"));
              sync();

              expect([
                itemLabel(alice.state.doc, "CHARLIE DELTA"),
                itemLabel(alice.state.doc, "ECHO KEPT"),
              ]).toEqual([
                { label: "1.", listType: "ordered" },
                { label: "2.", listType: "ordered" },
              ]);
            },
            { stored: storedAsTheServerStoresIt }
          );
        });
      }

      test("deleting an item's first paragraph beside a bullet list deletes that paragraph's element alone", async () => {
        const { actual, expected } = await aDeletesAlpha(kind, place, BULLET);

        expect(actual).toEqual(expected);
      });

      test("text typed into the item's second paragraph while the other page deletes the first survives", async () => {
        await withTwoEditors(
          itemSeed(kind, place, ORDERED),
          (room) => {
            const { alice, bob, sync } = room;
            deleteParagraph(alice, "ALPHA");
            const bravoEnd = nodeAt(bob.state.doc, "paragraph", "BRAVO") + 1 + "BRAVO".length;
            bob.dispatch(bob.state.tr.setSelection(TextSelection.create(bob.state.doc, bravoEnd)));
            bob.dispatch(bob.state.tr.insertText(" KEPT"));
            sync();

            for (const [surface, held] of Object.entries(surfaces(room))) {
              expect({ surface, kept: held.includes("BRAVO KEPT") }).toEqual({
                surface,
                kept: true,
              });
              const alpha = held.filter((text) => text.includes("ALPHA"));
              expect({ surface, alpha }).toEqual({ surface, alpha: [] });
            }
          },
          { stored: storedAsTheServerStoresIt }
        );
      });
    });
  }

  for (const order of ORDERS) {
    describe(`the ${kind} item, ${order}`, () => {
      test("two pages that delete the item's two paragraphs leave neither word", async () => {
        await withTwoEditors(
          itemSeed(kind, "alone", ORDERED),
          (room) => {
            const { alice, bob, sync } = room;
            if (order === ORDERS[0]) {
              deleteParagraph(alice, "ALPHA");
              deleteParagraph(bob, "BRAVO");
            } else {
              deleteParagraph(bob, "BRAVO");
              deleteParagraph(alice, "ALPHA");
            }
            sync();

            for (const [surface, held] of Object.entries(surfaces(room))) {
              const words = ["ALPHA", "BRAVO"].filter((word) =>
                held.some((text) => text.includes(word))
              );
              expect({ surface, words }).toEqual({ surface, words: [] });
            }
          },
          { stored: storedAsTheServerStoresIt }
        );
      });
    });
  }
}

/** One attribute whose value differs between two readings of a node, or a node whose type
 *  differs. */
interface Change {
  node: string;
  attribute?: string;
  becomes?: string;
}

/** What differs between `before` and `after`, which differ by node markup alone. */
function changes(before: ProseMirrorNode, after: ProseMirrorNode, found: Change[] = []): Change[] {
  if (before.type !== after.type) {
    found.push({ becomes: after.type.name, node: before.type.name });
    return found;
  }
  for (const attribute of new Set([...Object.keys(before.attrs), ...Object.keys(after.attrs)])) {
    if (JSON.stringify(before.attrs[attribute]) !== JSON.stringify(after.attrs[attribute])) {
      found.push({ attribute, node: after.type.name });
    }
  }
  if (before.childCount !== after.childCount) {
    throw new Error(
      `a ${before.type.name} went from ${before.childCount} children to ${after.childCount}`
    );
  }
  before.forEach((child, _offset, index) => {
    changes(child, after.child(index), found);
  });
  return found;
}

/** The ordered lists Milkdown's `syncListOrderPlugin` relabels, each as Markdown. */
const ORDERED_LISTS = {
  "an ordered list of one level": "1. one\n2. two\n3. three\n",
  "an ordered list of three levels": "1. one\n   1. two\n      1. three\n2. four\n",
  "an ordered list starting at 3": "3. three\n4. four\n",
  "an ordered list inside a bullet item": "- outer\n\n  1. inner one\n  2. inner two\n",
  "an ordered list of checked and unchecked tasks": "1. [x] done\n2. [ ] open\n3. [x] closed\n",
};

for (const [name, markdown] of Object.entries(ORDERED_LISTS)) {
  describe(name, () => {
    test("every attribute the list-order plugin changes is one the diff leaves out", async () => {
      await withTwoEditors(
        markdown,
        ({ alice }) => {
          const before = alice.state.doc;
          alice.dispatch(alice.state.tr.setSelection(Selection.atEnd(alice.state.doc)));
          const after = alice.state.doc;
          const found = changes(before, after);

          // The selection change was generic, so the plugin appended its relabel.
          expect(found.length).toBeGreaterThan(0);
          expect(found.filter((change) => change.becomes !== undefined)).toEqual([]);
          const { nodes } = after.type.schema;
          expect(
            found.filter(
              (change) =>
                change.attribute !== undefined &&
                !(nodes[change.node].spec.derivedAttrs ?? []).includes(change.attribute)
            )
          ).toEqual([]);
        },
        { stored: storedAsTheServerStoresIt }
      );
    });
  });
}
