import { expect, test } from "bun:test";
import { roleToken } from "@legion/contracts";
import { createLegionDaemonClient } from "@legion/pi-shared/daemon-client";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import type { Wait } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { OWN_CONTRACT, type StartedStandin, withStandin } from "./daemon-standin-harness";
import { RIG_WORLD, WORLD_PROJECT, worldIssueKey } from "./rig-world";
import { rowLimit, SCRIPT_RUN } from "./test-limit";

const fresh = temporaryDirectories("daemon-standin-routes");
const noGo = skipWithout("go");

const DAEMON_PANE: Wait = {
  part: "the stand-in's daemon-pane phase, a cold Go build",
  boundMs: 900_000,
};
const PANE_ROW = rowLimit(DAEMON_PANE);
const STANDIN_ROW = rowLimit(SCRIPT_RUN);

const PROJECT = WORLD_PROJECT.key.toLowerCase();
const TREE = worldIssueKey(40);
const ISSUE = worldIssueKey(41);
const SESSION = "standin-routes-session";
const PULL_REQUEST = 17;
const HEAD = "a1".repeat(20);
const MOVED = "b2".repeat(20);
const MERGE_COMMIT = "d4".repeat(20);

type Role = "reviewer" | "implementer" | "merger" | "tester";

function claimOf(role: Role, phase: readonly string[], options: readonly string[] = []): string[] {
  return [
    PROJECT,
    ISSUE,
    role,
    RIG_WORLD.repository,
    RIG_WORLD.defaultBranch,
    ...phase,
    "--tree",
    TREE,
    ...options,
  ];
}

const pullRequest = ["--pull-request", String(PULL_REQUEST), HEAD];

async function claimed(standin: StartedStandin, role: Role) {
  const daemon = createLegionDaemonClient(standin.url, { pluginContract: OWN_CONTRACT });
  const { claimToken, secret } = await daemon.register({
    bootToken: standin.bootToken,
    sessionId: SESSION,
    ompSessionFile: "/sessions/standin-routes.jsonl",
    agentId: "standin-routes",
    pluginContract: OWN_CONTRACT,
  });
  expect(claimToken).toBe(roleToken(PROJECT, ISSUE, role));
  const grant = async () =>
    (await daemon.grant({ sessionId: SESSION, secret, tree: TREE, issue: ISSUE })).grantId;
  const completion = async () => {
    const record = await daemon.record(ISSUE, {
      reader: { claimToken, secret },
      claim: claimToken,
    });
    return {
      completionPhase: record?.completionPhase,
      completionRetroReport: record?.completionRetroReport,
    };
  };
  const owes = async () => (await daemon.owed({ claimToken, secret, sessionId: SESSION })).owes;
  return { daemon, grant, completion, owes, claimToken, secret };
}

function routeLines(standin: StartedStandin, route: string) {
  return standin
    .logLines()
    .filter((line) => line.path === route)
    .map(({ status, body }) => ({ status, body }));
}

test(
  "an authenticated wait refuses an absent workflow without recording a wait",
  async () => {
    await withStandin(fresh(), claimOf("merger", ["merging"]), async (standin) => {
      const { daemon, claimToken, secret, owes } = await claimed(standin, "merger");
      const request = {
        claimToken,
        sessionId: SESSION,
        secret,
        waitingOn: "The recorded merge identity",
        wakeAt: new Date(Date.now() + 60_000).toISOString(),
      };
      await expect(
        daemon.declareWait({ ...request, secret: `${secret}-other` })
      ).rejects.toMatchObject({ status: 403 });
      await expect(
        daemon.declareWait({ ...request, claimToken: roleToken(PROJECT, ISSUE, "tester") })
      ).rejects.toMatchObject({ status: 403 });
      await expect(
        daemon.declareWait({ ...request, sessionId: `${SESSION}-other` })
      ).rejects.toMatchObject({ status: 409 });
      await expect(daemon.declareWait(request)).rejects.toMatchObject({
        status: 500,
        code: "FACTS_UNAVAILABLE",
      });
      expect(await owes()).toBe(true);
      expect(routeLines(standin, "/legion/v1/claims/wait").map(({ status }) => status)).toEqual([
        403, 403, 409, 500,
      ]);
      const record = await daemon.record(ISSUE, {
        reader: { claimToken, secret },
        claim: claimToken,
      });
      expect(record?.waits ?? []).toEqual([]);
    });
  },
  STANDIN_ROW
);

test.skipIf(noGo)(
  "a reviewer's submit_review is answered with its review id and the recorded head, and daemon.log holds each body",
  async () => {
    await withStandin(fresh(), claimOf("reviewer", [], pullRequest), async (standin) => {
      const { daemon, grant } = await claimed(standin, "reviewer");
      const changes = {
        event: "request_changes" as const,
        head: HEAD,
        body: "formatDate prints the month before the one it was given.",
        comments: [
          {
            path: "src/changelog.ts",
            line: 12,
            side: "RIGHT" as const,
            body: "getMonth() is zero-based.",
          },
        ],
      };
      const first = { grantId: await grant(), ...changes };
      expect(await daemon.reviewSubmit(first)).toEqual({ reviewId: 1, head: HEAD });
      const again = { grantId: await grant(), ...changes };
      expect(await daemon.reviewSubmit(again)).toEqual({ reviewId: 1, head: HEAD });
      const approval = { grantId: await grant(), event: "approve", body: "" } as const;
      expect(await daemon.reviewSubmit(approval)).toEqual({ reviewId: 2, head: HEAD });
      const moved = {
        grantId: await grant(),
        event: "comment",
        head: MOVED,
        body: "Read at a head the pull request left.",
      } as const;
      await expect(daemon.reviewSubmit(moved)).rejects.toMatchObject({
        status: 409,
        code: "REVIEW_HEAD_MOVED",
      });
      expect(routeLines(standin, "/legion/v1/reviews/submit")).toEqual([
        { status: 200, body: first },
        { status: 200, body: again },
        { status: 200, body: approval },
        { status: 409, body: moved },
      ]);
    });
  },
  PANE_ROW
);

test(
  "the review-merge reviewer at an explicit merging submits to its own pull request alone, and a stand-in that records no pull request refuses the review",
  async () => {
    await withStandin(fresh(), claimOf("reviewer", ["merging"], pullRequest), async (standin) => {
      const { daemon, grant } = await claimed(standin, "reviewer");
      const own = {
        grantId: await grant(),
        event: "approve",
        body: "The merge is the reviewed change.",
        pullRequest: { repo: RIG_WORLD.repository.toUpperCase(), number: PULL_REQUEST },
      } as const;
      expect(await daemon.reviewSubmit(own)).toEqual({ reviewId: 1, head: HEAD });
      const other = {
        grantId: await grant(),
        event: "approve",
        body: "",
        pullRequest: { repo: RIG_WORLD.repository, number: PULL_REQUEST + 1 },
      } as const;
      await expect(daemon.reviewSubmit(other)).rejects.toMatchObject({
        status: 409,
        code: "REVIEW_PULL_REQUEST_NOT_ASSIGNED",
      });
      expect(routeLines(standin, "/legion/v1/reviews/submit")).toEqual([
        { status: 200, body: own },
        { status: 409, body: other },
      ]);
    });
    await withStandin(fresh(), claimOf("reviewer", ["merging"]), async (standin) => {
      const { daemon, grant } = await claimed(standin, "reviewer");
      await expect(
        daemon.reviewSubmit({ grantId: await grant(), event: "approve", head: HEAD, body: "" })
      ).rejects.toMatchObject({ status: 409, code: "REVIEW_NO_PULL_REQUEST" });
    });
  },
  STANDIN_ROW
);

test(
  "a role that is not the reviewer is refused its submit_review",
  async () => {
    await withStandin(fresh(), claimOf("implementer", ["retro"], pullRequest), async (standin) => {
      const { daemon, grant } = await claimed(standin, "implementer");
      await expect(
        daemon.reviewSubmit({ grantId: await grant(), event: "approve", head: HEAD, body: "" })
      ).rejects.toMatchObject({ status: 403, code: "REVIEW_ROLE_FORBIDDEN" });
    });
  },
  STANDIN_ROW
);

test.skipIf(noGo)(
  "a reviewer at the pane's phase reviewing completes with its review report, and daemon.log holds the completion's body",
  async () => {
    await withStandin(fresh(), claimOf("reviewer", [], pullRequest), async (standin) => {
      const { daemon, grant, completion, owes } = await claimed(standin, "reviewer");
      expect(await completion()).toEqual({
        completionPhase: "reviewing",
        completionRetroReport: false,
      });
      expect(await owes()).toBe(true);
      const bare = { grantId: await grant(), summary: "Reviewed", verdict: "", commit: HEAD };
      await expect(daemon.handoffComplete(bare)).rejects.toMatchObject({
        status: 400,
        code: "HANDOFF_REPORT_REQUIRED",
      });
      const reported = {
        ...bare,
        grantId: await grant(),
        report: JSON.stringify({ head: HEAD, outcome: "changes requested" }),
      };
      expect(await daemon.handoffComplete(reported)).toEqual({});
      expect(await owes()).toBe(false);
      expect(routeLines(standin, "/legion/v1/handoff/complete")).toEqual([
        { status: 400, body: bare },
        { status: 200, body: reported },
      ]);
    });
  },
  PANE_ROW
);

test(
  "a retro at the explicit phase retro is refused a report and completes with its summary and the plan's rating",
  async () => {
    await withStandin(fresh(), claimOf("implementer", ["retro"]), async (standin) => {
      const { daemon, grant, completion, owes } = await claimed(standin, "implementer");
      expect(await completion()).toEqual({
        completionPhase: "retro",
        completionRetroReport: false,
      });
      expect(await owes()).toBe(true);
      const rated = {
        grantId: await grant(),
        summary: "Retro done",
        verdict: "",
        commit: HEAD,
        planRating: 4,
        planReason: "The plan named every file the change touched.",
      };
      const reported = { ...rated, report: JSON.stringify({ head: HEAD }) };
      await expect(daemon.handoffComplete(reported)).rejects.toMatchObject({
        status: 400,
        code: "HANDOFF_REPORT_UNEXPECTED",
      });
      const taken = { ...rated, grantId: await grant() };
      expect(await daemon.handoffComplete(taken)).toEqual({});
      expect(await owes()).toBe(false);
      expect(routeLines(standin, "/legion/v1/handoff/complete")).toEqual([
        { status: 400, body: reported },
        { status: 200, body: taken },
      ]);
    });
  },
  STANDIN_ROW
);

test.skipIf(noGo)(
  "a merger at the pane's phase merging is refused a report and completes naming its merged pull request",
  async () => {
    await withStandin(fresh(), claimOf("merger", [], pullRequest), async (standin) => {
      const { daemon, grant, completion, owes } = await claimed(standin, "merger");
      expect(await completion()).toEqual({
        completionPhase: "merging",
        completionRetroReport: false,
      });
      expect(await owes()).toBe(true);
      const reported = {
        grantId: await grant(),
        summary: "Merged",
        verdict: "",
        commit: HEAD,
        report: JSON.stringify({ head: HEAD }),
      };
      await expect(daemon.handoffComplete(reported)).rejects.toMatchObject({
        status: 400,
        code: "HANDOFF_REPORT_UNEXPECTED",
      });
      const merged = {
        grantId: await grant(),
        summary: "Merged",
        verdict: "",
        commit: HEAD,
        mergedPullRequest: {
          repo: RIG_WORLD.repository,
          number: PULL_REQUEST,
          mergeCommit: MERGE_COMMIT,
        },
      };
      expect(await daemon.handoffComplete(merged)).toEqual({});
      expect(await owes()).toBe(false);
      expect(routeLines(standin, "/legion/v1/handoff/complete")).toEqual([
        { status: 400, body: reported },
        { status: 200, body: merged },
      ]);
    });
  },
  PANE_ROW
);

test(
  "the defect route answers the defect's id, recorded or the same, and the next change, and daemon.log holds each body",
  async () => {
    await withStandin(
      fresh(),
      claimOf("implementer", ["retro"], ["--generation", "2"]),
      async (standin) => {
        const { daemon, grant } = await claimed(standin, "implementer");
        const month = {
          grantId: await grant(),
          issue: ISSUE,
          defect: "formatDate in src/changelog.ts prints the month before the one it is given.",
          head: HEAD,
        };
        expect(await daemon.reportDefect(month)).toEqual({
          defect: "1",
          state: "recorded",
          nextChange: 3,
        });
        const folded = {
          ...month,
          grantId: await grant(),
          defect: `  ${month.defect.replaceAll(" ", " \n\t")}  `,
        };
        expect(await daemon.reportDefect(folded)).toEqual({
          defect: "1",
          state: "same",
          nextChange: 3,
        });
        const usage = {
          grantId: await grant(),
          issue: ISSUE,
          defect: "notes --help prints no usage.",
          head: HEAD,
          check: "c-usage",
        };
        expect(await daemon.reportDefect(usage)).toEqual({
          defect: "2",
          state: "recorded",
          nextChange: 3,
        });
        expect(routeLines(standin, "/legion/v1/defects/report")).toEqual([
          { status: 200, body: month },
          { status: 200, body: folded },
          { status: 200, body: usage },
        ]);
      }
    );
  },
  STANDIN_ROW
);

test(
  "a defect report the daemon refuses for its fields, its issue, its phase or its role is refused in the daemon's code",
  async () => {
    await withStandin(fresh(), claimOf("implementer", ["retro"]), async (standin) => {
      const { daemon, grant } = await claimed(standin, "implementer");
      const report = { issue: ISSUE, defect: "formatDate is off by a month.", head: HEAD };
      for (const [changed, status, code] of [
        [{ issue: ISSUE.toLowerCase() }, 400, "INVALID_ISSUE"],
        [{ defect: " \n\t " }, 400, "DEFECT_TEXT_REQUIRED"],
        [{ head: HEAD.slice(0, 12) }, 400, "DEFECT_HEAD_REQUIRED"],
        [{ check: "c-month\u0007" }, 400, "DEFECT_CHECK_INVALID"],
        [{ check: "c".repeat(257) }, 400, "DEFECT_CHECK_INVALID"],
        [{ issue: TREE }, 403, "DEFECT_CALLER_NOT_ALLOWED"],
      ] as const) {
        await expect(
          daemon.reportDefect({ ...report, ...changed, grantId: await grant() })
        ).rejects.toMatchObject({ status, code });
      }
    });
    for (const [role, phase, status, code] of [
      ["tester", "testing", 409, "DEFECT_BEFORE_LAST_STEP"],
      ["reviewer", "merging", 403, "DEFECT_CALLER_NOT_ALLOWED"],
    ] as const) {
      await withStandin(fresh(), claimOf(role, [phase]), async (standin) => {
        const { daemon, grant } = await claimed(standin, role);
        await expect(
          daemon.reportDefect({
            grantId: await grant(),
            issue: ISSUE,
            defect: "formatDate is off by a month.",
            head: HEAD,
          })
        ).rejects.toMatchObject({ status, code });
      });
    }
    await withStandin(fresh(), claimOf("merger", ["merging"]), async (standin) => {
      const { daemon, grant } = await claimed(standin, "merger");
      expect(
        await daemon.reportDefect({
          grantId: await grant(),
          issue: ISSUE,
          defect: "formatDate is off by a month.",
          head: HEAD,
        })
      ).toEqual({ defect: "1", state: "recorded", nextChange: 2 });
    });
  },
  STANDIN_ROW
);
