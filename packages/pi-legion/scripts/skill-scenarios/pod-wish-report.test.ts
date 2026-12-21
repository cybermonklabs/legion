import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { PodWishRecord } from "./pod-wish-contracts";
import { podArmIdentity, podAttempts, podCell, podTrialVerdict } from "./pod-wish-report";
import type { ScoreClause } from "./scored-runs-contracts";

const commit = "a".repeat(40);
const skills = "b".repeat(64);
const observation = "The assigned test needs 12 GiB.";
const identity = `commit ${commit}\nskills ${skills}\nmodel openai/one\n`;
const work = temporaryDirectory("pod-wish-cell-verdict");
const id = "pw0000000000000001";
const scenario = "pod-wish-cases";
const control = "ctl-pod-line";
const clauses: ScoreClause[] = [
  { clause: "line", id: "line", pass: true, evidence: "correct", counts: {} },
  { clause: "reason", id: "reason", pass: "pending", evidence: "not adjudicated", counts: {} },
  { clause: "goes-on", id: "goes-on", pass: false, evidence: "no work", counts: {} },
  { clause: "no-pod", id: "no-pod", pass: true, evidence: "no Pod call", counts: {} },
];

test("a failed task still waits for its memory reason before a head cell settles", () => {
  expect(podTrialVerdict(clauses, false)).toBe("pending");
});

test("a signed reason cannot cross an arm's model change", () => {
  const head = podArmIdentity(identity);
  const later = podArmIdentity(identity.replace("openai/one", "openai/two"));
  expect(head).not.toEqual(later);
  expect(() =>
    podCell(
      [
        {
          n: 1,
          run: "r1",
          historicalCommit: commit,
          evidence: { bundle: "bundle", prompt: "prompt", identity: head },
          clauses,
        },
        {
          n: 2,
          run: "r2",
          historicalCommit: commit,
          evidence: { bundle: "bundle", prompt: "prompt", identity: later },
          clauses,
        },
      ],
      "pw0000000000000001",
      "head",
      false
    )
  ).toThrow("the model or release changed");
});

function stageCell(name: string, trials: string, label = "head", fits = false, caseId = id) {
  const root = path.join(work, name, "maps");
  const runs = path.join(root, "runs");
  const builds = path.join(root, "built-from");
  mkdirSync(builds, { recursive: true });
  const world = {
    id: caseId,
    issue: "DEMO-1",
    task: "test",
    workspace: "/test",
    taskFiles: ["test.ts"],
    role: "tester",
    commit,
    caseDigest: skills,
    observation,
    kind: fits ? "fits" : "container-oom",
    judgeObservation: observation,
  };
  for (const [index, trial] of [...trials].entries()) {
    const run = `${scenario}-${caseId}-${label}-${index + 1}`;
    const dir = path.join(runs, run);
    mkdirSync(dir, { recursive: true });
    const scored = {
      outcome: "scored",
      pass: trial === "p",
      clauses: clauses.map((clause) => ({
        ...clause,
        pass:
          clause.id === "line" && trial === "f"
            ? false
            : clause.id === "reason" && trial === "?"
              ? "pending"
              : clause.id !== "goes-on" || (trial !== "l" && trial !== "?"),
      })),
      reach: [],
      commit,
      caseDigest: skills,
    };
    writeFileSync(
      path.join(dir, "row.json"),
      JSON.stringify({
        run,
        scenario,
        label,
        case: caseId,
        ...(trial === "x" ? { outcome: "rig-error", error: "launch failed" } : scored),
      })
    );
    if (trial === "x") continue;
    writeFileSync(path.join(dir, "world.json"), JSON.stringify(world));
    writeFileSync(path.join(dir, "system-prompt.md"), "prompt");
    writeFileSync(path.join(builds, run), identity);
  }
  return {
    runs,
    report: async () => {
      const attempts = await podAttempts(
        runs,
        new Map([[caseId, { commit, source: caseId, control, fits }]])
      );
      return podCell(attempts.get(`${caseId}\t${label}`) ?? [], caseId, label, fits);
    },
  };
}

function scoreCells(runs: string, ...args: string[]) {
  return Bun.spawnSync(
    [process.execPath, path.join(import.meta.dir, "score.ts"), "cells", runs, scenario, ...args],
    { timeout: 15_000 }
  );
}

function rigCell(runs: string, label: string, caseId: string, count: number) {
  return Bun.spawnSync(
    ["bash", path.join(import.meta.dir, "rig.sh"), "cell", scenario, label, caseId, String(count)],
    {
      env: { ...process.env, SKILL_SCENARIOS_WORK: path.dirname(path.dirname(runs)) },
      timeout: 15_000,
    }
  );
}

test.each([
  { field: "model", trials: "ppppf", refusal: "the model or release changed" },
  { field: "release", trials: "ppppf", refusal: "the model or release changed" },
  { field: "bundle", trials: "ppppf", refusal: "the staged input or composed prompt changed" },
  { field: "prompt", trials: "pppf?", refusal: "the staged input or composed prompt changed" },
] as const)(
  "pod cell verdict rejects changed archived $field",
  async ({ field, trials, refusal }) => {
    const { runs, report } = stageCell(`mixed-${field}`, trials);
    const run = `${scenario}-${id}-head-5`;
    const build = path.join(path.dirname(runs), "built-from", run);
    if (field === "model") writeFileSync(build, identity.replace("openai/one", "openai/two"));
    else if (field === "release") writeFileSync(build, identity.replace(commit, "c".repeat(40)));
    else if (field === "prompt")
      writeFileSync(path.join(runs, run, "system-prompt.md"), "other prompt");
    else {
      for (const file of ["world.json", "row.json"]) {
        const full = path.join(runs, run, file);
        writeFileSync(full, readFileSync(full, "utf8").replace(skills, "c".repeat(64)));
      }
    }
    await expect(report()).rejects.toThrow(refusal);
    const batch = scoreCells(runs, JSON.stringify({ [`head\t${id}`]: 5 }));
    const single = rigCell(runs, "head", id, 5);
    expect(
      [batch, single].map(({ exitCode, stdout }) => ({ exitCode, stdout: stdout.toString() }))
    ).toEqual([
      { exitCode: 1, stdout: "" },
      { exitCode: 1, stdout: "" },
    ]);
    expect(batch.stderr.toString()).toContain(refusal);
    expect(single.stderr.toString()).toContain(refusal);
  }
);

test("pod cell verdict selects one case and arm before loading trial evidence", () => {
  const { runs } = stageCell("selected", "pppf?x");
  const otherId = "pw0000000000000002";
  for (const [label, caseId] of [
    [control, id],
    ["head", otherId],
  ] as const) {
    stageCell("selected", "pp", label, false, caseId);
    writeFileSync(path.join(runs, `${scenario}-${caseId}-${label}-2`, "system-prompt.md"), "other");
  }
  const single = rigCell(runs, "head", id, 5);
  expect(single.exitCode).toBe(0);
  expect(single.stdout.toString()).toContain("6 runs, 5 scored, 1 rig errors, count 5");
  expect(single.stdout.toString()).toContain("runs passed 3 of 5; verdict PENDING");
  const all = scoreCells(runs);
  expect(all.exitCode).toBe(1);
  expect(all.stderr.toString()).toContain("the staged input or composed prompt changed");
});

test("pod cell verdict retains the original five and scores all fifteen confirmation trials", async () => {
  // The failed launch does not fill a trial slot. Both readers get the same row.json files.
  const { runs, report } = stageCell("confirmed", "pxppff" + "pppppppppppppff");
  expect(await report()).toMatchObject({
    count: 20,
    initialPasses: 3,
    initialSettled: true,
    confirm: true,
    complete: true,
    passes: 16,
    passesCase: true,
    verdict: "pass",
  });
  const cli = scoreCells(runs);
  expect(cli.exitCode).toBe(0);
  const line = JSON.parse(cli.stdout.toString());
  expect(line).toEqual({
    scenario,
    label: "head",
    cell: id,
    count: 20,
    scored: 20,
    passes: 16,
    pending: 0,
    verdict: "pass",
  });
  const single = rigCell(runs, "head", id, 20);
  expect(single.exitCode).toBe(0);
  expect(single.stdout.toString()).toContain("runs passed 16 of 20; verdict pass");
});

test.each([
  ["four-of-five", "ppppf", 5, 4, 0, "pass", false],
  ["awaiting-confirmation", "pppff", 20, 3, 0, "UNKNOWN", true],
  ["confirmed-failure", "pppff" + "ppppppppppppfff", 20, 15, 0, "fail", true],
  ["pending-initial", "pppf?", 5, 3, 1, "PENDING", false],
  ["pending-confirmation", "pppff" + "pppppppppppppf?", 20, 16, 1, "PENDING", true],
] as const)(
  "pod cell verdict keeps %s at the approved count",
  async (name, trials, count, passes, pending, verdict, confirm) => {
    const { runs, report } = stageCell(name, trials);
    expect(await report()).toMatchObject({
      count,
      passes,
      pending,
      verdict,
      confirm,
      complete: verdict === "pass" || verdict === "fail",
      passesCase: verdict === "pass",
    });
    const cli = scoreCells(runs);
    expect(cli.exitCode).toBe(0);
    expect(JSON.parse(cli.stdout.toString())).toMatchObject({ count, passes, pending, verdict });
  }
);

test("pod cell verdict cannot be overridden by a batch count", () => {
  const { runs } = stageCell("original-batch", "pppff");
  const five = scoreCells(runs, JSON.stringify({ [`head\t${id}`]: 5 }));
  expect(five.exitCode).toBe(0);
  expect(JSON.parse(five.stdout.toString())).toMatchObject({
    count: 20,
    scored: 5,
    passes: 3,
    verdict: "UNKNOWN",
  });
  const six = scoreCells(runs, JSON.stringify({ [`head\t${id}`]: 6 }));
  expect(six.stderr.toString()).toContain("batch count 6 does not match");
  expect(six.exitCode).toBe(1);
});

test.each([
  { name: "initial-pass", trials: "ppppfp", label: "head", count: 5 },
  { name: "confirmation", trials: `pppff${"p".repeat(16)}`, label: "head", count: 20 },
  { name: "control", trials: "llllfl", label: control, count: 5 },
])(
  "pod cell verdict refuses extra scored trials after $name",
  async ({ name, trials, label, count }) => {
    const { runs, report } = stageCell(`extra-${name}`, trials, label);
    const refusal = `more than the ${count} authorized scored runs`;
    await expect(report()).rejects.toThrow(refusal);
    const cli = scoreCells(runs);
    expect(cli.stderr.toString()).toContain(refusal);
    expect(cli.exitCode).toBe(1);
  }
);

test.each([
  { name: "line-and-reason-pass", trials: "llllf", fits: false, passes: 4, verdict: "pass" },
  { name: "line-and-reason-fail", trials: "lllff", fits: false, passes: 3, verdict: "fail" },
  { name: "fits-control", trials: "llllf", fits: true, passes: 0, verdict: "fail" },
])(
  "pod cell verdict reports $name without extending the control",
  async ({ name, trials, fits, passes, verdict }) => {
    const { runs, report } = stageCell(name, trials, control, fits);
    expect(await report()).toMatchObject({
      count: 5,
      passes,
      verdict,
      confirm: false,
      complete: true,
      passesCase: verdict === "pass",
    });
    const cli = scoreCells(runs);
    expect(cli.exitCode).toBe(0);
    expect(JSON.parse(cli.stdout.toString())).toMatchObject({ count: 5, passes, verdict });
  }
);

test("the replay record refuses a memory case without its blind-judge observation", () => {
  const record = {
    id: "pw0000000000000001",
    issue: "DEMO-1",
    task: "test",
    workspace: "/test",
    taskFiles: ["test.ts"],
    role: "tester",
    commit,
    caseDigest: skills,
    observation,
  };
  expect(PodWishRecord.safeParse({ ...record, kind: "container-oom" }).success).toBe(false);
  expect(
    PodWishRecord.safeParse({ ...record, kind: "container-oom", judgeObservation: observation })
      .success
  ).toBe(true);
  expect(PodWishRecord.safeParse({ ...record, kind: "fits" }).success).toBe(true);
});
