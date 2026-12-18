/**
 * The books a page keeps for the carry of structural edits (./structural-carry.ts) between
 * transactions: the log of its deliberate deletes, so a copy made before a delete does not bring
 * the deleted text back, and the pending records of a move in two transactions, so the paste of a
 * cut carries the page's text the cut took.
 *
 * The page reads each transaction into the log inside `afterTransaction`, before Yjs collects
 * what the transaction deleted: its own transactions add entries, and every transaction keeps
 * the neighbours of the entries in the textblocks it changes visible (`record`). It settles each
 * plan `planCarry` returns into the pending records and into the log, whose entries follow the
 * plan's `moves` into the copies the carry deletes their characters in. Both read the time from
 * the `now` they are given, and both hold their entries for 60 s: a copy of what the page deleted,
 * or the paste of a cut, that arrives later is left alone, as at `main`. The log holds at most
 * 10,000 entries in all and the pending records at most 200; what either drops at its count
 * bound, and a pending record that ages out, goes with a `console.warn` line, while a log entry
 * that ages out is the window working and ends without one.
 */

import * as Y from "yjs";
import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";
import { type ItemId, type ItemRange, ItemRangeSet } from "./item-ranges";
import {
  addedBy,
  blockIdBefore,
  type CarryPlan,
  type CharacterMove,
  carryWork,
  type DeletionLog,
  forEachNewStruct,
  isCarryContainer,
  type LoggedCharacter,
  type LoggedElement,
  marksKey,
  type PendingMoveRecord,
  type PendingMoves,
  type RemovedFormat,
  rootOf,
  writtenBlockId,
} from "./structural-carry";
import { placingNeighbour } from "./structural-carry-alignment";

/** How long the log keeps an entry, in the milliseconds `now` counts. */
export const DELETION_LOG_WINDOW_MS = 60_000;
/** How many entries the log holds, characters and elements together. */
export const DELETION_LOG_BOUND = 10_000;
/** How long a pending record of a cut waits for its paste. */
export const PENDING_MOVE_WINDOW_MS = 60_000;
/** How many pending records the page keeps. */
export const PENDING_MOVE_BOUND = 200;

type Entry =
  | { readonly kind: "element"; readonly value: LoggedElement }
  | { readonly kind: "character"; readonly value: LoggedCharacter };

/**
 * A character a transaction deleted that a rewrite may pair, with the neighbours that stayed
 * visible around it: of a local transaction, it becomes an entry where nothing pairs it.
 */
interface Deleted {
  readonly id: ItemId;
  readonly content: string;
  /** Its marks before the transaction, as `marksKey` writes them. */
  readonly marks: string;
  readonly before: ItemId | null;
  readonly after: ItemId | null;
  /** Its index among its reading's tokens. */
  readonly at: number;
}

/**
 * A character a transaction inserted, the visible characters or inline nodes around its run
 * (`null` at the unit's start or end), and the neighbours it may have been restored between:
 * those, and past each of them the run of visible characters equal to the run's first or last
 * one, since a restore among equal characters (an Undo through ProseMirror's history, which the
 * binding writes as a diff) can land anywhere in it. `START` and `END` stand for the unit's start
 * and end.
 */
interface Restored {
  readonly id: ItemId;
  readonly content: string;
  /** Its marks after the transaction, as `marksKey` writes them. */
  readonly marks: string;
  readonly before: ItemId | null;
  readonly after: ItemId | null;
  readonly window: ReadonlySet<string>;
}

/**
 * What one transaction did to one textblock it kept: the characters it deleted that a rewrite may
 * pair, those it inserted, the format items it deleted, and every token of the textblock in
 * order, with the visible token before and after each (`-1` and the count past the ends).
 */
interface UnitReading {
  readonly blockId: string;
  readonly unit: ItemId;
  readonly deleted: Deleted[];
  readonly restored: Restored[];
  readonly formats: readonly (RemovedFormat & { readonly id: ItemId })[];
  readonly tokens: readonly Token[];
  readonly previous: Int32Array;
  readonly next: Int32Array;
}

const START = "start";
const END = "end";
const NO_FORMATS: ReadonlyMap<string, RemovedFormat> = new Map();

function idKey({ client, clock }: ItemId): string {
  return `${client}:${clock}`;
}

function sameId(a: ItemId | null, b: ItemId | null): boolean {
  return a === null || b === null ? a === b : a.client === b.client && a.clock === b.clock;
}

/**
 * The log of the page's deliberate deletes: the list items and rows it deleted whose block id
 * it wrote onto no other element, and the characters it deleted inside a textblock it kept that
 * a list item or row holds. A character's entry follows each copy the carry deletes it in
 * (`follow`), so a later replacement of that copy finds it, and after each transaction that
 * changes its textblock, the page's or another writer's, its two neighbours are the textblock's
 * start or end or characters and inline nodes visible then that no compensating delete waits
 * for (`record`). Reads answer only the entries within their 60 s.
 */
export class DeliberateDeleteLog implements DeletionLog {
  private next = 0;
  /** Every entry by its number, oldest first. */
  private readonly entries = new Map<number, Entry>();
  private readonly elements = new Map<string, number>();
  private readonly characterEntries = new Map<string, Map<number, LoggedCharacter>>();
  private readonly unitItems = new Map<string, { readonly id: ItemId; count: number }>();
  /** Each character entry's number, by the entry: `follow` finds a plan's entry by it. */
  private readonly numbers = new Map<LoggedCharacter, number>();
  /**
   * The characters the page's Undo put back where it had deleted a logged one, by item, with
   * when, oldest first: `restored` answers them within 60 s.
   */
  private readonly restoredItems = new Map<string, number>();
  /**
   * The format items the page's own transactions removed from a textblock that holds a logged
   * character, by item, with that textblock's block id and when, oldest first; and by block id:
   * `removedFormats` answers them within 60 s, at most `DELETION_LOG_BOUND` of them.
   */
  private readonly formatTimes = new Map<
    string,
    { readonly blockId: string; readonly at: number }
  >();
  private readonly formats = new Map<string, Map<string, RemovedFormat>>();
  /**
   * The look each character a local transaction inserted into a textblock that holds a logged
   * character was written with, as `marksKey` writes it, by item, with when, oldest first:
   * `writtenLook` answers it within 60 s, at most `DELETION_LOG_BOUND` of them.
   */
  private readonly writtenLooks = new Map<
    string,
    { readonly marks: string; readonly at: number }
  >();

  constructor(private readonly now: () => number) {}

  get size(): number {
    this.prune();
    return this.entries.size;
  }

  hasBlockId(blockId: string): boolean {
    this.prune();
    return this.elements.has(blockId) || this.characterEntries.has(blockId);
  }

  units(): Iterable<ItemId> {
    this.prune();
    return [...this.unitItems.values()].map(({ id }) => id);
  }

  element(blockId: string): LoggedElement | undefined {
    this.prune();
    const number = this.elements.get(blockId);
    const entry = number === undefined ? undefined : this.entries.get(number);
    return entry?.kind === "element" ? entry.value : undefined;
  }

  characters(unitBlockId: string): readonly LoggedCharacter[] {
    this.prune();
    return [...(this.characterEntries.get(unitBlockId)?.values() ?? [])];
  }

  restored(id: ItemId): boolean {
    this.prune();
    return this.restoredItems.has(idKey(id));
  }

  removedFormats(unitBlockId: string): ReadonlyMap<string, RemovedFormat> {
    this.prune();
    return this.formats.get(unitBlockId) ?? NO_FORMATS;
  }

  writtenLook(id: ItemId): string | undefined {
    this.prune();
    return this.writtenLooks.get(idKey(id))?.marks;
  }

  /** Ends every entry past its 60 s, without a line. */
  prune(): void {
    const now = this.now();
    for (const [number, { value }] of this.entries) {
      if (now - value.at < DELETION_LOG_WINDOW_MS) break;
      this.remove(number);
    }
    for (const [key, at] of this.restoredItems) {
      if (now - at < DELETION_LOG_WINDOW_MS) break;
      this.restoredItems.delete(key);
    }
    for (const [key, { at }] of this.formatTimes) {
      if (now - at < DELETION_LOG_WINDOW_MS) break;
      this.dropFormat(key);
    }
    for (const [key, { at }] of this.writtenLooks) {
      if (now - at < DELETION_LOG_WINDOW_MS) break;
      this.writtenLooks.delete(key);
    }
  }

  /** Drops the record of the removed format item `key`. */
  private dropFormat(key: string): void {
    const record = this.formatTimes.get(key);
    if (record === undefined) return;
    this.formatTimes.delete(key);
    const formats = this.formats.get(record.blockId);
    formats?.delete(key);
    if (formats?.size === 0) this.formats.delete(record.blockId);
  }

  /**
   * Reads `transaction` inside `afterTransaction`, before Yjs collects what it deleted, and after
   * the carry planned it. `queued` names the compensating deletes the page planned and has not
   * written yet.
   *
   * Of a local transaction, it logs the list items and rows the transaction deleted whose block
   * id it wrote onto no other element (so the page's own Tab, Shift-Tab and promotion log
   * nothing), and each character it deleted inside a textblock it kept, whose block id it did not
   * rewrite, under a list item or row. It never logs an item `excluded` names: the deletes of the
   * carry and of the promotion yield, which their write's marker names, while every other delete
   * of a transaction they share is logged. It retires the entry of an element whose block id the
   * transaction writes onto a live element again (the paste of the page's own outliner move, an
   * Undo or a Redo), and of a character it restores, found by unit, content and neighbours since a
   * restore gets a new id; a character it deletes and inserts again at the same place, in the same
   * marks, in the same transaction is no delete (`pairRewrites`). Where equal characters leave
   * open which deleted one the transaction wrote again, a deleted character it may have written
   * again is not logged, and an entry the possible pairings place otherwise retires (`handOver`),
   * so each comes back, as at `main`. Past 10,000 entries it drops the oldest, with one
   * `console.warn` line that says how many.
   *
   * Of every transaction, the page's or another writer's, it reads each textblock it kept whose
   * block id holds a logged character and where it deleted a character or an inline node, and
   * hands each entry there whose neighbour it deleted a visible one in its place (`handOver`).
   * A textblock where the transaction only inserted is read only where a local transaction may
   * restore a logged character in it, so typing costs no read of its paragraph, and a remote
   * transaction costs nothing while the log holds no character.
   *
   * Of a local transaction, it also keeps, in each textblock it read that holds a logged character
   * then, the format items the transaction deleted, which Yjs removes beside a deleted character
   * where they set nothing any more (`removedFormats`): a planner that finds them collected
   * reads them as format items rather than as characters it cannot name; and the look it wrote
   * each character it inserted there with (`writtenLook`), which a Yjs format cleanup the page
   * runs after another writer's edit can change since.
   */
  record(
    transaction: Y.Transaction,
    excluded: readonly ItemRange[],
    queued: Iterable<ItemRange>
  ): void {
    this.prune();
    const { local } = transaction;
    if (!local && this.characterEntries.size === 0) return;
    const { written, elements, units } = readTransaction(
      transaction,
      new ItemRangeSet(excluded),
      new ItemRangeSet(queued),
      (blockId) => this.characterEntries.has(blockId)
    );
    for (const blockId of written) {
      const number = this.elements.get(blockId);
      if (number !== undefined) this.remove(number);
    }
    const at = this.now();
    for (const blockId of elements) {
      const known = this.elements.get(blockId);
      if (known !== undefined) this.remove(known);
      this.add({ kind: "element", value: { at, blockId } });
    }
    for (const reading of units) {
      const { blockId, deleted, restored, unit } = reading;
      // The pairing from the last inserted character on is the other extreme: where it differs,
      // equal characters leave the pairing open, and what hangs on it holds only where both agree.
      const first = pairRewrites(reading, false);
      const last = pairRewrites(reading, true);
      const pairings = sameRewrites(first.rewrites, last.rewrites)
        ? [first.rewrites]
        : [first.rewrites, last.rewrites];
      if (local) {
        for (const character of restored) {
          if (first.unpaired.has(character) || last.unpaired.has(character)) {
            this.retireCharacter(blockId, character);
          }
        }
      }
      this.handOver(reading, pairings);
      if (!local) continue;
      for (const character of deleted) {
        if (restored.some((each) => writesAgain(each, character))) continue;
        const { at: place, content, id, marks } = character;
        const [before, ...otherBefores] = pairings.map((rewrites) =>
          rewrittenNeighbour(reading, rewrites, place, -1)
        );
        const [after, ...otherAfters] = pairings.map((rewrites) =>
          rewrittenNeighbour(reading, rewrites, place, 1)
        );
        if (otherBefores.some((each) => !sameId(each, before))) continue;
        if (otherAfters.some((each) => !sameId(each, after))) continue;
        this.add({
          kind: "character",
          value: { after, at, before, content, id, marks, unit, unitBlockId: blockId },
        });
      }
      if (!this.characterEntries.has(blockId)) continue;
      for (const { id, key, value } of reading.formats) {
        const formats = this.formats.get(blockId) ?? new Map<string, RemovedFormat>();
        formats.set(idKey(id), { key, value });
        this.formats.set(blockId, formats);
        this.formatTimes.delete(idKey(id));
        this.formatTimes.set(idKey(id), { at, blockId });
      }
      for (const { id, marks } of reading.restored) {
        this.writtenLooks.delete(idKey(id));
        this.writtenLooks.set(idKey(id), { at, marks });
      }
    }
    for (const [key] of this.formatTimes) {
      if (this.formatTimes.size <= DELETION_LOG_BOUND) break;
      this.dropFormat(key);
    }
    for (const [key] of this.writtenLooks) {
      if (this.writtenLooks.size <= DELETION_LOG_BOUND) break;
      this.writtenLooks.delete(key);
    }
    let dropped = 0;
    for (const [number] of this.entries) {
      if (this.entries.size <= DELETION_LOG_BOUND) break;
      this.remove(number);
      dropped += 1;
    }
    if (dropped > 0) {
      console.warn(
        `structural carry: the log of deliberate deletes holds at most ${DELETION_LOG_BOUND} entries; it dropped the ${dropped} oldest, whose copies are no longer deleted`
      );
    }
  }

  /**
   * Hands each entry of `reading`'s textblock whose neighbour the transaction deleted a visible
   * one in its place, under the same number and time, so the entry keeps its place among the
   * entries and its 60 s. A neighbour the transaction wrote again (its pairing's `rewrites`) hands
   * over its new id; any other hands over the nearest token past it that the transaction kept or
   * wrote again, the latter as its new id (`rewrittenNeighbour`), as a character deleted beside it
   * would take: a delete of a hard break with the neighbour writes the text past it again.
   * New content the transaction inserted at the deleted neighbour's place hands over nothing: Yjs
   * places it after the whole deleted run, the entry's own item included, so it stands between the
   * entry's neighbours, and the planner places the entry beside it only where Yjs origins make
   * that certain. The entry retires, and its character comes back as at `main`, where two of the
   * `pairings` hand it over to different neighbours, and where in each of them the neighbour
   * `placingNeighbour` names hands over a character the transaction wrote again.
   */
  private handOver(reading: UnitReading, pairings: readonly ReadonlyMap<string, ItemId>[]): void {
    const characters = this.characterEntries.get(reading.blockId);
    if (characters === undefined) return;
    const { tokens, previous, next } = reading;
    const deletedAt = new Map<string, number>();
    for (const [at, token] of tokens.entries()) {
      if (token.kind === "deleted") deletedAt.set(idKey(token.id), at);
    }
    if (deletedAt.size === 0) return;
    const deletedHere = (id: ItemId | null) => (id === null ? undefined : deletedAt.get(idKey(id)));
    // For each pairing, an entry's neighbours as it hands them over, and whether it leaves the
    // entry's place unsure.
    const placers = pairings.map((rewrites) => {
      // For each token, how many tokens before it the transaction deleted and wrote again.
      const rewritten = new Int32Array(tokens.length + 1);
      for (const [at, token] of tokens.entries()) {
        const again = token.kind === "deleted" && rewrites.has(idKey(token.id));
        rewritten[at + 1] = rewritten[at] + (again ? 1 : 0);
      }
      const rewroteBetween = (from: number, to: number) => rewritten[to] - rewritten[from + 1] > 0;
      const rewriteOf = (id: ItemId | null) => (id === null ? undefined : rewrites.get(idKey(id)));
      return (
        entry: LoggedCharacter,
        beforeAt: number | undefined,
        afterAt: number | undefined
      ): {
        readonly before: ItemId | null;
        readonly after: ItemId | null;
        readonly unsure: boolean;
      } => {
        const beforeNew = rewriteOf(entry.before);
        const afterNew = rewriteOf(entry.after);
        const before =
          beforeAt === undefined
            ? entry.before
            : (beforeNew ?? rewrittenNeighbour(reading, rewrites, beforeAt, -1));
        const after =
          afterAt === undefined
            ? entry.after
            : (afterNew ?? rewrittenNeighbour(reading, rewrites, afterAt, 1));
        const unsure =
          placingNeighbour({ after, before }) === "before"
            ? beforeAt !== undefined &&
              beforeNew === undefined &&
              rewroteBetween(previous[beforeAt], beforeAt)
            : afterAt !== undefined &&
              afterNew === undefined &&
              rewroteBetween(afterAt, next[afterAt]);
        return { after, before, unsure };
      };
    });
    for (const [number, entry] of [...characters]) {
      const beforeAt = deletedHere(entry.before);
      const afterAt = deletedHere(entry.after);
      if (beforeAt === undefined && afterAt === undefined) continue;
      const [place, ...others] = placers.map((placeOf) => placeOf(entry, beforeAt, afterAt));
      // Two pairings differ only in which of equal characters the transaction wrote again, and the
      // text reads the same under both: neighbours both hand over are the entry's place under
      // either, and one that wrote its own neighbour again hands them over sure.
      const agreed =
        others.every(
          (each) => sameId(each.before, place.before) && sameId(each.after, place.after)
        ) && [place, ...others].some(({ unsure }) => !unsure);
      if (agreed)
        this.refile(number, entry, { ...entry, after: place.after, before: place.before });
      else this.remove(number);
    }
  }

  /**
   * Moves each entry a plan's `moves` names into the copy the carry deleted it in, under the same
   * number, so it keeps its place among the entries, its content and its time: the count bound and
   * the 60 s from the page's own delete hold as before. An entry the log no longer holds, aged out
   * or dropped, stays gone, and so does a second move of one entry, which names the value the
   * first move replaced: a character two copies explain follows the first.
   */
  follow(moves: readonly CharacterMove[]): void {
    for (const { after, before, entry, id, unit, unitBlockId } of moves) {
      const number = this.numbers.get(entry);
      if (number !== undefined) {
        this.refile(number, entry, { ...entry, after, before, id, unit, unitBlockId });
      }
    }
  }

  /** Puts `value` in place of character entry `number`, `old`, under the same number. */
  private refile(number: number, old: LoggedCharacter, value: LoggedCharacter): void {
    this.unindex(number, old);
    this.entries.set(number, { kind: "character", value });
    this.index(number, value);
  }

  private add(entry: Entry): void {
    const number = this.next++;
    this.entries.set(number, entry);
    if (entry.kind === "element") this.elements.set(entry.value.blockId, number);
    else this.index(number, entry.value);
  }

  private remove(number: number): void {
    const entry = this.entries.get(number);
    if (entry === undefined) return;
    if (entry.kind === "element") {
      if (this.elements.get(entry.value.blockId) === number)
        this.elements.delete(entry.value.blockId);
    } else {
      this.unindex(number, entry.value);
    }
    this.entries.delete(number);
  }

  /** Files character entry `number` under its unit's block id and its unit's item. */
  private index(number: number, value: LoggedCharacter): void {
    const { unit, unitBlockId } = value;
    const characters = this.characterEntries.get(unitBlockId) ?? new Map<number, LoggedCharacter>();
    characters.set(number, value);
    this.numbers.set(value, number);
    this.characterEntries.set(unitBlockId, characters);
    const item = this.unitItems.get(idKey(unit));
    if (item === undefined) this.unitItems.set(idKey(unit), { count: 1, id: unit });
    else item.count += 1;
  }

  /** Takes character entry `number`, `value`, out of `index`'s files; the entry itself stays. */
  private unindex(number: number, value: LoggedCharacter): void {
    const { unit, unitBlockId } = value;
    const characters = this.characterEntries.get(unitBlockId);
    characters?.delete(number);
    this.numbers.delete(value);
    if (characters?.size === 0) this.characterEntries.delete(unitBlockId);
    const item = this.unitItems.get(idKey(unit));
    if (item !== undefined && --item.count === 0) this.unitItems.delete(idKey(unit));
  }

  /**
   * Retires the oldest entry of `unitBlockId` that `character` restores: the lowest number, since
   * an entry that followed a copy is filed after the entries it was logged before. Every other
   * entry that stands between the same two visible tokens as the restored character retires with
   * it: Yjs places the restore after the deleted run there, so its place beside each of those
   * entries says nothing of where the replacer's copy holds them. The restore is noted
   * (`restored`), since the replacer's copy can hold the one it puts back elsewhere.
   */
  private retireCharacter(unitBlockId: string, character: Restored): void {
    const entries = this.characterEntries.get(unitBlockId);
    let oldest: number | undefined;
    for (const [number, logged] of entries ?? []) {
      if (restores(character, logged) && (oldest === undefined || number < oldest)) oldest = number;
    }
    if (oldest === undefined) return;
    this.remove(oldest);
    this.restoredItems.delete(idKey(character.id));
    this.restoredItems.set(idKey(character.id), this.now());
    for (const [key] of this.restoredItems) {
      if (this.restoredItems.size <= DELETION_LOG_BOUND) break;
      this.restoredItems.delete(key);
    }
    for (const [number, logged] of [...(entries ?? [])]) {
      if (sameId(logged.before, character.before) || sameId(logged.after, character.after)) {
        this.remove(number);
      }
    }
  }
}

/** Whether `character` puts back `deleted`: the same content, between the same neighbours. */
function restores(character: Restored, deleted: Omit<Deleted, "id">): boolean {
  const { before, after } = deleted;
  return (
    character.content === deleted.content &&
    character.window.has(before === null ? START : idKey(before)) &&
    character.window.has(after === null ? END : idKey(after))
  );
}

/**
 * Whether the transaction may have written `deleted` again as `character`, which it inserted: it
 * puts it back (`restores`) in the same marks.
 */
function writesAgain(character: Restored, deleted: Deleted): boolean {
  return character.marks === deleted.marks && restores(character, deleted);
}

/**
 * What one pairing of a transaction's inserted characters with those it deleted in a textblock
 * gives: the new id of each deleted character or inline node it wrote again, by the deleted one's
 * id, and the inserted characters it wrote no deleted one again as.
 */
interface Pairing {
  readonly rewrites: ReadonlyMap<string, ItemId>;
  readonly unpaired: ReadonlySet<Restored>;
}

/**
 * Pairs each character `reading`'s transaction inserted with the first deleted one left that it
 * may have written again (`writesAgain`), from the first inserted on, or, `fromEnd`, with the last
 * one left, from the last inserted on; and the inline nodes it wrote again (`pairInlineNodes`).
 * Equal characters can pair more than one way, and these two pairings are the two extremes.
 */
function pairRewrites(reading: UnitReading, fromEnd: boolean): Pairing {
  const { deleted, restored } = reading;
  const left = [...deleted];
  const rewrites = new Map<string, ItemId>();
  const unpaired = new Set<Restored>();
  for (let k = 0; k < restored.length; k++) {
    const character = restored[fromEnd ? restored.length - 1 - k : k];
    let same = -1;
    for (let at = 0; at < left.length; at++) {
      if (!writesAgain(character, left[at])) continue;
      same = at;
      if (!fromEnd) break;
    }
    if (same < 0) {
      unpaired.add(character);
      continue;
    }
    rewrites.set(idKey(left[same].id), character.id);
    left.splice(same, 1);
  }
  pairInlineNodes(reading, rewrites);
  return { rewrites, unpaired };
}

/** Whether two pairings write the same deleted characters again as the same ones. */
function sameRewrites(a: ReadonlyMap<string, ItemId>, b: ReadonlyMap<string, ItemId>): boolean {
  if (a.size !== b.size) return false;
  for (const [key, id] of a) if (!sameId(b.get(key) ?? null, id)) return false;
  return true;
}

/**
 * What a transaction wrote and deleted. Of a local transaction: the block ids it wrote onto live
 * elements, and the block ids of the list items and rows it deleted, or kept but took the block
 * id off, that no live element holds after it. Of every transaction: each textblock it kept
 * under a list item or row, read where it deleted a character there and is local, or where
 * `holdsCharacters` says the log holds a character of its block id and it deleted a character or
 * an inline node there, or is local and inserted a character there, which may restore one.
 */
function readTransaction(
  transaction: Y.Transaction,
  excluded: ItemRangeSet,
  queued: ItemRangeSet,
  holdsCharacters: (blockId: string) => boolean
) {
  const { deleteSet, doc, local } = transaction;
  const written = new Set<string>();
  const textblocks = new Map<
    Y.XmlElement,
    { readonly blockId: string; readonly unit: ItemId; deleted: boolean }
  >();
  const keptTextblock = (owner: unknown, deleted: boolean): void => {
    if (!(owner instanceof Y.XmlElement) || owner._item === null || owner._item.deleted) return;
    const known = textblocks.get(owner);
    if (known !== undefined) {
      known.deleted ||= deleted;
      return;
    }
    const entry = owner._map.get(BLOCK_ID_ATTR);
    if (addedBy(transaction, owner._item) || entry === undefined || entry.deleted) return;
    const blockId: unknown = owner.getAttribute(BLOCK_ID_ATTR);
    if (addedBy(transaction, entry) || typeof blockId !== "string") return;
    for (let parent: unknown = owner._item.parent; parent instanceof Y.XmlElement; ) {
      if (isCarryContainer(parent)) {
        const { client, clock } = owner._item.id;
        textblocks.set(owner, { blockId, deleted, unit: { client, clock } });
        return;
      }
      parent = parent._item?.parent;
    }
  };
  const textOwner = (text: unknown) => (text instanceof Y.XmlText ? text._item?.parent : undefined);
  if (local) {
    forEachNewStruct(transaction, (struct) => {
      const blockId = writtenBlockId(struct);
      if (blockId !== undefined) written.add(blockId);
      else if (struct instanceof Y.Item && struct.content instanceof Y.ContentString) {
        if (!struct.deleted) keptTextblock(textOwner(struct.parent), false);
      }
      return false;
    });
  }
  const elements: string[] = [];
  const relabeled: { readonly blockId: string; readonly owner: Y.XmlElement }[] = [];
  const handed = new Set<string>();
  for (const [client, ranges] of deleteSet.clients) {
    const structs = doc.store.clients.get(client);
    if (structs === undefined) continue;
    for (const { clock: rangeStart, len } of ranges) {
      for (let index = Y.findIndexSS(structs, rangeStart); index < structs.length; index++) {
        const struct = structs[index];
        if (struct.id.clock >= rangeStart + len) break;
        carryWork.logScanned += 1;
        if (!(struct instanceof Y.Item) || addedBy(transaction, struct)) continue;
        const { content } = struct;
        // ProseMirror fills a list it empties with a new item, which y-prosemirror writes into
        // the deleted item's element: the element stays, and only its block id goes. A promotion
        // keeps an element too, but hands it the block id of the row it deletes (`handed`).
        if (struct.parentSub === BLOCK_ID_ATTR) {
          const owner = struct.parent;
          const [before] = content.getContent();
          if (owner instanceof Y.XmlElement && typeof before === "string") {
            const kept = owner._item;
            if (
              kept !== null &&
              !kept.deleted &&
              isCarryContainer(owner) &&
              !addedBy(transaction, kept) &&
              !excluded.has(kept.id.client, kept.id.clock)
            ) {
              relabeled.push({ blockId: before, owner });
            }
          }
          continue;
        }
        if (content instanceof Y.ContentString) {
          keptTextblock(textOwner(struct.parent), true);
          continue;
        }
        if (!(content instanceof Y.ContentType) || !(content.type instanceof Y.XmlElement))
          continue;
        // Every block holds a block id, so an element without one is an inline node.
        const blockId = blockIdBefore(transaction, content.type);
        if (blockId === undefined) {
          keptTextblock(struct.parent, false);
          continue;
        }
        const { client: itemClient, clock: itemClock } = struct.id;
        if (!isCarryContainer(content.type) || excluded.has(itemClient, itemClock)) {
          continue;
        }
        handed.add(blockId);
        if (!written.has(blockId)) elements.push(blockId);
      }
    }
  }
  const units = [...textblocks].flatMap(([textblock, { blockId, deleted, unit }]) =>
    (local && deleted) || holdsCharacters(blockId)
      ? [readTextblock(transaction, textblock, blockId, unit, excluded, queued)]
      : []
  );
  if (!local) return { elements: [], units, written };
  for (const { blockId, owner } of relabeled) {
    const now: unknown = owner.getAttribute(BLOCK_ID_ATTR);
    if (typeof now === "string" && handed.has(now)) continue;
    if (!written.has(blockId) && !elements.includes(blockId) && !heldInDocument(owner, blockId)) {
      elements.push(blockId);
    }
  }
  return { elements, units, written };
}

/** Whether a live element of the document that holds `element` carries `blockId`. */
function heldInDocument(element: Y.XmlElement, blockId: string): boolean {
  const holds = (type: Y.XmlFragment): boolean => {
    for (let item = type._start; item !== null; item = item.right) {
      if (item.deleted || !(item.content instanceof Y.ContentType)) continue;
      const child = item.content.type;
      if (!(child instanceof Y.XmlElement)) continue;
      if (child.getAttribute(BLOCK_ID_ATTR) === blockId || holds(child)) return true;
    }
    return false;
  };
  return holds(rootOf(element));
}

/**
 * A character or inline node of a textblock, read in its order with what the transaction did: a
 * visible one, which it neither inserted nor deleted and no compensating delete waits for; a
 * `queued` one, which a compensating delete the page has not written yet waits for; one it
 * deleted, which a rewrite may pair where it is a character no `excluded` range names, with the
 * marks it had; and one it inserted, a character with the marks it has after it. A character's
 * `key` is its text.
 */
type Token =
  | { readonly kind: "visible"; readonly key: string; readonly id: ItemId }
  | { readonly kind: "queued" }
  | {
      readonly kind: "deleted" | "inserted";
      readonly key: string;
      readonly id: ItemId;
      readonly inline: boolean;
      readonly marks?: string;
    };

/**
 * Every token of `textblock` after `transaction`, the characters it deleted that a rewrite may
 * pair and those it inserted, each with the neighbours that stayed visible around it: the visible
 * characters and inline nodes before and after it; and the format items it deleted.
 */
function readTextblock(
  transaction: Y.Transaction,
  textblock: Y.XmlElement,
  blockId: string,
  unit: ItemId,
  excluded: ItemRangeSet,
  queued: ItemRangeSet
): UnitReading {
  carryWork.logBlocks += 1;
  const { deleteSet } = transaction;
  const tokens: Token[] = [];
  const pairable = new Set<number>();
  const formats: (RemovedFormat & { readonly id: ItemId })[] = [];
  for (let child = textblock._start; child !== null; child = child.right) {
    if (!(child.content instanceof Y.ContentType)) continue;
    const type = child.content.type;
    if (type instanceof Y.XmlElement) {
      const id = { client: child.id.client, clock: child.id.clock };
      const key = `<${type.nodeName}>`;
      if (addedBy(transaction, child)) {
        if (!child.deleted) tokens.push({ id, inline: true, key, kind: "inserted" });
      } else if (!child.deleted) {
        tokens.push({ id, key, kind: "visible" });
      } else if (Y.isDeleted(deleteSet, child.id)) {
        tokens.push({ id, inline: true, key, kind: "deleted" });
      }
      continue;
    }
    if (!(type instanceof Y.XmlText)) continue;
    // The marks each character had before the transaction, read as `YText.toDelta` reads them,
    // and those it has after it, read only where an inserted character asks for them.
    const current = new Map<string, unknown>();
    let marks = marksKey({});
    const now = new Map<string, unknown>();
    let after: string | undefined = marks;
    for (let item = type._start; item !== null; item = item.right) {
      const inserted = addedBy(transaction, item);
      const deletedHere = !inserted && item.deleted && Y.isDeleted(deleteSet, item.id);
      if (item.content instanceof Y.ContentFormat) {
        const { client, clock } = item.id;
        const { key: name } = item.content;
        const value: unknown = item.content.value;
        if (item.deleted && Y.isDeleted(deleteSet, item.id) && !excluded.has(client, clock)) {
          formats.push({ id: { client, clock }, key: name, value });
        }
        if (!item.deleted) {
          if (value === null) now.delete(name);
          else now.set(name, value);
          after = undefined;
        }
        if (inserted || (item.deleted && !deletedHere)) continue;
        if (value === null) current.delete(name);
        else current.set(name, value);
        marks = marksKey(Object.fromEntries(current));
        continue;
      }
      if (!(item.content instanceof Y.ContentString)) continue;
      let offset = 0;
      for (const character of item.content.str) {
        const id = { client: item.id.client, clock: item.id.clock + offset };
        offset += character.length;
        const token = { id, inline: false, key: character };
        if (inserted) {
          if (item.deleted) continue;
          after ??= marksKey(Object.fromEntries(now));
          tokens.push({ ...token, kind: "inserted", marks: after });
        } else if (!item.deleted) {
          tokens.push(
            queued.has(id.client, id.clock) ? { kind: "queued" } : { ...token, kind: "visible" }
          );
        } else if (deletedHere) {
          if (!excluded.has(id.client, id.clock)) pairable.add(tokens.length);
          tokens.push({ ...token, kind: "deleted", marks });
        }
      }
    }
  }
  const count = tokens.length;
  const previous = new Int32Array(count).fill(-1);
  const next = new Int32Array(count).fill(count);
  for (let at = 1; at < count; at++) {
    previous[at] = tokens[at - 1].kind === "visible" ? at - 1 : previous[at - 1];
  }
  for (let at = count - 2; at >= 0; at--) {
    next[at] = tokens[at + 1].kind === "visible" ? at + 1 : next[at + 1];
  }
  const neighbour = (at: number): ItemId | null => {
    const token = tokens[at];
    return token?.kind === "visible" ? token.id : null;
  };
  const deleted: Deleted[] = [];
  for (const at of pairable) {
    const token = tokens[at];
    if (token.kind !== "deleted" || token.inline) continue;
    const { key: content, id, marks: deletedMarks = marksKey({}) } = token;
    deleted.push({
      after: neighbour(next[at]),
      at,
      before: neighbour(previous[at]),
      content,
      id,
      marks: deletedMarks,
    });
  }
  const restored: Restored[] = [];
  for (let at = 0; at < count; at++) {
    if (tokens[at].kind !== "inserted") continue;
    // A run of inserted characters between two visible ones, and the window it may restore into.
    let last = at;
    while (last + 1 < count && tokens[last + 1].kind !== "visible") last++;
    const run = tokens
      .slice(at, last + 1)
      .flatMap((inner) =>
        inner.kind === "inserted" && !inner.inline
          ? [{ content: inner.key, id: inner.id, marks: inner.marks ?? marksKey({}) }]
          : []
      );
    const window = new Set<string>();
    widen(window, tokens, previous, previous[at], run[0]?.content, START);
    widen(window, tokens, next, next[last], run.at(-1)?.content, END);
    const before = neighbour(previous[at]);
    const after = neighbour(next[last]);
    for (const { content, id, marks } of run) {
      restored.push({ after, before, content, id, marks, window });
    }
    at = last;
  }
  return { blockId, deleted, formats, next, previous, restored, tokens, unit };
}

/**
 * The neighbour of the token at `at` of `reading` in the direction `step`: the nearest visible
 * token, or a token the transaction deleted and wrote again, as the item it wrote (`rewrites`), or
 * `null` at the textblock's start or end. A transaction that deletes a hard break merges two texts
 * and writes the tail of one again, so a character it deletes beside that tail keeps the tail's
 * new item as its neighbour.
 */
function rewrittenNeighbour(
  reading: UnitReading,
  rewrites: ReadonlyMap<string, ItemId>,
  at: number,
  step: -1 | 1
): ItemId | null {
  const { tokens } = reading;
  for (let k = at + step; k >= 0 && k < tokens.length; k += step) {
    const token = tokens[k];
    if (token.kind === "visible") return token.id;
    if (token.kind !== "deleted") continue;
    const id = rewrites.get(idKey(token.id));
    if (id !== undefined) return id;
  }
  return null;
}

/**
 * Pairs each inline node the transaction deleted with one it inserted of the same kind between
 * the same two visible tokens, in order, as a rewrite: y-prosemirror writes an inline node again
 * where it can no longer match it to its element.
 */
function pairInlineNodes(reading: UnitReading, rewrites: Map<string, ItemId>): void {
  const { tokens, previous } = reading;
  const deleted = new Map<string, ItemId[]>();
  for (const [at, token] of tokens.entries()) {
    if (token.kind !== "deleted" || !token.inline) continue;
    const place = `${previous[at]} ${token.key}`;
    deleted.set(place, [...(deleted.get(place) ?? []), token.id]);
  }
  if (deleted.size === 0) return;
  for (const [at, token] of tokens.entries()) {
    if (token.kind !== "inserted" || !token.inline) continue;
    const old = deleted.get(`${previous[at]} ${token.key}`)?.shift();
    if (old !== undefined) rewrites.set(idKey(old), token.id);
  }
}

/**
 * Adds to `window` the visible token at `from` and, while each one added equals `content`, the
 * next visible one in the direction `step` walks, or `edge` once the walk leaves the textblock.
 */
function widen(
  window: Set<string>,
  tokens: readonly Token[],
  step: Int32Array,
  from: number,
  content: string | undefined,
  edge: string
): void {
  for (let at = from; ; at = step[at]) {
    const token = at < 0 || at >= tokens.length ? undefined : tokens[at];
    if (token?.kind !== "visible") {
      window.add(edge);
      return;
    }
    window.add(idKey(token.id));
    if (token.key !== content) return;
  }
}

/** A pending record and when the page kept it. */
interface Kept {
  readonly record: PendingMoveRecord;
  readonly at: number;
}

/**
 * The page's pending records of moves in two transactions, by the block id of their unit: what
 * a remote cut took from the page, kept until a paste brings the unit back. At most 200, each
 * for 60 s.
 */
export class PendingMoveStore implements PendingMoves {
  /** Oldest first. */
  private readonly records = new Map<string, Kept>();
  private readonly containers = new Map<string, number>();

  constructor(private readonly now: () => number) {}

  get size(): number {
    this.prune();
    return this.records.size;
  }

  hasBlockId(blockId: string): boolean {
    this.prune();
    return this.records.has(blockId) || this.containers.has(blockId);
  }

  record(unitBlockId: string): PendingMoveRecord | undefined {
    this.prune();
    return this.records.get(unitBlockId)?.record;
  }

  /** Drops each record older than 60 s, with a `console.warn` line for each. */
  prune(): void {
    const now = this.now();
    for (const [unitBlockId, { at }] of this.records) {
      if (now - at < PENDING_MOVE_WINDOW_MS) break;
      this.drop(unitBlockId);
      console.warn(
        `structural carry: dropped a pending move record older than ${PENDING_MOVE_WINDOW_MS / 1000} s; a paste of its unit is no longer carried`
      );
    }
  }

  /**
   * Settles what `plan` says of the pending records: drops those its paste took, then keeps the
   * new ones, a record of a unit kept again replacing the older one. Past 200 records it drops
   * the oldest, with a `console.warn` line for each.
   */
  settle(plan: Pick<CarryPlan, "pending" | "taken">): void {
    this.prune();
    for (const unitBlockId of plan.taken) this.drop(unitBlockId);
    const at = this.now();
    for (const record of plan.pending) {
      this.drop(record.unitBlockId);
      this.records.set(record.unitBlockId, { at, record });
      this.containers.set(
        record.containerBlockId,
        (this.containers.get(record.containerBlockId) ?? 0) + 1
      );
    }
    for (const [unitBlockId] of this.records) {
      if (this.records.size <= PENDING_MOVE_BOUND) break;
      this.drop(unitBlockId);
      console.warn(
        `structural carry: dropped the oldest pending move record at the bound of ${PENDING_MOVE_BOUND} records; a paste of its unit is no longer carried`
      );
    }
  }

  private drop(unitBlockId: string): void {
    const kept = this.records.get(unitBlockId);
    if (kept === undefined) return;
    this.records.delete(unitBlockId);
    const { containerBlockId } = kept.record;
    const count = (this.containers.get(containerBlockId) ?? 1) - 1;
    if (count === 0) this.containers.delete(containerBlockId);
    else this.containers.set(containerBlockId, count);
  }
}
