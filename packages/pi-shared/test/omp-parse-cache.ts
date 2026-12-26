import { Database } from "bun:sqlite";
import { randomUUID } from "node:crypto";
import { chmod, copyFile, mkdir, rename, rm, stat } from "node:fs/promises";
import * as path from "node:path";
import { holdLock, nativesCache, parseCachePath } from "./omp-natives";

const PARSE_CACHE = path.join(".omp", "cache", "legacy-pi-extension-cache.db");

export async function keptParseCache(binary: string): Promise<string> {
  return parseCachePath(await nativesCache(binary));
}

export async function seedParseCache(kept: string, home: string): Promise<void> {
  if (!(await exists(kept))) return;
  const into = path.join(home, PARSE_CACHE);
  await mkdir(path.dirname(into), { recursive: true, mode: 0o755 });
  await copyFile(kept, into);
  await chmod(into, 0o644);
}

export async function keepParseCache(kept: string, home: string): Promise<void> {
  await snapshotParseCache(
    kept,
    home,
    () => keptAnswers(kept),
    async (staging, count) => {
      const release = await holdLock(`${kept}.lock`);
      try {
        if (count > (await keptAnswers(kept))) await rename(staging, kept);
      } finally {
        await release();
      }
    }
  );
}

/** Snapshots into one Bazel action's exclusively owned output, not a shared runtime cache. */
export async function snapshotPrivateBuildParseCache(kept: string, home: string): Promise<void> {
  await snapshotParseCache(
    kept,
    home,
    async () => 0,
    (staging) => rename(staging, kept)
  );
}

async function snapshotParseCache(
  kept: string,
  home: string,
  keptCount: () => Promise<number>,
  publish: (staging: string, count: number) => Promise<void>
): Promise<void> {
  const from = path.join(home, PARSE_CACHE);
  if (!(await exists(from))) return;
  const staging = `${kept}.${process.pid}.${randomUUID()}.tmp`;
  const database = new Database(from);
  try {
    const count = answers(database);
    if (count <= (await keptCount())) return;
    database.run("VACUUM INTO ?", [staging]);
    await publish(staging, count);
  } finally {
    database.close();
    await rm(staging, { force: true });
  }
}

async function keptAnswers(kept: string): Promise<number> {
  if (!(await exists(kept))) return 0;
  const database = new Database(kept, { readonly: true });
  try {
    return answers(database);
  } finally {
    database.close();
  }
}

function answers(database: Database): number {
  const table = database
    .query<{ name: string }, []>(
      "SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'extension_parse_cache'"
    )
    .get();
  if (table === null) return 0;
  const row = database
    .query<{ count: number }, []>("SELECT count(*) AS count FROM extension_parse_cache")
    .get();
  return row?.count ?? 0;
}

async function exists(file: string): Promise<boolean> {
  try {
    await stat(file);
    return true;
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return false;
    throw error;
  }
}
