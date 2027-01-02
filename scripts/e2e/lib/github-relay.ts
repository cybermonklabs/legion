import { createHmac, randomUUID } from "node:crypto";
import { appendFile, readFile } from "node:fs/promises";
import { createInterface } from "node:readline";
import { parseArgs } from "node:util";
import { type JetStreamManager, jetstreamManager } from "@nats-io/jetstream";
import { connect, credsAuthenticator } from "@nats-io/transport-node";

type Pull = {
  number: number;
  state: string;
  merged?: boolean;
  merged_at: string | null;
  head: { ref: string; sha: string; repo: { full_name: string } | null };
  base?: { repo: { full_name: string; id: number } };
  id?: number;
  user: { login: string } | null;
};
type CIObject = { id: number; status: string; conclusion: string | null };
type CheckRun = CIObject & { name: string; check_suite?: { id: number } };
type CheckSuite = CIObject & { head_sha: string; updated_at?: string; app?: { id: number } };
type WorkflowRun = CIObject & {
  head_sha: string;
  run_attempt: number;
  check_suite_id: number;
  actor?: { login: string } | null;
  event: string;
};
type CIEvent = "check_run" | "check_suite" | "workflow_run";
type EnvoyEvent = {
  event_id: string;
  source_event_id: string;
  dedupe_key?: string;
  topic: string;
  payload: string;
  source?: string;
};
type EnvoyPayload = {
  kind?: string;
  action?: string;
  repo?: string;
  number?: string;
  head_repo?: string;
  head_ref?: string;
  head_sha?: string;
  before?: string;
  pull_request_id?: string;
  pull_repository_id?: string;
  sha?: string;
};

const { values: v } = parseArgs({
  args: process.argv.slice(2),
  strict: true,
  options: {
    repo: { type: "string" },
    prefix: { type: "string" },
    listener: { type: "string" },
    "secret-file": { type: "string" },
    log: { type: "string" },
    interval: { type: "string" },
    "keep-calls": { type: "string" },
    "probe-pull": { type: "string" },
    "probe-sha": { type: "string" },
    "envoy-events": { type: "boolean" },
    "envoy-events-stdin": { type: "boolean" },
    "envoy-ci-preflight": { type: "boolean" },
    "failure-file": { type: "string" },
  },
});
const repo = v.repo ?? "";
const topicRepo = repo.toLowerCase().replaceAll(".", "_").replace("/", ".");
const prSubject = `notifications.github.${topicRepo}.pr.`;
const ciSubject = `notifications.github.${topicRepo}.ci.`;
const copiesSubject = `envoy.ci.copies.${topicRepo}.`;
const copiesStream = "ENVOY_CI_COPIES";
if (!/^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/.test(repo))
  throw new Error("--repo must name OWNER/REPO");
if (v["envoy-ci-preflight"]) {
  try {
    const evidence = await checkEnvoyCIAdmission();
    console.log(JSON.stringify({ state: "ready", ...evidence }));
  } catch (error) {
    const reason = error instanceof Error ? error.message : String(error);
    console.log(JSON.stringify({ state: "refused", repository: repo, reason }));
    console.error(reason);
    process.exit(1);
  }
  process.exit(0);
}
const prefix = v.prefix ?? "";
const probePull = v["probe-pull"] ?? "";
const probeSha = v["probe-sha"] ?? "";
const eventMode = v["envoy-events"] || v["envoy-events-stdin"];
if (
  !prefix.startsWith("legion/") ||
  !v.listener ||
  !v["secret-file"] ||
  !v.log ||
  (eventMode &&
    (probePull ||
      probeSha ||
      v.interval ||
      v["keep-calls"] ||
      (v["envoy-events"] && v["envoy-events-stdin"]))) ||
  ((probePull !== "" || probeSha !== "") &&
    (!/^[1-9]\d*$/.test(probePull) || !/^[0-9a-f]{40}$/.test(probeSha)))
)
  throw new Error(
    "usage: github-relay.ts --repo OWNER/REPO --prefix legion/<PROJECT>- --listener URL --secret-file FILE --log FILE [--envoy-events | --probe-pull NUMBER --probe-sha SHA]"
  );
const secret = (await Bun.file(v["secret-file"]).text()).trim();
const intervalMs = Number(v.interval ?? "15") * 1000;
const keepCalls = Number(v["keep-calls"] ?? "5000");
const log = v.log;

async function note(line: Record<string, unknown>) {
  await appendFile(log, `${JSON.stringify({ at: new Date().toISOString(), ...line })}\n`);
}

type GitHubResponse<T> = { body: T; remaining: number; etag: string | undefined };

async function gh<T>(path: string): Promise<GitHubResponse<T>>;
async function gh<T>(
  path: string,
  ifNoneMatch: string | undefined
): Promise<GitHubResponse<T> | undefined>;
async function gh<T>(path: string, ifNoneMatch?: string): Promise<GitHubResponse<T> | undefined> {
  const args = ["gh", "api", "--include", "--hostname", "github.com"];
  if (ifNoneMatch) args.push("-H", `If-None-Match: ${ifNoneMatch}`);
  args.push(path);
  const proc = Bun.spawn(args, {
    stdout: "pipe",
    stderr: "pipe",
    timeout: 60_000,
  });
  const [status, out, err] = await Promise.all([
    proc.exited,
    new Response(proc.stdout).text(),
    new Response(proc.stderr).text(),
  ]);
  if (ifNoneMatch && /^HTTP\/\S+ 304(?:\s|$)/.test(out)) return undefined;
  if (status !== 0) throw new Error(`gh api ${path} exited ${status}: ${err.trim()}`);
  const split = out.search(/\r?\n\r?\n/);
  const head = out.slice(0, split);
  const remaining = Number(/^x-ratelimit-remaining:\s*(\d+)/im.exec(head)?.[1] ?? Number.NaN);
  const etag = /^etag:[ \t]*([^\r\n]+)/im.exec(head)?.[1]?.trim();
  return { body: JSON.parse(out.slice(split).trim()) as T, remaining, etag };
}

async function deliver(
  event: string,
  payload: Record<string, unknown>,
  about: Record<string, unknown>,
  id: string = randomUUID()
) {
  const body = JSON.stringify(payload);
  const response = await fetch(`${v.listener}/webhook/github`, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      "X-GitHub-Event": event,
      "X-GitHub-Delivery": id,
      "X-Hub-Signature-256": `sha256=${createHmac("sha256", secret).update(body).digest("hex")}`,
    },
    body,
    signal: AbortSignal.timeout(20_000),
  });
  await note({ delivered: event, delivery: id, status: response.status, ...about });
  if (!response.ok) throw new Error(`the listener answered ${response.status} to ${event} ${id}`);
}

const seen = new Map<number, { state: string; sha: string }>();
const etags = new Map<string, string>();
const sentCI = new Map<string, string>();

function inScope(pull: Pull): boolean {
  return pull.head.ref.startsWith(prefix) && pull.head.repo?.full_name === repo;
}

async function opened(repository: Record<string, unknown>, pull: Pull) {
  await deliver(
    "pull_request",
    {
      action: "opened",
      number: pull.number,
      pull_request: pull,
      repository,
      sender: pull.user ?? { login: "" },
    },
    { number: pull.number, head: pull.head.ref, sha: pull.head.sha }
  );
}

async function pass(repository: Record<string, unknown>) {
  const listed = await gh<Pull[]>(
    `repos/${repo}/pulls?state=all&sort=updated&direction=desc&per_page=50`
  );
  if (listed.remaining < keepCalls) {
    await note({ stopped: `the installation's budget is down to ${listed.remaining}` });
    process.exit(3);
  }
  for (const listedPull of listed.body) {
    if (!inScope(listedPull)) continue;
    const n = listedPull.number;
    const before = seen.get(n);
    if (before?.state === "closed") continue;
    if (before && listedPull.state === "open" && before.sha === listedPull.head.sha) {
      await checks(repository, listedPull);
      continue;
    }
    const pull = (await gh<Pull>(`repos/${repo}/pulls/${n}`)).body;
    if (!inScope(pull)) continue;
    const sender = pull.user ?? { login: "" };
    const about = { number: n, head: pull.head.ref, sha: pull.head.sha };
    if (!before) await opened(repository, pull);
    else if (pull.state === "open")
      await deliver(
        "pull_request",
        {
          action: "synchronize",
          number: n,
          before: before.sha,
          after: pull.head.sha,
          pull_request: pull,
          repository,
          sender,
        },
        about
      );
    if (pull.state === "closed")
      await deliver(
        "pull_request",
        { action: "closed", number: n, pull_request: pull, repository, sender },
        {
          ...about,
          merged: pull.merged === true,
        }
      );
    seen.set(n, { state: pull.state, sha: pull.head.sha });
    if (pull.state === "open") await checks(repository, pull);
  }
}

async function readCI<T>(
  path: string,
  list: (body: T) => CIObject[],
  send: (body: T) => Promise<void>
) {
  const result = await gh<T & { total_count?: number }>(path, etags.get(path));
  if (!result) return;
  const count = result.body.total_count ?? list(result.body).length;
  if (count > list(result.body).length)
    throw new Error(`GitHub returned ${list(result.body).length} of ${count} objects for ${path}`);
  await send(result.body);
  if (result.etag) etags.set(path, result.etag);
  else etags.delete(path);
}

async function deliverCI(
  event: CIEvent,
  action: string,
  object: CIObject,
  repository: Record<string, unknown>,
  about: Record<string, unknown>,
  revision = action,
  attempt?: number,
  sender = { login: "" }
) {
  const key = `${event}:${object.id}:${attempt ?? ""}`;
  if (sentCI.get(key) === revision || (event === "check_run" && sentCI.get(key) === "completed"))
    return;
  await deliver(
    event,
    { action, [event]: object, repository, sender },
    { ...about, action, object_id: object.id, conclusion: object.conclusion }
  );
  sentCI.set(key, revision);
}

async function checkRuns(repository: Record<string, unknown>, pull: Pull) {
  const sha = pull.head.sha;
  const about = { number: pull.number, sha };
  const commit = `repos/${repo}/commits/${sha}`;
  await readCI<{ check_runs: CheckRun[] }>(
    `${commit}/check-runs?filter=all&per_page=100`,
    (body) => body.check_runs,
    async (body) => {
      for (const run of body.check_runs) {
        const action = run.status === "completed" ? "completed" : "created";
        await deliverCI("check_run", action, run, repository, {
          ...about,
          check: run.name,
          suite_id: run.check_suite?.id,
        });
      }
    }
  );
}

async function checks(repository: Record<string, unknown>, pull: Pull) {
  await checkRuns(repository, pull);
  const sha = pull.head.sha;
  const about = { number: pull.number, sha };
  const commit = `repos/${repo}/commits/${sha}`;
  await readCI<{ workflow_runs: WorkflowRun[] }>(
    `repos/${repo}/actions/runs?head_sha=${sha}&per_page=100`,
    (body) => body.workflow_runs,
    async (body) => {
      for (const run of body.workflow_runs) {
        if (run.head_sha !== sha) continue;
        let action = run.status;
        if (action === "queued" && run.run_attempt === 1) action = "requested";
        if (!["requested", "in_progress", "completed"].includes(action)) continue;
        await deliverCI(
          "workflow_run",
          action,
          run,
          repository,
          { ...about, suite_id: run.check_suite_id, attempt: run.run_attempt, event: run.event },
          action,
          run.run_attempt,
          run.actor ?? undefined
        );
      }
    }
  );
  await readCI<{ check_suites: CheckSuite[] }>(
    `${commit}/check-suites?per_page=100`,
    (body) => body.check_suites,
    async (body) => {
      for (const suite of body.check_suites) {
        if (suite.head_sha !== sha || suite.status !== "completed") continue;
        await deliverCI(
          "check_suite",
          "completed",
          suite,
          repository,
          { ...about, suite_id: suite.id, app_id: suite.app?.id },
          `${suite.status}:${suite.conclusion}:${suite.updated_at}`
        );
      }
    }
  );
}

const shaPattern = /^[0-9a-f]{40}$/;
const ciActions: Readonly<Record<CIEvent, readonly string[]>> = {
  check_run: ["created", "completed"],
  check_suite: ["completed"],
  workflow_run: ["requested", "in_progress", "completed"],
};

type CICopyBody = Record<string, unknown> & {
  action?: string;
  repository?: { full_name: string };
  head_sha?: string;
  body_omitted?: string;
  raw_stream?: string;
  raw_sequence?: number;
};
type CIHead = CIObject & {
  head_sha?: string;
  head_branch?: string;
  check_suite_id?: number;
  run_attempt?: number;
};
type WaitingCopy = {
  event: CIEvent;
  action: string;
  body: CICopyBody;
  head: string;
  frame: EnvoyEvent;
};
type ReadCopy = (copy: WaitingCopy) => Promise<CICopyBody>;

function eventReceiver(readCopy?: ReadCopy) {
  const pulls = new Map<number, Pull>();
  const received = new Set<string>();
  const early: WaitingCopy[] = [];

  async function forward(copy: WaitingCopy) {
    const { event, frame, action, head } = copy;
    const pull = [...pulls.values()].find((row) => row.state === "open" && row.head.sha === head);
    if (!pull) return false;
    const body = copy.body.raw_stream && readCopy ? await readCopy(copy) : copy.body;
    const object = body[event] as CIHead | undefined;
    if (
      !object ||
      !Number.isSafeInteger(object.id) ||
      object.head_sha !== head ||
      body.repository?.full_name !== repo ||
      body.action !== action
    )
      throw new Error(
        `the Envoy ${event}.${action} copy lacks the matching repository, object ID or head at ${head}`
      );
    if (event === "workflow_run") {
      for (const key of ["check_suite_id", "run_attempt"] as const) {
        if (!Number.isSafeInteger(object[key]) || (object[key] ?? 0) < 1)
          throw new Error(`the Envoy ${event}.${action} copy lacks ${event}.${key} at ${head}`);
      }
    }
    const checkKey = `${event}:${object.id}:`;
    if (event === "check_run" && sentCI.get(checkKey) === "completed") return true;
    await deliver(
      event,
      body,
      { number: pull.number, sha: head, action, object_id: object.id },
      frame.source_event_id
    );
    if (event === "check_run") sentCI.set(checkKey, action);
    return true;
  }

  return async (frame: EnvoyEvent) => {
    const key = frame.dedupe_key || frame.event_id;
    if (!key || !/^[A-Za-z0-9_-]+$/.test(frame.source_event_id) || received.has(key)) return;
    const topic = frame.topic;
    if (topic.startsWith(ciSubject) || topic.startsWith(copiesSubject)) {
      const [kind, action] = topic
        .slice(topic.startsWith(ciSubject) ? ciSubject.length : copiesSubject.length)
        .split(".");
      const event = kind as CIEvent;
      if (!kind || !action || !Object.hasOwn(ciActions, kind) || !ciActions[event].includes(action))
        return;
      const body = JSON.parse(frame.payload) as CICopyBody;
      const object = body[event] as CIHead | undefined;
      const head = object?.head_sha ?? body.head_sha;
      if (
        !head ||
        !shaPattern.test(head) ||
        (object?.head_branch && !object.head_branch.startsWith(prefix))
      )
        return;
      received.add(key);
      const copy = { event, action, head, body, frame };
      if (!(await forward(copy))) {
        early.push(copy);
        if (early.length > 512) early.shift();
      }
      return;
    }
    if (!topic.startsWith(prSubject)) return;
    const match = /^([1-9]\d*)(\.checks)?$/.exec(topic.slice(prSubject.length));
    if (!match) return;
    const number = Number(match[1]);
    const previous = pulls.get(number);
    const value = JSON.parse(frame.payload) as EnvoyPayload;
    if (match[2]) {
      if (!previous?.base || previous.state !== "open" || previous.head.sha !== value.sha) return;
      received.add(key);
      await checkRuns(previous.base.repo, previous);
      return;
    }
    const { action, head_sha: sha, head_ref: branch } = value;
    if (
      value.kind !== "pr" ||
      (action !== "opened" && action !== "synchronize" && action !== "closed") ||
      value.repo !== repo ||
      value.number !== match[1] ||
      value.head_repo !== repo ||
      !branch?.startsWith(prefix) ||
      !sha ||
      !shaPattern.test(sha)
    )
      return;
    const state = action === "closed" ? "closed" : "open";
    if (previous?.head.sha === sha && previous.state === state) return;
    received.add(key);
    const pull = (await gh<Pull>(`repos/${repo}/pulls/${number}`)).body;
    if (
      pull.number !== number ||
      !inScope(pull) ||
      !pull.base ||
      pull.base.repo.full_name !== repo ||
      pull.head.sha !== sha ||
      pull.head.ref !== branch ||
      pull.state !== state ||
      (value.pull_request_id && String(pull.id) !== value.pull_request_id) ||
      (value.pull_repository_id && String(pull.base.repo.id) !== value.pull_repository_id)
    )
      throw new Error(`GitHub pull ${repo}#${number} differs from its ${action} event at ${sha}`);
    pulls.set(number, pull);
    const change = action === "synchronize" ? { before: value.before, after: sha } : {};
    await deliver(
      "pull_request",
      {
        action,
        number,
        pull_request: pull,
        repository: pull.base.repo,
        sender: pull.user ?? { login: "" },
        ...change,
      },
      { number, sha, action },
      frame.source_event_id
    );
    if (state === "open") {
      for (const copy of early.filter((item) => item.head === sha)) await forward(copy);
    }
    for (let i = early.length - 1; i >= 0; i--) {
      if (early[i]?.head === sha) early.splice(i, 1);
    }
  };
}

async function connectEnvoy() {
  const servers = process.env.LEGION_E2E_GITHUB_EVENTS_NATS_URL;
  if (!servers || !/^(?:nats|tls|ws|wss):\/\/[^\s@,]+$/.test(servers))
    throw new Error("LEGION_E2E_GITHUB_EVENTS_NATS_URL must name the authorized Envoy hub");
  const file = process.env.LEGION_E2E_GITHUB_EVENTS_NATS_CREDS_FILE;
  return connect({
    servers,
    reconnect: false,
    name: "single-node GitHub event relay",
    ...(file ? { authenticator: credsAuthenticator(await readFile(file)) } : {}),
  });
}

async function readEnvoyCopy(
  js: JetStreamManager,
  frame: EnvoyEvent,
  body: CICopyBody,
  kind: string
) {
  if (
    frame.source !== "envoy" ||
    body.raw_stream !== copiesStream ||
    !Number.isSafeInteger(body.raw_sequence) ||
    !body.raw_sequence ||
    body.raw_sequence < 1
  )
    throw new Error(`the Envoy ${kind} reference has no valid copy stream location`);
  const raw = await js.streams.getMessage(copiesStream, { seq: body.raw_sequence });
  const copy = raw?.json<EnvoyEvent>();
  if (
    raw?.subject !== `${copiesSubject}${kind}` ||
    copy?.source !== "github" ||
    copy?.topic !== raw.subject ||
    copy.source_event_id !== frame.source_event_id
  )
    throw new Error(`the Envoy ${kind} reference did not resolve to its own CI copy`);
  return { raw, body: JSON.parse(copy.payload) as CICopyBody };
}

async function checkEnvoyCIAdmission() {
  const subscribedAt = process.env.LEGION_E2E_GITHUB_EVENTS_SUBSCRIBED_AT ?? "";
  const since = Date.parse(subscribedAt);
  if (
    !/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,3})?Z$/.test(subscribedAt) ||
    !Number.isFinite(since) ||
    since > Date.now()
  )
    throw new Error(
      "LEGION_E2E_GITHUB_EVENTS_SUBSCRIBED_AT must be the UTC time of confirmed Envoy subscription"
    );
  const nc = await connectEnvoy();
  try {
    const js = await jetstreamManager(nc, { checkAPI: false });
    const notification = await js.streams.getMessage("ENVOY_NOTIFICATIONS", {
      last_by_subj: `${ciSubject}*.*`,
    });
    const absent = `no retained Envoy CI copy for ${repo} after ${subscribedAt}`;
    if (!notification || !(notification.time.getTime() > since)) throw new Error(absent);
    const frame = notification.json<EnvoyEvent>();
    const reference = JSON.parse(frame.payload) as CICopyBody;
    if (
      frame.topic !== notification.subject ||
      !frame.topic.startsWith(ciSubject) ||
      reference.repository?.full_name !== repo
    )
      throw new Error(`the retained Envoy CI reference does not name ${repo}`);
    const { raw, body } = await readEnvoyCopy(
      js,
      frame,
      reference,
      frame.topic.slice(ciSubject.length)
    );
    if (!(raw.time.getTime() > since)) throw new Error(absent);
    if (body.body_omitted) throw new Error(`the latest Envoy CI copy for ${repo} has no body`);
    return {
      repository: repo,
      subscribed_at: subscribedAt,
      topic: notification.subject,
      notification_sequence: notification.seq,
      notification_stored_at: notification.timestamp,
      raw_sequence: raw.seq,
      raw_stored_at: raw.timestamp,
      source_event_id: frame.source_event_id,
    };
  } finally {
    await nc.close();
  }
}

async function runEnvoyEvents() {
  const announce = () => note({ started: { repo, prefix, mode: "envoy" } });
  if (v["envoy-events-stdin"]) {
    const apply = eventReceiver();
    await announce();
    for await (const line of createInterface({ input: process.stdin, crlfDelay: Infinity }))
      await apply(JSON.parse(line) as EnvoyEvent);
    return;
  }
  const nc = await connectEnvoy();
  const apply = eventReceiver(async ({ frame, body, event, action }) => {
    const js = await jetstreamManager(nc, { checkAPI: false });
    return (await readEnvoyCopy(js, frame, body, `${event}.${action}`)).body;
  });
  const { promise: failed, reject } = Promise.withResolvers<never>();
  let applying = Promise.resolve();
  for (const subject of [`${prSubject}>`, `${ciSubject}>`]) {
    nc.subscribe(subject, {
      callback(error, message) {
        if (error) {
          reject(error);
          return;
        }
        applying = applying.then(() => {
          const frame = message.json<EnvoyEvent>();
          if (frame.topic !== message.subject)
            throw new Error("the Envoy frame names another topic");
          return apply(frame);
        });
        applying.catch(reject);
      },
    });
  }
  try {
    await Promise.race([failed, nc.flush()]);
    await announce();
    await Promise.race([
      failed,
      nc.closed().then((error) => {
        throw error ?? new Error("the Envoy GitHub subscription ended");
      }),
    ]);
  } finally {
    await nc.close();
  }
}

if (eventMode) {
  try {
    await runEnvoyEvents();
  } catch (error) {
    const detail = error instanceof Error ? error.message : String(error);
    await note({ error: detail });
    if (v["failure-file"])
      await appendFile(v["failure-file"], `GitHub event relay stopped: ${detail}\n`);
    throw error;
  }
  process.exit(0);
}

await note({ started: { repo, prefix, listener: v.listener, intervalMs } });
const repository = (await gh<Record<string, unknown>>(`repos/${repo}`)).body;
if (probePull) {
  const pull = (await gh<Pull>(`repos/${repo}/pulls/${probePull}`)).body;
  if (
    String(pull.number) !== probePull ||
    pull.state !== "open" ||
    !inScope(pull) ||
    pull.head.sha !== probeSha
  )
    throw new Error(`expected open pull request ${repo}#${probePull} in ${prefix} at ${probeSha}`);
  await opened(repository, pull);
  await checks(repository, pull);
} else {
  for (;;) {
    try {
      await pass(repository);
    } catch (e) {
      await note({ error: e instanceof Error ? e.message : String(e) });
    }
    await Bun.sleep(intervalMs);
  }
}
