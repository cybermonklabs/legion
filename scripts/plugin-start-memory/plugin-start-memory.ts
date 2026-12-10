// Measures the anonymous memory the two Oh My Pi plugins, pi-envoy and pi-legion, add to an omp
// process at start. Each run starts omp in RPC mode from an empty HOME and a scrubbed environment,
// with no plugin, one or both, and probe.ts last; the probe reads the process's memory 25 s after
// the spawn, and this program prints the readings, each arm's median and the difference the
// plugins make. The plugins come from a directory as they are, or are packed from a commit of
// this repository as the worker image packs them. README.md beside this file gives every option,
// the conditions and what the output means.
//
//   bun scripts/plugin-start-memory/plugin-start-memory.ts (--plugins <dir> | --commit <rev>) [options]

import {
  accessSync,
  constants,
  copyFileSync,
  cpSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { parseArgs } from "node:util";
import type { Subprocess } from "bun";
import { READING_AT_MS, type Reading } from "./probe.ts";

const REPO = resolve(import.meta.dir, "..", "..");
const PROBE = join(import.meta.dir, "probe.ts");
const DEFAULT_OMP = "/opt/omp/bin/omp.real";
/** The fixed model; the harness sends no RPC request, and startup has only a dummy API key. */
const MODEL = "anthropic/claude-opus-5-5";
const OMP_FLAGS = ["--mode", "rpc", "--no-session", "--no-extensions", "--model", MODEL];
/** A reading taken later than this past READING_AT_MS means omp's load ran past the reading time. */
const LATE_MS = 1_000;
/** How long after the spawn a run waits for its reading. */
const DEADLINE_MS = 60_000;
const POLL_MS = 200;
/** How long omp gets to end after SIGTERM before SIGKILL. */
const TERM_GRACE_MS = 5_000;
const MAX_RUNS = 20;
/** The most the two plugins together may add to the median anonymous memory, in MiB. */
const BOUND_MIB = 120;
const STDERR_TAIL_LINES = 20;
/** The line omp's extension loader writes for an extension it could not import or start. */
const LOAD_FAILURE = "Failed to load extension";
/** Oh My Pi's extension parse cache, under HOME: the one file --warm-parse-cache carries over. */
const PARSE_CACHE = join(".omp", "cache", "legacy-pi-extension-cache.db");

/** Each plugin: its directory name in a plugins directory, its package and its packed bundle. */
const PLUGINS = [
  { dir: "pi-envoy", source: "packages/pi-envoy", entry: "dist/envoy.js", declaresContract: false },
  {
    dir: "pi-legion",
    source: "packages/pi-legion",
    entry: "dist/legion.js",
    declaresContract: true,
  },
] as const;
type PluginDir = (typeof PLUGINS)[number]["dir"];

/** The plugins each arm loads, in load order; the probe loads after them. */
const ARMS = {
  none: [],
  envoy: ["pi-envoy"],
  legion: ["pi-legion"],
  both: ["pi-envoy", "pi-legion"],
} as const satisfies Record<string, readonly PluginDir[]>;
type Arm = keyof typeof ARMS;

const COLUMNS = [
  "arm",
  "run",
  "anonMiB",
  "rssMiB",
  "heapMiB",
  "heapCapacityMiB",
  "extraMiB",
  "functions",
  "msAfterSpawn",
];

/** A bad option or option value: exit 2. */
class UsageError extends Error {}

/** A build or a run that measured nothing: exit 1. */
class RunFailure extends Error {}

type Source =
  | { kind: "commit"; sha: string; keep: string | undefined }
  | { kind: "plugins"; dir: string };

interface Options {
  omp: string;
  source: Source;
  runs: number;
  arms: Arm[];
  warmParseCache: boolean;
  json: string | undefined;
}

interface Launch {
  reading: Reading | null;
  /** How omp ended when it ended before its reading arrived, else null. */
  endedEarly: string | null;
  stderr: string;
}

interface Measured {
  arm: Arm;
  run: number;
  reading: Reading;
}

/** Every scratch path not yet removed, and the omp now running: a signal removes and ends them. */
const scratch = new Set<string>();
let running: Subprocess | undefined;

const progress = (line: string) => console.error(`plugin-start-memory: ${line}`);
const mib = (kib: number) => (kib / 1024).toFixed(1);

function parseOptions(argv: string[]): Options {
  try {
    const { values } = parseArgs({
      args: argv,
      options: {
        omp: { type: "string", default: DEFAULT_OMP },
        commit: { type: "string" },
        plugins: { type: "string" },
        "keep-plugins": { type: "string" },
        runs: { type: "string", default: "3" },
        arms: { type: "string", default: "none,both" },
        "warm-parse-cache": { type: "boolean", default: false },
        json: { type: "string" },
      },
      strict: true,
      allowPositionals: false,
    });

    for (const [option, value] of Object.entries(values)) {
      if (typeof value === "string" && value.length === 0) {
        throw new UsageError(`--${option} must not be empty`);
      }
    }

    const omp = resolve(values.omp);
    let executable = false;
    try {
      executable = statSync(omp).isFile();
      accessSync(omp, constants.X_OK);
    } catch {
      executable = false;
    }
    if (!executable) throw new UsageError(`--omp ${omp} is not an executable file`);

    if ((values.commit === undefined) === (values.plugins === undefined)) {
      throw new UsageError("give exactly one of --commit <rev> and --plugins <dir>");
    }
    const keep = values["keep-plugins"] === undefined ? undefined : resolve(values["keep-plugins"]);
    if (keep !== undefined && values.commit === undefined) {
      throw new UsageError("--keep-plugins applies only with --commit");
    }
    if (keep !== undefined && existsSync(keep)) {
      if (!statSync(keep).isDirectory() || readdirSync(keep).length > 0) {
        throw new UsageError(`--keep-plugins ${keep} exists and is not an empty directory`);
      }
    }
    let source: Source;
    if (values.commit !== undefined) {
      source = { kind: "commit", sha: resolveCommit(values.commit), keep };
    } else {
      const dir = resolve(values.plugins ?? "");
      for (const plugin of PLUGINS) {
        const why = unloadable(join(dir, plugin.dir));
        if (why !== null) throw new UsageError(`--plugins ${dir}: ${why}`);
      }
      source = { kind: "plugins", dir };
    }

    const runs = Number(values.runs);
    if (!/^\d+$/.test(values.runs) || runs < 1 || runs > MAX_RUNS) {
      throw new UsageError(`--runs must be an integer from 1 to ${MAX_RUNS}: ${values.runs}`);
    }

    const arms: Arm[] = [];
    for (const arm of values.arms.split(",")) {
      if (!Object.hasOwn(ARMS, arm)) {
        throw new UsageError(
          `--arms: "${arm}" is no arm; the arms are ${Object.keys(ARMS).join(", ")}`
        );
      }
      if (arms.includes(arm as Arm)) throw new UsageError(`--arms names ${arm} twice`);
      arms.push(arm as Arm);
    }

    const json = values.json === undefined ? undefined : resolve(values.json);
    if (json !== undefined) {
      if (!existsSync(dirname(json)) || !statSync(dirname(json)).isDirectory()) {
        throw new UsageError(`--json ${json}: its parent is not a directory`);
      }
      if (existsSync(json) && !statSync(json).isFile()) {
        throw new UsageError(`--json ${json}: it is not a file`);
      }
    }

    return { omp, source, runs, arms, warmParseCache: values["warm-parse-cache"], json };
  } catch (error) {
    // parseArgs throws a TypeError naming the option for an unknown one or a missing value.
    throw error instanceof UsageError ? error : new UsageError((error as Error).message);
  }
}

/**
 * Why a plugin's manifest would make omp load nothing, or null when its entries name real files.
 * omp silently skips a missing manifest entry, unlike a missing file passed with -e: stderr's
 * load-failure check cannot catch it.
 */
function unloadable(dir: string): string | null {
  const path = join(dir, "package.json");
  if (!existsSync(path)) return `${path} is not there`;
  const manifest = JSON.parse(readFileSync(path, "utf8")) as {
    omp?: { extensions?: unknown };
  };
  const entries = manifest.omp?.extensions;
  if (!Array.isArray(entries) || entries.length === 0) {
    return `${path} names no omp.extensions, so omp would load no plugin`;
  }
  for (const entry of entries) {
    if (typeof entry !== "string") return `${path}: omp.extensions has a non-string entry`;
    const file = join(dir, entry);
    if (!existsSync(file) || !statSync(file).isFile()) {
      return `${path}: omp.extensions names ${entry}, not a file, so omp would skip it and the run would measure nothing`;
    }
  }
  return null;
}

function resolveCommit(rev: string): string {
  const parsed = Bun.spawnSync([
    "git",
    "-C",
    REPO,
    "rev-parse",
    "--verify",
    "--quiet",
    `${rev}^{commit}`,
  ]);
  const sha = parsed.stdout.toString().trim();
  if (parsed.exitCode !== 0 || !/^[0-9a-f]{40}$/.test(sha)) {
    throw new UsageError(`--commit ${rev} names no commit of ${REPO}`);
  }
  return sha;
}

async function sha256(path: string): Promise<string> {
  const hasher = new Bun.CryptoHasher("sha256");
  for await (const chunk of Bun.file(path).stream()) hasher.update(chunk);
  return hasher.digest("hex");
}

/** Runs one build step with this process's environment, and returns its stdout. */
async function step(argv: string[], cwd: string): Promise<string> {
  progress(`${argv.join(" ")}  (in ${cwd})`);
  const child = Bun.spawn(argv, { cwd, stdin: "ignore", stdout: "pipe", stderr: "pipe" });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  if (code !== 0) {
    const output = `${stdout}${stderr}`.trimEnd().split("\n").slice(-40).join("\n");
    throw new RunFailure(`${argv.join(" ")} exited ${code} in ${cwd}; its output ends:\n${output}`);
  }
  return stdout;
}

/**
 * Packs both plugins from commit `sha` into `stage/<plugin dir>` with the steps of the worker
 * image's plugin stage (packages/daemon/docker/worker.Dockerfile): the commit's tree, its frozen
 * install without lifecycle scripts, each manifest pointed at its packed bundle (and pi-legion's
 * given the tree's contract number), `bun pm pack`, and the tarball unpacked. The tree is removed
 * once both are unpacked.
 */
async function packPlugins(sha: string, work: string, stage: string): Promise<void> {
  const tree = join(work, "tree");
  mkdirSync(tree);
  progress(`git archive ${sha} | tar -x -C ${tree}`);
  const archive = Bun.spawn(["git", "-C", REPO, "archive", sha], { stdout: "pipe" });
  const untar = Bun.spawn(["tar", "-x", "-C", tree], { stdin: archive.stdout });
  const [archived, untarred] = await Promise.all([archive.exited, untar.exited]);
  if (archived !== 0 || untarred !== 0) {
    throw new RunFailure(`git archive ${sha} exited ${archived}, and tar -x exited ${untarred}`);
  }
  await step(["bun", "install", "--frozen-lockfile", "--ignore-scripts"], tree);
  const contract = (await step(["bash", "scripts/daemon-contract.sh"], tree)).trim();
  if (!/^\d+$/.test(contract)) {
    throw new RunFailure(`scripts/daemon-contract.sh printed no contract number: "${contract}"`);
  }
  for (const plugin of PLUGINS) {
    const dir = join(tree, plugin.source);
    const manifestPath = join(dir, "package.json");
    const manifest = JSON.parse(readFileSync(manifestPath, "utf8")) as {
      omp: { extensions: string[] };
      legion?: Record<string, unknown>;
    };
    manifest.omp.extensions = [plugin.entry];
    if (plugin.declaresContract) {
      manifest.legion = { ...manifest.legion, daemonApiVersion: Number(contract) };
    }
    writeFileSync(manifestPath, `${JSON.stringify(manifest, null, 2)}\n`);
    await step(["bun", "pm", "pack"], dir);
    const packed = readdirSync(dir).filter((name) => name.endsWith(".tgz"));
    if (packed.length !== 1) {
      throw new RunFailure(`bun pm pack left ${packed.length} tarballs in ${dir}, not one`);
    }
    const into = join(stage, plugin.dir);
    mkdirSync(into);
    await step(["tar", "xzf", join(dir, packed[0]), "-C", into, "--strip-components=1"], dir);
  }
  rmSync(tree, { recursive: true, force: true });
}

/**
 * Starts omp once with HOME and TMPDIR at `home`, waits for the probe's reading or omp's end, then
 * ends omp (SIGTERM, SIGKILL after TERM_GRACE_MS) and waits for its exit. With `readAfterLoad`
 * the probe is told omp was spawned READING_AT_MS earlier, so it reads as soon as it has loaded.
 */
async function launch(
  omp: string,
  extensions: string[],
  home: string,
  readAfterLoad: boolean
): Promise<Launch> {
  const out = join(home, "reading.json");
  const stderrPath = join(home, "omp.stderr");
  const cwd = join(home, "work");
  mkdirSync(cwd);
  const argv = [omp, ...OMP_FLAGS, ...extensions.flatMap((dir) => ["-e", dir]), "-e", PROBE];
  const spawnedAt = Date.now();
  const child = Bun.spawn(argv, {
    cwd,
    // Built from nothing: no role configuration, no LEGION_, ENVOY_ or DISPATCH_ variable, so
    // Envoy is unreachable and every arm starts the same way.
    env: {
      PATH: process.env.PATH ?? "",
      HOME: home,
      TMPDIR: home,
      ANTHROPIC_API_KEY: "x",
      PLUGIN_START_MEMORY_SPAWNED_AT: String(readAfterLoad ? spawnedAt - READING_AT_MS : spawnedAt),
      PLUGIN_START_MEMORY_OUT: out,
    },
    // omp's RPC mode runs while its stdin is open; nothing is ever written to it.
    stdin: "pipe",
    stdout: Bun.file(join(home, "omp.stdout")),
    stderr: Bun.file(stderrPath),
  });
  running = child;
  const ended = () => child.exitCode !== null || child.signalCode !== null;
  while (!ended() && !existsSync(out) && Date.now() < spawnedAt + DEADLINE_MS) {
    await Bun.sleep(POLL_MS);
  }
  const endedEarly = !ended()
    ? null
    : child.exitCode !== null
      ? `exited with code ${child.exitCode}`
      : `was killed by ${child.signalCode}`;
  if (!ended()) {
    child.kill("SIGTERM");
    const killAt = Date.now() + TERM_GRACE_MS;
    while (!ended() && Date.now() < killAt) await Bun.sleep(POLL_MS);
    if (!ended()) child.kill("SIGKILL");
  }
  await child.exited;
  child.stdin.end();
  running = undefined;
  return {
    reading: existsSync(out) ? (JSON.parse(readFileSync(out, "utf8")) as Reading) : null,
    endedEarly,
    stderr: readFileSync(stderrPath, "utf8"),
  };
}

/** The launch's reading; a run that loaded no extension, read nothing or read late is refused. */
function accept(label: string, launched: Launch, checkLateness: boolean): Reading {
  const tail = launched.stderr.trimEnd().split("\n").slice(-STDERR_TAIL_LINES).join("\n");
  const stderr = `\nomp's stderr, last ${STDERR_TAIL_LINES} lines:\n${tail || "(empty)"}`;
  const failures = launched.stderr.split("\n").filter((line) => line.includes(LOAD_FAILURE));
  if (failures.length > 0) {
    throw new RunFailure(
      `${label}: omp did not load an extension, so the run measures nothing:\n${failures.join("\n")}${stderr}`
    );
  }
  const { reading } = launched;
  if (reading === null) {
    const why =
      launched.endedEarly === null
        ? `within ${DEADLINE_MS} ms of the spawn`
        : `before omp ${launched.endedEarly}`;
    throw new RunFailure(`${label}: no reading ${why}${stderr}`);
  }
  if (checkLateness && reading.msAfterSpawn > READING_AT_MS + LATE_MS) {
    throw new RunFailure(
      `${label}: the reading is late: taken ${reading.msAfterSpawn} ms after the spawn, more than ${LATE_MS} ms after ${READING_AT_MS} ms (omp's load ran past the reading time)${stderr}`
    );
  }
  return reading;
}

/**
 * Fills `home`'s parse cache: omp starts once with the same extensions in a HOME of its own, ends
 * once its probe has read, and only the cache's files are copied from there into `home`. Every
 * other file that start wrote stays behind, so the measured run differs from a cold one only in
 * that cache.
 */
async function primeParseCache(
  omp: string,
  extensions: string[],
  home: string,
  label: string
): Promise<void> {
  const primer = mkdtempSync(join(tmpdir(), "psm-prime-"));
  scratch.add(primer);
  try {
    progress(`${label}: priming the parse cache`);
    accept(
      `${label} (priming the parse cache)`,
      await launch(omp, extensions, primer, true),
      false
    );
    const cache = join(primer, PARSE_CACHE);
    if (!existsSync(cache)) {
      throw new RunFailure(`${label} (priming the parse cache): omp left no ${PARSE_CACHE}`);
    }
    mkdirSync(dirname(join(home, PARSE_CACHE)), { recursive: true });
    for (const suffix of ["", "-wal", "-shm"]) {
      if (existsSync(cache + suffix))
        copyFileSync(cache + suffix, join(home, PARSE_CACHE) + suffix);
    }
  } finally {
    rmSync(primer, { recursive: true, force: true });
    scratch.delete(primer);
  }
}

async function measure(options: Options, root: string, arm: Arm, run: number): Promise<Reading> {
  const label = `arm ${arm} run ${run}`;
  const extensions = ARMS[arm].map((dir) => join(root, dir));
  const home = mkdtempSync(join(tmpdir(), "psm-"));
  scratch.add(home);
  try {
    if (options.warmParseCache && extensions.length > 0) {
      await primeParseCache(options.omp, extensions, home, label);
    }
    progress(`${label}: measuring`);
    return accept(label, await launch(options.omp, extensions, home, false), true);
  } finally {
    rmSync(home, { recursive: true, force: true });
    scratch.delete(home);
  }
}

function median(values: number[]): number {
  const sorted = [...values].sort((a, b) => a - b);
  const middle = Math.floor(sorted.length / 2);
  return sorted.length % 2 === 1 ? sorted[middle] : (sorted[middle - 1] + sorted[middle]) / 2;
}

function row(cells: Array<string | number>): string {
  return cells
    .map((cell, i) => {
      const width = Math.max(COLUMNS[i].length, 6);
      return i === 0 ? String(cell).padEnd(width) : String(cell).padStart(width);
    })
    .join(" ");
}

/**
 * Packs both plugins from commit `sha` into scratch and returns the directory that holds them, or,
 * with `keep`, copies them into `keep` and returns that.
 */
async function stagePlugins(sha: string, keep: string | undefined): Promise<string> {
  const work = mkdtempSync(join(tmpdir(), "psm-build-"));
  scratch.add(work);
  const stage = join(work, "stage");
  mkdirSync(stage);
  await packPlugins(sha, work, stage);
  for (const plugin of PLUGINS) {
    const why = unloadable(join(stage, plugin.dir));
    if (why !== null) throw new RunFailure(`the plugins packed from ${sha}: ${why}`);
  }
  if (keep === undefined) return stage;
  mkdirSync(keep, { recursive: true });
  for (const plugin of PLUGINS) {
    cpSync(join(stage, plugin.dir), join(keep, plugin.dir), {
      recursive: true,
      preserveTimestamps: true,
      verbatimSymlinks: true,
    });
  }
  progress(`kept the packed plugins in ${keep}`);
  return keep;
}

async function main(argv: string[]): Promise<void> {
  const options = parseOptions(argv);
  const { source } = options;
  const commit = source.kind === "commit" ? source.sha : null;
  const ompSha256 = await sha256(options.omp);
  const root = source.kind === "commit" ? await stagePlugins(source.sha, source.keep) : source.dir;
  const plugins = Object.fromEntries(
    PLUGINS.map(({ dir }) => {
      const { name, version } = JSON.parse(readFileSync(join(root, dir, "package.json"), "utf8"));
      return [dir, { dir: join(root, dir), name: String(name), version: String(version) }];
    })
  );

  console.log(`omp: ${options.omp} sha256 ${ompSha256}`);
  console.log(`commit: ${commit ?? "none (--plugins)"}`);
  for (const { dir } of PLUGINS) {
    const plugin = plugins[dir];
    console.log(`${dir}: ${plugin.name}@${plugin.version} ${plugin.dir}`);
  }
  console.log(
    `arms: ${options.arms.join(",")}; runs per arm: ${options.runs}; parse cache: ${options.warmParseCache ? "warm" : "cold"}; reading at ${READING_AT_MS} ms after spawn`
  );
  console.log(row(COLUMNS));

  const measured: Measured[] = [];
  for (let run = 1; run <= options.runs; run++) {
    for (const arm of options.arms) {
      const reading = await measure(options, root, arm, run);
      measured.push({ arm, run, reading });
      console.log(
        row([
          arm,
          run,
          mib(reading.anonKiB),
          mib(reading.rssKiB),
          mib(reading.heapSize / 1024),
          mib(reading.heapCapacity / 1024),
          mib(reading.extraMemorySize / 1024),
          reading.functions,
          reading.msAfterSpawn,
        ])
      );
    }
  }

  const medians = Object.fromEntries(
    options.arms.map((arm) => {
      const anonKiB = median(measured.filter((m) => m.arm === arm).map((m) => m.reading.anonKiB));
      return [arm, { anonKiB, anonMiB: Number(mib(anonKiB)) }];
    })
  );
  for (const arm of options.arms)
    console.log(`median anonMiB ${arm}: ${mib(medians[arm].anonKiB)}`);
  let difference: { bothMinusNoneMiB: number; boundMiB: number; pass: boolean } | null = null;
  if (medians.none !== undefined && medians.both !== undefined) {
    const bothMinusNoneMiB = (medians.both.anonKiB - medians.none.anonKiB) / 1024;
    difference = { bothMinusNoneMiB, boundMiB: BOUND_MIB, pass: bothMinusNoneMiB <= BOUND_MIB };
    console.log(`difference (both - none medians): ${bothMinusNoneMiB.toFixed(1)} MiB`);
    console.log(`bound ${BOUND_MIB} MiB: ${difference.pass ? "pass" : "fail"}`);
  }

  if (options.json !== undefined) {
    const result = {
      conditions: {
        omp: options.omp,
        ompSha256,
        commit,
        plugins,
        arms: Object.fromEntries(options.arms.map((arm) => [arm, ARMS[arm]])),
        runs: options.runs,
        warmParseCache: options.warmParseCache,
        argv: [options.omp, ...OMP_FLAGS, "[-e <plugin dir>]...", "-e", PROBE],
        env: [
          "PATH",
          "HOME",
          "TMPDIR",
          "ANTHROPIC_API_KEY",
          "PLUGIN_START_MEMORY_SPAWNED_AT",
          "PLUGIN_START_MEMORY_OUT",
        ],
        readingAtMs: READING_AT_MS,
        lateMs: LATE_MS,
      },
      readings: measured,
      medians,
      difference,
    };
    writeFileSync(options.json, `${JSON.stringify(result, null, 2)}\n`);
    progress(`wrote ${options.json}`);
  }
}

function removeScratch(): void {
  for (const path of scratch) rmSync(path, { recursive: true, force: true });
  scratch.clear();
}

if (import.meta.main) {
  for (const [signal, code] of [
    ["SIGINT", 130],
    ["SIGTERM", 143],
  ] as const) {
    process.on(signal, () => {
      running?.kill("SIGKILL");
      removeScratch();
      process.exit(code);
    });
  }
  let code = 0;
  try {
    await main(Bun.argv.slice(2));
  } catch (error) {
    if (error instanceof UsageError) {
      console.error(
        `plugin-start-memory: ${error.message} (scripts/plugin-start-memory/README.md)`
      );
      code = 2;
    } else {
      console.error(error instanceof RunFailure ? `plugin-start-memory: ${error.message}` : error);
      code = 1;
    }
  } finally {
    removeScratch();
  }
  process.exit(code);
}
