/**
 * y-prosemirror's walk from a ProseMirror position to a Yjs relative position,
 * `absolutePositionToRelativePosition`, as the root `package.json` patches it
 * (`patches/y-prosemirror@1.3.7.patch`, listed in `docs/upstream.md`). On every Yjs transaction
 * the sync plugin maps the reader's selection to relative positions (`getRelativeSelection`), the
 * undo plugin maps each transaction's old selection, and on each view update while the editor has
 * focus the cursor plugin maps it too. Upstream's walk starts at the first top-level block, so a
 * head at the end of a long document (Mod+A) looked up every block before it for each character
 * another reader typed. Given a document whose top-level blocks the mapping holds, which the
 * binding keeps while it knows one (`_mappedDocNow()`), the patched walk starts at the top-level
 * block that holds the position, where the Yjs child at that index maps to that very block.
 * `tests/y-walk-equivalence.test.ts` holds the answers the editor takes with it to upstream's walk.
 *
 * Each row binds seeded random documents as y-prosemirror's sync binds one, with the mapping
 * filled in both ways the binding fills it: written from the editor's document, as a reader's
 * edit writes it (`updateYFragment`), and read from the fragment, as `_forceRerender` and a
 * remote change read it (`initProseMirrorDoc` builds the nodes as they do). Each document is
 * written twice, the second time with blocks removed, added and replaced, so that the fragment
 * holds deleted items, as a document edited for a while does.
 */

import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode, Schema } from "@milkdown/kit/prose/model";
import {
  absolutePositionToRelativePosition,
  initProseMirrorDoc,
  updateYFragment,
} from "y-prosemirror";
import * as Y from "yjs";
import { createHeadlessProof } from "../src/lib-headless.js";
import type { ProsemirrorMapping } from "../src/progressive-build";
import { seeded } from "./seeded";

/** The seeds of the random documents. A failure names its seed, which rebuilds its document. */
const SEEDS = [1, 2, 3, 5, 8, 13, 21, 34, 55, 89, 144, 233];

/**
 * A fragment, the editor's document and the mapping a binding holds for it, and each Yjs type
 * the walk has looked up in that mapping since `looked` was last cleared.
 */
type Bound = {
  fragment: Y.XmlFragment;
  doc: ProseMirrorNode;
  mapping: ProsemirrorMapping;
  looked: Set<unknown>;
};

/** Binds `doc` with a copy of `mapping` that records each Yjs type looked up in it. */
function recorded(
  fragment: Y.XmlFragment,
  doc: ProseMirrorNode,
  mapping: ProsemirrorMapping
): Bound {
  const looked = new Set<unknown>();
  const copy: ProsemirrorMapping = new Map(mapping);
  const get = copy.get.bind(copy);
  copy.get = (type) => {
    looked.add(type);
    return get(type);
  };
  return { doc, fragment, looked, mapping: copy };
}

/**
 * A maker of random top-level blocks of the editor's schema: paragraphs of text runs with marks
 * and hard breaks, empty paragraphs, headings, bullet and ordered lists nested up to three deep,
 * quotes and rules.
 */
function blockMaker(schema: Schema, below: (count: number) => number): () => ProseMirrorNode {
  const { marks, nodes } = schema;
  const markSets = [
    [],
    [marks.strong.create()],
    [marks.emphasis.create()],
    [marks.strong.create(), marks.emphasis.create()],
    [marks.inlineCode.create()],
    [marks.link.create({ href: "https://example.com/" })],
  ];
  const words = ["alpha", "beta", "gamma", "delta"];
  const inline = () => {
    const content: ProseMirrorNode[] = [];
    for (let runs = below(5); runs > 0; runs--) {
      if (below(5) === 0) content.push(nodes.hardbreak.create());
      const marked = markSets[below(markSets.length)];
      content.push(schema.text(`${words[below(words.length)]} `, marked));
    }
    return content;
  };
  const paragraph = () => nodes.paragraph.createChecked(null, inline());
  const list = (depth: number): ProseMirrorNode => {
    const type = below(2) === 0 ? nodes.bullet_list : nodes.ordered_list;
    const item = () =>
      nodes.list_item.createChecked(
        null,
        depth < 3 && below(3) === 0 ? [paragraph(), list(depth + 1)] : [paragraph()]
      );
    return type.createChecked(null, Array.from({ length: 1 + below(3) }, item));
  };
  const kinds = [
    paragraph,
    paragraph,
    () => nodes.paragraph.create(),
    () => nodes.heading.createChecked({ level: 1 + below(6) }, inline()),
    () => list(1),
    () =>
      nodes.blockquote.createChecked(null, below(2) === 0 ? [paragraph()] : [paragraph(), list(1)]),
    () => nodes.hr.create(),
  ];
  return () => kinds[below(kinds.length)]();
}

/**
 * Seed `seed`'s document, written to a fragment and then written again with a few blocks
 * removed, added and replaced: the binding as the reader's edits leave it (`written`), and the
 * fragment read back into the editor (`read`).
 */
function boundDocuments(schema: Schema, seed: number): { written: Bound; read: Bound } {
  const below = seeded(seed);
  const block = blockMaker(schema, below);
  const first = Array.from({ length: 10 + below(30) }, block);
  const second = [...first];
  for (let removed = 1 + below(3); removed > 0; removed--) second.splice(below(second.length), 1);
  for (let added = 1 + below(3); added > 0; added--)
    second.splice(below(second.length + 1), 0, block());
  second[below(second.length)] = block();
  const ydoc = new Y.Doc();
  const fragment = ydoc.getXmlFragment("prosemirror");
  const mapping: ProsemirrorMapping = new Map();
  const meta = { isOMark: new Map(), mapping };
  updateYFragment(ydoc, fragment, schema.topNodeType.createChecked(null, first), meta);
  const doc = schema.topNodeType.createChecked(null, second);
  updateYFragment(ydoc, fragment, doc, meta);
  const read = initProseMirrorDoc(fragment, schema);
  return {
    read: recorded(fragment, read.doc, read.mapping),
    written: recorded(fragment, doc, mapping),
  };
}

/** The relative position of `pos` as JSON: without `doc`, upstream's walk from the first block. */
function relative(bound: Bound, pos: number, doc?: ProseMirrorNode): string {
  const position = absolutePositionToRelativePosition(pos, bound.fragment, bound.mapping, doc);
  return JSON.stringify(Y.relativePositionToJSON(position));
}

test("every position gives the same relative position with its document as without it, looking up one top-level block at most", async () => {
  const { schema } = await createHeadlessProof();
  for (const seed of SEEDS) {
    for (const [name, bound] of Object.entries(boundDocuments(schema, seed))) {
      const blocks = bound.fragment.toArray();
      expect(bound.doc.childCount, `seed ${seed}, ${name}: the blocks bound`).toBe(blocks.length);
      const differences: string[] = [];
      for (let pos = 0; pos <= bound.doc.content.size; pos++) {
        const upstream = relative(bound, pos);
        bound.looked.clear();
        const patched = relative(bound, pos, bound.doc);
        const looked = blocks.filter((block) => bound.looked.has(block)).length;
        if (patched !== upstream || looked > 1) {
          differences.push(`${pos}: ${patched} looking up ${looked} blocks, upstream ${upstream}`);
        }
      }
      expect(differences, `seed ${seed}, ${name}`).toEqual([]);
    }
  }
});

test("a position whose Yjs block maps to no node takes upstream's walk from the first block", async () => {
  const { schema } = await createHeadlessProof();
  for (const seed of SEEDS) {
    const { read: bound } = boundDocuments(schema, seed);
    const blocks = bound.fragment.toArray();
    const unmapped = Math.floor(blocks.length / 2);
    const block = blocks[unmapped];
    if (block === undefined) throw new Error(`seed ${seed} bound no block ${unmapped}`);
    bound.mapping.delete(block);
    const start = bound.doc.resolve(0).posAtIndex(unmapped);
    // The positions whose walk starts at that block: those in it, and the one right after it.
    const differences: string[] = [];
    for (let pos = start + 1; pos <= start + bound.doc.child(unmapped).nodeSize; pos++) {
      const upstream = relative(bound, pos);
      bound.looked.clear();
      const patched = relative(bound, pos, bound.doc);
      const skipped = blocks.slice(0, unmapped).filter((at) => !bound.looked.has(at));
      if (patched !== upstream || skipped.length > 0) {
        differences.push(
          `${pos}: ${patched} skipping ${skipped.length} blocks, upstream ${upstream}`
        );
      }
    }
    expect(differences, `seed ${seed}, block ${unmapped} unmapped`).toEqual([]);
  }
});
