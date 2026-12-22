import { clock, Unknown } from "./lib/dispatch-time";

type Step = {
  id: string;
  issue: string;
  task: string;
  step: number;
  // Dispatch's attempt of the step: a step run again after a return has attempt 2 and up.
  attempt?: number;
  role: string;
  kind: string;
  agent: string;
  session: string;
  model: string;
  generation: number;
  result: string;
  started_at: string;
  ended_at: string;
  end_commit: string;
  pull_request: number | null;
};

type Merge = {
  task: string;
  number: number;
  base: string;
  sha: string;
  mergedAt: string;
  appliedAt?: string;
  paths: string[];
};

type Evidence = {
  plan: Record<string, string[]>;
  steps: { issue: string; tasks: { task: string; steps: Step[] }[] };
  copies: Record<string, string>;
  prHeads: Record<string, number[]>;
  defaultBranch: string;
  merges: Merge[];
  checks: { sha: string; opened: string; passed: string }[];
  closed: string;
  crossNeed?: { ref: string; satisfied: string };
};

function requireValue(ok: unknown, message: string): asserts ok {
  if (!ok) throw new Error(message);
}

function readSteps(e: Evidence): Step[] {
  if (!e.steps?.issue || !Array.isArray(e.steps.tasks))
    throw new Unknown("missing Dispatch steps response");
  const steps = e.steps.tasks.flatMap((task) => task.steps);
  if (steps.length === 0) throw new Unknown("no Dispatch step runs");
  if (!e.plan || Object.keys(e.plan).length === 0) throw new Unknown("no registered plan tasks");
  const ids = new Set<string>();
  const latest = Math.max(...steps.map((s) => s.generation));
  const active = steps.filter((s) => s.generation === latest);
  requireValue(Number.isSafeInteger(latest) && latest > 0, "step runs have no workflow generation");
  for (const s of active) {
    requireValue(
      s.id && !ids.has(s.id) && s.issue === e.steps.issue,
      "invalid or repeated Dispatch step identity"
    );
    ids.add(s.id);
    requireValue(e.plan[s.task], `unexpected recorded task ${s.task}`);
    if (s.kind !== "step") continue;
    const role = e.plan[s.task]?.[s.step - 1]?.split(":")[0];
    requireValue(role !== undefined, `unexpected recorded step ${s.task}:${s.step}`);
    requireValue(s.role === role, `wrong role at ${s.task}:${s.step}: ${s.role}, expected ${role}`);
    requireValue(
      s.agent && s.session && s.model && s.result,
      `missing agent, session, model or result at ${s.task}:${s.step}`
    );
    requireValue(
      clock(s.started_at) < clock(s.ended_at),
      `invalid step interval at ${s.task}:${s.step}`
    );
  }
  for (const [task, names] of Object.entries(e.plan)) {
    for (const [offset] of names.entries()) findStep(active, task, offset + 1);
  }
  return active;
}

// findStep answers the passed run of a planned step at its latest attempt: a step run again after a
// return passes again, so each attempt's run is no second pass of it.
function findStep(steps: Step[], task: string, place: number): Step {
  const runs = steps.filter((s) => s.kind === "step" && s.task === task && s.step === place);
  const latest = Math.max(...runs.map((s) => s.attempt ?? 1));
  const passed = runs.filter((s) => (s.attempt ?? 1) === latest && s.result === "passed");
  requireValue(
    passed.length === 1 && passed[0],
    `expected one passed step ${task}:${place} at its latest attempt; observed ${passed.length}`
  );
  return passed[0];
}

function readMerges(e: Evidence, count: number): Map<string, Merge> {
  if (!Array.isArray(e.merges) || !e.defaultBranch || !e.prHeads)
    throw new Unknown("missing GitHub merge inventory");
  const merged = e.merges.filter((m) => m.base === e.defaultBranch);
  requireValue(
    merged.length === count,
    `expected ${count} default-branch merges; observed ${merged.length}`
  );
  requireValue(
    merged.length === e.merges.length &&
      new Set(merged.map((m) => m.number)).size === count &&
      new Set(merged.map((m) => m.task)).size === count,
    "duplicate merge or merge into a non-default branch"
  );
  return new Map(merged.map((m) => [m.task, m]));
}

function verifyClose(e: Evidence, steps: Step[], merges: Map<string, Merge>) {
  // Every planned step of the run's generation ended before the issue closed.
  for (const s of steps.filter((step) => step.kind === "step"))
    requireValue(
      clock(s.ended_at) <= clock(e.closed),
      `closed before ${s.task}:${s.step} ${s.role} ended`
    );
  for (const [task, merge] of merges) {
    requireValue(
      e.prHeads[task]?.includes(merge.number),
      `${task} merge is absent from the branch's pull requests`
    );
    for (const kind of ["retro", "merge"]) {
      const matches = steps.filter(
        (s) =>
          s.kind === kind &&
          s.task === task &&
          s.pull_request === merge.number &&
          s.result === "passed"
      );
      const [match] = matches;
      requireValue(
        matches.length === 1 && match,
        `${task} has no unique ${kind} for pull request ${merge.number}`
      );
      requireValue(clock(match.ended_at) <= clock(e.closed), `closed before ${task} ${kind} ended`);
    }
    if (!Array.isArray(e.checks)) throw new Unknown("missing post-merge check evidence");
    const matching = e.checks.filter((c) => c.sha === merge.sha);
    requireValue(
      matching.length === 1 && matching[0],
      `${task} does not have its own post-merge pass`
    );
    const check = matching[0];
    requireValue(
      clock(merge.mergedAt) <= clock(check.opened) &&
        clock(check.opened) < clock(check.passed) &&
        clock(check.passed) < clock(e.closed),
      `${task} check and issue close are out of order`
    );
  }
}

function verifyJoined(e: Evidence, steps: Step[], merges: Map<string, Merge>) {
  const left = findStep(steps, "left", 1);
  const right = findStep(steps, "right", 1);
  requireValue(
    left.session !== right.session && left.agent !== right.agent,
    "independent implementation steps share one agent"
  );
  requireValue(
    clock(left.started_at) < clock(right.ended_at) &&
      clock(right.started_at) < clock(left.ended_at),
    "independent implementation steps do not overlap"
  );
  if (!e.copies?.left || !e.copies.right)
    throw new Unknown("missing independent working-copy receipts");
  requireValue(
    e.copies.left !== e.copies.right,
    "independent implementation steps share one working copy"
  );
  const tester = findStep(steps, "joined", 1);
  const reviewer = findStep(steps, "joined", 2);
  for (const worker of [tester, reviewer]) {
    requireValue(
      clock(left.ended_at) <= clock(worker.started_at) &&
        clock(right.ended_at) <= clock(worker.started_at),
      `joined ${worker.role} started before both inputs passed`
    );
  }
  requireValue(
    tester.end_commit && tester.end_commit === reviewer.end_commit,
    "joined tester and reviewer used different heads"
  );
  requireValue(
    clock(tester.started_at) < clock(reviewer.ended_at) &&
      clock(reviewer.started_at) < clock(tester.ended_at),
    "joined test and review do not overlap"
  );
  const acceptance = findStep(steps, "joined", 3);
  requireValue(
    clock(tester.ended_at) <= clock(acceptance.started_at) &&
      clock(reviewer.ended_at) <= clock(acceptance.started_at),
    "acceptance started before both joined steps passed"
  );
  requireValue(merges.has("joined"), "the only merge was not the joined task's");
}

function verifySeveral(e: Evidence, steps: Step[], merges: Map<string, Merge>) {
  const early = merges.get("early");
  const finish = merges.get("finish");
  requireValue(early && finish, "expected a merge for early and one for finish");
  if (!Array.isArray(e.prHeads.input))
    throw new Unknown("missing non-merging task pull request inventory");
  requireValue(e.prHeads.input.length === 0, "non-merging task opened a pull request");
  requireValue(
    early.paths.length === 1 && early.paths[0] === "early",
    "early merge contains work outside early"
  );
  requireValue(
    finish.paths.length === 2 && [...finish.paths].sort().join(" ") === "finish input",
    "finish merge does not hold exactly finish and input work"
  );
  const first = findStep(steps, "early", 1);
  const last = findStep(steps, "finish", 1);
  if (!early.appliedAt)
    throw new Unknown("missing daemon application timestamp for the early merge");
  requireValue(
    clock(early.appliedAt) < clock(last.started_at) &&
      clock(early.mergedAt) < clock(last.started_at),
    "finish started before the early merge was applied"
  );
  requireValue(
    first.session === last.session &&
      first.agent === last.agent &&
      e.plan.early?.[0] === "implementer:delivery" &&
      e.plan.finish?.[0] === "implementer:delivery",
    "same keyed step did not keep its agent session"
  );
  const cross = e.crossNeed;
  if (!cross?.ref || !cross.satisfied) throw new Unknown("missing cross-issue need evidence");
  requireValue(
    clock(cross.satisfied) < clock(last.started_at),
    "finish started before the cross-issue need was satisfied"
  );
}

try {
  const scenario = process.argv[2];
  requireValue(scenario === "run-1" || scenario === "run-2", "supply run-1 or run-2");
  const evidence = (await Bun.stdin.json()) as Evidence;
  const records = readSteps(evidence);
  const merges = readMerges(evidence, scenario === "run-1" ? 1 : 2);
  if (scenario === "run-1") verifyJoined(evidence, records, merges);
  else verifySeveral(evidence, records, merges);
  verifyClose(evidence, records, merges);
  console.log(
    `PASS: ${scenario} has ${records.length} step records and ${merges.size} default-branch merges`
  );
} catch (error) {
  const unknown =
    error instanceof Unknown || error instanceof SyntaxError || error instanceof TypeError;
  console.error(
    `${unknown ? "UNKNOWN" : "FAIL"}: ${error instanceof Error ? error.message : String(error)}`
  );
  process.exitCode = unknown ? 2 : 1;
}
