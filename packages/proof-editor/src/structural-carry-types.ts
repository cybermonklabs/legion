/**
 * The data the modules of the carry of structural edits (./structural-carry.ts) hand each other:
 * what a plan carries, the page's books as the planner reads them, the log of its deliberate
 * deletes and the pending records of a move in two transactions, what the alignment reads and
 * refuses, and the work the tests count (`carryWork`). It imports nothing of the carry's, so every
 * module of the carry can import it.
 */

import type * as Y from "yjs";
import type { ItemId, ItemRange } from "./item-ranges";

/**
 * An item of the replaced element on the page, in Yjs order, that a copy can hold: a character
 * or an inline node visible before the transaction, deleted earlier, or inserted by the
 * transaction before it replaced the element. `key` is its content, `WILDCARD` for a run of
 * characters whose content Yjs collected and no log entry holds, `length` of them from `clock`
 * on (one where it is undefined). A character's `marks` hold the keys certain in the replacer's
 * view and `unknown` the others; undefined `marks` match any marks. `unlogged` marks a character
 * deleted earlier that the page's log does not hold: a writer the page cannot name deleted it,
 * so a copy may hold it or not.
 */
export interface Member {
  readonly key: string;
  readonly marks: string | undefined;
  readonly unknown?: readonly string[];
  readonly client: number;
  readonly clock: number;
  readonly length?: number;
  readonly unlogged?: boolean;
}

/**
 * A placed logged character that explained nothing, by its item, and the rule that refused it:
 * an equal character around its place, a window bound that such a refusal leaves uncertain, its
 * window's count, an equal token of the replacer's in its window whose look the copy wrote is not
 * known (`TargetToken.known`), or a window the copy's order does not decide (`pairsInOrder`).
 */
export interface Refusal {
  readonly id: ItemId;
  readonly rule: "around" | "bound" | "count" | "look" | "order";
}

/**
 * A run of a unit's characters that were not visible before the transaction, deleted earlier or
 * by a compensating delete the page has not written yet: `length` code units from `client` at
 * `clock`, standing after `at` tokens of the unit, in the unit's child at `child`.
 */
export interface HiddenRun {
  readonly client: number;
  readonly clock: number;
  readonly length: number;
  readonly at: number;
  readonly child: number;
}

/**
 * The items a unit token was written between, as Yjs keeps them: its left and right origins; and
 * the unit's child at `child` that holds it, a text, or the inline node itself.
 */
export interface Origins {
  readonly origin: ItemId | null;
  readonly rightOrigin: ItemId | null;
  readonly child: number;
}

/**
 * The unit's children that a child of the unit was written between: the places, among all the
 * unit's children, deleted ones included, of those its left and right origins name, or undefined
 * for a list's start or end.
 */
export interface ChildOrigins {
  readonly origin: number | undefined;
  readonly rightOrigin: number | undefined;
}

/**
 * What tells where an item that was not visible stands among a unit's tokens: the unit's hidden
 * runs, each token's origins, index for index, and each child's, place for place. All are empty
 * where the planner read none.
 */
export interface UnitOrder {
  readonly hidden: readonly HiddenRun[];
  readonly origins: readonly Origins[];
  readonly children: readonly ChildOrigins[];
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
   * Whether the relay-race guard withheld a placement of the page's (`Withheld`): a logged
   * character it did not place, or an inline node it did not read absent. The page reports it.
   */
  readonly withheld: boolean;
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
  /**
   * Where `id` is a character the page put back where it had deleted a logged one, by its Undo or
   * by typing it again, the look of that logged one, as `marksKey` wrote it; else undefined.
   */
  restoredLook(id: ItemId): string | undefined;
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

/** A format item the page removed: its item, its key and the value it set. */
export interface RemovedFormat {
  readonly id: ItemId;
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
  /**
   * The unit's members as the cut found them (`members`), for `absentNodes`, which reads their
   * content alone: read where the unit held an inline node of the page's own and the cut's
   * transaction brought no struct its sender had collected, else undefined.
   */
  readonly members: readonly Member[] | undefined;
  /**
   * Whether the cut's transaction left the page parking a struct or a delete it did not park
   * before (`planCarry`'s `parksMore`): the paste's frame then parks nothing more, so the relay-race
   * guard reads it here and the paste places none of the page's logged characters and reads no
   * inline node absent. Read where the unit held a logged character or an inline node of the
   * page's own, else false.
   */
  readonly parked: boolean;
}

/** The page's pending records of moves in two transactions, as `planCarry` reads them. */
export interface PendingMoves {
  readonly size: number;
  /** Whether `blockId` names a record's unit or container. */
  hasBlockId(blockId: string): boolean;
  record(unitBlockId: string): PendingMoveRecord | undefined;
}

/**
 * What `planCarry` reads beside the transaction and the page's books, each where the page has
 * it. `unwritten` yields the compensating deletes the page planned for earlier transactions and
 * has not written yet, iterated only past the fast path: the plan reads their items as deleted
 * before the transaction, as the page will leave them, so a second replacement that arrives
 * before they are written finds the copy without them. `parksMore` is the relay-race guard: it
 * answers whether the page's Yjs store parks a struct or a delete it did not park before the
 * transaction, which a frame built on an update the page has not received leaves it; where it
 * does, the plan places no logged character and reads no inline node absent from a copy, carries
 * the rest, and says so (`CarryPlan.withheld`). A cut of a move in two transactions keeps the
 * reading in its pending record, since its paste's frame parks nothing more, and the paste
 * withholds the same placements. It is asked only where the plan would make such a placement, or
 * keeps a record whose paste may. `earlierCopy` answers whether an earlier message of an answer
 * the page cannot read in one frame added an item: the plan carries nothing for an element whose
 * copy one did and the transaction, which may be a view of a reconnect's answer so far, did not
 * (`ReplacedUnits.replaced`). Where `suppressed`, the transaction applies a frame that a join
 * window with no marker held, the SyncStep2 that ended it, or a frame its socket brought after
 * the bound until its marker or SyncStep2, read alone where the page may lack what that frame was
 * built on (`AnswerSeriesReader.suppresses`): the plan carries nothing for an element it deletes.
 * `frameDeleted` answers whether the delete set of the frame the transaction applies, as the
 * connection read it from the frame, names an item (`AnswerSeriesReader.frameDeleted`): a token
 * of the copy that came in collected stands only for a page token it names (`alignTokens`). The
 * transaction's delete set cannot tell that: Yjs adds to it every child of an element the
 * transaction deletes, so it names a letter the replacer never had as it names one she deleted
 * with her element.
 */
export interface PlanCarryOptions {
  readonly unwritten?: Iterable<ItemRange>;
  readonly parksMore?: () => boolean;
  readonly earlierCopy?: (id: ItemId) => boolean;
  readonly suppressed?: boolean;
  readonly frameDeleted?: (id: ItemId) => boolean;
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
 * A placement the relay-race guard (`planCarry`'s `parksMore`) kept the carry from making, by
 * item: a `letter`, a logged character of the page's it did not place, or a `node`, an inline node
 * of the page's it did not read as one the copy cannot hold.
 */
export interface Withheld extends ItemId {
  readonly kind: "letter" | "node";
}

/**
 * The work `planCarry` has done since `resetCarryWork`, for tests: the transactions that passed
 * its fast path, the items of the document it walked, the structs a transaction added that it
 * scanned for block ids, and the elements it aligned, by their whole table or a band, leaving out
 * each one that took the fallback; the page's own letters it left out because the update held a
 * spare copy of them, each with the pool the copy came from: every authored letter, and a letter
 * its Undo put back where the copy came from `unlike`; for each run it carried, in the order of
 * the plan's runs, the page's own items the run carries, in the run's order; the logged
 * characters that `explainLogged` explained, and the placed ones it refused, each by item; the
 * placements the relay-race guard withheld; and the work of the log of deliberate deletes
 * (./structural-carry-log.ts): the structs of a delete set it scanned, the textblocks it read, and
 * the entries it compared with a character a local transaction inserted, which may restore one.
 * The lists are kept only after a `resetCarryWork`, so a page that never resets them, as a page in
 * use does not, holds no list that grows with its edits.
 */
export const carryWork = {
  alignments: 0,
  carried: undefined as ItemId[][] | undefined,
  logBlocks: 0,
  logCompared: 0,
  logScanned: 0,
  explained: undefined as ItemId[] | undefined,
  passed: 0,
  refused: undefined as Refusal[] | undefined,
  scanned: 0,
  spared: undefined as SparedLetter[] | undefined,
  walked: 0,
  withheld: undefined as Withheld[] | undefined,
};

export function resetCarryWork(): void {
  carryWork.alignments = 0;
  carryWork.carried = [];
  carryWork.explained = [];
  carryWork.refused = [];
  carryWork.spared = [];
  carryWork.logBlocks = 0;
  carryWork.logCompared = 0;
  carryWork.logScanned = 0;
  carryWork.passed = 0;
  carryWork.scanned = 0;
  carryWork.walked = 0;
  carryWork.withheld = [];
}
