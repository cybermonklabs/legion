// The driver of results-many-heads.sh (scripts/e2e/docs/results-many-heads.md). The shell script
// builds the servers and the clients and starts every process; this driver seeds the represented
// case (results-many-heads-fixture.ts), runs each cell's reads through the packaged `dispatch`
// command and the capturing proxy (results-many-heads-proxy.ts), sets the fake GitHub's delay,
// faults and gate for the cell, keeps what each read did in the evidence directory, judges it
// (results-many-heads-answers.ts), and in the end reports every cell and the checker's own
// negative controls.
//
//   bun results-many-heads.ts cells
//       prints each cell's id and the server it runs on (base or head), one per line, in order
//   bun results-many-heads.ts released
//       prints the label of each released client a cell runs (cell 4's, then cell 5h's), one per
//       line
//   bun results-many-heads.ts head-settings
//       prints each setting the head's server gets beside the ones every server gets, NAME=value,
//       one per line
//   RESULTS_MANY_HEADS_AGENT_TOKEN=<token> RESULTS_MANY_HEADS_DATABASE_URL=<dsn> \
//     RESULTS_MANY_HEADS_WORK=<dir> RESULTS_MANY_HEADS_EVIDENCE=<dir> \
//     bun results-many-heads.ts seed <stack.json>
//       seeds the case into the stack's server and writes <work>/manifest.json
//   ... bun results-many-heads.ts cell <id> <stack.json>
//       runs one cell against a stack the script started cold for it, into the stack's cell_dir
//   ... bun results-many-heads.ts report
//       reads every cell, runs the checker's negative controls (cell 8), writes
//       <evidence>/summary.json and summary.md, and exits 1 when a head cell failed, an oracle read
//       failed, or a negative control did not fail
//
// stack.json names the stack's URLs (dispatch_url, proxy_url, github_url, nats_url), the server's
// log (server_log), the proxy's exchanges directory (exchanges_dir) and the cell's directory
// (cell_dir, <evidence>/cells/<id>). <work>/provenance.json, which the script writes, names each
// server's commit and binary SHA-256, each client's package directory, version and integrity, and
// the runner's CPU count. The agent token and the database URL come through the environment and
// are never printed or written: the proxy redacts every credential header, and a command line is
// kept with its arguments alone. A seed or a cell whose run fails exits 2, naming the step; a
// stack.json the driver cannot read, and a report that cannot read what the run kept, throw, and
// bun exits 1.
import { randomBytes } from "node:crypto";
import { existsSync, mkdirSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { connect } from "nats";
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
import {
  atAnswerProblems,
  type CredentialRow,
  type CredentialWant,
  checkBlockOf,
  checksOfAnswer,
  credentialProblems,
  defaultAnswerProblems,
  type FailedDiscoveryRule,
  failedDiscoveryProblems,
  headReadFailedWords,
  type JsonObject,
  type JsonValue,
  jsonDiff,
  mergedOnlyFaultProblems,
  mergedOnlyHealthyProblems,
  normalizeAnswer,
  normalizeText,
  numberOf,
  objectOf,
  objectsOf,
  oncePerKeyProblems,
  parsedJson,
  passLineOf,
  passOf,
  type ReadFailedWordsRule,
  readFailedWordsProblems,
  standsOf,
  textDiff,
  textOf,
  unreadAttributionProblems,
} from "./results-many-heads-answers";
import {
  envelopeOf,
  githubSeedOf,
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
/** How often the head's delivery reconcile runs, and the settings results-many-heads.sh starts
 *  the head's server with to make it so (`head-settings`). The head answers a results read from
 *  stored answers alone and owes its reconcile each answer it misses
 *  (packages/envoy/internal/dispatch/api/results_comparison.go), so a head cell waits for passes
 *  of the reconcile (settleHead) rather than for the five minutes a deployment's pass takes to
 *  come. The baseline reads GitHub on the request, and its server gets neither setting. */
const reconcileIntervalMs = 2_000;
const headSettings = [
  `DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=${reconcileIntervalMs / 1_000}s`,
  "DISPATCH_TEST_RECONCILE_AT_START=1",
] as const;
/** The longest a head cell's settle waits: a cold read owes about six hundred reads, and the
 *  reconcile reads a hundred a pass (owedReadsPerPass, delivery/comparison_reads_owed.go). */
const settleBoundMs = 300_000;
/** The fake's routes the head's results read sends: the check-run read and the installation and
 *  token reads it needs (results_no_github_test.go). Every other request in the window of a head
 *  read is its delivery reconcile's, which the cell keeps apart from the read's own. */
const readRoutes: Readonly<Record<string, true>> = {
  access_token: true,
  check_runs: true,
  installation: true,
  installation_grant: true,
  installation_repositories: true,
  installations: true,
};
/** The fake's routes the head's delivery reconcile reads and its results read never does. The
 *  reconcile reads an owed answer again at each pass until GitHub answers it, so a fault of one of
 *  them stands on the head for the whole cell (faultsOf), as a GitHub that keeps failing that read
 *  does. */
const reconcileRoutes: Readonly<Record<string, true>> = {
  commit_pulls: true,
  compare: true,
  pull_commits: true,
};
const standingFault = 1_000_000;

const [mode, ...args] = process.argv.slice(2);
const agentToken = process.env.RESULTS_MANY_HEADS_AGENT_TOKEN ?? "";
const databaseUrl = process.env.RESULTS_MANY_HEADS_DATABASE_URL ?? "";
const workDir = process.env.RESULTS_MANY_HEADS_WORK ?? "";
const evidenceDir = process.env.RESULTS_MANY_HEADS_EVIDENCE ?? "";

function usage(): never {
  process.stderr.write(
    "usage: bun results-many-heads.ts cells | released | head-settings | seed <stack.json> | cell <id> <stack.json> | report\n" +
      "  seed, cell and report read RESULTS_MANY_HEADS_AGENT_TOKEN, RESULTS_MANY_HEADS_DATABASE_URL,\n" +
      "  RESULTS_MANY_HEADS_WORK and RESULTS_MANY_HEADS_EVIDENCE\n"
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

type ServerLabel = "base" | "head";
type Form = "full" | "brief" | "json" | "at-open" | "at-none" | "v2";
type FaultName = "5a" | "5b" | "5b2" | "5c" | "5d" | "5e" | "5f" | "5g";

/** One read of a cell: the client that makes it (a label of provenance.json's clients), its form
 *  (the `dispatch results` flags, or `v2` for `GET /api/v2/issues/{key}/checks`), and the issue. */
interface ReadSpec {
  readonly client: string;
  readonly form: Form;
  readonly issue: IssueRole;
}

/** How a cell is judged. `oracle` and `client-oracle` are the baseline reads the others are held
 *  to, which must answer for the run to judge anything; `equal` holds a head read to another
 *  cell's; `timeout` is a negative control that must fail at the client's bound; `recorded` is a
 *  base read kept beside its head cell; `fault`, `words`, `concurrent` and `credentials` are the
 *  head cells of cells 5, 5h, 6 and 7 (docs/results-many-heads.md). `words` holds the text the
 *  head's client prints beside the text the `released` client prints, each read on the cell's
 *  one stack. */
type Judge =
  | { readonly kind: "oracle" }
  | { readonly kind: "client-oracle" }
  | { readonly kind: "equal"; readonly to: string }
  | { readonly kind: "timeout" }
  | { readonly kind: "recorded" }
  | { readonly kind: "fault"; readonly fault: FaultName; readonly oracle: string }
  | { readonly kind: "words"; readonly released: string }
  | { readonly kind: "concurrent"; readonly to: string }
  | { readonly kind: "credentials"; readonly base: string };

interface Cell {
  readonly id: string;
  /** The cell's number in `docs/results-many-heads.md`: 1 to 7, 5a to 5h, or 5b2. */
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
  return cells;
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

interface Provenance {
  readonly servers: Readonly<
    Record<ServerLabel, { commit: string; sha256: string; source: string }>
  >;
  readonly clients: Readonly<
    Record<string, { dir: string; version: string; integrity: string; source: string }>
  >;
  readonly cpus: number;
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

  // The three repositories are installed before anything names one; the whole seed follows once
  // the issues' keys, which its branches and commit messages name, are known.
  await fixture(
    stack,
    "PUT",
    "/__fixture/repos",
    Object.fromEntries(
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
    )
  );
  await asPerson("POST", "/api/v1/projects", {
    key: project,
    name: "Ten heads in three repositories",
  });
  await asSession("PUT", `/api/v1/projects/${project}/default-repository`, { repo: own });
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
  const pulls = pullsOf(key, mergedOnlyKey);
  await fixture(stack, "PUT", "/__fixture/repos", githubSeedOf(pulls, "record"));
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
  note(
    `published ${announced.length} pull_request envelopes; ${pulls.length - announced.length} open pull requests are announced by none`
  );

  const repoList = repos.map((repo) => `'${repo}'`).join(", ");
  const deadline = Date.now() + 180_000;
  for (;;) {
    const stored = Number(
      await psql(databaseUrl, `select count(*) from pull_request_heads where repo in (${repoList})`)
    );
    if (stored >= announced.length) break;
    if (Date.now() >= deadline) {
      throw new Error(`${stored} of ${announced.length} head rows stored after 180 s`);
    }
    await Bun.sleep(500);
  }
  const rows = (
    await psql(
      databaseUrl,
      `select repo, number, head_sha, coalesce(issue_key, 'nobody') from pull_request_heads where repo in (${repoList})`
    )
  ).split("\n");
  for (const pull of announced) {
    const row = rows.find((line) => line.startsWith(`${pull.repo}|${pull.number}|`));
    const issue = pull.repo !== own ? "nobody" : pull.issue === "main" ? key : mergedOnlyKey;
    if (row !== `${pull.repo}|${pull.number}|${pull.head}|${issue}`) {
      throw new Error(
        `${pull.repo}#${pull.number} is stored as ${row ?? "nothing"}, want ${pull.head} credited to ${issue}`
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
  // Recording a result reads its commit's pull requests through, and the record phase's seed named
  // no pull request that no envelope announced, so neither is stored: the reads must find them.
  for (const pull of pulls.filter((each) => !each.announced)) {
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
  const manifest = manifestOf(key, mergedOnlyKey, ids);
  writeJson(join(workDir, "manifest.json"), manifest);
  writeJson(join(evidenceDir, "manifest.json"), manifest);
  writeJson(join(workDir, "github-seed.json"), manifest.github_seed);
  console.log(
    `seed: ${key} holds ${counted}, its six history checks ${manifest.cardinality.rows} results at ${manifest.cardinality.distinct_commits} commits; ${manifest.open_heads.length} open heads in ${new Set(manifest.open_heads.map((head) => head.repo)).size} repositories and ${manifest.merged} merged; ${mergedOnlyKey} has merged pull requests only as far as its envelopes tell; ${Math.round((Date.now() - started) / 1000)} s`
  );
  await nats.close();
}

// --- one read --------------------------------------------------------------------------------

/** One exchange the proxy recorded, narrowed from its file. */
interface Exchange {
  readonly n: number;
  readonly path: string;
  readonly status: number | null;
  readonly complete: boolean;
  readonly bytes: number;
  readonly ended: boolean;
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
    });
  }
  return out.sort((a, b) => a.n - b.n);
}

/** The server's access-log line for a read: its status, elapsed_ms, db_calls and bytes. */
interface AccessLine {
  readonly line: string;
  readonly status: number | null;
  readonly elapsed_ms: number | null;
  readonly db_calls: number | null;
  readonly bytes: number | null;
}

function accessLinesOf(log: string, from: number): AccessLine[] {
  if (!existsSync(log)) return [];
  const text = readFileSync(log).subarray(from).toString("utf8");
  const field = (line: string, name: string) => {
    const value = line.match(new RegExp(`\\b${name}=(\\d+)`))?.[1];
    return value === undefined ? null : Number(value);
  };
  return text
    .split("\n")
    .filter((line) => /route=\/api\/v[12]\/issues\/\{key\}\/(results|checks) /.test(line))
    .map((line) => ({
      bytes: field(line, "bytes"),
      db_calls: field(line, "db_calls"),
      elapsed_ms: field(line, "elapsed_ms"),
      line,
      status: field(line, "status"),
    }));
}

/** One answer of the results route (or the v2 checks route) a read's client got. */
interface AnswerRecord {
  readonly exchange: number;
  readonly path: string;
  readonly status: number | null;
  readonly complete: boolean;
  readonly bytes: number;
  readonly body_file: string;
}

/** What one read did, as cell.json keeps it. Its stdout and stderr are files beside it. */
interface ReadRecord {
  readonly client: { label: string; version: string; integrity: string; source: string };
  readonly form: Form;
  readonly issue: IssueRole;
  readonly command: string;
  readonly code: number;
  readonly wall_ms: number;
  readonly stdout_file: string;
  readonly stderr_file: string;
  /** Every answer of the reads this read ran with: its own, or both of two concurrent reads. */
  readonly answers: readonly AnswerRecord[];
  readonly access: readonly AccessLine[];
  readonly github: {
    readonly file: string;
    /** The requests and fetches of the read's own routes: every route on the base, and on the
     *  head the routes its results read sends (readRoutes). */
    readonly requests: number;
    readonly fetches: number;
    readonly peak_in_flight: number;
    readonly peak_commit_pulls_in_flight: number;
    readonly repeated_keys: readonly string[];
    readonly after_release: number;
    readonly gate_fired_key: string | null;
    /** On the head, the requests of the read's window its delivery reconcile sent, kept apart. */
    readonly background_requests: number;
    /** On the head, each commit-pulls key the window asked GitHub for that the reconcile was not
     *  owed when the read began: one the read itself asked for. */
    readonly stray_commit_pulls: readonly string[];
  };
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
  const key = read.issue === "main" ? manifest.issue : manifest.merged_only_issue;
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
    const key = read.issue === "main" ? manifest.issue : manifest.merged_only_issue;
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
 *  beside the reads (5(b2)'s release of the gate). On the head, `owedPulls` is each commit-pulls
 *  key its reconcile was owed as the reads began, and a request of the window is the read's own
 *  only on a route the results read sends (readRoutes). */
async function runReads(
  stack: Stack,
  manifest: Manifest,
  provenance: Provenance,
  reads: readonly ReadSpec[],
  name: string,
  during?: () => Promise<void>,
  owedPulls?: ReadonlySet<string>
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
  const peaks = objectOf(requests.peak_in_flight);
  const routes = objectOf(requests.routes);
  const repeated: string[] = [];
  let ownRequests = 0;
  let ownFetches = 0;
  let background = 0;
  for (const [route, keys] of Object.entries(routes)) {
    for (const [key, raw] of Object.entries(objectOf(keys))) {
      const counts = objectOf(raw);
      const fetches = numberOf(counts.fetches) ?? 0;
      if (owedPulls !== undefined && readRoutes[route] !== true) {
        background += numberOf(counts.requests) ?? 0;
        continue;
      }
      ownRequests += numberOf(counts.requests) ?? 0;
      ownFetches += fetches;
      if (fetches > 1) repeated.push(`${route} ${key} (${fetches} fetches)`);
    }
  }
  const stray =
    owedPulls === undefined
      ? []
      : Object.keys(objectOf(routes.commit_pulls)).filter((key) => !owedPulls.has(key));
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
    }));
  const access = accessLinesOf(stack.server_log, logFrom);
  const github = {
    after_release: objectsOf(requests.log).filter((entry) => entry.gate === "after_release").length,
    background_requests: background,
    fetches: ownFetches,
    file: githubFile,
    gate_fired_key: textOf(objectOf(objectOf(requests.gate).fired).key) || null,
    peak_commit_pulls_in_flight: numberOf(peaks.commit_pulls) ?? 0,
    peak_in_flight: numberOf(peaks["*"]) ?? 0,
    repeated_keys: repeated,
    requests: ownRequests,
    stray_commit_pulls: stray,
  };
  return runs.map((run, index) => {
    const read = reads[index] ?? mainRead("full");
    const label = reads.length === 1 ? name : `${name}-${index + 1}`;
    writeFileSync(join(stack.cell_dir, `${label}.stdout`), run.stdout);
    writeFileSync(join(stack.cell_dir, `${label}.stderr`), run.stderr);
    const client = provenance.clients[read.client];
    return {
      access,
      answers,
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
 *  them. On the head a fault of a route its delivery reconcile reads (reconcileRoutes) stands for
 *  the whole cell; a check-run fault counts as on the base, and runCell sets it again before each
 *  of the head's reads, which its settle's reads would otherwise have spent. */
function faultsOf(
  fault: FaultName | undefined,
  manifest: Manifest,
  server: ServerLabel
): Record<string, unknown>[] {
  const t = manifest.targets;
  const pulls = (key: string, status: number, count: number) => ({
    count,
    key,
    route: "commit_pulls",
    status,
  });
  const set = (): Record<string, unknown>[] => {
    switch (fault) {
      case "5a":
        return [pulls(t.unannounced_head, 502, 3)];
      case "5b":
        return [pulls(t.unannounced_head, 500, 1)];
      case "5c":
        return t.closed_history.map((key) => pulls(key, 500, 1));
      case "5d":
        return [{ count: 1, repo: manifest.own, route: "compare", status: 500 }];
      case "5e":
        return [{ count: 1, key: t.ci_head, route: "check_runs", status: 500 }];
      case "5f":
        return [
          { count: 1_000_000, key: t.unannounced_commits, route: "pull_commits", status: 500 },
        ];
      case "5g":
        return [pulls(t.merged_only_revealing, 500, 1)];
      default:
        return [];
    }
  };
  if (server === "base") return set();
  return set().map((each) =>
    typeof each.route === "string" && reconcileRoutes[each.route] === true
      ? { ...each, count: standingFault }
      : each
  );
}

/** The installation 5(b2)'s gate holds: the own repository's. */
function heldInstallation(manifest: Manifest): number {
  return manifest.installations[manifest.own] ?? 0;
}

/** The gate of 5(b2): GitHub's answer to a request past an installation's rate limit, which the
 *  first commit-pulls request under the own repository's installation gets, while every later
 *  request under that installation waits for the release. */
function rateLimitGate(manifest: Manifest): Record<string, unknown> {
  const installation = heldInstallation(manifest);
  return {
    body: {
      documentation_url:
        "https://docs.github.com/rest/using-the-rest-api/rate-limits-for-the-rest-api",
      message: `API rate limit exceeded for installation ID ${installation}.`,
    },
    headers: {
      "retry-after": "600",
      "x-ratelimit-remaining": "0",
      "x-ratelimit-reset": String(Math.floor(Date.now() / 1000) + 600),
    },
    installation,
    route: "commit_pulls",
    status: 403,
  };
}

/** Waits, bounded, for the server to record the installation's hold (`github_rate_limits`, the
 *  ledger every process reads before it sends), then releases the requests the gate holds. It
 *  answers what it saw, for the cell's notes. The order is the gate's, not a delay's. */
async function releaseOnceHeld(stack: Stack, manifest: Manifest): Promise<string> {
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
  return seen === "1"
    ? `the server recorded the hold of ${scope}, and the gate was released after it`
    : `the server recorded no hold of ${scope} within 45 s (${seen}); the gate was released anyway`;
}

// --- the head's settle -------------------------------------------------------------------------

/** One row of the head's comparison_reads_owed: a read its results read missed, which its delivery
 *  reconcile owes. */
interface OwedRow {
  readonly kind: string;
  readonly repo: string;
  readonly ref: string;
  readonly sha: string;
  readonly number: string;
}

const owedText = (row: OwedRow) =>
  [row.kind, row.repo, row.ref, row.sha, row.number === "0" ? "" : row.number]
    .filter((part) => part !== "")
    .join(" ");

async function owedRows(): Promise<OwedRow[]> {
  const rows = await psql(
    databaseUrl,
    "select kind, repo, ref, sha, number from comparison_reads_owed order by kind, repo, ref, sha, number"
  );
  return rows
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => {
      const [kind = "", repo = "", ref = "", sha = "", number = ""] = line.split("|");
      return { kind, number, ref, repo, sha };
    });
}

/** Each commit-pulls key, as the fake keys one, that the head's reconcile is owed now. */
async function owedPulls(): Promise<Set<string>> {
  return new Set(
    (await owedRows())
      .filter((row) => row.kind === "commit_pulls")
      .map((row) => `${row.repo}@${row.sha}`)
  );
}

/** Whether the cell's faults keep a read owed on the head, past every pass of its reconcile: the
 *  commit-pulls read of each commit 5(a), 5(b), 5(c) and 5(g) fail, and of pull request 404's head
 *  under 5(f), whose read may land with that pull request's attribution left incomplete or stay
 *  owed; each comparison of the own repository under 5(d); and every read of the own repository
 *  under 5(b2), whose installation the rate limit holds. */
function keptOwed(fault: FaultName | undefined, manifest: Manifest): (row: OwedRow) => boolean {
  const t = manifest.targets;
  const pulls = (keys: readonly string[]) => (row: OwedRow) =>
    row.kind === "commit_pulls" && keys.includes(`${row.repo}@${row.sha}`);
  switch (fault) {
    case "5a":
    case "5b":
    case "5f":
      return pulls([t.unannounced_head]);
    case "5c":
      return pulls(t.closed_history);
    case "5g":
      return pulls([t.merged_only_revealing]);
    case "5d":
      return (row) =>
        row.repo === manifest.own &&
        (row.kind === "commit_on_branch" || row.kind === "commit_holds");
    case "5b2":
      return (row) => row.repo === manifest.own;
    default:
      return () => false;
  }
}

/** What a head cell's settle did (settleHead), as cell.json keeps it. */
interface SettleRecord {
  readonly warm_reads: number;
  readonly wall_ms: number;
  /** The owed reads the cell's faults keep owed as the cell's reads begin. */
  readonly kept_owed: readonly string[];
  /** The fake's counts of the settle's requests, every one of them the reconcile's or a warm
   *  read's. */
  readonly github_file: string;
  readonly problems: readonly string[];
}

/** A default read of each issue straight from the head's server, past the proxy, normalized
 *  (normalizeAnswer) and joined: what the settle compares one warm read with the next by. It reads
 *  with `token`, a read-only token, which owes what a writer's read owes and stores nothing: a
 *  writer's read stores the CI results it derives at every head, which a cell's `--at` read would
 *  then list though the baseline's never derived them. */
async function warmRead(stack: Stack, manifest: Manifest, token: string): Promise<string> {
  const answers: JsonValue[] = [];
  for (const key of [manifest.issue, manifest.merged_only_issue]) {
    const answer = await callJson(stack.dispatch_url, "GET", issuePath(key, "/results"), {
      Authorization: `Bearer ${token}`,
    });
    answers.push(normalizeAnswer(answer).value);
  }
  return JSON.stringify(answers);
}

/** Brings a head cell's stack to the state its reads judge: a cold head owes its reconcile every
 *  answer the baseline's seed left unstored, so the settle reads the two issues, waits for a pass
 *  of the reconcile, and reads again, until a read owes nothing the cell's faults do not keep owed
 *  (keptOwed) and answers as the read before it. Each read of the cell is then a read of what the
 *  stored answers say, as the oracle's is a read of what GitHub said. A settle that does not end
 *  within settleBoundMs is the cell's problem, naming the reads still owed. `during` runs beside
 *  it (5(b2)'s release of the gate its reconcile's first read fires). */
async function settleHead(
  stack: Stack,
  manifest: Manifest,
  cell: Cell,
  during?: () => Promise<void>
): Promise<SettleRecord> {
  const kept = keptOwed(cell.fault, manifest);
  await fixture(stack, "PUT", "/__fixture/requests", {});
  const minted = await callJson(
    stack.dispatch_url,
    "POST",
    "/api/v1/me/agent-tokens",
    {
      Cookie: await devSignIn(stack.dispatch_url, person),
      Origin: new URL(stack.dispatch_url).origin,
    },
    { name: "results-many-heads-settle", scopes: ["read"] }
  );
  const reader = textOf(minted.token);
  const started = Date.now();
  const problems: string[] = [];
  let warm = 0;
  let owed: OwedRow[] = [];
  const settle = async () => {
    let previous = "";
    for (;;) {
      const answer = await warmRead(stack, manifest, reader);
      warm++;
      owed = await owedRows();
      const missing = owed.filter((row) => !kept(row));
      if (missing.length === 0 && answer === previous) return;
      previous = answer;
      if (Date.now() - started >= settleBoundMs) {
        problems.push(
          missing.length === 0
            ? `the head's answer still moved after ${settleBoundMs / 1_000} s of its delivery reconcile, with nothing owed that the cell's faults do not keep owed`
            : `the head's delivery reconcile still owed ${missing.length} reads the cell's faults do not fail after ${settleBoundMs / 1_000} s: ${missing.slice(0, 10).map(owedText).join("; ")}`
        );
        return;
      }
      // The reconcile ends a pass at most reconcileIntervalMs after the one before it.
      await Bun.sleep(reconcileIntervalMs + 1_000);
    }
  };
  await Promise.all([settle(), during === undefined ? Promise.resolve() : during()]);
  const requests = await fixture(stack, "GET", "/__fixture/requests");
  const githubFile = "settle.github-requests.json";
  writeJson(join(stack.cell_dir, githubFile), requests);
  return {
    github_file: githubFile,
    kept_owed: owed.filter(kept).map(owedText),
    problems,
    wall_ms: Date.now() - started,
    warm_reads: warm,
  };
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

/** What cell.json holds: the cell, the server and its build, the delay, the faults and the gate it
 *  set, the runner's CPU count, every read's record, the credential table, and the verdict. */
interface StoredCell {
  readonly id: string;
  readonly plan: string;
  readonly server: {
    readonly label: ServerLabel;
    readonly commit: string;
    readonly sha256: string;
  };
  readonly delay_ms: number;
  readonly fault: FaultName | null;
  readonly faults_set: readonly Record<string, unknown>[];
  readonly gate_set: Record<string, unknown> | null;
  readonly cpus: number;
  readonly judge: Judge;
  readonly reads: readonly ReadRecord[];
  readonly credentials: readonly CredentialRow[];
  /** A head cell's settle (settleHead), and null on the base. */
  readonly settle: SettleRecord | null;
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

// The baseline orders an issue's pull request bases, and names their learned time, by when its
// server last read each pull request: the later of GitHub's update time and the read time. The
// head orders them by GitHub's update time alone, and the read time only for a row holding none
// (delivery.HeadsAttributedTo), and names that time. Read times follow the order in which one
// server happened to read the rows, which differs between the two builds and from run to run;
// GitHub's times are the fixture's on every server. So a head read is compared with the baseline's
// with its pull request bases taken as a set, each in the place a pull request basis holds, and
// their learned times named alike, and the head's own order is held to GitHub's times
// (headBaseOrderProblems). Every other field, and the place of each branch basis, compares as is.

/** A pull request basis's key in a set of bases: its repository as the answer names it, its
 *  number and its commit. */
const basisKey = (basis: JsonObject): string =>
  `${textOf(basis.repo)}#${textOf(basis.pull_request).padStart(6, "0")}@${textOf(basis.commit)}`;

/** `entries` with the ones `basisOf` finds a pull request basis in sorted by that basis's key,
 *  each in a place such an entry held, and every other entry where it was. */
function pullBasesSorted(
  entries: JsonValue[],
  basisOf: (entry: JsonObject) => JsonObject | undefined
): JsonValue[] {
  const places: number[] = [];
  const pulls: JsonObject[] = [];
  entries.forEach((entry, index) => {
    const basis = basisOf(objectOf(entry));
    if (basis !== undefined && textOf(basis.kind) === "pull_request") {
      places.push(index);
      pulls.push(objectOf(entry));
    }
  });
  const sorted = [...pulls].sort((a, b) => {
    const left = basisKey(basisOf(a) ?? {});
    const right = basisKey(basisOf(b) ?? {});
    return left < right ? -1 : left > right ? 1 : 0;
  });
  const out = [...entries];
  places.forEach((place, index) => {
    out[place] = sorted[index] ?? null;
  });
  return out;
}

/** An answer as a head read and the baseline's are compared: each `compared_with` and each
 *  `subjects` list with its pull request bases taken as a set (pullBasesSorted), and each basis's
 *  `learned_at` named alike. */
function withBasesAsSets(value: JsonValue): JsonValue {
  if (Array.isArray(value)) return value.map(withBasesAsSets);
  if (typeof value !== "object" || value === null) return value;
  const out: JsonObject = {};
  for (const [key, field] of Object.entries(value)) {
    if (key === "learned_at" && field !== null) out[key] = "<learned>";
    else if (key === "compared_with" && Array.isArray(field))
      out[key] = pullBasesSorted(field.map(withBasesAsSets), (entry) => entry);
    else if (key === "subjects" && Array.isArray(field))
      out[key] = pullBasesSorted(field.map(withBasesAsSets), (entry) => objectOf(entry.basis));
    else out[key] = withBasesAsSets(field);
  }
  return out;
}

/** One line a client prints for a pull request basis: `- #<n> at <commit> (<learned>): …`, or
 *  with `<owner>/<repo>#<n>`, at its indent. */
const basisLine = /^(\s*)- (?:[\w.-]+\/[\w.-]+)?#\d+(?: \(merged\))? at [0-9a-f]{7,40}/;

/** One pull request basis of the one-line list an older client prints after `Compared with `:
 *  `the head of pull request #<n> at <commit> (<learned>)`, or with `<owner>/<repo>#<n>`. */
const inlineBasis = /^the head of (?:pull request |[\w.-]+\/[\w.-]+)?#\d+ at [0-9a-f]{7,40}/;

/** Printed text as a head read's and the baseline's are compared: each run of pull request basis
 *  lines at one indent in sorted order, the pull request bases of each one-line `Compared with`
 *  list sorted in the places they hold, and the learned time each names (`Dispatch read it
 *  <time>` or `GitHub updated it <time>`) named alike. */
function textWithBasesAsSets(text: string): string {
  const lines = text.split("\n").map((line) =>
    line
      .replace(/\((?:Dispatch read it|GitHub updated it)[^)]*\)/g, "(<learned>)")
      .replace(/(Compared with )(.*?)(\.(?: |$))/, (_, lead: string, list: string, end: string) => {
        const items = list.split(", ");
        const places = items.flatMap((item, index) => (inlineBasis.test(item) ? [index] : []));
        const sorted = places.map((place) => items[place] ?? "").sort();
        for (const [index, place] of places.entries()) items[place] = sorted[index] ?? "";
        return `${lead}${items.join(", ")}${end}`;
      })
  );
  const out: string[] = [];
  for (let index = 0; index < lines.length; ) {
    const indent = basisLine.exec(lines[index] ?? "")?.[1];
    if (indent === undefined) {
      out.push(lines[index] ?? "");
      index++;
      continue;
    }
    // Each basis line moves with the lines indented deeper under it (its `Pull request line:`).
    const run: string[][] = [];
    while (index < lines.length && basisLine.exec(lines[index] ?? "")?.[1] === indent) {
      const entry = [lines[index] ?? ""];
      index++;
      while (
        index < lines.length &&
        (/^(\s*)/.exec(lines[index] ?? "")?.[1]?.length ?? 0) > indent.length
      ) {
        entry.push(lines[index] ?? "");
        index++;
      }
      run.push(entry);
    }
    run.sort((a, b) => ((a[0] ?? "") < (b[0] ?? "") ? -1 : (a[0] ?? "") > (b[0] ?? "") ? 1 : 0));
    out.push(...run.flat());
  }
  return out.join("\n");
}

/** Where a head read's pull request bases leave GitHub's order: in each `compared_with` list, the
 *  pull request bases newest GitHub update first (the fixture's `updated_at`), then by number,
 *  highest first, then by repository, and each naming GitHub's time as its learned time. */
function headBaseOrderProblems(answer: JsonValue, manifest: Manifest): string[] {
  const updated = new Map<string, string>();
  for (const pull of pullsOf(manifest.issue, manifest.merged_only_issue)) {
    updated.set(`${pull.repo.toLowerCase()}#${pull.number}`, pull.updated_at);
  }
  const keyOf = (basis: JsonObject) =>
    `${(textOf(basis.repo) || own).toLowerCase()}#${textOf(basis.pull_request)}`;
  const problems: string[] = [];
  const walk = (value: JsonValue, path: string) => {
    if (Array.isArray(value)) {
      for (const [index, each] of value.entries()) walk(each, `${path}[${index}]`);
      return;
    }
    if (typeof value !== "object" || value === null) return;
    for (const [key, field] of Object.entries(value)) {
      if (key !== "compared_with" || !Array.isArray(field)) {
        walk(field, `${path}.${key}`);
        continue;
      }
      const pulls = objectsOf(field).filter((basis) => textOf(basis.kind) === "pull_request");
      const want = [...pulls].sort((a, b) => {
        const left = updated.get(keyOf(a)) ?? "";
        const right = updated.get(keyOf(b)) ?? "";
        if (left !== right) return left < right ? 1 : -1;
        const byNumber = (numberOf(b.pull_request) ?? 0) - (numberOf(a.pull_request) ?? 0);
        if (byNumber !== 0) return byNumber;
        return textOf(a.repo) < textOf(b.repo) ? -1 : textOf(a.repo) > textOf(b.repo) ? 1 : 0;
      });
      const got = pulls.map(keyOf).join(" ");
      if (got !== want.map(keyOf).join(" ")) {
        problems.push(
          `${path}.${key} lists ${got.slice(0, 200)}, want GitHub's order ${want.map(keyOf).join(" ").slice(0, 200)}`
        );
      }
      for (const basis of pulls) {
        const time = updated.get(keyOf(basis));
        const learned = objectOf(basis.learned_at);
        if (
          time !== undefined &&
          (textOf(learned.kind) !== "updated_at" ||
            Date.parse(textOf(learned.at)) !== Date.parse(time))
        ) {
          problems.push(
            `${path}.${key}: ${keyOf(basis)} names ${JSON.stringify(learned)}, want GitHub's update time ${time}`
          );
        }
      }
    }
  };
  walk(answer, "$");
  return problems.slice(0, 5);
}

/** The differences of two answers once both are normalized (normalizeAnswer), with their pull
 *  request bases as sets (withBasesAsSets), `limit` of them at most. */
function answerDiff(got: JsonValue, want: JsonValue, limit = 20): string[] {
  return jsonDiff(
    normalizeAnswer(withBasesAsSets(got)).value,
    normalizeAnswer(withBasesAsSets(want)).value,
    limit
  );
}

/** The first lines where two printed texts differ, with their pull request basis lines as sets
 *  (textWithBasesAsSets) and then normalized (normalizeText), whose ids are numbered in the order
 *  the sorted text meets them. A text that is JSON on both sides, a `--json` read's, compares as
 *  an answer does (answerDiff). */
function printedDiff(got: string, want: string): string[] {
  try {
    return answerDiff(parsedJson(got), parsedJson(want));
  } catch {
    return textDiff(
      normalizeText(textWithBasesAsSets(got)).value,
      normalizeText(textWithBasesAsSets(want)).value
    );
  }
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
    const diff = printedDiff(read.stdout, want.stdout);
    if (diff.length > 0)
      problems.push(`the printed text differs from ${wantId}'s: ${diff.slice(0, 2).join("; ")}`);
    lines.push(...diff.map((line) => `text ${line}`));
  }
  if (lines.length > 0) writeFileSync(file, `${lines.join("\n")}\n`);
  return problems;
}

/** The GitHub counts of one head read's own routes (readRoutes), by route and key, from its
 *  github-requests file: the window's other requests are its delivery reconcile's. */
function routesOf(cellDir: string, record: ReadRecord): JsonObject {
  const routes = objectOf(
    objectOf(parsedJson(readFileSync(join(cellDir, record.github.file), "utf8"))).routes
  );
  return Object.fromEntries(Object.entries(routes).filter(([route]) => readRoutes[route] === true));
}

/** What every head read held to a bound shares: exit 0 inside the client's bound, a complete
 *  answer, no commit's pull requests asked of GitHub but by the reconcile it owed them to, and,
 *  where `once` holds, no key fetched twice. */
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
  const stray = read.record.github.stray_commit_pulls;
  if (stray.length > 0) {
    problems.push(
      `the read asked GitHub for the pull requests of ${stray.length} commits its reconcile was not owed: ${stray.slice(0, 5).join(", ")}`
    );
  }
  if (once) problems.push(...oncePerKeyProblems(routes));
  return problems;
}

const commitOf = (key: string) => key.slice(key.indexOf("@") + 1);

/** The commits of 5(b2)'s answer whose discovery failed: the one the gate answered, and each of
 *  the own repository whose results the manifest places at no basis (or at the unannounced head)
 *  and whose commit-pulls the fake was never asked for, since the hold refused it unsent. `routes`
 *  are the counts of the head's settle, where its reconcile made every such read. */
function heldCommits(routes: JsonObject, record: ReadRecord, manifest: Manifest): Set<string> {
  const asked = objectOf(routes.commit_pulls);
  const commits = new Set<string>();
  if (record.github.gate_fired_key !== null) commits.add(commitOf(record.github.gate_fired_key));
  const unannounced = commitOf(manifest.targets.unannounced_head);
  for (const result of manifest.recorded) {
    if (result.issue !== "main" || result.repo !== manifest.own) continue;
    const discovered = result.stands === "other_commit" || result.commit === unannounced;
    if (discovered && asked[`${manifest.own}@${result.commit}`] === undefined) {
      commits.add(result.commit);
    }
  }
  return commits;
}

/** What failedDiscoveryProblems holds a head read of a commit-pulls fault to: the commits whose
 *  discovery failed, the repositories those discoveries are of, the own repository, the repository
 *  of each recorded result of a linked repository, and what else the fault may move. 5(a), 5(b)
 *  and 5(c) fail the commits their faults name, each of the own repository, and move nothing but
 *  what a failed discovery of the own repository moves: each `before_merge` check, and each own
 *  result of a branch check with its pass (failedDiscoveryProblems). 5(b2) fails the commits its
 *  gate's hold refused (`held`, heldCommits), in each repository the fake serves under the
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
      : fault === "5a" || fault === "5b"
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
 *  undelayed baseline's healthy answer, `base` the baseline's answer under the same fault, and
 *  `settleRoutes` the counts of the cell's settle, where the head's delivery reconcile made every
 *  read of a commit's pull requests the cell's faults fail. */
function faultProblems(
  fault: FaultName,
  read: LoadedRead,
  firstRead: LoadedRead,
  settleRoutes: JsonObject,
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
  if (oracle === undefined) return [];
  if (fault === "5b2") {
    const problems: string[] = [];
    if (read.record.github.gate_fired_key === null) {
      problems.push(
        "the gate never fired: no commit-pulls request was made under the own installation"
      );
    }
    if (read.record.github.after_release > 0) {
      problems.push(
        `${read.record.github.after_release} requests under the held installation were sent after its hold was recorded`
      );
    }
    const held = heldCommits(settleRoutes, read.record, manifest);
    return problems.concat(
      failedDiscoveryProblems(answer, oracle, failedDiscoveryRuleOf(fault, manifest, held))
    );
  }
  const keys = fault === "5c" ? t.closed_history : [t.unannounced_head];
  const problems = failedDiscoveryProblems(answer, oracle, failedDiscoveryRuleOf(fault, manifest));
  // The reconcile reads a key again at each pass, so its requests count passes, not one read:
  // at least one fetch's tries (three for a 502, one for a 500), each answered by the fault.
  const want = fault === "5a" ? 3 : 1;
  const status = fault === "5a" ? "502" : "500";
  const asked = objectOf(settleRoutes.commit_pulls);
  for (const key of keys) {
    const counts = objectOf(asked[key]);
    const requests = numberOf(counts.requests) ?? 0;
    const statuses = Object.keys(objectOf(counts.statuses));
    if (requests < want || statuses.some((each) => each !== status)) {
      problems.push(
        `commit_pulls ${key}: the head's reconcile sent ${requests} requests, answered ${statuses.join(", ") || "never"}; want at least ${want}, each answered ${status}`
      );
    }
  }
  return problems;
}

/** Judges one cell from what it kept, and answers its problems and notes. */
function judge(
  cell: Cell,
  dir: string,
  reads: readonly ReadRecord[],
  rows: readonly CredentialRow[],
  settle: SettleRecord | null,
  manifest: Manifest
): { problems: string[]; notes: string[] } {
  const problems: string[] = [...(settle?.problems ?? [])];
  const notes: string[] = [];
  const loaded = reads.map((record) => loadRead(dir, record));
  const first = loaded[0];
  const spec = cell.reads[0] ?? mainRead("full");
  const j = cell.judge;
  const settleRoutes =
    settle === null
      ? {}
      : objectOf(objectOf(parsedJson(readFileSync(join(dir, settle.github_file), "utf8"))).routes);
  if (settle !== null) {
    notes.push(
      `settle: ${settle.warm_reads} warm reads in ${settle.wall_ms} ms; owed reads the faults keep: ${settle.kept_owed.length === 0 ? "none" : settle.kept_owed.join("; ")}`
    );
  }
  for (const read of loaded) {
    const answers = read.record.answers
      .map(
        (each) =>
          `${each.status ?? "no status"} ${each.complete ? "complete" : "cut"} ${each.bytes} B`
      )
      .join(", ");
    notes.push(
      `${read.record.command}: exit ${read.record.code} in ${read.record.wall_ms} ms; answer ${answers || "none"}; GitHub ${read.record.github.requests} requests, ${read.record.github.fetches} fetches, peak ${read.record.github.peak_in_flight} in flight${settle === null ? "" : `, and ${read.record.github.background_requests} requests of the head's delivery reconcile kept apart`}`
    );
    for (const line of read.record.access) {
      notes.push(
        `access: status=${line.status} elapsed_ms=${line.elapsed_ms} db_calls=${line.db_calls} bytes=${line.bytes}`
      );
    }
    const answer = answerOf(read);
    if (answer !== undefined && read.record.form !== "v2") {
      const passes = checksOfAnswer(answer).map(
        (check) => `${textOf(check.block_id)}=${passOf(check)}`
      );
      notes.push(`passes: ${passes.slice(0, 13).join(" ")}${passes.length > 13 ? " …" : ""}`);
    }
    if (answer !== undefined && settle !== null) {
      problems.push(...headBaseOrderProblems(answer, manifest));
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
      writeJson(join(dir, "answer.normalized.json"), normalizeAnswer(answer));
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
      const base =
        baseRecord === undefined ? undefined : answerOf(loadRead(cellDirOf(baseId), baseRecord));
      problems.push(...boundProblems(read, routes, true));
      problems.push(
        ...faultProblems(j.fault, read, first ?? read, settleRoutes, oracle, base, manifest)
      );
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
        const diff = printedDiff(read.stdout, want.stdout);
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
  }
  if (cell.delayMs > 0) {
    notes.push(
      `control delay: ${cell.delayMs} ms added by the fake GitHub to each commit-pulls request, a stated control and not a GitHub latency`
    );
  }
  return { notes, problems };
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
  await nats.close();
  await Bun.sleep(1_000);
  const head = cell.server === "head";
  const faults = faultsOf(cell.fault, manifest, cell.server);
  await fixture(stack, "PUT", "/__fixture/faults", faults);
  const gate = cell.fault === "5b2" ? rateLimitGate(manifest) : null;
  const server = provenance.servers[cell.server];
  console.log(
    `== ${id}: plan cell ${cell.plan}, the ${cell.server} server ${server.commit.slice(0, 12)}, ${cell.delayMs > 0 ? `a control delay of ${cell.delayMs} ms on each commit-pulls request` : "no delay"}${cell.fault === undefined ? "" : `, fault ${cell.fault}`}`
  );
  const notes: string[] = [];
  let settled: SettleRecord | null = null;
  if (head) {
    // The head's gate fires on its reconcile's first commit-pulls read under the held
    // installation, which the settle's first read owes, so it is set once, before the settle.
    if (gate !== null) await fixture(stack, "PUT", "/__fixture/gate", gate);
    settled = await settleHead(
      stack,
      manifest,
      cell,
      gate === null
        ? undefined
        : async () => {
            notes.push(await releaseOnceHeld(stack, manifest));
          }
    );
  } else if (cell.reads.some((read) => read.form === "at-open" || read.form === "at-none")) {
    // A read at one commit discovers no pull request, so a baseline that never read the issue
    // knows only the announced heads, where the head's settle has taught the head every head
    // (the unannounced pull request 404 included) and so the CI results at it. One default read first teaches
    // the baseline what its own default read learns, as the head's settle teaches the head.
    await warmRead(stack, manifest, agentToken);
  }
  // The delay is the reads' control, so the head's settle runs without it.
  await fixture(
    stack,
    "PUT",
    "/__fixture/delays",
    cell.delayMs > 0 ? { commit_pulls: cell.delayMs } : {}
  );
  const reads: ReadRecord[] = [];
  let rows: CredentialRow[] = [];
  if (cell.credentials === true) {
    rows = await credentialRows(stack, manifest);
  } else if (cell.concurrent === true) {
    const owed = head ? await owedPulls() : undefined;
    reads.push(
      ...(await runReads(stack, manifest, provenance, cell.reads, "read", undefined, owed))
    );
  } else {
    for (const [index, read] of cell.reads.entries()) {
      // The head's settle reads check runs too, and spends a fault of them that each read must meet.
      if (head || (index > 0 && cell.faultsEachRead === true)) {
        await fixture(stack, "PUT", "/__fixture/faults", faults);
      }
      let during: (() => Promise<void>) | undefined;
      if (gate !== null && !head) {
        await fixture(stack, "PUT", "/__fixture/gate", gate);
        during = async () => {
          notes.push(await releaseOnceHeld(stack, manifest));
        };
      }
      const name = cell.reads.length === 1 ? "read" : `read-${index + 1}`;
      const owed = head ? await owedPulls() : undefined;
      reads.push(...(await runReads(stack, manifest, provenance, [read], name, during, owed)));
    }
  }
  const verdict = judge(cell, stack.cell_dir, reads, rows, settled, manifest);
  const stored: StoredCell = {
    cpus: provenance.cpus,
    credentials: rows,
    delay_ms: cell.delayMs,
    fault: cell.fault ?? null,
    faults_set: faults,
    gate_set: gate,
    id,
    judge: cell.judge,
    notes: [...notes, ...verdict.notes],
    ok: verdict.problems.length === 0,
    plan: cell.plan,
    problems: verdict.problems,
    reads,
    server: { commit: server.commit, label: cell.server, sha256: server.sha256 },
    settle: settled,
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
 *  fault it plants (`names`), not for another the planting left behind. */
function negativeControls(manifest: Manifest): NegativeControl[] {
  const out: NegativeControl[] = [];
  const answerOfCell = (id: string) => {
    const read = firstReadOf(id);
    return read === undefined ? undefined : answerOf(read);
  };
  const plant = (
    name: string,
    planted: JsonValue | undefined,
    check: (value: JsonValue) => string[],
    names: (problem: string) => boolean
  ) => {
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
      // The pass alone moves: its subjects, roles and everything else stay as the oracle read them.
      const { reason: _reason, ...pass } = objectOf(check.pass_stands);
      check.pass_stands = { ...pass, answer: "yes" };
      for (const result of objectsOf(check.results)) result.commit_stands = { answer: "at_basis" };
    }
  }
  plant(
    "an answer whose stale pass reads yes",
    stalePass,
    (value) => defaultAnswerProblems(value, manifest),
    (problem) => problem.startsWith("c-left-behind: a pass stands yes")
  );
  plant(
    "the --at answer in place of the default answer",
    answerOfCell("c1-at-open"),
    (value) => defaultAnswerProblems(value, manifest),
    (problem) => / bases, want \d+$/.test(problem)
  );
  plant(
    "the baseline's answer, ordered by its server's read times, held to GitHub's order",
    oracle,
    (value) => headBaseOrderProblems(value, manifest),
    (problem) => problem.includes("want GitHub's order")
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
  let bareTally: JsonValue | undefined;
  if (headRead !== undefined && headAnswer !== undefined && releasedRead !== undefined) {
    const block = checkBlockOf(headRead.stdout, wordsRule.check);
    const planted = block.replace(
      headReadFailedWords,
      (_words: string, yes: string, heads: string) =>
        `A pass stands: not known, as ${yes} of ${heads} heads read yes.`
    );
    if (planted !== block) {
      bareTally = headRead.stdout.replace(block, () => planted);
    }
  }
  plant(
    "c5h-head's head text with h-selectors' words replaced by the released tally line",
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
  return out;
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
  for (const cell of cellsOf()) {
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
    if (kind === "timeout") verdict = stored.ok ? "failed, as the control must" : "DID NOT FAIL";
    if (!stored.ok) failures.push(`${cell.id}: ${stored.problems.slice(0, 3).join("; ")}`);
    const github = stored.reads.map(
      (read) => `${read.github.requests} / ${read.github.fetches} / ${read.github.peak_in_flight}`
    );
    rows.push({
      access: stored.reads.flatMap((read) => read.access.map((line) => line.line)),
      clients: stored.reads.map((read) => `${read.client.label} ${read.client.version}`),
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
  const controls = negativeControls(manifest);
  for (const control of controls) {
    if (!control.rejected) failures.push(`cell 8: the checker did not reject ${control.name}`);
  }
  writeJson(join(evidenceDir, "summary.json"), {
    cells: rows,
    control_delay_ms: controlDelayMs,
    cpus: provenance.cpus,
    failures,
    negative_controls: controls,
    provenance,
  });
  const lines = [
    "# results-many-heads.sh",
    "",
    `The runner had ${provenance.cpus} CPUs.`,
    `The base is ${provenance.servers.base.commit} (envoy-dispatch ${provenance.servers.base.sha256}).`,
    `The head is ${provenance.servers.head.commit} (envoy-dispatch ${provenance.servers.head.sha256}).`,
    ...Object.entries(provenance.clients).map(
      ([label, client]) =>
        `The client ${label} is ${client.version} (${client.integrity}, ${client.source}).`
    ),
    `The ${controlDelayMs} ms delay on each commit-pulls request of cells 3, 4 and 6 is a stated control, not a GitHub latency.`,
    "",
    ...table,
    "",
    "## The checker's negative controls (cell 8)",
    "",
    ...controls.map(
      (control) =>
        `- ${control.name}: ${control.rejected ? `rejected (${control.problems[0] ?? ""})` : "NOT REJECTED"}`
    ),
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
  for (const cell of cellsOf()) console.log(`${cell.id} ${cell.server}`);
  process.exit(0);
}
if (mode === "released") {
  for (const label of [...releasedClients, wordsClient]) console.log(label);
  process.exit(0);
}
if (mode === "head-settings") {
  for (const setting of headSettings) console.log(setting);
  process.exit(0);
}
if (mode !== "seed" && mode !== "cell" && mode !== "report") usage();
requireEnvironment();
if (mode === "report") process.exit(report());
const [first, second] = args;
if (first === undefined || (mode === "cell" && second === undefined)) usage();
if (mode === "seed") {
  await seed(readOwn<Stack>(first)).catch((error: unknown) => stopped("the seed", error));
} else {
  await runCell(first, readOwn<Stack>(second ?? "")).catch((error: unknown) =>
    stopped(`cell ${first}`, error)
  );
}
