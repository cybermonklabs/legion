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

test("GitHub merge time cannot stand in for the daemon applying the early merge", () => {
  const evidence = several();
  evidence.merges[0].appliedAt = undefined;
  const result = invoke("run-2", evidence);
  expect(result.status).toBe(2);
  expect(result.text).toContain(
    "UNKNOWN: missing daemon application timestamp for the early merge"
  );
});
