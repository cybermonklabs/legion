// Judges a single-node run of the two-merges plan from its own records: Dispatch's steps, results
// and issue as the shared runner captured them, and GitHub's pull requests of the issue. The plan
// is single-node-acceptance.sh's: `left` merges by itself, `right` merges with `combine`, and
// `combine` needs both. docs/several-merges-judge.md says what each rule reads.
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { ghPage, readPages } from "./daemon-writes";
import { clock, Unknown } from "./lib/dispatch-time";

export { Unknown };

export type Step = {
  task: string;
  role: string;
  kind?: string;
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
  mergeCommit: string;
  head: string;
};

// A check of the issue's Verification document: whether its pass stands, and the time of the
// result its standing pass names (pass_stands.results), unset where the record lacks that result.
export type Check = { check: string; stands: boolean; passedAt: string | undefined };

export type Evidence = {
  issue: string;
  defaultBranch: string;
  status: string;
  doneAt: string;
  steps: Step[];
  merges: Merge[];
  // Whether a merged head holds a merge commit, keyed `<merge commit>..<head>`: GitHub's compare of
  // each default-branch merge with each other's head. A pair not read has no key.
  ancestry: Record<string, boolean>;
  // The merge commits GitHub records as merges onto the default branch (its pr_merge activity), or
  // undefined where that record was not read.
  mergedOnDefault: string[] | undefined;
  checks: Check[];
};

// The tasks of the plan and the roles each must pass: every task has an implementer and a
// reviewer.
const required = ["left", "right", "combine"].flatMap((task) =>
  ["implementer", "reviewer"].map((role) => ({ task, role }))
);

// The capture's files the judge reads, beside the inventory they are read from.
const judged = ["inventory.json", "issue.json", "steps.json", "results.json", "prs.json"];

// requireWholeCapture throws Unknown when the capture's index (index.json) is missing, or names an
// error for the run's inventory or for a file the judge reads: a file read from a part of the run's
// pull requests reads like the whole.
export function requireWholeCapture(index: { errors?: Record<string, string> } | undefined) {
  if (!index) throw new Unknown("the capture has no readable index.json");
  const gaps = judged.filter((name) => index.errors?.[name] !== undefined);
  if (gaps.length)
    throw new Unknown(
      `the capture did not read ${gaps.map((name) => `${name} (${index.errors?.[name]})`).join(", ")}`
    );
}

function check(ok: unknown, message: string): asserts ok {
  if (!ok) throw new Error(message);
}

const sameFiles = (a: string[], b: string[]) =>
  a.length === b.length && [...a].sort().every((path, i) => path === [...b].sort()[i]);

// judge throws Unknown where a record it needs is missing, and Error naming the first rule the run
// broke; it returns the lines a passing run prints.
export function judge(e: Evidence): string[] {
  if (!e.steps.length) throw new Unknown("no Dispatch step records");
  if (!e.defaultBranch) throw new Unknown("no default branch");
  const onDefault = e.merges.filter((m) => m.base === e.defaultBranch);
  if (e.mergedOnDefault === undefined)
    throw new Unknown(`GitHub's record of the merges onto ${e.defaultBranch} was not read`);
  const recorded = new Set(e.mergedOnDefault);
  // GitHub closes a pull request as merged when another merge brings its merge commit onto the
  // default branch: the daemon joins right's head into combine's branch, so combine's merge carries
  // that join, and right's pull request reads as merged at that time. GitHub's record of the merges
  // onto the default branch names only the merges made there. A pull request whose merge commit it
  // does not name, and which a merge it names holds in its head, is carried by that merge when it
  // reads as merged at or after it, and is a merge of its own, landed earlier by a queue or a push,
  // when it reads as merged before. One that no recorded merge holds is UNKNOWN.
  const merged = onDefault.filter((m) => recorded.has(m.mergeCommit));
  const holder = (m: Merge) =>
    onDefault.find(
      (n) =>
        n.number !== m.number &&
        recorded.has(n.mergeCommit) &&
        e.ancestry[`${m.mergeCommit}..${n.head}`] === true
    );
  const carried: Merge[] = [];
  for (const m of onDefault.filter((pull) => !recorded.has(pull.mergeCommit))) {
    const n = holder(m);
    if (n === undefined)
      throw new Unknown(
        `#${m.number} of ${m.task} reads as merged into ${e.defaultBranch}, but GitHub's record of the merges there does not name its merge commit and no recorded merge's head holds it`
      );
    if (clock(m.mergedAt, `#${m.number}'s merge`) >= clock(n.mergedAt, `#${n.number}'s merge`))
      carried.push(m);
    else merged.push(m);
  }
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
    sameFiles(left.paths, [file("left")]),
    `left's merge holds other work than ${file("left")}: ${left.paths.join(", ")}`
  );
  check(
    sameFiles(combine.paths, [file("right"), file("combine")]),
    `combine's merge does not hold exactly right's and combine's work: ${combine.paths.join(", ")}`
  );
  const holds = e.ancestry[`${left.mergeCommit}..${combine.head}`];
  if (holds === undefined)
    throw new Unknown("whether combine's merged head holds left's merge was not read");
  check(
    holds,
    `combine's merged head #${combine.number} does not hold left's merge #${left.number}`
  );
  for (const { task, role } of required)
    check(
      e.steps.some((s) => s.task === task && s.role === role && s.result === "passed"),
      `task ${task} holds no passed ${role} step`
    );
  const combineSteps = e.steps.filter((s) => s.task === "combine");
  const firstCombine = combineSteps.reduce((first, s) =>
    clock(s.started_at, "a step of combine") < clock(first.started_at, "a step of combine")
      ? s
      : first
  );
  check(
    clock(left.mergedAt, "left's merge") < clock(firstCombine.started_at, "a step of combine"),
    `combine started at ${firstCombine.started_at}, before left's merge at ${left.mergedAt} was on ${e.defaultBranch}`
  );
  check(e.status === "done", `the issue is ${e.status}, not done`);
  const done = clock(e.doneAt, "the issue's close");
  for (const m of merged)
    check(clock(m.mergedAt, `#${m.number}`) <= done, `the issue closed before #${m.number} merged`);
  // Legion opens a retro at the close of a run that had none, so a retro may end after it.
  for (const s of e.steps.filter((step) => step.kind !== "retro"))
    check(
      clock(s.ended_at, `${s.task} ${s.role}`) <= done,
      `the issue closed before ${s.task}'s ${s.role} ended`
    );
  if (!e.checks.length) throw new Unknown("the issue's Verification document holds no check");
  for (const c of e.checks) {
    check(c.stands, `check ${c.check} holds no standing pass`);
    if (c.passedAt === undefined)
      throw new Unknown(`the result check ${c.check}'s standing pass names is not in the record`);
    check(
      clock(c.passedAt, `check ${c.check}'s pass`) <= done,
      `the issue closed before check ${c.check} passed`
    );
  }
  return [
    `left merged #${left.number} at ${left.mergedAt} holding only its own work`,
    `combine started ${firstCombine.started_at}, after left's merge, and merged #${combine.number} at ${combine.mergedAt} with right's work, on a head that holds left's merge`,
    ...carried.map(
      (m) =>
        `#${m.number} of ${m.task} reads as merged at ${m.mergedAt} because #${holder(m)?.number}'s merge carried its merge commit, and counts as no merge of its own`
    ),
    `the issue closed at ${e.doneAt}, after both merges, every step and the standing pass of ${e.checks.length} check(s)`,
  ];
}

type ResultsRecord = {
  checks?: {
    block_id?: string;
    pass_stands?: { answer: string; results?: string[] };
    results?: { id: string; verdict: string; created_at: string }[];
  }[];
};

// checksOf reads each check of a results.json: whether its pass stands, and the time of the result
// its standing pass names, which Dispatch picks (the newest result that counts), not the newest
// raw pass.
export function checksOf(record: ResultsRecord): Check[] {
  return (record.checks ?? []).map((c) => {
    const stands = c.pass_stands?.answer === "yes";
    const decisive = stands ? c.pass_stands?.results?.[0] : undefined;
    const result = (c.results ?? []).find((r) => r.id === decisive);
    return { check: c.block_id ?? "", stands, passedAt: result?.created_at };
  });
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

type Pull = {
  number: number;
  merged_at: string | null;
  merge_commit_sha: string | null;
  head: { sha: string };
  base: { ref: string };
};

// evidence reads the runner's capture: steps.json, issue.json (its status and closed_at),
// results.json and prs.json; and from GitHub each merged pull request's files and whether
// combine's merged head holds left's merge commit (a compare of the two). A pull request is a
// task's by the step records that name it.
async function evidence(repo: string, capture: string): Promise<Evidence> {
  const read = async <T>(name: string): Promise<T> => {
    try {
      return JSON.parse(await readFile(join(capture, name), "utf8")) as T;
    } catch {
      throw new Unknown(`the capture has no readable ${name}`);
    }
  };
  requireWholeCapture(
    await read<{ errors?: Record<string, string> }>("index.json").catch(() => undefined)
  );
  const stepsRead = await read<{
    issue: string;
    tasks: { task: string; steps: Omit<Step, "task">[] }[];
  }>("steps.json");
  const issue = await read<{ status: string; closed_at: string | null }>("issue.json");
  const results = await read<ResultsRecord>("results.json");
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
    if (files.length >= 100)
      throw new Unknown(`#${pull.number} lists 100 files or more, more than one page`);
    merges.push({
      number: pull.number,
      task: taskOf.get(pull.number) ?? "",
      mergedAt: pull.merged_at,
      base: pull.base.ref,
      paths: files.map((f) => f.filename).sort(),
      mergeCommit: pull.merge_commit_sha ?? "",
      head: pull.head.sha,
    });
  }
  // Each default-branch merge's merge commit against each other default-branch merge's head: the
  // judge reads from them whether combine's head holds left's merge, and which merge carried a
  // carried one.
  const ancestry: Record<string, boolean> = {};
  const onDefault = merges.filter((m) => m.base === default_branch);
  for (const m of onDefault.filter((pull) => pull.mergeCommit))
    for (const n of onDefault.filter((pull) => pull.number !== m.number)) {
      const compared = await gh<{ behind_by: number }>(
        `repos/${repo}/compare/${m.mergeCommit}...${n.head}`
      );
      ancestry[`${m.mergeCommit}..${n.head}`] = compared.behind_by === 0;
    }
  return {
    issue: stepsRead.issue,
    defaultBranch: default_branch,
    status: issue.status,
    doneAt: issue.closed_at ?? "",
    steps,
    merges,
    ancestry,
    mergedOnDefault: await mergesOnto(repo, default_branch, onDefault),
    checks: checksOf(results),
  };
}

type Activity = { after: string; timestamp: string };

// mergesOnto is the merge commits GitHub's activity of branch records as merges made there, a pull
// request's merge (pr_merge) or a merge queue's (merge_queue_merge), each read newest first through
// the counter's pager (daemon-writes.ts readPages, ghPage) until a page ends a minute before the
// earliest of MERGES, or undefined where a page cannot be read or a record runs past 100 pages.
async function mergesOnto(
  repo: string,
  branch: string,
  merges: Merge[]
): Promise<string[] | undefined> {
  if (!merges.length) return [];
  const from = Math.min(...merges.map((m) => Date.parse(m.mergedAt))) - 60_000;
  const after: string[] = [];
  try {
    for (const kind of ["pr_merge", "merge_queue_merge"]) {
      const rows = await readPages<Activity>(
        ghPage,
        `repos/${repo}/activity?ref=${encodeURIComponent(`refs/heads/${branch}`)}&activity_type=${kind}&direction=desc&per_page=100`,
        (page) => page.some((row) => Date.parse(row.timestamp) < from)
      );
      after.push(...rows.map((row) => row.after));
    }
    return after;
  } catch {
    return undefined;
  }
}

if (import.meta.main) {
  const { values: v } = parseArgs({
    args: process.argv.slice(2),
    strict: true,
    options: {
      repo: { type: "string" },
      capture: { type: "string" },
      "drop-merge": { type: "string" },
    },
  });
  try {
    if (!v.repo || !v.capture)
      throw new Unknown(
        "usage: several-merges-judge.ts --repo OWNER/REPO --capture DIR [--drop-merge TASK]"
      );
    const e = await evidence(v.repo, v.capture);
    if (v["drop-merge"]) e.merges = e.merges.filter((m) => m.task !== v["drop-merge"]);
    for (const line of judge(e)) console.log(`  ${line}`);
    console.log("PASS: two merges, each when its task says");
  } catch (error) {
    const unknown = error instanceof Unknown || error instanceof SyntaxError;
    console.log(
      `${unknown ? "UNKNOWN" : "FAIL"}: ${error instanceof Error ? error.message : String(error)}`
    );
    process.exitCode = unknown ? 2 : 1;
  }
}
