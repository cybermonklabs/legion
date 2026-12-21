// The bounded, insertion-ordered records the plugins keep for a session's whole life, each of
// which drops its oldest entry at a bound of its own. Two shapes carry them, a `Set` for a record
// that is its values alone and a `Map` for one that holds a value beside its key, and the rule is
// written once here in each, so a fix to how the oldest is dropped is made once.
//
// What is not here is a queue: a list of work still in flight, where the oldest entry is dropped
// as the cap that keeps it from growing for ever, not as the record of something seen.

/**
 * Remember `value`, dropping the oldest entries until the record is back inside `max`.
 *
 * A `Set` iterates in insertion order, so its first entry is the one added longest ago, and
 * adding a value the set already holds leaves that order alone. The caller names `max`, which is
 * what each record's own bound says; the loop also holds a record that is already past a bound
 * to it.
 */
export function rememberBounded<T>(remembered: Set<T>, value: T, max: number): void {
  remembered.add(value);
  while (remembered.size > max) {
    const oldest = remembered.values().next().value;
    // A non-empty `Set` always yields one, and no caller names a bound below zero; the check is
    // what keeps a bound of a different shape from looping here forever.
    if (oldest === undefined) break;
    remembered.delete(oldest);
  }
}

/**
 * Remember `key` as `value`, dropping the oldest entries until the record is back inside `max`.
 *
 * A `Map` iterates in insertion order as a `Set` does, and setting a key the map already
 * holds leaves that order alone, so the oldest entry is the one its first key names. `dropped`
 * hears each entry the bound drops, for a record whose caller must say what a drop costs.
 */
export function rememberBoundedEntry<T>(
  remembered: Map<string, T>,
  key: string,
  value: T,
  max: number,
  dropped?: (key: string, value: T) => void
): void {
  remembered.set(key, value);
  while (remembered.size > max) {
    const oldest = remembered.entries().next().value;
    // As above: a non-empty `Map` always yields an entry, and the check is what keeps a bound of
    // a different shape from looping here forever.
    if (oldest === undefined) break;
    remembered.delete(oldest[0]);
    dropped?.(oldest[0], oldest[1]);
  }
}
