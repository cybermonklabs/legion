export function rememberBounded<T>(remembered: Set<T>, value: T, max: number): void {
  remembered.add(value);
  while (remembered.size > max) {
    const oldest = remembered.values().next().value;
    if (oldest === undefined) break;
    remembered.delete(oldest);
  }
}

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
    if (oldest === undefined) break;
    remembered.delete(oldest[0]);
    dropped?.(oldest[0], oldest[1]);
  }
}
