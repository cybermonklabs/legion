import { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { chmod, mkdir, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import * as path from "node:path";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { temporaryTmpdir } from "@legion/test-fixtures/temporary-tmpdir";
import { type Cleanup, ompRoot } from "./omp-harness";

temporaryTmpdir("omp-root");
restoreEnvironment(["LEGION_TEST_OMP_CACHE", "TEST_SRCDIR", "XDG_CACHE_HOME"]);

const BUILT = "_main/packages/pi-legion/omp_test_cache";
const DIGEST = "0123456789abcdef0123456789abcdef";
const PARSE_TABLE =
  "CREATE TABLE extension_parse_cache (cache_key TEXT PRIMARY KEY, source_type TEXT NOT NULL, [references] TEXT NOT NULL, commonjs_syntax INTEGER NOT NULL)";
const INSERT_PARSE =
  "INSERT INTO extension_parse_cache (cache_key, source_type, [references], commonjs_syntax) VALUES (?, 'module', '[]', 0)";

test("a start under the label's built cache gets a parse cache Oh My Pi can open as it does", async () => {
  const runfiles = path.join(tmpdir(), "runfiles");
  const built = path.join(runfiles, BUILT);
  const natives = path.join(built, DIGEST);
  await mkdir(natives, { recursive: true });
  await writeFile(path.join(natives, "pi_natives.linux-x64.node"), "native");
  const binary = path.join(tmpdir(), "omp-standin");
  await writeFile(binary, "binary", { mode: 0o755 });
  await writeFile(path.join(built, `${DIGEST}.size`), "6");
  const builtParses = new Database(path.join(built, `${DIGEST}.parse-cache.db`));
  builtParses.run(PARSE_TABLE);
  builtParses.run(INSERT_PARSE, ["built"]);
  builtParses.close();
  for (const file of [
    path.join(natives, "pi_natives.linux-x64.node"),
    natives,
    path.join(built, `${DIGEST}.size`),
    path.join(built, `${DIGEST}.parse-cache.db`),
    built,
  ]) {
    await chmod(file, 0o555);
  }
  process.env.TEST_SRCDIR = runfiles;
  process.env.LEGION_TEST_OMP_CACHE = BUILT;
  process.env.XDG_CACHE_HOME = path.join(tmpdir(), "cache");

  const cleanup: Cleanup = [];
  try {
    const { home } = await ompRoot(binary, "omp-root-", cleanup);
    const parses = new Database(path.join(home, ".omp", "cache", "legacy-pi-extension-cache.db"));
    try {
      expect(parses.query("PRAGMA journal_mode=WAL").get()).toEqual({ journal_mode: "wal" });
      expect(parses.query("SELECT cache_key FROM extension_parse_cache").all()).toEqual([
        { cache_key: "built" },
      ]);
      parses.run(INSERT_PARSE, ["parsed in the start"]);
    } finally {
      parses.close();
    }
  } finally {
    for (const step of cleanup.reverse()) await step();
  }
});
