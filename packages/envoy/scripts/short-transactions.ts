#!/usr/bin/env bun

// The Bun half of scripts/short-transactions.sh, the recipe that reproduces the long database
// transactions of Dispatch's server on a production-sized local fixture and measures every
// transaction the server holds open. The shell half makes the fixture database, starts each server
// through packages/dispatch/e2e/acceptance/lib-baseline.sh and runs the subcommands below; the
// recipe's section of packages/envoy/loadtest/README.md, "The transaction recipe", is its manual.
//
//   inputs     writes the canonical load inputs (rates, concurrency, length, sampling, the lock-wait
//              plan) that a baseline run and a head run must share byte for byte
//   query-vectors  writes the stub embedder's -query-vectors file: each search query of the
//              fixture answered with one vector the seed wrote
//   docs       creates the fixture's editable documents through Dispatch's API
//   preflight  reads the server's /healthz commit and asks each driven route once, writing nothing
//   sample     samples pg_stat_activity of one database at a fixed interval into gzipped NDJSON
//   load       drives the HTTP load the inputs name at its fixed rates and concurrency
//   lock-waits holds, from a session of the recipe's own, each lock the head moves out of its
//              transaction that the recipe reaches (SITES) while the real request, the pass it
//              arms or a second boot of the server waits
//   analyze    reads one run directory and judges it against the baseline or the head expectation
//
// No subcommand reads a credential from its command line: a database connection string and the
// agent bearer each come from an environment variable that the caller names.
//
// R1, R2 and R3 here are the requirements of dispatch://LINUX-2878/spec, and c-cause-named and
// c-short-transactions its checks: R1's groups are the long transactions the baseline reproduces,
// R2 bounds a transaction at 5 s, and R3 is the server's own log of its long transactions, which
// `envoy-dispatch long-transactions` reads.

import { createHash, generateKeyPairSync } from "node:crypto";
import {
  createReadStream,
  createWriteStream,
  existsSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { createInterface } from "node:readline";
import { createGunzip, createGzip, type Gzip } from "node:zlib";
import { isMainThread, parentPort, Worker, workerData } from "node:worker_threads";
import { SQL } from "bun";

/** Kind is one kind of request the load sends. */
type Kind = "edit" | "upload" | "search" | "coverage" | "inbox" | "inbox-read" | "inbox-dismiss";

const KINDS: Kind[] = [
  "edit",
  "upload",
  "search",
  "coverage",
  "inbox",
  "inbox-read",
  "inbox-dismiss",
];

const USAGE = `usage: bun short-transactions.ts <subcommand> [flags]

  inputs    [--rate kind=r,...] [--concurrency N] [--cold-s N] [--duration-s N]
            [--sample-interval-ms N]
            --fixture-fingerprint SHA256 --loadgen-sha256 SHA256 --stub-port N
            --query-vectors-sha256 SHA256 --recipe-sha256 SHA256 [--r3-reader-sha256 SHA256]
            [--natsd-sha256 SHA256] [--listener-sha256 SHA256] [--oidc-issuer-sha256 SHA256]
  query-vectors --queries FILE --vector FILE --out FILE
  docs      --url URL --token-env NAME --project KEY --count N --large-every N --out FILE
  preflight --url URL --token-env NAME --fixture FILE --commit SHA --out FILE [--server-log FILE]
  fills     --log FILE --pid N --limit-s N --out FILE
  sample    --database-env NAME --interval-ms N --out FILE --ready FILE
  load      --url URL --token-env NAME --inputs FILE --fixture FILE --phase cold|measured
            --out DIR [--revisions FILE]
  lock-waits --url URL --token-env NAME --database-env NAME --stats-env NAME --inputs FILE
            --fixture FILE --out FILE [--boot-script FILE] [--listener-url URL]
            [--nats-url URL] [--listener-token-file FILE]
  analyze   --run DIR [--expect baseline|head|none] [--historical-fixes GROUP=COMMIT,...]
            [--production-io FILE] [--compared-run DIR]
  manifest  --out FILE [--fingerprint yes] -- KEY:TYPE=VALUE...
            TYPE is s (string), n (number), lines (a file's lines), json (a file's JSON) or
            json-member (FILE:MEMBER, one member of a file's JSON object); a dotted KEY nests
  get       --file FILE (--key KEY [--join FIELD] | --keys KEY,...)

Kinds of load: ${KINDS.join(", ")}.
Exit status: 0 done (analyze: the expectation holds; lock-waits: every wait was reached and
completed; fills: every fill pass ran), 1 failed (analyze: it does not, the evidence cannot
judge it, or its only long transactions waited on I/O on storage slower than production's;
fills: a pass was cut short, the server exited or the bound passed), 2 a bad or missing input.`;

/** A refusal of the caller's input: printed with the usage, exit status 2. */
class InputError extends Error {}

function main(argv: string[]): Promise<number> {
  const [command, ...rest] = argv;
  if (command === undefined || command === "--help" || command === "-h" || command === "help") {
    console.log(USAGE);
    return Promise.resolve(command === undefined ? 2 : 0);
  }
  const handlers: Record<string, (flags: Flags, items: string[]) => Promise<number>> = {
    inputs: runInputs,
    "query-vectors": runQueryVectors,
    docs: runDocs,
    preflight: runPreflight,
    fills: runFills,
    sample: runSample,
    load: runLoad,
    "lock-waits": runLockWaits,
    analyze: runAnalyze,
    manifest: runManifest,
    get: runGet,
  };
  const handler = handlers[command];
  if (handler === undefined) {
    console.error(`short-transactions: unknown subcommand ${JSON.stringify(command)}`);
    console.error(USAGE);
    return Promise.resolve(2);
  }
  // Only manifest takes items, after a `--`; every other argument is a --flag and its value.
  const split = rest.indexOf("--");
  const items = split < 0 ? [] : rest.slice(split + 1);
  let flags: Flags;
  try {
    flags = parseFlags(split < 0 ? rest : rest.slice(0, split));
    if (items.length > 0 && command !== "manifest")
      throw new InputError(`${command} takes no items`);
  } catch (error) {
    console.error(`short-transactions ${command}: ${messageOf(error)}`);
    console.error(USAGE);
    return Promise.resolve(2);
  }
  return handler(flags, items).catch((error: unknown) => {
    if (error instanceof InputError) {
      console.error(`short-transactions ${command}: ${error.message}`);
      console.error(USAGE);
      return 2;
    }
    console.error(
      `short-transactions ${command}: ${error instanceof Error ? (error.stack ?? error.message) : String(error)}`
    );
    return 1;
  });
}

// --- flags, JSON and time -------------------------------------------------------------------------

type Flags = Map<string, string>;

/** parseFlags reads `--name value` pairs; a flag given twice or without a value is refused. */
function parseFlags(args: string[]): Flags {
  const flags: Flags = new Map();
  for (let index = 0; index < args.length; index += 2) {
    const name = args[index];
    const value = args[index + 1];
    if (name === undefined || !name.startsWith("--")) {
      throw new InputError(`expected a --flag, not ${JSON.stringify(name)}`);
    }
    if (value === undefined) throw new InputError(`${name} takes a value`);
    if (flags.has(name)) throw new InputError(`${name} is given twice`);
    flags.set(name, value);
  }
  return flags;
}

function required(flags: Flags, name: string): string {
  const value = flags.get(name);
  if (value === undefined || value === "") throw new InputError(`${name} is required`);
  return value;
}

function optional(flags: Flags, name: string): string | undefined {
  const value = flags.get(name);
  return value === "" ? undefined : value;
}

function integer(text: string, name: string, min: number, max: number): number {
  if (!/^[0-9]+$/.test(text)) throw new InputError(`${name} must be a whole number`);
  const value = Number(text);
  if (value < min || value > max) throw new InputError(`${name} must be ${min} to ${max}`);
  return value;
}

function hex(text: string, name: string, length: number): string {
  if (!new RegExp(`^[0-9a-f]{${length}}$`).test(text)) {
    throw new InputError(`${name} must be ${length} lower-case hexadecimal digits`);
  }
  return text;
}

function refuseUnknown(flags: Flags, known: string[]): void {
  for (const name of flags.keys()) {
    if (!known.includes(name)) throw new InputError(`unknown flag ${name}`);
  }
}

/** secretFrom reads the value of the environment variable the flag names, never printing it. */
function secretFrom(flags: Flags, flag: string): string {
  const variable = required(flags, flag);
  const value = process.env[variable];
  if (value === undefined || value === "") {
    throw new InputError(`${flag} names ${variable}, which is unset or empty`);
  }
  return value;
}

function messageOf(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

/** readJSON reads a file this recipe wrote itself, in the shape its writer gave it. */
function readJSON<T>(path: string): T {
  return JSON.parse(readFileSync(path, "utf8")) as T;
}

/** readIfPresent reads a file as text, or answers undefined where no file is there. */
function readIfPresent(path: string): string | undefined {
  try {
    return readFileSync(path, "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return undefined;
    throw error;
  }
}

/** parseJSON reads an answer's body, or undefined for a body that is no JSON. */
function parseJSON(text: string): unknown {
  try {
    return JSON.parse(text);
  } catch {
    return undefined;
  }
}

/** member reads one member of a parsed JSON value, or undefined where the value has none. */
function member(value: unknown, name: string): unknown {
  return value !== null && typeof value === "object" && name in value
    ? Reflect.get(value, name)
    : undefined;
}

function stringMember(value: unknown, name: string): string | undefined {
  const found = member(value, name);
  return typeof found === "string" ? found : undefined;
}

/** canonical is JSON with every object's keys sorted, so that two equal inputs are equal bytes. */
function canonical(value: unknown): string {
  return `${JSON.stringify(sortKeys(value), null, 2)}\n`;
}

function sortKeys(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(sortKeys);
  if (value !== null && typeof value === "object") {
    const entries = Object.entries(value).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
    return Object.fromEntries(entries.map(([key, item]) => [key, sortKeys(item)]));
  }
  return value;
}

/** nowMicros is the wall clock in microseconds, the unit every recorded time of the recipe uses. */
function nowMicros(): number {
  return Math.round((performance.timeOrigin + performance.now()) * 1000);
}

function isoOf(micros: number): string {
  return new Date(Math.floor(micros / 1000)).toISOString();
}

function sha256(text: string): string {
  return createHash("sha256").update(text).digest("hex");
}

// --- inputs ---------------------------------------------------------------------------------------

/** Inputs are what a baseline run and a head run must share: the shell compares their bytes. */
interface Inputs {
  rates: Record<Kind, number>;
  concurrency: number;
  /**
   * The cold phase's length: the load that runs from the measured boot, on the cache the copy and
   * the first boot left.
   */
  cold_s: number;
  /** The measured window's load, after the cold phase. */
  duration_s: number;
  /** The cache state the window starts from and every step that warms it (CACHE_PREPARATION). */
  cache_preparation: typeof CACHE_PREPARATION;
  sample_interval_ms: number;
  /** The lock-wait phase that follows the load (LockPlan). */
  lock_waits: LockPlan;
  fixture_fingerprint: string;
  loadgen_sha256: string;
  stub_port: number;
  /** The digest of the stub embedder's -query-vectors file, which the fixture records. */
  query_vectors_sha256: string;
  /**
   * The digest of the drive recipe's own files (short-transactions.sh, .ts and lib-baseline.sh)
   * as this run read them. The fixture's own record (fixture.json, its fingerprint) names what
   * made the fixture; this names what drove the run.
   */
  recipe_sha256: string;
  /** The digest of R3's reading program, or "" for a run that reads no R3 log. */
  r3_reader_sha256: string;
  /**
   * The digests of the lock-wait phase's NATS server, Envoy listener and local identity issuer,
   * or "" where the run names none.
   */
  natsd_sha256: string;
  listener_sha256: string;
  oidc_issuer_sha256: string;
}

/**
 * The default rates, in requests per second: the HTTP side of the R1 groups (the edit route's
 * version insert, and the document versions the block index windows) beside the reads that load
 * the database as production's traffic does (search, search coverage and the Inbox). The caller
 * tunes them and every run records them.
 */
const DEFAULT_RATES: Record<Kind, number> = {
  edit: 2,
  upload: 0.2,
  search: 0.5,
  coverage: 0.2,
  inbox: 0.2,
  "inbox-read": 0.05,
  "inbox-dismiss": 0,
};

const DEFAULT_CONCURRENCY = 16;

/** The measured window's load length when the caller names none. */
const DEFAULT_DURATION_S = 720;

/** The shortest measured window the recipe runs: the verification asks for at least 10 minutes. */
const MIN_DURATION_S = 600;

/**
 * The cold phase's length when the caller names none: past the measured boot's first coverage
 * recount (20 s at the base on the fixture, 60 s at the head) and its first object pass, so the
 * boot's own work is read on the cold cache, and short enough that the base's second recount
 * (580 s after its first) falls in the measured window.
 */
const DEFAULT_COLD_S = 300;

/** The shortest and the longest cold phase the recipe runs. */
const MIN_COLD_S = 60;
const MAX_COLD_S = 3600;

/**
 * CACHE_PREPARATION is the recipe's cache preparation, which both arms run unchanged: the state
 * the window starts from and each prewarm it runs, with its mode and the blocks it selects. It
 * runs none: a fixture's embeddings_cosine is at least 2.58 times shared_buffers
 * (st_index_ratio), as production's is, and the measured window reads it under that pressure.
 */
const CACHE_PREPARATION = {
  cold_state:
    "PostgreSQL as the restore and postgres-start left it, never restarted after; the run's copy made from the fixture by create database with strategy file_copy; then the first boot's migrations, fills and preflight, and the measured boot",
  page_cache: "not controlled: neither read nor dropped",
  prewarms: [] as { relation: string; mode: string; blocks: string }[],
} as const;

/** The widest sampling interval: twice it stays within the 100 ms gap the analysis allows. */
const MAX_SAMPLE_INTERVAL_MS = 50;

/** The sampling interval when the caller names none: the widest. */
const DEFAULT_SAMPLE_INTERVAL_MS = MAX_SAMPLE_INTERVAL_MS;

/** The widest gap between two samples the analysis accepts, in microseconds. */
const MAX_GAP_US = 100_000;

/** R2's bound: a transaction seen open longer than this is a long transaction. */
const LONG_US = 5_000_000;

function parseRates(text: string | undefined): Record<Kind, number> {
  const rates = { ...DEFAULT_RATES };
  if (text === undefined) return rates;
  for (const part of text.split(",")) {
    const match = /^([a-z-]+)=([0-9]+(?:\.[0-9]+)?)$/.exec(part.trim());
    const kind = KINDS.find((known) => known === match?.[1]);
    if (match === null || kind === undefined) {
      throw new InputError(
        `--rate takes kind=requests_per_second pairs of the kinds ${KINDS.join(", ")}`
      );
    }
    const rate = Number(match[2]);
    if (!(rate >= 0 && rate <= 100)) throw new InputError(`--rate ${kind} must be 0 to 100`);
    rates[kind] = rate;
  }
  return rates;
}

async function runInputs(flags: Flags): Promise<number> {
  refuseUnknown(flags, [
    "--rate",
    "--concurrency",
    "--cold-s",
    "--duration-s",
    "--sample-interval-ms",
    "--fixture-fingerprint",
    "--loadgen-sha256",
    "--stub-port",
    "--query-vectors-sha256",
    "--recipe-sha256",
    "--r3-reader-sha256",
    "--natsd-sha256",
    "--listener-sha256",
    "--oidc-issuer-sha256",
  ]);
  const rates = parseRates(optional(flags, "--rate"));
  if (KINDS.every((kind) => rates[kind] === 0)) throw new InputError("every rate is 0");
  const concurrency = optional(flags, "--concurrency");
  const cold = optional(flags, "--cold-s");
  const duration = optional(flags, "--duration-s");
  const interval = optional(flags, "--sample-interval-ms");
  const digest = (flag: string): string => {
    const value = optional(flags, flag);
    return value === undefined ? "" : hex(value, flag, 64);
  };
  const inputs: Inputs = {
    rates,
    concurrency:
      concurrency === undefined
        ? DEFAULT_CONCURRENCY
        : integer(concurrency, "--concurrency", 1, 256),
    cold_s: cold === undefined ? DEFAULT_COLD_S : integer(cold, "--cold-s", MIN_COLD_S, MAX_COLD_S),
    cache_preparation: CACHE_PREPARATION,
    duration_s:
      duration === undefined
        ? DEFAULT_DURATION_S
        : integer(duration, "--duration-s", MIN_DURATION_S, 7200),
    sample_interval_ms:
      interval === undefined
        ? DEFAULT_SAMPLE_INTERVAL_MS
        : integer(interval, "--sample-interval-ms", 10, MAX_SAMPLE_INTERVAL_MS),
    lock_waits: LOCK_PLAN,
    fixture_fingerprint: hex(required(flags, "--fixture-fingerprint"), "--fixture-fingerprint", 64),
    loadgen_sha256: hex(required(flags, "--loadgen-sha256"), "--loadgen-sha256", 64),
    stub_port: integer(required(flags, "--stub-port"), "--stub-port", 1024, 65535),
    query_vectors_sha256: hex(
      required(flags, "--query-vectors-sha256"),
      "--query-vectors-sha256",
      64
    ),
    recipe_sha256: hex(required(flags, "--recipe-sha256"), "--recipe-sha256", 64),
    r3_reader_sha256: digest("--r3-reader-sha256"),
    natsd_sha256: digest("--natsd-sha256"),
    listener_sha256: digest("--listener-sha256"),
    oidc_issuer_sha256: digest("--oidc-issuer-sha256"),
  };
  process.stdout.write(canonical(inputs));
  return 0;
}

// --- the query vectors ----------------------------------------------------------------------------

/** The width of every vector Dispatch stores and the stub answers (embed.Dimension). */
const VECTOR_DIMENSION = 1536;

/**
 * runQueryVectors writes the stub embedder's -query-vectors file (loadtest/stubembed.go): a JSON
 * object that answers every search query of the fixture with one vector, the embedding of the row
 * the seed's report names as its query vector, read back from the fixture database as pgvector
 * prints it, and written as it was read. The stub otherwise hashes a query's text into a vector
 * near orthogonal to every seeded one, which no meaning arm of search ranks above its floor. The
 * vector is refused unless it is VECTOR_DIMENSION numbers that float32 holds, not every one zero,
 * the stub's own refusals, so a fixture never records a file its drives cannot serve. Meaning
 * search's cosine distance reads a vector's direction and not its length, so any length serves.
 * No refusal quotes a query, a number or a path.
 */
async function runQueryVectors(flags: Flags): Promise<number> {
  refuseUnknown(flags, ["--queries", "--vector", "--out"]);
  const read = (flag: string): string => {
    try {
      return readFileSync(required(flags, flag), "utf8");
    } catch (error) {
      if (error instanceof InputError) throw error;
      throw new InputError(`${flag} cannot be read`);
    }
  };
  const queries = read("--queries")
    .split("\n")
    .filter((line) => line !== "");
  if (queries.length === 0) throw new InputError("--queries names no query");
  const vector: unknown = parseJSON(read("--vector").trim());
  if (
    !Array.isArray(vector) ||
    vector.length !== VECTOR_DIMENSION ||
    !vector.every(
      (component) => typeof component === "number" && Number.isFinite(Math.fround(component))
    )
  ) {
    throw new InputError(`--vector holds no vector of ${VECTOR_DIMENSION} numbers`);
  }
  const numbers = vector as number[];
  if (!numbers.some((component) => Math.fround(component) !== 0)) {
    throw new InputError("--vector has every component zero");
  }
  const vectors: Record<string, number[]> = {};
  for (const query of queries) vectors[query] = numbers;
  writeFileSync(required(flags, "--out"), `${JSON.stringify(sortKeys(vectors))}\n`);
  return 0;
}

// --- the fixture's documents ----------------------------------------------------------------------

/** FixtureDoc is one editable document the fixture created through Dispatch's API. */
interface FixtureDoc {
  index: number;
  key: string;
  artifact_id: string;
  band: "ordinary" | "large";
  bytes: number;
  sha256: string;
  revision: number;
}

/** Fixture is the part of fixture.json that the load and the preflight read. */
interface Fixture {
  fingerprint: string;
  project: string;
  projects: string[];
  person: string;
  search_queries: string[];
  docs: FixtureDoc[];
}

/**
 * The size bands of a document's markdown: dispatch-seed's own bands for an ordinary version and
 * for the latest version of a large document (cmd/dispatch-seed/sizes.go, versionBandMin to
 * versionBandMax and largeBandMin to largeBandMax), which its spec took from production.
 */
const ORDINARY_BAND: [number, number] = [1 << 10, 20 << 10];
const LARGE_BAND: [number, number] = [100 << 10, 660 << 10];

/** The words the documents are written in: plain words of this repository's own subject. */
const VOCABULARY = (
  "dispatch issue document version window block embedding vector queue commit transaction " +
  "snapshot index search meaning keyword coverage inbox thread reply answer agent session " +
  "listener server process database statement lock advisory recount census graph node tuple " +
  "artifact edit upload revision token project priority status review merge release roll " +
  "migration schema table column row page cursor batch deadline bound budget timeout cancel " +
  "retry backoff pass tick object owed marked settle fill fold delta count class kind " +
  "model identity stub request response route handler client pool connection reader writer " +
  "author person owner assignee architect worker planner tester reviewer merger controller " +
  "proof check result evidence sample interval gap clock time length outcome path frame trace " +
  "log line export span edge start end open closed rollback cost load rate concurrency limit"
).split(" ");

/** mulberry32 is a small seeded generator: one fixed seed per document makes the same text. */
function mulberry32(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = state;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function words(random: () => number, count: number): string {
  const out: string[] = [];
  for (let index = 0; index < count; index++) {
    out.push(VOCABULARY[Math.floor(random() * VOCABULARY.length)] ?? "dispatch");
  }
  return out.join(" ");
}

/** revisionToken is the one line of a document an edit or an upload advances. Its full stop keeps
 *  revision 1's text from matching the start of revision 10's. */
function revisionToken(revision: number): string {
  return `Revision token r${revision}.`;
}

const REVISION_PATTERN = /Revision token r([0-9]+)\./;

/** A heading is context in every window below it (itemblocks/windows.go). Change each heading's
 *  first word without changing its length or any paragraph/table text. Existing paragraph
 *  window IDs therefore retain their vectors while their context hashes move, as in the window
 *  regression tests. Changing only the revision line moves just one window. */
export function changedWindowMarkdown(markdown: string): string {
  return markdown.replace(
    /^(#{1,6}[ \t]+)([A-Za-z]+[01]?)(?=[ \t]|$)/gm,
    (_heading, prefix: string, word: string) =>
      `${prefix}${word.slice(0, -1)}${word.endsWith("0") ? "1" : "0"}`
  );
}

/**
 * documentMarkdown is document index's markdown: a title, its revision token, then sections of
 * paragraphs with a table after every seventh paragraph, until the size drawn from its band.
 */
function documentMarkdown(index: number, band: "ordinary" | "large"): string {
  const random = mulberry32(0x5eed0000 + index);
  const [low, high] = band === "large" ? LARGE_BAND : ORDINARY_BAND;
  const target = low + Math.floor(random() * (high - low + 1));
  const parts = [`# Short transactions document ${index + 1}`, revisionToken(0)];
  let size = parts.join("\n\n").length;
  let paragraph = 0;
  let section = 0;
  while (size < target) {
    if (paragraph % 16 === 0) {
      section++;
      const heading = `## Part ${section}: ${words(random, 3)}`;
      parts.push(heading);
      size += heading.length + 2;
    }
    paragraph++;
    let block: string;
    if (paragraph % 8 === 0) {
      const rows = ["| Item | Owner | State | Note |", "| --- | --- | --- | --- |"];
      for (let row = 0; row < 6; row++) {
        rows.push(
          `| ${words(random, 2)} | ${words(random, 1)} | ${words(random, 1)} | ${words(random, 6)} |`
        );
      }
      block = rows.join("\n");
    } else {
      block = `${words(random, 60 + Math.floor(random() * 80))}.`;
    }
    parts.push(block);
    size += block.length + 2;
  }
  return `${parts.join("\n\n")}\n`;
}

/** The actor every write of the recipe names: an agent bearer's write carries its session. */
function actor(session: string): { kind: "session"; id: string } {
  return { kind: "session", id: session };
}

async function runDocs(flags: Flags): Promise<number> {
  refuseUnknown(flags, ["--url", "--token-env", "--project", "--count", "--large-every", "--out"]);
  const url = required(flags, "--url").replace(/\/+$/, "");
  const token = secretFrom(flags, "--token-env");
  const project = required(flags, "--project");
  const count = integer(required(flags, "--count"), "--count", 1, 2000);
  const largeEvery = integer(required(flags, "--large-every"), "--large-every", 1, 2000);
  const out = required(flags, "--out");
  const docs: FixtureDoc[] = [];
  for (let index = 0; index < count; index++) {
    const band = index % largeEvery === 0 ? "large" : "ordinary";
    const markdown = documentMarkdown(index, band);
    const answer = await call(
      url,
      "POST",
      "/api/v1/issues",
      { bearer: token },
      {
        project,
        title: `Short transactions document ${index + 1}`,
        spec: markdown,
        force: true,
        actor: actor("short-transactions-fixture"),
      }
    );
    if (answer.status !== 201 && answer.status !== 200) {
      console.error(
        `short-transactions docs: POST /api/v1/issues for document ${index + 1} answered ` +
          `${answer.status}: ${answer.error ?? answer.text.slice(0, 2000)}`
      );
      return 1;
    }
    const created = parseJSON(answer.text);
    const key = stringMember(created, "key");
    const artifactID = stringMember(created, "primary_artifact_id");
    if (!key || !artifactID) {
      console.error(
        `short-transactions docs: the create of document ${index + 1} named no key or document`
      );
      return 1;
    }
    const bytes = Buffer.byteLength(markdown);
    docs.push({
      index,
      key,
      artifact_id: artifactID,
      band,
      bytes,
      sha256: sha256(markdown),
      revision: 0,
    });
    console.log(`document ${index + 1}/${count}: ${key} ${band} ${bytes} bytes`);
  }
  writeFileSync(out, canonical({ project, docs }));
  return 0;
}

// --- HTTP -----------------------------------------------------------------------------------------

/** Who a request is sent as: the agent bearer, or the person the dev sign-in signed in. */
type Credential = { bearer: string } | { cookie: string };

/**
 * Answer is one request's outcome. startUs and endUs are the load's own clock before it sent the
 * request and once it had read the whole answer: the work the request asked of the server lies
 * within them, and neither is when the database ended any of it.
 */
interface Answer {
  status: number;
  text: string;
  error?: string;
  startUs: number;
  endUs: number;
}

/** The longest a request of the recipe waits for its answer before it records a timeout. */
const REQUEST_TIMEOUT_MS = 120_000;

async function call(
  url: string,
  method: string,
  path: string,
  credential: Credential,
  body?: unknown
): Promise<Answer> {
  const headers: Record<string, string> = { Accept: "application/json" };
  if ("bearer" in credential) {
    headers.Authorization = `Bearer ${credential.bearer}`;
  } else {
    headers.Cookie = credential.cookie;
    // A cookie write must carry the server's own origin (enforceCookieOrigin).
    headers.Origin = url;
  }
  const multipart = body instanceof FormData;
  if (body !== undefined && !multipart) headers["Content-Type"] = "application/json";
  const startUs = nowMicros();
  try {
    const response = await fetch(url + path, {
      method,
      headers,
      body: body === undefined ? undefined : multipart ? body : JSON.stringify(body),
      signal: AbortSignal.timeout(REQUEST_TIMEOUT_MS),
      redirect: "manual",
    });
    const text = await response.text();
    return { status: response.status, text, startUs, endUs: nowMicros() };
  } catch (error) {
    return { status: 0, text: "", error: messageOf(error), startUs, endUs: nowMicros() };
  }
}

/** signIn signs person in at the dev sign-in route the harness mounts and answers the cookie. */
async function signIn(url: string, person: string): Promise<string> {
  const response = await fetch(`${url}/auth/_dev/signin?login=${encodeURIComponent(person)}`, {
    redirect: "manual",
    signal: AbortSignal.timeout(REQUEST_TIMEOUT_MS),
  });
  await response.text();
  const cookie = response.headers
    .getSetCookie()
    .map((line) => line.split(";")[0] ?? "")
    .find((pair) => pair.startsWith("dsession="));
  if (response.status !== 302 || cookie === undefined) {
    throw new Error(
      `the dev sign-in of ${person} answered ${response.status} with no session cookie`
    );
  }
  return cookie;
}

/** responseSummary is what a record keeps of a 2xx answer beside its body: its shape. */
function responseSummary(kind: string, answer: Answer): Record<string, unknown> {
  const parsed = parseJSON(answer.text);
  if (parsed === undefined) return { bytes: answer.text.length };
  if (kind === "search") {
    const results = member(parsed, "results");
    return {
      results: Array.isArray(results) ? results.length : null,
      total: member(parsed, "total") ?? null,
      reachable: member(parsed, "reachable") ?? null,
      took_ms: member(parsed, "took_ms") ?? null,
      degraded: stringMember(parsed, "degraded") ?? "",
    };
  }
  if (Array.isArray(parsed)) return { items: parsed.length };
  if (parsed !== null && typeof parsed === "object") return { keys: Object.keys(parsed).sort() };
  return { bytes: answer.text.length };
}

// --- preflight ------------------------------------------------------------------------------------

/**
 * The tries the preflight gives its search. A freshly booted fixture reads its vectors from a cold
 * cache, where the meaning statement can run out its bound (the server's 15 s statement timeout)
 * and the server answers 503 SEARCH_TIMEOUT; a try after it reads what that one cached.
 */
const SEARCH_PREFLIGHT_TRIES = 3;

/** SearchTry is one answer of the preflight's search: its status, error code and length. */
interface SearchTry {
  status: number;
  code: string;
  elapsed_ms: number;
}

/** SearchVerdict is what searchPreflightVerdict answers of the preflight's search. */
type SearchVerdict = "ok" | "again" | "slow" | "failed";

/**
 * searchPreflightVerdict judges the preflight's search by its tries so far: `ok` once one answered
 * 200; `again` while every try answered 503 SEARCH_TIMEOUT, its meaning statement ended by its
 * bound, and tries are left; `slow` once all `limit` tries did, which the preflight records as a
 * note and fails nothing on, since the bound of a meaning search is a census path's and the same
 * for every build; `failed` on any other answer, a server that does not serve the search.
 */
function searchPreflightVerdict(tries: SearchTry[], limit: number): SearchVerdict {
  if (tries.some((tried) => tried.status === 200)) return "ok";
  if (!tries.every((tried) => tried.status === 503 && tried.code === "SEARCH_TIMEOUT")) {
    return "failed";
  }
  return tries.length < limit ? "again" : "slow";
}

/**
 * searchLogLines is what the server's log says of the preflight's searches: each request line of
 * GET /api/v1/search and each meaning or keyword statement the search ended, at most `most`.
 */
function searchLogLines(log: string, most: number): string[] {
  return log
    .split("\n")
    .filter(
      (line) =>
        line.includes("route=/api/v1/search ") ||
        line.includes('msg="dispatch search: meaning statement ended"') ||
        line.includes('msg="dispatch search: keyword statement ended"')
    )
    .slice(-most);
}

/**
 * PreflightCheck is one check of preflight.json: what it asked, its answer's status, whether it
 * holds, and for the search its tries and, where it was judged slow, the note the analysis carries
 * and the server's log lines of it.
 */
interface PreflightCheck {
  name: string;
  status: number;
  ok: boolean;
  detail: string;
  note?: string;
  tries?: SearchTry[];
  log_lines?: string[];
}

async function runPreflight(flags: Flags): Promise<number> {
  refuseUnknown(flags, ["--url", "--token-env", "--fixture", "--commit", "--out", "--server-log"]);
  const url = required(flags, "--url").replace(/\/+$/, "");
  const bearer = { bearer: secretFrom(flags, "--token-env") };
  const fixture = readJSON<Fixture>(required(flags, "--fixture"));
  const commit = hex(required(flags, "--commit"), "--commit", 40);
  const out = required(flags, "--out");
  const serverLog = optional(flags, "--server-log");
  const checks: PreflightCheck[] = [];

  const health = await call(url, "GET", "/healthz", bearer);
  const served = stringMember(parseJSON(health.text), "commit") ?? "";
  checks.push({
    name: "healthz commit",
    status: health.status,
    ok: health.status === 200 && served === commit,
    detail: served === "" ? "no commit: build the server stamped (-X main.buildCommit)" : served,
  });
  const person = { cookie: await signIn(url, fixture.person) };
  const query = fixture.search_queries[0] ?? "";
  // The search, tried again while its meaning statement runs out its bound (searchPreflightVerdict).
  const tries: SearchTry[] = [];
  let searched: Answer;
  let verdict: SearchVerdict;
  do {
    searched = await call(
      url,
      "GET",
      `/api/v1/search?q=${encodeURIComponent(query)}&limit=20`,
      bearer
    );
    tries.push({
      status: searched.status,
      code: stringMember(parseJSON(searched.text), "code") ?? "",
      elapsed_ms: Math.round((searched.endUs - searched.startUs) / 1000),
    });
    verdict = searchPreflightVerdict(tries, SEARCH_PREFLIGHT_TRIES);
  } while (verdict === "again");
  const search: PreflightCheck = {
    name: "search",
    status: searched.status,
    ok: verdict !== "failed",
    detail: JSON.stringify(responseSummary("search", searched)),
    tries,
  };
  if (verdict === "slow") {
    search.note = `the preflight's search answered 503 SEARCH_TIMEOUT at each of its ${tries.length} tries (${tries.map((tried) => `${tried.elapsed_ms} ms`).join(", ")}): the meaning statement ran out its bound on this fixture's cache, which the load's searches meet too`;
    const log = serverLog === undefined ? undefined : readIfPresent(serverLog);
    search.log_lines = log === undefined ? [] : searchLogLines(log, 4 * tries.length);
  }
  checks.push(search);
  const reads: [string, string, Credential][] = [
    ["coverage", "/api/v1/search/coverage", bearer],
    ["inbox", "/api/v1/inbox?assignee=me", person],
  ];
  for (const [name, path, credential] of reads) {
    const answer = await call(url, "GET", path, credential);
    checks.push({
      name,
      status: answer.status,
      ok: answer.status === 200,
      detail: JSON.stringify(responseSummary(name, answer)),
    });
  }
  for (const doc of [fixture.docs[0], fixture.docs[fixture.docs.length - 1]]) {
    if (doc === undefined) continue;
    const answer = await call(url, "GET", `/api/v1/artifacts/${doc.artifact_id}/text`, bearer);
    const match = REVISION_PATTERN.exec(stringMember(parseJSON(answer.text), "markdown") ?? "");
    const revision = match === null ? -1 : Number(match[1]);
    checks.push({
      name: `text of ${doc.key}`,
      status: answer.status,
      ok: answer.status === 200 && revision === doc.revision,
      detail: `revision token r${revision}, the fixture's r${doc.revision}`,
    });
  }
  writeFileSync(out, canonical({ url, commit, served_commit: served, checks }));
  for (const check of checks) {
    console.log(
      `${check.ok ? "ok  " : "FAIL"} ${check.name}: ${check.status} ${check.detail}${check.note === undefined ? "" : ` (note: ${check.note})`}`
    );
  }
  return checks.every((check) => check.ok) ? 0 : 1;
}

// --- the first boot's fills -----------------------------------------------------------------------

/**
 * FILL_LEASES are the leased fill passes every server of the comparison starts at its boot, each
 * a duty.Exclusive lease named in the same file at the base, 605c67fb, and at the head:
 * embeddings-project-key-fill (api/embedding_project_key_fill.go:21), search-items-fill
 * (api/search_items.go:68) and text-tree-fill (texttreefill/texttreefill.go:60). Each pass
 * writes one of duty's lines when it ends: "leased pass ran" (duty/exclusive.go:431), "leased
 * pass skipped" with the period it found served (exclusive.go:390), or, where the process's
 * shutdown ended it, "leased pass cut short by shutdown" (exclusive.go:416), which leaves its
 * period unserved for the next boot to run whole. The first boot of a drive serves until each has
 * run or found its period served, so the measured boot owes none of them: the head's text-tree
 * fill reads every stored text again at its display parser version, and a first boot stopped in
 * the middle of it hands the whole pass to the measured window.
 */
const FILL_LEASES = ["embeddings-project-key-fill", "search-items-fill", "text-tree-fill"];

/** FillLine is duty's line that ended one fill lease's pass, with its time. */
interface FillLine {
  lease: string;
  outcome: "ran" | "period served";
  at: string;
  line: string;
}

/**
 * fillsSettled reads a server's log for the fill leases' lines (FILL_LEASES): each lease's first
 * line of a pass that ran or of a period found served, and every lease cut short. A skip with no
 * period is a lease another process held, whose pass is not this one's, and settles nothing.
 */
export function fillsSettled(log: string): { settled: FillLine[]; cut: string[] } {
  const settled: FillLine[] = [];
  const cut: string[] = [];
  for (const line of log.split("\n")) {
    const match =
      /msg="dispatch duty: leased pass (ran|skipped|cut short by shutdown; its period is left unserved)" lease=(\S+)(.*)$/.exec(
        line
      );
    const lease = match?.[2] ?? "";
    if (match === null || !FILL_LEASES.includes(lease)) continue;
    if (match[1]?.startsWith("cut short")) {
      if (!cut.includes(lease)) cut.push(lease);
      continue;
    }
    const served = match[1] === "ran" || / period=\S+/.test(match[3] ?? "");
    if (!served || settled.some((entry) => entry.lease === lease)) continue;
    settled.push({
      lease,
      outcome: match[1] === "ran" ? "ran" : "period served",
      at: /^time=(\S+)/.exec(line)?.[1] ?? "",
      line,
    });
  }
  return { settled, cut };
}

/**
 * runFills keeps the drive's first boot serving until every fill lease's pass has run there
 * (fillsSettled), reading its log each second, for at most --limit-s seconds. It writes what it
 * found and its verdict to --out and exits 0 once every one has, and 1, naming the leases, on a
 * pass cut short, on the server's exit (--pid) or at the bound.
 */
async function runFills(flags: Flags): Promise<number> {
  refuseUnknown(flags, ["--log", "--pid", "--limit-s", "--out"]);
  const log = required(flags, "--log");
  const pid = integer(required(flags, "--pid"), "--pid", 1, 2 ** 31 - 1);
  const limitS = integer(required(flags, "--limit-s"), "--limit-s", 1, 86_400);
  const out = required(flags, "--out");
  const startedUs = nowMicros();
  const deadline = performance.now() + limitS * 1000;
  const alive = () => {
    try {
      process.kill(pid, 0);
      return true;
    } catch {
      return false;
    }
  };
  for (;;) {
    const { settled, cut } = fillsSettled(readIfPresent(log) ?? "");
    const owed = FILL_LEASES.filter((lease) => !settled.some((entry) => entry.lease === lease));
    let reason: string | null = null;
    if (cut.length > 0) {
      reason = `the first boot cut short the pass of ${cut.join(", ")}`;
    } else if (owed.length > 0 && !alive()) {
      reason = `the server exited before the pass of ${owed.join(", ")} ran`;
    } else if (owed.length > 0 && performance.now() >= deadline) {
      reason = `the pass of ${owed.join(", ")} had not run within the ${limitS} s bound`;
    }
    if (reason !== null || owed.length === 0) {
      const endedUs = nowMicros();
      writeFileSync(
        out,
        canonical({
          leases: FILL_LEASES,
          limit_s: limitS,
          started_us: startedUs,
          ended_us: endedUs,
          waited_s: (endedUs - startedUs) / 1e6,
          settled,
          owed,
          cut,
          verdict: reason === null ? "every fill pass ran" : reason,
        })
      );
      console.log(
        reason === null
          ? `fills: ${settled.map((entry) => `${entry.lease} ${entry.outcome} at ${entry.at}`).join("; ")}`
          : `fills: ${reason}`
      );
      return reason === null ? 0 : 1;
    }
    await Bun.sleep(1000);
  }
}

// --- sample ---------------------------------------------------------------------------------------

/** Conninfo is what the recipe reads of a libpq keyword/value connection string. */
interface Conninfo {
  host: string;
  port: number;
  user: string;
  password?: string;
  dbname: string;
}

/**
 * parseConninfo reads the keyword/value string scripts/e2e/lib/loopback-dsn.py rebuilds
 * (`dbname='…' host='…' …`, each value in single quotes with `\'` and `\\` escaped). It refuses a
 * keyword it does not know rather than connect with less than the string says.
 */
function parseConninfo(text: string): Conninfo {
  const values = new Map<string, string>();
  let end = 0;
  for (const match of text.matchAll(/\s*([a-z_]+)\s*=\s*(?:'((?:[^'\\]|\\.)*)'|([^\s']+))/g)) {
    if (match.index !== end) throw new InputError("the connection string cannot be read");
    const quoted = match[2];
    values.set(
      match[1] ?? "",
      quoted !== undefined ? quoted.replace(/\\(.)/g, "$1") : (match[3] ?? "")
    );
    end = match.index + match[0].length;
  }
  if (text.slice(end).trim() !== "") throw new InputError("the connection string cannot be read");
  for (const key of values.keys()) {
    if (!["host", "port", "user", "password", "dbname", "sslmode"].includes(key)) {
      throw new InputError(`the connection string sets ${key}, which this sampler does not read`);
    }
  }
  const sslmode = values.get("sslmode");
  if (sslmode !== undefined && !["disable", "allow", "prefer"].includes(sslmode)) {
    throw new InputError(
      "the connection string asks for TLS, which a loopback server does not use"
    );
  }
  const host = values.get("host");
  const dbname = values.get("dbname");
  const user = values.get("user");
  if (!host || !dbname || !user) {
    throw new InputError("the connection string must name host, dbname and user");
  }
  return {
    host,
    port: Number(values.get("port") ?? "5432"),
    user,
    password: values.get("password"),
    dbname,
  };
}

/** Dispatch's migration runner's advisory key (store.migrationLockKey, 8150001 in the baseline build, 605c67fb, too). */
const MIGRATION_LOCK_KEY = 8150001;

/**
 * SAMPLE_QUERY reads, at one clock_timestamp(), every backend of the sampler's own database that
 * holds its own virtual transaction id's lock, or reports a transaction open (xact_start set,
 * read-only ones included), and every `listen` session whatever its state, so the analysis can
 * tell a listener's notification transaction from the server's own. The sampler leaves out itself
 * alone.
 *
 * A transaction is known by its backend (pid and backend_start, so a pid the kernel gives again is
 * another backend) and by its virtual transaction id, vxid: the lock every transaction holds on
 * its own id from its start to its end, read from pg_locks. pid and xact_start do not name one
 * transaction: xact_start is the statement start of the transaction's first statement, and every
 * transaction one simple-protocol message runs shares the message's. pg_locks and
 * pg_stat_activity are each read once a sample, in this statement, at two instants apart, so at a
 * transaction's boundary a row can pair one transaction's activity with its neighbour's vxid. A
 * row's vxid, which pg_locks gives whole, is what says which transaction was open at that
 * sample's read of the locks. Since every holder of a vxid lock is a row, a backend's row without
 * a vxid, or no row of the backend at all, says it held no transaction at that read. Both reads
 * come after the sample's t_us and before the next sample's, since the sampler runs one statement
 * at a time on one connection; the analysis's bounds rest on that. migration_lock marks the
 * backend that holds the migration runner's advisory key in the same read. A sample with no such
 * backend is one row whose pid is null, so every sample carries its time.
 *
 * The key is its one parameter ($1, MIGRATION_LOCK_KEY), and that is what keeps each sample cheap:
 * Bun's SQL sends a statement with parameters as a prepared statement it parses once per
 * connection, where one with none is parsed and planned again at every call (runSample says what
 * that cost the samples' spacing).
 */
const SAMPLE_QUERY = `
select (extract(epoch from s.t) * 1000000)::float8 as t_us,
       a.pid, a.backend_type, a.application_name, a.usename, a.client_addr, a.client_port, a.state,
       a.xact_start_us, a.query_start_us, a.state_change_us, a.backend_start_us, a.vxid,
       a.wait_event_type, a.wait_event, a.backend_xid, a.backend_xmin, a.query_id, a.query,
       a.migration_lock
from (select clock_timestamp() as t) s
left join lateral (
  with locks as materialized (
    select l.pid, l.locktype, l.virtualxid from pg_locks l
    where l.granted
      and ((l.locktype = 'advisory'
            and l.database = (select oid from pg_database where datname = current_database())
            and l.classid = 0 and l.objid = $1::int8::oid and l.objsubid = 1)
           or (l.locktype = 'virtualxid' and l.mode = 'ExclusiveLock'))
  )
  select x.pid,
         coalesce(x.backend_type, '') as backend_type,
         coalesce(x.application_name, '') as application_name,
         coalesce(x.usename::text, '') as usename,
         coalesce(host(x.client_addr), '') as client_addr,
         coalesce(x.client_port, 0) as client_port,
         coalesce(x.state, '') as state,
         (extract(epoch from x.xact_start) * 1000000)::float8 as xact_start_us,
         (extract(epoch from x.query_start) * 1000000)::float8 as query_start_us,
         (extract(epoch from x.state_change) * 1000000)::float8 as state_change_us,
         (extract(epoch from x.backend_start) * 1000000)::float8 as backend_start_us,
         coalesce((select k.virtualxid from locks k where k.locktype = 'virtualxid' and k.pid = x.pid
                   limit 1), '') as vxid,
         coalesce(x.wait_event_type, '') as wait_event_type,
         coalesce(x.wait_event, '') as wait_event,
         coalesce(x.backend_xid::text, '') as backend_xid,
         coalesce(x.backend_xmin::text, '') as backend_xmin,
         coalesce(x.query_id::text, '') as query_id,
         coalesce(x.query, '') as query,
         x.pid in (select k.pid from locks k where k.locktype = 'advisory') as migration_lock
  from pg_stat_activity x
  where x.datname = current_database() and x.pid <> pg_backend_pid()
    and (x.xact_start is not null or x.query ilike 'listen %'
         or x.pid in (select k.pid from locks k where k.locktype = 'virtualxid'))
) a on true`;

/**
 * The samples file's version, which the analysis refuses any other of: its rows hold a vxid, and
 * every backend that holds one is a row.
 */
const SAMPLE_VERSION = 3;

/** The columns of a sample row, in order; the query text is a line of its own (type "text"). */
const SAMPLE_COLUMNS = [
  "pid",
  "backend_type",
  "application_name",
  "usename",
  "client_addr",
  "client_port",
  "state",
  "xact_start_us",
  "query_start_us",
  "state_change_us",
  "backend_start_us",
  "vxid",
  "wait_event_type",
  "wait_event",
  "backend_xid",
  "backend_xmin",
  "query_id",
  "migration_lock",
  "cpu_ticks",
] as const;

interface SampleRow {
  t_us: number;
  pid: number | null;
  backend_type: string;
  application_name: string;
  usename: string;
  client_addr: string;
  client_port: number;
  state: string;
  xact_start_us: number | null;
  query_start_us: number | null;
  state_change_us: number | null;
  backend_start_us: number | null;
  vxid: string;
  wait_event_type: string;
  wait_event: string;
  backend_xid: string;
  backend_xmin: string;
  query_id: string;
  query: string;
  migration_lock: boolean;
  cpu_ticks: number | null;
}

/**
 * cpuTicks reads the user and system CPU ticks of backend pid from /proc/<pid>/stat, the one real
 * source of a backend's CPU: it is there when Postgres runs in the sampler's own process
 * namespace, as the recipe's own cluster does. A process whose name is not postgres is another
 * namespace's pid, and its CPU is unknown (null), never someone else's.
 */
function cpuTicks(pid: number): number | null {
  let stat: string;
  try {
    stat = readFileSync(`/proc/${pid}/stat`, "utf8");
  } catch {
    return null;
  }
  const open = stat.indexOf("(");
  const close = stat.lastIndexOf(")");
  if (open < 0 || close < open || stat.slice(open + 1, close) !== "postgres") return null;
  // After the name: state is field 3; utime and stime are fields 14 and 15.
  const fields = stat.slice(close + 2).split(" ");
  const user = Number(fields[11]);
  const system = Number(fields[12]);
  return Number.isFinite(user) && Number.isFinite(system) ? user + system : null;
}

/** clockTicks is the kernel's ticks a second (getconf CLK_TCK), which cpu_ticks counts in. */
function clockTicks(): number | null {
  const answer = Bun.spawnSync(["getconf", "CLK_TCK"]);
  const ticks = Number(answer.stdout.toString().trim());
  return answer.exitCode === 0 && Number.isInteger(ticks) && ticks > 0 ? ticks : null;
}

/** GzipLines writes one JSON value a line into a gzip file, waiting whenever the stream is full. */
class GzipLines {
  private readonly gzip: Gzip;
  private readonly finished: Promise<void>;

  constructor(path: string) {
    this.gzip = createGzip();
    const file = createWriteStream(path);
    this.gzip.pipe(file);
    const { promise, resolve, reject } = Promise.withResolvers<void>();
    file.on("finish", () => resolve());
    file.on("error", reject);
    this.gzip.on("error", reject);
    this.finished = promise;
  }

  async write(value: unknown): Promise<void> {
    if (!this.gzip.write(`${JSON.stringify(value)}\n`)) {
      const { promise, resolve } = Promise.withResolvers<void>();
      this.gzip.once("drain", () => resolve());
      await promise;
    }
  }

  async close(): Promise<void> {
    this.gzip.end();
    await this.finished;
  }
}

/** Serialization, compression and output backpressure must not delay the next activity read.
 *  The sampler posts immutable records to a separate JS heap. A bounded pending-byte estimate
 *  refuses a writer that cannot keep up rather than dropping records or accepting a wider gap. */
export class SampleOutput {
  private readonly worker: Worker;
  private readonly pending = new Map<number, number>();
  private readonly finished: Promise<void>;
  private next = 0;
  private pendingBytes = 0;
  private failure: Error | undefined;
  private closing = false;
  private closed = false;
  peakPendingBytes = 0;

  constructor(path: string, private readonly capacity = 32 << 20) {
    const done = Promise.withResolvers<void>();
    this.finished = done.promise;
    // A worker error is also raised by the next write/close; retain it without an unhandled
    // rejection while the sampling connection is answering its current read.
    void this.finished.catch(() => undefined);
    const fail = (error: Error) => {
      this.failure ??= error;
      done.reject(error);
    };
    this.worker = new Worker(new URL(import.meta.url), {
      workerData: { mode: "sample-output", path },
      name: "short-transactions-gzip",
    });
    this.worker.on("message", (message: { id?: number; error?: string; closed?: boolean }) => {
      if (message.id !== undefined) {
        this.pendingBytes -= this.pending.get(message.id) ?? 0;
        this.pending.delete(message.id);
      }
      if (message.error !== undefined) fail(new Error(message.error));
      if (message.closed === true) {
        this.closed = true;
        done.resolve();
      }
    });
    this.worker.on("error", fail);
    this.worker.on("exit", (code) => {
      if (!this.closed) fail(new Error(`the sample writer exited ${code} before closing its gzip file`));
    });
  }

  async write(value: unknown): Promise<void> {
    if (this.failure !== undefined) throw this.failure;
    if (this.closing) throw new Error("the sample writer is already closing");
    const query = member(value, "query");
    const rows = member(value, "rows");
    // Three UTF-8 bytes per UTF-16 code unit bounds a query; sample rows contain only the
    // short pg_stat_activity fields, not query text, which has its separate record.
    const bytes = typeof query === "string" ? query.length * 3 + 1024
      : Array.isArray(rows) ? rows.length * 1024 + 4096 : 4096;
    if (this.pendingBytes + bytes > this.capacity) {
      throw new Error(`the sample writer exceeded its ${this.capacity}-byte queue; no sample was discarded`);
    }
    const id = this.next++;
    this.pending.set(id, bytes);
    this.pendingBytes += bytes;
    this.peakPendingBytes = Math.max(this.peakPendingBytes, this.pendingBytes);
    this.worker.postMessage({ kind: "line", id, value });
  }

  async close(): Promise<void> {
    if (!this.closing) {
      this.closing = true;
      this.worker.postMessage({ kind: "close" });
    }
    await this.finished;
  }
}

async function runSampleOutputWorker(path: string): Promise<void> {
  const port = parentPort;
  if (port === null) throw new Error("the sample writer has no parent channel");
  const lines = new GzipLines(path);
  const done = Promise.withResolvers<void>();
  let writes = Promise.resolve();
  let failed = false;
  port.on("message", (message: { kind: "line" | "close"; id?: number; value?: unknown }) => {
    writes = writes.then(async () => {
      if (failed) return;
      try {
        if (message.kind === "line") {
          await lines.write(message.value);
          port.postMessage({ id: message.id });
        } else {
          await lines.close();
          port.postMessage({ closed: true });
          port.close();
          done.resolve();
        }
      } catch (error) {
        failed = true;
        port.postMessage({ error: `writing activity samples: ${messageOf(error)}` });
        port.close();
        done.reject(error);
      }
    });
  });
  await done.promise;
}

/**
 * backendKey names one moment of one backend - a statement by its query_start, a transaction's
 * start by its xact_start - by the backend's pid and backend_start, so a pid the kernel gives
 * again is another backend. The sampler keys each statement's text line by it and the analysis
 * reads them back by it.
 */
function backendKey(pid: number, backendStartUs: unknown, atUs: unknown): string {
  const time = (value: unknown) => (typeof value === "number" ? String(value) : "none");
  return `${pid}:${time(backendStartUs)}:${time(atUs)}`;
}

/**
 * runSample takes a sample every --interval-ms on one connection, and keeps each sample's work
 * small, because its spacing is what bounds every transaction the analysis judges (MAX_GAP_US).
 *
 * A drive's Job holds four CPUs for Dispatch, PostgreSQL, the load, the stub and this sampler,
 * and the samples spread apart with the work on them: in the smoke drives a minute's widest gap
 * was 93 to 193 ms under the load and the coverage recount's parallel scans, and 52 to 58 ms on
 * most minutes after the load, with the same sampler. A sample needs CPU twice,
 * here and in its backend, and the scheduler gives a thread that wakes after a sleep only its
 * share against every runnable thread: the more CPU one sample asks for, the more slices of the
 * others it waits behind. So the statement is prepared once (SAMPLE_QUERY's parameter) and planned
 * once, generic (plan_cache_mode), rather than parsed and planned at every sample: on an idle
 * PostgreSQL 18 its planning was 2.0 ms of its 4.3 ms in the backend, and its round trip fell
 * from 5.95 to 3.35 ms and this process's CPU a sample from 250 to 125 µs. Writing the samples
 * out is a worker's (SampleOutput), never this loop's. Each sample also records how late it was
 * sent against its schedule (late_ms) and how long its statement took to answer (query_ms), so a
 * wide gap shows which side of the connection it waited on.
 */
async function runSample(flags: Flags): Promise<number> {
  refuseUnknown(flags, ["--database-env", "--interval-ms", "--out", "--ready"]);
  const conninfo = parseConninfo(secretFrom(flags, "--database-env"));
  const intervalMs = integer(
    required(flags, "--interval-ms"),
    "--interval-ms",
    10,
    MAX_SAMPLE_INTERVAL_MS
  );
  const out = required(flags, "--out");
  const ready = required(flags, "--ready");
  const sql = connect(conninfo);
  await sql`select set_config('plan_cache_mode', 'force_generic_plan', false)`;
  let stopping = false;
  const stop = () => {
    stopping = true;
  };
  process.on("SIGTERM", stop);
  process.on("SIGINT", stop);
  const ticks = clockTicks();
  const lines = new SampleOutput(out);
  await lines.write({
    type: "header",
    version: SAMPLE_VERSION,
    database: conninfo.dbname,
    interval_ms: intervalMs,
    columns: SAMPLE_COLUMNS,
    clock_ticks: ticks,
    cpu_source:
      ticks === null
        ? "unknown: getconf CLK_TCK answered nothing"
        : "/proc/<pid>/stat utime+stime of a process named postgres; null where none is",
    started_us: nowMicros(),
  });
  const texts = new Map<number, { key: string; query: string; sample: number }>();
  let samples = 0;
  let errors = 0;
  let firstUs = 0;
  let lastUs = 0;
  let maxGapUs = 0;
  let maxQueryMs = 0;
  let maxPrepareMs = 0;
  // The widest gap's two sides, from the sample that ended it.
  let widest: { late_ms: number; query_ms: number } | null = null;
  let next = performance.now();
  while (!stopping) {
    try {
      const sent = performance.now();
      const lateMs = Math.max(0, sent - next);
      const rows: SampleRow[] = await sql.unsafe(SAMPLE_QUERY, [MIGRATION_LOCK_KEY]);
      const answered = performance.now();
      const queryMs = answered - sent;
      maxQueryMs = Math.max(maxQueryMs, queryMs);
      const tUs = Math.round(rows[0]?.t_us ?? nowMicros());
      const sampleRows: unknown[][] = [];
      for (const row of rows) {
        if (row.pid === null) continue;
        const key = backendKey(row.pid, row.backend_start_us, row.query_start_us);
        const previous = texts.get(row.pid);
        if (previous?.key !== key || previous.query !== row.query) {
          texts.set(row.pid, { key, query: row.query, sample: samples });
          await lines.write({
            type: "text",
            key,
            pid: row.pid,
            backend_start_us: row.backend_start_us,
            query_start_us: row.query_start_us,
            query: row.query,
          });
        }
        const kept = texts.get(row.pid);
        if (kept !== undefined) kept.sample = samples;
        row.cpu_ticks = ticks === null ? null : cpuTicks(row.pid);
        sampleRows.push(SAMPLE_COLUMNS.map((column) => row[column]));
      }
      for (const [pid, text] of texts) {
        if (text.sample !== samples) texts.delete(pid);
      }
      await lines.write({
        type: "sample",
        t_us: tUs,
        late_ms: Math.round(lateMs * 1000) / 1000,
        query_ms: Math.round(queryMs * 1000) / 1000,
        rows: sampleRows,
      });
      maxPrepareMs = Math.max(maxPrepareMs, performance.now() - answered);
      if (samples === 0) {
        firstUs = tUs;
        writeFileSync(ready, `${tUs}\n`);
      } else if (tUs - lastUs > maxGapUs) {
        maxGapUs = tUs - lastUs;
        widest = { late_ms: lateMs, query_ms: queryMs };
      }
      lastUs = tUs;
      samples++;
    } catch (error) {
      errors++;
      await lines.write({ type: "error", t_us: nowMicros(), message: messageOf(error) });
    }
    next += intervalMs;
    const wait = next - performance.now();
    if (wait > 0) {
      await Bun.sleep(wait);
    } else {
      next = performance.now();
    }
  }
  await lines.write({ type: "end", t_us: nowMicros(), samples, errors });
  await lines.close();
  await sql.close();
  writeFileSync(
    `${out}.summary.json`,
    canonical({
      samples,
      errors,
      first_us: firstUs,
      last_us: lastUs,
      max_gap_us: maxGapUs,
      interval_ms: intervalMs,
      max_query_ms: maxQueryMs,
      max_prepare_ms: maxPrepareMs,
      max_gap_ended_by: widest,
      writer_peak_pending_bytes: lines.peakPendingBytes,
    })
  );
  return samples > 0 ? 0 : 1;
}

// --- load -----------------------------------------------------------------------------------------

/** RequestRecord is one request the load sent, kept whole for the evidence. */
interface RequestRecord {
  kind: Kind | "upload-read" | "resync";
  index: number;
  target?: string;
  scheduled_us: number;
  sent_us: number;
  end_us: number;
  status: number;
  code?: string;
  bytes: number;
  error?: string;
  body?: string;
  summary?: Record<string, unknown>;
}

/** The most of an error body a record keeps; `bytes` holds the whole length. */
const ERROR_BODY_LIMIT = 65_536;

/** The most of a search answer a record keeps: every search answer is kept, outcome and all. */
const SEARCH_BODY_LIMIT = 1 << 20;

/** Semaphore holds the load to its concurrency: a request waits for a slot, in arrival order. */
class Semaphore {
  private free: number;
  private readonly waiting: (() => void)[] = [];

  constructor(size: number) {
    this.free = size;
  }

  async acquire(): Promise<void> {
    if (this.free > 0) {
      this.free--;
      return;
    }
    const { promise, resolve } = Promise.withResolvers<void>();
    this.waiting.push(resolve);
    await promise;
  }

  release(): void {
    const next = this.waiting.shift();
    if (next !== undefined) {
      next();
    } else {
      this.free++;
    }
  }
}

/** DocState is one editable document's known revision, behind a chain its writes share. */
interface DocState {
  doc: FixtureDoc;
  revision: number;
  chain: Promise<void>;
}

/** KindTally is what the summary keeps of one kind's requests. */
interface KindTally {
  sent: number;
  ok: number;
  transport: number;
  statuses: Record<string, number>;
  codes: Record<string, number>;
  degraded: Record<string, number>;
  latencies: number[];
  lateness: number[];
}

/**
 * LoadPhase is which of a drive's two loads runs: the cold phase, for inputs.cold_s from the
 * measured boot, or the measured window, for inputs.duration_s after it. The two send the same
 * kinds at the same rates and concurrency.
 */
type LoadPhase = "cold" | "measured";

async function runLoad(flags: Flags): Promise<number> {
  refuseUnknown(flags, [
    "--url",
    "--token-env",
    "--inputs",
    "--fixture",
    "--phase",
    "--out",
    "--revisions",
  ]);
  const url = required(flags, "--url").replace(/\/+$/, "");
  const bearer = { bearer: secretFrom(flags, "--token-env") };
  const inputs = readJSON<Inputs>(required(flags, "--inputs"));
  const fixture = readJSON<Fixture>(required(flags, "--fixture"));
  const out = required(flags, "--out").replace(/\/+$/, "");
  const phaseFlag = required(flags, "--phase");
  if (phaseFlag !== "cold" && phaseFlag !== "measured") {
    throw new InputError("--phase must be cold or measured");
  }
  const phase: LoadPhase = phaseFlag;
  const lengthS = phase === "cold" ? inputs.cold_s : inputs.duration_s;
  if (fixture.fingerprint !== inputs.fixture_fingerprint) {
    throw new InputError("the inputs name another fixture than --fixture holds");
  }
  if (fixture.docs.length === 0 || fixture.search_queries.length === 0) {
    throw new InputError("the fixture holds no editable documents or no search queries");
  }
  // The measured window goes on from the revision each document stood at when the cold phase's
  // load ended (its summary's revisions), so its first edits replace the revision the server holds.
  const revisionsFile = optional(flags, "--revisions");
  const revisions: Record<string, number> =
    revisionsFile === undefined
      ? {}
      : (readJSON<{ revisions?: Record<string, number> }>(revisionsFile).revisions ?? {});
  if (
    revisionsFile !== undefined &&
    fixture.docs.some((doc) => typeof revisions[doc.artifact_id] !== "number")
  ) {
    throw new InputError("--revisions names no revision of every editable document");
  }
  const personKinds: Kind[] = ["inbox", "inbox-read", "inbox-dismiss"];
  const person: Credential = personKinds.some((kind) => inputs.rates[kind] > 0)
    ? { cookie: await signIn(url, fixture.person) }
    : bearer;
  const records = new GzipLines(`${out}/requests.ndjson.gz`);
  const slots = new Semaphore(inputs.concurrency);
  const docs: DocState[] = fixture.docs.map((doc) => ({
    doc,
    revision: revisions[doc.artifact_id] ?? doc.revision,
    chain: Promise.resolve(),
  }));
  const tallies = new Map<string, KindTally>();
  const keep = async (record: RequestRecord) => {
    const tally = tallies.get(record.kind) ?? {
      sent: 0,
      ok: 0,
      transport: 0,
      statuses: {},
      codes: {},
      degraded: {},
      latencies: [],
      lateness: [],
    };
    tally.sent++;
    if (record.status >= 200 && record.status < 300) tally.ok++;
    if (record.status === 0) tally.transport++;
    tally.statuses[String(record.status)] = (tally.statuses[String(record.status)] ?? 0) + 1;
    if (record.code) tally.codes[record.code] = (tally.codes[record.code] ?? 0) + 1;
    const degraded = record.summary?.degraded;
    if (typeof degraded === "string") {
      const outcome = degraded === "" ? "full" : degraded;
      tally.degraded[outcome] = (tally.degraded[outcome] ?? 0) + 1;
    }
    tally.latencies.push((record.end_us - record.sent_us) / 1000);
    tally.lateness.push((record.sent_us - record.scheduled_us) / 1000);
    tallies.set(record.kind, tally);
    await records.write(record);
  };

  const send = async (
    kind: RequestRecord["kind"],
    index: number,
    scheduledUs: number,
    request: {
      method: string;
      path: string;
      credential: Credential;
      body?: unknown;
      target?: string;
    }
  ): Promise<Answer> => {
    await slots.acquire();
    let answer: Answer;
    try {
      answer = await call(url, request.method, request.path, request.credential, request.body);
    } finally {
      slots.release();
    }
    const ok = answer.status >= 200 && answer.status < 300;
    let body: string | undefined;
    if (!ok) body = answer.text.slice(0, ERROR_BODY_LIMIT);
    else if (kind === "search") body = answer.text.slice(0, SEARCH_BODY_LIMIT);
    await keep({
      kind,
      index,
      target: request.target,
      scheduled_us: scheduledUs,
      sent_us: answer.startUs,
      end_us: answer.endUs,
      status: answer.status,
      code: ok ? undefined : stringMember(parseJSON(answer.text), "code"),
      bytes: answer.text.length,
      error: answer.error,
      body,
      summary: ok ? responseSummary(kind, answer) : undefined,
    });
    return answer;
  };

  /** withDoc runs work on one document after every earlier edit or upload of it has answered. */
  const withDoc = (state: DocState, work: () => Promise<void>): Promise<void> => {
    const run = state.chain.then(work);
    state.chain = run.catch(() => undefined);
    return run;
  };

  /** readRevision reads a document's text and the revision and document token it holds. */
  const readRevision = async (
    state: DocState,
    kind: "upload-read" | "resync",
    index: number,
    scheduledUs: number
  ): Promise<{ markdown: string; token: string; revision: number } | undefined> => {
    const answer = await send(kind, index, scheduledUs, {
      method: "GET",
      path: `/api/v1/artifacts/${state.doc.artifact_id}/text`,
      credential: bearer,
      target: state.doc.key,
    });
    if (answer.status !== 200) return undefined;
    const text = parseJSON(answer.text);
    const markdown = stringMember(text, "markdown") ?? "";
    const token = stringMember(text, "token");
    const match = REVISION_PATTERN.exec(markdown);
    if (match === null || !token) return undefined;
    return { markdown, token, revision: Number(match[1]) };
  };

  const fire: Record<Kind, (index: number, scheduledUs: number) => Promise<void>> = {
    edit: (index, scheduledUs) => {
      const state = docs[index % docs.length] as DocState;
      return withDoc(state, async () => {
        const answer = await send("edit", index, scheduledUs, {
          ...editRequest(
            state.doc.artifact_id,
            state.revision,
            `short-transactions edit r${state.revision + 1}`,
            "short-transactions-load"
          ),
          credential: bearer,
          target: state.doc.key,
        });
        if (answer.status >= 200 && answer.status < 300) {
          state.revision++;
          return;
        }
        // An edit refused or unanswered may have landed: the next one reads where it stands.
        const read = await readRevision(state, "resync", index, scheduledUs);
        if (read !== undefined) state.revision = read.revision;
      });
    },
    upload: (index, scheduledUs) => {
      const state = docs[docs.length - 1 - (index % docs.length)] as DocState;
      return withDoc(state, async () => {
        const read = await readRevision(state, "upload-read", index, scheduledUs);
        if (read === undefined) return;
        state.revision = read.revision;
        const answer = await send("upload", index, scheduledUs, {
          method: "POST",
          path: `/api/v1/issues/${state.doc.key}/artifacts`,
          credential: bearer,
          body: {
            name: "spec.md",
            content: changedWindowMarkdown(read.markdown).replace(
              revisionToken(read.revision),
              revisionToken(read.revision + 1)
            ),
            summary: `short-transactions upload r${read.revision + 1}`,
            precondition: { document: read.token },
            actor: actor("short-transactions-load"),
          },
          target: state.doc.key,
        });
        if (answer.status >= 200 && answer.status < 300) state.revision = read.revision + 1;
      });
    },
    search: async (index, scheduledUs) => {
      const query = fixture.search_queries[index % fixture.search_queries.length] ?? "";
      await send("search", index, scheduledUs, {
        method: "GET",
        path: `/api/v1/search?q=${encodeURIComponent(query)}&limit=20`,
        credential: bearer,
        target: query,
      });
    },
    coverage: async (index, scheduledUs) => {
      await send("coverage", index, scheduledUs, {
        method: "GET",
        path: "/api/v1/search/coverage",
        credential: bearer,
      });
    },
    inbox: async (index, scheduledUs) => {
      await send("inbox", index, scheduledUs, {
        method: "GET",
        path: "/api/v1/inbox?assignee=me",
        credential: person,
      });
    },
    "inbox-read": async (index, scheduledUs) => {
      const project = fixture.projects[index % fixture.projects.length] ?? fixture.project;
      await send("inbox-read", index, scheduledUs, {
        method: "POST",
        path: "/api/v1/me/inbox/read",
        credential: person,
        body: { read_through: new Date().toISOString(), project: [project] },
        target: project,
      });
    },
    "inbox-dismiss": async (index, scheduledUs) => {
      const project = fixture.projects[index % fixture.projects.length] ?? fixture.project;
      await send("inbox-dismiss", index, scheduledUs, {
        method: "POST",
        path: "/api/v1/me/inbox/dismiss",
        credential: person,
        body: { dismiss_through: new Date().toISOString(), project: [project] },
        target: project,
      });
    },
  };

  const startUs = nowMicros();
  const startMs = performance.now();
  const durationMs = lengthS * 1000;
  const inFlight: Promise<void>[] = [];
  const scheduled: Partial<Record<Kind, number>> = {};
  const lanes = KINDS.filter((kind) => inputs.rates[kind] > 0).map(async (kind) => {
    const intervalMs = 1000 / inputs.rates[kind];
    let count = 0;
    for (let index = 0; index * intervalMs < durationMs; index++) {
      const wait = startMs + index * intervalMs - performance.now();
      if (wait > 0) await Bun.sleep(wait);
      const scheduledUs = startUs + Math.round(index * intervalMs * 1000);
      inFlight.push(
        fire[kind](index, scheduledUs).catch(async (error: unknown) => {
          await keep({
            kind,
            index,
            scheduled_us: scheduledUs,
            sent_us: nowMicros(),
            end_us: nowMicros(),
            status: 0,
            bytes: 0,
            error: `the load could not send it: ${messageOf(error)}`,
          });
        })
      );
      count++;
    }
    scheduled[kind] = count;
  });
  await Promise.all(lanes);
  const lastScheduledUs = nowMicros();
  await Promise.all(inFlight);
  const endUs = nowMicros();
  await records.close();

  const kinds: Record<string, unknown> = {};
  for (const [kind, tally] of tallies) {
    kinds[kind] = {
      scheduled: scheduled[kind as Kind] ?? null,
      sent: tally.sent,
      ok: tally.ok,
      failed: tally.sent - tally.ok,
      transport_errors: tally.transport,
      statuses: tally.statuses,
      codes: tally.codes,
      outcomes: tally.degraded,
      latency_ms: quantiles(tally.latencies),
      lateness_ms: quantiles(tally.lateness),
    };
  }
  writeFileSync(
    `${out}/summary.json`,
    canonical({
      url,
      inputs,
      phase,
      length_s: lengthS,
      load_start_us: startUs,
      last_scheduled_us: lastScheduledUs,
      load_end_us: endUs,
      kinds,
      // Each editable document's revision as the load left it, which the next phase starts from.
      revisions: Object.fromEntries(docs.map((state) => [state.doc.artifact_id, state.revision])),
    })
  );
  console.log(
    `load (${phase}): ${((endUs - startUs) / 1e6).toFixed(1)} s; summary ${out}/summary.json`
  );
  return 0;
}

function quantiles(values: number[]): Record<string, number | null> {
  if (values.length === 0) return { p50: null, p90: null, p99: null, max: null };
  const sorted = [...values].sort((a, b) => a - b);
  const at = (q: number) =>
    sorted[Math.min(sorted.length - 1, Math.floor(q * sorted.length))] ?? null;
  return { p50: at(0.5), p90: at(0.9), p99: at(0.99), max: sorted[sorted.length - 1] ?? null };
}

// --- lock-waits -----------------------------------------------------------------------------------

/**
 * LockKind is a lock the head waits for before its transaction begins (store.BeginHolding) where
 * the base waits for it inside the transaction. The holder takes each at session level, as the
 * key the base's own statement takes it:
 *
 * - owner: store.LockOwner's advisory key, OwnerLockNamespace and the hashtext of `<kind>:<key>`
 *   (an issue, a project's document, or a project), which public.owner_lock takes at the base;
 * - room: a document's room lock, the hashtext of its id (docs.lockDocumentRoom);
 * - project-dependencies and deployment-dependencies: the issue dependency locks
 *   (api.lockProjectIssueDependencies, api.lockDeploymentIssueDependencies);
 * - rank: a project's rank allocation lock (api.lockProjectRankAllocation);
 * - marks: a person's marks lock, the "MARK" namespace and the hashtext of the login
 *   (api.lockPersonMarks);
 * - project-documents and agent-documents: the upload locks of a project's documents and of a
 *   conversation's (docs.LockProjectArtifacts, api.lockAgentArtifacts);
 * - cursor: the suggestion outcome cursor's one row, held `for update` in a transaction of the
 *   holder's.
 */
type LockKind =
  | "owner"
  | "room"
  | "project-dependencies"
  | "deployment-dependencies"
  | "rank"
  | "marks"
  | "project-documents"
  | "agent-documents"
  | "cursor";

/**
 * Dispatch's owner lock namespace ("OWNR", store.OwnerLockNamespace), the same in the baseline
 * build, 605c67fb.
 */
const OWNER_LOCK_NAMESPACE = 0x4f574e52;

/**
 * A person's marks lock namespace ("MARK", store.PersonMarksLockNamespace), the same in the
 * baseline build, 605c67fb.
 */
const PERSON_MARKS_NAMESPACE = 0x4d41524b;

/** HoldStatements are the holder's statements for one advisory lock: take, and give back. */
interface HoldStatements {
  take: string;
  free: string;
  keyed: boolean;
}

/** advisoryHold is the hold of the advisory lock whose arguments are key, the one expression. */
function advisoryHold(key: string, keyed: boolean): HoldStatements {
  return {
    take: `select pg_advisory_lock(${key})`,
    free: `select pg_advisory_unlock(${key}) as freed`,
    keyed,
  };
}

/** The holder's statements for each advisory lock kind: take, and give back answering `freed`. */
const HOLDS: Record<Exclude<LockKind, "cursor">, HoldStatements> = {
  owner: advisoryHold(`${OWNER_LOCK_NAMESPACE}, hashtext($1::text)`, true),
  room: advisoryHold("hashtext($1::text)", true),
  "project-dependencies": advisoryHold(
    "hashtext('dispatch-issue-dependencies'), hashtext($1::text)",
    true
  ),
  "deployment-dependencies": advisoryHold(
    "hashtext('dispatch-issue-dependencies-deployment'), 0",
    false
  ),
  rank: advisoryHold("hashtext('issue-rank:' || $1::text)", true),
  marks: advisoryHold(`${PERSON_MARKS_NAMESPACE}, hashtext($1::text)`, true),
  "project-documents": advisoryHold("hashtext('project-artifacts:' || $1::text)", true),
  "agent-documents": advisoryHold("hashtext('agent-artifacts:' || $1::text)", true),
};

/** The cursor's row lock, as pg_stat_statements holds the statement that takes it (an ARE). */
const CURSOR_LOCK_STATEMENT = "from\\s+suggestion_outcome_cursor\\s+for\\s+(no\\s+key\\s+)?update";

/** SiteContext is what one site's setup, request and proof read: the phase's names and what the
 *  site's setup made (o). */
interface SiteContext {
  /** The session the phase's agent writes name as their actor. */
  session: string;
  /** The fixture's person, the actor of the phase's person writes, as Dispatch folds a login. */
  login: string;
  /** The fixture's project, where the setup's issues go. */
  project: string;
  /** Another project of the fixture, whose settings the project sites write. */
  otherProject: string;
  o: Record<string, string>;
}

/**
 * SiteRequest is the real request that reaches a site: sent as the agent or as the person, or,
 * with the method BOOT, a second boot of the server under test on the run's database, with env
 * added to the harness's own settings (bootServer), whose answer is its listening.
 */
interface SiteRequest {
  method: string;
  path: string;
  as: "agent" | "person";
  body?: unknown;
  env?: Record<string, string>;
}

/**
 * SiteProof is how a site's completed work shows: a statement answering `ok`, true where the
 * site's work wrote what it writes, or, where the write leaves no row to tell it by, what the
 * answer's body says (answered).
 */
type SiteProof =
  | { what: string; sql: string; params: string[] }
  | { what: string; answered: boolean };

/** The setup steps a site's request needs, each made before the holder takes the lock. */
type SetupName =
  | "issue"
  | "second-issue"
  | "comment"
  | "resolved-comment"
  | "person-comment"
  | "ask"
  | "snoozed-ask"
  | "message"
  | "lens"
  | "pre-mortem"
  | "document"
  | "verification"
  | "role-holder"
  | "result"
  | "plan-document"
  | "decisions"
  | "premortem-document"
  | "not-started-parent"
  | "listener-session"
  | "mention"
  | "block-ask"
  | "deferred-blocks"
  | "backfill-document"
  | "stop-session"
  | "unsettleable-closed-document"
  | "last-actor-room"
  | "session-message"
  | "replaced-history-room"
  | "external-issue"
  | "undeliverable-mention"
  | "github-deployed"
  | "github-close"
  | "compaction-sweep-room"
  | "abandoned-mention"
  | "owed-source"
  | "owed-scope"
  | "owed-item-blocks"
  | "due-edit-notice"
  | "excerpt-document"
  | "owed-excerpt"
  | "unstated-ask-event"
  | "owed-document-windows"
  | "quiet-owner";

/**
 * Site is one wait the head moves out of its transaction, by the code that waits: the lock and
 * its key (the key the base's statement waits on), the objects the request needs, made first, the
 * real request that reaches the site, and the proof that the site wrote what it writes.
 *
 * Three fields shape a site whose work is not its request's own. `send` "first" sends the request
 * before the hold and waits for its answer: the work is a pass that request arms, which reaches
 * the lock after the answer (a document's settlement, armed by an edit). `reach` "boot" gives the
 * work a boot's time to reach the lock (LockPlan.boot_reach_limit_s) in place of a round trip's.
 * `eventual` reads the proof again each second, within complete_limit_s, for work a pass or a
 * boot completes after the release rather than before its request is answered.
 *
 * Two more shape a site the auxiliary server reaches (AuxServer). `on` "aux" sends its request to
 * that server, which delivers through the phase's own listener and calls its stand-in model.
 * `gate` holds one call that request makes, to the listener or to the model, at the phase's door
 * (ListenerGate, StandInModel): the request is sent before the hold, the holder takes the lock once
 * the call has come, and the call goes on, so the transaction after it waits on the holder; a model
 * gate also says what that call is answered.
 */
interface Site {
  id: string;
  site: string;
  lock: LockKind;
  key: (c: SiteContext) => string;
  setup: SetupName[];
  /** Stage a roll's persisted work only after the holder excludes the running loop. */
  afterHold?: SetupName[];
  request: (c: SiteContext) => SiteRequest;
  proof: (c: SiteContext, answer: unknown) => SiteProof;
  send?: "held" | "first";
  reach?: "request" | "pass" | "boot";
  eventual?: boolean;
  /** Read a transient write's proof before the enclosing HTTP operation finishes. */
  proofBeforeAnswer?: boolean;
  on?: "aux";
  gate?: SiteGate;
  nats?: boolean;
  /** Restrict the reach witness when another process can wait on this room for settlement. */
  waitingApplication?: string;
  /** A server-owned wait bound can make refusal, not a write, the driven outcome. */
  expectedAnswer?: ExpectedAnswer;
}

interface ExpectedAnswer {
  status: number;
  wait_ms: number;
  reason: string;
}

/** SiteGate is the call a site's gate holds: a listener call by method and path, or a model call. */
type SiteGate =
  | { door: "listener"; method: string; path: (c: SiteContext) => string }
  | { door: "model"; reply: "rewrite" | "failure" }
  | { door: "document"; point: "after-commit" | "after-first-append"; artifact: (c: SiteContext) => string };

/** UndrivenSite is a moved wait no request of the recipe reaches, with the reason. */
interface UndrivenSite {
  id: string;
  site: string;
  lock: LockKind;
  reason: string;
}

/** withActor is body as an agent write sends it, naming the phase's session as its actor. */
function withActor(c: SiteContext, body: Record<string, unknown>): Record<string, unknown> {
  return { ...body, actor: actor(c.session) };
}

/**
 * follower is the session the follow sites make follow a thread or an ask: one of its own, which
 * follows nothing yet, as a session may follow only itself.
 */
const follower = (c: SiteContext) => `${c.session}-follower`;

/**
 * The proof of most sites: an event or a graph tuple the site's write appended as its actor, the
 * agent's session, the person, the follower session, the issue's daemon or the session the site
 * registered at the listener (listenerSession).
 */
function wrote(
  as: "agent" | "person" | "follower" | "daemon" | "listener"
): (c: SiteContext) => SiteProof {
  return (c) => {
    const who =
      as === "agent"
        ? c.session
        : as === "person"
          ? c.login
          : as === "daemon"
            ? daemon(c)
            : as === "listener"
              ? listenerSession(c)
              : follower(c);
    return {
      what: `an event or a graph tuple written as ${who} after the hold`,
      sql: `select (exists (select 1 from events where id > $1::bigint and actor->>'id' = $3::text)
              or exists (select 1 from graph_tuples where seq > $2::bigint and who->>'id' = $3::text)) as ok`,
      params: [c.o.events ?? "0", c.o.tuples ?? "0", who],
    };
  };
}

/**
 * daemon is the session of the Legion daemon of the setup's issue's project, which writes that
 * issue's role holders, plans and steps: legion-daemon:<the key up to its first ->, as Dispatch
 * names it (api.legionDaemonSessionOf). The agent bearer, a credential that acts for no person,
 * writes as it by naming it (api.isIssueDaemon), as a daemon with no broker token of its own does.
 */
const daemon = (c: SiteContext) => `legion-daemon:${(c.o.key ?? "").split("-")[0]}`;

/** asDaemon is body as the issue's daemon sends it, naming the daemon's session as its actor. */
function asDaemon(c: SiteContext, body: Record<string, unknown>): Record<string, unknown> {
  return { ...body, actor: actor(daemon(c)) };
}

/**
 * listenerSession is the session a site registers at the phase's listener (the setup step
 * listener-session): one of the site's own, so no site's deliveries reach another's.
 */
const listenerSession = (c: SiteContext) => c.o.listenerSession ?? "";

/** A comment mentioning the site's listener session, as an agent writes one, in mode btw. */
function mentioning(c: SiteContext, body: Record<string, unknown>): Record<string, unknown> {
  return withActor(c, {
    ...body,
    body: `@${listenerSession(c)} ${String(body.body ?? "")}`,
    delivery: "btw",
    mentions: [{ target: `session:${listenerSession(c)}` }],
  });
}

/** rowProof is a proof by one statement of a table the site writes. */
function rowProof(what: string, sql: string, params: string[]): SiteProof {
  return { what, sql: `select exists (${sql}) as ok`, params };
}

const issueKey = (c: SiteContext) => `issue:${c.o.key}`;
const docEdit = (c: SiteContext): SiteRequest => ({
  ...editRequest(c.o.doc ?? "", 0, "short-transactions lock wait", c.session),
  as: "agent",
});

/**
 * The application name of the replaced-history site's paused process, which restricts that site's
 * reach witness to it, and the edits the measured server writes for its compaction queue to fold:
 * compactMinRows (16) rows after the first, and one more.
 */
const REPLACED_HISTORY_APPLICATION = "short-transactions-history-replaced";
const REPLACED_HISTORY_EDITS = 17;

/**
 * Exactly compactMinRows edits after the first stored row, so the first due compaction can fold
 * every row. An extra edit could remain in the young tail until compactMaxTailAge (15 minutes).
 */
const COMPACTION_SWEEP_EDITS = 16;

/** The application name of the boot whose maintenance sweep settles the undeliverable mention. */
const MAINTENANCE_APPLICATION = "short-transactions-maintenance";

/**
 * SITES is the lock-wait phase's table: every wait the head moves out of its transaction that the
 * recipe reaches, in the order the phase drives them. The keys are the baseline build's
 * (605c67fb), each a key its in-transaction statement waits on. An issue's sites run on an issue
 * of their own, which the setup makes.
 */
const SITES: Site[] = [
  {
    id: "edit-owner",
    site: "docs.lockArtifactOwner, an edit (POST /api/v1/artifacts/{id}/edits)",
    lock: "owner",
    key: issueKey,
    setup: ["issue"],
    request: docEdit,
    proof: wrote("agent"),
  },
  {
    id: "edit-room",
    site: "docs.LiveWriteReservation's room lock, an edit (POST /api/v1/artifacts/{id}/edits)",
    lock: "room",
    key: (c) => c.o.doc ?? "",
    setup: ["issue"],
    request: docEdit,
    proof: wrote("agent"),
  },
  {
    id: "comment-create",
    site: "api.beginCommentWrite (POST /api/v1/issues/{key}/comments)",
    lock: "owner",
    key: issueKey,
    setup: ["issue"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/issues/${c.o.key}/comments`,
      as: "agent",
      body: withActor(c, { body: "A comment written behind a held owner lock." }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "comment-anchored",
    site: "docs.LiveWriteReservation's room lock, an anchored comment (POST /api/v1/issues/{key}/comments)",
    lock: "room",
    key: (c) => c.o.doc ?? "",
    setup: ["issue"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/issues/${c.o.key}/comments`,
      as: "agent",
      body: withActor(c, {
        body: "A comment on the revision line, written behind a held room lock.",
        anchor: { artifact: c.o.doc, quote: revisionToken(0) },
      }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "ask-create",
    site: "api.openAskPrepared (POST /api/v1/issues/{key}/asks)",
    lock: "owner",
    key: issueKey,
    setup: ["issue"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/issues/${c.o.key}/asks`,
      as: "agent",
      body: withActor(c, { question: "Does this ask wait outside its transaction?" }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "message-create",
    site: "api.createStoredMessage (POST /api/v1/issues/{key}/messages)",
    lock: "owner",
    key: issueKey,
    setup: ["issue"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/issues/${c.o.key}/messages`,
      as: "agent",
      body: withActor(c, { body: "A message written behind a held owner lock." }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "issue-claim",
    site: "api.claimWrite (POST /api/v1/issues/{key}/claim)",
    lock: "owner",
    key: issueKey,
    setup: ["issue"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/issues/${c.o.key}/claim`,
      as: "agent",
      body: withActor(c, {}),
    }),
    proof: wrote("agent"),
  },
  {
    id: "handoff",
    site: "api.recordHandoff (POST /api/v1/issues/{key}/handoffs/{phase})",
    lock: "owner",
    key: issueKey,
    setup: ["issue"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/issues/${c.o.key}/handoffs/implement`,
      as: "agent",
      body: withActor(c, { body: '{"round":1}' }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "design-gates",
    site: "api.putIssueDesignGates (PUT /api/v1/issues/{key}/design-gates)",
    lock: "owner",
    key: issueKey,
    setup: ["issue"],
    request: (c) => ({
      method: "PUT",
      path: `/api/v1/issues/${c.o.key}/design-gates`,
      as: "agent",
      body: withActor(c, { gates: [{ step: "spec", artifact_id: c.o.doc, holds: true }] }),
    }),
    proof: (c) =>
      rowProof(
        "the issue's spec gate in design_gates",
        "select 1 from design_gates where issue = $1 and step = 'spec'",
        [c.o.key ?? ""]
      ),
  },
  {
    id: "status-change",
    site: "api.planStatusChangeUnderLocks (POST /api/v1/issues/{key}/status-change)",
    lock: "owner",
    key: issueKey,
    setup: ["issue"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/issues/${c.o.key}/status-change`,
      as: "agent",
      body: withActor(c, { status: "in_progress" }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "issue-patch",
    site: "api.writeIssue's patchHold, the issue's owner (PATCH /api/v1/issues/{key})",
    lock: "owner",
    key: issueKey,
    setup: ["issue"],
    request: (c) => ({
      method: "PATCH",
      path: `/api/v1/issues/${c.o.key}`,
      as: "agent",
      body: withActor(c, { title: "Renamed behind a held owner lock" }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "issue-patch-rank",
    site: "api.writeIssue's patchHold, the rank lock (PATCH /api/v1/issues/{key} with rank)",
    lock: "rank",
    key: (c) => c.project,
    setup: ["issue", "second-issue"],
    request: (c) => ({
      method: "PATCH",
      path: `/api/v1/issues/${c.o.key}`,
      as: "agent",
      body: withActor(c, { rank: { after: c.o.key2 } }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "issue-patch-dependencies",
    site: "api.writeIssue's patchHold, the project's dependency lock (PATCH /api/v1/issues/{key} with blocked_by)",
    lock: "project-dependencies",
    key: (c) => c.project,
    setup: ["issue", "second-issue"],
    request: (c) => ({
      method: "PATCH",
      path: `/api/v1/issues/${c.o.key}`,
      as: "agent",
      body: withActor(c, { blocked_by: [c.o.key2] }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "issue-patch-deployment-dependencies",
    site: "api.writeIssue's patchHold, the deployment's dependency lock (PATCH /api/v1/issues/{key} with blocked_by)",
    lock: "deployment-dependencies",
    key: () => "",
    setup: ["issue", "second-issue"],
    request: (c) => ({
      method: "PATCH",
      path: `/api/v1/issues/${c.o.key}`,
      as: "agent",
      body: withActor(c, { blocked_by: [c.o.key2] }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "issue-create",
    site: "api.createIssueFrom's createHold, the project's owner (POST /api/v1/issues)",
    lock: "owner",
    key: (c) => `project:${c.project}`,
    setup: [],
    request: (c) => ({
      method: "POST",
      path: "/api/v1/issues",
      as: "agent",
      body: withActor(c, {
        project: c.project,
        title: "Created behind a held project lock",
        force: true,
      }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "existing-external-issue",
    site: "api.respondWithExistingExternalIssue, the existing issue's owner (POST /api/v1/issues naming an external GitHub issue Dispatch holds; api/issue_create.go:870, 877 at 7401925d)",
    lock: "owner",
    key: issueKey,
    setup: ["external-issue"],
    request: (c) => ({
      method: "POST",
      path: "/api/v1/issues",
      as: "agent",
      body: withActor(c, { project: c.project, title: "Imported again behind a held issue lock", external: c.o.external }),
    }),
    proof: (c, answer) => ({
      what: "the answer names the issue that already links the external issue",
      answered: stringMember(answer, "key") === c.o.key,
    }),
  },
  {
    id: "issue-create-dependencies",
    site: "api.createIssueFrom's createHold, the project's dependency lock (POST /api/v1/issues with blocked_by)",
    lock: "project-dependencies",
    key: (c) => c.project,
    setup: ["issue"],
    request: (c) => ({
      method: "POST",
      path: "/api/v1/issues",
      as: "agent",
      body: withActor(c, {
        project: c.project,
        title: "Created blocked behind a held dependency lock",
        blocked_by: [c.o.key],
        force: true,
      }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "constraint",
    site: "api.writeConstraint (POST /api/v1/issues/{key}/constraints)",
    lock: "owner",
    key: issueKey,
    setup: ["issue"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/issues/${c.o.key}/constraints`,
      as: "agent",
      body: withActor(c, { standard: "RFC 9110", reference: "section 9.2.2" }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "lens-invoke",
    site: "api.invokeLens (POST /api/v1/issues/{key}/lenses)",
    lock: "owner",
    key: issueKey,
    setup: ["issue"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/issues/${c.o.key}/lenses`,
      as: "agent",
      body: withActor(c, { on: `dispatch://${c.o.key}/spec`, kind: "trade-off" }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "lens-finding",
    site: "api.addLensFinding (POST /api/v1/issues/{key}/nodes/{id}/findings)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "lens"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/issues/${c.o.key}/nodes/${encodeURIComponent(c.o.lens ?? "")}/findings`,
      as: "agent",
      body: withActor(c, { text: "A finding written behind a held owner lock." }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "risk",
    site: "api.writeRisk (POST /api/v1/issues/{key}/risks)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "pre-mortem"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/issues/${c.o.key}/risks`,
      as: "agent",
      body: withActor(c, {
        lens: c.o.premortem,
        heading: "A held owner lock",
        early_warning: "The write waits",
        prevention: "It waits before its transaction",
      }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "node-state",
    site: "api.writeNodeStateAs (POST /api/v1/issues/{key}/nodes/{id}/state)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "lens"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/issues/${c.o.key}/nodes/${encodeURIComponent(c.o.lens ?? "")}/state`,
      as: "person",
      body: { state: "proposed" },
    }),
    proof: wrote("person"),
  },
  {
    id: "pointer",
    site: "api.writePointer, a has_kind pointer's issue owner (POST /api/v1/issues/{key}/nodes/{id}/pointers; api/pointer_routes.go:115, 157 at 7401925d)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "lens"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/issues/${c.o.key}/nodes/${encodeURIComponent(c.o.lens ?? "")}/pointers`,
      as: "agent",
      body: withActor(c, { kind: "has_kind", action: "retarget", from: "trade-off", to: "botec" }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "rebuild",
    site: "api.rebuildDocument (POST /api/v1/artifacts/{id}/rebuild)",
    lock: "owner",
    key: issueKey,
    setup: ["issue"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/artifacts/${c.o.doc}/rebuild`,
      as: "person",
      body: { markdown: `${lockWaitMarkdown("rebuild")}\nRebuilt behind a held owner lock.\n` },
    }),
    proof: wrote("person"),
  },
  {
    id: "upload",
    site: "api.storeArtifactIn, an issue's document (POST /api/v1/issues/{key}/artifacts)",
    lock: "owner",
    key: issueKey,
    setup: ["issue"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/issues/${c.o.key}/artifacts`,
      as: "agent",
      body: withActor(c, {
        name: "lock-wait-upload.md",
        content: "# Uploaded behind a held owner lock\n",
        summary: "short-transactions lock wait",
      }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "named-version",
    site: "api.nameVersionIn (POST /api/v1/artifacts/{id}/versions)",
    lock: "owner",
    key: issueKey,
    setup: ["issue"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/artifacts/${c.o.doc}/versions`,
      as: "agent",
      body: withActor(c, { summary: "Named behind a held owner lock" }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "comment-resolve",
    site: "api.beginCommentHolding, commentActionIn (POST /api/v1/comments/{id}/resolve)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "comment"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/comments/${c.o.comment}/resolve`,
      as: "agent",
      body: withActor(c, {}),
    }),
    proof: wrote("agent"),
  },
  {
    id: "comment-edit",
    site: "api.beginCommentHolding, editCommentPrepared (PATCH /api/v1/comments/{id})",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "comment"],
    request: (c) => ({
      method: "PATCH",
      path: `/api/v1/comments/${c.o.comment}`,
      as: "agent",
      body: withActor(c, { body: "Edited behind a held owner lock." }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "comment-reopen",
    site: "api.beginCommentHolding, reopenCommentPrepared (POST /api/v1/comments/{id}/reopen)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "comment", "resolved-comment"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/comments/${c.o.comment}/reopen`,
      as: "person",
    }),
    proof: wrote("person"),
  },
  {
    id: "comment-delete",
    site: "api.beginCommentHolding, deleteCommentPrepared (DELETE /api/v1/comments/{id})",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "comment"],
    request: (c) => ({
      method: "DELETE",
      path: `/api/v1/comments/${c.o.comment}`,
      as: "agent",
      body: withActor(c, {}),
    }),
    proof: wrote("agent"),
  },
  {
    id: "comment-follow",
    site: "api.beginCommentHolding, changeThreadFollower (PUT /api/v1/comments/{id}/followers/{session_id})",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "comment"],
    request: (c) => ({
      method: "PUT",
      path: `/api/v1/comments/${c.o.comment}/followers/${encodeURIComponent(follower(c))}`,
      as: "agent",
      body: { actor: actor(follower(c)) },
    }),
    proof: wrote("follower"),
  },
  {
    id: "ask-asked-of",
    site: "api.beginAskHolding, handAskOn (PUT /api/v1/asks/{id}/asked-of)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "ask"],
    request: (c) => ({
      method: "PUT",
      path: `/api/v1/asks/${c.o.ask}/asked-of`,
      as: "person",
      body: { asked_of: c.login },
    }),
    proof: wrote("person"),
  },
  {
    id: "ask-follow",
    site: "api.beginAskHolding, writeAskFollower (PUT /api/v1/asks/{id}/followers/{session_id})",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "ask"],
    request: (c) => ({
      method: "PUT",
      path: `/api/v1/asks/${c.o.ask}/followers/${encodeURIComponent(follower(c))}`,
      as: "agent",
      body: { actor: actor(follower(c)) },
    }),
    proof: wrote("follower"),
  },
  {
    id: "ask-resolve",
    site: "api.beginAskHolding, closeAskPrepared (POST /api/v1/asks/{id}/resolve)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "ask"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/asks/${c.o.ask}/resolve`,
      as: "agent",
      body: withActor(c, { kind: "resolved", reason: "Resolved behind a held owner lock." }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "ask-reword",
    site: "api.beginAskHolding, rewordAskPrepared (PATCH /api/v1/asks/{id})",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "ask"],
    request: (c) => ({
      method: "PATCH",
      path: `/api/v1/asks/${c.o.ask}`,
      as: "agent",
      body: withActor(c, { question: "Does this reworded ask wait outside its transaction?" }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "message-edit",
    site: "api.beginMessageHolding, editMessageAs (PATCH /api/v1/messages/{id})",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "message"],
    request: (c) => ({
      method: "PATCH",
      path: `/api/v1/messages/${c.o.message}`,
      as: "agent",
      body: withActor(c, { body: "Edited behind a held owner lock." }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "message-delete",
    site: "api.beginMessageHolding, deleteMessageAs (DELETE /api/v1/messages/{id})",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "message"],
    request: (c) => ({
      method: "DELETE",
      path: `/api/v1/messages/${c.o.message}`,
      as: "agent",
      body: withActor(c, {}),
    }),
    proof: wrote("agent"),
  },
  {
    id: "review",
    site: "api.beginArtifactHolding, a document's review (POST /api/v1/artifacts/{id}/reviews)",
    lock: "owner",
    key: issueKey,
    setup: ["issue"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/artifacts/${c.o.doc}/reviews`,
      as: "person",
      body: { state: "approved" },
    }),
    proof: wrote("person"),
  },
  {
    id: "version-review",
    site: "api.beginArtifactHolding, a version's review (POST /api/v1/artifacts/{id}/versions/{number}/reviews)",
    lock: "owner",
    key: issueKey,
    setup: ["issue"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/artifacts/${c.o.doc}/versions/1/reviews`,
      as: "person",
      body: { state: "approved" },
    }),
    proof: wrote("person"),
  },
  {
    id: "ask-snooze",
    site: "api.askProjectHold, an ask's snooze (PUT /api/v1/me/asks/{id}/snooze)",
    lock: "owner",
    key: (c) => `project:${c.project}`,
    setup: ["issue", "ask"],
    request: (c) => ({
      method: "PUT",
      path: `/api/v1/me/asks/${c.o.ask}/snooze`,
      as: "person",
      body: { snoozed_until: new Date(Date.now() + 3_600_000).toISOString() },
    }),
    proof: (c) =>
      rowProof(
        "the person's snooze of the ask in user_ask_snooze",
        "select 1 from user_ask_snooze where login = $1 and ask_id = $2::uuid",
        [c.login, c.o.ask ?? ""]
      ),
  },
  {
    id: "ask-unsnooze",
    site: "api.askProjectHold, an ask's snooze removed (DELETE /api/v1/me/asks/{id}/snooze)",
    lock: "owner",
    key: (c) => `project:${c.project}`,
    setup: ["issue", "ask", "snoozed-ask"],
    request: (c) => ({ method: "DELETE", path: `/api/v1/me/asks/${c.o.ask}/snooze`, as: "person" }),
    proof: (c) => ({
      what: "no snooze of the ask left in user_ask_snooze",
      sql: "select not exists (select 1 from user_ask_snooze where login = $1 and ask_id = $2::uuid) as ok",
      params: [c.login, c.o.ask ?? ""],
    }),
  },
  {
    id: "issue-state",
    site: "api.issueProjectHold, writeUserIssueState (PUT /api/v1/me/issues/{key}/state)",
    lock: "owner",
    key: (c) => `project:${c.project}`,
    setup: ["issue"],
    request: (c) => ({
      method: "PUT",
      path: `/api/v1/me/issues/${c.o.key}/state`,
      as: "person",
      body: { pinned: true },
    }),
    proof: (c) =>
      rowProof(
        "the person's pin of the issue in user_issue_state",
        "select 1 from user_issue_state where login = $1 and issue_key = $2 and pinned",
        [c.login, c.o.key ?? ""]
      ),
  },
  {
    id: "thread-read",
    site: "api.threadOwnerHold, putThreadRead (PUT /api/v1/me/threads/{id}/read)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "person-comment"],
    request: (c) => ({
      method: "PUT",
      path: `/api/v1/me/threads/${c.o.thread}/read`,
      as: "person",
      body: { read_through: c.o.readThrough },
    }),
    proof: threadRead,
  },
  {
    id: "inbox-read",
    site: "api.markInboxReadThreads, the marks lock (POST /api/v1/me/inbox/read)",
    lock: "marks",
    key: (c) => c.login,
    setup: ["issue", "person-comment"],
    request: (c) => ({
      method: "POST",
      path: "/api/v1/me/inbox/read",
      as: "person",
      body: { read_through: c.o.readThrough, issue: c.o.key },
    }),
    proof: (_c, answer) => ({
      what: "a thread marked read in the answer's count",
      answered: Number(member(answer, "marked") ?? 0) >= 1,
    }),
  },
  {
    id: "inbox-dismiss",
    site: "api.dismissInboxThreads, the marks lock (POST /api/v1/me/inbox/dismiss)",
    lock: "marks",
    key: (c) => c.login,
    setup: ["issue", "person-comment"],
    request: (c) => ({
      method: "POST",
      path: "/api/v1/me/inbox/dismiss",
      as: "person",
      body: { dismiss_through: c.o.readThrough, issue: c.o.key },
    }),
    proof: (_c, answer) => ({
      what: "a thread dismissed in the answer's count",
      answered: Number(member(answer, "dismissed") ?? 0) >= 1,
    }),
  },
  {
    id: "agent-state",
    site: "api.writeUserAgentState, the marks lock (PUT /api/v1/me/agents/{session_id}/state)",
    lock: "marks",
    key: (c) => c.login,
    setup: [],
    request: (c) => ({
      method: "PUT",
      path: `/api/v1/me/agents/${encodeURIComponent(c.session)}/state`,
      as: "person",
      body: { cleared_before: new Date().toISOString() },
    }),
    proof: (c) =>
      rowProof(
        "the person's state of the session in user_agent_state",
        "select 1 from user_agent_state where login = $1 and session_id = $2",
        [c.login, c.session]
      ),
  },
  {
    id: "document-mark",
    site: "api.writeMarksIn, the marks lock (PATCH /api/v2/me/marks/document/{id})",
    lock: "marks",
    key: (c) => c.login,
    setup: ["issue"],
    request: (c) => ({
      method: "PATCH",
      path: `/api/v2/me/marks/document/${c.o.doc}`,
      as: "person",
      body: { read_version: 1 },
    }),
    proof: (c) =>
      rowProof(
        "the person's read of the document in user_document_reads",
        "select 1 from user_document_reads where login = $1 and artifact_id = $2::uuid",
        [c.login, c.o.doc ?? ""]
      ),
  },
  {
    id: "document-removal",
    site: "api.removeArtifact's room hold (DELETE /api/v1/artifacts/{id})",
    lock: "room",
    key: (c) => c.o.document ?? "",
    setup: ["issue", "document"],
    expectedAnswer: {
      status: 500,
      wait_ms: 5000,
      reason: "The server's own 5 s room-wait bound refuses it: api/artifact_removal.go:304-337, lock_timeout at base and HoldStep.Within before BEGIN at head.",
    },
    request: (c) => ({ method: "DELETE", path: `/api/v1/artifacts/${c.o.document}`, as: "person" }),
    proof: (c) => ({
      what: "the document remains after the server's own room-wait bound refused its removal",
      sql: "select exists (select 1 from artifacts where id = $1::uuid) as ok",
      params: [c.o.document ?? ""],
    }),
  },
  {
    id: "project-document-upload",
    site: "api.storeArtifactIn, a project's document (POST /api/v1/projects/{key}/artifacts)",
    lock: "project-documents",
    key: (c) => c.project,
    setup: [],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/projects/${c.project}/artifacts`,
      as: "agent",
      body: withActor(c, {
        name: `short-transactions-lock-wait-${Date.now()}.md`,
        content: "# A project document uploaded behind a held upload lock\n",
        summary: "short-transactions lock wait",
      }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "agent-document-upload",
    site: "api.storeArtifactIn, a conversation's file (POST /api/v1/agents/{session_id}/artifacts)",
    lock: "agent-documents",
    key: (c) => c.session,
    setup: [],
    request: (c) => {
      const body = new FormData();
      body.set("name", `short-transactions-lock-wait-${Date.now()}.txt`);
      body.set("file", new Blob(["A conversation file uploaded behind its lock.\n"], {
        type: "application/octet-stream",
      }), "lock-wait.txt");
      body.set("actor", JSON.stringify(actor(c.session)));
      return {
        method: "POST",
        path: `/api/v1/agents/${encodeURIComponent(c.session)}/artifacts`,
        as: "agent",
        body,
      };
    },
    proof: (c) =>
      rowProof(
        "a file of the conversation in artifacts",
        "select 1 from artifacts where session_id = $1 and kind = 'file' and name like 'short-transactions-lock-wait-%'",
        [c.session]
      ),
  },
  {
    id: "project-proven-sessions",
    site: "api.putProjectProvenSessions (PUT /api/v1/projects/{key}/proven-sessions)",
    lock: "owner",
    key: (c) => `project:${c.otherProject}`,
    setup: [],
    request: (c) => ({
      method: "PUT",
      path: `/api/v1/projects/${c.otherProject}/proven-sessions`,
      as: "agent",
      body: withActor(c, {}),
    }),
    proof: wrote("agent"),
  },
  {
    id: "project-gated-steps",
    site: "api.putProjectGatedSteps (PUT /api/v1/projects/{key}/gated-steps)",
    lock: "owner",
    key: (c) => `project:${c.otherProject}`,
    setup: [],
    request: (c) => ({
      method: "PUT",
      path: `/api/v1/projects/${c.otherProject}/gated-steps`,
      as: "agent",
      body: withActor(c, { steps: ["spec"] }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "project-default-assignee",
    site: "api.putProjectDefaultAssignee (PUT /api/v1/projects/{key}/default-assignee)",
    lock: "owner",
    key: (c) => `project:${c.otherProject}`,
    setup: [],
    request: (c) => ({
      method: "PUT",
      path: `/api/v1/projects/${c.otherProject}/default-assignee`,
      as: "person",
      body: { assignee: c.login },
    }),
    proof: wrote("person"),
  },
  {
    id: "project-controller",
    site: "api.storeProjectController, a manual clear (PUT /api/v2/projects/{key}/controller)",
    lock: "owner",
    key: (c) => `project:${c.otherProject}`,
    setup: [],
    request: (c) => ({
      method: "PUT",
      path: `/api/v2/projects/${c.otherProject}/controller`,
      as: "agent",
      body: withActor(c, { session: null }),
    }),
    proof: (_c, answer) => ({
      what: "a cleared controller in the answer",
      answered: member(answer, "session") === null,
    }),
  },
  {
    id: "suggestion-cursor",
    site: "api.judgeSuggestionPage's cursor row (the suggestion outcome sweep, woken by an edit's event)",
    lock: "cursor",
    key: () => "",
    setup: ["issue"],
    request: docEdit,
    proof: wrote("agent"),
  },
  {
    id: "role-holders",
    site: "api.putIssueRoleHoldersFrom (PUT /api/v1/issues/{key}/role-holders), as the issue's daemon",
    lock: "owner",
    key: issueKey,
    setup: ["issue"],
    request: (c) => ({
      method: "PUT",
      path: `/api/v1/issues/${c.o.key}/role-holders`,
      as: "agent",
      body: asDaemon(c, { holders: [{ role: "implementer", session: c.session }] }),
    }),
    proof: wrote("daemon"),
  },
  {
    id: "check-result",
    site: "api.recordResultUnderOwnerLocks (POST /api/v1/issues/{key}/results), by the session holding the issue's implementer role",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "verification", "role-holder"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/issues/${c.o.key}/results`,
      as: "agent",
      body: withActor(c, LOCK_WAIT_RESULT),
    }),
    proof: wrote("agent"),
  },
  {
    id: "check-result-retract",
    site: "api.retractCheckResultAs (POST /api/v1/results/{id}/retract), by the session that recorded the result",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "verification", "role-holder", "result"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/results/${c.o.result}/retract`,
      as: "agent",
      body: withActor(c, { reason: "Retracted behind a held owner lock." }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "plan",
    site: "api.putIssuePlanFrom, the issue's owner shared (PUT /api/v1/issues/{key}/plans/{id}), as the issue's daemon",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "plan-document"],
    request: (c) => {
      c.o.plan = crypto.randomUUID();
      return {
        method: "PUT",
        path: `/api/v1/issues/${c.o.key}/plans/${c.o.plan}`,
        as: "agent",
        body: asDaemon(c, {
          generation: 1,
          source: "owner",
          artifact_id: c.o.planDocument,
          version: Number(c.o.planVersion),
          tasks: [{ id: "default", steps: ["implementer"], needs: [] }],
        }),
      };
    },
    proof: (c, answer) => ({
      what: "the plan the write stored, in the answer",
      answered: stringMember(answer, "id") === c.o.plan,
    }),
  },
  {
    id: "step",
    site: "api.writeIssueStep, the issue's owner shared (PUT /api/v1/issues/{key}/steps/{id}), as the issue's daemon",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "plan-document"],
    request: (c) => {
      c.o.step = crypto.randomUUID();
      return {
        method: "PUT",
        path: `/api/v1/issues/${c.o.key}/steps/${c.o.step}`,
        as: "agent",
        body: asDaemon(c, {
          task: "default",
          step: 2,
          kind: "step",
          role: "implementer",
          type: "implementation",
          generation: 1,
          agent: LOCK_WAIT_SESSION,
          started_at: new Date().toISOString(),
        }),
      };
    },
    proof: (c, answer) => ({
      what: "the step record the write stored, in the answer",
      answered: stringMember(answer, "id") === c.o.step,
    }),
  },
  {
    id: "plan-review",
    site: "api.recordPlanReview, beginArtifactHolding (POST /api/v1/artifacts/{id}/plan-reviews)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "plan-document"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/artifacts/${c.o.planDocument}/plan-reviews`,
      as: "agent",
      body: withActor(c, { version: Number(c.o.planVersion) }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "decision-keep",
    site: "api.writeDecisionKeep (POST /api/v1/artifacts/{id}/blocks/{block_id}/keep)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "decisions"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/artifacts/${c.o.decisions}/blocks/${LOCK_WAIT_DECISION}/keep`,
      as: "person",
      body: { text_sha256: c.o.decisionSum },
    }),
    proof: wrote("person"),
  },
  {
    id: "premortem-convert",
    site: "api.convertPremortemRoute, beginReasoningWrite (POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "premortem-document"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/issues/${c.o.key}/artifacts/${c.o.premortemSlug}/premortem-convert`,
      as: "agent",
      body: withActor(c, {
        prevented_by: [{ risk: 0, checks: [], reason: "No check of this issue prevents it." }],
      }),
    }),
    proof: (c) =>
      rowProof(
        "an event of the issue appended after the hold",
        "select 1 from events where id > $1::bigint and issue_key = $2",
        [c.o.events ?? "0", c.o.key ?? ""]
      ),
  },
  {
    id: "project-default-repository",
    site: "api.putProjectDefaultRepository (PUT /api/v1/projects/{key}/default-repository)",
    lock: "owner",
    key: (c) => `project:${c.otherProject}`,
    setup: [],
    request: (c) => ({
      method: "PUT",
      path: `/api/v1/projects/${c.otherProject}/default-repository`,
      as: "agent",
      // A name no earlier run stored, so the write changes the row and appends its event.
      body: withActor(c, { repo: `short-transactions/lock-wait-${Date.now()}` }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "settlement",
    site: "docs.settleRoomWithin, the settlement's room step (docs/settlement.go:212, 295 at 7401925d; armed by an edit after docs.DefaultSettle)",
    lock: "room",
    key: (c) => c.o.doc ?? "",
    setup: ["issue"],
    send: "first",
    request: docEdit,
    proof: (c) => ({
      what: "no settlement the document owes in doc_settlements_pending",
      sql: "select not exists (select 1 from doc_settlements_pending where artifact_id = $1::uuid) as ok",
      params: [c.o.doc ?? ""],
    }),
    eventual: true,
  },
  {
    id: "settlement-owner",
    site: "docs.settleRoomWithin's settlementHold, the issue's owner (the settlement an edit arms; docs/settlement.go:212, 295 at 7401925d)",
    lock: "owner",
    key: issueKey,
    setup: ["issue"],
    send: "first",
    request: docEdit,
    proof: (c) => ({
      what: "no settlement the document owes in doc_settlements_pending",
      sql: "select not exists (select 1 from doc_settlements_pending where artifact_id = $1::uuid) as ok",
      params: [c.o.doc ?? ""],
    }),
    eventual: true,
  },
  {
    id: "parent-status-fix",
    site: "api.planParentStatusFixUnderLocks (R25's fix, which a boot with DISPATCH_PARENT_STATUS_RULE=on runs)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "not-started-parent"],
    reach: "boot",
    eventual: true,
    request: () => ({
      method: "BOOT",
      path: "a second server on the run's database, DISPATCH_PARENT_STATUS_RULE=on",
      as: "agent",
      env: { DISPATCH_PARENT_STATUS_RULE: "on" },
    }),
    proof: (c) =>
      rowProof(
        "the not-started parent moved to in_progress, and the fix's record in parent_status_fix",
        "select 1 from issues where key = $1 and status = 'in_progress' and exists (select 1 from parent_status_fix)",
        [c.o.key ?? ""]
      ),
  },
  {
    id: "delivery-claim",
    site: "api.claimCommentDeliveryAttempt, a mention's Retry (POST /api/v1/comments/{id}/deliveries), on the auxiliary server",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "listener-session", "mention"],
    on: "aux",
    request: (c) => ({
      method: "POST",
      path: `/api/v1/comments/${c.o.comment}/deliveries`,
      as: "agent",
      body: withActor(c, { delivery: "btw" }),
    }),
    proof: settledAttempt,
  },
  {
    id: "delivery-settle",
    site: "api.settleDeliveryAttempt, a mention's Retry once the listener answered its send (POST /api/v1/comments/{id}/deliveries), on the auxiliary server",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "listener-session", "mention"],
    on: "aux",
    gate: { door: "listener", method: "POST", path: () => "/v1/messages/send" },
    request: (c) => ({
      method: "POST",
      path: `/api/v1/comments/${c.o.comment}/deliveries`,
      as: "agent",
      body: withActor(c, { delivery: "btw" }),
    }),
    proof: settledAttempt,
  },
  {
    id: "comment-answer",
    site: "api.answerCommentDelivery, beginCommentHolding (POST /api/v1/comments/{id}/reply), the mentioned session's answer",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "listener-session", "mention"],
    on: "aux",
    request: (c) => ({
      method: "POST",
      path: `/api/v1/comments/${c.o.comment}/reply`,
      as: "agent",
      body: {
        actor: actor(listenerSession(c)),
        attempt: 1,
        body: "An answer written behind a held owner lock.",
      },
    }),
    proof: wrote("listener"),
  },
  {
    id: "message-pending",
    site: "api.recordPendingMessageDelivery, a message's Retry (POST /api/v1/messages/{id}/deliveries), on the auxiliary server",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "listener-session", "session-message"],
    on: "aux",
    request: (c) => ({
      method: "POST",
      path: `/api/v1/messages/${c.o.message}/deliveries`,
      as: "agent",
      body: withActor(c, { delivery: "btw" }),
    }),
    proof: settledAttempt,
  },
  {
    id: "message-answer",
    site: "api.answerMessageDelivery (POST /api/v1/messages/{id}/reply), the targeted session's answer",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "listener-session", "session-message"],
    on: "aux",
    request: (c) => ({
      method: "POST",
      path: `/api/v1/messages/${c.o.message}/reply`,
      as: "agent",
      body: {
        actor: actor(listenerSession(c)),
        attempt: 1,
        body: "An answer written behind a held owner lock.",
      },
    }),
    proof: wrote("listener"),
  },
  {
    id: "unsubscribe",
    site: "api.completeSubscriptionRemoval, once the listener removed the session's topic (DELETE /api/v1/issues/{key}/subscribers/{session_id}), on the auxiliary server",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "listener-session"],
    on: "aux",
    gate: { door: "listener", method: "POST", path: () => "/v1/interests/unsubscribe" },
    request: (c) => ({
      method: "DELETE",
      path: `/api/v1/issues/${c.o.key}/subscribers/${encodeURIComponent(listenerSession(c))}`,
      as: "person",
    }),
    proof: wrote("person"),
  },
  {
    id: "ask-rewrite-start",
    site: "api.startAskRewrite, beginAskHolding (POST /api/v2/asks/{id}/rewrites), on the auxiliary server",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "ask"],
    on: "aux",
    request: (c) => ({ method: "POST", path: `/api/v2/asks/${c.o.ask}/rewrites`, as: "person" }),
    proof: rewritten,
    eventual: true,
  },
  {
    id: "ask-rewrite-apply",
    site: "api.applyAskRewritePrepared, once the model answered the rewrite (POST /api/v2/asks/{id}/rewrites), on the auxiliary server",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "ask"],
    on: "aux",
    gate: { door: "model", reply: "rewrite" },
    request: (c) => ({ method: "POST", path: `/api/v2/asks/${c.o.ask}/rewrites`, as: "person" }),
    proof: rewritten,
    eventual: true,
  },
  {
    id: "ask-rewrite-failure",
    site: "api.writeAskRewriteFailure, once the model answered no rewrite (POST /api/v2/asks/{id}/rewrites), on the auxiliary server",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "ask"],
    on: "aux",
    gate: { door: "model", reply: "failure" },
    request: (c) => ({ method: "POST", path: `/api/v2/asks/${c.o.ask}/rewrites`, as: "person" }),
    proof: (c) =>
      rowProof(
        "an event of the issue appended after the hold, the rewrite's failure",
        "select 1 from events where id > $1::bigint and issue_key = $2",
        [c.o.events ?? "0", c.o.key ?? ""]
      ),
    eventual: true,
  },
  {
    id: "block-index",
    site: "docs.Service.indexOwedDocument, a version whose 2,002 blocks its upload leaves to reconciliation (docs/block_index.go:1248, 1271 at 7401925d)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "deferred-blocks"],
    send: "first",
    reach: "pass",
    eventual: true,
    request: (c) => ({
      method: "POST",
      path: `/api/v1/issues/${c.o.key}/artifacts`,
      as: "agent",
      body: withActor(c, {
        name: "lock-wait-block-index.md",
        content: deferredBlockMarkdown(),
      }),
    }),
    proof: (_c, answer) => rowProof(
      "the deferred document's latest version indexed and its own owed mark cleared",
      `select 1 from document_block_versions b
       where b.artifact_id = $1::uuid and b.store_owed_at is null
         and b.version = (select max(v.number) from artifact_versions v
                          where v.artifact_id = b.artifact_id and v.markdown is not null)
         and (select count(*) from document_blocks d where d.artifact_id = b.artifact_id) > 2000`,
      [stringMember(member(answer, "artifact"), "id") ?? ""]
    ),
  },
  {
    id: "closed-issue-asks",
    site: "api.sweepClosedIssueAsksPrepared, the close's sweep after its document write commits (api/issue_ask_lifecycle.go:578-579 at 7401925d)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "block-ask"],
    on: "aux",
    gate: { door: "document", point: "after-commit", artifact: (c) => c.o.doc ?? "" },
    request: (c) => ({
      method: "PATCH",
      path: `/api/v1/issues/${c.o.key}`,
      as: "agent",
      body: withActor(c, { status: "done" }),
    }),
    proof: (c) => rowProof(
      "the issue closed and its block ask withdrawn; the close answers only after its final sweep",
      `select 1 from issues i join asks a on a.issue_key = i.key
       where i.key = $1 and i.closed_at is not null and a.block_id = 'lock-wait-question'
         and a.state = 'resolved' and a.resolution->>'kind' = 'withdrawn'`,
      [c.o.key ?? ""]
    ),
  },
  {
    id: "closed-issue-asks-room",
    site: "api.sweepClosedIssueAsksPrepared's askStatesHold, the closed issue's document room (api/issue_ask_lifecycle.go:483-489, 578-579 at 7401925d)",
    lock: "room",
    key: (c) => c.o.doc ?? "",
    setup: ["issue", "block-ask"],
    on: "aux",
    gate: { door: "document", point: "after-commit", artifact: (c) => c.o.doc ?? "" },
    request: (c) => ({
      method: "PATCH",
      path: `/api/v1/issues/${c.o.key}`,
      as: "agent",
      body: withActor(c, { status: "done" }),
    }),
    proof: (c) => rowProof(
      "the issue closed and its block ask withdrawn; the close answers only after its final sweep",
      `select 1 from issues i join asks a on a.issue_key = i.key
       where i.key = $1 and i.closed_at is not null and a.block_id = 'lock-wait-question'
         and a.state = 'resolved' and a.resolution->>'kind' = 'withdrawn'`,
      [c.o.key ?? ""]
    ),
  },
  {
    id: "room-backfill-block-ids",
    site: "docs.backfillBlockIDs, in the run's own envoy-dispatch backfill-block-ids process",
    lock: "room",
    key: (c) => c.o.doc ?? "",
    setup: ["backfill-document"],
    reach: "boot",
    waitingApplication: "short-transactions-backfill",
    request: () => ({ method: "COMMAND", path: "backfill-block-ids", as: "agent" }),
    proof: (c) => rowProof(
      "the backfill's durable block-id repair past the browser's stored update",
      `select 1 from doc_updates where artifact_id = $1::uuid and version > $2::bigint
         and position(convert_to('blockId', 'UTF8') in update) > 0`,
      [c.o.doc ?? "", c.o.browserHead ?? "0"]
    ),
  },
  {
    id: "withdrawals",
    site: "api.recordWithdrawals and withdrawalOwnersHold, the real NATS session's stop answer",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "listener-session", "stop-session", "session-message"],
    on: "aux",
    nats: true,
    request: (c) => ({
      method: "POST",
      path: `/api/v2/agents/${listenerSession(c)}/interrupts`,
      as: "person",
      body: { turn_id: "short-transactions-turn" },
    }),
    proof: (c) => rowProof(
      "the session's message delivery marked withdrawn after its stop answer",
      `select 1 from message_deliveries where message_id = $1::uuid and session_id = $2
         and withdrawn_at is not null`,
      [c.o.message ?? "", listenerSession(c)]
    ),
  },
  {
    id: "issue-ask-repair",
    site: "api.repairIssueAsksOf, a boot's pass over a closed document whose settlement remains owed (api/issue_ask_repair.go:270, 282 at 7401925d)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "unsettleable-closed-document"],
    on: "aux",
    reach: "boot",
    waitingApplication: "short-transactions-ask-repair",
    request: () => ({
      method: "BOOT", path: "boot issue-ask-repair", as: "agent",
      env: { DISPATCH_TEST_HOOKS: "1", PGAPPNAME: "short-transactions-ask-repair" },
    }),
    proof: (c) => rowProof(
      "the closed issue's owed document; the boot only listens once its repair pass has returned",
      `select 1 from issues i join artifacts a on a.issue_key = i.key
         join doc_settlements_pending p on p.artifact_id = a.id
       where i.key = $1 and i.closed_at is not null and a.id = $2::uuid`,
      [c.o.key ?? "", c.o.doc ?? ""]
    ),
  },
  {
    id: "issue-ask-repair-room",
    site: "api.repairIssueAsksOf's repairHold, the closed issue's document room, at a boot (api/issue_ask_repair.go:270, 282 at 7401925d)",
    lock: "room",
    key: (c) => c.o.doc ?? "",
    setup: ["issue", "unsettleable-closed-document"],
    on: "aux",
    reach: "boot",
    waitingApplication: "short-transactions-ask-repair",
    request: () => ({
      method: "BOOT", path: "boot issue-ask-repair-room", as: "agent",
      env: { DISPATCH_TEST_HOOKS: "1", PGAPPNAME: "short-transactions-ask-repair" },
    }),
    proof: (c) => rowProof(
      "the closed issue's owed document; the boot only listens once its repair pass has returned",
      `select 1 from issues i join artifacts a on a.issue_key = i.key
         join doc_settlements_pending p on p.artifact_id = a.id
       where i.key = $1 and i.closed_at is not null and a.id = $2::uuid`,
      [c.o.key ?? "", c.o.doc ?? ""]
    ),
  },
  {
    id: "room-last-actor",
    site: "docs.persistLastActor, a live browser room's final edit source at the issue's close",
    lock: "room",
    key: (c) => c.o.doc ?? "",
    setup: ["issue", "block-ask", "last-actor-room"],
    on: "aux",
    waitingApplication: "short-transactions-last-actor",
    gate: { door: "document", point: "after-first-append", artifact: (c) => c.o.doc ?? "" },
    eventual: true,
    proofBeforeAnswer: true,
    request: (c) => ({
      method: "PATCH", path: `/api/v1/issues/${c.o.key}`, as: "agent",
      body: withActor(c, { status: "done" }),
    }),
    proof: (c) => rowProof(
      "the closing room's latest browser editor written onto its pending-settlement row after release",
      `select 1 from doc_settlements_pending where artifact_id = $1::uuid
         and xmin::text <> $2 and last_actor->>'id' = $3 and last_actor->>'kind' = 'user'`,
      [c.o.doc ?? "", c.o.lastActorXid ?? "", c.login]
    ),
  },
  {
    id: "room-history-replaced",
    site: "docs.historyReplacedUnderLock, a paused process's live room catching up after another process folded its history",
    lock: "room",
    key: (c) => c.o.doc ?? "",
    setup: ["issue", "replaced-history-room"],
    // The resumed process's follower takes the room on the notifications its pause held, so its
    // catch-up is a pass's work, not a request's.
    reach: "pass",
    waitingApplication: REPLACED_HISTORY_APPLICATION,
    eventual: true,
    request: (c) => ({ method: "RESUME", path: `resume ${c.o.pausedPid ?? ""}`, as: "agent" }),
    proof: historyReplacedClosed,
  },
  {
    id: "undeliverable-mention",
    site: "api.settleUndeliverableMention, the maintenance sweep's settle of an owed mention attempt whose comment no longer holds its mention (api/delivery_sweep.go:575 at 7401925d)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "undeliverable-mention"],
    on: "aux",
    reach: "boot",
    waitingApplication: MAINTENANCE_APPLICATION,
    eventual: true,
    request: () => ({
      method: "BOOT",
      path: "boot undeliverable-mention",
      as: "agent",
      env: {
        DISPATCH_TEST_HOOKS: "1",
        DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL: "2s",
        PGAPPNAME: MAINTENANCE_APPLICATION,
      },
    }),
    proof: (c) => rowProof(
      "the attempt failed with its cause, and its comment.delivery receipt appended after the hold",
      `select 1 from comment_deliveries d
       where d.comment_id = $1::uuid and d.target = $2 and d.attempt = $3::int and d.state = 'failed'
         and d.error = 'not sent: the comment no longer mentions this target'
         and exists (select 1 from events e where e.id > $4::bigint and e.type = 'comment.delivery'
                       and e.payload->>'comment_id' = $1::text and e.payload->>'state' = 'failed')`,
      [c.o.comment ?? "", `session:${listenerSession(c)}`, c.o.attempt ?? "", c.o.events ?? "0"]
    ),
  },
  {
    id: "deployed-event",
    site: "delivery.recordDeployedEvent in the real delivery reconcile (delivery/deployed.go:135-136 at 7401925d)",
    lock: "owner", key: issueKey, setup: ["issue", "github-deployed"], reach: "boot", eventual: true,
    waitingApplication: "short-transactions-deployed",
    request: (c) => githubWaitBoot(c, false),
    proof: (c) => rowProof("the shipped pull request marked with its issue.deployed event after release",
      `select 1 from delivery_pull_requests p where p.repo=$1 and p.number=$2::int and p.deployed_event_at is not null
       and exists(select 1 from events e where e.id>$3::bigint and e.issue_key=$4 and e.type='issue.deployed'
                  and e.payload->>'number'=$2::text)`,
      [c.o.githubRepo ?? "", c.o.githubNumber ?? "", c.o.events ?? "0", c.o.key ?? ""]),
  },
  {
    id: "pr-close-record",
    site: "prclose.Closer.recordClose in the real delivery reconcile's close pass (prclose/records.go:306-307 at 7401925d)",
    lock: "owner", key: issueKey, setup: ["issue", "github-close"], reach: "boot", eventual: true,
    waitingApplication: "short-transactions-pr-close",
    request: (c) => githubWaitBoot(c, true),
    proof: (c) => rowProof("the recovered close marked closed with its issue.pull_request_closed event after release",
      `select 1 from pull_request_closes p where p.repo=$1 and p.number=$2::int and p.closed_at is not null
       and exists(select 1 from events e where e.id>$3::bigint and e.issue_key=$4 and e.type='issue.pull_request_closed'
                  and e.payload->>'number'=$2::text)`,
      [c.o.githubRepo ?? "", c.o.githubNumber ?? "", c.o.events ?? "0", c.o.key ?? ""]),
  },
  {
    id: "room-forget-compaction",
    site: "docs.forgetCompactionCandidate, a sweep paused before its candidate check (docs/compaction_sweep.go:134 at 7401925d)",
    lock: "room", key: (c) => c.o.doc ?? "",
    setup: ["issue", "compaction-sweep-room"],
    // The separate compaction pool deliberately overrides the process's PGAPPNAME.
    waitingApplication: "dispatch-compaction",
    eventual: true,
    request: (c) => ({
      method: "DELETE",
      path: `/api/v1/artifacts/${c.o.doc}/_test/live-write-pauses/compaction-sweep-before-check`, as: "agent",
    }),
    proof: (c) => {
      const log = readIfPresent(`${process.env.ST_BOOT_WORK ?? ""}/logs/boot-forget-compaction.log`) ?? "";
      return {
        what: "the parked compaction sweep completed its pass after the room hold was released",
        answered: log.slice(Number(c.o.sweepLogOffset ?? 0)).split("\n").some((line) =>
          line.includes('msg="dispatch: document compaction sweep"') && /\bforgotten=0\b/.test(line)),
      };
    },
  },
  {
    id: "outbox-settle-abandoned",
    site: "outbox.mentionComment.settleAbandoned in a real NATS outbox scan (outbox/mentions.go:1116-1129 at 7401925d)",
    lock: "owner", key: issueKey,
    setup: ["issue", "listener-session", "abandoned-mention"],
    reach: "boot", nats: true, eventual: true, waitingApplication: "short-transactions-abandoned",
    request: (c) => ({
      method: "BOOT", path: "boot abandoned-mention outbox", as: "agent",
      env: { BASELINE_NATS_URL: c.o.natsURL ?? "", BASELINE_ENVOY_URL: c.o.listenerURL ?? "",
        ENVOY_ACCOUNT_TOKEN_FILE: c.o.listenerIdentity ?? "", PGAPPNAME: "short-transactions-abandoned" },
    }),
    proof: (c) => rowProof("the outbox settled the abandoned attempt, appended its receipt, and published the comment",
      `select 1 from comment_deliveries d where d.comment_id=$1::uuid and d.target=$2 and d.state='failed'
        and d.error='the outbox published the comment''s own copy instead; the send was abandoned'
        and exists(select 1 from events e where e.id>$3::bigint and e.type='comment.delivery'
                    and e.payload->>'comment_id'=$1::text and e.payload->>'state'='failed')
        and exists(select 1 from events e where e.id=$4::bigint and e.published_at is not null)`,
      [c.o.comment ?? "", `session:${listenerSession(c)}`, c.o.events ?? "0", c.o.commentEvent ?? "0"]),
  },
  {
    id: "source-reindex",
    site: "refs.ReindexOwed (refs/rebuild.go:799, 808), the running refs forms drain",
    lock: "owner", key: issueKey, setup: ["issue", "comment"], afterHold: ["owed-source"],
    reach: "boot", eventual: true,
    request: () => ({ method: "GET", path: "/healthz", as: "agent" }),
    proof: (c) => rowProof("the forms drain settled the comment's staged owed row",
      "select 1 where not exists (select 1 from refs_store_forms_owed where kind='comment' and id=$1::uuid)",
      [c.o.comment ?? ""]),
  },
  {
    id: "scope-reindex",
    site: "refs.ReindexScopeSource (refs/rebuild.go:960, 969), the running grammar scope drain",
    lock: "owner", key: issueKey, setup: ["issue", "block-ask", "comment"], afterHold: ["owed-scope"],
    reach: "boot", eventual: true,
    request: () => ({ method: "GET", path: "/healthz", as: "agent" }),
    proof: (c) => rowProof("the scope drain settled its debt and restored the comment's question edge",
      `select 1 from refs r join asks a on r.to_kind='ask' and r.to_id=a.id::text
       where r.from_kind='comment' and r.from_id=$1 and a.issue_key=$2
         and a.block_id='lock-wait-question'
         and not exists(select 1 from refs_grammar_owed where kind='scope' and id=$3::uuid)`,
      [c.o.comment ?? "", c.o.key ?? "", c.o.doc ?? ""]),
  },
  {
    id: "item-block-index",
    site: "refs.IndexOwedItemBlocks (refs/item_blocks.go:1210, 1215), the running block-index drain",
    lock: "owner", key: issueKey, setup: ["issue", "comment"], afterHold: ["owed-item-blocks"],
    reach: "boot", eventual: true,
    request: () => ({ method: "GET", path: "/healthz", as: "agent" }),
    proof: (c) => rowProof("the block-index drain indexed the comment and cleared its staged debt",
      "select 1 from comment_block_state where comment_id=$1::uuid and owed_at is null and revision>0",
      [c.o.comment ?? ""]),
  },
  {
    id: "edit-notice",
    site: "docs.Service.sendEditNotice (docs/edit_notices.go:297, 302), the running edit-notice sweep",
    lock: "owner", key: issueKey, setup: ["issue"], afterHold: ["due-edit-notice"],
    reach: "boot", eventual: true,
    request: () => ({ method: "GET", path: "/healthz", as: "agent" }),
    proof: (c) => rowProof("the edit-notice sweep claimed the notice and appended artifact.human_edited",
      `select 1 from events where id>$2::bigint and issue_key=$1 and type='artifact.human_edited'
         and not exists(select 1 from document_edit_notices where artifact_id=$3::uuid)`,
      [c.o.key ?? "", c.o.events ?? "0", c.o.doc ?? ""]),
  },
  {
    id: "reference-excerpt",
    site: "docs.Service.recordReconciledExcerpts (docs/reference_excerpts.go:959, 964), the running excerpt reconciliation",
    lock: "owner", key: issueKey, setup: ["issue", "excerpt-document"], afterHold: ["owed-excerpt"],
    reach: "boot", eventual: true,
    request: () => ({ method: "GET", path: "/healthz", as: "agent" }),
    proof: (c) => rowProof("the excerpt reconciliation restored the citing document's excerpt stamp",
      `select 1 from refs where from_kind='artifact' and from_id=$1 and to_kind='issue' and to_id=$2
         and excerpt_version=$3::integer`,
      [c.o.excerptDocument ?? "", c.o.key ?? "", c.o.excerptVersion ?? ""]),
  },
  {
    id: "decision-step-catch-up",
    site: "docs.DecisionStep.catchUpAsk (docs/decision_step_catch_up.go:285, 303), the running decisions step",
    lock: "owner", key: issueKey, setup: ["issue", "ask"], afterHold: ["unstated-ask-event"],
    reach: "boot", eventual: true, waitingApplication: "short-transactions-catch-up",
    request: () => ({ method: "BOOT", path: "boot decisions catch-up", as: "agent",
      env: { PGAPPNAME: "short-transactions-catch-up" } }),
    proof: (c) => rowProof("the decisions step stated the staged older-writer event on the ask's node",
      "select 1 from graph_tuples where from_kind='ask' and from_id=$1 and source_event=$2::bigint",
      [c.o.ask ?? "", c.o.catchUpEvent ?? "0"]),
  },
  {
    id: "document-window",
    site: "docs.Service.windowDrift, document arm (docs/block_index.go:658,1277), the running block-index tick",
    lock: "owner", key: issueKey, setup: ["issue"], afterHold: ["owed-document-windows"],
    reach: "boot", eventual: true,
    request: () => ({ method: "GET", path: "/healthz", as: "agent" }),
    proof: (c) => rowProof("the block-index tick rewrote the document's windows and cleared its debt",
      "select 1 from document_block_versions where artifact_id=$1::uuid and version is not null and windows_owed_at is null",
      [c.o.doc ?? ""]),
  },
];

/**
 * historyReplacedClosed proves the replaced-history site's work, which writes no row: the resumed
 * process logged that it closed the document's room once its read under the room lock confirmed
 * the history replaced (closeReplaced, the same line at 605c67fb), in its own log among the
 * harness's logs (ST_BOOT_WORK, the work directory short-transactions.sh hands the phase).
 */
function historyReplacedClosed(c: SiteContext): SiteProof {
  const log = readIfPresent(`${process.env.ST_BOOT_WORK ?? ""}/logs/boot-room-history-replaced.log`) ?? "";
  const closed = log
    .split("\n")
    .some(
      (line) =>
        line.includes('msg="dispatch: closed a document room whose stored history was replaced"') &&
        line.includes(`room=${c.o.doc ?? ""}`)
    );
  return {
    what: "the resumed process's log line that it closed the document's room, its stored history replaced",
    answered: c.o.doc !== undefined && closed,
  };
}

/** Loopback GitHub answers for the real reconcile/close loops; never contacts a repository. */
function githubWaitServer(c: SiteContext, name: SetupName, record: WaitRecord, resources: SiteResources): void {
  const repo = "short-transactions/lock-waits";
  const number = 100000 + (crypto.getRandomValues(new Uint32Array(1))[0] ?? 1) % 100000000;
  const sha = "a".repeat(40);
  const permissions = { actions: "read", contents: "read", metadata: "read", pull_requests: "write", issues: "write" };
  const installation = { id: 7, app_id: 17, app_slug: "short-transactions", permissions };
  const repository = { id: 71, full_name: repo, name: "lock-waits", owner: { login: "short-transactions" } };
  c.o.githubRepo = repo;
  c.o.githubNumber = String(number);
  const server = Bun.serve({
    hostname: "127.0.0.1", port: 0,
    fetch: async (request) => {
      const path = new URL(request.url).pathname;
      let status = 200;
      let body: unknown;
      if (path === "/app") body = { id: 17, slug: "short-transactions" };
      else if (path === `/repos/${repo}/installation` || path === "/app/installations/7") body = installation;
      else if (path === "/app/installations") body = [{ ...installation, account: { login: "short-transactions" } }];
      else if (path === "/search/issues") body = { total_count: 0, incomplete_results: false, items: [] };
      else if (path === "/app/installations/7/access_tokens" && request.method === "POST") {
        const asked = parseJSON(await request.text());
        body = { token: "short-transactions-loopback-token", expires_at: new Date(Date.now() + 3600000).toISOString(),
          permissions: member(asked, "permissions") ?? permissions, repositories: [repository] };
        status = 201;
      } else if (path === "/installation/repositories") body = { total_count: 1, repositories: [repository] };
      else if (path === `/repos/${repo}`) body = { ...repository, archived: false, disabled: false };
      else if (path === `/repos/${repo}/pulls/${number}`) {
        body = {
          number, state: "closed", merged: name === "github-deployed",
          merged_at: name === "github-deployed" ? new Date().toISOString() : null,
          closed_at: new Date().toISOString(), locked: false, title: `${c.o.key} recipe lock wait`,
          body: `dispatch://${c.o.key}`, html_url: `https://github.com/${repo}/pull/${number}`,
          head: { sha, ref: c.o.key, repo: { full_name: repo } },
          base: { ref: "main", repo: { full_name: repo, archived: false } },
          user: { login: "short-transactions" }, merge_commit_sha: sha, additions: 1, deletions: 0,
          created_at: new Date(Date.now() - 3600000).toISOString(), updated_at: new Date().toISOString(),
        };
      } else if (path === `/repos/${repo}/issues/${number}/events`) {
        body = [{ id: 81, event: "closed", created_at: new Date().toISOString(),
          actor: { login: "short-transactions[bot]", type: "Bot" } }];
      } else if (/\/actions\/workflows\/.+\/runs$/.test(path) || /\/actions\/runs$/.test(path)) {
        body = { total_count: 0, workflow_runs: [] };
      } else if (path.endsWith("/commits") || path.endsWith("/comments")) body = [];
      else { status = 404; body = { message: "No loopback fixture answer for this GitHub read" }; }
      record.setup.push({ name, status,
        detail: `staged: GitHub ${request.method} ${path} answered ${status}, because the drive must not read or change a real repository` });
      return Response.json(body, { status, headers: {
        "x-ratelimit-resource": "core", "x-ratelimit-limit": "5000", "x-ratelimit-remaining": "4900",
        "x-ratelimit-reset": String(Math.floor(Date.now() / 1000) + 3600),
      } });
    },
  });
  resources.cleanups.push(() => { server.stop(true); });
  const key = generateKeyPairSync("rsa", { modulusLength: 2048,
    publicKeyEncoding: { type: "spki", format: "pem" }, privateKeyEncoding: { type: "pkcs1", format: "pem" } });
  c.o.githubURL = `http://127.0.0.1:${server.port}`;
  c.o.githubPEM = Buffer.from(key.privateKey).toString("base64");
}

/** Boot the real delivery loop using only the loopback fixture's throwaway App identity. */
function githubWaitBoot(c: SiteContext, close: boolean): SiteRequest {
  return {
    method: "BOOT", path: close ? "boot PR close recorder" : "boot deployed event recorder", as: "agent",
    env: {
      DISPATCH_TEST_HOOKS: "1", DISPATCH_TEST_RECONCILE_AT_START: "1", DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL: "2s",
      DISPATCH_APP_CLIENT_ID: "short-transactions", DISPATCH_APP_PEM_B64: c.o.githubPEM ?? "",
      DISPATCH_GITHUB_API_BASE: c.o.githubURL ?? "", ...(close ? { DISPATCH_CLOSE_PULL_REQUESTS: "on" } : {}),
      PGAPPNAME: close ? "short-transactions-pr-close" : "short-transactions-deployed",
    },
  };
}

/** settledAttempt proves a delivery's write: the attempt its answer names, no longer pending. */
function settledAttempt(_c: SiteContext, answer: unknown): SiteProof {
  const state = stringMember(answer, "state") ?? "";
  return {
    what: `an attempt the answer names settled (${state || "no state"})`,
    answered: state !== "" && state !== "pending",
  };
}

/** rewritten proves a rewrite's write: the ask's question is the stand-in model's rewrite. */
function rewritten(c: SiteContext): SiteProof {
  return rowProof(
    "the ask's question rewritten to the stand-in model's rewrite",
    "select 1 from asks where id = $1::uuid and question = $2",
    [c.o.ask ?? "", LOCK_WAIT_REWRITE]
  );
}

/** threadRead proves a read mark of the person's thread: its read_through moved to the one sent. */
function threadRead(c: SiteContext): SiteProof {
  return rowProof(
    "the person's read mark of the thread in user_threads",
    "select 1 from user_threads where login = $1 and thread_id = $2::uuid and read_through >= $3::timestamptz - interval '1 second'",
    [c.login, c.o.thread ?? "", c.o.readThrough ?? ""]
  );
}

/**
 * Every moved wait without an implemented real-process drive remains listed here. There are no
 * named-test exceptions: this list prevents a complete passing verdict. Source locations below
 * name the inventory at 7401925d; a shared helper does not hide its distinct loop entry points.
 */
const UNDRIVEN_SITES: UndrivenSite[] = [];

/** LockPlan is the lock-wait phase every run of a comparison runs, which inputs.json holds. */
interface LockPlan {
  /** The driven sites, each with the lock its holder takes, in the order the phase drives them. */
  sites: { id: string; lock: LockKind; expected_answer?: ExpectedAnswer }[];
  /** The sites no request reaches, each with its reason (UNDRIVEN_SITES). */
  not_driven: { id: string; reason: string }[];
  /** How long the holder keeps the lock after the watch saw the work reach it. */
  hold_after_reached_s: number;
  /** The longest the holder waits for a request to reach the lock before it gives up. */
  reach_limit_s: number;
  /** The same for the cursor, whose sweep passes start at least a minute apart. */
  pass_reach_limit_s: number;
  /** The same for a site a second boot of the server reaches (Site.reach "boot"). */
  boot_reach_limit_s: number;
  /**
   * The longest the phase waits, after the release, for the cursor's work or a site's eventual
   * proof (Site.eventual) to complete, and for a second boot to listen.
   */
  complete_limit_s: number;
  /** A command visits every document; its target is early, but the command must also exit 0. */
  command_complete_limit_s: number;
  /**
   * The longest the replaced-history site waits for the measured server's compaction queue to fold
   * the rows it wrote past the paused room's cursor (Site setup "replaced-history-room").
   */
  fold_limit_s: number;
  /** The interval of the watch's reads of what waits on the holder. */
  poll_ms: number;
}

/**
 * The plan. A request reaches its lock within a round trip, so 20 s is ample; the sweep's passes
 * start at least a minute apart (api's suggestionOutcomeSchedule), so a pass can take a minute to
 * reach the cursor, and it judges an event no sooner than a minute after it was written, so its
 * cursor can take two minutes past the release to pass the event that woke it. A second boot
 * reaches R25's fix just before its ask repair and its listen, after everything a boot does
 * before serving: the base's first boot of the fixture listened 106 s after it started, its ask
 * repair a tenth of a second before, so five minutes is ample. Eight seconds past the reach keeps a
 * waiter inside a transaction open past R2's 5 s and R3's first read of it. A compaction queue
 * checks a noted document compactTail (2 minutes) after its note and folds once 16 rows after the
 * first have left that tail (compactMinRows), so five minutes holds the replaced-history site's
 * fold with room for the queue's backoff.
 */
const LOCK_PLAN: LockPlan = {
  sites: SITES.map(({ id, lock, expectedAnswer }) => ({
    id, lock, ...(expectedAnswer === undefined ? {} : { expected_answer: expectedAnswer }),
  })),
  not_driven: UNDRIVEN_SITES.map(({ id, reason }) => ({ id, reason })),
  hold_after_reached_s: 8,
  reach_limit_s: 20,
  pass_reach_limit_s: 150,
  boot_reach_limit_s: 300,
  complete_limit_s: 240,
  command_complete_limit_s: 3600,
  fold_limit_s: 300,
  poll_ms: 100,
};

/** The application names of the lock-wait phase's own sessions. */
const HOLDER_APPLICATION = "short-transactions-holder";
const WATCH_APPLICATION = "short-transactions-watch";

/** The session the phase's agent writes name as their actor. */
const LOCK_WAIT_SESSION = "short-transactions-lock-waits";

/** The Verification document of the check-result sites: one check, k1, which a result names. */
const LOCK_WAIT_VERIFICATION =
  ':::check{#k1 surface="cli" run="bun test" negative_control="Hold the lock inside the transaction and watch the wait fail."}\n' +
  "A write waits for its lock before its transaction begins.\n" +
  ":::\n";

/** One more paragraph than the in-request block-index bound, plus the heading. */
function deferredBlockMarkdown(): string {
  return "# Deferred blocks\n\n" +
    Array.from({ length: 2001 }, (_, index) => `Paragraph ${index + 1}.`).join("\n\n") + "\n";
}

/** The result the check-result sites record against k1, as a Legion implementer records one. */
const LOCK_WAIT_RESULT = {
  check: "k1",
  role: "implementer",
  verdict: "pass",
  commit: "5".repeat(40),
  negative_control: "Held the lock inside the transaction and the wait failed.",
};

/** The decision block the decision-keep site keeps, and the decisions document that holds it. */
const LOCK_WAIT_DECISION = "d1";
const LOCK_WAIT_DECISIONS = `:::decision{#${LOCK_WAIT_DECISION}}\nA write waits for its lock before its transaction begins.\n:::\n`;

/**
 * The pre-mortem the premortem-convert site converts: every section api.parsePremortem asks for
 * (the verdict, risk 0 with its early warning and prevention, and the two closing sections).
 */
const LOCK_WAIT_PREMORTEM = [
  "# Pre-mortem: a write behind a held lock",
  "",
  "## Verdict (confidence: high)",
  "",
  "The write waits for its lock before its transaction begins.",
  "",
  "## Risk 0, the most likely: the wait holds a transaction open",
  "",
  "- **Early warning:** a transaction older than one try while the lock is held.",
  "- **Prevention:** wait at session level, then begin.",
  "",
  "## What a world-class implementation looks like",
  "",
  "Every lock wait outside every transaction.",
  "",
  "## The smallest first slice that proves the model",
  "",
  "One write behind one held lock.",
  "",
].join("\n");

/** RecipeSession is a backend of the recipe's own, whose transactions are none of the server's. */
interface RecipeSession {
  role: "holder" | "watch" | "stage";
  pid: number;
  backend_start_us: number;
  application_name: string;
}

/** Mark is one moment of a wait, on the wall clock and on the phase's monotonic clock. */
interface Mark {
  what: string;
  t_us: number;
  mono_ms: number;
}

/**
 * Waiter is one transaction the watch saw waiting on the holder (pg_blocking_pids names it): its
 * backend and the vxid it held at that read, and the first and last reads that saw it there.
 */
interface Waiter {
  pid: number;
  backend_start_us: number;
  vxid: string;
  application_name: string;
  wait_event: string;
  query: string;
  /** The statement's database timestamp, including the first try before later try vxids. */
  query_start_us?: number;
  first_us: number;
  last_us: number;
  sightings: number;
}

/** WaitRecord is what lock-waits.json keeps of one driven site. */
interface WaitRecord {
  id: string;
  site: string;
  /** The holder's lock and statement and its arguments, and the transaction it holds a row in. */
  holder: { lock: LockKind; statement: string; args: string[]; vxid: string };
  /** Each setup request, made before the hold, and what it answered. */
  setup: { name: SetupName; status: number; detail: string }[];
  /** The real request that reaches the site. */
  request: { method: string; path: string; as: "agent" | "person" };
  /** setup, held, sent, answered, reached, released and completed, as they happened. */
  marks: Mark[];
  /**
   * How the watch saw the work reach the lock: a transaction queued behind the holder, or (the
   * cursor alone) a call of the cursor's lock statement that ended while the holder held the row,
   * which took nothing and went on without waiting.
   */
  reached: { how: "blocked waiter" | "skipped attempt"; t_us: number; mono_ms: number } | null;
  /** From the hold to the release, on the monotonic clock. */
  held_ms: number | null;
  /** pg_stat_statements' calls of the cursor's lock statement at the hold and the release. */
  cursor_calls: { at_hold: number; at_release: number } | null;
  waiters: Waiter[];
  polls: number;
  /** The request's answer; for one not 2xx, its code and the first 500 characters of its body. */
  answer: {
    status: number;
    code?: string;
    error?: string;
    body?: string;
    sent_us: number;
    end_us: number;
  } | null;
  /** Whether the work finished as it does today: its proof, read once the lock was released. */
  completion: { ok: boolean; detail: string; t_us: number } | null;
  /** What went wrong that the fields above do not show. */
  failures: string[];
}

interface LockWaitsFile {
  version: number;
  plan: LockPlan;
  database: string;
  started_us: number;
  ended_us: number;
  sessions: RecipeSession[];
  waits: WaitRecord[];
  failures: string[];
}

const LOCK_WAITS_VERSION = 2;

/** connect opens a pool of one connection on conninfo, so every statement runs on one backend. */
function connect(conninfo: Conninfo): SQL {
  return new SQL({
    hostname: conninfo.host,
    port: conninfo.port,
    username: conninfo.user,
    password: conninfo.password,
    database: conninfo.dbname,
    max: 1,
    idleTimeout: 0,
    connectionTimeout: 30,
  });
}

/** nameSession names sql's backend application for role and answers its identity. */
async function nameSession(
  sql: SQL,
  role: RecipeSession["role"],
  application: string
): Promise<RecipeSession> {
  await sql`select set_config('application_name', ${application}, false)`;
  const session = await sessionOf(sql);
  if (session.application_name !== application) {
    throw new Error(`the ${role} session is named ${JSON.stringify(session.application_name)}`);
  }
  return { ...session, role };
}

async function sessionOf(sql: SQL): Promise<Omit<RecipeSession, "role">> {
  const rows: { pid: number; backend_start_us: number; application_name: string }[] = await sql`
    select pid, (extract(epoch from backend_start) * 1000000)::float8 as backend_start_us,
           coalesce(application_name, '') as application_name
    from pg_stat_activity where pid = pg_backend_pid()`;
  const row = rows[0];
  if (row === undefined) throw new Error("pg_stat_activity holds no row of this session");
  return row;
}

/** editRequest is the edit the load and the lock waits send: one revision line to the next. */
function editRequest(
  artifactID: string,
  revision: number,
  summary: string,
  session: string
): { method: string; path: string; body: unknown } {
  return {
    method: "POST",
    path: `/api/v1/artifacts/${artifactID}/edits`,
    body: {
      ops: [{ op: "replace", find: revisionToken(revision), with: revisionToken(revision + 1) }],
      summary,
      actor: actor(session),
    },
  };
}

/** lockWaitMarkdown is the spec of a setup's issue: a title and the revision line an edit moves. */
function lockWaitMarkdown(id: string): string {
  return `# Lock wait ${id}\n\n${revisionToken(0)}\n`;
}

/**
 * reachLimitS is how long the phase gives a site's work to reach its held lock: a pass's limit
 * for the cursor, a boot's for a site a second boot reaches, and a round trip's otherwise.
 */
function reachLimitS(plan: LockPlan, id: string, lock: LockKind): number {
  if (lock === "cursor") return plan.pass_reach_limit_s;
  const reach = SITES.find((site) => site.id === id)?.reach;
  if (reach === "pass") return plan.pass_reach_limit_s;
  return reach === "boot" ? plan.boot_reach_limit_s : plan.reach_limit_s;
}

function answerProblems(record: WaitRecord, expected?: ExpectedAnswer): string[] {
  const status = record.answer?.status ?? 0;
  if (expected === undefined) {
    return status >= 200 && status < 300 ? [] : [
      `its request answered ${record.answer === null ? "nothing" : `${status}${record.answer.code ? ` ${record.answer.code}` : ""}${record.answer.error ? ` (${record.answer.error})` : ""}`}, not 2xx`,
    ];
  }
  const problems: string[] = [];
  if (status !== expected.status) {
    problems.push(`its request answered ${status}, not the expected ${expected.status}: ${expected.reason}`);
  }
  const answer = record.answer;
  const starts = record.waiters
    .map((waiter) => waiter.query_start_us)
    .filter((start): start is number =>
      typeof start === "number" && Number.isFinite(start) && answer !== null && start >= answer.sent_us);
  if (answer === null || starts.length === 0) {
    problems.push("its bounded refusal has no recorded waiting-query start");
  } else {
    const waitedMs = (answer.end_us - Math.min(...starts)) / 1000;
    if (waitedMs < expected.wait_ms) {
      problems.push(`its bounded refusal answered after ${waitedMs} ms, before the ${expected.wait_ms} ms wait bound`);
    }
  }
  return problems;
}

/**
 * waitProblems is why a wait's record does not show its work reaching the held lock while the
 * holder held it more than 5 s, and that work then answering and completing as it does today. It
 * is empty for a wait that was driven whole. The phase's status and the analysis both read it.
 */
function waitProblems(record: WaitRecord, plan: LockPlan): string[] {
  const problems = [...record.failures];
  if (record.reached === null) {
    problems.push(
      `no work reached the lock within ${reachLimitS(plan, record.id, record.holder.lock)} s of its hold`
    );
  }
  if (record.held_ms === null || record.held_ms <= LONG_US / 1000) {
    problems.push(
      `the holder held the lock ${record.held_ms === null ? "for no measured time" : `${Math.round(record.held_ms)} ms`}, not more than 5 s`
    );
  }
  problems.push(...answerProblems(record, plan.sites.find((site) => site.id === record.id)?.expected_answer));
  if (record.completion?.ok !== true) {
    problems.push(`its work did not complete: ${record.completion?.detail ?? "nothing was read"}`);
  }
  return problems;
}

/** What every wait of one phase shares. */
interface Phase {
  url: string;
  bearer: Credential;
  person: Credential;
  plan: LockPlan;
  holder: SQL;
  watch: SQL;
  stats: SQL;
  /** The administrative login, on the run's copy, for explicitly recorded staged preconditions. */
  stage: SQL;
  sessions: RecipeSession[];
  database: string;
  context: Omit<SiteContext, "o">;
  /** The program that boots a second server under test on the run's database (bootServer). */
  bootScript: string | undefined;
  /** The real Envoy listener of the phase (--listener-url), where a site registers its session. */
  listenerUrl: string | undefined;
  natsUrl: string | undefined;
  listenerIdentity: string | undefined;
  /** The doors of the auxiliary server's listener and model calls, null without --listener-url. */
  gate: ListenerGate | null;
  model: StandInModel | null;
  /** The auxiliary server, once a site booted it (auxServer). */
  aux: AuxServer | null;
  auxStarts: number;
}

/**
 * runLockWaits drives each site of the inputs' plan in turn (driveSite), from two sessions of its
 * own on the run's database: the holder, which takes each lock, and the watch, which reads what
 * waits on the holder. The agent's writes name LOCK_WAIT_SESSION as their actor; the person's are
 * the fixture's person, signed in at the dev sign-in route. The statement statistics come from
 * --stats-env's database, where pg_stat_statements is installed. It writes lock-waits.json whole
 * once every site has ended, and exits 0 only when every driven site was driven whole
 * (waitProblems); the plan's sites no request reaches are listed there and fail nothing. A site
 * whose work a second boot does (Site.reach "boot") boots the server under test again through
 * --boot-script, which short-transactions.sh writes (bootServer).
 */
async function runLockWaits(flags: Flags): Promise<number> {
  refuseUnknown(flags, [
    "--url",
    "--token-env",
    "--database-env",
    "--stats-env",
    "--inputs",
    "--fixture",
    "--out",
    "--boot-script",
    "--listener-url",
    "--nats-url",
    "--listener-token-file",
  ]);
  const url = required(flags, "--url").replace(/\/+$/, "");
  const bearer = { bearer: secretFrom(flags, "--token-env") };
  const database = parseConninfo(secretFrom(flags, "--database-env"));
  const statistics = parseConninfo(secretFrom(flags, "--stats-env"));
  const inputs = readJSON<Inputs>(required(flags, "--inputs"));
  const fixture = readJSON<Fixture>(required(flags, "--fixture"));
  const out = required(flags, "--out");
  const bootScript = optional(flags, "--boot-script");
  const listenerUrl = optional(flags, "--listener-url")?.replace(/\/+$/, "");
  const natsUrl = optional(flags, "--nats-url");
  const listenerIdentity = optional(flags, "--listener-token-file");
  if (fixture.fingerprint !== inputs.fixture_fingerprint) {
    throw new InputError("the inputs name another fixture than --fixture holds");
  }
  const plan = inputs.lock_waits;
  const unknown = plan.sites
    .filter(({ id, lock }) => !SITES.some((site) => site.id === id && site.lock === lock))
    .map(({ id }) => id);
  if (unknown.length > 0) {
    throw new InputError(
      `the inputs' plan names sites this recipe has none of: ${unknown.join(", ")}`
    );
  }
  const booted = plan.sites.filter(
    ({ id }) => SITES.find((site) => site.id === id)?.reach === "boot"
  );
  if (booted.length > 0 && bootScript === undefined) {
    throw new InputError(
      `the inputs' plan holds sites a second boot reaches (${booted.map(({ id }) => id).join(", ")}), which need --boot-script`
    );
  }
  const aux = plan.sites.filter(({ id }) => SITES.find((site) => site.id === id)?.on === "aux");
  if (aux.length > 0 && (bootScript === undefined || listenerUrl === undefined)) {
    throw new InputError(
      `the inputs' plan holds sites the auxiliary server reaches (${aux.map(({ id }) => id).join(", ")}), which need --boot-script and --listener-url`
    );
  }
  const gate = listenerUrl === undefined ? null : startListenerGate(listenerUrl);
  const model = listenerUrl === undefined ? null : startStandInModel();
  const person = { cookie: await signIn(url, fixture.person) };
  const holder = connect(database);
  const watch = connect(database);
  const stats = connect(statistics);
  const stage = connect({ ...statistics, dbname: database.dbname });
  try {
    const sessions = [
      await nameSession(holder, "holder", HOLDER_APPLICATION),
      await nameSession(watch, "watch", WATCH_APPLICATION),
      await nameSession(stage, "stage", "short-transactions-staging"),
    ];
    const named: { name: string }[] = await watch`select current_database() as name`;
    const file: LockWaitsFile = {
      version: LOCK_WAITS_VERSION,
      plan,
      database: named[0]?.name ?? "",
      started_us: nowMicros(),
      ended_us: 0,
      sessions,
      waits: [],
      failures: [],
    };
    const phase: Phase = {
      url,
      bearer,
      person,
      plan,
      holder,
      watch,
      stats,
      stage,
      sessions,
      database: file.database,
      context: {
        session: LOCK_WAIT_SESSION,
        login: fixture.person.trim().toLowerCase(),
        project: fixture.project,
        otherProject: fixture.projects.find((key) => key !== fixture.project) ?? fixture.project,
      },
      bootScript,
      listenerUrl,
      natsUrl,
      listenerIdentity,
      gate,
      model,
      aux: null,
      auxStarts: 0,
    };
    try {
      for (const { id } of plan.sites) {
        const site = SITES.find((candidate) => candidate.id === id) as Site;
        const record = await driveSite(phase, site);
        file.waits.push(record);
        // A later site can wait for a natural claim lapse or compaction. Preserve completed-site
        // evidence if the enclosing process is interrupted before the final record is written.
        writeFileSync(out, canonical(file));
        const problems = waitProblems(record, plan);
        console.log(
          `${problems.length === 0 ? "ok  " : "FAIL"} ${id}: reached ${record.reached?.how ?? "never"}, held ${Math.round(record.held_ms ?? 0)} ms, ${record.waiters.length} waiting transactions, answered ${record.answer?.status ?? "nothing"}${problems.length === 0 ? "" : `: ${problems.join("; ")}`}`
        );
      }
    } finally {
      // The auxiliary server goes with the phase, as each second boot goes with its site.
      await phase.aux?.booted.stop();
      phase.aux = null;
    }
    for (const { id, reason } of plan.not_driven) console.log(`not driven ${id}: ${reason}`);
    // The analysis leaves these backends' transactions out of the server's, so they must still be
    // the backends they were named as.
    for (const [index, sql] of [holder, watch].entries()) {
      const named = sessions[index];
      const now = await sessionOf(sql);
      if (
        named !== undefined &&
        (now.pid !== named.pid || now.backend_start_us !== named.backend_start_us)
      ) {
        file.failures.push(`the ${named.role} session's backend changed during the phase`);
      }
    }
    file.ended_us = nowMicros();
    writeFileSync(out, canonical(file));
    return file.failures.length === 0 &&
      file.waits.every((record) => waitProblems(record, plan).length === 0) &&
      plan.not_driven.length === 0
      ? 0
      : 1;
  } finally {
    gate?.stop();
    model?.stop();
    await Promise.all([holder.close(), watch.close(), stats.close(), stage.close()]);
  }
}

interface SiteResources {
  sockets: Awaited<ReturnType<typeof openDocumentSocket>>[];
  servers: BootedServer[];
  stops: StopSession[];
  /** Processes a site paused (SIGSTOP), resumed when the site ends however it ends. */
  paused: number[];
  gates: Gate[];
  cleanups: (() => void | Promise<void>)[];
}

/**
 * setupSite makes, through the API, what site's request needs, each step in turn (SetupName), and
 * fills c.o with what it made. A step answered anything but 2xx throws, naming it.
 */
async function setupSite(
  phase: Phase,
  site: Site,
  c: SiteContext,
  record: WaitRecord,
  resources: SiteResources
): Promise<void> {
  const send = async (
    name: SetupName,
    method: string,
    path: string,
    as: "agent" | "person",
    body?: unknown,
    base: string = phase.url
  ): Promise<unknown> => {
    const answer = await call(
      base,
      method,
      path,
      as === "agent" ? phase.bearer : phase.person,
      body
    );
    const ok = answer.status >= 200 && answer.status < 300;
    record.setup.push({
      name,
      status: answer.status,
      detail: ok ? "" : (answer.error ?? answer.text.slice(0, 500)),
    });
    if (!ok) throw new Error(`its setup step ${name} answered ${answer.status}`);
    return parseJSON(answer.text);
  };
  const id = (value: unknown, name: string): string => {
    const found = typeof value === "string" ? value : "";
    if (found === "") throw new Error(`its setup step ${name} answered no id`);
    return found;
  };
  for (const name of site.setup) {
    if (name === "issue" || name === "second-issue") {
      const created = await send(
        name,
        "POST",
        "/api/v1/issues",
        "agent",
        withActor(c, {
          project: c.project,
          title: `Lock wait ${site.id}${name === "second-issue" ? " (second)" : ""}`,
          spec: lockWaitMarkdown(site.id),
          force: true,
        })
      );
      const suffix = name === "second-issue" ? "2" : "";
      c.o[`key${suffix}`] = id(stringMember(created, "key"), name);
      c.o[`doc${suffix}`] = id(stringMember(created, "primary_artifact_id"), name);
    } else if (name === "comment") {
      const written = await send(
        name,
        "POST",
        `/api/v1/issues/${c.o.key}/comments`,
        "agent",
        withActor(c, { body: site.id === "scope-reindex" ? "See #lock-wait-question." : "A comment the lock wait acts on." })
      );
      c.o.comment = id(stringMember(written, "id"), name);
    } else if (name === "resolved-comment") {
      await send(
        name,
        "POST",
        `/api/v1/comments/${c.o.comment}/resolve`,
        "agent",
        withActor(c, {})
      );
    } else if (name === "person-comment") {
      // The person's thread, and a reply to it by the agent, which puts the thread in the person's
      // Inbox unread; the marks are sent through a second after the reply was answered.
      const written = await send(name, "POST", `/api/v1/issues/${c.o.key}/comments`, "person", {
        body: "A comment of the person's, whose thread the lock wait marks.",
      });
      c.o.thread = id(stringMember(written, "id"), name);
      await send(
        name,
        "POST",
        `/api/v1/issues/${c.o.key}/comments`,
        "agent",
        withActor(c, { body: "A reply to the person's thread.", reply_to: c.o.thread })
      );
      c.o.readThrough = new Date(Date.now() + 1000).toISOString();
    } else if (name === "ask") {
      const written = await send(
        name,
        "POST",
        `/api/v1/issues/${c.o.key}/asks`,
        "agent",
        withActor(c, { question: "Which lock does this ask wait for?" })
      );
      c.o.ask = id(stringMember(written, "id"), name);
    } else if (name === "deferred-blocks") {
      const written = await send(
        name, "POST", `/api/v1/issues/${c.o.key}/artifacts`, "agent",
        withActor(c, { name: "lock-wait-block-index.md", content: deferredBlockMarkdown() })
      );
      const document = id(stringMember(member(written, "artifact"), "id"), name);
      const by = performance.now() + phase.plan.complete_limit_s * 1000;
      while (true) {
        const rows: { owed: boolean }[] = await phase.watch`
          select exists(select 1 from doc_settlements_pending where artifact_id = ${document}::uuid) as owed`;
        if (rows[0]?.owed === false) break;
        if (performance.now() >= by) throw new Error("the deferred upload did not finish its settlement");
        await Bun.sleep(phase.plan.poll_ms);
      }
      // The unchanged re-upload writes a version without a live write or new settlement.
      // Only indexOwedDocument then waits on the held owner.
    } else if (name === "backfill-document") {
      if (phase.bootScript === undefined) throw new Error("the browser writer needs --boot-script");
      const documents: { id: string; key: string }[] = await phase.watch`
        select a.id::text as id, a.issue_key as key from artifacts a join issues i on i.key = a.issue_key
        where a.kind = 'doc' and i.closed_at is null order by a.id limit 1`;
      const document = documents[0];
      if (document === undefined) throw new Error("no open issue document can receive the browser's update");
      c.o.doc = document.id;
      c.o.key = document.key;
      const server = bootServer(phase.bootScript, "boot-backfill-writer", {
        DISPATCH_TEST_HOOKS: "1", DISPATCH_TEST_SETTLE_DELAY: "10m",
      }, phase.plan.boot_reach_limit_s);
      resources.servers.push(server);
      const boot = await server.answer;
      if (boot.status !== 200) throw new Error(`the backfill's browser process did not boot: ${boot.error}`);
      const base = stringMember(parseJSON(boot.text), "address") ?? "";
      const cookie = await signIn(base, c.login);
      const socket = await openDocumentSocket(base, cookie, document.id);
      resources.sockets.push(socket);
      const text = `Browser paragraph for the block-id backfill ${crypto.randomUUID()}.`;
      await socket.send(browserParagraphUpdate(text, crypto.getRandomValues(new Uint32Array(1))[0] || 1));
      const by = performance.now() + phase.plan.reach_limit_s * 1000;
      while (true) {
        const rows: { head: string | null }[] = await phase.watch`
          select max(version)::text as head from doc_updates
          where artifact_id = ${document.id}::uuid
            and position(convert_to(${text}, 'UTF8') in update) > 0`;
        const head = rows[0]?.head;
        if (head !== null && head !== undefined) {
          c.o.browserHead = head;
          break;
        }
        if (performance.now() >= by) throw new Error("the browser update did not reach stored history");
        await Bun.sleep(phase.plan.poll_ms);
      }
      record.setup.push({ name, status: 200, detail: "the block-id-less browser update is stored" });
    } else if (name === "unsettleable-closed-document") {
      const aux = await auxServer(phase);
      await send(name, "POST", `/api/v1/artifacts/${c.o.doc}/_test/outside-schema`, "agent", {}, aux.url);
      await send(name, "PATCH", `/api/v1/issues/${c.o.key}`, "agent", withActor(c, { status: "done" }), aux.url);
      const owed: { exists: boolean }[] = await phase.watch`
        select exists(select 1 from doc_settlements_pending where artifact_id = ${c.o.doc}::uuid)`;
      if (owed[0]?.exists !== true) throw new Error("the closed document did not retain its owed settlement");
    } else if (name === "last-actor-room") {
      if (phase.bootScript === undefined) throw new Error("the live reader needs --boot-script");
      const server = bootServer(phase.bootScript, "boot-last-actor-reader", {
        DISPATCH_TEST_HOOKS: "1", DISPATCH_TEST_SETTLE_DELAY: "10m",
        PGAPPNAME: "short-transactions-last-actor",
      }, phase.plan.boot_reach_limit_s);
      resources.servers.push(server);
      const boot = await server.answer;
      if (boot.status !== 200) throw new Error(`the browser's reader did not boot: ${boot.error}`);
      const base = stringMember(parseJSON(boot.text), "address") ?? "";
      const socket = await openDocumentSocket(base, await signIn(base, c.login), c.o.doc ?? "");
      resources.sockets.push(socket);
      await socket.send(browserParagraphUpdate(
        `A browser edit before closing ${crypto.randomUUID()}.`,
        crypto.getRandomValues(new Uint32Array(1))[0] || 1
      ));
      await send(name, "POST", `/api/v1/artifacts/${c.o.doc}/_test/hold-persistence`, "agent",
        { duration: "45s" }, base);
    } else if (name === "undeliverable-mention") {
      // Park the listener call after its pending attempt committed. Block the completion's
      // owner, then shut the sender down: its bounded lifetime drain cancels the blocked settle
      // rather than committing a failed send. Its observer can still record a clean stop.
      const aux = await auxServer(phase);
      if (phase.gate === null) throw new Error("the stopped mention sender needs the listener gate");
      c.o.listenerSession = `short-transactions-unreachable-${crypto.randomUUID()}`;
      const target = `session:${listenerSession(c)}`;
      const gate = phase.gate.arm("GET", `/v1/registry/${listenerSession(c)}`);
      let completionOwnerHeld = false;
      try {
        const written = await send(name, "POST", `/api/v1/issues/${c.o.key}/comments`, "agent",
          mentioning(c, { body: "A comment whose mention the lock wait takes away." }), aux.url);
        c.o.comment = id(stringMember(written, "id"), name);
        const arrived = await Promise.race([
          gate.arrived.then(() => true),
          Bun.sleep(phase.plan.reach_limit_s * 1000).then(() => false),
        ]);
        if (!arrived) throw new Error("the mention sender never reached its first registry lookup");
        await phase.stage.unsafe(HOLDS.owner.take, [issueKey(c)]);
        completionOwnerHeld = true;
        await gate.open();
        phase.gate.disarm();
        await aux.booted.stop();
        phase.aux = null;
        const stopped = readIfPresent(`${process.env.ST_BOOT_WORK ?? ""}/logs/${aux.logName}.log`) ?? "";
        if (!stopped.includes('msg="dispatch: transaction observer stopped"')) {
          throw new Error("the stopped sender left no clean observer stop record");
        }
      } finally {
        await gate.open();
        phase.gate.disarm();
        if (completionOwnerHeld) {
          const freed: { freed: boolean }[] = await phase.stage.unsafe(HOLDS.owner.free, [issueKey(c)]);
          if (freed[0]?.freed !== true) throw new Error("the staging session lost the sender completion's owner hold");
        }
      }
      record.setup.push({ name, status: 200,
        detail: "staged: the sender's completion owner was held through its graceful shutdown, because an ordinary listener refusal would settle failed instead of leaving a real pending attempt; no attempt state or claim timestamp was rewritten" });
      const attempts: { attempt: number; eligible_us: number }[] = await phase.watch`
        select attempt, (extract(epoch from greatest(created_at,coalesce(claimed_at,created_at))
          + interval '1 minute 2 seconds')*1000000)::float8 as eligible_us
        from comment_deliveries where comment_id = ${c.o.comment}::uuid
          and target = ${target} and state = 'pending' order by attempt desc limit 1`;
      if (attempts[0] === undefined) throw new Error("the stopped sender left no pending attempt");
      c.o.attempt = String(attempts[0].attempt);
      // Startup index work can wait for the same owner before this attempt is owed. It cannot
      // stand for the maintenance sweep's reach: leave one full 2 s sweep interval after the
      // natural claim lapse before accepting a blocked waiter as the witness.
      c.o.reachNotBeforeUs = String(attempts[0].eligible_us);
      record.setup.push({
        name, status: 200,
        detail: `the sender ${aux.pid} stopped at its held listener lookup, leaving pending attempt ${c.o.attempt}; reach cannot be accepted before the real claim lapse plus one sweep interval (${attempts[0].eligible_us} PostgreSQL epoch microseconds)`,
      });
      const deleted: { n: number }[] = await phase.stage`
        with gone as (delete from comment_mentions where comment_id = ${c.o.comment}::uuid and target = ${target} returning 1)
        select count(*)::int as n from gone`;
      if (deleted[0]?.n !== 1) throw new Error("the comment held no mention row to delete");
      record.setup.push({
        name,
        status: 200,
        detail: `staged: deleted comment_mentions (${c.o.comment}, ${target}) of owed attempt ${c.o.attempt}, because no supported write deletes a comment's mention`,
      });
    } else if (name === "abandoned-mention") {
      if (phase.natsUrl === undefined || phase.listenerIdentity === undefined || phase.listenerUrl === undefined) {
        throw new Error("the abandoned mention needs the real NATS server and authenticated listener");
      }
      // No publisher may consume the comment before its delayed-outbox precondition is staged.
      await phase.aux?.booted.stop();
      phase.aux = null;
      // A person's comment notifies its route; an ordinary agent comment need not notify it.
      const written = await send(name, "POST", `/api/v1/issues/${c.o.key}/comments`, "person",
        { body: "A comment left to its abandoned mention's own outbox copy." });
      c.o.comment = id(stringMember(written, "id"), name);
      const session = listenerSession(c), target = `session:${session}`;
      await phase.stage`update issues set route=${target} where key=${c.o.key ?? ""}`;
      await phase.stage`
        insert into comment_mentions(comment_id,target,delivery,resolved_session_id)
        values(${c.o.comment}::uuid,${target},'steer',${session})`;
      await phase.stage`
        insert into comment_deliveries(comment_id,target,attempt,delivery,session_id,state,created_at,claimed_at)
        values(${c.o.comment}::uuid,${target},1,'steer',${session},'pending',now()-interval '73 hours',null)`;
      const events: { id: string }[] = await phase.stage`
        update events set payload=payload || jsonb_build_object(
          'mentions',jsonb_build_array(jsonb_build_object('target',${target}::text,'delivery','steer','session_id',${session}::text)),
          'suppress_route',true,'suppressed_route',${target}::text,'suppressed_route_session_id',${session}::text,
          'mentions_decide_routes',true)
        where issue_key=${c.o.key ?? ""} and type='comment.created' and payload->>'id'=${c.o.comment}
          and published_at is null returning id::text`;
      if (events.length !== 1) throw new Error("the comment has no unique unpublished event to stage");
      c.o.commentEvent = events[0]?.id ?? "";
      c.o.natsURL = phase.natsUrl;
      c.o.listenerURL = phase.listenerUrl;
      c.o.listenerIdentity = phase.listenerIdentity;
      record.setup.push({ name, status: 200,
        detail: `staged: comment ${c.o.comment}'s mention, route, suppressed-route event and unclaimed pending attempt aged 73 hours, because no bounded real-process drive can wait out the 72-hour abandonment window; the real outbox must settle and publish it after release` });
    } else if (name === "compaction-sweep-room") {
      if (phase.bootScript === undefined) throw new Error("the compaction sweep site needs --boot-script");
      const server = bootServer(phase.bootScript, "boot-forget-compaction", {
        DISPATCH_TEST_HOOKS: "1", DISPATCH_TEST_COMPACTION_SWEEP_INTERVAL: "2s",
        PGAPPNAME: "short-transactions-compaction-sweep",
      }, phase.plan.boot_reach_limit_s);
      resources.servers.push(server);
      const boot = await server.answer;
      if (boot.status !== 200) throw new Error(`the compaction sweep process did not boot: ${boot.error}`);
      const base = stringMember(parseJSON(boot.text), "address") ?? "";
      for (let revision = 0; revision < COMPACTION_SWEEP_EDITS; revision++) {
        const edit = editRequest(c.o.doc ?? "", revision, `lock wait ${site.id} ${revision}`, c.session);
        await send(name, edit.method, edit.path, "agent", edit.body);
      }
      const gate = await armDocumentGate(base, phase.bearer, c.o.doc ?? "", "compaction-sweep-before-check");
      resources.gates.push(gate);
      await gate.arrived;
      record.setup.push({ name, status: 200, detail: "the real sweep parked before checking this candidate, holding no transaction or room lock" });
      const foldedBy = performance.now() + phase.plan.fold_limit_s * 1000;
      for (;;) {
        const rows: { n: number }[] = await phase.watch`
          select count(*)::int as n from doc_updates where artifact_id=${c.o.doc ?? ""}::uuid`;
        if (rows[0]?.n === 1) break;
        if (performance.now() >= foldedBy) throw new Error(`the candidate did not compact to one row within ${phase.plan.fold_limit_s} s`);
        await Bun.sleep(1000);
      }
      const log = readIfPresent(`${process.env.ST_BOOT_WORK ?? ""}/logs/boot-forget-compaction.log`) ?? "";
      c.o.sweepLogOffset = String(log.length);
      record.setup.push({ name, status: 200,
        detail: "the document now holds one real compacted row; the parked sweep still holds its previously listed candidate" });
    } else if (name === "github-deployed" || name === "github-close") {
      githubWaitServer(c, name, record, resources);
      const repo = c.o.githubRepo ?? "";
      const number = Number(c.o.githubNumber);
      const sha = "a".repeat(40);
      // Attribution keeps a native issue only when its repository matches the pull request's.
      await send(name, "PATCH", `/api/v1/issues/${c.o.key}`, "agent", withActor(c, { repo }));
      if (name === "github-deployed") {
        const previous: { settings: unknown }[] = await phase.stage`
          select row_to_json(s) as settings from delivery_settings s`;
        const saved = previous[0]?.settings;
        resources.cleanups.push(async () => {
          await phase.stage`delete from delivery_settings`;
          if (saved !== undefined) {
            await phase.stage`insert into delivery_settings select * from json_populate_record(null::delivery_settings, ${JSON.stringify(saved)}::json)`;
          }
        });
        await phase.stage`
          insert into delivery_settings(singleton,deploy_repo,deploy_workflow_path,production_job_names,pr_checks_workflow_path,population_authors,excluded_repos,updated_by)
          values(true,${repo},'.github/workflows/deploy.yml',array['production'],'.github/workflows/checks.yml','{}','{}','{"kind":"system","id":"short-transactions"}'::jsonb)
          on conflict(singleton) do update set deploy_repo=excluded.deploy_repo, deploy_workflow_path=excluded.deploy_workflow_path,
            production_job_names=excluded.production_job_names,pr_checks_workflow_path=excluded.pr_checks_workflow_path,
            population_authors=excluded.population_authors,excluded_repos=excluded.excluded_repos`;
        await phase.stage`
          insert into delivery_pull_requests(repo,number,title,url,author,created_at,merged_at,merge_commit_sha,additions,deletions,issue_key,partial)
          values(${repo},${number},${`${c.o.key} recipe`},${`https://github.com/${repo}/pull/${number}`},'short-transactions',
            now()-interval '1 hour',now()-interval '1 minute',${sha},1,0,${c.o.key ?? ""},false)`;
        const deploy: { id: string }[] = await phase.stage`
          insert into deploys(repo,program,commit_sha,deployed_at,source,run_id,run_attempt,recorded_by)
          values(${repo},'recipe',${sha},now(),'delivery_run',${number},1,'{"kind":"system","id":"short-transactions"}'::jsonb)
          returning id::text`;
        await phase.stage`
          insert into pull_request_deploys(repo,number,merge_sha,deploy_id)
          values(${repo},${number},${sha},${deploy[0]?.id ?? ""}::bigint)`;
        record.setup.push({ name, status: 200,
          detail: `staged: delivery settings, merged ${repo}#${number}, its production deploy and attribution, because the recipe has no real GitHub deploy history; the running reconcile must append issue.deployed itself` });
      } else {
        await phase.stage`
          insert into pull_request_heads(repo,number,head_sha,head_ref,base_ref,state,issue_key,title,url,event_at,checked_at)
          values(${repo},${number},${sha},${c.o.key ?? ""},'main','closed',${c.o.key ?? ""},${`${c.o.key} recipe lock wait`},
            ${`https://github.com/${repo}/pull/${number}`},now(),now())`;
        await phase.stage`
          insert into pull_request_closes(repo,number,issue_key,rule,status,entered_at,comment_id,commented_at,close_sent_at)
          values(${repo},${number},${c.o.key ?? ""},'done','done',now()-interval '2 minutes',73,now()-interval '1 minute',now())`;
        record.setup.push({ name, status: 200,
          detail: `staged: unfinished close attempt with a comment and sent close for ${repo}#${number}, because this represents GitHub applying the close before a process lost its record; the real close loop must recover it and write its event` });
      }
    } else if (name === "external-issue") {
      // An issue that links an external GitHub issue: a create naming that issue again answers
      // the one that already links it. Creating the link reads nothing from GitHub.
      c.o.external = `short-transactions/lock-waits#${crypto.getRandomValues(new Uint32Array(1))[0] ?? 1}`;
      const created = await send(name, "POST", "/api/v1/issues", "agent", withActor(c, {
        project: c.project,
        title: `Lock wait ${site.id}`,
        external: c.o.external,
        force: true,
      }));
      c.o.key = id(stringMember(created, "key"), name);
    } else if (name === "replaced-history-room") {
      // A second server holds the document's room live at its head and is paused (SIGSTOP), as a
      // process stalls; the measured server then writes rows enough for its compaction queue to
      // fold the document (compactMinRows, 16 rows after the first older than compactTail), and
      // folds the paused room's whole prefix into a later row. Resumed, the paused room's catch-up
      // finds its history replaced and confirms that under the room lock (closeReplaced).
      if (phase.bootScript === undefined) throw new Error("the paused room's process needs --boot-script");
      const server = bootServer(phase.bootScript, "boot-room-history-replaced", {
        PGAPPNAME: REPLACED_HISTORY_APPLICATION,
      }, phase.plan.boot_reach_limit_s);
      resources.servers.push(server);
      const boot = await server.answer;
      if (boot.status !== 200) throw new Error(`the paused room's process did not boot: ${boot.error}`);
      const booted = parseJSON(boot.text);
      const base = stringMember(booted, "address") ?? "";
      const pid = Number(member(booted, "pid") ?? 0);
      if (!(pid > 0)) throw new Error("the paused room's process named no pid");
      const socket = await openDocumentSocket(base, await signIn(base, c.login), c.o.doc ?? "");
      resources.sockets.push(socket);
      // Paused only with no transaction of its own open, so nothing it holds stops the writes.
      const busy = async (): Promise<number> => {
        const rows: { open: number }[] = await phase.watch`
          select count(*)::int as open from pg_stat_activity
          where datname = current_database() and application_name = ${REPLACED_HISTORY_APPLICATION}
            and (state <> 'idle' or xact_start is not null)`;
        return rows[0]?.open ?? 0;
      };
      const idleBy = performance.now() + phase.plan.boot_reach_limit_s * 1000;
      for (;;) {
        if ((await busy()) === 0) {
          process.kill(pid, "SIGSTOP");
          resources.paused.push(pid);
          if ((await busy()) === 0) break;
          process.kill(pid, "SIGCONT");
          resources.paused.pop();
        }
        if (performance.now() >= idleBy) throw new Error("the paused room's process never stood idle");
        await Bun.sleep(phase.plan.poll_ms);
      }
      c.o.pausedPid = String(pid);
      const heads: { head: number }[] = await phase.watch`
        select coalesce(max(version), 0)::float8 as head from doc_updates where artifact_id = ${c.o.doc ?? ""}::uuid`;
      const cursor = heads[0]?.head ?? 0;
      for (let revision = 0; revision < REPLACED_HISTORY_EDITS; revision++) {
        const edit = editRequest(c.o.doc ?? "", revision, `lock wait ${site.id} ${revision}`, c.session);
        await send(name, edit.method, edit.path, "agent", edit.body);
      }
      const foldBy = performance.now() + phase.plan.fold_limit_s * 1000;
      let low = 0;
      for (;;) {
        const rows: { low: number }[] = await phase.watch`
          select coalesce(min(version), 0)::float8 as low from doc_updates where artifact_id = ${c.o.doc ?? ""}::uuid`;
        low = rows[0]?.low ?? 0;
        if (low > cursor) break;
        if (performance.now() >= foldBy) {
          throw new Error(`no compaction folded the paused room's rows through version ${cursor} within ${phase.plan.fold_limit_s} s`);
        }
        await Bun.sleep(1000);
      }
      record.setup.push({
        name,
        status: 200,
        detail: `the paused room stands at version ${cursor}, and the stored history now starts at version ${low}`,
      });
    } else if (name === "block-ask") {
      const aux = await auxServer(phase);
      await send(
        name, "POST", `/api/v1/issues/${c.o.key}/artifacts`, "agent",
        withActor(c, {
          name: "spec.md",
          content: 'Context\n\n:::ask{#lock-wait-question urgency="med" multiple="false"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n',
        }),
        aux.url
      );
      const by = performance.now() + phase.plan.complete_limit_s * 1000;
      let found = false;
      while (performance.now() < by) {
        const rows: { found: boolean }[] = await phase.watch`
          select exists (select 1 from asks where issue_key = ${c.o.key}
                         and block_id = 'lock-wait-question' and state = 'open') as found`;
        if (rows[0]?.found === true) { found = true; break; }
        await Bun.sleep(phase.plan.poll_ms);
      }
      if (!found) throw new Error("the block ask did not settle open before the close");
    } else if (name === "snoozed-ask") {
      await send(name, "PUT", `/api/v1/me/asks/${c.o.ask}/snooze`, "person", {
        snoozed_until: new Date(Date.now() + 3_600_000).toISOString(),
      });
    } else if (name === "message") {
      const written = await send(
        name,
        "POST",
        `/api/v1/issues/${c.o.key}/messages`,
        "agent",
        withActor(c, { body: "A message the lock wait acts on." })
      );
      c.o.message = id(stringMember(written, "id"), name);
    } else if (name === "lens" || name === "pre-mortem") {
      const written = await send(
        name,
        "POST",
        `/api/v1/issues/${c.o.key}/lenses`,
        "agent",
        withActor(c, {
          on: `dispatch://${c.o.key}/spec`,
          kind: name === "lens" ? "trade-off" : "pre-mortem",
        })
      );
      c.o[name === "lens" ? "lens" : "premortem"] = id(stringMember(written, "address"), name);
    } else if (name === "document") {
      const uploaded = await send(
        name,
        "POST",
        `/api/v1/issues/${c.o.key}/artifacts`,
        "agent",
        withActor(c, {
          name: "lock-wait-removable.md",
          content: "# A document no write has touched since its upload\n",
        })
      );
      c.o.document = id(stringMember(member(uploaded, "artifact"), "id"), name);
    } else if (name === "verification") {
      // The issue's Verification document, holding the one check a result is recorded against.
      await send(
        name,
        "POST",
        `/api/v1/issues/${c.o.key}/artifacts`,
        "agent",
        withActor(c, { name: "verification.md", content: LOCK_WAIT_VERIFICATION })
      );
    } else if (name === "role-holder") {
      // The phase's session holds the issue's implementer role, as the daemon publishes it.
      await send(
        name,
        "PUT",
        `/api/v1/issues/${c.o.key}/role-holders`,
        "agent",
        asDaemon(c, { holders: [{ role: "implementer", session: c.session }] })
      );
    } else if (name === "result") {
      const recorded = await send(
        name,
        "POST",
        `/api/v1/issues/${c.o.key}/results`,
        "agent",
        withActor(c, LOCK_WAIT_RESULT)
      );
      c.o.result = id(stringMember(member(recorded, "result"), "id"), name);
    } else if (name === "plan-document") {
      const uploaded = await send(
        name,
        "POST",
        `/api/v1/issues/${c.o.key}/artifacts`,
        "agent",
        withActor(c, {
          name: "plan.md",
          content: '# Plan\n\n:::plan_task{#default steps="implementer"}\nOne task, written behind a held lock.\n:::\n',
        })
      );
      c.o.planDocument = id(stringMember(member(uploaded, "artifact"), "id"), name);
      c.o.planVersion = String(member(member(uploaded, "version"), "number") ?? "");
    } else if (name === "decisions") {
      // The issue's decisions, then the decision's text sum as the issue's decisions read it,
      // which a Keep names.
      const uploaded = await send(
        name,
        "POST",
        `/api/v1/issues/${c.o.key}/artifacts`,
        "agent",
        withActor(c, { name: "spec.md", content: LOCK_WAIT_DECISIONS })
      );
      c.o.decisions = id(stringMember(member(uploaded, "artifact"), "id"), name);
      const read = await send(name, "GET", `/api/v1/issues/${c.o.key}/decisions`, "agent");
      const decisions = member(read, "entries");
      const decision = (Array.isArray(decisions) ? decisions : []).find(
        (entry) => stringMember(member(entry, "document"), "block_id") === LOCK_WAIT_DECISION
      );
      c.o.decisionSum = id(stringMember(decision, "text_sha256"), name);
    } else if (name === "owed-source") {
      await phase.stage`insert into refs_store_forms_owed(kind,id,enqueued_at)
        values('comment',${c.o.comment}::uuid,clock_timestamp())
        on conflict(kind,id) do update set enqueued_at=excluded.enqueued_at`;
      record.setup.push({ name, status: 200,
        detail: `staged refs_store_forms_owed(comment, ${c.o.comment}) under the holder, as a preceding writer can leave it` });
    } else if (name === "owed-scope") {
      await phase.stage`delete from refs where from_kind='comment' and from_id=${c.o.comment}`;
      await phase.stage`insert into refs_grammar_owed(kind,id,enqueued_at)
        values('scope',${c.o.doc}::uuid,clock_timestamp())
        on conflict(kind,id) do update set enqueued_at=excluded.enqueued_at`;
      record.setup.push({ name, status: 200,
        detail: `staged refs_grammar_owed(scope, ${c.o.doc}) and removed comment ${c.o.comment}'s question edge under the holder, as a moved question's preceding index can leave them` });
    } else if (name === "owed-item-blocks") {
      await phase.stage`update comment_block_state set owed_at=clock_timestamp() where comment_id=${c.o.comment}::uuid`;
      record.setup.push({ name, status: 200,
        detail: `staged comment_block_state.owed_at for ${c.o.comment} under the holder, as a preceding writer can leave it` });
    } else if (name === "due-edit-notice") {
      await phase.stage`insert into document_edit_notices(artifact_id,from_version,to_version,editors,last_editor,due_at)
        select ${c.o.doc}::uuid,0,max(number),jsonb_build_array(${c.login}::text),
          jsonb_build_object('kind','user','id',${c.login}::text),clock_timestamp()
        from artifact_versions where artifact_id=${c.o.doc}::uuid
        on conflict(artifact_id) do update set from_version=excluded.from_version,to_version=excluded.to_version,
          editors=excluded.editors,last_editor=excluded.last_editor,due_at=excluded.due_at`;
      record.setup.push({ name, status: 200,
        detail: `staged due document_edit_notices for ${c.o.doc} under the holder, naming the real latest version and fixture person` });
    } else if (name === "excerpt-document") {
      const uploaded = await send(name, "POST", `/api/v1/issues/${c.o.key}/artifacts`, "agent",
        withActor(c, {name:"citing.md",content:`# A citing document\n\nSee dispatch://${c.o.key}.\n`}));
      c.o.excerptDocument=id(stringMember(member(uploaded,"artifact"),"id"),name);
      c.o.excerptVersion=String(member(member(uploaded,"version"),"number") ?? "");
    } else if (name === "owed-excerpt") {
      const owed: {from_id:string}[] = await phase.stage`update refs set excerpt_version=null
        where from_kind='artifact' and from_id=${c.o.excerptDocument} and to_kind='issue' and to_id=${c.o.key}
        returning from_id`;
      if (owed.length!==1) throw new Error(`the citing document has ${owed.length} issue mentions, wanted one`);
      record.setup.push({name,status:200,
        detail:`staged refs.excerpt_version=null on ${c.o.excerptDocument}'s mention of ${c.o.key} under the holder, as a preceding index can leave it`});
    } else if (name === "owed-document-windows") {
      const owed: {artifact_id:string}[] = await phase.stage`
        update document_block_versions set windows_owed_at=clock_timestamp()
        where artifact_id=${c.o.doc}::uuid returning artifact_id::text`;
      if (owed.length !== 1) throw new Error("the document has no block-index state to owe windows on");
      record.setup.push({name,status:200,
        detail:`staged document_block_versions.windows_owed_at for ${c.o.doc} under the holder; the running block-index tick must rewrite its windows`});
    } else if (name === "unstated-ask-event") {
      const staged: {id:string}[] = await phase.stage`
        with owner as (update issues set last_seq=last_seq+1 where key=${c.o.key} returning last_seq),
        opened as (select type,actor,payload from events where issue_key=${c.o.key}
          and type='ask.opened' and payload->>'id'=${c.o.ask} order by id desc limit 1)
        insert into events(issue_key,seq,type,actor,payload,notify)
        select ${c.o.key},owner.last_seq,opened.type,opened.actor,opened.payload,false from owner,opened
        returning id::text`;
      c.o.catchUpEvent=id(staged[0]?.id,name);
      record.setup.push({name,status:200,
        detail:`staged ask.opened event ${c.o.catchUpEvent} for ${c.o.ask}, with its next owner sequence and no graph tuple, as a preceding writer can leave it`});
    } else if (name === "premortem-document") {
      const uploaded = await send(
        name,
        "POST",
        `/api/v1/issues/${c.o.key}/artifacts`,
        "agent",
        withActor(c, { name: "premortem.md", content: LOCK_WAIT_PREMORTEM })
      );
      c.o.premortemSlug = id(stringMember(member(uploaded, "artifact"), "slug"), name);
    } else if (name === "listener-session") {
      // A session of the site's own at the phase's listener, following the issue's topic and
      // taking every delivery mode, as a session's plugin registers one.
      if (phase.listenerIdentity === undefined) throw new Error("the real listener needs --listener-token-file");
      const session = site.id === "withdrawals" ? crypto.randomUUID() : `${c.session}-${site.id}`;
      const answer = await fetch(`${phase.listenerUrl}/v1/interests/subscribe`, {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          Authorization: `Bearer ${readFileSync(phase.listenerIdentity, "utf8").trim()}`,
        },
        body: JSON.stringify({
          session_id: session,
          title: session,
          topics: [`notifications.dispatch.issue.${c.o.key}.>`],
          capabilities: ["btw", "aside", "steer"],
          delivery: { consumer: true },
        }),
        signal: AbortSignal.timeout(REQUEST_TIMEOUT_MS),
      });
      const text = await answer.text();
      record.setup.push({ name, status: answer.status, detail: answer.ok ? "" : text.slice(0, 500) });
      if (!answer.ok) throw new Error(`its setup step ${name} answered ${answer.status}`);
      c.o.listenerSession = session;
    } else if (name === "stop-session") {
      if (phase.natsUrl === undefined) throw new Error("the stop session needs --nats-url");
      resources.stops.push(await startStopSession(phase.natsUrl, listenerSession(c)));
      record.setup.push({ name, status: 200, detail: "the session's NATS control subscription is live" });
    } else if (name === "mention" || name === "session-message") {
      // A comment mentioning the site's listener session, or a message to it, written on the
      // auxiliary server, whose own send delivers it through the listener; the step ends once
      // that first attempt has settled, so the site's own request finds it settled.
      const aux = await auxServer(phase);
      const mention = name === "mention";
      const written = await send(
        name,
        "POST",
        `/api/v1/issues/${c.o.key}/${mention ? "comments" : "messages"}`,
        "agent",
        mention
          ? mentioning(c, { body: "A comment the lock wait delivers again." })
          : withActor(c, {
              body: "A message the lock wait delivers again.",
              target: `session:${listenerSession(c)}`,
              delivery: "btw",
            }),
        aux.url
      );
      const made = id(stringMember(written, "id"), name);
      c.o[mention ? "comment" : "message"] = made;
      if (site.id === "withdrawals") resources.stops[0]?.queue(made);
      const settledBy = performance.now() + phase.plan.reach_limit_s * 1000;
      let state = "";
      while (performance.now() < settledBy) {
        const rows: { state: string }[] = mention
          ? await phase.watch`select state from comment_deliveries where comment_id = ${made}::uuid and attempt = 1`
          : await phase.watch`select state from message_deliveries where message_id = ${made}::uuid and attempt = 1`;
        state = rows[0]?.state ?? "";
        if (state !== "" && state !== "pending") break;
        await Bun.sleep(phase.plan.poll_ms);
      }
      if (state === "" || state === "pending") {
        throw new Error(`its setup step ${name}'s first delivery did not settle (${state || "no attempt"})`);
      }
    } else {
      // not-started-parent: the setup's issue, not started, over a child in work, the pair R25's
      // fix moves the parent of (api.parentStatusFixSteps). The server under test runs with
      // DISPATCH_PARENT_STATUS_RULE off, as the harness boots it, so it takes both writes.
      const created = await send(
        name,
        "POST",
        "/api/v1/issues",
        "agent",
        withActor(c, {
          project: c.project,
          title: `Lock wait ${site.id} (child)`,
          parent: c.o.key,
          force: true,
        })
      );
      c.o.child = id(stringMember(created, "key"), name);
      await send(name, "PATCH", `/api/v1/issues/${c.o.key}`, "agent", withActor(c, { status: "backlog" }));
      await send(
        name,
        "PATCH",
        `/api/v1/issues/${c.o.child}`,
        "agent",
        withActor(c, { status: "in_progress" })
      );
    }
  }
}

/** proofHolds reads a site's proof once: its statement's `ok`, or what the answer said. */
async function proofHolds(watch: SQL, proof: SiteProof): Promise<boolean> {
  if ("answered" in proof) return proof.answered;
  const rows: { ok: boolean }[] = await watch.unsafe(proof.sql, proof.params);
  return rows[0]?.ok === true;
}

/** Unsigned base-128 integers and length-prefixed UTF-8 strings, as loadtest/editors.go
 *  writes Hocuspocus and Yjs frames. */
function wireUint(value: number): number[] {
  const out: number[] = [];
  do {
    const part = value % 128;
    value = Math.floor(value / 128);
    out.push(part + (value === 0 ? 0 : 128));
  } while (value !== 0);
  return out;
}

function wireBytes(value: Uint8Array): number[] {
  return [...wireUint(value.length), ...value];
}

function wireString(value: string): number[] {
  return wireBytes(Buffer.from(value));
}

/** The independent paragraph update produced by crdt.New, NewXmlElement("paragraph"),
 *  XmlFragment.InsertElement, XmlText.Insert and EncodeStateAsUpdateV1. Its fresh client id
 *  makes it merge without knowing the document's struct ids. Like a browser's new paragraph,
 *  it has no blockId before settlement stamps it. */
export function browserParagraphUpdate(text: string, client: number): Uint8Array {
  return Uint8Array.from([
    1, 3, ...wireUint(client), 0,
    7, 1, ...wireString("prosemirror"), 3, ...wireString("paragraph"),
    7, 0, ...wireUint(client), 0, 6,
    4, 0, ...wireUint(client), 1, ...wireString(text),
    0,
  ]);
}

/** A browser connection following loadtest/editors.go. SyncStatus means the room accepted
 *  its update, not that it is durable; drives separately read doc_updates for durability. */
export async function openDocumentSocket(base: string, cookie: string, artifact: string): Promise<{
  send: (update: Uint8Array) => Promise<void>;
  close: () => void;
}> {
  const schema = await call(base, "GET", "/api/v1/schema/blocks", { cookie });
  const version = member(parseJSON(schema.text), "version");
  if (schema.status !== 200 || typeof version !== "number") {
    throw new Error(`reading the socket's schema answered ${schema.status}: ${schema.text}`);
  }
  const Client = WebSocket as unknown as new (
    url: string, options: { headers: Record<string, string> }
  ) => WebSocket;
  const socket = new Client(
    `${base.replace(/^http/, "ws")}/ws/doc/${artifact}?schema_version=${version}`,
    { headers: { Cookie: cookie, Origin: new URL(base).origin } }
  );
  socket.binaryType = "arraybuffer";
  const ready = Promise.withResolvers<void>();
  const acknowledgements: (ReturnType<typeof Promise.withResolvers<void>> | null)[] = [];
  const write = (tag: number, payload: number[]) =>
    socket.send(Uint8Array.from([...wireString(artifact), tag, ...payload]));
  const fail = (error: Error) => {
    ready.reject(error);
    for (const waiting of acknowledgements.splice(0)) waiting?.reject(error);
  };
  const timer = setTimeout(() => {
    fail(new Error("the document socket did not synchronize within 20 s"));
    socket.close();
  }, 20_000);
  socket.addEventListener("open", () => {
    write(2, [0, ...wireString(String(version))]);
    write(0, [0, ...wireBytes(Uint8Array.of(0))]);
  });
  socket.addEventListener("message", (event) => {
    if (!(event.data instanceof ArrayBuffer)) return;
    try {
      const data = new Uint8Array(event.data);
      let at = 0;
      const uint = (): number => {
        let value = 0;
        let shift = 0;
        for (;;) {
          const byte = data[at++];
          if (byte === undefined || shift > 49) throw new Error("truncated document socket integer");
          value += (byte % 128) * 2 ** shift;
          if (byte < 128) return value;
          shift += 7;
        }
      };
      const string = (): string => {
        const length = uint();
        if (at + length > data.length) throw new Error("truncated document socket string");
        const value = Buffer.from(data.subarray(at, at + length)).toString();
        at += length;
        return value;
      };
      if (string() !== artifact) throw new Error("the socket answered for another document");
      const tag = uint();
      if (tag === 0) {
        const step = uint();
        if (step === 0) {
          acknowledgements.push(null);
          write(0, [1, 2, 0, 0]);
        } else if (step === 1) {
          clearTimeout(timer);
          ready.resolve();
        }
      } else if (tag === 2) {
        const subtype = uint();
        const scope = string();
        if (subtype === 1 || (subtype === 2 && scope !== "read-write")) {
          throw new Error(`the document socket refused writing: ${scope}`);
        }
      } else if (tag === 8) {
        const applied = uint();
        const waiting = acknowledgements.shift();
        if (applied === 1) waiting?.resolve();
        else waiting?.reject(new Error("the document room refused its browser update"));
      }
    } catch (error) {
      fail(new Error(`reading the document socket: ${messageOf(error)}`));
      socket.close();
    }
  });
  socket.addEventListener("close", (event) => {
    clearTimeout(timer);
    fail(new Error(`the document socket closed: ${event.code} ${event.reason}`));
  });
  socket.addEventListener("error", () => fail(new Error("the document socket failed")));
  await ready.promise;
  return {
    send: async (update) => {
      const ack = Promise.withResolvers<void>();
      acknowledgements.push(ack);
      write(0, [2, ...wireBytes(update)]);
      await ack.promise;
    },
    close: () => socket.close(),
  };
}

/**
 * BootedServer is a second server under test that bootServer started: its answer, which settles
 * once the server logs that it listens (status 200, its address in the body) or once its boot
 * ends or runs out its time first (status 0, with why), and stop, which ends it and waits for
 * that end.
 */
interface BootedServer {
  answer: Promise<Answer>;
  stop: () => Promise<void>;
}

/**
 * bootServer boots the server under test a second time on the run's database: `bash script
 * name NAME=VALUE...`, the program short-transactions.sh writes (st_write_boot_script), which
 * boots the drive's own binary through lib-baseline.sh's baseline_boot, with the harness's
 * settings, bearer and sign-in key and each pair of env added, logs it as `<name>.log` among the
 * harness's logs, prints `listening <address>` once it listens, and on SIGTERM stops it. Its
 * answer gives the boot limitS seconds to listen.
 */
function bootServer(
  script: string,
  name: string,
  env: Record<string, string>,
  limitS: number
): BootedServer {
  const startUs = nowMicros();
  const child = Bun.spawn(
    ["bash", script, name, ...Object.entries(env).map(([key, value]) => `${key}=${value}`)],
    { stdout: "pipe", stderr: "pipe" }
  );
  const failed = async (why: string): Promise<Answer> => ({
    status: 0,
    text: "",
    error: why,
    startUs,
    endUs: nowMicros(),
  });
  const listened = (async (): Promise<{ address: string; pid: number } | undefined> => {
    const decoder = new TextDecoder();
    let text = "";
    for await (const chunk of child.stdout) {
      text += decoder.decode(chunk, { stream: true });
      const line = /^listening (\S+) ([0-9]+)$/m.exec(text);
      if (line !== null) return { address: line[1] ?? "", pid: Number(line[2]) };
    }
    return undefined;
  })();
  const answer = Promise.race([
    listened.then(async (server): Promise<Answer> => {
      if (server === undefined) {
        const code = await child.exited;
        const said = (await new Response(child.stderr).text()).trim().split("\n").slice(-3);
        return failed(`the second boot ended (exit ${code}) before it listened: ${said.join(" | ")}`);
      }
      return { status: 200, text: JSON.stringify(server), startUs, endUs: nowMicros() };
    }),
    Bun.sleep(limitS * 1000).then(() => failed(`the second boot did not listen within ${limitS} s`)),
  ]);
  const stop = async (): Promise<void> => {
    if (child.exitCode !== null) return;
    child.kill("SIGTERM");
    const ended = await Promise.race([child.exited.then(() => true), Bun.sleep(30_000).then(() => false)]);
    if (!ended) {
      child.kill("SIGKILL");
      await child.exited;
    }
  };
  return { answer, stop };
}

/** Run the drive's own existing backfill command. Its observer and output are kept beside
 *  the servers' logs, in boot-backfill-command.log. Completion requires the command's exit 0. */
function runBackfillCommand(script: string, limitS: number): BootedServer {
  const startUs = nowMicros();
  const child = Bun.spawn(["bash", script, "boot-backfill-command", "--command", "backfill-block-ids"], {
    stdout: "ignore", stderr: "ignore",
  });
  return {
    answer: Promise.race([
      child.exited.then((code) => ({
        status: code === 0 ? 200 : 0,
        text: JSON.stringify({ command: "backfill-block-ids", exit: code }),
        error: code === 0 ? undefined : `backfill-block-ids exited ${code}; see boot-backfill-command.log`,
        startUs, endUs: nowMicros(),
      })),
      Bun.sleep(limitS * 1000).then(() => ({
        status: 0, text: "", error: `backfill-block-ids did not exit within ${limitS} s`,
        startUs, endUs: nowMicros(),
      })),
    ]),
    stop: async () => {
      if (child.exitCode === null) child.kill("SIGTERM");
      await child.exited;
    },
  };
}

interface StopSession {
  queue: (message: string) => void;
  close: () => void;
}

/** A session on the real NATS transport, holding one turn and its queued targeted messages.
 *  It subscribes to agentstream.<uuid>.control, as the session plugins do, and answers Stop
 *  by ending that turn and withdrawing its queue. No Dispatch route or database row is mocked. */
export async function startStopSession(url: string, session: string): Promise<StopSession> {
  const address = new URL(url);
  const ready = Promise.withResolvers<void>();
  const queued = new Set<string>();
  let buffer = Buffer.alloc(0);
  let incoming: { reply: string; length: number } | undefined;
  const socket = await Bun.connect({
    hostname: address.hostname,
    port: Number(address.port),
    socket: {
      open(socket) {
        socket.write(
          'CONNECT {"verbose":false,"pedantic":false,"lang":"bun","version":"short-transactions","protocol":1}\r\n' +
          `SUB agentstream.${session}.control 1\r\nPING\r\n`
        );
      },
      data(socket, bytes) {
        buffer = Buffer.concat([buffer, bytes]);
        while (true) {
          if (incoming !== undefined) {
            if (buffer.length < incoming.length + 2) return;
            const request = parseJSON(buffer.subarray(0, incoming.length).toString());
            const reply = incoming.reply;
            buffer = buffer.subarray(incoming.length + 2);
            incoming = undefined;
            if (stringMember(request, "type") === "interrupt" && reply !== "") {
              const answer = stringMember(request, "turnId") === "short-transactions-turn"
                ? { v: 1, outcome: "stopped", withdrawn: [...queued] }
                : { v: 1, outcome: "nothing_to_stop" };
              const body = JSON.stringify(answer);
              socket.write(`PUB ${reply} ${Buffer.byteLength(body)}\r\n${body}\r\n`);
              if (answer.outcome === "stopped") queued.clear();
            }
            continue;
          }
          const end = buffer.indexOf("\r\n");
          if (end < 0) return;
          const line = buffer.subarray(0, end).toString();
          buffer = buffer.subarray(end + 2);
          if (line === "PING") socket.write("PONG\r\n");
          else if (line === "PONG") ready.resolve();
          else if (line.startsWith("-ERR")) {
            ready.reject(new Error(`the session's NATS connection was refused: ${line}`));
            socket.end();
          } else if (line.startsWith("MSG ")) {
            const fields = line.split(" ");
            const length = Number(fields.at(-1));
            if (!Number.isSafeInteger(length) || length < 0) {
              ready.reject(new Error(`the session received an invalid NATS message header: ${line}`));
              socket.end();
              return;
            }
            incoming = { reply: fields.length === 5 ? fields[3] ?? "" : "", length };
          }
        }
      },
      error(_socket, error) { ready.reject(error); },
      close() { ready.reject(new Error("the session's NATS connection closed before subscribing")); },
    },
  });
  const timeout = setTimeout(() => {
    ready.reject(new Error("the session did not subscribe to its real NATS control subject within 10 s"));
    socket.end();
  }, 10_000);
  try {
    await ready.promise;
  } finally {
    clearTimeout(timeout);
  }
  return { queue: (message) => { queued.add(message); }, close: () => socket.end() };
}

/**
 * Gate is one call a site holds at its door (ListenerGate, StandInModel) until the holder holds
 * the site's lock: arrived settles once the call has come, and open lets it through.
 */
interface Gate {
  arrived: Promise<void>;
  open: () => void | Promise<void>;
}

/** A gate armed at a door: the call it holds, and how that call goes on once opened. */
interface ArmedGate<T> {
  matches: (method: string, path: string) => boolean;
  reached: () => void;
  opened: Promise<T>;
}

/** armGate arms a door's one gate for the calls matches names; opening it lets them go on as how. */
function armGate<T>(matches: ArmedGate<T>["matches"], how: T): { armed: ArmedGate<T>; gate: Gate } {
  const arrived = Promise.withResolvers<void>();
  const opened = Promise.withResolvers<T>();
  return {
    armed: { matches, reached: () => arrived.resolve(), opened: opened.promise },
    gate: { arrived: arrived.promise, open: () => opened.resolve(how) },
  };
}

/** An existing live-write test pause. After commit it lets the holder acquire the owner;
 *  after the first append, the holder queues before the paused transaction commits. */
async function armDocumentGate(
  base: string, credential: Credential, artifact: string, point: "after-commit" | "after-first-append" | "compaction-sweep-before-check"
): Promise<Gate> {
  const path = `/api/v1/artifacts/${artifact}/_test/live-write-pauses/${point}`;
  const armed = await call(base, "PUT", path, credential);
  if (armed.status !== 204) {
    throw new Error(`arming the document's ${point} pause answered ${armed.status}: ${armed.text}`);
  }
  const arrived = call(base, "GET", `${path}?wait=20s`, credential).then((answer) => {
    if (answer.status !== 200 || member(parseJSON(answer.text), "parked") !== true) {
      throw new Error(`the document write did not park at ${point}: ${answer.status} ${answer.text}`);
    }
  });
  let released = false;
  return {
    arrived,
    open: async () => {
      if (released) return;
      released = true;
      const answer = await call(base, "DELETE", path, credential);
      if (answer.status !== 200) {
        throw new Error(`releasing the document's ${point} pause answered ${answer.status}: ${answer.text}`);
      }
    },
  };
}

/**
 * ListenerGate is the lock-wait phase's door to the Envoy listener: a server of the phase's own
 * that the auxiliary server delivers through (BASELINE_ENVOY_URL), which forwards every call to
 * the real listener, and holds the one call a site arms it for until the site's holder holds its
 * lock, so the transaction that follows that call waits on the holder. Dispatch calls the
 * listener with no transaction open (AGENTS.md) and gives each call 5 s
 * (dispatchenvoy.CallWindow), and a gate holds a call only for the holder's one statement.
 */
interface ListenerGate {
  url: string;
  arm: (method: string, path: string) => Gate;
  disarm: () => void;
  stop: () => void;
}

function startListenerGate(listener: string): ListenerGate {
  let armed: ArmedGate<true> | null = null;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      const body =
        request.method === "GET" || request.method === "HEAD" ? undefined : await request.arrayBuffer();
      const gate = armed;
      if (gate?.matches(request.method, url.pathname)) {
        armed = null;
        gate.reached();
        await gate.opened;
      }
      const headers = new Headers(request.headers);
      headers.delete("host");
      const answer = await fetch(listener + url.pathname + url.search, {
        method: request.method,
        headers,
        body,
        redirect: "manual",
      });
      const sent = new Headers(answer.headers);
      sent.delete("content-encoding");
      sent.delete("content-length");
      return new Response(await answer.arrayBuffer(), { status: answer.status, headers: sent });
    },
  });
  return {
    url: `http://127.0.0.1:${server.port}`,
    arm: (method, path) => {
      const made = armGate(
        (called, calledPath) => called === method && calledPath.startsWith(path),
        true as const
      );
      armed = made.armed;
      return made.gate;
    },
    disarm: () => {
      armed = null;
    },
    stop: () => server.stop(true),
  };
}

/** The rewrite the stand-in model answers: an ask's question, with no options. */
const LOCK_WAIT_REWRITE = "Does this rewritten ask wait for its lock before its transaction?";

/**
 * StandInModel is the model the auxiliary server's Rewrite calls (DISPATCH_TEST_MODEL_URL, under
 * DISPATCH_TEST_HOOKS=1): Anthropic Messages (`POST /v1/messages`), whole or streamed as the
 * request asks, as packages/dispatch/e2e/fake-model.ts answers it, with the rewrite
 * LOCK_WAIT_REWRITE in the shape a rewrite's schema asks (reviewer.rewriteSchema). A site arms it
 * to hold the next call until its holder holds the lock, and to answer that call, and every call
 * after it until the site disarms it, with the rewrite or with a reply no schema takes, which the
 * rewrite records as the model's failure.
 */
interface StandInModel {
  url: string;
  arm: (reply: "rewrite" | "failure") => Gate;
  disarm: () => void;
  stop: () => void;
}

function startStandInModel(): StandInModel {
  let armed: ArmedGate<"rewrite" | "failure"> | null = null;
  let reply: "rewrite" | "failure" = "rewrite";
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      if (request.method !== "POST" || url.pathname !== "/v1/messages") {
        return Response.json({ error: { message: "no such route", type: "api_error" }, type: "error" }, { status: 404 });
      }
      const body = (parseJSON(await request.text()) ?? {}) as { model?: string; stream?: boolean };
      const gate = armed;
      if (gate !== null) {
        armed = null;
        gate.reached();
        reply = await gate.opened;
      }
      const text =
        reply === "rewrite"
          ? JSON.stringify({ body: LOCK_WAIT_REWRITE, multiple: false, options: [] })
          : "a reply that is no rewrite";
      const usage = { input_tokens: 1, output_tokens: Math.max(1, Math.floor(text.length / 4)) };
      const message = {
        id: "msg_short_transactions",
        model: body.model ?? "",
        role: "assistant",
        stop_sequence: null,
        type: "message",
      };
      if (body.stream !== true) {
        return Response.json({ ...message, content: [{ text, type: "text" }], stop_reason: "end_turn", usage });
      }
      const event = (name: string, data: unknown) => `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`;
      return new Response(
        event("message_start", {
          message: { ...message, content: [], stop_reason: null, usage: { ...usage, output_tokens: 0 } },
          type: "message_start",
        }) +
          event("content_block_start", { content_block: { text: "", type: "text" }, index: 0, type: "content_block_start" }) +
          event("content_block_delta", { delta: { text, type: "text_delta" }, index: 0, type: "content_block_delta" }) +
          event("content_block_stop", { index: 0, type: "content_block_stop" }) +
          event("message_delta", { delta: { stop_reason: "end_turn", stop_sequence: null }, type: "message_delta", usage }) +
          event("message_stop", { type: "message_stop" }),
        { headers: { "Cache-Control": "no-cache", "Content-Type": "text/event-stream" } }
      );
    },
  });
  return {
    url: `http://127.0.0.1:${server.port}`,
    arm: (answer) => {
      const made = armGate(() => true, answer);
      armed = made.armed;
      return made.gate;
    },
    disarm: () => {
      armed = null;
      reply = "rewrite";
    },
    stop: () => server.stop(true),
  };
}

/**
 * AuxServer is the auxiliary server of the lock-wait phase: the server under test booted a second
 * time on the run's database (bootServer), delivering through the phase's ListenerGate and calling
 * its StandInModel under DISPATCH_TEST_HOOKS=1, so the sites that need a listener or a model reach
 * their locks through it while the server the load measured keeps port 1 and no model, as it had
 * through the load.
 */
interface AuxServer {
  url: string;
  pid: number;
  booted: BootedServer;
  logName: string;
  nats: boolean;
}

/** The deployment name the auxiliary server's Rewrite and Define model group names. */
const STAND_IN_DEPLOYMENT = "short-transactions-stand-in";

/**
 * auxServer is the phase's auxiliary server, booted the first time a site asks for it, and again
 * after a site ended it (the undeliverable mention's). It throws, naming why, where its boot did
 * not listen.
 */
async function auxServer(phase: Phase, nats?: boolean): Promise<AuxServer> {
  if (phase.aux !== null && (nats === undefined || phase.aux.nats === nats)) return phase.aux;
  await phase.aux?.booted.stop();
  phase.aux = null;
  if (nats === true && phase.natsUrl === undefined) throw new Error("the NATS server needs --nats-url");
  if (phase.bootScript === undefined || phase.gate === null || phase.model === null) {
    throw new Error("the auxiliary server needs --boot-script and --listener-url");
  }
  const logName = `boot-aux-${nats === true ? "nats" : "plain"}-${phase.auxStarts++}`;
  const booted = bootServer(
    phase.bootScript,
    logName,
    {
      BASELINE_ENVOY_URL: phase.gate.url,
      ...(phase.listenerIdentity === undefined ? {} : { ENVOY_ACCOUNT_TOKEN_FILE: phase.listenerIdentity }),
      ...(nats === true ? { BASELINE_NATS_URL: phase.natsUrl ?? "" } : {}),
      DISPATCH_TEST_HOOKS: "1",
      DISPATCH_TEST_MODEL_URL: phase.model.url,
      DISPATCH_REWRITE_DEFINE_MODEL_KIND: "anthropic",
      DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT: STAND_IN_DEPLOYMENT,
      DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE: "1000000",
    },
    phase.plan.boot_reach_limit_s
  );
  const answer = await booted.answer;
  if (answer.status !== 200) {
    await booted.stop();
    throw new Error(`the auxiliary server did not boot: ${answer.error ?? answer.status}`);
  }
  const server = parseJSON(answer.text);
  phase.aux = {
    url: stringMember(server, "address") ?? "",
    pid: Number(member(server, "pid") ?? 0),
    booted,
    logName,
    nats: nats === true,
  };
  return phase.aux;
}

/**
 * driveSite drives one site: its setup, then the holder takes the site's lock, the real request
 * is sent, and for the cursor the newest event is read once that edit is answered, the event that
 * wakes the sweep. The watch then reads every poll_ms which transactions of the run's database
 * wait on the holder (pg_blocking_pids), and for the cursor how many calls of its lock statement
 * pg_stat_statements counts, until the work reached the lock or its reach limit passed; the
 * holder keeps the lock hold_after_reached_s more, still watched, and releases it. The site
 * completes when its request is answered 2xx and its proof holds, or for the cursor when the
 * cursor passes the event that woke the sweep, within complete_limit_s. No sleep stands for the
 * reach: the watch reads it. A site whose work is a pass its request arms sends that request
 * before the hold (Site.send "first"); a site a second boot reaches boots the server again in
 * place of a request (bootServer) and stops it once the site has ended; and a site whose work
 * completes after the release reads its proof again each second (Site.eventual).
 */
async function driveSite(phase: Phase, site: Site): Promise<WaitRecord> {
  const { url, plan, holder, watch } = phase;
  const c: SiteContext = { ...phase.context, o: {} };
  const resources: SiteResources = { sockets: [], servers: [], stops: [], paused: [], cleanups: [], gates: [] };
  const record: WaitRecord = {
    id: site.id,
    site: site.site,
    holder: { lock: site.lock, statement: "", args: [], vxid: "" },
    setup: [],
    request: { method: "", path: "", as: "agent" },
    marks: [],
    reached: null,
    held_ms: null,
    cursor_calls: null,
    waiters: [],
    polls: 0,
    answer: null,
    completion: null,
    failures: [],
  };
  const mark = (what: string): Mark => {
    const at = { what, t_us: nowMicros(), mono_ms: performance.now() };
    record.marks.push(at);
    return at;
  };
  const holderPid = phase.sessions.find((session) => session.role === "holder")?.pid ?? 0;
  const waiters = new Map<string, Waiter>();
  // One read of the transactions of the run's database that wait on the holder, each with the
  // vxid it holds at that read. It answers whether it saw any.
  const poll = async (): Promise<boolean> => {
    const rows: (Omit<Waiter, "first_us" | "last_us" | "sightings"> & { t_us: number })[] =
      await watch`
        select a.pid, (extract(epoch from a.backend_start) * 1000000)::float8 as backend_start_us,
               (extract(epoch from a.query_start) * 1000000)::float8 as query_start_us,
               coalesce((select l.virtualxid from pg_locks l
                          where l.pid = a.pid and l.locktype = 'virtualxid'
                            and l.mode = 'ExclusiveLock' and l.granted limit 1), '') as vxid,
               coalesce(a.application_name, '') as application_name,
               coalesce(a.wait_event_type, '') || ':' || coalesce(a.wait_event, '') as wait_event,
               left(coalesce(a.query, ''), 2000) as query,
               (extract(epoch from clock_timestamp()) * 1000000)::float8 as t_us
        from pg_stat_activity a
        where a.datname = current_database() and a.pid <> pg_backend_pid()
          and a.backend_type = 'client backend'
          and (${site.waitingApplication ?? ""} = '' or a.application_name = ${site.waitingApplication ?? ""})
          and ${holderPid}::int = any(pg_blocking_pids(a.pid))`;
    record.polls++;
    for (const { t_us, ...row } of rows) {
      const atUs = Math.round(t_us);
      const key = `${row.pid}:${row.backend_start_us}:${row.vxid}`;
      const known = waiters.get(key);
      if (known === undefined) {
        const waiter = { ...row, first_us: atUs, last_us: atUs, sightings: 1 };
        waiters.set(key, waiter);
        // The bounded-answer check reads the record before the site returns.
        record.waiters.push(waiter);
      } else {
        known.last_us = atUs;
        known.sightings++;
      }
    }
    return rows.some((row) => row.t_us >= Number(c.o.reachNotBeforeUs ?? 0));
  };
  const cursorCalls = async (): Promise<number> => {
    const rows: { calls: number }[] = await phase.stats`
      select coalesce(sum(calls), 0)::float8 as calls from pg_stat_statements
      where dbid = (select oid from pg_database where datname = ${phase.database})
        and query ~* ${CURSOR_LOCK_STATEMENT}`;
    return Number(rows[0]?.calls ?? 0);
  };
  let release: (() => Promise<boolean>) | null = null;
  let pending: Promise<Answer> | null = null;
  let booted: BootedServer | null = null;
  let gated: Gate | null = null;
  let answerText = "";
  const answered = async (): Promise<void> => {
    if (pending === null || record.answer !== null) return;
    const answer = await pending;
    const ok = answer.status >= 200 && answer.status < 300;
    answerText = answer.text;
    record.answer = {
      status: answer.status,
      code: ok ? undefined : stringMember(parseJSON(answer.text), "code"),
      error: answer.error,
      body: ok ? undefined : answer.text.slice(0, 500),
      sent_us: answer.startUs,
      end_us: answer.endUs,
    };
    mark("answered");
  };
  const prove = async (released: Mark): Promise<void> => {
    const completeBy = released.mono_ms + (site.eventual ? plan.complete_limit_s * 1000 : 0);
    let proof = site.proof(c, parseJSON(answerText));
    let ok = await proofHolds(watch, proof);
    while (!ok && performance.now() < completeBy) {
      await Bun.sleep(site.proofBeforeAnswer ? plan.poll_ms : 1000);
      if ("answered" in proof) proof = site.proof(c, parseJSON(answerText));
      ok = await proofHolds(watch, proof);
    }
    record.completion = {
      ok, detail: `${ok ? "found" : "found no"} ${proof.what}`, t_us: nowMicros(),
    };
  };
  try {
    // A site the auxiliary server reaches boots it first, if no site has (auxServer).
    const base = site.on === "aux" ? (await auxServer(phase, site.nats ?? false)).url : url;
    if (site.on === "aux") mark("auxiliary server listening");
    await setupSite(phase, site, c, record, resources);
    if (site.afterHold !== undefined) {
      // Finish ordinary creation work first: its windowing must not stand in for this loop's
      // later wait on the same owner. Only the afterHold stage introduces the debt being tested.
      const by = performance.now() + plan.boot_reach_limit_s * 1000;
      while (true) {
        const rows: { ready: boolean }[] = await watch`
          select not exists(
            select 1 from artifacts a join document_block_versions b on b.artifact_id=a.id
            where a.issue_key=${c.o.key} and (b.version is null or b.windows_owed_at is not null))
          and not exists(
            select 1 from doc_settlements_pending p join artifacts a on a.id=p.artifact_id
            where a.issue_key=${c.o.key}) as ready`;
        if (rows[0]?.ready === true) break;
        if (performance.now() >= by) throw new Error("the owner's ordinary creation work did not settle before staging");
        await Bun.sleep(plan.poll_ms);
      }
      record.setup.push({ name: "quiet-owner", status: 200,
        detail: "the owner's document creation, settlement and windowing finished before its hold" });
    }
    mark("set up");
    // The proof's watermarks: what the event log and the graph held before the hold.
    const watermark = async (): Promise<void> => {
      const marked: { events: number; tuples: number }[] = await watch`
        select coalesce((select max(id) from events), 0)::float8 as events,
               coalesce((select max(seq) from graph_tuples), 0)::float8 as tuples`;
      c.o.events = String(marked[0]?.events ?? 0);
      c.o.tuples = String(marked[0]?.tuples ?? 0);
    };
    await watermark();
    // The real request, or the second boot (bootServer), sent once: after the hold, or before it
    // for a site whose work is a pass the request arms (Site.send "first") or a site whose gate
    // holds a call of that request (Site.gate).
    const send = (): void => {
      const request = site.request(c);
      record.request = { method: request.method, path: request.path, as: request.as };
      if (site.id === "room-forget-compaction") {
        const gate = resources.gates[0];
        if (gate === undefined) throw new Error("the compaction sweep has no armed setup pause");
        const startUs = nowMicros();
        // open sends the real DELETE and requires its observed 200 answer. Reuse its idempotence
        // flag so cleanup does not DELETE an already-disarmed point and get PAUSE_NOT_ARMED.
        pending = Promise.resolve(gate.open()).then(() => ({
          status: 200, text: "", startUs, endUs: nowMicros(),
        }));
      } else if (request.method === "BOOT") {
        if (phase.bootScript === undefined) throw new Error("no --boot-script boots a second server");
        booted = bootServer(
          phase.bootScript,
          `boot-${site.id}`,
          request.env ?? {},
          plan.boot_reach_limit_s + plan.complete_limit_s
        );
        pending = booted.answer;
      } else if (request.method === "COMMAND") {
        if (phase.bootScript === undefined) throw new Error("no --boot-script runs the backfill command");
        booted = runBackfillCommand(phase.bootScript, plan.command_complete_limit_s);
        pending = booted.answer;
      } else if (request.method === "RESUME") {
        // The process a setup step paused goes on (SIGCONT): its own work reaches the lock.
        const pid = Number(c.o.pausedPid ?? 0);
        if (!resources.paused.includes(pid)) throw new Error("no process of this site is paused");
        process.kill(pid, "SIGCONT");
        resources.paused.splice(resources.paused.indexOf(pid), 1);
        const at = nowMicros();
        pending = Promise.resolve({ status: 200, text: JSON.stringify({ resumed: pid }), startUs: at, endUs: at });
      } else {
        pending = call(
          base,
          request.method,
          request.path,
          request.as === "agent" ? phase.bearer : phase.person,
          request.body
        );
      }
      mark("sent");
    };
    if (site.send === "first") {
      send();
      await answered();
      const status = record.answer?.status ?? 0;
      if (status < 200 || status >= 300) {
        throw new Error(`its request answered ${status} before the hold, so it armed nothing`);
      }
    }
    // A gated site's request goes first, and the holder takes the lock once the call the gate
    // names has come to its door; the call goes on once the lock is held. The watermarks are read
    // again then, so the proof counts nothing the request wrote before its call.
    let gate: Gate | null = null;
    if (site.gate !== undefined) {
      if (phase.gate === null || phase.model === null) throw new Error("no --listener-url gives it a door");
      gate =
        site.gate.door === "listener"
          ? phase.gate.arm(site.gate.method, site.gate.path(c))
          : site.gate.door === "model"
            ? phase.model.arm(site.gate.reply)
            : await armDocumentGate(base, phase.bearer, site.gate.artifact(c), site.gate.point);
      gated = gate;
      send();
      const arrivedBy = performance.now() + reachLimitS(plan, site.id, site.lock) * 1000;
      // Rewrite starts a detached model call and answers 202 before that call arrives. Only a
      // synchronous listener call must arrive before its HTTP request answers.
      const arrivals: Promise<"arrived" | "answered" | "late">[] = [
        gate.arrived.then(() => "arrived"),
        Bun.sleep(Math.max(0, arrivedBy - performance.now())).then(() => "late"),
      ];
      if (site.gate.door !== "model" && pending !== null) {
        arrivals.push((pending as Promise<Answer>).then(() => "answered"));
      }
      const came = await Promise.race(arrivals);
      if (came !== "arrived") {
        await gate.open();
        throw new Error(
          came === "late"
            ? `its ${site.gate.door} call did not come within ${reachLimitS(plan, site.id, site.lock)} s`
            : `its request was answered before its ${site.gate.door} call came`
        );
      }
      mark("call held");
      if (site.id === "room-last-actor") {
        const socket = resources.sockets[0];
        if (socket === undefined) throw new Error("the last-actor drive has no browser socket");
        // Its append is held past the close. The room credits the editor now, and the closed
        // issue's gate later refuses those bytes. persistLastActor must preserve that editor
        // independently of the append's eventual refusal.
        void socket.send(browserParagraphUpdate(
          `The browser's final edit ${crypto.randomUUID()}.`,
          crypto.getRandomValues(new Uint32Array(1))[0] || 1
        )).catch((error: unknown) => {
          record.setup.push({ name: "last-actor-room", status: 0,
            detail: `the append held past the close ended: ${messageOf(error)}` });
        });
      }
      await watermark();
    }
    if (site.lock === "cursor") {
      record.holder.statement = "begin; select event_id from suggestion_outcome_cursor for update";
      await holder.unsafe("begin");
      release = async () => {
        await holder.unsafe("rollback");
        return true;
      };
      const rows: unknown[] =
        await holder`select event_id from suggestion_outcome_cursor for update`;
      if (rows.length !== 1) throw new Error(`suggestion_outcome_cursor holds ${rows.length} rows`);
      const own: { vxid: string }[] = await holder`
        select coalesce((select virtualxid from pg_locks where pid = pg_backend_pid()
                          and locktype = 'virtualxid' and mode = 'ExclusiveLock' limit 1), '') as vxid`;
      record.holder.vxid = own[0]?.vxid ?? "";
    } else {
      const hold = HOLDS[site.lock];
      const args = hold.keyed ? [site.key(c)] : [];
      record.holder.statement = hold.take;
      record.holder.args = args;
      release = async () => {
        const rows: { freed: boolean }[] = await holder.unsafe(hold.free, args);
        return rows[0]?.freed === true;
      };
      if (site.gate?.door === "document" && site.gate.point === "after-first-append") {
        // Queue the holder before releasing the close's in-transaction pause. Its commit frees
        // the room for the holder before the close notification's writer can acquire it.
        const taking = holder.unsafe(hold.take, args).then(() => undefined);
        const by = performance.now() + plan.reach_limit_s * 1000;
        while (true) {
          const rows: { queued: boolean }[] = await watch`
            select exists(select 1 from pg_locks where pid = ${holderPid} and not granted) as queued`;
          if (rows[0]?.queued === true) break;
          if (performance.now() >= by) throw new Error("the holder did not queue behind the parked close");
          await Bun.sleep(plan.poll_ms);
        }
        await gate?.open();
        await taking;
        const rows: { xid: string }[] = await watch`
          select xmin::text as xid from doc_settlements_pending where artifact_id = ${c.o.doc}::uuid`;
        c.o.lastActorXid = rows[0]?.xid ?? "";
        if (c.o.lastActorXid === "") throw new Error("the committed close left no pending-settlement row");
      } else {
        await holder.unsafe(hold.take, args);
      }
    }
    const held = mark("held");
    if (site.afterHold !== undefined) {
      await setupSite(phase, { ...site, setup: site.afterHold }, c, record, resources);
      mark("staged under hold");
    }
    await gate?.open();
    const callsAtHold = site.lock === "cursor" ? await cursorCalls() : null;
    if (site.send !== "first" && site.gate === undefined) send();
    let wakingEvent: number | null = null;
    if (site.lock === "cursor") {
      await answered();
      const rows: { id: number | null }[] = await watch`select max(id)::float8 as id from events`;
      wakingEvent = rows[0]?.id ?? null;
    }
    const reachBy = held.mono_ms + reachLimitS(plan, site.id, site.lock) * 1000;
    while (record.reached === null && performance.now() < reachBy) {
      if (await poll()) {
        record.reached = { how: "blocked waiter", ...mark("reached") };
      } else if (callsAtHold !== null && (await cursorCalls()) > callsAtHold) {
        record.reached = { how: "skipped attempt", ...mark("reached") };
      } else {
        await Bun.sleep(plan.poll_ms);
      }
    }
    if (record.reached !== null) {
      const holdUntil = record.reached.mono_ms + plan.hold_after_reached_s * 1000;
      while (performance.now() < holdUntil) {
        await poll();
        await Bun.sleep(plan.poll_ms);
      }
    }
    if (callsAtHold !== null) {
      record.cursor_calls = { at_hold: callsAtHold, at_release: await cursorCalls() };
    }
    const freed = await release();
    release = null;
    const released = mark("released");
    record.held_ms = released.mono_ms - held.mono_ms;
    if (!freed) record.failures.push("the holder's session no longer held the lock it released");
    if (site.proofBeforeAnswer) await prove(released);
    await answered();
    const answersWrong = answerProblems(record, site.expectedAnswer);
    if (answersWrong.length > 0) {
      record.completion = {
        ok: false,
        detail: site.expectedAnswer === undefined ? "the request was not answered 2xx" : answersWrong.join("; "),
        t_us: nowMicros(),
      };
    } else if (site.lock === "cursor") {
      const completeBy = released.mono_ms + plan.complete_limit_s * 1000;
      let cursor: number | null = null;
      while (performance.now() < completeBy) {
        const rows: { event_id: number | null }[] =
          await watch`select event_id::float8 as event_id from suggestion_outcome_cursor`;
        cursor = rows[0]?.event_id ?? null;
        if (cursor !== null && wakingEvent !== null && cursor >= wakingEvent) break;
        await Bun.sleep(1000);
      }
      record.completion = {
        ok: cursor !== null && wakingEvent !== null && cursor >= wakingEvent,
        detail: `the cursor stands at event ${cursor ?? "none"}; the edit that woke the sweep wrote up to event ${wakingEvent ?? "none"}`,
        t_us: nowMicros(),
      };
    } else if (record.completion === null) {
      await prove(released);
    }
    if (record.completion?.ok === true) mark("completed");
  } catch (error) {
    record.failures.push(`the wait failed: ${messageOf(error)}`);
  } finally {
    try {
      await gated?.open();
    } catch (error) {
      record.failures.push(`the gate could not be released: ${messageOf(error)}`);
    }
    if (release !== null) {
      try {
        await release();
      } catch (error) {
        record.failures.push(`the holder could not release the lock: ${messageOf(error)}`);
      }
    }
    try {
      await answered();
    } catch (error) {
      record.failures.push(`the request failed: ${messageOf(error)}`);
    }
    if (booted !== null) {
      try {
        await booted.stop();
      } catch (error) {
        record.failures.push(`the second server could not be stopped: ${messageOf(error)}`);
      }
    }
    // A gate is never left armed or holding a call past its site, and the model answers every
    // later site's calls with the rewrite again.
    if (site.gate !== undefined) {
      phase.gate?.disarm();
      phase.model?.disarm();
    }
    for (const pid of resources.paused) {
      try {
        process.kill(pid, "SIGCONT");
      } catch (error) {
        record.failures.push(`the paused process ${pid} could not be resumed: ${messageOf(error)}`);
      }
    }
    for (const gate of resources.gates) {
      try { await gate.open(); } catch (error) { record.failures.push(`releasing the setup pause failed: ${messageOf(error)}`); }
    }
    for (const socket of resources.sockets) socket.close();
    for (const session of resources.stops) session.close();
    for (const server of resources.servers) await server.stop();
    for (const close of resources.cleanups) await close();
  }
  return record;
}

// --- analyze --------------------------------------------------------------------------------------

/**
 * Role is what a path is to the expectations: an R1 group, which the baseline must reproduce and
 * the head keep within 5 s; a lock wait the head moves out of its transaction, which the same
 * holds for; or a path of the census, whose long transactions the analysis lists and fails
 * nothing on.
 */
type Role = "r1" | "moved-wait" | "census";

/**
 * PathDef is one code path the analysis names a transaction or a statement by. An R1 group or a
 * census path names a transaction by its statements: the first such path in this order whose
 * pattern matches any statement seen in it, so an R1 group comes before every census path; a
 * statement takes the first that matches its own text. The patterns are fragments of the
 * statements in the baseline build, 605c67fb, and at the head: the coverage recount's window statement (embedqueue
 * recountStatement over the window classes) and, at the head, the recount of its window parts
 * (search_coverage_window_parts), the block index's window write (refs windowsStatement, which
 * calls embeddings_enqueue_window), the embedding commit (embedqueue commitEmbeddings), the version
 * insert of an edit or upload (docs/mutation.go), the object pass's read of documents (graphcensus
 * objectKinds), and for the census the counts lock (embedqueue countsLock), the meaning search's
 * vector distance and the keyword search's websearch_to_tsquery (api/search.go) and the coverage
 * reads of search_coverage_*.
 *
 * A moved lock wait names a transaction by a sighting of it waiting on a heavyweight lock
 * (wait_event_type Lock) in a statement that takes that lock (LockKind), in its form in the
 * baseline build, 605c67fb, and in the head's (store.HoldKeys, store/hold_keys.go): the owner lock
 * (public.owner_lock in the baseline build, a statement answering owner_lock or owner_lock_hold at
 * the head), the room lock (pg_advisory_xact_lock(hashtext($1)), and its session form, which the
 * head takes before its transaction, as the baseline build's dashboard build lock is spelled too,
 * though no recipe run builds a
 * dashboard), the dependency, rank, marks and upload locks by their keys, and the cursor's row
 * lock. It takes a transaction that no R1 statement names, and a transaction the lock-wait phase
 * saw wait on its holder takes the path of the lock it held whatever its statements. A
 * transaction of none of these is "other", a census path.
 */
interface PathDef {
  id: string;
  title: string;
  role: Role;
  patterns: RegExp[];
  /** The lock of a moved-wait path, which the lock-wait phase's holder takes. */
  wait?: LockKind;
  /** The load's kinds whose answered requests reach the path, which the report counts. */
  kinds: Kind[];
}

const PATHS: PathDef[] = [
  {
    id: "recount",
    title:
      "coverage counts recount (embedqueue.recountGroups: windowClasses, and the window parts)",
    role: "r1",
    patterns: [
      /with\s+counted\s*\(\s*kind\s*,\s*model\s*,\s*matched\s*,\s*dead\s*,\s*items\s*\)(?=[\s\S]*\bwindows\s*\.\s*position\b)/i,
      /\bsearch[-_]coverage[-_]window[-_]parts\b/i,
    ],
    kinds: [],
  },
  {
    id: "window-write",
    title: "block index window write (refs.WriteDocumentWindows, windowsStatement)",
    role: "r1",
    patterns: [/embeddings_enqueue_window\s*\(/i, /insert\s+into\s+embedding_window_states\b/i],
    kinds: ["edit", "upload"],
  },
  {
    id: "embedding-commit",
    title: "embedding commit (embedqueue.commitEmbeddings)",
    role: "r1",
    patterns: [
      /update\s+embeddings\s+e\s+set\s+embedding\s*=\s*v\.embedding/i,
      /update\s+embeddings\s+e\s+set\s+text_snapshot\s*=\s*v\.text\b[\s\S]*?\bembedding\s*=\s*v\.embedding/i,
    ],
    kinds: [],
  },
  {
    id: "version-insert",
    title: "edit or upload version insert (POST .../edits, POST /api/v1/issues/{key}/artifacts)",
    role: "r1",
    patterns: [/insert\s+into\s+artifact_versions\b/i],
    kinds: ["edit", "upload"],
  },
  {
    id: "object-pass-read",
    title: "object pass read of documents (graphcensus.readObjectNodes, artifacts)",
    role: "r1",
    patterns: [/from\s+artifacts\s+a\s+where\s+a\.ref_key\s*>\s*\$1/i],
    kinds: [],
  },
  {
    id: "owner-lock",
    title: "owner lock (store.LockOwner: public.owner_lock, the head's store.BeginHolding)",
    role: "moved-wait",
    wait: "owner",
    patterns: [/\bowner_lock(?:_hold)?\b/i],
    kinds: [],
  },
  {
    id: "room-lock",
    title: "document room lock (docs.lockDocumentRoom, the head's store.RoomKey)",
    role: "moved-wait",
    wait: "room",
    patterns: [
      /\bpg_(?:try_)?advisory_(?:xact_)?lock\s*\(\s*hashtext\s*\(\s*\$1(?:::text)?\s*\)\s*\)/i,
    ],
    kinds: [],
  },
  {
    id: "project-dependencies-lock",
    title: "a project's issue dependency lock (api.lockProjectIssueDependencies)",
    role: "moved-wait",
    wait: "project-dependencies",
    patterns: [/hashtext\s*\(\s*'dispatch-issue-dependencies'\s*\)/i],
    kinds: [],
  },
  {
    id: "deployment-dependencies-lock",
    title: "the deployment's issue dependency lock (api.lockDeploymentIssueDependencies)",
    role: "moved-wait",
    wait: "deployment-dependencies",
    patterns: [/hashtext\s*\(\s*'dispatch-issue-dependencies-deployment'\s*\)/i],
    kinds: [],
  },
  {
    id: "rank-lock",
    title: "a project's rank allocation lock (api.lockProjectRankAllocation)",
    role: "moved-wait",
    wait: "rank",
    patterns: [/hashtext\s*\(\s*'issue-rank:'/i],
    kinds: [],
  },
  {
    id: "marks-lock",
    title: "a person's marks lock (api.lockPersonMarks, the head's store.PersonMarksKey)",
    role: "moved-wait",
    wait: "marks",
    patterns: [
      /\bpg_advisory_(?:xact_)?lock(?:_shared)?\s*\(\s*\$1\s*,\s*hashtext\s*\(\s*\$2::text\s*\)\s*\)(?!\s*as\s+owner_lock)/i,
    ],
    kinds: [],
  },
  {
    id: "project-documents-lock",
    title: "a project's document upload lock (docs.LockProjectArtifacts)",
    role: "moved-wait",
    wait: "project-documents",
    patterns: [/hashtext\s*\(\s*'project-artifacts:'/i],
    kinds: [],
  },
  {
    id: "agent-documents-lock",
    title: "a conversation's file upload lock (api.lockAgentArtifacts)",
    role: "moved-wait",
    wait: "agent-documents",
    patterns: [/hashtext\s*\(\s*'agent-artifacts:'/i],
    kinds: [],
  },
  {
    id: "suggestion-cursor",
    title:
      "suggestion outcome cursor (suggestion_outcome_cursor), which the sweep's pass waits for",
    role: "moved-wait",
    wait: "cursor",
    patterns: [/\bfrom\s+suggestion_outcome_cursor\s+for\s+(?:no\s+key\s+)?update\b/i],
    kinds: [],
  },
  {
    id: "counts-lock",
    title: "coverage counts advisory lock (embedqueue.countsLock)",
    role: "census",
    patterns: [/pg_advisory_xact_lock\s*\(\s*hashtext\s*\(\s*'search-coverage-counts'\s*\)\s*\)/i],
    kinds: [],
  },
  {
    id: "meaning-search",
    title: "meaning search (GET /api/v1/search, 15 s statement bound)",
    role: "census",
    patterns: [/<=>/],
    kinds: ["search"],
  },
  {
    id: "keyword-search",
    title: "keyword search (GET /api/v1/search, 15 s statement bound)",
    role: "census",
    patterns: [/websearch_to_tsquery/i],
    kinds: ["search"],
  },
  {
    id: "search-coverage",
    title: "search coverage (GET /api/v1/search/coverage, 10 s statement bound)",
    role: "census",
    patterns: [/\bsearch_coverage_(?:counts|deltas|issues|filled)\b/i],
    kinds: ["coverage"],
  },
  {
    id: "other",
    title: "every other transaction of the server",
    role: "census",
    patterns: [],
    kinds: [],
  },
];

const OTHER_PATH = PATHS.length - 1;

/** classify is the R1 group or census path a statement's text names (PathDef). */
function classify(text: string): number {
  const found = PATHS.findIndex(
    (path) => path.role !== "moved-wait" && path.patterns.some((pattern) => pattern.test(text))
  );
  return found < 0 ? OTHER_PATH : found;
}

/** lockWaitPath is the moved wait whose lock a statement waits on, given its wait event type. */
function lockWaitPath(text: string, waitType: string): number | null {
  if (waitType !== "Lock") return null;
  const found = PATHS.findIndex(
    (path) => path.role === "moved-wait" && path.patterns.some((pattern) => pattern.test(text))
  );
  return found < 0 ? null : found;
}

/** pathID names path index, for a report line. */
function pathID(index: number): string {
  return PATHS[index]?.id ?? "other";
}

/** R3Transaction is the part of a longtx.Transaction the analysis reads. */
interface R3Transaction {
  Source: string;
  Process: string;
  Tx: string;
  Path: string;
  PID: number;
  VXID: string;
  AgeMs: number;
  Ended: boolean;
  LengthMs: number;
  LengthMinMs: number;
}

/**
 * The fields of longtx.Verdict used here, as `envoy-dispatch long-transactions --format json`
 * writes them. The reader's Pass says whether its span holds no long transaction, no coverage
 * record and no gap; the analysis reads its records apart, by path.
 */
interface R3Verdict {
  From: string;
  To: string;
  Pass: boolean;
  Records: { Kind: string; [key: string]: unknown }[] | null;
  Transactions: R3Transaction[] | null;
  Coverage: { Reason?: string; Tx?: string; Path?: string; [key: string]: unknown }[] | null;
  Gaps: { Reason?: string; Process?: string; From?: string; To?: string }[] | null;
  Acknowledgements?: number;
}

/**
 * CacheState is one cache-state-<label>.json, the shell's read at a boundary of the window
 * (before the measured boot, at the measured window's start and at its end): the session that
 * read it, whose transactions are the recipe's own, PostgreSQL's start, shared_buffers' size,
 * what pg_buffercache shows (the buffers in use, the run database's buffers, the relations
 * holding most of them, and each HNSW index of embeddings with its size and buffers), and every
 * index of embeddings with its block reads and hits so far (pg_statio_user_indexes), beside the
 * database's statistics reset.
 */
interface CacheState {
  label: string;
  pid: number;
  backend_start_us: number;
  application_name: string;
  taken_us: number;
  postmaster_start_us: number;
  shared_buffers_bytes: number;
  block_size: number;
  buffers: Record<string, unknown> | null;
  database_buffers: number;
  relations: { relation: string; buffers: number }[];
  hnsw_indexes: { index: string; bytes: number; buffers: number }[] | null;
  database_stats_reset?: string | null;
  index_statio?:
    | { indexrelid: string; index: string; bytes: number; idx_blks_read: number; idx_blks_hit: number }[]
    | null;
}

/** The boundaries of the window a drive reads the cache's state at (st_cache_state). */
const CACHE_STATE_LABELS = ["cold-start", "measured-start", "measured-end"] as const;

/**
 * The index whose block reads production's cache pressure is measured on, how much larger than
 * shared_buffers a fixture's copy of it must be (production's: 47,028,830,208 bytes against
 * 18,247,319,552), and the share of its block accesses that production read from outside the
 * buffer cache over INFRA's first interval of index reads, the floor of a base run's measured
 * window (dispatch://LINUX-2878/comment/e283bd88-2871-4d20-bdcc-4c45020da04e).
 */
const PRESSURE_INDEX = "embeddings_cosine";
const PRESSURE_INDEX_RATIO = 2.58;
const PRESSURE_READ_SHARE_FLOOR = 0.521;

/** Run is run.json, which the shell half writes into each run directory. */
interface Run {
  server_commit: string;
  server_binary_sha256?: string;
  recipe_commit?: string;
  fixture?: string;
  fixture_fingerprint?: string;
  database?: string;
  r3_reader_sha256?: string;
  boot1_start_us: number;
  /** The measured boot's start: the sampled window's start, and the cold phase's. */
  window_start_us: number;
  /** The cold phase's load, from the measured boot. */
  cold_load_start_us?: number;
  cold_load_end_us?: number;
  /** The measured window's load, after the cold phase: the start of the span the head decides on. */
  load_start_us: number;
  load_end_us: number;
  lock_waits_start_us?: number;
  lock_waits_end_us?: number;
  tail_s: number;
  logs: { boot1: string; measured: string; stub: string };
  inputs: Inputs;
}

/** LoadSummary is the part of load/<phase>/summary.json the analysis reads. */
interface LoadSummary {
  load_start_us: number;
  load_end_us: number;
  kinds: Record<
    string,
    { sent: number; ok: number; transport_errors: number; statuses: Record<string, number> }
  >;
}

/**
 * StatementRow is one row of a pg_stat_statements snapshot (statements*.json): an entry is its
 * queryid, userid, dbid and toplevel, and stats_since is when its counters started.
 */
interface StatementRow {
  queryid: string;
  userid?: string;
  dbid?: string;
  toplevel?: boolean;
  stats_since?: string;
  calls: number;
  rows: number;
  total_exec_time: number;
  max_exec_time: number;
  shared_blks_hit?: number;
  shared_blks_read?: number;
  shared_blk_read_time?: number;
  query: string;
}

/**
 * RunPhase is the part of a run a transaction belongs to: the cold phase, from the measured boot
 * to the measured window's load, or the measured window, the measured load and the lock-wait
 * phase after it, with the tail. A transaction is the measured window's where it can have been
 * open there.
 */
type RunPhase = "cold" | "measured";

/**
 * RowActivity is what one sample row of a transaction's backend reports beside its vxid, read
 * from pg_stat_activity: its statement's text and the path that names, its state, wait event,
 * backend_xid and xact_start, and the moved wait whose lock the row waits on (lockWaitPath).
 */
interface RowActivity {
  text: { path: number; snippet: string } | undefined;
  state: string;
  wait: string;
  lockWait: number | null;
  xid: string;
  xactStartUs: number | null;
  /** pg_stat_activity's query_id of the row's statement, pg_stat_statements' queryid. */
  queryId: string;
}

/** Activity is what some rows of one transaction report, taken together. */
interface Activity {
  rows: number;
  /** The rows whose backend waits on an IO wait event (wait_event_type IO). */
  ioRows: number;
  path: number;
  /** The moved waits whose locks some of the rows wait on. */
  lockWaits: Set<number>;
  statements: Map<string, string>;
  states: Set<string>;
  waits: Set<string>;
  xids: Set<string>;
  queryIds: Set<string>;
  /** The earliest xact_start the rows report: a report, never a bound of the transaction. */
  xactStartUs: number | null;
}

function newActivity(): Activity {
  return {
    rows: 0,
    ioRows: 0,
    path: OTHER_PATH,
    lockWaits: new Set(),
    statements: new Map(),
    states: new Set(),
    waits: new Set(),
    xids: new Set(),
    queryIds: new Set(),
    xactStartUs: null,
  };
}

function foldActivity(activity: Activity, row: RowActivity): void {
  activity.rows++;
  activity.states.add(row.state);
  if (row.wait !== "") activity.waits.add(row.wait);
  if (row.wait.startsWith("IO:")) activity.ioRows++;
  if (row.lockWait !== null) activity.lockWaits.add(row.lockWait);
  if (row.xid !== "") activity.xids.add(row.xid);
  if (row.queryId !== "") activity.queryIds.add(row.queryId);
  if (row.xactStartUs !== null) {
    activity.xactStartUs = Math.min(activity.xactStartUs ?? row.xactStartUs, row.xactStartUs);
  }
  if (row.text !== undefined) {
    activity.path = Math.min(activity.path, row.text.path);
    if (activity.statements.size < 20) {
      activity.statements.set(row.text.snippet.slice(0, 300), row.text.snippet);
    }
  }
}

/**
 * Transaction is one transaction seen in the samples: a backend (pid and backend_start) and the
 * vxid it held, which pg_locks gives whole at each sample's read of the locks. That read falls
 * after its sample's time and before the next sample's (SAMPLE_QUERY), so the sightings bound the
 * transaction's length with no use of its reported xact_start:
 *
 * - at least: it held the vxid at the reads of its first and its last sighting, so it lasted
 *   longer than lastSeenUs - afterFirstUs, its last sighting's time less the time of the sample
 *   after its first;
 * - at most: it held it at neither the read of the sample before its first sighting (beforeUs)
 *   nor that of the first sample after its last (goneUs), where its backend's row held no vxid or
 *   another, or its backend had no row, so it lasted less than afterGoneUs - beforeUs, where
 *   afterGoneUs is the time of the sample after goneUs. Where either is missing the bound is
 *   unknown.
 *
 * gaps counts the samples between its first and last sightings that lacked it: a transaction
 * holds its vxid without a break, so a gap is observations the analysis cannot reconcile, and no
 * bound is taken from them. The rows' activity, which pg_stat_activity reports at an instant of
 * its own, is taken from the sightings between the first and the last (interior): each was read
 * between two reads of the locks that found this vxid, so it is this transaction's. The first and
 * last rows can report a neighbouring transaction, and are used only where no row is interior.
 */
interface Transaction {
  pid: number;
  backendStartUs: number;
  vxid: string;
  beforeUs: number | null;
  firstSeenUs: number;
  afterFirstUs: number | null;
  lastSeenUs: number;
  lastIndex: number;
  goneUs: number | null;
  afterGoneUs: number | null;
  gaps: number;
  samples: number;
  backendType: string;
  application: string;
  migration: boolean;
  first: RowActivity;
  latest: RowActivity;
  interior: Activity;
  firstCpu: number | null;
  lastCpu: number | null;
}

/**
 * Unidentified is a row that names no transaction: a backend that reports one open (xact_start
 * set) but held no vxid at the read of the locks, or that held one but has no backend_start. It
 * is a sighting of no transaction the analysis can bound. One that holds a vxid, or whose
 * reported xact_start is more than 5 s old, is a suspect the samples cannot settle.
 */
interface Unidentified {
  pid: number;
  backendType: string;
  backendStartUs: number | null;
  application: string;
  migration: boolean;
  vxid: string;
  atUs: number;
  xactStartUs: number | null;
}

/** Verdict is what one transaction's bounds say of R2's 5 s. */
type Verdict = "over 5 s" | "5 s or less" | "indeterminate";

/**
 * Statement is one statement of the server seen in the samples, by its backend and query_start.
 * Its end is known only within bounds: no earlier than its last sighting active (lastActiveUs),
 * and no later than the state_change of its first sighting out of it (leftUs), which is when the
 * backend reported its next state, after the statement's work and its answer.
 */
interface Statement {
  pid: number;
  path: number;
  queryStartUs: number;
  lastActiveUs: number | null;
  leftUs: number | null;
  activeSamples: number;
  waits: Set<string>;
  firstCpu: number | null;
  lastCpu: number | null;
  snippet: string;
}

async function* gzipLines(path: string): AsyncGenerator<string> {
  const reader = createInterface({
    input: createReadStream(path).pipe(createGunzip()),
    crlfDelay: Number.POSITIVE_INFINITY,
  });
  for await (const line of reader) {
    if (line !== "") yield line;
  }
}

/** logTime reads the `time=` of a Dispatch log line, in microseconds, or null. */
function logTime(line: string): number | null {
  const match = /^time=(\S+)/.exec(line);
  const ms = match === null ? Number.NaN : Date.parse(match[1] ?? "");
  return Number.isNaN(ms) ? null : ms * 1000;
}

/** stubTime reads the local timestamp Go's log.LstdFlags writes (2006/01/02 15:04:05). */
function stubTime(line: string): number | null {
  const match = /(\d{4})\/(\d{2})\/(\d{2}) (\d{2}):(\d{2}):(\d{2})/.exec(line);
  if (match === null) return null;
  const [year, month, day, hour, minute, second] = match.slice(1).map(Number);
  return new Date(year ?? 0, (month ?? 1) - 1, day, hour, minute, second).getTime() * 1000;
}

function readLines(path: string): string[] {
  return readIfPresent(path)?.split("\n") ?? [];
}

/** PhaseCounts is one path's part of one phase: its transactions and what drove it there. */
interface PhaseCounts {
  transactions: number;
  over_5s: number;
  indeterminate: number;
  r3_confirmed: number;
  longest: Record<string, unknown> | null;
  driven: { sampled_transactions: number; statement_calls: number; log_lines: number };
  driven_by_evidence: boolean;
}

interface PathReport {
  id: string;
  title: string;
  role: Role;
  transactions: number;
  over_5s: number;
  indeterminate: number;
  r3_confirmed: number;
  longest: Record<string, unknown> | null;
  statements: Record<string, unknown>;
  driven: {
    sampled_transactions: number;
    statement_calls: number;
    statement_max_ms: number | null;
    http_ok: Record<string, number>;
    log_lines: number;
  };
  driven_by_evidence: boolean;
  /** The same, in the cold phase and in the measured window apart. */
  phases: Record<RunPhase, PhaseCounts>;
}

/** WaitReport is one moved wait as the lock-wait phase drove it and the samples and R3 saw it. */
interface WaitReport {
  /** The site (SITES), its lock, the moved-wait path of that lock, and the code that waits. */
  id: string;
  lock: LockKind | null;
  path: string;
  site: string;
  /** Whether the phase drove it whole (waitProblems) and a sample saw the waiter it reached. */
  driven: boolean;
  problems: string[];
  /** The phase's whole record: the holder and its statement, the request, every mark, each waiter. */
  phase: WaitRecord | null;
  /** Each transaction the phase saw wait on the holder, as the samples and R3 saw it. */
  waiting_transactions: Record<string, unknown>[];
  sampled_over_5s: number;
  r3_confirmed: number;
  /** The waiting transactions both seen past 5 s in the samples and confirmed long by R3. */
  confirmed_long: number;
  longest: Record<string, unknown> | null;
}

/** CensusPath is one path's part of the census: its long transactions, which fail nothing. */
interface CensusPath {
  path: string;
  title: string;
  sampled_over_5s: number;
  unresolved: number;
  r3_confirmed: number;
  longest_open_at_least_ms: number | null;
  longest_r3_age_ms: number | null;
}

/**
 * ColdEntry is one transaction of the cold phase open past 5 s, or not judged against it, or
 * confirmed long by R3, on any path, R2's left-out ones named as such: the cold inventory, which
 * keeps the cold cache's long transactions apart from the measured window's, each with its code
 * path, the pages its long statements read and the wait events its sightings showed.
 */
interface ColdEntry {
  path: string | null;
  role: Role | null;
  excluded_as: string | null;
  pid: number;
  backend_start: string;
  vxid: string;
  application_name: string;
  sampled: Verdict | null;
  indeterminate_because: string | null;
  open_at_least_ms: number | null;
  open_at_most_ms: number | null;
  first_seen: string;
  last_seen: string;
  states: string[];
  wait_events: string[];
  statements: string[];
  query_ids: string[];
  /** The stack R3 names the transaction by, from its long record or its coverage record. */
  code_path: string | null;
  r3: { tx: string; age_ms: number; length_min_ms: number; length_ms: number } | null;
  r3_coverage: string[];
  pages_read: {
    /** auto_explain's plan of each of its statements that ran past 5 s (postgresql.log). */
    plans: PlanRead[];
    /** Its statements' cold-phase means in pg_stat_statements (statements-measured-start.json). */
    statements: StatementCost[];
  };
}

/** PlanRead is what auto_explain logged of one statement: its end, length and buffers. */
interface PlanRead {
  pid: number;
  ended: string;
  duration_ms: number;
  shared_hit: number | null;
  shared_read: number | null;
  shared_read_ms: number | null;
  statement: string;
}

/** StatementCost is one statement's calls and their reads over a span of snapshots. */
interface StatementCost {
  queryid: string;
  calls: number;
  rows: number;
  elapsed_ms: number;
  shared_blks_read: number | null;
  shared_blk_read_ms: number | null;
  shared_blks_read_per_call: number | null;
  shared_blk_read_ms_per_call: number | null;
  statement: string;
}

/** The most failure lines of one kind a head analysis writes, before a count of the rest. */
const FAILURE_LINES = 50;

/**
 * parseHistoricalFixes reads --historical-fixes: the R1 groups that c-cause-named accepts through
 * the commit that removed their cause before this baseline, each with that commit.
 */
function parseHistoricalFixes(text: string | undefined): Map<string, string> {
  const fixes = new Map<string, string>();
  if (text === undefined) return fixes;
  const groups = PATHS.filter((path) => path.role === "r1").map((path) => path.id);
  for (const part of text.split(",")) {
    const match = /^([a-z-]+)=([0-9a-f]{40})$/.exec(part.trim());
    const group = groups.find((id) => id === match?.[1]);
    if (match === null || group === undefined) {
      throw new InputError(
        `--historical-fixes takes GROUP=COMMIT pairs of the R1 groups ${groups.join(", ")}, each commit 40 lower-case hexadecimal digits`
      );
    }
    if (fixes.has(group)) throw new InputError(`--historical-fixes names ${group} twice`);
    fixes.set(group, match[2] ?? "");
  }
  return fixes;
}

/**
 * readLockWaits reads a run's lock-waits.json, adding to failures what makes it no evidence of
 * the run's lock-wait phase: a plan in the run's inputs other than the one this recipe drives (so
 * a run that leaves a site out fails, naming it), no file, another version, another plan than the
 * run's inputs, its sessions not named as the phase names them, or a failure the phase recorded
 * of its own. It answers the file, or null where there is none to read.
 */
function readLockWaits(dir: string, plan: LockPlan, failures: string[]): LockWaitsFile | null {
  if (canonical(plan) !== canonical(LOCK_PLAN)) {
    const missing = LOCK_PLAN.sites
      .filter(({ id }) => !plan.sites.some((planned) => planned.id === id))
      .map(({ id }) => id);
    failures.push(
      `the run's inputs name another lock-wait plan than this recipe drives${missing.length === 0 ? "" : `: it leaves out ${missing.join(", ")}`}`
    );
  }
  const path = `${dir}/lock-waits.json`;
  let file: LockWaitsFile;
  try {
    const text = readIfPresent(path);
    if (text === undefined) {
      failures.push("lock-waits.json is missing: the run holds no lock-wait phase");
      return null;
    }
    file = JSON.parse(text) as LockWaitsFile;
  } catch (error) {
    failures.push(`lock-waits.json cannot be read: ${messageOf(error)}`);
    return null;
  }
  if (file.version !== LOCK_WAITS_VERSION) {
    failures.push(`lock-waits.json is of version ${file.version}, not ${LOCK_WAITS_VERSION}`);
    return null;
  }
  if (canonical(file.plan) !== canonical(plan)) {
    failures.push("lock-waits.json ran another plan than the run's inputs name");
  }
  for (const [role, application] of [
    ["holder", HOLDER_APPLICATION],
    ["watch", WATCH_APPLICATION],
  ] as const) {
    if (!file.sessions.some((s) => s.role === role && s.application_name === application)) {
      failures.push(`lock-waits.json names no ${role} session named ${application}`);
    }
  }
  failures.push(...file.failures.map((failure) => `the lock-wait phase: ${failure}`));
  return file;
}

/** rfc3339Micros reads an RFC 3339 time, its fraction to the microsecond, or NaN. */
function rfc3339Micros(text: string): number {
  const match = /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d+))?(Z|[+-]\d{2}:\d{2})$/.exec(text);
  if (match === null) return Number.NaN;
  const fraction = Number((match[2] ?? "").padEnd(6, "0").slice(0, 6));
  return Date.parse(`${match[1]}${match[3]}`) * 1000 + fraction;
}

/** readStatements reads one pg_stat_statements snapshot the drive wrote, or null where none is. */
function readStatements(path: string): StatementRow[] | null {
  const text = readIfPresent(path);
  return text === undefined ? null : ((JSON.parse(text) as StatementRow[] | null) ?? []);
}

/**
 * statementDelta is what the statements of `after` did since `before`, by queryid: each count and
 * time less the earlier snapshot's, for the statements that ran between the two (a statement is
 * counted when it ends, so one that ran across a snapshot belongs to the span it ended in). The
 * maximum is the later snapshot's, which no difference gives.
 */
function statementDelta(after: StatementRow[], before: StatementRow[]): StatementRow[] {
  const earlier = new Map(before.map((row) => [row.queryid, row]));
  const less = (a: number | undefined, b: number | undefined) =>
    a === undefined ? undefined : a - (b ?? 0);
  return after
    .map((row) => {
      const was = earlier.get(row.queryid);
      return {
        ...row,
        calls: row.calls - (was?.calls ?? 0),
        rows: row.rows - (was?.rows ?? 0),
        total_exec_time: row.total_exec_time - (was?.total_exec_time ?? 0),
        shared_blks_hit: less(row.shared_blks_hit, was?.shared_blks_hit),
        shared_blks_read: less(row.shared_blks_read, was?.shared_blks_read),
        shared_blk_read_time: less(row.shared_blk_read_time, was?.shared_blk_read_time),
      };
    })
    .filter((row) => row.calls > 0);
}

/** statementCost is one statement's row of a span as StatementCost reports it. */
function statementCost(row: StatementRow): StatementCost {
  const read = row.shared_blks_read ?? null;
  const readMs = row.shared_blk_read_time ?? null;
  return {
    queryid: row.queryid,
    calls: row.calls,
    rows: row.rows,
    elapsed_ms: row.total_exec_time,
    shared_blks_read: read,
    shared_blk_read_ms: readMs,
    shared_blks_read_per_call: read === null || row.calls === 0 ? null : read / row.calls,
    shared_blk_read_ms_per_call: readMs === null || row.calls === 0 ? null : readMs / row.calls,
    statement: row.query.slice(0, 300),
  };
}

/**
 * The HNSW insert cost production reported for its embedding commit, 88.1 s of shared-block I/O
 * for 194 rows, which the verification compares each window's cost per row with.
 */
const PRODUCTION_HNSW_INSERT = { shared_blk_read_s: 88.1, rows: 194 };

/** The counters of a pg_stat_statements entry that a later read of it never holds less of. */
const STATEMENT_COUNTERS = [
  "calls",
  "rows",
  "total_exec_time",
  "shared_blks_hit",
  "shared_blks_read",
  "shared_blk_read_time",
] as const;

/** StatementRead is one read of one pg_stat_statements entry, its identity and its counters. */
interface StatementRead {
  queryid: string;
  userid: string;
  dbid: string;
  toplevel: boolean;
  stats_since: string;
  calls: number;
  rows: number;
  total_exec_time: number;
  shared_blks_hit: number;
  shared_blks_read: number;
  shared_blk_read_time: number;
}

/**
 * statementRead takes one entry of a read, from a drive's snapshot or from production's reads
 * (whose times are named total_exec_time_ms and shared_blk_read_time_ms, and whose large numbers
 * may be strings), or names the field it lacks.
 */
function statementRead(value: Record<string, unknown>): StatementRead | string {
  const text = (name: string) => {
    const field = value[name];
    if (typeof field !== "string" && typeof field !== "number") return undefined;
    return String(field).trim() === "" ? undefined : String(field);
  };
  const count = (...names: string[]) => {
    for (const name of names) {
      const field = value[name];
      const number = typeof field === "string" && field.trim() !== "" ? Number(field) : field;
      if (typeof number === "number" && Number.isFinite(number) && number >= 0) return number;
    }
    return undefined;
  };
  const read = {
    queryid: text("queryid"),
    userid: text("userid"),
    dbid: text("dbid"),
    toplevel: typeof value.toplevel === "boolean" ? value.toplevel : undefined,
    stats_since: text("stats_since"),
    calls: count("calls"),
    rows: count("rows"),
    total_exec_time: count("total_exec_time", "total_exec_time_ms"),
    shared_blks_hit: count("shared_blks_hit"),
    shared_blks_read: count("shared_blks_read"),
    shared_blk_read_time: count("shared_blk_read_time", "shared_blk_read_time_ms"),
  };
  const lacking = Object.entries(read).find(([, field]) => field === undefined);
  return lacking === undefined ? (read as StatementRead) : lacking[0];
}

/**
 * StatementPair is what one statement did between two reads, and whether the two count as a
 * pair: each entry (queryid, userid, dbid, toplevel) of either read is in both with the same
 * stats_since, so neither a reset nor an eviction fell between them; no counter of the second
 * read is below the first's; and shared_blks_read rose. A read with no entry of the statement,
 * or an entry lacking a field, is no part of a pair: nothing is taken as zero. Time per block
 * read, elapsed time, I/O time and blocks are each reported apart, per row and per call.
 */
interface StatementPair {
  valid: boolean;
  problems: string[];
  entries: string[];
  calls: number | null;
  rows: number | null;
  elapsed_ms: number | null;
  shared_blks_hit: number | null;
  shared_blks_read: number | null;
  shared_blk_read_ms: number | null;
  ms_per_block_read: number | null;
  elapsed_ms_per_row: number | null;
  shared_blk_read_ms_per_row: number | null;
  shared_blks_read_per_row: number | null;
  shared_blks_hit_per_row: number | null;
  elapsed_ms_per_call: number | null;
  shared_blk_read_ms_per_call: number | null;
  rows_per_call: number | null;
}

function statementPair(
  before: Record<string, unknown>[] | null,
  after: Record<string, unknown>[] | null,
  where: { before: string; after: string }
): StatementPair {
  const problems: string[] = [];
  const entriesOf = (rows: Record<string, unknown>[] | null, at: string) => {
    const entries = new Map<string, StatementRead>();
    if (rows === null) {
      problems.push(`there is no read at ${at}`);
      return entries;
    }
    if (rows.length === 0) problems.push(`the read at ${at} holds no entry of the statement`);
    for (const row of rows) {
      const read = statementRead(row);
      if (typeof read === "string") {
        problems.push(`an entry of the read at ${at} lacks ${read}`);
        continue;
      }
      const key = `${read.queryid}/${read.userid}/${read.dbid}/${read.toplevel}`;
      if (entries.has(key)) problems.push(`entry ${key} appears twice in the read at ${at}`);
      entries.set(key, read);
    }
    return entries;
  };
  const first = entriesOf(before, where.before);
  const second = entriesOf(after, where.after);
  const sums = { calls: 0, rows: 0, total_exec_time: 0, shared_blks_hit: 0, shared_blks_read: 0, shared_blk_read_time: 0 };
  for (const key of new Set([...first.keys(), ...second.keys()])) {
    const was = first.get(key);
    const now = second.get(key);
    if (was === undefined || now === undefined) {
      problems.push(`entry ${key} is not in the read at ${was === undefined ? where.before : where.after}`);
      continue;
    }
    if (was.stats_since !== now.stats_since) {
      problems.push(`entry ${key}'s stats_since changed from ${was.stats_since} to ${now.stats_since}`);
    }
    for (const counter of STATEMENT_COUNTERS) {
      if (now[counter] < was[counter]) {
        problems.push(`entry ${key}'s ${counter} fell from ${was[counter]} to ${now[counter]}`);
      }
      sums[counter] += now[counter] - was[counter];
    }
  }
  if (problems.length === 0 && !(sums.shared_blks_read > 0)) {
    problems.push(`shared_blks_read did not rise between ${where.before} and ${where.after}`);
  }
  const valid = problems.length === 0;
  const pick = (value: number) => (valid ? value : null);
  const per = (value: number, of: number) => (valid && of > 0 ? value / of : null);
  return {
    valid,
    problems,
    entries: [...second.keys()],
    calls: pick(sums.calls),
    rows: pick(sums.rows),
    elapsed_ms: pick(sums.total_exec_time),
    shared_blks_hit: pick(sums.shared_blks_hit),
    shared_blks_read: pick(sums.shared_blks_read),
    shared_blk_read_ms: pick(sums.shared_blk_read_time),
    ms_per_block_read: per(sums.shared_blk_read_time, sums.shared_blks_read),
    elapsed_ms_per_row: per(sums.total_exec_time, sums.rows),
    shared_blk_read_ms_per_row: per(sums.shared_blk_read_time, sums.rows),
    shared_blks_read_per_row: per(sums.shared_blks_read, sums.rows),
    shared_blks_hit_per_row: per(sums.shared_blks_hit, sums.rows),
    elapsed_ms_per_call: per(sums.total_exec_time, sums.calls),
    shared_blk_read_ms_per_call: per(sums.shared_blk_read_time, sums.calls),
    rows_per_call: per(sums.rows, sums.calls),
  };
}

/**
 * The regular embedding-commit statement's snapshot rows, compared with production's same
 * statement. The owed-issue atomic text/hash/vector variant is protected by the second R1
 * pattern and reported among that path's statements, not mixed into this comparison.
 */
function embeddingCommitRows(rows: StatementRow[] | null): StatementRow[] | null {
  if (rows === null) return null;
  const pattern = PATHS.find((path) => path.id === "embedding-commit")?.patterns[0];
  return rows.filter((row) => pattern?.test(row.query) === true);
}

/** The embedding commit's entries of one snapshot as reads statementPair takes. */
function embeddingCommitReads(rows: StatementRow[] | null): Record<string, unknown>[] | null {
  return embeddingCommitRows(rows)?.map((row) => ({ ...row })) ?? null;
}

/**
 * ProductionReads is the file --production-io names: production's reads of the embedding
 * commit's pg_stat_statements entry, each a member holding a queryid (two of them, the pair the
 * verification accepts), and the sources they were taken from. Its pair is checked by the same
 * rule and with the same calculation as each window's (statementPair).
 */
function productionReads(path: string): {
  before: Record<string, unknown>;
  after: Record<string, unknown>;
  at: [string, string];
  sources: unknown;
  sha256: string;
} {
  const text = readFileSync(path, "utf8");
  const value = parseJSON(text);
  if (value === null || typeof value !== "object" || Array.isArray(value)) {
    throw new InputError(`--production-io ${path} is not a JSON object`);
  }
  const reads = Object.values(value)
    .filter(
      (member): member is Record<string, unknown> =>
        member !== null && typeof member === "object" && !Array.isArray(member) && "queryid" in member
    )
    .sort((a, b) => String(a.at ?? "").localeCompare(String(b.at ?? "")));
  const [before, after] = reads;
  if (reads.length !== 2 || before === undefined || after === undefined) {
    throw new InputError(`--production-io ${path} holds ${reads.length} reads of a statement, not the pair of 2`);
  }
  return {
    before,
    after,
    at: [String(before.at ?? ""), String(after.at ?? "")],
    sources: "sources" in value ? value.sources : null,
    sha256: sha256(text),
  };
}

/**
 * IndexShare is one index's block accesses between two reads of pg_statio_user_indexes (the
 * cache-state files at a span's start and end): its blocks read from outside the buffer cache,
 * its blocks found there, and the share read. The two reads count only for the same index
 * (indexrelid) under the same statistics reset, neither count falling and some access between.
 */
interface IndexShare {
  valid: boolean;
  problems: string[];
  index: string;
  blocks_read: number | null;
  blocks_hit: number | null;
  accesses: number | null;
  read_share: number | null;
  bytes: number | null;
}

function indexShare(start: CacheState | undefined, end: CacheState | undefined, index: string): IndexShare {
  const problems: string[] = [];
  const entryOf = (state: CacheState | undefined, label: string) => {
    if (state === undefined) {
      problems.push(`cache-state-${label}.json is missing`);
      return undefined;
    }
    const entry = (state.index_statio ?? []).find((row) => row.index === index);
    if (entry === undefined) {
      problems.push(`cache-state-${label}.json holds no block counts of ${index}`);
    } else if (
      typeof entry.indexrelid !== "string" || entry.indexrelid === "" ||
      !Number.isFinite(entry.idx_blks_read) || entry.idx_blks_read < 0 ||
      !Number.isFinite(entry.idx_blks_hit) || entry.idx_blks_hit < 0
    ) {
      problems.push(`cache-state-${label}.json holds invalid block counts or identity of ${index}`);
    }
    return entry;
  };
  const was = entryOf(start, "measured-start");
  const now = entryOf(end, "measured-end");
  if (was !== undefined && now !== undefined) {
    if (was.indexrelid !== now.indexrelid) problems.push(`${index} is another index at the end (${was.indexrelid}, ${now.indexrelid})`);
    if ((start?.database_stats_reset ?? null) !== (end?.database_stats_reset ?? null)) {
      problems.push("the database's statistics were reset between the two reads");
    }
    if (now.idx_blks_read < was.idx_blks_read || now.idx_blks_hit < was.idx_blks_hit) {
      problems.push(`${index}'s block counts fell between the two reads`);
    }
  }
  const read = was === undefined || now === undefined ? 0 : now.idx_blks_read - was.idx_blks_read;
  const hit = was === undefined || now === undefined ? 0 : now.idx_blks_hit - was.idx_blks_hit;
  if (problems.length === 0 && read + hit <= 0) problems.push(`no block of ${index} was accessed between the two reads`);
  const valid = problems.length === 0;
  return {
    valid,
    problems,
    index,
    blocks_read: valid ? read : null,
    blocks_hit: valid ? hit : null,
    accesses: valid ? read + hit : null,
    read_share: valid ? read / (read + hit) : null,
    bytes: now?.bytes ?? null,
  };
}

/**
 * readPlans reads, from PostgreSQL's own log of the run (logs/postgresql.log), the plan
 * auto_explain wrote of each statement of database past its 5 s threshold, for the backends
 * pids: the end the line's time names, its length, and the shared buffers of its top plan node,
 * hit and read, with the time its reads took. The log's line prefix is postgres-start's
 * (`%m [%p] %u@%d %a xid=%x `), and a plan's lines follow its header, each indented by a tab.
 */
async function readPlans(path: string, database: string, pids: Set<number>): Promise<PlanRead[]> {
  const plans: PlanRead[] = [];
  if (pids.size === 0 || !existsSync(path)) return plans;
  const header =
    /^(\d{4}-\d{2}-\d{2}) (\d{2}:\d{2}:\d{2}(?:\.\d+)?) UTC \[(\d+)\] \S*@(\S*) .*LOG: {2}duration: ([0-9.]+) ms {2}plan:/;
  let current: PlanRead | null = null;
  let inPlan = false;
  const reader = createInterface({
    input: createReadStream(path),
    crlfDelay: Number.POSITIVE_INFINITY,
  });
  for await (const line of reader) {
    if (!line.startsWith("\t")) {
      current = null;
      inPlan = false;
      const match = header.exec(line);
      if (match === null || match[4] !== database || !pids.has(Number(match[3]))) continue;
      current = {
        pid: Number(match[3]),
        ended: new Date(`${match[1]}T${match[2]}Z`).toISOString(),
        duration_ms: Number(match[5]),
        shared_hit: null,
        shared_read: null,
        shared_read_ms: null,
        statement: "",
      };
      plans.push(current);
      continue;
    }
    if (current === null) continue;
    const text = line.trim();
    if (text.startsWith("Query Text:")) {
      current.statement = text.slice("Query Text:".length).trim().slice(0, 300);
    } else if (current.statement === "" && !inPlan && !text.startsWith("Query Parameters:")) {
      // A multi-line statement starts on the line after "Query Text:".
      if (!/\(cost=/.test(text)) current.statement = text.slice(0, 300);
    }
    if (/\(cost=/.test(text)) inPlan = true;
    if (!inPlan) continue;
    if (current.shared_hit === null && text.startsWith("Buffers:")) {
      current.shared_hit = Number(/shared hit=(\d+)/.exec(text)?.[1] ?? 0);
      current.shared_read = Number(/shared [^,]*read=(\d+)/.exec(text)?.[1] ?? 0);
    } else if (current.shared_read_ms === null && text.startsWith("I/O Timings:")) {
      current.shared_read_ms = Number(/shared read=([0-9.]+)/.exec(text)?.[1] ?? 0);
    }
  }
  return plans;
}

/** R3Reading is one run of R3's reading program over a span, as the drive kept it. */
interface R3Reading {
  status: string;
  verdict: R3Verdict | null;
  problems: string[];
  /** Each long transaction it confirmed, by the identity the samples name a transaction by. */
  byKey: Map<string, R3Transaction>;
  unnamed: R3Transaction[];
  lines: string[];
}

/**
 * readR3 reads R3's verdict over one span (<name>.json and <name>.status, as the drive wrote
 * them) and what it says of the observation there, whatever path its records name: a coverage
 * record or a gap is observation left incomplete, and a span that does not hold from..to judged
 * less than the span it stands for (spanWhat). label opens each problem of a span other than the
 * measured window's.
 */
function readR3(
  dir: string,
  name: string,
  from: number,
  to: number,
  spanWhat: string,
  label: string
): R3Reading {
  const status = readIfPresent(`${dir}/${name}.status`)?.trim() ?? "";
  let verdict: R3Verdict | null = null;
  if (status === "0" || status === "1") {
    try {
      const read = readJSON<R3Verdict>(`${dir}/${name}.json`);
      if (
        typeof read.Pass === "boolean" &&
        !Number.isNaN(rfc3339Micros(read.From)) &&
        !Number.isNaN(rfc3339Micros(read.To)) &&
        [read.Records, read.Transactions, read.Coverage, read.Gaps].every(
          (entries) => entries === null || Array.isArray(entries)
        ) &&
        (read.Records ?? []).every((record) => typeof record?.Kind === "string") &&
        (read.Transactions ?? []).every((tx) => typeof tx?.Tx === "string")
      )
        verdict = read;
    } catch {
      // A missing or unreadable verdict cannot prove the run, whatever the status file says.
    }
  }
  const lines = (verdict?.Records ?? [])
    .filter((record) => ["open", "end", "coverage"].includes(record.Kind))
    .map((record) => JSON.stringify(record));
  // R3's tx is the backend's pid, its start in microseconds and the vxid (longtx.TxID).
  const byKey = new Map<string, R3Transaction>();
  const unnamed: R3Transaction[] = [];
  for (const tx of verdict?.Transactions ?? []) {
    const identity = /^(\d+)@(-?\d+)#(.+)$/.exec(tx.Tx);
    if (identity === null) unnamed.push(tx);
    else byKey.set(`${identity[1]}:${identity[2]}:${identity[3]}`, tx);
  }
  const problems: string[] = [];
  if (status === "") {
    problems.push(
      `${label}R3's reading program was not run: give the drive --r3-reader, and a server that writes R3's log`
    );
  } else if (status !== "0" && status !== "1") {
    problems.push(`${label}R3's reading program could not read the logs (exit ${status})`);
  } else if (verdict === null) {
    problems.push(`${label}R3's reading program produced no readable verdict (${name}.json)`);
  } else {
    const coverageRecords = verdict.Coverage ?? [];
    const gaps = verdict.Gaps ?? [];
    if (coverageRecords.length > 0) {
      problems.push(
        `${label}R3 reports ${coverageRecords.length} coverage records, observation it left incomplete: ${coverageRecords
          .slice(0, 5)
          .map((record) => `${record.Reason ?? "no reason"}${record.Tx ? ` (${record.Tx})` : ""}`)
          .join("; ")}`
      );
    }
    if (gaps.length > 0) {
      problems.push(
        `${label}R3's coverage does not hold its span: ${gaps
          .slice(0, 5)
          .map(
            (gap) =>
              `${gap.Process ?? ""} ${gap.From ?? ""} to ${gap.To ?? ""}: ${gap.Reason ?? ""}`
          )
          .join("; ")}`
      );
    }
    if (rfc3339Micros(verdict.From) > from || rfc3339Micros(verdict.To) < to) {
      problems.push(
        `${label}R3 judged ${verdict.From} to ${verdict.To}, which does not hold ${spanWhat}`
      );
    }
    if ((status === "0") !== verdict.Pass) {
      problems.push(
        `${label}R3's reading program exited ${status} on a verdict of Pass ${verdict.Pass}`
      );
    }
  }
  return { status, verdict, problems, byKey, unnamed, lines };
}

async function runAnalyze(flags: Flags): Promise<number> {
  refuseUnknown(flags, ["--run", "--expect", "--historical-fixes", "--production-io", "--compared-run"]);
  const dir = required(flags, "--run").replace(/\/+$/, "");
  const expect = optional(flags, "--expect") ?? "none";
  if (!["baseline", "head", "none"].includes(expect)) {
    throw new InputError("--expect must be baseline, head or none");
  }
  const historicalFixes = parseHistoricalFixes(optional(flags, "--historical-fixes"));
  const run = readJSON<Run>(`${dir}/run.json`);
  // Production's pair of reads of the embedding commit, which each window's time per block read
  // is compared with, and the base run a head run is compared with, each as the caller names it.
  const productionPath = optional(flags, "--production-io");
  const production = productionPath === undefined ? null : productionReads(productionPath);
  const comparedDir = optional(flags, "--compared-run")?.replace(/\/+$/, "");
  const windowStart = run.window_start_us;
  // The window holds the cold phase, the measured load and the lock-wait phase after it, and the
  // tail after all of them.
  const windowEnd =
    Math.max(run.load_end_us, run.lock_waits_end_us ?? run.load_end_us) + run.tail_s * 1_000_000;
  // The measured window, the span the head is decided on, starts with the measured load; what
  // ends before it is the cold phase's.
  const measuredStart = run.load_start_us;
  const evidenceFailures: string[] = [];
  const failures: string[] = [];
  const notes: string[] = [];
  const coldLoadStart = run.cold_load_start_us;
  if (
    coldLoadStart === undefined ||
    run.cold_load_end_us === undefined ||
    !(windowStart <= coldLoadStart && run.cold_load_end_us <= measuredStart)
  ) {
    evidenceFailures.push(
      "run.json names no cold phase and measured window in order, so no transaction can be told the cold phase's from the measured window's"
    );
  }
  if (run.inputs.cache_preparation === undefined) {
    evidenceFailures.push("inputs.json states no cache preparation, so the run's cache state is not known");
  }
  // shared_buffers' state at each boundary of the window (st_cache_state), whose sessions are the
  // recipe's own as well.
  const cacheStates = new Map<string, CacheState>();
  for (const label of CACHE_STATE_LABELS) {
    const text = readIfPresent(`${dir}/cache-state-${label}.json`);
    if (text === undefined) {
      evidenceFailures.push(
        `cache-state-${label}.json is missing: the run records no state of shared_buffers there`
      );
    } else {
      cacheStates.set(label, JSON.parse(text) as CacheState);
    }
  }
  // What the drive ran on (st_resources) and the PostgreSQL settings it read (st_check_postgres),
  // each as the drive recorded it; an empty value is one no file held, and stays unknown.
  const recorded = (name: string): Record<string, unknown> | null => {
    const text = readIfPresent(`${dir}/${name}`);
    return text === undefined ? null : (JSON.parse(text) as Record<string, unknown>);
  };
  const unknownWhenEmpty = (value: unknown): unknown =>
    value === ""
      ? null
      : value !== null && typeof value === "object" && !Array.isArray(value)
        ? Object.fromEntries(Object.entries(value).map(([key, item]) => [key, unknownWhenEmpty(item)]))
        : value;
  const settings = recorded("postgres-settings.json");
  const resources = {
    ...(unknownWhenEmpty(recorded("resources.json") ?? {}) as Record<string, unknown>),
    // lib-baseline.sh clears every variable before it starts a server, and the server reports its
    // GOMAXPROCS nowhere, so the value it ran with is not known here.
    server_gomaxprocs: null,
    shared_buffers: settings?.shared_buffers ?? null,
    shared_buffers_bytes: settings?.shared_buffers_bytes ?? null,
  };
  // The preflight's notes: a check it judged slow rather than broken (searchPreflightVerdict),
  // with the server's log lines of it. A run directory with no preflight.json holds none.
  const preflightText = readIfPresent(`${dir}/preflight.json`);
  const preflight: { checks?: { name: string; note?: string; log_lines?: string[] }[] } =
    preflightText === undefined ? {} : JSON.parse(preflightText);
  for (const check of preflight.checks ?? []) {
    if (check.note === undefined) continue;
    const lines = check.log_lines ?? [];
    notes.push(
      `preflight ${check.name}: ${check.note}${lines.length === 0 ? "" : `; the server logged: ${lines.join(" | ")}`}`
    );
  }
  // The lock-wait phase: its sessions, whose transactions are the recipe's own, and each
  // transaction it saw wait on its holder, which takes its wait's path.
  const lockWaits = readLockWaits(dir, run.inputs.lock_waits, evidenceFailures);
  const recipeSessions = lockWaits?.sessions ?? [];
  const waiterPaths = new Map<string, number>();
  for (const record of lockWaits?.waits ?? []) {
    const index = PATHS.findIndex((path) => path.wait === record.holder?.lock);
    for (const waiter of record.waiters) {
      if (waiter.vxid === "" || index < 0) continue;
      waiterPaths.set(`${waiter.pid}:${waiter.backend_start_us}:${waiter.vxid}`, index);
    }
  }

  // Samples: the window's coverage, every transaction any sample saw, the rows that name none,
  // and every statement seen in the window.
  const texts = new Map<string, { path: number; snippet: string }>();
  const transactions = new Map<string, Transaction>();
  const unidentified: Unidentified[] = [];
  const statements = new Map<string, Statement>();
  const listeners = new Set<number>();
  // Each sample row's columns, by name: their positions, read once from the header.
  let columnIndex = new Map<string, number>();
  let clockTicksPerSecond: number | null = null;
  let firstUs: number | null = null;
  let previousUs: number | null = null;
  let sampleIndex = -1;
  let samplesInWindow = 0;
  let sampleErrors = 0;
  let sampleVersion: number | null = null;
  // The gaps between samples that are judged: each that overlaps the window, and the one on
  // either side of it, since a transaction no sample saw lasted less than two gaps end to end.
  let maxGapUs = 0;
  let maxGapAt = 0;
  // What the sampler recorded of the sample that ended the widest gap: how late it was sent and
  // how long its statement took to answer (runSample), where it recorded them.
  type EndedBy = { late_ms: number; query_ms: number } | null;
  let maxGapEndedBy: EndedBy = null;
  let gapBefore: { gapUs: number; atUs: number; endedBy: EndedBy } | null = null;
  let gapAfterJudged = false;
  const judgeGap = (gapUs: number, atUs: number, endedBy: EndedBy) => {
    if (gapUs > maxGapUs) {
      maxGapUs = gapUs;
      maxGapAt = atUs;
      maxGapEndedBy = endedBy;
    }
  };
  // The transactions the previous sample saw, in the window or out of it, so a transaction's
  // first absence is the first sample without it wherever that falls; and the transactions one
  // of whose bounds is the time of the next sample.
  let present = new Set<Transaction>();
  let awaitingAfterFirst: Transaction[] = [];
  let awaitingAfterGone: Transaction[] = [];
  for await (const line of gzipLines(`${dir}/samples.ndjson.gz`)) {
    // A line of the sampler's own file, in the shape runSample writes it.
    const record: {
      type: string;
      version?: number;
      columns?: string[];
      clock_ticks?: number | null;
      key?: string;
      query?: string;
      t_us?: number;
      late_ms?: number;
      query_ms?: number;
      rows?: unknown[][];
      message?: string;
    } = JSON.parse(line);
    if (record.type === "header") {
      sampleVersion = record.version ?? null;
      columnIndex = new Map((record.columns ?? []).map((column, index) => [column, index]));
      clockTicksPerSecond = record.clock_ticks ?? null;
      continue;
    }
    if (record.type === "text") {
      const query = record.query ?? "";
      texts.set(record.key ?? "", { path: classify(query), snippet: query.slice(0, 4000) });
      continue;
    }
    const tUs = record.t_us ?? 0;
    if (record.type === "error") {
      if (tUs >= windowStart && tUs <= windowEnd) {
        sampleErrors++;
        notes.push(`sampler error at ${isoOf(tUs)}: ${record.message}`);
      }
      continue;
    }
    if (record.type !== "sample") continue;
    sampleIndex++;
    firstUs ??= tUs;
    if (previousUs !== null) {
      const endedBy =
        typeof record.late_ms === "number" && typeof record.query_ms === "number"
          ? { late_ms: record.late_ms, query_ms: record.query_ms }
          : null;
      if (tUs < windowStart) {
        gapBefore = { gapUs: tUs - previousUs, atUs: previousUs, endedBy };
      } else if (previousUs <= windowEnd) {
        if (gapBefore !== null) judgeGap(gapBefore.gapUs, gapBefore.atUs, gapBefore.endedBy);
        gapBefore = null;
        judgeGap(tUs - previousUs, previousUs, endedBy);
      } else if (!gapAfterJudged) {
        judgeGap(tUs - previousUs, previousUs, endedBy);
        gapAfterJudged = true;
      }
    }
    for (const tx of awaitingAfterFirst) tx.afterFirstUs = tUs;
    for (const tx of awaitingAfterGone) tx.afterGoneUs = tUs;
    awaitingAfterFirst = [];
    awaitingAfterGone = [];
    const inWindow = tUs >= windowStart && tUs <= windowEnd;
    if (inWindow) samplesInWindow++;
    const seen = new Set<Transaction>();
    for (const values of record.rows ?? []) {
      const row = { get: (column: string) => values[columnIndex.get(column) ?? -1] };
      const pid = Number(row.get("pid"));
      const backendStart = row.get("backend_start_us");
      const queryStart = row.get("query_start_us");
      const textKey = backendKey(pid, backendStart, queryStart);
      const text = texts.get(textKey);
      if (text !== undefined && /^\s*listen\s/i.test(text.snippet)) listeners.add(pid);
      const xactStartValue = row.get("xact_start_us");
      const xactStart = typeof xactStartValue === "number" ? xactStartValue : null;
      const vxid = String(row.get("vxid") ?? "");
      const cpu = typeof row.get("cpu_ticks") === "number" ? Number(row.get("cpu_ticks")) : null;
      const state = String(row.get("state") ?? "");
      const waitType = String(row.get("wait_event_type") ?? "");
      const wait = waitType === "" ? "" : `${waitType}:${String(row.get("wait_event") ?? "")}`;
      const migration = row.get("migration_lock") === true;
      const backendType = String(row.get("backend_type") ?? "");
      if (inWindow && typeof queryStart === "number" && text !== undefined && !migration) {
        const statementKey = textKey;
        let statement = statements.get(statementKey);
        if (statement === undefined) {
          statement = {
            pid,
            path: text.path,
            queryStartUs: queryStart,
            lastActiveUs: null,
            leftUs: null,
            activeSamples: 0,
            waits: new Set(),
            firstCpu: null,
            lastCpu: null,
            snippet: text.snippet.slice(0, 2000),
          };
          statements.set(statementKey, statement);
        }
        if (state === "active") {
          statement.lastActiveUs = tUs;
          statement.activeSamples++;
          if (wait !== "") statement.waits.add(wait);
          statement.firstCpu ??= cpu;
          statement.lastCpu = cpu ?? statement.lastCpu;
        } else if (statement.leftUs === null) {
          const stateChange = row.get("state_change_us");
          statement.leftUs = typeof stateChange === "number" ? stateChange : null;
        }
      }
      if (vxid === "" || typeof backendStart !== "number") {
        if (inWindow && (vxid !== "" || xactStart !== null)) {
          unidentified.push({
            pid,
            backendType,
            backendStartUs: typeof backendStart === "number" ? backendStart : null,
            application: String(row.get("application_name") ?? ""),
            migration,
            vxid,
            atUs: tUs,
            xactStartUs: xactStart,
          });
        }
        continue;
      }
      const activity: RowActivity = {
        text,
        state,
        wait,
        lockWait: text === undefined ? null : lockWaitPath(text.snippet, waitType),
        xid: String(row.get("backend_xid") ?? ""),
        xactStartUs: xactStart,
        queryId: String(row.get("query_id") ?? ""),
      };
      const key = `${pid}:${backendStart}:${vxid}`;
      let tx = transactions.get(key);
      if (tx === undefined) {
        tx = {
          pid,
          backendStartUs: backendStart,
          vxid,
          beforeUs: previousUs,
          firstSeenUs: tUs,
          afterFirstUs: null,
          lastSeenUs: tUs,
          lastIndex: sampleIndex,
          goneUs: null,
          afterGoneUs: null,
          gaps: 0,
          samples: 0,
          backendType,
          application: String(row.get("application_name") ?? ""),
          migration: false,
          first: activity,
          latest: activity,
          interior: newActivity(),
          firstCpu: cpu,
          lastCpu: cpu,
        };
        transactions.set(key, tx);
        awaitingAfterFirst.push(tx);
      } else {
        if (tx.lastIndex < sampleIndex - 1) {
          tx.gaps += sampleIndex - 1 - tx.lastIndex;
          tx.goneUs = null;
          tx.afterGoneUs = null;
        }
        // The row before this one is neither the first nor, now, the last.
        if (tx.samples >= 2) foldActivity(tx.interior, tx.latest);
        tx.latest = activity;
        tx.lastSeenUs = tUs;
        tx.lastIndex = sampleIndex;
      }
      tx.samples++;
      tx.migration ||= migration;
      tx.lastCpu = cpu ?? tx.lastCpu;
      seen.add(tx);
    }
    for (const tx of present) {
      if (!seen.has(tx)) {
        tx.goneUs = tUs;
        awaitingAfterGone.push(tx);
      }
    }
    present = seen;
    previousUs = tUs;
  }
  const lastUs = previousUs;
  if (sampleVersion !== SAMPLE_VERSION) {
    evidenceFailures.push(
      `the samples are of version ${sampleVersion ?? "none"}, not ${SAMPLE_VERSION}: a backend that held a vxid need not be a row of them, so no transaction's bounds hold`
    );
  }
  const coverage = {
    first_sample: firstUs === null ? null : isoOf(firstUs),
    last_sample: lastUs === null ? null : isoOf(lastUs),
    window_start: isoOf(windowStart),
    window_end: isoOf(windowEnd),
    samples_in_window: samplesInWindow,
    max_gap_ms: maxGapUs / 1000,
    max_gap_after: maxGapAt === 0 ? null : isoOf(maxGapAt),
    max_gap_ended_by: maxGapEndedBy,
    sampler_errors: sampleErrors,
    cpu: clockTicksPerSecond === null ? "unknown" : `${clockTicksPerSecond} ticks a second`,
  };
  if (firstUs === null || firstUs > windowStart) {
    evidenceFailures.push("the samples begin after the window starts");
  }
  if (lastUs === null || lastUs < windowEnd) {
    evidenceFailures.push("the samples end before the window ends");
  } else if (!gapAfterJudged) {
    evidenceFailures.push(
      "fewer than two samples follow the window's end, so a transaction open at its end has no bound"
    );
  }
  if (maxGapUs > MAX_GAP_US) {
    evidenceFailures.push(
      `two samples are ${maxGapUs / 1000} ms apart (after ${isoOf(maxGapAt)}), above 100 ms`
    );
  }
  if (sampleErrors > 0) {
    evidenceFailures.push(`the sampler failed ${sampleErrors} times inside the window`);
  }

  // The two loads: each its length, and what each kind got. The measured window's is the one the
  // head is decided on; the cold phase's runs the same kinds at the same rates first.
  const loadOf = (phase: RunPhase, lengthS: number): LoadSummary | null => {
    const text = readIfPresent(`${dir}/load/${phase}/summary.json`);
    if (text === undefined) {
      evidenceFailures.push(`load/${phase}/summary.json is missing: the ${phase} load did not run`);
      return null;
    }
    const summary = JSON.parse(text) as LoadSummary;
    const seconds = (summary.load_end_us - summary.load_start_us) / 1e6;
    if (seconds < lengthS - 1) {
      evidenceFailures.push(`the ${phase} load ran ${seconds} s, short of ${lengthS} s`);
    }
    for (const kind of KINDS) {
      if (run.inputs.rates[kind] > 0 && (summary.kinds[kind]?.ok ?? 0) === 0) {
        evidenceFailures.push(
          `no ${kind} request of the ${phase} load was answered 2xx, so that kind drove nothing there`
        );
      }
    }
    return summary;
  };
  const coldLoad = loadOf("cold", run.inputs.cold_s);
  const load: LoadSummary = loadOf("measured", run.inputs.duration_s) ?? {
    load_start_us: run.load_start_us,
    load_end_us: run.load_end_us,
    kinds: {},
  };

  // The logs: the recount's and the block index's lines, and the stub's batches.
  const measured = readLines(`${dir}/${run.logs.measured}`);
  const loggedIn = (line: string, from: number, to = windowEnd) => {
    const t = logTime(line);
    return t !== null && t >= from && t <= to;
  };
  const recountLog = measured.filter((line) => line.includes("coverage counts recount"));
  const windowLog = measured.filter(
    (line) => line.includes('msg="dispatch: block index"') && !/\bwindows=0\b/.test(line)
  );
  const recountLines = recountLog.filter((line) => loggedIn(line, windowStart)).length;
  const windowLines = windowLog.filter((line) => loggedIn(line, windowStart)).length;
  // The same lines in each phase: the cold phase's up to the measured window's start.
  const phaseLogLines: Record<RunPhase, Record<string, number>> = {
    cold: {
      recount: recountLog.filter((line) => loggedIn(line, windowStart, measuredStart)).length,
      "window-write": windowLog.filter((line) => loggedIn(line, windowStart, measuredStart)).length,
    },
    measured: {
      recount: recountLog.filter((line) => loggedIn(line, measuredStart)).length,
      "window-write": windowLog.filter((line) => loggedIn(line, measuredStart)).length,
    },
  };
  // The stub's answered batches in the window, and how many of their texts it answered from the
  // fixture's query vectors, which its log line counts where -query-vectors started it.
  const stubLines = readLines(`${dir}/${run.logs.stub}`).filter((line) => {
    const t = stubTime(line);
    return (
      t !== null &&
      t >= windowStart - 1_000_000 &&
      t <= windowEnd + 1_000_000 &&
      / HTTP 200$/.test(line)
    );
  });
  const stubBatches = stubLines.length;
  const queryVectorAnswers = stubLines.reduce(
    (sum, line) => sum + Number(/, ([0-9]+) from -query-vectors, HTTP 200$/.exec(line)?.[1] ?? 0),
    0
  );
  if (run.inputs.rates.search > 0 && queryVectorAnswers === 0) {
    notes.push(
      "the stub answered no search query from the fixture's query vectors: the load's meaning searches read outside the seeded vectors' space, and cost less than the fixture's queries do"
    );
  }

  // R3's reading program's verdicts, which the drive keeps as the reader wrote them: r3.json
  // over the measured window and the tail after the lock-wait phase, and r3-cold.json over the
  // cold phase, up to the measured window's start.
  const r3 = readR3(
    dir,
    "r3",
    measuredStart,
    windowEnd,
    `the measured window's start (${isoOf(measuredStart)}) through the tail after the lock-wait phase (${isoOf(windowEnd)})`,
    ""
  );
  const r3Cold = readR3(
    dir,
    "r3-cold",
    coldLoadStart ?? windowStart,
    measuredStart,
    `the cold phase's load (${isoOf(coldLoadStart ?? windowStart)}) through the measured window's start (${isoOf(measuredStart)})`,
    "in the cold phase, "
  );
  const r3Problems = r3.problems;
  // Every long transaction R3 confirmed in either span, the measured window's last: one open
  // across the boundary is in both.
  const r3ByKey = new Map([...r3Cold.byKey, ...r3.byKey]);
  // The stack each coverage record of either span names, by its transaction, for the inventory.
  const r3CoverageByTx = new Map<string, { reason: string; path: string }[]>();
  for (const record of [...(r3Cold.verdict?.Coverage ?? []), ...(r3.verdict?.Coverage ?? [])]) {
    if (record.Tx === undefined) continue;
    const identity = /^(\d+)@(-?\d+)#(.+)$/.exec(record.Tx);
    if (identity === null) continue;
    const key = `${identity[1]}:${identity[2]}:${identity[3]}`;
    const list = r3CoverageByTx.get(key) ?? [];
    list.push({ reason: record.Reason ?? "no reason", path: record.Path ?? "" });
    r3CoverageByTx.set(key, list);
  }

  // pg_stat_statements: the whole window (statements.json, from the reset at the measured boot to
  // the tail), and the reads at the measured window's start and at the measured load's end. The
  // cold phase's statements are the first of those reads, since the reset; the measured window's
  // are the difference from it to the whole window's.
  const statementRows = readStatements(`${dir}/statements.json`) ?? [];
  const measuredStartRows = readStatements(`${dir}/statements-measured-start.json`);
  const measuredEnd = readStatements(`${dir}/statements-measured-end.json`);
  for (const [name, rows] of [
    ["statements-measured-start.json", measuredStartRows],
    ["statements-measured-end.json", measuredEnd],
  ] as const) {
    if (rows === null) {
      evidenceFailures.push(`${name} is missing: the phases' statement statistics cannot be told apart`);
    }
  }
  const phaseStatements: Record<RunPhase, StatementRow[]> = {
    cold: measuredStartRows ?? [],
    measured: measuredStartRows === null ? [] : statementDelta(statementRows, measuredStartRows),
  };

  // A transaction counts where it can have been open inside the window: from the sample before
  // its first sighting to the one after its first absence, either end open where it is unknown.
  const all = [...transactions.values()].filter(
    (tx) =>
      (tx.beforeUs ?? Number.NEGATIVE_INFINITY) < windowEnd &&
      (tx.afterGoneUs ?? Number.POSITIVE_INFINITY) > windowStart
  );
  // A backend of the lock-wait phase's own, named as the phase named it, is the recipe's.
  const recipeBackend = (pid: number, backendStartUs: number | null, application: string) =>
    recipeSessions.some(
      (session) =>
        session.pid === pid &&
        session.backend_start_us === backendStartUs &&
        session.application_name === application
    );
  // Why a transaction is none of R2's, or null for one of the server's.
  const excludedAs = (
    pid: number,
    backendType: string,
    migration: boolean,
    backendStartUs: number | null,
    application: string
  ): string | null => {
    if (backendType !== "client backend") return `a ${backendType || "backend of no type"}`;
    if (listeners.has(pid)) return "a listen session";
    if (migration) return "the migration runner";
    if (recipeBackend(pid, backendStartUs, application)) return "a session of the recipe's own";
    for (const state of cacheStates.values()) {
      if (pid === state.pid && backendStartUs === state.backend_start_us) {
        return "the recipe's read of shared_buffers";
      }
    }
    return null;
  };
  const txExcludedAs = (tx: Transaction) =>
    excludedAs(tx.pid, tx.backendType, tx.migration, tx.backendStartUs, tx.application);
  const included = all.filter((tx) => txExcludedAs(tx) === null);
  const excluded = {
    listen_sessions: all.filter((tx) => listeners.has(tx.pid)).length,
    migration_runner: all.filter((tx) => tx.migration && !listeners.has(tx.pid)).length,
    not_client_backends: all.filter((tx) => tx.backendType !== "client backend").length,
    recipe_sessions: all.filter((tx) => recipeBackend(tx.pid, tx.backendStartUs, tx.application))
      .length,
  };
  const unidentifiedCounted = unidentified.filter(
    (row) =>
      excludedAs(row.pid, row.backendType, row.migration, row.backendStartUs, row.application) ===
      null
  );
  const suspects = unidentifiedCounted.filter(
    (row) => row.vxid !== "" || (row.xactStartUs !== null && row.atUs - row.xactStartUs > LONG_US)
  );
  const msPerTick = clockTicksPerSecond === null ? null : 1000 / clockTicksPerSecond;
  // CPU between a first and a last sighting; one sighting spans no time, so its CPU is unknown.
  const cpuMs = (first: number | null, last: number | null, sightings: number) =>
    msPerTick === null || first === null || last === null || sightings < 2
      ? "unknown"
      : (last - first) * msPerTick;
  const txKey = (tx: Transaction) => `${tx.pid}:${tx.backendStartUs}:${tx.vxid}`;
  // Each transaction's bounds (Transaction), its verdict on 5 s, its activity, its path and its
  // phase. Past 5 s takes a lower bound above 5 s from sightings with no gap; 5 s or less takes an
  // upper bound of at most 5 s; anything else, gaps, an unknown end or bounds either side of 5 s,
  // is indeterminate. The reported xact_start bounds nothing and is reported apart. Its path is
  // the wait whose holder the lock-wait phase saw it wait on, else the R1 group its statements
  // name, else the moved wait whose lock a sighting of it waited on, else the census path its
  // statements name (PathDef). It is the cold phase's only where it ended before the measured
  // window started, the sample after its first absence coming no later than that start; one that
  // can have been open in the measured window, however briefly, is the measured window's.
  interface Judged {
    tx: Transaction;
    lowerUs: number;
    upperUs: number | null;
    verdict: Verdict;
    why: string | null;
    activity: Activity;
    activityFrom: string;
    path: number;
    phase: RunPhase;
  }
  const judge = (tx: Transaction): Judged => {
    const lowerUs =
      tx.gaps > 0 || tx.afterFirstUs === null ? 0 : Math.max(0, tx.lastSeenUs - tx.afterFirstUs);
    const upperUs =
      tx.gaps > 0 || tx.beforeUs === null || tx.afterGoneUs === null
        ? null
        : tx.afterGoneUs - tx.beforeUs;
    let verdict: Verdict = "indeterminate";
    let why: string | null = null;
    if (tx.gaps > 0) {
      why = `${tx.gaps} samples between its first and last sightings lacked its vxid`;
    } else if (lowerUs > LONG_US) {
      verdict = "over 5 s";
    } else if (upperUs !== null && upperUs <= LONG_US) {
      verdict = "5 s or less";
    } else if (tx.beforeUs === null) {
      why = "the first sample saw it, so its start is unbounded";
    } else if (tx.goneUs === null) {
      why = "it was open at the last sample, so its end is unbounded";
    } else if (tx.afterGoneUs === null) {
      why = "no sample follows the first one that lacked it, so its end is unbounded";
    } else {
      why = "its bounds lie either side of 5 s";
    }
    let activity = tx.interior;
    let activityFrom = "the sightings between its first and last";
    if (activity.rows === 0) {
      activity = newActivity();
      foldActivity(activity, tx.first);
      if (tx.samples > 1) foldActivity(activity, tx.latest);
      activityFrom = "its first and last sightings, which can report a neighbouring transaction";
    }
    const lockWait = activity.lockWaits.size === 0 ? null : Math.min(...activity.lockWaits);
    const path =
      waiterPaths.get(txKey(tx)) ??
      (PATHS[activity.path]?.role === "r1" ? activity.path : (lockWait ?? activity.path));
    const phase: RunPhase =
      (tx.afterGoneUs ?? Number.POSITIVE_INFINITY) <= measuredStart ? "cold" : "measured";
    return { tx, lowerUs, upperUs, verdict, why, activity, activityFrom, path, phase };
  };
  const judged = included.map(judge);
  const judgedByKey = new Map(judged.map((judgement) => [txKey(judgement.tx), judgement]));
  // A target is a transaction of an R1 group or a moved wait: the head keeps each within 5 s.
  const target = (judgement: Judged) => PATHS[judgement.path]?.role !== "census";
  const describe = (judgement: Judged) => {
    const { tx, activity } = judgement;
    const beside = new Set<string>();
    for (const other of judged) {
      if (
        other !== judgement &&
        other.tx.firstSeenUs <= tx.lastSeenUs &&
        other.tx.lastSeenUs >= tx.firstSeenUs
      ) {
        beside.add(pathID(other.path));
      }
    }
    return {
      pid: tx.pid,
      backend_start: isoOf(tx.backendStartUs),
      vxid: tx.vxid,
      phase: judgement.phase,
      verdict: judgement.verdict,
      indeterminate_because: judgement.why,
      first_seen: isoOf(tx.firstSeenUs),
      last_seen: isoOf(tx.lastSeenUs),
      first_absent: tx.goneUs === null ? null : isoOf(tx.goneUs),
      samples: tx.samples,
      samples_lacking_it_between: tx.gaps,
      open_at_least_ms: judgement.lowerUs / 1000,
      open_at_most_ms: judgement.upperUs === null ? null : judgement.upperUs / 1000,
      r3_age_ms: r3ByKey.get(txKey(tx))?.AgeMs ?? null,
      reported_xact_start: activity.xactStartUs === null ? null : isoOf(activity.xactStartUs),
      reported_xact_age_ms:
        activity.xactStartUs === null ? null : (tx.lastSeenUs - activity.xactStartUs) / 1000,
      activity_from: judgement.activityFrom,
      cpu_ms_while_sampled: cpuMs(tx.firstCpu, tx.lastCpu, tx.samples),
      application_name: tx.application,
      states: [...activity.states],
      wait_events: [...activity.waits],
      backend_xids: [...activity.xids],
      statements: [...activity.statements.values()].map((text) => text.slice(0, 2000)),
      open_beside: [...beside].sort(),
    };
  };
  const statementList = [...statements.values()].filter(
    (statement) => !listeners.has(statement.pid)
  );
  // A statement's length is known only within bounds: at least to its last sighting active, at
  // most to the state_change of its first sighting out of it, which comes after its work and its
  // answer. Either is unknown (null) where no sample saw it.
  const statementLowerUs = (statement: Statement) =>
    statement.lastActiveUs === null ? null : statement.lastActiveUs - statement.queryStartUs;
  const statementUpperUs = (statement: Statement) =>
    statement.leftUs === null ? null : statement.leftUs - statement.queryStartUs;
  const knownMs = (values: (number | null)[]) =>
    values.filter((value): value is number => value !== null).map((value) => value / 1000);

  // The rows of a span that are a path's: a moved wait's take its lock, another path's name it.
  // Each statement's path is read once, whichever spans hold it (classify; no pattern of PATHS is
  // global, so a pattern's test holds no state between rows).
  const queryPaths = new Map<string, number>();
  const callsOf = (rows: StatementRow[], def: PathDef, index: number) =>
    rows.filter((row) => {
      if (def.role === "moved-wait") return def.patterns.some((pattern) => pattern.test(row.query));
      let path = queryPaths.get(row.query);
      if (path === undefined) {
        path = classify(row.query);
        queryPaths.set(row.query, path);
      }
      return index !== OTHER_PATH && path === index;
    });
  const paths: PathReport[] = PATHS.map((def, index) => {
    const mine = judged.filter((judgement) => judgement.path === index);
    let longest: Judged | null = null;
    for (const judgement of mine) {
      if (longest === null || judgement.lowerUs > longest.lowerUs) longest = judgement;
    }
    // A moved wait's statements are those that take its lock; another path's, those it names.
    const ofPath = (text: string) =>
      def.role === "moved-wait"
        ? def.patterns.some((pattern) => pattern.test(text))
        : index !== OTHER_PATH && classify(text) === index;
    const myStatements = statementList.filter((statement) =>
      def.role === "moved-wait" ? ofPath(statement.snippet) : statement.path === index
    );
    let longestStatement: Statement | null = null;
    for (const statement of myStatements) {
      const lower = statementLowerUs(statement);
      if (
        lower !== null &&
        (longestStatement === null || lower > (statementLowerUs(longestStatement) ?? 0))
      ) {
        longestStatement = statement;
      }
    }
    const longestUpper = longestStatement === null ? null : statementUpperUs(longestStatement);
    const calls = callsOf(statementRows, def, index);
    const httpOk: Record<string, number> = {};
    for (const kind of def.kinds) httpOk[kind] = load.kinds[kind]?.ok ?? 0;
    const logLines: Record<string, number> = {
      recount: recountLines,
      "window-write": windowLines,
    };
    const driven = {
      sampled_transactions: mine.length,
      statement_calls: calls.reduce((sum, row) => sum + row.calls, 0),
      statement_max_ms:
        calls.length === 0 ? null : Math.max(...calls.map((row) => row.max_exec_time)),
      http_ok: httpOk,
      log_lines: logLines[def.id] ?? 0,
    };
    return {
      id: def.id,
      title: def.title,
      role: def.role,
      transactions: mine.length,
      over_5s: mine.filter((judgement) => judgement.verdict === "over 5 s").length,
      indeterminate: mine.filter((judgement) => judgement.verdict === "indeterminate").length,
      r3_confirmed: mine.filter((judgement) => r3ByKey.has(txKey(judgement.tx))).length,
      longest: longest === null ? null : describe(longest),
      statements: {
        seen: myStatements.length,
        seen_active: myStatements.filter((statement) => statement.lastActiveUs !== null).length,
        seen_ending: myStatements.filter((statement) => statement.leftUs !== null).length,
        at_least_ms: quantiles(knownMs(myStatements.map(statementLowerUs))),
        at_most_ms: quantiles(knownMs(myStatements.map(statementUpperUs))),
        longest:
          longestStatement === null
            ? null
            : {
                pid: longestStatement.pid,
                query_start: isoOf(longestStatement.queryStartUs),
                at_least_ms: (statementLowerUs(longestStatement) ?? 0) / 1000,
                at_most_ms: longestUpper === null ? null : longestUpper / 1000,
                wait_events: [...longestStatement.waits],
                cpu_ms_while_sampled: cpuMs(
                  longestStatement.firstCpu,
                  longestStatement.lastCpu,
                  longestStatement.activeSamples
                ),
                statement: longestStatement.snippet,
              },
      },
      driven,
      // A path's work ran on evidence of that work: a sampled transaction of it, a call of its
      // statements or a log line of its own. A request answered 2xx is no such evidence alone.
      driven_by_evidence:
        driven.sampled_transactions > 0 || driven.statement_calls > 0 || driven.log_lines > 0,
      phases: Object.fromEntries(
        (["cold", "measured"] as const).map((phase) => {
          const ours = mine.filter((judgement) => judgement.phase === phase);
          let longestHere: Judged | null = null;
          for (const judgement of ours) {
            if (longestHere === null || judgement.lowerUs > longestHere.lowerUs) {
              longestHere = judgement;
            }
          }
          const phaseDriven = {
            sampled_transactions: ours.length,
            statement_calls: callsOf(phaseStatements[phase], def, index).reduce(
              (sum, row) => sum + row.calls,
              0
            ),
            log_lines: phaseLogLines[phase][def.id] ?? 0,
          };
          const counts: PhaseCounts = {
            transactions: ours.length,
            over_5s: ours.filter((judgement) => judgement.verdict === "over 5 s").length,
            indeterminate: ours.filter((judgement) => judgement.verdict === "indeterminate").length,
            r3_confirmed: ours.filter((judgement) => r3ByKey.has(txKey(judgement.tx))).length,
            longest: longestHere === null ? null : describe(longestHere),
            driven: phaseDriven,
            driven_by_evidence:
              phaseDriven.sampled_transactions > 0 ||
              phaseDriven.statement_calls > 0 ||
              phaseDriven.log_lines > 0,
          };
          return [phase, counts];
        })
      ) as Record<RunPhase, PhaseCounts>,
    };
  });
  const long = judged
    .filter((judgement) => judgement.verdict === "over 5 s")
    .sort((a, b) => b.lowerUs - a.lowerUs);
  const indeterminate = judged
    .filter((judgement) => judgement.verdict === "indeterminate")
    .sort((a, b) => b.lowerUs - a.lowerUs);

  // Each driven site of the plan as the lock-wait phase drove it, with every transaction the phase
  // saw wait on its holder as the samples and R3 saw it.
  const waits: WaitReport[] = run.inputs.lock_waits.sites.map(({ id, lock }) => {
    const record = lockWaits?.waits.find((candidate) => candidate.id === id) ?? null;
    const site = SITES.find((candidate) => candidate.id === id);
    const problems =
      record === null
        ? [`the lock-wait phase holds no record of it${lockWaits === null ? " (no phase)" : ""}`]
        : waitProblems(record, run.inputs.lock_waits);
    if (site?.lock !== lock) problems.push(`this recipe drives no such site on the ${lock} lock`);
    if (record !== null && record.holder.lock !== lock) {
      problems.push(`the phase held the ${record.holder.lock} lock, not the plan's ${lock}`);
    }
    const waiting = (record?.waiters ?? []).map((waiter) => {
      const key = `${waiter.pid}:${waiter.backend_start_us}:${waiter.vxid}`;
      return { waiter, judgement: judgedByKey.get(key), r3: r3ByKey.get(key) };
    });
    if (
      record?.reached?.how === "blocked waiter" &&
      !waiting.some(({ judgement }) => judgement !== undefined)
    ) {
      problems.push("no sample saw a transaction of a waiter the holder blocked");
    }
    let longest: Judged | undefined;
    for (const { judgement } of waiting) {
      if (judgement !== undefined && (longest === undefined || judgement.lowerUs > longest.lowerUs))
        longest = judgement;
    }
    const over = waiting.filter(({ judgement }) => judgement?.verdict === "over 5 s");
    return {
      id,
      lock,
      path: PATHS.find((path) => path.wait === lock)?.id ?? "other",
      site: site?.site ?? record?.site ?? "",
      driven: problems.length === 0,
      problems,
      phase: record,
      waiting_transactions: waiting.map(({ waiter, judgement, r3 }) => ({
        pid: waiter.pid,
        backend_start: isoOf(waiter.backend_start_us),
        vxid: waiter.vxid,
        application_name: waiter.application_name,
        first_blocked: isoOf(waiter.first_us),
        last_blocked: isoOf(waiter.last_us),
        sampled: judgement?.verdict ?? "no sample saw it",
        open_at_least_ms: judgement === undefined ? null : judgement.lowerUs / 1000,
        open_at_most_ms:
          judgement === undefined || judgement.upperUs === null ? null : judgement.upperUs / 1000,
        r3: r3 === undefined ? null : { tx: r3.Tx, age_ms: r3.AgeMs, path: r3.Path },
      })),
      sampled_over_5s: over.length,
      r3_confirmed: waiting.filter(({ r3 }) => r3 !== undefined).length,
      confirmed_long: over.filter(({ r3 }) => r3 !== undefined).length,
      longest: longest === undefined ? null : describe(longest),
    };
  });

  // The census: every transaction of a census path that the samples saw open past 5 s or could
  // not judge against it, and every one R3 confirmed long that is no target, each with its path,
  // identity and age. It fails nothing; the issues filed after the roll start from it.
  interface CensusEntry {
    path: string | null;
    excluded_as: string | null;
    pid: number;
    backend_start: string;
    vxid: string;
    application_name: string;
    sampled: Verdict | null;
    indeterminate_because: string | null;
    open_at_least_ms: number | null;
    open_at_most_ms: number | null;
    first_seen: string;
    last_seen: string;
    wait_events: string[];
    statements: string[];
    r3: {
      tx: string;
      age_ms: number;
      ended: boolean;
      length_ms: number;
      length_min_ms: number;
      path: string;
    } | null;
  }
  const censusEntry = (
    tx: Transaction,
    judgement: Judged | undefined,
    r3: R3Transaction | undefined
  ): CensusEntry => ({
    path: judgement === undefined ? null : pathID(judgement.path),
    excluded_as: judgement === undefined ? (txExcludedAs(tx) ?? "outside the window") : null,
    pid: tx.pid,
    backend_start: isoOf(tx.backendStartUs),
    vxid: tx.vxid,
    application_name: tx.application,
    sampled: judgement?.verdict ?? null,
    indeterminate_because: judgement?.why ?? null,
    open_at_least_ms: judgement === undefined ? null : judgement.lowerUs / 1000,
    open_at_most_ms:
      judgement === undefined || judgement.upperUs === null ? null : judgement.upperUs / 1000,
    first_seen: isoOf(tx.firstSeenUs),
    last_seen: isoOf(tx.lastSeenUs),
    wait_events: judgement === undefined ? [] : [...judgement.activity.waits],
    statements:
      judgement === undefined ? [] : [...judgement.activity.statements.keys()].slice(0, 3),
    r3:
      r3 === undefined
        ? null
        : {
            tx: r3.Tx,
            age_ms: r3.AgeMs,
            ended: r3.Ended,
            length_ms: r3.LengthMs,
            length_min_ms: r3.LengthMinMs,
            path: r3.Path,
          },
  });
  // The census is the measured window's: its census paths' long and unjudged transactions, and
  // every one R3's reading of it confirmed long that is no target. The cold phase's long
  // transactions, on every path, are the cold inventory below instead.
  const census: CensusEntry[] = [];
  const inCensus = new Set<string>();
  for (const judgement of [...long, ...indeterminate]) {
    if (target(judgement) || judgement.phase !== "measured") continue;
    const key = txKey(judgement.tx);
    inCensus.add(key);
    census.push(censusEntry(judgement.tx, judgement, r3ByKey.get(key)));
  }
  const r3Unmatched: R3Transaction[] = [...r3.unnamed];
  for (const [key, confirmed] of r3.byKey) {
    const judgement = judgedByKey.get(key);
    const tx = transactions.get(key);
    if (tx === undefined) {
      r3Unmatched.push(confirmed);
    } else if (
      (judgement === undefined || (!target(judgement) && judgement.phase === "measured")) &&
      !inCensus.has(key)
    ) {
      inCensus.add(key);
      census.push(censusEntry(tx, judgement, confirmed));
    }
  }
  const censusPaths: CensusPath[] = [];
  for (const def of PATHS) {
    const entries = census.filter((entry) => entry.path === def.id);
    if (entries.length === 0) continue;
    const atLeast = entries.flatMap((entry) => entry.open_at_least_ms ?? []);
    const r3Ages = entries.flatMap((entry) => entry.r3?.age_ms ?? []);
    censusPaths.push({
      path: def.id,
      title: def.title,
      sampled_over_5s: entries.filter((entry) => entry.sampled === "over 5 s").length,
      unresolved: entries.filter((entry) => entry.sampled === "indeterminate").length,
      r3_confirmed: entries.filter((entry) => entry.r3 !== null).length,
      longest_open_at_least_ms: atLeast.length === 0 ? null : Math.max(...atLeast),
      longest_r3_age_ms: r3Ages.length === 0 ? null : Math.max(...r3Ages),
    });
  }

  // The cold inventory: every transaction of the cold phase that the samples saw open past 5 s or
  // could not judge against it, or that R3 confirmed long, on any path, R2's left-out ones named
  // as such, and each one R3 confirmed long in the cold phase that no sample saw. Each carries its
  // code path (R3's stack), the pages its statements read and its wait events. It fails no
  // expectation; the cold cases it lists are resolved apart from the measured window's verdict. A
  // transaction belongs to it when it was open in the cold phase, first seen before the measured
  // window's start, so one that spans that start is in this inventory and judged in the measured
  // window as well.
  const coldJudged = all
    .filter((tx) => tx.firstSeenUs < measuredStart)
    .map((tx) => judgedByKey.get(txKey(tx)) ?? judge(tx))
    .filter(
      (judgement) => judgement.verdict !== "5 s or less" || r3ByKey.has(txKey(judgement.tx))
    )
    .sort((a, b) => b.lowerUs - a.lowerUs);
  const coldPlans = await readPlans(
    `${dir}/logs/postgresql.log`,
    run.database ?? "",
    new Set(coldJudged.map((judgement) => judgement.tx.pid))
  );
  const coldCosts = new Map(phaseStatements.cold.map((row) => [row.queryid, row]));
  const coldEntry = (judgement: Judged): ColdEntry => {
    const { tx, activity } = judgement;
    const key = txKey(tx);
    const confirmed = r3ByKey.get(key);
    const coverage = r3CoverageByTx.get(key) ?? [];
    const from = tx.beforeUs ?? tx.firstSeenUs;
    const to = tx.afterGoneUs ?? tx.lastSeenUs + 1_000_000;
    const excludedAs = txExcludedAs(tx);
    return {
      path: excludedAs === null ? pathID(judgement.path) : null,
      role: excludedAs === null ? (PATHS[judgement.path]?.role ?? "census") : null,
      excluded_as: excludedAs,
      pid: tx.pid,
      backend_start: isoOf(tx.backendStartUs),
      vxid: tx.vxid,
      application_name: tx.application,
      sampled: judgement.verdict,
      indeterminate_because: judgement.why,
      open_at_least_ms: judgement.lowerUs / 1000,
      open_at_most_ms: judgement.upperUs === null ? null : judgement.upperUs / 1000,
      first_seen: isoOf(tx.firstSeenUs),
      last_seen: isoOf(tx.lastSeenUs),
      states: [...activity.states],
      wait_events: [...activity.waits],
      statements: [...activity.statements.values()].map((text) => text.slice(0, 2000)),
      query_ids: [...activity.queryIds],
      code_path: confirmed?.Path ?? coverage.find((record) => record.path !== "")?.path ?? null,
      r3:
        confirmed === undefined
          ? null
          : {
              tx: confirmed.Tx,
              age_ms: confirmed.AgeMs,
              length_min_ms: confirmed.LengthMinMs,
              length_ms: confirmed.LengthMs,
            },
      r3_coverage: coverage.map((record) => record.reason),
      pages_read: {
        plans: coldPlans.filter((plan) => {
          const endUs = rfc3339Micros(plan.ended);
          return plan.pid === tx.pid && endUs > from && endUs - plan.duration_ms * 1000 < to;
        }),
        statements: [...activity.queryIds].flatMap((id) => {
          const row = coldCosts.get(id);
          return row === undefined ? [] : [statementCost(row)];
        }),
      },
    };
  };
  const coldInventory: ColdEntry[] = coldJudged.map(coldEntry);
  const coldUnmatched: R3Transaction[] = [...r3Cold.unnamed];
  for (const [key, confirmed] of r3Cold.byKey) {
    if (!transactions.has(key)) coldUnmatched.push(confirmed);
  }
  const coldPaths: Record<string, { transactions: number; over_5s: number; longest_open_at_least_ms: number }> =
    {};
  for (const entry of coldInventory) {
    const name = entry.path ?? `left out: ${entry.excluded_as}`;
    const counted = coldPaths[name] ?? { transactions: 0, over_5s: 0, longest_open_at_least_ms: 0 };
    counted.transactions++;
    if (entry.sampled === "over 5 s") counted.over_5s++;
    counted.longest_open_at_least_ms = Math.max(
      counted.longest_open_at_least_ms,
      entry.open_at_least_ms ?? 0
    );
    coldPaths[name] = counted;
  }
  // What each phase's load got that was no answer or a 5xx: the measured window's fail the head,
  // the cold phase's are listed with the cold inventory.
  const serverErrorsOf = (summary: LoadSummary | null) =>
    Object.entries(summary?.kinds ?? {}).flatMap(([kind, tally]) => {
      const serverErrors = Object.entries(tally.statuses)
        .filter(([status]) => status.startsWith("5"))
        .reduce((sum, [, count]) => sum + count, 0);
      return serverErrors > 0 || tally.transport_errors > 0
        ? [`${kind}: ${serverErrors} answers of 5xx and ${tally.transport_errors} with no answer`]
        : [];
    });
  const coldServerErrors = serverErrorsOf(coldLoad);
  if (coldInventory.length > 0 || coldUnmatched.length > 0) {
    notes.push(
      `the cold phase holds ${coldInventory.length} transactions open past 5 s or not judged against it, and ${coldUnmatched.length} R3 confirmed long that no sample saw (analysis.json cold_phase): each is a cold case of its own, resolved apart from the measured window's verdict`
    );
  }
  // What the cold phase's observation left unknown, kept whole: R3's coverage records and gaps
  // there, and the rows there that name no transaction. The measured window's verdict does not
  // read them, and each leaves the cold phase's transactions not proven within 5 s.
  const coldSuspects = suspects.filter((row) => row.atUs < measuredStart);
  const coldUnknown = {
    r3_coverage: r3Cold.verdict?.Coverage ?? [],
    r3_gaps: r3Cold.verdict?.Gaps ?? [],
    r3_problems: r3Cold.problems,
    rows_naming_none_unsettled: coldSuspects.map((row) => ({
      pid: row.pid,
      at: isoOf(row.atUs),
      vxid: row.vxid === "" ? null : row.vxid,
      reported_xact_start: row.xactStartUs === null ? null : isoOf(row.xactStartUs),
    })),
    not_judged_against_5s: coldInventory.filter((entry) => entry.sampled === "indeterminate").length,
  };
  if (
    coldUnknown.r3_coverage.length + coldUnknown.r3_gaps.length + coldUnknown.r3_problems.length +
      coldSuspects.length + coldUnknown.not_judged_against_5s >
    0
  ) {
    notes.push(
      `the cold phase's observation is incomplete: ${coldUnknown.r3_coverage.length} R3 coverage records, ${coldUnknown.r3_gaps.length} R3 gaps, ${coldUnknown.r3_problems.length} problems of R3's cold reading${coldUnknown.r3_problems.length === 0 ? "" : ` (${coldUnknown.r3_problems.join("; ")})`}, ${coldSuspects.length} rows naming no transaction and ${coldUnknown.not_judged_against_5s} transactions not judged against 5 s (analysis.json cold_phase.unknown); no transaction of the cold phase is proven within 5 s while they stand`
    );
  }
  for (const line of coldServerErrors) notes.push(`the cold phase's load: ${line}`);
  // What "cold" means in this run: the cache preparation the inputs state, and the state the drive
  // left the database's caches in before the measured boot, read rather than assumed.
  const coldStart = cacheStates.get("cold-start");
  const coldDefinition = {
    cache_preparation: run.inputs.cache_preparation ?? null,
    postgres_started:
      coldStart === undefined ? null : isoOf(coldStart.postmaster_start_us),
    postgres_restarted_since_the_first_boot:
      coldStart === undefined ? null : coldStart.postmaster_start_us > run.boot1_start_us,
    before_it: [
      "the fixture's copy (create database ... strategy file_copy), which writes every file of the run's database through the operating system's page cache",
      "the first boot: its migrations, its pre-serving fills, the leased fill passes it ran to their end (fills.json) and the preflight's reads",
      "pg_stat_statements_reset, and pg_buffercache's read of shared_buffers' buffer headers (cache-state-cold-start.json), which moves no page",
    ],
    page_cache:
      "not controlled: the drive runs unprivileged, drops no cache and reads no residency of the operating system's page cache",
    shared_buffers: Object.fromEntries(
      CACHE_STATE_LABELS.map((label) => [label, cacheStates.get(label) ?? null])
    ),
  };

  // The cache pressure the measured window ran under: embeddings_cosine at least 2.58 times
  // shared_buffers with track_io_timing on, the window's share of that index's block accesses
  // read from outside the buffer cache, and the embedding commit's time per block read over the
  // window from a valid pair of reads, beside production's from its own pair.
  const pressureBytes =
    (coldStart?.index_statio ?? []).find((row) => row.index === PRESSURE_INDEX)?.bytes ?? null;
  const buffersBytes = coldStart?.shared_buffers_bytes ?? null;
  if (pressureBytes === null || buffersBytes === null || !(buffersBytes > 0)) {
    evidenceFailures.push(
      `cache-state-cold-start.json gives no size of ${PRESSURE_INDEX} and of shared_buffers, so the run's cache pressure is not known`
    );
  } else if (pressureBytes * 100 < buffersBytes * PRESSURE_INDEX_RATIO * 100) {
    evidenceFailures.push(
      `${PRESSURE_INDEX} is ${pressureBytes} bytes, ${(pressureBytes / buffersBytes).toFixed(3)} times shared_buffers (${buffersBytes} bytes), below the ${PRESSURE_INDEX_RATIO} production's index puts on its buffer cache`
    );
  }
  if (settings?.track_io_timing !== "on") {
    evidenceFailures.push(
      `track_io_timing was ${JSON.stringify(settings?.track_io_timing ?? null)} for the run, not on, so no read's time is measured`
    );
  }
  const measuredShares = (cacheStates.get("measured-end")?.index_statio ?? []).map((row) =>
    indexShare(cacheStates.get("measured-start"), cacheStates.get("measured-end"), row.index)
  );
  const share = indexShare(cacheStates.get("measured-start"), cacheStates.get("measured-end"), PRESSURE_INDEX);
  if (!share.valid) {
    evidenceFailures.push(
      `the measured window gives no share of ${PRESSURE_INDEX}'s block accesses read from outside the buffer cache: ${share.problems.join("; ")}`
    );
  }
  const windowPair = statementPair(embeddingCommitReads(measuredStartRows), embeddingCommitReads(measuredEnd), {
    before: "the measured window's start (statements-measured-start.json)",
    after: "the measured load's end (statements-measured-end.json)",
  });
  if (!windowPair.valid) {
    evidenceFailures.push(
      `the measured window has no valid pair of reads of the embedding commit's statement, so it gives no time per block read: ${windowPair.problems.join("; ")}`
    );
  }
  const productionPair =
    production === null
      ? null
      : statementPair([production.before], [production.after], {
          before: `production's read at ${production.at[0]}`,
          after: `production's read at ${production.at[1]}`,
        });
  const driveMs = windowPair.ms_per_block_read;
  const productionMs = productionPair?.ms_per_block_read ?? null;
  // Whether the drive's storage is slower per block read than production's, the same, or faster.
  const storage: "slower" | "same" | "faster" | "unknown" =
    driveMs === null || productionMs === null
      ? "unknown"
      : driveMs > productionMs
        ? "slower"
        : driveMs === productionMs
          ? "same"
          : "faster";
  // The base run a head run is compared with: its inputs, processors, memory and PostgreSQL
  // settings must be this run's, and its window's share and time per block read stand beside
  // this one's.
  let compared: { dir: string; same: Record<string, boolean>; pressure: unknown } | null = null;
  if (comparedDir !== undefined) {
    const same: Record<string, boolean> = {};
    for (const name of ["inputs.json", "resources.json", "postgres-settings.json"]) {
      const theirs = readIfPresent(`${comparedDir}/${name}`);
      const ours = readIfPresent(`${dir}/${name}`);
      same[name] = theirs !== undefined && theirs === ours;
    }
    const theirText = readIfPresent(`${comparedDir}/analysis.json`);
    const theirs: unknown = theirText === undefined ? null : JSON.parse(theirText);
    compared = {
      dir: comparedDir,
      same,
      pressure:
        theirs !== null && typeof theirs === "object" && "pressure" in theirs ? theirs.pressure : null,
    };
  }
  const pressure = {
    index: PRESSURE_INDEX,
    index_bytes: pressureBytes,
    shared_buffers_bytes: buffersBytes,
    index_to_shared_buffers: pressureBytes === null || !buffersBytes ? null : pressureBytes / buffersBytes,
    required_index_to_shared_buffers: PRESSURE_INDEX_RATIO,
    track_io_timing: settings?.track_io_timing ?? null,
    cache_preparation: run.inputs.cache_preparation ?? null,
    measured_window: {
      from: isoOf(cacheStates.get("measured-start")?.taken_us ?? measuredStart),
      to: isoOf(cacheStates.get("measured-end")?.taken_us ?? run.load_end_us),
      read_share: share,
      base_floor: PRESSURE_READ_SHARE_FLOOR,
      every_index: measuredShares,
    },
    time_per_block_read: {
      statement:
        "the embedding commit (embedqueue.commitEmbeddings, update embeddings e set embedding = v.embedding::vector ...)",
      measured_window: windowPair,
      production:
        production === null
          ? null
          : { file: productionPath, sha256: production.sha256, sources: production.sources, reads_at: production.at, pair: productionPair },
      storage,
    },
    hnsw_insert_cost: {
      production_reported: {
        shared_blk_read_ms: PRODUCTION_HNSW_INSERT.shared_blk_read_s * 1000,
        rows: PRODUCTION_HNSW_INSERT.rows,
        shared_blk_read_ms_per_row: (PRODUCTION_HNSW_INSERT.shared_blk_read_s * 1000) / PRODUCTION_HNSW_INSERT.rows,
      },
      measured_window: {
        elapsed_ms_per_row: windowPair.elapsed_ms_per_row,
        shared_blk_read_ms_per_row: windowPair.shared_blk_read_ms_per_row,
        shared_blks_read_per_row: windowPair.shared_blks_read_per_row,
        shared_blks_hit_per_row: windowPair.shared_blks_hit_per_row,
        rows_per_call: windowPair.rows_per_call,
      },
      production_pair:
        productionPair === null
          ? null
          : {
              elapsed_ms_per_row: productionPair.elapsed_ms_per_row,
              shared_blk_read_ms_per_row: productionPair.shared_blk_read_ms_per_row,
              shared_blks_read_per_row: productionPair.shared_blks_read_per_row,
              rows_per_call: productionPair.rows_per_call,
            },
      cold_phase_since_the_reset: (embeddingCommitRows(measuredStartRows) ?? []).map(statementCost),
      lock_wait_phase_and_tail: statementPair(embeddingCommitReads(measuredEnd), embeddingCommitReads(statementRows), {
        before: "the measured load's end (statements-measured-end.json)",
        after: "the tail's end (statements.json)",
      }),
    },
    compared_run: compared,
  };

  failures.push(...evidenceFailures);
  // On storage slower per block read than production's, a long transaction of an R1 group or a
  // moved wait that waited on I/O at every sample of it does not count until the run is made
  // again on storage no slower than production's; these are its lines, apart from the failures.
  const ioWaitLines: string[] = [];
  const ioWaitAlone = (judgement: Judged) =>
    storage === "slower" &&
    judgement.activity.rows > 0 &&
    judgement.activity.ioRows === judgement.activity.rows;
  // Each kind of failure lists its first FAILURE_LINES and counts the rest, which analysis.json
  // lists.
  const listFailures = (lines: string[], what: string) => {
    failures.push(...lines.slice(0, FAILURE_LINES));
    if (lines.length > FAILURE_LINES) {
      failures.push(`and ${lines.length - FAILURE_LINES} more ${what}`);
    }
  };
  if (expect === "baseline") {
    // The base, with the head's R3 log applied, reproduces each R1 group and each moved wait: a
    // transaction of it that the samples see open past 5 s and that R3 confirms long, in either
    // phase, and the note names the phase. A group --historical-fixes names is accepted through
    // the commit that removed its cause, and must not reproduce here in either phase; its control
    // is the base with that commit's change reverted. R3's observation must be complete in both.
    failures.push(...r3Cold.problems, ...r3Problems);
    // c-cause-named's step 2 counts a base run only under production's cache pressure: at least
    // 0.521 of embeddings_cosine's block accesses in the measured window are reads from outside
    // the buffer cache, as production's were.
    if (share.read_share !== null && share.read_share < PRESSURE_READ_SHARE_FLOOR) {
      failures.push(
        `the measured window read ${share.read_share.toFixed(3)} of ${PRESSURE_INDEX}'s ${share.accesses} block accesses from outside the buffer cache, below the base's floor of ${PRESSURE_READ_SHARE_FLOOR}, so it is no run under production's cache pressure`
      );
    }
    for (const [index, def] of PATHS.entries()) {
      if (def.role !== "r1") continue;
      const over = long.filter((judgement) => judgement.path === index);
      const confirmed = over.filter((judgement) => r3ByKey.has(txKey(judgement.tx)));
      const longest = paths[index]?.longest ?? null;
      const commit = historicalFixes.get(def.id);
      if (commit !== undefined) {
        if (over.length > 0) {
          failures.push(
            `R1 group ${def.id} has ${over.length} transactions open past 5 s here, so ${commit}, which --historical-fixes names, did not remove its cause before this build`
          );
        } else {
          notes.push(
            `R1 group ${def.id} is accepted through ${commit}, the commit that removed its cause: its control is this base with that commit's change reverted, driven the same way`
          );
        }
      } else if (longest === null) {
        failures.push(`R1 group ${def.id} was not seen in any sample`);
      } else if (over.length === 0) {
        failures.push(
          `R1 group ${def.id}: no transaction of it held one vxid across more than 5 s of samples in either phase; its longest was open at least ${longest.open_at_least_ms} ms`
        );
      } else if (confirmed.length === 0) {
        failures.push(
          `R1 group ${def.id}: ${over.length} transactions held one vxid across more than 5 s of samples, and R3 confirmed none of them long`
        );
      } else {
        const where = (["cold", "measured"] as const).flatMap((phase) => {
          const here = confirmed.filter((judgement) => judgement.phase === phase);
          const top = here[0];
          return top === undefined
            ? []
            : [
                `${phase === "cold" ? "the cold phase" : "the measured window"} (${here.length} confirmed by R3; longest open at least ${top.lowerUs / 1000} ms, pid ${top.tx.pid}, vxid ${top.tx.vxid})`,
              ];
        });
        notes.push(`R1 group ${def.id} reproduces in ${where.join(" and in ")}`);
      }
    }
    for (const wait of waits) {
      if (!wait.driven) {
        failures.push(`moved wait ${wait.id} was not driven: ${wait.problems.join("; ")}`);
      } else if (wait.confirmed_long === 0) {
        failures.push(
          `moved wait ${wait.id}: no transaction that waited on the holder was both seen open past 5 s in the samples and confirmed long by R3 (${wait.sampled_over_5s} seen past 5 s, ${wait.r3_confirmed} confirmed by R3)`
        );
      }
    }
  }
  if (expect === "head") {
    // The head keeps every transaction of an R1 group and of a moved wait in the measured window
    // within 5 s, in the samples and in R3's records, with R3's observation of that window
    // complete; each of them is driven there; and a transaction of that window whose sightings
    // disagree, or a row there that names none, is evidence that cannot be judged on any path. A
    // census path's long transaction fails nothing, and the cold phase's long transactions are
    // the cold inventory's.
    const targetLines: string[] = [];
    const evidenceLines: string[] = [];
    for (const judgement of [...long, ...indeterminate]) {
      if (judgement.phase !== "measured") continue;
      const { tx, verdict, why, lowerUs, upperUs } = judgement;
      const name = `a ${pathID(judgement.path)} transaction (pid ${tx.pid}, vxid ${tx.vxid}, first seen ${isoOf(tx.firstSeenUs)})`;
      if (tx.gaps > 0) {
        evidenceLines.push(`${name} cannot be judged against 5 s: ${why}`);
      } else if (target(judgement) && verdict === "over 5 s") {
        (ioWaitAlone(judgement) ? ioWaitLines : targetLines).push(
          `${name} was open at least ${lowerUs / 1000} ms${ioWaitAlone(judgement) ? `, waiting on I/O at each of its ${judgement.activity.rows} samples` : ""}`
        );
      } else if (target(judgement)) {
        targetLines.push(
          `${name} cannot be judged against 5 s: ${why}; open at least ${lowerUs / 1000} ms, at most ${upperUs === null ? "unknown" : `${upperUs / 1000} ms`}`
        );
      }
    }
    listFailures(targetLines, "transactions of an R1 group or a moved wait past 5 s or not judged");
    listFailures(evidenceLines, "transactions whose sightings disagree");
    listFailures(
      suspects.filter((row) => row.atUs >= measuredStart).map(
        (row) =>
          `pid ${row.pid} reported at ${isoOf(row.atUs)} a transaction ${
            row.vxid === ""
              ? `open since ${isoOf(row.xactStartUs ?? row.atUs)} with no vxid`
              : `with vxid ${row.vxid} and no backend_start`
          }, which no sighting bounds`
      ),
      "rows that name no transaction"
    );
    failures.push(...r3Problems);
    const r3TargetLines: string[] = [];
    for (const [key, confirmed] of r3.byKey) {
      const judgement = judgedByKey.get(key);
      if (judgement !== undefined && target(judgement) && judgement.phase === "measured") {
        (ioWaitAlone(judgement) ? ioWaitLines : r3TargetLines).push(
          `R3 confirmed a ${pathID(judgement.path)} transaction long: ${confirmed.Tx}, ${confirmed.AgeMs} ms`
        );
      }
    }
    for (const confirmed of r3Unmatched) {
      r3TargetLines.push(
        `R3 confirmed ${confirmed.Tx} long (${confirmed.AgeMs} ms), a transaction no sample saw, so its path cannot be told apart from the R1 groups and the moved waits`
      );
    }
    listFailures(r3TargetLines, "long transactions R3 confirmed");
    for (const report of paths) {
      if (report.role === "r1" && !report.phases.measured.driven_by_evidence) {
        failures.push(
          `R1 group ${report.id} shows no evidence that the measured window drove its work: no sampled transaction, no call of its statements and no log line of it there`
        );
      }
    }
    for (const wait of waits) {
      if (!wait.driven) {
        failures.push(`moved wait ${wait.id} was not driven: ${wait.problems.join("; ")}`);
      }
    }
    failures.push(...serverErrorsOf(load));
    // A head run counts beside the base run it is compared with: the same inputs (fixture, cache
    // preparation, phase lengths, rate and concurrency among them), processors, memory and
    // PostgreSQL settings (shared_buffers and track_io_timing among them). Its own window's share
    // of embeddings_cosine's block accesses read from outside the buffer cache is recorded beside
    // the base's, and binds it only where the head warms the cache more than the base, which the
    // same cache preparation rules out for the recipe and which no record here shows of the code.
    if (compared === null) {
      failures.push(
        "no --compared-run: the head's run stands beside no base run, so its fixture, processors, memory, shared_buffers, cache preparation, phase lengths, rate and concurrency are not shown to be the base's"
      );
    } else {
      for (const [name, same] of Object.entries(compared.same)) {
        if (!same) failures.push(`${name} is not the compared base run's (${compared.dir})`);
      }
      if (compared.pressure === null) {
        failures.push(`the compared base run (${compared.dir}) holds no analysis.json with its window's cache pressure`);
      } else {
        // The base the head stands beside must itself be a run under production's cache pressure:
        // its share at the floor or above, and a valid pair of reads for its time per block read.
        const baseShare = member(member(member(compared.pressure, "measured_window"), "read_share"), "read_share");
        if (typeof baseShare !== "number" || !(baseShare >= PRESSURE_READ_SHARE_FLOOR)) {
          failures.push(
            `the compared base run (${compared.dir}) read ${typeof baseShare === "number" ? baseShare.toFixed(3) : "no share"} of ${PRESSURE_INDEX}'s block accesses from outside the buffer cache, not at least ${PRESSURE_READ_SHARE_FLOOR}, so it is no base run under production's cache pressure`
          );
        }
        const basePair = member(member(member(compared.pressure, "time_per_block_read"), "measured_window"), "valid");
        if (basePair !== true) {
          failures.push(
            `the compared base run (${compared.dir}) has no valid pair of reads of the embedding commit, so its time per block read stands beside nothing`
          );
        }
      }
    }
    // A pass counts only on storage as slow per block read as production's or slower.
    if (productionPair === null) {
      failures.push(
        "no --production-io: the window's time per block read stands beside no production pair, so the run is not shown to be on storage no faster than production's"
      );
    } else if (!productionPair.valid) {
      failures.push(`production's two reads are no valid pair: ${productionPair.problems.join("; ")}`);
    } else if (storage === "faster" && failures.length === 0 && ioWaitLines.length === 0) {
      failures.push(
        `the drive's storage is faster per block read than production's (${driveMs} ms against ${productionMs} ms), so its pass does not count: run it again on storage no faster than production's`
      );
    }
  }

  // The I/O-wait lines decide the verdict only where nothing else fails: then the run is neither
  // a pass nor a failure until it runs again on storage no slower than production's.
  const rerun = ioWaitLines.length > 0 && failures.length === 0;
  if (ioWaitLines.length > 0) {
    const into = rerun ? failures : notes;
    into.push(
      `on storage slower per block read than production's (${driveMs} ms against ${productionMs} ms), the long transactions of an R1 group or a moved wait below waited on I/O at every sample, and count only after a run on storage no slower than production's`,
      ...ioWaitLines.slice(0, FAILURE_LINES)
    );
    if (ioWaitLines.length > FAILURE_LINES) into.push(`and ${ioWaitLines.length - FAILURE_LINES} more of them`);
  }
  const protectedPathVerdict =
    expect === "none"
      ? "recorded"
      : rerun
        ? "rerun on storage no slower than production's"
        : failures.length === 0
          ? "pass"
          : "fail";
  // Go regressions supplement these waits' real-process drives, never replace them. A clean
  // result for the driven paths is not a complete run while any moved wait remains undriven.
  const missingDrives = run.inputs.lock_waits.not_driven;
  const verdict =
    protectedPathVerdict === "pass" && missingDrives.length > 0
      ? "incomplete: undriven moved waits"
      : protectedPathVerdict;
  const withPath = (judgement: Judged) => ({
    path: pathID(judgement.path),
    role: PATHS[judgement.path]?.role ?? "census",
    ...describe(judgement),
  });
  const analysis = {
    run: dir,
    expect,
    server_commit: run.server_commit,
    // What a compared run must share with this one, beside inputs.json's bytes (--match-run):
    // inputs_sha256 is the sha256 of those inputs' canonical form.
    comparison: {
      server_commit: run.server_commit,
      server_binary_sha256: run.server_binary_sha256 ?? null,
      recipe_commit: run.recipe_commit ?? null,
      fixture: run.fixture ?? null,
      fixture_fingerprint: run.inputs.fixture_fingerprint,
      inputs_sha256: sha256(canonical(run.inputs)),
    },
    inputs: run.inputs,
    historical_fixes: Object.fromEntries(historicalFixes),
    verdict,
    protected_path_verdict: protectedPathVerdict,
    failures,
    notes,
    samples: coverage,
    resources,
    phases: {
      cold: {
        from: isoOf(windowStart),
        load_start: coldLoadStart === undefined ? null : isoOf(coldLoadStart),
        load_end: run.cold_load_end_us === undefined ? null : isoOf(run.cold_load_end_us),
        length_s: run.inputs.cold_s,
        load: coldLoad?.kinds ?? null,
        server_errors: coldServerErrors,
        definition: coldDefinition,
      },
      measured: {
        load_start: isoOf(measuredStart),
        load_end: isoOf(run.load_end_us),
        length_s: run.inputs.duration_s,
        lock_waits_start:
          run.lock_waits_start_us === undefined ? null : isoOf(run.lock_waits_start_us),
        lock_waits_end: run.lock_waits_end_us === undefined ? null : isoOf(run.lock_waits_end_us),
        to: isoOf(windowEnd),
      },
    },
    transactions: {
      included: included.length,
      excluded,
      over_5s: long.length,
      indeterminate: indeterminate.length,
      measured_over_5s: long.filter((judgement) => judgement.phase === "measured").length,
      measured_indeterminate: indeterminate.filter((judgement) => judgement.phase === "measured")
        .length,
      target_over_5s: long.filter(target).length,
      target_indeterminate: indeterminate.filter(target).length,
      census_over_5s: long.filter((judgement) => !target(judgement)).length,
      census_unresolved: indeterminate.filter((judgement) => !target(judgement)).length,
      cold_inventory: coldInventory.length,
      rows_naming_none: unidentifiedCounted.length,
      rows_naming_none_unsettled: suspects.length,
    },
    long_transactions: long.map(withPath),
    indeterminate_transactions: indeterminate.map(withPath),
    rows_naming_none_unsettled: suspects.map((row) => ({
      pid: row.pid,
      at: isoOf(row.atUs),
      phase: row.atUs >= measuredStart ? "measured" : "cold",
      vxid: row.vxid === "" ? null : row.vxid,
      reported_xact_start: row.xactStartUs === null ? null : isoOf(row.xactStartUs),
    })),
    paths,
    lock_waits: waits,
    lock_waits_not_driven: run.inputs.lock_waits.not_driven,
    census: { paths: censusPaths, transactions: census },
    cold_phase: {
      paths: coldPaths,
      transactions: coldInventory,
      r3_unmatched: coldUnmatched,
      unknown: coldUnknown,
    },
    pressure,
    io_wait_alone_on_slower_storage: ioWaitLines,
    r3: {
      reader_status: r3.status === "" ? null : Number(r3.status),
      span: r3.verdict === null ? null : { from: r3.verdict.From, to: r3.verdict.To },
      pass: r3.verdict?.Pass ?? null,
      problems: r3.problems,
      long_transactions: r3.verdict?.Transactions?.length ?? null,
      coverage_records: r3.verdict?.Coverage?.length ?? null,
      gaps: r3.verdict?.Gaps?.length ?? null,
      acknowledgements: r3.verdict?.Acknowledgements ?? null,
      unmatched_transactions: r3Unmatched,
      log_lines: r3.lines,
    },
    r3_cold: {
      reader_status: r3Cold.status === "" ? null : Number(r3Cold.status),
      span: r3Cold.verdict === null ? null : { from: r3Cold.verdict.From, to: r3Cold.verdict.To },
      pass: r3Cold.verdict?.Pass ?? null,
      problems: r3Cold.problems,
      long_transactions: r3Cold.verdict?.Transactions?.length ?? null,
      coverage_records: r3Cold.verdict?.Coverage?.length ?? null,
      gaps: r3Cold.verdict?.Gaps?.length ?? null,
      log_lines: r3Cold.lines,
    },
    stub: { batches: stubBatches, query_vector_answers: queryVectorAnswers },
    load: load.kinds,
  };
  writeFileSync(`${dir}/analysis.json`, canonical(analysis));
  const fraction = (value: number | null) => (value === null ? "unknown" : value.toFixed(3));
  const storageText = {
    unknown: "not compared with production's",
    slower: "slower per block read than production's",
    same: "as fast per block read as production's",
    faster: "faster per block read than production's",
  }[storage];
  const pressureLines = [
    `- cache pressure: ${PRESSURE_INDEX} ${pressureBytes ?? "unknown"} bytes, ${fraction(pressure.index_to_shared_buffers)} times shared_buffers (${buffersBytes ?? "unknown"} bytes; at least ${PRESSURE_INDEX_RATIO} required); track_io_timing ${String(settings?.track_io_timing ?? "unknown")}; cache preparation ${JSON.stringify(run.inputs.cache_preparation ?? null)}`,
    `- the measured window's share of ${PRESSURE_INDEX}'s block accesses read from outside the buffer cache: ${
      share.valid ? `${fraction(share.read_share)} of ${share.accesses}` : `none (${share.problems.join("; ")})`
    } (the base's floor ${PRESSURE_READ_SHARE_FLOOR})${
      compared === null ? "" : `; the compared base run's pressure: ${JSON.stringify(compared.pressure)}`
    }`,
    `- the embedding commit's time per block read: this window ${
      windowPair.valid ? `${windowPair.ms_per_block_read} ms` : `none (${windowPair.problems.join("; ")})`
    }, production ${
      productionPair === null
        ? "not given (--production-io)"
        : productionPair.valid
          ? `${productionPair.ms_per_block_read} ms (reads at ${production?.at.join(" and ")})`
          : `none (${productionPair.problems.join("; ")})`
    }; this storage is ${storageText}`,
    `- the embedding commit's HNSW insert cost (elapsed time, I/O time and blocks per row apart): ${JSON.stringify(pressure.hnsw_insert_cost)}`,
  ];
  const markdown = analysisMarkdown(
    analysis,
    pressureLines,
    paths,
    waits,
    run.inputs.lock_waits.not_driven,
    censusPaths,
    coldInventory
  );
  writeFileSync(`${dir}/analysis.md`, markdown);
  process.stdout.write(markdown);
  if (expect === "none") return evidenceFailures.length === 0 ? 0 : 1;
  return verdict === "pass" ? 0 : 1;
}

function analysisMarkdown(
  analysis: {
    expect: string;
    server_commit: string;
    comparison: Record<string, unknown>;
    verdict: string;
    protected_path_verdict: string;
    failures: string[];
    notes: string[];
    samples: Record<string, unknown>;
    phases: Record<string, unknown>;
    resources: Record<string, unknown>;
    transactions: Record<string, unknown>;
  },
  pressureLines: string[],
  paths: PathReport[],
  waits: WaitReport[],
  notDriven: LockPlan["not_driven"],
  censusPaths: CensusPath[],
  coldInventory: ColdEntry[]
): string {
  const roles: Record<Role, string> = { r1: "R1", "moved-wait": "moved wait", census: "census" };
  const lines = [
    `# Transaction recipe analysis: ${analysis.verdict}`,
    "",
    `- expectation: ${analysis.expect}; server commit: ${analysis.server_commit}`,
    `- driven-path verdict: ${analysis.protected_path_verdict}; undriven moved waits: ${notDriven.length} (a nonempty list prevents a complete pass)`,
    `- comparison: ${JSON.stringify(analysis.comparison)}`,
    `- samples: ${JSON.stringify(analysis.samples)}`,
    `- resources (the processors this machine reports, its cgroup's limits, the Job's Downward API limits, GOMAXPROCS, shared_buffers; null where unknown): ${JSON.stringify(analysis.resources)}`,
    `- phases: ${JSON.stringify(analysis.phases)}`,
    `- transactions: ${JSON.stringify(analysis.transactions)}`,
    ...pressureLines,
    "",
    "| path | role | transactions | over 5 s | indeterminate | confirmed by R3 | over 5 s, cold / measured | longest open, at least (ms) | longest statement, at least (ms) | driven by |",
    "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |",
  ];
  for (const path of paths) {
    const evidence = [
      path.driven.sampled_transactions > 0 ? `${path.driven.sampled_transactions} sampled` : "",
      path.driven.statement_calls > 0
        ? `${path.driven.statement_calls} statement calls (max ${path.driven.statement_max_ms} ms)`
        : "",
      path.driven.log_lines > 0 ? `${path.driven.log_lines} log lines` : "",
      ...Object.entries(path.driven.http_ok).map(([kind, count]) => `${count} ${kind} 2xx`),
    ].filter((item) => item !== "");
    const statement = member(path.statements, "longest");
    lines.push(
      `| ${path.id} | ${roles[path.role]} | ${path.transactions} | ${path.over_5s} | ${path.indeterminate} | ${path.r3_confirmed} | ${path.phases.cold.over_5s} / ${path.phases.measured.over_5s} | ${
        path.longest === null ? "not seen" : path.longest.open_at_least_ms
      } | ${statement === null || statement === undefined ? "not seen" : member(statement, "at_least_ms")} | ${
        path.driven_by_evidence ? evidence.join("; ") : "no evidence"
      } |`
    );
  }
  lines.push(
    "",
    "| moved wait | lock | driven | reached | held (ms) | answered | completed | waiting transactions | seen past 5 s | confirmed by R3 | longest waiting, at least (ms) |",
    "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |"
  );
  for (const wait of waits) {
    const held = wait.phase?.held_ms;
    lines.push(
      `| ${wait.id} | ${wait.lock ?? "-"} | ${wait.driven ? "yes" : "no"} | ${wait.phase?.reached?.how ?? "never"} | ${
        held === null || held === undefined ? "-" : Math.round(held)
      } | ${wait.phase?.answer?.status ?? "-"} | ${wait.phase?.completion?.ok ? "yes" : "no"} | ${
        wait.waiting_transactions.length
      } | ${wait.sampled_over_5s} | ${wait.r3_confirmed} | ${
        wait.longest === null ? "not seen" : wait.longest.open_at_least_ms
      } |`
    );
  }
  if (notDriven.length > 0) {
    lines.push("", "Moved waits not driven (prevent a complete passing run):", "");
    for (const { id, reason } of notDriven) lines.push(`- ${id}: ${reason}`);
  }
  lines.push(
    "",
    "Census of the measured window (fails nothing):",
    "",
    "| path | seen past 5 s | unresolved | confirmed by R3 | longest, at least (ms) | longest R3 age (ms) |",
    "| --- | --- | --- | --- | --- | --- |"
  );
  for (const entry of censusPaths) {
    lines.push(
      `| ${entry.path} | ${entry.sampled_over_5s} | ${entry.unresolved} | ${entry.r3_confirmed} | ${
        entry.longest_open_at_least_ms ?? "-"
      } | ${entry.longest_r3_age_ms ?? "-"} |`
    );
  }
  // The cold inventory, whole in analysis.json (cold_phase); this table shows its first
  // FAILURE_LINES and counts the rest.
  lines.push(
    "",
    "Cold phase (fails nothing here; each is a cold case of its own):",
    "",
    "| path | pid | vxid | verdict | open, at least (ms) | code path | wait events | pages read by its statements past 5 s |",
    "| --- | --- | --- | --- | --- | --- | --- | --- |"
  );
  for (const entry of coldInventory.slice(0, FAILURE_LINES)) {
    const read = entry.pages_read.plans.reduce((sum, plan) => sum + (plan.shared_read ?? 0), 0);
    lines.push(
      `| ${entry.path ?? `left out: ${entry.excluded_as}`} | ${entry.pid} | ${entry.vxid} | ${entry.sampled ?? "-"} | ${
        entry.open_at_least_ms ?? "-"
      } | ${entry.code_path ?? "-"} | ${entry.wait_events.join(", ") || "-"} | ${
        entry.pages_read.plans.length === 0 ? "-" : `${read} in ${entry.pages_read.plans.length} plans`
      } |`
    );
  }
  if (coldInventory.length > FAILURE_LINES) {
    lines.push("", `and ${coldInventory.length - FAILURE_LINES} more (analysis.json cold_phase)`);
  }
  lines.push("");
  if (analysis.failures.length > 0) {
    lines.push("Failures:", "", ...analysis.failures.map((failure) => `- ${failure}`), "");
  }
  if (analysis.notes.length > 0) {
    lines.push("Notes:", "", ...analysis.notes.map((note) => `- ${note}`), "");
  }
  return `${lines.join("\n")}\n`;
}

// --- manifest, get --------------------------------------------------------------------------------

/**
 * runManifest writes one JSON record from KEY:TYPE=VALUE items, so the shell half builds no JSON by
 * hand. With --fingerprint yes it adds `fingerprint`, the sha256 of the record's canonical form
 * without it: the identity of a fixture, which its database's comment repeats.
 */
async function runManifest(flags: Flags, items: string[]): Promise<number> {
  refuseUnknown(flags, ["--out", "--fingerprint"]);
  const out = required(flags, "--out");
  const fingerprint = optional(flags, "--fingerprint");
  if (fingerprint !== undefined && fingerprint !== "yes") {
    throw new InputError("--fingerprint takes yes");
  }
  const record: Record<string, unknown> = {};
  for (const item of items) {
    const match = /^([a-z0-9_.]+):(s|n|lines|json|json-member)=(.*)$/.exec(item);
    if (match === null) {
      throw new InputError(`an item is KEY:TYPE=VALUE, not ${JSON.stringify(item.slice(0, 80))}`);
    }
    const [, key = "", type, value = ""] = match;
    let parsed: unknown;
    if (type === "s") {
      parsed = value;
    } else if (type === "n") {
      parsed = Number(value);
      if (value === "" || !Number.isFinite(parsed)) throw new InputError(`${key} is no number`);
    } else if (type === "lines") {
      parsed = readFileSync(value, "utf8")
        .split("\n")
        .filter((line) => line !== "");
    } else if (type === "json") {
      parsed = JSON.parse(readFileSync(value, "utf8"));
    } else {
      const at = value.lastIndexOf(":");
      parsed = member(JSON.parse(readFileSync(value.slice(0, at), "utf8")), value.slice(at + 1));
      if (parsed === undefined) throw new InputError(`${value} names no member of its file`);
    }
    const path = key.split(".");
    let target = record;
    for (const part of path.slice(0, -1)) {
      const next = target[part] ?? {};
      if (next === null || typeof next !== "object" || Array.isArray(next)) {
        throw new InputError(`${key} nests under a value that is no object`);
      }
      target[part] = next;
      // Every object of the record is one this loop made, so it is a record of members.
      target = next as Record<string, unknown>;
    }
    const last = path[path.length - 1] ?? "";
    if (last in target) throw new InputError(`${key} is given twice`);
    target[last] = parsed;
  }
  if (fingerprint === "yes") record.fingerprint = sha256(canonical(record));
  writeFileSync(out, canonical(record));
  return 0;
}

/** runGet prints one top-level member of a JSON file: a value as it is, a list a line an item, or
 *  with --join FIELD that field of every item of a list, joined by commas. With --keys K1,K2,...
 *  it prints each of those members, each a string or a number, on a line of its own in that order,
 *  so a caller reads several from one start of Bun. */
async function runGet(flags: Flags): Promise<number> {
  refuseUnknown(flags, ["--file", "--key", "--keys", "--join"]);
  const file = readJSON<unknown>(required(flags, "--file"));
  const keys = optional(flags, "--keys");
  if (keys !== undefined) {
    if (flags.has("--key") || flags.has("--join")) {
      throw new InputError("--keys takes neither --key nor --join");
    }
    const lines: string[] = [];
    for (const key of keys.split(",")) {
      const value = member(file, key);
      if (typeof value !== "string" && typeof value !== "number") {
        console.error(`short-transactions get: the file holds no string or number ${key}`);
        return 1;
      }
      lines.push(String(value));
    }
    console.log(lines.join("\n"));
    return 0;
  }
  const key = required(flags, "--key");
  const value = member(file, key);
  const join = optional(flags, "--join");
  if (value === undefined || value === null) {
    console.error(`short-transactions get: the file holds no ${key}`);
    return 1;
  }
  if (join !== undefined) {
    if (!Array.isArray(value)) throw new InputError(`${key} is no list`);
    const fields = value.map((item) => member(item, join));
    if (fields.some((field) => typeof field !== "string" && typeof field !== "number")) {
      throw new InputError(`an item of ${key} has no ${join}`);
    }
    console.log(fields.join(","));
  } else if (Array.isArray(value)) {
    console.log(value.map(String).join("\n"));
  } else if (typeof value === "object") {
    console.log(JSON.stringify(value));
  } else {
    console.log(String(value));
  }
  return 0;
}

if (!isMainThread && member(workerData, "mode") === "sample-output") {
  await runSampleOutputWorker(String(member(workerData, "path")));
} else if (import.meta.main) {
  process.exit(await main(process.argv.slice(2)));
}
