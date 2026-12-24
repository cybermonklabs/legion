import { Database } from "bun:sqlite";
import { randomUUID } from "node:crypto";
import { copyFile, mkdir, mkdtemp, rename, rm, stat, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import * as path from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import {
  holdLock,
  linkTree,
  nativesCache,
  OMP_RUN_DEADLINE_MS,
  parseCacheOf,
  warmCacheRoot,
} from "./omp-natives";

const PARSE_CACHE = path.join(".omp", "cache", "legacy-pi-extension-cache.db");

const LOAD_FAILED = "Failed to load extension: ";

/**
 * The parse database kept for binary, started from the warm cache root's database for the
 * binary where the target names one (`warmCacheRoot`).
 */
export async function keptParseCache(binary: string): Promise<string> {
  const natives = await nativesCache(binary);
  const kept = parseCacheOf(natives);
  const warm = warmCacheRoot();
  if (warm !== undefined && !(await exists(kept))) {
    const staging = `${kept}.${process.pid}.${randomUUID()}.tmp`;
    await copyFile(parseCacheOf(path.join(warm, path.basename(natives))), staging);
    await rename(staging, kept);
  }
  return kept;
}

export async function seedParseCache(kept: string, home: string): Promise<void> {
  if (!(await exists(kept))) return;
  const into = path.join(home, PARSE_CACHE);
  await mkdir(path.dirname(into), { recursive: true, mode: 0o755 });
  await copyFile(kept, into);
}

export async function keepParseCache(kept: string, home: string): Promise<void> {
  const from = path.join(home, PARSE_CACHE);
  if (!(await exists(from))) return;
  const staging = `${kept}.${process.pid}.${randomUUID()}.tmp`;
  const database = new Database(from);
  try {
    const count = answers(database);
    if (count <= (await parses(kept))) return;
    database.run("VACUUM INTO ?", [staging]);
    const release = await holdLock(`${kept}.lock`);
    try {
      if (count > (await parses(kept))) await rename(staging, kept);
    } finally {
      await release();
    }
  } finally {
    database.close();
    await rm(staging, { force: true });
  }
}

/**
 * Keeps beside natives (`parseCacheOf`) binary's parse of each of extensions' import graphs:
 * binary lists a provider's models under a fresh HOME that links natives and loads extensions, with
 * its loopback providers disabled and a proxy that answers nothing. Refuses a run that fails or
 * outlasts its deadline, an extension it could not load, and a run that parsed nothing.
 */
export async function warmParseCache(
  binary: string,
  natives: string,
  extensions: readonly string[]
): Promise<void> {
  const home = await mkdtemp(path.join(tmpdir(), "omp-warm-"));
  try {
    const agent = path.join(home, ".omp", "agent");
    await mkdir(agent, { recursive: true });
    await writeFile(
      path.join(agent, "config.yml"),
      "disabledProviders: [ollama, llama.cpp, lm-studio]\n"
    );
    await linkTree(natives, path.join(home, ".omp", "natives"));
    const load = Bun.spawn(
      [
        binary,
        "models",
        "anthropic",
        "--json",
        "--kind",
        "all",
        "--no-extensions",
        ...extensions.flatMap((extension) => ["-e", path.resolve(extension)]),
      ],
      {
        cwd: home,
        env: {
          ...bunCacheOff,
          HOME: home,
          PATH: "/usr/local/bin:/usr/bin:/bin",
          PI_NOTIFICATIONS: "off",
          PI_NO_TITLE: "1",
          HTTPS_PROXY: "http://127.0.0.1:9",
          NO_PROXY: "127.0.0.1,localhost",
        },
        stdin: "ignore",
        stdout: "ignore",
        stderr: "pipe",
        timeout: OMP_RUN_DEADLINE_MS,
        killSignal: "SIGKILL",
      }
    );
    const [code, stderr] = await Promise.all([load.exited, new Response(load.stderr).text()]);
    const run = `${binary} models with ${extensions.join(", ")}`;
    if (code !== 0) {
      const signal =
        load.signalCode === null
          ? ""
          : ` on ${load.signalCode} (its deadline is ${OMP_RUN_DEADLINE_MS} ms)`;
      throw new Error(`${run} exited ${code}${signal}: ${stderr}`);
    }
    const failed = stderr.split("\n").filter((line) => line.includes(LOAD_FAILED));
    if (failed.length > 0) throw new Error(`${run} could not load:\n${failed.join("\n")}`);
    if ((await parses(path.join(home, PARSE_CACHE))) === 0) {
      throw new Error(`${run} parsed no file: ${stderr}`);
    }
    await keepParseCache(parseCacheOf(natives), home);
  } finally {
    await rm(home, { recursive: true, force: true });
  }
}

async function parses(file: string): Promise<number> {
  if (!(await exists(file))) return 0;
  const database = new Database(file);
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
