/**
 * The parts of the structural carry's write (./structural-carry-plugin.ts): the work of a plan,
 * its runs anchored to the targets the plan resolved and its content built as ProseMirror nodes,
 * and the editor transactions that write that work, each of which finds its block again by id on
 * the state the parts before it left.
 */

import type { Attrs, Mark, Node as ProseMirrorNode, Schema } from "@milkdown/kit/prose/model";
import { type EditorState, TextSelection, type Transaction } from "@milkdown/kit/prose/state";
import * as Y from "yjs";
import { BLOCK_ID_ATTR, blockIdOf } from "./editor/schema/block-ids";
import type { ItemId } from "./item-ranges";
import { type EditPart, PartTargetGone } from "./shared-undo";
import type { AttributeCarry, CarriedNode, CarryPlan, Marks } from "./structural-carry-types";

/** The ProseMirror meta of a carry's inserts, which the row hold (./block-edit-hold.ts) reads. */
export const STRUCTURAL_CARRY_TR_META = "proof-editor:structural-carry";

/** A place in a target textblock: after the character or inline node with this id, or its start. */
type Anchor = ItemId | null;

/** A lost run, anchored to the target as it stood when the plan was made. */
interface AnchoredRun {
  /** Undefined where the planned offset found no content in the target; the offset is used. */
  readonly anchor: Anchor | undefined;
  readonly offset: number;
  readonly nodes: readonly ProseMirrorNode[];
}

interface AnchoredUnit {
  readonly targetBlockId: string;
  readonly runs: readonly AnchoredRun[];
}

/** Where the page's caret stood just before a remote transaction: its textblock and offset. */
export interface Caret {
  readonly blockId: string;
  readonly offset: number;
}

/** Blocks to insert as `parentBlockId`'s children at `index`, as `BlockCarry` places them. */
interface PlacedBlocks {
  readonly parentBlockId: string;
  readonly index: number;
  readonly nodes: readonly ProseMirrorNode[];
}

/** What the carry writes through `view.dispatch`. */
export interface CarryWork {
  readonly units: readonly AnchoredUnit[];
  readonly attributes: readonly AttributeCarry[];
  readonly blocks: readonly PlacedBlocks[];
  readonly caret: Caret | undefined;
}

/** Whether `work` writes anything: a run, an attribute value or a block. */
export function holdsWork(work: CarryWork): boolean {
  return work.units.length + work.attributes.length + work.blocks.length > 0;
}

/**
 * The work of `plan`, its runs anchored to the targets the plan resolved, as they stand now, and
 * its content built as ProseMirror nodes of `schema`.
 */
export function workOf(plan: CarryPlan, caret: Caret | undefined, schema: Schema): CarryWork {
  return {
    attributes: plan.attributes,
    blocks: plan.blocks.map(({ index, nodes, parentBlockId }) => ({
      index,
      nodes: nodesOf(schema, nodes),
      parentBlockId,
    })),
    caret,
    units: plan.units.map(({ runs, target, targetBlockId }) => ({
      runs: runs.map(({ content, offset }) => ({
        anchor: anchorAt(target, offset),
        nodes: nodesOf(schema, content),
        offset,
      })),
      targetBlockId,
    })),
  };
}

/** `works` written as one, in their order, with the caret of the last that holds one. */
export function joined(works: readonly CarryWork[]): CarryWork {
  const units: AnchoredUnit[] = [];
  const attributes: AttributeCarry[] = [];
  const blocks: PlacedBlocks[] = [];
  let caret: Caret | undefined;
  for (const work of works) {
    units.push(...work.units);
    attributes.push(...work.attributes);
    blocks.push(...work.blocks);
    caret = work.caret ?? caret;
  }
  return { attributes, blocks, caret, units };
}

/**
 * The parts that write `work` on `current`, the editor's state: each run at its anchor, read from
 * `ydoc`, in the textblock with its target's block id, each attribute value, and each block at its
 * index in its parent; with the caret after a run it stood in. Also the work whose target
 * `current` does not hold, which takes no part.
 */
export function partsOf(
  current: EditorState,
  ydoc: Y.Doc,
  work: CarryWork
): { parts: EditPart[]; missing: CarryWork } {
  const missing: {
    units: AnchoredUnit[];
    attributes: AttributeCarry[];
    blocks: PlacedBlocks[];
    caret: undefined;
  } = { attributes: [], blocks: [], caret: undefined, units: [] };
  const parts: EditPart[] = [];
  const wanted = new Set<string>();
  for (const { targetBlockId } of work.units) wanted.add(targetBlockId);
  for (const { blockId } of work.attributes) wanted.add(blockId);
  for (const { parentBlockId } of work.blocks) wanted.add(parentBlockId);
  if (wanted.size === 0) return { missing, parts };
  const found = blocksById(current.doc, wanted);
  // Each part finds its block again by id on the state the parts before it left, since a part's
  // appended transaction, such as a table repair, can move what follows.
  const blockIn = (state: EditorState, blockId: string) => {
    const block = blocksById(state.doc, new Set([blockId])).get(blockId);
    if (block === undefined) throw new PartTargetGone(`the carry's block ${blockId} is gone`);
    return block;
  };
  const carry = (tr: Transaction) => tr.setMeta(STRUCTURAL_CARRY_TR_META, true);
  // The runs of every unit by the textblock they go into, with its size before the write.
  const targets = new Map<
    string,
    { size: number; placed: { nodes: readonly ProseMirrorNode[]; offset: number }[] }
  >();
  for (const unit of work.units) {
    const at = found.get(unit.targetBlockId);
    if (at === undefined || !at.node.isTextblock) {
      missing.units.push(unit);
      continue;
    }
    const size = at.node.content.size;
    const target = targets.get(unit.targetBlockId) ?? { placed: [], size };
    for (const run of unit.runs) {
      if (run.nodes.length === 0) continue;
      const offset = Math.min(offsetOf(ydoc, run, unit.targetBlockId) ?? run.offset, size);
      target.placed.push({ nodes: run.nodes, offset });
    }
    targets.set(unit.targetBlockId, target);
  }
  let caret: { blockId: string; offset: number } | undefined;
  for (const [blockId, { placed, size }] of targets) {
    placed.sort((left, right) => left.offset - right.offset);
    // Each run's place in the target once the runs before it are in.
    const spans: [number, number][] = [];
    let added = 0;
    for (const { nodes, offset } of placed) {
      const length = nodes.reduce((sum, node) => sum + node.nodeSize, 0);
      const place = offset + added;
      parts.push((state) => carry(state.tr.insert(blockIn(state, blockId).pos + 1 + place, nodes)));
      spans.push([place, place + length]);
      added += length;
    }
    if (caret === undefined && work.caret?.blockId === blockId && spans.length > 0) {
      const { offset } = work.caret;
      // A caret inside a run, or right after it, goes after the run, so the next letter lands
      // after it; elsewhere it keeps its offset, the target reading as the unit did.
      const span = spans.find(([start, end]) => start < offset && offset <= end);
      caret = { blockId, offset: Math.min(span === undefined ? offset : span[1], size + added) };
    }
  }
  for (const attribute of work.attributes) {
    const at = found.get(attribute.blockId);
    if (at === undefined) {
      missing.attributes.push(attribute);
      continue;
    }
    const { blockId, key, value } = attribute;
    if (!(key in at.node.attrs)) continue;
    parts.push((state) =>
      carry(state.tr.setNodeAttribute(blockIn(state, blockId).pos, key, value))
    );
  }
  // The children each parent gains from the blocks written before, by index.
  const gained = new Map<string, { index: number; count: number }[]>();
  for (const block of work.blocks) {
    const at = found.get(block.parentBlockId);
    if (at === undefined) {
      missing.blocks.push(block);
      continue;
    }
    const { nodes, parentBlockId } = block;
    if (nodes.length === 0) continue;
    const before = gained.get(parentBlockId) ?? [];
    const index =
      Math.min(block.index, at.node.childCount) +
      before.filter((each) => each.index <= block.index).reduce((sum, { count }) => sum + count, 0);
    gained.set(parentBlockId, [...before, { count: nodes.length, index: block.index }]);
    parts.push((state) => {
      const parent = blockIn(state, parentBlockId);
      let pos = parent.pos + 1;
      const end = Math.min(index, parent.node.childCount);
      for (let child = 0; child < end; child += 1) pos += parent.node.child(child).nodeSize;
      return carry(state.tr.insert(pos, nodes));
    });
  }
  const at = caret;
  if (at !== undefined) {
    parts.push((state) => {
      const pos = blockIn(state, at.blockId).pos + 1 + at.offset;
      return carry(state.tr.setSelection(TextSelection.create(state.doc, pos)));
    });
  }
  return { missing, parts };
}

/** Where `run` goes in the live textblock of `doc` holding `blockId`, read by its anchor. */
function offsetOf(doc: Y.Doc, run: AnchoredRun, blockId: string): number | undefined {
  if (run.anchor === undefined) return undefined;
  if (run.anchor === null) return 0;
  return offsetAfter(doc, run.anchor, blockId);
}

/**
 * The anchor of content offset `offset` in `target`: the character or inline node right before
 * it, null at the start, and undefined where the target holds less content than that.
 */
function anchorAt(target: Y.XmlElement, offset: number): Anchor | undefined {
  if (offset <= 0) return null;
  let left = offset - 1;
  for (let child = target._start; child !== null; child = child.right) {
    if (child.deleted || !(child.content instanceof Y.ContentType)) continue;
    const type = child.content.type;
    if (type instanceof Y.XmlText) {
      if (left < type.length) return textAnchorAt(type, left);
      left -= type.length;
    } else if (type instanceof Y.XmlElement) {
      if (left === 0) return { client: child.id.client, clock: child.id.clock };
      left -= 1;
    }
  }
  return undefined;
}

/** The id of the visible character `index` UTF-16 code units into `text`. */
function textAnchorAt(text: Y.XmlText, index: number): Anchor | undefined {
  let left = index;
  for (let item = text._start; item !== null; item = item.right) {
    if (item.deleted || !item.countable) continue;
    if (left < item.length) return { client: item.id.client, clock: item.id.clock + left };
    left -= item.length;
  }
  return undefined;
}

/**
 * The content offset right after `anchor` in the live textblock that holds it, where that
 * textblock holds `blockId`; undefined where it does not, or where the text holding the anchor is
 * gone. A deleted anchor gives the place it stood.
 */
function offsetAfter(doc: Y.Doc, anchor: ItemId, blockId: string): number | undefined {
  const structs = doc.store.clients.get(anchor.client);
  if (structs === undefined || anchor.clock >= Y.getState(doc.store, anchor.client)) return;
  const struct = structs[Y.findIndexSS(structs, anchor.clock)];
  if (!(struct instanceof Y.Item)) return;
  const text = struct.parent instanceof Y.XmlText ? struct.parent : undefined;
  // The textblock's child that holds the anchor: its text, or the inline node itself.
  const holder = text === undefined ? struct : text._item;
  const owner = holder?.parent;
  if (
    holder === null ||
    !(owner instanceof Y.XmlElement) ||
    owner._item === null ||
    owner._item.deleted ||
    owner.getAttribute(BLOCK_ID_ATTR) !== blockId
  ) {
    return;
  }
  let offset = 0;
  for (let child = owner._start; child !== null; child = child.right) {
    if (child === holder) {
      if (text === undefined) return holder.deleted ? offset : offset + 1;
      return holder.deleted ? undefined : offset + visibleThrough(text, struct, anchor.clock);
    }
    if (child.deleted || !(child.content instanceof Y.ContentType)) continue;
    const type = child.content.type;
    offset += type instanceof Y.XmlText ? type.length : 1;
  }
  return;
}

/** The visible UTF-16 code units of `text` up to `clock` of `item`, that code unit included. */
function visibleThrough(text: Y.XmlText, item: Y.Item, clock: number): number {
  let count = 0;
  for (let at = text._start; at !== null; at = at.right) {
    if (at === item) return count + (at.deleted || !at.countable ? 0 : clock - at.id.clock + 1);
    if (!at.deleted && at.countable) count += at.length;
  }
  return count;
}

/** The first node of `doc` holding each block id of `wanted`, in document order, and where. */
function blocksById(doc: ProseMirrorNode, wanted: ReadonlySet<string>) {
  const found = new Map<string, { node: ProseMirrorNode; pos: number }>();
  doc.descendants((node, pos) => {
    if (found.size === wanted.size) return false;
    const blockId = blockIdOf(node);
    if (blockId !== null && wanted.has(blockId) && !found.has(blockId)) {
      found.set(blockId, { node, pos });
    }
    return !node.isTextblock;
  });
  return found;
}

/** The ProseMirror nodes `content` describes, using the same schema that read the lost nodes. */
function nodesOf(schema: Schema, content: readonly CarriedNode[]): ProseMirrorNode[] {
  return content.map((node) =>
    node.kind === "text"
      ? schema.text(node.text, marksOf(schema, node.marks))
      : schema.node(node.nodeName, node.attributes as Attrs, nodesOf(schema, node.children))
  );
}

/**
 * y-prosemirror's name of an overlapping mark's format key, which carries a hash of the mark
 * after its name (`sync-plugin.js`, `yattr2markname`, which its entry does not export).
 */
const HASHED_MARK_NAME = /(.*)(--[a-zA-Z0-9+/=]{8})$/;

/** The marks Yjs's format keys and values give, as y-prosemirror reads them (`attributesToMarks`). */
function marksOf(schema: Schema, marks: Marks): Mark[] {
  const made: Mark[] = [];
  for (const [key, attrs] of Object.entries(marks)) {
    made.push(schema.mark(HASHED_MARK_NAME.exec(key)?.[1] ?? key, attrs as Attrs | null));
  }
  return made;
}
