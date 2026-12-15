import { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { existsSync, mkdirSync, readdirSync } from "node:fs";
import * as path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keepParseCache, seedParseCache } from "./omp-parse-cache";

const fresh = temporaryDirectories("omp-parse-cache");

/** The loader's file under `home`, as Oh My Pi writes it under a HOME with no XDG_CACHE_HOME. */
const cacheOf = (home: string) => path.join(home, ".omp", "cache", "legacy-pi-extension-cache.db");

/** A HOME whose loader's file holds `keys`, written as Oh My Pi writes it: in WAL mode, under its
 *  version, and left open, as a process the case killed leaves it, unless `close`. */
function homeWith(keys: readonly string[], { close = true, version = 3 } = {}) {
  const home = fresh();
  mkdirSync(path.dirname(cacheOf(home)), { recursive: true });
  const database = new Database(cacheOf(home));
  database.run("PRAGMA journal_mode=WAL");
  database.run(
    "CREATE TABLE IF NOT EXISTS extension_parse_cache (cache_key TEXT PRIMARY KEY, source_type TEXT NOT NULL, [references] TEXT NOT NULL, commonjs_syntax INTEGER NOT NULL)"
  );
  database.run(`PRAGMA user_version = ${version}`);
  for (const key of keys) {
    database.run("INSERT INTO extension_parse_cache VALUES (?, 'module', '[]', 0)", [key]);
  }
  if (close) database.close();
  return { home, database };
}

/** The keys and the version of the SQLite file `file`. */
function read(file: string) {
  const database = new Database(file, { readonly: true });
  try {
    return {
      keys: database
        .query<{ cache_key: string }, []>("SELECT cache_key FROM extension_parse_cache ORDER BY 1")
        .all()
        .map(({ cache_key }) => cache_key),
      version: database.query<{ user_version: number }, []>("PRAGMA user_version").get()
        ?.user_version,
    };
  } finally {
    database.close();
  }
}

// Catches: a kept file that a later, emptier HOME replaces, so the next HOME parses again what an
// earlier one had; a kept file that loses the loader's version, which Oh My Pi reads as another
// format and empties; or a seed that leaves a HOME empty.
test("a HOME keeps its loader's answers for the next only where they outnumber the kept ones, and the next HOME starts with a copy", async () => {
  const kept = path.join(fresh(), "natives.parse-cache.db");
  const first = homeWith(["a", "b"]);
  await keepParseCache(kept, first.home);
  expect(read(kept)).toEqual({ keys: ["a", "b"], version: 3 });

  await keepParseCache(kept, homeWith(["c"]).home);
  expect(read(kept).keys).toEqual(["a", "b"]);
  await keepParseCache(kept, homeWith(["a", "b"]).home);
  expect(read(kept).keys).toEqual(["a", "b"]);

  await keepParseCache(kept, homeWith(["a", "b", "c"]).home);
  expect(read(kept)).toEqual({ keys: ["a", "b", "c"], version: 3 });

  const next = fresh();
  await seedParseCache(kept, next);
  expect(read(cacheOf(next))).toEqual({ keys: ["a", "b", "c"], version: 3 });
  // Only the kept file is left beside it: no staging copy.
  expect(readdirSync(path.dirname(kept))).toEqual(["natives.parse-cache.db"]);
});

// Catches: answers still in the log of a process that never closed the file left out, so the kept
// file is short; or a HOME with no file, or a file with no table, that throws or keeps an empty one.
test("the answers in a writer's log are kept, and a HOME with no answers keeps nothing and seeds nothing", async () => {
  const kept = path.join(fresh(), "natives.parse-cache.db");
  const open = homeWith(["a", "b"], { close: false });
  expect(existsSync(`${cacheOf(open.home)}-wal`)).toBe(true);
  await keepParseCache(kept, open.home);
  open.database.close();
  expect(read(kept).keys).toEqual(["a", "b"]);

  const other = path.join(fresh(), "natives.parse-cache.db");
  await keepParseCache(other, fresh());
  const tableless = fresh();
  mkdirSync(path.dirname(cacheOf(tableless)), { recursive: true });
  new Database(cacheOf(tableless)).close();
  await keepParseCache(other, tableless);
  expect(existsSync(other)).toBe(false);

  const next = fresh();
  await seedParseCache(other, next);
  expect(existsSync(cacheOf(next))).toBe(false);
});
