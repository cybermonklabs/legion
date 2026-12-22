import { describe, expect, test } from "bun:test";
import { type Evidence, judge, Unknown } from "./several-merges-judge";

const issue = "SN1-1";
const step = (
  task: string,
  role: string,
  started: string,
  ended: string,
  pr: number | null = null
) => ({
  task,
  role,
  result: "passed",
  started_at: started,
  ended_at: ended,
  pull_request: pr,
});
function run(): Evidence {
  return {
    issue,
    defaultBranch: "main",
    status: "done",
    doneAt: "2026-12-22T07:00:00Z",
    steps: [
      step("left", "implementer", "2026-12-22T06:00:00Z", "2026-12-22T06:05:00Z", 11),
      step("left", "reviewer", "2026-12-22T06:05:00Z", "2026-12-22T06:08:00Z", 11),
      step("right", "implementer", "2026-12-22T06:00:00Z", "2026-12-22T06:06:00Z", 12),
      step("right", "reviewer", "2026-12-22T06:06:00Z", "2026-12-22T06:09:00Z", 12),
      step("combine", "implementer", "2026-12-22T06:20:00Z", "2026-12-22T06:30:00Z", 13),
      step("combine", "reviewer", "2026-12-22T06:30:00Z", "2026-12-22T06:35:00Z", 13),
    ],
    merges: [
      {
        number: 11,
        task: "left",
        mergedAt: "2026-12-22T06:15:00Z",
        base: "main",
        paths: [`runs/${issue}/left.txt`],
      },
      {
        number: 13,
        task: "combine",
        mergedAt: "2026-12-22T06:50:00Z",
        base: "main",
        paths: [`runs/${issue}/combine.txt`, `runs/${issue}/right.txt`],
      },
    ],
    results: [{ check: "files-on-main", result: "pass", at: "2026-12-22T06:55:00Z" }],
  };
}

describe("judge", () => {
  test("two merges, each its task's own, with combine after left's merge, pass", () => {
    expect(judge(run())).toHaveLength(3);
  });

  test("a run whose issue holds no check result is UNKNOWN", () => {
    const e = run();
    e.results = [];
    expect(() => judge(e)).toThrow(Unknown);
  });

  test("a retro Legion opened at the close may end after it", () => {
    const e = run();
    e.steps.push({
      ...e.steps[0],
      kind: "retro",
      role: "architect",
      ended_at: "2026-12-22T07:05:00Z",
    } as (typeof e.steps)[number]);
    expect(judge(e)).toHaveLength(3);
    e.steps.push({
      ...e.steps[0],
      role: "merger",
      ended_at: "2026-12-22T07:05:00Z",
    } as (typeof e.steps)[number]);
    expect(() => judge(e)).toThrow("closed before left's merger ended");
  });

  test("the one-merge control: a run with left's merge alone removed fails", () => {
    const e = run();
    e.merges = e.merges.filter((m) => m.task !== "left");
    expect(() => judge(e)).toThrow("expected two merges");
  });

  test("a run with one merge holding all the work fails", () => {
    const e = run();
    e.merges = e.merges
      .filter((m) => m.task === "combine")
      .map((m) => ({ ...m, paths: [...m.paths, `runs/${issue}/left.txt`] }));
    expect(() => judge(e)).toThrow("expected two merges");
  });

  test("combine starting before left's merge was on main fails", () => {
    const e = run();
    e.steps = e.steps.map((s) =>
      s.task === "combine" && s.role === "implementer"
        ? { ...s, started_at: "2026-12-22T06:10:00Z" }
        : s
    );
    expect(() => judge(e)).toThrow("before left's merge");
  });

  test("left's merge carrying right's work fails", () => {
    const e = run();
    e.merges = e.merges.map((m) =>
      m.task === "left" ? { ...m, paths: [...m.paths, `runs/${issue}/right.txt`] } : m
    );
    expect(() => judge(e)).toThrow("holds other work");
  });

  test("a close before the last merge or a failed check fails", () => {
    const early = run();
    early.doneAt = "2026-12-22T06:40:00Z";
    expect(() => judge(early)).toThrow("closed before #13 merged");
    const failed = run();
    failed.results = [{ check: "k1", result: "fail", at: "2026-12-22T06:55:00Z" }];
    expect(() => judge(failed)).toThrow("check k1 recorded fail");
  });

  test("a run with no step records is UNKNOWN", () => {
    const e = run();
    e.steps = [];
    expect(() => judge(e)).toThrow(Unknown);
  });
});
