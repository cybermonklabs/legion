import { describe, expect, test } from "bun:test";
import {
  checksOf,
  type Evidence,
  judge,
  requireWholeCapture,
  Unknown,
} from "./several-merges-judge";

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
const leftMerge = "a".repeat(40);
const combineHead = "c".repeat(40);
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
        mergeCommit: leftMerge,
        head: "b".repeat(40),
      },
      {
        number: 13,
        task: "combine",
        mergedAt: "2026-12-22T06:50:00Z",
        base: "main",
        paths: [`runs/${issue}/combine.txt`, `runs/${issue}/right.txt`],
        mergeCommit: "d".repeat(40),
        head: combineHead,
      },
    ],
    ancestry: { [`${leftMerge}..${combineHead}`]: true },
    // GitHub's record of the merges onto main (pr_merge activity): left's and combine's.
    mergedOnDefault: [leftMerge, "d".repeat(40)],
    checks: [{ check: "files-on-main", stands: true, passedAt: "2026-12-22T06:55:00Z" }],
  };
}

describe("judge", () => {
  test("two merges, each its task's own, with combine after left's merge, pass", () => {
    expect(judge(run())).toHaveLength(3);
  });

  test("right's pull request that GitHub closed as merged when combine's merge carried its work is no third merge", () => {
    // The daemon joins right's head into combine's branch (the join commit), so combine's merge
    // brings that commit onto main, and GitHub records right's pull request as merged by it.
    const join = "9".repeat(40);
    const e = run();
    e.merges.push({
      number: 12,
      task: "right",
      mergedAt: "2026-12-22T06:50:02Z",
      base: "main",
      paths: [`runs/${issue}/right.txt`],
      mergeCommit: join,
      head: "8".repeat(40),
    });
    e.ancestry = { ...e.ancestry, [`${join}..${combineHead}`]: true };
    const lines = judge(e);
    expect(lines.join("\n")).toContain("#12 of right");
  });

  test("right's pull request merged on its own is a third merge", () => {
    const e = run();
    e.merges.push({
      number: 12,
      task: "right",
      mergedAt: "2026-12-22T06:52:00Z",
      base: "main",
      paths: [`runs/${issue}/right.txt`],
      mergeCommit: "7".repeat(40),
      head: "8".repeat(40),
    });
    e.ancestry = { ...e.ancestry, [`${"7".repeat(40)}..${combineHead}`]: false };
    e.mergedOnDefault = [...(e.mergedOnDefault ?? []), "7".repeat(40)];
    expect(() => judge(e)).toThrow("expected two merges");
  });

  test("right merged on its own in the same second as combine, combine's head holding it, is a third merge", () => {
    // The timestamps tie and combine's head holds right's merge commit, as for a carried merge; the
    // default branch's merge record still names right's merge, so it is a merge of its own.
    const rightMerge = "6".repeat(40);
    const e = run();
    e.merges.push({
      number: 12,
      task: "right",
      mergedAt: "2026-12-22T06:50:00Z",
      base: "main",
      paths: [`runs/${issue}/right.txt`],
      mergeCommit: rightMerge,
      head: "8".repeat(40),
    });
    e.ancestry = { ...e.ancestry, [`${rightMerge}..${combineHead}`]: true };
    e.mergedOnDefault = [...(e.mergedOnDefault ?? []), rightMerge];
    expect(() => judge(e)).toThrow("expected two merges");
  });

  test("a run whose default branch's merge record was not read is UNKNOWN", () => {
    const e = run();
    e.mergedOnDefault = undefined;
    expect(() => judge(e)).toThrow(Unknown);
  });

  test("a third merge the record does not name and no counted merge's head holds is UNKNOWN, not carried", () => {
    const e = run();
    e.merges.push({
      number: 12,
      task: "right",
      mergedAt: "2026-12-22T06:52:00Z",
      base: "main",
      paths: [`runs/${issue}/right.txt`],
      mergeCommit: "5".repeat(40),
      head: "8".repeat(40),
    });
    e.ancestry = { ...e.ancestry, [`${"5".repeat(40)}..${combineHead}`]: false };
    expect(() => judge(e)).toThrow(Unknown);
  });

  test("right landed before combine's merge by a queue or a push, unrecorded and held by combine's head, is a third merge", () => {
    const e = run();
    e.merges.push({
      number: 12,
      task: "right",
      mergedAt: "2026-12-22T06:45:00Z",
      base: "main",
      paths: [`runs/${issue}/right.txt`],
      mergeCommit: "4".repeat(40),
      head: "8".repeat(40),
    });
    e.ancestry = { ...e.ancestry, [`${"4".repeat(40)}..${combineHead}`]: true };
    expect(() => judge(e)).toThrow("expected two merges");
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

  test("two merges that are not left's and combine's own fail", () => {
    const e = run();
    e.merges = e.merges.map((m) => ({ ...m, task: "left" }));
    expect(() => judge(e)).toThrow("the merges are not left's and combine's own");
  });

  test("left's merge carrying right's work fails", () => {
    const e = run();
    e.merges = e.merges.map((m) =>
      m.task === "left" ? { ...m, paths: [...m.paths, `runs/${issue}/right.txt`] } : m
    );
    expect(() => judge(e)).toThrow("holds other work");
  });

  test("combine's merge with a third file, or without right's work, fails", () => {
    for (const paths of [
      [`runs/${issue}/combine.txt`, `runs/${issue}/right.txt`, `runs/${issue}/extra.txt`],
      [`runs/${issue}/combine.txt`],
    ]) {
      const e = run();
      e.merges = e.merges.map((m) => (m.task === "combine" ? { ...m, paths } : m));
      expect(() => judge(e)).toThrow(
        "combine's merge does not hold exactly right's and combine's work"
      );
    }
  });

  test("combine's merged head that does not hold left's merge fails, and an unread compare is UNKNOWN", () => {
    const apart = run();
    apart.ancestry = { [`${leftMerge}..${combineHead}`]: false };
    expect(() => judge(apart)).toThrow("does not hold left's merge");
    const unread = run();
    unread.ancestry = {};
    expect(() => judge(unread)).toThrow(Unknown);
  });

  test("the compare is of the two default-branch merges the judge counts, not of a combine merged into a task branch", () => {
    const e = run();
    // A second combine pull request merged into a task branch, whose head holds left's merge,
    // while the default-branch combine's head does not.
    const taskHead = "e".repeat(40);
    e.merges.push({
      number: 14,
      task: "combine",
      mergedAt: "2026-12-22T06:40:00Z",
      base: `legion/${issue}.combine.join`,
      paths: [`runs/${issue}/combine.txt`],
      mergeCommit: "f".repeat(40),
      head: taskHead,
    });
    e.ancestry = { [`${leftMerge}..${taskHead}`]: true, [`${leftMerge}..${combineHead}`]: false };
    expect(() => judge(e)).toThrow("does not hold left's merge");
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

  test("a run missing a required task's steps fails, whatever the merges say", () => {
    const e = run();
    e.steps = e.steps.filter((s) => s.task !== "right");
    expect(() => judge(e)).toThrow("task right holds no passed implementer step");
    const unpassed = run();
    unpassed.steps = unpassed.steps.map((s) =>
      s.task === "combine" && s.role === "reviewer" ? { ...s, result: "failed" } : s
    );
    expect(() => judge(unpassed)).toThrow("task combine holds no passed reviewer step");
  });

  test("an issue that is not done fails", () => {
    const e = run();
    e.status = "in_progress";
    expect(() => judge(e)).toThrow("the issue is in_progress, not done");
  });

  test("a close before the last merge, before a check passed, or under a check with no standing pass fails", () => {
    const early = run();
    early.doneAt = "2026-12-22T06:40:00Z";
    expect(() => judge(early)).toThrow("closed before #13 merged");
    const beforeCheck = run();
    beforeCheck.checks = [{ check: "k1", stands: true, passedAt: "2026-12-22T07:05:00Z" }];
    expect(() => judge(beforeCheck)).toThrow("the issue closed before check k1 passed");
    const failed = run();
    failed.checks = [{ check: "k1", stands: false, passedAt: undefined }];
    expect(() => judge(failed)).toThrow("check k1 holds no standing pass");
  });

  test("a run whose issue holds no check, or whose standing pass names no result it holds, is UNKNOWN", () => {
    const none = run();
    none.checks = [];
    expect(() => judge(none)).toThrow(Unknown);
    const unnamed = run();
    unnamed.checks = [{ check: "k1", stands: true, passedAt: undefined }];
    expect(() => judge(unnamed)).toThrow(Unknown);
  });

  test("a retro Legion opened at the close may end after it, and another step may not", () => {
    const e = run();
    e.steps.push({
      ...step("left", "architect", "2026-12-22T07:00:00Z", "2026-12-22T07:05:00Z"),
      kind: "retro",
    });
    expect(judge(e)).toHaveLength(3);
    e.steps.push(step("left", "merger", "2026-12-22T06:50:00Z", "2026-12-22T07:05:00Z"));
    expect(() => judge(e)).toThrow("closed before left's merger ended");
  });

  test("a run with no step records is UNKNOWN", () => {
    const e = run();
    e.steps = [];
    expect(() => judge(e)).toThrow(Unknown);
  });
});

describe("order within one millisecond", () => {
  test("a step that ended later in the same millisecond as the close is refused", () => {
    const e = run();
    e.doneAt = "2026-12-22T07:00:00.0001Z";
    e.steps = e.steps.map((s) =>
      s.task === "combine" && s.role === "reviewer"
        ? { ...s, ended_at: "2026-12-22T07:00:00.0005Z" }
        : s
    );
    expect(() => judge(e)).toThrow("closed before combine's reviewer ended");
  });

  test("a standing pass recorded later in the same millisecond as the close is refused", () => {
    const e = run();
    e.doneAt = "2026-12-22T07:00:00.000100Z";
    e.checks = [{ check: "files-on-main", stands: true, passedAt: "2026-12-22T07:00:00.000900Z" }];
    expect(() => judge(e)).toThrow("the issue closed before check files-on-main passed");
  });
});

describe("requireWholeCapture", () => {
  test("a capture whose index names a failed inventory or a judged file is UNKNOWN", () => {
    for (const name of ["inventory.json", "prs.json", "steps.json", "issue.json", "results.json"])
      expect(() => requireWholeCapture({ errors: { [name]: "HTTP 502" } })).toThrow(Unknown);
  });

  test("a capture whose index names only files the judge does not read is whole", () => {
    expect(() =>
      requireWholeCapture({
        errors: { "sessions/x.json": "no reader", "controller-receipts.json": "no reader" },
      })
    ).not.toThrow();
  });

  test("a capture with no index is UNKNOWN", () => {
    expect(() => requireWholeCapture(undefined)).toThrow(Unknown);
  });
});

describe("checksOf", () => {
  test("a check's pass is timed by the result its standing pass names, not by its newest pass", () => {
    const checks = checksOf({
      checks: [
        {
          block_id: "files-on-main",
          pass_stands: { answer: "yes", results: ["r1"] },
          results: [
            { id: "r2", verdict: "pass", created_at: "2026-12-22T06:58:00Z" },
            { id: "r1", verdict: "pass", created_at: "2026-12-22T06:55:00Z" },
          ],
        },
      ],
    });
    expect(checks).toEqual([
      { check: "files-on-main", stands: true, passedAt: "2026-12-22T06:55:00Z" },
    ]);
  });

  test("a standing pass that names a result the record lacks gives no time, and one that does not stand gives none", () => {
    const checks = checksOf({
      checks: [
        {
          block_id: "a",
          pass_stands: { answer: "yes", results: ["gone"] },
          results: [{ id: "r1", verdict: "pass", created_at: "2026-12-22T06:55:00Z" }],
        },
        {
          block_id: "b",
          pass_stands: { answer: "no", results: ["r9"] },
          results: [{ id: "r9", verdict: "fail", created_at: "2026-12-22T06:56:00Z" }],
        },
      ],
    });
    expect(checks).toEqual([
      { check: "a", stands: true, passedAt: undefined },
      { check: "b", stands: false, passedAt: undefined },
    ]);
  });
});
