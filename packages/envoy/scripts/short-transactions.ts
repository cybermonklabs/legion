#!/usr/bin/env bun

// The Bun half of scripts/short-transactions.sh, the recipe that reproduces the long database
// transactions of Dispatch's server on a production-sized local fixture and measures every
// transaction the server holds open. The shell half makes the fixture database, starts each server
// through packages/dispatch/e2e/acceptance/lib-baseline.sh and runs the subcommands below; the
// recipe's section of packages/envoy/loadtest/README.md, "The transaction recipe", is its manual.
//
//   inputs     writes the canonical load inputs (rates, concurrency, length, sampling, the lock-wait
//              plan and whether the run drives it) that a baseline run and a head run must share
//   match-inputs  names each input two runs' inputs.json files hold apart, leaving out the
//              lock-wait phase's own (--match-run)
//   match-resources  names each field two runs' resources.json files hold apart that makes them
//              runs on different machines (--match-run)
//   query-vectors  writes the stub embedder's -query-vectors file: each search query of the
//              fixture answered with one vector the seed wrote
//   docs       creates the fixture's editable documents through Dispatch's API
//   preflight  reads the server's /healthz commit and asks each driven route once, writing nothing
//   sample     samples pg_stat_activity of one database at a fixed interval into gzipped NDJSON
//   load       drives the HTTP load the inputs name at its fixed rates and concurrency
//   lock-waits holds, from a session of the recipe's own, each lock the head moves out of its
//              transaction that the recipe reaches (SITES) while the real request, the pass it
//              arms or a second boot of the server waits
//   analyze    reads one run directory and judges it against the baseline or the head expectation,
//              or a cold case's against the head or the control expectation
//   page-cache writes back and asks the kernel to drop every file of a stopped cluster from the
//              page cache, and reads each file's residency before and after (a cold case's stop)
//   postgres-record  reads the memory and CPU of the container it runs in, whether the
//              postmaster runs there and, once, the block device under the data directory
//   prime      runs the embedding commit's statement once with no rows, in the form whose queryid
//              is its pg_stat_statements entry's, before a cold case's baseline read
//
// No subcommand reads a credential from its command line: a database connection string and the
// agent bearer each come from an environment variable that the caller names.
//
// R1, R2 and R3 here are the requirements of dispatch://LINUX-2878/spec, and c-cause-named and
// c-short-transactions its checks: R1's groups are the long transactions the baseline reproduces,
// R2 bounds a transaction at 5 s, and R3 is the server's own log of its long transactions, which
// `envoy-dispatch long-transactions` reads.

import { dlopen, FFIType, ptr } from "bun:ffi";
import { createHash, createHmac, generateKeyPairSync, pbkdf2Sync, randomBytes } from "node:crypto";
import {
  accessSync,
  appendFileSync,
  closeSync,
  createReadStream,
  createWriteStream,
  existsSync,
  fdatasyncSync,
  constants as fsConstants,
  fstatSync,
  openSync,
  readdirSync,
  readFileSync,
  readSync,
  realpathSync,
  renameSync,
  unlinkSync,
  writeFileSync,
} from "node:fs";
import { createInterface } from "node:readline";
import { isMainThread, parentPort, Worker, workerData } from "node:worker_threads";
import { createGunzip, createGzip, type Gzip } from "node:zlib";
import { SQL } from "bun";
import productionPathTable from "../internal/dispatch/causepaths/paths.json";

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
            [--sample-interval-ms N] [--lock-waits drives|none] [--case restart|failover]
            --fixture-fingerprint SHA256 --loadgen-sha256 SHA256 --stub-port N
            --query-vectors-sha256 SHA256 --recipe-sha256 SHA256 [--r3-reader-sha256 SHA256]
            [--natsd-sha256 SHA256] [--listener-sha256 SHA256] [--oidc-issuer-sha256 SHA256]
  match-inputs --inputs FILE --compared FILE
  match-resources --resources FILE --compared FILE
  query-vectors --queries FILE --vector FILE --out FILE
  docs      --url URL --token-env NAME --project KEY --count N --large-every N --out FILE
  preflight --url URL --token-env NAME --fixture FILE --commit SHA --out FILE [--server-log FILE]
  fills     --log FILE --pid N --limit-s N --out FILE
  sample    --database-env NAME --interval-ms N --out FILE --ready FILE
  clock-sample --database-env NAME --interval-ms N --out FILE --ready FILE
  lock-sample --database-env NAME --interval-ms N --out FILE --ready FILE
  load      --url URL --token-env NAME --inputs FILE --fixture FILE --phase cold|measured
            --out DIR [--revisions FILE] [--until FILE] [--ready FILE] [--setup-stop FILE]
  capture   install|remove --database-env NAME --record FILE
  lock-waits --url URL --token-env NAME --database-env NAME --stats-env NAME --inputs FILE
            --fixture FILE --capture FILE --out FILE [--boot-script FILE] [--listener-url URL]
            [--nats-url URL] [--listener-token-file FILE] [--phase-limit-s N]
  analyze   --run DIR [--expect baseline|head|reverted|control|none]
            [--historical-fixes GROUP=COMMIT,...]
            [--production-io FILE] [--compared-run DIR]
  page-cache --data DIR --database-oid OID --relations FILE --out FILE
  postgres-record --label LABEL --data DIR --out FILE [--cgroup DIR] [--device yes]
  window-summary --run DIR --out FILE [--after tail]
  prime     --database-env NAME --statements FILE --out FILE
  recovery-barrier [--kind failover|restart] --action prepare|snapshot|release|admit|restore
                   --state FILE --out FILE [--database-env NAME --app-database-env NAME --data DIR]
            failover (the default) takes snapshot and release; restart takes admit
  manifest  --out FILE [--fingerprint yes] -- KEY:TYPE=VALUE...
            TYPE is s (string), n (number), b (true or false), lines (a file's lines), json (a
            file's JSON) or json-member (FILE:MEMBER, one member of a file's JSON object); a
            dotted KEY nests
  get       --file FILE (--key KEY [--join FIELD] | --keys KEY,...)

Kinds of load: ${KINDS.join(", ")}.
Exit status: 0 done (analyze: the expectation holds; lock-waits: every wait was reached and
completed; fills: every fill pass ran, and a background search index build the boot started
ended), 1 failed (analyze: it does not, the evidence cannot judge it, or its only long
transactions waited on I/O on storage slower than production's; fills: a pass was cut short, the
server exited or the bound passed), 2 a bad or missing input.`;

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
    "match-inputs": runMatchInputs,
    "match-resources": runMatchResources,
    "query-vectors": runQueryVectors,
    docs: runDocs,
    preflight: runPreflight,
    fills: runFills,
    sample: runSample,
    "clock-sample": runClockSample,
    "lock-sample": runLockSample,
    load: runLoad,
    prime: runPrime,
    "lock-waits": runLockWaits,
    capture: runCapture,
    analyze: runAnalyze,
    "window-summary": runWindowSummary,
    "page-cache": runPageCache,
    "postgres-record": runPostgresRecord,
    "recovery-barrier": runRecoveryBarrier,
    manifest: runManifest,
    get: runGet,
  };
  const handler = handlers[command];
  if (handler === undefined) {
    console.error(`short-transactions: unknown subcommand ${JSON.stringify(command)}`);
    console.error(USAGE);
    return Promise.resolve(2);
  }
  // manifest takes items after a `--`, and capture takes its action first; every other argument
  // is a --flag and its value.
  const action =
    command === "capture" && rest[0] !== undefined && !rest[0].startsWith("--")
      ? rest[0]
      : undefined;
  const args = action === undefined ? rest : rest.slice(1);
  const split = args.indexOf("--");
  const items = action !== undefined ? [action] : split < 0 ? [] : args.slice(split + 1);
  let flags: Flags;
  try {
    flags = parseFlags(split < 0 ? args : args.slice(0, split));
    if (items.length > 0 && command !== "manifest" && command !== "capture")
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

/** varUint is n as lib0 writes a variable-length unsigned integer: 7 bits a byte, low first. */
function varUint(n: bigint): number[] {
  const bytes: number[] = [];
  let rest = n;
  while (rest >= 0x80n) {
    bytes.push(Number(rest & 0x7fn) | 0x80);
    rest >>= 7n;
  }
  bytes.push(Number(rest));
  return bytes;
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

/** Encode the run's generated ASCII password without putting its plaintext in credential DDL. */
export function postgresScramVerifier(password: string, salt = randomBytes(16)): string {
  const salted = pbkdf2Sync(password, salt, 4096, 32, "sha256");
  const client = createHmac("sha256", salted).update("Client Key").digest();
  const stored = createHash("sha256").update(client).digest("base64");
  const server = createHmac("sha256", salted).update("Server Key").digest("base64");
  return `SCRAM-SHA-256$4096:${salt.toString("base64")}$${stored}:${server}`;
}

// --- inputs ---------------------------------------------------------------------------------------

/**
 * Inputs are what a baseline run and a head run must share: every one but the lock-wait phase's
 * own (LOCK_WAIT_INPUTS), which inputsDiffer leaves out.
 */
interface Inputs {
  rates: Record<Kind, number>;
  concurrency: number;
  /**
   * The cold phase's length: the load that runs from the measured boot, on the cache the copy and
   * the first boot left.
   */
  cold_s: number;
  /**
   * The load span's length: the measured window's load, after the cold phase, at these rates and
   * this concurrency. The arms compare their cache pressure and time per block read over it.
   */
  duration_s: number;
  /**
   * The cache state the window starts from and every step that warms it (CACHE_PREPARATION), and
   * for a cold-case restart its admission session (RESTART_ADMISSION_STEP).
   */
  cache_preparation: typeof CACHE_PREPARATION & { restart_admission?: string };
  sample_interval_ms: number;
  /** The lock-wait phase a drive runs inside the measured load, after the load span (LockPlan). */
  lock_waits: LockPlan;
  /**
   * Whether the drive runs that phase: "drives", where the load goes on past the load span until
   * the last drive has ended, or "none", where the measured window ends with the load span, as a
   * base's may, its moved waits' controls driven apart. A head runs "drives". Inputs that name
   * neither are a run that drove the phase.
   */
  lock_wait_phase: LockWaitPhase;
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

/** The load span's length when the caller names none. */
const DEFAULT_DURATION_S = 720;

/** The shortest load span the recipe runs: the verification asks for at least 10 minutes. */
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
 * The one step that may still read the run's database before the window is a caller's meaning
 * catalog generator, which each run records whether it ran (Run.meaning_catalog_generation). A
 * cold-case restart adds one inside its window, its admission session (RESTART_ADMISSION_STEP).
 */
const CACHE_PREPARATION = {
  cold_state:
    "PostgreSQL as the restore and postgres-start left it, never restarted after; the run's copy made from the fixture by create database with strategy file_copy; then the first boot's migrations, fills and preflight, any --meaning-catalog-command, and the measured boot",
  page_cache: "not controlled: neither read nor dropped",
  prewarms: [] as { relation: string; mode: string; blocks: string }[],
  meaning_catalog_generator:
    "a --meaning-catalog-command, where the caller gives one, reads the run's database after the first boot's stop and before the measured boot, so it can warm shared_buffers and the page cache; run.json's meaning_catalog_generation records whether it ran, its command and sha256, the catalog's sha256 and the database's block hits and reads around it, and a head that ran one the compared base did not run is held to the base's 0.521 read-share floor",
} as const;

/**
 * RESTART_ADMISSION_STEP is the step a cold-case restart adds to its cache preparation, and only
 * it, so its control and its head record the same step while a drive's inputs stay as they were:
 * the restart's admission session (recovery-barrier --kind restart --action admit), which reads
 * catalogs and statistics views and no relation of Dispatch's.
 */
const RESTART_ADMISSION_STEP =
  "a cold-case restart's admission: after PostgreSQL's new start and before any client is let in, one session of a private role connects to the run's database, and that connection and the system catalogs and views it reads (pg_stat_activity, pg_hba_file_rules, and pg_statio_user_tables and pg_statio_user_indexes for embeddings, first and last) can bring catalog blocks into shared_buffers and the page cache; it reads no relation of Dispatch's schema (restart-admission.json)";

/** The widest sampling interval: twice it stays within the 100 ms gap the analysis allows. */
const MAX_SAMPLE_INTERVAL_MS = 50;

/** The sampling interval when the caller names none: the widest. */
const DEFAULT_SAMPLE_INTERVAL_MS = MAX_SAMPLE_INTERVAL_MS;

/** The widest gap between two samples the analysis accepts, in microseconds. */
const MAX_GAP_US = 100_000;

/**
 * Verification v18's bound on the excluded search's meaning statement: it runs under a statement
 * bound of at most 15 s. The bound itself comes from the catalog (meaning_statement_bound_ms, which
 * its generator reads from api's searchBounds at the tested commit); a catalog whose bound is
 * missing or above this one excludes nothing.
 */
const MEANING_STATEMENT_BOUND_LIMIT_MS = 15_000;

/**
 * The slack over the catalog's statement bound a statement run's least duration may show, beside
 * the accepted node-pause time inside that run's span: one widest accepted sampling gap
 * (MAX_GAP_US), for the sampler's time beside the server's query_start and for the statement
 * timeout's cancel reaching the statement.
 */
const MEANING_STATEMENT_SLACK_US = MAX_GAP_US;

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

/** LockWaitPhase is whether a drive runs its lock-wait phase after the load span (Inputs). */
type LockWaitPhase = "drives" | "none";

/**
 * The inputs only a drive's lock-wait phase reads: whether it runs, its plan and the binaries it
 * starts. A base's measured window may end with the load span, its moved waits' controls each
 * driven apart, while the head's goes on through the drives, so the two arms' inputs may differ
 * in these alone (inputsDiffer).
 */
const LOCK_WAIT_INPUTS: Record<string, true> = {
  lock_wait_phase: true,
  lock_waits: true,
  natsd_sha256: true,
  listener_sha256: true,
  oidc_issuer_sha256: true,
};

/**
 * inputsDiffer names, in order, each input two runs' inputs hold apart, LOCK_WAIT_INPUTS left out:
 * the fixture, the cache preparation, the cold phase's and the load span's lengths, the rates, the
 * concurrency, the sampling interval and every digest but the lock-wait phase's must be the same.
 * The whole window's length is no input: the head's goes on through its drives.
 */
function inputsDiffer(ours: unknown, theirs: unknown): string[] {
  const record = (value: unknown): Record<string, unknown> =>
    value !== null && typeof value === "object" && !Array.isArray(value)
      ? (value as Record<string, unknown>)
      : {};
  const mine = record(ours);
  const other = record(theirs);
  return [...new Set([...Object.keys(mine), ...Object.keys(other)])]
    .filter((key) => LOCK_WAIT_INPUTS[key] !== true)
    .filter((key) => canonical(mine[key] ?? null) !== canonical(other[key] ?? null))
    .sort();
}

/**
 * runMatchInputs is --match-run's comparison of a drive's inputs.json with the compared run's
 * (inputsDiffer): each input they hold apart, a line each with both values, and exit 1 where any
 * is, 0 where none is.
 */
async function runMatchInputs(flags: Flags): Promise<number> {
  refuseUnknown(flags, ["--inputs", "--compared"]);
  const ours = readRecordFlag(flags, "--inputs");
  const theirs = readRecordFlag(flags, "--compared");
  const differ = inputsDiffer(ours, theirs);
  for (const key of differ) {
    console.log(
      `${key}: ${canonical(ours[key] ?? null)} here, ${canonical(theirs[key] ?? null)} in the compared run`
    );
  }
  return differ.length === 0 ? 0 : 1;
}

/** readRecordFlag reads the JSON object in the file a flag names, or refuses the flag. */
function readRecordFlag(flags: Flags, flag: string): Record<string, unknown> {
  const path = required(flags, flag);
  let value: unknown;
  try {
    value = JSON.parse(readFileSync(path, "utf8"));
  } catch (error) {
    throw new InputError(`${flag} ${path} is no JSON file: ${messageOf(error)}`);
  }
  if (value === null || typeof value !== "object" || Array.isArray(value)) {
    throw new InputError(`${flag} ${path} holds no JSON object`);
  }
  return value as Record<string, unknown>;
}

/**
 * resourcesDiffer names each field two runs' resources.json files (st_resources) hold apart that
 * makes them runs on different machines, by its dotted path, with both values, in order. A
 * container's CPU is its quota (cgroup.cpu_max) and GOMAXPROCS; a node's online processors vary
 * with its size within one machine family, and the CPU model fixes the per-core speed. So every
 * field but processors_online and cpu_model must be equal; where both records name a CPU model the
 * two must be equal, and where either names none, as a record of an older recipe does, the online
 * processors must be.
 */
function resourcesDiffer(
  ours: unknown,
  theirs: unknown
): { field: string; ours: unknown; theirs: unknown }[] {
  const fields = (value: unknown, prefix = "", into = new Map<string, unknown>()) => {
    if (value !== null && typeof value === "object" && !Array.isArray(value)) {
      for (const [key, item] of Object.entries(value)) fields(item, `${prefix}${key}.`, into);
    } else if (prefix !== "") {
      into.set(prefix.slice(0, -1), value);
    }
    return into;
  };
  const mine = fields(ours);
  const other = fields(theirs);
  const model = (record: Map<string, unknown>) => {
    const value = record.get("cpu_model");
    return typeof value === "string" && value !== "" ? value : null;
  };
  const compared =
    model(mine) !== null && model(other) !== null ? "cpu_model" : "processors_online";
  return [...new Set([...mine.keys(), ...other.keys()])]
    .filter(
      (field) => field === compared || (field !== "cpu_model" && field !== "processors_online")
    )
    .filter((field) => canonical(mine.get(field) ?? null) !== canonical(other.get(field) ?? null))
    .sort()
    .map((field) => ({ field, ours: mine.get(field) ?? null, theirs: other.get(field) ?? null }));
}

/**
 * runMatchResources is --match-run's comparison of a drive's resources.json with the compared
 * run's (resourcesDiffer): each field they hold apart, a line each with both values, and exit 1
 * where any is, 0 where none is.
 */
async function runMatchResources(flags: Flags): Promise<number> {
  refuseUnknown(flags, ["--resources", "--compared"]);
  const differ = resourcesDiffer(
    readRecordFlag(flags, "--resources"),
    readRecordFlag(flags, "--compared")
  );
  for (const { field, ours, theirs } of differ) {
    console.log(
      `${field}: ${JSON.stringify(ours)} here, ${JSON.stringify(theirs)} in the compared run`
    );
  }
  return differ.length === 0 ? 0 : 1;
}

async function runInputs(flags: Flags): Promise<number> {
  refuseUnknown(flags, [
    "--rate",
    "--concurrency",
    "--cold-s",
    "--duration-s",
    "--sample-interval-ms",
    "--lock-waits",
    "--case",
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
  const lockWaits = optional(flags, "--lock-waits") ?? "drives";
  if (lockWaits !== "drives" && lockWaits !== "none") {
    throw new InputError("--lock-waits must be drives or none");
  }
  const coldCase = optional(flags, "--case");
  if (coldCase !== undefined && coldCase !== "restart" && coldCase !== "failover") {
    throw new InputError("--case must be restart or failover");
  }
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
    cache_preparation:
      coldCase === "restart"
        ? { ...CACHE_PREPARATION, restart_admission: RESTART_ADMISSION_STEP }
        : CACHE_PREPARATION,
    duration_s:
      duration === undefined
        ? DEFAULT_DURATION_S
        : integer(duration, "--duration-s", MIN_DURATION_S, 7200),
    sample_interval_ms:
      interval === undefined
        ? DEFAULT_SAMPLE_INTERVAL_MS
        : integer(interval, "--sample-interval-ms", 10, MAX_SAMPLE_INTERVAL_MS),
    lock_waits: LOCK_PLAN,
    lock_wait_phase: lockWaits,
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
 * The tries the preflight gives each read whose statement a cold cache can run out of its bound. A
 * freshly booted fixture reads its vectors and its items from a cold cache, where the meaning
 * statement can run out its bound (the server's 15 s statement timeout), and the server answers
 * 503 SEARCH_TIMEOUT, and the coverage statement can run out its own
 * (embedqueue.CoverageStatementTimeout, 10 s), answered 503 SEARCH_COVERAGE_TIMEOUT; a try after it
 * reads what that one cached. A smaller shared_buffers, which the drive takes to keep production's
 * out-of-cache share, makes each run longer.
 */
const SLOW_PREFLIGHT_TRIES = 3;

/** PreflightTry is one answer of a preflight read that is tried again: its status, error code and length. */
interface PreflightTry {
  status: number;
  code: string;
  elapsed_ms: number;
}

/** SlowVerdict is what slowPreflightVerdict answers of such a read. */
type SlowVerdict = "ok" | "again" | "slow" | "failed";

/**
 * slowPreflightVerdict judges a preflight read by its tries so far: `ok` once one answered 200;
 * `again` while every try answered 503 with `timeout`, the code of its statement ended by its bound,
 * and tries are left; `slow` once all `limit` tries did, which the preflight records as a note and
 * fails nothing on, since that bound is the route's own and the same for every build, and the load's
 * reads meet it too; `failed` on any other answer, a server that does not serve the read.
 */
function slowPreflightVerdict(tries: PreflightTry[], limit: number, timeout: string): SlowVerdict {
  if (tries.some((tried) => tried.status === 200)) return "ok";
  if (!tries.every((tried) => tried.status === 503 && tried.code === timeout)) {
    return "failed";
  }
  return tries.length < limit ? "again" : "slow";
}

/**
 * SlowRead is a preflight read slowPreflightVerdict judges: its check's name, its path and
 * credential, the code of its statement's timeout, and what of the server's log speaks of it.
 */
interface SlowRead {
  name: string;
  path: string;
  credential: Credential;
  timeout: string;
  logged: (line: string) => boolean;
}

/** SLOW_READ_LOG_LINES is how many of the server's log lines a slow read's note carries per try. */
const SLOW_READ_LOG_LINES = 4;

/**
 * slowRead runs a preflight read, tried again while its statement runs out its bound
 * (slowPreflightVerdict), and answers its check: judged slow, it carries the note the analysis
 * reads and the server's log lines of it.
 */
async function slowRead(
  url: string,
  read: SlowRead,
  serverLog: string | undefined
): Promise<PreflightCheck> {
  const tries: PreflightTry[] = [];
  let answer: Answer;
  let verdict: SlowVerdict;
  do {
    answer = await call(url, "GET", read.path, read.credential);
    tries.push({
      status: answer.status,
      code: stringMember(parseJSON(answer.text), "code") ?? "",
      elapsed_ms: Math.round((answer.endUs - answer.startUs) / 1000),
    });
    verdict = slowPreflightVerdict(tries, SLOW_PREFLIGHT_TRIES, read.timeout);
  } while (verdict === "again");
  const check: PreflightCheck = {
    name: read.name,
    status: answer.status,
    ok: verdict !== "failed",
    detail: JSON.stringify(responseSummary(read.name, answer)),
    tries,
  };
  if (verdict === "slow") {
    check.note = `the preflight's ${read.name} answered 503 ${read.timeout} at each of its ${tries.length} tries (${tries.map((tried) => `${tried.elapsed_ms} ms`).join(", ")}): its statement ran out its bound on this fixture's cache, which the load's reads meet too`;
    const log = serverLog === undefined ? undefined : readIfPresent(serverLog);
    check.log_lines =
      log === undefined
        ? []
        : log
            .split("\n")
            .filter(read.logged)
            .slice(-SLOW_READ_LOG_LINES * tries.length);
  }
  return check;
}

/**
 * PreflightCheck is one check of preflight.json: what it asked, its answer's status, whether it
 * holds, and for a read tried again (slowRead) its tries and, where it was judged slow, the note
 * the analysis carries and the server's log lines of it.
 */
interface PreflightCheck {
  name: string;
  status: number;
  ok: boolean;
  detail: string;
  note?: string;
  tries?: PreflightTry[];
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
  checks.push(
    await slowRead(
      url,
      {
        name: "search",
        path: `/api/v1/search?q=${encodeURIComponent(query)}&limit=20`,
        credential: bearer,
        timeout: "SEARCH_TIMEOUT",
        logged: (line) =>
          line.includes("route=/api/v1/search ") ||
          line.includes('msg="dispatch search: meaning statement ended"') ||
          line.includes('msg="dispatch search: keyword statement ended"'),
      },
      serverLog
    )
  );
  checks.push(
    await slowRead(
      url,
      {
        name: "coverage",
        path: "/api/v1/search/coverage",
        credential: person,
        timeout: "SEARCH_COVERAGE_TIMEOUT",
        logged: (line) => line.includes("route=/api/v1/search/coverage "),
      },
      serverLog
    )
  );
  const inbox = await call(url, "GET", "/api/v1/inbox?assignee=me", person);
  checks.push({
    name: "inbox",
    status: inbox.status,
    ok: inbox.status === 200,
    detail: JSON.stringify(responseSummary("inbox", inbox)),
  });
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
 * SEARCH_INDEX_BUILD is the name fills gives the server's background build of the search indexes
 * on search_items, in its record and its verdicts.
 */
const SEARCH_INDEX_BUILD = "the background search index build";

/**
 * searchIndexBuildState reads a server's log for its background build of the search indexes
 * (cmd/dispatch's buildSearchIndexesAtBoot, api.RunSearchIndexBuild): started is the boot's line
 * that hands the build to the background, a search_items past the boot's limit or a boot whose
 * own read or build failed, each of which says it builds them "in the background"; built is the
 * line that the build ended, by this process or by another. A tree without the build writes
 * neither, and a boot that built them before serving starts none. The measured boot of a drive
 * finds them built and starts none, so a first boot serves until a build it started has ended:
 * otherwise the measured boot would start it again inside the window, eleven CREATE INDEX
 * CONCURRENTLY over the fixture's search_items.
 */
export function searchIndexBuildState(log: string): {
  started: string | null;
  built: string | null;
} {
  let started: string | null = null;
  let built: string | null = null;
  for (const line of log.split("\n")) {
    if (
      started === null &&
      /msg="dispatch: [^"]*building (them|the search indexes) in the background/.test(line)
    ) {
      started = line;
    } else if (
      started !== null &&
      built === null &&
      /msg="dispatch: (built the search indexes in the background|another process built the search indexes)/.test(
        line
      )
    ) {
      built = line;
    }
  }
  return { started, built };
}

/**
 * runFills keeps the drive's first boot serving until every fill lease's pass has run there
 * (fillsSettled), and a background search index build it started has ended (searchIndexBuildState),
 * reading its log each second, for at most --limit-s seconds. It writes what it found and its
 * verdict to --out and exits 0 once every one has, and 1, naming what it still owed, on a pass cut
 * short, on the server's exit (--pid) or at the bound.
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
    const text = readIfPresent(log) ?? "";
    const { settled, cut } = fillsSettled(text);
    const build = searchIndexBuildState(text);
    const owed = FILL_LEASES.filter((lease) => !settled.some((entry) => entry.lease === lease));
    const building = build.started !== null && build.built === null;
    const pending = (passes: string, buildText: string) =>
      [
        owed.length > 0 ? `the pass of ${owed.join(", ")} ${passes}` : null,
        building ? `${SEARCH_INDEX_BUILD} ${buildText}` : null,
      ]
        .filter((part) => part !== null)
        .join(" and ");
    let reason: string | null = null;
    if (cut.length > 0) {
      reason = `the first boot cut short the pass of ${cut.join(", ")}`;
    } else if ((owed.length > 0 || building) && !alive()) {
      reason = `the server exited before ${pending("ran", "ended")}`;
    } else if ((owed.length > 0 || building) && performance.now() >= deadline) {
      reason = `${pending("had not run", "had not ended")} within the ${limitS} s bound`;
    }
    if (reason !== null || (owed.length === 0 && !building)) {
      const endedUs = nowMicros();
      const built = build.built === null ? "" : ` and ${SEARCH_INDEX_BUILD} ended`;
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
          search_index_build: build,
          verdict: reason === null ? `every fill pass ran${built}` : reason,
        })
      );
      const builtAt =
        build.built === null
          ? ""
          : `; ${SEARCH_INDEX_BUILD} ended at ${/^time=(\S+)/.exec(build.built)?.[1] ?? ""}`;
      console.log(
        reason === null
          ? `fills: ${settled.map((entry) => `${entry.lease} ${entry.outcome} at ${entry.at}`).join("; ")}${builtAt}`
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
 * SAMPLE_QUERY reads only pg_stat_activity: open transactions and LISTEN sessions of this
 * database, except itself. No activity read enters PostgreSQL's lock manager.
 * Its parameter keeps Bun's SQL on the prepared-statement path with one generic plan.
 *
 * The independent lock reader supplies identities (placeLockIdentities). A lock read names a
 * transaction only when its entire sent/answered interval lies between the previous activity
 * answer and the next activity send, those consecutive activity samples are at most 100 ms
 * apart, and both rows have the same pid, backend_start and non-null xact_start. Thus the
 * lock snapshot lies between the two activity observations, not merely its delayed answer.
 * An over-100-ms lock query cannot place an id. No placement means unknown, never absent.
 * xact_start can be shared by several transactions of one simple-protocol message: distinct
 * placed ids separate them; without such evidence their combined activity gets one longest
 * lifetime upper bound and supplies no identity comparison.
 */
const SAMPLE_QUERY = `
select (extract(epoch from s.t) * 1000000)::float8 as t_us,
       a.pid, a.backend_type, a.application_name, a.usename, a.client_addr, a.client_port, a.state,
       a.xact_start_us, a.query_start_us, a.state_change_us, a.backend_start_us,
       a.wait_event_type, a.wait_event, a.backend_xid, a.backend_xmin, a.query_id, a.query
from (select clock_timestamp() as t) s
left join lateral (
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
         coalesce(x.wait_event_type, '') as wait_event_type,
         coalesce(x.wait_event, '') as wait_event,
         coalesce(x.backend_xid::text, '') as backend_xid,
         coalesce(x.backend_xmin::text, '') as backend_xmin,
         coalesce(x.query_id::text, '') as query_id,
         coalesce(x.query, '') as query
  from pg_stat_activity x
  where x.datname = current_database() and x.pid <> pg_backend_pid()
    and (x.xact_start is not null or x.query ilike 'listen %')
    and $1::boolean
) a on true`;

/** Activity-only rows; identities come exclusively from the independent lock stream. */
const SAMPLE_VERSION = 4;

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
  "wait_event_type",
  "wait_event",
  "backend_xid",
  "backend_xmin",
  "query_id",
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
  wait_event_type: string;
  wait_event: string;
  backend_xid: string;
  backend_xmin: string;
  query_id: string;
  query: string;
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

/**
 * throttledUs is the microseconds the kernel has held this cgroup's processes off the CPU for its
 * CPU quota (cgroup v2 cpu.stat throttled_usec, or v1 cpu.stat throttled_time in nanoseconds), or
 * null where neither file says.
 */
function throttledUs(): number | null {
  for (const [path, field, scale] of [
    ["/sys/fs/cgroup/cpu.stat", "throttled_usec", 1],
    ["/sys/fs/cgroup/cpu/cpu.stat", "throttled_time", 1 / 1000],
  ] as const) {
    const text = readIfPresent(path);
    const match = text === undefined ? null : new RegExp(`^${field} (\\d+)$`, "m").exec(text);
    if (match?.[1] !== undefined) return Number(match[1]) * scale;
  }
  return null;
}

/**
 * ProcessState is what a sampler reads of its own process and its cgroup at each of its reads, so
 * that a gap between two reads says what held the sampler off: its own CPU time and major page
 * faults (/proc/self/stat utime, stime and majflt, every thread of the process counted), the
 * cgroup's CPU-quota throttling (throttledUs), and the cumulative time some task of the container
 * waited for a CPU, for memory (reclaim, a refault, a cgroup's memory.high or memory.max) and for
 * I/O, from the cgroup's pressure stall information (cpu.pressure, memory.pressure and io.pressure
 * `some` totals, microseconds), or the host's where the cgroup has none. Each is null where this
 * machine does not say.
 */
interface ProcessState {
  selfTicks: number | null;
  majorFaults: number | null;
  throttledUs: number | null;
  cpuStallUs: number | null;
  memoryStallUs: number | null;
  ioStallUs: number | null;
  /** The node's CPU steal (/proc/stat's aggregate steal), in clock ticks. */
  stealTicks: number | null;
}

function stallUs(resource: "cpu" | "memory" | "io"): number | null {
  for (const path of [`/sys/fs/cgroup/${resource}.pressure`, `/proc/pressure/${resource}`]) {
    const match = /^some .*\btotal=(\d+)$/m.exec(readIfPresent(path) ?? "");
    if (match?.[1] !== undefined) return Number(match[1]);
  }
  return null;
}

function processState(): ProcessState {
  const stat = readIfPresent("/proc/self/stat");
  // After the name: state is field 3; majflt is field 12, utime and stime fields 14 and 15.
  const fields = stat === undefined ? [] : stat.slice(stat.lastIndexOf(")") + 2).split(" ");
  const ticks = Number(fields[11]) + Number(fields[12]);
  const majorFaults = Number(fields[9]);
  const steal = Number((readIfPresent("/proc/stat") ?? "").split("\n", 1)[0]?.split(/\s+/)[8]);
  return {
    selfTicks: Number.isFinite(ticks) ? ticks : null,
    majorFaults: Number.isFinite(majorFaults) ? majorFaults : null,
    throttledUs: throttledUs(),
    cpuStallUs: stallUs("cpu"),
    memoryStallUs: stallUs("memory"),
    ioStallUs: stallUs("io"),
    stealTicks: Number.isFinite(steal) ? steal : null,
  };
}

/**
 * HeldOff is what held a sampler off across one gap, between two of its ProcessState reads: the
 * cgroup's throttling, the sampler's own CPU and major faults, the container's CPU, memory and
 * I/O stalls, and the node's CPU steal, each null where either read does not say. Throttling as
 * long as the gap names the quota; the sampler's own CPU as long as the gap names its own work (a
 * garbage collection among it); a major fault or a memory stall across a gap with no CPU of its
 * own names reclaim or a refault; a CPU stall names CPUs the container's other work had taken;
 * steal names a hypervisor that ran another guest on the node's CPUs.
 */
interface HeldOff {
  throttled_ms: number | null;
  self_cpu_ms: number | null;
  major_faults: number | null;
  cpu_stall_ms: number | null;
  memory_stall_ms: number | null;
  io_stall_ms: number | null;
  steal_ms: number | null;
}

function heldOff(before: ProcessState, after: ProcessState, ticks: number | null): HeldOff {
  const delta = (a: number | null, b: number | null, scale: number) =>
    a === null || b === null ? null : (b - a) * scale;
  return {
    throttled_ms: delta(before.throttledUs, after.throttledUs, 1 / 1000),
    self_cpu_ms: ticks === null ? null : delta(before.selfTicks, after.selfTicks, 1000 / ticks),
    major_faults: delta(before.majorFaults, after.majorFaults, 1),
    cpu_stall_ms: delta(before.cpuStallUs, after.cpuStallUs, 1 / 1000),
    memory_stall_ms: delta(before.memoryStallUs, after.memoryStallUs, 1 / 1000),
    io_stall_ms: delta(before.ioStallUs, after.ioStallUs, 1 / 1000),
    steal_ms: ticks === null ? null : delta(before.stealTicks, after.stealTicks, 1000 / ticks),
  };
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

  constructor(
    path: string,
    private readonly capacity = 32 << 20
  ) {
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
      if (!this.closed)
        fail(new Error(`the sample writer exited ${code} before closing its gzip file`));
    });
  }

  async write(value: unknown): Promise<void> {
    if (this.failure !== undefined) throw this.failure;
    if (this.closing) throw new Error("the sample writer is already closing");
    const query = member(value, "query");
    const rows = member(value, "rows");
    // Three UTF-8 bytes per UTF-16 code unit bounds a query; sample rows contain only the
    // short pg_stat_activity fields, not query text, which has its separate record.
    const bytes =
      typeof query === "string"
        ? query.length * 3 + 1024
        : Array.isArray(rows)
          ? rows.length * 1024 + 4096
          : 4096;
    if (this.pendingBytes + bytes > this.capacity) {
      throw new Error(
        `the sample writer exceeded its ${this.capacity}-byte queue; no sample was discarded`
      );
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
        port.postMessage({ error: `writing sampler records: ${messageOf(error)}` });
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
  // The sampler's statement runs on one generic plan. The setting is the session's, so a session
  // opened again after PostgreSQL restarted (a cold case) takes it again before its next sample.
  const configure = async () => {
    await sql`select set_config('plan_cache_mode', 'force_generic_plan', false)`;
  };
  await configure();
  let configured = true;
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
    process_pid: process.pid,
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
  // The summary bounds its diagnostic list; the raw stream keeps every gap's readings.
  type GapCause = { late_ms: number; query_ms: number } & HeldOff;
  const WIDE_GAPS_KEPT = 200;
  let widest: GapCause | null = null;
  const wideGaps: ({ ended_us: number; gap_ms: number } & GapCause)[] = [];
  let wideGapCount = 0;
  let lastState = processState();
  const live = `${out}.live.ndjson`;
  writeFileSync(live, `${JSON.stringify({ pid: process.pid })}\n`);
  let next = performance.now();
  while (!stopping) {
    try {
      // When the loop woke for this sample, against when it was due (next), on the Job's clock.
      const woke = performance.now();
      if (!configured) {
        await configure();
        configured = true;
      }
      const sent = performance.now();
      const lateMs = Math.max(0, sent - next);
      const rows: SampleRow[] = await sql.unsafe(SAMPLE_QUERY, [true]);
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
        // When the sample was due, when the loop woke for it, and when its query was sent and
        // answered, on the Job's one clock (Verification v20's sampler record, pacedGaps).
        paced: [jobMicros(next), jobMicros(woke), jobMicros(sent), jobMicros(answered)],
        rows: sampleRows,
      });
      maxPrepareMs = Math.max(maxPrepareMs, performance.now() - answered);
      const nowState = processState();
      if (samples === 0) {
        firstUs = tUs;
        writeFileSync(ready, `${tUs}\n`);
      } else {
        const gapUs = tUs - lastUs;
        const cause: GapCause = {
          late_ms: Math.round(lateMs * 1000) / 1000,
          query_ms: Math.round(queryMs * 1000) / 1000,
          ...heldOff(lastState, nowState, ticks),
        };
        if (gapUs > maxGapUs) {
          maxGapUs = gapUs;
          widest = cause;
        }
        // A member of another sampler's pause can itself have a gap at most 100 ms.
        // Keep every reading in the raw stream, not only the summary's first 200 wide gaps.
        await lines.write({ type: "held_off", ended_us: tUs, ...cause });
        if (gapUs > MAX_GAP_US) {
          wideGapCount++;
          if (wideGaps.length < WIDE_GAPS_KEPT)
            wideGaps.push({ ended_us: tUs, gap_ms: gapUs / 1000, ...cause });
        }
      }
      appendFileSync(
        live,
        `${JSON.stringify({
          paced: [jobMicros(next), jobMicros(woke), jobMicros(sent), jobMicros(answered)],
          t_us: tUs,
          held_off: samples === 0 ? null : heldOff(lastState, nowState, ticks),
        })}\n`
      );
      lastState = nowState;
      lastUs = tUs;
      samples++;
    } catch (error) {
      errors++;
      configured = false;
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
      wide_gap_count: wideGapCount,
      wide_gaps: wideGaps,
      wide_gaps_omitted: wideGapCount - wideGaps.length,
      writer_peak_pending_bytes: lines.peakPendingBytes,
    })
  );
  unlinkSync(live);
  return samples > 0 ? 0 : 1;
}

/**
 * jobMicros is a performance.now() reading on the Job's one clock, the wall clock in microseconds,
 * which every sampler's record keeps (Paced).
 */
function jobMicros(ms: number): number {
  return Math.round((performance.timeOrigin + ms) * 1000);
}

/**
 * Paced is one sample's record on the Job's one clock, which Verification v20 asks of every
 * sampler: when the sample was due, when its sampler woke for it, and when its query was sent and
 * answered, in microseconds. A sampler's gap is the time between two of its consecutive answers.
 */
type Paced = [due: number, woke: number, sent: number, answered: number];

/**
 * runClockSample is the run's second sampler, a process of its own beside runSample's: every
 * --interval-ms on its own connection it reads the server's clock_timestamp() and nothing else.
 * It writes to --out, a gzip file of one JSON value a line, a header, each sample as its Paced
 * record and the server's time ([due, woke, sent, answered, t_us]), each gap's CPU and pressure
 * readings (a "held_off" line: HeldOff and the answer that ended the gap), every failed query
 * with its four timestamps, and at its stop (SIGTERM) an "end" line with its counts. With
 * runSample's samples it is the pair of samplers whose gaps tell a node pause (judgeNodePauses).
 */
async function runClockSample(flags: Flags): Promise<number> {
  refuseUnknown(flags, ["--database-env", "--interval-ms", "--out", "--ready"]);
  const conninfo = parseConninfo(secretFrom(flags, "--database-env"));
  const intervalMs = integer(
    required(flags, "--interval-ms"),
    "--interval-ms",
    10,
    MAX_SAMPLE_INTERVAL_MS
  );
  const out = new GzipLines(required(flags, "--out"));
  const ready = required(flags, "--ready");
  const sql = connect(conninfo);
  let stopping = false;
  const stop = () => {
    stopping = true;
  };
  process.on("SIGTERM", stop);
  process.on("SIGINT", stop);
  const ticks = clockTicks();
  await out.write({
    type: "header",
    process_pid: process.pid,
    interval_ms: intervalMs,
    clock_ticks: ticks,
  });
  let samples = 0;
  let errors = 0;
  let lastAnswered: number | null = null;
  let lastState = processState();
  const live = `${required(flags, "--out")}.live.ndjson`;
  writeFileSync(live, `${JSON.stringify({ pid: process.pid })}\n`);
  let next = performance.now();
  while (!stopping) {
    const woke = performance.now();
    const sent = performance.now();
    try {
      const rows: { t_us: number }[] =
        await sql`select (extract(epoch from clock_timestamp()) * 1000000)::float8 as t_us`;
      const answered = performance.now();
      const nowState = processState();
      await out.write([
        jobMicros(next),
        jobMicros(woke),
        jobMicros(sent),
        jobMicros(answered),
        Math.round(rows[0]?.t_us ?? nowMicros()),
      ]);
      if (lastAnswered === null) {
        writeFileSync(ready, `${jobMicros(answered)}\n`);
      } else {
        await out.write({
          type: "held_off",
          answered_us: jobMicros(answered),
          ...heldOff(lastState, nowState, ticks),
        });
      }
      appendFileSync(
        live,
        `${JSON.stringify({
          paced: [jobMicros(next), jobMicros(woke), jobMicros(sent), jobMicros(answered)],
          held_off: lastAnswered === null ? null : heldOff(lastState, nowState, ticks),
        })}\n`
      );
      lastState = nowState;
      lastAnswered = answered;
      samples++;
    } catch (error) {
      errors++;
      await out.write({
        type: "error",
        t_us: nowMicros(),
        paced: [jobMicros(next), jobMicros(woke), jobMicros(sent), jobMicros(performance.now())],
        message: messageOf(error),
      });
    }
    next += intervalMs;
    const wait = next - performance.now();
    if (wait > 0) {
      await Bun.sleep(wait);
    } else {
      next = performance.now();
    }
  }
  await out.write({ type: "end", samples, errors });
  await out.close();
  await sql.close();
  unlinkSync(live);
  return samples > 0 ? 0 : 1;
}

/** The lock process reads no activity; the migration key is scoped to this database. */
const LOCK_QUERY = `
select l.pid, coalesce(l.virtualxid, '') as vxid,
       l.locktype = 'advisory' as migration_lock
from pg_locks l
where l.granted and (
  (l.locktype = 'virtualxid' and l.mode = 'ExclusiveLock') or
  (l.locktype = 'advisory'
   and l.database = (select oid from pg_database where datname = current_database())
   and l.classid = 0 and l.objid = $1::int8::oid and l.objsubid = 1))`;

interface LockRead {
  paced: Paced;
  rows: { pid: number; vxid: string; migration_lock: boolean }[];
}

interface LockSamples extends ClockSamples {
  reads: LockRead[];
}

/** A process of its own: a lock-manager stall cannot delay either other sampler's loop. */
async function runLockSample(flags: Flags): Promise<number> {
  refuseUnknown(flags, ["--database-env", "--interval-ms", "--out", "--ready"]);
  const conninfo = parseConninfo(secretFrom(flags, "--database-env"));
  const interval = integer(
    required(flags, "--interval-ms"),
    "--interval-ms",
    10,
    MAX_SAMPLE_INTERVAL_MS
  );
  const path = required(flags, "--out");
  const ready = required(flags, "--ready");
  const out = new SampleOutput(path);
  const sql = connect(conninfo);
  const ticks = clockTicks();
  let stopping = false;
  const stop = () => {
    stopping = true;
  };
  process.on("SIGTERM", stop);
  process.on("SIGINT", stop);
  await out.write({
    type: "header",
    process_pid: process.pid,
    interval_ms: interval,
    clock_ticks: ticks,
  });
  const live = `${path}.live.ndjson`;
  writeFileSync(live, `${JSON.stringify({ pid: process.pid })}\n`);
  let next = performance.now();
  let previous: number | null = null;
  let state = processState();
  let samples = 0;
  let errors = 0;
  let maxGap = 0;
  let maxQuery = 0;
  while (!stopping) {
    const woke = performance.now();
    const sent = performance.now();
    try {
      const rows: LockRead["rows"] = await sql.unsafe(LOCK_QUERY, [MIGRATION_LOCK_KEY]);
      const answered = performance.now();
      const paced: Paced = [jobMicros(next), jobMicros(woke), jobMicros(sent), jobMicros(answered)];
      const now = processState();
      const pressure = previous === null ? null : heldOff(state, now, ticks);
      await out.write({ type: "sample", paced, rows });
      if (pressure !== null)
        await out.write({ type: "held_off", answered_us: paced[3], ...pressure });
      appendFileSync(live, `${JSON.stringify({ paced, held_off: pressure })}\n`);
      if (previous === null) writeFileSync(ready, `${paced[3]}\n`);
      else maxGap = Math.max(maxGap, paced[3] - previous);
      maxQuery = Math.max(maxQuery, paced[3] - paced[2]);
      previous = paced[3];
      state = now;
      samples++;
    } catch (error) {
      errors++;
      await out.write({
        type: "error",
        t_us: nowMicros(),
        paced: [jobMicros(next), jobMicros(woke), jobMicros(sent), jobMicros(performance.now())],
        message: messageOf(error),
      });
    }
    next += interval;
    const delay = next - performance.now();
    if (delay > 0) await Bun.sleep(delay);
    else next = performance.now();
  }
  await out.write({ type: "end", samples, errors });
  await out.close();
  await sql.close();
  writeFileSync(
    `${path}.summary.json`,
    canonical({ samples, errors, max_gap_us: maxGap, max_query_us: maxQuery })
  );
  unlinkSync(live);
  return samples > 0 ? 0 : 1;
}

async function readLockSamples(path: string): Promise<LockSamples | null> {
  const reads: LockRead[] = [];
  const timing = await readSamplerTiming(path, reads);
  return timing === null ? null : { ...timing, reads };
}

interface PlacedIdentity {
  key: string;
  vxid: string;
  migration: boolean;
  bounds?: {
    first: number;
    last: number;
    before: number | null;
    gone: number | null;
    after: number | null;
  };
}

/**
 * Keep only backend activity spans and placed lock events, not whole activity rows.
 * The second pass uses these spans even where no lock query answered: absence of an id
 * never closes a transaction. Conflicting ids leave their boundary row unknown.
 */
async function placeLockIdentities(path: string, locks: LockSamples | null) {
  interface Span {
    signature: string;
    first: number;
    last: number;
    before: number | null;
    after: number | null;
    gone: number | null;
    backendStart: number;
    eventIndex: number;
    events: { left: number; right: number; vxid: string; migration: boolean }[];
  }
  const spans = new Map<number, Span[]>();
  let columns = new Map<string, number>();
  let previous: { paced: Paced; time: number; rows: Map<number, Span> } | undefined;
  let awaitingAfter: Span[] = [];
  let lockIndex = 0;
  for await (const line of gzipLines(path)) {
    const record = JSON.parse(line);
    if (record.type === "header")
      columns = new Map((record.columns as string[]).map((name, index) => [name, index]));
    if (record.type !== "sample") continue;
    const paced = record.paced as Paced | undefined;
    if (paced === undefined) continue;
    for (const span of awaitingAfter) span.after = record.t_us;
    awaitingAfter = [];
    const current = new Map<number, Span>();
    for (const row of record.rows as unknown[][]) {
      const get = (name: string) => row[columns.get(name) ?? -1];
      const pid = Number(get("pid"));
      const backend = get("backend_start_us");
      const start = get("xact_start_us");
      if (typeof backend !== "number" || typeof start !== "number") continue;
      const signature = backendKey(pid, backend, start);
      let span = previous?.rows.get(pid);
      if (span?.signature !== signature) {
        span = {
          signature,
          first: record.t_us,
          last: record.t_us,
          events: [],
          before: previous?.time ?? null,
          gone: null,
          after: null,
          backendStart: backend,
          eventIndex: 0,
        };
        const list = spans.get(pid) ?? [];
        list.push(span);
        spans.set(pid, list);
      }
      span.last = record.t_us;
      current.set(pid, span);
    }
    for (const [pid, span] of previous?.rows ?? []) {
      if (current.get(pid) !== span) {
        span.gone = record.t_us;
        awaitingAfter.push(span);
      }
    }
    const reads = locks?.reads ?? [];
    while (lockIndex < reads.length) {
      const read = reads[lockIndex];
      if (read === undefined || read.paced[3] > paced[2]) break;
      lockIndex++;
      if (
        previous === undefined ||
        read.paced[2] < previous.paced[3] ||
        paced[3] - previous.paced[3] > MAX_GAP_US
      )
        continue;
      const migration = new Set(
        read.rows.filter((row) => row.migration_lock).map((row) => row.pid)
      );
      for (const row of read.rows) {
        const span = current.get(row.pid);
        if (row.vxid === "" || span === undefined || previous.rows.get(row.pid) !== span) continue;
        span.events.push({
          left: previous.time,
          right: record.t_us,
          vxid: row.vxid,
          migration: migration.has(row.pid),
        });
      }
    }
    previous = { paced, time: record.t_us, rows: current };
  }
  const cursors = new Map<number, number>();
  return (pid: number, at: number): PlacedIdentity => {
    const list = spans.get(pid) ?? [];
    let cursor = cursors.get(pid) ?? 0;
    while ((list[cursor]?.last ?? Number.POSITIVE_INFINITY) < at) cursor++;
    cursors.set(pid, cursor);
    const span = list[cursor];
    if (span === undefined || at < span.first || at > span.last)
      return { key: `unknown:${pid}:${at}`, vxid: "", migration: false };
    while ((span.events[span.eventIndex]?.right ?? Number.POSITIVE_INFINITY) < at)
      span.eventIndex++;
    const after = span.events[span.eventIndex];
    const before =
      after !== undefined && after.left <= at ? after : span.events[span.eventIndex - 1];
    const vxid =
      before !== undefined && after !== undefined && before.vxid === after.vxid ? before.vxid : "";
    return {
      key:
        vxid === ""
          ? `${span.signature}:unknown:${span.first}`
          : `${pid}:${span.backendStart}:${vxid}`,
      vxid,
      migration: vxid !== "" && (before?.migration === true || after?.migration === true),
      bounds: span,
    };
  };
}

/** The pacing, process identity, failures and pressure readings of a sampler stream. */
interface ClockSamples {
  pid: number | null;
  samples: Paced[];
  errors: number;
  failures: { t_us: number; paced: Paced; message: string }[];
  ended: boolean;
  heldOff: ({ answered_us: number } & Partial<HeldOff>)[];
}

/** Read timing once, retaining lock rows only when the identity analysis asks for them. */
async function readSamplerTiming(
  path: string,
  lockReads?: LockRead[]
): Promise<ClockSamples | null> {
  if (!existsSync(path)) return null;
  const read: ClockSamples = {
    pid: null,
    samples: [],
    errors: 0,
    failures: [],
    ended: false,
    heldOff: [],
  };
  for await (const line of gzipLines(path)) {
    const value: unknown = JSON.parse(line);
    if (member(value, "type") === "sample") {
      const record = value as LockRead;
      lockReads?.push(record);
      read.samples.push(record.paced);
    } else if (Array.isArray(value)) {
      const [due, woke, sent, answered] = value;
      if ([due, woke, sent, answered].every((time) => typeof time === "number"))
        read.samples.push([due, woke, sent, answered]);
    } else if (member(value, "type") === "header") {
      const pid = member(value, "process_pid");
      read.pid = typeof pid === "number" ? pid : null;
    } else if (member(value, "type") === "held_off") {
      read.heldOff.push(value as { answered_us: number } & Partial<HeldOff>);
    } else if (member(value, "type") === "error") {
      read.failures.push(value as ClockSamples["failures"][number]);
    } else if (member(value, "type") === "end") {
      read.errors = Number(member(value, "errors") ?? 0);
      read.ended = true;
    }
  }
  return read;
}

/**
 * LiveSamplerReader consumes only new complete lines of a sampler's temporary timing journal.
 * The compressed raw stream remains the final evidence. The journal lets the lock-wait phase
 * use that same evidence before the gzip closes; its memory holds only one drive at a time.
 */
class LiveSamplerReader {
  private offset = 0;
  private previous: { paced: Paced; t_us?: number; held_off: Partial<HeldOff> | null } | undefined;
  private pid: number | null = null;

  constructor(private readonly path: string) {}

  private readNew(from: number) {
    const samples = this.previous === undefined ? [] : [this.previous];
    const fd = openSync(this.path, "r");
    try {
      const bytes = Buffer.alloc(fstatSync(fd).size - this.offset);
      const count = readSync(fd, bytes, 0, bytes.length, this.offset);
      const end = bytes.subarray(0, count).lastIndexOf(10);
      if (end >= 0) {
        this.offset += end + 1;
        for (const line of bytes.subarray(0, end).toString().split("\n")) {
          const value = JSON.parse(line);
          if (typeof value.pid === "number") this.pid = value.pid;
          else if (Array.isArray(value.paced)) samples.push(value);
        }
      }
    } finally {
      closeSync(fd);
    }
    this.previous = samples.at(-1);
    const first = samples.findIndex((sample) => sample.paced[3] >= from);
    return {
      pid: this.pid,
      samples: first < 0 ? samples.slice(-1) : samples.slice(Math.max(0, first - 1)),
    };
  }

  async read(from: number, through: number, deadline: number) {
    const window = this.readNew(from);
    while ((window.samples.at(-1)?.paced[3] ?? 0) < through) {
      if (performance.now() >= deadline)
        throw new Error(`${this.path} has no answer through the drive's final contention read`);
      await Bun.sleep(MAX_SAMPLE_INTERVAL_MS);
      const more = this.readNew(from);
      const last = window.samples.at(-1)?.paced[3] ?? 0;
      for (const sample of more.samples) {
        if (sample.paced[3] > last) window.samples.push(sample);
      }
    }
    return window;
  }
}

/** Both runtime selection and final analysis use judgeNodePauses, including short member gaps. */
export function driveNeedsRetry(record: WaitRecord, input: NodePauseInput): boolean {
  const judgement = judgeNodePauses({ ...input, waits: [record] });
  return (
    judgement.drives_again.some((drive) => drive.final) ||
    allWaitDrives(record).some((drive) => {
      const reads = drive.contention?.reads ?? [];
      const first = reads[0]?.[3] ?? 0;
      const last = reads.at(-1)?.[3] ?? 0;
      return (
        pacedGaps(reads).some((gap) => gap.us > MAX_GAP_US) ||
        pacedGaps(input.locks?.samples ?? []).some(
          (gap) => gap.us > MAX_GAP_US && gap.start < last && gap.end > first
        )
      );
    })
  );
}

// --- page-cache -----------------------------------------------------------------------------------

/** PageCacheTally is what one set of files held in the page cache before and after the hint. */
interface PageCacheTally {
  files: number;
  pages: number;
  resident_before: number;
  resident_after: number;
  unmeasured_files: number;
}

/**
 * runPageCache drops from the page cache every regular file under a stopped cluster's data
 * directory: it writes each file's dirty pages back with fdatasync(2), which Linux allows on the
 * read-only descriptor it opens, then asks the kernel with posix_fadvise(POSIX_FADV_DONTNEED) to
 * drop the file, a hint the kernel does not apply to a dirty page. An immediate stop writes no
 * shutdown checkpoint, so its files can hold pages written and not yet written back. The write-back
 * puts the stopped cluster's own pages on its disk, which a takeover's disk holds; the start still
 * runs WAL recovery, since no shutdown checkpoint was written. It reads each file's pages in the
 * page cache with mincore(2) before the write-back and after the hint; a cold case runs it between
 * PostgreSQL's stop and its start. It tallies the whole cluster, the database --database-oid names
 * (base/<oid>) and each relation --relations names by its filenode. A file the caller neither owns
 * nor may write is left unmeasured: since Linux 5.0 mincore reports residency only for such a
 * file. The hint asks and the reading reports; neither proves the pages left the machine: device,
 * controller and hypervisor caches are not controlled, and no privileged drop_caches runs. It
 * refuses a running cluster (postmaster.pid), whose shared buffers no hint empties. Exit 1 where a
 * write-back or a hint failed or the database holds no file.
 */
async function runPageCache(flags: Flags): Promise<number> {
  refuseUnknown(flags, ["--data", "--database-oid", "--relations", "--out"]);
  const data = realpathSync(required(flags, "--data"));
  const oid = integer(required(flags, "--database-oid"), "--database-oid", 1, 4_294_967_295);
  const out = required(flags, "--out");
  if (existsSync(`${data}/postmaster.pid`)) {
    throw new InputError(
      `${data} holds postmaster.pid: the page cache is hinted only for a stopped cluster`
    );
  }
  const named =
    readJSON<{ relation: string; filenode: string }[] | null>(required(flags, "--relations")) ?? [];
  const relationOf = new Map(named.map((entry) => [String(entry.filenode), entry.relation]));
  const libc = dlopen("libc.so.6", {
    posix_fadvise: {
      args: [FFIType.i32, FFIType.i64, FFIType.i64, FFIType.i32],
      returns: FFIType.i32,
    },
    mmap: {
      args: [FFIType.ptr, FFIType.u64, FFIType.i32, FFIType.i32, FFIType.i32, FFIType.i64],
      returns: FFIType.i64,
    },
    munmap: { args: [FFIType.ptr, FFIType.u64], returns: FFIType.i32 },
    mincore: { args: [FFIType.ptr, FFIType.u64, FFIType.ptr], returns: FFIType.i32 },
    sysconf: { args: [FFIType.i32], returns: FFIType.i64 },
  });
  // _SC_PAGESIZE, PROT_READ, MAP_SHARED and POSIX_FADV_DONTNEED as Linux numbers them.
  const pageSize = Number(libc.symbols.sysconf(30));
  const resident = (fd: number, size: number): number | null => {
    if (size === 0) return 0;
    const address = libc.symbols.mmap(null, size, 1, 1, fd, 0) as bigint;
    if (address === -1n) return null;
    try {
      const pages = new Uint8Array(Math.ceil(size / pageSize));
      if (libc.symbols.mincore(Number(address), size, ptr(pages)) !== 0) return null;
      return pages.reduce((sum, page) => sum + (page & 1), 0);
    } finally {
      libc.symbols.munmap(Number(address), size);
    }
  };
  const tally = (): PageCacheTally => ({
    files: 0,
    pages: 0,
    resident_before: 0,
    resident_after: 0,
    unmeasured_files: 0,
  });
  const cluster = tally();
  const database = tally();
  const relations: Record<string, PageCacheTally> = {};
  const relationFiles: {
    relation: string;
    file: string;
    pages: number;
    resident_before: number | null;
    resident_after: number | null;
  }[] = [];
  const errors: string[] = [];
  let synced = 0;
  let hinted = 0;
  const databaseDir = `${data}/base/${oid}`;
  const pending = [data];
  while (pending.length > 0) {
    const directory = pending.pop() ?? "";
    for (const entry of readdirSync(directory, { withFileTypes: true })) {
      const path = `${directory}/${entry.name}`;
      if (entry.isDirectory()) {
        pending.push(path);
        continue;
      }
      if (!entry.isFile()) continue;
      const fd = openSync(path, "r");
      let before: number | null = null;
      let after: number | null = null;
      let size = 0;
      try {
        const stat = fstatSync(fd);
        size = stat.size;
        let measurable = stat.uid === process.geteuid?.();
        if (!measurable) {
          try {
            accessSync(path, fsConstants.W_OK);
            measurable = true;
          } catch {
            measurable = false;
          }
        }
        before = measurable ? resident(fd, size) : null;
        // The hint leaves a dirty page in the page cache: write the file's back first.
        try {
          fdatasyncSync(fd);
          synced++;
        } catch (error) {
          errors.push(`${path.slice(data.length + 1)}: fdatasync failed: ${messageOf(error)}`);
        }
        const status = libc.symbols.posix_fadvise(fd, 0, 0, 4);
        if (status === 0) hinted++;
        else errors.push(`${path.slice(data.length + 1)}: posix_fadvise answered error ${status}`);
        after = measurable ? resident(fd, size) : null;
      } finally {
        closeSync(fd);
      }
      const inDatabase = directory === databaseDir;
      const relation = inDatabase ? relationOf.get(entry.name.split(/[._]/)[0] ?? "") : undefined;
      if (relation !== undefined)
        relationFiles.push({
          relation,
          file: path.slice(data.length + 1),
          pages: Math.ceil(size / pageSize),
          resident_before: before,
          resident_after: after,
        });
      const buckets = [cluster, ...(inDatabase ? [database] : [])];
      if (relation !== undefined) {
        const bucket = relations[relation] ?? tally();
        relations[relation] = bucket;
        buckets.push(bucket);
      }
      for (const bucket of buckets) {
        bucket.files++;
        bucket.pages += Math.ceil(size / pageSize);
        if (before === null || after === null) {
          bucket.unmeasured_files++;
        } else {
          bucket.resident_before += before;
          bucket.resident_after += after;
        }
      }
    }
  }
  writeFileSync(
    out,
    canonical({
      schema: "short-transactions/page-cache/v1",
      label:
        "fdatasync(2), then posix_fadvise(POSIX_FADV_DONTNEED), on every regular file of the stopped cluster's data directory, residency read with mincore(2) before and after: the write-back puts the stopped cluster's own pages on its disk, which a takeover's disk holds, so the hint can drop them; a hint and a page-cache reading, not proof of physical eviction; device, controller and hypervisor caches are not controlled, and no privileged drop_caches ran",
      applied: synced === cluster.files && hinted === cluster.files && errors.length === 0,
      data_directory: data,
      database_oid: oid,
      page_size: pageSize,
      synced_files: synced,
      hinted_files: hinted,
      errors,
      cluster,
      database,
      relations,
      named_relations: named,
      relation_files: relationFiles,
    })
  );
  return errors.length === 0 && database.files > 0 ? 0 : 1;
}

// --- postgres-record ------------------------------------------------------------------------------

/**
 * PostgresRecord is what postgres-record reads of the container it runs in, at one moment of a
 * run: that container's cgroup memory and CPU (memory.max, memory.current, memory.peak, memory.stat's
 * page cache and anonymous memory, memory.events' OOM counts, cpu.max), whether the postmaster of
 * the data directory runs in that container, whether postgres-serve ran the reading (the
 * two-container mode's supervisor, short-transactions.sh), and, at a drive's start, the block
 * device under the data directory as findmnt and lsblk give it. It reads no data file: only
 * postmaster.pid's first line, /proc, the cgroup's files and the two commands' answers.
 */
export interface PostgresRecord {
  schema: string;
  label: string;
  taken_us: number;
  served_by: "postgres-serve" | null;
  control: string | null;
  data_directory: string;
  postmaster: { pid: number | null; in_this_container: boolean };
  memory_max: string | null;
  memory_current: number | null;
  memory_peak: number | null;
  cpu_max: string | null;
  memory_stat: Record<string, number>;
  memory_events: Record<string, number>;
  device: {
    findmnt: Record<string, unknown> | null;
    lsblk: Record<string, unknown>[];
    problems: string[];
  } | null;
}

/** The memory.stat and memory.events lines a record keeps, by name. */
const RECORD_MEMORY_STAT = [
  "anon",
  "file",
  "file_dirty",
  "file_writeback",
  "shmem",
  "active_file",
  "inactive_file",
];
const RECORD_MEMORY_EVENTS = ["high", "max", "oom", "oom_kill"];

/**
 * dataDevice is the block device under path: findmnt's row of the file system holding it, and
 * lsblk's row of that file system's device with each device above it in lsblk's tree (a
 * partition's disk), found by the device number findmnt gives. A command that cannot run (not
 * installed: Bun.spawnSync throws rather than answering an exit code) is a problem of the record,
 * as one that exits other than 0 is.
 */
function dataDevice(path: string): NonNullable<PostgresRecord["device"]> {
  const problems: string[] = [];
  const answer = (command: string[]): unknown => {
    let stdout: string;
    try {
      const run = Bun.spawnSync(command, { stderr: "pipe" });
      if (run.exitCode !== 0) {
        problems.push(`${command[0]} exited ${run.exitCode}: ${run.stderr.toString().trim()}`);
        return null;
      }
      stdout = run.stdout.toString();
    } catch (error) {
      problems.push(`${command[0]} could not run: ${messageOf(error)}`);
      return null;
    }
    const parsed = parseJSON(stdout);
    if (parsed === null) problems.push(`${command[0]} printed no JSON`);
    return parsed;
  };
  const mounts = answer([
    "findmnt",
    "-J",
    "-o",
    "TARGET,SOURCE,FSTYPE,OPTIONS,MAJ:MIN,SIZE",
    "--target",
    path,
  ]);
  const findmnt = (member(mounts, "filesystems") as Record<string, unknown>[] | undefined)?.[0];
  const number = typeof findmnt?.["maj:min"] === "string" ? findmnt["maj:min"] : null;
  if (findmnt !== undefined && number === null) problems.push("findmnt gave no device number");
  const blocks = answer(["lsblk", "-J", "-o", "NAME,MODEL,ROTA,TYPE,SIZE,MAJ:MIN"]);
  const lsblk: Record<string, unknown>[] = [];
  const walk = (nodes: unknown, above: Record<string, unknown>[]): boolean => {
    for (const node of Array.isArray(nodes) ? (nodes as Record<string, unknown>[]) : []) {
      const { children, ...row } = node;
      if (row["maj:min"] === number) {
        lsblk.push(row, ...above);
        return true;
      }
      if (walk(children, [row, ...above])) return true;
    }
    return false;
  };
  if (number !== null && blocks !== null && !walk(member(blocks, "blockdevices"), []))
    problems.push(`lsblk lists no device ${number}`);
  return { findmnt: findmnt ?? null, lsblk, problems };
}

/**
 * runPostgresRecord writes a PostgresRecord of the container it runs in. In the two-container
 * mode postgres-serve runs it in PostgreSQL's own container (ST_POSTGRES_SERVE names the control
 * directory there); otherwise it reads the recipe's own container, which the analysis says.
 * --cgroup names the cgroup's directory (/sys/fs/cgroup, cgroup v2); --device yes adds the device.
 */
async function runPostgresRecord(flags: Flags): Promise<number> {
  refuseUnknown(flags, ["--label", "--data", "--out", "--cgroup", "--device"]);
  const label = required(flags, "--label");
  const data = required(flags, "--data");
  const out = required(flags, "--out");
  const cgroup = optional(flags, "--cgroup") ?? "/sys/fs/cgroup";
  const device = optional(flags, "--device");
  if (device !== undefined && device !== "yes") throw new InputError("--device takes yes");
  const text = (name: string) => readIfPresent(`${cgroup}/${name}`)?.trim() ?? null;
  const bytes = (name: string) => {
    const value = text(name);
    return value !== null && /^\d+$/.test(value) ? Number(value) : null;
  };
  const keyed = (name: string, keys: string[]) => {
    const values: Record<string, number> = {};
    for (const line of (text(name) ?? "").split("\n")) {
      const [key, value] = line.trim().split(/\s+/);
      if (key !== undefined && keys.includes(key) && value !== undefined && /^\d+$/.test(value))
        values[key] = Number(value);
    }
    return values;
  };
  const pidLine = readIfPresent(`${data}/postmaster.pid`)?.split("\n")[0]?.trim() ?? "";
  const pid = /^\d+$/.test(pidLine) ? Number(pidLine) : null;
  const control = process.env.ST_POSTGRES_SERVE;
  const record: PostgresRecord = {
    schema: "short-transactions/postgres-record/v1",
    label,
    taken_us: nowMicros(),
    served_by: control === undefined || control === "" ? null : "postgres-serve",
    control: control === undefined || control === "" ? null : control,
    data_directory: data,
    postmaster: {
      pid,
      in_this_container: pid !== null && readIfPresent(`/proc/${pid}/comm`)?.trim() === "postgres",
    },
    memory_max: text("memory.max"),
    memory_current: bytes("memory.current"),
    memory_peak: bytes("memory.peak"),
    cpu_max: text("cpu.max"),
    memory_stat: keyed("memory.stat", RECORD_MEMORY_STAT),
    memory_events: keyed("memory.events", RECORD_MEMORY_EVENTS),
    device: device === "yes" ? dataDevice(data) : null,
  };
  writeFileSync(out, canonical(record));
  return 0;
}

/**
 * Read the PostgreSQL-container evidence of a run. Local runs remain useful for diagnosis, but
 * plan v27 counts only buffered-I/O windows restored and read in PostgreSQL's limited container.
 * directIO is the run's recorded debug_io_direct, which must be the empty (buffered) setting.
 */
function postgresContainerReport(dir: string, indexBytes: number | null, directIO: unknown) {
  const read = <T>(name: string): T | null => {
    const text = readIfPresent(`${dir}/${name}`);
    return text === undefined ? null : (parseJSON(text) as T | null);
  };
  const setup = read<{
    mode: string;
    data_directory: string;
    shared_memory_bytes: number;
    restore: { served_by: string; control: string; command: string; status: number } | null;
  }>("postgres-container.json");
  const labels = ["start", ...CACHE_STATE_LABELS] as const;
  const records = Object.fromEntries(
    labels.map((label) => [label, read<PostgresRecord>(`postgres-${label}.json`)])
  ) as Record<(typeof labels)[number], PostgresRecord | null>;
  const problems: string[] = [];
  if (setup === null) problems.push("postgres-container.json is missing");
  else if (setup.mode !== "two-container")
    problems.push("PostgreSQL ran in the recipe's container, not its own limited container");
  if (
    setup?.restore?.served_by !== "postgres-serve" ||
    setup.restore.command !== "restore" ||
    setup.restore.status !== 0
  )
    problems.push("no successful restore receipt from PostgreSQL's container");
  const start = records.start;
  for (const label of labels) {
    const record = records[label];
    if (record === null) {
      problems.push(`postgres-${label}.json is missing`);
      continue;
    }
    if (
      record.schema !== "short-transactions/postgres-record/v1" ||
      record.label !== label ||
      record.served_by !== "postgres-serve" ||
      record.control !== setup?.restore?.control ||
      record.data_directory !== setup?.data_directory ||
      record.postmaster?.in_this_container !== true
    )
      problems.push(`postgres-${label}.json does not identify the supervised PostgreSQL container`);
    if (
      !/^[1-9]\d*$/.test(record.memory_max ?? "") ||
      record.memory_max !== start?.memory_max ||
      typeof record.memory_current !== "number" ||
      !Number.isFinite(record.memory_current) ||
      typeof record.memory_stat?.file !== "number" ||
      typeof record.memory_stat?.file_dirty !== "number"
    )
      problems.push(
        `postgres-${label}.json lacks a fixed memory.max, memory.current, file or file_dirty`
      );
    // A count no reading recorded is no zero: an OOM kill by this boundary is then not ruled out.
    const kills = record.memory_events?.oom_kill;
    const killsAtStart = start?.memory_events?.oom_kill;
    if (typeof kills !== "number" || !Number.isFinite(kills))
      problems.push(
        `postgres-${label}.json records no memory.events oom_kill count, so an OOM kill by then is not ruled out`
      );
    else if (typeof killsAtStart === "number" && kills > killsAtStart)
      problems.push(`PostgreSQL's container had an OOM kill by ${label}`);
  }
  const device = start?.device ?? null;
  if (
    device === null ||
    device.problems.length > 0 ||
    typeof device.findmnt?.source !== "string" ||
    device.lsblk.length === 0 ||
    device.lsblk.some((row) =>
      ["name", "model", "rota", "type", "size"].some((key) => row[key] == null)
    )
  )
    problems.push(
      "no complete findmnt and lsblk record of the device under PostgreSQL's data directory"
    );
  const limit = Number(start?.memory_max);
  const shared = setup?.shared_memory_bytes;
  const cacheUpper =
    Number.isFinite(limit) && typeof shared === "number" && shared > 0 ? limit - shared : null;
  if (cacheUpper === null || cacheUpper <= 0 || indexBytes === null || cacheUpper >= indexBytes)
    problems.push(
      "PostgreSQL's memory limit minus its shared memory leaves no page-cache bound below embeddings_cosine's size"
    );
  if (directIO !== "")
    problems.push("debug_io_direct is set or unrecorded: direct I/O diagnoses count for no check");
  return {
    mode: setup?.mode ?? "unrecorded",
    setup,
    device,
    memory_max_bytes: Number.isFinite(limit) && limit > 0 ? limit : null,
    shared_memory_bytes: shared ?? null,
    page_cache_upper_bound_bytes: cacheUpper,
    windows: records,
    counted: problems.length === 0,
    problems,
  };
}

/** Private recovery-barrier state never goes in the run's public evidence directory. */
interface RecoveryBarrierState {
  data: string;
  hba: { path: string; text: string };
  auto: { path: string; text: string; existed: boolean };
  rules: string;
  admin: Conninfo;
  app: Conninfo;
  snapshot: Conninfo;
}

export interface RecoverySnapshot {
  schema: string;
  data_directory: string;
  snapshot_role: string;
  snapshot_pid: number;
  snapshot_backend_start_us: number;
  recovery_ready_us: number;
  postmaster_start_us: number;
  statements_started_us: number;
  statements_completed_us: number;
  snapshot_started_us: number;
  snapshot_completed_us: number;
  client_release_us?: number;
  release_verified_us?: number;
  hba_before_sha256: string;
  hba_restored_sha256?: string;
  auto_before_sha256: string;
  auto_restored_sha256?: string;
  recovery_in_progress: boolean;
  autovacuum: string;
  autoprewarm: string | null;
  rules: {
    type: string;
    database: string[];
    user_name: string[];
    address: string | null;
    netmask: string | null;
    auth_method: string;
    error: string | null;
  }[];
  probes: { role: string; blocked: boolean; code: string }[];
  other_sessions_before: unknown[];
  other_sessions_after: unknown[];
  relations: {
    relation: string;
    oid: string;
    filenode: string;
    method: string | null;
    table: string;
    bytes: number;
    options: string[] | null;
    blocks: { block: number; fork: number; dirty: boolean; usage_count: number }[];
    buffers?: number;
  }[];
  prewarms: unknown[];
}

/** Restore exact bytes before any reload can open the barrier, including when PG is stopped. */
function restoreRecoveryFiles(state: RecoveryBarrierState) {
  writeFileSync(state.hba.path, state.hba.text);
  if (state.auto.existed) writeFileSync(state.auto.path, state.auto.text);
  else if (existsSync(state.auto.path)) unlinkSync(state.auto.path);
}

/**
 * RestartAdmission is restart-admission.json, a cold-case restart's admission (recovery-barrier
 * --kind restart --action admit): the one session the barrier lets into the new start, what it
 * read, and the release that lets every client in. Its times are microseconds since the epoch, the
 * session's on the server's clock and the release's on the clock of the process that ran it,
 * PostgreSQL's own container in a counted run.
 */
export interface RestartAdmission {
  schema: string;
  data_directory: string;
  /** The private role, the one login the barrier's HBA admits. */
  role: string;
  /** The session's backend and its start, PostgreSQL's start and the server's clock, read at once. */
  pid: number;
  backend_start_us: number;
  postmaster_start_us: number;
  clock_us: number;
  /** embeddings' block counters: the session's first statement, and its last before the release. */
  statio_first: EmbeddingsStatio;
  statio_last: EmbeddingsStatio;
  /** Every other session of a database (pg_stat_activity's rows with a datid). */
  other_sessions: unknown[];
  rules: RecoverySnapshot["rules"];
  probes: ({ login: "administrative" | "application" } & RecoverySnapshot["probes"][number])[];
  client_release_us?: number;
  release_verified_us?: number;
  hba_before_sha256: string;
  hba_restored_sha256?: string;
  auto_before_sha256: string;
  auto_restored_sha256?: string;
}

/**
 * EmbeddingsStatio is one reading of embeddings' block counters: the table's heap, index, TOAST
 * and TOAST index block reads and hits (pg_statio_user_tables, a TOAST pair null where the table
 * has none), and each of its indexes' (pg_statio_user_indexes), by name.
 */
export interface EmbeddingsStatio {
  table: Record<string, number | null> | null;
  indexes: { index: string; idx_blks_read: number; idx_blks_hit: number }[];
}

/** Every other session of a database, which a barrier's session must find none of. */
async function barrierCensus(sql: SQL): Promise<unknown[]> {
  return await sql`
    select pid, backend_type, usename, datname, application_name
    from pg_stat_activity where pid <> pg_backend_pid() and datid is not null`;
}

/** The HBA rules the file holds, as pg_hba_file_rules parses them, in the file's order. */
async function barrierRules(sql: SQL): Promise<RecoverySnapshot["rules"]> {
  return await sql`
    select type, database, user_name, address, netmask, auth_method, error
    from pg_hba_file_rules order by line_number`;
}

/**
 * A login of each real role, the administrative one first and then the application's, each
 * blocked where the server refused it with 28000 or 28P01.
 */
async function barrierProbes(state: RecoveryBarrierState): Promise<RecoverySnapshot["probes"]> {
  const probes: RecoverySnapshot["probes"] = [];
  for (const conninfo of [state.admin, state.app]) {
    const probe = connect(conninfo);
    try {
      await probe`select 1`;
      probes.push({ role: conninfo.user, blocked: false, code: "connected" });
    } catch (error) {
      const code =
        [member(error, "errno"), member(error, "code")]
          .map(String)
          .find((code) => code === "28000" || code === "28P01") ??
        String(member(error, "code") ?? "");
      probes.push({ role: conninfo.user, blocked: code === "28000" || code === "28P01", code });
    } finally {
      await probe.close();
    }
  }
  return probes;
}

/**
 * readEmbeddingsStatio reads embeddings' block counters (EmbeddingsStatio) in one statement, so
 * both views come from one snapshot of the statistics. It reads catalogs and statistics, and no
 * block of embeddings or of its indexes.
 */
async function readEmbeddingsStatio(sql: SQL): Promise<EmbeddingsStatio> {
  const rows: { statio: string }[] = await sql`
    select json_build_object(
      'table', (select json_build_object('heap_blks_read', heap_blks_read,
          'heap_blks_hit', heap_blks_hit, 'idx_blks_read', idx_blks_read,
          'idx_blks_hit', idx_blks_hit, 'toast_blks_read', toast_blks_read,
          'toast_blks_hit', toast_blks_hit, 'tidx_blks_read', tidx_blks_read,
          'tidx_blks_hit', tidx_blks_hit)
        from pg_statio_user_tables where relid = 'embeddings'::regclass),
      'indexes', (select coalesce(json_agg(json_build_object('index', indexrelname,
          'idx_blks_read', idx_blks_read, 'idx_blks_hit', idx_blks_hit) order by indexrelname), '[]')
        from pg_statio_user_indexes where relid = 'embeddings'::regclass))::text as statio`;
  const statio = rows[0]?.statio;
  if (statio === undefined) throw new Error("the statistics answered no reading of embeddings");
  return JSON.parse(statio) as EmbeddingsStatio;
}

/**
 * admitClients is the restart's admission session. The barrier admits its role alone, so its
 * backend is the new start's first, and it builds its catalog caches before any client's does. It
 * reads embeddings' block counters as its first statement and again as its last, and between them
 * its own backend with PostgreSQL's start and the server's clock, the HBA rules in force, a login
 * of each real role and the census of every other session. It reads no relation of Dispatch's, so
 * the two readings are equal unless something else read embeddings or its indexes meanwhile.
 */
async function admitClients(sql: SQL, state: RecoveryBarrierState): Promise<RestartAdmission> {
  const statioFirst = await readEmbeddingsStatio(sql);
  const facts: {
    pid: number;
    backend_start_us: number;
    postmaster_start_us: number;
    clock_us: number;
  }[] = await sql`
    select pg_backend_pid() as pid,
      (extract(epoch from backend_start) * 1000000)::float8 as backend_start_us,
      (extract(epoch from pg_postmaster_start_time()) * 1000000)::float8 as postmaster_start_us,
      (extract(epoch from clock_timestamp()) * 1000000)::float8 as clock_us
    from pg_stat_activity where pid = pg_backend_pid()`;
  const fact = facts[0];
  if (fact === undefined) throw new Error("pg_stat_activity holds no row of the admission session");
  const rules = await barrierRules(sql);
  const probes = (await barrierProbes(state)).map((probe, n) => ({
    login: n === 0 ? ("administrative" as const) : ("application" as const),
    ...probe,
  }));
  const otherSessions = await barrierCensus(sql);
  const statioLast = await readEmbeddingsStatio(sql);
  return {
    schema: "short-transactions/restart-admission/v1",
    data_directory: state.data,
    role: state.snapshot.user,
    pid: fact.pid,
    backend_start_us: fact.backend_start_us,
    postmaster_start_us: fact.postmaster_start_us,
    clock_us: fact.clock_us,
    statio_first: statioFirst,
    statio_last: statioLast,
    other_sessions: otherSessions,
    rules,
    probes,
    hba_before_sha256: sha256(state.hba.text),
    auto_before_sha256: sha256(state.auto.text),
  };
}

/**
 * The crash kills every old backend. HBA then admits only a random, password-protected snapshot
 * superuser, with autovacuum disabled in the private cluster. Every other role is rejected,
 * including when the application and observers share a login. Capture retains rules, rejected
 * real-login probes and both endpoint censuses. Release records its marker before restoring files.
 * --kind restart prepares the same HBA and role before a clean stop, and neither disables
 * autovacuum nor creates an extension; its admit (admitClients) writes restart-admission.json and
 * then releases as the failover's release does.
 */
async function runRecoveryBarrier(flags: Flags): Promise<number> {
  refuseUnknown(flags, [
    "--kind",
    "--action",
    "--state",
    "--out",
    "--database-env",
    "--app-database-env",
    "--data",
  ]);
  const kind = optional(flags, "--kind") ?? "failover";
  if (kind !== "failover" && kind !== "restart")
    throw new InputError("recovery-barrier --kind takes failover or restart");
  const action = required(flags, "--action");
  const path = required(flags, "--state");
  const out = required(flags, "--out");
  if (action === "prepare") {
    const admin = parseConninfo(secretFrom(flags, "--database-env"));
    const app = parseConninfo(secretFrom(flags, "--app-database-env"));
    const data = realpathSync(required(flags, "--data"));
    const sql = connect(admin);
    let saved: RecoveryBarrierState | undefined;
    try {
      const rows: { data: string; hba: string }[] = await sql`
        select current_setting('data_directory') as data, current_setting('hba_file') as hba`;
      if (realpathSync(rows[0]?.data ?? "") !== data)
        throw new Error("the recovery barrier's database is not the guarded run cluster");
      const hba = realpathSync(rows[0]?.hba ?? "");
      const auto = `${data}/postgresql.auto.conf`;
      if (
        !hba.startsWith(`${data}/`) ||
        (existsSync(auto) && !realpathSync(auto).startsWith(`${data}/`))
      )
        throw new Error("the recovery barrier refuses auth/config files outside its own cluster");
      const user = `st_snapshot_${crypto.randomUUID().replaceAll("-", "")}`;
      const password = crypto.randomUUID() + crypto.randomUUID();
      const rules = `local all ${user} scram-sha-256\nhost all ${user} 0.0.0.0/0 scram-sha-256\nhost all ${user} ::0/0 scram-sha-256\nlocal all all reject\nhost all all 0.0.0.0/0 reject\nhost all all ::0/0 reject\n`;
      saved = {
        data,
        hba: { path: hba, text: readFileSync(hba, "utf8") },
        auto: { path: auto, text: readIfPresent(auto) ?? "", existed: existsSync(auto) },
        rules,
        admin,
        app,
        snapshot: { ...admin, user, password },
      };
      writeFileSync(path, canonical(saved), { mode: 0o600, flag: "wx" });
      await sql.unsafe(
        `create role ${user} login superuser password '${postgresScramVerifier(password)}'`
      );
      if (kind === "failover") {
        await sql.unsafe("alter system set autovacuum = off");
        // Expose the existing observation module in this private DB so one exclusive backend
        // reads both counters and buffers; no production extension or setting is changed.
        await sql.unsafe("create extension if not exists pg_stat_statements");
      }
      writeFileSync(hba, rules);
    } catch (error) {
      if (saved !== undefined) {
        restoreRecoveryFiles(saved);
        await sql.unsafe(`drop role if exists ${saved.snapshot.user}`).catch(() => undefined);
      }
      throw error;
    } finally {
      await sql.close();
    }
    return 0;
  }
  if (kind === "failover" && !["snapshot", "release", "restore"].includes(action))
    throw new InputError("recovery-barrier --action takes prepare, snapshot, release or restore");
  if (kind === "restart" && !["admit", "restore"].includes(action))
    throw new InputError(
      "recovery-barrier --kind restart --action takes prepare, admit or restore"
    );
  const state = readJSON<RecoveryBarrierState>(path);
  if (action === "restore") restoreRecoveryFiles(state);
  const releases = action === "release" || action === "admit";
  const sql = connect(state.snapshot);
  try {
    if (action === "snapshot") {
      if (readFileSync(state.hba.path, "utf8") !== state.rules)
        throw new Error("the exclusive recovery HBA changed before the snapshot");
      const facts: {
        pid: number;
        backend_start_us: number;
        ready_us: number;
        postmaster_start_us: number;
        recovery: boolean;
        autovacuum: string;
        autoprewarm: string | null;
      }[] = await sql`
        select pg_backend_pid() as pid,
          (extract(epoch from backend_start) * 1000000)::float8 as backend_start_us,
          (extract(epoch from clock_timestamp()) * 1000000)::float8 as ready_us,
          (extract(epoch from pg_postmaster_start_time()) * 1000000)::float8 as postmaster_start_us,
          pg_is_in_recovery() as recovery, current_setting('autovacuum') as autovacuum,
          current_setting('pg_prewarm.autoprewarm', true) as autoprewarm
        from pg_stat_activity where pid = pg_backend_pid()`;
      const fact = facts[0];
      if (fact === undefined || fact.recovery || fact.autovacuum !== "off")
        throw new Error("recovery is incomplete or autovacuum is not excluded");
      const before = await barrierCensus(sql);
      const rules = await barrierRules(sql);
      const probes = await barrierProbes(state);
      // The actual first counters precede priming and every admitted application session.
      // Keep a missing entry missing in the record; only the analysis's v21 rule may admit
      // zero counters for it. As st_statements does, record the extension's state and the server's
      // clock just before this read began (read_us), so that rule can check the entry's age and
      // rule out an eviction, reset or restart.
      const statementsStarted = nowMicros();
      const readClock: { read_us: string }[] = await sql`
        select (extract(epoch from clock_timestamp()) * 1000000)::bigint::text as read_us`;
      const readUs = readClock[0]?.read_us;
      if (readUs === undefined) throw new Error("the server answered no clock before the read");
      const statements = await sql`
        select queryid::text as queryid, userid::text as userid, dbid::text as dbid,
          toplevel, stats_since::text as stats_since, calls::float8 as calls, total_exec_time, max_exec_time,
          mean_exec_time, rows::float8 as rows, shared_blks_hit::float8 as shared_blks_hit,
          shared_blks_read::float8 as shared_blks_read, shared_blk_read_time,
          case when query ~* '^[[:space:]]*(create|alter)[[:space:]]+role[[:space:]]'
            then regexp_replace(query, $$password '[^']*'$$, $$password '<redacted>'$$, 'i')
            else query end as query
        from pg_stat_statements
        where dbid = (select oid from pg_database where datname = current_database())
        order by total_exec_time desc`;
      const extension: { state: string }[] = await sql`
        select json_build_object('read_us', ${readUs}::bigint,
          'pg_stat_statements_max', current_setting('pg_stat_statements.max')::int,
          'pg_stat_statements_save', current_setting('pg_stat_statements.save')::bool,
          'dealloc', dealloc, 'stats_reset_us', (extract(epoch from stats_reset) * 1000000)::bigint,
          'postmaster_start_us', (extract(epoch from pg_postmaster_start_time()) * 1000000)::bigint)::text as state
        from pg_stat_statements_info`;
      const statementsCompleted = nowMicros();
      const extensionState = extension[0]?.state;
      if (extensionState === undefined) throw new Error("pg_stat_statements_info answered no row");
      const runDir = out.slice(0, out.lastIndexOf("/"));
      writeFileSync(`${runDir}/statements-measured-start.json`, canonical(statements));
      writeFileSync(`${runDir}/statements-measured-start-info.json`, `${extensionState}\n`);
      const started = nowMicros();
      const relations: { relations: RecoverySnapshot["relations"] }[] = await sql`
        with targets as (
          select c.oid, c.relname, c.relam, c.reloptions, c.relname as source_table
          from pg_class c where c.oid in ('embeddings'::regclass, 'document_search'::regclass)
          union all
          select c.oid, c.relname, c.relam, c.reloptions, t.relname
          from pg_index i join pg_class c on c.oid = i.indexrelid
          join pg_class t on t.oid = i.indrelid
          where i.indrelid in ('embeddings'::regclass, 'document_search'::regclass)
        ), buffers as materialized (
          select * from pg_buffercache where reldatabase =
            (select oid from pg_database where datname = current_database())
        )
        select json_agg(json_build_object(
          'relation', t.relname, 'oid', t.oid::text,
          'filenode', pg_relation_filenode(t.oid)::text, 'table', t.source_table,
          'method', a.amname, 'options', t.reloptions, 'bytes', pg_relation_size(t.oid),
          'blocks', (select coalesce(json_agg(json_build_object(
            'block', b.relblocknumber, 'fork', b.relforknumber, 'dirty', b.isdirty,
            'usage_count', b.usagecount) order by b.relforknumber, b.relblocknumber), '[]')
            from buffers b where b.relfilenode = pg_relation_filenode(t.oid))
        ) order by t.relname) as relations
        from targets t left join pg_am a on a.oid = t.relam`;
      const after = await barrierCensus(sql);
      const snapshot: RecoverySnapshot = {
        schema: "short-transactions/recovery-snapshot/v1",
        data_directory: state.data,
        snapshot_role: state.snapshot.user,
        snapshot_pid: fact.pid,
        snapshot_backend_start_us: fact.backend_start_us,
        recovery_ready_us: fact.ready_us,
        snapshot_started_us: started,
        snapshot_completed_us: nowMicros(),
        recovery_in_progress: fact.recovery,
        autovacuum: fact.autovacuum,
        autoprewarm: fact.autoprewarm,
        rules,
        probes,
        hba_before_sha256: sha256(state.hba.text),
        auto_before_sha256: sha256(state.auto.text),
        other_sessions_before: before,
        other_sessions_after: after,
        relations: relations[0]?.relations ?? [],
        prewarms: [],
        postmaster_start_us: fact.postmaster_start_us,
        statements_started_us: statementsStarted,
        statements_completed_us: statementsCompleted,
      };
      for (const relation of snapshot.relations) relation.buffers = relation.blocks.length;
      writeFileSync(out, canonical(snapshot));
      if (before.length > 0 || after.length > 0 || probes.some((probe) => !probe.blocked))
        throw new Error("the recovery barrier did not exclude every other database session");
      return 0;
    }
    if (action === "admit") writeFileSync(out, canonical(await admitClients(sql, state)));
    if (releases) {
      const record = readJSON<RecoverySnapshot | RestartAdmission>(out);
      record.client_release_us = nowMicros();
      writeFileSync(out, canonical(record));
      restoreRecoveryFiles(state);
    }
    const reloadRequestedUs = nowMicros();
    await sql`select pg_reload_conf()`;
    const loadedBy = performance.now() + 10_000;
    while (true) {
      const loaded: { loaded: boolean }[] = await sql`
        select pg_conf_load_time() >= to_timestamp(${reloadRequestedUs / 1_000_000}) as loaded`;
      if (loaded[0]?.loaded) break;
      if (performance.now() >= loadedBy)
        throw new Error("the restored recovery configuration was not reloaded");
      await Bun.sleep(50);
    }
  } catch (error) {
    if (action !== "restore") throw error;
    if (existsSync(`${state.data}/postmaster.pid`)) throw error;
  } finally {
    await sql.close();
  }
  const admin = connect(state.admin);
  try {
    await admin.unsafe(`drop role if exists ${state.snapshot.user}`);
    if (releases) {
      const record = readJSON<RecoverySnapshot | RestartAdmission>(out);
      record.release_verified_us = nowMicros();
      record.hba_restored_sha256 = sha256(readFileSync(state.hba.path, "utf8"));
      record.auto_restored_sha256 = sha256(readIfPresent(state.auto.path) ?? "");
      writeFileSync(out, canonical(record));
    }
    unlinkSync(path);
  } finally {
    await admin.close();
  }
  return 0;
}

// --- prime ----------------------------------------------------------------------------------------

/**
 * runPrime makes the embedding commit's pg_stat_statements entry stand in a cold case's baseline
 * read without an embedding write: it runs the statement once, as the application role the
 * database environment variable names (Dispatch's), with every parameter NULL, so unnest yields no
 * row, no row is updated and no HNSW insert runs. Planning can read index metadata.
 * pg_stat_statements keeps a
 * statement's text with its constants turned into parameters numbered after its own, and a
 * parameter where Dispatch wrote a constant is another queryid. So it prepares the text to learn
 * every parameter's type, then tries each cutoff from none down, the parameters from the cutoff on
 * written back as typed NULL constants, and asks EXPLAIN (VERBOSE), which runs nothing, for each
 * form's Query Identifier: it executes only the form whose identifier is the entry's in --statements
 * (the read before the stop), the regular embedding commit's entry with the most calls. prime.json
 * records what it tried. Exit 1 where no form takes the entry's queryid, or the read holds none.
 */
async function runPrime(flags: Flags): Promise<number> {
  refuseUnknown(flags, ["--database-env", "--statements", "--out"]);
  const conninfo = parseConninfo(secretFrom(flags, "--database-env"));
  const out = required(flags, "--out");
  const rows = topLevelCommitRows(readStatements(required(flags, "--statements"))) ?? [];
  const entry = [...rows].sort((a, b) => b.calls - a.calls)[0];
  const tried: string[] = [];
  const record: Record<string, unknown> = {
    primed: false,
    queryid: entry?.queryid ?? null,
    cutoff: null,
    tried,
  };
  if (entry === undefined) {
    writeFileSync(
      out,
      canonical({ ...record, reason: "the read before the stop holds no embedding commit" })
    );
    return 1;
  }
  const sql = connect(conninfo);
  try {
    await sql`select set_config('application_name', 'short-transactions-prime', false)`;
    await sql.unsafe(`prepare st_types as ${entry.query}`);
    const typed: { types: string[] | null }[] = await sql.unsafe(
      "select parameter_types::text[] as types from pg_prepared_statements where name = 'st_types'"
    );
    await sql.unsafe("deallocate st_types");
    const types = typed[0]?.types ?? [];
    for (let cutoff = types.length + 1; cutoff >= 1 && record.primed !== true; cutoff--) {
      const text = entry.query.replace(/\$(\d+)\b/g, (whole, digits: string) => {
        const n = Number(digits);
        return n >= cutoff && types[n - 1] !== undefined ? `NULL::${types[n - 1]}` : whole;
      });
      const call =
        cutoff > 1
          ? `execute st_try(${Array.from({ length: cutoff - 1 }, () => "NULL").join(", ")})`
          : "execute st_try";
      try {
        await sql.unsafe(`prepare st_try as ${text}`);
        const plan: Record<string, unknown>[] = await sql.unsafe(
          `explain (verbose, costs off) ${call}`
        );
        const id = plan
          .map((line) => /Query Identifier: (-?\d+)/.exec(String(line["QUERY PLAN"] ?? ""))?.[1])
          .find((found) => found !== undefined);
        tried.push(`${cutoff}: ${id ?? "no identifier"}`);
        if (id === String(entry.queryid)) {
          await sql.unsafe(call);
          record.primed = true;
          record.cutoff = cutoff;
        }
      } catch (error) {
        tried.push(`${cutoff}: ${messageOf(error)}`);
      } finally {
        await sql.unsafe("deallocate all").catch(() => undefined);
      }
    }
  } catch (error) {
    record.reason = messageOf(error);
  } finally {
    await sql.close();
  }
  if (record.primed !== true)
    record.reason ??= "no form of the statement takes the entry's queryid";
  writeFileSync(out, canonical(record));
  return record.primed === true ? 0 : 1;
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
 * measured boot, or the measured window, whose first inputs.duration_s are the load span. The two
 * send the same kinds at the same rates and concurrency.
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
    "--until",
    "--ready",
    "--setup-stop",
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
  // A measured load given --until runs its length, the load span, and then on, at the same rates,
  // until that file exists: the lock-wait phase runs inside it after the load span and makes the
  // file once its last site has ended, so every lock wait is driven under the load
  // (short-transactions.sh st_drive_window).
  const until = optional(flags, "--until");
  if (until !== undefined && phase !== "measured")
    throw new InputError("--until is the measured load's");
  const setupStop = optional(flags, "--setup-stop");
  if (setupStop !== undefined && phase !== "measured")
    throw new InputError(
      "--setup-stop is only for a pre-crash setup load, never the validation phase"
    );
  // --ready gets the load's start, once it is about to send, for a caller that starts work inside it.
  const ready = optional(flags, "--ready");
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
  const personKinds: Kind[] = ["coverage", "inbox", "inbox-read", "inbox-dismiss"];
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
        credential: person,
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
  if (ready !== undefined) writeFileSync(ready, `${startUs}\n`);
  const durationMs = lengthS * 1000;
  const inFlight: Promise<void>[] = [];
  const scheduled: Partial<Record<Kind, number>> = {};
  const lanes = KINDS.filter((kind) => inputs.rates[kind] > 0).map(async (kind) => {
    const intervalMs = 1000 / inputs.rates[kind];
    let count = 0;
    for (
      let index = 0;
      (index * intervalMs < durationMs || (until !== undefined && !existsSync(until))) &&
      (setupStop === undefined || !existsSync(setupStop));
      index++
    ) {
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
      until: until ?? null,
      load_start_us: startUs,
      last_scheduled_us: lastScheduledUs,
      load_end_us: endUs,
      setup_only: setupStop !== undefined,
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
 *   holder's;
 * - counts: the search coverage counts' one lock (embedqueue.countsLock), which the counts loop's
 *   fold takes, under a 1 s lock_timeout at the base and a 1 s hold at the head;
 * - registry: the server process registry's lock (processes.registryLock, "DPROCREG"), which each
 *   heartbeat takes under the beat's 2 s deadline;
 * - search-items: the search items' lock (store's lockSearchItemsQuery), which each batch of the
 *   search items worker takes;
 * - repo-rename: the repository rename pass's lock ("RNAM", store.repoRenameLockNamespace, and 0),
 *   which each line of a boot's pass takes under a 5 s lock_timeout;
 * - deploy-program: the lock of one program's deploys of a repository, hashtextextended of
 *   `deploy:<repo>:<program>` (delivery.lockDeployProgram), its key that whole text;
 * - session-groups: the delivery session groups' lock (delivery.lockSessionGroups), the first
 *   lock of each group write;
 * - lens-kind: the lock of one lens kind's id, the hashtext of `lens-kind:<id>`
 *   (graphstore.LensKindKey), which `envoy-dispatch lens-kind-add` takes;
 * - priority-rank: the priorities' one rank allocation lock, the hashtext of `priority-rank`
 *   (prioritystore.lockRankAllocation, the head's RankAllocationKey), which a priority's create
 *   and its move take;
 * - session-owners: the sessions of one person, the hashtext of `dispatch-session-owner` and of
 *   the person's login (store.SessionOwnerLock), which a project's transfer takes for the owner
 *   it takes the project from (store.RecordReachedProjects, the head's sessionOwnerKey);
 * - claim: an older claim of one delivery's effect, an uncommitted `insert into
 *   applied_deliveries (delivery_id, effect)` in a transaction of the holder's, as a delivery in
 *   flight on another process holds it: a redelivery's claim of the same effect waits for that
 *   transaction (its transactionid), inside its own effect's transaction at the base and in the
 *   rollback-only probes after a 1 ms try at the head (delivery.claimEffect, waitForClaim). The
 *   holder rolls back, so the redelivery's effect is written;
 * - queue: a document's conditional edit queue lock, "QUEU" and the hashtext of the document's id
 *   (docs.conditionalEditQueueKey), which a conditional edit's admission takes;
 * - copy: a project's copy lock, "COPY" and the hashtext of the project's key
 *   (docs.ProjectCopiesKey), which the close of a block ask on a project's document takes;
 * - spec-terms: the lock of a root's list of terms, the hashtext of `spec-terms:<root>`
 *   (api.specTermsKey), which a person's approval of a covered document and the carry of an
 *   approval to a new version take, on a server with DISPATCH_SPEC_ROOTS.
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
  | "cursor"
  | "counts"
  | "registry"
  | "search-items"
  | "repo-rename"
  | "deploy-program"
  | "session-groups"
  | "lens-kind"
  | "priority-rank"
  | "session-owners"
  | "claim"
  | "change-log"
  | "queue"
  | "copy"
  | "spec-terms"
  | "observations"
  | "legion-position"
  | "legion-setting"
  | "head-link-read"
  | "merge-window";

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

/**
 * A duty lease's session lock: the lease namespace ("LOOP", duty.leaseNamespace) and the hashtext
 * of the lease's name, the same in the baseline build, 605c67fb; and the block-index tick's lease
 * name (docs.BlockIndexLease).
 */
const DUTY_LEASE_NAMESPACE = 0x4c4f4f50;
const BLOCK_INDEX_LEASE = "block-index";

/**
 * The process registry's lock ("DPROCREG", processes.registryLock) and the repository rename
 * pass's first key ("RNAM", store.repoRenameLockNamespace), the same in the baseline build,
 * 605c67fb.
 */
const REGISTRY_LOCK = "4922524893101311303";
const REPO_RENAME_NAMESPACE = 0x524e414d;

/**
 * A conditional edit's admission's lock namespace ("QUEU", docs.conditionalEditQueueLockNamespace,
 * its second key the hashtext of the document's id) and a project's copy lock namespace ("COPY",
 * docs.copiedAsksLockNamespace, its second key the hashtext of the project's key), the same in
 * the baseline build, 605c67fb.
 */
const CONDITIONAL_EDIT_QUEUE_NAMESPACE = 0x51554555;
const COPY_LOCK_NAMESPACE = 0x434f5059;

/**
 * An installation's check-write budget lock namespace ("MWRT", mergewindow.postBudgetLockClass,
 * its second key the hashtext of the installation's scope), the same in the baseline build,
 * 605c67fb.
 */
const POST_BUDGET_NAMESPACE = 0x4d575254;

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
const HOLDS: Record<Exclude<LockKind, "cursor" | "claim" | RowLockKind>, HoldStatements> = {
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
  counts: advisoryHold("hashtext('search-coverage-counts')", false),
  registry: advisoryHold(`${REGISTRY_LOCK}::bigint`, false),
  "search-items": advisoryHold("hashtext('dispatch-search-items'), 0", false),
  "repo-rename": advisoryHold(`${REPO_RENAME_NAMESPACE}, 0`, false),
  "deploy-program": advisoryHold("hashtextextended($1::text, 0)", true),
  "session-groups": advisoryHold("hashtext('delivery-session-groups')", false),
  "lens-kind": advisoryHold("hashtext('lens-kind:' || $1::text)", true),
  "priority-rank": advisoryHold("hashtext('priority-rank')", false),
  "session-owners": advisoryHold("hashtext('dispatch-session-owner'), hashtext($1::text)", true),
  "change-log": advisoryHold("6900, 0", false),
  queue: advisoryHold(`${CONDITIONAL_EDIT_QUEUE_NAMESPACE}, hashtext($1::text)`, true),
  copy: advisoryHold(`${COPY_LOCK_NAMESPACE}, hashtext($1::text)`, true),
  "spec-terms": advisoryHold("hashtext('spec-terms:' || $1::text)", true),
  // The Legion observations' lock (legion.ObservationsLockKey, 6901, and 0), the same in the
  // baseline build, 605c67fb.
  observations: advisoryHold("6901, 0", false),
  // A pull request's head link read lock (delivery.headLinkReadKey): the hashtextextended of
  // `pull-request-link-read:<repo>#<number>`, the repository lowercased, the same in the baseline
  // build, 605c67fb.
  "head-link-read": advisoryHold("hashtextextended($1::text, 0)", true),
  "merge-window": advisoryHold(`${POST_BUDGET_NAMESPACE}, hashtext($1::text)`, true),
};

/**
 * The row locks a holder takes in a transaction of its own, as another writer of the row holds
 * it: a Legion project's cursor row (legion_event_cursors), which every write of the project's
 * position locks, and its setting row (legion_settings), which a write of the setting locks, each
 * keyed by the project. The head's writers take them without waiting and wait for them outside
 * their transaction (legion's lockPosition, writeSetting, awaitPosition); the base's wait for them
 * inside it (readPosition, writeSetting at 605c67fb).
 */
type RowLockKind = "legion-position" | "legion-setting";
const ROW_HOLDS: Record<RowLockKind, { table: string }> = {
  "legion-position": { table: "legion_event_cursors" },
  "legion-setting": { table: "legion_settings" },
};

function isRowLock(lock: LockKind): lock is RowLockKind {
  return lock in ROW_HOLDS;
}

/** The cursor's row lock, as pg_stat_statements holds the statement that takes it (an ARE). */
const CURSOR_LOCK_STATEMENT = "from\\s+suggestion_outcome_cursor\\s+for\\s+(no\\s+key\\s+)?update";

/**
 * The statement a head pass runs only when its take found the cursor row held (judgeSuggestionPage
 * reads whether the row stands at all, then ends its pass), as pg_stat_statements holds it.
 */
const CURSOR_HELD_STATEMENT =
  "select\\s+exists\\s*\\(\\s*select\\s+from\\s+suggestion_outcome_cursor\\s*\\)";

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
 * SiteRequest is the real request that reaches a site: sent as the agent, as the person, or as
 * the reader, a person of the drive's own whose setup signed them in (c.o.readerCookie), or, with
 * the method BOOT, a second boot of the server under test on the run's database, with env added to
 * the harness's own settings (bootServer), whose answer is its listening.
 */
interface SiteRequest {
  method: string;
  path: string;
  as: "agent" | "person" | "reader";
  body?: unknown;
  env?: Record<string, string>;
  /** A COMMAND's arguments after its name (runCommand). */
  args?: string[];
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
  | "reader-comment"
  | "ask"
  | "snoozed-ask"
  | "message"
  | "lens"
  | "pre-mortem"
  | "document"
  | "verification"
  | "production-check"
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
  | "windowed-comment"
  | "owed-comment-windows"
  | "due-edit-notice"
  | "excerpt-document"
  | "owed-excerpt"
  | "untupled-ask-opened"
  | "owed-document-windows"
  | "quiet-owner"
  | "stale-excerpt"
  | "unmarked-ask"
  | "flip-gated-steps"
  | "fresh-unnoded-comment"
  | "comment-event-pending"
  | "unloadable-history"
  | "empty-document"
  | "cursor-suggestion"
  | "closed-issue"
  | "open-ask-on-closed-issue"
  | "ask-open-after-close"
  | "settled-documents"
  | "orphaned-document-node"
  | "stale-lens"
  | "nodeless-document"
  | "unmarked-comment"
  | "anchored-comment"
  | "unpinned-anchor"
  | "restore-project"
  | "restore-decisions-document"
  | "decisions-role"
  | "restore-gate"
  | "staged-coverage-delta"
  | "rename-pair"
  | "project-owner-target"
  | "session-group"
  | "lens-kind-id"
  | "priorities"
  | "project-document"
  | "document-token"
  | "project-block-ask"
  | "spec-tree"
  | "approved-spec"
  | "intake-pull-request"
  | "intake-shipped"
  | "intake-run"
  | "published-controller"
  | "change-log-free-write"
  | "legion-project"
  | "legion-setting"
  | "legion-state-event"
  | "carry-ask"
  | "window-link-read"
  | "window-approved-pull";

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
  /**
   * What brings the work to the held lock: the request itself (the default), a later pass of a
   * loop, a second boot of the server, or a second boot's census ("census"): the first
   * block-index tick's object pass, orphan sweep and stale lens sweep, or the graph store
   * backfill command, each of which reads the fixture's every row of its kind before its lock.
   */
  reach?: "request" | "pass" | "boot" | "census";
  eventual?: boolean;
  /** Read a transient write's proof before the enclosing HTTP operation finishes. */
  proofBeforeAnswer?: boolean;
  /**
   * The server the request goes to: the auxiliary server (AuxServer), or the phase's intake
   * server (IntakeServer), whose throwaway GitHub App answers a delivery write's GitHub reads.
   */
  on?: "aux" | "intake" | "spec";
  gate?: SiteGate;
  nats?: boolean;
  /** Restrict the reach witness when another process can wait on this room for settlement. */
  waitingApplication?: string;
  /** A server-owned wait bound can make refusal, not a write, the driven outcome. */
  expectedAnswer?: ExpectedAnswer;
  /** A site whose drive past 5 s ends in its own refusal: its second drive, which succeeds. */
  contention?: SiteContention;
  /** The proof of the contention drive, where its succeeding call writes what the refusal did not. */
  contentionProof?: (c: SiteContext, answer: unknown) => SiteProof;
  /** The setup of the contention drive, where its succeeding call needs another precondition. */
  contentionSetup?: SetupName[];
  /** A wait the base bounds by a lock_timeout or a client deadline (v8's one exception). */
  baseBound?: BaseBound;
  /**
   * A claim site's effect (lock "claim"): the applied_deliveries effect the holder claims for the
   * site's delivery (c.o.delivery) before the delivery is published, and the server's claim of
   * which, committed with the effect's write, is the call's protected write.
   */
  claim?: (c: SiteContext) => string;
  /**
   * The table a read-only site's protected SELECT reads. Unless the waiting transaction already
   * holds its relation lock, the holder traps the SELECT with ACCESS EXCLUSIVE across release.
   * A preheld relation lock instead needs the same backend's SELECT and unchanged transaction
   * start after release, followed through the transaction's end (followReadTransaction).
   */
  readWitness?: string;
}

interface ExpectedAnswer {
  status: number;
  wait_ms: number;
  reason: string;
}

/**
 * SiteContention is the second drive of a site whose drive with a holder past 5 s ends in its own
 * refusal or give-up: the holder lets go release_after_ms after the waiting request is seen,
 * which stands before deadline_ms, the site's own bound on its wait, so the waiting call goes on
 * and its protected writes commit (driveSite "contention").
 */
interface SiteContention {
  release_after_ms: number;
  deadline_ms: number;
  reason: string;
}

/**
 * BaseBound is a wait the pull request's lock audit adds that the base bounds itself, so no
 * baseline drive can hold one of its transactions past 5 s: its bound and what sets it. Its
 * baseline control is the contention drive's same virtualtransaction on the waiting request and
 * on the same call's protected writes, in place of a transaction over 5 s.
 */
interface BaseBound {
  bound_ms: number;
  bound: string;
}

/** SiteGate is the call a site's gate holds: a listener call by method and path, or a model call. */
type SiteGate =
  | { door: "listener"; method: string; path: (c: SiteContext) => string }
  | { door: "model"; reply: "rewrite" | "failure" }
  | {
      door: "document";
      point: "after-commit" | "after-first-append";
      artifact: (c: SiteContext) => string;
    };

/**
 * UndrivenSite is a moved wait no drive of the recipe executes yet, with the reason; lock names
 * the lock it waits for, as the plan's lock kinds do where the recipe holds one, else in words.
 */
interface UndrivenSite {
  id: string;
  site: string;
  lock: string;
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
 * The delivery intake the claim sites reach: the repository the loopback GitHub serves, as owner
 * and name, the delivery settings' deploy and pull-request-check workflows and production job,
 * the population's one author, and the application name of the intake server's backends, which
 * the claim sites' reach witness names. The deploy workflow's file is one subject segment, its
 * dot made an underscore as the publisher makes it (contracts.SanitizeSubjectSegment).
 */
const INTAKE_OWNER = "short-transactions";
const INTAKE_NAME = "intake";
const INTAKE_REPO = `${INTAKE_OWNER}/${INTAKE_NAME}`;
const INTAKE_DEPLOY_WORKFLOW = ".github/workflows/deploy.yml";
const INTAKE_DEPLOY_SEGMENT = "deploy_yml";
const INTAKE_PR_CHECKS_WORKFLOW = ".github/workflows/pr-checks.yml";
const INTAKE_RELEASE_JOB = "lock-wait-release / lock-wait-release";
const INTAKE_AUTHOR = "octocat";
const INTAKE_APPLICATION = "short-transactions-intake";

/**
 * The merge window's boot (park-link-reads): its application name, the head commit of
 * INTAKE_REPO's default branch the loopback GitHub answers, and the conflict worker it is told of,
 * a host with nothing there, which the window's evaluator asks nothing of before a base is read.
 */
const WINDOW_APPLICATION = "short-transactions-window";
const INTAKE_BASE_SHA = "5ca1ab1e5ca1ab1e5ca1ab1e5ca1ab1e5ca1ab1e";
const WINDOW_WORKER_URL = "http://127.0.0.1:9";

/**
 * The scope of the loopback GitHub App's installation (githubapp.InstallationScope of its id, 7),
 * the key of its check-write budget (mergewindow.postBudgetKey).
 */
const INTAKE_INSTALLATION_SCOPE = "installation:7";

/**
 * SITES is the lock-wait phase's table: every wait the head moves out of its transaction that the
 * recipe reaches, in the order the phase drives them. The keys are the baseline build's
 * (605c67fb), each a key its in-transaction statement waits on. An issue's sites run on an issue
 * of their own, which the setup makes.
 */
export const SITES: Site[] = [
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
    // The new issue's own settlement settled first, so the create alone waits on its owner.
    setup: ["external-issue", "settled-documents"],
    request: (c) => ({
      method: "POST",
      path: "/api/v1/issues",
      as: "agent",
      body: withActor(c, {
        project: c.project,
        title: "Imported again behind a held issue lock",
        external: c.o.external,
      }),
    }),
    proof: (c, answer) => ({
      what: "the answer names the issue that already links the external issue",
      answered: stringMember(answer, "key") === c.o.key,
    }),
    // Its protected operation under the owner is a read of the existing issue, no write.
    readWitness: "issues",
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
    site: "api.invokeLensFrom (POST /api/v1/issues/{key}/lenses)",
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
    setup: ["issue", "unloadable-history"],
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
  // A person's approval of a covered spec under a root of The Spec, which judges it against the
  // root's list of terms (api.recordReviewAttempt, lockSpecTerms under withSpecTermsTry).
  {
    id: "spec-terms-approval",
    site: "api.lockSpecTerms, a person's approval of a covered spec (POST /api/v1/artifacts/{id}/reviews; api/spec_terms.go: the try under withSpecTermsTry, then waitForSpecTerms before BeginHolding's transaction at 76b8381d; the lock taken inside the review's transaction at 605c67fb), on a server with DISPATCH_SPEC_ROOTS",
    lock: "spec-terms",
    key: (c) => c.o.root ?? "",
    setup: ["spec-tree"],
    on: "spec",
    request: (c) => ({
      method: "POST",
      path: `/api/v1/artifacts/${c.o.doc}/reviews`,
      as: "person",
      body: { state: "approved" },
    }),
    proof: (c) =>
      rowProof(
        "the person's approval of the covered spec",
        "select 1 from artifact_reviews where artifact_id = $1::uuid and state = 'approved'",
        [c.o.doc ?? ""]
      ),
  },
  // The carry of an approval to the new version an upload of the approved text makes, which
  // judges it against the root's list of terms (api.retryingSpecTerms, carryHold).
  {
    id: "spec-terms-form-carries",
    site: "api.retryingSpecTerms' carry of an approval, an upload of the approved spec's text (POST /api/v1/issues/{key}/artifacts; api/spec_terms.go tryCarryHold, then waitForSpecTerms outside the transaction at 76b8381d; the lock taken inside the upload's transaction at 605c67fb), on a server with DISPATCH_SPEC_ROOTS",
    lock: "spec-terms",
    key: (c) => c.o.root ?? "",
    setup: ["spec-tree", "approved-spec", "document-token"],
    on: "spec",
    request: (c) => ({
      method: "POST",
      path: `/api/v1/issues/${c.o.key}/artifacts`,
      as: "agent",
      body: withActor(c, {
        name: "spec.md",
        content: SPEC_TREE_TEXT,
        precondition: { document: c.o.docToken ?? "" },
      }),
    }),
    proof: (c) =>
      rowProof(
        "the approval carried to the upload's new version",
        "select 1 from artifact_reviews where artifact_id = $1::uuid and state = 'approved' and version > 1",
        [c.o.doc ?? ""]
      ),
  },
  // The settlement that a person's answer of a block ask on an approved covered spec arms, which
  // writes the answer's version and carries the approval to it, judged against the root's list of
  // terms (docs.settlementHold, tryCarry, waitForCarryHold; the carry's form gate).
  {
    id: "settlement-carry",
    site: "docs.Service's settlement carry of an approval, the settlement a person's answer of a block ask on an approved covered spec arms (POST /api/v1/asks/{id}/answer; docs/settlement.go: settlementHold holds the lock of the list of terms last before BeginHolding's transaction, tryCarry tries it and claimRoom's waitForCarryHold waits for it outside any transaction at 76b8381d; the carry's form gate takes it inside the settlement's transaction at 605c67fb), on a server with DISPATCH_SPEC_ROOTS",
    lock: "spec-terms",
    key: (c) => c.o.root ?? "",
    setup: ["spec-tree", "approved-spec", "carry-ask"],
    on: "spec",
    send: "first",
    eventual: true,
    request: (c) => ({
      method: "POST",
      path: `/api/v1/asks/${c.o.ask}/answer`,
      as: "person",
      body: { selected: [SPEC_ASK_OPTION], expected_edited_at: null },
    }),
    proof: (c) =>
      rowProof(
        "the approval carried to the version the answer's settlement wrote",
        "select 1 from artifact_reviews where artifact_id = $1::uuid and state = 'approved' and version > $2::int",
        [c.o.doc ?? "", c.o.approvedVersion ?? "0"]
      ),
  },
  // A conditional edit's admission into its document's queue (docs.admitConditionalEdit): an edit
  // with a document precondition, the token the document's text answered.
  {
    id: "edit-queue",
    site: "docs.Service.admitConditionalEdit, a conditional edit's admission (POST /api/v1/artifacts/{id}/edits with a precondition; docs/conditional_edit_queue.go:193, the queue lock held before BeginHolding's transaction at 76b8381d; taken inside the admission's transaction, :163-168 at 605c67fb)",
    lock: "queue",
    key: (c) => c.o.doc ?? "",
    setup: ["issue", "settled-documents", "document-token"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/artifacts/${c.o.doc}/edits`,
      as: "agent",
      body: {
        ops: [{ op: "replace", find: revisionToken(0), with: revisionToken(1) }],
        summary: "A conditional edit queued behind a held queue lock.",
        actor: actor(c.session),
        precondition: { document: c.o.docToken ?? "" },
      },
    }),
    proof: wrote("agent"),
  },
  // The close of a block ask on a project's document, which settles the ask's copies under the
  // project's copy lock (api.beginAskClosing, docs.SettleCopiesOf).
  {
    id: "copy-carry",
    site: "api.beginAskClosing's copy lock, the resolve of a block ask on a project's document (POST /api/v1/asks/{id}/resolve; api/owner.go:301 holds docs.ProjectCopiesKey before the transaction at 76b8381d; docs.SettleCopiesOf takes it inside it, docs/copied_asks.go:548 at 605c67fb)",
    lock: "copy",
    key: (c) => c.project,
    setup: ["project-block-ask"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/asks/${c.o.ask}/resolve`,
      as: "agent",
      body: withActor(c, { kind: "resolved", reason: "Resolved behind a held copy lock." }),
    }),
    proof: (c) =>
      rowProof(
        "the project document's block ask resolved",
        "select 1 from asks where id = $1::uuid and state = 'resolved'",
        [c.o.ask ?? ""]
      ),
  },
  // The same close, which writes the ask's state into its block through a live write of the
  // block's document under that document's room lock (api.beginAskClosing,
  // docs.KeepAskBlockInStep).
  {
    id: "block-close-room",
    site: "api.beginAskClosing's document room, the resolve of a block ask on a project's document (POST /api/v1/asks/{id}/resolve; api/owner.go holds the block's document's docs.LiveWriteReservation, its flush, writer slot and room, before the transaction; docs.KeepAskBlockInStep's fork read takes the room's lock inside it at 605c67fb)",
    lock: "room",
    key: (c) => c.o.projectDocument ?? "",
    setup: ["project-block-ask"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/asks/${c.o.ask}/resolve`,
      as: "agent",
      body: withActor(c, { kind: "resolved", reason: "Resolved behind a held document room." }),
    }),
    proof: (c) =>
      rowProof(
        "the project document's block ask resolved",
        "select 1 from asks where id = $1::uuid and state = 'resolved'",
        [c.o.ask ?? ""]
      ),
  },
  // A unique state envelope through the real NATS intake, after a successful whole read has
  // established the project's cursor. The event changes settings at sequence 2, so applyBatch
  // must record its observations and advance that cursor.
  {
    id: "legion-observations",
    site: "legion.applyBatch/writeObservations, a unique Legion state envelope over NATS; insertObservations tries (6901, 0), then holds it before BeginHolding at 76b8381d; QueueLockObservations takes it inside the event batch's transaction at 605c67fb",
    lock: "observations",
    key: () => "",
    setup: ["legion-project", "legion-state-event"],
    on: "intake",
    eventual: true,
    request: (c) => ({
      method: "PUBLISH",
      path: c.o.publishSubject ?? "",
      as: "agent",
      body: c.o.publishBody ?? "",
    }),
    proof: (c) =>
      rowProof(
        "the state event's unique settings observation and events read committed with cursor sequence 2",
        "select 1 from legion_observations o join legion_event_cursors c using (project) where o.project = $1 and o.field = 'settings' and o.value->>'dispatch_url' = $2 and c.last_seq = 2 and exists(select 1 from legion_reads r where r.project = o.project and r.kind = 'events' and r.ok)",
        [c.o.project ?? "", c.o.stateValue ?? ""]
      ),
  },
  // The same state event, while another session holds the project's cursor row. The initial
  // whole read has already committed, so its row wait cannot be mistaken for applyBatch's.
  {
    id: "legion-position",
    site: "legion.applyBatch/writeObservations/lockPosition, a unique Legion state envelope over NATS; the cursor row is held before publication; lockPosition tries its row then awaitPosition waits outside the batch at 76b8381d; readPosition waits inside the event batch at 605c67fb",
    lock: "legion-position",
    key: (c) => c.o.project ?? "",
    setup: ["legion-project", "legion-state-event"],
    on: "intake",
    eventual: true,
    request: (c) => ({
      method: "PUBLISH",
      path: c.o.publishSubject ?? "",
      as: "agent",
      body: c.o.publishBody ?? "",
    }),
    proof: (c) =>
      rowProof(
        "the state event's unique settings observation and events read committed with cursor sequence 2",
        "select 1 from legion_event_cursors c join legion_observations o using (project) where c.project = $1 and c.last_seq = 2 and o.field = 'settings' and o.value->>'dispatch_url' = $2 and exists(select 1 from legion_reads r where r.project = c.project and r.kind = 'events' and r.ok)",
        [c.o.project ?? "", c.o.stateValue ?? ""]
      ),
  },
  // A write of a project's Legion setting while another writer holds the setting's row
  // (legion.PutSettings, writeSettingRows, writeSetting, awaitPosition).
  {
    id: "legion-settings",
    site: "legion.writeSettingRows, a write of a project's Legion setting (PUT /api/v2/projects/{key}/legion/daemon; legion/store.go: writeSetting takes the setting's row for update nowait, then awaitPosition waits for it outside any transaction at 76b8381d; writeSetting's select for update waits inside the write's transaction at 605c67fb)",
    lock: "legion-setting",
    key: (c) => c.o.project ?? "",
    setup: ["legion-project", "legion-setting"],
    request: (c) => legionSettingWrite(c, LEGION_SETTING_MOVED),
    proof: (c) =>
      rowProof(
        "the project's setting moved to the held write's URL",
        "select 1 from legion_settings where project = $1 and state_url = $2",
        [c.o.project ?? "", LEGION_SETTING_MOVED]
      ),
  },
  // A complete pass of the merge window, which a boot with DISPATCH_MERGE_WINDOW_REPOS makes at
  // once: after the repository's queue and rules, it parks the link reads owed for pull requests
  // that have no head (delivery.WindowReconcile.parkLinkReads).
  {
    id: "park-link-reads",
    site: "delivery.WindowReconcile.parkLinkReads, a complete pass's park of the link reads owed for pull requests with no head (a boot of the server with DISPATCH_MERGE_WINDOW_REPOS naming the intake's repository, its first complete pass reading the loopback GitHub's queue and rules; delivery/window_reconcile.go:1919-1976, the head link read locks held before BeginHolding's transaction at 76b8381d; lockParkableLinkReads takes them inside the park's transaction at 605c67fb)",
    lock: "head-link-read",
    key: (c) => `pull-request-link-read:${INTAKE_REPO}#${c.o.linkRead}`,
    setup: ["window-link-read"],
    on: "intake",
    reach: "boot",
    eventual: true,
    request: (c) => ({
      method: "BOOT",
      path: "boot the merge window",
      as: "agent",
      env: parseJSON(c.o.windowEnv ?? "{}") as Record<string, string>,
    }),
    proof: (c) =>
      rowProof(
        "the owed link read parked",
        "select 1 from pull_request_link_reads where repo = lower($1) and number = $2::bigint and due_at = 'infinity'",
        [INTAKE_REPO, c.o.linkRead ?? ""]
      ),
  },
  // A check run the merge window's evaluator posts at an open pull request's head, which a boot
  // with DISPATCH_MERGE_WINDOW_REPOS judges at once: each post reserves an attempt of the
  // installation's check-write budget first (mergewindow.Evaluator.post, reservePost).
  {
    id: "merge-window-post-budget",
    site: "mergewindow.Evaluator.reservePost, the reservation of a check-write attempt before the evaluator posts a head's check run (a boot of the server with DISPATCH_MERGE_WINDOW_REPOS naming the intake's repository, whose first pass judges its open approved pull request and posts through the loopback GitHub; mergewindow/evaluator_state.go:139-184, the installation's budget lock held before BeginHolding's transaction at 76b8381d; taken inside the reservation's transaction, :119-130 at 605c67fb)",
    lock: "merge-window",
    key: () => INTAKE_INSTALLATION_SCOPE,
    setup: ["window-approved-pull"],
    on: "intake",
    reach: "boot",
    eventual: true,
    request: (c) => ({
      method: "BOOT",
      path: "boot the merge window",
      as: "agent",
      env: parseJSON(c.o.windowEnv ?? "{}") as Record<string, string>,
    }),
    proof: (c) =>
      rowProof(
        "a check-write attempt of the installation reserved after the hold",
        "select 1 from merge_window_post_attempts where installation = $1 and attempted_at >= to_timestamp($2::float8 / 1000000)",
        [INTAKE_INSTALLATION_SCOPE, c.o.heldUs ?? "0"]
      ),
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
    key: (c) => c.o.reader ?? "",
    setup: ["issue", "reader-comment"],
    request: (c) => ({
      method: "POST",
      path: "/api/v1/me/inbox/read",
      as: "reader",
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
    key: (c) => c.o.reader ?? "",
    setup: ["issue", "reader-comment"],
    request: (c) => ({
      method: "POST",
      path: "/api/v1/me/inbox/dismiss",
      as: "reader",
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
      reason:
        "The server's own 5 s room-wait bound refuses it: api/artifact_removal.go:304-337, lock_timeout at base and HoldStep.Within before BEGIN at head.",
    },
    request: (c) => ({ method: "DELETE", path: `/api/v1/artifacts/${c.o.document}`, as: "person" }),
    proof: (c) => ({
      what: "the document remains after the server's own room-wait bound refused its removal",
      sql: "select exists (select 1 from artifacts where id = $1::uuid) as ok",
      params: [c.o.document ?? ""],
    }),
    contention: {
      release_after_ms: 1000,
      deadline_ms: 5000,
      reason:
        "The holder lets go 1 s after the removal is seen waiting, inside its 5 s room-wait bound, so the removal goes on and deletes the document.",
    },
    // Only a document holding one empty version may be removed (api.artifactIsUntouched), so the
    // drive whose removal goes on removes one made by its title alone.
    contentionSetup: ["issue", "empty-document"],
    contentionProof: (c) => ({
      what: "the document is gone after the holder let go inside the room-wait bound",
      sql: "select not exists (select 1 from artifacts where id = $1::uuid) as ok",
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
      body.set(
        "file",
        new Blob(["A conversation file uploaded behind its lock.\n"], {
          type: "application/octet-stream",
        }),
        "lock-wait.txt"
      );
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
    // A controller the project's daemon published, staged: only the daemon's own broker
    // credential can publish one, and a clear of no controller writes nothing.
    setup: ["published-controller"],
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
    // The no-wait site (Verification v9, v11): the head's pass never waits for the cursor row, but
    // leaves its page to a later pass while another session holds it. Its drive (driveSite's
    // no-wait branch, noWaitVerdict) holds the row past 5 s, then follows three invocations: the
    // pass that found the row held, the later pass that judges the suggestion the setup recorded,
    // and one further pass, which must not judge it again.
    id: "suggestion-cursor",
    site: "api.judgeSuggestionPage's cursor row (the suggestion outcome sweep, woken by a comment's event)",
    lock: "cursor",
    key: () => "",
    setup: ["cursor-suggestion"],
    request: (c) => ({
      method: "POST",
      path: `/api/v1/issues/${c.o.key}/comments`,
      as: "agent",
      body: withActor(c, {
        body: "Further work on what this issue files, past the suggestion it was offered.",
      }),
    }),
    proof: (c) =>
      rowProof(
        "the suggestion judged overridden",
        "select 1 from write_suggestions where id = $1::uuid and outcome = 'overridden' and swept",
        [c.o.suggestion ?? ""]
      ),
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
    setup: ["issue", "not-started-parent", "settled-documents"],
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
    // Its protected operation under the owner is the plan's read of the parent (Verification
    // v11's read witness), paired whatever its transaction writes afterwards.
    readWitness: "issues",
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
    proof: (_c, answer) =>
      rowProof(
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
    // The close's committed document already withdrew the block. Reopen only its row under the
    // owner hold so the final sweep has to bring the block back into step in both builds.
    afterHold: ["ask-open-after-close"],
    on: "aux",
    gate: { door: "document", point: "after-commit", artifact: (c) => c.o.doc ?? "" },
    request: (c) => ({
      method: "PATCH",
      path: `/api/v1/issues/${c.o.key}`,
      as: "agent",
      body: withActor(c, { status: "done" }),
    }),
    proof: (c) =>
      rowProof(
        "the issue closed, the reopened ask row stayed open, and the final sweep wrote its block after the hold",
        `select 1 from issues i join asks a on a.issue_key = i.key
       where i.key = $1 and i.closed_at is not null and a.block_id = 'lock-wait-question'
         and a.state = 'open' and a.resolution is null
         and exists (select 1 from doc_updates u join artifacts d on d.id = u.artifact_id
                     where d.issue_key = $1 and u.created_at >= to_timestamp($2::float8 / 1000000))`,
        [c.o.key ?? "", c.o.heldUs ?? "0"]
      ),
  },
  {
    id: "closed-issue-asks-room",
    site: "api.sweepClosedIssueAsksPrepared's askStatesHold, the closed issue's document room (api/issue_ask_lifecycle.go:483-489, 578-579 at 7401925d)",
    lock: "room",
    key: (c) => c.o.doc ?? "",
    setup: ["issue", "block-ask"],
    // The close's own write withdrew the ask in its document; its row open again under the hold,
    // as a reopen of it between the close's commit and the sweep leaves it, gives the final sweep
    // a block to write from the row as it stands.
    afterHold: ["ask-open-after-close"],
    on: "aux",
    gate: { door: "document", point: "after-commit", artifact: (c) => c.o.doc ?? "" },
    request: (c) => ({
      method: "PATCH",
      path: `/api/v1/issues/${c.o.key}`,
      as: "agent",
      body: withActor(c, { status: "done" }),
    }),
    proof: (c) =>
      rowProof(
        "the issue closed, and the final sweep's write of a document of the issue after the hold; the close answers only after its final sweep",
        `select 1 from issues i where i.key = $1 and i.closed_at is not null
           and exists (select 1 from doc_updates u join artifacts a on a.id = u.artifact_id
                       where a.issue_key = $1 and u.created_at >= to_timestamp($2::float8 / 1000000))`,
        [c.o.key ?? "", c.o.heldUs ?? "0"]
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
    proof: (c) =>
      rowProof(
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
    proof: (c) =>
      rowProof(
        "the session's message delivery marked withdrawn after its stop answer",
        `select 1 from message_deliveries where message_id = $1::uuid and session_id = $2
         and withdrawn_at is not null`,
        [c.o.message ?? "", listenerSession(c)]
      ),
  },
  {
    id: "issue-ask-repair",
    site: "api.repairIssueAsksOf, a boot's pass over a closed issue holding an open ask, which it withdraws (api/issue_ask_repair.go:270, 282 at 7401925d)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "block-ask", "closed-issue"],
    afterHold: ["open-ask-on-closed-issue"],
    on: "aux",
    reach: "boot",
    waitingApplication: "short-transactions-ask-repair",
    request: () => ({
      method: "BOOT",
      path: "boot issue-ask-repair",
      as: "agent",
      env: { DISPATCH_TEST_HOOKS: "1", PGAPPNAME: "short-transactions-ask-repair" },
    }),
    proof: askWithdrawnAgain,
  },
  {
    id: "issue-ask-repair-room",
    site: "api.repairIssueAsksOf's repairHold, the closed issue's document room, at a boot (api/issue_ask_repair.go:270, 282 at 7401925d)",
    lock: "room",
    key: (c) => c.o.doc ?? "",
    setup: ["issue", "block-ask", "closed-issue"],
    afterHold: ["open-ask-on-closed-issue"],
    on: "aux",
    reach: "boot",
    waitingApplication: "short-transactions-ask-repair",
    request: () => ({
      method: "BOOT",
      path: "boot issue-ask-repair-room",
      as: "agent",
      env: { DISPATCH_TEST_HOOKS: "1", PGAPPNAME: "short-transactions-ask-repair" },
    }),
    proof: askWithdrawnAgain,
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
      method: "PATCH",
      path: `/api/v1/issues/${c.o.key}`,
      as: "agent",
      body: withActor(c, { status: "done" }),
    }),
    proof: (c) =>
      rowProof(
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
    // Its protected operation under the room lock is a read of the stored bounds, no write.
    readWitness: "doc_updates",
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
    proof: (c) =>
      rowProof(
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
    lock: "owner",
    key: issueKey,
    setup: ["issue", "github-deployed"],
    reach: "boot",
    eventual: true,
    waitingApplication: "short-transactions-deployed",
    request: (c) => githubWaitBoot(c, false),
    proof: (c) =>
      rowProof(
        "the shipped pull request marked with its issue.deployed event after release",
        `select 1 from delivery_pull_requests p where p.repo=$1 and p.number=$2::int and p.deployed_event_at is not null
       and exists(select 1 from events e where e.id>$3::bigint and e.issue_key=$4 and e.type='issue.deployed'
                  and e.payload->>'number'=$2::text)`,
        [c.o.githubRepo ?? "", c.o.githubNumber ?? "", c.o.events ?? "0", c.o.key ?? ""]
      ),
  },
  {
    id: "pr-close-record",
    site: "prclose.Closer.recordClose in the real delivery reconcile's close pass (prclose/records.go:306-307 at 7401925d)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "github-close"],
    reach: "boot",
    eventual: true,
    waitingApplication: "short-transactions-pr-close",
    request: (c) => githubWaitBoot(c, true),
    proof: (c) =>
      rowProof(
        "the recovered close marked closed with its issue.pull_request_closed event after release",
        `select 1 from pull_request_closes p where p.repo=$1 and p.number=$2::int and p.closed_at is not null
       and exists(select 1 from events e where e.id>$3::bigint and e.issue_key=$4 and e.type='issue.pull_request_closed'
                  and e.payload->>'number'=$2::text)`,
        [c.o.githubRepo ?? "", c.o.githubNumber ?? "", c.o.events ?? "0", c.o.key ?? ""]
      ),
  },
  {
    id: "room-forget-compaction",
    site: "docs.forgetCompactionCandidate, a sweep paused before its candidate check (docs/compaction_sweep.go:134 at 7401925d)",
    lock: "room",
    key: (c) => c.o.doc ?? "",
    setup: ["issue", "compaction-sweep-room"],
    // The separate compaction pool deliberately overrides the process's PGAPPNAME.
    waitingApplication: "dispatch-compaction",
    eventual: true,
    request: (c) => ({
      method: "DELETE",
      path: `/api/v1/artifacts/${c.o.doc}/_test/live-write-pauses/compaction-sweep-before-check`,
      as: "agent",
    }),
    proof: (c) => {
      const log =
        readIfPresent(`${process.env.ST_BOOT_WORK ?? ""}/logs/boot-forget-compaction.log`) ?? "";
      return {
        what: "the parked compaction sweep completed its pass after the room hold was released",
        answered: log
          .slice(Number(c.o.sweepLogOffset ?? 0))
          .split("\n")
          .some(
            (line) =>
              line.includes('msg="dispatch: document compaction sweep"') &&
              /\bforgotten=0\b/.test(line)
          ),
      };
    },
  },
  {
    id: "outbox-settle-abandoned",
    site: "outbox.mentionComment.settleAbandoned in a real NATS outbox scan (outbox/mentions.go:1116-1129 at 7401925d)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "listener-session", "abandoned-mention"],
    reach: "boot",
    nats: true,
    eventual: true,
    waitingApplication: "short-transactions-abandoned",
    request: (c) => ({
      method: "BOOT",
      path: "boot abandoned-mention outbox",
      as: "agent",
      env: {
        BASELINE_NATS_URL: c.o.natsURL ?? "",
        BASELINE_ENVOY_URL: c.o.listenerURL ?? "",
        ENVOY_ACCOUNT_TOKEN_FILE: c.o.listenerIdentity ?? "",
        PGAPPNAME: "short-transactions-abandoned",
      },
    }),
    proof: (c) =>
      rowProof(
        "the outbox settled the abandoned attempt, appended its receipt, and published the comment",
        `select 1 from comment_deliveries d where d.comment_id=$1::uuid and d.target=$2 and d.state='failed'
        and d.error='the outbox published the comment''s own copy instead; the send was abandoned'
        and exists(select 1 from events e where e.id>$3::bigint and e.type='comment.delivery'
                    and e.payload->>'comment_id'=$1::text and e.payload->>'state'='failed')
        and exists(select 1 from events e where e.id=$4::bigint and e.published_at is not null)`,
        [
          c.o.comment ?? "",
          `session:${listenerSession(c)}`,
          c.o.events ?? "0",
          c.o.commentEvent ?? "0",
        ]
      ),
  },
  {
    id: "source-reindex",
    site: "refs.ReindexOwed (refs/rebuild.go:799, 808), the running refs forms drain",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "comment"],
    afterHold: ["owed-source"],
    reach: "boot",
    eventual: true,
    request: () => ({ method: "GET", path: "/healthz", as: "agent" }),
    proof: (c) =>
      rowProof(
        "the forms drain settled the comment's staged owed row",
        "select 1 where not exists (select 1 from refs_store_forms_owed where kind='comment' and id=$1::uuid)",
        [c.o.comment ?? ""]
      ),
  },
  {
    id: "scope-reindex",
    site: "refs.ReindexScopeSource (refs/rebuild.go:960, 969), the running grammar scope drain",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "block-ask", "comment"],
    afterHold: ["owed-scope"],
    reach: "boot",
    eventual: true,
    request: () => ({ method: "GET", path: "/healthz", as: "agent" }),
    proof: (c) =>
      rowProof(
        "the scope drain settled its debt and restored the comment's question edge",
        `select 1 from refs r join asks a on r.to_kind='ask' and r.to_id=a.id::text
       where r.from_kind='comment' and r.from_id=$1 and a.issue_key=$2
         and a.block_id='lock-wait-question'
         and not exists(select 1 from refs_grammar_owed where kind='scope' and id=$3::uuid)`,
        [c.o.comment ?? "", c.o.key ?? "", c.o.doc ?? ""]
      ),
  },
  {
    id: "window-item",
    site: "docs.Service.windowItem, the running block-index tick's window arm of a comment (docs/block_index.go:593, refs.ItemOwnerHold held before writeWindowSet's transactions at 76b8381d; store.LockOwner inside the window's transaction, docs/block_index.go:584 at 605c67fb)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "comment", "windowed-comment"],
    afterHold: ["owed-comment-windows"],
    reach: "boot",
    eventual: true,
    request: () => ({ method: "GET", path: "/healthz", as: "agent" }),
    proof: (c) =>
      rowProof(
        "the block-index tick rewrote the comment's windows and cleared its debt",
        "select 1 from comment_block_state where comment_id=$1::uuid and revision>0 and windows_owed_at is null",
        [c.o.comment ?? ""]
      ),
  },
  {
    id: "item-block-index",
    site: "refs.IndexOwedItemBlocks (refs/item_blocks.go:1210, 1215), the running block-index drain",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "comment"],
    afterHold: ["owed-item-blocks"],
    reach: "boot",
    eventual: true,
    request: () => ({ method: "GET", path: "/healthz", as: "agent" }),
    proof: (c) =>
      rowProof(
        "the block-index drain indexed the comment and cleared its staged debt",
        "select 1 from comment_block_state where comment_id=$1::uuid and owed_at is null and revision>0",
        [c.o.comment ?? ""]
      ),
  },
  {
    id: "edit-notice",
    site: "docs.Service.sendEditNotice (docs/edit_notices.go:297, 302), the running edit-notice sweep",
    lock: "owner",
    key: issueKey,
    setup: ["issue"],
    afterHold: ["due-edit-notice"],
    reach: "boot",
    eventual: true,
    request: () => ({ method: "GET", path: "/healthz", as: "agent" }),
    proof: (c) =>
      rowProof(
        "the edit-notice sweep claimed the notice and appended artifact.human_edited",
        `select 1 from events where id>$2::bigint and issue_key=$1 and type='artifact.human_edited'
         and not exists(select 1 from document_edit_notices where artifact_id=$3::uuid)`,
        [c.o.key ?? "", c.o.events ?? "0", c.o.doc ?? ""]
      ),
  },
  {
    id: "reference-excerpt",
    site: "docs.Service.recordReconciledExcerpts (docs/reference_excerpts.go:959, 964), the running excerpt reconciliation",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "excerpt-document"],
    afterHold: ["owed-excerpt"],
    reach: "boot",
    eventual: true,
    request: () => ({ method: "GET", path: "/healthz", as: "agent" }),
    proof: (c) =>
      rowProof(
        "the excerpt reconciliation restored the citing document's excerpt stamp",
        `select 1 from refs where from_kind='artifact' and from_id=$1 and to_kind='issue' and to_id=$2
         and excerpt_version=$3::integer`,
        [c.o.excerptDocument ?? "", c.o.key ?? "", c.o.excerptVersion ?? ""]
      ),
  },
  {
    id: "decision-step-catch-up",
    site: "docs.DecisionStep.catchUpAsk (docs/decision_step_catch_up.go:285, 303), the running decisions step",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "ask"],
    afterHold: ["untupled-ask-opened"],
    reach: "boot",
    eventual: true,
    waitingApplication: "short-transactions-catch-up",
    request: () => ({
      method: "BOOT",
      path: "boot decisions catch-up",
      as: "agent",
      env: { PGAPPNAME: "short-transactions-catch-up" },
    }),
    proof: (c) =>
      rowProof(
        "the decisions step stated the ask's opening event on the ask's node again",
        "select 1 from graph_tuples where from_kind='ask' and from_id=$1 and source_event=$2::bigint",
        [c.o.ask ?? "", c.o.catchUpEvent ?? "0"]
      ),
  },
  {
    id: "document-window",
    site: "docs.Service.windowDrift, document arm (docs/block_index.go:658,1277), the running block-index tick",
    lock: "owner",
    key: issueKey,
    setup: ["issue"],
    afterHold: ["owed-document-windows"],
    reach: "boot",
    eventual: true,
    request: () => ({ method: "GET", path: "/healthz", as: "agent" }),
    proof: (c) =>
      rowProof(
        "the block-index tick rewrote the document's windows and cleared its debt",
        "select 1 from document_block_versions where artifact_id=$1::uuid and version is not null and windows_owed_at is null",
        [c.o.doc ?? ""]
      ),
  },
  {
    id: "excerpt-stale-sweep",
    site: "refs.markStaleExcerptsBatch, a booted process's first reference-excerpt sweep (refs/excerpts.go:975, begin :976, store.LockOwners :1003 at 5e03e96a)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "excerpt-document"],
    afterHold: ["stale-excerpt"],
    reach: "boot",
    eventual: true,
    waitingApplication: "short-transactions-excerpt-sweep",
    request: () => ({
      method: "BOOT",
      path: "boot excerpt-stale-sweep",
      as: "agent",
      env: { PGAPPNAME: "short-transactions-excerpt-sweep" },
    }),
    // Only the sweep sets the staged stamp of 0 null, and a recorder then stamps the latest version
    // again: the restored stamp proves the sweep took the document after release.
    proof: (c) =>
      rowProof(
        "the first sweep owed the stale mention and a recorder stamped its latest version again",
        `select 1 from refs where from_kind='artifact' and from_id=$1 and to_kind='issue' and to_id=$2
         and excerpt_version=$3::integer`,
        [c.o.excerptDocument ?? "", c.o.key ?? "", c.o.excerptVersion ?? ""]
      ),
  },
  {
    id: "project-patch-v2",
    site: "api.patchProjectV2 (PATCH /api/v2/projects/{key}; api/v2_projects.go:215, begin :264 at 5e03e96a)",
    lock: "owner",
    key: (c) => `project:${c.otherProject}`,
    setup: ["flip-gated-steps"],
    request: (c) => ({
      method: "PATCH",
      path: `/api/v2/projects/${c.otherProject}`,
      as: "agent",
      body: withActor(c, { gated_steps: parseJSON(c.o.gatedSteps ?? "[]") }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "backfill-asks",
    site: "graphcensus.BackfillAsks, a booted process's decisions-step backfill (graphcensus/backfill_asks.go:438; writeAskBatch :177, lockAskOwners :125 at 5e03e96a)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "ask"],
    afterHold: ["unmarked-ask"],
    reach: "boot",
    eventual: true,
    waitingApplication: "short-transactions-backfill-asks",
    request: () => ({
      method: "BOOT",
      path: "boot backfill-asks",
      as: "agent",
      env: { PGAPPNAME: "short-transactions-backfill-asks" },
    }),
    proof: (c) =>
      rowProof(
        "the boot's backfill marked the ask's row again with its node",
        "select 1 from asks where id=$1::uuid and node_kind is not null",
        [c.o.ask ?? ""]
      ),
  },
  {
    id: "block-index-comment-nodes",
    site: "docs.Service.readEventsAfterCursor for a comment naming no node (docs/block_index_roll.go:223, begin :241, refs.LockCommentOwners :321 at 5e03e96a), the running block-index tick",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "fresh-unnoded-comment"],
    afterHold: ["comment-event-pending"],
    reach: "boot",
    eventual: true,
    request: () => ({ method: "GET", path: "/healthz", as: "agent" }),
    proof: (c) =>
      rowProof(
        "the block-index tick gave the comment its node again",
        "select 1 from comments where id=$1::uuid and node_kind is not null",
        [c.o.comment ?? ""]
      ),
  },
  // The create and reopen paths the table above leaves out: a create's rank lock, the deployment's
  // dependency lock of a create with blockers, the dependency lock of a create under a parent, and
  // the room a reopen writes its document's asks in.
  {
    id: "issue-create-rank",
    site: "api.createIssueFrom's rank try and its wait outside the transaction (api/issue_create.go:542-553, 731 at 7c7ba5c6; api.lockProjectRankAllocation inside the create at 605c67fb)",
    lock: "rank",
    key: (c) => c.project,
    setup: [],
    request: (c) => ({
      method: "POST",
      path: "/api/v1/issues",
      as: "agent",
      body: withActor(c, {
        project: c.project,
        title: "Created behind a held rank lock",
        force: true,
      }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "issue-create-deployment-dependencies",
    site: "api.createHold's deployment dependency lock, a create with blocked_by (api/issue_parent.go:312, 507-519 at 7c7ba5c6; api.lockDeploymentIssueDependencies inside the create at 605c67fb)",
    lock: "deployment-dependencies",
    key: () => "",
    setup: ["issue"],
    request: (c) => ({
      method: "POST",
      path: "/api/v1/issues",
      as: "agent",
      body: withActor(c, {
        project: c.project,
        title: "Created blocked behind a held deployment dependency lock",
        blocked_by: [c.o.key],
        force: true,
      }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "issue-create-parent",
    site: "api.createHold's dependency lock of a create under a parent (api/issue_parent.go:507-519 at 7c7ba5c6; api.lockIssueDependencyWrite inside the create at 605c67fb)",
    lock: "project-dependencies",
    key: (c) => c.project,
    setup: ["issue"],
    request: (c) => ({
      method: "POST",
      path: "/api/v1/issues",
      as: "agent",
      body: withActor(c, {
        project: c.project,
        title: "Created under a parent behind a held dependency lock",
        parent: c.o.key,
        force: true,
      }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "issue-reopen-room",
    site: "api.writeIssue's patchHold of a reopen, the reopened issue's document room (askStatesHold; api/issue_parent.go:600-640, api/issue_ask_lifecycle.go:510-532 at 7c7ba5c6)",
    lock: "room",
    key: (c) => c.o.doc ?? "",
    setup: ["issue", "block-ask", "closed-issue"],
    request: (c) => ({
      method: "PATCH",
      path: `/api/v1/issues/${c.o.key}`,
      as: "agent",
      body: withActor(c, { status: "todo" }),
    }),
    proof: (c) =>
      rowProof(
        "the issue reopened and its withdrawn block ask open again",
        `select 1 from issues i join asks a on a.issue_key = i.key
       where i.key = $1 and i.closed_at is null and a.block_id = 'lock-wait-question' and a.state = 'open'`,
        [c.o.key ?? ""]
      ),
    eventual: true,
  },
  // The waits the lock audit added (Verification v8): the running server's counts fold, its
  // heartbeat and its search items worker, and a boot's repository rename pass.
  {
    id: "counts-fold",
    site: "embedqueue.CountsDeps.fold, the running counts loop's fold every 10 s (embedqueue/counts.go:535, countsTransaction :286 at 7c7ba5c6; countsLock under lock_timeout '1s' inside the transaction at 605c67fb)",
    lock: "counts",
    key: () => "",
    setup: [],
    afterHold: ["staged-coverage-delta"],
    eventual: true,
    request: () => ({ method: "GET", path: "/healthz", as: "agent" }),
    proof: (c) => ({
      what: "the staged zero coverage delta folded into the counts after the release",
      sql: "select not exists (select 1 from search_coverage_deltas where id = $1::bigint) as ok",
      params: [c.o.coverageDelta ?? "0"],
    }),
    baseBound: {
      bound_ms: 1000,
      bound:
        "countsLockTimeout: lock_timeout '1s' on countsLock inside the base's fold transaction, the hold's Within(1 s) at the head (embedqueue/counts.go)",
    },
    contention: {
      release_after_ms: 400,
      deadline_ms: 1000,
      reason:
        "The holder lets go 400 ms after the fold is seen waiting, inside its 1 s lock bound, so the fold goes on and folds the staged delta.",
    },
  },
  {
    id: "registry-heartbeat",
    site: "processes.Registration.renew, the running server's heartbeat every 5 s (processes/processes.go:602-605 beat, renew :657 at 7c7ba5c6; registryLock inside the transaction :653 at 605c67fb)",
    lock: "registry",
    key: () => "",
    setup: [],
    eventual: true,
    request: () => ({ method: "GET", path: "/healthz", as: "agent" }),
    proof: (c) =>
      rowProof(
        "a server process's heartbeat stamped after the release",
        "select 1 from server_processes where heartbeat_at > to_timestamp($1::float8 / 1000000)",
        [c.o.releasedUs ?? "0"]
      ),
    baseBound: {
      bound_ms: 2000,
      bound:
        "heartbeatTimeout, the beat's 2 s context around its transaction (processes/processes.go:82, 602-605)",
    },
    contention: {
      release_after_ms: 600,
      deadline_ms: 2000,
      reason:
        "The holder lets go 600 ms after a heartbeat is seen waiting, inside the beat's 2 s deadline, so that heartbeat goes on and stamps its row.",
    },
  },
  {
    id: "search-items-worker",
    site: "store.DrainSearchItemsQueue, the running search items worker every second (api/search_items.go:33-58, store/search_items.go:416-418 at 7c7ba5c6; lockSearchItemsQuery inside the batch at 605c67fb)",
    lock: "search-items",
    key: () => "",
    setup: [],
    eventual: true,
    request: (c) => ({
      method: "POST",
      path: "/api/v1/issues",
      as: "agent",
      body: withActor(c, {
        project: c.project,
        title: `Search item written behind a held lock ${crypto.randomUUID()}`,
        force: true,
      }),
    }),
    proof: (_c, answer) =>
      rowProof(
        "the created issue's search item, which the worker writes once it holds the lock",
        "select 1 from search_items where kind = 'issue' and id = $1",
        [stringMember(answer, "key") ?? ""]
      ),
  },
  {
    id: "repo-rename-pass",
    site: "store.rewriteRepoRenameLine, a boot's repository rename pass, each line under the pass's lock (store/repo_rename_pass.go:214-241, lines :794 at 26e34e65; :197 under lock_timeout '5s' at 605c67fb)",
    lock: "repo-rename",
    key: () => "",
    setup: ["rename-pair"],
    reach: "boot",
    eventual: true,
    waitingApplication: "short-transactions-rename",
    request: () => ({
      method: "BOOT",
      path: "boot repo-rename-pass",
      as: "agent",
      env: { PGAPPNAME: "short-transactions-rename" },
    }),
    // Held past 5 s, the line in flight (the first, issues.repo) gives up at its own 5 s bound at
    // either build, logs it with SQLSTATE 55P03 and the pass goes on to its next line, which the
    // release lets through; the next boot writes what the first left.
    proof: renameLineRefused,
    baseBound: {
      bound_ms: 5000,
      bound:
        "repoRenameLockTimeout, lock_timeout '5s' inside the base's line transaction (store/repo_rename_pass.go:74), the head's repoRenameLockWait budget",
    },
    contention: {
      release_after_ms: 1500,
      deadline_ms: 5000,
      reason:
        "The holder lets go 1.5 s after the line is seen waiting, inside its 5 s lock bound, so the line goes on and writes the project's new repository name.",
    },
    contentionProof: (c) =>
      rowProof(
        "the other project's default repository renamed by the boot's pass",
        "select 1 from projects where key = $1 and default_repo = $2",
        [c.otherProject, c.o.renamedTo ?? ""]
      ),
  },
  {
    id: "project-owner-command",
    site: "access.TransferProject, `envoy-dispatch project-owner <KEY> <email>` (cmd/dispatch/project_owner.go:51-56, access/store.go:296, 318 at 7c7ba5c6; access.lockProject inside the transfer at 605c67fb)",
    lock: "owner",
    key: (c) => `project:${c.otherProject}`,
    setup: ["project-owner-target"],
    reach: "boot",
    waitingApplication: "short-transactions-project-owner",
    request: (c) => ({
      method: "COMMAND",
      path: "project-owner",
      as: "agent",
      args: [c.otherProject, c.o.ownerTarget ?? ""],
    }),
    proof: (c) =>
      rowProof(
        "the other project given to the target, with its project.access_changed event after the hold",
        `select 1 from projects p where p.key = $1 and p.owner = $2
         and exists (select 1 from events e where e.id > $3::bigint and e.type = 'project.access_changed')`,
        [c.otherProject, c.o.ownerTarget ?? "", c.o.events ?? "0"]
      ),
  },
  // The delivery writes a route reaches: a deploy's record, and a session group's create and
  // delete.
  {
    id: "deploy-record",
    site: "delivery.RecordDeploy, the deploy program's lock (POST /api/v1/deploys; delivery/deploys.go:123-131 at 7c7ba5c6; lockDeployProgram inside the transaction at 605c67fb)",
    lock: "deploy-program",
    key: () => `deploy:${LOCK_WAIT_DEPLOY_REPO}:${LOCK_WAIT_DEPLOY_PROGRAM}`,
    setup: [],
    request: (c) => {
      c.o.deployCommit = Array.from(crypto.getRandomValues(new Uint8Array(20)), (byte) =>
        byte.toString(16).padStart(2, "0")
      ).join("");
      return {
        method: "POST",
        path: "/api/v1/deploys",
        as: "agent",
        body: withActor(c, {
          repo: LOCK_WAIT_DEPLOY_REPO,
          program: LOCK_WAIT_DEPLOY_PROGRAM,
          commit: c.o.deployCommit,
        }),
      };
    },
    proof: (c) =>
      rowProof(
        "the deploy recorded as the program's build",
        "select 1 from deploys where repo = $1 and program = $2 and commit_sha = $3",
        [LOCK_WAIT_DEPLOY_REPO, LOCK_WAIT_DEPLOY_PROGRAM, c.o.deployCommit ?? ""]
      ),
  },
  {
    id: "session-group-create",
    site: "delivery.CreateSessionGroup, the session groups' lock (POST /api/v1/delivery/session-groups; delivery/groups.go:166-170, 193 at 7c7ba5c6; lockSessionGroups inside the transaction at 605c67fb)",
    lock: "session-groups",
    key: () => "",
    setup: [],
    request: (c) => {
      c.o.groupName = `Lock wait group ${crypto.randomUUID().slice(0, 8)}`;
      return {
        method: "POST",
        path: "/api/v1/delivery/session-groups",
        as: "agent",
        body: withActor(c, {
          name: c.o.groupName,
          sessions: [`short-transactions-group-${crypto.randomUUID().slice(0, 8)}`],
        }),
      };
    },
    proof: (c) =>
      rowProof(
        "the session group created",
        "select 1 from delivery_session_groups where name = $1",
        [c.o.groupName ?? ""]
      ),
  },
  {
    id: "session-group-delete",
    site: "delivery.DeleteSessionGroup, the session groups' lock (DELETE /api/v1/delivery/session-groups/{id}; delivery/groups.go:467-468 at 7c7ba5c6; lockSessionGroups inside the transaction at 605c67fb)",
    lock: "session-groups",
    key: () => "",
    setup: ["session-group"],
    request: (c) => ({
      method: "DELETE",
      path: `/api/v1/delivery/session-groups/${c.o.group}`,
      as: "agent",
      body: withActor(c, {}),
    }),
    proof: (c) => ({
      what: "the session group gone",
      sql: "select not exists (select 1 from delivery_session_groups where id = $1::uuid) as ok",
      params: [c.o.group ?? ""],
    }),
  },
  {
    id: "lens-kind-add-command",
    site: "graphstore.AddLensKind, `envoy-dispatch lens-kind-add` (cmd/dispatch/lens_kind_add.go addLensKind, graphstore/lens_catalogue.go:84 at 605c67fb; held before the transaction by the projection slice)",
    lock: "lens-kind",
    key: (c) => c.o.lensKind ?? "",
    setup: ["lens-kind-id"],
    reach: "boot",
    waitingApplication: "short-transactions-lens-kind-add",
    request: (c) => ({
      method: "COMMAND",
      path: "lens-kind-add",
      as: "agent",
      args: [
        "--id",
        c.o.lensKind ?? "",
        "--words",
        "A kind the lock wait adds to the catalogue",
        "--source",
        "The short-transactions recipe",
        "--reference",
        "packages/envoy/scripts/short-transactions.ts",
      ],
    }),
    proof: (c) =>
      rowProof(
        "the lens kind's node in the catalogue",
        "select 1 from graph_nodes where kind = 'lens_kind' and id = $1",
        [c.o.lensKind ?? ""]
      ),
  },
  // The priorities' rank allocation, a project document's title correction, and the sessions of
  // the owner a project's transfer takes the project from.
  {
    id: "priority-create",
    site: "api.createPriorityFrom's rank allocation hold (POST /api/v1/priorities; api/priorities.go:236 at 26e34e65; prioritystore.RankAt's lockRankAllocation inside the create at 605c67fb)",
    lock: "priority-rank",
    key: () => "",
    setup: [],
    request: (c) => {
      c.o.priority = `lockwait-${crypto.randomUUID().slice(0, 8)}`;
      return {
        method: "POST",
        path: "/api/v1/priorities",
        as: "agent",
        body: withActor(c, {
          id: c.o.priority,
          title: "A priority created behind a held rank allocation",
        }),
      };
    },
    proof: (c) =>
      rowProof(
        "the priority written with its rank",
        "select 1 from priority_nodes where kind = 'priority' and id = $1 and attributes->>'rank' is not null",
        [c.o.priority ?? ""]
      ),
  },
  {
    id: "priority-move",
    site: "prioritystore.Move's try and its rank allocation hold outside the transaction (PATCH /api/v1/priorities/{id} with a rank; prioritystore/rank.go:105, api/priorities.go at 26e34e65; lockRankAllocation inside the patch at 605c67fb)",
    lock: "priority-rank",
    key: () => "",
    setup: ["priorities"],
    request: (c) => ({
      method: "PATCH",
      path: `/api/v1/priorities/${c.o.secondPriority}`,
      as: "agent",
      body: withActor(c, {
        title: "A priority moved behind a held rank allocation",
        rank: { before: c.o.firstPriority },
      }),
    }),
    proof: (c) =>
      rowProof(
        "the second priority ranked above the first",
        `select 1 from priority_nodes moved join priority_nodes first
           on first.kind = 'priority' and first.id = $2
         where moved.kind = 'priority' and moved.id = $1
           and (moved.attributes->>'rank') collate "C" < (first.attributes->>'rank') collate "C"`,
        [c.o.secondPriority ?? "", c.o.firstPriority ?? ""]
      ),
  },
  {
    id: "project-document-rename",
    site: "api.beginArtifactWrite's project upload hold, a project document's title correction (PATCH /api/v1/artifacts/{id}; api/artifacts.go:3336-3356 at 26e34e65; docs.LockProjectArtifacts inside the correction at 605c67fb)",
    lock: "project-documents",
    key: (c) => c.project,
    setup: ["project-document"],
    request: (c) => {
      c.o.renamedDocument = `Lock wait corrected ${crypto.randomUUID().slice(0, 8)}`;
      return {
        method: "PATCH",
        path: `/api/v1/artifacts/${c.o.projectDocument}`,
        as: "person",
        body: { name: c.o.renamedDocument },
      };
    },
    proof: (c) =>
      rowProof(
        "the project document's title corrected",
        "select 1 from artifacts where id = $1::uuid and name = $2",
        [c.o.projectDocument ?? "", c.o.renamedDocument ?? ""]
      ),
  },
  {
    id: "project-owner-session-owners",
    site: "access.TransferProject's wait for the sessions of the owner it takes the project from, `envoy-dispatch project-owner <KEY> <email>` (access/store.go:296-306, store.WaitForSessionOwners store/access_rule.go:119 at 26e34e65; store.RecordReachedProjects's lockSessionOwnersSQL inside the transfer at 605c67fb)",
    lock: "session-owners",
    key: (c) => c.o.ownerBefore ?? "",
    setup: ["project-owner-target"],
    reach: "boot",
    waitingApplication: "short-transactions-project-owner",
    request: (c) => ({
      method: "COMMAND",
      path: "project-owner",
      as: "agent",
      args: [c.otherProject, c.o.ownerTarget ?? ""],
    }),
    proof: (c) =>
      rowProof(
        "the other project given to the target, with its project.access_changed event after the hold",
        `select 1 from projects p where p.key = $1 and p.owner = $2
         and exists (select 1 from events e where e.id > $3::bigint and e.type = 'project.access_changed')`,
        [c.otherProject, c.o.ownerTarget ?? "", c.o.events ?? "0"]
      ),
  },
  // The claim of each effect a redelivered GitHub webhook writes through the intake, an older
  // claim of the same delivery and effect held uncommitted past 5 s: a merged pull request's
  // head, attribution, delivery row and issue.deployed, and a deploy run's run, jobs and deploy.
  claimSite(
    "claim-pull-request-head",
    "delivery.UpsertPullRequestHead's head claim (delivery/pull_request_heads.go:402)",
    () => "pull_request_head",
    ["issue", "intake-pull-request"],
    "head row"
  ),
  claimSite(
    "claim-attribution",
    "delivery.UpsertPullRequestHead's attribution claim (delivery/pull_request_heads.go:461)",
    () => "attribution_event",
    ["issue", "intake-pull-request"],
    "attribution event"
  ),
  claimSite(
    "claim-pull-request",
    "delivery.appliedOnce over UpsertPullRequest, the merged pull request's delivery row (delivery/applied_deliveries.go retryClaim, appliedOnceAttempt)",
    () => "pull_request",
    ["issue", "intake-pull-request"],
    "delivery row"
  ),
  claimSite(
    "claim-deployed-event",
    "delivery.recordDeployedEvent, the shipped pull request's issue.deployed (delivery/deployed.go:157, recordDeployedEventOnce)",
    (c) => `deployed_event ${INTAKE_REPO}#${c.o.intakeNumber ?? ""}`,
    ["issue", "intake-pull-request", "intake-shipped"],
    "issue.deployed"
  ),
  claimSite(
    "claim-run",
    "delivery.appliedOnce over UpsertRun, the deploy run's row (delivery/applied_deliveries.go retryClaim)",
    () => "run",
    ["intake-run"],
    "run row"
  ),
  claimSite(
    "claim-run-jobs",
    "delivery.appliedOnce over UpsertRunJobs, the deploy run's jobs (delivery/applied_deliveries.go retryClaim)",
    () => "run_jobs",
    ["intake-run"],
    "run's jobs"
  ),
  claimSite(
    "claim-deploy-recorded",
    "delivery.RecordProductionDeploys, the deploy the run recorded (delivery/deploys.go recordProductionDeploysOnce, after the deploy program lock)",
    () => "deploy_recorded",
    ["intake-run"],
    "recorded deploy"
  ),
  // The change log's lock (6900, 0), held while an intake write lands its change row: at the base
  // the write's own trigger takes it inside the write's transaction; at a head with the change
  // outbox (plan v18) the write commits its pending row at once, and only the drain takes the lock,
  // at session level before its statement.
  {
    id: "change-log-settings",
    site: "delivery.PutSettings's change row (PUT /api/v2/settings/delivery, on the intake server): delivery_change_log's lock (6900, 0) inside the write's statement at 605c67fb; the change outbox's drain, at session level before its statement, at 3b8e0332",
    lock: "change-log",
    key: () => "",
    setup: ["change-log-free-write"],
    on: "intake",
    eventual: true,
    request: (c) => ({
      method: "PUT",
      path: "/api/v2/settings/delivery",
      as: "agent",
      body: deliverySettingsBody(c, c.o.changeMarker ?? ""),
    }),
    proof: (c) =>
      rowProof(
        "the held settings write's change row in delivery_changes",
        "select 1 from delivery_changes where kind = 'settings' and seq > $1::bigint",
        [c.o.changeSeq ?? "0"]
      ),
  },
  // The block-index tick's object pass, which a process's first tick owes: its sweep of a document
  // node no row stands behind, and of a lens whose recorded row no longer stands at its
  // document's address, each under the owner of the issue the address names. A boot's first tick
  // runs it; so does any process's tick an interval after its last pass, which waits as well.
  {
    id: "orphaned-gone",
    site: "graphcensus.StateOrphanedGone, the block-index tick's orphan sweep (docs/block_index_roll.go writeObjectNodesAnotherBuildWrote; graphcensus/orphans.go:101-104, the owner held before BeginFunc, at 76b8381d; events.LockOwnerRows inside pgx.BeginFunc, graphcensus/orphans.go:97, 107 at 605c67fb)",
    lock: "owner",
    key: issueKey,
    setup: ["issue"],
    afterHold: ["orphaned-document-node"],
    reach: "census",
    eventual: true,
    request: () => ({
      method: "BOOT",
      path: "boot orphaned-gone",
      as: "agent",
      env: { PGAPPNAME: "short-transactions-object-pass" },
    }),
    proof: (c) =>
      rowProof(
        "the orphaned document node stated gone",
        "select 1 from graph_nodes where kind = 'artifact' and id = $1 and state = 'gone'",
        [c.o.orphan ?? ""]
      ),
  },
  {
    id: "stale-lenses-gone",
    site: "graphcensus.StateStaleLensesGone, the block-index tick's stale lens sweep (graphcensus/orphans.go:228, its owners held before inHeldBatch's transaction, at 76b8381d; events.LockOwnerRows inside pgx.BeginFunc, graphcensus/orphans.go:217-219 at 605c67fb)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "lens"],
    afterHold: ["stale-lens"],
    reach: "census",
    eventual: true,
    request: () => ({
      method: "BOOT",
      path: "boot stale-lenses-gone",
      as: "agent",
      env: { PGAPPNAME: "short-transactions-object-pass" },
    }),
    proof: (c) =>
      rowProof(
        "the stale lens stated gone",
        "select 1 from graph_nodes where kind = 'lens' and id = $1 and state = 'gone'",
        [c.o.staleLens ?? ""]
      ),
  },
  // The graph census's object pass, which a process's first block-index tick owes (and the
  // decisions step's backfill runs): the node of each issue, document, ask and message whose row
  // names none, a batch a transaction under its rows' owners.
  {
    id: "census-object-batch",
    site: "graphcensus.writeObjectBatch, the object pass of a booted process's first block-index tick (graphcensus/projects_backfill.go backfillObjectNodes; the batch's owners held before its transaction at 76b8381d, taken inside it at 605c67fb)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "document"],
    afterHold: ["nodeless-document"],
    reach: "census",
    eventual: true,
    request: () => ({
      method: "BOOT",
      path: "boot census-object-batch",
      as: "agent",
      env: { PGAPPNAME: "short-transactions-object-pass" },
    }),
    proof: (c) =>
      rowProof(
        "the document's node written again",
        "select 1 from graph_nodes n join artifacts a on n.kind = 'artifact' and n.id = a.ref_key where a.id = $1::uuid and n.state <> 'gone'",
        [c.o.document ?? ""]
      ),
  },
  // The graph store backfill's comment pass (`envoy-dispatch backfill-graph-store`): the node of
  // each comment whose row names none, a batch a transaction under its issues' owners.
  {
    id: "census-comment-batch",
    site: "graphcensus.writeCommentBatch, `envoy-dispatch backfill-graph-store`'s comment pass (graphcensus/backfill_comments.go:139, commentOwners :176; the batch's owners held before its transaction at 76b8381d, taken inside it at 605c67fb)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "comment"],
    afterHold: ["unmarked-comment"],
    reach: "census",
    waitingApplication: "short-transactions-backfill-graph-store",
    request: () => ({ method: "COMMAND", path: "backfill-graph-store", as: "agent" }),
    proof: (c) =>
      rowProof(
        "the backfill marked the comment's row again with its node",
        "select 1 from comments where id = $1::uuid and node_kind is not null",
        [c.o.comment ?? ""]
      ),
  },
  // `envoy-dispatch backfill-anchor-blocks`: after the documents' block ids, the block of each
  // legacy quote anchor of a comment or an ask, one row a transaction under its owner.
  {
    id: "backfill-anchor-blocks",
    site: "docs.Service.backfillAnchorBlockOnce, `envoy-dispatch backfill-anchor-blocks`'s anchor pass (docs/anchor_blocks.go; refs.BeginUnderSourceOwner holds the owner before the transaction at 76b8381d, refs.LockItemOwner takes it inside it, docs/anchor_blocks.go:132-138 at 605c67fb)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "anchored-comment"],
    afterHold: ["unpinned-anchor"],
    reach: "census",
    waitingApplication: "short-transactions-backfill-anchor-blocks",
    request: () => ({ method: "COMMAND", path: "backfill-anchor-blocks", as: "agent" }),
    proof: (c) =>
      rowProof(
        "the backfill pinned the comment's anchor to its block again",
        "select 1 from comments where id = $1::uuid and nullif(anchor->>'block_id', '') is not null",
        [c.o.comment ?? ""]
      ),
  },
  // The decisions step's third phase as `envoy-dispatch restore-answered-asks` runs it: the restore
  // of an issue's decisions document's ask block into the issue's spec, one issue a transaction
  // under the issue's owner. This build stores no decisions document (409 DECISIONS_ARE_NODES), so
  // the drive uploads an ordinary document holding an ask block, and under the hold gives it the
  // role a build before stored its decisions document with (decisions-role), the one fact that
  // build's write leaves apart from this one's. Before staging that role, the staging session
  // holds the third phase's own lock until the command waits for it (restore-gate,
  // passRestoreGate), so no server tick restores the staged document first.
  {
    id: "decisions-restore-issue",
    site: "docs.DecisionStep.restoreIssue, `envoy-dispatch restore-answered-asks --project <KEY>` (DecisionStep.RunByHand, then RestoreAndConvert; docs/decision_step_restore.go beginRestore, the issue's owner and its documents' live writes held before BeginHolding, at 43f5d192; pool.Begin, then lockArtifactOwner inside restoreIssueDecisions, docs/decision_step_restore.go:193 and docs/decision_restore.go, at 605c67fb)",
    lock: "owner",
    key: issueKey,
    setup: ["restore-project", "restore-decisions-document"],
    afterHold: ["restore-gate", "decisions-role"],
    reach: "census",
    waitingApplication: "short-transactions-restore-answered-asks",
    request: (c) => ({
      method: "COMMAND",
      path: "restore-answered-asks",
      as: "agent",
      args: ["--project", c.o.project ?? ""],
    }),
    proof: (c) =>
      rowProof(
        "the staged decisions document's ask block moved into the spec: the ask's row names the spec, and the spec has an artifact.version event after the hold",
        `select 1 from asks k
         where k.id = $1::uuid and k.block_artifact_id = $2::uuid
           and exists (select 1 from events e where e.id > $3::bigint and e.type = 'artifact.version'
                       and e.payload->>'artifact_id' = $2::uuid::text)`,
        [c.o.ask ?? "", c.o.doc ?? "", c.o.events ?? "0"]
      ),
  },
  // A recorded deploy's fan-out: each open issue with a live production result of the deploy's
  // repository and program gets a deploy.recorded event, one batch of issues a transaction under
  // their owners. The deploy write wakes the fan-out worker at its commit.
  {
    id: "deploy-fan-out",
    site: "delivery.fanOutBatch, a recorded deploy's fan-out of deploy.recorded (POST /api/v1/deploys, then delivery.RunDeployFanOut; delivery/deploy_fan_out.go fanOutBatchHolding, the batch's owners held before its transaction, at 76b8381d; pool.Begin then broker.LockOwners, delivery/deploy_fan_out.go:73, 101 at 605c67fb)",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "production-check", "role-holder", "result"],
    eventual: true,
    request: (c) => {
      c.o.deployCommit = Array.from(crypto.getRandomValues(new Uint8Array(20)), (byte) =>
        byte.toString(16).padStart(2, "0")
      ).join("");
      return {
        method: "POST",
        path: "/api/v1/deploys",
        as: "agent",
        body: withActor(c, {
          repo: LOCK_WAIT_DEPLOY_REPO,
          program: LOCK_WAIT_DEPLOY_PROGRAM,
          commit: c.o.deployCommit,
        }),
      };
    },
    proof: (c) =>
      rowProof(
        "the deploy announced on the issue: its deploy.recorded event after the hold",
        "select 1 from events where id > $1::bigint and issue_key = $2 and type = 'deploy.recorded'",
        [c.o.events ?? "0", c.o.key ?? ""]
      ),
  },
  // A merged pull request's webhook through the intake, whose head write moves its attribution
  // to the setup's issue (no issue before), which takes that issue's owner: the head tries it and
  // waits outside its transaction, the base waits for it inside.
  {
    id: "pull-request-head-attribution",
    site: "delivery.UpsertPullRequestHead's attribution move (delivery/pull_request_heads.go upsertPullRequestHeadOnce store.TryOwnerLocks, then passHeld outside the transaction, at 76b8381d; broker.LockOwners inside the transaction, delivery/pull_request_heads.go:308, 311, 460 at 605c67fb), a webhook through the intake",
    lock: "owner",
    key: issueKey,
    setup: ["issue", "intake-pull-request"],
    eventual: true,
    waitingApplication: INTAKE_APPLICATION,
    request: (c) => ({
      method: "PUBLISH",
      path: c.o.publishSubject ?? "",
      as: "agent",
      body: c.o.publishBody ?? "",
    }),
    proof: (c) =>
      rowProof(
        "the pull request's attribution moved to the issue, with its issue.pull_request_attribution_changed event after the hold",
        `select 1 from pull_request_heads h where h.repo = $1 and h.number = $2::int and h.issue_key = $3
           and exists (select 1 from events e where e.id > $4::bigint and e.issue_key = $3
                       and e.type = 'issue.pull_request_attribution_changed')`,
        [INTAKE_REPO, c.o.intakeNumber ?? "", c.o.key ?? "", c.o.events ?? "0"]
      ),
  },
];

/**
 * renameLineRefused proves the rename pass's drive past 5 s: the boot's pass logged that the line
 * in flight at the hold failed at its own 5 s lock bound, SQLSTATE 55P03 (store/repo_rename_pass.go's
 * "rewrite a renamed repository's old name", the same line and code at 605c67fb), and the boot went
 * on to listen. The first line, issues.repo, is the one in flight: it spends its whole bound behind
 * the holder, and the projects.default_repo line after it waits only for the rest of the hold, so
 * the release lets it through. The hold drive's boot logs as boot-repo-rename-pass.log, its
 * contention drive's as boot-repo-rename-pass-contention.log (driveSite); the contention drive's
 * proof is the write.
 */
function renameLineRefused(c: SiteContext): SiteProof {
  const log =
    readIfPresent(`${process.env.ST_BOOT_WORK ?? ""}/logs/boot-repo-rename-pass.log`) ?? "";
  return {
    what: "the boot's log line that a rename line failed at its 5 s lock bound (SQLSTATE 55P03)",
    answered:
      c.o.renamedTo !== undefined &&
      log
        .split("\n")
        .some(
          (line) =>
            line.includes(`msg="dispatch: rewrite a renamed repository's old name"`) &&
            line.includes("SQLSTATE 55P03")
        ),
  };
}

/**
 * historyReplacedClosed requires the follower's close after its locked read confirmed replacement.
 * Settlement's close line is not a substitute: at the base it follows settlement's own read,
 * not necessarily a true verdict from historyReplacedUnderLock. The separate process delays its
 * settlements beyond the drive's bound so that close cannot race the follower.
 */
export function historyReplacedClosed(c: SiteContext): SiteProof {
  const log =
    readIfPresent(`${process.env.ST_BOOT_WORK ?? ""}/logs/boot-room-history-replaced.log`) ?? "";
  const closed = log
    .split("\n")
    .some(
      (line) =>
        line.includes('msg="dispatch: closed a document room whose stored history was replaced"') &&
        line.split(/\s+/).includes(`room=${c.o.doc ?? ""}`) &&
        Date.parse(line.match(/(?:^|\s)time=(\S+)/)?.[1] ?? "") * 1000 >=
          Number(c.o.releasedUs ?? Infinity)
    );
  return {
    what: "the resumed process's log line that it closed the document's room, its stored history replaced",
    answered: c.o.doc !== undefined && closed,
  };
}

/** Loopback GitHub answers for the real reconcile/close loops; never contacts a repository. */
function githubWaitServer(
  c: SiteContext,
  name: SetupName,
  record: WaitRecord,
  resources: SiteResources
): void {
  const repo = "short-transactions/lock-waits";
  const number = 100000 + ((crypto.getRandomValues(new Uint32Array(1))[0] ?? 1) % 100000000);
  const sha = "a".repeat(40);
  const permissions = {
    actions: "read",
    contents: "read",
    metadata: "read",
    pull_requests: "write",
    issues: "write",
  };
  const installation = { id: 7, app_id: 17, app_slug: "short-transactions", permissions };
  const repository = {
    id: 71,
    full_name: repo,
    name: "lock-waits",
    owner: { login: "short-transactions" },
  };
  c.o.githubRepo = repo;
  c.o.githubNumber = String(number);
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: async (request) => {
      const path = new URL(request.url).pathname;
      let status = 200;
      let body: unknown;
      if (path === "/app") body = { id: 17, slug: "short-transactions" };
      else if (path === `/repos/${repo}/installation` || path === "/app/installations/7")
        body = installation;
      else if (path === "/app/installations")
        body = [{ ...installation, account: { login: "short-transactions" } }];
      else if (path === "/search/issues")
        body = { total_count: 0, incomplete_results: false, items: [] };
      else if (path === "/app/installations/7/access_tokens" && request.method === "POST") {
        const asked = parseJSON(await request.text());
        body = {
          token: "short-transactions-loopback-token",
          expires_at: new Date(Date.now() + 3600000).toISOString(),
          permissions: member(asked, "permissions") ?? permissions,
          repositories: [repository],
        };
        status = 201;
      } else if (path === "/installation/repositories")
        body = { total_count: 1, repositories: [repository] };
      else if (path === `/repos/${repo}`)
        body = { ...repository, archived: false, disabled: false };
      else if (path === `/repos/${repo}/pulls/${number}`) {
        body = {
          number,
          state: "closed",
          merged: name === "github-deployed",
          merged_at: name === "github-deployed" ? new Date().toISOString() : null,
          closed_at: new Date().toISOString(),
          locked: false,
          title: `${c.o.key} recipe lock wait`,
          body: `dispatch://${c.o.key}`,
          html_url: `https://github.com/${repo}/pull/${number}`,
          head: { sha, ref: c.o.key, repo: { full_name: repo } },
          base: { ref: "main", repo: { full_name: repo, archived: false } },
          user: { login: "short-transactions" },
          merge_commit_sha: sha,
          additions: 1,
          deletions: 0,
          created_at: new Date(Date.now() - 3600000).toISOString(),
          updated_at: new Date().toISOString(),
        };
      } else if (path === `/repos/${repo}/issues/${number}/events`) {
        body = [
          {
            id: 81,
            event: "closed",
            created_at: new Date().toISOString(),
            actor: { login: "short-transactions[bot]", type: "Bot" },
          },
        ];
      } else if (/\/actions\/workflows\/.+\/runs$/.test(path) || /\/actions\/runs$/.test(path)) {
        body = { total_count: 0, workflow_runs: [] };
      } else if (path.endsWith("/commits") || path.endsWith("/comments")) body = [];
      else {
        status = 404;
        body = { message: "No loopback fixture answer for this GitHub read" };
      }
      record.setup.push({
        name,
        status,
        detail: `staged: GitHub ${request.method} ${path} answered ${status}, because the drive must not read or change a real repository`,
      });
      return Response.json(body, {
        status,
        headers: {
          "x-ratelimit-resource": "core",
          "x-ratelimit-limit": "5000",
          "x-ratelimit-remaining": "4900",
          "x-ratelimit-reset": String(Math.floor(Date.now() / 1000) + 3600),
        },
      });
    },
  });
  resources.cleanups.push(() => {
    server.stop(true);
  });
  const key = generateKeyPairSync("rsa", {
    modulusLength: 2048,
    publicKeyEncoding: { type: "spki", format: "pem" },
    privateKeyEncoding: { type: "pkcs1", format: "pem" },
  });
  c.o.githubURL = `http://127.0.0.1:${server.port}`;
  c.o.githubPEM = Buffer.from(key.privateKey).toString("base64");
}

/** Boot the real delivery loop using only the loopback fixture's throwaway App identity. */
function githubWaitBoot(c: SiteContext, close: boolean): SiteRequest {
  return {
    method: "BOOT",
    path: close ? "boot PR close recorder" : "boot deployed event recorder",
    as: "agent",
    env: {
      DISPATCH_TEST_HOOKS: "1",
      DISPATCH_TEST_RECONCILE_AT_START: "1",
      DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL: "2s",
      DISPATCH_APP_CLIENT_ID: "short-transactions",
      DISPATCH_APP_PEM_B64: c.o.githubPEM ?? "",
      DISPATCH_GITHUB_API_BASE: c.o.githubURL ?? "",
      ...(close ? { DISPATCH_CLOSE_PULL_REQUESTS: "on" } : {}),
      PGAPPNAME: close ? "short-transactions-pr-close" : "short-transactions-deployed",
    },
  };
}

/** A merged pull request of INTAKE_REPO the loopback GitHub answers for (intake-pull-request). */
interface IntakePullRequest {
  number: number;
  title: string;
  headSha: string;
  headRef: string;
  mergeSha: string;
  createdAt: string;
  mergedAt: string;
}

/** A finished production deploy run of INTAKE_REPO the loopback GitHub answers for (intake-run). */
interface IntakeRun {
  id: number;
  headSha: string;
  startedAt: string;
  completedAt: string;
}

/**
 * IntakeServer is the phase's delivery intake: a second boot of the server under test on the
 * run's database with NATS and a throwaway GitHub App whose calls go to a loopback GitHub, which
 * holds the intake's durable (`delivery-events`) and handles each envelope the claim sites
 * publish, as production's intake handles GitHub's webhooks that Envoy relays. The loopback
 * answers the pull requests and runs the sites registered and the App's own reads; nothing else.
 */
interface IntakeServer {
  url: string;
  booted: BootedServer;
  logName: string;
  pulls: Map<number, IntakePullRequest>;
  runs: Map<number, IntakeRun>;
  /** GitHub's calls the loopback answered, by method and path pattern, with their status. */
  answered: Map<string, number>;
  /** The settings a boot reads the loopback GitHub with: the App's identity and the API's base. */
  githubEnv: Record<string, string>;
  stopGitHub: () => void;
  /** Puts back the delivery settings that stood before the intake staged its own. */
  restoreSettings: () => Promise<void>;
}

/**
 * intakeServer is the phase's intake server (IntakeServer), booted the first time a claim site or
 * a Legion site asks for it. The auxiliary server with NATS is stopped first: it would hold the
 * intakes' durables and leave this server standing by. The delivery settings are staged before the
 * boot, because the server reads them at its boot (delivery.SettingsCache): the deploy repository
 * INTAKE_REPO, its deploy workflow and production job, and INTAKE_AUTHOR as the population. It
 * answers once the server listens and its log says it took the hold of both durables: the
 * delivery intake's and the Legion state intake's.
 */
async function intakeServer(phase: Phase): Promise<IntakeServer> {
  if (phase.intake !== null) return phase.intake;
  if (phase.bootScript === undefined || phase.natsUrl === undefined)
    throw new Error("the intake server needs --boot-script and --nats-url");
  if (phase.aux?.nats === true) {
    await phase.aux.booted.stop();
    phase.aux = null;
  }
  const pulls = new Map<number, IntakePullRequest>();
  const runs = new Map<number, IntakeRun>();
  const answered = new Map<string, number>();
  const permissions = {
    actions: "read",
    checks: "write",
    contents: "read",
    metadata: "read",
    pull_requests: "write",
    issues: "write",
  };
  const installation = { id: 7, app_id: 17, app_slug: "short-transactions", permissions };
  const repository = {
    id: 72,
    full_name: INTAKE_REPO,
    name: INTAKE_NAME,
    owner: { login: INTAKE_OWNER },
    archived: false,
    disabled: false,
  };
  const base = `/repos/${INTAKE_REPO}`;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: async (request) => {
      const url = new URL(request.url);
      const path = url.pathname;
      let status = 200;
      let body: unknown;
      let pattern = path;
      const pull = /^\/repos\/[^/]+\/[^/]+\/pulls\/([0-9]+)(\/commits)?$/.exec(path);
      const run = /^\/repos\/[^/]+\/[^/]+\/actions\/runs\/([0-9]+)(\/jobs)?$/.exec(path);
      if (path === "/app") body = { id: 17, slug: "short-transactions" };
      else if (path === `${base}/installation` || path === "/app/installations/7")
        body = installation;
      else if (path === "/app/installations")
        body = [{ ...installation, account: { login: INTAKE_OWNER } }];
      else if (path === "/app/installations/7/access_tokens" && request.method === "POST") {
        const asked = parseJSON(await request.text());
        body = {
          token: "short-transactions-intake-token",
          expires_at: new Date(Date.now() + 3600000).toISOString(),
          permissions: member(asked, "permissions") ?? permissions,
          repositories: [repository],
        };
        status = 201;
      } else if (path === "/installation/repositories")
        body = { total_count: 1, repositories: [repository] };
      else if (path === base) body = repository;
      else if (pull !== null && path.startsWith(`${base}/`)) {
        const found = pulls.get(Number(pull[1]));
        pattern = `${base}/pulls/{number}${pull[2] ?? ""}`;
        if (found === undefined) {
          status = 404;
          body = { message: "Not Found" };
        } else if (pull[2] !== undefined) {
          body =
            url.searchParams.get("page") === "2"
              ? []
              : [
                  {
                    sha: found.headSha,
                    commit: { message: "feat: a lock wait", author: { date: found.createdAt } },
                  },
                ];
        } else {
          body = {
            number: found.number,
            state: "closed",
            merged: true,
            locked: false,
            title: found.title,
            body: "",
            html_url: `https://github.com/${INTAKE_REPO}/pull/${found.number}`,
            user: { login: INTAKE_AUTHOR },
            labels: [{ name: "non-task" }],
            created_at: found.createdAt,
            updated_at: found.mergedAt,
            closed_at: found.mergedAt,
            merged_at: found.mergedAt,
            merge_commit_sha: found.mergeSha,
            additions: 10,
            deletions: 2,
            head: { ref: found.headRef, sha: found.headSha, repo: { full_name: INTAKE_REPO } },
            base: { ref: "main", repo: { full_name: INTAKE_REPO, archived: false } },
          };
        }
      } else if (run !== null && path.startsWith(`${base}/`)) {
        const found = runs.get(Number(run[1]));
        pattern = `${base}/actions/runs/{id}${run[2] ?? ""}`;
        if (found === undefined) {
          status = 404;
          body = { message: "Not Found" };
        } else if (run[2] !== undefined) {
          body = {
            total_count: 1,
            jobs: [
              {
                name: INTAKE_RELEASE_JOB,
                status: "completed",
                conclusion: "success",
                started_at: found.startedAt,
                completed_at: found.completedAt,
              },
            ],
          };
        } else {
          body = {
            id: found.id,
            path: INTAKE_DEPLOY_WORKFLOW,
            run_attempt: 1,
            head_sha: found.headSha,
            status: "completed",
            conclusion: "success",
            html_url: `https://github.com/${INTAKE_REPO}/actions/runs/${found.id}`,
            head_branch: "main",
            event: "push",
            created_at: found.startedAt,
            run_started_at: found.startedAt,
            updated_at: found.completedAt,
            head_commit: {
              id: found.headSha,
              message: "chore: a lock wait",
              timestamp: found.startedAt,
            },
          };
        }
      } else if (path === "/search/issues") {
        body = { total_count: 0, incomplete_results: false, items: [] };
      } else if (path === "/graphql" && request.method === "POST") {
        // The merge window's read of the repository's default branch and merge queue
        // (delivery.readQueue): main at INTAKE_BASE_SHA and no merge queue. Every other window
        // query is answered with no data, which ends the pass's read of the repository after the
        // park it makes before them.
        const query = stringMember(parseJSON(await request.text()), "query") ?? "";
        body = query.includes("mergeQueue")
          ? {
              data: {
                repository: {
                  nameWithOwner: INTAKE_REPO,
                  defaultBranchRef: { name: "main", target: { oid: INTAKE_BASE_SHA } },
                  mergeQueue: null,
                },
                rateLimit: { cost: 1 },
              },
            }
          : {
              data: null,
              errors: [{ type: "NOT_FOUND", message: "No loopback answer for this GitHub query" }],
            };
      } else if (path === `${base}/rules/branches/main`) {
        // The default branch's rules (delivery.readRules): none.
        body = [];
      } else if (path.startsWith(`${base}/commits/`) && path.endsWith("/check-runs")) {
        // The check runs published at a head (mergewindow.Evaluator.observePublications): none.
        body = { total_count: 0, check_runs: [] };
      } else if (path === `${base}/check-runs` && request.method === "POST") {
        // The merge window's check run at a head (mergewindow.Evaluator.post): made.
        const posted = parseJSON(await request.text());
        status = 201;
        body = {
          id: 900000 + ((crypto.getRandomValues(new Uint32Array(1))[0] ?? 1) % 100000),
          head_sha: stringMember(posted, "head_sha") ?? "",
          name: stringMember(posted, "name") ?? "",
          status: "completed",
          conclusion: stringMember(posted, "conclusion") ?? "",
        };
      } else if (/\/check-runs\/[0-9]+$/.test(path) && request.method === "PATCH") {
        pattern = `${base}/check-runs/{id}`;
        body = { id: Number(path.slice(path.lastIndexOf("/") + 1)) };
      } else if (/\/actions\/workflows\/.+\/runs$/.test(path) || /\/actions\/runs$/.test(path)) {
        body = { total_count: 0, workflow_runs: [] };
      } else if (path.endsWith("/commits") || path.endsWith("/comments")) {
        body = [];
      } else {
        status = 404;
        body = { message: "No loopback answer for this GitHub read" };
      }
      const key = `${request.method} ${pattern} ${status}`;
      answered.set(key, (answered.get(key) ?? 0) + 1);
      return Response.json(body, {
        status,
        headers: {
          "x-ratelimit-resource": "core",
          "x-ratelimit-limit": "5000",
          "x-ratelimit-remaining": "4900",
          "x-ratelimit-reset": String(Math.floor(Date.now() / 1000) + 3600),
        },
      });
    },
  });
  const key = generateKeyPairSync("rsa", {
    modulusLength: 2048,
    publicKeyEncoding: { type: "spki", format: "pem" },
    privateKeyEncoding: { type: "pkcs1", format: "pem" },
  });
  const previous: { settings: unknown }[] = await phase.stage`
    select row_to_json(s) as settings from delivery_settings s`;
  const saved = previous[0]?.settings;
  const restoreSettings = () => restoreDeliverySettings(phase.stage, saved);
  await phase.stage`
    insert into delivery_settings(singleton, deploy_repo, deploy_workflow_path, production_job_names,
      pr_checks_workflow_path, population_authors, excluded_repos, updated_by)
    values (true, ${INTAKE_REPO}, ${INTAKE_DEPLOY_WORKFLOW}, array[${INTAKE_RELEASE_JOB}]::text[],
      ${INTAKE_PR_CHECKS_WORKFLOW}, array[${INTAKE_AUTHOR}]::text[], '{}',
      '{"kind":"system","id":"short-transactions"}'::jsonb)
    on conflict (singleton) do update set deploy_repo = excluded.deploy_repo,
      deploy_workflow_path = excluded.deploy_workflow_path,
      production_job_names = excluded.production_job_names,
      pr_checks_workflow_path = excluded.pr_checks_workflow_path,
      population_authors = excluded.population_authors, excluded_repos = excluded.excluded_repos`;
  const logName = `boot-intake-${phase.intakeStarts++}`;
  const githubEnv = {
    DISPATCH_APP_CLIENT_ID: "short-transactions",
    DISPATCH_APP_PEM_B64: Buffer.from(key.privateKey).toString("base64"),
    DISPATCH_GITHUB_API_BASE: `http://127.0.0.1:${server.port}`,
  };
  const booted = bootServer(
    phase.bootScript,
    logName,
    { ...githubEnv, BASELINE_NATS_URL: phase.natsUrl, PGAPPNAME: INTAKE_APPLICATION },
    phase.plan.boot_reach_limit_s
  );
  const stopAll = async (): Promise<void> => {
    await booted.stop();
    server.stop(true);
    await restoreSettings();
  };
  const answer = await booted.answer;
  if (answer.status !== 200) {
    await stopAll();
    throw new Error(`the intake server did not boot: ${answer.error ?? answer.status}`);
  }
  // Each intake handles nothing until it holds its durable (delivery.heldDurable.take): the
  // delivery intake's, which the claim sites' deliveries reach, and the Legion state intake's,
  // which a Legion site's write of its project's setting wakes (legion.Intake.SettingsChanged).
  const heldBy = performance.now() + phase.plan.boot_reach_limit_s * 1000;
  const logPath = `${process.env.ST_BOOT_WORK ?? ""}/logs/${logName}.log`;
  for (const durable of ["delivery-events", "legion-state-events"]) {
    while (
      !(readIfPresent(logPath) ?? "")
        .split("\n")
        .some(
          (line) =>
            line.includes(`msg="dispatch delivery: took the intake's hold"`) &&
            line.includes(`name=${durable}`)
        )
    ) {
      if (performance.now() >= heldBy) {
        await stopAll();
        throw new Error(
          `the intake server did not take the ${durable} durable's hold within ${phase.plan.boot_reach_limit_s} s`
        );
      }
      await Bun.sleep(phase.plan.poll_ms);
    }
  }
  phase.intake = {
    url: stringMember(parseJSON(answer.text), "address") ?? "",
    booted,
    logName,
    pulls,
    runs,
    answered,
    stopGitHub: () => server.stop(true),
    restoreSettings,
    githubEnv,
  };
  return phase.intake;
}

/** Restore atomically; ::text prevents the driver encoding the saved JSON object twice. */
export async function restoreDeliverySettings(sql: SQL, saved: unknown): Promise<void> {
  await sql.begin(async (tx) => {
    await tx`delete from delivery_settings`;
    if (saved !== undefined)
      await tx`insert into delivery_settings
        select * from json_populate_record(null::delivery_settings, ${JSON.stringify(saved)}::text::json)`;
  });
}

/** stopIntake stops the phase's intake server and its loopback, and puts the settings back. */
async function stopIntake(phase: Phase): Promise<void> {
  const intake = phase.intake;
  phase.intake = null;
  if (intake === null) return;
  try {
    await intake.booted.stop();
  } finally {
    intake.stopGitHub();
    await intake.restoreSettings();
  }
}

/**
 * natsPublish publishes body on subject over a NATS connection of its own to url, as Envoy's relay
 * publishes a GitHub webhook's envelope (a subject the notification stream carries, so JetStream
 * stores it for the intake's durable), and answers once the server's PONG says it took it.
 */
async function natsPublish(url: string, subject: string, body: string): Promise<Answer> {
  const startUs = nowMicros();
  const address = new URL(url);
  const done = Promise.withResolvers<void>();
  let buffer = "";
  const socket = await Bun.connect({
    hostname: address.hostname,
    port: Number(address.port),
    socket: {
      open(socket) {
        socket.write(
          'CONNECT {"verbose":false,"pedantic":false,"lang":"bun","version":"short-transactions","protocol":1}\r\n' +
            `PUB ${subject} ${Buffer.byteLength(body)}\r\n${body}\r\nPING\r\n`
        );
      },
      data(socket, bytes) {
        buffer += bytes.toString();
        for (let end = buffer.indexOf("\r\n"); end >= 0; end = buffer.indexOf("\r\n")) {
          const line = buffer.slice(0, end);
          buffer = buffer.slice(end + 2);
          if (line === "PONG") done.resolve();
          else if (line === "PING") socket.write("PONG\r\n");
          else if (line.startsWith("-ERR")) done.reject(new Error(`NATS refused: ${line}`));
        }
      },
      error(_socket, error) {
        done.reject(error);
      },
      close() {
        done.reject(new Error("the NATS connection closed before the publish was taken"));
      },
    },
  });
  const timeout = setTimeout(
    () => done.reject(new Error("NATS took no publish within 10 s")),
    10_000
  );
  try {
    await done.promise;
    return {
      status: 200,
      text: JSON.stringify({ published: subject }),
      startUs,
      endUs: nowMicros(),
    };
  } catch (error) {
    return { status: 0, text: "", error: messageOf(error), startUs, endUs: nowMicros() };
  } finally {
    clearTimeout(timeout);
    socket.end();
  }
}

/**
 * ChangeArrival is one delivery settings write as the watch saw it land, read every 20 ms: when
 * its row first stood committed (its marker among the excluded repositories), when its change row
 * first stood in delivery_changes, that row's seq and the time the row's own insert stamped, and
 * the time from the one to the other.
 */
interface ChangeArrival {
  marker: string;
  committed_us: number | null;
  arrived_us: number | null;
  seq: number | null;
  at_us: number | null;
  arrival_ms: number | null;
}

/**
 * followChangeLog follows the delivery settings write that names marker from its commit to its
 * change row's arrival in delivery_changes (kind settings, a seq above seqBefore), within limitMs.
 * At the base the write's own trigger inserts that row in the write's transaction; at a head with
 * the change outbox the write commits its pending row, and the drain moves it in later.
 */
async function followChangeLog(
  phase: Phase,
  marker: string,
  seqBefore: number,
  limitMs: number
): Promise<ChangeArrival> {
  const arrival: ChangeArrival = {
    marker,
    committed_us: null,
    arrived_us: null,
    seq: null,
    at_us: null,
    arrival_ms: null,
  };
  const by = performance.now() + limitMs;
  while (arrival.arrived_us === null && performance.now() < by) {
    const rows: { committed: boolean; seq: number | null; at_us: number | null; t_us: number }[] =
      await phase.watch`
        select exists (select 1 from delivery_settings where ${marker} = any(excluded_repos)) as committed,
               c.seq::float8 as seq, (extract(epoch from c.at) * 1000000)::float8 as at_us,
               (extract(epoch from clock_timestamp()) * 1000000)::float8 as t_us
        from (select 1) one
        left join lateral (select seq, at from delivery_changes
                           where kind = 'settings' and seq > ${seqBefore}::bigint
                           order by seq limit 1) c on true`;
    const row = rows[0];
    if (row?.committed === true && arrival.committed_us === null)
      arrival.committed_us = Math.round(row.t_us);
    if (row !== undefined && row.seq !== null && arrival.committed_us !== null) {
      arrival.arrived_us = Math.round(row.t_us);
      arrival.seq = row.seq;
      arrival.at_us = row.at_us === null ? null : Math.round(row.at_us);
      arrival.arrival_ms = (arrival.arrived_us - arrival.committed_us) / 1000;
    } else {
      await Bun.sleep(20);
    }
  }
  return arrival;
}

/**
 * deliverySettingsBody is the intake's delivery settings (intakeServer) as `PUT
 * /api/v2/settings/delivery` writes them, with marker, a repository name of the drive's own, among
 * the excluded repositories, which tells this write's row from every other's.
 */
function deliverySettingsBody(c: SiteContext, marker: string): Record<string, unknown> {
  return withActor(c, {
    deploy_repo: INTAKE_REPO,
    deploy_workflow_path: INTAKE_DEPLOY_WORKFLOW,
    production_job_names: [INTAKE_RELEASE_JOB],
    pr_checks_workflow_path: INTAKE_PR_CHECKS_WORKFLOW,
    population_authors: [INTAKE_AUTHOR],
    excluded_repos: [marker],
  });
}

/**
 * intakeEnvelope is the envelope Envoy's relay publishes for one GitHub webhook delivery: GitHub's
 * delivery id as its source event, the subject as its topic and the webhook's facts as its
 * payload, a JSON object of strings (delivery.flatPayload), as the delivery tests publish it.
 */
function intakeEnvelope(delivery: string, topic: string, payload: Record<string, string>): string {
  const id = `short-transactions-${crypto.randomUUID()}`;
  return JSON.stringify({
    event_id: id,
    source: "github",
    source_event_id: delivery,
    topic,
    dedupe_key: id,
    issued_at: Math.floor(Date.now() / 1000),
    payload_summary: "",
    payload: JSON.stringify(payload),
    trace_id: id,
  });
}

export interface ReadTrapSample {
  t_us: number;
  blocking_pids: number[];
  holder: Record<string, unknown> | null;
  blockers: Record<string, unknown>[];
  relation_holders: Record<string, unknown>[];
}

export interface ReadTrapRecord {
  table: string;
  pid: number;
  backend_start_us: number;
  budget_ms: number;
  started_us: number;
  ended_us: number;
  taken: boolean;
  samples: ReadTrapSample[];
  timeout: ReadTrapSample | null;
  /** No request was queued: a waiting transaction already held the read table's relation lock. */
  skipped?: string;
  error?: string;
}

/**
 * One queued request, with the same total 5 s budget as the old ten 500 ms attempts.
 * Cancelling and requeuing let fresh readers enter ahead of the trap. Every sampled blocker
 * and the timeout's remaining relation holders stay evidence; no waiting work is excluded.
 */
export async function takeReadTrap(
  holder: SQL,
  watch: SQL,
  table: string
): Promise<ReadTrapRecord> {
  const identity = await sessionOf(holder);
  const record: ReadTrapRecord = {
    table,
    pid: identity.pid,
    backend_start_us: identity.backend_start_us,
    budget_ms: 5000,
    started_us: nowMicros(),
    ended_us: 0,
    taken: false,
    samples: [],
    timeout: null,
  };
  const deadline = performance.now() + record.budget_ms;
  const sample = async (): Promise<ReadTrapSample> => {
    const rows: ReadTrapSample[] = await watch`
      with waiting as materialized (
        select pg_blocking_pids(${identity.pid}) as pids
      ), backends as materialized (
        select a.pid, (extract(epoch from a.backend_start) * 1000000)::float8 as backend_start_us,
          coalesce((select l.virtualxid from pg_locks l where l.pid=a.pid
            and l.locktype='virtualxid' and l.granted limit 1), '') as vxid,
          (extract(epoch from a.xact_start) * 1000000)::float8 as xact_start_us,
          a.state, a.wait_event_type, a.wait_event, a.query
        from pg_stat_activity a
      )
      select (extract(epoch from clock_timestamp()) * 1000000)::float8 as t_us,
        waiting.pids as blocking_pids,
        (select row_to_json(a) from backends a where a.pid=${identity.pid}) as holder,
        (select coalesce(json_agg(a), '[]') from backends a where a.pid=any(waiting.pids)) as blockers,
        (select coalesce(json_agg(a), '[]') from backends a where a.pid<>${identity.pid}
          and exists(select 1 from pg_locks l where l.pid=a.pid and l.locktype='relation'
            and l.relation=${table}::regclass and l.granted)) as relation_holders
      from waiting`;
    const value = rows[0];
    if (value === undefined) throw new Error("the read trap's blocker census returned no row");
    // Bun returns int4[] as Int32Array; keep the journal's PID list a JSON array.
    if (!Array.isArray(value.blocking_pids))
      value.blocking_pids = Array.from<number>(value.blocking_pids);
    return value;
  };
  await holder.unsafe("begin");
  let failure: unknown;
  let done = false;
  let acquiring: Promise<unknown> | undefined;
  try {
    const remaining = Math.max(1, Math.floor(deadline - performance.now()));
    await holder.unsafe(`set local lock_timeout = '${remaining}ms'`);
    acquiring = holder
      .unsafe(`lock table public.${table} in access exclusive mode`)
      .then(
        () => {
          record.taken = true;
        },
        (error) => {
          failure = error;
        }
      )
      .finally(() => {
        done = true;
      });
    while (!done) {
      record.samples.push(await sample());
      if (!done) await Bun.sleep(CONTENTION_INTERVAL_MS);
    }
    await acquiring;
    if (failure !== undefined) {
      record.error = messageOf(failure);
      record.timeout = await sample();
    }
  } catch (error) {
    record.error = messageOf(error);
    await acquiring;
    record.taken = false;
  } finally {
    record.ended_us = nowMicros();
    if (!record.taken) await holder.unsafe("rollback");
  }
  return record;
}

/**
 * Follow a preheld relation lock through the protected SELECT to the transaction's end. Read
 * continuously across release: these SELECTs can finish between the regular sampler's ticks.
 * Every observation keeps activity and the relation lock together; ownership without the
 * actual SELECT, a changed transaction start or a missing end supplies no read witness.
 */
async function followReadTransaction(
  watch: SQL,
  witness: NonNullable<WaitRecord["read_witness"]>,
  limitMs: number
): Promise<void> {
  witness.activity = [];
  witness.ended_us = null;
  const by = performance.now() + limitMs;
  while (performance.now() < by) {
    const rows: ReadActivity[] = await watch`
      select (extract(epoch from clock_timestamp()) * 1000000)::float8 as t_us,
             a.pid, (extract(epoch from a.backend_start) * 1000000)::float8 as backend_start_us,
             (extract(epoch from a.xact_start) * 1000000)::float8 as xact_start_us,
             (extract(epoch from a.query_start) * 1000000)::float8 as query_start_us,
             coalesce(a.query, '') as query, coalesce(l.virtualtransaction, '') as vxid, l.mode
      from (values (1)) seed(n)
      left join pg_stat_activity a on a.pid = ${witness.pid}
      left join lateral (
        select virtualtransaction, mode from pg_locks
        where pid = a.pid and locktype = 'relation'
          and relation = ${witness.table}::regclass and granted
        order by mode limit 1
      ) l on true`;
    const row = rows[0];
    if (row === undefined) throw new Error("following the protected read returned no row");
    row.t_us = Math.round(row.t_us);
    witness.activity.push(row);
    if (
      row.pid !== witness.pid ||
      row.backend_start_us !== witness.backend_start_us ||
      row.xact_start_us !== witness.xact_start_us ||
      (row.vxid !== "" && row.vxid !== witness.vxid)
    ) {
      witness.ended_us = row.t_us;
      return;
    }
  }
}

/**
 * RestoreGatePass is how the decisions step's third-phase lock passed from the staging session to
 * the restore command (passRestoreGate): the command's backend, how long its try of the lock had
 * waited when the staging session freed it, and when that backend was read holding it.
 */
interface RestoreGatePass {
  pid: number;
  backend_start_us: number;
  try_waited_ms: number;
  freed_us: number;
  held_us: number;
}

/**
 * passRestoreGate gives the decisions step's third-phase lock (RESTORE_LOCK), which the staging
 * session stage holds from the restore-gate setup step, to the command whose backend shows
 * application. A waiter for a session lock waits in tries of at most 2 s, queueing again after
 * each (store.SessionLockTry), so stage frees the lock only while that backend waits in a try that
 * began under 1.5 s before: Postgres grants a freed lock to the backend queued for it as it frees
 * it, and a server tick's later try of the lock (DecisionStep.Tick) finds it held and skips the
 * phase. It then reads that backend holding the lock. It throws where the command ends before it
 * waits, or no backend of it waits within limitS, or the lock goes to any other backend.
 */
async function passRestoreGate(
  stage: SQL,
  watch: SQL,
  application: string,
  limitS: number,
  pollMs: number,
  ended: () => boolean
): Promise<RestoreGatePass> {
  const by = performance.now() + limitS * 1000;
  let waiting: { pid: number; backend_start_us: number; try_ms: number } | undefined;
  while (waiting === undefined) {
    if (ended())
      throw new Error(
        "the command ended before it waited for the decisions step's third-phase lock"
      );
    const rows: { pid: number; backend_start_us: number; try_ms: number }[] = await watch`
      select a.pid, (extract(epoch from a.backend_start) * 1000000)::float8 as backend_start_us,
             (extract(epoch from clock_timestamp() - a.query_start) * 1000)::float8 as try_ms
      from pg_locks l join pg_stat_activity a on a.pid = l.pid
      where l.locktype = 'advisory' and not l.granted
        and l.classid = ${RESTORE_LOCK_CLASSID}::oid and l.objid = ${RESTORE_LOCK_OBJID}::oid
        and l.objsubid = 1 and a.application_name = ${application}`;
    const row = rows[0];
    if (row !== undefined && row.try_ms < 1500) {
      waiting = row;
    } else if (performance.now() >= by) {
      throw new Error(
        `the command did not wait for the decisions step's third-phase lock within ${limitS} s`
      );
    } else {
      await Bun.sleep(pollMs);
    }
  }
  const freed: { freed: boolean }[] =
    await stage`select pg_advisory_unlock(${RESTORE_LOCK}::bigint) as freed`;
  if (freed[0]?.freed !== true)
    throw new Error("the staging session no longer held the decisions step's third-phase lock");
  const freedUs = nowMicros();
  const heldBy = performance.now() + limitS * 1000;
  for (;;) {
    const rows: { mine: boolean; other: boolean }[] = await watch`
      select bool_or(l.pid = ${waiting.pid}) as mine, bool_or(l.pid <> ${waiting.pid}) as other
      from pg_locks l
      where l.locktype = 'advisory' and l.granted
        and l.classid = ${RESTORE_LOCK_CLASSID}::oid and l.objid = ${RESTORE_LOCK_OBJID}::oid
        and l.objsubid = 1`;
    if (rows[0]?.other === true)
      throw new Error(
        "the decisions step's third-phase lock went to another backend than the command's"
      );
    if (rows[0]?.mine === true) {
      return {
        pid: waiting.pid,
        backend_start_us: waiting.backend_start_us,
        try_waited_ms: Math.round(waiting.try_ms),
        freed_us: freedUs,
        held_us: nowMicros(),
      };
    }
    if (performance.now() >= heldBy)
      throw new Error("the command's backend did not take the decisions step's third-phase lock");
    await Bun.sleep(pollMs);
  }
}

/**
 * claimSite is one claim site (lock "claim"): its setup stages the delivery the intake server
 * handles (intake-pull-request or intake-run, after which c.o.delivery names it), the holder holds
 * an older uncommitted claim of effect for that delivery, and the request publishes the delivery's
 * envelope, as Envoy's relay hands GitHub's redelivery of the webhook on. The effect's claim
 * try, its wait and the effect's write are the intake server's (INTAKE_APPLICATION), the
 * redelivery's work completes after the holder's rollback, and its proof is the server's claim of
 * effect, which commits with the effect's write, committed after the hold. The sites' code is at
 * 7a8110f0 (delivery.claimEffect's 1 ms try, then waitForClaim's rollback-only probes outside the
 * effect's transaction); at 605c67fb the claim waits inside it.
 */
function claimSite(
  id: string,
  site: string,
  effect: (c: SiteContext) => string,
  setup: SetupName[],
  what: string
): Site {
  return {
    id,
    site: `${site}, a redelivered webhook through the intake (an older claim of the same delivery held)`,
    lock: "claim",
    key: (c) => c.o.delivery ?? "",
    claim: effect,
    setup,
    eventual: true,
    waitingApplication: INTAKE_APPLICATION,
    request: (c) => ({
      method: "PUBLISH",
      path: c.o.publishSubject ?? "",
      as: "agent",
      body: c.o.publishBody ?? "",
    }),
    proof: (c) =>
      rowProof(
        `the redelivery's ${what}, committed with its claim of ${c.o.claimEffect ?? ""}`,
        `select 1 from applied_deliveries where delivery_id = $1 and effect = $2
           and applied_at >= to_timestamp($3::float8 / 1000000)`,
        [c.o.delivery ?? "", c.o.claimEffect ?? "", c.o.heldUs ?? "0"]
      ),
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
 * askWithdrawnAgain proves an ask repair's write (open-ask-on-closed-issue): the staged open ask
 * of the closed issue withdrawn again, with an ask.resolved event of the issue after the hold. The
 * boot only listens once its repair pass has returned.
 */
function askWithdrawnAgain(c: SiteContext): SiteProof {
  return rowProof(
    "the staged open ask withdrawn again, with the issue's ask.resolved event after the hold",
    `select 1 from asks a where a.id = $1::uuid and a.state = 'resolved' and a.resolution->>'kind' = 'withdrawn'
       and exists (select 1 from events e where e.id > $2::bigint and e.issue_key = $3 and e.type = 'ask.resolved')`,
    [c.o.ask ?? "", c.o.events ?? "0", c.o.key ?? ""]
  );
}

/** The covered spec of the spec sites' child issue, a text The Spec's form takes. */
const SPEC_TREE_TEXT = "# The Spec\n\nThe covered design.\n";

/**
 * The covered spec of the settlement carry's child issue: the same text and a block ask, whose
 * answer changes only the block's server-owned attributes, so the version the answer's settlement
 * writes carries the person's approval (docs' carry of an answered block).
 */
const SPEC_ASK_BLOCK = "carry-region";
const SPEC_ASK_OPTION = "East";
const SPEC_ASK_TEXT = `${SPEC_TREE_TEXT}\n:::ask{#${SPEC_ASK_BLOCK} urgency="low" multiple="false"}\nWhich region goes first?\n\n- ${SPEC_ASK_OPTION}: The quiet one.\n- West: The busy one.\n:::\n`;

/**
 * The document the restore drive stages as a build before's decisions document: a section and a
 * block ask in it, the form docs' restore fixtures give a decisions document
 * (decision_restore_test.go), which the restore moves into the spec whatever its answer state.
 */
const RESTORE_ASK_BLOCK = "q-restore";
const RESTORE_DECISIONS_TEXT = `# Decisions\n\n## Which region went first\n\n:::ask{#${RESTORE_ASK_BLOCK} urgency="low" multiple="false"}\nWhich region went first?\n\n- East: The quiet one.\n- West: The busy one.\n:::\n`;

/**
 * The decisions step's third-phase lock (docs' decisionRestoreLock, "DRESTORE", the same at
 * 605c67fb and 43f5d192): one session-level advisory key, which pg_locks shows as classid
 * RESTORE_LOCK_CLASSID and objid RESTORE_LOCK_OBJID with objsubid 1.
 */
const RESTORE_LOCK = "4923073566868460101";
const RESTORE_LOCK_CLASSID = 1146242387;
const RESTORE_LOCK_OBJID = 1414484549;

/**
 * The URL the held write of a Legion setting names: a host with no daemon, which the setting's
 * rule takes (api's legionStateURL) and a read of which the intake records as failed.
 */
const LEGION_SETTING_MOVED = "http://127.0.0.1:9";

/** legionSettingWrite is the agent's write of the drive's project's Legion daemon, naming url. */
function legionSettingWrite(c: SiteContext, url: string): SiteRequest {
  return {
    method: "PUT",
    path: `/api/v2/projects/${c.o.project}/legion/daemon`,
    as: "agent",
    body: withActor(c, { state_url: url }),
  };
}

/**
 * ownProjectKey is the key of a project a drive makes for itself: LW and six random capital
 * letters, a key no fixture project and no earlier drive holds.
 */
function ownProjectKey(): string {
  return `LW${Array.from(crypto.getRandomValues(new Uint8Array(6)), (byte) => String.fromCharCode(65 + (byte % 26))).join("")}`;
}

/**
 * Every moved wait without an implemented real-process drive is listed here, with its reason; an
 * entry holds every run nonpassing. There are no named-test exceptions: a site leaves this list
 * only for a drive in SITES that executes the same call site. It lists none: the restore of an
 * issue's decisions, the last entry, has its staged drive (decisions-restore-issue).
 */
const UNDRIVEN_SITES: UndrivenSite[] = [];

/**
 * LockPlan is the lock-wait phase a drive runs after its load span, which inputs.json holds beside
 * whether the drive runs it (Inputs.lock_wait_phase).
 */
interface LockPlan {
  /** The driven sites, each with the lock its holder takes, in the order the phase drives them. */
  sites: {
    id: string;
    lock: LockKind;
    expected_answer?: ExpectedAnswer;
    contention?: SiteContention;
    base_bound?: BaseBound;
    /** The table a read-only site's protected SELECT reads (Site.readWitness). */
    read_witness?: string;
  }[];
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
  /** The same for a site a second boot's census reaches (Site.reach "census"). */
  census_reach_limit_s: number;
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
 * repair a tenth of a second before, so five minutes is ample. A second boot's census reads the
 * fixture's every row of its kinds before its lock: at 605c67fb its first block-index tick reached
 * the orphan sweep 150 s after the boot and the stale lens sweep after more than 300 s and within
 * 390 s (linux2878-dr-b1-vl9sv), so fifteen minutes. Eight seconds past the reach keeps a
 * waiter inside a transaction open past R2's 5 s and R3's first read of it. A compaction queue
 * checks a noted document compactTail (2 minutes) after its note and folds once 16 rows after the
 * first have left that tail (compactMinRows), so five minutes holds the replaced-history site's
 * fold with room for the queue's backoff.
 */
const LOCK_PLAN: LockPlan = {
  sites: SITES.map(({ id, lock, expectedAnswer, contention, baseBound, readWitness }) => ({
    id,
    lock,
    ...(expectedAnswer === undefined ? {} : { expected_answer: expectedAnswer }),
    ...(contention === undefined ? {} : { contention }),
    ...(baseBound === undefined ? {} : { base_bound: baseBound }),
    ...(readWitness === undefined ? {} : { read_witness: readWitness }),
  })),
  not_driven: UNDRIVEN_SITES.map(({ id, reason }) => ({ id, reason })),
  hold_after_reached_s: 8,
  reach_limit_s: 20,
  pass_reach_limit_s: 150,
  boot_reach_limit_s: 300,
  census_reach_limit_s: 900,
  complete_limit_s: 240,
  command_complete_limit_s: 3600,
  fold_limit_s: 300,
  poll_ms: 100,
};

/** The application names of the lock-wait phase's own sessions. */
const HOLDER_APPLICATION = "short-transactions-holder";
const WATCH_APPLICATION = "short-transactions-watch";
const CONTENTION_APPLICATION = "short-transactions-contention";

/** The session the phase's agent writes name as their actor. */
const LOCK_WAIT_SESSION = "short-transactions-lock-waits";

/** The repository and program the deploy site records a deploy of, which no other write names. */
const LOCK_WAIT_DEPLOY_REPO = "short-transactions/lock-waits";
const LOCK_WAIT_DEPLOY_PROGRAM = "lock-wait";

/** The Verification document of the check-result sites: one check, k1, which a result names. */
const LOCK_WAIT_VERIFICATION =
  ':::check{#k1 surface="cli" run="bun test" negative_control="Hold the lock inside the transaction and watch the wait fail."}\n' +
  "A write waits for its lock before its transaction begins.\n" +
  ":::\n";

/**
 * The Verification document of the deploy fan-out site: k1 a check of production, of the
 * deploy-record site's program, so a result recorded against it makes the issue one each deploy
 * of that program is announced on (delivery.liveCheckIssues).
 */
const LOCK_WAIT_PRODUCTION_VERIFICATION =
  `:::check{#k1 surface="cli" subject="production" program="${LOCK_WAIT_DEPLOY_PROGRAM}" run="bun test" negative_control="Hold the lock inside the transaction and watch the wait fail."}\n` +
  "A write waits for its lock before its transaction begins.\n" +
  ":::\n";

/** One more paragraph than the in-request block-index bound, plus the heading. */
function deferredBlockMarkdown(): string {
  return (
    "# Deferred blocks\n\n" +
    Array.from({ length: 2001 }, (_, index) => `Paragraph ${index + 1}.`).join("\n\n") +
    "\n"
  );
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
  role: "holder" | "watch" | "stage" | "contention";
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

/**
 * The contention sampler's spacing. Its reads must stand at most MAX_GAP_US apart, as the
 * samples' do, so it reads twice as often; a read takes a few milliseconds.
 */
const CONTENTION_INTERVAL_MS = 50;

/**
 * How many times the phase drives a site again whose window holds a shared node pause
 * (runLockWaits, judgeNodePauses). Verification v20 never passes the paused attempt.
 */
const DRIVE_AGAINS = 2;

/**
 * ContentionRequest is one lock request pg_locks showed not granted and blocked by the holder
 * (pg_blocking_pids names it), by the backend that asked and the virtualtransaction it asked in,
 * with what it asked for and the first and last reads that saw it.
 */
interface ContentionRequest {
  pid: number;
  backend_start_us: number | null;
  vxid: string;
  locktype: string;
  mode: string;
  classid: number | null;
  objid: number | null;
  objsubid: number | null;
  application_name: string;
  /** A relation lock's table (the read witness's protected SELECT waits on one), else absent. */
  relation?: string;
  /** The actual statement and its start, used to identify a protected SELECT. */
  query?: string;
  query_start_us?: number;
  first_us: number;
  last_us: number;
  sightings: number;
}

/**
 * CapturedWrite is one write statement of a waiting backend as the phase's write capture recorded
 * it (installWriteCapture): the backend, the virtualtransaction that holds the statement's lock on
 * the table it writes, the table and the operation, and the advisory locks the backend held at
 * that statement, each [classid, objid, objsubid]. The capture writes inside the writing
 * transaction, so it holds only writes that committed.
 */
interface CapturedWrite {
  at_us: number;
  pid: number;
  backend_start_us: number | null;
  vxid: string;
  relation: string;
  operation: string;
  advisory: [number, number, number][];
}

/**
 * ContentionRecord is a site's drive as the contention sampler read it: its reads of pg_locks,
 * from before the holder took the lock until after the proof found the work's writes committed,
 * the requests those reads saw the holder block, and the captured writes of those requests'
 * backends from the first read on.
 */
export interface ContentionRecord {
  samples: number;
  first_us: number | null;
  last_us: number | null;
  max_gap_ms: number | null;
  /** What ended the widest gap: the read's lateness after its due time and its answer time. */
  max_gap_ended_by?: { late_ms: number | null; query_ms: number } & Partial<HeldOff>;
  /**
   * Every read's Paced record, in the order the sampler took them: its gaps are judged by the
   * node-pause rule beside the run's other samplers (judgeNodePauses).
   */
  reads?: Paced[];
  requests: ContentionRequest[];
  writes: CapturedWrite[];
  problems: string[];
}

/**
 * CaptureRecord is the run's write capture (installWriteCapture): the tables it covered, those
 * it could not, the tables whose every row write it records (CAPTURE_ROW_TABLES), what it cost a
 * write statement as calibrated at its install, and what went wrong installing or removing it.
 */
interface CaptureRecord {
  tables: number;
  missing: string[];
  row_tables: string[];
  installed_us: number | null;
  removed_us: number | null;
  overhead: CaptureOverhead | null;
  failures: string[];
}

/**
 * CapturedRow is one row write of a CAPTURE_ROW_TABLES table as the row capture recorded it,
 * whoever wrote it: the backend, the virtualtransaction that holds the write's lock on the table,
 * the table, the operation and the row as written (the old row of a delete). It is written inside
 * the writing transaction, so it holds only writes that committed.
 */
interface CapturedRow {
  at_us: number;
  pid: number;
  backend_start_us: number | null;
  vxid: string;
  relation: string;
  operation: string;
  row: Record<string, unknown>;
}

/**
 * CaptureOverhead is the capture's cost, measured on a probe table at its install: the mean time
 * of one single-row insert statement with no trigger, with the trigger on a backend no sampler
 * watches (every write of the server but the waiting calls'), and with it on a watched backend.
 */
interface CaptureOverhead {
  statements: number;
  plain_us: number;
  unwatched_us: number;
  watched_us: number;
}

/** WaitRecord is what lock-waits.json keeps of one driven site. */
export interface WaitRecord {
  read_trap?: ReadTrapRecord;
  id: string;
  site: string;
  /**
   * "hold": the holder holds past 5 s once the work is seen waiting. "contention": the holder
   * lets go Site.contention.release_after_ms after it, before the site's own deadline, so the
   * waiting call succeeds (a site whose drive past 5 s ends in a refusal).
   */
  mode: "hold" | "contention";
  /** The holder's lock and statement and its arguments, and the transaction it holds a row in. */
  holder: { lock: LockKind; statement: string; args: string[]; vxid: string };
  /** Each setup request, made before the hold, and what it answered. */
  setup: { name: SetupName; status: number; detail: string }[];
  /** The real request that reaches the site. */
  request: { method: string; path: string; as: "agent" | "person" | "reader" };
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
  /** The contention sampler's reading of the drive and the waiting backends' captured writes. */
  contention: ContentionRecord | null;
  /** A site with Site.contention: its second drive, in which the waiting call succeeds. */
  contention_drive: WaitRecord | null;
  /**
   * Earlier attempts whose window held a shared node pause, each driven again
   * (runLockWaits, DRIVE_AGAINS). Timings and positive bad sightings remain evidence;
   * only the last attempt supplies the successful-drive proof.
   */
  paused_attempts?: WaitRecord[];
  /** The no-wait site's three invocations (the cursor's drive), null for every other site. */
  no_wait?: NoWaitRecord | null;
  /**
   * A claim site's delivery and effect, and every committed write of that claim's row the row
   * capture recorded from the hold on: the server's claim, committed with its effect's write
   * (the holder's own rolled back and left none). Its virtualtransaction is the protected
   * write's, which contentionVerdict pairs the waiting requests with whatever connection they
   * waited on, since the head's retry can run on another pooled connection than its probe.
   */
  claim?: { delivery: string; effect: string; rows: CapturedRow[] } | null;
  /**
   * A row lock site's table and key (ROW_HOLDS), and every committed write of that row the row
   * capture recorded from the hold on: the call's protected write, whichever connection made it,
   * which contentionVerdict pairs each waiting request with, a wait on the holder's transaction
   * or on the row's tuple lock.
   */
  row_lock?: { table: string; key: string; rows: CapturedRow[] } | null;
  /**
   * The change-log site's two settings writes, one with no holder and one under the hold, each
   * from its commit to its change row's arrival in delivery_changes (followChangeLog).
   */
  change_log?: { free: ChangeArrival | null; held: ChangeArrival } | null;
  /**
   * The protected read's relation lock. With held_mode it was already granted while this same
   * virtualtransaction waited; activity then follows that backend's SELECT after release until
   * xact_start changes or clears. Otherwise the relation lock request was trapped after release.
   */
  read_witness?: {
    table: string;
    pid: number | null;
    backend_start_us: number | null;
    vxid: string | null;
    seen_us: number | null;
    held_mode?: string;
    xact_start_us?: number;
    activity?: ReadActivity[];
    ended_us?: number | null;
  } | null;
}

/** One drive read of a preheld read transaction's activity and its relation lock identity. */
interface ReadActivity {
  t_us: number;
  pid: number | null;
  backend_start_us: number | null;
  xact_start_us: number | null;
  query_start_us: number | null;
  query: string;
  vxid: string;
  mode: string | null;
}

/**
 * NoWaitRecord is the cursor's no-wait drive past its hold: the suggestion whose judgement is the
 * deferred work; the held pass, as the calls of the statement only a pass that found the cursor
 * row held runs (api/suggestion_outcomes.go judgeSuggestionPage's `select exists`) at the hold and
 * the release; the later pass, as the first captured write of the suggestion that judged it, with
 * the virtualtransaction of that write and of the cursor's advance in it; the further pass, as a
 * call of the cursor's lock statement after the later pass had committed, and the suggestion as it
 * stood once that pass had run; and every captured write of the suggestion's row and of the
 * cursor's from the hold on (CapturedRow).
 */
interface NoWaitRecord {
  suggestion: string;
  held_pass: { held_calls_at_hold: number; held_calls_at_release: number } | null;
  later_pass: {
    at_us: number;
    pid: number;
    vxid: string;
    outcome: string;
    outcome_at: string;
    cursor_vxid: string | null;
  } | null;
  further_pass: {
    seen_us: number;
    lock_calls_before: number;
    lock_calls_after: number;
    outcome: string | null;
    outcome_at: string | null;
  } | null;
  row_writes: CapturedRow[];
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
  capture: CaptureRecord;
  /** The site attempt the phase had started and not ended when it last wrote the file. */
  in_flight: InFlight | null;
}

/**
 * InFlight is a site attempt the lock-wait phase has started and not ended. The phase writes it
 * before the attempt starts, so a phase that its process-group timeout or a kill ends from outside
 * leaves the site, the attempt and the attempts of that site already ended (each needing a drive
 * again, so the site holds no record of a whole drive). stopped is the attempt's own record where
 * the phase's own bound stopped its drive (runLockWaits' stopDrive). A site that ends goes into
 * waits, and the phase writes in_flight null once no attempt is left unended.
 */
interface InFlight {
  site: string;
  /** The site's place in the plan, from 1, and the plan's number of sites. */
  site_number: number;
  sites: number;
  /** 1 for the site's first drive, and one more for each drive again. */
  attempt: number;
  started_us: number;
  finished_attempts: WaitRecord[];
  /** This site and every later one of the plan. */
  not_driven_whole: string[];
  stopped: WaitRecord | null;
}

const LOCK_WAITS_VERSION = 3;

/**
 * writeLockWaits writes the phase's record whole or leaves the last whole one: a kill during the
 * write leaves lock-waits.json.partial beside it, never a cut lock-waits.json.
 */
function writeLockWaits(out: string, file: LockWaitsFile): void {
  writeFileSync(`${out}.partial`, canonical(file));
  renameSync(`${out}.partial`, out);
}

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

/** The write capture's tables, function and trigger name (installWriteCapture). */
const CAPTURE_TABLE = "short_transactions_writes";
const CAPTURE_WATCHED = "short_transactions_watched";
const CAPTURE_WATCHED_KEYS = "short_transactions_watched_keys";
const CAPTURE_FUNCTION = "short_transactions_capture";
const CAPTURE_PROBE = "short_transactions_probe";
const CAPTURE_ROWS = "short_transactions_rows";
const CAPTURE_ROW_FUNCTION = "short_transactions_capture_row";

/**
 * The tables whose every row write the capture records, whoever writes it (CapturedRow): the
 * suggestion outcome cursor and the suggestions it judges, the protected writes of the cursor's
 * no-wait drive, which no waiting backend makes; the delivery claims, whose wait is on another
 * transaction rather than on a lock the holder names; and a Legion project's cursor and setting,
 * the rows the row lock sites hold (ROW_HOLDS), whose waits are on the holder's transaction too.
 * Each is written a few times a minute at most.
 */
const CAPTURE_ROW_TABLES = [
  "suggestion_outcome_cursor",
  "write_suggestions",
  "applied_deliveries",
  "legion_event_cursors",
  "legion_settings",
];

/** How many probe statements each of the capture's calibration's means is over. */
const CAPTURE_PROBE_STATEMENTS = 2000;

/**
 * installWriteCapture makes the run's write capture on the run's database, through the
 * administrative login: a statement-level trigger after each insert, update and delete of every
 * table of the public schema but the capture's own. The trigger reads one indexed row of
 * CAPTURE_WATCHED, the backends the contention sampler saw wait on the holder (startContention),
 * and returns at once for any other backend. For a watched backend, where the backend's own start
 * is the one the sampler saw (the same backend, not one given its pid again), it records in
 * CAPTURE_TABLE the virtualtransaction that holds the statement's lock on the table it writes and
 * the advisory locks the backend holds, read once from pg_locks. A brief write transaction is seen
 * whole this way, where a sample of pg_locks every 50 ms might fall on either side of it. The
 * trigger's insert runs inside the writing transaction, so a write that rolls back leaves no
 * record, and it writes only CAPTURE_TABLE, which has no trigger, so nothing recurs. A row-level
 * trigger on each CAPTURE_ROW_TABLES table records every row written there in CAPTURE_ROWS the
 * same way, for every backend. The capture is the recipe's own. It is made with no Dispatch
 * process running, between the first boot's stop and the measured boot (short-transactions.sh),
 * because making a trigger takes a lock that would queue every writer of its table behind the
 * load's writes; so it stands through the cold phase and the measured window of both arms alike,
 * and is removed once the measured server has stopped. Its cost is calibrated first
 * (CaptureOverhead) and kept in the record. Each table's trigger is made in a transaction of its
 * own under a lock_timeout; a table it cannot reach is named in missing.
 */
async function installWriteCapture(stage: SQL): Promise<CaptureRecord> {
  const capture: CaptureRecord = {
    tables: 0,
    missing: [],
    row_tables: [],
    installed_us: null,
    removed_us: null,
    overhead: null,
    failures: [],
  };
  try {
    await stage.unsafe(`
      create unlogged table if not exists public.${CAPTURE_TABLE} (
        at timestamptz not null default clock_timestamp(),
        pid int not null,
        backend_start timestamptz not null,
        vxid text not null,
        relation text not null,
        operation text not null,
        advisory jsonb not null)`);
    await stage.unsafe(`
      create unlogged table if not exists public.${CAPTURE_WATCHED} (
        pid int primary key,
        backend_start timestamptz not null)`);
    await stage.unsafe(`
      create unlogged table if not exists public.${CAPTURE_WATCHED_KEYS} (
        classid int8 not null,
        objid int8 not null,
        objsubid int not null,
        primary key (classid, objid, objsubid))`);
    // A backend the sampler saw wait is recorded at each write; so is any other backend that
    // writes holding an advisory key a watched request asked for, while one is watched: a call
    // that waited on one connection can write on another (a retry the pool hands another one).
    await stage.unsafe(`
      create or replace function public.${CAPTURE_FUNCTION}() returns trigger
      language plpgsql security definer set search_path = pg_catalog, pg_temp as $capture$
      declare watched timestamptz;
      begin
        select w.backend_start into watched from public.${CAPTURE_WATCHED} w where w.pid = pg_backend_pid();
        if watched is null
           or watched is distinct from (select a.backend_start from pg_stat_activity a where a.pid = pg_backend_pid()) then
          if not exists (select 1 from public.${CAPTURE_WATCHED_KEYS})
             or not exists (select 1 from pg_locks l join public.${CAPTURE_WATCHED_KEYS} k
                              on l.classid::int8 = k.classid and l.objid::int8 = k.objid and l.objsubid = k.objsubid
                            where l.pid = pg_backend_pid() and l.locktype = 'advisory' and l.granted) then
            return null;
          end if;
          watched := (select a.backend_start from pg_stat_activity a where a.pid = pg_backend_pid());
        end if;
        insert into public.${CAPTURE_TABLE} (pid, backend_start, vxid, relation, operation, advisory)
        select pg_backend_pid(), watched,
               coalesce(max(l.virtualtransaction) filter (where l.locktype = 'relation' and l.relation = tg_relid), ''),
               tg_table_name, tg_op,
               coalesce(jsonb_agg(jsonb_build_array(l.classid::int8, l.objid::int8, l.objsubid))
                          filter (where l.locktype = 'advisory'), '[]'::jsonb)
        from pg_locks l where l.pid = pg_backend_pid() and l.granted;
        return null;
      end $capture$`);
    await stage.unsafe(`
      create unlogged table if not exists public.${CAPTURE_ROWS} (
        at timestamptz not null default clock_timestamp(),
        pid int not null,
        backend_start timestamptz,
        vxid text not null,
        relation text not null,
        operation text not null,
        row jsonb not null)`);
    await stage.unsafe(`
      create or replace function public.${CAPTURE_ROW_FUNCTION}() returns trigger
      language plpgsql security definer set search_path = pg_catalog, pg_temp as $capture$
      declare written jsonb;
      begin
        if tg_op = 'DELETE' then written := to_jsonb(old); else written := to_jsonb(new); end if;
        insert into public.${CAPTURE_ROWS} (pid, backend_start, vxid, relation, operation, row)
        select pg_backend_pid(),
               (select a.backend_start from pg_stat_activity a where a.pid = pg_backend_pid()),
               coalesce((select max(l.virtualtransaction) from pg_locks l
                          where l.pid = pg_backend_pid() and l.granted
                            and l.locktype = 'relation' and l.relation = tg_relid), ''),
               tg_table_name, tg_op, written;
        return null;
      end $capture$`);
    capture.overhead = await calibrateCapture(stage);
  } catch (error) {
    capture.failures.push(`the write capture could not be made: ${messageOf(error)}`);
    return capture;
  }
  const tables: { name: string }[] = await stage`
    select format('%I.%I', n.nspname, c.relname) as name
    from pg_class c join pg_namespace n on n.oid = c.relnamespace
    where n.nspname = 'public' and c.relkind in ('r', 'p') and not c.relispartition
      and c.relname not in (${CAPTURE_TABLE}, ${CAPTURE_WATCHED}, ${CAPTURE_WATCHED_KEYS}, ${CAPTURE_PROBE}, ${CAPTURE_ROWS})
      and not exists (select 1 from pg_depend d where d.classid = 'pg_class'::regclass
                        and d.objid = c.oid and d.deptype = 'e')
    order by 1`;
  for (const { name } of tables) {
    try {
      await stage.begin(async (tx) => {
        await tx`set local lock_timeout = '5s'`;
        await tx.unsafe(
          `create or replace trigger ${CAPTURE_FUNCTION} after insert or update or delete on ${name}
           for each statement execute function public.${CAPTURE_FUNCTION}()`
        );
      });
      capture.tables++;
    } catch (error) {
      capture.missing.push(name);
      capture.failures.push(`no write capture on ${name}: ${messageOf(error)}`);
    }
  }
  for (const table of CAPTURE_ROW_TABLES) {
    try {
      await stage.begin(async (tx) => {
        await tx`set local lock_timeout = '5s'`;
        await tx.unsafe(
          `create or replace trigger ${CAPTURE_ROW_FUNCTION} after insert or update or delete on public.${table}
           for each row execute function public.${CAPTURE_ROW_FUNCTION}()`
        );
      });
      capture.row_tables.push(table);
    } catch (error) {
      capture.failures.push(`no row capture on ${table}: ${messageOf(error)}`);
    }
  }
  capture.installed_us = nowMicros();
  return capture;
}

/**
 * calibrateCapture measures the capture's cost on a probe table of its own: the mean of
 * CAPTURE_PROBE_STATEMENTS single-row inserts, each a statement of its own, with no trigger, with
 * the capture's trigger while the staging backend is not watched, and with it watched. It removes
 * the probe, its function and its captured rows.
 */
async function calibrateCapture(stage: SQL): Promise<CaptureOverhead> {
  await stage.unsafe(
    `create unlogged table if not exists public.${CAPTURE_PROBE} (id bigserial primary key)`
  );
  await stage.unsafe(`
    create or replace function pg_temp.short_transactions_probe_mean(n int) returns float8 language plpgsql as $probe$
    declare started timestamptz := clock_timestamp();
    begin
      for i in 1..n loop insert into public.${CAPTURE_PROBE} default values; end loop;
      return extract(epoch from clock_timestamp() - started) * 1000000 / n;
    end $probe$`);
  const mean = async (): Promise<number> => {
    const rows: { us: number }[] = await stage.unsafe(
      `select pg_temp.short_transactions_probe_mean(${CAPTURE_PROBE_STATEMENTS})::float8 as us`
    );
    return Number(rows[0]?.us ?? Number.NaN);
  };
  try {
    const plain = await mean();
    await stage.unsafe(
      `create or replace trigger ${CAPTURE_FUNCTION} after insert or update or delete on public.${CAPTURE_PROBE}
       for each statement execute function public.${CAPTURE_FUNCTION}()`
    );
    const unwatched = await mean();
    await stage.unsafe(`
      insert into public.${CAPTURE_WATCHED} (pid, backend_start)
      select pid, backend_start from pg_stat_activity where pid = pg_backend_pid()
      on conflict (pid) do update set backend_start = excluded.backend_start`);
    const watched = await mean();
    return {
      statements: CAPTURE_PROBE_STATEMENTS,
      plain_us: Math.round(plain * 10) / 10,
      unwatched_us: Math.round(unwatched * 10) / 10,
      watched_us: Math.round(watched * 10) / 10,
    };
  } finally {
    await stage.unsafe(`delete from public.${CAPTURE_WATCHED} where pid = pg_backend_pid()`);
    await stage.unsafe(`delete from public.${CAPTURE_TABLE} where relation = '${CAPTURE_PROBE}'`);
    await stage.unsafe(`drop table if exists public.${CAPTURE_PROBE}`);
    await stage.unsafe(`drop function if exists pg_temp.short_transactions_probe_mean(int)`);
  }
}

/**
 * removeWriteCapture takes the capture's triggers off every table, then its functions and tables,
 * each trigger in a transaction of its own as installWriteCapture made it.
 */
async function removeWriteCapture(stage: SQL, capture: CaptureRecord): Promise<void> {
  try {
    const triggers: { trigger: string; name: string }[] = await stage`
      select t.tgname as trigger, format('%I.%I', n.nspname, c.relname) as name
      from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_namespace n on n.oid = c.relnamespace
      where t.tgname in (${CAPTURE_FUNCTION}, ${CAPTURE_ROW_FUNCTION}) order by 2, 1`;
    for (const { trigger, name } of triggers) {
      await stage.begin(async (tx) => {
        await tx`set local lock_timeout = '5s'`;
        await tx.unsafe(`drop trigger if exists ${trigger} on ${name}`);
      });
    }
    await stage.unsafe(`drop function if exists public.${CAPTURE_FUNCTION}()`);
    await stage.unsafe(`drop function if exists public.${CAPTURE_ROW_FUNCTION}()`);
    await stage.unsafe(`drop table if exists public.${CAPTURE_TABLE}`);
    await stage.unsafe(`drop table if exists public.${CAPTURE_WATCHED}`);
    await stage.unsafe(`drop table if exists public.${CAPTURE_WATCHED_KEYS}`);
    await stage.unsafe(`drop table if exists public.${CAPTURE_ROWS}`);
    capture.removed_us = nowMicros();
  } catch (error) {
    capture.failures.push(`the write capture could not be removed: ${messageOf(error)}`);
  }
}

/**
 * runCapture installs the run's write capture (installWriteCapture) on --database-env's database,
 * the run's copy through the administrative login, and writes its record to --record, a file that
 * must not exist yet; or removes it (removeWriteCapture) and writes the record again with its
 * removal. Each exits 1 when the record holds a failure.
 */
async function runCapture(flags: Flags, items: string[]): Promise<number> {
  refuseUnknown(flags, ["--database-env", "--record"]);
  const action = items[0];
  if (items.length !== 1 || (action !== "install" && action !== "remove")) {
    throw new InputError("capture takes install or remove");
  }
  const conninfo = parseConninfo(secretFrom(flags, "--database-env"));
  const path = required(flags, "--record");
  if (action === "install" && existsSync(path))
    throw new InputError(`--record ${path} exists already`);
  const capture = action === "install" ? null : readJSON<CaptureRecord>(path);
  const stage = connect(conninfo);
  try {
    await nameSession(stage, "stage", "short-transactions-capture");
    let record: CaptureRecord;
    if (capture === null) {
      record = await installWriteCapture(stage);
    } else {
      record = capture;
      await removeWriteCapture(stage, record);
    }
    writeFileSync(path, canonical(record));
    console.log(
      `capture ${action}: ${record.tables} tables, row capture on ${record.row_tables.join(", ") || "none"}${record.failures.length === 0 ? "" : `; failures: ${record.failures.join("; ")}`}`
    );
    return record.failures.length === 0 ? 0 : 1;
  } finally {
    await stage.close();
  }
}

/**
 * ContentionSampler is a running contention sampler: mark reads once at once, so every backend
 * waiting then is watched before the holder lets go; stop ends it and answers its record.
 */
interface ContentionSampler {
  mark: () => Promise<void>;
  stop: () => Promise<ContentionRecord>;
}

/**
 * startContention reads pg_locks on the phase's contention session every CONTENTION_INTERVAL_MS:
 * each lock request not granted that the holder blocks (pg_blocking_pids), with the
 * virtualtransaction it was asked in. The same statement marks each waiting backend, by its pid
 * and its start, in CAPTURE_WATCHED, so the write capture records that backend's writes from
 * then on (installWriteCapture). It runs from before the holder takes a site's lock until stop,
 * which the drive calls once the proof found the work's writes committed; stop reads once more,
 * reads the captured writes of every backend a request came from, from the first read on, and
 * unwatches them.
 */
async function startContention(sql: SQL, holderPid: number): Promise<ContentionSampler> {
  const record: ContentionRecord = {
    samples: 0,
    first_us: null,
    last_us: null,
    max_gap_ms: null,
    reads: [],
    requests: [],
    writes: [],
    problems: [],
  };
  const requests = new Map<string, ContentionRequest>();
  let stopping = false;
  let lastAnswered: number | null = null;
  const ticks = clockTicks();
  let lastState = processState();
  // Each read keeps its Paced record: when it was due (the loop's schedule, or at once for a
  // read the drive asks for, mark), when the loop woke for it, and when it was sent and answered.
  const read = async (due = performance.now(), woke = due): Promise<void> => {
    try {
      const sent = performance.now();
      const rows: ({ t_us: number } & Partial<
        Omit<ContentionRequest, "first_us" | "last_us" | "sightings">
      >)[] = await sql`
          with now as materialized (select clock_timestamp() as t),
          waiting as materialized (
            select l.pid, a.backend_start, coalesce(l.virtualtransaction, '') as vxid, l.locktype, l.mode,
                   l.classid, l.objid, l.objsubid, coalesce(a.application_name, '') as application_name,
                   coalesce(l.relation::regclass::text, '') as relation,
                   a.query, (extract(epoch from a.query_start) * 1000000)::float8 as query_start_us
            from pg_locks l join pg_stat_activity a on a.pid = l.pid
            where not l.granted and a.datname = current_database()
              and ${holderPid}::int = any(pg_blocking_pids(l.pid))),
          watched as (
            insert into public.short_transactions_watched (pid, backend_start)
            select distinct on (pid) pid, backend_start from waiting order by pid
            on conflict (pid) do update set backend_start = excluded.backend_start
            where short_transactions_watched.backend_start is distinct from excluded.backend_start
            returning pid),
          keyed as (
            insert into public.short_transactions_watched_keys (classid, objid, objsubid)
            select distinct classid::int8, objid::int8, objsubid::int from waiting
            where locktype = 'advisory'
            on conflict do nothing
            returning 1)
          select (extract(epoch from now.t) * 1000000)::float8 as t_us, w.*
          from now left join lateral (
            select pid, (extract(epoch from backend_start) * 1000000)::float8 as backend_start_us,
                   vxid, locktype, mode, classid::int8::float8 as classid, objid::int8::float8 as objid,
                   objsubid, application_name, relation, query, query_start_us
            from waiting) w on true`;
      const answered = performance.now();
      const queryMs = answered - sent;
      record.reads?.push([jobMicros(due), jobMicros(woke), jobMicros(sent), jobMicros(answered)]);
      const at = rows[0]?.t_us;
      if (at === undefined) return;
      const atUs = Math.round(at);
      const nowState = processState();
      if (lastAnswered !== null) {
        const gapMs = answered - lastAnswered;
        // What ended the gap: how late this read began after its due time, how long the read
        // took to answer, and what the process and its cgroup report across it (HeldOff).
        const endedBy = {
          late_ms: Math.round(Math.max(0, woke - due) * 1000) / 1000,
          query_ms: Math.round(queryMs * 1000) / 1000,
          ...heldOff(lastState, nowState, ticks),
        };
        if (gapMs > (record.max_gap_ms ?? 0)) {
          record.max_gap_ms = gapMs;
          record.max_gap_ended_by = endedBy;
        }
      }
      lastState = nowState;
      lastAnswered = answered;
      record.first_us ??= atUs;
      record.last_us = atUs;
      record.samples++;
      for (const row of rows) {
        if (row.pid === undefined || row.pid === null) continue;
        const request: Omit<ContentionRequest, "first_us" | "last_us" | "sightings"> = {
          pid: row.pid,
          backend_start_us: row.backend_start_us ?? null,
          vxid: row.vxid ?? "",
          locktype: row.locktype ?? "",
          mode: row.mode ?? "",
          classid: row.classid ?? null,
          objid: row.objid ?? null,
          objsubid: row.objsubid ?? null,
          application_name: row.application_name ?? "",
          ...(row.relation ? { relation: row.relation } : {}),
          ...(row.query ? { query: row.query, query_start_us: row.query_start_us } : {}),
        };
        const key = canonical(request);
        const known = requests.get(key);
        if (known === undefined) {
          const seen = { ...request, first_us: atUs, last_us: atUs, sightings: 1 };
          requests.set(key, seen);
          record.requests.push(seen);
        } else {
          known.last_us = atUs;
          known.sightings++;
        }
      }
    } catch (error) {
      record.problems.push(`a read of pg_locks failed: ${messageOf(error)}`);
    }
  };
  // The first read completes before the drive goes on, so one stands before the holder's take.
  let started = performance.now();
  await read(started);
  const loop = (async () => {
    while (!stopping) {
      const due = started + CONTENTION_INTERVAL_MS;
      await Bun.sleep(Math.max(0, due - performance.now()));
      if (stopping) break;
      started = performance.now();
      await read(due, started);
    }
  })();
  return {
    mark: () => read(),
    stop: async () => {
      stopping = true;
      await loop;
      await read();
      const pids = [...new Set(record.requests.map((request) => request.pid))];
      // The advisory keys the waiting requests asked for, as three arrays of one length: each
      // key's classid, objid and objsubid.
      const asked = record.requests.filter((request) => request.locktype === "advisory");
      const column = (of: (request: ContentionRequest) => number | null) =>
        `{${asked.map((request) => of(request) ?? 0).join(",")}}`;
      if (pids.length > 0 && record.first_us !== null) {
        try {
          // The waiting backends' writes, and then another backend's writes under a key one of
          // them asked for (the capture records those while the key is watched).
          const own: CapturedWrite[] = await sql`
            select (extract(epoch from w.at) * 1000000)::float8 as at_us, w.pid,
                   (extract(epoch from w.backend_start) * 1000000)::float8 as backend_start_us,
                   w.vxid, w.relation, w.operation, w.advisory
            from public.short_transactions_writes w
            where w.pid = any(${`{${pids.join(",")}}`}::int[])
              and w.at >= to_timestamp(${record.first_us / 1_000_000})
            order by w.at
            limit 1000`;
          const keyed: CapturedWrite[] = await sql`
            select (extract(epoch from w.at) * 1000000)::float8 as at_us, w.pid,
                   (extract(epoch from w.backend_start) * 1000000)::float8 as backend_start_us,
                   w.vxid, w.relation, w.operation, w.advisory
            from public.short_transactions_writes w
            where not (w.pid = any(${`{${pids.join(",")}}`}::int[]))
              and w.at >= to_timestamp(${record.first_us / 1_000_000})
              and exists (select 1 from unnest(${column((r) => r.classid)}::int8[],
                                               ${column((r) => r.objid)}::int8[],
                                               ${column((r) => r.objsubid)}::int8[]) k (classid, objid, objsubid)
                          where w.advisory @> jsonb_build_array(jsonb_build_array(k.classid, k.objid, k.objsubid)))
            order by w.at
            limit 200`;
          record.writes = [...own, ...keyed];
        } catch (error) {
          record.problems.push(`the captured writes could not be read: ${messageOf(error)}`);
        }
      }
      try {
        await sql`delete from public.short_transactions_watched`;
        await sql`delete from public.short_transactions_watched_keys`;
      } catch (error) {
        record.problems.push(`the watched backends could not be unwatched: ${messageOf(error)}`);
      }
      return record;
    },
  };
}

/**
 * ContentionWorker runs the contention sampler in a worker thread of its own, on a connection of
 * its own named CONTENTION_APPLICATION, so the drive's work on the main thread (its requests,
 * proofs and second boots) cannot delay the sampler's reads past CONTENTION_INTERVAL_MS. Each
 * call is one message the worker answers in turn (runContentionWorker).
 */
class ContentionWorker {
  private readonly worker: Worker;
  private readonly waiting = new Map<
    number,
    { resolve: (value: unknown) => void; reject: (error: Error) => void }
  >();
  private next = 0;
  private failure: Error | undefined;

  constructor(conninfo: Conninfo) {
    this.worker = new Worker(new URL(import.meta.url), {
      workerData: { mode: "contention", conninfo },
      name: "short-transactions-contention",
    });
    this.worker.on("message", (message: { id: number; value?: unknown; error?: string }) => {
      const waiter = this.waiting.get(message.id);
      if (waiter === undefined) return;
      this.waiting.delete(message.id);
      if (message.error !== undefined) waiter.reject(new Error(message.error));
      else waiter.resolve(message.value);
    });
    const fail = (error: Error) => {
      this.failure ??= error;
      for (const waiter of this.waiting.values()) waiter.reject(error);
      this.waiting.clear();
    };
    this.worker.on("error", fail);
    this.worker.on("exit", (code) =>
      fail(new Error(`the contention sampler's worker exited ${code}`))
    );
  }

  private call<T>(
    kind: "session" | "start" | "mark" | "stop" | "close",
    holderPid = 0
  ): Promise<T> {
    if (this.failure !== undefined) return Promise.reject(this.failure);
    const id = this.next++;
    const { promise, resolve, reject } = Promise.withResolvers<T>();
    this.waiting.set(id, { resolve: resolve as (value: unknown) => void, reject });
    this.worker.postMessage({ id, kind, holderPid });
    return promise;
  }

  /** The worker's own backend, a session of the recipe's that the analysis leaves out. */
  session(): Promise<Omit<RecipeSession, "role">> {
    return this.call("session");
  }

  /** A sampler for one drive, which answers once its first read of pg_locks is done. */
  async start(holderPid: number): Promise<ContentionSampler> {
    await this.call("start", holderPid);
    return { mark: () => this.call("mark"), stop: () => this.call("stop") };
  }

  async close(): Promise<void> {
    if (this.failure === undefined) await this.call("close");
  }
}

/** runContentionWorker answers a ContentionWorker's calls, one at a time, on its own connection. */
async function runContentionWorker(conninfo: Conninfo): Promise<void> {
  const port = parentPort;
  if (port === null) throw new Error("the contention sampler has no parent channel");
  const sql = connect(conninfo);
  await sql`select set_config('application_name', ${CONTENTION_APPLICATION}, false)`;
  // Each read writes the watched backends and keys, which only the capture's triggers read while
  // the phase runs: none needs to outlive a crash, so a read's commit does not wait for its WAL
  // to reach the disk, where a busy disk once held a read 158 ms (linux2878-dr-h1).
  await sql`select set_config('synchronous_commit', 'off', false)`;
  let sampler: ContentionSampler | null = null;
  const done = Promise.withResolvers<void>();
  let calls = Promise.resolve();
  port.on("message", (message: { id: number; kind: string; holderPid: number }) => {
    calls = calls.then(async () => {
      try {
        let value: unknown = null;
        if (message.kind === "session") {
          value = await sessionOf(sql);
        } else if (message.kind === "start") {
          sampler = await startContention(sql, message.holderPid);
        } else if (message.kind === "mark") {
          await sampler?.mark();
        } else if (message.kind === "stop") {
          value = (await sampler?.stop()) ?? null;
          sampler = null;
        } else {
          await sql.close();
          port.postMessage({ id: message.id, value: null });
          port.close();
          done.resolve();
          return;
        }
        port.postMessage({ id: message.id, value });
      } catch (error) {
        port.postMessage({ id: message.id, error: messageOf(error) });
      }
    });
  });
  await done.promise;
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
  if (reach === "census") return plan.census_reach_limit_s;
  return reach === "boot" ? plan.boot_reach_limit_s : plan.reach_limit_s;
}

function answerProblems(record: WaitRecord, expected?: ExpectedAnswer): string[] {
  const status = record.answer?.status ?? 0;
  if (expected === undefined) {
    return status >= 200 && status < 300
      ? []
      : [
          `its request answered ${record.answer === null ? "nothing" : `${status}${record.answer.code ? ` ${record.answer.code}` : ""}${record.answer.error ? ` (${record.answer.error})` : ""}`}, not 2xx`,
        ];
  }
  const problems: string[] = [];
  if (status !== expected.status) {
    problems.push(
      `its request answered ${status}, not the expected ${expected.status}: ${expected.reason}`
    );
  }
  const answer = record.answer;
  const starts = record.waiters
    .map((waiter) => waiter.query_start_us)
    .filter(
      (start): start is number =>
        typeof start === "number" &&
        Number.isFinite(start) &&
        answer !== null &&
        start >= answer.sent_us
    );
  if (answer === null || starts.length === 0) {
    problems.push("its bounded refusal has no recorded waiting-query start");
  } else {
    const waitedMs = (answer.end_us - Math.min(...starts)) / 1000;
    if (waitedMs < expected.wait_ms) {
      problems.push(
        `its bounded refusal answered after ${waitedMs} ms, before the ${expected.wait_ms} ms wait bound`
      );
    }
  }
  return problems;
}

/**
 * waitProblems is why a wait's record does not show its work reaching the held lock while the
 * holder held it more than 5 s, and that work then answering and completing as it does today, or,
 * for a site driven a second time (Site.contention), why that drive does not show the holder
 * letting go before the site's own deadline and the waiting call then succeeding; and why either
 * drive's contention evidence is incomplete (contentionVerdict). It is empty for a wait that was
 * driven whole. The phase's status and the analysis both read it.
 */
function waitProblems(record: WaitRecord, plan: LockPlan, readOnly = false): string[] {
  const problems = [...record.failures];
  const planned = plan.sites.find((site) => site.id === record.id);
  if (record.reached === null) {
    problems.push(
      `no work reached the lock within ${reachLimitS(plan, record.id, record.holder.lock)} s of its hold`
    );
  }
  if (record.mode === "contention") {
    const deadline = planned?.contention?.deadline_ms;
    const reached = record.marks.find((mark) => mark.what === "reached");
    const released = record.marks.find((mark) => mark.what === "released");
    if (deadline === undefined) {
      problems.push("the plan gives this site no contention drive");
    } else if (
      reached === undefined ||
      released === undefined ||
      released.mono_ms - reached.mono_ms >= deadline
    ) {
      problems.push(
        `the holder did not let go within ${deadline} ms of the waiting request, the site's own deadline (${reached === undefined || released === undefined ? "no reach or release" : `${Math.round(released.mono_ms - reached.mono_ms)} ms`})`
      );
    }
    problems.push(...answerProblems(record));
  } else {
    if (record.held_ms === null || record.held_ms <= LONG_US / 1000) {
      problems.push(
        `the holder held the lock ${record.held_ms === null ? "for no measured time" : `${Math.round(record.held_ms)} ms`}, not more than 5 s`
      );
    }
    problems.push(...answerProblems(record, planned?.expected_answer));
  }
  if (record.completion?.ok !== true) {
    problems.push(`its work did not complete: ${record.completion?.detail ?? "nothing was read"}`);
  }
  if (record.mode === "hold") {
    if (planned?.contention !== undefined && record.contention_drive === null) {
      problems.push("the plan's contention drive did not run");
    }
    if (record.contention_drive !== null) {
      problems.push(
        ...waitProblems(record.contention_drive, plan, readOnly).map(
          (problem) => `its contention drive: ${problem}`
        )
      );
    } else {
      problems.push(...contentionVerdict(record, planned?.read_witness, readOnly).problems);
    }
  } else {
    problems.push(...contentionVerdict(record, planned?.read_witness, readOnly).problems);
  }
  return problems;
}

/** ContentionPair is a waiting request and the first captured write of the same call. */
interface ContentionPair {
  pid: number;
  request_vxid: string;
  request_first_seen: string;
  write_vxid: string;
  write_at: string;
  relation: string;
}

/**
 * ContentionVerdict is a site's contention evidence, from the drive in which its waiting call
 * succeeds (its contention drive, else its drive past 5 s): "separate" where the
 * virtualtransaction of every waiting request the holder blocked differs from that of the same
 * call's protected writes, "shared" where one is the same, so that wait stood inside the
 * protected transaction, and null where the evidence cannot say (problems). The cursor, the
 * no-wait site, has its own two (noWaitProblems): "no-wait" where no request waited on the held
 * row and its three invocations show the work deferred whole and done once, "waited" where a pass
 * asked for the held row and waited, as the base's does.
 */
interface ContentionVerdict {
  verdict: "separate" | "shared" | "no-wait" | "waited" | null;
  pairs: ContentionPair[];
  samples: number;
  max_gap_ms: number | null;
  problems: string[];
}

/** Every hold/contention attempt, including retries, remains evidence of regressions. */
function allWaitDrives(record: WaitRecord): WaitRecord[] {
  return [...(record.paused_attempts ?? []), record].flatMap((attempt) => [
    attempt,
    ...(attempt.contention_drive === null ? [] : [attempt.contention_drive]),
  ]);
}
/**
 * contentionVerdict pairs each lock request the contention sampler saw the holder block, from the
 * hold on, with the same call's protected writes: the first captured write of the request's
 * backend, at or after the request was first seen, that holds the lock it asked for (the same
 * advisory classid, objid and objsubid), or, for the cursor, that writes the cursor's row. A
 * backend that waits holds its connection until it is granted, and the head's BeginHolding and
 * the base's transaction both write on the connection that waited, under the lock it waited for,
 * so that write is the call's. Where the waiting backend wrote nothing under that key, a call
 * whose try rolled back and waited, then began again on the connection the pool handed it, the
 * first write of another pid under the key at or after the request is the call's: the drive's
 * key is its own issue's, document's or project's, which nothing else writes during its drive, and
 * the capture records such a write while the key is watched. A write of the same pid under
 * another backend start is a reused pid, never paired. A claim's write is the server's committed
 * claim (WaitRecord.claim). The evidence counts only where the sampler read pg_locks before the
 * holder took the lock and on until the proof found the writes committed, with no two reads more
 * than MAX_GAP_US apart, and at least one request found its write.
 */

function contentionVerdict(
  record: WaitRecord,
  readTable?: string,
  readOnly = false
): ContentionVerdict {
  const evidence = record.contention;
  if (evidence === null) {
    return {
      verdict: null,
      pairs: [],
      samples: 0,
      max_gap_ms: null,
      problems: ["its drive holds no contention record"],
    };
  }
  const problems = evidence.problems.map((problem) => `its contention sampler: ${problem}`);
  const held = record.marks.find((mark) => mark.what === "held");
  if (held === undefined || evidence.first_us === null || evidence.first_us >= held.t_us) {
    problems.push("its contention sampler did not read pg_locks before the holder took the lock");
  }
  // A drive whose work did not complete has no end to its evidence; waitProblems says so once.
  if (
    record.completion?.ok === true &&
    (evidence.last_us === null || evidence.last_us < record.completion.t_us)
  ) {
    problems.push(
      "its contention sampler did not read on until the proof found the call's writes committed"
    );
  }
  if (evidence.max_gap_ms === null || evidence.max_gap_ms > MAX_GAP_US / 1000) {
    problems.push(
      `two of its contention sampler's reads stand ${evidence.max_gap_ms ?? "an unknown number of"} ms apart, more than ${MAX_GAP_US / 1000} ms`
    );
  }
  const requests = evidence.requests.filter(
    (request) => held !== undefined && request.last_us >= held.t_us
  );
  if (record.holder.lock === "cursor") {
    const released = record.marks.find((mark) => mark.what === "released");
    const asked = requests.filter(
      (request) => released === undefined || request.first_us <= released.t_us
    );
    if (asked.length === 0) problems.push(...noWaitProblems(record, held, released));
    const verdict =
      problems.length > 0 || record.completion?.ok !== true
        ? null
        : asked.length > 0
          ? "waited"
          : "no-wait";
    return {
      verdict,
      pairs: [],
      samples: evidence.samples,
      max_gap_ms: evidence.max_gap_ms,
      problems,
    };
  }
  if (requests.length === 0)
    problems.push("no read of pg_locks saw a lock request the holder blocked");
  // A read-only site (readTable): its protected operation is a read, so the waiting backend's
  // protected SELECT, the relation lock request on the table it reads that the holder's lock kept
  // standing (driveSite's read trap), takes the protected write's place (Verification v11). The
  // pair is the request and that read, of the same backend-session. Its held read transaction
  // must write nothing, even after the external read trap has let it through.
  if (readTable !== undefined) {
    const reads = requests.filter(
      (request) =>
        request.locktype === "relation" &&
        request.relation === readTable &&
        isProtectedSelect(request.query, readTable) &&
        typeof request.query_start_us === "number" &&
        request.query_start_us >= (record.answer?.sent_us ?? Number.POSITIVE_INFINITY)
    );
    // Ownership alone proves no SELECT. The drive must see it after release in this same
    // backend-session, with the waiting transaction's unchanged start and granted relation lock.
    const owned = record.read_witness?.held_mode === undefined ? null : record.read_witness;
    const ended = owned?.activity?.at(-1);
    const releasedUs = record.marks.find((mark) => mark.what === "released")?.t_us ?? Infinity;
    const pairs: ContentionPair[] = [];
    for (const request of requests) {
      if (request.locktype !== "advisory") continue;
      const read = reads.find(
        (candidate) =>
          typeof request.backend_start_us === "number" &&
          candidate.pid === request.pid &&
          candidate.backend_start_us === request.backend_start_us &&
          candidate.first_us >= request.first_us
      );
      if (read !== undefined) {
        pairs.push({
          pid: request.pid,
          request_vxid: request.vxid,
          request_first_seen: isoOf(request.first_us),
          write_vxid: read.vxid,
          write_at: isoOf(read.first_us),
          relation: `${readTable} (read)`,
        });
      } else if (
        owned !== null &&
        owned.pid === request.pid &&
        typeof owned.backend_start_us === "number" &&
        owned.backend_start_us === request.backend_start_us &&
        owned.seen_us !== null &&
        owned.vxid === request.vxid &&
        typeof owned.xact_start_us === "number" &&
        owned.ended_us !== null &&
        owned.ended_us !== undefined &&
        ended !== undefined &&
        ended.t_us === owned.ended_us &&
        (ended.xact_start_us !== owned.xact_start_us ||
          ended.backend_start_us !== owned.backend_start_us ||
          (ended.vxid !== "" && ended.vxid !== owned.vxid)) &&
        (owned.activity ?? []).some(
          (row) =>
            row.pid === request.pid &&
            row.backend_start_us === request.backend_start_us &&
            row.xact_start_us === owned.xact_start_us &&
            row.vxid === request.vxid &&
            typeof row.mode === "string" &&
            row.t_us >= releasedUs &&
            row.t_us < (owned.ended_us ?? 0) &&
            isProtectedSelect(row.query, readTable) &&
            (row.query_start_us ?? 0) >= request.last_us
        )
      ) {
        pairs.push({
          pid: request.pid,
          request_vxid: request.vxid,
          request_first_seen: isoOf(request.first_us),
          write_vxid: owned.vxid ?? "",
          write_at: isoOf(owned.seen_us),
          relation: `${readTable} (${owned.held_mode} held before the wait)`,
        });
      }
    }
    if (
      pairs.length === 0 ||
      pairs.length < requests.filter((request) => request.locktype === "advisory").length
    ) {
      problems.push(
        `no read of pg_locks saw a waiting backend's protected SELECT on ${readTable} after its request`
      );
    }
    if (pairs.some((pair) => pair.request_vxid === "" || pair.write_vxid === "")) {
      problems.push("a waiting request or its protected SELECT has no virtualtransaction");
    }
    // The capture watches the same backend-session through completion. A later transaction
    // may write; the protected read transaction itself may not.
    for (const pair of readOnly ? pairs : []) {
      const request = requests.find((candidate) => candidate.pid === pair.pid);
      if (
        evidence.writes.some(
          (write) =>
            write.pid === pair.pid &&
            write.backend_start_us === request?.backend_start_us &&
            write.vxid === pair.write_vxid
        )
      )
        problems.push(`the held protected SELECT on ${readTable} wrote in ${pair.write_vxid}`);
    }
    const verdict =
      problems.length > 0 || record.completion?.ok !== true
        ? null
        : pairs.some((pair) => pair.request_vxid === pair.write_vxid)
          ? "shared"
          : "separate";
    return { verdict, pairs, samples: evidence.samples, max_gap_ms: evidence.max_gap_ms, problems };
  }
  // A claim's protected write is the server's committed claim of the delivery's effect, whichever
  // connection wrote it: a waiting request is a wait for the holder's transaction (transactionid).
  const claimed =
    record.holder.lock === "claim"
      ? (record.claim?.rows ?? []).find((row) => row.operation === "INSERT")
      : undefined;
  if (record.holder.lock === "claim" && claimed === undefined) {
    problems.push(
      "the row capture recorded no committed claim of the delivery's effect, so no protected write of the same call is known"
    );
  }
  const pairs: ContentionPair[] = [];
  // A write under the key a request asked for, at or after it.
  const underKey = (request: ContentionRequest, candidate: CapturedWrite): boolean =>
    candidate.at_us >= request.first_us &&
    request.locktype === "advisory" &&
    candidate.advisory.some(
      ([classid, objid, objsubid]) =>
        classid === request.classid && objid === request.objid && objsubid === request.objsubid
    );
  for (const request of requests) {
    const write =
      record.holder.lock === "claim"
        ? request.locktype === "transactionid"
          ? claimed
          : undefined
        : isRowLock(record.holder.lock)
          ? // A held row's protected write is the call's first committed write of that row at or
            // after the request, whichever connection made it: a request is a wait for the
            // holder's transaction or for the row's tuple lock (WaitRecord.row_lock).
            request.locktype === "transactionid" || request.locktype === "tuple"
            ? record.row_lock?.rows.find((row) => row.at_us >= request.first_us)
            : undefined
          : (evidence.writes.find(
              (candidate) =>
                candidate.pid === request.pid &&
                candidate.backend_start_us === request.backend_start_us &&
                underKey(request, candidate)
            ) ??
            // The call waited on one connection and wrote on another (a try that rolled back and
            // waited, then began again on the connection the pool handed it), the key its own.
            evidence.writes.find(
              (candidate) => candidate.pid !== request.pid && underKey(request, candidate)
            ));
    if (write !== undefined) {
      pairs.push({
        pid: request.pid,
        request_vxid: request.vxid,
        request_first_seen: isoOf(request.first_us),
        write_vxid: write.vxid,
        write_at: isoOf(write.at_us),
        relation: write.relation,
      });
    }
  }
  if (requests.length > 0 && pairs.length === 0) {
    problems.push(
      "no captured write of a waiting backend holds the lock it waited for, so no protected write of the same call is known"
    );
  }
  if (pairs.some((pair) => pair.request_vxid === "" || pair.write_vxid === "")) {
    problems.push("a waiting request or its write has no virtualtransaction");
  }
  const verdict =
    problems.length > 0 || record.completion?.ok !== true
      ? null
      : pairs.some((pair) => pair.request_vxid === pair.write_vxid)
        ? "shared"
        : "separate";
  return { verdict, pairs, samples: evidence.samples, max_gap_ms: evidence.max_gap_ms, problems };
}

/** Only the named table's actual SELECT can witness a protected read. */
function isProtectedSelect(query: string | undefined, table: string): boolean {
  return (
    typeof query === "string" &&
    /^\s*select\b/i.test(query) &&
    new RegExp(`\\b(?:from|join)\\s+(?:public\\.)?${table}\\b`, "i").test(query)
  );
}

/**
 * noWaitProblems is why the cursor's drive, in which no pass asked for the held row, does not
 * show a no-wait site's three invocations (Verification v11): a held pass, which found the row
 * held while the holder held it; no protected write while it was held; a later pass after the
 * release that judged the suggestion; and a further pass after that one, which left the judgement
 * as it was, with no second write of the suggestion and its outcome_at unchanged.
 */
function noWaitProblems(
  record: WaitRecord,
  held: Mark | undefined,
  released: Mark | undefined
): string[] {
  const noWait = record.no_wait;
  if (noWait === undefined || noWait === null || held === undefined || released === undefined) {
    return ["the drive holds no record of the cursor's three invocations"];
  }
  const problems: string[] = [];
  const heldPass = noWait.held_pass;
  if (heldPass === null || heldPass.held_calls_at_release <= heldPass.held_calls_at_hold) {
    problems.push("no pass found the cursor row held while the holder held it");
  }
  const whileHeld = noWait.row_writes.filter(
    (row) => row.at_us >= held.t_us && row.at_us <= released.t_us
  );
  if (whileHeld.length > 0) {
    problems.push(
      `a pass wrote while the holder held the cursor row: ${whileHeld.map((row) => `${row.relation} ${row.operation} in ${row.vxid}`).join(", ")}`
    );
  }
  const later = noWait.later_pass;
  if (later === null) {
    problems.push(`no pass after the release judged the suggestion ${noWait.suggestion}`);
    return problems;
  }
  if (later.cursor_vxid === null) {
    problems.push(
      `the pass that judged the suggestion in ${later.vxid} did not advance the cursor in the same transaction`
    );
  }
  const further = noWait.further_pass;
  if (further === null) {
    problems.push("no further pass ran after the later pass");
    return problems;
  }
  // The later pass's own transaction can write the row more than once (it judges the suggestion,
  // then marks it swept); a write in any other transaction after it is a second judgement.
  const again = noWait.row_writes.filter(
    (row) =>
      row.relation === "write_suggestions" &&
      row.at_us > later.at_us &&
      !(row.pid === later.pid && row.vxid === later.vxid)
  );
  if (again.length > 0) {
    problems.push(
      `the suggestion was written again after the later pass: ${again.map((row) => `${row.operation} in ${row.vxid}`).join(", ")}`
    );
  }
  if (further.outcome !== later.outcome || further.outcome_at !== later.outcome_at) {
    problems.push(
      `after the further pass the suggestion stood ${further.outcome ?? "nowhere"} at ${further.outcome_at ?? "no time"}, not the later pass's ${later.outcome} at ${later.outcome_at}`
    );
  }
  return problems;
}

/**
 * followNoWait follows the cursor's drive past the release (NoWaitRecord): it waits, for at most
 * complete_limit_s, for the later pass's captured write of the suggestion that judges it, then
 * for a call of the cursor's lock statement from a pass that starts after that one: a pass's
 * pages run back to back, so five seconds after its write the later pass has ended, and the next
 * pass the sweep starts at least a minute after it. It reads the suggestion as that further pass
 * left it and every captured write of the suggestion's row and of the cursor's from the hold on,
 * and answers the drive's completion: the later pass's judgement, kept by the further pass.
 */
async function followNoWait(
  phase: Phase,
  plan: LockPlan,
  noWait: NoWaitRecord,
  held: Mark,
  released: Mark,
  cursorCalls: () => Promise<number>
): Promise<NonNullable<WaitRecord["completion"]>> {
  // The row capture's table is the administrative login's (installWriteCapture), which the
  // application login the watch connects as may not read.
  const rowsSince = async (): Promise<CapturedRow[]> =>
    await phase.stage`
      select (extract(epoch from r.at) * 1000000)::float8 as at_us, r.pid,
             (extract(epoch from r.backend_start) * 1000000)::float8 as backend_start_us,
             r.vxid, r.relation, r.operation, r.row
      from public.short_transactions_rows r
      where r.at >= to_timestamp(${held.t_us / 1_000_000})
        and (r.relation = 'suggestion_outcome_cursor'
             or (r.relation = 'write_suggestions' and r.row->>'id' = ${noWait.suggestion}))
      order by r.at
      limit 1000`;
  const laterBy = released.mono_ms + plan.complete_limit_s * 1000;
  let later: CapturedRow | undefined;
  while (true) {
    noWait.row_writes = await rowsSince();
    later = noWait.row_writes.find(
      (row) =>
        row.relation === "write_suggestions" &&
        row.at_us >= released.t_us &&
        row.row.outcome !== "ignored"
    );
    if (later !== undefined || performance.now() >= laterBy) break;
    await Bun.sleep(1000);
  }
  if (later === undefined) {
    return {
      ok: false,
      detail: `no pass judged the suggestion ${noWait.suggestion} within ${plan.complete_limit_s} s of the release`,
      t_us: nowMicros(),
    };
  }
  const laterWrite = later;
  noWait.later_pass = {
    at_us: laterWrite.at_us,
    pid: laterWrite.pid,
    vxid: laterWrite.vxid,
    outcome: String(laterWrite.row.outcome),
    outcome_at: String(laterWrite.row.outcome_at),
    cursor_vxid:
      noWait.row_writes.find(
        (row) => row.relation === "suggestion_outcome_cursor" && row.vxid === laterWrite.vxid
      )?.vxid ?? null,
  };
  await Bun.sleep(5000);
  const before = await cursorCalls();
  const furtherBy = performance.now() + plan.complete_limit_s * 1000;
  let after = before;
  while (after <= before && performance.now() < furtherBy) {
    await Bun.sleep(1000);
    after = await cursorCalls();
  }
  if (after <= before) {
    return {
      ok: false,
      detail: `no further pass ran within ${plan.complete_limit_s} s of the later pass, which judged the suggestion ${later.row.outcome}`,
      t_us: nowMicros(),
    };
  }
  const seenUs = nowMicros();
  // The further pass's page commits in milliseconds; three seconds lets its writes land.
  await Bun.sleep(3000);
  const stood: { outcome: string | null; outcome_at: string | null }[] = await phase.watch`
    select outcome, to_jsonb(outcome_at) #>> '{}' as outcome_at from write_suggestions where id = ${noWait.suggestion}::uuid`;
  noWait.further_pass = {
    seen_us: seenUs,
    lock_calls_before: before,
    lock_calls_after: after,
    outcome: stood[0]?.outcome ?? null,
    outcome_at: stood[0]?.outcome_at ?? null,
  };
  noWait.row_writes = await rowsSince();
  return {
    ok:
      stood[0]?.outcome === noWait.later_pass.outcome &&
      stood[0]?.outcome_at === noWait.later_pass.outcome_at,
    detail: `the later pass judged the suggestion ${noWait.later_pass.outcome} at ${noWait.later_pass.outcome_at} in ${noWait.later_pass.vxid}; after the further pass it stands ${stood[0]?.outcome ?? "nowhere"} at ${stood[0]?.outcome_at ?? "no time"}`,
    t_us: nowMicros(),
  };
}

/** describePairs names each waiting request's virtualtransaction and its write's, for a failure. */
function describePairs(contention: ContentionVerdict | null): string {
  if (contention === null) return "no contention record";
  if (contention.pairs.length === 0) {
    return contention.problems.length > 0 ? contention.problems.join("; ") : "no request waited";
  }
  return contention.pairs
    .map(
      (pair) =>
        `pid ${pair.pid}: request ${pair.request_vxid}, ${pair.relation} write ${pair.write_vxid}`
    )
    .join("; ");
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
  /** The contention sampler's own session, which reads pg_locks while a site's lock is held. */
  contention: ContentionWorker;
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
  /** The intake server, once a claim site booted it (intakeServer). */
  intake: IntakeServer | null;
  intakeStarts: number;
}

/**
 * withinBound answers work's result, or "phase bound" once leftMs has passed first (no bound
 * where leftMs is infinite). It stops nothing: a drive the bound leaves in flight is the caller's
 * to stop and wait for (runLockWaits' stopDrive), and a rejection of work after the race is never
 * an unhandled rejection that ends the process before the phase writes its record.
 */
export async function withinBound<T>(work: Promise<T>, leftMs: number): Promise<T | "phase bound"> {
  if (!Number.isFinite(leftMs)) return work;
  const bound = Promise.withResolvers<"phase bound">();
  const timer = setTimeout(() => bound.resolve("phase bound"), Math.max(0, leftMs));
  try {
    return await Promise.race([work, bound.promise]);
  } finally {
    clearTimeout(timer);
  }
}

/**
 * The slowest site of a complete lock-wait phase measured so far: smoke 6
 * (linux2878-recipe-smoke6-wq7ql, lock-waits.json), room-backfill-block-ids, 335.9 s from its
 * first mark to its last. That phase read from the node's page cache; the two-container smoke
 * (linux2878-pg-container-smoke-25ztt) on the limited cache had not finished its phase after
 * 3h24m, against smoke 6's 2547 s whole phase, so its sites run at least 4.8 times slower.
 */
const SLOWEST_MEASURED_SITE_S = 336;
/** The margin over SLOWEST_MEASURED_SITE_S: twice that lower bound on the slowdown, rounded up. */
const SITE_BOUND_MARGIN = 10;

/**
 * siteBoundS is one attempt's bound at a site (its hold drive, and its contention drive where it
 * has one): SLOWEST_MEASURED_SITE_S times SITE_BOUND_MARGIN, never below the site's own documented
 * bounds, the hold after its lock was reached, its reach limit and its completion limit (the
 * command bound for a COMMAND, a boot's reach and completion for a BOOT, else the completion
 * limit), once for each drive of the attempt. The request kind is the site's own literal; a
 * request this setup-less context cannot build takes the command bound, the largest.
 */
function siteBoundS(plan: LockPlan, site: Site): number {
  let method: string;
  try {
    method = site.request({ session: "", login: "", project: "", otherProject: "", o: {} }).method;
  } catch {
    method = "COMMAND";
  }
  const completion =
    method === "COMMAND"
      ? plan.command_complete_limit_s
      : method === "BOOT"
        ? plan.boot_reach_limit_s + plan.complete_limit_s
        : plan.complete_limit_s;
  const drives = site.contention === undefined ? 1 : 2;
  const floor =
    (plan.hold_after_reached_s + reachLimitS(plan, site.id, site.lock) + completion) * drives;
  return Math.max(SLOWEST_MEASURED_SITE_S * SITE_BOUND_MARGIN, floor);
}

/**
 * siteBounds is each planned site's attempt bound (siteBoundS), by site id: the bound runLockWaits
 * gives each attempt of the site, which the site's start line prints. No record stores it.
 */
export function siteBounds(plan: LockPlan): Record<string, number> {
  return Object.fromEntries(
    plan.sites.flatMap(({ id }) => {
      const site = SITES.find((candidate) => candidate.id === id);
      return site === undefined ? [] : [[id, siteBoundS(plan, site)]];
    })
  );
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
 * --phase-limit-s bounds the whole phase, and each attempt at a site has its own bound
 * (siteBoundS). Before each attempt lock-waits.json names it (in_flight), with the site's attempts
 * already ended, so a phase ended from outside leaves which site and attempt it was driving; a
 * bound reached before a site ends the phase there, and one reached during an attempt stops that
 * attempt's drive (stopDrive) and ends the phase with a failure naming it. Every site already
 * ended keeps its record, and each site's start and end line carries its time.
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
    "--capture",
    "--phase-limit-s",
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
  // The whole phase's bound, checked before each site and raced against the site in flight: a
  // site a node's storage or a held lock keeps past it ends the phase with a named failure, and
  // every site already driven keeps its record. The default is four hours; a bound hit is a
  // failed drive, never an exemption for the sites it did not finish.
  const phaseLimitS = integer(
    optional(flags, "--phase-limit-s") ?? "14400",
    "--phase-limit-s",
    1,
    86_400
  );
  // The write capture the drive installed before its measured boot (runCapture), which this phase
  // reads through and leaves for the drive to remove once the measured server has stopped.
  const installed = readJSON<CaptureRecord>(required(flags, "--capture"));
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
  const booted = plan.sites.filter(({ id }) => {
    const reach = SITES.find((site) => site.id === id)?.reach;
    return reach === "boot" || reach === "census";
  });
  if (booted.length > 0 && bootScript === undefined) {
    throw new InputError(
      `the inputs' plan holds sites a second boot reaches (${booted.map(({ id }) => id).join(", ")}), which need --boot-script`
    );
  }
  const aux = plan.sites.filter(({ id }) => {
    const on = SITES.find((site) => site.id === id)?.on;
    return on === "aux" || on === "spec";
  });
  if (aux.length > 0 && (bootScript === undefined || listenerUrl === undefined)) {
    throw new InputError(
      `the inputs' plan holds sites the auxiliary server reaches (${aux.map(({ id }) => id).join(", ")}), which need --boot-script and --listener-url`
    );
  }
  const claims = plan.sites.filter(({ lock }) => lock === "claim");
  if (claims.length > 0 && (bootScript === undefined || natsUrl === undefined)) {
    throw new InputError(
      `the inputs' plan holds claim sites the intake server reaches (${claims.map(({ id }) => id).join(", ")}), which need --boot-script and --nats-url`
    );
  }
  const gate = listenerUrl === undefined ? null : startListenerGate(listenerUrl);
  const model = listenerUrl === undefined ? null : startStandInModel();
  const person = { cookie: await signIn(url, fixture.person) };
  const holder = connect(database);
  const watch = connect(database);
  const stats = connect(statistics);
  const stage = connect({ ...statistics, dbname: database.dbname });
  // The contention sampler writes the capture's watched backends (CAPTURE_WATCHED), a table the
  // administrative login made (installWriteCapture), so it runs on that login, on the run's copy.
  const contention = new ContentionWorker({ ...statistics, dbname: database.dbname });
  try {
    const sessions = [
      await nameSession(holder, "holder", HOLDER_APPLICATION),
      await nameSession(watch, "watch", WATCH_APPLICATION),
      await nameSession(stage, "stage", "short-transactions-staging"),
      { ...(await contention.session()), role: "contention" as const },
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
      capture: installed,
      in_flight: null,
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
      contention,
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
      intake: null,
      intakeStarts: 0,
    };
    // Every trigger the install made must still stand, so each site's writes are captured.
    const standing: { statement: number; row: number }[] = await stage`
      select count(*) filter (where tgname = ${CAPTURE_FUNCTION})::int as statement,
             count(*) filter (where tgname = ${CAPTURE_ROW_FUNCTION})::int as row
      from pg_trigger where tgname in (${CAPTURE_FUNCTION}, ${CAPTURE_ROW_FUNCTION})`;
    if (installed.installed_us === null || installed.removed_us !== null) {
      file.failures.push("the write capture's record holds no install that still stands");
    } else if (
      standing[0]?.statement !== installed.tables ||
      standing[0]?.row !== installed.row_tables.length
    ) {
      file.failures.push(
        `the write capture's triggers stand on ${standing[0]?.statement ?? 0} tables and ${standing[0]?.row ?? 0} row tables, not the ${installed.tables} and ${installed.row_tables.length} its install made`
      );
    }
    const runDir = out.includes("/") ? out.slice(0, out.lastIndexOf("/")) : ".";
    const activityLive = new LiveSamplerReader(`${runDir}/samples.ndjson.gz.live.ndjson`);
    const clockLive = new LiveSamplerReader(`${runDir}/clock-samples.ndjson.gz.live.ndjson`);
    const lockLive = new LiveSamplerReader(`${runDir}/lock-samples.ndjson.gz.live.ndjson`);
    // The site whose drive a bound stopped (stopDrive), whose holder and watch sessions it ended.
    // Typed by assertion: stopDrive assigns it from a closure, which narrowing does not follow.
    let stoppedSite = null as string | null;
    // stopDrive ends the drive a bound left in flight before the phase goes on. The holder and
    // watch sessions end at once, so each statement of the drive on them fails and it takes, holds
    // and polls nothing more; their backends end too, one waiting for a lock among them, and the
    // staging session's statement is cancelled, which keeps that session for the cleanup. The
    // drive's own finally (driveSite) then opens its gates, lets its paused processes go on, stops
    // its second boots and servers and runs its site cleanups, each failure in its record, which
    // stopDrive answers once the drive has ended, or null where the drive itself failed.
    const stopDrive = async (siteId: string, work: Promise<WaitRecord>) => {
      stoppedSite = siteId;
      await Promise.all([holder.close({ timeout: 0 }), watch.close({ timeout: 0 })]);
      const control = connect(statistics);
      try {
        const named = sessions.filter(({ role }) => role !== "contention");
        const signalled: { role: string; pid: number; ended: boolean }[] = await control`
          select s.role, a.pid,
                 case when s.role = 'stage' then pg_cancel_backend(a.pid)
                      else pg_terminate_backend(a.pid, 5000) end as ended
          from unnest(${`{${named.map(({ role }) => role).join(",")}}`}::text[],
                      ${`{${named.map(({ pid }) => pid).join(",")}}`}::int[],
                      ${`{${named.map(({ backend_start_us }) => backend_start_us).join(",")}}`}::float8[])
                 s (role, pid, backend_start_us)
          join pg_stat_activity a on a.pid = s.pid
           and (extract(epoch from a.backend_start) * 1000000)::float8 = s.backend_start_us`;
        for (const { role, pid, ended } of signalled) {
          if (role !== "stage" && !ended)
            file.failures.push(`the ${role} backend ${pid} did not end within 5 s of the bound`);
        }
      } catch (error) {
        file.failures.push(
          `the bound could not end the holder and watch backends: ${messageOf(error)}`
        );
      } finally {
        await control.close();
      }
      try {
        return await work;
      } catch (error) {
        file.failures.push(
          `the drive the bound stopped at site ${siteId} failed: ${messageOf(error)}`
        );
        return null;
      }
    };
    try {
      const phaseStarted = performance.now();
      const phaseLeftMs = () => phaseStarted + phaseLimitS * 1000 - performance.now();
      // A site's own record, or a bound reached while the site ran (its own attempt bound, or
      // the phase's backstop): the drive is then stopped, and the phase ends naming it.
      for (const [index, { id }] of plan.sites.entries()) {
        const siteStarted = performance.now();
        const elapsedS = () => Math.round((performance.now() - siteStarted) / 1000);
        const notDriven = plan.sites.slice(index).map((planned) => planned.id);
        if (phaseLeftMs() <= 0) {
          file.failures.push(
            `the lock-wait phase reached its ${phaseLimitS} s bound before site ${id}; ${notDriven.length} sites were not driven: ${notDriven.join(", ")}`
          );
          console.log(
            `${isoOf(nowMicros())} BOUND before ${id}: ${notDriven.length} sites not driven`
          );
          break;
        }
        const site = SITES.find((candidate) => candidate.id === id) as Site;
        const siteLimitS = siteBoundS(plan, site);
        console.log(
          `${isoOf(nowMicros())} start ${id} (site ${index + 1} of ${plan.sites.length}; attempt bound ${siteLimitS} s, phase bound ${Math.round(phaseLeftMs() / 1000)} s left)`
        );
        const paused: WaitRecord[] = [];
        // Before each attempt the file names it, with the site's attempts already ended, so a
        // phase ended from outside (the drive's process-group timeout, a kill) leaves which site
        // and which attempt it was driving.
        const attempt = (): InFlight => {
          const inFlight: InFlight = {
            site: id,
            site_number: index + 1,
            sites: plan.sites.length,
            attempt: paused.length + 1,
            started_us: nowMicros(),
            finished_attempts: [...paused],
            not_driven_whole: notDriven,
            stopped: null,
          };
          file.in_flight = inFlight;
          writeLockWaits(out, file);
          return inFlight;
        };
        const withinBounds = async (inFlight: InFlight, work: Promise<WaitRecord>) => {
          const outcome = await withinBound(work, Math.min(siteLimitS * 1000, phaseLeftMs()));
          if (outcome !== "phase bound") return outcome;
          const bound =
            phaseLeftMs() <= 0
              ? `the lock-wait phase reached its ${phaseLimitS} s bound`
              : `site ${id} passed its ${siteLimitS} s attempt bound`;
          const atS = elapsedS();
          console.log(`${isoOf(nowMicros())} BOUND during ${id} after ${atS} s: ${bound}`);
          inFlight.stopped = await stopDrive(id, work);
          console.log(
            `${isoOf(nowMicros())} stopped ${id}'s drive ${elapsedS() - atS} s after its bound`
          );
          return { bound, atS };
        };
        // A site whose drive past 5 s ends in a refusal is driven again, its holder letting go
        // before the site's own deadline, so the waiting call succeeds (Site.contention).
        // All samplers' actual shared-pause rule selects retries, including a contention gap
        // at most 100 ms that joins another sampler's wide gap. Every attempt remains evidence.
        const drive = async (): Promise<WaitRecord> => {
          const record = await driveSite(phase, site, "hold");
          // A bound that stopped the hold drive leaves the contention drive unstarted.
          if (site.contention !== undefined && stoppedSite === null)
            record.contention_drive = await driveSite(phase, site, "contention");
          return record;
        };
        const gapped = async (record: WaitRecord) => {
          let start = Number.POSITIVE_INFINITY;
          let end = Number.NEGATIVE_INFINITY;
          for (const drive of allWaitDrives(record)) {
            const reads = drive.contention?.reads;
            start = Math.min(start, reads?.[0]?.[3] ?? Number.POSITIVE_INFINITY);
            end = Math.max(end, reads?.at(-1)?.[3] ?? Number.NEGATIVE_INFINITY);
          }
          if (!Number.isFinite(start) || end <= start) return false;
          // Read through the drive's final answer, rather than decide on an incomplete journal.
          const deadline = performance.now() + plan.reach_limit_s * 1000;
          try {
            const [activity, clock, locks] = await Promise.all([
              activityLive.read(start, end, deadline),
              clockLive.read(start, end, deadline),
              lockLive.read(start, end, deadline),
            ]);
            return driveNeedsRetry(record, {
              windowStart: start,
              windowEnd: end,
              activity: activity.samples.map((sample) => sample.paced),
              activityTimes: activity.samples.map((sample) => sample.t_us ?? sample.paced[3]),
              activityPid: activity.pid,
              unpaced: 0,
              hidden: new Map(),
              activityHeldOff: activity.samples.flatMap((sample) =>
                sample.held_off === null
                  ? []
                  : [
                      {
                        ended_us: sample.t_us ?? sample.paced[3],
                        ...sample.held_off,
                      },
                    ]
              ),
              clock: {
                pid: clock.pid,
                samples: clock.samples.map((sample) => sample.paced),
                heldOff: clock.samples.flatMap((sample) =>
                  sample.held_off === null
                    ? []
                    : [
                        {
                          answered_us: sample.paced[3],
                          ...sample.held_off,
                        },
                      ]
                ),
                errors: 0,
                failures: [],
                ended: true,
              },
              locks: {
                pid: locks.pid,
                samples: locks.samples.map((sample) => sample.paced),
                heldOff: locks.samples.flatMap((sample) =>
                  sample.held_off === null
                    ? []
                    : [{ answered_us: sample.paced[3], ...sample.held_off }]
                ),
                errors: 0,
                failures: [],
                ended: true,
              },
              waits: [],
              outage: null,
            });
          } catch (error) {
            record.failures.push(`reading live pause evidence: ${messageOf(error)}`);
            return true;
          }
        };
        const first = await withinBounds(attempt(), drive());
        if ("bound" in first) {
          file.failures.push(
            `${first.bound} while site ${id} ran (${first.atS} s in); ${notDriven.length} sites were not driven whole: ${notDriven.join(", ")}`
          );
          writeLockWaits(out, file);
          break;
        }
        let record = first;
        let bounded: { bound: string; atS: number } | null = null;
        while (paused.length < DRIVE_AGAINS && (await gapped(record))) {
          paused.push(record);
          console.log(
            `${isoOf(nowMicros())} again ${id}: its drive has a proved node pause or a sampler coverage gap over 100 ms; earlier evidence is retained`
          );
          const again = await withinBounds(attempt(), drive());
          if ("bound" in again) {
            bounded = again;
            break;
          }
          record = again;
        }
        if (bounded !== null) {
          // The attempts already ended stay as evidence (in_flight.finished_attempts); the site
          // holds no record of a whole drive.
          file.failures.push(
            `${bounded.bound} while site ${id} ran again (${bounded.atS} s in); ${notDriven.length} sites were not driven whole: ${notDriven.join(", ")}`
          );
          writeLockWaits(out, file);
          break;
        }
        if (paused.length > 0) record.paused_attempts = paused;
        file.waits.push(record);
        file.in_flight = null;
        // A later site can wait for a natural claim lapse or compaction. Preserve completed-site
        // evidence if the enclosing process is interrupted before the final record is written.
        writeLockWaits(out, file);
        const problems = waitProblems(record, plan);
        console.log(
          `${isoOf(nowMicros())} ${problems.length === 0 ? "ok  " : "FAIL"} ${id} after ${elapsedS()} s: reached ${record.reached?.how ?? "never"}, held ${Math.round(record.held_ms ?? 0)} ms, ${record.waiters.length} waiting transactions, answered ${record.answer?.status ?? "nothing"}${problems.length === 0 ? "" : `: ${problems.join("; ")}`}`
        );
      }
    } finally {
      // The auxiliary server goes with the phase, as each second boot goes with its site.
      try {
        await phase.aux?.booted.stop();
      } catch (error) {
        file.failures.push(`the auxiliary server's stop: ${messageOf(error)}`);
      }
      phase.aux = null;
      // So does the intake server, its loopback GitHub, and the delivery settings it staged.
      try {
        await stopIntake(phase);
      } catch (error) {
        file.failures.push(`the intake server's stop: ${messageOf(error)}`);
      }
    }
    file.failures.push(...installed.failures);
    for (const { id, reason } of plan.not_driven) console.log(`not driven ${id}: ${reason}`);
    // The analysis leaves these backends' transactions out of the server's, so they must still be
    // the backends they were named as. A bound that stopped a drive ended the holder and watch
    // sessions itself (stopDrive), which is said rather than read.
    const contentionNow = await contention.session();
    const contentionNamed = sessions.find((session) => session.role === "contention");
    if (
      contentionNamed !== undefined &&
      (contentionNow.pid !== contentionNamed.pid ||
        contentionNow.backend_start_us !== contentionNamed.backend_start_us)
    ) {
      file.failures.push("the contention session's backend changed during the phase");
    }
    if (stoppedSite !== null)
      file.failures.push(
        `the bound ended the holder and watch sessions to stop site ${stoppedSite}'s drive, so their backends are not read again`
      );
    for (const [index, sql] of [holder, watch, stage].entries()) {
      const named = sessions[index];
      if (stoppedSite !== null && sql !== stage) continue;
      const now = await sessionOf(sql);
      if (
        named !== undefined &&
        (now.pid !== named.pid || now.backend_start_us !== named.backend_start_us)
      ) {
        file.failures.push(`the ${named.role} session's backend changed during the phase`);
      }
    }
    file.ended_us = nowMicros();
    writeLockWaits(out, file);
    return file.failures.length === 0 &&
      file.waits.every((record) => waitProblems(record, plan).length === 0) &&
      plan.not_driven.length === 0
      ? 0
      : 1;
  } finally {
    gate?.stop();
    model?.stop();
    await Promise.all([
      holder.close(),
      watch.close(),
      stats.close(),
      stage.close(),
      contention.close(),
    ]);
  }
}

interface SiteResources {
  sockets: Awaited<ReturnType<typeof openDocumentSocket>>[];
  servers: BootedServer[];
  stops: StopSession[];
  /** Processes a site paused (SIGSTOP), resumed when the site ends however it ends. */
  paused: number[];
  gates: Gate[];
  /**
   * What lets a second boot's held work finish before it stops: each runs before the site's
   * sockets close and its servers stop, so their shutdown drains in full.
   */
  drains: (() => Promise<void>)[];
  /** The stand-in Legion daemons a site's setup started (StandInDaemon), stopped as it ends. */
  daemons: StandInDaemon[];
  cleanups: (() => void | Promise<void>)[];
}

/**
 * setupSite makes, through the API, what site's request needs, each step in turn (SetupName), and
 * fills c.o with what it made. A step answered anything but 2xx throws, naming it.
 */
export async function setupSite(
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
    as: "agent" | "person" | "reader",
    body?: unknown,
    base: string = phase.url
  ): Promise<unknown> => {
    const answer = await call(
      base,
      method,
      path,
      as === "agent"
        ? phase.bearer
        : as === "reader"
          ? { cookie: c.o.readerCookie ?? "" }
          : phase.person,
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
    } else if (name === "cursor-suggestion") {
      // The suggestion outcome cursor's deferred work: a write_suggestions row a real issue create
      // records. A target issue holds a word of its own; once the keyword search finds it, a source
      // issue whose title holds the same word is created, and its related-item check offers the
      // target, which persistSuggestions records against the source as the agent's. The request,
      // the agent's comment on the source after it, is what the sweep judges the suggestion
      // overridden by (api/suggestion_outcomes.go suggestionOverridden), no sooner than a minute
      // after both, so no pass can judge it before the holder takes the cursor.
      const word = `zq${crypto.randomUUID().replaceAll("-", "").slice(0, 12)}`;
      const target = await send(
        name,
        "POST",
        "/api/v1/issues",
        "agent",
        withActor(c, { project: c.project, title: `Cursor drive target ${word}`, force: true })
      );
      c.o.target = id(stringMember(target, "key"), name);
      const searchBy = performance.now() + phase.plan.boot_reach_limit_s * 1000;
      while (true) {
        const found = await call(
          phase.url,
          "GET",
          `/api/v1/search?q=${word}&keywords_only=true&limit=20`,
          phase.bearer
        );
        if (found.status === 200 && found.text.includes(`"${c.o.target}"`)) break;
        if (performance.now() >= searchBy) {
          throw new Error(
            `the keyword search did not find the target issue ${c.o.target} within ${phase.plan.boot_reach_limit_s} s`
          );
        }
        await Bun.sleep(1000);
      }
      record.setup.push({
        name,
        status: 200,
        detail: `the keyword search finds the target issue ${c.o.target}`,
      });
      const source = await send(
        name,
        "POST",
        "/api/v1/issues",
        "agent",
        withActor(c, { project: c.project, title: `Cursor drive source ${word}`, force: true })
      );
      c.o.key = id(stringMember(source, "key"), name);
      const offered: { id: string }[] = await phase.watch`
        select id::text as id from write_suggestions
        where source_issue_key = ${c.o.key} and suggested_kind = 'issue' and suggested_id = ${c.o.target}
          and actor_id = ${c.session} and outcome = 'ignored' and not swept`;
      c.o.suggestion = id(offered[0]?.id, name);
      record.setup.push({
        name,
        status: 200,
        detail: `the source issue ${c.o.key}'s related-item check recorded suggestion ${c.o.suggestion} of ${c.o.target}, pending and unswept`,
      });
    } else if (name === "comment") {
      const written = await send(
        name,
        "POST",
        `/api/v1/issues/${c.o.key}/comments`,
        "agent",
        withActor(c, {
          body:
            site.id === "scope-reindex"
              ? "See #lock-wait-question."
              : "A comment the lock wait acts on.",
        })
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
    } else if (name === "person-comment" || name === "reader-comment") {
      // The person's thread, and a reply to it by the agent, which puts the thread in the person's
      // Inbox unread; the marks are sent through a second after the reply was answered. The reader
      // is a person of the drive's own, signed in at the dev sign-in route: no request of the load
      // names them, so nothing but the drive marks their threads or takes their marks lock (the
      // load's Inbox presses are the fixture person's, and one queued behind the holder would mark
      // the drive's thread first after the release).
      if (name === "reader-comment") {
        c.o.reader = `short-transactions-reader-${crypto.randomUUID().slice(0, 8)}`;
        c.o.readerCookie = await signIn(phase.url, c.o.reader);
      }
      const written = await send(
        name,
        "POST",
        `/api/v1/issues/${c.o.key}/comments`,
        name === "reader-comment" ? "reader" : "person",
        { body: "A comment of the person's, whose thread the lock wait marks." }
      );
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
        name,
        "POST",
        `/api/v1/issues/${c.o.key}/artifacts`,
        "agent",
        withActor(c, { name: "lock-wait-block-index.md", content: deferredBlockMarkdown() })
      );
      const document = id(stringMember(member(written, "artifact"), "id"), name);
      const by = performance.now() + phase.plan.complete_limit_s * 1000;
      while (true) {
        const rows: { owed: boolean }[] = await phase.watch`
          select exists(select 1 from doc_settlements_pending where artifact_id = ${document}::uuid) as owed`;
        if (rows[0]?.owed === false) break;
        if (performance.now() >= by)
          throw new Error("the deferred upload did not finish its settlement");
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
      if (document === undefined)
        throw new Error("no open issue document can receive the browser's update");
      c.o.doc = document.id;
      c.o.key = document.key;
      const server = bootServer(
        phase.bootScript,
        "boot-backfill-writer",
        {
          DISPATCH_TEST_HOOKS: "1",
          DISPATCH_TEST_SETTLE_DELAY: "10m",
        },
        phase.plan.boot_reach_limit_s
      );
      resources.servers.push(server);
      const boot = await server.answer;
      if (boot.status !== 200)
        throw new Error(`the backfill's browser process did not boot: ${boot.error}`);
      const base = stringMember(parseJSON(boot.text), "address") ?? "";
      const cookie = await signIn(base, c.login);
      const socket = await openDocumentSocket(base, cookie, document.id);
      resources.sockets.push(socket);
      const text = `Browser paragraph for the block-id backfill ${crypto.randomUUID()}.`;
      await socket.send(
        browserParagraphUpdate(text, crypto.getRandomValues(new Uint32Array(1))[0] || 1)
      );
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
        if (performance.now() >= by)
          throw new Error("the browser update did not reach stored history");
        await Bun.sleep(phase.plan.poll_ms);
      }
      record.setup.push({
        name,
        status: 200,
        detail: "the block-id-less browser update is stored",
      });
    } else if (name === "last-actor-room") {
      if (phase.bootScript === undefined) throw new Error("the live reader needs --boot-script");
      const server = bootServer(
        phase.bootScript,
        "boot-last-actor-reader",
        {
          DISPATCH_TEST_HOOKS: "1",
          DISPATCH_TEST_SETTLE_DELAY: "10m",
          PGAPPNAME: "short-transactions-last-actor",
        },
        phase.plan.boot_reach_limit_s
      );
      resources.servers.push(server);
      const boot = await server.answer;
      if (boot.status !== 200) throw new Error(`the browser's reader did not boot: ${boot.error}`);
      const base = stringMember(parseJSON(boot.text), "address") ?? "";
      const socket = await openDocumentSocket(base, await signIn(base, c.login), c.o.doc ?? "");
      resources.sockets.push(socket);
      await socket.send(
        browserParagraphUpdate(
          `A browser edit before closing ${crypto.randomUUID()}.`,
          crypto.getRandomValues(new Uint32Array(1))[0] || 1
        )
      );
      await send(
        name,
        "POST",
        `/api/v1/artifacts/${c.o.doc}/_test/hold-persistence`,
        "agent",
        { duration: "45s" },
        base
      );
      // Before the reader stops, its hold ends (the hook keeps the latest deadline, so 1 ms ends
      // it), so the browser's held append persists and its shutdown drains in full and writes its
      // observer's stop record. Its stop then must find that record; a reader killed at the stop
      // bound fails the site (bootServer).
      resources.drains.push(async () => {
        await send(
          name,
          "POST",
          `/api/v1/artifacts/${c.o.doc}/_test/hold-persistence`,
          "agent",
          { duration: "1ms" },
          base
        );
      });
      resources.cleanups.push(() => {
        const log =
          readIfPresent(`${process.env.ST_BOOT_WORK ?? ""}/logs/boot-last-actor-reader.log`) ?? "";
        if (!log.includes('msg="dispatch: transaction observer stopped"')) {
          record.failures.push(
            "the browser's reader stopped with no observer stop record in boot-last-actor-reader.log"
          );
        }
      });
    } else if (name === "undeliverable-mention") {
      // Park the listener call after its pending attempt committed. Block the completion's
      // owner, then shut the sender down: its bounded lifetime drain cancels the blocked settle
      // rather than committing a failed send. Its observer can still record a clean stop.
      const aux = await auxServer(phase);
      if (phase.gate === null)
        throw new Error("the stopped mention sender needs the listener gate");
      c.o.listenerSession = `short-transactions-unreachable-${crypto.randomUUID()}`;
      const target = `session:${listenerSession(c)}`;
      const gate = phase.gate.arm("GET", `/v1/registry/${listenerSession(c)}`);
      let completionOwnerHeld = false;
      let completionOwnerFreed = true;
      try {
        const written = await send(
          name,
          "POST",
          `/api/v1/issues/${c.o.key}/comments`,
          "agent",
          mentioning(c, { body: "A comment whose mention the lock wait takes away." }),
          aux.url
        );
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
        const stopped =
          readIfPresent(`${process.env.ST_BOOT_WORK ?? ""}/logs/${aux.logName}.log`) ?? "";
        if (!stopped.includes('msg="dispatch: transaction observer stopped"')) {
          throw new Error("the stopped sender left no clean observer stop record");
        }
      } finally {
        await gate.open();
        phase.gate.disarm();
        if (completionOwnerHeld) {
          const freed: { freed: boolean }[] = await phase.stage.unsafe(HOLDS.owner.free, [
            issueKey(c),
          ]);
          completionOwnerFreed = freed[0]?.freed === true;
        }
      }
      if (!completionOwnerFreed)
        throw new Error("the staging session lost the sender completion's owner hold");
      record.setup.push({
        name,
        status: 200,
        detail:
          "staged: the sender's completion owner was held through its graceful shutdown, because an ordinary listener refusal would settle failed instead of leaving a real pending attempt; no attempt state or claim timestamp was rewritten",
      });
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
        name,
        status: 200,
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
      if (
        phase.natsUrl === undefined ||
        phase.listenerIdentity === undefined ||
        phase.listenerUrl === undefined
      ) {
        throw new Error(
          "the abandoned mention needs the real NATS server and authenticated listener"
        );
      }
      // No publisher may consume the comment before its delayed-outbox precondition is staged.
      await phase.aux?.booted.stop();
      phase.aux = null;
      // A person's comment notifies its route; an ordinary agent comment need not notify it.
      const written = await send(name, "POST", `/api/v1/issues/${c.o.key}/comments`, "person", {
        body: "A comment left to its abandoned mention's own outbox copy.",
      });
      c.o.comment = id(stringMember(written, "id"), name);
      const session = listenerSession(c),
        target = `session:${session}`;
      // The route goes through the issue PATCH, the one writer of an issue's route, which appends
      // its issue.updated event in the same transaction.
      await send(
        name,
        "PATCH",
        `/api/v1/issues/${c.o.key}`,
        "agent",
        withActor(c, { route: target })
      );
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
      if (events.length !== 1)
        throw new Error("the comment has no unique unpublished event to stage");
      c.o.commentEvent = events[0]?.id ?? "";
      c.o.natsURL = phase.natsUrl;
      c.o.listenerURL = phase.listenerUrl;
      c.o.listenerIdentity = phase.listenerIdentity;
      record.setup.push({
        name,
        status: 200,
        detail: `staged: comment ${c.o.comment}'s mention, route, suppressed-route event and unclaimed pending attempt aged 73 hours, because no bounded real-process drive can wait out the 72-hour abandonment window; the real outbox must settle and publish it after release`,
      });
    } else if (name === "compaction-sweep-room") {
      if (phase.bootScript === undefined)
        throw new Error("the compaction sweep site needs --boot-script");
      const server = bootServer(
        phase.bootScript,
        "boot-forget-compaction",
        {
          DISPATCH_TEST_HOOKS: "1",
          DISPATCH_TEST_COMPACTION_SWEEP_INTERVAL: "2s",
          PGAPPNAME: "short-transactions-compaction-sweep",
        },
        phase.plan.boot_reach_limit_s
      );
      resources.servers.push(server);
      const boot = await server.answer;
      if (boot.status !== 200)
        throw new Error(`the compaction sweep process did not boot: ${boot.error}`);
      const base = stringMember(parseJSON(boot.text), "address") ?? "";
      for (let revision = 0; revision < COMPACTION_SWEEP_EDITS; revision++) {
        const edit = editRequest(
          c.o.doc ?? "",
          revision,
          `lock wait ${site.id} ${revision}`,
          c.session
        );
        await send(name, edit.method, edit.path, "agent", edit.body);
      }
      const gate = await armDocumentGate(
        base,
        phase.bearer,
        c.o.doc ?? "",
        "compaction-sweep-before-check"
      );
      resources.gates.push(gate);
      await gate.arrived;
      record.setup.push({
        name,
        status: 200,
        detail:
          "the real sweep parked before checking this candidate, holding no transaction or room lock",
      });
      const foldedBy = performance.now() + phase.plan.fold_limit_s * 1000;
      for (;;) {
        const rows: { n: number }[] = await phase.watch`
          select count(*)::int as n from doc_updates where artifact_id=${c.o.doc ?? ""}::uuid`;
        if (rows[0]?.n === 1) break;
        if (performance.now() >= foldedBy)
          throw new Error(
            `the candidate did not compact to one row within ${phase.plan.fold_limit_s} s`
          );
        await Bun.sleep(1000);
      }
      const log =
        readIfPresent(`${process.env.ST_BOOT_WORK ?? ""}/logs/boot-forget-compaction.log`) ?? "";
      c.o.sweepLogOffset = String(log.length);
      record.setup.push({
        name,
        status: 200,
        detail:
          "the document now holds one real compacted row; the parked sweep still holds its previously listed candidate",
      });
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
        resources.cleanups.push(() => restoreDeliverySettings(phase.stage, saved));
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
        record.setup.push({
          name,
          status: 200,
          detail: `staged: delivery settings, merged ${repo}#${number}, its production deploy and attribution, because the recipe has no real GitHub deploy history; the running reconcile must append issue.deployed itself`,
        });
      } else {
        await phase.stage`
          insert into pull_request_heads(repo,number,head_sha,head_ref,base_ref,state,issue_key,title,url,event_at,checked_at)
          values(${repo},${number},${sha},${c.o.key ?? ""},'main','closed',${c.o.key ?? ""},${`${c.o.key} recipe lock wait`},
            ${`https://github.com/${repo}/pull/${number}`},now(),now())`;
        await phase.stage`
          insert into pull_request_closes(repo,number,issue_key,rule,status,entered_at,comment_id,commented_at,close_sent_at)
          values(${repo},${number},${c.o.key ?? ""},'done','done',now()-interval '2 minutes',73,now()-interval '1 minute',now())`;
        record.setup.push({
          name,
          status: 200,
          detail: `staged: unfinished close attempt with a comment and sent close for ${repo}#${number}, because this represents GitHub applying the close before a process lost its record; the real close loop must recover it and write its event`,
        });
      }
    } else if (name === "external-issue") {
      // An issue that links an external GitHub issue: a create naming that issue again answers
      // the one that already links it. Creating the link reads nothing from GitHub.
      c.o.external = `short-transactions/lock-waits#${crypto.getRandomValues(new Uint32Array(1))[0] ?? 1}`;
      const created = await send(
        name,
        "POST",
        "/api/v1/issues",
        "agent",
        withActor(c, {
          project: c.project,
          title: `Lock wait ${site.id}`,
          external: c.o.external,
          force: true,
        })
      );
      c.o.key = id(stringMember(created, "key"), name);
    } else if (name === "replaced-history-room") {
      // A second server holds the document's room live at its head and is paused (SIGSTOP), as a
      // process stalls; the measured server then writes rows enough for its compaction queue to
      // fold the document (compactMinRows, 16 rows after the first older than compactTail), and
      // folds the paused room's whole prefix into a later row. Resumed, the paused room's catch-up
      // finds its history replaced and confirms that under the room lock (closeReplaced).
      if (phase.bootScript === undefined)
        throw new Error("the paused room's process needs --boot-script");
      const server = bootServer(
        phase.bootScript,
        "boot-room-history-replaced",
        {
          PGAPPNAME: REPLACED_HISTORY_APPLICATION,
          DISPATCH_TEST_HOOKS: "1",
          // No settlement may close this instance in place of the follower whose read is tested.
          DISPATCH_TEST_SETTLE_DELAY: "24h",
        },
        phase.plan.boot_reach_limit_s
      );
      resources.servers.push(server);
      const boot = await server.answer;
      if (boot.status !== 200)
        throw new Error(`the paused room's process did not boot: ${boot.error}`);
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
        if (performance.now() >= idleBy)
          throw new Error("the paused room's process never stood idle");
        await Bun.sleep(phase.plan.poll_ms);
      }
      c.o.pausedPid = String(pid);
      const heads: { head: number }[] = await phase.watch`
        select coalesce(max(version), 0)::float8 as head from doc_updates where artifact_id = ${c.o.doc ?? ""}::uuid`;
      const cursor = heads[0]?.head ?? 0;
      for (let revision = 0; revision < REPLACED_HISTORY_EDITS; revision++) {
        const edit = editRequest(
          c.o.doc ?? "",
          revision,
          `lock wait ${site.id} ${revision}`,
          c.session
        );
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
          throw new Error(
            `no compaction folded the paused room's rows through version ${cursor} within ${phase.plan.fold_limit_s} s`
          );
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
        name,
        "POST",
        `/api/v1/issues/${c.o.key}/artifacts`,
        "agent",
        withActor(c, {
          name: "spec.md",
          content:
            'Context\n\n:::ask{#lock-wait-question urgency="med" multiple="false"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n',
        }),
        aux.url
      );
      const by = performance.now() + phase.plan.complete_limit_s * 1000;
      let found = false;
      while (performance.now() < by) {
        const rows: { found: boolean }[] = await phase.watch`
          select exists (select 1 from asks where issue_key = ${c.o.key}
                         and block_id = 'lock-wait-question' and state = 'open') as found`;
        if (rows[0]?.found === true) {
          found = true;
          break;
        }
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
    } else if (name === "empty-document") {
      // A document made by its title alone: one version and nothing in it, the one document a
      // removal removes (api.artifactIsUntouched).
      const uploaded = await send(
        name,
        "POST",
        `/api/v1/issues/${c.o.key}/artifacts`,
        "agent",
        withActor(c, { name: "lock-wait-empty.md", content: "" })
      );
      c.o.document = id(stringMember(member(uploaded, "artifact"), "id"), name);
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
    } else if (name === "production-check") {
      // The issue of the deploy repository, and its Verification document holding k1, a check of
      // production of the deploy program (LOCK_WAIT_PRODUCTION_VERIFICATION).
      await send(
        name,
        "PATCH",
        `/api/v1/issues/${c.o.key}`,
        "agent",
        withActor(c, { repo: LOCK_WAIT_DEPLOY_REPO })
      );
      await send(
        name,
        "POST",
        `/api/v1/issues/${c.o.key}/artifacts`,
        "agent",
        withActor(c, { name: "verification.md", content: LOCK_WAIT_PRODUCTION_VERIFICATION })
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
          content:
            '# Plan\n\n:::plan_task{#default steps="implementer"}\nOne task, written behind a held lock.\n:::\n',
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
      record.setup.push({
        name,
        status: 200,
        detail: `staged refs_store_forms_owed(comment, ${c.o.comment}) under the holder, as a preceding writer can leave it`,
      });
    } else if (name === "owed-scope") {
      await phase.stage`delete from refs where from_kind='comment' and from_id=${c.o.comment}`;
      await phase.stage`insert into refs_grammar_owed(kind,id,enqueued_at)
        values('scope',${c.o.doc}::uuid,clock_timestamp())
        on conflict(kind,id) do update set enqueued_at=excluded.enqueued_at`;
      record.setup.push({
        name,
        status: 200,
        detail: `staged refs_grammar_owed(scope, ${c.o.doc}) and removed comment ${c.o.comment}'s question edge under the holder, as a moved question's preceding index can leave them`,
      });
    } else if (name === "windowed-comment") {
      // The comment indexed and windowed by the running tick before the hold, so only the debt
      // the hold stages brings the window arm to it.
      const by = performance.now() + phase.plan.boot_reach_limit_s * 1000;
      while (true) {
        const rows: { ready: boolean }[] = await phase.watch`
          select exists(select 1 from comment_block_state
            where comment_id=${c.o.comment}::uuid and revision>0 and owed_at is null
              and windows_owed_at is null) as ready`;
        if (rows[0]?.ready === true) break;
        if (performance.now() >= by)
          throw new Error("the running tick did not index and window the comment");
        await Bun.sleep(phase.plan.poll_ms);
      }
      record.setup.push({
        name,
        status: 200,
        detail: "the comment indexed and windowed before the hold",
      });
    } else if (name === "owed-comment-windows") {
      const owed: { comment_id: string }[] = await phase.stage`
        update comment_block_state set windows_owed_at=clock_timestamp()
        where comment_id=${c.o.comment}::uuid returning comment_id::text`;
      if (owed.length !== 1)
        throw new Error("the comment has no block-index state to owe windows on");
      record.setup.push({
        name,
        status: 200,
        detail: `staged comment_block_state.windows_owed_at for ${c.o.comment} under the holder; the running block-index tick must rewrite its windows`,
      });
    } else if (name === "owed-item-blocks") {
      await phase.stage`update comment_block_state set owed_at=clock_timestamp() where comment_id=${c.o.comment}::uuid`;
      record.setup.push({
        name,
        status: 200,
        detail: `staged comment_block_state.owed_at for ${c.o.comment} under the holder, as a preceding writer can leave it`,
      });
    } else if (name === "due-edit-notice") {
      await phase.stage`insert into document_edit_notices(artifact_id,from_version,to_version,editors,last_editor,due_at)
        select ${c.o.doc}::uuid,0,max(number),jsonb_build_array(${c.login}::text),
          jsonb_build_object('kind','user','id',${c.login}::text),clock_timestamp()
        from artifact_versions where artifact_id=${c.o.doc}::uuid
        on conflict(artifact_id) do update set from_version=excluded.from_version,to_version=excluded.to_version,
          editors=excluded.editors,last_editor=excluded.last_editor,due_at=excluded.due_at`;
      record.setup.push({
        name,
        status: 200,
        detail: `staged due document_edit_notices for ${c.o.doc} under the holder, naming the real latest version and fixture person`,
      });
    } else if (name === "excerpt-document") {
      const uploaded = await send(
        name,
        "POST",
        `/api/v1/issues/${c.o.key}/artifacts`,
        "agent",
        withActor(c, {
          name: "citing.md",
          content: `# A citing document\n\nSee dispatch://${c.o.key}.\n`,
        })
      );
      c.o.excerptDocument = id(stringMember(member(uploaded, "artifact"), "id"), name);
      c.o.excerptVersion = String(member(member(uploaded, "version"), "number") ?? "");
    } else if (name === "owed-excerpt") {
      const owed: { from_id: string }[] = await phase.stage`update refs set excerpt_version=null
        where from_kind='artifact' and from_id=${c.o.excerptDocument} and to_kind='issue' and to_id=${c.o.key}
        returning from_id`;
      if (owed.length !== 1)
        throw new Error(`the citing document has ${owed.length} issue mentions, wanted one`);
      record.setup.push({
        name,
        status: 200,
        detail: `staged refs.excerpt_version=null on ${c.o.excerptDocument}'s mention of ${c.o.key} under the holder, as a preceding index can leave it`,
      });
    } else if (name === "owed-document-windows") {
      const owed: { artifact_id: string }[] = await phase.stage`
        update document_block_versions set windows_owed_at=clock_timestamp()
        where artifact_id=${c.o.doc}::uuid returning artifact_id::text`;
      if (owed.length !== 1)
        throw new Error("the document has no block-index state to owe windows on");
      record.setup.push({
        name,
        status: 200,
        detail: `staged document_block_versions.windows_owed_at for ${c.o.doc} under the holder; the running block-index tick must rewrite its windows`,
      });
    } else if (name === "unloadable-history") {
      // After the spec's stored updates, one update ygo refuses from its clocks (client 7 deletes
      // 2 items at clock 2^53), as an earlier release could store: the history no longer loads
      // (docs.ErrDocumentUnloadable), the one history the rebuild route rebuilds, from the latest
      // saved version; a history that loads is refused 409 DOCUMENT_LOADS at both builds. It is
      // the update docs/rebuild_test.go's
      // TestTheRebuildAStoredHistoryYgoRefusesIsOfferedRestoresTheDocument stores and repairs.
      const update = Buffer.from([0, 1, 7, 1, ...varUint(2n ** 53n), 2]).toString("hex");
      const staged: { version: string }[] = await phase.stage`
        insert into doc_updates (artifact_id, version, update, content_changed)
        select ${c.o.doc}::uuid, coalesce(max(version), 0) + 1, decode(${update}, 'hex'), true
        from doc_updates where artifact_id = ${c.o.doc}::uuid
        returning version::text`;
      c.o.unloadableVersion = id(staged[0]?.version, name);
      record.setup.push({
        name,
        status: 200,
        detail: `staged doc_updates version ${c.o.unloadableVersion} of ${c.o.doc}, an update ygo refuses from its clocks, so the stored history no longer loads`,
      });
    } else if (name === "fresh-unnoded-comment") {
      // The last step before the hold. The staging session first takes the block-index lease
      // (duty.Exclusive's session lock: the lease namespace and the hashtext of
      // docs.BlockIndexLease), as another process of the fleet holds it while its pass runs, so the
      // running server's ticks skip until it is given back; a pass that holds it now ends first.
      // Then a real comment, whose comment.created event the broker appends, and its row unmarked
      // (node_kind null), as a writer of the release before leaves a comment's row. Under the hold,
      // comment-event-pending gives the lease back, and the next tick's read of the events after
      // its cursor names the comment (readEventPage) and waits for the comment's owner lock.
      // The issue's own document windowing is the block-index tick's too, so it finishes first:
      // the drive's quiet-owner check reads the same thing once the lease is held.
      const quietBy = performance.now() + phase.plan.boot_reach_limit_s * 1000;
      while (true) {
        const rows: { ready: boolean }[] = await phase.watch`
          select not exists(
            select 1 from artifacts a join document_block_versions b on b.artifact_id=a.id
            where a.issue_key=${c.o.key} and (b.version is null or b.windows_owed_at is not null)) as ready`;
        if (rows[0]?.ready === true) break;
        if (performance.now() >= quietBy)
          throw new Error("the issue's documents were not windowed before the lease was taken");
        await Bun.sleep(phase.plan.poll_ms);
      }
      await phase.stage.unsafe(
        `select pg_advisory_lock(${DUTY_LEASE_NAMESPACE}, hashtext('${BLOCK_INDEX_LEASE}'))`
      );
      resources.cleanups.push(async () => {
        await phase.stage.unsafe(
          `select pg_advisory_unlock(${DUTY_LEASE_NAMESPACE}, hashtext('${BLOCK_INDEX_LEASE}'))`
        );
      });
      const written = await send(
        name,
        "POST",
        `/api/v1/issues/${c.o.key}/comments`,
        "agent",
        withActor(c, { body: "A comment the block-index tick gives its node again." })
      );
      c.o.comment = id(stringMember(written, "id"), name);
      const unmarked: { event: string }[] = await phase.stage`
        with unnoded as (update comments set node_kind = null where id = ${c.o.comment}::uuid returning id)
        select coalesce((select e.id::text from events e where e.issue_key = ${c.o.key}
          and e.type = 'comment.created' and e.payload->>'id' = ${c.o.comment} order by e.id desc limit 1), '') as event
        from unnoded`;
      c.o.unnodedEvent = id(unmarked[0]?.event, name);
      record.setup.push({
        name,
        status: 200,
        detail: `took the block-index lease, wrote comment ${c.o.comment} (its comment.created event ${c.o.unnodedEvent}) and staged its row's node_kind null, as the release before writes a comment's row`,
      });
    } else if (name === "comment-event-pending") {
      // Under the hold: the tick's cursor still stands below the comment's event, so its next
      // read names the comment; then the lease goes back to the running server.
      const read: { cursor: number | null }[] = await phase.watch`
        select max(event_id)::float8 as cursor from block_index_event_cursors`;
      const cursor = read[0]?.cursor ?? null;
      if (cursor !== null && cursor >= Number(c.o.unnodedEvent ?? "0")) {
        throw new Error(
          `the block-index tick read the comment's event ${c.o.unnodedEvent} before the hold (its cursor stands at ${cursor})`
        );
      }
      await phase.stage.unsafe(
        `select pg_advisory_unlock(${DUTY_LEASE_NAMESPACE}, hashtext('${BLOCK_INDEX_LEASE}'))`
      );
      record.setup.push({
        name,
        status: 200,
        detail: `the block-index cursor stands at ${cursor ?? "no row"}, below the comment's event ${c.o.unnodedEvent}, under the holder; the block-index lease was given back`,
      });
    } else if (name === "flip-gated-steps") {
      // The other project's gated steps flipped between none and the spec step, so the patch
      // changes them and writes the project's event; an unchanged list writes none.
      const rows: { steps: string[] | null }[] = await phase.watch`
        select gated_steps::text[] as steps from projects where key = ${c.otherProject}`;
      c.o.gatedSteps = JSON.stringify((rows[0]?.steps ?? []).length === 0 ? ["spec"] : []);
      record.setup.push({
        name,
        status: 200,
        detail: `the patch sets ${c.otherProject}'s gated steps to ${c.o.gatedSteps}`,
      });
    } else if (name === "stale-excerpt") {
      // The citing document's freshness and owed rows gone and its mention stamped below its
      // latest version, as a writer of the release before leaves it, so a process's first sweep
      // lists the document (staleExcerptDocumentsQuery) and owes the mention again.
      await phase.stage`delete from reference_excerpt_freshness where artifact_id=${c.o.excerptDocument}::uuid`;
      await phase.stage`delete from reference_excerpt_owed where artifact_id=${c.o.excerptDocument}::uuid`;
      const stale: { from_id: string }[] = await phase.stage`update refs set excerpt_version=0
        where from_kind='artifact' and from_id=${c.o.excerptDocument} and to_kind='issue' and to_id=${c.o.key}
        returning from_id`;
      if (stale.length !== 1)
        throw new Error(`the citing document has ${stale.length} issue mentions, wanted one`);
      record.setup.push({
        name,
        status: 200,
        detail: `staged ${c.o.excerptDocument}'s mention of ${c.o.key} stamped at version 0 with no freshness or owed row, under the holder`,
      });
    } else if (name === "unmarked-ask") {
      // The ask's row unmarked, as the release before wrote every ask, so a booted process's
      // decisions step owes it the backfill (graphcensus.AsksOwed).
      const unmarked: { id: string }[] = await phase.stage`update asks set node_kind=null
        where id=${c.o.ask}::uuid returning id::text`;
      if (unmarked.length !== 1) throw new Error("the ask's row is not there to unmark");
      record.setup.push({
        name,
        status: 200,
        detail: `staged asks.node_kind null for ${c.o.ask} under the holder, as the release before wrote the row`,
      });
    } else if (name === "untupled-ask-opened") {
      // Under the hold: the ask's real opening event, which the broker appended, left with no
      // tuple of the ask's node stating it (its tuples sourced from it removed), as a writer of
      // the release before appends ask.opened with no tuple. A booted process's catch-up reads
      // such an event (caughtUpRead) and states it under the ask's owner lock.
      const opened: { id: string; removed: number }[] = await phase.stage`
        with opened as (select e.id from events e where e.issue_key = ${c.o.key} and e.type = 'ask.opened'
          and e.payload->>'id' = ${c.o.ask} order by e.id desc limit 1),
        removed as (delete from graph_tuples t using opened
          where t.source_event = opened.id and t.from_kind = 'ask' and t.from_id = ${c.o.ask} returning 1)
        select opened.id::text as id, (select count(*) from removed)::int as removed from opened`;
      c.o.catchUpEvent = id(opened[0]?.id, name);
      if ((opened[0]?.removed ?? 0) === 0)
        throw new Error(
          `the ask's opening event ${c.o.catchUpEvent} had no tuple of the ask's node to remove`
        );
      record.setup.push({
        name,
        status: 200,
        detail: `staged the ask's opening event ${c.o.catchUpEvent} with no tuple of ${c.o.ask}'s node stating it (${opened[0]?.removed} removed), as a preceding writer can leave it`,
      });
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
      if (phase.listenerIdentity === undefined)
        throw new Error("the real listener needs --listener-token-file");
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
      record.setup.push({
        name,
        status: answer.status,
        detail: answer.ok ? "" : text.slice(0, 500),
      });
      if (!answer.ok) throw new Error(`its setup step ${name} answered ${answer.status}`);
      c.o.listenerSession = session;
    } else if (name === "stop-session") {
      if (phase.natsUrl === undefined) throw new Error("the stop session needs --nats-url");
      resources.stops.push(await startStopSession(phase.natsUrl, listenerSession(c)));
      record.setup.push({
        name,
        status: 200,
        detail: "the session's NATS control subscription is live",
      });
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
        throw new Error(
          `its setup step ${name}'s first delivery did not settle (${state || "no attempt"})`
        );
      }
    } else if (name === "closed-issue") {
      // The issue closed through the API, its close's sweep done (its block ask withdrawn) and its
      // documents settled, so the reopen that follows is the one write of them the drive waits on.
      await send(
        name,
        "PATCH",
        `/api/v1/issues/${c.o.key}`,
        "agent",
        withActor(c, { status: "done" })
      );
      const by = performance.now() + phase.plan.complete_limit_s * 1000;
      while (true) {
        const rows: { settled: boolean }[] = await phase.watch`
          select exists (select 1 from asks where issue_key = ${c.o.key}
                           and block_id = 'lock-wait-question' and state = 'resolved')
             and not exists (select 1 from doc_settlements_pending p join artifacts a on a.id = p.artifact_id
                             where a.issue_key = ${c.o.key}) as settled`;
        if (rows[0]?.settled === true) break;
        if (performance.now() >= by)
          throw new Error("the closed issue's ask was not withdrawn and its documents settled");
        await Bun.sleep(phase.plan.poll_ms);
      }
      record.setup.push({
        name,
        status: 200,
        detail: "the issue is closed, its block ask withdrawn and its documents settled",
      });
    } else if (name === "open-ask-on-closed-issue") {
      // Under the holder: the closed issue's withdrawn block ask open again, as a close by a
      // process older than the withdrawal leaves it (api.closedIssueHoldingOpenAsk), so the
      // boot's repair withdraws it again and writes the ask, its ask.resolved event and the
      // document under the issue's owner. Staged under the hold, so no interval pass of a
      // running server repairs it before the boot's pass reaches the lock.
      const reopened: { id: string }[] = await phase.stage`
        update asks set state = 'open', resolution = null
        where issue_key = ${c.o.key} and block_id = 'lock-wait-question' and state = 'resolved'
        returning id::text`;
      c.o.ask = id(reopened[0]?.id, name);
      record.setup.push({
        name,
        status: 200,
        detail: `staged: ask ${c.o.ask} of the closed issue ${c.o.key} open again under the holder, because only a process older than the withdrawal closes an issue and leaves its asks open; the boot's repair must withdraw it and append its ask.resolved`,
      });
    } else if (name === "ask-open-after-close") {
      // Under the holder, while the close is parked after its document write committed: the ask
      // the close withdrew open again in its row, as a reopen of it between that commit and the
      // close's final sweep leaves it, so the sweep, which writes each withdrawn ask's block from
      // its row as it stands (api.sweepIssueAskBlocksTx), writes the document.
      const reopened: { id: string }[] = await phase.stage`
        update asks set state = 'open', resolution = null
        where issue_key = ${c.o.key} and block_id = 'lock-wait-question' and state = 'resolved'
        returning id::text`;
      c.o.ask = id(reopened[0]?.id, name);
      record.setup.push({
        name,
        status: 200,
        detail: `staged: ask ${c.o.ask}, which the parked close withdrew, open again in its row under the holder, because no route reopens one ask between a close's commit and its final sweep; the sweep must write its block from the row`,
      });
    } else if (name === "settled-documents") {
      // The issue's documents settled before the hold, so the only work that waits on its owner is
      // the site's request, not the settlement its creation armed.
      const by = performance.now() + phase.plan.complete_limit_s * 1000;
      while (true) {
        const rows: { settled: boolean }[] = await phase.watch`
          select not exists (select 1 from doc_settlements_pending p join artifacts a on a.id = p.artifact_id
                             where a.issue_key = ${c.o.key}) as settled`;
        if (rows[0]?.settled === true) break;
        if (performance.now() >= by)
          throw new Error("the issue's documents did not settle before the hold");
        await Bun.sleep(phase.plan.poll_ms);
      }
      record.setup.push({
        name,
        status: 200,
        detail: "the issue's documents settled before the hold",
      });
    } else if (name === "orphaned-document-node") {
      // Under the holder: the node of the issue's spec copied to an address of the issue no
      // artifacts row holds, as a build before the graph store's removal leaves the node of a
      // document it removed standing live behind no row (graphcensus.OrphanedDocumentNodes).
      const slug = `lock-wait-orphan-${crypto.randomUUID().slice(0, 8)}`;
      const staged: { id: string }[] = await phase.stage`
        insert into graph_nodes
        select (jsonb_populate_record(null::graph_nodes, to_jsonb(n) || jsonb_build_object('id', a.issue_key || '/' || ${slug}))).*
        from artifacts a join graph_nodes n on n.kind = 'artifact' and n.id = a.ref_key
        where a.id = ${c.o.doc}::uuid
        returning id`;
      c.o.orphan = id(staged[0]?.id, name);
      record.setup.push({
        name,
        status: 200,
        detail: `staged: document node ${c.o.orphan} live with no artifacts row at its address, copied from the spec's node under the holder, because only a build before the graph store's removal leaves one; the block-index tick's orphan sweep must state it gone`,
      });
    } else if (name === "nodeless-document") {
      // Under the holder: the document's node stated gone, as a build before this one that
      // created a document at an address this build's removal stated gone leaves it, so the
      // object pass owes the row a live node (graphcensus's unmarkedDocument, classGone).
      const gone: { id: string }[] = await phase.stage`
        update graph_nodes n set state = 'gone' from artifacts a
        where n.kind = 'artifact' and n.id = a.ref_key and a.id = ${c.o.document}::uuid
          and n.state <> 'gone'
        returning n.id`;
      if (gone.length !== 1) throw new Error("the document has no live node to state gone");
      record.setup.push({
        name,
        status: 200,
        detail: `staged: the node of document ${c.o.document} (${gone[0]?.id}) gone under the holder, because only a build before this one leaves a live row at an address whose node is gone; the object pass must write it live again`,
      });
    } else if (name === "anchored-comment") {
      const written = await send(
        name,
        "POST",
        `/api/v1/issues/${c.o.key}/comments`,
        "agent",
        withActor(c, {
          body: "A comment on the revision line, whose anchor the backfill pins again.",
          anchor: { artifact: c.o.doc, quote: revisionToken(0) },
        })
      );
      c.o.comment = id(stringMember(written, "id"), name);
    } else if (name === "unpinned-anchor") {
      // Under the holder: the comment's anchor without its block, as a build before stable block
      // identities wrote every anchor, so the anchor backfill owes it its block.
      const unpinned: { id: string }[] = await phase.stage`
        update comments set anchor = anchor - 'block_id'
        where id = ${c.o.comment}::uuid and anchor ? 'block_id' returning id::text`;
      if (unpinned.length !== 1) throw new Error("the comment's anchor names no block to unpin");
      record.setup.push({
        name,
        status: 200,
        detail: `staged comments.anchor without block_id for ${c.o.comment} under the holder, as a build before stable block identities wrote it`,
      });
    } else if (name === "unmarked-comment") {
      // Under the holder: the comment's row unmarked, as the release before wrote every comment,
      // so the graph store backfill's comment pass owes it its node.
      const unmarked: { id: string }[] = await phase.stage`update comments set node_kind = null
        where id = ${c.o.comment}::uuid returning id::text`;
      if (unmarked.length !== 1) throw new Error("the comment's row is not there to unmark");
      record.setup.push({
        name,
        status: 200,
        detail: `staged comments.node_kind null for ${c.o.comment} under the holder, as the release before wrote the row`,
      });
    } else if (name === "restore-project") {
      // A project of the drive's own, so the command's --project names this issue's restore alone,
      // and an issue of it, whose spec the restore writes the moved block into.
      c.o.project = ownProjectKey();
      await send(name, "POST", "/api/v1/projects", "person", {
        key: c.o.project,
        name: `Lock wait ${site.id}`,
      });
      const created = await send(
        name,
        "POST",
        "/api/v1/issues",
        "agent",
        withActor(c, {
          project: c.o.project,
          title: `Lock wait ${site.id}`,
          spec: lockWaitMarkdown(site.id),
          force: true,
        })
      );
      c.o.key = id(stringMember(created, "key"), name);
      c.o.doc = id(stringMember(created, "primary_artifact_id"), name);
    } else if (name === "restore-decisions-document") {
      // This build's upload of an ordinary document holding a section and a block ask; its
      // settlement opens the block's ask, bound to that document (asks.block_artifact_id).
      const uploaded = await send(
        name,
        "POST",
        `/api/v1/issues/${c.o.key}/artifacts`,
        "agent",
        withActor(c, { name: "lock-wait-decisions.md", content: RESTORE_DECISIONS_TEXT })
      );
      c.o.decisions = id(stringMember(member(uploaded, "artifact"), "id"), name);
      const by = performance.now() + phase.plan.complete_limit_s * 1000;
      for (;;) {
        const rows: { ask: string | null }[] = await phase.watch`
          select (select k.id::text from asks k
                  where k.block_artifact_id = ${c.o.decisions}::uuid
                    and block_id_key(k.block_id) = block_id_key(${RESTORE_ASK_BLOCK})) as ask`;
        const ask = rows[0]?.ask ?? null;
        if (ask !== null) {
          c.o.ask = ask;
          break;
        }
        if (performance.now() >= by)
          throw new Error("the uploaded document's settlement opened no ask of its block");
        await Bun.sleep(phase.plan.poll_ms);
      }
      record.setup.push({
        name,
        status: 200,
        detail: `lock-wait-decisions.md ${c.o.decisions} holds the block ask ${c.o.ask} (${RESTORE_ASK_BLOCK})`,
      });
    } else if (name === "decisions-role") {
      // Under the holder: the uploaded document given the role decisions, the role a build before
      // DECISIONS_ARE_NODES stored its issue's decisions document with (artifacts_role_check,
      // decisions_documents()). Its rows, versions, room, block index and ask stay as this build's
      // upload wrote them, so the restore's finder owes its ask block a move into the spec
      // (graphcensus.ReadRestoreWork's second shape), and nothing else changes.
      const staged: { id: string }[] = await phase.stage`
        update artifacts set role = 'decisions'
        where id = ${c.o.decisions}::uuid and issue_key = ${c.o.key} and role is null and not is_primary
        returning id::text`;
      if (staged.length !== 1) throw new Error("the uploaded document is not there to stage");
      const owed: { owed: number; commits: string }[] = await phase.stage`
        select (select count(*) from decisions_documents() d
                join document_blocks b on b.artifact_id = d.id and b.type = 'ask'
                join asks k on k.block_artifact_id = d.id
                  and block_id_key(k.block_id) = block_id_key(b.block_id)
                where d.id = ${c.o.decisions}::uuid and k.id = ${c.o.ask}::uuid)::int as owed,
               coalesce((select string_agg(distinct commit, ' ' order by commit) from server_processes
                         where heartbeat_at > now() - interval '15 seconds'), '') as commits`;
      const commits = (owed[0]?.commits ?? "").split(" ").filter((commit) => commit !== "");
      if (owed[0]?.owed !== 1)
        throw new Error("the staged document is no decisions document whose ask block is owed");
      // The restore runs only on a fleet of one build (DecisionStep.anotherBuildLive, the processes
      // whose heartbeat is within processes.LiveWindow): the command is the measured server's own
      // binary, so one build live is the fleet it restores on.
      if (commits.length !== 1)
        throw new Error(
          `the live fleet is ${commits.length === 0 ? "no build" : `the builds ${commits.join(", ")}`}, not one, so the restore would refuse it`
        );
      record.setup.push({
        name,
        status: 200,
        detail: `staged: artifacts.role decisions for ${c.o.decisions} under the holder, because only a build before DECISIONS_ARE_NODES stores a decisions document; decisions_documents() lists it with its ask block ${c.o.ask} owed, and the live fleet is the one build ${commits[0]}`,
      });
    } else if (name === "restore-gate") {
      // Under the holder: the decisions step's third-phase lock, on the staging session, until the
      // command waits for it (passRestoreGate). A server's tick tries that lock once and skips the
      // phase where it is held (DecisionStep.Tick, takeRestoreLock), so no tick restores the
      // staged document before the command does.
      const by = performance.now() + phase.plan.reach_limit_s * 1000;
      for (;;) {
        const rows: { taken: boolean }[] =
          await phase.stage`select pg_try_advisory_lock(${RESTORE_LOCK}::bigint) as taken`;
        if (rows[0]?.taken === true) break;
        if (performance.now() >= by)
          throw new Error("another session held the decisions step's third-phase lock");
        await Bun.sleep(phase.plan.poll_ms);
      }
      resources.cleanups.push(async () => {
        await phase.stage`select pg_advisory_unlock(${RESTORE_LOCK}::bigint)`;
      });
      record.setup.push({
        name,
        status: 200,
        detail:
          "staged: the staging session holds the decisions step's third-phase lock, because a server tick that took it first would restore the staged document itself; it passes to the command once the command waits for it",
      });
    } else if (name === "stale-lens") {
      // Under the holder: the lens's recorded row (attributes.artifact_id) another id than the row
      // at its document's address, as a build before this one that made a new document at the
      // address leaves it (refs.StaleSQL).
      const lens = (c.o.lens ?? "").replace(/^dispatch:\/\/lens\//, "");
      const staged: { id: string }[] = await phase.stage`
        update graph_nodes set attributes = jsonb_set(attributes, '{artifact_id}', to_jsonb(gen_random_uuid()::text))
        where kind = 'lens' and id = ${lens} and attributes ? 'artifact_id'
        returning id`;
      c.o.staleLens = id(staged[0]?.id, name);
      record.setup.push({
        name,
        status: 200,
        detail: `staged: lens ${c.o.staleLens} recording another row than the one at its document's address, under the holder, because only a build before this one that makes a new document at a removed one's address leaves it; the block-index tick's stale lens sweep must state it gone`,
      });
    } else if (name === "staged-coverage-delta") {
      // Under the hold: a delta of nothing (0 items) on a class the counts already hold, as a
      // counting trigger appends one, so the fold that takes the counts lock after the release
      // deletes it and adds nothing to its class.
      const staged: { id: string }[] = await phase.stage`
        insert into search_coverage_deltas (kind, model, matched, dead, items)
        select kind, model, matched, dead, 0 from search_coverage_counts order by kind, model limit 1
        returning id::text`;
      c.o.coverageDelta = id(staged[0]?.id, name);
      record.setup.push({
        name,
        status: 200,
        detail: `staged search_coverage_deltas ${c.o.coverageDelta}, 0 items on a class the counts hold, under the holder`,
      });
    } else if (name === "rename-pair") {
      // The other project's default repository written through the API under a name of the
      // drive's own, and that name mapped as renamed to another (repo_projects.renamed_to), as an
      // operator records a renamed repository; the next boot's pass rewrites the project's name.
      const suffix = crypto.randomUUID().slice(0, 8);
      const from = `short-transactions/rename-from-${suffix}`;
      c.o.renamedTo = `short-transactions/rename-to-${suffix}`;
      await send(
        name,
        "PUT",
        `/api/v1/projects/${c.otherProject}/default-repository`,
        "agent",
        withActor(c, { repo: from })
      );
      await phase.stage`
        insert into repo_projects (repo, project, created_by, renamed_to)
        values (${from}, ${c.otherProject}, '{"kind":"system","id":"short-transactions"}'::jsonb, ${c.o.renamedTo})`;
      resources.cleanups.push(async () => {
        await phase.stage`delete from repo_projects where repo = ${from}`;
      });
      record.setup.push({
        name,
        status: 200,
        detail: `staged repo_projects ${from} renamed to ${c.o.renamedTo}, the name ${c.otherProject}'s default repository holds`,
      });
    } else if (name === "lens-kind-id") {
      // An id no catalogue holds yet: a lowercase slug of letters and digits joined by a hyphen.
      c.o.lensKind = `lockwait-${crypto.randomUUID().replaceAll("-", "").slice(0, 12)}`;
    } else if (name === "session-group") {
      const created = await send(
        name,
        "POST",
        "/api/v1/delivery/session-groups",
        "agent",
        withActor(c, {
          name: `Lock wait group ${crypto.randomUUID().slice(0, 8)}`,
          sessions: [`short-transactions-group-${crypto.randomUUID().slice(0, 8)}`],
        })
      );
      c.o.group = id(stringMember(created, "id"), name);
    } else if (name === "project-owner-target") {
      // A full member who does not own the other project, signed in at the dev sign-in route
      // (which records the person's row), whom the command gives the project to; the project goes
      // back to its owner once the site has ended.
      c.o.ownerTarget = `short-transactions-owner-${crypto.randomUUID().slice(0, 8)}`;
      await signIn(phase.url, c.o.ownerTarget);
      const owned: { owner: string | null }[] = await phase.watch`
        select owner from projects where key = ${c.otherProject}`;
      const before = owned[0]?.owner ?? "";
      // The owner the command takes the project from, whose sessions it takes (store.SessionOwnerLock).
      c.o.ownerBefore = before;
      if (before !== "" && phase.bootScript !== undefined) {
        const script = phase.bootScript;
        const limitS = phase.plan.command_complete_limit_s;
        const logName = `command-${site.id}-give-back`;
        resources.cleanups.push(async () => {
          const back = await runCommand(
            script,
            limitS,
            "project-owner",
            [c.otherProject, before],
            logName
          ).answer;
          if (back.status !== 200) {
            record.failures.push(
              `the other project could not be given back to its owner: ${back.error ?? back.status}`
            );
          }
        });
      }
      record.setup.push({
        name,
        status: 200,
        detail: `the command gives ${c.otherProject} (owned by ${before || "nobody"}) to the full member ${c.o.ownerTarget}`,
      });
    } else if (name === "priorities") {
      // Two priorities of the drive's own, each written last in the one order, so the second
      // stands below the first and a move above it changes its rank.
      const stem = `lockwait-${crypto.randomUUID().slice(0, 8)}`;
      for (const which of ["first", "second"] as const) {
        await send(
          name,
          "POST",
          "/api/v1/priorities",
          "agent",
          withActor(c, { id: `${stem}-${which}`, title: `Lock wait ${which} priority ${stem}` })
        );
      }
      c.o.firstPriority = `${stem}-first`;
      c.o.secondPriority = `${stem}-second`;
    } else if (name === "spec-tree") {
      // A project of the drive's own, its first issue the root of The Spec the spec server serves
      // (DISPATCH_SPEC_ROOTS) and a child of it whose spec, a covered document, is settled.
      c.o.project = ownProjectKey();
      await send(name, "POST", "/api/v1/projects", "person", {
        key: c.o.project,
        name: `Lock wait ${site.id}`,
      });
      const issue = async (title: string, spec: string, parent?: string) =>
        await send(
          name,
          "POST",
          "/api/v1/issues",
          "agent",
          withActor(c, {
            project: c.o.project,
            title,
            spec,
            force: true,
            ...(parent === undefined ? {} : { parent }),
          })
        );
      c.o.root = id(
        stringMember(await issue("The root of the lock wait", "# The Spec\n\nThe root.\n"), "key"),
        name
      );
      // The settlement carry's child holds a block ask, whose answer the drive sends.
      const child = await issue(
        "A covered spec",
        site.id === "settlement-carry" ? SPEC_ASK_TEXT : SPEC_TREE_TEXT,
        c.o.root
      );
      c.o.key = id(stringMember(child, "key"), name);
      c.o.doc = id(stringMember(child, "primary_artifact_id"), name);
      const by = performance.now() + phase.plan.complete_limit_s * 1000;
      for (;;) {
        const rows: { ready: boolean }[] = await phase.watch`
          select exists(select 1 from artifact_versions where artifact_id = ${c.o.doc}::uuid)
             and not exists(select 1 from doc_settlements_pending where artifact_id = ${c.o.doc}::uuid)
             as ready`;
        if (rows[0]?.ready === true) break;
        if (performance.now() >= by) throw new Error("the covered spec was not stored and settled");
        await Bun.sleep(phase.plan.poll_ms);
      }
    } else if (name === "approved-spec") {
      // The person's approval of the covered spec's first version, which a new version carries.
      const spec = await auxServer(phase, false, c.o.root ?? "");
      await send(
        name,
        "POST",
        `/api/v1/artifacts/${c.o.doc}/reviews`,
        "person",
        { state: "approved" },
        spec.url
      );
    } else if (name === "carry-ask") {
      // The covered spec's block ask, which its settlement opened, and the newest version the
      // person approved, past which the answer's settled version must carry the approval.
      const by = performance.now() + phase.plan.reach_limit_s * 1000;
      for (;;) {
        const rows: { ask: string | null; approved: number | null }[] = await phase.watch`
          select (select a.id::text from asks a
                  where a.block_artifact_id = ${c.o.doc}::uuid and a.block_id = ${SPEC_ASK_BLOCK}
                    and a.state = 'open') as ask,
                 (select max(version) from artifact_reviews
                  where artifact_id = ${c.o.doc}::uuid and state = 'approved')::int as approved`;
        const ask = rows[0]?.ask ?? null;
        const approved = rows[0]?.approved ?? null;
        if (ask !== null && approved !== null) {
          c.o.ask = ask;
          c.o.approvedVersion = String(approved);
          break;
        }
        if (performance.now() >= by)
          throw new Error("the covered spec's block ask was not open beside the person's approval");
        await Bun.sleep(phase.plan.poll_ms);
      }
      record.setup.push({
        name,
        status: 200,
        detail: `the covered spec's block ask ${c.o.ask} is open and the person approved version ${c.o.approvedVersion}`,
      });
    } else if (name === "legion-project") {
      // A project of the drive's own, whose Legion setting no other process writes or reads, and
      // a stand-in Legion daemon of it on a loopback port (StandInDaemon).
      c.o.project = ownProjectKey();
      await send(name, "POST", "/api/v1/projects", "person", {
        key: c.o.project,
        name: `Lock wait ${site.id}`,
      });
      const daemon = startStandInDaemon(c.o.project, phase.url);
      resources.daemons.push(daemon);
      c.o.daemonUrl = daemon.url;
    } else if (name === "legion-state-event") {
      const intake = await intakeServer(phase);
      await send(
        name,
        "PUT",
        `/api/v2/projects/${c.o.project}/legion/daemon`,
        "agent",
        withActor(c, { state_url: c.o.daemonUrl ?? "" }),
        intake.url
      );
      const by = performance.now() + phase.plan.reach_limit_s * 1000;
      let position: { run: string; state_id: string } | undefined;
      while (position === undefined) {
        const rows: { run: string; state_id: string }[] = await phase.watch`
          select run, state_id from legion_event_cursors
          where project = ${c.o.project} and last_seq = 1 and run is not null and state_id is not null
            and exists(select 1 from legion_reads where project = ${c.o.project} and kind = 'read' and ok)`;
        position = rows[0];
        if (position !== undefined) break;
        if (performance.now() >= by)
          throw new Error(
            "the intake did not commit a good whole read at sequence 1 before the state event"
          );
        await Bun.sleep(phase.plan.poll_ms);
      }
      const event = crypto.randomUUID();
      c.o.stateValue = `${phase.url}/legion-state-${event}`;
      c.o.publishSubject = `notifications.legion.${c.o.project?.toLowerCase()}.state`;
      c.o.publishBody = JSON.stringify({
        event_id: event,
        source: "agent",
        source_event_id: event,
        topic: c.o.publishSubject,
        dedupe_key: `legion-outbox:${event}`,
        issued_at: Date.now(),
        payload_summary: `${c.o.project} state 2`,
        trace_id: event,
        payload: JSON.stringify({
          project: c.o.project,
          run: position.run,
          stateId: position.state_id,
          firstSeq: 2,
          seq: 2,
          at: new Date().toISOString(),
          events: [
            { seq: 2, kind: "boot", schemaVersion: 1, settings: { dispatch_url: c.o.stateValue } },
          ],
        }),
      });
      record.setup.push({
        name,
        status: 200,
        detail: `whole read committed at sequence 1; prepared unique state envelope ${event} on ${c.o.publishSubject}, changing dispatch_url to ${c.o.stateValue}; the holder takes its lock before publication`,
      });
    } else if (name === "window-approved-pull") {
      // An open pull request of INTAKE_REPO, approved at its head by an account that can write
      // to the repository, which the merge window judges and posts a check run at; and the
      // settings a boot of the server with the merge window reads INTAKE_REPO with.
      const intake = await intakeServer(phase);
      const number = 100000 + ((crypto.getRandomValues(new Uint32Array(1))[0] ?? 1) % 100000000);
      const head = Array.from(crypto.getRandomValues(new Uint8Array(20)), (byte) =>
        byte.toString(16).padStart(2, "0")
      ).join("");
      await phase.stage`
        insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, url, event_at, checked_at)
        values (${INTAKE_REPO}, ${number}, ${head}, ${`lock-wait-${number}`}, 'main', 'open',
          'A lock wait', ${`https://github.com/${INTAKE_REPO}/pull/${number}`}, clock_timestamp(), clock_timestamp())`;
      await phase.stage`
        insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
        values (${INTAKE_REPO}, ${number}, ${INTAKE_AUTHOR}, ${number}, 'APPROVED', ${head}, clock_timestamp(), true)`;
      c.o.windowPull = String(number);
      c.o.windowEnv = JSON.stringify({
        ...intake.githubEnv,
        BASELINE_NATS_URL: phase.natsUrl ?? "",
        DISPATCH_MERGE_WINDOW_REPOS: INTAKE_REPO,
        DISPATCH_MERGE_WINDOW_WORKER_URL: WINDOW_WORKER_URL,
        PGAPPNAME: WINDOW_APPLICATION,
      });
      record.setup.push({
        name,
        status: 200,
        detail: `staged: ${INTAKE_REPO}#${number} open at ${head} and approved there by ${INTAKE_AUTHOR}, who can write to it, as the intake and the merge window's reads write them for a real pull request, because the drive must not read a real repository`,
      });
    } else if (name === "window-link-read") {
      // A pull request of INTAKE_REPO that an issue link owes the merge window a read of, with no
      // head row, which a complete pass parks; and the settings a boot of the server with the
      // merge window reads INTAKE_REPO with, through the intake server's loopback GitHub.
      const intake = await intakeServer(phase);
      const number = 100000 + ((crypto.getRandomValues(new Uint32Array(1))[0] ?? 1) % 100000000);
      await phase.stage`
        insert into pull_request_link_reads (repo, number, generation, due_at)
        values (lower(${INTAKE_REPO}), ${number}, nextval('pull_request_link_read_generations'), clock_timestamp())`;
      c.o.linkRead = String(number);
      c.o.windowEnv = JSON.stringify({
        ...intake.githubEnv,
        BASELINE_NATS_URL: phase.natsUrl ?? "",
        DISPATCH_MERGE_WINDOW_REPOS: INTAKE_REPO,
        DISPATCH_MERGE_WINDOW_WORKER_URL: WINDOW_WORKER_URL,
        PGAPPNAME: WINDOW_APPLICATION,
      });
      record.setup.push({
        name,
        status: 200,
        detail: `staged: the merge window's owed read of ${INTAKE_REPO}#${number}, which no head row answers, as an issue's PATCH of its link writes it on a server with DISPATCH_MERGE_WINDOW_REPOS (delivery.Attributor.QueueLinkedReads), because the server the phase drives runs no merge window and a server that does makes its complete pass at its boot, before any write of its own`,
      });
    } else if (name === "legion-setting") {
      // The project's first setting, naming its stand-in daemon, which the held write then moves.
      // Where the intake server runs, the whole read this write wakes is recorded first, so no
      // other writer of the project's position stands beside the held write.
      await send(
        name,
        "PUT",
        `/api/v2/projects/${c.o.project}/legion/daemon`,
        "agent",
        withActor(c, { state_url: c.o.daemonUrl ?? "" })
      );
      if (phase.intake !== null) {
        const by = performance.now() + phase.plan.reach_limit_s * 1000;
        for (;;) {
          const rows: { read: boolean }[] = await phase.watch`
            select exists(select 1 from legion_reads where project = ${c.o.project}) as read`;
          if (rows[0]?.read === true) break;
          if (performance.now() >= by)
            throw new Error("the intake server recorded no read of the project's first setting");
          await Bun.sleep(phase.plan.poll_ms);
        }
      }
    } else if (name === "document-token") {
      // The token of the spec's text as it stands, which a conditional edit names as its
      // document precondition.
      const text = await send(name, "GET", `/api/v1/artifacts/${c.o.doc}/text`, "agent");
      c.o.docToken = id(stringMember(text, "token"), name);
    } else if (name === "project-block-ask") {
      // A document of the fixture's project holding a block ask, once its settlement opened the
      // ask's row: the ask the close resolves, under the project's copy lock.
      const block = `copy-wait-${crypto.randomUUID().slice(0, 8)}`;
      const uploaded = await send(
        name,
        "POST",
        `/api/v1/projects/${c.project}/artifacts`,
        "agent",
        withActor(c, {
          name: `short-transactions-copy-${crypto.randomUUID().slice(0, 8)}.md`,
          content: `Context\n\n:::ask{#${block} urgency="med" multiple="false"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n`,
          summary: "short-transactions lock wait",
        })
      );
      c.o.projectDocument = id(stringMember(member(uploaded, "artifact"), "id"), name);
      const settledBy = performance.now() + phase.plan.complete_limit_s * 1000;
      for (;;) {
        const rows: { ask: string | null }[] = await phase.watch`
          select (select a.id::text from asks a
                  where a.block_artifact_id = ${c.o.projectDocument}::uuid and a.block_id = ${block}
                    and a.state = 'open') as ask
          where not exists(select 1 from doc_settlements_pending
                           where artifact_id = ${c.o.projectDocument}::uuid)`;
        const ask = rows[0]?.ask;
        if (ask !== undefined && ask !== null) {
          c.o.ask = ask;
          break;
        }
        if (performance.now() >= settledBy)
          throw new Error("the project document's block ask did not settle open");
        await Bun.sleep(phase.plan.poll_ms);
      }
    } else if (name === "project-document") {
      // A document of the fixture's project that no issue holds, once its first version is
      // stored and settled, so the correction is the document's only writer.
      const uploaded = await send(
        name,
        "POST",
        `/api/v1/projects/${c.project}/artifacts`,
        "agent",
        withActor(c, {
          name: `short-transactions-rename-${crypto.randomUUID().slice(0, 8)}.md`,
          content: "# A project document whose title the lock wait corrects\n",
          summary: "short-transactions lock wait",
        })
      );
      c.o.projectDocument = id(stringMember(member(uploaded, "artifact"), "id"), name);
      const settledBy = performance.now() + phase.plan.reach_limit_s * 1000;
      for (;;) {
        const rows: { ready: boolean }[] = await phase.watch`
          select exists(select 1 from artifact_versions where artifact_id = ${c.o.projectDocument}::uuid)
             and not exists(select 1 from doc_settlements_pending where artifact_id = ${c.o.projectDocument}::uuid)
             as ready`;
        if (rows[0]?.ready === true) break;
        if (performance.now() >= settledBy)
          throw new Error("the project document's first version was not stored and settled");
        await Bun.sleep(phase.plan.poll_ms);
      }
    } else if (name === "change-log-free-write") {
      // A settings write with no holder, followed from its commit to its change row's arrival, as
      // the time the held write's is set beside; then the change log's watermark for the held one.
      const intake = await intakeServer(phase);
      const seq = async (): Promise<number> => {
        const rows: { seq: number }[] = await phase.watch`
          select coalesce(max(seq), 0)::float8 as seq from delivery_changes`;
        return rows[0]?.seq ?? 0;
      };
      const marker = `short-transactions/free-${crypto.randomUUID().slice(0, 8)}`;
      const before = await seq();
      const following = followChangeLog(phase, marker, before, phase.plan.reach_limit_s * 1000);
      await send(
        name,
        "PUT",
        "/api/v2/settings/delivery",
        "agent",
        deliverySettingsBody(c, marker),
        intake.url
      );
      const free = await following;
      if (free.arrival_ms === null)
        throw new Error("the free settings write's change row did not arrive in delivery_changes");
      c.o.changeFree = JSON.stringify(free);
      c.o.changeSeq = String(await seq());
      c.o.changeMarker = `short-transactions/held-${crypto.randomUUID().slice(0, 8)}`;
      record.setup.push({
        name,
        status: 200,
        detail: `a settings write with no holder committed and its change row ${free.seq} arrived ${free.arrival_ms} ms later`,
      });
    } else if (name === "published-controller") {
      // The other project's controller as its Legion daemon publishes one (only the daemon's own
      // broker credential can), so the manual clear changes it, writes the row and appends the
      // project's event under the project's owner lock.
      await phase.stage`
        insert into project_controllers (project_key, session, written_at)
        values (${c.otherProject}, 'short-transactions-controller', clock_timestamp())
        on conflict (project_key) do update set session = excluded.session, written_at = excluded.written_at`;
      record.setup.push({
        name,
        status: 200,
        detail: `staged: ${c.otherProject}'s controller short-transactions-controller, as its daemon publishes one, because only the daemon's broker credential may and a clear of no controller writes nothing`,
      });
    } else if (name === "intake-pull-request") {
      // A merged pull request of INTAKE_REPO whose title names the setup's issue, which the
      // loopback GitHub answers for, and the envelope Envoy's relay publishes for its `closed`
      // webhook under a delivery id of the drive's own. The issue's repository is made
      // INTAKE_REPO first: the attribution keeps an issue only of the pull request's repository.
      const intake = await intakeServer(phase);
      await send(
        name,
        "PATCH",
        `/api/v1/issues/${c.o.key}`,
        "agent",
        withActor(c, { repo: INTAKE_REPO })
      );
      const random = (crypto.getRandomValues(new Uint32Array(1))[0] ?? 1) % 100000000;
      // A commit id: 40 random hex digits.
      const sha = () =>
        Array.from(crypto.getRandomValues(new Uint8Array(20)), (byte) =>
          byte.toString(16).padStart(2, "0")
        ).join("");
      const pull: IntakePullRequest = {
        number: 100000 + random,
        title: `${c.o.key}: a lock wait`,
        headSha: sha(),
        headRef: `lock-wait-${random}`,
        mergeSha: sha(),
        createdAt: new Date(Date.now() - 3600000).toISOString().replace(/\.\d+Z$/, "Z"),
        mergedAt: new Date(Date.now() - 60000).toISOString().replace(/\.\d+Z$/, "Z"),
      };
      intake.pulls.set(pull.number, pull);
      c.o.delivery = `short-transactions-${crypto.randomUUID()}`;
      c.o.intakeNumber = String(pull.number);
      c.o.intakeMergeSha = pull.mergeSha;
      c.o.publishSubject = `notifications.github.${INTAKE_OWNER}.${INTAKE_NAME}.pr.${pull.number}`;
      c.o.publishBody = intakeEnvelope(c.o.delivery, c.o.publishSubject, {
        kind: "pr",
        action: "closed",
        merged: "true",
        repo: INTAKE_REPO,
        number: String(pull.number),
        title: pull.title,
        author: INTAKE_AUTHOR,
        url: `https://github.com/${INTAKE_REPO}/pull/${pull.number}`,
        head_repo: INTAKE_REPO,
        head_ref: pull.headRef,
        base_ref: "main",
        head_sha: pull.headSha,
        merge_commit_sha: pull.mergeSha,
        updated_at: pull.mergedAt,
        merged_at: pull.mergedAt,
      });
      record.setup.push({
        name,
        status: 200,
        detail: `staged: the loopback GitHub answers merged ${INTAKE_REPO}#${pull.number} (author ${INTAKE_AUTHOR}, label non-task), whose title names ${c.o.key}, because the drive must not read a real repository; its webhook's envelope is published under delivery ${c.o.delivery}`,
      });
    } else if (name === "intake-shipped") {
      // A recorded production deploy that shipped the pull request's merge commit, so the
      // delivery's issue.deployed pass appends the pull request's event (RecordDeployedEvents).
      const deploy: { id: string }[] = await phase.stage`
        insert into deploys (repo, program, commit_sha, deployed_at, source, run_id, run_attempt, recorded_by)
        values (${INTAKE_REPO}, 'recipe', ${c.o.intakeMergeSha ?? ""}, now(), 'delivery_run',
          ${Number(c.o.intakeNumber)}, 1, '{"kind":"system","id":"short-transactions"}'::jsonb)
        returning id::text`;
      await phase.stage`
        insert into pull_request_deploys (repo, number, merge_sha, deploy_id)
        values (${INTAKE_REPO}, ${Number(c.o.intakeNumber)}, ${c.o.intakeMergeSha ?? ""},
          ${deploy[0]?.id ?? ""}::bigint)`;
      record.setup.push({
        name,
        status: 200,
        detail: `staged: a production deploy of ${INTAKE_REPO} that shipped #${c.o.intakeNumber}'s merge commit, because the recipe has no real GitHub deploy history; the intake must append issue.deployed itself`,
      });
    } else if (name === "intake-run") {
      // A finished production deploy run of INTAKE_REPO, which the loopback GitHub answers for,
      // and the envelope Envoy's relay publishes for its `completed` webhook.
      const intake = await intakeServer(phase);
      const id = 100000 + ((crypto.getRandomValues(new Uint32Array(1))[0] ?? 1) % 100000000);
      intake.runs.set(id, {
        id,
        headSha: Array.from(crypto.getRandomValues(new Uint8Array(20)), (byte) =>
          byte.toString(16).padStart(2, "0")
        ).join(""),
        startedAt: new Date(Date.now() - 600000).toISOString().replace(/\.\d+Z$/, "Z"),
        completedAt: new Date(Date.now() - 60000).toISOString().replace(/\.\d+Z$/, "Z"),
      });
      c.o.delivery = `short-transactions-${crypto.randomUUID()}`;
      c.o.intakeRun = String(id);
      c.o.publishSubject = `notifications.github.${INTAKE_OWNER}.${INTAKE_NAME}.workflow.${INTAKE_DEPLOY_SEGMENT}.completed`;
      c.o.publishBody = intakeEnvelope(c.o.delivery, c.o.publishSubject, {
        kind: "workflow",
        action: "completed",
        repo: INTAKE_REPO,
        path: INTAKE_DEPLOY_WORKFLOW,
        run_id: String(id),
      });
      record.setup.push({
        name,
        status: 200,
        detail: `staged: the loopback GitHub answers ${INTAKE_REPO}'s production deploy run ${id} and its succeeded ${INTAKE_RELEASE_JOB} job, because the drive must not read a real repository; its webhook's envelope is published under delivery ${c.o.delivery}`,
      });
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
      await send(
        name,
        "PATCH",
        `/api/v1/issues/${c.o.key}`,
        "agent",
        withActor(c, { status: "backlog" })
      );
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
    1,
    3,
    ...wireUint(client),
    0,
    7,
    1,
    ...wireString("prosemirror"),
    3,
    ...wireString("paragraph"),
    7,
    0,
    ...wireUint(client),
    0,
    6,
    4,
    0,
    ...wireUint(client),
    1,
    ...wireString(text),
    0,
  ]);
}

/** A browser connection following loadtest/editors.go. SyncStatus means the room accepted
 *  its update, not that it is durable; drives separately read doc_updates for durability. */
export async function openDocumentSocket(
  base: string,
  cookie: string,
  artifact: string
): Promise<{
  send: (update: Uint8Array) => Promise<void>;
  close: () => void;
}> {
  const schema = await call(base, "GET", "/api/v1/schema/blocks", { cookie });
  const version = member(parseJSON(schema.text), "version");
  if (schema.status !== 200 || typeof version !== "number") {
    throw new Error(`reading the socket's schema answered ${schema.status}: ${schema.text}`);
  }
  const Client = WebSocket as unknown as new (
    url: string,
    options: { headers: Record<string, string> }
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
          if (byte === undefined || shift > 49)
            throw new Error("truncated document socket integer");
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
        return failed(
          `the second boot ended (exit ${code}) before it listened: ${said.join(" | ")}`
        );
      }
      return { status: 200, text: JSON.stringify(server), startUs, endUs: nowMicros() };
    }),
    Bun.sleep(limitS * 1000).then(() =>
      failed(`the second boot did not listen within ${limitS} s`)
    ),
  ]);
  // The boot script gives the server its 30 s stop grace and 5 s more (stop_boot); this waits
  // 10 s past that for the script itself.
  const stop = async (): Promise<void> => {
    if (child.exitCode !== null) return;
    child.kill("SIGTERM");
    const ended = await Promise.race([
      child.exited.then(() => true),
      Bun.sleep(45_000).then(() => false),
    ]);
    if (!ended) {
      child.kill("SIGKILL");
      await child.exited;
      // A killed process writes no observer stop record; the coverage it leaves is not whole.
      throw new Error(
        "it did not stop within 45 s of SIGTERM and was killed, so its observer wrote no stop record"
      );
    }
  };
  return { answer, stop };
}

/**
 * runBackfillCommand runs `envoy-dispatch backfill-block-ids` through the boot script and answers
 * 200 only where the command exits 0, a successful invocation. The answer keeps the raw exit code,
 * the staged document's own report line (artifactID) and the number of the command's other error
 * lines, so a failure says whether it was the staged document's or another document's. Its log is
 * command-backfill-block-ids.log: if it contains an observer start, it is an R3 source like a
 * serving process's log; otherwise the run lists it as "no R3 observer" (short-transactions.sh).
 */
function runBackfillCommand(script: string, limitS: number, artifactID: string): BootedServer {
  const startUs = nowMicros();
  const child = Bun.spawn(
    ["bash", script, "command-backfill-block-ids", "--command", "backfill-block-ids"],
    {
      stdout: "ignore",
      stderr: "ignore",
    }
  );
  return {
    answer: Promise.race([
      child.exited.then((code) => {
        const lines = (
          readIfPresent(`${process.env.ST_BOOT_WORK ?? ""}/logs/command-backfill-block-ids.log`) ??
          ""
        ).split("\n");
        const own =
          lines.find((line) => artifactID !== "" && line.startsWith(`${artifactID} `)) ?? "";
        const others = lines.filter((line) => / error \(/.test(line) && line !== own).length;
        return {
          status: code === 0 ? 200 : 0,
          text: JSON.stringify({
            command: "backfill-block-ids",
            exit: code,
            document: own,
            other_errors: others,
          }),
          error:
            code === 0
              ? undefined
              : `backfill-block-ids exited ${code}; its line for the staged document is ${own === "" ? "missing" : JSON.stringify(own)}, and ${others} other documents' lines are errors; see command-backfill-block-ids.log`,
          startUs,
          endUs: nowMicros(),
        };
      }),
      Bun.sleep(limitS * 1000).then(() => ({
        status: 0,
        text: "",
        error: `backfill-block-ids did not exit within ${limitS} s`,
        startUs,
        endUs: nowMicros(),
      })),
    ]),
    stop: async () => {
      if (child.exitCode === null) child.kill("SIGTERM");
      await child.exited;
    },
  };
}

/**
 * The commands a site runs through the boot script (st_write_boot_script's `--command`), each an
 * operator's `envoy-dispatch <command>` on the run's database, under the application name
 * short-transactions-<command>, which the site's reach witness names.
 */
const SITE_COMMANDS = [
  "project-owner",
  "lens-kind-add",
  "backfill-graph-store",
  "backfill-anchor-blocks",
  "restore-answered-asks",
];

/**
 * runCommand runs `envoy-dispatch <command> <args...>` through the boot script and answers 200
 * only where the command exits 0, with its exit code and the last lines of its log, which it
 * writes as `<name>.log` among the harness's logs: each run under a name of its own, so a later
 * run leaves an earlier one's log whole.
 */
function runCommand(
  script: string,
  limitS: number,
  command: string,
  args: string[],
  name: string
): BootedServer {
  const startUs = nowMicros();
  if (!SITE_COMMANDS.includes(command)) {
    return {
      answer: Promise.resolve({
        status: 0,
        text: "",
        error: `no site runs the command ${command}`,
        startUs,
        endUs: startUs,
      }),
      stop: async () => {},
    };
  }
  const child = Bun.spawn(["bash", script, name, "--command", command, ...args], {
    stdout: "ignore",
    stderr: "ignore",
  });
  return {
    answer: Promise.race([
      child.exited.then((code) => {
        const tail = (readIfPresent(`${process.env.ST_BOOT_WORK ?? ""}/logs/${name}.log`) ?? "")
          .trim()
          .split("\n")
          .slice(-3);
        return {
          status: code === 0 ? 200 : 0,
          text: JSON.stringify({ command, exit: code, last_lines: tail }),
          error:
            code === 0
              ? undefined
              : `${command} exited ${code}: ${tail.join(" | ")}; see ${name}.log`,
          startUs,
          endUs: nowMicros(),
        };
      }),
      Bun.sleep(limitS * 1000).then(() => ({
        status: 0,
        text: "",
        error: `${command} did not exit within ${limitS} s`,
        startUs,
        endUs: nowMicros(),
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
              const answer =
                stringMember(request, "turnId") === "short-transactions-turn"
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
              ready.reject(
                new Error(`the session received an invalid NATS message header: ${line}`)
              );
              socket.end();
              return;
            }
            incoming = { reply: fields.length === 5 ? (fields[3] ?? "") : "", length };
          }
        }
      },
      error(_socket, error) {
        ready.reject(error);
      },
      close() {
        ready.reject(new Error("the session's NATS connection closed before subscribing"));
      },
    },
  });
  const timeout = setTimeout(() => {
    ready.reject(
      new Error("the session did not subscribe to its real NATS control subject within 10 s")
    );
    socket.end();
  }, 10_000);
  try {
    await ready.promise;
  } finally {
    clearTimeout(timeout);
  }
  return {
    queue: (message) => {
      queued.add(message);
    },
    close: () => socket.end(),
  };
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
  base: string,
  credential: Credential,
  artifact: string,
  point: "after-commit" | "after-first-append" | "compaction-sweep-before-check"
): Promise<Gate> {
  const path = `/api/v1/artifacts/${artifact}/_test/live-write-pauses/${point}`;
  const armed = await call(base, "PUT", path, credential);
  if (armed.status !== 204) {
    throw new Error(`arming the document's ${point} pause answered ${armed.status}: ${armed.text}`);
  }
  const arrived = call(base, "GET", `${path}?wait=20s`, credential).then((answer) => {
    if (answer.status !== 200 || member(parseJSON(answer.text), "parked") !== true) {
      throw new Error(
        `the document write did not park at ${point}: ${answer.status} ${answer.text}`
      );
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
        throw new Error(
          `releasing the document's ${point} pause answered ${answer.status}: ${answer.text}`
        );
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
        request.method === "GET" || request.method === "HEAD"
          ? undefined
          : await request.arrayBuffer();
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
        return Response.json(
          { error: { message: "no such route", type: "api_error" }, type: "error" },
          { status: 404 }
        );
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
        return Response.json({
          ...message,
          content: [{ text, type: "text" }],
          stop_reason: "end_turn",
          usage,
        });
      }
      const event = (name: string, data: unknown) =>
        `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`;
      return new Response(
        event("message_start", {
          message: {
            ...message,
            content: [],
            stop_reason: null,
            usage: { ...usage, output_tokens: 0 },
          },
          type: "message_start",
        }) +
          event("content_block_start", {
            content_block: { text: "", type: "text" },
            index: 0,
            type: "content_block_start",
          }) +
          event("content_block_delta", {
            delta: { text, type: "text_delta" },
            index: 0,
            type: "content_block_delta",
          }) +
          event("content_block_stop", { index: 0, type: "content_block_stop" }) +
          event("message_delta", {
            delta: { stop_reason: "end_turn", stop_sequence: null },
            type: "message_delta",
            usage,
          }) +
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
 * StandInDaemon is a Legion daemon of one project of the drive's own, on a loopback port: it
 * answers `GET /legion/v1/state`, the one call Dispatch makes of a daemon (legion.Client.State),
 * with the state a daemon of no issue serves, its settings' dispatch_url and a daemon block of one
 * committed state event, which a whole read records as good, with the settings' observation
 * (legion.fetchWhole, recordObservations), before the state-envelope drives publish sequence 2.
 */
interface StandInDaemon {
  url: string;
  stop: () => void;
}

function startStandInDaemon(project: string, dispatchUrl: string): StandInDaemon {
  const state = JSON.stringify({
    issues: {},
    settings: { dispatch_url: dispatchUrl },
    daemon: {
      project,
      schemaVersion: 1,
      stateSeq: 1,
      stateId: crypto.randomUUID(),
      stateRun: crypto.randomUUID(),
    },
  });
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      if (request.method !== "GET" || new URL(request.url).pathname !== "/legion/v1/state") {
        return Response.json({ error: "no such route" }, { status: 404 });
      }
      return new Response(state, { headers: { "Content-Type": "application/json" } });
    },
  });
  return {
    url: `http://127.0.0.1:${server.port}`,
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
  /** The roots of The Spec it serves (DISPATCH_SPEC_ROOTS), "" for none. */
  specRoots: string;
}

/** The deployment name the auxiliary server's Rewrite and Define model group names. */
const STAND_IN_DEPLOYMENT = "short-transactions-stand-in";

/**
 * auxServer is the phase's auxiliary server, booted the first time a site asks for it, and again
 * after a site ended it (the undeliverable mention's), or when a site asks for other roots of The
 * Spec (specRoots, DISPATCH_SPEC_ROOTS) than it serves. It throws, naming why, where its boot did
 * not listen.
 */
async function auxServer(phase: Phase, nats?: boolean, specRoots?: string): Promise<AuxServer> {
  if (
    phase.aux !== null &&
    (nats === undefined || phase.aux.nats === nats) &&
    (specRoots === undefined || phase.aux.specRoots === specRoots)
  )
    return phase.aux;
  await phase.aux?.booted.stop();
  phase.aux = null;
  if (nats === true && phase.natsUrl === undefined)
    throw new Error("the NATS server needs --nats-url");
  if (phase.bootScript === undefined || phase.gate === null || phase.model === null) {
    throw new Error("the auxiliary server needs --boot-script and --listener-url");
  }
  const logName = `boot-aux-${nats === true ? "nats" : "plain"}-${phase.auxStarts++}`;
  const booted = bootServer(
    phase.bootScript,
    logName,
    {
      BASELINE_ENVOY_URL: phase.gate.url,
      ...(phase.listenerIdentity === undefined
        ? {}
        : { ENVOY_ACCOUNT_TOKEN_FILE: phase.listenerIdentity }),
      ...(nats === true ? { BASELINE_NATS_URL: phase.natsUrl ?? "" } : {}),
      DISPATCH_TEST_HOOKS: "1",
      DISPATCH_TEST_MODEL_URL: phase.model.url,
      DISPATCH_REWRITE_DEFINE_MODEL_KIND: "anthropic",
      DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT: STAND_IN_DEPLOYMENT,
      DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE: "1000000",
      ...(specRoots === undefined || specRoots === "" ? {} : { DISPATCH_SPEC_ROOTS: specRoots }),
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
    specRoots: specRoots ?? "",
  };
  return phase.aux;
}

/** Cleanup errors fail this site without discarding its record or skipping later sites. */
export async function runSiteCleanups(
  record: Pick<WaitRecord, "failures">,
  cleanups: (() => void | Promise<void>)[]
): Promise<void> {
  for (const close of cleanups) {
    try {
      await close();
    } catch (error) {
      record.failures.push(`site cleanup failed: ${messageOf(error)}`);
    }
  }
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
async function driveSite(phase: Phase, site: Site, mode: WaitRecord["mode"]): Promise<WaitRecord> {
  const { url, plan, holder, watch } = phase;
  const c: SiteContext = { ...phase.context, o: {} };
  const resources: SiteResources = {
    sockets: [],
    servers: [],
    stops: [],
    paused: [],
    cleanups: [],
    gates: [],
    daemons: [],
    drains: [],
  };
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
    mode,
    contention: null,
    contention_drive: null,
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
  // The calls of the statement only a head pass that found the cursor row held runs (the held pass).
  const heldCalls = async (): Promise<number> => {
    const rows: { calls: number }[] = await phase.stats`
      select coalesce(sum(calls), 0)::float8 as calls from pg_stat_statements
      where dbid = (select oid from pg_database where datname = ${phase.database})
        and query ~* ${CURSOR_HELD_STATEMENT}`;
    return Number(rows[0]?.calls ?? 0);
  };
  let release: (() => Promise<boolean>) | null = null;
  let pending: Promise<Answer> | null = null;
  let booted: BootedServer | null = null;
  let gated: Gate | null = null;
  // The change-log site's held write, followed from its send to its change row's arrival.
  let changeFollow: Promise<ChangeArrival> | null = null;
  let sampler: ContentionSampler | null = null;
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
    const proofOf =
      mode === "contention" && site.contentionProof !== undefined
        ? site.contentionProof
        : site.proof;
    let proof = proofOf(c, parseJSON(answerText));
    let ok = await proofHolds(watch, proof);
    while (!ok && performance.now() < completeBy) {
      await Bun.sleep(site.proofBeforeAnswer ? plan.poll_ms : 1000);
      if ("answered" in proof) proof = proofOf(c, parseJSON(answerText));
      ok = await proofHolds(watch, proof);
    }
    record.completion = {
      ok,
      detail: `${ok ? "found" : "found no"} ${proof.what}`,
      t_us: nowMicros(),
    };
  };
  try {
    // A site the auxiliary server reaches boots it first, if no site has (auxServer); a site of
    // The Spec's lock boots it once its setup made the root it serves (on "spec").
    let base =
      site.on === "aux"
        ? (await auxServer(phase, site.nats ?? false)).url
        : site.on === "intake"
          ? (await intakeServer(phase)).url
          : url;
    if (site.on === "aux") mark("auxiliary server listening");
    if (site.on === "intake") mark("intake server listening");
    await setupSite(
      phase,
      mode === "contention" && site.contentionSetup !== undefined
        ? { ...site, setup: site.contentionSetup }
        : site,
      c,
      record,
      resources
    );
    if (site.on === "spec") {
      base = (await auxServer(phase, false, c.o.root ?? "")).url;
      mark("auxiliary server listening");
    }
    if (site.afterHold !== undefined && c.o.key !== undefined) {
      // Finish ordinary creation work first: its windowing must not stand in for this loop's
      // later wait on the same owner. Only the afterHold stage introduces the debt being tested.
      // A site with no issue of its own has no owner's work to wait for.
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
        if (performance.now() >= by)
          throw new Error("the owner's ordinary creation work did not settle before staging");
        await Bun.sleep(plan.poll_ms);
      }
      record.setup.push({
        name: "quiet-owner",
        status: 200,
        detail: "the owner's document creation, settlement and windowing finished before its hold",
      });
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
    // The contention sampler reads pg_locks from here, before the holder takes the lock, until
    // the proof has found the call's writes committed.
    sampler = await phase.contention.start(holderPid);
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
          status: 200,
          text: "",
          startUs,
          endUs: nowMicros(),
        }));
      } else if (request.method === "BOOT") {
        if (phase.bootScript === undefined)
          throw new Error("no --boot-script boots a second server");
        // Each drive's boot logs under its own name, so a contention drive's boot leaves the
        // hold drive's log, which its proof and R3's reading of the run read, whole.
        booted = bootServer(
          phase.bootScript,
          `boot-${site.id}${mode === "contention" ? "-contention" : ""}`,
          request.env ?? {},
          plan.boot_reach_limit_s + plan.complete_limit_s
        );
        pending = booted.answer;
      } else if (request.method === "COMMAND") {
        if (phase.bootScript === undefined) throw new Error("no --boot-script runs the command");
        booted =
          request.path === "backfill-block-ids"
            ? runBackfillCommand(phase.bootScript, plan.command_complete_limit_s, c.o.doc ?? "")
            : runCommand(
                phase.bootScript,
                plan.command_complete_limit_s,
                request.path,
                request.args ?? [],
                `command-${site.id}${mode === "contention" ? "-contention" : ""}`
              );
        pending = booted.answer;
      } else if (request.method === "RESUME") {
        // The process a setup step paused goes on (SIGCONT): its own work reaches the lock.
        const pid = Number(c.o.pausedPid ?? 0);
        if (!resources.paused.includes(pid)) throw new Error("no process of this site is paused");
        process.kill(pid, "SIGCONT");
        resources.paused.splice(resources.paused.indexOf(pid), 1);
        const at = nowMicros();
        pending = Promise.resolve({
          status: 200,
          text: JSON.stringify({ resumed: pid }),
          startUs: at,
          endUs: at,
        });
      } else if (request.method === "PUBLISH") {
        // A GitHub webhook's envelope, published on its subject as Envoy's relay publishes it,
        // which the intake server's durable hands to its intake (intakeServer).
        if (phase.natsUrl === undefined) throw new Error("no --nats-url publishes the delivery");
        pending = natsPublish(phase.natsUrl, request.path, String(request.body ?? ""));
      } else {
        pending = call(
          base,
          request.method,
          request.path,
          request.as === "agent"
            ? phase.bearer
            : request.as === "reader"
              ? { cookie: c.o.readerCookie ?? "" }
              : phase.person,
          request.body
        );
      }
      mark("sent");
      if (site.lock === "change-log") {
        changeFollow = followChangeLog(
          phase,
          c.o.changeMarker ?? "",
          Number(c.o.changeSeq ?? 0),
          (plan.hold_after_reached_s + plan.complete_limit_s) * 1000
        );
      }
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
      if (phase.gate === null || phase.model === null) {
        throw new Error("no --listener-url gives it a door");
      } else {
        gate =
          site.gate.door === "listener"
            ? phase.gate.arm(site.gate.method, site.gate.path(c))
            : site.gate.door === "model"
              ? phase.model.arm(site.gate.reply)
              : await armDocumentGate(base, phase.bearer, site.gate.artifact(c), site.gate.point);
      }
      gated = gate;
      send();
      const arrivedBy = performance.now() + reachLimitS(plan, site.id, site.lock) * 1000;
      // Rewrite starts a detached model call and answers 202 before that call arrives. A
      // synchronous listener or document call must arrive before its HTTP request answers.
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
        void socket
          .send(
            browserParagraphUpdate(
              `The browser's final edit ${crypto.randomUUID()}.`,
              crypto.getRandomValues(new Uint32Array(1))[0] || 1
            )
          )
          .catch((error: unknown) => {
            record.setup.push({
              name: "last-actor-room",
              status: 0,
              detail: `the append held past the close ended: ${messageOf(error)}`,
            });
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
    } else if (isRowLock(site.lock)) {
      // The row as another writer of it holds it, in a transaction of the holder's own, rolled
      // back at the release (ROW_HOLDS).
      const { table } = ROW_HOLDS[site.lock];
      const key = site.key(c);
      record.holder.statement = `begin; select 1 from ${table} where project = $1 for update`;
      record.holder.args = [key];
      record.row_lock = { table, key, rows: [] };
      await holder.unsafe("begin");
      release = async () => {
        await holder.unsafe("rollback");
        return true;
      };
      const rows: unknown[] = await holder.unsafe(
        `select 1 from ${table} where project = $1 for update`,
        [key]
      );
      if (rows.length !== 1) throw new Error(`${table} holds ${rows.length} rows of ${key}`);
      const own: { vxid: string }[] = await holder`
        select coalesce((select virtualxid from pg_locks where pid = pg_backend_pid()
                          and locktype = 'virtualxid' and mode = 'ExclusiveLock' limit 1), '') as vxid`;
      record.holder.vxid = own[0]?.vxid ?? "";
    } else if (site.lock === "claim") {
      // An older claim of the delivery's effect, uncommitted, as a delivery in flight on another
      // process holds it; rolled back at the release, so the redelivery's effect is written.
      const effect = site.claim?.(c) ?? "";
      const delivery = c.o.delivery ?? "";
      if (effect === "" || delivery === "")
        throw new Error("the claim site names no effect or delivery");
      c.o.claimEffect = effect;
      record.holder.statement =
        "begin; insert into applied_deliveries (delivery_id, effect) values ($1, $2)";
      record.holder.args = [delivery, effect];
      record.claim = { delivery, effect, rows: [] };
      await holder.unsafe("begin");
      release = async () => {
        await holder.unsafe("rollback");
        return true;
      };
      await holder`insert into applied_deliveries (delivery_id, effect) values (${delivery}, ${effect})`;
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
          if (performance.now() >= by)
            throw new Error("the holder did not queue behind the parked close");
          await Bun.sleep(plan.poll_ms);
        }
        await gate?.open();
        await taking;
        const rows: { xid: string }[] = await watch`
          select xmin::text as xid from doc_settlements_pending where artifact_id = ${c.o.doc}::uuid`;
        c.o.lastActorXid = rows[0]?.xid ?? "";
        if (c.o.lastActorXid === "")
          throw new Error("the committed close left no pending-settlement row");
      } else {
        await holder.unsafe(hold.take, args);
      }
    }
    const held = mark("held");
    // A proof of work that must postdate the hold reads its time (a claim's applied_at).
    c.o.heldUs = String(held.t_us);
    if (site.afterHold !== undefined) {
      await setupSite(phase, { ...site, setup: site.afterHold }, c, record, resources);
      mark("staged under hold");
    }
    await gate?.open();
    const callsAtHold = site.lock === "cursor" ? await cursorCalls() : null;
    const heldCallsAtHold = site.lock === "cursor" ? await heldCalls() : null;
    if (site.lock === "cursor") {
      record.no_wait = {
        suggestion: c.o.suggestion ?? "",
        held_pass: null,
        later_pass: null,
        further_pass: null,
        row_writes: [],
      };
    }
    if (site.send !== "first" && site.gate === undefined) send();
    if (site.id === "decisions-restore-issue") {
      // The staged state is owed now, so the third-phase lock passes to the command's backend
      // before any server tick can take it (restore-gate, passRestoreGate).
      let ended = false;
      const command = pending as Promise<Answer> | null;
      void command?.then(
        () => {
          ended = true;
        },
        () => {
          ended = true;
        }
      );
      const pass = await passRestoreGate(
        phase.stage,
        watch,
        site.waitingApplication ?? "",
        reachLimitS(plan, site.id, site.lock),
        plan.poll_ms,
        () => ended
      );
      record.setup.push({
        name: "restore-gate",
        status: 200,
        detail: `the third-phase lock passed to the command's backend ${pass.pid}, queued ${pass.try_waited_ms} ms into its try, freed at ${pass.freed_us} and held by it at ${pass.held_us}`,
      });
      mark("restore gate passed");
    }
    // The cursor's request writes the event the suggestion is judged by; it waits on nothing.
    if (site.lock === "cursor") await answered();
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
      const holdUntil =
        record.reached.mono_ms +
        (mode === "contention" && site.contention !== undefined
          ? site.contention.release_after_ms
          : plan.hold_after_reached_s * 1000);
      while (performance.now() < holdUntil) {
        await poll();
        await Bun.sleep(plan.poll_ms);
      }
    }
    if (callsAtHold !== null && heldCallsAtHold !== null && record.no_wait) {
      record.cursor_calls = { at_hold: callsAtHold, at_release: await cursorCalls() };
      record.no_wait.held_pass = {
        held_calls_at_hold: heldCallsAtHold,
        held_calls_at_release: await heldCalls(),
      };
    }
    // Every backend waiting now is watched before it is granted, so the write capture records the
    // writes it makes once it holds the lock (startContention).
    await sampler?.mark();
    // A waiting transaction can already hold the read table's lock, including one acquired
    // while preparing a batched SELECT. Queueing ACCESS EXCLUSIVE then makes a deadlock with
    // the holder's advisory lock. Check first and record why no trap was queued.
    let followingRead: Promise<void> | undefined;
    if (site.readWitness !== undefined) {
      const pids = `{${[...new Set(record.waiters.map((waiter) => waiter.pid))].join(",")}}`;
      const owned: (ReadActivity & { mode: string })[] = await watch`
        select l.pid, (extract(epoch from a.backend_start) * 1000000)::float8 as backend_start_us,
               (extract(epoch from a.xact_start) * 1000000)::float8 as xact_start_us,
               l.virtualtransaction as vxid, l.mode,
               (extract(epoch from clock_timestamp()) * 1000000)::float8 as t_us
        from pg_locks l join pg_stat_activity a on a.pid = l.pid
        where l.locktype = 'relation' and l.relation = ${site.readWitness}::regclass
          and l.granted and l.pid = any(${pids}::int[])
          and ${holderPid}::int = any(pg_blocking_pids(l.pid))
          and exists (select 1 from pg_locks pending
                      where pending.pid = l.pid and not pending.granted
                        and pending.virtualtransaction = l.virtualtransaction)
        order by l.pid limit 1`;
      const own = owned.find((row) =>
        record.waiters.some(
          (waiter) =>
            row.pid === waiter.pid &&
            row.backend_start_us === waiter.backend_start_us &&
            row.vxid === waiter.vxid
        )
      );
      if (own === undefined) {
        record.read_trap = await takeReadTrap(holder, watch, site.readWitness);
        if (!record.read_trap.taken)
          record.failures.push(
            `the holder could not acquire the ${site.readWitness} read trap within its 5 s budget. See read_trap for blockers.`
          );
      } else {
        record.read_trap = {
          table: site.readWitness,
          pid: holderPid,
          backend_start_us:
            phase.sessions.find((session) => session.role === "holder")?.backend_start_us ?? 0,
          budget_ms: 5000,
          started_us: Math.round(own.t_us),
          ended_us: Math.round(own.t_us),
          taken: false,
          skipped: `waiting transaction ${own.vxid} of backend ${own.pid} already holds ${own.mode} on ${site.readWitness}`,
          samples: [],
          timeout: null,
        };
        record.read_witness = {
          table: site.readWitness,
          pid: own.pid,
          backend_start_us: own.backend_start_us,
          vxid: own.vxid,
          seen_us: Math.round(own.t_us),
          held_mode: own.mode,
          xact_start_us: own.xact_start_us ?? undefined,
        };
        const followed = followReadTransaction(
          watch,
          record.read_witness,
          plan.complete_limit_s * 1000
        );
        followingRead = followed;
        resources.cleanups.push(() => followed);
        // Attach a handler before release so a failed observation cannot become an unhandled rejection.
        void followingRead.catch(() => {});
      }
    }
    const trapped = record.read_trap?.taken === true;
    const freed = await release();
    release = null;
    const released = mark("released");
    // A proof of work a pass does after the release reads its time (the heartbeat's).
    c.o.releasedUs = String(released.t_us);
    record.held_ms = released.mono_ms - held.mono_ms;
    if (!freed) record.failures.push("the holder's session no longer held the lock it released");
    if (trapped && site.readWitness !== undefined) {
      try {
        const pids = `{${[...new Set(record.waiters.map((waiter) => waiter.pid))].join(",")}}`;
        const by = performance.now() + plan.reach_limit_s * 1000;
        let seen: { pid: number; backend_start_us: number; vxid: string; t_us: number } | undefined;
        while (seen === undefined && performance.now() < by) {
          const rows: { pid: number; backend_start_us: number; vxid: string; t_us: number }[] =
            await watch`
            select l.pid, (extract(epoch from a.backend_start) * 1000000)::float8 as backend_start_us,
                   l.virtualtransaction as vxid,
                   (extract(epoch from clock_timestamp()) * 1000000)::float8 as t_us
            from pg_locks l join pg_stat_activity a on a.pid = l.pid
            where l.locktype = 'relation' and l.relation = ${site.readWitness}::regclass
              and not l.granted and l.pid = any(${pids}::int[])
            limit 1`;
          seen = rows[0];
          if (seen === undefined) await Bun.sleep(10);
        }
        // The sampler's own reads, which the verdict reads, see the request before it goes.
        if (seen !== undefined) {
          await Bun.sleep(CONTENTION_INTERVAL_MS * 2);
          await sampler?.mark();
        }
        record.read_witness = {
          table: site.readWitness,
          pid: seen?.pid ?? null,
          backend_start_us: seen?.backend_start_us ?? null,
          vxid: seen?.vxid ?? null,
          seen_us: seen === undefined ? null : Math.round(seen.t_us),
        };
      } finally {
        await holder.unsafe("rollback");
        mark("read trap released");
      }
    }
    await followingRead;
    if (site.proofBeforeAnswer) await prove(released);
    await answered();
    const expected = mode === "contention" ? undefined : site.expectedAnswer;
    const answersWrong = answerProblems(record, expected);
    if (answersWrong.length > 0) {
      record.completion = {
        ok: false,
        detail:
          expected === undefined ? "the request was not answered 2xx" : answersWrong.join("; "),
        t_us: nowMicros(),
      };
    } else if (site.lock === "cursor" && record.no_wait) {
      record.completion = await followNoWait(
        phase,
        plan,
        record.no_wait,
        held,
        released,
        cursorCalls
      );
    } else if (record.completion === null) {
      await prove(released);
    }
    if (record.completion?.ok === true) mark("completed");
    if (record.claim) {
      // Every committed write of the claim's row from the hold on: the holder's rolled back.
      record.claim.rows = await phase.stage`
        select (extract(epoch from r.at) * 1000000)::float8 as at_us, r.pid,
               (extract(epoch from r.backend_start) * 1000000)::float8 as backend_start_us,
               r.vxid, r.relation, r.operation, r.row
        from public.short_transactions_rows r
        where r.at >= to_timestamp(${held.t_us / 1_000_000}) and r.relation = 'applied_deliveries'
          and r.row->>'delivery_id' = ${record.claim.delivery} and r.row->>'effect' = ${record.claim.effect}
        order by r.at
        limit 100`;
    }
    if (record.row_lock) {
      // Every committed write of the held row from the hold on: the holder's own wrote nothing.
      record.row_lock.rows = await phase.stage`
        select (extract(epoch from r.at) * 1000000)::float8 as at_us, r.pid,
               (extract(epoch from r.backend_start) * 1000000)::float8 as backend_start_us,
               r.vxid, r.relation, r.operation, r.row
        from public.short_transactions_rows r
        where r.at >= to_timestamp(${held.t_us / 1_000_000}) and r.relation = ${record.row_lock.table}
          and r.row->>'project' = ${record.row_lock.key}
        order by r.at
        limit 100`;
    }
    if (changeFollow !== null) {
      record.change_log = {
        free: parseJSON(c.o.changeFree ?? "null") as ChangeArrival | null,
        held: await changeFollow,
      };
    }
    record.contention = await sampler.stop();
    sampler = null;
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
      try {
        await gate.open();
      } catch (error) {
        record.failures.push(`releasing the setup pause failed: ${messageOf(error)}`);
      }
    }
    for (const drain of resources.drains) {
      try {
        await drain();
      } catch (error) {
        record.failures.push(
          `a second boot's held work could not be let go before its stop: ${messageOf(error)}`
        );
      }
    }
    for (const socket of resources.sockets) socket.close();
    for (const daemon of resources.daemons) daemon.stop();
    for (const session of resources.stops) session.close();
    for (const server of resources.servers) {
      try {
        await server.stop();
      } catch (error) {
        record.failures.push(`a second server's stop: ${messageOf(error)}`);
      }
    }
    await runSiteCleanups(record, resources.cleanups);
    if (sampler !== null) {
      try {
        record.contention = await sampler.stop();
      } catch (error) {
        record.failures.push(`the contention sampler could not stop: ${messageOf(error)}`);
      }
    }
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
  /** The functions the production check matches against R3's opening stack. */
  frames: string[];
}

// JSON imports widen string literals. The embedded table's Go loader and its tests check roles
// and frames; the recipe's named test below checks every driven site's row.
const productionPaths = productionPathTable.paths as (Omit<PathDef, "patterns"> & {
  statements: string[];
})[];
// The recipe and production check read the same rows, in the same order.
const PATHS: PathDef[] = productionPaths.map(({ statements, ...path }) => ({
  ...path,
  patterns: statements.map((pattern) => new RegExp(pattern, "i")),
}));

/**
 * Check the shared table against what the recipe reads of it: the rows it finds by id (the
 * embedding commit's), the census's other last (OTHER_PATH), and every driven site's lock and
 * named function.
 */
export function productionPathTableProblems(): string[] {
  const problems: string[] = [];
  if (!PATHS.some((path) => path.id === "embedding-commit" && path.role === "r1")) {
    problems.push("no R1 row embedding-commit, which the analysis reads by id");
  }
  if (PATHS[PATHS.length - 1]?.id !== "other") {
    problems.push("the last row is not other, which OTHER_PATH names");
  }
  for (const site of SITES) {
    const path = PATHS.find((path) => path.wait === site.lock);
    if (path === undefined) {
      problems.push(`${site.id}: no shared path for lock ${site.lock}`);
      continue;
    }
    const token = /^[a-z]+(?:\.[A-Za-z_]\w*)+/.exec(site.site)?.[0];
    if (token === undefined || !path.frames.includes(token)) {
      problems.push(`${site.id}: ${path.id} has no frame for ${token ?? site.site}`);
    }
  }
  return problems;
}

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
  End?: string;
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
  Coverage:
    | {
        Reason?: string;
        Tx?: string;
        Path?: string;
        PID?: number;
        From?: string;
        [key: string]: unknown;
      }[]
    | null;
  /** An incomplete-observation gap's Candidates names its candidates; older readers write none. */
  Gaps:
    | { Reason?: string; Process?: string; From?: string; To?: string; Candidates?: string }[]
    | null;
  Acknowledgements?: number;
}

/**
 * CacheState is one cache-state-<label>.json, the shell's read at a boundary of the window
 * (before the measured boot, at the measured window's start, at a drive's load span's end and at
 * the measured window's end): the session that read it, whose transactions are the recipe's own,
 * PostgreSQL's start, shared_buffers' size, what pg_buffercache shows (the buffers in use, the run
 * database's buffers, the relations holding most of them, and each HNSW index of embeddings with
 * its size and buffers), and every index of embeddings with its block reads and hits so far
 * (pg_statio_user_indexes), beside the database's statistics reset.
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
    | {
        indexrelid: string;
        index: string;
        bytes: number;
        idx_blks_read: number;
        idx_blks_hit: number;
      }[]
    | null;
}

/** The boundaries of the window every run reads the cache's state at (st_cache_state). */
const CACHE_STATE_LABELS = ["cold-start", "measured-start", "measured-end"] as const;

/**
 * The label of the reads a drive takes at its load span's end (short-transactions.sh
 * st_load_span_reads): cache-state-load-span-end.json and statements-load-span-end.json. The arms
 * compare their share of embeddings_cosine's block accesses read from outside the buffer cache
 * and the embedding commit's time per block read from the measured window's start to them.
 */
const LOAD_SPAN_END = "load-span-end";

/**
 * How long after the load span's end its reads may begin: their connections and pg_buffercache's
 * walk of shared_buffers under the load take far less, and a span of at least MIN_DURATION_S then
 * differs between the arms by under 2 %.
 */
const LOAD_SPAN_READ_SLACK_US = 10_000_000;

/**
 * The index whose block reads production's cache pressure is measured on, how much larger than
 * shared_buffers a fixture's copy of it must be (production's: 47,028,830,208 bytes against
 * 18,247,319,552), and the share of its block accesses that production read from outside the
 * buffer cache over INFRA's first interval of index reads, the floor of a base run's load span
 * (dispatch://LINUX-2878/comment/e283bd88-2871-4d20-bdcc-4c45020da04e).
 */
const PRESSURE_INDEX = "embeddings_cosine";
const PRESSURE_INDEX_RATIO = 2.58;
const PRESSURE_READ_SHARE_FLOOR = 0.521;

export interface DatabaseIdentity {
  name: string;
  system_identifier: string;
  oid: string;
}

export interface MeaningCatalog {
  commit: string;
  binary_sha256: string;
  generator: string;
  /**
   * The meaning statement's configured bound in milliseconds, which the source-matched generator
   * must read from api's searchBounds at the tested commit (checked against
   * api.SearchStatementBound); the recipe takes it from the catalog, never from the server's source.
   */
  meaning_statement_bound_ms?: number;
  database: DatabaseIdentity;
  entries: {
    function: string;
    opened_by: string;
    query_id: string;
    text_sha256: string;
    text: string;
  }[];
}

interface MeaningCatalogReading {
  catalog: MeaningCatalog | null;
  file: string | null;
  sha256: string | null;
  reason: string | null;
}

interface MeaningAttribution {
  excluded: boolean;
  tie: "R3 stack" | "catalog query_id" | null;
  reason: string;
  caller: string | null;
  ended: "commit" | "rollback" | "unknown";
  path?: string;
  opening_proved: boolean;
  meaning_statement_proved: boolean;
  transaction_bound_ms: number | null;
  transaction_bound_source: string | null;
  statement_least_duration_ms: number | null;
  outside_statement_upper_bound_ms: number | null;
  outside_statement_limit_ms: number;
  statement_runs: {
    query_id: string;
    query_start_us: number;
    last_active_us: number;
    least_duration_ms: number;
    /** Accepted node-pause time inside the run's span, which its bound check allows beside it. */
    accepted_pause_ms: number;
    callers: string[];
    text_sha256s: string[];
  }[];
}

/**
 * DatabaseBlocks is pg_stat_database's block hits and reads of the run's database at one moment
 * (st_database_blocks), with how many other client backends were still connected to it, and, for
 * observation only, the sums over every row of pg_stat_database and pg_current_wal_lsn().
 */
interface DatabaseBlocks {
  blks_hit: number;
  blks_read: number;
  other_client_backends: number;
  cluster_blks_hit?: number | null;
  cluster_blks_read?: number | null;
  wal_lsn?: string | null;
  taken_us: number;
}

/** A WAL position (pg_lsn's text, two hex halves) as a byte offset, null where it is none. */
function walOffset(lsn: string | null | undefined): bigint | null {
  const match = /^([0-9A-Fa-f]{1,8})\/([0-9A-Fa-f]{1,8})$/.exec(lsn ?? "");
  return match === null ? null : (BigInt(`0x${match[1]}`) << 32n) + BigInt(`0x${match[2]}`);
}

/**
 * MeaningCatalogGeneration is what a drive records of its meaning catalog generator
 * (meaning-catalog-generation.json): whether it ran against the run's database before the
 * measured boot and, where it ran, its command and the command's sha256, its exit status and
 * times, the sha256 of the catalog file it left, and the database's block counts around it. A
 * drive given --meaning-catalog-test records that test binary and its sha256 too, ran or not (a
 * binary that lists no generator test runs nothing: ran false, with the reason).
 */
interface MeaningCatalogGeneration {
  ran: boolean;
  reason?: string;
  command?: string;
  command_sha256?: string;
  test_binary?: string;
  test_binary_sha256?: string;
  status?: number;
  started_us?: number;
  ended_us?: number;
  catalog_sha256?: string;
  blocks_before?: DatabaseBlocks | null;
  blocks_after?: DatabaseBlocks | null;
}

/** Run is run.json, which the shell half writes into each run directory. */
interface Run {
  server_commit: string;
  server_binary_sha256?: string;
  database_identity?: DatabaseIdentity;
  meaning_catalog?: string;
  meaning_catalog_generation?: MeaningCatalogGeneration;
  recipe_commit?: string;
  fixture?: string;
  fixture_fingerprint?: string;
  database?: string;
  r3_reader_sha256?: string;
  /** Logs given to R3 by source kind, and operator commands that started no observer. */
  r3_sources?: {
    sources: { serving: string[]; command: string[] };
    not_sources: { command: string[]; reason: "no R3 observer" };
  };
  boot1_start_us: number;
  /** The measured boot's start: the sampled window's start, and the cold phase's. */
  window_start_us: number;
  /** The cold phase's load, from the measured boot. */
  cold_load_start_us?: number;
  cold_load_end_us?: number;
  /** The measured window's load, after the cold phase: the start of the span the head decides on. */
  load_start_us: number;
  load_end_us: number;
  /**
   * A drive's load span: its end, load_start_us and the inputs' duration_s later, and when the
   * reads there (statements-load-span-end.json, cache-state-load-span-end.json) began.
   */
  load_span_end_us?: number;
  load_span_read_us?: number;
  /** A drive's lock-wait phase, after its load span; absent where the drive runs none. */
  lock_waits_start_us?: number;
  lock_waits_end_us?: number;
  tail_s: number;
  logs: { boot1: string; measured: string; stub: string };
  inputs: Inputs;
  /** A cold case's run (short-transactions.sh cold-case), absent from a drive's. */
  cold_case?: ColdCaseRecord;
}

/**
 * ColdCaseRecord is what short-transactions.sh cold-case records of its case in run.json: PostgreSQL
 * stopped under the measured load (cleanly for restart, with no shutdown checkpoint for failover),
 * every file of its data directory hinted out of the page cache, and PostgreSQL started again on the
 * same data directory while Dispatch kept running and reconnected. The times are microseconds
 * since the epoch; the files are the run directory's.
 */
interface ColdCaseRecord {
  case: "restart" | "failover";
  /** pg_ctl stop's mode: fast (a shutdown checkpoint) or immediate (none). */
  stop_mode: string;
  /** When pg_ctl stop was asked for: the run's sessions end from here. */
  stop_us: number;
  /** When pg_ctl stop returned: the old postmaster and every backend of it had exited. */
  stopped_us: number;
  /** pg_postmaster_start_time() of the new start: no transaction after the stop predates it. */
  postmaster_start_us: number;
  /**
   * When the new start began to accept connections, from its log (milliseconds), or the
   * postmaster's start where no such line was found: no client transaction begins before it.
   */
  ready_us?: number;
  /** Taken just before the read of statements-measured-start.json. */
  statements_start_us: number;
  /** When Dispatch's /healthz first answered db true after the start, or null where it never did. */
  reconnected_us: number | null;
  /**
   * When the stub embedder stopped answering (SIGSTOP, before the stop) and answered again (after
   * the baseline read): no embedding commit, which needs its vectors, can land in between.
   */
  embedder_paused_us?: number;
  embedder_resumed_us?: number;
  /** The no-row executions of the embedding commit's statement before the baseline read (0 or 1). */
  primed_calls?: number;
  /** The page-cache hint's record (short-transactions.ts page-cache). */
  residency: string;
  /** The new start's own log lines of the shutdown it found and the recovery it ran. */
  recovery: string;
  recovery_snapshot?: string;
  /**
   * A restart's admission record (RestartAdmission), absent from a run of a recipe whose restart
   * had no admission barrier.
   */
  restart_admission?: string;
  /** When the barrier let every client in: a failover's snapshot's, or a restart's admission's. */
  client_release_us?: number;
  setup_load_start_us?: number;
  setup_load_end_us?: number;
  validation_load_start_us?: number;
  validation_load_end_us?: number;
}

/** LoadSummary is the part of load/<phase>/summary.json the analysis reads. */
interface LoadSummary {
  load_start_us: number;
  load_end_us: number;
  setup_only?: boolean;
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
  queryStartUs: number | null;
  observedUs: number;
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
  activeStatements: Map<string, { queryId: string; queryStartUs: number; lastActiveUs: number }>;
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
    activeStatements: new Map(),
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
  if (
    row.state === "active" &&
    row.queryId !== "" &&
    row.queryId !== "0" &&
    row.queryStartUs !== null &&
    row.xactStartUs !== null &&
    row.queryStartUs >= row.xactStartUs &&
    row.queryStartUs <= row.observedUs
  ) {
    const key = `${row.queryId}:${row.queryStartUs}`;
    const run = activity.activeStatements.get(key);
    if (run === undefined)
      activity.activeStatements.set(key, {
        queryId: row.queryId,
        queryStartUs: row.queryStartUs,
        lastActiveUs: row.observedUs,
      });
    else run.lastActiveUs = Math.max(run.lastActiveUs, row.observedUs);
  }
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
 * Activity sightings bound a transaction even when no lock read places its identity.
 * The upper bound runs from the sample before its first sighting through the sample after
 * its first absence. Unknown ids combine indistinguishable same-xact_start activity and
 * have no observed lower bound: several transactions may share that start. They never join
 * R3 or supply a protected-read or moved-wait identity comparison.
 */
interface Transaction {
  key: string;
  activityBounds: PlacedIdentity["bounds"];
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
  maxObservedAgeUs?: number;
}

/** An activity row with no backend_start cannot be assigned even an activity-only lifetime. */
interface Unidentified {
  pid: number;
  backendType: string;
  backendStartUs: number | null;
  application: string;
  migration: boolean;
  vxid: string;
  atUs: number;
  /** The time of the sample before the row's, null for the first. */
  previousUs: number | null;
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
  /**
   * The virtualtransaction of each waiting request beside that of the same call's protected
   * writes, from the drive in which the waiting call succeeds (contentionVerdict).
   */
  contention: ContentionVerdict | null;
  /** The base's own bound on this wait, where the plan names one (Site.baseBound). */
  base_bound: BaseBound | null;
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
  node_pause_lifetime_upper_bound: (NodePause["hidden"][number] & { pause: string }) | null;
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
    /**
     * Its statements' cold-phase means in pg_stat_statements (statements-measured-start.json less
     * statements-cold-start.json).
     */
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

/** The longest node-pause gap allowed by Verification v20, in microseconds. */
const NODE_PAUSE_US = 500_000;

interface HiddenTransaction {
  key: string;
  pid: number;
  vxid: string;
  ageUs: number;
  observedAgeUs: number | null;
}

export interface NodePauseInput {
  windowStart: number;
  windowEnd: number;
  activity: Paced[];
  activityPid: number | null;
  unpaced: number;
  activityTimes: number[];
  hidden: Map<number, HiddenTransaction[]>;
  activityHeldOff: ({ ended_us: number } & Partial<HeldOff>)[];
  clock: ClockSamples | null;
  locks: ClockSamples | null;
  waits: WaitRecord[];
  /**
   * A cold case's deliberate outage: stop is its start, the earlier of stop_us and PostgreSQL's
   * own receipt of the stop, and ready its end, when the new start accepts clients again.
   */
  outage: { stop: number; ready: number } | null;
}

/** One sampler's consecutive answered queries, including the late wake that ends the gap. */
interface PacedGap {
  index: number;
  start: number;
  end: number;
  us: number;
  lateStart: number;
  woke: number;
  sent: number;
}

function pacedGaps(samples: Paced[]): PacedGap[] {
  return samples.slice(1).map((sample, index) => {
    const start = samples[index]?.[3] ?? sample[3];
    return {
      index: index + 1,
      start,
      end: sample[3],
      us: sample[3] - start,
      lateStart: Math.max(sample[0], start),
      woke: sample[1],
      sent: sample[2],
    };
  });
}

interface PauseSampler {
  name: string;
  samples: Paced[];
  gaps: PacedGap[];
  site?: string;
  final?: boolean;
}

interface NodePause {
  started: string;
  ended: string;
  /** The common late-wake interval in microseconds, the accepted pause's own time. */
  started_us: number;
  ended_us: number;
  common_late_wake_ms: number;
  activity_gap_ms: number;
  clock_gap_ms: number;
  samplers: {
    name: string;
    gap_ms: number;
    from: string;
    to: string;
    late_from: string;
    proof: "late wake" | "query in flight";
    sent: string;
    answered: string;
    woke: string;
  }[];
  held_off: {
    activity: Partial<HeldOff> | null;
    clock: Partial<HeldOff> | null;
  };
  hidden: {
    key: string;
    pid: number;
    vxid: string;
    observed_age_last_seen_ms: number | null;
    age_upper_bound_last_seen_ms: number;
    lifetime_upper_bound_ms: number;
  }[];
}

interface NodePauseJudgement {
  rule: string;
  clock_sampler: {
    first: string | null;
    last: string | null;
    samples: number;
    errors: number;
  } | null;
  lock_sampler: {
    samples: number;
    errors: number;
    max_gap_ms: number;
    drives: { site: string; final: boolean; max_gap_ms: number | null }[];
  } | null;
  node_pauses: NodePause[];
  drives_again: { site: string; pause: string; final: boolean }[];
  failures: string[];
}

/**
 * Verification v20: one gap from every running sampler, each at most 500 ms. At least two
 * end in late wakes, measured from max(due, previous answer), sharing a common interval
 * inside every gap. Each other sampler proves that interval by a late wake or by a query
 * sent strictly before it and answered strictly after it. No gap exceeds it by over 100 ms.
 * Activity and clock coverage spans the run; lock-reader coverage spans each drive.
 * All three processes participate in pause proof throughout. Every attempt remains evidence.
 */
function judgeNodePauses(input: NodePauseInput): NodePauseJudgement {
  const failures: string[] = [];
  const samplers: PauseSampler[] = [];
  const add = (name: string, samples: Paced[], site?: string, final?: boolean) => {
    if (
      samples.length < 2 ||
      samples.some(
        (sample, index) =>
          sample.length !== 4 ||
          !sample.every(Number.isFinite) ||
          sample[1] > sample[2] ||
          sample[2] > sample[3] ||
          (index > 0 && sample[3] < (samples[index - 1]?.[3] ?? 0))
      )
    ) {
      failures.push(`${name}: missing or invalid due/woke/sent/answered records`);
    }
    samplers.push({ name, samples, gaps: pacedGaps(samples), site, final });
  };
  add("activity sampler", input.activity);
  if (input.unpaced > 0)
    failures.push(
      `the activity sampler has ${input.unpaced} samples without due/woke/sent/answered records`
    );
  const clock = input.clock;
  if (clock === null) {
    failures.push("one sampler: the run holds no clock sampler's record (clock-samples.ndjson.gz)");
  } else {
    add("clock sampler", clock.samples);
    if (input.activityPid === null || clock.pid === null || clock.pid === input.activityPid)
      failures.push("the activity and clock samplers do not identify two separate processes");
    const first = clock.samples[0]?.[3];
    const last = clock.samples.at(-1)?.[3];
    if (
      first === undefined ||
      last === undefined ||
      first > input.windowStart ||
      last < input.windowEnd
    )
      failures.push("the clock sampler did not sample the whole window");
    if (!clock.ended) failures.push("the clock sampler has no final counts (truncated record)");
    if (clock.errors !== clock.failures.length)
      failures.push("the clock sampler's error total does not match its individual failed queries");
    // A failed query is excused by its own times: woke, sent and answered in order, and its answer
    // and record time inside the outage. Its due time bounds nothing here: the sampler's sleep can
    // wake tens of microseconds before it, which a successful sample's check allows too.
    const outside = clock.failures.filter(
      (failed) =>
        !Array.isArray(failed.paced) ||
        failed.paced.length !== 4 ||
        !failed.paced.every(Number.isFinite) ||
        !Number.isFinite(failed.t_us) ||
        failed.paced[1] > failed.paced[2] ||
        failed.paced[2] > failed.paced[3] ||
        input.outage === null ||
        failed.paced[3] < input.outage.stop ||
        failed.paced[3] > input.outage.ready ||
        failed.t_us < input.outage.stop ||
        failed.t_us > input.outage.ready
    );
    if (outside.length > 0)
      failures.push(
        `the clock sampler failed ${outside.length} times outside the deliberate PostgreSQL outage: ${outside.map((failed) => (Number.isFinite(failed.t_us) ? isoOf(failed.t_us) : "unknown time")).join(", ")}`
      );
  }
  const locks = input.locks;
  if (locks === null) {
    failures.push("the run holds no lock sampler's record (lock-samples.ndjson.gz)");
  } else {
    add("lock sampler", locks.samples);
    if (locks.pid === null || locks.pid === input.activityPid || locks.pid === clock?.pid)
      failures.push("the lock sampler does not identify a third separate process");
    if (!locks.ended) failures.push("the lock sampler has no final counts (truncated record)");
    if (locks.errors !== locks.failures.length)
      failures.push("the lock sampler's error total does not match its individual failed queries");
  }
  const lockWindows: { from: number; to: number; site: string; final: boolean }[] = [];
  for (const record of input.waits) {
    for (const [n, attempt] of [...(record.paused_attempts ?? []), record].entries()) {
      const final = n === (record.paused_attempts?.length ?? 0);
      for (const drive of [
        attempt,
        ...(attempt.contention_drive === null ? [] : [attempt.contention_drive]),
      ]) {
        const from = drive.contention?.reads?.[0]?.[3];
        const to = drive.contention?.reads?.at(-1)?.[3];
        if (from === undefined || to === undefined) continue;
        lockWindows.push({ from, to, site: drive.id, final });
        if (
          locks !== null &&
          ((locks.samples[0]?.[3] ?? Number.POSITIVE_INFINITY) > from ||
            (locks.samples.at(-1)?.[3] ?? 0) < to)
        )
          failures.push(`moved wait ${drive.id}: the lock sampler did not cover its whole drive`);
        if (locks?.failures.some((failed) => failed.paced?.[3] >= from && failed.paced[3] <= to))
          failures.push(`moved wait ${drive.id}: the lock sampler failed during its drive`);
      }
      for (const drive of [
        attempt,
        ...(attempt.contention_drive === null ? [] : [attempt.contention_drive]),
      ])
        add(
          `${drive.id} ${n} ${drive.mode} contention sampler`,
          drive.contention?.reads ?? [],
          drive.id,
          final
        );
    }
  }
  const overlaps = (a: number, b: number, c: number, d: number) => a < d && c < b;
  const inWindow = (gap: PacedGap) =>
    overlaps(gap.start, gap.end, input.windowStart, input.windowEnd);
  const wide = samplers.flatMap((sampler) =>
    sampler.gaps
      .filter(
        (gap) =>
          gap.us > MAX_GAP_US &&
          inWindow(gap) &&
          (sampler.name !== "lock sampler" ||
            lockWindows.some((span) => overlaps(gap.start, gap.end, span.from, span.to)))
      )
      .map((gap) => ({ sampler, gap }))
  );
  const explained = new Set<PacedGap>();
  // The deliberate PostgreSQL outage is not a node pause. The stop and recovery checks already
  // bound it; still judge the unsampled time on either side of that outage.
  for (const { sampler, gap } of wide) {
    if (
      input.outage !== null &&
      overlaps(gap.start, gap.end, input.outage.stop, input.outage.ready)
    ) {
      if (input.outage.stop - gap.start > MAX_GAP_US || gap.end - input.outage.ready > MAX_GAP_US)
        failures.push(
          `${sampler.name}: coverage gap exceeds 100 ms beside the deliberate PostgreSQL outage`
        );
      explained.add(gap);
    }
  }
  const pauses: NodePause[] = [];
  const drivesAgain: NodePauseJudgement["drives_again"] = [];
  for (const seed of wide) {
    if (explained.has(seed.gap)) continue;
    // Only gaps intersecting this seed can contain the common interval. Binary search keeps
    // a long run's ordinary 50 ms reads out of each candidate's search.
    const candidates = samplers.map((sampler) => {
      let low = 0;
      let high = sampler.gaps.length;
      while (low < high) {
        const mid = (low + high) >>> 1;
        if ((sampler.gaps[mid]?.end ?? 0) <= seed.gap.start) low = mid + 1;
        else high = mid;
      }
      const gaps: PacedGap[] = [];
      for (let n = low; n < sampler.gaps.length; n++) {
        const gap = sampler.gaps[n];
        if (gap === undefined || gap.start >= seed.gap.end) break;
        if (gap.us <= NODE_PAUSE_US) gaps.push(gap);
      }
      return { sampler, gaps };
    });
    const late = candidates.flatMap(({ gaps }) => gaps.filter((gap) => gap.woke > gap.lateStart));
    const starts = [...new Set(late.map((gap) => gap.lateStart))];
    const ends = [...new Set(late.map((gap) => gap.woke))];
    let accepted:
      | {
          from: number;
          to: number;
          members: {
            sampler: PauseSampler;
            gap: PacedGap;
            proof: "late wake" | "query in flight";
          }[];
        }
      | undefined;
    for (const from of starts) {
      for (const to of ends) {
        if (
          to <= from ||
          from < seed.gap.start ||
          to > seed.gap.end ||
          seed.gap.us - (to - from) > MAX_GAP_US
        )
          continue;
        const members: NonNullable<typeof accepted>["members"] = [];
        for (const { sampler, gaps } of candidates) {
          if (
            sampler.site !== undefined &&
            !overlaps(sampler.samples[0]?.[3] ?? 0, sampler.samples.at(-1)?.[3] ?? 0, from, to)
          )
            continue;
          const compatible = gaps.filter(
            (gap) => gap.start <= from && gap.end >= to && gap.us - (to - from) <= MAX_GAP_US
          );
          const lateGap = compatible.find((gap) => gap.lateStart <= from && gap.woke >= to);
          const flight = compatible.find((gap) => gap.sent < from && gap.end > to);
          const gap = lateGap ?? flight;
          if (gap === undefined) {
            members.length = 0;
            break;
          }
          members.push({
            sampler,
            gap,
            proof: lateGap === undefined ? "query in flight" : "late wake",
          });
        }
        if (
          clock === null ||
          locks === null ||
          members.filter((member) => member.proof === "late wake").length < 2
        )
          continue;
        if (accepted === undefined || to - from > accepted.to - accepted.from)
          accepted = { from, to, members };
      }
    }
    if (accepted === undefined) continue;
    const { from, to, members } = accepted;
    const activity = members.find(({ sampler }) => sampler.name === "activity sampler")?.gap;
    const clockGap = members.find(({ sampler }) => sampler.name === "clock sampler")?.gap;
    if (activity === undefined || clockGap === undefined || clock === null) continue;
    const readings = {
      activity:
        input.activityHeldOff.find(
          (held) => held.ended_us === input.activityTimes[activity.index]
        ) ?? null,
      clock: clock.heldOff.find((held) => held.answered_us === clockGap.end) ?? null,
    };
    const required = [
      "steal_ms",
      "throttled_ms",
      "cpu_stall_ms",
      "memory_stall_ms",
      "io_stall_ms",
    ] as const;
    if (
      Object.values(readings).some(
        (held) =>
          held === null ||
          required.some(
            (field) =>
              typeof held[field] !== "number" ||
              !Number.isFinite(held[field]) ||
              (held[field] as number) < 0
          )
      )
    ) {
      failures.push(
        `node pause ending at ${isoOf(to)} lacks CPU steal, throttling or pressure readings`
      );
      continue;
    }
    for (const { gap } of members) explained.add(gap);
    const before = input.activity[activity.index - 1];
    const hidden = (input.hidden.get(activity.end) ?? []).map(
      ({ key, pid, vxid, ageUs, observedAgeUs }) => ({
        key,
        pid,
        vxid,
        observed_age_last_seen_ms: observedAgeUs === null ? null : observedAgeUs / 1000,
        age_upper_bound_last_seen_ms: ageUs / 1000,
        lifetime_upper_bound_ms: (ageUs + activity.end - (before?.[2] ?? activity.start)) / 1000,
      })
    );
    pauses.push({
      started: isoOf(from),
      ended: isoOf(to),
      started_us: from,
      ended_us: to,
      common_late_wake_ms: (to - from) / 1000,
      activity_gap_ms: activity.us / 1000,
      clock_gap_ms: clockGap.us / 1000,
      samplers: members.map(({ sampler, gap, proof }) => ({
        name: sampler.name,
        gap_ms: gap.us / 1000,
        from: isoOf(gap.start),
        to: isoOf(gap.end),
        late_from: isoOf(gap.lateStart),
        proof,
        sent: isoOf(gap.sent),
        answered: isoOf(gap.end),
        woke: isoOf(gap.woke),
      })),
      held_off: readings,
      hidden,
    });
    for (const { sampler } of members) {
      if (sampler.site === undefined) continue;
      drivesAgain.push({ site: sampler.site, pause: isoOf(to), final: sampler.final === true });
      if (sampler.final)
        failures.push(
          `moved wait ${sampler.site}: its sampling window holds the node pause ending at ${isoOf(to)}, so it is driven again and does not pass on this run`
        );
    }
  }
  for (const { sampler, gap } of wide) {
    if (!explained.has(gap))
      failures.push(
        `${sampler.name}: coverage gap ${gap.us / 1000} ms ending at ${isoOf(gap.end)} is not a node pause proved by every sampler under Verification v20`
      );
    if (sampler.name === "lock sampler") {
      for (const span of lockWindows.filter((span) =>
        overlaps(gap.start, gap.end, span.from, span.to)
      )) {
        drivesAgain.push({ site: span.site, pause: isoOf(gap.end), final: span.final });
        if (span.final)
          failures.push(
            `moved wait ${span.site}: its lock sampler has a coverage gap, so it is driven again and does not pass on this run`
          );
      }
    }
  }
  const lockGaps = samplers.find((sampler) => sampler.name === "lock sampler")?.gaps ?? [];
  return {
    rule: "Verification v20: consecutive answers at most 100 ms apart, except one gap from every sampler, each at most 500 ms, in which at least two samplers end their gap with a sample that woke late, those late wakes (each from the later of the time its sample was due and the time the sampler's previous query was answered, to the time it woke) share one common interval that lies inside every one of the gaps, each other sampler ends its gap either with such a late wake or with a query that it sent before that common interval begins and that was answered after it ends, and no gap is longer than that common interval by more than 100 ms; lifetime upper bounds are not observed ages; a drive whose window holds a pause never passes on that attempt",
    clock_sampler:
      clock === null
        ? null
        : {
            first: clock.samples[0] === undefined ? null : isoOf(clock.samples[0][3]),
            last: clock.samples.at(-1) === undefined ? null : isoOf(clock.samples.at(-1)?.[3] ?? 0),
            samples: clock.samples.length,
            errors: clock.errors,
          },
    lock_sampler:
      locks === null
        ? null
        : {
            samples: locks.samples.length,
            errors: locks.errors,
            max_gap_ms: lockGaps.reduce((max, gap) => Math.max(max, gap.us / 1000), 0),
            drives: lockWindows.map((span) => {
              const gaps = lockGaps.filter((gap) =>
                overlaps(gap.start, gap.end, span.from, span.to)
              );
              return {
                site: span.site,
                final: span.final,
                max_gap_ms:
                  gaps.length === 0 ? null : Math.max(...gaps.map((gap) => gap.us / 1000)),
              };
            }),
          },
    node_pauses: pauses,
    drives_again: drivesAgain,
    failures,
  };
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
 * StatementsRead is one read of pg_stat_statements a drive wrote (short-transactions.sh
 * st_statements): its rows, or null where the file is missing, and its record of the extension's
 * own state (StatementsState), the file beside it, or undefined where that file is missing or holds
 * no JSON.
 */
interface StatementsRead {
  rows: StatementRow[] | null;
  state: unknown;
  /** A recorded moment certainly before this read, used only when its own read_us is absent. */
  startBound?: { us: number; source: string };
}

/**
 * readStatementsRead reads `file` of the run directory and the record of pg_stat_statements' own
 * state beside it, named as st_statements names it: `file` less .json, then -info.json.
 */
function readStatementsRead(dir: string, file: string, coldLoadEnd?: number): StatementsRead {
  const state = readIfPresent(`${dir}/${file.replace(/\.json$/, "-info.json")}`);
  return {
    rows: readStatements(`${dir}/${file}`),
    state: state === undefined ? undefined : parseJSON(state),
    ...(file === "statements-measured-start.json" && coldLoadEnd !== undefined
      ? { startBound: { us: coldLoadEnd, source: "run.json cold_load_end_us" } }
      : {}),
  };
}

/**
 * statementDelta is what the statements of `after` did since `before`: each count and time less
 * the earlier snapshot's, for the statements that ran between the two (a statement is counted
 * when it ends, so one that ran across a snapshot belongs to the span it ended in). The maximum
 * is the later snapshot's, which no difference gives. An entry is pg_stat_statements' own key
 * (queryid, userid, dbid, toplevel), since one queryid can stand at the top level and nested and
 * the earlier read carries the first boot's entries. An entry whose stats_since moved was
 * deallocated and made again after the earlier read, so all its counts are the span's.
 */
function statementDelta(after: StatementRow[], before: StatementRow[]): StatementRow[] {
  const identity = (row: StatementRow) =>
    `${row.queryid}\u0000${row.userid ?? ""}\u0000${row.dbid ?? ""}\u0000${row.toplevel ?? ""}`;
  const earlier = new Map(before.map((row) => [identity(row), row]));
  const less = (a: number | undefined, b: number | undefined) =>
    a === undefined ? undefined : a - (b ?? 0);
  return after
    .map((row) => {
      const found = earlier.get(identity(row));
      const was = found?.stats_since === row.stats_since ? found : undefined;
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
 * StatementsState is a drive's record of pg_stat_statements' own state at one read, written
 * beside the read (short-transactions.sh st_statements): pg_stat_statements.max and .save,
 * pg_stat_statements_info's count of deallocations (entries evicted to make room for others),
 * its stats_reset, the postmaster's start and the read's own time (those three in epoch microseconds).
 */
interface StatementsState {
  pg_stat_statements_max: number;
  pg_stat_statements_save: boolean;
  dealloc: number;
  stats_reset_us: number;
  postmaster_start_us: number;
  /** When this read ran, in microseconds since the epoch; older records may lack it. */
  read_us?: number;
}

/** statementsState takes a read's record of pg_stat_statements' own state, or names the field it lacks. */
function statementsState(value: unknown): StatementsState | string {
  const record =
    value !== null && typeof value === "object" ? (value as Record<string, unknown>) : {};
  const count = (name: string) => {
    const field = record[name];
    return typeof field === "number" && Number.isFinite(field) && field >= 0 ? field : undefined;
  };
  const state = {
    pg_stat_statements_max: count("pg_stat_statements_max"),
    pg_stat_statements_save:
      typeof record.pg_stat_statements_save === "boolean"
        ? record.pg_stat_statements_save
        : undefined,
    dealloc: count("dealloc"),
    stats_reset_us: count("stats_reset_us"),
    postmaster_start_us: count("postmaster_start_us"),
    ...(count("read_us") === undefined ? {} : { read_us: count("read_us") }),
  };
  const lacking = Object.entries(state).find(([, field]) => field === undefined);
  return lacking === undefined ? (state as StatementsState) : lacking[0];
}

/**
 * StatementPair is what one statement did between two reads, and whether the two count as a
 * pair: each entry (queryid, userid, dbid, toplevel) of either read is in both with the same
 * stats_since, so neither a reset nor an eviction fell between them; no counter of the second
 * read is below the first's; and shared_blks_read rose. An entry lacking a field is no part of a
 * pair. A drive's absent start entry may stand for zero counters only under Verification v21:
 * the end entry's stats_since precedes the recorded start read, and both reads record the same
 * dealloc, stats_reset and postmaster start. pg_stat_statements hides an entry with no plan and no
 * execute call. The admitted identity, stats_since and zero counters are reported in
 * hidden_start_entry. Otherwise both reads must show the entry. Every drive pair also needs the
 * extension-state records; production's pair has none and never admits a hidden start entry.
 * Time per block read, elapsed time, I/O time and blocks are reported apart, per row and per call.
 */
interface StatementPair {
  valid: boolean;
  problems: string[];
  entries: string[];
  extension_state: { before: StatementsState | null; after: StatementsState | null } | null;
  hidden_start_entry: {
    rule: "Verification v21";
    start_read_us: number;
    start_read_source: string;
    dealloc: number;
    stats_reset_us: number;
    postmaster_start_us: number;
    /** The end entries' identities and stats_since, with every start counter zero. */
    entries: StatementRead[];
  } | null;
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
  where: { before: string; after: string },
  states?: { before: unknown; after: unknown; startBound?: StatementsRead["startBound"] }
): StatementPair {
  const problems: string[] = [];
  const hiddenCandidate = before?.length === 0 && states !== undefined;
  const entriesOf = (rows: Record<string, unknown>[] | null, at: string, hidden = false) => {
    const entries = new Map<string, StatementRead>();
    if (rows === null) {
      problems.push(`there is no read at ${at}`);
      return entries;
    }
    if (rows.length === 0 && !hidden)
      problems.push(`the read at ${at} holds no entry of the statement`);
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
  const first = entriesOf(before, where.before, hiddenCandidate);
  const second = entriesOf(after, where.after);
  // Keep state problems after entry/counter problems, as for pairs with visible start entries.
  const stateProblems: string[] = [];
  let extension: StatementPair["extension_state"] = null;
  if (states !== undefined) {
    const stateOf = (value: unknown, at: string) => {
      if (value === undefined) {
        stateProblems.push(`the read at ${at} carries no record of pg_stat_statements' own state`);
        return null;
      }
      const state = statementsState(value);
      if (typeof state !== "string") return state;
      stateProblems.push(`the record of pg_stat_statements' own state at ${at} lacks ${state}`);
      return null;
    };
    extension = {
      before: stateOf(states.before, where.before),
      after: stateOf(states.after, where.after),
    };
    const { before: was, after: now } = extension;
    const when = (micros: number) => `${isoOf(micros)} (${micros} us)`;
    const between = `between ${where.before} and ${where.after}`;
    if (was !== null && now !== null) {
      if (was.dealloc !== now.dealloc) {
        stateProblems.push(
          `pg_stat_statements evicted entries ${between}: its dealloc count went from ${was.dealloc} to ${now.dealloc}`
        );
      }
      if (was.stats_reset_us !== now.stats_reset_us) {
        stateProblems.push(
          `pg_stat_statements was reset ${between}: its stats_reset went from ${when(was.stats_reset_us)} to ${when(now.stats_reset_us)}`
        );
      }
      if (was.postmaster_start_us !== now.postmaster_start_us) {
        stateProblems.push(
          `PostgreSQL restarted ${between}: its postmaster start went from ${when(was.postmaster_start_us)} to ${when(now.postmaster_start_us)}`
        );
      }
    }
  }
  let hiddenStart: StatementPair["hidden_start_entry"] = null;
  if (hiddenCandidate && second.size > 0 && stateProblems.length === 0) {
    const readUs = member(states?.before, "read_us");
    const startRead = readUs === undefined ? states?.startBound?.us : readUs;
    const source = readUs === undefined ? states?.startBound?.source : "info.read_us";
    if (typeof startRead !== "number" || !Number.isSafeInteger(startRead) || startRead <= 0) {
      problems.push(
        `the read at ${where.before} has no recorded read_us or earlier bound, so its absent entry cannot stand for zero counters`
      );
    } else {
      for (const [key, entry] of second) {
        // PostgreSQL writes timestamptz as "date time+HH"; RFC 3339 uses "dateTtime+HH:MM".
        const since = rfc3339Micros(
          entry.stats_since.replace(" ", "T").replace(/([+-]\d{2})$/, "$1:00")
        );
        if (!Number.isFinite(since) || since >= startRead) {
          problems.push(
            `entry ${key}'s stats_since ${entry.stats_since} is not earlier than the read at ${where.before} (${startRead} us), so its absent entry cannot stand for zero counters`
          );
        }
      }
      if (problems.length === 0 && stateProblems.length === 0 && extension?.before != null) {
        for (const [key, entry] of second) {
          const zero = { ...entry };
          for (const counter of STATEMENT_COUNTERS) zero[counter] = 0;
          first.set(key, zero);
        }
        hiddenStart = {
          rule: "Verification v21",
          start_read_us: startRead,
          dealloc: extension.before.dealloc,
          stats_reset_us: extension.before.stats_reset_us,
          start_read_source: source ?? "info.read_us",
          postmaster_start_us: extension.before.postmaster_start_us,
          entries: [...first.values()],
        };
      }
    }
  }
  const sums = {
    calls: 0,
    rows: 0,
    total_exec_time: 0,
    shared_blks_hit: 0,
    shared_blks_read: 0,
    shared_blk_read_time: 0,
  };
  for (const key of new Set([...first.keys(), ...second.keys()])) {
    const was = first.get(key);
    const now = second.get(key);
    if (was === undefined || now === undefined) {
      if (!hiddenCandidate || now === undefined)
        problems.push(
          `entry ${key} is not in the read at ${was === undefined ? where.before : where.after}`
        );
      continue;
    }
    if (was.stats_since !== now.stats_since) {
      problems.push(
        `entry ${key}'s stats_since changed from ${was.stats_since} to ${now.stats_since}`
      );
    }
    for (const counter of STATEMENT_COUNTERS) {
      if (now[counter] < was[counter]) {
        problems.push(`entry ${key}'s ${counter} fell from ${was[counter]} to ${now[counter]}`);
      }
      sums[counter] += now[counter] - was[counter];
    }
  }
  problems.push(...stateProblems);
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
    extension_state: extension,
    hidden_start_entry: valid ? hiddenStart : null,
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
 * The regular embedding-commit statement: its path's first pattern. The owed-issue atomic
 * text/hash/vector variant is protected by the second R1 pattern and reported among that path's
 * statements, not mixed into the comparison with production's same statement.
 */
const EMBEDDING_COMMIT_STATEMENT = PATHS.find((path) => path.id === "embedding-commit")
  ?.patterns[0];

/** The regular embedding-commit statement's snapshot rows, compared with production's. */
function embeddingCommitRows(rows: StatementRow[] | null): StatementRow[] | null {
  if (rows === null) return null;
  return rows.filter((row) => EMBEDDING_COMMIT_STATEMENT?.test(row.query) === true);
}

/**
 * The top-level entries of embeddingCommitRows: Dispatch's commits. A nested entry is a statement
 * another ran inside its own, such as the `prepare ... as update embeddings ...` the cold case's
 * priming plans under EXPLAIN, which counts no commit.
 */
function topLevelCommitRows(rows: StatementRow[] | null): StatementRow[] | null {
  return embeddingCommitRows(rows)?.filter((row) => row.toplevel !== false) ?? null;
}

/** The embedding commit's entries of one snapshot as reads statementPair takes. */
function embeddingCommitReads(rows: StatementRow[] | null): Record<string, unknown>[] | null {
  return embeddingCommitRows(rows)?.map((row) => ({ ...row })) ?? null;
}

/**
 * embeddingCommitPair is statementPair over the embedding commit's entries of two of a drive's
 * reads, with both reads' records of pg_stat_statements' own state.
 */
function embeddingCommitPair(
  before: StatementsRead,
  after: StatementsRead,
  where: { before: string; after: string }
): StatementPair {
  return statementPair(embeddingCommitReads(before.rows), embeddingCommitReads(after.rows), where, {
    before: before.state,
    after: after.state,
    startBound: before.startBound,
  });
}

/**
 * Publish the embedding commit's block-read figures once the window's counters exist, without
 * waiting for sampler settling, R3 or full analysis. Reuse the analysis' identity/reset/delta
 * checks and its checks of pg_stat_statements' own state, never an alternate pair calculation.
 * This is observation only.
 */
async function runWindowSummary(flags: Flags): Promise<number> {
  refuseUnknown(flags, ["--run", "--out", "--after"]);
  const dir = required(flags, "--run");
  const out = required(flags, "--out");
  const after = optional(flags, "--after");
  if (after !== undefined && after !== "tail") throw new InputError("--after takes tail");
  const end = after === "tail" ? "statements.json" : "statements-measured-end.json";
  const runText = readIfPresent(`${dir}/run.json`);
  const coldLoadEnd =
    runText === undefined ? undefined : member(parseJSON(runText), "cold_load_end_us");
  const pair = embeddingCommitPair(
    readStatementsRead(
      dir,
      "statements-measured-start.json",
      typeof coldLoadEnd === "number" ? coldLoadEnd : undefined
    ),
    readStatementsRead(dir, end),
    { before: "statements-measured-start.json", after: end }
  );
  writeFileSync(
    out,
    canonical({
      schema: "short-transactions/window-summary/v1",
      observation_only: true,
      embedding_commit: pair,
    })
  );
  return pair.valid ? 0 : 1;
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
        member !== null &&
        typeof member === "object" &&
        !Array.isArray(member) &&
        "queryid" in member
    )
    .sort((a, b) => String(a.at ?? "").localeCompare(String(b.at ?? "")));
  const [before, after] = reads;
  if (reads.length !== 2 || before === undefined || after === undefined) {
    throw new InputError(
      `--production-io ${path} holds ${reads.length} reads of a statement, not the pair of 2`
    );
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
 * The span starts at the measured window's start and ends at the read endLabel names: the
 * measured window's end, or a drive's load span's end.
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

function indexShare(
  start: CacheState | undefined,
  end: CacheState | undefined,
  index: string,
  endLabel: "measured-end" | typeof LOAD_SPAN_END
): IndexShare {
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
      typeof entry.indexrelid !== "string" ||
      entry.indexrelid === "" ||
      !Number.isFinite(entry.idx_blks_read) ||
      entry.idx_blks_read < 0 ||
      !Number.isFinite(entry.idx_blks_hit) ||
      entry.idx_blks_hit < 0
    ) {
      problems.push(`cache-state-${label}.json holds invalid block counts or identity of ${index}`);
    }
    return entry;
  };
  const was = entryOf(start, "measured-start");
  const now = entryOf(end, endLabel);
  if (was !== undefined && now !== undefined) {
    if (was.indexrelid !== now.indexrelid)
      problems.push(`${index} is another index at the end (${was.indexrelid}, ${now.indexrelid})`);
    if ((start?.database_stats_reset ?? null) !== (end?.database_stats_reset ?? null)) {
      problems.push("the database's statistics were reset between the two reads");
    }
    if (now.idx_blks_read < was.idx_blks_read || now.idx_blks_hit < was.idx_blks_hit) {
      problems.push(`${index}'s block counts fell between the two reads`);
    }
  }
  const read = was === undefined || now === undefined ? 0 : now.idx_blks_read - was.idx_blks_read;
  const hit = was === undefined || now === undefined ? 0 : now.idx_blks_hit - was.idx_blks_hit;
  if (problems.length === 0 && read + hit <= 0)
    problems.push(`no block of ${index} was accessed between the two reads`);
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
 * The lane of the load each record of it belongs to: a resync is its edit's, an upload's read its
 * upload's.
 */
const REQUEST_LANE: Partial<Record<RequestRecord["kind"], Kind>> = {
  edit: "edit",
  upload: "upload",
  search: "search",
  coverage: "coverage",
  inbox: "inbox",
  "inbox-read": "inbox-read",
  "inbox-dismiss": "inbox-dismiss",
  resync: "edit",
  "upload-read": "upload",
};

/**
 * RequestSlot is one request of the load's schedule as its records (requests.ndjson.gz) show it:
 * its lane, when the schedule put it, and when the load began sending it, its first record's
 * sent_us (an upload's read, or an edit's own request before any resync).
 */
interface RequestSlot {
  lane: Kind;
  scheduledUs: number;
  sentUs: number;
}

/** readRequestSlots reads a load's records into its slots, by lane and index, or null where none is. */
async function readRequestSlots(path: string): Promise<RequestSlot[] | null> {
  if (!existsSync(path)) return null;
  const slots = new Map<string, RequestSlot>();
  for await (const line of gzipLines(path)) {
    const record = parseJSON(line) as Partial<RequestRecord> | null;
    const lane = record?.kind === undefined ? undefined : REQUEST_LANE[record.kind];
    if (
      record === null ||
      lane === undefined ||
      typeof record.index !== "number" ||
      typeof record.scheduled_us !== "number" ||
      typeof record.sent_us !== "number"
    )
      continue;
    const key = `${lane}:${record.index}`;
    const known = slots.get(key);
    if (known === undefined || record.sent_us < known.sentUs)
      slots.set(key, { lane, scheduledUs: record.scheduled_us, sentUs: record.sent_us });
  }
  return [...slots.values()];
}

/**
 * RequestSpan is what the load's request schedule shows of one span of the measured window, for
 * each kind with a rate: the requests the recipe's rate puts there from the load's start
 * (planned), those the load's records schedule there (scheduled) and those it began to send there
 * (sent), with the rate it sent at over the span's length beside the recipe's.
 */
interface RequestSpan {
  from: string;
  to: string;
  length_s: number;
  kinds: Record<
    string,
    { recipe_rate: number; planned: number; scheduled: number; sent: number; rate_per_s: number }
  >;
}

/** requestSpan is RequestSpan over [fromUs, toUs) of a load that started at startUs. */
function requestSpan(
  slots: RequestSlot[],
  rates: Record<Kind, number>,
  startUs: number,
  fromUs: number,
  toUs: number
): RequestSpan {
  const lengthS = Math.max(0, toUs - fromUs) / 1e6;
  const kinds: RequestSpan["kinds"] = {};
  for (const kind of KINDS) {
    const rate = rates[kind];
    if (!(rate > 0)) continue;
    // The load schedules a kind's index-th request index / rate s after its start (runLoad), so
    // this many of them fall before a moment.
    const intervalUs = 1e6 / rate;
    const plannedBefore = (us: number) => Math.max(0, Math.ceil((us - startUs) / intervalUs));
    const mine = slots.filter((slot) => slot.lane === kind);
    const sent = mine.filter((slot) => slot.sentUs >= fromUs && slot.sentUs < toUs).length;
    kinds[kind] = {
      recipe_rate: rate,
      planned: Math.max(0, plannedBefore(toUs) - plannedBefore(fromUs)),
      scheduled: mine.filter((slot) => slot.scheduledUs >= fromUs && slot.scheduledUs < toUs)
        .length,
      sent,
      rate_per_s: lengthS > 0 ? sent / lengthS : 0,
    };
  }
  return { from: isoOf(fromUs), to: isoOf(toUs), length_s: lengthS, kinds };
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

/**
 * ServerStop is what PostgreSQL's own log of the stopped server says of a cold case's stop: when
 * its postmaster received the stop request, and when it ended each backend it terminated for it.
 */
interface ServerStop {
  /** The receipt's time, to its line's millisecond; null where the log holds no receipt. */
  receivedUs: number | null;
  /** Each pid the log ends between the receipt and stopped_us, at its earliest such line. */
  terminated: Map<number, number>;
}

/**
 * readServerStop reads, from PostgreSQL's log of the stopped server (logs/postgresql-before.log),
 * the last `LOG:  received (smart|fast|immediate) shutdown request` line after fromUs and at or
 * before stoppedUs, and the `FATAL:  terminating connection due to administrator command` (a smart
 * or fast stop) or `... due to immediate shutdown command` line of each backend the server ended
 * between that receipt and stoppedUs. Each time is the line's own (postgres-start's prefix,
 * `%m [%p] ...`), to the millisecond in UTC. A missing log, or one with no receipt there, names
 * no receipt and no ended backend.
 */
async function readServerStop(
  path: string,
  fromUs: number,
  stoppedUs: number
): Promise<ServerStop> {
  const stop: ServerStop = { receivedUs: null, terminated: new Map() };
  if (!existsSync(path)) return stop;
  const message =
    /^(\d{4}-\d{2}-\d{2}) (\d{2}:\d{2}:\d{2}(?:\.\d+)?) UTC \[(\d+)\] .*(?:LOG: {2}received (?:smart|fast|immediate) shutdown request|(FATAL): {2}terminating connection due to (?:administrator|immediate shutdown) command)$/;
  const ended: { pid: number; atUs: number }[] = [];
  const reader = createInterface({
    input: createReadStream(path),
    crlfDelay: Number.POSITIVE_INFINITY,
  });
  for await (const line of reader) {
    // The log is mostly statements and plans: only the two messages read here are matched.
    if (!line.includes("shutdown request") && !line.includes("terminating connection due to"))
      continue;
    const match = message.exec(line);
    if (match === null) continue;
    const atUs = Date.parse(`${match[1]}T${match[2]}Z`) * 1000;
    if (!(atUs > fromUs && atUs <= stoppedUs)) continue;
    if (match[4] === "FATAL") ended.push({ pid: Number(match[3]), atUs });
    else stop.receivedUs = atUs;
  }
  const received = stop.receivedUs;
  if (received === null) return stop;
  for (const { pid, atUs } of ended) {
    const earlier = stop.terminated.get(pid);
    if (atUs >= received && (earlier === undefined || atUs < earlier))
      stop.terminated.set(pid, atUs);
  }
  return stop;
}

/** One R3 coverage record as the base lists it apart from its failures (base_r3_coverage). */
interface R3CoverageListed {
  reason: string;
  tx: string | null;
  code_path: string | null;
}

/**
 * R3Outage is a cold case's deliberate outage as R3's records are judged against it
 * (r3OutageApart).
 */
interface R3Outage {
  /** stopped_us: the old postmaster and every backend of it had exited by then. */
  stoppedUs: number;
  /**
   * The analysis's outage end (outageEnd): the new start admits no client before it, so a
   * connection made before it is one of the old postmaster's.
   */
  endUs: number;
  /** PostgreSQL's log of the stop (readServerStop). */
  stop: ServerStop;
}

/** An old postmaster's R3 coverage record that the deliberate stop explains, listed apart. */
interface R3OutageRecord {
  reason: string;
  pid: number | null;
  /** When its candidate's transaction began, from the client's side, as R3 wrote it. */
  from: string;
  /** The latest its transaction can have ended: stopped_us, or that line's time if earlier. */
  ended_by: string;
  /** What bounds that end: "stopped_us", or the log's line that ended its pid. */
  bound: string;
  /**
   * ended_by less from, unclamped: zero or less where the candidate began after its backend had
   * already ended.
   */
  length_bound_ms: number;
  /** Why it is no long transaction: the stop ended it within 5 s, or it held none. */
  why: string;
  code_path: string | null;
}

/** An R3 gap wholly inside a cold case's outage, listed apart. */
interface R3OutageGap {
  process: string | null;
  from: string;
  to: string;
  reason: string;
}

/** R3OutageSplit is one R3 reading's coverage records and gaps, split by r3OutageApart. */
interface R3OutageSplit {
  /** The records and gaps that stay problems of the reading. */
  coverage: NonNullable<R3Verdict["Coverage"]>;
  gaps: NonNullable<R3Verdict["Gaps"]>;
  /** What only the deliberate outage explains, listed apart. */
  apart: { coverage: R3OutageRecord[]; gaps: R3OutageGap[] };
}

/**
 * r3OutageApart splits one R3 reading of a cold case into what only the deliberate outage
 * explains and what stays a problem of the reading. R3's watch (store/transaction_watch.go) keeps
 * each connection apart and opens a candidate on one only once it has connected, when it writes a
 * message that can open a transaction; the candidate's From is the start of that call, or the
 * moment of that write, never before the connection was made. A record whose From is before the
 * outage's end is therefore on a connection made before the new start admitted any client: one of
 * the old postmaster's, whose backend had ended by stopped_us, or by the log's FATAL line that
 * ended its pid after the stop's receipt if that is earlier. Its end bound is the earlier of the
 * two, and its length bound that end less From: under 5 s, the stop ended it within 5 s; zero or
 * less, it began after its backend had ended, and the server held no transaction for it. A gap
 * wholly inside stopped_us to the outage's end hides no client transaction: every backend of the
 * old postmaster had gone, and the new one accepted no client connection. A record whose bound is
 * 5 s or more or whose From cannot be read, one whose From is at or after the outage's end, and a
 * gap that reaches outside that span, stay.
 */
function r3OutageApart(verdict: R3Verdict, outage: R3Outage): R3OutageSplit {
  const split: R3OutageSplit = { coverage: [], gaps: [], apart: { coverage: [], gaps: [] } };
  for (const record of verdict.Coverage ?? []) {
    const fromUs = typeof record.From === "string" ? rfc3339Micros(record.From) : Number.NaN;
    const pid = typeof record.PID === "number" ? record.PID : null;
    const lineUs = pid === null ? undefined : outage.stop.terminated.get(pid);
    const byLine = lineUs !== undefined && lineUs < outage.stoppedUs;
    const endUs = byLine ? lineUs : outage.stoppedUs;
    if (Number.isFinite(fromUs) && fromUs < outage.endUs && endUs - fromUs < LONG_US) {
      split.apart.coverage.push({
        reason: record.Reason ?? "no reason",
        pid,
        from: String(record.From),
        ended_by: isoOf(endUs),
        bound: byLine
          ? `the FATAL line that ended pid ${pid} (logs/postgresql-before.log)`
          : "stopped_us",
        length_bound_ms: (endUs - fromUs) / 1000,
        why:
          endUs <= fromUs
            ? "its backend had ended before it began: the server held no transaction for it"
            : "the stop ended it within 5 s",
        code_path: record.Path === undefined || record.Path === "" ? null : record.Path,
      });
    } else {
      split.coverage.push(record);
    }
  }
  for (const gap of verdict.Gaps ?? []) {
    const fromUs = rfc3339Micros(gap.From ?? "");
    const toUs = rfc3339Micros(gap.To ?? "");
    if (fromUs >= outage.stoppedUs && toUs <= outage.endUs) {
      split.apart.gaps.push({
        process: gap.Process === undefined || gap.Process === "" ? null : gap.Process,
        from: String(gap.From),
        to: String(gap.To),
        reason: gap.Reason ?? "no reason",
      });
    } else {
      split.gaps.push(gap);
    }
  }
  return split;
}

/** R3Reading is one run of R3's reading program over a span, as the drive kept it. */
interface R3Reading {
  status: string;
  verdict: R3Verdict | null;
  /** Every problem of the span's observation, the line of its coverage records first. */
  problems: string[];
  /**
   * problems less the line of its coverage records: what the base fails on, since it lists
   * those records apart (baseR3Coverage) and fails nothing on them.
   */
  problemsBeyondCoverage: string[];
  /**
   * The span's coverage records and gaps that stay its problems, and, in a cold case, those only
   * the deliberate outage explains, listed apart (r3OutageApart).
   */
  kept: R3OutageSplit;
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
 * measured window's. In a cold case (outage), a coverage record or a gap that only the deliberate
 * outage explains is listed apart and is none of the span's problems (r3OutageApart).
 */
function readR3(
  dir: string,
  name: string,
  from: number,
  to: number,
  spanWhat: string,
  label: string,
  outage: R3Outage | null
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
  // In a cold case, what only the deliberate outage explains is listed apart from the problems.
  const kept: R3OutageSplit =
    verdict !== null && outage !== null
      ? r3OutageApart(verdict, outage)
      : {
          coverage: verdict?.Coverage ?? [],
          gaps: verdict?.Gaps ?? [],
          apart: { coverage: [], gaps: [] },
        };
  // The line of the span's coverage records, kept apart from its other problems: the base lists
  // those records rather than failing on them. Other expectations keep their existing rules.
  const coverageProblems: string[] = [];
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
    const coverageRecords = kept.coverage;
    const gaps = kept.gaps;
    if (coverageRecords.length > 0) {
      coverageProblems.push(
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
              `${gap.Process ?? ""} ${gap.From ?? ""} to ${gap.To ?? ""}: ${gap.Reason ?? ""}${gap.Candidates ? ` (${gap.Candidates})` : ""}`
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
  return {
    status,
    verdict,
    problems: [...coverageProblems, ...problems],
    problemsBeyondCoverage: problems,
    kept,
    byKey,
    unnamed,
    lines,
  };
}

/**
 * barrierRulesHold says whether HBA rules, as pg_hba_file_rules gave them, are a barrier's own: the
 * private role's SCRAM line for Unix sockets, IPv4 and IPv6, then a reject of every login for each.
 */
function barrierRulesHold(rules: RecoverySnapshot["rules"], role: string): boolean {
  const endpoints = [
    ["local", null, null],
    ["host", "0.0.0.0", "0.0.0.0"],
    ["host", "::", "::"],
  ] as const;
  return (
    Array.isArray(rules) &&
    rules.length === 6 &&
    !rules.some((rule, n) => {
      const endpoint = endpoints[n % 3];
      return (
        endpoint === undefined ||
        rule.type !== endpoint[0] ||
        rule.address !== endpoint[1] ||
        rule.netmask !== endpoint[2] ||
        rule.error !== null ||
        canonical(rule.database) !== canonical(["all"]) ||
        canonical(rule.user_name) !== canonical([n < 3 ? role : "all"]) ||
        rule.auth_method !== (n < 3 ? "scram-sha-256" : "reject")
      );
    })
  );
}

/** The counters of embeddings itself that each reading of EmbeddingsStatio holds. */
const STATIO_TABLE_COUNTERS = [
  "heap_blks_read",
  "heap_blks_hit",
  "idx_blks_read",
  "idx_blks_hit",
  "toast_blks_read",
  "toast_blks_hit",
  "tidx_blks_read",
  "tidx_blks_hit",
] as const;

/**
 * statioChanges names each counter that differs between two readings of embeddings' block
 * counters, by relation and counter with both values, or answers null where either reading lacks
 * the table's counters or any index of it.
 */
function statioChanges(first: unknown, last: unknown): string[] | null {
  const counters = (reading: unknown): Map<string, number | null> | null => {
    const table = member(reading, "table");
    const indexes = member(reading, "indexes");
    if (
      STATIO_TABLE_COUNTERS.some((counter) => {
        const value = member(table, counter);
        return value !== null && typeof value !== "number";
      }) ||
      !Array.isArray(indexes) ||
      indexes.length === 0 ||
      indexes.some(
        (index) =>
          typeof member(index, "index") !== "string" ||
          typeof member(index, "idx_blks_read") !== "number" ||
          typeof member(index, "idx_blks_hit") !== "number"
      )
    )
      return null;
    return new Map<string, number | null>([
      ...STATIO_TABLE_COUNTERS.map(
        (counter) => [`embeddings ${counter}`, member(table, counter) as number | null] as const
      ),
      ...indexes.flatMap((index) =>
        (["idx_blks_read", "idx_blks_hit"] as const).map(
          (counter) =>
            [`${member(index, "index")} ${counter}`, member(index, counter) as number] as const
        )
      ),
    ]);
  };
  const before = counters(first);
  const after = counters(last);
  if (before === null || after === null) return null;
  const value = (reading: Map<string, number | null>, key: string) =>
    reading.has(key) ? String(reading.get(key)) : "absent";
  return [...new Set([...before.keys(), ...after.keys()])]
    .filter((key) => before.get(key) !== after.get(key))
    .map((key) => `${key} from ${value(before, key)} to ${value(after, key)}`);
}

/**
 * backendsBeforeRelease answers each backend the activity samples show from PostgreSQL's new start
 * on that started before releaseUs, the private role's left out: a client a restart's barrier let
 * in before its release. Every row of a sample is a backend of the run's database (SAMPLE_QUERY).
 */
async function backendsBeforeRelease(
  path: string,
  startUs: number,
  releaseUs: number,
  role: string
): Promise<{ pid: number; backend_start_us: number }[]> {
  const early = new Map<string, { pid: number; backend_start_us: number }>();
  let columns = new Map<string, number>();
  for await (const line of gzipLines(path)) {
    const record = parseJSON(line) as {
      type?: string;
      columns?: string[];
      t_us?: number;
      rows?: unknown[][];
    } | null;
    if (record?.type === "header") {
      columns = new Map((record.columns ?? []).map((column, index) => [column, index]));
      continue;
    }
    if (record?.type !== "sample" || typeof record.t_us !== "number" || record.t_us < startUs)
      continue;
    for (const values of record.rows ?? []) {
      const value = (column: string) => values[columns.get(column) ?? -1];
      const pid = value("pid");
      const backendStart = value("backend_start_us");
      if (
        typeof pid !== "number" ||
        typeof backendStart !== "number" ||
        backendStart >= releaseUs ||
        value("usename") === role
      )
        continue;
      early.set(`${pid}:${backendStart}`, { pid, backend_start_us: backendStart });
    }
  }
  return [...early.values()];
}

/**
 * restartAdmissionProblems names each check a restart's admission record (RestartAdmission, the
 * file run.json names) fails; with none, the restart's start side is judged from its release, as
 * a failover's is. Its times are present and in order: PostgreSQL's start, which is run.json's,
 * the session's backend start, the client release, which is run.json's, and the release's
 * verification. Its HBA rules are the private role's three lines and the three rejects, its census
 * is empty, both real logins were refused, its two readings of embeddings' block counters are
 * equal, and the original files were put back. early is each backend the samples show from the new
 * start on that started before the release (backendsBeforeRelease).
 */
function restartAdmissionProblems(
  name: string,
  admission: RestartAdmission | null,
  cold: ColdCaseRecord,
  early: { pid: number; backend_start_us: number }[]
): string[] {
  if (admission === null)
    return [`${name} is missing or no JSON object, so the restart's admission is not recorded`];
  const problems: string[] = [];
  const at = (us: unknown) =>
    typeof us === "number" && Number.isFinite(us) ? isoOf(us) : "no time";
  const times = [
    admission.postmaster_start_us,
    admission.backend_start_us,
    admission.client_release_us,
    admission.release_verified_us,
  ];
  if (
    times.some((time) => typeof time !== "number" || !Number.isFinite(time)) ||
    times.some((time, n) => n > 0 && (time as number) < (times[n - 1] as number))
  )
    problems.push(
      `${name}'s times are missing or out of order: PostgreSQL's start ${at(times[0])}, the admission session's backend start ${at(times[1])}, the client release ${at(times[2])}, the release verified ${at(times[3])}`
    );
  if (admission.postmaster_start_us !== cold.postmaster_start_us)
    problems.push(
      `${name} records PostgreSQL's start at ${at(admission.postmaster_start_us)}, not run.json's ${at(cold.postmaster_start_us)}`
    );
  if (admission.client_release_us !== cold.client_release_us)
    problems.push(
      `${name} records the client release at ${at(admission.client_release_us)}, not run.json's client_release_us ${at(cold.client_release_us)}`
    );
  if (!Number.isInteger(admission.pid) || admission.pid <= 0)
    problems.push(`${name} names no backend of the admission session`);
  if (
    typeof admission.role !== "string" ||
    admission.role === "all" ||
    !barrierRulesHold(admission.rules, admission.role)
  )
    problems.push(
      `${name}'s HBA rules are not the private role's three lines followed by the three rejects`
    );
  if (!Array.isArray(admission.other_sessions))
    problems.push(`${name} records no census of the other sessions`);
  else if (admission.other_sessions.length > 0)
    problems.push(
      `${name}'s census holds ${admission.other_sessions.length} other sessions of a database: ${JSON.stringify(admission.other_sessions).slice(0, 2000)}`
    );
  for (const login of ["administrative", "application"] as const) {
    const probe = Array.isArray(admission.probes)
      ? admission.probes.find((probe) => probe.login === login)
      : undefined;
    if (probe === undefined) problems.push(`${name} records no probe of the ${login} login`);
    else if (!probe.blocked || !["28000", "28P01"].includes(probe.code))
      problems.push(
        `the ${login} login (${probe.role}) was not refused with 28000 or 28P01 while the restart's barrier held: ${probe.code}`
      );
  }
  const changes = statioChanges(admission.statio_first, admission.statio_last);
  if (changes === null)
    problems.push(`${name} holds no two whole readings of embeddings' block counters`);
  else if (changes.length > 0)
    problems.push(
      `embeddings' block counters changed between the admission session's first and last readings, so its blocks were read before the release: ${changes.join("; ")}`
    );
  for (const kind of ["hba", "auto"] as const) {
    const before = admission[`${kind}_before_sha256`];
    if (!/^[0-9a-f]{64}$/.test(before ?? "") || before !== admission[`${kind}_restored_sha256`])
      problems.push(`the original ${kind} configuration was not restored exactly`);
  }
  for (const backend of early.slice(0, FAILURE_LINES))
    problems.push(
      `backend pid ${backend.pid}, which the samples show after the start, started at ${isoOf(backend.backend_start_us)}, before the client release at ${at(admission.client_release_us)}: the restart's barrier let it in early`
    );
  if (early.length > FAILURE_LINES)
    problems.push(`and ${early.length - FAILURE_LINES} more backends started before the release`);
  return problems;
}

/** The raw auth rules and interval, not a sleep or a username assumption, prove exclusion. */
function recoverySnapshotProblems(
  snapshot: RecoverySnapshot | null,
  cold: ColdCaseRecord,
  run: Run
): string[] {
  if (snapshot === null) return ["the isolated post-recovery buffer snapshot is missing"];
  const problems: string[] = [];
  const times = [
    cold.postmaster_start_us,
    snapshot.recovery_ready_us,
    snapshot.statements_started_us,
    snapshot.statements_completed_us,
    snapshot.snapshot_started_us,
    snapshot.snapshot_completed_us,
    snapshot.client_release_us,
    snapshot.release_verified_us,
  ];
  if (
    times.some((time) => typeof time !== "number" || !Number.isFinite(time)) ||
    times.some((time, n) => n > 0 && (time as number) < (times[n - 1] as number)) ||
    snapshot.postmaster_start_us !== cold.postmaster_start_us ||
    snapshot.client_release_us !== cold.client_release_us ||
    snapshot.statements_started_us !== cold.statements_start_us
  )
    problems.push(
      "recovery, first counters, snapshot completion and client release are missing or out of order"
    );
  if (
    !(
      typeof cold.validation_load_start_us === "number" &&
      typeof cold.validation_load_end_us === "number" &&
      typeof cold.setup_load_start_us === "number" &&
      typeof cold.setup_load_end_us === "number" &&
      cold.setup_load_start_us < cold.setup_load_end_us &&
      cold.setup_load_end_us <= cold.stop_us &&
      (snapshot.client_release_us ?? Number.POSITIVE_INFINITY) <= cold.validation_load_start_us &&
      cold.validation_load_start_us === run.load_start_us &&
      cold.validation_load_end_us === run.load_end_us &&
      run.load_end_us - run.load_start_us >= (run.inputs.duration_s - 1) * 1_000_000
    )
  )
    problems.push(
      "the retained setup load and fresh full-length validation load have no ordered boundaries"
    );
  if (!barrierRulesHold(snapshot.rules, snapshot.snapshot_role))
    problems.push("the recovery HBA did not exclude every login except the private snapshot role");
  if (
    snapshot.recovery_in_progress !== false ||
    snapshot.autovacuum !== "off" ||
    !Number.isInteger(snapshot.snapshot_pid) ||
    snapshot.snapshot_pid <= 0 ||
    !Number.isFinite(snapshot.snapshot_backend_start_us) ||
    snapshot.snapshot_backend_start_us < cold.postmaster_start_us ||
    snapshot.snapshot_backend_start_us > snapshot.snapshot_started_us ||
    snapshot.snapshot_role === "all" ||
    snapshot.autoprewarm === "on" ||
    !Array.isArray(snapshot.other_sessions_before) ||
    snapshot.other_sessions_before.length !== 0 ||
    !Array.isArray(snapshot.other_sessions_after) ||
    snapshot.other_sessions_after.length !== 0 ||
    !Array.isArray(snapshot.probes) ||
    snapshot.probes.length !== 2 ||
    snapshot.probes.some((probe) => !probe.blocked || !["28000", "28P01"].includes(probe.code))
  )
    problems.push("the recovery barrier has no successful exclusion proof for all other sessions");
  for (const kind of ["hba", "auto"] as const) {
    const before = snapshot[`${kind}_before_sha256`];
    if (!/^[0-9a-f]{64}$/.test(before ?? "") || before !== snapshot[`${kind}_restored_sha256`])
      problems.push(`the original ${kind} configuration was not restored exactly`);
  }
  if (
    !Array.isArray(snapshot.prewarms) ||
    snapshot.prewarms.length > 0 ||
    !Array.isArray(run.inputs.cache_preparation?.prewarms) ||
    run.inputs.cache_preparation.prewarms.length > 0
  )
    problems.push("the emulated takeover has no provenance showing no extra prewarm");
  if (
    !Array.isArray(snapshot.relations) ||
    !snapshot.relations.some((relation) => relation.relation === "embeddings") ||
    !snapshot.relations.some((relation) => relation.relation === "document_search") ||
    !snapshot.relations.some(
      (relation) => relation.table === "embeddings" && relation.method === "hnsw"
    ) ||
    !snapshot.relations.some(
      (relation) => relation.table === "document_search" && relation.method === "gin"
    ) ||
    snapshot.relations.some((relation) => !Array.isArray(relation.blocks))
  )
    problems.push(
      "the recovery snapshot omits embeddings/index or document_search/GIN block evidence"
    );
  return problems;
}

/**
 * catalogGenerationOf is what a run's record shows of its meaning catalog generator, for the cache
 * preparation: whether the record is there; whether the generator ran against the run's database
 * before the measured boot, true or false only where the record says so explicitly and null where
 * the record is missing or its ran field is not a boolean; its command and the command's sha256 and,
 * for the recipe's own generator (--meaning-catalog-test), the test binary's sha256, which the
 * command runs and so identifies with it; the
 * catalog's sha256; the run database's block hits and reads from the read before it to the read
 * after it (pg_stat_database, every session of that database, so an upper bound on the
 * generator's own reads of it, and of no other database: the recipe's own generator does most of
 * its work in a database of its own on the same server), null where unknown; whether the record
 * is complete evidence of a successful run (ran true, status 0, the command's sha256, and both
 * block counts read before and after it), the only kind of run two arms' preparation can be equal
 * by; and, as observation that decides nothing, the differences of the cluster's summed counts
 * (which a database dropped between the reads lowers) and of its WAL position.
 */
function catalogGenerationOf(record: MeaningCatalogGeneration | undefined) {
  const counted = (blocks: DatabaseBlocks | null | undefined) =>
    blocks !== null &&
    blocks !== undefined &&
    Number.isFinite(blocks.blks_hit) &&
    Number.isFinite(blocks.blks_read);
  const delta = (key: "blks_hit" | "blks_read") => {
    const before = record?.blocks_before?.[key];
    const after = record?.blocks_after?.[key];
    return typeof before === "number" && typeof after === "number" && after >= before
      ? after - before
      : null;
  };
  const ran = record?.ran === true || record?.ran === false ? record.ran : null;
  const hits = delta("blks_hit");
  const reads = delta("blks_read");
  // Observation only: no verdict reads these.
  const clusterDifference = (key: "cluster_blks_hit" | "cluster_blks_read") => {
    const before = record?.blocks_before?.[key];
    const after = record?.blocks_after?.[key];
    return typeof before === "number" && typeof after === "number" ? after - before : null;
  };
  const walBefore = walOffset(record?.blocks_before?.wal_lsn);
  const walAfter = walOffset(record?.blocks_after?.wal_lsn);
  return {
    recorded: record !== undefined,
    ran,
    complete:
      ran === true &&
      record?.status === 0 &&
      /^[0-9a-f]{64}$/.test(record.command_sha256 ?? "") &&
      counted(record.blocks_before) &&
      counted(record.blocks_after) &&
      hits !== null &&
      reads !== null,
    status: record?.status ?? null,
    command: record?.command ?? null,
    command_sha256: record?.command_sha256 ?? null,
    test_binary_sha256: record?.test_binary_sha256 ?? null,
    catalog_sha256: record?.catalog_sha256 ?? null,
    blks_hit: hits,
    blks_read: reads,
    other_client_backends_after: record?.blocks_after?.other_client_backends ?? null,
    cluster_observation: {
      blks_hit_difference: clusterDifference("cluster_blks_hit"),
      blks_read_difference: clusterDifference("cluster_blks_read"),
      wal_bytes: walBefore === null || walAfter === null ? null : Number(walAfter - walBefore),
    },
  };
}

/**
 * A catalog is observation evidence, not permission to change the deciding verification rule. It
 * is read only from the file this run's generation left (run.json's meaning_catalog), and only
 * where its sha256 is the one the drive recorded as the generator ended, so neither a file put in
 * its place afterwards nor another run's catalog of the same restored archive stands for it.
 */
function readMeaningCatalog(path: string | undefined, run: Run): MeaningCatalogReading {
  const result: MeaningCatalogReading = {
    catalog: null,
    file: path ?? null,
    sha256: null,
    reason: "meaning catalog not supplied",
  };
  if (path === undefined) return result;
  const generation = run.meaning_catalog_generation;
  try {
    const text = readFileSync(path, "utf8");
    result.sha256 = sha256(text);
    const value = parseJSON(text) as MeaningCatalog | null;
    if (generation?.ran !== true)
      result.reason = "the run records no meaning catalog generation that ran";
    else if (generation.status !== 0)
      result.reason = `meaning catalog generator exited ${generation.status ?? "with no recorded status"}`;
    else if (
      !/^[0-9a-f]{64}$/.test(generation.catalog_sha256 ?? "") ||
      generation.catalog_sha256 !== result.sha256
    )
      result.reason =
        "meaning catalog file is not the one this run's generation recorded: its sha256 differs or none was recorded";
    else if (value === null || typeof value !== "object" || Array.isArray(value))
      result.reason = "meaning catalog is not a JSON object";
    else if (!/^[0-9a-f]{40}$/.test(value.commit) || value.commit !== run.server_commit)
      result.reason = "meaning catalog commit differs from the tested server";
    else if (
      !/^[0-9a-f]{64}$/.test(run.server_binary_sha256 ?? "") ||
      value.binary_sha256 !== run.server_binary_sha256
    )
      result.reason = "meaning catalog binary digest differs from the tested server or is missing";
    else if (typeof value.generator !== "string" || !/\b[0-9a-f]{40}\b/.test(value.generator))
      result.reason = "meaning catalog generator provenance is missing";
    else if (
      typeof value.meaning_statement_bound_ms !== "number" ||
      !Number.isFinite(value.meaning_statement_bound_ms) ||
      value.meaning_statement_bound_ms <= 0
    )
      result.reason =
        "meaning catalog records no meaning statement bound (meaning_statement_bound_ms)";
    else if (value.meaning_statement_bound_ms > MEANING_STATEMENT_BOUND_LIMIT_MS)
      result.reason = `meaning catalog's statement bound of ${value.meaning_statement_bound_ms} ms is above the ${MEANING_STATEMENT_BOUND_LIMIT_MS} ms Verification v18 excludes under`;
    else if (
      run.database_identity === undefined ||
      run.database_identity === null ||
      typeof value.database?.name !== "string" ||
      !/^\d+$/.test(value.database?.system_identifier ?? "") ||
      !/^\d+$/.test(value.database?.oid ?? "") ||
      value.database.name !== run.database ||
      value.database.name !== run.database_identity.name ||
      value.database.system_identifier !== run.database_identity.system_identifier ||
      value.database.oid !== run.database_identity.oid
    )
      result.reason = "meaning catalog database identity differs from the run or is missing";
    else if (
      typeof generation.started_us !== "number" ||
      typeof generation.ended_us !== "number" ||
      !Number.isFinite(generation.started_us) ||
      !Number.isFinite(generation.ended_us) ||
      generation.started_us > generation.ended_us ||
      generation.started_us < run.boot1_start_us ||
      generation.ended_us > run.window_start_us
    )
      result.reason = "meaning catalog generation is not recorded before the measured boot";
    else if (
      !Array.isArray(value.entries) ||
      value.entries.some(
        (entry) =>
          entry === null ||
          typeof entry !== "object" ||
          typeof entry.function !== "string" ||
          entry.function.length === 0 ||
          typeof entry.opened_by !== "string" ||
          typeof entry.query_id !== "string" ||
          !/^-?\d+$/.test(entry.query_id) ||
          BigInt(entry.query_id) < -(1n << 63n) ||
          BigInt(entry.query_id) >= 1n << 63n ||
          typeof entry.text !== "string" ||
          entry.text.length === 0 ||
          !/^[0-9a-f]{64}$/.test(entry.text_sha256) ||
          sha256(entry.text) !== entry.text_sha256
      )
    )
      result.reason = "meaning catalog has an invalid statement identity or text digest";
    else {
      result.catalog = value;
      result.reason = null;
    }
  } catch (error) {
    result.reason = `meaning catalog could not be read: ${messageOf(error)}`;
  }
  return result;
}

/**
 * The caller of a meaning transaction's opening, read from its R3 path, whose logger frames run
 * from the opening call outwards: beginSearchScan, then beginMeaningScan, then the caller. The
 * base's beginMeaningScan calls beginSearchScan itself. The head's calls it through
 * beginSearchRead, which adds the bm25 read's plan settings for a search of the present, so its
 * path holds that frame between the two. Every other path is null, a keyword scan's among them:
 * beginKeywordScan's at the base, and at the head runKeywordSearch's, which calls beginSearchRead
 * as beginMeaningScan does.
 */
function meaningOpening(path: string): { caller: string } | null {
  const frames = path.split(/\s*<\s*/);
  const functions = frames.map(
    (frame) => /^dispatch\/api\.\(\*server\)\.(\w+)(?:\s|$)/.exec(frame)?.[1] ?? ""
  );
  const scan = functions.indexOf("beginSearchScan");
  if (scan < 0) return null;
  const opener = functions[scan + 1] === "beginSearchRead" ? scan + 2 : scan + 1;
  return functions[opener] === "beginMeaningScan"
    ? { caller: functions[opener + 1] || frames[opener + 1]?.trim() || "unknown" }
    : null;
}

async function runAnalyze(flags: Flags): Promise<number> {
  // The catalog is the run's own: no flag puts another file in its place (readMeaningCatalog).
  if (flags.has("--meaning-catalog")) {
    throw new InputError(
      "--meaning-catalog is refused: analyze reads only the catalog the run's own generation left, whose sha256 run.json records"
    );
  }
  refuseUnknown(flags, [
    "--run",
    "--expect",
    "--historical-fixes",
    "--production-io",
    "--compared-run",
  ]);
  const dir = required(flags, "--run").replace(/\/+$/, "");
  const expect = optional(flags, "--expect") ?? "none";
  if (!["baseline", "head", "reverted", "control", "none"].includes(expect)) {
    throw new InputError("--expect must be baseline, head, reverted, control or none");
  }
  const historicalFixes = parseHistoricalFixes(optional(flags, "--historical-fixes"));
  if (expect === "reverted" && historicalFixes.size === 0) {
    throw new InputError(
      "--expect reverted is the control of the groups --historical-fixes names, and it names none"
    );
  }
  const run = readJSON<Run>(`${dir}/run.json`);
  const catalogPath =
    run.meaning_catalog === undefined ? undefined : `${dir}/${run.meaning_catalog}`;
  const meaningCatalog = readMeaningCatalog(catalogPath, run);
  const catalogByQueryId = new Map<string, MeaningCatalog["entries"]>();
  for (const entry of meaningCatalog.catalog?.entries ?? []) {
    const entries = catalogByQueryId.get(entry.query_id) ?? [];
    entries.push(entry);
    catalogByQueryId.set(entry.query_id, entries);
  }
  const coldCase = run.cold_case ?? null;
  if (coldCase === null ? expect === "control" : expect === "baseline" || expect === "reverted") {
    throw new InputError(
      coldCase === null
        ? "--expect control is a cold case's expectation: this run is a drive's"
        : `a cold case's control build is judged with --expect control, not ${expect}`
    );
  }
  // Production's pair of reads of the embedding commit, which each window's time per block read
  // is compared with, and the base run a head run is compared with, each as the caller names it.
  const productionPath = optional(flags, "--production-io");
  const production = productionPath === undefined ? null : productionReads(productionPath);
  const comparedDir = optional(flags, "--compared-run")?.replace(/\/+$/, "");
  const windowStart = run.window_start_us;
  // The window holds the cold phase, the measured load (the load span, then a drive's lock-wait
  // phase under the same load), and the tail after both. The end is the later of the load's and
  // the phase's, so a lock-wait phase that outlasted its load is still read whole, though the check
  // below fails it.
  const windowEnd =
    Math.max(run.load_end_us, run.lock_waits_end_us ?? run.load_end_us) + run.tail_s * 1_000_000;
  // The measured window, the span the head is decided on, starts with the measured load; what
  // ends before it is the cold phase's.
  // A cold case's measured window starts with PostgreSQL's new start: every transaction from there
  // on runs on what the stop and the page-cache drop left.
  const measuredStart = coldCase?.postmaster_start_us ?? run.load_start_us;
  // The failover case judges its margin and its time per block read over one window, from the new
  // postmaster's start to the judged window's end: its pair ends at the read after the tail
  // (statements.json), as hnsw_insert_cost.tail does, so embedding commits that drain in the tail
  // count too. A drive and the restart case keep the measured load's end.
  const failoverPair = coldCase?.case === "failover";
  // A drive runs its lock-wait phase after its load span unless its inputs name none: then its
  // measured window ends with the load span, as a base's may (Inputs.lock_wait_phase).
  const lockWaitPhase: LockWaitPhase = run.inputs.lock_wait_phase === "none" ? "none" : "drives";
  const drivesRan = coldCase === null && lockWaitPhase === "drives";
  // A drive's load span: from its measured load's start for the inputs' load length, at the
  // recipe's rate and concurrency. The arms compare their cache pressure and time per block read
  // over it, and a head's measured window goes on after it through the lock-wait drives.
  const loadSpanEnd = run.load_start_us + run.inputs.duration_s * 1_000_000;
  const evidenceFailures: string[] = [];
  const failures: string[] = [];
  const notes: string[] = [];
  const snapshotText =
    coldCase?.case === "failover" && coldCase.recovery_snapshot !== undefined
      ? readIfPresent(`${dir}/${coldCase.recovery_snapshot}`)
      : undefined;
  const recoverySnapshot =
    snapshotText === undefined ? null : (parseJSON(snapshotText) as RecoverySnapshot | null);
  const recoveryProblems =
    coldCase?.case === "failover" ? recoverySnapshotProblems(recoverySnapshot, coldCase, run) : [];
  // A restart's admission (RestartAdmission), where run.json names one; a run of an older recipe
  // names none, and its start side stays judged from ready_us below.
  const admissionName = coldCase?.case === "restart" ? coldCase.restart_admission : undefined;
  const admissionText =
    admissionName === undefined ? undefined : readIfPresent(`${dir}/${admissionName}`);
  const admissionValue = admissionText === undefined ? null : parseJSON(admissionText);
  const restartAdmission =
    admissionValue !== null && typeof admissionValue === "object" && !Array.isArray(admissionValue)
      ? (admissionValue as RestartAdmission)
      : null;
  const admissionProblems =
    admissionName === undefined || coldCase === null
      ? []
      : restartAdmissionProblems(
          admissionName,
          restartAdmission,
          coldCase,
          typeof restartAdmission?.client_release_us === "number"
            ? await backendsBeforeRelease(
                `${dir}/samples.ndjson.gz`,
                coldCase.postmaster_start_us,
                restartAdmission.client_release_us,
                restartAdmission.role
              )
            : []
        );
  // The start side of the outage is judged from the client release where a barrier whose every
  // check holds kept every client out until then: a failover's snapshot, or a restart's admission.
  const releasedByBarrier =
    coldCase?.case === "failover"
      ? recoveryProblems.length === 0
      : admissionName !== undefined && admissionProblems.length === 0;
  const outageEnd =
    coldCase === null
      ? null
      : releasedByBarrier
        ? (coldCase.client_release_us ?? coldCase.postmaster_start_us)
        : (coldCase.ready_us ?? coldCase.postmaster_start_us);
  // A cold case's outage starts at the earlier of stop_us and PostgreSQL's own receipt of the
  // stop, which its log records: the recipe reads stop_us just before it asks for the stop, and
  // that read can land after the server has begun to shut down and to refuse its clients. stop_us
  // itself still orders the stop against the loads, the embedder's pause and the old postmaster's
  // exit.
  const serverStop: ServerStop =
    coldCase === null
      ? { receivedUs: null, terminated: new Map() }
      : await readServerStop(`${dir}/logs/postgresql-before.log`, windowStart, coldCase.stopped_us);
  const outageStart =
    coldCase === null
      ? null
      : Math.min(coldCase.stop_us, serverStop.receivedUs ?? coldCase.stop_us);
  if (
    coldCase !== null &&
    serverStop.receivedUs !== null &&
    serverStop.receivedUs < coldCase.stop_us
  )
    notes.push(
      `PostgreSQL's log records its receipt of the stop at ${isoOf(serverStop.receivedUs)}, ${(coldCase.stop_us - serverStop.receivedUs) / 1000} ms before stop_us (${isoOf(coldCase.stop_us)}): the outage starts at the receipt`
    );
  // Each R3 reading of a cold case lists apart what only the deliberate outage explains.
  const r3Outage: R3Outage | null =
    coldCase === null
      ? null
      : {
          stoppedUs: coldCase.stopped_us,
          endUs: outageEnd ?? coldCase.postmaster_start_us,
          stop: serverStop,
        };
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
  // A drive's lock-wait phase runs inside the measured load (st_drive_window, load --until): every
  // moved wait is driven in the measured window, under the load. It starts once the load span has
  // ended, so the load span holds no drive that a base run without them does not.
  if (
    drivesRan &&
    (run.lock_waits_start_us === undefined ||
      run.lock_waits_end_us === undefined ||
      !(run.load_start_us <= run.lock_waits_start_us && run.lock_waits_end_us <= run.load_end_us))
  ) {
    evidenceFailures.push(
      `the lock-wait phase (${run.lock_waits_start_us === undefined ? "no start" : isoOf(run.lock_waits_start_us)} to ${run.lock_waits_end_us === undefined ? "no end" : isoOf(run.lock_waits_end_us)}) did not run inside the measured load (${isoOf(run.load_start_us)} to ${isoOf(run.load_end_us)}), so its waits were not driven under the load`
    );
  }
  if (drivesRan && run.lock_waits_start_us !== undefined && run.lock_waits_start_us < loadSpanEnd) {
    evidenceFailures.push(
      `the lock-wait phase started at ${isoOf(run.lock_waits_start_us)}, before the load span ended at ${isoOf(loadSpanEnd)}, so the load span held drives that a base run without them does not`
    );
  }
  // The reads at a drive's load span's end (st_load_span_reads) begin at that end, while the load
  // goes on, and within LOAD_SPAN_READ_SLACK_US of it.
  if (coldCase === null) {
    const readUs = run.load_span_read_us;
    if (run.load_span_end_us !== loadSpanEnd) {
      evidenceFailures.push(
        `run.json's load span ends at ${run.load_span_end_us === undefined ? "no time" : isoOf(run.load_span_end_us)}, not ${run.inputs.duration_s} s after the measured load's start (${isoOf(loadSpanEnd)})`
      );
    }
    if (
      readUs === undefined ||
      !(readUs >= loadSpanEnd && readUs <= loadSpanEnd + LOAD_SPAN_READ_SLACK_US)
    ) {
      evidenceFailures.push(
        `the reads at the load span's end began ${readUs === undefined ? "at no recorded time" : `at ${isoOf(readUs)}`}, not within ${LOAD_SPAN_READ_SLACK_US / 1_000_000} s after the load span's end (${isoOf(loadSpanEnd)})`
      );
    }
  }
  if (run.inputs.cache_preparation === undefined) {
    evidenceFailures.push(
      "inputs.json states no cache preparation, so the run's cache state is not known"
    );
  }
  // shared_buffers' state at each boundary of the window (st_cache_state), a drive's load span's
  // end among them, whose sessions are the recipe's own as well.
  const cacheLabels: string[] =
    coldCase === null ? [...CACHE_STATE_LABELS, LOAD_SPAN_END] : [...CACHE_STATE_LABELS];
  const cacheStates = new Map<string, CacheState>();
  for (const label of cacheLabels) {
    const text = readIfPresent(`${dir}/cache-state-${label}.json`);
    if (text === undefined) {
      evidenceFailures.push(
        `cache-state-${label}.json is missing: the run records no state of shared_buffers there`
      );
    } else {
      cacheStates.set(label, JSON.parse(text) as CacheState);
    }
  }
  const spanEndTaken = cacheStates.get(LOAD_SPAN_END)?.taken_us;
  if (
    spanEndTaken !== undefined &&
    !(spanEndTaken >= loadSpanEnd && spanEndTaken <= loadSpanEnd + LOAD_SPAN_READ_SLACK_US)
  ) {
    evidenceFailures.push(
      `cache-state-load-span-end.json was read at ${isoOf(spanEndTaken)}, not within ${LOAD_SPAN_READ_SLACK_US / 1_000_000} s after the load span's end (${isoOf(loadSpanEnd)})`
    );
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
        ? Object.fromEntries(
            Object.entries(value).map(([key, item]) => [key, unknownWhenEmpty(item)])
          )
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
  // The preflight's notes: a check it judged slow rather than broken (slowPreflightVerdict),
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
  // transaction it saw wait on its holder, which takes its wait's path. A cold case has none, its
  // moved waits being the drive's, and nor has a drive whose inputs name none, a base's whose
  // moved waits' controls are each driven apart.
  const lockWaits = drivesRan ? readLockWaits(dir, run.inputs.lock_waits, evidenceFailures) : null;
  // lock-waits-bound.json: the drive's process-group timeout, or a KILL, ended the phase from
  // outside (short-transactions.sh st_lock_wait_phase). Its failure says which; the site attempt
  // that lock-waits.json named in flight, which the marker copies where there was a record, is
  // said beside it.
  const phaseBound = parseJSON(readIfPresent(`${dir}/lock-waits-bound.json`) ?? "null");
  if (drivesRan && phaseBound !== null) {
    const failure = member(phaseBound, "failure") ?? "the phase did not finish within its bound";
    const inFlight = member(phaseBound, "in_flight") as InFlight | null | undefined;
    evidenceFailures.push(
      `lock-wait phase bound: ${String(failure)}${
        inFlight === undefined
          ? ""
          : inFlight === null
            ? "; lock-waits.json named no site attempt in flight when it was last written"
            : `; site ${inFlight.site} (${inFlight.site_number} of ${inFlight.sites}) was in flight at attempt ${inFlight.attempt}, after ${inFlight.finished_attempts.length} attempts of it that ended (kept in lock-waits.json), and ${inFlight.not_driven_whole.length} sites were not driven whole`
      }`
    );
  }
  const recipeSessions = lockWaits?.sessions ?? [];
  const waiterPaths = new Map<string, number>();
  for (const record of (lockWaits?.waits ?? []).flatMap(allWaitDrives)) {
    const index = PATHS.findIndex((path) => path.wait === record.holder?.lock);
    for (const waiter of record.waiters) {
      if (waiter.vxid === "" || index < 0) continue;
      waiterPaths.set(`${waiter.pid}:${waiter.backend_start_us}:${waiter.vxid}`, index);
    }
  }

  // Samples: the window's coverage, every transaction any sample saw, the rows that name none,
  // and every statement seen in the window.
  const texts = new Map<string, { path: number; snippet: string; commit: boolean }>();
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
  // The activity sampler's four timestamps, and transactions each gap could hide. The raw
  // paced records, not timer summaries, decide Verification v20's node-pause exception.
  const pacedActivity: Paced[] = [];
  const activityTimes: number[] = [];
  let activityPid: number | null = null;
  let unpaced = 0;
  const activityHeldOff: NodePauseInput["activityHeldOff"] = [];
  const hiddenAcross: NodePauseInput["hidden"] = new Map();
  // The transactions the previous sample saw, in the window or out of it, so a transaction's
  // first absence is the first sample without it wherever that falls; and the transactions one
  // of whose bounds is the time of the next sample.
  let present = new Set<Transaction>();
  let awaitingAfterFirst: Transaction[] = [];
  let awaitingAfterGone: Transaction[] = [];
  // A cold case's outage, which the first sample after PostgreSQL's new start crosses, and the
  // sampler's errors while PostgreSQL was down, which are the outage's rather than the sampler's.
  let outageCrossed = false;
  let outageErrors = 0;
  // Observation only: the embedding commit's own active-backend concurrency, not HTTP client
  // concurrency. The histogram counts the statement its statement-counter pair reads
  // (EMBEDDING_COMMIT_STATEMENT), over the same window.
  const commitConcurrency = new Map<number, number>();
  const lockSamples = await readLockSamples(`${dir}/lock-samples.ndjson.gz`);
  const identityAt = await placeLockIdentities(`${dir}/samples.ndjson.gz`, lockSamples);
  for await (const line of gzipLines(`${dir}/samples.ndjson.gz`)) {
    // A line of the sampler's own file, in the shape runSample writes it.
    const record: {
      type: string;
      version?: number;
      columns?: string[];
      clock_ticks?: number | null;
      process_pid?: number;
      paced?: Paced;
      key?: string;
      query?: string;
      t_us?: number;
      late_ms?: number;
      query_ms?: number;
      rows?: unknown[][];
      message?: string;
      ended_us?: number;
    } = JSON.parse(line);
    if (record.type === "header") {
      sampleVersion = record.version ?? null;
      activityPid = record.process_pid ?? null;
      columnIndex = new Map((record.columns ?? []).map((column, index) => [column, index]));
      clockTicksPerSecond = record.clock_ticks ?? null;
      continue;
    }
    if (record.type === "text") {
      const query = record.query ?? "";
      texts.set(record.key ?? "", {
        path: classify(query),
        snippet: query.slice(0, 4000),
        commit: EMBEDDING_COMMIT_STATEMENT?.test(query) === true,
      });
      continue;
    }
    const tUs = record.t_us ?? 0;
    if (record.type === "error") {
      if (
        coldCase !== null &&
        tUs >= (outageStart ?? coldCase.stop_us) &&
        tUs <= (outageEnd ?? 0)
      ) {
        outageErrors++;
      } else if (tUs >= windowStart && tUs <= windowEnd) {
        sampleErrors++;
        notes.push(`sampler error at ${isoOf(tUs)}: ${record.message}`);
      }
      continue;
    }
    if (record.type === "held_off") {
      activityHeldOff.push(record as unknown as NodePauseInput["activityHeldOff"][number]);
      continue;
    }
    if (record.type !== "sample") continue;
    // A cold case's outage: it starts at outageStart, the stop's request (stop_us) or PostgreSQL's
    // receipt of it if earlier, and the old postmaster had exited by stopped_us, so no backend was
    // open then, and no client transaction after it begins before the new start accepts
    // connections (ready_us, else the postmaster's start). The first sample after the start stands
    // behind an empty sample at stopped_us, which ends each transaction the last sample before the
    // stop saw, and the gaps judged are the stop's (outageStart less the last sample before it) and
    // the start's (this sample less ready_us), never the outage or the recovery.
    if (
      coldCase !== null &&
      !outageCrossed &&
      previousUs !== null &&
      previousUs < coldCase.postmaster_start_us &&
      tUs >= coldCase.postmaster_start_us
    ) {
      judgeGap(Math.max(0, (outageStart ?? coldCase.stop_us) - previousUs), previousUs, null);
      sampleIndex++;
      for (const tx of awaitingAfterFirst) tx.afterFirstUs = coldCase.stopped_us;
      for (const tx of awaitingAfterGone) tx.afterGoneUs = coldCase.stopped_us;
      awaitingAfterFirst = [];
      awaitingAfterGone = [];
      for (const tx of present) {
        tx.goneUs = coldCase.stopped_us;
        tx.afterGoneUs = coldCase.stopped_us;
      }
      present = new Set();
      previousUs = Math.max(
        coldCase.postmaster_start_us,
        outageEnd ?? coldCase.postmaster_start_us
      );
      outageCrossed = true;
    }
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
    let activeCommits = 0;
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
      const identity = identityAt(pid, tUs);
      const vxid = identity.vxid;
      const cpu = typeof row.get("cpu_ticks") === "number" ? Number(row.get("cpu_ticks")) : null;
      const state = String(row.get("state") ?? "");
      const waitType = String(row.get("wait_event_type") ?? "");
      const wait = waitType === "" ? "" : `${waitType}:${String(row.get("wait_event") ?? "")}`;
      const migration = identity.migration;
      const backendType = String(row.get("backend_type") ?? "");
      if (state === "active" && !migration && text?.commit === true) activeCommits++;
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
      if (xactStart === null || typeof backendStart !== "number") {
        if (inWindow && xactStart !== null) {
          unidentified.push({
            pid,
            backendType,
            backendStartUs: typeof backendStart === "number" ? backendStart : null,
            application: String(row.get("application_name") ?? ""),
            migration,
            vxid,
            atUs: tUs,
            previousUs,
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
        queryStartUs: typeof queryStart === "number" ? queryStart : null,
        observedUs: tUs,
      };
      const key = identity.key;
      let tx = transactions.get(key);
      if (tx === undefined) {
        const bounds = identity.bounds;
        let beforeUs = bounds === undefined ? previousUs : bounds.before;
        if (
          coldCase !== null &&
          bounds !== undefined &&
          bounds.first >= coldCase.postmaster_start_us &&
          (beforeUs === null || beforeUs < coldCase.postmaster_start_us)
        )
          beforeUs = Math.max(coldCase.postmaster_start_us, outageEnd ?? 0);
        tx = {
          key,
          activityBounds: identity.bounds,
          pid,
          backendStartUs: backendStart,
          vxid,
          beforeUs,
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
          if (vxid !== "") tx.gaps += sampleIndex - 1 - tx.lastIndex;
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
      if (xactStart !== null && vxid !== "")
        tx.maxObservedAgeUs = Math.max(tx.maxObservedAgeUs ?? 0, tUs - xactStart);
      tx.migration ||= migration;
      tx.lastCpu = cpu ?? tx.lastCpu;
      seen.add(tx);
    }
    if (tUs >= measuredStart && tUs <= (failoverPair ? windowEnd : run.load_end_us))
      commitConcurrency.set(activeCommits, (commitConcurrency.get(activeCommits) ?? 0) + 1);
    const across: HiddenTransaction[] = [];
    for (const tx of present) {
      if (!seen.has(tx)) {
        tx.goneUs = tUs;
        awaitingAfterGone.push(tx);
        // This inferred start gives a conservative bound, not an observed transaction age.
        const started = Math.min(
          tx.beforeUs ?? tx.firstSeenUs,
          tx.latest.xactStartUs ?? Number.POSITIVE_INFINITY
        );
        across.push({
          key: tx.key,
          pid: tx.pid,
          vxid: tx.vxid,
          ageUs: tx.lastSeenUs - started,
          observedAgeUs:
            tx.vxid === "" || tx.latest.xactStartUs === null
              ? null
              : tx.lastSeenUs - tx.latest.xactStartUs,
        });
      }
    }
    const paced = record.paced;
    if (paced !== undefined && paced.length === 4) {
      const previous = pacedActivity.at(-1);
      if (previous !== undefined && across.length > 0) hiddenAcross.set(paced[3], across);
      pacedActivity.push(paced);
      activityTimes.push(tUs);
    } else {
      unpaced++;
    }
    present = seen;
    previousUs = tUs;
  }
  const lastUs = previousUs;
  // An id-less edge can be the same transaction as a placed interior, or another transaction
  // sharing its simple-protocol start. Neither may get a shorter upper bound from that edge.
  for (const tx of transactions.values()) {
    const bounds = tx.activityBounds;
    if (bounds === undefined) continue;
    tx.goneUs = bounds.gone;
    tx.afterGoneUs = bounds.after;
    // A transaction of the old server that the shutdown ended. stop_us is when pg_ctl stop was
    // asked for, and stopped_us when it returned, the old postmaster and every backend of it gone:
    // a sample between the two can still see a backend the shutdown has not ended yet. One last
    // seen by stopped_us and first missed after the new postmaster's start ended by stopped_us,
    // not when the first sample after the start missed it.
    if (coldCase !== null) {
      if (
        bounds.last <= coldCase.stopped_us &&
        (bounds.gone ?? 0) >= coldCase.postmaster_start_us
      ) {
        tx.goneUs = coldCase.stopped_us;
        tx.afterGoneUs = coldCase.stopped_us;
      }
    }
  }
  if (coldCase !== null) {
    if (!outageCrossed) {
      evidenceFailures.push(
        "no sample follows PostgreSQL's new start, so the cold case's window after it is not sampled"
      );
    }
    if (outageErrors > 0) {
      notes.push(
        `the sampler failed ${outageErrors} times while PostgreSQL was stopped, before its first sample after the start`
      );
    }
  }
  if (sampleVersion !== SAMPLE_VERSION) {
    evidenceFailures.push(
      `the samples are of version ${sampleVersion ?? "none"}, not ${SAMPLE_VERSION}: activity-only rows and independent lock identities are required`
    );
  }
  // The activity sampler's own account of its gaps past 100 ms (runSample's summary).
  const samplerSummary = parseJSON(
    readIfPresent(`${dir}/samples.ndjson.gz.summary.json`) ?? "null"
  );
  const wideGapCount = member(samplerSummary, "wide_gap_count") ?? null;
  const activityGaps = member(samplerSummary, "wide_gaps") as
    | ({ ended_us: number; gap_ms: number } & Partial<HeldOff>)[]
    | undefined;
  const coverage = {
    first_sample: firstUs === null ? null : isoOf(firstUs),
    last_sample: lastUs === null ? null : isoOf(lastUs),
    window_start: isoOf(windowStart),
    window_end: isoOf(windowEnd),
    samples_in_window: samplesInWindow,
    max_gap_ms: maxGapUs / 1000,
    max_gap_after: maxGapAt === 0 ? null : isoOf(maxGapAt),
    max_gap_ended_by: maxGapEndedBy,
    // The sampler's own account of every gap past 100 ms, with what held it off across each: its
    // lateness, its statement, CPU-quota throttling, its own CPU and the container's CPU stall.
    sampler_wide_gaps: samplerSummary === null ? null : { count: wideGapCount, gaps: activityGaps },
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
  const clockSamples = await readSamplerTiming(`${dir}/clock-samples.ndjson.gz`);
  const nodePauses = judgeNodePauses({
    windowStart,
    windowEnd,
    activity: pacedActivity,
    activityTimes,
    activityPid,
    unpaced,
    hidden: hiddenAcross,
    activityHeldOff,
    clock: clockSamples,
    locks: lockSamples,
    waits: lockWaits?.waits ?? [],
    outage:
      coldCase === null
        ? null
        : {
            stop: outageStart ?? coldCase.stop_us,
            ready: outageEnd ?? coldCase.postmaster_start_us,
          },
  });
  evidenceFailures.push(...nodePauses.failures);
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
    if (summary.setup_only)
      evidenceFailures.push("a pre-crash setup load cannot stand for the full validation load");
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
  // A drive's load from its request schedule (load/measured/requests.ndjson.gz): the rate it sent
  // each kind at in the load span and in the lock-wait drives' part after it, and over both, from
  // the load span's start through the end of the last drive. There each kind must have begun to
  // send every request the recipe's rate puts in that span but at most one, scheduled just before
  // the span's end and sent after it: a load that stopped, or fell below the recipe's rate, before
  // the last drive ended sent fewer. That fails the head, and is noted for any other run.
  const requestSlots =
    coldCase === null ? await readRequestSlots(`${dir}/load/measured/requests.ndjson.gz`) : null;
  const lastDriveEnd =
    drivesRan && run.lock_waits_end_us !== undefined && run.lock_waits_end_us > loadSpanEnd
      ? run.lock_waits_end_us
      : null;
  const scheduleThrough = lastDriveEnd ?? loadSpanEnd;
  const scheduleOver = (slots: RequestSlot[], fromUs: number, toUs: number) =>
    requestSpan(slots, run.inputs.rates, run.load_start_us, fromUs, toUs);
  const requestSchedule =
    requestSlots === null
      ? null
      : {
          load_span: scheduleOver(requestSlots, run.load_start_us, loadSpanEnd),
          drives:
            lastDriveEnd === null ? null : scheduleOver(requestSlots, loadSpanEnd, lastDriveEnd),
          through_last_drive: scheduleOver(requestSlots, run.load_start_us, scheduleThrough),
        };
  const scheduleProblems: string[] = [];
  if (coldCase === null && requestSlots === null) {
    scheduleProblems.push(
      "load/measured/requests.ndjson.gz is missing, so the load's rate from the load span's start through the last lock-wait drive is not shown"
    );
  }
  for (const [kind, span] of Object.entries(requestSchedule?.through_last_drive.kinds ?? {})) {
    if (span.sent >= span.planned - 1) continue;
    const last = Math.max(
      ...(requestSlots ?? []).filter((slot) => slot.lane === kind).map((slot) => slot.sentUs)
    );
    scheduleProblems.push(
      `the measured load began to send ${span.sent} ${kind} requests from the load span's start (${isoOf(run.load_start_us)}) through ${lastDriveEnd === null ? "its end" : "the end of the last lock-wait drive"} (${isoOf(scheduleThrough)}), where the recipe's ${span.recipe_rate}/s puts ${span.planned}, and its last ${kind} request at ${Number.isFinite(last) ? isoOf(last) : "no time"}: it stopped or fell below the recipe's rate before then`
    );
  }
  if (expect !== "head") notes.push(...scheduleProblems);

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
  // cold phase, up to the measured window's start. In a cold case each lists apart what only the
  // deliberate outage explains (r3OutageApart).
  const r3 = readR3(
    dir,
    "r3",
    measuredStart,
    windowEnd,
    `the measured window's start (${isoOf(measuredStart)}) through the tail after the lock-wait phase (${isoOf(windowEnd)})`,
    "",
    r3Outage
  );
  const r3Cold = readR3(
    dir,
    "r3-cold",
    coldLoadStart ?? windowStart,
    measuredStart,
    `the cold phase's load (${isoOf(coldLoadStart ?? windowStart)}) through the measured window's start (${isoOf(measuredStart)})`,
    "in the cold phase, ",
    r3Outage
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
  // At the base, R3's coverage records of each span, listed apart from the failures
  // (base_r3_coverage), each with its reason, transaction and code path. They fail nothing there:
  // c-cause-named's step 2 rests on the samples, the share and the pair, not on R3's records.
  // Other expectations keep their existing treatment of each reading's problems.
  const baseR3Coverage: { cold: R3CoverageListed[]; measured: R3CoverageListed[] } | null =
    expect === "baseline" ? { cold: [], measured: [] } : null;
  if (baseR3Coverage !== null) {
    for (const [phase, reading] of [
      ["cold", r3Cold],
      ["measured", r3],
    ] as const) {
      baseR3Coverage[phase] = (reading.verdict?.Coverage ?? []).map((record) => ({
        reason: record.Reason ?? "no reason",
        tx: record.Tx === undefined || record.Tx === "" ? null : record.Tx,
        code_path: record.Path === undefined || record.Path === "" ? null : record.Path,
      }));
    }
  }

  // pg_stat_statements, read before the measured boot (statements-cold-start.json), at the
  // measured window's start, at a drive's load span's end, at the measured load's end and after
  // the tail (statements.json), each with its record of the extension's own state beside it.
  // Nothing resets it in a run, so each read holds every entry's counters since the entry started,
  // the first boot's among them, and a span's statements are the difference of the reads at its
  // ends: the cold phase's from the read before the measured boot to the one at the measured
  // window's start, the measured window's from that one to the tail's end, and the whole window's
  // from the read before the measured boot to the tail's end. The cold phase's and the whole
  // window's are reported and decide no check.
  const coldStartRead = readStatementsRead(dir, "statements-cold-start.json");
  const measuredStartRead = readStatementsRead(
    dir,
    "statements-measured-start.json",
    run.cold_load_end_us
  );
  const loadSpanEndRead = readStatementsRead(dir, `statements-${LOAD_SPAN_END}.json`);
  const measuredEndRead = readStatementsRead(dir, "statements-measured-end.json");
  const wholeWindowRead = readStatementsRead(dir, "statements.json");
  const statementRows = wholeWindowRead.rows ?? [];
  const coldStartRows = coldStartRead.rows;
  const measuredStartRows = measuredStartRead.rows;
  for (const [name, rows] of [
    ["statements-cold-start.json", coldStartRows],
    ["statements-measured-start.json", measuredStartRows],
    ["statements-measured-end.json", measuredEndRead.rows],
  ] as const) {
    if (rows === null) {
      evidenceFailures.push(
        `${name} is missing: the phases' statement statistics cannot be told apart`
      );
    }
  }
  if (coldCase === null && loadSpanEndRead.rows === null) {
    evidenceFailures.push(
      `statements-${LOAD_SPAN_END}.json is missing: the run holds no read of pg_stat_statements at the load span's end`
    );
  }
  const phaseStatements: Record<RunPhase, StatementRow[]> = {
    cold:
      coldStartRows === null || measuredStartRows === null
        ? []
        : statementDelta(measuredStartRows, coldStartRows),
    measured: measuredStartRows === null ? [] : statementDelta(statementRows, measuredStartRows),
  };
  const windowStatements =
    coldStartRows === null ? [] : statementDelta(statementRows, coldStartRows);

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
  const suspects = unidentifiedCounted;
  const msPerTick = clockTicksPerSecond === null ? null : 1000 / clockTicksPerSecond;
  // CPU between a first and a last sighting; one sighting spans no time, so its CPU is unknown.
  const cpuMs = (first: number | null, last: number | null, sightings: number) =>
    msPerTick === null || first === null || last === null || sightings < 2
      ? "unknown"
      : (last - first) * msPerTick;
  const txKey = (tx: Transaction) => tx.key;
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
      tx.vxid === "" || tx.gaps > 0 || tx.afterFirstUs === null
        ? 0
        : Math.max(0, tx.lastSeenUs - tx.afterFirstUs);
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
  const pauseBounds = new Map(
    nodePauses.node_pauses.flatMap((pause) =>
      pause.hidden
        .filter((tx) => tx.lifetime_upper_bound_ms > LONG_US / 1000)
        .map((tx) => [tx.key, { ...tx, pause: pause.ended }] as const)
    )
  );
  const marginPauseBounds = new Map(
    nodePauses.node_pauses.flatMap((pause) => pause.hidden.map((tx) => [tx.key, tx] as const))
  );
  const r3MeaningEvidence = new Map<
    string,
    {
      paths: Set<string>;
      ended: "commit" | "rollback" | "unknown";
    }
  >();
  for (const reading of [r3Cold, r3]) {
    for (const line of [
      ...(reading.verdict?.Records ?? []),
      ...(reading.verdict?.Coverage ?? []),
      ...(reading.verdict?.Transactions ?? []),
    ]) {
      const id = member(line, "Tx");
      if (typeof id !== "string") continue;
      const evidence = r3MeaningEvidence.get(id) ?? {
        paths: new Set<string>(),
        ended: "unknown" as const,
      };
      const path = member(line, "Path");
      if (typeof path === "string" && path !== "") evidence.paths.add(path);
      const end = member(line, "End");
      if (end === "commit" || end === "rollback") evidence.ended = end;
      r3MeaningEvidence.set(id, evidence);
    }
  }
  const attributionByKey = new Map<string, MeaningAttribution>();
  const meaningAttribution = (judgement: Judged): MeaningAttribution => {
    const key = txKey(judgement.tx);
    const known = attributionByKey.get(key);
    if (known !== undefined) return known;
    const tx = judgement.tx;
    const r3Evidence = r3MeaningEvidence.get(`${tx.pid}@${tx.backendStartUs}#${tx.vxid}`);
    const confirmed = r3ByKey.get(key);
    const hasEndLength =
      confirmed?.Ended === true &&
      Number.isSafeInteger(confirmed.LengthMs) &&
      confirmed.LengthMs > 0;
    // R3 lengths are integer milliseconds. Include their sub-millisecond recording uncertainty.
    const boundUs = hasEndLength
      ? ((confirmed?.LengthMs ?? 0) + 1) * 1000
      : judgement.upperUs === null
        ? null
        : Math.max(
            judgement.upperUs,
            Math.ceil((marginPauseBounds.get(key)?.lifetime_upper_bound_ms ?? 0) * 1000)
          );
    const answer: MeaningAttribution = {
      excluded: false,
      tie: null,
      reason: "no approved meaning-opening evidence",
      caller: null,
      ended: r3Evidence?.ended ?? "unknown",
      opening_proved: false,
      meaning_statement_proved: false,
      transaction_bound_ms: boundUs === null ? null : boundUs / 1000,
      transaction_bound_source: hasEndLength
        ? "R3 end-line length plus 1 ms recording precision"
        : boundUs === null
          ? null
          : "sampled lifetime upper bound",
      statement_least_duration_ms: null,
      outside_statement_upper_bound_ms: null,
      outside_statement_limit_ms:
        coldCase?.case === "failover" && judgement.phase === "measured" ? 2500 : 5000,
      statement_runs: [],
    };
    if (r3Evidence !== undefined) {
      for (const path of r3Evidence.paths) {
        const opening = meaningOpening(path);
        if (opening !== null) {
          answer.opening_proved = true;
          answer.tie = "R3 stack";
          answer.caller = opening.caller;
          answer.path = path;
          break;
        }
      }
    }
    if (meaningCatalog.catalog === null) {
      answer.reason = meaningCatalog.reason ?? "meaning catalog is unavailable";
    } else if (
      judgement.activity !== tx.interior ||
      judgement.activity.activeStatements.size === 0
    ) {
      answer.reason =
        "no active statement query_id and query_start in an interior transaction sighting";
    } else {
      // The catalog's configured statement bound, which its reader holds at or under 15 s.
      const statementBoundUs = (meaningCatalog.catalog.meaning_statement_bound_ms ?? 0) * 1000;
      const runs = [...judgement.activity.activeStatements.values()].sort(
        (a, b) => a.queryStartUs - b.queryStartUs
      );
      for (const run of runs) {
        const entries = catalogByQueryId.get(run.queryId);
        if (
          entries === undefined ||
          entries.length === 0 ||
          entries.some((entry) => entry.opened_by !== "beginMeaningScan")
        )
          continue;
        // The accepted node pauses' time between the run's statement deadline (its query_start
        // plus the catalog's statement bound) and its last active sighting, which the bound check
        // allows: statement_timeout fires at that fixed wall time, so only a pause from there on
        // can delay its cancel. A pause before the deadline or after the run counts nothing.
        const deadlineUs = run.queryStartUs + statementBoundUs;
        const pausedUs = nodePauses.node_pauses.reduce(
          (sum, pause) =>
            sum +
            Math.max(
              0,
              Math.min(pause.ended_us, run.lastActiveUs) - Math.max(pause.started_us, deadlineUs)
            ),
          0
        );
        answer.statement_runs.push({
          query_id: run.queryId,
          query_start_us: run.queryStartUs,
          last_active_us: run.lastActiveUs,
          least_duration_ms: Math.floor(run.lastActiveUs - run.queryStartUs) / 1000,
          accepted_pause_ms: Math.ceil(pausedUs) / 1000,
          callers: [...new Set(entries.map((entry) => entry.function))],
          text_sha256s: [...new Set(entries.map((entry) => entry.text_sha256))],
        });
      }
      answer.meaning_statement_proved = answer.statement_runs.length > 0;
      if (!answer.meaning_statement_proved) {
        answer.reason =
          "the sampled query_id is absent from an unambiguous beginMeaningScan catalog entry";
      } else if (r3Evidence !== undefined && !answer.opening_proved) {
        answer.reason = "R3 has a line, but its path does not prove the beginMeaningScan opening";
      } else {
        if (r3Evidence === undefined) {
          answer.opening_proved = true;
          answer.tie = "catalog query_id";
          const callers = [...new Set(answer.statement_runs.flatMap((run) => run.callers))];
          answer.caller = callers.length === 1 ? (callers[0] ?? null) : null;
        }
        let leastUs = 0;
        let previousEnd = Number.NEGATIVE_INFINITY;
        let overlaps = false;
        for (const run of answer.statement_runs) {
          if (run.query_start_us < previousEnd || run.last_active_us < run.query_start_us)
            overlaps = true;
          previousEnd = run.last_active_us;
          leastUs += Math.floor(run.last_active_us - run.query_start_us);
        }
        answer.statement_least_duration_ms = leastUs / 1000;
        // A run's least duration may pass the catalog's configured statement bound only by the
        // accepted node-pause time from its deadline on and the sampling slack: a run longer than
        // that is no statement under that bound, whatever its timeout reads.
        const overBound = answer.statement_runs.find(
          (run) =>
            run.last_active_us - run.query_start_us >
            statementBoundUs + run.accepted_pause_ms * 1000 + MEANING_STATEMENT_SLACK_US
        );
        if (overlaps)
          answer.reason = "meaning statement intervals overlap or have invalid timestamps";
        else if (overBound !== undefined)
          answer.reason = `a meaning statement run's least duration of ${overBound.least_duration_ms} ms exceeds the ${statementBoundUs / 1000} ms statement bound plus ${overBound.accepted_pause_ms} ms of accepted node pause inside it and ${MEANING_STATEMENT_SLACK_US / 1000} ms of sampling slack, so it is no statement under that bound`;
        else if (boundUs === null)
          answer.reason = "the transaction has no known length or lifetime upper bound";
        else if (leastUs > boundUs)
          answer.reason = "statement duration exceeds the transaction's upper bound";
        else {
          const outsideUs = boundUs - leastUs;
          answer.outside_statement_upper_bound_ms = outsideUs / 1000;
          if (outsideUs >= answer.outside_statement_limit_ms * 1000)
            answer.reason = `time outside the meaning statement is not below ${answer.outside_statement_limit_ms} ms`;
          else {
            answer.excluded = true;
            answer.reason =
              "opening, catalog statement and outside-statement bound satisfy Verification v18";
          }
        }
      }
    }
    attributionByKey.set(key, answer);
    return answer;
  };
  const meaningTransaction = (judgement: Judged) => meaningAttribution(judgement).excluded;
  const transactionLine = (into: string[], line: string, meaning: boolean) => {
    // Only c-cold-index changes. The normal drive's R1/moved-wait checks remain unchanged.
    if (coldCase !== null && meaning) return;
    into.push(line);
  };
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
      node_pause_lifetime_upper_bound: pauseBounds.get(txKey(tx)) ?? null,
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
    const calls = callsOf(windowStatements, def, index);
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
  // saw wait on its holder as the samples and R3 saw it; none where the run drove no phase.
  const waits: WaitReport[] = (drivesRan ? run.inputs.lock_waits.sites : []).map(
    ({ id, lock, base_bound, read_witness }) => {
      const record = lockWaits?.waits.find((candidate) => candidate.id === id) ?? null;
      const site = SITES.find((candidate) => candidate.id === id);
      const problems =
        record === null
          ? [`the lock-wait phase holds no record of it${lockWaits === null ? " (no phase)" : ""}`]
          : waitProblems(record, run.inputs.lock_waits, expect === "head");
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
        if (
          judgement !== undefined &&
          (longest === undefined || judgement.lowerUs > longest.lowerUs)
        )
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
        contention:
          record === null
            ? null
            : contentionVerdict(record.contention_drive ?? record, read_witness, expect === "head"),
        base_bound: base_bound ?? null,
      };
    }
  );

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
    node_pause_lifetime_upper_bound: (NodePause["hidden"][number] & { pause: string }) | null;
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
    node_pause_lifetime_upper_bound: pauseBounds.get(txKey(tx)) ?? null,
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
  for (const judgement of judged) {
    if (
      target(judgement) ||
      judgement.phase !== "measured" ||
      (judgement.verdict === "5 s or less" && !pauseBounds.has(txKey(judgement.tx)))
    )
      continue;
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
      (judgement) =>
        judgement.verdict !== "5 s or less" ||
        r3ByKey.has(txKey(judgement.tx)) ||
        pauseBounds.has(txKey(judgement.tx))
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
      node_pause_lifetime_upper_bound: pauseBounds.get(key) ?? null,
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
  const coldPaths: Record<
    string,
    { transactions: number; over_5s: number; longest_open_at_least_ms: number }
  > = {};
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
  // there, but for those a cold case lists apart as the deliberate outage's (cold_case.r3_outage),
  // and the rows there that name no transaction. The measured window's verdict does not read them,
  // and each leaves the cold phase's transactions not proven within 5 s.
  const coldSuspects = suspects.filter((row) => row.atUs < measuredStart);
  const coldUnknown = {
    r3_coverage: r3Cold.kept.coverage,
    r3_gaps: r3Cold.kept.gaps,
    r3_problems: r3Cold.problems,
    rows_naming_none_unsettled: coldSuspects.map((row) => ({
      pid: row.pid,
      at: isoOf(row.atUs),
      vxid: row.vxid === "" ? null : row.vxid,
      reported_xact_start: row.xactStartUs === null ? null : isoOf(row.xactStartUs),
    })),
    not_judged_against_5s: coldInventory.filter((entry) => entry.sampled === "indeterminate")
      .length,
  };
  if (
    coldUnknown.r3_coverage.length +
      coldUnknown.r3_gaps.length +
      coldUnknown.r3_problems.length +
      coldSuspects.length +
      coldUnknown.not_judged_against_5s >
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
    meaning_catalog_generation: run.meaning_catalog_generation ?? null,
    postgres_started: coldStart === undefined ? null : isoOf(coldStart.postmaster_start_us),
    postgres_restarted_since_the_first_boot:
      coldStart === undefined ? null : coldStart.postmaster_start_us > run.boot1_start_us,
    before_it: [
      "the fixture's copy (create database ... strategy file_copy), which writes every file of the run's database through the operating system's page cache",
      "the first boot: its migrations, its pre-serving fills, the leased fill passes it ran to their end and a background search index build it started, run to its end (fills.json), and the preflight's reads",
      "pg_buffercache's read of shared_buffers' buffer headers (cache-state-cold-start.json), which moves no page, and a read of pg_stat_statements from its own database (statements-cold-start.json)",
    ],
    page_cache:
      "not controlled: the drive runs unprivileged, drops no cache and reads no residency of the operating system's page cache",
    shared_buffers: Object.fromEntries(
      cacheLabels.map((label) => [label, cacheStates.get(label) ?? null])
    ),
  };

  // The cache pressure the measured window ran under: embeddings_cosine at least 2.58 times
  // shared_buffers with track_io_timing on, the share of that index's block accesses read from
  // outside the buffer cache, and the embedding commit's time per block read from a valid pair of
  // reads, beside production's from its own pair. A drive's arms compare the share and the time
  // per block read over the load span, from the measured window's start to the reads at its end,
  // and the whole measured window's stand beside them. Every rule of them holds over the load span
  // and over the whole window, but at a base (and a reverted control, driven as the base is),
  // whose rules hold over its load span alone (wholeWindowRules). A cold case's span is its window.
  const pressureBytes =
    (coldStart?.index_statio ?? []).find((row) => row.index === PRESSURE_INDEX)?.bytes ?? null;
  const postgresContainer = postgresContainerReport(dir, pressureBytes, settings?.debug_io_direct);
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
  const wholeWindowRules = coldCase !== null || (expect !== "baseline" && expect !== "reverted");
  const measuredShares = (cacheStates.get("measured-end")?.index_statio ?? []).map((row) =>
    indexShare(
      cacheStates.get("measured-start"),
      cacheStates.get("measured-end"),
      row.index,
      "measured-end"
    )
  );
  const share = indexShare(
    cacheStates.get("measured-start"),
    cacheStates.get("measured-end"),
    PRESSURE_INDEX,
    "measured-end"
  );
  if (!share.valid && wholeWindowRules) {
    evidenceFailures.push(
      `the measured window gives no share of ${PRESSURE_INDEX}'s block accesses read from outside the buffer cache: ${share.problems.join("; ")}`
    );
  }
  const windowPair = embeddingCommitPair(
    measuredStartRead,
    failoverPair ? wholeWindowRead : measuredEndRead,
    {
      before: "the measured window's start (statements-measured-start.json)",
      after: failoverPair
        ? "the judged window's end, after the tail (statements.json)"
        : "the measured load's end (statements-measured-end.json)",
    }
  );
  if (!windowPair.valid && wholeWindowRules) {
    evidenceFailures.push(
      `the measured window has no valid pair of reads of the embedding commit's statement, so it gives no time per block read: ${windowPair.problems.join("; ")}`
    );
  }
  const spanShares =
    coldCase !== null
      ? measuredShares
      : (cacheStates.get(LOAD_SPAN_END)?.index_statio ?? []).map((row) =>
          indexShare(
            cacheStates.get("measured-start"),
            cacheStates.get(LOAD_SPAN_END),
            row.index,
            LOAD_SPAN_END
          )
        );
  const spanShare =
    coldCase !== null
      ? share
      : indexShare(
          cacheStates.get("measured-start"),
          cacheStates.get(LOAD_SPAN_END),
          PRESSURE_INDEX,
          LOAD_SPAN_END
        );
  if (coldCase === null && !spanShare.valid) {
    evidenceFailures.push(
      `the load span gives no share of ${PRESSURE_INDEX}'s block accesses read from outside the buffer cache: ${spanShare.problems.join("; ")}`
    );
  }
  const spanPair =
    coldCase !== null
      ? windowPair
      : embeddingCommitPair(measuredStartRead, loadSpanEndRead, {
          before: "the measured window's start (statements-measured-start.json)",
          after: `the load span's end (statements-${LOAD_SPAN_END}.json)`,
        });
  if (coldCase === null && !spanPair.valid) {
    evidenceFailures.push(
      `the load span has no valid pair of reads of the embedding commit's statement, so it gives no time per block read: ${spanPair.problems.join("; ")}`
    );
  }
  const productionPair =
    production === null
      ? null
      : statementPair([production.before], [production.after], {
          before: `production's read at ${production.at[0]}`,
          after: `production's read at ${production.at[1]}`,
        });
  const spanMs = spanPair.ms_per_block_read;
  const windowMs = windowPair.ms_per_block_read;
  const productionMs = productionPair?.ms_per_block_read ?? null;
  // Whether the drive's storage is slower per block read than production's, the same, or faster:
  // over the load span, the span the arms compare (storage), and over the whole measured window.
  const storageOf = (ms: number | null): "slower" | "same" | "faster" | "unknown" =>
    ms === null || productionMs === null
      ? "unknown"
      : ms > productionMs
        ? "slower"
        : ms === productionMs
          ? "same"
          : "faster";
  const storage = storageOf(spanMs);
  const windowStorage = storageOf(windowMs);
  // The base run a head run is compared with: its inputs but the lock-wait phase's
  // (inputsDiffer), its machine (resourcesDiffer) and its PostgreSQL settings must be this run's,
  // and its load span's share and time per block read (a cold case's: its window's) stand beside
  // this one's.
  // A meaning catalog generator reads the run's database after the first boot and before the
  // measured boot, so it can warm what the cold phase and the measured window start from. Only a
  // head whose record says ran false is not held to the base's read-share floor for it; a missing
  // record or a ran that is not a boolean is unknown. A head that ran one is held to the floor
  // unless both arms hold complete, successful runs of the same command (catalogGenerationOf's
  // complete): a base run that failed, or that records no block counts, is no equal preparation.
  const generation = catalogGenerationOf(run.meaning_catalog_generation);
  let comparedGeneration: ReturnType<typeof catalogGenerationOf> | null = null;
  let compared: {
    dir: string;
    same: Record<string, boolean>;
    inputs_differ: string[] | null;
    resources_differ: string[] | null;
    pressure: unknown;
    postgres_container: unknown;
    meaning_catalog_generation: ReturnType<typeof catalogGenerationOf>;
  } | null = null;
  if (comparedDir !== undefined) {
    const theirInputs = readIfPresent(`${comparedDir}/inputs.json`);
    const inputsApart =
      theirInputs === undefined
        ? null
        : inputsDiffer(
            parseJSON(readIfPresent(`${dir}/inputs.json`) ?? "null"),
            parseJSON(theirInputs)
          );
    // The machine is the compared run's where resourcesDiffer holds no field apart: its online
    // processors may differ where both name the same CPU model.
    const ourResources = readIfPresent(`${dir}/resources.json`);
    const theirResources = readIfPresent(`${comparedDir}/resources.json`);
    const resourcesApart =
      ourResources === undefined || theirResources === undefined
        ? null
        : resourcesDiffer(parseJSON(ourResources), parseJSON(theirResources)).map(
            ({ field }) => field
          );
    const theirSettings = readIfPresent(`${comparedDir}/postgres-settings.json`);
    const same: Record<string, boolean> = {
      "inputs.json": inputsApart !== null && inputsApart.length === 0,
      "resources.json": resourcesApart !== null && resourcesApart.length === 0,
      "postgres-settings.json":
        theirSettings !== undefined &&
        theirSettings === readIfPresent(`${dir}/postgres-settings.json`),
    };
    const theirText = readIfPresent(`${comparedDir}/analysis.json`);
    const theirs: unknown = theirText === undefined ? null : JSON.parse(theirText);
    const theirRunText = readIfPresent(`${comparedDir}/run.json`);
    const theirRun =
      theirRunText === undefined ? null : (parseJSON(theirRunText) as Partial<Run> | null);
    comparedGeneration = catalogGenerationOf(theirRun?.meaning_catalog_generation);
    compared = {
      dir: comparedDir,
      same,
      inputs_differ: inputsApart,
      resources_differ: resourcesApart,
      postgres_container: member(theirs, "postgres_container"),
      pressure:
        theirs !== null && typeof theirs === "object" && "pressure" in theirs
          ? theirs.pressure
          : null,
      meaning_catalog_generation: comparedGeneration,
    };
  }
  // The recipe's own generator is a wrapper whose bytes name its test binary's path, not that
  // binary's content, so the test binary it runs (by sha256) is part of "the same command".
  const equalPreparation =
    generation.complete &&
    comparedGeneration?.complete === true &&
    comparedGeneration.command_sha256 === generation.command_sha256 &&
    comparedGeneration.test_binary_sha256 === generation.test_binary_sha256;
  const generationFloorReason =
    generation.ran === false || equalPreparation
      ? null
      : generation.ran === null
        ? generation.recorded
          ? "the head's run records a meaning catalog generation whose ran is neither true nor false, so it may have run one the compared base did not"
          : "the head's run records no meaning catalog generation, so it may have run one the compared base did not"
        : comparedGeneration?.ran === false
          ? "the head ran a meaning catalog generator against its database before the measured boot that the compared base did not run"
          : comparedGeneration?.ran !== true
            ? "the head ran a meaning catalog generator against its database before the measured boot that the compared base is not shown to have run"
            : "the head ran a meaning catalog generator against its database before the measured boot, and the head and the compared base do not both hold a complete, successful run of the same command (ran true, status 0, its sha256 and any test binary's, and block counts before and after)";
  const generationFloorBinds = generationFloorReason !== null;
  const pressure = {
    index: PRESSURE_INDEX,
    embedding_commit_concurrency: {
      maximum_active_backends: Math.max(0, ...commitConcurrency.keys()),
      samples_by_active_backends: Object.fromEntries(
        [...commitConcurrency].sort((a, b) => a[0] - b[0])
      ),
    },
    index_bytes: pressureBytes,
    shared_buffers_bytes: buffersBytes,
    index_to_shared_buffers:
      pressureBytes === null || !buffersBytes ? null : pressureBytes / buffersBytes,
    required_index_to_shared_buffers: PRESSURE_INDEX_RATIO,
    track_io_timing: settings?.track_io_timing ?? null,
    cache_preparation:
      run.inputs.cache_preparation === undefined
        ? null
        : { ...run.inputs.cache_preparation, meaning_catalog_generation: generation },
    meaning_catalog_floor: {
      binds: generationFloorBinds,
      reason: generationFloorReason,
      equal_preparation: equalPreparation,
      floor: PRESSURE_READ_SHARE_FLOOR,
      head: generation,
      compared_base: comparedGeneration,
    },
    load_span:
      coldCase !== null
        ? null
        : {
            from: isoOf(cacheStates.get("measured-start")?.taken_us ?? measuredStart),
            to: isoOf(cacheStates.get(LOAD_SPAN_END)?.taken_us ?? loadSpanEnd),
            read_share: spanShare,
            base_floor: PRESSURE_READ_SHARE_FLOOR,
            every_index: spanShares,
          },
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
      load_span: coldCase === null ? spanPair : null,
      measured_window: windowPair,
      production:
        production === null
          ? null
          : {
              file: productionPath,
              sha256: production.sha256,
              sources: production.sources,
              reads_at: production.at,
              pair: productionPair,
            },
      // The load span's against production's (a cold case's window's), and the whole window's.
      storage,
      measured_window_storage: windowStorage,
    },
    hnsw_insert_cost: {
      production_reported: {
        shared_blk_read_ms: PRODUCTION_HNSW_INSERT.shared_blk_read_s * 1000,
        rows: PRODUCTION_HNSW_INSERT.rows,
        shared_blk_read_ms_per_row:
          (PRODUCTION_HNSW_INSERT.shared_blk_read_s * 1000) / PRODUCTION_HNSW_INSERT.rows,
      },
      load_span:
        coldCase !== null
          ? null
          : {
              elapsed_ms_per_row: spanPair.elapsed_ms_per_row,
              shared_blk_read_ms_per_row: spanPair.shared_blk_read_ms_per_row,
              shared_blks_read_per_row: spanPair.shared_blks_read_per_row,
              shared_blks_hit_per_row: spanPair.shared_blks_hit_per_row,
              rows_per_call: spanPair.rows_per_call,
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
      // The cold phase's entries, the read at the measured window's start less the one before the
      // measured boot (phaseStatements.cold), which decide no check.
      cold_phase: (embeddingCommitRows(phaseStatements.cold) ?? []).map(statementCost),
      // The lock-wait phase runs inside the measured load, so what follows its end is the tail.
      tail: embeddingCommitPair(measuredEndRead, wholeWindowRead, {
        before: "the measured load's end (statements-measured-end.json)",
        after: "the tail's end (statements.json)",
      }),
    },
    compared_run: compared,
  };

  failures.push(...evidenceFailures);
  // A cold case's own record, kept whole: the stop under the measured load, the page-cache hint,
  // the start's recovery lines, Dispatch's reconnection and what the load got on each side of
  // it. A record it lacks leaves the case incomplete, whatever its transactions show.
  const caseIncomplete: string[] = [...recoveryProblems, ...admissionProblems];
  if (coldCase?.case === "failover") {
    const primeText = readIfPresent(`${dir}/prime.json`);
    const prime = primeText === undefined ? null : parseJSON(primeText);
    if (
      coldCase.primed_calls !== 0 ||
      member(prime, "primed") !== false ||
      member(prime, "not_run") !== true
    )
      caseIncomplete.push(
        "the emulated failover ran a priming/planning warm-up or did not record its omission"
      );
    if (
      !existsSync(`${dir}/load/setup/summary.json`) ||
      !existsSync(`${dir}/load/setup/requests.ndjson.gz`)
    )
      caseIncomplete.push(
        "the emulated failover did not retain its pre-crash setup load and requests"
      );
  }
  const caseServerErrors: string[] = [];
  let caseReport: Record<string, unknown> | null = null;
  if (coldCase !== null) {
    const residencyText = readIfPresent(`${dir}/${coldCase.residency}`);
    const residency =
      residencyText === undefined
        ? null
        : (parseJSON(residencyText) as Record<string, unknown> | null);
    const database = member(residency, "database");
    const files = member(database, "files");
    if (residency === null) {
      caseIncomplete.push(`${coldCase.residency} is missing: the run records no page-cache drop`);
    } else if (member(residency, "applied") !== true || typeof files !== "number" || !(files > 0)) {
      caseIncomplete.push(
        `${coldCase.residency} records no page-cache write-back and hint applied to every file of the database`
      );
    } else if (member(database, "unmeasured_files") !== 0) {
      caseIncomplete.push(
        `${coldCase.residency} leaves files of the database without a mincore reading`
      );
    } else {
      // The hint is only a request: a database whose pages the page cache still holds is no cold
      // start. A hundredth of its pages, the remainder the hint leaves, is allowed.
      const pages = Number(member(database, "pages") ?? 0);
      const left = Number(member(database, "resident_after") ?? 0);
      if (left > pages / 100) {
        caseIncomplete.push(
          `the page cache still held ${left} of the database's ${pages} pages after the hint (${coldCase.residency})`
        );
      }
    }
    const recovery = readIfPresent(`${dir}/${coldCase.recovery}`) ?? null;
    const recoveryLines =
      recovery === null ? [] : recovery.split("\n").filter((line) => line.trim() !== "");
    const crashed =
      recoveryLines.some((line) =>
        /database system was (interrupted|not properly shut down)/.test(line)
      ) && recoveryLines.some((line) => /automatic recovery in progress/.test(line));
    const cleanStart = recoveryLines.some((line) => /database system was shut down at/.test(line));
    if (recovery === null) {
      caseIncomplete.push(
        `${coldCase.recovery} is missing: the run records no log line of the start`
      );
    } else if (coldCase.case === "failover" && !crashed) {
      caseIncomplete.push(
        `${coldCase.recovery} holds no crash recovery line of the start, so the failover's stop is not shown to have skipped its shutdown checkpoint`
      );
    } else if (coldCase.case === "restart" && (!cleanStart || crashed)) {
      caseIncomplete.push(
        `${coldCase.recovery} holds no clean shutdown line of the start, so the restart is not shown to have stopped cleanly`
      );
    }
    if (
      coldCase.case === "failover" &&
      recoverySnapshot !== null &&
      residency !== null &&
      member(residency, "applied") === true
    ) {
      const named = member(residency, "named_relations") as
        | { relation: string; filenode: string }[]
        | undefined;
      const relationFiles = member(residency, "relation_files") as
        | {
            relation: string;
            file: string;
            pages: number;
            resident_before: number | null;
            resident_after: number | null;
          }[]
        | undefined;
      if (
        !Array.isArray(named) ||
        !Array.isArray(relationFiles) ||
        !Array.isArray(recoverySnapshot.relations) ||
        canonical(named.map((entry) => `${entry.relation}:${entry.filenode}`).sort()) !==
          canonical(
            recoverySnapshot.relations.map((entry) => `${entry.relation}:${entry.filenode}`).sort()
          ) ||
        named.some((entry) => {
          const files = relationFiles.filter((file) => file.relation === entry.relation);
          const tally = member(member(residency, "relations"), entry.relation);
          return (
            files.length === 0 ||
            member(tally, "files") !== files.length ||
            member(tally, "pages") !== files.reduce((sum, file) => sum + file.pages, 0) ||
            member(tally, "unmeasured_files") !== 0 ||
            member(tally, "resident_after") !== 0
          );
        }) ||
        relationFiles.some(
          (file) =>
            file.resident_after !== 0 ||
            typeof file.resident_before !== "number" ||
            !Number.isFinite(file.resident_before) ||
            !Number.isInteger(file.pages) ||
            file.pages < 0 ||
            typeof file.file !== "string"
        )
      )
        caseIncomplete.push(
          "mincore does not show every named embeddings/index and document_search/GIN file out of the page cache before the start"
        );
    }
    if (
      coldCase.case !== "failover" &&
      !(run.load_start_us < coldCase.stop_us && coldCase.stop_us < run.load_end_us)
    ) {
      caseIncomplete.push(
        "the stop did not fall inside the measured load, so it was not made under load"
      );
    }
    if (
      !(
        coldCase.stop_us <= coldCase.stopped_us &&
        coldCase.stopped_us <= coldCase.postmaster_start_us &&
        coldCase.postmaster_start_us <= coldCase.statements_start_us
      )
    ) {
      caseIncomplete.push(
        "the stop, the start and the first statement read are not recorded in order"
      );
    }
    // The barrier that keeps the window's pair whole: the stub embedder paused before the stop and
    // resumed only after the baseline read (statements-measured-start.json), so no embedding commit,
    // which needs its vectors, can land between the read before the stop and that baseline. The
    // baseline's commit entries must count the read before the stop's calls, where an entry kept its
    // stats_since across the stop, and the no-row execution that primed it, and nothing more.
    const paused = coldCase.embedder_paused_us;
    const resumed = coldCase.embedder_resumed_us;
    if (
      typeof paused !== "number" ||
      typeof resumed !== "number" ||
      !(paused <= coldCase.stop_us && resumed >= coldCase.statements_start_us)
    ) {
      caseIncomplete.push(
        "the stub embedder is not recorded paused before the stop and resumed after the window's first read, so an embedding commit can have landed before that read"
      );
    }
    const beforeStop = topLevelCommitRows(readStatements(`${dir}/statements-before-stop.json`));
    const baseline = topLevelCommitRows(measuredStartRows);
    let landedBeforeBaseline: number | null = null;
    if (beforeStop === null || baseline === null) {
      caseIncomplete.push(
        "statements-before-stop.json or statements-measured-start.json is missing, so no embedding commit is shown absent between the stop and the window's first read"
      );
    } else {
      const keyOf = (row: StatementRow) =>
        `${row.queryid}/${row.userid}/${row.dbid}/${row.toplevel}`;
      const kept = new Map(beforeStop.map((row) => [keyOf(row), row]));
      landedBeforeBaseline = -(coldCase.primed_calls ?? 0);
      for (const row of baseline) {
        const was = kept.get(keyOf(row));
        landedBeforeBaseline +=
          Number(row.calls ?? 0) -
          (was !== undefined && was.stats_since === row.stats_since ? Number(was.calls ?? 0) : 0);
      }
      if (coldCase.case !== "failover" && landedBeforeBaseline > 0) {
        caseIncomplete.push(
          `the window's first read counts ${landedBeforeBaseline} more embedding commit calls than the read before the stop and the priming, so a commit landed before it, which the window's pair would hide`
        );
      }
    }
    const reconnected = coldCase.reconnected_us;
    if (reconnected === null || !(reconnected >= coldCase.postmaster_start_us)) {
      caseIncomplete.push(
        "Dispatch is not recorded answering /healthz with its database again after the start"
      );
    }
    // The load across the stop: what failed before Dispatch reconnected is the outage's; a 5xx or
    // no answer to a request sent after it is the head's.
    const outageFailed: Record<string, number> = {};
    const afterFailed: Record<string, number> = {};
    let requestsRead = false;
    if (existsSync(`${dir}/load/measured/requests.ndjson.gz`)) {
      requestsRead = true;
      for await (const line of gzipLines(`${dir}/load/measured/requests.ndjson.gz`)) {
        const request = parseJSON(line) as {
          kind?: string;
          sent_us?: number;
          status?: number;
        } | null;
        if (request === null || typeof request.sent_us !== "number") continue;
        const status = request.status ?? 0;
        if (status !== 0 && status < 500) continue;
        const tally =
          reconnected !== null && request.sent_us >= reconnected ? afterFailed : outageFailed;
        tally[request.kind ?? "unknown"] = (tally[request.kind ?? "unknown"] ?? 0) + 1;
      }
    } else {
      caseIncomplete.push(
        "load/measured/requests.ndjson.gz is missing: the load's answers across the stop are not known"
      );
    }
    for (const [kind, count] of Object.entries(afterFailed)) {
      caseServerErrors.push(
        `${kind}: ${count} answers of 5xx or none to requests sent after Dispatch reconnected`
      );
    }
    if (Object.keys(outageFailed).length > 0) {
      notes.push(
        `the measured load's requests that got a 5xx or no answer before Dispatch reconnected, the outage's: ${JSON.stringify(outageFailed)}`
      );
    }
    // The cold long transaction: an embedding commit of the window after the start that the
    // samples saw open past 5 s or that R3 confirmed long. The control must show one; the head
    // fails on one.
    const embeddingCommit = PATHS.findIndex((path) => path.id === "embedding-commit");
    const coldLong = [
      ...judged
        .filter(
          (judgement) =>
            judgement.phase === "measured" &&
            judgement.path === embeddingCommit &&
            judgement.verdict === "over 5 s"
        )
        .map(
          (judgement) =>
            `sampled: pid ${judgement.tx.pid}, vxid ${judgement.tx.vxid}, open at least ${judgement.lowerUs / 1000} ms`
        ),
      ...[...r3.byKey]
        .filter(([key]) => {
          const judgement = judgedByKey.get(key);
          return (
            judgement !== undefined &&
            judgement.path === embeddingCommit &&
            judgement.phase === "measured"
          );
        })
        .map(([, confirmed]) => `R3 confirmed: ${confirmed.Tx}, ${confirmed.AgeMs} ms`),
    ];
    if (expect === "control" && coldLong.length === 0) {
      failures.push(
        "the control did not reproduce the cold long transaction: no embedding commit after PostgreSQL's start was seen open past 5 s or confirmed long by R3"
      );
    }
    // A restart's admission: when its session connected and when the release came, each from
    // ready_us, and each sampler's first answer after the start, from ready_us and from the release.
    let admission: Record<string, unknown> | null = null;
    if (coldCase.case === "restart") {
      const ready = coldCase.ready_us ?? coldCase.postmaster_start_us;
      const release = coldCase.client_release_us;
      const connected = restartAdmission?.backend_start_us;
      const since = (from: number | undefined, to: number | undefined) =>
        typeof from === "number" && typeof to === "number" ? (to - from) / 1000 : null;
      admission = {
        record: admissionName ?? null,
        start_side_from: releasedByBarrier ? "client_release_us" : "ready_us",
        session_pid: restartAdmission?.pid ?? null,
        session_connected: typeof connected === "number" ? isoOf(connected) : null,
        ready_to_session_ms: since(ready, connected),
        release: typeof release === "number" ? isoOf(release) : null,
        ready_to_release_ms: since(ready, release),
        first_answers: (
          [
            ["activity sampler", pacedActivity],
            ["clock sampler", clockSamples?.samples ?? []],
            ["lock sampler", lockSamples?.samples ?? []],
          ] as const
        ).map(([sampler, samples]) => {
          const answered = samples.find((sample) => sample[3] >= coldCase.postmaster_start_us)?.[3];
          return {
            sampler,
            answered: answered === undefined ? null : isoOf(answered),
            after_ready_ms: since(ready, answered),
            after_release_ms: since(release, answered),
          };
        }),
        problems: admissionProblems,
      };
    }
    caseReport = {
      case: coldCase.case,
      interpretation:
        coldCase.case === "failover"
          ? "owner's accepted emulation stand-in; not an observed Cloud SQL failover"
          : "database restart",
      recovery_snapshot: recoverySnapshot,
      admission,
      judged_window: { from: isoOf(coldCase.postmaster_start_us), to: isoOf(windowEnd) },
      failover_margin_ms: coldCase.case === "failover" ? 2500 : null,
      relation_cases:
        recoverySnapshot === null
          ? null
          : {
              hnsw_insert_limits: recoverySnapshot.relations.filter(
                (relation) => relation.table === "embeddings"
              ),
              version_insert_gin_setting: recoverySnapshot.relations.filter(
                (relation) => relation.table === "document_search"
              ),
              attribution: "recorded resident blocks; no recovery-block cause is inferred",
            },
      stop_mode: coldCase.stop_mode,
      incomplete: caseIncomplete,
      outage: {
        stop: isoOf(coldCase.stop_us),
        // PostgreSQL's own receipt of the stop (logs/postgresql-before.log), and the outage's
        // start the analysis used, the earlier of it and stop_us.
        stop_received: serverStop.receivedUs === null ? null : isoOf(serverStop.receivedUs),
        outage_start: isoOf(outageStart ?? coldCase.stop_us),
        stopped: isoOf(coldCase.stopped_us),
        postmaster_start: isoOf(coldCase.postmaster_start_us),
        stop_to_start_ms: (coldCase.postmaster_start_us - coldCase.stop_us) / 1000,
        reconnected: reconnected === null ? null : isoOf(reconnected),
        start_to_reconnect_ms:
          reconnected === null ? null : (reconnected - coldCase.postmaster_start_us) / 1000,
        sampler_errors_while_stopped: outageErrors,
        embedder_paused: typeof paused === "number" ? isoOf(paused) : null,
        embedder_resumed: typeof resumed === "number" ? isoOf(resumed) : null,
        primed_calls: coldCase.primed_calls ?? null,
        commit_calls_landed_before_first_read: landedBeforeBaseline,
      },
      // Each reading's R3 coverage records and gaps that only the deliberate outage explains,
      // listed apart from its problems (r3OutageApart).
      r3_outage: { cold: r3Cold.kept.apart, measured: r3.kept.apart },
      residency:
        residency === null
          ? null
          : {
              applied: member(residency, "applied") ?? null,
              database,
              cluster: member(residency, "cluster") ?? null,
              relations: member(residency, "relations") ?? null,
            },
      recovery_lines: recoveryLines,
      load_failures: requestsRead
        ? { before_reconnect: outageFailed, after_reconnect: afterFailed }
        : null,
      cold_long_transactions: coldLong,
      reproduced: expect === "control" ? coldLong.length > 0 : null,
      storage: {
        valid: windowPair.valid,
        ms_per_block_read: windowPair.ms_per_block_read,
        production_ms_per_block_read: productionPair?.ms_per_block_read ?? null,
        storage,
        problems: windowPair.problems,
      },
    };
  }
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
      const line = `and ${lines.length - FAILURE_LINES} more ${what}`;
      failures.push(line);
    }
  };
  if (expect === "baseline") {
    // The base, with the head's R3 log applied, reproduces each R1 group and each moved wait: a
    // transaction of it that the samples see open past 5 s and that R3 confirms long, in either
    // phase, and the note names the phase. A group --historical-fixes names is accepted through
    // the commit that removed its cause, and must not reproduce here in either phase; its control
    // is the base with that commit's change reverted. R3's observation in both phases must be
    // whole but for its coverage records: a gap, a span short of its phase or a verdict that
    // cannot be read fails the base, while its coverage records are listed apart
    // (base_r3_coverage) and fail nothing.
    failures.push(...r3Cold.problemsBeyondCoverage, ...r3.problemsBeyondCoverage);
    // c-cause-named's step 2 counts a base run only under production's cache pressure: at least
    // 0.521 of embeddings_cosine's block accesses over the load span are reads from outside the
    // buffer cache, as production's were.
    if (spanShare.read_share !== null && spanShare.read_share < PRESSURE_READ_SHARE_FLOOR) {
      failures.push(
        `the load span read ${spanShare.read_share.toFixed(3)} of ${PRESSURE_INDEX}'s ${spanShare.accesses} block accesses from outside the buffer cache, below the base's floor of ${PRESSURE_READ_SHARE_FLOOR}, so it is no run under production's cache pressure`
      );
    }
    // A base whose inputs name no lock-wait phase ended its measured window with the load span:
    // each moved wait's control is a drive of its own, of the base on a fresh database, under the
    // same samplers and node-pause rule, not this run.
    if (lockWaitPhase === "none") {
      notes.push(
        "the base ran no lock-wait phase (--lock-waits none): its measured window ended with the load span, and each moved wait's base control is its own drive of the base on a fresh database, under the same samplers and node-pause rule, which this run does not hold"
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
      } else if (wait.base_bound !== null) {
        // A wait the base bounds itself (Site.baseBound) cannot hold a transaction past 5 s at the
        // base; its control is that the waiting request stood in the protected transaction.
        if (wait.contention?.verdict !== "shared") {
          failures.push(
            `moved wait ${wait.id}, which the base bounds at ${wait.base_bound.bound_ms} ms (${wait.base_bound.bound}): its contention drive shows no waiting request in the same virtualtransaction as the same call's protected writes (${describePairs(wait.contention)})`
          );
        }
      } else if (wait.confirmed_long === 0) {
        failures.push(
          `moved wait ${wait.id}: no transaction that waited on the holder was both seen open past 5 s in the samples and confirmed long by R3 (${wait.sampled_over_5s} seen past 5 s, ${wait.r3_confirmed} confirmed by R3)`
        );
      } else if (wait.lock === "cursor" && wait.contention?.verdict !== "waited") {
        // The no-wait drive at the base shows the pass asking for the held row and waiting.
        failures.push(
          `moved wait ${wait.id}: no pass asked for the held cursor row while it was held (${describePairs(wait.contention)})`
        );
      }
      const planned = run.inputs.lock_waits.sites.find((site) => site.id === wait.id);
      if (
        wait.driven &&
        planned?.read_witness !== undefined &&
        (wait.contention?.verdict !== "shared" ||
          wait.contention.pairs.some((pair) => pair.request_vxid !== pair.write_vxid))
      )
        failures.push(
          `moved wait ${wait.id}: the baseline waiting request and the same invocation's protected SELECT must share a virtualtransaction (${describePairs(wait.contention)})`
        );
    }
  }
  if (expect === "reverted") {
    // The failing control of an R1 group accepted through the commit that removed its cause
    // (--historical-fixes): the base with that commit's change reverted, driven the same way. Each
    // group named there must reproduce here, a transaction of it seen open past 5 s in the samples
    // and confirmed long by R3, in either phase, with R3's observation complete and the load span
    // under production's cache pressure, as the base's own run must; the head, driven the
    // same way, then shows it no longer does. Groups it does not name and the moved waits are the
    // base run's to reproduce, not this one's.
    failures.push(...r3Cold.problems, ...r3Problems);
    if (spanShare.read_share !== null && spanShare.read_share < PRESSURE_READ_SHARE_FLOOR) {
      failures.push(
        `the load span read ${spanShare.read_share.toFixed(3)} of ${PRESSURE_INDEX}'s ${spanShare.accesses} block accesses from outside the buffer cache, below the base's floor of ${PRESSURE_READ_SHARE_FLOOR}, so it is no run under production's cache pressure`
      );
    }
    for (const [index, def] of PATHS.entries()) {
      const commit = historicalFixes.get(def.id);
      if (def.role !== "r1" || commit === undefined) continue;
      const confirmed = long.filter(
        (judgement) => judgement.path === index && r3ByKey.has(txKey(judgement.tx))
      );
      const top = confirmed[0];
      if (top === undefined) {
        failures.push(
          `R1 group ${def.id} does not reproduce with ${commit} reverted: no transaction of it was both seen open past 5 s and confirmed long by R3 (its longest was open at least ${paths[index]?.longest?.open_at_least_ms ?? 0} ms), so ${commit} is not shown to have removed its cause`
        );
      } else {
        notes.push(
          `R1 group ${def.id} reproduces with ${commit} reverted: ${confirmed.length} confirmed by R3, longest open at least ${top.lowerUs / 1000} ms in the ${top.phase === "cold" ? "cold phase" : "measured window"} (pid ${top.tx.pid}, vxid ${top.tx.vxid})`
        );
      }
    }
  }
  if (expect === "head") {
    // A head's measured window goes on after the load span through its last lock-wait drive: a
    // drive whose inputs name no lock-wait phase ended its window with the load span.
    if (coldCase === null && lockWaitPhase === "none") {
      failures.push(
        "the head ran no lock-wait phase (--lock-waits none): its measured window ended with the load span, and a head window that ends before its last lock-wait drive ends does not count"
      );
    }
    if (coldCase?.case === "failover") {
      for (const judgement of judged) {
        if (judgement.phase !== "measured") continue;
        const { tx } = judgement;
        const observedAge = tx.maxObservedAgeUs === undefined ? null : tx.maxObservedAgeUs / 1000;
        const lifetimeBound =
          judgement.upperUs === null
            ? null
            : Math.max(
                judgement.upperUs / 1000,
                marginPauseBounds.get(txKey(tx))?.lifetime_upper_bound_ms ?? 0
              );
        if (
          (observedAge !== null && observedAge >= 2500) ||
          lifetimeBound === null ||
          lifetimeBound >= 2500
        )
          transactionLine(
            failures,
            `emulated failover margin: ${pathID(judgement.path)} pid ${tx.pid}, vxid ${tx.vxid}: observed age ${observedAge ?? "unknown"} ms, lifetime upper bound ${lifetimeBound ?? "unknown"} ms; every overlapping server transaction must stay strictly below 2500 ms from the new postmaster's start`,
            meaningTransaction(judgement)
          );
      }
    }
    // The head keeps every transaction of an R1 group and of a moved wait in the measured window
    // within 5 s, in the samples and in R3's records, with R3's observation of that window
    // complete; each of them is driven there; and a transaction of that window whose sightings
    // disagree, or a row there that names none, is evidence that cannot be judged on any path. A
    // census path's long transaction fails nothing, and the cold phase's long transactions are
    // the cold inventory's. A cold case's window after the start decides on every path: each of
    // its transactions past 5 s, or that cannot be judged against 5 s, census paths among them,
    // is unresolved, so none is passed as the census's.
    const decides = (judgement: Judged) => coldCase !== null || target(judgement);
    const targetLines: string[] = [];
    const evidenceLines: string[] = [];
    for (const judgement of judged) {
      if (
        judgement.phase !== "measured" ||
        (judgement.verdict === "5 s or less" && !pauseBounds.has(txKey(judgement.tx)))
      )
        continue;
      const { tx, verdict, why, lowerUs, upperUs } = judgement;
      const name = `a ${pathID(judgement.path)} transaction (pid ${tx.pid}, vxid ${tx.vxid}, first seen ${isoOf(tx.firstSeenUs)})`;
      const pauseBound = pauseBounds.get(txKey(tx));
      if (tx.gaps > 0) {
        transactionLine(
          evidenceLines,
          `${name} cannot be judged against 5 s: ${why}`,
          meaningTransaction(judgement)
        );
      } else if (decides(judgement) && pauseBound !== undefined) {
        transactionLine(
          targetLines,
          `${name} has lifetime upper bound ${pauseBound.lifetime_upper_bound_ms} ms across the node pause ending at ${pauseBound.pause}; this counts as open more than 5 s at the head, not as an observed age`,
          meaningTransaction(judgement)
        );
      } else if (decides(judgement) && verdict === "over 5 s") {
        transactionLine(
          ioWaitAlone(judgement) ? ioWaitLines : targetLines,
          `${name} was open at least ${lowerUs / 1000} ms${ioWaitAlone(judgement) ? `, waiting on I/O at each of its ${judgement.activity.rows} samples` : ""}`,
          meaningTransaction(judgement)
        );
      } else if (decides(judgement)) {
        transactionLine(
          targetLines,
          `${name} cannot be judged against 5 s: ${why}; open at least ${lowerUs / 1000} ms, at most ${upperUs === null ? "unknown" : `${upperUs / 1000} ms`}`,
          meaningTransaction(judgement)
        );
      }
    }
    listFailures(targetLines, "transactions of an R1 group or a moved wait past 5 s or not judged");
    listFailures(evidenceLines, "transactions whose sightings disagree");
    listFailures(
      suspects
        .filter((row) => row.atUs >= measuredStart)
        .map(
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
      if (judgement !== undefined && decides(judgement) && judgement.phase === "measured") {
        transactionLine(
          ioWaitAlone(judgement) ? ioWaitLines : r3TargetLines,
          `R3 confirmed a ${pathID(judgement.path)} transaction long: ${confirmed.Tx}, ${confirmed.AgeMs} ms`,
          meaningTransaction(judgement)
        );
      }
    }
    for (const confirmed of r3Unmatched) {
      transactionLine(
        r3TargetLines,
        `R3 confirmed ${confirmed.Tx} long (${confirmed.AgeMs} ms), a transaction no sample saw, so its path cannot be told apart from the R1 groups and the moved waits`,
        false
      );
    }
    listFailures(r3TargetLines, "long transactions R3 confirmed");
    for (const report of paths) {
      // A cold case decides on the embedding commit alone; the other R1 groups need not run there.
      if (
        report.role === "r1" &&
        !report.phases.measured.driven_by_evidence &&
        (coldCase === null || report.id === "embedding-commit")
      ) {
        failures.push(
          `R1 group ${report.id} shows no evidence that the measured window drove its work: no sampled transaction, no call of its statements and no log line of it there`
        );
      }
    }
    for (const wait of waits) {
      for (const [attempt, prior] of (wait.phase?.paused_attempts ?? []).entries()) {
        for (const drive of allWaitDrives(prior)) {
          const table = run.inputs.lock_waits.sites.find(
            (site) => site.id === wait.id
          )?.read_witness;
          const evidence = contentionVerdict(drive, table, true);
          const shared = evidence.pairs.some(
            (pair) => pair.request_vxid !== "" && pair.request_vxid === pair.write_vxid
          );
          const held = drive.marks.find((mark) => mark.what === "held");
          const released = drive.marks.find((mark) => mark.what === "released");
          const waited =
            drive.holder.lock === "cursor" &&
            (drive.contention?.requests ?? []).some(
              (request) =>
                held !== undefined &&
                released !== undefined &&
                request.last_us >= held.t_us &&
                request.first_us <= released.t_us
            );
          const positive = [
            ...evidence.problems,
            ...(drive.holder.lock === "cursor" && drive.no_wait
              ? noWaitProblems(drive, held, released)
              : []),
          ].filter(
            (problem) =>
              problem.startsWith("the held protected SELECT") ||
              problem.startsWith("a pass wrote") ||
              problem.startsWith("the suggestion was written again") ||
              problem.startsWith("after the further pass")
          );
          if (shared || waited || positive.length > 0)
            failures.push(
              `moved wait ${wait.id} earlier attempt ${attempt + 1}: ${waited ? "a pass asked for the held cursor row and waited" : shared ? "the waiting request and protected operation share a virtualtransaction" : positive.join("; ")} (${describePairs(evidence)})`
            );
        }
      }
      if (!wait.driven) {
        failures.push(`moved wait ${wait.id} was not driven: ${wait.problems.join("; ")}`);
      } else if (
        wait.lock === "cursor"
          ? wait.contention?.verdict !== "no-wait"
          : wait.contention?.verdict !== "separate"
      ) {
        failures.push(
          wait.lock === "cursor"
            ? `moved wait ${wait.id}: a pass asked for the held cursor row and waited, where the head leaves its page to a later pass (${describePairs(wait.contention)})`
            : `moved wait ${wait.id}: its waiting request and the same call's protected writes share a virtualtransaction, so the wait stood inside the protected transaction (${describePairs(wait.contention)})`
        );
      }
    }
    failures.push(...(coldCase === null ? serverErrorsOf(load) : caseServerErrors));
    failures.push(...scheduleProblems);
    // A head run counts beside the base run it is compared with: the same inputs but the
    // lock-wait phase's (fixture, cache preparation, the cold phase's and the load span's lengths,
    // rate and concurrency among them), processors, memory and PostgreSQL settings
    // (shared_buffers and track_io_timing among them). Its own share of embeddings_cosine's block
    // accesses read from outside the buffer cache is recorded beside the base's. The base's floor
    // binds the head where the head may warm the cache in a way the base does not
    // (generationFloorReason): a meaning catalog generator the head ran that the base did not run
    // as the same complete, successful run, or a generation the head's run leaves unknown. It then
    // holds over the load span and over the whole measured window. The recipe runs no other
    // warming step; warming in the head's code is no record here, and stays a matter of the
    // comparison's review.
    const atFloor = (span: IndexShare) =>
      span.read_share !== null && span.read_share >= PRESSURE_READ_SHARE_FLOOR;
    const shareText = (span: IndexShare) =>
      span.read_share === null ? "no share" : span.read_share.toFixed(3);
    if (generationFloorReason !== null && coldCase !== null && !atFloor(share)) {
      failures.push(
        `${generationFloorReason}, which can warm the cache its window reads, so the window needs the base's floor of ${PRESSURE_READ_SHARE_FLOOR}; it read ${shareText(share)} of ${PRESSURE_INDEX}'s block accesses from outside the buffer cache`
      );
    }
    if (
      generationFloorReason !== null &&
      coldCase === null &&
      !(atFloor(spanShare) && atFloor(share))
    ) {
      failures.push(
        `${generationFloorReason}, which can warm the cache its window reads, so the load span and the whole measured window each need the base's floor of ${PRESSURE_READ_SHARE_FLOOR}; it read ${shareText(spanShare)} of ${PRESSURE_INDEX}'s block accesses from outside the buffer cache over the load span and ${shareText(share)} over the whole measured window`
      );
    }
    if (compared === null) {
      failures.push(
        "no --compared-run: the head's run stands beside no base run, so its fixture, processors, memory, shared_buffers, cache preparation, phase lengths, rate and concurrency are not shown to be the base's"
      );
    } else {
      if (member(compared.postgres_container, "counted") !== true)
        failures.push(
          `the compared base run (${compared.dir}) has no counted two-container PostgreSQL evidence`
        );
      for (const [name, same] of Object.entries(compared.same)) {
        if (same) continue;
        failures.push(
          name === "inputs.json" && compared.inputs_differ !== null
            ? `inputs.json is not the compared base run's (${compared.dir}): ${compared.inputs_differ.join(", ")} differ`
            : `${name} is not the compared base run's (${compared.dir})`
        );
      }
      if (compared.pressure === null) {
        failures.push(
          `the compared base run (${compared.dir}) holds no analysis.json with its window's cache pressure`
        );
      } else {
        // The base the head stands beside must itself be a run under production's cache pressure
        // over the span the arms compare, a drive's load span (a cold case's window): its share at
        // the floor or above, and a valid pair of reads for its time per block read.
        const baseSpan = coldCase === null ? "load_span" : "measured_window";
        const overIts = coldCase === null ? "over its load span" : "over its window";
        const baseShare = member(
          member(member(compared.pressure, baseSpan), "read_share"),
          "read_share"
        );
        if (typeof baseShare !== "number" || !(baseShare >= PRESSURE_READ_SHARE_FLOOR)) {
          failures.push(
            `the compared base run (${compared.dir}) read ${typeof baseShare === "number" ? baseShare.toFixed(3) : "no share"} of ${PRESSURE_INDEX}'s block accesses from outside the buffer cache, not at least ${PRESSURE_READ_SHARE_FLOOR} ${overIts}, so it is no base run under production's cache pressure`
          );
        }
        const baseWindow = member(member(compared.pressure, "time_per_block_read"), baseSpan);
        const basePair = member(baseWindow, "valid");
        if (basePair !== true) {
          failures.push(
            `the compared base run (${compared.dir}) has no valid pair of reads of the embedding commit ${overIts}, so its time per block read stands beside nothing`
          );
        }
        const baseMs = member(baseWindow, "ms_per_block_read");
        if (
          basePair === true &&
          productionMs !== null &&
          (typeof baseMs !== "number" || baseMs < productionMs)
        )
          failures.push(
            `the compared base run (${compared.dir}) does not show embedding-commit storage no faster than production's ${overIts}`
          );
      }
    }
    // A pass counts only on storage as slow per block read as production's or slower.
    if (productionPair === null) {
      failures.push(
        "no --production-io: the window's time per block read stands beside no production pair, so the run is not shown to be on storage no faster than production's"
      );
    } else if (!productionPair.valid) {
      failures.push(
        `production's two reads are no valid pair: ${productionPair.problems.join("; ")}`
      );
    } else if (failures.length === 0 && ioWaitLines.length === 0) {
      // At a drive's head both the load span and the whole measured window must be on storage no
      // faster per block read than production's.
      const fasterOver = [
        ...(storage === "faster" ? [{ span: "the load span", ms: spanMs }] : []),
        ...(coldCase === null && windowStorage === "faster"
          ? [{ span: "the whole measured window", ms: windowMs }]
          : []),
      ];
      const first = fasterOver[0];
      if (first !== undefined) {
        failures.push(
          `the drive's storage is faster per block read than production's (${first.ms} ms against ${productionMs} ms), so its pass does not count: run it again on storage no faster than production's${
            coldCase === null
              ? `; it is faster over ${fasterOver.map(({ span, ms }) => `${span} (${ms} ms)`).join(" and ")}`
              : ""
          }`
        );
      }
    }
  }
  if (expect === "control") {
    // A control's reproduction counts only on whole evidence of the window after the start: the
    // samples (their gaps, transactions whose sightings disagree, rows naming none), R3's complete
    // observation, a valid pair of statement reads beside production's pair. The reproduction
    // itself stays recorded in cold_case.reproduced whatever the evidence; a missing or invalid
    // piece of it makes the control's verdict nonpassing with its reason among the failures.
    listFailures(
      [...long, ...indeterminate]
        .filter((judgement) => judgement.phase === "measured" && judgement.tx.gaps > 0)
        .map(
          (judgement) =>
            `a ${pathID(judgement.path)} transaction (pid ${judgement.tx.pid}, vxid ${judgement.tx.vxid}, first seen ${isoOf(judgement.tx.firstSeenUs)}) cannot be judged against 5 s: ${judgement.why}`
        ),
      "transactions whose sightings disagree"
    );
    listFailures(
      suspects
        .filter((row) => row.atUs >= measuredStart)
        .map(
          (row) => `pid ${row.pid} reported at ${isoOf(row.atUs)} a transaction no sighting bounds`
        ),
      "rows that name no transaction"
    );
    failures.push(...r3Problems);
    if (productionPair === null) {
      failures.push(
        "no --production-io: the window's time per block read stands beside no production pair"
      );
    } else if (!productionPair.valid) {
      failures.push(
        `production's two reads are no valid pair: ${productionPair.problems.join("; ")}`
      );
    }
  }

  // The I/O-wait lines decide the verdict only where nothing else fails: then the run is neither
  // a pass nor a failure until it runs again on storage no slower than production's.
  // Plan v27: local/same-container runs and direct-I/O diagnoses never count. Keep their
  // observations, but refuse a counted verdict without the two-container provenance.
  (expect === "none" ? notes : failures).push(
    ...postgresContainer.problems.map((problem) => `PostgreSQL storage evidence: ${problem}`)
  );
  if (expect !== "none" && expect !== "head") {
    if (productionPair === null || !productionPair.valid) {
      // A control has named its missing or invalid production pair above.
      if (expect !== "control")
        failures.push(
          "no valid production I/O pair: a counted window must use storage no faster than production's"
        );
    } else if (storage === "faster")
      failures.push(
        `the drive's storage is faster per block read than production's (${spanMs} ms against ${productionMs} ms), so its reproduction does not count`
      );
  }
  const rerun = ioWaitLines.length > 0 && failures.length === 0;
  if (ioWaitLines.length > 0) {
    const into = rerun ? failures : notes;
    into.push(
      `on storage slower per block read than production's (${spanMs} ms against ${productionMs} ms), the long transactions of an R1 group or a moved wait below waited on I/O at every sample, and count only after a run on storage no slower than production's`,
      ...ioWaitLines.slice(0, FAILURE_LINES)
    );
    if (ioWaitLines.length > FAILURE_LINES)
      into.push(`and ${ioWaitLines.length - FAILURE_LINES} more of them`);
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
    coldCase !== null
      ? expect === "none"
        ? "recorded"
        : caseIncomplete.length > 0
          ? "incomplete"
          : expect === "control"
            ? failures.length === 0
              ? "reproduced"
              : caseReport?.reproduced === true
                ? "fail"
                : "not reproduced"
            : protectedPathVerdict
      : expect === "reverted"
        ? failures.length === 0
          ? "reproduced"
          : "not reproduced"
        : protectedPathVerdict === "pass" && missingDrives.length > 0
          ? "incomplete: undriven moved waits"
          : protectedPathVerdict;
  // Exclusions already participate in the c-cold-index verdict. Other checks are unchanged.
  const phaseSearch = (from: number, to: number, reading: R3Reading) => {
    const mine = judged.filter(
      ({ tx }) =>
        (tx.beforeUs ?? Number.NEGATIVE_INFINITY) < to &&
        (tx.afterGoneUs ?? Number.POSITIVE_INFINITY) > from
    );
    const onlyR3 = [
      ...[...reading.byKey].filter(([key]) => !transactions.has(key)).map(([, tx]) => tx),
      ...reading.unnamed,
    ];
    const group = (meaning: boolean) => {
      const sampled = mine.filter((judgement) => meaningTransaction(judgement) === meaning);
      // Without samples, the statement's least duration and outside-time bound are unknown.
      const r3Only = meaning ? [] : onlyR3;
      const confirmed = sampled.flatMap(
        (judgement) => reading.byKey.get(txKey(judgement.tx)) ?? []
      );
      let age: number | null = null;
      let upper: number | null = null;
      let unbounded = 0;
      for (const { tx, upperUs } of sampled) {
        if (tx.maxObservedAgeUs !== undefined) age = Math.max(age ?? 0, tx.maxObservedAgeUs / 1000);
        if (upperUs === null) unbounded++;
        else
          upper = Math.max(
            upper ?? 0,
            upperUs / 1000,
            marginPauseBounds.get(txKey(tx))?.lifetime_upper_bound_ms ?? 0
          );
      }
      for (const tx of [...confirmed, ...r3Only]) age = Math.max(age ?? 0, tx.AgeMs);
      return {
        count: sampled.length + r3Only.length,
        sampled_count: sampled.length,
        r3_only_count: r3Only.length,
        r3_confirmed: confirmed.length + r3Only.length,
        longest_observed_age_ms: age,
        longest_known_lifetime_upper_bound_ms: upper,
        unbounded_transactions: unbounded,
        transactions: sampled.map((judgement) => {
          const tx = judgement.tx;
          return {
            identity: `${tx.pid}@${tx.backendStartUs}#${tx.vxid}`,
            pid: tx.pid,
            backend_start_us: tx.backendStartUs,
            vxid: tx.vxid,
            census_label: pathID(judgement.path),
            observed_age_ms: tx.maxObservedAgeUs === undefined ? null : tx.maxObservedAgeUs / 1000,
            sampled_length_at_least_ms: judgement.lowerUs / 1000,
            lifetime_upper_bound_ms:
              judgement.upperUs === null
                ? null
                : Math.max(
                    judgement.upperUs / 1000,
                    marginPauseBounds.get(txKey(tx))?.lifetime_upper_bound_ms ?? 0
                  ),
            r3_confirmed: reading.byKey.has(txKey(tx)),
            ...meaningAttribution(judgement),
          };
        }),
        r3_only_transactions: r3Only.map((tx) => ({
          identity: tx.Tx,
          pid: tx.PID,
          vxid: tx.VXID,
          observed_age_ms: tx.AgeMs,
          length_ms: tx.Ended ? tx.LengthMs : null,
          lifetime_upper_bound_ms: null,
          r3_confirmed: true,
          ended: tx.End === "commit" || tx.End === "rollback" ? tx.End : "unknown",
          tie: null,
          opening_proved: meaningOpening(tx.Path) !== null,
          meaning_statement_proved: false,
          caller: meaningOpening(tx.Path)?.caller ?? null,
          reason: "no sampled catalog statement duration or outside-statement upper bound",
        })),
        r3_confirmed_transactions: [...confirmed, ...r3Only].map((tx) => ({
          tx: tx.Tx,
          path: tx.Path,
          age_ms: tx.AgeMs,
        })),
      };
    };
    const excluded = group(true);
    const retained = group(false);
    return {
      from: isoOf(from),
      to: isoOf(to),
      meaning_search: excluded,
      all_other_transactions: retained,
      meaning_candidates_retained: [
        ...retained.transactions.filter(
          (tx) =>
            tx.opening_proved || tx.meaning_statement_proved || tx.census_label === "meaning-search"
        ),
        ...retained.r3_only_transactions.filter((tx) => tx.opening_proved),
      ],
    };
  };
  const meaningSearch = {
    interpretation:
      "Verification v18: only transactions with all three required proofs are excluded from c-cold-index",
    verification: "Verification v18",
    deciding_verdict: verdict,
    identification:
      "exact opening path, a bound-catalog query_id, and a strict outside-statement upper bound. The cosine-distance census pattern proves no exclusion.",
    catalog: {
      file: meaningCatalog.file,
      sha256: meaningCatalog.sha256,
      reason: meaningCatalog.reason,
      usable: meaningCatalog.catalog !== null,
      commit: meaningCatalog.catalog?.commit ?? null,
      binary_sha256: meaningCatalog.catalog?.binary_sha256 ?? null,
      database: meaningCatalog.catalog?.database ?? null,
      generator: meaningCatalog.catalog?.generator ?? null,
    },
    phases: {
      cold: phaseSearch(windowStart, measuredStart, r3Cold),
      failover_window:
        coldCase?.case === "failover"
          ? phaseSearch(coldCase.postmaster_start_us, windowEnd, r3)
          : null,
      measured: phaseSearch(measuredStart, windowEnd, r3),
    },
    fixture_embeddings_cosine_to_shared_buffers: pressure.index_to_shared_buffers,
    production_embeddings_cosine_to_shared_buffers: PRESSURE_INDEX_RATIO,
  };
  const v12 = { ...nodePauses, verdict, failures };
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
    cold_case: caseReport,
    meaning_search: meaningSearch,
    failures,
    notes,
    samples: coverage,
    v12,
    sampling_rule: "Verification v20",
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
        // A drive's load span, its reads at the end, and whether the drive ran its lock-wait phase
        // after it (the inputs' lock_wait_phase), which a head must and a base need not.
        load_span:
          coldCase !== null
            ? null
            : {
                from: isoOf(run.load_start_us),
                to: isoOf(loadSpanEnd),
                length_s: run.inputs.duration_s,
                reads_at: run.load_span_read_us === undefined ? null : isoOf(run.load_span_read_us),
              },
        lock_wait_phase: coldCase !== null ? null : lockWaitPhase,
        lock_waits_start:
          run.lock_waits_start_us === undefined ? null : isoOf(run.lock_waits_start_us),
        lock_waits_end: run.lock_waits_end_us === undefined ? null : isoOf(run.lock_waits_end_us),
        to: isoOf(windowEnd),
        // The load's request schedule: the rate of each kind in the load span, in the drives'
        // part after it and from the load span's start through the last drive's end.
        request_schedule:
          coldCase !== null ? null : { ...requestSchedule, problems: scheduleProblems },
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
    // The capture's record with its removal (capture.json), else the one the lock-wait phase read.
    write_capture:
      (parseJSON(readIfPresent(`${dir}/capture.json`) ?? "null") as
        | CaptureRecord
        | null
        | undefined) ??
      lockWaits?.capture ??
      null,
    lock_waits_not_driven: run.inputs.lock_waits.not_driven,
    census: { paths: censusPaths, transactions: census },
    cold_phase: {
      paths: coldPaths,
      transactions: coldInventory,
      r3_unmatched: coldUnmatched,
      unknown: coldUnknown,
    },
    pressure,
    postgres_container: postgresContainer,
    io_wait_alone_on_slower_storage: ioWaitLines,
    r3: {
      sources: run.r3_sources ?? null,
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
    // The base's R3 coverage records of each phase, apart from the failures; null under other
    // expectations, whose handling of R3's problems is unchanged.
    base_r3_coverage: baseR3Coverage,
    stub: { batches: stubBatches, query_vector_answers: queryVectorAnswers },
    load: load.kinds,
  };
  writeFileSync(`${dir}/analysis.json`, canonical(analysis));
  const fraction = (value: number | null) => (value === null ? "unknown" : value.toFixed(3));
  const storageText = (value: typeof storage) =>
    ({
      unknown: "not compared with production's",
      slower: "slower per block read than production's",
      same: "as fast per block read as production's",
      faster: "faster per block read than production's",
    })[value];
  // pg_stat_statements' own state at a span's two reads, beside its time per block read: a dealloc
  // count that differs between them is an eviction, which leaves the span no pair.
  const statesText = (pair: StatementPair) => {
    const [first, last] = [pair.extension_state?.before, pair.extension_state?.after].map(
      (state) =>
        state === null || state === undefined
          ? "no record of pg_stat_statements' own state"
          : `pg_stat_statements.max ${state.pg_stat_statements_max}, dealloc ${state.dealloc}`
    );
    const hidden = pair.hidden_start_entry;
    return `${first} at its first read; ${last} at its last${
      hidden === null
        ? ""
        : `; the start read showed no entry; Verification v21 admitted zero counters using ${hidden.start_read_source} (${hidden.start_read_us} us)`
    }`;
  };
  const pairText = (pair: StatementPair) =>
    pair.valid ? `${pair.ms_per_block_read} ms` : `none (${pair.problems.join("; ")})`;
  const spanShareText = (span: IndexShare) =>
    span.valid
      ? `${fraction(span.read_share)} of ${span.accesses}`
      : `none (${span.problems.join("; ")})`;
  const pressureLines = [
    `- PostgreSQL storage isolation: ${JSON.stringify(postgresContainer)}`,
    `- embedding commit concurrency in the measured block-read window (active backends, observation only): ${JSON.stringify(pressure.embedding_commit_concurrency)}`,
    `- cache pressure: ${PRESSURE_INDEX} ${pressureBytes ?? "unknown"} bytes; fixture embeddings_cosine/shared_buffers ratio ${fraction(pressure.index_to_shared_buffers)}, production ${PRESSURE_INDEX_RATIO}; shared_buffers ${buffersBytes ?? "unknown"} bytes; track_io_timing ${String(settings?.track_io_timing ?? "unknown")}; cache preparation ${JSON.stringify(pressure.cache_preparation)}; meaning catalog floor ${JSON.stringify(pressure.meaning_catalog_floor)}`,
    ...(coldCase === null
      ? [
          `- the load span's share of ${PRESSURE_INDEX}'s block accesses read from outside the buffer cache, the share the arms compare: ${spanShareText(spanShare)} (the base's floor ${PRESSURE_READ_SHARE_FLOOR})`,
        ]
      : []),
    `- the measured window's share of ${PRESSURE_INDEX}'s block accesses read from outside the buffer cache: ${spanShareText(share)} (the base's floor ${PRESSURE_READ_SHARE_FLOOR})${
      compared === null
        ? ""
        : `; the compared base run's pressure: ${JSON.stringify(compared.pressure)}`
    }`,
    ...(coldCase === null
      ? [
          `- the embedding commit's time per block read over the load span, the one the arms compare: ${pairText(spanPair)} (${statesText(spanPair)}); this storage is ${storageText(storage)} over it`,
        ]
      : []),
    `- the embedding commit's time per block read: this window ${pairText(windowPair)} (${statesText(windowPair)}), production ${
      productionPair === null
        ? "not given (--production-io)"
        : productionPair.valid
          ? `${productionPair.ms_per_block_read} ms (reads at ${production?.at.join(" and ")})`
          : `none (${productionPair.problems.join("; ")})`
    }; this storage is ${storageText(windowStorage)}`,
    `- the embedding commit's HNSW insert cost (elapsed time, I/O time and blocks per row apart): ${JSON.stringify(pressure.hnsw_insert_cost)}`,
    ...(coldCase === null
      ? [
          `- the load's request schedule (each kind's requests the recipe's rate puts in a span, those scheduled and those sent there, and the rate sent): ${
            requestSchedule === null
              ? "not read"
              : `the load span ${JSON.stringify(requestSchedule.load_span)}; the lock-wait drives' part ${JSON.stringify(requestSchedule.drives)}; from the load span's start through the last drive ${JSON.stringify(requestSchedule.through_last_drive)}`
          }`,
        ]
      : []),
  ];
  if (caseReport !== null) {
    pressureLines.push(
      `- cold case ${coldCase?.case} (${coldCase?.stop_mode} stop): ${verdict}${caseIncomplete.length > 0 ? `, incomplete: ${caseIncomplete.join("; ")}` : ""}`,
      `- the stop and the start: ${JSON.stringify(caseReport.outage)}`,
      ...(caseReport.admission === null
        ? []
        : [
            `- the restart's admission (its session's connection, the client release and each sampler's first answer after the start): ${JSON.stringify(caseReport.admission)}`,
          ]),
      `- R3's coverage records and gaps that only the deliberate outage explains (listed apart; they fail nothing): ${JSON.stringify(caseReport.r3_outage)}`,
      `- the page cache after the hint (mincore): ${JSON.stringify(caseReport.residency)}`,
      `- the start's log lines: ${JSON.stringify(caseReport.recovery_lines)}`,
      `- the embedding commit's time per block read after the start: ${JSON.stringify(caseReport.storage)}`,
      `- embedding commits past 5 s after the start: ${JSON.stringify(caseReport.cold_long_transactions)}`,
      `- the load's failures across the stop: ${JSON.stringify(caseReport.load_failures)}`
    );
  }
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
  if (expect === "none")
    return evidenceFailures.length === 0 && caseIncomplete.length === 0 ? 0 : 1;
  return verdict === "pass" || verdict === "reproduced" ? 0 : 1;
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
    meaning_search: { phases: Record<string, unknown>; deciding_verdict: string };
    write_capture: CaptureRecord | null;
    base_r3_coverage: { cold: R3CoverageListed[]; measured: R3CoverageListed[] } | null;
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
    `- meaning-search split by phase, beside all other server transactions (observed ages and conservative lifetime bounds remain distinct): ${JSON.stringify(analysis.meaning_search.phases)}`,
    `- Verification v18 meaning-search rule (decides c-cold-index, not the normal drive's R1/moved-wait checks): ${analysis.meaning_search.deciding_verdict}`,
    `- write capture of the lock-wait phase (its triggers' cost per write statement, calibrated at its install): ${JSON.stringify(analysis.write_capture)}`,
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
    "| moved wait | lock | driven | reached | held (ms) | answered | completed | waiting transactions | seen past 5 s | confirmed by R3 | longest waiting, at least (ms) | request and write virtualtransaction |",
    "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |"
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
      } | ${wait.contention?.verdict ?? "incomplete"}${wait.contention?.pairs[0] === undefined ? "" : ` (${wait.contention.pairs[0].request_vxid} / ${wait.contention.pairs[0].write_vxid})`} |`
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
        entry.pages_read.plans.length === 0
          ? "-"
          : `${read} in ${entry.pages_read.plans.length} plans`
      } |`
    );
  }
  if (coldInventory.length > FAILURE_LINES) {
    lines.push("", `and ${coldInventory.length - FAILURE_LINES} more (analysis.json cold_phase)`);
  }
  // Every base coverage record has its reason, transaction and code path apart from failures.
  const baseCoverage = analysis.base_r3_coverage;
  if (baseCoverage !== null) {
    const heading = "R3 coverage records at the base (listed apart; they fail nothing)";
    const rows = (["cold", "measured"] as const).flatMap((phase) =>
      baseCoverage[phase].map((record) => ({ phase, ...record }))
    );
    if (rows.length === 0) {
      lines.push("", `${heading}: none`);
    } else {
      lines.push(
        "",
        `${heading}:`,
        "",
        "| phase | reason | transaction | code path |",
        "| --- | --- | --- | --- |"
      );
      for (const row of rows) {
        lines.push(
          `| ${row.phase === "cold" ? "cold phase" : "measured window"} | ${row.reason} | ${row.tx ?? "-"} | ${row.code_path ?? "-"} |`
        );
      }
    }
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
    const match = /^([a-z0-9_.]+):(s|n|b|lines|json|json-member)=(.*)$/.exec(item);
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
    } else if (type === "b") {
      if (value !== "true" && value !== "false")
        throw new InputError(`${key} is not true or false`);
      parsed = value === "true";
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

if (!isMainThread && member(workerData, "mode") === "contention") {
  await runContentionWorker(member(workerData, "conninfo") as Conninfo);
} else if (!isMainThread && member(workerData, "mode") === "sample-output") {
  await runSampleOutputWorker(String(member(workerData, "path")));
} else if (import.meta.main) {
  process.exit(await main(process.argv.slice(2)));
}
