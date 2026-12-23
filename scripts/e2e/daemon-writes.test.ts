import { describe, expect, test } from "bun:test";
import {
  type AuditRow,
  type GitHubPage,
  type GitHubWrite,
  type Input,
  judge,
  nextPage,
  readGitHub,
} from "./daemon-writes";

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
    branches: [],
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

  test("a recorded review counts without an outbox row, but an independent write by the same App does not", () => {
    const review: GitHubWrite = {
      id: "review:77",
      kind: "review",
      at: "2026-12-22T05:30:01Z",
      actor: "legion-reviewer[bot]",
      ref: `legion/${issue}.control`,
      pr: 7,
    };
    const independent = { ...review, id: "review:78" };
    const v = judge(
      input({
        since: "2026-12-22T05:30:00Z",
        github: [review, independent],
        reviews: [
          { issue, repo: "ACME/Smoke", number: 7, reviewId: 77, attemptedAt: "2026-12-22T05:30:00Z" },
        ],
      })
    );
    expect(v.observedOps).toBe(0);
    expect(v.verdict).toBe("COUNT");
    expect(v.count).toBe(1);
    expect(v.daemonWrites.flatMap((w) => w.github.map((g) => g.id))).toEqual(["review:77"]);
    expect(v.unattributed.map((w) => w.id)).toEqual(["review:78"]);
  });

  test("a recorded review absent from GitHub is UNKNOWN for the missing review, not for an idle daemon", () => {
    const v = judge(
      input({
        since: "2026-12-22T05:30:00Z",
        reviews: [{ issue, number: 7, reviewId: 77, attemptedAt: "2026-12-22T05:30:00Z" }],
      })
    );
    expect(v.verdict).toBe("UNKNOWN");
    expect(v.unconfirmed.map((w) => w.kind)).toEqual(["review_submit"]);
    expect(v.why.join()).toContain("GitHub shows no write");
    expect(v.why.join()).not.toContain("did not see the daemon");
  });

  test("a recorded review ID is not evidence for a different repository, pull request, or issue", () => {
    const review: GitHubWrite = {
      id: "review:77",
      kind: "review",
      at: "2026-12-22T05:30:01Z",
      actor: "legion-reviewer[bot]",
      ref: `legion/${issue}.control`,
      pr: 7,
    };
    const posted = {
      issue,
      repo: "acme/smoke",
      number: 7,
      reviewId: 77,
      attemptedAt: "2026-12-22T05:30:00Z",
    };
    for (const over of [
      { repo: "acme/other" },
      { github: [{ ...review, pr: 8 }] },
      { issues: [issue, "SN1-2"], github: [{ ...review, ref: "legion/SN1-2.control" }] },
    ]) {
      const v = judge(input({ github: [review], reviews: [posted], ...over }));
      expect(v.verdict).toBe("UNKNOWN");
      expect(v.count).toBe(0);
      expect(v.unconfirmed.map((w) => w.kind)).toEqual(["review_submit"]);
    }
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

  test("a comment on a pull request a step names is not the step's: a pull request names a subject, not a writer", () => {
    const comment: GitHubWrite = {
      id: "comment:9",
      kind: "comment",
      at: "2026-12-22T05:20:00Z",
      actor: "legion-implementer[bot]",
      ref: `legion/${issue}.left`,
      pr: 7,
    };
    const steps = [
      {
        task: "left",
        role: "implementer",
        session: "s",
        end_commit: "c".repeat(40),
        pull_request: 7,
      },
    ];
    const v = judge(input({ github: [comment], steps }));
    expect(v.agentWrites).toHaveLength(0);
    expect(v.unattributed.map((w) => w.id)).toEqual(["comment:9"]);
    expect(v.verdict).toBe("UNKNOWN");
  });

  test("a task_branch row of a task whose branch is named by a slug other than its id counts on that branch", () => {
    // A task the plan names `join`, a word no slug may be, holds a branch of another name.
    const branch = `legion/${issue}.t-0123456789ab`;
    const v = judge(
      input({
        audit: [
          ...observed,
          ...ran(3, "task_branch", "2026-12-22T05:10:00Z", "2026-12-22T05:10:05Z", {
            task: "join",
            generation: 1,
          }),
        ],
        branches: [{ issue, generation: 1, task: "join", branch }],
        github: [
          created(`${branch}.join`, "2026-12-22T05:10:01Z"),
          created(branch, "2026-12-22T05:10:02Z"),
        ],
      })
    );
    expect(v.verdict).toBe("COUNT");
    expect(v.count).toBe(2);
    expect(v.unattributed).toHaveLength(0);
  });

  test("a task whose stored branch is empty acts on the issue's own branch, as the store reads ''", () => {
    const v = judge(
      input({
        audit: [
          ...observed,
          ...ran(3, "task_branch", "2026-12-22T05:10:00Z", "2026-12-22T05:10:05Z", {
            task: "only",
            generation: 1,
          }),
        ],
        branches: [{ issue, generation: 1, task: "only", branch: "" }],
        github: [{ ...created(`legion/${issue}`, "2026-12-22T05:10:02Z"), kind: "push" }],
      })
    );
    expect(v.verdict).toBe("COUNT");
    expect(v.count).toBe(1);
    expect(v.unattributed).toHaveLength(0);
  });
});

describe("nextPage", () => {
  test("the next page keeps the path asked for and takes the next link's query, though the link names the repository by id", () => {
    const link =
      '<https://api.github.com/repositories/1344760051/pulls?state=all&per_page=100&page=2>; rel="next", <https://api.github.com/repositories/1344760051/pulls?state=all&per_page=100&page=13>; rel="last"';
    expect(nextPage("repos/acme/smoke/pulls?state=all&per_page=100", link)).toBe(
      "repos/acme/smoke/pulls?state=all&per_page=100&page=2"
    );
  });

  test("the activity's cursor is kept, and the last page has no next", () => {
    const link =
      '<https://api.github.com/repos/acme/smoke/activity?direction=desc&per_page=100&after=Y3Vyc29y>; rel="next"';
    expect(nextPage("repos/acme/smoke/activity?direction=desc&per_page=100", link)).toBe(
      "repos/acme/smoke/activity?direction=desc&per_page=100&after=Y3Vyc29y"
    );
    expect(
      nextPage("repos/acme/smoke/activity", '<https://api.github.com/x?page=1>; rel="prev"')
    ).toBe("");
  });
});

describe("readGitHub", () => {
  const repo = "acme/smoke";
  const since = "2026-12-22T05:00:00Z";
  const until = "2026-12-22T06:00:00Z";
  const pull = {
    number: 7,
    created_at: "2026-12-22T05:10:00Z",
    user: { login: "legion-implementer[bot]" },
    head: { ref: `legion/${issue}.left`, sha: "c".repeat(40) },
  };
  // The pull request's events on two pages, the close on the second alone.
  const pages: Record<string, GitHubPage<unknown>> = {
    [`repos/${repo}/activity?direction=desc&per_page=100`]: { body: [], next: "" },
    [`repos/${repo}/pulls?state=all&sort=created&direction=desc&per_page=100`]: {
      body: [pull],
      next: "",
    },
    [`repos/${repo}/issues/7/events?per_page=100`]: {
      body: [],
      next: `repos/${repo}/issues/7/events?per_page=100&page=2`,
    },
    [`repos/${repo}/issues/7/events?per_page=100&page=2`]: {
      body: [
        {
          id: 3,
          event: "closed",
          created_at: "2026-12-22T05:30:00Z",
          actor: null,
          commit_id: null,
        },
      ],
      next: "",
    },
    [`repos/${repo}/pulls/7/reviews?per_page=100`]: { body: [], next: "" },
    [`repos/${repo}/issues/7/comments?per_page=100`]: { body: [], next: "" },
  };
  const page = async (path: string) => {
    const answer = pages[path];
    if (!answer) throw new Error(`no page ${path}`);
    return answer;
  };

  test("a write on the second page of a pull request's events is read", async () => {
    const writes = await readGitHub(repo, [issue], since, until, {}, page as never);
    expect(writes.map((w) => `${w.kind} #${w.pr}`)).toContain("pr_close #7");
  });

  test("a page that cannot be read stops the read, so the count is UNKNOWN, not ZERO", async () => {
    const broken = async (path: string) => {
      if (path.endsWith("&page=2")) throw new Error("HTTP 502");
      return page(path);
    };
    await expect(readGitHub(repo, [issue], since, until, {}, broken as never)).rejects.toThrow(
      "HTTP 502"
    );
  });

  test("an owned pull request created before the window, on a page behind older pull requests, has its close read", async () => {
    const pulls = `repos/${repo}/pulls?state=all&sort=created&direction=desc&per_page=100`;
    const older = {
      number: 6,
      created_at: "2026-12-22T04:00:00Z",
      user: { login: "someone" },
      head: { ref: "unrelated", sha: "d".repeat(40) },
    };
    const owned = { ...pull, number: 5, created_at: "2026-12-22T03:00:00Z" };
    const behind: Record<string, GitHubPage<unknown>> = {
      ...pages,
      [pulls]: { body: [older], next: `${pulls}&page=2` },
      [`${pulls}&page=2`]: { body: [owned], next: "" },
      [`repos/${repo}/issues/5/events?per_page=100`]: {
        body: [
          {
            id: 9,
            event: "closed",
            created_at: "2026-12-22T05:40:00Z",
            actor: null,
            commit_id: null,
          },
        ],
        next: "",
      },
      [`repos/${repo}/pulls/5/reviews?per_page=100`]: { body: [], next: "" },
      [`repos/${repo}/issues/5/comments?per_page=100`]: { body: [], next: "" },
    };
    const read = async (path: string) => {
      const answer = behind[path];
      if (!answer) throw new Error(`no page ${path}`);
      return answer;
    };
    const writes = await readGitHub(repo, [issue], since, until, {}, read as never);
    expect(writes.map((w) => `${w.kind} #${w.pr}`)).toContain("pr_close #5");
  });
});
