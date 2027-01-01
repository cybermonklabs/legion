import { createHmac, randomUUID } from "node:crypto";
import { appendFile } from "node:fs/promises";
import { parseArgs } from "node:util";

type Pull = {
  number: number;
  state: string;
  merged?: boolean;
  merged_at: string | null;
  head: { ref: string; sha: string; repo: { full_name: string } | null };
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
  },
});
const repo = v.repo ?? "";
const prefix = v.prefix ?? "";
const probePull = v["probe-pull"] ?? "";
const probeSha = v["probe-sha"] ?? "";
if (
  !/^[^/\s]+\/[^/\s]+$/.test(repo) ||
  !prefix.startsWith("legion/") ||
  !v.listener ||
  !v["secret-file"] ||
  !v.log ||
  ((probePull !== "" || probeSha !== "") &&
    (!/^[1-9]\d*$/.test(probePull) || !/^[0-9a-f]{40}$/.test(probeSha)))
)
  throw new Error(
    "usage: github-relay.ts --repo OWNER/REPO --prefix legion/<PROJECT>- --listener URL --secret-file FILE --log FILE [--probe-pull NUMBER --probe-sha SHA]"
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
  about: Record<string, unknown>
) {
  const body = JSON.stringify(payload);
  const id = randomUUID();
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

async function checks(repository: Record<string, unknown>, pull: Pull) {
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
