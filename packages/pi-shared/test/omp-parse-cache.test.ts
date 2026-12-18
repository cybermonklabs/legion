import { Database } from "bun:sqlite";
import { expect, spyOn, test } from "bun:test";
import { existsSync, mkdirSync, readdirSync } from "node:fs";
import * as path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keepParseCache, seedParseCache, switchParseCache } from "./omp-parse-cache";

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
  // Only the kept file and its publication lock remain, with no staging copy.
  expect(readdirSync(path.dirname(kept)).sort()).toEqual([
    "natives.parse-cache.db",
    "natives.parse-cache.db.lock",
  ]);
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

// Catches: a HOME that moves to another build keeping the first build's answers, or losing them,
// so one build's kept file holds another's; or the first build's log left beside the copy, which
// SQLite would replay into it.
test("a HOME that moves to another build keeps its answers as the first build's and starts from the next build's", async () => {
  const first = path.join(fresh(), "first.parse-cache.db");
  const next = path.join(fresh(), "next.parse-cache.db");
  await keepParseCache(next, homeWith(["x"]).home);
  // Left open, as a killed build leaves its file, until every read below is done.
  const open = homeWith(["a", "b"], { close: false });
  expect(existsSync(`${cacheOf(open.home)}-wal`)).toBe(true);

  await switchParseCache(first, next, open.home);

  expect(existsSync(`${cacheOf(open.home)}-wal`)).toBe(false);
  expect(read(first).keys).toEqual(["a", "b"]);
  expect(read(cacheOf(open.home))).toEqual({ keys: ["x"], version: 3 });
  expect(read(next).keys).toEqual(["x"]);
  open.database.close();
});

test("concurrent keepers cannot replace a fuller snapshot with a shorter one", async () => {
  const kept = path.join(fresh(), "natives.parse-cache.db");
  const shorter = homeWith(["a", "b"]).home;
  const fuller = homeWith(["a", "b", "c"]).home;
  // The isolated process controls publication order without changing this runner's modules.
  const script = `
    import { Database } from "bun:sqlite";
    import { mock } from "bun:test";
    import * as fs from "node:fs/promises";
    const rename = fs.rename;
    const ready = Promise.withResolvers();
    const release = Promise.withResolvers();
    let waiting = false;
    const spawn = Bun.spawn.bind(Bun);
    Bun.spawn = (...args) => {
      if (waiting) release.resolve();
      return spawn(...args);
    };
    mock.module("node:fs/promises", () => ({
      ...fs,
      rename: async (from, into) => {
        const database = new Database(from, { readonly: true });
        const count = database.query("SELECT count(*) AS n FROM extension_parse_cache").get().n;
        database.close();
        if (count === 2) {
          waiting = true;
          ready.resolve();
          await release.promise;
        }
        await rename(from, into);
        if (count === 3) release.resolve();
      },
    }));
    // This import must follow installation of the filesystem scheduling boundary.
    const { keepParseCache } = await import(${JSON.stringify(path.join(import.meta.dir, "omp-parse-cache.ts"))});
    const shorter = keepParseCache(${JSON.stringify(kept)}, ${JSON.stringify(shorter)});
    await ready.promise;
    await Promise.all([shorter, keepParseCache(${JSON.stringify(kept)}, ${JSON.stringify(fuller)})]);
  `;
  const child = Bun.spawn([process.execPath, "--eval", script], {
    stdout: "pipe",
    stderr: "pipe",
    timeout: 4_000,
    killSignal: "SIGKILL",
  });
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  expect({ code, stdout, stderr }).toEqual({ code: 0, stdout: "", stderr: "" });
  expect(read(kept).keys).toEqual(["a", "b", "c"]);
});

test("an interrupted snapshot leaves no staging file and preserves its source", async () => {
  const kept = path.join(fresh(), "natives.parse-cache.db");
  const source = homeWith(["a", "b"]);
  const run = Database.prototype.run;
  const failure = spyOn(Database.prototype, "run").mockImplementation(function (
    this: Database,
    ...args: Parameters<Database["run"]>
  ) {
    const result = run.apply(this, args);
    if (args[0] === "VACUUM INTO ?") throw new Error("interrupted snapshot");
    return result;
  });
  try {
    await expect(keepParseCache(kept, source.home)).rejects.toThrow("interrupted snapshot");
  } finally {
    failure.mockRestore();
  }
  expect(readdirSync(path.dirname(kept))).toEqual([]);
  expect(read(cacheOf(source.home)).keys).toEqual(["a", "b"]);
});

test("a killed writer's committed WAL is recovered before its cache is kept", async () => {
  const kept = path.join(fresh(), "natives.parse-cache.db");
  const source = homeWith([]);
  const child = Bun.spawn(
    [
      process.execPath,
      "--eval",
      `import { Database } from "bun:sqlite";
       const database = new Database(${JSON.stringify(cacheOf(source.home))});
       database.run("INSERT INTO extension_parse_cache VALUES ('a', 'module', '[]', 0)");
       process.kill(process.pid, "SIGKILL");`,
    ],
    { stdout: "pipe", stderr: "pipe", timeout: 4_000, killSignal: "SIGKILL" }
  );
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  expect(code).not.toBe(0);
  expect({ stdout, stderr }).toEqual({ stdout: "", stderr: "" });
  expect(existsSync(`${cacheOf(source.home)}-wal`)).toBe(true);
  await keepParseCache(kept, source.home);
  expect(read(kept)).toEqual({ keys: ["a"], version: 3 });
});
