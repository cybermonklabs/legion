export interface Entry {
  key: string;
  at: number;
  tombstone: boolean;
  location?: string;
}

export const DEFAULT_RETENTION_MS = 7 * 24 * 60 * 60 * 1000;

export interface CompactOptions {
  now?: number;
  retentionMs?: number;
}

export function compact(entries: readonly Entry[], options: CompactOptions = {}): Entry[] {
  const now = options.now ?? Date.now();
  const retention = options.retentionMs ?? DEFAULT_RETENTION_MS;
  const newest = new Map<string, Entry>();
  for (const entry of entries) {
    const seen = newest.get(entry.key);
    if (seen === undefined || entry.at >= seen.at) newest.set(entry.key, entry);
  }
  const compacted = [...newest.values()].filter(
    (entry) => !entry.tombstone || now - entry.at <= retention
  );
  return compacted.sort((a, b) => (a.key < b.key ? -1 : a.key > b.key ? 1 : 0));
}
