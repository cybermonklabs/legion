#!/usr/bin/env bun

// The Bun half of scripts/short-transactions.sh, the recipe that reproduces the long database
// transactions of Dispatch's server on a production-sized local fixture and measures every
// transaction the server holds open. The shell half makes the fixture database, starts each server
// through packages/dispatch/e2e/acceptance/lib-baseline.sh and runs the subcommands below; the
// recipe's section of packages/envoy/loadtest/README.md, "The transaction recipe", is its manual.
//
//   inputs     writes the canonical load inputs (mode, rates, concurrency, length, sampling) that a
//              baseline run and a head run must share byte for byte
//   query-vectors  writes the stub embedder's -query-vectors file: each search query of the
//              fixture answered with one vector the seed wrote
//   docs       creates the fixture's editable documents through Dispatch's API
//   preflight  reads the server's /healthz commit and asks each driven route once, writing nothing
//   sample     samples pg_stat_activity of one database at a fixed interval into gzipped NDJSON
//   load       drives the HTTP load the inputs name at its fixed rates and concurrency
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

  inputs    --mode loaded|idle-search [--rate kind=r,...] [--concurrency N] [--duration-s N]
            [--sample-interval-ms N] --fixture-fingerprint SHA256 --loadgen-sha256 SHA256
            --stub-port N --query-vectors-sha256 SHA256 --recipe-sha256 SHA256
  query-vectors --queries FILE --vector FILE --out FILE
  docs      --url URL --token-env NAME --project KEY --count N --large-every N --out FILE
  preflight --url URL --token-env NAME --fixture FILE --commit SHA --out FILE
  sample    --database-env NAME --interval-ms N --out FILE --ready FILE
  load      --url URL --token-env NAME --inputs FILE --fixture FILE --out DIR
  analyze   --run DIR [--expect baseline|head|none]
  manifest  --out FILE [--fingerprint yes] -- KEY:TYPE=VALUE...
            TYPE is s (string), n (number), lines (a file's lines), json (a file's JSON) or
            json-member (FILE:MEMBER, one member of a file's JSON object); a dotted KEY nests
  get       --file FILE --key KEY [--join FIELD]

Kinds of load: ${KINDS.join(", ")}.
Exit status: 0 done (analyze: the expectation holds), 1 failed (analyze: it does not, or the
evidence cannot judge it), 2 a bad or missing input.`;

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

type Mode = "loaded" | "idle-search";

/** Inputs are what a baseline run and a head run must share: the shell compares their bytes. */
interface Inputs {
  mode: Mode;
  rates: Record<Kind, number>;
  concurrency: number;
  duration_s: number;
  sample_interval_ms: number;
  load_start: "after-listening" | "after-boot-recount";
  fixture_fingerprint: string;
  loadgen_sha256: string;
  stub_port: number;
  /** The digest of the stub embedder's -query-vectors file, which the fixture records. */
  query_vectors_sha256: string;
  /** The digest of the recipe's own files (short-transactions.sh, .ts and lib-baseline.sh). */
  recipe_sha256: string;
}

/**
 * The defaults of each mode, in requests per second. Loaded: the HTTP side of the R1 groups (the
 * edit route's version insert, and the document versions the block index windows) beside the read
 * routes whose statement bounds are above 5 s. Idle: meaning search alone, one at a time, which is
 * the search's own cost with no other client. The caller tunes them and every run records them.
 */
const DEFAULT_RATES: Record<Mode, Record<Kind, number>> = {
  loaded: {
    edit: 2,
    upload: 0.2,
    search: 0.5,
    coverage: 0.2,
    inbox: 0.2,
    "inbox-read": 0.05,
    "inbox-dismiss": 0,
  },
  "idle-search": {
    edit: 0,
    upload: 0,
    search: 0.2,
    coverage: 0,
    inbox: 0,
    "inbox-read": 0,
    "inbox-dismiss": 0,
  },
};

const DEFAULT_CONCURRENCY: Record<Mode, number> = { loaded: 16, "idle-search": 1 };

/** The shortest load the recipe runs: the verification asks for at least 10 minutes. */
const MIN_DURATION_S = 600;

/** The widest sampling interval: twice it stays within the 100 ms gap the analysis allows. */
const MAX_SAMPLE_INTERVAL_MS = 50;

/** The widest gap between two samples the analysis accepts, in microseconds. */
const MAX_GAP_US = 100_000;

/** R2's bound: a transaction seen open longer than this is a long transaction. */
const LONG_US = 5_000_000;

function parseRates(text: string | undefined, mode: Mode): Record<Kind, number> {
  const rates = { ...DEFAULT_RATES[mode] };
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
    "--mode",
    "--rate",
    "--concurrency",
    "--duration-s",
    "--sample-interval-ms",
    "--fixture-fingerprint",
    "--loadgen-sha256",
    "--stub-port",
    "--query-vectors-sha256",
    "--recipe-sha256",
  ]);
  const mode = required(flags, "--mode");
  if (mode !== "loaded" && mode !== "idle-search") {
    throw new InputError("--mode must be loaded or idle-search");
  }
  const rates = parseRates(optional(flags, "--rate"), mode);
  if (mode === "idle-search") {
    for (const kind of KINDS) {
      if (kind !== "search" && rates[kind] !== 0) {
        throw new InputError(`idle-search sends search alone; --rate ${kind} must be 0`);
      }
    }
    if (rates.search === 0) throw new InputError("idle-search needs a search rate above 0");
  }
  if (KINDS.every((kind) => rates[kind] === 0)) throw new InputError("every rate is 0");
  const concurrency = optional(flags, "--concurrency");
  const duration = optional(flags, "--duration-s");
  const interval = optional(flags, "--sample-interval-ms");
  const inputs: Inputs = {
    mode,
    rates,
    concurrency:
      concurrency === undefined
        ? DEFAULT_CONCURRENCY[mode]
        : integer(concurrency, "--concurrency", 1, 256),
    duration_s:
      duration === undefined ? 720 : integer(duration, "--duration-s", MIN_DURATION_S, 7200),
    sample_interval_ms:
      interval === undefined
        ? 50
        : integer(interval, "--sample-interval-ms", 10, MAX_SAMPLE_INTERVAL_MS),
    load_start: mode === "idle-search" ? "after-boot-recount" : "after-listening",
    fixture_fingerprint: hex(required(flags, "--fixture-fingerprint"), "--fixture-fingerprint", 64),
    loadgen_sha256: hex(required(flags, "--loadgen-sha256"), "--loadgen-sha256", 64),
    stub_port: integer(required(flags, "--stub-port"), "--stub-port", 1024, 65535),
    query_vectors_sha256: hex(
      required(flags, "--query-vectors-sha256"),
      "--query-vectors-sha256",
      64
    ),
    recipe_sha256: hex(required(flags, "--recipe-sha256"), "--recipe-sha256", 64),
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
  const sql = new SQL({
    hostname: conninfo.host,
    port: conninfo.port,
    username: conninfo.user,
    password: conninfo.password,
    database: conninfo.dbname,
    max: 1,
    idleTimeout: 0,
    connectionTimeout: 30,
  });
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
          method: "POST",
          path: `/api/v1/artifacts/${state.doc.artifact_id}/edits`,
          credential: bearer,
          body: {
            ops: [
              {
                op: "replace",
                find: revisionToken(state.revision),
                with: revisionToken(state.revision + 1),
              },
            ],
            summary: `short-transactions edit r${state.revision + 1}`,
            actor: actor("short-transactions-load"),
          },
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

// --- analyze --------------------------------------------------------------------------------------

/**
 * PathDef is one code path the analysis names a transaction or a statement by. A transaction takes
 * the first path in this order whose pattern matches any statement seen in it; a statement takes
 * the first that matches its own text. The patterns are fragments of the statements at 8684184e:
 * the coverage recount's window statement (embedqueue recountStatement), the counts lock
 * (embedqueue countsLock), the block index's window write (refs windowsStatement, which calls
 * embeddings_enqueue_window), the embedding commit (embedqueue commitEmbeddings), the version
 * insert of an edit or upload (docs/mutation.go), the object pass's read of documents (graphcensus
 * objectKinds), the meaning search's vector distance and the keyword search's
 * websearch_to_tsquery (api/search.go), and the coverage reads of search_coverage_*. A transaction
 * of no such statement is "other": it counts against R2 all the same.
 */
interface PathDef {
  id: string;
  title: string;
  /** r1: a group R1 found to be a real long transaction, which the baseline must reproduce. */
  r1: boolean;
  /** bounded: a path whose statement bound at 8684184e is above 5 s. */
  bounded: boolean;
  patterns: RegExp[];
  /** The load's kinds whose answered requests drive the path. */
  kinds: Kind[];
}

const PATHS: PathDef[] = [
  {
    id: "recount",
    title: "coverage counts recount (embedqueue.recountGroups, windowClasses)",
    r1: true,
    bounded: false,
    patterns: [
      /with\s+counted\s*\(\s*kind\s*,\s*model\s*,\s*matched\s*,\s*dead\s*,\s*items\s*\)(?=[\s\S]*\bwindows\s*\.\s*position\b)/i,
    ],
    kinds: [],
  },
  {
    id: "counts-lock",
    title: "coverage counts advisory lock (embedqueue.countsLock)",
    r1: false,
    bounded: false,
    patterns: [/pg_advisory_xact_lock\s*\(\s*hashtext\s*\(\s*'search-coverage-counts'\s*\)\s*\)/i],
    kinds: [],
  },
  {
    id: "window-write",
    title: "block index window write (refs.WriteDocumentWindows, windowsStatement)",
    r1: true,
    bounded: false,
    patterns: [/embeddings_enqueue_window\s*\(/i, /insert\s+into\s+embedding_window_states\b/i],
    kinds: ["edit", "upload"],
  },
  {
    id: "embedding-commit",
    title: "embedding commit (embedqueue.commitEmbeddings)",
    r1: true,
    bounded: false,
    patterns: [/update\s+embeddings\s+e\s+set\s+embedding\s*=\s*v\.embedding/i],
    kinds: [],
  },
  {
    id: "version-insert",
    title: "edit or upload version insert (POST .../edits, POST /api/v1/issues/{key}/artifacts)",
    r1: true,
    bounded: false,
    patterns: [/insert\s+into\s+artifact_versions\b/i],
    kinds: ["edit", "upload"],
  },
  {
    id: "object-pass-read",
    title: "object pass read of documents (graphcensus.readObjectNodes, artifacts)",
    r1: true,
    bounded: false,
    patterns: [/from\s+artifacts\s+a\s+where\s+a\.ref_key\s*>\s*\$1/i],
    kinds: [],
  },
  {
    id: "meaning-search",
    title: "meaning search (GET /api/v1/search, 15 s statement bound)",
    r1: false,
    bounded: true,
    patterns: [/<=>/],
    kinds: ["search"],
  },
  {
    id: "keyword-search",
    title: "keyword search (GET /api/v1/search, 15 s statement bound)",
    r1: false,
    bounded: true,
    patterns: [/websearch_to_tsquery/i],
    kinds: ["search"],
  },
  {
    id: "search-coverage",
    title: "search coverage (GET /api/v1/search/coverage, 10 s statement bound)",
    r1: false,
    bounded: true,
    patterns: [/\bsearch_coverage_(?:counts|deltas|issues|filled)\b/i],
    kinds: ["coverage"],
  },
  {
    id: "other",
    title: "every other transaction of the server",
    r1: false,
    bounded: false,
    patterns: [],
    kinds: [],
  },
];

const OTHER_PATH = PATHS.length - 1;

function classify(text: string): number {
  const found = PATHS.findIndex((path) => path.patterns.some((pattern) => pattern.test(text)));
  return found < 0 ? OTHER_PATH : found;
}

/** pathID names path index, for a report line. */
function pathID(index: number): string {
  return PATHS[index]?.id ?? "other";
}

/** The fields of longtx.Verdict used here. The reader alone decides whether R3 passes. */
interface R3Verdict {
  Pass: boolean;
  Records: { Kind: string; [key: string]: unknown }[] | null;
  Transactions: unknown[] | null;
  Coverage: unknown[] | null;
  Gaps: unknown[] | null;
}

/** Run is run.json, which the shell half writes into each run directory. */
interface Run {
  mode: Mode;
  server_commit: string;
  boot1_start_us: number;
  window_start_us: number;
  load_start_us: number;
  load_end_us: number;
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
 * backend_xid and xact_start.
 */
interface RowActivity {
  text: { path: number; snippet: string } | undefined;
  state: string;
  wait: string;
  xid: string;
  xactStartUs: number | null;
}

/** Activity is what some rows of one transaction report, taken together. */
interface Activity {
  rows: number;
  path: number;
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
  r1: boolean;
  bounded: boolean;
  transactions: number;
  over_5s: number;
  indeterminate: number;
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

/** The most of each list of transactions analysis.json holds; its counts cover them all. */
const LISTED = 200;

/** The most failure lines of one kind a head analysis writes, before a count of the rest. */
const FAILURE_LINES = 50;

async function runAnalyze(flags: Flags): Promise<number> {
  refuseUnknown(flags, ["--run", "--expect"]);
  const dir = required(flags, "--run").replace(/\/+$/, "");
  const expect = optional(flags, "--expect") ?? "none";
  if (!["baseline", "head", "none"].includes(expect)) {
    throw new InputError("--expect must be baseline, head or none");
  }
  const run = readJSON<Run>(`${dir}/run.json`);
  const windowStart = run.window_start_us;
  const windowEnd = run.load_end_us + run.tail_s * 1_000_000;
  const evidenceFailures: string[] = [];
  const failures: string[] = [];
  const notes: string[] = [];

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

  // The logs: the recount's and the block index's lines, the stub's batches and R3's lines.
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
    evidenceFailures.push(
      "the stub answered no search query from the fixture's query vectors, so no meaning search ran in the seeded vectors' space"
    );
  }
  const r3Status = existsSync(`${dir}/r3.status`)
    ? readFileSync(`${dir}/r3.status`, "utf8").trim()
    : "";
  let r3Verdict: R3Verdict | null = null;
  if (r3Status === "0" || r3Status === "1") {
    try {
      const verdict = readJSON<R3Verdict>(`${dir}/r3.json`);
      if (
        typeof verdict.Pass === "boolean" &&
        [verdict.Records, verdict.Transactions, verdict.Coverage, verdict.Gaps].every(
          (entries) => entries === null || Array.isArray(entries)
        ) &&
        (verdict.Records ?? []).every((record) => typeof record?.Kind === "string")
      )
        r3Verdict = verdict;
    } catch {
      // A missing or unreadable verdict cannot prove the run, whatever the status file says.
    }
  }
  const r3Lines = (r3Verdict?.Records ?? [])
    .filter((record) => ["open", "end", "coverage"].includes(record.Kind))
    .map((record) => JSON.stringify(record));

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
  const counted = (pid: number, backendType: string, migration: boolean) =>
    backendType === "client backend" && !listeners.has(pid) && !migration;
  const included = all.filter((tx) => counted(tx.pid, tx.backendType, tx.migration));
  const excluded = {
    listen_sessions: all.filter((tx) => listeners.has(tx.pid)).length,
    migration_runner: all.filter((tx) => tx.migration && !listeners.has(tx.pid)).length,
    not_client_backends: all.filter((tx) => tx.backendType !== "client backend").length,
  };
  const unidentifiedCounted = unidentified.filter((row) =>
    counted(row.pid, row.backendType, row.migration)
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
  // Each transaction's bounds (Transaction), its verdict on 5 s and its activity. Past 5 s takes
  // a lower bound above 5 s from sightings with no gap; 5 s or less takes an upper bound of at
  // most 5 s; anything else, gaps, an unknown end or bounds either side of 5 s, is
  // indeterminate. The reported xact_start bounds nothing and is reported apart.
  interface Judged {
    tx: Transaction;
    lowerUs: number;
    upperUs: number | null;
    verdict: Verdict;
    why: string | null;
    activity: Activity;
    activityFrom: string;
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
    return { tx, lowerUs, upperUs, verdict, why, activity, activityFrom };
  };
  const judged = included.map(judge);
  const describe = (judgement: Judged) => {
    const { tx, activity } = judgement;
    const beside = new Set<string>();
    for (const other of judged) {
      if (
        other !== judgement &&
        other.tx.firstSeenUs <= tx.lastSeenUs &&
        other.tx.lastSeenUs >= tx.firstSeenUs
      ) {
        beside.add(pathID(other.activity.path));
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
    const mine = judged.filter((judgement) => judgement.activity.path === index);
    let longest: Judged | null = null;
    for (const judgement of mine) {
      if (longest === null || judgement.lowerUs > longest.lowerUs) longest = judgement;
    }
    const myStatements = statementList.filter((statement) => statement.path === index);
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
    const calls = statementRows.filter(
      (row) => index !== OTHER_PATH && classify(row.query) === index
    );
    const httpOk: Record<string, number> = {};
    for (const kind of def.kinds) httpOk[kind] = load.kinds[kind]?.ok ?? 0;
    const logLines: Record<string, number> = {
      recount: recountLines,
      "window-write": windowLines,
      "embedding-commit": stubBatches,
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
      r1: def.r1,
      bounded: def.bounded,
      transactions: mine.length,
      over_5s: mine.filter((judgement) => judgement.verdict === "over 5 s").length,
      indeterminate: mine.filter((judgement) => judgement.verdict === "indeterminate").length,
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
      driven_by_evidence:
        driven.sampled_transactions > 0 ||
        driven.statement_calls > 0 ||
        driven.log_lines > 0 ||
        Object.values(httpOk).some((count) => count > 0),
    };
  });
  const long = judged
    .filter((judgement) => judgement.verdict === "over 5 s")
    .sort((a, b) => b.lowerUs - a.lowerUs);
  const indeterminate = judged
    .filter((judgement) => judgement.verdict === "indeterminate")
    .sort((a, b) => b.lowerUs - a.lowerUs);

  failures.push(...evidenceFailures);
  if (expect === "baseline" && run.mode === "loaded") {
    for (const path of paths.filter((report) => report.r1)) {
      if (path.longest === null) {
        failures.push(`R1 group ${path.id} was not seen in any sample`);
      } else if (path.over_5s === 0) {
        failures.push(
          `R1 group ${path.id}: no transaction of it held one vxid across more than 5 s of samples; its longest was open at least ${path.longest.open_at_least_ms} ms`
        );
      }
    }
  }
  if (expect === "head") {
    // Each kind of failure lists its first FAILURE_LINES and counts the rest, which
    // analysis.json lists.
    const listFailures = (lines: string[], what: string) => {
      failures.push(...lines.slice(0, FAILURE_LINES));
      if (lines.length > FAILURE_LINES) {
        failures.push(`and ${lines.length - FAILURE_LINES} more ${what}`);
      }
    };
    const longLines: string[] = [];
    const indeterminateLines: string[] = [];
    for (const { tx, activity, verdict, why, lowerUs, upperUs } of [...long, ...indeterminate]) {
      const name = `a ${pathID(activity.path)} transaction (pid ${tx.pid}, vxid ${tx.vxid}, first seen ${isoOf(tx.firstSeenUs)})`;
      if (verdict === "over 5 s") {
        longLines.push(`${name} was open at least ${lowerUs / 1000} ms`);
      } else {
        indeterminateLines.push(
          `${name} cannot be judged against 5 s: ${why}; open at least ${lowerUs / 1000} ms, at most ${upperUs === null ? "unknown" : `${upperUs / 1000} ms`}`
        );
      }
    }
    listFailures(longLines, "transactions open past 5 s");
    listFailures(indeterminateLines, "transactions that cannot be judged");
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
    if (r3Status === "")
      failures.push("R3's reading program was not run: give the drive --r3-reader");
    else if (r3Status !== "0" && r3Status !== "1")
      failures.push(`R3's reading program could not read the logs (exit ${r3Status})`);
    else if (r3Verdict === null || typeof r3Verdict.Pass !== "boolean")
      failures.push("R3's reading program produced no readable verdict (r3.json)");
    else if (r3Status !== "0" || !r3Verdict.Pass)
      failures.push(
        `R3's reading program did not pass: ${r3Verdict.Transactions?.length ?? 0} long transactions, ` +
          `${r3Verdict.Coverage?.length ?? 0} coverage records, ${r3Verdict.Gaps?.length ?? 0} gaps`
      );
    for (const report of paths) {
      const definition = PATHS.find((path) => path.id === report.id);
      const mustDrive =
        (report.r1 && run.mode === "loaded") ||
        (report.bounded && (definition?.kinds ?? []).some((kind) => run.inputs.rates[kind] > 0));
      if (mustDrive && !report.driven_by_evidence) {
        failures.push(`path ${report.id} shows no evidence that the run drove it`);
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
  const analysis = {
    run: dir,
    expect,
    mode: run.mode,
    server_commit: run.server_commit,
    inputs: run.inputs,
    verdict,
    failures,
    notes,
    samples: coverage,
    transactions: {
      included: included.length,
      excluded,
      over_5s: long.length,
      indeterminate: indeterminate.length,
      rows_naming_none: unidentifiedCounted.length,
      rows_naming_none_unsettled: suspects.length,
    },
    long_transactions: long
      .slice(0, LISTED)
      .map((judgement) => ({ path: pathID(judgement.activity.path), ...describe(judgement) })),
    indeterminate_transactions: indeterminate
      .slice(0, LISTED)
      .map((judgement) => ({ path: pathID(judgement.activity.path), ...describe(judgement) })),
    rows_naming_none_unsettled: suspects.slice(0, LISTED).map((row) => ({
      pid: row.pid,
      at: isoOf(row.atUs),
      vxid: row.vxid === "" ? null : row.vxid,
      reported_xact_start: row.xactStartUs === null ? null : isoOf(row.xactStartUs),
    })),
    paths,
    r3: {
      reader_status: r3Status === "" ? null : Number(r3Status),
      log_lines: r3Lines.slice(0, 200),
    },
    stub: { batches: stubBatches, query_vector_answers: queryVectorAnswers },
    load: load.kinds,
  };
  writeFileSync(`${dir}/analysis.json`, canonical(analysis));
  const markdown = analysisMarkdown(analysis, paths);
  writeFileSync(`${dir}/analysis.md`, markdown);
  process.stdout.write(markdown);
  if (expect === "none") return evidenceFailures.length === 0 ? 0 : 1;
  return failures.length === 0 ? 0 : 1;
}

function analysisMarkdown(
  analysis: {
    expect: string;
    mode: string;
    server_commit: string;
    verdict: string;
    failures: string[];
    samples: Record<string, unknown>;
    transactions: Record<string, unknown>;
  },
  paths: PathReport[]
): string {
  const lines = [
    `# Transaction recipe analysis: ${analysis.verdict}`,
    "",
    `- expectation: ${analysis.expect}; mode: ${analysis.mode}; server commit: ${analysis.server_commit}`,
    `- samples: ${JSON.stringify(analysis.samples)}`,
    `- transactions: ${JSON.stringify(analysis.transactions)}`,
    "",
    "| path | R1 | bound > 5 s | transactions | over 5 s | indeterminate | longest open, at least (ms) | longest statement, at least (ms) | driven by |",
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
      `| ${path.id} | ${path.r1 ? "yes" : ""} | ${path.bounded ? "yes" : ""} | ${path.transactions} | ${path.over_5s} | ${path.indeterminate} | ${
        path.longest === null ? "not seen" : path.longest.open_at_least_ms
      } | ${statement === null || statement === undefined ? "not seen" : member(statement, "at_least_ms")} | ${
        path.driven_by_evidence ? evidence.join("; ") : "no evidence"
      } |`
    );
  }
  lines.push("");
  if (analysis.failures.length > 0) {
    lines.push("Failures:", "", ...analysis.failures.map((failure) => `- ${failure}`), "");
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
