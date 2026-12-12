// production.ts - the counts-only production read, a bounded chunk at a time (README.md,
// "Production"). run.sh --production builds the dumps and calls it; each call is one invocation,
// bounded by --budget seconds, that resumes from the checkpoint in <scratch>/state and stops,
// resumable, before a chunk it cannot finish in time.
//
//   bun production.ts --scratch <dir> --stage 1|2 --root <head tree> --base-test <binary>
//       [--head-test <binary>] --browser-root <base worktree> [--engine auto|host|headless]
//       [--budget <seconds>]
//
// The first invocation reads the ten largest document versions' sizes, then the population: each
// class's keys, content revisions and Markdown bytes, no text (one statement per page). It prints
// the planned bytes per class and the chunk limits, refuses to go on where <scratch> lacks the
// measured space, and records the population in the checkpoint. Each chunk then reads the texts of
// the next population entries of one class (pages bounded by the encoded answer's bytes), runs the
// Go dump at the base, the candidate (the Go dump at the head, or the engine dump at stage 1) and
// the base engine's dump on each text whose hash no earlier chunk computed, compares them, adds
// every occurrence's result to the occurrence counts and each class's first occurrence of a text
// to the distinct-text counts, and commits the results, the counts and the cursor in one rename.
// A text whose content revision changed since the plan, or that is gone, is counted and not read.
// The last chunk reconciles every class's processed texts and bytes with its population and
// prints the totals. Every line it prints is a count, a class of the closed list or a fixed
// phrase: no text, tree, hash, key, revision or checkpoint content.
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
import { join } from "node:path";
import { parseArgs } from "node:util";
import type { Subprocess } from "bun";
import { Counts, type RecordResult } from "./counts.ts";
import { lines as fileLines } from "./jsonl.ts";

const { values } = parseArgs({
  options: {
    scratch: { type: "string" },
    stage: { type: "string", default: "2" },
    root: { type: "string" },
    "base-test": { type: "string" },
    "head-test": { type: "string" },
    "browser-root": { type: "string" },
    engine: { type: "string", default: "auto" },
    budget: { type: "string", default: "170" },
  },
});
const stage = values.stage === "1" ? 1 : 2;
if (
  !values.scratch ||
  !values.root ||
  !values["base-test"] ||
  !values["browser-root"] ||
  (stage === 2 && !values["head-test"])
) {
  console.error(
    "usage: bun production.ts --scratch <dir> --stage 1|2 --root <tree> --base-test <binary> " +
      "[--head-test <binary>] --browser-root <tree> [--engine auto|host|headless] [--budget <s>]"
  );
  process.exit(2);
}
const started = performance.now();
const budget = Number(values.budget) * 1000;
const scratch = values.scratch;
const stateDir = join(scratch, "state");
const work = join(scratch, "work");
const tool = import.meta.dir;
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
/** Seconds the commit and the cleanup of a chunk are allowed within the budget. */
const MARGIN = 15_000;
const CPU_PAUSE = 80;
const CPU_STOP = 85;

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

// ---------------------------------------------------------------------------------------------
// Output, files and the database.

function say(line: string) {
  console.error(`production: ${line}`);
}

function sha256(data: string | Uint8Array): string {
  return new Bun.CryptoHasher("sha256").update(data).digest("hex");
}

/** The files of the chunk that hold texts or trees, removed first, then the rest of the work. */
function removeWork() {
  if (!existsSync(work)) return;
  for (const name of ["page.tsv", "inputs.jsonl", "dump-inputs.jsonl"]) {
    rmSync(join(work, name), { force: true });
  }
  for (const name of readdirSync(work)) {
    if (name.endsWith(".jsonl") || name.endsWith(".tsv")) rmSync(join(work, name), { force: true });
  }
  rmSync(work, { recursive: true, force: true });
}

let running: Subprocess | undefined;
// A failure prints its error's name alone, since a message can quote a text.
for (const event of ["uncaughtException", "unhandledRejection"] as const) {
  process.on(event, (error: unknown) => {
    running?.kill("SIGKILL");
    removeWork();
    say(`failed: ${error instanceof Error ? error.name : "error"}`);
    process.exit(1);
  });
}
for (const signal of ["SIGTERM", "SIGINT", "SIGHUP"] as const) {
  process.on(signal, () => {
    running?.kill("SIGKILL");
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

/** Runs one command. Its output can quote a text, so it goes nowhere but the work directory, or
 *  ENGINE_PARITY_STEP_LOGS where a test sets it, never to this output. */
async function run(name: string, command: string[], extraEnv: Record<string, string> = {}) {
  const log = join(process.env.ENGINE_PARITY_STEP_LOGS ?? work, `${name}.log`);
  running = Bun.spawn(command, {
    env: { ...process.env, ...extraEnv },
    stdout: Bun.file(log),
    stderr: Bun.file(`${log}.err`),
  });
  const code = await running.exited;
  const usage = running.resourceUsage();
  running = undefined;
  if (code !== 0) {
    say(`the ${name} step failed (exit ${code})`);
    removeWork();
    process.exit(1);
  }
  return {
    rss: usage?.maxRSS ?? 0,
    cpu: Number(usage?.cpuTime.total ?? 0n) / 1e6,
  };
}

class StatementTimeout extends Error {}

/** One read-only statement through production.sh, which holds the only database connection. */
async function query(statement: string, variables: Record<string, string>): Promise<string[]> {
  const answer = join(work, "page.tsv");
  mkdirSync(work, { recursive: true });
  const proc = Bun.spawn(
    [
      "bash",
      join(tool, "production.sh"),
      answer,
      ...Object.entries(variables).map(([k, v]) => `${k}=${v}`),
    ],
    { stdin: new TextEncoder().encode(statement), stdout: "inherit", stderr: "inherit" }
  );
  running = proc;
  const code = await proc.exited;
  running = undefined;
  if (code === 4) throw new StatementTimeout();
  if (code !== 0) {
    removeWork();
    process.exit(1);
  }
  const rows = readFileSync(answer, "utf8").split("\n");
  rmSync(answer, { force: true });
  if (rows.at(-1) === "") rows.pop();
  return rows;
}

/** The database's CPU, in percent: ENGINE_PARITY_CPU_COMMAND's answer where set (the tests'
 *  stub), else the instance's latest cloudsql.googleapis.com/database/cpu/utilization point from
 *  Cloud Monitoring, read with this pod's account. Undefined where it cannot be read. */
async function databaseCPU(): Promise<number | undefined> {
  const command = process.env.ENGINE_PARITY_CPU_COMMAND;
  if (command) {
    const answer = Bun.spawnSync(["bash", "-c", command], { stdout: "pipe", stderr: "ignore" });
    const value = Number(answer.stdout.toString().trim());
    return answer.exitCode === 0 && Number.isFinite(value) ? value : undefined;
  }
  try {
    const metadata = "http://metadata.google.internal/computeMetadata/v1";
    const token = await fetch(`${metadata}/instance/service-accounts/default/token`, {
      headers: { "Metadata-Flavor": "Google" },
    }).then((response) => response.json() as Promise<{ access_token: string }>);
    const end = new Date();
    const filter =
      'metric.type="cloudsql.googleapis.com/database/cpu/utilization" AND ' +
      'resource.labels.database_id="theorem-agent-infra:dispatch-60a4923"';
    const url = new URL(
      "https://monitoring.googleapis.com/v3/projects/theorem-agent-infra/timeSeries"
    );
    url.searchParams.set("filter", filter);
    url.searchParams.set("interval.startTime", new Date(end.getTime() - 600_000).toISOString());
    url.searchParams.set("interval.endTime", end.toISOString());
    const series = await fetch(url, {
      headers: { Authorization: `Bearer ${token.access_token}` },
    }).then(
      (response) =>
        response.json() as Promise<{
          timeSeries?: { points: { value: { doubleValue: number } }[] }[];
        }>
    );
    const latest = series.timeSeries?.[0]?.points?.[0]?.value.doubleValue;
    return latest === undefined ? undefined : latest * 100;
  } catch {
    return undefined;
  }
}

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
interface Measured {
  seconds: number;
  cpuSeconds: number;
  bytes: number;
  computedBytes: number;
  chunks: number;
}
interface Checkpoint {
  format: 1;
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
  peak: { rss: number; workBytes: number; ratio: number };
}

/** What the run is: a resume refuses a checkpoint whose identity differs in any part. */
function identity(): Record<string, string> {
  const hashFiles = (paths: string[]) =>
    sha256(paths.map((path) => `${path}\0${readFileSync(path, "utf8")}`).join("\0"));
  const builds = [values["base-test"], values["head-test"]]
    .filter((path): path is string => path !== undefined)
    .map((path) => sha256(readFileSync(path)));
  const browserRevision = Bun.spawnSync(
    ["git", "-C", values["browser-root"] as string, "rev-parse", "HEAD"],
    {
      stdout: "pipe",
    }
  )
    .stdout.toString()
    .trim();
  const api = readdirSync(join(tool, "api")).map((name) => join(tool, "api", name));
  return {
    stage: String(stage),
    build: sha256([...builds, browserRevision, values.engine].join("\0")),
    policy: hashFiles([
      join(tool, "engine-dump.ts"),
      join(tool, "engine.ts"),
      join(tool, "dump_test.go"),
      ...api.sort(),
    ]),
    classifier: hashFiles(
      [
        "compare.ts",
        "counts.ts",
        "closed.ts",
        "canonical.ts",
        "nel-boundary.ts",
        "html-after-break.ts",
        "autolink-ends.ts",
      ].map((name) => join(tool, name))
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
  await gate();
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
    const sizes = await query(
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
    if (performance.now() - started + MARGIN > budget) stop();
    const rows = await query(source.population, {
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
      `${TEXT_ROWS} texts a page, one worker, ${values.budget} s an invocation`
  );

  // The space a chunk needs: the measured peak of its temporary files per byte of Markdown, for
  // the largest chunk (its limit and one more text), and the checkpoint state at its largest.
  const chunkNeed = PEAK_RATIO * (CHUNK_BYTES + largest);
  const stateNeed = statSync(populationPath).size + entries * 64 + 50_000_000;
  const df = Bun.spawnSync(["df", "-P", "-B1", scratch], { stdout: "pipe" }).stdout.toString();
  const free = Number(df.trim().split("\n").at(-1)?.split(/\s+/)[3]);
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
  for (const name of CLASSES) {
    processed[name] = {
      texts: 0,
      bytes: 0,
      changed: 0,
      changedBytes: 0,
      missing: 0,
      missingBytes: 0,
    };
  }
  const checkpoint: Checkpoint = {
    format: 1,
    identity: id,
    population: { fingerprint: sha256(readFileSync(populationPath)), classes, entries },
    cursor: 0,
    chunk: 0,
    logs: { hashes: 0, results: 0 },
    counts: new Counts(),
    distinct: new Counts(),
    processed,
    measured: {},
    peak: { rss: 0, workBytes: 0, ratio: 0 },
  };
  writeAtomic(checkpointPath, JSON.stringify(checkpoint));
  rmSync(planPath, { force: true });
  return checkpoint;
}

/** Waits while the database reads at or above 80% CPU; stops the invocation at 85% or where the
 *  reading fails or the budget ends. */
async function gate() {
  for (;;) {
    const cpu = await databaseCPU();
    if (cpu === undefined) {
      say("stopped: the database's CPU could not be read");
      stop();
    }
    if (cpu >= CPU_STOP) {
      say(`stopped: the database reads ${Math.round(cpu)}% CPU, at or above ${CPU_STOP}%`);
      stop();
    }
    if (cpu < CPU_PAUSE) return;
    say(`paused: the database reads ${Math.round(cpu)}% CPU, at or above ${CPU_PAUSE}%`);
    if (performance.now() - started + 30_000 + MARGIN > budget) stop();
    await Bun.sleep(30_000);
  }
}

function stop(): never {
  removeWork();
  say("resumable: run the same command again");
  process.exit(3);
}

// ---------------------------------------------------------------------------------------------
// A chunk.

interface Text {
  cls: number;
  md: string;
  hash: string;
}

/** The texts of `entries` (one class), read in pages whose encoded answer stays under PAGE_BYTES;
 *  a changed or missing text is counted in `progress` and left out. */
async function readTexts(entries: Entry[], progress: ClassProgress): Promise<Text[]> {
  const name = CLASSES[entries[0]?.cls ?? 0] as ClassName;
  const texts: Text[] = [];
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
    const rows = await query(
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
        progress.missing++;
        progress.missingBytes += entry.bytes;
      } else if (same !== "t") {
        progress.changed++;
        progress.changedBytes += entry.bytes;
      } else {
        largest = Math.max(largest, row.length + 1);
        const { md } = JSON.parse(json ?? "") as { md: string };
        texts.push({ cls: entry.cls, md, hash: sha256(md).slice(0, 32) });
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
// The invocation.

removeWork();
const id = identity();
let checkpoint: Checkpoint;
if (existsSync(checkpointPath)) {
  checkpoint = JSON.parse(readFileSync(checkpointPath, "utf8")) as Checkpoint;
  const refuse = (part: string) => {
    say(`refuses to resume: the ${part} differs from the checkpoint's`);
    process.exit(2);
  };
  if (checkpoint.format !== 1) refuse("checkpoint");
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
// Each computed text's hash, the class mask it occurred in and its result's number.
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

let chunksThisInvocation = 0;
const stopAfter = env("ENGINE_PARITY_STOP_AFTER_CHUNKS", Number.POSITIVE_INFINITY);
while (checkpoint.cursor < population.length) {
  if (chunksThisInvocation >= stopAfter) stop();
  // The chunk: the next entries of one class, up to the bytes the budget leaves time for.
  const first = population[checkpoint.cursor] as Entry;
  const name = CLASSES[first.cls] as ClassName;
  const history = checkpoint.measured[name] ?? Object.values(checkpoint.measured)[0];
  const rate = history && history.bytes > 0 ? history.seconds / history.bytes : undefined;
  const left = budget - (performance.now() - started) - MARGIN;
  const target =
    rate === undefined
      ? Math.min(CHUNK_BYTES, 1_000_000)
      : Math.min(CHUNK_BYTES, ((left / 1000) * 0.8) / rate);
  if (rate !== undefined && first.bytes * rate * 1000 > left && chunksThisInvocation > 0) stop();
  if (left <= 0) stop();
  await gate();
  const chunkStarted = performance.now();
  let end = checkpoint.cursor;
  let chunkBytes = 0;
  while (
    end < population.length &&
    (population[end] as Entry).cls === first.cls &&
    (end === checkpoint.cursor || chunkBytes + (population[end] as Entry).bytes <= target)
  ) {
    chunkBytes += (population[end] as Entry).bytes;
    end++;
  }
  const entries = population.slice(checkpoint.cursor, end);
  const progress = structuredClone(checkpoint.processed[name] as ClassProgress);
  mkdirSync(work, { recursive: true });
  let texts: Text[];
  try {
    texts = await readTexts(entries, progress);
  } catch (error) {
    if (error instanceof StatementTimeout) {
      say(`stopped: a statement timed out at chunk ${checkpoint.chunk + 1}`);
      stop();
    }
    throw error;
  }
  const pause = env("ENGINE_PARITY_CHUNK_PAUSE", 0);
  // Each text whose hash no earlier chunk computed, once.
  const fresh: Text[] = [];
  const freshHashes = new Set<string>();
  for (const text of texts) {
    if (!known.has(text.hash) && !freshHashes.has(text.hash)) {
      freshHashes.add(text.hash);
      fresh.push(text);
    }
  }
  const source = `production:${name}`;
  const inputsPath = join(work, "dump-inputs.jsonl");
  writeFileSync(
    inputsPath,
    fresh
      .map((text, index) => `${JSON.stringify({ id: `t${index}`, source, md: text.md })}\n`)
      .join("")
  );
  if (pause > 0) await Bun.sleep(pause * 1000);
  let rss = 0;
  let cpu = 0;
  const freshResults: string[] = [];
  if (fresh.length > 0) {
    const out = (file: string) => join(work, file);
    const goDump = (binary: string, file: string) =>
      run(
        file,
        [binary, "-test.run", "^TestEngineParityDump$", "-test.count=1", "-test.timeout=0"],
        {
          ENGINE_PARITY_INPUT: inputsPath,
          ENGINE_PARITY_OUT: out(file),
        }
      );
    const engineDump = (root: string, file: string) =>
      run(file, [
        "bun",
        join(tool, "engine-dump.ts"),
        "--root",
        root,
        "--engine",
        values.engine as string,
        "--in",
        inputsPath,
        "--out",
        out(file),
      ]);
    const steps = [
      await goDump(values["base-test"] as string, "base.jsonl"),
      stage === 2
        ? await goDump(values["head-test"] as string, "candidate.jsonl")
        : await engineDump(values.root as string, "candidate.jsonl"),
      await engineDump(values["browser-root"] as string, "browser.jsonl"),
      await run("compare", [
        "bun",
        join(tool, "compare.ts"),
        "--stage",
        String(stage),
        "--root",
        values.root as string,
        "--inputs",
        inputsPath,
        "--reference",
        out("base.jsonl"),
        "--candidate",
        out("candidate.jsonl"),
        "--browser",
        out("browser.jsonl"),
        "--counts-only",
        "--results-out",
        out("results.jsonl"),
      ]),
    ];
    rss = Math.max(...steps.map((step) => step.rss));
    cpu = steps.reduce((sum, step) => sum + step.cpu, 0);
    for (const line of fileLines(out("results.jsonl"))) freshResults.push(line);
    if (freshResults.length !== fresh.length) {
      say("the comparison gave another number of results than texts");
      removeWork();
      process.exit(1);
    }
  }
  const workBytes = existsSync(work) ? directoryBytes(work) : 0;
  const freshBytes = fresh.reduce((sum, text) => sum + Buffer.byteLength(text.md), 0);

  // The occurrence counts, the distinct-text counts and the logs to append.
  let hashLines = "";
  let resultLines = "";
  for (const [index, text] of fresh.entries()) {
    const resultText = freshResults[index] as string;
    let number = resultNumbers.get(resultText);
    if (number === undefined) {
      number = resultTexts.length;
      resultTexts.push(resultText);
      resultNumbers.set(resultText, number);
      resultLines += `${resultText}\n`;
    }
    known.set(text.hash, { result: number, mask: 0 });
  }
  let distinctTexts = 0;
  for (const text of texts) {
    const entry = known.get(text.hash) as { result: number; mask: number };
    const result = resultOf(entry.result);
    counts.add(source, result);
    progress.texts++;
    progress.bytes += Buffer.byteLength(text.md);
    const bit = 1 << text.cls;
    if ((entry.mask & bit) === 0) {
      entry.mask |= bit;
      distinct.add(source, result);
      distinctTexts++;
      hashLines += `${text.hash}\t${entry.result}\t${entry.mask}\n`;
    }
  }
  if (process.env.ENGINE_PARITY_KILL_BEFORE_COMMIT === String(checkpoint.chunk + 1)) {
    process.kill(process.pid, "SIGKILL");
  }

  // The commit: the logs' appends, then the checkpoint that names their lengths, in one rename.
  appendSynced(hashLogPath, hashLines);
  appendSynced(resultLogPath, resultLines);
  const seconds = (performance.now() - chunkStarted) / 1000;
  const measured = checkpoint.measured[name] ?? {
    seconds: 0,
    cpuSeconds: 0,
    bytes: 0,
    computedBytes: 0,
    chunks: 0,
  };
  measured.seconds += seconds;
  measured.cpuSeconds += cpu;
  measured.bytes += chunkBytes;
  measured.computedBytes += freshBytes;
  measured.chunks++;
  checkpoint = {
    ...checkpoint,
    cursor: end,
    chunk: checkpoint.chunk + 1,
    logs: { hashes: statSync(hashLogPath).size, results: statSync(resultLogPath).size },
    counts,
    distinct,
    processed: { ...checkpoint.processed, [name]: progress },
    measured: { ...checkpoint.measured, [name]: measured },
    peak: {
      rss: Math.max(checkpoint.peak.rss, rss),
      workBytes: Math.max(checkpoint.peak.workBytes, workBytes),
      ratio: Math.max(checkpoint.peak.ratio, freshBytes > 0 ? workBytes / freshBytes : 0),
    },
  };
  writeAtomic(checkpointPath, JSON.stringify(checkpoint));
  removeWork();
  chunksThisInvocation++;
  say(
    `chunk ${checkpoint.chunk}: ${name}: ${texts.length} texts, ${distinctTexts} new to the class, ` +
      `${fresh.length} computed, ${chunkBytes} bytes, ${seconds.toFixed(1)} s, ` +
      `peak memory ${rss} bytes, temporary files ${workBytes} bytes`
  );
}

// ---------------------------------------------------------------------------------------------
// Completion: reconcile, then print the totals.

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
    `${name}: ${measured.chunks} chunks, ${measured.bytes} bytes (${measured.computedBytes} computed), ` +
      `${measured.seconds.toFixed(1)} s, ${measured.cpuSeconds.toFixed(1)} CPU s, ` +
      `${((measured.cpuSeconds / Math.max(measured.computedBytes, 1)) * 1e6).toFixed(2)} CPU s per MB computed`
  );
}
say(
  `measured: ${totalBytes} bytes in ${totalSeconds.toFixed(1)} s, ${totalCPU.toFixed(1)} CPU s; ` +
    `peak memory ${checkpoint.peak.rss} bytes; peak temporary files ${checkpoint.peak.workBytes} bytes, ` +
    `${checkpoint.peak.ratio.toFixed(1)} bytes per byte of Markdown computed`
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
