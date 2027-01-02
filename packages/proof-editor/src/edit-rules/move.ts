import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import { blockNoun } from "../typed-content.js";
import {
  type Anchor,
  type Boundary,
  blockBoundary,
  findAnchor,
  requireWholeBlockAt,
} from "./anchors.js";
import { withChildren } from "./copies.js";
import { admitsAfterContent, introducedBreak } from "./fits.js";
import type { AgentChange, Step } from "./messages.js";
import { quoted } from "./quoted.js";
import { blockNotFound } from "./quotes.js";
import { readAtTheEnd } from "./read-back.js";
import { idsIn, LISTS, removalRoot, removed } from "./removal.js";
import { EditRefused, type HeldBlock, invalidOp, type Run } from "./run.js";
import { outsideSchema, shapeRefusal } from "./shape.js";
import { opensWithItsFrontmatter } from "./writing.js";

interface Destination {
  readonly holder: number | undefined;
  readonly index: number;
}

interface Landing {
  readonly next: ProseMirrorNode;
  readonly before: readonly ProseMirrorNode[];
  readonly after: readonly ProseMirrorNode[];
}

function insideItself(id: string): string {
  return `move anchor lies inside the moved block: block ${quoted(id)}`;
}

function outside(sentence: string): EditRefused {
  return invalidOp("block", outsideSchema(sentence).message);
}

function covers({ node, pos }: HeldBlock, at: number | undefined): boolean {
  return at !== undefined && pos <= at && at < pos + node.nodeSize;
}

function held(run: Run, pos: number): HeldBlock {
  return { node: run.doc.nodeAt(pos) as ProseMirrorNode, pos };
}

function landed(run: Run, { node, pos }: HeldBlock, { holder, index }: Destination): Landing {
  const root = removalRoot(run, pos);
  const $root = run.doc.resolve(root);
  const without = removed(run, root);
  const shift = without.content.size - run.doc.content.size;
  const beside = $root.depth === 0 ? undefined : $root.before();
  const at = index - (beside === holder && $root.index() < index ? 1 : 0);
  const to = holder !== undefined && root < holder ? holder + shift : holder;
  const { children } = to === undefined ? without : (without.nodeAt(to) as ProseMirrorNode);
  const before = children.slice(0, at);
  const after = children.slice(at);
  if (root === pos && beside === holder && at === $root.index()) {
    return { next: run.doc, before, after };
  }
  const placed = node.type.create(node.attrs, node.content, node.marks);
  const next = withChildren(without, to, () => [...before, placed, ...after]);
  return { next, before, after };
}

function moved(run: Run, block: HeldBlock, next: ProseMirrorNode): Step {
  const refusal = shapeRefusal(run.doc, next);
  if (refusal !== undefined) throw invalidOp("block", refusal.message);
  for (const id of idsIn(block.node)) run.wrote.add(id);
  const step = run.step(next);
  if (run.request.changes.length === 1 && !opensWithItsFrontmatter(next))
    readAtTheEnd(run, "block");
  return step;
}

function asListItem(run: Run, block: HeldBlock): HeldBlock | undefined {
  const $pos = run.doc.resolve(block.pos);
  if ($pos.parent.type.name === "list_item" && run.childCount($pos.before()) === 1) {
    return held(run, $pos.before());
  }
  return block.node.type.name === "list_item" ? block : undefined;
}

function isListPart({ type: { name } }: ProseMirrorNode): boolean {
  return name === "list_item" || LISTS.has(name);
}

function listPartAround(run: Run, { from, to }: Anchor): HeldBlock | undefined {
  const $from = run.doc.resolve(from);
  const at = $from.nodeAfter;
  if (at !== null && isListPart(at) && from + at.nodeSize >= to) return { node: at, pos: from };
  let depth = $from.sharedDepth(to);
  while (depth > 0 && !isListPart($from.node(depth))) depth--;
  return depth === 0 ? undefined : { node: $from.node(depth), pos: $from.before(depth) };
}

function besideListItem(run: Run, anchor: Anchor, id: string, block: HeldBlock): Step | undefined {
  const item = asListItem(run, block);
  const part = item && listPartAround(run, anchor);
  if (item === undefined || part === undefined) return undefined;
  requireWholeBlockAt(run, part.pos);
  const $part = run.doc.resolve(part.pos);
  const isList = part.node.type.name !== "list_item";
  const list = isList ? part.pos : $part.before();
  if (covers(held(run, removalRoot(run, item.pos)), list)) {
    throw outside(`the anchor list was emptied by moving block ${quoted(id)} out of it`);
  }
  if (part.pos === item.pos) {
    throw invalidOp(
      anchor.field,
      `${insideItself(id)} is all that the list item ${quoted(idsIn(item.node)[0] ?? "")} holds, so the item moves with it`
    );
  }
  const first = isList ? 0 : $part.index();
  const past = isList ? part.node.childCount : 1;
  const index = first + (anchor.field === "after" ? past : 0);
  return moved(run, item, landed(run, item, { holder: list, index }).next);
}

function refuseToLeaveItsHolder(run: Run, id: string, { node, pos }: HeldBlock): void {
  if (node.type.isInGroup("block")) return;
  const { parent } = run.doc.resolve(pos);
  const { name } = node.type;
  if (!admitsAfterContent(parent, node)) {
    throw outside(
      `${name} ${quoted(id)} cannot stand beside the anchor's block; move its enclosing block`
    );
  }
  const noun = blockNoun(parent.type.name).replace(/^an? /, "");
  throw outside(
    `${name} ${quoted(id)} moves only with the ${noun} ${quoted(parent.attrs.blockId)} holding it; move that ${noun}`
  );
}

function boundaryOf(run: Run, anchor: Anchor): Boundary & { readonly after: boolean } {
  if (!anchor.edge) return { ...blockBoundary(run, anchor), after: anchor.field === "after" };
  const after = anchor.written === "end";
  return { holder: undefined, index: after ? run.doc.childCount : 0, after };
}

export function moveBlock(run: Run, change: AgentChange): Step {
  const { block: id } = change;
  if (!id) throw invalidOp("block");
  const anchor = findAnchor(run, change);
  const block = run.block(id);
  if (block === undefined) throw blockNotFound(run, change, "block", id);
  requireWholeBlockAt(run, block.pos);
  const end = block.pos + block.node.nodeSize;
  if (!anchor.edge && anchor.from >= block.pos && anchor.to <= end) {
    throw invalidOp(anchor.field, insideItself(id));
  }
  const besideItem = anchor.edge ? undefined : besideListItem(run, anchor, id, block);
  if (besideItem !== undefined) return besideItem;
  refuseToLeaveItsHolder(run, id, block);
  const boundary = boundaryOf(run, anchor);
  const { holder, outer, after } = boundary;
  if (holder === undefined) run.requireNoGapAt(boundary.index);
  else requireWholeBlockAt(run, holder);
  const parent = holder === undefined ? run.doc : held(run, holder).node;
  const beside = boundary.index - (after ? 1 : 0);
  const first = holder === undefined ? 0 : holder + 1;
  const besideAt = parent.children
    .slice(0, beside)
    .reduce((at, { nodeSize }) => at + nodeSize, first);
  if (besideAt === block.pos) return moved(run, block, run.doc);
  if (covers(held(run, removalRoot(run, block.pos)), besideAt)) {
    throw outside(`the anchor block was emptied by moving block ${quoted(id)} out of it`);
  }
  const landing = landed(run, block, boundary);
  const broken = introducedBreak(parent, landing.before, [block.node], landing.after);
  if (broken !== undefined) {
    throw new EditRefused({
      kind: "insert does not fit",
      op: "move",
      field: anchor.field,
      anchor: anchor.written,
      ...broken,
      ...(outer && { outer }),
    });
  }
  return moved(run, block, landing.next);
}
