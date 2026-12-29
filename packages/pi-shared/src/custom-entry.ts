export function customEntries(entries: readonly unknown[], customType: string): unknown[] {
  const found: unknown[] = [];
  for (const entry of entries) {
    const data = customData(entry, customType);
    if (data !== undefined) found.push(data);
  }
  return found;
}

export function customData(entry: unknown, customType: string): unknown {
  if (typeof entry !== "object" || entry === null) return undefined;
  if (!("type" in entry) || entry.type !== "custom") return undefined;
  if (!("customType" in entry) || entry.customType !== customType) return undefined;
  return "data" in entry ? entry.data : undefined;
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
