export interface Entry {
  key: string;
  at: number;
  tombstone: boolean;
  location?: string;
}

export interface CompactOptions {
  now?: number;
}

export function compact(entries: readonly Entry[], options: CompactOptions = {}): Entry[] {
  const newest = new Map<string, Entry>();
  for (const entry of entries) {
    const seen = newest.get(entry.key);
    if (seen === undefined || entry.at >= seen.at) newest.set(entry.key, entry);
  }
  const compacted = [...newest.values()];
  return compacted.sort((a, b) => (a.key < b.key ? -1 : a.key > b.key ? 1 : 0));
}
