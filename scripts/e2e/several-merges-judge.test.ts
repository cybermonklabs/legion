import { expect, test } from "bun:test";
import assert from "node:assert/strict";
import { type Evidence, judge, Unknown } from "./several-merges-judge";

function capture(): Evidence {
  const issue = "SNEXAMPLE1-1";
  const repo = "example/widgets";
  const at = (second: string) => `2026-12-22T16:10:${second}Z`;
  return {
    issue,
    defaultBranch: "main",
    status: "done",
    doneAt: at("59"),
    close: [
      { actor: { kind: "session", id: "legion-daemon:SNEXAMPLE1", proven: true }, at: at("59") },
    ],
    pullCount: 2,
    steps: [
      ["left", "step", "implementer", 21, "01", "04"],
      ["left", "step", "reviewer", 21, "05", "10"],
      ["left", "merge", "merger", 21, "11", "22"],
      ["left", "retro", "implementer", 21, "11", "23"],
      ["right", "step", "implementer", 22, "02", "25"],
      ["right", "step", "reviewer", 22, "26", "36"],
      ["right", "merge", "merger", 22, "37", "42"],
      ["right", "retro", "implementer", 22, "37", "44"],
      ["follow", "step", "follow-check", null, "25", "52"],
    ].map(([task, kind, role, pull, start, end], i) => ({
      id: `step-${i}`,
      session: `agent-${i}`,
      task: String(task),
      kind: String(kind),
      role: String(role),
      result: "passed",
      repo,
      started_at: at(String(start)),
      ended_at: at(String(end)),
      pull_request: typeof pull === "number" ? pull : null,
    })),
    merges: [
      {
        number: 21,
        task: "left",
        mergedAt: at("20"),
        base: "main",
        paths: [`runs/${issue}/left.txt`],
        mergeCommit: "a".repeat(40),
        ci: [{ name: "gate", id: 201, completedAt: at("08"), conclusion: "success" }],
      },
      {
        number: 22,
        task: "right",
        mergedAt: at("41"),
        base: "main",
        paths: [`runs/${issue}/right.txt`],
        mergeCommit: "b".repeat(40),
        ci: [{ name: "gate", id: 202, completedAt: at("29"), conclusion: "success" }],
      },
    ],
    mergedOnDefault: ["a".repeat(40), "b".repeat(40)],
    checks: [
      {
        check: "files-on-main",
        answer: "yes",
        passedAt: at("55"),
        commit: "b".repeat(40),
        results: [
          { id: "left-files", verdict: "pass", created_at: at("33"), commit_sha: "a".repeat(40) },
          { id: "right-files", verdict: "pass", created_at: at("55"), commit_sha: "b".repeat(40) },
        ],
      },
    ],
  };
}

test("accepts two independent deliveries, with the dependent and the check before automatic close", () => {
  expect(() => judge(capture())).not.toThrow();
});

test("rejects a one-merge observation without disturbing the other evidence", () => {
  const e = capture();
  expect(() => judge({ ...e, merges: e.merges.slice(0, 1) })).toThrow();
});

test("rejects a right task that was not running when left merged", () => {
  const e = capture();
  const right = e.steps.find(
    (s) => s.task === "right" && s.role === "implementer" && s.kind === "step"
  );
  assert.ok(right);
  right.started_at = "2026-12-22T16:10:21Z";
  expect(() => judge(e)).toThrow();
});

test("rejects a dependent that started before its need merged", () => {
  const e = capture();
  const follow = e.steps.find((s) => s.task === "follow");
  assert.ok(follow);
  follow.started_at = "2026-12-22T16:10:19Z";
  expect(() => judge(e)).toThrow();
});

test("rejects a dependent that starts after the second merge", () => {
  const e = capture();
  const follow = e.steps.find((s) => s.task === "follow");
  assert.ok(follow);
  follow.started_at = "2026-12-22T16:10:42Z";
  expect(() => judge(e)).toThrow();
});

test("cannot infer a task's retro from the other task's passed retro", () => {
  const e = capture();
  expect(() =>
    judge({ ...e, steps: e.steps.filter((s) => s.task !== "right" || s.kind !== "retro") })
  ).toThrow(Unknown);
});

test("rejects manual close and a close that precedes the standing pass", () => {
  const e = capture();
  const manual = { at: e.doneAt, actor: { kind: "user", id: "operator" } };
  expect(() => judge({ ...e, close: [manual] })).toThrow();
  const early = "2026-12-22T16:10:54Z";
  const [close] = e.close;
  assert.ok(close);
  expect(() => judge({ ...e, doneAt: early, close: [{ ...close, at: early }] })).toThrow();
});

test("does not accept a missing check observation", () => {
  expect(() => judge({ ...capture(), checks: [] })).toThrow(Unknown);
});

test.each([
  ["missing", []],
  [
    "recorded at the wrong commit",
    [
      {
        id: "left-files",
        verdict: "pass",
        created_at: "2026-12-22T16:10:33Z",
        commit_sha: "c".repeat(40),
      },
    ],
  ],
])("rejects a standing right pass when the left result is %s", (_fault, leftResults) => {
  const e = capture();
  const [files] = e.checks;
  assert.ok(files);
  files.results = [
    ...leftResults,
    ...files.results.filter((result) => result.id === "right-files"),
  ];
  expect(() => judge(e)).toThrow(Unknown);
});

test("rejects a default-branch merge before its required GitHub check completed", () => {
  const e = capture();
  const gate = e.merges[0]?.ci[0];
  assert.ok(gate);
  gate.completedAt = "2026-12-22T16:10:21Z";
  expect(() => judge(e)).toThrow();
});

test("rejects close while the last non-merging task is still running", () => {
  const e = capture();
  const follow = e.steps.find((s) => s.task === "follow");
  assert.ok(follow);
  follow.ended_at = "2026-12-22T16:11:00Z";
  expect(() => judge(e)).toThrow();
});
