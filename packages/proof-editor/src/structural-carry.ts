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
 * transactions, are kept by ./structural-carry-log.ts. What the transaction replaced, and the live
 * element that holds each replaced element's block id after it, is read by
 * ./structural-carry-units.ts, through the Yjs reads of ./structural-carry-read.ts; the token
 * alignment it runs on what it read is ./structural-carry-alignment.ts, and the spare letters of a
 * copy are counted by ./structural-carry-spare.ts.
 */

import * as Y from "yjs";
import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";
import { type ItemId, type ItemRange, ItemRangeSet } from "./item-ranges";
import {
  ALIGNMENT_BOUND,
  alignTokens,
  alignTokensBanded,
  explainLogged,
  type Refusal,
  type TargetToken,
} from "./structural-carry-alignment";
import type { UnitOrder } from "./structural-carry-place";
import {
  appendNode,
  blockIdBefore,
  collectedArrived,
  elementBefore,
  entryBefore,
  lastValue,
  marksKey,
  members,
  type Reading,
  scanNewStructs,
  stableJson,
  typeBefore,
  type UnitCharacter,
  writtenBlockId,
} from "./structural-carry-read";
import { type LookCounts, sparePool, UnlikePool } from "./structural-carry-spare";
import { type AlignmentInput, ReplacedUnits } from "./structural-carry-units";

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
 * its Undo put back where the copy came from `unlike`; for each run it carried, in the order of
 * the plan's runs, the page's own items the run carries, in the run's order; the logged
 * characters that `explainLogged` explained, and the placed ones it refused, each by item; and the
 * work of the log of deliberate deletes (./structural-carry-log.ts): the structs of a delete set
 * it scanned, and the textblocks it read. The lists are kept only after a `resetCarryWork`, so a
 * page that never resets them, as a page in use does not, holds no list that grows with its edits.
 */
export const carryWork = {
  alignments: 0,
  carried: undefined as ItemId[][] | undefined,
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
  carryWork.carried = [];
  carryWork.explained = [];
  carryWork.refused = [];
  carryWork.spared = [];
  carryWork.logBlocks = 0;
  carryWork.logScanned = 0;
  carryWork.passed = 0;
  carryWork.scanned = 0;
  carryWork.walked = 0;
}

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
  scanNewStructs(transaction, carryWork, (struct) => {
    const blockId = writtenBlockId(struct);
    touched =
      blockId !== undefined &&
      (deletionLog.hasBlockId(blockId) || pendingMoves.hasBlockId(blockId));
    return touched;
  });
  return touched;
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

/** A replaced unit and its alignment, before the page's logged deletes in it are explained. */
export interface MatchedUnit extends AlignmentInput {
  /** For each unit token, the index of the target token it is matched to, or -1. */
  readonly matches: Int32Array;
  /** The copy's clock: the highest clock of the replacer that makes up the copy of this unit. */
  readonly copyClock: number;
  /** For a unit that took the fallback, its tokens and its target's: its matches are then none. */
  readonly fallback: readonly [number, number] | undefined;
}

/** A replaced unit, its alignment, and what the page's logged deletes in it explain. */
export interface AlignedUnit extends MatchedUnit {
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

/** The reading of one transaction. */
class Carry {
  private readonly reading: Reading;
  private readonly units: ReplacedUnits;
  private collectedArrival: boolean | undefined;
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
    pending: PendingMoves,
    unwritten: ItemRangeSet
  ) {
    this.reading = { transaction, unwritten, work: carryWork };
    this.units = new ReplacedUnits(this.reading, own, log, pending);
  }

  plan(): CarryPlan | undefined {
    const { units, holders, blocks } = this.units.ownDeletions();
    for (const unit of this.units.loggedUnits()) units.add(unit);
    const inputs: AlignmentInput[] = [];
    const pending: PendingMoveRecord[] = [];
    for (const element of units) {
      const input = this.units.unitInput(element);
      const record = input === undefined ? this.units.pendingRecord(element) : undefined;
      if (input !== undefined) inputs.push(input);
      if (record !== undefined) pending.push(record);
    }
    inputs.push(...this.units.pasteInputs());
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
    let copyClock = this.units.elementClock(target, replacer);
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
              : members(
                  this.reading,
                  input.element,
                  logged,
                  this.log.removedFormats(input.targetBlockId),
                  replacer
                ),
            (client) => this.boundary(replacer, copyClock, client),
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

  /** `collectedArrived`, read once for the transaction. */
  private collectedArrived(): boolean {
    this.collectedArrival ??= collectedArrived(this.reading);
    return this.collectedArrival;
  }

  /**
   * The page's own attribute entries a taken record holds, above the boundary, whose value the
   * pasted twin does not hold.
   */
  private pastedAttributes(pastes: readonly Paste[]): AttributeCarry[] {
    const attributes: AttributeCarry[] = [];
    for (const paste of pastes) {
      for (const { blockId, id, key, value } of paste.record.attributes) {
        const twin = this.own.has(id.client) ? this.units.twin(blockId, paste.target) : undefined;
        if (twin === undefined) continue;
        const replacer = this.units.replacer(twin);
        const unitClock = paste.replacer === replacer ? paste.copyClock : -1;
        const copyClock = Math.max(this.units.elementClock(twin, replacer), unitClock);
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
    for (const element of this.units.deletedPastes()) {
      const id = element._item?.id;
      if (id !== undefined) {
        deletes.push({ id: { client: id.client, clock: id.clock }, kind: "paste", length: 1 });
      }
    }
    return deletes;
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
      const blockId = blockIdBefore(this.transaction, holder);
      const twin = blockId === undefined ? undefined : this.units.twin(blockId, holder);
      const replacer = twin === undefined ? undefined : this.units.replacer(twin);
      if (replacer !== undefined) replacers.add(replacer);
    }
    for (const { record, target } of aligned) {
      for (const { blockId } of record?.attributes ?? []) {
        const twin = this.units.twin(blockId, target);
        const replacer = twin === undefined ? undefined : this.units.replacer(twin);
        if (replacer !== undefined) replacers.add(replacer);
      }
    }
    scanNewStructs(
      this.transaction,
      carryWork,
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
   * `copyClock`, read from the page's own clients' evidence for one of them and from every other
   * writer's for any other. Evidence from the replacer's items above the copy's clock does not
   * count. -1 where nothing shows it.
   */
  private boundary(replacer: number | undefined, copyClock: number, client: number): number {
    const store = this.own.has(client) ? this.evidence : this.otherEvidence;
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
    let clock = this.units.elementClock(twin, replacer);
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
   * A character of the replacer's copy that the alignment matched to another writer's in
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
    const sources = carryWork.carried === undefined ? undefined : ([] as ItemId[][]);
    let anchor = 0;
    const boundaries = new Map<number, number>();
    const boundary = (client: number): number => {
      let known = boundaries.get(client);
      if (known === undefined) {
        known = this.boundary(unit.replacer, unit.copyClock, client);
        boundaries.set(client, known);
      }
      return known;
    };
    let spare: LookCounts | undefined;
    let unlike: UnlikePool | undefined;
    let lastMatched = -1;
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
      spare ??= sparePool(this.reading, this.log, unit, boundary);
      if (spare.take(token.key, look)) return "spare";
      // A letter the page wrote after a deliberate delete in the textblock, where it has another of
      // its content, was typed again: it takes only the copy beside it.
      const anywhere = !afterDelete || !anotherOfIts(token);
      unlike ??= new UnlikePool(unit);
      return unlike.take(token.key, look, at, lastMatched, anywhere) ? "unlike" : undefined;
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
    if (sources !== undefined) carryWork.carried?.push(...sources);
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
      if (!this.units.replaced(holder)) continue;
      const blockId = blockIdBefore(this.transaction, holder);
      const twin = blockId === undefined ? undefined : this.units.twin(blockId, holder);
      if (blockId === undefined || twin === undefined || !this.units.heldByContainer(holder)) {
        continue;
      }
      const replacer = this.units.replacer(twin);
      const copyClock = this.holderClock(holder, twin, replacer, aligned);
      for (const key of holder._map.keys()) {
        const entry = entryBefore(this.transaction, holder, key);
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
      if (!this.units.replaced(parent)) continue;
      const parentBlockId = blockIdBefore(this.transaction, parent);
      const twin = parentBlockId === undefined ? undefined : this.units.twin(parentBlockId, parent);
      if (
        parentBlockId === undefined ||
        twin === undefined ||
        !this.units.heldByContainer(parent)
      ) {
        continue;
      }
      const replacer = this.units.replacer(twin);
      const copyClock = this.holderClock(parent, twin, replacer, aligned);
      const places = liveChildIndexes(twin);
      let index = 0;
      for (let child = parent._start; child !== null; child = child.right) {
        const type = typeBefore(this.reading, child);
        if (!(type instanceof Y.XmlElement)) continue;
        const blockId = blockIdBefore(this.transaction, type);
        const place = blockId === undefined ? undefined : places.get(blockId);
        if (place !== undefined) {
          index = place + 1;
          continue;
        }
        if (
          !added.has(type) ||
          blockId === undefined ||
          this.units.twin(blockId, type) !== undefined ||
          this.holdsLiveBlockId(type) ||
          child.id.clock <= this.boundary(replacer, copyClock, child.id.client)
        ) {
          continue;
        }
        const last = carries.at(-1);
        const node = elementBefore(this.reading, type);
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
      const type = typeBefore(this.reading, child);
      if (!(type instanceof Y.XmlElement)) continue;
      const blockId = blockIdBefore(this.transaction, type);
      if (blockId !== undefined && this.units.twin(blockId, type) !== undefined) return true;
      if (this.holdsLiveBlockId(type)) return true;
    }
    return false;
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
