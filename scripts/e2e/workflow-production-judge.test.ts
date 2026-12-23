import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const judge = join(import.meta.dir, "workflow-production-judge.ts");
const makeDirectory = temporaryDirectories("workflow-production-judge-test");
const adopted = "WP123-1";
const enclosing = "WP123-2";
const at = (seconds: number) => new Date(seconds * 1000).toISOString();
type Operation = "take-in" | "takeover" | "subset";

function put(directory: string, name: string, value: unknown): void {
  const file = join(directory, name);
  mkdirSync(dirname(file), { recursive: true });
  writeFileSync(file, JSON.stringify(value));
}

const subsetReceipt = {
  operation: "op-example",
  session: "parent-architect",
  tree: enclosing,
  block_ids: ["WP123-1/plan-md#readers@1"],
  generation: 7,
};
const subsetBinding = {
  operation: "op-example",
  issue: adopted,
  tree: enclosing,
  generation: 7,
  block: "WP123-1/plan-md#readers@1",
  task: "readers",
  step: 1,
  role: "implementer",
  agent: "implementer-2",
  agent_key: "claim/op-example/implementer/key/k",
};
const subsetTesterBinding = {
  ...subsetBinding,
  step: 2,
  role: "tester",
  agent: "tester-4",
  agent_key: "claim/op-example/tester/block/WP123-1/plan-md#readers@1/2",
};
const subsetPlan = [
  { step: 1, name: "implementer:k", state: "not started" },
  { step: 2, name: "tester", state: "not started" },
];

function capture(operation: Operation, omit?: string): string {
  const directory = makeDirectory(operation);
  const subset = operation === "subset";
  const takeover = operation === "takeover";
  const parentBefore = subset ? enclosing : null;
  const receiptAt = 3;
  const run = {
    project: "WP123",
    operation,
    adopted,
    enclosing,
    filed: [adopted, enclosing],
    ...(subset ? { claimed: ["readers"] } : {}),
  };
  const receipt = {
    type: "issue.updated",
    issue_key: adopted,
    created_at: at(receiptAt),
    payload: {
      taken_in: {
        kind: operation === "take-in" ? "take_in" : operation,
        operation: "op-example",
        session: "parent-architect",
        tree: enclosing,
        ...(takeover ? { issues: [adopted] } : {}),
      },
    },
  };
  const status = (issue: string, value: string, second: number) => ({
    issue_key: issue,
    type: value === "done" ? "issue.closed" : "issue.updated",
    payload: { changed: ["status"], status: value },
    created_at: at(second),
  });
  const reader = {
    id: "step-reader",
    issue: adopted,
    task: "readers",
    step: 1,
    kind: "step",
    role: "implementer",
    session: subset ? "contributing-worker" : "source-worker",
    agent: subset ? "legion-wp123-wp123-1-implementer-2" : "legion-source-worker",
    attempt: 1,
    generation: 7,
    started_at: at(takeover ? 2 : 4),
    ended_at: at(5),
    end_commit: "reader-commit",
    result: "passed",
  };
  const readerTest = {
    ...reader,
    id: "step-reader-test",
    step: 2,
    role: "tester",
    session: "contributing-tester",
    agent: "legion-wp123-wp123-1-tester-4",
    started_at: at(5),
    ended_at: at(6),
  };
  const writer = {
    ...reader,
    id: "step-writer",
    task: "writers",
    agent: "legion-writer",
    session: "writer-worker",
    started_at: at(4),
    ended_at: at(6),
    end_commit: "writer-commit",
  };
  const merge = {
    ...writer,
    id: "step-merge",
    step: 0,
    kind: "merge",
    role: "merger",
    started_at: at(7),
    ended_at: at(8),
  };
  const task = (
    id: string,
    steps: (Omit<typeof reader, "ended_at"> & { ended_at: string | null })[]
  ) => ({
    task: id,
    planned: [{ name: "implementer" }],
    steps,
  });
  const tasks = [
    subset
      ? {
          ...task("readers", [reader, readerTest]),
          planned: subsetPlan.map((step) => ({ ...step, state: "passed" })),
        }
      : task("readers", [reader]),
    task("writers", [writer, merge]),
  ];
  const summaries = [
    { key: adopted, title: "Original work" },
    { key: enclosing, title: "Enclosing work" },
  ];
  const sessions = {
    [enclosing]: ["parent-architect"],
    [adopted]: subset || takeover ? ["source-architect"] : [],
  };
  const ownPass = {
    id: "verification-result",
    issue_key: adopted,
    verdict: "pass",
    created_at: at(9),
    commit_stands: { answer: "at_basis" },
  };
  const state = {
    issues: {
      [enclosing]: {
        closeWait: takeover ? null : { openChildren: [{ key: adopted, status: "in_progress" }] },
      },
      [adopted]: {
        tree: subset ? adopted : enclosing,
        tasks: [{ id: "readers" }, { id: "writers" }],
      },
    },
  };
  const active = status(adopted, "in_progress", 1);
  const files = {
    "run.json": run,
    [`before/${adopted}/issue.json`]: { key: adopted, parent: parentBefore },
    [`before/${adopted}/events.json`]: [active],
    [`before/${adopted}/steps.json`]: {
      issue: adopted,
      tasks: takeover
        ? [task("readers", [{ ...reader, ended_at: null, result: "" }])]
        : subset
          ? [{ task: "readers", planned: subsetPlan, steps: [] }]
          : [],
    },
    "before/architect-sessions.json": sessions,
    "transition/architect-sessions.json": sessions,
    "transition/state.json": state,
    [`transition/${adopted}/events.json`]: subset ? [active] : [active, receipt],
    "end/state.json": state,
    "end/issues.json": summaries,
    "end/architect-sessions.json": sessions,
    "end/claims.json": {
      claims: takeover
        ? [{ issue: adopted, role: "architect", session: "source-architect", state: "retired" }]
        : [],
    },
    "end/operations.json": takeover
      ? [
          {
            op: "acknowledge_takeover",
            arguments: { issue: adopted, operation: "op-example" },
            session: "source-architect",
            result: JSON.stringify({ operation: "op-example", state: "acknowledged" }),
          },
        ]
      : [],
    ...(takeover
      ? {
          "end/takeover-records.json": [
            {
              operation: "op-example",
              issue: adopted,
              tree: enclosing,
              session: "parent-architect",
              state: "taken",
              acknowledged: ["source-architect"],
            },
          ],
        }
      : {}),
    ...(subset
      ? {
          "before/subset-receipts.json": [],
          "end/subset-receipts.json": [
            {
              issue_key: adopted,
              created_at: at(receiptAt),
              receipt: subsetReceipt,
            },
          ],
          "end/subset-agent-bindings.json": [subsetBinding, subsetTesterBinding],
        }
      : {}),
    "end/pulls.json": [
      {
        number: 21,
        base: "main",
        head: `legion/${adopted}.writers`,
        merged: true,
        commits: ["reader-commit"],
      },
    ],
    [`end/${adopted}/issue.json`]: { key: adopted, parent: enclosing, status: "done" },
    [`end/${adopted}/events.json`]: subset
      ? [active, status(adopted, "done", 10)]
      : [active, receipt, status(adopted, "done", 10)],
    [`end/${adopted}/steps.json`]: { issue: adopted, tasks },
    [`end/${adopted}/results.json`]: {
      issue: adopted,
      checks: [
        {
          block_id: "check-merged-work",
          issue_key: adopted,
          pass_stands: subset
            ? { answer: "yes", subjects: [{ answer: "yes", results: [ownPass.id] }] }
            : { answer: "yes", results: [ownPass.id], subjects: [] },
          results: [ownPass],
        },
      ],
    },
    [`end/${enclosing}/issue.json`]: {
      key: enclosing,
      status: "done",
      children: [{ key: adopted, status: "done" }],
    },
    [`end/${enclosing}/events.json`]: [status(enclosing, "done", 11)],
    [`end/${enclosing}/steps.json`]: { issue: enclosing, tasks: [task("orchestrate", [])] },
  };
  for (const [name, value] of Object.entries(files)) {
    if (name !== omit) put(directory, name, value);
  }
  return directory;
}

function runJudge(directory: string, ...args: string[]) {
  const run = Bun.spawnSync([process.execPath, judge, "--capture", directory, ...args]);
  return { status: run.exitCode, stdout: run.stdout.toString(), stderr: run.stderr.toString() };
}

const checks = [
  "operation-receipt",
  "ownership",
  "no-copy",
  "attempts-retained",
  "executes-once",
  "who-ran-it",
  "merged",
  "verified",
  "enclosing-waited",
  "views",
];

for (const [operation, attemptCheck] of [
  ["take-in", "executes-once"],
  ["takeover", "attempts-retained"],
  ["subset", "who-ran-it"],
] as const) {
  for (const [control, check] of [
    ["missing-claim", "operation-receipt"],
    ["new-attempt", attemptCheck],
    ["unrelated-pass", "verified"],
  ]) {
    test(`${operation}: ${control} fails ${check} without editing the capture`, () => {
      const directory = capture(operation);
      const controlled = runJudge(directory, "--control", control);
      expect(controlled.stdout).toContain(`FAIL ${check}:`);
      expect(controlled.stdout.trimEnd().split("\n").at(-1)).toStartWith("judge: FAIL (");
      expect(controlled.status).toBe(1);
      const normal = runJudge(directory);
      expect(normal.stdout).toEndWith("judge: PASS\n");
      expect(normal.status).toBe(0);
    });
  }

  test(`${operation}: good capture passes all applicable checks`, () => {
    const run = runJudge(capture(operation));
    const passed = run.stdout.split("\n").filter((line) => line.startsWith("ok "));
    const expected = operation === "subset" ? [...checks, "source-open"] : checks;
    expect(passed).toEqual(expected.map((check) => `ok ${check}`));
    expect(run.stdout).toEndWith("judge: PASS\n");
    expect(run.status).toBe(0);
  });
}

test("subset: a different assigned agent does not match Dispatch's started step", () => {
  const directory = capture("subset");
  put(directory, "end/subset-agent-bindings.json", [
    { ...subsetBinding, agent: "implementer-3" },
    subsetTesterBinding,
  ]);
  const run = runJudge(directory);
  expect(run.stdout).toContain("FAIL who-ran-it:");
  expect(run.status).toBe(1);
});

test("the rehearsal stops only on the repository_unreadable wait for its actual merge", () => {
  const directory = capture("takeover");
  const close = {
    tree: enclosing,
    phase: "verifying",
    tasks: [{ id: "readers" }, { id: "writers" }],
    closeWait: {
      production: { merge: "merge-1" },
      unread: {
        cause:
          "the read has a check whose basis does not count for recorded merge commit merge-1. Dispatch said:\n- rule-13-numbered: repository_unreadable\n- third-reader-named: repository_unreadable",
      },
    },
  };
  const parentState = { tree: enclosing, closeWait: { beneath: [{ key: adopted }] } };
  put(directory, "transition/state.json", {
    issues: {
      [enclosing]: { tree: enclosing },
      [adopted]: { tree: adopted, tasks: close.tasks },
    },
  });
  put(directory, "end/state.json", { issues: { [adopted]: close, [enclosing]: parentState } });
  put(directory, `end/${adopted}/issue.json`, {
    key: adopted,
    parent: enclosing,
    status: "testing",
  });
  put(directory, `end/${enclosing}/issue.json`, {
    key: enclosing,
    status: "in_progress",
    children: [{ key: adopted, status: "testing" }],
  });
  put(directory, `end/${adopted}/events.json`, [
    {
      issue_key: adopted,
      type: "issue.updated",
      created_at: at(3),
      payload: {
        taken_in: {
          kind: "takeover",
          operation: "op-example",
          session: "parent-architect",
          tree: enclosing,
          issues: [adopted],
        },
      },
    },
  ]);
  put(directory, `end/${enclosing}/events.json`, []);
  put(directory, "end/pulls.json", [
    {
      number: 21,
      base: "main",
      head: `legion/${adopted}.writers`,
      merged: true,
      head_sha: "tested-head",
      merge_commit_sha: "merge-1",
    },
  ]);
  put(directory, `end/${adopted}/results.json`, {
    issue: adopted,
    checks: ["rule-13-numbered", "third-reader-named"].map((id) => ({
      block_id: id,
      issue_key: adopted,
      results: [{ issue_key: adopted, role: "tester", verdict: "pass", commit_sha: "tested-head" }],
    })),
  });
  const passed = runJudge(directory, "--rehearsal");
  expect(passed.status).toBe(0);
  expect(passed.stdout).toContain("ok repository-unreadable");
  expect(passed.stdout).not.toContain("ok verified");
  const unrelated = runJudge(directory, "--rehearsal", "--control", "unrelated-pass");
  expect(unrelated.status).toBe(1);
  expect(unrelated.stdout).toContain("FAIL repository-unreadable:");
  expect(unrelated.stdout).toContain("has no tester pass for rule-13-numbered");
  const identity = runJudge(directory, "--identity-control");
  expect(identity.status).toBe(0);
  expect(JSON.parse(identity.stdout)).toMatchObject({
    control: "identity",
    complete: true,
    mutations: {
      "copied-work": expect.stringContaining(`${adopted}0, not ${adopted}`),
      "unverified-close": "an issue closed before its verification stood",
    },
  });
  put(directory, `end/${adopted}/issue.json`, {
    key: adopted,
    parent: enclosing,
    status: "done",
  });
  const alreadyClosed = runJudge(directory, "--identity-control");
  expect(alreadyClosed.status).toBe(2);
  expect(alreadyClosed.stderr).toContain("closed before its verification stood");
  put(directory, `end/${adopted}/issue.json`, {
    key: adopted,
    parent: enclosing,
    status: "testing",
  });
  put(directory, "end/state.json", {
    issues: { [adopted]: { ...close, tree: adopted }, [enclosing]: parentState },
  });
  expect(runJudge(directory, "--rehearsal").stdout).toContain("FAIL views:");
  close.closeWait.production.merge = "unrelated-merge";
  put(directory, "end/state.json", { issues: { [adopted]: close, [enclosing]: parentState } });
  const wrongMerge = runJudge(directory, "--rehearsal");
  expect(wrongMerge.status).toBe(1);
  expect(wrongMerge.stdout).toContain("FAIL repository-unreadable:");
});

test("take-in rehearsal proves the architect was refused and the person released the planned child", () => {
  const directory = capture("take-in");
  put(directory, `before/${adopted}/issue.json`, {
    key: adopted,
    parent: null,
    status: "triage",
    created_by: { id: "fixture-person" },
  });
  put(directory, `transition/${adopted}/issue.json`, {
    key: adopted,
    parent: enclosing,
    status: "triage",
    plan_artifact_id: "child-plan",
  });
  put(directory, "transition/state.json", {
    issues: { [adopted]: { tree: enclosing, tasks: [{ id: "readers", state: "waiting" }] } },
  });
  const response = `time=${at(4)} method=PATCH route=/api/v1/issues/{key} path=/api/v1/issues/${adopted} caller=parent-architect status=403 credential=shared-token`;
  put(directory, "transition/child-release-refusal.json", {
    session: "parent-architect",
    response,
  });
  const receipt = {
    type: "issue.updated",
    issue_key: adopted,
    created_at: at(3),
    payload: {
      taken_in: {
        kind: "take_in",
        operation: "op-example",
        session: "parent-architect",
        tree: enclosing,
      },
    },
  };
  put(directory, `transition/${adopted}/events.json`, [receipt]);
  put(directory, "transition/architect-sessions.json", { [enclosing]: ["parent-architect"] });
  const beforeRelease = runJudge(directory, "--take-in-transition");
  expect(beforeRelease.status).toBe(0);
  expect(beforeRelease.stdout).toContain("ok child-release-transition");
  put(directory, "transition/child-release-refusal.json", {
    session: "other-session",
    response,
  });
  const unrelatedRefusal = runJudge(directory, "--take-in-transition");
  expect(unrelatedRefusal.status).toBe(1);
  expect(unrelatedRefusal.stdout).toContain("FAIL child-release-transition:");
  put(directory, "transition/child-release-refusal.json", {
    session: "parent-architect",
    response,
  });
  const release = {
    type: "issue.updated",
    issue_key: adopted,
    created_at: at(5),
    actor: { id: "fixture-person" },
    payload: { changed: ["status"], status: "todo" },
  };
  put(directory, `end/${adopted}/events.json`, [receipt, release]);
  expect(runJudge(directory, "--rehearsal").stdout).toContain("ok child-release");
  put(directory, `end/${adopted}/events.json`, [
    receipt,
    { ...release, actor: { id: "other-session" } },
  ]);
  const otherActor = runJudge(directory, "--rehearsal");
  expect(otherActor.status).toBe(1);
  expect(otherActor.stdout).toContain("FAIL child-release:");
});

test("takeover reads an open step's session from the claim before comparing it to the end", () => {
  const directory = capture("takeover");
  put(directory, `before/${adopted}/steps.json`, {
    issue: adopted,
    tasks: [
      {
        task: "readers",
        steps: [
          {
            id: "step-reader",
            issue: adopted,
            task: "readers",
            step: 1,
            kind: "step",
            role: "implementer",
            attempt: 1,
            generation: 7,
            agent: "legion-source-worker",
            session: "",
            started_at: at(2),
            ended_at: null,
            result: "",
          },
        ],
      },
    ],
  });
  put(directory, "before/claims.json", {
    claims: [{ issue: adopted, token: "legion-source-worker", session: "source-worker" }],
  });
  expect(runJudge(directory).status).toBe(0);
  put(directory, "before/claims.json", {
    claims: [{ issue: adopted, token: "legion-source-worker", session: "replacement-worker" }],
  });
  expect(runJudge(directory).stdout).toContain("FAIL attempts-retained:");
});

for (const [operation, taskId] of [
  ["takeover", "readers"],
  ["subset", "writers"],
] as const) {
  test(`${operation}: cancelling and restarting an open step fails attempts-retained`, async () => {
    type Step = { id: string; role: string; attempt: number } & Record<string, unknown>;
    type Steps = { tasks: { task: string; steps: Step[] }[] };
    const directory = capture(operation);
    const endPath = `end/${adopted}/steps.json`;
    const end: Steps = await Bun.file(join(directory, endPath)).json();
    const task = end.tasks.find((entry) => entry.task === taskId);
    const original = task?.steps.find((step) => step.role === "implementer");
    if (!task || !original) throw new Error(`fixture has no implementer for ${taskId}`);

    if (operation === "subset") {
      // The subset leaves this task with the source. Its worker was already running.
      original.started_at = at(2);
      const beforePath = `before/${adopted}/steps.json`;
      const before: Steps = await Bun.file(join(directory, beforePath)).json();
      const open = { ...original, ended_at: null, end_commit: null, result: "" };
      const previous = before.tasks.find((entry) => entry.task === taskId);
      if (previous) previous.steps.push(open);
      else before.tasks.push({ ...task, steps: [open] });
      put(directory, beforePath, before);
      put(directory, endPath, end);
    }

    expect(runJudge(directory).stdout).toEndWith("judge: PASS\n");

    const expectRetentionFailure = () => {
      put(directory, endPath, end);
      const run = runJudge(directory);
      expect(run.stdout).toEndWith("judge: FAIL (attempts-retained)\n");
      expect(run.status).toBe(1);
    };
    const index = task.steps.indexOf(original);
    const restarted = {
      ...original,
      id: `${original.id}-restart`,
      attempt: original.attempt + 1,
      session: "restarted-worker",
      started_at: at(4.25),
    };
    task.steps[index] = { ...original, ended_at: at(4), end_commit: null, result: "cancelled" };
    task.steps.push(restarted);
    expectRetentionFailure();

    task.steps.pop();
    expectRetentionFailure();

    task.steps[index] = original;
    task.steps.push({
      ...restarted,
      started_at: at(6.25),
      ended_at: at(6.5),
      end_commit: null,
      result: "cancelled",
    });
    expectRetentionFailure();
  });
}

test("a missing end/pulls.json fails merged and names the missing file", () => {
  const run = runJudge(capture("take-in", "end/pulls.json"));
  expect(run.stdout).toContain("FAIL merged: missing end/pulls.json");
  expect(run.stdout).toEndWith("judge: FAIL (merged)\n");
  expect(run.status).toBe(1);
});

test("unknown flags and controls exit 2", () => {
  const directory = capture("take-in");
  for (const args of [["--bad-flag"], ["--control", "bad-control"]]) {
    const run = runJudge(directory, ...args);
    expect(run.status).toBe(2);
    expect(run.stderr).not.toBe("");
  }
});

test("missing run.json and unknown operations exit 2", () => {
  const directory = makeDirectory("bad-run");
  const missing = runJudge(directory);
  expect(missing.status).toBe(2);
  expect(missing.stderr).toContain("run.json");
  put(directory, "run.json", { operation: "not-an-operation", adopted, enclosing });
  const invalid = runJudge(directory);
  expect(invalid.status).toBe(2);
  expect(invalid.stderr).toContain("not-an-operation");
});

test("a standing yes without result IDs fails verified", () => {
  const directory = capture("take-in");
  put(directory, `end/${adopted}/results.json`, {
    issue: adopted,
    checks: [
      {
        block_id: "empty-pass",
        issue_key: adopted,
        pass_stands: { answer: "yes", results: [], subjects: [] },
        results: [{ id: "pass", issue_key: adopted, verdict: "pass", created_at: at(9) }],
      },
    ],
  });
  const run = runJudge(directory);
  expect(run.stdout).toContain("FAIL verified:");
  expect(run.status).toBe(1);
});

test("a pull request for a longer issue key does not count as the adopted issue's merge", () => {
  const directory = capture("take-in");
  put(directory, "end/pulls.json", [
    { number: 22, merged: true, head: `legion/${adopted}0`, base: "main" },
  ]);
  const run = runJudge(directory);
  expect(run.stdout).toContain("FAIL merged:");
  expect(run.status).toBe(1);
});

test("a takeover acknowledgment that refuses the operation fails ownership", () => {
  const directory = capture("takeover");
  put(directory, "end/operations.json", [
    {
      op: "acknowledge_takeover",
      arguments: { issue: adopted, operation: "op-example" },
      session: "source-architect",
      result: "Refused: the old architect cannot transfer the issue.",
    },
  ]);
  const run = runJudge(directory);
  expect(run.stdout).toContain("FAIL ownership:");
  expect(run.status).toBe(1);
});

test("takeover rejects a transcript acknowledgment absent from the daemon's settled record", () => {
  const directory = capture("takeover");
  put(directory, "end/takeover-records.json", [
    {
      operation: "op-example",
      issue: adopted,
      tree: enclosing,
      session: "parent-architect",
      state: "taken",
      acknowledged: ["unrelated-architect"],
    },
  ]);
  const run = runJudge(directory);
  expect(run.stdout).toContain("FAIL ownership:");
  expect(run.stdout).toContain("does not record source-architect's acknowledgment");
  expect(run.status).toBe(1);
});

test("a close wait that does not name the adopted child, and a tree of its own, fail views", () => {
  const directory = capture("takeover");
  put(directory, "transition/state.json", {
    issues: {
      [enclosing]: { closeWait: { openChildren: [] } },
      [adopted]: { tree: adopted, tasks: [{ id: "readers" }, { id: "writers" }] },
    },
  });
  const run = runJudge(directory);
  expect(run.stdout).toContain("FAIL views:");
  expect(run.status).toBe(1);
});

test("the enclosing issue cannot close before the latest pass on the adopted check", () => {
  const directory = capture("take-in");
  const results = [
    { id: "initial-pass", created_at: at(9) },
    { id: "late-pass", created_at: at(12) },
  ].map((result) => ({
    ...result,
    issue_key: adopted,
    verdict: "pass",
    commit_stands: { answer: "at_basis" },
  }));
  put(directory, `end/${adopted}/results.json`, {
    issue: adopted,
    checks: [
      {
        block_id: "check-merged-work",
        issue_key: adopted,
        pass_stands: { answer: "yes", results: ["late-pass"] },
        results,
      },
    ],
  });
  const run = runJudge(directory);
  expect(run.stdout).toContain("FAIL enclosing-waited:");
  expect(run.stdout).toContain("late-pass");
  expect(run.status).toBe(1);
});
