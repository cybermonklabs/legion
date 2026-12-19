/**
 * Remember `value` in `remembered`, dropping the oldest values until the set is back inside `max`.
 * A `Set` iterates in insertion order, so its first value is the one added longest ago, and adding
 * a value the set already holds leaves that order alone.
 */
export function rememberBounded(remembered: Set<string>, value: string, max: number): void {
  remembered.add(value);
  while (remembered.size > max) {
    const oldest = remembered.values().next().value;
    if (oldest === undefined) break;
    remembered.delete(oldest);
  }
}
