// The historical writer and the results GET are separate observations. Only the writer sees the
// planted HTTP failure. Dispatch's CI intake must write any runs that the results GET can read.
import { isAbsolute } from "node:path";
import {
  checksOfAnswer,
  type JsonObject,
  type JsonValue,
  objectOf,
  objectsOf,
  textOf,
} from "../results-many-heads-answers";
import { type Json, psql } from "./dispatch-results-rig";

export const storedCICases = {
  c5e: 500,
  "c9m-check-runs-502": 502,
  "c9m-check-runs-429": 429,
  "c9j-check-runs": "never",
  partial: 502,
} as const;

export interface StoredCITarget {
  readonly repo: string;
  readonly sha: string;
  readonly pull: number;
  readonly check: string;
  readonly run: string;
  readonly ownRepo: string;
}

export interface StoredCIGetObservation {
  readonly answer: JsonValue;
  readonly ciSends: readonly JsonObject[];
}

export interface StoredCIBackfillRig {
  readonly binary: string;
  readonly cwd: string;
  readonly databaseUrl: string;
  readonly natsUrl: string;
  readonly githubUrl: string;
  readonly appClientId: string;
  readonly appPem: string;
  readonly githubSeed?: Record<string, unknown>;
  // ci-backfill has no head selector. Supply every owner with an eligible head; for a
  // bounded cell, seed only the target as an eligible head in this database.
  readonly owners: readonly string[];
  readonly timeoutMs?: number;
}

function targetKey(target: StoredCITarget): string {
  if (
    !/^[\w.-]+\/[\w.-]+$/.test(target.repo) || !/^[0-9a-f]{40}$/.test(target.sha) ||
    !Number.isSafeInteger(target.pull) || target.pull < 1
  ) {
    throw new Error("stored CI requires a fixture owner/repo, a full lowercase commit SHA and a PR number");
  }
  return `${target.repo}@${target.sha}`;
}

export function storedCIFixtureURL(value: string, ...schemes: string[]): string {
  const url = new URL(value);
  if (!schemes.includes(url.protocol) || !["127.0.0.1", "localhost", "[::1]"].includes(url.hostname)) {
    throw new Error("stored CI requires loopback fixture endpoints");
  }
  if (
    ["postgres:", "postgresql:"].includes(url.protocol) &&
    (["host", "hostaddr", "service"].some((name) => url.searchParams.has(name)) ||
      ["PGHOSTADDR", "PGSERVICE", "PGSERVICEFILE"].some((name) => Bun.env[name]))
  ) {
    throw new Error("stored CI refuses PostgreSQL host and service overrides");
  }
  return value;
}

async function githubFixture(base: string, method: "GET" | "PUT", path: string, body?: Json | Json[]) {
  const response = await fetch(new URL(`/__fixture/${path}`, base), {
    method,
    headers: body === undefined ? {} : { "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
    signal: AbortSignal.timeout(10_000),
  });
  if (!response.ok) {
    throw new Error(`fake GitHub ${method} ${path}: ${response.status} ${await response.text()}`);
  }
  return objectOf((await response.json()) as JsonValue);
}

async function githubLog(base: string) {
  const receipts = await githubFixture(base, "GET", "requests");
  if (!Array.isArray(receipts.log) || receipts.log_dropped !== 0) {
    throw new Error("fake GitHub did not return its complete request log");
  }
  const log = objectsOf(receipts.log);
  if (log.length !== receipts.log.length || log.some((entry) => typeof entry.seq !== "number")) {
    throw new Error("fake GitHub returned malformed request receipts");
  }
  return log;
}

function isCISend(entry: JsonObject): boolean {
  return (
    // The fake does not log GraphQL operation names. This narrow read needs no GraphQL,
    // so count it rather than silently let GraphQL CI queries pass a REST-only check.
    ["check_runs", "check_suites", "commit_workflow_runs", "workflow_runs", "graphql"].includes(textOf(entry.route)) ||
    (entry.route === "other" &&
      /\/(?:check-runs|check-suites|status|statuses|actions\/(?:runs|workflows))(?:\/|$)/.test(textOf(entry.key)))
  );
}

/** Bracket only the GET, after setup and after the writer has exited. The legacy control uses the
 *  same probe but must see a check-runs send for the exact target. */
export async function observeStoredCIGet(
  githubUrl: string,
  read: () => Promise<JsonValue>
): Promise<StoredCIGetObservation> {
  const before = await githubLog(githubUrl);
  const answer = await read();
  const after = await githubLog(githubUrl);
  if (after.length < before.length || before.some((row, i) => row.seq !== after[i]?.seq)) {
    throw new Error("fake GitHub's request log changed during the GET; cannot compare its sends");
  }
  return { answer, ciSends: after.slice(before.length).filter(isCISend) };
}

export function storedCIGetProblems(
  observed: StoredCIGetObservation,
  target: StoredCITarget,
  basis: "pull-request" | "named-commit"
): string[] {
  const { answer, ciSends } = observed;
  const key = targetKey(target);
  const problems = ciSends.map((send) => `results GET sent ${send.method} ${send.route} ${send.key}`);
  const check = checksOfAnswer(answer).find((row) => row.block_id === target.check);
  if (check === undefined) return [...problems, `results GET omitted check ${target.check}`];
  const pass = objectOf(check.pass_stands);
  let found = pass;
  let ci = objectOf(check.ci);
  if (basis === "pull-request") {
    const isTarget = (row: JsonValue | undefined) => {
      const at = objectOf(row);
      // The issue's own repository may be omitted in a pull request basis. The CI member
      // must still name it, and linked-repository bases must carry the explicit repository.
      return (
        at.kind === "pull_request" &&
        at.pull_request === target.pull &&
        at.commit === target.sha &&
        (at.repo === target.repo || (textOf(at.repo) === "" && target.repo === target.ownRepo))
      );
    };
    const subject = objectsOf(pass.subjects).find((each) => isTarget(each.basis));
    if (!objectsOf(check.compared_with).some(isTarget)) {
      problems.push(`${target.check}: no basis for ${key} #${target.pull}`);
    }
    if (subject === undefined) {
      return [...problems, `${target.check}: no pass_stands subject for ${key} #${target.pull}`];
    }
    found = subject;
    ci = objectOf(subject.ci);
  }
  if (found.answer !== "unknown" || found.reason !== "read_failed" || pass.answer === "yes") {
    problems.push(`${target.check} at ${key}: expected not known (read_failed), never a pass`);
  }
  if (
    ci.state !== "unread" || ci.case !== "read_failed" || ci.repo !== target.repo ||
    ci.commit !== target.sha || ci.run !== target.run || textOf(ci.result) !== ""
  ) {
    problems.push(`${target.check} at ${key}: expected unread CI for ${target.run} with no derived result, got ${JSON.stringify(ci)}`);
  }
  const detail = textOf(ci.detail);
  if (
    !/\b(?:record|stored)\b/i.test(detail) ||
    !/\b(?:no row|no evidence|no facts|does not hold every fact|missing|incomplete|not whole|before|short)\b/i.test(detail) ||
    ![target.repo, target.sha, target.run].every((word) => detail.includes(word))
  ) {
    problems.push(`${target.check} at ${key}: missing specific stored CI cause for ${target.run}: ${JSON.stringify(detail)}`);
  }
  return problems;
}

/** Do not score the legacy answer as a candidate. It must falsify the no-CI-send assertion on
 *  the very same instrument, target and route before the candidate result can be trusted. */
export function storedCILegacyControlProblems(
  observed: StoredCIGetObservation,
  target: StoredCITarget,
  basis: "pull-request" | "named-commit"
): string[] {
  const key = targetKey(target);
  const problems: string[] = [];
  if (!observed.ciSends.some((call) => call.method === "GET" && call.route === "check_runs" && call.key === key)) {
    problems.push(`legacy control did not ask GitHub for check runs at ${key}`);
  }
  if (storedCIGetProblems({ ...observed, ciSends: [] }, target, basis).length === 0) {
    problems.push(`legacy control unexpectedly met the stored CI answer assertions at ${key}`);
  }
  return problems;
}

const rateHeaders = { "X-RateLimit-Limit": "5000", "X-RateLimit-Remaining": "4900" };
const partialFirstID = 9_508_000;

/** A partial cell's unmodified GitHub answer holds 101 completed successful runs. The writer
 *  receives the first 100 on page 1, including the check's own success, but never receives the
 *  matching run at the start of page 2. The helper does not seed any of them into PostgreSQL. */
function partialRuns(target: StoredCITarget): Json[] {
  return Array.from({ length: 101 }, (_, i) => ({
    id: partialFirstID + i,
    name: i === 0 || i === 100 ? target.run : `other-${i}`,
    status: "completed",
    conclusion: "success",
    head_sha: target.sha,
    started_at: "2026-12-19T09:00:00Z",
    completed_at: "2026-12-19T09:10:00Z",
    html_url: `https://github.com/${target.repo}/actions/runs/9/job/${partialFirstID + i}`,
    app: { id: 15368, slug: "github-actions" },
    check_suite: { id: partialFirstID },
    output: { title: null, summary: null },
  }));
}

export function storedCIPartialGitHubSeed(seed: Record<string, unknown>, target: StoredCITarget): Json {
  targetKey(target);
  const repo = seed[target.repo] as Json | undefined;
  if (repo === undefined) throw new Error(`fake GitHub seed omits repository ${target.repo}`);
  return {
    ...seed,
    [target.repo]: {
      ...repo,
      check_runs: {
        ...(repo.check_runs as Json | undefined),
        [target.sha]: partialRuns(target).map((run) => ({
          ...run,
          check_suite_id: partialFirstID,
        })),
      },
    },
  };
}

async function recordedRuns(rig: StoredCIBackfillRig, target: StoredCITarget): Promise<string[]> {
  // targetKey checks both SQL literals before this query. Read back the real intake's rows, not
  // the backfill's publish count or a seed that wrote the rows itself.
  const rows = await psql(rig.databaseUrl, `select check_run_id, conclusion from ci_check_runs
    where lower(repo) = lower('${target.repo}') and head_sha = '${target.sha}' order by check_run_id`);
  return rows === "" ? [] : rows.split("\n");
}

/** Run the actual candidate binary against a migrated fixture where the candidate's CI intake is
 *  running on this NATS. The fixture must have applied ci-lane activate more than 10 minutes ago
 *  by the database clock and learned the target as an open PR through its usual PR intake. */
export async function runStoredCIBackfill(
  rig: StoredCIBackfillRig,
  target: StoredCITarget,
  which: keyof typeof storedCICases
) {
  const key = targetKey(target);
  storedCIFixtureURL(rig.githubUrl, "http:");
  storedCIFixtureURL(rig.natsUrl, "nats:");
  storedCIFixtureURL(rig.databaseUrl, "postgres:", "postgresql:");
  if (!isAbsolute(rig.binary) || !isAbsolute(rig.cwd)) {
    throw new Error("stored CI requires an absolute binary and working directory");
  }
  if (!rig.owners.some((owner) => owner.toLowerCase() === target.repo.split("/")[0]?.toLowerCase())) {
    throw new Error(`ci-backfill needs a --steady-hour reading for ${target.repo}'s owner`);
  }
  const lane = await psql(rig.databaseUrl, `select case
    when op <> 'activate' then 'suspended'
    when clock_timestamp() <= recorded_at + interval '10 minutes' then 'too recent'
    else 'ready' end from ci_lane_controls order by generation desc limit 1`);
  if (lane !== "ready") {
    throw new Error(`ci-backfill needs the fixture CI lane active for more than 10 minutes by the database clock (lane: ${lane || "not activated"})`);
  }
  const heads = await psql(rig.databaseUrl, `select count(*) from pull_request_heads where state = 'open'
    and lower(repo) = lower('${target.repo}') and head_sha = '${target.sha}' and number = ${target.pull}`);
  if (heads !== "1") {
    throw new Error(`ci-backfill requires one open fixture pull request at ${key}, found ${heads || "no count"}`);
  }
  if ((await recordedRuns(rig, target)).length !== 0) throw new Error(`ci-backfill target ${key} already holds check runs`);
  const status = storedCICases[which];
  const faults: Json[] = [];
  const checkRunsPath = `/repos/${target.repo}/commits/${target.sha}/check-runs`;
  if (which === "partial") {
    if (rig.githubSeed === undefined) throw new Error("partial stored CI case needs the fixture's GitHub repository seed");
    await githubFixture(rig.githubUrl, "PUT", "repos", storedCIPartialGitHubSeed(rig.githubSeed, target));
    faults.push({
      key, route: "check_runs", count: 1, status: 200,
      body: { total_count: 101, check_runs: partialRuns(target).slice(0, 100) },
      headers: { ...rateHeaders, Link: `<${new URL(`${checkRunsPath}?filter=all&per_page=100&page=2`, rig.githubUrl)}>; rel="next"` },
    });
  }
  faults.push({
    key, route: "check_runs", count: 1, status,
    headers: status === 429 ? { ...rateHeaders, "Retry-After": "60" } : rateHeaders,
    body: status === 429 ? { message: "You have exceeded a secondary rate limit." } : undefined,
  });
  await githubFixture(rig.githubUrl, "PUT", "rate_limit", { core_reset_after_s: 3600 });
  await githubFixture(rig.githubUrl, "PUT", "requests");
  await githubFixture(rig.githubUrl, "PUT", "faults", faults);
  const child = Bun.spawn(
    [rig.binary, "ci-backfill", ...rig.owners.flatMap((owner) => ["--steady-hour", `${owner}=0`])],
    {
      cwd: rig.cwd,
      env: {
        HOME: "/nonexistent",
        DATABASE_URL: rig.databaseUrl,
        DISPATCH_APP_CLIENT_ID: rig.appClientId,
        DISPATCH_APP_PEM_B64: rig.appPem,
        DISPATCH_GITHUB_API_BASE: rig.githubUrl,
        NATS_URLS: rig.natsUrl,
        XDG_CONFIG_HOME: "/nonexistent",
        XDG_DATA_HOME: "/nonexistent",
      },
      stdout: "pipe",
      stderr: "pipe",
      timeout: rig.timeoutMs ?? 90_000,
      killSignal: "SIGKILL",
    }
  );
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  if (code !== 1 || !stderr.includes(`ci-backfill: ${target.repo} ${target.sha}: read the check_runs:`) ||
      !stdout.includes("heads still not whole") || (status === "never" && !stderr.includes("deadline exceeded"))) {
    throw new Error(`ci-backfill did not finish the expected failed check-runs read at ${key} (exit ${code}):\n${stdout}${stderr}`);
  }
  let requests: JsonObject[];
  const until = performance.now() + 2_000;
  // The writer sees its timeout before the fake necessarily logs the connection being closed.
  for (;;) {
    requests = (await githubLog(rig.githubUrl)).filter(
      (call) => call.route === "check_runs" && call.key === key
    );
    if (
      status !== "never" || requests.every((call) => call.t1 !== 0) || performance.now() >= until
    ) break;
    await Bun.sleep(25);
  }
  const failed = requests.at(-1);
  const partial = which === "partial";
  if (requests.length !== (partial ? 2 : 1) || failed?.method !== "GET" || failed.fault !== true ||
      failed.page !== (partial ? 2 : 1) || failed.status !== (status === "never" ? 0 : status) ||
      (status === "never" && (failed.aborted !== true || !(Number(failed.t1) > Number(failed.t0)))) ||
      (partial && (requests[0]?.status !== 200 || requests[0]?.page !== 1))) {
    throw new Error(`ci-backfill did not receive the exact planted ${status} fault at ${key}: ${JSON.stringify(requests)}`);
  }
  const stored = await recordedRuns(rig, target);
  const want = partial ? Array.from({ length: 100 }, (_, i) => `${partialFirstID + i}|success`) : [];
  if (stored.join("\n") !== want.join("\n")) {
    throw new Error(`ci-backfill stored the wrong runs at ${key}: ${JSON.stringify(stored)}, expected ${JSON.stringify(want)}`);
  }
  await githubFixture(rig.githubUrl, "PUT", "faults", []);
  return { code, stdout, stderr, requests, stored };
}
