/**
 * The spare letters of a copy, which the carry of structural edits (./structural-carry.ts,
 * `lostRuns`) leaves a letter of the page's own out for: the replacer's letters of her copy that
 * no token matched (`sparePool`), and hers that the alignment matched to another writer's letter
 * in other marks (`UnlikePool`).
 */

import * as Y from "yjs";
import { itemKey } from "./item-ranges";
import { inCopy } from "./structural-carry-alignment";
import {
  addedBy,
  characterAt,
  forEachCopyToken,
  marksKey,
  type Reading,
  shownBefore,
} from "./structural-carry-read";
import { carryWork, type DeletionLog, type RemovedFormat } from "./structural-carry-types";
import type { AlignedUnit } from "./structural-carry-units";

/**
 * How many characters or inline nodes of each look a pool holds, by marks and then content: the
 * carry asks only whether one of a look is left, so a take costs no walk of the pool. A take from
 * every look at once (`takeFromEvery`) leaves one of a look only where its count passes them all.
 */
export class LookCounts {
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

  /** Puts `count` of `key` in `marks` in the pool at once, as `count` calls of `add` would. */
  addMany(key: string, marks: string | undefined, count: number): void {
    let keys = this.counts.get(marks);
    if (keys === undefined) {
      keys = new Map();
      this.counts.set(marks, keys);
    }
    keys.set(key, (keys.get(key) ?? 0) + count);
    this.total += count;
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

  /**
   * Takes one of `key` in `marks` out of the pool, or, where none of that look is left, one of
   * `key` in any look, where one is left.
   */
  takeInLookOrAny(key: string, marks: string | undefined): void {
    if (this.take(key, marks)) return;
    for (const keys of this.counts.values()) {
      const left = keys.get(key) ?? 0;
      if (left <= this.everyLook) continue;
      keys.set(key, left - 1);
      this.total -= 1;
      return;
    }
  }

  /**
   * `count` calls of `takeInLookOrAny` at once: one of `key` takes only from a look that still
   * has one, so its own look gives what it has left first, then each look in turn, in the order
   * the pool first held them.
   */
  takeInLookOrAnyMany(key: string, marks: string | undefined, count: number): void {
    let wanted = count;
    const own = this.counts.get(marks);
    const takeFrom = (keys: Map<string, number>) => {
      const left = keys.get(key) ?? 0;
      if (left <= this.everyLook) return;
      const taken = Math.min(wanted, left - this.everyLook);
      keys.set(key, left - taken);
      this.total -= taken;
      wanted -= taken;
    };
    if (own !== undefined) takeFrom(own);
    for (const keys of this.counts.values()) {
      if (wanted === 0) return;
      takeFrom(keys);
    }
  }

  /** Takes `count` of every look out of the pool, where so many are left. */
  takeFromEvery(count: number): void {
    this.everyLook += count;
  }
}

/** The per-letter counts a `RunTally` gathers, zero between runs: one array for every tally. */
const TALLIED = new Int32Array(0x10000);

/**
 * A run of tokens of one look, counted by letter and handed on in one call per letter of the run
 * when the run ends (`end`), or when a token of another look comes: a pool of a million letters
 * then makes a few dozen updates of its maps, not a million. The counts of two letters never
 * meet, and the calls for one letter in one look are alike, so batching them changes no count.
 * A key of more than one code unit is not tallied: the caller hands it on itself.
 */
class RunTally {
  private readonly codes: number[] = [];
  private marks: string | undefined;

  constructor(
    private readonly handOn: (key: string, marks: string | undefined, count: number) => void
  ) {}

  /** Counts `key` in `marks`, answering false for a key it does not tally. */
  add(key: string, marks: string | undefined): boolean {
    if (marks !== this.marks) {
      this.end();
      this.marks = marks;
    }
    if (key.length !== 1) return false;
    const code = key.charCodeAt(0);
    if (TALLIED[code]++ === 0) this.codes.push(code);
    return true;
  }

  /** Hands on the run's counts and clears them. */
  end(): void {
    for (const code of this.codes) {
      this.handOn(String.fromCharCode(code), this.marks, TALLIED[code]);
      TALLIED[code] = 0;
    }
    this.codes.length = 0;
  }
}

/**
 * The replacer's live letters of her copy (`inCopy`) in `unit`'s target that no unit token
 * matched and no delete of the unit takes: a letter written after the copy is no copy, though
 * y-prosemirror's diff can give it the copied letter's look. In a unit that took the fallback,
 * only those beyond the letters the unit accounts for (`keepSurplus`), `boundary` answering, for a
 * client, the highest clock of it the replacer is shown to have held. A unit that falls back by its
 * sizes alone has no target tokens, and matches and deletes none: its copy is read from the target
 * itself (`forEachCopyToken`).
 */
export function sparePool(
  reading: Reading,
  log: DeletionLog,
  unit: AlignedUnit,
  boundary: (client: number) => number
): LookCounts {
  const { matches, replacer, targetTokens } = unit;
  const taken = new Uint8Array(targetTokens.length);
  // By index here and below: `for…of` makes an iterator result per token or letter.
  for (let at = 0; at < matches.length; at++) {
    if (matches[at] >= 0) taken[matches[at]] = 1;
  }
  const deleted = new Set(unit.deletes.map(({ id }) => itemKey(id)));
  const pool = new LookCounts();
  const tally = new RunTally((key, marks, count) => pool.addMany(key, marks, count));
  const put = (key: string, marks: string | undefined) => {
    if (!tally.add(key, marks)) pool.add(key, marks);
  };
  if (unit.fallsBack) forEachCopyToken(reading, unit.target, replacer, put);
  for (let at = 0; at < targetTokens.length; at++) {
    const token = targetTokens[at];
    if (taken[at] === 1 || !token.live || !inCopy(token, replacer)) continue;
    if (deleted.size !== 0 && deleted.has(itemKey(token))) continue;
    put(token.key, token.marks);
  }
  tally.end();
  if (unit.fallback !== undefined) keepSurplus(reading, log, unit, pool, boundary);
  return pool;
}

/**
 * The replacer's live letters of her copy (`inCopy`) in a unit's target that the alignment
 * matched to a letter of another writer than the page in other marks, each by the place of that
 * writer's letter in the unit, and those places by look: the alignment ranks another writer's
 * match above equal marks, so that writer's equal letter beside the page's takes the replacer's
 * copy of the page's. A letter she wrote after the copy is no copy of the page's.
 */
export class UnlikePool {
  private readonly byPlace = new Map<number, number>();
  private readonly byLook = new Map<string, number[]>();
  private nextMatched: Int32Array | undefined;

  constructor(private readonly unit: AlignedUnit) {
    for (let place = 0; place < unit.matches.length; place++) {
      const index = unit.matches[place];
      if (index < 0) continue;
      const matched = unit.targetTokens[index];
      const { marks, own } = unit.tokens[place];
      if (own || marks === matched.marks) continue;
      if (!matched.live || !inCopy(matched, unit.replacer)) continue;
      this.byPlace.set(place, index);
      const looked = `${matched.marks}\u0000${matched.key}`;
      const places = this.byLook.get(looked);
      if (places === undefined) this.byLook.set(looked, [place]);
      else places.push(place);
    }
  }

  /**
   * Takes a letter of `key` in `look` out of the pool, answering whether one was left: any of
   * them where `anywhere`, else only one beside unit token `at`, matched to the nearest matched
   * token on either side with none matched between: `before`, the nearest before it, or -1, or
   * the nearest after it.
   */
  take(key: string, look: string, at: number, before: number, anywhere: boolean): boolean {
    if (this.byPlace.size === 0) return false;
    if (anywhere) {
      const places = this.byLook.get(`${look}\u0000${key}`) ?? [];
      for (let place = places.pop(); place !== undefined; place = places.pop()) {
        if (this.byPlace.delete(place)) return true;
      }
      return false;
    }
    const { matches, targetTokens } = this.unit;
    if (this.nextMatched === undefined) {
      this.nextMatched = new Int32Array(matches.length);
      let next = -1;
      for (let place = matches.length - 1; place >= 0; place--) {
        this.nextMatched[place] = next;
        if (matches[place] >= 0) next = place;
      }
    }
    for (const place of [before, this.nextMatched[at]]) {
      const index = place < 0 ? undefined : this.byPlace.get(place);
      if (index === undefined) continue;
      if (targetTokens[index].key !== key || targetTokens[index].marks !== look) continue;
      this.byPlace.delete(place);
      return true;
    }
    return false;
  }
}

/**
 * Takes out of `spare`, the spare letters of a unit that took the fallback, one for each letter
 * of the unit's element that her copy may hold: every letter of it, live or deleted, by any
 * writer, but the page's own live letters above its boundary, which are the ones the fallback
 * carries; a deleted letter from the page's log or where Yjs kept its content, or, where Yjs
 * collected it and the log does not name it, as one of every look. Each takes one in its own
 * look, or, where none of that look is left, one of its content in any look: the page and her copy
 * can read one letter in different looks, as where the page bolded it unseen. A child of the
 * element Yjs collected whole may have held any number of letters, so it leaves no spare at all.
 * A boundary shows what she had, never what she lacked, and a delete the log does not hold may be
 * another writer's that she never saw. With no match, every letter of the copy would read as a
 * spare, and the page's unseen letters equal to ones she copied would be left out.
 */
function keepSurplus(
  reading: Reading,
  log: DeletionLog,
  unit: AlignedUnit,
  spare: LookCounts,
  boundary: (client: number) => number
): void {
  if (spare.size === 0) return;
  // The count leans to carrying: a letter counted that she never held can make one of the
  // page's letters read twice, but one left out that she held would lose a typed letter.
  const tally = new RunTally((key, marks, count) => spare.takeInLookOrAnyMany(key, marks, count));
  for (let at = 0; at < unit.tokens.length; at++) {
    const { client, clock, key, marks, own } = unit.tokens[at];
    if (own && clock > boundary(client)) continue;
    if (!tally.add(key, marks)) spare.takeInLookOrAny(key, marks);
  }
  tally.end();
  for (const { content, marks } of unit.logged) spare.takeInLookOrAny(content, marks);
  if (unit.element === undefined) return;
  const logged = new Set(unit.logged.map(({ id }) => itemKey(id)));
  const formats = log.removedFormats(unit.targetBlockId);
  for (let child = unit.element._start; child !== null; child = child.right) {
    carryWork.walked += 1;
    const { content } = child;
    if (content instanceof Y.ContentType && content.type instanceof Y.XmlText) {
      takeDeleted(reading, content.type, logged, formats, spare);
    } else if (content instanceof Y.ContentDeleted && !addedBy(reading.transaction, child)) {
      spare.takeFromEvery(Number.POSITIVE_INFINITY);
      return;
    }
  }
}

/**
 * Takes out of `spare` one letter for each of `text`'s letters deleted before the transaction,
 * or by a compensating delete the page has not written yet, whose item `logged` does not name:
 * where Yjs kept its content, in the look the format items Yjs kept before it give it, or of its
 * content in any look; and where Yjs collected it, one of every look, but for a format item the
 * page removed (`formats`).
 */
function takeDeleted(
  reading: Reading,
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
    if (addedBy(reading.transaction, item)) continue;
    const { client, clock } = item.id;
    if (content instanceof Y.ContentFormat) {
      const value: unknown = content.value;
      if (value === null) current.delete(content.key);
      else current.set(content.key, value);
      marks = marksKey(Object.fromEntries(current));
    } else if (content instanceof Y.ContentString) {
      const visible = shownBefore(reading, item);
      const { str } = content;
      for (let offset = 0; offset < str.length; ) {
        const character = characterAt(str, offset);
        const at = clock + offset;
        offset += character.length;
        if (visible && !reading.unwritten.has(client, at)) continue;
        if (logged.has(itemKey({ client, clock: at }))) continue;
        spare.takeInLookOrAny(character, marks);
      }
    } else if (content instanceof Y.ContentDeleted) {
      if (logged.size === 0 && formats.size === 0) {
        spare.takeFromEvery(content.len);
        continue;
      }
      for (let at = clock; at < clock + content.len; at++) {
        const id = itemKey({ client, clock: at });
        if (!logged.has(id) && !formats.has(id)) spare.takeFromEvery(1);
      }
    }
  }
}
