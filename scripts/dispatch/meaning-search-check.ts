import { parseArgs } from "node:util";
import { SQL } from "bun";
import { z } from "zod";
import {
  DISPATCH_TOOL_DEADLINE_MS,
  DispatchClient,
} from "../../packages/envoy-client/src/dispatch-http";
import {
  checkBuild,
  type DispatchConfig,
  EXIT_CODE,
  errorCategory,
  ISSUE_KEY,
  overallVerdict,
  readCommandLine,
  readJson,
  runScript,
  type Category as SharedCategory,
  UsageError,
  type Verdict,
} from "./production-check-runtime.ts";

/** A production check of Dispatch meaning search. Everything it prints is from an
 * allowlist: validated keys, kind names, positions, counts, the validated build commit, the
 * place, match or mismatch, and a fixed failure category. It never prints a URL, the token, a
 * response body, an issue title, a query, the coverage identity or an exception's text, since
 * the repository is public and those carry private hosts and names. */

const WHOLE_SECONDS = /^[0-9]+$/;
const POSTGRES_URL = /^postgres(?:ql)?:\/\//;
/** A2 looks for the issue's own row among this many results, and asks search for no more. */
const A2_DEPTH = 5;
/** How many times A1 and each A2 pair search before they judge an answer marked `degraded`. A
 * search whose query embedding outlasts the server's budget for it answers by keywords, marked
 * `degraded`, as about 1 search in 200 does in production (INFRA-8556), so one degraded answer
 * says the deployment was slow that once, and only every attempt degraded says meaning search is
 * off. */
const SEARCH_ATTEMPTS = 3;
const COVERAGE_INTERVAL_MS = 5000;
const DEFAULT_COVERAGE_WAIT_SECONDS = 600;
/** `search_text`'s pattern and replacement (`migrations/0056_search_text.up.sql`), bound as
 * parameters rather than created as a temporary function. */
const SEARCH_TEXT_PATTERN = "((?:[A-Za-z0-9.-]+_){16})";
const SEARCH_TEXT_REPLACEMENT = "\\1 ";

const USAGE = {
  arguments: "unknown option, missing option value or stray argument",
  check: "give at least one of --a1-query, --pair, --coverage",
  coverage: "--coverage and --expect-model go together",
  wait: "--coverage-wait goes with --coverage and takes a whole number of seconds",
  pair: "--pair takes KEY=QUERY: a key such as ABC-12, then a query",
  a1: "--a1-query takes a query",
  lexer: "--lexeme-database takes a postgres URL or the path of a .s.PGSQL.5432 socket",
} as const;

const SearchAnswer = z.looseObject({ results: z.array(z.unknown()) });

/** The fields of a search result A2 reads. */
const SearchHit = z.looseObject({
  kind: z.string(),
  owner: z.looseObject({ kind: z.string(), key: z.unknown() }),
});

const IssueIdentity = z.looseObject({ key: z.string(), title: z.string() });

const Count = z.int().min(0);

const CoverageCounts = z
  .looseObject({
    items: Count,
    current: Count,
    lacking: Count,
    failed: Count,
    oldest_lacking_seconds: z.number().min(0).nullable(),
  })
  .refine((counts) => counts.items === counts.current + counts.lacking + counts.failed);
type CoverageCounts = z.infer<typeof CoverageCounts>;

/** The coverage report, `GET /api/v1/search/coverage`. Its kinds are whatever it lists. */
const CoverageReport = z.looseObject({
  identity: z.string().nullable(),
  place: z.enum(["bedrock", "azure"]).nullable(),
  total: CoverageCounts,
  kinds: z
    .record(z.string().regex(/^[a-z][a-z0-9_]{0,31}$/), CoverageCounts)
    .refine((kinds) => Object.keys(kinds).length > 0),
});
type CoverageReport = z.infer<typeof CoverageReport>;

/** One row of the lexer's statement, as Bun's `SQL` answers it. */
const LexemeRows = z.tuple([z.looseObject({ issue: z.array(z.string()), query: z.string() })]);

/** The fixed words this check prints in place of an error's own text: the shared ones, and the
 * two of its own — an answer that shows nothing of meaning search, and a lexeme database it
 * could not read. */
type Category = SharedCategory | "no-results" | "lexeme-database";

interface Pair {
  readonly key: string;
  readonly query: string;
}

interface Options {
  readonly a1Query?: string;
  readonly pairs: readonly Pair[];
  readonly lexemeDatabase?: string;
  readonly coverage?: { readonly expectModel: string; readonly waitSeconds: number };
}

/** The reads the checks make of Dispatch, each answering the parsed JSON it received. */
export interface DispatchReads {
  /** `GET /healthz`, whose body is read on 200 and on 503. */
  healthz(): Promise<unknown>;
  search(query: string, options?: { readonly limit: number }): Promise<unknown>;
  issue(key: string): Promise<unknown>;
  /** `GET /api/v1/search/coverage`. */
  coverage(): Promise<unknown>;
}

/** Postgres's `english` lexemes for an issue's own search row and for a query. */
interface Lexemes {
  readonly issue: readonly string[];
  readonly query: readonly string[];
}

export interface Lexer {
  lexemes(key: string, title: string, query: string): Promise<Lexemes>;
}

export interface Clock {
  now(): number;
  sleep(ms: number): Promise<void>;
}

interface CheckDependencies {
  readonly dispatch: DispatchReads;
  readonly lexer?: Lexer;
  readonly clock?: Clock;
  readonly out: (line: string) => void;
}

type A1Judgement =
  | { readonly degraded: boolean; readonly results: number; readonly verdict: "pass" | "fail" }
  | {
      readonly degraded: false;
      readonly results: 0;
      readonly verdict: "unavailable";
      readonly category: Category;
    };

/** The answer `searchPatiently` judges: whether it carries `degraded`, and how many searches it
 * took. */
interface Searched {
  readonly answer: unknown;
  readonly degraded: boolean;
  readonly attempts: number;
}

interface PairFound {
  readonly shared: number | null;
  readonly position: number | null;
  readonly degraded: boolean;
  readonly attempts: number;
}

type PairResult =
  | {
      readonly key: string;
      readonly verdict: "unavailable";
      readonly category: Category;
      /** What the pair's search found, or null when the search itself was unavailable. */
      readonly found: PairFound | null;
    }
  | {
      readonly key: string;
      readonly verdict: "pass" | "fail";
      readonly found: PairFound & { readonly shared: number };
    };

interface CoverageJudgement {
  readonly verdict: "pass" | "fail";
  readonly identityMatch: boolean;
  /** Whether lacking items are all that keeps the snapshot from passing, so a later read may. */
  readonly onlyLacking: boolean;
}

type CoverageResult =
  | { readonly verdict: "unavailable"; readonly category: Category; readonly reads: number }
  | {
      readonly verdict: "pass" | "fail";
      readonly report: CoverageReport;
      readonly identityMatch: boolean;
      readonly reads: number;
    };

function parsePair(value: string): Pair {
  const split = value.indexOf("=");
  if (split < 0) throw new UsageError(USAGE.pair);
  const key = value.slice(0, split);
  const query = value.slice(split + 1);
  if (!ISSUE_KEY.test(key) || query.trim() === "") throw new UsageError(USAGE.pair);
  return { key, query };
}

/** The flags as `parseArgs` reads them, before their rules are checked. */
function readFlags(argv: readonly string[]) {
  try {
    return parseArgs({
      args: [...argv],
      options: {
        "a1-query": { type: "string" },
        pair: { type: "string", multiple: true },
        "lexeme-database": { type: "string" },
        coverage: { type: "boolean" },
        "expect-model": { type: "string" },
        "coverage-wait": { type: "string" },
      },
      strict: true,
    }).values;
  } catch {
    // parseArgs names what it refused, so its message is never repeated.
    throw new UsageError(USAGE.arguments);
  }
}

export function parseArguments(argv: readonly string[]): Options {
  const flags = readFlags(argv);
  const a1Query = flags["a1-query"];
  const lexemeDatabase = flags["lexeme-database"];
  const expectModel = flags["expect-model"];
  const wait = flags["coverage-wait"];
  const coverage = flags.coverage === true;
  const pairs = (flags.pair ?? []).map(parsePair);
  if (a1Query === undefined && pairs.length === 0 && !coverage) throw new UsageError(USAGE.check);
  if (coverage !== (expectModel !== undefined)) throw new UsageError(USAGE.coverage);
  if (wait !== undefined && (!coverage || !WHOLE_SECONDS.test(wait))) {
    throw new UsageError(USAGE.wait);
  }
  const waitSeconds = wait === undefined ? DEFAULT_COVERAGE_WAIT_SECONDS : Number(wait);
  if (!Number.isSafeInteger(waitSeconds)) throw new UsageError(USAGE.wait);
  if (a1Query !== undefined && a1Query.trim() === "") throw new UsageError(USAGE.a1);
  if (lexemeDatabase === "") throw new UsageError(USAGE.lexer);
  return {
    pairs,
    ...(a1Query === undefined ? {} : { a1Query }),
    ...(lexemeDatabase === undefined ? {} : { lexemeDatabase }),
    ...(expectModel === undefined ? {} : { coverage: { expectModel, waitSeconds } }),
  };
}

/**
 * Each lexeme `querytree` quotes, once each, in order. Inside a quoted lexeme Postgres doubles a
 * quote and a backslash. `querytree` answers `T` (or nothing) when no part of the query is
 * indexable, which holds no lexeme.
 */
export function queryTreeLexemes(text: string): string[] {
  const lexemes = new Set<string>();
  for (const match of text.matchAll(/'((?:[^'\\]|''|\\.)*)'/gs)) {
    const quoted = match[1] ?? "";
    lexemes.add(quoted.replace(/''|\\(.)/gs, (_escape, escaped?: string) => escaped ?? "'"));
  }
  return [...lexemes];
}

/** How many distinct query lexemes the issue's own row also holds. */
function sharedLexemes(lexemes: Lexemes): number {
  const issue = new Set(lexemes.issue);
  return new Set(lexemes.query.filter((lexeme) => issue.has(lexeme))).size;
}

/**
 * Searches up to `SEARCH_ATTEMPTS` times, and answers the first answer without `degraded`, or the
 * last, which carries it, with how many searches it took. A failed search ends it with its error.
 * An answer whose shape is not a search answer's is not searched again: its judge finds it
 * malformed.
 */
async function searchPatiently(search: () => Promise<unknown>): Promise<Searched> {
  for (let attempts = 1; ; attempts += 1) {
    const answer = await search();
    const parsed = SearchAnswer.safeParse(answer);
    const degraded = parsed.success && Object.hasOwn(parsed.data, "degraded");
    if (!degraded || attempts === SEARCH_ATTEMPTS) return { answer, degraded, attempts };
  }
}

/**
 * A1 fails when search answered with `degraded` on every attempt, and passes only on a non-empty
 * answer without it. A query with no indexable word gets an empty answer without `degraded` before
 * Dispatch tries the embedder at all, so an empty answer does not show meaning search ran and is
 * unavailable.
 */
function judgeA1(response: unknown): A1Judgement {
  const answer = SearchAnswer.parse(response);
  const degraded = Object.hasOwn(answer, "degraded");
  const results = answer.results.length;
  if (degraded) return { degraded, results, verdict: "fail" };
  if (results > 0) return { degraded, results, verdict: "pass" };
  return { degraded: false, results: 0, verdict: "unavailable", category: "no-results" };
}

/**
 * The 1-based position, within the first `A2_DEPTH` results, of the issue's own row: kind
 * `issue`, owned by the issue. A document, comment, ask or message the issue owns never counts.
 */
function searchPosition(response: unknown, key: string): number | null {
  const hits = z.array(SearchHit).parse(SearchAnswer.parse(response).results.slice(0, A2_DEPTH));
  const index = hits.findIndex(
    (hit) => hit.kind === "issue" && hit.owner.kind === "issue" && hit.owner.key === key
  );
  return index < 0 ? null : index + 1;
}

/** A pair passes when its query shares no lexeme with the issue's own row and finds that row. */
function judgeA2Pair(shared: number, position: number | null): "pass" | "fail" {
  return shared === 0 && position !== null ? "pass" : "fail";
}

/**
 * The number of the query's lexemes the issue's own row also holds, or why it is unknown: a
 * failed issue read gives its category; a missing or failed lexer gives `lexeme-database`.
 */
async function sharedCount(
  pair: Pair,
  dispatch: DispatchReads,
  lexer: Lexer | undefined
): Promise<number | Category> {
  if (lexer === undefined) return "lexeme-database";
  let issue: z.infer<typeof IssueIdentity>;
  try {
    issue = IssueIdentity.parse(await dispatch.issue(pair.key));
  } catch (error) {
    return errorCategory(error);
  }
  try {
    return sharedLexemes(await lexer.lexemes(issue.key, issue.title, pair.query));
  } catch {
    return "lexeme-database";
  }
}

/**
 * One pair: the lexemes its query shares with the issue's own row (when a lexer is given), and
 * the issue row's position in the top five of the query's first answer without `degraded`, or of
 * its last answer where every attempt was degraded. A failed search makes the pair unavailable
 * with its category; otherwise an unknown shared count does, with the category `sharedCount` gave.
 */
async function checkPair(
  pair: Pair,
  dispatch: DispatchReads,
  lexer: Lexer | undefined
): Promise<PairResult> {
  const shared = await sharedCount(pair, dispatch, lexer);
  let searched: Searched;
  let position: number | null;
  try {
    searched = await searchPatiently(() => dispatch.search(pair.query, { limit: A2_DEPTH }));
    position = searchPosition(searched.answer, pair.key);
  } catch (error) {
    return { key: pair.key, verdict: "unavailable", found: null, category: errorCategory(error) };
  }
  const { degraded, attempts } = searched;
  if (typeof shared !== "number") {
    return {
      key: pair.key,
      verdict: "unavailable",
      found: { shared: null, position, degraded, attempts },
      category: shared,
    };
  }
  return {
    key: pair.key,
    verdict: judgeA2Pair(shared, position),
    found: { shared, position, degraded, attempts },
  };
}

/** A2 passes when any pair passes; else it is unavailable when any pair is; else it fails. */
function judgeA2(pairs: readonly Pick<PairResult, "verdict">[]): Verdict {
  if (pairs.some((pair) => pair.verdict === "pass")) return "pass";
  if (pairs.some((pair) => pair.verdict === "unavailable")) return "unavailable";
  return "fail";
}

/** A snapshot passes when its identity is the expected model and every item is current. */
function judgeCoverage(report: CoverageReport, expectModel: string): CoverageJudgement {
  const identityMatch = report.identity === expectModel;
  const { items, failed, lacking } = report.total;
  const otherwiseHolds = identityMatch && items > 0 && failed === 0;
  return {
    verdict: otherwiseHolds && lacking === 0 ? "pass" : "fail",
    identityMatch,
    onlyLacking: otherwiseHolds && lacking > 0,
  };
}

/**
 * Reads the coverage report until a snapshot passes. It reads again, `COVERAGE_INTERVAL_MS`
 * later, only while lacking items alone keep a snapshot from passing and the next read still
 * falls inside `waitSeconds`; otherwise the last snapshot fails. Any unavailable read ends it as
 * unavailable.
 */
async function checkCoverage(
  readCoverage: () => Promise<unknown>,
  expectModel: string,
  waitSeconds: number,
  clock: Clock
): Promise<CoverageResult> {
  const start = clock.now();
  let reads = 0;
  for (;;) {
    reads += 1;
    let report: CoverageReport;
    try {
      report = CoverageReport.parse(await readCoverage());
    } catch (error) {
      return { verdict: "unavailable", category: errorCategory(error), reads };
    }
    const judgement = judgeCoverage(report, expectModel);
    const readAgain =
      judgement.onlyLacking && clock.now() - start + COVERAGE_INTERVAL_MS <= waitSeconds * 1000;
    if (!readAgain) {
      return { verdict: judgement.verdict, report, identityMatch: judgement.identityMatch, reads };
    }
    await clock.sleep(COVERAGE_INTERVAL_MS);
  }
}

function countsLine(counts: CoverageCounts): string {
  const oldest = counts.oldest_lacking_seconds ?? "none";
  return (
    `items=${counts.items} current=${counts.current} lacking=${counts.lacking} ` +
    `oldest_lacking_s=${oldest} failed=${counts.failed}`
  );
}

/** How a pair's search answered: whether its judged answer carries `degraded`, and how many
 * searches it took. */
function searchedLine(found: PairFound): string {
  return `degraded=${found.degraded ? "yes" : "no"} attempts=${found.attempts}`;
}

function formatPair(pair: PairResult): string {
  if (pair.verdict !== "unavailable") {
    const { shared, position } = pair.found;
    return `A2 ${pair.key} shared=${shared} position=${position ?? "none"} ${searchedLine(pair.found)} ${pair.verdict}`;
  }
  if (pair.found === null) return `A2 ${pair.key} unavailable: ${pair.category}`;
  const shared = pair.found.shared ?? "unchecked";
  const position = pair.found.position ?? "none";
  return `A2 ${pair.key} shared=${shared} position=${position} ${searchedLine(pair.found)} unavailable: ${pair.category}`;
}

function formatCoverage(result: CoverageResult): string[] {
  if (result.verdict === "unavailable") {
    return [`A3 unavailable: ${result.category} reads=${result.reads}`];
  }
  const { report } = result;
  return [
    `A3 identity=${result.identityMatch ? "match" : "mismatch"} place=${report.place ?? "none"} ` +
      `${countsLine(report.total)} reads=${result.reads} ${result.verdict}`,
    ...Object.entries(report.kinds).map(
      ([name, counts]) => `A3 kind=${name} ${countsLine(counts)}`
    ),
  ];
}

async function checkA1(
  query: string,
  dispatch: DispatchReads,
  out: (line: string) => void
): Promise<Verdict> {
  let judgement: A1Judgement;
  let attempts: number;
  try {
    const searched = await searchPatiently(() => dispatch.search(query));
    attempts = searched.attempts;
    judgement = judgeA1(searched.answer);
  } catch (error) {
    out(`A1 unavailable: ${errorCategory(error)}`);
    return "unavailable";
  }
  const degraded = judgement.degraded ? "yes" : "no";
  const verdict =
    judgement.verdict === "unavailable" ? `unavailable: ${judgement.category}` : judgement.verdict;
  out(`A1 degraded=${degraded} results=${judgement.results} attempts=${attempts} ${verdict}`);
  return judgement.verdict;
}

async function checkA2(
  pairs: readonly Pair[],
  dispatch: DispatchReads,
  lexer: Lexer | undefined,
  out: (line: string) => void
): Promise<Verdict> {
  const results: PairResult[] = [];
  for (const pair of pairs) {
    const result = await checkPair(pair, dispatch, lexer);
    out(formatPair(result));
    results.push(result);
  }
  const verdict = judgeA2(results);
  const passed = results.filter((result) => result.verdict === "pass").length;
  out(`A2 ${verdict} (pairs passed ${passed} of ${results.length})`);
  return verdict;
}

async function checkA3(
  coverage: NonNullable<Options["coverage"]>,
  dispatch: DispatchReads,
  clock: Clock,
  out: (line: string) => void
): Promise<Verdict> {
  const result = await checkCoverage(
    () => dispatch.coverage(),
    coverage.expectModel,
    coverage.waitSeconds,
    clock
  );
  for (const line of formatCoverage(result)) out(line);
  return result.verdict;
}

const realClock: Clock = { now: () => Date.now(), sleep: (ms) => Bun.sleep(ms) };

/** Runs the build read and each check the options ask for, prints their lines, and answers the
 * exit code. */
export async function runChecks(options: Options, deps: CheckDependencies): Promise<number> {
  const { dispatch, out } = deps;
  const verdicts: Verdict[] = [await checkBuild(dispatch, out)];
  if (options.a1Query !== undefined) verdicts.push(await checkA1(options.a1Query, dispatch, out));
  if (options.pairs.length > 0) {
    verdicts.push(await checkA2(options.pairs, dispatch, deps.lexer, out));
  }
  if (options.coverage !== undefined) {
    verdicts.push(await checkA3(options.coverage, dispatch, deps.clock ?? realClock, out));
  }
  const result = overallVerdict(verdicts);
  const code = EXIT_CODE[result];
  out(`result ${result} exit=${code}`);
  return code;
}

export function liveDispatch(config: DispatchConfig): DispatchReads {
  // `dispatchSettings` already trimmed the URL's trailing slashes.
  // The bearer, or the access token this machine traded its own identity for, with the proof
  // that goes with it; the coverage read goes around DispatchClient, so it presents it itself.
  const credential = config.credential;
  // A client's deadline runs from its construction, so each read gets a client of its own.
  const client = () => new DispatchClient(config.url, credential);
  return {
    // Public: it is sent no token.
    healthz: () =>
      readJson(`${config.url}/healthz`, {}, (status) => status === 200 || status === 503),
    search: (query, options) => client().search(query, options),
    issue: (key) => client().getIssue(key),
    coverage: async () => {
      const url = `${config.url}/api/v1/search/coverage`;
      const deadline = AbortSignal.timeout(DISPATCH_TOOL_DEADLINE_MS);
      return readJson(
        url,
        await credential.headers("GET", url, undefined, deadline),
        (status) => status >= 200 && status < 300,
        deadline
      );
    },
  };
}

/** The lexer over Bun's `SQL`, connected on first use to a Postgres URL or a socket path. */
function postgresLexer(target: string): Lexer & { close(): Promise<void> } {
  let sql: SQL | undefined;
  return {
    async lexemes(key, title, query) {
      if (sql === undefined) {
        // Bun refuses a URL naming a socket directory with `?host=`; the `path` form connects.
        sql = POSTGRES_URL.test(target)
          ? new SQL(target)
          : new SQL({ path: target, username: "postgres", database: "postgres" });
      }
      // The issue row's vector (`migrations/0088_issues_title_lexemes.up.sql`) and search's
      // query (`api/search.go`), every value bound.
      const [row] = LexemeRows.parse(
        await sql`
          select
            tsvector_to_array(
              to_tsvector('english', regexp_replace(${key}::text, ${SEARCH_TEXT_PATTERN}::text, ${SEARCH_TEXT_REPLACEMENT}::text, 'g'))
              || to_tsvector('english', regexp_replace(${title}::text, ${SEARCH_TEXT_PATTERN}::text, ${SEARCH_TEXT_REPLACEMENT}::text, 'g'))
            ) as issue,
            querytree(websearch_to_tsquery('english', ${query}::text)) as query
        `
      );
      return { issue: row.issue, query: queryTreeLexemes(row.query) };
    },
    async close() {
      await sql?.close().catch(() => undefined);
    },
  };
}

async function main(argv: readonly string[]): Promise<number> {
  const prelude = await readCommandLine(argv, parseArguments, "config" satisfies Category);
  if (!prelude.ready) return prelude.code;
  const { options } = prelude;
  const lexer =
    options.lexemeDatabase === undefined ? undefined : postgresLexer(options.lexemeDatabase);
  try {
    return await runChecks(options, {
      dispatch: liveDispatch(prelude.config),
      ...(lexer === undefined ? {} : { lexer }),
      out: (line) => console.log(line),
    });
  } finally {
    await lexer?.close();
  }
}

if (import.meta.main) await runScript(main);
