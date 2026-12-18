/** One entry of the blob index: a live blob's location, or a tombstone where a blob was deleted. */
export interface Entry {
  key: string;
  /** When the entry was written, in milliseconds since the epoch. */
  at: number;
  /** A tombstone marks a deleted blob, and holds no location. */
  tombstone: boolean;
  location?: string;
}

/** How long compaction keeps a tombstone when the caller gives no retention window: 7 days. */
export const DEFAULT_RETENTION_MS = 7 * 24 * 60 * 60 * 1000;

export interface CompactOptions {
  /** The time of the compaction, in milliseconds since the epoch: now when none is given. */
  now?: number;
  /** How long a tombstone is kept, in milliseconds: DEFAULT_RETENTION_MS when none is given. */
  retentionMs?: number;
}

/** The index after compaction: the newest entry of each key, in key order, less each tombstone
 * older than the retention window. */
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
