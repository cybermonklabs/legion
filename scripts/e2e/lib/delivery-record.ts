import { spawnSync } from "node:child_process";
import {
  appendFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { hostname, tmpdir } from "node:os";
import path from "node:path";
import { parseArgs } from "node:util";

const USAGE = [
  "usage: bun scripts/e2e/lib/delivery-record.ts init --state DIR --dispatch URL --header-file FILE --scenario NAME --main NAME --person ID",
  "         [--daemon-log FILE] [--store-dsn-file FILE] [--run-mark DIR] [--legion FILE] [--omp FILE]",
  "         [--git DIR | --github-repo OWNER/REPO] [--legion-checkout DIR --legion-pr N ...] [--suffix WORD]",
  "       bun scripts/e2e/lib/delivery-record.ts issue --state DIR --name NAME --key KEY",
  "       bun scripts/e2e/lib/delivery-record.ts move --state DIR --move JSON",
  "       bun scripts/e2e/lib/delivery-record.ts record --state DIR --out FILE",
].join("\n");

const NAME = /^[a-z][a-z0-9-]{0,30}$/;
const KEY = /^[A-Z][A-Z0-9]*-[0-9]+$/;
const EVENTS_PAGE = 200;
const LOG_PAGE = 1000;
const MAX_PAGES = 200;
const STATES_BATCH = 100;
const LEGION_REPOSITORY = "cybermonklabs/legion";
const NO_PODS =
  "a local stack runs its daemon and agents as processes of this machine, not as Kubernetes pods; see processes";
const NO_DEPLOYMENT =
  "a local stack runs its daemon as a process of this machine, with no Deployment or pod; see daemon.log";

type Json = null | boolean | number | string | Json[] | { [key: string]: Json };
type JsonObject = { [key: string]: Json };

interface IssueRef {
  key: string;
}

interface Config {
  dispatch: string;
  headerFile: string;
  scenario: string;
  main: string;
  person: string;
  daemonLog?: string;
  storeDsnFile?: string;
  runMark?: string;
  legion?: string;
  omp?: string;
  git?: string;
  githubRepo?: string;
  legionCheckout?: string;
  legionPrs: number[];
  suffix?: string;
  issues: Record<string, IssueRef>;
}

interface Answer {
  status: number;
  body: Json;
  text: string;
}

class UsageError extends Error {}

function now(): string {
  return new Date().toISOString();
}

function messageOf(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

function isObject(value: unknown): value is JsonObject {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function configPath(state: string): string {
  return path.join(state, "config.json");
}

function readConfig(state: string): Config {
  const file = configPath(state);
  if (!existsSync(file)) throw new UsageError(`${state} holds no config.json: run init first`);
  return JSON.parse(readFileSync(file, "utf8")) as Config;
}

function writeConfig(state: string, config: Config): void {
  writeFileSync(configPath(state), `${JSON.stringify(config, null, 2)}\n`, { mode: 0o600 });
}

function headersOf(config: Config): Record<string, string> {
  const headers: Record<string, string> = { Accept: "application/json" };
  for (const line of readFileSync(config.headerFile, "utf8").split("\n")) {
    const at = line.indexOf(":");
    if (line.trim() === "") continue;
    if (at <= 0)
      throw new UsageError(`${config.headerFile} holds a line that is no "Name: value" header`);
    headers[line.slice(0, at).trim()] = line.slice(at + 1).trim();
  }
  return headers;
}

async function get(config: Config, target: string): Promise<Answer> {
  const response = await fetch(new URL(target, config.dispatch), { headers: headersOf(config) });
  const text = await response.text();
  let body: Json = null;
  try {
    body = JSON.parse(text) as Json;
  } catch {
    body = null;
  }
  return { status: response.status, body, text };
}

async function readJson(config: Config, target: string): Promise<Json> {
  const answer = await get(config, target);
  if (answer.status !== 200 || answer.body === null) {
    throw new Error(`GET ${target} answered ${answer.status}: ${answer.text.slice(0, 300)}`);
  }
  return answer.body;
}

function issuePath(key: string, rest = ""): string {
  return `/api/v2/issues/${encodeURIComponent(key)}${rest}`;
}

async function readEvents(config: Config, key: string): Promise<Json[]> {
  const events: JsonObject[] = [];
  let after = 0;
  for (let page = 0; page < MAX_PAGES; page++) {
    const body = await readJson(
      config,
      `/api/v1/issues/${encodeURIComponent(key)}/events?after=${after}&limit=${EVENTS_PAGE}`
    );
    if (!Array.isArray(body)) throw new Error(`the events of ${key} are no list`);
    for (const event of body) if (isObject(event)) events.push(event);
    const last = Math.max(after, ...body.map((event) => (isObject(event) ? Number(event.seq) : 0)));
    if (body.length < EVENTS_PAGE || last <= after) break;
    after = last;
  }
  const seen = new Map<string, JsonObject>();
  for (const event of events) seen.set(String(event.id ?? `${event.seq}`), event);
  return [...seen.values()].sort((a, b) => Number(a.seq) - Number(b.seq));
}

async function readWorkflows(config: Config): Promise<Record<string, Json>> {
  const workflows: Record<string, Json> = {};
  for (const [name, ref] of Object.entries(config.issues)) {
    try {
      workflows[name] = await readJson(config, issuePath(ref.key, "/workflow"));
    } catch (error) {
      workflows[name] = { error: messageOf(error) };
    }
  }
  return workflows;
}

function openSessions(workflows: Record<string, Json>): string[] {
  const sessions = new Set<string>();
  for (const workflow of Object.values(workflows)) {
    if (!isObject(workflow) || !Array.isArray(workflow.attempts)) continue;
    for (const attempt of workflow.attempts) {
      if (!isObject(attempt) || !Array.isArray(attempt.launches)) continue;
      const last = attempt.launches.at(-1);
      if (
        isObject(last) &&
        typeof last.session === "string" &&
        last.session !== "" &&
        last.ended_at == null
      ) {
        sessions.add(last.session);
      }
    }
  }
  return [...sessions].sort();
}

async function readLive(config: Config, workflows: Record<string, Json>): Promise<Json> {
  const sessions = openSessions(workflows);
  const live: string[] = [];
  for (let at = 0; at < sessions.length; at += STATES_BATCH) {
    const query = sessions
      .slice(at, at + STATES_BATCH)
      .map((session) => `id=${encodeURIComponent(session)}`)
      .join("&");
    try {
      const body = await readJson(config, `/api/v2/agents/states?${query}`);
      if (isObject(body) && Array.isArray(body.items)) {
        for (const item of body.items) {
          if (isObject(item) && item.state === "live" && typeof item.session_id === "string")
            live.push(item.session_id);
        }
      }
    } catch (error) {
      return { error: messageOf(error), sessions };
    }
  }
  return live;
}

function environOf(pid: string): Map<string, string> | undefined {
  try {
    const raw = readFileSync(`/proc/${pid}/environ`, "utf8");
    return new Map(
      raw
        .split("\0")
        .filter((pair) => pair.includes("="))
        .map((pair) => [pair.slice(0, pair.indexOf("=")), pair.slice(pair.indexOf("=") + 1)])
    );
  } catch {
    return undefined;
  }
}

function clockTicks(): number {
  const run = spawnSync("getconf", ["CLK_TCK"], { encoding: "utf8", timeout: 10_000 });
  const ticks = Number(`${run.stdout}`.trim());
  return run.status === 0 && ticks > 0 ? ticks : 100;
}

function statOf(
  pid: string,
  boot: number,
  ticks: number
): { ppid: number; start: string } | undefined {
  try {
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
    const fields = stat.slice(stat.lastIndexOf(")") + 2).split(" ");
    const started = new Date((boot + Number(fields[19]) / ticks) * 1000);
    return { ppid: Number(fields[1]), start: `${started.toISOString().slice(0, 19)}Z` };
  } catch {
    return undefined;
  }
}

function argsOf(pid: string): string[] {
  try {
    return readFileSync(`/proc/${pid}/cmdline`, "utf8").replace(/\0+$/, "").split("\0");
  } catch {
    return [];
  }
}

function exeOf(pid: string): string {
  try {
    return readlinkSync(`/proc/${pid}/exe`);
  } catch {
    return "";
  }
}

function ompVersionOf(binary: string): { version: string | null; error: string | null } {
  const home = mkdtempSync(path.join(tmpdir(), "delivery-record-omp-"));
  try {
    const run = spawnSync(binary, ["--version"], {
      encoding: "utf8",
      timeout: 30_000,
      env: { PATH: process.env.PATH ?? "/usr/bin:/bin", HOME: home },
    });
    if (run.error)
      return {
        version: null,
        error: `${binary} --version did not run: ${run.error.message}`.slice(0, 300),
      };
    const first = (`${run.stdout}`.trim().split("\n")[0] ?? "").trim();
    if (first.startsWith("omp/") && first.length > 4)
      return { version: first.slice(4), error: null };
    return {
      version: null,
      error: `${binary} --version printed ${JSON.stringify(first.slice(0, 100))} (exit ${run.status})`,
    };
  } finally {
    rmSync(home, { recursive: true, force: true });
  }
}

const SESSION_FLAGS = ["--session-id", "--resume"];

function sessionOf(environ: Map<string, string>, args: readonly string[]): string {
  const named = environ.get("DISPATCH_SESSION_ID");
  if (named) return named;
  for (let at = 0; at + 1 < args.length; at++) {
    if (SESSION_FLAGS.includes(args[at] ?? "")) return args[at + 1] ?? "";
  }
  for (const arg of args) {
    const flag = SESSION_FLAGS.find((each) => arg.startsWith(`${each}=`));
    if (flag) return arg.slice(flag.length + 1);
  }
  return "";
}

function readProcesses(config: Config, at: string): JsonObject {
  const readAt = now();
  const base = { read_at: readAt, at, host: hostname(), pod: null, uid: null, container: null };
  if (!config.runMark)
    return {
      ...base,
      items: [],
      error: "no --run-mark: the harness named no mark its processes carry",
    };
  let pids: string[];
  let boot: number;
  try {
    pids = readdirSync("/proc").filter((entry) => /^[0-9]+$/.test(entry));
    boot = Date.now() / 1000 - Number(readFileSync("/proc/uptime", "utf8").split(" ")[0]);
  } catch (error) {
    return { ...base, items: [], error: `/proc could not be read: ${messageOf(error)}` };
  }
  const ticks = clockTicks();
  const versions = new Map<string, { version: string | null; error: string | null }>();
  const items: JsonObject[] = [];
  for (const pid of pids.sort((a, b) => Number(a) - Number(b))) {
    const environ = environOf(pid);
    if (!environ || environ.get("LEGION_E2E_RUN") !== config.runMark) continue;
    const args = argsOf(pid);
    const omp = ["omp", "omp.real"].includes(path.basename(args[0] ?? ""));
    if (!(omp || environ.get("LEGION_ROLE") || environ.get("LEGION_ISSUE"))) continue;
    const stat = statOf(pid, boot, ticks);
    if (!stat) continue;
    const item: JsonObject = {
      pid: Number(pid),
      ppid: stat.ppid,
      start: stat.start,
      args: args.join(" ").slice(0, 600),
      issue: environ.get("LEGION_ISSUE") ?? "",
      role: environ.get("LEGION_ROLE") ?? "",
      session: sessionOf(environ, args),
      omp_version: null,
    };
    if (omp) {
      const paths = [exeOf(pid), path.isAbsolute(args[0] ?? "") ? (args[0] ?? "") : ""].filter(
        Boolean
      );
      const errors: string[] = [];
      for (const binary of paths) {
        const known = versions.get(binary) ?? ompVersionOf(binary);
        versions.set(binary, known);
        if (known.version) {
          item.omp_version = known.version;
          break;
        }
        if (known.error) errors.push(known.error);
      }
      if (!item.omp_version) item.omp_error = errors.join("; ") || "no executable to ask";
    }
    items.push(item);
  }
  return { ...base, items };
}

function dsnEnvironment(file: string): Record<string, string> {
  const url = new URL(readFileSync(file, "utf8").trim());
  const environment: Record<string, string> = {
    PGHOST: url.hostname,
    PGPORT: url.port || "5432",
    PGDATABASE: decodeURIComponent(url.pathname.replace(/^\//, "")),
    PGUSER: decodeURIComponent(url.username),
  };
  if (url.password) environment.PGPASSWORD = decodeURIComponent(url.password);
  const sslmode = url.searchParams.get("sslmode");
  if (sslmode) environment.PGSSLMODE = sslmode;
  return environment;
}

function readStore(config: Config): { rows: JsonObject[]; read_at: string } | { error: string } {
  if (!config.storeDsnFile)
    return { error: "no --store-dsn-file: the harness named no daemon store" };
  const keys = Object.values(config.issues).map((ref) => ref.key);
  const sql = `select coalesce(json_agg(to_jsonb(l) - 'claim_token' - 'process_locator' - 'prepared_task_brief' - 'prepared_pod'
      order by l.issue, l.task_key, l.attempt, l.launch), '[]')
    from task_agent_launches l
    where l.issue = any(string_to_array(:'keys', ','))
      or l.claim_token in (select token from claims where issue = any(string_to_array(:'keys', ',')))`;
  let environment: Record<string, string>;
  try {
    environment = dsnEnvironment(config.storeDsnFile);
  } catch (error) {
    return { error: `the daemon store's DSN could not be read: ${messageOf(error)}` };
  }
  const run = spawnSync(
    "psql",
    ["-X", "-At", "-v", "ON_ERROR_STOP=1", "-v", `keys=${keys.join(",")}`, "-f", "-"],
    {
      encoding: "utf8",
      input: sql,
      timeout: 60_000,
      env: { PATH: process.env.PATH ?? "", ...environment },
    }
  );
  if (run.status !== 0)
    return { error: `psql answered ${run.status}: ${`${run.stderr}`.trim().slice(0, 400)}` };
  try {
    return { rows: JSON.parse(`${run.stdout}`.trim()) as JsonObject[], read_at: now() };
  } catch (error) {
    return { error: `the daemon store's launch rows were no JSON: ${messageOf(error)}` };
  }
}

function storeFile(state: string): string {
  return path.join(state, "store.json");
}

function keepStore(state: string, config: Config): void {
  const read = readStore(config);
  const kept: { launches: JsonObject[]; reads: number; errors: string[] } = existsSync(
    storeFile(state)
  )
    ? JSON.parse(readFileSync(storeFile(state), "utf8"))
    : { launches: [], reads: 0, errors: [] };
  if ("error" in read) {
    kept.errors.push(read.error);
  } else {
    kept.reads++;
    for (const row of read.rows) {
      const id = `${row.issue}|${row.attempt}|${row.launch}`;
      const earlier = kept.launches.find((launch) => launch.id === id);
      const { id: _drop, ...fields } = { id, ...row };
      if (earlier) {
        Object.assign(earlier, fields, { last_seen: read.read_at });
      } else {
        kept.launches.push({ id, ...fields, first_seen: read.read_at, last_seen: read.read_at });
      }
    }
  }
  writeFileSync(storeFile(state), `${JSON.stringify(kept)}\n`);
}

function timeOfLine(line: string): string | null {
  try {
    const parsed = JSON.parse(line) as unknown;
    if (isObject(parsed)) {
      const time = parsed.time ?? parsed.ts ?? parsed.at;
      if (typeof time === "string") return time;
    }
  } catch {
    const first = line.match(/^(\d{4}-\d{2}-\d{2}[T ][0-9:.]+Z?)/);
    if (first?.[1]) return first[1];
    const slog = line.match(/time=(\S+)/);
    if (slog?.[1]) return slog[1];
  }
  return null;
}

function daemonLog(config: Config, words: readonly string[]): Json {
  if (!config.daemonLog) return { error: "no --daemon-log: the harness named no daemon log" };
  let text: string;
  try {
    text = readFileSync(config.daemonLog, "utf8");
  } catch (error) {
    return { error: `the daemon log could not be read: ${messageOf(error)}` };
  }
  return text
    .split("\n")
    .filter((line) => line !== "" && words.some((word) => line.includes(word)))
    .map((line) => ({ at: timeOfLine(line), line }));
}

function gitCommit(config: Config, sha: string, issue: string): JsonObject {
  const readAt = now();
  if (config.git) {
    const run = spawnSync(
      "git",
      ["-C", config.git, "show", "--no-renames", "--name-status", "--format=%P", sha],
      {
        encoding: "utf8",
        timeout: 30_000,
      }
    );
    if (run.status !== 0)
      return { read_at: readAt, issue, error: `${run.stderr}`.trim().slice(0, 300) };
    const [parents = "", ...rest] = `${run.stdout}`.split("\n");
    const changed = rest
      .filter((line) => line.includes("\t"))
      .map((line) => ({ status: line.split("\t")[0] ?? "", path: line.split("\t")[1] ?? "" }));
    return {
      read_at: readAt,
      issue,
      parents: parents.trim().split(/\s+/).filter(Boolean),
      changed,
    };
  }
  if (config.githubRepo) {
    const run = spawnSync("gh", ["api", `repos/${config.githubRepo}/commits/${sha}`], {
      encoding: "utf8",
      timeout: 60_000,
    });
    if (run.status !== 0)
      return { read_at: readAt, issue, error: `${run.stderr}`.trim().slice(0, 300) };
    const body = JSON.parse(`${run.stdout}`) as JsonObject;
    const parents = Array.isArray(body.parents)
      ? body.parents.filter(isObject).map((p) => String(p.sha))
      : [];
    const changed = Array.isArray(body.files)
      ? body.files
          .filter(isObject)
          .map((f) => ({ status: String(f.status), path: String(f.filename) }))
      : [];
    return { read_at: readAt, issue, parents, changed };
  }
  return {
    read_at: readAt,
    issue,
    error: "no --git or --github-repo: the harness named no repository to read",
  };
}

function commitsOf(workflow: Json): string[] {
  const shas = new Set<string>();
  if (!isObject(workflow)) return [];
  for (const attempt of Array.isArray(workflow.attempts) ? workflow.attempts : []) {
    if (
      isObject(attempt) &&
      isObject(attempt.report) &&
      typeof attempt.report.commit === "string"
    ) {
      shas.add(attempt.report.commit);
    }
  }
  for (const pull of Array.isArray(workflow.pull_requests) ? workflow.pull_requests : []) {
    if (!isObject(pull)) continue;
    for (const field of [pull.head, pull.merge]) {
      if (typeof field === "string" && /^[0-9a-f]{40}$/.test(field)) shas.add(field);
    }
  }
  return [...shas].filter((sha) => /^[0-9a-f]{40}$/.test(sha)).sort();
}

function legionRevision(config: Config): JsonObject {
  if (!config.legion) return { error: "no --legion: the harness named no daemon binary" };
  const run = spawnSync(config.legion, ["version"], { encoding: "utf8", timeout: 30_000 });
  const output = `${run.stdout}${run.stderr}`.trim();
  if (run.status !== 0)
    return { error: `${config.legion} version answered ${run.status}: ${output.slice(0, 300)}` };
  return { version: output, revision: output.match(/\b[0-9a-f]{40}\b/)?.[0] ?? null };
}

function containment(config: Config, revision: string | null): JsonObject {
  const legion: JsonObject = {};
  for (const pr of config.legionPrs) {
    const view = spawnSync(
      "gh",
      [
        "pr",
        "view",
        String(pr),
        "--repo",
        LEGION_REPOSITORY,
        "--json",
        "state,mergeCommit,headRefOid",
      ],
      { encoding: "utf8", timeout: 60_000 }
    );
    if (view.status !== 0) {
      legion[String(pr)] = {
        contained: null,
        commit: null,
        error: `${view.stderr}`.trim().slice(0, 300),
      };
      continue;
    }
    const body = JSON.parse(`${view.stdout}`) as JsonObject;
    const commit =
      body.state === "MERGED" && isObject(body.mergeCommit)
        ? String(body.mergeCommit.oid)
        : String(body.headRefOid);
    if (!revision || !config.legionCheckout) {
      legion[String(pr)] = {
        contained: null,
        commit,
        error: "no daemon revision or no --legion-checkout to compare",
      };
      continue;
    }
    spawnSync("git", ["-C", config.legionCheckout, "fetch", "--quiet", "origin", commit], {
      timeout: 120_000,
    });
    const ancestor = spawnSync(
      "git",
      ["-C", config.legionCheckout, "merge-base", "--is-ancestor", commit, revision],
      {
        timeout: 60_000,
      }
    );
    legion[String(pr)] =
      ancestor.status === 0 || ancestor.status === 1
        ? { contained: ancestor.status === 0, commit, state: String(body.state) }
        : { contained: null, commit, error: `${ancestor.stderr}`.trim().slice(0, 300) };
  }
  return legion;
}

function release(config: Config): JsonObject {
  const daemon = legionRevision(config);
  const revision = typeof daemon.revision === "string" ? daemon.revision : null;
  return {
    read_at: now(),
    daemon: { pod: null, uid: null, image_id: null, revision, version: daemon.version ?? null },
    selected: {
      image: null,
      digest: null,
      source_commit: revision,
      ...selectedOmp(config),
      verified: false,
      how: "the local stack's own binaries: `legion version` of the daemon the harness ran, and `omp --version` of its panes' Oh My Pi",
    },
    legion: containment(config, revision),
    ...(daemon.error ? { error: String(daemon.error) } : {}),
  };
}

function movesFile(state: string): string {
  return path.join(state, "moves.jsonl");
}

function processesFile(state: string): string {
  return path.join(state, "processes.jsonl");
}

function readLines(file: string): JsonObject[] {
  if (!existsSync(file)) return [];
  return readFileSync(file, "utf8")
    .split("\n")
    .filter((line) => line.trim() !== "")
    .map((line) => JSON.parse(line) as JsonObject);
}

function selectedOmp(config: Config): JsonObject {
  if (!config.omp) return { omp: null, omp_error: "no --omp: the harness named no Oh My Pi" };
  const found = ompVersionOf(config.omp);
  return found.version ? { omp: found.version } : { omp: null, omp_error: found.error };
}

async function init(values: Record<string, unknown>): Promise<void> {
  const state = required(values, "state");
  const config: Config = {
    dispatch: new URL(required(values, "dispatch")).toString(),
    headerFile: path.resolve(required(values, "header-file")),
    scenario: named(required(values, "scenario"), "--scenario"),
    main: named(required(values, "main"), "--main"),
    person: required(values, "person"),
    legionPrs: ((values["legion-pr"] as string[] | undefined) ?? []).map((pr) => {
      if (!/^[1-9][0-9]*$/.test(pr))
        throw new UsageError(`--legion-pr ${pr} is no pull request number`);
      return Number(pr);
    }),
    issues: {},
  };
  for (const [flag, field] of [
    ["daemon-log", "daemonLog"],
    ["store-dsn-file", "storeDsnFile"],
    ["run-mark", "runMark"],
    ["legion", "legion"],
    ["omp", "omp"],
    ["git", "git"],
    ["legion-checkout", "legionCheckout"],
  ] as const) {
    const value = values[flag];
    if (typeof value === "string") config[field] = path.resolve(value);
  }
  if (typeof values["github-repo"] === "string") config.githubRepo = values["github-repo"];
  if (typeof values.suffix === "string") config.suffix = values.suffix;
  if (config.git && config.githubRepo)
    throw new UsageError("--git and --github-repo name two repositories: give one");
  headersOf(config);
  mkdirSync(state, { recursive: true, mode: 0o700 });
  if (existsSync(configPath(state)))
    throw new UsageError(`${state} already holds a record's config`);
  writeConfig(state, config);
}

function addIssue(values: Record<string, unknown>): void {
  const state = required(values, "state");
  const config = readConfig(state);
  const name = named(required(values, "name"), "--name");
  const key = required(values, "key");
  if (!KEY.test(key)) throw new UsageError(`--key ${key} is no issue key`);
  const earlier = config.issues[name];
  if (earlier && earlier.key !== key) throw new UsageError(`${name} is already ${earlier.key}`);
  config.issues[name] = { key };
  writeConfig(state, config);
}

async function keepMove(values: Record<string, unknown>): Promise<void> {
  const state = required(values, "state");
  const config = readConfig(state);
  let move: unknown;
  try {
    move = JSON.parse(required(values, "move"));
  } catch (error) {
    throw new UsageError(`--move is no JSON: ${messageOf(error)}`);
  }
  if (!isObject(move) || typeof move.name !== "string")
    throw new UsageError("--move must be an object with a name");
  named(move.name, "the move's name");
  const earlier = readLines(movesFile(state));
  if (earlier.some((kept) => kept.name === move.name))
    throw new UsageError(`a move named ${move.name} is already kept`);
  const workflows = await readWorkflows(config);
  const live = await readLive(config, workflows);
  const processes = readProcesses(config, move.name);
  appendFileSync(processesFile(state), `${JSON.stringify(processes)}\n`);
  keepStore(state, config);
  const kept: JsonObject = {
    ...move,
    move: earlier.length,
    made_at: typeof move.made_at === "string" ? move.made_at : now(),
    workflows,
    live,
    processes,
  };
  appendFileSync(movesFile(state), `${JSON.stringify(kept)}\n`);
}

async function writeRecord(values: Record<string, unknown>): Promise<void> {
  const state = required(values, "state");
  const out = required(values, "out");
  const config = readConfig(state);
  if (!config.issues[config.main])
    throw new UsageError(`the main issue ${config.main} was never named with issue`);
  appendFileSync(processesFile(state), `${JSON.stringify(readProcesses(config, "end"))}\n`);
  keepStore(state, config);
  const issues: Record<string, JsonObject> = {};
  let firstCreated: number | undefined;
  let workflowReadAt = now();
  for (const [name, ref] of Object.entries(config.issues)) {
    const kept: JsonObject = { key: ref.key, project: ref.key.replace(/-[0-9]+$/, "") };
    try {
      kept.issue = await readJson(config, issuePath(ref.key));
      if (isObject(kept.issue) && typeof kept.issue.project === "string")
        kept.project = kept.issue.project;
    } catch (error) {
      kept.issue = { error: messageOf(error) };
    }
    try {
      kept.workflow = await readJson(config, issuePath(ref.key, "/workflow"));
      if (name === config.main) workflowReadAt = now();
    } catch (error) {
      kept.workflow = { error: messageOf(error) };
    }
    try {
      kept.events = await readEvents(config, ref.key);
      for (const event of kept.events) {
        if (isObject(event) && event.type === "issue.created" && typeof event.id === "number") {
          firstCreated = firstCreated === undefined ? event.id : Math.min(firstCreated, event.id);
        }
      }
    } catch (error) {
      kept.events = [];
      kept.events_error = messageOf(error);
    }
    issues[name] = kept;
  }
  const keys = Object.values(config.issues).map((ref) => ref.key);
  const log: JsonObject[] = [];
  let logError: string | undefined;
  if (firstCreated === undefined) {
    logError = "no issue.created event was read, so the event log has no start";
  } else {
    let after = firstCreated - 1;
    try {
      for (let page = 0; page < MAX_PAGES; page++) {
        const body = await readJson(config, `/api/v2/events?after=${after}&limit=${LOG_PAGE}`);
        if (!isObject(body) || !Array.isArray(body.items))
          throw new Error("the event log is no list");
        for (const item of body.items) {
          if (!isObject(item)) continue;
          const issueKey = typeof item.issue_key === "string" ? item.issue_key : "";
          const payloadIssue =
            isObject(item.payload) && typeof item.payload.issue === "string"
              ? item.payload.issue
              : "";
          if (keys.includes(issueKey) || keys.includes(payloadIssue)) log.push(item);
          if (typeof item.id === "number") after = Math.max(after, item.id);
        }
        if (body.items.length < LOG_PAGE) break;
      }
    } catch (error) {
      logError = messageOf(error);
    }
  }
  const sessions = new Set<string>();
  for (const kept of Object.values(issues))
    for (const session of openSessionsAll(kept.workflow)) sessions.add(session);
  const store = existsSync(storeFile(state))
    ? (JSON.parse(readFileSync(storeFile(state), "utf8")) as JsonObject)
    : null;
  const storeLaunches = isObject(store) && Array.isArray(store.launches) ? store.launches : [];
  for (const launch of storeLaunches)
    if (isObject(launch) && typeof launch.session === "string" && launch.session)
      sessions.add(launch.session);
  const commits: JsonObject = {};
  for (const [name, kept] of Object.entries(issues)) {
    for (const sha of commitsOf(kept.workflow ?? null))
      commits[sha] ??= gitCommit(config, sha, config.issues[name]?.key ?? "");
  }
  const main = issues[config.main] ?? {};
  const origin = new URL(config.dispatch).origin;
  const record: JsonObject = {
    scenario: config.scenario,
    local: true,
    workflow_read_at: workflowReadAt,
    workflow: main.workflow ?? null,
    events: main.events ?? [],
    issues,
    log,
    ...(logError ? { log_error: logError } : {}),
    moves: readLines(movesFile(state)),
    origin,
    expect: { person: config.person, origin },
    release: release(config),
    pods: { error: NO_PODS },
    daemon: {
      deployment_uid: null,
      pods: [],
      log: daemonLog(config, [...keys, ...sessions]),
      error: NO_DEPLOYMENT,
    },
    processes: readLines(processesFile(state)),
    store: isObject(store)
      ? {
          launches: storeLaunches.map((launch) => {
            if (!isObject(launch)) return launch;
            const { id: _id, ...fields } = launch;
            return fields;
          }),
          reads: store.reads ?? 0,
          ...(Array.isArray(store.errors) && store.errors.length > 0
            ? { error: store.errors.map(String).join("; ") }
            : {}),
        }
      : { error: "the daemon store was never read" },
    git: { commits },
    ...(config.suffix ? { suffix: config.suffix } : {}),
  };
  mkdirSync(path.dirname(path.resolve(out)), { recursive: true });
  writeFileSync(out, `${JSON.stringify(record, null, 2)}\n`);
}

function openSessionsAll(workflow: Json | undefined): string[] {
  const sessions = new Set<string>();
  if (!isObject(workflow) || !Array.isArray(workflow.attempts)) return [];
  for (const attempt of workflow.attempts) {
    if (!isObject(attempt) || !Array.isArray(attempt.launches)) continue;
    for (const launch of attempt.launches) {
      if (isObject(launch) && typeof launch.session === "string" && launch.session !== "")
        sessions.add(launch.session);
    }
  }
  return [...sessions];
}

function required(values: Record<string, unknown>, flag: string): string {
  const value = values[flag];
  if (typeof value !== "string" || value === "") throw new UsageError(`--${flag} is required`);
  return value;
}

function named(value: string, what: string): string {
  if (!NAME.test(value))
    throw new UsageError(`${what} ${value} is no name of lowercase letters, digits and dashes`);
  return value;
}

async function main(argv: readonly string[]): Promise<number> {
  const [command, ...rest] = argv;
  let values: Record<string, unknown>;
  try {
    values = parseArgs({
      args: [...rest],
      options: {
        state: { type: "string" },
        dispatch: { type: "string" },
        "header-file": { type: "string" },
        scenario: { type: "string" },
        main: { type: "string" },
        person: { type: "string" },
        "daemon-log": { type: "string" },
        "store-dsn-file": { type: "string" },
        "run-mark": { type: "string" },
        legion: { type: "string" },
        omp: { type: "string" },
        git: { type: "string" },
        "github-repo": { type: "string" },
        "legion-checkout": { type: "string" },
        "legion-pr": { type: "string", multiple: true },
        suffix: { type: "string" },
        name: { type: "string" },
        key: { type: "string" },
        move: { type: "string" },
        out: { type: "string" },
      },
      strict: true,
    }).values;
    switch (command) {
      case "init":
        await init(values);
        return 0;
      case "issue":
        addIssue(values);
        return 0;
      case "move":
        await keepMove(values);
        return 0;
      case "record":
        await writeRecord(values);
        return 0;
      default:
        throw new UsageError(command === undefined ? "no command" : `no command ${command}`);
    }
  } catch (error) {
    if (error instanceof UsageError || (error instanceof TypeError && "code" in error)) {
      process.stderr.write(`delivery-record: ${messageOf(error)}\n${USAGE}\n`);
      return 2;
    }
    process.stderr.write(`delivery-record: ${messageOf(error)}\n`);
    return 1;
  }
}

if (import.meta.main) process.exit(await main(Bun.argv.slice(2)));
