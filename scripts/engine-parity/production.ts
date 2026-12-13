// production.ts - the counts-only production read, a bounded chunk at a time (README.md,
// "Production"). run.sh --production builds the dumps and calls it; each call is one invocation,
// bounded by --budget seconds, that resumes from the checkpoint in <scratch>/state and stops,
// resumable, once it can start no more chunk in time.
//
//   bun production.ts --scratch <dir> --stage 1|2 --root <head tree> --base-test <binary>
//       [--head-test <binary>] --browser-root <base worktree> [--engine auto|host|headless]
//       --cut-base-test <binary> --cut-head-test <binary>
//       --spec-base-test <binary> --spec-head-test <binary>
//       [--budget <seconds>] [--workers <n>]
//
// The first invocation reads the ten largest document versions' sizes, then the population: each
// class's keys, content revisions and Markdown bytes, no text (one statement per page). It prints
// the planned bytes per class and the chunk limits, refuses to go on where <scratch> lacks the
// measured space, and records the population in the checkpoint.
//
// Then one coordinator, this process, reads the chunks in population order through the run's one
// database connection: the texts of the next population entries of one class, in pages bounded by
// the encoded answer's bytes. Each text whose hash neither an earlier chunk nor a chunk still in
// flight computes is written to the chunk's input file, and the chunk is queued. A pipeline runs
// it: the Go dump at the base, the candidate (the Go dump at the head, or the engine dump at
// stage 1), the base engine's dump and the comparison, each a long-lived process started once for
// the pipeline and given one request a chunk (serve.ts). The pipeline then deletes the chunk's
// files, texts first. --workers pipelines run at once where the measured memory allows; queued
// and running chunks together are bounded by the measured memory and the temporary space.
//
// The coordinator alone keeps the hashes computed, the results and the counts, and commits a
// chunk only after every earlier chunk: it adds every occurrence's result to the occurrence
// counts and each class's first occurrence of a text to the distinct-text counts, and commits the
// results, the counts and the cursor in one rename. A chunk that finishes before an earlier one
// waits, so the cursor never passes an unfinished chunk, and a chunk read again after a stop is
// counted once. A text whose content revision changed since the plan, or that is gone, is counted
// and not read. The last chunk reconciles every class's processed texts and bytes with its
// population and prints the totals. Every line it prints is a count, a class of the closed list or
// a fixed phrase: no text, tree, hash, key, revision or checkpoint content.
//
// Exit status: 0 complete, 3 resumable (call it again), 5 incomplete (a text changed or went away
// since the plan), 2 a checkpoint this build cannot resume, 1 a failure.
import {
  closeSync,
  existsSync,
  fsyncSync,
  mkdirSync,
  openSync,
  readdirSync,
  readFileSync,
  renameSync,
  rmSync,
  statSync,
  truncateSync,
  writeFileSync,
  writeSync,
} from "node:fs";
import { totalmem } from "node:os";
import { join } from "node:path";
import { parseArgs } from "node:util";
import type { Subprocess } from "bun";
import { Counts, type RecordResult } from "./counts.ts";
import { gate, query, ReadFailed, StatementTimeout } from "./database.ts";
import { lines as fileLines } from "./jsonl.ts";
import { writeMixedInputs } from "./mixed-inputs.ts";
import { computationKey } from "./reuse.ts";
import { DONE, READY } from "./serve.ts";

const { values } = parseArgs({
  options: {
    scratch: { type: "string" },
    stage: { type: "string", default: "2" },
    root: { type: "string" },
    "base-test": { type: "string" },
    "head-test": { type: "string" },
    "cut-base-test": { type: "string" },
    "cut-head-test": { type: "string" },
    "spec-base-test": { type: "string" },
    "spec-head-test": { type: "string" },
    "docs-base-test": { type: "string" },
    "docs-head-test": { type: "string" },
    "browser-root": { type: "string" },
    engine: { type: "string", default: "auto" },
    budget: { type: "string", default: "170" },
    workers: { type: "string", default: "1" },
    "replacement-reference": { type: "string" },
    "replacement-candidate": { type: "string" },
  },
});
const controlledEnabled = Boolean(process.env.ENGINE_PARITY_CALLER_DATABASE_URL);
const stage = values.stage === "1" ? 1 : 2;
const WORKERS = Number(values.workers);
if (
  !values.scratch ||
  !values.root ||
  !values["base-test"] ||
  !values["browser-root"] ||
  (stage === 2 && !values["head-test"]) ||
  !values["cut-base-test"] ||
  !values["cut-head-test"] ||
  !values["spec-base-test"] ||
  !values["spec-head-test"] ||
  (controlledEnabled && (!values["docs-base-test"] || !values["docs-head-test"])) ||
  !Number.isInteger(WORKERS) ||
  WORKERS < 1
) {
  console.error(
    "usage: bun production.ts --scratch <dir> --stage 1|2 --root <tree> --base-test <binary> " +
      "[--head-test <binary>] --browser-root <tree> [--engine auto|host|headless] [--budget <s>] " +
      "[--workers <n>] --cut-base-test <binary> --cut-head-test <binary> " +
      "--spec-base-test <binary> --spec-head-test <binary>"
  );
  process.exit(2);
}
const started = performance.now();
const cpuAtStart = process.cpuUsage();
const budget = Number(values.budget) * 1000;
const scratch = values.scratch;
const stateDir = join(scratch, "state");
const work = join(scratch, "work");
const tool = import.meta.dir;
if (controlledEnabled) {
  const guard = Bun.spawnSync(["python3", join(tool, "caller-database.py")], { stdout: "ignore", stderr: "inherit" });
  if (guard.exitCode !== 0) process.exit(2);
}
const env = (name: string, fallback: number) => Number(process.env[name] ?? fallback);

// The limits. The chunk limit and the measured ratios are stated in README.md, "Production", with
// the scratch-database measurement they come from.
const CHUNK_BYTES = env("ENGINE_PARITY_CHUNK_BYTES", 8_000_000);
const PAGE_BYTES = env("ENGINE_PARITY_PAGE_BYTES", 20_000_000);
const TEXT_ROWS = env("ENGINE_PARITY_TEXT_ROWS", 5_000);
const POPULATION_ROWS = env("ENGINE_PARITY_POPULATION_ROWS", 20_000);
/** Peak bytes of a chunk's temporary files per byte of its Markdown: the scratch database's
 *  largest measured ratio was 75 (a chunk of priority descriptions; documents 55, comments 66),
 *  and the bound takes 1.6 times that. */
const PEAK_RATIO = env("ENGINE_PARITY_PEAK_RATIO", 120);
/** The memory the run may hold: ENGINE_PARITY_MEMORY_BYTES, else the container's limit. */
const MEMORY_BYTES = env("ENGINE_PARITY_MEMORY_BYTES", memoryLimit());
/** A pipeline's memory before one is measured, from the scratch database's measurement. */
const PIPELINE_BYTES = env("ENGINE_PARITY_PIPELINE_BYTES", 1_500_000_000);
/** The read policies of the base engine's dump: the ones compare.ts reads its trees from. */
const BROWSER_READS = process.env.ENGINE_PARITY_BROWSER_READS ?? "parse,display_latest";
/** Seconds the commit and the cleanup of a chunk are allowed within the budget. */
const MARGIN = 15_000;

/** The source classes, in the order they are read. */
const CLASSES = [
  "document-latest",
  "document-approved",
  "comment",
  "reply",
  "message",
  "ask",
  "priority-description",
] as const;
type ClassName = (typeof CLASSES)[number];

/** A pipeline's steps, in the order each chunk runs them. */
const STEPS = [
  "base",
  "candidate",
  "mixed",
  "browser",
  "cutBase",
  "cutHead",
  "specBase",
  "specOutline",
  "specHead",
  ...(controlledEnabled ? ["docsBase", "docsHead"] as const : []),
  "compare",
] as const;
type Step = (typeof STEPS)[number];

const UUID_FIRST = "00000000-0000-0000-0000-000000000000";
const DOCUMENT_KEY = "pg_catalog.lpad(v.number::text, 10, '0')";

/** Each class's population statement (pagination key, entry key, revision, bytes; no text) and
 *  its lookup of one wanted entry's text and revision. */
const SOURCES: Record<ClassName, { first: string; population: string; lookup: string }> = {
  "document-latest": {
    first: UUID_FIRST,
    population: `SELECT a.id::text, a.id::text || '@' || ${DOCUMENT_KEY}, '',
        pg_catalog.octet_length(v.markdown)
      FROM public.artifacts a
      CROSS JOIN LATERAL (SELECT number, markdown FROM public.artifact_versions
        WHERE artifact_id = a.id ORDER BY number DESC LIMIT 1) v
      WHERE a.kind = 'doc' AND v.markdown IS NOT NULL AND a.id > :'last'::uuid
      ORDER BY a.id LIMIT :rows;`,
    lookup: documentLookup(),
  },
  "document-approved": {
    first: "",
    population: `SELECT r.key, r.key, '', pg_catalog.octet_length(v.markdown)
      FROM (SELECT DISTINCT artifact_id::text || '@' || pg_catalog.lpad(version::text, 10, '0') AS key,
          artifact_id, version
        FROM public.artifact_reviews WHERE state = 'approved') r
      JOIN public.artifact_versions v ON v.artifact_id = r.artifact_id AND v.number = r.version
      WHERE v.markdown IS NOT NULL AND r.key > :'last'
      ORDER BY r.key LIMIT :rows;`,
    lookup: documentLookup(),
  },
  comment: rowSource(
    "public.comments",
    "body",
    "c.reply_to IS NULL AND c.ask_id IS NULL AND c.answers IS NULL"
  ),
  reply: rowSource(
    "public.comments",
    "body",
    "(c.reply_to IS NOT NULL OR c.ask_id IS NOT NULL OR c.answers IS NOT NULL)"
  ),
  message: rowSource("public.messages", "body", "true"),
  ask: rowSource("public.asks", "question", "true"),
  "priority-description": {
    first: "",
    population: `SELECT pg_catalog.md5(n.id), pg_catalog.md5(n.id),
        pg_catalog.md5(n.attributes->>'description'),
        pg_catalog.octet_length(n.attributes->>'description')
      FROM public.priority_nodes n
      WHERE n.kind = 'priority' AND COALESCE(n.attributes->>'description', '') <> ''
        AND pg_catalog.md5(n.id) > :'last'
      ORDER BY 1 LIMIT :rows;`,
    lookup: `SELECT n.attributes->>'description' AS md,
        pg_catalog.md5(n.attributes->>'description') AS rev
      FROM public.priority_nodes n
      WHERE n.kind = 'priority' AND pg_catalog.md5(n.id) = w.k`,
  },
};

/** A document version is immutable: its key names the artifact and the version number. */
function documentLookup(): string {
  return `SELECT v.markdown AS md, '' AS rev FROM public.artifact_versions v
      WHERE v.artifact_id = pg_catalog.split_part(w.k, '@', 1)::uuid
        AND v.number = pg_catalog.split_part(w.k, '@', 2)::int`;
}

/** A row that can be edited: its revision is the md5 of its text, read at the plan and again when
 *  the text is read. */
function rowSource(table: string, column: string, where: string) {
  return {
    first: UUID_FIRST,
    population: `SELECT c.id::text, c.id::text, pg_catalog.md5(c.${column}),
        pg_catalog.octet_length(c.${column})
      FROM ${table} c
      WHERE ${where} AND c.${column} IS NOT NULL AND c.id > :'last'::uuid
      ORDER BY c.id LIMIT :rows;`,
    lookup: `SELECT c.${column} AS md, pg_catalog.md5(c.${column}) AS rev FROM ${table} c
      WHERE c.id = w.k::uuid`,
  };
}

/** The container's memory limit (cgroup v2, then v1), else the machine's memory. */
function memoryLimit(): number {
  for (const path of ["/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"]) {
    try {
      const limit = Number(readFileSync(path, "utf8").trim());
      if (Number.isFinite(limit) && limit > 0) return Math.min(limit, totalmem());
    } catch {}
  }
  return totalmem();
}

// ---------------------------------------------------------------------------------------------
// Output, files and the processes.

function say(line: string) {
  console.error(`production: ${line}`);
}

function sha256(data: string | Uint8Array): string {
  return new Bun.CryptoHasher("sha256").update(data).digest("hex");
}

/** The files that hold texts or trees: each chunk's input file first, then the rest of the work. */
function removeWork() {
  if (!existsSync(work)) return;
  rmSync(join(work, "page.tsv"), { force: true });
  for (const name of readdirSync(work)) {
    rmSync(join(work, name, "dump-inputs.jsonl"), { force: true });
  }
  rmSync(work, { recursive: true, force: true });
}

/** Every process this one started that may still run: the database read and the pipelines'
 *  steps. */
const children = new Set<Subprocess>();
function killChildren() {
  for (const child of children) child.kill("SIGKILL");
  children.clear();
}
/** A failure prints its error's name alone, since a message can quote a text. */
function failed(error: unknown): never {
  killChildren();
  removeWork();
  say(`failed: ${error instanceof Error ? error.name : "error"}`);
  process.exit(1);
}
for (const event of ["uncaughtException", "unhandledRejection"] as const) {
  process.on(event, failed);
}
for (const signal of ["SIGTERM", "SIGINT", "SIGHUP"] as const) {
  process.on(signal, () => {
    killChildren();
    removeWork();
    process.exit(143);
  });
}

/** Writes `text` to `path` through a file beside it, synced, then renamed over it. */
function writeAtomic(path: string, text: string) {
  const part = `${path}.part`;
  const handle = openSync(part, "w");
  writeSync(handle, text);
  fsyncSync(handle);
  closeSync(handle);
  renameSync(part, path);
}

/** Appends `text` to `path`, synced. */
function appendSynced(path: string, text: string) {
  if (text === "") return;
  const handle = openSync(path, "a");
  writeSync(handle, text);
  fsyncSync(handle);
  closeSync(handle);
}

let reading: Subprocess | undefined;
/** One read-only statement (database.ts); a failure ends the invocation. */
async function read(statement: string, variables: Record<string, string>): Promise<string[]> {
  mkdirSync(work, { recursive: true });
  try {
    return await query(join(work, "page.tsv"), statement, variables, (proc) => {
      if (reading) children.delete(reading);
      reading = proc;
      if (proc) children.add(proc);
    });
  } catch (error) {
    if (error instanceof ReadFailed) {
      killChildren();
      removeWork();
      process.exit(1);
    }
    throw error;
  }
}

function stop(): never {
  killChildren();
  removeWork();
  say("resumable: run the same command again");
  process.exit(3);
}

const left = () => budget - (performance.now() - started) - MARGIN;
const canWait = (milliseconds: number) => left() > milliseconds;

// ---------------------------------------------------------------------------------------------
// The checkpoint.

interface ClassProgress {
  texts: number;
  bytes: number;
  changed: number;
  changedBytes: number;
  missing: number;
  missingBytes: number;
}
const noProgress = (): ClassProgress => ({
  texts: 0,
  bytes: 0,
  changed: 0,
  changedBytes: 0,
  missing: 0,
  missingBytes: 0,
});
interface Measured {
  seconds: number;
  cpuSeconds: number;
  bytes: number;
  computedBytes: number;
  computedTexts: number;
  chunks: number;
}
interface Checkpoint {
  format: 2;
  identity: Record<string, string>;
  population: {
    fingerprint: string;
    classes: Record<string, { texts: number; bytes: number }>;
    entries: number;
  };
  cursor: number;
  chunk: number;
  logs: { hashes: number; results: number };
  counts: unknown;
  distinct: unknown;
  processed: Record<string, ClassProgress>;
  measured: Record<string, Measured>;
  /** Each step's CPU seconds over every chunk, and its processes' start-up CPU seconds. */
  steps: Record<Step, { cpuSeconds: number; startupSeconds: number; starts: number }>;
  /** This process's CPU seconds over every invocation, the database reads' seconds and bytes. */
  coordinator: { cpuSeconds: number; readSeconds: number; readBytes: number };
  /** Each computed chunk's [texts computed, bytes computed, CPU seconds of its steps]. */
  samples: [number, number, number][];
  peak: {
    rss: number;
    workBytes: number;
    ratio: number;
    pipelineRss: number;
    pipelines: number;
    inFlight: number;
  };
}

/** What the run is: a resume refuses a checkpoint whose identity differs in any part. The worker
 *  count is no part of it: the counts are the same at every count. */
function identity(): Record<string, string> {
  // Each file is named by its place in the tool or by its option, never by its absolute path: the
  // replacement answers live in the scratch directory, and a checkpoint copied to another one is
  // the same run.
  const hashFiles = (files: [string, string][]) =>
    sha256(files.map(([name, path]) => `${name}\0${readFileSync(path, "utf8")}`).join("\0"));
  const tooled = (names: string[]) =>
    names.map((name): [string, string] => [name, join(tool, name)]);
  const builds = [
    values["base-test"],
    values["head-test"],
    values["cut-base-test"],
    values["cut-head-test"],
    values["spec-base-test"],
    values["spec-head-test"],
    ...(controlledEnabled ? [values["docs-base-test"], values["docs-head-test"]] : []),
  ]
    .filter((path): path is string => path !== undefined)
    .map((path) => sha256(readFileSync(path)));
  const browserRevision = Bun.spawnSync(
    ["git", "-C", values["browser-root"] as string, "rev-parse", "HEAD"],
    { stdout: "pipe" }
  )
    .stdout.toString()
    .trim();
  const api = readdirSync(join(tool, "api")).map((name) => join("api", name));
  return {
    stage: String(stage),
    controlled: controlledEnabled ? "legacy-rebuild-and-approved-upload" : "not run",
    build: sha256([...builds, browserRevision, values.engine].join("\0")),
    policy: hashFiles([
      ...tooled([
        "engine-dump.ts",
        "engine.ts",
        "dump_test.go",
        "ops/docs_dump_test.go",
        "ops/controlled_docs_test.go",
        "caller-database.py",
        "fixtures/html-replacement.jsonl",
        "mixed-inputs.ts",
      ]),
      ...(["replacement-reference", "replacement-candidate"] as const).flatMap(
        (option): [string, string][] => {
          const path = values[option];
          return path === undefined ? [] : [[option, path]];
        }
      ),
      ...tooled(api.sort()),
    ]),
    callerContext: hashFiles(tooled(["reuse.ts", "block-cuts.ts"])),
    classifier: hashFiles(
      tooled([
        "compare.ts",
        "counts.ts",
        "closed.ts",
        "canonical.ts",
        "nel-boundary.ts",
        "html-after-break.ts",
        "html-paragraph.ts",
        "table-row-line.ts",
        "autolink-ends.ts",
        "block-cuts.ts",
        "main-refusals.ts",
        "data-proof.ts",
        "feff-underscore.ts",
        "closing-tag-item.ts",
        "html-slash.ts",
        "snippet-fence.ts",
        "rendering-limit.ts",
      ])
    ),
    limits: `${CHUNK_BYTES}/${PAGE_BYTES}/${TEXT_ROWS}`,
  };
}

const checkpointPath = join(stateDir, "checkpoint.json");
const populationPath = join(stateDir, "population.tsv");
const hashLogPath = join(stateDir, "hashes.log");
const resultLogPath = join(stateDir, "results.log");

interface Entry {
  cls: number;
  key: string;
  rev: string;
  bytes: number;
}

function readPopulation(): Entry[] {
  const entries: Entry[] = [];
  for (const line of fileLines(populationPath)) {
    const [cls, key, rev, bytes] = line.split("\t");
    entries.push({ cls: Number(cls), key: key ?? "", rev: rev ?? "", bytes: Number(bytes) });
  }
  return entries;
}

/** The free bytes of the scratch directory's file system, or ENGINE_PARITY_SPACE_BYTES where that
 *  is less (a test's way to give the run less space than the volume has). */
function freeBytes(): number {
  const df = Bun.spawnSync(["df", "-P", "-B1", scratch], { stdout: "pipe" }).stdout.toString();
  const free = Number(df.trim().split("\n").at(-1)?.split(/\s+/)[3]);
  return Math.min(free, env("ENGINE_PARITY_SPACE_BYTES", Number.POSITIVE_INFINITY));
}

// ---------------------------------------------------------------------------------------------
// The plan: the ten sizes, the population, the planned bytes and the space check. It too stops
// resumable between two pages where the budget ends; its progress (the class and the last key
// read, and the population file's committed length) is state/plan.json.

interface PlanProgress {
  identity: Record<string, string>;
  cls: number;
  last: string;
  length: number;
  classes: Record<string, { texts: number; bytes: number }>;
  largest: number;
}
const planPath = join(stateDir, "plan.json");

async function plan(id: Record<string, string>): Promise<Checkpoint> {
  await gate(say, stop, canWait);
  const part = `${populationPath}.part`;
  let progress: PlanProgress;
  if (existsSync(planPath)) {
    progress = JSON.parse(readFileSync(planPath, "utf8")) as PlanProgress;
    for (const key of Object.keys(id)) {
      if (progress.identity[key] !== id[key]) {
        say(`refuses to resume: the ${key} differs from the plan's`);
        process.exit(2);
      }
    }
    truncateSync(part, progress.length);
    say("resumes the plan");
  } else {
    rmSync(stateDir, { recursive: true, force: true });
    mkdirSync(stateDir, { recursive: true });
    // The ten sizes first, so a statement timeout here costs no other read.
    const sizes = await read(
      `SELECT pg_catalog.octet_length(v.markdown)
        FROM public.artifact_versions v JOIN public.artifacts a ON a.id = v.artifact_id
        WHERE a.kind = 'doc' AND v.markdown IS NOT NULL
        ORDER BY 1 DESC LIMIT 10;`,
      {}
    );
    if (sizes.some((size) => !/^\d+$/.test(size))) {
      say("the size read gave a row that is not a number");
      process.exit(1);
    }
    say("the ten largest stored document versions, bytes of Markdown, largest first:");
    for (const size of sizes) console.error(size);
    writeFileSync(part, "");
    const first = SOURCES[CLASSES[0]].first;
    progress = { identity: id, cls: 0, last: first, length: 0, classes: {}, largest: 0 };
    writeAtomic(planPath, JSON.stringify(progress));
  }
  while (progress.cls < CLASSES.length) {
    const name = CLASSES[progress.cls] as ClassName;
    const source = SOURCES[name];
    if (left() < 0) stop();
    const rows = await read(source.population, {
      last: progress.last,
      rows: String(POPULATION_ROWS),
    });
    let lines = "";
    const total = progress.classes[name] ?? { texts: 0, bytes: 0 };
    for (const row of rows) {
      const [page, key, rev, bytes] = row.split("\t");
      if (!page || !key || !/^[0-9a-f@-]+$/.test(key) || !/^\d+$/.test(bytes ?? "")) {
        say("the population read gave a row of another shape");
        process.exit(1);
      }
      lines += `${progress.cls}\t${key}\t${rev}\t${bytes}\n`;
      total.texts++;
      total.bytes += Number(bytes);
      progress.largest = Math.max(progress.largest, Number(bytes));
      progress.last = page;
    }
    appendSynced(part, lines);
    progress.length = statSync(part).size;
    progress.classes[name] = total;
    if (rows.length < POPULATION_ROWS) {
      say(`${name}: ${total.texts} texts, ${total.bytes} bytes of Markdown planned`);
      progress.cls++;
      const next = CLASSES[progress.cls];
      if (next) progress.last = SOURCES[next].first;
    }
    writeAtomic(planPath, JSON.stringify(progress));
  }
  renameSync(part, populationPath);
  const { classes, largest } = progress;
  const entries = Object.values(classes).reduce((sum, { texts }) => sum + texts, 0);
  const planned = Object.values(classes).reduce((sum, { bytes }) => sum + bytes, 0);
  say(`all classes: ${entries} texts, ${planned} bytes of Markdown planned`);
  say(
    `chunk limits: ${CHUNK_BYTES} bytes of Markdown a chunk, ${PAGE_BYTES} bytes an answer, ` +
      `${TEXT_ROWS} texts a page, ${WORKERS} workers, ${values.budget} s an invocation`
  );

  // The space a chunk needs: the measured peak of its temporary files per byte of Markdown, for
  // the largest chunk (its limit and one more text), and the checkpoint state at its largest.
  const chunkNeed = PEAK_RATIO * (CHUNK_BYTES + largest);
  const stateNeed = statSync(populationPath).size + entries * 128 + 50_000_000;
  const free = freeBytes();
  say(
    `space: ${free} bytes free, ${chunkNeed + stateNeed} needed ` +
      `(${PEAK_RATIO} x ${CHUNK_BYTES + largest} for a chunk, ${stateNeed} for the checkpoint)`
  );
  if (free < chunkNeed + stateNeed) {
    say("refuses to start: the scratch directory has less free space than the run needs");
    rmSync(stateDir, { recursive: true, force: true });
    process.exit(1);
  }
  const processed: Record<string, ClassProgress> = {};
  for (const name of CLASSES) processed[name] = noProgress();
  const checkpoint: Checkpoint = {
    format: 2,
    identity: id,
    population: { fingerprint: sha256(readFileSync(populationPath)), classes, entries },
    cursor: 0,
    chunk: 0,
    logs: { hashes: 0, results: 0 },
    counts: new Counts(),
    distinct: new Counts(),
    processed,
    measured: {},
    steps: {
      base: { cpuSeconds: 0, startupSeconds: 0, starts: 0 },
      candidate: { cpuSeconds: 0, startupSeconds: 0, starts: 0 },
      mixed: { cpuSeconds: 0, startupSeconds: 0, starts: 0 },
      browser: { cpuSeconds: 0, startupSeconds: 0, starts: 0 },
      cutBase: { cpuSeconds: 0, startupSeconds: 0, starts: 0 },
      cutHead: { cpuSeconds: 0, startupSeconds: 0, starts: 0 },
      specBase: { cpuSeconds: 0, startupSeconds: 0, starts: 0 },
      specOutline: { cpuSeconds: 0, startupSeconds: 0, starts: 0 },
      specHead: { cpuSeconds: 0, startupSeconds: 0, starts: 0 },
      compare: { cpuSeconds: 0, startupSeconds: 0, starts: 0 },
    },
    coordinator: { cpuSeconds: 0, readSeconds: 0, readBytes: 0 },
    samples: [],
    peak: { rss: 0, workBytes: 0, ratio: 0, pipelineRss: 0, pipelines: 0, inFlight: 0 },
  };
  writeAtomic(checkpointPath, JSON.stringify(checkpoint));
  rmSync(planPath, { force: true });
  return checkpoint;
}

// ---------------------------------------------------------------------------------------------
// The long-lived steps (serve.ts).

interface Usage {
  cpu: number;
  rss: number;
  held?: number;
}

/** The lines of a process's output, as they come. */
async function* linesOf(stream: ReadableStream<Uint8Array>): AsyncGenerator<string> {
  const decoder = new TextDecoder();
  let buffered = "";
  for await (const chunk of stream) {
    buffered += decoder.decode(chunk, { stream: true });
    for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
      yield buffered.slice(0, end);
      buffered = buffered.slice(end + 1);
    }
  }
}

/** One step's process: started once, given one request a chunk. Its output can quote a text, so
 *  only the protocol's lines are read and none is printed; its error output goes nowhere but
 *  ENGINE_PARITY_STEP_LOGS, which only a test against a scratch database sets. */
class Server {
  private readonly proc: Subprocess<"pipe", "pipe">;
  private readonly lines: AsyncGenerator<string>;
  private cpu = 0;
  rss = 0;
  held = 0;

  constructor(
    readonly step: Step,
    command: string[],
    extraEnv: Record<string, string>,
    log: string
  ) {
    const logs = process.env.ENGINE_PARITY_STEP_LOGS;
    this.proc = Bun.spawn(command, {
      env: {
        ...process.env,
        ...extraEnv,
        DISPATCH_TEST_DATABASE_URL:
          step === "docsBase" || step === "docsHead"
            ? process.env.ENGINE_PARITY_CALLER_DATABASE_URL
            : undefined,
        DISPATCH_TEST_DATABASE_URL_FROM: undefined,
        PGHOSTADDR: undefined,
        PGSERVICE: undefined,
        PGSERVICEFILE: undefined,
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: logs ? Bun.file(join(logs, `${log}.err`)) : "ignore",
    }) as Subprocess<"pipe", "pipe">;
    children.add(this.proc);
    this.lines = linesOf(this.proc.stdout);
  }

  /** The next answer of the given kind, as the CPU seconds since the last one. */
  private async next(prefix: string): Promise<number> {
    for (;;) {
      const line = await this.lines.next();
      if (line.done) {
        const code = await this.proc.exited;
        say(`the ${this.step} step failed (exit ${code})`);
        killChildren();
        removeWork();
        process.exit(1);
      }
      if (!line.value.startsWith(prefix)) continue;
      const usage = JSON.parse(line.value.slice(prefix.length)) as Usage;
      const seconds = (usage.cpu - this.cpu) / 1e6;
      this.cpu = usage.cpu;
      this.rss = usage.rss;
      this.held = Math.max(this.held, usage.held ?? 0);
      return seconds;
    }
  }

  /** The CPU seconds of the process's start: building its engine. */
  ready(): Promise<number> {
    return this.next(READY);
  }

  /** Answers one request; returns its CPU seconds. */
  async call(request: Record<string, string>): Promise<number> {
    this.proc.stdin.write(`${JSON.stringify(request)}\n`);
    this.proc.stdin.flush();
    return this.next(DONE);
  }
}

/** A pipeline: one process of each step, kept across chunks. */
class Pipeline {
  readonly servers: Record<Exclude<Step, "docsBase" | "docsHead">, Server> &
    Partial<Record<"docsBase" | "docsHead", Server>>;
  readonly ready: Promise<void>;

  constructor(readonly index: number) {
    const goDump = (step: Step, binary: string, test = "TestEngineParityDump") =>
      new Server(
        step,
        [binary, "-test.run", `^${test}$`, "-test.count=1", "-test.timeout=0"],
        { ENGINE_PARITY_SERVE: "1" },
        `${step}-${index}`
      );
    const engineDump = (step: Step, root: string, reads: string[] = []) =>
      new Server(
        step,
        [
          "bun",
          join(tool, "engine-dump.ts"),
          "--root",
          root,
          "--engine",
          values.engine as string,
          "--serve",
          ...reads,
        ],
        {},
        `${step}-${index}`
      );
    this.servers = {
      base: goDump("base", values["base-test"] as string),
      candidate:
        stage === 2
          ? goDump("candidate", values["head-test"] as string)
          : engineDump("candidate", values.root as string),
      // Main's dump of the bytes the head stores each text as (mixed-inputs.ts).
      mixed: goDump("mixed", values["base-test"] as string),
      // The base engine's dump answers only the trees the comparison takes from it (compare.ts,
      // readTree): its strict and display reads. ENGINE_PARITY_BROWSER_READS=all dumps it whole.
      browser: engineDump(
        "browser",
        values["browser-root"] as string,
        BROWSER_READS === "all" ? [] : ["--reads", BROWSER_READS]
      ),
      cutBase: goDump("cutBase", values["cut-base-test"] as string, "TestEngineParityBlockCuts"),
      cutHead: goDump("cutHead", values["cut-head-test"] as string, "TestEngineParityBlockCuts"),
      specBase: goDump(
        "specBase",
        values["spec-base-test"] as string,
        "TestEngineParitySpecExtract"
      ),
      specOutline: goDump(
        "specOutline",
        values["cut-head-test"] as string,
        "TestEngineParitySpecOutlines"
      ),
      specHead: goDump(
        "specHead",
        values["spec-head-test"] as string,
        "TestEngineParitySpecExtract"
      ),
      ...(controlledEnabled ? {
        docsBase: goDump("docsBase", values["docs-base-test"] as string, "TestEngineParityControlledDocs"),
        docsHead: goDump("docsHead", values["docs-head-test"] as string, "TestEngineParityControlledDocs"),
      } : {}),
      compare: new Server(
        "compare",
        [
          "bun",
          join(tool, "compare.ts"),
          "--stage",
          String(stage),
          "--root",
          values.root as string,
          "--counts-only",
          "--serve",
          ...(values["replacement-reference"]
            ? ["--replacement-reference", values["replacement-reference"]]
            : []),
          ...(values["replacement-candidate"]
            ? ["--replacement-candidate", values["replacement-candidate"]]
            : []),
        ],
        {},
        `compare-${index}`
      ),
    };
    this.ready = (async () => {
      for (const step of STEPS) {
        const server = this.servers[step];
        if (!server) continue;
        const seconds = await server.ready();
        checkpoint.steps[step].startupSeconds += seconds;
        checkpoint.steps[step].starts++;
      }
    })();
  }

  /** The sum of its processes' peak memory. */
  rss(): number {
    return STEPS.reduce((sum, step) => sum + (this.servers[step]?.rss ?? 0), 0);
  }
}

// ---------------------------------------------------------------------------------------------
// A chunk.

interface Occurrence {
  cls: number;
  hash: string;
  bytes: number;
}

interface Chunk {
  number: number;
  name: ClassName;
  /** The population index after its last entry. */
  end: number;
  /** The planned bytes of its entries. */
  bytes: number;
  /** Its texts read, in population order, without their text. */
  occurrences: Occurrence[];
  /** The changed and gone texts its read found. */
  found: ClassProgress;
  /** The hashes it computes, in its input file's order, and their bytes. */
  fresh: string[];
  freshBytes: number;
  dir: string;
  results: string[];
  cpu: number;
  seconds: number;
  rss: number;
  workBytes: number;
  done: boolean;
}

/** The texts of `entries` (one class), read in pages whose encoded answer stays under
 *  PAGE_BYTES; a changed or missing text is counted in `found` and left out. */
async function readTexts(
  entries: Entry[],
  found: ClassProgress
): Promise<{ cls: number; md: string; hash: string }[]> {
  const name = CLASSES[entries[0]?.cls ?? 0] as ClassName;
  const texts: { cls: number; md: string; hash: string }[] = [];
  let next = 0;
  while (next < entries.length) {
    let bytes = 0;
    let end = next;
    while (
      end < entries.length &&
      end - next < TEXT_ROWS &&
      (end === next || bytes + (entries[end]?.bytes ?? 0) <= PAGE_BYTES)
    ) {
      bytes += entries[end]?.bytes ?? 0;
      end++;
    }
    const wanted = entries.slice(next, end);
    const array = (items: string[]) =>
      `ARRAY[${items.map((item) => `'${item}'`).join(",")}]::text[]`;
    const rows = await read(
      `WITH w AS (
        SELECT w.k, w.rev, w.ord
          FROM ROWS FROM (pg_catalog.unnest(${array(wanted.map((entry) => entry.key))}),
            pg_catalog.unnest(${array(wanted.map((entry) => entry.rev))}))
            WITH ORDINALITY AS w(k, rev, ord)
      ), f AS (
        SELECT w.ord, t.md IS NOT NULL AS present, t.md IS NOT NULL AND t.rev = w.rev AS same, t.md
          FROM w LEFT JOIN LATERAL (${SOURCES[name].lookup}) t ON true
      ), e AS (
        SELECT f.ord, f.present, f.same,
            CASE WHEN f.same THEN pg_catalog.json_build_object('md', f.md)::text END AS json
          FROM f
      )
      SELECT e.ord, e.present, e.same, e.json
        FROM (SELECT e.*, pg_catalog.sum(COALESCE(pg_catalog.octet_length(e.json), 0) + 16)
            OVER (ORDER BY e.ord ROWS UNBOUNDED PRECEDING) AS running FROM e) e
        WHERE e.running - (COALESCE(pg_catalog.octet_length(e.json), 0) + 16) < :cap
        ORDER BY e.ord;`,
      { cap: String(PAGE_BYTES) }
    );
    let answerBytes = 0;
    let largest = 0;
    for (const row of rows) {
      const [ord, present, same, json] = row.split("\t");
      const entry = wanted[Number(ord) - 1] as Entry;
      answerBytes += row.length + 1;
      if (present !== "t") {
        found.missing++;
        found.missingBytes += entry.bytes;
      } else if (same !== "t") {
        found.changed++;
        found.changedBytes += entry.bytes;
      } else {
        largest = Math.max(largest, row.length + 1);
        const { md } = JSON.parse(json ?? "") as { md: string };
        texts.push({ cls: entry.cls, md, hash: computationKey(`production:${name}`, md) });
      }
    }
    if (process.env.ENGINE_PARITY_PAGE_LOG) {
      appendSynced(
        process.env.ENGINE_PARITY_PAGE_LOG,
        `${name}\t${rows.length}\t${answerBytes}\t${largest}\n`
      );
    }
    next += rows.length;
  }
  return texts;
}

function directoryBytes(directory: string): number {
  return readdirSync(directory).reduce(
    (sum, name) => sum + statSync(join(directory, name)).size,
    0
  );
}

// ---------------------------------------------------------------------------------------------
// The invocation: the checkpoint or the plan.

removeWork();
const id = identity();
let checkpoint: Checkpoint;
if (existsSync(checkpointPath)) {
  checkpoint = JSON.parse(readFileSync(checkpointPath, "utf8")) as Checkpoint;
  const refuse = (part: string) => {
    say(`refuses to resume: the ${part} differs from the checkpoint's`);
    process.exit(2);
  };
  if (checkpoint.format !== 2) refuse("checkpoint");
  for (const part of Object.keys(id)) {
    if (checkpoint.identity[part] !== id[part]) refuse(part);
  }
  if (
    !existsSync(populationPath) ||
    sha256(readFileSync(populationPath)) !== checkpoint.population.fingerprint
  ) {
    refuse("population");
  }
  // Appends past the last commit belong to a chunk that did not commit.
  for (const [path, length] of [
    [hashLogPath, checkpoint.logs.hashes],
    [resultLogPath, checkpoint.logs.results],
  ] as const) {
    if (!existsSync(path) || statSync(path).size < length) refuse("checkpoint");
    truncateSync(path, length);
  }
  say(`resumes after chunk ${checkpoint.chunk}`);
} else {
  try {
    checkpoint = await plan(id);
  } catch (error) {
    if (error instanceof StatementTimeout) {
      say("stopped: a statement of the plan timed out");
      stop();
    }
    throw error;
  }
  writeFileSync(hashLogPath, "");
  writeFileSync(resultLogPath, "");
}

const population = readPopulation();
const counts = Counts.fromJSON(checkpoint.counts);
const distinct = Counts.fromJSON(checkpoint.distinct);
// Each committed text's hash, the class mask it occurred in and its result's number.
const known = new Map<string, { result: number; mask: number }>();
for (const line of fileLines(hashLogPath)) {
  const [hash, result, mask] = line.split("\t");
  known.set(hash as string, { result: Number(result), mask: Number(mask) });
}
const resultTexts: string[] = [];
for (const line of fileLines(resultLogPath)) resultTexts.push(line);
const resultNumbers = new Map(resultTexts.map((text, index) => [text, index]));
const parsedResults = new Map<number, RecordResult>();
const resultOf = (number: number) => {
  let result = parsedResults.get(number);
  if (!result) {
    result = JSON.parse(resultTexts[number] as string) as RecordResult;
    parsedResults.set(number, result);
  }
  return result;
};
const coordinatorBefore = checkpoint.coordinator.cpuSeconds;
const coordinatorSeconds = () => {
  const used = process.cpuUsage(cpuAtStart);
  return coordinatorBefore + (used.user + used.system) / 1e6;
};

// ---------------------------------------------------------------------------------------------
// The commit: in chunk order alone.

/** The chunks read and not yet committed, by number; the hashes they compute. */
const inFlight = new Map<number, Chunk>();
const computing = new Set<string>();

function commit(chunk: Chunk) {
  const source = `production:${chunk.name}`;
  let hashLines = "";
  let resultLines = "";
  for (const [index, hash] of chunk.fresh.entries()) {
    const resultText = chunk.results[index] as string;
    let number = resultNumbers.get(resultText);
    if (number === undefined) {
      number = resultTexts.length;
      resultTexts.push(resultText);
      resultNumbers.set(resultText, number);
      resultLines += `${resultText}\n`;
    }
    known.set(hash, { result: number, mask: 0 });
    computing.delete(hash);
  }
  const progress = { ...(checkpoint.processed[chunk.name] as ClassProgress) };
  progress.changed += chunk.found.changed;
  progress.changedBytes += chunk.found.changedBytes;
  progress.missing += chunk.found.missing;
  progress.missingBytes += chunk.found.missingBytes;
  let distinctTexts = 0;
  for (const occurrence of chunk.occurrences) {
    const entry = known.get(occurrence.hash) as { result: number; mask: number };
    const result = resultOf(entry.result);
    counts.add(source, result);
    progress.texts++;
    progress.bytes += occurrence.bytes;
    const bit = 1 << occurrence.cls;
    if ((entry.mask & bit) === 0) {
      entry.mask |= bit;
      distinct.add(source, result);
      distinctTexts++;
      hashLines += `${occurrence.hash}\t${entry.result}\t${entry.mask}\n`;
    }
  }
  if (process.env.ENGINE_PARITY_KILL_BEFORE_COMMIT === String(chunk.number)) {
    process.kill(process.pid, "SIGKILL");
  }

  // The logs' appends, then the checkpoint that names their lengths, in one rename.
  appendSynced(hashLogPath, hashLines);
  appendSynced(resultLogPath, resultLines);
  const measured = checkpoint.measured[chunk.name] ?? {
    seconds: 0,
    cpuSeconds: 0,
    bytes: 0,
    computedBytes: 0,
    computedTexts: 0,
    chunks: 0,
  };
  measured.seconds += chunk.seconds;
  measured.cpuSeconds += chunk.cpu;
  measured.bytes += chunk.bytes;
  measured.computedBytes += chunk.freshBytes;
  measured.computedTexts += chunk.fresh.length;
  measured.chunks++;
  const samples: [number, number, number][] =
    chunk.fresh.length > 0
      ? [...checkpoint.samples, [chunk.fresh.length, chunk.freshBytes, chunk.cpu]]
      : checkpoint.samples;
  checkpoint = {
    ...checkpoint,
    cursor: chunk.end,
    chunk: chunk.number,
    logs: { hashes: statSync(hashLogPath).size, results: statSync(resultLogPath).size },
    counts,
    distinct,
    processed: { ...checkpoint.processed, [chunk.name]: progress },
    measured: { ...checkpoint.measured, [chunk.name]: measured },
    coordinator: { ...checkpoint.coordinator, cpuSeconds: coordinatorSeconds() },
    samples,
    peak: {
      ...checkpoint.peak,
      rss: Math.max(checkpoint.peak.rss, chunk.rss),
      workBytes: Math.max(checkpoint.peak.workBytes, chunk.workBytes),
      ratio: Math.max(
        checkpoint.peak.ratio,
        chunk.freshBytes > 0 ? chunk.workBytes / chunk.freshBytes : 0
      ),
    },
  };
  writeAtomic(checkpointPath, JSON.stringify(checkpoint));
  say(
    `chunk ${chunk.number}: ${chunk.name}: ${chunk.occurrences.length} texts, ` +
      `${distinctTexts} new to the class, ${chunk.fresh.length} computed, ${chunk.bytes} bytes, ` +
      `${chunk.seconds.toFixed(1)} s, peak memory ${chunk.rss} bytes, ` +
      `temporary files ${chunk.workBytes} bytes`
  );
}

/** Commits every finished chunk whose earlier chunks are all committed. */
function commitReady() {
  for (;;) {
    const chunk = inFlight.get(checkpoint.chunk + 1);
    if (!chunk?.done) return;
    inFlight.delete(chunk.number);
    commit(chunk);
  }
}

// ---------------------------------------------------------------------------------------------
// The pipelines and the queue.

const pipelines: Pipeline[] = [];
const idle: Pipeline[] = [];
const queue: Chunk[] = [];
let signal = Promise.withResolvers<void>();
/** Wakes whatever waits for a chunk to finish. */
function notify() {
  signal.resolve();
  signal = Promise.withResolvers<void>();
}

/** The pipelines the measured memory allows, at most --workers and at least one. Until a chunk
 *  has measured a pipeline, a pipeline counts PIPELINE_BYTES. */
function pipelinesAllowed(): number {
  const coordinator = process.memoryUsage().rss;
  const pipeline =
    checkpoint.peak.pipelineRss > 0
      ? Math.max(checkpoint.peak.pipelineRss, ...pipelines.map((each) => each.rss()))
      : PIPELINE_BYTES;
  return Math.max(1, Math.min(WORKERS, Math.floor((MEMORY_BYTES - coordinator) / pipeline)));
}

const chunkDelay = (process.env.ENGINE_PARITY_CHUNK_DELAY ?? "").split(":");
async function runChunk(pipeline: Pipeline, chunk: Chunk) {
  await pipeline.ready;
  if (chunkDelay[0] === String(chunk.number)) await Bun.sleep(Number(chunkDelay[1]) * 1000);
  const pause = env("ENGINE_PARITY_CHUNK_PAUSE", 0);
  if (pause > 0) await Bun.sleep(pause * 1000);
  const chunkStarted = performance.now();
  if (chunk.fresh.length > 0) {
    const file = (name: string) => join(chunk.dir, name);
    const inputs = file("dump-inputs.jsonl");
    const {
      base,
      candidate,
      mixed,
      browser,
      cutBase,
      cutHead,
      specBase,
      specOutline,
      specHead,
      docsBase,
      docsHead,
      compare,
    } = pipeline.servers;
    const cpu = {
      base: await base.call({ in: inputs, out: file("base.jsonl") }),
      candidate: await candidate.call({ in: inputs, out: file("candidate.jsonl") }),
      mixed: writeMixedInputs(inputs, file("candidate.jsonl"), file("mixed-inputs.jsonl"))
        ? await mixed.call({ in: file("mixed-inputs.jsonl"), out: file("mixed.jsonl") })
        : 0,
      browser: await browser.call({ in: inputs, out: file("browser.jsonl") }),
      cutBase: await cutBase.call({ in: inputs, out: file("base-cuts.jsonl") }),
      cutHead: await cutHead.call({ in: inputs, out: file("head-cuts.jsonl") }),
      specBase: await specBase.call({ in: inputs, out: file("base-spec.jsonl") }),
      specOutline: await specOutline.call({ in: inputs, out: file("spec-inputs.jsonl") }),
      specHead: await specHead.call({
        in: file("spec-inputs.jsonl"),
        out: file("head-spec.jsonl"),
      }),
      docsBase: docsBase ? await docsBase.call({ in: inputs, out: file("base-docs.jsonl") }) : 0,
      docsHead: docsHead ? await docsHead.call({ in: inputs, out: file("head-docs.jsonl") }) : 0,
      compare: await compare.call({
        inputs,
        reference: file("base.jsonl"),
        candidate: file("candidate.jsonl"),
        browser: file("browser.jsonl"),
        cutReference: file("base-cuts.jsonl"),
        cutCandidate: file("head-cuts.jsonl"),
        ...(existsSync(file("mixed.jsonl")) ? { mixed: file("mixed.jsonl") } : {}),
        specReference: file("base-spec.jsonl"),
        specCandidate: file("head-spec.jsonl"),
        ...(controlledEnabled ? {
          docsReference: file("base-docs.jsonl"),
          docsCandidate: file("head-docs.jsonl"),
        } : {}),
        resultsOut: file("results.jsonl"),
      }),
    };
    for (const step of STEPS) checkpoint.steps[step].cpuSeconds += cpu[step];
    chunk.cpu = STEPS.reduce((sum, step) => sum + cpu[step], 0);
    for (const line of fileLines(file("results.jsonl"))) chunk.results.push(line);
    if (chunk.results.length !== chunk.fresh.length) {
      say("the comparison gave another number of results than texts");
      killChildren();
      removeWork();
      process.exit(1);
    }
    chunk.workBytes = directoryBytes(chunk.dir);
  }
  // The chunk's files go at once, its texts first; only its results, which hold no text, stay.
  rmSync(join(chunk.dir, "dump-inputs.jsonl"), { force: true });
  rmSync(chunk.dir, { recursive: true, force: true });
  if (process.env.ENGINE_PARITY_FILES_LOG) {
    appendSynced(
      process.env.ENGINE_PARITY_FILES_LOG,
      `${chunk.number}\t${existsSync(chunk.dir) ? 1 : 0}\t${readdirSync(work).filter((name) => name.startsWith("chunk-")).length}\n`
    );
  }
  chunk.seconds = (performance.now() - chunkStarted) / 1000;
  chunk.rss = pipeline.rss();
  checkpoint.peak.pipelineRss = Math.max(checkpoint.peak.pipelineRss, chunk.rss);
  chunk.done = true;
  say(`finished chunk ${chunk.number} on pipeline ${pipeline.index}`);
}

/** Gives each queued chunk an idle pipeline, starting one where --workers and memory allow. */
function dispatch() {
  while (queue.length > 0) {
    let pipeline = idle.pop();
    if (!pipeline && pipelines.length < pipelinesAllowed()) {
      pipeline = new Pipeline(pipelines.length + 1);
      pipelines.push(pipeline);
      checkpoint.peak.pipelines = Math.max(checkpoint.peak.pipelines, pipelines.length);
      say(`started pipeline ${pipeline.index}: ${STEPS.length} processes`);
    }
    if (!pipeline) return;
    const chunk = queue.shift() as Chunk;
    const taken = pipeline;
    runChunk(taken, chunk).then(() => {
      idle.push(taken);
      commitReady();
      dispatch();
      notify();
    }, failed);
  }
}

// ---------------------------------------------------------------------------------------------
// The reader: one statement at a time, in population order.

class ReaderStop extends Error {}
const readerStop = (): never => {
  throw new ReaderStop();
};

/** Seconds a byte takes a pipeline, from the chunks measured; undefined before any. */
function rate(name: ClassName): number | undefined {
  const history = checkpoint.measured[name] ?? Object.values(checkpoint.measured)[0];
  return history && history.bytes > 0 ? history.seconds / history.bytes : undefined;
}

// The space the chunks in flight may take: what the plan's check counts, the free space less the
// checkpoint's, which the plan held to at least one chunk of the limit and the largest text.
const largestText = population.reduce((largest, entry) => Math.max(largest, entry.bytes), 0);
const allowance =
  freeBytes() - (statSync(populationPath).size + population.length * 64 + 50_000_000);
/** The temporary space the chunks in flight whose files are not yet deleted may take. */
const diskInFlight = () =>
  [...inFlight.values()].reduce(
    (sum, chunk) => sum + (chunk.done ? 0 : PEAK_RATIO * chunk.freshBytes),
    0
  );

let readCursor = checkpoint.cursor;
let nextNumber = checkpoint.chunk + 1;
const stopAfter = env("ENGINE_PARITY_STOP_AFTER_CHUNKS", Number.POSITIVE_INFINITY);

async function reader() {
  let readThisInvocation = 0;
  try {
    while (readCursor < population.length) {
      if (readThisInvocation >= stopAfter) readerStop();
      const first = population[readCursor] as Entry;
      const name = CLASSES[first.cls] as ClassName;
      const seconds = rate(name);
      let target = 0;
      let leftSeconds = 0;
      for (;;) {
        // The chunk's size: what the budget leaves time for after the work already in flight.
        const queuedBytes = [...inFlight.values()].reduce(
          (sum, chunk) => sum + (chunk.done ? 0 : chunk.bytes),
          0
        );
        const ahead = seconds === undefined ? 0 : (queuedBytes * seconds) / pipelinesAllowed();
        leftSeconds = left() / 1000 - ahead;
        target =
          seconds === undefined
            ? Math.min(CHUNK_BYTES, 1_000_000)
            : Math.max(0, Math.min(CHUNK_BYTES, (leftSeconds * 0.8) / seconds));
        // Queued and running chunks together: within twice the pipelines the memory allows, and
        // within the temporary space the measured ratio gives them.
        const room =
          inFlight.size === 0 ||
          (inFlight.size < 2 * pipelinesAllowed() &&
            diskInFlight() + PEAK_RATIO * (target + largestText) <= allowance);
        if (room) break;
        await signal.promise;
      }
      // The invocation's first chunk always runs: a text that alone takes longer than the budget
      // estimate is read rather than skipped.
      if (seconds !== undefined && first.bytes * seconds > leftSeconds && readThisInvocation > 0) {
        readerStop();
      }
      if (left() <= 0) readerStop();
      await gate(say, readerStop, canWait);
      let end = readCursor;
      let chunkBytes = 0;
      while (
        end < population.length &&
        (population[end] as Entry).cls === first.cls &&
        (end === readCursor || chunkBytes + (population[end] as Entry).bytes <= target)
      ) {
        chunkBytes += (population[end] as Entry).bytes;
        end++;
      }
      const chunk: Chunk = {
        number: nextNumber,
        name,
        end,
        bytes: chunkBytes,
        occurrences: [],
        found: noProgress(),
        fresh: [],
        freshBytes: 0,
        dir: join(work, `chunk-${nextNumber}`),
        results: [],
        cpu: 0,
        seconds: 0,
        rss: 0,
        workBytes: 0,
        done: false,
      };
      const readStarted = performance.now();
      let texts: { cls: number; md: string; hash: string }[];
      try {
        texts = await readTexts(population.slice(readCursor, end), chunk.found);
      } catch (error) {
        if (error instanceof StatementTimeout) {
          say(`stopped: a statement timed out at chunk ${chunk.number}`);
          readerStop();
        }
        throw error;
      }
      checkpoint.coordinator.readSeconds += (performance.now() - readStarted) / 1000;
      // Each text whose hash no committed chunk and no chunk in flight computes, once.
      let inputs = "";
      for (const text of texts) {
        const bytes = Buffer.byteLength(text.md);
        checkpoint.coordinator.readBytes += bytes;
        chunk.occurrences.push({ cls: text.cls, hash: text.hash, bytes });
        if (known.has(text.hash) || computing.has(text.hash)) continue;
        computing.add(text.hash);
        chunk.fresh.push(text.hash);
        chunk.freshBytes += bytes;
        inputs += `${JSON.stringify({
          id: `t${chunk.fresh.length - 1}`,
          source: `production:${name}`,
          md: text.md,
        })}\n`;
      }
      texts = [];
      // A chunk whose texts are all computed elsewhere writes no file.
      if (chunk.fresh.length > 0) {
        mkdirSync(chunk.dir, { recursive: true });
        writeFileSync(join(chunk.dir, "dump-inputs.jsonl"), inputs);
      }
      inputs = "";
      readCursor = end;
      nextNumber++;
      readThisInvocation++;
      inFlight.set(chunk.number, chunk);
      checkpoint.peak.inFlight = Math.max(checkpoint.peak.inFlight, inFlight.size);
      queue.push(chunk);
      dispatch();
    }
  } catch (error) {
    if (!(error instanceof ReaderStop)) throw error;
  }
}

await reader();
while (inFlight.size > 0) await signal.promise;
killChildren();
removeWork();
// The pipelines and peaks measured this invocation stay in the checkpoint.
checkpoint.coordinator.cpuSeconds = coordinatorSeconds();
writeAtomic(checkpointPath, JSON.stringify(checkpoint));
if (checkpoint.cursor < population.length) stop();

// ---------------------------------------------------------------------------------------------
// Completion: reconcile, then print the totals and the measurements.

let incomplete = 0;
for (const name of CLASSES) {
  const planned = checkpoint.population.classes[name] ?? { texts: 0, bytes: 0 };
  const done = checkpoint.processed[name] as ClassProgress;
  const texts = done.texts + done.changed + done.missing;
  const bytes = done.bytes + done.changedBytes + done.missingBytes;
  say(
    `${name}: ${done.texts} texts read of ${planned.texts} planned, ${done.changed} changed and ` +
      `${done.missing} gone since the plan; ${done.bytes} bytes read of ${planned.bytes}`
  );
  if (texts !== planned.texts || bytes !== planned.bytes) {
    say(`does not reconcile: ${name}`);
    process.exit(1);
  }
  incomplete += done.changed + done.missing;
}
let totalSeconds = 0;
let totalCPU = 0;
let totalBytes = 0;
for (const [name, measured] of Object.entries(checkpoint.measured)) {
  totalSeconds += measured.seconds;
  totalCPU += measured.cpuSeconds;
  totalBytes += measured.bytes;
  say(
    `${name}: ${measured.chunks} chunks, ${measured.bytes} bytes (${measured.computedBytes} ` +
      `computed in ${measured.computedTexts} texts), ${measured.seconds.toFixed(1)} s, ` +
      `${measured.cpuSeconds.toFixed(1)} CPU s, ` +
      `${((measured.cpuSeconds / Math.max(measured.computedBytes, 1)) * 1e6).toFixed(2)} CPU s per MB computed`
  );
}
const steps = checkpoint.steps;
say(
  `steps, CPU s over every chunk: ${STEPS.map((step) => `${step} ${steps[step].cpuSeconds.toFixed(1)}`).join(", ")}; ` +
    `start-up CPU s: ${STEPS.map((step) => `${step} ${steps[step].startupSeconds.toFixed(1)} in ${steps[step].starts}`).join(", ")}`
);
say(
  `released chunk cache bytes, peaks: ${STEPS.map((step) => `${step} ${Math.max(0, ...pipelines.map((pipeline) => pipeline.servers[step]?.held ?? 0))}`).join(", ")}`
);
say(
  `the coordinator: ${checkpoint.coordinator.cpuSeconds.toFixed(1)} CPU s; the reads: ` +
    `${checkpoint.coordinator.readSeconds.toFixed(1)} s for ${checkpoint.coordinator.readBytes} bytes of Markdown`
);
say(`cost fit: ${costFit(checkpoint.samples)}`);
say(
  `pipelines: at most ${checkpoint.peak.pipelines} at once, at most ${checkpoint.peak.inFlight} ` +
    `chunks in flight, peak pipeline memory ${checkpoint.peak.pipelineRss} bytes`
);
say(
  `measured: ${totalBytes} bytes in ${totalSeconds.toFixed(1)} s of pipeline time, ` +
    `${totalCPU.toFixed(1)} CPU s of steps; ${((performance.now() - started) / 1000).toFixed(1)} s ` +
    `this invocation; peak memory ${checkpoint.peak.rss} bytes; peak temporary files ` +
    `${checkpoint.peak.workBytes} bytes, ${checkpoint.peak.ratio.toFixed(1)} bytes per byte of Markdown computed`
);
if (incomplete > 0) {
  say(
    `incomplete: ${incomplete} texts changed or went away since the plan; no complete run is claimed`
  );
  process.exit(5);
}
console.log(
  [...counts.lines(stage, true), "", "distinct texts:", ...distinct.lines(stage, true)].join("\n")
);
process.exit(0);

/** The least-squares fit of each computed chunk's step CPU seconds y to a cost a chunk c, a cost
 *  a text t and a cost a megabyte m: y = c + t * texts + m * megabytes. */
function costFit(samples: [number, number, number][]): string {
  if (samples.length < 4) return `too few chunks (${samples.length})`;
  // The normal equations' sums.
  let n = 0;
  let st = 0;
  let sm = 0;
  let stt = 0;
  let stm = 0;
  let smm = 0;
  let sy = 0;
  let sty = 0;
  let smy = 0;
  for (const [texts, bytes, y] of samples) {
    const megabytes = bytes / 1e6;
    n++;
    st += texts;
    sm += megabytes;
    stt += texts * texts;
    stm += texts * megabytes;
    smm += megabytes * megabytes;
    sy += y;
    sty += texts * y;
    smy += megabytes * y;
  }
  // Cramer's rule over the symmetric matrix of rows r0, r1, r2: a row replaced by the right-hand
  // side is its column replaced.
  type Row = [number, number, number];
  const det = ([a, b, c]: Row, [d, e, f]: Row, [g, h, i]: Row) =>
    a * (e * i - f * h) - b * (d * i - f * g) + c * (d * h - e * g);
  const r0: Row = [n, st, sm];
  const r1: Row = [st, stt, stm];
  const r2: Row = [sm, stm, smm];
  const rhs: Row = [sy, sty, smy];
  const whole = det(r0, r1, r2);
  if (Math.abs(whole) <= 1e-12 * Math.abs(n * stt * smm)) {
    return `the chunks do not determine it (${samples.length} chunks)`;
  }
  const solve = (k: number) =>
    det(k === 0 ? rhs : r0, k === 1 ? rhs : r1, k === 2 ? rhs : r2) / whole;
  return (
    `over ${samples.length} chunks: ${solve(0).toFixed(3)} CPU s a chunk, ` +
    `${(solve(1) * 1000).toFixed(2)} CPU ms a text, ${solve(2).toFixed(2)} CPU s a MB`
  );
}
