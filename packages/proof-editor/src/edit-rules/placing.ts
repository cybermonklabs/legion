import { Fragment, type Node as ProseMirrorNode } from "@milkdown/prose/model";
import { BLOCK_ID_ATTR, blockIdOf } from "../editor/schema/block-ids.js";
import type { Range } from "./matches.js";
import type { FoundQuote } from "./quotes.js";
import { idsIn, LISTS, withInstead } from "./removal.js";
import type { Run } from "./run.js";
import { type outsideSchema, shapeRefusal, typedBlockOf } from "./shape.js";

type Nodes = readonly ProseMirrorNode[];

const HOLDS_ANY_BLOCK: ReadonlySet<string> = new Set(["doc", "blockquote", "footnote_definition"]);

interface Around {
  readonly before: Nodes;
  readonly after: Nodes;
}

interface Placed {
  readonly next: ProseMirrorNode;
  readonly joined: boolean;
}

export type Placing =
  | { readonly is: "placed"; readonly next: ProseMirrorNode; readonly written: Nodes }
  | { readonly is: "no room" }
  | { readonly is: "misshapen"; readonly refusal: ReturnType<typeof outsideSchema> };

export function rewrites(blocks: Nodes, { type, attrs }: ProseMirrorNode): boolean {
  let times = 0;
  const count = (node: ProseMirrorNode) => {
    if (node.type === type && node.attrs[BLOCK_ID_ATTR] === attrs[BLOCK_ID_ATTR]) times++;
    if (!node.isTextblock) node.children.forEach(count);
  };
  blocks.forEach(count);
  return times === 1;
}

function withId(node: ProseMirrorNode, id: string | null): ProseMirrorNode {
  return node.type.create({ ...node.attrs, [BLOCK_ID_ATTR]: id }, node.content, node.marks);
}

function emptyParagraph({ type: { schema } }: ProseMirrorNode): ProseMirrorNode {
  return schema.nodes.paragraph.create();
}

function opensWithText(nodes: Nodes): boolean {
  return nodes[0]?.type.name === "paragraph";
}

function itemsOf(written: Nodes, item: ProseMirrorNode | undefined, itemStands: boolean): Nodes {
  let id = item === undefined || itemStands ? null : blockIdOf(item);
  return written.map((block) => {
    if (block.type.name === "list_item") return block;
    const { schema } = block.type;
    const attrs = { ...(item?.attrs ?? { spread: false }), [BLOCK_ID_ATTR]: id };
    id = null;
    const held = block.type.name === "paragraph" ? [block] : [emptyParagraph(block), block];
    return schema.nodes.list_item.create(attrs, held);
  });
}

function fitted(
  parent: ProseMirrorNode,
  written: Nodes,
  { before }: Around,
  item: ProseMirrorNode | undefined
): Nodes | undefined {
  const { name } = parent.type;
  if (HOLDS_ANY_BLOCK.has(name)) return written;
  if (LISTS.has(name)) {
    if (written.length === 1 && written[0].type === parent.type) return written[0].children;
    const id = item && blockIdOf(item);
    return itemsOf(written, item, id ? before.some((node) => idsIn(node).includes(id)) : false);
  }
  if (name === "list_item") {
    const hasText = opensWithText(before) || (before.length === 0 && opensWithText(written));
    return hasText ? written : [emptyParagraph(parent), ...written];
  }
  return typedBlockOf(parent.type) && !rewrites(written, parent) ? written : undefined;
}

function cutTo(parent: ProseMirrorNode, children: Nodes): Nodes {
  if (children.length === 0) return [];
  const lacksText = parent.type.name === "list_item" && !opensWithText(children);
  const held = lacksText ? [emptyParagraph(parent), ...children] : [...children];
  return [parent.copy(Fragment.fromArray(held))];
}

function climbed(
  run: Run,
  { from }: FoundQuote,
  written: Nodes,
  halves: Around
): Placed | Exclude<Placing, { is: "placed" }> {
  const $from = run.doc.resolve(from);
  const ancestors = Array.from({ length: $from.depth }, (_, above) => $from.depth - 1 - above);
  const item = ancestors.map((depth) => $from.node(depth)).find((node) => node.type.name === "list_item");
  let around = halves;
  for (const depth of ancestors) {
    const parent = $from.node(depth);
    const index = $from.index(depth);
    around = {
      before: [...parent.children.slice(0, index), ...around.before],
      after: [...around.after, ...parent.children.slice(index + 1)],
    };
    const blocks = fitted(parent, written, around, item);
    if (blocks !== undefined) {
      const held = [...around.before, ...blocks, ...around.after];
      const candidate = parent.copy(Fragment.fromArray(held));
      if (shapeRefusal(parent, candidate) === undefined) {
        const next =
          depth === 0 ? candidate : withInstead(run, $from.before(depth), [candidate]);
        const refusal = shapeRefusal(run.doc, next);
        if (refusal !== undefined) return { is: "misshapen", refusal };
        return { next, joined: blocks === written[0].children };
      }
    }
    around = { before: cutTo(parent, around.before), after: cutTo(parent, around.after) };
  }
  return { is: "no room" };
}

export function placeBlocks(
  run: Run,
  found: FoundQuote,
  removed: Range,
  blocks: Nodes
): Placing {
  const { block, start, from, to } = found;
  const end = start + block.content.size;
  const halvesBeside = (cut: Range): Around => ({
    before: from > start ? [block.cut(0, cut.from - start)] : [],
    after: to < end ? [block.cut(cut.to - start)] : [],
  });
  const placed = climbed(run, found, blocks, halvesBeside(found));
  if ("is" in placed) return placed;
  if (placed.joined) return { is: "placed", next: placed.next, written: blocks };
  const { before, after } = halvesBeside(removed);
  const id = blockIdOf(block);
  const isFree = before.length === 0 && after.length === 0 && !blocks.flatMap(idsIn).includes(id ?? "");
  const takesId = id !== null && isFree && block.type.name === "paragraph" && opensWithText(blocks);
  const written = takesId ? [withId(blocks[0], id), ...blocks.slice(1)] : blocks;
  const isSplit = id !== null && before.length > 0;
  const halves = {
    before,
    after: isSplit ? after.map((half) => withId(half, run.freshId())) : after,
  };
  const settled = climbed(run, found, written, halves);
  return "is" in settled ? settled : { is: "placed", next: settled.next, written };
}
