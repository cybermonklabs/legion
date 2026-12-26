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

const SEEDS = [1, 2, 3, 5, 8, 13, 21, 34, 55, 89, 144, 233];

type Bound = {
  fragment: Y.XmlFragment;
  doc: ProseMirrorNode;
  mapping: ProsemirrorMapping;
  looked: Set<unknown>;
};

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
