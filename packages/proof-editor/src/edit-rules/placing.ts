import { Fragment, type Node as ProseMirrorNode } from "@milkdown/prose/model";
import { BLOCK_ID_ATTR, blockIdOf } from "../editor/schema/block-ids.js";
import { withChildren, withId } from "./copies.js";
import type { Range } from "./matches.js";
import type { Cause } from "./messages.js";
import { idsIn, LISTS } from "./removal.js";
import type { Run } from "./run.js";
import { shapeRefusal, typedBlockOf } from "./shape.js";

type Nodes = readonly ProseMirrorNode[];

const HOLDS_ANY_BLOCK: ReadonlySet<string> = new Set(["doc", "blockquote", "footnote_definition"]);

const ROWS: ReadonlySet<string> = new Set(["table_header_row", "table_row"]);

interface Around {
  readonly before: Nodes;
  readonly after: Nodes;
}

interface Placed {
  readonly is: "placed";
  readonly next: ProseMirrorNode;
  readonly joined: boolean;
  readonly shortened: ReadonlySet<ProseMirrorNode>;
}

export type Unplaced =
  | { readonly is: "no room" }
  | { readonly is: "misshapen"; readonly refusal: Cause };

export type Placing =
  | {
      readonly is: "placed";
      readonly next: ProseMirrorNode;
      readonly written: Nodes;
      readonly shortened: ReadonlySet<ProseMirrorNode>;
    }
  | Unplaced;

export function rewrites(blocks: Nodes, { type, attrs }: ProseMirrorNode): boolean {
  let times = 0;
  const count = (node: ProseMirrorNode) => {
    if (node.type === type && node.attrs[BLOCK_ID_ATTR] === attrs[BLOCK_ID_ATTR]) times++;
    if (!node.isTextblock) node.children.forEach(count);
  };
  blocks.forEach(count);
  return times === 1;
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
  ahead: Nodes,
  item: ProseMirrorNode | undefined
): Nodes | undefined {
  const { name } = parent.type;
  if (HOLDS_ANY_BLOCK.has(name)) return written;
  if (LISTS.has(name)) {
    if (written.length === 1 && written[0].type === parent.type) return written[0].children;
    const id = item && blockIdOf(item);
    return itemsOf(written, item, id ? ahead.some((node) => idsIn(node).includes(id)) : false);
  }
  if (name === "list_item") {
    const needsNone = written.length === 0 || opensWithText(ahead) || opensWithText(written);
    return needsNone ? written : [emptyParagraph(parent), ...written];
  }
  return typedBlockOf(parent.type) && !rewrites(written, parent) ? written : undefined;
}

export class Remains {
  readonly shortened = new Set<ProseMirrorNode>();

  kept(holder: ProseMirrorNode, remaining: ProseMirrorNode): ProseMirrorNode {
    if (ROWS.has(holder.type.name) && remaining.childCount < holder.childCount) {
      this.shortened.add(remaining);
    }
    return remaining;
  }

  of(holder: ProseMirrorNode, children: Nodes): Nodes {
    const { name, schema } = holder.type;
    if (children.length === 0 && name !== "table_header_row") return [];
    const lacking: ProseMirrorNode[] = [];
    if (name === "list_item" && !opensWithText(children)) lacking.push(emptyParagraph(holder));
    if (name === "table" && children[0].type.name !== "table_header_row") {
      lacking.push(this.kept(holder.child(0), schema.nodes.table_header_row.create()));
    }
    return [this.kept(holder, holder.copy(Fragment.fromArray([...lacking, ...children])))];
  }
}

export function climbed(
  run: Run,
  doc: ProseMirrorNode,
  { from, to }: Range,
  written: Nodes,
  halves: Around
): Placed | Unplaced {
  const $from = doc.resolve(from);
  const $to = doc.resolve(to);
  const shared = Math.min($from.sharedDepth(to), $from.depth - 1);
  const above = Array.from({ length: $from.depth }, (_, index) => $from.node(-1 - index));
  const item = above.find((node) => node.type.name === "list_item");
  const remains = new Remains();
  const remaining = (holder: ProseMirrorNode, children: Nodes) =>
    children.length === 0 ? [] : remains.of(holder, children);
  let { before, after } = halves;
  for (let depth = Math.max($from.depth, $to.depth) - 1; depth >= 0; depth--) {
    if (depth < $from.depth) {
      before = [...$from.node(depth).children.slice(0, $from.index(depth)), ...before];
      before = remaining($from.node(depth), before);
    }
    if (depth < $to.depth) {
      after = [...after, ...$to.node(depth).children.slice($to.index(depth) + 1)];
      after = remaining($to.node(depth), after);
    }
    if (depth > shared) continue;
    const parent = $from.node(depth);
    const ahead = before[0]?.children ?? [];
    const blocks = fitted(parent, written, ahead, item);
    if (blocks === undefined) continue;
    const held = [...ahead, ...blocks, ...(after[0]?.children ?? [])];
    if (depth === 0 && held.length === 0 && run.holdsEachBlock) held.push(emptyParagraph(doc));
    const candidate = parent.copy(Fragment.fromArray(held));
    if (shapeRefusal(parent, candidate) !== undefined) continue;
    const next =
      depth === 0
        ? candidate
        : withChildren(doc, depth === 1 ? undefined : $from.before(depth - 1), (children) => [
            ...children.slice(0, $from.index(depth - 1)),
            candidate,
            ...children.slice($from.index(depth - 1) + 1),
          ]);
    const refusal = shapeRefusal(doc, next);
    if (refusal !== undefined) return { is: "misshapen", refusal };
    const isJoined = blocks === written[0]?.children;
    return { is: "placed", next, joined: isJoined, shortened: remains.shortened };
  }
  return { is: "no room" };
}

export function placeBlocks(run: Run, match: Range, removed: Range, blocks: Nodes): Placing {
  const $from = run.doc.resolve(match.from);
  const $to = run.doc.resolve(match.to);
  const { parent: first } = $from;
  const { parent: last } = $to;
  const isOne = $from.sameParent($to);
  const halvesBeside = (cut: Range): Around => ({
    before: $from.parentOffset > 0 ? [first.cut(0, cut.from - $from.start())] : [],
    after: $to.parentOffset < last.content.size ? [last.cut(cut.to - $to.start())] : [],
  });
  const placed = climbed(run, run.doc, match, blocks, halvesBeside(match));
  if (placed.is !== "placed") return placed;
  if (placed.joined) return { ...placed, written: blocks };
  const { before, after } = halvesBeside(removed);
  const id = blockIdOf(first);
  const isSplit = isOne && before.length > 0 && after.length > 0;
  const isGone = before.length === 0 && (!isOne || after.length === 0);
  const isFree = isGone && !blocks.flatMap(idsIn).includes(id ?? "");
  const takesId = id !== null && isFree && first.type.name === "paragraph" && opensWithText(blocks);
  const written = takesId ? [withId(blocks[0], id), ...blocks.slice(1)] : blocks;
  const halves = {
    before,
    after: isSplit && id !== null ? after.map((half) => withId(half, run.freshId())) : after,
  };
  const settled = climbed(run, run.doc, match, written, halves);
  return settled.is === "placed" ? { ...settled, written } : settled;
}
