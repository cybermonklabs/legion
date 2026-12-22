// Counts the git and GitHub writes the Legion daemon made in one single-node run, from two records:
// the daemon's outbox, through an audit trigger installed in the run's own store before the run's
// issues exist, and GitHub's own records of the test repository. docs/daemon-writes.md says what
// each verdict means and how its controls are run.
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { SQL } from "bun";

// The outbox kinds whose action writes to GitHub or runs a git or jj write on the host: ghbranch's
// writes are called from these actions alone, and the close of task pull requests posts its comment
// before each close (outbox_close_comment.go). A kind a later release adds is a row of no kind
// here, which the verdict names rather than counts (otherKinds).
export const writeKinds: Record<string, "github" | "local"> = {
  issue_branch: "github",
  task_branch: "github",
  task_pull_requests_close: "github",
  task_copy_remove: "local",
};

// workspace_remove removes the issue's execution worktree at the issue's close, which the
// spec's v-outbox-keeps does not count as a daemon git write; its rows are listed, not counted.
export const exemptKinds = ["workspace_remove"];

export type AuditRow = {
  seq: number;
  op: "INSERT" | "UPDATE" | "DELETE";
  at: string;
  row: {
    id: number;
    kind: string;
    issue: string;
    payload: Record<string, unknown>;
    lease_until: string | null;
  };
};

export type GitHubWrite = {
  id: string;
  kind: string;
  at: string;
  actor: string;
  ref?: string;
  pr?: number;
  sha?: string;
};

export type Step = {
  task: string;
  role: string;
  session: string;
  end_commit: string;
  pull_request: number | null;
};

// A review the daemon posted on GitHub itself, from its review route (submitted_reviews): the
// one daemon write no outbox row makes.
export type SubmittedReview = {
  issue: string;
  number: number;
  reviewId: number | null;
  attemptedAt: string;
};

export type Input = {
  repo: string;
  issues: string[];
  since: string;
  until: string;
  audit: AuditRow[];
  reviews: SubmittedReview[];
  github: GitHubWrite[];
  githubError?: string;
  steps: Step[];
  branches: TaskBranchRow[];
};

// A task's branch as the daemon's store names it (plan_tasks.branch): legion/<issue>.<slug>, a
// later give's legion/<issue>.<slug>.<give>, or the issue's own branch, where a slug can differ
// from the task's id.
export type TaskBranchRow = {
  issue: string;
  generation: number;
  task: string;
  branch: string;
};

type Row = {
  id: number;
  kind: string;
  issue: string;
  payload: Record<string, unknown>;
  insertedAt: string;
  finishedAt?: string;
  ran: boolean;
};

export type DaemonWrite = {
  row: number;
  kind: string;
  issue: string;
  queuedAt: string;
  finishedAt: string;
  payload: Record<string, unknown>;
  github: GitHubWrite[];
};

export type Verdict = {
  verdict: "COUNT" | "ZERO" | "UNKNOWN";
  count: number;
  why: string[];
  observedOps: number;
  daemonWrites: DaemonWrite[];
  unconfirmed: DaemonWrite[];
  unfinished: { row: number; kind: string; issue: string; queuedAt: string }[];
  exempt: DaemonWrite[];
  agentWrites: (GitHubWrite & { by: string })[];
  unattributed: GitHubWrite[];
  otherKinds: string[];
};

// GitHub stamps its records to the second and the store stamps the outbox to the microsecond on the
// box's clock, so a row and the write it made are matched within this many milliseconds either side
// of the row's run.
const slackMs = 10_000;

function ms(value: string): number {
  const at = Date.parse(value);
  if (!Number.isFinite(at)) throw new Error(`not a time: ${value}`);
  return at;
}

function branchOf(issue: string, task?: string): string {
  return task ? `legion/${issue}.${task}` : `legion/${issue}`;
}

function isPush(write: GitHubWrite): boolean {
  return ["branch_creation", "push", "force_push"].includes(write.kind);
}

// taskBranchOf is the branch a task_branch row acts on: the task's branch the store names for its
// issue, generation and task, where an empty one is the issue's own branch, as the store reads ''
// (record.PlanTask.BranchOf); else, for a store that names none, legion/<issue>.<task>.
function taskBranchOf(row: Row, branches: TaskBranchRow[]): string {
  const task = typeof row.payload.task === "string" ? row.payload.task : "";
  const generation = Number(row.payload.generation);
  const named = branches.find(
    (b) => b.issue === row.issue && b.task === task && b.generation === generation
  );
  if (named === undefined) return branchOf(row.issue, task);
  return named.branch || branchOf(row.issue);
}

// Whether a GitHub write is the effect of an outbox row of a GitHub write kind: a write to the
// branch or pull request the row's action makes (issueBranch, taskBranch with its join and its
// pull request, and the close of task pull requests with the comment it posts first).
function madeBy(
  row: Row,
  write: GitHubWrite,
  prsOfIssue: Map<number, string>,
  branches: TaskBranchRow[]
): boolean {
  switch (row.kind) {
    case "issue_branch":
      return isPush(write) && write.ref === branchOf(row.issue);
    case "task_branch": {
      const branch = taskBranchOf(row, branches);
      if (isPush(write)) return write.ref === branch || write.ref === `${branch}.join`;
      return write.kind === "pr_open" && write.ref === branch;
    }
    case "task_pull_requests_close":
      return (
        (write.kind === "pr_close" || write.kind === "comment") &&
        prsOfIssue.get(write.pr ?? 0) === row.issue
      );
    default:
      return false;
  }
}

function issueOfRef(ref: string | undefined, issues: string[]): string | undefined {
  return issues.find((issue) => ref === branchOf(issue) || ref?.startsWith(`${branchOf(issue)}.`));
}

// judge reads the rows the daemon queued for the issues in [since, until], and the GitHub writes on
// their branches in the same window. A row queued before since is outside the window whatever it
// did after, and any audit entry in the window is the daemon seen at work.
export function judge(input: Input): Verdict {
  const why: string[] = [];
  const from = ms(input.since);
  const to = ms(input.until);
  const rows = new Map<number, Row>();
  let observedOps = 0;
  for (const entry of input.audit) {
    if (!input.issues.includes(entry.row.issue)) continue;
    const at = ms(entry.at);
    if (at < from || at > to) continue;
    observedOps += 1;
    if (entry.op === "INSERT")
      rows.set(entry.row.id, {
        id: entry.row.id,
        kind: entry.row.kind,
        issue: entry.row.issue,
        payload: entry.row.payload ?? {},
        insertedAt: entry.at,
        ran: false,
      });
    const row = rows.get(entry.row.id);
    if (row && entry.op === "DELETE") {
      row.finishedAt = entry.at;
      // The runner deletes a row it leased once its action is done (finishLease); a row deleted
      // with no lease was dropped unrun.
      row.ran = entry.row.lease_until !== null;
    }
  }
  const verdict: Verdict = {
    verdict: "UNKNOWN",
    count: 0,
    why,
    observedOps,
    daemonWrites: [],
    unconfirmed: [],
    unfinished: [],
    exempt: [],
    agentWrites: [],
    unattributed: [],
    otherKinds: [],
  };
  if (observedOps === 0)
    why.push(
      `the outbox audit holds no write of a row of ${input.issues.join(", ")} in the window: the counter did not see the daemon work on them`
    );
  if (input.githubError) why.push(`GitHub's records were not read: ${input.githubError}`);
  if (why.length) return verdict;

  const github = input.github.filter((write) => ms(write.at) >= from && ms(write.at) <= to);
  const prsOfIssue = new Map<number, string>();
  for (const write of github) {
    const issue = issueOfRef(write.ref, input.issues);
    if (write.kind === "pr_open" && write.pr && issue) prsOfIssue.set(write.pr, issue);
  }
  const unclaimed = new Set(github);
  const kinds = new Set<string>();
  for (const row of [...rows.values()].sort((a, b) => a.id - b.id)) {
    kinds.add(row.kind);
    if (exemptKinds.includes(row.kind) && row.ran && row.finishedAt) {
      verdict.exempt.push({
        row: row.id,
        kind: row.kind,
        issue: row.issue,
        queuedAt: row.insertedAt,
        finishedAt: row.finishedAt,
        payload: row.payload,
        github: [],
      });
      continue;
    }
    const side = writeKinds[row.kind];
    if (!side) continue;
    if (!row.finishedAt) {
      verdict.unfinished.push({
        row: row.id,
        kind: row.kind,
        issue: row.issue,
        queuedAt: row.insertedAt,
      });
      continue;
    }
    if (!row.ran) continue;
    const from = ms(row.insertedAt) - slackMs;
    const to = ms(row.finishedAt) + slackMs;
    const made = [...unclaimed].filter(
      (write) =>
        ms(write.at) >= from && ms(write.at) <= to && madeBy(row, write, prsOfIssue, input.branches)
    );
    for (const write of made) unclaimed.delete(write);
    const record: DaemonWrite = {
      row: row.id,
      kind: row.kind,
      issue: row.issue,
      queuedAt: row.insertedAt,
      finishedAt: row.finishedAt,
      payload: row.payload,
      github: made,
    };
    if (side === "local") {
      verdict.daemonWrites.push(record);
      verdict.count += 1;
    } else if (made.length) {
      verdict.daemonWrites.push(record);
      verdict.count += made.length;
    } else verdict.unconfirmed.push(record);
  }
  for (const review of input.reviews) {
    if (!input.issues.includes(review.issue)) continue;
    if (ms(review.attemptedAt) < from || ms(review.attemptedAt) > to) continue;
    const made = [...unclaimed].filter(
      (write) =>
        write.kind === "review" &&
        review.reviewId !== null &&
        write.id === `review:${review.reviewId}`
    );
    for (const write of made) unclaimed.delete(write);
    const record: DaemonWrite = {
      row: review.reviewId ?? 0,
      kind: "review_submit",
      issue: review.issue,
      queuedAt: review.attemptedAt,
      finishedAt: review.attemptedAt,
      payload: { pullRequest: review.number },
      github: made,
    };
    if (made.length) {
      verdict.daemonWrites.push(record);
      verdict.count += made.length;
    } else verdict.unconfirmed.push(record);
  }
  const known = new Set([...Object.keys(writeKinds), ...exemptKinds, ...knownReadKinds]);
  verdict.otherKinds = [...kinds].filter((kind) => !known.has(kind)).sort();
  // A step's commit identifies a push of the agent's own work; a step's pull request names only
  // the subject of a write, not who made it, so an opening, close, review or comment no outbox row
  // made stays unattributed.
  for (const write of unclaimed) {
    const step = input.steps.find((s) => write.sha && s.end_commit === write.sha && isPush(write));
    if (step) verdict.agentWrites.push({ ...write, by: `${step.role} of task ${step.task}` });
    else verdict.unattributed.push(write);
  }
  if (verdict.count > 0) verdict.verdict = "COUNT";
  else {
    if (verdict.unfinished.length)
      why.push(`${verdict.unfinished.length} write row(s) had not finished when the run was read`);
    if (verdict.unconfirmed.length)
      why.push(
        `${verdict.unconfirmed.length} write row(s) ran and GitHub shows no write they made: the GitHub read may miss the run's repository or branches`
      );
    if (verdict.unattributed.length)
      why.push(
        `${verdict.unattributed.length} GitHub write(s) on the run's branches match no outbox row and no agent's step`
      );
    if (verdict.otherKinds.length)
      why.push(`outbox kinds this counter does not classify: ${verdict.otherKinds.join(", ")}`);
    verdict.verdict = why.length ? "UNKNOWN" : "ZERO";
  }
  return verdict;
}

// The outbox kinds on main whose action writes neither to GitHub nor to a working copy: a row of
// one of these is the daemon at work and no write. A supervise start provisions the clone and the
// issue's execution worktree on the tmux runtime, which v-outbox-keeps does not count either. A
// kind in neither list stops a ZERO verdict.
export const knownReadKinds = [
  "agent_message",
  "attestation_record",
  "cap_prompt",
  "check_bound",
  "check_look",
  "check_wake",
  "claim_release",
  "close_read",
  "close_wait_publish",
  "conflict_confirm",
  "controller_notice",
  "core_outage",
  "core_point",
  "design_changes",
  "design_gates_publish",
  "dispatch_message",
  "dispatch_status",
  "forward_merge_read",
  "gate_seed",
  "gated_steps_publish",
  "gateway_class",
  "hook_prompt",
  "issue_bundle",
  "issue_release",
  "issue_suspend",
  "linger_close",
  "merge_forward",
  "merge_queue_read",
  "merge_queue_removal",
  "merge_read",
  "notice",
  "pending_basis_seed",
  "phase_ended",
  "plan_record",
  "project_controller_publish",
  "pull_request_branch_read",
  "pull_request_link_read",
  "reparent_seed",
  "retro_bound",
  "role_holders_publish",
  "role_message",
  "state_admission",
  "state_boot",
  "state_change",
  "step_record",
  "supervise",
  "update_ask",
  "wait_due",
];

const auditTable = "single_node_outbox_audit";

async function store(dsnFile: string): Promise<SQL> {
  const dsn = (await readFile(dsnFile, "utf8")).trim();
  if (!dsn) throw new Error(`${dsnFile} names no store`);
  return new SQL(dsn);
}

// install adds the audit table and the trigger that copies every insert, update and delete of an
// outbox row into it, with the time of the write. The runner deletes a row once its action is done,
// so the table alone keeps a record of what ran.
async function install(dsnFile: string) {
  const db = await store(dsnFile);
  try {
    await db.unsafe(`
      create table if not exists ${auditTable} (
        seq bigserial primary key,
        op text not null,
        at timestamptz not null default clock_timestamp(),
        row jsonb not null);
      create or replace function ${auditTable}() returns trigger language plpgsql as $$
      begin
        if tg_op = 'DELETE' then
          insert into ${auditTable} (op, row) values (tg_op, to_jsonb(old));
          return old;
        end if;
        insert into ${auditTable} (op, row) values (tg_op, to_jsonb(new));
        return new;
      end $$;
      drop trigger if exists ${auditTable} on outbox;
      create trigger ${auditTable} after insert or update or delete on outbox
        for each row execute function ${auditTable}();`);
  } finally {
    await db.close();
  }
}

async function readAudit(dsnFile: string, issues: string[]): Promise<AuditRow[]> {
  const db = await store(dsnFile);
  try {
    const rows = await db`
      select seq, op, to_char(at at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') as at, row
      from ${db(auditTable)} where row->>'issue' in ${db(issues)} order by seq`;
    return rows.map(
      (r: { seq: string | number; op: AuditRow["op"]; at: string; row: unknown }) => ({
        seq: Number(r.seq),
        op: r.op,
        at: r.at,
        row: (typeof r.row === "string" ? JSON.parse(r.row) : r.row) as AuditRow["row"],
      })
    );
  } finally {
    await db.close();
  }
}

// readReviews reads the reviews the daemon's review route posted for the issues. A store with no
// submitted_reviews table is a build with no such route, and answers none; any other failure stops
// the count.
async function readReviews(dsnFile: string, issues: string[]): Promise<SubmittedReview[]> {
  const db = await store(dsnFile);
  try {
    const [{ present }] = await db`select to_regclass('submitted_reviews') is not null as present`;
    if (!present) return [];
    const rows = await db`
      select issue, number, review_id,
        to_char(coalesce(attempted_at, recorded_at) at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') as at
      from submitted_reviews where issue in ${db(issues)} order by recorded_at`;
    return rows.map(
      (r: { issue: string; number: number; review_id: string | number | null; at: string }) => ({
        issue: r.issue,
        number: r.number,
        reviewId: r.review_id === null ? null : Number(r.review_id),
        attemptedAt: r.at,
      })
    );
  } finally {
    await db.close();
  }
}

// readBranches reads each task's branch of the issues as the store names it (plan_tasks.branch).
// A store with no such column is a build that names a task's branch by its id alone.
async function readBranches(dsnFile: string, issues: string[]): Promise<TaskBranchRow[]> {
  const db = await store(dsnFile);
  try {
    const [{ present }] = await db`
      select exists (select 1 from information_schema.columns
        where table_name = 'plan_tasks' and column_name = 'branch') as present`;
    if (!present) return [];
    const rows = await db`
      select issue, generation, task, branch from plan_tasks where issue in ${db(issues)}`;
    return rows.map(
      (r: { issue: string; generation: string | number; task: string; branch: string }) => ({
        issue: r.issue,
        generation: Number(r.generation),
        task: r.task,
        branch: r.branch,
      })
    );
  } finally {
    await db.close();
  }
}

export type GitHubPage<T> = { body: T; next: string };
export type Pager = <T>(path: string) => Promise<GitHubPage<T>>;

// nextPage is the path of the page after PATH, from its Link header LINK, or "" on the last: PATH's
// own path with the query the next link carries. GitHub's next link can name a repository by its
// id (repositories/<id>/pulls), a route that answers 404 to a token the owner/name route takes.
export function nextPage(path: string, link: string): string {
  const next = /<([^>]+)>;\s*rel="next"/.exec(link)?.[1];
  return next ? `${path.split("?")[0]}${new URL(next).search}` : "";
}

// ghPage answers PATH's body and, from the Link header gh's --include prints, the path of the next
// page, or "" on the last.
export async function ghPage<T>(path: string): Promise<GitHubPage<T>> {
  const proc = Bun.spawn(["gh", "api", "--include", "--hostname", "github.com", path], {
    stdout: "pipe",
    stderr: "pipe",
    timeout: 60_000,
  });
  const [status, stdout, stderr] = await Promise.all([
    proc.exited,
    new Response(proc.stdout).text(),
    new Response(proc.stderr).text(),
  ]);
  if (status !== 0) throw new Error(`gh api ${path} exited ${status}: ${stderr.trim()}`);
  const split = stdout.search(/\r?\n\r?\n/);
  const link = /^link:\s*(.*)$/im.exec(stdout.slice(0, split))?.[1] ?? "";
  return { body: JSON.parse(stdout.slice(split).trim()) as T, next: nextPage(path, link) };
}

// readPages reads PATH and each next page its Link header names, until the last page or until
// stop says a page reaches past what the caller needs, and throws past 100 pages: a read cut
// short throws, so it never reads as the whole.
export async function readPages<T>(
  page: Pager,
  path: string,
  stop: (rows: T[]) => boolean = () => false
): Promise<T[]> {
  const rows: T[] = [];
  for (let read = 0; ; read++) {
    if (read === 100) throw new Error(`${path} runs past 100 pages`);
    const answer = await page<T[]>(path);
    if (!Array.isArray(answer.body)) throw new Error(`${path} answered no list`);
    rows.push(...answer.body);
    if (!answer.next || stop(answer.body)) return rows;
    path = answer.next;
  }
}

type Activity = {
  id: number;
  ref: string;
  after: string;
  timestamp: string;
  activity_type: string;
  actor: { login: string } | null;
};
type Pull = {
  number: number;
  created_at: string;
  user: { login: string } | null;
  head: { ref: string; sha: string };
};
type IssueEvent = {
  id: number;
  event: string;
  created_at: string;
  actor: { login: string } | null;
  commit_id: string | null;
};
type Review = {
  id: number;
  submitted_at: string;
  user: { login: string } | null;
  commit_id: string;
};
type Comment = { id: number; created_at: string; user: { login: string } | null };

// readGitHub reads every write GitHub records on the run's branches in [since, until]: the
// repository's activity on each branch of the issues (creations, pushes, force pushes, deletions),
// and of each pull request whose head is one of them its opening, its closes, reopens, merges and
// head deletions, its reviews and its comments. Every list is read page by page through the cursor
// of each page's Link header (readPages). The activity, newest first, stops at a page that ends
// before since; the pull requests are read whole, since one created before since can take a close,
// a merge, a review or a comment inside the window.
export async function readGitHub(
  repo: string,
  issues: string[],
  since: string,
  until: string,
  raw: Record<string, unknown>,
  page: Pager = ghPage
): Promise<GitHubWrite[]> {
  const from = ms(since);
  const to = ms(until);
  const inWindow = (at: string) => ms(at) >= from && ms(at) <= to;
  const writes: GitHubWrite[] = [];
  const activity = await readPages<Activity>(
    page,
    `repos/${repo}/activity?direction=desc&per_page=100`,
    (rows) => rows.some((row) => ms(row.timestamp) < from)
  );
  raw.activity = activity;
  for (const row of activity) {
    const ref = row.ref.replace(/^refs\/heads\//, "");
    if (!issueOfRef(ref, issues) || !inWindow(row.timestamp)) continue;
    writes.push({
      id: `activity:${row.id}`,
      kind: row.activity_type,
      at: row.timestamp,
      actor: row.actor?.login ?? "",
      ref,
      sha: row.after,
    });
  }
  const pulls = (
    await readPages<Pull>(
      page,
      `repos/${repo}/pulls?state=all&sort=created&direction=desc&per_page=100`
    )
  ).filter((pull) => issueOfRef(pull.head.ref, issues));
  raw.pulls = pulls;
  for (const pull of pulls) {
    const n = pull.number;
    if (inWindow(pull.created_at))
      writes.push({
        id: `pull:${n}`,
        kind: "pr_open",
        at: pull.created_at,
        actor: pull.user?.login ?? "",
        ref: pull.head.ref,
        pr: n,
      });
    const events = await readPages<IssueEvent>(
      page,
      `repos/${repo}/issues/${n}/events?per_page=100`
    );
    const reviews = await readPages<Review>(page, `repos/${repo}/pulls/${n}/reviews?per_page=100`);
    const comments = await readPages<Comment>(
      page,
      `repos/${repo}/issues/${n}/comments?per_page=100`
    );
    raw[`pull-${n}`] = { events, reviews, comments };
    const kindOf: Record<string, string> = {
      closed: "pr_close",
      reopened: "pr_reopen",
      merged: "pr_merged",
      head_ref_deleted: "pr_head_deleted",
    };
    for (const event of events) {
      const kind = kindOf[event.event];
      if (!kind || !inWindow(event.created_at)) continue;
      writes.push({
        id: `event:${event.id}`,
        kind,
        at: event.created_at,
        actor: event.actor?.login ?? "",
        ref: pull.head.ref,
        pr: n,
        sha: event.commit_id ?? undefined,
      });
    }
    for (const review of reviews) {
      if (!review.submitted_at || !inWindow(review.submitted_at)) continue;
      writes.push({
        id: `review:${review.id}`,
        kind: "review",
        at: review.submitted_at,
        actor: review.user?.login ?? "",
        ref: pull.head.ref,
        pr: n,
      });
    }
    for (const comment of comments) {
      if (!inWindow(comment.created_at)) continue;
      writes.push({
        id: `comment:${comment.id}`,
        kind: "comment",
        at: comment.created_at,
        actor: comment.user?.login ?? "",
        ref: pull.head.ref,
        pr: n,
      });
    }
  }
  return writes.sort((a, b) => ms(a.at) - ms(b.at));
}

async function readSteps(file: string | undefined): Promise<Step[]> {
  if (!file) return [];
  const read = JSON.parse(await readFile(file, "utf8")) as {
    tasks?: { task: string; steps?: Omit<Step, "task">[] }[];
  };
  return (read.tasks ?? []).flatMap((task) =>
    (task.steps ?? []).map((step) => ({ ...step, task: task.task }))
  );
}

export function report(v: Verdict): string {
  const lines = [`daemon writes: ${v.verdict} ${v.count}`];
  for (const reason of v.why) lines.push(`  why: ${reason}`);
  lines.push(`  outbox entries of the run's issues seen in the window: ${v.observedOps}`);
  for (const write of v.daemonWrites) {
    const made = write.github.length
      ? write.github.map((g) => `${g.kind} ${g.pr ? `#${g.pr}` : g.ref} at ${g.at}`).join("; ")
      : "a local git write";
    lines.push(
      `  daemon: row ${write.row} ${write.kind} of ${write.issue}, queued ${write.queuedAt}, finished ${write.finishedAt}: ${made}`
    );
  }
  for (const write of v.unconfirmed)
    lines.push(
      `  ran with no GitHub write seen: row ${write.row} ${write.kind} of ${write.issue} ${JSON.stringify(write.payload)}`
    );
  for (const row of v.unfinished)
    lines.push(`  unfinished: row ${row.row} ${row.kind} of ${row.issue}, queued ${row.queuedAt}`);
  for (const row of v.exempt)
    lines.push(
      `  not counted (the issue's execution worktree): row ${row.row} ${row.kind} of ${row.issue}, finished ${row.finishedAt}`
    );
  for (const write of v.agentWrites)
    lines.push(
      `  agent: ${write.kind} ${write.pr ? `#${write.pr}` : write.ref} at ${write.at} by ${write.actor} (${write.by})`
    );
  for (const write of v.unattributed)
    lines.push(
      `  unattributed: ${write.kind} ${write.pr ? `#${write.pr}` : write.ref} at ${write.at} by ${write.actor}`
    );
  return lines.join("\n");
}

async function main() {
  const [action, ...args] = process.argv.slice(2);
  const { values: v } = parseArgs({
    args,
    strict: true,
    options: {
      "dsn-file": { type: "string" },
      repo: { type: "string" },
      issue: { type: "string", multiple: true },
      since: { type: "string" },
      until: { type: "string" },
      "steps-file": { type: "string" },
      out: { type: "string" },
    },
  });
  if (!v["dsn-file"]) throw new Error("--dsn-file is required");
  if (action === "install") {
    await install(v["dsn-file"]);
    console.log(`installed ${auditTable} on the store's outbox`);
    return;
  }
  if (action !== "count")
    throw new Error("usage: daemon-writes.ts install|count --dsn-file FILE …");
  const issues = v.issue ?? [];
  if (!v.repo || !issues.length || !v.since || !v.out)
    throw new Error("count needs --repo, --issue, --since and --out");
  const until = v.until ?? new Date().toISOString();
  const raw: Record<string, unknown> = {};
  let github: GitHubWrite[] = [];
  let githubError: string | undefined;
  try {
    github = await readGitHub(v.repo, issues, v.since, until, raw);
  } catch (e) {
    githubError = e instanceof Error ? e.message : String(e);
  }
  const input: Input = {
    repo: v.repo,
    issues,
    since: v.since,
    until,
    audit: await readAudit(v["dsn-file"], issues),
    reviews: await readReviews(v["dsn-file"], issues),
    github,
    githubError,
    steps: await readSteps(v["steps-file"]),
    branches: await readBranches(v["dsn-file"], issues),
  };
  const verdict = judge(input);
  await mkdir(v.out, { recursive: true, mode: 0o700 });
  await writeFile(join(v.out, "input.json"), `${JSON.stringify(input, null, 2)}\n`);
  await writeFile(join(v.out, "github-raw.json"), `${JSON.stringify(raw, null, 2)}\n`);
  await writeFile(join(v.out, "verdict.json"), `${JSON.stringify(verdict, null, 2)}\n`);
  console.log(report(verdict));
}

if (import.meta.main) {
  try {
    await main();
  } catch (e) {
    console.error(`daemon-writes: ${e instanceof Error ? e.message : String(e)}`);
    process.exitCode = 2;
  }
}
