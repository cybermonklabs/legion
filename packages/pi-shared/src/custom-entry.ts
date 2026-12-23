export function customEntries(entries: readonly unknown[], customType: string): unknown[] {
  const found: unknown[] = [];
  for (const entry of entries) {
    if (typeof entry !== "object" || entry === null) continue;
    if (!("type" in entry) || entry.type !== "custom") continue;
    if (!("customType" in entry) || entry.customType !== customType) continue;
    if (!("data" in entry)) continue;
    found.push(entry.data);
  }
  return found;
}

export function lastCustomEntry<T>(
  branch: readonly unknown[],
  customType: string,
  read: (data: object) => T | undefined
): T | undefined {
  for (let index = branch.length - 1; index >= 0; index -= 1) {
    const entry = branch[index];
    if (
      typeof entry === "object" &&
      entry !== null &&
      "type" in entry &&
      entry.type === "custom" &&
      "customType" in entry &&
      entry.customType === customType &&
      "data" in entry &&
      typeof entry.data === "object" &&
      entry.data !== null
    ) {
      const value = read(entry.data);
      if (value !== undefined) return value;
    }
  }
  return undefined;
}
