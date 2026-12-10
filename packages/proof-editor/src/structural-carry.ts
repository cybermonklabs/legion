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
 * transaction of its own after this one ends; this module only reads.
 */

import * as Y from "yjs";
import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";

/**
 * The elements whose replacement carries the text under them: a list item, a table row and a
 * header row. A top-level paragraph that moves carries nothing.
 */
const CONTAINERS: Readonly<Record<string, true>> = {
  list_item: true,
  table_header_row: true,
  table_row: true,
};

/**
 * The key of a target character that arrived as a collected tombstone (`ContentDeleted`): its
 * content is gone, so it matches any character. No character's key is empty.
 */
const WILDCARD = "";

/** A Yjs item id, kept as numbers: an `Item` can be merged into its left neighbour at any time. */
export interface ItemId {
  readonly client: number;
  readonly clock: number;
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

/** The runs to insert into the live textblock that holds a replaced unit's block id. */
export interface UnitCarry {
  readonly targetBlockId: string;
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

/** One item to delete by its id: one character (`length` UTF-16 code units) or one element. */
export interface CarryDelete {
  readonly id: ItemId;
  readonly length: number;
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
}

/** A list item or row the page deleted deliberately, and when. */
export interface LoggedElement {
  readonly blockId: string;
  readonly at: number;
}

/** A character the page deleted deliberately inside an element it kept, and when. */
export interface LoggedCharacter {
  readonly content: string;
  readonly unitBlockId: string;
  /** The unit's own item, which a delete set names when a transaction deletes the unit. */
  readonly unit: ItemId;
  /** The visible characters it stood between, `null` at the unit's start or end. */
  readonly before: ItemId | null;
  readonly after: ItemId | null;
  readonly at: number;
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
}

/** The page's pending records of moves in two transactions, as `planCarry` reads them. */
export interface PendingMoves {
  readonly size: number;
  /** Whether `blockId` names a record's unit or container. */
  hasBlockId(blockId: string): boolean;
  record(unitBlockId: string): PendingMoveRecord | undefined;
}

/**
 * The work `planCarry` has done since `resetCarryWork`, for tests: the transactions that passed
 * its fast path, the items of the document it walked, the structs a transaction added that it
 * scanned for block ids, and the alignments it ran.
 */
export const carryWork = { alignments: 0, passed: 0, scanned: 0, walked: 0 };

export function resetCarryWork(): void {
  carryWork.alignments = 0;
  carryWork.passed = 0;
  carryWork.scanned = 0;
  carryWork.walked = 0;
}

/**
 * Plans the carry of `transaction`, a remote transaction, read inside `afterTransaction` before
 * Yjs collects what it deleted. `ownClients` holds every client id the page's document has had,
 * since Yjs gives a document a new one while it stays open. Answers undefined when the
 * transaction took nothing from the page.
 */
export function planCarry(
  transaction: Y.Transaction,
  ownClients: ReadonlySet<number>,
  deletionLog: DeletionLog,
  pendingMoves: PendingMoves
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
  return new Carry(transaction, ownClients).plan();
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
  forEachNewStruct(transaction, (struct) => {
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
function forEachNewStruct(
  transaction: Y.Transaction,
  visit: (struct: Y.Item | Y.GC) => boolean,
  clients: Iterable<number> = transaction.afterState.keys()
): void {
  for (const client of clients) {
    const from = transaction.beforeState.get(client) ?? 0;
    const structs = transaction.doc.store.clients.get(client);
    if ((transaction.afterState.get(client) ?? 0) <= from || structs === undefined) continue;
    for (let index = Y.findIndexSS(structs, from); index < structs.length; index++) {
      carryWork.scanned += 1;
      if (visit(structs[index])) return;
    }
  }
}

/** The block id `struct` makes an element's current `blockId`, if it does. */
function writtenBlockId(struct: Y.Item | Y.GC): string | undefined {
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

/** JSON with every object's keys sorted, so two equal values read the same. */
function stableJson(value: unknown): string {
  return JSON.stringify(value, (_key, inner: unknown) =>
    inner !== null && typeof inner === "object" && !Array.isArray(inner)
      ? Object.fromEntries(Object.entries(inner).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)))
      : inner
  );
}

/** A character or inline node of a unit as it stood before the transaction. */
interface UnitToken {
  readonly key: string;
  readonly client: number;
  readonly clock: number;
  readonly length: number;
  readonly own: boolean;
  readonly node: CarriedNode;
}

/**
 * A character or inline node of a target after the transaction: live, or inserted by this
 * transaction and deleted by it (a ghost, with its content, or a wildcard where it arrived
 * collected). `offset` is where it stands in the target's content; a ghost takes no room.
 */
interface TargetToken {
  readonly key: string;
  readonly client: number;
  readonly clock: number;
  readonly length: number;
  readonly offset: number;
  readonly live: boolean;
  readonly fresh: boolean;
}

/** A replaced unit, its target's sequence, the writer of the copy and their alignment. */
interface AlignedUnit {
  readonly element: Y.XmlElement;
  readonly targetBlockId: string;
  readonly replacer: number | undefined;
  readonly tokens: readonly UnitToken[];
  readonly targetTokens: readonly TargetToken[];
  /** For each unit token, the index of the target token it is matched to, or -1. */
  readonly matches: Int32Array;
  /** The copy's clock: the highest clock of the replacer that makes up the copy of this unit. */
  readonly copyClock: number;
}

/** An item of an own client `client` at `clock` that the replacer held from `replacerClock` on. */
interface Evidence {
  readonly replacerClock: number;
  readonly client: number;
  readonly clock: number;
}

/** The reading of one transaction. */
class Carry {
  private readonly written = new Map<string, { element: Y.XmlElement; entry: Y.Item }>();
  private writtenRead = false;
  private readonly documents = new Map<Y.XmlFragment, Map<string, Y.XmlElement>>();
  private readonly evidence = new Map<number, Evidence[]>();

  constructor(
    private readonly transaction: Y.Transaction,
    private readonly own: ReadonlySet<number>
  ) {}

  plan(): CarryPlan | undefined {
    const { units, holders, blocks } = this.ownDeletions();
    const aligned: AlignedUnit[] = [];
    for (const element of units) {
      const unit = this.align(element);
      if (unit !== undefined) aligned.push(unit);
    }
    this.gatherEvidence(aligned, holders, blocks);
    const plan: CarryPlan = {
      attributes: this.attributes(holders, aligned),
      blocks: this.blocks(blocks, aligned),
      deletes: [],
      pending: [],
      units: aligned.flatMap((unit) => {
        const runs = this.lostRuns(unit);
        return runs.length > 0 ? [{ runs, targetBlockId: unit.targetBlockId }] : [];
      }),
    };
    return plan.units.length + plan.attributes.length + plan.blocks.length > 0 ? plan : undefined;
  }

  private before(client: number): number {
    return this.transaction.beforeState.get(client) ?? 0;
  }

  /** Whether this transaction added `item`. */
  private fresh(item: Y.Item): boolean {
    return item.id.clock >= this.before(item.id.client);
  }

  /**
   * Whether `item` was visible before the transaction: older than it, and not deleted or deleted
   * by it. The transaction's delete set holds only what it deleted itself (yjs `Item.js`, `delete`).
   */
  private visibleBefore(item: Y.Item): boolean {
    return !this.fresh(item) && (!item.deleted || Y.isDeleted(this.transaction.deleteSet, item.id));
  }

  /** Whether this transaction deleted `type`, which was visible before it. */
  private replaced(type: Y.XmlElement): boolean {
    const item = type._item;
    if (item === null) return false;
    return item.deleted && this.visibleBefore(item);
  }

  /**
   * The entry of `key` on `type` as it stood before the transaction, read from the map itself:
   * the public getter skips a deleted entry (yjs `AbstractType.js`, `typeMapGet`), and an element
   * the transaction deleted holds only deleted entries. Walks left past the entries this
   * transaction wrote, as `typeMapGetSnapshot` does.
   */
  private entryBefore(type: Y.XmlElement, key: string): Y.Item | undefined {
    let entry = type._map.get(key) ?? null;
    while (entry !== null && this.fresh(entry)) entry = entry.left;
    return entry !== null && this.visibleBefore(entry) ? entry : undefined;
  }

  private blockIdBefore(type: Y.XmlElement): string | undefined {
    const entry = this.entryBefore(type, BLOCK_ID_ATTR);
    const value = entry === undefined ? undefined : lastValue(entry);
    return typeof value === "string" ? value : undefined;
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
   * The live elements whose `blockId` this transaction wrote, by block id: the elements it
   * inserted and the existing ones it gave a block id (a promotion's header row). For two that
   * hold one id, the one whose entry has the lowest id.
   */
  private writtenElements(): Map<string, { element: Y.XmlElement; entry: Y.Item }> {
    if (this.writtenRead) return this.written;
    this.writtenRead = true;
    forEachNewStruct(this.transaction, (struct) => {
      const blockId = writtenBlockId(struct);
      const element = struct instanceof Y.Item ? struct.parent : null;
      if (blockId === undefined || !(struct instanceof Y.Item)) return false;
      if (!(element instanceof Y.XmlElement)) return false;
      const known = this.written.get(blockId);
      const { client, clock } = struct.id;
      if (
        known === undefined ||
        client < known.entry.id.client ||
        (client === known.entry.id.client && clock < known.entry.id.clock)
      ) {
        this.written.set(blockId, { element, entry: struct });
      }
      return false;
    });
    return this.written;
  }

  /** Every live element under `root` by block id, the first in document order for a repeat. */
  private documentElements(root: Y.XmlFragment): Map<string, Y.XmlElement> {
    const known = this.documents.get(root);
    if (known !== undefined) return known;
    const elements = new Map<string, Y.XmlElement>();
    const visit = (type: Y.XmlFragment): void => {
      for (let item = type._start; item !== null; item = item.right) {
        carryWork.walked += 1;
        if (item.deleted || !(item.content instanceof Y.ContentType)) continue;
        const child = item.content.type;
        if (!(child instanceof Y.XmlElement)) continue;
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
   * first, then the rest of `from`'s document.
   */
  private twin(blockId: string, from: Y.XmlFragment): Y.XmlElement | undefined {
    const written = this.writtenElements().get(blockId);
    if (written !== undefined) return written.element;
    let root = from;
    while (root._item !== null && root._item.parent instanceof Y.XmlFragment) {
      root = root._item.parent;
    }
    return this.documentElements(root).get(blockId);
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

  private align(element: Y.XmlElement): AlignedUnit | undefined {
    if (!this.replaced(element)) return undefined;
    const targetBlockId = this.blockIdBefore(element);
    if (targetBlockId === undefined) return undefined;
    const target = this.twin(targetBlockId, element);
    if (target === undefined || !this.heldByContainer(element)) return undefined;
    const tokens = this.unitTokens(element);
    if (tokens === undefined || !tokens.some(({ own }) => own)) return undefined;
    const targetTokens = this.targetTokens(target);
    const replacer = this.replacer(target);
    const matches = alignTokens(tokens, targetTokens, replacer);
    let copyClock = this.elementClock(target, replacer);
    for (const index of matches) {
      const matched = index < 0 ? undefined : targetTokens[index];
      if (matched?.fresh && matched.client === replacer) {
        copyClock = Math.max(copyClock, matched.clock + matched.length - 1);
      }
    }
    return { copyClock, element, matches, replacer, targetBlockId, targetTokens, tokens };
  }

  /**
   * `element`'s characters and inline nodes as they stood before the transaction, or undefined
   * for an element that holds a block (every block holds a block id), which is no textblock.
   */
  private unitTokens(element: Y.XmlElement): UnitToken[] | undefined {
    const tokens: UnitToken[] = [];
    for (let child = element._start; child !== null; child = child.right) {
      carryWork.walked += 1;
      if (!this.visibleBefore(child) || !(child.content instanceof Y.ContentType)) continue;
      const type = child.content.type;
      if (type instanceof Y.XmlText) {
        this.textBefore(type, (text, client, clock, marks) => {
          tokens.push({
            client,
            clock,
            key: text,
            length: text.length,
            node: { kind: "text", marks, text },
            own: this.own.has(client),
          });
        });
      } else if (type instanceof Y.XmlElement) {
        if (this.blockIdBefore(type) !== undefined) return undefined;
        const node = this.elementBefore(type);
        tokens.push({
          client: child.id.client,
          clock: child.id.clock,
          key: inlineKey(node.nodeName, node.attributes),
          length: 1,
          node,
          own: this.own.has(child.id.client),
        });
      }
    }
    return tokens;
  }

  /**
   * Hands `visit` each character of `text` that was visible before the transaction, a code point
   * at a time (Yjs never keeps half of a surrogate pair in an item), with the marks the format
   * items visible before it gave it, read as `YText.toDelta` reads formatting.
   */
  private textBefore(
    text: Y.XmlText,
    visit: (character: string, client: number, clock: number, marks: Marks) => void
  ): void {
    const current = new Map<string, unknown>();
    let marks: Marks = {};
    for (let item = text._start; item !== null; item = item.right) {
      carryWork.walked += 1;
      if (!this.visibleBefore(item)) continue;
      const content = item.content;
      if (content instanceof Y.ContentFormat) {
        const value: unknown = content.value;
        if (value === null) current.delete(content.key);
        else current.set(content.key, value);
        marks = Object.fromEntries(current);
      } else if (content instanceof Y.ContentString) {
        let offset = 0;
        for (const character of content.str) {
          visit(character, item.id.client, item.id.clock + offset, marks);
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
    for (let child = element._start; child !== null; child = child.right) {
      carryWork.walked += 1;
      if (!this.visibleBefore(child) || !(child.content instanceof Y.ContentType)) continue;
      const type = child.content.type;
      if (type instanceof Y.XmlText) {
        this.textBefore(type, (text, _client, _clock, marks) => appendNode(children, text, marks));
      } else if (type instanceof Y.XmlElement) {
        children.push(this.elementBefore(type));
      }
    }
    return { attributes, children, kind: "element", nodeName: element.nodeName };
  }

  /**
   * `target`'s characters and inline nodes after the transaction: the live ones, and those this
   * transaction inserted and deleted, which its writer copied and then removed: with their content
   * where the frame kept it, and as wildcards where they arrived as a collected tombstone.
   */
  private targetTokens(target: Y.XmlElement): TargetToken[] {
    const tokens: TargetToken[] = [];
    let offset = 0;
    for (let child = target._start; child !== null; child = child.right) {
      carryWork.walked += 1;
      const fresh = this.fresh(child);
      if ((child.deleted && !fresh) || !(child.content instanceof Y.ContentType)) continue;
      const type = child.content.type;
      if (type instanceof Y.XmlText) {
        offset = this.targetText(type, offset, tokens);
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

  private targetText(text: Y.XmlText, from: number, tokens: TargetToken[]): number {
    let offset = from;
    for (let item = text._start; item !== null; item = item.right) {
      carryWork.walked += 1;
      const content = item.content;
      const fresh = this.fresh(item);
      const live = !item.deleted;
      if (!live && !fresh) continue;
      const { client, clock } = item.id;
      if (content instanceof Y.ContentString) {
        let at = 0;
        for (const character of content.str) {
          tokens.push({
            client,
            clock: clock + at,
            fresh,
            key: character,
            length: character.length,
            live,
            offset,
          });
          at += character.length;
          if (live) offset += character.length;
        }
      } else if (content instanceof Y.ContentDeleted) {
        for (let at = 0; at < content.len; at++) {
          tokens.push({ client, clock: clock + at, fresh, key: WILDCARD, length: 1, live, offset });
        }
      }
    }
    return offset;
  }

  /**
   * Records what each replacer had seen of the page's own clients: an own character an alignment
   * matched to a character the replacer inserted, and an own item an item of the replacer this
   * transaction added names as its origin or right origin (yjs `Item.js`, `integrate`).
   */
  private gatherEvidence(
    aligned: readonly AlignedUnit[],
    holders: ReadonlySet<Y.XmlElement>,
    blocks: ReadonlySet<Y.XmlElement>
  ): void {
    const replacers = new Set<number>();
    const note = (replacer: number, evidence: Evidence): void => {
      const known = this.evidence.get(replacer);
      if (known === undefined) this.evidence.set(replacer, [evidence]);
      else known.push(evidence);
    };
    for (const unit of aligned) {
      if (unit.replacer !== undefined) replacers.add(unit.replacer);
      unit.matches.forEach((index, at) => {
        const token = unit.tokens[at];
        const matched = index < 0 ? undefined : unit.targetTokens[index];
        if (matched === undefined || !token.own || !matched.fresh) return;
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
    forEachNewStruct(
      this.transaction,
      (struct) => {
        if (!(struct instanceof Y.Item)) return false;
        for (const named of [struct.origin, struct.rightOrigin]) {
          if (named !== null && this.own.has(named.client)) {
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
   * b(U, p): the highest clock of own client `client` that `replacer` is shown to have held by
   * `copyClock`. Evidence from the replacer's items above the copy's clock does not count. -1
   * where nothing shows it.
   */
  private boundary(replacer: number | undefined, copyClock: number, client: number): number {
    let boundary = -1;
    for (const evidence of replacer === undefined ? [] : (this.evidence.get(replacer) ?? [])) {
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
   */
  private lostRuns(unit: AlignedUnit): CarryRun[] {
    const runs: { offset: number; content: CarriedNode[] }[] = [];
    let anchor = 0;
    unit.tokens.forEach((token, at) => {
      const index = unit.matches[at];
      if (index >= 0) {
        const matched = unit.targetTokens[index];
        anchor = matched.live ? matched.offset + matched.length : matched.offset;
        return;
      }
      if (!token.own || token.clock <= this.boundary(unit.replacer, unit.copyClock, token.client)) {
        return;
      }
      let run = runs.at(-1);
      if (run?.offset !== anchor) {
        run = { content: [], offset: anchor };
        runs.push(run);
      }
      const { node } = token;
      if (node.kind === "text") appendNode(run.content, node.text, node.marks);
      else run.content.push(node);
    });
    return runs;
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
        carryWork.walked += 1;
        if (!this.visibleBefore(child) || !(child.content instanceof Y.ContentType)) continue;
        const type = child.content.type;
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
      carryWork.walked += 1;
      if (!this.visibleBefore(child) || !(child.content instanceof Y.ContentType)) continue;
      const type = child.content.type;
      if (!(type instanceof Y.XmlElement)) continue;
      const blockId = this.blockIdBefore(type);
      if (blockId !== undefined && this.twin(blockId, type) !== undefined) return true;
      if (this.holdsLiveBlockId(type)) return true;
    }
    return false;
  }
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

/** Which of the three moves a cell of the alignment took. */
const UP = 1;
const LEFT = 2;
const DIAGONAL = 3;

/**
 * The longest common subsequence of `unit` and `target` by content, a wildcard matching any
 * character, scored in this order: the most matched characters; then the most matched
 * characters of other clients than the page's; then the page's own characters matched with the
 * lowest clocks; then the replacer's characters matched with the lowest clocks. Among equal
 * alignments it matches each character as early in the unit as it can. Answers, for each unit
 * token, the index of the target token it is matched to, or -1.
 */
function alignTokens(
  unit: readonly UnitToken[],
  target: readonly TargetToken[],
  replacer: number | undefined
): Int32Array {
  carryWork.alignments += 1;
  const width = target.length + 1;
  const moves = new Uint8Array((unit.length + 1) * width);
  const row = () => ({
    copy: new Float64Array(width),
    count: new Float64Array(width),
    others: new Float64Array(width),
    own: new Float64Array(width),
  });
  let previous = row();
  let current = row();
  for (let i = 1; i <= unit.length; i++) {
    const token = unit[i - 1];
    current.count[0] = 0;
    current.others[0] = 0;
    current.own[0] = 0;
    current.copy[0] = 0;
    for (let j = 1; j <= target.length; j++) {
      let move = UP;
      let count = previous.count[j];
      let others = previous.others[j];
      let own = previous.own[j];
      let copy = previous.copy[j];
      if (
        outscores(
          current.count[j - 1],
          current.others[j - 1],
          current.own[j - 1],
          current.copy[j - 1],
          count,
          others,
          own,
          copy
        )
      ) {
        move = LEFT;
        count = current.count[j - 1];
        others = current.others[j - 1];
        own = current.own[j - 1];
        copy = current.copy[j - 1];
      }
      const matched = target[j - 1];
      if (matched.key === WILDCARD || matched.key === token.key) {
        const c = previous.count[j - 1] + 1;
        const o = previous.others[j - 1] + (token.own ? 0 : 1);
        const w = previous.own[j - 1] + (token.own ? token.clock : 0);
        const p =
          previous.copy[j - 1] + (matched.fresh && matched.client === replacer ? matched.clock : 0);
        if (outscores(c, o, w, p, count, others, own, copy)) {
          move = DIAGONAL;
          count = c;
          others = o;
          own = w;
          copy = p;
        }
      }
      current.count[j] = count;
      current.others[j] = others;
      current.own[j] = own;
      current.copy[j] = copy;
      moves[i * width + j] = move;
    }
    [previous, current] = [current, previous];
  }
  const matches = new Int32Array(unit.length).fill(-1);
  for (let i = unit.length, j = target.length; i > 0 && j > 0; ) {
    const move = moves[i * width + j];
    if (move === DIAGONAL) {
      matches[i - 1] = j - 1;
      i--;
      j--;
    } else if (move === UP) {
      i--;
    } else {
      j--;
    }
  }
  return matches;
}

/**
 * Whether the score (matched, of other clients, sum of own clocks, sum of the replacer's clocks)
 * beats the second: more matched, then more of other clients, then lower own clocks, then lower
 * clocks of the replacer.
 */
function outscores(
  count: number,
  others: number,
  own: number,
  copy: number,
  bestCount: number,
  bestOthers: number,
  bestOwn: number,
  bestCopy: number
): boolean {
  if (count !== bestCount) return count > bestCount;
  if (others !== bestOthers) return others > bestOthers;
  if (own !== bestOwn) return own < bestOwn;
  return copy < bestCopy;
}
