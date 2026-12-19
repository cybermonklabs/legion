// The Oh My Pi extension that plugin-start-memory.ts, beside it, loads into each omp it starts,
// after the run's plugins. At a fixed time after omp was spawned it runs a full garbage collection,
// reads heapStats() and then the process's memory from smaps, and writes one JSON reading. omp
// parses and loads this file as it does any extension, so it imports only node builtins and
// bun:jsc. Every arm loads this same file, which reads in the same order; what the probe itself
// allocates is not subtracted from any figure it writes.
import { heapStats } from "bun:jsc";
import { readFileSync, renameSync, writeFileSync } from "node:fs";

/** How long after omp's spawn the reading is taken; the harness checks each reading against it. */
export const READING_AT_MS = 25_000;

/** anonByMapping keeps a mapping name whose anonymous memory is at least this, in KiB (1 MiB). */
const MAPPING_FLOOR_KIB = 1024;

/** topTypes keeps this many of JavaScriptCore's object types, the most numerous. */
const TOP_TYPES = 15;

/** A mapping's header line in /proc/<pid>/smaps: range, perms, offset, device, inode, pathname. */
const MAPPING_HEADER = /^[0-9a-f]+-[0-9a-f]+ \S+ [0-9a-f]+ \S+ \d+\s*(.*)$/;

/** A field line in /proc/<pid>/smaps, such as `Anonymous:      1234 kB`. */
const KIB_FIELD = /^(\w+):\s+(\d+) kB$/;

/** What the probe writes: sizes from smaps in KiB, sizes from heapStats() in bytes. */
export interface Reading {
  /** Epoch ms of the reading: after the collection, before heapStats() and smaps are read. */
  takenAtMs: number;
  msAfterSpawn: number;
  /** The sum of every mapping's `Anonymous:` line. */
  anonKiB: number;
  /** The sum of every mapping's `Rss:` line. */
  rssKiB: number;
  /** Anonymous KiB by mapping name (`(unnamed)` for none), largest first, groups of 1 MiB or more. */
  anonByMapping: Record<string, number>;
  heapSize: number;
  heapCapacity: number;
  extraMemorySize: number;
  objectCount: number;
  /** objectTypeCounts.Function: the functions alive on the heap. */
  functions: number;
  /** objectTypeCounts.ModuleRecord: the ES modules this process has loaded, Oh My Pi's own among
   *  them, so an import that makes the host evaluate more of itself shows here. */
  moduleRecords: number;
  /** The most numerous object types and their counts, largest first. */
  topTypes: Record<string, number>;
}

function takeReading(spawnedAt: number, out: string): void {
  Bun.gc(true);
  const takenAtMs = Date.now();
  // Read before smaps, so the heap figures leave out what this function allocates to read it: the
  // smaps text, its lines and the totals by mapping.
  const stats = heapStats();
  let anonKiB = 0;
  let rssKiB = 0;
  let mapping = "(unnamed)";
  const byMapping = new Map<string, number>();
  for (const line of readFileSync("/proc/self/smaps", "utf8").split("\n")) {
    const header = MAPPING_HEADER.exec(line);
    if (header) {
      mapping = header[1]?.trimEnd() || "(unnamed)";
      continue;
    }
    const field = KIB_FIELD.exec(line);
    if (field?.[1] === "Anonymous") {
      const kib = Number(field[2]);
      anonKiB += kib;
      byMapping.set(mapping, (byMapping.get(mapping) ?? 0) + kib);
    } else if (field?.[1] === "Rss") {
      rssKiB += Number(field[2]);
    }
  }
  const largestFirst = (a: [string, number], b: [string, number]) => b[1] - a[1];
  const kept = [...byMapping].filter(([, kib]) => kib >= MAPPING_FLOOR_KIB).sort(largestFirst);
  const reading: Reading = {
    takenAtMs,
    msAfterSpawn: takenAtMs - spawnedAt,
    anonKiB,
    rssKiB,
    anonByMapping: Object.fromEntries(kept),
    heapSize: stats.heapSize,
    heapCapacity: stats.heapCapacity,
    extraMemorySize: stats.extraMemorySize,
    objectCount: stats.objectCount,
    functions: stats.objectTypeCounts.Function ?? 0,
    moduleRecords: stats.objectTypeCounts.ModuleRecord ?? 0,
    topTypes: Object.fromEntries(
      Object.entries(stats.objectTypeCounts).sort(largestFirst).slice(0, TOP_TYPES)
    ),
  };
  // The harness waits for the file to exist, so it appears whole: written beside, then renamed.
  const partial = `${out}.${process.pid}.tmp`;
  writeFileSync(partial, JSON.stringify(reading));
  renameSync(partial, out);
}

export default function probe(_pi: unknown): void {
  const spawnedAt = process.env.PLUGIN_START_MEMORY_SPAWNED_AT;
  const out = process.env.PLUGIN_START_MEMORY_OUT;
  if (!spawnedAt || !/^\d+$/.test(spawnedAt) || !out) {
    throw new Error(
      "plugin-start-memory probe: PLUGIN_START_MEMORY_SPAWNED_AT (epoch ms) and PLUGIN_START_MEMORY_OUT (a path) must both be set"
    );
  }
  const at = Number(spawnedAt);
  setTimeout(() => takeReading(at, out), Math.max(0, at + READING_AT_MS - Date.now()));
}
