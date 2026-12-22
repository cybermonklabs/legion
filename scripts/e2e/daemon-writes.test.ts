import { describe, expect, test } from "bun:test";
import { type AuditRow, type GitHubWrite, type Input, judge } from "./daemon-writes";

const issue = "SN1-1";
let seq = 0;
function audit(op: AuditRow["op"], at: string, id: number, kind: string, extra = {}): AuditRow {
  seq += 1;
  return {
    seq,
    op,
    at,
    row: {
      id,
      kind,
      issue,
      payload: {},
      lease_until: op === "DELETE" ? "2026-12-22T05:00:30Z" : null,
      ...extra,
    },
  };
}
// A row the runner leased, ran and deleted, as finishLease leaves it.
function ran(id: number, kind: string, from: string, to: string, payload = {}): AuditRow[] {
  return [audit("INSERT", from, id, kind, { payload }), audit("DELETE", to, id, kind, { payload })];
}
const observed = ran(1, "dispatch_status", "2026-12-22T05:00:00Z", "2026-12-22T05:00:01Z");
function input(over: Partial<Input>): Input {
  return {
    repo: "acme/smoke",
    issues: [issue],
    since: "2026-12-22T04:59:00Z",
    until: "2026-12-22T06:00:00Z",
    audit: observed,
    reviews: [],
    github: [],
    steps: [],
    ...over,
  };
}
const created = (ref: string, at: string, sha = "a".repeat(40)): GitHubWrite => ({
  id: `activity:${ref}:${at}`,
  kind: "branch_creation",
  at,
  actor: "legion-implementer[bot]",
  ref,
  sha,
});

describe("the daemon's review route", () => {
  test("a review the daemon posted is the daemon's write, even on a reviewer's pull request", () => {
    const review: GitHubWrite = {
      id: "review:77",
      kind: "review",
      at: "2026-12-22T05:30:01Z",
      actor: "sjawhar-agent[bot]",
      ref: `legion/${issue}.combine`,
      pr: 7,
    };
    const steps = [
      { task: "combine", role: "reviewer", session: "s", end_commit: "", pull_request: 7 },
    ];
    const posted = { issue, number: 7, reviewId: 77, attemptedAt: "2026-12-22T05:30:00Z" };
    const v = judge(input({ github: [review], steps, reviews: [posted] }));
    expect(v.verdict).toBe("COUNT");
    expect(v.daemonWrites.map((w) => w.kind)).toEqual(["review_submit"]);
    expect(v.agentWrites).toHaveLength(0);
  });
});

describe("judge", () => {
  test("a store with no row of the run's issues is UNKNOWN, not ZERO", () => {
    const v = judge(input({ audit: [] }));
    expect(v.verdict).toBe("UNKNOWN");
    expect(v.why.join()).toContain("did not see the daemon");
  });

  test("an unread GitHub is UNKNOWN", () => {
    expect(judge(input({ githubError: "HTTP 403" })).verdict).toBe("UNKNOWN");
  });

  test("an observed daemon that queued no write row is ZERO", () => {
    const v = judge(input({}));
    expect(v.verdict).toBe("ZERO");
    expect(v.observedOps).toBe(2);
  });

  test("a write row queued before the window counts nothing, while the daemon seen in it reads ZERO", () => {
    const v = judge(
      input({
        since: "2026-12-22T05:00:00.500Z",
        audit: [
          ...ran(2, "issue_branch", "2026-12-22T04:59:30Z", "2026-12-22T04:59:31Z"),
          ...observed,
        ],
        github: [created(`legion/${issue}`, "2026-12-22T04:59:30Z")],
      })
    );
    expect(v.verdict).toBe("ZERO");
    expect(v.observedOps).toBe(1);
  });

  test("the removal of the issue's execution worktree is listed, not counted", () => {
    const v = judge(
      input({
        audit: [
          ...observed,
          ...ran(7, "workspace_remove", "2026-12-22T05:40:00Z", "2026-12-22T05:40:01Z"),
        ],
      })
    );
    expect(v.verdict).toBe("ZERO");
    expect(v.exempt.map((row) => row.kind)).toEqual(["workspace_remove"]);
  });

  test("an injected issue branch row that ran and made the branch is COUNT 1", () => {
    const v = judge(
      input({
        audit: [
          ...observed,
          ...ran(2, "issue_branch", "2026-12-22T05:01:00Z", "2026-12-22T05:01:02Z"),
        ],
        github: [created(`legion/${issue}`, "2026-12-22T05:01:01Z")],
      })
    );
    expect(v.verdict).toBe("COUNT");
    expect(v.count).toBe(1);
    expect(v.daemonWrites[0]?.github[0]?.ref).toBe(`legion/${issue}`);
  });

  test("a write row that ran with no GitHub write seen stops a ZERO", () => {
    const v = judge(
      input({
        audit: [
          ...observed,
          ...ran(2, "issue_branch", "2026-12-22T05:01:00Z", "2026-12-22T05:01:02Z"),
        ],
        github: [created(`legion/${issue}`, "2026-12-22T05:30:00Z", "b".repeat(40))],
      })
    );
    expect(v.verdict).toBe("UNKNOWN");
    expect(v.unconfirmed).toHaveLength(1);
    expect(v.unattributed).toHaveLength(1);
  });

  test("a task branch row counts its join branch, its branch and its pull request", () => {
    const branch = `legion/${issue}.joined`;
    const v = judge(
      input({
        audit: [
          ...observed,
          ...ran(3, "task_branch", "2026-12-22T05:10:00Z", "2026-12-22T05:10:05Z", {
            task: "joined",
          }),
        ],
        github: [
          created(`${branch}.join`, "2026-12-22T05:10:01Z"),
          { ...created(`${branch}.join`, "2026-12-22T05:10:02Z"), kind: "push" },
          created(branch, "2026-12-22T05:10:03Z"),
          {
            id: "pull:7",
            kind: "pr_open",
            at: "2026-12-22T05:10:04Z",
            actor: "legion-implementer[bot]",
            ref: branch,
            pr: 7,
          },
        ],
      })
    );
    expect(v.count).toBe(4);
    expect(v.daemonWrites).toHaveLength(1);
  });

  test("an agent's push is the agent's by its step's commit, and an unmatched one is unattributed", () => {
    const agent = created(`legion/${issue}.left`, "2026-12-22T05:20:00Z", "c".repeat(40));
    const stranger = created(`legion/${issue}.right`, "2026-12-22T05:21:00Z", "d".repeat(40));
    const steps = [
      {
        task: "left",
        role: "implementer",
        session: "s",
        end_commit: "c".repeat(40),
        pull_request: null,
      },
    ];
    const v = judge(input({ github: [agent, stranger], steps }));
    expect(v.agentWrites.map((w) => w.ref)).toEqual([`legion/${issue}.left`]);
    expect(v.unattributed.map((w) => w.ref)).toEqual([`legion/${issue}.right`]);
    expect(v.verdict).toBe("UNKNOWN");
  });

  test("a write row dropped unrun counts nothing", () => {
    const dropped = [
      audit("INSERT", "2026-12-22T05:01:00Z", 4, "task_branch"),
      {
        ...audit("DELETE", "2026-12-22T05:01:01Z", 4, "task_branch"),
        row: {
          ...audit("DELETE", "2026-12-22T05:01:01Z", 4, "task_branch").row,
          lease_until: null,
        },
      },
    ];
    expect(judge(input({ audit: [...observed, ...dropped] })).verdict).toBe("ZERO");
  });

  test("an unfinished write row and a kind the counter does not know stop a ZERO", () => {
    const v = judge(
      input({
        audit: [
          ...observed,
          audit("INSERT", "2026-12-22T05:01:00Z", 5, "task_branch"),
          ...ran(6, "branch_magic", "2026-12-22T05:02:00Z", "2026-12-22T05:02:01Z"),
        ],
      })
    );
    expect(v.verdict).toBe("UNKNOWN");
    expect(v.unfinished).toHaveLength(1);
    expect(v.otherKinds).toEqual(["branch_magic"]);
  });
});
