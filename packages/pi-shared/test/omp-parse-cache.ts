// Oh My Pi's cache of what its extension loader reads from each source file, for the tests that run
// the real binary under a fresh HOME (omp-harness.ts's ompRoot).
//
// Before Oh My Pi loads an extension given by path (`-e`), its loader walks the extension's whole
// module graph and, for each file, parses the source and walks the tree for its imports, so it can
// point each one at a fresh copy (`?mtime=`) or at the binary's own packages. It keeps each answer
// in a SQLite file under its config root, `cache/legacy-pi-extension-cache.db` (table
// `extension_parse_cache`), keyed by the file's extension and a hash of its source, so a later
// start reads the answer rather than parsing the file again. Under each case's fresh HOME that file
// starts empty, so every start of the real binary parsed every file of pi-envoy's and pi-legion's
// extensions again: on 2026-12-15, one start with both extensions took 9 to 10 CPU-seconds to answer
// its first RPC command where a start with the file already filled took 2.6 to 3.1, and a start
// with no extension 0.9.
//
// So each HOME starts with a copy of the file one earlier HOME of the same binary left (`seed`), and
// each HOME that leaves a fuller file than the kept one replaces it (`keep`). An answer is keyed by
// the source it was read from, so a kept answer for a file that has since changed is never read, and
// the copy is a HOME's own, so no case's start can change another's file.
import { Database } from "bun:sqlite";
import { randomUUID } from "node:crypto";
import { copyFile, mkdir, rename, rm, stat } from "node:fs/promises";
import * as path from "node:path";
import { holdLock, nativesCache } from "./omp-natives";

/** The loader's file under a HOME with no XDG_CACHE_HOME (Oh My Pi's config root is `~/.omp`). */
const PARSE_CACHE = path.join(".omp", "cache", "legacy-pi-extension-cache.db");

/** The kept file for `binary`: beside the shared copy of its natives, which is named for the
 *  binary's content, since the file's format is the binary's own. */
export async function keptParseCache(binary: string): Promise<string> {
  return `${await nativesCache(binary)}.parse-cache.db`;
}

/** Copies the kept file `kept`, where there is one, into `home`, before Oh My Pi first runs there. */
export async function seedParseCache(kept: string, home: string): Promise<void> {
  if (!(await exists(kept))) return;
  const into = path.join(home, PARSE_CACHE);
  await mkdir(path.dirname(into), { recursive: true, mode: 0o755 });
  await copyFile(kept, into);
}

/**
 * Once Oh My Pi has stopped in `home`: replaces the kept file `kept` with `home`'s, written whole
 * through SQLite (`VACUUM INTO`, which reads one snapshot of the file and of the log beside it), and
 * renamed into place, where `home`'s holds more answers than the kept one. The final comparison
 * and rename hold one flock across workers. A HOME where Oh My Pi loaded no extension keeps none.
 */
export async function keepParseCache(kept: string, home: string): Promise<void> {
  const from = path.join(home, PARSE_CACHE);
  if (!(await exists(from))) return;
  const staging = `${kept}.${process.pid}.${randomUUID()}.tmp`;
  const database = new Database(from);
  try {
    const count = answers(database);
    if (count <= (await keptAnswers(kept))) return;
    database.run("VACUUM INTO ?", [staging]);
    const release = await holdLock(`${kept}.lock`);
    try {
      if (count > (await keptAnswers(kept))) await rename(staging, kept);
    } finally {
      await release();
    }
  } finally {
    database.close();
    await rm(staging, { force: true });
  }
}

/**
 * Once one build of Oh My Pi has stopped in `home`, before another starts there: keeps `home`'s
 * file as that build's kept file `from` (`keepParseCache`), then gives `home` a copy of the next
 * build's kept file `to` in its place (`seedParseCache`), so neither build reads an answer the
 * other wrote.
 */
export async function switchParseCache(from: string, to: string, home: string): Promise<void> {
  await keepParseCache(from, home);
  const file = path.join(home, PARSE_CACHE);
  // SQLite would replay the earlier build's log into the copy that replaces the file.
  for (const written of [file, `${file}-wal`, `${file}-shm`]) await rm(written, { force: true });
  await seedParseCache(to, home);
}

/** How many answers the kept file `kept` holds: 0 where there is none. */
async function keptAnswers(kept: string): Promise<number> {
  if (!(await exists(kept))) return 0;
  const database = new Database(kept, { readonly: true });
  try {
    return answers(database);
  } finally {
    database.close();
  }
}

/** How many answers `database` holds: 0 where Oh My Pi made no table in it. */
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
