import { createHash, createHmac, randomBytes } from "node:crypto";
import { existsSync, mkdirSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { withDatabase } from "@legion/dispatch-e2e/pg-url";
import { jetstreamManager } from "@nats-io/jetstream";
import type { NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { dispatchRequestLine, requestNumber } from "./lib/dispatch-request-line";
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
  reportCase,
  runDispatchCommand,
} from "./lib/dispatch-results-rig";
import {
  atAnswerProblems,
  type ConsumedResponse,
  type CredentialRow,
  type CredentialWant,
  checkBlockOf,
  checksBasedAt,
  checksOfAnswer,
  consumedResponseOf,
  credentialProblems,
  defaultAnswerProblems,
  diffSummary,
  type FailedDiscoveryRule,
  failedDiscoveryProblems,
  headReadFailedWords,
  type JsonObject,
  type JsonValue,
  jsonDiff,
  type KnownAdditions,
  logicalReadProblems,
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
  type SelectedResponse,
  standsOf,
  textDiff,
  textOf,
  unreadAttributionProblems,
  withoutKnownAdditions,
} from "./results-many-heads-answers";
import {
  checkRunLink,
  ciDeliveriesOf,
  envelopeOf,
  githubSeedOf,
  type HistoryPull,
  type HistoryRole,
  historyAuthor,
  historyCheck,
  historyPullOf,
  historyRepoPatchOf,
  historyResultOf,
  historyRoles,
  historyVerificationOf,
  historyWebhookOf,
  type IssueRole,
  installations,
  type Manifest,
  manifestOf,
  own,
  project,
  pullsOf,
  repos,
  repositoryId,
  resultsOf,
  verificationOf,
} from "./results-many-heads-fixture";

const session = "results-many-heads-e2e";
const person = "alice";
const controlDelayMs = 130;
const clientBoundMs = 60_000;
const releasedClients = ["latest", "21.93.0", "21.56.0"] as const;
const wordsClient = "21.104.0";

const [mode, ...args] = process.argv.slice(2);
const agentToken = process.env.RESULTS_MANY_HEADS_AGENT_TOKEN ?? "";
const serverUrl = process.env.RESULTS_MANY_HEADS_DATABASE_URL ?? "";
const database = process.env.RESULTS_MANY_HEADS_DATABASE ?? "";
const databaseUrl = serverUrl === "" || database === "" ? "" : withDatabase(serverUrl, database);
const workDir = process.env.RESULTS_MANY_HEADS_WORK ?? "";
const evidenceDir = process.env.RESULTS_MANY_HEADS_EVIDENCE ?? "";
const webhookSecret = process.env.RESULTS_MANY_HEADS_WEBHOOK_SECRET ?? "";

function usage(): never {
  process.stderr.write(
    "usage: bun results-many-heads.ts cells | released | seed <stack.json> | prepare <id> | cell <id> <stack.json> [reconciled] | report\n" +
      "  seed, prepare, cell and report read RESULTS_MANY_HEADS_AGENT_TOKEN, RESULTS_MANY_HEADS_DATABASE_URL,\n" +
      "  RESULTS_MANY_HEADS_DATABASE,\n" +
      "  RESULTS_MANY_HEADS_WORK, RESULTS_MANY_HEADS_EVIDENCE and RESULTS_MANY_HEADS_WEBHOOK_SECRET\n"
  );
  process.exit(2);
}

function stopped(step: string, error: unknown): never {
  process.stderr.write(
    `${step} failed: ${error instanceof Error ? error.message : String(error)}\n`
  );
  process.exit(2);
}

function readOwn<T>(path: string): T {
  return JSON.parse(readFileSync(path, "utf8")) as T;
}

function writeJson(path: string, value: unknown): void {
  writeFileSync(path, `${JSON.stringify(value, null, 2)}\n`);
}

type ServerLabel = "base" | "head";
type Form = "full" | "brief" | "json" | "at-open" | "at-none" | "v2";
type FaultName = "5a" | "5b" | "5b2" | "5c" | "5d" | "5e" | "5f" | "5g";

interface ReadSpec {
  readonly client: string;
  readonly form: Form;
  readonly issue: IssueRole | { readonly key: string };
}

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
  | { readonly kind: "whole-history" };

interface Cell {
  readonly id: string;
  readonly plan: string;
  readonly server: ServerLabel;
  readonly delayMs: number;
  readonly fault?: FaultName;
  readonly faultsEachRead?: boolean;
  readonly reads: readonly ReadSpec[];
  readonly concurrent?: boolean;
  readonly credentials?: boolean;
  readonly reconcile?: boolean;
  readonly judge: Judge;
}

const mainRead = (form: Form, client = "head"): ReadSpec => ({ client, form, issue: "main" });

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
  for (const form of ["full", "brief"] as const) {
    cells.push({
      delayMs: controlDelayMs,
      id: `c3-base-${form}`,
      judge: { kind: "timeout" },
      plan: "3",
      reads: [mainRead(form, "21.93.0")],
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
  cells.push({
    delayMs: 0,
    id: "c9-whole-history",
    judge: { kind: "whole-history" },
    plan: "9",
    reads: [],
    reconcile: true,
    server: "head",
  });
  return cells;
}

interface Stack {
  readonly dispatch_url: string;
  readonly proxy_url: string;
  readonly github_url: string;
  readonly nats_url: string;
  readonly listener_url: string;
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
    RESULTS_MANY_HEADS_DATABASE: database,
    RESULTS_MANY_HEADS_DATABASE_URL: serverUrl,
    RESULTS_MANY_HEADS_EVIDENCE: evidenceDir,
    RESULTS_MANY_HEADS_WEBHOOK_SECRET: webhookSecret,
    RESULTS_MANY_HEADS_WORK: workDir,
  }).filter(([, value]) => value === "");
  if (missing.length > 0) {
    process.stderr.write(`${missing.map(([name]) => name).join(", ")} unset\n`);
    usage();
  }
}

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

async function awaitFact(what: string, ms: number, read: () => Promise<string>): Promise<void> {
  const deadline = Date.now() + ms;
  for (;;) {
    const reason = await read();
    if (reason === "") return;
    if (Date.now() >= deadline) throw new Error(`${what} within ${ms / 1000} s: ${reason}`);
    await Bun.sleep(250);
  }
}

async function postToListener(
  stack: Stack,
  event: string,
  delivery: string,
  body: unknown
): Promise<void> {
  const bytes = JSON.stringify(body);
  const response = await fetch(new URL("/webhook/github", stack.listener_url), {
    body: bytes,
    headers: {
      "Content-Type": "application/json",
      "X-GitHub-Delivery": delivery,
      "X-GitHub-Event": event,
      "X-Hub-Signature-256": `sha256=${createHmac("sha256", webhookSecret).update(bytes).digest("hex")}`,
    },
    method: "POST",
  });
  const text = await response.text();
  if (!response.ok) {
    throw new Error(
      `the listener answered the ${event} delivery ${delivery} ${response.status}: ${text.slice(0, 300)}`
    );
  }
}

const ciLaneActivatedAt = "2000-01-01T00:00:00Z";

async function feedCIRecord(stack: Stack, manifest: Manifest): Promise<string> {
  if (stack.listener_url === "") throw new Error("a head stack runs no listener");
  await awaitFact("the CI intake to record its position dispatch-ci-copies", 60_000, async () =>
    (await psql(
      databaseUrl,
      "select count(*) from ci_event_positions where durable = 'dispatch-ci-copies'"
    )) === "0"
      ? "ci_event_positions holds no such row"
      : ""
  );
  await psql(
    databaseUrl,
    `insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
     values (1, 'activate', 'results-many-heads-long-ago', 'results-many-heads', '${ciLaneActivatedAt}', 0, 0,
       'lane-control:1:results-many-heads-long-ago', '{}')`
  );
  const posted: string[] = [];
  for (const run of manifest.ci_runs) {
    for (const { body, event } of ciDeliveriesOf(run)) {
      const delivery = `results-many-heads-${event}-${run.id}-${randomBytes(4).toString("hex")}`;
      await postToListener(stack, event, delivery, body);
      posted.push(delivery);
    }
  }
  const ids = posted.map((delivery) => `'${delivery}'`).join(", ");
  await awaitFact(
    `Dispatch's CI intake to apply the ${posted.length} deliveries`,
    60_000,
    async () => {
      const [applied = "", parked = ""] = (
        await psql(
          databaseUrl,
          `select (select count(distinct a.delivery_id) from applied_deliveries a
                   where a.delivery_id in (${ids}) and a.effect like 'ci\\_%'
                     and not exists (select 1 from ci_event_held h
                                     where h.delivery_id = a.delivery_id and h.effect = a.effect))
            || '|' || (select count(*) from ci_event_parked p where p.delivery in (${ids}))`
        )
      ).split("|");
      if (parked !== "0")
        throw new Error(
          `Dispatch's CI intake parked ${parked} of the deliveries; see ci_event_parked`
        );
      return applied === String(posted.length) ? "" : `${applied} of ${posted.length} applied`;
    }
  );
  if (
    (await psql(
      databaseUrl,
      `update ci_lane_controls set serving = true, backfill_completed_at = clock_timestamp()
       where generation = 1 and op = 'activate'
         and generation = (select max(generation) from ci_lane_controls)
       returning generation`
    )) !== "1"
  ) {
    throw new Error("could not select event serving for the head cell's activation");
  }
  await psql(databaseUrl, `select pg_notify('dispatch_ci_serving', '')`);
  return `fed Dispatch's CI record ${manifest.ci_runs.length} whole heads through the listener (${posted.length} deliveries)`;
}

function callersOf(base: string, cookie: string) {
  const origin = new URL(base).origin;
  return {
    asPerson: (method: string, path: string, body?: Json) =>
      callJson(base, method, path, { Cookie: cookie, Origin: origin }, body),
    asSession: (method: string, path: string, body?: Json) =>
      callJson(
        base,
        method,
        path,
        { Authorization: `Bearer ${agentToken}` },
        body === undefined ? undefined : { ...body, actor: { id: session, kind: "session" } }
      ),
  };
}

async function seed(stack: Stack): Promise<void> {
  const started = Date.now();
  const base = stack.dispatch_url;
  const nats = await connect({ name: "results-many-heads-seed", servers: stack.nats_url });
  const { asPerson, asSession } = callersOf(base, await devSignIn(base, person));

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
          database_id: repositoryId(repo),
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
  await asPerson("PUT", `/api/v1/projects/${project}/default-repository`, { repo: own });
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

interface Exchange {
  readonly logical_read: string | null;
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
      continue;
    }
    out.push({
      bytes: numberOf(record.bytes) ?? 0,
      complete: record.complete === true,
      ended: numberOf(record.t_end) !== null,
      logical_read: textOf(record.logical_read) || null,
      n: numberOf(record.n) ?? 0,
      path: textOf(record.path),
      status: numberOf(record.status),
    });
  }
  return out.sort((a, b) => a.n - b.n);
}

interface AccessLine {
  readonly line: string;
  readonly exchange: number | null;
  readonly status: number | null;
  readonly elapsed_ms: number | null;
  readonly db_calls: number | null;
  readonly bytes: number | null;
}

function accessLinesOf(log: string, from: number): AccessLine[] {
  if (!existsSync(log)) return [];
  const text = readFileSync(log).subarray(from).toString("utf8");
  const results = /^\/api\/v[12]\/issues\/\{key\}\/(results|checks)$/;
  return text.split("\n").flatMap((line): AccessLine[] => {
    const request = dispatchRequestLine(line);
    if (typeof request?.route !== "string" || !results.test(request.route)) return [];
    return [
      {
        bytes: requestNumber(request.bytes) ?? null,
        db_calls: requestNumber(request.db_calls) ?? null,
        exchange:
          Number(
            /(?:^| )results-exchange\/(\d+)(?: |$)/.exec(String(request.user_agent ?? ""))?.[1]
          ) || null,
        elapsed_ms: requestNumber(request.elapsed_ms) ?? null,
        line,
        status: requestNumber(request.status) ?? null,
      },
    ];
  });
}

interface AnswerRecord {
  readonly exchange: number;
  readonly logical_read: string | null;
  readonly path: string;
  readonly status: number | null;
  readonly complete: boolean;
  readonly bytes: number;
  readonly body_file: string;
}

interface ReadRecord {
  readonly logical_read?: string;
  readonly consumed?: readonly ConsumedResponse[];
  readonly consumed_file?: string;
  readonly uncorrelated?: {
    readonly answers: readonly AnswerRecord[];
    readonly access: readonly AccessLine[];
  };
  readonly client: { label: string; version: string; integrity: string; source: string };
  readonly form: Form;
  readonly issue: ReadSpec["issue"];
  readonly command: string;
  readonly code: number;
  readonly wall_ms: number;
  readonly stdout_file: string;
  readonly stderr_file: string;
  readonly answers: readonly AnswerRecord[];
  readonly access: readonly AccessLine[];
  readonly github: {
    readonly file: string;
    readonly requests: number;
    readonly fetches: number;
    readonly peak_in_flight: number;
    readonly peak_commit_pulls_in_flight: number;
    readonly repeated_keys: readonly string[];
    readonly after_release: number;
    readonly gate_fired_key: string | null;
  };
}

interface LoadedRead {
  readonly record: ReadRecord;
  readonly stdout: string;
  readonly stderr: string;
  readonly selected: SelectedResponse;
}

function answerOf(read: LoadedRead): JsonValue | undefined {
  return read.selected.answer;
}

function loadRead(cellDir: string, record: ReadRecord): LoadedRead {
  const bodies = new Map<number, string>();
  for (const answer of record.answers) {
    if (!answer.complete || answer.status !== 200) continue;
    try {
      bodies.set(answer.exchange, readFileSync(join(cellDir, answer.body_file), "utf8"));
    } catch {
      continue;
    }
  }
  const stdout = readFileSync(join(cellDir, record.stdout_file), "utf8");
  return {
    record,
    selected: consumedResponseOf(record, bodies, stdout),
    stderr: readFileSync(join(cellDir, record.stderr_file), "utf8"),
    stdout,
  };
}

function keyOf(read: ReadSpec, manifest: Manifest): string {
  if (typeof read.issue === "object") return read.issue.key;
  return read.issue === "main" ? manifest.issue : manifest.merged_only_issue;
}

function argvOf(read: ReadSpec, manifest: Manifest): string[] {
  const key = keyOf(read, manifest);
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

async function runOne(
  stack: Stack,
  manifest: Manifest,
  provenance: Provenance,
  read: ReadSpec,
  logicalRead: string,
  consumedFile: string
): Promise<
  DispatchRun & { readonly command: string; readonly consumed: readonly ConsumedResponse[] }
> {
  if (read.form === "v2") {
    const key = keyOf(read, manifest);
    const path = `/api/v2/issues/${encodeURIComponent(key)}/checks`;
    const started = performance.now();
    const response = await fetch(new URL(path, stack.proxy_url), {
      headers: { Authorization: `Bearer ${agentToken}`, "x-results-logical-read": logicalRead },
    });
    const body = await response.text();
    const consumed: ConsumedResponse[] = [
      {
        bytes: Buffer.byteLength(body),
        exchange: Number(response.headers.get("x-results-exchange")),
        logical_read: logicalRead,
        sha256: createHash("sha256").update(body).digest("hex"),
        status: response.status,
      },
    ];
    writeFileSync(consumedFile, `${JSON.stringify(consumed[0])}\n`);
    return {
      code: response.ok ? 0 : 1,
      command: `GET ${path} with the shared agent token`,
      consumed,
      stderr: response.ok ? "" : `${response.status} ${body.slice(0, 2000)}`,
      stdout: `${response.status} ${body.length} bytes\n`,
      wallMs: Math.round(performance.now() - started),
    };
  }
  const client = provenance.clients[read.client];
  if (client === undefined) throw new Error(`provenance.json names no client ${read.client}`);
  const argv = argvOf(read, manifest);
  const run = await runDispatchCommand([join(client.dir, "bin", "dispatch")], argv, {
    env: {
      BUN_OPTIONS: `--preload=${join(import.meta.dir, "lib", "results-many-heads-consumed.ts")}`,
      RESULTS_MANY_HEADS_CONSUMED_FILE: consumedFile,
      RESULTS_MANY_HEADS_LOGICAL_READ: logicalRead,
    },
    killAfterMs: 3 * clientBoundMs,
    session,
    token: agentToken,
    url: stack.proxy_url,
  });
  const consumed = existsSync(consumedFile)
    ? readFileSync(consumedFile, "utf8")
        .split("\n")
        .filter((line) => line !== "")
        .map((line) => JSON.parse(line) as ConsumedResponse)
    : [];
  return { ...run, command: `dispatch ${argv.join(" ")}`, consumed };
}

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
  const invocations = reads.map((read, index) => {
    const label = reads.length === 1 ? name : `${name}-${index + 1}`;
    return { label, logicalRead: randomBytes(12).toString("hex"), read };
  });
  const [runs] = await Promise.all([
    Promise.all(
      invocations.map(({ label, logicalRead, read }) =>
        runOne(
          stack,
          manifest,
          provenance,
          read,
          logicalRead,
          join(stack.cell_dir, `${label}.consumed.jsonl`)
        )
      )
    ),
    during === undefined ? Promise.resolve() : during(),
  ]);
  const settle = Date.now() + 30_000;
  const open = () => {
    const exchanges = exchangesOf(stack.exchanges_dir).filter((each) => each.n >= firstExchange);
    const access = accessLinesOf(stack.server_log, logFrom);
    return exchanges.some(
      (each) =>
        !each.ended ||
        (/^\/api\/v[12]\/issues\/[^/]+\/(results|checks)(\?|$)/.test(each.path) &&
          !access.some((line) => line.exchange === each.n))
    );
  };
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
      logical_read: each.logical_read,
      path: each.path,
      status: each.status,
    }));
  const access = accessLinesOf(stack.server_log, logFrom);
  const github = {
    after_release: objectsOf(requests.log).filter((entry) => entry.gate === "after_release").length,
    fetches: numberOf(totals.fetches) ?? 0,
    file: githubFile,
    gate_fired_key: textOf(objectOf(objectOf(requests.gate).fired).key) || null,
    peak_commit_pulls_in_flight: numberOf(peaks.commit_pulls) ?? 0,
    peak_in_flight: numberOf(peaks["*"]) ?? 0,
    repeated_keys: repeated,
    requests: numberOf(totals.requests) ?? 0,
  };
  const belongs = new Set(invocations.map((each) => each.logicalRead));
  const uncorrelated = {
    access: access.filter(
      (line) =>
        !answers.some(
          (answer) =>
            answer.exchange === line.exchange && belongs.has(answer.logical_read ?? "")
        )
    ),
    answers: answers.filter((answer) => !belongs.has(answer.logical_read ?? "")),
  };
  return runs.map((run, index) => {
    const invocation = invocations[index];
    if (invocation === undefined) throw new Error(`no invocation for read ${index + 1}`);
    const { label, logicalRead, read } = invocation;
    const ownAnswers = answers.filter((answer) => answer.logical_read === logicalRead);
    const ownExchanges = new Set(ownAnswers.map((answer) => answer.exchange));
    writeFileSync(join(stack.cell_dir, `${label}.stdout`), run.stdout);
    writeFileSync(join(stack.cell_dir, `${label}.stderr`), run.stderr);
    const client = provenance.clients[read.client];
    return {
      access: access.filter((line) => line.exchange !== null && ownExchanges.has(line.exchange)),
      answers: ownAnswers,
      client: {
        integrity: client?.integrity ?? "",
        label: read.client,
        source: client?.source ?? "",
        version: client?.version ?? "",
      },
      code: run.code,
      command: run.command,
      consumed: run.consumed,
      consumed_file: `${label}.consumed.jsonl`,
      form: read.form,
      github,
      issue: read.issue,
      logical_read: logicalRead,
      stderr_file: `${label}.stderr`,
      stdout_file: `${label}.stdout`,
      uncorrelated,
      wall_ms: run.wallMs,
    };
  });
}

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

function heldInstallation(manifest: Manifest): number {
  return manifest.installations[manifest.own] ?? 0;
}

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

async function credentialRows(stack: Stack, manifest: Manifest): Promise<CredentialRow[]> {
  const base = stack.dispatch_url;
  const cookie = await devSignIn(base, person);
  const { asPerson } = callersOf(base, cookie);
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

function jwtShaped(header: Record<string, string>, claims: Record<string, string>): string {
  const part = (value: object) => Buffer.from(JSON.stringify(value)).toString("base64url");
  return `${part(header)}.${part(claims)}.${Buffer.from("signature").toString("base64url")}`;
}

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

function firstReadOf(id: string): LoadedRead | undefined {
  const record = loadCell(id)?.reads[0];
  return record === undefined ? undefined : loadRead(cellDirOf(id), record);
}

function contentProblems(read: ReadSpec, answer: JsonValue, manifest: Manifest): string[] {
  if (read.issue === "merged_only") return mergedOnlyHealthyProblems(answer, manifest);
  if (read.form === "at-open") return atAnswerProblems(answer, manifest.at_open);
  if (read.form === "at-none") return atAnswerProblems(answer, manifest.at_none);
  if (read.form === "v2") return [];
  return defaultAnswerProblems(answer, manifest);
}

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

let manifestAdditions: KnownAdditions | undefined;

function knownAdditions(): KnownAdditions {
  if (manifestAdditions === undefined) {
    const file = join(workDir, "manifest.json");
    const manifest = existsSync(file) ? readOwn<Manifest>(file) : undefined;
    const repositories = new Map<string, string>(
      manifest === undefined
        ? []
        : [
            [manifest.issue, manifest.own],
            [manifest.merged_only_issue, manifest.own],
          ]
    );
    const links = new Map(
      (manifest?.ci_runs ?? []).map((run) => [`${run.repo}@${run.head}`, checkRunLink(run)])
    );
    manifestAdditions = {
      ownRepository: (issueKey) => repositories.get(issueKey),
      runLink: (repo, commit) => links.get(`${repo}@${commit}`),
    };
  }
  return manifestAdditions;
}

function answerDiff(
  got: JsonValue,
  want: JsonValue,
  origins = githubOrigins(),
  accept = true
): string[] {
  return jsonDiff(
    normalizeAnswer(accept ? withoutKnownAdditions(got, want, knownAdditions()) : got, origins)
      .value,
    normalizeAnswer(want, origins).value
  );
}

function printedPair(read: LoadedRead, want: LoadedRead): readonly [string, string] {
  if (read.record.form !== "json" || want.record.form !== "json") return [read.stdout, want.stdout];
  let got: JsonValue;
  let wanted: JsonValue;
  try {
    got = parsedJson(read.stdout);
    wanted = parsedJson(want.stdout);
  } catch {
    return [read.stdout, want.stdout];
  }
  if (
    read.stdout !== `${JSON.stringify(got, null, 2)}\n` ||
    want.stdout !== `${JSON.stringify(wanted, null, 2)}\n`
  ) {
    return [read.stdout, want.stdout];
  }
  return [
    `${JSON.stringify(withoutKnownAdditions(got, wanted, knownAdditions()), null, 2)}\n`,
    want.stdout,
  ];
}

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
    if (diff.length > 0) problems.push(`the answer differs from ${wantId}'s: ${diffSummary(diff)}`);
    lines.push(...diff.map((line) => `answer ${line}`));
  }
  if (read.record.form !== "v2") {
    const origins = githubOrigins();
    const [printed, wanted] = printedPair(read, want);
    const diff = textDiff(
      normalizeText(printed, origins).value,
      normalizeText(wanted, origins).value
    );
    if (diff.length > 0)
      problems.push(`the printed text differs from ${wantId}'s: ${diff.slice(0, 2).join("; ")}`);
    lines.push(...diff.map((line) => `text ${line}`));
  }
  if (lines.length > 0) writeFileSync(file, `${lines.join("\n")}\n`);
  return problems;
}

function routesOf(cellDir: string, record: ReadRecord): JsonObject {
  return objectOf(
    objectOf(parsedJson(readFileSync(join(cellDir, record.github.file), "utf8"))).routes
  );
}

function boundProblems(read: LoadedRead, routes: JsonObject, once: boolean): string[] {
  const problems: string[] = [];
  if (read.record.code !== 0) {
    const printed = read.stderr.trim() || read.stdout.trim();
    problems.push(`${read.record.command} exited ${read.record.code}: ${printed.slice(0, 300)}`);
  }
  problems.push(...logicalReadProblems(read.record, read.selected, clientBoundMs));
  const listed = Object.keys(objectOf(routes.check_runs));
  if (listed.length > 0) {
    problems.push(
      `it asked GitHub for the check runs of ${listed.join(", ")}, where the head build reads CI only from Dispatch's CI record`
    );
  }
  if (once) problems.push(...oncePerKeyProblems(routes));
  return problems;
}

const commitOf = (key: string) => key.slice(key.indexOf("@") + 1);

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

function faultProblems(
  fault: FaultName,
  read: LoadedRead,
  firstRead: LoadedRead,
  routes: JsonObject,
  oracle: JsonValue | undefined,
  base: JsonValue | undefined,
  manifest: Manifest,
  keep: (name: string, diff: readonly string[]) => void
): string[] {
  const answer = answerOf(read);
  if (answer === undefined) return [];
  const t = manifest.targets;
  if (fault === "5g") return mergedOnlyFaultProblems(answer, manifest);
  if (fault === "5f") {
    const problems = unreadAttributionProblems(answer);
    const first = answerOf(firstRead);
    if (read !== firstRead && first !== undefined) {
      const diff = answerDiff(answer, first, githubOrigins(), false);
      keep("first-read-difference", diff);
      if (diff.length > 0)
        problems.push(`the second read differs from the first: ${diffSummary(diff)}`);
    }
    return problems;
  }
  if (fault === "5e") {
    const problems: string[] = [];
    if (oracle === undefined) problems.push("the oracle holds no complete answer to compare with");
    else {
      const diff = answerDiff(answer, oracle);
      keep("oracle-difference", diff);
      if (diff.length > 0)
        problems.push(`the head's answer differs from the oracle's: ${diffSummary(diff)}`);
    }
    if (
      !checksOfAnswer(answer).some((check) => check.block_id === "c-ci" && passOf(check) === "yes")
    ) {
      problems.push(
        "c-ci's pass does not stand, though the check-runs fault touches no read of the head"
      );
    }
    return problems;
  }
  if (fault === "5d") {
    const problems: string[] = [];
    if (base === undefined) problems.push("the base cell holds no complete answer to compare with");
    else {
      const diff = answerDiff(answer, base);
      if (diff.length > 0)
        problems.push(`the head's answer differs from the base's: ${diffSummary(diff)}`);
    }
    const branchChecks = checksOfAnswer(answer).filter(
      (each) => each.block_id === "c-after" || each.block_id === "c-default"
    );
    for (const check of branchChecks) {
      if (objectsOf(check.results).some((result) => standsOf(result).startsWith("other_commit"))) {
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
    const held = heldCommits(routes, read.record, manifest);
    return problems.concat(
      failedDiscoveryProblems(answer, oracle, failedDiscoveryRuleOf(fault, manifest, held))
    );
  }
  const keys = fault === "5c" ? t.closed_history : [t.unannounced_head];
  const problems = failedDiscoveryProblems(answer, oracle, failedDiscoveryRuleOf(fault, manifest));
  const want = fault === "5a" ? 3 : 1;
  const asked = objectOf(routes.commit_pulls);
  for (const key of keys) {
    const requests = numberOf(objectOf(asked[key]).requests) ?? 0;
    if (requests !== want) {
      problems.push(`commit_pulls ${key}: ${requests} requests, want ${want}, one fetch`);
    }
  }
  return problems;
}

function judge(
  cell: Cell,
  dir: string,
  reads: readonly ReadRecord[],
  rows: readonly CredentialRow[],
  manifest: Manifest
): { problems: string[]; notes: string[] } {
  const problems: string[] = [];
  const notes: string[] = [];
  const loaded = reads.map((record) => loadRead(dir, record));
  const first = loaded[0];
  const spec = cell.reads[0] ?? mainRead("full");
  const j = cell.judge;
  if (loaded.length !== cell.reads.length) {
    problems.push(`${loaded.length} logical reads recorded, want ${cell.reads.length}`);
  }
  for (const read of loaded) {
    const answers = read.record.answers
      .map(
        (each) =>
          `exchange ${each.exchange}: ${each.status ?? "no status"} ${each.complete ? "complete" : "cut"} ${each.bytes} B`
      )
      .join(", ");
    notes.push(
      `${read.record.command}: exit ${read.record.code} in ${read.record.wall_ms} ms; answer ${answers || "none"}; GitHub ${read.record.github.requests} requests, ${read.record.github.fetches} fetches, peak ${read.record.github.peak_in_flight} in flight`
    );
    notes.push(
      `logical read ${read.record.logical_read ?? "unrecorded"} consumed exchange ${read.selected.exchange ?? "unproven"}`
    );
    for (const line of read.record.access) {
      notes.push(
        `access exchange=${line.exchange ?? "unrecorded"}${line.exchange === read.selected.exchange ? " consumed" : ""}: status=${line.status} elapsed_ms=${line.elapsed_ms} db_calls=${line.db_calls} bytes=${line.bytes}`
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
      problems.push(...read.selected.problems);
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
        ...faultProblems(
          j.fault,
          read,
          first ?? read,
          routes,
          oracle,
          base,
          manifest,
          (name, diff) =>
            writeFileSync(join(dir, `${name}-${index + 1}.txt`), `${diff.join("\n")}\n`)
        )
      );
      const answer = answerOf(read);
      if (answer !== undefined && base !== undefined) {
        const diff = answerDiff(answer, base);
        writeFileSync(join(dir, `base-difference-${index + 1}.txt`), `${diff.join("\n")}\n`);
        notes.push(
          `beside ${baseId}: ${diff.length === 0 ? "the same answer" : diffSummary(diff, 2)}`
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
    const lines: string[] = [];
    for (const [index, read] of loaded.entries()) {
      problems.push(
        ...boundProblems(read, {}, false).map((problem) => `read ${index + 1}: ${problem}`)
      );
      if (want !== undefined) {
        const origins = githubOrigins();
        const diff = textDiff(
          normalizeText(read.stdout, origins).value,
          normalizeText(want.stdout, origins).value
        );
        lines.push(...diff.map((line) => `read ${index + 1} text ${line}`));
        if (diff.length > 0) {
          problems.push(
            `read ${index + 1}: the printed text differs from ${j.to}'s: ${diff.slice(0, 2).join("; ")}`
          );
        }
      }
      const answer = answerOf(read);
      if (answer !== undefined && wantAnswer !== undefined) {
        const diff = answerDiff(answer, wantAnswer);
        lines.push(...diff.map((line) => `read ${index + 1} answer ${line}`));
        if (diff.length > 0) {
          problems.push(
            `read ${index + 1}: the answer differs from ${j.to}'s: ${diffSummary(diff)}`
          );
        }
      }
    }
    if (lines.length > 0) writeFileSync(join(dir, "diff.txt"), `${lines.join("\n")}\n`);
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

interface HistoryRow {
  readonly issue: string;
  readonly detail: string;
}

interface HistoryStep {
  readonly step: string;
  readonly problems: readonly string[];
}

interface HistoryMoment {
  readonly after: string;
  readonly step: string;
  readonly step_problems: readonly string[];
  readonly calls: readonly string[];
  readonly head_row: HistoryRow | null;
  readonly delivery_row: HistoryRow | null;
  readonly reads: Readonly<Record<HistoryRole, ReadRecord>>;
}

interface HistoryRecord {
  readonly keys: Readonly<Record<HistoryRole, string>>;
  readonly problems: readonly string[];
  readonly moments: readonly HistoryMoment[];
}

const historyRecordFile = "whole-history.json";

const reconcilePasses = "lease = 'delivery-reconcile' or starts_with(lease, 'delivery-reconcile/')";

async function prepareCell(id: string): Promise<void> {
  if (cellsOf().find((each) => each.id === id)?.reconcile !== true) {
    throw new Error(`cell ${id} runs no reconcile pass, so its database takes no preparation`);
  }
  const actor = JSON.stringify({ id: session, kind: "session" });
  await psql(
    databaseUrl,
    `insert into delivery_settings (singleton, deploy_repo, deploy_workflow_path, production_job_names,
       pr_checks_workflow_path, population_authors, updated_by)
     values (true, '${own}', '.github/workflows/deploy.yml', array['release'],
       '.github/workflows/checks.yml', array['${historyAuthor}'], '${actor}'::jsonb);
     delete from duty_passes where ${reconcilePasses}`
  );
}

function callKeysOf(routes: JsonObject, mine: (key: string) => boolean): string[] {
  const lines: string[] = [];
  const others = new Map<string, { keys: number; requests: number }>();
  for (const [route, keys] of Object.entries(routes)) {
    for (const [key, value] of Object.entries(objectOf(keys))) {
      const counts = objectOf(value);
      const requests = numberOf(counts.requests) ?? 0;
      if (mine(key)) {
        const pages = Object.keys(objectOf(counts.pages)).sort((a, b) => Number(a) - Number(b));
        lines.push(`${route} ${key} ${requests}× (page ${pages.join(", ")})`);
      } else {
        const other = others.get(route) ?? { keys: 0, requests: 0 };
        others.set(route, { keys: other.keys + 1, requests: other.requests + requests });
      }
    }
  }
  for (const [route, other] of others) {
    lines.push(
      `${route} ${other.requests}× over ${other.keys} other ${other.keys === 1 ? "key" : "keys"}`
    );
  }
  return lines.length === 0 ? ["none"] : lines;
}

async function historyRowsOf(
  pull: HistoryPull
): Promise<{ head: HistoryRow | null; delivery: HistoryRow | null }> {
  const where = `lower(repo) = lower('${pull.repo}') and number = ${pull.number}`;
  const rowOf = (line: string): HistoryRow | null => {
    if (line === "") return null;
    const [issue = "", detail = ""] = line.split("|");
    return { detail, issue };
  };
  const head = await psql(
    databaseUrl,
    `select coalesce(issue_key, 'nobody') || '|source ' || attribution_source
       || ', complete ' || attribution_complete::text || ', read ' || (checked_at is not null)::text
       || ', commit keys at its head ' || coalesce(commit_keys_head = head_sha, false)::text
       || ' (version ' || coalesce(commit_keys_version::text, 'none') || ')'
     from pull_request_heads where ${where}`
  );
  const delivery = await psql(
    databaseUrl,
    `select coalesce(issue_key, 'nobody') || '|commit trailer keys '
       || case when attribution_commit_trailer_keys is null then 'unread'
            when cardinality(attribution_commit_trailer_keys) = 0 then 'none'
            else array_to_string(attribution_commit_trailer_keys, ',') end
       || ', partial ' || partial::text
     from delivery_pull_requests where ${where}`
  );
  return { delivery: rowOf(delivery), head: rowOf(head) };
}

async function postHistoryEnvelope(
  stack: Stack,
  nats: NatsConnection,
  pull: HistoryPull,
  labeled: boolean
): Promise<HistoryStep> {
  await fixture(stack, "PUT", "/__fixture/requests", {});
  const action = labeled ? "labeled" : "closed";
  const delivery = `results-many-heads-${action}-${pull.number}-${randomBytes(4).toString("hex")}`;
  await postToListener(stack, "pull_request", delivery, historyWebhookOf(pull, labeled));
  const effects = labeled ? ["pull_request_head"] : ["pull_request", "pull_request_head"];
  const manager = await jetstreamManager(nats);
  const problems: string[] = [];
  let claimed = "";
  await awaitFact(
    `the intake to claim ${effects.join(" and ")} for the delivery ${delivery} and acknowledge it`,
    120_000,
    async () => {
      claimed = await psql(
        databaseUrl,
        `select coalesce(string_agg(effect, ', ' order by effect), '') from applied_deliveries where delivery_id = '${delivery}'`
      );
      if (!effects.every((effect) => claimed.split(", ").includes(effect))) {
        return `it claimed ${claimed || "no effect"}`;
      }
      const consumer = await manager.consumers.info("ENVOY_NOTIFICATIONS", "delivery-events");
      return consumer.num_pending === 0 && consumer.num_ack_pending === 0
        ? ""
        : `${consumer.num_pending} envelopes pending, ${consumer.num_ack_pending} unacknowledged`;
    }
  ).catch((error: unknown) => {
    problems.push(error instanceof Error ? error.message : String(error));
  });
  return {
    problems,
    step: `the listener took the pull_request ${action} delivery ${delivery}, for which the intake claimed ${claimed || "no effect"}`,
  };
}

async function awaitReconcilePass(): Promise<HistoryStep> {
  const problems: string[] = [];
  await awaitFact("a delivery reconcile pass to run after the restart", 300_000, async () =>
    (await psql(databaseUrl, `select count(*) from duty_passes where ${reconcilePasses}`)) === "0"
      ? "duty_passes records none"
      : ""
  ).catch((error: unknown) => {
    problems.push(error instanceof Error ? error.message : String(error));
  });
  const failed = await psql(databaseUrl, "select coalesce(last_error, '') from delivery_settings");
  if (failed !== "") problems.push(`the pass recorded the error: ${failed.slice(0, 300)}`);
  return {
    problems,
    step: "the server, started again with DISPATCH_TEST_RECONCILE_AT_START=1, ran one delivery reconcile pass",
  };
}

async function historyMoment(
  stack: Stack,
  manifest: Manifest,
  provenance: Provenance,
  keys: Readonly<Record<HistoryRole, string>>,
  name: string,
  after: string,
  step: () => Promise<HistoryStep>
): Promise<HistoryMoment> {
  const pull = historyPullOf(keys);
  const taken = await step();
  const requests = await fixture(stack, "GET", "/__fixture/requests");
  writeJson(join(stack.cell_dir, `${name}.github-requests.json`), requests);
  const rows = await historyRowsOf(pull);
  const reads: [HistoryRole, ReadRecord][] = [];
  for (const role of historyRoles) {
    const spec: ReadSpec = { client: "head", form: "json", issue: { key: keys[role] } };
    for (const read of await runReads(stack, manifest, provenance, [spec], `${name}-${role}`)) {
      reads.push([role, read]);
    }
  }
  return {
    after,
    calls: callKeysOf(
      objectOf(requests.routes),
      (key) => key.endsWith(`#${pull.number}`) || key.includes(pull.head)
    ),
    delivery_row: rows.delivery,
    head_row: rows.head,
    reads: Object.fromEntries(reads) as Record<HistoryRole, ReadRecord>,
    step: taken.step,
    step_problems: taken.problems,
  };
}

async function wholeHistoryIntake(
  cell: Cell,
  stack: Stack,
  manifest: Manifest,
  provenance: Provenance
): Promise<void> {
  const base = stack.dispatch_url;
  const { asPerson, asSession } = callersOf(base, await devSignIn(base, person));
  const created: [HistoryRole, string][] = [];
  for (const role of historyRoles) {
    const issue = await asPerson("POST", "/api/v1/issues", {
      force: true,
      project,
      spec: `The ${role} issue of a long history.\n\n:::requirement{#r1}\nA merged pull request's whole history names its issue.\n:::\n`,
      title: `Whole history: the ${role} issue`,
    });
    created.push([role, textOf(issue.key)]);
  }
  const keys = Object.fromEntries(created) as Record<HistoryRole, string>;
  const pull = historyPullOf(keys);
  await fixture(
    stack,
    "PATCH",
    `/__fixture/repos/${pull.repo}`,
    historyRepoPatchOf(manifest.github_seed, pull, false)
  );
  for (const role of historyRoles) {
    await asSession("POST", issuePath(keys[role], "/artifacts"), {
      content: historyVerificationOf(keys[role]),
      name: "verification.md",
    });
    await publishRoleHolders(base, agentToken, keys[role], { tester: session });
    await asSession("POST", issuePath(keys[role], "/results"), {
      check: historyCheck,
      commit: historyResultOf(role),
      negative_control: "The same check failed with the change taken out.",
      observed: `synthetic reading of the ${role} issue at ${historyResultOf(role).slice(0, 12)}`,
      role: "tester",
      run: "bash scripts/e2e/results-many-heads.sh",
      surface: "cli",
      verdict: "pass",
    });
  }
  console.log(
    `== ${cell.id}: plan cell ${cell.plan}, the head server ${provenance.servers.head.commit.slice(0, 12)}, ${pull.repo}#${pull.number} merged with ${pull.messages.length} commits through the listener; ${historyRoles.map((role) => `${role} ${keys[role]}`).join(", ")}`
  );
  const nats = await connect({ name: `results-many-heads-${cell.id}`, servers: stack.nats_url });
  const intake = await historyMoment(
    stack,
    manifest,
    provenance,
    keys,
    "intake",
    "after intake",
    () => postHistoryEnvelope(stack, nats, pull, false)
  );
  await nats.close();
  const problems: string[] = [];
  if (
    (await psql(databaseUrl, `select count(*) from duty_passes where ${reconcilePasses}`)) !== "0"
  ) {
    problems.push("a delivery reconcile pass ran before the restart");
  }
  await fixture(stack, "PUT", "/__fixture/requests", {});
  const record: HistoryRecord = { keys, moments: [intake], problems };
  writeJson(join(stack.cell_dir, historyRecordFile), record);
}

async function wholeHistoryAfterPass(
  cell: Cell,
  stack: Stack,
  manifest: Manifest,
  provenance: Provenance
): Promise<void> {
  const kept = readOwn<HistoryRecord>(join(stack.cell_dir, historyRecordFile));
  const pull = historyPullOf(kept.keys);
  console.log(`== ${cell.id}: the head server started again, to run one delivery reconcile pass`);
  const pass = await historyMoment(
    stack,
    manifest,
    provenance,
    kept.keys,
    "pass",
    "after one reconcile pass",
    awaitReconcilePass
  );
  const nats = await connect({ name: `results-many-heads-${cell.id}`, servers: stack.nats_url });
  const labeled = await historyMoment(
    stack,
    manifest,
    provenance,
    kept.keys,
    "labeled",
    "after a labeled envelope",
    async () => {
      await fixture(
        stack,
        "PATCH",
        `/__fixture/repos/${pull.repo}`,
        historyRepoPatchOf(manifest.github_seed, pull, true)
      );
      return postHistoryEnvelope(stack, nats, pull, true);
    }
  );
  await nats.close();
  const record: HistoryRecord = { ...kept, moments: [...kept.moments, pass, labeled] };
  writeJson(join(stack.cell_dir, historyRecordFile), record);
  const verdict = wholeHistoryVerdict(record, stack.cell_dir);
  const server = provenance.servers[cell.server];
  keepCell(stack.cell_dir, {
    cpus: provenance.cpus,
    credentials: [],
    delay_ms: cell.delayMs,
    fault: null,
    faults_set: [],
    gate_set: null,
    id: cell.id,
    judge: cell.judge,
    notes: verdict.notes,
    ok: verdict.problems.length === 0,
    plan: cell.plan,
    problems: verdict.problems,
    reads: record.moments.flatMap((moment) => historyRoles.map((role) => moment.reads[role])),
    server: { commit: server.commit, label: cell.server, sha256: server.sha256 },
  });
}

function wholeHistoryVerdict(
  record: HistoryRecord,
  dir: string
): { notes: string[]; problems: string[] } {
  const pull = historyPullOf(record.keys);
  const head = { head: pull.head, number: pull.number, repo: pull.repo };
  const named = (role: HistoryRole) => `${role} ${record.keys[role]}`;
  const rowText = (row: HistoryRow | null) =>
    row === null ? "no row" : `${row.issue} (${row.detail})`;
  const notes: string[] = [];
  const problems = [...record.problems];
  let unrelatedAfterIntake: JsonValue | undefined;
  for (const [index, moment] of record.moments.entries()) {
    const holders: HistoryRole[] = [];
    for (const role of historyRoles) {
      const read = loadRead(dir, moment.reads[role]);
      const routes = routesOf(dir, read.record);
      problems.push(
        ...boundProblems(read, routes, false).map(
          (problem) => `${moment.after}, the read of ${named(role)}: ${problem}`
        )
      );
      notes.push(
        `${moment.after}, ${read.record.command}: exit ${read.record.code} in ${read.record.wall_ms} ms; GitHub ${callKeysOf(routes, () => true).join("; ")}`
      );
      const answer = answerOf(read);
      if (answer === undefined) continue;
      if (checksBasedAt(answer, head, pull.repo).length > 0) holders.push(role);
      if (role !== "unrelated") continue;
      if (index === 0) unrelatedAfterIntake = answer;
      else if (unrelatedAfterIntake !== undefined) {
        const diff = answerDiff(answer, unrelatedAfterIntake, githubOrigins(), false);
        if (diff.length > 0) {
          problems.push(
            `${moment.after}: the answer of ${named(role)} differs from its answer after intake: ${diffSummary(diff)}`
          );
        }
      }
    }
    const held =
      holders.length === 0
        ? "no issue's answer"
        : `the answer of ${holders.map(named).join(" and ")}`;
    notes.push(
      `${moment.after}: #${pull.number}'s head is a basis of ${held}; the head row credits ${rowText(moment.head_row)}; the delivery row credits ${rowText(moment.delivery_row)}`,
      `${moment.after}: ${moment.step}; its GitHub calls: ${moment.calls.join("; ")}`
    );
    problems.push(...moment.step_problems.map((problem) => `${moment.after}: ${problem}`));
    if (holders.join(",") !== "own") {
      problems.push(
        `${moment.after}: #${pull.number}'s head is a basis of ${held}, want the answer of ${named("own")} alone`
      );
    }
    for (const [row, stored] of [
      ["head row", moment.head_row],
      ["delivery row", moment.delivery_row],
    ] as const) {
      if (stored?.issue !== record.keys.own) {
        problems.push(
          `${moment.after}: the ${row} credits ${stored?.issue ?? "no row"}, want ${named("own")}`
        );
      }
    }
  }
  return { notes, problems };
}

function keepCell(dir: string, stored: StoredCell): void {
  writeJson(join(dir, "cell.json"), stored);
  for (const line of stored.notes) note(line);
  for (const row of stored.credentials) note(`${row.credential}: ${row.status} ${row.code}`.trim());
  const shown = stored.problems.slice(0, 6).join("; ");
  const more = stored.problems.length > 6 ? ` (and ${stored.problems.length - 6} more)` : "";
  if (stored.ok) {
    console.log(`ok ${stored.id}${stored.judge.kind === "recorded" ? " (recorded)" : ""}`);
  } else console.log(`FAIL ${stored.id}: ${shown}${more}`);
}

async function runCell(id: string, stack: Stack, reconciled: boolean): Promise<void> {
  const cell = cellsOf().find((each) => each.id === id);
  if (cell === undefined) throw new Error(`no cell ${id}`);
  const manifest = readOwn<Manifest>(join(workDir, "manifest.json"));
  const provenance = readOwn<Provenance>(join(workDir, "provenance.json"));
  mkdirSync(stack.cell_dir, { recursive: true });
  const nats = await connect({ name: `results-many-heads-${id}`, servers: stack.nats_url });
  await awaitDeliveryIntake(nats, 60_000, 250);
  await nats.close();
  await Bun.sleep(1_000);
  if (cell.judge.kind === "whole-history") {
    await (reconciled ? wholeHistoryAfterPass : wholeHistoryIntake)(
      cell,
      stack,
      manifest,
      provenance
    );
    return;
  }
  const fed =
    cell.server === "head" && cell.credentials !== true
      ? await feedCIRecord(stack, manifest)
      : undefined;
  const faults = faultsOf(cell.fault, manifest);
  await fixture(
    stack,
    "PUT",
    "/__fixture/delays",
    cell.delayMs > 0 ? { commit_pulls: cell.delayMs } : {}
  );
  await fixture(stack, "PUT", "/__fixture/faults", faults);
  const gate = cell.fault === "5b2" ? rateLimitGate(manifest) : null;
  const server = provenance.servers[cell.server];
  console.log(
    `== ${id}: plan cell ${cell.plan}, the ${cell.server} server ${server.commit.slice(0, 12)}, ${cell.delayMs > 0 ? `a control delay of ${cell.delayMs} ms on each commit-pulls request` : "no delay"}${cell.fault === undefined ? "" : `, fault ${cell.fault}`}`
  );
  const reads: ReadRecord[] = [];
  const notes: string[] = fed === undefined ? [] : [fed];
  let rows: CredentialRow[] = [];
  if (cell.credentials === true) {
    rows = await credentialRows(stack, manifest);
  } else if (cell.concurrent === true) {
    reads.push(...(await runReads(stack, manifest, provenance, cell.reads, "read")));
  } else {
    for (const [index, read] of cell.reads.entries()) {
      if (index > 0 && cell.faultsEachRead === true) {
        await fixture(stack, "PUT", "/__fixture/faults", faults);
      }
      let during: (() => Promise<void>) | undefined;
      if (gate !== null) {
        await fixture(stack, "PUT", "/__fixture/gate", gate);
        during = async () => {
          notes.push(await releaseOnceHeld(stack, manifest));
        };
      }
      const name = cell.reads.length === 1 ? "read" : `read-${index + 1}`;
      reads.push(...(await runReads(stack, manifest, provenance, [read], name, during)));
    }
  }
  const verdict = judge(cell, stack.cell_dir, reads, rows, manifest);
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
  };
  keepCell(stack.cell_dir, stored);
}

interface NegativeControl {
  readonly name: string;
  readonly rejected: boolean;
  readonly problems: readonly string[];
}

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
  const failedUrl = "GET https://api.github.test/repos/o/r/commits/c0ffee/check-runs";
  plant(
    "a CI detail whose GitHub URL differs in a query value, not only in its order",
    { detail: `${failedUrl}?filter=all&per_page=99&page=1: 500` },
    (value) => answerDiff(value, { detail: `${failedUrl}?filter=all&page=1&per_page=100: 500` }),
    (problem) => problem.startsWith("$.detail")
  );
  const [baseGithub, headGithub] = ["http://127.0.0.1:40001", "http://127.0.0.1:40002"];
  const runsPath = "/repos/acme/many/commits/c0ffee/check-runs?filter=all&page=1&per_page=100";
  plant(
    "a CI detail on a recorded fake GitHub whose path differs",
    {
      detail: `GET ${headGithub}/repos/acme/other/commits/c0ffee/check-runs?filter=all&page=1&per_page=100: 500`,
    },
    (value) =>
      answerDiff(value, { detail: `GET ${baseGithub}${runsPath}: 500` }, [baseGithub, headGithub]),
    (problem) => problem.startsWith("$.detail")
  );
  plant(
    "a CI detail on a host no stack recorded",
    { detail: `GET http://127.0.0.2:40002${runsPath}: 500` },
    (value) =>
      answerDiff(value, { detail: `GET ${baseGithub}${runsPath}: 500` }, [baseGithub, headGithub]),
    (problem) => problem.startsWith("$.detail")
  );
  plant(
    "a CI detail on 127.0.0.1 at a port no stack recorded",
    { detail: `GET http://127.0.0.1:40003${runsPath}: 500` },
    (value) =>
      answerDiff(value, { detail: `GET ${baseGithub}${runsPath}: 500` }, [baseGithub, headGithub]),
    (problem) => problem.startsWith("$.detail")
  );
  const c2Answer = answerOfCell("c2-json");
  const otherRepository = manifest.linked[0] ?? "acme/not-its-own";
  let otherRepo: JsonValue | undefined;
  if (c2Answer !== undefined && oracle !== undefined) {
    otherRepo = structuredClone(c2Answer);
    const [first] = checksOfAnswer(otherRepo);
    if (first !== undefined) first.repo = otherRepository;
  }
  plant(
    `c2-json's answer with its first check naming ${otherRepository}, not the check's own repository`,
    otherRepo,
    (value) => answerDiff(value, oracle ?? null),
    (problem) =>
      problem.startsWith(`$.checks[0].repo: ${JSON.stringify(otherRepository)}, want absent`)
  );
  let otherLink: JsonValue | undefined;
  let otherLinkLine = "";
  if (c2Answer !== undefined && oracle !== undefined) {
    otherLink = structuredClone(c2Answer);
    const checks = checksOfAnswer(otherLink);
    const index = checks.findIndex((check) => check.block_id === "c-ci");
    const [first, second] = objectsOf(objectOf(checks[index]?.pass_stands).subjects);
    const link = objectOf(second?.ci).url;
    if (first === undefined || typeof link !== "string") otherLink = undefined;
    else {
      first.ci = { ...objectOf(first.ci), url: link };
      otherLinkLine = `$.checks[${index}].pass_stands.subjects[0].ci.url: ${JSON.stringify(link)}, want absent`;
    }
  }
  plant(
    "c2-json's answer with c-ci's first subject naming the second subject's CI run link",
    otherLink,
    (value) => answerDiff(value, oracle ?? null),
    (problem) => otherLinkLine !== "" && problem === otherLinkLine
  );
  let checkLink: JsonValue | undefined;
  let checkLinkLine = "";
  if (c2Answer !== undefined && oracle !== undefined) {
    checkLink = structuredClone(c2Answer);
    const checks = checksOfAnswer(checkLink);
    const index = checks.findIndex((check) => check.block_id === "c-ci");
    const check = checks[index];
    const own = objectOf(check?.ci).url;
    const link = objectsOf(objectOf(check?.pass_stands).subjects)
      .map((subject) => objectOf(subject.ci).url)
      .find((url) => typeof url === "string" && url !== own);
    if (check === undefined || typeof link !== "string") checkLink = undefined;
    else {
      check.ci = { ...objectOf(check.ci), url: link };
      checkLinkLine = `$.checks[${index}].ci.url: ${JSON.stringify(link)}, want absent`;
    }
  }
  plant(
    "c2-json's answer with c-ci's own CI naming a subject's run link, not its own run's",
    checkLink,
    (value) => answerDiff(value, oracle ?? null),
    (problem) => checkLinkLine !== "" && problem === checkLinkLine
  );
  const v2Oracle = answerOfCell("c1-v2");
  const v2Answer = answerOfCell("c2-v2");
  let v2Repo: JsonValue | undefined;
  if (v2Answer !== undefined && v2Oracle !== undefined) {
    v2Repo = structuredClone(v2Answer);
    const [first] = objectsOf(objectOf(v2Repo).items);
    if (first === undefined) v2Repo = undefined;
    else first.repo = otherRepository;
  }
  plant(
    `c2-v2's answer with its first item naming ${otherRepository}, not the check's own repository`,
    v2Repo,
    (value) => answerDiff(value, v2Oracle ?? null),
    (problem) =>
      problem.startsWith(`$.items[0].repo: ${JSON.stringify(otherRepository)}, want absent`)
  );
  const addedCommit = "e".repeat(40);
  let extraSubject: JsonValue | undefined;
  let extraSubjectPath = "";
  if (c2Answer !== undefined && oracle !== undefined) {
    extraSubject = structuredClone(c2Answer);
    const checks = checksOfAnswer(extraSubject);
    const index = checks.findIndex((check) => check.block_id === "c-ci");
    const subjects = objectOf(checks[index]?.pass_stands).subjects;
    const [first] = objectsOf(subjects);
    if (!Array.isArray(subjects) || first === undefined) extraSubject = undefined;
    else {
      const added = structuredClone(first);
      added.basis = { ...objectOf(added.basis), commit: addedCommit };
      subjects.push(added);
      extraSubjectPath = `$.checks[${index}].pass_stands.subjects[${subjects.length - 1}]: `;
    }
  }
  plant(
    "c2-json's answer with c-ci holding one extra subject, which the listing must write whole",
    extraSubject,
    (value) => answerDiff(value, oracle ?? null),
    (problem) =>
      extraSubjectPath !== "" &&
      problem.startsWith(`${extraSubjectPath}{`) &&
      problem.endsWith("}, want absent") &&
      problem.includes(`"commit":"${addedCommit}"`) &&
      problem.includes('"ci":{') &&
      problem.includes('"url":')
  );
  const c2Read = firstReadOf("c2-json");
  const c1Read = firstReadOf("c1-json");
  let reindented: string | undefined;
  if (c2Read !== undefined && c1Read !== undefined) {
    try {
      reindented = `${JSON.stringify(parsedJson(c2Read.stdout), null, 4)}\n`;
    } catch {
      reindented = undefined;
    }
  }
  plant(
    "c2-json's printed --json with only its indent changed, to four spaces",
    reindented,
    (value) => {
      if (c2Read === undefined || c1Read === undefined || typeof value !== "string") return [];
      const origins = githubOrigins();
      const [printed, wanted] = printedPair({ ...c2Read, stdout: value }, c1Read);
      return textDiff(normalizeText(printed, origins).value, normalizeText(wanted, origins).value);
    },
    (problem) => problem.startsWith("line ")
  );
  const countedRead = loadCell("c2-full")?.reads[0];
  let extraFetch: JsonValue | undefined;
  let extraFetchKey = "";
  if (countedRead !== undefined) {
    const routes = structuredClone(routesOf(cellDirOf("c2-full"), countedRead));
    const [route, keys] =
      Object.entries(routes).find(([, each]) => Object.keys(objectOf(each)).length > 0) ?? [];
    const [key] = Object.keys(objectOf(keys));
    if (route !== undefined && key !== undefined) {
      const counts = objectOf(objectOf(keys)[key]);
      counts.fetches = (numberOf(counts.fetches) ?? 0) + 1;
      counts.requests = (numberOf(counts.requests) ?? 0) + 1;
      extraFetch = routes;
      extraFetchKey = `${route} ${key}: `;
    }
  }
  plant(
    "c2-full's GitHub counts with one key fetched once more inside its read",
    extraFetch,
    (value) => oncePerKeyProblems(value),
    (problem) =>
      extraFetchKey !== "" && problem.startsWith(extraFetchKey) && problem.includes(" fetches (")
  );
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

function caseOf(id: string): string {
  const [name] = id.split("-");
  return name ?? id;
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
  const cells = cellsOf();
  const cases = new Set(cells.map((cell) => caseOf(cell.id)));
  const unrun = new Set<string>();
  for (const cell of cells) {
    const stored = loadCell(cell.id);
    const kind = cell.judge.kind;
    if (stored === undefined) {
      failures.push(`${cell.id}: not run`);
      unrun.add(caseOf(cell.id));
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
  for (const name of cases) if (!unrun.has(name)) reportCase(name);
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

if (mode === "cells") {
  for (const cell of cellsOf()) {
    console.log(`${cell.id} ${cell.server}${cell.reconcile === true ? " reconcile" : ""}`);
  }
  process.exit(0);
}
if (mode === "released") {
  for (const label of [...releasedClients, wordsClient]) console.log(label);
  process.exit(0);
}
if (mode !== "seed" && mode !== "prepare" && mode !== "cell" && mode !== "report") usage();
requireEnvironment();
if (mode === "report") process.exit(report());
const [first, second, third] = args;
if (
  first === undefined ||
  (mode === "cell" && second === undefined) ||
  (third !== undefined && third !== "reconciled")
) {
  usage();
}
if (mode === "seed") {
  await seed(readOwn<Stack>(first)).catch((error: unknown) => stopped("the seed", error));
} else if (mode === "prepare") {
  await prepareCell(first).catch((error: unknown) =>
    stopped(`the preparation of cell ${first}`, error)
  );
} else {
  await runCell(first, readOwn<Stack>(second ?? ""), third === "reconciled").catch(
    (error: unknown) => stopped(`cell ${first}`, error)
  );
}
