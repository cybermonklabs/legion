/**
 * Yjs items named by id, the structs a delete set names, and their delete by id: the one way the
 * structural carry (./structural-carry-plugin.ts) and the promotion yield (./promotion-yield.ts)
 * delete what another writer wrote. Each caller keeps its own content guard, transaction metadata,
 * history policy and report; this module only finds the items and deletes them.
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
