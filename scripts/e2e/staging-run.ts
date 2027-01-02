import { createHash, randomUUID } from "node:crypto";
import { mkdir, readFile, rename, rmdir, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { isDeepStrictEqual, parseArgs } from "node:util";

type Wire = {
  key: string;
  issue: string;
  title: string;
  project: string;
  repo: string;
  status: string;
  state: string;
  ref: string;
  labels?: string[];
  last_seq: number;
  seq: number;
  type: string;
  id: string;
  role: string;
  session: string;
  ended_at?: string;
  result?: string;
  end_commit?: string;
  fix_check?: string;
  document?: { artifact_id: string; version: number };
  tasks?: Wire[];
  steps?: Wire[];
  items?: Wire[] | null;
  total: number;
  holders?: Wire[];
  number: number;
  pull_request?: number;
  default_branch: string;
  head: { ref: string; sha: string; repo?: { full_name: string; id?: number } };
  base: { ref?: string; repo: { full_name: string; id?: number } };
  user?: { login: string; id?: number; type?: string };
  issue_key?: string;
  node_id?: string;
  object?: { sha: string };
};
type Target = {
  mode: string;
  dispatch: string;
  project: string;
  repo: string;
  github: string;
  baseBranch?: string;
  review?: { repositoryId: number; rulesetId: number };
};
type Manifest = {
  target: Target;
  issue: string;
  title: string;
  branches: string[];
  pulls: number[];
  captured: boolean;
  reviewPull?: {
    number: number;
    id: number;
    branch: string;
    trackedHead: string;
    head?: string;
    mergerSession?: string;
    waitId?: string;
  };
  reviewDocuments?: Record<string, { id: string; sha256: string }>;
};
type ReviewTarget = Target & { baseBranch: string; review: NonNullable<Target["review"]> };
type ReviewPull = Omit<Wire, "id"> & { id: number; node_id: string; merged: boolean };
type ReviewRule = {
  type: string;
  ruleset_id?: number;
  parameters?: {
    required_approving_review_count?: number;
    require_code_owner_review?: boolean;
    require_last_push_approval?: boolean;
    required_status_checks?: { context: string; integration_id?: number }[];
  };
};
type ReviewActor = {
  viewer?: { login?: string; id?: number };
  app?: { id?: number; slug?: string };
  installation?: {
    id?: number;
    app_id?: number;
    repository_id?: number;
    suspended_at?: string | null;
  };
  grant?: {
    repository_id?: number;
    contents?: string;
    pull_requests?: string;
    repository_permission?: string;
  };
};
type ReviewDecision = { id: string; headRefOid: string; reviewDecision: string; mergeable: string };
type ReviewRow = {
  id: number;
  commit_id: string;
  state: string;
  user?: { id: number; login: string };
};
class InputError extends Error {}
class HTTPError extends Error {
  constructor(
    readonly status: number,
    method: string,
    path: string
  ) {
    super(`${method} ${path}: HTTP ${status}`);
  }
}
const env = process.env;
const idPattern = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/;
const issuePattern = /^[A-Z][A-Z0-9]{0,9}-[1-9]\d*$/;
const repoPattern = /^[A-Za-z0-9][A-Za-z0-9-]*\/[A-Za-z0-9_.-]+$/;
const titlePrefix = "[staging-run ";
const shaPattern = /^[0-9a-f]{40}$/;
const reviewDocumentNames = ["plan.md", "verification.md"] as const;

function positiveID(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0;
}

function reviewTarget(target: Target): target is ReviewTarget {
  return Boolean(target.review && target.baseBranch);
}

function requireInput(value: unknown, message: string): asserts value {
  if (!value) throw new InputError(message);
}

function origin(value: string | undefined, scratch: boolean, name: string): string {
  let url: URL;
  try {
    url = new URL(value ?? "");
  } catch {
    throw new InputError(`${name} must be an explicit origin`);
  }
  requireInput(
    !url.username && !url.password && url.pathname === "/" && !url.search && !url.hash,
    `${name} must be an origin without credentials, path or query`
  );
  if (scratch) {
    requireInput(
      url.protocol === "http:" && ["127.0.0.1", "[::1]"].includes(url.hostname),
      "scratch requires a loopback HTTP origin"
    );
  } else {
    requireInput(
      url.protocol === "https:" && url.hostname.split(".").includes("staging"),
      "staging requires a staging HTTPS origin"
    );
  }
  return url.origin;
}

function configuration(): Target {
  const mode = env.STAGING_RUN_TARGET ?? "staging";
  requireInput(
    mode === "staging" || mode === "scratch" || mode === "single-node",
    "STAGING_RUN_TARGET must be staging, scratch or single-node"
  );
  const selectedCase = env.STAGING_RUN_CASE;
  requireInput(!selectedCase || selectedCase === "review-wait", "unknown STAGING_RUN_CASE");
  const review = selectedCase === "review-wait";
  requireInput(
    !review || env.STAGING_RUN_TARGET === "staging",
    "review-wait requires explicit STAGING_RUN_TARGET=staging"
  );
  const project = env.STAGING_RUN_PROJECT ?? "";
  const repo = env.STAGING_RUN_REPOSITORY ?? "";
  requireInput(/^[A-Z][A-Z0-9]{0,9}$/.test(project), "set STAGING_RUN_PROJECT to a project key");
  requireInput(
    repoPattern.test(repo),
    "set STAGING_RUN_REPOSITORY to the existing test repository"
  );
  requireInput(
    mode !== "staging" || repo.endsWith("-staging-sandbox"),
    "staging requires the designated staging sandbox repository"
  );
  const dispatch = origin(
    env.STAGING_RUN_DISPATCH_URL,
    localDispatch(mode),
    "STAGING_RUN_DISPATCH_URL"
  );
  const github =
    mode === "scratch"
      ? origin(env.STAGING_RUN_GITHUB_URL, true, "STAGING_RUN_GITHUB_URL")
      : "https://api.github.com";
  const baseBranch = env.STAGING_RUN_BASE_BRANCH || undefined;
  requireInput(
    !baseBranch ||
      ((mode === "single-node" || review) &&
        /^[A-Za-z0-9][A-Za-z0-9._/-]*$/.test(baseBranch) &&
        !baseBranch.includes("..")),
    "STAGING_RUN_BASE_BRANCH requires a single-node fixture or explicit staging review-wait"
  );
  if (!review) return { mode, dispatch, project, repo, github, baseBranch };
  requireInput(baseBranch, "review-wait requires STAGING_RUN_BASE_BRANCH");
  const readID = (name: string) => {
    const text = env[name] ?? "";
    const id = Number(text);
    requireInput(/^[1-9]\d*$/.test(text) && positiveID(id), `review-wait requires numeric ${name}`);
    return id;
  };
  return {
    mode,
    dispatch,
    project,
    repo,
    github,
    baseBranch,
    review: {
      repositoryId: readID("STAGING_RUN_REPOSITORY_ID"),
      rulesetId: readID("STAGING_RUN_RULESET_ID"),
    },
  };
}

function localDispatch(mode: string): boolean {
  return mode === "scratch" || mode === "single-node";
}

function parsed<T>(text: string): T {
  return JSON.parse(text.trim() ? text : "null");
}

const toolEnv: NodeJS.ProcessEnv = { ...env };
delete toolEnv.STAGING_RUN_SCRATCH_TOKEN;

async function command(
  argv: string[],
  childEnv = toolEnv,
  input?: string,
  label = `${argv[0]} ${argv[1]}`,
  diagnosticDir?: string
): Promise<string> {
  const proc = Bun.spawn(argv, {
    env: childEnv,
    stdin: input === undefined ? "ignore" : Buffer.from(input),
    stdout: "pipe",
    stderr: "pipe",
    timeout: 30_000,
  });
  const [status, stdout, stderr] = await Promise.all([
    proc.exited,
    new Response(proc.stdout).text(),
    new Response(proc.stderr).text(),
  ]);
  if (status !== 0) {
    if (label.startsWith("dispatch artifact ")) {
      const spelling = /^- Dispatch stores this text under another spelling: ([^\r\n]*)/m;
      const difference = spelling.exec(stdout)?.[1] ?? spelling.exec(stderr)?.[1];
      if (difference !== undefined) {
        const added =
          /^Dispatch adds the attribute ([a-z][a-z0-9_-]{0,31})(?:="[^"]*")? to line ([1-9]\d*)\./.exec(
            difference
          );
        const detail = added
          ? `Dispatch would add the attribute ${added[1]} on line ${added[2]}`
          : "Dispatch would rewrite the submitted Markdown";
        throw new Error(`${label} exited ${status}: ${detail}; nothing was uploaded`);
      }
    }
    const http = /(?:HTTP |\()([45]\d\d)\b/.exec(stderr);
    if (http?.[1]) throw new HTTPError(Number(http[1]), argv[0] ?? "command", argv[2] ?? "read");
    if (diagnosticDir) {
      const token = childEnv.DISPATCH_TOKEN;
      const stem = join(diagnosticDir, `dispatch-cli-${randomUUID()}`);
      const diagnostics: string[] = [];
      for (const [stream, output] of Object.entries({ stderr, stdout })) {
        const text = output.trim();
        if (!text) continue;
        const detail = token ? text.replaceAll(token, "[redacted]") : text;
        const file = `${stem}.${stream}.log`;
        await writeFile(file, `${detail}\n`, { mode: 0o600, flag: "wx" });
        diagnostics.push(`${detail}\n${stream}: ${file}`);
      }
      if (diagnostics.length)
        throw new Error(`${label} exited ${status}: ${diagnostics.join("\n")}`);
    }
    throw new Error(`${label} exited ${status}`);
  }
  return stdout;
}

function cli(target: Target, dir: string, args: string[], input?: string) {
  const childEnv: NodeJS.ProcessEnv = {
    ...toolEnv,
    DISPATCH_URL: target.dispatch,
    ENVOY_CONFIG_FILE: join(dir, ".no-default-envoy-config"),
  };
  for (const name of [
    "DISPATCH_TOKEN",
    "DISPATCH_TOKEN_FILE",
    "DISPATCH_TOKEN_BROKER",
    "DISPATCH_TOKEN_BROKER_READ",
    "DISPATCH_TOKEN_BROKER_AS_OF",
    "DISPATCH_BROKER_TOKEN_FILE",
    "DISPATCH_BROKER_DPOP_KEY_FILE",
    "DISPATCH_RESULTS_TOKEN",
  ])
    delete childEnv[name];
  delete childEnv.AGENT_SECRETS_URL;
  if (localDispatch(target.mode)) {
    requireInput(
      env.STAGING_RUN_SCRATCH_TOKEN,
      "set STAGING_RUN_SCRATCH_TOKEN for the scratch CLI"
    );
    Object.assign(childEnv, {
      DISPATCH_TOKEN: env.STAGING_RUN_SCRATCH_TOKEN,
      DISPATCH_SESSION_ID: "staging-run-probe",
      DISPATCH_HOST: "omp",
    });
  } else {
    Object.assign(childEnv, {
      AGENT_SECRETS_URL: origin(env.STAGING_RUN_BROKER_URL, false, "STAGING_RUN_BROKER_URL"),
    });
  }
  const binary = env.STAGING_RUN_DISPATCH_BIN;
  const argv = binary
    ? [binary]
    : [process.execPath, join(import.meta.dir, "../../packages/envoy-client/bin/dispatch.ts")];
  const subcommand = args[0];
  const nameAt = args.indexOf("--name");
  const name = subcommand === "artifact" && nameAt >= 0 ? ` ${args[nameAt + 1]}` : "";
  return command(
    [...argv, ...args],
    childEnv,
    input,
    `dispatch ${subcommand}${name}`,
    target.mode === "single-node" ? dir : undefined
  );
}

async function localRequest<T>(
  origin: string,
  path: string,
  method: string,
  body?: unknown,
  headers: Record<string, string> = {}
) {
  const response = await fetch(`${origin}/${path.replace(/^\/+/, "")}`, {
    method,
    headers: { ...headers, "Content-Type": "application/json" },
    redirect: "error",
    signal: AbortSignal.timeout(20_000),
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (!response.ok) throw new HTTPError(response.status, method, path);
  return parsed<T>(await response.text());
}

async function dispatch<T = Wire>(target: Target, dir: string, path: string) {
  if (localDispatch(target.mode))
    return localRequest<T>(target.dispatch, path, "GET", undefined, {
      "X-Dispatch-User": "staging-run-probe",
    });
  return parsed<T>(await cli(target, dir, ["api", "--path", path]));
}

async function github<T = Wire>(target: Target, path: string, method = "GET", body?: unknown) {
  if (target.mode === "scratch") return localRequest<T>(target.github, path, method, body);
  return parsed<T>(
    await command(
      [
        "gh",
        "api",
        "--hostname",
        "github.com",
        "--method",
        method,
        path,
        ...(body === undefined ? [] : ["--input", "-"]),
      ],
      toolEnv,
      body === undefined ? undefined : JSON.stringify(body)
    )
  );
}

async function save(dir: string, name: string, value: unknown) {
  const temp = join(dir, `.${randomUUID()}`);
  await writeFile(temp, typeof value === "string" ? value : `${JSON.stringify(value, null, 2)}\n`, {
    mode: 0o600,
    flag: "wx",
  });
  await rename(temp, join(dir, name));
}

function same(target: Target, run: Manifest): boolean {
  return (
    target.mode === run.target.mode &&
    target.dispatch === run.target.dispatch &&
    target.project === run.target.project &&
    target.repo === run.target.repo &&
    target.github === run.target.github &&
    target.baseBranch === run.target.baseBranch &&
    target.review?.repositoryId === run.target.review?.repositoryId &&
    target.review?.rulesetId === run.target.review?.rulesetId
  );
}

export function ownsBranch(run: Manifest, branch: unknown): branch is string {
  const stem = `legion/${run.issue}`;
  return (
    typeof branch === "string" &&
    (branch === stem ||
      (branch.startsWith(`${stem}.`) &&
        /^[a-zA-Z0-9][a-zA-Z0-9_-]{0,59}(\.([2-9]|[1-9][0-9]+))?(\.join)?$/.test(
          branch.slice(stem.length + 1)
        )))
  );
}

export async function openOwnWorkPull(
  run: Manifest,
  branch: string,
  commit: string,
  author: string,
  call: (
    target: Target,
    path: string,
    method?: string,
    body?: unknown
  ) => Promise<
    Partial<Pick<Wire, "default_branch" | "ref" | "object" | "number" | "user" | "head" | "base">>
  > = github
) {
  const target = run.target;
  requireInput(
    target.mode === "single-node" &&
      target.repo === "sjawhar/legion-smoke" &&
      /^\[staging-run (review-text|review-behavior|test-author-pass|test-ineffective) /.test(
        run.title
      ) &&
      ownsBranch(run, branch) &&
      /^[0-9a-f]{40}$/.test(commit) &&
      author === "sjawhar-agent[bot]",
    "own-work can open only its fixture branch as the proof driver"
  );
  const repo = `repos/${target.repo}`;
  const repository = await call(target, repo);
  const base = target.baseBranch ?? repository.default_branch;
  requireInput(base && branch !== base, "GitHub returned no separate default branch");
  const ref = await call(target, `${repo}/git/ref/heads/${encodeURIComponent(branch)}`);
  requireInput(
    ref.ref === `refs/heads/${branch}` && ref.object?.sha === commit,
    "the implementer's pushed head does not match the recorded commit"
  );
  const pull = await call(target, `${repo}/pulls`, "POST", {
    title: `test: independent work ${run.issue}`,
    body: `Dispatch: ${run.issue}`,
    head: branch,
    base,
    draft: false,
  });
  requireInput(
    typeof pull.number === "number" &&
      Number.isSafeInteger(pull.number) &&
      pull.number > 0 &&
      pull.user?.login === author &&
      pull.head?.ref === branch &&
      pull.head.sha === commit &&
      pull.head.repo?.full_name === target.repo &&
      pull.base?.ref === base &&
      pull.base.repo.full_name === target.repo,
    "GitHub returned a pull request with a different author, branch, or commit"
  );
  return { ...pull, number: pull.number };
}

export async function requireUnusedProject(
  target: Target,
  read: <T = Wire>(path: string) => Promise<T> = (path) => github(target, path)
) {
  const prefix = `legion/${target.project}-`;
  const refs = await read<Wire[]>(
    `repos/${target.repo}/git/matching-refs/heads/${encodeURIComponent(prefix)}`
  );
  requireInput(Array.isArray(refs), `could not list ${target.repo}'s branches under ${prefix}`);
  requireInput(
    refs.length === 0,
    `${target.repo} already holds ${refs.length} branch(es) under ${prefix}, so project ${target.project} is not this run's own`
  );
  for (let page = 1; ; page++) {
    requireInput(page <= 100, `${target.repo}'s pull requests run past 100 pages`);
    const pulls = await read<Wire[]>(
      `repos/${target.repo}/pulls?state=all&per_page=100&page=${page}`
    );
    requireInput(Array.isArray(pulls), `could not list ${target.repo}'s pull requests`);
    requireInput(
      !pulls.some(
        (pull) => typeof pull?.head?.ref === "string" && pull.head.ref.startsWith(prefix)
      ),
      `${target.repo} already holds a pull request from a branch under ${prefix}, so project ${target.project} is not this run's own`
    );
    if (pulls.length < 100) return;
  }
}

function validateIssue(target: Target, issue: Wire, run: Manifest) {
  requireInput(
    issue.key === run.issue &&
      issue.title === run.title &&
      issue.project === target.project &&
      issue.repo === target.repo,
    "issue no longer matches the run's identity, project and repository"
  );
}

async function readRows(api: (path: string) => Promise<Wire>, path: string): Promise<Wire[]> {
  const rows: Wire[] = [];
  for (;;) {
    const page = await api(
      `${path}${path.includes("?") ? "&" : "?"}limit=200&offset=${rows.length}`
    );
    if (!Array.isArray(page?.items) || !Number.isSafeInteger(page.total))
      throw new Error(`invalid page of ${path}`);
    rows.push(...page.items);
    if (rows.length >= page.total) return rows;
    if (page.items.length === 0)
      throw new Error(`${path} gave ${rows.length} of its ${page.total} rows`);
  }
}

async function readEvents(
  api: (path: string) => Promise<Wire>,
  path: string,
  after = 0
): Promise<Wire[]> {
  const events: Wire[] = [];
  for (;;) {
    const page = (await api(`${path}/events?after=${after}&limit=200`))?.items;
    if (!Array.isArray(page)) throw new Error("invalid event page");
    events.push(...page);
    if (page.length < 200) return events;
    const next = page.at(-1)?.seq;
    if (typeof next !== "number" || !Number.isSafeInteger(next) || next <= after)
      throw new Error("event pagination did not advance");
    after = next;
  }
}

async function readSteps(api: (path: string) => Promise<Wire>, issue: string) {
  const page = await api(`/api/v2/issues/${issue}/step-tasks?limit=200`);
  if (!Number.isSafeInteger(page?.total)) throw new Error("invalid step task page");
  const tasks = page.items ?? [];
  if (page.total > tasks.length)
    throw new Error(`${issue} has ${page.total} step tasks, more than one page holds`);
  return { issue, tasks };
}

const capturedIssueMembers = [
  "approval_gate",
  "blocks",
  "children",
  "comment_count",
  "conversation_nodes",
  "design_gates",
  "open_asks",
  "plan_needs",
  "progress",
  "pull_request",
  "reach",
  "referenced_by_count",
].join(",");

const roleHolderSetPath = (issue: string) => `/api/v2/issues/${issue}/role-holder-set`;

export type DiscoveryReads = {
  dispatch: <T = Wire>(target: Target, dir: string, path: string) => Promise<T>;
  github: <T = Wire>(target: Target, path: string) => Promise<T>;
};

export async function discover(
  target: Target,
  dir: string,
  run: Manifest,
  reads: DiscoveryReads = { dispatch, github }
) {
  if (reviewTarget(target)) {
    await reviewRepository(target, reads.github);
    if (run.reviewPull) await readReviewPull(target, run, run.reviewPull.number, reads.github);
    return;
  }
  const repo = `repos/${target.repo}`;
  const steps = await readSteps((path) => reads.dispatch(target, dir, path), run.issue);
  const refs = await reads.github<Wire[]>(
    target,
    `${repo}/git/matching-refs/heads/${encodeURIComponent(`legion/${run.issue}`)}`
  );
  requireInput(
    Array.isArray(refs) && refs.length < 100,
    "could not enumerate the run's branches completely"
  );
  const branches = new Set(run.branches);
  for (const { ref } of refs) {
    if (typeof ref !== "string" || !ref.startsWith("refs/heads/")) continue;
    const branch = ref.slice("refs/heads/".length);
    if (ownsBranch(run, branch)) branches.add(branch);
  }
  const candidates = new Set(run.pulls);
  const pulls = [...run.pulls];
  for (const task of steps.tasks) {
    for (const step of task.steps ?? []) {
      if (step.repo === target.repo && step.pull_request && Number.isSafeInteger(step.pull_request))
        candidates.add(step.pull_request);
    }
  }
  const owner = target.repo.split("/")[0];
  for (const branch of branches) {
    const listed = await reads.github<Wire[]>(
      target,
      `${repo}/pulls?head=${encodeURIComponent(`${owner}:${branch}`)}&state=all&per_page=100`
    );
    requireInput(
      Array.isArray(listed) && listed.length < 100,
      "could not enumerate the branch's pull requests completely"
    );
    for (const pull of listed) {
      if (
        pull.head?.ref === branch &&
        pull.head.repo?.full_name === target.repo &&
        Number.isSafeInteger(pull.number)
      )
        candidates.add(pull.number);
    }
  }
  for (const number of candidates) {
    const pull = await reads.github(target, `${repo}/pulls/${number}`);
    if (
      pull?.number !== number ||
      !ownsBranch(run, pull.head?.ref) ||
      pull.base?.repo?.full_name !== target.repo
    )
      continue;
    if (
      pull.head.repo?.full_name !== target.repo &&
      !(run.pulls.includes(number) && pull.state === "closed" && !pull.head.repo)
    )
      continue;
    branches.add(pull.head.ref);
    if (!pulls.includes(number)) pulls.push(number);
  }
  run.pulls = pulls;
  run.branches = [...branches];
}

type ReviewRepository = { full_name: string; id: number; default_branch: string };
type ReviewRead = <T = Wire>(target: Target, path: string) => Promise<T>;

async function reviewRepository(target: ReviewTarget, read: ReviewRead = github) {
  const repository = await read<ReviewRepository>(target, `repos/${target.repo}`);
  requireInput(
    repository?.id === target.review.repositoryId && repository.full_name === target.repo,
    "fixture repository identity differs from the configured name and immutable ID"
  );
  requireInput(
    repository.default_branch && repository.default_branch !== target.baseBranch,
    "review-wait needs a fixture base separate from the repository default branch"
  );
  return repository;
}

async function readReviewPull(
  target: ReviewTarget,
  run: Manifest,
  number: number,
  read: ReviewRead = github
) {
  const pull = await read<ReviewPull>(target, `repos/${target.repo}/pulls/${number}`);
  requireInput(
    pull?.number === number &&
      ownsBranch(run, pull.head?.ref) &&
      pull.head.repo?.full_name === target.repo &&
      pull.base?.repo?.full_name === target.repo &&
      pull.head.repo.id === target.review.repositoryId &&
      pull.base.repo.id === target.review.repositoryId,
    "refusing a foreign pull request: repository IDs and issue-owned head branch must match"
  );
  requireInput(pull.base.ref === target.baseBranch, "fixture pull request has a different base");
  requireInput(
    positiveID(pull.id) && pull.node_id,
    "GitHub returned no immutable pull request identity"
  );
  const bound = run.reviewPull;
  requireInput(
    !bound || (bound.number === number && bound.id === pull.id && bound.branch === pull.head.ref),
    "pull request identity differs from the pull bound to this manifest"
  );
  requireInput(shaPattern.test(pull.head.sha), "pull request has no exact head SHA");
  requireInput(
    !bound?.head || bound.head === pull.head.sha,
    "pull request moved from the captured head"
  );
  return pull;
}

async function reviewRules(target: ReviewTarget) {
  const repository = await reviewRepository(target);
  const root = `repos/${target.repo}`;
  const [rules, ruleset] = await Promise.all([
    github<ReviewRule[]>(
      target,
      `${root}/rules/branches/${encodeURIComponent(target.baseBranch)}?per_page=100`
    ),
    github<{ id: number; target: string; enforcement: string; rules: ReviewRule[] }>(
      target,
      `${root}/rulesets/${target.review.rulesetId}?includes_parents=false`
    ),
  ]);
  requireInput(
    ruleset?.id === target.review.rulesetId &&
      ruleset.target === "branch" &&
      ruleset.enforcement === "active" &&
      Array.isArray(ruleset.rules),
    "fixture ruleset identity or active branch enforcement differs from the configured ruleset"
  );
  requireInput(
    Array.isArray(rules) && rules.length < 100,
    "could not read the effective fixture base rules whole"
  );
  const selected = rules.filter((rule) => rule?.ruleset_id === ruleset.id);
  requireInput(
    selected.some(
      (rule) =>
        rule.type === "pull_request" && rule.parameters?.required_approving_review_count === 1
    ) &&
      selected.some(
        (rule) =>
          rule.type === "required_status_checks" &&
          rule.parameters?.required_status_checks?.some((check) => check.context === "gate")
      ),
    "the configured ruleset must effectively require one approving review and the gate check on this base"
  );
  const approvalRules = rules.filter((rule) => rule?.type === "pull_request");
  requireInput(
    approvalRules.every((rule) => (rule.parameters?.required_approving_review_count ?? 0) <= 1),
    "the effective base rules require more than the one independent approval this case exercises"
  );
  requireInput(
    approvalRules.every((rule) => !rule.parameters?.require_code_owner_review),
    "the identity reader needs current code-owner eligibility for the fixture pull request's changed paths"
  );
  const reviewLastPush = approvalRules.some((rule) => rule.parameters?.require_last_push_approval);
  return { repository, rules, ruleset, reviewLastPush };
}

async function githubGraph<T>(query: string, variables: string[] = []) {
  const answer = parsed<{ data?: T; errors?: unknown[] } | null>(
    await command([
      "gh",
      "api",
      "--hostname",
      "github.com",
      "--method",
      "POST",
      "graphql",
      "-f",
      `query=${query}`,
      ...variables,
    ])
  );
  requireInput(answer?.data && !answer.errors?.length, "GitHub refused the GraphQL evidence read");
  return answer.data;
}

async function qualifiedReview(
  target: ReviewTarget,
  run: Manifest,
  pull?: ReviewPull,
  reviewLastPush = false
) {
  const reader = env.STAGING_RUN_REVIEW_IDENTITY_READER ?? "";
  requireInput(
    reader.startsWith("/"),
    "review-wait needs STAGING_RUN_REVIEW_IDENTITY_READER to read the existing implementer App and independent reviewer's effective fixture repository grant"
  );
  const identity = await nativeRecord([
    reader,
    "--issue",
    run.issue,
    "--repository",
    target.repo,
    "--repository-id",
    String(target.review.repositoryId),
    "--base",
    target.baseBranch,
    "--ruleset-id",
    String(target.review.rulesetId),
    ...(pull
      ? ["--number", String(pull.number), "--pull-id", String(pull.id), "--head", pull.head.sha]
      : []),
  ]).catch(() => {
    throw new InputError(
      "the identity reader could not read authenticated implementer App installation and reviewer grant on the fixture repository"
    );
  });
  const { implementer, reviewer } = parsed<{ implementer?: ReviewActor; reviewer?: ReviewActor }>(
    identity
  );
  const { viewer: driver } = await githubGraph<{ viewer?: { login: string; databaseId: number } }>(
    "query { viewer { login databaseId } }"
  ).catch(() => {
    throw new InputError(
      "the staging driver's GitHub credential must be able to read its authenticated GraphQL viewer and databaseId"
    );
  });
  const repoID = target.review.repositoryId;
  for (const [role, actor] of [
    ["implementer", implementer],
    ["reviewer", reviewer],
  ] as const) {
    requireInput(
      actor?.viewer?.login && positiveID(actor.viewer.id),
      `missing authenticated ${role} viewer identity`
    );
    if (actor.app || role === "implementer" || actor.viewer.login.endsWith("[bot]")) {
      requireInput(
        positiveID(actor.app?.id) &&
          actor.app.slug &&
          actor.viewer.login === `${actor.app.slug}[bot]` &&
          positiveID(actor.installation?.id) &&
          actor.installation.app_id === actor.app.id &&
          actor.installation.repository_id === repoID &&
          actor.installation.suspended_at === null,
        `missing current ${role} App and active installation evidence for the fixture repository`
      );
    }
    requireInput(
      actor.grant?.repository_id === repoID && actor.grant.pull_requests === "write",
      `the ${role} needs a current read of effective pull_requests: write on this repository`
    );
  }
  requireInput(
    implementer?.grant?.contents === "write",
    "the implementer App needs effective contents: write on this repository"
  );
  requireInput(
    ["WRITE", "MAINTAIN", "ADMIN"].includes(reviewer?.grant?.repository_permission ?? ""),
    "the reviewer needs a current effective GitHub repository permission of WRITE, MAINTAIN or ADMIN to qualify for required approval"
  );
  const author = implementer?.viewer;
  const approver = reviewer?.viewer;
  requireInput(
    driver?.login &&
      positiveID(driver.databaseId) &&
      author?.login &&
      approver?.login &&
      new Set([driver.login, author.login, approver.login].map((login) => login.toLowerCase()))
        .size === 3 &&
      new Set([driver.databaseId, author.id, approver.id]).size === 3 &&
      (!reviewer?.app || reviewer.app.id !== implementer.app?.id),
    "review-wait requires three distinct GitHub principals: driver, implementer App and eligible reviewer"
  );
  requireInput(
    !pull ||
      (pull.user?.type === "Bot" && pull.user.id === author.id && pull.user.login === author.login),
    "the configured implementer App is not the actual pull request author"
  );
  if (pull && reviewLastPush) {
    const ref = `refs/heads/${pull.head.ref}`;
    type Activity = { ref: string; after: string; activity_type: string; actor?: { id: number } };
    const activity = await github<Activity[]>(
      target,
      `repos/${target.repo}/activity?ref=${encodeURIComponent(ref)}&per_page=100`
    );
    const latest =
      Array.isArray(activity) &&
      activity.find(
        (entry) =>
          entry.ref === ref &&
          ["push", "force_push", "branch_creation"].includes(entry.activity_type)
      );
    requireInput(
      latest && latest.after === pull.head.sha && positiveID(latest.actor?.id),
      "latest-push approval requires a current repository activity read naming the pusher of the exact head"
    );
    requireInput(
      latest.actor?.id !== approver.id,
      "the proposed reviewer made the latest push and cannot satisfy the base rule"
    );
  }
  return {
    repository: target.repo,
    repository_id: repoID,
    ruleset: target.review.rulesetId,
    base: target.baseBranch,
    number: pull?.number,
    pull_id: pull?.id,
    head: pull?.head.sha,
    driver: driver.login,
    driver_id: driver.databaseId,
    author: author.login,
    author_id: author.id,
    reviewer: approver.login,
    reviewer_id: approver.id,
    implementer_app_id: implementer.app?.id,
    implementer_installation_id: implementer.installation?.id,
    ...(reviewer?.app
      ? { reviewer_app_id: reviewer.app.id, reviewer_installation_id: reviewer.installation?.id }
      : {}),
  };
}

async function reviewDocuments(
  target: ReviewTarget,
  dir: string,
  run: Manifest,
  expected: NonNullable<Manifest["reviewDocuments"]>
) {
  const checked: NonNullable<Manifest["reviewDocuments"]> = {};
  for (const name of reviewDocumentNames) {
    const digest = expected[name];
    requireInput(digest, `review-wait requires the uploaded ${name}`);
    const slug = name.replace(".", "-");
    const label = name === "plan.md" ? "Plan" : "Verification";
    type Artifact = {
      id: string;
      issue_key: string;
      slug: string;
      kind: string;
      latest_version: number;
    };
    const page = await dispatch<{ items: Artifact[]; total: number }>(
      target,
      dir,
      `/api/v2/artifacts?issue=${run.issue}&slug=${slug}&limit=2`
    );
    const artifact = page?.items?.[0];
    requireInput(
      page?.total === 1 &&
        page.items.length === 1 &&
        artifact?.issue_key === run.issue &&
        artifact.slug === slug &&
        artifact.kind === "doc" &&
        artifact.latest_version === 1 &&
        idPattern.test(artifact.id) &&
        (!digest.id || artifact.id === digest.id),
      `${label} must be the manifest issue's uploaded version 1 artifact`
    );
    const version = await dispatch<{ number: number; markdown: string }>(
      target,
      dir,
      `/api/v2/artifacts/${artifact.id}/versions/1`
    );
    requireInput(
      version?.number === 1 &&
        typeof version.markdown === "string" &&
        createHash("sha256").update(version.markdown).digest("hex") === digest.sha256,
      `Dispatch changed the uploaded ${label} version 1 bytes`
    );
    checked[name] = { id: artifact.id, sha256: digest.sha256 };
  }
  return checked;
}

async function nativeRecord(argv: string[]): Promise<string> {
  const stdout = await command(argv);
  const object: unknown = JSON.parse(stdout);
  if (object === null || typeof object !== "object" || Array.isArray(object)) {
    throw new Error("native evidence reader must return exactly one JSON object");
  }
  return stdout;
}

async function reviewRows(target: ReviewTarget, number: number) {
  const rows: ReviewRow[] = [];
  const ids = new Set<number>();
  for (let page = 1; page <= 100; page++) {
    const batch = await github<ReviewRow[]>(
      target,
      `repos/${target.repo}/pulls/${number}/reviews?per_page=100&page=${page}`
    );
    requireInput(Array.isArray(batch) && batch.length <= 100, "invalid page of GitHub reviews");
    for (const review of batch) {
      requireInput(
        positiveID(review?.id) && !ids.has(review.id),
        "GitHub reviews did not paginate whole"
      );
      ids.add(review.id);
      rows.push(review);
    }
    if (batch.length < 100) return rows;
  }
  throw new InputError("GitHub pull request reviews exceed the 100-page evidence bound");
}

async function reviewChecks(target: ReviewTarget, head: string) {
  type Check = { id: number; head_sha: string };
  const check_runs: Check[] = [];
  const ids = new Set<number>();
  let total: number | undefined;
  for (let page = 1; page <= 100; page++) {
    const response = await github<{ total_count: number; check_runs: Check[] }>(
      target,
      `repos/${target.repo}/commits/${head}/check-runs?per_page=100&filter=all&page=${page}`
    );
    requireInput(
      Array.isArray(response?.check_runs) &&
        response.check_runs.length <= 100 &&
        Number.isSafeInteger(response.total_count) &&
        response.total_count >= 0 &&
        (total === undefined || total === response.total_count),
      "GitHub check run totals changed or a page was invalid"
    );
    total = response.total_count;
    for (const check of response.check_runs) {
      requireInput(
        positiveID(check?.id) && check.head_sha === head && !ids.has(check.id),
        "GitHub check runs did not paginate whole at the exact head"
      );
      ids.add(check.id);
      check_runs.push(check);
    }
    if (check_runs.length === total) return { ...response, check_runs };
    requireInput(
      response.check_runs.length === 100 && check_runs.length < total,
      "GitHub check runs were incomplete"
    );
  }
  throw new InputError("GitHub check runs exceed the 100-page evidence bound");
}

type WorkflowPull = { repository: string; repository_id: number; number: number; pull_id: number };
type ReviewWait = {
  id: string;
  task_key: string;
  attempt: string;
  launch: number;
  session: string;
  current: boolean;
  ended_at?: string;
};
type ReviewWorkflow = {
  issue: string;
  attempts?: {
    id: string;
    task_key: string;
    definition?: { role: string };
    launches?: {
      session: string;
      number: number;
      placement?: {
        repository?: string;
        repository_id?: number;
        pull_request?: number;
        pull_id?: number;
        revision?: string;
      };
    }[];
  }[];
  people?: { waits?: { task_wait?: ReviewWait }[] };
};
type ReviewPrincipals = WorkflowPull & {
  ruleset: number;
  base: string;
  head: string;
  reviewer: string;
  reviewer_id: number;
};
type ReviewCut = {
  pull: ReviewPull;
  principals: ReviewPrincipals;
  reviews: ReviewRow[];
  wait: ReviewWait;
};

async function captureReview(
  target: ReviewTarget,
  run: Manifest,
  dir: string,
  label: string,
  session: string,
  get: <T>(name: string, read: () => Promise<T>) => Promise<T | undefined>,
  required: string[]
): Promise<ReviewCut> {
  const need = <T>(name: string, read: () => Promise<T>) => {
    required.push(name);
    return get(name, read);
  };
  const fixture = await reviewRules(target);
  await need("repository.json", async () => fixture.repository);
  await need("fixture-base-rules.json", async () => fixture.rules);
  await need("fixture-ruleset.json", async () => fixture.ruleset);
  requireInput(
    run.reviewPull,
    "track the manifest-owned pull request with track-pr before capture"
  );
  const number = run.reviewPull.number;
  const pulls = await need("prs.json", async () => [await readReviewPull(target, run, number)]);
  const pull = pulls?.[0];
  requireInput(pull, "the manifest-owned pull request could not be read");
  const prefix = `pr-${number}`;
  const decision = await need(`${prefix}-decision.json`, async () => {
    const { node } = await githubGraph<{ node?: ReviewDecision }>(
      "query($pull: ID!) { node(id: $pull) { ... on PullRequest { id reviewDecision headRefOid mergeable } } }",
      ["-f", `pull=${pull.node_id}`]
    );
    requireInput(
      node?.id === pull.node_id && node.headRefOid === pull.head.sha,
      "GitHub review decision names a different pull request or head"
    );
    requireInput(
      typeof node.mergeable === "string" && typeof node.reviewDecision === "string",
      "GitHub returned no review decision or mergeability for the exact head"
    );
    return {
      reviewDecision: node.reviewDecision,
      headRefOid: node.headRefOid,
      mergeable: node.mergeable,
    };
  });
  const reviews = await need(`${prefix}-reviews.json`, () => reviewRows(target, number));
  await need(`${prefix}-checks.json`, () => reviewChecks(target, pull.head.sha));
  await need("comments.json", async () => {
    const rows = await readRows(
      (p) => dispatch(target, dir, p),
      `/api/v2/issues/${run.issue}/comments`
    );
    requireInput(
      rows.every((comment) => comment.issue_key === run.issue),
      "Dispatch returned a comment from a different issue"
    );
    return rows;
  });
  const workflow = await need("workflow.json", async () => {
    const data = await dispatch<ReviewWorkflow>(
      target,
      dir,
      `/api/v2/issues/${run.issue}/workflow`
    );
    requireInput(
      data?.issue === run.issue && Array.isArray(data.attempts),
      "Dispatch returned workflow for a different issue"
    );
    return data;
  });
  const launches = workflow?.attempts?.flatMap((attempt) =>
    attempt.definition?.role === "merger"
      ? (attempt.launches ?? [])
          .filter((entry) => entry.session === session)
          .map((launch) => ({ attempt, launch }))
      : []
  );
  const match = launches?.[0];
  const placement = match?.launch.placement;
  requireInput(
    launches?.length === 1 &&
      match?.attempt.id &&
      match.attempt.task_key &&
      positiveID(match.launch.number) &&
      placement?.repository === target.repo &&
      placement.repository_id === target.review.repositoryId &&
      placement.pull_request === number &&
      placement.pull_id === pull.id &&
      placement.revision === pull.head.sha,
    "--session must identify one native merger launch placement for this repository, pull request and exact head"
  );
  const { attempt: merger, launch } = match;
  const waits = workflow?.people?.waits?.flatMap(({ task_wait: wait }) =>
    wait?.attempt === merger.id &&
    wait.session === session &&
    wait.task_key === merger.task_key &&
    wait.launch === launch.number &&
    (label === "before-review"
      ? wait.current && !wait.ended_at
      : wait.id === run.reviewPull?.waitId)
      ? [wait]
      : []
  );
  const wait = waits?.[0];
  requireInput(
    waits?.length === 1 && wait?.id,
    "the merger launch has no unique native wait for this review capture"
  );
  const principals =
    label === "before-review"
      ? await need("review-principals.json", () =>
          qualifiedReview(target, run, pull, fixture.reviewLastPush)
        )
      : parsed<ReviewPrincipals>(
          await readFile(join(dir, "snapshots", "before-review", "review-principals.json"), "utf8")
        );
  requireInput(
    principals?.repository === target.repo &&
      principals.repository_id === target.review.repositoryId &&
      principals.ruleset === target.review.rulesetId &&
      principals.base === target.baseBranch &&
      principals.number === number &&
      principals.pull_id === pull.id &&
      principals.head === pull.head.sha &&
      positiveID(principals.reviewer_id),
    "qualification must bind this repository, base, ruleset, immutable pull request and exact head"
  );
  requireInput(reviews, "GitHub did not return the pull request reviews whole");
  if (label === "before-review") {
    requireInput(
      pull.state === "open" &&
        pull.merged === false &&
        decision?.reviewDecision === "REVIEW_REQUIRED" &&
        decision.mergeable === "MERGEABLE" &&
        !reviews.some(
          (review) => review.commit_id === pull.head.sha && review.state === "APPROVED"
        ),
      "the before-review pull must be open and mergeable with its required approval absent"
    );
  } else {
    requireInput(
      decision?.reviewDecision === "APPROVED",
      "GitHub did not record approval on the captured head"
    );
    const beforeRules = parsed<unknown>(
      await readFile(join(dir, "snapshots", "before-review", "fixture-base-rules.json"), "utf8")
    );
    requireInput(
      isDeepStrictEqual(beforeRules, fixture.rules),
      "effective fixture base rules changed after before-review"
    );
  }
  return {
    pull,
    reviews,
    wait,
    principals: {
      ...principals,
      number,
      pull_id: pull.id,
      head: pull.head.sha,
      reviewer_id: principals.reviewer_id,
    },
  };
}

async function capture(
  target: Target,
  dir: string,
  run: Manifest,
  label: string,
  explicitSessions: string[]
) {
  requireInput(idPattern.test(label) && !label.includes(".."), "capture needs a safe --label");
  const review = reviewTarget(target) ? target : undefined;
  const mergerSession = explicitSessions[0] ?? "";
  if (review) {
    requireInput(
      (label === "before-review" || label === "end") && explicitSessions.length === 1,
      "review-wait capture needs --label before-review or end and one explicit merger --session"
    );
    requireInput(
      label !== "end" ||
        (run.reviewPull?.head &&
          run.reviewPull.waitId &&
          run.reviewPull.mergerSession === mergerSession),
      "end capture needs the exact head and merger session from a complete before-review capture"
    );
  }
  const root = join(dir, "snapshots");
  await mkdir(root, { mode: 0o700, recursive: true });
  const out = join(root, label);
  await mkdir(out, { mode: 0o700 });
  const files: string[] = [];
  const errors: Record<string, string> = {};
  const core = ["issue.json", "events.json", "steps.json"];
  const path = `/api/v2/issues/${run.issue}`;
  const api = (p: string) => dispatch(target, dir, p);
  const get = async <T>(name: string, read: () => Promise<T>) => {
    try {
      const data = await read();
      await save(out, name, data);
      files.push(name);
      return data;
    } catch (e) {
      errors[name] = e instanceof Error ? e.message : "read failed";
      return undefined;
    }
  };
  const inventory = await get("inventory.json", async () => {
    await discover(target, dir, run);
    return { branches: run.branches, pulls: run.pulls };
  });
  await get("issue.json", () => api(`${path}?include=${capturedIssueMembers}`));
  await get("events.json", () => readEvents(api, path));
  const steps = await get("steps.json", () => readSteps(api, run.issue));
  const holders = await get("role-holders.json", () => api(roleHolderSetPath(run.issue)));
  const handoffs = await get("handoffs.json", () => readRows(api, `${path}/handoffs`));
  await get("results.json", async () => ({
    issue: run.issue,
    checks: await readRows(api, `${path}/checks`),
  }));
  await get("results.txt", () => cli(target, dir, ["results", "--issue", run.issue]));
  await get("issues.json", () =>
    api(`/api/v2/issues?project=${target.project}&open=true&limit=250`)
  );
  await get("daemon.json", () => api(`/api/v2/projects/${target.project}/legion/daemon`));
  const doc = steps?.tasks?.find((task) => task.document?.artifact_id)?.document;
  const draftArgs = ["doc-read", "--issue", run.issue, "--artifact", "plan-md"];
  await get("plan.md", () =>
    cli(target, dir, [...draftArgs, ...(doc ? ["--version", String(doc.version)] : [])])
  );
  if (doc && idPattern.test(doc.artifact_id) && Number.isSafeInteger(doc.version)) {
    await get("plan-version.json", () =>
      api(`/api/v2/artifacts/${doc.artifact_id}/versions/${doc.version}?include=blocks`)
    );
  } else errors["plan-version.json"] = "no selected immutable plan was recorded";
  await get("plan-blocks.txt", () => cli(target, dir, [...draftArgs, "--blocks"]));
  await mkdir(join(out, "handoff-bodies"), { mode: 0o700 });
  for (const { id } of handoffs ?? []) {
    if (typeof id === "string" && idPattern.test(id))
      await get(`handoff-bodies/${id}.json`, () => api(`/api/v2/handoffs/${id}`));
  }
  let pulls: Wire[] | undefined;
  if (inventory === undefined)
    errors["prs.json"] = "the run's pull requests were not discovered whole (inventory.json)";
  else if (!review)
    pulls = await get("prs.json", async () => {
      const rows = await Promise.all(
        run.pulls.map((id) => github(target, `repos/${target.repo}/pulls/${id}`))
      );
      requireInput(
        !target.baseBranch || rows.every((pull) => pull.base?.ref === target.baseBranch),
        "a fixture pull request targets a different base branch"
      );
      return rows;
    });
  let reviewCut: ReviewCut | undefined;
  if (review && inventory !== undefined) {
    try {
      reviewCut = await captureReview(review, run, dir, label, mergerSession, get, core);
    } catch (e) {
      errors["review-scope"] = e instanceof Error ? e.message : "review scope could not be read";
    }
  }
  if (target.mode === "single-node") {
    const repo = `repos/${target.repo}`;
    const repository = await get("repository.json", () => github(target, repo));
    await get(
      target.baseBranch ? "fixture-base-rules.json" : "default-branch-rules.json",
      async () => {
        const base = target.baseBranch ?? repository?.default_branch;
        requireInput(base, "GitHub did not name the fixture base branch");
        const branch = encodeURIComponent(base);
        const rules = await github<unknown[]>(
          target,
          `${repo}/rules/branches/${branch}?per_page=100`
        );
        requireInput(Array.isArray(rules) && rules.length < 100, "could not read the rules whole");
        return rules;
      }
    );
  }
  for (const pull of pulls ?? []) {
    if (!Number.isSafeInteger(pull.number) || !run.pulls.includes(pull.number)) continue;
    await get(`pr-${pull.number}-reviews.json`, () =>
      github(target, `repos/${target.repo}/pulls/${pull.number}/reviews?per_page=100`)
    );
    if (/^[a-f0-9]{40}$/.test(pull.head?.sha))
      await get(`pr-${pull.number}-checks.json`, () =>
        github(
          target,
          `repos/${target.repo}/commits/${pull.head.sha}/check-runs?per_page=100${target.mode === "single-node" ? "&filter=all" : ""}`
        )
      );
    else errors[`pr-${pull.number}-checks.json`] = "pull request has no exact head SHA";
  }
  if (!review || reviewCut)
    await get("pushes.json", () =>
      Promise.all(
        run.branches.map(async (branch) => ({
          branch,
          activity: await github(
            target,
            `repos/${target.repo}/activity?ref=${encodeURIComponent(`refs/heads/${branch}`)}&activity_type=push&per_page=100`
          ),
        }))
      )
    );
  const sessions = new Set<string>(review && !reviewCut ? [] : explicitSessions);
  if (!review) {
    for (const task of steps?.tasks ?? [])
      for (const step of task.steps ?? []) if (step.session) sessions.add(step.session);
    for (const role of (Array.isArray(holders) ? holders : holders?.holders) ?? [])
      if (role.session) sessions.add(role.session);
  }
  await mkdir(join(out, "sessions"), { mode: 0o700 });
  for (const session of sessions) {
    if (!idPattern.test(session)) continue;
    await get(`sessions/${session}-messages.json`, () =>
      readRows(api, `/api/v2/agents/${session}/messages`)
    );
    const reader = env.STAGING_RUN_TRANSCRIPT_READER;
    if (reader?.startsWith("/")) {
      await get(`sessions/${session}.json`, async () => {
        const raw = await nativeRecord([reader, "--session", session]);
        if (review) {
          type Journal = { entries?: { type?: string; id?: string }[] };
          const { entries } = parsed<Journal>(raw);
          const headers =
            Array.isArray(entries) && entries.filter((entry) => entry?.type === "session");
          requireInput(
            Array.isArray(headers) && headers.length === 1 && headers[0]?.id === session,
            "the authorized transcript reader must return raw journal entries with this merger's session header"
          );
          if (label === "end") {
            const before = parsed<Journal>(
              await readFile(
                join(dir, "snapshots", "before-review", "sessions", `${session}.json`),
                "utf8"
              )
            ).entries;
            requireInput(
              Array.isArray(before) &&
                entries &&
                entries.length > before.length &&
                isDeepStrictEqual(before, entries.slice(0, before.length)),
              "the end journal must extend the raw before-review journal for the same session"
            );
          }
        }
        return raw;
      });
    } else errors[`sessions/${session}.json`] = "no authorized transcript reader configured";
  }
  const receipts = env.STAGING_RUN_CONTROLLER_READER;
  if (receipts?.startsWith("/")) {
    await get("controller-receipts.json", async () => {
      const raw = await nativeRecord([receipts, "--issue", run.issue, "--label", label]);
      if (reviewCut) {
        const { pull, principals, reviews, wait } = reviewCut;
        const controller = parsed<{
          github_reviews?: (WorkflowPull & {
            head: string;
            review_id: number;
            action: string;
            state: string;
            delivery_id: string;
            delivery_key: string;
            launcher_message_id: string;
            received_at: string;
          })[];
          merger_mailbox?: {
            issue: string;
            task_key: string;
            attempt: string;
            launch: number;
            session: string;
            wait_id: string;
            complete: boolean;
            converted: boolean;
            covered_from: string;
            covered_through: string;
            news: unknown[];
            turns_complete?: boolean;
            turns?: {
              id: string;
              conversation: string;
              started: string;
              kind: string;
              message?: string;
            }[];
            messages?: Record<string, { conversation: string; proof: string; proof_turn: string }>;
            resumed_turn?: {
              id: string;
              session: string;
              started_at: string;
              message_id: string;
              conversation: string;
              delivery_ids: string[];
            };
          };
        }>(raw);
        requireInput(
          Array.isArray(controller.github_reviews),
          "the authorized controller reader must supply the github_reviews delivery projection"
        );
        if (label === "end") {
          const mailbox = controller.merger_mailbox;
          const approval = controller.github_reviews.find(
            (row) =>
              row?.repository === principals.repository &&
              row.repository_id === principals.repository_id &&
              row.number === pull.number &&
              row.pull_id === pull.id &&
              row.head === pull.head.sha &&
              row.action === "submitted" &&
              row.state?.toLowerCase() === "approved" &&
              row.delivery_id &&
              row.delivery_key &&
              Number.isFinite(Date.parse(row.received_at)) &&
              reviews.some(
                (entry) =>
                  entry.id === row.review_id &&
                  entry.commit_id === row.head &&
                  entry.state === "APPROVED" &&
                  entry.user?.id === principals.reviewer_id &&
                  entry.user.login === principals.reviewer
              )
          );
          requireInput(
            approval &&
              mailbox?.issue === run.issue &&
              mailbox.task_key === wait.task_key &&
              mailbox.attempt === wait.attempt &&
              mailbox.launch === wait.launch &&
              mailbox.session === wait.session &&
              mailbox.wait_id === wait.id &&
              mailbox.complete === true &&
              mailbox.converted === true &&
              Number.isFinite(Date.parse(mailbox.covered_from)) &&
              Number.isFinite(Date.parse(mailbox.covered_through)) &&
              Array.isArray(mailbox.news),
            "the authorized controller reader must supply the exact approved github_reviews delivery and this merger session's mailbox receipt"
          );
          const turn = mailbox.resumed_turn;
          requireInput(
            typeof turn?.id === "string" &&
              turn.id.trim() &&
              turn.session === wait.session &&
              typeof turn.started_at === "string" &&
              typeof turn.message_id === "string" &&
              turn.message_id.trim() &&
              turn.message_id === approval.launcher_message_id &&
              typeof turn.conversation === "string" &&
              turn.conversation.trim() &&
              Number.isFinite(Date.parse(turn.started_at)) &&
              Array.isArray(turn.delivery_ids) &&
              turn.delivery_ids.length === 1 &&
              turn.delivery_ids[0] === approval.delivery_id,
            "the authorized controller reader must supply resumed_turn id, session, started_at, message_id and conversation for the exact review delivery"
          );
          requireInput(
            mailbox.turns_complete === true &&
              Array.isArray(mailbox.turns) &&
              mailbox.messages &&
              typeof mailbox.messages === "object" &&
              !Array.isArray(mailbox.messages),
            "the authorized controller reader must supply complete native launcher turns and message proofs for the mailbox interval"
          );
          const nativeTurns = mailbox.turns.filter((entry) => entry?.id === turn.id);
          const nativeTurn = nativeTurns[0];
          const message = Object.hasOwn(mailbox.messages, turn.message_id)
            ? mailbox.messages[turn.message_id]
            : undefined;
          requireInput(
            nativeTurns.length === 1 &&
              nativeTurn?.kind === "work" &&
              nativeTurn.conversation === turn.conversation &&
              Date.parse(nativeTurn.started) === Date.parse(turn.started_at) &&
              message?.conversation === turn.conversation &&
              message.proof_turn === turn.id &&
              (message.proof === "turn" || message.proof === "read"),
            "resumed_turn must match a native launcher turn and that turn's message proof"
          );
        }
      }
      return raw;
    });
  } else {
    errors["controller-receipts.json"] =
      "no authorized daemon, pod and Envoy receipt reader configured";
  }
  if (review && reviewCut) {
    try {
      const current = await readReviewPull(review, run, reviewCut.pull.number);
      requireInput(
        current.head.sha === reviewCut.pull.head.sha &&
          current.user?.id === reviewCut.pull.user?.id,
        "the tracked pull request's head or author changed during capture"
      );
    } catch (e) {
      errors["review-scope"] =
        e instanceof Error ? e.message : "review scope changed during capture";
    }
  }
  const index = { issue: run.issue, at: new Date().toISOString(), files, errors };
  await save(out, "index.json", index);
  if (target.mode === "staging") {
    core.push("controller-receipts.json", ...explicitSessions.map((id) => `sessions/${id}.json`));
    run.captured =
      core.every((name) => files.includes(name)) &&
      (!review || Boolean(reviewCut && !errors["review-scope"]));
    if (run.captured && reviewCut && run.reviewPull && label === "before-review") {
      run.reviewPull.head = reviewCut.pull.head.sha;
      run.reviewPull.mergerSession = mergerSession;
      run.reviewPull.waitId = reviewCut.wait.id;
    }
  } else {
    run.captured ||= core.every((name) => files.includes(name));
  }
  return index;
}

const single = { type: "string" } as const;
const boolean = { type: "boolean" } as const;

async function main() {
  const [action, ...args] = process.argv.slice(2);
  if (!action || action === "--help") {
    console.log(
      "staging-run.ts create|start|watch|capture|track-branch|track-pr|qualify-review|open-own-work-pull|update-verification|cleanup --run-dir DIR"
    );
    return;
  }
  const accepted: Record<string, string[]> = {
    create: ["case", "spec-file", "plan-file", "verification-file", "parent"],
    start: [],
    watch: [
      "until",
      "until-role",
      "until-event",
      "until-plan",
      "timeout",
      "session",
      "completed",
      "after-seq",
      "after-capture",
      "commit",
      "fix-check",
    ],
    capture: ["label", "session"],
    "track-pr": ["number"],
    "qualify-review": [],
    "track-branch": ["name"],
    "open-own-work-pull": ["name", "commit", "author"],
    "update-verification": ["verification-file"],
    cleanup: ["abort"],
  };
  requireInput(Object.hasOwn(accepted, action), "unknown staging runner command");
  const { values: v } = parseArgs({
    args,
    strict: true,
    options: {
      "run-dir": single,
      case: single,
      "spec-file": single,
      "plan-file": single,
      "verification-file": single,
      parent: single,
      until: single,
      "until-role": single,
      "until-event": single,
      "until-plan": boolean,
      timeout: single,
      "after-seq": single,
      "after-capture": single,
      completed: boolean,
      commit: single,
      "fix-check": single,
      label: single,
      session: { type: "string", multiple: true },
      number: single,
      name: single,
      author: single,
      abort: boolean,
    },
  });
  requireInput(
    Object.keys(v).every((key) => key === "run-dir" || accepted[action]?.includes(key)),
    `an option is not valid for ${action}`
  );
  const target = configuration();
  const review = reviewTarget(target) ? target : undefined;
  requireInput(
    action !== "qualify-review" || review,
    "qualify-review requires explicit staging review-wait"
  );
  requireInput(v["run-dir"], "--run-dir is required");
  const dir = resolve(v["run-dir"]);
  const manifestFile = join(dir, "manifest.json");
  const api = (path: string) => dispatch(target, dir, path);
  if (action === "create") {
    requireInput(
      v.case && idPattern.test(v.case) && v["spec-file"],
      "create needs --case LABEL and --spec-file FILE"
    );
    requireInput(
      target.mode !== "staging" || Boolean(review) === (v.case === "review-wait"),
      "staging review-wait requires both STAGING_RUN_CASE=review-wait and create --case review-wait"
    );
    if (review) {
      requireInput(
        v["plan-file"] && v["verification-file"],
        "review-wait create needs --plan-file and --verification-file"
      );
      await reviewRules(review);
    }
    const spec = await readFile(v["spec-file"], "utf8");
    const docs = await Promise.all(
      (["plan-file", "verification-file"] as const).flatMap((kind) => {
        const file = v[kind];
        return file
          ? [readFile(file, "utf8").then((text) => [kind.replace("-file", ".md"), text] as const)]
          : [];
      })
    );
    if (v.parent) {
      requireInput(issuePattern.test(v.parent), "invalid parent issue key");
      const parent = await api(`/api/v2/issues/${v.parent}`);
      requireInput(
        parent.project === target.project &&
          parent.repo === target.repo &&
          parent.title?.startsWith(titlePrefix),
        "parent must be a runner-created issue on the same target"
      );
    } else if (target.mode === "single-node") await requireUnusedProject(target);
    await mkdir(dir, { mode: 0o700 });
    const title = `${titlePrefix}${v.case} ${randomUUID()}]`;
    const created = await cli(
      target,
      dir,
      [
        "issue",
        "--title",
        title,
        "--project",
        target.project,
        "--repo",
        target.repo,
        "--spec-file",
        "-",
        ...(v.parent ? ["--parent", v.parent] : []),
      ],
      spec
    );
    const key = /^Created ([A-Z][A-Z0-9]{0,9}-[1-9]\d*): /.exec(created)?.[1] ?? "";
    requireInput(key.startsWith(`${target.project}-`), "create returned no issue key");
    const run: Manifest = {
      target,
      issue: key,
      title,
      branches: [],
      pulls: [],
      captured: false,
    };
    await save(dir, "manifest.json", run);
    console.error(`created ${run.issue}`);
    const submitted: NonNullable<Manifest["reviewDocuments"]> = {};
    for (const [name, markdown] of docs) {
      const content = markdown.replaceAll("{{ISSUE}}", run.issue);
      await cli(
        target,
        dir,
        ["artifact", "--issue", run.issue, "--name", name, "--content-file", "-"],
        content
      );
      if (review)
        submitted[name] = { id: "", sha256: createHash("sha256").update(content).digest("hex") };
    }
    if (review) {
      run.reviewDocuments = await reviewDocuments(review, dir, run, submitted);
      await save(dir, "manifest.json", run);
    }
    console.log(JSON.stringify({ issue: run.issue, case: v.case }));
    return;
  }
  const lock = join(dir, ".lock");
  const readOnly = action === "watch" || action === "qualify-review";
  if (!readOnly) await mkdir(lock, { mode: 0o700 });
  try {
    const run = parsed<Manifest>(await readFile(manifestFile, "utf8"));
    requireInput(
      same(target, run) && issuePattern.test(run.issue) && run.title.startsWith(titlePrefix),
      "run manifest is not bound to the selected target"
    );
    requireInput(
      Array.isArray(run.branches) &&
        run.branches.every((branch) => ownsBranch(run, branch)) &&
        Array.isArray(run.pulls) &&
        run.pulls.every((number) => Number.isSafeInteger(number) && number > 0),
      "manifest contains a foreign branch or invalid pull request number"
    );
    if (review) {
      const bound = run.reviewPull;
      requireInput(
        run.title.startsWith(`${titlePrefix}review-wait `) &&
          (bound
            ? run.pulls.length === 1 &&
              run.pulls[0] === bound.number &&
              positiveID(bound.id) &&
              ownsBranch(run, bound.branch) &&
              run.branches.includes(bound.branch) &&
              shaPattern.test(bound.trackedHead) &&
              (!bound.head ||
                (shaPattern.test(bound.head) &&
                  idPattern.test(bound.mergerSession ?? "") &&
                  bound.waitId))
            : run.pulls.length === 0),
        "manifest must bind exactly one valid review-wait pull request or none before tracking"
      );
    }
    const path = `/api/v2/issues/${run.issue}`;
    const issue = await api(path);
    validateIssue(target, issue, run);
    requireInput(Number.isSafeInteger(issue.last_seq), "issue has no native last event sequence");
    const setStatus = async (status: string, args: string[] = []) => {
      await cli(target, dir, [
        "issue-update",
        "--issue",
        run.issue,
        "--expected-sequence",
        String(issue.last_seq),
        "--status",
        status,
        ...args,
      ]);
      return api(path);
    };
    const repo = `repos/${target.repo}`;
    let result: unknown;
    switch (action) {
      case "start": {
        requireInput(
          issue.status === "triage" || issue.status === "todo",
          "only an unclosed test issue may start"
        );
        if (review) {
          await reviewRules(review);
          const documents = run.reviewDocuments ?? {};
          requireInput(
            reviewDocumentNames.every((name) => documents[name]?.id),
            "review-wait start requires the uploaded Plan and Verification IDs from create"
          );
          await reviewDocuments(review, dir, run, documents);
          await qualifiedReview(review, run);
        }
        result = await setStatus("todo", ["--labels-add", "legion"]);
        break;
      }
      case "open-own-work-pull": {
        requireInput(
          v.name && v.commit && v.author && run.pulls.length === 0,
          "open-own-work-pull needs a branch, a commit, an author and an unopened fixture"
        );
        const pull = await openOwnWorkPull(run, v.name, v.commit, v.author);
        run.pulls.push(pull.number);
        if (!run.branches.includes(v.name)) run.branches.push(v.name);
        result = pull;
        break;
      }
      case "update-verification": {
        requireInput(
          target.mode === "single-node" && issue.status !== "done" && v["verification-file"],
          "update-verification requires an open single-node issue and --verification-file"
        );
        const markdown = (await readFile(v["verification-file"], "utf8")).replaceAll(
          "{{ISSUE}}",
          run.issue
        );
        const current = await cli(target, dir, [
          "doc-read",
          "--issue",
          run.issue,
          "--artifact",
          "verification-md",
        ]);
        const token = /^Document token: (\S+)$/m.exec(current)?.[1];
        requireInput(token, "the scratch Verification read returned no document token");
        result = await cli(
          target,
          dir,
          [
            "artifact",
            "--issue",
            run.issue,
            "--name",
            "verification.md",
            "--content-file",
            "-",
            "--force",
            "--precondition-json",
            JSON.stringify({ document: token }),
          ],
          markdown
        );
        break;
      }
      case "track-branch": {
        requireInput(
          v.name && ownsBranch(run, v.name),
          "branch does not belong to the run's issue"
        );
        if (review) await reviewRepository(review);
        const ref = await github(target, `${repo}/git/ref/heads/${encodeURIComponent(v.name)}`);
        requireInput(ref.ref === `refs/heads/${v.name}`, "GitHub returned a different branch");
        if (!run.branches.includes(v.name)) run.branches.push(v.name);
        result = run;
        break;
      }
      case "track-pr": {
        const number = Number(v.number);
        requireInput(
          Number.isSafeInteger(number) && number > 0,
          "track-pr needs a positive --number"
        );
        if (review) await reviewRepository(review);
        const pull = review
          ? await readReviewPull(review, run, number)
          : await github(target, `${repo}/pulls/${number}`);
        if (review) {
          requireInput(positiveID(pull.id), "GitHub returned no immutable pull request ID");
          run.reviewPull ??= {
            number,
            id: pull.id,
            branch: pull.head.ref,
            trackedHead: pull.head.sha,
          };
        } else {
          requireInput(
            pull?.number === number &&
              pull.head?.repo?.full_name === target.repo &&
              pull.base?.repo?.full_name === target.repo &&
              ownsBranch(run, pull.head.ref),
            "pull request does not belong to the run's issue and repository"
          );
        }
        if (!run.pulls.includes(number)) run.pulls.push(number);
        if (!run.branches.includes(pull.head.ref)) run.branches.push(pull.head.ref);
        result = run;
        break;
      }
      case "qualify-review": {
        requireInput(
          review && run.reviewPull,
          "qualify-review requires explicit staging review-wait and a tracked pull request"
        );
        const fixture = await reviewRules(review);
        const pull = await readReviewPull(review, run, run.reviewPull.number);
        result = await qualifiedReview(review, run, pull, fixture.reviewLastPush);
        if (run.reviewPull.head) {
          const baseline = parsed<unknown>(
            await readFile(
              join(dir, "snapshots", "before-review", "review-principals.json"),
              "utf8"
            )
          );
          requireInput(
            isDeepStrictEqual(baseline, result),
            "qualified principals changed from the before-review capture"
          );
          const baselineRules = parsed<unknown>(
            await readFile(
              join(dir, "snapshots", "before-review", "fixture-base-rules.json"),
              "utf8"
            )
          );
          requireInput(
            isDeepStrictEqual(baselineRules, fixture.rules),
            "effective fixture base rules changed after before-review"
          );
          const current = await readReviewPull(review, run, run.reviewPull.number);
          requireInput(
            current.state === "open" &&
              current.merged === false &&
              current.user?.id === pull.user?.id,
            "the captured pull request must still be open under the qualified author"
          );
        }
        break;
      }
      case "watch": {
        const timeout = Number(v.timeout ?? "600");
        const after = Number(v["after-seq"] ?? "0");
        requireInput(
          [v.until, v["until-role"], v["until-event"], v["until-plan"]].filter(Boolean).length ===
            1 &&
            Number.isSafeInteger(timeout) &&
            timeout > 0 &&
            timeout <= 10800 &&
            Number.isSafeInteger(after) &&
            after >= 0,
          "watch needs one condition and valid bounds"
        );
        requireInput(
          !(v.completed || v.commit || v["fix-check"] || v["after-capture"] || v.session) ||
            v["until-role"],
          "step filters need --until-role"
        );
        requireInput(
          !v.session || (v.session.length === 1 && idPattern.test(v.session[0] ?? "")),
          "watch accepts one valid --session"
        );
        const baseline = new Set<string>();
        if (v["after-capture"]) {
          requireInput(idPattern.test(v["after-capture"]), "invalid baseline capture label");
          const saved = parsed<Wire>(
            await readFile(join(dir, "snapshots", v["after-capture"], "steps.json"), "utf8")
          );
          requireInput(
            saved.issue === run.issue && Array.isArray(saved.tasks),
            "baseline is not a steps read for this issue"
          );
          for (const task of saved.tasks)
            for (const step of task.steps ?? []) baseline.add(step.id);
        }
        const deadline = performance.now() + timeout * 1000;
        do {
          if (v.until) {
            const observed = await api(path);
            if (observed.status === v.until) {
              result = observed;
              break;
            }
          } else if (v["until-event"]) {
            result = (await readEvents(api, path, after)).find(
              (event) => event.type === v["until-event"]
            );
            if (result) break;
          } else if (v["until-plan"]) {
            const steps = await readSteps(api, run.issue);
            result = steps.tasks.find(
              (task) => task.document?.artifact_id && task.document.version > 0
            )?.document;
            if (result) break;
          } else if (v.completed || v.commit || v["fix-check"] || v["after-capture"]) {
            const steps = await readSteps(api, run.issue);
            result = steps.tasks
              .flatMap((task) => task.steps ?? [])
              .find(
                (step) =>
                  step.role === v["until-role"] &&
                  step.ended_at &&
                  !baseline.has(step.id) &&
                  (!v.completed || step.result === "passed") &&
                  (!v.session || step.session === v.session[0]) &&
                  (!v.commit || step.end_commit === v.commit) &&
                  (!v["fix-check"] || step.fix_check === v["fix-check"])
              );
            if (result) break;
          } else {
            const holders = await api(roleHolderSetPath(run.issue));
            result = (holders.holders ?? []).find(
              (holder) =>
                holder.role === v["until-role"] && (!v.session || holder.session === v.session[0])
            );
            if (result) break;
          }
          if (performance.now() < deadline)
            await Bun.sleep(Math.min(1000, deadline - performance.now()));
        } while (performance.now() < deadline);
        if (!result)
          throw new Error(
            `watch timed out after ${timeout}s for ${v.until ?? v["until-role"] ?? v["until-event"] ?? "selected plan"} on ${run.issue}`
          );
        break;
      }
      case "capture": {
        requireInput(
          v.label && (v.session ?? []).every((id) => idPattern.test(id)),
          "capture needs --label and valid session IDs"
        );
        result = await capture(target, dir, run, v.label, v.session ?? []);
        if (target.mode === "staging" && !run.captured) {
          await save(dir, "manifest.json", run);
          throw new Error(`staging capture incomplete; see snapshots/${v.label}/index.json`);
        }
        break;
      }
      case "cleanup": {
        requireInput(run.captured || v.abort, "cleanup needs a captured run or --abort");
        if (review) {
          await reviewRepository(review);
          const bound = run.reviewPull;
          if (bound) {
            const pull = await readReviewPull(review, run, bound.number);
            requireInput(
              pull.head.sha === (bound.head ?? bound.trackedHead),
              "refusing cleanup of a pull request that moved from the manifest head"
            );
          }
        }
        if (!["done", "backlog"].includes(issue.status)) {
          if (localDispatch(target.mode)) {
            await localRequest(
              target.dispatch,
              path,
              "PATCH",
              {
                status: "backlog",
                expected_sequence: issue.last_seq,
              },
              { "X-Dispatch-User": "staging-run-probe" }
            );
          } else if (issue.status === "triage") {
            await setStatus("backlog");
          } else {
            const stop = env.STAGING_RUN_STOP_COMMAND ?? "";
            requireInput(
              stop.startsWith("/"),
              "an admitted issue needs STAGING_RUN_STOP_COMMAND with authority to stop it"
            );
            await command([
              stop,
              "--issue",
              run.issue,
              "--expected-sequence",
              String(issue.last_seq),
            ]);
          }
          const stopped = await api(path);
          requireInput(
            ["backlog", "done"].includes(stopped.status),
            "Dispatch did not stop the issue"
          );
          issue.status = stopped.status;
        }
        await discover(target, dir, run);
        await save(dir, "manifest.json", run);
        for (const number of run.pulls) {
          const pull = review
            ? await readReviewPull(review, run, number)
            : await github(target, `${repo}/pulls/${number}`);
          if (review) {
            requireInput(
              run.reviewPull &&
                pull.head.sha === (run.reviewPull.head ?? run.reviewPull.trackedHead),
              "refusing cleanup of a pull request that moved from the manifest head"
            );
          } else
            requireInput(
              pull?.number === number &&
                ownsBranch(run, pull.head.ref) &&
                (pull.head.repo?.full_name === target.repo || pull.state === "closed") &&
                pull.base.repo.full_name === target.repo,
              "refusing cleanup of a foreign pull request"
            );
          if (pull.state === "open") {
            const closed = await github(target, `${repo}/pulls/${number}`, "PATCH", {
              state: "closed",
            });
            requireInput(closed.state === "closed", "GitHub did not close the owned pull request");
          }
        }
        const branches = review ? (run.reviewPull ? [run.reviewPull.branch] : []) : run.branches;
        if (branches.length) {
          const { default_branch } = review
            ? await reviewRepository(review)
            : await github(target, repo);
          requireInput(
            typeof default_branch === "string",
            "repository default branch could not be read"
          );
          for (const branch of branches) {
            requireInput(
              branch !== default_branch && branch !== review?.baseBranch,
              "refusing to delete the protected base branch"
            );
            const suffix = `heads/${encodeURIComponent(branch)}`;
            try {
              const ref = await github(target, `${repo}/git/ref/${suffix}`);
              requireInput(
                ref.ref === `refs/heads/${branch}`,
                "GitHub returned a different branch"
              );
              if (review)
                requireInput(
                  run.reviewPull &&
                    ref.object?.sha === (run.reviewPull.head ?? run.reviewPull.trackedHead),
                  "refusing to delete a branch that moved from the manifest head"
                );
            } catch (e) {
              if (e instanceof HTTPError && e.status === 404) continue;
              throw e;
            }
            await github(target, `${repo}/git/refs/${suffix}`, "DELETE");
          }
        }
        result = {
          issue: run.issue,
          status: issue.status === "done" ? "done" : "backlog",
          pulls: run.pulls,
          branches,
          at: new Date().toISOString(),
        };
        await save(dir, "cleanup.json", result);
        break;
      }
    }
    if (!readOnly) await save(dir, "manifest.json", run);
    console.log(JSON.stringify(result));
  } finally {
    if (!readOnly) await rmdir(lock);
  }
}

if (import.meta.main) {
  try {
    await main();
  } catch (e) {
    console.error(`staging-run: ${e instanceof Error ? e.message : "operation failed"}`);
    process.exitCode = e instanceof InputError ? 2 : 1;
  }
}
