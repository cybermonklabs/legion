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
//              transaction that a request reaches (SITES) while the real request or pass waits
//   analyze    reads one run directory and judges it against the baseline or the head expectation
//
// No subcommand reads a credential from its command line: a database connection string and the
// agent bearer each come from an environment variable that the caller names.

import { createHash } from "node:crypto";
import {
  createReadStream,
  createWriteStream,
  existsSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { createInterface } from "node:readline";
import { createGunzip, createGzip, type Gzip } from "node:zlib";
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

  inputs    [--rate kind=r,...] [--concurrency N] [--duration-s N] [--sample-interval-ms N]
            --fixture-fingerprint SHA256 --loadgen-sha256 SHA256 --stub-port N
            --query-vectors-sha256 SHA256 --recipe-sha256 SHA256 [--r3-reader-sha256 SHA256]
  query-vectors --queries FILE --vector FILE --out FILE
  docs      --url URL --token-env NAME --project KEY --count N --large-every N --out FILE
  preflight --url URL --token-env NAME --fixture FILE --commit SHA --out FILE
  sample    --database-env NAME --interval-ms N --out FILE --ready FILE
  load      --url URL --token-env NAME --inputs FILE --fixture FILE --out DIR
  lock-waits --url URL --token-env NAME --database-env NAME --stats-env NAME --inputs FILE
            --fixture FILE --out FILE
  analyze   --run DIR [--expect baseline|head|none] [--historical-fixes GROUP=COMMIT,...]
  manifest  --out FILE [--fingerprint yes] -- KEY:TYPE=VALUE...
            TYPE is s (string), n (number), lines (a file's lines), json (a file's JSON) or
            json-member (FILE:MEMBER, one member of a file's JSON object); a dotted KEY nests
  get       --file FILE --key KEY [--join FIELD]

Kinds of load: ${KINDS.join(", ")}.
Exit status: 0 done (analyze: the expectation holds; lock-waits: every wait was reached and
completed), 1 failed (analyze: it does not, or the evidence cannot judge it), 2 a bad or missing
input.`;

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
  duration_s: number;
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

/** The shortest load the recipe runs: the verification asks for at least 10 minutes. */
const MIN_DURATION_S = 600;

/** The widest sampling interval: twice it stays within the 100 ms gap the analysis allows. */
const MAX_SAMPLE_INTERVAL_MS = 50;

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
    "--duration-s",
    "--sample-interval-ms",
    "--fixture-fingerprint",
    "--loadgen-sha256",
    "--stub-port",
    "--query-vectors-sha256",
    "--recipe-sha256",
    "--r3-reader-sha256",
  ]);
  const rates = parseRates(optional(flags, "--rate"));
  if (KINDS.every((kind) => rates[kind] === 0)) throw new InputError("every rate is 0");
  const concurrency = optional(flags, "--concurrency");
  const duration = optional(flags, "--duration-s");
  const interval = optional(flags, "--sample-interval-ms");
  const reader = optional(flags, "--r3-reader-sha256");
  const inputs: Inputs = {
    rates,
    concurrency:
      concurrency === undefined
        ? DEFAULT_CONCURRENCY
        : integer(concurrency, "--concurrency", 1, 256),
    duration_s:
      duration === undefined ? 720 : integer(duration, "--duration-s", MIN_DURATION_S, 7200),
    sample_interval_ms:
      interval === undefined
        ? 50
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
    r3_reader_sha256: reader === undefined ? "" : hex(reader, "--r3-reader-sha256", 64),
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
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const startUs = nowMicros();
  try {
    const response = await fetch(url + path, {
      method,
      headers,
      body: body === undefined ? undefined : JSON.stringify(body),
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

async function runPreflight(flags: Flags): Promise<number> {
  refuseUnknown(flags, ["--url", "--token-env", "--fixture", "--commit", "--out"]);
  const url = required(flags, "--url").replace(/\/+$/, "");
  const bearer = { bearer: secretFrom(flags, "--token-env") };
  const fixture = readJSON<Fixture>(required(flags, "--fixture"));
  const commit = hex(required(flags, "--commit"), "--commit", 40);
  const out = required(flags, "--out");
  const checks: { name: string; status: number; ok: boolean; detail: string }[] = [];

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
  const reads: [string, string, Credential][] = [
    ["search", `/api/v1/search?q=${encodeURIComponent(query)}&limit=20`, bearer],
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
    console.log(`${check.ok ? "ok  " : "FAIL"} ${check.name}: ${check.status} ${check.detail}`);
  }
  return checks.every((check) => check.ok) ? 0 : 1;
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

/** Dispatch's migration runner's advisory key (store.migrationLockKey, the same at 8684184e). */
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
            and l.classid = 0 and l.objid = ${MIGRATION_LOCK_KEY} and l.objsubid = 1)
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
  let stopping = false;
  const stop = () => {
    stopping = true;
  };
  process.on("SIGTERM", stop);
  process.on("SIGINT", stop);
  const ticks = clockTicks();
  const lines = new GzipLines(out);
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
  const texts = new Map<string, string>();
  let samples = 0;
  let errors = 0;
  let firstUs = 0;
  let lastUs = 0;
  let maxGapUs = 0;
  let next = performance.now();
  while (!stopping) {
    try {
      const rows: SampleRow[] = await sql.unsafe(SAMPLE_QUERY);
      const tUs = Math.round(rows[0]?.t_us ?? nowMicros());
      const sampleRows: unknown[][] = [];
      for (const row of rows) {
        if (row.pid === null) continue;
        const key = backendKey(row.pid, row.backend_start_us, row.query_start_us);
        const digest = sha256(row.query);
        if (texts.get(key) !== digest) {
          texts.set(key, digest);
          await lines.write({
            type: "text",
            key,
            pid: row.pid,
            backend_start_us: row.backend_start_us,
            query_start_us: row.query_start_us,
            query: row.query,
          });
        }
        row.cpu_ticks = ticks === null ? null : cpuTicks(row.pid);
        sampleRows.push(SAMPLE_COLUMNS.map((column) => row[column]));
      }
      await lines.write({ type: "sample", t_us: tUs, rows: sampleRows });
      if (samples === 0) {
        firstUs = tUs;
        writeFileSync(ready, `${tUs}\n`);
      } else {
        maxGapUs = Math.max(maxGapUs, tUs - lastUs);
      }
      lastUs = tUs;
      samples++;
      // A text is written again only when its key returns with other words, so forgetting the
      // keys of statements long ended costs one repeated line, never a missing one.
      if (texts.size > 50_000) texts.clear();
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

async function runLoad(flags: Flags): Promise<number> {
  refuseUnknown(flags, ["--url", "--token-env", "--inputs", "--fixture", "--out"]);
  const url = required(flags, "--url").replace(/\/+$/, "");
  const bearer = { bearer: secretFrom(flags, "--token-env") };
  const inputs = readJSON<Inputs>(required(flags, "--inputs"));
  const fixture = readJSON<Fixture>(required(flags, "--fixture"));
  const out = required(flags, "--out").replace(/\/+$/, "");
  if (fixture.fingerprint !== inputs.fixture_fingerprint) {
    throw new InputError("the inputs name another fixture than --fixture holds");
  }
  if (fixture.docs.length === 0 || fixture.search_queries.length === 0) {
    throw new InputError("the fixture holds no editable documents or no search queries");
  }
  const personKinds: Kind[] = ["inbox", "inbox-read", "inbox-dismiss"];
  const person: Credential = personKinds.some((kind) => inputs.rates[kind] > 0)
    ? { cookie: await signIn(url, fixture.person) }
    : bearer;
  const records = new GzipLines(`${out}/requests.ndjson.gz`);
  const slots = new Semaphore(inputs.concurrency);
  const docs: DocState[] = fixture.docs.map((doc) => ({
    doc,
    revision: doc.revision,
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
            content: read.markdown.replace(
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
  const durationMs = inputs.duration_s * 1000;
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
      load_start_us: startUs,
      last_scheduled_us: lastScheduledUs,
      load_end_us: endUs,
      kinds,
    })
  );
  console.log(`load: ${((endUs - startUs) / 1e6).toFixed(1)} s; summary ${out}/summary.json`);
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

/** Dispatch's owner lock namespace ("OWNR", store.OwnerLockNamespace), the same at 605c67fb. */
const OWNER_LOCK_NAMESPACE = 0x4f574e52;

/** A person's marks lock namespace ("MARK", store.PersonMarksLockNamespace), the same at 605c67fb. */
const PERSON_MARKS_NAMESPACE = 0x4d41524b;

/** The holder's statements for each advisory lock kind: take, and give back answering `freed`. */
const HOLDS: Record<Exclude<LockKind, "cursor">, { take: string; free: string; keyed: boolean }> = {
  owner: {
    take: `select pg_advisory_lock(${OWNER_LOCK_NAMESPACE}, hashtext($1::text))`,
    free: `select pg_advisory_unlock(${OWNER_LOCK_NAMESPACE}, hashtext($1::text)) as freed`,
    keyed: true,
  },
  room: {
    take: "select pg_advisory_lock(hashtext($1::text))",
    free: "select pg_advisory_unlock(hashtext($1::text)) as freed",
    keyed: true,
  },
  "project-dependencies": {
    take: "select pg_advisory_lock(hashtext('dispatch-issue-dependencies'), hashtext($1::text))",
    free: "select pg_advisory_unlock(hashtext('dispatch-issue-dependencies'), hashtext($1::text)) as freed",
    keyed: true,
  },
  "deployment-dependencies": {
    take: "select pg_advisory_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)",
    free: "select pg_advisory_unlock(hashtext('dispatch-issue-dependencies-deployment'), 0) as freed",
    keyed: false,
  },
  rank: {
    take: "select pg_advisory_lock(hashtext('issue-rank:' || $1::text))",
    free: "select pg_advisory_unlock(hashtext('issue-rank:' || $1::text)) as freed",
    keyed: true,
  },
  marks: {
    take: `select pg_advisory_lock(${PERSON_MARKS_NAMESPACE}, hashtext($1::text))`,
    free: `select pg_advisory_unlock(${PERSON_MARKS_NAMESPACE}, hashtext($1::text)) as freed`,
    keyed: true,
  },
  "project-documents": {
    take: "select pg_advisory_lock(hashtext('project-artifacts:' || $1::text))",
    free: "select pg_advisory_unlock(hashtext('project-artifacts:' || $1::text)) as freed",
    keyed: true,
  },
  "agent-documents": {
    take: "select pg_advisory_lock(hashtext('agent-artifacts:' || $1::text))",
    free: "select pg_advisory_unlock(hashtext('agent-artifacts:' || $1::text)) as freed",
    keyed: true,
  },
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

/** SiteRequest is the real request that reaches a site: sent as the agent or as the person. */
interface SiteRequest {
  method: string;
  path: string;
  as: "agent" | "person";
  body?: unknown;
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
  | "document";

/**
 * Site is one wait the head moves out of its transaction, by the code that waits: the lock and
 * its key (the key the base's statement waits on), the objects the request needs, made first, the
 * real request that reaches the site, and the proof that the site wrote what it writes.
 */
interface Site {
  id: string;
  site: string;
  lock: LockKind;
  key: (c: SiteContext) => string;
  setup: SetupName[];
  request: (c: SiteContext) => SiteRequest;
  proof: (c: SiteContext, answer: unknown) => SiteProof;
}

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
 * agent's session, the person, or the follower session.
 */
function wrote(as: "agent" | "person" | "follower"): (c: SiteContext) => SiteProof {
  return (c) => {
    const who = as === "agent" ? c.session : as === "person" ? c.login : follower(c);
    return {
      what: `an event or a graph tuple written as ${who} after the hold`,
      sql: `select (exists (select 1 from events where id > $1::bigint and actor->>'id' = $3::text)
              or exists (select 1 from graph_tuples where seq > $2::bigint and who->>'id' = $3::text)) as ok`,
      params: [c.o.events ?? "0", c.o.tuples ?? "0", who],
    };
  };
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
 * SITES is the lock-wait phase's table: every wait the head moves out of its transaction that a
 * request reaches, in the order the phase drives them. The keys are the base's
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
      as: "agent",
      body: withActor(c, { state: "proposed" }),
    }),
    proof: wrote("agent"),
  },
  {
    id: "pointer",
    site: "api.writePointer (POST /api/v1/issues/{key}/nodes/{id}/pointers)",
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
    request: (c) => ({ method: "DELETE", path: `/api/v1/artifacts/${c.o.document}`, as: "person" }),
    proof: (c) => ({
      what: "the removed document's row gone from artifacts",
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
    request: (c) => ({
      method: "POST",
      path: `/api/v1/agents/${encodeURIComponent(c.session)}/artifacts`,
      as: "agent",
      body: withActor(c, {
        name: `short-transactions-lock-wait-${Date.now()}.md`,
        content: "# A file uploaded behind a held upload lock\n",
      }),
    }),
    proof: (c) =>
      rowProof(
        "a file of the conversation in artifacts",
        "select 1 from artifacts where session_id = $1 and name like 'short-transactions-lock-wait-%'",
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
];

/** threadRead proves a read mark of the person's thread: its read_through moved to the one sent. */
function threadRead(c: SiteContext): SiteProof {
  return rowProof(
    "the person's read mark of the thread in user_threads",
    "select 1 from user_threads where login = $1 and thread_id = $2::uuid and read_through >= $3::timestamptz - interval '1 second'",
    [c.login, c.o.thread ?? "", c.o.readThrough ?? ""]
  );
}

/**
 * UNDRIVEN_SITES is every other wait the head moves out of its transaction: no request of the
 * recipe reaches it, and the run lists it, with the reason, rather than failing on it.
 */
const UNDRIVEN_SITES: UndrivenSite[] = [
  {
    id: "delivery-settle",
    site: "api.settleDeliveryAttempt, claimCommentDeliveryAttempt, answerCommentDelivery, recordPendingMessageDelivery and answerMessageDelivery",
    lock: "owner",
    reason:
      "a delivery attempt is a send through the Envoy listener, which the e2e harness points at port 1 (ENVOY_URL), so no attempt is made or answered",
  },
  {
    id: "unsubscribe",
    site: "api.completeSubscriptionRemoval (DELETE /api/v1/issues/{key}/subscribers/{session_id})",
    lock: "owner",
    reason:
      "it asks the Envoy listener for the session's topics before its transaction, and the e2e harness points ENVOY_URL at port 1",
  },
  {
    id: "undeliverable-mention",
    site: "api.settleUndeliverableMention (the delivery sweep)",
    lock: "owner",
    reason:
      "a background sweep of the attempts the listener refused, and the e2e harness runs no listener to refuse one",
  },
  {
    id: "withdrawals",
    site: "api.recordWithdrawals, withdrawalOwnersHold (POST /api/v1/agents/{session_id}/interrupts)",
    lock: "owner",
    reason:
      "it records what the Envoy listener answers it withdrew from a session's turn, and the e2e harness runs no listener",
  },
  {
    id: "ask-rewrite",
    site: "api.ask_rewrite.go's three beginAskHolding writes (POST /api/v1/asks/{id}/rewrites)",
    lock: "owner",
    reason: "the rewrite runs a model the e2e harness configures none of",
  },
  {
    id: "check-result",
    site: "api.recordResultUnderOwnerLocks and retractCheckResultAs (POST /api/v1/issues/{key}/results, POST /api/v1/results/{id}/retract)",
    lock: "owner",
    reason:
      "a result needs a check of the issue's Verification document recorded by a session holding the issue's role, and only the project's Legion daemon publishes role holders",
  },
  {
    id: "role-holders",
    site: "api.putIssueRoleHoldersFrom (PUT /api/v1/issues/{key}/role-holders)",
    lock: "owner",
    reason: "only the project's Legion daemon, over its own proven credential, writes role holders",
  },
  {
    id: "project-default-repository",
    site: "api.putProjectDefaultRepository (PUT /api/v1/projects/{key}/default-repository)",
    lock: "owner",
    reason: "the repository a project names is a GitHub repository the e2e harness reaches none of",
  },
  {
    id: "plan-and-steps",
    site: "api.putIssuePlanFrom, writeIssueStep and the plan review (PUT /api/v1/issues/{key}/plans/{id}, PUT .../steps/{id}, POST /api/v1/artifacts/{id}/plan-reviews)",
    lock: "owner",
    reason:
      "each needs a plan document of the plan grammar, which the fixture's issues hold none of",
  },
  {
    id: "decision-keep",
    site: "api.writeDecisionKeep (POST /api/v1/artifacts/{id}/blocks/{block_id}/keep)",
    lock: "owner",
    reason:
      "it keeps a decision block of a decisions document, which the fixture's issues hold none of",
  },
  {
    id: "premortem-convert",
    site: "api.convertPremortemRoute (POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert)",
    lock: "owner",
    reason: "it converts a pre-mortem document's blocks, which the fixture's issues hold none of",
  },
  {
    id: "closed-issue-asks",
    site: "api.sweepClosedIssueAsksPrepared",
    lock: "owner",
    reason:
      "it runs inside the close of an issue, after the close's own owner-locked write, so a holder of that owner stops the close first (status-change) and no request reaches the sweep alone",
  },
  {
    id: "issue-ask-repair",
    site: "api.repairIssueAsksPrepared",
    lock: "owner",
    reason: "a background repair pass on a timer of its own, which no request triggers",
  },
  {
    id: "parent-status-fix",
    site: "api.planParentStatusFixUnderLocks",
    lock: "owner",
    reason: "the boot runs it once, before the window's load, and no request runs it",
  },
  {
    id: "block-index",
    site: "docs.indexOwedDocument (the block index's documents)",
    lock: "owner",
    reason:
      "the block index indexes only a document no block-aware write indexed, a version another build wrote, and every write the recipe sends indexes its own document",
  },
  {
    id: "settlement",
    site: "docs.settlement.inTransaction",
    lock: "room",
    reason:
      "a settlement follows a live room's browser updates, and the recipe opens no document room",
  },
  {
    id: "room-writers",
    site: "docs' persistLastActor, forgetCompactionCandidate, historyReplacedUnderLock, backfillBlockIDs, the compaction sweep, the room catch-up and the pending authors' writer",
    lock: "room",
    reason:
      "each writes a live room's history or its compaction, which only a room's browser updates make, and the recipe opens no document room",
  },
];

/** LockPlan is the lock-wait phase every run of a comparison runs, which inputs.json holds. */
interface LockPlan {
  /** The driven sites, each with the lock its holder takes, in the order the phase drives them. */
  sites: { id: string; lock: LockKind }[];
  /** The sites no request reaches, each with its reason (UNDRIVEN_SITES). */
  not_driven: { id: string; reason: string }[];
  /** How long the holder keeps the lock after the watch saw the work reach it. */
  hold_after_reached_s: number;
  /** The longest the holder waits for a request to reach the lock before it gives up. */
  reach_limit_s: number;
  /** The same for the cursor, whose sweep passes start at least a minute apart. */
  pass_reach_limit_s: number;
  /** The longest the phase waits, after the release, for the cursor's work to complete. */
  complete_limit_s: number;
  /** The interval of the watch's reads of what waits on the holder. */
  poll_ms: number;
}

/**
 * The plan. A request reaches its lock within a round trip, so 20 s is ample; the sweep's passes
 * start at least a minute apart (api's suggestionOutcomeSchedule), so a pass can take a minute to
 * reach the cursor, and it judges an event no sooner than a minute after it was written, so its
 * cursor can take two minutes past the release to pass the event that woke it. Eight seconds past
 * the reach keeps a waiter inside a transaction open past R2's 5 s and R3's first read of it.
 */
const LOCK_PLAN: LockPlan = {
  sites: SITES.map(({ id, lock }) => ({ id, lock })),
  not_driven: UNDRIVEN_SITES.map(({ id, reason }) => ({ id, reason })),
  hold_after_reached_s: 8,
  reach_limit_s: 20,
  pass_reach_limit_s: 150,
  complete_limit_s: 240,
  poll_ms: 100,
};

/** The application names of the lock-wait phase's own sessions. */
const HOLDER_APPLICATION = "short-transactions-holder";
const WATCH_APPLICATION = "short-transactions-watch";

/** The session the phase's agent writes name as their actor. */
const LOCK_WAIT_SESSION = "short-transactions-lock-waits";

/** RecipeSession is a backend of the recipe's own, whose transactions are none of the server's. */
interface RecipeSession {
  role: "holder" | "watch";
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

/** reachLimitS is how long the phase gives a site's work to reach its held lock. */
function reachLimitS(plan: LockPlan, lock: LockKind): number {
  return lock === "cursor" ? plan.pass_reach_limit_s : plan.reach_limit_s;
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
      `no work reached the lock within ${reachLimitS(plan, record.holder.lock)} s of its hold`
    );
  }
  if (record.held_ms === null || record.held_ms <= LONG_US / 1000) {
    problems.push(
      `the holder held the lock ${record.held_ms === null ? "for no measured time" : `${Math.round(record.held_ms)} ms`}, not more than 5 s`
    );
  }
  const status = record.answer?.status ?? 0;
  if (status < 200 || status >= 300) {
    problems.push(
      `its request answered ${record.answer === null ? "nothing" : `${status}${record.answer.code ? ` ${record.answer.code}` : ""}${record.answer.error ? ` (${record.answer.error})` : ""}`}, not 2xx`
    );
  }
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
  sessions: RecipeSession[];
  database: string;
  context: Omit<SiteContext, "o">;
}

/**
 * runLockWaits drives each site of the inputs' plan in turn (driveSite), from two sessions of its
 * own on the run's database: the holder, which takes each lock, and the watch, which reads what
 * waits on the holder. The agent's writes name LOCK_WAIT_SESSION as their actor; the person's are
 * the fixture's person, signed in at the dev sign-in route. The statement statistics come from
 * --stats-env's database, where pg_stat_statements is installed. It writes lock-waits.json whole
 * once every site has ended, and exits 0 only when every driven site was driven whole
 * (waitProblems); the plan's sites no request reaches are listed there and fail nothing.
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
  ]);
  const url = required(flags, "--url").replace(/\/+$/, "");
  const bearer = { bearer: secretFrom(flags, "--token-env") };
  const database = parseConninfo(secretFrom(flags, "--database-env"));
  const statistics = parseConninfo(secretFrom(flags, "--stats-env"));
  const inputs = readJSON<Inputs>(required(flags, "--inputs"));
  const fixture = readJSON<Fixture>(required(flags, "--fixture"));
  const out = required(flags, "--out");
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
  const person = { cookie: await signIn(url, fixture.person) };
  const holder = connect(database);
  const watch = connect(database);
  const stats = connect(statistics);
  try {
    const sessions = [
      await nameSession(holder, "holder", HOLDER_APPLICATION),
      await nameSession(watch, "watch", WATCH_APPLICATION),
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
      sessions,
      database: file.database,
      context: {
        session: LOCK_WAIT_SESSION,
        login: fixture.person.trim().toLowerCase(),
        project: fixture.project,
        otherProject: fixture.projects.find((key) => key !== fixture.project) ?? fixture.project,
      },
    };
    for (const { id } of plan.sites) {
      const site = SITES.find((candidate) => candidate.id === id) as Site;
      const record = await driveSite(phase, site);
      file.waits.push(record);
      const problems = waitProblems(record, plan);
      console.log(
        `${problems.length === 0 ? "ok  " : "FAIL"} ${id}: reached ${record.reached?.how ?? "never"}, held ${Math.round(record.held_ms ?? 0)} ms, ${record.waiters.length} waiting transactions, answered ${record.answer?.status ?? "nothing"}${problems.length === 0 ? "" : `: ${problems.join("; ")}`}`
      );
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
      file.waits.every((record) => waitProblems(record, plan).length === 0)
      ? 0
      : 1;
  } finally {
    await Promise.all([holder.close(), watch.close(), stats.close()]);
  }
}

/**
 * setupSite makes, through the API, what site's request needs, each step in turn (SetupName), and
 * fills c.o with what it made. A step answered anything but 2xx throws, naming it.
 */
async function setupSite(
  phase: Phase,
  site: Site,
  c: SiteContext,
  record: WaitRecord
): Promise<void> {
  const send = async (
    name: SetupName,
    method: string,
    path: string,
    as: "agent" | "person",
    body?: unknown
  ): Promise<unknown> => {
    const answer = await call(
      phase.url,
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
        withActor(c, { body: "A comment the lock wait acts on." })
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
    } else {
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
 * reach: the watch reads it.
 */
async function driveSite(phase: Phase, site: Site): Promise<WaitRecord> {
  const { url, plan, holder, watch } = phase;
  const c: SiteContext = { ...phase.context, o: {} };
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
          and ${holderPid}::int = any(pg_blocking_pids(a.pid))`;
    record.polls++;
    for (const { t_us, ...row } of rows) {
      const atUs = Math.round(t_us);
      const key = `${row.pid}:${row.backend_start_us}:${row.vxid}`;
      const known = waiters.get(key);
      if (known === undefined) {
        waiters.set(key, { ...row, first_us: atUs, last_us: atUs, sightings: 1 });
      } else {
        known.last_us = atUs;
        known.sightings++;
      }
    }
    return rows.length > 0;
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
  try {
    await setupSite(phase, site, c, record);
    mark("set up");
    // The proof's watermarks: what the event log and the graph held before the hold.
    const marked: { events: number; tuples: number }[] = await watch`
      select coalesce((select max(id) from events), 0)::float8 as events,
             coalesce((select max(seq) from graph_tuples), 0)::float8 as tuples`;
    c.o.events = String(marked[0]?.events ?? 0);
    c.o.tuples = String(marked[0]?.tuples ?? 0);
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
      await holder.unsafe(hold.take, args);
      release = async () => {
        const rows: { freed: boolean }[] = await holder.unsafe(hold.free, args);
        return rows[0]?.freed === true;
      };
    }
    const held = mark("held");
    const callsAtHold = site.lock === "cursor" ? await cursorCalls() : null;
    const request = site.request(c);
    record.request = { method: request.method, path: request.path, as: request.as };
    pending = call(
      url,
      request.method,
      request.path,
      request.as === "agent" ? phase.bearer : phase.person,
      request.body
    );
    mark("sent");
    let wakingEvent: number | null = null;
    if (site.lock === "cursor") {
      await answered();
      const rows: { id: number | null }[] = await watch`select max(id)::float8 as id from events`;
      wakingEvent = rows[0]?.id ?? null;
    }
    const reachBy = held.mono_ms + reachLimitS(plan, site.lock) * 1000;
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
    await answered();
    const status = record.answer?.status ?? 0;
    if (status < 200 || status >= 300) {
      record.completion = {
        ok: false,
        detail: "the request was not answered 2xx",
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
    } else {
      const proof = site.proof(c, parseJSON(answerText));
      let ok: boolean;
      if ("answered" in proof) {
        ok = proof.answered;
      } else {
        const rows: { ok: boolean }[] = await watch.unsafe(proof.sql, proof.params);
        ok = rows[0]?.ok === true;
      }
      record.completion = {
        ok,
        detail: `${ok ? "found" : "found no"} ${proof.what}`,
        t_us: nowMicros(),
      };
    }
    if (record.completion.ok) mark("completed");
  } catch (error) {
    record.failures.push(`the wait failed: ${messageOf(error)}`);
  } finally {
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
  }
  record.waiters = [...waiters.values()];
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
 * statements at 605c67fb and at the head: the coverage recount's window statement (embedqueue
 * recountStatement over the window classes) and, at the head, the recount of its window parts
 * (search_coverage_window_parts), the block index's window write (refs windowsStatement, which
 * calls embeddings_enqueue_window), the embedding commit (embedqueue commitEmbeddings), the version
 * insert of an edit or upload (docs/mutation.go), the object pass's read of documents (graphcensus
 * objectKinds), and for the census the counts lock (embedqueue countsLock), the meaning search's
 * vector distance and the keyword search's websearch_to_tsquery (api/search.go) and the coverage
 * reads of search_coverage_*.
 *
 * A moved lock wait names a transaction by a sighting of it waiting on a heavyweight lock
 * (wait_event_type Lock) in a statement that takes that lock (LockKind), in its form at 605c67fb
 * and in the head's (store.HoldKeys, store/hold_keys.go): the owner lock (public.owner_lock at
 * 605c67fb, a statement answering owner_lock or owner_lock_hold at the head), the room lock
 * (pg_advisory_xact_lock(hashtext($1)), and its session form, which the head takes before its
 * transaction, as 605c67fb's dashboard build lock is spelled too, though no recipe run builds a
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
    patterns: [/update\s+embeddings\s+e\s+set\s+embedding\s*=\s*v\.embedding/i],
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
 * writes them. The reader's Pass says whether its span holds no long transaction and no coverage
 * record; the analysis reads its records apart, by path.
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

/** Run is run.json, which the shell half writes into each run directory. */
interface Run {
  server_commit: string;
  server_binary_sha256?: string;
  recipe_commit?: string;
  fixture?: string;
  fixture_fingerprint?: string;
  r3_reader_sha256?: string;
  boot1_start_us: number;
  window_start_us: number;
  load_start_us: number;
  load_end_us: number;
  lock_waits_start_us?: number;
  lock_waits_end_us?: number;
  tail_s: number;
  logs: { boot1: string; measured: string; stub: string };
  inputs: Inputs;
}

/** LoadSummary is the part of load/summary.json the analysis reads. */
interface LoadSummary {
  load_start_us: number;
  load_end_us: number;
  kinds: Record<
    string,
    { sent: number; ok: number; transport_errors: number; statuses: Record<string, number> }
  >;
}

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
}

/** Activity is what some rows of one transaction report, taken together. */
interface Activity {
  rows: number;
  path: number;
  /** The moved waits whose locks some of the rows wait on. */
  lockWaits: Set<number>;
  statements: Map<string, string>;
  states: Set<string>;
  waits: Set<string>;
  xids: Set<string>;
  /** The earliest xact_start the rows report: a report, never a bound of the transaction. */
  xactStartUs: number | null;
}

function newActivity(): Activity {
  return {
    rows: 0,
    path: OTHER_PATH,
    lockWaits: new Set(),
    statements: new Map(),
    states: new Set(),
    waits: new Set(),
    xids: new Set(),
    xactStartUs: null,
  };
}

function foldActivity(activity: Activity, row: RowActivity): void {
  activity.rows++;
  activity.states.add(row.state);
  if (row.wait !== "") activity.waits.add(row.wait);
  if (row.lockWait !== null) activity.lockWaits.add(row.lockWait);
  if (row.xid !== "") activity.xids.add(row.xid);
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
  return existsSync(path) ? readFileSync(path, "utf8").split("\n") : [];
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

/** The most of each list of transactions analysis.json holds; its counts cover them all. */
const LISTED = 200;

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
  if (!existsSync(path)) {
    failures.push("lock-waits.json is missing: the run holds no lock-wait phase");
    return null;
  }
  let file: LockWaitsFile;
  try {
    file = readJSON<LockWaitsFile>(path);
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

async function runAnalyze(flags: Flags): Promise<number> {
  refuseUnknown(flags, ["--run", "--expect", "--historical-fixes"]);
  const dir = required(flags, "--run").replace(/\/+$/, "");
  const expect = optional(flags, "--expect") ?? "none";
  if (!["baseline", "head", "none"].includes(expect)) {
    throw new InputError("--expect must be baseline, head or none");
  }
  const historicalFixes = parseHistoricalFixes(optional(flags, "--historical-fixes"));
  const run = readJSON<Run>(`${dir}/run.json`);
  const windowStart = run.window_start_us;
  // The window holds the load and the lock-wait phase after it, and the tail after both.
  const windowEnd =
    Math.max(run.load_end_us, run.lock_waits_end_us ?? run.load_end_us) + run.tail_s * 1_000_000;
  const evidenceFailures: string[] = [];
  const failures: string[] = [];
  const notes: string[] = [];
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
  let columns: string[] = [];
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
  let gapBefore: { gapUs: number; atUs: number } | null = null;
  let gapAfterJudged = false;
  const judgeGap = (gapUs: number, atUs: number) => {
    if (gapUs > maxGapUs) {
      maxGapUs = gapUs;
      maxGapAt = atUs;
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
      rows?: unknown[][];
      message?: string;
    } = JSON.parse(line);
    if (record.type === "header") {
      sampleVersion = record.version ?? null;
      columns = record.columns ?? [];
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
      if (tUs < windowStart) {
        gapBefore = { gapUs: tUs - previousUs, atUs: previousUs };
      } else if (previousUs <= windowEnd) {
        if (gapBefore !== null) judgeGap(gapBefore.gapUs, gapBefore.atUs);
        gapBefore = null;
        judgeGap(tUs - previousUs, previousUs);
      } else if (!gapAfterJudged) {
        judgeGap(tUs - previousUs, previousUs);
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
      const row = new Map(columns.map((column, index) => [column, values[index]]));
      const pid = Number(row.get("pid"));
      const backendStart = row.get("backend_start_us");
      const queryStart = row.get("query_start_us");
      const text = texts.get(backendKey(pid, backendStart, queryStart));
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
        const statementKey = backendKey(pid, backendStart, queryStart);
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

  // The load: its length and what each kind got.
  const load = readJSON<LoadSummary>(`${dir}/load/summary.json`);
  const loadSeconds = (load.load_end_us - load.load_start_us) / 1e6;
  if (loadSeconds < run.inputs.duration_s - 1) {
    evidenceFailures.push(`the load ran ${loadSeconds} s, short of ${run.inputs.duration_s} s`);
  }
  for (const kind of KINDS) {
    if (run.inputs.rates[kind] > 0 && (load.kinds[kind]?.ok ?? 0) === 0) {
      evidenceFailures.push(`no ${kind} request was answered 2xx, so that kind drove nothing`);
    }
  }

  // The logs: the recount's and the block index's lines, and the stub's batches.
  const measured = readLines(`${dir}/${run.logs.measured}`);
  const loggedIn = (line: string, from: number) => {
    const t = logTime(line);
    return t !== null && t >= from && t <= windowEnd;
  };
  const recountLines = measured.filter(
    (line) => loggedIn(line, windowStart) && line.includes("coverage counts recount")
  ).length;
  const windowLines = measured.filter(
    (line) =>
      loggedIn(line, windowStart) &&
      line.includes('msg="dispatch: block index"') &&
      !/\bwindows=0\b/.test(line)
  ).length;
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

  // R3's reading program's verdict, which the drive keeps as the reader wrote it (r3.json).
  const r3Status = existsSync(`${dir}/r3.status`)
    ? readFileSync(`${dir}/r3.status`, "utf8").trim()
    : "";
  let r3Verdict: R3Verdict | null = null;
  if (r3Status === "0" || r3Status === "1") {
    try {
      const verdict = readJSON<R3Verdict>(`${dir}/r3.json`);
      if (
        typeof verdict.Pass === "boolean" &&
        !Number.isNaN(rfc3339Micros(verdict.From)) &&
        !Number.isNaN(rfc3339Micros(verdict.To)) &&
        [verdict.Records, verdict.Transactions, verdict.Coverage, verdict.Gaps].every(
          (entries) => entries === null || Array.isArray(entries)
        ) &&
        (verdict.Records ?? []).every((record) => typeof record?.Kind === "string") &&
        (verdict.Transactions ?? []).every((tx) => typeof tx?.Tx === "string")
      )
        r3Verdict = verdict;
    } catch {
      // A missing or unreadable verdict cannot prove the run, whatever the status file says.
    }
  }
  const r3Lines = (r3Verdict?.Records ?? [])
    .filter((record) => ["open", "end", "coverage"].includes(record.Kind))
    .map((record) => JSON.stringify(record));
  // Each long transaction R3 confirmed, by the identity the samples name a transaction by: R3's
  // tx is the backend's pid, its start in microseconds and the vxid (longtx.TxID).
  const r3ByKey = new Map<string, R3Transaction>();
  const r3Unnamed: R3Transaction[] = [];
  for (const tx of r3Verdict?.Transactions ?? []) {
    const identity = /^(\d+)@(-?\d+)#(.+)$/.exec(tx.Tx);
    if (identity === null) r3Unnamed.push(tx);
    else r3ByKey.set(`${identity[1]}:${identity[2]}:${identity[3]}`, tx);
  }
  // What R3 says of the run's observation, whatever path its records name: a coverage record or
  // a gap is observation left incomplete, and a span that does not hold the load's start through
  // the tail after the lock-wait phase judged less than the run.
  const r3Problems: string[] = [];
  if (r3Status === "") {
    r3Problems.push(
      "R3's reading program was not run: give the drive --r3-reader, and a server that writes R3's log"
    );
  } else if (r3Status !== "0" && r3Status !== "1") {
    r3Problems.push(`R3's reading program could not read the logs (exit ${r3Status})`);
  } else if (r3Verdict === null) {
    r3Problems.push("R3's reading program produced no readable verdict (r3.json)");
  } else {
    const coverageRecords = r3Verdict.Coverage ?? [];
    const gaps = r3Verdict.Gaps ?? [];
    if (coverageRecords.length > 0) {
      r3Problems.push(
        `R3 reports ${coverageRecords.length} coverage records, observation it left incomplete: ${coverageRecords
          .slice(0, 5)
          .map((record) => `${record.Reason ?? "no reason"}${record.Tx ? ` (${record.Tx})` : ""}`)
          .join("; ")}`
      );
    }
    if (gaps.length > 0) {
      r3Problems.push(
        `R3's coverage does not hold its span: ${gaps
          .slice(0, 5)
          .map(
            (gap) =>
              `${gap.Process ?? ""} ${gap.From ?? ""} to ${gap.To ?? ""}: ${gap.Reason ?? ""}`
          )
          .join("; ")}`
      );
    }
    if (
      rfc3339Micros(r3Verdict.From) > run.load_start_us ||
      rfc3339Micros(r3Verdict.To) < windowEnd
    ) {
      r3Problems.push(
        `R3 judged ${r3Verdict.From} to ${r3Verdict.To}, which does not hold the load's start (${isoOf(run.load_start_us)}) through the tail after the lock-wait phase (${isoOf(windowEnd)})`
      );
    }
    if ((r3Status === "0") !== r3Verdict.Pass) {
      r3Problems.push(
        `R3's reading program exited ${r3Status} on a verdict of Pass ${r3Verdict.Pass}`
      );
    }
  }

  // pg_stat_statements over the window: whether each path's statements ran at all.
  const statementRows = existsSync(`${dir}/statements.json`)
    ? (readJSON<{ calls: number; max_exec_time: number; query: string }[] | null>(
        `${dir}/statements.json`
      ) ?? [])
    : [];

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
  // Each transaction's bounds (Transaction), its verdict on 5 s, its activity and its path. Past
  // 5 s takes a lower bound above 5 s from sightings with no gap; 5 s or less takes an upper bound
  // of at most 5 s; anything else, gaps, an unknown end or bounds either side of 5 s, is
  // indeterminate. The reported xact_start bounds nothing and is reported apart. Its path is the
  // wait whose holder the lock-wait phase saw it wait on, else the R1 group its statements name,
  // else the moved wait whose lock a sighting of it waited on, else the census path its
  // statements name (PathDef).
  interface Judged {
    tx: Transaction;
    lowerUs: number;
    upperUs: number | null;
    verdict: Verdict;
    why: string | null;
    activity: Activity;
    activityFrom: string;
    path: number;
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
    return { tx, lowerUs, upperUs, verdict, why, activity, activityFrom, path };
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
    const calls = statementRows.filter((row) => ofPath(row.query));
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
  const census: CensusEntry[] = [];
  const inCensus = new Set<string>();
  for (const judgement of [...long, ...indeterminate]) {
    if (target(judgement)) continue;
    const key = txKey(judgement.tx);
    inCensus.add(key);
    census.push(censusEntry(judgement.tx, judgement, r3ByKey.get(key)));
  }
  const r3Unmatched: R3Transaction[] = [...r3Unnamed];
  for (const [key, r3] of r3ByKey) {
    const judgement = judgedByKey.get(key);
    const tx = transactions.get(key);
    if (tx === undefined) {
      r3Unmatched.push(r3);
    } else if ((judgement === undefined || !target(judgement)) && !inCensus.has(key)) {
      inCensus.add(key);
      census.push(censusEntry(tx, judgement, r3));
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

  failures.push(...evidenceFailures);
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
    // transaction of it that the samples see open past 5 s and that R3 confirms long. A group
    // --historical-fixes names is accepted through the commit that removed its cause, and must
    // not reproduce here; its control is the base with that commit's change reverted.
    failures.push(...r3Problems);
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
          `R1 group ${def.id}: no transaction of it held one vxid across more than 5 s of samples; its longest was open at least ${longest.open_at_least_ms} ms`
        );
      } else if (confirmed.length === 0) {
        failures.push(
          `R1 group ${def.id}: ${over.length} transactions held one vxid across more than 5 s of samples, and R3 confirmed none of them long`
        );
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
    // The head keeps every transaction of an R1 group and of a moved wait within 5 s, in the
    // samples and in R3's records, with R3's observation complete over the run; each of them is
    // driven; and a transaction whose sightings disagree, or a row that names none, is evidence
    // that cannot be judged on any path. A census path's long transaction fails nothing.
    const targetLines: string[] = [];
    const evidenceLines: string[] = [];
    for (const judgement of [...long, ...indeterminate]) {
      const { tx, verdict, why, lowerUs, upperUs } = judgement;
      const name = `a ${pathID(judgement.path)} transaction (pid ${tx.pid}, vxid ${tx.vxid}, first seen ${isoOf(tx.firstSeenUs)})`;
      if (tx.gaps > 0) {
        evidenceLines.push(`${name} cannot be judged against 5 s: ${why}`);
      } else if (target(judgement) && verdict === "over 5 s") {
        targetLines.push(`${name} was open at least ${lowerUs / 1000} ms`);
      } else if (target(judgement)) {
        targetLines.push(
          `${name} cannot be judged against 5 s: ${why}; open at least ${lowerUs / 1000} ms, at most ${upperUs === null ? "unknown" : `${upperUs / 1000} ms`}`
        );
      }
    }
    listFailures(targetLines, "transactions of an R1 group or a moved wait past 5 s or not judged");
    listFailures(evidenceLines, "transactions whose sightings disagree");
    listFailures(
      suspects.map(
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
    for (const [key, r3] of r3ByKey) {
      const judgement = judgedByKey.get(key);
      if (judgement !== undefined && target(judgement)) {
        r3TargetLines.push(
          `R3 confirmed a ${pathID(judgement.path)} transaction long: ${r3.Tx}, ${r3.AgeMs} ms`
        );
      }
    }
    for (const r3 of r3Unmatched) {
      r3TargetLines.push(
        `R3 confirmed ${r3.Tx} long (${r3.AgeMs} ms), a transaction no sample saw, so its path cannot be told apart from the R1 groups and the moved waits`
      );
    }
    listFailures(r3TargetLines, "long transactions R3 confirmed");
    for (const report of paths) {
      if (report.role === "r1" && !report.driven_by_evidence) {
        failures.push(
          `R1 group ${report.id} shows no evidence that the run drove its work: no sampled transaction, no call of its statements and no log line of it`
        );
      }
    }
    for (const wait of waits) {
      if (!wait.driven) {
        failures.push(`moved wait ${wait.id} was not driven: ${wait.problems.join("; ")}`);
      }
    }
    for (const [kind, tally] of Object.entries(load.kinds)) {
      const serverErrors = Object.entries(tally.statuses)
        .filter(([status]) => status.startsWith("5"))
        .reduce((sum, [, count]) => sum + count, 0);
      if (serverErrors > 0 || tally.transport_errors > 0) {
        failures.push(
          `${kind}: ${serverErrors} answers of 5xx and ${tally.transport_errors} with no answer`
        );
      }
    }
  }

  const verdict = expect === "none" ? "recorded" : failures.length === 0 ? "pass" : "fail";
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
    failures,
    notes,
    samples: coverage,
    transactions: {
      included: included.length,
      excluded,
      over_5s: long.length,
      indeterminate: indeterminate.length,
      target_over_5s: long.filter(target).length,
      target_indeterminate: indeterminate.filter(target).length,
      census_over_5s: long.filter((judgement) => !target(judgement)).length,
      census_unresolved: indeterminate.filter((judgement) => !target(judgement)).length,
      rows_naming_none: unidentifiedCounted.length,
      rows_naming_none_unsettled: suspects.length,
    },
    long_transactions: long.slice(0, LISTED).map(withPath),
    indeterminate_transactions: indeterminate.slice(0, LISTED).map(withPath),
    rows_naming_none_unsettled: suspects.slice(0, LISTED).map((row) => ({
      pid: row.pid,
      at: isoOf(row.atUs),
      vxid: row.vxid === "" ? null : row.vxid,
      reported_xact_start: row.xactStartUs === null ? null : isoOf(row.xactStartUs),
    })),
    paths,
    lock_waits: waits,
    lock_waits_not_driven: run.inputs.lock_waits.not_driven,
    census: { paths: censusPaths, transactions: census },
    r3: {
      reader_status: r3Status === "" ? null : Number(r3Status),
      span: r3Verdict === null ? null : { from: r3Verdict.From, to: r3Verdict.To },
      pass: r3Verdict?.Pass ?? null,
      problems: r3Problems,
      long_transactions: r3Verdict?.Transactions?.length ?? null,
      coverage_records: r3Verdict?.Coverage?.length ?? null,
      gaps: r3Verdict?.Gaps?.length ?? null,
      acknowledgements: r3Verdict?.Acknowledgements ?? null,
      unmatched_transactions: r3Unmatched,
      log_lines: r3Lines.slice(0, 200),
    },
    stub: { batches: stubBatches, query_vector_answers: queryVectorAnswers },
    load: load.kinds,
  };
  writeFileSync(`${dir}/analysis.json`, canonical(analysis));
  const markdown = analysisMarkdown(
    analysis,
    paths,
    waits,
    run.inputs.lock_waits.not_driven,
    censusPaths
  );
  writeFileSync(`${dir}/analysis.md`, markdown);
  process.stdout.write(markdown);
  if (expect === "none") return evidenceFailures.length === 0 ? 0 : 1;
  return failures.length === 0 ? 0 : 1;
}

function analysisMarkdown(
  analysis: {
    expect: string;
    server_commit: string;
    comparison: Record<string, unknown>;
    verdict: string;
    failures: string[];
    notes: string[];
    samples: Record<string, unknown>;
    transactions: Record<string, unknown>;
  },
  paths: PathReport[],
  waits: WaitReport[],
  notDriven: LockPlan["not_driven"],
  censusPaths: CensusPath[]
): string {
  const roles: Record<Role, string> = { r1: "R1", "moved-wait": "moved wait", census: "census" };
  const lines = [
    `# Transaction recipe analysis: ${analysis.verdict}`,
    "",
    `- expectation: ${analysis.expect}; server commit: ${analysis.server_commit}`,
    `- comparison: ${JSON.stringify(analysis.comparison)}`,
    `- samples: ${JSON.stringify(analysis.samples)}`,
    `- transactions: ${JSON.stringify(analysis.transactions)}`,
    "",
    "| path | role | transactions | over 5 s | indeterminate | confirmed by R3 | longest open, at least (ms) | longest statement, at least (ms) | driven by |",
    "| --- | --- | --- | --- | --- | --- | --- | --- | --- |",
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
      `| ${path.id} | ${roles[path.role]} | ${path.transactions} | ${path.over_5s} | ${path.indeterminate} | ${path.r3_confirmed} | ${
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
    lines.push("", "Moved waits no request of the recipe reaches (fail nothing):", "");
    for (const { id, reason } of notDriven) lines.push(`- ${id}: ${reason}`);
  }
  lines.push(
    "",
    "Census (fails nothing):",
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
 *  with --join FIELD that field of every item of a list, joined by commas. */
async function runGet(flags: Flags): Promise<number> {
  refuseUnknown(flags, ["--file", "--key", "--join"]);
  const key = required(flags, "--key");
  const value = member(readJSON<unknown>(required(flags, "--file")), key);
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

process.exit(await main(process.argv.slice(2)));
