import { DELIVERY_LEDGER_TTL_MS } from "@legion/envoy-client/delivery-ledger";
import {
  droppedKeysFormat,
  isDroppedKeys,
  mayHaveDropped,
  withDropped,
} from "@legion/pi-shared/dropped-keys";

/**
 * Keys a session reducer's record keeps in filters, by the time of what each named, in
 * epoch-aligned time slices that a bound forgets once every time a slice covers is 72 hours old
 * at its horizon (`DELIVERY_LEDGER_TTL_MS`): the stream keeps a message no longer, so it shows a
 * frame, and so a card, again only within 72 hours of its first showing, and a key older than
 * that names nothing a later entry or read asks about. The keys a state holds are those of 72
 * hours of traffic, never those of the whole session, so the chance that a key it never held
 * reads as held stays where that traffic puts it.
 *
 * Each slice is the end of the span it covers (exclusive; null for what has no time, which no
 * bound forgets), how many keys were added to it, and those keys in a filter of `SLICE_BITS` bits
 * (`@legion/pi-shared/dropped-keys`). Which slice a key goes to depends on its time alone, and a
 * filter holds the same bits whatever order its keys came in, so a state built on a bounded one
 * holds the slices a state built from every entry holds, as long as each key is added once and
 * horizons do not go back.
 */
export type DroppedSlice = [through: number | null, count: number, filter: string];

/** Bits of each slice's filter: 2 KiB. */
const SLICE_BITS = 1 << 14;

/** The span of each slice: an eighth of 72 hours, so at most nine slices cover a time younger
 *  than 72 hours. */
const SLICE_MS = DELIVERY_LEDGER_TTL_MS / 8;

/** What a state that keeps `DroppedSlice`s puts in its `retains`. */
export const DROPPED_SLICES_FORMAT = `epoch-aligned slices of ${SLICE_MS} ms, each kept until every time it covers is 72 hours old, with its count and ${droppedKeysFormat(SLICE_BITS)} of its keys`;

/** Whether a slice ending at `through` covers a time younger than 72 hours at `horizon`. */
export function sliceLive(through: number | null, horizon: number): boolean {
  return through === null || through > horizon - DELIVERY_LEDGER_TTL_MS;
}

/**
 * The horizon of a card reducer's bound: the record's time `builtAt`, or the newest message time
 * before its cut (`newest`) when that is earlier, so a record built after an idle gap forgets
 * nothing the entries from its cut can show again. With no message yet it forgets nothing. Both
 * only grow, so neither does the horizon.
 */
export function sliceHorizon(builtAt: number, newest: number | null): number {
  return newest === null ? Number.NEGATIVE_INFINITY : Math.min(builtAt, newest);
}

/** The slices of `slices` live at `horizon`, with each of `added` (the time of what it names,
 *  null for none, and its keys) counted and added to the slice its time falls in, where that slice
 *  is live; by end, null last. */
export function withDroppedSlices(
  slices: readonly DroppedSlice[],
  added: Iterable<{ readonly at: number | null; readonly keys: readonly string[] }>,
  horizon: number
): DroppedSlice[] {
  const kept = new Map<number | null, { count: number; filter: string; keys: string[] }>();
  for (const [through, count, filter] of slices) {
    if (sliceLive(through, horizon)) kept.set(through, { count, filter, keys: [] });
  }
  for (const { at, keys } of added) {
    const through = at === null ? null : (Math.floor(at / SLICE_MS) + 1) * SLICE_MS;
    if (!sliceLive(through, horizon)) continue;
    const slice = kept.get(through) ?? { count: 0, filter: "", keys: [] };
    slice.count += 1;
    slice.keys.push(...keys);
    kept.set(through, slice);
  }
  const end = (through: number | null) => through ?? Number.POSITIVE_INFINITY;
  return [...kept]
    .map(
      ([through, slice]): DroppedSlice => [
        through,
        slice.count,
        withDropped(slice.filter, slice.keys, SLICE_BITS),
      ]
    )
    .sort((left, right) => end(left[0]) - end(right[0]));
}

/** Whether a slice of `slices` may hold one of `keys`. */
export function mayHaveDroppedIn(
  slices: readonly DroppedSlice[],
  keys: readonly string[]
): boolean {
  return slices.some(([, , filter]) => keys.some((key) => mayHaveDropped(filter, key)));
}

/** Whether `value` reads as `DroppedSlice`s. */
export function isDroppedSlices(value: unknown): value is DroppedSlice[] {
  return (
    Array.isArray(value) &&
    value.every(
      (slice) =>
        Array.isArray(slice) &&
        slice.length === 3 &&
        (slice[0] === null || Number.isFinite(slice[0])) &&
        Number.isInteger(slice[1]) &&
        slice[1] > 0 &&
        isDroppedKeys(slice[2], SLICE_BITS)
    )
  );
}
