/**
 * Writes the structural carry (./structural-carry.ts) as the person's own editor transaction.
 *
 * Read remote transactions in `afterTransaction`, before Yjs collects deleted content. Write
 * their carry in one microtask after cleanup: compensating deletes by item id without history,
 * then runs, attributes and blocks through `view.dispatch`, with history. The progressive writer
 * handles that dispatch until the binding adopts; direct Yjs deletes wait for adoption because
 * the progressive writer skips ySyncPluginKey's origin. The row hold allows the dispatch's
 * STRUCTURAL_CARRY_META because the carried text was the person's own.
 *
 * Neither editor writer copies arbitrary ProseMirror meta to Yjs. WriteMarker bridges the
 * synchronous dispatch: mark an existing Yjs transaction immediately, or arm a one-shot slot for
 * beforeTransaction. Clear that slot in finally, even when no write ran. A carry marker names
 * only its deleted item ids; a promotion marker names only its dispatch's client-clock range.
 * Other edits sharing an outer Yjs transaction keep their own classification.
 *
 * Keep every client id Yjs gives this open page. Restored edits from an earlier page are not
 * owned by this page, even when they were restored from its pending-edit store.
 */

import type { Attrs, Mark, Node as ProseMirrorNode, Schema } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { ySyncPluginKey } from "y-prosemirror";
import * as Y from "yjs";
import { BLOCK_ID_ATTR, blockIdOf } from "./editor/schema/block-ids";
import {
  type IdRange,
  PROMOTION_META,
  PROMOTION_YIELD_META,
  type PromotionRange,
  PromotionYield,
} from "./promotion-yield";
import { dispatchAsOwnUndoStep } from "./shared-undo";
import {
  type AttributeCarry,
  type BlockCarry,
  type CarriedNode,
  type CarryDelete,
  type CarryDeleteKind,
  type CarryPlan,
  type ItemId,
  type Marks,
  planCarry,
  writtenBlockId,
} from "./structural-carry";
import { type DeletedItems, DeliberateDeleteLog, PendingMoveStore } from "./structural-carry-log";

/**
 * The meta a carry's writes carry: on the ProseMirror transaction of its inserts `true`, which the
 * row hold reads; on each Yjs transaction it writes, the `DeletedItems` the write deleted, which
 * the log of deliberate deletes leaves out.
 */
export const STRUCTURAL_CARRY_META = "structuralCarry";

/**
 * The ProseMirror meta of the table menu's header-row delete (./table-commands.ts): `run` marks
 * the Yjs write of a transaction that carries it as a promotion (`markPromotionWrite`).
 */
export const PROMOTION_TR_META = "proof-editor:promotion";

/** The case a compensating delete reports: a fresh character of another writer, or a paste. */
export type DeliberateDeleteCase = CarryDeleteKind;

/**
 * The host's report of each compensating delete the page makes through its log of deliberate
 * deletes. `enabled` is asked first, and when it answers false nothing more is built or called.
 * `report` is told the case alone: no document text, no block id and no item id.
 */
export interface DeliberateDeleteReporter {
  enabled(): boolean;
  report(kind: DeliberateDeleteCase): void;
}

/** The structural carry of each editor's view, for the marker bridge and for tests. */
const carries = new WeakMap<EditorView, StructuralCarry>();
/** One marker bridge per document, shared by any editor surfaces binding that document. */
const markers = new WeakMap<Y.Doc, { marker: WriteMarker; owners: number }>();

/**
 * Installs the structural carry on `ydoc`, the document `view` binds. The editor calls `adopted`
 * once the binding has adopted the progressive build's document, and `destroy` as it is torn down.
 */
export function installStructuralCarry(
  view: EditorView,
  ydoc: Y.Doc,
  reporter?: DeliberateDeleteReporter
): StructuralCarry {
  const carry = new StructuralCarry(view, ydoc, reporter);
  carries.set(view, carry);
  return carry;
}

/** The structural carry installed for `view`, if any. */
export function structuralCarryOf(view: EditorView): StructuralCarry | undefined {
  return carries.get(view);
}

/**
 * Runs `write`, the dispatch of the page's own header-row delete, with its Yjs write marked as a
 * promotion (`PROMOTION_META`, the clocks of the page's client it wrote), so the promotion yield
 * records the runs it inserted. Without a structural carry on `view` it runs `write` alone.
 */
export function markPromotionWrite(view: EditorView, write: () => void): void {
  const carry = carries.get(view);
  if (carry === undefined) write();
  else carry.marker.mark("promotion", write);
}

/** A place in a target textblock: after the character or inline node with this id, or its start. */
type Anchor = ItemId | null;

/** A lost run, anchored to the target as it stood when the plan was made. */
interface AnchoredRun {
  /** Undefined where the planned offset found no content in the target; the offset is used. */
  readonly anchor: Anchor | undefined;
  readonly offset: number;
  readonly content: readonly CarriedNode[];
}

interface AnchoredUnit {
  readonly targetBlockId: string;
  readonly runs: readonly AnchoredRun[];
}

/** Where the page's caret stood just before a remote transaction: its textblock and offset. */
interface Caret {
  readonly blockId: string;
  readonly offset: number;
}

/** What the carry writes through `view.dispatch`. */
interface CarryWork {
  readonly units: readonly AnchoredUnit[];
  readonly attributes: readonly AttributeCarry[];
  readonly blocks: readonly BlockCarry[];
  readonly caret: Caret | undefined;
}

interface Queued {
  readonly deletes: readonly CarryDelete[];
  readonly work: CarryWork;
}

/**
 * A page's structural carry: its log of deliberate deletes, its pending records of moves in two
 * transactions, its promotion yield, and the plans waiting to be written.
 */
export class StructuralCarry {
  readonly log: DeliberateDeleteLog;
  readonly pendingMoves: PendingMoveStore;
  readonly promotions: PromotionYield;
  readonly marker: WriteMarker;
  /** Every client id the document has had since the carry was installed. */
  readonly ownClients: Set<number>;
  private queue: Queued[] = [];
  private flushQueued = false;
  private isAdopted = false;
  private destroyed = false;
  /** Compensating deletes held while the progressive build draws the document. */
  private waitingDeletes: CarryDelete[] = [];
  /** Work whose target the progressive build has not drawn yet. */
  private waitingWork: CarryWork[] = [];
  private readonly carets = new WeakMap<Y.Transaction, Caret>();

  constructor(
    readonly view: EditorView,
    readonly doc: Y.Doc,
    private readonly reporter?: DeliberateDeleteReporter
  ) {
    const now = () => Date.now();
    this.log = new DeliberateDeleteLog(now);
    this.pendingMoves = new PendingMoveStore(now);
    this.promotions = new PromotionYield(doc, { isProgressiveBuilding: () => !this.isAdopted });
    this.ownClients = new Set([doc.clientID]);
    let shared = markers.get(doc);
    if (shared === undefined) {
      shared = { marker: new WriteMarker(doc), owners: 0 };
      markers.set(doc, shared);
    }
    shared.owners += 1;
    this.marker = shared.marker;
    doc.on("beforeTransaction", this.beforeTransaction);
    doc.on("afterTransaction", this.afterTransaction);
  }

  /**
   * Writes what waited for the binding to adopt the progressive build's document: the promotion
   * yield's deletes, the compensating deletes, and the work whose target was not drawn yet.
   */
  adopted(): void {
    if (this.isAdopted || this.destroyed) return;
    this.isAdopted = true;
    this.promotions.adopted();
    const deletes = this.waitingDeletes;
    const work = this.waitingWork;
    this.waitingDeletes = [];
    this.waitingWork = [];
    if (this.view.isDestroyed || !this.view.editable) return;
    this.applyDeletes(deletes);
    for (const each of work) this.write(each);
  }

  /**
   * Writes the queued plans now. The microtask the listener queues calls it; a test calls it
   * inside a Yjs transaction of its own.
   */
  flush(): void {
    const queue = this.queue;
    this.queue = [];
    if (this.destroyed || this.view.isDestroyed || !this.view.editable || queue.length === 0)
      return;
    const units: AnchoredUnit[] = [];
    const attributes: AttributeCarry[] = [];
    const blocks: BlockCarry[] = [];
    const deletes: CarryDelete[] = [];
    let caret: Caret | undefined;
    for (const each of queue) {
      units.push(...each.work.units);
      attributes.push(...each.work.attributes);
      blocks.push(...each.work.blocks);
      deletes.push(...each.deletes);
      caret = each.work.caret ?? caret;
    }
    // An open transaction has not redrawn the view yet: a diff of that stale document would
    // reinsert compensating deletes. In that case only, write the inserts before the deletes.
    const open = this.doc._transaction !== null;
    if (!open) this.delete(deletes);
    this.write({ attributes, blocks, caret, units });
    if (open) this.delete(deletes);
  }

  /** Stops reading the document and drops every record and waiting write: the page closed. */
  destroy(): void {
    if (this.destroyed) return;
    this.destroyed = true;
    this.doc.off("beforeTransaction", this.beforeTransaction);
    this.doc.off("afterTransaction", this.afterTransaction);
    const shared = markers.get(this.doc);
    if (shared !== undefined && --shared.owners === 0) {
      shared.marker.detach();
      markers.delete(this.doc);
    }
    this.promotions.destroy();
    this.queue = [];
    this.waitingDeletes = [];
    this.waitingWork = [];
    if (carries.get(this.view) === this) carries.delete(this.view);
  }

  /** Notes where the caret stood before a remote transaction: a carry may move it after its run. */
  private readonly beforeTransaction = (transaction: Y.Transaction): void => {
    if (transaction.local || this.view.isDestroyed) return;
    const { selection } = this.view.state;
    if (!(selection instanceof TextSelection) || !selection.empty) return;
    const { $head } = selection;
    const blockId = blockIdOf($head.parent);
    if (blockId !== null) this.carets.set(transaction, { blockId, offset: $head.parentOffset });
  };

  private readonly afterTransaction = (transaction: Y.Transaction): void => {
    this.ownClients.add(this.doc.clientID);
    this.readPromotions(transaction);
    if (transaction.local) {
      this.log.recordLocalDeletes(transaction, excludedItems(transaction));
      return;
    }
    const caret = this.carets.get(transaction);
    this.carets.delete(transaction);
    const plan = planCarry(transaction, this.ownClients, this.log, this.pendingMoves);
    if (plan === undefined) return;
    this.pendingMoves.settle(plan);
    const { attributes, blocks, deletes, units } = plan;
    if (units.length + attributes.length + blocks.length + deletes.length === 0) return;
    this.queue.push({ deletes, work: workOf(transaction, plan, caret) });
    if (this.flushQueued) return;
    this.flushQueued = true;
    queueMicrotask(() => {
      this.flushQueued = false;
      this.flush();
    });
  };

  /**
   * Hands `transaction` to the promotion yield. A promotion marked inside an open transaction that
   * another promotion's write had already marked names each one's clocks in a list, recorded here.
   */
  private readPromotions(transaction: Y.Transaction): void {
    const marker: unknown = transaction.meta.get(PROMOTION_META);
    if (transaction.local && Array.isArray(marker)) {
      for (const range of marker as PromotionRange[]) {
        this.promotions.recordPromotion(transaction, range);
      }
      return;
    }
    this.promotions.onTransaction(transaction);
  }

  private delete(deletes: readonly CarryDelete[]): void {
    if (deletes.length === 0) return;
    if (this.isAdopted) this.applyDeletes(deletes);
    // The progressive build skips every transaction with y-prosemirror's origin, so a delete
    // written now would never reach the editor; it names item ids, so it can wait.
    else this.waitingDeletes.push(...deletes);
  }

  /**
   * Deletes the items `deletes` names, by id, in one Yjs transaction the binding draws: origin
   * `ySyncPluginKey`, meta `addToHistory` false, so neither Undo brings back a character the person
   * deleted, and `STRUCTURAL_CARRY_META` naming what it deleted. Splits at both ends of each range
   * and deletes only live text and elements, as Yjs's UndoManager does, and clears the search
   * markers of each type it deleted from (yjs `UndoManager.js`, `popStackItem`). Reports each
   * delete it made to the host.
   */
  private applyDeletes(deletes: readonly CarryDelete[]): void {
    if (deletes.length === 0) return;
    const reporter = this.reporter?.enabled() === true ? this.reporter : undefined;
    const made: CarryDeleteKind[] | undefined = reporter === undefined ? undefined : [];
    const fresh = this.doc._transaction === null;
    this.marker.mark("carry", () => {
      this.doc.transact((transaction) => {
        if (fresh) transaction.meta.set("addToHistory", false);
        const parents = new Set<Y.AbstractType<unknown>>();
        for (const { id, kind, length } of deletes) {
          const range = Y.createDeleteSet();
          range.clients.set(id.client, [{ clock: id.clock, len: length }]);
          let deleted = false;
          Y.iterateDeletedStructs(transaction, range, (struct) => {
            if (
              !(struct instanceof Y.Item) ||
              struct.deleted ||
              !(
                struct.content instanceof Y.ContentString || struct.content instanceof Y.ContentType
              )
            ) {
              return;
            }
            struct.delete(transaction);
            deleted = true;
            if (struct.parent instanceof Y.AbstractType) parents.add(struct.parent);
          });
          if (deleted) made?.push(kind);
        }
        for (const parent of parents) {
          if (parent._searchMarker !== null) parent._searchMarker.length = 0;
        }
      }, ySyncPluginKey);
    });
    if (made !== undefined && reporter !== undefined) {
      for (const kind of made) reporter.report(kind);
    }
  }

  /**
   * Writes `work` in one ProseMirror transaction: each run at its anchor in the textblock with its
   * target's block id, each attribute value, and each block at its index in its parent; with the
   * caret after a run it stood in. Work whose target the editor does not hold waits while the
   * progressive build draws the document, and is dropped once the binding has it all.
   */
  private write(work: CarryWork): void {
    const { view } = this;
    const { schema } = view.state;
    const tr = view.state.tr;
    const wanted = new Set<string>();
    for (const { targetBlockId } of work.units) wanted.add(targetBlockId);
    for (const { blockId } of work.attributes) wanted.add(blockId);
    for (const { parentBlockId } of work.blocks) wanted.add(parentBlockId);
    if (wanted.size === 0) return;
    const found = blocksById(tr.doc, wanted);
    const missing: { units: AnchoredUnit[]; attributes: AttributeCarry[]; blocks: BlockCarry[] } = {
      attributes: [],
      blocks: [],
      units: [],
    };
    let caret: { pos: number; offset: number } | undefined;
    for (const unit of work.units) {
      const at = found.get(unit.targetBlockId);
      if (at === undefined || !at.node.isTextblock) {
        missing.units.push(unit);
        continue;
      }
      const size = at.node.content.size;
      const placed = unit.runs
        .map((run) => ({
          nodes: nodesOf(schema, run.content),
          offset: Math.min(this.offsetOf(run, unit.targetBlockId) ?? run.offset, size),
        }))
        .filter(({ nodes }) => nodes.length > 0)
        .sort((left, right) => left.offset - right.offset);
      // Each run's place in the target once the runs before it are in.
      const spans: [number, number][] = [];
      let added = 0;
      for (const { nodes, offset } of placed) {
        const length = nodes.reduce((sum, node) => sum + node.nodeSize, 0);
        tr.insert(tr.mapping.map(at.pos + 1 + offset), nodes);
        spans.push([offset + added, offset + added + length]);
        added += length;
      }
      if (caret === undefined && work.caret?.blockId === unit.targetBlockId && spans.length > 0) {
        const { offset } = work.caret;
        // A caret inside a run, or right after it, goes after the run, so the next letter lands
        // after it; elsewhere it keeps its offset, the target reading as the unit did.
        const span = spans.find(([start, end]) => start < offset && offset <= end);
        caret = {
          offset: Math.min(span === undefined ? offset : span[1], size + added),
          pos: at.pos,
        };
      }
    }
    for (const attribute of work.attributes) {
      const at = found.get(attribute.blockId);
      if (at === undefined) {
        missing.attributes.push(attribute);
        continue;
      }
      if (!(attribute.key in at.node.attrs)) continue;
      const { key, value } = attribute;
      tr.setNodeAttribute(tr.mapping.map(at.pos), key, value);
    }
    for (const block of work.blocks) {
      const at = found.get(block.parentBlockId);
      if (at === undefined) {
        missing.blocks.push(block);
        continue;
      }
      const nodes = nodesOf(schema, block.nodes);
      if (nodes.length === 0) continue;
      let pos = at.pos + 1;
      const index = Math.min(block.index, at.node.childCount);
      for (let child = 0; child < index; child += 1) pos += at.node.child(child).nodeSize;
      tr.insert(tr.mapping.map(pos), nodes);
    }
    if (!this.isAdopted) {
      const { attributes, blocks, units } = missing;
      if (units.length + attributes.length + blocks.length > 0) {
        this.waitingWork.push({ attributes, blocks, caret: undefined, units });
      }
    }
    if (!tr.docChanged) return;
    if (caret !== undefined) {
      const textblock = tr.mapping.map(caret.pos);
      tr.setSelection(TextSelection.create(tr.doc, textblock + 1 + caret.offset));
    }
    tr.setMeta(STRUCTURAL_CARRY_META, true);
    this.marker.mark("carry", () => dispatchAsOwnUndoStep(view, tr));
  }

  /** Where `run` goes in the live textblock holding `blockId`, read from Yjs by its anchor. */
  private offsetOf(run: AnchoredRun, blockId: string): number | undefined {
    if (run.anchor === undefined) return undefined;
    if (run.anchor === null) return 0;
    return offsetAfter(this.doc, run.anchor, blockId);
  }
}

/**
 * Marks the Yjs writes of a carry or a promotion (`mark`), as the module's comment says: in an
 * open transaction at once, with what the write itself did; otherwise through a one-shot slot
 * that the first local transaction begun during the write takes, filled in before its observers
 * run, which is before every `afterTransaction` listener reads it.
 */
class WriteMarker {
  private slot: "carry" | "promotion" | undefined;
  private readonly filling = new WeakMap<Y.Transaction, (transaction: Y.Transaction) => void>();

  constructor(private readonly doc: Y.Doc) {
    doc.on("beforeTransaction", this.beforeTransaction);
    doc.on("beforeObserverCalls", this.beforeObserverCalls);
  }

  /** Runs `write` with the Yjs transaction it writes marked as `kind`. */
  mark(kind: "carry" | "promotion", write: () => void): void {
    const { doc } = this;
    const open = doc._transaction;
    if (open !== null) {
      if (kind === "promotion") {
        const client = doc.clientID;
        const from = Y.getState(doc.store, client);
        const range = { client, from, to: from };
        addPromotionRange(open, range);
        try {
          write();
        } finally {
          range.to = Y.getState(doc.store, client);
        }
        return;
      }
      const before = deleteCounts(open.deleteSet);
      addCarryItems(open, []);
      try {
        write();
      } finally {
        addCarryItems(open, deletedSince(open.deleteSet, before));
      }
      return;
    }
    this.slot = kind;
    try {
      write();
    } finally {
      this.slot = undefined;
    }
  }

  detach(): void {
    this.doc.off("beforeTransaction", this.beforeTransaction);
    this.doc.off("beforeObserverCalls", this.beforeObserverCalls);
    this.slot = undefined;
  }

  private readonly beforeTransaction = (transaction: Y.Transaction): void => {
    const kind = this.slot;
    if (kind === undefined || !transaction.local) return;
    this.slot = undefined;
    if (kind === "promotion") {
      const client = this.doc.clientID;
      const range = { client, from: transaction.beforeState.get(client) ?? 0, to: 0 };
      transaction.meta.set(PROMOTION_META, range);
      // The transaction began inside the write and ends inside it: every clock it gives the
      // page's client is the write's.
      this.filling.set(transaction, ({ afterState }) => {
        range.to = afterState.get(client) ?? range.from;
      });
      return;
    }
    const items: DeletedItems[] = [];
    transaction.meta.set(STRUCTURAL_CARRY_META, items);
    this.filling.set(transaction, ({ deleteSet }) => {
      for (const [client, ranges] of deleteSet.clients) {
        for (const { clock, len } of ranges) items.push({ id: { client, clock }, length: len });
      }
    });
  };

  private readonly beforeObserverCalls = (transaction: Y.Transaction): void => {
    const fill = this.filling.get(transaction);
    if (fill === undefined) return;
    this.filling.delete(transaction);
    fill(transaction);
  };
}

/** How many delete ranges each client has in `deleteSet`, which an open transaction only appends to. */
function deleteCounts(deleteSet: Y.Transaction["deleteSet"]): Map<number, number> {
  const counts = new Map<number, number>();
  for (const [client, ranges] of deleteSet.clients) counts.set(client, ranges.length);
  return counts;
}

/** The ranges `deleteSet` gained since `counts` was read, as items. */
function deletedSince(
  deleteSet: Y.Transaction["deleteSet"],
  counts: ReadonlyMap<number, number>
): DeletedItems[] {
  const items: DeletedItems[] = [];
  for (const [client, ranges] of deleteSet.clients) {
    for (const { clock, len } of ranges.slice(counts.get(client) ?? 0)) {
      items.push({ id: { client, clock }, length: len });
    }
  }
  return items;
}

function addCarryItems(transaction: Y.Transaction, items: readonly DeletedItems[]): void {
  const known: unknown = transaction.meta.get(STRUCTURAL_CARRY_META);
  if (Array.isArray(known)) (known as DeletedItems[]).push(...items);
  else transaction.meta.set(STRUCTURAL_CARRY_META, [...items]);
}

function isPromotionRange(value: unknown): value is PromotionRange {
  if (typeof value !== "object" || value === null) return false;
  const { client, from, to } = value as Record<string, unknown>;
  return typeof client === "number" && typeof from === "number" && typeof to === "number";
}

/**
 * Names `range` in `transaction`'s promotion marker: alone, or beside a range another promotion
 * marked in the same open transaction. A marker of `true` already names every clock.
 */
function addPromotionRange(transaction: Y.Transaction, range: PromotionRange): void {
  const known: unknown = transaction.meta.get(PROMOTION_META);
  if (known === undefined) transaction.meta.set(PROMOTION_META, range);
  else if (isPromotionRange(known)) transaction.meta.set(PROMOTION_META, [known, range]);
  else if (Array.isArray(known)) (known as PromotionRange[]).push(range);
}

/** The items a local transaction's writes deleted by id, which the log leaves out. */
function excludedItems(transaction: Y.Transaction): DeletedItems[] {
  const items: DeletedItems[] = [];
  const carried: unknown = transaction.meta.get(STRUCTURAL_CARRY_META);
  if (Array.isArray(carried)) items.push(...(carried as DeletedItems[]));
  const yielded: unknown = transaction.meta.get(PROMOTION_YIELD_META);
  if (Array.isArray(yielded)) {
    for (const { client, clock, length } of yielded as IdRange[]) {
      items.push({ id: { client, clock }, length });
    }
  }
  return items;
}

/** The work of `plan`, its runs anchored to the targets as `transaction` left them. */
function workOf(transaction: Y.Transaction, plan: CarryPlan, caret: Caret | undefined): CarryWork {
  const targets = targetsOf(transaction, new Set(plan.units.map((unit) => unit.targetBlockId)));
  return {
    attributes: plan.attributes,
    blocks: plan.blocks,
    caret,
    units: plan.units.map(({ runs, targetBlockId }) => {
      const target = targets.get(targetBlockId);
      return {
        runs: runs.map(({ content, offset }) => ({
          anchor: target === undefined ? undefined : anchorAt(target, offset),
          content,
          offset,
        })),
        targetBlockId,
      };
    }),
  };
}

/**
 * The live elements holding `wanted`'s block ids after `transaction`, found as the plan finds a
 * target: one whose `blockId` the transaction wrote first, the lowest entry id of two, then the
 * first in the document's order.
 */
function targetsOf(transaction: Y.Transaction, wanted: ReadonlySet<string>) {
  const targets = new Map<string, Y.XmlElement>();
  if (wanted.size === 0) return targets;
  const written = new Map<string, Y.Item>();
  const { afterState, beforeState, doc } = transaction;
  for (const [client, after] of afterState) {
    const from = beforeState.get(client) ?? 0;
    const structs = doc.store.clients.get(client);
    if (after <= from || structs === undefined) continue;
    for (let index = Y.findIndexSS(structs, from); index < structs.length; index++) {
      const struct = structs[index];
      const blockId = writtenBlockId(struct);
      if (blockId === undefined || !wanted.has(blockId) || !(struct instanceof Y.Item)) continue;
      const known = written.get(blockId)?.id;
      const lower =
        known === undefined ||
        struct.id.client < known.client ||
        (struct.id.client === known.client && struct.id.clock < known.clock);
      if (lower) written.set(blockId, struct);
    }
  }
  for (const [blockId, entry] of written) {
    if (entry.parent instanceof Y.XmlElement) targets.set(blockId, entry.parent);
  }
  if (targets.size === wanted.size) return targets;
  const visit = (type: Y.XmlFragment): void => {
    for (let item = type._start; item !== null; item = item.right) {
      if (item.deleted || !(item.content instanceof Y.ContentType)) continue;
      const child = item.content.type;
      if (!(child instanceof Y.XmlElement)) continue;
      const blockId: unknown = child.getAttribute(BLOCK_ID_ATTR);
      if (typeof blockId === "string" && wanted.has(blockId) && !targets.has(blockId)) {
        targets.set(blockId, child);
      }
      visit(child);
    }
  };
  visit(doc.getXmlFragment("prosemirror"));
  return targets;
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
      if (left < type.length) return characterAt(type, left);
      left -= type.length;
    } else if (type instanceof Y.XmlElement) {
      if (left === 0) return { client: child.id.client, clock: child.id.clock };
      left -= 1;
    }
  }
  return undefined;
}

/** The id of the visible character `index` UTF-16 code units into `text`. */
function characterAt(text: Y.XmlText, index: number): Anchor | undefined {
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
