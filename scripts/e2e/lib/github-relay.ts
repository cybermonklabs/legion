// Posts to a single-node rig's Envoy listener the GitHub deliveries the test repository would send
// a deployed listener for the run's own pull requests: each pull request's opening, each push to
// it (synchronize) and its close, and each check run on its head once that run completes. A
// single-node rig has no address GitHub can deliver to, and the daemon and Dispatch read these
// facts only from the listener's stream. The relay reads GitHub and writes nothing there.
// docs/lib/github-relay.md says what it posts and what it leaves to the daemon's own reads.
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
type CheckRun = { id: number; name: string; status: string; conclusion: string | null };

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
  },
});
const repo = v.repo ?? "";
const prefix = v.prefix ?? "";
if (
  !/^[^/\s]+\/[^/\s]+$/.test(repo) ||
  !prefix.startsWith("legion/") ||
  !v.listener ||
  !v["secret-file"] ||
  !v.log
)
  throw new Error(
    "usage: github-relay.ts --repo OWNER/REPO --prefix legion/<PROJECT>- --listener URL --secret-file FILE --log FILE"
  );
const secret = (await Bun.file(v["secret-file"]).text()).trim();
const intervalMs = Number(v.interval ?? "15") * 1000;
// The App installation's hourly REST budget is shared with every session that reaches GitHub
// through it, so the relay stops before it takes the last of it.
const keepCalls = Number(v["keep-calls"] ?? "5000");
const log = v.log;

async function note(line: Record<string, unknown>) {
  await appendFile(log, `${JSON.stringify({ at: new Date().toISOString(), ...line })}\n`);
}

// gh prints the response's status line and headers before the body with --include, which is how
// the relay reads the budget its own calls left.
async function gh<T>(path: string): Promise<{ body: T; remaining: number }> {
  const proc = Bun.spawn(["gh", "api", "--include", "--hostname", "github.com", path], {
    stdout: "pipe",
    stderr: "pipe",
    timeout: 60_000,
  });
  const [status, out, err] = await Promise.all([
    proc.exited,
    new Response(proc.stdout).text(),
    new Response(proc.stderr).text(),
  ]);
  if (status !== 0) throw new Error(`gh api ${path} exited ${status}: ${err.trim()}`);
  const split = out.search(/\r?\n\r?\n/);
  const head = out.slice(0, split);
  const remaining = Number(/^x-ratelimit-remaining:\s*(\d+)/im.exec(head)?.[1] ?? Number.NaN);
  return { body: JSON.parse(out.slice(split).trim()) as T, remaining };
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
// Each check run is posted when GitHub first shows it, as `created`, so the listener knows the head
// has a run still going and settles nothing before it ends, and again once it completed. A
// completed run of a head never changes, so a head whose runs are all completed is read no more.
const created = new Set<number>();
const completed = new Set<number>();
const settled = new Set<string>();

async function pass(repository: Record<string, unknown>) {
  const listed = await gh<Pull[]>(
    `repos/${repo}/pulls?state=all&sort=updated&direction=desc&per_page=50`
  );
  if (listed.remaining < keepCalls) {
    await note({ stopped: `the installation's budget is down to ${listed.remaining}` });
    process.exit(3);
  }
  for (const listedPull of listed.body) {
    if (!listedPull.head.ref.startsWith(prefix) || listedPull.head.repo?.full_name !== repo)
      continue;
    const n = listedPull.number;
    const before = seen.get(n);
    if (before?.state === "closed") continue;
    if (before && listedPull.state === "open" && before.sha === listedPull.head.sha) {
      await checks(repository, listedPull);
      continue;
    }
    // The list leaves out `merged`, which a close delivery carries, so the relay reads the pull
    // request itself for every delivery.
    const pull = (await gh<Pull>(`repos/${repo}/pulls/${n}`)).body;
    const sender = pull.user ?? { login: "" };
    const about = { number: n, head: pull.head.ref, sha: pull.head.sha };
    // GitHub sends the opening of every pull request, also of one that closed before the relay's
    // first read of it.
    if (!before)
      await deliver(
        "pull_request",
        { action: "opened", number: n, pull_request: pull, repository, sender },
        about
      );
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

async function checks(repository: Record<string, unknown>, pull: Pull) {
  if (settled.has(pull.head.sha)) return;
  const runs = (
    await gh<{ check_runs: CheckRun[] }>(
      `repos/${repo}/commits/${pull.head.sha}/check-runs?per_page=100`
    )
  ).body.check_runs;
  for (const run of runs) {
    const action = run.status === "completed" ? "completed" : "created";
    if ((action === "completed" ? completed : created).has(run.id)) continue;
    await deliver(
      "check_run",
      { action, check_run: run, repository, sender: { login: "" } },
      {
        number: pull.number,
        sha: pull.head.sha,
        check: run.name,
        action,
        conclusion: run.conclusion,
      }
    );
    created.add(run.id);
    if (action === "completed") completed.add(run.id);
  }
  if (runs.length > 0 && runs.every((run) => run.status === "completed"))
    settled.add(pull.head.sha);
}

await note({ started: { repo, prefix, listener: v.listener, intervalMs } });
const repository = (await gh<Record<string, unknown>>(`repos/${repo}`)).body;
for (;;) {
  try {
    await pass(repository);
  } catch (e) {
    await note({ error: e instanceof Error ? e.message : String(e) });
  }
  await Bun.sleep(intervalMs);
}
