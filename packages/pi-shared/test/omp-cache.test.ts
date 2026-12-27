import { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { chmod, mkdir, readdir, readFile, rename, stat, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, timeLeft, until } from "@legion/test-fixtures/wait";
import {
  holdLock,
  linkTree,
  nativesCache,
  parseCachePath,
  populatePrivateBuildNatives,
  writeBuiltSize,
} from "./omp-natives";
import { keepParseCache, seedParseCache, snapshotPrivateBuildParseCache } from "./omp-parse-cache";

const scratch = temporaryDirectories("omp-cache");
restoreEnvironment(["XDG_CACHE_HOME", "LEGION_TEST_OMP_CACHE", "TEST_SRCDIR"]);
const sharedCache = hostGate({ programs: ["flock"] });

const nativeName = "pi_natives.fixture.node";
const parseRelative = path.join(".omp", "cache", "legacy-pi-extension-cache.db");

async function nativeBinary(root: string, payload = "data"): Promise<string> {
  const binary = path.join(root, "extract-natives");
  await writeFile(
    binary,
    [
      "#!/bin/sh",
      `# filename: "${nativeName}", size: 4`,
      'mkdir -p "$HOME/.omp/natives"',
      `cat "$0.payload" > "$HOME/.omp/natives/${nativeName}"`,
      "",
    ].join("\n"),
    { mode: 0o700 }
  );
  await writeFile(`${binary}.payload`, payload);
  return binary;
}

async function parseSource(home: string): Promise<Database> {
  const from = path.join(home, parseRelative);
  await mkdir(path.dirname(from), { recursive: true });
  const database = new Database(from);
  database.run("PRAGMA journal_mode = WAL");
  database.run("CREATE TABLE extension_parse_cache (cache_key TEXT PRIMARY KEY, parsed TEXT)");
  return database;
}

function retainedRows(file: string): { cache_key: string; parsed: string }[] {
  const database = new Database(file, { readonly: true });
  try {
    return database
      .query<{ cache_key: string; parsed: string }, []>(
        "SELECT cache_key, parsed FROM extension_parse_cache ORDER BY cache_key"
      )
      .all();
  } finally {
    database.close();
  }
}

async function runDriver(source: string, env: NodeJS.ProcessEnv = process.env) {
  const child = Bun.spawn([process.execPath, "-e", source], {
    env: { ...env, ...bunCacheOff },
    stdout: "pipe",
    stderr: "pipe",
  });
  try {
    const [code, out, err] = await settled(
      "the cache driver to exit",
      Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ])
    );
    return { code, out, err };
  } finally {
    if (child.exitCode === null) child.kill();
    await child.exited;
  }
}

test("private build caches populate and seed a consumer without any deadline", async () => {
  const root = scratch();
  const binary = await nativeBinary(root);
  const home = path.join(root, "producer-home");
  const output = path.join(root, "output");
  const database = await parseSource(home);
  try {
    database.run("INSERT INTO extension_parse_cache VALUES ('plugin', 'compiled plugin')");
    const env: NodeJS.ProcessEnv = { ...process.env };
    delete env.LEGION_PROOF_DEADLINE_MS;
    delete env.LEGION_DEADLINE_END;
    const { code, out, err } = await runDriver(
      `import { populatePrivateBuildNatives, parseCachePath, writeBuiltSize } from ${JSON.stringify(path.join(import.meta.dir, "omp-natives.ts"))};
import { snapshotPrivateBuildParseCache } from ${JSON.stringify(path.join(import.meta.dir, "omp-parse-cache.ts"))};
const cache = await populatePrivateBuildNatives(${JSON.stringify(output)}, ${JSON.stringify(binary)});
await snapshotPrivateBuildParseCache(parseCachePath(cache), ${JSON.stringify(home)});
await writeBuiltSize(cache, ${JSON.stringify(binary)});
console.log(cache);`,
      env
    );
    expect({ code, err }).toEqual({ code: 0, err: "" });
    const cache = out.trim();
    expect(path.dirname(cache)).toBe(output);
    expect(path.basename(cache)).toMatch(/^[0-9a-f]{32}$/);
    expect((await readdir(output)).sort()).toEqual(
      [
        path.basename(cache),
        `${path.basename(cache)}.parse-cache.db`,
        `${path.basename(cache)}.size`,
      ].sort()
    );
    expect((await stat(path.join(cache, nativeName))).mode & 0o777).toBe(0o500);
    expect(await readFile(`${cache}.size`, "utf8")).toBe(String((await stat(binary)).size));

    const consumer = path.join(root, "consumer-home");
    await linkTree(cache, path.join(consumer, ".omp", "natives"));
    await chmod(parseCachePath(cache), 0o444);
    await seedParseCache(parseCachePath(cache), consumer);
    expect(await readFile(path.join(consumer, ".omp", "natives", nativeName), "utf8")).toBe("data");
    expect(retainedRows(path.join(consumer, parseRelative))).toEqual([
      { cache_key: "plugin", parsed: "compiled plugin" },
    ]);
    expect((await stat(path.join(consumer, parseRelative))).mode & 0o777).toBe(0o644);
  } finally {
    database.close();
  }
});

test("a rejected private native population leaves no published or staged cache", async () => {
  const root = scratch();
  const binary = await nativeBinary(root, "short");
  const output = path.join(root, "output");
  await expect(populatePrivateBuildNatives(output, binary)).rejects.toThrow("extracted it at 5");
  expect(await readdir(output)).toEqual([]);
  await writeFile(`${binary}.payload`, "data");
  const cache = await populatePrivateBuildNatives(output, binary);
  expect(await readFile(path.join(cache, nativeName), "utf8")).toBe("data");
  expect(await readdir(output)).toEqual([path.basename(cache)]);
});

test("private parse snapshots omit missing or empty sources and clean up a failed publication", async () => {
  const root = scratch();
  const home = path.join(root, "home");
  const kept = path.join(root, "parse.db");
  await snapshotPrivateBuildParseCache(kept, home);
  expect(await Bun.file(kept).exists()).toBe(false);
  const database = await parseSource(home);
  try {
    await snapshotPrivateBuildParseCache(kept, home);
    expect(await Bun.file(kept).exists()).toBe(false);
    database.run("INSERT INTO extension_parse_cache VALUES ('plugin', 'compiled plugin')");
    await mkdir(kept);
    await writeFile(path.join(kept, "occupied"), "keep");
    await expect(snapshotPrivateBuildParseCache(kept, home)).rejects.toMatchObject({
      code: "EISDIR",
      syscall: "rename",
    });
    expect((await readdir(root)).sort()).toEqual(["home", "parse.db"]);
    expect(await readFile(path.join(kept, "occupied"), "utf8")).toBe("keep");
  } finally {
    database.close();
  }
});

sharedCache.test(
  "a failed extraction is evicted from the selected native-cache promise",
  async () => {
    const root = scratch();
    const binary = await nativeBinary(root, "short");
    process.env.XDG_CACHE_HOME = path.join(root, "cache");
    delete process.env.LEGION_TEST_OMP_CACHE;
    const failed = nativesCache(binary);
    await expect(failed).rejects.toThrow("extracted it at 5");
    await writeFile(`${binary}.payload`, "data");
    const cache = await nativesCache(binary);
    expect(await readFile(path.join(cache, nativeName), "utf8")).toBe("data");
    expect((await readdir(path.dirname(cache))).sort()).toEqual([
      path.basename(cache),
      `${path.basename(cache)}.lock`,
    ]);
  }
);

sharedCache.test(
  "a failed built-cache acquisition is evicted without changing the build output",
  async () => {
    const root = scratch();
    const binary = await nativeBinary(root);
    const built = path.join(root, "built");
    const cache = await populatePrivateBuildNatives(built, binary);
    await writeBuiltSize(cache, binary);
    process.env.XDG_CACHE_HOME = path.join(root, "runtime-cache");
    process.env.TEST_SRCDIR = root;
    process.env.LEGION_TEST_OMP_CACHE = "built";
    const entriesBeforeFailure = (await readdir(built)).sort();
    const failed = nativesCache(binary);
    await expect(failed).rejects.toMatchObject({
      code: "ENOENT",
      syscall: "copyfile",
      path: parseCachePath(cache),
    });
    expect((await readdir(built)).sort()).toEqual(entriesBeforeFailure);
    const database = await parseSource(path.join(root, "home"));
    try {
      database.run("INSERT INTO extension_parse_cache VALUES ('plugin', 'compiled plugin')");
      await snapshotPrivateBuildParseCache(parseCachePath(cache), path.join(root, "home"));
    } finally {
      database.close();
    }
    const before = await readFile(parseCachePath(cache));
    const entries = (await readdir(built)).sort();
    const acquired = await nativesCache(binary);
    expect(await readFile(path.join(acquired, nativeName), "utf8")).toBe("data");
    expect(retainedRows(parseCachePath(acquired))).toEqual([
      { cache_key: "plugin", parsed: "compiled plugin" },
    ]);
    expect((await readdir(built)).sort()).toEqual(entries);
    expect(await readFile(parseCachePath(cache))).toEqual(before);
  }
);

for (const built of [false, true]) {
  const kind = built ? "built" : "extracted";
  sharedCache.test(
    `shared ${kind} natives refuse contention and acquire after release`,
    async () => {
      const root = scratch();
      const binary = await nativeBinary(root);
      const output = path.join(root, "output");
      const populated = await populatePrivateBuildNatives(output, binary);
      const digest = path.basename(populated);
      const xdg = path.join(root, "runtime");
      const cacheRoot = path.join(xdg, "legion", "test-omp-natives", ...(built ? ["built"] : []));
      const cache = path.join(cacheRoot, digest);
      if (built) {
        await writeBuiltSize(populated, binary);
        const database = await parseSource(path.join(root, "home"));
        try {
          database.run("INSERT INTO extension_parse_cache VALUES ('plugin', 'compiled plugin')");
          await snapshotPrivateBuildParseCache(parseCachePath(populated), path.join(root, "home"));
        } finally {
          database.close();
        }
      }
      await mkdir(cacheRoot, { recursive: true });
      const stale = `${cache}.fill-abandoned`;
      if (!built) await mkdir(stale);
      const lockFile = `${cache}.lock`;
      await writeFile(lockFile, "");
      const release = await holdLock(lockFile);
      const env: NodeJS.ProcessEnv = {
        ...process.env,
        XDG_CACHE_HOME: xdg,
        TEST_SRCDIR: root,
        LEGION_PROOF_DEADLINE_MS: String(Date.now()),
      };
      if (built) env.LEGION_TEST_OMP_CACHE = "output";
      else delete env.LEGION_TEST_OMP_CACHE;
      try {
        const { code, err } = await runDriver(
          `import { nativesCache } from ${JSON.stringify(path.join(import.meta.dir, "omp-natives.ts"))};
await nativesCache(${JSON.stringify(binary)});`,
          env
        );
        expect(code).not.toBe(0);
        expect(err).toContain("without the lock; its wait ends at the proof's deadline");
        expect((await readdir(cacheRoot)).sort()).toEqual(
          built ? [`${digest}.lock`] : [`${digest}.fill-abandoned`, `${digest}.lock`]
        );
        if (!built) expect((await stat(stale)).isDirectory()).toBe(true);
      } finally {
        await release();
      }
      process.env.XDG_CACHE_HOME = xdg;
      process.env.TEST_SRCDIR = root;
      if (built) process.env.LEGION_TEST_OMP_CACHE = "output";
      else delete process.env.LEGION_TEST_OMP_CACHE;
      expect(await nativesCache(binary)).toBe(cache);
      expect(await readFile(path.join(cache, nativeName), "utf8")).toBe("data");
      if (!built) {
        expect((await readdir(cacheRoot)).sort()).toEqual([digest, `${digest}.lock`]);
      }
      const releaseAgain = await holdLock(lockFile);
      await releaseAgain();
    }
  );
}

sharedCache.test(
  "shared parse retention ends at its deadline, removes its snapshot and acquires after release",
  async () => {
    const root = scratch();
    const home = path.join(root, "home");
    const kept = path.join(root, "parse.db");
    const database = await parseSource(home);
    try {
      database.run("INSERT INTO extension_parse_cache VALUES ('plugin', 'compiled plugin')");
      await writeFile(`${kept}.lock`, "");
      const release = await holdLock(`${kept}.lock`);
      try {
        const { code, err } = await runDriver(
          `import { keepParseCache } from ${JSON.stringify(path.join(import.meta.dir, "omp-parse-cache.ts"))};
await keepParseCache(${JSON.stringify(kept)}, ${JSON.stringify(home)});`,
          { ...process.env, LEGION_PROOF_DEADLINE_MS: String(Date.now()) }
        );
        expect(code).not.toBe(0);
        expect(err).toContain("without the lock; its wait ends at the proof's deadline");
        expect((await readdir(root)).sort()).toEqual(["home", "parse.db.lock"]);
      } finally {
        await release();
      }
      await keepParseCache(kept, home);
      expect(retainedRows(kept)).toEqual([{ cache_key: "plugin", parsed: "compiled plugin" }]);
      expect((await readdir(root)).sort()).toEqual(["home", "parse.db", "parse.db.lock"]);
      const releaseAgain = await holdLock(`${kept}.lock`);
      await releaseAgain();
    } finally {
      database.close();
    }
  }
);

sharedCache.test(
  "a shared parse snapshot waiting on its lock cannot replace a fuller winner",
  async () => {
    const root = scratch();
    const home = path.join(root, "home");
    const fullerHome = path.join(root, "fuller-home");
    const kept = path.join(root, "parse.db");
    const database = await parseSource(home);
    const fuller = await parseSource(fullerHome);
    try {
      database.run("INSERT INTO extension_parse_cache VALUES ('plugin', 'compiled plugin')");
      fuller.run(
        "INSERT INTO extension_parse_cache VALUES ('plugin', 'compiled plugin'), ('other', 'compiled other')"
      );
      await writeFile(`${kept}.lock`, "");
      const release = await holdLock(`${kept}.lock`);
      const running = runDriver(
        `import { keepParseCache } from ${JSON.stringify(path.join(import.meta.dir, "omp-parse-cache.ts"))};
await keepParseCache(${JSON.stringify(kept)}, ${JSON.stringify(home)});`,
        {
          ...process.env,
          LEGION_PROOF_DEADLINE_MS: String(Date.now() + Math.floor(timeLeft())),
        }
      );
      let ended:
        | { readonly code: number; readonly err: string }
        | { readonly error: unknown }
        | undefined;
      void running.then(
        (outcome) => {
          ended = outcome;
        },
        (error: unknown) => {
          ended = { error };
        }
      );
      try {
        await until("the smaller parse snapshot to be staged behind the held lock", async () => {
          if (ended !== undefined) {
            if ("error" in ended) throw ended.error;
            throw new Error(
              `the snapshot driver exited ${ended.code} before it staged its snapshot\n${ended.err}`
            );
          }
          return (await readdir(root)).some(
            (name) => name.startsWith("parse.db.") && name.endsWith(".tmp")
          );
        });
        const winner = path.join(root, "winner.db");
        fuller.run("VACUUM INTO ?", [winner]);
        await rename(winner, kept);
      } finally {
        await release();
        await running;
      }
      const { code, err } = await running;
      expect({ code, err }).toEqual({ code: 0, err: "" });
      expect(retainedRows(kept)).toEqual([
        { cache_key: "other", parsed: "compiled other" },
        { cache_key: "plugin", parsed: "compiled plugin" },
      ]);
      expect((await readdir(root)).sort()).toEqual([
        "fuller-home",
        "home",
        "parse.db",
        "parse.db.lock",
      ]);
    } finally {
      database.close();
      fuller.close();
    }
  }
);
