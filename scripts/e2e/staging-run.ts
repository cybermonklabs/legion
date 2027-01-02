import { randomUUID } from "node:crypto";
import { mkdir, readFile, rename, rmdir, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { parseArgs } from "node:util";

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
  head: { ref: string; sha: string; repo?: { full_name: string } };
  base: { ref?: string; repo: { full_name: string } };
  user?: { login: string };
  object?: { sha: string };
};
type Target = {
  mode: string;
  dispatch: string;
  project: string;
  repo: string;
  github: string;
  baseBranch?: string;
};
type Manifest = {
  target: Target;
  issue: string;
  title: string;
  branches: string[];
  pulls: number[];
  captured: boolean;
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
    !baseBranch || (mode === "single-node" && /^[A-Za-z0-9][A-Za-z0-9._/-]*$/.test(baseBranch)),
    "STAGING_RUN_BASE_BRANCH requires a single-node fixture branch"
  );
  return { mode, dispatch, project, repo, github, baseBranch };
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
    target.baseBranch === run.target.baseBranch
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
    const page = await api(`${path}?limit=200&offset=${rows.length}`);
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

async function nativeRecord(argv: string[]): Promise<string> {
  const stdout = await command(argv);
  const object: unknown = JSON.parse(stdout);
  if (object === null || typeof object !== "object" || Array.isArray(object)) {
    throw new Error("native evidence reader must return exactly one JSON object");
  }
  return stdout;
}

async function capture(
  target: Target,
  dir: string,
  run: Manifest,
  label: string,
  explicitSessions: string[]
) {
  requireInput(idPattern.test(label) && !label.includes(".."), "capture needs a safe --label");
  const root = join(dir, "snapshots");
  await mkdir(root, { mode: 0o700, recursive: true });
  const out = join(root, label);
  await mkdir(out, { mode: 0o700 });
  const files: string[] = [];
  const errors: Record<string, string> = {};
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
  else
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
  const sessions = new Set<string>(explicitSessions);
  for (const task of steps?.tasks ?? [])
    for (const step of task.steps ?? []) if (step.session) sessions.add(step.session);
  for (const role of (Array.isArray(holders) ? holders : holders?.holders) ?? [])
    if (role.session) sessions.add(role.session);
  await mkdir(join(out, "sessions"), { mode: 0o700 });
  for (const session of sessions) {
    if (!idPattern.test(session)) continue;
    await get(`sessions/${session}-messages.json`, () =>
      readRows(api, `/api/v2/agents/${session}/messages`)
    );
    const reader = env.STAGING_RUN_TRANSCRIPT_READER;
    if (reader?.startsWith("/")) {
      await get(`sessions/${session}.json`, () => nativeRecord([reader, "--session", session]));
    } else errors[`sessions/${session}.json`] = "no authorized transcript reader configured";
  }
  const receipts = env.STAGING_RUN_CONTROLLER_READER;
  if (receipts?.startsWith("/")) {
    await get("controller-receipts.json", () =>
      nativeRecord([receipts, "--issue", run.issue, "--label", label])
    );
  } else {
    errors["controller-receipts.json"] =
      "no authorized daemon, pod and Envoy receipt reader configured";
  }
  const index = { issue: run.issue, at: new Date().toISOString(), files, errors };
  await save(out, "index.json", index);
  const core = ["issue.json", "events.json", "steps.json"];
  if (target.mode === "staging") {
    core.push("controller-receipts.json", ...explicitSessions.map((id) => `sessions/${id}.json`));
    run.captured = core.every((name) => files.includes(name));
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
      "staging-run.ts create|start|watch|capture|track-branch|track-pr|open-own-work-pull|update-verification|cleanup --run-dir DIR"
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
  requireInput(v["run-dir"], "--run-dir is required");
  const dir = resolve(v["run-dir"]);
  const manifestFile = join(dir, "manifest.json");
  const api = (path: string) => dispatch(target, dir, path);
  if (action === "create") {
    requireInput(
      v.case && idPattern.test(v.case) && v["spec-file"],
      "create needs --case LABEL and --spec-file FILE"
    );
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
    for (const [name, markdown] of docs)
      await cli(
        target,
        dir,
        ["artifact", "--issue", run.issue, "--name", name, "--content-file", "-"],
        markdown.replaceAll("{{ISSUE}}", run.issue)
      );
    console.log(JSON.stringify({ issue: run.issue, case: v.case }));
    return;
  }
  const lock = join(dir, ".lock");
  if (action !== "watch") await mkdir(lock, { mode: 0o700 });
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
        const pull = await github(target, `${repo}/pulls/${number}`);
        requireInput(
          pull?.number === number &&
            pull.head?.repo?.full_name === target.repo &&
            pull.base?.repo?.full_name === target.repo &&
            ownsBranch(run, pull.head.ref),
          "pull request does not belong to the run's issue and repository"
        );
        if (!run.pulls.includes(number)) run.pulls.push(number);
        if (!run.branches.includes(pull.head.ref)) run.branches.push(pull.head.ref);
        result = run;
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
          const pull = await github(target, `${repo}/pulls/${number}`);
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
        if (run.branches.length) {
          const { default_branch } = await github(target, repo);
          requireInput(
            typeof default_branch === "string",
            "repository default branch could not be read"
          );
          for (const branch of run.branches) {
            requireInput(branch !== default_branch, "refusing to delete default branch");
            const suffix = `heads/${encodeURIComponent(branch)}`;
            try {
              const ref = await github(target, `${repo}/git/ref/${suffix}`);
              requireInput(
                ref.ref === `refs/heads/${branch}`,
                "GitHub returned a different branch"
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
          branches: run.branches,
          at: new Date().toISOString(),
        };
        await save(dir, "cleanup.json", result);
        break;
      }
    }
    if (action !== "watch") await save(dir, "manifest.json", run);
    console.log(JSON.stringify(result));
  } finally {
    if (action !== "watch") await rmdir(lock);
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
