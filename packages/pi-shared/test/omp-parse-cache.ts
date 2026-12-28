import { Database } from "bun:sqlite";
import { randomUUID } from "node:crypto";
import { statSync } from "node:fs";
import { chmod, copyFile, mkdir, rename, rm, stat } from "node:fs/promises";
import * as path from "node:path";
import { holdLock, nativesCache, parseCachePath, requireOmpCacheTime } from "./omp-natives";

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

export function orderParseCache(home: string): void {
  const from = path.join(home, PARSE_CACHE);
  if (statSync(from, { throwIfNoEntry: false }) === undefined) {
    throw new Error(`Oh My Pi's start kept no parse of the plugins under ${from}`);
  }
  const database = new Database(from, { readwrite: true, create: false });
  try {
    if (answers(database) === 0) {
      throw new Error(`Oh My Pi's start kept no parse of the plugins under ${from}`);
    }
    database.run("CREATE TEMP TABLE parsed AS SELECT * FROM extension_parse_cache");
    database.run("DELETE FROM extension_parse_cache");
    database.run("INSERT INTO extension_parse_cache SELECT * FROM parsed ORDER BY cache_key");
    database.run("VACUUM");
  } finally {
    database.close();
  }
}

export async function preparePrewarmParseCache(home: string): Promise<void> {
  requireOmpCacheTime("fresh plugin parse cache ordering");
  orderParseCache(home);
  requireOmpCacheTime("fresh plugin parse cache ordering completion");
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

export async function switchParseCache(from: string, to: string, home: string): Promise<void> {
  await keepParseCache(from, home);
  const file = path.join(home, PARSE_CACHE);
  for (const written of [file, `${file}-wal`, `${file}-shm`]) await rm(written, { force: true });
  await seedParseCache(to, home);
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
