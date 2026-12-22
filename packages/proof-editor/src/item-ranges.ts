/**
 * Yjs items named by id, the structs a delete set names, and their delete by id: the one way the
 * structural carry (./structural-carry-plugin.ts) and the promotion yield (./promotion-yield.ts)
 * delete what another writer wrote. Each caller keeps its own content guard, transaction metadata,
 * history policy and report; this module only finds the items, deletes them, and cleans the
 * formats around a delete as the pages that receive it do. It also holds the reads by id that the
 * carry's modules share: the ids a run of items holds (`ItemClocks`), and the nearest item before
 * and after each place (`nearestEachWay`).
 */

import * as Y from "yjs";

/** A Yjs item id, kept as numbers: an `Item` can be merged into its left neighbour at any time. */
export interface ItemId {
  readonly client: number;
  readonly clock: number;
}

/** `id` as one string, `client:clock`, to key a map or a set by item. */
export function itemKey({ client, clock }: ItemId): string {
  return `${client}:${clock}`;
}

/** Whether `a` and `b` name the same item, or are both `null`. */
export function sameId(a: ItemId | null, b: ItemId | null): boolean {
  return a === null || b === null ? a === b : a.client === b.client && a.clock === b.clock;
}

/** Hands `visit` each of `structs`, one client's structs, that `ranges`, that client's delete set ranges, name. */
export function forEachStructIn(
  structs: Array<Y.Item | Y.GC>,
  ranges: readonly { readonly clock: number; readonly len: number }[],
  visit: (struct: Y.Item | Y.GC) => void
): void {
  for (const { clock, len } of ranges) {
    for (let index = Y.findIndexSS(structs, clock); index < structs.length; index++) {
      const struct = structs[index];
      if (struct.id.clock >= clock + len) break;
      visit(struct);
    }
  }
}

/** The items `length` UTF-16 code units long from `id` on, one for an element. */
export interface ItemRange {
  readonly id: ItemId;
  readonly length: number;
}

/** The code units some item ranges name, read by id; built once from the ranges. */
export class ItemRangeSet {
  private readonly clocks = new Map<number, Set<number>>();

  constructor(ranges: Iterable<ItemRange>) {
    for (const { id, length } of ranges) {
      let clocks = this.clocks.get(id.client);
      if (clocks === undefined) {
        clocks = new Set();
        this.clocks.set(id.client, clocks);
      }
      for (let clock = id.clock; clock < id.clock + length; clock++) clocks.add(clock);
    }
  }

  /** Whether a range names the code unit of `client` at `clock`. */
  has(client: number, clock: number): boolean {
    return this.clocks.get(client)?.has(clock) === true;
  }
}

const NO_CLOCKS: readonly number[] = [];

/**
 * The clocks some item ids name, by client in ascending order, so a run of items finds those it
 * holds by the ids rather than by each of its own clocks; built once from the ids.
 */
export class ItemClocks {
  private readonly clocks = new Map<number, number[]>();

  constructor(ids: Iterable<ItemId>) {
    for (const { client, clock } of ids) {
      const clocks = this.clocks.get(client);
      if (clocks === undefined) this.clocks.set(client, [clock]);
      else clocks.push(clock);
    }
    for (const [client, clocks] of this.clocks) {
      clocks.sort((a, b) => a - b);
      this.clocks.set(
        client,
        clocks.filter((clock, at) => at === 0 || clocks[at - 1] !== clock)
      );
    }
  }

  /** The clocks of `client` it holds from `clock` on and below `clock + length`, in order. */
  within(client: number, clock: number, length: number): readonly number[] {
    const clocks = this.clocks.get(client);
    if (clocks === undefined) return NO_CLOCKS;
    let low = 0;
    let high = clocks.length;
    while (low < high) {
      const middle = (low + high) >>> 1;
      if (clocks[middle] < clock) low = middle + 1;
      else high = middle;
    }
    let end = low;
    while (end < clocks.length && clocks[end] < clock + length) end++;
    return low === end ? NO_CLOCKS : clocks.slice(low, end);
  }
}

/** For each of a run of places, the item nearest before it and after it, `null` past an end. */
export interface NearestItems {
  readonly before: readonly (ItemId | null)[];
  readonly after: readonly (ItemId | null)[];
}

/**
 * For each of `length` places, the item `standing` names at the nearest place before it and after
 * it, or `null` where it names none that way: read in one walk each way, so a run of places it
 * names nothing at is walked once, not once for each of them.
 */
export function nearestEachWay(
  length: number,
  standing: (at: number) => ItemId | undefined
): NearestItems {
  const before = new Array<ItemId | null>(length);
  const after = new Array<ItemId | null>(length);
  let last: ItemId | null = null;
  for (let at = 0; at < length; at++) {
    before[at] = last;
    last = standing(at) ?? last;
  }
  last = null;
  for (let at = length - 1; at >= 0; at--) {
    after[at] = last;
    last = standing(at) ?? last;
  }
  return { after, before };
}

/**
 * Deletes in `transaction` each live item of `ranges` that `accepts` takes, by id, as Yjs's
 * UndoManager does (yjs `UndoManager.js`, `popStackItem`): it splits the items at both ends of each
 * range, so nothing outside a range is deleted, and clears the search markers of each type it
 * deleted from, which a local transaction leaves stale. Hands `deleted` each item it deleted, with
 * the range that named it, in the order of `ranges`.
 */
export function deleteItemRanges<Range extends ItemRange>(
  transaction: Y.Transaction,
  ranges: readonly Range[],
  accepts: (item: Y.Item) => boolean,
  deleted: (item: Y.Item, range: Range) => void
): void {
  const parents = new Set<Y.AbstractType<unknown>>();
  for (const range of ranges) {
    const named = Y.createDeleteSet();
    named.clients.set(range.id.client, [{ clock: range.id.clock, len: range.length }]);
    Y.iterateDeletedStructs(transaction, named, (struct) => {
      if (!(struct instanceof Y.Item) || struct.deleted || !accepts(struct)) return;
      struct.delete(transaction);
      if (struct.parent instanceof Y.AbstractType) parents.add(struct.parent);
      deleted(struct, range);
    });
  }
  for (const parent of parents) {
    if (parent._searchMarker !== null) parent._searchMarker.length = 0;
  }
}

/**
 * Cleans the formats around each of `deleted`, items deleted from texts in `transaction`, as Yjs
 * cleans them on every page that receives the transaction (yjs `YText.js`,
 * `cleanupYTextAfterTransaction`): in the run of format items and deleted items around each, a
 * format item that a later one of its key overwrites goes, and a text that thereby lost a format
 * item is cleaned as a whole. Yjs runs no such cleanup after a local transaction, so without it
 * the page would keep format items every other page drops: its next write through the binding
 * could rest on one of them and drop the one the others kept, and the text would then read in a
 * look nobody wrote.
 */
export function cleanFormatsAround(transaction: Y.Transaction, deleted: readonly Y.Item[]): void {
  const cleaned = new Set<Y.XmlText>();
  for (const each of deleted) {
    const text = each.parent;
    if (!(text instanceof Y.XmlText) || !text._hasFormatting) continue;
    let item: Y.Item | null = each;
    while (item.right !== null && (item.right.deleted || !item.right.countable)) item = item.right;
    const keys = new Set<string>();
    for (; item !== null && (item.deleted || !item.countable); item = item.left) {
      if (item.deleted || !(item.content instanceof Y.ContentFormat)) continue;
      if (!keys.has(item.content.key)) {
        keys.add(item.content.key);
        continue;
      }
      item.delete(transaction);
      cleaned.add(text);
    }
  }
  for (const text of cleaned) Y.cleanupYTextFormatting(text);
}
