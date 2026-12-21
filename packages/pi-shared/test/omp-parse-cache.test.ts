import { Database } from "bun:sqlite";
import { mkdirSync } from "node:fs";
import * as path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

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
