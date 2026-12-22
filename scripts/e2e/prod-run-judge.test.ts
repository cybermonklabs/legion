import { expect, test } from "bun:test";
import { resolve } from "node:path";

const judge = resolve(import.meta.dir, "prod-run-judge.ts");
const issue = "TEST-1";
const base = "2026-01-01T00:00:";
const at = (second: number) => `${base}${String(second).padStart(2, "0")}.123456Z`;
const sha = (char: string) => char.repeat(40);

function run(
  task: string,
  step: number,
  role: string,
  start: number,
  end: number,
  head: string,
  kind = "step"
) {
  return {
    id: `${task}-${kind}-${step}`,
    issue,
    task,
    step,
    attempt: 1,
    role,
    kind,
    agent: `${task}-${role}`,
    session: `${task}-${role}-session`,
    model: "provider/model",
    generation: 1,
    result: "passed",
    started_at: at(start),
    ended_at: at(end),
    end_commit: head,
    pull_request: kind === "step" ? null : 7,
  };
}

function joined() {
  return {
    plan: {
      left: ["implementer"],
      right: ["implementer"],
      joined: ["tester", "reviewer", "acceptance:owner"],
    } as Record<string, string[]>,
    steps: {
      issue,
      tasks: [
        { task: "left", steps: [run("left", 1, "implementer", 1, 6, sha("a"))] },
        { task: "right", steps: [run("right", 1, "implementer", 2, 7, sha("b"))] },
        {
          task: "joined",
          steps: [
            run("joined", 1, "tester", 8, 11, sha("c")),
            run("joined", 2, "reviewer", 9, 12, sha("c")),
            run("joined", 3, "acceptance", 13, 14, sha("c")),
            run("joined", 0, "architect", 15, 16, sha("c"), "retro"),
            run("joined", 0, "merger", 15, 17, sha("d"), "merge"),
          ],
        },
      ],
    },
    copies: { left: "/work/left", right: "/work/right" },
    prHeads: { left: [], right: [], joined: [7] } as Record<string, number[]>,
    defaultBranch: "main",
    merges: [
      {
        task: "joined",
        number: 7,
        base: "main",
        sha: sha("d"),
        mergedAt: at(17),
        paths: ["left", "right"],
      },
    ],
    checks: [{ sha: sha("d"), opened: at(18), passed: at(20) }],
    closed: at(21),
  };
}

function invoke(scenario: string, evidence: unknown) {
  const result = Bun.spawnSync([process.execPath, judge, scenario], {
    stdin: Buffer.from(JSON.stringify(evidence)),
  });
  return { status: result.exitCode, text: result.stdout.toString() + result.stderr.toString() };
}

function rejects(scenario: string, evidence: unknown, reason: string) {
  const { status, text } = invoke(scenario, evidence);
  expect(status).toBe(1);
  expect(text).toContain(reason);
}

function unknown(scenario: string, evidence: unknown, reason: string) {
  const { status, text } = invoke(scenario, evidence);
  expect(status).toBe(2);
  expect(text).toContain(`UNKNOWN: ${reason}`);
}

test("run 1 compares the registered task steps with real-shaped Dispatch step rows", () => {
  expect(invoke("run-1", joined()).status).toBe(0);
  const bad = joined();
  bad.plan.joined.splice(2, 1);
  rejects("run-1", bad, "unexpected recorded step joined:3");
});

test("empty evidence is unknown, not clean", () => {
  const bad = joined();
  bad.steps.tasks = [];
  const result = invoke("run-1", bad);
  expect(result.status).toBe(2);
  expect(result.text).toContain("UNKNOWN: no Dispatch step runs");
});

test("the overlap and working-copy checks reject a boundary touch and a shared copy", () => {
  const bad = joined();
  bad.steps.tasks[1].steps[0].started_at = at(6);
  rejects("run-1", bad, "independent implementation steps do not overlap");
  const shared = joined();
  shared.copies.right = shared.copies.left;
  rejects("run-1", shared, "independent implementation steps share one working copy");
});

test("the joined review and test must use the same head and actually overlap", () => {
  const wrongHead = joined();
  wrongHead.steps.tasks[2].steps[1].end_commit = sha("f");
  rejects("run-1", wrongHead, "joined tester and reviewer used different heads");
  const serial = joined();
  serial.steps.tasks[2].steps[1].started_at = at(11);
  rejects("run-1", serial, "joined test and review do not overlap");
});

test("an issue that closed before a planned step ended is refused, also within one millisecond", () => {
  const late = joined();
  late.steps.tasks[2].steps[2].ended_at = at(22);
  rejects("run-1", late, "closed before joined:3 acceptance ended");
  const sameMillisecond = joined();
  sameMillisecond.closed = `${base}21.123456Z`;
  sameMillisecond.steps.tasks[2].steps[2].ended_at = `${base}21.1234567Z`;
  rejects("run-1", sameMillisecond, "closed before joined:3 acceptance ended");
});

function several() {
  const good = joined();
  good.plan = {
    early: ["implementer:delivery"],
    input: ["implementer"],
    finish: ["implementer:delivery"],
  };
  const first = run("early", 1, "implementer", 1, 4, sha("a"));
  const last = run("finish", 1, "implementer", 10, 13, sha("c"));
  last.session = first.session;
  last.agent = first.agent;
  const end = (task: string, start: number, end: number, pull: number, merge: string) => [
    { ...run(task, 0, "architect", start, end - 1, sha("a"), "retro"), pull_request: pull },
    { ...run(task, 0, "merger", start, end, merge, "merge"), pull_request: pull },
  ];
  good.steps.tasks = [
    { task: "early", steps: [first, ...end("early", 5, 7, 6, sha("b"))] },
    { task: "input", steps: [run("input", 1, "implementer", 1, 8, sha("e"))] },
    { task: "finish", steps: [last, ...end("finish", 14, 17, 7, sha("d"))] },
  ];
  good.merges = [
    { task: "early", number: 6, base: "main", sha: sha("b"), mergedAt: at(7), paths: ["early"] },
    {
      task: "finish",
      number: 7,
      base: "main",
      sha: sha("d"),
      mergedAt: at(17),
      paths: ["finish", "input"],
    },
  ];
  good.prHeads = { early: [6], input: [], finish: [7] };
  good.checks.unshift({ sha: sha("b"), opened: at(8), passed: at(9) });
  return {
    ...good,
    merges: good.merges.map((merge) => ({
      ...merge,
      appliedAt: merge.task === "early" ? at(8) : undefined,
    })),
    crossNeed: { ref: "dispatch://TEST-2/artifact/plan-md#b-fixture", satisfied: at(9) },
  };
}

test("two-merge judge refuses complete evidence of a one-merge issue", () => {
  const one = joined();
  one.plan = { joined: one.plan.joined };
  one.steps.tasks = one.steps.tasks.slice(2);
  rejects("run-2", one, "expected 2 default-branch merges; observed 1");
  expect(invoke("run-2", several()).status).toBe(0);
});

test("two-merge judge binds patch, dependent start, and post-merge check to each merge", () => {
  const foreign = several();
  foreign.merges[0].paths.push("input");
  rejects("run-2", foreign, "early merge contains work outside early");
  const ordering = several();
  ordering.steps.tasks[2].steps[0].started_at = at(6);
  rejects("run-2", ordering, "finish started before the early merge was applied");
  const reused = several();
  reused.checks[1].sha = reused.merges[0].sha;
  rejects("run-2", reused, "early does not have its own post-merge pass");
});

test("the finish merge holds exactly finish's and input's work", () => {
  const extra = several();
  extra.merges[1].paths.push("stray");
  rejects("run-2", extra, "finish merge does not hold exactly finish and input");
});

test("GitHub merge time cannot stand in for the daemon applying the early merge", () => {
  const evidence = several();
  evidence.merges[0].appliedAt = undefined;
  const result = invoke("run-2", evidence);
  expect(result.status).toBe(2);
  expect(result.text).toContain(
    "UNKNOWN: missing daemon application timestamp for the early merge"
  );
});

test("missing plan, inventory, copy, check or cross-issue evidence is UNKNOWN, not a verdict", () => {
  const noPlan = joined();
  noPlan.plan = {};
  unknown("run-1", noPlan, "no registered plan tasks");
  const noInventory = joined() as Record<string, unknown>;
  noInventory.merges = undefined;
  unknown("run-1", noInventory, "missing GitHub merge inventory");
  const noCopies = joined() as Record<string, unknown>;
  noCopies.copies = {};
  unknown("run-1", noCopies, "missing independent working-copy receipts");
  const noChecks = joined() as Record<string, unknown>;
  noChecks.checks = undefined;
  unknown("run-1", noChecks, "missing post-merge check evidence");
  const noCross = several() as Record<string, unknown>;
  noCross.crossNeed = undefined;
  unknown("run-2", noCross, "missing cross-issue need evidence");
  const noInput = several();
  noInput.prHeads = { early: [6], finish: [7] };
  unknown("run-2", noInput, "missing non-merging task pull request inventory");
});

test("a step run again after a return is judged at its latest attempt", () => {
  const rerun = joined();
  const left = rerun.steps.tasks[0].steps[0];
  rerun.steps.tasks[0].steps = [
    { ...left, id: "left-step-1-a1", attempt: 1, started_at: at(1), ended_at: at(2) },
    { ...left, id: "left-step-1-a2", attempt: 2, started_at: at(3), ended_at: at(6) },
  ];
  expect(invoke("run-1", rerun).status).toBe(0);
  const failedAgain = structuredClone(rerun);
  failedAgain.steps.tasks[0].steps[1].result = "failed";
  rejects(
    "run-1",
    failedAgain,
    "expected one passed step left:1 at its latest attempt; observed 0"
  );
});

test("the judge refuses each kind of defective step record", () => {
  const repeated = joined();
  repeated.steps.tasks[1].steps[0].id = repeated.steps.tasks[0].steps[0].id;
  rejects("run-1", repeated, "invalid or repeated Dispatch step identity");
  const stranger = joined();
  stranger.steps.tasks.push({
    task: "other",
    steps: [run("other", 1, "implementer", 1, 2, sha("a"))],
  });
  rejects("run-1", stranger, "unexpected recorded task other");
  const role = joined();
  role.steps.tasks[0].steps[0].role = "reviewer";
  rejects("run-1", role, "wrong role at left:1: reviewer, expected implementer");
  const anonymous = joined();
  anonymous.steps.tasks[0].steps[0].session = "";
  rejects("run-1", anonymous, "missing agent, session, model or result at left:1");
  const instant = joined();
  instant.steps.tasks[0].steps[0].ended_at = at(1);
  rejects("run-1", instant, "invalid step interval at left:1");
  const failed = joined();
  failed.steps.tasks[0].steps[0].result = "failed";
  rejects("run-1", failed, "expected one passed step left:1");
  const shared = joined();
  shared.steps.tasks[1].steps[0].session = shared.steps.tasks[0].steps[0].session;
  rejects("run-1", shared, "independent implementation steps share one agent");
});

test("the judge refuses a duplicate or non-default merge, a merge of another task, and one its pull requests lack", () => {
  const twice = joined();
  twice.merges.push({ ...twice.merges[0], base: "legion/TEST-1" });
  rejects("run-1", twice, "duplicate merge or merge into a non-default branch");
  const otherTask = joined();
  otherTask.merges[0].task = "left";
  rejects("run-1", otherTask, "the only merge was not the joined task's");
  const absent = joined();
  absent.prHeads.joined = [];
  rejects("run-1", absent, "joined merge is absent from the branch's pull requests");
  const noFinish = several();
  noFinish.merges[1].task = "input";
  rejects("run-2", noFinish, "expected a merge for early and one for finish");
  const inputPull = several();
  inputPull.prHeads.input = [9];
  rejects("run-2", inputPull, "non-merging task opened a pull request");
});

test("the judge refuses a close before a retro or a merge step, a check out of order, and an early cross-issue need", () => {
  const noRetro = joined();
  noRetro.steps.tasks[2].steps.splice(3, 1);
  rejects("run-1", noRetro, "joined has no unique retro for pull request 7");
  const lateRetro = joined();
  lateRetro.steps.tasks[2].steps[3].ended_at = at(22);
  rejects("run-1", lateRetro, "closed before joined retro ended");
  const lateMerge = joined();
  lateMerge.steps.tasks[2].steps[4].ended_at = at(22);
  rejects("run-1", lateMerge, "closed before joined merge ended");
  const lateCheck = joined();
  lateCheck.checks[0].passed = at(22);
  rejects("run-1", lateCheck, "joined check and issue close are out of order");
  const earlyCheck = joined();
  earlyCheck.checks[0].opened = at(16);
  rejects("run-1", earlyCheck, "joined check and issue close are out of order");
  const earlyNeed = several();
  earlyNeed.crossNeed.satisfied = at(11);
  rejects("run-2", earlyNeed, "finish started before the cross-issue need was satisfied");
});
