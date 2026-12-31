import { spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import { renameSync, unlinkSync } from "node:fs";
import { mkdir, readFile, rename, rmdir, unlink, writeFile } from "node:fs/promises";
import { isAbsolute, join, resolve } from "node:path";
import { createInterface } from "node:readline";
import { Duplex } from "node:stream";
import { text } from "node:stream/consumers";
import { parseArgs } from "node:util";
import { errno, now, object } from "./codex-recovery-io.ts";

type Wire = {
  key: string;
  issue: string;
  issue_key?: string;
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
  holders?: Wire[];
  number: number;
  pull_request?: number;
  default_branch: string;
  head: { ref: string; sha: string; repo?: { full_name: string } };
  base: { repo: { full_name: string } };
};
type Target = { mode: string; dispatch: string; project: string; repo: string; github: string };
type RecoveryHookRequests = {
  "before-create": { label: string; title: string; target: Target; session: string };
  "before-stop": { issue: Wire; kind: "triage" | "admitted" };
  "before-refs": { issue: Wire };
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
let cleanupDeadline: number | undefined;
const idPattern = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/;
const issuePattern = /^[A-Z][A-Z0-9]{0,9}-[1-9]\d*$/;
const repoPattern = /^[A-Za-z0-9][A-Za-z0-9-]*\/[A-Za-z0-9_.-]+$/;
const titlePrefix = "[staging-run ";
const stagingObservation = "--staging-observe-issue-update-v1";
const nativeIssueStatuses = [
  "triage",
  "icebox",
  "backlog",
  "todo",
  "in_progress",
  "testing",
  "needs_review",
  "retro",
  "done",
];

function requireInput(value: unknown, message: string): asserts value {
  if (!value) throw new InputError(message);
}

function cleanupTimeRemaining(): number {
  return cleanupDeadline === undefined ? Infinity : Math.floor((cleanupDeadline - now()) * 1000);
}

function requireCleanupTime(): number {
  const remaining = cleanupTimeRemaining();
  if (remaining < 1) throw new Error("Codex recovery cleanup deadline expired");
  return remaining;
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
  return { mode, dispatch, project, repo, github };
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
  timeout = 30_000,
  observe?: (issue: Wire | null) => Promise<void>
): Promise<string> {
  const [status, stdout, stderr] = observe
    ? await observedCommand(argv, childEnv, timeout, observe)
    : await ordinaryCommand(argv, childEnv, input, timeout);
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
    throw new Error(`${label} exited ${status}`);
  }
  return stdout;
}

async function ordinaryCommand(
  argv: string[],
  childEnv: NodeJS.ProcessEnv,
  input: string | undefined,
  timeout: number
) {
  const proc = Bun.spawn(argv, {
    env: childEnv,
    stdin: input === undefined ? "ignore" : Buffer.from(input),
    stdout: "pipe",
    stderr: "pipe",
    timeout: Math.min(timeout, requireCleanupTime()),
    killSignal: cleanupDeadline === undefined ? undefined : "SIGKILL",
  });
  return Promise.all([
    proc.exited,
    new Response(proc.stdout).text(),
    new Response(proc.stderr).text(),
  ]);
}

async function observedCommand(
  [program, ...args]: string[],
  childEnv: NodeJS.ProcessEnv,
  timeout: number,
  observe: (issue: Wire | null) => Promise<void>
) {
  requireInput(program, "missing Dispatch executable");
  const limit = Math.min(timeout, requireCleanupTime());
  const proc = spawn(program, args, {
    env: childEnv,
    stdio: ["ignore", "pipe", "pipe", "pipe"],
  });
  const exit = Promise.withResolvers<number | null>();
  proc.once("close", exit.resolve);
  proc.once("error", exit.reject);
  const channel = proc.stdio[3];
  const reader = channel instanceof Duplex ? createInterface({ input: channel }) : undefined;
  const deadline = Promise.withResolvers<never>();
  const timer = setTimeout(
    () => deadline.reject(new Error("Dispatch issue observation command timed out")),
    Math.max(0, Math.min(limit, cleanupTimeRemaining()))
  );
  async function receive() {
    requireInput(
      reader && channel instanceof Duplex,
      "Dispatch issue observation channel unavailable"
    );
    let snapshot: Wire | null | undefined;
    for await (const line of reader) {
      requireInput(snapshot === undefined, "more than one Dispatch issue observation");
      snapshot = JSON.parse(line);
      requireInput(snapshot !== undefined, "invalid Dispatch issue observation");
      await observe(snapshot);
      requireCleanupTime();
      if (!channel.destroyed) channel.end("1");
    }
    return snapshot;
  }
  try {
    requireInput(proc.stdout && proc.stderr, "Dispatch command output unavailable");
    const result = Promise.all([exit.promise, text(proc.stdout), text(proc.stderr), receive()]);
    const [status, stdout, stderr, snapshot] = await Promise.race([result, deadline.promise]);
    requireInput(
      snapshot !== undefined && (snapshot !== null || status !== 0),
      "Dispatch issue observation was not completed"
    );
    return [status, stdout, stderr] as const;
  } catch (error) {
    reader?.close();
    channel?.destroy();
    proc.stdout?.destroy();
    proc.stderr?.destroy();
    proc.kill("SIGKILL");
    await exit.promise.catch(() => {});
    throw error;
  } finally {
    clearTimeout(timer);
  }
}

async function runRecoveryHook<Phase extends keyof RecoveryHookRequests>(
  hook: string,
  phase: Phase,
  request: RecoveryHookRequests[Phase]
) {
  try {
    return await command(
      [hook, phase],
      toolEnv,
      JSON.stringify(request),
      `recovery hook ${phase}`,
      cleanupDeadline === undefined
        ? phase === "before-refs" ? 180_000 : undefined
        : requireCleanupTime()
    );
  } catch {
    throw new Error(`recovery hook ${phase} failed`);
  }
}

function cli(
  target: Target,
  dir: string,
  args: string[],
  input?: string,
  observe?: (issue: Wire | null) => Promise<void>
) {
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
  const prefix = observe ? [stagingObservation] : [];
  return command(
    [...argv, ...prefix, ...args],
    childEnv,
    input,
    `dispatch ${subcommand}${name}`,
    undefined,
    observe
  );
}

async function requireObservationClient(target: Target, dir: string) {
  const capability = await cli(target, dir, [stagingObservation]).catch(() => "");
  requireInput(
    capability === `${stagingObservation}\n`,
    "Codex recovery requires a Dispatch client from this checkout or a bundle with staging issue observation v1"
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

async function save(
  dir: string,
  name: string,
  value: unknown,
  publish: (temp: string, destination: string) => void | Promise<void> = rename
) {
  const temp = join(dir, `.${randomUUID()}`);
  await writeFile(temp, typeof value === "string" ? value : `${JSON.stringify(value, null, 2)}\n`, {
    mode: 0o600,
    flag: "wx",
  });
  await publish(temp, join(dir, name));
}

function publishRecoveryReceipt(temp: string, destination: string): void {
  try {
    requireCleanupTime();
    renameSync(temp, destination);
  } catch (error) {
    try {
      unlinkSync(temp);
    } catch (cleanupError) {
      if (!errno(cleanupError, "ENOENT")) throw cleanupError;
    }
    throw error;
  }
}

async function beginRecoveryObservation(dir: string) {
  const pending = join(dir, "recovery-observation.pending");
  await writeFile(pending, "", { mode: 0o600, flag: "wx", flush: true });
  return pending;
}

async function finishRecoveryObservation(dir: string, pending: string, record: object) {
  await writeFile(join(dir, "recovery-observations.jsonl"), `${JSON.stringify(record)}\n`, {
    mode: 0o600,
    flag: "a",
    flush: true,
  });
  await unlink(pending);
}

async function recordRecoveryRead<T>(
  dir: string,
  read: () => Promise<T>,
  observation: (value: T) => object | undefined
) {
  const pending = await beginRecoveryObservation(dir);
  let value: T;
  let record: object | undefined;
  try {
    value = await read();
    record = observation(value);
  } catch (error) {
    await unlink(pending);
    throw error;
  }
  if (record === undefined) await unlink(pending);
  else await finishRecoveryObservation(dir, pending, record);
  return value;
}

function readRecoveryIssue(dir: string, target: Target, run: Manifest, read: () => Promise<Wire>) {
  return recordRecoveryRead(dir, read, (issue) => {
    validateIssue(target, issue, run);
    return { issue };
  });
}

function same(target: Target, run: Manifest): boolean {
  return (
    target.mode === run.target.mode &&
    target.dispatch === run.target.dispatch &&
    target.project === run.target.project &&
    target.repo === run.target.repo &&
    target.github === run.target.github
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
  requireInput(Number.isSafeInteger(issue.last_seq), "issue has no native last event sequence");
}

async function readEvents(
  api: (path: string) => Promise<Wire[]>,
  path: string,
  after = 0,
  observe?: (after: number, read: () => Promise<Wire[]>) => Promise<Wire[]>
): Promise<Wire[]> {
  const events: Wire[] = [];
  for (;;) {
    const read = () => api(`${path}/events?after=${after}&limit=200`);
    const page = observe ? await observe(after, read) : await read();
    if (!Array.isArray(page)) throw new Error("invalid event page");
    events.push(...page);
    if (page.length < 200) return events;
    const next = page.at(-1)?.seq;
    if (typeof next !== "number" || !Number.isSafeInteger(next) || next <= after)
      throw new Error("event pagination did not advance");
    after = next;
  }
}

const routeNames = {
  steps: "steps",
  handoffs: "handoffs",
  roles: "role-holders",
  results: "results",
};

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
  const issuePath = `/api/v1/issues/${run.issue}`;
  const steps = await reads.dispatch(target, dir, `${issuePath}/steps`);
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
  for (const task of steps.tasks ?? []) {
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
  explicitSessions: string[],
  observeNative: boolean
) {
  requireInput(idPattern.test(label) && !label.includes(".."), "capture needs a safe --label");
  const root = join(dir, "snapshots");
  await mkdir(root, { mode: 0o700, recursive: true });
  const out = join(root, label);
  await mkdir(out, { mode: 0o700 });
  const files: string[] = [];
  const errors: Record<string, string> = {};
  const path = `/api/v1/issues/${run.issue}`;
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
  await get("issue.json", () =>
    observeNative ? readRecoveryIssue(dir, target, run, () => api(path)) : api(path)
  );
  await get("events.json", () =>
    readEvents(
      (p) => dispatch<Wire[]>(target, dir, p),
      path,
      0,
      observeNative
        ? (after, read) =>
            recordRecoveryRead(dir, read, (page) => {
              requireInput(
                Array.isArray(page) &&
                  page.every(
                    (event, index) =>
                      event?.issue_key === run.issue &&
                      event.seq === after + index + 1 &&
                      typeof event.type === "string" &&
                      event.type.trim() !== ""
                  ),
                "incomplete or wrong-issue staging capture event history"
              );
              return { after, events: page };
            })
        : undefined
    )
  );
  const steps = await get("steps.json", () => api(`${path}/${routeNames.steps}`));
  const holders = await get("role-holders.json", () => api(`${path}/${routeNames.roles}`));
  const handoffs = await get("handoffs.json", () =>
    dispatch<Wire[]>(target, dir, `${path}/${routeNames.handoffs}`)
  );
  await get("results.json", () => api(`${path}/${routeNames.results}`));
  if (!observeNative)
    await get("results.txt", () => cli(target, dir, ["results", "--issue", run.issue]));
  await get("board.json", () => api(`/api/v1/projects/${target.project}/legion/board`));
  await get("daemon.json", () => api(`/api/v1/projects/${target.project}/legion/daemon`));
  const doc = steps?.tasks?.find((task) => task.document?.artifact_id)?.document;
  const draftArgs = ["doc-read", "--issue", run.issue, "--artifact", "plan-md"];
  if (!observeNative)
    await get("plan.md", () =>
      cli(target, dir, [...draftArgs, ...(doc ? ["--version", String(doc.version)] : [])])
    );
  if (doc && idPattern.test(doc.artifact_id) && Number.isSafeInteger(doc.version)) {
    await get("plan-version.json", () =>
      api(`/api/v1/artifacts/${doc.artifact_id}/versions/${doc.version}?blocks=true`)
    );
  } else errors["plan-version.json"] = "no selected immutable plan was recorded";
  if (!observeNative)
    await get("plan-blocks.txt", () => cli(target, dir, [...draftArgs, "--blocks"]));
  await mkdir(join(out, "handoff-bodies"), { mode: 0o700 });
  for (const { id } of handoffs ?? []) {
    if (typeof id === "string" && idPattern.test(id))
      await get(`handoff-bodies/${id}.json`, () => api(`/api/v1/handoffs/${id}`));
  }
  let pulls: Wire[] | undefined;
  if (inventory === undefined)
    errors["prs.json"] = "the run's pull requests were not discovered whole (inventory.json)";
  else
    pulls = await get("prs.json", () =>
      Promise.all(run.pulls.map((id) => github(target, `repos/${target.repo}/pulls/${id}`)))
    );
  if (target.mode === "single-node") {
    const repo = `repos/${target.repo}`;
    const repository = await get("repository.json", () => github(target, repo));
    await get("default-branch-rules.json", async () => {
      requireInput(repository?.default_branch, "GitHub did not name the default branch");
      const branch = encodeURIComponent(repository.default_branch);
      const rules = await github<unknown[]>(
        target,
        `${repo}/rules/branches/${branch}?per_page=100`
      );
      requireInput(Array.isArray(rules) && rules.length < 100, "could not read the rules whole");
      return rules;
    });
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
    await get(`sessions/${session}-messages.json`, () => api(`/api/v1/agents/${session}/messages`));
    const reader = env.STAGING_RUN_TRANSCRIPT_READER;
    if (reader?.startsWith("/")) {
      await get(`sessions/${session}.json`, () => nativeRecord([reader, "--session", session]));
    } else errors[`sessions/${session}.json`] = "no authorized transcript reader configured";
  }
  const receipts = env.STAGING_RUN_CONTROLLER_READER;
  if (receipts?.startsWith("/")) {
    await get("controller-receipts.json", () => {
      const read = () => nativeRecord([receipts, "--issue", run.issue, "--label", label]);
      if (!observeNative) return read();
      return recordRecoveryRead(dir, read, (value) => {
        const { workflow } = parsed<{
          workflow?: Pick<Wire, "issue" | "project" | "status"> & {
            repository: string;
            revision: number;
          };
        }>(value);
        if (!workflow || (workflow.status === undefined && workflow.revision === undefined)) return;
        const { issue, project, repository, status, revision } = workflow;
        return { workflow: { issue, project, repository, status, revision, phase: label } };
      });
    });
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
      "staging-run.ts create|start|watch|capture|track-branch|track-pr|cleanup --run-dir DIR\n" +
        "create and cleanup on staging accept --recovery-hook ABSOLUTE_PATH"
    );
    return;
  }
  const accepted: Record<string, string[]> = {
    create: ["case", "spec-file", "plan-file", "verification-file", "parent", "recovery-hook"],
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
    cleanup: ["abort", "recovery-hook"],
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
      abort: boolean,
      "recovery-hook": single,
    },
  });
  requireInput(
    Object.keys(v).every((key) => key === "run-dir" || accepted[action]?.includes(key)),
    `an option is not valid for ${action}`
  );
  const target = configuration();
  const recoveryHook = v["recovery-hook"];
  if (recoveryHook !== undefined) {
    requireInput(target.mode === "staging", "--recovery-hook requires a staging target");
    requireInput(isAbsolute(recoveryHook), "--recovery-hook requires an absolute path");
  }
  if (action === "cleanup" && recoveryHook && env.CODEX_RECOVERY_HOOK_REQUEST !== undefined) {
    let request: unknown;
    try {
      request = JSON.parse(env.CODEX_RECOVERY_HOOK_REQUEST);
    } catch {
      throw new InputError("invalid Codex recovery cleanup deadline");
    }
    requireInput(
      object(request) && request.operation === "cleanup" &&
        typeof request.deadline === "number" && Number.isFinite(request.deadline),
      "invalid Codex recovery cleanup deadline"
    );
    cleanupDeadline = request.deadline;
  }
  requireInput(v["run-dir"], "--run-dir is required");
  const dir = resolve(v["run-dir"]);
  const manifestFile = join(dir, "manifest.json");
  const observeNative =
    target.mode === "staging" &&
    env.CODEX_RECOVERY_OBSERVE_NATIVE === "1" &&
    (action === "start" ||
      action === "capture" ||
      ((action === "create" || action === "cleanup") && recoveryHook !== undefined));
  if (observeNative) await requireObservationClient(target, dir);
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
      const parent = await api(`/api/v1/issues/${v.parent}`);
      requireInput(
        parent.project === target.project &&
          parent.repo === target.repo &&
          parent.title?.startsWith(titlePrefix),
        "parent must be a runner-created issue on the same target"
      );
    } else if (target.mode === "single-node") await requireUnusedProject(target);
    await mkdir(dir, { mode: 0o700 });
    const title = `${titlePrefix}${v.case} ${randomUUID()}]`;
    if (recoveryHook) {
      const session = env.DISPATCH_SESSION_ID;
      requireInput(session, "--recovery-hook on create requires DISPATCH_SESSION_ID");
      await runRecoveryHook(recoveryHook, "before-create", {
        label: v.case,
        title,
        target,
        session,
      });
    }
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
    const path = `/api/v1/issues/${run.issue}`;
    const readIssue = () =>
      observeNative ? readRecoveryIssue(dir, target, run, () => api(path)) : api(path);
    const issue = await readIssue();
    validateIssue(target, issue, run);
    const setStatus = async (status: string, args: string[] = []) => {
      const update = [
        "issue-update",
        "--issue",
        run.issue,
        "--expected-sequence",
        String(issue.last_seq),
        "--status",
        status,
        ...args,
      ];
      if (observeNative) {
        const pending = await beginRecoveryObservation(dir);
        await cli(target, dir, update, undefined, async (snapshot) => {
          if (snapshot === null) {
            await unlink(pending);
            return;
          }
          validateIssue(target, snapshot, run);
          requireInput(
            snapshot.last_seq > 0 && typeof snapshot.status === "string" && snapshot.status !== "",
            "invalid Dispatch issue observation"
          );
          await finishRecoveryObservation(dir, pending, { issue: snapshot });
          requireInput(
            nativeIssueStatuses.includes(snapshot.status),
            "Dispatch returned an unknown issue status"
          );
          requireInput(
            snapshot.last_seq >= issue.last_seq,
            "Dispatch issue read is older than the update fence"
          );
          requireInput(
            snapshot.last_seq !== issue.last_seq || snapshot.status === issue.status,
            "Dispatch issue status contradicts the update fence"
          );
        });
      } else await cli(target, dir, update);
      return readIssue();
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
            result = (await readEvents((p) => dispatch<Wire[]>(target, dir, p), path, after)).find(
              (event) => event.type === v["until-event"]
            );
            if (result) break;
          } else if (v["until-plan"]) {
            const steps = await api(`${path}/steps`);
            result = steps.tasks?.find(
              (task) => task.document?.artifact_id && task.document.version > 0
            )?.document;
            if (result) break;
          } else if (v.completed || v.commit || v["fix-check"] || v["after-capture"]) {
            const steps = await api(`${path}/steps`);
            result = (steps.tasks ?? [])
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
            const holders = await api(`${path}/role-holders`);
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
        result = await capture(target, dir, run, v.label, v.session ?? [], observeNative);
        if (target.mode === "staging" && !run.captured) {
          await save(dir, "manifest.json", run);
          throw new Error(`staging capture incomplete; see snapshots/${v.label}/index.json`);
        }
        break;
      }
      case "cleanup": {
        requireInput(run.captured || v.abort, "cleanup needs a captured run or --abort");
        const stoppedStatuses = ["backlog", "done"];
        const requireStopped = (candidate: Wire) => {
          requireInput(
            stoppedStatuses.includes(candidate.status),
            "Dispatch did not stop the issue"
          );
          if (recoveryHook) validateIssue(target, candidate, run);
        };
        const checkRefAuthorization = async (hook: string, observed: Wire): Promise<Wire> => {
          validateIssue(target, observed, run);
          const output = await runRecoveryHook(hook, "before-refs", { issue: observed });
          requireStopped(observed);
          let verified: Wire;
          try {
            verified = parsed<Wire>(output);
          } catch {
            throw new InputError("recovery hook did not return a valid stopped issue");
          }
          requireInput(
            verified && typeof verified === "object",
            "recovery hook did not return a valid stopped issue"
          );
          requireStopped(verified);
          requireInput(
            verified.last_seq > observed.last_seq ||
              (verified.last_seq === observed.last_seq && verified.status === observed.status),
            "recovery hook returned a stale or conflicting stopped issue"
          );
          return verified;
        };
        let stopped = issue;
        if (!stoppedStatuses.includes(issue.status)) {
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
            if (recoveryHook)
              await runRecoveryHook(recoveryHook, "before-stop", { issue, kind: "triage" });
            const updated = await setStatus("backlog");
            if (recoveryHook) await checkRefAuthorization(recoveryHook, updated);
          } else {
            const stop = env.STAGING_RUN_STOP_COMMAND ?? "";
            requireInput(
              stop.startsWith("/"),
              "an admitted issue needs STAGING_RUN_STOP_COMMAND with authority to stop it"
            );
            if (recoveryHook)
              await runRecoveryHook(recoveryHook, "before-stop", { issue, kind: "admitted" });
            await command([
              stop,
              "--issue",
              run.issue,
              "--expected-sequence",
              String(issue.last_seq),
            ]);
          }
          stopped = await readIssue();
          if (recoveryHook && !stoppedStatuses.includes(stopped.status))
            await checkRefAuthorization(recoveryHook, stopped);
          requireStopped(stopped);
        }
        await discover(target, dir, run);
        await save(dir, "manifest.json", run);
        let checkedRefs = false;
        const authorizeRefs = recoveryHook
          ? async () => {
              stopped = await checkRefAuthorization(recoveryHook, await readIssue());
              checkedRefs = true;
            }
          : undefined;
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
            if (authorizeRefs) await authorizeRefs();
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
            if (authorizeRefs) await authorizeRefs();
            await github(target, `${repo}/git/refs/${suffix}`, "DELETE");
          }
        }
        if (!checkedRefs && authorizeRefs) await authorizeRefs();
        result = {
          issue: run.issue,
          status: stopped.status === "done" ? "done" : "backlog",
          ...(recoveryHook ? { last_seq: stopped.last_seq } : {}),
          pulls: run.pulls,
          branches: run.branches,
          at: new Date().toISOString(),
        };
        requireCleanupTime();
        await save(dir, "cleanup.json", result, cleanupDeadline === undefined ? undefined : publishRecoveryReceipt);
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
