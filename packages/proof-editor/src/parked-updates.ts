/**
 * What a Yjs document parks: the structs it cannot integrate yet, since it lacks an item they
 * name, and the deletes of items it does not hold. yjs 13.6.32 exposes both only through these
 * `StructStore` internals: each as the update bytes it keeps, which it replaces rather than
 * changes, so bytes read earlier still say what it parked then, and the clients its parked structs
 * wait for as a map it changes in place. This is the one module that reads them.
 */

import * as Y from "yjs";

/** What a document parked when it was read: its parked structs and deletes, each as update bytes. */
export interface Parked {
  readonly structs: Uint8Array | null;
  readonly deletes: Uint8Array | null;
}

export function parkedOf(doc: Y.Doc): Parked {
  return { deletes: doc.store.pendingDs, structs: doc.store.pendingStructs?.update ?? null };
}

/** The clients whose clocks `doc` waits for to integrate the structs it parks, as they are now. */
export function missingClientsOf(doc: Y.Doc): Set<number> {
  return new Set(doc.store.pendingStructs?.missing.keys() ?? []);
}

/** Whether `doc` parks a struct or a delete that it did not park when `before` was read. */
export function parksMore(before: Parked, doc: Y.Doc): boolean {
  const after = parkedOf(doc);
  return (
    addsPendingStructs(before.structs, after.structs) ||
    addsPendingDeletes(before.deletes, after.deletes)
  );
}

/** Whether `ranges`, in clock order, cover every clock from `clock` on for `len`. */
function covers(
  ranges: readonly { clock: number; len: number }[],
  clock: number,
  len: number
): boolean {
  let cursor = clock;
  const end = clock + len;
  for (const range of ranges) {
    if (range.clock > cursor) {
      return false;
    }
    cursor = Math.max(cursor, range.clock + range.len);
    if (cursor >= end) {
      return true;
    }
  }
  return false;
}

/** Whether applying an update added a parked delete that the live document did not already hold. */
export function addsPendingDeletes(before: Uint8Array | null, after: Uint8Array | null): boolean {
  if (after === null) {
    return false;
  }
  if (before === null) {
    return true;
  }
  const beforeDeletes = Y.decodeUpdateV2(before).ds.clients;
  const afterDeletes = Y.decodeUpdateV2(after).ds.clients;
  for (const [client, afterRanges] of afterDeletes) {
    const beforeRanges = beforeDeletes.get(client) ?? [];
    for (const range of afterRanges) {
      if (!covers(beforeRanges, range.clock, range.len)) {
        return true;
      }
    }
  }
  return false;
}

/**
 * Whether `after`, a document's parked structs, holds one that `before` did not. A merge of parked
 * updates fills each gap between a client's structs with a `Skip`, which parks nothing.
 */
function addsPendingStructs(before: Uint8Array | null, after: Uint8Array | null): boolean {
  if (after === null || after === before) {
    return false;
  }
  if (before === null) {
    return true;
  }
  const held = new Map<number, { clock: number; len: number }[]>();
  for (const struct of Y.decodeUpdateV2(before).structs) {
    if (struct instanceof Y.Skip) continue;
    const { client, clock } = struct.id;
    const ranges = held.get(client) ?? [];
    ranges.push({ clock, len: struct.length });
    held.set(client, ranges);
  }
  for (const ranges of held.values()) ranges.sort((left, right) => left.clock - right.clock);
  return Y.decodeUpdateV2(after).structs.some(
    (struct) =>
      !(struct instanceof Y.Skip) &&
      !covers(held.get(struct.id.client) ?? [], struct.id.clock, struct.length)
  );
}
