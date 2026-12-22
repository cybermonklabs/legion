/**
 * What a remote transaction replaced, for the carry of structural edits (./structural-carry.ts):
 * the textblocks it deleted that held the page's own items or a character the page deliberately
 * deleted, the live element that holds each replaced element's block id after it (`twin`), who
 * wrote that copy, the pending records of a cut and the pastes that take them, and what each
 * unit's alignment reads (`AlignmentInput`) and gives (`MatchedUnit`, `AlignedUnit`).
 */

import * as Y from "yjs";
import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";
import { type ItemId, type ItemRange, ItemRangeSet } from "./item-ranges";
import type { PlanCarryOptions } from "./structural-carry";
import { absentCandidate } from "./structural-carry-absent";
import { fallsBackBySize, type TargetToken } from "./structural-carry-alignment";
import {
  addedBy,
  blockIdBefore,
  entryBefore,
  forEachDeletedStruct,
  gaveBlockId,
  inlineKey,
  isCarryContainer,
  lastValue,
  marksKey,
  members,
  type OrderReading,
  type Reading,
  rootOf,
  scanNewStructs,
  shownBefore,
  typeBefore,
  type UnitCharacter,
  unitTokens,
  writtenBlockId,
} from "./structural-carry-read";
import { targetLength, targetTokens } from "./structural-carry-target";
import {
  type CarryDelete,
  type CharacterMove,
  carryWork,
  type DeletionLog,
  type LoggedCharacter,
  type Marks,
  type PendingMoveRecord,
  type PendingMoves,
  type RecordedAttribute,
  type UnitOrder,
} from "./structural-carry-types";

/** What one alignment reads: a replaced unit, its target's sequence and the writer of the copy. */
export interface AlignmentInput {
  /** The deleted textblock, or undefined for a unit a pending record of a cut stands for. */
  readonly element: Y.XmlElement | undefined;
  /** The pending record a paste of this transaction takes, for a unit it stands for. */
  readonly record: PendingMoveRecord | undefined;
  readonly targetBlockId: string;
  readonly target: Y.XmlElement;
  readonly replacer: number | undefined;
  readonly tokens: readonly UnitCharacter[];
  /**
   * Whether the unit takes the alignment's fallback by its sizes alone (`fallsBackBySize`): it
   * holds no inline node of the page's, so the alignment reads all its tokens, and the band's
   * first width already holds more cells than `ALIGNMENT_BOUND`. Then no target token is read.
   */
  readonly fallsBack: boolean;
  /** How many tokens the target has (`targetLength`), built or not. */
  readonly targetLength: number;
  /** The target's tokens, or none where the unit `fallsBack`, whose alignment matches none. */
  readonly targetTokens: readonly TargetToken[];
  /** The page's logged deletes of characters in the unit. */
  readonly logged: readonly LoggedCharacter[];
  /** Where the unit's characters that were not visible before the transaction stood. */
  readonly order: UnitOrder;
}

/** A replaced unit and its alignment, before the page's logged deletes in it are explained. */
export interface MatchedUnit extends AlignmentInput {
  /** For each unit token, the index of the target token it is matched to, or -1. */
  readonly matches: Int32Array;
  /** The copy's clock: the highest clock of the replacer that makes up the copy of this unit. */
  readonly copyClock: number;
  /** For a unit that took the fallback, its tokens and its target's: its matches are then none. */
  readonly fallback: readonly [number, number] | undefined;
  /**
   * The page's own inline nodes its copy cannot hold, by unit index, which the alignment left
   * out, each with the target index of the copy token it goes right after, -1 for the copy's
   * start (`absentNodes`).
   */
  readonly absent: ReadonlyMap<number, number>;
}

/** A replaced unit, its alignment, and what the page's logged deletes in it explain. */
export interface AlignedUnit extends MatchedUnit {
  /** The replacer's characters the page's logged deletes in the unit explain, to delete. */
  readonly deletes: readonly CarryDelete[];
  /** Each logged character that explains one of `deletes`, to follow it into the target. */
  readonly moves: readonly CharacterMove[];
}

/** A `blockId` entry this transaction wrote on a live element. */
interface Write {
  readonly blockId: string;
  readonly element: Y.XmlElement;
  readonly entry: Y.Item;
}

/**
 * What the plan reads of a textblock it plans for (`ReplacedUnits.plannedTokens`): its tokens,
 * the page's logged deletes in it, and where its characters that were not visible before the
 * transaction stood, read only where it holds a logged delete.
 */
export interface PlannedTokens {
  readonly tokens: readonly UnitCharacter[];
  readonly logged: readonly LoggedCharacter[];
  readonly order: OrderReading;
}

/** The cut a textblock is the unit of (`ReplacedUnits.cut`). */
interface Cut {
  readonly unitBlockId: string;
  /** The block id of the list item or row that held the unit. */
  readonly containerBlockId: string;
  /** The elements the transaction replaced from the unit up to that list item or row. */
  readonly holders: readonly Y.XmlElement[];
}

/** The page's own items a transaction deleted, by what they belong to (`ownDeletions`). */
export interface OwnDeletions {
  /** The textblocks that held its characters, inline nodes and texts. */
  readonly units: ReadonlySet<Y.XmlElement>;
  /** The elements that held its attribute entries. */
  readonly holders: ReadonlySet<Y.XmlElement>;
  /** The blocks it added. */
  readonly blocks: ReadonlySet<Y.XmlElement>;
}

/**
 * A replaced element the plan plans for (`ReplacedUnits.planned`): a textblock aligned with its
 * live twin, or the unit of a cut, with what the plan reads of it; or, aligned with its live twin,
 * an element that held the page's attribute entries (`holder`) or the parent of a block the page
 * added (`parent`).
 */
export type PlannedElement =
  | {
      readonly kind: "aligned";
      readonly element: Y.XmlElement;
      readonly blockId: string;
      readonly twin: Y.XmlElement;
      readonly planned: PlannedTokens;
    }
  | {
      readonly kind: "cut";
      readonly element: Y.XmlElement;
      readonly cut: Cut;
      readonly planned: PlannedTokens;
    }
  | {
      readonly kind: "holder" | "parent";
      readonly element: Y.XmlElement;
      readonly blockId: string;
      readonly twin: Y.XmlElement;
    };

/** The replaced elements of one transaction, and the live elements their block ids resolve to. */
export class ReplacedUnits {
  private writeList: Write[] | undefined;
  private written: Map<string, Y.XmlElement> | undefined;
  private deletedPasteSet: Set<Y.XmlElement> | undefined;
  private readonly holdsUnloggedCache = new Map<Y.XmlElement, boolean>();
  private readonly documents = new Map<Y.XmlFragment, Map<string, Y.XmlElement>>();
  private readonly liveIds = new Map<Y.XmlFragment, Set<string>>();
  private readonly copiedEarlierCache = new Map<Y.XmlElement, boolean>();

  /**
   * `options.earlierCopy`, where given, answers whether an earlier message of an answer the page
   * cannot read in one frame added an item (`AnswerSeriesReader.earlierCopies`).
   * `options.suppressed` says that the transaction applies a frame that a join window with no
   * marker held, the SyncStep2 that ended it, or a frame its socket brought after the bound until
   * its marker or SyncStep2, read alone where the page may lack what it was built on
   * (`AnswerSeriesReader.suppresses`).
   */
  constructor(
    private readonly reading: Reading,
    private readonly own: ReadonlySet<number>,
    private readonly log: DeletionLog,
    private readonly pending: PendingMoves,
    private readonly options: Pick<PlanCarryOptions, "earlierCopy" | "suppressed"> = {}
  ) {}

  private fresh(item: Y.Item): boolean {
    return addedBy(this.reading.transaction, item);
  }

  private blockIdBefore(type: Y.XmlElement): string | undefined {
    return blockIdBefore(this.reading.transaction, type);
  }

  /**
   * Whether this transaction deleted `type`, which was visible before it, and no earlier message
   * of an answer the page cannot read in one frame brought its copy outside this reading
   * (`copiedEarlier`). None is, where the transaction is `suppressed`: it names no replacer the
   * page can read, so the plan carries nothing for the elements it deletes.
   */
  private replaced(type: Y.XmlElement): boolean {
    if (this.options.suppressed) return false;
    const item = type._item;
    if (item === null || !item.deleted || !shownBefore(this.reading, item)) return false;
    return !this.copiedEarlier(type);
  }

  /**
   * Whether `type`, or an element this transaction deleted that holds it, has a live twin whose
   * element or `blockId` entry an earlier message of an answer the page cannot read in one frame
   * added, and this reading did not: it names no replacer of that element, so the plan carries
   * nothing for it rather than read every character of the page's as one the copy's writer never
   * had. A twin whose block id this reading wrote anew, over another it held before,
   * is no earlier copy: a header-row promotion gives the block id to an element that stood before.
   */
  private copiedEarlier(type: Y.XmlElement): boolean {
    const copied = this.options.earlierCopy;
    if (copied === undefined) return false;
    const known = this.copiedEarlierCache.get(type);
    if (known !== undefined) return known;
    const found = this.copiedBy(type, copied);
    this.copiedEarlierCache.set(type, found);
    return found;
  }

  /**
   * Whether `type`, or an element this transaction deleted that holds it, has a live twin whose
   * element or `blockId` entry an earlier message added that `copied` answers for, and this
   * reading did not (`copiedEarlier`).
   */
  copiedBy(type: Y.XmlElement, copied: (id: ItemId) => boolean): boolean {
    for (let current: unknown = type; current instanceof Y.XmlElement; ) {
      const item: Y.Item | null = current._item;
      if (item === null || !item.deleted || !shownBefore(this.reading, item)) return false;
      const blockId = this.blockIdBefore(current);
      const twin = blockId === undefined ? undefined : this.twin(blockId, current);
      if (
        blockId !== undefined &&
        twin !== undefined &&
        !gaveBlockId(this.reading.transaction, twin, blockId) &&
        [twin._map.get(BLOCK_ID_ATTR), twin._item].some(
          (copy) => copy != null && !this.fresh(copy) && copied(copy.id)
        )
      ) {
        return true;
      }
      current = item.parent;
    }
    return false;
  }

  /**
   * The page's own items this transaction deleted that were visible before it, sorted by what
   * they belong to: the textblocks that held its characters, inline nodes and texts; the
   * elements that held its attribute entries; and the blocks it added.
   */
  ownDeletions(): OwnDeletions {
    const units = new Set<Y.XmlElement>();
    const holders = new Set<Y.XmlElement>();
    const blocks = new Set<Y.XmlElement>();
    forEachDeletedStruct(
      this.reading.transaction,
      (struct) => {
        if (!(struct instanceof Y.Item) || !shownBefore(this.reading, struct)) return;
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
      },
      this.own
    );
    return { blocks, holders, units };
  }

  /**
   * The textblocks this transaction deleted that hold characters the page deliberately deleted,
   * found by looking each logged unit's item up in the delete set, walking no item.
   */
  private loggedUnits(): Y.XmlElement[] {
    const units: Y.XmlElement[] = [];
    if (this.log.size === 0) return units;
    const { deleteSet, doc } = this.reading.transaction;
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

  /**
   * The elements this transaction replaced that the plan plans for, by its conditions, in the
   * order it reads them: each textblock of `deletions`, or one holding a character the page
   * deliberately deleted (`loggedUnits`), that the plan reads tokens of (`plannedTokens`) and
   * that is aligned with its live twin (`alignedTwin`) or is the unit of a cut (`cut`); then each
   * element of `deletions` that held the page's attribute entries, and each parent of a block it
   * added, aligned with its live twin. The plan and the report of a transaction read alone
   * (`deletesAPlannedElement`) both take their elements from here. `takes` decides on each element
   * before anything else of it is read, and the elements are read one at a time, so a caller that
   * stops at the first reads no more.
   */
  *planned(
    deletions: OwnDeletions,
    takes: (element: Y.XmlElement) => boolean = () => true
  ): Generator<PlannedElement> {
    const units = new Set(deletions.units);
    for (const unit of this.loggedUnits()) units.add(unit);
    for (const element of units) {
      const blockId = this.blockIdBefore(element);
      if (blockId === undefined || !takes(element)) continue;
      const twin = this.alignedTwin(element);
      const cut = twin === undefined ? this.cut(element) : undefined;
      if (twin === undefined && cut === undefined) continue;
      const planned = this.plannedTokens(element, blockId);
      if (planned === undefined) continue;
      if (twin !== undefined) yield { blockId, element, kind: "aligned", planned, twin };
      else if (cut !== undefined) yield { cut, element, kind: "cut", planned };
    }
    for (const holder of deletions.holders) {
      const twin = takes(holder) ? this.alignedTwin(holder) : undefined;
      const blockId = this.blockIdBefore(holder);
      if (twin !== undefined && blockId !== undefined) {
        yield { blockId, element: holder, kind: "holder", twin };
      }
    }
    const parents = new Set<Y.XmlElement>();
    for (const block of deletions.blocks) {
      const parent = block._item?.parent;
      if (!(parent instanceof Y.XmlElement) || parents.has(parent)) continue;
      parents.add(parent);
      const twin = takes(parent) ? this.alignedTwin(parent) : undefined;
      const blockId = this.blockIdBefore(parent);
      if (twin !== undefined && blockId !== undefined) {
        yield { blockId, element: parent, kind: "parent", twin };
      }
    }
  }

  /** The `blockId` entries this transaction wrote on live elements, in the order of their ids. */
  private writes(): readonly Write[] {
    if (this.writeList !== undefined) return this.writeList;
    const writes: Write[] = [];
    scanNewStructs(this.reading.transaction, (struct) => {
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
  twin(blockId: string, from: Y.XmlFragment): Y.XmlElement | undefined {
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
      if (isCarryContainer(current)) {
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
  replacer(target: Y.XmlElement): number | undefined {
    const entry = target._map.get(BLOCK_ID_ATTR);
    if (entry !== undefined && !entry.deleted && this.fresh(entry)) return entry.id.client;
    if (target._item !== null && this.fresh(target._item)) return target._item.id.client;
    return undefined;
  }

  /** The replacer's own clocks on `target`: its `blockId` entry, and the element it inserted. */
  elementClock(target: Y.XmlElement, replacer: number | undefined): number {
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
   * The live twin the plan aligns `element` with, where this transaction replaced `element` and a
   * list item, a table row or a header row it replaced, which has a live copy, held it
   * (`heldByContainer`): the condition of a unit's alignment (`unitInput`) and of a holder's
   * attributes and blocks.
   */
  alignedTwin(element: Y.XmlElement): Y.XmlElement | undefined {
    if (!this.replaced(element)) return undefined;
    const blockId = this.blockIdBefore(element);
    if (blockId === undefined || !this.heldByContainer(element)) return undefined;
    return this.twin(blockId, element);
  }

  /**
   * What the alignment of `unit`, a textblock this transaction deleted, with its live twin reads,
   * where a list item, a table row or a header row this transaction replaced held it and the plan
   * plans for it (`planned`).
   */
  unitInput({
    blockId,
    element,
    planned: { logged, order, tokens },
    twin,
  }: Extract<PlannedElement, { kind: "aligned" }>): AlignmentInput {
    return this.input(element, undefined, blockId, tokens, twin, logged, order);
  }

  /**
   * What the plan reads of `element`, a replaced textblock with `blockId`, where it plans for it:
   * where it held a character or inline node of the page's own, or a character the page
   * deliberately deleted. The one condition on the page's items of the textblocks the plan plans
   * for (`planned`), so a textblock where the page holds only format items is planned for by none
   * of them.
   */
  plannedTokens(element: Y.XmlElement, blockId: string): PlannedTokens | undefined {
    const logged = this.log.characters(blockId);
    const order: OrderReading = { children: [], hidden: [], origins: [] };
    const tokens = unitTokens(
      this.reading,
      this.own,
      element,
      this.log.removedFormats(blockId),
      logged.length > 0 ? order : undefined
    );
    if (tokens === undefined || (logged.length === 0 && !tokens.some(({ own }) => own))) return;
    return { logged, order, tokens };
  }

  /**
   * An alignment's input: the unit's tokens, where its characters that were not visible before
   * the transaction stood, and the target's tokens after the transaction, unless the unit takes
   * the fallback by its sizes alone.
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
    const length = targetLength(this.reading, target);
    // A page's own inline node can leave the alignment (`absentNodes`), which changes its size.
    const fallsBack = !tokens.some(absentCandidate) && fallsBackBySize(tokens.length, length);
    return {
      element,
      fallsBack,
      logged,
      order,
      record,
      replacer,
      target,
      targetBlockId,
      targetLength: length,
      targetTokens: fallsBack ? [] : targetTokens(this.reading, target, replacer),
      tokens,
    };
  }

  /**
   * The pending record of `unit`, the unit of a cut the plan plans for (`planned`): the cut of a
   * move in two transactions, which its paste takes, or a deliberate delete, which no paste takes.
   * Where `collected` answers true, the transaction brought a struct its sender had collected,
   * and the record keeps no members. `parked` is the relay-race guard's reading of the
   * transaction, asked only where the unit held a logged character or an inline node of the
   * page's own, whose placements its paste may make.
   */
  pendingRecord(
    unit: Extract<PlannedElement, { kind: "cut" }>,
    collected: () => boolean,
    parked: () => boolean
  ): PendingMoveRecord {
    const { containerBlockId, holders, unitBlockId } = unit.cut;
    const { logged, order, tokens } = unit.planned;
    const nodes = tokens.some(absentCandidate);
    const attributes: RecordedAttribute[] = [];
    for (const holder of holders) {
      const blockId = this.blockIdBefore(holder);
      if (blockId === undefined) continue;
      for (const key of holder._map.keys()) {
        const entry = entryBefore(this.reading.transaction, holder, key);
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
      // The paste's writer is not known yet, so no client's format keys read as certain: -1 names
      // none. `absentNodes` reads content alone.
      members:
        nodes && !collected()
          ? members(this.reading, unit.element, logged, this.log.removedFormats(unitBlockId), -1)
          : undefined,
      order,
      parked: (logged.length > 0 || nodes) && parked(),
      unitBlockId,
    };
  }

  /**
   * The cut `element` is the unit of, where it is one: this transaction replaced it and left it
   * no live twin, inside a list item or row with a block id that it replaced too.
   */
  private cut(element: Y.XmlElement): Cut | undefined {
    const unitBlockId = this.blockIdBefore(element);
    if (unitBlockId === undefined) return undefined;
    const holders: Y.XmlElement[] = [];
    for (let current: unknown = element; current instanceof Y.XmlElement; ) {
      if (!this.replaced(current)) return undefined;
      holders.push(current);
      if (isCarryContainer(current)) {
        const containerBlockId = this.blockIdBefore(current);
        if (containerBlockId === undefined || this.twin(unitBlockId, element) !== undefined) {
          return undefined;
        }
        return { containerBlockId, holders, unitBlockId };
      }
      current = current._item?.parent;
    }
    return undefined;
  }

  /**
   * What the alignments of the pending records this transaction's paste takes read: it gives a
   * live list item or row the record's container id together with a textblock inside it the
   * unit's id. A lone paragraph with the unit's id, or one inside a container of another id, takes
   * none. Each is aligned against the textblock as a replaced unit is against its twin. A record
   * whose unit the transaction also replaces with its twin (`replaced`) gives no alignment, and
   * the replacement takes it (`superseded`): a message of a reconnect's answer reads an earlier
   * message's cut with the series, so its replacement already carries what the record holds.
   */
  pasteInputs(replaced: ReadonlySet<string>): {
    readonly inputs: AlignmentInput[];
    readonly superseded: string[];
  } {
    const inputs: AlignmentInput[] = [];
    const superseded: string[] = [];
    if (this.pending.size === 0) return { inputs, superseded };
    const written = this.writtenElements();
    for (const [unitBlockId, element] of written) {
      const record = this.pending.record(unitBlockId);
      if (record !== undefined && replaced.has(unitBlockId)) {
        superseded.push(unitBlockId);
        continue;
      }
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
    return { inputs, superseded };
  }

  /**
   * The list items and rows the page deliberately deleted whose block id this transaction gives
   * a new element, to delete in that element: a paste, a peer's Undo or a stale copy within the
   * entry's window. The guard: none where a live element held that block id before the
   * transaction (leaving out every element it inserted or gave that id), and none for an
   * existing element given the id, as a promotion gives a body row's to the header row. A delete
   * takes everything inside the element, so none of an element that holds a list item or row
   * whose block id the log does not hold, which the page never deleted (an item it lifted out of
   * the deleted one first): that copy is left standing, and a copy inside it that holds
   * no such item is deleted alone. An element inside another one deleted here goes with it.
   */
  deletedPastes(): ReadonlySet<Y.XmlElement> {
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
        const child = typeBefore(this.reading, item);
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
}

/**
 * Whether `transaction` deletes an element the carry would have planned for had it read the
 * transaction unsuppressed, by the plan's own selection (`ReplacedUnits.planned`). It reads every
 * twin as one the transaction could have brought, as the plan reads them with no earlier
 * message's copies (`ReplacedUnits.replaced`). It walks only the page's own items the transaction
 * deleted, looks each logged unit up and reads the tokens of each such textblock, as the plan
 * does, and aligns and carries nothing.
 */
export function deletesAPlannedElement(
  transaction: Y.Transaction,
  own: ReadonlySet<number>,
  log: DeletionLog,
  pending: PendingMoves,
  unwritten: Iterable<ItemRange>
): boolean {
  const reading = { transaction, unwritten: new ItemRangeSet(unwritten) };
  return deletesPlanned(new ReplacedUnits(reading, own, log, pending), () => true);
}

/**
 * Whether `transaction` deletes an element the carry would have planned for had it read every
 * twin as one the transaction could have brought (`deletesAPlannedElement`), whose copy an earlier
 * message that `copied` answers for brought (`ReplacedUnits.copiedBy`): one the earlier-copy rule
 * leaves uncarried where the plan reads those copies as earlier. It reads one element at a time,
 * so a transaction that also deletes an element the plan carries answers for the one left.
 */
export function leavesACopiedElement(
  transaction: Y.Transaction,
  own: ReadonlySet<number>,
  log: DeletionLog,
  pending: PendingMoves,
  unwritten: Iterable<ItemRange>,
  copied: (id: ItemId) => boolean
): boolean {
  const reading = { transaction, unwritten: new ItemRangeSet(unwritten) };
  const units = new ReplacedUnits(reading, own, log, pending);
  return deletesPlanned(units, (element) => units.copiedBy(element, copied));
}

/** Whether the plan `units` reads plans for an element `counts` takes (`ReplacedUnits.planned`). */
function deletesPlanned(units: ReplacedUnits, counts: (element: Y.XmlElement) => boolean): boolean {
  return units.planned(units.ownDeletions(), counts).next().done !== true;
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
