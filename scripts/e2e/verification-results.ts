import { join } from "node:path";
import type {
  CheckBasis,
  CheckBlock,
  CheckResult,
  CheckResultRecorded,
  IssuePullRequestAttributionEventPayload,
} from "@legion/contracts";
import { pullRequestIdOf } from "@legion/dispatch-e2e/fake-github-ids";
import { jetstreamManager } from "@nats-io/jetstream";
import { connect } from "@nats-io/transport-node";
import {
  awaitDeliveryIntake,
  type DispatchRun,
  devSignIn,
  dispatchCall,
  type Json,
  note,
  psql,
  psqlTarget,
  publishPullRequestEnvelope,
  publishRoleHolders,
  reportCase,
  repositoryIdOf,
  runDispatchCommand,
} from "./lib/dispatch-results-rig";

const [dispatchUrl, natsUrl, githubUrl] = process.argv.slice(2);
const agentToken = process.env.VERIFICATION_RESULTS_E2E_AGENT_TOKEN ?? "";
const databaseUrl = process.env.VERIFICATION_RESULTS_E2E_DATABASE_URL ?? "";
if (
  dispatchUrl === undefined ||
  natsUrl === undefined ||
  githubUrl === undefined ||
  !agentToken ||
  !databaseUrl
) {
  process.stderr.write(
    "usage: VERIFICATION_RESULTS_E2E_AGENT_TOKEN=<token> VERIFICATION_RESULTS_E2E_DATABASE_URL=<dsn> bun verification-results.ts <dispatch-url> <nats-url> <fake-github-url>\n"
  );
  process.exit(2);
}
const origin = new URL(dispatchUrl).origin;

const headWaitMs = 30_000;
const intakeBindWaitMs = 60_000;
const pollMs = 250;

const person = "alice";
const session = "verification-results-e2e";
const repo = "acme/verification-live";
const hiddenRepo = "acme/verification-hidden";
const sweepRepo = "acme/verification-sweep";
const repositoryIds: Readonly<Record<string, number>> = {
  [hiddenRepo]: 257_001,
  [repo]: 256_001,
  [sweepRepo]: 258_001,
};

const heldCommits = {
  comparedHeadA: "a1".repeat(20),
  comparedHeadA2: "a2".repeat(20),
  comparedHeadA3: "a3".repeat(20),
  comparedMergedHead: "a4".repeat(20),
  comparedMergeCommit: "a5".repeat(20),
  comparedOnMain: "a6".repeat(20),
  comparedApart: "a7".repeat(20),
  comparedNamed: "a8".repeat(20),
  comparedLandingHead: "a9".repeat(20),
  comparedLandingMerge: "ab".repeat(20),
  attributionBranch: "c1".repeat(20),
  attributionBranchMoved: "c2".repeat(20),
  attributionBody: "c3".repeat(20),
  attributionLinkOverBranch: "c4".repeat(20),
  attributionLinkOverTitle: "c5".repeat(20),
  attributionStoredOpen: "c6".repeat(20),
  attributionStoredMerged: "c7".repeat(20),
};

const commits = {
  ...heldCommits,
  mainHead: "7".repeat(40),
  hidden: "8".repeat(40),
  sweepMainHead: "6".repeat(40),
};

const nats = await connect({ name: "verification-results", servers: natsUrl });

function asSession(method: string, path: string, body?: Json): Promise<unknown> {
  const headers = { Authorization: `Bearer ${agentToken}` };
  const payload =
    body === undefined ? undefined : { ...body, actor: { id: session, kind: "session" } };
  return dispatchCall(dispatchUrl, method, path, headers, payload);
}

function setupFailed(step: string, error: unknown): never {
  process.stderr.write(`setup ${step} failed: ${error instanceof Error ? error.message : error}\n`);
  process.exit(2);
}

const personCookie = await devSignIn(dispatchUrl, person).catch((error: unknown) =>
  setupFailed("sign-in", error)
);

function asPerson(method: string, path: string, body?: Json): Promise<unknown> {
  return dispatchCall(dispatchUrl, method, path, { Cookie: personCookie, Origin: origin }, body);
}

function issuePath(key: string): string {
  return `/api/v2/issues/${encodeURIComponent(key)}`;
}

async function checkOf(key: string, blockID: string, at?: string): Promise<CheckBlock> {
  const query = new URLSearchParams({ check: blockID, ...(at === undefined ? {} : { at }) });
  const body = (await asSession(
    "GET",
    `${issuePath(key)}/checks?${query}`
  )) as { items: CheckBlock[] };
  const found = body.items.find((check) => check.block_id === blockID);
  if (found === undefined) throw new Error(`${key} has no check ${blockID}`);
  return found;
}

function answerWord(stands: { answer: string; reason?: string }): string {
  const reason = stands.reason ?? "";
  return reason === "" ? stands.answer : `${stands.answer}:${reason}`;
}

function standsOf(result: CheckResult): string {
  const stands = result.commit_stands;
  return stands === undefined ? "unset" : answerWord(stands);
}

async function commitStandsAt(key: string, blockID: string, commit: string): Promise<string> {
  const rows = (await checkOf(key, blockID)).results ?? [];
  const result = rows.find((row) => row.commit_sha === commit);
  return result === undefined ? "absent" : standsOf(result);
}

async function passStandsOf(key: string, blockID: string): Promise<string> {
  const pass = (await checkOf(key, blockID)).pass_stands;
  const from = [
    ...(pass.roles ?? []),
    ...(pass.no_role === true ? ["a session with no role of the issue"] : []),
  ];
  return from.length === 0 ? pass.answer : `${pass.answer} (${from.join(", ")})`;
}

async function awaitCommitStands(
  key: string,
  blockID: string,
  commit: string,
  want: string
): Promise<string> {
  const deadline = Date.now() + headWaitMs;
  let seen = await commitStandsAt(key, blockID, commit);
  while (seen !== want && Date.now() < deadline) {
    await Bun.sleep(pollMs);
    seen = await commitStandsAt(key, blockID, commit);
  }
  return seen;
}

async function record(key: string, input: Json): Promise<CheckResultRecorded> {
  return (await asSession("POST", `${issuePath(key)}/results`, {
    negative_control: "Broke what the check proves and the run failed.",
    verdict: "pass",
    ...input,
  })) as CheckResultRecorded;
}

const baseCommits: Readonly<Record<string, Readonly<Record<string, string>>>> = {
  [repo]: { main: commits.mainHead, "release/old": commits.comparedMergeCommit },
  [sweepRepo]: { main: commits.sweepMainHead },
};

function baseCommitOf(repository: string, ref: string): string {
  const commit = baseCommits[repository]?.[ref];
  if (commit === undefined) {
    throw new Error(`the fixture names no base for ${repository}:${ref}`);
  }
  return commit;
}

function pullRequestEnvelope(
  payload: Record<string, string> & { repo: string }
): Record<string, string> {
  const { number, repo: repository } = payload;
  if (number === undefined || !/^[1-9][0-9]*$/.test(number))
    throw new Error(`the fixture names no pull request number: ${JSON.stringify(number)}`);
  const id = repositoryIdOf(repositoryIds, repository);
  return {
    base_sha: payload.base_sha ?? baseCommitOf(repository, payload.base_ref ?? "main"),
    ...payload,
    pull_repository_id: String(id),
    pull_request_id: String(pullRequestIdOf(id, Number(number))),
  };
}

async function publishPullRequest(
  payload: Record<string, string> & { repo: string },
  eventID?: string
): Promise<Record<string, string>> {
  const envelope = pullRequestEnvelope(payload);
  await publishPullRequestEnvelope(
    nats,
    payload.repo,
    envelope,
    "verification-results-pr",
    eventID
  );
  return envelope;
}

function basisOf(basis: CheckBasis): string {
  const learned =
    basis.learned_at === undefined ? "" : ` (${basis.learned_at.kind} ${basis.learned_at.at})`;
  if (basis.kind === "branch") return `branch ${basis.branch ?? "unnamed"}${learned}`;
  const number = basis.pull_request === undefined ? "" : ` of pull request #${basis.pull_request}`;
  return `${basis.kind} ${(basis.commit ?? "").slice(0, 12)}${number}${learned}`;
}

function comparedOf(check: CheckBlock): string {
  const bases = check.compared_with ?? [];
  if (bases.length > 0) return bases.map(basisOf).join(", ");
  return `nothing: ${check.compared_nothing ?? "no reason"}`;
}

const dispatchCommandInput = process.env.VERIFICATION_RESULTS_E2E_DISPATCH_CLI ?? "";

const dispatchCommand =
  dispatchCommandInput === ""
    ? join(import.meta.dir, "../../packages/envoy-client/bin/dispatch.ts")
    : dispatchCommandInput;

async function runDispatch(argv: readonly string[]): Promise<DispatchRun> {
  return runDispatchCommand([process.execPath, dispatchCommand], argv, {
    session,
    token: agentToken,
    url: dispatchUrl,
  });
}

async function resultsCommand(key: string, at?: string): Promise<string> {
  const run = await runDispatch([
    "results",
    "--issue",
    key,
    ...(at === undefined ? [] : ["--at", at]),
  ]);
  if (run.code !== 0) {
    throw new Error(`dispatch results --issue ${key} exited ${run.code}: ${run.stderr.trim()}`);
  }
  return run.stdout;
}

function commandHeadLines(printed: string): string[] {
  return printed.split("\n").filter((line) => line.startsWith("- "));
}

function sql(statement: string): Promise<string> {
  return psql(databaseUrl, statement);
}

async function storedHead(number: number): Promise<string> {
  const row = await psql(
    databaseUrl,
    `select coalesce(issue_key, 'nobody'), attribution_source, state, head_sha, attribution_rule
     from pull_request_heads where repo = '${repo}' and number = ${number}`
  );
  if (row === "") return "absent";
  const [issue, source, state, head, rule] = row.split("|");
  return `${issue} by ${source} (${state} at ${String(head).slice(0, 12)}, rule ${rule})`;
}

async function awaitStoredHead(number: number, want: string): Promise<string> {
  const deadline = Date.now() + headWaitMs;
  let seen = await storedHead(number);
  while (seen !== want && Date.now() < deadline) {
    await Bun.sleep(pollMs);
    seen = await storedHead(number);
  }
  return seen;
}

async function judgedRule(number: number): Promise<string> {
  return awaitSQL(
    `select attribution_rule from pull_request_heads where repo = '${repo}' and number = ${number}`,
    (value) => value !== ""
  );
}

async function issueOf(key: string): Promise<Json> {
  return (await asSession("GET", `${issuePath(key)}?include=pull_request`)) as Json;
}

async function eventsOf<Payload>(key: string): Promise<{ type: string; payload: Payload }[]> {
  const { items, total } = (await asSession("GET", `${issuePath(key)}/events?limit=200`)) as {
    items: { type: string; payload: Payload }[];
    total: number;
  };
  requireProof(
    items.length === total,
    `one page holds ${items.length} of ${key}'s ${total} events`
  );
  return items;
}

async function attributionMoves(key: string): Promise<string[]> {
  const events = await eventsOf<{
    number: number;
    from: string | null;
    to: string | null;
    source: string;
  }>(key);
  return events
    .filter((event) => event.type === "issue.pull_request_attribution_changed")
    .map(
      (event) =>
        `#${event.payload.number} ${event.payload.from ?? "nobody"} → ${event.payload.to ?? "nobody"} by ${event.payload.source}`
    );
}

async function awaitAttributionMoves(key: string, want: number): Promise<string[]> {
  const deadline = Date.now() + headWaitMs;
  let seen = await attributionMoves(key);
  while (seen.length < want && Date.now() < deadline) {
    await Bun.sleep(pollMs);
    seen = await attributionMoves(key);
  }
  return seen;
}

const caseNames = [
  "k-compared-commit-the-bases-each-check-names",
  "k-attribution-what-decides-a-pull-request-issue",
  "k-explicit-trailer-ownership",
  "k-quoted-evidence-moves-nothing",
] as const;

const selectedCases: readonly string[] = (process.env.VERIFICATION_RESULTS_E2E_CASES ?? "")
  .split(",")
  .map((name) => name.trim())
  .filter((name) => name !== "");
const results: { name: string; ok: boolean }[] = [];

async function runCase(
  name: (typeof caseNames)[number],
  body: () => Promise<string | undefined>
): Promise<void> {
  if (selectedCases.length > 0 && !selectedCases.includes(name)) {
    console.log(`not selected ${name}`);
    return;
  }
  console.log(`== ${name}`);
  let failure: string | undefined;
  try {
    failure = await body();
  } catch (error) {
    failure = error instanceof Error ? error.message : String(error);
  }
  results.push({ name, ok: failure === undefined });
  reportCase(name);
  console.log(failure === undefined ? `ok ${name}` : `FAIL ${name}: ${failure}`);
}

function summarise(): never {
  const failed = results.filter((result) => !result.ok).map((result) => result.name);
  const declared: readonly string[] = caseNames;
  const unknown = selectedCases.filter((name) => !declared.includes(name));
  if (unknown.length > 0) {
    console.log(
      `   VERIFICATION_RESULTS_E2E_CASES names a case this driver does not declare: ${unknown.join(", ")}`
    );
  }
  console.log(
    `summary: ${results.length - failed.length} ok, ${failed.length} FAIL${failed.length === 0 ? "" : ` (${failed.join(", ")})`}${unknown.length === 0 ? "" : `, ${unknown.length} not a case (${unknown.join(", ")})`}`
  );
  void nats.close();
  process.exit(failed.length === 0 && unknown.length === 0 ? 0 : 1);
}

interface FakePullRequest {
  readonly head_repo: string;
  readonly head_sha: string;
  readonly merged: boolean;
  readonly state: string;
  readonly title: string;
  readonly base_ref?: string;
  readonly base_sha?: string;
  readonly head_ref?: string;
  readonly merge_commit_sha?: string;
  readonly merged_at?: string;
  readonly body?: string;
  readonly messages?: readonly string[];
  readonly author?: string;
  readonly created_at?: string;
  readonly updated_at?: string;
  readonly labels?: readonly string[];
}

const githubPulls: Record<string, FakePullRequest> = {};
const githubCommitPulls: Record<string, readonly number[]> = {};
const sweepGithubPulls: Record<string, FakePullRequest> = {};

function pullsWithBases(
  repository: string,
  pulls: Readonly<Record<string, FakePullRequest>>
): Record<string, FakePullRequest & { readonly base_sha: string }> {
  return Object.fromEntries(
    Object.entries(pulls).map(([number, pull]) => [
      number,
      { ...pull, base_sha: pull.base_sha ?? baseCommitOf(repository, pull.base_ref ?? "main") },
    ])
  );
}

async function seedRepositories(
  pulls: Record<string, FakePullRequest>,
  commitPulls: Record<string, readonly number[]> = {},
  sweepPulls: Record<string, FakePullRequest> = {}
): Promise<void> {
  Object.assign(githubPulls, pulls);
  Object.assign(githubCommitPulls, commitPulls);
  Object.assign(sweepGithubPulls, sweepPulls);
  const seeded = await fetch(new URL("/__fixture/repos", githubUrl), {
    body: JSON.stringify({
      [repo]: {
        actions: "read",
        branch_commits: {
          main: [commits.comparedOnMain, commits.mainHead, commits.comparedLandingMerge],
          "release/old": [commits.comparedMergeCommit],
          [commits.comparedLandingHead]: [commits.comparedMergeCommit],
          [commits.comparedOnMain]: [commits.comparedLandingMerge],
        },
        commits: Object.values(heldCommits),
        commit_pulls: githubCommitPulls,
        contents: "read",
        database_id: repositoryIdOf(repositoryIds, repo),
        default_branch: "main",
        installation_id: 256,
        pull_requests: "read",
        pulls: pullsWithBases(repo, githubPulls),
      },
      [hiddenRepo]: {
        contents: "read",
        database_id: repositoryIdOf(repositoryIds, hiddenRepo),
        installation_id: 257,
        installation_missing: true,
      },
      [sweepRepo]: {
        actions: "read",
        branch_commits: { main: [commits.sweepMainHead] },
        contents: "read",
        database_id: repositoryIdOf(repositoryIds, sweepRepo),
        default_branch: "main",
        installation_id: 258,
        pull_requests: "read",
        pulls: pullsWithBases(sweepRepo, sweepGithubPulls),
        workflows: [".github/workflows/deploy.yml", ".github/workflows/checks.yml"],
      },
    }),
    headers: { "Content-Type": "application/json" },
    method: "PUT",
  }).catch((error: unknown) => setupFailed("fake GitHub seed", error));
  if (!seeded.ok) setupFailed("fake GitHub seed", `${seeded.status} ${await seeded.text()}`);
}

await seedRepositories({});

for (const [key, name, defaultRepo] of [
  ["VRF", "Verification results", repo],
  ["VRH", "Verification results, unreadable repository", hiddenRepo],
  ["VRS", "Verification results, separate repository", sweepRepo],
] as const) {
  await asPerson("POST", "/api/v2/projects", { key, name }).catch((error: unknown) =>
    setupFailed(`project ${key}`, error)
  );
  await asPerson("PATCH", `/api/v2/projects/${key}`, {
    default_repository: defaultRepo,
  }).catch((error: unknown) => setupFailed(`default repository ${defaultRepo} of ${key}`, error));
}

await awaitDeliveryIntake(nats, intakeBindWaitMs, pollMs).catch((error: unknown) =>
  setupFailed("the delivery intake's bind", error)
);

async function seedIssue(
  project: string,
  title: string,
  checks: string,
  parent?: string
): Promise<string> {
  const issue = (await asPerson("POST", "/api/v2/issues", {
    force: true,
    parent,
    project,
    spec: `${title}.\n\n:::requirement{#r1}\nThe proof records a result against a check that serves this.\n:::\n`,
    title,
  })) as Json;
  const key = String(issue.key);
  await asSession("POST", `${issuePath(key)}/artifacts`, {
    content: `How ${key} is proved.\n\n${checks.replaceAll("%KEY%", key)}`,
    name: "verification.md",
  });
  await publishRoleHolders(dispatchUrl, agentToken, key, { tester: session });
  return key;
}

function checkFor(id: string, what: string): string {
  return `:::check{#${id} serves="dispatch://%KEY%/spec#b-r1" surface="cli" run="bash scripts/e2e/verification-results.sh"}\n${what}\n:::\n`;
}

console.log(
  `setup: person ${person}; session ${session}; repositories ${repo}, ${hiddenRepo} and ${sweepRepo}; dispatch command ${dispatchCommand}; cases ${selectedCases.length === 0 ? "all" : selectedCases.join(", ")}.`
);

await runCase("k-compared-commit-the-bases-each-check-names", async () => {
  const basesIssue = await seedIssue(
    "VRF",
    "The bases each check compares its results with",
    `:::check{#before serves="dispatch://%KEY%/spec#b-r1" surface="cli" run="bash scripts/e2e/verification-results.sh"}
A before-merge result is compared with the head of every pull request of this issue.
:::

:::check{#after when="after_merge" surface="api" run="curl the production route"}
An after-merge result is compared with the latest merge of the work into the default branch.
:::

:::check{#branch when="default_branch" surface="api" run="curl the production route"}
A default-branch result is compared with the default branch alone.
:::
`
  );
  const openPulls = [
    { head: commits.comparedHeadA, number: 21, ref: `legion/${basesIssue}` },
    { head: commits.comparedHeadA2, number: 22, ref: `legion/${basesIssue}-follow-up` },
  ];
  for (const pull of openPulls) {
    await publishPullRequest({
      action: "opened",
      base_ref: "main",
      body: `Proves ${basesIssue}.`,
      head_ref: pull.ref,
      head_repo: repo,
      head_sha: pull.head,
      kind: "pr",
      merged: "false",
      number: String(pull.number),
      repo,
      title: `${basesIssue} pull request #${pull.number}`,
      updated_at: new Date(Date.now() - 60_000).toISOString(),
      url: `https://github.com/${repo}/pull/${pull.number}`,
    });
  }
  const mergedAt = new Date().toISOString();
  await publishPullRequest({
    action: "closed",
    base_ref: "release/old",
    body: `Proves ${basesIssue}.`,
    head_ref: `legion/${basesIssue}-merged`,
    head_repo: repo,
    head_sha: commits.comparedMergedHead,
    kind: "pr",
    merge_commit_sha: commits.comparedMergeCommit,
    merged_at: mergedAt,
    merged: "true",
    state: "closed",
    number: "23",
    repo,
    title: `${basesIssue} merged pull request #23`,
    updated_at: new Date(Date.now() - 60_000).toISOString(),
    url: `https://github.com/${repo}/pull/23`,
  });
  await publishPullRequest({
    action: "closed",
    base_ref: "main",
    body: "Land the release branch.",
    head_ref: "release/old",
    head_repo: repo,
    head_sha: commits.comparedLandingHead,
    kind: "pr",
    merge_commit_sha: commits.comparedLandingMerge,
    merged_at: mergedAt,
    merged: "true",
    state: "closed",
    number: "24",
    repo,
    title: "Land the release branch",
    updated_at: mergedAt,
    url: `https://github.com/${repo}/pull/24`,
  });
  note(`${basesIssue} has pull requests #21 and #22 open, and #23 merged into release/old`);

  for (const commit of [commits.comparedHeadA, commits.comparedHeadA2, commits.comparedApart]) {
    await record(basesIssue, {
      check: "before",
      commit,
      observed: "the pre-merge run passed",
      run: "bash scripts/e2e/verification-results.sh",
      surface: "cli",
    });
  }
  for (const check of ["after", "branch"]) {
    await record(basesIssue, {
      check,
      commit: commits.comparedOnMain,
      observed: "the production route answered",
      run: "curl the production route",
      surface: "api",
    });
  }
  await awaitSQL(
    `select count(*) from pull_request_heads where repo = ${sqlText(repo)} and number between 21 and 24`,
    (stored) => stored === "4"
  );
  const releasePull = await proofHead(23);
  if (
    releasePull.base_ref !== "release/old" ||
    releasePull.base_sha !== commits.comparedMergeCommit
  ) {
    return `#23 is stored on ${releasePull.base_ref} at ${releasePull.base_sha}, want release/old at ${commits.comparedMergeCommit}`;
  }
  const atOwnHead = await awaitCommitStands(
    basesIssue,
    "before",
    commits.comparedHeadA2,
    "at_basis"
  );
  if (atOwnHead !== "at_basis") return `the result at A2 stands ${atOwnHead} before any read`;

  const printed = await resultsCommand(basesIssue);
  for (const line of commandHeadLines(printed)) note(`dispatch results: ${line}`);
  const wantedLines = [
    "Compared with the heads of 2 open pull requests",
    `  - #21 at ${commits.comparedHeadA} (`,
    `  - #22 at ${commits.comparedHeadA2} (`,
    `- after (after_merge). Compared with branch main, merged at ${commits.comparedLandingMerge}. A pass stands: yes`,
    `- branch (default_branch). Compared with branch main, merged at ${commits.comparedLandingMerge}.`,
  ];
  for (const wanted of wantedLines) {
    if (!printed.includes(wanted)) return `the command named no ${wanted}`;
  }
  if (printed.includes(`branch release/old, merged at ${commits.comparedMergeCommit}`)) {
    return "the command still compares with the release branch instead of only its landing";
  }

  const before = await checkOf(basesIssue, "before");
  note(`the API's before check compares with ${comparedOf(before)}`);
  const bases = before.compared_with ?? [];
  const heads = new Map(bases.map((basis) => [basis.pull_request, basis]));
  const wantedBases = [
    [21, commits.comparedHeadA, false],
    [22, commits.comparedHeadA2, false],
    [23, commits.comparedMergedHead, true],
  ] as const;
  for (const [number, commit, merged] of wantedBases) {
    const basis = heads.get(number);
    if (
      basis?.kind !== "pull_request" ||
      (basis.repo ?? repo) !== repo ||
      basis.commit !== commit ||
      (basis.merged ?? false) !== merged
    ) {
      return `compared_with is missing basis ${repo}#${number}@${commit} (merged=${merged}); got ${JSON.stringify(bases)}`;
    }
    if (basis.learned_at === undefined) {
      return `the basis of pull request #${number} says no time Dispatch learned it`;
    }
  }
  if (bases.length !== 3 || heads.size !== 3) {
    return `compared_with must be exactly the three expected bases; got ${JSON.stringify(bases)}`;
  }
  const subjects = before.pass_stands.subjects ?? [];
  for (const [number, commit, merged] of wantedBases) {
    if (
      !merged &&
      !subjects.some(
        ({ basis }) =>
          basis.kind === "pull_request" &&
          (basis.repo ?? repo) === repo &&
          basis.pull_request === number &&
          basis.commit === commit
      )
    ) {
      return `pass_stands.subjects is missing open subject ${repo}#${number}@${commit}; got ${JSON.stringify(subjects)}`;
    }
  }
  for (const { basis } of subjects) {
    if (
      !wantedBases.some(
        ([number, commit, merged]) =>
          !merged &&
          basis.kind === "pull_request" &&
          (basis.repo ?? repo) === repo &&
          basis.pull_request === number &&
          basis.commit === commit
      )
    ) {
      return `pass_stands.subjects contains unexpected subject ${basis.repo}#${basis.pull_request}@${basis.commit}; only the two open heads are subjects`;
    }
  }
  if (subjects.length !== 2) {
    return `pass_stands.subjects must contain exactly the two open subjects; got ${JSON.stringify(subjects)}`;
  }
  for (const [commit, number] of [
    [commits.comparedHeadA, 21],
    [commits.comparedHeadA2, 22],
  ] as const) {
    const result = (before.results ?? []).find((row) => row.commit_sha === commit);
    const stands = result === undefined ? "absent" : standsOf(result);
    const stood = result?.commit_stands?.basis;
    note(
      `the result at ${commit.slice(0, 12)} stands ${stands}, at ${stood === undefined ? "no basis" : basisOf(stood)}`
    );
    if (stands !== "at_basis" || stood?.pull_request !== number) {
      return `the result at ${commit.slice(0, 12)} stands ${stands}, want at_basis at the head of #${number}`;
    }
  }
  note(
    "each result stands at its own pull request's head, so a read naming one head alone fails this control"
  );
  const apart = await commitStandsAt(basesIssue, "before", commits.comparedApart);
  note(
    `the result at ${commits.comparedApart.slice(0, 12)}, which heads no pull request, stands ${apart}`
  );
  if (apart !== "other_commit") return `the result at the unrelated commit stands ${apart}`;

  const after = await checkOf(basesIssue, "after");
  note(`the API's after_merge check compares with ${comparedOf(after)}`);
  const branches = (after.compared_with ?? []).map(
    (basis) => `branch ${basis.branch}, merged at ${basis.merge_commit}`
  );
  if (branches.join(", ") !== `branch main, merged at ${commits.comparedLandingMerge}`) {
    return `the after_merge check compares with ${comparedOf(after)}`;
  }
  const merged = (after.results ?? []).find((row) => row.commit_sha === commits.comparedOnMain);
  const mergedStands = merged === undefined ? "absent" : standsOf(merged);
  const mergedBasis = merged?.commit_stands?.basis;
  if (
    mergedStands !== "at_basis" ||
    mergedBasis?.branch !== "main" ||
    mergedBasis.merge_commit !== commits.comparedLandingMerge
  ) {
    return `the after_merge result stands ${mergedStands} at ${JSON.stringify(mergedBasis)}, want the landing on main`;
  }
  note(`the after_merge result stands at ${basisOf(mergedBasis)}, the landing on main`);

  const branchCheck = await checkOf(basesIssue, "branch");
  note(`the API's default_branch check compares with ${comparedOf(branchCheck)}`);
  if ((branchCheck.compared_with ?? []).map((basis) => basis.branch).join(", ") !== "main") {
    return `the default_branch check compares with ${comparedOf(branchCheck)}`;
  }

  for (const [named, what] of [
    [commits.comparedHeadA, "A, the first pull request's head"],
    [commits.comparedNamed, "B, a commit no result is at"],
  ] as const) {
    const printedAt = await resultsCommand(basesIssue, named);
    for (const line of commandHeadLines(printedAt))
      note(`dispatch results --at ${named.slice(0, 12)}: ${line}`);
    if (!printedAt.includes(`the commit you named, ${named}`)) {
      return `the command with --at ${what} named another basis`;
    }
    for (const blockID of ["before", "after", "branch"]) {
      const check = await checkOf(basesIssue, blockID, named);
      const bases = (check.compared_with ?? []).map((basis) => `${basis.kind} ${basis.commit}`);
      if (bases.join(", ") !== `named ${named}`) {
        return `?at=${what}: check ${check.block_id} compares with ${comparedOf(check)}`;
      }
      for (const result of check.results ?? []) {
        const stands = standsOf(result);
        const wanted = result.commit_sha === named ? "at_basis" : "other_commit";
        if (stands !== wanted) {
          return `?at=${what}: the result at ${result.commit_sha.slice(0, 12)} stands ${stands}, want ${wanted}`;
        }
      }
    }
    note(
      `with ${what} named, every check compares with that commit alone, and every result elsewhere reads at another commit`
    );
  }

  const movedAt = new Date(Date.now() + 60_000).toISOString();
  await publishPullRequest({
    action: "synchronize",
    base_ref: "main",
    body: `Proves ${basesIssue}.`,
    head_ref: `legion/${basesIssue}`,
    head_repo: repo,
    head_sha: commits.comparedHeadA3,
    kind: "pr",
    merged: "false",
    number: "21",
    repo,
    title: `${basesIssue} pull request #21`,
    updated_at: movedAt,
    url: `https://github.com/${repo}/pull/21`,
  });
  const movedTo = await awaitCommitStands(
    basesIssue,
    "before",
    commits.comparedHeadA,
    "other_commit"
  );
  if (movedTo !== "other_commit") return `after the event the result at A stands ${movedTo}`;
  const afterMove = await checkOf(basesIssue, "before");
  note(`after the event the before check compares with ${comparedOf(afterMove)}`);
  const moved = (afterMove.compared_with ?? []).find((basis) => basis.pull_request === 21);
  if (moved?.commit !== commits.comparedHeadA3) {
    return `the basis of pull request #21 is ${JSON.stringify(moved)}, want A3`;
  }
  if (moved.learned_at?.kind !== "updated_at") {
    return `the basis of pull request #21 was learned ${JSON.stringify(moved.learned_at)}, want the pull request's update time`;
  }
  if (Date.parse(moved.learned_at.at) !== Date.parse(movedAt)) {
    return `the basis names ${moved.learned_at.at}, want the event's own update time ${movedAt}`;
  }
  note(
    `the basis of #21 names A3 at the event's own update time ${movedAt}, as the pull request's update time and not as a read of Dispatch's`
  );

  const hiddenBases = await seedIssue(
    "VRH",
    "The bases of a check whose repository Dispatch cannot read",
    `:::check{#unreadable serves="dispatch://%KEY%/spec#b-r1" surface="cli" run="bash scripts/e2e/verification-results.sh"}
A check of an issue whose repository Dispatch cannot read compares with nothing it can name.
:::
`
  );
  await record(hiddenBases, {
    check: "unreadable",
    commit: commits.hidden,
    observed: "the pre-merge run passed",
    run: "bash scripts/e2e/verification-results.sh",
    surface: "cli",
  });
  const unreadable = await checkOf(hiddenBases, "unreadable");
  const printedHidden = await resultsCommand(hiddenBases);
  for (const line of commandHeadLines(printedHidden)) note(`dispatch results: ${line}`);
  note(`the API says the check compared with ${comparedOf(unreadable)}`);
  if (unreadable.compared_nothing !== "repository_unreadable") {
    return `the unreadable repository's check compared with ${comparedOf(unreadable)}`;
  }
  if (!printedHidden.includes("Compared with nothing: Dispatch cannot read the repository")) {
    return "the command did not say Dispatch cannot read the repository";
  }
  const passUnreadable = await passStandsOf(hiddenBases, "unreadable");
  note(`a pass of it stands: ${passUnreadable}`);
  return passUnreadable === "unknown"
    ? undefined
    : `a pass of it stands ${passUnreadable}, want unknown`;
});

await runCase("k-attribution-what-decides-a-pull-request-issue", async () => {
  const parent = await seedIssue(
    "VRF",
    "The parent whose child carries the work",
    checkFor("parent", "The parent's results are compared with the parent's own pull requests.")
  );
  const child = await seedIssue(
    "VRF",
    "The child that carries the work",
    checkFor("child", "The child's results are compared with the child's own pull request."),
    parent
  );
  const bodied = await seedIssue(
    "VRF",
    "The issue a pull request's body names",
    checkFor("body", "A pull request whose branch names no issue is credited by its body.")
  );
  const linkedOverBranch = await seedIssue(
    "VRF",
    "The issue a person linked a pull request to, against its branch",
    checkFor("link-over-branch", "A person's link to a pull request stands above its branch.")
  );
  const titled = await seedIssue(
    "VRF",
    "The issue a pull request's title names",
    checkFor("title", "A single eligible key in the title takes precedence over a body trailer.")
  );
  const linkedOverTitle = await seedIssue(
    "VRF",
    "The issue a person linked a pull request to, against its title",
    checkFor("link-over-title", "A person's link to a pull request stands above its title.")
  );
  note(
    `parent ${parent}, child ${child} of it; ${bodied}, ${linkedOverBranch}, ${titled} and ${linkedOverTitle} beside them`
  );

  for (const [issue, number] of [
    [linkedOverBranch, 43],
    [linkedOverTitle, 44],
  ] as const) {
    await asPerson("PATCH", `/api/v2/issues/${issue}`, {
      external_links: [{ url: `https://github.com/${repo}/pull/${number}` }],
    });
    note(`a person linked ${issue} to ${repo}#${number}`);
  }

  const envelopes = [
    {
      body: `This carries part of ${parent}, and ${child} is the issue it closes.`,
      head: commits.attributionBranch,
      head_ref: `legion/${child}`,
      number: 41,
      title: `${parent} and ${child}: the child's pull request`,
      want: `${child} by branch`,
      wantID: 922_187_087,
    },
    {
      body: `This one proves ${bodied}.`,
      head: commits.attributionBody,
      head_ref: "work/no-key-in-this-branch",
      number: 42,
      title: "A pull request whose title names no issue",
      want: `${bodied} by title_body`,
      wantID: 978_077_510,
    },
    {
      body: "A person linked this pull request to an issue of its own.",
      head: commits.attributionLinkOverBranch,
      head_ref: `legion/${child}`,
      number: 43,
      title: "A pull request on the child's branch that a person linked elsewhere",
      want: `${linkedOverBranch} by external_link`,
      wantID: 344_288_545,
    },
    {
      body: "A person linked this pull request too.",
      head: commits.attributionLinkOverTitle,
      head_ref: "work/no-key-in-this-one-either",
      number: 44,
      title: `${titled} is the issue this title names`,
      want: `${linkedOverTitle} by external_link`,
      wantID: 254_401_589,
    },
    {
      body: `Dispatch: ${linkedOverTitle}`,
      head: proofSHA(47),
      head_ref: "work/no-key-again",
      number: 47,
      title: `${titled}: the one issue named in the title`,
      want: `${titled} by title_body`,
      wantID: 751_495_969,
    },
  ];
  await seedRepositories(
    Object.fromEntries(
      envelopes.map((envelope) => [
        String(envelope.number),
        {
          body: envelope.body,
          head_ref: envelope.head_ref,
          head_repo: repo,
          head_sha: envelope.head,
          merged: false,
          state: "open",
          title: envelope.title,
        },
      ])
    )
  );
  for (const envelope of envelopes) {
    await publishPullRequest({
      action: "opened",
      base_ref: "main",
      body: envelope.body,
      head_ref: envelope.head_ref,
      head_repo: repo,
      head_sha: envelope.head,
      kind: "pr",
      merged: "false",
      number: String(envelope.number),
      repo,
      state: "open",
      title: envelope.title,
      updated_at: new Date(Date.now() - 60_000).toISOString(),
      url: `https://github.com/${repo}/pull/${envelope.number}`,
    });
  }
  const rule = await judgedRule(envelopes[0].number);
  note(
    `the live intake judged #${envelopes[0].number} under attribution rule ${rule}, the rule each judgement of this server stamps`
  );
  if (!/^[1-9][0-9]*$/.test(rule) || rule === "1") {
    return `#${envelopes[0].number} holds attribution rule ${rule}, no rule newer than the rule 1 of the rows the reconcile re-judges below`;
  }
  for (const envelope of envelopes) {
    const wanted = `${envelope.want} (open at ${envelope.head.slice(0, 12)}, rule ${rule})`;
    const stored = await awaitStoredHead(envelope.number, wanted);
    note(`#${envelope.number} on ${envelope.head_ref}, titled ${JSON.stringify(envelope.title)}`);
    note(`  is stored as ${stored}`);
    if (stored !== wanted) return `#${envelope.number} is stored as ${stored}, want ${wanted}`;
    const head = await proofHead(envelope.number);
    if (
      head.base_ref !== "main" ||
      head.base_sha !== commits.mainHead ||
      head.pull_repository_id !== 256_001 ||
      head.pull_request_id !== envelope.wantID
    ) {
      return `#${envelope.number} stored base ${head.base_ref}@${head.base_sha} and IDs ${head.pull_repository_id}/${head.pull_request_id}, want main@${commits.mainHead} and 256001/${envelope.wantID}`;
    }
  }
  const liveReads = await githubReads();
  if (
    envelopes.some((envelope) => (liveReads[`/repos/${repo}/pulls/${envelope.number}`] ?? 0) !== 0)
  ) {
    return "a single-PR GitHub read answered an envelope that the live intake attributes alone";
  }
  const liveHead = await proofHead(41);
  const base = await fetch(new URL(`/repos/${repo}/commits/${liveHead.base_sha}`, githubUrl));
  requireProof(base.ok, `${repo} cannot resolve stored base ${liveHead.base_sha}: ${base.status}`);
  const commit = (await base.json()) as { sha?: string };
  requireProof(commit.sha === commits.mainHead, `${repo} resolved main's base as ${commit.sha}`);
  const comparison = await fetch(
    new URL(`/repos/${repo}/compare/main...${liveHead.base_sha}`, githubUrl)
  );
  requireProof(
    comparison.ok,
    `${repo} did not compare the stored base to main: ${comparison.status}`
  );
  const { status } = (await comparison.json()) as { status?: string };
  requireProof(
    status === "identical" || status === "behind",
    `${repo} does not hold the stored base on main: ${status}`
  );
  const seededPull = await fetch(new URL(`/repos/${repo}/pulls/41`, githubUrl));
  requireProof(seededPull.ok, `${repo}#41 fixture pull read answered ${seededPull.status}`);
  const metadata = (await seededPull.json()) as {
    id?: number;
    base?: { ref?: string; sha?: string; repo?: { id?: number } };
  };
  requireProof(
    metadata.id === liveHead.pull_request_id &&
      metadata.base?.repo?.id === 256_001 &&
      metadata.base.ref === "main" &&
      metadata.base.sha === commits.mainHead,
    `${repo}#41 fixture pull read returned ${JSON.stringify({ id: metadata.id, base: metadata.base })}`
  );

  await record(child, {
    check: "child",
    commit: commits.attributionBranch,
    observed: "the child's run passed at its pull request's head",
    run: "bash scripts/e2e/verification-results.sh",
    surface: "cli",
  });
  await record(parent, {
    check: "parent",
    commit: commits.attributionBranch,
    observed: "the same commit, recorded against the parent's check",
    run: "bash scripts/e2e/verification-results.sh",
    surface: "cli",
  });
  const childCheck = await checkOf(child, "child", commits.attributionBranch);
  const childStands = (childCheck.results ?? []).map(standsOf).join(", ");
  note(
    `${child} with ?at=${commits.attributionBranch.slice(0, 12)} compares with ${comparedOf(childCheck)}, and its result stands ${childStands}`
  );
  if (childStands !== "at_basis") return `the child's results stand ${childStands}, want at_basis`;
  const childHeads = await checkOf(child, "child");
  note(`${child} compares with ${comparedOf(childHeads)}`);
  const parentHeads = await checkOf(parent, "parent");
  note(`${parent} compares with ${comparedOf(parentHeads)}`);
  if (
    !(childHeads.compared_with ?? []).some((basis) => basis.commit === commits.attributionBranch)
  ) {
    return `the child's check does not compare with its own pull request's head`;
  }
  if (
    (parentHeads.compared_with ?? []).some((basis) => basis.commit === commits.attributionBranch)
  ) {
    return `the parent's check took the child's head`;
  }
  const parentStands = await commitStandsAt(parent, "parent", commits.attributionBranch);
  note(`the parent's result at the child's head stands ${parentStands}`);
  if (parentStands !== "other_commit") return `the parent's result stands ${parentStands}`;

  await seedRepositories({
    "45": {
      head_repo: repo,
      head_sha: commits.attributionStoredOpen,
      merged: false,
      state: "open",
      title: `${child} the stored open pull request`,
    },
    "46": {
      head_repo: repo,
      head_sha: commits.attributionStoredMerged,
      merged: true,
      state: "closed",
      title: `${child} the stored merged pull request`,
    },
  });
  const stored = [
    { head: commits.attributionStoredOpen, number: 45, state: "open" },
    { head: commits.attributionStoredMerged, number: 46, state: "merged" },
  ];
  for (const row of stored) {
    await psql(
      databaseUrl,
      `insert into pull_request_heads
         (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
          title, url, attribution_rule)
       values ('${repo}', ${row.number}, '${row.head}', 'legion/${child}', 'main', '${row.state}',
          '${parent}', 'title_body', 'the stored pull request #${row.number}',
          'https://github.com/${repo}/pull/${row.number}', 1)`
    );
    note(`#${row.number} is stored ${row.state}, credited to ${parent} by title_body under rule 1`);
  }
  for (const row of stored) {
    const wanted = `${child} by title_body (${row.state} at ${row.head.slice(0, 12)}, rule ${rule})`;
    const seen = await awaitStoredHead(row.number, wanted);
    note(`the reconcile re-judged #${row.number}: ${seen}`);
    if (seen !== wanted) return `#${row.number} reads ${seen} after the reconcile, want ${wanted}`;
  }

  const parentMoves = await awaitAttributionMoves(parent, 2);
  for (const move of parentMoves) note(`${parent} records ${move}`);
  const childMoves = await awaitAttributionMoves(child, 3);
  for (const move of childMoves) note(`${child} records ${move}`);
  const wantedMoves = [
    `#45 ${parent} → ${child} by title_body`,
    `#46 ${parent} → ${child} by title_body`,
  ];
  if ([...parentMoves].sort().join("; ") !== wantedMoves.join("; ")) {
    return `${parent} records ${parentMoves.join("; ")}, want ${wantedMoves.join("; ")}`;
  }
  const wantedChild = [`#41 nobody → ${child} by branch`, ...wantedMoves];
  if ([...childMoves].sort().join("; ") !== wantedChild.join("; ")) {
    return `${child} records ${childMoves.join("; ")}, want ${wantedChild.join("; ")}`;
  }

  const pushedPull = githubPulls["41"];
  requireProof(pushedPull !== undefined, "PR41 has its seeded GitHub record before the push");
  const pushedAt = new Date().toISOString();
  await seedRepositories({
    "41": {
      ...pushedPull,
      head_sha: commits.attributionBranchMoved,
      updated_at: pushedAt,
    },
  });
  await publishPullRequest({
    action: "synchronize",
    base_ref: "main",
    body: `This carries part of ${parent}, and ${child} is the issue it closes.`,
    head_ref: `legion/${child}`,
    head_repo: repo,
    head_sha: commits.attributionBranchMoved,
    kind: "pr",
    merged: "false",
    number: "41",
    repo,
    title: `${parent} and ${child}: the child's pull request`,
    updated_at: pushedAt,
    url: `https://github.com/${repo}/pull/41`,
  });
  const wantedHead = `${child} by branch (open at ${commits.attributionBranchMoved.slice(0, 12)}, rule ${rule})`;
  const movedHead = await awaitStoredHead(41, wantedHead);
  note(`#41 after the push is stored as ${movedHead}`);
  if (movedHead !== wantedHead) return `#41 after the push is stored as ${movedHead}`;
  const afterPush = await attributionMoves(child);
  note(`${child} still records ${afterPush.length} move(s), the push among them appending none`);
  return afterPush.length === childMoves.length
    ? undefined
    : `${child} records ${afterPush.length} moves after the push, want ${childMoves.length}`;
});

function requireProof(holds: boolean, why: string): asserts holds {
  if (!holds) throw new Error(why);
}

function sqlText(text: string): string {
  return `'${text.replaceAll("'", "''")}'`;
}

function sqlTexts(texts: readonly string[]): string {
  return `array[${texts.map(sqlText).join(",")}]::text[]`;
}

let proofClock = Date.now() - 60_000;
function proofTime(): string {
  return new Date(++proofClock).toISOString();
}

function proofSHA(number: number, variant = 0): string {
  return (number * 16 + variant).toString(16).padStart(40, "0");
}

function proofPull(number: number, body: string): FakePullRequest {
  return {
    author: "octocat",
    base_ref: "main",
    body,
    created_at: new Date(Date.now() - 120_000).toISOString(),
    head_ref: "work/neutral",
    head_repo: repo,
    head_sha: proofSHA(number),
    labels: [],
    merged: false,
    messages: ["The change\n"],
    state: "open",
    title: "The change",
    updated_at: proofTime(),
  };
}

async function awaitSQL(statement: string, holds: (value: string) => boolean): Promise<string> {
  const deadline = Date.now() + headWaitMs;
  let value = await sql(statement);
  while (!holds(value) && Date.now() < deadline) {
    await Bun.sleep(pollMs);
    value = await sql(statement);
  }
  requireProof(holds(value), `SQL condition did not settle: ${statement}; last answer ${value}`);
  return value;
}

const takeDeliveryLease = "pg_advisory_lock(1280266064, hashtext('delivery-reconcile'))";

async function withoutDeliveryReconcile(body: () => Promise<void>): Promise<void> {
  const { url, env } = psqlTarget(databaseUrl);
  const child = Bun.spawn(["psql", url, "-X", "-qAt", "-v", "ON_ERROR_STOP=1"], {
    env,
    stderr: "pipe",
    stdin: "pipe",
    stdout: "pipe",
    timeout: 2 * headWaitMs,
  });
  const errors = new Response(child.stderr).text();
  const reader = child.stdout.getReader();
  try {
    child.stdin.write(
      `set statement_timeout = '30s'; select ${takeDeliveryLease}; select 'proof-lease-held';\n`
    );
    let answer = "";
    while (!answer.includes("proof-lease-held")) {
      const chunk = await reader.read();
      requireProof(!chunk.done, `psql ended before taking the delivery lease: ${answer}`);
      answer += new TextDecoder().decode(chunk.value);
    }
    await body();
  } finally {
    child.stdin.end();
    await reader.cancel();
    const code = await child.exited;
    const stderr = await errors;
    requireProof(code === 0, `delivery lease holder exited ${code}: ${stderr}`);
  }
}

interface ProofHead {
  readonly repo: string;
  readonly number: number;
  readonly issue_key: string | null;
  readonly attribution_source: string;
  readonly attribution_rule: number;
  readonly head_sha: string;
  readonly base_ref: string;
  readonly base_sha: string | null;
  readonly pull_repository_id: number | null;
  readonly pull_request_id: number | null;
  readonly state: string;
  readonly checked_at: string | null;
}

async function proofHead(number: number, repository = repo): Promise<ProofHead> {
  const row = await sql(
    `select row_to_json(h) from pull_request_heads h where repo = ${sqlText(repository)} and number = ${number}`
  );
  requireProof(row !== "", `${repository}#${number} has no stored head`);
  note(`stored head ${row}`);
  return JSON.parse(row) as ProofHead;
}

async function expectProofOwner(
  number: number,
  owner: string | null,
  repository = repo
): Promise<void> {
  const head = await proofHead(number, repository);
  requireProof(
    head.issue_key === owner,
    `${repository}#${number} owner ${head.issue_key ?? "nobody"}, want ${owner ?? "nobody"}`
  );
}

async function githubReads(): Promise<Record<string, number>> {
  const response = await fetch(new URL("/__fixture/requests", githubUrl));
  requireProof(response.ok, `fake GitHub request counters answered ${response.status}`);
  const read = (await response.json()) as { paths: Record<string, number> };
  note(`GitHub endpoint reads ${JSON.stringify(read.paths)}`);
  return read.paths;
}

function proofEnvelope(
  number: number,
  pull: FakePullRequest,
  action = "edited",
  repository = repo
): Record<string, string> & { repo: string } {
  return {
    action,
    author: pull.author ?? "octocat",
    base_ref: pull.base_ref ?? "main",
    ...(pull.base_sha === undefined ? {} : { base_sha: pull.base_sha }),
    body: pull.body ?? "",
    body_truncated: "false",
    head_ref: pull.head_ref ?? "work/neutral",
    head_repo: pull.head_repo,
    head_sha: pull.head_sha,
    kind: "pr",
    merge_commit_sha: pull.merge_commit_sha ?? "",
    merged: String(pull.merged),
    merged_at: pull.merged_at ?? "",
    number: String(number),
    repo: repository,
    state: pull.state,
    title: pull.title,
    updated_at: pull.updated_at ?? proofTime(),
    url: `https://github.com/${repository}/pull/${number}`,
  };
}

async function deliverProof(
  number: number,
  pull: FakePullRequest,
  id: string,
  action = "edited",
  repository = repo
): Promise<void> {
  const envelope = await publishPullRequest(proofEnvelope(number, pull, action, repository), id);
  note(`envelope ${id}: ${JSON.stringify(envelope)}`);
  await awaitSQL(
    `select count(*) from applied_deliveries where delivery_id = ${sqlText(id)} and effect = 'pull_request_head'`,
    (value) => value === "1"
  );
}

async function refreshProof(number: number, pull: FakePullRequest): Promise<void> {
  const updatedAt = proofTime();
  await withoutDeliveryReconcile(async () => {
    await seedRepositories({ [number]: { ...pull, updated_at: updatedAt } });
    await sql(
      `update pull_request_heads set checked_at = null where repo = ${sqlText(repo)} and number = ${number}`
    );
  });
  await awaitSQL(
    `select checked_at is not null and event_at = ${sqlText(updatedAt)}::timestamptz
     from pull_request_heads where repo = ${sqlText(repo)} and number = ${number}`,
    (value) => value === "t"
  );
  const reads = await githubReads();
  requireProof(
    (reads[`/repos/${repo}/pulls/${number}`] ?? 0) > 0,
    `complete refresh never read #${number}`
  );
}

async function movePayloads(
  key: string,
  number: number
): Promise<IssuePullRequestAttributionEventPayload[]> {
  const events = await eventsOf<IssuePullRequestAttributionEventPayload>(key);
  const moves = events
    .filter(
      (event) =>
        event.type === "issue.pull_request_attribution_changed" && event.payload.number === number
    )
    .map((event) => event.payload);
  note(`${key} #${number} event payloads ${JSON.stringify(moves)}`);
  return moves;
}

type StandingWant =
  | { readonly stands: "at_basis"; readonly pullRequest: number; readonly merged: boolean }
  | { readonly stands: "other_commit" };

async function standingProof(
  key: string,
  check: string,
  sha: string,
  want: StandingWant
): Promise<void> {
  const answer = await checkOf(key, check);
  const row = (answer.results ?? []).find((result) => result.commit_sha === sha);
  note(`${key} API result standing ${JSON.stringify(answer)}`);
  requireProof(row !== undefined, `${key} API has no ${check} result at ${sha}`);

  const jsonRun = await runDispatch(["results", "--issue", key, "--json"]);
  requireProof(jsonRun.code === 0, `${key} CLI JSON exited ${jsonRun.code}: ${jsonRun.stderr}`);
  const json = JSON.parse(jsonRun.stdout) as { checks: CheckBlock[] };
  const cliCheck = json.checks.find((candidate) => candidate.block_id === check);
  requireProof(cliCheck !== undefined, `${key} CLI JSON has no check ${check}`);
  const cliRow = (cliCheck.results ?? []).find((result) => result.commit_sha === sha);
  requireProof(
    cliRow?.id === row.id,
    `${key} CLI JSON names a different ${check} result at ${sha}`
  );

  const matchesFixture = (basis: CheckBasis): boolean =>
    want.stands === "at_basis" &&
    basis.kind === "pull_request" &&
    basis.commit === sha &&
    basis.pull_request === want.pullRequest &&
    (basis.repo ?? repo) === repo &&
    (basis.merged ?? false) === want.merged;
  for (const [surface, foundCheck, foundRow] of [
    ["API", answer, row],
    ["CLI JSON", cliCheck, cliRow],
  ] as const) {
    requireProof(
      foundRow.commit_stands?.answer === want.stands,
      `${key} ${surface} ${check} result stands ${standsOf(foundRow)}, want ${want.stands}`
    );
    if (want.stands === "at_basis") {
      const basis = foundRow.commit_stands.basis;
      requireProof(
        basis !== undefined && matchesFixture(basis),
        `${key} ${surface} ${check} result basis differs from fixture ${JSON.stringify(want)}`
      );
      requireProof(
        (foundCheck.compared_with ?? []).some(matchesFixture),
        `${key} ${surface} ${check} compared_with omits the fixture basis`
      );
      requireProof(
        foundCheck.pass_stands.answer === "yes",
        `${key} ${surface} ${check} has no standing pass`
      );
    }
  }

  const printed = await resultsCommand(key);
  note(`dispatch results --issue ${key}:\n${printed}`);
  const lines = printed.split("\n");
  const start = lines.findIndex((line) => line.startsWith(`- ${check} (`));
  requireProof(start !== -1, `${key} CLI text has no check ${check}`);
  const following = lines.findIndex((line, index) => index > start && line.startsWith("- "));
  const block = lines.slice(start, following === -1 ? undefined : following);
  const resultLine = block.find(
    (line) => line.startsWith(`  - ${row.verdict} by `) && line.endsWith(`Result ${row.id}.`)
  );
  requireProof(resultLine !== undefined, `${key} CLI ${check} omits result ${row.id}`);
  requireProof(
    resultLine.includes(` at ${sha}. `),
    `${key} CLI ${check} result names another commit`
  );
  const offBasis = resultLine.includes("is none of the compared commits");
  if (want.stands === "at_basis") {
    requireProof(
      new RegExp(`#${want.pullRequest}(?:\\D|$)`).test(resultLine) && !offBasis,
      `${key} CLI ${check} result does not name fixture PR #${want.pullRequest}`
    );
    requireProof(
      block[0]?.includes("A pass stands: yes") === true,
      `${key} CLI ${check} has no standing pass`
    );
  } else {
    requireProof(offBasis, `${key} CLI ${check} result does not read other_commit`);
  }
}

async function recordProof(key: string, check: string, sha: string): Promise<void> {
  await record(key, {
    check,
    commit: sha,
    observed: "The fixed pull request head passed.",
    run: "bash scripts/e2e/verification-results.sh",
    surface: "cli",
  });
}

let deliveryConfigured = false;
async function enableProofDelivery(number: number, pull: FakePullRequest): Promise<void> {
  if (deliveryConfigured) return;
  await asPerson("PUT", "/api/v2/settings/delivery", {
    deploy_repo: sweepRepo,
    deploy_workflow_path: ".github/workflows/deploy.yml",
    production_job_names: ["release"],
    pr_checks_workflow_path: ".github/workflows/checks.yml",
    population_authors: ["octocat"],
  });
  const deadline = Date.now() + headWaitMs;
  const intakeHandledOne = "select last_event_at is not null from delivery_settings";
  for (let sent = 1; (await sql(intakeHandledOne)) !== "t"; sent += 1) {
    requireProof(Date.now() < deadline, "the intake handled no event under the saved settings");
    await deliverProof(number, pull, `proof-${number}-settings-${sent}`);
  }
  deliveryConfigured = true;
}

function fixtureKeys(...texts: readonly string[]): string[] {
  return [
    ...new Set(texts.flatMap((text) => text.match(/\b[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*\b/g) ?? [])),
  ];
}

function fixtureInputs(pull: FakePullRequest): Record<string, string[]> {
  const trailers = (text: string) =>
    fixtureKeys(
      ...Array.from(text.matchAll(/^[ \t]*dispatch:[ \t]+(.*)$/gim), (match) => match[1] ?? "")
    );
  const messages = pull.messages ?? [];
  return {
    attribution_title_only_keys: fixtureKeys(pull.title),
    attribution_title_keys: fixtureKeys(pull.title, pull.body ?? ""),
    attribution_cited_issues: [
      ...new Set(
        Array.from(
          (pull.body ?? "").matchAll(/#([1-9][0-9]*)/g),
          (match) => `https://github.com/${repo}/issues/${match[1]}`
        )
      ),
    ],
    attribution_branch_keys: fixtureKeys((pull.head_ref ?? "").toUpperCase()),
    attribution_commit_keys: fixtureKeys(...messages),
    attribution_body_trailer_keys: trailers(pull.body ?? ""),
    attribution_commit_trailer_keys: [
      ...new Set(messages.flatMap((message) => trailers(message.slice(message.indexOf("\n") + 1)))),
    ],
  };
}

async function deliveryRow(number: number): Promise<Json> {
  const raw = await sql(
    `select row_to_json(d) from delivery_pull_requests d where repo = ${sqlText(repo)} and number = ${number}`
  );
  requireProof(raw !== "", `#${number} has no delivery row`);
  note(`stored delivery row ${raw}`);
  return JSON.parse(raw) as Json;
}

const MERGED_ENVELOPE_PATH = "delivery merged-envelope completePullRequest";

async function deliveryProof(
  number: number,
  pull: FakePullRequest,
  oldOwner: string,
  want: string | null,
  observe: (path: string, body: () => Promise<void>) => Promise<void>
): Promise<void> {
  await enableProofDelivery(number, pull);
  const merged: FakePullRequest = {
    ...pull,
    merged: true,
    state: "closed",
    merged_at: proofTime(),
    merge_commit_sha: pull.head_sha,
    updated_at: proofTime(),
  };
  await seedRepositories({ [number]: merged });
  const inputs = fixtureInputs(merged);
  note(`#${number} fixture input lists ${JSON.stringify(inputs)}`);
  const assertDelivery = async () => {
    const row = await deliveryRow(number);
    requireProof(
      row.issue_key === want,
      `delivery #${number} owner ${String(row.issue_key)}, want ${want ?? "nobody"}`
    );
    for (const [column, values] of Object.entries(inputs)) {
      requireProof(
        JSON.stringify(row[column]) === JSON.stringify(values),
        `delivery #${number} ${column} differs from fixture input ${JSON.stringify(values)}`
      );
    }
  };
  await observe(MERGED_ENVELOPE_PATH, async () => {
    await withoutDeliveryReconcile(async () => {
      await deliverProof(number, merged, `proof-${number}-merge`, "closed");
      await awaitSQL(
        `select count(*) from applied_deliveries where delivery_id = 'proof-${number}-merge' and effect = 'pull_request'`,
        (value) => value === "1"
      );
      await assertDelivery();
    });
  });
  for (const path of [
    "partial completion",
    "single input backfill",
    "bulk stored inputs",
  ] as const) {
    await observe(`delivery ${path} (no event writer)`, async () => {
      const before = await sql(
        `select count(*) from events where type = 'issue.pull_request_attribution_changed' and payload->>'repo' = ${sqlText(repo)} and payload->>'number' = '${number}'`
      );
      const assignments = Object.entries(inputs)
        .map(
          ([column, values]) =>
            `${column} = ${path === "bulk stored inputs" ? sqlTexts(values) : "null"}`
        )
        .join(", ");
      await sql(`select ${takeDeliveryLease};
        update delivery_pull_requests set issue_key = ${sqlText(oldOwner)},
        ${assignments}, partial = ${path === "partial completion"}, attribution_inputs_stale = false,
        attribution_checked_at = null
        where repo = ${sqlText(repo)} and number = ${number}`);
      await awaitSQL(
        `select not partial and attribution_title_keys is not null and attribution_checked_at is not null
        from delivery_pull_requests where repo = ${sqlText(repo)} and number = ${number}`,
        (value) => value === "t"
      );
      await assertDelivery();
      const after = await sql(
        `select count(*) from events where type = 'issue.pull_request_attribution_changed' and payload->>'repo' = ${sqlText(repo)} and payload->>'number' = '${number}'`
      );
      requireProof(
        after === before,
        `delivery ${path} emitted an attribution move (${before} -> ${after})`
      );
    });
  }
}

await runCase("k-explicit-trailer-ownership", async () => {
  const a = await seedIssue(
    "VRF",
    "The explicit trailer owner",
    checkFor("head", "The fixed head keeps its standing result.")
  );
  const b = await seedIssue(
    "VRF",
    "The incidental prose issue",
    checkFor("prose", "Prose does not take a pull request.")
  );
  const number = 201;
  const base = commits.comparedOnMain;
  let pull = {
    ...proofPull(number, `${b} is evidence, not ownership.\n\nDispatch: ${a}`),
    base_sha: base,
    title: "Evidence before the trailer",
  };
  await withoutDeliveryReconcile(async () => {
    await seedRepositories({ [number]: pull });
    await deliverProof(number, pull, "explicit-open", "opened");
    await expectProofOwner(number, a);
    const reads = await githubReads();
    requireProof(
      (reads[`/repos/${repo}/pulls/${number}`] ?? 0) === 0,
      "a complete refresh satisfied the envelope-only assertion"
    );
    const seeded = await fetch(new URL(`/repos/${repo}/pulls/${number}`, githubUrl));
    requireProof(seeded.ok, `fake GitHub #${number} answered ${seeded.status}`);
    const pullResponse = (await seeded.json()) as { base?: { sha?: string } };
    requireProof(
      pullResponse.base?.sha === base,
      `fake GitHub #${number} base ${pullResponse.base?.sha}, want ${base}`
    );
    const stored = await proofHead(number);
    requireProof(
      stored.base_ref === "main" && stored.base_sha === base,
      `delivery #${number} stored base ${stored.base_ref}@${stored.base_sha}, want main@${base}`
    );
  });
  await recordProof(a, "head", pull.head_sha);
  await standingProof(a, "head", pull.head_sha, {
    stands: "at_basis",
    pullRequest: number,
    merged: false,
  });
  const before = JSON.stringify([await movePayloads(a, number), await movePayloads(b, number)]);
  for (const edit of [1, 2]) {
    pull = {
      ...pull,
      title: `Prose edit ${edit}`,
      body: `${b} is still only evidence, revision ${edit}.\n\nDispatch: ${a}`,
      updated_at: proofTime(),
    };
    await withoutDeliveryReconcile(async () => {
      await seedRepositories({ [number]: pull });
      await deliverProof(number, pull, `explicit-prose-${edit}`);
      await expectProofOwner(number, a);
      const reads = await githubReads();
      requireProof(
        (reads[`/repos/${repo}/pulls/${number}`] ?? 0) === 0,
        "prose edit was satisfied by the reconcile"
      );
    });
    await standingProof(a, "head", pull.head_sha, {
      stands: "at_basis",
      pullRequest: number,
      merged: false,
    });
    requireProof(
      JSON.stringify([await movePayloads(a, number), await movePayloads(b, number)]) === before,
      "a prose-only edit appended an attribution move"
    );
  }
  await refreshProof(number, pull);
  await expectProofOwner(number, a);
  await standingProof(a, "head", pull.head_sha, {
    stands: "at_basis",
    pullRequest: number,
    merged: false,
  });
  const failures: string[] = [];
  await deliveryProof(number, pull, b, a, async (path, body) => {
    note(`path ${path}`);
    try {
      await body();
      await expectProofOwner(number, a);
      await standingProof(a, "head", pull.head_sha, {
        stands: "at_basis",
        pullRequest: number,
        merged: true,
      });
    } catch (error) {
      const failure = `${path}: ${error instanceof Error ? error.message : error}`;
      note(`failed path ${failure}`);
      failures.push(failure);
      if (path === MERGED_ENVELOPE_PATH) {
        for (const snapshot of [
          async () => {
            note(
              `failed merge state ${await sql(`select jsonb_build_object(
                'observed_at', clock_timestamp(),
                'effects', (select coalesce(jsonb_agg(to_jsonb(a)), '[]'::jsonb) from applied_deliveries a where delivery_id = 'proof-${number}-merge'),
                'head', (select to_jsonb(h) from pull_request_heads h where repo = ${sqlText(repo)} and number = ${number}),
                'delivery', (select to_jsonb(d) from delivery_pull_requests d where repo = ${sqlText(repo)} and number = ${number}),
                'settings', (select jsonb_build_object('last_event_at', last_event_at, 'last_reconcile_at', last_reconcile_at, 'last_error', last_error) from delivery_settings where singleton),
                'owed', (select coalesce(jsonb_agg(jsonb_build_object('attempts', attempts, 'last_error', last_error, 'next_attempt_at', next_attempt_at)), '[]'::jsonb) from delivery_owed_envelopes where delivery_guid = 'proof-${number}-merge')
              )`)}`
            );
          },
          async () => {
            const response = await fetch(new URL("/__fixture/requests", githubUrl));
            note(`failed merge GitHub ${response.status} ${await response.text()}`);
          },
          async () => {
            const manager = await jetstreamManager(nats);
            const consumer = await manager.consumers.info("ENVOY_NOTIFICATIONS", "delivery-events");
            note(
              `failed merge consumer ${JSON.stringify({
                ack_floor: consumer.ack_floor,
                delivered: consumer.delivered,
                num_ack_pending: consumer.num_ack_pending,
                num_pending: consumer.num_pending,
                num_redelivered: consumer.num_redelivered,
                push_bound: consumer.push_bound,
              })}`
            );
          },
        ]) {
          try {
            await snapshot();
          } catch (snapshotError) {
            note(`merge snapshot failed: ${String(snapshotError)}`);
          }
        }
        throw error;
      }
    }
  });
  return failures.length === 0 ? undefined : failures.join("; ");
});

await runCase("k-quoted-evidence-moves-nothing", async () => {
  const sweep = await seedIssue(
    "VRS",
    "The sweep issue in another repository",
    checkFor("sweep", "Its links and own pull request stay.")
  );
  const quoted = [
    await seedIssue(
      "VRF",
      "The first quoted evidence issue",
      checkFor("p0", "The previous merge keeps its standing result.").replace(
        'surface="cli"',
        'when="after_merge" surface="cli"'
      )
    ),
    await seedIssue(
      "VRF",
      "The second quoted evidence issue",
      checkFor("quote", "Quoted evidence delivers no work here.")
    ),
  ];
  const p0Number = 490;
  const ownNumber = 499;
  const p0: FakePullRequest = {
    ...proofPull(p0Number, `Dispatch: ${quoted[0]}`),
    merged: true,
    state: "closed",
    merged_at: new Date(Date.now() - 180_000).toISOString(),
    merge_commit_sha: proofSHA(p0Number),
  };
  const own = { ...proofPull(ownNumber, `Dispatch: ${sweep}`), head_repo: sweepRepo };
  await asPerson("PATCH", `/api/v2/issues/${sweep}`, {
    external_links: [
      { url: `https://github.com/${sweepRepo}/pull/${ownNumber}` },
      { url: "https://example.com/sweep-evidence" },
    ],
  });
  await seedRepositories({ [p0Number]: p0 }, {}, { [ownNumber]: own });
  await withoutDeliveryReconcile(async () => {
    await deliverProof(p0Number, p0, "quoted-p0", "opened");
    await deliverProof(ownNumber, own, "quoted-own", "opened", sweepRepo);
  });
  const ownHead = await proofHead(499, sweepRepo);
  requireProof(
    ownHead.base_ref === "main" && ownHead.base_sha === "6".repeat(40),
    `${sweepRepo}#499 stored base ${ownHead.base_ref}@${ownHead.base_sha}, want its main base`
  );
  await recordProof(quoted[0] as string, "p0", p0.head_sha);
  await asPerson("PATCH", `/api/v2/issues/${quoted[0]}`, { status: "done" });
  const sweepBefore = await issueOf(sweep);
  const quotedBefore = await issueOf(quoted[0] as string);
  note(`sweep before ${JSON.stringify(sweepBefore)}`);
  note(`quoted P0 before ${JSON.stringify(quotedBefore)}`);
  requireProof(
    sweepBefore.resolved_repo === sweepRepo && quotedBefore.resolved_repo === repo,
    "the fixture issues do not resolve to the required distinct repositories"
  );
  requireProof(
    (sweepBefore.pull_request as Json | undefined)?.number === ownNumber,
    "sweep has no canonical PR before the recorded inputs"
  );
  requireProof(
    (quotedBefore.pull_request as Json | undefined)?.number === p0Number &&
      quotedBefore.status === "done",
    "the first quoted issue does not start done at P0"
  );
  const baseline = await checkOf(quoted[0] as string, "p0");
  note(`P0 standing before ${JSON.stringify(baseline)}`);
  requireProof(
    baseline.pass_stands.answer === "yes" &&
      baseline.results?.some(
        (result) => result.commit_sha === p0.head_sha && standsOf(result) === "at_basis"
      ) === true,
    "P0 has no standing result before the recorded inputs"
  );

  const raw = (await Bun.file(
    new URL("./testdata/quoted-metadata-neutral.json", import.meta.url)
  ).json()) as {
    id: string;
    title: string;
    body: string;
    head_ref: string;
    messages: string[];
  }[];
  requireProof(
    raw.length === 2 && raw[0]?.id === "first" && raw[1]?.id === "second",
    "the two observed shapes are missing or reordered"
  );
  const substitutions: Record<string, string> = {
    "SWEEP-1": sweep,
    "QUOTE-1": quoted[0] as string,
    "QUOTE-2": quoted[1] as string,
  };
  const mapText = (text: string) =>
    text.replace(/\b(?:SWEEP-1|QUOTE-1|QUOTE-2)\b/g, (key) => substitutions[key] as string);
  const shapes = raw.map((shape, index) => ({
    ...proofPull(501 + index, mapText(shape.body)),
    title: mapText(shape.title),
    head_ref: mapText(shape.head_ref),
    messages: shape.messages.map(mapText),
  }));
  note(`mapped observed metadata ${JSON.stringify(shapes)}`);
  for (const [index, shape] of shapes.entries())
    note(`shape ${index + 1} key lists ${JSON.stringify(fixtureInputs(shape))}`);
  const unknown = await sql(`select count(*) from issues where key in ('TEXT-8', 'TEXT-256')`);
  const cited = Array.from(
    { length: 11 },
    (_, index) => `https://github.com/${repo}/issues/${110 + index}`
  );
  const linkedCitations = await sql(
    `select count(*) from issue_external_links where url = any(${sqlTexts(cited)})`
  );
  requireProof(
    unknown === "0" && linkedCitations === "0",
    "TEXT keys or bare citation numbers were made known/linked"
  );
  const failures: string[] = [];
  const active = new Set<number>();
  const invariants = async (path: string) => {
    for (const index of active) {
      const number = 501 + index;
      const head = await proofHead(number);
      if (head.issue_key !== null)
        failures.push(
          `${path}: shape ${index + 1} #${number} wrong owner ${head.issue_key}, want nobody`
        );
      for (const key of quoted) {
        const moves = await movePayloads(key as string, number);
        if (moves.length !== 0)
          failures.push(
            `${path}: ${key} has incorrect move events for shape ${index + 1}: ${JSON.stringify(moves)}`
          );
      }
    }
    for (const key of quoted) {
      const issue = await issueOf(key as string);
      note(
        `${path}: canonical quoted issue ${JSON.stringify({ key, pull_request: issue.pull_request, status: issue.status })}`
      );
      if (
        key === quoted[0] &&
        ((issue.pull_request as Json | undefined)?.number !== p0Number || issue.status !== "done")
      ) {
        failures.push(
          `${path}: ${key} lost canonical P0 #${p0Number}: ${JSON.stringify(issue.pull_request)}`
        );
      }
      if (key === quoted[1] && issue.pull_request !== undefined && issue.pull_request !== null)
        failures.push(
          `${path}: ${key} acquired a quoted PR: ${JSON.stringify(issue.pull_request)}`
        );
    }
    const current = await checkOf(quoted[0] as string, "p0");
    note(`${path}: P0 result standing ${JSON.stringify(current)}`);
    if (
      current.pass_stands.answer !== "yes" ||
      current.results?.some(
        (result) => result.commit_sha === p0.head_sha && standsOf(result) === "at_basis"
      ) !== true
    ) {
      failures.push(`${path}: P0's result lost standing: ${JSON.stringify(current)}`);
    }
    const sweepNow = await issueOf(sweep);
    note(
      `${path}: sweep links/canonical PR ${JSON.stringify({ external_links: sweepNow.external_links, pull_request: sweepNow.pull_request })}`
    );
    if (
      JSON.stringify(sweepNow.external_links) !== JSON.stringify(sweepBefore.external_links) ||
      JSON.stringify(sweepNow.pull_request) !== JSON.stringify(sweepBefore.pull_request)
    )
      failures.push(`${path}: sweep links or canonical PR changed`);
    await expectProofOwner(ownNumber, sweep, sweepRepo);
  };
  const observe = async (path: string, body: () => Promise<void>) => {
    note(`quoted path ${path}`);
    try {
      await body();
    } catch (error) {
      failures.push(`${path}: ${error instanceof Error ? error.message : error}`);
    }
    await invariants(path);
  };
  for (const [index, shape] of shapes.entries()) {
    const number = 501 + index;
    active.add(index);
    await observe(`shape ${index + 1} live normalized envelope`, async () => {
      await withoutDeliveryReconcile(async () => {
        await seedRepositories({ [number]: shape });
        await deliverProof(number, shape, `quoted-${number}-open`, "opened");
        const reads = await githubReads();
        requireProof(
          (reads[`/repos/${repo}/pulls/${number}`] ?? 0) === 0,
          "reconcile supplied the envelope's attribution"
        );
      });
    });
    await observe(`shape ${index + 1} complete refresh`, async () => {
      await refreshProof(number, shape);
    });
    try {
      await deliveryProof(number, shape, quoted[index] as string, null, async (path, body) => {
        await observe(`shape ${index + 1} ${path}`, body);
      });
    } catch (error) {
      failures.push(
        `shape ${index + 1} delivery setup: ${error instanceof Error ? error.message : error}`
      );
    }
  }
  for (const failure of failures) note(`quoted failure: ${failure}`);
  return failures.length === 0 ? undefined : failures.join("; ");
});

summarise();
