/**
 * The carry of a structural edit: what a remote transaction took from this page's own text, and
 * where it goes.
 *
 * A header-row delete, a Tab, a Shift-Tab, a move of an item or a list retype replaces a table
 * row or a list item by a copy that keeps the block ids of the elements it copies. The copy holds
 * what its writer had seen, so text this page typed that the writer had not seen is deleted with
 * the old element. `planCarry` reads, inside `afterTransaction` and so before Yjs collects the
 * deleted content (yjs `Transaction.js`, `cleanupTransactions`), which of this page's own items the
 * transaction deleted, and plans where each lost run goes in the live element that holds the same
 * block id. It judges what the writer saw by the copy, never by the incoming delete set: a room
 * re-encodes a delete over every child it holds, so the bytes a page receives name its text
 * whether or not the writer saw it.
 *
 * The page writes the plan itself (inserts as a ProseMirror transaction, deletes by item id) in a
 * transaction of its own after this one ends; this module only reads. A plan made before the
 * page wrote an earlier plan's deletes reads those deletes as made. The books it reads between
 * transactions, the log of the page's deliberate deletes and the pending records of a move in two
 * transactions, are kept by ./structural-carry-log.ts, and the token alignment it runs on what it
 * read is ./structural-carry-alignment.ts.
 */

import * as Y from "yjs";
import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";
import { type ItemId, type ItemRange, ItemRangeSet } from "./item-ranges";
import {
  ALIGNMENT_BOUND,
  alignTokens,
  alignTokensBanded,
  type ChildOrigins,
  COLLECTED,
  explainLogged,
  type HiddenRun,
  type Member,
  type Origins,
  type Refusal,
  type TargetToken,
  type UnitOrder,
  type UnitToken,
  WILDCARD,
} from "./structural-carry-alignment";

/**
 * The elements whose replacement carries the text under them: a list item, a table row and a
 * header row. A top-level paragraph that moves carries nothing.
 */
const CONTAINERS: Readonly<Record<string, true>> = {
  list_item: true,
  table_header_row: true,
  table_row: true,
};

/** Whether `element` is a list item, a table row or a header row, whose replacement carries. */
export function isCarryContainer(element: Y.XmlElement): boolean {
  return CONTAINERS[element.nodeName] === true;
}

/** A run's formatting as Yjs writes it: each format key (a mark's name) and its value. */
export type Marks = Readonly<Record<string, unknown>>;

/** What the carry writes: text with its marks, or an element with its attributes and children. */
export type CarriedNode =
  | { readonly kind: "text"; readonly text: string; readonly marks: Marks }
  | {
      readonly kind: "element";
      readonly nodeName: string;
      readonly attributes: Readonly<Record<string, unknown>>;
      readonly children: readonly CarriedNode[];
    };

/**
 * A lost run and the place it goes: `offset` counts the target's content as ProseMirror does
 * (each UTF-16 code unit of text and each inline node is one), as the target stands after the
 * transaction. The runs of a target are in ascending order of offset, no two at one offset.
 */
export interface CarryRun {
  readonly offset: number;
  readonly content: readonly CarriedNode[];
}

/**
 * The runs to insert into the live textblock that holds a replaced unit's block id: `target`, the
 * element the plan resolved it to, whose content the runs' offsets count.
 */
export interface UnitCarry {
  readonly targetBlockId: string;
  readonly target: Y.XmlElement;
  readonly runs: readonly CarryRun[];
}

/** An attribute value of the page's own to set on the live element with `blockId`. */
export interface AttributeCarry {
  readonly blockId: string;
  readonly key: string;
  readonly value: unknown;
}

/**
 * Blocks the page added inside a replaced element, to insert as `parentBlockId`'s children at
 * `index`, counted in the live parent's children after the transaction.
 */
export interface BlockCarry {
  readonly parentBlockId: string;
  readonly index: number;
  readonly nodes: readonly CarriedNode[];
}

/**
 * The report a compensating delete makes: a character another writer inserted that a logged
 * delete of the page explains, or a pasted list item or row whose block id the page deleted.
 */
export type CarryDeleteKind = "fresh-character" | "paste";

/** One item to delete by its id, one character (`length` UTF-16 code units) or one element. */
export interface CarryDelete extends ItemRange {
  readonly kind: CarryDeleteKind;
}

/** What a remote transaction took from the page, and where it goes. */
export interface CarryPlan {
  readonly units: readonly UnitCarry[];
  readonly attributes: readonly AttributeCarry[];
  readonly blocks: readonly BlockCarry[];
  /** The compensating deletes the log of the page's deliberate deletes asks for. */
  readonly deletes: readonly CarryDelete[];
  /** The records of a move in two transactions to keep until its paste. */
  readonly pending: readonly PendingMoveRecord[];
  /** The unit block ids of the pending records this transaction's paste took. */
  readonly taken: readonly string[];
  /**
   * For each replaced element that took the fallback, its tokens and its target's: its whole
   * table needs more than `ALIGNMENT_BOUND` entries and the band that aligns it more cells than
   * that, or the platform cannot allocate its table or band. The page reports it.
   */
  readonly fallbacks: readonly (readonly [number, number])[];
  /**
   * The logged characters whose copies `deletes` deletes, each to follow its copy: the page hands
   * them to its log as it settles the plan (`DeliberateDeleteLog.follow`).
   */
  readonly moves: readonly CharacterMove[];
}

/** A list item or row the page deleted deliberately, and when. */
export interface LoggedElement {
  readonly blockId: string;
  readonly at: number;
}

/** A character the page deleted deliberately inside an element it kept, and when. */
export interface LoggedCharacter {
  readonly content: string;
  /** The marks it had when it was deleted, as `marksKey` writes them. */
  readonly marks: string;
  /** The deleted character's own item, or that of the copy the carry deleted it in last. */
  readonly id: ItemId;
  readonly unitBlockId: string;
  /** The unit's own item, which a delete set names when a transaction deletes the unit. */
  readonly unit: ItemId;
  /**
   * The characters or inline nodes it stands between, `null` at the unit's start or end: those
   * that stayed visible after the delete, which every character of one deleted run shares, so an
   * Undo that recreates the run with new ids, its inner neighbours included, still finds them;
   * then those a later delete or rewrite of one hands over (`DeliberateDeleteLog.record`).
   */
  readonly before: ItemId | null;
  readonly after: ItemId | null;
  readonly at: number;
}

/**
 * Where a logged character goes once the carry deleted the copy of it that a replacement wrote,
 * `id`: into that copy's textblock, between the copy's visible characters around it, so a later
 * replacement of the copy, made from a view that still held the character, is explained again.
 */
export interface CharacterMove {
  /** The entry the log holds, which keeps its number, content and time. */
  readonly entry: LoggedCharacter;
  readonly id: ItemId;
  readonly unit: ItemId;
  readonly unitBlockId: string;
  readonly before: ItemId | null;
  readonly after: ItemId | null;
}

/** The page's log of its deliberate deletes, as `planCarry` reads it: entries within their window. */
export interface DeletionLog {
  /** How many entries it holds. With none, and no pending record, an ordinary transaction costs nothing. */
  readonly size: number;
  /** Whether `blockId` names a logged element, or the unit of a logged character. */
  hasBlockId(blockId: string): boolean;
  /** The units that hold logged characters, to look up in a transaction's delete set. */
  units(): Iterable<ItemId>;
  element(blockId: string): LoggedElement | undefined;
  characters(unitBlockId: string): readonly LoggedCharacter[];
  /** Whether `id` is a character the page's Undo put back where it had deleted a logged one. */
  restored(id: ItemId): boolean;
  /**
   * The format items the page's own transactions removed from the textblock with `unitBlockId`
   * while it held a logged character, by item as `client:clock`.
   */
  removedFormats(unitBlockId: string): ReadonlyMap<string, RemovedFormat>;
  /**
   * The look, as `marksKey` writes it, that the page's own transaction wrote character `id` with,
   * where it wrote it into a textblock that held a logged character.
   */
  writtenLook(id: ItemId): string | undefined;
}

/** A format item the page removed: its key and the value it set. */
export interface RemovedFormat {
  readonly key: string;
  readonly value: unknown;
}

/** A character of a unit as it stood before a cut: its item, its UTF-16 length, and what it is. */
export interface RecordedCharacter {
  readonly id: ItemId;
  readonly length: number;
  readonly content: CarriedNode;
}

/** An attribute entry of the page's own on the element with `blockId`. */
export interface RecordedAttribute {
  readonly id: ItemId;
  readonly blockId: string;
  readonly key: string;
  readonly value: unknown;
}

/** What a cut of a move in two transactions took from the page, kept until its paste. */
export interface PendingMoveRecord {
  readonly unitBlockId: string;
  /** The list item or row that held the unit. */
  readonly containerBlockId: string;
  readonly characters: readonly RecordedCharacter[];
  readonly attributes: readonly RecordedAttribute[];
  /** Where the unit's characters that were not visible before the cut stood among `characters`. */
  readonly order: UnitOrder;
}

/** The page's pending records of moves in two transactions, as `planCarry` reads them. */
export interface PendingMoves {
  readonly size: number;
  /** Whether `blockId` names a record's unit or container. */
  hasBlockId(blockId: string): boolean;
  record(unitBlockId: string): PendingMoveRecord | undefined;
}

/**
 * A letter of the page's own that `lostRuns` left out because the update held a spare copy of it,
 * by item, and the pool that copy came from: `spare`, the replacer's letters no token matched, or
 * `unlike`, hers that the alignment matched to another writer's letter in other marks.
 */
export interface SparedLetter extends ItemId {
  readonly pool: "spare" | "unlike";
}

/**
 * The work `planCarry` has done since `resetCarryWork`, for tests: the transactions that passed
 * its fast path, the items of the document it walked, the structs a transaction added that it
 * scanned for block ids, and the elements it aligned, by their whole table or a band, leaving out
 * each one that took the fallback; the page's own letters it left out because the update held a
 * spare copy of them, each with the pool the copy came from: every authored letter, and a letter
 * its Undo put back where the copy came from `unlike`; the logged characters that `explainLogged`
 * explained, and the placed ones it refused, each by item; and the work of the log of deliberate
 * deletes (./structural-carry-log.ts): the structs of a delete set it scanned, and the textblocks
 * it read. The lists are kept only after a `resetCarryWork`, so a page that never resets them, as
 * a page in use does not, holds no list that grows with its edits.
 */
export const carryWork = {
  alignments: 0,
  logBlocks: 0,
  logScanned: 0,
  explained: undefined as ItemId[] | undefined,
  passed: 0,
  refused: undefined as Refusal[] | undefined,
  scanned: 0,
  spared: undefined as SparedLetter[] | undefined,
  walked: 0,
};

export function resetCarryWork(): void {
  carryWork.alignments = 0;
  carryWork.explained = [];
  carryWork.refused = [];
  carryWork.spared = [];
  carryWork.logBlocks = 0;
  carryWork.logScanned = 0;
  carryWork.passed = 0;
  carryWork.scanned = 0;
  carryWork.walked = 0;
}

/**
 * For tests: for each run `planCarry` carried, in the order of the plan's runs, the page's own
 * items the run carries, in the run's order. It is kept only where a test sets `carried` to a
 * list, so a page in use builds none.
 */
export const carryRecord = { carried: undefined as ItemId[][] | undefined };

/** The unwritten deletes of a page that has none. */
const NOTHING_UNWRITTEN: readonly ItemRange[] = [];

/**
 * Plans the carry of `transaction`, a remote transaction, read inside `afterTransaction` before
 * Yjs collects what it deleted. `ownClients` holds every client id the page's document has had,
 * since Yjs gives a document a new one while it stays open. `unwritten` yields the compensating
 * deletes the page planned for earlier transactions and has not written yet, iterated only past
 * the fast path: the plan reads their items as deleted before `transaction`, as the page will
 * leave them, so a second replacement that arrives before they are written finds the copy
 * without them. Answers undefined when the transaction took nothing from the page, touched none
 * of its books and sent no element to the fallback above the alignment's size bound; a plan whose
 * `pending` or `taken` is not empty changes the pending records (`PendingMoveStore.settle`) even
 * when it carries nothing.
 */
export function planCarry(
  transaction: Y.Transaction,
  ownClients: ReadonlySet<number>,
  deletionLog: DeletionLog,
  pendingMoves: PendingMoves,
  unwritten: Iterable<ItemRange> = NOTHING_UNWRITTEN
): CarryPlan | undefined {
  if (transaction.local) return undefined;
  let deletesOwn = false;
  for (const client of ownClients) {
    if (transaction.deleteSet.clients.has(client)) {
      deletesOwn = true;
      break;
    }
  }
  if (!deletesOwn && !touchesTheRecords(transaction, deletionLog, pendingMoves)) return undefined;
  carryWork.passed += 1;
  const unwrittenItems = new ItemRangeSet(unwritten);
  return new Carry(transaction, ownClients, deletionLog, pendingMoves, unwrittenItems).plan();
}

/**
 * Whether a transaction that deleted none of the page's items can still concern the log or the
 * pending records: its delete set names a unit that holds a logged character, or it writes onto
 * an element, new or existing, a block id the log or a record holds. A new element's `blockId`
 * write is in no `transaction.changed` entry (yjs `Transaction.js`, `addChangedTypeToTransaction`),
 * so the structs the transaction added are scanned; that is no walk of the document.
 */
function touchesTheRecords(
  transaction: Y.Transaction,
  deletionLog: DeletionLog,
  pendingMoves: PendingMoves
): boolean {
  if (deletionLog.size === 0 && pendingMoves.size === 0) return false;
  for (const { client, clock } of deletionLog.units()) {
    if (Y.isDeleted(transaction.deleteSet, Y.createID(client, clock))) return true;
  }
  let touched = false;
  scanNewStructs(transaction, (struct) => {
    const blockId = writtenBlockId(struct);
    touched =
      blockId !== undefined &&
      (deletionLog.hasBlockId(blockId) || pendingMoves.hasBlockId(blockId));
    return touched;
  });
  return touched;
}

/**
 * Hands `visit` each struct `transaction` added, client by client, until it answers true. Yjs
 * merges a transaction's structs into older ones only after `afterTransaction`, so each client's
 * new structs start exactly at its clock before the transaction.
 */
export function forEachNewStruct(
  transaction: Y.Transaction,
  visit: (struct: Y.Item | Y.GC) => boolean,
  clients: Iterable<number> = transaction.afterState.keys()
): void {
  for (const client of clients) {
    const from = transaction.beforeState.get(client) ?? 0;
    const structs = transaction.doc.store.clients.get(client);
    if ((transaction.afterState.get(client) ?? 0) <= from || structs === undefined) continue;
    for (let index = Y.findIndexSS(structs, from); index < structs.length; index++) {
      if (visit(structs[index])) return;
    }
  }
}

/** `forEachNewStruct` as `planCarry` reads: each struct it hands `visit` counts as scanned. */
function scanNewStructs(
  transaction: Y.Transaction,
  visit: (struct: Y.Item | Y.GC) => boolean,
  clients?: Iterable<number>
): void {
  forEachNewStruct(
    transaction,
    (struct) => {
      carryWork.scanned += 1;
      return visit(struct);
    },
    clients
  );
}

/** The block id `struct` makes an element's current `blockId`, if it does. */
export function writtenBlockId(struct: Y.Item | Y.GC): string | undefined {
  if (!(struct instanceof Y.Item) || struct.deleted || struct.parentSub !== BLOCK_ID_ATTR) return;
  const parent = struct.parent;
  if (!(parent instanceof Y.XmlElement) || parent._map.get(BLOCK_ID_ATTR) !== struct) return;
  const value = lastValue(struct);
  return typeof value === "string" ? value : undefined;
}

/** A map entry's value: Yjs can merge consecutive entries of one client into one item. */
function lastValue(item: Y.Item): unknown {
  return item.content.getContent()[item.length - 1];
}

/** Whether `transaction` added `item`. */
export function addedBy(transaction: Y.Transaction, item: Y.Item): boolean {
  return item.id.clock >= (transaction.beforeState.get(item.id.client) ?? 0);
}

/**
 * Whether `item` was visible before `transaction`: older than it, and not deleted or deleted by
 * it. The transaction's delete set holds only what it deleted itself (yjs `Item.js`, `delete`).
 */
export function visibleBefore(transaction: Y.Transaction, item: Y.Item): boolean {
  return (
    !addedBy(transaction, item) && (!item.deleted || Y.isDeleted(transaction.deleteSet, item.id))
  );
}

/**
 * The entry of `key` on `type` as it stood before `transaction`, read from the map itself: the
 * public getter skips a deleted entry (yjs `AbstractType.js`, `typeMapGet`), and an element the
 * transaction deleted holds only deleted entries. Walks left past the entries this transaction
 * wrote, as `typeMapGetSnapshot` does.
 */
function entryBefore(
  transaction: Y.Transaction,
  type: Y.XmlElement,
  key: string
): Y.Item | undefined {
  let entry = type._map.get(key) ?? null;
  while (entry !== null && addedBy(transaction, entry)) entry = entry.left;
  return entry !== null && visibleBefore(transaction, entry) ? entry : undefined;
}

/** The block id `type` held before `transaction`, read as `entryBefore` reads. */
export function blockIdBefore(transaction: Y.Transaction, type: Y.XmlElement): string | undefined {
  const entry = entryBefore(transaction, type, BLOCK_ID_ATTR);
  const value = entry === undefined ? undefined : lastValue(entry);
  return typeof value === "string" ? value : undefined;
}

/** JSON with every object's keys sorted, so two equal values read the same. */
function stableJson(value: unknown): string {
  return JSON.stringify(value, (_key, inner: unknown) =>
    inner !== null && typeof inner === "object" && !Array.isArray(inner)
      ? Object.fromEntries(Object.entries(inner).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)))
      : inner
  );
}

/**
 * `marks` as one string, equal for two characters whose format attributes are equal, so the carry
 * matches a logged character only with a copy that reads the same, authorship included.
 */
export function marksKey(marks: Marks): string {
  return stableJson(marks);
}

/**
 * Whether `marks` name who typed the text: the editor's authorship mark, under its own format key
 * or y-prosemirror's hashed one for an overlapping mark.
 */
function authored(marks: Marks): boolean {
  return Object.keys(marks).some(
    (key) => key === "proofAuthored" || key.startsWith("proofAuthored--")
  );
}

/** A character or inline node of a unit as it stood before the transaction, with what it is. */
interface UnitCharacter extends UnitToken {
  readonly node: CarriedNode;
}

/** What the planner gathers of a unit to place its logged characters by their own items. */
interface OrderReading {
  readonly hidden: HiddenRun[];
  readonly origins: Origins[];
  readonly children: ChildOrigins[];
}

/** What one alignment reads: a replaced unit, its target's sequence and the writer of the copy. */
interface AlignmentInput {
  /** The deleted textblock, or undefined for a unit a pending record of a cut stands for. */
  readonly element: Y.XmlElement | undefined;
  /** The pending record a paste of this transaction takes, for a unit it stands for. */
  readonly record: PendingMoveRecord | undefined;
  readonly targetBlockId: string;
  readonly target: Y.XmlElement;
  readonly replacer: number | undefined;
  readonly tokens: readonly UnitCharacter[];
  readonly targetTokens: readonly TargetToken[];
  /** The page's logged deletes of characters in the unit. */
  readonly logged: readonly LoggedCharacter[];
  /** Where the unit's characters that were not visible before the transaction stood. */
  readonly order: UnitOrder;
}

/** A replaced unit and its alignment, before the page's logged deletes in it are explained. */
interface MatchedUnit extends AlignmentInput {
  /** For each unit token, the index of the target token it is matched to, or -1. */
  readonly matches: Int32Array;
  /** The copy's clock: the highest clock of the replacer that makes up the copy of this unit. */
  readonly copyClock: number;
  /** For a unit that took the fallback, its tokens and its target's: its matches are then none. */
  readonly fallback: readonly [number, number] | undefined;
}

/** A replaced unit, its alignment, and what the page's logged deletes in it explain. */
interface AlignedUnit extends MatchedUnit {
  /** The replacer's characters the page's logged deletes in the unit explain, to delete. */
  readonly deletes: readonly CarryDelete[];
  /** Each logged character that explains one of `deletes`, to follow it into the target. */
  readonly moves: readonly CharacterMove[];
}

/** A unit a paste of this transaction brings back, with the pending record it takes. */
interface Paste extends AlignedUnit {
  readonly record: PendingMoveRecord;
}

/** An item of a client `client` at `clock` that the replacer held from `replacerClock` on. */
interface Evidence {
  readonly replacerClock: number;
  readonly client: number;
  readonly clock: number;
}

/** A `blockId` entry this transaction wrote on a live element. */
interface Write {
  readonly blockId: string;
  readonly element: Y.XmlElement;
  readonly entry: Y.Item;
}

/** The reading of one transaction. */
class Carry {
  private writeList: Write[] | undefined;
  private written: Map<string, Y.XmlElement> | undefined;
  private deletedPasteSet: Set<Y.XmlElement> | undefined;
  private collectedArrival: boolean | undefined;
  private readonly holdsUnloggedCache = new Map<Y.XmlElement, boolean>();
  private readonly documents = new Map<Y.XmlFragment, Map<string, Y.XmlElement>>();
  private readonly liveIds = new Map<Y.XmlFragment, Set<string>>();
  private readonly evidence = new Map<number, Evidence[]>();
  /**
   * The same evidence of every other writer's items, which only the pairing by order reads
   * (`explainLogged`): kept apart, so each own token's boundary walks the page's evidence alone.
   */
  private readonly otherEvidence = new Map<number, Evidence[]>();

  constructor(
    private readonly transaction: Y.Transaction,
    private readonly own: ReadonlySet<number>,
    private readonly log: DeletionLog,
    private readonly pending: PendingMoves,
    private readonly unwritten: ItemRangeSet
  ) {}

  plan(): CarryPlan | undefined {
    const { units, holders, blocks } = this.ownDeletions();
    for (const unit of this.loggedUnits()) units.add(unit);
    const inputs: AlignmentInput[] = [];
    const pending: PendingMoveRecord[] = [];
    for (const element of units) {
      const input = this.unitInput(element);
      const record = input === undefined ? this.pendingRecord(element) : undefined;
      if (input !== undefined) inputs.push(input);
      if (record !== undefined) pending.push(record);
    }
    inputs.push(...this.pasteInputs());
    // Each unit is aligned on its own, or takes the fallback on its own: the other units of the
    // transaction align as ever, and every unit's matches count as evidence, which the
    // explanation of each unit's logged deletes then reads.
    const matched = inputs.map((input) => this.align(input));
    this.gatherEvidence(matched, holders, blocks);
    const aligned = matched.map((unit) => this.explain(unit));
    const pastes = aligned.filter((unit): unit is Paste => unit.record !== undefined);
    const plan: CarryPlan = {
      attributes: [...this.attributes(holders, aligned), ...this.pastedAttributes(pastes)],
      blocks: this.blocks(blocks, aligned),
      deletes: [...aligned.flatMap(({ deletes }) => deletes), ...this.pasteDeletes()],
      fallbacks: aligned.flatMap(({ fallback }) => (fallback === undefined ? [] : [fallback])),
      moves: aligned.flatMap(({ moves }) => moves),
      pending,
      taken: pastes.map(({ record }) => record.unitBlockId),
      units: aligned.flatMap((unit) => {
        const runs = this.lostRuns(unit);
        const { target, targetBlockId } = unit;
        return runs.length > 0 ? [{ runs, target, targetBlockId }] : [];
      }),
    };
    const { attributes, blocks: added, deletes, fallbacks, taken, units: carried } = plan;
    const lists = [carried, attributes, added, deletes, fallbacks, pending, taken];
    return lists.some((list) => list.length > 0) ? plan : undefined;
  }

  private fresh(item: Y.Item): boolean {
    return addedBy(this.transaction, item);
  }

  /**
   * Whether `item` was visible before the transaction. An element or a text an unwritten delete
   * names was not; a character of a string item is read one at a time (`textBefore`).
   */
  private visibleBefore(item: Y.Item): boolean {
    if (!visibleBefore(this.transaction, item)) return false;
    if (!(item.content instanceof Y.ContentType)) return true;
    return !this.unwritten.has(item.id.client, item.id.clock);
  }

  /** Whether this transaction deleted `type`, which was visible before it. */
  private replaced(type: Y.XmlElement): boolean {
    const item = type._item;
    if (item === null) return false;
    return item.deleted && this.visibleBefore(item);
  }

  private entryBefore(type: Y.XmlElement, key: string): Y.Item | undefined {
    return entryBefore(this.transaction, type, key);
  }

  private blockIdBefore(type: Y.XmlElement): string | undefined {
    return blockIdBefore(this.transaction, type);
  }

  /**
   * The page's own items this transaction deleted that were visible before it, sorted by what
   * they belong to: the textblocks that held its characters, inline nodes and texts; the
   * elements that held its attribute entries; and the blocks it added.
   */
  private ownDeletions() {
    const units = new Set<Y.XmlElement>();
    const holders = new Set<Y.XmlElement>();
    const blocks = new Set<Y.XmlElement>();
    const { deleteSet, doc } = this.transaction;
    for (const client of this.own) {
      const ranges = deleteSet.clients.get(client);
      const structs = doc.store.clients.get(client);
      if (ranges === undefined || structs === undefined) continue;
      for (const { clock, len } of ranges) {
        for (let index = Y.findIndexSS(structs, clock); index < structs.length; index++) {
          const struct = structs[index];
          if (struct.id.clock >= clock + len) break;
          carryWork.walked += 1;
          if (!(struct instanceof Y.Item) || !this.visibleBefore(struct)) continue;
          const parent = struct.parent;
          if (struct.parentSub !== null) {
            if (parent instanceof Y.XmlElement) holders.add(parent);
          } else if (parent instanceof Y.XmlText) {
            const owner = parent._item?.parent;
            if (owner instanceof Y.XmlElement) units.add(owner);
          } else if (parent instanceof Y.XmlElement && struct.content instanceof Y.ContentType) {
            const type = struct.content.type;
            if (type instanceof Y.XmlElement && this.blockIdBefore(type) !== undefined) {
              blocks.add(type);
            } else {
              units.add(parent);
            }
          }
        }
      }
    }
    return { blocks, holders, units };
  }

  /**
   * The textblocks this transaction deleted that hold characters the page deliberately deleted,
   * found by looking each logged unit's item up in the delete set, walking no item.
   */
  private loggedUnits(): Y.XmlElement[] {
    const units: Y.XmlElement[] = [];
    if (this.log.size === 0) return units;
    const { deleteSet, doc } = this.transaction;
    for (const { client, clock } of this.log.units()) {
      if (!Y.isDeleted(deleteSet, Y.createID(client, clock))) continue;
      const structs = doc.store.clients.get(client);
      const struct = structs?.[Y.findIndexSS(structs, clock)];
      if (struct instanceof Y.Item && struct.content instanceof Y.ContentType) {
        const type = struct.content.type;
        if (type instanceof Y.XmlElement) units.push(type);
      }
    }
    return units;
  }

  /** The `blockId` entries this transaction wrote on live elements, in the order of their ids. */
  private writes(): readonly Write[] {
    if (this.writeList !== undefined) return this.writeList;
    const writes: Write[] = [];
    scanNewStructs(this.transaction, (struct) => {
      const blockId = writtenBlockId(struct);
      const element = struct instanceof Y.Item ? struct.parent : null;
      if (blockId !== undefined && struct instanceof Y.Item && element instanceof Y.XmlElement) {
        writes.push({ blockId, element, entry: struct });
      }
      return false;
    });
    this.writeList = writes;
    return writes;
  }

  /**
   * The live elements whose `blockId` this transaction wrote, by block id: the elements it
   * inserted and the existing ones it gave a block id (a promotion's header row). For two that
   * hold one id, the one whose entry has the lowest id. An element the plan deletes with a paste
   * (`deletedPastes`) holds none.
   */
  private writtenElements(): Map<string, Y.XmlElement> {
    if (this.written !== undefined) return this.written;
    const entries = new Map<string, Y.Item>();
    for (const { blockId, element, entry } of this.writes()) {
      if (this.goesWithAPaste(element)) continue;
      const known = entries.get(blockId)?.id;
      const { client, clock } = entry.id;
      if (
        known === undefined ||
        client < known.client ||
        (client === known.client && clock < known.clock)
      ) {
        entries.set(blockId, entry);
      }
    }
    const written = new Map<string, Y.XmlElement>();
    for (const [blockId, entry] of entries) {
      if (entry.parent instanceof Y.XmlElement) written.set(blockId, entry.parent);
    }
    this.written = written;
    return written;
  }

  /**
   * Every live element under `root` by block id, the first in document order for a repeat,
   * leaving out each paste the plan deletes and everything inside it.
   */
  private documentElements(root: Y.XmlFragment): Map<string, Y.XmlElement> {
    const known = this.documents.get(root);
    if (known !== undefined) return known;
    const elements = new Map<string, Y.XmlElement>();
    const deleted = this.deletedPastes();
    const visit = (type: Y.XmlFragment): void => {
      for (let item = type._start; item !== null; item = item.right) {
        const child = liveElementOf(item);
        if (child === undefined || deleted.has(child)) continue;
        const blockId: unknown = child.getAttribute(BLOCK_ID_ATTR);
        if (typeof blockId === "string" && !elements.has(blockId)) elements.set(blockId, child);
        visit(child);
      }
    };
    visit(root);
    this.documents.set(root, elements);
    return elements;
  }

  /**
   * The live element that holds `blockId`: one whose block id this transaction wrote comes
   * first, then the rest of `from`'s document. No element the plan deletes is one: content
   * carried into it would go with it.
   */
  private twin(blockId: string, from: Y.XmlFragment): Y.XmlElement | undefined {
    return this.writtenElements().get(blockId) ?? this.documentElements(rootOf(from)).get(blockId);
  }

  /** Whether `element` is, or lies inside, a paste the plan deletes. */
  private goesWithAPaste(element: Y.XmlElement): boolean {
    const deleted = this.deletedPastes();
    if (deleted.size === 0) return false;
    for (let type: unknown = element; type instanceof Y.XmlElement; type = type._item?.parent) {
      if (deleted.has(type)) return true;
    }
    return false;
  }

  /**
   * Whether the elements this transaction deleted from `element` up include a list item, a table
   * row or a header row whose block id is live: a replacement, not a deliberate delete.
   */
  private heldByContainer(element: Y.XmlElement): boolean {
    let current: Y.XmlElement | undefined = element;
    while (current !== undefined && this.replaced(current)) {
      if (CONTAINERS[current.nodeName] === true) {
        const blockId = this.blockIdBefore(current);
        if (blockId !== undefined && this.twin(blockId, current) !== undefined) return true;
      }
      const parent: unknown = current._item?.parent;
      current = parent instanceof Y.XmlElement ? parent : undefined;
    }
    return false;
  }

  /**
   * The writer of the copy: the client of the target's `blockId` entry this transaction wrote,
   * or of the target itself when this transaction inserted it.
   */
  private replacer(target: Y.XmlElement): number | undefined {
    const entry = target._map.get(BLOCK_ID_ATTR);
    if (entry !== undefined && !entry.deleted && this.fresh(entry)) return entry.id.client;
    if (target._item !== null && this.fresh(target._item)) return target._item.id.client;
    return undefined;
  }

  /** The replacer's own clocks on `target`: its `blockId` entry, and the element it inserted. */
  private elementClock(target: Y.XmlElement, replacer: number | undefined): number {
    let clock = -1;
    const entry = target._map.get(BLOCK_ID_ATTR);
    for (const item of [entry, target._item]) {
      if (item && item.id.client === replacer && this.fresh(item)) {
        clock = Math.max(clock, item.id.clock + item.length - 1);
      }
    }
    return clock;
  }

  /**
   * What the alignment of `element`, a textblock this transaction deleted, with its live twin
   * reads, where a list item, a table row or a header row this transaction replaced held it and it
   * held a character of the page's own or one the page deliberately deleted.
   */
  private unitInput(element: Y.XmlElement): AlignmentInput | undefined {
    if (!this.replaced(element)) return undefined;
    const targetBlockId = this.blockIdBefore(element);
    if (targetBlockId === undefined) return undefined;
    if (!this.heldByContainer(element)) return undefined;
    const target = this.twin(targetBlockId, element);
    if (target === undefined) return undefined;
    const logged = this.log.characters(targetBlockId);
    const order: OrderReading = { children: [], hidden: [], origins: [] };
    const tokens = this.unitTokens(
      element,
      this.log.removedFormats(targetBlockId),
      logged.length > 0 ? order : undefined
    );
    if (tokens === undefined || (!tokens.some(({ own }) => own) && logged.length === 0)) return;
    return this.input(element, undefined, targetBlockId, tokens, target, logged, order);
  }

  /**
   * An alignment's input: the unit's tokens, where its characters that were not visible before
   * the transaction stood, and the target's tokens after the transaction.
   */
  private input(
    element: Y.XmlElement | undefined,
    record: PendingMoveRecord | undefined,
    targetBlockId: string,
    tokens: readonly UnitCharacter[],
    target: Y.XmlElement,
    logged: readonly LoggedCharacter[],
    order: UnitOrder
  ): AlignmentInput {
    const replacer = this.replacer(target);
    const targetTokens = this.targetTokens(target, replacer);
    return {
      element,
      logged,
      order,
      record,
      replacer,
      target,
      targetBlockId,
      targetTokens,
      tokens,
    };
  }

  /**
   * The alignment of a unit's characters as they stood before it was replaced with its target's.
   * A unit whose whole table holds at most `ALIGNMENT_BOUND` entries is aligned by that table
   * (`alignTokens`). Above the bound, a band of the table's diagonals (`alignTokensBanded`)
   * aligns it, with the whole table's matches, and the cells it computes over all its widths are
   * held to the same bound.
   *
   * A unit the band cannot align within that bound, or whose table or band the platform cannot
   * allocate, takes the fallback: it matches nothing, so no pair the alignment did not make counts
   * as evidence. Its copy's clock is then the replacer's own clocks on the target, its evidence
   * what needs no table, the origins of the replacer's items and the other units' matches, and
   * `lostRuns` carries the page's own characters above that boundary at the target's start, where
   * a character the copy also holds reads twice, unless its marks name its author and the copy
   * holds a letter of its look beyond those the unit's letters account for (`keepSurplus`).
   */
  private align(input: AlignmentInput): MatchedUnit {
    const { replacer, target, targetTokens, tokens } = input;
    let matches: Int32Array | undefined;
    try {
      if (tokens.length === 0 || targetTokens.length === 0) {
        matches = new Int32Array(tokens.length).fill(-1);
      } else if ((tokens.length + 1) * (targetTokens.length + 1) <= ALIGNMENT_BOUND) {
        matches = alignTokens(tokens, targetTokens, replacer);
      } else {
        matches = alignTokensBanded(tokens, targetTokens, replacer, ALIGNMENT_BOUND);
      }
    } catch (error) {
      // Only the platform's refusal to allocate the table or the band takes the fallback.
      if (!(error instanceof RangeError)) throw error;
      matches = undefined;
    }
    const fallback = matches === undefined;
    if (!fallback) carryWork.alignments += 1;
    matches ??= new Int32Array(tokens.length).fill(-1);
    let copyClock = this.elementClock(target, replacer);
    for (const index of matches) {
      const matched = index < 0 ? undefined : targetTokens[index];
      if (matched?.fresh && matched.client === replacer) {
        copyClock = Math.max(copyClock, matched.clock + matched.length - 1);
      }
    }
    return {
      ...input,
      copyClock,
      fallback: fallback ? [tokens.length, targetTokens.length] : undefined,
      matches,
    };
  }

  /**
   * The page's logged deletes in an aligned unit, aligned with the replacer's characters the first
   * alignment left over (`explainLogged`), once every unit's evidence is read. A fallback explains
   * no logged delete: with no match, a logged delete could explain only within a gap that spans
   * the whole unit, where nothing places it and another writer's equal character would go in its
   * stead.
   */
  private explain(input: MatchedUnit): AlignedUnit {
    const { copyClock, fallback, logged, matches, replacer, target, targetTokens, tokens } = input;
    const held = (client: number): number =>
      this.boundary(
        replacer,
        copyClock,
        client,
        this.own.has(client) ? this.evidence : this.otherEvidence
      );
    const explained =
      fallback !== undefined || logged.length === 0 || replacer === undefined
        ? []
        : explainLogged(
            tokens,
            targetTokens,
            matches,
            replacer,
            logged,
            input.order,
            input.element === undefined || this.collectedArrived()
              ? undefined
              : this.members(input.element, input.targetBlockId, logged, replacer),
            held,
            carryWork.refused
          );
    carryWork.explained?.push(...explained.map(({ logged: entry }) => entry.id));
    const deletes = explained.map(
      ({ range: { id, length } }): CarryDelete => ({ id, kind: "fresh-character", length })
    );
    const deleted = new Set(explained.map(({ at }) => at));
    const targetItem = target._item?.id;
    const moves =
      targetItem === undefined
        ? []
        : explained.map(
            ({ at, logged: entry, range }): CharacterMove => ({
              after: visibleNeighbour(targetTokens, at + 1, 1, deleted),
              before: visibleNeighbour(targetTokens, at - 1, -1, deleted),
              entry,
              id: range.id,
              unit: { client: targetItem.client, clock: targetItem.clock },
              unitBlockId: input.targetBlockId,
            })
          );
    return { ...input, deletes, moves };
  }

  /**
   * Whether this transaction brought a struct the sender's document had already collected: what
   * it held, which a copy may hold, never reaches the page, so no reading of a replaced element
   * shows every item a copy of it came from.
   */
  private collectedArrived(): boolean {
    if (this.collectedArrival === undefined) {
      let found = false;
      scanNewStructs(this.transaction, (struct) => {
        found = !(struct instanceof Y.Item);
        return found;
      });
      this.collectedArrival = found;
    }
    return this.collectedArrival;
  }

  /**
   * `element`'s characters and inline nodes on the page, in Yjs order, as members a copy of it can
   * hold: those visible before the transaction, those deleted earlier, those the transaction
   * inserted before it replaced `element`, and each child Yjs collected whole, whose content is
   * gone (`COLLECTED`). Undefined where one is unreadable: a block, or content neither text nor an
   * element.
   */
  private members(
    element: Y.XmlElement,
    blockId: string,
    logged: readonly LoggedCharacter[],
    replacer: number
  ): Member[] | undefined {
    const entries = new Map(logged.map((entry) => [`${entry.id.client}:${entry.id.clock}`, entry]));
    const formats = this.log.removedFormats(blockId);
    const members: Member[] = [];
    for (let child = element._start; child !== null; child = child.right) {
      carryWork.walked += 1;
      if (child.content instanceof Y.ContentDeleted) {
        const { client, clock } = child.id;
        members.push({ client, clock, key: COLLECTED, marks: undefined });
        continue;
      }
      if (!(child.content instanceof Y.ContentType)) return undefined;
      const type = child.content.type;
      if (type instanceof Y.XmlText) {
        if (!this.textMembers(type, entries, formats, replacer, members)) return undefined;
      } else if (type instanceof Y.XmlElement && this.blockIdBefore(type) === undefined) {
        const attributes = this.visibleBefore(child)
          ? this.elementBefore(type).attributes
          : entriesOf(type, false);
        const { client, clock } = child.id;
        members.push({
          client,
          clock,
          key: inlineKey(type.nodeName, attributes),
          marks: undefined,
        });
      } else {
        return undefined;
      }
    }
    return members;
  }

  /**
   * Appends `text`'s characters to `members`, live and deleted alike, each with its look from the
   * format items before it: one visible before the transaction, inserted by it, or removed by the
   * page and still in `formats`. A format item's key is certain only where it is the replacer's
   * and stood there before the transaction, or the page removed it, and this transaction did not
   * delete it: she had it when she copied. The page's own, which it may have set unseen, any other
   * writer's, one the transaction inserted, which her own later edit may have removed before she
   * copied, one the transaction deleted, which her own edit before the copy may have removed in
   * the same frame, and one deleted earlier that `formats` does not name leave that key
   * uncertain. A collected item takes its content from the log: a format item from `formats`, a
   * character from its entry; any other is a character wildcard, after which, since it may have
   * been a format item, every key of the text is uncertain. Answers false for other content.
   */
  private textMembers(
    text: Y.XmlText,
    entries: ReadonlyMap<string, LoggedCharacter>,
    formats: ReadonlyMap<string, RemovedFormat>,
    replacer: number,
    members: Member[]
  ): boolean {
    const keys = new Map<string, { readonly value: unknown; readonly certain: boolean }>();
    let open = false;
    let look: Pick<Member, "marks" | "unknown"> | undefined;
    const set = (key: string, value: unknown, certain: boolean) => {
      keys.set(key, { certain, value });
      look = undefined;
    };
    const lookHere = (): Pick<Member, "marks" | "unknown"> => {
      if (open) return { marks: undefined };
      if (look !== undefined) return look;
      const marks: Record<string, unknown> = {};
      const unknown: string[] = [];
      for (const [key, { certain, value }] of keys) {
        if (!certain) unknown.push(key);
        else if (value !== null) marks[key] = value;
      }
      look = { marks: marksKey(marks), unknown: unknown.length === 0 ? undefined : unknown };
      return look;
    };
    for (let item = text._start; item !== null; item = item.right) {
      carryWork.walked += 1;
      const { content } = item;
      const { client, clock } = item.id;
      if (content instanceof Y.ContentFormat) {
        const counted =
          (this.visibleBefore(item) || formats.has(`${client}:${clock}`)) &&
          !Y.isDeleted(this.transaction.deleteSet, item.id);
        set(content.key, content.value, counted && client === replacer);
      } else if (content instanceof Y.ContentString) {
        const earlier = !this.fresh(item) && !this.visibleBefore(item);
        let offset = 0;
        for (const character of content.str) {
          const at = clock + offset;
          const unlogged = earlier && !entries.has(`${client}:${at}`);
          members.push({
            client,
            clock: at,
            key: character,
            ...lookHere(),
            ...(unlogged ? { unlogged } : {}),
          });
          offset += character.length;
        }
      } else if (content instanceof Y.ContentDeleted) {
        for (let at = clock; at < clock + content.len; at++) {
          const format = formats.get(`${client}:${at}`);
          const entry = entries.get(`${client}:${at}`);
          if (format !== undefined) {
            const removedNow = Y.isDeleted(this.transaction.deleteSet, Y.createID(client, at));
            set(format.key, format.value, client === replacer && !removedNow);
          } else if (entry !== undefined) {
            members.push({ client, clock: at, key: entry.content, ...lookHere() });
          } else {
            members.push({ client, clock: at, key: WILDCARD, marks: undefined });
            open = true;
          }
        }
      } else {
        return false;
      }
    }
    return true;
  }

  /**
   * The pending record of `element`, a textblock this transaction deleted with no live twin
   * left, inside a list item or row it deleted too, that held a character of the page's own or
   * one the page deliberately deleted: the cut of a move in two transactions, which its paste
   * takes, or a deliberate delete, which no paste takes.
   */
  private pendingRecord(element: Y.XmlElement): PendingMoveRecord | undefined {
    if (!this.replaced(element)) return undefined;
    const unitBlockId = this.blockIdBefore(element);
    if (unitBlockId === undefined || this.twin(unitBlockId, element) !== undefined) return;
    const holders: Y.XmlElement[] = [];
    let container: Y.XmlElement | undefined;
    for (let current: unknown = element; current instanceof Y.XmlElement; ) {
      if (!this.replaced(current)) break;
      holders.push(current);
      if (CONTAINERS[current.nodeName] === true) {
        container = current;
        break;
      }
      current = current._item?.parent;
    }
    const containerBlockId = container === undefined ? undefined : this.blockIdBefore(container);
    const logged = this.log.characters(unitBlockId).length > 0;
    const order: OrderReading = { children: [], hidden: [], origins: [] };
    const tokens = this.unitTokens(
      element,
      this.log.removedFormats(unitBlockId),
      logged ? order : undefined
    );
    if (containerBlockId === undefined || tokens === undefined) return undefined;
    if (!tokens.some(({ own }) => own) && !logged) return;
    const attributes: RecordedAttribute[] = [];
    for (const holder of holders) {
      const blockId = this.blockIdBefore(holder);
      if (blockId === undefined) continue;
      for (const key of holder._map.keys()) {
        const entry = this.entryBefore(holder, key);
        if (key === BLOCK_ID_ATTR || entry === undefined || !this.own.has(entry.id.client)) {
          continue;
        }
        const { client, clock } = entry.id;
        attributes.push({ blockId, id: { client, clock }, key, value: lastValue(entry) });
      }
    }
    return {
      attributes,
      characters: tokens.map(({ client, clock, length, node }) => ({
        content: node,
        id: { client, clock },
        length,
      })),
      containerBlockId,
      order,
      unitBlockId,
    };
  }

  /**
   * What the alignments of the pending records this transaction's paste takes read: it gives a
   * live list item or row the record's container id together with a textblock inside it the
   * unit's id. A lone paragraph with the unit's id, or one inside a container of another id, takes
   * none. Each is aligned against the textblock as a replaced unit is against its twin.
   */
  private pasteInputs(): AlignmentInput[] {
    const inputs: AlignmentInput[] = [];
    if (this.pending.size === 0) return inputs;
    const written = this.writtenElements();
    for (const [unitBlockId, element] of written) {
      const record = this.pending.record(unitBlockId);
      const container = record === undefined ? undefined : written.get(record.containerBlockId);
      if (record === undefined || container === undefined || !isCarryContainer(container)) {
        continue;
      }
      const target = holds(container, element) ? element : liveDescendant(container, unitBlockId);
      if (target === undefined) continue;
      let runMarks: Marks | undefined;
      let runKey = "";
      const tokens = record.characters.map(({ content, id, length }) => {
        if (content.kind === "text" && content.marks !== runMarks) {
          runMarks = content.marks;
          runKey = marksKey(content.marks);
        }
        return {
          client: id.client,
          clock: id.clock,
          key:
            content.kind === "text"
              ? content.text
              : inlineKey(content.nodeName, content.attributes),
          length,
          marks: content.kind === "text" ? runKey : undefined,
          node: content,
          own: this.own.has(id.client),
        };
      });
      const logged = this.log.characters(unitBlockId);
      inputs.push(this.input(undefined, record, unitBlockId, tokens, target, logged, record.order));
    }
    return inputs;
  }

  /**
   * The page's own attribute entries a taken record holds, above the boundary, whose value the
   * pasted twin does not hold.
   */
  private pastedAttributes(pastes: readonly Paste[]): AttributeCarry[] {
    const attributes: AttributeCarry[] = [];
    for (const paste of pastes) {
      for (const { blockId, id, key, value } of paste.record.attributes) {
        const twin = this.own.has(id.client) ? this.twin(blockId, paste.target) : undefined;
        if (twin === undefined) continue;
        const replacer = this.replacer(twin);
        const unitClock = paste.replacer === replacer ? paste.copyClock : -1;
        const copyClock = Math.max(this.elementClock(twin, replacer), unitClock);
        if (id.clock <= this.boundary(replacer, copyClock, id.client)) continue;
        if (stableJson(twin.getAttribute(key)) === stableJson(value)) continue;
        attributes.push({ blockId, key, value });
      }
    }
    return attributes;
  }

  /** The compensating deletes of the pastes the plan deletes (`deletedPastes`), by element id. */
  private pasteDeletes(): CarryDelete[] {
    const deletes: CarryDelete[] = [];
    for (const element of this.deletedPastes()) {
      const id = element._item?.id;
      if (id !== undefined) {
        deletes.push({ id: { client: id.client, clock: id.clock }, kind: "paste", length: 1 });
      }
    }
    return deletes;
  }

  /**
   * The list items and rows the page deliberately deleted whose block id this transaction gives
   * a new element, to delete in that element: a paste, a peer's Undo or a stale copy within the
   * entry's window. The guard: none where a live element held that block id before the
   * transaction (leaving out every element it inserted or gave that id), and none for an
   * existing element given the id, as a promotion gives a body row's to the header row. A delete
   * takes everything inside the element, so none of an element that holds a list item or row
   * whose block id the log does not hold, which the page never deleted (an item it lifted out of
   * the deleted one first): that copy is left as `main` leaves it, and a copy inside it that holds
   * no such item is deleted alone. An element inside another one deleted here goes with it.
   */
  private deletedPastes(): ReadonlySet<Y.XmlElement> {
    if (this.deletedPasteSet !== undefined) return this.deletedPasteSet;
    const deleted = new Set<Y.XmlElement>();
    this.deletedPasteSet = deleted;
    if (this.log.size === 0) return deleted;
    const pasted = new Set<Y.XmlElement>();
    for (const { blockId, element } of this.writes()) {
      const item = element._item;
      if (item === null || item.deleted || !this.fresh(item) || !isCarryContainer(element))
        continue;
      if (this.log.element(blockId) === undefined) continue;
      if (!this.liveBefore(rootOf(element)).has(blockId)) pasted.add(element);
    }
    const deletable = new Set([...pasted].filter((element) => !this.holdsUnlogged(element)));
    for (const element of deletable) {
      let inside = false;
      for (let parent = element._item?.parent; parent instanceof Y.XmlElement; ) {
        inside ||= deletable.has(parent);
        parent = parent._item?.parent;
      }
      if (!inside) deleted.add(element);
    }
    return deleted;
  }

  /** Whether a live list item or row under `element` holds a block id the log holds no element of. */
  private holdsUnlogged(element: Y.XmlElement): boolean {
    const known = this.holdsUnloggedCache.get(element);
    if (known !== undefined) return known;
    let holds = false;
    for (let item = element._start; item !== null && !holds; item = item.right) {
      const child = liveElementOf(item);
      if (child === undefined) continue;
      const blockId: unknown = child.getAttribute(BLOCK_ID_ATTR);
      holds =
        (isCarryContainer(child) &&
          (typeof blockId !== "string" || this.log.element(blockId) === undefined)) ||
        this.holdsUnlogged(child);
    }
    this.holdsUnloggedCache.set(element, holds);
    return holds;
  }

  /** The block ids the elements under `root` held before the transaction, while they were live. */
  private liveBefore(root: Y.XmlFragment): Set<string> {
    const known = this.liveIds.get(root);
    if (known !== undefined) return known;
    const ids = new Set<string>();
    const visit = (type: Y.XmlFragment): void => {
      for (let item = type._start; item !== null; item = item.right) {
        const child = this.typeBefore(item);
        if (!(child instanceof Y.XmlElement)) continue;
        const blockId = this.blockIdBefore(child);
        if (blockId !== undefined) ids.add(blockId);
        visit(child);
      }
    };
    visit(root);
    this.liveIds.set(root, ids);
    return ids;
  }

  /**
   * `element`'s characters and inline nodes as they stood before the transaction, or undefined
   * for an element that holds a block (every block holds a block id), which is no textblock. With
   * `order`, each run of characters of a text visible before the transaction that was not goes
   * there with the count of tokens read before it, each token's origins, index for index, and the
   * place of each of `element`'s children, deleted ones included, that each child's origins name.
   * A character of another client than the page's has its look as its writer wrote it, read with
   * the format items the page removed, `formats`, standing where they stood. The page's own keep
   * their live look: its own rewrite wrote them with it, and the items it removed beside them may
   * be those of the text the rewrite replaced.
   */
  private unitTokens(
    element: Y.XmlElement,
    formats: ReadonlyMap<string, RemovedFormat>,
    order?: OrderReading
  ): UnitCharacter[] | undefined {
    const tokens: UnitCharacter[] = [];
    const places = new Map<Y.Item, number>();
    if (order !== undefined) {
      const items: Y.Item[] = [];
      for (let child = element._start; child !== null; child = child.right) {
        places.set(child, items.length);
        items.push(child);
      }
      const placeOf = (id: Y.ID | null) => {
        if (id === null) return undefined;
        const place = items.findIndex(
          ({ id: { client, clock }, length }) =>
            client === id.client && id.clock >= clock && id.clock < clock + length
        );
        return place < 0 ? undefined : place;
      };
      for (const item of items) {
        order.children.push({
          origin: placeOf(item.origin),
          rightOrigin: placeOf(item.rightOrigin),
        });
      }
    }
    const childOf = (item: Y.Item) =>
      places.get((item.parent as Y.AbstractType<unknown>)._item as Y.Item) ?? -1;
    const skip =
      order === undefined
        ? undefined
        : (client: number, clock: number, length: number, item: Y.Item) => {
            order.hidden.push({ at: tokens.length, child: childOf(item), client, clock, length });
          };
    // `textBefore` hands every character of a run the run's one marks object.
    let runMarks: Marks | undefined;
    let runKey = "";
    let runWrote: Marks | undefined;
    let wroteKey = "";
    const read = this.contentBefore(
      element,
      (text, client, clock, marks, item, wrote) => {
        if (marks !== runMarks) {
          runMarks = marks;
          runKey = marksKey(marks);
        }
        if (wrote !== runWrote) {
          runWrote = wrote;
          wroteKey = wrote === marks ? runKey : marksKey(wrote);
        }
        tokens.push({
          client,
          clock,
          key: text,
          length: text.length,
          marks: runKey,
          node: { kind: "text", marks, text },
          own: this.own.has(client),
          ...(wroteKey === runKey || this.own.has(client) ? {} : { wroteMarks: wroteKey }),
        });
        order?.origins.push({
          child: childOf(item),
          origin:
            clock > item.id.clock
              ? { client, clock: clock - 1 }
              : pastFormats(this.transaction.doc, item.origin, -1),
          rightOrigin: pastFormats(this.transaction.doc, item.rightOrigin, 1),
        });
      },
      (type, item) => {
        if (this.blockIdBefore(type) !== undefined) return false;
        const node = this.elementBefore(type);
        const { id } = item;
        tokens.push({
          client: id.client,
          clock: id.clock,
          key: inlineKey(node.nodeName, node.attributes),
          length: 1,
          node,
          own: this.own.has(id.client),
        });
        order?.origins.push({
          child: places.get(item) ?? -1,
          origin: item.origin,
          rightOrigin: item.rightOrigin,
        });
        return true;
      },
      skip,
      formats
    );
    return read ? tokens : undefined;
  }

  /**
   * Hands `text` each character of `element`'s texts as it stood before the transaction, as
   * `textBefore` reads them, and `inline` each child element visible before it, in order, until
   * `inline` answers false, and `skip` each run of characters of a text visible before it that
   * was not. Answers whether it read every child.
   */
  private contentBefore(
    element: Y.XmlElement,
    text: TextVisit,
    inline: (type: Y.XmlElement, item: Y.Item) => boolean,
    skip?: Skip,
    formats?: ReadonlyMap<string, RemovedFormat>
  ): boolean {
    for (let child = element._start; child !== null; child = child.right) {
      const type = this.typeBefore(child);
      if (type instanceof Y.XmlText) this.textBefore(type, text, skip, formats);
      else if (type instanceof Y.XmlElement && !inline(type, child)) return false;
    }
    return true;
  }

  /** What `item` holds, where it was visible before the transaction; each call walks one item. */
  private typeBefore(item: Y.Item): Y.AbstractType<unknown> | undefined {
    carryWork.walked += 1;
    if (!this.visibleBefore(item) || !(item.content instanceof Y.ContentType)) return undefined;
    return item.content.type;
  }

  /**
   * Hands `visit` each character of `text` that was visible before the transaction and that no
   * compensating delete the page has not written yet names, a code point at a time (Yjs never
   * keeps half of a surrogate pair in an item), with the marks the format items visible before it
   * gave it, read as `YText.toDelta` reads formatting, the item that holds it, and its look as
   * its writer wrote it: read with each format item of `formats`, which the page removed, standing
   * where it stood, and the same marks object where there is none. `skip` takes each run of
   * characters that is not one of those.
   */
  private textBefore(
    text: Y.XmlText,
    visit: TextVisit,
    skip?: Skip,
    formats?: ReadonlyMap<string, RemovedFormat>
  ): void {
    const current = new Map<string, unknown>();
    let marks: Marks = {};
    // The writer's look follows `current` until the first format item the page removed.
    let wrote: Map<string, unknown> | undefined;
    let wroteMarks: Marks = marks;
    const setWrote = (key: string, value: unknown) => {
      wrote ??= new Map(current);
      if (value === null) wrote.delete(key);
      else wrote.set(key, value);
      wroteMarks = Object.fromEntries(wrote);
    };
    for (let item = text._start; item !== null; item = item.right) {
      carryWork.walked += 1;
      const content = item.content;
      const { client, clock } = item.id;
      if (!this.visibleBefore(item)) {
        if (formats !== undefined && content instanceof Y.ContentFormat) {
          const format = formats.get(`${client}:${clock}`);
          if (format !== undefined) setWrote(format.key, format.value);
        } else if (formats !== undefined && content instanceof Y.ContentDeleted) {
          for (let at = clock; at < clock + content.len; at++) {
            const format = formats.get(`${client}:${at}`);
            if (format !== undefined) setWrote(format.key, format.value);
          }
        }
        if (!(content instanceof Y.ContentFormat)) skip?.(client, clock, item.length, item);
        continue;
      }
      if (content instanceof Y.ContentFormat) {
        const value: unknown = content.value;
        if (value === null) current.delete(content.key);
        else current.set(content.key, value);
        marks = Object.fromEntries(current);
        if (wrote === undefined) wroteMarks = marks;
        else setWrote(content.key, value);
      } else if (content instanceof Y.ContentString) {
        let offset = 0;
        for (const character of content.str) {
          if (this.unwritten.has(client, clock + offset)) {
            skip?.(client, clock + offset, character.length, item);
          } else {
            visit(character, client, clock + offset, marks, item, wroteMarks);
          }
          offset += character.length;
        }
      }
    }
  }

  /** `element` with its attributes and content as they stood before the transaction. */
  private elementBefore(element: Y.XmlElement): Extract<CarriedNode, { kind: "element" }> {
    const attributes: Record<string, unknown> = {};
    for (const key of element._map.keys()) {
      const entry = this.entryBefore(element, key);
      if (entry !== undefined) attributes[key] = lastValue(entry);
    }
    const children: CarriedNode[] = [];
    this.contentBefore(
      element,
      (text, _client, _clock, marks) => appendNode(children, text, marks),
      (type) => {
        children.push(this.elementBefore(type));
        return true;
      }
    );
    return { attributes, children, kind: "element", nodeName: element.nodeName };
  }

  /**
   * `target`'s characters and inline nodes after the transaction: the live ones, and those this
   * transaction inserted and deleted, which its writer copied and then removed: with their content
   * where the frame kept it, and as wildcards where they arrived as a collected tombstone.
   */
  private targetTokens(target: Y.XmlElement, replacer: number | undefined): TargetToken[] {
    const tokens: TargetToken[] = [];
    let offset = 0;
    for (let child = target._start; child !== null; child = child.right) {
      carryWork.walked += 1;
      const fresh = this.fresh(child);
      if ((child.deleted && !fresh) || !(child.content instanceof Y.ContentType)) continue;
      const type = child.content.type;
      if (type instanceof Y.XmlText) {
        offset = this.targetText(type, offset, tokens, replacer);
      } else if (type instanceof Y.XmlElement) {
        const live = !child.deleted;
        tokens.push({
          client: child.id.client,
          clock: child.id.clock,
          fresh,
          key: inlineKey(type.nodeName, entriesOf(type, live)),
          length: 1,
          live,
          offset,
        });
        if (live) offset += 1;
      }
    }
    return tokens;
  }

  /**
   * Appends `text`'s characters to `tokens`, each with the marks the live format items before it
   * give it, read as `YText.toDelta` reads formatting, and its marks as the copy wrote them: from
   * the format items there before the transaction and the replacer's own that were not written
   * later, readable even where a later edit deleted them, so a format item written later, or one
   * of another writer than `replacer`, which sets marks by place, never stands for the copy's.
   * After one of the replacer's fresh items that came in collected, which may have been her
   * format item of any key, only the keys a readable format item of hers sets again are known: the
   * live value of any other may be her later edit's, another writer's, or the absence of hers that
   * another writer deleted. A token whose live look a format item of another writer than
   * `replacer` sets, one this transaction added or one that stood before it, is `foreign`.
   */
  private targetText(
    text: Y.XmlText,
    from: number,
    tokens: TargetToken[],
    replacer: number | undefined
  ): number {
    let offset = from;
    const current = new Map<string, unknown>();
    let marks = marksKey({});
    const own = new Map<string, unknown>();
    let known: Set<string> | undefined;
    // The keys whose live value a format item of another writer than `replacer` set.
    const foreign = new Set<string>();
    let copyLook: Pick<TargetToken, "copyMarks" | "known"> | undefined;
    const lookOfCopy = (): Pick<TargetToken, "copyMarks" | "known"> => {
      if (copyLook !== undefined) return copyLook;
      const values: Record<string, unknown> = {};
      for (const [key, value] of own) {
        if ((known === undefined || known.has(key)) && value !== null) values[key] = value;
      }
      copyLook = {
        copyMarks: marksKey(values),
        ...(known === undefined ? {} : { known: [...known] }),
      };
      return copyLook;
    };
    for (let item = text._start; item !== null; item = item.right) {
      carryWork.walked += 1;
      const content = item.content;
      const fresh = this.fresh(item);
      const live = !item.deleted;
      if (!live && !fresh) continue;
      const { client, clock } = item.id;
      const copied = !fresh || (client === replacer && !writtenLater(this.transaction, item));
      if (content instanceof Y.ContentFormat) {
        const value: unknown = content.value;
        if (copied) {
          own.set(content.key, value);
          known?.add(content.key);
        }
        copyLook = undefined;
        if (!live) continue;
        if (value === null) current.delete(content.key);
        else current.set(content.key, value);
        if (client !== replacer) foreign.add(content.key);
        else foreign.delete(content.key);
        marks = marksKey(Object.fromEntries(current));
      } else if (content instanceof Y.ContentString) {
        const later = writtenLater(this.transaction, item);
        let at = 0;
        for (const character of content.str) {
          tokens.push({
            client,
            clock: clock + at,
            fresh,
            key: character,
            later,
            length: character.length,
            live,
            marks,
            offset,
            ...(copied ? lookOfCopy() : {}),
            ...(foreign.size > 0 ? { foreign: true } : {}),
          });
          at += character.length;
          if (live) offset += character.length;
        }
      } else if (content instanceof Y.ContentDeleted) {
        if (fresh && client === replacer) {
          known = new Set();
          copyLook = undefined;
        }
        for (let at = 0; at < content.len; at++) {
          tokens.push({ client, clock: clock + at, fresh, key: WILDCARD, length: 1, live, offset });
        }
      }
    }
    return offset;
  }

  /**
   * Records what each replacer had seen of each client: a character an alignment matched to a
   * character the replacer inserted, and an item an item of the replacer this transaction added
   * names as its origin or right origin (yjs `Item.js`, `integrate`). The page's own clients' go to
   * `evidence`, every other writer's to `otherEvidence`.
   */
  private gatherEvidence(
    aligned: readonly MatchedUnit[],
    holders: ReadonlySet<Y.XmlElement>,
    blocks: ReadonlySet<Y.XmlElement>
  ): void {
    const replacers = new Set<number>();
    const note = (replacer: number, evidence: Evidence): void => {
      const store = this.own.has(evidence.client) ? this.evidence : this.otherEvidence;
      const known = store.get(replacer);
      if (known === undefined) store.set(replacer, [evidence]);
      else known.push(evidence);
    };
    for (const unit of aligned) {
      if (unit.replacer !== undefined) replacers.add(unit.replacer);
      unit.matches.forEach((index, at) => {
        const token = unit.tokens[at];
        const matched = index < 0 ? undefined : unit.targetTokens[index];
        if (matched === undefined || !matched.fresh) return;
        note(matched.client, {
          client: token.client,
          clock: token.clock + token.length - 1,
          replacerClock: matched.clock,
        });
      });
    }
    // The writers of the twins that take the page's attributes and its added blocks.
    const owners = [...holders, ...[...blocks].map((block) => block._item?.parent)];
    for (const holder of owners) {
      if (!(holder instanceof Y.XmlElement)) continue;
      const blockId = this.blockIdBefore(holder);
      const twin = blockId === undefined ? undefined : this.twin(blockId, holder);
      const replacer = twin === undefined ? undefined : this.replacer(twin);
      if (replacer !== undefined) replacers.add(replacer);
    }
    for (const { record, target } of aligned) {
      for (const { blockId } of record?.attributes ?? []) {
        const twin = this.twin(blockId, target);
        const replacer = twin === undefined ? undefined : this.replacer(twin);
        if (replacer !== undefined) replacers.add(replacer);
      }
    }
    scanNewStructs(
      this.transaction,
      (struct) => {
        if (!(struct instanceof Y.Item)) return false;
        for (const named of [struct.origin, struct.rightOrigin]) {
          if (named !== null) {
            note(struct.id.client, {
              client: named.client,
              clock: named.clock,
              replacerClock: struct.id.clock,
            });
          }
        }
        return false;
      },
      replacers
    );
  }

  /**
   * b(U, p): the highest clock of client `client` that `replacer` is shown to have held by
   * `copyClock`, read from `store`, the page's own clients' evidence unless named. Evidence from
   * the replacer's items above the copy's clock does not count. -1 where nothing shows it.
   */
  private boundary(
    replacer: number | undefined,
    copyClock: number,
    client: number,
    store: ReadonlyMap<number, readonly Evidence[]> = this.evidence
  ): number {
    let boundary = -1;
    for (const evidence of replacer === undefined ? [] : (store.get(replacer) ?? [])) {
      if (evidence.client === client && evidence.replacerClock <= copyClock) {
        boundary = Math.max(boundary, evidence.clock);
      }
    }
    return boundary;
  }

  /**
   * The copy's clock for an element that holds other units: its own clocks and those of the
   * aligned units under it that the same writer copied.
   */
  private holderClock(
    holder: Y.XmlElement,
    twin: Y.XmlElement,
    replacer: number | undefined,
    aligned: readonly AlignedUnit[]
  ): number {
    let clock = this.elementClock(twin, replacer);
    for (const unit of aligned) {
      if (unit.replacer !== replacer) continue;
      for (let type: unknown = unit.element; type instanceof Y.XmlElement; ) {
        if (type === holder) clock = Math.max(clock, unit.copyClock);
        type = type._item?.parent;
      }
    }
    return clock;
  }

  /**
   * The page's own characters and inline nodes of `unit` above the boundary that the alignment
   * left unmatched, each run placed after the counterpart of the nearest matched one to its left.
   * A character the page's Undo put back where it had deleted a logged one is not carried where
   * the update holds a spare equal one, in content and marks, that no token matched, no delete
   * takes and the replacer did not write after its copy (`later`): the replacer's copy of the one
   * it puts back, which the Undo placed elsewhere. A letter written after the copy is no copy,
   * though y-prosemirror's diff can give it the copied letter's look.
   * Nor is a character whose marks name its author, where such a spare stands anywhere in the
   * update: the replacer copied it, and the alignment paired the letters around it otherwise.
   * Without an authorship mark, a spare equal to it can be another writer's letter, so it is
   * carried. A character the page's own transaction wrote is read in the look that transaction
   * wrote it with (`DeletionLog.writtenLook`): a Yjs format cleanup the page runs after another
   * writer's edit can drop the format items that named its author since.
   * A character of the replacer's that the alignment matched to another writer's in
   * other marks counts as a spare too: the alignment ranks another writer's match above equal
   * marks, so that writer's equal letter beside the page's takes the replacer's copy of the
   * page's, wherever the page's letters stand after its edits wrote them again. A letter the
   * page typed again, written after a deliberate delete in the textblock where it holds or deleted
   * another of the same content, takes such a copy only from beside it, from the other writer's
   * letter with no matched one between them: one matched elsewhere copies that other letter, or
   * her paste of it, not the one the page typed again.
   * In a unit that took the fallback, which matches nothing, the spares of a look are
   * only the copy's letters beyond those the unit's letters of that look account for
   * (`keepSurplus`).
   */
  private lostRuns(unit: AlignedUnit): CarryRun[] {
    const runs: { offset: number; content: CarriedNode[] }[] = [];
    const sources = carryRecord.carried === undefined ? undefined : ([] as ItemId[][]);
    let anchor = 0;
    const boundaries = new Map<number, number>();
    const boundary = (client: number): number => {
      let known = boundaries.get(client);
      if (known === undefined) {
        const store = this.own.has(client) ? this.evidence : this.otherEvidence;
        known = this.boundary(unit.replacer, unit.copyClock, client, store);
        boundaries.set(client, known);
      }
      return known;
    };
    let spare: LookCounts | undefined;
    // The replacer's letters the alignment matched to another writer's in other marks, each by
    // the place of that writer's letter in the unit, and those places by look.
    let unlike: Map<number, number> | undefined;
    let unlikeByLook: Map<string, number[]> | undefined;
    let nextMatched: Int32Array | undefined;
    let lastMatched = -1;
    const takeUnlike = (token: UnitCharacter, look: string, at: number, anywhere: boolean) => {
      if (unlike === undefined || unlikeByLook === undefined) {
        unlike = new Map();
        unlikeByLook = new Map();
        for (let place = 0; place < unit.matches.length; place++) {
          const index = unit.matches[place];
          const matched = index < 0 ? undefined : unit.targetTokens[index];
          const { marks, own } = unit.tokens[place];
          if (matched === undefined || own || marks === matched.marks) continue;
          if (!matched.live || !matched.fresh || matched.client !== unit.replacer) continue;
          unlike.set(place, index);
          const looked = `${matched.marks}\u0000${matched.key}`;
          const places = unlikeByLook.get(looked);
          if (places === undefined) unlikeByLook.set(looked, [place]);
          else places.push(place);
        }
      }
      if (unlike.size === 0) return false;
      if (anywhere) {
        const places = unlikeByLook.get(`${look}\u0000${token.key}`) ?? [];
        for (let place = places.pop(); place !== undefined; place = places.pop()) {
          if (unlike.delete(place)) return true;
        }
        return false;
      }
      if (nextMatched === undefined) {
        nextMatched = new Int32Array(unit.matches.length);
        let next = -1;
        for (let place = unit.matches.length - 1; place >= 0; place--) {
          nextMatched[place] = next;
          if (unit.matches[place] >= 0) next = place;
        }
      }
      // Beside it: the nearest matched letter on either side, with none matched between.
      for (const place of [lastMatched, nextMatched[at]]) {
        const index = place < 0 ? undefined : unlike.get(place);
        if (index === undefined) continue;
        const { key, marks } = unit.targetTokens[index];
        if (key !== token.key || marks !== look) continue;
        unlike.delete(place);
        return true;
      }
      return false;
    };
    // How many letters of each content the page holds of its own, visible before the transaction
    // or deleted by it deliberately, whatever their looks: y-prosemirror's diff moves looks by
    // place.
    let ownLetters: Map<string, number> | undefined;
    const anotherOfIts = (token: UnitCharacter): boolean => {
      if (ownLetters === undefined) {
        const letters = new Map<string, number>();
        for (const { key, node, own } of unit.tokens) {
          if (own && node.kind === "text") letters.set(key, (letters.get(key) ?? 0) + 1);
        }
        for (const { content, id } of unit.logged) {
          if (this.own.has(id.client)) letters.set(content, (letters.get(content) ?? 0) + 1);
        }
        ownLetters = letters;
      }
      return (ownLetters.get(token.key) ?? 0) > 1;
    };
    const takeSpare = (
      token: UnitCharacter,
      look: string,
      at: number,
      afterDelete: boolean
    ): SparedLetter["pool"] | undefined => {
      if (spare === undefined) {
        const { matches, replacer, targetTokens } = unit;
        const taken = new Uint8Array(targetTokens.length);
        for (const index of matches) {
          if (index >= 0) taken[index] = 1;
        }
        const deleted = new Set(unit.deletes.map(({ id }) => `${id.client}:${id.clock}`));
        const pool = new LookCounts();
        for (let place = 0; place < targetTokens.length; place++) {
          const { client, clock, fresh, key, later, live, marks } = targetTokens[place];
          if (taken[place] === 1 || !live || !fresh || client !== replacer || later === true) {
            continue;
          }
          if (deleted.size === 0 || !deleted.has(`${client}:${clock}`)) pool.add(key, marks);
        }
        if (unit.fallback !== undefined) this.keepSurplus(unit, pool, boundary);
        spare = pool;
      }
      if (spare.take(token.key, look)) return "spare";
      // A letter the page wrote after a deliberate delete in the textblock, where it has another of
      // its content, was typed again: it takes only the copy beside it.
      const anywhere = !afterDelete || !anotherOfIts(token);
      return takeUnlike(token, look, at, anywhere) ? "unlike" : undefined;
    };
    unit.tokens.forEach((token, at) => {
      const index = unit.matches[at];
      if (index >= 0) {
        const matched = unit.targetTokens[index];
        anchor = matched.live ? matched.offset + matched.length : matched.offset;
        lastMatched = at;
        return;
      }
      if (!token.own || token.clock <= boundary(token.client)) return;
      const { node } = token;
      const restored = node.kind === "text" && this.log.restored(token);
      const written = node.kind === "text" ? this.log.writtenLook(token) : undefined;
      const copied =
        restored ||
        (node.kind === "text" &&
          authored(written === undefined ? node.marks : (JSON.parse(written) as Marks)));
      const look = written ?? token.marks ?? marksKey({});
      const afterDelete = !restored && written !== undefined;
      const pool = copied ? takeSpare(token, look, at, afterDelete) : undefined;
      if (pool !== undefined) {
        if (!restored || pool === "unlike") {
          carryWork.spared?.push({ client: token.client, clock: token.clock, pool });
        }
        return;
      }
      let run = runs.at(-1);
      if (run?.offset !== anchor) {
        run = { content: [], offset: anchor };
        runs.push(run);
        sources?.push([]);
      }
      sources?.at(-1)?.push({ client: token.client, clock: token.clock });
      if (node.kind === "text") appendNode(run.content, node.text, node.marks);
      else run.content.push(node);
    });
    if (sources !== undefined) carryRecord.carried?.push(...sources);
    return runs;
  }

  /**
   * Takes out of `spare`, the spare letters of a unit that took the fallback, one for each letter
   * of the unit's element that her copy may hold: every one visible before the transaction but
   * the page's own above its boundary, which are the letters a spare would stand for, and every
   * one deleted before it, from the page's log or kept by Yjs in its look, or, where Yjs collected
   * it and the log does not name it, one of every look. A child of the element Yjs collected whole
   * may have held any number of letters, so it leaves no spare at all. A boundary shows what she
   * had, never what she lacked, and a delete the log does not hold may be another writer's that
   * she never saw. With no match, every letter of the copy would read as a spare, and the page's
   * unseen letters equal to ones she copied would be left out.
   */
  private keepSurplus(
    unit: AlignedUnit,
    spare: LookCounts,
    boundary: (client: number) => number
  ): void {
    if (spare.size === 0) return;
    // The count leans to carrying: a letter counted that she never held can make one of the
    // page's letters read twice, but one left out that she held would lose a typed letter.
    for (const { client, clock, key, marks, own } of unit.tokens) {
      if (!own || clock <= boundary(client)) spare.take(key, marks);
    }
    for (const { content, marks } of unit.logged) spare.take(content, marks);
    if (unit.element === undefined) return;
    const logged = new Set(unit.logged.map(({ id }) => `${id.client}:${id.clock}`));
    const formats = this.log.removedFormats(unit.targetBlockId);
    for (let child = unit.element._start; child !== null; child = child.right) {
      carryWork.walked += 1;
      const { content } = child;
      if (content instanceof Y.ContentType && content.type instanceof Y.XmlText) {
        this.takeDeleted(content.type, logged, formats, spare);
      } else if (content instanceof Y.ContentDeleted && !this.fresh(child)) {
        spare.takeFromEvery(Number.POSITIVE_INFINITY);
        return;
      }
    }
  }

  /**
   * Takes out of `spare` one letter for each of `text`'s letters deleted before the transaction,
   * or by a compensating delete the page has not written yet, whose item `logged` does not name:
   * where Yjs kept its content, in the look the format items Yjs kept before it give it, and where
   * Yjs collected it, one of every look, but for a format item the page removed (`formats`).
   */
  private takeDeleted(
    text: Y.XmlText,
    logged: ReadonlySet<string>,
    formats: ReadonlyMap<string, RemovedFormat>,
    spare: LookCounts
  ): void {
    const current = new Map<string, unknown>();
    let marks = marksKey({});
    for (let item = text._start; item !== null; item = item.right) {
      carryWork.walked += 1;
      const { content } = item;
      if (this.fresh(item)) continue;
      const { client, clock } = item.id;
      if (content instanceof Y.ContentFormat) {
        const value: unknown = content.value;
        if (value === null) current.delete(content.key);
        else current.set(content.key, value);
        marks = marksKey(Object.fromEntries(current));
      } else if (content instanceof Y.ContentString) {
        const visible = this.visibleBefore(item);
        let offset = 0;
        for (const character of content.str) {
          const at = clock + offset;
          offset += character.length;
          if (visible && !this.unwritten.has(client, at)) continue;
          if (!logged.has(`${client}:${at}`)) spare.take(character, marks);
        }
      } else if (content instanceof Y.ContentDeleted) {
        if (logged.size === 0 && formats.size === 0) {
          spare.takeFromEvery(content.len);
          continue;
        }
        for (let at = clock; at < clock + content.len; at++) {
          const id = `${client}:${at}`;
          if (!logged.has(id) && !formats.has(id)) spare.takeFromEvery(1);
        }
      }
    }
  }

  /**
   * The page's own attribute entries on the replaced elements that were visible before the
   * transaction, above the boundary, whose value the element's twin does not hold.
   */
  private attributes(
    holders: ReadonlySet<Y.XmlElement>,
    aligned: readonly AlignedUnit[]
  ): AttributeCarry[] {
    const attributes: AttributeCarry[] = [];
    for (const holder of holders) {
      if (!this.replaced(holder)) continue;
      const blockId = this.blockIdBefore(holder);
      const twin = blockId === undefined ? undefined : this.twin(blockId, holder);
      if (blockId === undefined || twin === undefined || !this.heldByContainer(holder)) continue;
      const replacer = this.replacer(twin);
      const copyClock = this.holderClock(holder, twin, replacer, aligned);
      for (const key of holder._map.keys()) {
        const entry = this.entryBefore(holder, key);
        if (entry === undefined || !this.own.has(entry.id.client)) continue;
        if (entry.id.clock <= this.boundary(replacer, copyClock, entry.id.client)) continue;
        const value = lastValue(entry);
        if (stableJson(twin.getAttribute(key)) === stableJson(value)) continue;
        attributes.push({ blockId, key, value });
      }
    }
    return attributes;
  }

  /**
   * The blocks the page added under a replaced element: a block whose block id no live element
   * holds, and none of whose elements holds a live block id. A block that does hold one is the
   * page's copy of content that lives on, as its own Tab or Shift-Tab writes it: the content goes
   * where its own twin is, and carrying the copy would repeat it. Each is placed after the twin
   * of the nearest sibling to its left that has one in the element's twin, or first.
   */
  private blocks(added: ReadonlySet<Y.XmlElement>, aligned: readonly AlignedUnit[]): BlockCarry[] {
    const parents = new Set<Y.XmlElement>();
    for (const block of added) {
      const parent = block._item?.parent;
      if (parent instanceof Y.XmlElement) parents.add(parent);
    }
    const carries: BlockCarry[] = [];
    for (const parent of parents) {
      if (!this.replaced(parent)) continue;
      const parentBlockId = this.blockIdBefore(parent);
      const twin = parentBlockId === undefined ? undefined : this.twin(parentBlockId, parent);
      if (parentBlockId === undefined || twin === undefined || !this.heldByContainer(parent)) {
        continue;
      }
      const replacer = this.replacer(twin);
      const copyClock = this.holderClock(parent, twin, replacer, aligned);
      const places = liveChildIndexes(twin);
      let index = 0;
      for (let child = parent._start; child !== null; child = child.right) {
        const type = this.typeBefore(child);
        if (!(type instanceof Y.XmlElement)) continue;
        const blockId = this.blockIdBefore(type);
        const place = blockId === undefined ? undefined : places.get(blockId);
        if (place !== undefined) {
          index = place + 1;
          continue;
        }
        if (
          !added.has(type) ||
          blockId === undefined ||
          this.twin(blockId, type) !== undefined ||
          this.holdsLiveBlockId(type) ||
          child.id.clock <= this.boundary(replacer, copyClock, child.id.client)
        ) {
          continue;
        }
        const last = carries.at(-1);
        const node = this.elementBefore(type);
        if (last?.parentBlockId === parentBlockId && last.index === index) {
          carries[carries.length - 1] = { ...last, nodes: [...last.nodes, node] };
        } else {
          carries.push({ index, nodes: [node], parentBlockId });
        }
      }
    }
    return carries;
  }

  /** Whether an element under `element`, as it stood before the transaction, holds a live block id. */
  private holdsLiveBlockId(element: Y.XmlElement): boolean {
    for (let child = element._start; child !== null; child = child.right) {
      const type = this.typeBefore(child);
      if (!(type instanceof Y.XmlElement)) continue;
      const blockId = this.blockIdBefore(type);
      if (blockId !== undefined && this.twin(blockId, type) !== undefined) return true;
      if (this.holdsLiveBlockId(type)) return true;
    }
    return false;
  }
}

/** Takes a run of a unit's characters that were not visible before a transaction, and its item. */
type Skip = (client: number, clock: number, length: number, item: Y.Item) => void;

/**
 * Takes a character of a unit's text, with its id, its marks, the item that holds it, and its
 * look as its writer wrote it (`marks` itself where the page removed no format item before it).
 */
type TextVisit = (
  character: string,
  client: number,
  clock: number,
  marks: Marks,
  item: Y.Item,
  wrote: Marks
) => void;

/**
 * How many characters or inline nodes of each look a pool holds, by marks and then content: the
 * carry asks only whether one of a look is left, so a take costs no walk of the pool. A take from
 * every look at once (`takeFromEvery`) leaves one of a look only where its count passes them all.
 */
class LookCounts {
  private readonly counts = new Map<string | undefined, Map<string, number>>();
  private total = 0;
  private everyLook = 0;

  /** How many the pool holds, before the takes from every look. */
  get size(): number {
    return this.total;
  }

  add(key: string, marks: string | undefined): void {
    let keys = this.counts.get(marks);
    if (keys === undefined) {
      keys = new Map();
      this.counts.set(marks, keys);
    }
    keys.set(key, (keys.get(key) ?? 0) + 1);
    this.total += 1;
  }

  /** Takes one of `key` in `marks` out of the pool, answering whether one was left. */
  take(key: string, marks: string | undefined): boolean {
    const keys = this.counts.get(marks);
    const left = keys?.get(key) ?? 0;
    if (keys === undefined || left <= this.everyLook) return false;
    keys.set(key, left - 1);
    this.total -= 1;
    return true;
  }

  /** Takes `count` of every look out of the pool, where so many are left. */
  takeFromEvery(count: number): void {
    this.everyLook += count;
  }
}

/**
 * The nearest live token of `target` from `from` on in `step`'s direction that `deleted` does not
 * hold, as the item a logged character stands beside once the carry deleted those, or `null` at
 * the target's start or end.
 */
function visibleNeighbour(
  target: readonly TargetToken[],
  from: number,
  step: 1 | -1,
  deleted: ReadonlySet<number>
): ItemId | null {
  for (let at = from; at >= 0 && at < target.length; at += step) {
    const token = target[at];
    if (token.live && !deleted.has(at)) return { client: token.client, clock: token.clock };
  }
  return null;
}

/** The index of each live child element of `element` that holds a block id, by that id. */
function liveChildIndexes(element: Y.XmlElement): Map<string, number> {
  const indexes = new Map<string, number>();
  let index = 0;
  for (let child = element._start; child !== null; child = child.right) {
    carryWork.walked += 1;
    if (child.deleted || !child.countable) continue;
    if (child.content instanceof Y.ContentType && child.content.type instanceof Y.XmlElement) {
      const blockId: unknown = child.content.type.getAttribute(BLOCK_ID_ATTR);
      if (typeof blockId === "string" && !indexes.has(blockId)) indexes.set(blockId, index);
    }
    index += child.length;
  }
  return indexes;
}

/** The root type `type` lies in. */
export function rootOf(type: Y.XmlFragment): Y.XmlFragment {
  let root = type;
  while (root._item !== null && root._item.parent instanceof Y.XmlFragment) {
    root = root._item.parent;
  }
  return root;
}

/** Whether `element` lies inside `container`. */
function holds(container: Y.XmlElement, element: Y.XmlElement): boolean {
  for (let parent: unknown = element._item?.parent; parent instanceof Y.XmlElement; ) {
    if (parent === container) return true;
    parent = parent._item?.parent;
  }
  return false;
}

/** The first live element under `container`, in document order, that holds `blockId`. */
function liveDescendant(container: Y.XmlElement, blockId: string): Y.XmlElement | undefined {
  for (let item = container._start; item !== null; item = item.right) {
    const child = liveElementOf(item);
    if (child === undefined) continue;
    if (child.getAttribute(BLOCK_ID_ATTR) === blockId) return child;
    const inner = liveDescendant(child, blockId);
    if (inner !== undefined) return inner;
  }
  return undefined;
}

/** The element `item` holds while it is live, if it holds one; each call walks one item. */
function liveElementOf(item: Y.Item): Y.XmlElement | undefined {
  carryWork.walked += 1;
  if (item.deleted || !(item.content instanceof Y.ContentType)) return undefined;
  const type = item.content.type;
  return type instanceof Y.XmlElement ? type : undefined;
}

/**
 * The origin `id` of a character in `doc`, where it names no format item; else the nearest item
 * past the format items there, in the direction `step` (-1 for a left origin, 1 for a right one),
 * by its code unit next to them. A character stands after its left origin and before its right
 * one, so after, or before, that item too; a format item is neither a token nor a hidden run, by
 * which `ownGap` reads a place. `id` itself where only format items lie past it.
 */
function pastFormats(doc: Y.Doc, id: Y.ID | null, step: -1 | 1): ItemId | null {
  if (id === null) return null;
  const named = Y.getItem(doc.store, id);
  if (!(named instanceof Y.Item) || !(named.content instanceof Y.ContentFormat)) return id;
  let item: Y.Item | null = named;
  while (item !== null && item.content instanceof Y.ContentFormat) {
    carryWork.walked += 1;
    item = step < 0 ? item.left : item.right;
  }
  if (item === null) return id;
  return {
    client: item.id.client,
    clock: step < 0 ? item.id.clock + item.length - 1 : item.id.clock,
  };
}

/**
 * Whether `item`'s writer wrote it before an item already there that it did not write with it,
 * after its copy, where the replacer typed into the copy it wrote: its right origin names one of
 * its own of a lower clock, or another client's that `transaction` brought, which came into that
 * copy only after it. Another client's item that stood there before `transaction` stood there
 * before the copy too: a copy written into an existing element, as a promotion writes the header
 * row, keeps that element's own items, and the letters it writes stand before them.
 */
function writtenLater(transaction: Y.Transaction, { id, rightOrigin }: Y.Item): boolean {
  if (rightOrigin === null) return false;
  if (rightOrigin.client === id.client) return rightOrigin.clock < id.clock;
  return rightOrigin.clock >= (transaction.beforeState.get(rightOrigin.client) ?? 0);
}

/**
 * An element's attributes after the transaction: the live ones, or for an element this
 * transaction inserted and deleted, the entries it wrote, whose content GC has not taken yet.
 */
function entriesOf(element: Y.XmlElement, live: boolean): Record<string, unknown> {
  const attributes: Record<string, unknown> = {};
  for (const [key, entry] of element._map) {
    if (live ? !entry.deleted : entry.content.getContent().length > 0) {
      attributes[key] = lastValue(entry);
    }
  }
  return attributes;
}

/** The content an inline node is compared by: its name and its attributes. */
function inlineKey(nodeName: string, attributes: Readonly<Record<string, unknown>>): string {
  return `<${nodeName} ${stableJson(attributes)}>`;
}

/** Appends `text` to `nodes`, joining it to a last text node of the same marks. */
function appendNode(nodes: CarriedNode[], text: string, marks: Marks): void {
  const last = nodes.at(-1);
  if (last?.kind === "text" && stableJson(last.marks) === stableJson(marks)) {
    nodes[nodes.length - 1] = { ...last, text: last.text + text };
  } else {
    nodes.push({ kind: "text", marks, text });
  }
}
