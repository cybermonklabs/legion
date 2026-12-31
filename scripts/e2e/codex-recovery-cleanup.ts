import { existsSync, mkdtempSync, readFileSync, renameSync, rmSync, rmdirSync, unlinkSync, writeFileSync } from "node:fs";
import { isAbsolute, dirname, join } from "node:path";
import {
  adapterJSON, call, CleanupContradiction, CleanupReopened, durableJSON, equal, errno, IncompleteCreateObservation, Interrupted,
  json, list, named, nonce, nonnegative, now, numberValue, object, parseJSON, pause, positive, readObject, record, require,
  StagingReadUnavailable, Unknown, writeJSON, type Environment, type RecordObject,
} from "./codex-recovery-io.ts";
import {
  cleanupHistory, escapeRegex, eventStatusChange, full, isFile, nativeIssue, pendingStop, recordEventStatuses,
  rememberCleanupHistory, rememberWorkflowStatus, stopped, verifyEventPage, verifyObservedStatuses,
  type CleanupHistory, type NativeIssue, type NativeRead,
} from "./codex-recovery-evidence.ts";
import { pendingPath } from "./codex-recovery-proxy.ts";

export type { NativeIssue, NativeRead } from "./codex-recovery-evidence.ts";
export const WRITE_SETTLE_SECONDS = 10 * 60 + 60;
export const RECONCILE_POLL_SECONDS = 5;
export const STAGING_READ_TIMEOUT = 30;
export const STAGING_RUN_TIMEOUT = 180;
const CLEANUP_WRITE_ATTEMPTS = 3;
const CLEANUP_REF_ATTEMPTS = 2;

export interface StagingTarget {
  mode: "staging";
  dispatch: string;
  project: string;
  repo: string;
  github: string;
}

export interface IssueIdentity {
  key: string;
  project: string;
  repo: string;
  title: string;
}

interface CreateRequest {
  operation: "create";
  work: string;
  label: string;
  target: StagingTarget;
}

interface CleanupRequest {
  operation: "cleanup";
  work: string;
  target: StagingTarget;
  dispatch: readonly string[];
  identity: IssueIdentity;
  fence: number;
  checked_stop: NativeIssue | null;
  authorized: string;
  refusal: string;
  minimum: number;
  exact_fence: boolean;
  allow_write: boolean;
  journal: string;
  confirmation: string;
  turn: number;
  deadline: number;
}

export interface CleanupReceipt extends RecordObject {
  issue: string;
  status: NativeIssue["status"];
  last_seq: number;
}

export type Runner = (action: "create" | "start" | "capture" | "cleanup", options?: string[], control?: { label?: string; env?: Environment; deadline?: number }) => Promise<void>;

export function stagingOrigin(name: string): string {
  const value = (process.env[name] ?? "").replace(/[\t\n\r]/g, "").trimStart();
  const origin = /^https:\/\/([^/?:#@]+)(?::([0-9]*))?\/?(?:\?)?(?:#)?$/i.exec(value);
  const invalid = `${name} must name a staging HTTPS origin`;
  require(origin && origin[0] === value, invalid);
  const host = origin[1].toLowerCase();
  const port = origin[2] ? Number(origin[2]) : 443;
  require(host.split(".").includes("staging") && port > 0 && port <= 65535, invalid);
  return `https://${host}${port === 443 ? "" : `:${port}`}`;
}

export function adapterEnvironment(): Environment {
  const env = { ...process.env };
  delete env.STAGING_RUN_SCRATCH_TOKEN;
  return env;
}

export async function withProxyDirectory<T>(action: (directory: string) => Promise<T>): Promise<T> {
  const directory = mkdtempSync("/tmp/codex-page-");
  try {
    return await action(directory);
  } finally {
    rmSync(directory, { recursive: true });
  }
}

function stagingReadEnvironment(runDir: string, target: StagingTarget): Environment {
  const env = adapterEnvironment();
  for (const key of ["DISPATCH_TOKEN", "DISPATCH_TOKEN_FILE", "DISPATCH_TOKEN_BROKER", "DISPATCH_TOKEN_BROKER_READ",
    "DISPATCH_TOKEN_BROKER_AS_OF", "DISPATCH_BROKER_TOKEN_FILE", "DISPATCH_BROKER_DPOP_KEY_FILE", "DISPATCH_RESULTS_TOKEN"])
    delete env[key];
  return { ...env, DISPATCH_URL: target.dispatch, ENVOY_CONFIG_FILE: join(runDir, ".no-default-envoy-config"), AGENT_SECRETS_URL: stagingOrigin("STAGING_RUN_BROKER_URL") };
}

async function proxyRead(env: Environment, dispatch: readonly string[], operation: string, timeout: number, ...args: string[]): Promise<Buffer> {
  const scoped: Environment = { ...env, DISPATCH_TOKEN_BROKER: "1", DISPATCH_HOST: "omp" };
  for (const key of ["LEGION_CODEX_THREAD_FILE", "LEGION_CODEX_PANE_RECEIPT", "CODEX_THREAD_ID"]) delete scoped[key];
  return withProxyDirectory(directory => call([
    ...dispatch, "proxy", "--socket", join(directory, "d.sock"), "--", process.execPath, "--no-env-file", join(import.meta.dir, "codex-recovery-proxy.ts"), ...args,
  ], operation, timeout, { env: scoped, scoped: true }));
}

export function stagingReader(runDir: string, target: StagingTarget, dispatch: readonly string[], operation: string, inRunner = false): NativeRead {
  const env = stagingReadEnvironment(runDir, target);
  return async (path, timeout = STAGING_READ_TIMEOUT) => {
    let output: Buffer;
    try {
      const limit = Math.min(STAGING_READ_TIMEOUT, timeout);
      output = path.startsWith("/api/v2/")
        ? await proxyRead(env, dispatch, operation, limit, path)
        : await call([...dispatch, "api", "--path", path], operation, limit, { env, scoped: !inRunner });
    } catch (error) {
      if (!(error instanceof Unknown) || error instanceof Interrupted) throw error;
      throw new StagingReadUnavailable(error.message);
    }
    try {
      return parseJSON(output);
    } catch {
      throw new Unknown(`${operation} received invalid native JSON`);
    }
  };
}

function scopedCleanupIssue(value: unknown, identity: Partial<IssueIdentity>): value is NativeIssue {
  return nativeIssue(value) && Object.entries(identity).every(([field, expected]) => value[field] === expected);
}

export function verifyCleanupIssue(value: unknown, identity: IssueIdentity): asserts value is NativeIssue {
  require(scopedCleanupIssue(value, identity), "cleanup retry could not verify the owned staging issue and sequence");
}

function observeCleanupIssue(work: string, issue: unknown, identity: IssueIdentity, minimum = 1, checkedStop?: NativeIssue): CleanupHistory {
  verifyCleanupIssue(issue, identity);
  const history = rememberCleanupHistory(work, { issue });
  require(issue.last_seq >= minimum, "cleanup retry read an older native issue sequence");
  if (checkedStop && issue.last_seq === checkedStop.last_seq && issue.status !== checkedStop.status)
    throw new CleanupContradiction("native issue reply contradicts its authorized observation");
  return history;
}

async function waitForCleanup(read: NativeRead, work: string, identity: IssueIdentity, fence: number, minimum: number, refsOnly: boolean, deadline: number, checkedStop?: NativeIssue): Promise<NativeIssue> {
  const { key } = identity;
  while (true) {
    const finalRead = now() >= deadline;
    let issue: unknown;
    try {
      issue = await read(`/api/v1/issues/${key}`);
    } catch (error) {
      if (!(error instanceof Unknown)) throw error;
      if (finalRead) throw new Unknown(`cleanup could not confirm native issue state for ${key}: ${error.message}`);
      await pause(Math.max(0, Math.min(RECONCILE_POLL_SECONDS, deadline - now())));
      continue;
    }
    observeCleanupIssue(work, issue, identity, Math.max(fence, minimum), checkedStop);
    verifyCleanupIssue(issue, identity);
    if (stopped(issue.status)) return issue;
    require(!refsOnly, `owned issue ${key} reopened after its confirmed stop`);
    if (issue.last_seq > fence || finalRead) return issue;
    await pause(Math.max(0, Math.min(RECONCILE_POLL_SECONDS, deadline - now())));
  }
}

async function readCleanupObservation<T>(read: NativeRead, work: string, path: string, unconfirmed: string, deadline: number, retain: (value: unknown) => { observation: T; history: CleanupHistory }, pollSeconds: number) {
  let problem = unconfirmed;
  const pending = join(work, "cleanup-observation.pending");
  while (true) {
    const remaining = deadline - now();
    require(remaining > 0, problem);
    durableJSON(pending, path);
    let raw: unknown;
    try {
      raw = await read(path, remaining);
    } catch (error) {
      if (!(error instanceof Unknown)) throw error;
      unlinkSync(pending);
      if (!(error instanceof StagingReadUnavailable)) throw error;
      problem = `${unconfirmed}: ${error.message}`;
      await pause(Math.max(0, Math.min(pollSeconds, deadline - now())));
      continue;
    }
    let retained: { observation: T; history: CleanupHistory };
    try {
      retained = retain(raw);
    } catch (error) {
      if (error instanceof Unknown) unlinkSync(pending);
      throw error;
    }
    unlinkSync(pending);
    require(now() < deadline, unconfirmed);
    return retained;
  }
}

export function importRunnerObservations(work: string, runDir: string, identity: IssueIdentity): void {
  require(!existsSync(join(runDir, "recovery-observation.pending")) && !existsSync(join(work, "cleanup-observation.pending")),
    "incomplete native recovery observation");
  const cursor = rememberCleanupHistory(work).runner_reads;
  require(nonnegative(cursor), "invalid staging runner observation position");
  const path = join(runDir, "recovery-observations.jsonl");
  if (!isFile(path)) {
    require(cursor === 0, "staging runner observation history disappeared");
    return;
  }
  const raw = readFileSync(path);
  require(raw.at(-1) === 10, "incomplete staging runner observation");
  const lines = new TextDecoder("utf-8", { fatal: true }).decode(raw.subarray(0, -1)).split("\n");
  require(cursor <= lines.length, "invalid staging runner observation position");
  for (let i = cursor; i < lines.length; i++) {
    let value: unknown;
    try {
      value = parseJSON(lines[i]);
    } catch {
      throw new Unknown("invalid staging runner observation");
    }
    const observation = record(value, "invalid staging runner observation");
    const keys = Object.keys(observation).sort().join(",");
    const runnerReads = i + 1;
    if (keys === "issue") {
      const { issue } = observation;
      verifyCleanupIssue(issue, identity);
      rememberCleanupHistory(work, { issue, allowStale: true, runnerReads });
    } else if (keys === "workflow") {
      const { workflow } = observation;
      require(object(workflow) && named(workflow.phase), "invalid staging runner workflow observation");
      rememberWorkflowStatus(work, workflow, [identity.key, identity.project, identity.repo], workflow.phase, runnerReads);
    } else {
      require(keys === "after,events", "invalid staging runner observation");
      const { after, events: page } = observation;
      require(nonnegative(after), "invalid staging runner event cursor");
      verifyEventPage(page, identity.key, "staging runner", after);
      rememberCleanupHistory(work, { page, after, runnerReads });
    }
  }
}

export async function checkCleanupStopHistory(read: NativeRead, work: string, identity: IssueIdentity, fence: number, latest: NativeIssue, turn: number | string, deadline: number, checkedStop?: NativeIssue, pollSeconds = RECONCILE_POLL_SECONDS): Promise<NativeIssue> {
  const { key } = identity;
  const path = `/api/v1/issues/${key}`;
  const unconfirmed = `cleanup could not confirm issue history for ${key}`;
  let after = checkedStop?.last_seq ?? 0;
  let history = observeCleanupIssue(work, latest, identity, Math.max(fence, after), checkedStop);
  function verifyHistory(observed: CleanupHistory) {
    const statuses: (NativeIssue["status"] | undefined)[] = [];
    recordEventStatuses(observed.events, statuses, key, "cleanup retry", event => {
      if (!checkedStop) writeJSON(join(work, `cleanup-stop-event-${turn}.json`), event);
    });
    verifyObservedStatuses(statuses, observed.statuses, key, "native issue reply contradicts its stop history");
    return statuses;
  }
  let statuses = verifyHistory(history);
  while (after < latest.last_seq) {
    const page = await readCleanupObservation(read, work, `${path}/events?after=${after}&limit=200`, unconfirmed, deadline, candidate => {
      verifyEventPage(candidate, key, "cleanup retry", after);
      return { observation: candidate, history: rememberCleanupHistory(work, { page: candidate, after }) };
    }, pollSeconds);
    require(page.observation.length > 0, `incomplete cleanup retry event history for ${key}`);
    statuses = verifyHistory(page.history);
    after = page.observation[page.observation.length - 1].seq;
    if (after > latest.last_seq) {
      const result = await readCleanupObservation(read, work, path, `cleanup could not confirm native issue state for ${key}`, deadline, candidate => {
        verifyCleanupIssue(candidate, identity);
        return { observation: candidate, history: observeCleanupIssue(work, candidate, identity, after, checkedStop) };
      }, pollSeconds);
      latest = result.observation;
      history = result.history;
      statuses = verifyHistory(history);
    }
  }
  require(now() < deadline, unconfirmed);
  if (stopped(latest.status)) require(statuses.length >= latest.last_seq && statuses[latest.last_seq - 1] === latest.status, `missing native stop event for ${key}`);
  return latest;
}

function parseTarget(value: unknown): StagingTarget {
  const target = record(value, "invalid staging runner hook request");
  const { mode, dispatch, project, repo, github } = target;
  require(mode === "staging" && named(dispatch) && named(project) && named(repo) && named(github), "invalid staging runner hook request");
  return { mode, dispatch, project, repo, github };
}

function decodeCleanupRequest(request: RecordObject, work: string, target: StagingTarget): CleanupRequest {
  const invalid = "invalid staging runner hook request";
  const { dispatch, fence, minimum, exact_fence, allow_write, turn } = request;
  const deadline = numberValue(request.deadline);
  const identity = record(request.identity, invalid);
  const { key, project, repo, title } = identity;
  require(named(key) && named(project) && named(repo) && named(title) && project === target.project && repo === target.repo
    && full(new RegExp(`${escapeRegex(project)}-[1-9][0-9]*`), key), invalid);
  const checked_stop = request.checked_stop;
  require(checked_stop === null || (nativeIssue(checked_stop) && stopped(checked_stop.status)), invalid);
  require(list(dispatch) && dispatch.length > 0 && dispatch.every(named) && nonnegative(fence) && positive(minimum)
    && typeof exact_fence === "boolean" && typeof allow_write === "boolean" && nonnegative(turn)
    && typeof deadline === "number" && Number.isFinite(deadline), invalid);
  const paths = { authorized: request.authorized, refusal: request.refusal, journal: request.journal, confirmation: request.confirmation };
  const expected = { authorized: `cleanup-stop-authorized-${turn}.json`, refusal: `cleanup-refusal-${turn}.txt`,
    journal: turn === 0 ? "stop-request.json" : `stop-retry-${turn}.json`, confirmation: `cleanup-stop-observed-${turn}.json` };
  for (const field of ["authorized", "refusal", "journal", "confirmation"] as const) require(paths[field] === join(work, expected[field]), invalid);
  return { operation: "cleanup", work, target, dispatch, identity: { key, project, repo, title }, fence, checked_stop, minimum,
    exact_fence, allow_write, turn, deadline, authorized: join(work, expected.authorized), refusal: join(work, expected.refusal),
    journal: join(work, expected.journal), confirmation: join(work, expected.confirmation) };
}

function journalCreate(request: CreateRequest, payload: RecordObject): void {
  const { label } = request;
  require(payload.label === label && equal(payload.target, request.target) && named(payload.session) && payload.session === process.env.DISPATCH_SESSION_ID
    && named(payload.title) && full(new RegExp(`\\[staging-run ${escapeRegex(label)} [0-9a-f-]{36}\\]`), payload.title),
    "refusing to journal an unexpected staging issue request");
  const updated = new Date(Date.now() - 5 * 60 * 1000).toISOString().replace(/Z$/, "000+00:00");
  durableJSON(join(request.work, "create-request.json"), { ...payload, updated_from: updated });
}

async function authorizeCleanup(request: CleanupRequest, phase: string, payload: RecordObject): Promise<NativeIssue | undefined> {
  const { work, identity, turn, deadline, journal, confirmation, authorized } = request;
  const observed = payload.issue;
  const checkedStop = isFile(authorized) ? readObject(authorized) : request.checked_stop ?? undefined;
  const read = stagingReader(join(work, "staging"), request.target, request.dispatch, "cleanup retry read", true);
  try {
    if (checkedStop) verifyCleanupIssue(checkedStop, identity);
    const minimum = Math.max(request.minimum, checkedStop?.last_seq ?? 1);
    importRunnerObservations(work, join(work, "staging"), identity);
    observeCleanupIssue(work, observed, identity, minimum, checkedStop);
    verifyCleanupIssue(observed, identity);
    if (phase === "before-stop") {
      const { kind } = payload;
      const sequence = observed.last_seq;
      require(request.allow_write && !existsSync(confirmation) && (!request.exact_fence || sequence === minimum) && pendingStop(observed.status)
        && kind === (observed.status === "triage" ? "triage" : "admitted"), "refusing a staging stop without an authorized fence");
      const latest = await checkCleanupStopHistory(read, work, identity, sequence, observed, turn, deadline);
      require(latest.last_seq === sequence, "owned issue advanced while verifying its stop fence");
      durableJSON(journal, { issue: identity.key, sequence, kind });
      return;
    }
    require(phase === "before-refs" && stopped(observed.status), "cleanup ref authorization requires a stopped issue");
    if (!existsSync(confirmation)) durableJSON(confirmation, observed);
    const fence = isFile(journal) ? readObject(journal).sequence : request.fence;
    require(nonnegative(fence), "invalid cleanup stop journal");
    let latest = await checkCleanupStopHistory(read, work, identity, fence, observed, `${turn}-stock`, deadline, checkedStop);
    const { key } = identity;
    let current: NativeIssue;
    while (true) {
      const result = await readCleanupObservation(read, work, `/api/v1/issues/${key}`, `cleanup could not recheck the stopped issue for ${key}`, deadline, candidate => {
        verifyCleanupIssue(candidate, identity);
        return { observation: candidate, history: observeCleanupIssue(work, candidate, identity, latest.last_seq, latest) };
      }, RECONCILE_POLL_SECONDS);
      current = result.observation;
      if (!stopped(current.status)) throw new CleanupReopened(`owned issue ${key} reopened after its confirmed stop`);
      if (current.last_seq === latest.last_seq) break;
      latest = await checkCleanupStopHistory(read, work, identity, fence, current, `${turn}-stock`, deadline, latest);
    }
    if (!isFile(authorized) || current.last_seq !== checkedStop?.last_seq) {
      const pending = `${authorized.slice(0, -5)}.next`;
      durableJSON(pending, current);
      renameSync(pending, authorized);
    }
    return current;
  } catch (error) {
    if (!(error instanceof Unknown)) throw error;
    writeFileSync(join(work, `cleanup-ref-authorization-${turn}.log`), error.message, { mode: 0o600 });
    if (error instanceof CleanupReopened || error instanceof CleanupContradiction)
      writeFileSync(request.refusal, error.message, { mode: 0o600 });
    throw error;
  }
}

export async function handleRunnerHook(phase: string): Promise<void> {
  const raw = process.env.CODEX_RECOVERY_HOOK_REQUEST ?? "null";
  delete process.env.CODEX_RECOVERY_HOOK_REQUEST;
  const invalid = "invalid staging runner hook request";
  let request: RecordObject;
  let payload: RecordObject;
  try {
    request = record(parseJSON(raw), invalid);
    payload = record(parseJSON(readFileSync(0)), invalid);
  } catch {
    throw new Unknown(invalid);
  }
  const { work, operation } = request;
  require(named(work) && isAbsolute(work), invalid);
  if (phase === "before-create" && operation === "create") {
    require(named(request.label), invalid);
    journalCreate({ operation, work, target: parseTarget(request.target), label: request.label }, payload);
  } else if ((phase === "before-stop" || phase === "before-refs") && operation === "cleanup") {
    const verified = await authorizeCleanup(decodeCleanupRequest(request, work, parseTarget(request.target)), phase, payload);
    if (phase === "before-refs") console.log(json(verified));
  } else throw new Unknown("unexpected staging runner hook phase");
}

export function hookEnvironment(request: CreateRequest | CleanupRequest): Environment {
  return { ...process.env, CODEX_RECOVERY_HOOK_REQUEST: json(request) };
}

async function createCandidates(read: NativeRead, runDir: string, target: StagingTarget, dispatch: readonly string[], route: string, query: string, limit: number, title: string, retain: (rows: unknown[]) => void): Promise<(RecordObject & { key: string; title: string })[]> {
  const page = await read(`${route}?${query}`);
  let rows = object(page) ? page.items : undefined;
  if (list(rows)) retain(rows);
  require(list(rows) && object(page) && typeof page.total === "number" && Number.isSafeInteger(page.total) && rows.length === Math.min(limit, page.total),
    "create reconciliation could not read one complete candidate page");
  if (page.total > rows.length) {
    const journal = join(dirname(runDir), `create-list-${nonce()}.jsonl`);
    let output: Buffer;
    try {
      output = await proxyRead(stagingReadEnvironment(runDir, target), dispatch, "create candidate continuation", 70, route, query, journal, title);
    } finally {
      if (existsSync(pendingPath(journal))) throw new IncompleteCreateObservation("create reconciliation has an incomplete continuation observation");
      if (isFile(journal)) {
        try {
          const raw = readFileSync(journal);
          if (raw.at(-1) !== 10) throw new SyntaxError();
          for (const line of new TextDecoder("utf-8", { fatal: true }).decode(raw.subarray(0, -1)).split("\n")) {
            const observed = parseJSON(line);
            if (!list(observed) || !observed.length || !observed.every(row => object(row) && row.title === title && named(row.key))) throw new SyntaxError();
            retain(observed);
          }
        } catch (error) {
          if (!(error instanceof SyntaxError || error instanceof TypeError)) throw error;
          throw new IncompleteCreateObservation("create reconciliation has an invalid continuation observation");
        }
      }
    }
    const scanned = adapterJSON(output, "create candidate continuation");
    require(!Object.hasOwn(scanned, "error"), "create reconciliation received invalid candidate continuation");
    rows = scanned.items;
    if (list(rows)) retain(rows);
  }
  require(list(rows) && rows.every((row): row is RecordObject & { key: string; title: string } => object(row) && named(row.title) && named(row.key)),
    "create reconciliation received invalid candidate rows");
  require(new Set(rows.map(row => row.key)).size === rows.length, "create reconciliation received repeated candidate keys");
  return rows;
}

export async function reconcileCreate(work: string, runDir: string, label: string, target: StagingTarget, dispatch: readonly string[], deadline: number): Promise<string> {
  const request = readObject(join(work, "create-request.json"));
  const { title, session, updated_from } = request;
  require(request.label === label && equal(request.target, target) && named(title) && named(session) && named(updated_from),
    "create reconciliation lacks an exact title and proven-session target");
  const read = stagingReader(runDir, target, dispatch, "create reconciliation read");
  const { project, repo } = target;
  const limit = 100;
  const query = new URLSearchParams({ updated_from, limit: String(limit) }).toString();
  const route = `/api/v2/projects/${project}/issues`;
  const issueKey = new RegExp(`${escapeRegex(project)}-[1-9][0-9]*`);
  const summary = { title, repo };
  const scope = { ...summary, project };
  const observations = new Map<string, NativeIssue[]>();
  function retainIssue(candidate: unknown, key: string, expected: Partial<IssueIdentity>) {
    if (full(issueKey, key) && scopedCleanupIssue(candidate, { ...expected, key })) {
      const rows = observations.get(key) ?? [];
      rows.push(candidate);
      observations.set(key, rows);
    }
  }
  function retainRows(rows: unknown[]) {
    for (const row of rows) if (object(row) && named(row.key) && (!Object.hasOwn(row, "project") || row.project === project)) retainIssue(row, row.key, summary);
  }
  let key: string;
  let issue: unknown;
  let events: unknown;
  while (true) {
    const finalRead = now() >= deadline;
    let problem: string;
    try {
      const rows = await createCandidates(read, runDir, target, dispatch, route, query, limit, title, retainRows);
      const matches = rows.filter(row => row.title === title);
      require(matches.length <= 1, "create reconciliation found more than one exact title");
      problem = "create reconciliation found no current exact title";
      if (matches.length) {
        key = matches[0].key;
        require(full(issueKey, key), "create reconciliation found a foreign issue key");
        const path = `/api/v1/issues/${key}`;
        try {
          issue = await read(path);
          retainIssue(issue, key, scope);
          events = await read(`${path}/events?after=0&limit=1`);
          break;
        } catch (error) {
          if (!(error instanceof Unknown)) throw error;
          problem = error.message;
        }
      }
    } catch (error) {
      if (!(error instanceof Unknown) || error instanceof IncompleteCreateObservation) throw error;
      if (error.message === "create reconciliation found more than one exact title" || error.message === "create reconciliation found a foreign issue key") throw error;
      problem = error.message;
    }
    require(!finalRead, `${problem} after the Dispatch write window: ${title}`);
    await pause(Math.max(0, Math.min(RECONCILE_POLL_SECONDS, deadline - now())));
  }
  const missing = "create reconciliation did not receive the exact creation event";
  require(list(events) && events.length === 1 && object(events[0]), missing);
  const event = events[0];
  const { actor, payload: created } = event;
  require(event.issue_key === key && event.seq === 1 && event.type === "issue.created" && object(actor) && actor.kind === "session"
    && actor.proven === true && actor.id === session && object(created) && created.title === title && created.project === project && created.repo === repo,
    "create reconciliation could not prove the exact issue was created by this session");
  verifyEventPage(events, key, "create reconciliation", 0);
  const owned = observations.get(key) ?? [];
  durableJSON(join(work, "create-observations.json"), { issues: owned, event });
  require(scopedCleanupIssue(issue, { ...scope, key }) && issue.last_seq === 1 && issue.status === "triage" && equal(issue.labels, [])
    && owned.every(row => row.last_seq === 1 && row.status === "triage" && equal(Object.hasOwn(row, "labels") ? row.labels : [], []))
    && [undefined, "triage"].includes(eventStatusChange(events[0], "create reconciliation")), "create reconciliation could not verify an untouched staging issue");
  writeJSON(join(work, "reconciled-create.json"), { issue, event });
  rememberCleanupHistory(work, { issue, page: events, phase: "create reconciliation" });
  writeFileSync(join(runDir, "manifest.json"), json({ target, issue: key, title, branches: [], pulls: [], captured: false }), { mode: 0o600, flag: "wx" });
  return key;
}

export async function cleanupOwned(work: string, runDir: string, runner: Runner, read: NativeRead, target: StagingTarget, dispatch: readonly string[], issue: string | undefined, label: string, clean: boolean): Promise<[CleanupReceipt, CleanupHistory]> {
  const receiptPath = join(runDir, "cleanup.json");
  const manifest = readObject(join(runDir, "manifest.json"));
  const { issue: key, title } = manifest;
  require(equal(manifest.target, target) && named(key) && (issue === undefined || issue === key)
    && full(new RegExp(`${escapeRegex(target.project)}-[1-9][0-9]*`), key) && named(title) && title.startsWith(`[staging-run ${label} `),
    "cleanup manifest is not bound to the owned staging issue");
  const cleanupReceipt = (authorized: string): CleanupReceipt => {
    const receipt = readObject(receiptPath);
    const observation = isFile(authorized) ? readObject(authorized) : undefined;
    require(observation && observation.key === key && receipt.issue === key && stopped(observation.status)
      && receipt.status === observation.status && positive(receipt.last_seq) && receipt.last_seq === observation.last_seq,
      "cleanup receipt does not match its authorized stopped observation");
    return { ...receipt, issue: key, status: observation.status, last_seq: receipt.last_seq };
  };
  const hook = join(work, "recovery-hook");
  const identity = { key, title, project: target.project, repo: target.repo };
  importRunnerObservations(work, runDir, identity);
  const options = clean ? [] : ["--abort"];
  let fence = 0;
  let writeAttempts = 0;
  let refAttempts = 0;
  let checkedStop: NativeIssue | undefined;
  let minimum = 1;
  let refsOnly = false;
  for (let turn = 0; turn < CLEANUP_WRITE_ATTEMPTS + CLEANUP_REF_ATTEMPTS; turn++) {
    const journal = join(work, turn === 0 ? "stop-request.json" : `stop-retry-${turn}.json`);
    const confirmation = join(work, `cleanup-stop-observed-${turn}.json`);
    const authorized = join(work, `cleanup-stop-authorized-${turn}.json`);
    const refusal = join(work, `cleanup-refusal-${turn}.txt`);
    const request: CleanupRequest = { operation: "cleanup", work, target, dispatch, identity, fence, checked_stop: checkedStop ?? null,
      authorized, refusal, minimum, exact_fence: turn !== 0, allow_write: !refsOnly, journal, confirmation, turn, deadline: now() + STAGING_RUN_TIMEOUT };
    try {
      rmdirSync(join(runDir, ".lock"));
    } catch (error) {
      if (!errno(error, "ENOENT")) throw new Unknown("could not clear the owned staging-run lock for cleanup");
    }
    let lost: Unknown | undefined;
    try {
      await runner("cleanup", ["--recovery-hook", hook, ...options], {
        env: hookEnvironment(request), label: turn === 0 ? "cleanup" : `cleanup-retry-${turn}`, deadline: request.deadline,
      });
    } catch (error) {
      if (!(error instanceof Unknown)) throw error;
      lost = error;
    } finally {
      importRunnerObservations(work, runDir, identity);
    }
    if (!lost) return [cleanupReceipt(authorized), cleanupHistory(work)];
    if (isFile(refusal)) throw new Unknown(readFileSync(refusal, "utf8"));
    if (isFile(authorized)) {
      const authorizedIssue = readObject(authorized);
      verifyCleanupIssue(authorizedIssue, identity);
      checkedStop = authorizedIssue;
    }
    if (refsOnly) refAttempts++;
    else writeAttempts++;
    if (isFile(journal)) {
      const attempt = readObject(journal);
      require(attempt.issue === key && positive(attempt.sequence) && attempt.sequence >= minimum, "invalid cleanup stop journal");
      fence = attempt.sequence;
    }
    if (isFile(confirmation)) {
      const observed = readObject(confirmation);
      verifyCleanupIssue(observed, identity);
      minimum = Math.max(minimum, observed.last_seq);
      refsOnly = true;
    }
    const receipt = isFile(receiptPath) ? cleanupReceipt(authorized) : undefined;
    const deadline = now() + WRITE_SETTLE_SECONDS;
    let latest = await waitForCleanup(read, work, identity, fence, minimum, refsOnly || receipt !== undefined, deadline, checkedStop);
    if (pendingStop(latest.status) && fence > 0 && latest.last_seq > fence && writeAttempts < CLEANUP_WRITE_ATTEMPTS) {
      latest = await checkCleanupStopHistory(read, work, identity, fence, latest, turn + 1, deadline);
      if (stopped(latest.status)) checkedStop = latest;
    }
    refsOnly = stopped(latest.status);
    minimum = latest.last_seq;
    writeJSON(join(work, `cleanup-retry-issue-${turn + 1}.json`), latest);
    if (receipt) {
      if (!checkedStop || latest.last_seq > checkedStop.last_seq) await checkCleanupStopHistory(read, work, identity, fence, latest, turn + 1, deadline, checkedStop);
      return [receipt, cleanupHistory(work)];
    }
    if (refsOnly && refAttempts === CLEANUP_REF_ATTEMPTS)
      throw new Unknown(`cleanup exhausted ref attempts for ${key} at ${latest.status} sequence ${minimum}: ${lost.message}`);
    if (!refsOnly && writeAttempts === CLEANUP_WRITE_ATTEMPTS)
      throw new Unknown(`cleanup exhausted stop attempts for ${key}, still ${latest.status} at sequence ${minimum}: ${lost.message}`);
  }
  throw new Unknown(`cleanup exhausted retry attempts for ${key}`);
}
