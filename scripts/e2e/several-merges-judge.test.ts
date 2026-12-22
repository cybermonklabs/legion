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
    checks: [{ check: "files-on-main", stands: true, passedAt: "2026-12-22T06:55:00Z" }],
  };
}

describe("judge", () => {
  test("two merges, each its task's own, with combine after left's merge, pass", () => {
    expect(judge(run())).toHaveLength(3);
  });

  test("a run whose issue holds no check result is UNKNOWN", () => {
    const e = run();
    e.checks = [];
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
    failed.checks = [{ check: "k1", stands: false, passedAt: "" }];
    expect(() => judge(failed)).toThrow("check k1 holds no standing pass");
  });

  test("a run with no step records is UNKNOWN", () => {
    const e = run();
    e.steps = [];
    expect(() => judge(e)).toThrow(Unknown);
  });
});

// taken is run() as the taken-merge run records it: a person merged left's own pull request at
// 06:07, during its review, and left's merge step at 06:08 is the record of that merge, written
// whole with no agent; combine's merger merged #13 at 06:50; the person removed the link that held
// the issue's close at 06:51, and the issue went to testing (verifying) at 06:52.
function taken(): Evidence {
  const e = run();
  e.merges = e.merges.map((m) =>
    m.task === "left" ? { ...m, mergedAt: "2026-12-22T06:07:00Z" } : m
  );
  e.steps = [
    ...e.steps,
    {
      ...step("left", "merger", "2026-12-22T06:08:00Z", "2026-12-22T06:08:00Z"),
      kind: "merge",
      agent: "",
      session: "",
    },
    {
      ...step("combine", "merger", "2026-12-22T06:40:00Z", "2026-12-22T06:50:30Z"),
      kind: "merge",
      agent: "merger",
      session: "s-merger",
    },
  ];
  e.earlyMerge = "left";
  e.linkRemovedAt = "2026-12-22T06:51:00Z";
  e.statuses = [
    { status: "in_progress", at: "2026-12-22T06:00:00Z" },
    { status: "testing", at: "2026-12-22T06:52:00Z" },
    { status: "done", at: "2026-12-22T07:00:00Z" },
  ];
  return e;
}

const leftMerge = (e: Evidence, change: Partial<Evidence["steps"][number]>) => {
  e.steps = e.steps.map((s) => (s.task === "left" && s.kind === "merge" ? { ...s, ...change } : s));
  return e;
};

describe("judge of a merge GitHub already made (--early-merge)", () => {
  test("left's merge taken with no merger, the issue verifying after the link's removal, passes", () => {
    expect(judge(taken())).toHaveLength(6);
  });

  test("the merger control: a merger agent on left's merge fails", () => {
    expect(() => judge(leftMerge(taken(), { agent: "merger", session: "s-merger" }))).toThrow(
      "a merger agent ran left's merge"
    );
    expect(() => judge(leftMerge(taken(), { session: "s-merger" }))).toThrow(
      "a merger agent ran left's merge"
    );
  });

  test("left's merge step that did not end passed fails", () => {
    expect(() => judge(leftMerge(taken(), { result: "stopped" }))).toThrow("did not end passed");
  });

  test("left never entering its merge fails", () => {
    const e = taken();
    e.steps = e.steps.filter((s) => !(s.task === "left" && s.kind === "merge"));
    expect(() => judge(e)).toThrow("never entered its merge");
  });

  test("a person's merge after left entered its merge is UNKNOWN: the run did not make the case", () => {
    const e = taken();
    e.merges = e.merges.map((m) =>
      m.task === "left" ? { ...m, mergedAt: "2026-12-22T06:09:00Z" } : m
    );
    expect(() => judge(e)).toThrow(Unknown);
  });

  test("a capture whose merge steps name no merger is UNKNOWN, not a pass", () => {
    const e = taken();
    e.steps = e.steps.map((s) =>
      s.task === "combine" && s.kind === "merge" ? { ...s, agent: "", session: "" } : s
    );
    expect(() => judge(e)).toThrow(Unknown);
  });

  test("the issue verifying while the link held its close, or before the last merge, fails", () => {
    const held = taken();
    held.statuses = [{ status: "testing", at: "2026-12-22T06:50:45Z" }];
    expect(() => judge(held)).toThrow("while the person's link still held its close");
    const early = taken();
    early.statuses = [{ status: "testing", at: "2026-12-22T06:30:00Z" }];
    expect(() => judge(early)).toThrow("before the last merge");
  });
});
