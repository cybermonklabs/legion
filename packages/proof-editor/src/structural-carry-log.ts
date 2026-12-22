/**
 * The log a page keeps of its deliberate deletes between transactions, for the carry of
 * structural edits (./structural-carry.ts), so a copy made before a delete does not bring the
 * deleted text back. The page's other book, the pending records of a move in two transactions,
 * is kept by ./structural-carry-pending.ts.
 *
 * The page reads each transaction into the log inside `afterTransaction`, before Yjs collects
 * what the transaction deleted: its own transactions add entries, and every transaction keeps
 * the neighbours of the entries in the textblocks it changes visible (`record`). It settles each
 * plan `planCarry` returns into the log, whose entries follow the plan's `moves` into the copies
 * the carry deletes their characters in. The log reads the time from the `now` it is given and
 * holds its entries for 60 s: a copy of what the page deleted that arrives later is left alone.
 * It holds at most 10,000 entries in all; what it drops at that bound goes with a
 * `console.warn` line, while an entry that ages out is the window working and ends without one.
 */

import * as Y from "yjs";
import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";
import { forEachStructIn, type ItemId, type ItemRange, ItemRangeSet, itemKey } from "./item-ranges";
import { placingNeighbour } from "./structural-carry-place";
import {
  addedBy,
  blockIdBefore,
  forEachNewStruct,
  heldInDocument,
  isCarryContainer,
  marksKey,
  writtenBlockId,
} from "./structural-carry-read";
import {
  type CharacterMove,
  carryWork,
  type DeletionLog,
  type LoggedCharacter,
  type LoggedElement,
  type RemovedFormat,
} from "./structural-carry-types";

/** How long the log keeps an entry, in the milliseconds `now` counts. */
export const DELETION_LOG_WINDOW_MS = 60_000;
/** How many entries the log holds, characters and elements together. */
export const DELETION_LOG_BOUND = 10_000;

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
   * The characters the page put back where it had deleted a logged one, by its Undo or by typing
   * it again, by item, with the look of the logged one each put back and when, oldest first:
   * `restoredLook` answers them within 60 s.
   */
  private readonly restoredItems = new Map<
    string,
    { readonly at: number; readonly marks: string }
  >();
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

  restoredLook(id: ItemId): string | undefined {
    this.prune();
    return this.restoredItems.get(itemKey(id))?.marks;
  }

  removedFormats(unitBlockId: string): ReadonlyMap<string, RemovedFormat> {
    this.prune();
    return this.formats.get(unitBlockId) ?? NO_FORMATS;
  }

  writtenLook(id: ItemId): string | undefined {
    this.prune();
    return this.writtenLooks.get(itemKey(id))?.marks;
  }

  /** Ends every entry past its 60 s, without a line. */
  prune(): void {
    const now = this.now();
    for (const [number, { value }] of this.entries) {
      if (now - value.at < DELETION_LOG_WINDOW_MS) break;
      this.remove(number);
    }
    for (const [key, { at }] of this.restoredItems) {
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
   * so each comes back. Past 10,000 entries it drops the oldest, with one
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
        ? [new Rewrites(reading, first.rewrites)]
        : [new Rewrites(reading, first.rewrites), new Rewrites(reading, last.rewrites)];
      if (local) {
        this.retireCharacters(
          blockId,
          restored.filter((each) => first.unpaired.has(each) || last.unpaired.has(each))
        );
      }
      this.handOver(reading, pairings);
      if (!local) continue;
      const windows = windowsByLook(restored);
      for (const character of deleted) {
        if (mayWriteAgain(windows, character)) continue;
        const { at: place, content, id, marks } = character;
        const [before, ...otherBefores] = pairings.map((each) => each.neighbour(place, -1));
        const [after, ...otherAfters] = pairings.map((each) => each.neighbour(place, 1));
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
        formats.set(itemKey(id), { key, value });
        this.formats.set(blockId, formats);
        this.formatTimes.delete(itemKey(id));
        this.formatTimes.set(itemKey(id), { at, blockId });
      }
      for (const { id, marks } of reading.restored) {
        this.writtenLooks.delete(itemKey(id));
        this.writtenLooks.set(itemKey(id), { at, marks });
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
   * wrote again, the latter as its new id (`Rewrites.neighbour`), as a character deleted beside it
   * would take: a delete of a hard break with the neighbour writes the text past it again.
   * New content the transaction inserted at the deleted neighbour's place hands over nothing: Yjs
   * places it after the whole deleted run, the entry's own item included, so it stands between the
   * entry's neighbours, and the planner places the entry beside it only where Yjs origins make
   * that certain. The entry retires, and its character comes back, where two of the `pairings`
   * hand it over to different neighbours, and where in each of them the neighbour
   * `placingNeighbour` names hands over a character the transaction wrote again.
   */
  private handOver(reading: UnitReading, pairings: readonly Rewrites[]): void {
    const characters = this.characterEntries.get(reading.blockId);
    if (characters === undefined) return;
    const { tokens, previous, next } = reading;
    const deletedAt = new Map<string, number>();
    for (const [at, token] of tokens.entries()) {
      if (token.kind === "deleted") deletedAt.set(itemKey(token.id), at);
    }
    if (deletedAt.size === 0) return;
    const deletedHere = (id: ItemId | null) =>
      id === null ? undefined : deletedAt.get(itemKey(id));
    // For each pairing, an entry's neighbours as it hands them over, and whether it leaves the
    // entry's place unsure.
    const placers = pairings.map((rewrites) => {
      // For each token, how many tokens before it the transaction deleted and wrote again.
      const rewritten = new Int32Array(tokens.length + 1);
      for (const [at, token] of tokens.entries()) {
        const again = token.kind === "deleted" && rewrites.items.has(itemKey(token.id));
        rewritten[at + 1] = rewritten[at] + (again ? 1 : 0);
      }
      const rewroteBetween = (from: number, to: number) => rewritten[to] - rewritten[from + 1] > 0;
      const rewriteOf = (id: ItemId | null) =>
        id === null ? undefined : rewrites.items.get(itemKey(id));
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
          beforeAt === undefined ? entry.before : (beforeNew ?? rewrites.neighbour(beforeAt, -1));
        const after =
          afterAt === undefined ? entry.after : (afterNew ?? rewrites.neighbour(afterAt, 1));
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
    const item = this.unitItems.get(itemKey(unit));
    if (item === undefined) this.unitItems.set(itemKey(unit), { count: 1, id: unit });
    else item.count += 1;
  }

  /** Takes character entry `number`, `value`, out of `index`'s files; the entry itself stays. */
  private unindex(number: number, value: LoggedCharacter): void {
    const { unit, unitBlockId } = value;
    const characters = this.characterEntries.get(unitBlockId);
    characters?.delete(number);
    this.numbers.delete(value);
    if (characters?.size === 0) this.characterEntries.delete(unitBlockId);
    const item = this.unitItems.get(itemKey(unit));
    if (item !== undefined && --item.count === 0) this.unitItems.delete(itemKey(unit));
  }

  /**
   * Retires, for each of `characters` in turn, the oldest entry of `unitBlockId` it restores: the
   * lowest number, since an entry that followed a copy is filed after the entries it was logged
   * before. Every other entry that stands between the same two visible tokens as the restored
   * character retires with it: Yjs places the restore after the deleted run there, so its place
   * beside each of those entries says nothing of where the replacer's copy holds them. The restore
   * is noted with the look of the one it puts back (`restoredLook`), since the replacer's copy can
   * hold that one elsewhere, in that look. The textblock's entries are filed once by content and
   * neighbour, so each character compares only those whose content and neighbour before it may
   * restore.
   */
  private retireCharacters(unitBlockId: string, characters: readonly Restored[]): void {
    const entries = this.characterEntries.get(unitBlockId);
    if (entries === undefined || characters.length === 0) return;
    const byPlace = new Map<string, Set<number>>();
    const byBefore = new Map<string, Set<number>>();
    const byAfter = new Map<string, Set<number>>();
    const keysOf = ({ after, before, content }: LoggedCharacter) => {
      const beforeKey = windowKey(before, START);
      return { after: windowKey(after, END), before: beforeKey, place: `${content}\n${beforeKey}` };
    };
    for (const [number, logged] of entries) {
      const keys = keysOf(logged);
      for (const [files, key] of [
        [byPlace, keys.place],
        [byBefore, keys.before],
        [byAfter, keys.after],
      ] as const) {
        const known = files.get(key);
        if (known === undefined) files.set(key, new Set([number]));
        else known.add(number);
      }
    }
    const retire = (number: number) => {
      const logged = entries.get(number);
      if (logged === undefined) return;
      const keys = keysOf(logged);
      byPlace.get(keys.place)?.delete(number);
      byBefore.get(keys.before)?.delete(number);
      byAfter.get(keys.after)?.delete(number);
      this.remove(number);
    };
    for (const character of characters) {
      let oldest: number | undefined;
      let marks = "";
      for (const before of character.window) {
        for (const number of byPlace.get(`${character.content}\n${before}`) ?? []) {
          const logged = entries.get(number);
          if (logged === undefined || !restores(character, logged)) continue;
          if (oldest === undefined || number < oldest) {
            oldest = number;
            marks = logged.marks;
          }
        }
      }
      if (oldest === undefined) continue;
      retire(oldest);
      this.restoredItems.delete(itemKey(character.id));
      this.restoredItems.set(itemKey(character.id), { at: this.now(), marks });
      for (const [key] of this.restoredItems) {
        if (this.restoredItems.size <= DELETION_LOG_BOUND) break;
        this.restoredItems.delete(key);
      }
      for (const number of [
        ...(byBefore.get(windowKey(character.before, START)) ?? []),
        ...(byAfter.get(windowKey(character.after, END)) ?? []),
      ]) {
        retire(number);
      }
    }
  }
}

/** `id` as a key of a restore's window (`Restored.window`), `edge` for `null`. */
function windowKey(id: ItemId | null, edge: string): string {
  return id === null ? edge : itemKey(id);
}

/**
 * Whether `character` puts back `deleted`: the same content, between the same neighbours. Each
 * call counts as one logged entry compared (`carryWork.logCompared`).
 */
function restores(character: Restored, deleted: Omit<Deleted, "id">): boolean {
  carryWork.logCompared += 1;
  return (
    character.content === deleted.content &&
    character.window.has(windowKey(deleted.before, START)) &&
    character.window.has(windowKey(deleted.after, END))
  );
}

/**
 * A character's content and marks as one key: a character is one code point and its marks are
 * JSON, which holds no raw line feed, so the two read apart.
 */
function lookOf({ content, marks }: { readonly content: string; readonly marks: string }): string {
  return `${content}\n${marks}`;
}

/**
 * The windows of the runs of `restored`, by the look of the characters each run holds: the
 * transaction may have written a deleted character again as one of them (`mayWriteAgain`).
 */
function windowsByLook(restored: readonly Restored[]): Map<string, Set<ReadonlySet<string>>> {
  const windows = new Map<string, Set<ReadonlySet<string>>>();
  for (const character of restored) {
    const look = lookOf(character);
    const known = windows.get(look);
    if (known === undefined) windows.set(look, new Set([character.window]));
    else known.add(character.window);
  }
  return windows;
}

/**
 * Whether the transaction may have written `deleted` again as a character it inserted: one of the
 * same content and marks whose window (`windowsByLook`) holds both its neighbours (`restores`).
 */
function mayWriteAgain(
  windows: ReadonlyMap<string, ReadonlySet<ReadonlySet<string>>>,
  deleted: Deleted
): boolean {
  const before = windowKey(deleted.before, START);
  const after = windowKey(deleted.after, END);
  for (const window of windows.get(lookOf(deleted)) ?? []) {
    if (window.has(before) && window.has(after)) return true;
  }
  return false;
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
 * Deleted characters of one look between the same two neighbours, in their order: an inserted
 * character may write all of them again or none, so a pairing takes them from one end. `indexes`
 * holds each one's place among the textblock's deleted characters, and those from `start` up to
 * `end` are left.
 */
interface PlaceGroup {
  readonly before: string;
  readonly after: string;
  readonly characters: Deleted[];
  readonly indexes: number[];
  start: number;
  end: number;
}

/**
 * The deleted characters `deleted` a pairing has left, by look and then by neighbours, so an
 * inserted character reads only the groups of its own look rather than every deleted character.
 */
function groupsByLook(deleted: readonly Deleted[]): Map<string, PlaceGroup[]> {
  const looks = new Map<string, PlaceGroup[]>();
  const places = new Map<string, PlaceGroup>();
  for (const [index, character] of deleted.entries()) {
    const look = lookOf(character);
    const before = windowKey(character.before, START);
    const after = windowKey(character.after, END);
    const place = `${look}\n${before} ${after}`;
    let group = places.get(place);
    if (group === undefined) {
      group = { after, before, characters: [], end: 0, indexes: [], start: 0 };
      places.set(place, group);
      const known = looks.get(look);
      if (known === undefined) looks.set(look, [group]);
      else known.push(group);
    }
    group.characters.push(character);
    group.indexes.push(index);
    group.end += 1;
  }
  return looks;
}

/**
 * Pairs each character `reading`'s transaction inserted with the first deleted one left that it
 * may have written again (`restores`, in the same marks), from the first inserted on, or,
 * `fromEnd`, with the last one left, from the last inserted on; and the inline nodes it wrote
 * again (`pairInlineNodes`). Equal characters can pair more than one way, and these two pairings
 * are the two extremes.
 */
function pairRewrites(reading: UnitReading, fromEnd: boolean): Pairing {
  const { deleted, restored } = reading;
  const left = groupsByLook(deleted);
  const rewrites = new Map<string, ItemId>();
  const unpaired = new Set<Restored>();
  for (let k = 0; k < restored.length; k++) {
    const character = restored[fromEnd ? restored.length - 1 - k : k];
    let same: PlaceGroup | undefined;
    let sameIndex = 0;
    for (const group of left.get(lookOf(character)) ?? []) {
      if (group.start === group.end) continue;
      if (!character.window.has(group.before) || !character.window.has(group.after)) continue;
      const index = group.indexes[fromEnd ? group.end - 1 : group.start];
      if (same === undefined || (fromEnd ? index > sameIndex : index < sameIndex)) {
        same = group;
        sameIndex = index;
      }
    }
    if (same === undefined) {
      unpaired.add(character);
      continue;
    }
    const taken = same.characters[fromEnd ? --same.end : same.start++];
    rewrites.set(itemKey(taken.id), character.id);
  }
  pairInlineNodes(reading, rewrites);
  return { rewrites, unpaired };
}

/**
 * The characters and inline nodes a pairing wrote again (`items`, by the deleted one's id), and
 * the neighbour of each token of `reading` on either side: the nearest visible token, or a token
 * the transaction deleted and wrote again, as the item it wrote, or `null` at the textblock's
 * start or end. A transaction that deletes a hard break merges two texts and writes the tail of
 * one again, so a character it deletes beside that tail keeps the tail's new item as its
 * neighbour. The neighbours are read for every token at once, the first time one is asked.
 */
class Rewrites {
  private sides:
    | { readonly before: readonly (ItemId | null)[]; readonly after: readonly (ItemId | null)[] }
    | undefined;

  constructor(
    private readonly reading: UnitReading,
    readonly items: ReadonlyMap<string, ItemId>
  ) {}

  /** The neighbour of the token at `at` in the direction `step`. */
  neighbour(at: number, step: -1 | 1): ItemId | null {
    this.sides ??= this.read();
    return (step < 0 ? this.sides.before : this.sides.after)[at];
  }

  private read() {
    const { tokens } = this.reading;
    const standing = (token: Token): ItemId | undefined => {
      if (token.kind === "visible") return token.id;
      return token.kind === "deleted" ? this.items.get(itemKey(token.id)) : undefined;
    };
    const before = new Array<ItemId | null>(tokens.length);
    const after = new Array<ItemId | null>(tokens.length);
    let last: ItemId | null = null;
    for (let at = 0; at < tokens.length; at++) {
      before[at] = last;
      last = standing(tokens[at]) ?? last;
    }
    last = null;
    for (let at = tokens.length - 1; at >= 0; at--) {
      after[at] = last;
      last = standing(tokens[at]) ?? last;
    }
    return { after, before };
  }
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
    forEachStructIn(structs, ranges, (struct) => {
      carryWork.logScanned += 1;
      if (!(struct instanceof Y.Item) || addedBy(transaction, struct)) return;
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
        return;
      }
      if (content instanceof Y.ContentString) {
        keptTextblock(textOwner(struct.parent), true);
        return;
      }
      if (!(content instanceof Y.ContentType) || !(content.type instanceof Y.XmlElement)) return;
      // Every block holds a block id, so an element without one is an inline node.
      const blockId = blockIdBefore(transaction, content.type);
      if (blockId === undefined) {
        keptTextblock(struct.parent, false);
        return;
      }
      const { client: itemClient, clock: itemClock } = struct.id;
      if (!isCarryContainer(content.type) || excluded.has(itemClient, itemClock)) return;
      handed.add(blockId);
      if (!written.has(blockId)) elements.push(blockId);
    });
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
    if (old !== undefined) rewrites.set(itemKey(old), token.id);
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
    window.add(itemKey(token.id));
    if (token.key !== content) return;
  }
}
