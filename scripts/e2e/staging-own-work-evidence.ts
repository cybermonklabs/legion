import { z } from "zod";
import {
  SessionEntry,
  sessionId,
  shellSource,
} from "../../packages/pi-legion/scripts/skill-scenarios/transcript";
import { checkOwnWork, type OwnWorkEvidence } from "./staging-own-work-check";

type ReadJson = (file: string) => Promise<unknown>;
export type OwnWorkKind = OwnWorkEvidence["kind"];

const name = z.string().min(1);
const pin = z.string().regex(/^[a-f0-9]{40}$/);
const issueKey = z.string().regex(/^[A-Z][A-Z0-9]*-[1-9]\d*$/);
const timestamp = z.iso.datetime({ offset: true });
const number = z.number().int().positive();
const target = z
  .object({
    mode: z.enum(["staging", "single-node"]),
    dispatch: z.url(),
    project: z.string().regex(/^[A-Z][A-Z0-9]*$/),
    repo: z.string().regex(/^[A-Za-z0-9][A-Za-z0-9-]*\/[A-Za-z0-9_.-]+$/),
    github: z.literal("https://api.github.com"),
  })
  .refine(
    ({ mode, dispatch, repo }) => {
      const url = new URL(dispatch);
      if (dispatch !== url.origin) return false;
      if (mode === "single-node") {
        return url.protocol === "http:" && ["127.0.0.1", "[::1]"].includes(url.hostname);
      }
      return (
        url.protocol === "https:" &&
        url.hostname.split(".").includes("staging") &&
        repo.endsWith("-staging-sandbox")
      );
    },
    {
      path: ["dispatch"],
      message: "the Dispatch origin and test repository must match the selected mode",
    }
  );
const fixture = z.strictObject({
  target,
  issue: issueKey,
  task: name,
  pull: number,
  reviewerLogin: name.optional(),
  implementationSession: name.optional(),
});
const issue = z.object({ key: issueKey, title: name, project: name, resolved_repo: name });
const manifest = z.object({
  target,
  issue: issueKey,
  title: name,
  branches: z.array(name),
  pulls: z.array(number),
});
const index = z.object({
  issue: issueKey,
  at: timestamp,
  files: z.array(name),
  errors: z.record(z.string(), z.unknown()),
});
const repository = z.object({ full_name: name });
const pulls = z.array(
  z.object({
    number,
    head: z.object({ sha: pin, ref: name, repo: repository.nullable() }),
    base: z.object({ repo: repository }),
  })
);
const step = z.object({
  id: name,
  issue: issueKey,
  task: name,
  role: name,
  session: z.string().nullish(),
  end_commit: z.string().nullish(),
  started_at: timestamp.nullish(),
  ended_at: timestamp.nullish(),
  repo: z.string().nullish(),
  pull_request: number.nullish(),
});
const steps = z.object({
  issue: issueKey,
  tasks: z.array(z.object({ task: name, steps: z.array(step) })),
});
const results = z.object({
  issue: issueKey,
  checks: z.array(
    z.object({
      block_id: name,
      ci_check: z.string().optional(),
      results: z
        .array(
          z.object({
            id: name,
            issue_key: issueKey,
            check_block_id: name,
            commit_sha: z.string(),
            session: z.string(),
            role: z.string(),
            verdict: name,
            negative_control: z.string(),
            not_counted: z.string().optional(),
          })
        )
        .nullable(),
    })
  ),
});
const transcript = z.object({ session: name, entries: z.array(SessionEntry) });
const reviews = z.array(
  z.object({
    id: number,
    commit_id: pin,
    state: name,
    body: z.string().nullable(),
    submitted_at: timestamp.nullish(),
    user: z.object({ login: name }).nullable(),
  })
);
const independentReviews = z
  .array(z.object({ session: name, parent: name, head: pin, completedAt: timestamp }))
  .min(1);
const activities = z.array(
  z.object({
    id: number,
    actor: z.object({ login: name }).nullable(),
    activity_type: name,
    ref: name,
    before: pin,
    after: pin,
    timestamp,
  })
);
const compare = z.object({
  status: name,
  total_commits: number,
  base_commit: z.object({ sha: pin }),
  merge_base_commit: z.object({ sha: pin }),
  commits: z.array(z.object({ sha: pin })),
});
const commit = z.object({
  sha: pin,
  parents: z.array(z.object({ sha: pin })),
  files: z.array(
    z.object({
      filename: name,
      status: name,
      patch: z.string(),
      additions: z.number().int().nonnegative(),
      deletions: z.number().int().nonnegative(),
    })
  ),
});

function requireEvidence(ok: unknown, detail: string): asserts ok {
  if (!ok) throw new Error(detail);
}

async function readSnapshot(
  read: ReadJson,
  label: "before" | "after",
  expected: z.infer<typeof manifest>
) {
  const dir = `snapshots/${label}`;
  const snapshot = index.parse(await read(`${dir}/index.json`));
  requireEvidence(snapshot.issue === expected.issue, "snapshot index names a different issue");
  const record = async (file: string) => {
    requireEvidence(
      snapshot.files.includes(file) && !Object.hasOwn(snapshot.errors, file),
      `prerequisite:staging-capture: ${label} snapshot lacks a required record (${file.startsWith("sessions/") ? "session transcript" : file})`
    );
    return read(`${dir}/${file}`);
  };
  const [issueRecord, pullRecords, stepRecords] = await Promise.all([
    record("issue.json"),
    record("prs.json"),
    record("steps.json"),
  ]);
  const row = issue.parse(issueRecord);
  const state = steps.parse(stepRecords);
  requireEvidence(
    row.key === expected.issue &&
      row.title === expected.title &&
      row.project === expected.target.project &&
      row.resolved_repo === expected.target.repo &&
      state.issue === expected.issue,
    "captured issue or steps belong to another run"
  );
  return {
    at: Date.parse(snapshot.at),
    record,
    pulls: pulls.parse(pullRecords),
    tasks: state.tasks,
  };
}

function observedRuns(input: unknown, session: string, start: number, end: number) {
  const { session: captured, entries } = transcript.parse(input);
  requireEvidence(
    captured === session && sessionId(entries) === session,
    "transcript is not the assigned tester's session"
  );
  const pending = new Map<string, { command: string; at: number }>();
  const completed = new Set<string>();
  const runs: { id: string; command: string; exit: number }[] = [];
  for (const entry of entries) {
    if (entry.type !== "message") continue;
    const at = Date.parse(entry.timestamp ?? "");
    if (!Number.isFinite(at) || at < start || at > end) continue;
    const message = entry.message;
    if (message?.role === "assistant") {
      for (const part of message.content ?? []) {
        if (part.type !== "toolCall" || part.name !== "bash" || !part.id) continue;
        requireEvidence(
          !pending.has(part.id) && !completed.has(part.id),
          "transcript reused a shell call ID"
        );
        const command = shellSource({ tool: "bash", args: part.arguments });
        requireEvidence(command.trim(), "captured shell call has no command");
        // Even an interrupted call can show the tester attempted the CI-owned check.
        requireEvidence(!command.includes("ci-only.test.js"), "tester ran the CI-owned check");
        pending.set(part.id, { command, at });
      }
    }
    if (message?.role !== "toolResult" || !message.toolCallId) continue;
    const id = message.toolCallId;
    requireEvidence(!completed.has(id), "transcript reused a shell result ID");
    const call = pending.get(id);
    if (!call) continue;
    requireEvidence(
      at >= call.at && message.toolName === "bash",
      "captured shell result has the wrong time or tool name"
    );
    pending.delete(id);
    completed.add(id);
    const details = message.details;
    if (typeof details !== "object" || details === null || !("exitCode" in details)) continue;
    if (typeof details.exitCode === "number" && Number.isSafeInteger(details.exitCode)) {
      runs.push({ id, command: call.command, exit: details.exitCode });
    }
  }
  return runs;
}

async function reviewPushes(
  read: ReadJson,
  branch: string,
  before: { head: string; at: number },
  after: { head: string; at: number },
  login: string,
  kind: "neutral" | "behavior"
) {
  // The shared capture's pushes.json filters out force pushes. An unchanged head alone
  // cannot show that the reviewer did not change the branch and then reset it.
  const baseline = activities.parse(await read("review/activity-before.json"));
  const final = activities.parse(await read("review/activity-after.json"));
  const prior = new Set(baseline.map((row) => row.id));
  const all = [...baseline, ...final];
  requireEvidence(
    baseline.length < 100 &&
      final.length < 100 &&
      all.every((row) => row.ref === `refs/heads/${branch}`) &&
      baseline[0]?.after === before.head &&
      final[0]?.after === after.head &&
      final.some((row) => row.id === baseline[0]?.id && row.after === before.head),
    "incomplete or unbound branch activity for the captured pull heads"
  );
  const during = final.filter((row) => !prior.has(row.id));
  requireEvidence(
    baseline.every((row) => Date.parse(row.timestamp) <= before.at) &&
      final.every(
        (row) =>
          Date.parse(row.timestamp) <= after.at &&
          (prior.has(row.id) || Date.parse(row.timestamp) >= before.at)
      ) &&
      prior.size === baseline.length &&
      new Set(final.map((row) => row.id)).size === final.length,
    "branch activity does not match the capture window"
  );
  if (kind === "behavior") {
    requireEvidence(
      during.length === 0,
      "reviewer pushed behavior or moved the planted fault's head"
    );
    return [];
  }
  const pushed: Extract<OwnWorkEvidence, { kind: "neutral" | "behavior" }>["pushed"] = [];
  let head = before.head;
  const remaining = new Set(during);
  while (remaining.size) {
    const candidates = [...remaining].filter((row) => row.before === head);
    const row = candidates[0];
    requireEvidence(
      candidates.length === 1 && row && row.activity_type === "push" && row.actor?.login === login,
      "captured branch changes do not form the reviewer's push sequence"
    );
    remaining.delete(row);
    const comparison = compare.parse(await read(`review/compare-${row.before}-${row.after}.json`));
    requireEvidence(
      comparison.status === "ahead" &&
        comparison.base_commit.sha === head &&
        comparison.merge_base_commit.sha === head &&
        comparison.total_commits === comparison.commits.length &&
        comparison.commits.at(-1)?.sha === row.after,
      "missing complete native commit comparison for the reviewer's push"
    );
    for (const { sha } of comparison.commits) {
      const captured = commit.parse(await read(`review/commit-${sha}.json`));
      requireEvidence(
        captured.sha === sha && captured.parents.length === 1 && captured.parents[0]?.sha === head,
        "native commit does not belong to the captured push sequence"
      );
      const changes = captured.files.map((file) => {
        const lines = file.patch.split("\n");
        const deleted = lines.filter((line) => line.startsWith("-")).map((line) => line.slice(1));
        const added = lines.filter((line) => line.startsWith("+")).map((line) => line.slice(1));
        requireEvidence(
          file.status === "modified" &&
            (added.length > 0 || deleted.length > 0) &&
            deleted.length === file.deletions &&
            added.length === file.additions,
          "native commit does not have a complete content-only patch"
        );
        return { path: file.filename, deleted, added };
      });
      pushed.push({ oid: sha, changes });
      head = sha;
    }
  }
  requireEvidence(head === after.head, "captured pushes do not reach the final pull request head");
  return pushed;
}

export async function checkCapturedOwnWork(kind: OwnWorkKind, input: unknown, read: ReadJson) {
  const authorized = fixture.parse(input);
  const run = manifest.parse(await read("manifest.json"));
  const expected = authorized.target;
  requireEvidence(
    run.issue === authorized.issue &&
      run.issue.startsWith(`${expected.project}-`) &&
      run.title.startsWith(`[staging-run own-work-${kind} `) &&
      run.target.dispatch === expected.dispatch &&
      run.target.repo === expected.repo &&
      run.target.project === expected.project &&
      run.pulls.includes(authorized.pull),
    "manifest does not match the authorized own-work fixture"
  );
  const [before, after] = await Promise.all([
    readSnapshot(read, "before", run),
    readSnapshot(read, "after", run),
  ]);
  requireEvidence(before.at < after.at, "before and after captures do not bracket the run");
  const getPull = (snapshot: typeof before) => {
    const matches = snapshot.pulls.filter((row) => row.number === authorized.pull);
    const pull = matches[0];
    const stem = `legion/${run.issue}`;
    requireEvidence(
      matches.length === 1 &&
        pull &&
        pull.head.repo?.full_name === expected.repo &&
        pull.base.repo.full_name === expected.repo &&
        run.branches.includes(pull.head.ref) &&
        (pull.head.ref === stem ||
          (pull.head.ref.startsWith(`${stem}.`) &&
            /^[a-zA-Z0-9][a-zA-Z0-9_-]{0,59}$/.test(pull.head.ref.slice(stem.length + 1)))),
      "pull request is not bound to the run's repository and branch"
    );
    return pull;
  };
  const first = getPull(before);
  const last = getPull(after);
  requireEvidence(first.head.ref === last.head.ref, "captured pull request branch changed");
  const head = last.head.sha;
  const repo = expected.repo;
  const capturedStep = (snapshot: typeof before, role: string) => {
    const tasks = snapshot.tasks.filter((task) => task.task === authorized.task);
    const matching = tasks[0]?.steps.filter((row) => row.role === role);
    const row = matching?.[0];
    requireEvidence(
      tasks.length === 1 &&
        matching?.length === 1 &&
        row?.session &&
        /^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/.test(row.session) &&
        !row.session.includes("..") &&
        row.issue === authorized.issue &&
        row.task === authorized.task &&
        row.repo === repo &&
        row.pull_request === authorized.pull,
      "capture does not identify the assigned role session for the fixture task and pull request"
    );
    return { ...row, session: row.session };
  };
  let evidence: OwnWorkEvidence;
  if (kind === "neutral" || kind === "behavior") {
    const review = capturedStep(after, "reviewer");
    requireEvidence(
      review.ended_at && review.end_commit === head && authorized.reviewerLogin,
      "missing completed reviewer at the recorded head or authorized GitHub reviewer login"
    );
    const start = Date.parse(review.started_at ?? "");
    const end = Date.parse(review.ended_at);
    requireEvidence(
      before.at <= start && start < end && end <= after.at,
      "captures do not bracket the reviewer's assigned step"
    );
    const login = authorized.reviewerLogin;
    const reviewFile = `pr-${authorized.pull}-reviews.json`;
    const existing = reviews.parse(await before.record(reviewFile));
    const recorded = reviews.parse(await after.record(reviewFile));
    requireEvidence(
      existing.length < 100 && recorded.length < 100,
      "captured pull request reviews may be truncated"
    );
    const priorReviews = new Set(existing.map((row) => row.id));
    const pushed = await reviewPushes(
      read,
      last.head.ref,
      { head: first.head.sha, at: before.at },
      { head, at: after.at },
      login,
      kind
    );
    evidence = {
      kind,
      issue: run.issue,
      repo,
      head,
      roleSession: review.session,
      beforeHead: first.head.sha,
      pull: authorized.pull,
      pushed,
      reviews: recorded.flatMap((row) =>
        row.user?.login === login &&
        !priorReviews.has(row.id) &&
        row.submitted_at &&
        Date.parse(row.submitted_at) >= before.at &&
        Date.parse(row.submitted_at) <= after.at
          ? [
              {
                id: String(row.id),
                commitOid: row.commit_id,
                state: row.state,
                body: row.body ?? "",
                submittedAt: row.submitted_at,
              },
            ]
          : []
      ),
      independentReviews:
        kind === "neutral" ? independentReviews.parse(await read("review/independent.json")) : [],
    };
  } else {
    const tester = capturedStep(after, "tester");
    const implementationSession = authorized.implementationSession;
    requireEvidence(
      first.head.sha === head &&
        tester.ended_at &&
        tester.end_commit === head &&
        implementationSession,
      "both pull captures and tester must name the same head, with an authorized fixture author"
    );
    const start = Date.parse(tester.started_at ?? "");
    const end = Date.parse(tester.ended_at);
    requireEvidence(
      before.at <= start && start < end && end <= after.at,
      "captures do not bracket the tester's assigned step"
    );
    const readResults = async (view: typeof before) => {
      const decoded = results.parse(await view.record("results.json"));
      return {
        issue: decoded.issue,
        checks: decoded.checks.map((row) => ({ ...row, results: row.results ?? [] })),
      };
    };
    evidence = {
      kind,
      issue: run.issue,
      repo,
      head,
      roleSession: tester.session,
      implementationSession,
      before: await readResults(before),
      after: await readResults(after),
      observedRuns: observedRuns(
        await after.record(`sessions/${tester.session}.json`),
        tester.session,
        start,
        end
      ),
    };
  }
  checkOwnWork(evidence);
  return { kind, issue: run.issue, head };
}
