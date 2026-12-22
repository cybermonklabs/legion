// Judges a single-node run of the two-merges plan from its own records: Dispatch's steps, results
// and events as the shared runner captured them, and GitHub's pull requests of the issue. The plan
// is single-node-acceptance.sh's: `left` merges by itself, `right` merges with `combine`, and
// `combine` needs both. The taken-merge run (--early-merge) adds the rules of a merge a person
// made on GitHub before its task entered its merge. docs/several-merges-judge.md says what each
// rule reads.
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { parseArgs } from "node:util";

export type Step = {
  task: string;
  role: string;
  kind?: string;
  agent?: string | null;
  session?: string | null;
  result: string;
  started_at: string;
  ended_at: string;
  pull_request: number | null;
};

export type Merge = {
  number: number;
  task: string;
  mergedAt: string;
  base: string;
  paths: string[];
};

export type Evidence = {
  issue: string;
  defaultBranch: string;
  status: string;
  doneAt: string;
  steps: Step[];
  merges: Merge[];
  checks: { check: string; stands: boolean; passedAt: string }[];
  // statuses is each status the issue's Dispatch events moved it to, in order, with its moment.
  statuses?: { status: string; at: string }[];
  // earlyMerge is the task whose own pull request a person merged before it entered its merge,
  // and linkRemovedAt the moment the person removed the link that held the issue's close; both
  // are the taken-merge run's alone.
  earlyMerge?: string;
  linkRemovedAt?: string;
};

export class Unknown extends Error {}

function at(value: string | undefined, what: string): number {
  const ms = Date.parse(value ?? "");
  if (!Number.isFinite(ms)) throw new Unknown(`${what} has no time`);
  return ms;
}

function check(ok: unknown, message: string): asserts ok {
  if (!ok) throw new Error(message);
}

// named is whether a step record's agent or session field names one: the one reading of an empty
// field that the merger rule, its instrument check and the merger control share.
const named = (value: string | null | undefined) => (value ?? "") !== "";

// takenBeforeEntry judges the merge of task, whose own pull request a person merged on GitHub
// before task entered its merge: that merge came before the task's first merge step began (else
// the run did not make its case, UNKNOWN), and every merge step of task is the record of a merge
// already made, ended passed with no agent, since the take of a merge GitHub already made starts
// no merger.
function takenBeforeEntry(e: Evidence, task: string): string {
  const own = e.merges.find((m) => m.task === task && m.base === e.defaultBranch);
  if (!own)
    throw new Unknown(
      `${task}'s own pull request never merged into ${e.defaultBranch}, so the person's early merge did not happen`
    );
  const entries = e.steps.filter((s) => s.task === task && s.kind === "merge");
  check(
    entries.length,
    `${task} never entered its merge after its pull request #${own.number} merged at ${own.mergedAt}`
  );
  const entered = new Date(
    Math.min(...entries.map((s) => at(s.started_at, `${task}'s merge step`)))
  ).toISOString();
  if (at(own.mergedAt, `#${own.number}`) >= Date.parse(entered))
    throw new Unknown(
      `#${own.number} merged at ${own.mergedAt}, after ${task} entered its merge at ${entered}, so the run did not make the merge before the entry`
    );
  const worked = entries.find((s) => named(s.agent) || named(s.session));
  check(
    !worked,
    `a merger agent ran ${task}'s merge (agent ${worked?.agent || "none"}, session ${worked?.session || "none"}, started ${worked?.started_at}), which GitHub had already made at ${own.mergedAt}: the take of a merge already made starts no merger`
  );
  const open = entries.find((s) => s.result !== "passed" || !s.ended_at);
  check(
    !open,
    `${task}'s merge step did not end passed at its take: result ${open?.result || "none"}, ended ${open?.ended_at || "never"}`
  );
  return `${task}'s own pull request #${own.number} merged at ${own.mergedAt}, before ${task} entered its merge at ${entered}, and that merge step ended passed with no merger agent`;
}

// agentsNamed is the instrument check of takenBeforeEntry: a merge step of another task, one a
// merger ran, names its agent in the same capture, so an empty agent on task's merge reads as no
// merger and not as a capture that names none.
function agentsNamed(e: Evidence, task: string): string {
  const seen = e.steps.find((s) => s.kind === "merge" && s.task !== task && named(s.agent));
  if (!seen)
    throw new Unknown(
      `no merge step of another task names its agent, so the capture cannot show that no merger ran ${task}'s merge`
    );
  return `${seen.task}'s merge step names its merger ${seen.agent}, so the capture names a merger where one ran`;
}

// verifiedAfterHolds judges the issue's first move into verifying (Dispatch's status testing) or
// done: after the last merge, and after the person's link stopped holding the issue's close, where
// the run removed one.
function verifiedAfterHolds(e: Evidence, merged: Merge[]): string {
  const entry = (e.statuses ?? []).find((s) => s.status === "testing" || s.status === "done");
  if (!entry)
    throw new Unknown("no Dispatch event shows the issue entering verifying (testing) or done");
  const verified = at(entry.at, `the issue's move to ${entry.status}`);
  const last = merged.reduce((a, m) =>
    at(m.mergedAt, `#${m.number}`) > at(a.mergedAt, `#${a.number}`) ? m : a
  );
  check(
    verified >= at(last.mergedAt, `#${last.number}`),
    `the issue went ${entry.status} at ${entry.at}, before the last merge, #${last.number} at ${last.mergedAt}`
  );
  if (e.linkRemovedAt)
    check(
      verified >= at(e.linkRemovedAt, "the link's removal"),
      `the issue went ${entry.status} at ${entry.at}, while the person's link still held its close (removed at ${e.linkRemovedAt})`
    );
  return `the issue went ${entry.status} at ${entry.at}, after the last merge${e.linkRemovedAt ? ` and after the link's removal at ${e.linkRemovedAt}` : ""}`;
}

// judge throws Unknown where a record it needs is missing, and Error naming the first rule the run
// broke; it returns the lines a passing run prints. A taken-merge run's (Evidence.earlyMerge) own
// rules come first, so a run that started a merger on that merge fails on that rule whatever else
// it went on to do.
export function judge(e: Evidence): string[] {
  if (!e.steps.length) throw new Unknown("no Dispatch step records");
  if (!e.defaultBranch) throw new Unknown("no default branch");
  const early = e.earlyMerge ? [takenBeforeEntry(e, e.earlyMerge)] : [];
  const merged = e.merges.filter((m) => m.base === e.defaultBranch);
  check(
    merged.length === 2,
    `expected two merges into ${e.defaultBranch}, one by left and one by combine; observed ${merged.length}`
  );
  const left = merged.find((m) => m.task === "left");
  const combine = merged.find((m) => m.task === "combine");
  check(
    left && combine && left.number !== combine.number,
    `the merges are not left's and combine's own: ${merged.map((m) => `#${m.number} ${m.task}`).join(", ")}`
  );
  const file = (task: string) => `runs/${e.issue}/${task}.txt`;
  check(
    left.paths.length === 1 && left.paths[0] === file("left"),
    `left's merge holds other work than ${file("left")}: ${left.paths.join(", ")}`
  );
  check(
    combine.paths.includes(file("combine")) &&
      combine.paths.includes(file("right")) &&
      !combine.paths.includes(file("left")),
    `combine's merge does not hold exactly right's and combine's work: ${combine.paths.join(", ")}`
  );
  const combineSteps = e.steps.filter((s) => s.task === "combine");
  if (!combineSteps.length) throw new Unknown("no step record of combine");
  const firstCombine = Math.min(...combineSteps.map((s) => at(s.started_at, "a step of combine")));
  check(
    at(left.mergedAt, "left's merge") < firstCombine,
    `combine started at ${new Date(firstCombine).toISOString()}, before left's merge at ${left.mergedAt} was on ${e.defaultBranch}`
  );
  if (e.earlyMerge) early.push(agentsNamed(e, e.earlyMerge));
  check(e.status === "done", `the issue is ${e.status}, not done`);
  const done = at(e.doneAt, "the issue's close");
  for (const m of merged)
    check(at(m.mergedAt, `#${m.number}`) <= done, `the issue closed before #${m.number} merged`);
  // Legion opens a retro at the close of a run that had none, so a retro may end after it.
  for (const s of e.steps.filter((step) => step.kind !== "retro"))
    check(
      at(s.ended_at, `${s.task} ${s.role}`) <= done,
      `the issue closed before ${s.task}'s ${s.role} ended`
    );
  if (!e.checks.length) throw new Unknown("the issue's Verification document holds no check");
  for (const c of e.checks) {
    check(c.stands, `check ${c.check} holds no standing pass`);
    check(
      at(c.passedAt, `check ${c.check}'s pass`) <= done,
      `the issue closed before check ${c.check} passed`
    );
  }
  if (e.earlyMerge) early.push(verifiedAfterHolds(e, merged));
  return [
    ...early,
    `left merged #${left.number} at ${left.mergedAt} holding only its own work`,
    `combine started ${new Date(firstCombine).toISOString()}, after left's merge, and merged #${combine.number} at ${combine.mergedAt} with right's work`,
    `the issue closed at ${e.doneAt}, after both merges, every step and the standing pass of ${e.checks.length} check(s)`,
  ];
}

async function gh<T>(path: string): Promise<T> {
  const proc = Bun.spawn(["gh", "api", "--hostname", "github.com", path], {
    stdout: "pipe",
    stderr: "pipe",
    timeout: 60_000,
  });
  const [status, out, err] = await Promise.all([
    proc.exited,
    new Response(proc.stdout).text(),
    new Response(proc.stderr).text(),
  ]);
  if (status !== 0) throw new Unknown(`gh api ${path} exited ${status}: ${err.trim()}`);
  return JSON.parse(out) as T;
}

type Pull = { number: number; merged_at: string | null; base: { ref: string } };

// evidence reads the runner's capture: steps.json, issue.json (its status and closed_at),
// events.json (the issue's status moves), results.json (each check's results,
// `checks[].results[]`) and prs.json, and each merged pull request's files from GitHub. A pull
// request is a task's by the step records that name it.
async function evidence(repo: string, capture: string): Promise<Evidence> {
  const read = async <T>(name: string): Promise<T> => {
    try {
      return JSON.parse(await readFile(join(capture, name), "utf8")) as T;
    } catch {
      throw new Unknown(`the capture has no readable ${name}`);
    }
  };
  const stepsRead = await read<{
    issue: string;
    tasks: { task: string; steps: Omit<Step, "task">[] }[];
  }>("steps.json");
  const issue = await read<{ status: string; closed_at: string | null }>("issue.json");
  const events =
    await read<{ type: string; created_at?: string; at?: string; payload?: unknown }[]>(
      "events.json"
    );
  // Each issue event carries the issue as the event left it; a status unlike the one before it is
  // a move, in the order the runner read the events.
  const statuses: { status: string; at: string }[] = [];
  for (const ev of events) {
    const status = (ev.payload as { status?: unknown } | null | undefined)?.status;
    if (
      !["issue.created", "issue.updated", "issue.closed"].includes(ev.type) ||
      typeof status !== "string" ||
      status === statuses.at(-1)?.status
    )
      continue;
    statuses.push({ status, at: ev.created_at ?? ev.at ?? "" });
  }
  const results = await read<{
    checks?: {
      block_id?: string;
      pass_stands?: { answer: string };
      results?: { verdict: string; created_at: string }[];
    }[];
  }>("results.json");
  const pulls = await read<Pull[]>("prs.json");
  const steps = stepsRead.tasks.flatMap((t) => t.steps.map((s) => ({ ...s, task: t.task })));
  const taskOf = new Map<number, string>();
  for (const s of steps) if (s.pull_request) taskOf.set(s.pull_request, s.task);
  const { default_branch } = await gh<{ default_branch: string }>(`repos/${repo}`);
  const merges: Merge[] = [];
  for (const pull of pulls) {
    if (!pull.merged_at) continue;
    const files = await gh<{ filename: string }[]>(
      `repos/${repo}/pulls/${pull.number}/files?per_page=100`
    );
    merges.push({
      number: pull.number,
      task: taskOf.get(pull.number) ?? "",
      mergedAt: pull.merged_at,
      base: pull.base.ref,
      paths: files.map((f) => f.filename).sort(),
    });
  }
  return {
    issue: stepsRead.issue,
    defaultBranch: default_branch,
    status: issue.status,
    doneAt: issue.closed_at ?? "",
    steps,
    merges,
    statuses,
    checks: (results.checks ?? []).map((c) => ({
      check: c.block_id ?? "",
      stands: c.pass_stands?.answer === "yes",
      passedAt: c.results?.find((r) => r.verdict === "pass")?.created_at ?? "",
    })),
  };
}

if (import.meta.main) {
  const { values: v } = parseArgs({
    args: process.argv.slice(2),
    strict: true,
    options: {
      repo: { type: "string" },
      capture: { type: "string" },
      "drop-merge": { type: "string" },
      "early-merge": { type: "string" },
      "link-removed-at": { type: "string" },
      "merger-ran": { type: "string" },
    },
  });
  try {
    if (!v.repo || !v.capture)
      throw new Unknown(
        "usage: several-merges-judge.ts --repo OWNER/REPO --capture DIR [--drop-merge TASK] [--early-merge TASK [--link-removed-at TIME] [--merger-ran TASK]]"
      );
    if ((v["link-removed-at"] || v["merger-ran"]) && !v["early-merge"])
      throw new Unknown(
        "--link-removed-at and --merger-ran judge a taken-merge run: name its --early-merge task"
      );
    const e = await evidence(v.repo, v.capture);
    if (v["drop-merge"]) e.merges = e.merges.filter((m) => m.task !== v["drop-merge"]);
    e.earlyMerge = v["early-merge"];
    e.linkRemovedAt = v["link-removed-at"];
    // The merger control: the agent and session of a merge step a merger ran put on each merge step
    // of the task, as a run that started a merger on that task's merge would record them.
    const target = v["merger-ran"];
    if (target) {
      const ran = e.steps.find((s) => s.kind === "merge" && s.task !== target && named(s.agent));
      if (!ran)
        throw new Unknown(
          `--merger-ran ${target}: no merge step of another task names a merger to put on ${target}'s merge`
        );
      e.steps = e.steps.map((s) =>
        s.task === target && s.kind === "merge"
          ? { ...s, agent: ran.agent, session: ran.session }
          : s
      );
    }
    for (const line of judge(e)) console.log(`  ${line}`);
    console.log(
      e.earlyMerge
        ? "PASS: two merges, each when its task says, and a merge GitHub already made taken with no merger"
        : "PASS: two merges, each when its task says"
    );
  } catch (error) {
    const unknown = error instanceof Unknown || error instanceof SyntaxError;
    console.log(
      `${unknown ? "UNKNOWN" : "FAIL"}: ${error instanceof Error ? error.message : String(error)}`
    );
    process.exitCode = unknown ? 2 : 1;
  }
}
