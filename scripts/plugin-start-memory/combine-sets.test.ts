import { describe, expect, test } from "bun:test";
import { chmod, mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import type { Reading } from "./probe.ts";

const bun = hostTool("bun") ?? process.execPath;
const script = join(import.meta.dir, "plugin-start-memory.ts");
const makeDirectory = temporaryDirectories("plugin-start-memory-combine-sets");

interface Summary {
  conditions: {
    ompSha256: string;
    versions: { "pi-envoy": string; "pi-legion": string };
    packedCommit: string | null;
    pluginArm: "both" | "envoy" | "legion";
    primed: {
      plugins: string;
      commit: string | null;
      omp: string;
      ompSha256: string;
      files: Array<{ path: string; hash: string }>;
      time: string;
    };
  };
  pairs: Array<{
    pair: number;
    file: string;
    order: "none-first" | "both-first";
    noneAnonKiB: number;
    pluginAnonKiB: number;
    differenceMiB: number;
  }>;
  medians: {
    noneAnonKiB: number;
    noneAnonMiB: number;
    pluginAnonKiB: number;
    pluginAnonMiB: number;
  };
  difference: { mib: number; boundMiB: number; pass: boolean };
  time: string;
}

/** A complete combine --out record with thirteen pairs and its own priming start. */
function summary(
  directory: string,
  index: number,
  differenceMiB = 40,
  noneMiB = 200,
  packedCommit: string | null = "c".repeat(40)
): Summary {
  const noneAnonKiB = noneMiB * 1024;
  const pluginAnonKiB = noneAnonKiB + differenceMiB * 1024;
  return {
    conditions: {
      ompSha256: "a".repeat(64),
      versions: { "pi-envoy": "@sjawhar/pi-envoy@1.0.0", "pi-legion": "@sjawhar/pi-legion@1.0.0" },
      packedCommit,
      pluginArm: "both",
      primed: {
        plugins: "/opt/legion",
        commit: packedCommit,
        omp: "/opt/omp/bin/omp.real",
        ompSha256: "a".repeat(64),
        files: [
          { path: "/harness/probe.ts", hash: "123abc" },
          { path: "/opt/legion/pi-envoy/dist/envoy.js", hash: "456def" },
          { path: "/opt/legion/pi-legion/dist/legion.js", hash: "789abc" },
        ],
        time: `2026-12-01T00:${String(index).padStart(2, "0")}:00.000Z`,
      },
    },
    pairs: Array.from({ length: 13 }, (_, i) => ({
      pair: i + 1,
      file: join(directory, `set${index}-pair${i + 1}.json`),
      order: i % 2 === 0 ? "none-first" : "both-first",
      noneAnonKiB,
      pluginAnonKiB,
      differenceMiB,
    })),
    medians: {
      noneAnonKiB,
      noneAnonMiB: Number(noneMiB.toFixed(1)),
      pluginAnonKiB,
      pluginAnonMiB: Number((pluginAnonKiB / 1024).toFixed(1)),
    },
    difference: { mib: differenceMiB, boundMiB: 45, pass: differenceMiB <= 45 },
    time: "2026-12-01T01:00:00.000Z",
  };
}

async function writeSets(directory: string, sets: readonly unknown[]): Promise<string[]> {
  const files: string[] = [];
  for (const [i, set] of sets.entries()) {
    const file = join(directory, `summary${i + 1}.json`);
    await writeFile(file, JSON.stringify(set));
    files.push(file);
  }
  return files;
}

async function run(directory: string, args: string[]) {
  const child = Bun.spawn([bun, script, ...args], {
    cwd: directory,
    env: { PATH: process.env.PATH, HOME: directory, TMPDIR: directory, ...bunCacheOff },
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, exitCode] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { stdout, stderr, exitCode };
}

/** Refusals print no partial result and leave --out uncreated. */
async function refuse(directory: string, sets: readonly unknown[], reason: string) {
  const files = await writeSets(directory, sets);
  const out = join(directory, "aggregate.json");
  const result = await run(directory, ["combine-sets", ...files, "--out", out]);
  expect(result.exitCode).toBe(2);
  expect(result.stdout).toBe("");
  expect(result.stderr).toContain(reason);
  expect(await Bun.file(out).exists()).toBe(false);
}

describe("combine-sets", () => {
  test("uses the median of set differences, not an average or pooled readings", async () => {
    const directory = makeDirectory();
    const differences = [70, 10, 500, 45, 20];
    // Pooling the 65 readings of each arm gives 320 - 200 = 120 MiB; the average is 129.
    const baselines = [100, 400, 200, 0, 300];
    const sets = differences.map((difference, i) =>
      summary(directory, i + 1, difference, baselines[i])
    );
    const files = await writeSets(directory, sets);
    const out = join(directory, "aggregate.json");
    const result = await run(directory, ["combine-sets", ...files, "--out", out]);
    expect(result.exitCode).toBe(0);
    expect(result.stdout).toContain("median of set differences: 45.0 MiB");
    expect(result.stdout).toContain("bound 45 MiB: pass");
    const aggregate = JSON.parse(await readFile(out, "utf8"));
    expect(aggregate.difference).toEqual({ mib: 45, boundMiB: 45, pass: true });
    expect(aggregate.conditions).toEqual({
      ompSha256: sets[0].conditions.ompSha256,
      versions: sets[0].conditions.versions,
      packedCommit: sets[0].conditions.packedCommit,
      pluginArm: "both",
      primedFiles: sets[0].conditions.primed.files,
    });
    expect(aggregate.sets).toEqual(
      sets.map((record, i) => ({
        set: i + 1,
        file: files[i],
        differenceMiB: differences[i],
        record,
      }))
    );
    expect(aggregate.sets[0].record.difference.pass).toBe(false);
    expect(aggregate.sets[2].record.difference.pass).toBe(false);
    expect(typeof aggregate.time).toBe("string");
  });

  test("keeps an unrounded just-over-45 result and exits 0 for a failed bound", async () => {
    const directory = makeDirectory();
    const over = 45 + 1 / 1024;
    const files = await writeSets(
      directory,
      [44, 45, over, 80, 90].map((difference, i) => summary(directory, i + 1, difference))
    );
    const out = join(directory, "aggregate.json");
    const result = await run(directory, ["combine-sets", ...files, "--out", out]);
    expect(result.exitCode).toBe(0);
    expect(result.stdout).toContain("median of set differences: 45.0 MiB");
    expect(result.stdout).toContain("bound 45 MiB: fail");
    expect(JSON.parse(await readFile(out, "utf8")).difference).toEqual({
      mib: over,
      boundMiB: 45,
      pass: false,
    });
  });

  test("accepts an explicit bound without --out", async () => {
    const directory = makeDirectory();
    const files = await writeSets(
      directory,
      [44, 45, 46, 80, 90].map((difference, i) => summary(directory, i + 1, difference))
    );
    const result = await run(directory, ["combine-sets", ...files, "--bound-mib", "46"]);
    expect(result.exitCode).toBe(0);
    expect(result.stdout).toContain("median of set differences: 46.0 MiB");
    expect(result.stdout).toContain("bound 46 MiB: pass");
    expect(result.stderr).toBe("");
  });

  test.each(["/opt/legion", "/another/installed-plugins"])(
    "accepts five null packed commits without relying on the directory name %s",
    async (plugins) => {
      const directory = makeDirectory();
      const sets = Array.from({ length: 5 }, (_, i) => summary(directory, i + 1, 40, 200, null));
      for (const set of sets) set.conditions.primed.plugins = plugins;
      const files = await writeSets(directory, sets);
      const out = join(directory, "aggregate.json");
      const result = await run(directory, ["combine-sets", ...files, "--out", out]);
      expect(result.exitCode).toBe(0);
      expect(result.stdout).toContain("commit: none (no packed.json)");
      expect(JSON.parse(await readFile(out, "utf8")).conditions.packedCommit).toBeNull();
    }
  );

  test.each([false, true])(
    "refuses null/string packed commits (null first: %j)",
    async (nullFirst) => {
      const directory = makeDirectory();
      const sets = Array.from({ length: 5 }, (_, i) =>
        summary(directory, i + 1, 40, 200, nullFirst ? null : "c".repeat(40))
      );
      sets[4].conditions.packedCommit = nullFirst ? "c".repeat(40) : null;
      sets[4].conditions.primed.commit = sets[4].conditions.packedCommit;
      await refuse(directory, sets, "packed commit");
    }
  );

  test.each([0, 1, 4, 6])("refuses %i sets instead of five", async (count) => {
    const directory = makeDirectory();
    await refuse(
      directory,
      Array.from({ length: count }, (_, i) => summary(directory, i + 1)),
      "takes exactly 5 combine summary files"
    );
  });

  const identityChanges: Array<[string, (set: Summary) => void, string]> = [
    [
      "ompSha256",
      (set) => {
        set.conditions.ompSha256 = "b".repeat(64);
      },
      "omp sha256",
    ],
    [
      "pi-envoy version",
      (set) => {
        set.conditions.versions["pi-envoy"] = "@sjawhar/pi-envoy@2.0.0";
      },
      "plugin versions",
    ],
    [
      "pi-legion version",
      (set) => {
        set.conditions.versions["pi-legion"] = "@sjawhar/pi-legion@2.0.0";
      },
      "plugin versions",
    ],
    [
      "packedCommit",
      (set) => {
        set.conditions.packedCommit = "d".repeat(40);
      },
      "packed commit",
    ],
    [
      "pluginArm",
      (set) => {
        set.conditions.pluginArm = "envoy";
      },
      "plugin arm",
    ],
    [
      "primed file path",
      (set) => {
        set.conditions.primed.files[0].path = "/different/probe.ts";
      },
      "primed files",
    ],
    [
      "primed file hash",
      (set) => {
        set.conditions.primed.files[0].hash = "abcdef";
      },
      "primed files",
    ],
  ];
  test.each(identityChanges)("refuses mismatched %s", async (_name, change, reason) => {
    const directory = makeDirectory();
    const sets = Array.from({ length: 5 }, (_, i) => summary(directory, i + 1));
    change(sets[4]);
    await refuse(directory, sets, reason);
  });

  test.each(["ompSha256", "versions", "packedCommit", "pluginArm", "primed"])(
    "refuses conditions.%s even when every set omits it",
    async (field) => {
      const directory = makeDirectory();
      const sets = Array.from({ length: 5 }, (_, i) => {
        const set = summary(directory, i + 1);
        return {
          ...set,
          conditions: Object.fromEntries(
            Object.entries(set.conditions).filter(([key]) => key !== field)
          ),
        };
      });
      await refuse(directory, sets, `conditions.${field}`);
    }
  );

  const badPriming: Array<[string, unknown]> = [
    ["cold", null],
    ["boolean", true],
    ["array", []],
    ["empty record", {}],
    ["timestamp alone", { time: "2026-12-01T00:00:00.000Z" }],
  ];
  test.each(badPriming)("refuses a %s priming record", async (_name, primed) => {
    const directory = makeDirectory();
    const sets = Array.from({ length: 5 }, (_, i) => summary(directory, i + 1));
    const invalid = sets.map((set) => ({ ...set, conditions: { ...set.conditions, primed } }));
    await refuse(directory, invalid, "nonnull warm-cache priming record");
  });

  test.each(["plugins", "commit", "omp", "ompSha256", "files", "time"])(
    "refuses priming records missing %s",
    async (field) => {
      const directory = makeDirectory();
      const sets = Array.from({ length: 5 }, (_, i) => {
        const set = summary(directory, i + 1);
        const primed = Object.fromEntries(
          Object.entries(set.conditions.primed).filter(([key]) => key !== field)
        );
        return { ...set, conditions: { ...set.conditions, primed } };
      });
      await refuse(directory, sets, "nonnull warm-cache priming record");
    }
  );

  test.each([12, 14])("refuses a set with %i pair rows", async (count) => {
    const directory = makeDirectory();
    const sets = Array.from({ length: 5 }, (_, i) => summary(directory, i + 1));
    sets[4].pairs = Array.from({ length: count }, (_, i) => sets[4].pairs[i % 13]);
    await refuse(directory, sets, "exactly 13 pair rows");
  });

  test("refuses a wrong pair order", async () => {
    const directory = makeDirectory();
    const sets = Array.from({ length: 5 }, (_, i) => summary(directory, i + 1));
    sets[4].pairs[1].order = "none-first";
    await refuse(directory, sets, "pair row 2 must hold pair 2 with order both-first");
  });

  test("refuses a repeated or misplaced pair ordinal", async () => {
    const directory = makeDirectory();
    const sets = Array.from({ length: 5 }, (_, i) => summary(directory, i + 1));
    sets[4].pairs[2].pair = 1;
    await refuse(directory, sets, "pair row 3 must hold pair 3 with order none-first");
  });

  const badPairRows: Array<[string, unknown]> = [
    ["null", null],
    ["number", 1],
    ["array", []],
    ["empty record", {}],
  ];
  test.each(badPairRows)("refuses a malformed %s pair row", async (_name, pair) => {
    const directory = makeDirectory();
    const sets = Array.from({ length: 5 }, (_, i) => summary(directory, i + 1));
    const invalid = sets.map((set) => ({ ...set, pairs: [pair, ...set.pairs.slice(1)] }));
    await refuse(directory, invalid, "pair row 1 must hold pair 1 with order none-first");
  });

  const badPairFields: Array<[string, unknown]> = [
    ["file", null],
    ["file", 42],
    ["noneAnonKiB", -1],
    ["pluginAnonKiB", "100"],
    ["differenceMiB", null],
  ];
  test.each(badPairFields)("refuses a malformed pair %s: %j", async (field, value) => {
    const directory = makeDirectory();
    const sets = Array.from({ length: 5 }, (_, i) => {
      const set = summary(directory, i + 1);
      return {
        ...set,
        pairs: [{ ...set.pairs[0], [field]: value }, ...set.pairs.slice(1)],
      };
    });
    await refuse(directory, sets, "pair row 1 has no usable file or memory readings");
  });

  test("refuses a repeated priming time", async () => {
    const directory = makeDirectory();
    const sets = Array.from({ length: 5 }, (_, i) => summary(directory, i + 1));
    sets[4].conditions.primed.time = sets[0].conditions.primed.time;
    await refuse(directory, sets, "repeats primed.time");
  });

  test.each(["within a set", "across sets", "through a normalized path"])(
    "refuses a pair file reused %s",
    async (where) => {
      const directory = makeDirectory();
      const sets = Array.from({ length: 5 }, (_, i) => summary(directory, i + 1));
      const source = where === "within a set" ? sets[4] : sets[0];
      sets[4].pairs[1].file = source.pairs[0].file;
      if (where === "through a normalized path") {
        sets[4].pairs[1].file = `${directory}/./set1-pair1.json`;
      }
      await refuse(directory, sets, "repeats pair file");
    }
  );

  const malformed: Array<[string, unknown]> = [
    ["null", null],
    ["array", []],
    ["number", 1],
    ["empty object", {}],
    ["null conditions", { conditions: null }],
  ];
  test.each(malformed)("refuses malformed %s summaries with exit 2", async (_name, input) => {
    const directory = makeDirectory();
    const sets: unknown[] = Array.from({ length: 5 }, (_, i) => summary(directory, i + 1));
    sets[4] = input;
    await refuse(directory, sets, "is not a summary combine wrote");
  });

  test.each(["pairs", "medians", "difference", "time"])("refuses missing %s", async (field) => {
    const directory = makeDirectory();
    const sets = Array.from({ length: 5 }, (_, i) =>
      Object.fromEntries(Object.entries(summary(directory, i + 1)).filter(([key]) => key !== field))
    );
    await refuse(directory, sets, field === "pairs" ? "exactly 13 pair rows" : field);
  });

  test.each([null, "45"])("refuses a nonnumeric set difference %s", async (mib) => {
    const directory = makeDirectory();
    const sets = Array.from({ length: 5 }, (_, i) => {
      const set = summary(directory, i + 1);
      return { ...set, difference: { ...set.difference, mib } };
    });
    await refuse(directory, sets, "finite mib");
  });

  test("refuses an overflowing JSON number as a set difference", async () => {
    const directory = makeDirectory();
    const sets = Array.from({ length: 5 }, (_, i) => summary(directory, i + 1));
    const files = await writeSets(directory, sets);
    await writeFile(files[4], JSON.stringify(sets[4]).replace('"mib":40', '"mib":1e309'));
    const result = await run(directory, ["combine-sets", ...files]);
    expect(result.exitCode).toBe(2);
    expect(result.stdout).toBe("");
    expect(result.stderr).toContain("finite mib");
  });

  test.each(["0", "-1", "1.5", "no", "", "1e3"])("refuses bound %s", async (bound) => {
    const directory = makeDirectory();
    const files = await writeSets(
      directory,
      Array.from({ length: 5 }, (_, i) => summary(directory, i + 1))
    );
    const result = await run(directory, ["combine-sets", ...files, "--bound-mib", bound]);
    expect(result.exitCode).toBe(2);
    expect(result.stdout).toBe("");
    expect(result.stderr).toContain("--bound-mib");
  });

  const badOptions: Array<[string, string[]]> = [
    ["unknown option", ["--unknown", "value"]],
    ["missing value", ["--bound-mib"]],
    ["repeated option", ["--bound-mib", "45", "--bound-mib", "46"]],
  ];
  test.each(badOptions)("refuses a %s", async (_name, options) => {
    const directory = makeDirectory();
    const files = await writeSets(
      directory,
      Array.from({ length: 5 }, (_, i) => summary(directory, i + 1))
    );
    const result = await run(directory, ["combine-sets", ...files, ...options]);
    expect(result.exitCode).toBe(2);
    expect(result.stdout).toBe("");
  });

  test("refuses unreadable JSON", async () => {
    const directory = makeDirectory();
    const files = await writeSets(
      directory,
      Array.from({ length: 5 }, (_, i) => summary(directory, i + 1))
    );
    await writeFile(files[4], "not JSON");
    const result = await run(directory, ["combine-sets", ...files]);
    expect(result.exitCode).toBe(2);
    expect(result.stderr).toContain("cannot be read as JSON");
    expect(result.stdout).toBe("");
  });

  test("never overwrites --out", async () => {
    const directory = makeDirectory();
    const files = await writeSets(
      directory,
      Array.from({ length: 5 }, (_, i) => summary(directory, i + 1))
    );
    const out = join(directory, "aggregate.json");
    await writeFile(out, "keep this result\n");
    const result = await run(directory, ["combine-sets", ...files, "--out", out]);
    expect(result.exitCode).toBe(2);
    expect(result.stderr).toContain("already exists");
    expect(result.stdout).toBe("");
    expect(await readFile(out, "utf8")).toBe("keep this result\n");
  });
});

test("combine uses the difference-of-arm-medians formula and defaults to 45 MiB", async () => {
  const directory = makeDirectory();
  const set = summary(directory, 1);
  const files: string[] = [];
  for (const [i, pair] of set.pairs.entries()) {
    // These paired differences have median 45, but the arm medians differ by 145.
    const arms = pair.order === "none-first" ? ["none", "both"] : ["both", "none"];
    const readings = arms.map((arm) => {
      const anonKiB = (arm === "none" ? (i < 7 ? 0 : 100) : i < 6 ? 0 : 145) * 1024;
      const reading: Reading = {
        takenAtMs: 25_000,
        msAfterSpawn: 25_000,
        anonKiB,
        rssKiB: anonKiB,
        anonByMapping: {},
        heapSize: 0,
        heapCapacity: 0,
        extraMemorySize: 0,
        objectCount: 0,
        functions: 0,
        moduleRecords: 0,
        topTypes: {},
      };
      return { arm, reading };
    });
    const record = {
      conditions: {
        omp: set.conditions.primed.omp,
        ompSha256: set.conditions.ompSha256,
        plugins: set.conditions.primed.plugins,
        versions: set.conditions.versions,
        packedCommit: set.conditions.packedCommit,
        pluginArm: "both",
        parseCache: { dir: join(directory, "cache"), primed: set.conditions.primed },
        order: pair.order,
        argv: { none: ["omp", "--no-extensions"], both: ["omp", "-e", "/opt/legion"] },
        env: [
          "PATH",
          "HOME",
          "TMPDIR",
          "ANTHROPIC_API_KEY",
          "PLUGIN_START_MEMORY_SPAWNED_AT",
          "PLUGIN_START_MEMORY_OUT",
        ],
        readingAtMs: 25_000,
        lateMs: 1_000,
        time: set.time,
      },
      readings,
      differenceMiB: i < 6 ? 0 : i === 6 ? 145 : 45,
      failure: null,
    };
    await writeFile(pair.file, JSON.stringify(record));
    files.push(pair.file);
  }
  const out = join(directory, "combined.json");
  const result = await run(directory, ["combine", ...files, "--out", out]);
  expect(result.exitCode).toBe(0);
  expect(result.stdout).toContain("bound 45 MiB: fail");
  const combined = JSON.parse(await readFile(out, "utf8"));
  expect(combined.difference).toEqual({
    mib: 145,
    boundMiB: 45,
    pass: false,
  });

  const overflowOut = join(directory, "overflow.json");
  const overflow = await run(directory, [
    "combine",
    "--bound-mib",
    "9".repeat(309),
    ...files,
    "--out",
    overflowOut,
  ]);
  expect(overflow.exitCode).toBe(2);
  expect(overflow.stdout).toBe("");
  expect(overflow.stderr).toContain("--bound-mib must be an integer of at least 1");
  expect(await Bun.file(overflowOut).exists()).toBe(false);

  const aggregateFiles = await writeSets(directory, [
    combined,
    ...[10, 20, 30, 40].map((difference, i) => summary(directory, i + 2, difference)),
  ]);
  const aggregate = join(directory, "aggregate.json");
  const aggregation = await run(directory, ["combine-sets", ...aggregateFiles, "--out", aggregate]);
  expect(aggregation.exitCode).toBe(0);
  expect(JSON.parse(await readFile(aggregate, "utf8")).difference).toEqual({
    mib: 30,
    boundMiB: 45,
    pass: true,
  });
});

/**
 * An omp whose no-plugin start writes a reading at once. Its plugin start announces itself in
 * `started` and never ends by itself: with `reads` it first writes a reading, as an omp that is
 * slow to exit after its reading does.
 */
const fakeOmp = (started: string, reads: boolean) => `#!/usr/bin/env bash
write_reading() {
  taken=$((PLUGIN_START_MEMORY_SPAWNED_AT + 25000))
  printf '{"takenAtMs":%s,"msAfterSpawn":25000,"anonKiB":%s,"rssKiB":1,"heapSize":1,"heapCapacity":1,"extraMemorySize":1,"functions":1,"moduleRecords":1}' "$taken" "$1" >"$PLUGIN_START_MEMORY_OUT.part"
  mv "$PLUGIN_START_MEMORY_OUT.part" "$PLUGIN_START_MEMORY_OUT"
}
case "$*" in
*pi-envoy*)
  trap '' TERM
  ${reads ? "write_reading 409600" : ":"}
  touch '${started}'
  exec sleep 60
  ;;
esac
write_reading 204800
`;

test.each([
  { name: "before its reading", reads: false },
  { name: "after its reading", reads: true },
])(
  "a pair that SIGTERM ends in its second start, $name, keeps every reading taken, and combine refuses it",
  async ({ reads }) => {
    const directory = await makeDirectory();
    const omp = join(directory, "omp");
    const started = join(directory, "started");
    await writeFile(omp, fakeOmp(started, reads));
    await chmod(omp, 0o755);
    const plugins = join(directory, "plugins");
    for (const name of ["pi-envoy", "pi-legion"]) {
      await mkdir(join(plugins, name), { recursive: true });
      await writeFile(join(plugins, name, "entry.js"), "export default () => {};\n");
      await writeFile(
        join(plugins, name, "package.json"),
        JSON.stringify({ name, version: "1.0.0", omp: { extensions: ["./entry.js"] } })
      );
    }
    const out = join(directory, "pair1.json");
    const args = [
      "pair",
      "--omp",
      omp,
      "--plugins",
      plugins,
      "--order",
      "none-first",
      "--out",
      out,
    ];
    const child = Bun.spawn([bun, script, ...args], {
      cwd: directory,
      env: { PATH: process.env.PATH, HOME: directory, TMPDIR: directory, ...bunCacheOff },
      stdin: "ignore",
      stdout: "ignore",
      stderr: "pipe",
    });
    const stderr = new Response(child.stderr).text();
    await until(
      "the plugin start, or the harness's own exit",
      async () => child.exitCode !== null || (await Bun.file(started).exists())
    );
    child.kill("SIGTERM");
    expect({ code: await child.exited, stderr: await stderr }).toMatchObject({ code: 143 });
    const kept = JSON.parse(await readFile(out, "utf8"));
    expect(kept).toMatchObject({
      readings: [{ arm: "none", reading: { msAfterSpawn: 25000, anonKiB: 204800 } }],
      differenceMiB: null,
      failure: {
        arm: "both",
        reason: "arm both: interrupted by SIGTERM",
        reading: reads ? { msAfterSpawn: 25000, anonKiB: 409600 } : null,
      },
    });
    expect(kept.readings).toHaveLength(1);
    expect(kept.failure.spawnedAtMs).toBe(reads ? kept.failure.reading.takenAtMs - 25000 : null);

    const combined = await run(directory, [
      "combine",
      ...Array.from({ length: 13 }, () => out),
      "--out",
      join(directory, "summary.json"),
    ]);
    expect(combined.exitCode).toBe(2);
    expect(combined.stderr).toContain("arm both: interrupted by SIGTERM");
    expect(await Bun.file(join(directory, "summary.json")).exists()).toBe(false);
  }
);
