// The driver of results-many-heads.sh (scripts/e2e/docs/results-many-heads.md). The shell script
// builds the servers and the clients and starts every process; this driver seeds the represented
// case (results-many-heads-fixture.ts), runs each cell's reads through the packaged `dispatch`
// command and the capturing proxy (results-many-heads-proxy.ts), sets the fake GitHub's delay,
// faults and gate for the cell, keeps what each read did in the evidence directory, judges it
// (results-many-heads-answers.ts), and in the end reports every cell and the checker's own
// negative controls.
//
//   bun results-many-heads.ts cells
//       prints each cell's id, the server it runs on (base, head, prior or before), the seeded
//       database it starts from (base, prior or read) and how its server reaches that database
//       (direct, or delayed through the delay proxy), one cell a line, in order
//   bun results-many-heads.ts released
//       prints the label of each released client a chosen cell runs (cell 4's, then cell 5h's),
//       one per line
//   RESULTS_MANY_HEADS_AGENT_TOKEN=<token> RESULTS_MANY_HEADS_DATABASE_URL=<dsn> \
//     RESULTS_MANY_HEADS_WORK=<dir> RESULTS_MANY_HEADS_EVIDENCE=<dir> \
//     bun results-many-heads.ts seed <stack.json>
//       seeds the case into the stack's server and writes <work>/manifest.json
//   ... bun results-many-heads.ts seed-prior <stack.json>
//       has the prior build write what the history cells that start from its writes read: the
//       seeded pull request's intake and a read of the issue it holds a result commit of
//   ... bun results-many-heads.ts seed-read <stack.json>
//       has the head make one cold read of the main issue at production's latency, the template
//       of the cold-read cell that reads after its records expire, and writes the delay proxy's
//       hold from that read's statement cost to <work>/calibration.json
//   ... bun results-many-heads.ts before <id> <stack.json>
//       runs one cell's steps before its server starts, the fake GitHub's and its database's, and
//       prints each setting of its server's own environment as NAME=value, one a line
//   ... bun results-many-heads.ts cell <id> <stack.json>
//       runs one cell against a stack the script started cold for it, into the stack's cell_dir
//   ... bun results-many-heads.ts report
//       reads every chosen cell, runs the checker's negative controls (cell 8), writes
//       <evidence>/summary.json and summary.md, and exits 1 when a head cell failed, an oracle read
//       failed, a control did not fail as it must, or a negative control did not fail
//
// RESULTS_MANY_HEADS_CELLS=<id,...> chooses the cells every mode reads, each id whole or a prefix
// ending in `*`, beside the cells each chosen one is judged against; unset, every cell is chosen.
// A name that chooses no cell stops the `cells` mode with status 2.
//
// stack.json names the stack's URLs (dispatch_url, proxy_url, github_url, nats_url, and
// pg_proxy_url where the cell's server reads its database through the delay proxy), the server's
// log (server_log), the proxy's exchanges directory (exchanges_dir) and the cell's directory
// (cell_dir, <evidence>/cells/<id>); the one the `before` mode reads names no proxy, since the
// proxies start after it. <work>/provenance.json, which the script writes, names each
// server's commit and binary SHA-256, each client's package directory, version and integrity, and
// the runner's CPU count. The agent token and the database URL come through the environment and
// are never printed or written: the proxy redacts every credential header, and a command line is
// kept with its arguments alone. A seed or a cell whose run fails exits 2, naming the step; a
// stack.json the driver cannot read, and a report that cannot read what the run kept, throw, and
// bun exits 1.
import { randomBytes } from "node:crypto";
import { existsSync, mkdirSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { connect, type NatsConnection } from "nats";
import {
  awaitDeliveryIntake,
  type DispatchRun,
  devSignIn,
  dispatchCall,
  issuePath,
  type Json,
  note,
  psql,
  publishPullRequestEnvelope,
  publishRoleHolders,
  runDispatchCommand,
} from "./lib/dispatch-results-rig";
import { holdForStatementCost, productionStatementMs } from "./lib/pg-delay-proxy";
import {
  answerBoundMs,
  answerBoundProblems,
  atAnswerProblems,
  type ColdReadFigures,
  type CredentialRow,
  type CredentialWant,
  causeLinesOf,
  checkBlockOf,
  checkOf,
  checksOfAnswer,
  coldReadControlProblems,
  coldReadProblems,
  coldReadRouteProblems,
  credentialProblems,
  type DiagnosedRead,
  type DiagnosedTarget,
  defaultAnswerProblems,
  dependencies,
  diagnosticFields,
  diagnosticsProblems,
  type FailedDiscoveryRule,
  failedDiscoveryProblems,
  fieldNumber,
  githubCallsByInstallation,
  githubDeadlineText,
  type HistoryTiming,
  type HungCause,
  headReadFailedWords,
  headReadFailedWordsProblems,
  historyPeakProblems,
  historyRateLimitMessage,
  historyReadMessage,
  historyStopProblems,
  historyTimingProblems,
  hungCauseProblems,
  type IntakeWidthEvidence,
  intakeHistoryDeadlineMs,
  intakeHistoryWidth,
  intakeWidthControlProblems,
  intakeWidthProblems,
  isRequestLine,
  type JsonObject,
  type JsonValue,
  jsonDiff,
  type LogFields,
  logFieldsOf,
  logLinesOf,
  maxHistoryCommits,
  mergedOnlyFaultProblems,
  mergedOnlyHealthyProblems,
  namesPullHead,
  normalizeAnswer,
  normalizeText,
  notKnownChecks,
  numberOf,
  objectOf,
  objectsOf,
  oncePerKeyProblems,
  ownDeadlineText,
  parsedJson,
  passLineOf,
  passOf,
  type ReadFailedWordsRule,
  type ReconcileEvidence,
  rateReadingMessage,
  rateReadingProblems,
  readFailedProblems,
  readFailedWordsProblems,
  reconcileProblems,
  resultsReadCallCap,
  type StoredHead,
  standsOf,
  statementMsOf,
  stopControlProblems,
  textDiff,
  textOf,
  unreadAttributionProblems,
} from "./results-many-heads-answers";
import {
  envelopeOf,
  githubSeedOf,
  type HistoryKeys,
  type HistoryManifest,
  type HistoryPullName,
  type HistoryRole,
  historyCaseOf,
  historyEnvelopeOf,
  historyInstallation,
  historyProject,
  historyPullOf,
  historyRepo,
  historyRoles,
  historyTitles,
  historyVerificationOf,
  type IssueRole,
  installations,
  type Manifest,
  manifestOf,
  own,
  project,
  pullsOf,
  repos,
  resultsOf,
  verificationOf,
} from "./results-many-heads-fixture";

const session = "results-many-heads-e2e";
const person = "alice";
/** The delay the fake GitHub holds each commit-pulls request for in the delayed cells: a stated
 *  control that makes a read of one commit at a time outlast the client's bound (486 commits at
 *  130 ms is past 60 s on its own), never a measured GitHub latency. */
const controlDelayMs = 130;
/** The client's own bound on one call, DISPATCH_TOOL_DEADLINE_MS's default, which no cell sets. */
const clientBoundMs = 60_000;
/** The released clients cell 4 runs: the registry's `latest`, the client most reads of the route
 *  came from, and the oldest client that read it. results-many-heads.sh downloads each label the
 *  `released` mode prints. */
const releasedClients = ["latest", "21.93.0", "21.56.0"] as const;
/** The released client cell 5(h) reads beside the head's packed client. The cell needs a client
 *  that prints the bare tally for a check with heads whose pass is not known and predates the
 *  head's words for it, so the version is fixed: 21.104.0 is the first release that prints the
 *  tally (21.103.0 prints none, and 21.93.0 prints `A pass stands: not known` alone), and it
 *  predates the head's words. */
const wordsClient = "21.104.0";
/** The latency the fake GitHub serves every history call at (a pull request's commit pages, its
 *  read, and its history's compare pages) in the cells that time the history read, whose other
 *  reads keep their own cost, and in the cold-read cells: the slowest compare page timed from an
 *  issue pod for cybermonklabs/legion's pull request 10241, whose 28 pages took 0.87 to 1.37 s. */
const historyLatencyMs = 1_370;
/** Production's latency on every route a cold read of the main issue takes, as the fake GitHub's
 *  delays of the cold-read cells: a commit's pull requests at 750 ms, the median timed on
 *  2026-12-21 at 32 calls at once, and every tenth of them at 1,200 ms, the slowest tenth then;
 *  every history call at historyLatencyMs; and a pull request's read, a head's check runs, the
 *  branch and holds compares and the repository's read at 750 ms, a stated value. */
const productionLatency = {
  check_runs: 750,
  commit_pulls: 750,
  compare: 750,
  every_nth: { commit_pulls: { ms: 1_200, nth: 10 } },
  history: historyLatencyMs,
  pull: 750,
  repository: 750,
} as const;
/** How long the 9i cell holds the announced pull request's compare pages: past the intake's own
 *  history deadline (delivery's historyTimeout, two thirds of the intake's 60 s). */
const intakeHoldMs = 45_000;
/** The delivery reconcile interval of every head server but the reconcile cell's, and of the
 *  head's cold read that results-many-heads.sh seeds the cold-read template with: its first head
 *  pass falls anywhere in its first interval (duty/ticker.go), and the head's migration leaves the
 *  template's at-risk rows unproven, so a pass inside a judged read would fetch a key twice. */
const farReconcileInterval = "8760h";
/** How long the rate-reading cell waits for the reading before the core reset after the first
 *  core read the fake recorded, which sets that reset 75 s on. */
const rateReadingWithinMs = 90_000;

const [mode, ...args] = process.argv.slice(2);
const agentToken = process.env.RESULTS_MANY_HEADS_AGENT_TOKEN ?? "";
const databaseUrl = process.env.RESULTS_MANY_HEADS_DATABASE_URL ?? "";
const workDir = process.env.RESULTS_MANY_HEADS_WORK ?? "";
const evidenceDir = process.env.RESULTS_MANY_HEADS_EVIDENCE ?? "";
/** Whether results-many-heads.sh put the delay proxy in front of a cold-read cell's database:
 *  `off` runs those cells on the database directly, the negative control of their statement
 *  cost. */
const pgDelay = process.env.RESULTS_MANY_HEADS_PG_DELAY ?? "on";

function usage(): never {
  process.stderr.write(
    "usage: bun results-many-heads.ts cells | released | seed <stack.json> |\n" +
      "  seed-prior <stack.json> | seed-read <stack.json> | before <id> <stack.json> |\n" +
      "  cell <id> <stack.json> | report\n" +
      "  each mode but cells and released reads RESULTS_MANY_HEADS_AGENT_TOKEN,\n" +
      "  RESULTS_MANY_HEADS_DATABASE_URL, RESULTS_MANY_HEADS_WORK and RESULTS_MANY_HEADS_EVIDENCE\n"
  );
  process.exit(2);
}

function stopped(step: string, error: unknown): never {
  process.stderr.write(
    `${step} failed: ${error instanceof Error ? error.message : String(error)}\n`
  );
  process.exit(2);
}

/** A file this run wrote (the manifest, provenance.json, a stack, a cell's record), read back as
 *  the type its writer wrote it with. */
function readOwn<T>(path: string): T {
  return JSON.parse(readFileSync(path, "utf8")) as T;
}

function writeJson(path: string, value: unknown): void {
  writeFileSync(path, `${JSON.stringify(value, null, 2)}\n`);
}

// --- the cells -------------------------------------------------------------------------------

/** The server a cell runs on: the baseline, this checkout, the prior build the history cells'
 *  controls run, or the build before this checkout's change, whose history walk reads one page at
 *  a time and whose reads of GitHub wait out every try, the control of the never-answering, the
 *  sized and the intake-width cells. */
type ServerLabel = "base" | "head" | "prior" | "before";
/** The seeded database a cell's own is copied from: the baseline's seed, the prior build's seed
 *  on a copy of it (seed-prior), or the head's cold read on another copy of it (seed-read). */
type Template = "base" | "prior" | "read";
/** The cold read of the main issue a cold-read cell makes: the first read after a deploy, or a
 *  read after the records of the read before it expired. */
type ColdRead = "first" | "expired";
type Form = "full" | "brief" | "json" | "at-open" | "at-none" | "v2";
type FaultName = "5a" | "5b" | "5b2" | "5c" | "5d" | "5e" | "5f" | "5g" | "5i";
/** The issue a read reads: the ten-head case's two, or one of the history case's. */
type ReadIssue = IssueRole | HistoryRole;

/** The case a history cell runs (docs/results-many-heads.md, "The history cells"). */
type HistoryCaseName =
  | "merged31"
  | "sized"
  | "reconcile"
  | "read-through"
  | "intake"
  | "a10"
  | "closed-a8"
  | "closed-a10"
  | "seeded-x"
  | "seeded-y"
  | "claim"
  | "overlap"
  | "a15"
  | "diagnosis"
  | "intake-width";

/** A dependency a diagnostics cell plants a failure on, and the status it answers: the read of a
 *  pull request again is through the unproven re-read (`pull-unproven`) or the merge refresh
 *  (`pull-merge`), and `commit-list` is a history's commit list. */
type Dependency =
  | "commit-pulls"
  | "history"
  | "pull"
  | "merge"
  | "check-runs"
  | "repository"
  | "commit-list"
  | "pull-unproven"
  | "pull-merge";
interface Diagnosis {
  readonly dependency: Dependency;
  readonly status: 502 | 429 | 403;
}

/** A route of GitHub a never-answering cell (9m) holds unanswered: a commit's pull requests, a
 *  pull request read again as unproven or for its time of merge, a history's commit list or its
 *  compare pages, a head's check runs, every compare of the own repository (the branch and the
 *  holds compares), or every repository's read (the default branch). */
type HangKind =
  | "commit-pulls"
  | "pull-unproven"
  | "pull-merge"
  | "commit-list"
  | "compare"
  | "check-runs"
  | "compares"
  | "repository";

/** One read of a cell: the client that makes it (a label of provenance.json's clients), its form
 *  (the `dispatch results` flags, or `v2` for `GET /api/v2/issues/{key}/checks`), and the issue. */
interface ReadSpec {
  readonly client: string;
  readonly form: Form;
  readonly issue: ReadIssue;
}

/** How a cell is judged. `oracle` and `client-oracle` are the baseline reads the others are held
 *  to, which must answer for the run to judge anything; `equal` holds a head read to another
 *  cell's; `timeout` is a negative control that must fail at the client's bound; `recorded` is a
 *  base read kept beside its head cell; `fault`, `words`, `concurrent` and `credentials` are the
 *  head cells of cells 5, 5h, 6 and 7 (docs/results-many-heads.md). `words` holds the text the
 *  head's client prints beside the text the `released` client prints, each read on the cell's
 *  one stack. `history` is a head cell of the history case, held beside a prior cell's answer
 *  where `beside` names one, and `history-control` is a prior cell, or the build before's
 *  intake-width cell, that must show the defect the head repairs; `stop-control` is the build
 *  before's read of a history the head walks side by side, which must meet the history deadline
 *  or the client's bound. `hang` is a head cell of a GitHub that never answers a route (9m).
 *  `cold-read` is a head cell of the cold-read cells, and `cold-read-control` the prior build's
 *  cold read, which must end past the bound the head's is held to. */
type Judge =
  | { readonly kind: "oracle" }
  | { readonly kind: "client-oracle" }
  | { readonly kind: "equal"; readonly to: string }
  | { readonly kind: "timeout" }
  | { readonly kind: "recorded" }
  | { readonly kind: "fault"; readonly fault: FaultName; readonly oracle: string }
  | { readonly kind: "words"; readonly released: string }
  | { readonly kind: "concurrent"; readonly to: string }
  | { readonly kind: "credentials"; readonly base: string }
  | { readonly kind: "history"; readonly beside?: string }
  | { readonly kind: "history-control" }
  | { readonly kind: "stop-control" }
  | { readonly kind: "hang" }
  | { readonly kind: "cold-read" }
  | { readonly kind: "unrecorded-pull" }
  | { readonly kind: "cold-read-control" };

interface Cell {
  readonly id: string;
  /** The cell's number in `docs/results-many-heads.md`: 1 to 7, 5a to 5i, 5b2, 9a to 9o, or 9q. */
  readonly plan: string;
  readonly server: ServerLabel;
  readonly delayMs: number;
  readonly fault?: FaultName;
  /** Whether the cell's faults are set again before each read after the first, so every read
   *  meets them rather than a fault the read before it spent. */
  readonly faultsEachRead?: boolean;
  /** The cell's reads, one after another on its one stack, or all at once (`concurrent`). */
  readonly reads: readonly ReadSpec[];
  readonly concurrent?: boolean;
  readonly credentials?: boolean;
  readonly judge: Judge;
  /** The seeded database the cell's own is copied from; the baseline's where unset. */
  readonly template?: Template;
  /** The case a history cell runs, which decides its setup and its judge. */
  readonly history?: HistoryCaseName;
  /** A diagnostics cell's planted failure. */
  readonly diagnosis?: Diagnosis;
  /** A cold-read cell's read, which decides its setup; its server reads its database through the
   *  delay proxy. */
  readonly coldRead?: ColdRead;
  /** A never-answering cell's route GitHub holds unanswered, which decides its setup and its
   *  judge. */
  readonly hang?: HangKind;
}

const mainRead = (form: Form, client = "head"): ReadSpec => ({ client, form, issue: "main" });

/** Every cell, in the order the script runs them: each oracle before the cells held to it, and
 *  each base cell of cells 5 to 7 before its head cell. */
function cellsOf(): Cell[] {
  const cells: Cell[] = [];
  const oracleReads: readonly [string, ReadSpec][] = [
    ["full", mainRead("full")],
    ["brief", mainRead("brief")],
    ["json", mainRead("json")],
    ["at-open", mainRead("at-open")],
    ["at-none", mainRead("at-none")],
    ["v2", mainRead("v2")],
    ["merged-only", { client: "head", form: "json", issue: "merged_only" }],
  ];
  // 1, the oracle: the baseline with no delay. 2: the head, the same reads, each equal to it.
  for (const [name, read] of oracleReads) {
    cells.push({
      delayMs: 0,
      id: `c1-${name}`,
      judge: { kind: "oracle" },
      plan: "1",
      reads: [read],
      server: "base",
    });
  }
  for (const [name, read] of oracleReads) {
    cells.push({
      delayMs: 0,
      id: `c2-${name}`,
      judge: { kind: "equal", to: `c1-${name}` },
      plan: "2",
      reads: [read],
      server: "head",
    });
  }
  cells.push({
    delayMs: 0,
    id: "c9508-unrecorded-pull",
    judge: { kind: "unrecorded-pull" },
    plan: "INFRA-9508",
    reads: [mainRead("json")],
    server: "head",
  });
  // 3: the control delay on every commit-pulls request. The baseline is the negative control.
  for (const form of ["full", "brief"] as const) {
    cells.push({
      delayMs: controlDelayMs,
      id: `c3-base-${form}`,
      judge: { kind: "timeout" },
      plan: "3",
      reads: [mainRead(form)],
      server: "base",
    });
  }
  for (const form of ["full", "brief", "json"] as const) {
    cells.push({
      delayMs: controlDelayMs,
      id: `c3-head-${form}`,
      judge: { kind: "equal", to: `c1-${form}` },
      plan: "3",
      reads: [mainRead(form)],
      server: "head",
    });
  }
  // 4: each released client: base and head with no delay, and the head with the delay.
  for (const client of releasedClients) {
    for (const form of ["full", "brief", "at-open"] as const) {
      cells.push({
        delayMs: 0,
        id: `c4-${client}-base-${form}`,
        judge: { kind: "client-oracle" },
        plan: "4",
        reads: [mainRead(form, client)],
        server: "base",
      });
      cells.push({
        delayMs: 0,
        id: `c4-${client}-head-${form}`,
        judge: { kind: "equal", to: `c4-${client}-base-${form}` },
        plan: "4",
        reads: [mainRead(form, client)],
        server: "head",
      });
    }
    for (const form of ["full", "brief"] as const) {
      cells.push({
        delayMs: controlDelayMs,
        id: `c4-${client}-head-delay-${form}`,
        judge: { kind: "equal", to: `c4-${client}-base-${form}` },
        plan: "4",
        reads: [mainRead(form, client)],
        server: "head",
      });
    }
  }
  // 5: the faults, base beside head; (f) reads twice on one server and database.
  for (const fault of ["5a", "5b", "5b2", "5c", "5d", "5e", "5f"] as const) {
    const reads = fault === "5f" ? [mainRead("json"), mainRead("json")] : [mainRead("json")];
    for (const server of ["base", "head"] as const) {
      cells.push({
        delayMs: 0,
        fault,
        id: `c${fault}-${server}`,
        judge:
          server === "base" ? { kind: "recorded" } : { fault, kind: "fault", oracle: "c1-json" },
        plan: fault,
        reads,
        server,
      });
    }
  }
  for (const form of ["full", "brief", "json"] as const) {
    for (const server of ["base", "head"] as const) {
      cells.push({
        delayMs: 0,
        fault: "5g",
        id: `c5g-${server}-${form}`,
        judge:
          server === "base"
            ? { kind: "recorded" }
            : { fault: "5g", kind: "fault", oracle: "c1-merged-only" },
        plan: "5g",
        reads: [{ client: "head", form, issue: "merged_only" }],
        server,
      });
    }
  }
  // 5h: the words each client prints for the checks a failed discovery leaves not known, the
  // head's packed client and a released one read in turn on one cold stack under 5(b)'s fault,
  // which is set again before the second read.
  cells.push({
    delayMs: 0,
    fault: "5b",
    faultsEachRead: true,
    id: "c5h-head",
    judge: { kind: "words", released: wordsClient },
    plan: "5h",
    reads: [mainRead("brief"), mainRead("brief", wordsClient)],
    server: "head",
  });
  // 5i: 5(b)'s fault read in every form of the default read and at an open head, base beside
  // head, each pair judged as its form's pairs are.
  for (const form of ["full", "brief", "json", "at-open"] as const) {
    for (const server of ["base", "head"] as const) {
      cells.push({
        delayMs: 0,
        fault: "5i",
        id: `c5i-${server}-${form}`,
        judge:
          server === "base"
            ? { kind: "recorded" }
            : { fault: "5i", kind: "fault", oracle: "c1-json" },
        plan: "5i",
        reads: [mainRead(form)],
        server,
      });
    }
  }
  // 6: two default reads at once, the baseline undelayed beside the head with the delay.
  cells.push(
    {
      concurrent: true,
      delayMs: 0,
      id: "c6-base",
      judge: { kind: "recorded" },
      plan: "6",
      reads: [mainRead("full"), mainRead("full")],
      server: "base",
    },
    {
      concurrent: true,
      delayMs: controlDelayMs,
      id: "c6-head",
      judge: { kind: "concurrent", to: "c1-full" },
      plan: "6",
      reads: [mainRead("full"), mainRead("full")],
      server: "head",
    }
  );
  // 7: every credential class a process reaches without a broker or an OIDC issuer.
  for (const server of ["base", "head"] as const) {
    cells.push({
      credentials: true,
      delayMs: 0,
      id: `c7-${server}`,
      judge: server === "base" ? { kind: "recorded" } : { base: "c7-base", kind: "credentials" },
      plan: "7",
      reads: [],
      server,
    });
  }
  cells.push(...historyCellsOf(), ...coldReadCellsOf());
  return cells;
}

/** The cold-read cells (docs/results-many-heads.md, "The cold-read cells"): the main issue read
 *  whole at production's latency (productionLatency) on a database the delay proxy holds each
 *  statement of. 9k is the first read after a deploy, on the prior build's seed, beside the prior
 *  build's read of it, its control; 9l is a read after the records of a read before it expired, on
 *  the head's. Each reads with the head's packed client in `--json`. */
function coldReadCellsOf(): Cell[] {
  return [
    {
      coldRead: "first",
      delayMs: 0,
      id: "c9k-first-read-prior",
      judge: { kind: "cold-read-control" },
      plan: "9k",
      reads: [mainRead("json")],
      server: "prior",
      template: "prior",
    },
    {
      coldRead: "first",
      delayMs: 0,
      id: "c9k-first-read-head",
      judge: { kind: "cold-read" },
      plan: "9k",
      reads: [mainRead("json")],
      server: "head",
      template: "prior",
    },
    {
      coldRead: "expired",
      delayMs: 0,
      id: "c9l-expired-read-head",
      judge: { kind: "cold-read" },
      plan: "9l",
      reads: [mainRead("json")],
      server: "head",
      template: "read",
    },
  ];
}

const historyRead = (issue: HistoryRole): ReadSpec => ({ client: "head", form: "json", issue });

/** The history cells (docs/results-many-heads.md, "The history cells"), each control cell before
 *  the head cell it stands beside. Each reads with the head's packed client in `--json`. */
function historyCellsOf(): Cell[] {
  const cells: Cell[] = [];
  const controls: Readonly<Record<ServerLabel, Judge>> = {
    base: { kind: "history" },
    before: { kind: "stop-control" },
    head: { kind: "history" },
    prior: { kind: "history-control" },
  };
  const cell = (fields: Omit<Cell, "delayMs" | "judge"> & { readonly judge?: Judge }): Cell => ({
    delayMs: 0,
    judge: controls[fields.server],
    ...fields,
  });
  for (const server of ["prior", "before", "head"] as const) {
    cells.push(
      cell({
        history: "merged31",
        id: `c9a-merged31-${server}`,
        plan: "9a",
        reads: [historyRead("merged31")],
        server,
      })
    );
  }
  for (const server of ["before", "head"] as const) {
    cells.push(
      cell({
        history: "sized",
        id: `c9b-sized-${server}`,
        plan: "9b",
        reads: [historyRead("sized")],
        server,
      })
    );
  }
  cells.push(
    cell({ history: "reconcile", id: "c9c-reconcile-head", plan: "9c", reads: [], server: "head" })
  );
  for (const [name, history, issues] of [
    ["read", "read-through", ["y3", "y4", "x5", "y7"]],
    ["intake", "intake", ["y3", "y4", "x5"]],
  ] as const) {
    for (const server of ["prior", "head"] as const) {
      cells.push(
        cell({
          history,
          id: `c9d-${name}-${server}`,
          plan: "9d",
          reads: issues.map(historyRead),
          server,
        })
      );
    }
  }
  cells.push(
    cell({
      history: "a10",
      id: "c9e-a10-head",
      plan: "9e",
      reads: [historyRead("y10")],
      server: "head",
    })
  );
  for (const [name, history, issue] of [
    ["a8", "closed-a8", "w8"],
    ["a10", "closed-a10", "w10"],
  ] as const) {
    cells.push(
      cell({
        history,
        id: `c9f-${name}-closed-prior`,
        plan: "9f",
        reads: [historyRead(issue)],
        server: "prior",
      }),
      cell({
        history,
        id: `c9f-${name}-closed-head`,
        judge: { beside: `c9f-${name}-closed-prior`, kind: "history" },
        plan: "9f",
        reads: [historyRead(issue)],
        server: "head",
      })
    );
  }
  for (const [name, history, issue] of [
    ["x", "seeded-x", "x_seeded"],
    ["y", "seeded-y", "y_seeded"],
  ] as const) {
    for (const server of ["prior", "head"] as const) {
      cells.push(
        cell({
          history,
          id: `c9g-seeded-${name}-${server}`,
          plan: "9g",
          reads: [historyRead(issue)],
          server,
          template: "prior",
        })
      );
    }
  }
  cells.push(
    cell({
      history: "claim",
      id: "c9h-claim-head",
      plan: "9h",
      reads: [mainRead("json"), mainRead("json")],
      server: "head",
    }),
    cell({
      concurrent: true,
      history: "overlap",
      id: "c9h-overlap-head",
      plan: "9h",
      reads: [mainRead("json"), { client: "head", form: "json", issue: "merged_only" }],
      server: "head",
    }),
    cell({
      history: "a15",
      id: "c9i-a15-head",
      plan: "9i",
      reads: [historyRead("y15")],
      server: "head",
    })
  );
  for (const dependency of [
    "commit-pulls",
    "history",
    "pull",
    "merge",
    "check-runs",
    "repository",
  ] as const) {
    for (const status of [502, 429] as const) {
      cells.push(
        cell({
          diagnosis: { dependency, status },
          history: "diagnosis",
          id: `c9j-${dependency}-${status}-head`,
          plan: "9j",
          reads: [
            dependency === "history" || dependency === "pull"
              ? historyRead("y3")
              : mainRead("json"),
          ],
          server: "head",
        })
      );
    }
  }
  // 9m: GitHub never answers one route of the read, at production's timeouts; the build before is
  // the control where the read waits there one call after another past the client's bound.
  for (const hang of hangKinds) {
    const reads =
      hang === "commit-list" || hang === "compare" ? [historyRead("y3")] : [mainRead("json")];
    const servers = hangControlled.includes(hang)
      ? (["before", "head"] as const)
      : (["head"] as const);
    for (const server of servers) {
      cells.push({
        delayMs: 0,
        hang,
        id: `c9m-${hang}-${server}`,
        judge: server === "before" ? { kind: "timeout" } : { kind: "hang" },
        plan: "9m",
        reads,
        server,
      });
    }
  }
  // 9n: a rate limit on a history's commit list; 9o: a pull request read again failing, through
  // the unproven re-read and through the merge refresh.
  for (const status of [403, 429] as const) {
    cells.push(
      cell({
        diagnosis: { dependency: "commit-list", status },
        history: "diagnosis",
        id: `c9n-commit-list-${status}-head`,
        plan: "9n",
        reads: [historyRead("y3")],
        server: "head",
      })
    );
  }
  for (const dependency of ["pull-unproven", "pull-merge"] as const) {
    for (const status of [502, 429] as const) {
      cells.push(
        cell({
          diagnosis: { dependency, status },
          history: "diagnosis",
          id: `c9o-${dependency}-${status}-head`,
          plan: "9o",
          reads: [mainRead("json")],
          server: "head",
        })
      );
    }
  }
  // 9q: the intake reads a pull request of the most commits Dispatch reads at the history latency;
  // the build before, which asks its compare pages one at a time, is the control.
  cells.push(
    cell({
      history: "intake-width",
      id: "c9q-intake-width-before",
      judge: { kind: "history-control" },
      plan: "9q",
      reads: [],
      server: "before",
    }),
    cell({
      history: "intake-width",
      id: "c9q-intake-width-head",
      plan: "9q",
      reads: [],
      server: "head",
    })
  );
  return cells;
}

/** Every route a never-answering cell holds (9m), in the order the cells run. */
const hangKinds: readonly HangKind[] = [
  "commit-pulls",
  "pull-unproven",
  "pull-merge",
  "commit-list",
  "compare",
  "check-runs",
  "compares",
  "repository",
];
/** The routes whose never-answering cell has the build before as its control: those where that
 *  build's read waits on GitHub one call after another past the client's 60 s, its tries of a
 *  commit's pull requests or of a pull request (three of githubapp.RequestTimeout, 20 s, and the
 *  waits between them), and its compares and its repositories' reads one after another. The
 *  build before stops a history's commit list and its compare pages at its own history deadline
 *  (40 s), and its check runs' read at ciReadDeadline (10 s), so those answer inside the bound
 *  there too, and cell 8 plants their controls. */
const hangControlled: readonly HangKind[] = [
  "commit-pulls",
  "pull-unproven",
  "pull-merge",
  "compares",
  "repository",
];

/** The cells a cell is judged against, which a run that chooses it runs too. */
function dependenciesOf(cell: Cell): string[] {
  const j = cell.judge;
  switch (j.kind) {
    case "equal":
    case "concurrent":
      return [j.to];
    case "fault":
      return [j.oracle, cell.id.replace("-head", "-base")];
    case "credentials":
      return [j.base];
    case "history":
      return j.beside === undefined ? [] : [j.beside];
    default:
      return [];
  }
}

/** The cells RESULTS_MANY_HEADS_CELLS chooses, each id whole or a prefix ending in `*`, beside the
 *  cells each of them is judged against, in the order cellsOf runs them; every cell where it is
 *  unset. A name that chooses no cell throws. */
function chosenCells(): Cell[] {
  const all = cellsOf();
  const names = (process.env.RESULTS_MANY_HEADS_CELLS ?? "")
    .split(",")
    .map((name) => name.trim())
    .filter((name) => name !== "");
  if (names.length === 0) return all;
  const chooses = (name: string, id: string) =>
    name.endsWith("*") ? id.startsWith(name.slice(0, -1)) : id === name;
  const unknown = names.filter((name) => !all.some((cell) => chooses(name, cell.id)));
  if (unknown.length > 0) {
    throw new Error(`RESULTS_MANY_HEADS_CELLS names no cell as ${unknown.join(", ")}`);
  }
  const chosen = new Set(
    all.filter((cell) => names.some((name) => chooses(name, cell.id))).map((cell) => cell.id)
  );
  for (let grew = true; grew; ) {
    grew = false;
    for (const cell of all.filter((each) => chosen.has(each.id))) {
      for (const id of dependenciesOf(cell)) {
        if (chosen.has(id)) continue;
        chosen.add(id);
        grew = true;
      }
    }
  }
  return all.filter((cell) => chosen.has(cell.id));
}

// --- what a step reads -----------------------------------------------------------------------

interface Stack {
  readonly dispatch_url: string;
  readonly proxy_url: string;
  readonly github_url: string;
  readonly nats_url: string;
  readonly server_log: string;
  readonly exchanges_dir: string;
  readonly cell_dir: string;
}

/** What results-many-heads.sh wrote of the run's builds: each server it built (the prior build
 *  only where a chosen cell needs it), each client, and the runner's CPU count. */
interface Provenance {
  readonly servers: Readonly<
    Partial<Record<ServerLabel, { commit: string; sha256: string; source: string }>>
  >;
  readonly clients: Readonly<
    Record<string, { dir: string; version: string; integrity: string; source: string }>
  >;
  readonly cpus: number;
}

/** The key of the issue a read reads. */
function issueKeyOf(issue: ReadIssue, manifest: Manifest): string {
  if (issue === "main") return manifest.issue;
  if (issue === "merged_only") return manifest.merged_only_issue;
  return manifest.history.issues[issue];
}

function requireEnvironment(): void {
  const missing = Object.entries({
    RESULTS_MANY_HEADS_AGENT_TOKEN: agentToken,
    RESULTS_MANY_HEADS_DATABASE_URL: databaseUrl,
    RESULTS_MANY_HEADS_EVIDENCE: evidenceDir,
    RESULTS_MANY_HEADS_WORK: workDir,
  }).filter(([, value]) => value === "");
  if (missing.length > 0) {
    process.stderr.write(`${missing.map(([name]) => name).join(", ")} unset\n`);
    usage();
  }
}

/** One fixture route of the fake GitHub, its answer parsed; anything but 2xx stops the step. */
async function fixture(
  stack: Stack,
  method: string,
  path: string,
  body?: unknown
): Promise<JsonObject> {
  const response = await fetch(new URL(path, stack.github_url), {
    body: body === undefined ? undefined : JSON.stringify(body),
    headers: body === undefined ? {} : { "Content-Type": "application/json" },
    method,
  });
  const text = await response.text();
  if (!response.ok) throw new Error(`fake GitHub ${method} ${path}: ${response.status} ${text}`);
  return objectOf(parsedJson(text));
}

/** One request to Dispatch (dispatchCall), its answer as the JSON value dispatchCall parsed. */
async function callJson(
  base: string,
  method: string,
  path: string,
  headers: Record<string, string>,
  body?: Json
): Promise<JsonObject> {
  const answer: unknown = await dispatchCall(base, method, path, headers, body);
  return objectOf(answer === undefined ? null : parsedJson(JSON.stringify(answer)));
}

// --- seed ------------------------------------------------------------------------------------

/** Seeds the represented case into the stack's server through its routes, as
 *  verification-results.ts seeds its cases, and writes the manifest every cell reads. */
async function seed(stack: Stack): Promise<void> {
  const started = Date.now();
  const base = stack.dispatch_url;
  const origin = new URL(base).origin;
  const nats = await connect({ name: "results-many-heads-seed", servers: stack.nats_url });
  const cookie = await devSignIn(base, person);
  const asPerson = (method: string, path: string, body?: Json) =>
    callJson(base, method, path, { Cookie: cookie, Origin: origin }, body);
  const asSession = (method: string, path: string, body?: Json) =>
    callJson(
      base,
      method,
      path,
      { Authorization: `Bearer ${agentToken}` },
      body === undefined ? undefined : { ...body, actor: { id: session, kind: "session" } }
    );

  // The four repositories are installed before anything names one; the whole seed follows once
  // the issues' keys, which its branches and commit messages name, are known.
  await fixture(stack, "PUT", "/__fixture/repos", {
    ...Object.fromEntries(
      repos.map((repo) => [
        repo,
        {
          actions: "read",
          contents: "read",
          default_branch: "main",
          installation_id: installations[repo],
          pull_requests: "read",
        },
      ])
    ),
    [historyRepo]: {
      actions: "read",
      contents: "read",
      default_branch: "main",
      installation_id: historyInstallation,
      pull_requests: "read",
    },
  });
  await asPerson("POST", "/api/v1/projects", {
    key: project,
    name: "Ten heads in three repositories",
  });
  await asSession("PUT", `/api/v1/projects/${project}/default-repository`, { repo: own });
  await asPerson("POST", "/api/v1/projects", {
    key: historyProject,
    name: "Histories longer than GitHub lists",
  });
  await asSession("PUT", `/api/v1/projects/${historyProject}/default-repository`, {
    repo: historyRepo,
  });
  await awaitDeliveryIntake(nats, 60_000, 250);

  const keys: string[] = [];
  for (const title of [
    "Ten open pull requests in three repositories",
    "Merged pull requests only",
  ]) {
    const issue = await asPerson("POST", "/api/v1/issues", {
      force: true,
      project,
      spec: `${title}.\n\n:::requirement{#r1}\nThe default results read compares every head.\n:::\n`,
      title,
    });
    keys.push(textOf(issue.key));
  }
  const [key = "", mergedOnlyKey = ""] = keys;
  const created: Partial<Record<HistoryRole, string>> = {};
  for (const role of historyRoles) {
    const title = historyTitles[role];
    const issue = await asPerson("POST", "/api/v1/issues", {
      force: true,
      project: historyProject,
      spec: `${title}.\n\n:::requirement{#r1}\nThe default results read compares every head.\n:::\n`,
      title,
    });
    created[role] = textOf(issue.key);
  }
  const historyKeys = created as HistoryKeys;
  const history = historyCaseOf(historyKeys);
  const pulls = pullsOf(key, mergedOnlyKey);
  await fixture(stack, "PUT", "/__fixture/repos", githubSeedOf(pulls, "record", history));
  for (const [issue, role] of [
    [key, "main"],
    [mergedOnlyKey, "merged_only"],
  ] as const) {
    await asSession("POST", issuePath(issue, "/artifacts"), {
      content: verificationOf(issue, role),
      name: "verification.md",
    });
    await publishRoleHolders(base, agentToken, issue, { tester: session });
  }
  for (const [role, checks] of Object.entries(history.checks) as [HistoryRole, string[]][]) {
    await asSession("POST", issuePath(historyKeys[role], "/artifacts"), {
      content: historyVerificationOf(historyKeys[role], checks),
      name: "verification.md",
    });
    await publishRoleHolders(base, agentToken, historyKeys[role], { tester: session });
  }
  // A person links the six pull requests of the two linked repositories: the attribution never
  // gives an issue a pull request of a repository it does not resolve to.
  await asPerson("PATCH", issuePath(key), {
    external_links: pulls
      .filter((pull) => pull.repo !== own)
      .map((pull) => ({ url: `https://github.com/${pull.repo}/pull/${pull.number}` })),
  });
  const announced = pulls.filter((pull) => pull.announced);
  for (const pull of announced) {
    await publishPullRequestEnvelope(nats, pull.repo, envelopeOf(pull), "results-many-heads-pr");
  }
  const historyAnnounced = history.pulls.filter((pull) => pull.announce === "seed");
  for (const pull of historyAnnounced) {
    await publishPullRequestEnvelope(
      nats,
      historyRepo,
      historyEnvelopeOf(pull),
      "results-many-heads-pr"
    );
  }
  note(
    `published ${announced.length + historyAnnounced.length} pull_request envelopes; ${pulls.length - announced.length} open pull requests of the ten-head case are announced by none, and ${history.pulls.length - historyAnnounced.length} of the history case's are not yet`
  );

  const repoList = [...repos, historyRepo].map((repo) => `'${repo}'`).join(", ");
  const want = announced.length + historyAnnounced.length;
  const deadline = Date.now() + 180_000;
  for (;;) {
    const stored = Number(
      await psql(databaseUrl, `select count(*) from pull_request_heads where repo in (${repoList})`)
    );
    if (stored >= want) break;
    if (Date.now() >= deadline) {
      throw new Error(`${stored} of ${want} head rows stored after 180 s`);
    }
    await Bun.sleep(500);
  }
  const rows = (
    await psql(
      databaseUrl,
      `select repo, number, head_sha, coalesce(issue_key, 'nobody') from pull_request_heads where repo in (${repoList})`
    )
  ).split("\n");
  const historyCredit: Readonly<Partial<Record<HistoryPullName, string>>> = {
    merged31: historyKeys.merged31,
    own_w10: historyKeys.w10,
    own_w8: historyKeys.w8,
    own_y10: historyKeys.y10,
  };
  for (const pull of [
    ...announced.map((each) => ({
      head: each.head,
      issue: each.repo !== own ? "nobody" : each.issue === "main" ? key : mergedOnlyKey,
      number: each.number,
      repo: each.repo,
    })),
    ...historyAnnounced.map((each) => ({
      head: each.head,
      issue: (each.name === null ? undefined : historyCredit[each.name]) ?? "nobody",
      number: each.number,
      repo: historyRepo,
    })),
  ]) {
    const row = rows.find((line) => line.startsWith(`${pull.repo}|${pull.number}|`));
    if (row !== `${pull.repo}|${pull.number}|${pull.head}|${pull.issue}`) {
      throw new Error(
        `${pull.repo}#${pull.number} is stored as ${row ?? "nothing"}, want ${pull.head} credited to ${pull.issue}`
      );
    }
  }

  const planned = resultsOf(pulls);
  const ids: string[] = [];
  for (const [index, result] of planned.entries()) {
    const answer = await asSession(
      "POST",
      issuePath(result.issue === "main" ? key : mergedOnlyKey, "/results"),
      {
        check: result.check,
        commit: result.commit,
        negative_control: "The same check failed with the change taken out.",
        observed: `synthetic reading ${index + 1} for ${result.check} at ${result.commit.slice(0, 12)}`,
        role: "tester",
        run: "bash scripts/e2e/results-many-heads.sh",
        surface: "cli",
        verdict: result.verdict,
      }
    );
    ids.push(textOf(objectOf(answer.result).id));
  }
  for (const [index, result] of planned.entries()) {
    if (result.retract !== true) continue;
    await asSession("POST", `/api/v1/results/${encodeURIComponent(ids[index] ?? "")}/retract`, {
      reason: "The run it records read the wrong head.",
    });
  }
  for (const [index, result] of history.results.entries()) {
    await asSession("POST", issuePath(historyKeys[result.issue], "/results"), {
      check: result.check,
      commit: result.commit,
      negative_control: "The same check failed with the change taken out.",
      observed: `synthetic history reading ${index + 1} for ${result.check} at ${result.commit.slice(0, 12)}`,
      role: "tester",
      run: "bash scripts/e2e/results-many-heads.sh",
      surface: "cli",
      verdict: "pass",
    });
  }
  // Recording a result reads its commit's pull requests through, and the record phase's seed named
  // no pull request that no envelope announced, so none is stored: the reads must find them.
  for (const pull of [
    ...pulls.filter((each) => !each.announced),
    ...history.pulls
      .filter((each) => each.announce !== "seed")
      .map((each) => ({ number: each.number, repo: historyRepo })),
  ]) {
    const stored = await psql(
      databaseUrl,
      `select count(*) from pull_request_heads where repo = '${pull.repo}' and number = ${pull.number}`
    );
    if (stored !== "0")
      throw new Error(`${pull.repo}#${pull.number} was stored while results were recorded`);
  }
  const counted = await psql(
    databaseUrl,
    `select count(*) || ' results at ' || count(distinct commit_sha) || ' commits' from check_results where check_issue_key = '${key}'`
  );
  const manifest = manifestOf(key, mergedOnlyKey, ids, historyKeys);
  writeJson(join(workDir, "manifest.json"), manifest);
  writeJson(join(evidenceDir, "manifest.json"), manifest);
  writeJson(join(workDir, "github-seed.json"), manifest.github_seed);
  console.log(
    `seed: ${key} holds ${counted}, its six history checks ${manifest.cardinality.rows} results at ${manifest.cardinality.distinct_commits} commits; ${manifest.open_heads.length} open heads in ${new Set(manifest.open_heads.map((head) => head.repo)).size} repositories and ${manifest.merged} merged; ${mergedOnlyKey} has merged pull requests only as far as its envelopes tell; the history case's ${historyRoles.length} issues hold ${history.results.length} results in ${historyRepo}; ${Math.round((Date.now() - started) / 1000)} s`
  );
  await nats.close();
}

// --- one read --------------------------------------------------------------------------------

/** One exchange the proxy recorded, narrowed from its file, with when it reached the proxy and
 *  when its answer ended, in milliseconds since the epoch. */
interface Exchange {
  readonly n: number;
  readonly path: string;
  readonly status: number | null;
  readonly complete: boolean;
  readonly bytes: number;
  readonly ended: boolean;
  readonly t0: number | null;
  readonly t_end: number | null;
}

function exchangesOf(dir: string): Exchange[] {
  if (!existsSync(dir)) return [];
  const out: Exchange[] = [];
  for (const name of readdirSync(dir).filter((each) => each.endsWith(".json"))) {
    let record: JsonObject;
    try {
      record = objectOf(parsedJson(readFileSync(join(dir, name), "utf8")));
    } catch {
      // A record the proxy is writing at this moment; the next read of the directory has it.
      continue;
    }
    out.push({
      bytes: numberOf(record.bytes) ?? 0,
      complete: record.complete === true,
      ended: numberOf(record.t_end) !== null,
      n: numberOf(record.n) ?? 0,
      path: textOf(record.path),
      status: numberOf(record.status),
      t0: numberOf(record.t0),
      t_end: numberOf(record.t_end),
    });
  }
  return out.sort((a, b) => a.n - b.n);
}

/** The server's access-log line for a read: its status, elapsed_ms, db_calls, db_ms and bytes, its
 *  path, its GitHub calls and those of its history reads, and its request's id (log_id). */
interface AccessLine {
  readonly line: string;
  readonly path: string;
  readonly status: number | null;
  readonly elapsed_ms: number | null;
  readonly db_calls: number | null;
  readonly db_ms: number | null;
  readonly bytes: number | null;
  readonly github_calls: number | null;
  readonly github_history_calls: number | null;
  readonly log_id: string;
}

function accessLinesOf(log: string, from: number): AccessLine[] {
  if (!existsSync(log)) return [];
  const out: AccessLine[] = [];
  for (const line of readFileSync(log).subarray(from).toString("utf8").split("\n")) {
    const fields = logFieldsOf(line);
    if (
      fields === undefined ||
      !isRequestLine(fields) ||
      !/^\/api\/v[12]\/issues\/\{key\}\/(results|checks)$/.test(textOf(fields.route))
    ) {
      continue;
    }
    out.push({
      bytes: fieldNumber(fields, "bytes"),
      db_calls: fieldNumber(fields, "db_calls"),
      db_ms: fieldNumber(fields, "db_ms"),
      elapsed_ms: fieldNumber(fields, "elapsed_ms"),
      github_calls: fieldNumber(fields, "github_calls"),
      // A request that made no history call writes no github_history_calls (accesslog).
      github_history_calls: fieldNumber(fields, "github_history_calls") ?? 0,
      line,
      log_id: textOf(fields[diagnosticFields.logId]),
      path: textOf(fields.path),
      status: fieldNumber(fields, "status"),
    });
  }
  return out;
}

/** One answer of the results route (or the v2 checks route) a read's client got, with when its
 *  request reached the proxy and when its answer ended. */
interface AnswerRecord {
  readonly exchange: number;
  readonly path: string;
  readonly status: number | null;
  readonly complete: boolean;
  readonly bytes: number;
  readonly body_file: string;
  readonly t0: number | null;
  readonly t_end: number | null;
}

/** What one read did, as cell.json keeps it. Its stdout and stderr are files beside it. */
interface ReadRecord {
  readonly client: { label: string; version: string; integrity: string; source: string };
  readonly form: Form;
  readonly issue: ReadIssue;
  readonly command: string;
  readonly code: number;
  readonly wall_ms: number;
  readonly stdout_file: string;
  readonly stderr_file: string;
  /** Every answer of the reads this read ran with: its own, or both of two concurrent reads. */
  readonly answers: readonly AnswerRecord[];
  readonly access: readonly AccessLine[];
  /** The request line of this read's own request, found by its issue's path among `access`. */
  readonly request: AccessLine | null;
  readonly github: {
    readonly file: string;
    readonly requests: number;
    readonly fetches: number;
    readonly peak_in_flight: number;
    readonly peak_commit_pulls_in_flight: number;
    readonly peak_compare_history_in_flight: number;
    /** The peak in flight of each route, and of every route together under `*`. */
    readonly peaks: Readonly<Record<string, number>>;
    /** The requests of each route, the fake's count beside the server's github_calls. */
    readonly requests_by_route: Readonly<Record<string, number>>;
    /** The history calls of the read, the fake's count: its pull requests' commit pages, its
     *  reads of a pull request with a history, and its history compare pages. */
    readonly history_calls: number;
    /** When the last of those calls ended, in milliseconds since the epoch, or null. */
    readonly last_history_end: number | null;
    readonly repeated_keys: readonly string[];
    readonly after_release: number;
    readonly gate_fired_key: string | null;
  };
}

/** Evidence from the real POST endpoint, before the fake's counters are reset for the GET. */
interface WriterRun {
  readonly file: string;
  readonly writes: readonly {
    readonly key: string;
    readonly log_id: string;
    readonly wall_ms: number;
  }[];
  readonly hold_recorded: boolean;
}

function discoverySends(snapshot: JsonObject): { sends: number; counted: boolean } {
  const routes = objectOf(snapshot.routes);
  const total = numberOf(objectOf(snapshot.totals).requests);
  let all = 0;
  let sends = 0;
  let counted =
    snapshot.routes !== null && typeof snapshot.routes === "object" &&
    !Array.isArray(snapshot.routes) && total !== null;
  for (const [route, bucket] of Object.entries(routes)) {
    for (const entry of Object.values(objectOf(bucket))) {
      const requests = numberOf(objectOf(entry).requests);
      if (requests === null || requests < 1) {
        counted = false;
        continue;
      }
      all += requests;
      if (route === "commit_pulls" || route === "pull" || route === "pull_commits" ||
          route === "compare_history" || route === "repository") {
        sends += requests;
      }
    }
  }
  return { counted: counted && all === total, sends };
}

function getDiscoveryProblems(snapshot: JsonObject): string[] {
  const { counted, sends } = discoverySends(snapshot);
  const problems: string[] = [];
  if (!counted) problems.push("no reconciled GitHub request counters");
  if (sends !== 0) problems.push(`GET sent ${sends} GitHub discovery requests`);
  return problems;
}

/** One read loaded back for judging: its record, what it printed, and its answers parsed. */
interface LoadedRead {
  readonly record: ReadRecord;
  readonly stdout: string;
  readonly stderr: string;
  readonly answers: readonly (JsonValue | undefined)[];
}

/** The answer a read's client got last, where it was a complete 200, else undefined. */
function answerOf(read: LoadedRead): JsonValue | undefined {
  return read.answers.at(-1);
}

function loadRead(cellDir: string, record: ReadRecord): LoadedRead {
  const answers = record.answers.map((answer) => {
    if (!answer.complete || answer.status !== 200) return undefined;
    try {
      return parsedJson(readFileSync(join(cellDir, answer.body_file), "utf8"));
    } catch {
      return undefined;
    }
  });
  return {
    answers,
    record,
    stderr: readFileSync(join(cellDir, record.stderr_file), "utf8"),
    stdout: readFileSync(join(cellDir, record.stdout_file), "utf8"),
  };
}

function argvOf(read: ReadSpec, manifest: Manifest): string[] {
  const key = issueKeyOf(read.issue, manifest);
  const flags: Readonly<Record<Form, readonly string[]>> = {
    "at-none": ["--at", manifest.at_none],
    "at-open": ["--at", manifest.at_open],
    brief: ["--brief"],
    full: [],
    json: ["--json"],
    v2: [],
  };
  return ["results", "--issue", key, ...flags[read.form]];
}

/** One read's process: the client's own `bin/dispatch` through the proxy, or for `v2` one
 *  request of the checks route with the shared token, timed the same way. */
async function runOne(
  stack: Stack,
  manifest: Manifest,
  provenance: Provenance,
  read: ReadSpec
): Promise<DispatchRun & { readonly command: string }> {
  if (read.form === "v2") {
    const key = issueKeyOf(read.issue, manifest);
    const path = `/api/v2/issues/${encodeURIComponent(key)}/checks`;
    const started = performance.now();
    const response = await fetch(new URL(path, stack.proxy_url), {
      headers: { Authorization: `Bearer ${agentToken}` },
    });
    const body = await response.text();
    return {
      code: response.ok ? 0 : 1,
      command: `GET ${path} with the shared agent token`,
      stderr: response.ok ? "" : `${response.status} ${body.slice(0, 2000)}`,
      stdout: `${response.status} ${body.length} bytes\n`,
      wallMs: Math.round(performance.now() - started),
    };
  }
  const client = provenance.clients[read.client];
  if (client === undefined) throw new Error(`provenance.json names no client ${read.client}`);
  const argv = argvOf(read, manifest);
  const run = await runDispatchCommand([join(client.dir, "bin", "dispatch")], argv, {
    killAfterMs: 3 * clientBoundMs,
    session,
    token: agentToken,
    url: stack.proxy_url,
  });
  return { ...run, command: `dispatch ${argv.join(" ")}` };
}

/** Runs one read, or several at once, after the fake's counts are emptied, and keeps each one's
 *  output, the answers, the access-log lines and the GitHub requests under `name`. `during` runs
 *  beside the reads (5(b2)'s release of the gate). */
async function runReads(
  stack: Stack,
  manifest: Manifest,
  provenance: Provenance,
  reads: readonly ReadSpec[],
  name: string,
  during?: () => Promise<void>
): Promise<ReadRecord[]> {
  await fixture(stack, "PUT", "/__fixture/requests", {});
  const firstExchange = (exchangesOf(stack.exchanges_dir).at(-1)?.n ?? 0) + 1;
  const logFrom = existsSync(stack.server_log) ? statSync(stack.server_log).size : 0;
  const [runs] = await Promise.all([
    Promise.all(reads.map((read) => runOne(stack, manifest, provenance, read))),
    during === undefined ? Promise.resolve() : during(),
  ]);
  // The server may still be writing an answer its client gave up on: wait, bounded, for every
  // exchange of these reads to end, so its end is part of the record.
  const settle = Date.now() + 30_000;
  const open = () =>
    exchangesOf(stack.exchanges_dir).some((each) => each.n >= firstExchange && !each.ended);
  while (Date.now() < settle && open()) await Bun.sleep(250);
  const requests = await fixture(stack, "GET", "/__fixture/requests");
  const githubFile = `${name}.github-requests.json`;
  writeJson(join(stack.cell_dir, githubFile), requests);
  const totals = objectOf(requests.totals);
  const peaks = objectOf(requests.peak_in_flight);
  const repeated: string[] = [];
  for (const [route, keys] of Object.entries(objectOf(requests.routes))) {
    for (const [key, counts] of Object.entries(objectOf(keys))) {
      const fetches = numberOf(objectOf(counts).fetches) ?? 0;
      if (fetches > 1) repeated.push(`${route} ${key} (${fetches} fetches)`);
    }
  }
  const answers: AnswerRecord[] = exchangesOf(stack.exchanges_dir)
    .filter((each) => each.n >= firstExchange)
    .filter((each) => /^\/api\/v[12]\/issues\/[^/]+\/(results|checks)(\?|$)/.test(each.path))
    .map((each) => ({
      body_file: join("exchanges", `${each.n}.body`),
      bytes: each.bytes,
      complete: each.complete,
      exchange: each.n,
      path: each.path,
      status: each.status,
      t0: each.t0,
      t_end: each.t_end,
    }));
  const access = accessLinesOf(stack.server_log, logFrom);
  // A history call is one of a history read's: a pull request's commit pages, a read of a pull
  // request with a history, or a page of its history's compare (fake-github.ts, isHistoryCall).
  const historyPulls = new Set(
    Object.values(manifest.history.pulls)
      .filter((pull) => pull.compare_key !== null)
      .map((pull) => pull.key)
  );
  const historyCalls = objectsOf(requests.log).filter(
    (entry) =>
      entry.route === "pull_commits" ||
      entry.route === "compare_history" ||
      (entry.route === "pull" && historyPulls.has(textOf(entry.key)))
  );
  const historyEnds = historyCalls.map((entry) => numberOf(entry.t1) ?? 0).filter((t1) => t1 > 0);
  const github = {
    after_release: objectsOf(requests.log).filter((entry) => entry.gate === "after_release").length,
    fetches: numberOf(totals.fetches) ?? 0,
    file: githubFile,
    gate_fired_key: textOf(objectOf(objectOf(requests.gate).fired).key) || null,
    history_calls: historyCalls.length,
    last_history_end: historyEnds.length === 0 ? null : Math.max(...historyEnds),
    peak_commit_pulls_in_flight: numberOf(peaks.commit_pulls) ?? 0,
    peak_compare_history_in_flight: numberOf(peaks.compare_history) ?? 0,
    peak_in_flight: numberOf(peaks["*"]) ?? 0,
    peaks: Object.fromEntries(
      Object.entries(peaks).map(([route, peak]) => [route, numberOf(peak) ?? 0])
    ),
    repeated_keys: repeated,
    requests: numberOf(totals.requests) ?? 0,
    requests_by_route: Object.fromEntries(
      Object.entries(objectOf(totals.routes)).map(([route, total]) => [
        route,
        numberOf(objectOf(total).requests) ?? 0,
      ])
    ),
  };
  return runs.map((run, index) => {
    const read = reads[index] ?? mainRead("full");
    const label = reads.length === 1 ? name : `${name}-${index + 1}`;
    writeFileSync(join(stack.cell_dir, `${label}.stdout`), run.stdout);
    writeFileSync(join(stack.cell_dir, `${label}.stderr`), run.stderr);
    const client = provenance.clients[read.client];
    const issuePrefix = `/issues/${encodeURIComponent(issueKeyOf(read.issue, manifest))}/`;
    return {
      access,
      // Two reads at once of one issue keep each other's answers; of two issues, their own.
      answers: answers.filter((answer) => answer.path.includes(issuePrefix)),
      client: {
        integrity: client?.integrity ?? "",
        label: read.client,
        source: client?.source ?? "",
        version: client?.version ?? "",
      },
      code: run.code,
      command: run.command,
      form: read.form,
      github,
      issue: read.issue,
      request: access.find((line) => line.path.includes(issuePrefix)) ?? null,
      stderr_file: `${label}.stderr`,
      stdout_file: `${label}.stdout`,
      wall_ms: run.wallMs,
    };
  });
}

// --- faults ------------------------------------------------------------------------------------

/** The faults each fault cell sets on the fake GitHub before its reads. A 502 is answered until
 *  the three tries of one fetch are spent; a 500 once, since Dispatch retries only a timeout, a
 *  502 and a 504; the unannounced head's commits always, so the second read of 5(f) meets the same
 *  failure. 5(d) fails every comparison of the own repository once, both branch checks' among
 *  them, and 5(i) sets 5(b)'s. */
function faultsOf(fault: FaultName | undefined, manifest: Manifest): Record<string, unknown>[] {
  const t = manifest.targets;
  const pulls = (key: string, status: number, count: number) => ({
    count,
    key,
    route: "commit_pulls",
    status,
  });
  switch (fault) {
    case "5a":
      return [pulls(t.unannounced_head, 502, 3)];
    case "5b":
    case "5i":
      return [pulls(t.unannounced_head, 500, 1)];
    case "5c":
      return t.closed_history.map((key) => pulls(key, 500, 1));
    case "5d":
      return [{ count: 1, repo: manifest.own, route: "compare", status: 500 }];
    case "5e":
      return [{ count: 1, key: t.ci_head, route: "check_runs", status: 500 }];
    case "5f":
      return [{ count: 1_000_000, key: t.unannounced_commits, route: "pull_commits", status: 500 }];
    case "5g":
      return [pulls(t.merged_only_revealing, 500, 1)];
    default:
      return [];
  }
}

// --- the history cells' setup ------------------------------------------------------------------

/** GitHub's answer to a request past a secondary rate limit, which a 429 cell plants. */
const secondaryLimit = {
  body: {
    documentation_url:
      "https://docs.github.com/rest/using-the-rest-api/rate-limits-for-the-rest-api#about-secondary-rate-limits",
    message:
      "You have exceeded a secondary rate limit. Please wait a few minutes before you try again.",
  },
  headers: { "retry-after": "60" },
};

/** GitHub's answer to a request past an installation's rate limit: the 403 whose
 *  `x-ratelimit-remaining` is 0, with the moment of its reset. */
function primaryLimitOf(installation: number): {
  readonly body: Record<string, string>;
  readonly headers: Record<string, string>;
} {
  return {
    body: {
      documentation_url:
        "https://docs.github.com/rest/using-the-rest-api/rate-limits-for-the-rest-api",
      message: `API rate limit exceeded for installation ID ${installation}.`,
    },
    headers: {
      "x-ratelimit-remaining": "0",
      "x-ratelimit-reset": String(Math.floor(Date.now() / 1000) + 600),
    },
  };
}

/** A diagnostics cell's planted fault, three answers for each key it matches, so a 502's three
 *  tries are spent, and what a diagnostic line of its read must name: the repository, the keys of
 *  the read the fault failed, and the fault's status. The history, pull-request and commit-list
 *  reads are #12003's, the read-through of y3's result at its head; a rate limit there is answered
 *  up, so Delivery's line of the failed history read names #12003, and for a rate limit on the
 *  commit list (9n) that line is the one the target names. The pull request read again (9o) is
 *  targets.merged_reread, whose cause line names the dependency `a pull request`. */
function diagnosisOf(
  diagnosis: Diagnosis,
  manifest: Manifest
): { readonly fault: Record<string, unknown>; readonly target: DiagnosedTarget } {
  const t = manifest.targets;
  const a3 = manifest.history.pulls.a3;
  const { status } = diagnosis;
  const fault = (fields: Record<string, unknown>, installation = heldInstallation(manifest)) => ({
    count: 3,
    status,
    ...(status === 429 ? secondaryLimit : status === 403 ? primaryLimitOf(installation) : {}),
    ...fields,
  });
  switch (diagnosis.dependency) {
    case "commit-pulls":
      return {
        fault: fault({ key: t.unannounced_head, route: "commit_pulls" }),
        target: { names: { commit: commitOf(t.unannounced_head) }, repo: manifest.own, status },
      };
    case "history":
      return {
        fault: fault({ key: a3.compare_key, route: "compare_history" }),
        target: { names: { number: String(a3.number) }, repo: manifest.history.repo, status },
      };
    case "pull":
      return {
        fault: fault({ key: a3.key, route: "pull" }),
        target: { names: { number: String(a3.number) }, repo: manifest.history.repo, status },
      };
    case "commit-list":
      return {
        fault: fault({ key: a3.key, route: "pull_commits" }, manifest.history.installation),
        target: {
          message: historyRateLimitMessage,
          names: { number: String(a3.number) },
          repo: manifest.history.repo,
          status,
        },
      };
    case "pull-unproven":
    case "pull-merge": {
      const number = String(t.merged_reread);
      return {
        fault: fault({ key: `${manifest.own}#${number}`, route: "pull" }),
        target: { names: { dependency: dependencies.pull, number }, repo: manifest.own, status },
      };
    }
    case "merge": {
      // The one compare the read makes of the own repository asks whether the issue's last merge,
      // #1196's merge commit, where c-after's result is, holds #1100's, where c-default's is.
      const commit = manifest.recorded.find((each) => each.check === "c-default")?.commit ?? "";
      const merge = manifest.recorded.find((each) => each.check === "c-after")?.commit ?? "";
      return {
        fault: fault({ repo: manifest.own, route: "compare" }),
        target: { names: { commit, merge }, repo: manifest.own, status },
      };
    }
    case "check-runs":
      return {
        fault: fault({ key: t.ci_head, route: "check_runs" }),
        target: { names: { commit: commitOf(t.ci_head) }, repo: manifest.own, status },
      };
    case "repository":
      return {
        fault: fault({ key: manifest.own, route: "repository" }),
        target: {
          names: { dependency: dependencies.defaultBranch },
          repo: manifest.own,
          status,
        },
      };
  }
}

/** What a never-answering cell (9m) plants and holds its head read to: the fault that leaves each
 *  request of its route unanswered until its caller goes away, the cause lines its read must
 *  write, the dependencies a read makes one call after another there, of which the read's
 *  deadline must cut one (`chained`), and the checks that route could change, each of which must
 *  read not known for read_failed. A read of three tries (a commit's pull requests, a pull
 *  request, a history's commit list or compare pages) meets the read's deadline, so its error
 *  holds that deadline's cause; a check runs' read ends at its own ciReadDeadline, and one try of
 *  a compare or of a repository's read at githubapp.RequestTimeout, so their errors hold
 *  either. */
interface Hang {
  readonly fault: HangFault;
  readonly causes: readonly HungCause[];
  readonly chained: readonly string[];
  readonly checks: readonly string[];
}

/** A fault of the fake GitHub (FakeFault, fake-github.ts) whose status `never` holds each request
 *  of `route` it matches unanswered: of `key`, of any key of `repo`, or of any key where both are
 *  unset. A type, not an interface, so it is one of the records the faults route takes. */
type HangFault = {
  readonly route: string;
  readonly key?: string | null;
  readonly repo?: string;
  readonly count: number;
  readonly status: "never";
};

function hangOf(kind: HangKind, manifest: Manifest): Hang {
  const t = manifest.targets;
  const own = manifest.own;
  const a3 = manifest.history.pulls.a3;
  const never = (fields: Pick<HangFault, "route" | "key" | "repo">): HangFault => ({
    count: 1_000_000,
    status: "never",
    ...fields,
  });
  const tries = [githubDeadlineText];
  const oneTry = [githubDeadlineText, ownDeadlineText];
  const history = (route: string, key: string | null): Hang => ({
    causes: [
      {
        dependency: dependencies.commitPulls,
        errors: tries,
        names: { commit: a3.head },
        repo: manifest.history.repo,
      },
    ],
    chained: [],
    checks: manifest.history.checks.y3 ?? [],
    fault: never({ key, route }),
  });
  switch (kind) {
    case "commit-pulls":
      return {
        causes: [
          {
            dependency: dependencies.commitPulls,
            errors: tries,
            names: { commit: commitOf(t.unannounced_head) },
            repo: own,
          },
        ],
        chained: [],
        checks: manifest.checks
          .filter((check) => check.issue === "main" && check.when === "before_merge")
          .map((check) => check.id),
        fault: never({ key: t.unannounced_head, route: "commit_pulls" }),
      };
    case "pull-unproven":
    case "pull-merge":
      return {
        causes: [
          {
            dependency: dependencies.pull,
            errors: tries,
            names: { number: String(t.merged_reread) },
            repo: own,
          },
        ],
        chained: [],
        checks: ["c-after", "c-default"],
        fault: never({ key: `${own}#${t.merged_reread}`, route: "pull" }),
      };
    case "commit-list":
      return history("pull_commits", a3.key);
    case "compare":
      return history("compare_history", a3.compare_key);
    case "check-runs":
      return {
        causes: [
          {
            dependency: dependencies.checkRuns,
            errors: oneTry,
            names: { commit: commitOf(t.ci_head) },
            repo: own,
          },
        ],
        chained: [],
        checks: ["c-ci"],
        fault: never({ key: t.ci_head, route: "check_runs" }),
      };
    case "compares": {
      const commit = manifest.recorded.find((each) => each.check === "c-default")?.commit ?? "";
      const merge = manifest.recorded.find((each) => each.check === "c-after")?.commit ?? "";
      return {
        causes: [
          {
            dependency: dependencies.onBranch,
            errors: oneTry,
            names: { branch: "main" },
            repo: own,
          },
          { dependency: dependencies.holds, errors: oneTry, names: { commit, merge }, repo: own },
        ],
        chained: [dependencies.onBranch, dependencies.holds],
        checks: ["d-branch-1", "d-branch-2", "d-branch-3", "d-branch-4", "c-default"],
        fault: never({ repo: own, route: "compare" }),
      };
    }
    case "repository":
      // The failed read of the own repository fails the discovery of each of its result commits
      // the read reads through, the unannounced #404's head among them, which leaves every
      // before_merge check not known (readThroughHead), and leaves c-after, c-default and the
      // d-branch checks, whose results are all of the own repository, without its default branch
      // and with their merges unread (branchesIn): every check of the main issue.
      return {
        causes: [own, ...manifest.linked].map((repo) => ({
          dependency: dependencies.defaultBranch,
          errors: oneTry,
          names: {},
          repo,
        })),
        chained: [dependencies.defaultBranch],
        checks: manifest.checks.filter((check) => check.issue === "main").map((check) => check.id),
        fault: never({ route: "repository" }),
      };
  }
}

/** The faults a cell sets before its reads: a never-answering cell's hang, a fault cell's
 *  (faultsOf), and a history cell's (historyFaultsOf). */
function faultsOfCell(cell: Cell, manifest: Manifest): Record<string, unknown>[] {
  if (cell.hang !== undefined) return [hangOf(cell.hang, manifest).fault];
  return cell.history === undefined
    ? faultsOf(cell.fault, manifest)
    : historyFaultsOf(cell, manifest);
}

/** The faults a history cell sets before its reads: 5(b)'s on the unannounced head's commit for
 *  the claim cell, 5(b)'s and 5(g)'s for the two issues of the overlap cell, and a diagnostics
 *  cell's own. The 9i cell sets its own after the intake (runCell). */
function historyFaultsOf(cell: Cell, manifest: Manifest): Record<string, unknown>[] {
  if (cell.history === "claim") return faultsOf("5b", manifest);
  if (cell.history === "overlap") return [...faultsOf("5b", manifest), ...faultsOf("5g", manifest)];
  if (cell.diagnosis !== undefined) return [diagnosisOf(cell.diagnosis, manifest).fault];
  return [];
}

/** The delays a cell sets on the fake GitHub before its reads (PUT /__fixture/delays): the
 *  measured history latency for the cells that time the history read, the reconcile's and the
 *  intake-width cell's, production's latency for the cold-read cells, and the control delay
 *  elsewhere. */
function delaysOf(cell: Cell): Readonly<Record<string, unknown>> {
  if (cell.coldRead !== undefined) return productionLatency;
  if (
    cell.history === "merged31" ||
    cell.history === "sized" ||
    cell.history === "reconcile" ||
    cell.history === "intake-width"
  ) {
    return { history: historyLatencyMs };
  }
  return cell.delayMs > 0 ? { commit_pulls: cell.delayMs } : {};
}

/** The history pull requests whose envelopes a cell publishes before its reads, through
 *  Delivery's intake. */
function envelopesOf(cell: Cell): HistoryPullName[] {
  if (cell.server === "head") {
    if (cell.history === "merged31") return ["long_a", "long_b", "long_c", "sized"];
    if (cell.history === "sized") return ["sized"];
    if (cell.history === "closed-a8") return ["closed_a8"];
    if (cell.history === "closed-a10") return ["closed_a10"];
    if (cell.history === "a10") return ["a10"];
  }
  if (cell.history === "intake") return ["a3", "a4", "a5"];
  if (cell.history === "a15") return ["a15"];
  if (cell.history === "intake-width") return ["width"];
  return [];
}

/** The history pull requests whose stored head rows a cell's judge reads. */
function judgedPullsOf(cell: Cell): HistoryPullName[] {
  switch (cell.history) {
    case "merged31":
      return ["long_a", "long_b", "long_c", "sized"];
    case "sized":
      return ["sized"];
    case "read-through":
      return ["a3", "a4", "a5", "a7"];
    case "intake":
      return ["a3", "a4", "a5"];
    case "a10":
      return ["a10"];
    case "a15":
      return ["a15"];
    case "intake-width":
      return ["width"];
    case "reconcile":
      return ["sized"];
    case "seeded-x":
    case "seeded-y":
      return ["seeded"];
    default:
      return [];
  }
}

/** The stored head rows of the named history pull requests, null where none is stored. The prior
 *  build and the baseline have no whole-read marker, so their rows read unmarked. */
async function storedHeadsOf(
  history: HistoryManifest,
  names: readonly HistoryPullName[],
  server: ServerLabel
): Promise<Record<string, StoredHead | null>> {
  if (names.length === 0) return {};
  const marked =
    server === "head" || server === "before" ? "attribution_whole_read_at is not null" : "false";
  const numbers = names.map((name) => history.pulls[name].number);
  const rows = (
    await psql(
      databaseUrl,
      `select number, coalesce(issue_key, ''), attribution_source, attribution_complete, ${marked} from pull_request_heads where lower(repo) = lower('${history.repo}') and number in (${numbers.join(", ")})`
    )
  ).split("\n");
  const out: Record<string, StoredHead | null> = {};
  for (const name of names) {
    const row = rows.find((line) => line.startsWith(`${history.pulls[name].number}|`));
    const [, issue = "", source = "", complete = "", whole = ""] = row?.split("|") ?? [];
    out[name] =
      row === undefined
        ? null
        : { complete: complete === "t", issue, marked: whole === "t", source };
  }
  return out;
}

/** One envelope a cell published, by the pull request's name, with its event id: the delivery id
 *  the intake's writes carry (the envelope's source_event_id), and the moment the driver published
 *  it, in milliseconds since the epoch. */
interface PublishedEnvelope {
  readonly name: HistoryPullName;
  readonly number: number;
  readonly event_id: string;
  readonly published_ms: number;
}

/** An intake's fake counters end at the head write, before any results POST or GET. */
interface HistoryIntake extends PublishedEnvelope {
  readonly file: string;
  readonly stored_ms: number;
}

/** Publishes each named history pull request's envelope and waits, bounded by `waitMs`, for the
 *  intake to store each one's head row. */
async function publishHistoryEnvelopes(
  nats: NatsConnection,
  manifest: Manifest,
  names: readonly HistoryPullName[],
  waitMs: number
): Promise<PublishedEnvelope[]> {
  const history = historyCaseOf(manifest.history.issues);
  const published: PublishedEnvelope[] = [];
  for (const name of names) {
    const pull = historyPullOf(history.pulls, name);
    const payload = historyEnvelopeOf(pull);
    const eventId = `results-many-heads-${name}-${pull.number}-${payload.action}-${pull.head.slice(0, 7)}`;
    const publishedMs = Date.now();
    await publishPullRequestEnvelope(
      nats,
      historyRepo,
      payload,
      "results-many-heads-history",
      eventId
    );
    published.push({ event_id: eventId, name, number: pull.number, published_ms: publishedMs });
  }
  const numbers = published.map((each) => each.number).join(", ");
  const deadline = Date.now() + waitMs;
  for (;;) {
    const stored = Number(
      await psql(
        databaseUrl,
        `select count(*) from pull_request_heads where lower(repo) = lower('${historyRepo}') and number in (${numbers})`
      )
    );
    if (stored >= published.length) return published;
    if (Date.now() >= deadline) {
      throw new Error(
        `${stored} of ${published.length} head rows (${numbers}) stored after ${waitMs} ms`
      );
    }
    await Bun.sleep(500);
  }
}

/** What the reconcile cell keeps of its one pass: waits, bounded, until the sized pull request's
 *  head row and delivery row are both read whole, then reads both rows, the server's Delivery
 *  history lines of it, and the fake's requests of it since the server started (the pass runs as
 *  the process starts, so no count is emptied before it). */
async function reconcileEvidenceOf(stack: Stack, manifest: Manifest): Promise<ReconcileEvidence> {
  const sized = manifest.history.pulls.sized;
  const where = `lower(repo) = lower('${manifest.history.repo}') and number = ${sized.number}`;
  const deadline = Date.now() + 180_000;
  let delivery = "";
  for (;;) {
    const head = (await storedHeadsOf(manifest.history, ["sized"], "head")).sized;
    delivery = await psql(
      databaseUrl,
      `select (attribution_whole_read_at is not null)::text || '|' || (attribution_title_keys is not null)::text from delivery_pull_requests where ${where}`
    );
    const read = head?.complete === true && head.marked && delivery === "true|true";
    if (read || Date.now() >= deadline) {
      break;
    }
    await Bun.sleep(1_000);
  }
  // The refresh's and the backfill's lines follow their writes by a moment.
  await Bun.sleep(2_000);
  const requests = await fixture(stack, "GET", "/__fixture/requests");
  writeJson(join(stack.cell_dir, "pass.github-requests.json"), requests);
  const routes = objectOf(requests.routes);
  const requestsOf = (route: string, key: string | null) =>
    key === null ? 0 : (numberOf(objectOf(objectOf(routes[route])[key]).requests) ?? 0);
  const [marked = "", read = ""] = delivery.split("|");
  return {
    compare_pages: requestsOf("compare_history", sized.compare_key),
    delivery: delivery === "" ? null : { marked: marked === "true", read: read === "true" },
    head: (await storedHeadsOf(manifest.history, ["sized"], "head")).sized ?? null,
    lines: logLinesOf(readFileSync(stack.server_log, "utf8"))
      .filter(
        (line) =>
          line.msg === historyReadMessage &&
          textOf(line.repo).toLowerCase() === manifest.history.repo &&
          textOf(line.number) === String(sized.number)
      )
      .map((line) => ({
        calls: fieldNumber(line, "calls"),
        whole: line.whole === true || textOf(line.whole) === "true",
      })),
    list_pages: requestsOf("pull_commits", sized.key),
    pull_reads: requestsOf("pull", sized.key),
    want_pages: sized.pages,
  };
}

function historyCallsOf(snapshot: JsonObject, pull: HistoryManifest["pulls"][HistoryPullName]) {
  return objectsOf(snapshot.log).filter((entry) =>
    entry.route === "compare_history"
      ? entry.key === pull.compare_key
      : (entry.route === "pull_commits" || entry.route === "pull") && entry.key === pull.key
  );
}

/** What the intake-width cell keeps of its intake of the width pull request, once the intake
 *  stored its head row, which it writes once, after its history read: the moment the driver
 *  published the envelope; the row's completeness and the moment a whole read marked it
 *  (attribution_whole_read_at, the database's clock_timestamp() at the write, which runs on the
 *  runner's clock as the driver does); and the fake's counts since the envelope. */
async function intakeWidthEvidenceOf(
  manifest: Manifest,
  intake: HistoryIntake,
  requests: JsonObject
): Promise<IntakeWidthEvidence> {
  const width = manifest.history.pulls.width;
  const announced = intake.published_ms;
  const row = await psql(
    databaseUrl,
    `select attribution_complete, round(extract(epoch from attribution_whole_read_at) * 1000) from pull_request_heads where lower(repo) = lower('${manifest.history.repo}') and number = ${width.number}`
  );
  const historyEnds = historyCallsOf(requests, width)
    .map((entry) => numberOf(entry.t1) ?? 0)
    .filter((t1) => t1 > 0);
  const routes = objectOf(requests.routes);
  const pagesOf = (route: string, key: string | null) =>
    key === null ? 0 : Object.keys(objectOf(objectOf(objectOf(routes[route])[key]).pages)).length;
  const [complete = "", wholeRead = ""] = row.split("|");
  return {
    announced_ms: announced,
    compare_pages: pagesOf("compare_history", width.compare_key),
    compare_peak: numberOf(objectOf(requests.peak_in_flight).compare_history) ?? 0,
    complete: complete === "t",
    last_history_ms: historyEnds.length === 0 ? null : Math.max(...historyEnds),
    list_pages: pagesOf("pull_commits", width.key),
    number: width.number,
    want_pages: width.pages,
    whole_read_ms: wholeRead === "" ? null : Number(wholeRead),
  };
}

/** The calls of caller kind commit_history the server's /metrics counts, by installation. */
async function historyMetricsOf(stack: Stack): Promise<Record<string, number>> {
  const response = await fetch(new URL("/metrics", stack.dispatch_url));
  const text = await response.text();
  if (!response.ok) {
    throw new Error(`GET /metrics answered ${response.status} ${text.slice(0, 300)}`);
  }
  writeFileSync(join(stack.cell_dir, "metrics.txt"), text);
  return githubCallsByInstallation(text, "commit_history");
}

/** Waits for the rate reading before the core reset of the history installation, bounded
 *  by rateReadingWithinMs after the first core read the writer's snapshot recorded. */
async function awaitRateReading(
  stack: Stack,
  manifest: Manifest,
  first: number | null
): Promise<void> {
  if (first === null) return;
  const installation = String(manifest.history.installation);
  while (Date.now() < first + rateReadingWithinMs) {
    const read = logLinesOf(readFileSync(stack.server_log, "utf8")).some(
      (line) =>
        line.msg === rateReadingMessage &&
        textOf(line.installation_id) === installation &&
        line.before_reset === true
    );
    if (read) break;
    await Bun.sleep(1_000);
  }
}

/** The SQL the reconcile cell runs on its copy of the baseline's seed before its server starts,
 *  in the baseline's schema: the sized pull request's head row, complete from a cut list at rule
 *  14 and read, which the head's migration leaves incomplete and its rule arm offers; an unread
 *  delivery row of it; the delivery settings PutSettings writes (delivery/store.go), with the
 *  history repository, which the fake grants Actions and Pull-requests reads on, as the deploy
 *  repository and the sized pull request's author as the population, as verification-results.ts
 *  saves them; and no served period of the reconcile's lease, which a seed server's head pass may
 *  have served (a served period's row is keyed `<lease>/<period_ns>` beside the bare name,
 *  duty/exclusive.go). */
function reconcileSeedSQL(manifest: Manifest): string {
  const history = historyCaseOf(manifest.history.issues);
  const sized = historyPullOf(history.pulls, "sized");
  const repo = manifest.history.repo;
  const url = `https://github.com/${repo}/pull/${sized.number}`;
  const actor = JSON.stringify({ id: session, kind: "session" });
  return [
    `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at) values ('${repo}', ${sized.number}, '${sized.head}', '${sized.head_ref}', 'main', 'merged', null, 'none', '${sized.title}', '${url}', '${sized.updated_at}', now(), 14, '${sized.merge_commit}', '${sized.merged_at}')`,
    `insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, merge_commit_sha) values ('${repo}', ${sized.number}, '${sized.title}', '${url}', 'octocat', '${sized.updated_at}', '${sized.merged_at}', '${sized.merge_commit}')`,
    `insert into delivery_settings (singleton, deploy_repo, deploy_workflow_path, production_job_names, pr_checks_workflow_path, population_authors, updated_by) values (true, '${repo}', '.github/workflows/deploy.yml', array['release'], '.github/workflows/checks.yml', array['octocat'], '${actor}'::jsonb)`,
    "delete from duty_passes where lease = 'delivery-reconcile' or starts_with(lease, 'delivery-reconcile/')",
  ].join("; ");
}

/** A cold-read cell's steps before its server starts, on its copy of the template
 *  (docs/results-many-heads.md, "The cold-read cells"). Every commit-pulls record moves past its
 *  end, a long hold's as well as a settle's, and each branch answer of the 48 commits off the
 *  default branch past its five minutes, as production's had at the read the cells stand for. 9k
 *  also credits the 41 merged pull requests of manifest.cold_read by title, which the head's
 *  migration leaves unproven and its read reads again through their commit lists, and has the fake
 *  serve each with a branch and a body that name no issue, so the title alone credits it. 9l
 *  requires the 48 branch answers its template's read wrote. */
async function prepareColdRead(cold: ColdRead, stack: Stack, manifest: Manifest): Promise<void> {
  const { off_branch_commits: offBranch, title_credited: credited } = manifest.cold_read;
  const own = manifest.own;
  const offBranchRows = `repo = '${own}' and branch = 'main' and sha in (${offBranch.map((commit) => `'${commit}'`).join(", ")})`;
  const creditedRows = `lower(repo) = lower('${own}') and number in (${credited.join(", ")})`;
  if (cold === "expired") {
    const held = await psql(
      databaseUrl,
      `select count(*) from branch_commits where ${offBranchRows} and not on_branch`
    );
    if (held !== String(offBranch.length)) {
      throw new Error(
        `the template's read stored ${held} of the ${offBranch.length} answers that a commit off the default branch is not on it`
      );
    }
  }
  const statements = [
    "update commit_pull_reads set not_before = now() - interval '1 second'",
    `update branch_commits set checked_at = now() - interval '6 minutes' where ${offBranchRows}`,
  ];
  if (cold === "first") {
    statements.push(
      `update pull_request_heads set attribution_source = 'title_body' where ${creditedRows}`
    );
  }
  await psql(databaseUrl, statements.join("; "));
  if (cold !== "first") return;
  const titled = await psql(
    databaseUrl,
    `select count(*) from pull_request_heads where ${creditedRows} and issue_key = '${manifest.issue}' and attribution_source = 'title_body' and attribution_complete`
  );
  if (titled !== String(credited.length)) {
    throw new Error(
      `${titled} of the ${credited.length} merged pull requests are credited to ${manifest.issue} by title, complete`
    );
  }
  // A copy of the own repository's seed, whose pull requests the fake answers in place of its own.
  const repo = objectOf(parsedJson(JSON.stringify(manifest.github_seed[own] ?? null)));
  const pulls = objectOf(repo.pulls);
  for (const number of credited) {
    pulls[String(number)] = {
      ...objectOf(pulls[String(number)]),
      body: "Merged work.",
      head_ref: `work/merged-${number}`,
    };
  }
  await fixture(stack, "PATCH", `/__fixture/repos/${own}`, { pulls });
}

/** The pull request a cell of 9m or 9o reads again, and how: as unproven, credited by its title
 *  with no whole read's marker, which the migration of the head and of the build before leaves
 *  unproven, so a read that names no commit reads it again (results_unproven.go); or for its time
 *  of merge, a proven merged row with none, judged by a rule below every build's, so a read that
 *  orders the issue's merges refreshes it (results_merge.go, fillMergeTimes). Each runs on the
 *  cell's copy of the baseline's seed, in the baseline's schema, before its server starts, and
 *  stops where it changed no row. The fake's commit-pulls answers then name the pull request at
 *  none of its commits: h-selectors' results at its earlier heads are read through, and a read
 *  through that names it stores GitHub's answer for its row, its time of merge and its credit
 *  among them, before the read could read it again. */
async function prepareReread(
  how: "pull-unproven" | "pull-merge",
  stack: Stack,
  manifest: Manifest
): Promise<void> {
  const number = manifest.targets.merged_reread;
  const row = `lower(repo) = lower('${manifest.own}') and number = ${number} and state = 'merged' and issue_key = '${manifest.issue}'`;
  const changed = await psql(
    databaseUrl,
    how === "pull-unproven"
      ? `with changed as (update pull_request_heads set attribution_source = 'title_body', checked_at = null where ${row} returning 1) select count(*) from changed`
      : `with changed as (update pull_request_heads set merged_at = null, attribution_rule = 1, checked_at = null where ${row} returning 1) select count(*) from changed`
  );
  if (changed !== "1") {
    throw new Error(
      `${manifest.own}#${number}, merged and credited to ${manifest.issue}, was changed in ${changed} rows for ${how}, want 1`
    );
  }
  const seed = objectOf(parsedJson(JSON.stringify(manifest.github_seed)));
  const seeded = objectOf(seed[manifest.own]);
  const commitPulls = Object.fromEntries(
    Object.entries(objectOf(seeded.commit_pulls)).map(([commit, numbers]) => [
      commit,
      (Array.isArray(numbers) ? numbers : []).filter((each) => each !== number),
    ])
  );
  await fixture(stack, "PATCH", `/__fixture/repos/${manifest.own}`, { commit_pulls: commitPulls });
}

/** Runs a cell's steps before its server starts and prints its server's own settings, one
 *  NAME=value a line: every head server's and the build before's far reconcile interval but the
 *  reconcile cell's, whose pass runs as the process starts over the rows its SQL writes, at the
 *  measured history latency; the head's rate-reading cell's core counter and reading lead, since
 *  the reading's first pass runs at boot; the row a cell of 9m or 9o reads again
 *  (prepareReread); and a cold-read cell's steps (prepareColdRead). The baseline and the prior
 *  build take no setting of their own. */
async function beforeServer(id: string, stack: Stack): Promise<void> {
  const cell = cellsOf().find((each) => each.id === id);
  if (cell === undefined) throw new Error(`no cell ${id}`);
  const manifest = readOwn<Manifest>(join(workDir, "manifest.json"));
  const settings: Record<string, string> = {};
  if ((cell.server === "head" || cell.server === "before") && cell.history !== "reconcile") {
    settings.DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL = farReconcileInterval;
  }
  if (cell.history === "sized" && cell.server === "head") {
    await fixture(stack, "PUT", "/__fixture/rate_limit", { core_reset_after_s: 75 });
    settings.DISPATCH_TEST_RATE_READING_BEFORE_RESET = "10s";
  }
  if (cell.history === "reconcile") {
    await fixture(stack, "PUT", "/__fixture/delays", delaysOf(cell));
    await psql(databaseUrl, reconcileSeedSQL(manifest));
    settings.DISPATCH_TEST_RECONCILE_AT_START = "1";
  }
  const reread = cell.hang ?? cell.diagnosis?.dependency;
  if (reread === "pull-unproven" || reread === "pull-merge") {
    await prepareReread(reread, stack, manifest);
    if (cell.server === "head") {
      await fixture(stack, "PUT", "/__fixture/faults", faultsOfCell(cell, manifest));
      await psql(databaseUrl, "delete from duty_passes where lease = 'delivery-reconcile' or starts_with(lease, 'delivery-reconcile/')");
      settings.DISPATCH_TEST_RECONCILE_AT_START = "1";
    }
  }
  if (cell.coldRead !== undefined) await prepareColdRead(cell.coldRead, stack, manifest);
  for (const [name, value] of Object.entries(settings)) console.log(`${name}=${value}`);
}

interface ReconcileReread {
  readonly file: string;
  readonly read_id: string;
  readonly elapsed_ms: number | null;
}

/** Capture the boot pass before clearing the fake for GET. The base seed has no delivery
 *  settings, so this log marker follows the pass's pull request refreshes. */
async function reconcileRereadOf(stack: Stack, manifest: Manifest): Promise<ReconcileReread> {
  const deadline = Date.now() + 120_000;
  const done = "dispatch delivery: delivery is not configured — its steps are idle and the pull request head pass has run";
  while (!logLinesOf(readFileSync(stack.server_log, "utf8")).some((line) => line.msg === done)) {
    if (Date.now() >= deadline) throw new Error("the boot reconcile did not finish its head refresh pass");
    await Bun.sleep(250);
  }
  const number = manifest.targets.merged_reread;
  const requests = await fixture(stack, "GET", "/__fixture/requests");
  const file = "reread.github-requests.json";
  writeJson(join(stack.cell_dir, file), requests);
  const calls = objectsOf(requests.log).filter(
    (entry) => entry.route === "pull" && entry.key === `${manifest.own}#${number}`
  );
  const start = numberOf(calls[0]?.t0 ?? null);
  const end = numberOf(calls.at(-1)?.t1 ?? null);
  return {
    file,
    read_id: await psql(databaseUrl, `
      select coalesce(attribution_incomplete_by, '') from pull_request_heads
      where lower(repo) = lower('${manifest.own}') and number = ${number}
    `),
    elapsed_ms: start === null || end === null || end <= 0 ? null : end - start,
  };
}

/** Has the prior build write what the cells that start from its writes read
 *  (docs/results-many-heads.md, "The seeded row"): its intake of the seeded pull request, whose
 *  list GitHub cuts at the newest 250 commits, credits y_seeded, whom those name, complete; then
 *  its read of x_seeded, whose result commit the pull request holds, settles that commit's
 *  pull requests. */
async function seedPrior(stack: Stack): Promise<void> {
  const started = Date.now();
  const manifest = readOwn<Manifest>(join(workDir, "manifest.json"));
  const issues = manifest.history.issues;
  const seeded = manifest.history.pulls.seeded;
  const nats = await connect({ name: "results-many-heads-seed-prior", servers: stack.nats_url });
  await awaitDeliveryIntake(nats, 60_000, 250);
  await publishHistoryEnvelopes(nats, manifest, ["seeded"], 120_000);
  await nats.close();
  const stored = (await storedHeadsOf(manifest.history, ["seeded"], "prior")).seeded;
  if (stored?.issue !== issues.y_seeded || !stored.complete) {
    throw new Error(
      `the prior build stored ${historyRepo}#${seeded.number} as ${JSON.stringify(stored)}, want credited to ${issues.y_seeded} from its cut list, complete`
    );
  }
  await dispatchCall(stack.dispatch_url, "GET", issuePath(issues.x_seeded, "/results"), {
    Authorization: `Bearer ${agentToken}`,
  });
  const settled = await psql(
    databaseUrl,
    `select count(*) from commit_pull_reads where lower(repo) = lower('${historyRepo}') and sha = '${manifest.history.seeded_result}' and answered`
  );
  if (settled !== "1") {
    throw new Error(
      `the prior build's read of ${issues.x_seeded} settled no answer of ${historyRepo}@${manifest.history.seeded_result}'s pull requests`
    );
  }
  console.log(
    `seed-prior: the prior build credited ${historyRepo}#${seeded.number} to ${issues.y_seeded} from ${stored.source} and settled ${issues.x_seeded}'s result commit; ${Math.round((Date.now() - started) / 1000)} s`
  );
}

/** Has the head make one cold read of the main issue at production's latency
 *  (productionLatency) on its migrated copy of the baseline's seed, the template of cell 9l,
 *  whose read comes after this read's records expire (docs/results-many-heads.md, "The cold-read
 *  cells"). The read runs on the database with no delay, its statements overlapping its GitHub
 *  calls as a cell's do, so its request line's db_ms over db_calls is this runner's own cost of a
 *  statement, which sets the delay proxy's hold (holdForStatementCost), kept in
 *  <work>/calibration.json and the evidence directory's. */
async function seedRead(stack: Stack, calibrate = true): Promise<void> {
  const started = Date.now();
  const manifest = readOwn<Manifest>(join(workDir, "manifest.json"));
  const nats = await connect({ name: "results-many-heads-seed-read", servers: stack.nats_url });
  await awaitDeliveryIntake(nats, 60_000, 250);
  await nats.close();
  // As before a cell's first read, the boot's own GitHub calls end before the counts are emptied.
  await Bun.sleep(1_000);
  // The legacy warm read prepares the old store; it is not a latency test.
  // The separate prior cell still uses production latency as its failing control.
  await fixture(stack, "PUT", "/__fixture/delays", calibrate ? productionLatency : {});
  await fixture(stack, "PUT", "/__fixture/requests", {});
  const logFrom = existsSync(stack.server_log) ? statSync(stack.server_log).size : 0;
  await dispatchCall(stack.dispatch_url, "GET", issuePath(manifest.issue, "/results"), {
    Authorization: `Bearer ${agentToken}`,
  });
  const requests = await fixture(stack, "GET", "/__fixture/requests");
  writeJson(join(stack.cell_dir, "read.github-requests.json"), requests);
  if (!calibrate) {
    const sent = numberOf(objectOf(objectOf(objectOf(requests.totals).routes).commit_pulls).requests) ?? 0;
    const covered = Number(await psql(databaseUrl, `
      select count(*) from commit_pull_reads where answered and answered_whole_at is not null
    `));
    if (sent === 0 || covered === 0) {
      throw new Error(`legacy warm read sent ${sent} discovery requests and stored ${covered} answered keys`);
    }
    note(`legacy warm read sent ${sent} discovery requests and stored ${covered} answered keys`);
    return;
  }
  // The request line follows the answer by a moment.
  const issuePrefix = `/issues/${encodeURIComponent(manifest.issue)}/`;
  const deadline = Date.now() + 10_000;
  let request: AccessLine | undefined;
  while (request === undefined && Date.now() < deadline) {
    request = accessLinesOf(stack.server_log, logFrom).find((line) =>
      line.path.includes(issuePrefix)
    );
    if (request === undefined) await Bun.sleep(250);
  }
  const calls = request?.db_calls ?? 0;
  const ms = request?.db_ms ?? null;
  if (request === undefined || calls === 0 || ms === null) {
    throw new Error(
      `the head's cold read of ${manifest.issue} wrote no request line counting its statements and their time within 10 s of its answer`
    );
  }
  const statementMs = ms / calls;
  const holdMs = Number(holdForStatementCost(statementMs).toFixed(3));
  const calibration = {
    db_calls: calls,
    db_ms: ms,
    elapsed_ms: request.elapsed_ms,
    github_calls: request.github_calls,
    hold_ms: holdMs,
    production_statement_ms: productionStatementMs,
    statement_ms: statementMs,
  };
  writeJson(join(workDir, "calibration.json"), calibration);
  writeJson(join(evidenceDir, "calibration.json"), calibration);
  console.log(
    `seed-read: the head's cold read of ${manifest.issue} took ${request.elapsed_ms} ms, ${calls} statements in ${ms} ms (${statementMs.toFixed(2)} ms each) and ${request.github_calls} GitHub calls; the delay proxy holds each chunk ${holdMs} ms each way, for ${productionStatementMs} ms a statement; ${Math.round((Date.now() - started) / 1000)} s`
  );
}

/** The own repository's installation, which 5(b2)'s gate holds. */
function heldInstallation(manifest: Manifest): number {
  return manifest.installations[manifest.own] ?? 0;
}

/** The gate of 5(b2): GitHub's answer to a request past an installation's rate limit, which the
 *  first commit-pulls request under the own repository's installation gets, while every later
 *  request under that installation waits for the release. */
function rateLimitGate(manifest: Manifest): Record<string, unknown> {
  const installation = heldInstallation(manifest);
  const limit = primaryLimitOf(installation);
  return {
    body: limit.body,
    headers: { "retry-after": "600", ...limit.headers },
    installation,
    route: "commit_pulls",
    status: 403,
  };
}

/** Releases the fake's gate only after checking whether the real writer recorded the hold. */
async function releaseOnceHeld(stack: Stack, manifest: Manifest): Promise<boolean> {
  const scope = `installation:${heldInstallation(manifest)}`;
  const deadline = Date.now() + 45_000;
  let seen = "";
  while (Date.now() < deadline) {
    seen = await psql(
      databaseUrl,
      `select count(*) from github_rate_limits where scope = '${scope}' and until > now()`
    ).catch(
      (error: unknown) => `unread: ${error instanceof Error ? error.message : String(error)}`
    );
    if (seen === "1") break;
    await Bun.sleep(100);
  }
  await fixture(stack, "POST", "/__fixture/gate/release");
  return seen === "1";
}

/** Repo/commit keys the old GET discovered. The auxiliary check invokes the same production
 *  writer without adding, retracting or changing the order of results on the judged issue. */
function writerKeysOf(cell: Cell, manifest: Manifest): string[] {
  if (cell.server !== "head") return [];
  const t = manifest.targets;
  switch (cell.fault) {
    case "5a":
    case "5b":
    case "5f":
    case "5i":
      return [t.unannounced_head];
    case "5b2":
      return [t.unannounced_head, ...t.closed_history];
    case "5c":
      return [...t.closed_history];
    case "5g":
      return [t.merged_only_revealing];
  }
  if (cell.hang === "commit-pulls" || cell.diagnosis?.dependency === "commit-pulls") {
    return [t.unannounced_head];
  }
  if (cell.hang === "commit-list" || cell.hang === "compare" ||
      cell.diagnosis?.dependency === "history" || cell.diagnosis?.dependency === "pull" ||
      cell.diagnosis?.dependency === "commit-list") {
    return [`${manifest.history.repo}@${manifest.history.pulls.a3.head}`];
  }
  const h = manifest.history;
  switch (cell.history) {
    case "claim":
      return [t.unannounced_head];
    case "overlap":
      return [t.unannounced_head, t.merged_only_revealing];
    case "merged31": {
      const history = historyCaseOf(h.issues);
      // Intake proves the wide histories. The result writer records the association of
      // each historical result SHA with its pull requests; intake only sees the current head.
      return historyPullOf(history.pulls, "merged31").earlier_heads.map((sha) => `${h.repo}@${sha}`);
    }
    case "sized":
      return [`${h.repo}@${h.sized_result}`];
    case "read-through":
      return (["a3", "a4", "a5", "a7"] as const).map((name) => `${h.repo}@${h.pulls[name].head}`);
    case "closed-a8":
      return [`${h.repo}@${h.pulls.closed_a8.head}`];
    case "closed-a10":
      return [`${h.repo}@${h.pulls.closed_a10.head}`];
    case "seeded-x":
    case "seeded-y":
      return [`${h.repo}@${h.seeded_result}`];
    default:
      return [];
  }
}

async function createWriterIssue(stack: Stack, repo: string): Promise<string> {
  const base = stack.dispatch_url;
  const title = "Record results to exercise the evidence writer";
  const created = await callJson(base, "POST", "/api/v1/issues", {
    Cookie: await devSignIn(base, person),
    Origin: new URL(base).origin,
  }, {
    force: true,
    project: repo === historyRepo ? historyProject : project,
    repo,
    spec: `${title}.\n\n:::requirement{#r1}\nThe result records its pull-request evidence.\n:::\n`,
    title,
  });
  const issue = textOf(created.key);
  if (issue === "") throw new Error("the evidence writer's issue was not created");
  await callJson(base, "POST", issuePath(issue, "/artifacts"), {
    Authorization: `Bearer ${agentToken}`,
  }, {
    actor: { id: session, kind: "session" },
    content: historyVerificationOf(issue, ["writer"]),
    name: "verification.md",
  });
  await publishRoleHolders(base, agentToken, issue, { tester: session });
  return issue;
}

async function runResultWriter(
  stack: Stack,
  issue: string,
  keys: readonly string[],
  cell: Cell,
  manifest: Manifest,
  gate: Record<string, unknown> | null,
  name = "writer"
): Promise<WriterRun> {
  const otherIssue =
    cell.history === "overlap" ? await createWriterIssue(stack, manifest.own) : undefined;
  await fixture(stack, "PUT", "/__fixture/requests", {});
  if (gate !== null) await fixture(stack, "PUT", "/__fixture/gate", gate);
  const write = async (key: string, writeIssue = issue) => {
    const path = issuePath(writeIssue, "/results");
    const from = statSync(stack.server_log).size;
    const start = performance.now();
    const answer = await callJson(stack.dispatch_url, "POST", path, {
      Authorization: `Bearer ${agentToken}`,
    }, {
      actor: { id: session, kind: "session" },
      check: "writer",
      commit: commitOf(key),
      negative_control: "The same check failed with the change taken out.",
      observed: `evidence writer for ${key}`,
      role: "tester",
      run: "bash scripts/e2e/results-many-heads.sh",
      surface: "cli",
      verdict: "pass",
    });
    const wall_ms = Math.round(performance.now() - start);
    if (textOf(objectOf(answer.result).id) === "") {
      throw new Error(`POST ${path} recorded no result at ${key}`);
    }
    let access: AccessLine | undefined;
    const deadline = Date.now() + 2_000;
    do {
      access = accessLinesOf(stack.server_log, from).find((line) => line.path === path && line.status === 201);
      if (access !== undefined) break;
      await Bun.sleep(50);
    } while (Date.now() < deadline);
    return { key, log_id: access?.log_id ?? "", wall_ms };
  };

  const writes: WriterRun["writes"][number][] = [];
  let hold_recorded = false;
  if (gate !== null) {
    const first = keys[0];
    if (first === undefined || keys.length < 2) throw new Error("rate gate needs a writer and probes");
    const [recorded, held] = await Promise.all([write(first), releaseOnceHeld(stack, manifest)]);
    writes.push(recorded);
    hold_recorded = held;
    for (const key of keys.slice(1)) writes.push(await write(key));
  } else if (cell.history === "overlap") {
    // Distinct paths give each failure its own request ID. The later GETs still overlap.
    const [first, second] = keys;
    if (first === undefined || second === undefined || otherIssue === undefined) {
      throw new Error("overlap needs two writers");
    }
    writes.push(await write(first), await write(second, otherIssue));
  } else {
    for (const key of keys) writes.push(await write(key));
  }
  if (cell.diagnosis?.dependency === "commit-list") {
    const scope = `installation:${manifest.history.installation}`;
    hold_recorded = (await psql(
      databaseUrl, `select count(*) from github_rate_limits where scope = '${scope}' and until > now()`
    )) === "1";
  }
  const file = `${name}.github-requests.json`;
  writeJson(join(stack.cell_dir, file), await fixture(stack, "GET", "/__fixture/requests"));
  return { file, hold_recorded, writes };
}

interface HistoryFillRun {
  readonly requests: JsonObject;
  readonly windows: readonly number[];
}

async function runColdHistoryFill(stack: Stack): Promise<HistoryFillRun> {
  const base = stack.dispatch_url;
  const cookie = await devSignIn(base, person);
  await fixture(stack, "PUT", "/__fixture/requests", {});
  const windows: number[] = [];
  let before = 0;
  for (let batch = 0; batch < 100; batch++) {
    const result = await callJson(base, "POST", "/api/v1/results/_test/history-fill?limit=24", {
      Cookie: cookie,
      Origin: new URL(base).origin,
    });
    const requests = objectOf(await fixture(stack, "GET", "/__fixture/requests"));
    const actual = numberOf(objectOf(requests.totals).requests);
    if (actual === null || actual === undefined || actual < before) {
      throw new Error("history fill has no monotonic count from the GitHub fixture");
    }
    const refused = textOf(result.error);
    if (result.exhausted === true || refused.includes("history fill budget exhausted")) {
      const sends = actual - before;
      if (sends > 240) throw new Error(`history fill sent ${sends} calls in one 240-send window`);
      windows.push(sends);
      if (result.exhausted === true) {
        writeJson(join(stack.cell_dir, "fill.github-requests.json"), requests);
        writeJson(join(stack.cell_dir, "fill.windows.json"), windows);
        return { requests, windows };
      }
      if (sends !== 240) throw new Error(`history fill exhausted after ${sends} actual sends, want 240`);
      // Move only the synthetic ledger's clock. Evidence and the cursor remain
      // those of the real writer; the fixture never inserts either.
      await psql(databaseUrl, `
        update github_read_budgets
        set sends = array(select sent - interval '1 hour' from unnest(sends) as sent)
        where scope like 'results-repair:%'
      `);
      before = actual;
    } else if (refused !== "" || !numberOf(result.completed)) {
      throw new Error(`history fill stopped at ${textOf(result.phase)}: ${refused || "no keys completed"}`);
    }
  }
  throw new Error("history fill did not exhaust the fixture population");
}

// --- credentials -------------------------------------------------------------------------------

const credentialWants: readonly CredentialWant[] = [
  { credential: "a read-only personal token", status: 200 },
  {
    code: "READ_ONLY_TOKEN",
    credential: "a read-only personal token on a write route",
    status: 403,
  },
  { credential: "the person's sign-in cookie", status: 200 },
  { credential: "no Authorization and no cookie", status: 401 },
  { credential: "an Authorization: Basic header", status: 401 },
  { credential: "an empty bearer", status: 401 },
  { credential: "the shared agent token", status: 200 },
  { credential: "a personal token of scope person", status: 200 },
  { credential: "a revoked personal token", status: 401 },
  { credential: "an unknown bearer", status: 401 },
  { credential: "a JWT-shaped bearer with no OIDC issuer", status: 401 },
  { code: "UNAUTHORIZED", credential: "a DPoP presentation with no broker", status: 401 },
];

/** The credential table of cell 7 on a cold stack: three personal tokens the person mints (one
 *  read-only, one revoked at once), then each class's request through the proxy. The read-only
 *  token's read goes first, so it is the stack's first results read, with the rows of
 *  pull_request_heads, branch_commits and events counted on both sides of it. No token is printed
 *  or kept. */
async function credentialRows(stack: Stack, manifest: Manifest): Promise<CredentialRow[]> {
  const base = stack.dispatch_url;
  const origin = new URL(base).origin;
  const cookie = await devSignIn(base, person);
  const asPerson = (method: string, path: string, body?: Json) =>
    callJson(base, method, path, { Cookie: cookie, Origin: origin }, body);
  const mint = async (name: string, scopes: string[]) => {
    const minted = await asPerson("POST", "/api/v1/me/agent-tokens", { name, scopes });
    return { id: textOf(minted.id), token: textOf(minted.token) };
  };
  const writer = await mint("results-many-heads-person", ["person"]);
  const reader = await mint("results-many-heads-read", ["read"]);
  const revoked = await mint("results-many-heads-revoked", ["person"]);
  await asPerson("DELETE", `/api/v1/me/agent-tokens/${encodeURIComponent(revoked.id)}`);
  const counts = async () => {
    const [heads = 0, branches = 0, events = 0] = (
      await psql(
        databaseUrl,
        "select (select count(*) from pull_request_heads) || '|' || (select count(*) from branch_commits) || '|' || (select count(*) from events)"
      )
    )
      .split("|")
      .map(Number);
    return { branch_commits: branches, events, pull_request_heads: heads };
  };
  const results = issuePath(manifest.issue, "/results");
  const ask = async (
    credential: string,
    headers: Record<string, string>,
    write?: { readonly path: string; readonly body: string }
  ): Promise<CredentialRow> => {
    const method = write === undefined ? "GET" : "POST";
    const path = write?.path ?? results;
    const response = await fetch(new URL(path, stack.proxy_url), {
      body: write?.body,
      headers,
      method,
    });
    const text = await response.text();
    let code = "";
    if (!response.ok) {
      try {
        code = textOf(objectOf(parsedJson(text)).code);
      } catch {
        code = "";
      }
    }
    return { code, credential, request: `${method} ${path}`, status: response.status };
  };
  const before = await counts();
  const readOnly = await ask("a read-only personal token", {
    Authorization: `Bearer ${reader.token}`,
  });
  const rows: CredentialRow[] = [
    { ...readOnly, counts_after: await counts(), counts_before: before },
  ];
  rows.push(
    await ask(
      "a read-only personal token on a write route",
      { Authorization: `Bearer ${reader.token}`, "Content-Type": "application/json" },
      {
        body: JSON.stringify({ body: "A read-only token writes nothing." }),
        path: issuePath(manifest.issue, "/comments"),
      }
    ),
    await ask("the person's sign-in cookie", { Cookie: cookie }),
    await ask("no Authorization and no cookie", {}),
    await ask("an Authorization: Basic header", { Authorization: "Basic cmVzdWx0czpyZWFk" }),
    await ask("an empty bearer", { Authorization: "Bearer " }),
    await ask("the shared agent token", { Authorization: `Bearer ${agentToken}` }),
    await ask("a personal token of scope person", { Authorization: `Bearer ${writer.token}` }),
    await ask("a revoked personal token", { Authorization: `Bearer ${revoked.token}` }),
    await ask("an unknown bearer", { Authorization: `Bearer ${randomBytes(24).toString("hex")}` }),
    await ask("a JWT-shaped bearer with no OIDC issuer", {
      Authorization: `Bearer ${jwtShaped({ alg: "RS256" }, { sub: "results-many-heads" })}`,
    }),
    await ask("a DPoP presentation with no broker", {
      Authorization: "DPoP a-token-nobody-here-decides",
      DPoP: jwtShaped({ typ: "dpop+jwt", alg: "ES256" }, {}),
    })
  );
  return rows;
}

/** A token in a JWT's shape, built at run time from its header and claims and an unsigned third
 *  part, so no token-shaped literal is in the source: no issuer or broker on the server can verify
 *  it, which is what the credential rows that send one need. */
function jwtShaped(header: Record<string, string>, claims: Record<string, string>): string {
  const part = (value: object) => Buffer.from(JSON.stringify(value)).toString("base64url");
  return `${part(header)}.${part(claims)}.${Buffer.from("signature").toString("base64url")}`;
}

// --- judging -----------------------------------------------------------------------------------

/** What a history cell kept beside its reads for its judge: the envelopes it published, the
 *  judged pull requests' head rows after the intake and after its reads, the commit_history calls
 *  /metrics counted by installation, the first core read the fake recorded, the reconcile's pass,
 *  and the intake-width cell's intake. */
interface HistoryEvidence {
  readonly intakes: readonly HistoryIntake[];
  readonly rows_after_intake: Readonly<Record<string, StoredHead | null>>;
  readonly rows: Readonly<Record<string, StoredHead | null>>;
  readonly metrics: Readonly<Record<string, number>> | null;
  readonly first_core_read_ms: number | null;
  readonly reconcile: ReconcileEvidence | null;
  readonly reread: ReconcileReread | null;
  readonly intake_width: IntakeWidthEvidence | null;
}

/** What cell.json holds: the cell, the server and its build, the control delay, the delays, the
 *  faults and the gate it set, the runner's CPU count, every read's record, the credential table, a
 *  history cell's evidence and diagnosed reads, and the verdict. */
interface StoredCell {
  readonly id: string;
  readonly plan: string;
  readonly server: {
    readonly label: ServerLabel;
    readonly commit: string;
    readonly sha256: string;
  };
  readonly delay_ms: number;
  /** Each body of PUT /__fixture/delays the cell sent, in order: the 9i cell's hold before its
   *  intake, then none before its read; every other cell's delaysOf. */
  readonly delays_set: readonly Readonly<Record<string, unknown>>[];
  readonly fault: FaultName | null;
  readonly faults_set: readonly Record<string, unknown>[];
  readonly gate_set: Record<string, unknown> | null;
  readonly cpus: number;
  readonly judge: Judge;
  readonly reads: readonly ReadRecord[];
  readonly writer_runs: readonly WriterRun[];
  readonly credentials: readonly CredentialRow[];
  readonly history: HistoryEvidence | null;
  readonly diagnosed: readonly DiagnosedRead[];
  /** A cold-read cell's five figures. */
  readonly cold_read: ColdReadFigures | null;
  /** Real history writer peaks, measured before the GET's counters start. */
  readonly cold_fill_peaks?: Readonly<Record<string, number>>;
  readonly notes: readonly string[];
  readonly problems: readonly string[];
  readonly ok: boolean;
}

function cellDirOf(id: string): string {
  return join(evidenceDir, "cells", id);
}

function loadCell(id: string): StoredCell | undefined {
  const file = join(cellDirOf(id), "cell.json");
  return existsSync(file) ? readOwn<StoredCell>(file) : undefined;
}

/** The first read of a stored cell, loaded, or undefined where the cell or its read is missing. */
function firstReadOf(id: string): LoadedRead | undefined {
  const record = loadCell(id)?.reads[0];
  return record === undefined ? undefined : loadRead(cellDirOf(id), record);
}

/** What a healthy read of `read`'s form must answer, by the manifest alone. */
function contentProblems(read: ReadSpec, answer: JsonValue, manifest: Manifest): string[] {
  if (read.issue === "merged_only") return mergedOnlyHealthyProblems(answer, manifest);
  if (read.form === "at-open") return atAnswerProblems(answer, manifest.at_open);
  if (read.form === "at-none") return atAnswerProblems(answer, manifest.at_none);
  if (read.form === "v2") return [];
  return defaultAnswerProblems(answer, manifest);
}

/** The origin of each fake GitHub this run's stacks recorded: `new URL(github_url).origin` of the
 *  seed's stack.json and every cell's (results-many-heads.sh writes one in each stack's directory).
 *  Each stack's fake GitHub listens on a port the kernel chose, so the base's and the head's differ,
 *  and a CI detail names the URL it failed on; normalizeAnswer and normalizeText replace exactly
 *  these origins, and any other host or port still compares. Read once per process. */
let recordedGithubOrigins: readonly string[] | undefined;
function githubOrigins(): readonly string[] {
  if (recordedGithubOrigins === undefined) {
    const cells = join(evidenceDir, "cells");
    const files = [
      join(evidenceDir, "seed", "stack.json"),
      ...(existsSync(cells) ? readdirSync(cells).map((id) => join(cells, id, "stack.json")) : []),
    ];
    const origins = new Set<string>();
    for (const file of files) {
      if (existsSync(file)) origins.add(new URL(readOwn<Stack>(file).github_url).origin);
    }
    recordedGithubOrigins = [...origins].sort();
  }
  return recordedGithubOrigins;
}

/** The differences of two answers once both are normalized (normalizeAnswer) with the fake GitHub
 *  origins `origins`, the run's recorded ones unless a negative control gives its own, `limit` of
 *  them at most. */
function answerDiff(
  got: JsonValue,
  want: JsonValue,
  limit = 20,
  origins = githubOrigins()
): string[] {
  return jsonDiff(normalizeAnswer(got, origins).value, normalizeAnswer(want, origins).value, limit);
}

/** The problems of a read held to `want`: its answer, normalized, equal to want's as JSON, and for
 *  a command its printed text equal to want's after the same normalization. Every path and line
 *  that differs goes to `file`. */
function equalityProblems(
  read: LoadedRead,
  want: LoadedRead,
  wantId: string,
  file: string
): string[] {
  const problems: string[] = [];
  const lines: string[] = [];
  const got = answerOf(read);
  const oracle = answerOf(want);
  if (oracle === undefined) problems.push(`${wantId} holds no complete answer to compare with`);
  else if (got !== undefined) {
    const diff = answerDiff(got, oracle);
    if (diff.length > 0)
      problems.push(`the answer differs from ${wantId}'s: ${diff.slice(0, 3).join("; ")}`);
    lines.push(...diff.map((line) => `answer ${line}`));
  }
  if (read.record.form !== "v2") {
    const origins = githubOrigins();
    const diff = textDiff(
      normalizeText(read.stdout, origins).value,
      normalizeText(want.stdout, origins).value
    );
    if (diff.length > 0)
      problems.push(`the printed text differs from ${wantId}'s: ${diff.slice(0, 2).join("; ")}`);
    lines.push(...diff.map((line) => `text ${line}`));
  }
  if (lines.length > 0) writeFileSync(file, `${lines.join("\n")}\n`);
  return problems;
}

/** The GitHub counts of one read, by route and key, from its github-requests file. */
function routesOf(cellDir: string, record: ReadRecord): JsonObject {
  return objectOf(
    objectOf(parsedJson(readFileSync(join(cellDir, record.github.file), "utf8"))).routes
  );
}

/** What every head read held to a bound shares: exit 0 inside the client's bound, a complete
 *  answer, and, where `once` holds, no key fetched twice. */
function boundProblems(read: LoadedRead, routes: JsonObject, once: boolean): string[] {
  const problems: string[] = [];
  const printed = read.stderr.trim() || read.stdout.trim();
  if (read.record.code !== 0) {
    problems.push(`${read.record.command} exited ${read.record.code}: ${printed.slice(0, 300)}`);
  }
  if (read.record.wall_ms >= clientBoundMs) {
    problems.push(`it took ${read.record.wall_ms} ms, past the client's ${clientBoundMs}`);
  }
  if (answerOf(read) === undefined) problems.push("its client got no complete 200 answer");
  if (once) problems.push(...oncePerKeyProblems(routes));
  return problems;
}

const commitOf = (key: string) => key.slice(key.indexOf("@") + 1);

/** What failedDiscoveryProblems holds a head read of a commit-pulls fault to: the commits whose
 *  discovery failed, the repositories those discoveries are of, the own repository, the repository
 *  of each recorded result of a linked repository, and what else the fault may move. 5(a), 5(b)
 *  and 5(c) fail the commits their faults name, each of the own repository, and move nothing but
 *  what a failed discovery of the own repository moves: each `before_merge` check, and each own
 *  gate's hold refused, in each repository the fake serves under the
 *  installation the gate holds, and may move c-ci's subjects and a branch check's pass. The
 *  fake answers each repository under the installation its seed names (`installation_id`, from
 *  manifest.installations), mints each installation a token of its own, and the gate holds a
 *  request by the installation of the token it carries (fake-github.ts); the manifest gives each
 *  of the three repositories an installation of its own, so 5(b2) fails the own repository's
 *  discoveries alone. Cell 5h's judge and cell 8's plants take 5(b)'s rule from here as well. */
function failedDiscoveryRuleOf(
  fault: FaultName | undefined,
  manifest: Manifest,
  held: ReadonlySet<string> = new Set()
): FailedDiscoveryRule {
  const t = manifest.targets;
  const linkedResults = new Map(
    manifest.recorded
      .filter((each) => each.repo !== manifest.own)
      .map((each) => [each.id, each.repo])
  );
  if (fault === "5b2") {
    const installation = heldInstallation(manifest);
    const repos = new Set(
      Object.entries(manifest.installations)
        .filter(([, each]) => each === installation)
        .map(([repo]) => repo)
    );
    return {
      commits: held,
      freeSubjects: ["c-ci"],
      linkedResults,
      looseBranchChecks: true,
      own: manifest.own,
      repos,
    };
  }
  const keys: readonly string[] =
    fault === "5c"
      ? t.closed_history
      : fault === "5a" || fault === "5b" || fault === "5i"
        ? [t.unannounced_head]
        : [];
  return {
    commits: new Set(keys.map(commitOf)),
    freeSubjects: [],
    linkedResults,
    looseBranchChecks: false,
    own: manifest.own,
    repos: new Set(keys.map((key) => key.slice(0, key.indexOf("@")))),
  };
}

/** What readFailedWordsProblems holds cell 5h's two texts to, and cell 8's plant of the bare
 *  tally: h-selectors reads yes at each head Dispatch knows, every open head but the unannounced
 *  #404, and the head's text names no linked repository whose discoveries all answered under the
 *  cell's fault. */
function readFailedWordsRuleOf(
  fault: FaultName | undefined,
  manifest: Manifest
): ReadFailedWordsRule {
  const failed = failedDiscoveryRuleOf(fault, manifest).repos;
  return {
    answered: manifest.linked.filter((repo) => !failed.has(repo)),
    check: "h-selectors",
    heads: manifest.open_heads.filter((each) => each.announced).length,
  };
}

/** The problems of one head read of a fault cell, by the fault it set: the oracle is the
 *  undelayed baseline's healthy answer, `base` the baseline's answer under the same fault. */
function faultProblems(
  fault: FaultName,
  read: LoadedRead,
  firstRead: LoadedRead,
  writer: WriterRun | undefined,
  oracle: JsonValue | undefined,
  base: JsonValue | undefined,
  manifest: Manifest
): string[] {
  const answer = answerOf(read);
  if (answer === undefined) return [];
  const t = manifest.targets;
  if (fault === "5g") return mergedOnlyFaultProblems(answer, manifest);
  if (fault === "5f") {
    const problems = unreadAttributionProblems(answer);
    const first = answerOf(firstRead);
    if (read !== firstRead && first !== undefined) {
      const diff = answerDiff(answer, first);
      if (diff.length > 0)
        problems.push(`the second read differs from the first: ${diff.slice(0, 3).join("; ")}`);
    }
    return problems;
  }
  if (fault === "5d" || fault === "5e") {
    const problems: string[] = [];
    if (base === undefined) problems.push("the base cell holds no complete answer to compare with");
    else {
      const diff = answerDiff(answer, base);
      if (diff.length > 0)
        problems.push(`the head's answer differs from the base's: ${diff.slice(0, 3).join("; ")}`);
    }
    const checks = checksOfAnswer(answer);
    if (fault === "5d") {
      // A failed compare leaves its result not known, never at another commit. A result a stored
      // fact places, such as the merge commit itself or a commit the merge's record put on its base
      // branch, stands at its basis with no compare read, as on the base.
      const branchChecks = checks.filter(
        (each) => each.block_id === "c-after" || each.block_id === "c-default"
      );
      for (const check of branchChecks) {
        if (
          objectsOf(check.results).some((result) => standsOf(result).startsWith("other_commit"))
        ) {
          problems.push(
            `${textOf(check.block_id)}: a result stands other_commit while its comparison failed`
          );
        }
      }
      const unknown = branchChecks
        .flatMap((check) => objectsOf(check.results))
        .some((result) => standsOf(result).startsWith("unknown"));
      if (!unknown)
        problems.push("no branch check's result is unknown, so the compare fault reached no read");
    } else if (checks.some((check) => check.block_id === "c-ci" && passOf(check) === "yes")) {
      problems.push("c-ci reads a pass while a head's check runs were not read");
    }
    return problems;
  }
  if (fault === "5i" && read.record.form === "at-open") {
    // A read at one commit places every other result at another commit with no discovery, so the
    // fault reaches none of it; judge() holds it to the base's read under the same fault.
    return atAnswerProblems(answer, manifest.at_open);
  }
  if (oracle === undefined) return [];
  const write = writer?.writes[0];
  const held =
    fault === "5b2" && writer !== undefined
      ? new Set(writer.writes.map(({ key }) => commitOf(key)))
      : undefined;
  const problems = failedDiscoveryProblems(answer, oracle, failedDiscoveryRuleOf(fault, manifest, held));
  if (write === undefined) problems.push("no result writer ran before GET");
  if (fault === "5i" && (read.record.form === "full" || read.record.form === "brief")) {
    problems.push(
      ...headReadFailedWordsProblems(answer, read.stdout, readFailedWordsRuleOf(fault, manifest))
    );
  }
  return problems;
}

function writerSnapshot(dir: string, writer: WriterRun | undefined): JsonObject {
  return writer === undefined
    ? {}
    : objectOf(parsedJson(readFileSync(join(dir, writer.file), "utf8")));
}

/** A successful POST alone proves nothing: check the actual sends and the candidate GET's
 *  cause, linked to the writer request, not merely a generic missing-record message. */
function writerFaultProblems(
  cell: Cell,
  dir: string,
  writer: WriterRun,
  reads: readonly LoadedRead[],
  lines: readonly LogFields[]
): string[] {
  const snapshot = writerSnapshot(dir, writer);
  const problems = oncePerKeyProblems(snapshot.routes);
  const { counted, sends } = discoverySends(snapshot);
  if (!counted || sends === 0) problems.push("the writer recorded no reconciled discovery sends");
  if ((numberOf(objectOf(snapshot.peak_in_flight)["*"]) ?? 0) !== 1) {
    problems.push("the POST writer's GitHub peak was not exactly one");
  }
  const routes = objectOf(snapshot.routes);
  const asked = objectOf(routes.commit_pulls);
  for (const write of writer.writes) {
    if (write.log_id === "") problems.push(`the writer of ${write.key} has no request log ID`);
    if (write.wall_ms >= clientBoundMs) {
      problems.push(`the writer of ${write.key} took ${write.wall_ms} ms, past ${clientBoundMs} ms`);
    }
  }
  const fault = cell.fault;
  if (fault === "5b2") {
    const first = writer.writes[0]?.key;
    const fired = objectOf(objectOf(snapshot.gate).fired);
    if (!writer.hold_recorded || first === undefined || fired.key !== first) {
      problems.push("the rate gate did not record a hold from the writer's commit-pulls request");
    }
    const escaped = objectsOf(snapshot.log).filter((entry) => entry.gate === "after_release");
    if (escaped.length > 0) {
      problems.push(`${escaped.length} REST requests under the held installation escaped after release`);
    }
    for (const { key } of writer.writes.slice(1)) {
      if ((numberOf(objectOf(asked[key]).requests) ?? 0) !== 0) {
        problems.push(`writer commit_pulls ${key}: a hold probe sent a request after release`);
      }
    }
  }
  if (fault === "5a" || fault === "5b" || fault === "5b2" ||
      fault === "5c" || fault === "5g" || fault === "5i" ||
      cell.history === "claim" || cell.history === "overlap") {
    const attempts = fault === "5a" ? 3 : 1;
    const status = fault === "5a" ? 502 : fault === "5b2" ? 403 : 500;
    const keys = fault === "5b2" ? writer.writes.slice(0, 1) : writer.writes;
    for (const key of new Set(keys.map((write) => write.key))) {
      const counts = objectOf(asked[key]);
      const requests = numberOf(counts.requests) ?? 0;
      const matched = numberOf(objectOf(counts.statuses)[String(status)]) ?? 0;
      if (requests !== attempts || matched !== attempts || counts.fetches !== 1) {
        problems.push(
          `writer commit_pulls ${key}: ${requests} sends (${matched} status ${status}), ${counts.fetches ?? 0} fetches; want ${attempts} sends of that status in one fetch`
        );
      }
    }
  }
  if (fault === "5f") {
    const key = manifest.targets.unannounced_commits;
    const counts = objectOf(objectOf(routes.pull_commits)[key]);
    if (counts.requests !== 1 || counts.fetches !== 1 || objectOf(counts.statuses)["500"] !== 1) {
      problems.push(`writer pull_commits ${key}: want one fetch ending in status 500`);
    }
  }
  if (fault === undefined) return problems;
  for (const read of reads) {
    if (read.record.form === "at-open") continue;
    const answer = answerOf(read);
    if (answer === undefined) continue;
    const logID = read.record.request?.log_id ?? "";
    for (const write of writer.writes) {
      problems.push(...diagnosticsProblems(lines, [{
        earlier: write.log_id,
        log_id: logID,
        name: `${read.record.form} GET after ${write.key}`,
        not_known: notKnownChecks(answer),
        target: {
          repo: write.key.split("@")[0] ?? "",
          names: { commit: commitOf(write.key) },
          status: fault === "5a" ? 502 :
            fault !== "5b2" ? 500 : write === writer.writes[0] ? 403 : undefined,
        },
      }]));
    }
  }
  return problems;
}

/** Each named history's walk in one read: its 3 list pages and every page of its compare. */
function walkProblems(
  routes: JsonObject,
  history: HistoryManifest,
  names: readonly HistoryPullName[]
): string[] {
  const problems: string[] = [];
  const pagesOf = (route: string, key: string | null) =>
    key === null ? [] : Object.keys(objectOf(objectOf(objectOf(routes[route])[key]).pages));
  for (const name of names) {
    const pull = history.pulls[name];
    const compared = pagesOf("compare_history", pull.compare_key);
    const listed = pagesOf("pull_commits", pull.key);
    if (compared.length !== pull.pages || compared.some((page, i) => page !== String(i + 1))) {
      problems.push(`#${pull.number}: compare pages read ${compared.join(",") || "none"}, want 1 through ${pull.pages}`);
    }
    if (listed.join(",") !== "1,2,3") {
      problems.push(`#${pull.number}: list pages read ${listed.join(",") || "none"}, want 1,2,3`);
    }
  }
  return problems;
}

/** A read as the diagnostics judge holds it to its causes. */
function diagnosedOf(
  read: LoadedRead,
  name: string,
  target?: DiagnosedTarget,
  earlier?: string
): DiagnosedRead {
  return {
    earlier,
    log_id: read.record.request?.log_id ?? "",
    name,
    not_known: notKnownChecks(answerOf(read) ?? null),
    target,
  };
}

/** Every line of the server's log a cell kept under `dir`, none where it kept no log. */
function serverLinesOf(dir: string): LogFields[] {
  const log = join(dir, "logs", "dispatch.log");
  return existsSync(log) ? logLinesOf(readFileSync(log, "utf8")) : [];
}

/** The problems and notes of the head read of a never-answering cell (docs/results-many-heads.md,
 *  cell 9m), and the read its diagnostics judge held to their causes: the read exits 0 inside the
 *  client's bound with a complete answer, asks GitHub each key once and keeps compare_history at
 *  most resultsReadCallCap in flight; its request line's elapsed_ms is at most answerBoundMs;
 *  each check the hung route could change reads not known for read_failed; each check it reads
 *  not known is among a cause line's checks; and its cause lines name the hung route as hangOf
 *  says. */
function hangVerdict(
  kind: HangKind,
  dir: string,
  read: LoadedRead,
  manifest: Manifest,
  writer: WriterRun | undefined,
  reread: ReconcileReread | null
): { problems: string[]; notes: string[]; diagnosed: DiagnosedRead } {
  const hang = hangOf(kind, manifest);
  const getRoutes = routesOf(dir, read.record);
  const snapshot = reread === null ? writerSnapshot(dir, writer) :
    objectOf(parsedJson(readFileSync(join(dir, reread.file), "utf8")));
  const routes = writer === undefined && reread === null ? getRoutes : objectOf(snapshot.routes);
  const lines = serverLinesOf(dir);
  const earlier = reread?.read_id ?? writer?.writes[0]?.log_id;
  const historySource: DiagnosedTarget | undefined = kind === "commit-list" || kind === "compare"
    ? {
        repo: manifest.history.repo,
        names: { number: String(manifest.history.pulls.a3.number) },
        message: diagnosticFields.failedReadMessages[0],
      }
    : undefined;
  const diagnosed = { ...diagnosedOf(read, "read", undefined, earlier), source: historySource };
  const answer = answerOf(read);
  const { key: hungKey, route } = hang.fault;
  const hung = Object.entries(objectOf(routes[route]))
    .filter(([key]) => hungKey === undefined || hungKey === null || key === hungKey);
  const problems = [
    ...boundProblems(read, getRoutes, true),
    ...historyPeakProblems(writer === undefined
      ? read.record.github.peak_compare_history_in_flight
      : numberOf(objectOf(snapshot.peak_in_flight).compare_history) ?? 0, {
      atMost: writer === undefined ? resultsReadCallCap : 1,
    }),
    ...answerBoundProblems(read.record.request?.elapsed_ms ?? null),
    ...(writer === undefined && reread === null ? [] : [
      ...answerBoundProblems(reread === null ? writer?.writes[0]?.wall_ms ?? null : reread.elapsed_ms),
      ...oncePerKeyProblems({ [route]: Object.fromEntries(hung) }),
      ...(hung.some(([, counts]) => (numberOf(objectOf(objectOf(counts).statuses)["0"]) ?? 0) > 0)
        ? [] : [`the writer recorded no unanswered request to ${route} ${hungKey ?? ""}`]),
    ]),
    ...(answer === undefined ? [] : readFailedProblems(answer, hang.checks)),
    ...diagnosticsProblems(lines, [diagnosed]),
    ...hungCauseProblems(lines, diagnosed.log_id, hang.causes, hang.chained, diagnosed.earlier),
  ];
  const causes = causeLinesOf(lines, diagnosed.log_id);
  const notes = [
    `request line: elapsed_ms ${read.record.request?.elapsed_ms ?? "none"}, log_id ${diagnosed.log_id || "none"}; the client's own time ${read.record.wall_ms} ms`,
    `the hung route ${route}, its keys asked and their answers by status (0 for none): ${hung.map(([key, counts]) => `${key} ${JSON.stringify(objectOf(counts).statuses)}`).join("; ") || "none"}`,
    ...causes.map(
      (line) =>
        `cause line: ${textOf(line.dependency)} of ${textOf(line.repo)}: ${textOf(line.error).slice(0, 200)}`
    ),
  ];
  return { diagnosed, notes, problems };
}

/** The problems and notes of a history cell, and the reads its diagnostics judge held to their
 *  causes (docs/results-many-heads.md, "The history cells"). A head cell's problems are what it
 *  must answer; a control's (history-control) are each way it did not show the defect the head
 *  repairs. */
function historyVerdict(
  cell: Cell,
  dir: string,
  loaded: readonly LoadedRead[],
  manifest: Manifest,
  evidence: HistoryEvidence | null,
  writer: WriterRun | undefined
): { problems: string[]; notes: string[]; diagnosed: DiagnosedRead[] } {
  const problems: string[] = [];
  const notes: string[] = [];
  const diagnosed: DiagnosedRead[] = [];
  const h = manifest.history;
  const lines = serverLinesOf(dir);
  const control = cell.judge.kind === "history-control";
  const answers = loaded.map((read) => answerOf(read) ?? null);
  const [first] = loaded;
  const firstAnswer = answers[0] ?? null;
  const checkOfRole = (answer: JsonValue, role: HistoryRole) =>
    checkOf(answer, h.checks[role]?.[0] ?? "");
  const pullOf = (name: HistoryPullName) => ({
    head: h.pulls[name].head,
    number: h.pulls[name].number,
    repo: h.repo,
  });
  const postSnapshot = writerSnapshot(dir, writer);
  const intakes = new Map((evidence?.intakes ?? []).map((intake) => [intake.name, intake]));
  const snapshots = new Map([...intakes.values()].map(({ name, file }) => [
    name, objectOf(parsedJson(readFileSync(join(dir, file), "utf8"))),
  ]));
  const intakeOf = (name: HistoryPullName) => intakes.get(name);
  const intakeSnapshot = (name: HistoryPullName) => snapshots.get(name) ?? {};
  const intakeTimingOf = (name: HistoryPullName, snapshot: JsonObject): HistoryTiming => {
    const intake = intakeOf(name);
    const ends = historyCallsOf(snapshot, h.pulls[name])
      .map((entry) => numberOf(entry.t1) ?? 0)
      .filter((end) => end > 0);
    return {
      end: intake?.stored_ms ?? null,
      last_history_end: ends.length === 0 ? null : Math.max(...ends),
      start: intake?.published_ms ?? null,
    };
  };
  const historyLineOf = (name: HistoryPullName) => {
    const intake = intakeOf(name);
    return lines.find((line) => {
      const at = Date.parse(textOf(line.time));
      return intake !== undefined && line.msg === historyReadMessage &&
        textOf(line.repo).toLowerCase() === h.repo &&
        textOf(line.number) === String(h.pulls[name].number) &&
        at >= intake.published_ms && at <= intake.stored_ms;
    });
  };
  const pagesOf = (routes: JsonObject, route: string, key: string | null) =>
    Object.keys(objectOf(objectOf(objectOf(routes[route])[key ?? ""]).pages));
  /** The problem with a judged pull request's head row, which must credit `issue` ("" for
   *  nobody), and where `whole` holds, complete with a whole read's marker. */
  const credits = (
    name: HistoryPullName,
    issue: string,
    whole: boolean,
    when: "after the reads" | "after the intake"
  ): string[] => {
    const stored = when === "after the intake" ? evidence?.rows_after_intake : evidence?.rows;
    const row = stored?.[name];
    const number = h.pulls[name].number;
    const want = issue === "" ? "nobody" : issue;
    if (row === null || row === undefined) return [`#${number} has no head row ${when}`];
    if (row.issue !== issue) {
      return [
        `#${number} credits ${row.issue || "nobody"} from ${row.source} ${when}, want ${want}`,
      ];
    }
    if (whole && !(row.complete && row.marked)) {
      return [
        `#${number} credits ${want} ${when}, ${row.complete ? "complete" : "incomplete"}${row.marked ? " with" : " without"} a whole read's marker, want complete with one`,
      ];
    }
    return [];
  };
  const wholeIntakeProblems = (name: HistoryPullName) => {
    const snapshot = intakeSnapshot(name);
    const pull = h.pulls[name];
    const row = evidence?.rows_after_intake[name];
    const timing = intakeTimingOf(name, snapshot);
    const peak = numberOf(objectOf(snapshot.peak_in_flight).compare_history) ?? 0;
    const line = historyLineOf(name);
    const counted = fieldNumber(line ?? {}, "calls");
    const served = historyCallsOf(snapshot, pull).length;
    const want = 3 + 1 + pull.pages;
    notes.push(
      `intake of #${pull.number}: event ${intakeOf(name)?.event_id ?? "missing"}, ${counted ?? "no"} logged history calls, compare peak ${peak}, timing ${JSON.stringify(timing)}`
    );
    return [
      ...(row?.complete && row.marked ? [] : [`intake of #${pull.number} stored no whole attribution`]),
      ...(line?.whole === true || line?.whole === "true" ? [] : [`intake of #${pull.number} logged no whole history`]),
      ...(counted === want && served === want ? [] : [
        `intake of #${pull.number}: ${counted ?? "no"} logged history calls, fake served ${served}, want ${want} each (3 list pages, 1 pull read, ${pull.pages} compare pages)`,
      ]),
      ...(pagesOf(objectOf(postSnapshot.routes), "compare_history", pull.compare_key).length === 0
        ? [] : [`POST walked #${pull.number}'s compare after intake read it whole`]),
      ...historyPeakProblems(peak, { atLeast: intakeHistoryWidth, atMost: intakeHistoryWidth }),
      ...historyTimingProblems(timing, clientBoundMs),
      ...walkProblems(objectOf(snapshot.routes), h, [name]),
    ];
  };
  for (const intake of evidence?.intakes ?? []) {
    const snapshot = intakeSnapshot(intake.name);
    const { counted, sends } = discoverySends(snapshot);
    if (!counted || sends === 0) problems.push(`intake of #${intake.number} recorded no reconciled discovery sends`);
    problems.push(...oncePerKeyProblems(snapshot.routes));
  }

  for (const [index, read] of loaded.entries()) {
    const request = read.record.request;
    notes.push(
      `read ${index + 1}: log_id ${request?.log_id || "none"}, github_calls ${request?.github_calls ?? "none"}, github_history_calls ${request?.github_history_calls ?? "none"}; the fake served ${read.record.github.history_calls} history calls, and compare_history peaked at ${read.record.github.peak_compare_history_in_flight} in flight`
    );
    if (control) {
      // A control shows the defect in a whole answer: a prior read that answered nothing shows none.
      if (answerOf(read) === undefined) {
        problems.push(`read ${index + 1}: the prior build gave no complete answer`);
      }
      continue;
    }
    const once = cell.concurrent !== true;
    problems.push(
      ...boundProblems(read, routesOf(dir, read.record), once).map(
        (problem) => `read ${index + 1}: ${problem}`
      )
    );
    // One results computation keeps at most resultsReadCallCap GitHub calls in flight; two at once
    // may hold twice that.
    if (once) {
      problems.push(
        ...historyPeakProblems(read.record.github.peak_compare_history_in_flight, {
          atMost: resultsReadCallCap,
        })
      );
    }
  }

  switch (cell.history) {
    case "merged31": {
      for (const id of h.checks.merged31 ?? []) {
        const pass = passOf(checkOf(firstAnswer, id));
        if (control && !pass.startsWith("unknown")) {
          problems.push(
            `${id}: a pass stands ${pass || "nothing"} at the prior build, want not known`
          );
        }
        if (!control && pass !== "yes") problems.push(`${id}: a pass stands ${pass}, want yes`);
      }
      if (control || first === undefined) break;
      const unknown = notKnownChecks(firstAnswer);
      if (unknown.length > 0) problems.push(`not known: ${unknown.join(", ")}`);
      for (const name of ["long_a", "long_b", "long_c", "sized"] as const) {
        problems.push(...wholeIntakeProblems(name));
      }
      break;
    }
    case "sized": {
      if (first === undefined) break;
      const unknown = notKnownChecks(firstAnswer);
      if (unknown.length > 0) problems.push(`not known: ${unknown.join(", ")}`);
      const result = objectsOf(checkOfRole(firstAnswer, "sized").results).find(
        (each) => each.commit_sha === h.sized_result
      );
      if (result === undefined || standsOf(result) !== "other_commit") {
        problems.push(
          `the result at ${h.sized_result.slice(0, 12)} stands ${result === undefined ? "nowhere" : standsOf(result)}, want other_commit: the sized pull request credits nobody`
        );
      }
      problems.push(...wholeIntakeProblems("sized"));
      const want = 3 + 1 + h.pulls.sized.pages;
      const metered = evidence?.metrics?.[String(h.installation)] ?? 0;
      notes.push(
        `/metrics counts commit_history calls by installation: ${JSON.stringify(evidence?.metrics ?? {})}`
      );
      if (metered < want) {
        problems.push(
          `envoy_dispatch_github_requests_total{caller="commit_history",installation="${h.installation}"} is ${metered}, want at least ${want} from the intake`
        );
      }
      problems.push(
        ...rateReadingProblems(lines, {
          firstCoreReadMs: evidence?.first_core_read_ms ?? null,
          historyCalls: want,
          installation: h.installation,
          withinMs: rateReadingWithinMs,
        })
      );
      break;
    }
    case "reconcile": {
      const pass = evidence?.reconcile ?? null;
      if (pass === null) problems.push("the cell kept nothing of the reconcile's pass");
      else {
        notes.push(`the pass: ${JSON.stringify(pass)}`);
        problems.push(...reconcileProblems(pass));
      }
      break;
    }
    case "read-through":
    case "intake": {
      // The whole history's issue and the cut list's (the newest 250 commits'), by pull request,
      // with the issue each read reads.
      const cases = [
        { cut: h.issues.held_newest, name: "a3", role: "y3", whole: h.issues.y3 },
        { cut: "", name: "a4", role: "y4", whole: h.issues.y4 },
        { cut: h.issues.x5, name: "a5", role: "x5", whole: h.issues.x5 },
        { cut: h.issues.held_newest, name: "a7", role: "y7", whole: h.issues.y7 },
      ] as const;
      for (const [index, each] of cases.slice(0, loaded.length).entries()) {
        const pass = passOf(checkOfRole(answers[index] ?? null, each.role));
        const credited = control ? each.cut : each.whole;
        const agrees = each.cut === each.whole;
        if ((!control || agrees) && pass !== "yes") {
          problems.push(`${each.role}: a pass stands ${pass || "nothing"}, want yes`);
        }
        if (control && !agrees && pass === "yes") {
          problems.push(
            `${each.role}: a pass stands yes at the prior build, which credits #${h.pulls[each.name].number} to ${credited || "nobody"} from its cut list`
          );
        }
        problems.push(...credits(each.name, credited, !control, "after the reads"));
        if (cell.history === "intake") {
          problems.push(...credits(each.name, credited, !control, "after the intake"));
        }
      }
      if (!control) {
        const walked = cases.slice(0, loaded.length).map(({ name }) => name);
        if (cell.history === "read-through") {
          problems.push(...walkProblems(objectOf(postSnapshot.routes), h, walked));
        } else {
          for (const name of walked) {
            problems.push(...walkProblems(objectOf(intakeSnapshot(name).routes), h, [name]));
          }
        }
      }
      const a7 = loaded[3];
      if (cell.history === "read-through" && !control && a7 !== undefined) {
        const statuses = objectOf(
          objectOf(objectOf(objectOf(postSnapshot.routes).compare_history)[h.pulls.a7.compare_key ?? ""]).statuses
        );
        if ((numberOf(statuses["200"]) ?? 0) === 0) {
          problems.push(
            `#${h.pulls.a7.number}'s compare, whose page 1 passes 1 MiB, answered no page 200`
          );
        }
      }
      break;
    }
    case "a10": {
      if (first === undefined) break;
      const check = checkOfRole(firstAnswer, "y10");
      const a10 = h.pulls.a10;
      if (!passOf(check).startsWith("unknown")) {
        problems.push(
          `y10: a pass stands ${passOf(check)}, want not known: #${a10.number} may be y10's`
        );
      }
      const result = objectsOf(check.results).find((each) => each.commit_sha === a10.head);
      if (result === undefined || !standsOf(result).startsWith("unknown")) {
        problems.push(
          `the result at #${a10.number}'s head stands ${result === undefined ? "nowhere" : standsOf(result)}, want unknown`
        );
      }
      const a10Row = evidence?.rows_after_intake.a10 ?? null;
      if (a10Row === null || a10Row.complete || a10Row.marked) {
        problems.push(
          `#${a10.number}'s head row is ${a10Row === null ? "not stored" : "complete"}, want stored incomplete: its compare's total passes ${maxHistoryCommits} commits`
        );
      }
      const pages = pagesOf(objectOf(intakeSnapshot("a10").routes), "compare_history", a10.compare_key);
      if (pages.join(",") !== "1") {
        problems.push(
          `#${a10.number}'s compare was read at pages ${pages.join(",") || "none"}, want page 1 alone`
        );
      }
      diagnosed.push(diagnosedOf(
        first, "read", { names: { number: String(a10.number) }, repo: h.repo },
        intakeOf("a10")?.event_id ?? ""
      ));
      break;
    }
    case "closed-a8":
    case "closed-a10": {
      const [name, role, own] = cell.history === "closed-a8"
        ? (["closed_a8", "w8", "own_w8"] as const)
        : (["closed_a10", "w10", "own_w10"] as const);
      const closed = h.pulls[name];
      if (control) {
        const asked = first === undefined ? {} : objectOf(routesOf(dir, first.record).commit_pulls);
        if ((numberOf(objectOf(asked[`${h.repo}@${closed.head}`]).fetches) ?? 0) === 0) {
          problems.push(`the legacy GET did not discover #${closed.number} via its result's commit`);
        }
        break;
      }
      const row = evidence?.rows_after_intake[name];
      const snapshot = intakeSnapshot(name);
      if (row === undefined || row === null || row.complete || row.marked) {
        problems.push(`intake did not leave #${closed.number} stored incomplete and unmarked`);
      }
      if (pagesOf(objectOf(snapshot.routes), "compare_history", closed.compare_key)[0] !== "1") {
        problems.push(`intake made no compare read of #${closed.number}`);
      }
      const check = checkOfRole(firstAnswer, role);
      const closedResult = objectsOf(check.results).find((result) => result.commit_sha === closed.head);
      const ownHead = namesPullHead(check, pullOf(own));
      const closedHead = namesPullHead(check, pullOf(name));
      if (passOf(check) !== "yes" || !ownHead.basis || !ownHead.subject ||
          closedHead.basis || closedHead.subject || closedResult === undefined ||
          standsOf(closedResult) !== "other_commit" || notKnownChecks(firstAnswer).length !== 0) {
        problems.push(`${role} did not keep its open head's pass and place the incomplete closed #${closed.number}'s result at other_commit`);
      }
      break;
    }
    case "seeded-x": {
      const named = namesPullHead(checkOfRole(firstAnswer, "x_seeded"), pullOf("seeded"));
      const seeded = h.pulls.seeded;
      if (control) {
        if (named.basis) {
          problems.push(
            `x_seeded compares with #${seeded.number} at the prior build, which credits it to ${h.issues.y_seeded} from its cut list`
          );
        }
        break;
      }
      if (!named.basis || !named.subject) {
        problems.push(
          `x_seeded's check names #${seeded.number} at its head as ${named.basis ? "a basis but no subject" : "no basis"}, want both: its whole history credits x_seeded`
        );
      }
      problems.push(...credits("seeded", h.issues.x_seeded, true, "after the reads"));
      const routes = objectOf(postSnapshot.routes);
      const pulls = objectOf(routes.commit_pulls);
      const fetched = numberOf(objectOf(pulls[`${h.repo}@${h.seeded_result}`]).fetches) ?? 0;
      if (fetched !== 1) {
        problems.push(
          `the read fetched the pull requests of ${h.seeded_result.slice(0, 12)} ${fetched} times, want once: the prior build's settled answer holds off no read`
        );
      }
      if (pagesOf(routes, "compare_history", seeded.compare_key).length === 0) {
        problems.push(`the result writer read no page of #${seeded.number}'s history`);
      }
      break;
    }
    case "seeded-y": {
      const check = checkOfRole(firstAnswer, "y_seeded");
      const pass = passOf(check);
      const seeded = h.pulls.seeded;
      if (control) {
        if (pass !== "yes") {
          problems.push(
            `y_seeded: a pass stands ${pass || "nothing"} at the prior build, want yes from the cut list's credit of #${seeded.number}`
          );
        }
        break;
      }
      if (pass === "yes") {
        problems.push("y_seeded: a pass stands yes, which only the cut list's credit gives");
      }
      if (namesPullHead(check, pullOf("seeded")).basis) {
        problems.push(
          `y_seeded compares with #${seeded.number}, which only its cut list credits to it`
        );
      }
      problems.push(...credits("seeded", h.issues.x_seeded, true, "after the reads"));
      break;
    }
    case "claim": {
      const [a, b] = loaded;
      if (a === undefined || b === undefined) {
        problems.push("the cell holds no two reads");
        break;
      }
      const unannounced = manifest.targets.unannounced_head;
      // Both candidate requests read the first POST's failed claim.
      const claimed: DiagnosedTarget = {
        names: { commit: commitOf(unannounced) },
        repo: manifest.own,
      };
      const earlier = writer?.writes[0]?.log_id ?? "";
      diagnosed.push(diagnosedOf(a, "read 1", claimed, earlier), diagnosedOf(b, "read 2", claimed, earlier));
      break;
    }
    case "overlap": {
      const targets = [manifest.targets.unannounced_head, manifest.targets.merged_only_revealing];
      for (const [index, read] of loaded.entries()) {
        diagnosed.push(
          diagnosedOf(read, `read ${index + 1}`, {
            names: { commit: commitOf(targets[index] ?? "") },
            repo: manifest.own,
          }, writer?.writes[index]?.log_id ?? "")
        );
      }
      break;
    }
    case "a15": {
      const left = evidence?.rows_after_intake.a15;
      const a15 = h.pulls.a15;
      if (left === null || left === undefined) {
        problems.push(`the intake stored no head row of #${a15.number}`);
      } else if (left.complete) {
        problems.push(
          `the intake stored #${a15.number} complete, want incomplete: its history read passed the intake's deadline`
        );
      }
      const timed = intakeTimingOf("a15", intakeSnapshot("a15"));
      const delay = timed.end === null || timed.start === null ? null : timed.end - timed.start;
      if (pagesOf(objectOf(intakeSnapshot("a15").routes), "compare_history", a15.compare_key).join(",") !== "1") {
        problems.push(`#${a15.number}'s deadline fixture did not stop the intake at compare page 1`);
      }
      if (delay === null || delay < intakeHistoryDeadlineMs || delay >= answerBoundMs) {
        problems.push(`#${a15.number}'s incomplete row was observed after ${delay ?? "unknown"} ms, want ${intakeHistoryDeadlineMs} to under ${answerBoundMs} ms after delivery`);
      }
      const delivery = intakeOf("a15")?.event_id ?? "";
      if (first !== undefined) {
        const target: DiagnosedTarget = { names: { number: String(a15.number) }, repo: h.repo };
        diagnosed.push(diagnosedOf(first, "read", target, delivery));
        const causes = causeLinesOf(lines, first.record.request?.log_id ?? "");
        if (!causes.some((line) =>
          textOf(line.number) === String(a15.number) &&
          textOf(line[diagnosticFields.earlierLogId]) === delivery &&
          textOf(line[diagnosticFields.earlierError]).includes(ownDeadlineText)
        )) {
          problems.push(`GET did not retain the intake deadline error for #${a15.number}`);
        }
      }
      break;
    }
    case "intake-width": {
      const intake = evidence?.intake_width ?? null;
      if (intake === null) {
        problems.push("the cell kept nothing of the intake");
        break;
      }
      const { announced_ms: announced, last_history_ms: last, whole_read_ms: whole } = intake;
      const marked =
        whole === null
          ? "with no whole read's marker"
          : `marked whole ${whole - announced} ms after the envelope`;
      notes.push(
        `#${intake.number}'s head row is ${intake.complete ? "complete" : "incomplete"}, ${marked}; its last history call ended ${last === null ? "never" : `${last - announced} ms after the envelope`}; compare_history peaked at ${intake.compare_peak} in flight; the intake asked ${intake.list_pages} list pages and ${intake.compare_pages} of ${intake.want_pages} compare pages`,
        control
          ? `expected of the build before at ${historyLatencyMs} ms a call: 44 calls one after another, about 60 s, past the intake's ${intakeHistoryDeadlineMs} ms history deadline`
          : `expected at ${historyLatencyMs} ms a call: 44 calls in 25 rounds, ${intakeHistoryWidth} compare pages at a time, about 34 s, about 6 s inside the intake's ${intakeHistoryDeadlineMs} ms history deadline`
      );
      problems.push(...(control ? intakeWidthControlProblems : intakeWidthProblems)(intake));
      if (!control) {
        problems.push(
          ...historyPeakProblems(intake.compare_peak, { atLeast: intakeHistoryWidth }),
          ...walkProblems(objectOf(intakeSnapshot("width").routes), h, ["width"])
        );
      }
      break;
    }
    case "diagnosis": {
      if (cell.diagnosis !== undefined && first !== undefined) {
        const { fault, target } = diagnosisOf(cell.diagnosis, manifest);
        const write = writer?.writes[0];
        const reread = evidence?.reread;
        if (reread !== null && reread !== undefined) {
          const snapshot = objectOf(parsedJson(readFileSync(join(dir, reread.file), "utf8")));
          const key = String(fault.key);
          const statuses = objectOf(objectOf(objectOf(snapshot.routes).pull)[key]);
          const expected = cell.diagnosis.status === 502 ? 3 : 1;
          if (numberOf(objectOf(statuses.statuses)[String(cell.diagnosis.status)]) !== expected ||
              numberOf(statuses.fetches) !== 1 || numberOf(statuses.requests) !== expected) {
            problems.push(`the reconcile had no single fetch of ${key} with ${expected} status ${cell.diagnosis.status} response(s)`);
          }
          diagnosed.push(diagnosedOf(first, "read", target, reread.read_id));
        } else if (write === undefined) {
          diagnosed.push(diagnosedOf(first, "read", target));
        } else {
          const expected = cell.diagnosis.status === 502 ? 3 : 1;
          const requests = objectOf(objectOf(objectOf(postSnapshot.routes)[String(fault.route)])[String(fault.key)]);
          const status = cell.diagnosis.status;
          if (numberOf(objectOf(requests.statuses)[String(status)]) !== expected ||
              numberOf(requests.fetches) !== 1 || numberOf(requests.requests) !== expected) {
            problems.push(`POST ${String(fault.route)} ${String(fault.key)} did not send ${expected} request(s) answering ${status} in one fetch`);
          }
          if (cell.diagnosis.dependency === "commit-list" && !writer?.hold_recorded) {
            problems.push(`the POST history writer recorded no rate hold for installation ${h.installation}`);
          }
          const source = cell.diagnosis.dependency === "commit-list" ? target :
            target.names.number !== undefined
              ? { ...target, message: status === 429 ? historyRateLimitMessage : diagnosticFields.failedReadMessages[0] }
              : undefined;
          const getTarget = source === undefined ? target : {
            repo: target.repo, names: { commit: commitOf(write.key) }, status,
          };
          diagnosed.push({ ...diagnosedOf(first, "read", getTarget, write.log_id), source });
        }
      }
      notes.push(
        "a failed stored-heads read cannot be planted in the real process: api/results_diagnostics_test.go's rows prove it; a GitHub that never answers a route is cell 9m's"
      );
      break;
    }
    default:
      break;
  }
  if (diagnosed.length > 0) {
    notes.push(
      ...diagnosed.map(
        (read) =>
          `${read.name}: ${causeLinesOf(lines, read.log_id).length} cause lines on log_id ${read.log_id || "none"}, not known: ${read.not_known.join(", ") || "none"}${read.earlier === undefined ? "" : `, resting on the earlier read ${read.earlier}`}`
      )
    );
    problems.push(...diagnosticsProblems(lines, diagnosed));
  }
  return { diagnosed, notes, problems };
}

/** The problems and notes of a cold-read cell and the five figures it records
 *  (docs/results-many-heads.md, "The cold-read cells"). A head cell's read answers what the
 *  manifest says inside the client's bound, asks GitHub each key once, and is held to
 *  coldReadProblems and coldReadRouteProblems; the prior build's, the control, must end past the
 *  bound the head's is held to. */
function coldReadVerdict(
  cell: Cell,
  dir: string,
  read: LoadedRead | undefined,
  manifest: Manifest,
  fill: HistoryFillRun | null
): { problems: string[]; notes: string[]; figures: ColdReadFigures | null } {
  if (read === undefined) return { figures: null, notes: [], problems: ["the cell kept no read"] };
  const request = read.record.request;
  const figures: ColdReadFigures = {
    db_calls: request?.db_calls ?? null,
    db_ms: request?.db_ms ?? null,
    elapsed_ms: request?.elapsed_ms ?? null,
    github_calls: request?.github_calls ?? null,
    peak_in_flight: read.record.github.peaks,
  };
  const statement = statementMsOf(figures);
  const calibration = join(workDir, "calibration.json");
  const hold = existsSync(calibration) ? readOwn<{ hold_ms: number }>(calibration).hold_ms : null;
  const notes = [
    `five figures: elapsed_ms ${figures.elapsed_ms ?? "none"}, db_calls ${figures.db_calls ?? "none"}, db_ms ${figures.db_ms ?? "none"} (${statement === null ? "no" : statement.toFixed(2)} ms a statement), github_calls ${figures.github_calls ?? "none"}, peak in flight by route ${JSON.stringify(figures.peak_in_flight)}`,
    `the fake's requests by route, recorded beside github_calls and not compared with it: ${JSON.stringify(read.record.github.requests_by_route)}`,
    `latency: production's on each route the read takes, ${JSON.stringify(productionLatency)}; database: ${pgDelay === "off" ? "read directly, as RESULTS_MANY_HEADS_PG_DELAY=off asks" : `the delay proxy held each chunk ${hold ?? "an unknown number of"} ms each way`}`,
  ];
  if (cell.judge.kind === "cold-read-control") {
    return { figures, notes, problems: coldReadControlProblems(figures, read.record.wall_ms) };
  }
  const routes = routesOf(dir, read.record);
  const answer = answerOf(read);
  const listed =
    cell.coldRead === "first"
      ? manifest.cold_read.title_credited.map((number) => `${manifest.own}#${number}`)
      : [];
  const writerRoutes = objectOf(fill?.requests.routes);
  const writerPeaks = Object.fromEntries(
    Object.entries(objectOf(fill?.requests.peak_in_flight)).map(([route, peak]) => [route, numberOf(peak) ?? 0])
  );
  if (fill !== null) notes.push(`history fill REST sends per window: ${fill.windows.join(", ")}; peaks ${JSON.stringify(writerPeaks)}`);
  return {
    figures,
    notes,
    problems: [
      ...boundProblems(read, routes, true),
      ...(answer === undefined ? [] : defaultAnswerProblems(answer, manifest)),
      ...(fill === null ? ["the candidate did not run its history fill"] : []),
      ...coldReadProblems({ ...figures, peak_in_flight: writerPeaks }),
      ...historyPeakProblems(writerPeaks.compare_history ?? 0, { atMost: resultsReadCallCap }),
      ...coldReadRouteProblems(writerRoutes, { compared: manifest.cold_read.off_branch_commits, listed }),
      ...oncePerKeyProblems(writerRoutes),
    ],
  };
}

/** Judges one cell from what it kept, and answers its problems, its notes, the reads its
 *  diagnostics judge held to their causes, and a cold-read cell's five figures. */
function judge(
  cell: Cell,
  dir: string,
  reads: readonly ReadRecord[],
  rows: readonly CredentialRow[],
  manifest: Manifest,
  evidence: HistoryEvidence | null,
  writers: readonly WriterRun[],
  liveServerLog: string,
  fill: HistoryFillRun | null
): {
  problems: string[];
  notes: string[];
  diagnosed: DiagnosedRead[];
  cold_read: ColdReadFigures | null;
} {
  const problems: string[] = [];
  const notes: string[] = [];
  const diagnosed: DiagnosedRead[] = [];
  const loaded = reads.map((record) => loadRead(dir, record));
  const first = loaded[0];
  const spec = cell.reads[0] ?? mainRead("full");
  if (cell.server === "head") {
    for (const file of new Set(reads.map((read) => read.github.file))) {
      const snapshot = objectOf(parsedJson(readFileSync(join(dir, file), "utf8")));
      problems.push(...getDiscoveryProblems(snapshot).map((problem) => `${file}: ${problem}`));
    }
    for (const writer of writers) {
      problems.push(...writerFaultProblems(cell, dir, writer, loaded, serverLinesOf(dir)));
    }
  }
  const j = cell.judge;
  for (const read of loaded) {
    const answers = read.record.answers
      .map(
        (each) =>
          `${each.status ?? "no status"} ${each.complete ? "complete" : "cut"} ${each.bytes} B`
      )
      .join(", ");
    notes.push(
      `${read.record.command}: exit ${read.record.code} in ${read.record.wall_ms} ms; answer ${answers || "none"}; GitHub ${read.record.github.requests} requests, ${read.record.github.fetches} fetches, peak ${read.record.github.peak_in_flight} in flight`
    );
    for (const line of read.record.access) {
      notes.push(
        `access: status=${line.status} elapsed_ms=${line.elapsed_ms} db_calls=${line.db_calls} db_ms=${line.db_ms} bytes=${line.bytes}`
      );
    }
    const answer = answerOf(read);
    if (answer !== undefined && read.record.form !== "v2") {
      const passes = checksOfAnswer(answer).map(
        (check) => `${textOf(check.block_id)}=${passOf(check)}`
      );
      notes.push(`passes: ${passes.slice(0, 13).join(" ")}${passes.length > 13 ? " …" : ""}`);
    }
  }
  if (j.kind === "oracle" || j.kind === "client-oracle") {
    for (const read of loaded) {
      const answer = answerOf(read);
      if (read.record.code !== 0) {
        problems.push(
          `${read.record.command} exited ${read.record.code}: ${read.stderr.trim().slice(0, 300)}`
        );
      }
      if (answer === undefined) {
        problems.push("its client got no complete 200 answer");
        continue;
      }
      problems.push(...contentProblems(spec, answer, manifest));
      writeJson(join(dir, "answer.normalized.json"), normalizeAnswer(answer, githubOrigins()));
    }
  } else if (j.kind === "unrecorded-pull") {
    const answer = first === undefined ? undefined : answerOf(first);
    if (first === undefined || answer === undefined || first.record.code !== 0) {
      problems.push("the unrecorded pull request case got no complete results answer");
    } else {
      const pull = manifest.open_heads.find((head) => head.repo === manifest.own && head.number === 404);
      if (pull === undefined) throw new Error("fixture lost pull request #404");
      const check = checksOfAnswer(answer).find((candidate) => candidate.block_id === "h-selectors");
      const pass = check === undefined ? "(omitted)" : passOf(check);
      if (pass !== "unknown" && !pass.startsWith("unknown:")) {
        problems.push(`h-selectors: ${pass}, want not known for the unrecorded pull request`);
      }
      const logID = first.record.request?.log_id;
      const cause = logID && logLinesOf(readFileSync(liveServerLog, "utf8")).some(
        (line) => {
          const listed = line[diagnosticFields.checks];
          const checks = Array.isArray(listed) ? listed : textOf(listed).match(/[^\s[\],]+/g) ?? [];
          return line[diagnosticFields.logId] === logID &&
            line.msg === diagnosticFields.causeMessage &&
            line.repo === pull.repo &&
            String(line.number) === String(pull.number) &&
            checks.includes("h-selectors") &&
            /\b(not (?:been )?recorded|unrecorded)\b/i.test(textOf(line.error));
        }
      );
      if (!cause) {
        problems.push(`h-selectors: no missing-record cause for ${pull.repo}#${pull.number}`);
      }
    }
  } else if (j.kind === "equal") {
    const want = firstReadOf(j.to);
    if (first === undefined || want === undefined)
      problems.push(`no read, or no cell ${j.to} to compare with`);
    else {
      problems.push(...boundProblems(first, routesOf(dir, first.record), true));
      const answer = answerOf(first);
      if (answer !== undefined) problems.push(...contentProblems(spec, answer, manifest));
      problems.push(...equalityProblems(first, want, j.to, join(dir, "diff.txt")));
    }
  } else if (j.kind === "timeout") {
    const printed = `${first?.stdout ?? ""}${first?.stderr ?? ""}`;
    if (first === undefined) problems.push("no read");
    else if (first.record.code === 0) {
      problems.push(
        `the negative control read completed in ${first.record.wall_ms} ms with exit 0`
      );
    } else if (!printed.includes("The operation timed out.")) {
      problems.push(
        `it exited ${first.record.code} without "The operation timed out.": ${printed.trim().slice(0, 300)}`
      );
    } else if (first.record.wall_ms < clientBoundMs - 1_000) {
      problems.push(
        `it timed out after ${first.record.wall_ms} ms, before the client's ${clientBoundMs}`
      );
    }
  } else if (j.kind === "fault") {
    const oracleRead = firstReadOf(j.oracle);
    const oracle = oracleRead === undefined ? undefined : answerOf(oracleRead);
    if (oracle === undefined)
      problems.push(`${j.oracle} holds no complete answer to judge against`);
    const baseId = cell.id.replace("-head", "-base");
    const baseCell = loadCell(baseId);
    for (const [index, read] of loaded.entries()) {
      const routes = routesOf(dir, read.record);
      const baseRecord = baseCell?.reads[index];
      const baseRead =
        baseRecord === undefined ? undefined : loadRead(cellDirOf(baseId), baseRecord);
      const base = baseRead === undefined ? undefined : answerOf(baseRead);
      problems.push(...boundProblems(read, routes, true));
      problems.push(...faultProblems(j.fault, read, first ?? read, writers[0], oracle, base, manifest));
      if (j.fault === "5i" && read.record.form === "at-open") {
        if (baseRead === undefined) problems.push(`${baseId} holds no read to compare with`);
        else problems.push(...equalityProblems(read, baseRead, baseId, join(dir, "diff.txt")));
      }
      const answer = answerOf(read);
      if (answer !== undefined && base !== undefined) {
        const diff = answerDiff(answer, base, 60);
        writeFileSync(join(dir, `base-difference-${index + 1}.txt`), `${diff.join("\n")}\n`);
        notes.push(
          `beside ${baseId}: ${diff.length === 0 ? "the same answer" : `${diff.length}${diff.length === 60 ? "+" : ""} differences, the first ${diff.slice(0, 2).join("; ")}`}`
        );
      }
    }
  } else if (j.kind === "words") {
    const head = loaded.find((read) => read.record.client.label === "head");
    const released = loaded.find((read) => read.record.client.label === j.released);
    if (head === undefined || released === undefined) {
      problems.push(`no read of the head's client and of the ${j.released} client`);
    } else {
      const rule = readFailedWordsRuleOf(cell.fault, manifest);
      for (const read of [head, released]) {
        const label = read.record.client.label;
        problems.push(
          ...boundProblems(read, routesOf(dir, read.record), true).map(
            (problem) => `${label}: ${problem}`
          )
        );
        notes.push(
          `${label} ${read.record.client.version} prints for ${rule.check}: ${passLineOf(read.stdout, rule.check) || "no pass line"}`
        );
      }
      const answer = answerOf(head);
      if (answer !== undefined) {
        problems.push(...readFailedWordsProblems(answer, head.stdout, released.stdout, rule));
      }
    }
  } else if (j.kind === "concurrent") {
    const want = firstReadOf(j.to);
    const wantAnswer = want === undefined ? undefined : answerOf(want);
    if (want === undefined || wantAnswer === undefined)
      problems.push(`no answer of ${j.to} to compare with`);
    for (const [index, read] of loaded.entries()) {
      // The two reads' GitHub requests are counted together, so no count is held to one read.
      problems.push(
        ...boundProblems(read, {}, false).map((problem) => `read ${index + 1}: ${problem}`)
      );
      if (want !== undefined) {
        const origins = githubOrigins();
        const diff = textDiff(
          normalizeText(read.stdout, origins).value,
          normalizeText(want.stdout, origins).value
        );
        if (diff.length > 0) {
          problems.push(
            `read ${index + 1}: the printed text differs from ${j.to}'s: ${diff.slice(0, 2).join("; ")}`
          );
        }
      }
    }
    for (const [index, answer] of (first?.answers ?? []).entries()) {
      if (answer === undefined) problems.push(`answer ${index + 1} is no complete 200`);
      else if (wantAnswer !== undefined) {
        const diff = answerDiff(answer, wantAnswer);
        if (diff.length > 0)
          problems.push(
            `answer ${index + 1} differs from ${j.to}'s: ${diff.slice(0, 3).join("; ")}`
          );
      }
    }
    notes.push(
      `the two reads' GitHub requests together, recorded and not gated: ${first?.record.github.requests ?? 0} requests, ${first?.record.github.fetches ?? 0} fetches, ${first?.record.github.repeated_keys.length ?? 0} keys fetched more than once`
    );
  } else if (j.kind === "credentials") {
    problems.push(
      ...credentialProblems(loadCell(j.base)?.credentials ?? [], rows, credentialWants)
    );
  } else if (j.kind === "stop-control") {
    const h = manifest.history;
    const targets = cell.history === "merged31"
      ? (["long_a", "long_b", "long_c", "sized"] as const)
      : (["sized"] as const);
    const compare = first === undefined ? {} : objectOf(routesOf(dir, first.record).compare_history);
    if (!targets.some((name) =>
      (numberOf(objectOf(compare[h.pulls[name].compare_key ?? ""]).requests) ?? 0) > 0
    )) {
      problems.push("the legacy GET requested no compare page of the history under test");
    }
    const numbers = new Set(targets.map((name) => String(h.pulls[name].number)));
    const lines = serverLinesOf(dir).filter((line) => line.repo === h.repo && numbers.has(textOf(line.number)));
    const answered =
      first !== undefined &&
      first.record.code === 0 &&
      first.record.wall_ms < clientBoundMs &&
      answerOf(first) !== undefined;
    notes.push(...historyStopProblems(lines));
    problems.push(...stopControlProblems(lines, answered ? (first?.record.wall_ms ?? 0) : null));
  } else if (j.kind === "hang") {
    if (first === undefined || cell.hang === undefined) {
      problems.push("the cell kept no read of a route GitHub never answers");
    } else {
      const verdict = hangVerdict(cell.hang, dir, first, manifest, writers[0], evidence?.reread ?? null);
      problems.push(...verdict.problems);
      notes.push(...verdict.notes);
      diagnosed.push(verdict.diagnosed);
    }
  }
  if (cell.history !== undefined && j.kind !== "recorded" && j.kind !== "stop-control") {
    const verdict = historyVerdict(cell, dir, loaded, manifest, evidence, writers[0]);
    problems.push(...verdict.problems);
    notes.push(...verdict.notes);
    diagnosed.push(...verdict.diagnosed);
  }
  if (cell.delayMs > 0) {
    notes.push(
      `control delay: ${cell.delayMs} ms added by the fake GitHub to each commit-pulls request, a stated control and not a GitHub latency`
    );
  }
  if (
    cell.history === "merged31" ||
    cell.history === "sized" ||
    cell.history === "reconcile" ||
    cell.history === "intake-width"
  ) {
    notes.push(
      `history latency: ${historyLatencyMs} ms added by the fake GitHub to each history call, the slowest compare page timed for pull request 10241's 6,829-commit history; every other read keeps its own cost`
    );
  }
  if (cell.hang !== undefined) {
    notes.push(
      `GitHub never answers ${cell.hang}: the fake holds each request of it until its caller goes away, and the server keeps production's GitHub settings (githubapp.RequestTimeout 20 s, three tries a page)`
    );
  }
  let coldRead: ColdReadFigures | null = null;
  if (cell.coldRead !== undefined) {
    const verdict = coldReadVerdict(cell, dir, first, manifest, fill);
    problems.push(...verdict.problems);
    notes.push(...verdict.notes);
    coldRead = verdict.figures;
  }
  return { cold_read: coldRead, diagnosed, notes, problems };
}

/** Runs one cell against the stack the script started cold for it, and writes cell.json. */
async function runCell(id: string, stack: Stack): Promise<void> {
  const cell = cellsOf().find((each) => each.id === id);
  if (cell === undefined) throw new Error(`no cell ${id}`);
  const manifest = readOwn<Manifest>(join(workDir, "manifest.json"));
  const provenance = readOwn<Provenance>(join(workDir, "provenance.json"));
  mkdirSync(stack.cell_dir, { recursive: true });
  // The delivery intake's bind is the last thing a booted server does; the second after it lets
  // the boot's own GitHub calls end before the first read empties the counts.
  const nats = await connect({ name: `results-many-heads-${id}`, servers: stack.nats_url });
  await awaitDeliveryIntake(nats, 60_000, 250);
  if (cell.judge.kind === "unrecorded-pull") {
    const pull = manifest.open_heads.find((head) => head.repo === manifest.own && head.number === 404);
    if (pull === undefined || pull.announced) throw new Error("expected #404 with no intake event");
    const base = stack.dispatch_url;
    await callJson(base, "PATCH", issuePath(manifest.issue), {
      Cookie: await devSignIn(base, person),
      Origin: new URL(base).origin,
    }, {
      external_links: manifest.open_heads
        .filter((head) => head.repo !== manifest.own || head === pull)
        .map((head) => ({ url: `https://github.com/${head.repo}/pull/${head.number}` })),
    });
  } else if (cell.server === "head" && cell.judge.kind === "equal" && cell.fault === undefined) {
    // Successful comparisons on the stored reader get the same two heads
    // that the legacy oracle discovers. The unrecorded control keeps #404 out.
    const deferred = pullsOf(manifest.issue, manifest.merged_only_issue).filter(
      (pull) => pull.repo === manifest.own && (pull.number === 404 || pull.number === 2010)
    );
    if (deferred.length !== 2) throw new Error("expected #404 and #2010 in the fixture");
    for (const pull of deferred) {
      await publishPullRequestEnvelope(nats, pull.repo, envelopeOf(pull), "results-many-heads-stored-pr");
    }
    const until = Date.now() + 60_000;
    for (;;) {
      const recorded = Number(await psql(databaseUrl, `
        select count(*) from pull_request_heads
        where repo = '${manifest.own}' and number in (404, 2010)
          and state = 'open' and attribution_complete
      `));
      if (recorded === deferred.length) break;
      if (Date.now() >= until) throw new Error(`intake stored ${recorded} of ${deferred.length} fixture heads`);
      await Bun.sleep(250);
    }
  }
  await Bun.sleep(1_000);
  const writerKeys = writerKeysOf(cell, manifest);
  const writerIssue = writerKeys[0] === undefined
    ? undefined
    : await createWriterIssue(stack, writerKeys[0].split("@")[0] ?? "");
  // A discovery failure in the own repository must not mark linked
  // repositories incomplete. The legacy seed did not write coverage, so
  // exercise the normal writer for the unaffected linked commits first.
  if (cell.server === "head" && writerIssue !== undefined && cell.fault !== undefined && cell.fault !== "5g") {
    const fixturePulls = pullsOf(manifest.issue, manifest.merged_only_issue);
    const evidenceRepos = [manifest.own, ...manifest.linked];
    for (const repo of evidenceRepos) {
      const known = fixturePulls.find((pull) => pull.repo === repo && pull.announced && pull.state === "open");
      if (known === undefined) throw new Error(`fixture has no known open pull request in ${repo}`);
      await publishPullRequestEnvelope(nats, repo, { ...envelopeOf(known), default_branch: "main" }, "results-many-heads-repository");
    }
    const latest = Date.now() + 60_000;
    for (;;) {
      const count = Number(await psql(databaseUrl, `
        select count(*) from results_default_branches
        where branch = 'main' and repo in (${evidenceRepos.map((repo) => `'${repo}'`).join(",")})
      `));
      if (count === evidenceRepos.length) break;
      if (Date.now() >= latest) throw new Error(`intake stored ${count} of ${evidenceRepos.length} default branches`);
      await Bun.sleep(250);
    }
    const beforeMerge = new Set(manifest.checks.filter((check) => check.when === "before_merge").map((check) => check.id));
    for (const [index, repo] of manifest.linked.entries()) {
      const keys = [...new Set(manifest.recorded
        .filter((result) => result.repo === repo && beforeMerge.has(result.check))
        .map((result) => `${repo}@${result.commit}`))];
      if (keys.length === 0) continue;
      const seedIssue = await createWriterIssue(stack, repo);
      await runResultWriter(stack, seedIssue, keys, cell, manifest, null, `linked-evidence-${index + 1}`);
    }
  }
  const faults = faultsOfCell(cell, manifest);
  const rereadKind = cell.hang ?? cell.diagnosis?.dependency;
  const bootReread = cell.server === "head" && (rereadKind === "pull-unproven" || rereadKind === "pull-merge");
  // The 9i cell holds compare page 1 beyond the intake's own history deadline.
  const firstDelays = cell.history === "a15" ? { compare_history: intakeHoldMs } : delaysOf(cell);
  const delays: Readonly<Record<string, unknown>>[] = [firstDelays];
  await fixture(stack, "PUT", "/__fixture/delays", firstDelays);
  if (!bootReread) await fixture(stack, "PUT", "/__fixture/faults", faults);
  const gate = cell.fault === "5b2" ? rateLimitGate(manifest) : null;
  const server = provenance.servers[cell.server];
  if (server === undefined) throw new Error(`provenance.json names no ${cell.server} server`);
  console.log(
    `== ${id}: plan cell ${cell.plan}, the ${cell.server} server ${server.commit.slice(0, 12)}${cell.template === "prior" ? " on the prior build's seed" : cell.template === "read" ? " on the head's cold read's seed" : ""}, ${cell.delayMs > 0 ? `a control delay of ${cell.delayMs} ms on each commit-pulls request` : "no control delay"}${cell.fault === undefined ? "" : `, fault ${cell.fault}`}${cell.history === undefined ? "" : `, history case ${cell.history}`}${cell.hang === undefined ? "" : `, GitHub never answering ${cell.hang}`}${cell.coldRead === undefined ? "" : `, a ${cell.coldRead} cold read at production's latency`}`
  );
  const intakes: HistoryIntake[] = [];
  let metrics: Record<string, number> | null = null;
  let firstCoreRead: number | null = null;
  let intakeWidth: IntakeWidthEvidence | null = null;
  for (const name of envelopesOf(cell)) {
    // Give each writer its own fake window and wait for its head write before a reset.
    await fixture(stack, "PUT", "/__fixture/requests", {});
    const [published] = await publishHistoryEnvelopes(nats, manifest, [name], 120_000);
    if (published === undefined) throw new Error(`no envelope published for ${name}`);
    const stored_ms = Date.now();
    const file = `intake-${name}.github-requests.json`;
    const requests = await fixture(stack, "GET", "/__fixture/requests");
    writeJson(join(stack.cell_dir, file), requests);
    const intake = { ...published, file, stored_ms };
    intakes.push(intake);
    if (name === "width") intakeWidth = await intakeWidthEvidenceOf(manifest, intake, requests);
    if (cell.history === "sized") {
      metrics = await historyMetricsOf(stack);
      firstCoreRead = numberOf(objectOf(requests.rate_limit).first_core_read_ms);
    }
  }
  const rowsAfterIntake = await storedHeadsOf(manifest.history, intakes.map(({ name }) => name), cell.server);
  if (intakes.length > 0 && Object.keys(firstDelays).length > 0) {
    delays.push({});
    await fixture(stack, "PUT", "/__fixture/delays", {});
  }
  await nats.close();
  const writers = writerIssue === undefined
    ? []
    : [await runResultWriter(stack, writerIssue, writerKeys, cell, manifest, gate)];
  const reread = bootReread ? await reconcileRereadOf(stack, manifest) : null;
  const fill = cell.server === "head" && cell.coldRead !== undefined
    ? await runColdHistoryFill(stack)
    : null;
  const reads: ReadRecord[] = [];
  const notes: string[] = [];
  let rows: CredentialRow[] = [];
  if (cell.credentials === true) {
    rows = await credentialRows(stack, manifest);
  } else if (cell.concurrent === true) {
    reads.push(...(await runReads(stack, manifest, provenance, cell.reads, "read")));
  } else {
    for (const [index, read] of cell.reads.entries()) {
      if (index > 0 && cell.faultsEachRead === true && writerIssue === undefined) {
        await fixture(stack, "PUT", "/__fixture/faults", faults);
      }
      let during: (() => Promise<void>) | undefined;
      if (gate !== null && writerIssue === undefined) {
        await fixture(stack, "PUT", "/__fixture/gate", gate);
        during = async () => {
          notes.push(`the legacy GET recorded the rate hold: ${await releaseOnceHeld(stack, manifest)}`);
        };
      }
      const name = cell.reads.length === 1 ? "read" : `read-${index + 1}`;
      reads.push(...(await runReads(stack, manifest, provenance, [read], name, during)));
    }
  }
  const reconcile = cell.history === "reconcile" ? await reconcileEvidenceOf(stack, manifest) : null;
  if (cell.history === "sized" && cell.server === "head") {
    await awaitRateReading(stack, manifest, firstCoreRead);
  }
  const evidence: HistoryEvidence | null =
    cell.history === undefined && reread === null
      ? null
      : {
          intakes,
          first_core_read_ms: firstCoreRead,
          intake_width: intakeWidth,
          metrics,
          reconcile,
          reread,
          rows: await storedHeadsOf(manifest.history, judgedPullsOf(cell), cell.server),
          rows_after_intake: rowsAfterIntake,
        };
  const verdict = judge(cell, stack.cell_dir, reads, rows, manifest, evidence, writers, stack.server_log, fill);
  const stored: StoredCell = {
    cold_read: verdict.cold_read,
    ...(fill === null ? {} : { cold_fill_peaks: Object.fromEntries(
      Object.entries(objectOf(fill.requests.peak_in_flight)).map(([route, peak]) => [route, numberOf(peak) ?? 0])
    ) }),
    cpus: provenance.cpus,
    credentials: rows,
    delay_ms: cell.delayMs,
    delays_set: delays,
    diagnosed: verdict.diagnosed,
    fault: cell.fault ?? null,
    faults_set: faults,
    gate_set: gate,
    history: evidence,
    id,
    judge: cell.judge,
    notes: [...notes, ...verdict.notes],
    ok: verdict.problems.length === 0,
    plan: cell.plan,
    problems: verdict.problems,
    reads,
    server: { commit: server.commit, label: cell.server, sha256: server.sha256 },
    writer_runs: writers,
  };
  writeJson(join(stack.cell_dir, "cell.json"), stored);
  for (const line of stored.notes) note(line);
  for (const row of rows) note(`${row.credential}: ${row.status} ${row.code}`.trim());
  const shown = stored.problems.slice(0, 6).join("; ");
  const more = stored.problems.length > 6 ? ` (and ${stored.problems.length - 6} more)` : "";
  if (stored.ok) console.log(`ok ${id}${cell.judge.kind === "recorded" ? " (recorded)" : ""}`);
  else console.log(`FAIL ${id}: ${shown}${more}`);
}

// --- report ------------------------------------------------------------------------------------

/** One of the checker's own negative controls: the planted input, and what the checker said. */
interface NegativeControl {
  readonly name: string;
  readonly rejected: boolean;
  readonly problems: readonly string[];
}

/** The checker's own negative controls, cell 8: each planted input must be rejected, and for the
 *  fault it plants (`names`), not for another the planting left behind. A control whose input
 *  cells the run did not choose (`ran`) is skipped and named among `skipped`. */
function negativeControls(
  manifest: Manifest,
  ran: ReadonlySet<string>
): { controls: NegativeControl[]; skipped: string[] } {
  const out: NegativeControl[] = [];
  const skipped: string[] = [];
  const answerOfCell = (id: string) => {
    const read = firstReadOf(id);
    return read === undefined ? undefined : answerOf(read);
  };
  const plant = (
    name: string,
    inputs: readonly string[],
    planted: JsonValue | undefined,
    check: (value: JsonValue) => string[],
    names: (problem: string) => boolean
  ) => {
    if (inputs.some((id) => !ran.has(id))) {
      skipped.push(name);
      return;
    }
    const problems = planted === undefined ? [] : check(planted);
    const named = problems.filter(names);
    out.push({
      name,
      problems:
        planted === undefined
          ? ["the input to plant was not read"]
          : [...named, ...problems.filter((problem) => !names(problem))].slice(0, 5),
      rejected: named.length > 0,
    });
  };
  const discoveryCell = "c9b-sized-head";
  const intake = loadCell(discoveryCell)?.history?.intakes.find(({ name }) => name === "sized");
  const writerSnapshotAsGet = intake === undefined ? undefined : objectOf(
    parsedJson(readFileSync(join(cellDirOf(discoveryCell), intake.file), "utf8"))
  );
  plant(
    `${discoveryCell}'s GET counters replaced with the real intake's discovery sends`,
    [discoveryCell],
    writerSnapshotAsGet,
    (value) => getDiscoveryProblems(objectOf(value)),
    (problem) => problem.startsWith("GET sent ")
  );
  const oracle = answerOfCell("c1-json");
  const removed = manifest.open_heads.at(-1);
  let withoutHead: JsonValue | undefined;
  if (oracle !== undefined && removed !== undefined) {
    withoutHead = structuredClone(oracle);
    const kept = (basis: JsonValue | undefined) => {
      const b = objectOf(basis);
      return !(
        b.kind === "pull_request" &&
        b.commit === removed.head &&
        b.pull_request === removed.number
      );
    };
    for (const check of checksOfAnswer(withoutHead)) {
      check.compared_with = objectsOf(check.compared_with).filter(kept);
      const pass = objectOf(check.pass_stands);
      pass.subjects = objectsOf(pass.subjects).filter((subject) => kept(subject.basis));
    }
  }
  plant(
    "an answer with one open head removed",
    ["c1-json"],
    withoutHead,
    (value) => defaultAnswerProblems(value, manifest),
    (problem) => removed !== undefined && problem.includes(`${removed.repo}#${removed.number} `)
  );
  let stalePass: JsonValue | undefined;
  if (oracle !== undefined) {
    stalePass = structuredClone(oracle);
    for (const check of checksOfAnswer(stalePass).filter(
      (each) => each.block_id === "c-left-behind"
    )) {
      // The pass moves to yes and each result to at_basis; its subjects, roles and everything else
      // stay as the oracle read them.
      const { reason: _reason, ...pass } = objectOf(check.pass_stands);
      check.pass_stands = { ...pass, answer: "yes" };
      for (const result of objectsOf(check.results)) result.commit_stands = { answer: "at_basis" };
    }
  }
  plant(
    "an answer whose stale pass reads yes",
    ["c1-json"],
    stalePass,
    (value) => defaultAnswerProblems(value, manifest),
    (problem) => problem.startsWith("c-left-behind: a pass stands yes")
  );
  plant(
    "the --at answer in place of the default answer",
    ["c1-at-open"],
    answerOfCell("c1-at-open"),
    (value) => defaultAnswerProblems(value, manifest),
    (problem) => / bases, want \d+$/.test(problem)
  );
  // normalizeAnswer puts a URL's query in one normal form (its parameters sorted by name, each value
  // decoded and encoded again): a value that differs still fails the comparison of a head read with
  // its baseline.
  const failedUrl = "GET https://api.github.test/repos/o/r/commits/c0ffee/check-runs";
  plant(
    "a CI detail whose GitHub URL differs in a query value, not only in its order",
    [],
    { detail: `${failedUrl}?filter=all&per_page=99&page=1: 500` },
    (value) => answerDiff(value, { detail: `${failedUrl}?filter=all&page=1&per_page=100: 500` }),
    (problem) => problem.startsWith("$.detail")
  );
  // The fake GitHub origins the stacks recorded become one token, and nothing else does: with two
  // recorded origins, a detail whose path differs, a detail on a host no stack recorded, and one
  // on 127.0.0.1 at a port no stack recorded (which a rule for any loopback port would pass), still
  // fail the comparison.
  const [baseGithub, headGithub] = ["http://127.0.0.1:40001", "http://127.0.0.1:40002"];
  const runsPath = "/repos/acme/many/commits/c0ffee/check-runs?filter=all&page=1&per_page=100";
  plant(
    "a CI detail on a recorded fake GitHub whose path differs",
    [],
    {
      detail: `GET ${headGithub}/repos/acme/other/commits/c0ffee/check-runs?filter=all&page=1&per_page=100: 500`,
    },
    (value) =>
      answerDiff(value, { detail: `GET ${baseGithub}${runsPath}: 500` }, 20, [
        baseGithub,
        headGithub,
      ]),
    (problem) => problem.startsWith("$.detail")
  );
  plant(
    "a CI detail on a host no stack recorded",
    [],
    { detail: `GET http://127.0.0.2:40002${runsPath}: 500` },
    (value) =>
      answerDiff(value, { detail: `GET ${baseGithub}${runsPath}: 500` }, 20, [
        baseGithub,
        headGithub,
      ]),
    (problem) => problem.startsWith("$.detail")
  );
  plant(
    "a CI detail on 127.0.0.1 at a port no stack recorded",
    [],
    { detail: `GET http://127.0.0.1:40003${runsPath}: 500` },
    (value) =>
      answerDiff(value, { detail: `GET ${baseGithub}${runsPath}: 500` }, 20, [
        baseGithub,
        headGithub,
      ]),
    (problem) => problem.startsWith("$.detail")
  );
  // The base's own table where it holds the unknown bearer's refusal, else the table every row
  // must answer; the head's is the same table with that one row answered 200.
  const kept = loadCell("c7-base")?.credentials ?? [];
  const base: readonly CredentialRow[] = kept.some(
    (row) => row.credential === "an unknown bearer" && row.status === 401
  )
    ? kept
    : credentialWants.map((want) => ({
        code: want.code ?? "",
        credential: want.credential,
        request: "planted",
        status: want.status,
      }));
  plant(
    "a credential table whose unknown bearer, refused at the base, is answered 200 at the head",
    [],
    null,
    () =>
      credentialProblems(
        base,
        base.map((row) =>
          row.credential === "an unknown bearer" ? { ...row, code: "", status: 200 } : row
        ),
        credentialWants
      ),
    (problem) => problem.startsWith("an unknown bearer: the base answers 401")
  );
  // 5(b)'s head answer with one linked result that reads unknown for read_failed naming its own
  // linked repository, whose discoveries all answered: a client would print that repository as
  // the one whose read did not answer, where the read that failed was the own repository's.
  const discoveryRule = failedDiscoveryRuleOf("5b", manifest);
  const faulted = answerOfCell("c5b-head");
  let misnamed: JsonValue | undefined;
  let misnamedRepo = "";
  if (faulted !== undefined && oracle !== undefined) {
    misnamed = structuredClone(faulted);
    const linked = checksOfAnswer(misnamed)
      .filter((check) => check.when === "before_merge")
      .flatMap((check) => objectsOf(check.results))
      .find(
        (result) =>
          standsOf(result) === "unknown:read_failed" &&
          discoveryRule.linkedResults.has(textOf(result.id))
      );
    if (linked === undefined) misnamed = undefined;
    else {
      misnamedRepo = discoveryRule.linkedResults.get(textOf(linked.id)) ?? "";
      linked.commit_stands = { ...objectOf(linked.commit_stands), repo: misnamedRepo };
    }
  }
  plant(
    "c5b-head's answer with a linked result naming its repository, whose discoveries all answered",
    ["c1-json", "c5b-head"],
    misnamed,
    (value) => failedDiscoveryProblems(value, oracle ?? null, discoveryRule),
    (problem) =>
      misnamedRepo !== "" && problem.includes(`naming ${misnamedRepo}, want no repository`)
  );
  // 5(b)'s head answer with c-after's own result and pass put back to the oracle's: the failed
  // discovery of the own repository could change that repository's merges, so a result of it
  // that still stands at its basis is a pass the read could not know.
  let ownAtBasis: JsonValue | undefined;
  if (faulted !== undefined && oracle !== undefined) {
    ownAtBasis = structuredClone(faulted);
    const check = checksOfAnswer(ownAtBasis).find((each) => each.block_id === "c-after");
    const was = checksOfAnswer(oracle).find((each) => each.block_id === "c-after");
    if (check === undefined || was === undefined) ownAtBasis = undefined;
    else {
      const oracleResults = new Map(
        objectsOf(was.results).map((result) => [textOf(result.id), result])
      );
      for (const result of objectsOf(check.results)) {
        const stood = oracleResults.get(textOf(result.id));
        if (stood !== undefined) result.commit_stands = structuredClone(stood.commit_stands);
      }
      check.pass_stands = structuredClone(was.pass_stands);
    }
  }
  plant(
    "c5b-head's answer with c-after's own result left at the oracle's at_basis under the own repository's failed discovery",
    ["c1-json", "c5b-head"],
    ownAtBasis,
    (value) => failedDiscoveryProblems(value, oracle ?? null, discoveryRule),
    (problem) =>
      problem.startsWith("c-after: the result at ") &&
      problem.endsWith(`want unknown:read_failed, since the discovery of ${manifest.own} failed`)
  );
  // 5h's head text with h-selectors' words replaced by the bare tally a released client prints.
  const wordsCell = loadCell("c5h-head");
  const wordsReads = (wordsCell?.reads ?? []).map((record) =>
    loadRead(cellDirOf("c5h-head"), record)
  );
  const headRead = wordsReads.find((read) => read.record.client.label === "head");
  const releasedRead = wordsReads.find((read) => read.record.client.label === wordsClient);
  const headAnswer = headRead === undefined ? undefined : answerOf(headRead);
  const wordsRule = readFailedWordsRuleOf(wordsCell?.fault ?? undefined, manifest);
  const bareTally =
    headRead !== undefined && headAnswer !== undefined && releasedRead !== undefined
      ? withBareTally(headRead.stdout, wordsRule.check)
      : undefined;
  plant(
    "c5h-head's head text with h-selectors' words replaced by the released tally line",
    ["c5h-head"],
    bareTally,
    (value) =>
      readFailedWordsProblems(
        headAnswer ?? null,
        textOf(value),
        releasedRead?.stdout ?? "",
        wordsRule
      ),
    (problem) => problem.startsWith(`${wordsRule.check}: the head's client prints`)
  );
  // The history cells' diagnostics and timing judges, each fed its cell's own record with one
  // fault planted in it.
  const linesOfCell = (id: string) => {
    const log = join(cellDirOf(id), "logs", "dispatch.log");
    return existsSync(log) ? logLinesOf(readFileSync(log, "utf8")) : undefined;
  };
  const diagnosedOfCell = (id: string) => loadCell(id)?.diagnosed ?? [];
  const { earlierAt, earlierError, earlierLogId, logId } = diagnosticFields;
  const causesTaken = "c9j-commit-pulls-502-head";
  const causedReads = diagnosedOfCell(causesTaken);
  plant(
    `${causesTaken}'s log with its cause lines taken out`,
    [causesTaken],
    linesOfCell(causesTaken)?.filter((line) =>
      causedReads.every((read) => causeLinesOf([line], read.log_id).length === 0)
    ),
    (value) => diagnosticsProblems(objectsOf(value), causedReads),
    (problem) => problem.includes("and no cause line with")
  );
  const overlapped = "c9h-overlap-head";
  const [one, two] = diagnosedOfCell(overlapped);
  plant(
    `${overlapped}'s log with the ${logId} of its two requests swapped on their cause lines`,
    [overlapped],
    one === undefined || two === undefined
      ? undefined
      : linesOfCell(overlapped)?.map((line) => {
          if (causeLinesOf([line], one.log_id).length > 0) return { ...line, [logId]: two.log_id };
          if (causeLinesOf([line], two.log_id).length > 0) return { ...line, [logId]: one.log_id };
          return line;
        }),
    (value) => diagnosticsProblems(objectsOf(value), diagnosedOfCell(overlapped)),
    (problem) => problem.includes("a diagnostic line of its request names")
  );
  const earlierTaken = "c9i-a15-head";
  plant(
    `${earlierTaken}'s log with no line carrying ${earlierLogId}`,
    [earlierTaken],
    linesOfCell(earlierTaken)?.map((line) => {
      const { [earlierLogId]: _earlier, ...rest } = line;
      return rest;
    }),
    (value) => diagnosticsProblems(objectsOf(value), diagnosedOfCell(earlierTaken)),
    (problem) => problem.includes(`carries ${earlierLogId}=`)
  );
  const earlierFacts = "c9h-claim-head";
  plant(
    `${earlierFacts}'s log with no ${earlierAt} and no ${earlierError}`,
    [earlierFacts],
    linesOfCell(earlierFacts)?.map((line) => {
      const { [earlierAt]: _at, [earlierError]: _error, ...rest } = line;
      return rest;
    }),
    (value) => diagnosticsProblems(objectsOf(value), diagnosedOfCell(earlierFacts)),
    (problem) =>
      problem.includes(`carries no ${earlierAt}`) || problem.includes(`carries no ${earlierError}`)
  );
  const timedCell = "c9a-merged31-head";
  const timedIntake = loadCell(timedCell)?.history?.intakes.find(({ name }) => name === "long_a");
  plant(
    `${timedCell}'s last history page moved to 31 s after its envelope`,
    [timedCell],
    timedIntake === undefined ? undefined : {
      end: timedIntake.stored_ms,
      last: timedIntake.published_ms + 31_000,
      start: timedIntake.published_ms,
    },
    (value) => {
      const timing = objectOf(value);
      return historyTimingProblems(
        {
          end: numberOf(timing.end),
          last_history_end: numberOf(timing.last),
          start: numberOf(timing.start),
        },
        clientBoundMs
      );
    },
    (problem) => problem.includes("leaving under")
  );
  // Remove the last page from the sized intake's real snapshot; the walk must reject it.
  const sizedCell = "c9b-sized-head";
  const sizedIntake = loadCell(sizedCell)?.history?.intakes.find(({ name }) => name === "sized");
  const sizedRoutes = sizedIntake === undefined ? undefined : objectOf(
    objectOf(parsedJson(readFileSync(join(cellDirOf(sizedCell), sizedIntake.file), "utf8"))).routes
  );
  const sizedKey = manifest.history.pulls.sized.compare_key ?? "";
  const sizedCompare = objectOf(sizedRoutes?.compare_history);
  const sizedCounts = objectOf(sizedCompare[sizedKey]);
  const sizedPages = objectOf(sizedCounts.pages);
  const lastPage = String(manifest.history.pulls.sized.pages);
  plant(
    `${sizedCell}'s writer counters with compare page ${lastPage} removed`,
    [sizedCell],
    sizedRoutes === undefined ? undefined : {
      ...sizedRoutes,
      compare_history: {
        ...sizedCompare,
        [sizedKey]: {
          ...sizedCounts,
          pages: Object.fromEntries(Object.entries(sizedPages).filter(([page]) => page !== lastPage)),
        },
      },
    },
    (value) => walkProblems(objectOf(value), manifest.history, ["sized"]),
    (problem) => problem.includes("compare pages read"),
  );
  // The cold-read judge, fed a head cell's own figures with one of them moved past its bound.
  const figuresOf = (value: JsonValue): ColdReadFigures => {
    const figures = objectOf(value);
    return {
      db_calls: numberOf(figures.db_calls),
      db_ms: numberOf(figures.db_ms),
      elapsed_ms: numberOf(figures.elapsed_ms),
      github_calls: numberOf(figures.github_calls),
      peak_in_flight: Object.fromEntries(
        Object.entries(objectOf(figures.peak_in_flight)).map(([route, peak]) => [
          route,
          numberOf(peak) ?? 0,
        ])
      ),
    };
  };
  const firstRead = "c9k-first-read-head";
  const firstFigures = loadCell(firstRead)?.cold_read ?? null;
  plant(
    `${firstRead}'s request line with elapsed_ms moved to ${answerBoundMs + 1}`,
    [firstRead],
    firstFigures === null ? undefined : { ...firstFigures, elapsed_ms: answerBoundMs + 1 },
    (value) => coldReadProblems(figuresOf(value)),
    (problem) => problem.includes("(elapsed_ms), past")
  );
  const expiredRead = "c9l-expired-read-head";
  const expiredCell = loadCell(expiredRead);
  const expiredFigures = expiredCell?.cold_read ?? null;
  const expiredWriterPeaks = expiredCell?.cold_fill_peaks;
  plant(
    `${expiredRead}'s history writer commit_pulls peak moved to 8 in flight`,
    [expiredRead],
    expiredFigures === null || expiredWriterPeaks === undefined
      ? undefined
      : {
          ...expiredFigures,
          peak_in_flight: { ...expiredWriterPeaks, commit_pulls: 8 },
        },
    (value) => coldReadProblems(figuresOf(value)),
    (problem) => problem.startsWith("commit_pulls peaked at 8 in flight, want at least")
  );
  // The never-answering cells' judges, each fed its head cell's own record with one thing moved:
  // the answer past the bound, the cause lines of the hung route naming another dependency, and
  // the bound that ended each call taken out of their errors.
  const hungCell = "c9m-commit-pulls-head";
  const hungElapsed = loadCell(hungCell)?.reads[0]?.request?.elapsed_ms;
  plant(
    `${hungCell}'s request line with elapsed_ms moved to ${answerBoundMs + 1}`,
    [hungCell],
    hungElapsed === undefined || hungElapsed === null ? undefined : answerBoundMs + 1,
    (value) => answerBoundProblems(numberOf(value)),
    (problem) => problem.includes("(elapsed_ms), past")
  );
  for (const kind of hangKinds) {
    const id = `c9m-${kind}-head`;
    const hang = hangOf(kind, manifest);
    const [read] = diagnosedOfCell(id);
    const lines = linesOfCell(id);
    const hungLogId = read?.log_id ?? "";
    const hungLines = (moved: (line: LogFields) => LogFields) =>
      read === undefined
        ? undefined
        : lines?.map((line) =>
            causeLinesOf([line], hungLogId).length > 0 &&
            hang.causes.some((cause) => cause.dependency === textOf(line.dependency))
              ? moved(line)
              : line
          );
    const judged = (value: JsonValue) =>
      hungCauseProblems(objectsOf(value), hungLogId, hang.causes, hang.chained, read?.earlier);
    plant(
      `${id}'s log with its cause lines of the route GitHub never answered naming another dependency`,
      [id],
      hungLines((line) => ({ ...line, dependency: "the pull request heads stored at a commit" })),
      judged,
      (problem) => problem.startsWith("no cause line of its request names")
    );
    plant(
      `${id}'s log with the bound that ended each call taken out of its cause lines' errors`,
      [id],
      hungLines((line) => ({
        ...line,
        [read?.earlier === undefined ? "error" : earlierError]: textOf(
          line[read?.earlier === undefined ? "error" : earlierError]
        )
          .replaceAll(githubDeadlineText, "status 500")
          .replaceAll(ownDeadlineText, "status 500"),
      })),
      judged,
      (problem) => problem.includes("holds none of")
    );
  }
  const limited = "c9n-commit-list-403-head";
  plant(
    `${limited}'s log with Delivery's line of the history read that met the rate limit taken out`,
    [limited],
    linesOfCell(limited)?.filter((line) => line.msg !== historyRateLimitMessage),
    (value) => diagnosticsProblems(objectsOf(value), diagnosedOfCell(limited)),
    (problem) => problem.includes("no diagnostic line of its writer names")
  );
  for (const reread of ["c9o-pull-unproven-502-head", "c9o-pull-merge-502-head"]) {
    plant(
      `${reread}'s log with its cause line of the pull request moved to the pull request's history`,
      [reread],
      linesOfCell(reread)?.map((line) =>
        line.msg === diagnosticFields.causeMessage && line.dependency === dependencies.pull
          ? { ...line, dependency: dependencies.history }
          : line
      ),
      (value) => diagnosticsProblems(objectsOf(value), diagnosedOfCell(reread)),
      (problem) => problem.includes("no diagnostic line of its request names")
    );
  }
  type WidthPlant = readonly [
    string,
    (evidence: IntakeWidthEvidence) => IntakeWidthEvidence,
    (problem: string) => boolean,
  ];
  const plantWidth = (
    cell: string,
    judged: (evidence: IntakeWidthEvidence) => string[],
    plants: readonly WidthPlant[]
  ) => {
    const intake = loadCell(cell)?.history?.intake_width ?? null;
    for (const [moved, move, names] of plants) {
      const planted = intake === null ? undefined : move(intake);
      plant(
        `${cell}'s evidence with ${moved}`,
        [cell],
        planted === undefined ? undefined : { ...planted },
        () => (planted === undefined ? [] : judged(planted)),
        names
      );
    }
  };
  // The intake-width judge, fed its cell's own evidence with one thing moved: one compare page more
  // in flight than the intake's width, the row read whole only past the intake's history deadline,
  // and the row stored incomplete, as the history deadline leaves it where the pages are asked one
  // at a time.
  plantWidth("c9q-intake-width-head", intakeWidthProblems, [
    [
      `its compare_history peak moved to ${intakeHistoryWidth + 1}`,
      (evidence) => ({ ...evidence, compare_peak: intakeHistoryWidth + 1 }),
      (problem) =>
        problem.startsWith(`compare_history peaked at ${intakeHistoryWidth + 1} in flight`),
    ],
    [
      `its row read whole ${intakeHistoryDeadlineMs + 1} ms after the envelope`,
      (evidence) => ({
        ...evidence,
        whole_read_ms: evidence.announced_ms + intakeHistoryDeadlineMs + 1,
      }),
      (problem) => problem.includes("not before the intake's"),
    ],
    [
      "its row still incomplete at the history deadline, with no whole read's marker",
      (evidence) => ({ ...evidence, complete: false, whole_read_ms: null }),
      (problem) => problem.includes("head row is stored incomplete"),
    ],
  ]);
  // The control's judge, fed the build before's own evidence with one thing moved: its compare
  // pages asked as many at once as the head asks them, and its history read ended inside the
  // deadline with every compare page asked, as a read that deadline never stopped.
  plantWidth("c9q-intake-width-before", intakeWidthControlProblems, [
    [
      `its compare_history peak moved to ${intakeHistoryWidth}`,
      (evidence) => ({ ...evidence, compare_peak: intakeHistoryWidth }),
      (problem) =>
        problem.startsWith(`compare_history peaked at ${intakeHistoryWidth} in flight, where`),
    ],
    [
      `its last history call ending ${intakeHistoryDeadlineMs - 1} ms after the envelope and every compare page asked`,
      (evidence) => ({
        ...evidence,
        compare_pages: evidence.want_pages,
        last_history_ms: evidence.announced_ms + intakeHistoryDeadlineMs - 1,
      }),
      (problem) => problem.includes("nothing shows that deadline stopped its history read"),
    ],
  ]);
  // 5i's full text with h-selectors' words replaced by the bare tally a released client prints.
  const formsCell = "c5i-head-full";
  const formsRead = firstReadOf(formsCell);
  const formsRule = readFailedWordsRuleOf("5i", manifest);
  plant(
    `${formsCell}'s text with h-selectors' words replaced by the released tally line`,
    [formsCell],
    formsRead === undefined ? undefined : withBareTally(formsRead.stdout, formsRule.check),
    (value) =>
      headReadFailedWordsProblems(
        (formsRead === undefined ? undefined : answerOf(formsRead)) ?? null,
        textOf(value),
        formsRule
      ),
    (problem) => problem.startsWith(`${formsRule.check}: the head's client prints`)
  );
  return { controls: out, skipped };
}

/** `text`, a head client's, with check `check`'s words of a pass not known replaced by the bare
 *  tally a released client prints, or undefined where the text holds no such words. */
function withBareTally(text: string, check: string): string | undefined {
  const block = checkBlockOf(text, check);
  const planted = block.replace(
    headReadFailedWords,
    (_words: string, yes: string, heads: string) =>
      `A pass stands: not known, as ${yes} of ${heads} heads read yes.`
  );
  return planted === block ? undefined : text.replace(block, () => planted);
}

function report(): number {
  const manifest = readOwn<Manifest>(join(workDir, "manifest.json"));
  const provenance = readOwn<Provenance>(join(workDir, "provenance.json"));
  const rows: Record<string, unknown>[] = [];
  const failures: string[] = [];
  const table = [
    "| cell | plan | server | clients | delay ms | fault | exits | wall ms | GitHub requests / fetches / peak in flight | verdict |",
    "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |",
  ];
  const chosen = chosenCells();
  for (const cell of chosen) {
    const stored = loadCell(cell.id);
    const kind = cell.judge.kind;
    if (stored === undefined) {
      failures.push(`${cell.id}: not run`);
      rows.push({ id: cell.id, plan: cell.plan, verdict: "not run" });
      table.push(`| ${cell.id} | ${cell.plan} | ${cell.server} | | | | | | | not run |`);
      continue;
    }
    let verdict = stored.ok ? "pass" : "FAIL";
    if (kind === "recorded") verdict = "recorded";
    if (
      kind === "timeout" ||
      kind === "history-control" ||
      kind === "stop-control" ||
      kind === "cold-read-control"
    ) {
      verdict = stored.ok ? "failed, as the control must" : "DID NOT FAIL";
    }
    if (!stored.ok) failures.push(`${cell.id}: ${stored.problems.slice(0, 3).join("; ")}`);
    const github = stored.reads.map(
      (read) => `${read.github.requests} / ${read.github.fetches} / ${read.github.peak_in_flight}`
    );
    rows.push({
      access: stored.reads.flatMap((read) => read.access.map((line) => line.line)),
      clients: stored.reads.map((read) => `${read.client.label} ${read.client.version}`),
      cold_read: stored.cold_read,
      credentials: stored.credentials,
      delay_ms: stored.delay_ms,
      exits: stored.reads.map((read) => read.code),
      fault: stored.fault,
      github: stored.reads.map((read) => read.github),
      id: cell.id,
      notes: stored.notes,
      plan: cell.plan,
      problems: stored.problems,
      server: stored.server,
      verdict,
      wall_ms: stored.reads.map((read) => read.wall_ms),
    });
    table.push(
      `| ${cell.id} | ${cell.plan} | ${stored.server.label} ${stored.server.commit.slice(0, 12)} | ${[...new Set(stored.reads.map((read) => `${read.client.label} ${read.client.version}`))].join(", ")} | ${stored.delay_ms} | ${stored.fault ?? ""} | ${stored.reads.map((read) => read.code).join(", ")} | ${stored.reads.map((read) => read.wall_ms).join(", ")} | ${github.join(", ")} | ${verdict} |`
    );
  }
  const { controls, skipped } = negativeControls(manifest, new Set(chosen.map((cell) => cell.id)));
  for (const control of controls) {
    if (!control.rejected) failures.push(`cell 8: the checker did not reject ${control.name}`);
  }
  const calibrationFile = join(workDir, "calibration.json");
  const calibration = existsSync(calibrationFile)
    ? readOwn<{ hold_ms: number; statement_ms: number }>(calibrationFile)
    : null;
  writeJson(join(evidenceDir, "summary.json"), {
    calibration,
    cells: rows,
    control_delay_ms: controlDelayMs,
    cpus: provenance.cpus,
    failures,
    history_latency_ms: historyLatencyMs,
    negative_controls: controls,
    negative_controls_skipped: skipped,
    production_latency: productionLatency,
    provenance,
  });
  const lines = [
    "# results-many-heads.sh",
    "",
    `The runner had ${provenance.cpus} CPUs.`,
    ...Object.entries(provenance.servers).map(
      ([label, server]) =>
        `The ${label} server is ${server?.commit ?? "unknown"} (envoy-dispatch ${server?.sha256 ?? "unknown"}).`
    ),
    ...Object.entries(provenance.clients).map(
      ([label, client]) =>
        `The client ${label} is ${client.version} (${client.integrity}, ${client.source}).`
    ),
    `The ${controlDelayMs} ms delay on each commit-pulls request of cells 3, 4 and 6 is a stated control, not a GitHub latency.`,
    `The ${historyLatencyMs} ms latency on each history call of cells 9a, 9b, 9c and 9q is the slowest compare page timed for pull request 10241's 6,829-commit history; every other read keeps its own cost and is timed at no measured latency.`,
    "Cell 9m's fake GitHub holds each request of the route it never answers until its caller goes away, and its servers keep production's GitHub settings (githubapp.RequestTimeout 20 s, three tries a page).",
    ...(calibration === null
      ? []
      : [
          `Cells 9k and 9l read at production's latency on each route their read takes (${JSON.stringify(productionLatency)}), through a delay proxy that held each database chunk ${calibration.hold_ms} ms each way, from this runner's own ${calibration.statement_ms.toFixed(2)} ms a statement to ${productionStatementMs} ms${pgDelay === "off" ? "; this run read the database directly (RESULTS_MANY_HEADS_PG_DELAY=off)" : ""}.`,
        ]),
    "",
    ...table,
    "",
    "## The checker's negative controls (cell 8)",
    "",
    ...controls.map(
      (control) =>
        `- ${control.name}: ${control.rejected ? `rejected (${control.problems[0] ?? ""})` : "NOT REJECTED"}`
    ),
    ...skipped.map((name) => `- ${name}: not run, as the run chose none of the cells it reads`),
    "",
    "## Failures",
    "",
    ...(failures.length === 0 ? ["None."] : failures.map((failure) => `- ${failure}`)),
    "",
  ];
  writeFileSync(join(evidenceDir, "summary.md"), lines.join("\n"));
  console.log(table.join("\n"));
  for (const control of controls) {
    console.log(`cell 8: ${control.name}: ${control.rejected ? "rejected" : "NOT REJECTED"}`);
  }
  console.log(
    `summary: ${rows.length} cells, ${failures.length} failure(s)${failures.length === 0 ? "" : `:\n  ${failures.join("\n  ")}`}`
  );
  return failures.length === 0 ? 0 : 1;
}

// --- main --------------------------------------------------------------------------------------

if (mode === "cells") {
  try {
    for (const cell of chosenCells()) {
      console.log(
        `${cell.id} ${cell.server} ${cell.template ?? "base"} ${cell.coldRead === undefined ? "direct" : "delayed"}`
      );
    }
  } catch (error) {
    stopped("choosing the cells", error);
  }
  process.exit(0);
}
if (mode === "released") {
  const read = new Set(chosenCells().flatMap((cell) => cell.reads.map((each) => each.client)));
  for (const label of [...releasedClients, wordsClient].filter((each) => read.has(each))) {
    console.log(label);
  }
  process.exit(0);
}
if (!["seed", "seed-prior", "seed-read", "seed-legacy-read", "before", "cell", "report"].includes(mode ?? "")) {
  usage();
}
requireEnvironment();
if (mode === "report") process.exit(report());
const [first, second] = args;
if (first === undefined || ((mode === "cell" || mode === "before") && second === undefined)) {
  usage();
}
if (mode === "seed") {
  await seed(readOwn<Stack>(first)).catch((error: unknown) => stopped("the seed", error));
} else if (mode === "seed-prior") {
  await seedPrior(readOwn<Stack>(first)).catch((error: unknown) =>
    stopped("the prior build's seed", error)
  );
} else if (mode === "seed-read") {
  await seedRead(readOwn<Stack>(first)).catch((error: unknown) =>
    stopped("the head's cold read", error)
  );
} else if (mode === "seed-legacy-read") {
  await seedRead(readOwn<Stack>(first), false).catch((error: unknown) =>
    stopped("the legacy warm read", error)
  );
} else if (mode === "before") {
  await beforeServer(first, readOwn<Stack>(second ?? "")).catch((error: unknown) =>
    stopped(`the setup of cell ${first}`, error)
  );
} else {
  await runCell(first, readOwn<Stack>(second ?? "")).catch((error: unknown) =>
    stopped(`cell ${first}`, error)
  );
}
