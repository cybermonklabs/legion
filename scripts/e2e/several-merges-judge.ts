import { readdir, readFile } from "node:fs/promises";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { ghPage, readPages } from "./daemon-writes";
import { clock, Unknown } from "./lib/dispatch-time";

export { Unknown };

type Step = {
  id: string;
  session: string;
  task: string;
  role: string;
  kind: string;
  result: string;
  started_at: string;
  ended_at: string;
  pull_request: number | null;
};

type Merge = {
  number: number;
  task: string;
  mergedAt: string;
  base: string;
  paths: string[];
  mergeCommit: string;
  ci: { name: string; id: number; completedAt: string; conclusion: string | null }[];
};

type CheckResult = {
  id: string;
  verdict: string;
  created_at: string;
  commit_sha: string;
  check_words_moved?: boolean;
  retracted?: unknown;
};
type Check = {
  check: string;
  answer: string;
  passedAt?: string;
  commit?: string;
  results: CheckResult[];
};
type Close = { actor?: { kind: string; id: string; proven?: boolean }; at: string };
type Restart = {
  leftPull: number;
  leftMergedAt: string;
  beforePid: number;
  afterPid: number;
  port: number;
  stoppedAt: string;
  startedAt: string;
  healthyAt: string;
};

export type Evidence = {
  issue: string;
  defaultBranch: string;
  status: string;
  doneAt: string;
  close: Close[];
  pullCount: number;
  steps: Step[];
  merges: Merge[];
  mergedOnDefault: string[];
  restart?: Restart;
  checks: Check[];
  workerStarts: Record<string, string>;
};

function check(ok: unknown, message: string): asserts ok {
  if (!ok) throw new Error(message);
}

function observed(ok: unknown, message: string): asserts ok {
  if (!ok) throw new Unknown(message);
}

const second = 1_000_000_000n;

export function judge(e: Evidence): string[] {
  observed(e.defaultBranch, "no default branch");
  observed(e.steps.length, "no Dispatch step records");
  const onDefault = e.merges.filter((m) => m.base === e.defaultBranch);
  const activity = new Set(e.mergedOnDefault);
  for (const m of onDefault) {
    observed(
      activity.has(m.mergeCommit),
      `GitHub default-branch activity did not confirm #${m.number}`
    );
  }
  check(
    onDefault.length === 2,
    `expected two merges into ${e.defaultBranch}; observed ${onDefault.length}`
  );
  check(
    e.merges.length === 2 && e.pullCount === 2,
    `expected only the two task pull requests; observed ${e.pullCount}`
  );

  const left = onDefault.find((m) => m.task === "left");
  const right = onDefault.find((m) => m.task === "right");
  check(
    left && right && left.number !== right.number && left.mergeCommit !== right.mergeCommit,
    "left and right did not each deliver their own pull request and merge commit"
  );
  const leftAt = clock(left.mergedAt, "left's merge");
  const rightAt = clock(right.mergedAt, "right's merge");
  observed(
    leftAt !== rightAt,
    "GitHub reports both merges in the same second; their order is unknown"
  );
  check(leftAt < rightAt, `right merged before left (#${right.number} before #${left.number})`);

  const restart = e.restart;
  observed(restart, "no daemon restart observation");
  const { beforePid, afterPid, port } = restart;
  check(
    restart.leftPull === left.number &&
      clock(restart.leftMergedAt, "the pre-restart merge") === leftAt,
    "the restart observation does not match left's recorded merge"
  );
  check(
    beforePid !== afterPid &&
      [beforePid, afterPid].every((pid) => Number.isSafeInteger(pid) && pid > 1),
    "the restart did not identify two distinct daemon processes"
  );
  check(
    Number.isInteger(port) && port > 0 && port <= 65535,
    "the restart names no valid daemon port"
  );
  const stoppedAt = clock(restart.stoppedAt, "the original daemon's stop");
  const startedAt = clock(restart.startedAt, "the restarted daemon's start");
  const healthyAt = clock(restart.healthyAt, "the restart's health check");
  check(stoppedAt >= leftAt + second, "the daemon did not stop observably after left's merge");
  check(
    stoppedAt < startedAt && startedAt < healthyAt,
    "the daemon's stop, start and health times are not in strict order"
  );
  check(healthyAt < rightAt, "the new daemon did not answer before right's recorded merge");

  const passed = (task: string, kind: string, role?: string, pull?: number) => {
    const label = `${task}'s ${role ?? kind}${pull ? ` for #${pull}` : ""}`;
    const rows = e.steps.filter(
      (s) => s.task === task && s.kind === kind && (!role || s.role === role)
    );
    observed(rows.length, `no Dispatch record for ${label}`);
    const row = rows.find(
      (s) => s.result === "passed" && (pull === undefined || s.pull_request === pull)
    );
    check(row, `no passed record for ${label}`);
    observed(row.id && row.session, `${label} names no step or agent session`);
    check(
      clock(row.started_at, `${label} start`) <= clock(row.ended_at, `${label} end`),
      `${label} ended before it started`
    );
    return row;
  };

  const lines: string[] = [];
  const mergers = new Map<string, Step>();
  for (const merge of [left, right]) {
    const { task, number, mergedAt, paths } = merge;
    const path = `runs/${e.issue}/${task}.txt`;
    check(paths.length === 1 && paths[0] === path, `#${number} did not deliver only ${path}`);
    const implementation = passed(task, "step", "implementer", number);
    if (task === "right") {
      check(
        healthyAt < clock(implementation.ended_at, "right's implementation handoff"),
        "right handed off before the restarted daemon answered its health check"
      );
    }
    passed(`${task}-review`, "step", "reviewer", number);
    const merger = passed(task, "merge", "merger", number);
    mergers.set(task, merger);
    const retro = passed(task, "retro", undefined, number);
    const at = clock(mergedAt);
    check(
      clock(merger.started_at, `${task}'s merger start`) < at + second &&
        clock(merger.ended_at, `${task}'s merger end`) >= at,
      `#${number} did not merge during its merger's step`
    );
    observed(merge.ci.length, `no required GitHub check observations for #${number}`);
    for (const ci of merge.ci) {
      check(
        ci.conclusion === "success",
        `#${number} required check ${ci.name} concluded ${ci.conclusion}`
      );
      check(
        clock(ci.completedAt, `${ci.name} on #${number}`) <= at,
        `#${number} merged before ${ci.name} passed`
      );
    }
    const checks = merge.ci.map((ci) => `${ci.name} #${ci.id}`).join(", ");
    lines.push(
      `${task} merged #${number} at ${mergedAt}; merger ${merger.id}, retro ${retro.id}; required checks: ${checks}`
    );
  }

  const workerBegan = (s: Step) => {
    const start = e.workerStarts[s.session];
    observed(
      start,
      `no Oh My Pi session file of session ${s.session} gives when ${s.task}'s ${s.role} began`
    );
    const began = clock(start, `the start of session ${s.session}`);
    const granted = clock(s.started_at, `${s.task}'s ${s.role} start`);
    return began > granted ? began : granted;
  };
  const overlapping = e.steps
    .filter(
      (s) =>
        s.task === "right" &&
        s.kind === "step" &&
        clock(s.started_at) <= leftAt &&
        clock(s.ended_at) >= leftAt + second
    )
    .find((s) => workerBegan(s) <= leftAt);
  check(
    overlapping,
    `right was not running throughout the second of left's merge at ${left.mergedAt}`
  );
  observed(overlapping.id && overlapping.session, "the overlapping right step names no agent");
  let firstFollow = passed("follow", "step", "follow-check");
  let firstFollowAt = clock(firstFollow.started_at, "follow's start");
  const leftReported = clock(mergers.get("left")?.ended_at, "left's merger end");
  for (const s of e.steps.filter((s) => s.task === "follow")) {
    observed(s.pull_request !== undefined, "follow's record gives no pull request field");
    check(s.kind !== "merge" && s.pull_request === null, "follow opened or merged a pull request");
    const start = clock(s.started_at, "follow's start");
    check(
      start >= leftAt,
      `follow started before left's merge (${s.started_at} vs ${left.mergedAt})`
    );
    observed(
      start >= leftAt + second || start > leftReported,
      "follow started within the second of left's merge, before left's merger run ended; their order is unknown"
    );
    if (s.kind === "step" && s.role === "follow-check" && start < firstFollowAt) {
      firstFollow = s;
      firstFollowAt = start;
    }
  }
  check(
    firstFollowAt < rightAt,
    `follow did not start before right's recorded merge (${firstFollow.started_at} vs ${right.mergedAt})`
  );
  check(firstFollowAt < stoppedAt, "follow did not start before the daemon stopped");
  lines.push(
    `right's ${overlapping.role} was granted at ${overlapping.started_at}, its worker began at ${e.workerStarts[overlapping.session]} and it ended at ${overlapping.ended_at}; follow started ${firstFollow.started_at}, between the merges, and opened no pull request`
  );
  lines.push(
    `daemon on port ${port}: PID ${beforePid} stopped at ${restart.stoppedAt}; PID ${afterPid} started at ${restart.startedAt} and answered /healthz at ${restart.healthyAt}`
  );

  check(e.status === "done", `the issue is ${e.status}, not done`);
  const done = clock(e.doneAt, "the issue's close");
  observed(e.close.length, "Dispatch recorded no close event");
  check(
    e.close.length === 1,
    `Dispatch recorded ${e.close.length} closes, not one automatic close`
  );
  const close = e.close[0];
  observed(close?.actor, "the close event does not identify its actor");
  const actor = `legion-daemon:${e.issue.split("-")[0]}`;
  check(
    close.actor.kind === "session" && close.actor.id === actor && close.actor.proven === true,
    `Dispatch close was by ${close.actor.kind}:${close.actor.id}, not the daemon's proven session`
  );
  check(
    clock(close.at, "Dispatch's close event") === done,
    "the close event names a different close time"
  );
  check(rightAt < done, `the issue closed before #${right.number} merged`);
  for (const s of e.steps.filter((step) => step.kind === "step" || step.kind === "merge")) {
    check(
      clock(s.ended_at, `${s.task} ${s.role}`) <= done,
      `the issue closed before ${s.task}'s ${s.role} ended`
    );
  }
  const filesOnMain = e.checks.find((c) => c.check === "files-on-main");
  observed(filesOnMain, "the required files-on-main check was not read");
  for (const c of e.checks) {
    observed(
      c.check && c.answer && c.answer !== "unknown",
      `no decision for check ${c.check || "(unnamed)"}`
    );
    check(c.answer === "yes", `check ${c.check} holds no standing pass`);
    const passAt = clock(c.passedAt, `check ${c.check}'s standing pass`);
    observed(c.commit, `check ${c.check}'s standing pass names no tested commit`);
    check(
      c.commit === right.mergeCommit,
      `check ${c.check} did not test the final merge commit ${right.mergeCommit}`
    );
    check(passAt >= rightAt + second, `check ${c.check} did not pass after both merges`);
    check(passAt <= done, `the issue closed before check ${c.check} passed`);
  }
  const leftResult = filesOnMain.results.find((r) => {
    if (
      r.commit_sha !== left.mergeCommit ||
      r.verdict !== "pass" ||
      r.retracted ||
      r.check_words_moved
    ) {
      return false;
    }
    const at = clock(r.created_at, "files-on-main's result for left's merge");
    return at >= leftAt + second && at <= done;
  });
  observed(
    leftResult?.id,
    `files-on-main has no recorded pass at left's exact merge commit ${left.mergeCommit} after that merge and by the close`
  );
  lines.push(
    `files-on-main recorded left's pass ${leftResult.id} at ${leftResult.created_at}; its standing pass tests right's merge`
  );
  lines.push(
    `Dispatch closed the issue at ${e.doneAt} as ${actor}, after both merges, every work step and the standing check results`
  );
  return lines;
}

type ResultsRecord = {
  checks: {
    block_id: string;
    pass_stands?: { answer: string; results?: string[] };
    results?: CheckResult[];
  }[];
};

function checksOf(record: ResultsRecord): Check[] {
  observed(Array.isArray(record.checks), "Dispatch results names no check list");
  return record.checks.flatMap((c) => {
    const answer = c.pass_stands?.answer ?? "";
    const results = c.results ?? [];
    const row = { check: c.block_id, answer, results };
    if (answer !== "yes") return [row];
    const ids = c.pass_stands?.results;
    observed(ids?.length, `check ${c.block_id}'s standing pass names no results`);
    return ids.map((id) => {
      const result = results.find((r) => r.id === id);
      observed(result, `check ${c.block_id}'s standing result ${id} was not read`);
      check(result.verdict === "pass", `check ${c.block_id}'s standing result ${id} did not pass`);
      return { ...row, passedAt: result.created_at, commit: result.commit_sha };
    });
  });
}

type Pull = {
  number: number;
  changed_files: number;
  merged: boolean;
  merged_at: string | null;
  merge_commit_sha: string | null;
  head: { sha: string };
  base: { ref: string };
};
type Rule = { type: string; parameters?: { required_status_checks?: RequiredCheck[] } };
type RequiredCheck = { context: string; integration_id?: number | null };
type CheckRun = {
  id: number;
  name: string;
  status: string;
  head_sha: string;
  started_at: string | null;
  completed_at: string;
  conclusion: string | null;
  app: { id: number } | null;
};
type Event = { type: string; actor?: Close["actor"]; payload?: { closed_at: string } };

const titleSlot = (line: unknown): boolean => {
  if (typeof line !== "object" || line === null) return false;
  const slot = line as Record<string, unknown>;
  return (
    slot.type === "title" &&
    slot.v === 1 &&
    typeof slot.title === "string" &&
    typeof slot.updatedAt === "string" &&
    typeof slot.pad === "string" &&
    (!("source" in slot) || slot.source === "auto" || slot.source === "user")
  );
};

const parsedLine = (line: string | undefined): unknown => {
  try {
    return JSON.parse(line ?? "");
  } catch {
    return undefined;
  }
};

export async function sessionStarts(
  dir: string,
  sessions: Set<string>
): Promise<Record<string, string>> {
  const starts: Record<string, string> = {};
  for (const folder of await readdir(dir, { withFileTypes: true })) {
    if (!folder.isDirectory() && !folder.isSymbolicLink()) continue;
    const files = await readdir(join(dir, folder.name)).catch(() => [] as string[]);
    for (const name of files) {
      const stem = name.endsWith(".jsonl") ? name.slice(0, -".jsonl".length) : "";
      const id = stem.slice(stem.indexOf("_") + 1);
      if (!stem.includes("_") || !sessions.has(id)) continue;
      const text = await readFile(join(dir, folder.name, name), "utf8").catch(() => "");
      const [first, second] = text.split("\n", 2);
      const line = titleSlot(parsedLine(first)) ? parsedLine(second) : parsedLine(first);
      const header = (typeof line === "object" && line !== null ? line : {}) as {
        type?: unknown;
        timestamp?: unknown;
      };
      if (header.type !== "session" || typeof header.timestamp !== "string") continue;
      const at = clock(header.timestamp, `the header of ${name}`);
      const earlier = starts[id];
      if (earlier === undefined || at < clock(earlier)) starts[id] = header.timestamp;
    }
  }
  return starts;
}

async function evidence(
  repo: string,
  capture: string,
  restartFile: string,
  sessions: string
): Promise<Evidence> {
  const index = JSON.parse(await readFile(join(capture, "index.json"), "utf8")) as {
    files?: string[];
    errors?: Record<string, string>;
    issue?: string;
  };
  const read = async <T>(name: string): Promise<T> => {
    observed(
      index.files?.includes(name) && index.errors?.[name] === undefined,
      `the capture did not read ${name}${index.errors?.[name] ? `: ${index.errors[name]}` : ""}`
    );
    return JSON.parse(await readFile(join(capture, name), "utf8")) as T;
  };
  const [inventory, stepsRead, issue, events, results, pulls, repository, rules, restart] =
    await Promise.all([
      read<{ pulls: number[] }>("inventory.json"),
      read<{ issue: string; tasks: { task: string; steps: Omit<Step, "task">[] }[] }>("steps.json"),
      read<{ key: string; status: string; closed_at: string; repo: string }>("issue.json"),
      read<Event[]>("events.json"),
      read<ResultsRecord>("results.json"),
      read<Pull[]>("prs.json"),
      read<{ full_name: string; default_branch: string }>("repository.json"),
      read<Rule[]>("default-branch-rules.json"),
      readFile(restartFile, "utf8").then((text) => JSON.parse(text) as Restart),
    ]);
  observed(
    index.issue === issue.key &&
      stepsRead.issue === issue.key &&
      issue.repo === repo &&
      repository.full_name === repo,
    "the capture does not identify one issue and repository"
  );
  observed(
    Array.isArray(pulls) &&
      Array.isArray(inventory.pulls) &&
      pulls.length === inventory.pulls.length &&
      inventory.pulls.every((number) => pulls.filter((p) => p.number === number).length === 1),
    "the captured pull requests do not match the full inventory"
  );
  observed(Array.isArray(rules), "the default branch's rules were not read");
  const required = rules
    .filter((r) => r.type === "required_status_checks")
    .flatMap((r) => {
      observed(
        Array.isArray(r.parameters?.required_status_checks),
        "a branch rule does not name its required checks"
      );
      return r.parameters.required_status_checks;
    });
  observed(required.length, "the fixture's default branch has no observed required check rule");
  const steps = stepsRead.tasks.flatMap((t) =>
    t.steps.map((s) => ({
      ...s,
      task: t.task.match(/^generated\/[a-z]+\/\d+\/.*#([^#@]+)@\d+$/)?.[1] ?? t.task,
    }))
  );
  const merges: Merge[] = [];
  for (const pull of pulls) {
    observed(typeof pull.merged === "boolean", `#${pull.number} has no GitHub merge state`);
    if (!pull.merged) continue;
    const { number, merged_at: mergedAt, merge_commit_sha: mergeCommit } = pull;
    observed(
      mergedAt && mergeCommit && pull.head.sha && pull.base.ref,
      `#${number} lacks GitHub merge details`
    );
    const owners = new Set(
      steps
        .filter((s) => s.kind === "step" && s.role === "implementer" && s.pull_request === number)
        .map((s) => s.task)
    );
    const [task] = owners;
    observed(task !== undefined, `#${number} has no implementation step attributing it to a task`);
    check(owners.size === 1, `#${number} is assigned to multiple tasks`);
    const files = await readPages<{ filename: string }>(
      ghPage,
      `repos/${repo}/pulls/${number}/files?per_page=100`
    );
    observed(files.length === pull.changed_files, `#${number}'s files were not read whole`);
    const { total_count, check_runs } = await read<{ total_count: number; check_runs: CheckRun[] }>(
      `pr-${number}-checks.json`
    );
    observed(
      Array.isArray(check_runs) && check_runs.length === total_count,
      `#${number}'s check runs were not read whole`
    );
    const at = clock(mergedAt, `#${number}'s merge`);
    const ci = required.map(({ context, integration_id: app }) => {
      const run = check_runs
        .filter(
          (r) =>
            r.name === context &&
            r.head_sha === pull.head.sha &&
            (!app || r.app?.id === app) &&
            r.started_at &&
            clock(r.started_at) <= at
        )
        .sort((a, b) => b.id - a.id)[0];
      observed(run, `no required ${context} run for #${number}'s merged head at merge time`);
      observed(
        run.status === "completed" && run.completed_at,
        `required ${context} on #${number} has no completed result`
      );
      return {
        name: context,
        id: run.id,
        completedAt: run.completed_at,
        conclusion: run.conclusion,
      };
    });
    merges.push({
      number,
      task,
      mergedAt,
      base: pull.base.ref,
      paths: files.map((f) => f.filename),
      mergeCommit,
      ci,
    });
  }
  const defaultBranch = repository.default_branch;
  observed(defaultBranch, "GitHub did not name the default branch");
  return {
    issue: issue.key,
    defaultBranch,
    status: issue.status,
    doneAt: issue.closed_at,
    close: events
      .filter((e) => e.type === "issue.closed")
      .map((e) => ({ actor: e.actor, at: e.payload?.closed_at ?? "" })),
    pullCount: pulls.length,
    steps,
    merges,
    mergedOnDefault: await mergesOnto(repo, defaultBranch, merges),
    restart,
    checks: checksOf(results),
    workerStarts: await sessionStarts(sessions, new Set(steps.map((s) => s.session))),
  };
}

async function mergesOnto(repo: string, branch: string, merges: Merge[]): Promise<string[]> {
  if (!merges.length) return [];
  const from = Math.min(...merges.map((m) => Date.parse(m.mergedAt))) - 60_000;
  const after: string[] = [];
  for (const kind of ["pr_merge", "merge_queue_merge"]) {
    const rows = await readPages<{ after: string; timestamp: string }>(
      ghPage,
      `repos/${repo}/activity?ref=${encodeURIComponent(`refs/heads/${branch}`)}&activity_type=${kind}&direction=desc&per_page=100`,
      (page) => page.some((row) => Date.parse(row.timestamp) < from)
    );
    after.push(...rows.map((row) => row.after));
  }
  return after;
}

if (import.meta.main) {
  try {
    const { values: v } = parseArgs({
      args: process.argv.slice(2),
      strict: true,
      options: {
        repo: { type: "string" },
        capture: { type: "string" },
        restart: { type: "string" },
        "drop-merge": { type: "string" },
        sessions: { type: "string" },
      },
    });
    const drop = v["drop-merge"];
    observed(
      v.repo &&
        v.capture &&
        v.restart &&
        v.sessions &&
        (drop === undefined || drop === "left" || drop === "right"),
      "usage: several-merges-judge.ts --repo OWNER/REPO --capture DIR --restart FILE --sessions DIR [--drop-merge left|right]"
    );
    let e: Evidence;
    try {
      e = await evidence(v.repo, v.capture, v.restart, v.sessions);
    } catch (err) {
      throw new Unknown(err instanceof Error ? err.message : String(err));
    }
    if (drop) e.merges = e.merges.filter((m) => m.task !== drop);
    for (const line of judge(e)) console.log(`  ${line}`);
    console.log("PASS: two independent task merges with a daemon restart and automatic close");
  } catch (error) {
    const unknown = error instanceof Unknown;
    console.log(
      `${unknown ? "UNKNOWN" : "FAIL"}: ${error instanceof Error ? error.message : String(error)}`
    );
    process.exitCode = unknown ? 2 : 1;
  }
}
